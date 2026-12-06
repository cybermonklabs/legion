package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A member of the tree whose holder row owes the gate's opening and no item is told by a task of
// its own: record.OwedNews of an earlier release (record/design_news.go) owes it "that opening, with
// no item where it is owed none", since "no role message told this opening, and a task of its own
// does (MemberNews with no Items)". That release's summary said of such a member only what was true,
// "owed news of the approved design" (workflow/design_news.go, memberWords). dispatch://INFRA-175's
// R5, which dispatch://INFRA-3686's R8 keeps, has "The root architect's message names each issue
// with what changed for it", and R2 has a text state "the state that the reader acts on that its
// event has". So the summary names such a member as told by a task, and owes it no item.
func TestTheRootArchitectsSummaryOfAMemberOwedOnlyTheOpeningTellsItByATaskAndOwesItNoItem(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileRoot, record.AudienceArchitect, 4)
	r.told(reconcileChild, record.AudienceHolder, 5)
	r.owesOpening(reconcileChild, record.AudienceHolder)
	r.record(reconcilePair, "")
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)
	r.holder(reconcileChild, claim.RoleImplementer, supervise.StateWorking, "", 1)

	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	var summary *entryStartRow
	starts := r.newsStarts()
	for i, start := range starts {
		if start.row.Issue == reconcileRoot && start.request.Role == claim.RoleArchitect {
			summary = &starts[i]
		}
	}
	if summary == nil {
		t.Fatalf("the news-only starts = %v, want the root architect's summary", startsTo(starts))
	}
	machine := r.machine(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 0)
	if err := r.runner.execute(r.ctx, summary.row); err != nil {
		t.Fatalf("run the root architect's news-only start: %v", err)
	}
	task, _ := pendingNews(t, machine)
	t.Logf("the root architect's task:\n%s", task)
	rec := newsRecordOf(t, task, "root_architect", reconcileRoot)

	line := rec.member(reconcileChild)
	if line == "" || strings.Contains(line, "told=nothing") || strings.Contains(line, "told=not_yet") {
		t.Fatalf("the summary's row for %s = %q, want it told by a task: its holder row owes the opening", reconcileChild, line)
	}
	for _, owed := range rec.owed(t) {
		if strings.HasPrefix(owed, reconcileChild+": ") {
			t.Fatalf("the summary owes %s an item (%q), want none: its holder took version 5", reconcileChild, owed)
		}
	}
}
