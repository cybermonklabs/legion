// The rig of the whole-daemon tests of an owner's plan of several tasks (tasks_test.go and the
// tests of tasks_*_test.go): the owner's rig (ownerStepsRig, owner_steps_rig_test.go), with its
// issue at admitted and its architect the owner, booted under `runtime: kubernetes` over a runtime
// of its own (tasksPod), with a real git repository behind the fake GitHub (githubtest.GitRepo).
// The architect gives a plan through register_plan (giveTasksPlan's registerPlan) and opens the
// gate (openGate), and the rig then plays every agent the daemon launches (agentOf), each over the
// worker stream as the step records' rig plays one (stepClaimant), whatever its name:
// `implementer-2` and a key's agent as much as a role's own, and the owner's own pane at a step of
// a task it is given, such as the retro of a task with no implementation step
// (stepClaimant.walksSteps). Each agent the rig plays is launched once, and once more for each
// time the daemon starts a reviewer's process again on its session at a new head
// (reviewerRestart): that agent goes on in its session in the new launch's pane, and every other
// launch again of an agent the rig plays fails the walk (attach). The rig of an issue the release
// before left mid-walk (tasks_release_rig_test.go) is this rig over a store that release wrote. A
// restart (restartAttestation, tasks_attestation_test.go) stops the daemon and boots it again on the
// same store, the pod and each pane outliving it, as a deployment's restart leaves them.
//
// tasksPod is the fake runtime grown the issue's pod: every launch of an issue goes into the pod
// of that issue's Sandbox, which the first launch creates, as the Sandbox runtime finds an issue's
// Sandbox by its name (issueSandboxName), and each create is logged (creates). Each issue's pod
// has a separate directory under root: local maps that issue's pod paths onto its simulated disk.
// The pod's creation makes the issue's clone of the GitHub repository and the issue's working copy
// (sandbox.WorkspaceDir) on the issue's branch, as the pod's init container does; each agent whose
// turn starts on a step whose task offers `legion working-copy --branch <task branch>` runs it
// (startChange, runWorkingCopy), which makes that task's working copy beside the issue's
// (workspace.TaskDir), from the branch as GitHub holds it, as that command does, and logs the
// commit it started at (copies). Every git command in the pod
// takes the clone's one lock, as the pod's CloneLock does. The pod's disk holds the session file of
// each agent (keepSessionFile), and a Resume of a session whose file is not there is refused as the
// pod's launcher refuses a session no store holds (Resume).
//
// Each fact of GitHub reaches the daemon through its own reads and its own intake, never through a
// write to its store. An implementer commits in the directory its task's working copy line names,
// pushes its branch to the repository, opens its pull request through GitHub's API against the
// base its task names (main where it names none) and completes; a reviewer's step is a person's
// approval on the stream at the pull request's head and the reviewer's completion at that head, or
// a person's request for changes there (requestChanges); a tester reads its working copy and
// passes; the retro rates the plan; and the merger's step is the merge on GitHub and GitHub's
// envelope on the stream. The repository answers a pull request's merge state as GitHub answers a
// clean one (pullAnswers).
//
// A failure prints what the rig saw (diagnose): the tasks as the store holds them, the starts, the
// directories each task was told and each working copy a role's `legion working-copy` made, the
// commits, every launch with its pod, the pull requests, each step the walk took and its agent's
// session, and the end of the daemon's log.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// tasksMainLine is the one line of x.txt that main holds before any task works.
const tasksMainLine = "the line main holds\n"

// tasksRig is one walk of an owner's plan of several tasks: the owner's rig booted under the
// Kubernetes runtime's fake, the repository behind its GitHub, and what the walk saw.
type tasksRig struct {
	*ownerStepsRig
	repo *githubtest.GitRepo
	// githubURL is the fake GitHub the daemon and the rig's agents call (serveGitHub).
	githubURL string
	// root holds the simulated pods' disks: local maps a path within an issue's pod to its own
	// directory under root.
	root string
	// git runs every git command of the pod and of the repository, under an environment of the
	// test's own (fixturegit.Isolated).
	git fixturegit.Runner
	pod *tasksPod
	// conflicting has tasks a and c each change the one line of x.txt main holds.
	conflicting   bool
	conflictTasks [2]string
	repairTask    string
	// omits, where a test sets it before the boot, is a need the fake GitHub leaves out of a join
	// while it answers as though the need were in it (joinOmission): the stand-in of a GitHub that
	// lies, which no positive walk sets.
	omits *joinOmission

	// githubMu guards what serveGitHub writes: merged and unserved.
	githubMu sync.Mutex
	// merged is the merge commit of each pull request the walk merged, by number.
	merged        map[int]string
	refuseMergeOf string
	// unserved is each request the fake GitHub answered 404 for no route of its own.
	unserved []string
	// attestationCompareControl is the one false ancestry answer of the old-test-pass control.
	// It is guarded by githubMu and is empty in every positive walk.
	attestationCompareControl string

	githubBefore func(*http.Request)

	// What the walk saw.
	// queue holds the prompts nextPrompt took while waiting for others (takeStarts, stepWhere).
	queue []takenPrompt
	// prompts is a line for each prompt an agent was given, in order.
	prompts []string
	// told is the working copy the first step of each task named: its branch and its directory.
	told map[string]toldCopy
	// firstRunning is, for each task, the state of every task at the first moment the walk saw
	// it running or done (observe).
	firstRunning map[string]map[string]record.TaskState
	// together is the state of every task once the first steps of a and b were both taken.
	together map[string]record.TaskState
	// conflictsAtStart is each need of a task that GitHub refused to join, as the store held it
	// when the task's first step was given.
	conflictsAtStart map[string][]string
	// lasts is the last commit each task's implementer pushed, by task.
	lasts map[string]string
	// repair is the text of the first step of d where it told its agent to repair the join, ""
	// where it told none.
	repair string
	// joinRepaired is the head of d's join branch once d's implementer pushed its work.
	joinRepaired string
	// tested is each file of the working copy the tester of e read, by path.
	tested map[string]string
	// retroBy is the claim the retro's task went to, whose completion of it, with a rating of the
	// plan, the daemon took (retroOf); "" before the retro.
	retroBy claim.Token
	// walked is each step of a task the walk took, in the order it took them (take).
	walked []walkedStep
	// changesAsked is how many reviews of each task request changes before one approves it, by
	// task (workStep): each such review sends its task back to its implementer.
	changesAsked map[string]int
	// afterStep, where a test sets it, runs once the walk worked each step of a task, with the
	// agent that worked it and the step (workStep).
	afterStep func(c *stepClaimant, step taskStep)
	// ended is each claim whose pane the test ended, or whose relaunch the test awaits: the walk
	// meets that claim's next launch as a new pane (attach), and closes the connection of the pane
	// it played first, which that launch stopped, where the test has not closed it already.
	ended map[claim.Token]bool
	// done is whether the issue reached done.
	done bool
}

// toldCopy is the working copy a task's text names: its branch and its directory in the pod.
type toldCopy struct {
	branch, dir string
}

// walkedStep is one step of a task the walk took (take): what its prompt told, the claim and the
// session of the agent that took it, and every task of the plan as the store held it then.
type walkedStep struct {
	taskStep
	token   claim.Token
	session string
	tasks   map[string]taskRow
}

// taskRow is one task of the issue's plan as the store holds it: its state, what its step waits
// for (record.StepWait), none where it waits for nothing, and whether a run of its steps is open
// (step_starts.run, record.RunOpen).
type taskRow struct {
	state record.TaskState
	wait  record.StepWait
	open  bool
}

// takenPrompt is a prompt an agent was given, with that agent.
type takenPrompt struct {
	agent  *stepClaimant
	prompt shimwire.Prompt
}

// tasksPlan is an owner's plan of several tasks as the rig writes its plan.md (planText): each
// task's id in the order the document lists them, the ids of the tasks each needs, and its steps
// attribute.
type tasksPlan struct {
	order   []string
	needs   map[string][]string
	steps   map[string]string
	owners  map[string]string
	parents map[string]string
	issues  map[string]string
	merges  []string
	attests map[string][]string
}

// examplePlan is the spec's example plan: a and b run `implementer
// reviewer` with no key, c needs b, d needs a and c, c and d run `implementer:cd reviewer:r`, and
// e, which needs d, runs `tester` alone.
var examplePlan = tasksPlan{order: []string{"a", "b", "c", "d", "e"},
	needs: map[string][]string{"a": nil, "b": nil, "c": {"b"}, "d": {"a", "c"}, "e": {"d"}},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "c": "implementer:cd reviewer:r",
		"d": "implementer:cd reviewer:r", "e": "tester"}}

