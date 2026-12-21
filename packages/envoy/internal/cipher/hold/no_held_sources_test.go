package hold_test

import (
	"log/slog"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const oldDispatchWarning = "broker: Dispatch's person answer carries no member_kind_as_of, as a Dispatch older than this broker sends; answering each person from the last hold answer kept for them"
const failedStandingWarning = "broker: Dispatch answered a person's member kind but could not read whether it holds their credentials; answering each person from the last hold answer kept for them"

func TestTheGateLogsEachSourceOfAnAnswerWithNoHeld(t *testing.T) {
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is unset")
	}
	st := storetest.Open(t)
	keepHeld(t, st, ada, rigStart)
	keepHeld(t, st, bob, rigStart)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{ada: "full", bob: "full"})
	r := newRig(dispatch.URL, dispatch.Account, st)
	for _, row := range []struct {
		person string
		form   projectaccesstest.AnswerForm
	}{
		{ada, projectaccesstest.AnswerOfAnOlderDispatch},
		{bob, projectaccesstest.AnswerWithNoHeld},
	} {
		dispatch.AnswerAs(row.person, row.form)
		for range 2 {
			if v := r.gate.Decide(t.Context(), row.person); v.Kind != hold.Held {
				t.Errorf("Decide(%s) = %+v; want the last kept hold", row.person, v)
			}
		}
	}
	if calls := dispatch.Calls(); calls != 2 {
		t.Errorf("Dispatch calls = %d; want two, one for each person, then cached reads", calls)
	}
	for _, source := range []string{oldDispatchWarning, failedStandingWarning} {
		if got := r.logs.at(slog.LevelWarn, source, ""); len(got) != 1 {
			t.Errorf("WARN %q logged %d times; want once in the same minute as the other source", source, len(got))
		}
	}
	// A served person would produce an unchecked count if either source were treated as an outage.
	dispatch.AnswerAs(carol, projectaccesstest.AnswerOfAnOlderDispatch)
	dispatch.AnswerAs(dave, projectaccesstest.AnswerWithNoHeld)
	for _, person := range []string{carol, dave} {
		if v := r.gate.Decide(t.Context(), person); v.Kind != hold.Served {
			t.Errorf("Decide(%s) = %+v; want served with no kept hold", person, v)
		}
	}
	if warnings := r.logs.at(slog.LevelWarn, "", ""); len(warnings) != 2 {
		t.Errorf("WARN lines across all people in one minute = %v; want one per source", warnings)
	}
	for _, label := range []string{"not_held", "none"} {
		if got := r.unchecked(t, label); got != 0 {
			t.Errorf("broker_hold_unchecked_total{last_answer=%q} = %d; want zero", label, got)
		}
	}
}
