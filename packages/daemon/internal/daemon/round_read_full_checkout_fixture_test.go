//go:build e2e

// The fixture of the full-checkout round-read live proof (round_read_full_checkout_live_test.go
// holds the proof): the run's git origin and the checkout it serves, the daemon's configuration,
// the issue's seed and the daemon's boot, and the model stand-in that holds the implementer's turn.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func newFullCheckoutRun(t *testing.T) *fullCheckoutRun {
	t.Helper()
	f := &fullCheckoutRun{t: t, host: os.Getenv("LEGION_E2E_STREAM_HOST"), image: os.Getenv("LEGION_E2E_IMAGE"),
		kubeconfig: os.Getenv("LEGION_E2E_KUBECONFIG"), kubeContext: os.Getenv("LEGION_E2E_KUBE_CONTEXT")}
	for name, value := range map[string]string{"LEGION_E2E_STREAM_HOST": f.host, "LEGION_E2E_IMAGE": f.image,
		"LEGION_E2E_KUBECONFIG": f.kubeconfig, "LEGION_E2E_KUBE_CONTEXT": f.kubeContext} {
		if value == "" {
			t.Fatalf("%s is required by %s", name, fullCheckoutScript)
		}
	}
	if !strings.HasPrefix(f.kubeContext, "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>): the proof makes and deletes Sandboxes", f.kubeContext)
	}
	f.r = startFirstMessageRig(t, fullCheckoutScript, "Full-checkout round-read proof", nil)
	r := f.r
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": fullCheckoutRepository.String()}, nil)
	f.issue = firstMessageIssue(t, r, "Full-checkout round-read proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+f.issue,
		map[string]any{"status": workflow.PhaseStatus(phase.Implementing), "labels": []string{"legion"}}, nil)
	f.implementer = r.token(f.issue, claim.RoleImplementer)
	f.report = fullCheckoutReport{Project: r.cfg.Project, Issue: f.issue, Implementer: string(f.implementer), Image: f.image,
		LargeBudgetSeconds: int(fullCheckoutLargeBudget.Seconds()), NotClaimed: fullCheckoutNotClaimed}
	fmt.Printf("   project %s, issue %s, implementer %s; image %s; services at %s; evidence %s\n",
		r.cfg.Project, f.issue, f.implementer, f.image, f.host, r.evidence)
	return f
}

// serveOrigin starts the run's git origin, imports the checkout as one commit on its default
// branch, reads its counts back from git and points the issue's branch at it.
func (f *fullCheckoutRun) serveOrigin(s *fullCheckoutStep) {
	f.origin = serveUpgradeOrigin(f.t, f.t.TempDir(), f.r.evidence, f.host, f.host, fullCheckoutRepository)
	started := time.Now()
	f.importTree(s)
	head := f.origin.head(f.origin.branch)
	files, folders, size := f.census(s, head)
	if files != fullCheckoutFiles || folders != fullCheckoutFolders || size != fullCheckoutBytes {
		s.fail("origin's %s at %s holds %d files in %d folders, %d bytes, where %d files in %d folders, %d bytes are wanted",
			f.origin.branch, head, files, folders, size, fullCheckoutFiles, fullCheckoutFolders, fullCheckoutBytes)
	}
	branch := claim.IssueBranch(f.issue)
	f.origin.setBranch(branch, head)
	if got := f.origin.head(branch); got != head {
		s.fail("origin's %s is at %q after it was pointed at %s", branch, got, head)
	}
	var err error
	if f.gitCA, err = os.ReadFile(f.origin.caFile); err != nil {
		s.fail("read the origin's CA: %v", err)
	}
	f.report.Origin = fullCheckoutOrigin{Base: f.origin.base, Head: head, Files: files, Folders: folders, Bytes: size}
	s.note("origin %s: %s and %s at %s, %d regular files in %d folders, %d bytes (git ls-tree -r -l), made in %s",
		f.origin.base, f.origin.branch, branch, head, files, folders, size, time.Since(started).Round(time.Second))
}

