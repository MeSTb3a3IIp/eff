package service

import (
    "fmt"
    "math"
    "sort"
    "strings"
    "time"
)

//
// stability_report.go
//
// Файл для анализа контейнеров и генерации текстового отчёта.
// Использует входные структуры Container и SeasonalData (определены в другом месте).
// Экспортируемый метод: AnalyzeStability(containers, seasonal, projectName, projectStart, projectEnd) (string, error).
//

// -----------------------------
// Константы конфигурации
// -----------------------------
const (
    minPointsForSeasonal = 24 * 7 * 2 // 336

    weightCV    = 0.45
    weightBurst = 0.35
    weightRep   = 0.20

    cCV = 0.5
    cB  = 1.0

    sigmoidK  = 5.0
    sigmoidX0 = 0.5

    sMax = 0.6
    lMax = 1.0

    betaG  = 0.2
    gammaG = 0.2
    betaT  = 0.5
    gammaT = 0.8

    minLimitMultiplier = 1.2

    throttlingWarningPct  = 5.0
    throttlingCriticalPct = 15.0

    madK = 6.0

    anomalyFrequencyThreshold = 0.01

    anomalyOverrideFactor = 1.2
)

// -----------------------------
// Результирующие структуры
// -----------------------------
type ContainerStability struct {
    Name string

    // CPU stats (milliCPU)
    CPU_P50  float64
    CPU_P90  float64
    CPU_P95  float64
    CPU_P99  float64
    CPU_Med  float64
    CPU_Mean float64
    CPU_Std  float64
    CPU_CV   float64
    CPU_Burstiness     float64
    CPU_ThrottlingMean float64
    CPU_GlobalP99      float64
    CPU_GlobalMedian   float64

    // Memory stats (MiB)
    Mem_P50  float64
    Mem_P90  float64
    Mem_P95  float64
    Mem_P99  float64
    Mem_Med  float64
    Mem_Mean float64
    Mem_Std  float64
    Mem_CV   float64
    OOMKills int
    Mem_GlobalP99 float64
    Mem_GlobalMed float64

    // Stability and factors
    StabilityScore float64
    SF             float64
    LF             float64

    // Current and proposed resources
    CurrentCPURequest    float64
    CurrentCPULimit      float64
    CurrentMemoryRequest float64
    CurrentMemoryLimit   float64

    ProposedCPURequest    float64
    ProposedCPULimit      float64
    ProposedMemoryRequest float64
    ProposedMemoryLimit   float64

    // Residual/anomaly info
    ResidualAnomalyFreq   float64
    ResidualAnomalyMaxAmp float64
    ResidualAnomalyCount  int
    ResidualTotalPoints   int

    // Risk and textual rationale
    Risk            string
    Recommendations []string
    Rationale       []string
}

type StabilityData struct {
    Containers  []ContainerStability
    GeneratedAt time.Time
    ProjectName string
    Seasonal    SeasonalData
    Notes       string
}

// -----------------------------
// Вспомогательные статистические функции
// -----------------------------
func copyFloat64Slice(src []float64) []float64 {
    out := make([]float64, 0, len(src))
    for _, v := range src {
        if math.IsNaN(v) || math.IsInf(v, 0) {
            continue
        }
        out = append(out, v)
    }
    return out
}

func percentile(data []float64, q float64) float64 {
    n := len(data)
    if n == 0 {
        return 0.0
    }
    s := make([]float64, n)
    copy(s, data)
    sort.Float64s(s)
    if q <= 0 {
        return s[0]
    }
    if q >= 100 {
        return s[n-1]
    }
    pos := (q / 100.0) * float64(n-1)
    lower := int(math.Floor(pos))
    upper := int(math.Ceil(pos))
    if lower == upper {
        return s[lower]
    }
    frac := pos - float64(lower)
    return s[lower]*(1-frac) + s[upper]*frac
}

func meanStd(data []float64) (float64, float64) {
    n := len(data)
    if n == 0 {
        return 0.0, 0.0
    }
    var sum float64
    for _, v := range data {
        sum += v
    }
    mean := sum / float64(n)
    var ssum float64
    for _, v := range data {
        d := v - mean
        ssum += d * d
    }
    variance := ssum / float64(n)
    std := math.Sqrt(variance)
    return mean, std
}

