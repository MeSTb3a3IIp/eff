package service

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "log"
    "net/http"
    "net/url"
    "path"
    "sort"
    "strconv"
    "strings"
    "time"

    pservice "eff/internal/app/projects/domain"

    corev1 "k8s.io/api/core/v1"
    metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
    "k8s.io/client-go/kubernetes"
    "k8s.io/client-go/rest"
    "k8s.io/client-go/tools/clientcmd"
)

//
// stability normalization + prometheus helpers
// Этот файл содержит реализацию normalize и вспомогательных функций для
// безопасного и детерминированного извлечения/агрегации рядов из Prometheus.
//
// Цель изменений:
//  - не ломать вход/выход normalize (ввод: project window, вывод: агрегированные Container),
//  - внутри promQueryRange корректно обрабатывать несколько series, логировать параметры,
//    и возвращать агрегированный ряд (merge по timestamp) вместо слепого выбора Result[0].
//  - сохранить семантику фильтрации контейнеров, но устранить ложные "short history" из-за
//    выбора неправильной series или несогласованного step/start/end.
//

// -----------------------------
// Kubernetes config helper
// -----------------------------
func buildKubeConfig(kubeconfig string) (*rest.Config, error) {
    return clientcmd.RESTConfigFromKubeConfig([]byte(kubeconfig))
}

// -----------------------------
// containerSource and listing
// -----------------------------
type containerSource struct {
    Namespace     string
    PodName       string
    ContainerName string
}

func listAllContainers(ctx context.Context, client *kubernetes.Clientset) ([]containerSource, error) {
    pods, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
    if err != nil {
        return nil, err
    }

    var out []containerSource
    for _, pod := range pods.Items {
        for _, c := range pod.Spec.Containers {
            out = append(out, containerSource{
                Namespace:     pod.Namespace,
                PodName:       pod.Name,
                ContainerName: c.Name,
            })
        }
    }
    return out, nil
}

// -----------------------------
// resources extraction
// -----------------------------
func getContainerResources(
    ctx context.Context,
    client *kubernetes.Clientset,
    src containerSource,
) (cpuReq, memReq, cpuLim, memLim float64, err error) {

    pod, err := client.CoreV1().Pods(src.Namespace).Get(ctx, src.PodName, metav1.GetOptions{})
    if err != nil {
        return 0, 0, 0, 0, err
    }

    for _, c := range pod.Spec.Containers {
        if c.Name != src.ContainerName {
            continue
        }

        if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
            cpuReq = float64(q.MilliValue())
        }
        if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
            memReq = float64(q.Value()) / (1024 * 1024)
        }

        if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
            cpuLim = float64(q.MilliValue())
        }
        if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
            memLim = float64(q.Value()) / (1024 * 1024)
        }

        break
    }

    return cpuReq, memReq, cpuLim, memLim, nil
}

// -----------------------------
// Prometheus range query + parsing
// -----------------------------
type promRangeResponse struct {
    Status string `json:"status"`
    Data   struct {
        ResultType string           `json:"resultType"`
        Result     []promTimeSeries `json:"result"`
    } `json:"data"`
}

type promTimeSeries struct {
    Metric map[string]string `json:"metric"`
    Values [][]interface{}   `json:"values"`
}

