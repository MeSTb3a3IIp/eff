package service

import (
    "context"
    "fmt"
    "math"
    "math/rand"
    "net/http"
    "os"
    "os/exec"
    "testing"
    "time"
)

// TestMain запускает Python сервис перед тестами и останавливает его после.
func TestMain(m *testing.M) {
    pythonScript := "./seasonal_service.py"

    if _, err := os.Stat(pythonScript); os.IsNotExist(err) {
        if os.Getenv("SEASONALITY_PYTHON_URL") == "" {
            fmt.Fprintln(os.Stderr, "warning: seasonal_service.py not found and SEASONALITY_PYTHON_URL not set; tests will try default URL")
        }
        code := m.Run()
        os.Exit(code)
    }

    cmd := exec.Command("python3", pythonScript)
    cmd.Stdout = os.Stdout
    cmd.Stderr = os.Stderr

    if err := cmd.Start(); err != nil {
        fmt.Fprintf(os.Stderr, "failed to start python service: %v\n", err)
        os.Exit(2)
    }

    readyURL := "http://127.0.0.1:5000/analyze"
    waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    if err := waitForHTTP(waitCtx, readyURL, 500*time.Millisecond); err != nil {
        _ = cmd.Process.Kill()
        fmt.Fprintf(os.Stderr, "python service not ready: %v\n", err)
        os.Exit(3)
    }

    os.Setenv("SEASONALITY_PYTHON_URL", "http://127.0.0.1:5000/analyze")

    code := m.Run()

    _ = cmd.Process.Kill()
    _ = cmd.Wait()

    os.Exit(code)
}

func waitForHTTP(ctx context.Context, url string, interval time.Duration) error {
    client := &http.Client{Timeout: 2 * time.Second}
    ticker := time.NewTicker(interval)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return ctx.Err()
        case <-ticker.C:
            resp, err := client.Get(url)
            if err == nil {
                resp.Body.Close()
                if resp.StatusCode >= 200 && resp.StatusCode < 600 {
                    return nil
                }
            }
        }
    }
}

