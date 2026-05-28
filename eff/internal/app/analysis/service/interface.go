package service

import (
    "context"
    
    pservice "eff/internal/app/projects/domain"
    
)

type Service interface {
    Run(ctx context.Context, p pservice.Project) (string, error)
}
