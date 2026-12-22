//go:build e2e

package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewPrepareRepository is the review preparation proof's repository: the synthetic history of
// productionReviewHistory's shape that the run's own git server serves.
var reviewPrepareRepository = ghrepo.MustParse("review-proof/history")

const (
	reviewPrepareBranch = "main"
	reviewPrepareSeed   = 1_856_310
	// The two cases, each an issue with a pod of its own: a reviewer's role-init needs no fetch in
	// the first, and fetches the pull request's base, which main moved to after the pod made its
	// clone, in the second.
	reviewPrepareBothPresent = "both-present"
	reviewPrepareBaseMissing = "base-missing"
	// reviewPrepareExtension is how many first-parent steps main moves on the origin, in the
	// generator's shape, once the base-missing case's pod holds its clone.
	reviewPrepareExtension = 1_000
	// reviewPrepareProvision is the room the run gives both issue pods to provision from the
	// daemon's boot: an infrastructure wait, which no verdict reads, cut to the test's deadline less
	// reviewPrepareCasesRoom.
	reviewPrepareProvision = 120 * time.Minute
	reviewPrepareCasesRoom = 45 * time.Minute
	// reviewPrepareVerifyBound is check 1's bound, from the reviewer's launch to role-init's
	// verified line: the most time role-init's own code gives the preparation. Its git init of its
	// own store and its cat-file of each recorded commit run under workspace.CommandTimeout each,
	// and everything after them, the fetches and the ancestry walk, under one
	// workspace.CloneTimeout (workspace.PreparePodReviewObjects).
	reviewPrepareVerifyBound = 3*workspace.CommandTimeout + workspace.CloneTimeout
	// reviewPrepareControlFloor is the least a whole-history listing must take in the pod for the
	// run to read the preparation's trace at all: a listing faster than it could hide in the
	// preparation's time.
	reviewPrepareControlFloor = 10 * time.Second
	// reviewPrepareTraceRoot holds each case's trace2 directory, in the issue's scratch, which every
	// role's namespace shows at the same path and the roles container shows to kubectl exec.
	reviewPrepareTraceRoot = "/legion/scratch/tmp/review-prepare-trace2"
	reviewTraceVariable    = "GIT_TRACE2_EVENT"
)

// reviewPrepareResources are the proof's runtime.kubernetes reservations: two issue pods and the
// repository cache request 1.5 CPU and 3 GiB, which fit on the one node of a kind cluster on a
// GitHub-hosted runner (4 CPUs, 16 GiB) beside the control plane and Agent Sandbox's controller;
// the limits leave each git of a clone of this history room, which gVisor counts the files it maps
// against.
const reviewPrepareResources = `    resources:
      issue: {cpu: 4, cpu_request: 500m, memory: 8Gi, memory_request: 1Gi, ephemeral_storage: 20Gi, ephemeral_storage_request: 1Gi}
    repository_cache:
      resources: {cpu: 2, cpu_request: 500m, memory: 6Gi, memory_request: 1Gi, ephemeral_storage: 4Gi, ephemeral_storage_request: 1Gi}
`

