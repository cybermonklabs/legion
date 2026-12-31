//go:build testhooks

package testserver

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func (r *MarksRig) WriteHead(t *testing.T, repo string, number int, issue string, w apitest.HeadWrite) {
	t.Helper()
	apitest.WriteHeadOf(t, r.Database, repo, number, issue, w)
}

func (r *MarksRig) Settle(t *testing.T) []apitest.CheckStatesEvent {
	t.Helper()
	return SettleOwedBy(t, r.Database, r.Settler)
}

func (r *MarksRig) subjects(t *testing.T, issue string) map[string][]int {
	t.Helper()
	computed, err := delivery.CheckStatesSettlerComputeForTest(r.Settler, poolguard.WithTransactionTracking(t.Context()), issue)
	if err != nil {
		t.Fatalf("compute the states of %s: %v", issue, err)
	}
	subjects := map[string][]int{}
	for _, head := range delivery.CheckStatesComputedHeadsForTest(&computed) {
		subjects[delivery.HeadStatesHeadForTest(&head)] = (*delivery.HeadStatesPullRequestsForTest(&head))
	}
	return subjects
}

func (r *MarksRig) RequireSubjects(t *testing.T, step, issue, repo string, want map[string][]int) {
	t.Helper()
	got := r.subjects(t, issue)
	if !maps.EqualFunc(got, want, slices.Equal[[]int]) {
		t.Fatalf("after %s, %s's heads are %v, want %v", step, issue, apitest.AbbreviatedSubjects(got), apitest.AbbreviatedSubjects(want))
	}
	heads := []string{}
	for head := range want {
		heads = append(heads, repo+"@"+head)
	}
	slices.Sort(heads)
	if published := apitest.PublishedHeads(t, r.Database, issue); !slices.Equal(append([]string{}, published...), heads) {
		t.Fatalf("after %s, %s's published heads are %v, want %v", step, issue, published, heads)
	}
}

func (r *MarksRig) formerHeadsOf(t *testing.T, repo string, number int) []string {
	t.Helper()
	var heads []string
	for _, held := range r.FormerHeads(t) {
		key, sha, _ := strings.Cut(held, "@")
		if strings.EqualFold(key, repo+"#"+strconv.Itoa(number)) {
			heads = append(heads, sha)
		}
	}
	slices.Sort(heads)
	return heads
}

func (r *MarksRig) headOf(t *testing.T, repo string, number int) (state, head string) {
	t.Helper()
	if err := r.Database.Pool.QueryRow(context.Background(),
		`select state, head_sha from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&state, &head); err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	return state, head
}

func (r *MarksRig) RequireFormerHeads(t *testing.T, step string, repo string, number int, want ...string) {
	t.Helper()
	want = slices.Clone(want)
	slices.Sort(want)
	if got := r.formerHeadsOf(t, repo, number); !slices.Equal(got, want) {
		t.Fatalf("after %s, %s#%d holds the former heads %v, want %v", step, repo, number, apitest.Abbreviated(got), apitest.Abbreviated(want))
	}
}

func (r *MarksRig) RequireHead(t *testing.T, step string, repo string, number int, state, head string) {
	t.Helper()
	if gotState, gotHead := r.headOf(t, repo, number); gotState != state || gotHead != head {
		t.Fatalf("after %s, %s#%d is %s at %.7s, want %s at %.7s", step, repo, number, gotState, gotHead, state, head)
	}
}
