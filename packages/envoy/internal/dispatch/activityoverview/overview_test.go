package activityoverview

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// stubPulls answers the pull request figures a test gives it, or the error it holds.
type stubPulls struct {
	merged     int
	rows       []IssueRow
	open       NotMerged
	production Production
	gap        string
	err        error
}

func (s stubPulls) Merged(context.Context, Selection) (int, []IssueRow, error) {
	return s.merged, s.rows, s.err
}
func (s stubPulls) Open(context.Context, Selection) (NotMerged, error) { return s.open, s.err }
func (s stubPulls) MergedGap() string                                  { return s.gap }
func (s stubPulls) Production(context.Context, Selection) (Production, error) {
	return s.production, s.err
}

type stubHours map[string]int64

func (s stubHours) TreeHours(context.Context, Selection, []string) (map[string]int64, error) {
	return s, nil
}

// readWith answers an Overview from the reader's own rules, with the counts a pass would have
// left: the test runs assemble, never a copy of what it does.
func readWith(t *testing.T, reader *Reader, pass Source) Overview {
	t.Helper()
	return reader.assemble(context.Background(), Selection{Checkpoint: start, To: cut}, pass,
		counts{Total: 6, Open: 3, Done: 2, Blocked: 1})
}

func TestWithNoPullSourceEveryPullFigureIsUnknownAndShowsNoNumber(t *testing.T) {
	answer := readWith(t, &Reader{}, current())
	for name, claim := range map[string]Coverage{
		"merged": answer.Claims.Merged, "openPulls": answer.Claims.OpenPulls,
		"production": answer.Claims.Production, "agentHours": answer.Claims.AgentHours,
	} {
		if claim.State != Unknown {
			t.Errorf("%s: state = %q, want unknown where nothing reads it", name, claim.State)
		}
		if claim.Detail == nil || *claim.Detail == "" {
			t.Errorf("%s: an unknown figure says why, got no words", name)
		}
	}
	// No card shows a zero it cannot stand behind.
	if answer.Done != nil {
		t.Errorf("done = %+v, want none: its merge count has no source", answer.Done)
	}
	for name, value := range map[string]any{"production": answer.Production, "notMerged": answer.NotMerged} {
		if value != nil && !isNil(value) {
			t.Errorf("%s = %+v, want none: a figure with no source shows no number", name, value)
		}
	}
	// The figures that do have a source keep their numbers.
	if answer.OpenWork == nil || answer.OpenWork.Open != 3 {
		t.Errorf("openWork = %+v, want the issue rows' own numbers", answer.OpenWork)
	}
}

func isNil(value any) bool {
	switch typed := value.(type) {
	case *Production:
		return typed == nil
	case *NotMerged:
		return typed == nil
	default:
		return false
	}
}

func TestAPullReadThatFailsLeavesItsFigureUnknownWithWhatFailed(t *testing.T) {
	answer := readWith(t, &Reader{Merges: stubPulls{err: errors.New("the store did not answer")}, Open: stubPulls{err: errors.New("the store did not answer")}, Deploys: stubPulls{err: errors.New("the store did not answer")}}, current())
	if answer.Claims.Merged.State != Unknown || answer.Claims.Merged.Detail == nil {
		t.Fatalf("merged = %+v, want unknown with its reason", answer.Claims.Merged)
	}
	if !strings.Contains(*answer.Claims.Merged.Detail, "did not answer") {
		t.Errorf("detail = %q, want what failed", *answer.Claims.Merged.Detail)
	}
	if answer.NotMerged != nil || answer.Production != nil {
		t.Error("a failed read leaves no card showing a number")
	}
}

func TestNothingPlacedWithSomethingNotKnownIsUnknownNotAZero(t *testing.T) {
	pulls := stubPulls{production: Production{NotKnown: 4,
		Reasons: []ProductionReason{{Reason: "the mirror does not hold the merge commit", Merges: 4}}}}
	answer := readWith(t, &Reader{Merges: pulls, Open: pulls, Deploys: pulls}, current())
	if answer.Production != nil {
		t.Fatalf("production = %+v, want none: 0/0/0 with four merges not known is no zero to show", answer.Production)
	}
	if answer.Claims.Production.State != Unknown {
		t.Errorf("production claim = %q, want unknown", answer.Claims.Production.State)
	}
}

