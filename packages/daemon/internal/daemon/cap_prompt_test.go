package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// capPromptHead is the head of the pull request the cap's round is reviewed at, spelled as GitHub
// spells one, since a review the review App submits decides a round only when its Legion footer
// names the pull request's head (workflow's refusesRound).
const capPromptHead = "26973163c4b8a90d2e5f1736a8b0c4d9e2f51637"

// The review round cap's prompt reaches each agent of the task, the one whose pod an idle release
// took among them (workflow's recordRound, the daemon's capPrompt). The issue stands in reviewing
// with two counted rounds behind it, its tester's claim released, and the review App's request for
// changes, applied through the workflow engine as the daemon applies it, is the third: the move
// writes the cap's prompt to each of the implementer, the tester and the reviewer. The outbox then
// runs the rows as the daemon does. The reviewer and the implementer hold their topics
// (holderPublisher), and each is handed the prompt once. The tester's first attempt wakes its
// released pod and publishes nothing; the attempt after the wake publishes with keep, and the
// listener keeps the prompt for the role's next holder, which is the woken session. No row of the
// prompt is left.
//
// The control is the prompt sent as a role_message row, which the daemon drops for a role whose
// pod is released, with no wake (roleMessage): the tester's claim stays released and nothing keeps
// its prompt.
func TestTheCapPromptReachesAReleasedRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &holderPublisher{keeps: true}
	runner, _, pool := runnerIn(t, phase.Reviewing, "needs_review", publisher, quietLogger())
	holdSlot(t, pool, "LEGION-208")
	// The move starts the implementer, whose start provisions the issue's working copy.
	runner.provision = func(context.Context, workspace.Request) (workspace.Workspace, error) {
		return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
	}
	records := runner.records
	const reviewApp = "legion-reviewer[bot]"
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 118, Branch: "legion/LEGION-208",
			HeadSHA: capPromptHead, CheckedHead: capPromptHead, Failing: []string{}, State: record.PullRequestOpen,
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewer, Entry: 1, EntryTask: "review this change"}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Rounds: 2})
	}); err != nil {
		t.Fatalf("seed the issue's pull request and rounds: %v", err)
	}
	seedReviewerSession(t, pool, "LEGION", "LEGION-208", "ses-reviewer")
	tester := recordedReleasedClaim(t, runner, claim.RoleTester)
	testerTopic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
	publisher.setAbsent(testerTopic)

	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		ReviewRoundCap: 3, ReviewAppLogin: reviewApp}, quietLogger())
	if result, err := intake.ApplyFact(ctx, pool, "github", "review:round-3", intake.PullRequestReview{Repo: "acme/widgets", Number: 118,
		State: "CHANGES_REQUESTED", CommitID: capPromptHead, HeadSHA: capPromptHead, Author: reviewApp,
		Body: "the round 3 findings" + legionFooter("ses-reviewer", capPromptHead)}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the third request for changes = %+v, %v", result.Refusal, err)
	}
	// keyOf is the key each role's cap_prompt row publishes under (record.OutboxKey), so each topic's
	// publishes are told apart by the row that made them.
	rows, err := pool.Query(ctx, `select payload->>'role', id from outbox where issue = 'LEGION-208' and kind = $1`, string(record.OutboxKindCapPrompt))
	if err != nil {
		t.Fatalf("read the cap's prompt rows: %v", err)
	}
	keyOf := map[claim.Role]string{}
	if _, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var role string
		var id int64
		err := row.Scan(&role, &id)
		keyOf[claim.Role(role)] = record.OutboxKey(id)
		return struct{}{}, err
	}); err != nil {
		t.Fatalf("scan the cap's prompt rows: %v", err)
	}
	handed := func(role claim.Role) []string {
		topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", role))
		key, ok := keyOf[role]
		var said []string
		_, delivered := publisher.snapshot()
		for _, published := range delivered {
			if ok && published.topic == topic && published.key == key {
				said = append(said, published.message)
			}
		}
		return said
	}

	drainAt(t, runner, 0, "the prompts' first attempts")
	if held := tester.Claim(); held.Released() {
		t.Fatalf("the tester is %s by %s after the first attempt, want its released pod woken for the cap's prompt", held.State, held.SuspendedBy)
	}
	if kept := publisher.keptCopies(); len(kept) != 0 {
		t.Fatalf("the first attempt kept %+v, want nothing published to the tester while its pod comes back", kept)
	}
	drainAt(t, runner, 2*time.Minute, "the prompts' attempts after the wake")

	reviewed := handed(claim.RoleReviewer)
	if len(reviewed) != 1 {
		t.Fatalf("the reviewer's topic was handed the cap's prompt %d times (%q), want once", len(reviewed), reviewed)
	}
	if implemented := handed(claim.RoleImplementer); len(implemented) != 1 || implemented[0] != reviewed[0] {
		t.Fatalf("the implementer's topic was handed %q, want the cap's prompt once, the reviewer's words", implemented)
	}
	kept := publisher.keptCopies()
	if len(kept) != 1 || kept[0].topic != testerTopic || !kept[0].keep || kept[0].key != keyOf[claim.RoleTester] || kept[0].message != reviewed[0] {
		t.Fatalf("the listener keeps %+v, want the cap's prompt to the tester's topic %s, kept for its next holder", kept, testerTopic)
	}
	if left := rowsOf(t, pool, record.OutboxKindCapPrompt); left != 0 {
		t.Fatalf("cap prompt rows left = %d, want each finished once its prompt was handed or kept", left)
	}
}

// A cap prompt acts only at the issue's entry that queued it, including its count of returns.
// The cap's own move still delivers it (TestTheCapPromptReachesAReleasedRole); a later entry or
// return drops it before publishing rather than asking a later task to close the old findings.
func TestACapPromptIsDroppedAfterItsEntryOrReturn(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"none", "entry", "return"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			publisher := &holderPublisher{keeps: true}
			runner, _, pool := runnerIn(t, phase.Implementing, "in_progress", publisher, quietLogger())
			const key = "LEGION-208"
			seedReviewerSession(t, pool, "LEGION", key, "ses-reviewer")
			var row record.OutboxRow
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Entry: 1}); err != nil {
					return err
				}
				var err error
				row, err = record.NewFencedRow(ctx, tx, runner.records, key, record.CapPrompt{
					Role: claim.RoleReviewer, Claim: mustClaimToken(t, key, claim.RoleReviewer),
					Body: "Agree on the findings of the capped round.",
				}, time.Now())
				return err
			}); err != nil {
				t.Fatalf("queue the cap prompt at the current entry: %v", err)
			}
			// The database normally sets created_at when the row is enqueued; this direct
			// execution uses the same timestamp so the kept-message hour has not expired.
			row.CreatedAt = row.NextAt
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				switch change {
				case "entry":
					return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Entry: 2})
				case "return":
					return runner.records.RaiseReturns(ctx, tx, key)
				}
				return nil
			}); err != nil {
				t.Fatalf("advance the issue's %s: %v", change, err)
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("deliver the cap prompt after %s: %v", change, err)
			}
			_, delivered := publisher.snapshot()
			want := 0
			if change == "none" {
				want = 1
			}
			if len(delivered) != want {
				t.Fatalf("cap prompt publishes after %s = %+v, want %d: a prompt never acts after its entry or return", change, delivered, want)
			}
		})
	}
}
