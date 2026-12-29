package main

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	lookEvery    = 2 * time.Second
	lookLate     = 4 * time.Second
	rowOverdue   = 8 * time.Second
	hubPart      = "hub"
	cutSignedIn  = "broker: the login that cuts NATS connections signed in"
	cutOfOne     = "broker: cut a NATS connection"
	overdueWrite = "broker: NATS connections of an ended right are not known to be gone"
)

type cutMetrics struct{}

func newCutMetrics(registry *metrics.Registry) *cutMetrics { return &cutMetrics{} }

type cutLooks struct {
	ends    ends.Store
	label   func(kind, id string) string
	ask     func(ctx context.Context, rows []closer.Row) (closer.Report, error)
	clock   clock.Clock
	metrics *cutMetrics
	overdue map[int64]bool
}

func (l *cutLooks) look(ctx context.Context) error { return errors.New("not built") }

func (l *cutLooks) tell(cut closer.Cut) {}

type connectionCut struct{}

func newConnectionCut(cfg config.NATSCallout, login *loginDatabase, pool *pgxpool.Pool, registry *metrics.Registry) (*connectionCut, error) {
	return &connectionCut{}, nil
}

func (c *connectionCut) run(ctx context.Context) {}
