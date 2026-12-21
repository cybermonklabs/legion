//go:build e2e

package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestBrokerDaemonPublishesProjectController uses the real workflow boot, registration store and
// outbox runner against scratch Dispatch. A controller stays the stop writer without gaining P0
// when it boots with controller_p0 off.
func TestBrokerDaemonPublishesProjectController(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	project, err := claim.ProjectToken(rigP)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/projects/" + rigP + "/controller"
	subject, _ := r.daemonSubject()
	client, brokerTransport := r.daemonClient(subject)
	cfg := config.Config{
		Project: rigP, DispatchURL: r.url, DispatchTokenBroker: true, ControllerP0: true, StateDir: t.TempDir(), AdmissionCap: 1,
		Projects: map[string]config.Project{rigP: {}},
	}
	boot := func(cfg config.Config, transport http.RoundTripper) (*store.Store, *workflowRuntime) {
		t.Helper()
		st, err := store.Open(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
		w, err := openWorkflow(ctx, cfg, st, project, transport, nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
			appauth.NewInstalled(), quietLogger(), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{})
		if err != nil {
			t.Fatalf("open the workflow: %v", err)
		}
		t.Cleanup(w.stop)
		return st, w
	}
	outboxOf := func(w *workflowRuntime) *outbox {
		return w.newOutbox(nil, nil, nil, w.gatedSteps, false)
	}
	runOnce := func(runner *outbox) {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
	queued := func(want int) {
		t.Helper()
		var all, own int
		if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where issue = $2 and payload = '{}'::jsonb)
			from outbox where kind = $1`, string(record.OutboxKindProjectControllerPublish), rigP).Scan(&all, &own); err != nil {
			t.Fatal(err)
		}
		if all != want || own != want {
			t.Fatalf("queued controller publications = %d total, %d of %s with empty payload, want %d of each", all, own, rigP, want)
		}
	}
	mint := func(st *store.Store) uint64 {
		t.Helper()
		generation, err := st.MintController(ctx, project, []byte("capability hash"))
		if err != nil {
			t.Fatal(err)
		}
		return generation
	}
	register := func(st *store.Store, generation uint64, session string, want bool) {
		t.Helper()
		ok, err := st.RegisterController(ctx, project, generation, session, []byte("secret hash"), time.Now().UTC(), 1)
		if err != nil || ok != want {
			t.Fatalf("register %s at generation %d = %t, %v, want %t", session, generation, ok, err, want)
		}
	}
	checkSession := func(source string, got *string, want string) {
		t.Helper()
		if got == nil {
			if want != "" {
				t.Fatalf("%s returned null, want %q", source, want)
			}
		} else if want == "" || *got != want {
			t.Fatalf("%s returned %q, want %q (empty means null)", source, *got, want)
		}
	}
	requireSession := func(want string) dispatch.ProjectControllerRecord {
		t.Helper()
		var got dispatch.ProjectControllerRecord
		r.call(http.MethodGet, path, true, nil, http.StatusOK, &got)
		checkSession("GET controller", got.Session, want)
		return got
	}
	requireRevision := func(got *int64, want int64) {
		t.Helper()
		if got == nil {
			t.Fatalf("controller revision is null, want %d", want)
		}
		if *got != want {
			t.Fatalf("controller revision = %d, want %d", *got, want)
		}
	}
	tryP0 := func(role *rigRole, issue string, allowed bool) {
		t.Helper()
		write := r.commandWrite(role, r.environment(role, ""), "set P0", "issue-update", "--issue", issue, "--priority", "0")
		mutations := write.mutations()
		if len(mutations) != 1 || mutations[0].Method != http.MethodPatch || mutations[0].Route != "/api/v1/issues/"+issue || mutations[0].Scheme != "DPoP" {
			t.Fatalf("set P0 as %s: %s, requests %+v, want one broker-authenticated PATCH", role.session, write.outcome, mutations)
		}
		request := mutations[0]
		token := r.introspect(request.Token)
		if token.Session != role.session || slices.Contains(strings.Fields(token.Scope), "p0") {
			t.Fatalf("the PATCH must prove %s with a token that has no p0 scope", role.session)
		}
		if allowed {
			if !write.ok || request.Status != http.StatusOK {
				t.Fatalf("set P0 as %s: %s, HTTP %d %s, want success", role.session, write.outcome, request.Status, request.Code)
			}
		} else if write.ok || request.Status != http.StatusForbidden || request.Code != "OAUTH_SCOPE_REQUIRED" {
			t.Fatalf("set P0 as retired session %s: %s, HTTP %d %s, want 403 OAUTH_SCOPE_REQUIRED", role.session, write.outcome, request.Status, request.Code)
		}
		var got struct {
			Priority *int `json:"priority"`
		}
		r.call(http.MethodGet, "/api/v1/issues/"+issue, true, nil, http.StatusOK, &got)
		if (allowed && (got.Priority == nil || *got.Priority != 0)) || (!allowed && got.Priority != nil) {
			t.Fatalf("issue %s has priority %v after PATCH (allowed=%t), want P0 on success and no change on refusal", issue, got.Priority, allowed)
		}
	}

	st, w := boot(cfg, brokerTransport)
	runner := outboxOf(w)
	runOnce(runner)
	queued(0)
	foreign, err := claim.ProjectToken(rigQ)
	if err != nil {
		t.Fatal(err)
	}
	foreignGeneration, err := st.MintController(ctx, foreign, []byte("other capability hash"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RegisterController(ctx, foreign, foreignGeneration, "other-session", []byte("other secret hash"), time.Now().UTC(), 1); err != nil || !ok {
		t.Fatalf("register the other project's controller: %t, %v", ok, err)
	}
	queued(0)
	initial := requireSession("")
	if initial.WrittenAt != nil {
		t.Fatalf("empty initial boot recorded a visible write at %s", initial.WrittenAt)
	}
	requireRevision(initial.Revision, 0)
	first, replacement := r.registeredRole("controller"), r.registeredRole("replacement-controller")
	generation := mint(st)
	queued(1)
	runOnce(runner)
	queued(0)
	requireRevision(requireSession("").Revision, 1)
	aborted := errors.New("abort the registration transaction")
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		ok, err := st.RegisterController(ctx, project, generation, first.session, []byte("secret hash"), time.Now().UTC(), 1)
		if err != nil {
			return err
		}
		var pending bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where kind = $1 and issue = $2)`,
			string(record.OutboxKindProjectControllerPublish), rigP).Scan(&pending); err != nil {
			return err
		}
		if !ok || !pending {
			return errors.New("registration and its publication must both be written in the transaction")
		}
		return aborted
	}); !errors.Is(err, aborted) {
		t.Fatalf("abort a registration: %v", err)
	}
	queued(0)
	if got, _, err := st.Controller(ctx, project); err != nil || got.Session != "" {
		t.Fatalf("the aborted registration left controller %q, read error=%v", got.Session, err)
	}
	register(st, generation, first.session, true)
	queued(1)
	runOnce(runner)
	queued(0)
	requireRevision(requireSession(first.session).Revision, 2)
	tryP0(first, r.pIssue, true)


	type publication struct {
		session  *string
		revision int64
	}
	requireIgnored := func(old publication, session string) {
		t.Helper()
		before := requireSession(session)
		agreement, err := client.PutProjectController(ctx, rigP, old.session, old.revision)
		if err != nil {
			t.Fatalf("send the delayed controller publication: %v", err)
		}
		checkSession("delayed controller publication", agreement.Session, session)
		if before.Revision == nil || *before.Revision <= old.revision {
			t.Fatalf("GET controller did not report a revision newer than the delayed revision %d", old.revision)
		}
		requireRevision(agreement.Revision, *before.Revision)
		if before.WrittenAt == nil || agreement.WrittenAt == nil || !agreement.WrittenAt.Equal(*before.WrittenAt) {
			t.Fatalf("delayed revision %d returned write time %v, want %v", old.revision, agreement.WrittenAt, before.WrittenAt)
		}
		after := requireSession(session)
		requireRevision(after.Revision, *before.Revision)
		if after.WrittenAt == nil || !after.WrittenAt.Equal(*before.WrittenAt) {
			t.Fatalf("delayed revision %d moved the controller write time from %v to %v", old.revision, before.WrittenAt, after.WrittenAt)
		}
	}

	// Hold the read of the old session inside a leased attempt. A second runner must not send
	// the new value ahead of that attempt, and completing it must not delete the pending change.
	requeueDuringPublish := func(oldSession string, change func()) publication {
		t.Helper()
		register(st, generation, oldSession, true)
		clock := microClock()
		held, other := outboxOf(w), outboxOf(w)
		held.now, held.clock, other.now = clock.Now, clock, clock.Now
		entered := make(chan publication, 1)
		release := make(chan struct{})
		held.putProjectController = func(ctx context.Context, project string, session *string, revision int64) (dispatch.ProjectControllerRecord, error) {
			entered <- publication{session: session, revision: revision}
			select {
			case <-release:
				return w.putProjectController(ctx, project, session, revision)
			case <-ctx.Done():
				return dispatch.ProjectControllerRecord{}, ctx.Err()
			}
		}
		holdCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan struct{})
		var runErr error
		go func() {
			defer close(done)
			runErr = held.RunOnce(holdCtx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
		})
		old := testwait.Receive(t, "the old controller publication to hold its lease", entered)
		if old.session == nil || *old.session != oldSession || old.revision <= 0 {
			t.Fatalf("the leased attempt did not read controller %s", oldSession)
		}
		change()
		queued(1)
		runOnce(other)
		requireSession(oldSession)
		close(release)
		testwait.Receive(t, "the old controller publication to finish", done)
		if runErr != nil {
			t.Fatalf("run the held outbox: %v", runErr)
		}
		requireSession(oldSession)
		queued(1)
		runOnce(runner)
		queued(0)
		return old
	}
	old := requeueDuringPublish(first.session, func() { register(st, generation, replacement.session, true) })
	requireIgnored(old, replacement.session)
	tryP0(first, r.pDaemon, false)
	tryP0(replacement, r.pDaemon, true)

	// Simulate a valid older binding arriving after a newer publication whose session did not
	// change in Dispatch. The board lane must send the revision even for that same session.
	replacedAt := requireSession(replacement.session).WrittenAt
	register(st, generation, first.session, true)
	delayed := outboxOf(w)
	var pending publication
	delayed.putProjectController = func(_ context.Context, _ string, session *string, revision int64) (dispatch.ProjectControllerRecord, error) {
		pending = publication{session: session, revision: revision}
		return dispatch.ProjectControllerRecord{Session: session, Revision: &revision}, nil
	}
	runOnce(delayed)
	queued(0)
	if pending.session == nil || *pending.session != first.session || pending.revision <= old.revision {
		t.Fatalf("the delayed attempt did not read the newer registration of %s", first.session)
	}
	register(st, generation, replacement.session, true)
	runOnce(runner)
	queued(0)
	if at := requireSession(replacement.session).WrittenAt; replacedAt == nil || at == nil || !at.Equal(*replacedAt) {
		t.Fatalf("same-session publication moved its write time from %v to %v", replacedAt, at)
	}
	requireIgnored(pending, replacement.session)

	stale := generation
	old = requeueDuringPublish(replacement.session, func() { generation = mint(st) })
	requireIgnored(old, "")
	tryP0(replacement, r.createIssue(rigP, "Retired controller cannot set P0", ""), false)
	register(st, stale, first.session, false)
	queued(0)

	register(st, generation, replacement.session, true)
	runOnce(runner)
	queued(0)
	beforeReboot := requireSession(replacement.session)
	if beforeReboot.Revision == nil {
		t.Fatal("GET controller did not report the revision before reboot")
	}
	r.call(http.MethodPut, path, true, map[string]any{"session": nil}, http.StatusOK, nil)
	requireRevision(requireSession("").Revision, *beforeReboot.Revision)
	w.stop()
	st, w = boot(cfg, brokerTransport)
	queued(1)
	runOnce(outboxOf(w))
	queued(0)
	beforeRollback := requireSession(replacement.session)
	requireRevision(beforeRollback.Revision, *beforeReboot.Revision+1)

	// An older daemon can register a different session without changing the revision.
	// Use its registration write on the scratch database with the broker workflow stopped.
	w.stop()
	rollback := r.registeredRole("rollback-controller")
	var rollbackRevision int64
	if err := pool.QueryRow(ctx, `update controllers set session = $3, secret_hash = $4,
		registered_at = $5, plugin_contract = $6
		where project = $1 and generation = $2 returning publication_revision`,
		project, generation, rollback.session, []byte("secret hash"), time.Now().UTC(), 1).Scan(&rollbackRevision); err != nil {
		t.Fatalf("register the controller as an older daemon: %v", err)
	}
	requireRevision(beforeRollback.Revision, rollbackRevision)
	queued(0)
	r.call(http.MethodPut, path, true, map[string]any{"session": nil}, http.StatusOK, nil)
	requireRevision(requireSession("").Revision, rollbackRevision)
	st, w = boot(cfg, brokerTransport)
	queued(1)
	runOnce(outboxOf(w))
	queued(0)
	requireRevision(requireSession(rollback.session).Revision, rollbackRevision+1)

	// The stop-only binding preserves the session without granting the optional P0 action.
	off := cfg
	off.ControllerP0 = false
	w.stop()
	st, w = boot(off, brokerTransport)
	queued(1)
	runOnce(outboxOf(w))
	queued(0)
	if got, _, err := st.Controller(ctx, project); err != nil || got.Session != rollback.session {
		t.Fatalf("the controller_p0 boot left registration %q, read error=%v, want %s still registered", got.Session, err, rollback.session)
	}
	requireSession(rollback.session)
	tryP0(rollback, r.createIssue(rigP, "Flag off: the binding may stop but not make P0", ""), false)
	t.Run("only the controller removes the inner child's label", func(t *testing.T) {
		parent := r.createIssue(rigP, "Keep the parent running", "")
		child := r.createIssue(rigP, "Stop only this subtree", "")
		grandchild := r.createIssue(rigP, "Keep the descendant's status", "")
		for _, key := range []string{parent, child, grandchild} {
			r.call(http.MethodPatch, "/api/v1/issues/"+key, true,
				map[string]any{"status": "todo", "labels": []string{"legion", "stop-test"}}, http.StatusOK, nil)
			r.call(http.MethodPatch, "/api/v1/issues/"+key, true, map[string]any{"status": "in_progress"}, http.StatusOK, nil)
		}
		r.call(http.MethodPatch, "/api/v1/issues/"+child, true, map[string]any{"parent": parent}, http.StatusOK, nil)
		r.call(http.MethodPatch, "/api/v1/issues/"+grandchild, true, map[string]any{"parent": child}, http.StatusOK, nil)
		remove := func(role *rigRole, want int) {
			t.Helper()
			write := r.commandWrite(role, r.environment(role, ""), "remove legion label", "issue-update", "--issue", child, "--label", "stop-test")
			mutations := write.mutations()
			if len(mutations) != 1 || mutations[0].Method != http.MethodPatch || mutations[0].Route != "/api/v1/issues/"+child ||
				mutations[0].Scheme != "DPoP" || mutations[0].Status != want || r.introspect(mutations[0].Token).Session != role.session {
				t.Fatalf("remove as %s: %s, requests %+v, want one PATCH proven as this session and HTTP %d", role.session, write.outcome, mutations, want)
			}
			if want == http.StatusForbidden && (mutations[0].Code != "LEGION_STOP_WRITER" ||
				!strings.Contains(write.outcome, "only a person or the project's controller")) {
				t.Fatalf("refusal did not name the permitted writers: %s", write.outcome)
			}
		}
		for _, role := range []string{"architect", "implementer"} {
			remove(r.registeredRole(role), http.StatusForbidden)
			issue, err := client.IssueRow(ctx, child)
			if err != nil || issue.Status != "in_progress" || !slices.Contains(issue.Labels, "legion") {
				t.Fatalf("a forbidden writer changed %s: %+v, %v", child, issue, err)
			}
		}
		remove(rollback, http.StatusOK)
		for _, item := range []struct {
			issue, status string
			stopped       bool
		}{{parent, "in_progress", false}, {child, "backlog", false}, {grandchild, "in_progress", true}} {
			issue, err := client.IssueRow(ctx, item.issue)
			if err != nil || issue.Status != item.status || issue.AncestorInBacklog == nil || *issue.AncestorInBacklog != item.stopped ||
				slices.Contains(issue.Labels, "legion") != (item.issue != child) {
				t.Fatalf("controller removal: got %+v, %v; want %s at %s and ancestor-in-backlog=%t", issue, err, item.issue, item.status, item.stopped)
			}
		}
	})

	sharedCfg := cfg
	sharedCfg.DispatchTokenBroker = false
	sharedCfg.DispatchTokenFile = r.file("controller-shared-token", r.dispatch.token)
	sharedTransport, err := settledDispatch(ctx, sharedCfg, r.dispatch.token, getenvOf(nil), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	mark := r.proxy.count()
	shared, sharedWorkflow := boot(sharedCfg, sharedTransport)
	queued(0)
	register(shared, mint(shared), first.session, true)
	queued(0)
	runOnce(outboxOf(sharedWorkflow))
	queued(0)
	// A pending broker row can survive a restart onto the file setting. Do not lease or send it.
	mint(st)
	queued(1)
	runOnce(outboxOf(sharedWorkflow))
	queued(1)
	var attempts int
	var lease string
	if err := pool.QueryRow(ctx, `select attempts, lease_token from outbox where kind = $1 and issue = $2`,
		string(record.OutboxKindProjectControllerPublish), rigP).Scan(&attempts, &lease); err != nil || attempts != 0 || lease != "" {
		t.Fatalf("shared-file daemon touched the broker row: attempts=%d, lease=%q, read error=%v", attempts, lease, err)
	}
	for _, request := range r.proxy.since(mark) {
		if request.Method == http.MethodPut && request.Route == path {
			t.Fatalf("shared-file daemon sent a controller publication: %+v", request)
		}
	}
	// The shared-file daemon registered first.session and published nothing, so Dispatch still
	// holds the cleared binding of the controller_p0 boot.
	requireSession("")
}

