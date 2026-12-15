package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// An unrelated edit while Dispatch reads the decision must not stop a waiting issue.
func TestRankReadSurvivesAnUnrelatedIssueEdit(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	seedWaiting(t, pool, rankFirst, "A")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	answer.Revisions = &record.RankReadSet{Issues: map[string]int64{rankFirst: 0}, Projects: map[string]int64{}}
	for seq := int64(2); seq <= 4; seq++ {
		applyUnsettled(t, pool, "rank-test", fmt.Sprintf("unrelated-%d", seq), intake.DispatchIssue{
			Key: rankFirst, Seq: seq, RankRevision: new(int64), Type: "issue.updated", Status: "todo", Title: fmt.Sprintf("title %d", seq),
			Rank: "A", ResolvedRepo: "acme/widgets", HandedOver: true,
		}, a)
	}
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if !holdsSlot(t, pool, rankFirst) {
		t.Fatalf("%s did not start after unrelated edits, rank state = %+v", rankFirst, readTestRank(t, pool, a))
	}
}

// sameRevisions gives every issue and project of the decision's read set a revision of 0, as
// Dispatch answers for inputs that never changed.
func sameRevisions(answer *record.RankDecision) {
	revisions := record.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{}}
	for key := range answer.ReadSet.Issues {
		revisions.Issues[key] = 0
	}
	for project := range answer.ReadSet.Projects {
		revisions.Projects[project] = 0
	}
	answer.Revisions = &revisions
}

// Three decisions and observations each with a later sequence: a decision without revisions is
// stale, as before revisions; a decision with revisions and an observation without one, from an
// older Dispatch, is stale; and a decision without revisions is stale after an unrelated update.
// A stale decision still orders the line, so the issue it ranks takes the free slot.
func TestADecisionWithoutRevisionsComparesSequences(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		decisionRevisions bool
		observed          *int64
		rank              string
	}{
		{"decision without revisions", false, new(int64), "B"},
		{"observation without a revision", true, nil, "B"},
		{"decision without revisions and an unrelated update", false, nil, "A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, a := migratedPool(t), quiet(t, 1)
			seedWaiting(t, pool, rankFirst, "A")
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			if tc.decisionRevisions {
				sameRevisions(&answer)
			}
			applyUnsettled(t, pool, "rank-test", "observation", intake.DispatchIssue{
				Key: rankFirst, Seq: answer.ReadSet.Issues[rankFirst] + 1, RankRevision: tc.observed, Type: "issue.updated",
				Status: "todo", Title: "renamed", Rank: tc.rank, ResolvedRepo: "acme/widgets", HandedOver: true,
			}, a)
			applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
			if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread == nil {
				t.Fatalf("the decision stood as current after a later sequence: rank %+v", got)
			}
			if !holdsSlot(t, pool, rankFirst) {
				t.Fatalf("%s did not take the free slot on the stale decision that ranks it", rankFirst)
			}
		})
	}
}

// An issue of the decision's priority chain changes: an observation of it with a later revision
// makes the decision stale with a reason that names it, whether it is the grandparent the
// subject's priority comes from or the parent between them that gets a priority of its own. A
// later sequence of the subject with the same revision, its title alone changed, leaves the
// decision current. Stale or current, the decision ranks the subject, which takes the free slot.
func TestALaterRevisionOfAReadIssueMakesTheDecisionStale(t *testing.T) {
	t.Parallel()
	const parent, grandparent = "OTHER-2", "OTHER-3"
	for _, tc := range []struct {
		name  string
		fact  intake.Fact
		names string
	}{
		{"grandparent priority", intake.ForeignIssue{Key: grandparent, Seq: 6, RankRevision: new(int64(1)), Status: "todo"}, grandparent},
		{"parent priority", intake.ForeignIssue{Key: parent, Seq: 5, RankRevision: new(int64(1)), Status: "todo"}, parent},
		{"subject title", intake.DispatchIssue{Key: rankFirst, Seq: 9, RankRevision: new(int64), Type: "issue.updated",
			Status: "todo", Title: "renamed", Rank: "A", ResolvedRepo: "acme/widgets", HandedOver: true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, a := migratedPool(t), quiet(t, 1)
			seedWaiting(t, pool, rankFirst, "A")
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			answer.ReadSet.Issues[parent], answer.ReadSet.Issues[grandparent] = 4, 5
			sameRevisions(&answer)
			applyUnsettled(t, pool, "rank-test", "observation", tc.fact, a)
			applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
			if !holdsSlot(t, pool, rankFirst) {
				t.Fatalf("%s did not take the free slot, rank %+v", rankFirst, readTestRank(t, pool, a))
			}
			unread := readTestRank(t, pool, a).Unread
			if tc.names == "" && unread != nil {
				t.Fatalf("unread = %+v after a title-only change, want the decision current", unread)
			}
			if tc.names != "" && (unread == nil || !strings.Contains(unread.Reason, tc.names)) {
				t.Fatalf("stale reason = %+v, want one naming %s", unread, tc.names)
			}
		})
	}
}

