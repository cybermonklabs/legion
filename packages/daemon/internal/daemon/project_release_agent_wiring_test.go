package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAReleaseAsksAnIdleLauncherRunAgentToPushBeforeItDeletesItsPod(t *testing.T) {
	t.Parallel()
	r := newAgentPodRig(t)
	r.launcher.setUnpushed(1)
	r.onAsk = func() { r.launcher.setUnpushed(0) }

	line := r.release(t)
	r.requireAskedBeforeTheDelete(t, line)
	if line.Outcome != api.ReleaseDeletedClean || line.Commits == nil || *line.Commits != 0 {
		t.Fatalf("the released pod = %s, want %s with no unpushed commit after the agent pushed on the ask", saidOf(line), api.ReleaseDeletedClean)
	}
}

func TestAReleaseCountsTheCommitsALauncherRunAgentDidNotPush(t *testing.T) {
	t.Parallel()
	r := newAgentPodRig(t)
	r.launcher.setUnpushed(2)

	line := r.release(t)
	r.requireAskedBeforeTheDelete(t, line)
	if line.Outcome != api.ReleaseDeletedLost || line.Commits == nil || *line.Commits != 2 {
		t.Fatalf("the released pod = %s, want %s with its 2 unpushed commits counted", saidOf(line), api.ReleaseDeletedLost)
	}
}

func TestAReleaseReadsALauncherRunAgentsPodAgainAfterItsStopWhenItsLauncherRefused(t *testing.T) {
	t.Parallel()
	r := newAgentPodRig(t)
	r.launcher.setUnpushed(1)
	r.launcher.refuseReadsUntilTheStop("the workspace is locked")

	line := r.release(t)
	r.requireAskedBeforeTheDelete(t, line)
	if line.Outcome != api.ReleaseDeletedLost || line.Commits == nil || *line.Commits != 1 {
		t.Fatalf("the released pod = %s, want %s with the commit its launcher counted after the stop", saidOf(line), api.ReleaseDeletedLost)
	}
}

func TestAReleaseCountsTheCommitsOfALauncherRunAgentThatDiedAfterItWasAsked(t *testing.T) {
	t.Parallel()
	r := newAgentPodRig(t)
	r.launcher.setUnpushed(1)
	r.onAsk = func() {
		if err := r.launcher.write.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: r.generation}}); err != nil {
			t.Error(err)
		}
		testwait.Eventually(t, "the daemon to hear from the launcher that its agent died", func() bool { return !r.agentConnected() })
	}

	line := r.release(t)
	if at := r.sandboxAtTheAsk(); at != "Running" || len(line.Asked) != 1 {
		t.Fatalf("the released pod = %s, asked %+v while its Sandbox was %q; want its agent asked while the Sandbox runs", saidOf(line), line.Asked, at)
	}
	if line.Outcome != api.ReleaseDeletedLost || line.Commits == nil || *line.Commits != 1 {
		t.Fatalf("the released pod = %s, want %s with the commit its launcher still counts", saidOf(line), api.ReleaseDeletedLost)
	}
}

func TestADryReleaseNamesTheLauncherRunAgentItWouldAsk(t *testing.T) {
	t.Parallel()
	r := newAgentPodRig(t)
	r.launcher.setUnpushed(1)

	view, _, err := r.releaser.Start(t.Context(), time.Minute, true)
	if err != nil {
		t.Fatal(err)
	}
	line := onlyLine(t, view)
	if line.Outcome != api.ReleaseDeletedLost || line.Commits == nil || *line.Commits != 1 {
		t.Fatalf("the dry run's pod = %s, want %s with its unpushed commit counted", saidOf(line), api.ReleaseDeletedLost)
	}
	if len(line.Asked) != 1 || line.Asked[0].Token != r.token {
		t.Fatalf("the dry run would ask %+v, want %s, as a release does", line.Asked, r.token)
	}
	if mode := r.cluster.mode(r.pod); mode != "Running" {
		t.Fatalf("the dry run left the Sandbox %s, want it running", mode)
	}
}

