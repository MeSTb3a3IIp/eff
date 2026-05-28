package service

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "net/http"
    "os"
    "time"

    "net/url"
    "path"
    "io"
    "strings"
    pservice "eff/internal/app/projects/domain"
)

//
// seasonal.go
//
// Этот файл:
//  - формирует PromQL для агрегированного hourly RPS по приложению,
//  - вызывает promQueryRange (реализован в normalize.go) с step=1h,
//  - отправляет полученный ряд в Python /analyze,
//  - возвращает минимальную структуру SeasonalData.
//
// В этом файле НЕ дублируются структуры контейнера/normalized data из домена.
// Создаём только структуры, относящиеся к сезонности.
//

// SeasonalData — минимальный результат анализа сезонности, возвращаемый в Go.
type SeasonalData struct {
    IsSeasonal  bool    `json:"is_seasonal"`
    Slots168    []bool  `json:"slots_168"`
    TrendFactor float64 `json:"trend_factor"`
    GlobalConf  float64 `json:"global_confidence"`
    Notes       string  `json:"notes"`
}

// Константы
const (
    DefaultSeasonalPeriod = 168
    DefaultMinWeeks       = 4
    DefaultPythonURLEnv   = "SEASONALITY_PYTHON_URL"
)

// promQueryRangeSeasonal — улучшенная версия для сезонности.
// Она агрегирует ВСЕ ряды, которые вернул Prometheus, в один итоговый ряд.
func promQueryRangeSeasonal(
    client *http.Client,
    baseURL string,
    query string,
    start, end time.Time,
    step time.Duration,
) ([]float64, []int64, error) {

    // --- Формируем URL ---
    u, err := url.Parse(baseURL)
    if err != nil {
        return nil, nil, err
    }
    u.Path = path.Join(u.Path, "/api/v1/query_range")

    q := u.Query()
    q.Set("query", query)
    q.Set("start", fmt.Sprintf("%d", start.Unix()))
    q.Set("end", fmt.Sprintf("%d", end.Unix()))
    q.Set("step", fmt.Sprintf("%.0f", step.Seconds()))
    u.RawQuery = q.Encode()

    req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
    resp, err := client.Do(req)
    if err != nil {
        return nil, nil, err
    }
    defer resp.Body.Close()

    if resp.StatusCode != 200 {
        body, _ := io.ReadAll(resp.Body)
        return nil, nil, fmt.Errorf("prometheus error: %s", strings.TrimSpace(string(body)))
    }

    var pr promRangeResponse
    if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
        return nil, nil, err
    }

    if pr.Status != "success" || len(pr.Data.Result) == 0 {
        return nil, nil, nil
    }

    // --- Собираем timestamps из первой серии (они одинаковые у всех) ---
    first := pr.Data.Result[0]
    var timestamps []int64
    for _, v := range first.Values {
        tsFloat, ok := v[0].(float64)
        if !ok {
            continue
        }
        timestamps = append(timestamps, int64(tsFloat))
    }

    // --- Инициализируем итоговый массив нулями ---
    values := make([]float64, len(timestamps))

    // --- Суммируем ВСЕ series ---
    for _, series := range pr.Data.Result {
        for i, v := range series.Values {
            if len(v) != 2 {
                continue
            }

            valStr, ok := v[1].(string)
            if !ok {
                continue
            }

            var val float64
            fmt.Sscanf(valStr, "%f", &val)

            values[i] += val
        }
    }

    return values, timestamps, nil
}


// buildPayloadForPython формирует JSON payload для Python сервиса.
// timestamps — unix seconds (UTC), values — соответствующие hourly RPS.
func buildPayloadForPython(timestamps []int64, values []float64) (map[string]interface{}, error) {
    if len(timestamps) != len(values) {
        return nil, errors.New("timestamps and values length mismatch")
    }
    if len(timestamps) == 0 {
        return nil, errors.New("empty series")
    }
    tsStrings := make([]string, 0, len(timestamps))
    for _, t := range timestamps {
        tsStrings = append(tsStrings, time.Unix(t, 0).UTC().Format(time.RFC3339))
    }
    payload := map[string]interface{}{
        "timestamps": tsStrings,
        "values":     values,
    }
    return payload, nil
}

