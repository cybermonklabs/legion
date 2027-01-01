package api_test

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// The broker's log is the record of who changed the hold row that outlives the row: each change it
// stored and each one it refused, and neither the caller's token nor a signature.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestEveryChangeOfTheHoldRowIsLogged(t *testing.T) {
	written := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(written, nil))
	rig := newHoldRig(t)
	logged := 0
	expect := func(what, message, level, reason string, want map[string]any) {
		t.Helper()
		var lines []map[string]any
		for _, line := range logtest.JSONLines(t, written.String()) {
			if message, _ := line["msg"].(string); strings.Contains(message, " of the hold row was ") {
				lines = append(lines, line)
			}
		}
		if len(lines) != logged+1 {
			t.Fatalf("after %s the log holds %d lines on the hold row, want %d: %v", what, len(lines), logged+1, lines)
		}
		logged++
		got := lines[logged-1]
		delete(got, "time")
		maps.Copy(want, map[string]any{"msg": message, "level": level, "reason": reason, "operator": holdOperatorAccount})
		if !maps.Equal(got, want) {
			t.Errorf("after %s the log's line is %v, want %v", what, got, want)
		}
	}
	const moved, restored = "the test moves the row", "the test restores the row"

	rig.bootstrap()
	expect("the bootstrap", "broker: a restore of the hold row was stored", "INFO", restored,
		map[string]any{"hold": "", "from": "none", "to": "released", "gen": 1.0})
	rig.move(1, "prepare", "hold-1")
	expect("prepare", "broker: a move of the hold row was stored", "INFO", moved,
		map[string]any{"hold": "hold-1", "from": "released", "to": "prepare", "gen": 2.0})

	const moveRefused, restoreRefused = "broker: a move of the hold row was refused", "broker: a restore of the hold row was refused"
	forged := rig.moveBody(2, "held", "hold-1")
	forged["sig"] = rig.moveBody(2, "released", "hold-1")["sig"]
	rig.do(http.MethodPut, "/v1/nats-hold", rig.operator(), forged).
		require(t, "a move signed for another phase", http.StatusBadRequest, "bad_signature")
	expect("a move signed for another phase", moveRefused, "WARN", moved,
		map[string]any{"code": "bad_signature", "hold": "hold-1", "from": "unread", "to": "held", "gen": 3.0})
	rig.do(http.MethodPut, "/v1/nats-hold", rig.operator(), rig.moveBody(1, "held", "hold-1")).
		require(t, "a move at a stale gen", http.StatusConflict, "gen_mismatch")
	expect("a move at a stale gen", moveRefused, "WARN", moved,
		map[string]any{"code": "gen_mismatch", "hold": "hold-1", "from": "prepare", "to": "held", "gen": 2.0})

	rig.move(2, "held", "hold-1")
	expect("held", "broker: a move of the hold row was stored", "INFO", moved,
		map[string]any{"hold": "hold-1", "from": "prepare", "to": "held", "gen": 3.0})
	rig.do(http.MethodPost, "/v1/nats-hold/restore", rig.operator(), rig.restoreBody(4, "released", "hold-1")).
		require(t, "a restore over a row", http.StatusConflict, "row_exists")
	expect("a restore over a row", restoreRefused, "WARN", restored,
		map[string]any{"code": "row_exists", "hold": "hold-1", "from": "held", "to": "released", "gen": 4.0})

	for _, statement := range []string{
		`create function change_the_hold_row() returns trigger language plpgsql as $$ begin new.sig := 'a trigger'; new.updated_by := 'a trigger'; new.reason := 'a trigger'; return new; end $$`,
		`create trigger change_the_hold_row before update on nats_hold for each row execute function change_the_hold_row()`,
	} {
		if _, err := rig.pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	rig.do(http.MethodPut, "/v1/nats-hold", rig.operator(), rig.moveBody(3, "released", "hold-1")).
		require(t, "a move whose stored row does not verify", http.StatusConflict, "below_floor")
	expect("a move whose stored row does not verify", "broker: a move of the hold row was stored, and its answer refused", "WARN", moved,
		map[string]any{"code": "below_floor", "hold": "hold-1", "from": "held", "to": "released", "gen": 4.0})
	if _, err := rig.pool.Exec(context.Background(), `drop trigger change_the_hold_row on nats_hold`); err != nil {
		t.Fatal(err)
	}

	if _, err := rig.pool.Exec(context.Background(), `update nats_hold set (gen, phase, signed_at, sig) = (select gen, phase, signed_at, sig from nats_hold_log where gen = 2)`); err != nil {
		t.Fatal(err)
	}
	rig.do(http.MethodPost, "/v1/nats-hold/restore", rig.operator(), rig.restoreBody(4, "released", "hold-1")).
		require(t, "a restore over an older row put back", http.StatusConflict, "below_floor")
	expect("a restore over an older row put back", restoreRefused, "WARN", restored,
		map[string]any{"code": "below_floor", "hold": "hold-1", "from": "prepare", "to": "released", "gen": 4.0})

	if out := written.String(); strings.Contains(out, "eyJ") {
		t.Errorf("the log holds a token: %s", out)
	}
	rows, err := rig.pool.Query(context.Background(), `select sig from nats_hold_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var sig string
		if err := rows.Scan(&sig); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(written.String(), sig) {
			t.Errorf("the log holds the row's signature %s", sig)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