// TestReviewPreparationInIssuePod runs the daemon and its listener against two real Sandbox issue
// pods of a repository of a production history's size, and launches in each a reviewer whose
// role-init prepares the recorded review commits: in one the pod's clone holds both, in the other
// its base is newer than the clone.
func TestReviewPreparationInIssuePod(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	host, image, kubeconfig, kubecontext, evidence := os.Getenv("LEGION_E2E_STREAM_HOST"), os.Getenv("LEGION_E2E_IMAGE"),
		os.Getenv("LEGION_E2E_KUBECONFIG"), os.Getenv("LEGION_E2E_KUBE_CONTEXT"), os.Getenv("REVIEW_PREPARE_EVIDENCE_DIR")
	for name, value := range map[string]string{"LEGION_E2E_STREAM_HOST": host, "LEGION_E2E_IMAGE": image, "LEGION_E2E_KUBECONFIG": kubeconfig,
		"LEGION_E2E_KUBE_CONTEXT": kubecontext, "REVIEW_PREPARE_EVIDENCE_DIR": evidence} {
		if value == "" {
			t.Fatalf("%s is required by scripts/e2e/review-prepare-kind.sh", name)
		}
	}
	p := &reviewPrepareProof{t: t, evidence: evidence, host: host, kubeconfig: kubeconfig, kubecontext: kubecontext,
		traced: &reviewTraceRuntime{dirs: map[string]string{}}}
	r := startFirstMessageRig(t, "scripts/e2e/review-prepare-kind.sh", "Review preparation proof", nil)
	p.r, p.root = r, liveCheckout(t)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": reviewPrepareRepository.String()}, nil)
	for i, name := range []string{reviewPrepareBothPresent, reviewPrepareBaseMissing} {
		issue := firstMessageIssue(t, r, "Review preparation proof, "+name, false)
		dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
		location, err := workspace.Location(sandbox.TreeRoot, reviewPrepareRepository, issue)
		if err != nil {
			t.Fatal(err)
		}
		p.cases = append(p.cases, &reviewPrepareCase{name: name, issue: issue, workspace: location.Dir, gitDir: filepath.Join(location.Clone, ".git"),
			repo: firstMessageRepository{name: reviewPrepareRepository.String(), branch: reviewPrepareBranch, number: firstMessagePullRequest + i}})
	}
	p.makeOrigin()

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image, kubeconfig, kubecontext,
		firstMessagePodBroker(t, kindBrokerFromEnv(t))+reviewPrepareResources)
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	// The rig's daemon is on dispatch_token_broker (workflowConfig). Under kubernetes no launch
	// carries a Dispatch token, so the panes' bearer file has no reader, and the loader refuses it.
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = podURLForward(t, host, r.scratch.base), true, ""
	// The daemon signs each Dispatch request for the forward's origin, which Dispatch refuses
	// unless DISPATCH_PROOF_ORIGINS names it.
	r.scratch.acceptProofsAt(r.cfg.DispatchURL)
	r.cfg.NatsURLs = []string{podURLForward(t, host, r.nats.url)}
	// Every launch is told the run's git server and carries its CA, which the pods' clones, the
	// repository cache and a reviewer's fetch trust for it alone.
	r.cfg.GitOrigin = workspace.GitOrigin{Base: p.origin.base, CAFile: p.origin.caFile}
	gitCA, err := os.ReadFile(p.origin.caFile)
	if err != nil {
		t.Fatal(err)
	}
	storeURL, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("parse the test store URL: %v", err)
	}
	sessionDSN, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(storeURL.Path, "/"))
	if err != nil {
		t.Fatalf("derive the plain session database URL: %v", err)
	}
	remoteDSN := podURLForward(t, host, sessionDSN)
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	if p.client, err = kubernetes.NewForConfig(rc); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(remoteDSN)
	if _, err := p.client.CoreV1().Secrets(secret.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create session secret: %v", err)
	}
	t.Cleanup(func() {
		_ = p.client.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})
	configureFirstMessagePodModel(t, r, p.client, host, r.standin.url)
	leakAPI := serveLiveLeakCheck(t)

	for _, c := range p.cases {
		seedFirstMessagePod(t, r, c.issue, c.repo)
		seedFirstMessagePlan(t, r, c.issue, r.token(c.issue, claim.RoleImplementer))
	}
	p.serveGitHub()
	o := r.overrides()
	o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		external := "tcp://" + podTCPForward(t, host, strings.TrimPrefix(address, "tcp://"))
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, leakAPI, slog.New(r.daemon), reviewPrepareRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.ProjectReleaseHolds = held
				opts.StreamURL = external
				opts.GitBaseURL, opts.GitCA = p.origin.base, gitCA
			})
		if err != nil {
			return nil, err
		}
		r.built.mu.Lock()
		r.built.conns, r.built.address = listener, address
		r.built.mu.Unlock()
		p.traced.Runtime = rt
		return p.traced, nil
	}
	booted := time.Now()
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	if p.sessions, err = ompsessions.ConnectURL(ctx, sessionDSN); err != nil {
		t.Fatalf("open session store: %v", err)
	}
	t.Cleanup(func() { _ = p.sessions.Close(context.Background()) })
	p.provisioned(booted)
	for _, c := range p.cases {
		p.run(c)
	}
	p.finish()
}

// reviewPrepareProof is one run of the review preparation proof: its rig, the cluster, the run's
// git server and the history it serves, and its two cases.
type reviewPrepareProof struct {
	t                       *testing.T
	r                       *rig
	evidence, host, root    string
	kubeconfig, kubecontext string
	client                  *kubernetes.Clientset
	sessions                *ompsessions.Conn
	origin                  *upgradeOrigin
	history                 *reviewHistory
	git, marks              string
	env                     []string
	traced                  *reviewTraceRuntime
	github                  *liveGitHub
	mu                      sync.Mutex
	cases                   []*reviewPrepareCase
	current                 int
}

// reviewPrepareCase is one reviewer launch: its issue, the workspace and shared clone of its pod,
// the pull request it reviews, and what the run read of it.
type reviewPrepareCase struct {
	name, issue, workspace, gitDir string
	repo                           firstMessageRepository
	pod                            *runtime.SandboxLocator
	text, traceDir                 string
	launched, verified             time.Time
	verifiedLine                   string
	generation                     uint64
	processes                      []reviewTraceProcess
	listings                       []reviewTraceProcess
	mergeBases                     []string
	control                        time.Duration
	void                           string
	failures                       []string
}

func (c *reviewPrepareCase) fail(format string, args ...any) {
	c.failures = append(c.failures, fmt.Sprintf(format, args...))
}