// CallSeasonalityService отправляет hourly ряд в Python endpoint /analyze и парсит ответ.
// Возвращает SeasonalData или ошибку.
func (s *ServiceImpl) CallSeasonalityService(ctx context.Context, timestamps []int64, values []float64) (SeasonalData, error) {
    var empty SeasonalData

    if len(timestamps) != len(values) {
        return empty, errors.New("timestamps and values length mismatch")
    }
    if len(timestamps) == 0 {
        return empty, errors.New("empty series")
    }

    // Минимальная история
    required := DefaultSeasonalPeriod * DefaultMinWeeks
    if len(timestamps) < required {
        return SeasonalData{
            IsSeasonal:  false,
            Slots168:    make([]bool, DefaultSeasonalPeriod),
            TrendFactor: 1.0,
            GlobalConf:  0.0,
            Notes:       fmt.Sprintf("insufficient data: need >= %d hourly points, got %d", required, len(timestamps)),
        }, nil
    }

    payload, err := buildPayloadForPython(timestamps, values)
    if err != nil {
        return empty, fmt.Errorf("build payload failed: %w", err)
    }

    bodyBytes, err := json.Marshal(payload)
    if err != nil {
        return empty, fmt.Errorf("json marshal failed: %w", err)
    }

    pythonURL := os.Getenv(DefaultPythonURLEnv)
    if pythonURL == "" {
        pythonURL = "http://python-service:5000/analyze"
    }

    req, err := http.NewRequestWithContext(ctx, http.MethodPost, pythonURL, bytes.NewReader(bodyBytes))
    if err != nil {
        return empty, fmt.Errorf("create request failed: %w", err)
    }
    req.Header.Set("Content-Type", "application/json")

    client := &http.Client{Timeout: 30 * time.Second}
    resp, err := client.Do(req)
    if err != nil {
        return empty, fmt.Errorf("http request failed: %w", err)
    }
    defer resp.Body.Close()

    if resp.StatusCode != http.StatusOK {
        var buf bytes.Buffer
        _, _ = buf.ReadFrom(resp.Body)
        return empty, fmt.Errorf("python service returned status %d: %s", resp.StatusCode, buf.String())
    }

    dec := json.NewDecoder(resp.Body)
    var respObj SeasonalData
    if err := dec.Decode(&respObj); err != nil {
        return empty, fmt.Errorf("decode response failed: %w", err)
    }

    // Нормализация полей ответа
    if respObj.Slots168 == nil || len(respObj.Slots168) != DefaultSeasonalPeriod {
        respObj.Slots168 = make([]bool, DefaultSeasonalPeriod)
    }
    if respObj.TrendFactor == 0 || respObj.TrendFactor != respObj.TrendFactor { // NaN check
        respObj.TrendFactor = 1.0
    }

    return respObj, nil
}

// Seasonality — основной метод: сам запрашивает агрегированный hourly ряд из Prometheus и вызывает Python.
// Вход:
//  - ctx
//  - p: проект (используем p.PrometheusURL и p.Name; также ожидаем, что в p добавлены AnalysisStart и AnalysisEnd типа time.Time)
// Возврат: SeasonalData
func (s *ServiceImpl) Seasonality(ctx context.Context, p pservice.Project) (SeasonalData, error) {
    // Проверки проекта
    if p.PrometheusURL == "" {
        return SeasonalData{}, errors.New("project PrometheusURL is empty")
    }
    // Ожидаем, что проект содержит AnalysisStart и AnalysisEnd (time.Time).
    // Пожалуйста, добавьте эти поля в pservice.Project:
    //   AnalysisStart time.Time
    //   AnalysisEnd   time.Time
    // Если их нет — вызывающий код должен передавать нужный интервал другим способом.
    start := p.AnalysisStart
    end := p.AnalysisEnd
    if start.IsZero() || end.IsZero() || !end.After(start) {
        return SeasonalData{}, errors.New("invalid analysis interval in project (AnalysisStart/AnalysisEnd)")
    }

    // Формируем PromQL: агрегируем по приложению (sum) и считаем hourly RPS.
    // Важно: у приложения должна быть метрика http_requests_total или аналогичная.
    // Здесь используем label job="<project.Name>" — при необходимости адаптируйте.
    promql := fmt.Sprintf(`sum(increase(http_requests_total{job="%s"}[1h])) / 3600`, p.Name)

    // Используем promQueryRange (реализован в normalize.go) с step=1h.
    promClient := &http.Client{Timeout: 30 * time.Second}
    values, timestamps, err := promQueryRangeSeasonal(promClient, p.PrometheusURL, promql, start, end, time.Hour)

	if err != nil {
        return SeasonalData{}, fmt.Errorf("prometheus query failed: %w", err)
    }
    if len(values) == 0 || len(timestamps) == 0 {
        return SeasonalData{
            IsSeasonal:  false,
            Slots168:    make([]bool, DefaultSeasonalPeriod),
            TrendFactor: 1.0,
            GlobalConf:  0.0,
            Notes:       "prometheus returned empty series for aggregated RPS",
        }, nil
    }

    // Вызов Python сервиса
    result, err := s.CallSeasonalityService(ctx, timestamps, values)
    if err != nil {
        return SeasonalData{}, fmt.Errorf("seasonality service call failed: %w", err)
    }

    // Можно здесь логировать result или сохранять в БД
    return result, nil
}