func TestADryReleaseNamesTheLauncherRunAgentWhoseLauncherRefusesTheRead(t *testing.T) {
	t.Parallel()
	r := newAgentPodRig(t)
	r.launcher.refuseReadsUntilTheStop("the workspace is locked")

	view, _, err := r.releaser.Start(t.Context(), time.Minute, true)
	if err != nil {
		t.Fatal(err)
	}
	line := onlyLine(t, view)
	if line.Outcome != api.ReleaseDeletedUnread || !strings.Contains(line.Reason, "the workspace is locked") {
		t.Fatalf("the dry run's pod = %s, want %s with its launcher's refusal", saidOf(line), api.ReleaseDeletedUnread)
	}
	if len(line.Asked) != 1 || line.Asked[0].Token != r.token {
		t.Fatalf("the dry run would ask %+v, want %s: nobody knows what its workspace holds", line.Asked, r.token)
	}
}

func TestAReleaseDoesNotAskAnIdleLauncherRunAgentWithNothingUnpushed(t *testing.T) {
	t.Parallel()
	r := newAgentPodRig(t)

	line := r.release(t)
	if len(line.Asked) != 0 || r.sandboxAtTheAsk() != "" {
		t.Fatalf("the release asked %+v, want nobody: the agent is idle and its launcher counted nothing", line.Asked)
	}
	if line.Outcome != api.ReleaseDeletedClean || line.Commits == nil || *line.Commits != 0 {
		t.Fatalf("the released pod = %s, want %s with 0 commits counted", saidOf(line), api.ReleaseDeletedClean)
	}
}

type agentPodRig struct {
	token      claim.Token
	pod        string
	generation uint64
	cluster    *issueSandboxAPI
	launcher   *agentPodLauncher
	releaser   *projectReleaser
	onAsk      func()

	agentConnected func() bool

	mu         sync.Mutex
	askedWhile string
}

const (
	agentPodSession  = "ses-agent-pod"
	agentPodLaunchBy = "agent-pod-launcher"
)

func newAgentPodRig(t *testing.T) *agentPodRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := &agentPodRig{token: mustClaimToken(t, custodyTestIssue, claim.RoleImplementer), pod: "legion-legion-legion-209",
		generation: 3, onAsk: func() {}}
	r.cluster = agentPodCluster(t, r.pod)
	podUID := r.cluster.podUIDOf(r.pod)
	r.recordRunningAgent(t, st, podUID)

	cfg := config.Config{Project: "LEGION", StateDir: shortTempDir(t), Bind: "127.0.0.1",
		Runtime: config.Runtime{Name: "kubernetes"}, ACPRoles: []claim.Role{claim.RoleImplementer},
		WorkerBackends:   map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude},
		WorkerRPCTimeout: 5 * time.Second, WorkerStopTimeout: 10 * time.Second, WorkerBootTimeout: 10 * time.Second,
		ProbeInterval: time.Hour, SlowCommandTimeout: time.Minute, PodUpdateGrace: 20 * time.Second,
		WorkerBootRegistrationDeadlineIntervals: 3, LaunchFailureLimit: 3, PromptFailureLimit: 3, PromptRetireLimit: 3}
	mark := &projectRelease{}
	p := plan{project: "legion", clock: stillClock{}, release: mark, repositories: newRepositories("legion", ghrepo.Renames{}),
		releaseTiming: projectReleaseTiming{poll: 10 * time.Millisecond}, orphanSweep: time.Hour}
	p.enqueue = func(_ context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
		for _, payload := range payloads {
			ask, ok := payload.(record.UpdateAsk)
			if !ok {
				continue
			}
			go r.answer(t, ask)
		}
		return true, nil
	}
	if err := prepareSandbox(cfg, overrides{}, sandboxReads{client: sandboxRESTConfig(r.cluster.serve(t)),
		opts: issueSandboxOptions(t, st, quietLogger())}, &p); err != nil {
		t.Fatal(err)
	}
	claims := liveClaimsOf(t, st, p.project)
	if err := prepareAgentRuns(ctx, cfg, &p, st, claims, quietLogger()); err != nil {
		t.Fatal(err)
	}
	s, err := openSupervision(ctx, cfg, quietLogger(), p, st, claims, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.stop)
	r.launcher = connectAgentPodLauncher(t, s.stream.Addr(), r.pod, podUID, r.generation)
	if err := s.start(ctx, nil); err != nil {
		t.Fatal(err)
	}
	m, ok := s.supervisor.Machine(r.token)
	if !ok {
		t.Fatalf("the boot restored no machine of %s", r.token)
	}
	testwait.Eventually(t, "the restored agent idle in its pod with its launcher connected", func() bool {
		obs, err := s.runtime.Probe(ctx, *m.View().Locator)
		return err == nil && obs.Kind == runtime.Alive && m.View().State == supervise.StateReady
	})
	r.agentConnected = func() bool {
		_, connected := s.runtime.(taskway.Launcher).AgentConnection(r.token, podUID, r.generation)
		return connected
	}
	if !r.agentConnected() {
		t.Fatal("the runtime names no connection of the agent, so a test could not see it go")
	}
	r.releaser = newProjectReleaser(s, st, &workflowRuntime{bootStore: st, projectID: "legion", dispatchProject: "LEGION",
		outbox: &outbox{pool: st.Pool(), supervisor: s.supervisor, records: record.NewStore(), dispatchProject: "LEGION"}})
	return r
}

