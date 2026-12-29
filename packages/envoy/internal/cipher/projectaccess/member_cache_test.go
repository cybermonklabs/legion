package projectaccess_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestTheLoginClassifiesTheHoldGatesYoungAndKeptAnswers(t *testing.T) {
	st := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{keptAda: projectaccess.MemberFull})
	r := keepingClientOf(dispatch, st)
	gate := hold.New(hold.Config{Access: r.client, Metrics: r.registry, Now: r.clock.read})
	if verdict := gate.Decide(t.Context(), keptAda); verdict.Kind != hold.Served {
		t.Fatalf("the hold gate = %+v, want served", verdict)
	}
	classify := func(wantCalls int) {
		t.Helper()
		kind, err := r.client.MemberKind(t.Context(), keptAda)
		if err != nil {
			t.Fatal(err)
		}
		member, err := projectaccess.ClassifyMember(kind, keptAda, []string{"example.com"})
		if err != nil || member != rights.MemberFull {
			t.Fatalf("login membership = %q, %v, want full", member, err)
		}
		if got := dispatch.Calls(); got != wantCalls {
			t.Fatalf("the hold and member reads asked Dispatch %d times, want %d", got, wantCalls)
		}
	}
	classify(1)
	dispatch.SetDown(true)
	r.clock.advance(projectaccess.CacheTTL - time.Nanosecond)
	classify(1)
	r.clock.advance(time.Nanosecond)
	if verdict := gate.Decide(t.Context(), keptAda); verdict.Kind != hold.Served {
		t.Fatalf("the hold gate during the outage = %+v, want served from its kept answer", verdict)
	}
	classify(2)
	kept := keptKind(t, st, keptAda, projectaccess.MemberFull, "the gate's read")
	r.clock.advance(kept.Add(projectaccess.KeptAnswerTTL).Sub(r.clock.read()))
	if kind, err := r.client.MemberKind(t.Context(), keptAda); err == nil || kind != "" {
		t.Fatalf("the stale kept answer established membership %q, %v", kind, err)
	}
}