func mad(data []float64) float64 {
    n := len(data)
    if n == 0 {
        return 0.0
    }
    s := make([]float64, n)
    copy(s, data)
    sort.Float64s(s)
    med := s[n/2]
    absdev := make([]float64, 0, n)
    for _, v := range s {
        absdev = append(absdev, math.Abs(v-med))
    }
    sort.Float64s(absdev)
    return absdev[len(absdev)/2]
}

func safeCV(data []float64) float64 {
    mean, std := meanStd(data)
    eps := 1e-9
    if math.Abs(mean) > eps {
        return std / math.Abs(mean)
    }
    med := percentile(data, 50)
    if math.Abs(med) < eps {
        return 0.0
    }
    m := mad(data)
    return m / math.Abs(med)
}

func meanFloat64(arr []float64) float64 {
    if len(arr) == 0 {
        return 0.0
    }
    var s float64
    for _, v := range arr {
        s += v
    }
    return s / float64(len(arr))
}

func countNonZeroInts(arr []float64) int {
    sum := 0
    for _, v := range arr {
        if !math.IsNaN(v) && !math.IsInf(v, 0) && int(math.Round(v)) > 0 {
            sum += int(math.Round(v))
        }
    }
    return sum
}

// -----------------------------
// StabilityScore и факторы SF/LF
// -----------------------------
func stabilityScore(cv, burstiness, repeatability float64) float64 {
    // CV component: exp(-1.5 * CV)
    cvComp := math.Exp(-1.5 * cv)

    // Burstiness component: exp(-(B - 1))
    bComp := math.Exp(-(burstiness - 1.0))

    // Weighted combination
    s := 0.7*cvComp + 0.3*bComp

    if s < 0 {
        return 0
    }
    if s > 1 {
        return 1
    }
    return s
}

func computeSFandLF(stabScore, globalConf, trendFactor float64) (float64, float64) {
    // Base SF/LF from stability
    sf := 1.05 + (1.0 - stabScore)*0.15
    lf := 1.10 + (1.0 - stabScore)*0.40

    // Trend adjustment
    if trendFactor > 1.0 {
        sf *= (1.0 + 0.1*(trendFactor-1.0))
        lf *= (1.0 + 0.2*(trendFactor-1.0))
    }

    return sf, lf
}


// -----------------------------
// Residual / anomaly detection (MAD-based)
// -----------------------------
type anomalyResult struct {
    Frequency    float64
    MaxAmplitude float64
    Count        int
    Total        int
}

func detectResidualAnomalies(residual []float64, p99Base float64) anomalyResult {
    n := len(residual)
    if n == 0 {
        return anomalyResult{Frequency: 0, MaxAmplitude: 0, Count: 0, Total: 0}
    }
    med := percentile(residual, 50)
    m := mad(residual)
    threshold := madK * m
    count := 0
    maxAmp := 0.0
    for _, v := range residual {
        if math.Abs(v-med) > threshold {
            count++
            amp := math.Abs(v - med)
            if amp > maxAmp {
                maxAmp = amp
            }
        }
    }
    freq := float64(count) / float64(n)
    normAmp := 0.0
    if p99Base > 0 {
        normAmp = maxAmp / p99Base
    }
    return anomalyResult{Frequency: freq, MaxAmplitude: normAmp, Count: count, Total: n}
}

