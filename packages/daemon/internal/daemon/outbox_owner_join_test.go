package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ownerJoinRig starts a real owner attempt with completed, independently worked parts. The fact
// recorder leaves the pending join in place, as a failed delivery does, to exercise a replay.
func ownerJoinRig(t *testing.T) (*taskBranchRig, record.OwnerRunID, *outboxFactHandler, string, string) {
	t.Helper()
	rig := newTaskBranchRig(t, plannedTask{id: "f"}, plannedTask{id: "f1"}, plannedTask{id: "f2"}, plannedTask{id: "f3", needs: []string{"f1", "f2"}}, plannedTask{id: "h", needs: []string{"f"}})
	rig.runner.engine = workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger())
	f1 := rig.github.Commit(t, "part-f1", map[string]string{"x.txt": "f1\n"}, "f1")
	f2 := rig.github.Commit(t, "part-f2", map[string]string{"x.txt": "f2\n"}, "f2")
	var run record.OwnerRun
	err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update plan_tasks set owner_role = 'architect' where issue = $1 and generation = $2 and task = 'f'`, taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
			return err
		}
		for id, head := range map[string]string{"f1": f1, "f2": f2} {
			if _, err := tx.Exec(ctx, `update plan_tasks set part_of = 'f', state = 'done', passed_head = $4 where issue = $1 and generation = $2 and task = $3`, taskBranchIssue.Key, taskBranchIssue.Generation, id, head); err != nil {
				return err
			}
		}
		var err error
		run, err = rig.records.StartOwnerRun(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, "f"), claim.Token("owner-f"), claim.RoleArchitect, time.Now())
		return err
	})
	if err != nil {
		t.Fatalf("start owner and complete parts: %v", err)
	}
	handler := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{handler}
	return rig, run.ID, handler, f1, f2
}

func ownerJoinRow(t *testing.T, rig *taskBranchRig, id record.OwnerRunID, rowID int64) record.OutboxRow {
	t.Helper()
	var join record.OwnerJoin
	err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var created bool
		var err error
		join, created, err = rig.records.BeginOwnerJoin(ctx, tx, id, claim.Token("owner-f"), "owner-join", rig.runner.engine.OwnerJoinConfig())
		if err == nil && !created {
			t.Fatal("owner join snapshot was not created")
		}
		return err
	})
	if err != nil {
		t.Fatalf("begin owner join: %v", err)
	}
	row, err := record.NewOutboxRow(taskBranchIssue.Key, join, time.Now())
	if err != nil {
		t.Fatalf("encode owner join: %v", err)
	}
	row.ID = rowID
	return row
}

// Two independently edited heads conflict; after a third part repairs both, its sink joins cleanly
// and the exact same delivery does not publish a second fact or move any ref.
func TestOwnerJoinConflictingPartsAndRepair(t *testing.T) {
	t.Parallel()
	rig, id, handler, f1, f2 := ownerJoinRig(t)
	first := ownerJoinRow(t, rig, id, 1)
	if err := rig.runner.execute(context.Background(), first); err != nil {
		t.Fatalf("deliver conflicting owner join: %v", err)
	}
	facts := handler.facts()
	if len(facts) != 1 {
		t.Fatalf("conflicting join emitted %d facts, want 1", len(facts))
	}
	conflict, ok := facts[0].(intake.OwnerJoined)
	if !ok || !slices.Equal(conflict.Join.Conflicts, []string{"f2"}) || conflict.Join.Head != "" {
		t.Fatalf("conflicting join fact = %#v, want f2 conflict and no clean head", facts[0])
	}

	git := fixturegit.Isolated(t, t.TempDir())
	f3 := git.Run(rig.github.Dir(), "git", "commit-tree", f1+"^{tree}", "-p", f1, "-p", f2, "-m", "repair both parts")
	if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set part_of = 'f', state = 'done', passed_head = $3 where issue = $1 and generation = $2 and task = 'f3'`, taskBranchIssue.Key, taskBranchIssue.Generation, f3); err != nil {
		t.Fatalf("complete repair part: %v", err)
	}
	second := ownerJoinRow(t, rig, id, 2)
	if err := rig.runner.execute(context.Background(), second); err != nil {
		t.Fatalf("deliver repaired owner join: %v", err)
	}
	facts = handler.facts()
	if len(facts) != 2 {
		t.Fatalf("both joins emitted %d facts, want 2", len(facts))
	}
	clean, ok := facts[1].(intake.OwnerJoined)
	if !ok || clean.Join.Head != f3 || len(clean.Join.Conflicts) != 0 {
		t.Fatalf("repaired join fact = %#v, want clean head %s", facts[1], f3)
	}
	before := rig.refs(t)
	if err := rig.runner.execute(context.Background(), second); err != nil {
		t.Fatalf("replay repaired join: %v", err)
	}
	if after := rig.refs(t); after != before || len(handler.facts()) != 2 {
		t.Fatalf("replay changed refs or emitted another fact: before %q after %q, facts %v", before, after, handler.facts())
	}
}

