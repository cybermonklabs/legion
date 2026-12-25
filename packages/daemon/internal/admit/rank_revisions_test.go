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

func staleByItsInputs(unread *record.RankUnread) bool {
	return unread != nil && unread.Reason != record.RankReasonLineChanged
}

func staleByThePromotion(unread *record.RankUnread) bool {
	return unread != nil && unread.Reason == record.RankReasonLineChanged
}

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
			if got := readTestRank(t, pool, a); got.Decision == nil || !staleByItsInputs(got.Unread) {
				t.Fatalf("the decision stood as current after a later sequence: rank %+v", got)
			}
			if !holdsSlot(t, pool, rankFirst) {
				t.Fatalf("%s did not take the free slot on the stale decision that ranks it", rankFirst)
			}
		})
	}
}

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
			if tc.names == "" && !staleByThePromotion(unread) {
				t.Fatalf("unread = %+v after a title-only change, want only the line change of the promotion the answer made", unread)
			}
			if tc.names != "" && (unread == nil || !strings.Contains(unread.Reason, tc.names)) {
				t.Fatalf("stale reason = %+v, want one naming %s", unread, tc.names)
			}
		})
	}
}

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
			got := readTestRank(t, pool, a)
			if tc.stale && !staleByItsInputs(got.Unread) || !tc.stale && !staleByThePromotion(got.Unread) || !holdsSlot(t, pool, rankFirst) {
				t.Fatalf("rank %+v unread %+v, %s started %t; want stale by an input of its read %t (else only by the promotion's line change) and %s started",
					got, got.Unread, rankFirst, holdsSlot(t, pool, rankFirst), tc.stale, rankFirst)
			}
		})
	}
}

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
		if !staleByItsInputs(readTestRank(t, pool, a).Unread) || !holdsSlot(t, pool, rankFirst) {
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
				got := readTestRank(t, pool, a)
				if carriesRevision && !staleByThePromotion(got.Unread) || !carriesRevision && !staleByItsInputs(got.Unread) || !holdsSlot(t, pool, rankFirst) {
					t.Fatalf("rank = %+v unread %+v, %s started %t; want stale by an input of its read %t (else only by the promotion's line change) and %s started",
						got, got.Unread, rankFirst, holdsSlot(t, pool, rankFirst), !carriesRevision, rankFirst)
				}
			})
		}
	}
}