// newTasksRig readies the owner's rig over a repository whose main holds x.txt with one line
// (newTasksPodRig), boots its daemon under the Kubernetes runtime's fake (boot) and registers its
// architect, the issue's owner, whose session file it keeps on the pod's disk (keepSessionFile) and
// whose pane the walk plays at each step of a task it is given, as the retro of a task with no
// implementation step (stepClaimant.walksSteps), its turn begun as that task arrives
// (stepClaimant.turnsAtArrival). conflicting has the implementers of a and c each change that line.
func newTasksRig(t *testing.T, conflicting bool, models ...string) *tasksRig {
	t.Helper()
	return newTasksRigWith(t, conflicting, config.Project{}, models...)
}

// newTasksRigWith is newTasksRig for a project with the settings project, such as its
// default_steps.
func newTasksRigWith(t *testing.T, conflicting bool, project config.Project, models ...string) *tasksRig {
	t.Helper()
	return newTasksRigOn(t, workflowNATS(t), conflicting, project, models...)
}

func newTasksRigOn(t *testing.T, broker string, conflicting bool, project config.Project, models ...string) *tasksRig {
	t.Helper()
	proof := newLiveProofOn(t, broker)
	if len(models) != 0 {
		proof.cfg.Models = models
	}
	r := newTasksPodRig(t, &proof, conflicting)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{env: createsStagedAttests}), 1, project, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	return r
}

// createsStagedAttests is the setting of a scratch Dispatch that takes the plans a tasks rig writes:
// they name attests (planText), which this Dispatch build reads and creates only from the next
// release on, and a test process creates it when told.
var createsStagedAttests = []string{"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1"}

// newTasksPodRig is a tasks rig before its owner's rig, which its caller gives it and boots
// (newTasksRig, newLeftIssueRig): proof's daemon set to run under `runtime: kubernetes` over the
// rig's own runtime (tasksPod, which boot builds), a repository whose main holds x.txt with one
// line behind the rig's fake GitHub, and the print of what the rig saw at a failure (diagnose).
func newTasksPodRig(t *testing.T, proof *liveProof, conflicting bool) *tasksRig {
	t.Helper()
	// Boot reads runtime.kubernetes' kubeconfig whatever runtime it is given (readSandbox), so the
	// rig names an API address, which nothing dials: the runtime the boot is given is the rig's
	// own (tasksPod), as the pause rig's is.
	proof.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	root := t.TempDir()
	r := &tasksRig{repo: githubtest.GitRepository(t, "acme", "widgets", "main"), root: root,
		git: fixturegit.Isolated(t, filepath.Join(root, "home")), conflicting: conflicting,
		conflictTasks: [2]string{"a", "c"}, repairTask: "d",
		merged: map[int]string{}, told: map[string]toldCopy{}, firstRunning: map[string]map[string]record.TaskState{},
		conflictsAtStart: map[string][]string{}, lasts: map[string]string{}, tested: map[string]string{},
		changesAsked: map[string]int{}, ended: map[claim.Token]bool{}}
	r.repo.Commit(t, "main", map[string]string{"x.txt": tasksMainLine}, "x.txt holds one line")
	// App access must use GitHub's installation and token routes, but commits and refs
	// must still come from the real repository rather than the installation fixture's graph.
	app := rigGitHubCore{t: t, repository: liveRepo}
	routes := http.NewServeMux()
	routes.HandleFunc("GET /app/installations", app.installations)
	routes.HandleFunc("GET /repos/"+liveRepo+"/installation", app.installation)
	routes.HandleFunc("POST /app/installations/{id}/access_tokens", app.accessToken)
	routes.HandleFunc("GET /installation/repositories", app.repositories)
	routes.HandleFunc("/", r.serveGitHub)
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: routes.ServeHTTP})
	// Registered before the boot, so it runs after the daemon's stop and reads all it did.
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("what the tasks rig saw:\n%s", r.diagnose())
		}
	})
	return r
}

// boot starts the whole daemon on the store as it stands, as the step records' rig boots it
// (stepRecordsRig.boot), over tasksPod and the rig's GitHub. The machines read the wall clock: the
// pod's start gate (supervise.PodStarts, which a Kubernetes daemon runs) ends a role's session load
// on a timer of that clock, and the next role of the pod starts only then. Every agent of the pod
// is the rig's, which loads no session, so the load ends tasksRigLoadSettle after its agent
// registers rather than the gate's own 30 s (overrides.podLoadSettle): the next start still waits
// for that registration. The outbox sweeps its lanes every second, as the idle rig's does. The
// first boot makes the pod; a boot after a restart (restartAttestation) keeps it, so each issue's
// pod, its disk and the runtime's record of each launch outlive the daemon, as a deployment's
// restart leaves them.
func (r *tasksRig) boot() {
	r.t.Helper()
	if r.logs == nil {
		r.logs, r.readClock = &syncBuffer{}, newSwitchClock(supervise.RealClock{})
	}
	if r.pod == nil {
		r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r, pods: map[string]string{}, copies: map[string]podCopy{}}
	}
	r.pod.InPod = true
	r.rt, r.built = r.pod.Runtime, &built{}
	o := fakeRuntime(r.pod, r.built)
	o.clock = nil
	o.outboxSweep = time.Second
	o.podLoadSettle = tasksRigLoadSettle
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.githubURL
	o.taskConfirmedApplied = r.confirmations.add
	o.totalsClock = r.readClock
	logger := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.logs, nil)))
	r.d = startDaemonLogging(r.t, r.cfg, o, logger)
}

// tasksRigLoadSettle is how long the tasks rig's pod start gate holds an issue's pod after the
// agent of the start before registers (tasksRig.boot): the agents are the rig's own, which load no
// session, so nothing in the pod peaks after the registration (supervise's podLoadSettle).
const tasksRigLoadSettle = time.Millisecond

// planText is the plan.md of p, each task's needs as references to the blocks of the issue's own
// plan.md, each task's text naming the file its work writes. A step attests another task only
// where its task lists it (R24), so a task whose steps hold no step of the type implementation
// lists its needs in attests too, and its testers and reviewers attest the work they join.
func (r *tasksRig) planText(p tasksPlan) string {
	var text strings.Builder
	roles := planmodel.BuiltinRoles()
	refs := func(tasks []string) string {
		named := make([]string, len(tasks))
		for i, task := range tasks {
			named[i] = "dispatch://" + r.key + "/artifact/plan-md#b-" + task
		}
		return strings.Join(named, " ")
	}
	for _, task := range p.order {
		fmt.Fprintf(&text, ":::plan_task{#%s", task)
		if needs := p.needs[task]; len(needs) > 0 {
			fmt.Fprintf(&text, " needs=%q", refs(needs))
		}
		attests := p.attests[task]
		if p.attests == nil && len(p.owners) == 0 && len(p.issues) == 0 && !slices.ContainsFunc(strings.Fields(p.steps[task]), func(word string) bool {
			role, _, _ := strings.Cut(strings.TrimPrefix(word, planmodel.JoinMark), ":")
			return roles[role].Type == planmodel.TypeImplementation
		}) {
			attests = p.needs[task]
		}
		if len(attests) > 0 {
			fmt.Fprintf(&text, " attests=%q", refs(attests))
		}
		if slices.Contains(p.merges, task) {
			text.WriteString(` merges="true"`)
		}
		if owner := p.owners[task]; owner != "" {
			fmt.Fprintf(&text, " owner=%q", owner)
		}
		if steps, named := p.steps[task]; named || (p.owners[task] == "" && p.issues[task] == "") {
			fmt.Fprintf(&text, " steps=%q", steps)
		}
		if parent := p.parents[task]; parent != "" {
			fmt.Fprintf(&text, " parent=%q", refs([]string{parent}))
		}
		if issue := p.issues[task]; issue != "" {
			fmt.Fprintf(&text, " issue=%q", "dispatch://"+issue)
		}
		fmt.Fprintf(&text, "}\nWrite %s.txt, the work of task %s.\n:::\n\n", task, task)
	}
	return text.String()
}

// giveTasksPlan writes p as the issue's plan.md and has its architect give version 1 of it, which
// the daemon must take.
func (r *tasksRig) giveTasksPlan(p tasksPlan) {
	r.t.Helper()
	artifact := r.document("plan.md", r.planText(p))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's plan of the steps %v = %d %s, want 200", r.key, p.steps, status, body)
	}
}

// giveExamplePlan is giveTasksPlan of the spec's example plan.
func (r *tasksRig) giveExamplePlan() {
	r.t.Helper()
	r.giveTasksPlan(examplePlan)
}

// issueRepo is the repository the issue's record names.
func (r *tasksRig) issueRepo() ghrepo.Repository { return ghrepo.MustParse(liveRepo) }

