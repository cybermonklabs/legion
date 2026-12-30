// Package serviceends holds the pods and the Google accounts that the operator ended.
package serviceends

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	KindPod     = "pod"
	KindAccount = "service"
)

type Store struct {
	Pool *pgxpool.Pool
}

type Origin struct {
	Pod     string
	Account string
	Issued  time.Time
}

type End struct {
	Kind   string
	Record string
	Reason string
	By     string
	At     time.Time
}

var ErrEnded = errors.New("serviceends: the operator has ended this pod or this account's tokens")

func (s Store) Ended(ctx context.Context, origins ...Origin) ([]bool, error) {
	return make([]bool, len(origins)), nil
}

func Admit(ctx context.Context, tx pgx.Tx, origins ...Origin) error { return nil }

func StoreEnd(ctx context.Context, tx pgx.Tx, end End) (at time.Time, err error) {
	return time.Unix(0, 0), nil
}

func AddEnrollments(ctx context.Context, tx pgx.Tx, end End, ended int) (total int64, err error) {
	return 0, nil
}

func EndedSQL(pod, account, issued string) string { return "false" }

func LoginOrigin(account, podUID string, expires time.Time, skew time.Duration) Origin {
	return Origin{}
}