func TestAPlacedProductionFigureKeepsItsCountsAndReasons(t *testing.T) {
	pulls := stubPulls{production: Production{InProduction: 2, Partly: 1, Waiting: 1, NotKnown: 1,
		Reasons: []ProductionReason{{Reason: "a changed path lies outside every program folder", Merges: 1}}}}
	answer := readWith(t, &Reader{Merges: pulls, Open: pulls, Deploys: pulls}, current())
	if answer.Production == nil {
		t.Fatal("production = none, want the counts of a figure that placed merges")
	}
	if answer.Production.NotKnown != 1 || len(answer.Production.Reasons) != 1 {
		t.Errorf("production = %+v, want its not-known count and reason kept beside the placed ones", answer.Production)
	}
	if answer.Claims.Production.State != Complete {
		t.Errorf("production claim = %q, want complete", answer.Claims.Production.State)
	}
}

func TestARowWhoseTimeIsNotMeasuredKeepsNoneRatherThanAZero(t *testing.T) {
	rows := []IssueRow{{Key: "DEMO-1"}, {Key: "DEMO-2"}}
	answer := readWith(t, &Reader{Merges: stubPulls{rows: rows}, Hours: stubHours{"DEMO-1": 3_600_000}}, current())
	if answer.Rows == nil || len(*answer.Rows) != 2 {
		t.Fatalf("rows = %v, want the two the merges name", answer.Rows)
	}
	read := *answer.Rows
	if read[0].AgentMs == nil || *read[0].AgentMs != 3_600_000 {
		t.Errorf("DEMO-1 agentMs = %v, want its measured time", read[0].AgentMs)
	}
	if read[1].AgentMs != nil {
		t.Errorf("DEMO-2 agentMs = %v, want none: an unmeasured tree shows no time", *read[1].AgentMs)
	}
}

func TestAPassThatSaysNothingShowsNoIssueFigureAtAll(t *testing.T) {
	answer := readWith(t, &Reader{}, Source{Missing: true, Reason: noPass})
	if answer.OpenWork != nil || answer.ShouldMove != nil || answer.Done != nil {
		t.Error("with no pass, no card of the issue rows shows a number")
	}
	for name, claim := range map[string]Coverage{
		"counts": answer.Claims.Counts, "finished": answer.Claims.Finished, "shouldMove": answer.Claims.ShouldMove,
	} {
		if claim.State != Unknown || claim.Through != nil {
			t.Errorf("%s = %+v, want unknown with no read-through time", name, claim)
		}
	}
}

// A claim is computed from the payload it describes, never alongside it: a claim that reads
// finished over a Done card with no numbers tells a reader the figure is answered when the page
// shows nothing, which is the empty answer this page exists to replace.
// It constructs the empty-Done case rather than discovering it. An earlier form skipped when the
// answer carried a Done payload, so a change to what Done carries would have made this test
// report success without checking anything: a skip is a green line in the log.
func TestNoClaimSaysFinishedOverAnEmptyDonePayload(t *testing.T) {
	answer := readWith(t, &Reader{}, current())
	// With no merge source the Done card cannot be answered, so dropDone takes it away. Where a
	// later change leaves a payload here, this test fails rather than quietly stopping testing.
	if answer.Done != nil {
		t.Fatalf("done = %+v: this test could not build the state it describes, an answer whose Done card carries no numbers",
			answer.Done)
	}
	for name, claim := range map[string]Coverage{
		"finished": answer.Claims.Finished, "merged": answer.Claims.Merged,
	} {
		if claim.State != Unknown {
			t.Errorf("done is empty and claims.%s reads %q: a claim must follow the payload it describes, so with no payload it is unknown with its reason",
				name, claim.State)
		}
		if claim.State == Unknown && (claim.Detail == nil || *claim.Detail == "") {
			t.Errorf("claims.%s is unknown and says nothing; an unknown figure names why", name)
		}
	}
}

