package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAGitHubFactFromAnotherRepositoryChangesNothing(t *testing.T) {
	t.Parallel()
	updated := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	for _, recorded := range []string{"acme/widgets", "acme/other"} {
		facts := []intake.Fact{
			intake.PullRequestOpened{Repo: "acme/other", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "other-head", UpdatedAt: updated},
			intake.PullRequestOpened{Repo: "acme/other", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "other-head", UpdatedAt: updated, Reopened: true},
			intake.PullRequestSynchronized{Repo: "acme/other", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "other-head", UpdatedAt: updated},
			intake.Push{Repo: "acme/other", Branch: "legion/LEGION-209", Before: "head", After: "other-head"},
			intake.PullRequestReview{Repo: "acme/other", Number: 42, ID: 7, State: "approved", CommitID: "head", HeadSHA: "head", Author: testReviewApp, SubmittedAt: updated},
			intake.PullRequestChecks{Repo: "acme/other", Number: 42, HeadSHA: "head", Failing: []string{"unit"}, Cancelled: []string{}, Snapshot: "red", Generation: 9},
			intake.PullRequestMergeability{Repo: "acme/other", Number: 42, Base: "main", Mergeable: record.MergeabilityConflicting},
			intake.PullRequestMerged{Repo: "acme/other", Number: 42, MergeSHA: "merge"},
			intake.PullRequestClosed{Repo: "acme/other", Number: 42, HeadSHA: "head", UpdatedAt: updated},
		}
		for i, fact := range facts {
			t.Run(recorded+"/"+reflect.TypeOf(fact).Name(), func(t *testing.T) {
				pool := migratedPool(t)
				openTree(t, pool)
				parent := "LEGION-208"
				seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent,
					Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "V", LastDispatchSeq: 1}, phase.Reviewing)
				seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: recorded, Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head",
					HeadUpdatedAt: updated.Add(-time.Hour), Failing: []string{}, Generation: 1, State: record.PullRequestOpen})
				before := snapshot(t, pool, recorded)
				applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("other-repository-"+string(rune('a'+i)), fact)
				if after := snapshot(t, pool, recorded); !reflect.DeepEqual(after, before) {
					t.Fatalf("%T from acme/other changed the record:\nbefore %#v\nafter  %#v", fact, before, after)
				}
			})
		}
	}
}

func TestAPullRequestInAnotherSpellingOfTheIssuesRepositoryIsItsOwn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	openTree(t, pool)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
	applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("opened", intake.PullRequestOpened{
		Repo: "Acme/Widgets", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head", UpdatedAt: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)})
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestOnBranch(context.Background(), tx, "LEGION-209", claim.IssueBranch("LEGION-209"))
		return err
	})
	if pr == nil || pr.Number != 42 || pr.Repo != "Acme/Widgets" {
		t.Fatalf("LEGION-209's pull request = %+v, want #42 on Acme/Widgets", pr)
	}
}

var renamedLegion = ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))

func renamedEngine(renames ghrepo.Renames) *Engine {
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.RepositoryRenames = renames
	return engine
}

func seedRenamedTree(t *testing.T, pool *pgxpool.Pool, prRepo string) {
	t.Helper()
	openTree(t, pool)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent,
		Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "V", LastDispatchSeq: 1}, phase.Reviewing)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleReviewer, Claim: "review-claim", HandoffCommit: "head", Summary: "reviewed"})
	seedClaimSession(t, pool, renamedReviewer, "ses-reviewer")
	if prRepo == "" {
		return
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: prRepo, Number: 42, Branch: "legion/LEGION-209",
		HeadSHA: headOne, HeadUpdatedAt: renamedUpdated.Add(-time.Hour), Failing: []string{}, Generation: 1})
}

var renamedUpdated = time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)

const renamedReviewer claim.Token = "legion-legion-legion-209-reviewer"