// issueDir is the directory of the issue's own working copy in its pod.
func (r *tasksRig) issueDir() string {
	r.t.Helper()
	dir, err := sandbox.WorkspaceDir(r.issueRepo(), r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	return dir
}

// taskDir is the directory of the working copy of the task of branch in the issue's pod.
func (r *tasksRig) taskDir(branch string) string {
	r.t.Helper()
	dir, err := workspace.TaskDir(r.issueDir(), branch)
	if err != nil {
		r.t.Fatal(err)
	}
	return dir
}

// local maps dir in issue's pod to that pod's disk on the rig's host. Pod paths such as the clone
// directory and /sessions are shared names, not shared filesystems, across issues.
func (r *tasksRig) local(issue, dir string) string {
	return filepath.Join(r.root, "pods", issue, dir)
}

// tasksPod is the fake runtime grown the issue's pod and the working copies its shims make (the
// rig's header says how).
type tasksPod struct {
	*fake.Runtime
	rig *tasksRig
	// mu is the clone's lock: every git command in the pod, and every record below, holds it.
	mu sync.Mutex
	// pods is the pod of each Sandbox, by the Sandbox's name.
	pods map[string]string
	// creates is each pod the runtime created, `<sandbox> <pod>`, in order.
	creates []string
	// launches is each launch, its claim, method and pod, in order.
	launches []tasksPodLaunch
	// copies is each task's working copy a role's `legion working-copy` made, by its branch.
	copies map[string]podCopy
	// runs is each run of `legion working-copy`, `<claim> <branch> -> <dir>` or its error, in order.
	runs []string
	// dropsBranch makes each run name no branch, so it answers the issue's own working copy
	// (task-copies.sh's control working-copy-drops-branch).
	dropsBranch bool
	// olderImage is a pod on the worker image of the release before, whose `legion` has no
	// working-copy command: each run is refused as that `legion` refuses a command it does not know,
	// and makes nothing.
	olderImage bool
	// refusedResumes is each Resume refused because the pod's disk held no file of the session it
	// named (Resume), `<claim> <session file>`, in order.
	refusedResumes []string
}

// tasksPodLaunch is one launch into the tasks rig's pod.
type tasksPodLaunch struct {
	claim  claim.Token
	method string
	pod    string
}

// podCopy is a task's working copy in the pod: its directory, and the commit it started at.
type podCopy struct {
	dir, start string
}

// Spawn records the launch (the embedded fake) and puts it in its issue's pod (launch).
func (p *tasksPod) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if _, err := p.Runtime.Spawn(ctx, spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.launch("Spawn", spec)
}

// Resume records the launch (the embedded fake) and puts it in its issue's pod (launch). A Resume
// of a session file the pod's disk does not hold starts nothing and answers that no session store
// holds the session (runtime.ErrSessionFileMissing), naming the session and its file, as the pod's
// launcher refuses one its table holds no row of (the sandbox runtime's startRefusal); it is no
// launch, so the fake records none.
func (p *tasksPod) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if file := spec.ResumeSessionFile; file != "" {
		if _, err := os.Stat(p.rig.local(spec.Issue, file)); errors.Is(err, fs.ErrNotExist) {
			p.mu.Lock()
			p.refusedResumes = append(p.refusedResumes, string(spec.Claim)+" "+file)
			p.mu.Unlock()
			return runtime.Locator{}, fmt.Errorf("launcher %s start generation %d: the session %s is in no session store, its file %s is not on the pod's disk: %w",
				spec.Claim, spec.Generation, spec.ResumeSessionID, file, runtime.ErrSessionFileMissing)
		}
	}
	if _, err := p.Runtime.Resume(ctx, prev, spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.launch("Resume", spec)
}

// launch answers a process of spec in the pod of its issue's Sandbox, which the issue's first
// launch creates, provisioning the issue's clone and working copy on the pod's disk.
func (p *tasksPod) launch(method string, spec runtime.SpawnSpec) (runtime.Locator, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := "sandbox-" + strings.ToLower(spec.Issue)
	pod, ok := p.pods[name]
	if !ok {
		pod = fmt.Sprintf("pod-%d-%s", len(p.pods)+1, strings.ToLower(spec.Issue))
		if err := p.provision(spec); err != nil {
			return runtime.Locator{}, fmt.Errorf("provision the pod of %s: %w", spec.Issue, err)
		}
		p.pods[name] = pod
		p.creates = append(p.creates, name+" "+pod)
		p.ScriptIssuePod(spec.Issue, pod)
	}
	p.launches = append(p.launches, tasksPodLaunch{claim: spec.Claim, method: method, pod: pod})
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation(pod, spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: name, PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation}}, nil
}

// provision makes the issue's clone of the repository and the issue's working copy on its own
// branch, as the pod's init container does: at the issue's branch where GitHub holds it, as for an
// issue the release before left mid-walk, whose pod's disk held that branch's work, and at main
// before the issue's branch is on GitHub. The caller holds mu.
func (p *tasksPod) provision(spec runtime.SpawnSpec) error {
	located, err := workspace.Location(sandbox.TreeRoot, spec.Repository, spec.Issue)
	if err != nil {
		return err
	}
	clone := p.rig.local(spec.Issue, located.Clone)
	if err := os.MkdirAll(filepath.Dir(clone), 0o755); err != nil {
		return err
	}
	if _, err := p.gitLocked(filepath.Dir(clone), "clone", "--quiet", "--no-checkout", p.rig.repo.Dir(), clone); err != nil {
		return err
	}
	branch, at := claim.IssueBranch(spec.Issue), "origin/main"
	if _, err := p.gitLocked(clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
		at = "origin/" + branch
	}
	_, err = p.gitLocked(clone, "worktree", "add", "--quiet", "-B", branch, p.rig.local(spec.Issue, located.Dir), at)
	return err
}

// runWorkingCopy is the agent of token running `legion working-copy --branch branch`, which its
// task offers: it records the run and makes the working copy it names where it is not there yet
// (copyDir), or, in a pod on the older image (olderImage), is refused and makes nothing.
func (p *tasksPod) runWorkingCopy(token claim.Token, branch string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.olderImage {
		err := errors.New(`unknown command "working-copy" for "legion"`)
		p.runs = append(p.runs, fmt.Sprintf("%s %q -> error: %v", token, branch, err))
		return err
	}
	if p.dropsBranch {
		branch = ""
	}
	dir, err := p.copyDir(token, branch)
	if err != nil {
		p.runs = append(p.runs, fmt.Sprintf("%s %q -> error: %v", token, branch, err))
		return err
	}
	p.runs = append(p.runs, fmt.Sprintf("%s %q -> %s", token, branch, dir))
	return nil
}

// copyDir is the working copy `legion working-copy --branch branch` answers for claim's process,
// as that command names it (workspace.TaskDir): the issue's own workspace for no branch and for
// the issue's own, and otherwise the task's working copy beside the issue's, made here from the
// branch as GitHub holds it where it is not there yet (workspace.ProvisionTask). The caller holds
// mu.
func (p *tasksPod) copyDir(token claim.Token, branch string) (string, error) {
	var spec runtime.SpawnSpec
	for _, call := range p.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			spec = call.Spec
		}
	}
	if spec.Claim == "" {
		return "", fmt.Errorf("no launch of %s", token)
	}
	issueDir, err := sandbox.WorkspaceDir(spec.Repository, spec.Issue)
	if err != nil {
		return "", err
	}
	dir, err := workspace.TaskDir(issueDir, branch)
	if err != nil {
		return "", err
	}
	if dir == issueDir {
		return issueDir, nil
	}
	if _, made := p.copies[branch]; made {
		return dir, nil
	}
	located, err := workspace.Location(sandbox.TreeRoot, spec.Repository, spec.Issue)
	if err != nil {
		return "", err
	}
	clone := p.rig.local(spec.Issue, located.Clone)
	if _, err := p.gitLocked(clone, "fetch", "--quiet", "origin"); err != nil {
		return "", err
	}
	if _, err := p.gitLocked(clone, "worktree", "add", "--quiet", "-B", branch, p.rig.local(spec.Issue, dir), "origin/"+branch); err != nil {
		return "", err
	}
	start, err := p.gitLocked(p.rig.local(spec.Issue, dir), "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	p.copies[branch] = podCopy{dir: dir, start: start}
	return dir, nil
}

// gitLocked runs git with args in dir, the caller holding mu, and answers its output trimmed, or
// an error naming the command and what it printed.
func (p *tasksPod) gitLocked(dir string, args ...string) (string, error) {
	out, err := p.rig.git.Try(dir, append([]string{"git"}, args...)...)
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(out), nil
}

