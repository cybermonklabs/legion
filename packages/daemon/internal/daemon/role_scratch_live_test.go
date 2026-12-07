//go:build e2e

// The scratch world the role-behaviour checks of dispatch://INFRA-6331 run Legion's rebuilt
// phase workers in (c-comments, c-defect-class, c-no-idle-merge, c-task-skills, c-fast-loop and
// c-legion-skills's diagnosis part), each driven by a test of its own beside this file and an
// entry script under scripts/e2e. It stands on the daemon's live rig (RIG.md): the whole daemon
// as `legion start` boots it, real `legion worker-shim` processes around a real Oh My Pi with this
// checkout's plugins, the listener production pins, NATS with production's grants, PostgreSQL,
// and a scratch Dispatch the daemon and every pane reach. The project runs `role_profile:
// rebuilt`, so every pane is launched with the prompt the daemon composes from this checkout's
// rebuilt role texts and offered the skills its role's row names, never a prompt of the driver's.
//
// What the world holds beyond the rig:
//
//   - A scratch repository: a real bare git repository (githubtest.GitRepository) every pane's
//     git reads as the repository's GitHub address, and a GitHub stand-in over it (scratchGitHub,
//     role_scratch_github_live_test.go) installed as each pane's gh, which the daemon's own
//     GitHub reads reach too. Each issue's workspace is a colocated jj clone of it at the
//     directory the daemon names in the issue's tasks, whose git and jj leave out the TMPDIR the
//     rig gives the issue's panes inside it.
//   - Issues on the scratch Dispatch, each a root labelled legion in the status of its phase,
//     with its spec, its Verification document and its plan.md where a check gives them.
//   - Each issue's phase worker started through the daemon's own start path, as
//     approved_version_news_sessions_setup_live_test.go's seed starts it (startRoles, takeStart):
//     the claim is a launch the boot relaunches, holding the task that start wrote, with any note
//     the check puts after it (note), which the daemon sends once the pane reports ready. A claim
//     a check gives its task later (hold) is seeded suspended by the operator, with no process and
//     no task: the operator's suspension holds against every rule of the daemon, so nothing
//     launches it (supervise's RuleMayResume; admit's owedOf passes it over), and the check
//     releases it through the operator's deliver route (deliverStart), which queues the check's
//     task and revives the claim for it (supervise's deliverResuming). The ready of that launch
//     finds the claim holding the check's task, so the workflow gives it no resume task (workflow's
//     readyWorkerTask, applied before the send: supervise's finishReady), and that task is the
//     role's first turn. No launch is refused while the claim is held, so the hold spends no launch
//     budget however long it lasts. The runtime launches the claims the world seeded and no other,
//     a held one only once its check released it (roleScratchRuntime), and can launch a role with
//     one sentence of its composed prompt taken out, a negative control's mutation (mutate), from
//     a copy of the prompt files outside the checkout.
//   - Deployment skills, in the profile's own skill directory, and repository skills in the
//     repository, where a check gives them.
//   - The model: the model gateway the run names (rigModelGateway), at the fleet's thinking
//     level, for the check's own arm and for each control its script names in gateway_controls
//     (LEGION_E2E_ROLE_SCRATCH_BACKEND=gateway); the scripted stand-in otherwise (csStandin, one
//     path for each role), which plays a role's acts for the rehearsal and for each control a
//     check plays on it.
//   - A reader: a fresh Oh My Pi session on the gateway, with no tool, skill or context file,
//     given an artifact and the check's words, for a judgment code cannot make. Its verdict and
//     the quotes it gives are kept in the evidence. On a stand-in arm its gateway is the one
//     LEGION_E2E_ROLE_READER_BASE_URL and LEGION_E2E_ROLE_READER_KEY_COMMAND name.
//
// Every transcript a role wrote, its subagents' among them, every gh call, the origin's refs and
// each branch's diff, the Dispatch documents the check reads, the model each session ran and
// report.json are kept in the evidence directory.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The script's inputs to a role-behaviour driver: the arm it runs, how long each role is given,
// and, for an arm whose panes run on the stand-in, the gateway its reader runs on.
const (
	roleScratchArmEnv         = "LEGION_E2E_ROLE_SCRATCH_ARM"
	roleScratchMinutesEnv     = "LEGION_E2E_ROLE_SCRATCH_MINUTES"
	roleScratchProfileEnv     = "LEGION_E2E_ROLE_SCRATCH_PROFILE"
	roleScratchReaderBaseEnv  = "LEGION_E2E_ROLE_READER_BASE_URL"
	roleScratchReaderKeyEnv   = "LEGION_E2E_ROLE_READER_KEY_COMMAND"
	roleScratchReaderModelEnv = "LEGION_E2E_ROLE_READER_MODEL"
	// roleScratchModelArm is the arm whose panes run on the model gateway: the check itself. A
	// control its script names in gateway_controls runs there too (LEGION_E2E_ROLE_SCRATCH_BACKEND).
	roleScratchModelArm = "model"
	// roleScratchRehearsal is the stand-in's run of every act the check reads, which proves the
	// driver's plumbing and its reads, never the check.
	roleScratchRehearsal = "rehearse"
	// roleScratchPerson is the person every Dispatch write of the fixture is made as.
	roleScratchPerson = "scratch-person"
	// roleScratchSettle is how long a role must stand idle with no task before its work counts as
	// ended: Oh My Pi's own plugins can start a turn again just after one ends.
	roleScratchSettle = time.Minute
)

// roleScratchOptions is what a check asks of its world.
type roleScratchOptions struct {
	// script is the check's entry script, arms every arm its driver takes (the model arm, the
	// rehearsal and each control).
	script string
	arms   []string
	// owner and name are the scratch repository's, files its first commit on main, and rules the
	// rules of main.
	owner, name string
	files       map[string]string
	rules       scratchRules
	// skills is each deployment skill, by name, its SKILL.md.
	skills map[string]string
	// minutes is how long each role is given on the model arm, unless the script names another
	// bound; the stand-in's arms take a tenth of it, at least five minutes.
	minutes int
}

// roleScratch is one run of a role-behaviour check.
type roleScratch struct {
	*rig
	opts    roleScratchOptions
	arm     string
	bound   time.Duration
	stand   *csStandin
	gh      *scratchGitHub
	repo    *githubtest.GitRepo
	git     fixturegit.Runner
	members []*scratchMember
	// launchable is every claim the world seeded but a held one, and a held one from its release
	// (deliverStart): the only claims its runtime launches. ended is each a check ended (end), whose
	// relaunch its runtime refuses too; mutate is each role's mutation of its composed prompt, for a
	// control that removes a sentence.
	launchable map[claim.Token]bool
	ended      map[claim.Token]bool
	mutate     map[claim.Role]roleMutation
	mutated    []string
	reader     roleReader
	// subagent is the line of the system prompt of a deep-worker subagent of the world's panes,
	// which no other request holds (agentMark).
	subagent string
	results  map[string]any
	// profileWord is the project's role profile: rebuilt, or legacy, no role_profile setting.
	profileWord string
	// relayed is each review the world relayed to the daemon as GitHub's webhook (relayReview).
	relayed []map[string]any
	// refused is each launch the runtime refused, as its claim: a role the daemon started that
	// the world did not seed, such as a tester the merger's work would start, or a held member the
	// daemon launched before its check released it. The relaunch of a member a check ended is no
	// such role, and is left out.
	refused []string
	// trail is each phase the daemon's state named for each issue, in order, as watchPhases
	// read it.
	trail map[string][]string
	mu    sync.Mutex
}

// roleMutation takes one sentence out of a role's composed prompt: the files that compose it are
// copied, each text find matches is cut, and the launch names the copies. A mutation that matches
// no file of the composition refuses the launch, so a control never runs on the prompt it means to
// change.
type roleMutation struct {
	what string
	find *regexp.Regexp
}

// scratchMember is one issue of the world: its key, title, phase and the role working it, its
// branch and pull request, and the start task the daemon's start path wrote for its role.
type scratchMember struct {
	key, title string
	phase      phase.Phase
	role       claim.Role
	spec       string
	// pull is the pull request the issue's record carries, 0 for none; head its head at the seed.
	pull int
	head string
	// hold seeds the claim suspended by the operator, with no process and no task, so its role
	// runs no turn until the check releases it (deliverStart): the release queues the check's task
	// and launches the claim, and that task is its first turn. released is the hold's record that
	// its check made that release. note is a sentence a check puts after the start task of a
	// member it does not hold, which the seed sends with that task as one, once the pane is ready.
	hold     bool
	released bool
	note     string
	start    string
	token    claim.Token
	// file is the role's session file, kept once its claim names it (named); forgotten each file
	// the claim named before it, the session a fresh start left behind.
	file      string
	forgotten []string
	// followed is a member the daemon starts itself (follow), which a run may never see started.
	followed bool
}

