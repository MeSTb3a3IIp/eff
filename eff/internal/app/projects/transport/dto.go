package transport

type CreateProjectDTO struct {
    Name string `json:"name"`
}

type SaveDataDTO struct {
    Kubeconfig    string `json:"kubeconfig"`
    PrometheusURL string `json:"prometheus_url"`
    AnalysisStart string `json:"analysis_start"`
    AnalysisEnd   string `json:"analysis_end"`
}
