package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const signoffNoticeMigrationVersion = 20261222042641

func TestSignoffUpgradeRequeuesOnlyOpenCurrentAcceptancesWithoutAPendingNotice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, _ := signoffNoticeStoreBeforeUpgrade(t)
	pool, records := st.Pool(), record.NewStore()
	const (
		told       = "LEGION-301"
		pending    = "LEGION-302"
		ended      = "LEGION-303"
		historical = "LEGION-304"
		untold     = "LEGION-305"
	)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	for _, key := range []string{told, pending, ended, historical, untold} {
		issue := ownerRoot(phase.Accepting, "needs_review")
		issue.Key, issue.Tree = key, key
		putOutboxIssue(t, pool, records, issue)
	}
	owner := mustClaimToken(t, told, claim.RoleArchitect)
	seedAcceptanceRun(t, pool, told, "default", 1, owner, record.RunEnded, at.Add(-time.Minute))
	seedAcceptanceRun(t, pool, told, "default", 2, owner, record.RunOpen, at)
	wantTold := ownerStepOf("default", 2, 0)
	markSignoffNoticePreviouslyDelivered(t, pool, records, told, *wantTold.OwnerStep, "ses-before-upgrade", at)
	seedAcceptanceRun(t, pool, pending, "default", 1, mustClaimToken(t, pending, claim.RoleArchitect), record.RunOpen, at)
	wantPending := ownerStepOf("default", 1, 0)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, pending, wantPending, at))
	seedAcceptanceRun(t, pool, ended, "default", 1, mustClaimToken(t, ended, claim.RoleArchitect), record.RunEnded, at)
	seedAcceptanceRun(t, pool, historical, "default", 1, mustClaimToken(t, historical, claim.RoleArchitect), record.RunOpen, at)
	seedAcceptanceRun(t, pool, untold, "default", 1, mustClaimToken(t, untold, claim.RoleArchitect), record.RunOpen, at)
	// Keep an open mark in the earlier generation so checking only the mark would requeue it.
	if tag, err := pool.Exec(ctx, `update issues set generation = 2 where key = $1 and generation = 1`, historical); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("advance %s past its historical acceptance: %v, %v", historical, tag, err)
	}

	before := signoffMigrationOwnerRows(t, pool)
	if len(before) != 1 || before[0].Issue != pending {
		t.Fatalf("without migration: owner-step rows for %v, want only the already-pending notice for %s", signoffMigrationIssues(before), pending)
	}
	t.Logf("without migration: %s and %s have no owner-step; only %s has one (row %d)", told, untold, pending, before[0].ID)

	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate the release before's database: %v", err)
	}
	if rows := signoffMigrationOwnerRows(t, pool); len(rows) != 1 || rows[0].ID != before[0].ID {
		t.Fatalf("schema migration changed the acceptance queue: %v, want only the old pending row", signoffMigrationIssues(rows))
	}
	runSignoffProjectBoot(t, st, records, "LEGION", at, 1)
	after := signoffMigrationOwnerRows(t, pool)
	if len(after) != 3 || after[0].Issue != told || after[1].Issue != pending || after[2].Issue != untold {
		t.Fatalf("after the project's upgrade: owner-step rows for %v, want one reissued notice for %s, the one still pending for %s, and one first notice for %s",
			signoffMigrationIssues(after), told, pending, untold)
	}
	if after[1].ID != before[0].ID {
		t.Fatalf("migration replaced the existing pending notice: row %d became %d", before[0].ID, after[1].ID)
	}
	wantSteps := []*record.NoticeStep{wantTold.OwnerStep, wantPending.OwnerStep, wantPending.OwnerStep}
	for i, row := range after {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode owner-step row %d for %s: %v", row.ID, row.Issue, err)
		}
		notice, ok := payload.(record.Notice)
		wantRole := claim.Role("acceptance")
		if row.ID == before[0].ID {
			wantRole = wantPending.Role
		}
		if !ok || notice.OwnerStep == nil || *notice.OwnerStep != *wantSteps[i] || notice.Role != wantRole || notice.Phase != phase.Accepting {
			t.Fatalf("row %d for %s carries %+v, want the architect's acceptance of run %+v", row.ID, row.Issue, payload, *wantSteps[i])
		}
		if row.Issue != pending && notice.Reason == "" {
			t.Fatalf("the upgrade queued %+v, want the acceptance task", notice)
		}
	}
	var recorded bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from schema_version where version = $1)`, int64(signoffNoticeMigrationVersion)).Scan(&recorded); err != nil || !recorded || applied != 1 {
		t.Fatalf("migration %d recorded = %t, applied %d migrations, read error %v; want exactly this migration", signoffNoticeMigrationVersion, recorded, applied, err)
	}

	if applied, err := st.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("repeat Store.Migrate: applied %d, error %v; want no changes", applied, err)
	}
	runSignoffProjectBoot(t, st, records, "LEGION", at, 2)
	if again := signoffMigrationOwnerRows(t, pool); !slices.EqualFunc(again, after, func(a, b record.OutboxRow) bool {
		return a.ID == b.ID && a.Issue == b.Issue && slices.Equal(a.Payload, b.Payload)
	}) {
		t.Fatalf("repeated boot changed owner-step rows: before %v, after %v", signoffMigrationIssues(after), signoffMigrationIssues(again))
	}
}

func TestMigratedAcceptanceReachesItsOwnerAfterOneRestartAndSignsAtHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, dsn := signoffNoticeStoreBeforeUpgrade(t)
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.PostgresDSN = dsn
		cfg.WorkerWakesPerMinute = 0
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
	})
	r.pool = r.st.Pool() // The rig's default pool is on a fully migrated template.
	key := r.issue(1)
	issue := r.root(key, phase.Accepting)
	issue.Status, issue.DispatchStatus = "needs_review", "needs_review"
	owner := r.running(key, claim.RoleArchitect, supervise.StateIdle)
	// Vary the plugin, not the role profile: changing roles ends the old step run.
	owner.LaunchProfile = runtime.RebuiltRoleProfile
	owner.PluginContract = api.DaemonAPIVersion() - 1
	if floor, registered := api.ContractNumber(signoffNoticeMigrationVersion); registered {
		owner.PluginContract = floor - 1
	}
	r.seed(issue, owner)
	if profile, err := r.st.LaunchProfile(ctx, owner.Token, owner.Generation); err != nil || profile != owner.LaunchProfile {
		t.Fatalf("stored role profile = %q (%v), want %q before the plugin-only restart", profile, err, owner.LaunchProfile)
	}

	const head = "1881b77066824c3ec786f40c3508964147930d1a"
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		// Keep the sign-off on its row until the retro finishes, rather than consuming
		// it at the merge start in this same call.
		if err := r.records.MarkRunStarted(ctx, tx, key, 1, key, r.clock.Now().Add(-time.Hour), false); err != nil {
			return err
		}
		task := storedTaskID(t, tx, r.records, key, 1, "default")
		branch, err := r.records.AssignTaskBranch(ctx, tx, task)
		if err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: key, Generation: 1, Task: "default", Repo: liveRepo, Branch: branch, Number: 44,
			HeadSHA: head, State: record.PullRequestOpen, Failing: []string{},
		})
	}); err != nil {
		t.Fatalf("record the head waiting for the owner's acceptance: %v", err)
	}
	seedAcceptanceRun(t, r.pool, key, "default", 1, owner.Token, record.RunOpen, r.clock.Now().Add(-time.Minute))
	step := *ownerStepOf("default", 1, 0).OwnerStep
	// Keep the launch bounds that a normal step start records, so boot's replay of
	// that process's start does not mistake this seeded run for a legacy one.
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfNotice(ctx, tx, key, step)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the seeded acceptance run %+v is missing", step)
		}
		launches, err := r.records.AgentLaunchNow(ctx, tx, owner.Token)
		if err != nil {
			return err
		}
		if !launches.Live || launches.Generation != owner.Generation {
			return fmt.Errorf("the seeded acceptance owner has no live launch at generation %d", owner.Generation)
		}
		return r.records.KeepStartTotals(ctx, tx, run.Ref, launches.StartTotals(nil))
	}); err != nil {
		t.Fatalf("record the acceptance's original launch bounds: %v", err)
	}
	markSignoffNoticePreviouslyDelivered(t, r.pool, r.records, key, step, owner.Session, r.clock.Now())
	// The first project upgrades the shared schema while this project still runs its old daemon.
	oldHold, err := st.TakeProject(ctx, r.cfg.Project, store.ProjectLockOptions{IdleBound: time.Minute})
	if err != nil {
		t.Fatalf("hold the project still on the old release: %v", err)
	}
	t.Cleanup(func() { _ = oldHold.Release(context.Background()) })
	other := ownerRoot(phase.Accepting, "needs_review")
	other.Key, other.Tree, other.Project = "FIRST-1", "FIRST-1", "FIRST"
	putOutboxIssue(t, r.pool, r.records, other)
	firstOwner, err := record.OwnerClaim(other)
	if err != nil {
		t.Fatal(err)
	}
	seedAcceptanceRun(t, r.pool, other.Key, "default", 1, firstOwner, record.RunOpen, r.clock.Now().Add(-time.Minute))
	markSignoffNoticePreviouslyDelivered(t, r.pool, r.records, other.Key, step, "first-owner-before-upgrade", r.clock.Now())
	if before := signoffMigrationOwnerRows(t, r.pool); len(before) != 0 {
		t.Fatalf("before upgrade, the already-delivered acceptance still has queued rows: %v", signoffMigrationIssues(before))
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the store the daemon will boot on: %v", err)
	}
	runSignoffProjectBoot(t, st, r.records, other.Project, r.clock.Now(), 1)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.records.DueRows(ctx, tx, r.cfg.Project, key, []record.OutboxKind{record.OutboxKindNotice}, r.clock.Now().Add(time.Hour))
		if err != nil {
			return err
		}
		for _, row := range rows {
			if ownerStepOfRow(row) != nil {
				t.Errorf("the old daemon for %s could lease upgrade notice %d before its own upgrade", r.cfg.Project, row.ID)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the queue the old daemon would drain: %v", err)
	}
	if t.Failed() {
		return
	}
	if rows := signoffMigrationOwnerRows(t, r.pool); len(rows) != 1 || rows[0].Issue != other.Key {
		t.Fatalf("after only %s booted, queued acceptances belong to %v, want only %s",
			other.Project, signoffMigrationIssues(rows), other.Key)
	}
	firstID := signoffMigrationOwnerRows(t, r.pool)[0].ID
	runSignoffProjectBoot(t, st, r.records, other.Project, r.clock.Now(), 2)
	if rows := signoffMigrationOwnerRows(t, r.pool); len(rows) != 1 || rows[0].ID != firstID {
		t.Fatalf("a second boot of %s changed the queued acceptance: %+v", other.Project, rows)
	}

	type ownerPublish struct {
		topic, dedupeKey string
		notice           record.Notice
		contract         int
		generation       uint64
	}
	var mu sync.Mutex
	var publications []ownerPublish
	published := func() []ownerPublish {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(publications)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != listenerwire.PublishRegisteredRoute {
			r.envoy.serve(w, req)
			return
		}
		var body listenerwire.PublishRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, "cannot decode publish", http.StatusBadRequest)
			return
		}
		var receipt listenerwire.PublishResponse
		var notice record.Notice
		if body.Payload != nil && json.Unmarshal([]byte(*body.Payload), &notice) == nil && notice.Kind == record.OwnerStepNotice {
			current, found, err := r.st.ClaimOfProject(req.Context(), r.project, owner.Token)
			if err != nil || !found {
				t.Errorf("read the owner's registration at publish: found %t, error %v", found, err)
			}
			if body.ExpectedHolder != current.Session || body.ExpectedLaunch != current.Generation {
				t.Errorf("acceptance targets %q at launch %d, want %q at launch %d",
					body.ExpectedHolder, body.ExpectedLaunch, current.Session, current.Generation)
			}
			mu.Lock()
			publications = append(publications, ownerPublish{topic: body.Topic, dedupeKey: body.DedupeKey,
				notice: notice, contract: current.PluginContract, generation: current.Generation})
			mu.Unlock()
			// The listener would take this notice even before registration. Only the
			// daemon's contract gate can keep the publish from the old plugin.
			receipt.Holder = owner.Session
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(receipt); err != nil {
			t.Errorf("write the listener's receipt: %v", err)
		}
	}))
	t.Cleanup(listener.Close)
	r.cfg.EnvoyURL = listener.URL
	if err := oldHold.Release(ctx); err != nil {
		t.Fatalf("stop the old project's daemon before upgrading it: %v", err)
	}
	r.boot()
	r.clock.advance(time.Minute)
	r.eventually("the migrated notice to restart the old plugin or publish prematurely", func() bool {
		return len(r.rt.launchesOf(owner.Token)) != 0 || len(published()) != 0
	})
	if got := published(); len(got) != 0 {
		t.Fatalf("published to the old plugin before its replacement registered: %+v", got)
	}
	var rows []record.OutboxRow
	for _, row := range signoffMigrationOwnerRows(t, r.pool) {
		if row.Issue == key {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("after the second project's boot, owner-step rows for %s = %v, want one", key, signoffMigrationIssues(rows))
	}
	migratedKey := record.OutboxPublishKey(rows[0].ID, rows[0].CreatedAt)
	launch := lastLaunch(t, r.rt.Runtime, owner.Token)
	if launch.Generation != owner.Generation+1 || launch.Plugins == nil || launch.Plugins.Contract != api.DaemonAPIVersion() {
		t.Fatalf("replacement launch generation %d, plugins %+v; want generation %d with contract %d", launch.Generation, launch.Plugins, owner.Generation+1, api.DaemonAPIVersion())
	}
	r.dialShim(launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: owner.Session, OmpSessionFile: owner.SessionFile,
		AgentID: "signoff-upgrade", PluginContract: api.DaemonAPIVersion(),
	}, false)
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); status != http.StatusOK || err != nil || registered.Secret == "" {
		t.Fatalf("register the replacement: %d %s (decode error %v)", status, body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: owner.Token, SessionID: owner.Session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready the replacement: %d %s", status, body)
	}
	r.clock.advance(time.Minute)
	r.eventually("the migrated owner-step's receipt to name the replacement launch", func() bool {
		var recipient string
		var toldLaunch uint64
		var finished bool
		if err := r.pool.QueryRow(ctx, `select owner_told_session, owner_told_launch,
				not exists (select 1 from outbox where id = $2) from step_starts
			where issue = $1 and generation = 1 and task = 'default' and kind = 'step' and place = 5 and starts = 1`, key, rows[0].ID).
			Scan(&recipient, &toldLaunch, &finished); err != nil {
			t.Fatalf("read the migrated owner's receipt: %v", err)
		}
		return recipient == owner.Session && toldLaunch == launch.Generation && finished
	})
	got := published()
	if len(got) != 1 || got[0].topic != notify.RoleTopicPrefix+string(owner.Token) || got[0].dedupeKey != migratedKey {
		t.Fatalf("listener received %+v, want one publish of migrated outbox key %q to %s", got, migratedKey, owner.Token)
	}
	if got[0].contract != api.DaemonAPIVersion() || got[0].generation != launch.Generation ||
		got[0].notice.OwnerStep == nil || *got[0].notice.OwnerStep != step {
		t.Fatalf("published %+v, want the original acceptance run %+v only after generation %d registered on contract %d",
			got[0], step, launch.Generation, api.DaemonAPIVersion())
	}
	if got[0].notice.Reason == "" {
		t.Fatal("the migrated notice reached the owner without its acceptance task")
	}

	status, body = r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: owner.Session, Secret: registered.Secret, Tree: key, Issue: key,
	}, false)
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); status != http.StatusOK || err != nil || grant.GrantID == "" {
		t.Fatalf("get the upgraded owner's grant: %d %s (decode error %v)", status, body, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/signoff",
		map[string]any{"grantId": grant.GrantID, "issue": key, "task": "default", "commit": head}, false)
	if status != http.StatusOK {
		t.Fatalf("sign off the migrated acceptance at its pull request head %s: %d %s", head, status, body)
	}
	var signed string
	if err := r.pool.QueryRow(ctx, `select read_commit from step_sign_offs
		where issue = $1 and generation = 1 and task = 'default' and kind = 'step' and place = 5 and signed_at is not null`, key).
		Scan(&signed); err != nil || signed != head {
		t.Fatalf("the upgraded owner signed at %q, want %q (read error %v)", signed, head, err)
	}
	if launches, notices := len(r.rt.launchesOf(owner.Token)), len(published()); launches != 1 || notices != 1 {
		t.Fatalf("the migrated acceptance used %d replacement launches and %d publishes, want one of each", launches, notices)
	}
}

func runSignoffProjectBoot(t *testing.T, st *store.Store, records record.Store, project string, at time.Time, boot int64) {
	t.Helper()
	hold, err := st.TakeProject(t.Context(), project, store.ProjectLockOptions{IdleBound: time.Minute})
	if err != nil {
		t.Fatalf("take project %s's upgrade hold: %v", project, err)
	}
	defer func() {
		if err := hold.Release(t.Context()); err != nil {
			t.Errorf("release project %s's upgrade hold: %v", project, err)
		}
	}()
	pods, err := st.PodRecordsOf(project)
	if err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(records, workflow.Config{
		Project: project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Pods: pods, Clock: func() time.Time { return at }, AcceptancePluginContract: api.AcceptancePluginContract(),
	}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: st.Pool(), dispatchProject: project, handlers: []intake.Handler{engine}, log: quietLogger()}
	w.runBooted(t.Context(), boot)
}

func signoffNoticeStoreBeforeUpgrade(t *testing.T) (*store.Store, string) {
	t.Helper()
	testdb.RequireUnderBazel(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, m := range all {
		if m.Version == signoffNoticeMigrationVersion {
			return storeBefore(t, m.Name)
		}
	}
	// On the release before, Migrate must still reach the behavioral assertion, not a missing-file error.
	return storeBefore(t)
}

func markSignoffNoticePreviouslyDelivered(t *testing.T, pool *store.Pool, records record.Store, key string, step record.NoticeStep, session string, at time.Time) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := records.RunOfNotice(ctx, tx, key, step)
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen {
			return fmt.Errorf("%s's acceptance %+v is not open", key, step)
		}
		if err := records.MarkOwnerStepTold(ctx, tx, run.Ref, record.OwnerTold{Launch: 1, Session: session}); err != nil {
			return err
		}
		return records.MarkOwnerStepEnded(ctx, tx, run.Ref, at)
	}); err != nil {
		t.Fatalf("record the previous delivery of %s's acceptance: %v", key, err)
	}
}

func signoffMigrationOwnerRows(t *testing.T, pool *store.Pool) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, issue, payload, created_at from outbox
		where kind = 'notice' and payload->>'kind' = 'owner-step' order by issue, id`)
	if err != nil {
		t.Fatalf("read the outbox's owner-step rows: %v", err)
	}
	result, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		notice := record.OutboxRow{Kind: record.OutboxKindNotice}
		err := row.Scan(&notice.ID, &notice.Issue, &notice.Payload, &notice.CreatedAt)
		return notice, err
	})
	if err != nil {
		t.Fatalf("read the outbox's owner-step rows: %v", err)
	}
	return result
}

func signoffMigrationIssues(rows []record.OutboxRow) []string {
	issues := make([]string, 0, len(rows))
	for _, row := range rows {
		issues = append(issues, row.Issue)
	}
	return issues
}