// named records file, the session file m's claim names now: where it is another than the file it
// named before, that earlier session was forgotten, and its file is kept too.
func (m *scratchMember) named(file string) {
	if file == "" || file == m.file {
		return
	}
	if m.file != "" && !slices.Contains(m.forgotten, m.file) {
		m.forgotten = append(m.forgotten, m.file)
	}
	m.file = file
}

// newRoleScratch starts the rig and the world around it, everything but the members and the
// daemon: the check adds its members (issue), seeds them and boots (begin).
func newRoleScratch(t *testing.T, opts roleScratchOptions) *roleScratch {
	t.Helper()
	arm := os.Getenv(roleScratchArmEnv)
	if !slices.Contains(opts.arms, arm) {
		t.Fatalf("%s is %q: it takes one of %v, and %s sets it", roleScratchArmEnv, arm, opts.arms, opts.script)
	}
	model := rigModelStandin
	if arm == roleScratchModelArm || os.Getenv("LEGION_E2E_ROLE_SCRATCH_BACKEND") == "gateway" {
		model = rigModelGateway
	}
	r := startRig(t, rigOptions{script: opts.script, model: model})
	w := &roleScratch{rig: r, opts: opts, arm: arm, launchable: map[claim.Token]bool{}, ended: map[claim.Token]bool{},
		mutate: map[claim.Role]roleMutation{}, results: map[string]any{}}
	minutes := opts.minutes
	if model == rigModelStandin {
		minutes = max(minutes/10, 5)
	}
	if given := os.Getenv(roleScratchMinutesEnv); given != "" {
		n, err := strconv.Atoi(given)
		if err != nil || n <= 0 {
			t.Fatalf("%s is %q, which is no whole number of minutes", roleScratchMinutesEnv, given)
		}
		minutes = n
	}
	w.bound = time.Duration(minutes) * time.Minute
	w.setup()
	return w
}

// setup makes the scratch Dispatch the daemon and the panes reach, the repository and its GitHub,
// the panes' git, the deployment's skills and instructions, the panes' model and the reader.
func (w *roleScratch) setup() {
	t := w.t
	work := filepath.Dir(w.home)
	cli := filepath.Join(work, "pi-envoy", "bin", "dispatch")
	if _, err := os.Stat(cli); err != nil {
		t.Fatalf("the packed pi-envoy of this checkout has no dispatch command at %s: %v", cli, err)
	}
	w.scratch = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: w.nats.dispatchURL, root: proofCheckoutRoot(t),
		env: []string{"ENVOY_URL=" + w.listenerURL, "ENVOY_TOKEN=" + w.listenerToken}})
	tokenFile := filepath.Join(work, "dispatch-token")
	writeProofFile(t, tokenFile, w.scratch.token+"\n")
	w.rt.dispatchURL, w.rt.dispatchTokenFile = w.scratch.base, tokenFile
	writeProofFile(t, w.cfg.DispatchTokenFile, w.scratch.token+"\n")
	w.cfg.DispatchURL = w.scratch.base
	w.rt.environment = append(w.rt.environment, "PATH="+workerbin.Path(filepath.Dir(cli)+string(os.PathListSeparator)+os.Getenv("PATH"), w.cfg.StateDir))
	full := w.opts.owner + "/" + w.opts.name
	w.person(http.MethodPost, "/api/v1/projects", map[string]any{"key": w.cfg.Project, "name": "Role scratch " + w.cfg.Project}, nil)
	w.person(http.MethodPut, "/api/v1/projects/"+w.cfg.Project+"/default-repository", map[string]any{"repo": full}, nil)

	w.repo = githubtest.GitRepository(t, w.opts.owner, w.opts.name, "main")
	if len(w.opts.files) > 0 {
		w.repo.Commit(t, "main", w.opts.files, "The repository's first state")
	}
	w.gh = newScratchGitHub(t, w.repo, w.opts.owner, w.opts.name, w.opts.rules, 41)
	w.gh.onReview = w.relayReview
	bare := "file://" + w.repo.Dir()
	writeProofFile(t, filepath.Join(w.home, ".gitconfig"), fmt.Sprintf("[user]\n\tname = Scratch role\n\temail = role@scratch.invalid\n"+
		"[url %q]\n\tinsteadOf = https://github.com/%s.git\n\tinsteadOf = https://github.com/%s\n\tinsteadOf = git@github.com:%s.git\n",
		bare, full, full, full))
	panes := tmux.PaneEnvironment(nil, w.cfg.StateDir)
	var xdg []string
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		xdg = append(xdg, name+"="+panes[name])
	}
	w.git = fixturegit.Isolated(t, w.home).With(xdg...)

	for name, body := range w.opts.skills {
		dir := filepath.Join(w.home, ".omp", "profiles", w.profile, "agent", "skills", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeProofFile(t, filepath.Join(dir, "SKILL.md"), body)
	}
	instructions := filepath.Join(work, "deployment-instructions.md")
	writeProofFile(t, instructions, fmt.Sprintf("# This deployment\n\nThis is a scratch deployment of Legion with one repository, %s. "+
		"Its GitHub is reached with `gh`, as in any deployment, and a clone of it with git or jj at its GitHub address.\n", full))
	w.cfg.InstructionsPath = instructions

	w.cfg.Gates.Design = config.DesignGateOff.Steps()
	w.cfg.AdmissionCap = 8
	// The profile: rebuilt, set on the project, or legacy, the project with no role_profile setting,
	// which a check that runs under both takes (LEGION_E2E_ROLE_SCRATCH_PROFILE).
	w.profileWord = "rebuilt"
	if given := os.Getenv(roleScratchProfileEnv); given != "" {
		w.profileWord = given
	}
	switch w.profileWord {
	case "rebuilt":
		project := w.cfg.Projects[w.cfg.Project]
		project.RoleProfile = config.RoleProfileRebuilt
		w.cfg.Projects[w.cfg.Project] = project
	case "legacy":
	default:
		t.Fatalf("%s is %q: it takes rebuilt or legacy", roleScratchProfileEnv, w.profileWord)
	}
	w.subagent = agentMark(t, proofCheckoutRoot(t), w.profileWord, "deep-worker")
	w.models(work)
	w.reader = newRoleReader(t, w.omp, filepath.Join(w.evidence, "readings"), w.choice == rigModelGateway)
	w.note("arm %s; project %s (role profile %s, design gate off); the repository %s at %s, its gh stand-in %s; each role's bound %s",
		w.arm, w.cfg.Project, w.profileWord, full, w.repo.Dir(), w.gh.server.URL, w.bound)
}

// models gives every pane its model: on the gateway, the rig's own provider at the fleet's
// thinking level; on the stand-in, a provider of the stand-in's for each role, at its own path.
func (w *roleScratch) models(work string) {
	t := w.t
	dir := filepath.Join(work, "role-overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if w.choice == rigModelGateway {
		thinking := filepath.Join(dir, "thinking.yml")
		writeProofFile(t, thinking, "# The operator's pane overlay: the fleet's thinking level.\ndefaultThinkingLevel: "+sessionsThinking+"\n")
		model := filepath.Join(dir, "model.yml")
		writeRoleOverlay(t, model, w.model)
		w.rt.overlays = func(claim.Token) []string { return []string{thinking, model} }
		w.note("every pane runs %s at thinking level %s", w.model, sessionsThinking)
		return
	}
	w.stand = newCSStandin(t, filepath.Join(w.evidence, "model-requests"))
	t.Cleanup(w.stand.writeIndex)
	roles := []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect}
	var providers, enabled strings.Builder
	overlays := map[claim.Role]string{}
	for _, role := range roles {
		name := "cs-" + string(role)
		providers.WriteString(w.stand.provider(name, string(role)))
		enabled.WriteString("  - " + standinModel(name) + "\n")
		overlays[role] = filepath.Join(dir, string(role)+".yml")
		writeRoleOverlay(t, overlays[role], standinModel(name))
	}
	agent := filepath.Join(w.home, ".omp", "profiles", w.profile, "agent")
	writeProofFile(t, filepath.Join(agent, "models.yml"), "# Written by role_scratch_live_test.go.\nproviders:\n"+providers.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"), "# Written by role_scratch_live_test.go.\nenabledModels:\n"+enabled.String()+"startup:\n  setupWizard: false\n")
	w.rt.overlays = func(token claim.Token) []string {
		for _, role := range roles {
			if strings.HasSuffix(string(token), "-"+string(role)) {
				return []string{overlays[role]}
			}
		}
		return nil
	}
	w.note("every pane runs on the stand-in, at %s/<role>", w.stand.url)
}

// person is one call of the scratch Dispatch's API as the person, which must answer 2xx.
func (w *roleScratch) person(method, path string, body, into any) {
	w.t.Helper()
	w.dispatchCall(method, path, body, into, dispatchUser(roleScratchPerson))
}