func TestBrokerBootConvertsOnlyTheLegacyOwnersLatestStop(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	const migrationID = 20261221073241
	if _, err := pool.Exec(ctx, headerWayBack(t, migrationID), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	type item struct {
		key, reason, status, state string
		last                       int64
	}
	owner := r.createIssue(rigP, "Historic owner stop", "")
	reentered := r.createIssue(rigP, "Historic owner stop later superseded", "")
	failed := r.createIssue(rigP, "Historic automatic stop", "")
	lostRole := r.createIssue(rigP, "Historic unavailable role", "")
	closed := r.createIssue(rigP, "Historic inactive task", "")
	items := []item{
		{key: owner, reason: "task a of " + owner + " was stopped by its owner", status: "in_progress", state: "stopped"},
		{key: reentered, reason: "task a of " + reentered + " was stopped by its owner", status: "in_progress", state: "stopped"},
		{key: failed, reason: "step 1 (tester) failed and no earlier step of the type implementation can take the work", status: "in_progress", state: "stopped"},
		{key: lostRole, reason: "step 1 names the role formatter, which the deployment no longer defines", status: "in_progress", state: "stopped"},
		{key: closed, reason: "task a of " + closed + " was stopped by its owner", status: "done", state: "left"},
	}
	subject, _ := r.daemonSubject()
	client, transport := r.daemonClient(subject)
	personStatus := func(key, status string) {
		t.Helper()
		r.call(http.MethodPatch, "/api/v1/issues/"+key, true, map[string]any{"status": status}, http.StatusOK, nil)
	}
	project, err := claim.ProjectToken(rigP)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.NewToken(project, failed, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	legacyEntry := record.RunEntry{Entry: 7, Task: "Keep this exact entry.", Given: "Keep this exact entry."}
	var oldRun record.Run
	for i := range items {
		item := &items[i]
		personStatus(item.key, "todo")
		personStatus(item.key, "in_progress")
		if item.key == closed {
			personStatus(item.key, "done")
		}
		issue, err := client.IssueRow(ctx, item.key)
		if err != nil || issue.Status != item.status {
			t.Fatalf("seed %s: got %+v, %v, want %s", item.key, issue, err, item.status)
		}
		item.last = issue.LastSeq
		if _, err := pool.Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq)
			values ($1, $1, $2, $1, case when $3 = 'done' then 'done' else 'implementing' end,
			        1, $3, $3, 'A', $4)`, item.key, rigP, item.status, item.last); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', 'old-plan', 'legacy-owner', now())`, item.key); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into plan_tasks
			(issue, generation, task, plan_version, block_text, needs, merges, state, running_kind, position, stopped_reason)
			values ($1, 1, 'a', 1, 'Keep the work.', '{}', false, $2, 'step', 1, $3)`, item.key, item.state, item.reason); err != nil {
			t.Fatal(err)
		}
		if item.key == failed {
			if _, err := pool.Exec(ctx, `insert into plan_steps
				(issue, generation, task, position, role, type, agent_key, agent)
				values ($1, 1, 'a', 1, 'implementer', 'implementation', 'implementer', 'implementer')`, failed); err != nil {
				t.Fatal(err)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if _, err := records.OpenTreeLifecycle(ctx, tx, project, failed, treelifecycle.AuthorityWorkflow); err != nil {
					return err
				}
				at := time.Now().UTC()
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: failed, Index: 0, AdmittedAt: at}); err != nil {
					return err
				}
				place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
				var err error
				oldRun, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, failed, 1, "a"), place,
					record.RunStart{Claim: worker, StartedAt: at, Entry: legacyEntry, Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(failed, 1, ref.Place(), ref.Starts()), Task: "a", Step: 1,
							Kind: place.Kind, Role: "implementer", Agent: string(worker), Generation: 1, StartedAt: &at}
					}})
				if err != nil {
					return err
				}
				_, _, err = records.EndRun(ctx, tx, oldRun.Ref, "")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutClaim(ctx, supervise.Claim{Token: worker, Project: project, Tree: failed, Issue: failed,
				Role: claim.RoleImplementer, State: supervise.StateQueued, Generation: 1, Session: "old-worker", ServedEntry: 6}); err != nil {
				t.Fatal(err)
			}
		}
	}
	personStatus(reentered, "todo")
	latest, err := client.IssueRow(ctx, reentered)
	if err != nil {
		t.Fatal(err)
	}
	// Legacy intake already saw the person's later move, but its stopped row still stands.
	if _, err := pool.Exec(ctx, `update issues set last_dispatch_seq = $2 where key = $1`, reentered, latest.LastSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Project: rigP, DispatchURL: r.url, DispatchTokenBroker: true, StateDir: t.TempDir(),
		AdmissionCap: 1, Projects: map[string]config.Project{rigP: {}}}
	boot := func() {
		t.Helper()
		tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
		w, err := openWorkflow(ctx, cfg, st, project, transport, nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
			appauth.NewInstalled(), quietLogger(), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{})
		if err != nil {
			t.Fatal(err)
		}
		defer w.stop()
		if err := w.openUncountedRuns(ctx); err != nil {
			t.Fatal(err)
		}
		if err := w.booted(ctx, w.bootRecord); err != nil {
			t.Fatal(err)
		}
	}
	boot()
	resumed := roleEntryRun(t, pool, failed, claim.RoleImplementer)
	if resumed.Mark != record.RunOpen || resumed.Ref.Place() != oldRun.Ref.Place() ||
		resumed.Ref.Generation() != oldRun.Ref.Generation() || resumed.Ref.Starts() != oldRun.Ref.Starts()+1 ||
		resumed.Entry != legacyEntry || resumed.Claim != worker {
		t.Fatalf("automatic stop resumed as %+v, want one continuation of %+v at its original entry", resumed, oldRun)
	}
	starts := roleStartRows(t, pool, failed, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].request.Entry != legacyEntry.Entry || starts[0].request.PlanTask != "a" {
		t.Fatalf("automatic stop queued %+v, want one ordinary start of task a for entry %d", starts, legacyEntry.Entry)
	}
	for _, item := range items {
		issue, err := client.IssueRow(ctx, item.key)
		want := item.status
		switch item.key {
		case owner:
			want = "backlog"
		case reentered:
			want = "todo"
		}
		if err != nil || issue.Status != want {
			t.Errorf("%s after the upgraded boot = %s, %v, want %s", item.key, issue.Status, err, want)
		}
		var position int
		var state string
		if err := pool.QueryRow(ctx, `select position, state from plan_tasks where issue = $1`, item.key).Scan(&position, &state); err != nil {
			t.Fatal(err)
		}
		if want := "running"; position != 1 || (item.key == closed && state != "left") || (item.key != closed && state != want) {
			t.Errorf("%s's task changed place or kept a stop: %s at step %d", item.key, state, position)
		}
	}
	personStatus(owner, "todo")
	boot()
	again := roleStartRows(t, pool, failed, claim.RoleImplementer)
	if len(again) != 1 || again[0].row.ID != starts[0].row.ID ||
		roleEntryRun(t, pool, failed, claim.RoleImplementer).Ref != resumed.Ref {
		t.Fatalf("second boot replaced or duplicated the resumed run/start: before %+v, after %+v", starts, again)
	}
	issue, err := client.IssueRow(ctx, owner)
	if err != nil || issue.Status != "todo" {
		t.Fatalf("second boot reapplied the owner stop: status %s, err %v", issue.Status, err)
	}
}