// The Should move card names a rule: the unclaimed issues of resolved priority 0 or 1, not done
// or closed, waiting on no open prerequisite, that nothing has moved since the checkpoint. A
// number computed another way under that heading is a false clear, because a reader trusts it
// for what the heading says it counts.
func TestShouldMoveIsUnknownUntilItsOwnRuleIsBuilt(t *testing.T) {
	answer := readWith(t, &Reader{}, current())
	if answer.ShouldMove != nil {
		t.Errorf("shouldMove = %+v, want none: this branch applies none of the card's conditions, so it shows no count",
			answer.ShouldMove)
	}
	claim := answer.Claims.ShouldMove
	if claim.State != Unknown {
		t.Fatalf("claims.shouldMove = %q, want unknown while the rule is not built here", claim.State)
	}
	if claim.Detail == nil || *claim.Detail == "" {
		t.Fatal("an unknown figure names why, got no words")
	}
	// The reason names the mechanism, not only the absence.
	for _, word := range []string{"priority", "claim"} {
		if !strings.Contains(*claim.Detail, word) {
			t.Errorf("detail = %q, want it to name %q among the conditions it cannot apply", *claim.Detail, word)
		}
	}
}

// An empty list says "none exist"; data that was never read must say so instead, as agentMs
// does, or a reader takes a section nobody filled for a quiet week.
func TestTheRowsAndTheDoneListTellNoneExistFromNotRead(t *testing.T) {
	unread := readWith(t, &Reader{}, current())
	if unread.Rows != nil {
		t.Errorf("rows = %v, want none: with no source they are not read, which an empty list would hide", *unread.Rows)
	}
	if unread.DoneByIssue != nil {
		t.Errorf("doneByIssue = %v, want none: with no source it is not read", *unread.DoneByIssue)
	}
	if unread.RowsTotal != nil {
		t.Errorf("rowsTotal = %d, want none: a total of zero over rows nobody read is a number that says more than the data", *unread.RowsTotal)
	}
	// A source that answers with nothing is the other case: the lists are empty, not absent.
	quiet := readWith(t, &Reader{Merges: stubPulls{}, Open: stubPulls{}, Deploys: stubPulls{}}, current())
	if quiet.Rows == nil || len(*quiet.Rows) != 0 {
		t.Errorf("rows = %v, want an empty list: the source answered, and it names no row", quiet.Rows)
	}
	if quiet.RowsTotal == nil || *quiet.RowsTotal != 0 {
		t.Errorf("rowsTotal = %v, want 0: the source answered", quiet.RowsTotal)
	}
}

// The merge figure states the limit of its source rather than reading complete over it: the
// credit at merge is not read here, and a reader must be able to tell that from a figure that
// has nothing to state.
func TestTheMergeFigureStatesItsCreditGapAndNeverReadsComplete(t *testing.T) {
	// The Done card carries one payload for two halves, so its finished half is answered here
	// too: this test is about the merge figure's gap, not about a card with a half missing.
	gapped := readWith(t, &Reader{Merges: stubPulls{merged: 4, gap: creditMovedGap},
		Completions: stubFinished{}}, current())
	if gapped.Claims.Merged.State != Partial {
		t.Fatalf("claims.merged = %q, want partial: its source cannot answer the credit at merge",
			gapped.Claims.Merged.State)
	}
	detail := gapped.Claims.Merged.Detail
	if detail == nil || !strings.Contains(*detail, "credited to when it merged") {
		t.Errorf("detail = %v, want it to name the credit at merge", detail)
	}
	if gapped.Done == nil || gapped.Done.Merged != 4 {
		t.Errorf("done = %+v, want the merge count beside the gap: a stated limit is not a silence", gapped.Done)
	}
	// A source with nothing to state reads complete, so the gap means something.
	clean := readWith(t, &Reader{Merges: stubPulls{merged: 4}, Completions: stubFinished{}}, current())
	if clean.Claims.Merged.State != Complete {
		t.Errorf("claims.merged = %q with no gap, want complete", clean.Claims.Merged.State)
	}
}