// importTree writes the checkout's one commit onto origin's default branch with git fast-import,
// fed through a pipe so no stream of the whole tree lands on disk: each file is
// project-<folder>/entry-<n>.txt, of 512, 2048 or 8192 bytes of ordinary text.
func (f *fullCheckoutRun) importTree(s *fullCheckoutStep) {
	o := f.origin
	parent := o.head(o.branch)
	cmd := exec.Command(o.git, "--git-dir="+o.bare, "fast-import", "--quiet", "--done")
	cmd.Env = append(os.Environ(), "HOME="+o.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	stdin, err := cmd.StdinPipe()
	if err != nil {
		s.fail("open git fast-import's input: %v", err)
	}
	if err := cmd.Start(); err != nil {
		s.fail("start git fast-import: %v", err)
	}
	in := bufio.NewWriterSize(stdin, 1<<20)
	// A buffered writer keeps its first error and reports it at Flush.
	const message = "The full-checkout round-read proof's tree\n"
	fmt.Fprintf(in, "commit refs/heads/%s\ncommitter Round read proof <round-read-proof@example.invalid> %d +0000\ndata %d\n%s\nfrom %s\ndeleteall\n",
		o.branch, time.Now().Unix(), len(message), message, parent)
	padding := strings.Repeat("A generated entry carries ordinary text. This fixture has no production data.\n", 128)
	for n := range fullCheckoutFiles {
		folder := n % fullCheckoutFolders
		header := fmt.Sprintf("Project %04d, entry %06d\n", folder, n)
		size := 512
		switch n % 16 {
		case 12, 13, 14:
			size = 2048
		case 15:
			size = 8192
		}
		fmt.Fprintf(in, "M 100644 inline project-%04d/entry-%06d.txt\ndata %d\n%s%s\n\n", folder, n, size, header, padding[:size-len(header)-1])
	}
	fmt.Fprint(in, "\ndone\n")
	flushed := in.Flush()
	closed := stdin.Close()
	if err := cmd.Wait(); err != nil || flushed != nil || closed != nil {
		s.fail("git fast-import into origin: %v (write %v, close %v): %s", err, flushed, closed, output.String())
	}
}

// census counts the regular files, the top-level folders that hold them and their bytes in the
// tree of commit, failing on any entry that is not a regular file one folder deep.
func (f *fullCheckoutRun) census(s *fullCheckoutStep, commit string) (files, folders int, size int64) {
	out, err := f.origin.gitBytes("ls-tree", "-r", "-l", "--end-of-options", commit)
	if err != nil {
		s.fail("git ls-tree -r -l %s: %v", commit, err)
	}
	seen := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		meta, path, cut := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		fields := strings.Fields(meta)
		folder, name, _ := strings.Cut(path, "/")
		if !cut || folder == "" || name == "" || strings.Count(path, "/") != 1 || len(fields) != 4 || fields[0] != "100644" || fields[1] != "blob" {
			s.fail("git ls-tree -r -l %s listed %q, which is no regular file one folder deep", commit, line)
		}
		n, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			s.fail("git ls-tree -r -l %s gave no size in %q", commit, line)
		}
		files++
		size += n
		seen[folder] = true
	}
	return files, len(seen), size
}