// A decision already taken and stored is compared with each later observation through its stored
// revisions (record.RankDecision.Revisions), not through the answer in memory: a holder's
// title-only event at the decision's revision leaves it current, and the holder's later revision
// makes it stale, naming the holder. The holder keeps the one slot, so the decision stays stored
// rather than spent on a grant.
func TestAStoredDecisionStaysCurrentUntilALaterRevision(t *testing.T) {
	t.Parallel()
	const holder = "LEGION-9"
	pool, a := migratedPool(t), quiet(t, 1)
	seedQuietRoot(t, pool, holder, "C", phase.Implementing)
	seedWaiting(t, pool, rankFirst, "A")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	sameRevisions(&answer)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
		t.Fatalf("rank state after the answer = %+v, want a current decision", got)
	}
	seq := answer.ReadSet.Issues[holder]
	observe := func(id string, seq, revision int64, title string) {
		t.Helper()
		row := issue(t, pool, holder)
		rankFact(t, pool, a, id, intake.DispatchIssue{Key: holder, Seq: seq, RankRevision: &revision, Type: "issue.updated",
			Status: row.DispatchStatus, Title: title, Rank: row.Rank, ResolvedRepo: row.Repo, HandedOver: handed}, a.engine)
	}
	observe("title", seq+1, 0, "renamed")
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
		t.Fatalf("after a title-only event of %s at the decision's revision, rank state = %+v unread %+v; want the decision current",
			holder, got, got.Unread)
	}
	observe("rank-input", seq+2, 1, "renamed")
	if got := readTestRank(t, pool, a); got.Unread == nil || !strings.Contains(got.Unread.Reason, holder) {
		t.Fatalf("after a later revision of %s, rank state = %+v unread %+v; want the decision stale, naming %s",
			holder, got, got.Unread, holder)
	}
	if holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, holder) {
		t.Fatalf("slots = %v, want %s alone", slots(t, pool), holder)
	}
}

// Another project's rank setting is an input of a decision that read one of its issues: a later
// revision of it makes the decision stale, and an update of it at the same revision does not.
// Stale or current, the decision ranks the waiting issue, which takes the free slot.
func TestASettingChangeOfAnotherProjectMakesTheDecisionStale(t *testing.T) {
	t.Parallel()
	const other = "OTHER"
	for _, tc := range []struct {
		name     string
		revision int64
		stale    bool
	}{
		{"unrelated project update", 0, false},
		{"changed setting", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, a := migratedPool(t), quiet(t, 1)
			seedWaiting(t, pool, rankFirst, "A")
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			answer.ReadSet.Issues["OTHER-1"] = 3
			answer.ReadSet.Projects[other] = 1
			sameRevisions(&answer)
			applyUnsettled(t, pool, "rank-test", "project", intake.ProjectUpdated{Project: other, Seq: 2, RankRevision: &tc.revision}, a)
			applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
			if got := readTestRank(t, pool, a); (got.Unread != nil) != tc.stale || !holdsSlot(t, pool, rankFirst) {
				t.Fatalf("rank %+v unread %+v, %s started %t; want stale %t and %s started", got, got.Unread, rankFirst,
					holdsSlot(t, pool, rankFirst), tc.stale, rankFirst)
			}
		})
	}
}

