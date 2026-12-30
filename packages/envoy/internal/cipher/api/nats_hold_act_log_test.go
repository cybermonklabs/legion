package api_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/testpool"
)

type holdActLog struct {
	recorder logtest.Recorder
	read     int
}

func captureHoldActs(t *testing.T) *holdActLog {
	t.Helper()
	acts := &holdActLog{}
	logtest.SetDefault(t, &acts.recorder)
	return acts
}

func (l *holdActLog) next() []string {
	records := l.recorder.Records()
	var lines []string
	for _, record := range records[l.read:] {
		if record.Message != "login: an operator's act was stored" {
			continue
		}
		line := record.Level.String()
		record.Attrs(func(field slog.Attr) bool {
			line += " " + field.String()
			return true
		})
		lines = append(lines, line)
	}
	l.read = len(records)
	return lines
}

func (l *holdActLog) require(t *testing.T, after string, want ...string) {
	t.Helper()
	if got := l.next(); !slices.Equal(got, want) {
		t.Errorf("after %s the log has the acts\n%s\nwant\n%s", after, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (r *holdRig) actLine(gen uint64, phase, holdID, more string) string {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(context.Background(), `select written_at from nats_hold_log where gen = $1`, gen).Scan(&at); err != nil {
		r.t.Fatal(err)
	}
	return fmt.Sprintf("INFO act=hold_changed hold=%s phase=%s gen=%d by=%s at=%s%s", holdID, phase, gen, holdOperatorAccount, at.UTC().Format(time.RFC3339Nano), more)
}

func (r *holdRig) put(body map[string]any) holdAnswer {
	r.t.Helper()
	return r.do(http.MethodPut, "/v1/nats-hold", r.operator(), body)
}

func (r *holdRig) restore(body map[string]any) holdAnswer {
	r.t.Helper()
	return r.do(http.MethodPost, "/v1/nats-hold/restore", r.operator(), body)
}

func (r *holdRig) exec(sql string) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), sql); err != nil {
		r.t.Fatal(err)
	}
}

//nolint:paralleltest // logtest.SetDefault captures the process's default logger.
func TestTheLogHasALineForEachStoredChangeOfTheHold(t *testing.T) {
	rig, acts := newHoldRig(t), captureHoldActs(t)
	for _, change := range []struct {
		restored      bool
		gen           uint64
		phase, holdID string
	}{
		{restored: true, gen: 1, phase: "released"},
		{gen: 2, phase: "prepare", holdID: "hold-a"},
		{gen: 3, phase: "held", holdID: "hold-a"},
		{gen: 4, phase: "released", holdID: "hold-a"},
		{restored: true, gen: 5, phase: "released"},
		{gen: 6, phase: "prepare", holdID: "hold-b"},
		{restored: true, gen: 7, phase: "held", holdID: "hold-b"},
	} {
		what := fmt.Sprintf("%s at gen %d", change.phase, change.gen)
		send, body, again, more := rig.put, rig.moveBody(change.gen-1, change.phase, change.holdID), "gen_mismatch", ""
		if change.restored {
			rig.exec(`delete from nats_hold`)
			send, body, again, more = rig.restore, rig.restoreBody(change.gen, change.phase, change.holdID), "row_exists", " restored=true"
		}
		send(body).require(t, what, http.StatusOK, "")
		line := rig.actLine(change.gen, change.phase, change.holdID, more)
		acts.require(t, what, line)
		send(body).require(t, what+", sent again", http.StatusConflict, again)
		acts.require(t, what+", sent again", line)
	}
}