// -----------------------------
// Compute confidence helper
// -----------------------------
func computeConfidence(currentReq, currentLim, proposedReq, proposedLim float64, windowDays float64, p95cpu float64, points int) (float64, []string) {
    score := 1.0
    reasons := make([]string, 0)

    const sharpFactor = 0.2
    if currentReq > 0 && proposedReq < currentReq*sharpFactor {
        score -= 0.5
        reasons = append(reasons, "резкое уменьшение CPU request относительно текущего")
    }
    if currentLim > 0 && proposedLim < currentLim*sharpFactor {
        score -= 0.3
        reasons = append(reasons, "резкое уменьшение CPU limit относительно текущего")
    }

    const minWindowDays = 7.0
    if windowDays < minWindowDays {
        score -= 0.25
        reasons = append(reasons, fmt.Sprintf("короткий интервал анализа (%.1f дней < %.0f дней)", windowDays, minWindowDays))
    }

    const minPoints = 24
    if points < minPoints {
        score -= 0.3
        reasons = append(reasons, fmt.Sprintf("мало точек данных (%d < %d)", points, minPoints))
    }
    if p95cpu <= 0 {
        score -= 0.4
        reasons = append(reasons, "p95 CPU равен нулю или отсутствует — возможны пропуски в метриках")
    }

    if score < 0 {
        score = 0
    }
    if score > 1 {
        score = 1
    }
    return score, reasons
}

