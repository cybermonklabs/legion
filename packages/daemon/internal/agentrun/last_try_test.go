package agentrun_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func TestOnlyTheFailureThatUsesUpTheNewTriesIsTheLastTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		ends := r.daemon.ends()
		if got, want := len(ends), 1+r.settings.NewTries; got != want {
			t.Fatalf("the daemon got %d ends, want %d: %+v", got, want, ends)
		}
		for i, end := range ends[:len(ends)-1] {
			if end.LastTry || end.NextTry.IsZero() {
				t.Fatalf("end %d of %d says last try %t with the new try at %s, want a new try and no last try",
					i+1, len(ends), end.LastTry, end.NextTry)
			}
		}
		if last := ends[len(ends)-1]; last.Reason != launcherwire.EndReasonFailed || !last.LastTry || !last.NextTry.IsZero() {
			t.Fatalf("the last end = %+v, want a failed turn that says it is the last try and names no new try", last)
		}
	})
}

func TestAFreshConversationHasAllItsNewTries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		before, conversation := len(r.daemon.ends()), r.opened
		r.opened = ""
		r.launch()
		if r.opened == "" || r.opened == conversation {
			t.Fatalf("the new start opened the conversation %q, want one beside %q", r.opened, conversation)
		}
		r.turn("m2", "Do it anew.").next()
		pass(2 * time.Hour)
		ends := r.daemon.ends()[before:]
		if got, want := len(ends), 1+r.settings.NewTries; got != want {
			t.Fatalf("the fresh conversation got %d ends, want %d: %+v", got, want, ends)
		}
		if first := ends[0]; first.LastTry || first.NextTry.IsZero() {
			t.Fatalf("its first failure says last try %t with the new try at %s, want a new try", first.LastTry, first.NextTry)
		}
	})
}

func TestAFailedTurnThatSavedAReportAtTheLimitIsNoLastTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs > r.settings.NewTries {
				key = r.save(report())
			}
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		ends := r.daemon.ends()
		if got, want := len(ends), 1+r.settings.NewTries; got != want {
			t.Fatalf("the daemon got %d ends, want %d: %+v", got, want, ends)
		}
		if last := ends[len(ends)-1]; len(last.Saved) != 1 || last.Saved[0] != key || last.LastTry || !last.NextTry.IsZero() {
			t.Fatalf("the last end = %+v, want the report %s with no new try and no last try: its answer decides what follows", last, key)
		}
	})
}

func failsWith(status int) agentruntest.Outcome {
	return agentruntest.Outcome{Status: status, Error: &acp.RequestError{
		Code:    -32603,
		Message: fmt.Sprintf("Internal error: API Error: %d %s", status, http.StatusText(status)),
		Data:    json.RawMessage(`{"errorKind":"unknown"}`),
	}}
}

func TestAModelErrorThatNoNewTryClearsIsTheLastTryAtOnce(t *testing.T) {
	t.Parallel()
	full := failsWith(http.StatusBadRequest)
	full.Terminal = "prompt_too_long"
	for name, tc := range map[string]struct {
		outcome    agentruntest.Outcome
		last, next bool
	}{
		"a bad request":                    {outcome: failsWith(http.StatusBadRequest), last: true},
		"a model that is not there":        {outcome: failsWith(http.StatusNotFound), last: true},
		"a request that is too large":      {outcome: failsWith(http.StatusRequestEntityTooLarge), last: true},
		"a conversation that is too long":  {outcome: full, last: true},
		"a refused login":                  {outcome: failsWith(http.StatusUnauthorized), next: true},
		"a forbidden request":              {outcome: failsWith(http.StatusForbidden), next: true},
		"too many requests":                {outcome: failsWith(http.StatusTooManyRequests), next: true},
		"an overloaded model":              {outcome: agentruntest.Overloaded(), next: true},
		"a model that refuses the content": {outcome: agentruntest.Outcome{Stop: acp.StopReasonRefusal}, last: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Go on." {
						return turn.Reply("Done.")
					}
					turn.Show()
					return tc.outcome
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Second)
				ends := r.daemon.ends()
				if len(ends) != 1 || ends[0].Reason != launcherwire.EndReasonFailed || ends[0].LastTry != tc.last || ends[0].NextTry.IsZero() == tc.next {
					t.Fatalf("the daemon got the ends %+v, want one failed turn with the last try %t and a new try %t", ends, tc.last, tc.next)
				}
				if !tc.next {
					pass(2 * time.Hour)
					wantPrompts(t, r, "Do it.")
					r.turn("m2", "Go on.").next()
					pass(time.Second)
					wantPrompts(t, r, "Do it.", "Go on.")
					ends = r.daemon.ends()
					if last := ends[len(ends)-1]; last.Reason != launcherwire.EndReasonCompleted || last.Conversation != ends[0].Conversation {
						t.Fatalf("the turn of the next message ended as %+v, want it completed in the conversation %s", last, ends[0].Conversation)
					}
				}
			})
		})
	}
}
