package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

func seedEnrollmentSessionName(t *testing.T, db *pgxpool.Pool, name string) uuid.UUID {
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
	return id
}

func countUnusable(t *testing.T, db *pgxpool.Pool) (int, error) {
	t.Helper()
	n, _, err := readUnusableStoredSessions(t.Context(), db)
	return n, err
}

func TestCountUnusableStoredSessionsCountsOnlyNamesTheRuleRefuses(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t).Pool
	seedEnrollmentSessionName(t, db, "ada-devbox")
	seedEnrollmentSessionName(t, db, "pod/0f7d3c2a-uid")
	if n, err := countUnusable(t, db); err != nil || n != 0 {
		t.Fatalf("readUnusableStoredSessions(a clean store) counts %d, %v; want 0", n, err)
	}
	const invalid = "session\u202eb"
	seedEnrollmentSessionName(t, db, invalid)
	seedEnrollmentSessionName(t, db, invalid)
	if n, err := countUnusable(t, db); err != nil || n != 1 {
		t.Fatalf("readUnusableStoredSessions(one distinct planted name) counts %d, %v; want 1", n, err)
	}
	if _, err := db.Exec(t.Context(), `insert into oauth_session_bindings (session, principal, expires_at) values ($1, 'account:example', now() + interval '1 hour')`, invalid); err != nil {
		t.Fatal(err)
	}
	if n, err := countUnusable(t, db); err != nil || n != 2 {
		t.Fatalf("readUnusableStoredSessions(the name in two columns) counts %d, %v; want 2", n, err)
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

// Each refused name gets a line that says where it is stored, why it is refused, and which rows
// hold it, so the rows can be cleaned up, and the line never carries the name.
func TestLogUnusableStoredSessionsDescribesEachNameWithoutIt(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t).Pool
	const invalid = "session\u202eb"
	id := seedEnrollmentSessionName(t, db, invalid)
	seedEnrollmentSessionName(t, db, "ada-devbox")
	capture := &logtest.Recorder{}
	logUnusableStoredSessions(t.Context(), db, metrics.New(), slog.New(capture))
	const message = "broker: a stored session name the session rule refuses"
	var line map[string]slog.Value
	testwait.Until(t, "the line that describes the refused name", func() (string, bool) {
		for _, record := range capture.Records() {
			if record.Message != message {
				continue
			}
			line = map[string]slog.Value{}
			record.Attrs(func(a slog.Attr) bool {
				line[a.Key] = a.Value
				return true
			})
			return "", true
		}
		return fmt.Sprintf("%d records, none %q", len(capture.Records()), message), false
	})
	sum := sha256.Sum256([]byte(invalid))
	for key, want := range map[string]string{
		"table": "enrollments", "column": "session_id", "reason": "holds a character that does not print",
		"bytes": "11", "runes": "9", "rows": "1", "sha256": hex.EncodeToString(sum[:])[:12],
	} {
		if got := line[key].String(); got != want {
			t.Errorf("the line's %s is %q, want %q", key, got, want)
		}
	}
	examples, ok := line["examples"].Any().([]string)
	if !ok || len(examples) != 1 || !strings.HasPrefix(examples[0], "id="+id.String()+" live created=") {
		t.Errorf("the line's examples are %#v, want the one enrollment %s, live, with its creation time", line["examples"].Any(), id)
	}
	for _, record := range capture.Records() {
		record.Attrs(func(a slog.Attr) bool {
			if strings.Contains(fmt.Sprint(a.Value.Any()), "session\u202e") {
				t.Errorf("the line %q carries the refused name in %s", record.Message, a.Key)
			}
			return true
		})
	}
}