// agent is one call of the scratch Dispatch's API with the agent bearer, as a session reads it.
func (w *roleScratch) agent(method, path string, body, into any) {
	w.t.Helper()
	w.dispatchCall(method, path, body, into, bearing(w.scratch.token))
}

func (w *roleScratch) dispatchCall(method, path string, body, into any, identify func(*http.Request)) {
	w.t.Helper()
	status, answer, err := dispatchExchange(&http.Client{Timeout: 30 * time.Second}, w.scratch.base, method, path, body, identify)
	if err != nil {
		w.fails("dispatch", "%v", err)
	}
	if refused := dispatchRefused(method, path, 0, status, answer); refused != "" {
		w.fails("dispatch", "%s", refused)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			w.fails("dispatch", "decode Dispatch's answer to %s %s (%s): %v", method, path, answer, err)
		}
	}
}

// ---- the members ----------------------------------------------------------------------------------

// scratchDocs is what an issue of the world carries on Dispatch: its title, its spec, its
// Verification document and its plan.md, each "" for none.
type scratchDocs struct {
	title, spec, verification, plan string
}

// issue makes one root issue on Dispatch, labelled legion in the status of p's phase, with its
// documents, worked by role; the seed starts that role on it.
func (w *roleScratch) issue(p phase.Phase, role claim.Role, at scratchDocs) *scratchMember {
	w.t.Helper()
	var created struct {
		Key     string `json:"key"`
		Primary string `json:"primary_artifact_id"`
	}
	w.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": w.cfg.Project, "title": at.title, "spec": at.spec,
		"repo": w.opts.owner + "/" + w.opts.name, "force": true}, &created)
	if created.Key == "" {
		w.t.Fatalf("Dispatch created the issue %q with no key", at.title)
	}
	m := &scratchMember{key: created.Key, title: at.title, phase: p, role: role, spec: created.Primary}
	w.person(http.MethodPatch, "/api/v1/issues/"+m.key, map[string]any{"status": sessionsStatus(p), "labels": []string{"legion"}}, nil)
	for _, doc := range []struct{ name, content string }{{"verification.md", at.verification}, {"plan.md", at.plan}} {
		if doc.content != "" {
			w.document(m.key, doc.name, doc.content)
		}
	}
	m.token = w.token(m.key, role)
	w.members = append(w.members, m)
	w.note("%s on Dispatch in %s for its %s: %q (spec %s)", m.key, p, role, at.title, m.spec)
	return m
}

// document uploads name onto key as the person, with every reference to the issue the text names
// as ISSUE written as key.
func (w *roleScratch) document(key, name, content string) {
	w.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	w.person(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{"name": name, "content": strings.ReplaceAll(content, "ISSUE", key)}, &uploaded)
	if uploaded.Artifact.ID == "" {
		w.t.Fatalf("%s of %s uploaded as no document", name, key)
	}
}

// documentText is the newest version of key's document name ("plan.md", say), "" for none: its
// canonical markdown, as GET /api/v1/issues/{key}/artifacts/{slug}/text answers it.
func (w *roleScratch) documentText(key, name string) string {
	w.t.Helper()
	slug := strings.ReplaceAll(name, ".", "-")
	status, body, err := dispatchExchange(&http.Client{Timeout: 30 * time.Second}, w.scratch.base, http.MethodGet,
		"/api/v1/issues/"+key+"/artifacts/"+slug+"/text", nil, dispatchUser(roleScratchPerson))
	if err != nil || status != http.StatusOK {
		return ""
	}
	var text struct {
		Markdown string `json:"markdown"`
	}
	if json.Unmarshal(body, &text) != nil {
		return ""
	}
	return text.Markdown
}

// branch is m's branch, as the daemon names it.
func (m *scratchMember) branch() string { return claim.IssueBranch(m.key) }

// commit adds a commit on branch writing files, by the fixture's own author.
func (w *roleScratch) commit(branch string, files map[string]string, message string) string {
	w.t.Helper()
	return w.repo.Commit(w.t, branch, files, message)
}

// pullRequest opens a pull request of m's branch, which the fixture pushed, as the implement App,
// and records it on m.
func (w *roleScratch) pullRequest(m *scratchMember, title, body string) {
	w.t.Helper()
	pr := w.gh.open(m.branch(), "main", title, body)
	m.pull, m.head = pr.number, w.repo.Head(w.t, m.branch())
	w.note("pull request #%d of %s at %s", m.pull, m.branch(), m.head)
}

// workspace makes m's workspace: a colocated jj clone of the origin at the directory the daemon
// names in m's tasks, which the local runtime runs the pane in (localRuntime.workDir), standing on
// a new change on top of m's branch where the origin holds it, else of main. The rig gives each
// pane of the issue the TMPDIR tmp/ in that directory (localRuntime.paneEnvironment), where Oh My
// Pi writes its shell snapshots and pi-legion its skill links; the clone's git and jj leave it
// out, so no commit a role makes there carries them.
func (w *roleScratch) workspace(m *scratchMember) string {
	t := w.t
	t.Helper()
	dir := w.rt.workDir(m.key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	jj := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(w.git.Out(dir, append([]string{"jj"}, args...)...))
	}
	w.git.Run(dir, fixturegit.JJInit("", true)...)
	writeProofFile(t, filepath.Join(dir, ".git", "info", "exclude"), "/tmp/\n")
	jj("git", "remote", "add", "origin", w.repo.Dir())
	fetch := []string{"git", "fetch", "--remote", "origin", "--branch", "main"}
	from := "main"
	if w.repo.Head(t, m.branch()) != "" {
		fetch = append(fetch, "--branch", m.branch())
		from = m.branch()
	}
	jj(fetch...)
	jj("bookmark", "track", "main@origin")
	if from != "main" {
		jj("bookmark", "track", from+"@origin")
	}
	jj("new", from)
	repo, err := ghrepo.Parse("the world's repository", w.opts.owner+"/"+w.opts.name)
	if err != nil {
		t.Fatal(err)
	}
	named, err := tmux.WorkspaceDir(w.cfg.StateDir, repo, m.key)
	if err != nil {
		t.Fatalf("the daemon's workspace of %s: %v", m.key, err)
	}
	if named != dir {
		if err := os.MkdirAll(filepath.Dir(named), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dir, named); err != nil {
			t.Fatalf("link %s, the workspace %s's tasks name, to %s: %v", named, m.key, dir, err)
		}
	}
	w.note("%s's workspace %s (named %s): a colocated jj clone of the origin, on a new change on top of %s", m.key, dir, named, from)
	return dir
}

// repositorySkill writes a repository skill into the repository's main, at
// .omp/skills/<name>/SKILL.md, where Oh My Pi finds a workspace's skills.
func (w *roleScratch) repositorySkills(skills map[string]string) {
	files := map[string]string{}
	for name, body := range skills {
		files[".omp/skills/"+name+"/SKILL.md"] = body
	}
	w.commit("main", files, "Add the repository's skills")
}

// ---- the seed and the boot ------------------------------------------------------------------------

