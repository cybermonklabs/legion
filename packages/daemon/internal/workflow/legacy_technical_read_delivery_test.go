package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestLegacyTasklessLinkedReviewExpiresAfterStandingTaskResumes(t *testing.T) {
	t.Parallel()
	const (
		key       = "LEGION-208"
		other     = "LEGION-209"
		repo      = "acme/docs"
		number    = 46
		head      = "c0ffee"
		handoff   = "legacy-review"
		wantPoint = "technical_read LEGION-208/a/3/technical-read work"
	)
	for _, tc := range []struct{ name, holder string }{
		{"held by the reviewing issue", key},
		{"held by an unrelated issue", other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
			if tc.holder == other {
				seedIssue(t, pool, record.Issue{Key: other, Tree: other, Project: "LEGION", Title: "unrelated issue",
					Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Admitted,
					Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
			}
			records := record.NewStore()
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				for _, task := range []string{"a", "b"} {
					if err := records.HoldTask(ctx, tx, storedTaskID(t, tx, records, key, 1, task), ""); err != nil {
						return err
					}
				}
				// The old handoff predates per-task phase rows. Retain both review runs so
				// the notice can distinguish the reviewer of a from the reviewer of b.
				if _, err := tx.Exec(ctx, `delete from phases where issue = $1 and role = 'reviewer' and step_task in ('a', 'b')`, key); err != nil {
					return err
				}
				return records.ReplacePullRequestLinks(ctx, tx, tc.holder, []record.PullRequestLink{{Repo: repo, Number: number}})
			})
			standAsRows(t, pool, key)
			seedPR(t, pool, record.PullRequest{Issue: tc.holder, Repo: repo, Number: number, Branch: "docs-review", Base: "main",
				State: record.PullRequestOpen, HeadSHA: head, ConflictingHead: head, Failing: []string{}})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				pr, err := records.PullRequestRowByNumber(t.Context(), tx, repo, number)
				if err == nil && (pr == nil || pr.Issue != tc.holder || !pr.Linked || pr.Task != "" || pr.HeadSHA != head || pr.State != record.PullRequestOpen) {
					t.Fatalf("fixture pull request = %+v, want an open link of %s on no task branch at %s", pr, tc.holder, head)
				}
				return err
			})
			now := engine.now()
			engine.cfg.Clock = func() time.Time { return now }
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: wakeTokenOf(t, key, claim.RoleReviewer),
				CompletedAt: now.Add(-30 * time.Minute), HandoffCommit: head, HandoffRecord: handoff, HandoffVersion: 1,
				Decision: &record.ReviewDecision{DeferredStuck: &record.DeferredReviewStuck{
					Repo: repo, Number: number, Head: head, HandoffRecord: handoff, HandoffVersion: 1,
				}}})
			readWait := func() (bool, int64) {
				t.Helper()
				var waiting bool
				var episode int64
				if err := pool.QueryRow(t.Context(), `select coalesce(decision ? 'deferredStuck', false),
					coalesce((decision#>>'{deferredStuck,episode}')::bigint, 0) from phases
					where issue = $1 and role = 'reviewer' and step_task = '' and step_place = 0 and handoff_record = $2`, key, handoff).
					Scan(&waiting, &episode); err != nil {
					t.Fatalf("read taskless reviewer wait: %v", err)
				}
				return waiting, episode
			}
			migrateLegacyTechnicalReads(t, pool)
			waiting, episode := readWait()
			if !waiting || episode == 0 {
				t.Fatalf("migration left wait present=%t episode=%d, want a live migrated episode", waiting, episode)
			}
			if applied := heldReleaseDuePoints(t, pool, engine, key); len(applied) != 1 || applied[0] != wantPoint {
				t.Fatalf("points applied during hold = %q, want %q", applied, wantPoint)
			}
			if issue := issueOf(t, pool, engine, key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Reviewing {
				t.Fatalf("after the work point %s stands in %s with hold %+v, want held from reviewing", key, issue.Phase, issue.Hold)
			}
			if notices := reviewStuckNotices(t, pool); len(notices) != 0 {
				t.Fatalf("review-stuck notices during hold = %+v, want none", notices)
			}
			if tc.holder == other {
				if waiting, _ := readWait(); waiting {
					t.Fatal("the work point kept a wait on another issue's pull request")
				}
				return
			}
			if waiting, got := readWait(); !waiting || got != episode {
				t.Fatalf("held linked review left wait present=%t episode=%d, want the same episode %d", waiting, got, episode)
			}

			seedRecord(t, pool, func(tx pgx.Tx) error {
				return records.ReleaseTask(t.Context(), tx, storedTaskID(t, tx, records, key, 1, "a"))
			})
			standAsRows(t, pool, key)
			now = now.Add(time.Minute)
			if applied := heldReleaseDuePoints(t, pool, engine, key); len(applied) != 1 || applied[0] != wantPoint {
				t.Fatalf("points applied after releasing a = %q, want retry of %q", applied, wantPoint)
			}
			if waiting, _ := readWait(); waiting {
				t.Fatal("the retried point did not clear the taskless reviewer wait after a resumed")
			}
			wantTopic := notify.RoleTopicPrefix + string(agentClaim(t, key, "rev-a"))
			if notices := noticesOf(t, pool, key, "review-stuck"); len(notices) != 1 || notices[0].Topic != wantTopic {
				t.Fatalf("review-stuck notices after expiry = %+v, want one naming a's reviewer topic %q", notices, wantTopic)
			}
		})
	}
}