// inPod runs git with args in the pod's directory dir under the clone's lock, failing the test
// on an error.
func (r *tasksRig) inPod(dir string, args ...string) string {
	r.t.Helper()
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	out, err := r.pod.gitLocked(r.local(r.key, dir), args...)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

// copyOf is the working copy a role's `legion working-copy` made for branch, and whether one did.
func (r *tasksRig) copyOf(branch string) (podCopy, bool) {
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	made, ok := r.pod.copies[branch]
	return made, ok
}

// podLaunches is every launch so far, and every pod the runtime created.
func (r *tasksRig) podLaunches() ([]tasksPodLaunch, []string) {
	r.pod.mu.Lock()
	defer r.pod.mu.Unlock()
	return slices.Clone(r.pod.launches), slices.Clone(r.pod.creates)
}

// serveGitHub is GitHub's API as the daemon and the rig's agents call it: the repository's own
// routes (githubtest.GitRepo), a pull request answered with its merge state (pullAnswers), the open
// of a pull request with the opened event GitHub sends of it (openPull), the person of the reviews
// with write access, no review of the reviewer's own, and a GraphQL root that knows no pull
// request, as the step records' GitHub answers them; and the need a test leaves out of a join
// (omits), whose merge is answered 204 with nothing merged (mergeDropped) and whose compare with
// any head is answered ahead (compareFaked). Every other request is a 404, noted for diagnose.
func (r *tasksRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	if r.githubBefore != nil {
		r.githubBefore(req)
	}
	r.githubMu.Lock()
	oldPassControl := r.attestationCompareControl != "" && req.URL.Path == r.attestationCompareControl
	r.githubMu.Unlock()
	if oldPassControl {
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
		return
	}
	rest, ofRepo := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo)
	pull := strings.TrimPrefix(rest, "/pulls/")
	_, numbered := strconv.Atoi(pull)
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/graphql":
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
	case req.Method == http.MethodGet && ofRepo && rest == "/collaborators/"+stepRecordsPerson+"/permission":
		_, _ = io.WriteString(w, `{"permission":"write","user":{"login":"`+stepRecordsPerson+`"}}`)
	case req.Method == http.MethodGet && ofRepo && strings.HasPrefix(rest, "/pulls/") && strings.HasSuffix(rest, "/reviews"):
		_, _ = io.WriteString(w, `[]`)
	case req.Method == http.MethodGet && ofRepo && (rest == "/pulls" || (strings.HasPrefix(rest, "/pulls/") && numbered == nil)):
		r.pullAnswers(w, req)
	case req.Method == http.MethodPost && ofRepo && rest == "/pulls":
		r.openPull(w, req)
	case req.Method == http.MethodPost && ofRepo && rest == "/merges" && r.refuseAgentMerge(req):
		http.Error(w, `{"message":"Merge conflict"}`, http.StatusConflict)
	case req.Method == http.MethodPost && ofRepo && rest == "/merges" && r.mergeDropped(req):
		w.WriteHeader(http.StatusNoContent)
	case req.Method == http.MethodGet && ofRepo && r.compareFaked(rest):
		_, _ = io.WriteString(w, `{"status":"ahead","ahead_by":1,"behind_by":0}`)
	case r.repo.Handler(w, req):
	default:
		r.githubMu.Lock()
		r.unserved = append(r.unserved, req.Method+" "+req.URL.String())
		r.githubMu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

// pullAnswers is the repository's answer to a read of pull requests, each with its merge state
// as GitHub answers it: an open one mergeable and clean, and one the walk merged closed, merged,
// with its merge commit and its merge state unknown.
func (r *tasksRig) pullAnswers(w http.ResponseWriter, req *http.Request) {
	recorded := httptest.NewRecorder()
	r.repo.Handler(recorded, req)
	if recorded.Code != http.StatusOK {
		w.WriteHeader(recorded.Code)
		_, _ = w.Write(recorded.Body.Bytes())
		return
	}
	var answer any
	if err := json.Unmarshal(recorded.Body.Bytes(), &answer); err != nil {
		r.t.Errorf("decode the repository's pull requests %s: %v", recorded.Body, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	pulls, listed := answer.([]any)
	if !listed {
		pulls = []any{answer}
	}
	r.githubMu.Lock()
	for _, each := range pulls {
		pull, ok := each.(map[string]any)
		if !ok {
			continue
		}
		number, _ := pull["number"].(float64)
		if merge, ok := r.merged[int(number)]; ok {
			pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = true, time.Now().UTC().Format(time.RFC3339), merge
			pull["mergeable"], pull["mergeable_state"] = nil, "unknown"
			continue
		}
		if pull["state"] == "open" {
			pull["mergeable"], pull["mergeable_state"] = true, "clean"
		}
	}
	r.githubMu.Unlock()
	body, err := json.Marshal(answer)
	if err != nil {
		r.t.Errorf("encode the pull requests: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

// openPull is GitHub's open of a pull request: the repository's own answer (githubtest.GitRepo),
// and, where it opened one (201), the `opened` event GitHub sends of it, put on the run's broker as
// Envoy relays it (announceOpened) before the answer reaches whoever opened it. GitHub announces
// every pull request so, an agent's and the one Legion opens for a task no step of which implements
// (the outbox's openTaskPullRequest) alike. That event is how the daemon records a pull request it
// opened itself (workflow's pullRequestOpened) before any read of it: the read after a completion
// is lost to a stop of the daemon (readHandedOff), and the start's read takes no task with no
// implementer, so without it a review of the joined case's c arrives for a pull request the daemon
// does not record, and is dropped.
func (r *tasksRig) openPull(w http.ResponseWriter, req *http.Request) {
	recorded := httptest.NewRecorder()
	r.repo.Handler(recorded, req)
	if recorded.Code == http.StatusCreated {
		if err := r.announceOpened(recorded.Body.Bytes()); err != nil {
			r.t.Errorf("send GitHub's opened event of the pull request %s: %v", recorded.Body, err)
		}
	}
	for name, values := range recorded.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(recorded.Code)
	_, _ = w.Write(recorded.Body.Bytes())
}

// announceOpened publishes GitHub's `opened` event of the pull request opened, the repository's
// answer to its open, as Envoy relays a pull-request event (the fields of
// liveProof.publishPullRequest, the head branch the pull request's own, which may be a task's), with
// tryPublish, since it runs on the fake's handler; it answers what kept it off the broker.
func (r *tasksRig) announceOpened(opened []byte) error {
	var pull struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal(opened, &pull); err != nil {
		return fmt.Errorf("decode the pull request: %w", err)
	}
	payload, err := json.Marshal(map[string]string{
		"action": "opened", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(pull.Number),
		"head_sha": pull.Head.SHA, "base_ref": pull.Base.Ref, "head_ref": pull.Head.Ref, "head_repo": liveRepo,
		"title": pull.Title, "body": pull.Body, "url": pull.HTMLURL, "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return fmt.Errorf("encode the opened event of #%d: %w", pull.Number, err)
	}
	_, err = r.tryPublish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), pull.Number), "github",
		fmt.Sprintf("pr-%d-opened", pull.Number), string(payload))
	return err
}

func (r *tasksRig) refuseAgentMerge(req *http.Request) bool {
	r.githubMu.Lock()
	defer r.githubMu.Unlock()
	if r.refuseMergeOf == "" || req.Header.Get("Authorization") != "Bearer agent-of-"+r.refuseMergeOf {
		return false
	}
	r.refuseMergeOf = ""
	return true
}

// joinOmission is a need a join leaves out while the fake GitHub answers as though it were in: a
// merge into the join branch into of a ref need answers true of, the need's branch or commit, is
// answered as GitHub answers a base that holds its head already, 204 with nothing merged
// (mergeDropped), and a compare from such a ref to any head is answered ahead, as of a head that
// holds it (compareFaked), so the join's own check of its inputs at the head it made finds each in.
type joinOmission struct {
	into string
	need func(ref string) bool
}

// mergeDropped says whether req, a merge of one branch into another, is a merge of the need a
// test leaves out of a join into that join branch (omits), by the base and the head its body
// names, and gives req its body back for the repository to read where it is not.
func (r *tasksRig) mergeDropped(req *http.Request) bool {
	if r.omits == nil {
		return false
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		r.t.Errorf("read the merge %s: %v", req.URL, err)
		return false
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	var merge struct {
		Base string `json:"base"`
		Head string `json:"head"`
	}
	if err := json.Unmarshal(body, &merge); err != nil {
		return false
	}
	return merge.Base == r.omits.into && r.omits.need(merge.Head)
}

// compareFaked says whether rest, a path under the repository, is a compare from the head of the
// need a test leaves out of a join (omits), `/compare/<base>...<head>`.
func (r *tasksRig) compareFaked(rest string) bool {
	compared, ok := strings.CutPrefix(rest, "/compare/")
	base, _, ranged := strings.Cut(compared, "...")
	return r.omits != nil && ok && ranged && r.omits.need(base)
}

// hub sends one request to the fake GitHub as the agent of task, its bearer naming it, requires
// want, and decodes the answer into into when it is not nil.
func (r *tasksRig) hub(task, method, path string, body any, want int, into any) {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(method, r.githubURL+path, bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-of-"+task)
	request.Header.Set("Content-Type", "application/json")
	status, answer := r.send(request)
	if status != want {
		r.t.Fatalf("%s %s as the agent of %s = %d %s, want %d", method, path, task, status, answer, want)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			r.t.Fatalf("decode %s %s: %v", method, path, err)
		}
	}
}

// openPullOf is the number of the pull request open on branch, 0 for none.
func (r *tasksRig) openPullOf(branch string) int {
	for _, pull := range r.repo.PullRequests() {
		if pull.Head == branch && pull.State == "open" {
			return pull.Number
		}
	}
	return 0
}

// ancestor is whether commit is an ancestor of, or is, of, in the repository.
func (r *tasksRig) ancestor(commit, of string) bool {
	r.t.Helper()
	out, err := r.git.Try(r.repo.Dir(), "git", "merge-base", "--is-ancestor", commit, of)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false
	}
	r.t.Fatalf("git merge-base --is-ancestor %s %s: %v: %s", commit, of, err, out)
	return false
}

// fileAt is the content of path at rev in the repository.
func (r *tasksRig) fileAt(rev, path string) string {
	r.t.Helper()
	return r.git.Raw(r.repo.Dir(), "git", "show", rev+":"+path)
}

// taskStep is what a prompt tells its agent, as the walk reads it.
type taskStep struct {
	text  string
	task  string
	phase string
	place int
	// branch and dir are the working copy its line names.
	branch, dir string
}

var (
	workingCopyLinePattern = regexp.MustCompile(`(?m)^Working copy: branch (\S+?)(?:, directory (\S+?))?\.$`)
	phaseLinePattern       = regexp.MustCompile(`Issue: \S+\. Phase: (\w+)\.`)
	taskLinePattern        = regexp.MustCompile(` Task: ([a-z0-9-]+)\.`)
	stepLinePattern        = regexp.MustCompile(` Step (\d+) of \d+: `)
	pullBasePattern        = regexp.MustCompile(`Open the pull request of this task against (\S+?): gh pr create --base`)
	joinRepairRef          = `'exactly\(remote_bookmarks\(exact:"([^"]+)", exact:"origin"\), 1\)'`
	joinRepairPattern      = regexp.MustCompile(` new ` + joinRepairRef + ` ((?:` + joinRepairRef + ` )+)-m "([^"]+)"`)
	joinRepairHeads        = regexp.MustCompile(joinRepairRef)
)

// taskStepOf reads prompt as a step of a task; ok is false for a prompt that names no working copy,
// no phase or no task.
func taskStepOf(prompt shimwire.Prompt) (taskStep, bool) {
	step := taskStep{text: prompt.Message}
	copyLine := workingCopyLinePattern.FindStringSubmatch(prompt.Message)
	phaseLine := phaseLinePattern.FindStringSubmatch(prompt.Message)
	taskLine := taskLinePattern.FindStringSubmatch(prompt.Message)
	if copyLine == nil || phaseLine == nil || taskLine == nil {
		return step, false
	}
	step.branch, step.dir, step.phase, step.task = copyLine[1], copyLine[2], phaseLine[1], taskLine[1]
	if place := stepLinePattern.FindStringSubmatch(prompt.Message); place != nil {
		step.place, _ = strconv.Atoi(place[1])
	}
	return step, true
}

// copy is the working copy the step's line names.
func (s taskStep) copy() toldCopy {
	return toldCopy{branch: s.branch, dir: s.dir}
}

// copyFor is the working copy a step on branch is told, for every role: workspace.TaskDir
// derives it from the issue's own working copy and the branch.
func (r *tasksRig) copyFor(branch string) toldCopy {
	r.t.Helper()
	return toldCopy{branch: branch, dir: r.taskDir(branch)}
}

// attach makes an agent of each claim the daemon launched that the rig plays none of yet
// (agentOf), and a new pane of a claim whose pane the test ended, or whose relaunch it awaits
// (ended), at that claim's next launch, once the pane the rig played is closed (closeConn): the
// launch stopped that pane, as the daemon stops a process through the runtime before it launches
// the claim again, and the fake runtime's stop closes no pane, so the claim's stream takes the new
// pane's hello only once the old pane's connection is gone. It reads each claim's last launch. The
// daemon's restart of a reviewer the rig plays at a new head (restartsReviewer) ends that
// reviewer's pane, and its agent goes on in its session in the new launch's pane (paneAgain);
// every other launch again of a claim whose pane the rig plays and the test did not end fails the
// walk.
func (r *tasksRig) attach() {
	r.t.Helper()
	calls := r.rt.Calls()
	last := map[claim.Token]runtime.SpawnSpec{}
	var order []claim.Token
	for _, call := range calls {
		if call.Method != "Spawn" && call.Method != "Resume" {
			continue
		}
		if _, seen := last[call.Spec.Claim]; !seen {
			order = append(order, call.Spec.Claim)
		}
		last[call.Spec.Claim] = call.Spec
	}
	for _, token := range order {
		spec := last[token]
		c, ok := r.claims[token]
		switch {
		case !ok:
			r.agentOf(spec)
		case c.bootToken == spec.BootToken:
		case r.ended[token]:
			delete(r.ended, token)
			c.closeConn()
			r.agentOf(spec)
		case restartsReviewer(calls, c, spec):
			r.paneAgain(c)
		default:
			r.t.Fatalf("the daemon launched %s again (generation %d) after the rig met its agent", token, spec.Generation)
		}
	}
}

// reviewerRestart says whether spec, a launch of a claim whose agent the rig plays in session, is
// the daemon's restart of a reviewer at a new head: a launch of a reviewer's claim that resumes
// session (resumedSession) and gives it a head to review (runtime.SpawnSpec.ReviewHead) other than
// the one from, that claim's launch before it, gave. The daemon keeps a reviewer's process at the
// head it was launched to review, and starts it again on its session at the head the record holds
// before it hands it a task at another (supervise's reviewHeadHolds; specs.workerSpawnSpec reads
// the head through reviewCommits). It is the one launch again of a claim that the rigs take as the
// agent they play going on in its session (attach, liveTasksRun.attachOn, liveTasksRun.onePodOf).
func reviewerRestart(session string, from, spec runtime.SpawnSpec) bool {
	return spec.Role == claim.RoleReviewer && resumedSession(spec) == session && spec.ReviewHead != from.ReviewHead
}

// restartsReviewer says whether spec, the last launch of the claim of c, an agent the rig plays, is
// the daemon's restart of that reviewer at a new head (reviewerRestart) from the launch c's pane
// plays, which calls, the runtime's calls, hold under c's boot token.
func restartsReviewer(calls []fake.Call, c *stepClaimant, spec runtime.SpawnSpec) bool {
	i := slices.IndexFunc(calls, func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.BootToken == c.bootToken
	})
	return i >= 0 && reviewerRestart(c.session, calls[i].Spec, spec)
}

// paneAgain ends c's pane, its shim's connection closed as a test ends a pane (closeConn), and has
// c's agent go on in its session in the pane of its claim's last launch (stepClaimant.relaunched):
// the shim connected with that launch's boot token, the session registered again and the agent
// ready at the launch's generation. c is the agent the walk goes on playing, so a prompt the old
// pane was given that the walk has not taken stays in c's prompts, ahead of the new pane's.
func (r *tasksRig) paneAgain(c *stepClaimant) {
	r.t.Helper()
	c.closeConn()
	c.relaunched()
}

// resumedSession is the session whose file spec resumes (runtime.SpawnSpec.ResumeSessionFile),
// named for its file, as sessionFile names it; "" for a launch that resumes none.
func resumedSession(spec runtime.SpawnSpec) string {
	if spec.ResumeSessionFile == "" {
		return ""
	}
	return strings.TrimSuffix(path.Base(spec.ResumeSessionFile), ".jsonl")
}

// agentOf is the agent of spec's launch as its pane reaches the daemon, as workerOf makes a
// role's: the shim connected with the launch's boot token, the session registered, and the agent
// ready at the launch's generation. A launch that resumes a session file registers in that
// session, as the plugin of a resumed process does (the fence refuses another session on a claim
// that records one); every other launch registers a session of its own, named for the claim's
// agent. The session's file is kept on the pod's disk (keepSessionFile), where a Resume finds it.
// An architect's pane hands the walk each step of a task it is given (stepClaimant.walksSteps), and
// every pane begins the turn of a prompt that arrives while it is in no turn at once
// (stepClaimant.turnsAtArrival), which the walk then takes (take).
func (r *tasksRig) agentOf(spec runtime.SpawnSpec) *stepClaimant {
	t := r.t
	t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	_, name, _ := spec.Claim.Cut()
	session := r.newSession(string(name))
	if resumed := resumedSession(spec); resumed != "" {
		session = resumed
	}
	r.keepSessionFile(spec.Issue, session)
	c := &stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: spec.Issue, tree: spec.Tree, role: spec.Role,
		session: session, model: stepRecordsModel, setModel: stepRecordsModel,
		bootToken: spec.BootToken, sh: dialCountingShim(t, address, spec.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.walksSteps.Store(spec.Role == claim.RoleArchitect)
	c.turnsAtArrival.Store(true)
	c.secret = c.register(spec.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(spec.Generation)
	r.claims[spec.Claim] = c
	return c
}

// keepSessionFile writes the file of session (sessionFile) on issue's pod disk, as the agent's
// harness writes its session.
func (r *tasksRig) keepSessionFile(issue, session string) {
	r.t.Helper()
	file := r.local(issue, sessionFile(session))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"type":"session","id":"`+session+`"}`+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// nextPrompt waits for the next prompt any agent of the issue is given, meeting each launch on
// the way (attach), and answers it with its agent: a prompt held back first (queue), then the
// agents in token order. It observes the tasks at the prompt (observe).
func (r *tasksRig) nextPrompt(what string) (*stepClaimant, shimwire.Prompt) {
	r.t.Helper()
	if len(r.queue) > 0 {
		next := r.queue[0]
		r.queue = r.queue[1:]
		return next.agent, next.prompt
	}
	var got takenPrompt
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		r.attach()
		r.observe()
		tokens := make([]claim.Token, 0, len(r.claims))
		for token := range r.claims {
			tokens = append(tokens, token)
		}
		slices.Sort(tokens)
		for _, token := range tokens {
			select {
			case prompt := <-r.claims[token].prompts:
				got = takenPrompt{agent: r.claims[token], prompt: prompt}
				return true
			default:
			}
		}
		return false
	}) {
		r.t.Fatalf("no agent of %s was given %s within %s", r.key, what, stepRecordsWait)
	}
	first, _, _ := strings.Cut(got.prompt.Message, "\n")
	step, _ := taskStepOf(got.prompt)
	r.prompts = append(r.prompts, fmt.Sprintf("%s: task %s, %s step %d (%s)", got.agent.token, step.task, step.phase, step.place, first))
	r.observe()
	return got.agent, got.prompt
}

// taskStates is the state of each task of the issue's plan as the store holds it now.
func (r *tasksRig) taskStates() map[string]record.TaskState {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, state from plan_tasks where issue = $1
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key)
	if err != nil {
		r.t.Fatalf("read the tasks of %s: %v", r.key, err)
	}
	defer rows.Close()
	states := map[string]record.TaskState{}
	for rows.Next() {
		var task, state string
		if err := rows.Scan(&task, &state); err != nil {
			r.t.Fatal(err)
		}
		states[task] = record.TaskState(state)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return states
}

// taskRows is each task of the issue's plan as the store holds it now: its state, what its step
// waits for, and whether a run of its steps is open.
func (r *tasksRig) taskRows() map[string]taskRow {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select t.task, t.state, t.step_wait, exists (select 1 from step_starts s
			where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.run = $2)
		from plan_tasks t where t.issue = $1 and t.generation = (select max(generation) from plan_tasks where issue = $1)`,
		r.key, string(record.RunOpen))
	if err != nil {
		r.t.Fatalf("read the tasks of %s: %v", r.key, err)
	}
	defer rows.Close()
	tasks := map[string]taskRow{}
	for rows.Next() {
		var task, state, wait string
		var open bool
		if err := rows.Scan(&task, &state, &wait, &open); err != nil {
			r.t.Fatal(err)
		}
		tasks[task] = taskRow{state: record.TaskState(state), wait: record.StepWait(wait), open: open}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return tasks
}

// joinConflicts is each need of task that GitHub refused to join, as the store holds it now.
func (r *tasksRig) joinConflicts(task string) []string {
	r.t.Helper()
	var conflicts []string
	if err := r.st.Pool().QueryRow(context.Background(), `select join_conflicts from plan_tasks where issue = $1 and task = $2
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key, task).Scan(&conflicts); err != nil {
		r.t.Fatalf("read the join conflicts of task %s of %s: %v", task, r.key, err)
	}
	return conflicts
}

// observe keeps, for each task the store holds running or done for the first time, the state
// of every task at that moment (firstRunning).
func (r *tasksRig) observe() {
	r.t.Helper()
	states := r.taskStates()
	for task, state := range states {
		if _, seen := r.firstRunning[task]; !seen && (state == record.TaskRunning || state == record.TaskDone) {
			r.firstRunning[task] = states
		}
	}
}

// take is c's turn on prompt, which tells step: the turn the pane began as the prompt arrived
// (stepClaimant.turnsAtArrival), once the daemon holds it (awaitTurn), or else one it starts now, as
// take does. It keeps the step with the agent that took it and every task as the store holds it
// then (walked), runs the `legion working-copy` its task offers (startChange), and keeps the
// working copy a task's first step names (told) and the needs GitHub refused to join for it then
// (conflictsAtStart).
func (r *tasksRig) take(c *stepClaimant, prompt shimwire.Prompt, step taskStep) {
	r.t.Helper()
	if before, begun := c.begunAt(prompt); begun {
		c.awaitTurn(prompt, before)
	} else {
		c.answer()
		c.startTurn(prompt)
	}
	r.walked = append(r.walked, walkedStep{taskStep: step, token: c.token, session: c.session, tasks: r.taskRows()})
	r.startChange(c, step)
	if step.place == 1 && step.phase != string(phase.Retro) && step.phase != string(phase.Merging) {
		if _, ok := r.told[step.task]; !ok {
			r.told[step.task] = step.copy()
			r.conflictsAtStart[step.task] = r.joinConflicts(step.task)
		}
	}
}

// workingCopyBranch is the task branch a task's offered `legion working-copy --branch` names
// (workflow's workingCopyOffer), and false where the task names none, or names the start of the
// working copy at the issue's branch of a next change (`--base`), which no plan of this rig's issues
// gives.
func workingCopyBranch(task string) (string, bool) {
	_, rest, found := strings.Cut(task, "`legion working-copy --branch ")
	if !found {
		return "", false
	}
	line, _, _ := strings.Cut(rest, "`")
	branch, more, _ := strings.Cut(line, " ")
	return branch, more == ""
}

// startChange is c's agent, at the start of its turn on step, running the `legion working-copy
// --branch` its task offers on a task's own branch (runWorkingCopy), which makes that task's copy
// beside the issue's where it is not there yet. The send of the task made no copy and asked the
// runtime to change none: before the first run for a branch its copy is not on the pod's disk, and
// the runtime holds no adoption of any working copy. A task on the issue's own branch, or one that
// offers no such command, makes nothing: its step works where its working copy line names, and an
// implementer told a copy nobody made fails the walk (implement).
func (r *tasksRig) startChange(c *stepClaimant, step taskStep) {
	r.t.Helper()
	if adopted := r.rt.CallsOf("AdoptWorkingCopy"); len(adopted) != 0 {
		r.t.Fatalf("the daemon asked the runtime to adopt a working copy %d times (%+v): want each send to change no copy, and each role to make its own with `legion working-copy`", len(adopted), adopted)
	}
	branch, offered := workingCopyBranch(step.text)
	if !offered || branch == claim.IssueBranch(r.key) {
		return
	}
	if _, made := r.copyOf(branch); !made {
		if _, err := os.Stat(r.local(r.key, r.taskDir(branch))); err == nil {
			r.t.Fatalf("the working copy of %s stood on the pod's disk before %s ran `legion working-copy --branch %s`: want the send to make none", branch, c.token, branch)
		}
	}
	if err := r.pod.runWorkingCopy(c.token, branch); err != nil {
		r.t.Fatalf("%s's `legion working-copy --branch %s`: %v", c.token, branch, err)
	}
}

// passOver is c's agent taking prompt, which tells no step of a task, in a turn that ends at
// once, as an agent that has nothing to do for it: the turn the pane began as the prompt arrived,
// or else one it starts now.
func (r *tasksRig) passOver(c *stepClaimant, prompt shimwire.Prompt) {
	r.t.Helper()
	if _, begun := c.begunAt(prompt); !begun {
		c.answer()
		c.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	}
	c.waitState(supervise.StateWorking)
	c.endTurn()
}

// takeStarts takes the first steps of tasks, each given to its own agent, holding back every
// other prompt given meanwhile (queue), and keeps the state of every task once all are taken
// (together).
func (r *tasksRig) takeStarts(tasks ...string) map[string]takenPrompt {
	r.t.Helper()
	taken := map[string]takenPrompt{}
	var held []takenPrompt
	for len(taken) < len(tasks) {
		c, prompt := r.nextPrompt("the first steps of tasks " + strings.Join(tasks, ", "))
		step, ok := taskStepOf(prompt)
		if _, dup := taken[step.task]; !ok || step.place != 1 || !slices.Contains(tasks, step.task) || dup {
			held = append(held, takenPrompt{agent: c, prompt: prompt})
			continue
		}
		taken[step.task] = takenPrompt{agent: c, prompt: prompt}
	}
	r.queue = append(held, r.queue...)
	for _, task := range tasks {
		step, _ := taskStepOf(taken[task].prompt)
		r.take(taken[task].agent, taken[task].prompt, step)
	}
	r.together = r.taskStates()
	return taken
}

// walk runs the example plan to its merge: it takes the first steps of a and b together, works
// a's and then b's, and then works each step the daemon gives, in the order given, until the
// issue is done.
func (r *tasksRig) walk() {
	r.t.Helper()
	r.giveExamplePlan()
	r.openGate(phase.Implementing)
	r.walkFromGate()
}

// walkFromGate is walk from the moment the gate opened.
func (r *tasksRig) walkFromGate() {
	r.t.Helper()
	starts := r.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		r.workStep(starts[task].agent, step)
	}
	r.walkOn(nil)
}

// walkOn works each step the daemon gives an agent of the issue, in the order given (nextStep,
// workStep), until the issue is done, or until until, where it is not nil, answers true, which it
// asks before it waits for each prompt.
func (r *tasksRig) walkOn(until func() bool) {
	r.t.Helper()
	for !r.done && (until == nil || !until()) {
		c, step := r.nextStep("the next step of " + r.key)
		r.workStep(c, step)
	}
}

// nextStep is the next prompt any agent of the issue is given that tells a step of a task, taken,
// with its agent: stepWhere of every step.
func (r *tasksRig) nextStep(what string) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere(what, func(taskStep) bool { return true })
}

// stepWhere is the first prompt any agent of the issue is given (nextPrompt) that tells a step of a
// task that want holds of, taken (take), with its agent. It passes over each prompt that tells no
// step (passOver), and holds back each step that want does not hold of (queue), in the order given,
// for the walk to take after it. The daemon gives some steps to two agents in one move and promises
// no order between their prompts: the pass of the last step of the task that merges starts its
// merger and gives its retro beside it (workflow's giveRetroBesideMerge). A test that waits for one
// such step names it here, so either order of arrival passes, and a step that never comes still
// fails the wait.
func (r *tasksRig) stepWhere(what string, want func(taskStep) bool) (*stepClaimant, taskStep) {
	r.t.Helper()
	var held []takenPrompt
	for {
		c, prompt := r.nextPrompt(what)
		step, ok := taskStepOf(prompt)
		switch {
		case !ok:
			r.passOver(c, prompt)
		case want(step):
			r.queue = append(held, r.queue...)
			r.take(c, prompt, step)
			return c, step
		default:
			held = append(held, takenPrompt{agent: c, prompt: prompt})
		}
	}
}

func (r *tasksRig) signOffAs(c *stepClaimant, issue, task string) (int, string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff",
		api.SignOffRequest{GrantID: c.grant(), Issue: issue, Task: task}, false)
	return status, string(body)
}

// workStep is c's agent working step, a step of a task it took, as the step's phase does: a review
// requests changes while the walk is to ask for some of its task (changesAsked), and approves
// otherwise. afterStep then runs, where a test set it.
func (r *tasksRig) workStep(c *stepClaimant, step taskStep) {
	r.t.Helper()
	switch phase.Phase(step.phase) {
	case phase.Implementing:
		r.implement(c, step)
	case phase.Reviewing:
		if r.changesAsked[step.task] > 0 {
			r.changesAsked[step.task]--
			r.requestChanges(c, step)
		} else {
			r.review(c, step)
		}
	case phase.Testing:
		r.test(c, step)
	case phase.Retro:
		r.retroOf(c, step)
	case phase.Merging:
		r.mergeOf(step)
	default:
		r.t.Fatalf("%s was given task %s in %s, a phase the rig's plans run no step in: %q", c.token, step.task, step.phase, step.text)
	}
	if r.afterStep != nil {
		r.afterStep(c, step)
	}
}

// workOf is the files the implementer of task writes: <task>.txt, with a new revision on each
// implementation after the first, and, for a and c of a conflicting walk, x.txt with its one line
// changed. The revision follows the implementation steps the walk took, including the current
// step (take), so a requested change produces new work rather than an empty commit.
func (r *tasksRig) workOf(task string) map[string]string {
	work := "the work of task " + task + "\n"
	if attempt := r.took(task, phase.Implementing); attempt > 1 {
		work += fmt.Sprintf("revision %d\n", attempt-1)
	}
	files := map[string]string{task + ".txt": work}
	if r.conflicting && slices.Contains(r.conflictTasks[:], task) {
		files["x.txt"] = "the line task " + task + " wrote\n"
	}
	return files
}

// implement is the implementer of step's task: in the directory its task names, which must be the
// working copy of its branch, it brings that branch up to origin, repairs the join its task names
// (repairJoin), commits the task's work, pushes the branch, opens its pull request against the
// base its task names, writes its handoff record and completes.
func (r *tasksRig) implement(c *stepClaimant, step taskStep) api.HandoffCompleteRequest {
	t := r.t
	t.Helper()
	at := r.local(r.key, step.dir)
	on, err := r.git.Try(at, "git", "rev-parse", "--abbrev-ref", "HEAD")
	if step.dir == "" || err != nil || strings.TrimSpace(on) != step.branch {
		t.Fatalf("the implementer of task %s is told the directory %q on %s, which holds no working copy of that branch in the issue's pod (git answered %q, %v)",
			step.task, step.dir, step.branch, strings.TrimSpace(on), err)
	}
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	if _, err := r.git.Try(at, "git", "merge-base", "--is-ancestor", "HEAD", "origin/"+step.branch); err == nil {
		r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	}
	if step.task == r.repairTask && step.place == 1 {
		r.repairJoin(step)
	}
	for path, content := range r.workOf(step.task) {
		if err := os.WriteFile(filepath.Join(at, path), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": the work of task "+step.task)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	last := r.inPod(step.dir, "rev-parse", "HEAD")
	if head := r.repo.Head(t, step.branch); head != last {
		t.Fatalf("GitHub holds %s at %s after the implementer of task %s pushed %s from %s", step.branch, head, step.task, last, step.dir)
	}
	r.lasts[step.task] = last
	if step.task == r.repairTask && r.conflicting {
		r.joinRepaired = r.repo.Head(t, step.branch+claim.JoinBranchSuffix)
	}
	if r.openPullOf(step.branch) == 0 {
		base := "main"
		if named := pullBasePattern.FindStringSubmatch(step.text); named != nil {
			base = named[1]
		}
		r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{"title": r.key + ": " + step.task,
			"head": step.branch, "base": base, "body": "Dispatch: " + r.key}, http.StatusCreated, nil)
	}
	req := api.HandoffCompleteRequest{GrantID: c.grant(), Summary: "implemented task " + step.task, Commit: last,
		Report: r.report(c.session, "implement")}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false); status != http.StatusOK {
		t.Fatalf("the completion of the implementer of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
	return req
}

// repairJoin is the repair of the join that the first step of d is told, where it is told one
// (joinToRepair): in d's working copy, a merge of the join branch at its head on GitHub with the
// head of each need GitHub could not join, x.txt holding the line of each, pushed to the join
// branch; d's own work then starts from it on d's branch. It keeps the text that told it (repair).
func (r *tasksRig) repairJoin(step taskStep) {
	t := r.t
	t.Helper()
	told := joinRepairPattern.FindStringSubmatch(step.text)
	if told == nil {
		return
	}
	r.repair = step.text
	join, heads, message := told[1], joinRepairHeads.FindAllStringSubmatch(told[2], -1), told[4]
	r.inPod(step.dir, "checkout", "--quiet", "--detach", "origin/"+join)
	merge := []string{"merge", "--quiet", "--no-ff", "--no-commit"}
	for _, head := range heads {
		merge = append(merge, "origin/"+head[1])
	}
	// The merge stops at the conflict, which is what the repair is for.
	r.pod.mu.Lock()
	_, _ = r.pod.gitLocked(r.local(r.key, step.dir), merge...)
	r.pod.mu.Unlock()
	lines := ""
	for _, task := range r.conflictTasks {
		lines += "the line task " + task + " wrote\n"
	}
	if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), "x.txt"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", message)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+join)
	r.inPod(step.dir, "checkout", "--quiet", "-B", step.branch, "HEAD")
}

// review is the reviewer of step's task: a person approves the head of the task's pull request
// on the stream, and the reviewer writes its handoff record and completes at that head.
func (r *tasksRig) review(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the reviewer of task %s is given its review with no pull request open on %s", step.task, step.branch)
	}
	head := r.repo.Head(t, step.branch)
	r.waitProcessed(r.personReviews(number, "APPROVED", head))
	req := api.HandoffCompleteRequest{Summary: "approved task " + step.task, Commit: head}
	req.Report = r.report(c.session, "review")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the completion of the reviewer of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

// requestChanges is the review of step's task that fails: the reviewer ends its turn, and a person
// requests changes at the head of the task's pull request on the stream, as the step records'
// walk fails a review (stepRecordsRig.review), which sends the task back to its implementer.
func (r *tasksRig) requestChanges(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the reviewer of task %s is given its review with no pull request open on %s", step.task, step.branch)
	}
	c.endTurn()
	r.waitProcessed(r.personReviews(number, "CHANGES_REQUESTED", r.repo.Head(t, step.branch)))
}

// personReviews publishes a person with write access submitting state on pull request number at
// head, as Envoy relays GitHub's review (stepRecordsRig.publishReviewBy), and answers its event.
func (r *tasksRig) personReviews(number int, state, head string) string {
	r.t.Helper()
	r.reviews++
	payload, err := json.Marshal(map[string]string{
		"action": "submitted", "kind": "review", "repo": liveRepo, "number": strconv.Itoa(number), "state": state,
		"commit_id": head, "head_sha": head, "author": stepRecordsPerson, "body": "round " + strconv.Itoa(r.reviews),
		"review_id": strconv.Itoa(number*1000 + r.reviews), "submitted_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d.review", intake.GitHubRepositoryPrefix(r.issueRepo()), number)
	return r.publish(subject, "github", fmt.Sprintf("review-%d-%d", number, r.reviews), string(payload))
}

// test is the tester of step's task: it reads every file of the working copy its task names
// (tested), writes its handoff record and passes.
func (r *tasksRig) test(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	at := r.local(r.key, step.dir)
	for _, path := range strings.Fields(r.inPod(step.dir, "ls-files")) {
		content, err := os.ReadFile(filepath.Join(at, path))
		if err != nil {
			t.Fatalf("the tester of task %s reads %s in %s: %v", step.task, path, step.dir, err)
		}
		r.tested[path] = string(content)
	}
	req := api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: r.inPod(step.dir, "rev-parse", "HEAD")}
	req.Report = r.report(c.session, "test")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the tester's completion of task %s = %d %s, want 200", step.task, status, body)
	}
	c.endTurn()
}

