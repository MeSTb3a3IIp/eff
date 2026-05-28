package repository

import (
    "context"
    "eff/internal/app/projects/domain"
    "time"
)

type Repository interface {
    Create(ctx context.Context, p domain.Project) (int, error)
    GetByID(ctx context.Context, userID, projectID int) (*domain.Project, error)
    List(ctx context.Context, userID int) ([]domain.Project, error)
    Delete(ctx context.Context, userID, projectID int) error
    SaveData(ctx context.Context, userID, projectID int, kubeconfig, promURL string, start, end time.Time) error
    SaveRecommendations(ctx context.Context, userID, projectID int, recommendations string) error
}
