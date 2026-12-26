package daemon

import (
	"encoding/json"
	"slices"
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
		applied := catchUpSeqs(t, r.st.Pool(), key)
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
		applied := catchUpSeqs(t, r.st.Pool(), key)
		if got, want := heldStates(t, r.st.Pool(), key, statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Contains(applied, missed.Seq) || !slices.Equal(got, want) {
			t.Fatalf("the restart's catch-up applied the state events at %v and %s holds %v, want %d among them and %v held: the catch-up applies the event the live consumer missed",
				applied, key, got, missed.Seq, want)
		}
		if want := seqsOf(missed); before != first.Seq || !slices.Equal(applied, want) {
			t.Fatalf("the cursor before the restart stood at %d and the catch-up applied %v, want %d and %v: the live consumer raises the cursor over its contiguous run and stops below the gap, and the catch-up applies no event the held states carry",
				before, applied, first.Seq, want)
		}
		if got := statesCursor(t, r.st.Pool(), key); got != after.Seq {
			t.Fatalf("the cursor after the restart = %d, want %d", got, after.Seq)
		}
	})

	t.Run("a refused event applied late raises the cursor to itself and no further", func(t *testing.T) {
		t.Parallel()
		r, key := newStatesRestartRig(t)
		lift := refuseCheckState(t, r.st.Pool(), "k2")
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

		lift()
		r.waitProcessed(refused.ID)
		late := statesCursor(t, r.st.Pool(), key)

		r.restart(nil)
		applied := catchUpSeqs(t, r.st.Pool(), key)
		if got, want := heldStates(t, r.st.Pool(), key, statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Equal(got, want) || statesCursor(t, r.st.Pool(), key) != after.Seq {
			t.Fatalf("after the restart %s holds %v at cursor %d, want %v at %d", key, got, statesCursor(t, r.st.Pool(), key), want, after.Seq)
		}
		if late != refused.Seq || len(applied) != 0 {
			t.Fatalf("the cursor after the redelivered %d applied stood at %d and the restart's catch-up applied %v, want %d and none: the cursor rises over the contiguous run, and the held states carry %d, applied out of order",
				refused.Seq, late, applied, refused.Seq, after.Seq)
		}
	})
}
