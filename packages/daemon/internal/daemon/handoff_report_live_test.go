//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testenvoy"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
)

const (
	handoffReportScript  = "scripts/e2e/handoff-report-outage.sh"
	handoffReportMarker  = "Task report identity: "
	handoffReportWait    = 3 * time.Minute
	handoffReportSummary = "The implementation is finished at the pushed head."
	handoffWrongPullHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func requireHandoffReportInputs(t *testing.T, setup string, names ...string) {
	t.Helper()
	for _, name := range names {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is unset; see %s", name, setup)
		}
	}
}

func requireHandoffReportRigInputs(t *testing.T) {
	t.Helper()
	if os.Getenv(rigRunEnv) == "" {
		t.Skipf("run %s to start the live rig", handoffReportScript)
	}
	fixtureenv.Live(t)
	requireHandoffReportInputs(t, handoffReportScript, liveOmpPathEnv, testenvoy.PinnedListenerEnv, rigGrantsEnv, "LEGION_TEST_PG_DSN")
}

//nolint:paralleltest // The live fixture restores the process environment.
func TestHandoffReportFirstImplementerLive(t *testing.T) {
	requireHandoffReportRigInputs(t)
	p := newHandoffReportLive(t, true)
	p.boot()
	pane, _, run, _ := p.initialTurn(true)
	p.assertStillImplementing(pane, run)

	p.rig.d.stop()
	p.rig.rt.killProcessGroup(pane.locator)
}