func (p *reviewPrepareProof) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// makeOrigin generates the history into the run's git server's repository, each case's head on
// its issue's branch, holds git's counts of it to the shape, and serves it.
func (p *reviewPrepareProof) makeOrigin() {
	t := p.t
	work := t.TempDir()
	home := filepath.Join(work, "generator-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	p.git, p.env = fixturegit.CompiledGit(t), fixtureenv.Isolated(home)
	p.marks = filepath.Join(work, "history.marks")
	p.origin = newUpgradeOrigin(t, work, p.evidence, reviewPrepareRepository, reviewPrepareBranch)
	history, err := newReviewHistory(productionReviewHistory, reviewPrepareSeed)
	if err != nil {
		t.Fatalf("plan the history: %v", err)
	}
	heads := make([]string, len(p.cases))
	for i, c := range p.cases {
		heads[i] = "refs/heads/" + claim.IssueBranch(c.issue)
	}
	started := time.Now()
	if err := history.importInto(p.git, p.env, p.origin.bare, p.marks, heads); err != nil {
		t.Fatalf("generate the history: %v", err)
	}
	p.history = history
	written := time.Since(started)
	counts, err := countReviewHistory(p.git, p.env, p.origin.bare, reviewHistoryMain)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := reviewHistoryGit(p.git, p.env, "--git-dir="+p.origin.bare, "count-objects", "-v")
	if err != nil {
		t.Fatal(err)
	}
	tip, err := reviewHistoryGit(p.git, p.env, "--git-dir="+p.origin.bare, "rev-parse", "--verify", reviewHistoryMain)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range p.cases {
		head, err := reviewHistoryGit(p.git, p.env, "--git-dir="+p.origin.bare, "rev-parse", "--verify", heads[i])
		if err != nil {
			t.Fatal(err)
		}
		c.repo.base, c.repo.head = tip, head
	}
	shape := productionReviewHistory
	lengths, ages, sideMerges := history.plannedBuckets()
	var stats strings.Builder
	fmt.Fprintf(&stats, "seed %d, written in %s\n", reviewPrepareSeed, written.Round(time.Second))
	fmt.Fprintf(&stats, "git rev-list --count main: %d (target %d)\n", counts.Commits, shape.Commits)
	fmt.Fprintf(&stats, "git rev-list --first-parent --count main: %d (target %d)\n", counts.FirstParent, shape.FirstParent)
	fmt.Fprintf(&stats, "git rev-list --merges --count main: %d (target %d: %d on the first-parent chain, %d planned in side branches of %d)\n",
		counts.Merges, shape.firstParentMerges()+shape.SideMerges, shape.firstParentMerges(), sideMerges, shape.SideMerges)
	fmt.Fprintf(&stats, "roots: %d\nmain: %s\n", counts.Roots, tip)
	for i, c := range p.cases {
		fmt.Fprintf(&stats, "%s: %s\n", heads[i], c.repo.head)
	}
	for i, b := range shape.Lengths {
		fmt.Fprintf(&stats, "side length %d..%d: %d side branches (measured %d)\n", b.Low, b.High, lengths[i], b.Count)
	}
	for b, n := range shape.Ages {
		fmt.Fprintf(&stats, "fork age bucket %d: %d side branches (measured %d)\n", b, ages[b], n)
	}
	fmt.Fprintf(&stats, "git count-objects -v:\n%s\n", objects)
	writeProofFile(t, filepath.Join(p.evidence, "generator.txt"), stats.String())
	p.note("generated %s in %s: %d commits (target %d), first-parent %d (target %d), %d merges, %d roots; main %s; stats in %s",
		reviewPrepareRepository, written.Round(time.Second), counts.Commits, shape.Commits, counts.FirstParent, shape.FirstParent,
		counts.Merges, counts.Roots, tip, filepath.Join(p.evidence, "generator.txt"))
	if counts.Commits != shape.Commits || counts.FirstParent != shape.FirstParent {
		t.Fatalf("git counts %d commits on a first-parent chain of %d, want %d on %d", counts.Commits, counts.FirstParent, shape.Commits, shape.FirstParent)
	}
	p.origin.serve(p.host, p.host)
	p.note("the run's git server serves it at %s", p.origin.base)
}

// serveGitHub stands GitHub's REST root in for the repository as answerFirstMessageRepository
// answers it, each case's pull request from its issue's branch, and liveGitHub for the rest.
func (p *reviewPrepareProof) serveGitHub() {
	t := p.t
	first := p.cases[0]
	github := &liveGitHub{t: t, base: reviewPrepareBranch, sha: first.repo.head, key: first.issue, number: first.repo.pull(), also: map[string]any{}}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			issue, repo := p.answering(req.URL.Path)
			if answerFirstMessageRepository(t, w, req.URL.Path, issue, repo) {
				return
			}
		}
		github.ServeHTTP(w, req)
	}})
	p.github, p.r.githubAPI = github, github.url
}

// answering is the case a GET of path is answered from: the case whose pull request or issue
// branch path names, and otherwise the latest case begun, whose base main stands at.
func (p *reviewPrepareProof) answering(path string) (string, firstMessageRepository) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rest := strings.TrimPrefix(path, "/repos/"+reviewPrepareRepository.String())
	for _, c := range p.cases {
		if rest == fmt.Sprintf("/pulls/%d", c.repo.pull()) || rest == "/git/ref/heads/"+claim.IssueBranch(c.issue) {
			return c.issue, c.repo
		}
	}
	c := p.cases[p.current]
	return c.issue, c.repo
}