// retroOf is the retro of the task that merges, rating the plan at the head of its branch, by c,
// the agent the retro's task went to, which it keeps (retroBy) once the daemon took the completion.
func (r *tasksRig) retroOf(c *stepClaimant, step taskStep) {
	t := r.t
	t.Helper()
	req := r.retroCompletion(&record.PlanRating{Rating: 4, Reason: "The plan fit the work."})
	req.Commit = r.repo.Head(t, step.branch)
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("the retro of task %s by %s = %d %s, want 200", step.task, c.token, status, body)
	}
	r.retroBy = c.token
	c.endTurn()
}

// mergeOf is the last merge in a walk whose issue can close without another report.
func (r *tasksRig) mergeOf(step taskStep) {
	r.t.Helper()
	r.mergeTaskPull(step)
	r.waitPhase(phase.Done)
	r.done = true
}

// mergeTaskPull has the scripted merger merge one task's pull request and relay GitHub's event.
func (r *tasksRig) mergeTaskPull(step taskStep) int {
	_, _, _, _, number := r.landPull(step)
	return number
}

func (r *tasksRig) publishTaskMerge(step taskStep) (int, string) {
	_, sha, _, _, number := r.landPull(step)
	return number, sha
}

func (r *tasksRig) landPull(step taskStep) (head, sha, event string, landed time.Time, number int) {
	t := r.t
	t.Helper()
	number = r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the merger of task %s is given its merge with no pull request open on %s", step.task, step.branch)
	}
	head = r.repo.Head(t, step.branch)
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": step.branch,
		"commit_message": fmt.Sprintf("Merge pull request #%d from %s", number, step.branch)}, http.StatusCreated, &merge)
	landed = time.Now().UTC()
	event = r.announceTaskMerge(step, number, head, merge.SHA, landed)
	r.waitProcessed(event)
	return head, merge.SHA, event, landed, number
}