func TestAGitHubFactNamingARenamedRepositoryAppliesToTheTreeRecordedUnderItsOldName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		prRepo func(repo string) string
		fact   func(repo string) intake.Fact
		want   func(t *testing.T, repo string, after recordSnapshot)
	}{
		{
			name:   "a pull request opened",
			prRepo: func(string) string { return "" },
			fact: func(repo string) intake.Fact {
				return intake.PullRequestOpened{Repo: repo, Number: 42, Branch: "legion/LEGION-209", HeadSHA: headOne, UpdatedAt: renamedUpdated}
			},
			want: func(t *testing.T, repo string, after recordSnapshot) {
				t.Helper()
				if pr := after.PR; pr == nil || pr.Repo != "sjawhar/legion" || pr.Number != 42 || pr.Branch != "legion/LEGION-209" || pr.State != record.PullRequestOpen {
					t.Fatalf("LEGION-209's pull request = %+v, want #42 open on sjawhar/legion, the issue's spelling, from its branch, opened under %s", pr, repo)
				}
			},
		},
		{
			name:   "a checks settlement",
			prRepo: func(repo string) string { return repo },
			fact: func(repo string) intake.Fact {
				return intake.PullRequestChecks{Repo: repo, Number: 42, HeadSHA: headOne, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 7}},
					Generation: 9, Snapshot: "red-head", Failing: []string{"ci"}, Cancelled: []string{}}
			},
			want: func(t *testing.T, _ string, after recordSnapshot) {
				t.Helper()
				pr := after.PR
				if pr == nil || pr.CheckedHead != headOne || len(pr.Failing) != 1 || pr.Failing[0] != "ci" {
					t.Fatalf("LEGION-209's pull request = %+v, want the red settlement of head recorded on it", pr)
				}
				if after.Issue == nil || after.Issue.Phase != phase.Reviewing {
					t.Fatalf("LEGION-209 is in %+v, want the settlement to have left it in reviewing: a settlement moves no issue", after.Issue)
				}
			},
		},
		{
			name:   "a review",
			prRepo: func(repo string) string { return repo },
			fact: func(repo string) intake.Fact {
				return intake.PullRequestReview{Repo: repo, Number: 42, ID: 7, State: "approved", CommitID: headOne, HeadSHA: headOne,
					Author: testReviewApp, SubmittedAt: renamedUpdated, Body: "ship it", Submitted: submittedAt(renamedReviewer, headOne, currentFixtureReviewEntry)}
			},
			want: func(t *testing.T, repo string, after recordSnapshot) {
				t.Helper()
				if len(after.Reviews) != 1 || after.Reviews[0].ReviewID != 7 || after.Reviews[0].Repo != repo {
					t.Fatalf("LEGION-209's pull request reviews = %+v, want recorded review 7 on %s", after.Reviews, repo)
				}
				reviewer := snapshotPhaseRow(t, after.Phases, claim.RoleReviewer)
				if reviewer.Decision == nil || reviewer.Decision.State != "approved" || reviewer.Decision.Head != headOne {
					t.Fatalf("the reviewer's row = %+v, want its round decided by an approval of head", reviewer)
				}
			},
		},
		{
			name:   "a merge",
			prRepo: func(repo string) string { return repo },
			fact: func(repo string) intake.Fact {
				return intake.PullRequestMerged{Repo: repo, Number: 42, MergeSHA: "merge"}
			},
			want: func(t *testing.T, _ string, after recordSnapshot) {
				t.Helper()
				if pr := after.PR; pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge" {
					t.Fatalf("LEGION-209's pull request = %+v, want it recorded merged at merge", pr)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("the pair configured, the fact naming the repository it moved to", func(t *testing.T) {
				pool := migratedPool(t)
				prRepo := tc.prRepo("cybermonklabs/legion")
				seedRenamedTree(t, pool, prRepo)
				applyFacts(t, pool, renamedEngine(renamedLegion))("renamed", tc.fact("cybermonklabs/legion"))
				tc.want(t, "cybermonklabs/legion", snapshot(t, pool, prRepo))
			})
			t.Run("no pair configured, the fact naming the repository the records name", func(t *testing.T) {
				pool := migratedPool(t)
				prRepo := tc.prRepo("sjawhar/legion")
				seedRenamedTree(t, pool, prRepo)
				applyFacts(t, pool, renamedEngine(ghrepo.Renames{}))("matching", tc.fact("sjawhar/legion"))
				tc.want(t, "sjawhar/legion", snapshot(t, pool, prRepo))
			})
			t.Run("no pair configured, the fact naming the repository it moved to", func(t *testing.T) {
				pool := migratedPool(t)
				prRepo := tc.prRepo("cybermonklabs/legion")
				seedRenamedTree(t, pool, prRepo)
				before := snapshot(t, pool, prRepo)
				applyFacts(t, pool, renamedEngine(ghrepo.Renames{}))("unconfigured", tc.fact("cybermonklabs/legion"))
				if after := snapshot(t, pool, prRepo); !reflect.DeepEqual(after, before) {
					t.Fatalf("%s from cybermonklabs/legion with no rename configured changed the record:\nbefore %#v\nafter  %#v", tc.name, before, after)
				}
			})
		})
	}
}

