package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedEnrollmentSessionName(t *testing.T, db *pgxpool.Pool, name string) {
	t.Helper()
	id := uuid.New()
	runtimeID := "box-" + id.String()
	if _, err := db.Exec(t.Context(), `with credential as (
		insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1, 'ada@example.com', 'devbox-test', $2, '{}'::jsonb, now() + interval '30 days')
		returning id
	)
	insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at, session_id)
	select id, 'session', $2, 'ada@example.com', $2, id, now() + interval '1 hour', $3 from credential`, id, runtimeID, name); err != nil {
		t.Fatal(err)
	}
}

func TestCountUnusableStoredSessionsCountsOnlyNamesTheRuleRefuses(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t).Pool
	seedEnrollmentSessionName(t, db, "ada-devbox")
	seedEnrollmentSessionName(t, db, "pod/0f7d3c2a-uid")
	if n, err := countUnusableStoredSessions(t.Context(), db); err != nil || n != 0 {
		t.Fatalf("countUnusableStoredSessions(a clean store) = %d, %v; want 0", n, err)
	}
	const invalid = "session\u202eb"
	seedEnrollmentSessionName(t, db, invalid)
	seedEnrollmentSessionName(t, db, invalid)
	if n, err := countUnusableStoredSessions(t.Context(), db); err != nil || n != 1 {
		t.Fatalf("countUnusableStoredSessions(one distinct planted name) = %d, %v; want 1", n, err)
	}
	if _, err := db.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, 'account:example', now() + interval '1 hour')`, invalid); err != nil {
		t.Fatal(err)
	}
	if n, err := countUnusableStoredSessions(t.Context(), db); err != nil || n != 2 {
		t.Fatalf("countUnusableStoredSessions(the name in two columns) = %d, %v; want 2", n, err)
	}
}

func TestLogUnusableStoredSessionsLogsTheCountAlone(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t).Pool
	seedEnrollmentSessionName(t, db, "session\u202eb")
	capture := &logtest.Recorder{}
	registry := metrics.New()
	logUnusableStoredSessions(t.Context(), db, registry, slog.New(capture))
	const gauge = "broker_unusable_stored_session_names"
	testwait.Until(t, "the startup count to appear in the gauge", func() (string, bool) {
		text := string(registry.Text(gauge))
		return text, strings.Contains(text, gauge+" 1\n")
	})
	var counts []int64
	for _, record := range capture.Records() {
		if record.Message != unusableStoredSessionsMessage {
			continue
		}
		record.Attrs(func(a slog.Attr) bool {
			if a.Key != "count" {
				t.Errorf("the count line includes an unexpected attribute %q", a.Key)
				return true
			}
			counts = append(counts, a.Value.Int64())
			return true
		})
	}
	if len(counts) != 1 || counts[0] != 1 {
		t.Fatalf("the start-up count logged counts %v, want one line with count=1", counts)
	}
}
