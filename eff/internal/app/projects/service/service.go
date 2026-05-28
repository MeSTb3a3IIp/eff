package service

import (
    "context"
    "errors"
    "time"

    "eff/internal/app/projects/repository"
    "eff/internal/app/projects/domain"
)

type Analysis interface {
    Run(ctx context.Context, p domain.Project) (string, error)
}

type ServiceImpl struct {
    repo     repository.Repository
    analysis Analysis
}

func New(repo repository.Repository, analysis Analysis) *ServiceImpl {
    return &ServiceImpl{
        repo:     repo,
        analysis: analysis,
    }
}

func (s *ServiceImpl) Create(ctx context.Context, p domain.Project) (int, error) {
    if p.Name == "" {
        return 0, errors.New("project name is required")
    }
    return s.repo.Create(ctx, p)
}

func (s *ServiceImpl) GetByID(ctx context.Context, userID, projectID int) (*domain.Project, error) {
    return s.repo.GetByID(ctx, userID, projectID)
}

func (s *ServiceImpl) List(ctx context.Context, userID int) ([]domain.Project, error) {
    return s.repo.List(ctx, userID)
}

func (s *ServiceImpl) Delete(ctx context.Context, userID, projectID int) error {
    return s.repo.Delete(ctx, userID, projectID)
}

func (s *ServiceImpl) SaveData(ctx context.Context, userID, projectID int, kubeconfig, promURL string, start, end time.Time) error {
    return s.repo.SaveData(ctx, userID, projectID, kubeconfig, promURL, start, end)
}


func (s *ServiceImpl) StartAnalysis(ctx context.Context, userID, projectID int) error {
    p, err := s.repo.GetByID(ctx, userID, projectID)
    if err != nil {
        return err
    }
    if p == nil {
        return errors.New("project not found")
    }

    if p.Kubeconfig == "" {
        return errors.New("project is not configured: kubeconfig is missing")
    }
    if p.PrometheusURL == "" {
        return errors.New("project is not configured: prometheus_url is missing")
    }

    // Если интервал не задан — ставим последние 7 дней
    if p.AnalysisStart.IsZero() || p.AnalysisEnd.IsZero() {
        now := time.Now().UTC()
        p.AnalysisEnd = now
        p.AnalysisStart = now.Add(-7 * 24 * time.Hour)
    }

    raw, err := s.analysis.Run(ctx, *p)
    if err != nil {
        return err
    }

    return s.repo.SaveRecommendations(ctx, userID, projectID, raw)
}