func TestAPullRequestOpenAtTheTransferTakesTheFactsNamingTheRepositoryItMovedTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact func(repo string) intake.Fact
		want func(t *testing.T, after recordSnapshot)
	}{
		{
			name: "a push of a commit",
			fact: func(repo string) intake.Fact {
				return intake.Push{Repo: repo, Branch: "legion/LEGION-209", Before: headOne, After: headTwo, Pusher: "author", Sender: "author"}
			},
			want: func(t *testing.T, after recordSnapshot) {
				t.Helper()
				pr := after.PR
				if pr == nil || len(pr.Pushes) != 1 || pr.Pushes[0].SHA != headTwo || pr.Pushes[0].Before != headOne {
					t.Fatalf("LEGION-209's pull request = %+v, want the push of the new head recorded on it", pr)
				}
			},
		},
		{
			name: "the synchronize of that commit",
			fact: func(repo string) intake.Fact {
				return intake.PullRequestSynchronized{Repo: repo, Number: 42, Branch: "legion/LEGION-209", Before: headOne, HeadSHA: headTwo, Sender: "author", UpdatedAt: renamedUpdated}
			},
			want: func(t *testing.T, after recordSnapshot) {
				t.Helper()
				if pr := after.PR; pr == nil || pr.HeadSHA != headTwo {
					t.Fatalf("LEGION-209's pull request = %+v, want its head moved to the new head", pr)
				}
			},
		},
		{
			name: "that commit's CI result",
			fact: func(repo string) intake.Fact {
				return intake.PullRequestChecks{Repo: repo, Number: 42, HeadSHA: headOne, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 7}},
					Generation: 9, Snapshot: "red-head", Failing: []string{"ci"}, Cancelled: []string{}}
			},
			want: func(t *testing.T, after recordSnapshot) {
				t.Helper()
				pr := after.PR
				if pr == nil || pr.CheckedHead != headOne || len(pr.Failing) != 1 || pr.Failing[0] != "ci" {
					t.Fatalf("LEGION-209's pull request = %+v, want the red settlement of head recorded on it", pr)
				}
				if after.Issue == nil || after.Issue.Phase != phase.Reviewing {
					t.Fatalf("LEGION-209 is in %+v, want the settlement to have left it in reviewing: a settlement moves no issue", after.Issue)
				}
			},
		},
		{
			name: "a review",
			fact: func(repo string) intake.Fact {
				return intake.PullRequestReview{Repo: repo, Number: 42, ID: 7, State: "approved", CommitID: headOne, HeadSHA: headOne,
					Author: testReviewApp, SubmittedAt: renamedUpdated, Body: "ship it", Submitted: submittedAt(renamedReviewer, headOne, currentFixtureReviewEntry)}
			},
			want: func(t *testing.T, after recordSnapshot) {
				t.Helper()
				if len(after.Reviews) != 1 || after.Reviews[0].ReviewID != 7 || after.Reviews[0].Repo != "sjawhar/legion" {
					t.Fatalf("LEGION-209's pull request reviews = %+v, want recorded review 7 on sjawhar/legion", after.Reviews)
				}
				reviewer := snapshotPhaseRow(t, after.Phases, claim.RoleReviewer)
				if reviewer.Decision == nil || reviewer.Decision.State != "approved" || reviewer.Decision.Head != headOne {
					t.Fatalf("the reviewer's row = %+v, want its round decided by an approval of head", reviewer)
				}
			},
		},
		{
			name: "its merge",
			fact: func(repo string) intake.Fact {
				return intake.PullRequestMerged{Repo: repo, Number: 42, MergeSHA: "merge"}
			},
			want: func(t *testing.T, after recordSnapshot) {
				t.Helper()
				if pr := after.PR; pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge" {
					t.Fatalf("LEGION-209's pull request = %+v, want it recorded merged at merge", pr)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("the pair configured, the fact naming the repository it moved to", func(t *testing.T) {
				pool := migratedPool(t)
				seedRenamedTree(t, pool, "sjawhar/legion")
				applyFacts(t, pool, renamedEngine(renamedLegion))("renamed", tc.fact("cybermonklabs/legion"))
				tc.want(t, snapshot(t, pool, "sjawhar/legion"))
			})
			t.Run("no pair configured, the fact naming the repository the row keeps", func(t *testing.T) {
				pool := migratedPool(t)
				seedRenamedTree(t, pool, "sjawhar/legion")
				applyFacts(t, pool, renamedEngine(ghrepo.Renames{}))("matching", tc.fact("sjawhar/legion"))
				tc.want(t, snapshot(t, pool, "sjawhar/legion"))
			})
			t.Run("no pair configured, the fact naming the repository it moved to", func(t *testing.T) {
				pool := migratedPool(t)
				seedRenamedTree(t, pool, "sjawhar/legion")
				before := snapshot(t, pool, "sjawhar/legion")
				applyFacts(t, pool, renamedEngine(ghrepo.Renames{}))("unconfigured", tc.fact("cybermonklabs/legion"))
				if after := snapshot(t, pool, "sjawhar/legion"); !reflect.DeepEqual(after, before) {
					t.Fatalf("%s from cybermonklabs/legion with no rename configured changed the record:\nbefore %#v\nafter  %#v", tc.name, before, after)
				}
			})
		})
	}
}