// bootLargeBudget configures the daemon for the run, seeds the issue and boots the daemon with
// slow_command_timeout_seconds at an hour (fullCheckoutLargeBudget).
func (f *fullCheckoutRun) bootLargeBudget(s *fullCheckoutStep) {
	t, r := f.t, f.r
	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, f.host, f.image, f.kubeconfig, f.kubeContext,
		issuePodStartLiveResources+fullCheckoutIdleReleaseOff+kindBrokerMembers(t, kindBrokerFromEnv(t), map[string]any{}))
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		s.fail("load the kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	if minutes := r.cfg.Runtime.Kubernetes.IdleRelease.IdleMinutes; minutes != 0 {
		s.fail("the idle release waits %d minutes, where the run switches it off", minutes)
	}
	r.cfg.DaemonURL = podURLForward(t, f.host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, f.host, r.front.url)
	// Under kubernetes no launch carries a Dispatch token, so the panes' bearer file has no reader,
	// and the loader refuses it.
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = podURLForward(t, f.host, r.scratch.base), true, ""
	// The daemon signs each Dispatch request for the forward's origin, which Dispatch refuses unless
	// DISPATCH_PROOF_ORIGINS names it.
	r.scratch.acceptProofsAt(r.cfg.DispatchURL)
	r.cfg.NatsURLs = []string{podURLForward(t, f.host, r.nats.url)}
	storeURL, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		s.fail("parse the test store URL: %v", err)
	}
	sessionDSN, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(storeURL.Path, "/"))
	if err != nil {
		s.fail("derive the plain session database URL: %v", err)
	}
	if f.rc, err = kubeClient(*r.cfg.Runtime.Kubernetes); err != nil {
		s.fail("the cluster's client: %v", err)
	}
	if f.kube, err = kubernetes.NewForConfig(f.rc); err != nil {
		s.fail("the cluster's client: %v", err)
	}
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		s.fail("the providers Secret: %v", err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, f.host, sessionDSN))
	if _, err := f.kube.CoreV1().Secrets(secret.Namespace).Create(testwait.Context(t), secret, metav1.CreateOptions{}); err != nil {
		s.fail("create the session Secret: %v", err)
	}
	t.Cleanup(func() {
		_ = f.kube.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	f.model = serveFullCheckoutModel(t)
	f.configurePod()
	f.leakAPI = serveLiveLeakCheck(t)
	f.tokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	r.cfg.GitOrigin = workspace.GitOrigin{Base: f.origin.base, CAFile: f.origin.caFile}
	r.cfg.SlowCommandTimeout, r.cfg.PodUpdateGrace, r.cfg.WorkerBootTimeout = fullCheckoutLargeBudget, fullCheckoutGrace, fullCheckoutBootTimeout
	f.seed(s)
	r.githubAPI = f.origin.serveGitHub(r.evidence)
	f.streamSocket, f.streamPort = heldSocket(t)
	r.cfg.WorkerStreamPort = f.streamPort
	f.streamURL = "tcp://" + podTCPForward(t, f.host, net.JoinHostPort("127.0.0.1", strconv.Itoa(f.streamPort)))
	f.roleEnter = f.roleEnterProgram(s)
	r.d = startDaemonLoggingFor(t, t, r.cfg, f.overrides(), slog.New(r.daemon))
	s.note("the daemon serves with slow_command_timeout_seconds %d, pod_update_grace_minutes %s, a sweep every %s and the idle release off; its worker stream is held at 127.0.0.1:%d and told to pods as %s",
		int(r.cfg.SlowCommandTimeout.Seconds()), r.cfg.PodUpdateGrace, fullCheckoutSweep, f.streamPort, f.streamURL)
}

// configurePod points the pods' Oh My Pi at the run's model stand-in (configureFirstMessagePodModel)
// and mounts a read-only empty directory over the image's watchman directory, so the pod's watchman
// cannot serve.
func (f *fullCheckoutRun) configurePod() {
	configureFirstMessagePodModel(f.t, f.r, f.kube, f.host, f.model.url)
	pod := &f.r.cfg.Runtime.Kubernetes.Pod
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: "round-read-no-watchman", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	pod.VolumeMounts = append(pod.VolumeMounts, corev1.VolumeMount{Name: "round-read-no-watchman", MountPath: launcher.WatchmanDir, ReadOnly: true})
}

// seed records the issue as the daemon's start path leaves it, in one transaction whose commit
// runs its hooks (seedTransact), as the automatic-upgrade proof's seed does: a root of its own tree
// in implementing on the origin's repository, holding a slot, its owner's plan in force at version
// 1 (plan: task a running at its first step, the implementer's, before its tester, and task b
// waiting on a), task a on the issue's own branch, and its implementer started on a's step.
func (f *fullCheckoutRun) seed(s *fullCheckoutStep) {
	r := f.r
	ctx := context.Background()
	engine := workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	issue := record.Issue{
		Key: f.issue, Repo: fullCheckoutRepository.String(), DefaultBranch: f.origin.branch, GitHubRepo: fullCheckoutRepository.String(),
		Tree: f.issue, Project: r.cfg.Project, Title: f.taskTitle(), Phase: phase.Implementing, Generation: 1,
		Status: workflow.PhaseStatus(phase.Implementing), DispatchStatus: workflow.PhaseStatus(phase.Implementing), Rank: "A",
		LastDispatchSeq: 1, HandedOver: true,
	}
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
			return err
		}
		if err := r.admit(ctx, tx, f.issue); err != nil {
			return err
		}
		architect, err := claim.NewToken(r.project, f.issue, claim.RoleArchitect)
		if err != nil {
			return err
		}
		given := f.plan(1)
		version := record.PlanVersion{Issue: f.issue, Generation: issue.Generation, Version: given.Version, ArtifactID: given.ArtifactID,
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range given.Tasks {
			version.Added = append(version.Added, task.ID)
			row := record.PlanTask{Issue: f.issue, Generation: issue.Generation, Task: task.ID, PlanVersion: given.Version, BlockText: task.Text,
				Needs: task.Needs, State: record.TaskWaiting}
			if len(task.Needs) == 0 {
				row.State, row.Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			}
			tasks = append(tasks, row)
			for i, step := range task.Steps {
				steps = append(steps, record.PlanStep{Issue: f.issue, Generation: issue.Generation, Task: task.ID, Position: i + 1, Role: step.Role,
					Type: record.BuiltinDeployment.Roles[step.Role].Type, Agent: claim.RoleAgentName(claim.Role(step.Role))})
			}
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored, err := r.records.Plan(ctx, tx, f.issue, issue.Generation)
		if err != nil {
			return err
		}
		running, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan of %s at generation %d holds no task a", f.issue, issue.Generation)
		}
		if _, err := r.records.AssignTaskBranch(ctx, tx, running.ID); err != nil {
			return err
		}
		seeded, err := seedIssueAt(ctx, tx, r.records, issue, phase.Implementing)
		if err != nil {
			return err
		}
		return startRoles(ctx, tx, r.records, engine, seeded, []claim.Role{claim.RoleImplementer})
	}); err != nil {
		s.fail("seed the issue through the daemon's start path: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, f.issue, treelifecycle.AuthorityWorkflow); err != nil {
		s.fail("open the lifecycle of %s: %v", f.issue, err)
	}
	f.generation = issue.Generation
	s.note("seeded %s in implementing on %s, plan version 1 (task a: the implementer, then the tester; task b, waiting on a: the reviewer), its implementer %s started",
		f.issue, fullCheckoutRepository, f.implementer)
}