// -----------------------------
// Анализ одного контейнера
// -----------------------------
func analyzeContainer(c Container, seasonal SeasonalData, projectStart, projectEnd time.Time) ContainerStability {
    cs := ContainerStability{
        Name:                 c.ContainerName,
        CurrentCPURequest:    c.CPURequest,
        CurrentCPULimit:      c.CPULimit,
        CurrentMemoryRequest: c.MemoryRequest,
        CurrentMemoryLimit:   c.MemoryLimit,
    }

    // Подготовка рядов
    cpu := copyFloat64Slice(c.CPUUsage)
    mem := copyFloat64Slice(c.MemoryUsage)
    th := copyFloat64Slice(c.Throttling)
    oomCount := countNonZeroInts(c.OOMKills)

    // Сопоставление точек со слотами недели
    n := len(c.Timestamps)
    sIndices := make([]int, 0)
    for i := 0; i < n; i++ {
        if seasonal.IsSeasonal && len(seasonal.Slots168) == 168 {
            t := time.Unix(c.Timestamps[i], 0).UTC()
            slot := int(t.Weekday())*24 + t.Hour()
            if slot >= 0 && slot < 168 && seasonal.Slots168[slot] {
                sIndices = append(sIndices, i)
            }
        }
    }

    // Выбор базы для sizing
    useSeasonal := false
    if seasonal.IsSeasonal && len(sIndices) >= minPointsForSeasonal {
        useSeasonal = true
    }

    // helper: extract values by indices
    extract := func(arr []float64, idxs []int) []float64 {
        out := make([]float64, 0, len(idxs))
        for _, i := range idxs {
            if i >= 0 && i < len(arr) {
                out = append(out, arr[i])
            }
        }
        return out
    }

    var cpuBasePoints, memBasePoints []float64
    if useSeasonal {
        cpuBasePoints = extract(cpu, sIndices)
        memBasePoints = extract(mem, sIndices)
    } else {
        cpuBasePoints = copyFloat64Slice(cpu)
        memBasePoints = copyFloat64Slice(mem)
    }

    // Статистики CPU
    cs.CPU_P50 = percentile(cpuBasePoints, 50)
    cs.CPU_P90 = percentile(cpuBasePoints, 90)
    cs.CPU_P95 = percentile(cpuBasePoints, 95)
    cs.CPU_P99 = percentile(cpuBasePoints, 99)
    cs.CPU_Med = percentile(cpuBasePoints, 50)
    cs.CPU_Mean, cs.CPU_Std = meanStd(cpuBasePoints)
    cs.CPU_CV = safeCV(cpuBasePoints)
    den := cs.CPU_P50
    if den <= 0 {
        den = 1e-9
    }
    cs.CPU_Burstiness = cs.CPU_P99 / den
    cs.CPU_ThrottlingMean = meanFloat64(th)
    cs.CPU_GlobalP99 = percentile(copyFloat64Slice(cpu), 99)
    cs.CPU_GlobalMedian = percentile(copyFloat64Slice(cpu), 50)

    // Статистики Memory
    cs.Mem_P50 = percentile(memBasePoints, 50)
    cs.Mem_P90 = percentile(memBasePoints, 90)
    cs.Mem_P95 = percentile(memBasePoints, 95)
    cs.Mem_P99 = percentile(memBasePoints, 99)
    cs.Mem_Med = percentile(memBasePoints, 50)
    cs.Mem_Mean, cs.Mem_Std = meanStd(memBasePoints)
    cs.Mem_CV = safeCV(memBasePoints)
    cs.OOMKills = oomCount
    cs.Mem_GlobalP99 = percentile(copyFloat64Slice(mem), 99)
    cs.Mem_GlobalMed = percentile(copyFloat64Slice(mem), 50)

    // repeatability
    repeatability := 1.0
    if useSeasonal {
        if len(c.Timestamps) > 0 {
            t0 := time.Unix(c.Timestamps[0], 0).UTC().Truncate(24 * time.Hour)
            tlast := time.Unix(c.Timestamps[len
            (c.Timestamps)-1], 0).UTC().Truncate(24 * time.Hour)
            weeks := int((tlast.Sub(t0).Hours()/24.0)/7.0) + 1
            if weeks < 1 {
                weeks = 1
            }
            weeksPerSlot := make(map[int]map[int]bool)
            for i := 0; i < len(c.Timestamps); i++ {
                t := time.Unix(c.Timestamps[i], 0).UTC()
                slot := int(t.Weekday())*24 + t.Hour()
                weekIdx := int(t.Truncate(24 * time.Hour).Sub(t0).Hours()/24.0) / 7
                if weeksPerSlot[slot] == nil {
                    weeksPerSlot[slot] = make(map[int]bool)
                }
                weeksPerSlot[slot][weekIdx] = true
            }
            sumR := 0.0
            countSlots := 0
            for slot := 0; slot < 168; slot++ {
                if seasonal.Slots168[slot] {
                    countSlots++
                    if weeksPerSlot[slot] != nil {
                        sumR += float64(len(weeksPerSlot[slot])) / float64(weeks)
                    }
                }
            }
            if countSlots > 0 {
                repeatability = sumR / float64(countSlots)
            } else {
                repeatability = 0.0
            }
        }
    }

    // StabilityScore
    cs.StabilityScore = stabilityScore(cs.CPU_CV, cs.CPU_Burstiness, repeatability)

    // SF и LF
    cs.SF, cs.LF = computeSFandLF(cs.StabilityScore, seasonal.GlobalConf, seasonal.TrendFactor)

    // p95/p99 base
    var p95BaseCPU, p99BaseCPU, p95BaseMem, p99BaseMem float64
    if useSeasonal {
        p95BaseCPU = cs.CPU_P95
        p99BaseCPU = cs.CPU_P99
        p95BaseMem = cs.Mem_P95
        p99BaseMem = cs.Mem_P99

        nonPeakIdx := make([]int, 0)
        for i := 0; i < n; i++ {
            t := time.Unix(c.Timestamps[i], 0).UTC()
            slot := int(t.Weekday())*24 + t.Hour()
            if slot < 0 || slot >= 168 || !seasonal.Slots168[slot] {
                nonPeakIdx = append(nonPeakIdx, i)
            }
        }
        nonPeakCPU := extract(cpu, nonPeakIdx)
        nonPeakMem := extract(mem, nonPeakIdx)
        p95NonPeakCPU := percentile(nonPeakCPU, 95)
        p95NonPeakMem := percentile(nonPeakMem, 95)

        alpha := 0.5 + 0.5*seasonal.GlobalConf
        if alpha > 1.0 {
            alpha = 1.0
        }
        p95BaseCPU = alpha*p95BaseCPU + (1.0-alpha)*p95NonPeakCPU
        p95BaseMem = alpha*p95BaseMem + (1.0-alpha)*p95NonPeakMem
    } else {
        p95BaseCPU = percentile(copyFloat64Slice(cpu), 95)
        p99BaseCPU = percentile(copyFloat64Slice(cpu), 99)
        p95BaseMem = percentile(copyFloat64Slice(mem), 95)
        p99BaseMem = percentile(copyFloat64Slice(mem), 99)
    }

    // расчёт request/limit
    sfMed := 0.9 * cs.SF
    proposedReqCPU := math.Max(p95BaseCPU*cs.SF, cs.CPU_Med*sfMed)
    proposedReqMem := math.Max(p95BaseMem*cs.SF, cs.Mem_Med*sfMed)
    proposedLimitCPU := math.Max(p99BaseCPU*cs.LF, proposedReqCPU*minLimitMultiplier)
    proposedLimitMem := math.Max(p99BaseMem*cs.LF, proposedReqMem*minLimitMultiplier)

    // определяем idle-сервис (почти нулевая абсолютная нагрузка)
    idleCPU := cs.CPU_P99 == 0 &&
        cs.CPU_P95 == 0 &&
        cs.CPU_GlobalP99 < 5.0 // <5m глобальный p99
    idleMem := cs.Mem_GlobalP99 <= 32.0 && cs.Mem_P99 <= 16.0
    isIdle := idleCPU && idleMem

    // residual/anomaly analysis
    var residualCPU []float64
    if useSeasonal {
        nonPeakIdx := make([]int, 0)
        for i := 0; i < n; i++ {
            t := time.Unix(c.Timestamps[i], 0).UTC()
            slot := int(t.Weekday())*24 + t.Hour()
            if slot < 0 || slot >= 168 || !seasonal.Slots168[slot] {
                nonPeakIdx = append(nonPeakIdx, i)
            }
        }
        residualCPU = extract(cpu, nonPeakIdx)
    } else {
        med := percentile(copyFloat64Slice(cpu), 50)
        residualCPU = make([]float64, 0, len(cpu))
        for _, v := range cpu {
            residualCPU = append(residualCPU, v-med)
        }
    }
    an := detectResidualAnomalies(residualCPU, p99BaseCPU)
    cs.ResidualAnomalyFreq = an.Frequency
    cs.ResidualAnomalyMaxAmp = an.MaxAmplitude
    cs.ResidualAnomalyCount = an.Count
    cs.ResidualTotalPoints = an.Total

    // override по аномалиям только если сервис не idle и если предложенное значение не "почти ноль"
    if !isIdle && proposedReqCPU >= 5.0 && (an.Frequency > anomalyFrequencyThreshold || an.MaxAmplitude > 1.5) {
        proposedLimitCPU = proposedLimitCPU * anomalyOverrideFactor
    }

    // критические overrides
    if cs.OOMKills > 0 {
        minLimit := cs.Mem_GlobalP99 * 1.2
        if proposedLimitMem < minLimit {
            proposedLimitMem = minLimit
        }
    }
    if cs.CPU_ThrottlingMean > throttlingWarningPct {
        delta := math.Min(0.5, cs.CPU_ThrottlingMean/20.0)
        proposedLimitCPU = proposedLimitCPU * (1.0 + delta)
    }

    // sanity и округление
    if proposedReqCPU > proposedLimitCPU {
        proposedLimitCPU = proposedReqCPU * minLimitMultiplier
    }
    if proposedReqMem > proposedLimitMem {
        proposedLimitMem = proposedReqMem * minLimitMultiplier
    }
    proposedReqCPU = math.Ceil(proposedReqCPU)
    proposedLimitCPU = math.Ceil(proposedLimitCPU)
    proposedReqMem = math.Ceil(proposedReqMem)
    proposedLimitMem = math.Ceil(proposedLimitMem)

    cs.ProposedCPURequest = proposedReqCPU
    cs.ProposedCPULimit = proposedLimitCPU
    cs.ProposedMemoryRequest = proposedReqMem
    cs.ProposedMemoryLimit = proposedLimitMem

    // metric window
    metricWindowDays := 0.0
    if len(c.Timestamps) > 1 {
        tmin := time.Unix(c.Timestamps[0], 0).UTC()
        tmax := time.Unix(c.Timestamps[len(c.Timestamps)-1], 0).UTC()
        metricWindowDays = tmax.Sub(tmin).Hours() / 24.0
        if metricWindowDays < 0 {
            metricWindowDays = 0
        }
    }
    points := len(c.Timestamps)

    // project window
    projectWindowDays := 0.0
    if !projectEnd.IsZero() && !projectStart.IsZero() && projectEnd.After(projectStart) {
        projectWindowDays = projectEnd.Sub(projectStart).Hours() / 24.0
        if projectWindowDays < 0 {
            projectWindowDays = 0
        }
    }

    windowDaysForConfidence := projectWindowDays
    if windowDaysForConfidence <= 0 {
        windowDaysForConfidence = metricWindowDays
    }

    confidence, confReasons := computeConfidence(
        cs.CurrentCPURequest, cs.CurrentCPULimit,
        cs.ProposedCPURequest, cs.ProposedCPULimit,
        windowDaysForConfidence, cs.CPU_P95, points,
    )

    coverageNoteAdded := false
    if projectWindowDays > 0 {
        coverageRatio := 0.0
        if projectWindowDays > 0 {
            coverageRatio = metricWindowDays / projectWindowDays
        }
        if coverageRatio < 0.8 {
            confReasons = append(confReasons, fmt.Sprintf("метрики покрывают только %.1f%% проектного окна (%.2fh из %.2fh)", coverageRatio*100.0, metricWindowDays*24.0, projectWindowDays*24.0))
            coverageNoteAdded = true
        }
        if points == 0 {
            confReasons = append(confReasons, "нет метрик в выбранном интервале")
            coverageNoteAdded = true
        }
    }
    if !coverageNoteAdded && metricWindowDays > 0 && projectWindowDays == 0 {
        confReasons = append(confReasons, fmt.Sprintf("метрики покрывают %.2fh", metricWindowDays*24.0))
    }

    // классификация риска: не помечаем idle сервисы как WARNING/CRITICAL
    risk := "OK"
    if !isIdle {
        if cs.OOMKills > 0 || cs.CPU_ThrottlingMean > throttlingCriticalPct || an.MaxAmplitude > 3.0 {
            risk = "CRITICAL"
        } else if cs.CPU_ThrottlingMean > throttlingWarningPct || cs.StabilityScore < 0.3 || (seasonal.TrendFactor > 1.2 && seasonal.GlobalConf > 0.6) {
            risk = "WARNING"
        }
    }
    cs.Risk = risk

    // рекомендации и rationale (текст на русском, без англицизмов в ключевых местах)
    recs := make([]string, 0)
    rationale := make([]string, 0)

    recs = append(recs, fmt.Sprintf("Текущие: CPU req=%.0fm lim=%.0fm; MEM req=%.0fMi lim=%.0fMi",
        cs.CurrentCPURequest, cs.CurrentCPULimit, cs.CurrentMemoryRequest, cs.CurrentMemoryLimit))
    recs = append(recs, fmt.Sprintf("Рекомендуемые: CPU req=%.0fm lim=%.0fm; MEM req=%.0fMi lim=%.0fMi",
        cs.ProposedCPURequest, cs.ProposedCPULimit, cs.ProposedMemoryRequest, cs.ProposedMemoryLimit))

    // Перечисляем перцентили без скобок и без "global p99"
    rationale = append(rationale, fmt.Sprintf("CPU p50=%.0fm p95=%.0fm p99=%.0fm", cs.CPU_P50, cs.CPU_P95, cs.CPU_P99))
    rationale = append(rationale, fmt.Sprintf("StabilityScore=%.3f (CV=%.3f, burst=%.3f, repeatability=%.3f)", cs.StabilityScore, cs.CPU_CV, cs.CPU_Burstiness, repeatability))
    rationale = append(rationale, fmt.Sprintf("SF=%.3f LF=%.3f (выведены из StabilityScore и сезонности)", cs.SF, cs.LF))
    rationale = append(rationale, fmt.Sprintf("Средний троттлинг: %.2f%%; OOMKills=%d", cs.CPU_ThrottlingMean, cs.OOMKills))
    rationale = append(rationale, fmt.Sprintf("MEM p50=%.0fMi p95=%.0fMi p99=%.0fMi", cs.Mem_P50, cs.Mem_P95, cs.Mem_P99))

    // Добавляем количество точек для CPU и MEM (полезно для оценки покрытия)
    cpuPointsCount := len(cpuBasePoints)
    memPointsCount := len(memBasePoints)
    rationale = append(rationale, fmt.Sprintf("Точек для CPU: %d; для MEM: %d", cpuPointsCount, memPointsCount))

    // Информация об аномалиях: не показываем аномалии для idle-сервисов или когда предложенное значение почти ноль
    if !isIdle && cs.ProposedCPURequest >= 5.0 && (cs.ResidualAnomalyFreq > anomalyFrequencyThreshold || cs.ResidualAnomalyMaxAmp > 1.5) {
        rationale = append(rationale, fmt.Sprintf("Обнаружены остаточные аномалии: частота=%.3f, количество=%d, всего=%d, maxAmp=%.3f (нормировано)",
            cs.ResidualAnomalyFreq, cs.ResidualAnomalyCount, cs.ResidualTotalPoints, cs.ResidualAnomalyMaxAmp))
        rationale = append(rationale, "Вследствие этого лимит CPU был увеличен на защитный коэффициент.")
    } else if isIdle || cs.ProposedCPURequest < 5.0 {
        // для простаивающих сервисов или при очень маленьком предложенном CPU — не сообщаем про аномалии
        rationale = append(rationale, "Сервис выглядит простаивающим или предложенное CPU очень мало; остаточные всплески трактуются как шум и не учитываются как критические аномалии.")
    } else {
        rationale = append(rationale, "Остаточных аномалий не обнаружено в значимом объёме.")
    }

    rationale = append(rationale, fmt.Sprintf("Request рассчитывается как max(p95 * SF, median * SF_med) (p95=%.2f, SF=%.3f).", p95BaseCPU, cs.SF))
    rationale = append(rationale, fmt.Sprintf("Limit рассчитывается как max(p99 * LF, request * %.2f) с дополнительными корректировками (OOM, троттлинг, аномалии).", minLimitMultiplier))

    // Уверенность и причины
    confLabel := fmt.Sprintf("Уверенность=%.2f", confidence)
    rationale = append(rationale, confLabel)
    if len(confReasons) > 0 {
        rationale = append(rationale, "Причины низкой уверенности:")
        for _, rr := range confReasons {
            rationale = append(rationale, fmt.Sprintf("  - %s", rr))
        }
    }

    // Рекомендации: русифицированные и логичные
    if confidence < 0.5 {
        recs = append(recs, "НИЗКАЯ УВЕРЕННОСТЬ: предложенные значения требуют наблюдения и канарного запуска перед применением в продакшене.")
        recs = append(recs, "Рекомендация: не применять сразу; уменьшить ресурсы на одной реплике или в тестовом окружении и наблюдать 24–72 часа (задержки, ошибки, троттлинг, OOM, перезапуски).")
    }

    if risk == "CRITICAL" {
        recs = append(recs, "CRITICAL: обнаружены серьёзные аномалии (троттлинг/OOM/большие остатки). Не применяйте автоматические уменьшения; сначала расследуйте причины аномалий и подтвердите реальную нагрузку. При подтверждении недообеспеченности — временно увеличьте лимиты и выполните root cause analysis.")
    } else if risk == "WARNING" {
        recs = append(recs, "WARNING: наблюдается повышенный риск (троттлинг/низкая стабильность/тренд). Рекомендуется усиленный мониторинг и возможное увеличение лимитов.")
    } else {
        if confidence >= 0.5 {
            recs = append(recs, "OK: текущие показатели в пределах наблюдаемых данных; предложенные значения сбалансированы между надёжностью и экономией.")
        } else if isIdle {
            recs = append(recs, "IDLE: сервис выглядит простаивающим; агрессивное уменьшение ресурсов допустимо, риск низкий.")
        }
    }

    cs.Recommendations = recs
    cs.Rationale = rationale

    return cs
}