func snapshotPhaseRow(t *testing.T, rows []record.PhaseRow, role claim.Role) record.PhaseRow {
	t.Helper()
	for _, row := range rows {
		if row.Role == role {
			return row
		}
	}
	t.Fatalf("no %s row among %+v", role, rows)
	return record.PhaseRow{}
}

type recordSnapshot struct {
	Issue   *record.Issue
	PR      *record.PullRequest
	Reviews []record.ReviewFact
	Phases  []record.PhaseRow
	Outbox  int
}

func snapshot(t *testing.T, pool *pgxpool.Pool, prRepo string) recordSnapshot {
	t.Helper()
	var got recordSnapshot
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		if got.Issue, err = records.Issue(context.Background(), tx, "LEGION-209"); err != nil {
			return err
		}
		if got.PR, err = records.PullRequestOnBranch(context.Background(), tx, "LEGION-209", claim.IssueBranch("LEGION-209")); err != nil {
			return err
		}
		// The branch reader uses the issue's stored repository name, not the engine's configured
		// renames. Read reviews under the fixture's pull request key even if that reader finds no row.
		if prRepo != "" {
			got.Reviews, err = records.ReviewFacts(t.Context(), tx, []record.StepPullRequest{{Repo: prRepo, Number: 42}})
			if err != nil {
				return err
			}
		}
		if got.Phases, err = records.Phases(context.Background(), tx, "LEGION-209"); err != nil {
			return err
		}
		return tx.QueryRow(context.Background(), "select count(*) from outbox").Scan(&got.Outbox)
	})
	return got
}