// taskTitle is the issue's title, which is also the text of its plan's task a.
func (f *fullCheckoutRun) taskTitle() string { return "full-checkout round-read proof: " + f.issue }

// plan is the owner's plan at version, as automatic_upgrade_live_test.go's upgradePlan gives it:
// task a, the implementer and then the tester, and task b, which needs a. Version 1 gives b a step
// of the reviewer; every later version gives b a step of the implementer's role under a key of its
// own, whose agent the workflow names implementer-2, since a's agent holds the role's own name,
// and then the reviewer.
//
// Each task that implements carries a step after its implementer that attests its work, since a
// release that holds every implementation task to such a step refuses a version where one has none
// (plan's unattestedTasks), and every release takes these. The tester and the reviewer leave the
// slot the round opens over as it was: each keeps its role's own name, which the pod was built
// with, so implementer-2 stays the one slot the pod lacks. b attests with the reviewer, not the
// tester, because a's tester holds the name tester, and a second tester would be tester-2, a second
// slot the pod lacks.
func (f *fullCheckoutRun) plan(version int) planmodel.Plan {
	followUp := []planmodel.Step{{Role: string(claim.RoleReviewer)}}
	if version > 1 {
		followUp = []planmodel.Step{{Role: string(claim.RoleImplementer), Key: "followup"}, {Role: string(claim.RoleReviewer)}}
	}
	return planmodel.Plan{ArtifactID: upgradePlanDocument, Version: version, Tasks: []planmodel.Task{
		{ID: "a", Text: f.taskTitle(), Steps: []planmodel.Step{{Role: string(claim.RoleImplementer)}, {Role: string(claim.RoleTester)}}},
		{ID: "b", Text: "full-checkout round-read proof: the work after " + f.issue, Needs: []string{"a"}, Steps: followUp},
	}}
}

