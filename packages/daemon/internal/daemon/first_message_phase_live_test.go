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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestFirstMessagePrecedesPhaseWorkLive(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-phase.sh", "First-message phase proof", nil)
	issue := firstMessageIssue(t, r, "First-message phase proof", true)
	client := firstMessageTaskClient(t, r, r.scratch.base)
	seedFirstMessageTasks(t, r, client, issue, firstMessageLiveRepository, false)
	serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)
	tester := r.token(issue, claim.RoleTester)
	r.boot()
	r.awaitReady(r.token(issue, claim.RoleImplementer))

	r.front.blockRole(tester)
	text := "FIRST-PHASE-MESSAGE-" + issue
	wake := firstMessageLastWake(r, tester, true)
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "phase-first-"+issue, rigLaunchSession); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, tester, true, wake)
	assertNoFirstMessageClaim(t, r, tester)

	firstMessageMakeChecksReady(t, r, client, issue, firstMessageLiveRepository.head)
	var pid int
	r.await("the authorized tester process to reach its held role registration", 3*time.Minute, func() bool {
		if pane := r.rt.current(tester); pane != nil && r.front.heldRole(tester) {
			pid = pane.pid
			return pid > 0
		}
		return false
	})
	r.front.unblockRole(tester)
	firstMessageAwaitInput(t, r, tester, text)
	attempt, launch := firstMessageTaskAttempt(t, r, client, issue, claim.RoleTester)
	r.await("the authorized testing work to reach the same tester session", 3*time.Minute, func() bool {
		held, found := r.heldClaim(tester)
		if !found || held.SessionFile == "" {
			return false
		}
		body, err := os.ReadFile(held.SessionFile)
		return err == nil && strings.Contains(string(body), attempt.ID) && strings.Contains(string(body), " as tester.")
	})
	after := r.claim(tester)
	if current := r.rt.current(tester); current == nil || current.pid != pid || after.Session != launch.Session {
		t.Fatalf("the tester receiving both inputs is not Dispatch's session %s in process %d: %+v", launch.Session, pid, after)
	}
	firstMessageAwaitKeptTaskInput(t, r, tester, text)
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
