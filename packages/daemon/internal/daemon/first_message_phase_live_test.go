//go:build e2e

package daemon

import (
	"context"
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

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestPhaseWorkReachesItsWorkerWithAFirstMessagePending(t *testing.T) {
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
	r.step("the-task-reaches-its-worker-before-the-first-message", func() {
		if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
			held, found := r.heldClaim(tester)
			if !found || held.SessionFile == "" {
				return false
			}
			body, err := os.ReadFile(held.SessionFile)
			if err != nil {
				return false
			}
			for _, input := range sessionsReadTranscript(body).inputs {
				if strings.Contains(input, "Prove the first message.") {
					return true
				}
			}
			return false
		}) {
			held, _ := r.heldClaim(tester)
			r.fails("task-delayed-behind-first-message", "testing opened but its task did not reach %s while its first message was held: %+v", tester, held.Pending)
		}
		if copies := firstMessageInputCount(t, r, tester, text); copies != 0 {
			r.fails("first-message-stayed-pending", "found %d copies of %q before the role was released", copies, text)
		}
	})
	before, found := r.heldClaim(tester)
	if !found || before.Session == "" {
		t.Fatal("tester has no session after taking the task")
	}
	storedBefore, found := firstMessageRecordedClaim(t, r, tester)
	if !found || storedBefore.SessionAgent != "step:2:p" {
		t.Fatalf("tester agent while the message is held = %q, found %t; want step:2:p", storedBefore.SessionAgent, found)
	}
	r.front.unblockRole(tester)
	r.await("the retained first message to reach the same tester after its task", 3*time.Minute, func() bool {
		return firstMessageInputCount(t, r, tester, text) > 0
	})
	waitFirstMessageStartSettled(t, r, issue, tester)
	if copies := firstMessageInputCount(t, r, tester, text); copies != 1 {
		t.Fatalf("the retained message reached the tester %d times, want exactly once", copies)
	}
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

type firstMessagePhase struct {
	r                   *rig
	issue               string
	implementer, tester claim.Token
	model               *completionStandin
	call                *paneCall
}

func startFirstMessagePhase(t *testing.T, script, title string) firstMessagePhase {
	t.Helper()
	r := startFirstMessageRig(t, script, title, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository",
		map[string]any{"repo": liveRepo}, nil)
	issue := firstMessageIssue(t, r, title, false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile

	completion := &lateCompletionLive{liveAgentProof: r.liveAgentProof, key: issue,
		title: title, number: 123, home: r.home, profile: r.profile,
		dispatch: &handoffDispatch{scratchDispatch: r.scratch, client: &http.Client{Timeout: 10 * time.Second}}}
	completion.initWorkspace(t.TempDir())
	completion.serveGitHub()
	r.githubAPI = completion.github.url
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	call := model.arm("Prove the first message.", map[string]any{"op": "handoff_complete", "summary": "Implemented and pushed the change.",
		"report": completion.report("implement")}, true)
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
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatal(err)
	}
	assertFirstMessageClaimVisible(t, r, implementer)
	assertNoFirstMessageClaim(t, r, tester)
	return firstMessagePhase{r: r, issue: issue, implementer: implementer, tester: tester, model: model, call: call}
}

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
