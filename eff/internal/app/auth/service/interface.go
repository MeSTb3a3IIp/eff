package service

import (
    "context"
)

type Service interface {
    Register(ctx context.Context, email, password string) (int, error)
    Login(ctx context.Context, email, password string) (string, error) // возвращает JWT
    ParseToken(token string) (int, error)                             // userID
}