package main

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	envoystore "github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

type readDurations struct {
	Total     float64 `json:"total"`
	Postgres  float64 `json:"postgres"`
	RoleClaim float64 `json:"role_claim"`
	Session   float64 `json:"session"`
}

type readTiming struct {
	mu sync.Mutex
	readDurations
}

func (t *readTiming) add(phase string, began time.Time) {
	seconds := time.Since(began).Seconds()
	t.mu.Lock()
	defer t.mu.Unlock()
	switch phase {
	case "postgres":
		t.Postgres += seconds
	case "role_claim":
		t.RoleClaim += seconds
	case "session":
		t.Session += seconds
	}
}

func (t *readTiming) result(began time.Time) *readDurations {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Total = time.Since(began).Seconds()
	result := t.readDurations
	return &result
}

type timingKey struct{}
type queryTimingKey struct{}

type samplerSQLTiming struct{}

func (samplerSQLTiming) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if _, ok := ctx.Value(timingKey{}).(*readTiming); !ok {
		return ctx
	}
	return context.WithValue(ctx, queryTimingKey{}, time.Now())
}

func (samplerSQLTiming) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	timing, ok := ctx.Value(timingKey{}).(*readTiming)
	if !ok {
		return
	}
	if began, ok := ctx.Value(queryTimingKey{}).(time.Time); ok {
		timing.add("postgres", began)
	}
}

type timedSamplerClaims struct {
	roles.ClaimStore
	timing *readTiming
}

func (c timedSamplerClaims) RoleClaim(ctx context.Context, role string) (envoystore.RoleClaim, error) {
	began := time.Now()
	defer c.timing.add("role_claim", began)
	return c.ClaimStore.RoleClaim(ctx, role)
}

type timedSamplerSessions struct {
	roles.SessionLookup
	timing *readTiming
}

func (s timedSamplerSessions) Holder(ctx context.Context, id string) (session.SessionEntry, error) {
	began := time.Now()
	defer s.timing.add("session", began)
	return s.SessionLookup.Holder(ctx, id)
}