// Every open pull request lands in exactly one group, so the groups sum to the total; and one
// whose reason these rows cannot tell is "reason not known" with why, never a group it might
// not belong to.
func TestTheNotMergedGroupsSumToTheOpenTotalAndGuessNoReason(t *testing.T) {
	waits := OpenPull{Repository: "acme/x", Number: 1, Reason: reasonWaitsForIssue}
	unknown := OpenPull{Repository: "acme/x", Number: 2, Reason: reasonNotKnown}
	open := NotMerged{Total: 3, Groups: groupsOf(map[NotMergedReason][]OpenPull{
		reasonWaitsForIssue: {waits},
		reasonNotKnown:      {unknown, {Repository: "acme/x", Number: 3, Reason: reasonNotKnown}},
	})}
	answer := readWith(t, &Reader{Open: stubPulls{open: open}}, current())
	if answer.NotMerged == nil {
		t.Fatal("notMerged = none, want the card its source answered")
	}
	sum := 0
	for _, group := range answer.NotMerged.Groups {
		sum += group.Count
		if group.Count != len(group.Rows) {
			t.Errorf("group %q counts %d over %d rows", group.Reason, group.Count, len(group.Rows))
		}
		if group.Label == "" {
			t.Errorf("group %q has no words for the card", group.Reason)
		}
	}
	if sum != answer.NotMerged.Total {
		t.Errorf("the groups sum to %d over a total of %d: every open pull request lands in exactly one",
			sum, answer.NotMerged.Total)
	}
	// The largest group comes first, so the card reads in the order the Activity page shows.
	if answer.NotMerged.Groups[0].Reason != reasonNotKnown {
		t.Errorf("the first group is %q, want the largest", answer.NotMerged.Groups[0].Reason)
	}
}

// A reason this build cannot tell says so, and says it in words that tell "not read here" from
// "Dispatch cannot know".
func TestAnUnreadableReasonNamesWhatIsNotReadRatherThanGuessing(t *testing.T) {
	if !strings.Contains(reasonUnreadable, "not read here yet") {
		t.Errorf("the unreadable reason is %q; it must tell a reader this build does not read it", reasonUnreadable)
	}
	for _, rows := range []string{"pull_request_reviews", "pull_request_window_checks"} {
		if !strings.Contains(reasonUnreadable, rows) {
			t.Errorf("the unreadable reason does not name %s, so a reader cannot check it", rows)
		}
	}
}

// stubMoves answers the Should move card a test gives it.
// stubFinished answers a period with no completions, so the Done card's finished half is
// answered and the card stands.
type stubFinished struct{}

func (stubFinished) InPeriod(context.Context, Selection) (int, []DoneIssue, error) {
	return 0, []DoneIssue{}, nil
}

type stubMoves struct {
	card    *ShouldMove
	gap     string
	unknown string
}

func (s stubMoves) ShouldMove(context.Context, Selection) (*ShouldMove, string, string, error) {
	return s.card, s.gap, s.unknown, nil
}

func TestShouldMoveShowsItsCountsWithTheGapTheyCarry(t *testing.T) {
	card := &ShouldMove{Count: 3, Unclaimed: 11}
	answer := readWith(t, &Reader{Moves: stubMoves{card: card, gap: inheritedPriorityGap}}, current())
	if answer.ShouldMove == nil || answer.ShouldMove.Count != 3 || answer.ShouldMove.Unclaimed != 11 {
		t.Fatalf("shouldMove = %+v, want the card its rule counted", answer.ShouldMove)
	}
	if answer.Claims.ShouldMove.State != Partial {
		t.Errorf("claims.shouldMove = %q, want partial: the inherited priority is not read here",
			answer.Claims.ShouldMove.State)
	}
	if detail := answer.Claims.ShouldMove.Detail; detail == nil || !strings.Contains(*detail, "inherits") {
		t.Errorf("detail = %v, want it to name the inherited priority it cannot read", detail)
	}
}

// At the edge of the retained rows the card shows no count at all: a zero there reads as
// "nothing is ignored" exactly where the rows can see least.
func TestShouldMoveShowsNoCountWhenTheCheckpointReachesPastTheRows(t *testing.T) {
	oldest := cut.Add(-48 * time.Hour)
	answer := readWith(t, &Reader{Moves: stubMoves{unknown: retentionRefusal(oldest)}}, current())
	if answer.ShouldMove != nil {
		t.Fatalf("shouldMove = %+v, want no count at the edge of the rows", answer.ShouldMove)
	}
	claim := answer.Claims.ShouldMove
	if claim.State != Unknown {
		t.Fatalf("claims.shouldMove = %q, want unknown", claim.State)
	}
	if claim.Detail == nil || !strings.Contains(*claim.Detail, "oldest change") {
		t.Errorf("detail = %v, want it to name the oldest change the rows hold", claim.Detail)
	}
	// The refusal names the moment, so a reader can tell how far back the rows reach.
	if !strings.Contains(retentionRefusal(oldest), moment(oldest)) {
		t.Error("the refusal does not name the oldest change's time")
	}
}

