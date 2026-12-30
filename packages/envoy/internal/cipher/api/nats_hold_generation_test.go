package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/testwait"
)

const holdRecordsPath = "/v1/nats-hold/records"

func heldRig(t *testing.T, holdID string) *holdRig {
	t.Helper()
	rig := newHoldRig(t)
	rig.bootstrap()
	rig.move(1, "prepare", holdID)
	rig.move(2, "held", holdID)
	return rig
}

func (r *holdRig) recordAt(holdGen int64, holdID, kind, key string, expected uint64, value string) map[string]any {
	body := r.recordBody(holdID, kind, key, expected, value)
	body["expected_hold_gen"] = holdGen
	return body
}

func (r *holdRig) requireJournal(t *testing.T, holdID string, gen int64, value string) {
	t.Helper()
	var storedGen int64
	var stored string
	if err := r.pool.QueryRow(context.Background(), `select gen, value::text from nats_hold_records where hold_id = $1 and kind = 'done' and key = 'hold'`, holdID).
		Scan(&storedGen, &stored); err != nil {
		t.Fatal(err)
	}
	if storedGen != gen || stored != value {
		t.Fatalf("the journal is %s at gen %d, want %s at gen %d", stored, storedGen, value, gen)
	}
}

func currentGen(t *testing.T, refused holdAnswer) int64 {
	t.Helper()
	var current struct {
		Gen int64 `json:"gen"`
	}
	if err := json.Unmarshal(refused.fields["current"], &current); err != nil {
		t.Fatalf("the refusal %s carries no row: %v", refused.body, err)
	}
	return current.Gen
}

func TestARunWritesNoRecordAfterAnotherRunTookItsHoldOver(t *testing.T) {
	t.Parallel()
	rig := heldRig(t, "hold-g")
	op := rig.operator()
	rig.do(http.MethodPut, holdRecordsPath, op, rig.recordAt(3, "hold-g", "done", "hold", 0, `{"ops": []}`)).
		require(t, "the first run's journal", http.StatusOK, "")

	rig.do(http.MethodPut, "/v1/nats-hold", op, rig.moveBody(3, "held", "hold-g")).
		require(t, "the second run's takeover", http.StatusOK, "")

	update := rig.do(http.MethodPut, holdRecordsPath, op, rig.recordAt(3, "hold-g", "done", "hold", 1, `{"ops": ["old"]}`)).
		require(t, "the first run's journal write after the takeover", http.StatusConflict, "hold_gen_mismatch")
	if gen := currentGen(t, update); gen != 4 {
		t.Errorf("the refusal carries the row at gen %d, want the takeover's 4", gen)
	}
	rig.do(http.MethodPut, holdRecordsPath, op, rig.recordAt(3, "hold-g", "selection", "inputs", 0, `{"from": "old"}`)).
		require(t, "the first run's new record after the takeover", http.StatusConflict, "hold_gen_mismatch")
	rig.requireJournal(t, "hold-g", 1, `{"ops": []}`)
	if n := rig.count(`select count(*) from nats_hold_records where kind = 'selection'`); n != 0 {
		t.Errorf("the refused insert stored %d records", n)
	}

	rig.do(http.MethodPut, holdRecordsPath, op, rig.recordAt(4, "hold-g", "done", "hold", 1, `{"ops": ["new"]}`)).
		require(t, "the second run's journal write", http.StatusOK, "")
	rig.requireJournal(t, "hold-g", 2, `{"ops": ["new"]}`)
}

