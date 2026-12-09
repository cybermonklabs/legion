package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release this one upgrades from tells the owner its acceptance as a notice owner-step, writes
// a pull request's merge-forward record with no agent, no role and no told mark
// (record.MergeForward), and writes its merge-forward messages with no covers
// (record.MergeForwardMessage.Covers). A database that release wrote, filled by plain SQL in its
// columns, holds LEGION-208 at accepting on the default steps, its run of step 5 open; LEGION-210
// at retro, its retro's run open, whose pull request #43 holds the merge forward that release
// asked of the implementer at head c0de, with its ask still queued; and LEGION-212 at testing,
// whose pull request #44 holds a merge forward that release recorded as landed at d00d, with its
// landed to the tester still queued. Each pull request holds one merge forward, so the queued ask
// and the queued landed are of two records: an ask is delivered only while its record has not
// landed, and a landed only once it has (workflow's leftMergeForwardAt). Its schema is every
// migration but the step runs' and the owner steps' (stepRunsMigration, ownerStepsMigration), as
// TestTheOwnersAcceptanceUpgradeGoesOn seeds the release before, so no writer of this release
// seeds its rows: the pull requests too are written in that release's columns.
//
// The daemon boots on this release. The recorded ask reaches LEGION-210's implementer once, at its
// launch 1, and no second ask is queued, neither by the row's end nor by the ready of that launch.
// The landed reaches LEGION-212's tester once. The owner's sign-off takes LEGION-208 to its retro,
// and LEGION-210's retro goes on, back to implementing.
//
// Its control is the boot that reads covers as required on a merge-forward row, which refuses the
// queued ask the release before wrote with no covers.
func TestAnUpgradeToTheMergeForwardCoversGoesOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, testdb.Database(t, "legion_merge_forward_covers_upgrade"))
	if err != nil {
		t.Fatalf("open the database of the release before: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(slices.Clone(all), func(migration migrations.Migration) bool {
		return migration.Version == stepRunsMigration || migration.Version == ownerStepsMigration
	}))
	pool := st.Pool()
	records := record.NewStore()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'accepting', 1, 'needs_review', 'U', 1, 'acme/widgets', 'main', 'acme/widgets'),
		('LEGION-210', 'LEGION-210', 'LEGION', 'retro', 'retro', 1, 'in_progress', 'V', 1, 'acme/widgets', 'main', 'acme/widgets'),
		('LEGION-212', 'LEGION-212', 'LEGION', 'testing', 'testing', 1, 'testing', 'W', 1, 'acme/widgets', 'main', 'acme/widgets')`); err != nil {
		t.Fatalf("seed the issues with the columns of the release before: %v", err)
	}
	before := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	for _, run := range []struct {
		issue, kind string
		place       int
	}{{"LEGION-208", "step", 5}, {"LEGION-210", "retro", 0}} {
		if _, err := pool.Exec(ctx, `insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
			values ($1, 'default', $2, $3, 1, '', 'open', $4, jsonb_build_object('generation', 1))`, run.issue, run.kind, run.place, before); err != nil {
			t.Fatalf("seed the open run of %s with the columns of the release before: %v", run.issue, err)
		}
	}
	asked := before.Format(time.RFC3339)
	for _, pr := range []struct {
		issue        string
		number       int
		head, record string
	}{
		{"LEGION-210", 43, "c0de", `{"head":"c0de","base":"main","phase":"retro","why":"required-check-not-green","askedAt":"` + asked + `"}`},
		{"LEGION-212", 44, "d00d", `{"head":"b0b0","base":"main","phase":"testing","why":"required-check-not-green","askedAt":"` + asked +
			`","landed":"d00d","reviewAsked":true}`},
	} {
		if _, err := pool.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
			blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha, base, merge_forward)
			values ($1, 'acme/widgets', $2, $3, $4, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '', 'main', $5::jsonb)`,
			pr.issue, pr.number, claim.IssueBranch(pr.issue), pr.head, pr.record); err != nil {
			t.Fatalf("seed the pull request of %s and its merge forward as the release before writes them: %v", pr.issue, err)
		}
	}
	implementer, tester := mustClaimToken(t, "LEGION-210", claim.RoleImplementer), mustClaimToken(t, "LEGION-212", claim.RoleTester)
	queue := func(issue, payload string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('merge_forward', $1, $2::jsonb, 0, now(), '') returning id`, issue, payload).Scan(&id); err != nil {
			t.Fatalf("seed the queued merge-forward message of %s as the release before writes it: %v", issue, err)
		}
		return id
	}
	ask := queue("LEGION-210", fmt.Sprintf(`{"role":"implementer","claim":%q,"step":"ask","head":"c0de","base":"main","phase":"retro","pullRequest":43,`+
		`"why":"required-check-not-green"}`, implementer))
	landed := queue("LEGION-212", fmt.Sprintf(`{"role":"tester","claim":%q,"step":"landed","head":"b0b0","landed":"d00d","base":"main","phase":"testing",`+
		`"pullRequest":44}`, tester))
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("boot on this release: %v", err)
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sessions := map[claim.Token]string{implementer: "ses-implementer", tester: "ses-tester"}
	for _, held := range []struct {
		token claim.Token
		issue string
		role  claim.Role
	}{{implementer, "LEGION-210", claim.RoleImplementer}, {tester, "LEGION-212", claim.RoleTester}} {
		if _, _, err := sup.Create(ctx, supervise.Claim{Token: held.token, Project: "legion", Tree: held.issue, Issue: held.issue, Role: held.role,
			State: supervise.StateWorking, Generation: 1, Session: sessions[held.token]}, ""); err != nil {
			t.Fatalf("run the claim %s at launch 1: %v", held.token, err)
		}
	}
	pub := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.DiscardHandler), pool: pool, dispatchProject: "LEGION", records: records, notices: pub, supervisor: sup,
		project: "legion", now: time.Now}
	run := func(id int64, issue string, holds claim.Token) {
		t.Helper()
		row := record.OutboxRow{ID: id, Kind: record.OutboxKindMergeForward, Issue: issue}
		if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&row.Payload); err != nil {
			t.Fatalf("read the queued row %d of %s: %v", id, issue, err)
		}
		row.LeaseToken = leaseOutboxRow(t, pool, id)
		pub.holdBy(func() string { return sessions[holds] })
		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("the row %d of %s the release before queued = %v, want it delivered", id, issue, err)
		}
		if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, id); err != nil {
			t.Fatalf("finish row %d: %v", id, err)
		}
	}
	run(ask, "LEGION-210", implementer)
	run(landed, "LEGION-212", tester)
	_, delivered := pub.snapshot()
	if len(delivered) != 2 || delivered[0].topic != notify.RoleTopicPrefix+string(implementer) || delivered[1].topic != notify.RoleTopicPrefix+string(tester) {
		t.Fatalf("the rows the release before queued published %+v, want the ask once to %s and then the landed once to %s", delivered, implementer, tester)
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: time.Now, WorkerSilence: ownerBound}, quietLogger())
	applyFact(t, pool, "api", "implementer-ready", intake.ClaimReady{Issue: "LEGION-210", Role: claim.RoleImplementer, Launch: 1}, engine)
	var asks int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'merge_forward' and payload->>'step' = 'ask'`).Scan(&asks); err != nil || asks != 0 {
		t.Fatalf("after the ask reached launch 1 and that launch's ready, the outbox holds %d asks (%v), want none: the recorded ask reaches its agent once", asks, err)
	}

	var entry record.StepEntry
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = records.OpenStep(ctx, tx, "LEGION-208")
		return err
	}); err != nil {
		t.Fatalf("read the open step of LEGION-208: %v", err)
	}
	applyFact(t, pool, "api", "sign-off", intake.SignOff{Issue: "LEGION-208", By: mustClaimToken(t, "LEGION-208", claim.RoleArchitect), Generation: 1,
		Entry: entry}, engine)
	applyFact(t, pool, "api", "move-back", intake.BackwardMove{Issue: "LEGION-210", Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "the retro found a missing case"}, engine)
	for key, want := range map[string]phase.Phase{"LEGION-208": phase.Retro, "LEGION-210": phase.Implementing} {
		var at string
		if err := pool.QueryRow(ctx, `select phase from issues where key = $1`, key).Scan(&at); err != nil || phase.Phase(at) != want {
			t.Fatalf("%s stands at %s (%v) after the upgrade, want %s", key, at, err, want)
		}
	}
}