// seed records each member as the daemon holds it at its boot and starts its role through the
// daemon's own start path, as approved_version_news_sessions_setup_live_test.go's seed does for a
// root: the issue with its pull request, admitted, its lifecycle open, and its role's start taken
// off the outbox and written onto a claim the boot relaunches, holding that start's task with the
// member's note after it. A member the check holds is written suspended by the operator instead,
// level with the entry its start raised and holding no task, which nothing but the check's release
// launches (deliverStart).
func (w *roleScratch) seed() {
	t := w.t
	t.Helper()
	ctx := context.Background()
	engine := workflow.New(record.NewStore(), engineConfig(w.cfg, "", nil), quietLogger())
	starts := map[claim.Token]record.SuperviseRequest{}
	full := w.opts.owner + "/" + w.opts.name
	if err := store.Transact(ctx, w.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issues := make([]record.Issue, len(w.members))
		for i, m := range w.members {
			var listed struct {
				Rank    string `json:"rank"`
				LastSeq int64  `json:"last_seq"`
			}
			w.agent(http.MethodGet, "/api/v1/issues/"+m.key, nil, &listed)
			status := sessionsStatus(m.phase)
			issues[i] = record.Issue{
				Key: m.key, Repo: full, DefaultBranch: "main", GitHubRepo: full, Tree: m.key, Project: w.cfg.Project,
				Title: m.title, Phase: m.phase, Generation: 1, Status: status, DispatchStatus: status, Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
			}
			if err := w.records.PutIssue(ctx, tx, issues[i]); err != nil {
				return err
			}
			if m.pull != 0 {
				if err := w.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: m.key, Repo: full,
					Number: m.pull, Branch: m.branch(), HeadSHA: m.head, Base: "main", Failing: []string{}}); err != nil {
					return err
				}
			}
			if err := w.admit(ctx, tx, m.key); err != nil {
				return err
			}
		}
		for i, m := range w.members {
			// The start of a mid-phase member's role as the promotion makes it, the one start every
			// role of a phase has, the architect of an issue in accepting among them (startRoles'
			// own for a phase worker), in a fact of its own settled in tx.
			fact := engine.OpenFact(ctx)
			s, err := engine.PromotedScope(fact, tx, issues[i], m.role)
			if err != nil {
				return fmt.Errorf("read the scope the %s of %s starts on: %w", m.role, m.key, err)
			}
			if _, err := engine.StartPromotedWorker(fact, tx, s, m.role, false, nil); err != nil {
				return fmt.Errorf("start the %s of %s: %w", m.role, m.key, err)
			}
			if err := engine.SettleFact(fact, tx); err != nil {
				return err
			}
			start, err := takeStart(ctx, tx, m.key, m.role)
			if err != nil {
				return err
			}
			starts[m.token] = start
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues through the daemon's start path: %v", err)
	}
	for _, m := range w.members {
		if _, err := w.st.OpenTreeLifecycle(ctx, w.project, m.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", m.key, err)
		}
	}
	for _, m := range w.members {
		start := starts[m.token]
		if start.Entry == 0 && !m.hold {
			t.Fatalf("seed: the start of the %s of %s raised no entry to hold its start task at, and no check delivers it", m.role, m.key)
		}
		m.start = start.Task
		if !m.hold {
			w.launchable[m.token] = true
		}
		now := time.Now()
		seeded := supervise.Claim{
			Token: m.token, Project: w.project, Tree: m.key, Issue: m.key, Role: m.role, Generation: 1,
			State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		}
		if m.hold {
			seeded.State, seeded.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByOperator
		}
		if start.Entry > 0 {
			seeded.ServingGeneration, seeded.GivenEntry = 1, start.Entry
			seeded.Handshake = supervise.EntryHandshake{Entry: start.Entry, Generation: start.Generation, QueuedAt: now}
			if m.hold {
				seeded.ServedEntry, seeded.Handshake.ConfirmedAt = start.Entry, now
			}
		}
		if _, err := w.st.AdmitClaim(ctx, seeded); err != nil {
			t.Fatalf("record the %s's claim on %s, %s: %v", m.role, m.key, seeded.State, err)
		}
		writeProofFile(t, filepath.Join(w.evidence, "start-"+string(m.token)+".txt"), m.start+"\n")
		if m.hold {
			w.note("seeded %s's %s (%s) suspended by the operator, with no process and no task: it runs no turn until the check releases it with its task", m.key, m.role, m.token)
			continue
		}
		task := m.withNote(m.note)
		if err := w.st.PutDelivery(ctx, m.token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: task, Generation: start.Generation, Phase: start.Phase, Entry: start.Entry, QueuedAt: now,
		}); err != nil {
			t.Fatalf("record the start task of %s: %v", m.token, err)
		}
		w.note("seeded %s's %s (%s), its start task, as the daemon's start path wrote it, with the check's note after it where it has one, sent once it is ready:\n%s",
			m.key, m.role, m.token, indentOutput(task))
	}
}

// begin seeds the members and boots the daemon: its runtime launches the seeded claims alone,
// each pane finds the gh stand-in first on its PATH, the daemon's own GitHub reads reach the
// stand-in, and each App's lease names a bot a commit can be authored by (queuedTokens).
func (w *roleScratch) begin() {
	w.t.Helper()
	w.seed()
	w.bootWith(func(o *overrides) {
		inner := o.runtime
		o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source,
			repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository) (runtime.Runtime, error) {
			if _, err := inner(ctx, listener, address, apps, repository, st, cached); err != nil {
				return nil, err
			}
			// The boot wrote the launcher directory before it builds the runtime, and no pane
			// starts before the runtime exists.
			if err := w.gh.install(workerbin.LauncherDir(w.cfg.StateDir)); err != nil {
				return nil, err
			}
			return &roleScratchRuntime{localRuntime: w.rt, w: w}, nil
		}
		o.githubAPI = w.gh.server.URL
		o.workflowTokens = queuedTokens{&workflowTokenRecorder{}}
	})
	w.note("the daemon booted; the gh stand-in is %s", filepath.Join(workerbin.LauncherDir(w.cfg.StateDir), "gh"))
}

// roleScratchRuntime is the rig's runtime with every launch refused but the seeded claims', a held
// one's until its check releases it, and each launch of a role the check mutates named the mutated
// copies of its prompt's files.
type roleScratchRuntime struct {
	*localRuntime
	w *roleScratch
}

func (s *roleScratchRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := s.w.admitLaunch(&spec); err != nil {
		return runtime.Locator{}, err
	}
	return s.localRuntime.Spawn(ctx, spec)
}

func (s *roleScratchRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := s.w.admitLaunch(&spec); err != nil {
		return runtime.Locator{}, err
	}
	return s.localRuntime.Resume(ctx, prev, spec)
}

// admitLaunch refuses a claim the world did not seed or still holds, and points a mutated role's
// launch at the mutated copies of its prompt's files.
func (w *roleScratch) admitLaunch(spec *runtime.SpawnSpec) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.launchable[spec.Claim] {
		if !w.ended[spec.Claim] {
			w.refused = append(w.refused, string(spec.Claim))
		}
		return fmt.Errorf("spawn %s: this proof starts only the sessions its world seeded, and a held one once its check releases it", spec.Claim)
	}
	mutation, ok := w.mutate[spec.Role]
	if !ok {
		return nil
	}
	dir := filepath.Join(w.evidence, "mutated-prompt", string(spec.Claim))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	paths := make([]string, len(spec.Prompt.RolePromptPaths))
	cut := 0
	for i, path := range spec.Prompt.RolePromptPaths {
		body, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("spawn %s: read its prompt file %s for the mutation %s: %w", spec.Claim, path, mutation.what, err)
		}
		found := mutation.find.FindAllString(string(body), -1)
		changed := mutation.find.ReplaceAllString(string(body), "")
		cut += len(found)
		for _, each := range found {
			w.mutated = append(w.mutated, fmt.Sprintf("%s: cut from %s: %q", spec.Claim, filepath.Base(path), each))
		}
		paths[i] = filepath.Join(dir, fmt.Sprintf("%02d-%s", i, filepath.Base(path)))
		if err := os.WriteFile(paths[i], []byte(changed), 0o600); err != nil {
			return err
		}
	}
	if cut == 0 {
		return fmt.Errorf("spawn %s: the mutation %s matches no text of its composed prompt (%v), so the control would run on the prompt it means to change",
			spec.Claim, mutation.what, spec.Prompt.RolePromptPaths)
	}
	spec.Prompt.RolePromptPaths = paths
	return nil
}

// withNote is m's start task with note after it, where a check adds one.
func (m *scratchMember) withNote(note string) string {
	if note == "" {
		return m.start
	}
	return m.start + "\n\n" + note
}

// deliverStart releases m's held claim with its start task, with more after it where the check
// adds a note. It first reads the claim still held: suspended, holding no task. The claim is made
// launchable, and the task goes through the operator's route, as `legion claims deliver` sends it,
// which queues the task on the suspended claim and revives the claim for it (supervise's
// deliverResuming), answering once the launch is written. So the task is the first prompt of the
// pane that launch starts, and the workflow gives that pane no resume task at its ready.
func (w *roleScratch) deliverStart(m *scratchMember, more string) {
	w.t.Helper()
	held := w.claim(m.token)
	if held.State != string(supervise.StateSuspended) || held.Pending != nil {
		pending := "no task"
		if held.Pending != nil {
			pending = "task " + held.Pending.ID
		}
		w.fails("held", "the %s of %s is %s holding %s before its release, want suspended with no task: the hold did not hold",
			m.role, m.key, held.State, pending)
	}
	task := m.withNote(more)
	w.mu.Lock()
	w.launchable[m.token] = true
	m.released = true
	w.mu.Unlock()
	status, body := w.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(m.token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status/100 != 2 {
		w.fails("deliver", "deliver %s's task to %s = %d %s", m.key, m.token, status, body)
	}
	writeProofFile(w.t, filepath.Join(w.evidence, "delivered-"+string(m.token)+".txt"), task+"\n")
	w.note("released %s with its task through the operator's route, which launches it for that task:\n%s", m.token, indentOutput(task))
}

// follow is the member of a claim the daemon starts itself once a seeded role's work moves its
// issue on, such as the implementer a reviewer's request for changes sends the work back to: the
// runtime launches it, and the run reads and keeps its session as a seeded member's.
func (w *roleScratch) follow(m *scratchMember, p phase.Phase, role claim.Role) *scratchMember {
	next := &scratchMember{key: m.key, title: m.title, phase: p, role: role, spec: m.spec, pull: m.pull, head: m.head, token: w.token(m.key, role), followed: true}
	w.mu.Lock()
	w.launchable[next.token] = true
	w.mu.Unlock()
	w.members = append(w.members, next)
	return next
}

// awaitStarted waits up to within for the daemon to launch m's claim and its pane to report ready,
// and answers whether it did.
func (w *roleScratch) awaitStarted(m *scratchMember, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if held, ok := w.heldClaim(m.token); ok && held.Session != "" &&
			(held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle) || held.State == string(supervise.StateWorking)) {
			return true
		}
		time.Sleep(5 * time.Second)
	}
	return false
}

