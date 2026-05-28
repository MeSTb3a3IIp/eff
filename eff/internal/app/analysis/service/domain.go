package service

type Container struct {
    ContainerName string

    CPUUsage    []float64 // временной ряд CPU usage (милликоры)
    MemoryUsage []float64 // временной ряд RAM usage (MiB)
    Throttling  []float64 // %
    OOMKills    []float64 // счётчик/инкременты

    CPULimit      float64 // milliCPU
    MemoryLimit   float64 // MiB
    CPURequest    float64 // milliCPU
    MemoryRequest float64 // MiB

    Timestamps []int64 // unix timestamps
}