// provisioned waits for each case's implementer to register in its issue pod, and records the pod.
func (p *reviewPrepareProof) provisioned(booted time.Time) {
	t, r := p.t, p.r
	testwait.WithinPolling(t, testwait.Bounded(t, reviewPrepareProvision, reviewPrepareCasesRoom), 10*time.Second,
		"both issue pods to provision and their implementers to register", func() bool {
			ready := true
			for _, c := range p.cases {
				token := r.token(c.issue, claim.RoleImplementer)
				held, found := firstMessageRecordedClaim(t, r, token)
				if found && held.State == supervise.StateFailed {
					t.Fatalf("%s failed while its issue pod provisioned: %s", token, held.Failure)
				}
				if !found || held.SessionFile == "" || held.Locator == nil || held.Locator.Sandbox == nil {
					ready = false
					continue
				}
				c.pod = held.Locator.Sandbox
			}
			return ready
		})
	ctx := testwait.Context(t)
	for _, c := range p.cases {
		if c.pod.Container != runtime.IssuePodContainer {
			t.Fatalf("the implementer of %s runs in %+v, which is no issue pod", c.issue, c.pod)
		}
		pod, err := p.client.CoreV1().Pods(c.pod.Namespace).Get(ctx, c.pod.Name, metav1.GetOptions{})
		if err != nil || string(pod.UID) != c.pod.PodUID {
			t.Fatalf("read issue pod %s/%s: pod=%v error=%v", c.pod.Namespace, c.pod.Name, pod, err)
		}
		dir := filepath.Join(p.evidence, c.name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, status := range pod.Status.InitContainerStatuses {
			if done := status.State.Terminated; done != nil {
				p.note("%s: pod %s's %s ran %s", c.name, c.pod.Name, status.Name, done.FinishedAt.Sub(done.StartedAt.Time).Round(time.Second))
			}
			logs, err := p.client.CoreV1().Pods(c.pod.Namespace).GetLogs(c.pod.Name, &corev1.PodLogOptions{Container: status.Name, Timestamps: true}).DoRaw(ctx)
			if err != nil {
				logs = []byte(err.Error() + "\n")
			}
			writeProofFile(t, filepath.Join(dir, status.Name+".log"), string(logs))
		}
		p.note("%s: issue %s's implementer registered in pod %s (uid %s), %s after the daemon's boot; workspace %s",
			c.name, c.issue, c.pod.Name, c.pod.PodUID, time.Since(booted).Round(time.Second), c.workspace)
	}
}

// run makes one case's reviewer launch and reads each check of it.
func (p *reviewPrepareProof) run(c *reviewPrepareCase) {
	t, r := p.t, p.r
	p.note("case %s", c.name)
	if c.name == reviewPrepareBaseMissing {
		p.moveMain(c)
	}
	p.note("issue %s, pull request #%d: head %s, base %s", c.issue, c.repo.pull(), c.repo.head, c.repo.base)
	p.showCommits(c)
	c.traceDir = reviewPrepareTraceRoot + "/" + c.name
	if _, stderr, code, err := p.inPod(c.pod, "mkdir", "-p", "-m", "0777", c.traceDir, c.traceDir+"-control"); err != nil || code != 0 {
		t.Fatalf("make the trace directories under %s in pod %s: exit %d %v: %s", reviewPrepareTraceRoot, c.pod.Name, code, err, stderr)
	}
	p.traced.trace(c.issue, c.traceDir)
	recordFirstMessagePullRequest(t, r, c.issue, c.repo)
	reviewer := r.token(c.issue, claim.RoleReviewer)
	c.text = "REVIEW-PREPARE-" + strings.ToUpper(c.name) + "-" + c.issue
	c.launched = time.Now().UTC()
	postFirstMessageComment(t, r.scratch.base, c.issue, reviewer, c.text)
	p.note("LAUNCH %s at %s: a Dispatch mention of %s, the reviewer's first message", c.name, c.launched.Format(time.RFC3339Nano), reviewer)

	p.awaitVerified(c)
	p.readTrace(c)
	if c.name == reviewPrepareBaseMissing && !c.verified.IsZero() {
		p.originFetch(c)
	}
	if c.verified.IsZero() {
		p.note("CONTROL %s: not run, since role-init verified nothing to measure it beside", c.name)
	} else {
		p.control(c)
	}
	if !c.verified.IsZero() {
		firstMessagePodInput(t, r, p.sessions, reviewer, c.text, c.pod)
		firstMessagePodOneProcess(t, r, p.kubeconfig, p.kubecontext, reviewer, c.pod)
		held, _ := firstMessageRecordedClaim(t, r, reviewer)
		c.generation = held.Locator.Sandbox.Generation
		p.note("REGISTERED %s: the reviewer's shim registered at generation %d and its first input carries %q", c.name, c.generation, c.text)
	}
	p.caseVerdict(c)
}

// moveMain pushes main on the origin by reviewPrepareExtension first-parent steps, in the
// generator's shape, once the case's pod holds its clone, and makes the new tip the case's base:
// GitHub's stand-in answers it for main and for the case's pull request from now on.
func (p *reviewPrepareProof) moveMain(c *reviewPrepareCase) {
	t := p.t
	started := time.Now()
	moved, err := p.history.pushExtension(p.git, p.env, p.origin.bare, p.marks, t.TempDir(), reviewPrepareExtension)
	if err != nil {
		t.Fatalf("push main on: %v", err)
	}
	counts, err := countReviewHistory(p.git, p.env, p.origin.bare, reviewHistoryMain)
	if err != nil {
		t.Fatal(err)
	}
	added, err := reviewHistoryGit(p.git, p.env, "--git-dir="+p.origin.bare, "rev-list", "--count", c.repo.base+".."+moved)
	if err != nil {
		t.Fatal(err)
	}
	p.note("pushed main on the origin from %s to %s in %s: %s commits, %d first-parent steps; main now holds %d commits, first-parent %d",
		c.repo.base, moved, time.Since(started).Round(time.Second), added, reviewPrepareExtension, counts.Commits, counts.FirstParent)
	stats, err := os.OpenFile(filepath.Join(p.evidence, "generator.txt"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(stats, "extension for %s: main %s, %s commits on %d first-parent steps; main then holds %d commits, first-parent %d\n",
		c.name, moved, added, reviewPrepareExtension, counts.Commits, counts.FirstParent)
	_ = stats.Close()
	p.mu.Lock()
	c.repo.base = moved
	p.current = slices.Index(p.cases, c)
	p.mu.Unlock()
	p.github.mu.Lock()
	p.github.also[fmt.Sprintf("/pulls/%d", c.repo.pull())] = map[string]any{"number": c.repo.pull(), "state": "open", "mergeable": true,
		"base": map[string]string{"ref": reviewPrepareBranch, "sha": moved},
		"head": map[string]string{"ref": claim.IssueBranch(c.issue), "sha": c.repo.head}}
	p.github.mu.Unlock()
}

// showCommits shows, as the implementer in the case's pod, which of the case's commits the
// workspace's shared clone holds before the launch: both, or the head alone where main moved on.
func (p *reviewPrepareProof) showCommits(c *reviewPrepareCase) {
	t := p.t
	want := map[string]bool{c.repo.head: true, c.repo.base: c.name == reviewPrepareBothPresent}
	for _, commit := range []string{c.repo.base, c.repo.head} {
		_, stderr, code, err := p.asRole(c.pod, claim.RoleImplementer, "git", "--git-dir="+c.gitDir, "cat-file", "-e", commit)
		if err != nil || code != 0 && code != 1 {
			t.Fatalf("git cat-file -e %s in %s as the implementer: exit %d %v: %s", commit, c.gitDir, code, err, stderr)
		}
		held := "holds"
		if code != 0 {
			held = "lacks"
		}
		p.note("BEFORE %s: git cat-file -e, as the implementer, exits %d: the shared clone %s %s %s", c.name, code, c.gitDir, held, commit)
		if (code == 0) != want[commit] {
			t.Fatalf("before the launch the shared clone %s %s %s, which the case %s needs the other way", c.gitDir, held, commit, c.name)
		}
	}
}

// reviewVerifiedLine is the line role-init writes to the pod's roles log once it verified the
// recorded review commits (internal/launcher's prepareReviewObjects).
var reviewVerifiedLine = regexp.MustCompile(`role-init: recorded review commits verified in (\S+): head ([0-9a-f]{40}), base ([0-9a-f]{40})`)

// awaitVerified is check 1: role-init's verified line for the case's head and base in the roles
// log, within reviewPrepareVerifyBound of the launch. A line naming the preparation's failure, a
// reviewer claim that failed, or no line in the bound fails the case.
func (p *reviewPrepareProof) awaitVerified(c *reviewPrepareCase) {
	reviewer := p.r.token(c.issue, claim.RoleReviewer)
	for {
		lines, _ := p.rolesLog(c)
		for _, line := range lines {
			if strings.Contains(line.text, "prepare the recorded review commits") {
				c.fail("check 1: role-init could not prepare the recorded review commits: %s", line.text)
				p.note("CHECK-1 %s FAIL: %s", c.name, line.text)
				return
			}
			if strings.Contains(line.text, "review preparation: merge-base took") {
				continue
			}
			match := reviewVerifiedLine.FindStringSubmatch(line.text)
			if match == nil || match[2] != c.repo.head || match[3] != c.repo.base {
				continue
			}
			c.verified, c.verifiedLine = line.at, line.text
			took := c.verified.Sub(c.launched)
			p.note("VERIFIED %s at %s, %s after the launch (bound %s): %s", c.name, c.verified.Format(time.RFC3339Nano), took.Round(time.Millisecond), reviewPrepareVerifyBound, line.text)
			if match[1] != c.workspace {
				c.fail("check 1: role-init verified the commits in %s, not the issue workspace %s", match[1], c.workspace)
			}
			if took > reviewPrepareVerifyBound {
				c.fail("check 1: role-init verified the commits %s after the launch, past the bound of %s", took, reviewPrepareVerifyBound)
			}
			return
		}
		if held, found := firstMessageRecordedClaim(p.t, p.r, reviewer); found && held.State == supervise.StateFailed {
			c.fail("check 1: the reviewer's launch failed before role-init verified the commits: %s", held.Failure)
			p.note("CHECK-1 %s FAIL: claim %s failed with no verified line", c.name, reviewer)
			return
		}
		if time.Since(c.launched) > reviewPrepareVerifyBound {
			c.fail("check 1: the roles log holds no verified line for head %s and base %s within %s of the launch", c.repo.head, c.repo.base, reviewPrepareVerifyBound)
			p.note("CHECK-1 %s FAIL: no verified line within %s", c.name, reviewPrepareVerifyBound)
			return
		}
		time.Sleep(5 * time.Second)
	}
}

// reviewLogLine is one line of a pod container's log and the time the kubelet stamped it with.
type reviewLogLine struct {
	at   time.Time
	text string
}

// rolesLog is the case's pod's roles container log, line by line, and as the kubelet gave it.
func (p *reviewPrepareProof) rolesLog(c *reviewPrepareCase) ([]reviewLogLine, []byte) {
	raw, err := p.client.CoreV1().Pods(c.pod.Namespace).GetLogs(c.pod.Name,
		&corev1.PodLogOptions{Container: runtime.IssuePodContainer, Timestamps: true}).DoRaw(testwait.Context(p.t))
	if err != nil {
		p.t.Fatalf("read pod %s's %s log: %v", c.pod.Name, runtime.IssuePodContainer, err)
	}
	var lines []reviewLogLine
	for line := range strings.Lines(string(raw)) {
		stamp, text, cut := strings.Cut(strings.TrimRight(line, "\n"), " ")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if cut && err == nil {
			lines = append(lines, reviewLogLine{at: at, text: text})
		}
	}
	return lines, raw
}

// reviewTraceProcess is one git process as its own trace2 events tell it: its session id, which
// names the git that started it after a slash and none for one role-init started (top-level), when
// it started, its command line and subcommand, and how long it ran and how it exited.
type reviewTraceProcess struct {
	file, sid, command string
	argv               []string
	started            time.Time
	elapsed            float64
	code               int
	exited             bool
}

func (proc reviewTraceProcess) topLevel() bool { return !strings.Contains(proc.sid, "/") }

// walks is whether proc lists history: a rev-list that takes no --no-walk.
func (proc reviewTraceProcess) walks() bool {
	return proc.command == "rev-list" && !slices.ContainsFunc(proc.argv, func(arg string) bool { return strings.HasPrefix(arg, "--no-walk") })
}

func (proc reviewTraceProcess) String() string {
	state := fmt.Sprintf("exit %d after %.3fs", proc.code, proc.elapsed)
	if !proc.exited {
		state = "no exit event"
	}
	return fmt.Sprintf("%s, %s, started %s: %s", proc.command, state, proc.started.Format(time.RFC3339Nano), strings.Join(proc.argv, " "))
}

// parseReviewTrace reads the git processes of one trace2 event file, each event a JSON line.
func parseReviewTrace(file string, data []byte) ([]reviewTraceProcess, error) {
	bySid := map[string]*reviewTraceProcess{}
	var order []string
	for raw := range strings.Lines(string(data)) {
		// A git still running when the copy was taken can leave its last event half written; every
		// event of an exited process ends with its newline.
		if !strings.HasSuffix(raw, "\n") {
			break
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		var event struct {
			Event string   `json:"event"`
			Sid   string   `json:"sid"`
			Time  string   `json:"time"`
			TAbs  float64  `json:"t_abs"`
			Argv  []string `json:"argv"`
			Name  string   `json:"name"`
			Code  *int     `json:"code"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, fmt.Errorf("%s: %q is no trace2 event: %w", file, line, err)
		}
		proc := bySid[event.Sid]
		if proc == nil {
			proc = &reviewTraceProcess{file: file, sid: event.Sid, code: -1}
			bySid[event.Sid] = proc
			order = append(order, event.Sid)
		}
		switch event.Event {
		case "start":
			proc.argv = event.Argv
			if at, err := time.Parse(time.RFC3339Nano, event.Time); err == nil {
				proc.started = at
			}
		case "cmd_name":
			proc.command = event.Name
		case "exit", "atexit":
			proc.elapsed, proc.exited = event.TAbs, true
			if event.Code != nil {
				proc.code = *event.Code
			}
		}
	}
	processes := make([]reviewTraceProcess, 0, len(order))
	for _, sid := range order {
		processes = append(processes, *bySid[sid])
	}
	return processes, nil
}

// readTrace is check 3: it reads every trace2 file of the case's launch from the pod and prints
// each git with its command line, its time and whether role-init started it (a top-level session
// id) or a git did (a nested one). The preparation is every process that started before role-init
// wrote its verified line, after which role-init starts the role's shim (roleWorkspace runs before
// runRoleShim). A history listing is a rev-list of the preparation that role-init started and that
// takes no --no-walk. A trace with no file, or with no cat-file of the preparation, shows nothing
// of it, and voids the run.
func (p *reviewPrepareProof) readTrace(c *reviewPrepareCase) {
	t := p.t
	// The reviewer's later processes keep writing trace files after the preparation, and tar fails
	// on a file that grows while it reads it, so the archive is of a copy taken first.
	out, stderr, code, err := p.inPod(c.pod, "sh", "-c", `set -e; snap=$(mktemp -d); cp -a "$1/." "$snap/"; tar -C "$snap" -cf - .; rm -rf "$snap"`, "sh", c.traceDir)
	if err != nil || code != 0 {
		t.Fatalf("read the trace directory %s of pod %s: exit %d %v: %s", c.traceDir, c.pod.Name, code, err, stderr)
	}
	dir := filepath.Join(p.evidence, c.name, "trace2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := tar.NewReader(bytes.NewReader(out))
	files := 0
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the trace directory's tar: %v", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(header.Name)
		writeProofFile(t, filepath.Join(dir, name), string(data))
		processes, err := parseReviewTrace(name, data)
		if err != nil {
			t.Fatal(err)
		}
		c.processes = append(c.processes, processes...)
		files++
	}
	slices.SortStableFunc(c.processes, func(a, b reviewTraceProcess) int { return a.started.Compare(b.started) })
	var report strings.Builder
	catFiles := 0
	for _, proc := range c.processes {
		started := "role-init"
		if !proc.topLevel() {
			started = "a git"
		}
		when := "in the preparation"
		switch {
		case c.verified.IsZero():
			when = "with no verified line"
		case proc.started.After(c.verified):
			when = "after the verified line"
		}
		line := fmt.Sprintf("TRACE %s %s started it, %s: %s", c.name, started, when, proc)
		p.note("%s", line)
		report.WriteString(line + "\n")
		if !proc.topLevel() || !c.verified.IsZero() && proc.started.After(c.verified) {
			continue
		}
		if proc.command == "cat-file" {
			catFiles++
		}
		if proc.walks() {
			c.listings = append(c.listings, proc)
		}
	}
	writeProofFile(t, filepath.Join(p.evidence, c.name, "trace.txt"), report.String())
	p.note("TRACE %s: %d trace2 files, %d git processes, %d of them a top-level cat-file of the preparation", c.name, files, len(c.processes), catFiles)
	switch {
	case files == 0:
		c.void = fmt.Sprintf("the trace directory %s of the %s launch holds no trace2 file, so the run read nothing of its preparation", c.traceDir, c.name)
	case catFiles == 0:
		c.void = fmt.Sprintf("the trace of the %s launch holds no cat-file of the preparation, so it does not show the preparation", c.name)
	}
}

// originFetch shows, in the git server's log, the reviewer's fetch of the base its clone lacked:
// an upload-pack request between the launch and the verified line, beside the fetch role-init
// started in the case's trace.
func (p *reviewPrepareProof) originFetch(c *reviewPrepareCase) {
	data, err := os.ReadFile(filepath.Join(p.evidence, "origin.log"))
	if err != nil {
		p.t.Fatal(err)
	}
	from, until := c.launched.Truncate(time.Second), c.verified.Add(time.Second)
	served := 0
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != http.MethodPost || !strings.Contains(fields[2], "/git-upload-pack") {
			continue
		}
		at, err := time.Parse(time.RFC3339, fields[0])
		if err != nil || at.Before(from) || at.After(until) {
			continue
		}
		served++
		p.note("ORIGIN %s: %s", c.name, strings.TrimSpace(line))
	}
	fetched := slices.ContainsFunc(c.processes, func(proc reviewTraceProcess) bool {
		return proc.topLevel() && proc.command == "fetch" && !proc.started.After(c.verified)
	})
	if served == 0 || !fetched {
		c.fail("the base-missing preparation shows %d upload-pack requests at the git server between the launch and the verified line, and a fetch in its trace is %t: want both", served, fetched)
	}
}

// control times one whole-history listing in the case's pod, as the implementer, over the shared
// clone the preparation read, after the case: Git's own trace2 gives its time. It runs under the
// configuration role-init's reader runs its git under, no system or global file. A listing under
// reviewPrepareControlFloor voids the run.
func (p *reviewPrepareProof) control(c *reviewPrepareCase) {
	t := p.t
	file := c.traceDir + "-control/rev-list.json"
	started := time.Now()
	out, stderr, code, err := p.asRole(c.pod, claim.RoleImplementer, "env", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", reviewTraceVariable+"="+file,
		"git", "--git-dir="+c.gitDir, "-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false",
		"rev-list", "--topo-order", "--max-count=1", c.repo.base, c.repo.head, "--")
	wall := time.Since(started)
	if err != nil || code != 0 {
		t.Fatalf("the control's whole-history listing in pod %s: exit %d %v: %s", c.pod.Name, code, err, stderr)
	}
	data, stderr, code, err := p.inPod(c.pod, "cat", file)
	if err != nil || code != 0 {
		t.Fatalf("read the control's trace %s: exit %d %v: %s", file, code, err, stderr)
	}
	writeProofFile(t, filepath.Join(p.evidence, c.name, "control-trace2.json"), string(data))
	processes, err := parseReviewTrace(file, data)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(processes, func(proc reviewTraceProcess) bool {
		return proc.topLevel() && proc.command == "rev-list" && proc.exited
	})
	if i < 0 {
		t.Fatalf("the control's trace %s holds no rev-list that exited: %v", file, processes)
	}
	c.control = time.Duration(processes[i].elapsed * float64(time.Second))
	p.note("CONTROL %s: one whole-history listing ran %s by git's trace2 (%s from the driver's exec), answering %s: %s",
		c.name, c.control.Round(time.Millisecond), wall.Round(time.Millisecond), strings.TrimSpace(string(out)), processes[i])
	if c.control < reviewPrepareControlFloor && c.void == "" {
		c.void = fmt.Sprintf("the control's whole-history listing in the %s pod ran %s, under %s, so a whole-history walk could hide in the preparation's time",
			c.name, c.control.Round(time.Millisecond), reviewPrepareControlFloor)
	}
}

// caseVerdict prints the case's verdict, the preparation's history listings each beside the
// control, and keeps the case's record and its pod's roles log in the evidence.
func (p *reviewPrepareProof) caseVerdict(c *reviewPrepareCase) {
	t := p.t
	lines, raw := p.rolesLog(c)
	writeProofFile(t, filepath.Join(p.evidence, c.name, "roles.log"), string(raw))
	for _, line := range lines {
		if strings.Contains(line.text, "review preparation: merge-base took") {
			c.mergeBases = append(c.mergeBases, line.at.Format(time.RFC3339Nano)+" "+line.text)
		}
	}
	for _, line := range c.mergeBases {
		p.note("MERGE-BASE %s: %s", c.name, line)
	}
	for _, proc := range c.listings {
		p.note("HISTORY-LISTING %s: %.3fs (the control's whole-history listing: %s): %s", c.name, proc.elapsed, c.control.Round(time.Millisecond), strings.Join(proc.argv, " "))
		c.fail("check 3: the preparation listed history: %s", strings.Join(proc.argv, " "))
	}
	verdict := "PASS"
	switch {
	case c.void != "":
		verdict = "VOID"
	case len(c.failures) > 0:
		verdict = "FAIL"
	}
	listings := make([]string, len(c.listings))
	for i, proc := range c.listings {
		listings[i] = fmt.Sprintf("%.3fs %s", proc.elapsed, strings.Join(proc.argv, " "))
	}
	record := map[string]any{
		"case": c.name, "issue": c.issue, "pod": c.pod.Name, "generation": c.generation, "head": c.repo.head, "base": c.repo.base,
		"launched": c.launched.Format(time.RFC3339Nano), "verified": "", "verified_line": c.verifiedLine,
		"merge_base_lines": c.mergeBases, "trace_processes": len(c.processes), "history_listings": listings,
		"control_seconds": c.control.Seconds(), "void": c.void, "failures": c.failures, "verdict": verdict,
	}
	if !c.verified.IsZero() {
		record["verified"] = c.verified.Format(time.RFC3339Nano)
		record["verified_after_seconds"] = c.verified.Sub(c.launched).Seconds()
	}
	encoded, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(p.evidence, c.name, "verdict.json"), string(encoded)+"\n")
	p.note("CASE %s %s: generation %d, launched %s, verified %s, %d history listings, control %s",
		c.name, verdict, c.generation, c.launched.Format(time.RFC3339), c.verified.Format(time.RFC3339), len(c.listings), c.control.Round(time.Millisecond))
	for _, failure := range c.failures {
		p.note("CASE %s failure: %s", c.name, failure)
	}
	if c.void != "" {
		p.note("CASE %s void: %s", c.name, c.void)
	}
}

// finish ends the run: void, naming why, where a case's trace or control could not show a
// whole-history listing (the script exits 2 on void.txt); failed, naming each failure; or passed.
func (p *reviewPrepareProof) finish() {
	t := p.t
	var voids, failures []string
	for _, c := range p.cases {
		if c.void != "" {
			voids = append(voids, c.void)
		}
		for _, failure := range c.failures {
			failures = append(failures, c.name+": "+failure)
		}
	}
	if len(voids) > 0 {
		writeProofFile(t, filepath.Join(p.evidence, "void.txt"), strings.Join(voids, "; ")+"\n")
		t.Fatalf("VOID: %s", strings.Join(voids, "; "))
	}
	if len(failures) > 0 {
		t.Fatalf("FAIL: %s", strings.Join(failures, "; "))
	}
	p.note("PASS: in both cases role-init verified the recorded commits, the reviewer registered and took its first input, and the preparation listed no history")
}

// inPod runs command in the pod's roles container as the container's own user, and answers its
// standard output, its standard error and its exit status; err is a run that gave no status.
func (p *reviewPrepareProof) inPod(pod *runtime.SandboxLocator, command ...string) ([]byte, string, int, error) {
	args := append([]string{"--kubeconfig", p.kubeconfig, "--context", p.kubecontext, "-n", pod.Namespace, "exec", pod.Name, "-c", runtime.IssuePodContainer, "--"}, command...)
	return reviewPrepareRun(exec.CommandContext(testwait.Context(p.t), "kubectl", args...))
}

// asRole runs command in the pod as role's agent sees the pod: scripts/e2e/lib/role-namespaces.sh's
// role_enter_sh, run in the roles container, enters the role's namespaces and its shim's.
func (p *reviewPrepareProof) asRole(pod *runtime.SandboxLocator, role claim.Role, command ...string) ([]byte, string, int, error) {
	const script = `. "$1/scripts/e2e/lib/role-namespaces.sh" || exit 125
kubeconfig=$2 context=$3 namespace=$4 pod=$5 container=$6 role=$7
shift 7
exec kubectl --kubeconfig "$kubeconfig" --context "$context" -n "$namespace" exec "$pod" -c "$container" -- sh -c "$role_enter_sh" role-enter "$role" "$@"`
	args := append([]string{"-c", script, "role-exec", p.root, p.kubeconfig, p.kubecontext, pod.Namespace, pod.Name, runtime.IssuePodContainer, string(role)}, command...)
	return reviewPrepareRun(exec.CommandContext(testwait.Context(p.t), "bash", args...))
}

func reviewPrepareRun(cmd *exec.Cmd) ([]byte, string, int, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return stdout.Bytes(), stderr.String(), exit.ExitCode(), nil
	case err != nil:
		return stdout.Bytes(), stderr.String(), -1, err
	}
	return stdout.Bytes(), stderr.String(), 0, nil
}

// reviewTraceRuntime is the Sandbox runtime the proof's daemon launches through, with every method
// of its own but Spawn and Resume, which first add GIT_TRACE2_EVENT, naming a case's trace
// directory, to the launch environment of the reviewer of an issue the driver named (trace): each
// git that reviewer's role-init starts then writes its own trace2 events to a file of that
// directory, and role-init passes its environment on to every git it starts. The daemon's three
// reads that ask for the Sandbox runtime by its type (callerPodOf, repositoryCachesOf,
// dispatchTokensOf) find none here, which changes the shape of an unstated caller's state answer
// and the state's cache and token counts, and no launch.
type reviewTraceRuntime struct {
	*sandbox.Runtime
	mu   sync.Mutex
	dirs map[string]string
}

// trace has the launches of issue's reviewer from now on trace their git to dir.
func (rt *reviewTraceRuntime) trace(issue, dir string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.dirs[issue] = dir
}

func (rt *reviewTraceRuntime) traced(spec runtime.SpawnSpec) runtime.SpawnSpec {
	if spec.Role != claim.RoleReviewer {
		return spec
	}
	rt.mu.Lock()
	dir := rt.dirs[spec.Issue]
	rt.mu.Unlock()
	if dir == "" {
		return spec
	}
	env := maps.Clone(spec.Env)
	if env == nil {
		env = map[string]string{}
	}
	env[reviewTraceVariable] = dir
	spec.Env = env
	return spec
}

func (rt *reviewTraceRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return rt.Runtime.Spawn(ctx, rt.traced(spec))
}

func (rt *reviewTraceRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return rt.Runtime.Resume(ctx, prev, rt.traced(spec))
}