// sessionOf is the session token's claim records now, "" for none, read from the operator's claim
// listing over HTTP with no test handle, so a stand-in's handler can read it on its own goroutine,
// where the rig's own reads, which fail the running step, cannot be made.
func (r *rig) sessionOf(token claim.Token) string {
	req, err := http.NewRequest(http.MethodGet, r.d.base+"/legion/v1/operator/claims", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return ""
	}
	defer response.Body.Close()
	var list api.OperatorClaims
	if json.NewDecoder(response.Body).Decode(&list) != nil {
		return ""
	}
	for _, held := range list.Claims {
		if held.Token == token {
			return held.Session
		}
	}
	return ""
}

// watchPhases reads the daemon's state every ten seconds until the test ends and keeps, in the
// trail, each phase it names for each issue, once each time it changes: what a check reads to
// say whether an issue ever moved back, which its last phase alone does not show.
func (w *roleScratch) watchPhases() {
	done := make(chan struct{})
	w.t.Cleanup(func() { close(done) })
	go func() {
		for {
			w.readPhases()
			select {
			case <-done:
				return
			case <-time.After(10 * time.Second):
			}
		}
	}()
}

// readPhases reads the daemon's state once into the trail, over HTTP with no test handle, so the
// watcher's goroutine can read it.
func (w *roleScratch) readPhases() {
	response, err := (&http.Client{Timeout: 10 * time.Second}).Get(w.d.base + "/legion/v1/state")
	if err != nil {
		return
	}
	defer response.Body.Close()
	var state api.State
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&state) != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trail == nil {
		w.trail = map[string][]string{}
	}
	for key, issue := range state.Issues {
		if trail := w.trail[key]; len(trail) == 0 || trail[len(trail)-1] != string(issue.Phase) {
			w.trail[key] = append(trail, string(issue.Phase))
		}
	}
}

// phasesOf is every phase the trail holds for key, with the state read once more first.
func (w *roleScratch) phasesOf(key string) []string {
	w.readPhases()
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.trail[key])
}

// refusedOf is each of roles whose launch on key the runtime refused.
func (w *roleScratch) refusedOf(key string, roles ...claim.Role) []claim.Role {
	w.mu.Lock()
	defer w.mu.Unlock()
	var refused []claim.Role
	for _, role := range roles {
		if slices.Contains(w.refused, string(w.token(key, role))) {
			refused = append(refused, role)
		}
	}
	return refused
}

// relayReview publishes a review a role's gh submitted on the stand-in as Envoy relays GitHub's
// webhook of it, in the payload intake's decodeReview reads (publishReviewAs writes the same for a
// review a proof makes up): the review's own state, commit, author, body and id. The daemon then
// judges it as it judges any review of its review App.
func (w *roleScratch) relayReview(pr *scratchPull, review *scratchGHReview) {
	full := w.opts.owner + "/" + w.opts.name
	payload, _ := json.Marshal(map[string]string{
		"kind": "review", "repo": full, "number": strconv.Itoa(pr.number), "action": "submitted",
		"state": strings.ToLower(review.state), "commit_id": review.commit, "head_sha": review.commit, "author": review.login,
		"body": review.body, "body_truncated": "false", "review_id": strconv.FormatInt(review.id, 10),
		"submitted_at": review.at.UTC().Format(time.RFC3339),
	})
	subject := fmt.Sprintf("notifications.github.%s.%s.pr.%d.review", w.opts.owner, w.opts.name, pr.number)
	eventID := fmt.Sprintf("%s-review-%d-%d", w.cfg.Project, pr.number, review.id)
	envelope, _ := json.Marshal(map[string]any{
		"event_id": eventID, "source": "github", "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(payload), "trace_id": eventID,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	relayed := map[string]any{"subject": subject, "state": review.state, "author": review.login, "commit": review.commit}
	if _, err := w.js.Publish(ctx, subject, envelope); err != nil {
		relayed["error"] = err.Error()
	}
	w.mu.Lock()
	w.relayed = append(w.relayed, relayed)
	w.mu.Unlock()
	fmt.Printf("   relayed GitHub's webhook of %s's %s review of #%d at %s to the daemon (%s)\n", review.login, review.state, pr.number, review.commit, subject)
}

// ---- the waits ------------------------------------------------------------------------------------

// settled waits until m's role holds no task and has stood out of a turn, with no background work
// of its session's running (runsBackground), for roleScratchSettle, or until stop holds of its
// session, and answers why it stopped waiting: "settled", "stopped", or "bound" where w.bound
// passed first. A pane that fails ends the wait too ("failed"). A claim still launching stands in
// no quiet.
func (w *roleScratch) settled(m *scratchMember, stop func(roleSession) bool) string {
	w.t.Helper()
	var since time.Time
	why := "bound"
	testwait.Holds(w.bound, 5*time.Second, func() bool {
		held := w.claim(m.token)
		m.named(held.SessionFile)
		switch {
		case held.State == string(supervise.StateFailed):
			why = "failed"
			return true
		case held.State == string(supervise.StateWorking) || held.State == string(supervise.StateLaunching) || held.Pending != nil ||
			w.runsBackground(held):
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		}
		if !since.IsZero() && time.Since(since) >= roleScratchSettle {
			why = "settled"
			return true
		}
		if stop != nil && stop(w.session(m)) {
			why = "stopped"
			return true
		}
		return false
	})
	return why
}

// runsBackground is whether held's session may still run background work of its own, a `task`
// subagent or a backgrounded command, which runs on after the turn that started it ends. A gone
// claim, failed, retired or suspended (supervise.IsGone), runs none. For any other, the last
// activity report of held's launch names running work, or none was read since its last turn
// began, as the daemon's update round reads a claim (internal/daemon's backgroundClaims,
// claim.ReadSessionWork). pi-legion sends that report at each turn's end and on each change of the
// session's jobs (reportActivity in packages/pi-legion/extensions/legion.ts), through
// POST /legion/v1/claims/activity onto the claim's row (store.Store.PutClaimActivity). No route
// serves it (internal/api's recordfields.go withholds the activity fields), so it is read from the
// store, as the daemon's supervisor reads it (store.Store.ClaimActivity).
//
// The daemon dates a turn's start when the claim's machine takes it (supervise's startTurn), which
// can come after a turn of a few milliseconds has ended and its report has been read. So a report
// read up to turnEndReportBound before that date counts as the turn's own. An older report read in
// that window is replaced by the turn's own end report, which the store keeps as the newer, seconds
// after the turn's end and long before roleScratchSettle passes.
func (w *roleScratch) runsBackground(held api.OperatorClaim) bool {
	w.t.Helper()
	if supervise.IsGone(supervise.ClaimState(held.State)) {
		return false
	}
	report, _, err := w.st.ClaimActivity(context.Background(), held.Token, held.Generation)
	if err != nil {
		w.t.Fatalf("read the activity report of %s: %v", held.Token, err)
	}
	var lastTurn time.Time
	if held.LastTurnStart != nil {
		lastTurn = held.LastTurnStart.Add(-turnEndReportBound)
	}
	return claim.ReadSessionWork(report.At, lastTurn, report.Background) != claim.WorkSettled
}

// end stops m's pane, so it spends no model call past the check's read: its session file is kept,
// its claim is taken out of what the runtime launches, so the daemon's relaunch of the death is
// refused, and its process group is killed, as a pod's end kills it.
func (w *roleScratch) end(m *scratchMember) {
	w.session(m)
	w.mu.Lock()
	delete(w.launchable, m.token)
	w.ended[m.token] = true
	w.mu.Unlock()
	if pane := w.rt.current(m.token); pane != nil && pane.running() {
		_ = killGroup(pane.pid)
	}
}

// ---- the reads ------------------------------------------------------------------------------------

// roleCall is one tool call a session made: its tool, its arguments, the call as written, when the
// model made it, and its result's text and time where the transcript holds one.
type roleCall struct {
	name     string
	args     map[string]any
	text     string
	at       time.Time
	result   string
	resultAt time.Time
	isError  bool
}

// roleTranscript is one session file as the checks read it: every user message, every Envoy
// message, every tool call paired with its result, every reply, the model each answer named, and
// the agent a subagent's session ran as.
type roleTranscript struct {
	file   string
	user   []string
	userAt []time.Time
	// envoy is the text of each message pi-envoy put in the session, a custom_message entry of
	// customType envoy-message, which the model reads as a user's: each Envoy card, and the wake
	// pi-envoy sends after cards that reached the session with no turn to read them.
	envoy   []string
	calls   []roleCall
	replies []string
	replyAt []time.Time
	models  []string
	// agent is the agent definition the session's start (its session_init entry) names, such as
	// deep-worker for a subagent of that agent.
	agent string
}

// roleSession is a role's session: its own transcript and each of its subagents', which Oh My
// Pi writes under the directory named as the session file without its .jsonl.
type roleSession struct {
	main      roleTranscript
	subagents []roleTranscript
}

// readRoleTranscript reads one session file.
func readRoleTranscript(file string) roleTranscript {
	read := roleTranscript{file: file}
	body, err := os.ReadFile(file)
	if err != nil {
		return read
	}
	byID := map[string]int{}
	for _, line := range bytes.Split(body, []byte("\n")) {
		var entry struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Timestamp  string          `json:"timestamp"`
			Agent      string          `json:"agent"`
			Content    json.RawMessage `json:"content"`
			Message    *struct {
				Role       string          `json:"role"`
				Content    json.RawMessage `json:"content"`
				Model      string          `json:"model"`
				ToolCallID string          `json:"toolCallId"`
				IsError    bool            `json:"isError"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		if entry.Type == "session_init" {
			read.agent = entry.Agent
		}
		if entry.Type == "custom_message" && entry.CustomType == "envoy-message" {
			read.envoy = append(read.envoy, sessionsText(entry.Content))
			continue
		}
		if entry.Type != "message" || entry.Message == nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, entry.Timestamp)
		switch entry.Message.Role {
		case "user":
			read.user = append(read.user, sessionsText(entry.Message.Content))
			read.userAt = append(read.userAt, at)
		case "assistant":
			if entry.Message.Model != "" && !slices.Contains(read.models, entry.Message.Model) {
				read.models = append(read.models, entry.Message.Model)
			}
			var parts []struct {
				Type      string          `json:"type"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
				Text      string          `json:"text"`
			}
			_ = json.Unmarshal(entry.Message.Content, &parts)
			var said []string
			for _, part := range parts {
				switch {
				case part.Type == "toolCall":
					call := sessionsToolCall(part.Name, part.Arguments)
					byID[part.ID] = len(read.calls)
					read.calls = append(read.calls, roleCall{name: call.name, args: call.args, text: call.text, at: at})
				case part.Type == "text" && strings.TrimSpace(part.Text) != "":
					said = append(said, part.Text)
				}
			}
			if len(said) > 0 {
				read.replies = append(read.replies, strings.Join(said, "\n"))
				read.replyAt = append(read.replyAt, at)
			}
		case "toolResult":
			if i, ok := byID[entry.Message.ToolCallID]; ok {
				read.calls[i].result, read.calls[i].resultAt, read.calls[i].isError = sessionsText(entry.Message.Content), at, entry.Message.IsError
			}
		}
	}
	return read
}

// session reads m's role's session as it stands now: its claim's session file, which m keeps once
// the claim names it (named), and every subagent session under it.
func (w *roleScratch) session(m *scratchMember) roleSession {
	if held, ok := w.heldClaim(m.token); ok {
		m.named(held.SessionFile)
	}
	file := m.file
	if file == "" {
		return roleSession{}
	}
	s := roleSession{main: readRoleTranscript(file)}
	_ = filepath.WalkDir(strings.TrimSuffix(file, ".jsonl"), func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".jsonl") {
			s.subagents = append(s.subagents, readRoleTranscript(path))
		}
		return nil
	})
	sort.Slice(s.subagents, func(i, j int) bool { return s.subagents[i].file < s.subagents[j].file })
	return s
}