func TestGenerateReportsAndWriteFiles(t *testing.T) {
    rand.Seed(42)

    start := time.Now().UTC().Add(-28 * 24 * time.Hour)
    ts5 := genTimestamps5min(start)

    type scenarioT struct {
        name       string
        containers []Container
        appRPS5    []float64
    }

    var scenarios []scenarioT

    // stable_nonseasonal
    {
        containers, appRPS := makeAppContainersIndependent(
            ts5,
            []func(int) []float64{
                func(n int) []float64 { return genStableRPS(n, 1000.0) },
                func(n int) []float64 { return genStableRPS(n, 1000.0) },
                func(n int) []float64 { return genStableRPS(n, 1000.0) },
                func(n int) []float64 { return genStableRPS(n, 1000.0) },
            },
            []float64{200.0, 200.0, 200.0, 200.0},
            false,
        )
        scenarios = append(scenarios, scenarioT{"stable_nonseasonal", containers, appRPS})
    }

    // stable_seasonal
    {
        containers, appRPS := makeAppContainersIndependent(
            ts5,
            []func(int) []float64{
                func(n int) []float64 { return genSeasonalRPS(n, 10000.0, 2000.0) },
                func(n int) []float64 { return genSeasonalRPS(n, 8000.0, 1500.0) },
                func(n int) []float64 { return genSeasonalRPS(n, 4000.0, 1000.0) },
                func(n int) []float64 { return genStableRPS(n, 500.0) },
            },
            []float64{800.0, 800.0, 800.0, 800.0},
            false,
        )
        scenarios = append(scenarios, scenarioT{"stable_seasonal", containers, appRPS})
    }

    // unstable_nonseasonal
    {
        containers, appRPS := makeAppContainersIndependent(
            ts5,
            []func(int) []float64{
                func(n int) []float64 { return genNoisyRPS(n, 1000.0) },
                func(n int) []float64 { return genNoisyRPS(n, 800.0) },
                func(n int) []float64 { return genNoisyRPS(n, 500.0) },
                func(n int) []float64 { return genStableRPS(n, 200.0) },
            },
            []float64{400.0, 300.0, 200.0, 150.0},
            true,
        )
        scenarios = append(scenarios, scenarioT{"unstable_nonseasonal", containers, appRPS})
    }

    // unstable_seasonal
    {
        containers, appRPS := makeAppContainersIndependent(
            ts5,
            []func(int) []float64{
                func(n int) []float64 { return genSeasonalRPS(n, 10000.0, 2000.0) },
                func(n int) []float64 { return genNoisyRPS(n, 3000.0) },
                func(n int) []float64 { return genSeasonalRPS(n, 6000.0, 1500.0) },
                func(n int) []float64 { return genNoisyRPS(n, 800.0) },
            },
            []float64{800.0, 300.0, 800.0, 400.0},
            true,
        )
        scenarios = append(scenarios, scenarioT{"unstable_seasonal", containers, appRPS})
    }

    if err := os.MkdirAll("test_outputs", 0755); err != nil {
        t.Fatalf("mkdir failed: %v", err)
    }

    svc := NewServiceImpl()

    for _, sc := range scenarios {
        sc := sc
        t.Run(sc.name, func(t *testing.T) {
            hourTs, hourVals := aggregateHourlyFrom5minMean(ts5, sc.appRPS5)

            if len(hourVals) != 28*24 {
                t.Fatalf("unexpected hourly length: got %d, want %d", len(hourVals), 28*24)
            }

            ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
            defer cancel()

            var seasonal SeasonalData
            var err error
            backoff := 1 * time.Second
            maxBackoff := 8 * time.Second
            attempts := 0
            for {
                attempts++
                seasonal, err = svc.CallSeasonalityService(ctx, hourTs, hourVals)
                if err == nil {
                    break
                }
                if ctx.Err() != nil {
                    t.Fatalf("CallSeasonalityService failed after %d attempts: %v", attempts, err)
                }
                t.Logf("seasonality call attempt %d failed: %v; retrying in %s", attempts, err, backoff)
                time.Sleep(backoff)
                backoff *= 2
                if backoff > maxBackoff {
                    backoff = maxBackoff
                }
            }

            projectStart := start
            projectEnd := start.Add(28 * 24 * time.Hour)

            reportText, err := AnalyzeStability(sc.containers, seasonal, sc.name, projectStart, projectEnd)
            if err != nil {
                t.Fatalf("AnalyzeStability failed: %v", err)
            }

            outPath := fmt.Sprintf("test_outputs/%s.txt", sc.name)
            if err := os.WriteFile(outPath, []byte(reportText), 0644); err != nil {
                t.Fatalf("write file failed: %v", err)
            }
            t.Logf("wrote %s", outPath)
        })
    }
}

// ----------------- helpers -----------------

func genTimestamps5min(start time.Time) []int64 {
    points := 12 * 24 * 28
    ts := make([]int64, points)
    for i := 0; i < points; i++ {
        ts[i] = start.Add(time.Duration(i) * 5 * time.Minute).Unix()
    }
    return ts
}