//nolint:paralleltest // startRig restores the operator's process environment.
func TestHandoffReportSurvivesDaemonOutageLive(t *testing.T) {
	requireHandoffReportRigInputs(t)
	if !t.Run("outage", func(t *testing.T) {
		p := newHandoffReportLive(t, true)
		p.boot()
		pane, session, run, binding := p.initialTurn(true)
		p.stopDaemon(pane)
		p.complete(p.first)
		p.assertStillImplementing(pane, run)
		accepted := p.requireReceipt(run.ID, session, binding.Launch, handoffReportSummary, "accepted")
		p.assertOneAcceptance(accepted)
		p.githubUnavailable.Store(true)
		p.restart()
		p.rig.await("the daemon to leave the report accepted after the GitHub read fails", handoffReportWait, func() bool {
			return p.rig.daemon.firstAfter(0, func(rec loggedRecord) bool {
				return rec.Message == "report evidence unavailable" && rec.Attrs["issue"] == p.key &&
					rec.Attrs["run"] == run.ID && rec.Attrs["receipt"] == accepted.ID
			}) != nil
		})
		p.assertStillImplementing(pane, run)
		if got := p.requireReceipt(run.ID, session, binding.Launch, handoffReportSummary, "accepted"); got != accepted {
			t.Fatalf("the failed evidence read changed receipt %+v to %+v", accepted, got)
		}
		p.githubUnavailable.Store(false)
		p.awaitTesting(0)
		p.assertRuns(run.ID, "", 1)
		p.assertApplied(accepted)
		p.assertOneAcceptance(accepted)
	}) {
		return
	}
	t.Run("returned-report", func(t *testing.T) {
		p := newHandoffReportLive(t, true)
		correction := p.model.arm("not at this completion's commit", p.input(handoffReportSummary), true)
		t.Cleanup(correction.release)
		p.boot()
		pane, session, run, binding := p.initialTurn(true)
		p.stopDaemon(pane)
		p.setPullHead(handoffWrongPullHead)
		p.complete(p.first)
		accepted := p.requireReceipt(run.ID, session, binding.Launch, handoffReportSummary, "accepted")
		p.assertOneAcceptance(accepted)
		p.restart()
		correction.awaitReached(t, handoffReportWait)
		returned := p.requireReceipt(run.ID, session, binding.Launch, handoffReportSummary, "returned")
		notice := returnedReportWords(t, correction.task)
		if returned.ID != accepted.ID || !strings.Contains(returned.Reason, handoffWrongPullHead) || !strings.Contains(returned.Reason, p.head) ||
			!strings.Contains(notice, returned.Reason) {
			t.Fatalf("returned receipt %s reason %q did not reach the pane with both heads; its accepted receipt was %s", returned.ID, returned.Reason, accepted.ID)
		}
		p.assertStillImplementing(pane, run)
		want := *binding
		want.AfterReceipt = returned.ID
		correction.task = notice
		if got := handoffTaskReport(t, correction); got == nil || *got != want {
			t.Fatal("correction did not receive the original launch and the returned receipt ID")
		}
		p.samePane(pane, session)
		p.setPullHead(p.head)
		p.complete(correction)
		p.awaitTesting(0)
		corrected := p.requireReceipt(run.ID, session, binding.Launch, handoffReportSummary, "applied")
		if corrected.ID == returned.ID || p.reportWrites.Load() != 2 || p.legacyWrites.Load() != 0 {
			t.Fatalf("correction: receipt %s (returned %s), %d Dispatch report requests and %d daemon completion requests", corrected.ID, returned.ID, p.reportWrites.Load(), p.legacyWrites.Load())
		}
		p.assertRuns(run.ID, "", 1)
	})
	t.Run("late-binding-in-reused-session", func(t *testing.T) {
		p := newHandoffReportLive(t, true)
		fail := p.model.arm("Phase: testing.", map[string]any{
			"op": "handoff_complete", "summary": "The implementation needs a second pass.", "verdict": "fail", "report": p.report("test"),
		}, true)
		t.Cleanup(fail.release)
		p.boot()
		pane, session, firstRun, binding := p.initialTurn(true)
		stale := p.model.arm("Phase: implementing.", p.input("Finishing the second task with the first task's identity."), true)
		again := stale.then(p.input("The second implementation is finished."), true)
		t.Cleanup(stale.release)
		t.Cleanup(again.release)
		p.complete(p.first)
		fail.awaitReached(t, handoffReportWait)
		first := p.requireReceipt(firstRun.ID, session, binding.Launch, handoffReportSummary, "applied")
		handoffTaskReport(t, fail)

		gate := &handoffBindingGate{session: session, previous: firstRun.ID, arrived: make(chan handoffBinding, 1),
			release: make(chan struct{}), forwarded: make(chan error, 1)}
		p.lateBinding.Store(gate)
		defer gate.open()
		p.complete(fail)
		var held handoffBinding
		select {
		case held = <-gate.arrived:
		case <-time.After(handoffReportWait):
			t.Fatal("Dispatch did not answer a binding for the second implementation on the original session")
		}
		if held.status/100 != 2 || held.launch < 1 || held.session != session {
			t.Fatalf("Dispatch did not accept the second binding: %+v", held)
		}
		stale.awaitReached(t, handoffReportWait)
		if got := handoffTaskReport(t, stale); got != nil {
			t.Fatal("the second turn got a report identity before its binding reply was released")
		}
		p.samePane(pane, session)
		second := p.openImplementerRun()
		if second.ID == firstRun.ID || second.ID != held.run {
			t.Fatalf("reused session's second run = %s, held binding for %s, first run = %s", second.ID, held.run, firstRun.ID)
		}
		gate.open()
		select {
		case err := <-gate.forwarded:
			if err != nil {
				t.Fatalf("forward the late binding reply to the daemon: %v", err)
			}
		case <-time.After(handoffReportWait):
			t.Fatal("the late binding reply did not finish writing to the daemon")
		}
		directBefore, legacyBefore := p.reportWrites.Load(), p.legacyWrites.Load()
		stale.input["task_report"] = p.first.input["task_report"]
		stale.release()
		if answer := stale.awaitResult(t, handoffReportWait); !answer.isError || p.lastReportRun.Load() != firstRun.ID ||
			p.lastReportStatus.Load() != http.StatusConflict || p.reportWrites.Load() != directBefore+1 || p.legacyWrites.Load() != legacyBefore {
			t.Fatalf("stale task identity: error=%t answer=%q, last report run=%v status=%d; want one conflict for %s and no legacy call",
				answer.isError, answer.text, p.lastReportRun.Load(), p.lastReportStatus.Load(), firstRun.ID)
		}
		again.awaitReached(t, handoffReportWait)
		p.assertStillImplementing(pane, second)
		direct, legacy := p.reportWrites.Load(), p.legacyWrites.Load()
		mark := p.rig.daemon.count()
		p.complete(again)
		p.awaitTesting(mark)
		p.samePane(pane, session)
		if p.reportWrites.Load() != direct || p.legacyWrites.Load() != legacy+1 {
			t.Fatalf("the unbound turn made %d Dispatch report requests and %d daemon completion requests; want zero and one",
				p.reportWrites.Load()-direct, p.legacyWrites.Load()-legacy)
		}
		if got := p.requireReceipt(firstRun.ID, session, binding.Launch, handoffReportSummary, "applied"); got != first {
			t.Fatalf("the second turn changed the first run's receipt from %+v to %+v", first, got)
		}
		if status, body := p.readReceipt(second.ID); status != http.StatusNotFound {
			t.Fatalf("the unbound turn left a receipt on %s: %d %s", second.ID, status, body)
		}
		p.assertRuns(firstRun.ID, second.ID, 2)
	})
	t.Run("in-flight-report-wins-relaunch", func(t *testing.T) {
		p := newHandoffReportLive(t, true)
		p.boot()
		pane, session, run, binding := p.initialTurn(true)
		race := &handoffRelaunchRace{run: run.ID, launch: binding.Launch, report: newHandoffRequestGate(), retire: newHandoffRequestGate()}
		p.relaunch.Store(race)
		defer race.report.open()
		defer race.retire.open()
		p.first.release()
		race.report.wait(t, "the original pane's report request")
		p.rig.rt.killProcessGroup(pane.locator)
		race.retire.wait(t, "the daemon's retirement of the dead pane's launch")
		if len(p.rig.rt.LaunchesOf(p.implementer)) != 1 || p.rig.rt.current(p.tester) != nil {
			t.Fatal("a new pane started before the retirement request was decided")
		}
		race.report.open()
		written := race.report.reply(t, "Dispatch's reply to the original pane's report")
		var accepted handoffReportReceipt
		if err := json.Unmarshal(written.Body.Bytes(), &accepted); written.Code != http.StatusOK || err != nil || accepted.ID == "" || accepted.Run != run.ID ||
			accepted.Issue != p.key || accepted.Session != session || accepted.Launch != binding.Launch || accepted.Status != "accepted" {
			t.Fatalf("the old pane's in-flight report was not accepted: %d %s (%v)", written.Code, written.Body, err)
		}
		race.retire.open()
		response := race.retire.reply(t, "Dispatch's reply to retirement")
		var retired struct {
			Receipt handoffReportReceipt `json:"receipt"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &retired); response.Code != http.StatusOK || err != nil ||
			retired.Receipt.ID != accepted.ID || retired.Receipt.Run != run.ID || retired.Receipt.Launch != binding.Launch ||
			(retired.Receipt.Status != "accepted" && retired.Receipt.Status != "applied") {
			t.Fatalf("retirement did not yield to the original receipt %s: %d %s (%v)", accepted.ID, response.Code, response.Body, err)
		}
		p.awaitTesting(0)
		p.assertRuns(run.ID, "", 1)
		p.assertApplied(accepted)
		p.assertOneAcceptance(accepted)
	})
}

//nolint:paralleltest // startRig restores the operator's process environment.
func TestHandoffReportNeedsDaemonOnBaselineLive(t *testing.T) {
	requireHandoffReportRigInputs(t)
	p := newHandoffReportLive(t, false)
	p.boot()
	pane, session, run, _ := p.initialTurn(false)
	p.stopDaemon(pane)
	p.first.release()
	answer := p.first.awaitResult(t, 12*time.Minute)
	if !answer.isError || !strings.Contains(answer.text, "daemon was unreachable") || p.offlineReads.Load() == 0 {
		t.Fatalf("the old tool did not refuse the finishing call because the daemon was down: error=%t answer=%q, offline record reads=%d",
			answer.isError, answer.text, p.offlineReads.Load())
	}
	p.assertStillImplementing(pane, run)
	if status, body := p.readReceipt(run.ID); status != http.StatusNotFound {
		t.Fatalf("baseline GET report = %d %s; want no receipt", status, body)
	}
	if handoffs := p.dispatch.handoffs(p.key); len(handoffs) != 0 || p.reportWrites.Load() != 0 {
		t.Fatalf("baseline wrote %d handoffs and sent %d Dispatch reports", len(handoffs), p.reportWrites.Load())
	}
	t.Logf("baseline tool refused run %s in session %s while the daemon was stopped: %s", run.ID, session, answer.text)
}

type handoffReportLive struct {
	*rig
	*lateCompletionLive
	model             *completionStandin
	first             *paneCall
	implementer       claim.Token
	tester            claim.Token
	ready             chan struct{}
	lateBinding       atomic.Pointer[handoffBindingGate]
	relaunch          atomic.Pointer[handoffRelaunchRace]
	stopped           atomic.Bool
	githubUnavailable atomic.Bool
	offlineReads      atomic.Int64
	reportWrites      atomic.Int64
	offlineWrites     atomic.Int64
	lastReportRun     atomic.Value
	lastReportStatus  atomic.Int64
	legacyWrites      atomic.Int64
	receiptClient     *http.Client
	receiptToken      string
}

type handoffBinding struct {
	run, session string
	launch       int
	status       int
}

type handoffBindingGate struct {
	session, previous string
	arrived           chan handoffBinding
	release           chan struct{}
	forwarded         chan error
	once              sync.Once
}

func (g *handoffBindingGate) open() { g.once.Do(func() { close(g.release) }) }

type handoffReportBindingKey struct{}

type handoffReportBinding struct {
	binding handoffBinding
	gate    *handoffBindingGate
}

type handoffRelaunchRace struct {
	run            string
	launch         int
	report, retire *handoffRequestGate
}

type handoffRequestGate struct {
	arrived  chan struct{}
	release  chan struct{}
	answered chan *httptest.ResponseRecorder
	enter    sync.Once
	exit     sync.Once
}

func newHandoffRequestGate() *handoffRequestGate {
	return &handoffRequestGate{arrived: make(chan struct{}), release: make(chan struct{}), answered: make(chan *httptest.ResponseRecorder, 1)}
}

func (g *handoffRequestGate) open() { g.exit.Do(func() { close(g.release) }) }

func (g *handoffRequestGate) wait(t *testing.T, what string) {
	t.Helper()
	select {
	case <-g.arrived:
	case <-time.After(handoffReportWait):
		t.Fatalf("did not see %s", what)
	}
}

func (g *handoffRequestGate) reply(t *testing.T, what string) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case response := <-g.answered:
		return response
	case <-time.After(handoffReportWait):
		t.Fatalf("did not see %s", what)
		return nil
	}
}

func (g *handoffRequestGate) serve(w http.ResponseWriter, req *http.Request, dispatch http.Handler) {
	body, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	g.enter.Do(func() { close(g.arrived) })
	<-g.release
	req = req.WithContext(context.WithoutCancel(req.Context()))
	req.Body = io.NopCloser(bytes.NewReader(body))
	recorded := httptest.NewRecorder()
	dispatch.ServeHTTP(recorded, req)
	select {
	case g.answered <- recorded:
	default:
	}
	for key, values := range recorded.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(recorded.Code)
	_, _ = w.Write(recorded.Body.Bytes())
}

func newHandoffReportLive(t *testing.T, bound bool) *handoffReportLive {
	t.Helper()
	p := newHandoffReportRig(t, bound, rigModelStandin)
	p.model = newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	pointFirstMessageModel(t, p.rig, p.model.url)
	p.first = p.model.arm("Phase: implementing.", p.input(handoffReportSummary), true)
	t.Cleanup(p.first.release)
	p.seedFirstImplementation("Implement and test the change.")
	return p
}

func newHandoffReportRig(t *testing.T, bound bool, model rigModel) *handoffReportLive {
	t.Helper()
	if name := os.Getenv(liveDaemonLogEnv); name != "" {
		dir := filepath.Join(filepath.Dir(name), filepath.Base(t.Name()))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
	}
	r := startRig(t, rigOptions{script: handoffReportScript, model: model, dispatch: true})
	const title = "The worker can finish while Legion is stopped"
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": title}, nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	key := firstMessageIssue(t, r, title, false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	completion := &lateCompletionLive{liveAgentProof: r.liveAgentProof, key: key, title: title, number: 123, home: r.home, profile: r.profile,
		dispatch: &handoffDispatch{scratchDispatch: r.scratch, client: &http.Client{Timeout: 10 * time.Second}}}
	p := &handoffReportLive{rig: r, lateCompletionLive: completion, implementer: r.token(key, claim.RoleImplementer), tester: r.token(key, claim.RoleTester)}
	if bound {
		p.ready = make(chan struct{})
	}
	p.installProxies()
	completion.initWorkspace(t.TempDir())
	completion.serveGitHub()
	github := reportReverseProxy(t, completion.github.url)
	githubFront := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if p.githubUnavailable.Load() && req.Method == http.MethodGet && req.URL.Path == "/repos/"+liveRepo+"/pulls" {
			http.Error(w, "the pull request evidence is unavailable", http.StatusServiceUnavailable)
			return
		}
		github.ServeHTTP(w, req)
	}))
	t.Cleanup(githubFront.Close)
	r.githubAPI = githubFront.URL
	return p
}

func (p *handoffReportLive) seedFirstImplementation(taskText string) {
	r, t := p.rig, p.rig.t
	t.Helper()
	var document struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	p.dispatch.user(http.MethodPost, "/api/v1/issues/"+p.key+"/artifacts", map[string]string{
		"name":    "plan.md",
		"content": ":::plan_task{#default steps=\"implementer tester reviewer\"}\n" + taskText + "\n:::\n",
	}, http.StatusCreated, &document)
	if document.Artifact.ID == "" || document.Version.Number != 1 {
		t.Fatalf("upload of %s's plan returned artifact %q version %d, want a new document", p.key, document.Artifact.ID, document.Version.Number)
	}
	listed := p.dispatch.issue(p.key)
	cfg := engineConfig(r.cfg, "", nil)
	cfg.ReadTotals = (&workflowRuntime{}).readTotals
	engine := workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)
	roles := stepplan.BuiltinRoles()
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: p.key, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: roles["implementer"].Type},
		{Issue: p.key, Generation: 1, Task: "default", Position: 2, Role: "tester", Type: roles["tester"].Type},
		{Issue: p.key, Generation: 1, Task: "default", Position: 3, Role: "reviewer", Type: roles["reviewer"].Type},
	})
	if err := seedTransact(engine.OpenFact(t.Context()), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: p.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: p.key,
			Project: r.cfg.Project, Title: listed.Title, Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
		}, phase.Admitted)
		if err != nil {
			return err
		}
		version := record.PlanVersion{Issue: p.key, Generation: 1, Version: document.Version.Number, ArtifactID: document.Artifact.ID,
			Source: record.PlanSourceOwner, GivenBy: r.token(p.key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{{Issue: p.key, Generation: 1, Task: "default", PlanVersion: document.Version.Number,
			BlockText: taskText, State: record.TaskWaiting}}
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: p.key, Repo: liveRepo, Number: p.number, Branch: claim.IssueBranch(p.key), Base: "main", HeadSHA: p.head,
			State: record.PullRequestOpen, Failing: []string{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		}); err != nil {
			return err
		}
		if err := r.admit(ctx, tx, p.key); err != nil {
			return err
		}
		if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("open %s's first workflow run: %v", p.key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(t.Context(), r.project, p.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	for _, token := range []claim.Token{p.implementer, p.tester} {
		writePrompt(t, r.cfg, token)
	}
}

func (p *handoffReportLive) installProxies() {
	t := p.rig.t
	t.Helper()
	daemon := reportReverseProxy(t, p.rig.cfg.DaemonURL)
	daemonFront := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case p.stopped.Load():
			if r.Method == http.MethodGet && r.URL.Path == "/legion/v1/issues/"+p.key+"/record" {
				p.offlineReads.Add(1)
			}
			http.Error(w, "the rig's daemon is stopped", http.StatusBadGateway)
			return
		case r.Method == http.MethodPost && r.URL.Path == "/legion/v1/handoff/complete":
			p.legacyWrites.Add(1)
		case p.ready != nil && r.Method == http.MethodPost && r.URL.Path == "/legion/v1/claims/ready":
			var req claim.ReadyRequest
			if err := readReportProxyBody(r, &req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.ClaimToken == p.implementer {
				select {
				case <-p.ready:
				case <-r.Context().Done():
					return
				}
			}
		}
		daemon.ServeHTTP(w, r)
	}))
	p.cleanupAfterPanes(daemonFront.Close)
	p.rig.rt.daemonURL = daemonFront.URL

	prefix := "/api/v2/issues/" + p.key + "/runs/"
	dispatch := reportReverseProxy(t, p.rig.scratch.base)
	dispatch.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.Method == http.MethodPut && strings.HasPrefix(resp.Request.URL.Path, prefix) &&
			strings.HasSuffix(resp.Request.URL.Path, "/report") {
			p.lastReportStatus.Store(int64(resp.StatusCode))
		}
		if held, ok := resp.Request.Context().Value(handoffReportBindingKey{}).(handoffReportBinding); ok {
			held.binding.status = resp.StatusCode
			select {
			case held.gate.arrived <- held.binding:
			default:
			}
			select {
			case <-held.gate.release:
			case <-resp.Request.Context().Done():
				return resp.Request.Context().Err()
			}
		}
		return nil
	}
	dispatchFront := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok && r.Method == http.MethodPut {
			if run, report := strings.CutSuffix(rest, "/report"); report {
				p.lastReportRun.Store(run)
				p.lastReportStatus.Store(0)
				p.reportWrites.Add(1)
				if p.stopped.Load() {
					p.offlineWrites.Add(1)
				}
			} else if gate := p.lateBinding.Load(); gate != nil {
				if run, number, ok := strings.Cut(rest, "/launches/"); ok && run != gate.previous {
					var req struct {
						Session string `json:"session"`
					}
					launch, err := strconv.Atoi(number)
					if err != nil || readReportProxyBody(r, &req) != nil {
						http.Error(w, "the binding request has no launch number or session", http.StatusBadRequest)
						return
					}
					if req.Session == gate.session {
						held := handoffReportBinding{binding: handoffBinding{run: run, session: req.Session, launch: launch}, gate: gate}
						r = r.WithContext(context.WithValue(r.Context(), handoffReportBindingKey{}, held))
					}
				}
			}
		}
		if race := p.relaunch.Load(); race != nil {
			switch {
			case r.Method == http.MethodPut && r.URL.Path == prefix+race.run+"/report":
				race.report.serve(w, r, dispatch)
				return
			case r.Method == http.MethodDelete && r.URL.Path == prefix+race.run+"/launches/"+strconv.Itoa(race.launch):
				race.retire.serve(w, r, dispatch)
				return
			}
		}
		dispatch.ServeHTTP(w, r)
		if held, ok := r.Context().Value(handoffReportBindingKey{}).(handoffReportBinding); ok {
			err := r.Context().Err()
			if err == nil {
				err = http.NewResponseController(w).Flush()
			}
			select {
			case held.gate.forwarded <- err:
			default:
			}
		}
	}))
	p.cleanupAfterPanes(dispatchFront.Close)
	p.rig.scratch.acceptProofsAt(dispatchFront.URL)
	p.rig.cfg.DispatchURL = dispatchFront.URL
	p.rig.rt.dispatchURL = dispatchFront.URL
	p.rig.rt.dispatchTokenFile = ""
	p.rig.rt.environment = append(p.rig.rt.environment, sharedScratchBroker().withDaemonIdentity([]string{"DISPATCH_TOKEN_BROKER=1"})...)
}

func reportReverseProxy(t *testing.T, upstream string) *httputil.ReverseProxy {
	t.Helper()
	parsed, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	return httputil.NewSingleHostReverseProxy(parsed)
}

func readReportProxyBody(r *http.Request, into any) error {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	return json.Unmarshal(body, into)
}

func (p *handoffReportLive) input(summary string) map[string]any {
	return map[string]any{"op": "handoff_complete", "summary": summary, "report": p.report("implement")}
}

type handoffReportIdentity struct {
	Run          string `json:"run"`
	Launch       int    `json:"launch"`
	BindingID    string `json:"binding_id"`
	AfterReceipt string `json:"after_receipt,omitempty"`
	Phase        string `json:"phase"`
	Branch       string `json:"branch,omitempty"`
}

func returnedReportWords(t *testing.T, turn string) string {
	t.Helper()
	for line := range strings.SplitSeq(turn, "\n") {
		encoded, ok := strings.CutPrefix(line, "  message: ")
		if !ok {
			continue
		}
		var words string
		if json.Unmarshal([]byte(encoded), &words) == nil && strings.Contains(words, handoffReportMarker) {
			return words
		}
	}
	t.Fatal("the model turn did not contain a decoded Envoy return notice with a task report identity")
	return ""
}

func taskReportIdentity(t *testing.T, task string) (*handoffReportIdentity, string) {
	t.Helper()
	var binding *handoffReportIdentity
	var carried string
	for line := range strings.SplitSeq(task, "\n") {
		if text, ok := strings.CutPrefix(strings.TrimSpace(line), handoffReportMarker); ok {
			if binding != nil {
				t.Fatal("one task contained multiple report identities")
			}
			var got handoffReportIdentity
			if err := json.Unmarshal([]byte(text), &got); err != nil || got.Run == "" || got.Launch <= 0 || got.BindingID == "" || got.Phase == "" {
				t.Fatalf("the delivered task did not carry a complete report identity: %v", err)
			}
			binding, carried = &got, text
		}
	}
	return binding, carried
}

func handoffTaskReport(t *testing.T, call *paneCall) *handoffReportIdentity {
	t.Helper()
	binding, carried := taskReportIdentity(t, call.task)
	if binding != nil {
		call.input["task_report"] = json.RawMessage(carried)
	}
	return binding
}

func (p *handoffReportLive) initialTurn(bound bool) (*localPane, string, stepRecordRead, *handoffReportIdentity) {
	t := p.rig.t
	t.Helper()
	var readyRun string
	var launch int
	if bound {
		readyRun, launch = p.releaseReadyAfterBinding()
	}
	p.first.awaitReached(t, handoffReportWait)
	pane, session, run := p.originalImplementer()
	binding := handoffTaskReport(t, p.first)
	if bound && (readyRun != run.ID || binding == nil || binding.Run != run.ID || binding.Launch != launch || binding.Phase != string(phase.Implementing)) {
		t.Fatalf("the delivered task did not bind %s's open run %s at launch %d for session %s: daemon acknowledged run %s, task carried %+v",
			p.key, run.ID, launch, session, readyRun, binding)
	}
	if !bound && binding != nil {
		t.Fatal("baseline tool was given a report identity; run the baseline proof on the unpatched tree")
	}
	return pane, session, run, binding
}

func (p *handoffReportLive) releaseReadyAfterBinding() (string, int) {
	p.rig.t.Helper()
	var run string
	var launch int
	p.rig.await("the daemon to acknowledge the implementer's binding before ready", handoffReportWait, func() bool {
		worker, found := p.rig.heldClaim(p.implementer)
		if !found || worker.Session == "" {
			return false
		}
		rec := p.rig.daemon.firstAfter(0, func(rec loggedRecord) bool {
			return rec.Message == "report binding ready" && rec.Attrs["issue"] == p.key &&
				rec.Attrs["session"] == worker.Session && rec.Attrs["launch"] == float64(worker.Generation)
		})
		if rec == nil {
			return false
		}
		run, _ = rec.Attrs["run"].(string)
		launch = int(worker.Generation)
		return run != ""
	})
	close(p.ready)
	return run, launch
}

func (p *handoffReportLive) originalImplementer() (*localPane, string, stepRecordRead) {
	t := p.rig.t
	t.Helper()
	var held api.OperatorClaim
	p.rig.await("the implementer's live claim to confirm the held task", handoffReportWait, func() bool {
		var found bool
		held, found = p.rig.heldClaim(p.implementer)
		return found && held.State == "working" && held.Pending != nil && held.Pending.Phase == phase.Implementing && held.Pending.ConfirmedAt != nil
	})
	pane := p.rig.rt.current(p.implementer)
	if pane == nil || !pane.running() || held.Session == "" || held.Locator == nil || held.Locator.Incarnation != pane.locator.Incarnation {
		t.Fatalf("the registered implementer claim %s in session %q does not name the live pane", held.Token, held.Session)
	}
	run := p.openImplementerRun()
	if run.Agent != string(held.Token) || held.Issue != p.key {
		t.Fatalf("Dispatch's open run %s names agent %q, want the working claim %s of %s", run.ID, run.Agent, held.Token, p.key)
	}
	if run.Attempt != 1 || len(p.rig.rt.LaunchesOf(p.implementer)) != 1 || p.rig.rt.current(p.tester) != nil || len(p.dispatch.handoffs(p.key)) != 0 {
		t.Fatal("fixture did not begin with one implementer pane, no tester and no handoff")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p.receiptToken = sharedScratchBroker().mint(held.Session, p.rig.cfg.Project, false, keyThumbprint(t, key))
	p.receiptClient = &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	t.Logf("implementer pane %d, session %s, open run %s", pane.pid, held.Session, run.ID)
	return pane, held.Session, run
}

func (p *handoffReportLive) stopDaemon(pane *localPane) {
	p.rig.t.Helper()
	p.rig.d.stop()
	p.stopped.Store(true)
	if !pane.running() || p.rig.rt.current(p.implementer) != pane {
		p.rig.t.Fatal("stopping the daemon ended or replaced the held implementer pane")
	}
	p.rig.t.Logf("daemon returned from run; implementer pane %d is still alive", pane.pid)
}

func (p *handoffReportLive) restart() {
	p.rig.boot()
	p.stopped.Store(false)
}

func (p *handoffReportLive) complete(call *paneCall) {
	t := p.rig.t
	t.Helper()
	call.release()
	if answer := call.awaitResult(t, handoffReportWait); answer.isError {
		t.Fatalf("the pane's legion handoff_complete refused the report: %s", answer.text)
	}
}

func (p *handoffReportLive) setPullHead(head string) {
	pull := map[string]any{
		"number": p.number, "state": "open", "mergeable": true, "mergeable_state": "clean",
		"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": liveRepo}},
		"head": map[string]any{"ref": claim.IssueBranch(p.key), "sha": head, "repo": map[string]string{"full_name": liveRepo}},
	}
	p.github.mu.Lock()
	p.github.also["/pulls"] = []any{pull}
	p.github.also["/pulls/"+strconv.Itoa(p.number)] = pull
	p.github.mu.Unlock()
}

func (p *handoffReportLive) samePane(pane *localPane, session string) {
	t := p.rig.t
	t.Helper()
	if got := p.rig.claim(p.implementer).Session; got != session || p.rig.rt.current(p.implementer) != pane || !pane.running() || len(p.rig.rt.LaunchesOf(p.implementer)) != 1 {
		t.Fatalf("the implementer did not reuse pane %d and session %s: session=%s, launches=%d", pane.pid, session, got, len(p.rig.rt.LaunchesOf(p.implementer)))
	}
}

func (p *handoffReportLive) assertStillImplementing(pane *localPane, run stepRecordRead) {
	t := p.rig.t
	t.Helper()
	stored := readIssue(t, p.rig.st.Pool(), p.key)
	if stored == nil {
		t.Fatalf("the daemon store has no issue %s for run %s", p.key, run.ID)
	}
	if stored.Phase != phase.Implementing {
		t.Fatalf("%s advanced to %s before run %s was applied", p.key, stored.Phase, run.ID)
	}
	if run.Attempt == 1 && p.rig.rt.current(p.tester) != nil {
		t.Fatalf("the tester started before run %s of %s was applied", run.ID, p.key)
	}
	if p.rig.rt.current(p.implementer) != pane || !pane.running() {
		t.Fatalf("implementer pane %d ended or was replaced before run %s of %s was applied", pane.pid, run.ID, p.key)
	}
	if got := p.openImplementerRun(); got.ID != run.ID {
		t.Fatalf("Dispatch's open implementation of %s changed from run %s to %s before application", p.key, run.ID, got.ID)
	}
}

func (p *handoffReportLive) awaitTesting(mark int) {
	p.rig.t.Helper()
	p.rig.await("the next testing turn in a real pane", handoffReportWait, func() bool {
		return p.rig.rt.current(p.tester) != nil && p.rig.issue(p.key).Phase == phase.Testing &&
			p.rig.daemon.firstAfter(mark, func(rec loggedRecord) bool {
				return rec.Message == "supervise: a turn started" && rec.Attrs["claim"] == string(p.tester)
			}) != nil
	})
}

func (p *handoffReportLive) steps() []stepRecordRead {
	var read stepRecordsRead
	p.dispatch.user(http.MethodGet, "/api/v1/issues/"+p.key+"/steps", nil, http.StatusOK, &read)
	return read.records()
}

func (p *handoffReportLive) openImplementerRun() stepRecordRead {
	t := p.rig.t
	t.Helper()
	var run stepRecordRead
	p.rig.await("Dispatch's start of the current implementation", handoffReportWait, func() bool {
		for _, got := range p.steps() {
			if got.Role != string(claim.RoleImplementer) || got.Kind != "step" || got.StartedAt == nil || got.EndedAt != nil {
				continue
			}
			if run.ID != "" {
				t.Fatalf("both %s and %s appear as open implementation runs", run.ID, got.ID)
			}
			run = got
		}
		return run.ID != ""
	})
	return run
}

func (p *handoffReportLive) assertRuns(first, second string, testers int) {
	t := p.rig.t
	t.Helper()
	if launches := len(p.rig.rt.LaunchesOf(p.implementer)); launches != 1 {
		t.Fatalf("the implementation launched %d panes, want the original pane alone", launches)
	}
	want := []string{first}
	if second != "" {
		want = append(want, second)
	}
	p.rig.await("Dispatch to write the completed implementation(s) and the next testing start", handoffReportWait, func() bool {
		var implementers []stepRecordRead
		starts := 0
		for _, step := range p.steps() {
			if step.Kind != "step" || step.StartedAt == nil {
				continue
			}
			switch step.Role {
			case string(claim.RoleImplementer):
				implementers = append(implementers, step)
			case string(claim.RoleTester):
				starts++
			}
		}
		if len(implementers) > len(want) || starts > testers {
			t.Fatalf("Dispatch projects %d implementation and %d testing starts; want %d and %d", len(implementers), starts, len(want), testers)
		}
		return len(implementers) == len(want) && starts == testers && !slices.ContainsFunc(implementers, func(run stepRecordRead) bool {
			return !slices.Contains(want, run.ID) || run.EndedAt == nil || run.Result != "passed"
		})
	})
}

type handoffReportReceipt struct {
	ID             string `json:"id"`
	Issue          string `json:"issue"`
	Run            string `json:"run"`
	Launch         int    `json:"launch"`
	Session        string `json:"session"`
	Summary        string `json:"summary"`
	Commit         string `json:"commit"`
	Body           string `json:"body"`
	HandoffID      string `json:"handoff_id"`
	HandoffVersion int    `json:"handoff_version"`
	Status         string `json:"status"`
	Reason         string `json:"reason"`
}

func (p *handoffReportLive) readReceipt(run string) (int, []byte) {
	t := p.rig.t
	t.Helper()
	path := "/api/v2/issues/" + p.key + "/runs/" + run + "/report"
	status, body, err := dispatchExchange(p.receiptClient, p.rig.scratch.base, http.MethodGet, path, nil, func(r *http.Request) {
		r.Header.Set("Authorization", "DPoP "+p.receiptToken)
	})
	if err != nil {
		t.Fatal(err)
	}
	return status, body
}

func (p *handoffReportLive) requireReceipt(run, session string, launch int, summary, standing string) handoffReportReceipt {
	t := p.rig.t
	t.Helper()
	status, body := p.readReceipt(run)
	var got handoffReportReceipt
	if standing == "applied" {
		p.rig.await("Dispatch to mark the report applied", handoffReportWait, func() bool {
			status, body = p.readReceipt(run)
			return status == http.StatusOK && json.Unmarshal(body, &got) == nil && got.Status == standing
		})
	}
	if status != http.StatusOK {
		t.Fatalf("Dispatch GET report for %s = %d %s, want 200", run, status, body)
	}
	if err := json.Unmarshal(body, &got); err != nil || got.ID == "" || got.Issue != p.key || got.Run != run || got.Launch != launch || got.Session != session ||
		got.Summary != summary || got.Commit != p.head || got.Body != p.report("implement") || got.HandoffID == "" || got.HandoffVersion < 1 || got.Status != standing ||
		(got.Reason != "") != (standing == "returned") {
		t.Fatalf("Dispatch GET report for %s = %s (%v), want %s at launch %d for session %s with its exact completion facts", run, body, err, standing, launch, session)
	}
	writeProofFile(t, filepath.Join(p.rig.evidence, "report-"+got.ID+"-"+standing+".json"), string(body))
	t.Logf("Dispatch GET report: %s receipt %s, issue %s, run %s, launch %d, session %s, commit %s", got.Status, got.ID, got.Issue, got.Run, got.Launch, got.Session, got.Commit)
	return got
}

func (p *handoffReportLive) assertApplied(receipt handoffReportReceipt) {
	p.rig.t.Helper()
	receipt.Status = "applied"
	if got := p.requireReceipt(receipt.Run, receipt.Session, receipt.Launch, receipt.Summary, "applied"); got != receipt {
		p.rig.t.Fatalf("applied receipt = %+v, want the accepted receipt with only its status changed: %+v", got, receipt)
	}
}

func (p *handoffReportLive) assertOneAcceptance(receipt handoffReportReceipt) {
	t := p.rig.t
	t.Helper()
	handoffs := p.dispatch.handoffs(p.key)
	accepted := 0
	for _, event := range postEvents(t, p.rig.scratch.base, p.rig.scratch.token, p.key) {
		if event.Type == "workflow.report.accepted" {
			accepted++
		}
	}
	if p.reportWrites.Load() != 1 || p.legacyWrites.Load() != 0 || p.offlineReads.Load() != 0 || accepted != 1 ||
		len(handoffs) != 1 || handoffs[0].ID != receipt.HandoffID || handoffs[0].Version != 1 || receipt.HandoffVersion != 1 {
		t.Fatalf("one bound call left %d report requests, %d legacy completions, %d offline record reads, %d accepted events and %d handoffs; want one, zero, zero, one and one matching %s version 1",
			p.reportWrites.Load(), p.legacyWrites.Load(), p.offlineReads.Load(), accepted, len(handoffs), receipt.HandoffID)
	}
}
