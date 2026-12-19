package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The outbox's descriptors build a registry with one entry for every kind the outbox runs, the
// kinds of every lane (record.OutboxLanes), and nothing else. The test plants the two mistakes the
// registry refuses in the production list itself: the list less the notice's descriptor is refused
// naming notice, and the list with the notice's descriptor twice is refused naming it.
func TestEveryEffectKindHasOneDescriptor(t *testing.T) {
	t.Parallel()
	kinds := outboxKinds()
	entries := (&outbox{}).descriptors()
	if _, err := outboxkit.NewRegistry(kinds, entries...); err != nil {
		t.Fatalf("the registry of the outbox's descriptors: %v", err)
	}
	if len(entries) != len(kinds) {
		t.Fatalf("the outbox has %d descriptors for %d kinds, want one for each", len(entries), len(kinds))
	}
	var withoutNotice []outboxkit.Entry
	var notice outboxkit.Entry
	for _, entry := range entries {
		if entry.Kind() == record.OutboxKindNotice {
			notice = entry
			continue
		}
		withoutNotice = append(withoutNotice, entry)
	}
	for _, tc := range []struct {
		name    string
		entries []outboxkit.Entry
		want    error
	}{
		{"the descriptors less the notice's", withoutNotice, outboxkit.ErrNoDescriptor},
		{"the descriptors with the notice's twice", append(append([]outboxkit.Entry(nil), entries...), notice), outboxkit.ErrTwoDescriptors},
	} {
		if registry, err := outboxkit.NewRegistry(kinds, tc.entries...); registry != nil || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), string(record.OutboxKindNotice)) {
			t.Errorf("%s: NewRegistry = %v, %v; want no registry and %v naming %s", tc.name, registry, err, tc.want, record.OutboxKindNotice)
		}
	}
}

// The four kinds that spend the implement App's GitHub budgets are deferred behind a rate limit
// another row met on either budget, and no other kind is; the record lane's two kinds, the role
// holders' publication and the project controller's wait on a Dispatch router's 404 for their
// write, and no other kind does. Both sets are written out here rather than read from the
// descriptors, so a descriptor that drops or gains one fails naming its kind.
func TestEachKindsBudgetsAndRouteWaitAreTheOutboxsRules(t *testing.T) {
	t.Parallel()
	spends := map[record.OutboxKind]bool{record.OutboxKindIssueBranch: true, record.OutboxKindTaskBranch: true,
		record.OutboxKindTaskPullRequestsClose: true, record.OutboxKindMergeRead: true}
	waits := map[record.OutboxKind]bool{record.OutboxKindStepRecord: true, record.OutboxKindPlanRecord: true,
		record.OutboxKindRoleHoldersPublish: true, record.OutboxKindProjectControllerPublish: true}
	for _, kind := range outboxKinds() {
		var want []githubrest.Budget
		if spends[kind] {
			want = []githubrest.Budget{githubrest.BudgetCore, githubrest.BudgetSecondary}
		}
		if got := testEffects().Budgets(kind); !slices.Equal(got, want) {
			t.Errorf("Budgets(%s) = %v, want %v", kind, got, want)
		}
		if got := testEffects().RouteWait(kind); got != waits[kind] {
			t.Errorf("RouteWait(%s) = %t, want %t", kind, got, waits[kind])
		}
	}
}

// testEffects is the registry of the outbox's descriptors, whose retry rules do not depend on the
// outbox the descriptors are built on.
var testEffects = sync.OnceValue(func() *outboxkit.Registry { return (&outbox{}).effects() })

// permanentRefusal is whether the outbox finishes row refused on err rather than retrying it: the
// class its kind's descriptor gives err (outboxkit.Registry.Classify).
func permanentRefusal(row record.OutboxRow, err error) bool {
	return testEffects().Classify(row, err) == outboxkit.Permanent
}

// notice runs a notice row as the outbox runs it (execute), through the notice's registered
// descriptor; the row carries the payload its callers also hold.
func (r *outbox) notice(ctx context.Context, row record.OutboxRow, _ record.Notice) error {
	return r.execute(ctx, row)
}
