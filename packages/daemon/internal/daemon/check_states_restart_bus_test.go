package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var restartChecks = []string{"k1", "k2", "k3", "k4"}

func newStatesRestartRig(t *testing.T) (*busRig, string) {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	r.waitingOnAsk(key, "ask-"+key)
	r.board.feed(key, 1)
	r.boot()
	return r, key
}

func (r *busRig) stateEvent(key string, serial int64, check string) busEvent {
	r.t.Helper()
	return r.storeNext(key, func(seq int64) busEvent {
		var event struct {
			Type    string         `json:"type"`
			Actor   map[string]any `json:"actor"`
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal(passedAt(r.t, key, seq, serial, statesHeadOne, check, restartChecks...), &event); err != nil {
			r.t.Fatalf("decode the state event of %s at %d: %v", key, seq, err)
		}
		return r.event(key, event.Type, seq, event.Actor, event.Payload)
	})
}

func (r *busRig) catchUpSeqs(key string) []int64 {
	r.t.Helper()
	var seqs []int64
	for _, id := range textRows(r.t, r.st.Pool(), `select event_id from processed_events where source = 'daemon' and event_id like $1`,
		"check-states-catch-up:"+key+":%") {
		parts := strings.Split(id, ":")
		if len(parts) != 4 {
			r.t.Fatalf("the catch-up's processed_events row %q is not check-states-catch-up:<issue>:<sequence>:<boot>", id)
		}
		seq, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			r.t.Fatalf("the catch-up's processed_events row %q names no sequence: %v", id, err)
		}
		seqs = append(seqs, seq)
	}
	slices.Sort(seqs)
	return seqs
}

func seqsOf(events ...busEvent) []int64 {
	seqs := make([]int64, 0, len(events))
	for _, event := range events {
		seqs = append(seqs, event.Seq)
	}
	return seqs
}

func TestARestartCatchesUpOnlyTheStateEventsTheLiveConsumerDidNotApply(t *testing.T) {
	t.Parallel()

	t.Run("a restart after live applies applies none of them again", func(t *testing.T) {
		t.Parallel()
		r, key := newStatesRestartRig(t)
		var live []busEvent
		for serial, check := range restartChecks[:3] {
			event := r.stateEvent(key, int64(serial+1), check)
			r.applied(event)
			live = append(live, event)
		}
		missed := r.stateEvent(key, 4, "k4")
		if got, want := heldStates(t, r.st.Pool(), key, statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Equal(got, want) {
			t.Fatalf("before the restart %s holds %v, want %v: the case's own premise, each live event applied and the missed one not", key, got, want)
		}
		before := statesCursor(t, r.st.Pool(), key)

		r.restart(nil)
		applied := r.catchUpSeqs(key)
		if got, want := heldStates(t, r.st.Pool(), key, statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes"}; !slices.Contains(applied, missed.Seq) || !slices.Equal(got, want) {
			t.Fatalf("the restart's catch-up applied the state events at %v and %s holds %v, want %d among them and %v held: the catch-up applies the event the live consumer never received",
				applied, key, got, missed.Seq, want)
		}
		if want := seqsOf(missed); !slices.Equal(applied, want) {
			t.Fatalf("the restart's catch-up applied the state events at %v, want only %v, the one the live consumer never received: the live consumer applied %v, and the cursor stood at %d before the restart",
				applied, want, seqsOf(live...), before)
		}
		if got := statesCursor(t, r.st.Pool(), key); got != missed.Seq {
			t.Fatalf("the cursor after the restart = %d, want %d, the last state event", got, missed.Seq)
		}
	})

	t.Run("an event the live consumer never received holds the cursor below it", func(t *testing.T) {
		t.Parallel()
		r, key := newStatesRestartRig(t)
		first := r.stateEvent(key, 1, "k1")
		r.applied(first)
		missed := r.stateEvent(key, 2, "k2")
		after := r.stateEvent(key, 3, "k3")
		r.applied(after)
		before := statesCursor(t, r.st.Pool(), key)
		if before >= missed.Seq {
			t.Fatalf("the cursor after the live consumer applied %d and not %d = %d, want below %d: it passed a state event nobody applied",
				after.Seq, missed.Seq, before, missed.Seq)
		}

		r.restart(nil)
		applied := r.catchUpSeqs(key)
		if got, want := heldStates(t, r.st.Pool(), key, statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Contains(applied, missed.Seq) || !slices.Equal(got, want) {
			t.Fatalf("the restart's catch-up applied the state events at %v and %s holds %v, want %d among them and %v held: the catch-up applies the event the live consumer missed",
				applied, key, got, missed.Seq, want)
		}
		if want := seqsOf(missed, after); before != first.Seq || !slices.Equal(applied, want) {
			t.Fatalf("the cursor before the restart stood at %d and the catch-up applied %v, want %d and %v: the live consumer raises the cursor over its contiguous run and stops below the gap",
				before, applied, first.Seq, want)
		}
		if got := statesCursor(t, r.st.Pool(), key); got != after.Seq {
			t.Fatalf("the cursor after the restart = %d, want %d", got, after.Seq)
		}
	})

	t.Run("a refused event applied late raises the cursor to itself and no further", func(t *testing.T) {
		t.Parallel()
		r, key := newStatesRestartRig(t)
		for _, statement := range []string{
			`create function refuse_check_state() returns trigger language plpgsql as $$
				begin raise exception 'the store refuses the state of %', new.check_id; end $$`,
			`create trigger refuse_check_state before insert or update on check_states for each row
				when (new.check_id = 'k2') execute function refuse_check_state()`,
		} {
			if _, err := r.st.Pool().Exec(context.Background(), statement); err != nil {
				t.Fatalf("have the store refuse the state of k2: %v", err)
			}
		}
		first := r.stateEvent(key, 1, "k1")
		r.applied(first)
		refused := r.stateEvent(key, 2, "k2")
		r.publish(refused)
		after := r.stateEvent(key, 3, "k3")
		r.publish(after)
		r.waitProcessed(after.ID)
		if r.processed(refused.ID) {
			t.Fatalf("the refused event %d applied while the store refused it: the case's own premise", refused.Seq)
		}
		if got := statesCursor(t, r.st.Pool(), key); got >= refused.Seq {
			t.Fatalf("the cursor after %d applied ahead of the refused %d = %d, want below %d: it passed a state event nobody applied",
				after.Seq, refused.Seq, got, refused.Seq)
		}

		if _, err := r.st.Pool().Exec(context.Background(), `drop trigger refuse_check_state on check_states`); err != nil {
			t.Fatalf("have the store take the state of k2 again: %v", err)
		}
		r.waitProcessed(refused.ID)
		late := statesCursor(t, r.st.Pool(), key)

		r.restart(nil)
		applied := r.catchUpSeqs(key)
		if got, want := heldStates(t, r.st.Pool(), key, statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Equal(got, want) || statesCursor(t, r.st.Pool(), key) != after.Seq {
			t.Fatalf("after the restart %s holds %v at cursor %d, want %v at %d", key, got, statesCursor(t, r.st.Pool(), key), want, after.Seq)
		}
		if want := seqsOf(after); late != refused.Seq || !slices.Equal(applied, want) {
			t.Fatalf("the cursor after the redelivered %d applied stood at %d and the restart's catch-up applied %v, want %d and %v: the cursor rises over the contiguous run, and %d, applied out of order, applies again",
				refused.Seq, late, applied, refused.Seq, want, after.Seq)
		}
	})
}
