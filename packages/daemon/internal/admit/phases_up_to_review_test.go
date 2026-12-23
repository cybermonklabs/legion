package admit

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rowRuleCase is one issue of the readings below: a started root of a live tree of its own,
// standing in one phase of the workflow, with whether the fixture gives it a row and whether it
// holds one after the pass.
type rowRuleCase struct {
	key string
	// stands is the phase its record carries, and from the phase a hold came from, which is
	// the phase its work stands at (record.StandsAt).
	stands phase.Phase
	from   phase.Phase
	// status is the Dispatch status an issue in that phase shows.
	status string
	// seeded gives the issue one of the cap's rows before the pass.
	seeded bool
	// holds is whether it holds a row once the pass has read it.
	holds bool
	why   string
}

// rowRuleRoot records one case as a root of a live tree of its own: its record, its Dispatch
// mirror row and its tree lifecycle, open under the workflow. A root of its own tree is what
// each case is, so no case can be answered by the tree of another, and none of them registers a
// design gate, so no first phase of any of them is in the waiting line.
func rowRuleRoot(t *testing.T, pool *pgxpool.Pool, row rowRuleCase, rank string) {
	t.Helper()
	stands := record.Issue{Key: row.key, Tree: row.key, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: row.key, Phase: row.stands, Generation: 1,
		Status: row.status, DispatchStatus: row.status, Rank: rank, HandedOver: true, LastDispatchSeq: 1}
	if row.from != "" {
		stands.Hold = &record.Hold{From: row.from}
	}
	if row.stands == phase.AwaitingPerson {
		stands.Awaiting = &record.Awaiting{Ask: "ask-" + row.key, Since: record.EventMark{Seq: 5}}
	}
	putIssue(t, pool, stands)
	seedMirror(t, pool, row.key, row.status)
	seedLifecycle(t, pool, row.key)
	if row.seeded {
		takeSlot(t, pool, row.key)
	}
}

// An issue in accepting, retro or merging that holds no row is offered none, though the cap has
// rows free, and a hold from merging stands where merging does: the phases after the review keep
// no row without an approval that binds one (record.SlotRule.KeepsSlotAt), so no pass grants one.
func TestNoPhasePastReviewIsOfferedASlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	rows := []rowRuleCase{
		{key: "LEGION-418", stands: phase.Held, from: phase.Merging, status: "in_progress"},
		{key: "LEGION-430", stands: phase.Accepting, status: "needs_review"},
		{key: "LEGION-431", stands: phase.Retro, status: "retro"},
		{key: "LEGION-432", stands: phase.Merging, status: "retro"},
	}
	for index, row := range rows {
		rowRuleRoot(t, pool, row, string(rune('a'+index)))
	}
	admission := quiet(t, len(rows))

	tick(t, pool, admission, "the first reading")

	assertSlots(t, pool, nil)
	assertWaiting(t, pool, nil)
}