// Failure to reach GitHub leaves the result unapplied, and the same row can later succeed.
func TestOwnerJoinUnavailableGitHubRetries(t *testing.T) {
	t.Parallel()
	rig, id, handler, _, _ := ownerJoinRig(t)
	row := ownerJoinRow(t, rig, id, 1)
	api := rig.runner.githubAPI
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}})
	if err := rig.runner.execute(context.Background(), row); err == nil || len(handler.facts()) != 0 {
		t.Fatalf("unavailable GitHub = %v, facts %v; want an error and no fact", err, handler.facts())
	}
	rig.runner.githubAPI = api
	if err := rig.runner.execute(context.Background(), row); err != nil || len(handler.facts()) != 1 {
		t.Fatalf("retry owner join = %v, facts %v; want successful conflicting join fact", err, handler.facts())
	}
}

// A sink that claims to repair both parts but does not contain f2 is not a successful join.
func TestOwnerJoinRequiresEveryPartHead(t *testing.T) {
	t.Parallel()
	rig, id, handler, _, _ := ownerJoinRig(t)
	f3 := rig.github.Commit(t, "part-f1", map[string]string{"x.txt": "incomplete repair\n"}, "incomplete repair")
	if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set part_of = 'f', state = 'done', passed_head = $3 where issue = $1 and generation = $2 and task = 'f3'`, taskBranchIssue.Key, taskBranchIssue.Generation, f3); err != nil {
		t.Fatalf("complete repair part: %v", err)
	}
	row := ownerJoinRow(t, rig, id, 1)
	if err := rig.runner.execute(context.Background(), row); err == nil || len(handler.facts()) != 0 {
		t.Fatalf("join missing f2 = %v, facts %v; want an error and no clean fact", err, handler.facts())
	}
}

// An obsolete row must not touch GitHub, even when its stored source commits are still present.
func TestOwnerJoinDiscardsStaleSnapshots(t *testing.T) {
	for _, change := range []string{"part head", "relevant plan version", "replaced attempt"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			rig, id, handler, _, _ := ownerJoinRig(t)
			row := ownerJoinRow(t, rig, id, 1)
			switch change {
			case "part head":
				head := rig.github.Commit(t, "part-f1", map[string]string{"x.txt": "changed\n"}, "changed")
				if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set passed_head = $3 where issue = $1 and generation = $2 and task = 'f1'`, taskBranchIssue.Key, taskBranchIssue.Generation, head); err != nil {
					t.Fatal(err)
				}
			case "relevant plan version":
				if _, err := rig.pool.Exec(context.Background(), `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
					select issue, generation, version + 1, source, artifact_id, given_by, given_at from issue_plans where issue = $1 and generation = $2 and version = 1`,
					taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
					t.Fatal(err)
				}
				if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set part_of = 'f', state = 'done', passed_head = $3 where issue = $1 and generation = $2 and task = 'f3'`, taskBranchIssue.Key, taskBranchIssue.Generation, rig.github.Head(t, "main")); err != nil {
					t.Fatal(err)
				}
			case "replaced attempt":
				err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					stopped, err := rig.records.StopOwnerRun(ctx, tx, id)
					if err != nil {
						return err
					}
					if !stopped {
						t.Fatal("owner attempt did not stop")
					}
					_, err = rig.records.StartOwnerRun(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, "f"), claim.Token("owner-f"), claim.RoleArchitect, time.Now())
					return err
				})
				if err != nil {
					t.Fatalf("replace owner attempt: %v", err)
				}
			}
			before := rig.refs(t)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("deliver obsolete join: %v", err)
			}
			if after := rig.refs(t); after != before || len(handler.facts()) != 0 {
				t.Fatalf("obsolete join moved refs or emitted a fact: before %q after %q, facts %v", before, after, handler.facts())
			}
		})
	}
}

// A later selected plan needs its own epoch even when both joins yield the same commit.
func TestOwnerJoinNewEpochAtSameHead(t *testing.T) {
	t.Parallel()
	rig, id, handler, _, _ := ownerJoinRig(t)
	base := rig.github.Head(t, "main")
	if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set passed_head = $3 where issue = $1 and generation = $2 and task in ('f1','f2')`, taskBranchIssue.Key, taskBranchIssue.Generation, base); err != nil {
		t.Fatal(err)
	}
	first := ownerJoinRow(t, rig, id, 1)
	if err := rig.runner.execute(context.Background(), first); err != nil {
		t.Fatalf("deliver first join: %v", err)
	}
	if _, err := rig.pool.Exec(context.Background(), `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		select issue, generation, version + 1, source, artifact_id, given_by, given_at from issue_plans where issue = $1 and generation = $2 and version = 1`,
		taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set part_of = 'f', state = 'done', passed_head = $3 where issue = $1 and generation = $2 and task = 'f3'`, taskBranchIssue.Key, taskBranchIssue.Generation, base); err != nil {
		t.Fatal(err)
	}
	second := ownerJoinRow(t, rig, id, 2)
	if err := rig.runner.execute(context.Background(), first); err != nil {
		t.Fatalf("replay older epoch: %v", err)
	}
	if len(handler.facts()) != 1 {
		t.Fatalf("older epoch emitted another fact: %v", handler.facts())
	}
	if err := rig.runner.execute(context.Background(), second); err != nil {
		t.Fatalf("deliver newer epoch: %v", err)
	}
	facts := handler.facts()
	if len(facts) != 2 {
		t.Fatalf("join facts = %v, want two epochs", facts)
	}
	one, ok1 := facts[0].(intake.OwnerJoined)
	two, ok2 := facts[1].(intake.OwnerJoined)
	if !ok1 || !ok2 || one.Join.Head != base || two.Join.Head != base || one.Join.Attempt == two.Join.Attempt {
		t.Fatalf("join facts = %#v, want the same head %s at two distinct epochs", facts, base)
	}
}

func attestOwnerPart(t *testing.T, rig *taskBranchRig, attester, source, read string, entry int64) {
	t.Helper()
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutAttestation(ctx, tx, record.Attestation{Issue: taskBranchIssue.Key, Generation: taskBranchIssue.Generation,
			Task: "f1", Attester: attester, Position: 1, Entry: entry, Attempt: 1, SourceHead: source, ReadHead: read, Verdict: "pass"})
	}); err != nil {
		t.Fatalf("attest f1: %v", err)
	}
}

// An independent attester's pushed review commit is part of the owner's required evidence. The
// join merges and proves it, and a later evidence change invalidates an otherwise identical join.
func TestOwnerJoinIncludesRequiredAttestation(t *testing.T) {
	t.Parallel()
	rig, id, handler, f1, _ := ownerJoinRig(t)
	if _, err := rig.pool.Exec(context.Background(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
		values ($1, $2, 't', 1, 'Review f1.', '{f1}', 'done')`, taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(context.Background(), `insert into plan_steps (issue, generation, task, position, role, type) values ($1, $2, 't', 1, 'reviewer', 'review')`,
		taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(context.Background(), `update plan_tasks set passed_head = $3 where issue = $1 and generation = $2 and task = 'f2'`, taskBranchIssue.Key, taskBranchIssue.Generation, f1); err != nil {
		t.Fatal(err)
	}
	read := rig.github.Commit(t, "review-f1", map[string]string{"review.txt": "reviewed f1\n"}, "review")
	attestOwnerPart(t, rig, "t", f1, read, 1)
	row := ownerJoinRow(t, rig, id, 1)
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	join := decoded.(record.OwnerJoin)
	if got := join.AttestationHeads["attestation:f1:t:1"]; got != read {
		t.Fatalf("join attestation heads = %v, want t's read head %s", join.AttestationHeads, read)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("deliver owner join: %v", err)
	}
	facts := handler.facts()
	if len(facts) != 1 {
		t.Fatalf("facts = %v, want one", facts)
	}
	result, ok := facts[0].(intake.OwnerJoined)
	if !ok || result.Join.Head == "" || len(result.Join.Conflicts) != 0 {
		t.Fatalf("join fact = %#v, want a clean join", facts[0])
	}
	if _, err := fixturegit.Isolated(t, t.TempDir()).Try(rig.github.Dir(), "git", "merge-base", "--is-ancestor", read, result.Join.Head); err != nil {
		t.Fatalf("join %s does not contain attester read head %s: %v", result.Join.Head, read, err)
	}

	newer := rig.github.Commit(t, "review-f1", map[string]string{"review.txt": "reviewed f1 again\n"}, "review again")
	attestOwnerPart(t, rig, "t", f1, newer, 2)
	before := rig.refs(t)
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("deliver join with stale evidence: %v", err)
	}
	if after := rig.refs(t); after != before || len(handler.facts()) != 1 {
		t.Fatalf("stale evidence changed refs or facts: before %q after %q facts %v", before, after, handler.facts())
	}
}

