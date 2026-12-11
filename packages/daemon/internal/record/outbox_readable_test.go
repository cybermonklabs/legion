package record

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func sqlReadable(t *testing.T, tx pgx.Tx, row OutboxRow) bool {
	t.Helper()
	return sqlPredicate(t, tx, row, string(outboxReadable))
}

func sqlPredicate(t *testing.T, tx pgx.Tx, row OutboxRow, predicate string) bool {
	t.Helper()
	// Rolling back the probe also discards the deferred state-row insertion trigger.
	if _, err := tx.Exec(t.Context(), `savepoint readable_probe`); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := tx.QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, now(), '') returning id`, string(row.Kind), row.Issue, string(row.Payload)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var readable bool
	query := `select (` + predicate + `) from outbox where id = $1`
	if err := tx.QueryRow(t.Context(), query, id).Scan(&readable); err != nil {
		t.Fatalf("evaluate %s row %d: %v", row.Kind, id, err)
	}
	if _, err := tx.Exec(t.Context(), `rollback to savepoint readable_probe`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `release savepoint readable_probe`); err != nil {
		t.Fatal(err)
	}
	return readable
}

func TestTheReadablePredicateAdmitsEveryRowTheDecoderReads(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	samples := make([]OutboxPayload, 0)
	for _, payload := range OnePayloadOfEachKind("LEGION-208", at) {
		samples = append(samples, payload)
	}
	samples = append(samples,
		SuperviseRequest{Op: "suspend"},
		SuperviseRequest{Op: "release"},
		SuperviseRequest{Op: "step_stop"},
		SuperviseRequest{Op: "tree_close", Linger: 1},
		SuperviseRequest{Op: "issue_close"},
		SuperviseRequest{Op: "retire_task", Role: claim.RoleTester, Phase: phase.Testing},
		SuperviseRequest{Op: "retire_look", Role: claim.RoleTester, CheckLook: 1, CheckOpenedAt: at},
		SuperviseRequest{Op: "pause_stop", Role: claim.RoleTester, Pause: 1},
	)
	checked, nulls, removed := 0, 0, 0
	inTx(t, st, func(tx pgx.Tx) {
		for _, payload := range samples {
			kind := payload.OutboxKind()
			row, err := NewOutboxRow(exampleRowIssue(kind), payload, at)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			check := func(label string, value map[string]json.RawMessage) bool {
				encoded, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				candidate := row
				candidate.Payload = encoded
				if _, unreadable := DecodeOutboxPayload(candidate); unreadable != nil {
					return false
				}
				checked++
				if !sqlReadable(t, tx, candidate) {
					t.Errorf("%s with %s decodes but SQL rejects it: %s", kind, label, encoded)
				}
				return true
			}
			check("unchanged payload", fields)
			withCrit := make(map[string]json.RawMessage, len(fields)+1)
			for name, value := range fields {
				withCrit[name] = value
			}
			withCrit["crit"] = json.RawMessage(`[]`)
			check("empty crit", withCrit)
			names := map[string]bool{}
			for _, field := range reflect.VisibleFields(reflect.TypeOf(payload)) {
				if field.PkgPath != "" {
					continue
				}
				name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
				if name == "-" || field.Anonymous && name == "" {
					continue
				}
				if name == "" {
					name = field.Name
				}
				names[name] = true
			}
			for name := range names {
				value, present := fields[name]
				fields[name] = json.RawMessage(`null`)
				if check(fmt.Sprintf("%s = null", name), fields) {
					nulls++
				}
				delete(fields, name)
				if check(fmt.Sprintf("%s removed", name), fields) {
					removed++
				}
				if present {
					fields[name] = value
				}
			}
		}
		release := OutboxRow{Kind: OutboxKindSupervise, Issue: "LEGION-208", Payload: json.RawMessage(`{"op":"release"}`)}
		if _, unreadable := DecodeOutboxPayload(release); unreadable != nil {
			t.Fatalf("supervise release with no tree or role should decode: %v", unreadable)
		}
		if !sqlReadable(t, tx, release) {
			t.Error("the predicate refused a readable supervise release without tree or role")
		}
		unknown := OutboxRow{Kind: OutboxKindSupervise, Issue: "LEGION-208", Payload: json.RawMessage(`{"op":"probe-unknown-word"}`)}
		if _, unreadable := DecodeOutboxPayload(unknown); unreadable == nil || unreadable.Why != UnreadableValue {
			t.Fatalf("unknown supervise op verdict = %v, want value", unreadable)
		}
		if !sqlPredicate(t, tx, unknown, string(requiredKeysClause(OutboxKindSupervise))) {
			t.Error("the required-key clause refused an unknown supervise op")
		}
		if sqlReadable(t, tx, unknown) {
			t.Error("the enum clause admitted an unknown supervise op")
		}
	})
	if checked == 0 || nulls == 0 || removed == 0 {
		t.Fatalf("empty predicate exercise: checked=%d nulls=%d removed=%d", checked, nulls, removed)
	}
	t.Logf("predicate admitted %d decoder-readable payloads, after trying %d nulls and %d removals", checked, nulls, removed)
}

func TestTheReadablePredicateRaisesNoErrorOnAnyPayload(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	payloads := []string{`5`, `"x"`, `[]`, `null`, `{"gates":5}`, `{"steps":{"a":1}}`, `{"changes":[1]}`, `{"progress":"x"}`, `{"crit":{"a":1}}`}
	checked := 0
	inTx(t, st, func(tx pgx.Tx) {
		for kind := range OnePayloadOfEachKind("LEGION-208", at) {
			for _, payload := range payloads {
				_ = sqlReadable(t, tx, OutboxRow{Kind: kind, Issue: exampleRowIssue(kind), Payload: json.RawMessage(payload)})
				checked++
			}
		}
	})
	if checked == 0 {
		t.Fatal("no malformed payloads reached the predicate")
	}
	t.Logf("predicate returned without error for %d malformed payloads", checked)
}
