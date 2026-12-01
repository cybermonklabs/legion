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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestBrokerDaemonPublishesProjectController uses the real workflow boot, registration store and
// outbox runner against scratch Dispatch. Every P0 attempt comes from a broker-proven role.
func TestBrokerDaemonPublishesProjectController(t *testing.T) {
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
		Project: rigP, DispatchURL: r.url, DispatchTokenBroker: true, StateDir: t.TempDir(), AdmissionCap: 1,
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
			appauth.NewInstalled(), quietLogger(), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil)
		if err != nil {
			t.Fatalf("open the workflow: %v", err)
		}
		t.Cleanup(w.stop)
		return st, w
	}
	outboxOf := func(w *workflowRuntime) *outbox {
		return &outbox{pool: w.pool, records: w.records, dispatch: w.dispatch, dispatchProject: w.dispatchProject,
			putProjectController: w.putProjectController, now: time.Now, log: w.log}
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
	requireSession := func(want string) {
		t.Helper()
		var got struct {
			Session *string `json:"session"`
		}
		r.call(http.MethodGet, path, true, nil, http.StatusOK, &got)
		if got.Session == nil {
			if want != "" {
				t.Fatalf("GET controller returned null, want %q", want)
			}
		} else if want == "" || *got.Session != want {
			t.Fatalf("GET controller returned %q, want %q (empty means null)", *got.Session, want)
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
	requireSession("")
	first, replacement := r.registeredRole("controller"), r.registeredRole("replacement-controller")
	generation := mint(st)
	queued(1)
	runOnce(runner)
	queued(0)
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
	requireSession(first.session)
	tryP0(first, r.pIssue, true)

	// Hold the read of the old session inside a leased attempt. A second runner must not send
	// the new value ahead of that attempt, and completing it must not delete the pending change.
	requeueDuringPublish := func(oldSession string, change func()) {
		t.Helper()
		register(st, generation, oldSession, true)
		clock := microClock()
		held, other := outboxOf(w), outboxOf(w)
		held.now, held.clock, other.now = clock.Now, clock, clock.Now
		entered := make(chan *string, 1)
		release := make(chan struct{})
		held.putProjectController = func(ctx context.Context, project string, session *string) error {
			entered <- session
			select {
			case <-release:
				return w.putProjectController(ctx, project, session)
			case <-ctx.Done():
				return ctx.Err()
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
		if got := testwait.Receive(t, "the old controller publication to hold its lease", entered); got == nil || *got != oldSession {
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
	}
	requeueDuringPublish(first.session, func() { register(st, generation, replacement.session, true) })
	requireSession(replacement.session)
	tryP0(first, r.pDaemon, false)
	tryP0(replacement, r.pDaemon, true)

	stale := generation
	requeueDuringPublish(replacement.session, func() { generation = mint(st) })
	requireSession("")
	tryP0(replacement, r.createIssue(rigP, "Retired controller cannot set P0", ""), false)
	register(st, stale, first.session, false)
	queued(0)

	register(st, generation, replacement.session, true)
	runOnce(runner)
	queued(0)
	requireSession(replacement.session)
	if err := client.PutProjectController(ctx, rigP, nil); err != nil {
		t.Fatalf("clear the Dispatch record before boot: %v", err)
	}
	requireSession("")
	w.stop()
	st, w = boot(cfg, brokerTransport)
	queued(1) // No registration or mint occurred on this boot.
	runOnce(outboxOf(w))
	queued(0)
	requireSession(replacement.session)

	sharedCfg := cfg
	sharedCfg.DispatchTokenBroker = false
	sharedCfg.DispatchTokenFile = r.file("controller-shared-token", r.dispatch.token)
	sharedTransport, err := dispatchCredential(ctx, sharedCfg, r.dispatch.token, "", getenvOf(nil), quietLogger())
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
	requireSession(replacement.session)
}