// -----------------------------
// AnalyzeStability: формирует текстовый отчёт
// -----------------------------
func AnalyzeStability(containers []Container, seasonal SeasonalData, projectName string, projectStart, projectEnd time.Time) (string, error) {
    var b strings.Builder
    now := time.Now().UTC()

    b.WriteString(fmt.Sprintf("Отчёт стабильности проекта: %s\n", projectName))
    b.WriteString(fmt.Sprintf("Сформировано: %s\n\n", now.Format(time.RFC3339)))
    b.WriteString("Сводка по сезонности:\n")
    b.WriteString(fmt.Sprintf("  Есть сезонность: %v\n", seasonal.IsSeasonal))
    b.WriteString(fmt.Sprintf("  Уверенность сезонности: %.3f\n", seasonal.GlobalConf))
    b.WriteString(fmt.Sprintf("  Фактор тренда: %.3f\n", seasonal.TrendFactor))
    if seasonal.Notes != "" {
        b.WriteString(fmt.Sprintf("  Примечания: %s\n", seasonal.Notes))
    }
    if !projectStart.IsZero() && !projectEnd.IsZero() && projectEnd.After(projectStart) {
        b.WriteString(fmt.Sprintf("  Проектный интервал (UTC): %s — %s\n", projectStart.UTC().Format("2006-01-02 15:04:05"), projectEnd.UTC().Format("2006-01-02 15:04:05")))
    }
    b.WriteString("\nПримечание: p95/p99 — перцентили, используемые для расчёта размеров; SF/LF — защитные коэффициенты.\n\n")

    for _, c := range containers {
        cs := analyzeContainer(c, seasonal, projectStart, projectEnd)

        b.WriteString("-------------------------\n")
        b.WriteString(fmt.Sprintf("%s\n", cs.Name))
        b.WriteString("Было:\n")
        b.WriteString(fmt.Sprintf("  CPU:   req=%.0fm   lim=%.0fm\n", cs.CurrentCPURequest, cs.CurrentCPULimit))
        b.WriteString(fmt.Sprintf("  MEM:   req=%.0fMi  lim=%.0fMi\n\n", cs.CurrentMemoryRequest, cs.CurrentMemoryLimit))

        b.WriteString("Стало (рекомендация):\n")
        b.WriteString(fmt.Sprintf("  CPU:   req=%.0fm   lim=%.0fm\n", cs.ProposedCPURequest, cs.ProposedCPULimit))
        b.WriteString(fmt.Sprintf("  MEM:   req=%.0fMi  lim=%.0fMi\n\n", cs.ProposedMemoryRequest, cs.ProposedMemoryLimit))

        // краткие сигналы
        confVal := 1.0
        for _, r := range cs.Rationale {
            if strings.HasPrefix(r, "Уверенность=") {
                var v float64
                fmt.Sscanf(r, "Уверенность=%.2f", &v)
                confVal = v
                break
            }
        }
        b.WriteString(fmt.Sprintf("Уверенность: %.2f\n", confVal))
        b.WriteString(fmt.Sprintf("Риск: %s\n\n", cs.Risk))

        b.WriteString("Ключевые параметры:\n")
        b.WriteString(fmt.Sprintf("  CPU p50/p95/p99: %.0fm / %.0fm / %.0fm\n", cs.CPU_P50, cs.CPU_P95, cs.CPU_P99))
        b.WriteString(fmt.Sprintf("  MEM p50/p95/p99: %.0fMi / %.0fMi / %.0fMi\n", cs.Mem_P50, cs.Mem_P95, cs.Mem_P99))
        b.WriteString(fmt.Sprintf("  SF/LF: %.3f / %.3f\n", cs.SF, cs.LF))
        b.WriteString(fmt.Sprintf("  Средний троттлинг: %.2f%%  OOMKills: %d\n", cs.CPU_ThrottlingMean, cs.OOMKills))
        b.WriteString("\n")

        // Обоснование (полное)
        b.WriteString("Обоснование (полное):\n")
        for _, r := range cs.Rationale {
            b.WriteString(fmt.Sprintf("  - %s\n", r))
        }
        b.WriteString("\nРекомендации:\n")
        for _, r := range cs.Recommendations {
            b.WriteString(fmt.Sprintf("  - %s\n", r))
        }
        b.WriteString("\n")
    }

    return b.String(), nil
}