// The rules of the rank decision that revisions do not replace still hold for a decision that
// carries revisions, with every observation at the decision's own revisions: the four tests of
// those rules run again with revisions (rankRuleLine, rankRuleHolders, rankRuleWaiting,
// rankRuleHiddenExpiry), and an issue outside the read that waits on one in it still makes the
// decision stale, though it still orders the line.
func TestTheRestOfTheRankRuleHoldsWithRevisions(t *testing.T) {
	t.Parallel()
	t.Run("outside-blocker", func(t *testing.T) {
		t.Parallel()
		pool, a := migratedPool(t), quiet(t, 1)
		seedWaiting(t, pool, rankFirst, "A")
		rankBoot(t, pool, a)
		ask := rankAsk(t, a)
		answer := buildRuleRank(t, pool, a, ask, true)
		applyUnsettled(t, pool, "rank-test", "new-dependency", intake.ForeignIssue{
			Key: "OTHER-4", Seq: 2, RankRevision: new(int64), Status: "todo", Blockers: []string{rankFirst},
		}, a)
		applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
		if readTestRank(t, pool, a).Unread == nil || !holdsSlot(t, pool, rankFirst) {
			t.Fatalf("rank %+v, slots %v; want the decision stale and %s on the free slot it still ranks", readTestRank(t, pool, a), slots(t, pool), rankFirst)
		}
	})
	for name, rule := range map[string]func(*testing.T, bool){
		"line": rankRuleLine, "holders": rankRuleHolders, "waiting": rankRuleWaiting, "hidden-expiry": rankRuleHiddenExpiry,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rule(t, true)
		})
	}
}

// Listing, detail and controller observations preserve a rank-revision-aware answer across a
// title-only change. An older Dispatch read without a revision still fences by sequence: the answer
// is kept stale, and still ranks the waiting issue onto the free slot.
func TestRankReadSurvivesUnrelatedIssueObservations(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"listing", "detail", "controller"} {
		for _, carriesRevision := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/revision=%t", path, carriesRevision), func(t *testing.T) {
				pool, a := migratedPool(t), quiet(t, 1)
				seedWaiting(t, pool, rankFirst, "A")
				rankBoot(t, pool, a)
				ask := rankAsk(t, a)
				answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
				answer.Revisions = &record.RankReadSet{Issues: map[string]int64{rankFirst: 0}, Projects: map[string]int64{}}
				var revision *int64
				if carriesRevision {
					revision = new(int64)
				}
				switch path {
				case "listing":
					issue := dispatch.IssueSummary{Key: rankFirst, LastSeq: 2, RankRevision: revision,
						Title: "new title", Status: "todo", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
					if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
						_, err := a.Recover(ctx, tx, []intake.DispatchIssue{intake.ListedIssue(issue)}, 0, intake.DispatchConsumerPosition{Idle: true})
						return err
					}); err != nil {
						t.Fatal(err)
					}
				case "detail":
					const key = "OTHER-9"
					answer.ReadSet.Issues[key] = 1
					answer.Revisions.Issues[key] = 0
					issue := dispatch.Issue{Key: key, Project: "OTHER", LastSeq: 2, RankRevision: revision,
						Title: "new title", Status: "done", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
					applyUnsettled(t, pool, "rank-test", "detail", intake.ObservedIssue(issue), a)
				case "controller":
					summary := dispatch.IssueSummary{Key: rankFirst, LastSeq: 2, RankRevision: revision,
						Title: "new title", Status: "todo", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}
					applyUnsettled(t, pool, "rank-test", "controller", intake.ControllerTick{
						Observed: []intake.IssueStatus{blockers.Observed(testProject, summary)},
					}, a)
				}
				applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
				if got := readTestRank(t, pool, a); (got.Unread == nil) != carriesRevision || !holdsSlot(t, pool, rankFirst) {
					t.Fatalf("rank = %+v unread %+v, %s started %t; want current %t and %s started", got, got.Unread, rankFirst,
						holdsSlot(t, pool, rankFirst), carriesRevision, rankFirst)
				}
			})
		}
	}
}