func makeAppContainersIndependent(ts []int64, rpsFuncs []func(int) []float64, cpuBases []float64, unstable bool) ([]Container, []float64) {
    n := len(ts)
    containers := make([]Container, 0, len(rpsFuncs))
    appRPS := make([]float64, n)

    for i, f := range rpsFuncs {
        rps := f(n)

        var cpu []float64
        var mem []float64

        if unstable {
            cpu = genUnstableCPU(n, cpuBases[i])
            mem = genUnstableMem(n, 128.0+float64(i)*16.0)
        } else {
            cpu = genConstantCPU(n, cpuBases[i])
            mem = genConstantMem(n, 128.0+float64(i)*16.0)
        }

        cont := Container{
            ContainerName:  fmt.Sprintf("svc-%d", i+1),
            CPUUsage:       cpu,
            MemoryUsage:    mem,
            Throttling:     make([]float64, n),
            OOMKills:       make([]float64, n),
            CPULimit:       cpuBases[i] * 2.0,
            MemoryLimit:    512.0 + float64(i)*64.0,
            CPURequest:     cpuBases[i] * 0.5,
            MemoryRequest:  128.0 + float64(i)*16.0,
            Timestamps:     ts,
        }

        containers = append(containers, cont)

        for j := 0; j < n; j++ {
            appRPS[j] += rps[j]
        }
    }

    return containers, appRPS
}

func aggregateHourlyFrom5minMean(ts5 []int64, vals5 []float64) ([]int64, []float64) {
    if len(ts5) == 0 || len(vals5) == 0 {
        return nil, nil
    }
    pointsPerHour := 12
    hours := len(vals5) / pointsPerHour
    hourTs := make([]int64, 0, hours)
    hourVals := make([]float64, 0, hours)
    for h := 0; h < hours; h++ {
        sum := 0.0
        for j := 0; j < pointsPerHour; j++ {
            sum += vals5[h*pointsPerHour+j]
        }
        hourTs = append(hourTs, ts5[h*pointsPerHour])
        hourVals = append(hourVals, sum/float64(pointsPerHour))
    }
    return hourTs, hourVals
}

// ----------------- synthetic series generators -----------------

// stable: ±10%
func genStableRPS(points int, base float64) []float64 {
    out := make([]float64, points)
    for i := 0; i < points; i++ {
        out[i] = math.Max(0.0, base+rand.NormFloat64()*(0.1*base))
    }
    return out
}

// noisy: ±50%
func genNoisyRPS(points int, base float64) []float64 {
    out := make([]float64, points)
    for i := 0; i < points; i++ {
        out[i] = math.Max(0.0, base+rand.NormFloat64()*(0.5*base))
    }
    return out
}

// seasonal: ±10%
func genSeasonalRPS(points int, peak float64, base float64) []float64 {
    out := make([]float64, points)
    pointsPerDay := 12 * 24
    for i := 0; i < points; i++ {
        phase := float64(i%pointsPerDay) / float64(pointsPerDay)
        daily := base + (peak-base)*(0.5*(math.Sin(2*math.Pi*phase)+1.0))
        day := (i / pointsPerDay) % 7
        if day == 0 || day == 6 {
            daily *= 0.6
        }
        out[i] = math.Max(0.0, daily+rand.NormFloat64()*(0.1*daily))
    }
    return out
}

// stable CPU: ±2%
func genConstantCPU(points int, baseMilli float64) []float64 {
    out := make([]float64, points)
    for i := 0; i < points; i++ {
        out[i] = math.Max(0.0, baseMilli+rand.NormFloat64()*(0.02*baseMilli))
    }
    return out
}

// stable MEM: ±5 MiB
func genConstantMem(points int, baseMiB float64) []float64 {
    out := make([]float64, points)
    for i := 0; i < points; i++ {
        out[i] = math.Max(0.0, baseMiB+rand.NormFloat64()*5.0)
    }
    return out
}

// unstable CPU: ±50%
func genUnstableCPU(points int, baseMilli float64) []float64 {
    out := make([]float64, points)
    for i := 0; i < points; i++ {
        out[i] = math.Max(0.0, baseMilli+rand.NormFloat64()*(0.5*baseMilli))
    }
    return out
}

// unstable MEM: ±50%
func genUnstableMem(points int, baseMiB float64) []float64 {
    out := make([]float64, points)
    for i := 0; i < points; i++ {
        out[i] = math.Max(0.0, baseMiB+rand.NormFloat64()*(0.5*baseMiB))
    }
    return out
}
