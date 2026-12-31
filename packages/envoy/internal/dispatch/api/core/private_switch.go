package core

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// PrivateSwitches is what this process knows of the projects that go private.
type PrivateSwitches interface {
	Compared() bool
	Lost(project string, revision int64) bool
	Missing(project string, revision int64, sinceClick time.Duration) []string
}

// RowRules answers, inside the transaction that makes a project private and before it locks the
// project, why the database's row rules do not hide that project's rows: an empty refusal means
// they do.
type RowRules func(ctx context.Context, tx pgx.Tx) (refusal string, err error)
