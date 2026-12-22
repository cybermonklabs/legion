package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestEntryForwardIntentSurvivesReloadAndRefusesWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, entryForwardIntentVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch) values
		('LEGION-901', 'LEGION-901', 'LEGION', 'two merges', 'merging', 1, 'retro', 'A', 1, 'acme/widgets', 'acme/widgets', 'main')`)
	execAll(t, st, `insert into issue_plans (issue, generation, version, source, given_by, given_at, artifact_id)
		values ('LEGION-901', 1, 1, 'owner', 'legion-legion-legion-901-architect', now(), 'plan-901')`)
	execAll(t, st, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, branch,
		step_wait, step_wait_since, agent_wait_effect, start_after_sign_off) values
		('LEGION-901', 1, 'a', 1, 'Change a.', 'running', 'merge', 'legion/LEGION-901', '', null, 0, false),
		('LEGION-901', 1, 'b', 1, 'Change b.', 'running', 'merge', 'legion/LEGION-901/b', 'agent', now(), 42, true)`)
	applyVersion(t, st, entryForwardIntentVersion)

	ctx := t.Context()
	records := record.NewStore()
	const key, repo = "LEGION-901", "acme/widgets"
	read := func(ctx context.Context, tx pgx.Tx) (record.PlanTask, error) {
		p, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return record.PlanTask{}, err
		}
		if p == nil {
			t.Fatal("the migrated plan is absent")
		}
		b, ok := p.TaskOf("b")
		if !ok || b.StepWaitSince == nil || !b.AfterSignOff {
			t.Fatalf("the migrated saved start = %+v; want b's existing wait and proved priority", b)
		}
		return b, nil
	}
	var want record.SavedForwardAsk
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		b, err := read(ctx, tx)
		if err != nil {
			return err
		}
		if b.ForwardAsk != nil {
			t.Fatalf("a pre-migration start acquired an ask: %+v", b.ForwardAsk)
		}
		want = record.SavedForwardAsk{Repo: repo, Number: 42, Head: "conflicting", Role: claim.RoleMerger,
			Recipient: "legion-legion-legion-901-merger", Generation: 1, Task: "b", Place: b.Place,
			WaitEffect: b.AgentWaitEffect, WaitSince: b.StepWaitSince.UTC()}
		start := b.WaitedStart
		start.AgentWaitEffect, start.ForwardAsk = b.AgentWaitEffect, &want
		return records.KeepWaitedStart(ctx, tx, key, 1, "b", start)
	}); err != nil {
		t.Fatal(err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		b, err := read(ctx, tx)
		if err == nil && (b.ForwardAsk == nil || *b.ForwardAsk != want) {
			t.Fatalf("reloaded ask = %+v, want %+v", b.ForwardAsk, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	block, err := migrations.WayBack(entryForwardIntentVersion)
	if err != nil {
		t.Fatal(err)
	}
	conn := openWayBackConn(t, st)
	check := func(project, want string) {
		t.Helper()
		_, err := conn.run(t, "set legion.entry_forward_project = '"+project+"';\n"+block, "")
		if want == "" {
			if err != nil {
				t.Fatalf("census for %s: %v", project, err)
			}
			return
		}
		var refusal *pgconn.PgError
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Detail, want) {
			t.Fatalf("census for %s = %v; want refusal naming %s", project, err, want)
		}
	}
	check("LEGION", "saved merger ask: LEGION-901/b")
	check("OTHER", "")

	// End just the wait. An open owed ask can still be resent by the earlier binary even when
	// there is no saved intent and no guarded outbox row to detect.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.SetStepWait(ctx, tx, key, 1, "b", record.StepWaitNone, nil); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: repo,
			Number: 42, HeadSHA: "conflicting", HeadUpdatedAt: time.Now().UTC(), Branch: "legion/LEGION-901/b", Base: "main",
			Failing: []string{}, CheckRuns: []record.AttemptRun{},
			MergeForward: &record.MergeForward{Role: claim.RoleMerger, Phase: phase.Merging, Head: "conflicting", Base: "main",
				Why: record.ConflictMergeNext, SentLaunch: 7}})
	}); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, `select (start_forward_ask is null)::text from plan_tasks where issue = 'LEGION-901' and task = 'b'`); len(got) != 1 || got[0] != "true" {
		t.Fatalf("after the start's wait ends, saved ask cleared = %v; want true", got)
	}
	check("LEGION", "live merger ask: LEGION-901/b")
	execAll(t, st, `update pull_requests set merge_forward = merge_forward || '{"landed":"new-head"}' where issue = 'LEGION-901' and number = 42`)
	check("LEGION", "")
	// With all projects stopped, the unscoped way back drops the now-unused column and can run again.
	for range 2 {
		if _, err := openWayBackConn(t, st).run(t, block, ""); err != nil {
			t.Fatal(err)
		}
	}
}