// A required attestation absent from GitHub cannot be omitted and still produce a clean join.
func TestOwnerJoinRefusesMissingAttestationHead(t *testing.T) {
	t.Parallel()
	rig, id, handler, f1, _ := ownerJoinRig(t)
	if _, err := rig.pool.Exec(context.Background(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
		values ($1, $2, 't', 1, 'Review f1.', '{f1}', 'done')`, taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(context.Background(), `insert into plan_steps (issue, generation, task, position, role, type) values ($1, $2, 't', 1, 'reviewer', 'review')`,
		taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("a", 40)
	attestOwnerPart(t, rig, "t", f1, missing, 1)
	if err := rig.runner.execute(context.Background(), ownerJoinRow(t, rig, id, 1)); err == nil || len(handler.facts()) != 0 {
		t.Fatalf("join with missing attestation = %v, facts %v; want an error and no fact", err, handler.facts())
	}
}

// An attester that reads F itself would need F's join first, so it is excluded to avoid a cycle.
func TestOwnerJoinExcludesAttesterThatReadsOwner(t *testing.T) {
	t.Parallel()
	rig, id, handler, f1, _ := ownerJoinRig(t)
	if _, err := rig.pool.Exec(context.Background(), `insert into plan_steps (issue, generation, task, position, role, type) values ($1, $2, 'h', 2, 'reviewer', 'review')`,
		taskBranchIssue.Key, taskBranchIssue.Generation); err != nil {
		t.Fatal(err)
	}
	read := rig.github.Commit(t, "review-h", map[string]string{"review.txt": "reviewed through f\n"}, "review")
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutAttestation(ctx, tx, record.Attestation{Issue: taskBranchIssue.Key, Generation: taskBranchIssue.Generation,
			Task: "f1", Attester: "h", Position: 2, Entry: 1, Attempt: 1, SourceHead: f1, ReadHead: read, Verdict: "pass"})
	}); err != nil {
		t.Fatal(err)
	}
	row := ownerJoinRow(t, rig, id, 1)
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	if heads := decoded.(record.OwnerJoin).AttestationHeads; len(heads) != 0 {
		t.Fatalf("owner join requires attesters that read the owner: %v", heads)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil || len(handler.facts()) != 1 {
		t.Fatalf("join excluding cyclic attester = %v, facts %v; want one fact", err, handler.facts())
	}
}