// overrides is one boot of the daemon: the rig's API listener on its held socket, the worker
// stream on the run's held socket, the Sandbox runtime built from the daemon's configuration as the
// first-message pod proof builds it, which reads the daemon's own store, every pod told the one
// stream relay and the run's git origin, and the run's sweep. Both boots take it, so a pod launched
// under the first is handed the same addresses by the second.
func (f *fullCheckoutRun) overrides() overrides {
	r := f.r
	o := r.overrides()
	o.workflowTokens = f.tokens
	o.streamListen = heldSocketListen(f.streamSocket, f.streamPort)
	o.orphanSweep = fullCheckoutSweep
	o.runtime = func(ctx context.Context, listener *stream.Listener, _ string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, f.rc, listener, f.leakAPI, slog.New(r.daemon), fullCheckoutRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.ProjectReleaseHolds = held
				opts.StreamURL = f.streamURL
				opts.GitBaseURL, opts.GitCA = f.origin.base, f.gitCA
			})
		return rt, err
	}
	return o
}

// fullCheckoutModel is the pods' model: it holds each turn of the task open, writing the answer's
// start at once and a ping every fullCheckoutPing, as a long model answer does, until the run lets
// it go at its end or the turn's request ends. Oh My Pi's own requests it answers at once and does
// not count: the plugin's side question, and the upkeep that offers no tools (a skill's routing
// hint, a label). So the implementer stays in its first turn from its start to the end of the run,
// and the stand-in counts the turns it was asked for, which a second task's send would add to. It
// reads no word of a prompt.
type fullCheckoutModel struct {
	url      string
	released chan struct{}

	mu      sync.Mutex
	turns   int
	holding int
}

// serveFullCheckoutModel starts the stand-in on loopback; the pods reach it through a relay. The
// run lets every held turn go before the server closes, since a close waits for every request.
func serveFullCheckoutModel(t *testing.T) *fullCheckoutModel {
	t.Helper()
	m := &fullCheckoutModel{released: make(chan struct{})}
	server := httptest.NewServer(m)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(m.released) })
	m.url = server.URL
	return m
}

func (m *fullCheckoutModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	var turn struct {
		Tools []json.RawMessage `json:"tools"`
	}
	// A turn of the session offers the session's tools. A request that offers none is Oh My Pi's own
	// upkeep (a skill's routing hint, a label), as step_models_live_test.go reads it.
	if isSideQuestion(string(body)) || json.Unmarshal(body, &turn) != nil || len(turn.Tools) == 0 {
		streamAnthropicText(w, rigModelProvider, "PROCEEDING")
		return
	}
	m.mu.Lock()
	m.turns++
	m.holding++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.holding--
		m.mu.Unlock()
	}()
	stream := anthropicHead(w, rigModelProvider+standinModelID)
	ticker := time.NewTicker(fullCheckoutPing)
	defer ticker.Stop()
	for {
		select {
		case <-m.released:
			anthropicTail(stream, "end_turn", anthropicText("The held turn ends here."))
			return
		case <-req.Context().Done():
			return
		case <-ticker.C:
			stream.Ping()
		}
	}
}

// turnsTaken is how many turns the stand-in was asked for.
func (m *fullCheckoutModel) turnsTaken() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.turns
}