// A gap must say why in words our own rows support. "The moves are recorded" was such a claim
// and it was wrong: pull_request_attribution_moves is one row per pull request, a second move
// replaces it, and no writer fills it. The gap names the attribution events instead, which are
// what carries the credit at merge.
func TestTheMergedGapNamesTheEventsAndClaimsNoRecordedMoves(t *testing.T) {
	if !strings.Contains(creditMovedGap, "issue.pull_request_attribution_changed") {
		t.Errorf("the gap is %q; it must name the events that carry the credit at merge", creditMovedGap)
	}
	if strings.Contains(creditMovedGap, "the moves are recorded") {
		t.Errorf("the gap is %q; our rows do not support that claim: no writer fills the moves table", creditMovedGap)
	}
	if !strings.Contains(creditMovedGap, "no read of them is exported") {
		t.Errorf("the gap is %q; it must say why the credit at merge is not read here", creditMovedGap)
	}
}

// With delivery's set-read the five groups that read "reason not known" take their own reason,
// and the open prerequisite still decides first, because that is the one hold these rows know
// and delivery's do not.
func TestTheHeldReadGivesEachOpenPullRequestItsOwnReason(t *testing.T) {
	reader := &Open{}
	blocked := map[string]bool{"DEMO-9": true}
	waiting := delivery.PullRequestRef{Repo: "acme/x", Number: 9}
	failing := delivery.PullRequestRef{Repo: "acme/x", Number: 1}
	absent := delivery.PullRequestRef{Repo: "acme/x", Number: 2}
	// With no set-read every reason is not known, which is how the card read before it landed.
	if reason, why := reader.reasonOf(failing, "DEMO-1", blocked, nil); reason != reasonNotKnown ||
		!strings.Contains(why, "not read here yet") {
		t.Errorf("with no held read: reason = %q (%q), want reason_not_known naming the absent read", reason, why)
	}
	reader.Held = func(context.Context, store.Queryer, []delivery.PullRequestRef) (map[delivery.PullRequestRef]delivery.Held, error) {
		return map[delivery.PullRequestRef]delivery.Held{
			failing: {Reason: delivery.HeldByFailingCheck, Detail: "build"},
			waiting: {Reason: delivery.HeldAsDraft},
		}, nil
	}
	if reason, why := reader.reasonOf(failing, "DEMO-1", blocked, map[delivery.PullRequestRef]delivery.Held{
		failing: {Reason: delivery.HeldByFailingCheck, Detail: "build"},
	}); reason != NotMergedReason(delivery.HeldByFailingCheck) || why != "build" {
		t.Errorf("reason = %q (%q), want the failing check and its name", reason, why)
	}
	// The issue's open prerequisite decides before delivery's own hold.
	if reason, _ := reader.reasonOf(waiting, "DEMO-9", blocked, map[delivery.PullRequestRef]delivery.Held{
		waiting: {Reason: delivery.HeldAsDraft},
	}); reason != reasonWaitsForIssue {
		t.Errorf("reason = %q, want the open prerequisite, which delivery's rows do not know", reason)
	}
	// A pull request delivery holds no open row of is not known, with why, never a guessed group.
	reason, why := reader.reasonOf(absent, "DEMO-2", blocked, map[delivery.PullRequestRef]delivery.Held{})
	if reason != reasonNotKnown || !strings.Contains(why, "no open row") {
		t.Errorf("reason = %q (%q), want reason_not_known naming that delivery holds no row", reason, why)
	}
	// Every reason the set-read can answer has words for the card.
	for _, held := range []delivery.HeldReason{delivery.HeldByFailingCheck, delivery.HeldByChangesRequested,
		delivery.HeldOutOfQueue, delivery.HeldAsDraft, delivery.HeldApprovedNotMerged, delivery.HeldNoApproval} {
		if labels[NotMergedReason(held)] == "" {
			t.Errorf("the group %q has no words for the card", held)
		}
	}
}