// promQueryRange выполняет запрос range к Prometheus и возвращает агрегированный ряд.
// Если Prometheus вернул несколько series, мы аккумулируем их по timestamp (merge).
// Возвращаемые значения:
//  - values: []float64 (значения, агрегированные по timestamp, упорядоченные по времени)
//  - timestamps: []int64 (соответствующие unix seconds)
//  - error
//
// Логируем параметры запроса и краткую информацию о результатах для отладки.
func promQueryRange(
    client *http.Client,
    baseURL string,
    query string,
    start, end time.Time,
    step time.Duration,
) ([]float64, []int64, error) {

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

    // Логируем параметры запроса
    log.Printf("promQueryRange: query=%q start=%s end=%s step=%s url=%s",
        query, start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), step.String(), u.String())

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
        // нет series
        log.Printf("promQueryRange: no series returned for query=%q", query)
        return nil, nil, nil
    }

    // Логируем сколько series вернулось и их метки
    log.Printf("promQueryRange: series_count=%d for query=%q", len(pr.Data.Result), query)
    for i, s := range pr.Data.Result {
        log.Printf("  series[%d] labels=%v points=%d", i, s.Metric, len(s.Values))
    }

    // Для каждого series парсим точки и затем агрегируем (merge) по timestamp
    // Используем map[timestamp]sum для аккумулирования
    acc := make(map[int64]float64, 0)
    for _, series := range pr.Data.Result {
        for _, v := range series.Values {
            if len(v) != 2 {
                continue
            }
            // timestamp может быть float64 (секунды)
            var tsInt int64
            switch t := v[0].(type) {
            case float64:
                tsInt = int64(t)
            case string:
                if f, err := strconv.ParseFloat(t, 64); err == nil {
                    tsInt = int64(f)
                } else {
                    continue
                }
            default:
                continue
            }

            // value обычно приходит как string
            var val float64
            switch vv := v[1].(type) {
            case string:
                if parsed, err := strconv.ParseFloat(vv, 64); err == nil {
                    val = parsed
                } else {
                    // если не парсится — пропускаем
                    continue
                }
            case float64:
                val = vv
            default:
                // неизвестный тип — пропускаем
                continue
            }

            acc[tsInt] += val
        }
    }

    // Собираем и сортируем timestamps
    if len(acc) == 0 {
        return nil, nil, nil
    }
    keys := make([]int64, 0, len(acc))
    for k := range acc {
        keys = append(keys, k)
    }
    sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

    vals := make([]float64, len(keys))
    for i, k := range keys {
        vals[i] = acc[k]
    }
    return vals, keys, nil
}

// -----------------------------
// PromQL builders
// -----------------------------
func qCPU(c containerSource) string {
    return fmt.Sprintf(
        `rate(container_cpu_usage_seconds_total{namespace="%s",pod="%s",container="%s"}[5m]) * 1000`,
        c.Namespace, c.PodName, c.ContainerName,
    )
}

func qMem(c containerSource) string {
    return fmt.Sprintf(
        `container_memory_working_set_bytes{namespace="%s",pod="%s",container="%s"} / 1024 / 1024`,
        c.Namespace, c.PodName, c.ContainerName,
    )
}

func qTh(c containerSource) string {
    return fmt.Sprintf(
        `rate(container_cpu_cfs_throttled_seconds_total{namespace="%s",pod="%s",container="%s"}[5m]) * 100`,
        c.Namespace, c.PodName, c.ContainerName,
    )
}

func qOOM(c containerSource) string {
    return fmt.Sprintf(
        `increase(container_oom_events_total{namespace="%s",pod="%s",container="%s"}[1h])`,
        c.Namespace, c.PodName, c.ContainerName,
    )
}

// -----------------------------
// mergeByTimestamp (unchanged)
// -----------------------------
func mergeByTimestamp(baseVals []float64, baseTs []int64, addVals []float64, addTs []int64) ([]float64, []int64) {
    if len(baseTs) == 0 && len(addTs) == 0 {
        return nil, nil
    }

    m := make(map[int64]float64, len(baseTs)+len(addTs))
    for i, ts := range baseTs {
        if i < len(baseVals) {
            m[ts] += baseVals[i]
        }
    }
    for i, ts := range addTs {
        if i < len(addVals) {
            m[ts] += addVals[i]
        }
    }

    keys := make([]int64, 0, len(m))
    for k := range m {
        keys = append(keys, k)
    }
    sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

    vals := make([]float64, len(keys))
    for i, k := range keys {
        vals[i] = m[k]
    }
    return vals, keys
}

// -----------------------------
// Filters and snapshots
// -----------------------------
const (
    minPointsForHistory = 24
    allZeroThreshold    = 1e-6
)

var (
    namespaceBlacklist = map[string]bool{
        "kube-system":     true,
        "kube-public":     true,
        "kube-node-lease": true,
    }
    containerNameBlacklist = []string{
        "node-exporter", "kindnet", "coredns", "metrics-server", "prometheus", "pushgateway",
        "local-path-provisioner", "alertmanager", "kube-state-metrics", "fluentd", "filebeat",
        "nginx-ingress", "traefik", "calico", "weave", "istio-proxy",
    }
)

// metricsSnapshot теперь хранит отдельные timestamps для CPU и MEM,
// чтобы не смешивать разные временные оси.
type metricsSnapshot struct {
    CPU   []float64
    Mem   []float64
    TsCPU []int64
    TsMem []int64
}

func namespaceAllowed(ns string) (bool, string) {
    if ns == "" {
        return true, ""
    }
    if namespaceBlacklist[ns] {
        return false, "namespace blacklisted"
    }
    return true, ""
}