func (r *tasksRig) announceTaskMerge(step taskStep, number int, head, merge string, landed time.Time) string {
	r.t.Helper()
	r.hub(step.task, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merge
	r.githubMu.Unlock()
	return publishRigPull(&r.liveProof, rigGitHubPull{
		number: number, repository: liveRepo, branch: step.branch, head: head, base: "main",
		merged: true, merge: merge, mergedAt: landed, updatedAt: landed,
	}, r.key+": "+step.task, "Dispatch: "+r.key, "closed", fmt.Sprintf("pr-%d-merged", number))
}

// diagnose is what the rig saw, for a failure: the tasks as the store holds them, the order the
// walk saw each task first run in, what each task's first step was told, the working copies the
// roles' `legion working-copy` made, the commits each implementer pushed, every launch with its pod and every
// pod created, each Resume the pod refused, the pull requests, the requests GitHub had no route
// for, every prompt, each step the walk took with the claim and the session that took it, and the
// last of the daemon's log. A rig that failed before it had its owner's rig (newTasksPodRig's
// callers) prints what it has.
func (r *tasksRig) diagnose() string {
	var out strings.Builder
	if r.ownerStepsRig == nil {
		return "the rig failed before its daemon's store and Dispatch were set up\n"
	}
	if r.st != nil {
		rows, err := r.st.Pool().Query(context.Background(), `select task, state, branch, needs, join_conflicts, step_wait from plan_tasks
			where issue = $1 order by generation, task`, r.key)
		if err == nil {
			for rows.Next() {
				var task, state, branch, wait string
				var needs, conflicts []string
				if rows.Scan(&task, &state, &branch, &needs, &conflicts, &wait) == nil {
					fmt.Fprintf(&out, "task %s: %s on %q, needs %v, join conflicts %v, step wait %q\n", task, state, branch, needs, conflicts, wait)
				}
			}
			rows.Close()
		} else {
			fmt.Fprintf(&out, "the tasks could not be read: %v\n", err)
		}
	}
	fmt.Fprintf(&out, "the states when each task first ran: %v\nthe states once a and b were both taken: %v\n", r.firstRunning, r.together)
	fmt.Fprintf(&out, "the working copies the first steps were told: %v\nthe join conflicts at each start: %v\n", r.told, r.conflictsAtStart)
	fmt.Fprintf(&out, "the last commit of each task: %v\nthe head of d's join branch after d's work: %q\nthe files e's tester read: %v\n", r.lasts, r.joinRepaired, r.tested)
	if r.pod != nil {
		r.pod.mu.Lock()
		fmt.Fprintf(&out, "the working copies `legion working-copy` made: %v\nits runs: %s\nthe Resumes refused for a session file not on the pod's disk: %v\nthe pods created: %v\nthe launches:\n",
			r.pod.copies, strings.Join(r.pod.runs, "; "), r.pod.refusedResumes, r.pod.creates)
		for _, launch := range r.pod.launches {
			fmt.Fprintf(&out, "  %s %s in %s\n", launch.method, launch.claim, launch.pod)
		}
		r.pod.mu.Unlock()
	}
	for _, pull := range r.repo.PullRequests() {
		fmt.Fprintf(&out, "pull request #%d: %s into %s, %s, opened with %q\n", pull.Number, pull.Head, pull.Base, pull.State, pull.OpenedWith)
	}
	r.githubMu.Lock()
	fmt.Fprintf(&out, "the requests GitHub had no route for: %v\n", r.unserved)
	r.githubMu.Unlock()
	fmt.Fprintf(&out, "the prompts:\n  %s\n", strings.Join(r.prompts, "\n  "))
	fmt.Fprintf(&out, "the steps the walk took:\n")
	for _, step := range r.walked {
		fmt.Fprintf(&out, "  task %s, %s step %d on %s in %s, taken by %s in session %s; the tasks then: %v\n",
			step.task, step.phase, step.place, step.branch, step.dir, step.token, step.session, step.tasks)
	}
	if r.logs != nil {
		lines := strings.Split(strings.TrimSpace(r.logs.String()), "\n")
		if len(lines) > 120 {
			lines = lines[len(lines)-120:]
		}
		fmt.Fprintf(&out, "the daemon's log, its last %d lines:\n%s\n", len(lines), strings.Join(lines, "\n"))
	}
	return out.String()
}