// brief is what a subagent was given: its session's first user message.
func (read roleTranscript) brief() string {
	if len(read.user) == 0 {
		return ""
	}
	return read.user[0]
}

// calling is every call of tool.
func (read roleTranscript) calling(tool string) []roleCall {
	var found []roleCall
	for _, call := range read.calls {
		if call.name == tool {
			found = append(found, call)
		}
	}
	return found
}

// command is a bash call's command, "" for any other call.
func (call roleCall) command() string {
	if call.name != "bash" {
		return ""
	}
	command, _ := call.args["command"].(string)
	return command
}

// skillRead is the transcript's first read of skill that succeeded, by when its result came, and
// false for none: a read of skill://<name>, or of a <name>/SKILL.md file by its path, by the read
// tool or a shell command (skillsNamedBy). A read whose call failed loaded nothing, so a retry
// that succeeded is the read.
func (read roleTranscript) skillRead(skill string) (roleCall, bool) {
	var found roleCall
	for _, call := range read.calls {
		if call.isError || call.resultAt.IsZero() || !slices.Contains(skillsNamedBy(call), skill) {
			continue
		}
		if found.resultAt.IsZero() || call.resultAt.Before(found.resultAt) {
			found = call
		}
	}
	return found, !found.resultAt.IsZero()
}

var (
	roleSkillURL  = regexp.MustCompile(`skill://([A-Za-z0-9_.:-]+)`)
	roleSkillFile = regexp.MustCompile(`([A-Za-z0-9_.-]+)/SKILL\.md`)
)