func TestARecordWriteThatWaitsForATakeoverIsRefused(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := heldRig(t, "hold-w")
	op := rig.operator()
	rig.do(http.MethodPut, holdRecordsPath, op, rig.recordAt(3, "hold-w", "done", "hold", 0, `{"ops": []}`)).
		require(t, "the first run's journal", http.StatusOK, "")

	takeover, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = takeover.Rollback(context.Background()) }()
	at := signingTime()
	if _, err := takeover.Exec(ctx, `with moved as (
			update nats_hold set gen = 4, updated_at = now(), signed_at = $1, sig = $2 where id = 1 returning *
		)
		insert into nats_hold_log (gen, phase, hold_id, reason, written_at, written_by, signed_at, sig)
		select gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig from moved`,
		at, rig.sign(signedrecord.HoldRow(4, "held", "hold-w", at))); err != nil {
		t.Fatal(err)
	}
	var takeoverPID int
	if err := takeover.QueryRow(ctx, `select pg_backend_pid()`).Scan(&takeoverPID); err != nil {
		t.Fatal(err)
	}

	body := rig.recordAt(3, "hold-w", "done", "hold", 1, `{"ops": ["old"]}`)
	answered := make(chan holdAnswer, 1)
	go func() { answered <- rig.do(http.MethodPut, holdRecordsPath, op, body) }()
	testwait.UntilBeforeAnswer(t, "it waits for the takeover's row", "the record write", answered, func() (int, bool) {
		waiting := rig.count(`select count(*) from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, takeoverPID)
		return waiting, waiting > 0
	})
	if err := takeover.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the write that waited", answered).require(t, "the write that waited", http.StatusConflict, "hold_gen_mismatch")
	rig.requireJournal(t, "hold-w", 1, `{"ops": []}`)
}

func TestARecordSentAgainAfterALostAnswerIsNotAnotherRunsWrite(t *testing.T) {
	t.Parallel()
	rig := heldRig(t, "hold-r")
	op := rig.operator()
	first := rig.recordAt(3, "hold-r", "done", "hold", 0, `{"ops": []}`)
	rig.do(http.MethodPut, holdRecordsPath, op, first).require(t, "the write whose answer is lost", http.StatusOK, "")

	rig.do(http.MethodPut, holdRecordsPath, op, first).
		require(t, "the same write again", http.StatusConflict, "gen_mismatch")
	rig.do(http.MethodPut, holdRecordsPath, op, rig.recordAt(3, "hold-r", "done", "hold", 1, `{"ops": ["again"]}`)).
		require(t, "the run's next try, over the record it reads", http.StatusOK, "")
	rig.requireJournal(t, "hold-r", 2, `{"ops": ["again"]}`)
}

func TestARecordWriteNamesTheHoldGenItBelongsTo(t *testing.T) {
	t.Parallel()
	rig := heldRig(t, "hold-n")
	op := rig.operator()
	absent := rig.recordAt(3, "hold-n", "done", "hold", 0, `{"ops": []}`)
	delete(absent, "expected_hold_gen")
	for what, body := range map[string]map[string]any{
		"no hold gen":       absent,
		"hold gen 0":        rig.recordAt(0, "hold-n", "done", "hold", 0, `{"ops": []}`),
		"a negative number": rig.recordAt(-1, "hold-n", "done", "hold", 0, `{"ops": []}`),
	} {
		rig.do(http.MethodPut, holdRecordsPath, op, body).require(t, "a record write with "+what, http.StatusBadRequest, "bad_request")
	}
	rig.do(http.MethodPut, holdRecordsPath, op, rig.recordAt(4, "hold-n", "done", "hold", 0, `{"ops": []}`)).
		require(t, "a record write at a hold gen the row does not hold yet", http.StatusConflict, "hold_gen_mismatch")
	if n := rig.count(`select count(*) from nats_hold_records`); n != 0 {
		t.Errorf("the refused writes stored %d records", n)
	}
}

func TestATakeoverRaisesTheGenOfItsOwnHeldHoldAlone(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	rig.bootstrap()
	op := rig.operator()
	put := func(expected uint64, phase, holdID string) holdAnswer {
		return rig.do(http.MethodPut, "/v1/nats-hold", op, rig.moveBody(expected, phase, holdID))
	}
	rig.move(1, "prepare", "hold-t")
	put(2, "prepare", "hold-t").require(t, "prepare over prepare", http.StatusBadRequest, "bad_transition")
	rig.move(2, "held", "hold-t")

	if other := put(3, "held", "hold-other").require(t, "a takeover under another hold id", http.StatusConflict, "hold_mismatch"); other.str("hold_id") != "hold-t" {
		t.Errorf("the refusal names hold %q, want hold-t", other.str("hold_id"))
	}
	put(2, "held", "hold-t").require(t, "a takeover from a gen the row left", http.StatusConflict, "gen_mismatch")

	rig.move(3, "held", "hold-t")
	if n := rig.count(`select count(*) from nats_hold_log where gen = 4 and phase = 'held' and hold_id = 'hold-t'`); n != 1 {
		t.Errorf("the log holds %d entries for the takeover, want 1", n)
	}

	put(3, "released", "hold-t").require(t, "the first run's release after the takeover", http.StatusConflict, "gen_mismatch")
	if row := rig.do(http.MethodGet, "/v1/nats-hold", op, nil); row.num("gen") != 4 || row.str("phase") != "held" {
		t.Fatalf("after the first run's release the row is %s, want held at gen 4", row.body)
	}
	rig.move(4, "released", "hold-t")
	put(5, "held", "hold-t").require(t, "held from released", http.StatusBadRequest, "bad_transition")
}