// holdingTurns is how many turns the stand-in holds open now.
func (m *fullCheckoutModel) holdingTurns() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.holding
}

// fullCheckoutWarmupEnds are the words of each line the implementer's CodeGraph warm-up ends on
// (workspace's warmCodegraphIndexOn): built, capped, timed out, killed, failed, skipped, not run,
// its build left unrecorded, no repair made, or its process ended first.
var fullCheckoutWarmupEnds = []string{"built the index", "ended at its memory cap", "timed out after", "was ended by", "failed for",
	"skipped", "could not run", "could not record its build:", "makes no repair", "ended with its process before"}

// codegraphWarmupEnded waits for the end of the CodeGraph warm-up the implementer's shim runs over
// the workspace in the background at its start, which reads the whole tree for up to 30 minutes:
// run beside the probes and not beside the round's read, it would make the probes slower than the
// read. The launcher's log carries the warm-up's lines behind the role's name, and the warm-up
// writes its last line before it lets its lease under the index go, so each poll reads both: an end
// line of this role's warm-up of this workspace, and no lease. The origin's tree holds no
// `.codegraph/`, so the warm-up of a fresh workspace takes its `init` path, every end of which
// writes a line; the ends that write none need an index the workspace already holds.
func (f *fullCheckoutRun) codegraphWarmupEnded(s *fullCheckoutStep) {
	prefix := string(claim.RoleImplementer) + ": [legion] codegraph"
	ended := s.await(fullCheckoutWarmupWait, "the end of the implementer's CodeGraph warm-up over "+f.report.Workspace+", its lease gone", func() (bool, string) {
		logged, err := f.kube.CoreV1().Pods(f.pod.Namespace).GetLogs(f.pod.Name, &corev1.PodLogOptions{Container: runtime.IssuePodContainer}).DoRaw(testwait.Context(f.t))
		if err != nil {
			s.fail("read the launcher's log of pod %s: %v", f.pod.Name, err)
		}
		last, end := "", ""
		for line := range strings.Lines(string(logged)) {
			line = strings.TrimSpace(line)
			// The warm-up names its workspace followed by a space or a colon.
			ws := " " + f.report.Workspace
			if !strings.HasPrefix(line, prefix) || (!strings.Contains(line, ws+" ") && !strings.Contains(line, ws+":")) {
				continue
			}
			last = line
			if slices.ContainsFunc(fullCheckoutWarmupEnds, func(word string) bool { return strings.Contains(line, word) }) {
				end = line
			}
		}
		if end == "" {
			return false, fmt.Sprintf("no end line; the last warm-up line: %q", last)
		}
		if lease := f.codegraphLease(s); lease != "absent" {
			return false, fmt.Sprintf("the end line %q, and the lease is %s", end, lease)
		}
		return true, end
	})
	f.report.CodegraphWarmup = ended
	s.note("the implementer's CodeGraph warm-up ended, its lease gone: %q", ended)
}

// codegraphLease is whether a CodeGraph warm-up's lease is in the workspace's index, as the shim
// sees it: "present" or "absent".
func (f *fullCheckoutRun) codegraphLease(s *fullCheckoutStep) string {
	lease := f.report.Workspace + "/.codegraph/legion-warm.lock"
	there, err := f.asShim("sh", "-c", `if [ -e "$1" ] || [ -L "$1" ]; then echo present; else echo absent; fi`, "lease", lease)
	if err != nil || (there != "present" && there != "absent") {
		s.fail("read the CodeGraph warm-up's lease %s as the shim sees it: %q (%v)", lease, there, err)
	}
	return there
}

// codegraphLeaseGone fails the step where a CodeGraph warm-up holds its lease in the workspace's
// index again.
func (f *fullCheckoutRun) codegraphLeaseGone(s *fullCheckoutStep) {
	if lease := f.codegraphLease(s); lease != "absent" {
		s.fail("the CodeGraph warm-up's lease in %s/.codegraph is %s, where no warm-up runs", f.report.Workspace, lease)
	}
}
