package api_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
)

const windowPath = "/v1/nats-hold/retirement-window"

func (r *holdRig) windowBody(expected uint64, state string) map[string]any {
	r.t.Helper()
	return r.windowBodyAt(expected, state, signingTime(), r.key)
}

func (r *holdRig) windowBodyAt(expected uint64, state string, at time.Time, key ed25519.PrivateKey) map[string]any {
	r.t.Helper()
	sig, err := signedrecord.Sign(key, signedrecord.RetirementWindow(expected+1, state, at))
	if err != nil {
		r.t.Fatal(err)
	}
	return map[string]any{"expected_gen": expected, "state": state, "signed_at": at.Format(time.RFC3339Nano), "sig": sig}
}

func (r *holdRig) putWindow(body map[string]any) holdAnswer {
	r.t.Helper()
	return r.do(http.MethodPut, windowPath, r.operator(), body)
}

func (r *holdRig) window(expected uint64, state string) holdAnswer {
	r.t.Helper()
	answer := r.putWindow(r.windowBody(expected, state)).require(r.t, "the window's write to "+state, http.StatusOK, "")
	if answer.num("gen") != int64(expected)+1 || answer.str("state") != state {
		r.t.Fatalf("the window's write to %s at %d answered %s", state, expected, answer.body)
	}
	at, err := time.Parse(time.RFC3339Nano, answer.str("signed_at"))
	if err != nil {
		r.t.Fatal(err)
	}
	r.requireSigned("the window", answer.fields, signedrecord.RetirementWindow(expected+1, state, at))
	return answer
}

