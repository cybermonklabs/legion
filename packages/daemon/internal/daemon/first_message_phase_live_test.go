//go:build e2e

package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestFirstMessagePrecedesPhaseWorkLive opens testing while the tester's first message is held.
func TestFirstMessagePrecedesPhaseWorkLive(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	listener := testbuild.EnvoyBinary(t, "./cmd/listener")
	r := startRig(t, rigOptions{
		script: "scripts/e2e/first-message-phase.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: listener, dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal},
	})
	defer func() {
		if !t.Failed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rows, err := r.st.Pool().Query(ctx, `select token, state, failure, failure_cause, last_start_failure, last_death_cause from claims order by token`)
		if err != nil {
			t.Logf("diagnostic: read claims: %v", err)
			return
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var token, state, failure, cause, start, death string
			if err := rows.Scan(&token, &state, &failure, &cause, &start, &death); err != nil {
				t.Logf("diagnostic: scan claim: %v", err)
				return
			}
			count++
			t.Logf("diagnostic claim %s: state=%q failure=%q cause=%q start=%q death=%q", token, state, failure, cause, start, death)
		}
		t.Logf("diagnostic: read %d claims, error %v", count, rows.Err())
	}()
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": r.cfg.Project, "name": "First-message phase proof"}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository",
		map[string]any{"repo": liveRepo}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": r.cfg.Project, "title": "First-message phase proof"}, &created)
	if created.Key == "" || !claim.KeyOfProject(r.cfg.Project, created.Key) {
		t.Fatalf("scratch issue %q is not in daemon project %s", created.Key, r.cfg.Project)
	}
	issue := created.Key
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile

	// Reuse the completion proof's real jj workspace, GitHub stub and Dispatch handoff writer.
	completion := &lateCompletionLive{liveAgentProof: r.liveAgentProof, key: issue,
		title: "First-message phase proof", number: 123, home: r.home, profile: r.profile,
		dispatch: &handoffDispatch{scratchDispatch: r.scratch, client: &http.Client{Timeout: 10 * time.Second}}}
	completion.initWorkspace(t.TempDir())
	completion.serveGitHub()
	r.githubAPI = completion.github.url
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	models := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml")
	body, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), r.standin.url) != 1 {
		t.Fatalf("profile does not name the rig model once: %s", body)
	}
	writeProofFile(t, models, strings.Replace(string(body), r.standin.url, model.url, 1))
	call := model.arm("Prove the first message.", map[string]any{"op": "handoff_complete", "summary": "Implemented and pushed the change."}, true)
	defer call.release()

	implementer := r.token(issue, claim.RoleImplementer)
	tester := r.token(issue, claim.RoleTester)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Prove the first message."})
	seedFirstMessagePlan(t, r, issue, implementer)
	if err := r.st.PutDelivery(context.Background(), implementer, supervise.Delivery{
		ID: "first-message-predecessor", Task: "Prove the first message.", PlanTask: "p",
		Generation: 1, Phase: phase.Implementing, QueuedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: liveRepo,
			Number: completion.number, Branch: "legion/" + issue, HeadSHA: completion.head, Base: "main", Failing: []string{},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatal(err)
	}
	assertFirstMessageClaimVisible(t, r, implementer)
	assertNoFirstMessageClaim(t, r, tester)
	completionReached, releaseCompletion := holdFirstPhaseCompletion(t, r)
	r.boot()
	call.awaitReached(t, 3*time.Minute)
	implementerClaim, found := r.heldClaim(implementer)
	if !found || implementerClaim.Session == "" {
		t.Fatal("implementer has no registered session")
	}
	completion.writeRecord(implementerClaim.Session, "implement")
	call.release()
	select {
	case <-completionReached:
	case <-time.After(3 * time.Minute):
		t.Fatal("the implementer's handoff did not reach the daemon")
	}
	r.front.blockRole(tester)
	text := "FIRST-PHASE-MESSAGE-" + issue
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "phase-first-"+issue); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitBlockedStart(t, r, tester)
	if _, found := r.heldClaim(tester); !found {
		t.Fatal("tester claim disappeared")
	}
	pane := r.rt.current(tester)
	pid := pane.pid
	releaseCompletion()
	if answer := call.awaitResult(t, 3*time.Minute); answer.isError {
		t.Fatalf("implementer handoff: %s", answer.text)
	}
	r.await("testing to open while the first message is held", 3*time.Minute, func() bool { return r.issue(issue).Phase == phase.Testing })
	var phaseStart int64
	r.await("the tester's phase start to be queued", 3*time.Minute, func() bool {
		err := r.st.Pool().QueryRow(testwait.Context(t), `select id from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'role' = 'tester' and payload->>'phase' = 'testing'`, issue).Scan(&phaseStart)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatalf("read the tester's phase start: %v", err)
		}
		return true
	})
	if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		due, err := r.records.DueRows(ctx, tx, r.cfg.Project, issue, nil, time.Now().Add(time.Hour))
		if err != nil {
			return err
		}
		for _, row := range due {
			if row.ID == phaseStart {
				t.Fatalf("phase start %d is due before the first message starts a turn", phaseStart)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read due starts: %v", err)
	}
	during, found := r.heldClaim(tester)
	if !found || during.Pending != nil {
		t.Fatalf("tester before releasing the message = %+v, found %t; want no phase delivery", during, found)
	}
	r.front.unblockRole(tester)
	firstMessageAwaitInput(t, r, tester, text)
	before, found := r.heldClaim(tester)
	if !found || before.Session == "" {
		t.Fatal("tester has no session after its first message")
	}
	storedBefore, found := firstMessageRecordedClaim(t, r, tester)
	if !found || storedBefore.SessionAgent != "step:2:p" {
		t.Fatalf("tester agent before its phase = %q, found %t; want step:2:p", storedBefore.SessionAgent, found)
	}
	waitFirstMessageStartSettled(t, r, issue, tester)
	r.await("testing work in the same tester session", 3*time.Minute, func() bool {
		held, exists := r.heldClaim(tester)
		if !exists || held.SessionFile == "" {
			return false
		}
		data, err := os.ReadFile(held.SessionFile)
		return err == nil && strings.Contains(string(data), "Phase: testing")
	})
	after, found := r.heldClaim(tester)
	if !found || after.Session != before.Session || r.rt.current(tester).pid != pid {
		t.Fatalf("tester changed session or process: before %s/%d, after %+v", before.Session, pid, after)
	}
	storedAfter, found := firstMessageRecordedClaim(t, r, tester)
	if !found || storedAfter.SessionAgent != storedBefore.SessionAgent {
		t.Fatalf("tester agent after its phase = %q, found %t; want %q", storedAfter.SessionAgent, found, storedBefore.SessionAgent)
	}
	assertOneFirstMessageProcess(t, r, tester)
}

// holdFirstPhaseCompletion delays the real tool's request before it reaches the daemon.
func holdFirstPhaseCompletion(t *testing.T, r *rig) (<-chan struct{}, func()) {
	t.Helper()
	target, err := url.Parse(r.cfg.DaemonURL)
	if err != nil {
		t.Fatal(err)
	}
	ready, released := make(chan struct{}), make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(released) }) }
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/legion/v1/handoff/complete" {
			reachedOnce.Do(func() { close(ready) })
			select {
			case <-released:
			case <-req.Context().Done():
				return
			}
		}
		proxy.ServeHTTP(w, req)
	}))
	_ = server.Listener.Close()
	server.Listener, err = testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(release)
	r.rt.daemonURL = server.URL
	return ready, release
}
