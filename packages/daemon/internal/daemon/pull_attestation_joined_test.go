package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type joinedAttestationRow struct {
	Issue           string  `json:"issue"`
	Generation      int64   `json:"generation"`
	Task            string  `json:"task"`
	Attester        string  `json:"attester"`
	Place           int     `json:"place"`
	Repo            *string `json:"repo"`
	Number          *int    `json:"pull_request"`
	Step            string  `json:"step"`
	SourceHead      string  `json:"source_head"`
	ReadHead        string  `json:"read_head"`
	Verdict         string  `json:"verdict"`
	Report          string  `json:"report"`
	Attempt         int     `json:"attempt"`
	Entry           int64   `json:"entry"`
	TaskBlockID     string  `json:"task_block_id"`
	AttesterBlockID string  `json:"attester_block_id"`
}

func joinedAttestationList(r *tasksRig, issue string) []joinedAttestationRow {
	r.t.Helper()
	var listed struct {
		Issue        string                 `json:"issue"`
		Attestations []joinedAttestationRow `json:"attestations"`
	}
	r.person(http.MethodGet, "/api/v2/issues/"+issue+"/attestations", nil, http.StatusOK, &listed)
	return listed.Attestations
}

func joinedNamedAttestations(rows []joinedAttestationRow, task, attester string) []joinedAttestationRow {
	var named []joinedAttestationRow
	for _, row := range rows {
		if row.Task == task && row.Attester == attester && row.Repo != nil && row.Number != nil {
			named = append(named, row)
		}
	}
	return named
}

func joinedAttestationOutbox(ctx context.Context, t *testing.T, pool *pgxpool.Pool, issue string) []int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `select id from outbox where issue = $1 and kind = $2 order by id`,
		issue, string(record.OutboxKindAttestationRecord))
	if err != nil {
		t.Fatalf("read the attestation outbox of %s: %v", issue, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan the attestation outbox row: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attestation outbox of %s: %v", issue, err)
	}
	return ids
}

func TestTheDaemonPublishesTheAssignedPullAttestationAndRetriesAfterRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		assign int
	}{
		{"first-pull", 1},
		{"last-pull", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			joinedPullAttestationTrial(t, tc.assign)
		})
	}
}

func joinedPullAttestationTrial(t *testing.T, assign int) {
	ctx := context.Background()
	armed := &atomic.Bool{}
	armed.Store(true)
	lostReply := make(chan int64, 8)
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		issue := r.key
		r.tune = func(o *overrides) {
			o.outboxSweep = time.Second
			o.failOutboxFinish = func(row record.OutboxRow) error {
				if row.Issue == issue && row.Kind == record.OutboxKindAttestationRecord && armed.Load() {
					select {
					case lostReply <- row.ID:
					default:
					}
					return errors.New("the trial loses the attestation reply after the write commits")
				}
				return nil
			}
		}
	}, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	issue := r.key

	pool, err := pgxpool.New(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's outbox: %v", err)
	}
	t.Cleanup(pool.Close)

	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(issue)
	altBranch := branch + "-alternate"
	head := r.repo.Commit(t, branch, map[string]string{"change.txt": "change\n"}, "Implement the change")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+altBranch, head)

	var assignedPull int
	if assign == 1 {
		_, assignedPull = attestationPull(r, branch, head, base)
		attestationPull(r, altBranch, head, base)
	} else {
		attestationPull(r, altBranch, head, base)
		_, assignedPull = attestationPull(r, branch, head, base)
	}
	if assignedPull != assign {
		t.Fatalf("the assigned pull is #%d, want the trial's #%d", assignedPull, assign)
	}

	form := fmt.Sprintf(`:::plan_task{#work role="implementer" merges="true" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review the change.
:::
`, "dispatch://"+issue+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, assignedPull))
	artifact := r.document("plan.md", form)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan = %d %s", status, body)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
	workReceipt := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: assignedPull}})
	work.worker.endTurn()

	review := takeAttestationTask(r, client, "review", claim.RoleReviewer, head, assignedPull)
	expectedPull := review.placement.PullRequest
	if expectedPull != assignedPull {
		t.Fatalf("the daemon assigned the review to pull #%d, want #%d", expectedPull, assignedPull)
	}
	review.submit(t, client, report.Facts{Summary: "Reviewed the change.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()

	view := readTypedPlan(t, client, issue)
	carried := attestationAttempt(t, view, workReceipt.Run).Definition.ID
	checker := attestationAttempt(t, view, review.start.Run).Definition.ID

	lostID := testwait.Receive(t, "the attestation write whose reply the trial loses", lostReply)

	committed := requireOneNamedAttestation(t, r, issue, carried, checker, expectedPull, head)

	if ids := joinedAttestationOutbox(ctx, t, pool, issue); len(ids) != 1 || ids[0] != lostID {
		t.Fatalf("the committed attestation is not pending for retry: outbox rows %v, want the lost row %d", ids, lostID)
	}

	r.d.stop()
	armed.Store(false)
	if _, err := pool.Exec(ctx, "update outbox set lease_until = now() - interval '1 minute' where id = $1", lostID); err != nil {
		t.Fatalf("re-lease the pending attestation row: %v", err)
	}
	rebindHeldPorts(t, &r.cfg)
	r.boot()

	testwait.Eventually(t, "the restarted daemon to retry the attestation and settle its pending write", func() bool {
		return len(joinedAttestationOutbox(ctx, t, pool, issue)) == 0
	})

	settled := requireOneNamedAttestation(t, r, issue, carried, checker, expectedPull, head)
	if !sameJoinedAttestation(committed, settled) {
		t.Fatalf("the retry changed the stored attestation: before %+v, after %+v", committed, settled)
	}
}

func sameJoinedAttestation(a, b joinedAttestationRow) bool {
	if (a.Repo == nil) != (b.Repo == nil) || (a.Number == nil) != (b.Number == nil) {
		return false
	}
	if a.Repo != nil && *a.Repo != *b.Repo {
		return false
	}
	if a.Number != nil && *a.Number != *b.Number {
		return false
	}
	a.Repo, a.Number = b.Repo, b.Number
	return a == b
}

func requireOneNamedAttestation(t *testing.T, r *tasksRig, issue, carried, checker string, pull int, head string) joinedAttestationRow {
	t.Helper()
	var named []joinedAttestationRow
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the daemon's named pull attestation in Dispatch", func() bool {
		named = joinedNamedAttestations(joinedAttestationList(r, issue), carried, checker)
		return len(named) > 0
	})
	if len(named) != 1 {
		t.Fatalf("Dispatch holds %d named attestations of %s by %s, want one", len(named), carried, checker)
	}
	row := named[0]
	if *row.Repo != liveRepo || *row.Number != pull {
		t.Fatalf("the stored verdict names %s #%d, want %s #%d", *row.Repo, *row.Number, liveRepo, pull)
	}
	if row.Verdict != "pass" || row.ReadHead != head || row.SourceHead != head {
		t.Fatalf("the stored verdict is %q at read %s source %s, want pass at %s", row.Verdict, row.ReadHead, row.SourceHead, head)
	}
	return row
}