func nameAllowed(containerName string) (bool, string) {
    if containerName == "" {
        return true, ""
    }
    lower := strings.ToLower(containerName)
    for _, pat := range containerNameBlacklist {
        if strings.Contains(lower, strings.ToLower(pat)) {
            return false, "container name blacklisted"
        }
    }
    return true, ""
}

func hasMetrics(cpu []float64, mem []float64, cpuTs []int64, memTs []int64) (bool, string) {
    if len(cpu) > 0 || len(mem) > 0 {
        return true, ""
    }
    if len(cpuTs) > 0 || len(memTs) > 0 {
        return false, "no metric values (timestamps present but values missing)"
    }
    return false, "no metrics"
}

func isAllZero(cpu []float64, mem []float64, thresh float64) (bool, string) {
    allZero := func(arr []float64) bool {
        if len(arr) == 0 {
            return true
        }
        for _, v := range arr {
            if v > thresh {
                return false
            }
        }
        return true
    }
    if allZero(cpu) && allZero(mem) {
        return true, "all-zero metrics"
    }
    return false, ""
}

func hasSufficientHistory(cpuTs []int64, memTs []int64, minPoints int) (bool, string) {
    maxPoints := len(cpuTs)
    if len(memTs) > maxPoints {
        maxPoints = len(memTs)
    }
    if maxPoints < minPoints {
        return false, fmt.Sprintf("short history (%d points)", maxPoints)
    }
    return true, ""
}

// filterContainers: фильтрует источники и собирает snapshot.
// Важное изменение: promQueryRange теперь возвращает агрегированный ряд (merge всех series),
// и мы сохраняем отдельные timestamps для CPU и MEM.
func filterContainers(ctx context.Context, client *kubernetes.Clientset, promClient *http.Client, promBase string, sources []containerSource, start, end time.Time, step time.Duration) ([]containerSource, map[string]metricsSnapshot) {
    out := make([]containerSource, 0, len(sources))
    metricsMap := make(map[string]metricsSnapshot, len(sources))

    for _, s := range sources {
        // 1) Namespace filter
        if ok, reason := namespaceAllowed(s.Namespace); !ok {
            log.Printf("filterContainers: skip %s/%s/%s -> %s", s.Namespace, s.PodName, s.ContainerName, reason)
            continue
        }

        // 2) Name filter
        if ok, reason := nameAllowed(s.ContainerName); !ok {
            log.Printf("filterContainers: skip %s/%s/%s -> %s", s.Namespace, s.PodName, s.ContainerName, reason)
            continue
        }

        // 3) Metrics presence filter
        cpuVals, cpuTs, errCPU := promQueryRange(promClient, promBase, qCPU(s), start, end, step)
        if errCPU != nil {
            log.Printf("filterContainers: promQueryRange CPU error for %s/%s/%s: %v", s.Namespace, s.PodName, s.ContainerName, errCPU)
            continue
        }
        memVals, memTs, errMem := promQueryRange(promClient, promBase, qMem(s), start, end, step)
        if errMem != nil {
            log.Printf("filterContainers: promQueryRange MEM error for %s/%s/%s: %v", s.Namespace, s.PodName, s.ContainerName, errMem)
            continue
        }

        if ok, reason := hasMetrics(cpuVals, memVals, cpuTs, memTs); !ok {
            log.Printf("filterContainers: skip %s/%s/%s -> %s", s.Namespace, s.PodName, s.ContainerName, reason)
            continue
        }

        // 4) (опционально) activity filter — закомментировано, можно включить при желании
        /*
            if ok, reason := isAllZero(cpuVals, memVals, allZeroThreshold); ok {
                log.Printf("filterContainers: skip %s/%s/%s -> %s", s.Namespace, s.PodName, s.ContainerName, reason)
                continue
            }
        */

        // 5) History length filter
        if ok, reason := hasSufficientHistory(cpuTs, memTs, minPointsForHistory); !ok {
            log.Printf("filterContainers: skip %s/%s/%s -> %s", s.Namespace, s.PodName, s.ContainerName, reason)
            continue
        }

        // Прошёл все фильтры — добавляем в выход и сохраняем snapshot
        out = append(out, s)
        key := fmt.Sprintf("%s/%s/%s", s.Namespace, s.PodName, s.ContainerName)
        metricsMap[key] = metricsSnapshot{
            CPU:   cpuVals,
            Mem:   memVals,
            TsCPU: cpuTs,
            TsMem: memTs,
        }
    }

    return out, metricsMap
}

