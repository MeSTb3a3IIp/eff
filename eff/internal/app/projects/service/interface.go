package service

import (
    "context"
    "time"
    "eff/internal/app/projects/domain"
)

type Service interface {
    Create(ctx context.Context, p domain.Project) (int, error)
    GetByID(ctx context.Context, userID, projectID int) (*domain.Project, error)
    List(ctx context.Context, userID int) ([]domain.Project, error)
    Delete(ctx context.Context, userID, projectID int) error
    SaveData(ctx context.Context, userID, projectID int, kubeconfig, promURL string, start, end time.Time) error
    StartAnalysis(ctx context.Context, userID, projectID int) error
}
