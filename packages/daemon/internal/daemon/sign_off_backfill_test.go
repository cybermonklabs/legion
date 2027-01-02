package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const signOffWakeMigration = 20261206053940

var errMoveRolledBack = errors.New("a later write of the move failed")

type rollsBack struct{}

func (rollsBack) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, errMoveRolledBack
}

func TestTheSignOffBackfillMarksOnlyWhatTheRecordsProve(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newSignOffWakeRig(t)
	logged := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	tables, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Pods: tables,
		ReviewAppLogin: reviewReadApp, Clock: r.clock.Now}, log, workflowtest.Core)
	boot := func(what string, want float64) {
		t.Helper()
		w := &workflowRuntime{pool: r.pool, records: r.records, engine: engine, dispatchProject: "LEGION", log: log}
		if err := w.openUncountedRuns(ctx); err != nil {
			t.Fatalf("the boot %s: %v", what, err)
		}
		lines := loggedMessages(t, logged.String(), unprovedSignOffsLine)
		if len(lines) == 0 || lines[len(lines)-1]["count"] != want {
			t.Fatalf("the boot %s logged the unproved sign-offs %v; want a last count of %v", what, lines, want)
		}
	}
	named := func() []map[string]any {
		t.Helper()
		return loggedMessages(t, logged.String(), workflow.UnprovedStartLine)
	}
	intoRetro := func() string {
		t.Helper()
		key := r.rootIn(phase.Accepting)
		seedAcceptanceRun(t, r.pool, key, "default", 1, mustClaimToken(t, key, claim.RoleArchitect), record.RunOpen, r.clock.Now())
		r.signOff(key, engine)
		r.wantPhase(key, phase.Retro, "the owner's sign-off")
		return key
	}
	retroEnds := func(key, id string, handlers ...intake.Handler) (intake.Result, error) {
		return complete(t, ctx, r.pool, id, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer,
			Claim: mustClaimToken(t, key, claim.RoleImplementer), Summary: "retro done: " + id, Commit: "sha-" + key}, handlers...)
	}
	intoMerging := func(key, id string) record.SuperviseRequest {
		t.Helper()
		if result, err := retroEnds(key, id, engine); err != nil || result.Refusal != nil {
			t.Fatalf("the retro's end %s of %s = %+v, %v; want it applied", id, key, result.Refusal, err)
		}
		r.wantPhase(key, phase.Merging, "the retro's end "+id)
		starts := r.queuedStarts(key, claim.RoleMerger)
		if len(starts) == 0 {
			t.Fatalf("the move of %s into merging queued no merger's start", key)
		}
		decoded, err := record.DecodeOutboxPayload(starts[len(starts)-1])
		start, ok := decoded.(record.SuperviseRequest)
		if err != nil || !ok || start.Phase != phase.Merging {
			t.Fatalf("the newest merger's start of %s is %+v, %v; want one of merging", key, decoded, err)
		}
		return start
	}
	backs := 0
	sentBack := func(key string) {
		t.Helper()
		backs++
		applyFact(t, r.pool, "api", fmt.Sprintf("back-%d", backs), intake.BackwardMove{Issue: key,
			Requester: claim.RoleMerger, To: phase.Retro, Reason: "the retro missed a finding"}, engine)
		r.wantPhase(key, phase.Retro, "the merger's move back")
	}
	unprovedOf := func(key string) string {
		t.Helper()
		var reason string
		if err := r.pool.QueryRow(ctx, `select coalesce((select unproved from step_sign_offs
			where issue = $1 and kind = 'step' and place = 5), '')`, key).Scan(&reason); err != nil {
			t.Fatalf("read the acceptance of %s: %v", key, err)
		}
		return reason
	}

	boot("before the backfill", 0)
	owed := intoRetro()
	used := intoRetro()
	unproved := []string{intoRetro(), intoRetro(), intoRetro(), intoRetro()}
	for _, key := range append([]string{used}, unproved...) {
		intoMerging(key, "retro-"+key)
		sentBack(key)
	}
	for _, version := range []int{migrations.RetainedTaskHistory, migrations.TaskRetros, noRoundCountMigration, signOffTimeMigration, generationBoundsMigration, legacyReviewerRunsMigration} {
		newer, err := migrations.WayBack(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, newer); err != nil {
			t.Fatalf("the way back of %d: %v", version, err)
		}
	}
	stepRunsWayBack, err := migrations.WayBack(20261207052831)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, stepRunsWayBack); err != nil {
		t.Fatalf("the step-run way back: %v", err)
	}
	for _, key := range unproved {
		if _, err := r.pool.Exec(ctx, `update phases set entry_from = 'held', entry_moved_back = false
			where issue = $1 and role = 'implementer'`, key); err != nil {
			t.Fatal(err)
		}
	}
	wayBack, err := migrations.WayBack(signOffWakeMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, wayBack); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if applied, err := r.st.Migrate(ctx); err != nil || applied != 8 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the backfill's, the step-run upgrade, the legacy reviewer runs, the generation bounds, the sign-off moment, the round counts' drop, the task retros and the retained task history", applied, err)
	}
	reasons := map[string]string{}
	for _, key := range unproved {
		if reasons[key] = unprovedOf(key); reasons[key] == "" {
			t.Fatalf("the backfill proved %s's sign-off, whose retro orders nothing against its merge; want it unproved", key)
		}
	}
	if got := unprovedOf(used) + unprovedOf(owed); got != "" {
		t.Fatalf("the backfill could not prove the sign-off of %s or %s (%q); want both proved", used, owed, got)
	}
	finished := unproved[3]
	if _, err := r.pool.Exec(ctx, `with ended as (update plan_tasks set state = 'done' where issue = $1)
		update issues set phase = 'done', status = 'done', issue_state = 'done' where key = $1`, finished); err != nil {
		t.Fatalf("close %s: %v", finished, err)
	}
	boot("after the backfill", 3)
	boot("again after the backfill", 3)
	if lines := named(); len(lines) != 0 {
		t.Fatalf("the boots named the starts %v; want none named before a move into merging", lines)
	}

	first, signed := unproved[0], unproved[2]
	for _, key := range []string{owed, used, first, unproved[1], signed} {
		requireStagedTaskImport(t, r.pool, key)
		queued := len(r.queuedStarts(key, claim.RoleMerger))
		result, err := retroEnds(key, "retro-after-import-"+key, engine)
		if err != nil || result.Refusal == nil || result.Refusal.Code != "TASK_WORKFLOW_OWNED_BY_DISPATCH" {
			t.Fatalf("the positional retro end of %s = %+v, %v; want the refusal TASK_WORKFLOW_OWNED_BY_DISPATCH", key, result.Refusal, err)
		}
		r.wantPhase(key, phase.Retro, "the refused retro end")
		if got := len(r.queuedStarts(key, claim.RoleMerger)); got != queued {
			t.Fatalf("the refused retro end of %s left %d merger's starts, want the %d queued before it", key, got, queued)
		}
	}
	for _, key := range unproved[:3] {
		if got := unprovedOf(key); got != reasons[key] {
			t.Fatalf("the refused retro end left %s's sign-off as %q; want it unproved as the backfill left it, %q", key, got, reasons[key])
		}
	}
	if got := unprovedOf(used) + unprovedOf(owed); got != "" {
		t.Fatalf("the refused retro ends left the sign-off of %s or %s unproved (%q); want both still proved", used, owed, got)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.MarkSignedOff(ctx, tx, storedTaskID(t, tx, r.records, signed, 1, "default"),
			record.TaskPlace{Kind: "step", Position: 5}, time.Now().UTC())
	}); err != nil {
		t.Fatalf("record a sign-off of %s: %v", signed, err)
	}
	boot("after a sign-off was recorded over an unproved one", 2)
	if lines := named(); len(lines) != 0 {
		t.Fatalf("the refused retro ends named the starts %v; want none: no merger starts for an issue its import holds", lines)
	}

	native := intoRetro()
	if staged := textRows(t, r.pool, `select issue from task_workflow_imports where issue = $1`, native); len(staged) != 0 {
		t.Fatalf("%s, opened after the upgrade, has the task workflow imports %q, want none: the positional workflow still moves it", native, staged)
	}
	if _, err := retroEnds(native, "retro-rolled-back-"+native, engine, rollsBack{}); !errors.Is(err, errMoveRolledBack) {
		t.Fatalf("the move of %s whose transaction rolls back = %v, want %v", native, err, errMoveRolledBack)
	}
	r.wantPhase(native, phase.Retro, "a move into merging that rolled back")
	if start := intoMerging(native, "retro-"+native); !start.AfterSignOff {
		t.Fatalf("the merger's start after a sign-off a rolled-back move left = %+v, want afterSignOff", start)
	}
	sentBack(native)
	if start := intoMerging(native, "retro-again-"+native); start.AfterSignOff {
		t.Fatalf("the merger's start after a sign-off the move before used = %+v, want no afterSignOff", start)
	}
	if lines := named(); len(lines) != 0 {
		t.Fatalf("the moves of %s's proved sign-off named the starts %v; want none", native, lines)
	}
}