// -----------------------------
// normalize (главная функция)
// -----------------------------
func (s *ServiceImpl) normalize(ctx context.Context, p pservice.Project) ([]Container, error) {
    log.Printf("normalize: start project=%d name=%q", p.ID, p.Name)

    if p.Kubeconfig == "" || p.PrometheusURL == "" {
        return nil, errors.New("project is not configured")
    }

    // Kubernetes client
    cfg, err := buildKubeConfig(p.Kubeconfig)
    if err != nil {
        return nil, err
    }
    k8s, err := kubernetes.NewForConfig(cfg)
    if err != nil {
        return nil, err
    }

    // list containers
    sources, err := listAllContainers(ctx, k8s)
    if err != nil {
        return nil, err
    }
    log.Printf("normalize: found %d container sources", len(sources))

    // Prometheus client
    prom := &http.Client{Timeout: 30 * time.Second}

    // project window (fallback last 7 days)
    start := p.AnalysisStart
    end := p.AnalysisEnd
    if start.IsZero() || end.IsZero() || !end.After(start) {
        end = time.Now().UTC()
        start = end.Add(-7 * 24 * time.Hour)
    }
    // default step (configurable). Keep 5m for sizing, but it's safe because promQueryRange merges series.
    step := 5 * time.Minute

    // filter and snapshot
    sources, metricsMap := filterContainers(ctx, k8s, prom, p.PrometheusURL, sources, start, end, step)
    log.Printf("normalize: after filters %d container sources remain", len(sources))

    // aggregate by container name
    containers := map[string]*Container{}

    for _, src := range sources {
        // resources
        cpuReq, memReq, cpuLim, memLim, err := getContainerResources(ctx, k8s, src)
        if err != nil {
            log.Printf("normalize: getContainerResources error for %s/%s/%s: %v", src.Namespace, src.PodName, src.ContainerName, err)
            continue
        }

        key := fmt.Sprintf("%s/%s/%s", src.Namespace, src.PodName, src.ContainerName)

        var cpu []float64
        var tsCPU []int64
        var mem []float64
        var tsMem []int64

        if snap, ok := metricsMap[key]; ok {
            cpu = snap.CPU
            tsCPU = snap.TsCPU
            mem = snap.Mem
            tsMem = snap.TsMem
        } else {
            // fallback: query directly (should be rare because filterContainers already queried)
            cpu, tsCPU, _ = promQueryRange(prom, p.PrometheusURL, qCPU(src), start, end, step)
            mem, tsMem, _ = promQueryRange(prom, p.PrometheusURL, qMem(src), start, end, step)
        }

        // aggregate by container name
        c, ok := containers[src.ContainerName]
        if !ok {
            c = &Container{ContainerName: src.ContainerName}
            containers[src.ContainerName] = c
        }

        c.CPULimit += cpuLim
        c.MemoryLimit += memLim
        c.CPURequest += cpuReq
        c.MemoryRequest += memReq

        // debug merge info
        if len(c.Timestamps) > 0 {
            log.Printf("normalize: merging container=%s existingPoints=%d newCPUPoints=%d newMemPoints=%d",
                src.ContainerName, len(c.Timestamps), len(tsCPU), len(tsMem))
        }

        // merge CPU and MEM into container-level series (mergeByTimestamp handles alignment)
        c.CPUUsage, c.Timestamps = mergeByTimestamp(c.CPUUsage, c.Timestamps, cpu, tsCPU)
        c.MemoryUsage, c.Timestamps = mergeByTimestamp(c.MemoryUsage, c.Timestamps, mem, tsMem)

        // throttling and oom: query per source and merge
        th, tsTh, _ := promQueryRange(prom, p.PrometheusURL, qTh(src), start, end, step)
        oom, tsOOM, _ := promQueryRange(prom, p.PrometheusURL, qOOM(src), start, end, step)
        c.Throttling, c.Timestamps = mergeByTimestamp(c.Throttling, c.Timestamps, th, tsTh)
        c.OOMKills, c.Timestamps = mergeByTimestamp(c.OOMKills, c.Timestamps, oom, tsOOM)
    }

    // convert map -> slice
    var out []Container
    for _, c := range containers {
        out = append(out, *c)
    }

    log.Printf("normalize: finished, containers=%d", len(out))
    return out, nil
}