//nolint:paralleltest // logtest.SetDefault captures the process's default logger.
func TestAChangeThatTheHoldDoesNotTakeLeavesNoLine(t *testing.T) {
	rig, acts := newHoldRig(t), captureHoldActs(t)
	first, second := rig.restoreBody(1, "released", ""), rig.moveBody(1, "prepare", "hold-a")
	rig.restore(first).require(t, "the first row", http.StatusOK, "")
	rig.put(second).require(t, "the stop's begin", http.StatusOK, "")
	rig.exec(`create function another_hold() returns trigger language plpgsql as $$ begin new.hold_id := 'hold-z'; return new; end $$`)
	held := func(sign func(body map[string]any)) map[string]any {
		body := rig.moveBody(2, "held", "hold-a")
		sign(body)
		return body
	}
	asListener := func(body map[string]any) holdAnswer {
		return rig.do(http.MethodPut, "/v1/nats-hold", rig.token(holdListenerAccount), body)
	}
	const noRow = `delete from nats_hold`
	for _, row := range []struct {
		name   string
		before []string
		send   func(map[string]any) holdAnswer
		body   map[string]any
		status int
		code   string
	}{
		{"another account", nil, asListener, rig.moveBody(2, "held", "hold-a"), http.StatusForbidden, "not_operator"},
		{"the signature of another row", nil, rig.put, held(func(body map[string]any) { body["sig"] = second["sig"] }), http.StatusBadRequest, "bad_signature"},
		{"a signing time outside the allowance", nil, rig.put, held(func(body map[string]any) {
			at := signingTime().Add(-signedrecord.SignedAtSkew - time.Minute)
			body["signed_at"], body["sig"] = at.Format(time.RFC3339Nano), rig.sign(signedrecord.HoldRow(3, "held", "hold-a", at))
		}), http.StatusConflict, "clock_skew"},
		{"a phase that does not follow", nil, rig.put, rig.moveBody(2, "prepare", "hold-b"), http.StatusBadRequest, "bad_transition"},
		{"another stop", nil, rig.put, rig.moveBody(2, "held", "hold-b"), http.StatusConflict, "hold_mismatch"},
		{"another phase at the stored gen", nil, rig.put, rig.moveBody(1, "held", "hold-a"), http.StatusConflict, "gen_mismatch"},
		{"the stored change signed again", nil, rig.put, rig.moveBody(1, "prepare", "hold-a"), http.StatusConflict, "gen_mismatch"},
		{"a restore that a later change followed", nil, rig.restore, first, http.StatusConflict, "row_exists"},
		{"a change without a row", []string{noRow}, rig.put, rig.moveBody(2, "held", "hold-a"), http.StatusNotFound, "no_row"},
		{"a restore at another gen", []string{noRow}, rig.restore, rig.restoreBody(2, "released", "hold-a"), http.StatusConflict, "gen_mismatch"},
		{"a restore of a prepare row", []string{noRow}, rig.restore, rig.restoreBody(3, "prepare", "hold-a"), http.StatusBadRequest, "bad_transition"},
		{"a row that the database changed", []string{noRow, `create trigger another_hold before insert on nats_hold for each row execute function another_hold()`},
			rig.restore, rig.restoreBody(3, "released", "hold-a"), http.StatusConflict, "below_floor"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, statement := range row.before {
				rig.exec(statement)
			}
			acts.next()
			row.send(row.body).require(t, row.name, row.status, row.code)
			acts.require(t, row.name)
		})
	}
}

//nolint:paralleltest // logtest.SetDefault captures the process's default logger.
func TestAChangeOfTheHoldThatIsNotCommittedLeavesNoLine(t *testing.T) {
	for _, restored := range []bool{false, true} {
		what := "a move"
		if restored {
			what = "a restore"
		}
		t.Run(what, func(t *testing.T) {
			rig, acts := newHoldRig(t), captureHoldActs(t)
			rig.bootstrap()
			send, body, gen, phase, more := rig.put, rig.moveBody(1, "prepare", "hold-a"), uint64(2), "prepare", ""
			if restored {
				rig.move(1, "prepare", "hold-a")
				rig.exec(`delete from nats_hold`)
				send, body, gen, phase, more = rig.restore, rig.restoreBody(3, "held", "hold-a"), 3, "held", " restored=true"
			}
			rig.exec(`create function refuse_the_commit() returns trigger language plpgsql as $$ begin raise exception 'the test refuses this commit'; end $$`)
			rig.exec(`create constraint trigger refuse_the_commit after insert on nats_hold_log
				deferrable initially deferred for each row execute function refuse_the_commit()`)
			acts.next()
			send(body).require(t, what+" whose commit fails", http.StatusServiceUnavailable, "")
			acts.require(t, what+" whose commit failed")

			rig.exec(`drop trigger refuse_the_commit on nats_hold_log`)
			send(body).require(t, what+" that is sent again", http.StatusOK, "")
			acts.require(t, what+" that was sent again", rig.actLine(gen, phase, "hold-a", more))
		})
	}
}

type onCommit func()

func (onCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (after onCommit) TraceQueryEnd(_ context.Context, _ *pgx.Conn, query pgx.TraceQueryEndData) {
	if query.CommandTag.String() == "COMMIT" {
		after()
	}
}

//nolint:paralleltest // logtest.SetDefault captures the process's default logger.
func TestAStoredChangeThatALaterOneOvertookHasItsLine(t *testing.T) {
	rig, acts := newHoldRig(t), captureHoldActs(t)
	rig.bootstrap()
	floor := &signedrecord.Floor{}
	config, err := testpool.ParseConfig(rig.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Tracer = onCommit(func() {
		at := signingTime()
		if err := floor.Accept(3, at, signedrecord.HoldRow(3, "held", "hold-a", at)); err != nil {
			t.Error(err)
		}
	})
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	rig.deps.NATSHold.Store.Pool, rig.deps.NATSHold.RowFloor = pool, floor
	rig.restart()
	acts.next()
	rig.put(rig.moveBody(1, "prepare", "hold-a")).require(t, "a change that a later one overtakes before its answer", http.StatusConflict, "below_floor")
	acts.require(t, "a stored change that a later one overtook", rig.actLine(2, "prepare", "hold-a", ""))
}
