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
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The real workflow publishes the registered controller through its outbox. Only a current
// registration published with controller_p0 enabled grants P0 to the proven session.
// A controller stays the stop writer (its status binding) without gaining P0 when it boots with
// controller_p0 off.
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
		w, err := openWorkflow(ctx, cfg, st, stateTestRun, project, transport, nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
			appauth.NewInstalled(), quietLogger(), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, coredaemon.Limits{})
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
	requireBindings := func(p0, status string) dispatch.ProjectControllerRecord {
		t.Helper()
		var got dispatch.ProjectControllerRecord
		r.call(http.MethodGet, path, true, nil, http.StatusOK, &got)
		checkSession("GET controller session", got.Session, p0)
		checkSession("GET controller status_session", got.StatusSession, status)
		return got
	}
	requireSession := func(want string) dispatch.ProjectControllerRecord {
		t.Helper()
		return requireBindings(want, want)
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

	requireIgnored := func(old dispatch.ProjectControllerPublication, session string) {
		t.Helper()
		before := requireSession(session)
		agreement, err := client.PutProjectController(ctx, rigP, old)
		if err != nil {
			t.Fatalf("send the delayed controller publication: %v", err)
		}
		checkSession("delayed controller publication", agreement.Session, session)
		checkSession("delayed status controller publication", agreement.StatusSession, session)
		if before.Revision == nil || *before.Revision <= old.Revision {
			t.Fatalf("GET controller did not report a revision newer than the delayed revision %d", old.Revision)
		}
		requireRevision(agreement.Revision, *before.Revision)
		if before.WrittenAt == nil || agreement.WrittenAt == nil || !agreement.WrittenAt.Equal(*before.WrittenAt) {
			t.Fatalf("delayed revision %d returned write time %v, want %v", old.Revision, agreement.WrittenAt, before.WrittenAt)
		}
		after := requireSession(session)
		requireRevision(after.Revision, *before.Revision)
		if after.WrittenAt == nil || !after.WrittenAt.Equal(*before.WrittenAt) {
			t.Fatalf("delayed revision %d moved the controller write time from %v to %v", old.Revision, before.WrittenAt, after.WrittenAt)
		}
	}

	// Hold the read of the old session inside a leased attempt. A second runner must not send
	// the new value ahead of that attempt, and completing it must not delete the pending change.
	requeueDuringPublish := func(oldSession string, change func()) dispatch.ProjectControllerPublication {
		t.Helper()
		register(st, generation, oldSession, true)
		clock := microClock()
		held, other := outboxOf(w), outboxOf(w)
		held.now, held.clock, other.now = clock.Now, clock, clock.Now
		entered := make(chan dispatch.ProjectControllerPublication, 1)
		release := make(chan struct{})
		held.putProjectController = func(ctx context.Context, project string, sent dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error) {
			entered <- sent
			select {
			case <-release:
				return w.putProjectController(ctx, project, sent)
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
		if old.Session == nil || *old.Session != oldSession || old.StatusSession == nil || *old.StatusSession != oldSession || old.Revision <= 0 {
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
	var pending dispatch.ProjectControllerPublication
	delayed.putProjectController = func(_ context.Context, _ string, sent dispatch.ProjectControllerPublication) (dispatch.ProjectControllerRecord, error) {
		pending = sent
		return dispatch.ProjectControllerRecord{Session: sent.Session, StatusSession: sent.StatusSession, Revision: &sent.Revision}, nil
	}
	runOnce(delayed)
	queued(0)
	if pending.Session == nil || *pending.Session != first.session || pending.Revision <= old.Revision {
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

	// With controller_p0 off, the boot's publication sends the registered session as the status
	// binding alone: the controller may still stop work through backlog, and Dispatch refuses it a P0
	// write as it refuses every other role.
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
	requireBindings("", rollback.session)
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
			if want == http.StatusForbidden && (mutations[0].Code != "STATUS_WRITE_NOT_PERMITTED" ||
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

	// The workflow of a daemon on the shared file: readBoot refuses such a boot now, so its
	// transport is the bearer itself, and openWorkflow (boot) still reads no broker row without the
	// setting.
	sharedCfg := cfg
	sharedCfg.DispatchTokenBroker = false
	sharedCfg.DispatchTokenFile = r.file("controller-shared-token", r.dispatch.token)
	sharedTransport := dispatch.BearerTransport(r.dispatch.token, http.DefaultTransport)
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
	// holds the status binding without P0 from the last broker-enabled boot.
	requireBindings("", rollback.session)
}
