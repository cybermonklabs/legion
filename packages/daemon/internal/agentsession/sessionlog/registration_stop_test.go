package sessionlog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRegisterExecutorKeepsEveryIncarnation(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	firstID, secondID := uuid.New(), uuid.New()
	firstDir, secondDir := uuid.New(), uuid.New()
	first := Registration{
		Executor: Executor{ID: "registration-test", URL: "http://first", Token: "first", Incarnation: firstID},
		HostRef:  "host:m1:b1", Evidence: "reaper", RecordDirID: firstDir,
	}
	second := Registration{
		Executor: Executor{ID: first.ID, URL: "http://second", Token: "second", Incarnation: secondID},
		HostRef:  "host:m1:b2", Evidence: "reaper", RecordDirID: secondDir,
	}
	for _, reg := range []Registration{first, second} {
		got, err := l.RegisterExecutor(ctx, reg)
		if err != nil || got != reg.Incarnation {
			t.Fatalf("register %s: got %s, %v", reg.Incarnation, got, err)
		}
	}
	if got, err := l.ResolveExecutor(ctx, first.ID); err != nil || got != second.Executor {
		t.Fatalf("current registration: %+v, %v; want %+v", got, err, second.Executor)
	}
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		rows, err := tx.Query(ctx, pg.Read(`select incarnation, host_ref, record_dir_id from executor_incarnations where executor_id = $1`, first.ID))
		if err != nil {
			return err
		}
		defer rows.Close()
		got := map[uuid.UUID]struct {
			host string
			dir  uuid.UUID
		}{}
		for rows.Next() {
			var id, dir uuid.UUID
			var host string
			if err := rows.Scan(&id, &host, &dir); err != nil {
				return err
			}
			got[id] = struct {
				host string
				dir  uuid.UUID
			}{host, dir}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(got) != 2 || got[firstID].host != first.HostRef || got[firstID].dir != firstDir || got[secondID].host != second.HostRef || got[secondID].dir != secondDir {
			t.Errorf("the earlier incarnation's registration was lost: %v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.RegisterExecutor(ctx, first); !errors.Is(err, ErrIncarnationTaken) {
		t.Fatalf("reusing incarnation %s: %v; want ErrIncarnationTaken", firstID, err)
	}
}

func TestRegistrationRefusesInvalidEvidenceLocations(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	base := Registration{
		Executor: Executor{ID: "invalid-registration", URL: "http://executor", Token: "token", Incarnation: uuid.New()},
		HostRef:  "host:machine:boot", Evidence: "reaper", RecordDirID: uuid.New(),
	}
	for _, tc := range []struct {
		name     string
		argument string
		change   func(*Registration)
	}{
		{"nil incarnation", "incarnation", func(r *Registration) { r.Incarnation = uuid.Nil }},
		{"host record directory missing", "record_dir_id", func(r *Registration) { r.RecordDirID = uuid.Nil }},
		{"pod name missing", "pod_name", func(r *Registration) { r.HostRef = "pod:uid"; r.Pod = &PodPlacement{Namespace: "ns"} }},
		{"container on host", "container_name", func(r *Registration) { r.Pod = &PodPlacement{Container: "worker"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			r.Incarnation = uuid.New()
			tc.change(&r)
			_, err := l.RegisterExecutor(ctx, r)
			if !errors.Is(err, ErrBadRegistration) || !strings.Contains(err.Error(), tc.argument) {
				t.Fatalf("registration: %v, want ErrBadRegistration naming %s", err, tc.argument)
			}
		})
	}
}
