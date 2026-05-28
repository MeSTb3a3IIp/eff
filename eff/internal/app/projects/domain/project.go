package domain

import "time"

type Project struct {
    ID              int       `json:"id"`
    UserID          int       `json:"user_id"`
    Name            string    `json:"name"`
    Kubeconfig      string    `json:"kubeconfig,omitempty"`
    PrometheusURL   string    `json:"prometheus_url,omitempty"`
    AnalysisStart   time.Time `json:"analysis_start,omitempty"`
    AnalysisEnd     time.Time `json:"analysis_end,omitempty"`
    Recommendations string    `json:"recommendations,omitempty"`
}