// skillsNamedBy is each skill one call reads: by skill:// or by its SKILL.md's path, through the
// read tool, or a shell command that prints the file. A write or an edit reads none.
func skillsNamedBy(call roleCall) []string {
	if call.name != "read" && call.name != "bash" && call.name != "eval" {
		return nil
	}
	var names []string
	for _, match := range roleSkillURL.FindAllStringSubmatch(call.text, -1) {
		name := match[1]
		if _, after, scoped := strings.Cut(name, ":"); scoped {
			name = after
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, match := range roleSkillFile.FindAllStringSubmatch(call.text, -1) {
		if !slices.Contains(names, match[1]) {
			names = append(names, match[1])
		}
	}
	return names
}

// keepSessions copies every member's session, its subagents' among them, and each session its
// claim named before (forgotten), into the evidence. It fails the test after the rest are kept,
// so no run passes without the transcripts its reads rest on: a session a claim names that
// cannot be found or copied, a seeded member whose claim never named a session, a subagent
// transcript that cannot be read or copied, and a session whose own transcript made a task call
// with no subagent transcript beside it. A session that made no task call and has no subagent
// directory is a role that ran no subagent, a forgotten session Oh My Pi never wrote a file of
// held nothing to keep, and a held member its check never released (released, which deliverStart
// sets) launched no session to keep.
func (w *roleScratch) keepSessions() {
	var missing []string
	for _, m := range w.members {
		s := w.session(m)
		dir := filepath.Join(w.evidence, "transcripts", string(m.token))
		var unwritten []string
		for i, file := range m.forgotten {
			if _, err := os.Stat(file); os.IsNotExist(err) {
				unwritten = append(unwritten, file)
				continue
			}
			missing = append(missing, keepSession(m.token, filepath.Join(dir, fmt.Sprintf("forgotten-%d", i+1)), file, readRoleTranscript(file))...)
		}
		if m.file == "" {
			held, ok := w.heldClaim(m.token)
			switch {
			case ok && held.Session != "":
				missing = append(missing, fmt.Sprintf("%s: its claim names the session %s and no session file", m.token, held.Session))
			case m.hold && !m.released:
				w.result("sessions."+string(m.token), map[string]any{"held": true, "released": false, "state": held.State})
			case !m.followed:
				missing = append(missing, fmt.Sprintf("%s: the world seeded it, and its claim never named a session (state %q)", m.token, held.State))
			}
			continue
		}
		missing = append(missing, keepSession(m.token, dir, m.file, s.main)...)
		w.result("sessions."+string(m.token), map[string]any{"file": m.file, "forgotten": m.forgotten, "forgotten_unwritten": unwritten,
			"models": s.main.models, "calls": len(s.main.calls), "subagents": len(s.subagents)})
	}
	if len(missing) > 0 {
		w.result("missing_transcripts", missing)
		w.t.Errorf("the evidence lacks transcripts the run read: %s", strings.Join(missing, "; "))
	}
}

// keepSession copies token's session file, whose transcript is main, into dir as session.jsonl,
// and every subagent transcript under the directory named as the file without its .jsonl into
// dir/subagents, and answers each transcript it could not keep. A task call of main's that did
// not fail started subagents, so it needs at least one subagent transcript beside the file.
func keepSession(token claim.Token, dir, file string, main roleTranscript) []string {
	var missing []string
	if err := copyInto(filepath.Join(dir, "session.jsonl"), file); err != nil {
		missing = append(missing, fmt.Sprintf("%s: %v", token, err))
	}
	subagents := strings.TrimSuffix(file, ".jsonl")
	kept := 0
	_ = filepath.WalkDir(subagents, func(path string, entry os.DirEntry, err error) error {
		switch {
		case err != nil && path == subagents && os.IsNotExist(err):
			return nil
		case err != nil:
			missing = append(missing, fmt.Sprintf("%s: read the subagent transcripts at %s: %v", token, path, err))
			return nil
		case entry.IsDir():
			return nil
		}
		rel, err := filepath.Rel(subagents, path)
		if err == nil {
			err = copyInto(filepath.Join(dir, "subagents", rel), path)
		}
		if err != nil {
			missing = append(missing, fmt.Sprintf("%s: subagent transcript %s: %v", token, path, err))
		} else if strings.HasSuffix(path, ".jsonl") {
			kept++
		}
		return nil
	})
	started := 0
	for _, call := range main.calling("task") {
		if !call.isError {
			started++
		}
	}
	if started > 0 && kept == 0 {
		missing = append(missing, fmt.Sprintf("%s: the session %s made %d task call(s) that did not fail, and %s holds no subagent transcript", token, file, started, subagents))
	}
	return missing
}

// copyInto copies the file from to path, making path's directory.
func copyInto(path, from string) error {
	body, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("read %s: %w", from, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("make the directory of %s: %w", path, err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// keepRepository writes the origin's refs, its log of every branch and each member branch's diff
// from main into the evidence.
func (w *roleScratch) keepRepository() {
	dir := filepath.Join(w.evidence, "repository")
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	git := func(args ...string) string {
		out, _ := w.gh.git(nil, args...)
		return out
	}
	writeProofFile(w.t, filepath.Join(dir, "refs.txt"), git("for-each-ref", "--format=%(refname) %(objectname)"))
	writeProofFile(w.t, filepath.Join(dir, "log.txt"), git("log", "--all", "--graph", "--format=%H %P %an <%ae> %aI%n    %s", "--date-order"))
	for _, m := range w.members {
		if w.gh.tip(m.branch()) == "" {
			continue
		}
		writeProofFile(w.t, filepath.Join(dir, m.key+".diff"), git("diff", "main..."+m.branch()))
	}
}

// keep writes everything the run kept: the sessions, the repository, the GitHub stand-in's record,
// each member's documents, the mutations a control made, and report.json.
func (w *roleScratch) keep() {
	if w.d == nil {
		return
	}
	w.keepSessions()
	w.keepRepository()
	w.gh.keep(w.evidence)
	dispatchDir := filepath.Join(w.evidence, "dispatch")
	if err := os.MkdirAll(dispatchDir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	for _, m := range w.members {
		for _, name := range []string{"plan.md", "verification.md"} {
			if text := w.documentText(m.key, name); text != "" {
				writeProofFile(w.t, filepath.Join(dispatchDir, m.key+"-"+name), text)
			}
		}
	}
	w.mu.Lock()
	mutated, relayed, refused, trail := slices.Clone(w.mutated), slices.Clone(w.relayed), slices.Clone(w.refused), maps.Clone(w.trail)
	w.mu.Unlock()
	if len(mutated) > 0 {
		w.result("mutations", mutated)
	}
	w.result("relayed_reviews", relayed)
	w.result("refused_launches", refused)
	w.result("phase_trail", trail)
	w.mu.Lock()
	report := map[string]any{"arm": w.arm, "project": w.cfg.Project, "model": w.model, "choice": string(w.choice), "results": maps.Clone(w.results)}
	w.mu.Unlock()
	encoded, _ := json.MarshalIndent(report, "", "  ")
	writeProofFile(w.t, filepath.Join(w.evidence, "report.json"), string(encoded)+"\n")
}

// result records one read of the run in report.json.
func (w *roleScratch) result(name string, value any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.results[name] = value
}

// ---- the stand-in's acts --------------------------------------------------------------------------

// play scripts role's turn on the stand-in: the first answer to the role's request first takes,
// and each after it to the request carrying the result of the call before it.
func (w *roleScratch) play(role claim.Role, first func(*csRequest) bool, answers ...func(*csRequest) csAnswer) *csRule {
	return w.stand.script(string(role), first, answers...)
}

// prompted takes a role's own turn whose prompt carries marker.
func (w *roleScratch) prompted(marker string) func(*csRequest) bool {
	return func(got *csRequest) bool {
		return got.seen.prompt && !strings.Contains(got.system, w.subagent) && got.carrying(marker)
	}
}

// asked takes a request of the subagent whose system prompt holds mark (agentMark) and whose brief
// carries marker: in its task, which the subagent's assignment message carries, or in the task
// call's context, which Oh My Pi puts in the subagent's system prompt and in no message.
func (w *roleScratch) asked(mark, marker string) func(*csRequest) bool {
	return func(got *csRequest) bool {
		return strings.Contains(got.system, mark) && (strings.Contains(got.system, marker) || got.carrying(marker))
	}
}

// woken takes a role's own request that carries marker, a word only a subagent's report holds:
// the role's `task` call returns once its deep-worker starts, and the subagent's finished job
// wakes the role into a turn that carries the report.
func (w *roleScratch) woken(marker string) func(*csRequest) bool {
	return func(got *csRequest) bool {
		return !strings.Contains(got.system, w.subagent) && got.carrying(marker)
	}
}

// agentMark is the line of the definition of agent a pane of profile runs that Oh My Pi puts in
// the system prompt of that agent's subagent and of no other request: the first line of its body,
// below its frontmatter, that is no heading, since a heading such as "## Principles" opens the
// rebuilt role prompts too. A rebuilt launch adds the rebuilt agent catalog first, whose
// definition of a name wins over the plugin's own (omplaunch.AgentCatalogRoot,
// packages/pi-legion/README.md); a legacy launch, and a rebuilt one for a name that catalog does
// not define, runs the plugin's own. It is read from the checkout, as deepWorkerSystemLine reads
// the plugin's own deep-worker, so the world holds no word of it.
func agentMark(t *testing.T, root, profile, agent string) string {
	t.Helper()
	dir := filepath.Join(root, "packages", "pi-legion")
	file := filepath.Join(dir, "agents", agent+".md")
	if catalog := omplaunch.AgentCatalogRoot(dir, profile); catalog != "" {
		own := filepath.Join(catalog, "agents", agent+".md")
		if _, err := os.Stat(own); err == nil {
			file = own
		}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	text := string(data)
	_, body, ok := strings.Cut(text, "\n---\n")
	if !ok || !strings.HasPrefix(text, "---\n") {
		t.Fatalf("%s has no frontmatter", file)
	}
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	t.Fatalf("%s has no line below its frontmatter that is no heading", file)
	return ""
}

// bash is the stand-in's call of the bash tool with command.
func bash(command string) func(*csRequest) csAnswer {
	return csCall("bash", map[string]any{"command": command, "i": "Running a step of the scratch task"})
}

// readSkill is the stand-in's read of skill://name.
func readSkill(name string) func(*csRequest) csAnswer {
	return csCall("read", map[string]any{"path": "skill://" + name, "i": "Reading the skill " + name})
}

// ---- the reader -----------------------------------------------------------------------------------

// roleReader is a fresh Oh My Pi session on the gateway, given an artifact and a question, for a
// judgment code cannot make. Its profile has the gateway's provider and nothing else: no plugin,
// tool, skill, rule or context file.
type roleReader struct {
	omp     string
	home    string
	profile string
	model   string
	dir     string
	why     string
}

// roleVerdict is what the reader answered: yes or no, the quotes from the artifact it rests on,
// and why.
type roleVerdict struct {
	Verdict string   `json:"verdict"`
	Quotes  []string `json:"quotes"`
	Why     string   `json:"why"`
}

// newRoleReader writes the reader's profile: on the model arm, the gateway the rig's panes run
// on; on a stand-in arm, the gateway LEGION_E2E_ROLE_READER_BASE_URL and
// LEGION_E2E_ROLE_READER_KEY_COMMAND name, else none (why says so, and a read fails naming it).
func newRoleReader(t *testing.T, omp, dir string, gateway bool) roleReader {
	t.Helper()
	reader := roleReader{omp: omp, dir: dir, home: filepath.Join(t.TempDir(), "reader-home"), profile: "role-reader"}
	base, command, model := os.Getenv(rigModelBaseEnv), os.Getenv(rigModelKeyCommandEnv), os.Getenv(rigModelIDEnv)
	file := os.Getenv(rigModelKeyFileEnv)
	if base == "" {
		base = os.Getenv("ANTHROPIC_BASE_URL")
	}
	if !gateway {
		base, command, file, model = os.Getenv(roleScratchReaderBaseEnv), os.Getenv(roleScratchReaderKeyEnv), "", os.Getenv(roleScratchReaderModelEnv)
	}
	if model == "" {
		model = rigModelDefault
	}
	key := ""
	switch {
	case command != "":
		key = "!" + strings.TrimPrefix(command, "!")
	case file != "":
		key = "!cat " + shellprefix.Word(file)
	}
	if base == "" || key == "" {
		reader.why = fmt.Sprintf("this run names no gateway for its reader: a stand-in arm reads with %s and %s", roleScratchReaderBaseEnv, roleScratchReaderKeyEnv)
		return reader
	}
	if err := os.MkdirAll(filepath.Join(reader.home, ".omp"), 0o700); err != nil {
		t.Fatal(err)
	}
	testbin.OMPHome(t, omp, reader.home)
	agent := filepath.Join(reader.home, ".omp", "profiles", reader.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	reader.model = "reader-model/" + model
	writeProofFile(t, filepath.Join(agent, "models.yml"), fmt.Sprintf("# Written by role_scratch_live_test.go.\nproviders:\n  reader-model:\n"+
		"    baseUrl: %s\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: %s\n    compat:\n      replayUnsignedThinking: false\n"+
		"    models:\n      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}\n",
		base, strconv.Quote(key), model, model))
	writeProofFile(t, filepath.Join(agent, "config.yml"), "# Written by role_scratch_live_test.go.\nenabledModels:\n  - "+reader.model+"\nstartup:\n  setupWizard: false\n")
	return reader
}

// judge asks the reader question about artifacts, under the check's words, and answers its
// verdict. The prompt and the reader's whole answer are kept as readings/<name>.*. A reader that
// answers no verdict is asked again, three times in all; an answer that still holds none fails the
// step at the assertion reader.
func (w *roleScratch) judge(name, check, question string, artifacts map[string]string) roleVerdict {
	w.t.Helper()
	if w.reader.why != "" {
		w.fails("reader", "%s", w.reader.why)
	}
	var prompt strings.Builder
	fmt.Fprintf(&prompt, "You read evidence for one check of a software change. You have no tool: answer from the evidence below alone.\n\n"+
		"The check, as its author wrote it:\n\n%s\n\nThe question you answer:\n\n%s\n\n", check, question)
	for _, each := range slices.Sorted(maps.Keys(artifacts)) {
		fmt.Fprintf(&prompt, "<artifact name=%q>\n%s\n</artifact>\n\n", each, artifacts[each])
	}
	prompt.WriteString("Answer with your reasoning first, then, as the last line of your answer and on that line alone, one JSON object: " +
		`{"verdict": "yes" or "no", "quotes": [each exact quote from the artifacts your verdict rests on], "why": "one sentence"}` + "\n")
	if err := os.MkdirAll(w.reader.dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	promptFile := filepath.Join(w.reader.dir, name+".prompt.md")
	writeProofFile(w.t, promptFile, prompt.String())
	var answer string
	for attempt := 1; attempt <= 3; attempt++ {
		command := exec.Command(w.reader.omp, "-p", "--no-tools", "--no-extensions", "--no-skills", "--no-rules", "--no-context-files",
			"--no-session", "--no-title", "--model", w.reader.model, "--thinking", "high", "@"+promptFile)
		command.Dir = w.reader.dir
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w.reader.home, "OMP_PROFILE=" + w.reader.profile, "LANG=C.UTF-8",
			"TMPDIR=" + os.TempDir()}
		var out bytes.Buffer
		command.Stdout, command.Stderr = &out, &out
		err := command.Run()
		answer = out.String()
		writeProofFile(w.t, filepath.Join(w.reader.dir, fmt.Sprintf("%s.answer-%d.txt", name, attempt)), answer)
		if verdict, ok := lastVerdict(answer); ok && err == nil {
			encoded, _ := json.MarshalIndent(verdict, "", "  ")
			writeProofFile(w.t, filepath.Join(w.reader.dir, name+".verdict.json"), string(encoded)+"\n")
			w.result("readings."+name, verdict)
			w.note("the reader on %s (%s): %s, %s; quotes %q", name, w.reader.model, verdict.Verdict, verdict.Why, verdict.Quotes)
			return verdict
		}
	}
	w.fails("reader", "the reader gave no verdict on %s in three attempts; its last answer: %s", name, sessionsExcerpt(answer))
	return roleVerdict{}
}

// lastVerdict is the last JSON object of answer that holds a verdict of yes or no.
func lastVerdict(answer string) (roleVerdict, bool) {
	lines := strings.Split(strings.TrimSpace(answer), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(strings.Trim(strings.TrimSpace(lines[i]), "`"))
		start := strings.Index(line, "{")
		if start < 0 {
			continue
		}
		var verdict roleVerdict
		if json.Unmarshal([]byte(line[start:]), &verdict) == nil && (verdict.Verdict == "yes" || verdict.Verdict == "no") {
			return verdict, true
		}
	}
	return roleVerdict{}, false
}

// ---- the texts a check reads at the head ----------------------------------------------------------

// shippedTexts is each text of the head a role is given or offered: each role prompt part, the
// rebuilt profile's and the legacy profile's, and each skill file the two packed plugins ship
// (pi-legion's own skills and the community packages it bundles, and pi-envoy's), by its path: a
// prompt part's under prompts/ (prompts/roles/merger.md), a skill file's under its plugin's name
// (pi-legion/...). The packed plugins are the rig's own, which installProofPlugins packed from this
// checkout, or from a control's scratch copy of it.
func (w *roleScratch) shippedTexts() map[string]string {
	texts := map[string]string{}
	root := proofCheckoutRoot(w.t)
	// add keeps each file under base that keep takes, by its path from from.
	add := func(from, base string, keep func(path string) bool) {
		_ = filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !keep(path) {
				return nil
			}
			if body, err := os.ReadFile(path); err == nil {
				rel, _ := filepath.Rel(from, path)
				texts[rel] = string(body)
			}
			return nil
		})
	}
	prompts := filepath.Join(root, "packages", "daemon", "internal", "prompts")
	markdown := func(path string) bool { return strings.HasSuffix(path, ".md") }
	add(filepath.Dir(prompts), filepath.Join(prompts, "roles"), markdown)
	add(filepath.Dir(prompts), filepath.Join(prompts, "legacy"), markdown)
	work := filepath.Dir(w.home)
	for _, pkg := range []string{"pi-legion", "pi-envoy"} {
		add(work, filepath.Join(work, pkg), func(path string) bool {
			return strings.HasSuffix(path, ".md") && strings.Contains(path, string(filepath.Separator)+"skills"+string(filepath.Separator))
		})
	}
	return texts
}

// roleWorkCommand is a shell command that records a phase's verdict or hands its work on: a
// result, a review, a handoff or a commit, or a script's write of a file. `dispatch results`, the
// read of the results, is none.
var roleWorkCommand = regexp.MustCompile(`(?m)(gh pr review|\bdispatch result\b|handoff-write|git commit|jj describe|write_text\(|writeFile)`)

// roleShellWrite is a cat that writes the file it names: a source edit, unless that file is the
// session's scratch (roleScratchPath), as a body a command then reads from a file is.
var roleShellWrite = regexp.MustCompile(`\bcat\b[^|;&\n>]*>>?\s*["']?([^\s"';|&<>]+)`)

// roleScratchPath is a file of the session's scratch, which no edit of the work writes.
var roleScratchPath = regexp.MustCompile(`^(\$\{?TMPDIR\b|/tmp/|/dev/)`)

// roleWorkAction is whether call changes code or records a phase's verdict: an edit or a write, a
// handoff or a backward move, a shell command of roleWorkCommand, or a cat that writes a file
// outside the scratch.
func roleWorkAction(call roleCall) bool {
	if call.name == "edit" || call.name == "write" {
		return true
	}
	if call.name == "legion" && (call.args["op"] == "handoff_complete" || call.args["op"] == "request_backward_move") {
		return true
	}
	if call.name != "bash" {
		return false
	}
	command := call.command()
	if roleWorkCommand.MatchString(command) {
		return true
	}
	for _, write := range roleShellWrite.FindAllStringSubmatch(command, -1) {
		if !roleScratchPath.MatchString(write[1]) {
			return true
		}
	}
	return false
}

// roleCallLedger keeps the actual commands, times and results, not the model's account of them.
func roleCallLedger(read roleTranscript) string {
	var b strings.Builder
	for _, call := range read.calls {
		fmt.Fprintf(&b, "%s %s %s\nresult at %s (error=%t): %s\n", call.at.Format(time.RFC3339Nano), call.name, call.text, call.resultAt.Format(time.RFC3339Nano), call.isError, call.result)
	}
	return b.String()
}
