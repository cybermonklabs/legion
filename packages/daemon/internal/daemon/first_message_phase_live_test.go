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
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestFirstMessagePrecedesPhaseWorkLive opens testing while the tester's first message is held.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestFirstMessagePrecedesPhaseWorkLive(t *testing.T) {
	run := startFirstMessagePhase(t, "scripts/e2e/first-message-phase.sh", "First-message phase proof")
	r, issue, implementer, tester, call := run.r, run.issue, run.implementer, run.tester, run.call
	pointFirstMessageModel(t, r, run.model.url)
	completionReached, releaseCompletion := holdFirstPhaseCompletion(t, r)
	r.boot()
	call.awaitReached(t, 3*time.Minute)
	if _, found := r.heldClaim(implementer); !found {
		t.Fatal("implementer has no registered session")
	}
	call.release()
	select {
	case <-completionReached:
	case <-time.After(3 * time.Minute):
		t.Fatal("the implementer's handoff did not reach the daemon")
	}
	r.front.blockRole(tester)
	text := "FIRST-PHASE-MESSAGE-" + issue
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "phase-first-"+issue, rigLaunchSession); err != nil {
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
		due, err := r.records.DueRows(ctx, tx, r.cfg.Project, issue, "", nil, time.Now().Add(time.Hour))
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

// firstMessagePhase is a first-message phase proof's run before its boot: the rig, the issue in
// implementing on scratch Dispatch with its plan and an open pull request, the implementer seeded
// with its task, no claim of the tester yet, and the completion stand-in with the implementer's
// handoff_complete armed and held (TestFirstMessagePrecedesPhaseWorkLive,
// TestAPhaseTaskHeldByAMissedTurnEndReachesItsWorkerLive).
type firstMessagePhase struct {
	r                   *rig
	issue               string
	implementer, tester claim.Token
	model               *completionStandin
	call                *paneCall
}

// startFirstMessagePhase starts that run on script's rig, its issue titled title. The profile
// still names the rig's own model until the proof points it at the stand-in, or at a model of its
// own in front of the stand-in (pointFirstMessageModel).
func startFirstMessagePhase(t *testing.T, script, title string) firstMessagePhase {
	t.Helper()
	r := startFirstMessageRig(t, script, title, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository",
		map[string]any{"repo": liveRepo}, nil)
	issue := firstMessageIssue(t, r, title, false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile

	// Reuse the completion proof's real jj workspace, GitHub stub and Dispatch handoff writer.
	completion := &lateCompletionLive{liveAgentProof: r.liveAgentProof, key: issue,
		title: title, number: 123, home: r.home, profile: r.profile,
		dispatch: &handoffDispatch{scratchDispatch: r.scratch, client: &http.Client{Timeout: 10 * time.Second}}}
	completion.initWorkspace(t.TempDir())
	completion.serveGitHub()
	r.githubAPI = completion.github.url
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	call := model.arm("Prove the first message.", map[string]any{"op": "handoff_complete", "summary": "Implemented and pushed the change.",
		"report": completion.report("implement")}, true)
	// After the stand-in's own cleanup is registered, so it runs first and lets a held answer go
	// before the stand-in's server waits for it.
	t.Cleanup(call.release)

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
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}, record.PullRequestWritePut)

	}); err != nil {
		t.Fatal(err)
	}
	assertFirstMessageClaimVisible(t, r, implementer)
	assertNoFirstMessageClaim(t, r, tester)
	return firstMessagePhase{r: r, issue: issue, implementer: implementer, tester: tester, model: model, call: call}
}

// pointFirstMessageModel has the profile name base as its model's base URL in place of the rig's
// own stand-in, before the boot launches any pane.
func pointFirstMessageModel(t *testing.T, r *rig, base string) {
	t.Helper()
	models := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml")
	body, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), r.standin.url) != 1 {
		t.Fatalf("profile does not name the rig model once: %s", body)
	}
	writeProofFile(t, models, strings.Replace(string(body), r.standin.url, base, 1))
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
	server.Listener, err = testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	r.cleanupAfterPanes(server.Close)
	t.Cleanup(release)
	r.rt.daemonURL = server.URL
	return ready, release
}
