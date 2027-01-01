package main

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	envoystore "github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

type delayedSamplerHolder struct {
	roles.Windows
	fail bool
}

func (h delayedSamplerHolder) RoleClaim(ctx context.Context, _ string) (envoystore.RoleClaim, error) {
	select {
	case <-time.After(5 * time.Millisecond):
		return envoystore.RoleClaim{HolderSessionID: "ses_writer"}, nil
	case <-ctx.Done():
		return envoystore.RoleClaim{}, ctx.Err()
	}
}

func (h delayedSamplerHolder) Holder(ctx context.Context, _ string) (session.SessionEntry, error) {
	if h.fail {
		<-ctx.Done()
		return session.SessionEntry{}, ctx.Err()
	}
	select {
	case <-time.After(5 * time.Millisecond):
		return session.SessionEntry{UpdatedAt: time.Now().UnixMilli(), SelfSubscribed: true}, nil
	case <-ctx.Done():
		return session.SessionEntry{}, ctx.Err()
	}
}

func (delayedSamplerHolder) LastSeenEntry(context.Context, string) session.SessionEntry {
	return session.SessionEntry{}
}

func TestSamplerMeasuresTheAuthoritativeReadIncludingUnavailable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
		 values ('TT-1', 'TT', 1, 'Test', 'role:reviewer', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
		return events.NewBroker().QueueAppend(batch, model.Event{
			IssueKey: new("TT-1"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: "ses_writer"},
			Payload: model.ChildStatusEventPayload{ChildKey: "TT-child", From: "todo", To: "done"},
		}, func(model.Event) {})
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = samplerSQLTiming{}
	})
	for _, fail := range []bool{false, true} {
		holder := delayedSamplerHolder{fail: fail}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		got := readOldest(ctx, outbox.Deps{Store: database, RoleClaims: holder, Sessions: holder})
		cancel()
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			State string             `json:"state"`
			Times map[string]float64 `json:"read_duration_seconds"`
		}
		if err := json.Unmarshal(encoded, &record); err != nil {
			t.Fatal(err)
		}
		wantState := "owed"
		if fail {
			wantState = "unavailable"
		}
		if record.State != wantState || len(record.Times) != 4 {
			t.Fatalf("authoritative reading = %s, want %s with all four durations", encoded, wantState)
		}
		for _, phase := range []string{"total", "postgres", "role_claim", "session"} {
			value := record.Times[phase]
			if value <= 0 || math.IsNaN(value) || math.IsInf(value, 0) {
				t.Errorf("%s duration = %v in %s", phase, value, encoded)
			}
		}
		if record.Times["role_claim"] < 0.005 || record.Times["session"] < 0.005 || record.Times["total"] < 0.01 {
			t.Errorf("durations omit reader wait: %s", encoded)
		}
	}
}