func agentPodCluster(t *testing.T, name string) *issueSandboxAPI {
	t.Helper()
	object := keptIssueSandbox(name, "agent-sandbox", custodyTestIssue, custodyTestIssue, "Running")
	template := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	template["metadata"] = map[string]any{"labels": map[string]any{"legion.dev/project": "legion"}}
	template["spec"].(map[string]any)["containers"] = []any{map[string]any{"name": runtime.IssuePodContainer, "image": "fixture",
		"command": []string{"legion", "launcher", "--role", string(claim.RoleImplementer)}}}
	cluster := newIssueSandboxAPI(object)
	cluster.mu.Lock()
	pod := cluster.createPodLocked(name, object)
	secret := name + "-" + string(claim.RoleImplementer) + "-boot"
	cluster.putLocked("secrets", secret, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": secret, "namespace": sandboxNamespace,
			"annotations":     map[string]any{"legion.dev/issue": custodyTestIssue, launcherPodUID: pod},
			"ownerReferences": []any{map[string]any{"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": "agent-sandbox"}}},
		"data": map[string]any{"LAUNCHER_TOKEN": []byte(agentPodLaunchBy)},
	})
	cluster.mu.Unlock()
	cluster.run(t)
	return cluster
}

func (r *agentPodRig) recordRunningAgent(t *testing.T, st *store.Store, podUID string) {
	t.Helper()
	ctx := t.Context()
	life, err := st.OpenTreeLifecycle(ctx, "legion", custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	loc := &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: r.token, Incarnation: runtime.SandboxIncarnation(podUID, r.generation),
		Sandbox: &runtime.SandboxLocator{Namespace: sandboxNamespace, Name: r.pod, PodUID: podUID, Container: runtime.IssuePodContainer, Generation: r.generation}}
	_, claimErr := st.PutClaim(ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: custodyTestIssue, TreeEpoch: life.Epoch,
		Issue: custodyTestIssue, Role: claim.RoleImplementer, Session: agentPodSession, Generation: r.generation, State: supervise.StateReady, Locator: loc})
	runErr := st.RecordTaskwayRun(ctx, store.TaskwayRun{Claim: r.token, Generation: r.generation}, at)
	_, activityErr := st.PutClaimActivity(ctx, r.token, r.generation, claim.SessionActivity{At: at})
	if err := errors.Join(claimErr, runErr, activityErr); err != nil {
		t.Fatal(err)
	}
}

func (r *agentPodRig) answer(t *testing.T, ask record.UpdateAsk) {
	r.mu.Lock()
	r.askedWhile = r.cluster.mode(r.pod)
	r.mu.Unlock()
	r.onAsk()
	if err := r.releaser.Answer(t.Context(), r.token, agentPodSession, r.generation, ""); err != nil {
		t.Errorf("the agent's answer to the ask %q: %v", ask.Round, err)
	}
}

func (r *agentPodRig) release(t *testing.T) api.ReleasedSandbox {
	t.Helper()
	if _, started, err := r.releaser.Start(t.Context(), 20*time.Second, false); err != nil || !started {
		t.Fatalf("start the project release: started %t, %v", started, err)
	}
	var view api.ProjectReleaseResponse
	testwait.WithinPolling(t, 40*time.Second, 25*time.Millisecond, "the project release to finish", func() bool {
		var err error
		if view, _, err = r.releaser.Read(t.Context()); err != nil {
			t.Fatal(err)
		}
		return view.FinishedAt != nil
	})
	r.cluster.requireServed(t)
	line := onlyLine(t, view)
	if mode := r.cluster.mode(r.pod); mode != "deleted" {
		t.Fatalf("the release left the Sandbox %s: %s", mode, saidOf(line))
	}
	return line
}