// The database's clock cannot be moved, so d of it passes by moving the window's times back.
func (r *holdRig) ageWindow(d time.Duration) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update nats_retirement_window set opened_at = opened_at - $1::interval,
		lapses_at = lapses_at - $1::interval, closed_at = closed_at - $1::interval`, d); err != nil {
		r.t.Fatal(err)
	}
}

func (r *holdRig) requireHeldOff(gen uint64, holdID, says string) {
	r.t.Helper()
	answer := r.do(http.MethodPut, "/v1/nats-hold", r.operator(), r.moveBody(gen, "prepare", holdID)).
		require(r.t, "a hold's start past the window", http.StatusConflict, "retirement_window")
	if !strings.Contains(answer.str("message"), says) {
		r.t.Fatalf("the refusal says %q, want it to say %q", answer.str("message"), says)
	}
}

func windowTime(t *testing.T, answer holdAnswer, field string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, answer.str(field))
	if err != nil {
		t.Fatalf("the window's %s: %v", field, err)
	}
	return at
}

func TestTheRetirementWindowOpensOnlyOnTheOperatorsSignatureOfItsNextGen(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	rig.putWindow(rig.windowBody(0, "open")).require(t, "an open with no hold row", http.StatusNotFound, "no_row")
	rig.bootstrap()
	rig.do(http.MethodGet, windowPath, rig.operator(), nil).require(t, "a read of no window", http.StatusNotFound, "no_row")
	rig.putWindow(rig.windowBody(0, "closed")).require(t, "a close of no window", http.StatusNotFound, "no_row")

	_, stranger, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	unsigned := rig.windowBody(0, "open")
	unsigned["sig"] = ""
	otherState := rig.windowBody(0, "closed")
	otherState["state"] = "open"
	otherGen := rig.windowBody(1, "open")
	otherGen["expected_gen"] = 0
	unknownState := rig.windowBody(0, "ajar")
	for _, refused := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"with no signature", unsigned, http.StatusBadRequest, "bad_signature"},
		{"another key signed", rig.windowBodyAt(0, "open", signingTime(), stranger), http.StatusBadRequest, "bad_signature"},
		{"signed as a close", otherState, http.StatusBadRequest, "bad_signature"},
		{"signed for another gen", otherGen, http.StatusBadRequest, "bad_signature"},
		{"to a state the window has not", unknownState, http.StatusBadRequest, "bad_request"},
		{"signed six minutes ago", rig.windowBodyAt(0, "open", signingTime().Add(-6*time.Minute), rig.key), http.StatusConflict, "clock_skew"},
	} {
		rig.putWindow(refused.body).require(t, "an open "+refused.name, refused.status, refused.code)
	}
	rig.do(http.MethodPut, windowPath, rig.token(holdListenerAccount), rig.windowBody(0, "open")).
		require(t, "a listener entry's open", http.StatusForbidden, "not_operator")
	if stored := rig.count(`select count(*) from nats_retirement_window`); stored != 0 {
		t.Fatalf("the refused opens stored %d rows", stored)
	}

	before := rig.do(http.MethodGet, "/v1/nats-hold", rig.operator(), nil)
	body := rig.windowBody(0, "open")
	opened := rig.putWindow(body).require(t, "the operator's open", http.StatusOK, "")
	if life := windowTime(t, opened, "lapses_at").Sub(windowTime(t, opened, "opened_at")); life != 2*time.Minute {
		t.Errorf("the window lapses %s after its open, want 2m", life)
	}
	if read := rig.do(http.MethodGet, windowPath, rig.operator(), nil); !bytes.Equal(read.body, opened.body) {
		t.Errorf("the window reads %s, want the open's answer %s", read.body, opened.body)
	}
	if after := rig.do(http.MethodGet, "/v1/nats-hold", rig.operator(), nil); !bytes.Equal(before.body, after.body) {
		t.Errorf("the open changed the hold row from %s to %s", before.body, after.body)
	}

	replayed := rig.putWindow(body).require(t, "the same open again", http.StatusConflict, "gen_mismatch")
	var current map[string]json.RawMessage
	if err := json.Unmarshal(replayed.fields["window"], &current); err != nil || string(current["gen"]) != "1" {
		t.Errorf("the replay's refusal carries the window %s, want the one at gen 1", replayed.fields["window"])
	}
	rig.window(1, "closed")
	rig.putWindow(body).require(t, "the first open again after the close", http.StatusConflict, "gen_mismatch")
}

func TestTheRetirementWindowOpensOnlyWhileTheHoldRowIsReleased(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	rig.bootstrap()
	rig.move(1, "prepare", "hold-1")
	refused := rig.putWindow(rig.windowBody(0, "open")).require(t, "an open under prepare", http.StatusConflict, "not_released")
	if !strings.Contains(string(refused.fields["current"]), `"prepare"`) {
		t.Errorf("the refusal carries the hold row %s, want the prepared one", refused.fields["current"])
	}
	rig.move(2, "held", "hold-1")
	rig.putWindow(rig.windowBody(0, "open")).require(t, "an open under held", http.StatusConflict, "not_released")
	rig.move(3, "released", "hold-1")
	rig.window(0, "open")
}

func TestAHoldWaitsForTheRetirementWindowsWriter(t *testing.T) {
	t.Parallel()
	const quarantine = 11 * time.Minute
	rig := newHoldRig(t)
	rig.bootstrap()

	t.Log("--- a close that says the writer closed its connection first lets a hold start at once")
	rig.window(0, "open")
	refused := rig.do(http.MethodPut, "/v1/nats-hold", rig.operator(), rig.moveBody(1, "prepare", "hold-1")).
		require(t, "a hold's start in the open window", http.StatusConflict, "retirement_window")
	if !strings.Contains(refused.str("message"), "at gen 1 it is open") || refused.retryAfter != "60" {
		t.Fatalf("the refusal says %q with Retry-After %q, want the open window named and 60", refused.str("message"), refused.retryAfter)
	}
	rig.window(1, "disconnected")
	rig.move(1, "prepare", "hold-1")
	rig.move(2, "released", "hold-1")

	t.Log("--- a close that does not say it holds a start off for 11 minutes")
	rig.window(2, "open")
	rig.window(3, "closed")
	rig.requireHeldOff(3, "hold-2", "does not say that its writer closed its connection first")
	rig.ageWindow(quarantine - 30*time.Second)
	rig.requireHeldOff(3, "hold-2", "at gen 4 it closed")
	rig.ageWindow(30 * time.Second)
	rig.move(3, "prepare", "hold-2")
	rig.move(4, "released", "hold-2")

	t.Log("--- a window no one closes lapses, its late close changes nothing, and a start waits 11 minutes")
	opened := rig.window(4, "open")
	rig.ageWindow(2*time.Minute - 10*time.Second)
	rig.requireHeldOff(5, "hold-3", "it is open")
	rig.ageWindow(10 * time.Second)
	rig.requireHeldOff(5, "hold-3", "it lapsed")
	late := rig.putWindow(rig.windowBody(5, "disconnected")).require(t, "a close after the lapse", http.StatusOK, "")
	if string(late.fields["lapsed"]) != "true" || late.num("gen") != opened.num("gen") || late.str("state") != "open" {
		t.Fatalf("a close after the lapse answered %s, want the lapsed window at gen %d as it was", late.body, opened.num("gen"))
	}
	rig.ageWindow(quarantine - 30*time.Second)
	rig.requireHeldOff(5, "hold-3", "it lapsed")
	rig.ageWindow(30 * time.Second)
	rig.move(5, "prepare", "hold-3")
}

func TestASecondRetirementWindowWaitsForAHold(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	rig.bootstrap()
	rig.window(0, "open")
	rig.putWindow(rig.windowBody(1, "open")).require(t, "an open of the open window", http.StatusConflict, "window_used")
	rig.window(1, "disconnected")
	rig.putWindow(rig.windowBody(2, "open")).require(t, "an open right after a close", http.StatusConflict, "window_used")
	rig.ageWindow(time.Hour)
	rig.putWindow(rig.windowBody(2, "open")).require(t, "an open an hour after the close", http.StatusConflict, "window_used")

	t.Log("--- a row lost and restored released is no hold")
	if _, err := rig.pool.Exec(context.Background(), `delete from nats_hold`); err != nil {
		t.Fatal(err)
	}
	rig.do(http.MethodPost, "/v1/nats-hold/restore", rig.operator(), rig.restoreBody(2, "released", "")).require(t, "the restore", http.StatusOK, "")
	rig.putWindow(rig.windowBody(2, "open")).require(t, "an open after a restore", http.StatusConflict, "window_used")

	t.Log("--- nor is a hold no key signed, which a database writer added to the log")
	if _, err := rig.pool.Exec(context.Background(), `insert into nats_hold_log (gen, phase, hold_id, reason, written_at, written_by, signed_at, sig)
		values (90, 'prepare', 'forged', 'forged', now(), 'forger', now(), 'forged')`); err != nil {
		t.Fatal(err)
	}
	rig.putWindow(rig.windowBody(2, "open")).require(t, "an open after a forged hold", http.StatusConflict, "window_used")
	if _, err := rig.pool.Exec(context.Background(), `delete from nats_hold_log where gen = 90`); err != nil {
		t.Fatal(err)
	}

	rig.move(2, "prepare", "hold-1")
	rig.move(3, "released", "hold-1")
	rig.window(2, "open")
	rig.ageWindow(2 * time.Minute)
	rig.putWindow(rig.windowBody(3, "open")).require(t, "an open after a lapse", http.StatusConflict, "window_used")
}

func TestARetirementWindowADatabaseWriterChangedReadsAsUnknown(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	rig.bootstrap()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := rig.pool.Exec(context.Background(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	opened := rig.window(0, "open")
	exec(`create table opened as select * from nats_retirement_window`)
	rig.window(1, "closed")

	exec(`delete from nats_retirement_window`)
	exec(`insert into nats_retirement_window select * from opened`)
	rig.do(http.MethodGet, windowPath, rig.operator(), nil).require(t, "a read of the open row put back", http.StatusConflict, "below_floor")
	rig.putWindow(rig.windowBody(1, "disconnected")).require(t, "a close of the open row put back", http.StatusConflict, "below_floor")
	exec(`delete from nats_retirement_window`)
	rig.putWindow(rig.windowBody(0, "open")).require(t, "an open over a deleted row", http.StatusConflict, "below_floor")

	t.Log("--- a replica that has read no window takes the open row as it finds it")
	exec(`insert into nats_retirement_window select * from opened`)
	rig.restart()
	if read := rig.do(http.MethodGet, windowPath, rig.operator(), nil); !bytes.Equal(read.body, opened.body) {
		t.Fatalf("a new replica reads the window %s, want %s", read.body, opened.body)
	}

	t.Log("--- a hold row no key signed is not released, whatever it says")
	exec(`delete from nats_retirement_window`)
	rig.restart()
	exec(`update nats_hold set sig = 'forged'`)
	rig.putWindow(rig.windowBody(0, "open")).require(t, "an open under a forged released row", http.StatusConflict, "below_floor")
}

func TestAnOpenReplacesTheWindowARetiredKeySigned(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t)
	rig.bootstrap()
	rig.window(0, "open")
	rig.window(1, "disconnected")
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.key, rig.deps.NATSHold.Keys = key, append([]ed25519.PublicKey{public}, rig.deps.NATSHold.Keys...)
	rig.restart()
	rig.move(1, "prepare", "hold-1")
	rig.move(2, "released", "hold-1")
	rig.deps.NATSHold.Keys = []ed25519.PublicKey{public}
	rig.restart()
	rig.window(2, "open")
}
