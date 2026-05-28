-- +goose Up
CREATE TABLE IF NOT EXISTS projects (
    id SERIAL PRIMARY KEY,
    user_id INT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,

    kubeconfig TEXT NULL,
    prometheus_url TEXT NULL,

    analysis_start TIMESTAMP NULL,
    analysis_end TIMESTAMP NULL,

    recommendations TEXT NULL
);

-- +goose Down
DROP TABLE IF EXISTS projects;