func (r *agentPodRig) sandboxAtTheAsk() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.askedWhile
}

func (r *agentPodRig) requireAskedBeforeTheDelete(t *testing.T, line api.ReleasedSandbox) {
	t.Helper()
	at := r.sandboxAtTheAsk()
	if at != "Running" || len(line.Asked) != 1 || line.Asked[0].Token != r.token || line.Asked[0].AnsweredAt == nil {
		t.Fatalf("the released pod = %s, asked %+v while its Sandbox was %q; want its agent asked, and answering, while the Sandbox runs",
			saidOf(line), line.Asked, at)
	}
}

func onlyLine(t *testing.T, view api.ProjectReleaseResponse) api.ReleasedSandbox {
	t.Helper()
	if len(view.Result.Sandboxes) != 1 {
		t.Fatalf("the release lists %+v, want the one issue pod", view.Result.Sandboxes)
	}
	return view.Result.Sandboxes[0]
}

func saidOf(line api.ReleasedSandbox) string {
	said := []string{string(line.Outcome)}
	if line.Commits == nil {
		said = append(said, "no count of its commits")
	}
	for name, text := range map[string]string{"refusal": line.Refusal, "reason": line.Reason} {
		if text != "" {
			said = append(said, name+": "+text)
		}
	}
	slices.Sort(said[1:])
	return strings.Join(said, "; ")
}

type agentPodLauncher struct {
	generation uint64
	write      *shimwire.Writer

	mu       sync.Mutex
	unpushed []string
	refusal  string
	stopped  bool
}

func connectAgentPodLauncher(t *testing.T, address, pod, podUID string, generation uint64) *agentPodLauncher {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(address, "tcp://"))
	if err != nil {
		t.Fatal(err)
	}
	l := &agentPodLauncher{generation: generation, write: shimwire.NewWriter(conn)}
	served := make(chan struct{})
	t.Cleanup(func() {
		_ = conn.Close()
		<-served
	})
	if err := errors.Join(
		l.write.WriteFrame(shimwire.LauncherHello{Token: agentPodLaunchBy, Sandbox: pod, Role: string(claim.RoleImplementer), PodUID: podUID,
			LauncherID: "agent-pod", ReadsWorkspace: true, AgentPrograms: []string{shimwire.AgentProgramClaudeCode}}),
		l.write.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: generation, PID: 42,
			Agent: &shimwire.LauncherAgent{Session: agentPodSession, Conversation: "conversation"}}}),
	); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(served)
		read := shimwire.NewReader(conn)
		for {
			line, err := read.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("the daemon sent the launcher %s: %v", line, err)
				return
			}
			for _, answer := range l.answers(frame) {
				if err := l.write.WriteFrame(answer); err != nil {
					return
				}
			}
		}
	}()
	return l
}

func (l *agentPodLauncher) answers(frame shimwire.Frame) []shimwire.Frame {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch asked := frame.(type) {
	case shimwire.WorkspaceWork:
		answer, err := shimwire.AnswerWorkspaceWork(asked, func() (string, bool, []string, error) {
			if l.refusal != "" && !l.stopped {
				return "", false, nil, errors.New(l.refusal)
			}
			return strings.Repeat("a", 40), false, slices.Clone(l.unpushed), nil
		})
		if err != nil {
			return nil
		}
		return []shimwire.Frame{answer}
	case shimwire.LauncherStop:
		l.stopped = true
		return []shimwire.Frame{
			shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: l.generation, ScopeEnded: true}},
			shimwire.LauncherStopResult{ID: asked.ID, OK: true, ScopeEnded: true},
		}
	case shimwire.LauncherRefreshGitHub:
		return []shimwire.Frame{shimwire.LauncherRefreshGitHubResult{ID: asked.ID, OK: true}}
	case shimwire.LauncherLeakCheck:
		return []shimwire.Frame{shimwire.LauncherLeakCheckResult{ID: asked.ID, Index: asked.Index, OK: true, Installed: true}}
	}
	return nil
}

func (l *agentPodLauncher) setUnpushed(commits int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.unpushed = nil
	for i := range commits {
		l.unpushed = append(l.unpushed, fmt.Sprintf("%040x", i+1))
	}
}

func (l *agentPodLauncher) refuseReadsUntilTheStop(reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusal = reason
}
