// packages/envoy/internal/cipher/requests/judge_route_test.go
// Who a request goes to, against the real database: the judge decides a request only when every
// key of it that needs a decision is a judge key, and a request with any key a person decides goes
// whole to that person (Machine.judgeDecides), whatever the judge would answer of its other keys.
package requests

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestARequestWithAPersonKeyGoesWholeToThePerson: a judge key beside a key that has no judge tag,
// beside an administrator's key, or beside an Anthropic federation key, makes a request that is
// never held for the judge and never handed to it. It is its person's from the start, whole: its
// record names every key it asked for, it waits on that person, and their list shows it. The
// control, the judge key alone, is held and handed to the judge once, with the hold the database
// wrote (PendingRequest.HoldEnds, the row's own judge_until), which is what the judge reads the
// time its hold has left from.
func TestARequestWithAPersonKeyGoesWholeToThePerson(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		names []string
		held  bool
	}{
		{name: "the control: the judge key alone", names: []string{"DEEL_API_KEY"}, held: true},
		{name: "beside a key with no judge tag", names: []string{"DEEL_API_KEY", "UNJUDGED_KEY"}},
		{name: "beside an administrator's key", names: []string{"DEEL_API_KEY", adminSecretName}},
		{name: "beside an Anthropic federation key", names: []string{"DEEL_API_KEY", federationSecretName}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newJudgeFixture(t)
			retag(t, m, policytest.Secret("UNJUDGED_KEY", fixtureOperator, policy.TierHuman, "unjudged-v1"), adminSecret(), federationSecret())
			watched := watchJudge(m)
			req := pendingJudgeable(t, m, enr, key, "post the release notes for INFRA-1353", 600, c.names...)

			asked := make([]string, 0, len(req.Secrets))
			for _, s := range req.Secrets {
				asked = append(asked, s.Name)
			}
			slices.Sort(asked)
			if want := slices.Sorted(slices.Values(c.names)); !slices.Equal(asked, want) {
				t.Errorf("the request names %v; want every key it asked for, %v", asked, want)
			}
			if req.Approver == nil || *req.Approver != fixtureOperator {
				t.Errorf("the request waits on %v; want the keys' person, %s", req.Approver, fixtureOperator)
			}
			var until *time.Time
			if err := m.Store.Pool.QueryRow(t.Context(), `select judge_until from requests where id=$1`, req.ID).Scan(&until); err != nil {
				t.Fatalf("read the request's hold: %v", err)
			}
			if listed := slices.Contains(listedFor(t, m, fixtureOperator), *req.RecordID); listed == c.held {
				t.Errorf("the person's list shows the record: %v; want %v", listed, !c.held)
			}
			if !c.held {
				if len(watched.handed) != 0 || req.JudgeDeciding || until != nil {
					t.Fatalf("a request with a key its person decides was handed to the judge %d times, judge deciding %v, judge_until %v; want it its person's whole, with no hold", len(watched.handed), req.JudgeDeciding, until)
				}
				return
			}
			if len(watched.handed) != 1 || until == nil {
				t.Fatalf("the judge key alone was handed to the judge %d times with judge_until %v; want once, held", len(watched.handed), until)
			}
			if got := watched.handed[0].HoldEnds; !got.Equal(*until) {
				t.Errorf("the judge was handed the hold end %s; want the row's own judge_until, %s", got, *until)
			}
		})
	}
}
