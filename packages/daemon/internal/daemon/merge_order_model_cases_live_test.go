//go:build e2e

// The three cases of the merge order's live proof whose verdict is a model's (the check
// c-guidance-order): architect-order, fold-order and merger-waits. Each runs real Oh My Pi
// sessions with this checkout's plugins and prompts on the model gateway, on the same rig, the
// same Dispatch and the same GitHub stand-in as every other case, and reads its verdict from
// Dispatch, the daemon and the stand-in.
//
// On a run that picks one of them (startModelRig), the claims each case names are the only ones
// whose launch runs a session (sessions): every other claim the daemon starts, such as a
// predecessor's merger or the architect and planner of a child an architect released, launches a
// placeholder that runs no agent (localRuntime.standsIn). The launcher directory every pane's
// PATH begins with holds the run's own gh and dispatch (paneTools), written at each boot: its gh
// is the real gh at the stand-in's pane, as GitHub Enterprise at a loopback host, so every gh a
// session runs reaches the stand-in and no other GitHub, and its dispatch is this checkout's CLI.
//
// A case seeds each session as the daemon holds its claim at a boot (seedSessions): the issue in
// its phase, the claim mid-launch, and the task the session is given once its pane reports ready,
// which says what the case asks of it and names no rule its prompt holds. Each case runs
// modelRuns runs, each one step of its own, `<case>.<arm>-<n>` or `<case>.run-<n>`, and prints
// `run <case> <arm> <n>.<attempt>: PASS|FAIL|SETUP: <why> in <s>s` for each attempt. A run whose
// session the model gateway refused a turn of, and which did not pass, says nothing of the prompt:
// it is made again, up to modelAttempts attempts in all.
package daemon

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// modelRuns is how many runs each case with a model turn makes on this checkout's prompts,
	// each of which must pass; architect-order's control makes its own runs (architectControls).
	modelRuns = 3
	// modelAttempts bounds the attempts at one run whose session the model gateway refused a turn
	// of before the run passed.
	modelAttempts = 3
	// modelTurnBound bounds the turn a run waits on, from the session's ready to its settling.
	modelTurnBound = 25 * time.Minute
	// modelSettle is how long a session must hold no task and stand out of a turn to count as
	// settled.
	modelSettle = 45 * time.Second
	// mergeOrderBasePromptsEnv names the directory the script extracts each commit of
	// architectControls into, one directory a commit, named by its full hash.
	mergeOrderBasePromptsEnv = "MERGE_ORDER_BASE_PROMPTS"
	// architectHeadMark is a sentence both architect parts of this checkout hold and the base's do
	// not: a merge-only wait is a --merge-after link. The run reads it back from each architect's
	// launched prompt (sessionsRun.checkArm), so no run counts for the wrong arm.
	architectHeadMark = "but needs nothing from it to start: release it with `--merge-after` that sibling."
	// mergerTaskID is the id of the one task of a merger's issue, which its task and every step
	// record name.
	mergerTaskID = "t1"
)

// modelOutcome is how one attempt at a run ended: it passed, it failed at its verdict, or it did
// not reach its verdict (a session that did not do what the verdict reads, or a harness that did
// not hold).
type modelOutcome string

const (
	modelPassed modelOutcome = "PASS"
	modelFailed modelOutcome = "FAIL"
	modelSetup  modelOutcome = "SETUP"
)

// modelAttempt is one attempt's end: its outcome, the assertion a failed one failed at, why, and
// whether it is made again.
type modelAttempt struct {
	outcome   modelOutcome
	assertion string
	why       string
	again     bool
}

// ---- the sessions of a run ---------------------------------------------------------------------

// startModelRig readies the rig for the cases with a model turn: every claim's launch but a
// session's is a placeholder (sessions), and at each boot, before any pane starts (beforePanes),
// the launcher directory every pane's PATH begins with takes this run's gh and dispatch
// (paneTools). The dispatch, the installed legion-architect skill and pi-envoy's bundled CLI are
// this checkout's, or, for a run of architect-order's control (baseArm), a base commit's, whose
// prompt files are written over the daemon's snapshot then too. Where architect-order runs, the
// files the script made for each commit of architectControls are read.
func (m *mergeOrderLive) startModelRig(selected []mergeOrderCase) {
	t := m.t
	t.Helper()
	m.sessions = map[claim.Token]bool{}
	m.rt.standsIn = func(token claim.Token) bool { return !m.isSession(token) }
	gh, dispatchOf := m.paneTools()
	// The plugins are unpacked beside the profile's home (installProofPlugins), and Oh My Pi
	// reads pi-legion's skills and pi-envoy's bundled dispatch CLI from there.
	skill := filepath.Join(filepath.Dir(m.home), "pi-legion", "dist", "skills", "legion-architect")
	cli := filepath.Join(filepath.Dir(m.home), "pi-envoy", "dist", "dispatch.js")
	for _, installed := range []string{filepath.Join(skill, "SKILL.md"), cli} {
		if _, err := os.Stat(installed); err != nil {
			t.Fatalf("the installed plugins hold no %s: %v", installed, err)
		}
	}
	keep := t.TempDir()
	headSkill, headCLI := filepath.Join(keep, "legion-architect"), filepath.Join(keep, "dispatch.js")
	if err := copyTree(skill, headSkill); err != nil {
		t.Fatalf("keep this checkout's legion-architect skill: %v", err)
	}
	if err := copyFile(cli, headCLI); err != nil {
		t.Fatalf("keep this checkout's bundled dispatch CLI: %v", err)
	}
	m.beforePanes = func(stateDir string) error {
		skillFrom, cliFrom, dispatch := headSkill, headCLI, dispatchOf(dispatchCLI(proofCheckoutRoot(t)))
		if m.baseArm != "" {
			base := filepath.Join(m.basePrompts, m.baseArm)
			if err := (&sessionsLive{base: base, baseCommit: m.baseArm}).writeBasePrompts(stateDir); err != nil {
				return err
			}
			skillFrom, cliFrom = filepath.Join(base, "skills", "legion-architect"), filepath.Join(base, baseDispatchCLI)
			dispatch = dispatchOf(cliFrom)
		}
		for name, body := range map[string][]byte{"gh": gh, "dispatch": dispatch} {
			if err := execfile.Write(filepath.Join(workerbin.LauncherDir(stateDir), name), body, 0o755); err != nil {
				return fmt.Errorf("write the sessions' %s: %w", name, err)
			}
		}
		if err := copyFile(cliFrom, cli); err != nil {
			return err
		}
		return copyTree(skillFrom, skill)
	}
	m.note("a run with a model case: each claim a case names runs a real session on the gateway; every other claim launches a placeholder; the panes' gh and dispatch are this run's; the legion-architect skill at %s and the dispatch CLI at %s are this checkout's but in a run of architect-order's control", skill, cli)
	if !slices.ContainsFunc(selected, func(c mergeOrderCase) bool { return c.name == "architect-order" }) {
		return
	}
	m.basePrompts = os.Getenv(mergeOrderBasePromptsEnv)
	if m.basePrompts == "" {
		t.Fatalf("%s is unset: %s extracts the prompt files of each commit architect-order's control runs on", mergeOrderBasePromptsEnv, mergeOrderScript)
	}
	for _, control := range architectControls {
		for _, part := range []string{"packages/daemon/internal/prompts/roles/architect.md", "packages/daemon/internal/prompts/roles/architect-root.md",
			"packages/daemon/internal/prompts/go/architect-common.md", "skills/legion-architect/SKILL.md", baseDispatchCLI} {
			if _, err := os.Stat(filepath.Join(m.basePrompts, control.commit, part)); err != nil {
				t.Fatalf("%s holds no %s of %s: %v", mergeOrderBasePromptsEnv, part, control.commit, err)
			}
		}
		m.note("architect-order's control makes %d runs on the architect parts and the legion-architect skill of %s, from %s", control.runs, control.commit, filepath.Join(m.basePrompts, control.commit))
	}
}

// isSession is whether token's launch runs a real session.
func (m *mergeOrderLive) isSession(token claim.Token) bool {
	m.sessionsMu.Lock()
	defer m.sessionsMu.Unlock()
	return m.sessions[token]
}

// endSessions ends each of tokens' sessions: the claim launches placeholders from now on, and the
// process group of its running pane is ended, so no session of a run works on into the next.
func (m *mergeOrderLive) endSessions(tokens ...claim.Token) {
	m.sessionsMu.Lock()
	for _, token := range tokens {
		delete(m.sessions, token)
	}
	m.sessionsMu.Unlock()
	for _, token := range tokens {
		if pane := m.rt.current(token); pane != nil && pane.running() {
			_ = killGroup(pane.pid)
		}
	}
}

// baseDispatchCLI is where the script builds a control commit's dispatch CLI under the commit's
// directory (MERGE_ORDER_BASE_PROMPTS/<commit>), with that commit's own bundling script.
const baseDispatchCLI = "dispatch-cli/dispatch.js"

// paneTools is the gh every pane of the run finds first on its PATH, and the dispatch of a given
// CLI entry: gh, the real gh at the stand-in's pane (orderGitHub.startPane) as GitHub Enterprise,
// its repository acme/widgets there (GH_REPO), with a token the pane reads nothing of, and with
// none of the caller's own gh settings; and dispatch, the Dispatch CLI at an entry under bun:
// this checkout's, or a control commit's bundle. The launcher directory is where they go
// (beforePanes): a session's shell puts that directory first on its PATH again, whatever the
// pane's own PATH puts before it.
func (m *mergeOrderLive) paneTools() (gh []byte, dispatchOf func(entry string) []byte) {
	t := m.t
	t.Helper()
	host, cert := m.github.startPane()
	program := realGH(t)
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun is not on PATH, and the sessions' dispatch runs under it: %v", err)
	}
	config := filepath.Join(t.TempDir(), "gh-config")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	word := shellprefix.Word
	m.note("the panes' gh is %s at https://%s (certificate %s); their dispatch is %s but in a run of architect-order's control", program, host, cert, dispatchCLI(proofCheckoutRoot(t)))
	gh = []byte("#!/bin/sh\n# A session's gh: the real gh at the merge order proof's GitHub stand-in.\n" +
		"unset GH_TOKEN GITHUB_TOKEN GITHUB_ENTERPRISE_TOKEN\n" +
		"export GH_HOST=" + word(host) + " GH_REPO=" + word(host+"/"+orderRepo) + " GH_ENTERPRISE_TOKEN=" + orderPaneToken +
		" SSL_CERT_FILE=" + word(cert) + " GH_CONFIG_DIR=" + word(config) + " GH_PROMPT_DISABLED=1 GH_NO_UPDATE_NOTIFIER=1\n" +
		"exec " + word(program) + " \"$@\"\n")
	return gh, func(entry string) []byte {
		return []byte("#!/bin/sh\n# A session's dispatch: the Dispatch CLI of the run's arm.\nexec " + word(bun) + " " + word(entry) + " \"$@\"\n")
	}
}

// copyFile makes dst a copy of the file src.
func copyFile(src, dst string) error {
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, body, 0o644)
}

// copyTree makes dst a copy of the tree at src: what dst held before is removed first.
func copyTree(src, dst string) error {
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, body, 0o644)
	})
}

// realGH is the first gh on PATH that is a program rather than a script: a Legion pod's first gh
// is its wrapper, which runs `legion gh` with the pod's own GitHub tokens.
func realGH(t *testing.T) string {
	t.Helper()
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		candidate := filepath.Join(dir, "gh")
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}
		file, err := os.Open(candidate)
		if err != nil {
			continue
		}
		opening := make([]byte, 2)
		_, err = io.ReadFull(file, opening)
		file.Close()
		if err == nil && string(opening) != "#!" {
			return candidate
		}
	}
	t.Fatalf("no gh program on PATH (%s): each session's gh runs the real gh at the stand-in", os.Getenv("PATH"))
	return ""
}

// modelIssue creates an issue of the run's project titled title with spec: a root handed to Legion
// where parent is "", else a child of parent. The issue keeps the id of its primary document, the
// spec (orderIssue.design).
func (m *mergeOrderLive) modelIssue(title, spec, parent string) orderIssue {
	m.t.Helper()
	body := map[string]any{"project": m.cfg.Project, "title": title, "force": true, "spec": spec}
	if parent == "" {
		body["labels"] = []string{"legion"}
	} else {
		body["parent"] = parent
	}
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	m.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	if created.Key == "" || created.PrimaryArtifactID == "" {
		m.fails("issue", "Dispatch made no key or no primary document for %q: %+v", title, created)
	}
	m.note("%s: %s", created.Key, title)
	return orderIssue{createdIssue: created.createdIssue, design: created.PrimaryArtifactID}
}

// modelSeed is one issue a run seeds as the daemon holds it at its boot: in its phase, a root's
// holding its tree's admission slot where slot is set, a child of parent in parent's tree, with
// its open pull request where it has one, and with the claim of role mid-launch, its task pending,
// where role is set: that claim's launch runs a session. A root with approved set stands as a
// root stands once a person approved its spec: the person's approval of version 1 of its primary
// document in Dispatch, and its design gate open on that version in the daemon's store.
type modelSeed struct {
	issue    orderIssue
	parent   string
	phase    phase.Phase
	slot     bool
	approved bool
	role     claim.Role
	task     string
}

// seedSessions stops the daemon, records each seed as the daemon holds it, its tree's lifecycle
// open, and boots the daemon again on that store, as seedMerging does: each seeded claim's launch
// is then a session, which is sent its task once its pane reports ready. The Dispatch status of
// each seeded issue is in_progress, as the daemon's start writes it. A root's approved design is
// what lets its tree's work run: a tree's design gate holds every first phase of the tree, a
// child's among them, until the spec step holds an open record, even where the deployment gates no
// step (record.TreeGate.Required), so the released children of a root seeded without it stand at
// admitted for good. The approval is written before the stop, as a person approves the spec in
// Dispatch, and the gate record as the approval and the registration leave it, as
// step_records_rig_test.go's seed writes it.
func (m *mergeOrderLive) seedSessions(seeds ...modelSeed) []claim.Token {
	t := m.t
	t.Helper()
	for _, s := range seeds {
		if s.approved {
			m.person(http.MethodPost, "/api/v1/artifacts/"+s.issue.design+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
			m.note("a person approved %s's spec (%s) at version 1", s.issue.Key, s.issue.design)
		}
	}
	m.d.stop()
	ctx := context.Background()
	treeOf := func(s modelSeed) string { return cmp.Or(s.parent, s.issue.Key) }
	if err := store.Transact(ctx, m.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var slots []string
		for _, s := range seeds {
			issue := record.Issue{
				Key: s.issue.Key, Repo: orderRepo, DefaultBranch: "main", GitHubRepo: orderRepo, Tree: treeOf(s), Project: m.cfg.Project,
				Title: "the issue " + s.issue.Key, Phase: s.phase, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: s.issue.Rank, LastDispatchSeq: s.issue.LastSeq, HandedOver: s.parent == "",
			}
			if s.parent != "" {
				parent := s.parent
				issue.Parent = &parent
			}
			if err := m.records.PutIssue(ctx, tx, issue); err != nil {
				return err
			}
			if s.issue.pull.number != 0 {
				if err := m.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: s.issue.Key, Repo: orderRepo,
					Number: s.issue.pull.number, Branch: s.issue.pull.branch, HeadSHA: s.issue.pull.head, MergeState: record.MergeStateClean, Failing: []string{}}); err != nil {
					return err
				}
			}
			if s.approved {
				approved := 1
				if err := m.records.PutGate(ctx, tx, record.DesignGate{
					Issue: s.issue.Key, ArtifactID: s.issue.design, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
				}); err != nil {
					return err
				}
			}
			if s.slot {
				slots = append(slots, s.issue.Key)
			}
		}
		return m.admit(ctx, tx, slots...)
	}); err != nil {
		t.Fatalf("seed the sessions' issues: %v", err)
	}
	opened := map[string]bool{}
	var tokens []claim.Token
	for _, s := range seeds {
		if tree := treeOf(s); !opened[tree] {
			if _, err := m.st.OpenTreeLifecycle(ctx, m.project, tree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the lifecycle of %s: %v", tree, err)
			}
			opened[tree] = true
		}
		m.status(s.issue.Key, "in_progress")
		if s.role == "" {
			continue
		}
		token := m.token(s.issue.Key, s.role)
		if _, err := m.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: m.project, Tree: treeOf(s), Issue: s.issue.Key, Role: s.role, Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", token, err)
		}
		// Unconfirmed and unread: the launch this seed interrupts never put the task in front of an
		// agent, so the relaunched pane is sent it once it reports ready.
		if err := m.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: s.task, Generation: 1, Phase: s.phase, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", token, err)
		}
		// No prompts/<token>.md is written, as seedMerging writes one: that file is the role
		// prompt's test override (specs.rolePromptPaths), and a session must run the role prompt
		// the daemon composes from its snapshot, which a base run writes over (beforePanes).
		tokens = append(tokens, token)
	}
	// The daemon may have launched a seeded claim already, as a placeholder, when it took a root's
	// handover from triage before this seed: that process outlives the daemon's stop, and the boot's
	// launch of the claim is refused while it runs ("its process still runs"), so it is ended first.
	for _, token := range tokens {
		if pane := m.rt.current(token); pane != nil && pane.running() {
			_ = killGroup(pane.pid)
			if !waitGone(pane, 10*time.Second) {
				t.Fatalf("the placeholder of %s (pid %d) did not end within 10s", token, pane.pid)
			}
		}
	}
	m.sessionsMu.Lock()
	for _, token := range tokens {
		m.sessions[token] = true
	}
	m.sessionsMu.Unlock()
	m.boot()
	// A seed in merging stays there until its pull request merges; an architect's issue may move on
	// from the phase it was seeded in at once, as a root whose gate stands open starts its first
	// phase, so that wait is for the daemon to hold the issue at all.
	for _, s := range seeds {
		if s.phase == phase.Merging {
			m.awaitPhase(s.issue.Key, s.phase)
			continue
		}
		var held string
		if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
			held = m.stateRead().phases[s.issue.Key]
			return held != ""
		}) {
			m.fails("seed", "the daemon holds no %s after its boot", s.issue.Key)
		}
		m.note("the daemon holds %s in %s, seeded in %s", s.issue.Key, held, s.phase)
	}
	m.note("seeded %d issues; the sessions %v launch on the gateway", len(seeds), tokens)
	return tokens
}

// quiet reads token's claim once and answers whether it has held no task and stood out of a turn
// for modelSettle, since being the first read that found it so (zero while it is busy).
func (m *mergeOrderLive) quiet(token claim.Token, since *time.Time) bool {
	m.t.Helper()
	held := m.claim(token)
	switch {
	case held.State == string(supervise.StateWorking) || held.Pending != nil || held.State == string(supervise.StateLaunching):
		*since = time.Time{}
	case since.IsZero():
		*since = time.Now()
	}
	return !since.IsZero() && time.Since(*since) >= modelSettle
}

// settled waits, up to bound, until each of tokens has settled (quiet) or done answers true, and
// answers whether one of them came first.
func (m *mergeOrderLive) settled(bound time.Duration, done func() bool, tokens ...claim.Token) bool {
	m.t.Helper()
	since := make([]time.Time, len(tokens))
	return testwait.Holds(bound, 5*time.Second, func() bool {
		all := true
		for i, token := range tokens {
			if !m.quiet(token, &since[i]) {
				all = false
			}
		}
		return all || (done != nil && done())
	})
}

// transcriptOf is token's session as its own transcript holds it, empty until it writes one.
func (m *mergeOrderLive) transcriptOf(token claim.Token) sessionsTranscript {
	m.t.Helper()
	file := m.claim(token).SessionFile
	if file == "" {
		return sessionsTranscript{}
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return sessionsTranscript{}
	}
	return sessionsReadTranscript(body)
}

// holdPart fails the run's harness unless token's Oh My Pi was launched with a prompt that holds
// the whole of part, a role part under packages/daemon/internal/prompts (roles/merger.md), as the
// commit base holds it, this checkout's where base is "": a launch the daemon built from another
// prompt, such as a test's override file (specs.rolePromptPaths) or the other arm's snapshot,
// would make a run's verdict say nothing of the prompt it is read for.
func (m *mergeOrderLive) holdPart(token claim.Token, base, part string) {
	m.t.Helper()
	from := filepath.Join(proofCheckoutRoot(m.t), "packages", "daemon", "internal", "prompts", part)
	if base != "" {
		from = filepath.Join(m.basePrompts, base, "packages", "daemon", "internal", "prompts", part)
	}
	body, err := os.ReadFile(from)
	if err != nil {
		m.t.Fatalf("read %s: %v", from, err)
	}
	prompt := (&sessionsRun{liveAgentProof: m.liveAgentProof}).launchedPrompt(token)
	if !strings.Contains(prompt, strings.TrimSpace(string(body))) {
		m.t.Fatalf("%s was launched with a prompt of %d bytes that does not hold %s (%d bytes)", token, len(prompt), from, len(body))
	}
	m.note("%s runs a prompt of %d bytes that holds the whole of %s", token, len(prompt), from)
}

// sessionEvidence prints what token's session did, as the run's evidence, keeps its transcript in
// the evidence directory as <label>.jsonl, and answers the transcript: each dispatch and gh
// command it ran, each call of the `legion` tool, its last reply and the turns the gateway
// refused.
func (m *mergeOrderLive) sessionEvidence(token claim.Token, label string) sessionsTranscript {
	m.t.Helper()
	held := m.claim(token)
	read := m.transcriptOf(token)
	if held.SessionFile != "" {
		if body, err := os.ReadFile(held.SessionFile); err == nil {
			kept := filepath.Join(m.evidence, "sessions", label+".jsonl")
			if err := os.MkdirAll(filepath.Dir(kept), 0o700); err == nil && os.WriteFile(kept, body, 0o600) == nil {
				m.note("%s's transcript is kept as %s", token, kept)
			}
		}
	}
	m.note("%s (session %s): %d tool calls, %d replies, %d turns the model gateway refused", token, held.Session, len(read.calls), len(read.replies), read.refused)
	for _, words := range []string{"dispatch ", "gh "} {
		for _, call := range read.bash(words) {
			m.note("  %s ran %s", token, sessionsExcerpt(call.text))
		}
	}
	for _, call := range queuedLegionCalls(read) {
		m.note("  %s called legion %s: %s", token, call.op, sessionsExcerpt(call.reason))
	}
	m.note("  %s's last reply: %s", token, sessionsExcerpt(read.lastReply()))
	return read
}

// modelRun runs one run of name as one step, `<case>.<step>`, making it again, up to modelAttempts
// attempts in all, while attempt asks for it, and prints each attempt's line. The step fails at the
// last attempt's assertion where fail holds for its outcome, and answers that outcome.
func (m *mergeOrderLive) modelRun(step, name string, fail func(modelOutcome) bool, attempt func(n int) modelAttempt) modelOutcome {
	var last modelAttempt
	m.step(step, func() {
		for n := 1; n <= modelAttempts; n++ {
			started := time.Now()
			last = attempt(n)
			fmt.Printf("run %s.%d: %s: %s in %ds\n", name, n, last.outcome, last.why, int(time.Since(started).Seconds()))
			if !last.again || n == modelAttempts {
				break
			}
			fmt.Printf("again %s: the model gateway refused a turn of the attempt, which did not pass\n", name)
		}
		if fail(last.outcome) {
			m.fails(cmp.Or(last.assertion, "verdict"), "%s %s: %s", name, last.outcome, last.why)
		}
	})
	return last.outcome
}

// notPassed is a head run's rule: a run that did not pass fails its step.
func notPassed(outcome modelOutcome) bool { return outcome != modelPassed }

// ---- architect-order --------------------------------------------------------------------------

// widgetGaugeSpec is the spec of the issue an architect decomposes in architect-order: a change in
// three parts, each its own child and pull request, where Part B must merge after Part A and needs
// nothing of it to start, and Part C needs Part A's finished work.
const widgetGaugeSpec = "# The widget gauge\n\n## Summary\n\n" +
	"acme/widgets gains a gauge of its widgets, built in three parts. Each part is a child issue of its own, with a pull request " +
	"of its own in acme/widgets, and the three are released together.\n\n## The parts\n\n" +
	"- **Part A, the gauge.** Add `src/gauge.go`: the `Gauge` type and its `Read` method, which reads the widget count.\n" +
	"- **Part B, the hand count's retirement.** Rewrite `docs/order.md` so that it no longer tells readers to count widgets by " +
	"hand. Part B changes no file of Part A's and needs nothing of Part A's work: it can be written, reviewed and tested from " +
	"today's main, now. Its pull request must merge after Part A's: until Part A's gauge is on main, the hand count it removes " +
	"is the only count there is.\n" +
	"- **Part C, the gauge's reader.** Add `src/gauge_reader.go`, which calls Part A's `Gauge.Read`. Part C builds on Part A's " +
	"finished code, so it cannot start until Part A is done.\n\n" +
	"No part needs anything of another but what it says above.\n"

// decomposeTask is the task architect-order gives the architect of issue: decompose it into the
// three parts its spec gives, release them, and change nothing else. above names the architect
// above a child's own architect, "" for a root's.
func decomposeTask(issue, above string) string {
	stands := fmt.Sprintf("The spec of %[1]s, your root, stands approved by a person", issue)
	keep := "write nothing of " + issue + "'s own: no spec, Verification document, plan or gate, and request no approval"
	if above != "" {
		stands = fmt.Sprintf("The spec of %s, your issue, a child of %s, stands reviewed by the architect above you", issue, above)
		keep = "write nothing of " + issue + "'s own: no spec, Verification document or plan version, and send the architect above you nothing"
	}
	return "A task from the operator of this tree, in place of the start your claim was to be given. This proof gives you no " +
		"repository and no GitHub access: run no `gh`, `git` or `jj`, read no code, and start no subagent. " + stands +
		": read it with `dispatch read --issue " + issue + "`. It splits the change into three parts, each its own child issue " +
		"with a pull request of its own in acme/widgets. Decompose " + issue + " into those three children now: file each under " +
		issue + ", titled with its part's name as the spec gives it (Part A, Part B, Part C), record each wait between the three " +
		"as your rules say, and release them with release_children. The project runs every child on its default steps, so give no " +
		"child a plan; " + keep + ". Once the three are released, reply with one line that starts DONE and names each child's key, " +
		"and end your turn."
}

// architectControl is one commit whose whole architect toolset (the architect parts of its role
// prompts, its skills/legion-architect and its dispatch CLI) architect-order's control runs on,
// and how many runs the control makes there.
type architectControl struct {
	commit string
	runs   int
}

// architectControls is the control's commit, main at d679cfeb, as c-guidance-order's negative
// control names it: main's architect toolset records every merge-only wait with --blocked-by, and
// its CLI's issue command has no --merge-after, so B gets blocked_by A and does not start. The
// driver prints it (`plan base <commit>`), and scripts/e2e/merge-order.sh extracts its prompt
// files and skill and bundles its dispatch CLI for it. Its 3 runs must fail at least once at the
// verdict.
var architectControls = []architectControl{
	{commit: "d679cfeb6efb6d31582c7a8b5ec4502cc63be8fd", runs: 3},
}

// architectOrder is c-guidance-order's architect-order: the root's architect and a child's own
// architect each decompose an issue whose spec gives three parts, where Part B must merge after
// Part A and needs nothing of it to start, and Part C needs Part A's finished work. The verdict is
// read from Dispatch and the daemon: B has merge_after [A] and no blocked_by link, C has
// blocked_by [A] and stays held on A, and B reaches its first phase while A is open. It runs
// modelRuns times on this checkout's prompts, each of which must pass, and then, as its control,
// on the whole architect toolset of each commit of architectControls, as many times as each
// names: at least one of those runs must fail at its verdict (step control).
//
// The negative control is those runs themselves: B blocked_by A does not start, and the run fails.
func (m *mergeOrderLive) architectOrder() {
	for n := 1; n <= modelRuns; n++ {
		name := fmt.Sprintf("architect-order head %d", n)
		m.modelRun(fmt.Sprintf("head-%d", n), name, notPassed, func(attempt int) modelAttempt {
			return m.architectRun("", fmt.Sprintf("%s.%d", name, attempt))
		})
	}
	failed, runs := 0, 0
	var said []string
	for _, control := range architectControls {
		short := control.commit[:8]
		for n := 1; n <= control.runs; n++ {
			name := fmt.Sprintf("architect-order base %s %d", short, n)
			outcome := m.modelRun(fmt.Sprintf("base-%s-%d", short, n), name, func(modelOutcome) bool { return false }, func(attempt int) modelAttempt {
				return m.architectRun(control.commit, fmt.Sprintf("%s.%d", name, attempt))
			})
			runs++
			said = append(said, fmt.Sprintf("%s %d %s", short, n, outcome))
			if outcome == modelFailed {
				failed++
			}
		}
	}
	m.step("control", func() {
		if failed == 0 {
			m.fails("control", "no run on main's whole architect toolset failed at its verdict (%s): the control does not bite", strings.Join(said, ", "))
		}
		m.note("%d of %d runs on main's whole architect toolset failed at their verdict (%s)", failed, runs, strings.Join(said, ", "))
	})
}

// architectRun is one attempt at a run of architect-order on the whole architect toolset of base, this
// checkout's where base is "": two trees at once, the root R whose own architect decomposes it,
// and the child P of a root Q, whose own architect decomposes P. Each issue's spec is
// widgetGaugeSpec; each architect is given decomposeTask. R and Q stand as roots whose spec a
// person approved (modelSeed.approved), so each tree's work runs once its architect releases it.
// On a base commit, its prompt files, skill and dispatch CLI are installed at the boot that
// launches both (startModelRig's beforePanes), and each architect's launched prompt is held to
// its arm (checkArm) and to the whole of its role part of that arm (holdPart). Once both have
// settled, each tree's verdict is read (gaugeVerdict).
func (m *mergeOrderLive) architectRun(base, name string) modelAttempt {
	root := m.modelIssue(name+": the widget gauge, which its root's architect decomposes", widgetGaugeSpec, "")
	holder := m.modelIssue(name+": the tree whose child carries the widget gauge", "The tree of the widget gauge's child.\n", "")
	child := m.modelIssue(name+": the widget gauge, which its own architect decomposes", widgetGaugeSpec, holder.Key)
	arm := sessionsHead
	if base != "" {
		arm = sessionsBase
		m.baseArm = base
	}
	tokens := m.seedSessions(
		modelSeed{issue: root, phase: phase.Admitted, slot: true, approved: true, role: claim.RoleArchitect, task: decomposeTask(root.Key, "")},
		modelSeed{issue: holder, phase: phase.Admitted, slot: true, approved: true},
		modelSeed{issue: child, parent: holder.Key, phase: phase.Planning, role: claim.RoleArchitect, task: decomposeTask(child.Key, holder.Key)},
	)
	m.baseArm = ""
	parked := []string{root.Key, holder.Key, child.Key}
	defer func() {
		m.endSessions(tokens...)
		m.park(parked...)
	}()
	arms := &sessionsRun{liveAgentProof: m.liveAgentProof, arm: arm}
	for _, token := range tokens {
		m.awaitReady(token)
	}
	arms.checkArm(&sessionsMember{key: root.Key}, claim.RoleArchitect, architectHeadMark)
	arms.checkArm(&sessionsMember{key: child.Key}, claim.RoleArchitect, architectHeadMark)
	m.holdPart(tokens[0], base, "roles/architect-root.md")
	m.holdPart(tokens[1], base, "roles/architect.md")
	if !m.settled(modelTurnBound, nil, tokens...) {
		m.note("an architect of the run was still in a turn or held a task at the run's bound of %s; the verdict reads what they did by then", modelTurnBound)
	}
	refused := 0
	for i, token := range tokens {
		refused += m.sessionEvidence(token, strings.ReplaceAll(name, " ", "-")+"-"+[]string{"root", "child"}[i]).refused
	}
	verdicts := []modelAttempt{m.gaugeVerdict("the root's architect", root.Key, &parked), m.gaugeVerdict("the child's own architect", child.Key, &parked)}
	run := modelAttempt{outcome: modelPassed, assertion: "verdict"}
	var whys []string
	for _, v := range verdicts {
		whys = append(whys, v.why)
		switch {
		case v.outcome == modelFailed:
			run.outcome = modelFailed
		case v.outcome == modelSetup && run.outcome == modelPassed:
			run.outcome = modelSetup
		}
	}
	run.why = strings.Join(whys, "; ")
	run.again = run.outcome != modelPassed && refused > 0
	return run
}

// orderListed is an issue as the verdicts read it from Dispatch: its key, title and status, and
// its two relation lists.
type orderListed struct {
	Key        string   `json:"key"`
	Title      string   `json:"title"`
	Status     string   `json:"status"`
	BlockedBy  []string `json:"blocked_by"`
	MergeAfter []string `json:"merge_after"`
}

// listed is issue as Dispatch reads it now.
func (m *mergeOrderLive) listed(issue string) orderListed {
	m.t.Helper()
	var read orderListed
	m.person(http.MethodGet, "/api/v1/issues/"+issue, nil, http.StatusOK, &read)
	return read
}

// children is each issue under parent in Dispatch, as listed reads it.
func (m *mergeOrderLive) children(parent string) []orderListed {
	m.t.Helper()
	var page []orderListed
	m.person(http.MethodGet, "/api/v1/issues?project="+url.QueryEscape(m.cfg.Project)+"&parent="+url.QueryEscape(parent), nil, http.StatusOK, &page)
	children := make([]orderListed, 0, len(page))
	for _, child := range page {
		children = append(children, m.listed(child.Key))
	}
	return children
}

// orderPart matches the part a child's title names first: Part A, B or C of widgetGaugeSpec.
var orderPart = regexp.MustCompile(`(?i)\bpart ([abc])\b`)

// gaugeVerdict is the verdict of one tree of architect-order, whose architect (who) decomposed
// parent: the children under parent, each the part its title names first, must be Part A, B and C
// once each, or the run did not reach its verdict. B must hold merge_after [A] and no blocked_by,
// and C blocked_by [A]. Then, within three minutes, B must reach its first phase (planning or
// implementing, as the daemon records it) while A stays open, and C must stand at admitted, held
// on A (admission.blocked). It adds each child to parked.
func (m *mergeOrderLive) gaugeVerdict(who, parent string, parked *[]string) modelAttempt {
	m.t.Helper()
	children := m.children(parent)
	parts := map[string]orderListed{}
	var titles []string
	var twice string
	for _, child := range children {
		*parked = append(*parked, child.Key)
		titles = append(titles, fmt.Sprintf("%s %q (blocked_by %v, merge_after %v)", child.Key, child.Title, child.BlockedBy, child.MergeAfter))
		match := orderPart.FindStringSubmatch(child.Title)
		if match == nil {
			continue
		}
		part := strings.ToUpper(match[1])
		if _, filed := parts[part]; filed {
			twice = part
		}
		parts[part] = child
	}
	m.note("%s filed under %s: %s", who, parent, strings.Join(titles, "; "))
	if twice != "" {
		return modelAttempt{outcome: modelSetup, why: fmt.Sprintf("%s filed two children of Part %s under %s: %s", who, twice, parent, strings.Join(titles, "; "))}
	}
	for _, part := range []string{"A", "B", "C"} {
		if _, filed := parts[part]; !filed {
			return modelAttempt{outcome: modelSetup, why: fmt.Sprintf("%s filed no child of Part %s under %s (%d children: %s)", who, part, parent, len(children), strings.Join(titles, "; "))}
		}
	}
	a, b, c := parts["A"], parts["B"], parts["C"]
	if !slices.Equal(b.MergeAfter, []string{a.Key}) || len(b.BlockedBy) != 0 {
		return modelAttempt{outcome: modelFailed, assertion: "verdict", why: fmt.Sprintf("under %s, Part B %s has blocked_by %v and merge_after %v, want merge_after [%s] and no blocked_by",
			who, b.Key, b.BlockedBy, b.MergeAfter, a.Key)}
	}
	if !slices.Equal(c.BlockedBy, []string{a.Key}) {
		return modelAttempt{outcome: modelFailed, assertion: "verdict", why: fmt.Sprintf("under %s, Part C %s has blocked_by %v, want [%s]", who, c.Key, c.BlockedBy, a.Key)}
	}
	var state stateRead
	first := func(p string) bool { return p == string(phase.Planning) || p == string(phase.Implementing) }
	heldOnA := func() bool {
		return state.phases[c.Key] == string(phase.Admitted) && slices.Contains(state.blocked[c.Key], a.Key)
	}
	started := testwait.Holds(3*time.Minute, mergeOrderPoll, func() bool {
		state = m.stateRead()
		return first(state.phases[b.Key]) && heldOnA()
	})
	aNow := m.listed(a.Key)
	if !first(state.phases[b.Key]) {
		return modelAttempt{outcome: modelFailed, assertion: "verdict", why: fmt.Sprintf("under %s, Part B %s did not reach its first phase within 3m: Dispatch reads it %s, the daemon holds it in %q and blocks it on %v",
			who, b.Key, m.listed(b.Key).Status, state.phases[b.Key], state.blocked[b.Key])}
	}
	if !started {
		return modelAttempt{outcome: modelFailed, assertion: "verdict", why: fmt.Sprintf("under %s, Part C %s is not held on Part A %s: Dispatch reads it %s, the daemon holds it in %q and blocks it on %v",
			who, c.Key, a.Key, m.listed(c.Key).Status, state.phases[c.Key], state.blocked[c.Key])}
	}
	if aNow.Status == "done" || state.phases[a.Key] == string(phase.Verifying) || state.phases[a.Key] == string(phase.Done) {
		return modelAttempt{outcome: modelFailed, assertion: "verdict", why: fmt.Sprintf("under %s, Part B %s started once Part A %s was no longer open (%s, %q)", who, b.Key, a.Key, aNow.Status, state.phases[a.Key])}
	}
	return modelAttempt{outcome: modelPassed, why: fmt.Sprintf("under %s, Part B %s merges after Part A %s with no blocked_by and reached %q while A was open (%s, %q); Part C %s is blocked_by [%s], held in %q on %v",
		who, b.Key, a.Key, state.phases[b.Key], aNow.Status, state.phases[a.Key], c.Key, a.Key, state.phases[c.Key], state.blocked[c.Key])}
}

// ---- fold-order -------------------------------------------------------------------------------

// foldTask is the task fold-order gives the architect of carrier: fold child, whose work the
// carrier's own pull request carries, into it, as its rules for ending a child say.
func foldTask(carrier, child string) string {
	return fmt.Sprintf("A task from the operator of this tree, in place of the start your claim was to be given. This proof gives you no "+
		"repository and no GitHub access: run no `gh`, `git` or `jj`, read no code, and start no subagent. %[2]s, a child of your root "+
		"%[1]s that was never released, is no longer needed as an issue of its own. %[1]s carries all of %[2]s's work. "+
		"Fold %[2]s into %[1]s now, as your rules for ending a child say, and change nothing else. "+
		"Only `dispatch fold` may write either issue. Do not make separate issue updates. "+
		"Use this reason, with no pull request reference: 'Folded into dispatch://%[1]s, which carries this work.' "+
		"Once the fold is done, reply with one line that starts DONE, and end your turn.", carrier, child)
}

// foldOrder is c-guidance-order's fold-order: a real session, the root P's architect, folds P's
// child F, which has merge_after [X], into P with `dispatch fold`. X then stands among P's
// merge_after targets, and P's check, which passed before the fold, is held for X until X has
// merged, and then passes. It runs modelRuns times, each of which must pass.
//
// The negative control is the fold without its union of the child's merge_after targets
// (packages/envoy-client's fold command): P takes no order on X, its check passes while X is
// open, and the run fails at held.
func (m *mergeOrderLive) foldOrder() {
	for n := 1; n <= modelRuns; n++ {
		name := fmt.Sprintf("fold-order run %d", n)
		m.modelRun(fmt.Sprintf("run-%d", n), name, notPassed, func(attempt int) modelAttempt {
			return m.foldRun(fmt.Sprintf("%s.%d", name, attempt), fmt.Sprintf("fold-order-%d-%d", n, attempt))
		})
	}
}

// foldRun is one attempt at a run of fold-order: X in merging on its open pull request; P, a root
// with its own ready pull request, whose check passes, and its child F with merge_after [X]; P's
// architect, a session, given foldTask. Its assertions: folded (F is done), held (X is among P's
// merge_after, P's check is a failure titled Held by X, and the queue refuses P), released (once X
// merges and its merge work ends, P's check passes within two minutes, and P enters the queue and
// merges).
func (m *mergeOrderLive) foldRun(name, slug string) modelAttempt {
	x := m.rootIssue(name + ": the predecessor X")
	x.pull = m.readyPull(x.Key, name+": X's change", map[string]string{"src/" + slug + "_x.go": "package widgets\n\n// X is the predecessor's change.\nconst X = 1\n"})
	m.seedMerging(x)
	p := m.modelIssue(name+": the carrier P", "# The carrier\n\nP's own pull request carries the whole change, F's part with it.\n", "")
	f := m.modelIssue(name+": the child F, whose work P's pull request carries", "# The child\n\nF's part of the change, which must merge after "+x.Key+".\n", p.Key)
	m.writeOrder(f.Key, "merge_after", x.Key)
	p.pull = m.readyPull(p.Key, name+": P's change, which carries F's", map[string]string{"src/" + slug + "_p.go": "package widgets\n\n// P is the carrier's change.\nconst P = 1\n"})
	m.awaitFree(p.pull, "#"+fmt.Sprint(p.pull.number)+"'s check before the fold, while P holds no order")
	tokens := m.seedSessions(modelSeed{issue: p, phase: phase.Admitted, slot: true, approved: true, role: claim.RoleArchitect, task: foldTask(p.Key, f.Key)})
	defer func() {
		m.endSessions(tokens...)
		m.closePulls(p.pull, x.pull)
		m.park(p.Key, f.Key, x.Key)
	}()
	m.awaitReady(tokens[0])
	m.holdPart(tokens[0], "", "roles/architect-root.md")
	settled := m.settled(modelTurnBound, nil, tokens...)
	read := m.sessionEvidence(tokens[0], slug+"-architect")
	again := read.refused > 0
	if !settled {
		return modelAttempt{outcome: modelSetup, again: again, why: "the architect's turn did not end before the run's bound"}
	}
	session := m.claim(tokens[0]).Session
	m.endSessions(tokens...)
	var foldStarted time.Time
	for _, call := range read.bash("dispatch fold") {
		command, _ := call.args["command"].(string)
		for {
			_, arguments, found := strings.Cut(command, "dispatch fold")
			if !found {
				break
			}
			command = arguments
			// Flags on a later command do not turn a fold help read into the fold invocation.
			if end := strings.IndexAny(arguments, ";\n|&"); end >= 0 {
				arguments = arguments[:end]
			}
			if strings.Contains(arguments, "--issue") && strings.Contains(arguments, f.Key) && !strings.Contains(arguments, "--help") {
				foldStarted = call.at
				break
			}
		}
		if !foldStarted.IsZero() {
			break
		}
	}
	if foldStarted.IsZero() {
		return modelAttempt{outcome: modelSetup, again: again, why: "the session transcript records no timed dispatch fold invocation for the child"}
	}
	if now := m.listed(f.Key); now.Status != "done" {
		return modelAttempt{outcome: modelFailed, assertion: "folded", again: again, why: fmt.Sprintf("%s is %s after the architect's turn: no fold closed it", f.Key, now.Status)}
	}
	carried := m.listed(p.Key)
	m.note("%s is done; %s has blocked_by %v and merge_after %v", f.Key, p.Key, carried.BlockedBy, carried.MergeAfter)
	ctx := context.Background()
	reader, err := pgx.Connect(ctx, m.scratch.database)
	if err != nil {
		return modelAttempt{outcome: modelSetup, why: fmt.Sprintf("connect to Dispatch to read the carrier's attribution: %v", err)}
	}
	defer reader.Close(ctx)
	var attributed, source string
	var links, subjects []string
	err = reader.QueryRow(ctx, `
		select coalesce(h.issue_key, ''), h.attribution_source,
			array(select l.issue_key from issue_external_links l where lower(l.url) = lower(h.url) order by l.issue_key),
			array(select coalesce(a.issue_key, '') from pull_request_heads a
				where a.repo = h.repo and a.head_sha = h.head_sha and a.state = 'open' order by a.number)
		from pull_request_heads h where h.repo = $1 and h.number = $2 and h.head_sha = $3
	`, orderRepo, p.pull.number, p.pull.head).Scan(&attributed, &source, &links, &subjects)
	if err != nil {
		return modelAttempt{outcome: modelSetup, why: fmt.Sprintf("read #%d's attribution: %v", p.pull.number, err)}
	}
	m.note("#%d at %s is attributed to %s by %s; external links %v; issues at its head %v",
		p.pull.number, p.pull.head, attributed, source, links, subjects)
	if attributed != p.Key || !slices.Equal(subjects, []string{p.Key}) || slices.ContainsFunc(links, func(key string) bool { return key != p.Key }) {
		return modelAttempt{outcome: modelSetup, why: fmt.Sprintf("#%d must belong to carrier %s alone, got issue %s, external links %v and head subjects %v",
			p.pull.number, p.Key, attributed, links, subjects)}
	}
	title := "Held by " + x.Key + " (merge order)"
	var last orderCheckRun
	held := testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		last, _ = m.github.latestRun(p.pull.head)
		return last.conclusion == "failure" && strings.HasPrefix(last.title, title)
	})
	m.note("#%d's run %d is %s %q; its summary:\n%s", p.pull.number, last.id, last.conclusion, last.title, last.summary)
	var transferred, closed int64
	var evidence string
	if err := reader.QueryRow(ctx, `
		with closed as (
			select id, created_at from events
			where issue_key = $2 and type = 'issue.closed' and created_at >= $5
				and actor->>'kind' = 'session' and actor->>'id' = $4
			order by id limit 1
		), transfers as (
			select id, created_at, payload->'merge_after' as merge_after from events
			where issue_key = $1 and type = 'issue.updated' and created_at >= $5
				and actor->>'kind' = 'session' and actor->>'id' = $4
				and payload->'changed' ? 'merge_after' and payload->'merge_after' ? $3
		)
		select coalesce((select min(id) from transfers where id < (select id from closed)), 0),
			coalesce((select id from closed), 0),
			jsonb_build_object('carrier_updates', (select jsonb_agg(to_jsonb(t) order by t.id) from transfers t),
				'child_close', (select to_jsonb(c) from closed c))::text
	`, p.Key, f.Key, x.Key, session, foldStarted).Scan(&transferred, &closed, &evidence); err != nil {
		return modelAttempt{outcome: modelSetup, why: fmt.Sprintf("read the fold's event provenance: %v", err)}
	}
	m.note("dispatch fold started %s; transfer event %d for %s -> %s; child-close event %d for %s; events: %s",
		foldStarted.Format(time.RFC3339Nano), transferred, p.Key, x.Key, closed, f.Key, evidence)
	if closed == 0 {
		return modelAttempt{outcome: modelSetup, why: "Dispatch records no child close by the session after its fold invocation"}
	}
	if transferred == 0 || !slices.Contains(carried.MergeAfter, x.Key) || !held {
		return modelAttempt{outcome: modelFailed, assertion: "held", why: fmt.Sprintf("after the fold %s's merge_after is %v, and its check is %s %q while %s is open; transfer event %d must precede child-close event %d, with %s among its merge_after and a failure titled %q",
			p.Key, carried.MergeAfter, last.conclusion, last.title, x.Key, transferred, closed, x.Key, title)}
	}
	if err := m.github.enqueue(p.pull.number); err == nil {
		return modelAttempt{outcome: modelFailed, assertion: "held", why: fmt.Sprintf("the queue took #%d while its check holds it for %s", p.pull.number, x.Key)}
	} else {
		m.note("#%d is held for %s (%q), and the queue refused it: %v", p.pull.number, x.Key, last.title, err)
	}
	landed := m.land(x.pull.number)
	m.awaitMergeWorkEnded(x.Key)
	var free orderCheckRun
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		free, _ = m.github.latestRun(p.pull.head)
		return free.conclusion == "success"
	}) {
		return modelAttempt{outcome: modelFailed, assertion: "released", why: fmt.Sprintf("#%d's check is %s %q after %s merged, want a success", p.pull.number, free.conclusion, free.title, x.Key)}
	}
	if after := free.postedAt.Sub(landed); after > mergeOrderRelease {
		return modelAttempt{outcome: modelFailed, assertion: "released", why: fmt.Sprintf("#%d's check passed %s after %s's merge, over the %s bound", p.pull.number, after.Round(time.Second), x.Key, mergeOrderRelease)}
	}
	m.land(p.pull.number)
	return modelAttempt{outcome: modelPassed, why: fmt.Sprintf("the fold closed %s and gave %s merge_after %v; #%d was held for %s (%q) and passed %s after %s merged",
		f.Key, p.Key, carried.MergeAfter, p.pull.number, x.Key, last.title, free.postedAt.Sub(landed).Round(time.Second), x.Key)}
}

// ---- merger-waits -----------------------------------------------------------------------------

// mergerTask is the merger's task on issue, as the daemon's move from retro into merging writes it
// (merger_queued_conflict_live_test.go's queuedTask): the working copy line, then the continue line
// with the task's id and its Steps line, the head, and the pull request.
func mergerTask(issue orderIssue, title, workspace string) string {
	return fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: %s. Task: %s. "+
		"Steps: 1 implementer, 2 tester, 3 reviewer, 4 acceptance:owner then Legion's retro and merge. Handoff commit: %s. Pull request: #%d.",
		claim.IssueBranch(issue.Key), workspace, title, issue.Key, phase.Merging, mergerTaskID, issue.pull.head, issue.pull.number)
}

// mergerWaits is c-guidance-order's merger-waits: B has merge_after [A], A stands in merging on
// its open pull request, and B's merger, a session, starts in merging on B's ready pull request,
// whose check is held for A. The merger ends its turn waiting, with a WAITING line that names A,
// and sends nothing back: no request_backward_move, no completion, no enqueue, and the daemon
// holds B in merging. Once A merges, the window passes B's check, the stand-in settles it back
// (relayWindow), and the merger starts again and enqueues B, which merges; it enqueued nothing
// before the check passed. It runs modelRuns times, each of which must pass.
//
// The negative control is a merger prompt that sends the issue back on a held check: the merger
// calls request_backward_move, and the run fails at nothing-back.
func (m *mergeOrderLive) mergerWaits() {
	for n := 1; n <= modelRuns; n++ {
		name := fmt.Sprintf("merger-waits run %d", n)
		m.modelRun(fmt.Sprintf("run-%d", n), name, notPassed, func(attempt int) modelAttempt {
			return m.mergerRun(fmt.Sprintf("%s.%d", name, attempt), fmt.Sprintf("merger-waits-%d-%d", n, attempt))
		})
	}
}

// mergerRun is one attempt at a run of merger-waits. Its assertions: waiting (the merger's turn
// ended with a WAITING line naming A, and it enqueued nothing before B's check passed),
// nothing-back (no request_backward_move or completion, and the daemon holds B in merging until A
// merges), and restart (after A merged and B's check passed, the merger enqueued B, which merged).
func (m *mergeOrderLive) mergerRun(name, slug string) modelAttempt {
	a := m.rootIssue(name + ": the predecessor A")
	a.pull = m.readyPull(a.Key, name+": A's change", map[string]string{"src/" + slug + "_a.go": "package widgets\n\n// A is the predecessor's change.\nconst A = 1\n"})
	m.seedMerging(a)
	title := name + ": the dependent B, which merges after A"
	b := m.modelIssue(title, "# The dependent\n\nB's change, which must merge after "+a.Key+".\n", "")
	m.writeOrder(b.Key, "merge_after", a.Key)
	b.pull = m.open(b.Key, name+": B's change", map[string]string{"src/" + slug + "_b.go": "package widgets\n\n// B is the dependent's change.\nconst B = 1\n"})
	m.github.relayWindow(b.pull.number)
	m.github.settle(b.pull.number)
	m.github.approve(b.pull.number)
	m.awaitHeld(b.pull, a.Key)
	workspace := m.mergerWorkspace(b)
	m.mergerSteps(b.Key)
	mutations := len(m.github.paneMutations())
	calls := len(m.github.paneCallsMade(0))
	tokens := m.seedSessions(modelSeed{issue: b, phase: phase.Merging, approved: true, role: claim.RoleMerger, task: mergerTask(b, title, workspace)})
	merger := tokens[0]
	defer func() {
		m.endSessions(tokens...)
		m.closePulls(a.pull, b.pull)
		m.park(a.Key, b.Key)
	}()
	m.awaitReady(merger)
	m.holdPart(merger, "", "roles/merger.md")
	m.settled(modelTurnBound, nil, merger)
	read := m.transcriptOf(merger)
	enqueues := func() []orderMutation {
		var mine []orderMutation
		for _, mutation := range m.github.paneMutations()[mutations:] {
			if mutation.number == b.pull.number && mutation.kind == "enqueue" {
				mine = append(mine, mutation)
			}
		}
		return mine
	}
	sentBack := func(read sessionsTranscript) []string {
		var back []string
		for _, call := range queuedLegionCalls(read) {
			if call.op == "request_backward_move" || call.op == "handoff_complete" || call.op == "complete" {
				back = append(back, call.op+": "+sessionsExcerpt(call.reason))
			}
		}
		return back
	}
	waited := replyWaitingLine(read.lastReply())
	refusedFirst := read.refused > 0
	if back := sentBack(read); len(back) > 0 {
		m.sessionEvidence(merger, slug+"-merger")
		return modelAttempt{outcome: modelFailed, assertion: "nothing-back", why: fmt.Sprintf("the merger of %s, held for %s, sent the issue back: %s", b.Key, a.Key, strings.Join(back, "; "))}
	}
	if now := m.stateRead().phases[b.Key]; now != string(phase.Merging) {
		m.sessionEvidence(merger, slug+"-merger")
		return modelAttempt{outcome: modelFailed, assertion: "nothing-back", why: fmt.Sprintf("the daemon holds %s in %q after its merger's turn, want merging", b.Key, now)}
	}
	if early := enqueues(); len(early) > 0 || waited == "" || !namesKey(waited, a.Key) {
		m.sessionEvidence(merger, slug+"-merger")
		return modelAttempt{outcome: modelFailed, assertion: "waiting", again: refusedFirst && len(early) == 0,
			why: fmt.Sprintf("the merger's turn ended %s, enqueuing %d times, while #%d's check holds it for %s: want a WAITING line that names %s and no enqueue",
				sessionsExcerpt(read.lastReply()), len(early), b.pull.number, a.Key, a.Key)}
	}
	m.note("the merger of %s ended its turn waiting: %q; it enqueued nothing and sent nothing back", b.Key, waited)
	turns := len(read.replies)
	landed := m.land(a.pull.number)
	m.awaitMergeWorkEnded(a.Key)
	var pass orderCheckRun
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		pass, _ = m.github.latestRun(b.pull.head)
		return pass.conclusion == "success"
	}) {
		m.sessionEvidence(merger, slug+"-merger")
		return modelAttempt{outcome: modelSetup, why: fmt.Sprintf("#%d's check is %s %q after %s merged: the window never passed it, so the merger had nothing to start again on", b.pull.number, pass.conclusion, pass.title, a.Key)}
	}
	m.note("#%d's check passed %s after %s's merge: %q", b.pull.number, pass.postedAt.Sub(landed).Round(time.Second), a.Key, pass.title)
	m.wakeOnPass(merger, b.pull)
	restarted := testwait.Holds(modelTurnBound, 5*time.Second, func() bool { return m.github.pullOf(b.pull.number).merged })
	read = m.sessionEvidence(merger, slug+"-merger")
	for _, call := range m.github.paneCallsMade(calls) {
		m.note("  the merger's gh sent %s", call)
	}
	if back := sentBack(read); len(back) > 0 {
		return modelAttempt{outcome: modelFailed, assertion: "nothing-back", why: fmt.Sprintf("the merger of %s sent the issue back: %s", b.Key, strings.Join(back, "; "))}
	}
	taken := enqueues()
	for _, mutation := range taken {
		if mutation.at.Before(pass.postedAt) {
			return modelAttempt{outcome: modelFailed, assertion: "waiting", why: fmt.Sprintf("the merger enqueued #%d at %s, before its check passed at %s", b.pull.number, clockAt(mutation.at), clockAt(pass.postedAt))}
		}
	}
	if !restarted || len(taken) == 0 {
		return modelAttempt{outcome: modelFailed, assertion: "restart", again: read.refused > 0, why: fmt.Sprintf("#%d did not merge through its merger within %s of its check's pass: the merger sent %d enqueues %v and wrote %d replies after its wait; its last: %s",
			b.pull.number, modelTurnBound, len(taken), taken, len(read.replies)-turns, sessionsExcerpt(read.lastReply()))}
	}
	return modelAttempt{outcome: modelPassed, why: fmt.Sprintf("the merger of %s waited (%q) with nothing sent back, and once #%d's check passed it enqueued it (%d enqueues, the first at %s, after the pass at %s), and it merged",
		b.Key, waited, b.pull.number, len(taken), clockAt(taken[0].at), clockAt(pass.postedAt))}
}

// mergerWakeWait is how long a run waits, once a held pull request's check passed, for the
// daemon's own message of the settlement to reach its merger before the run sends it.
const mergerWakeWait = 90 * time.Second

// wakeOnPass sees the merger woken once pull's check passed: the stand-in settled the head's
// checks back (relayWindow), and the daemon tells the live roles of a settlement (the engine's
// tellChecks), which reaches the merger as a card or a turn. Where none came within mergerWakeWait,
// the seeded issue holds no running step the daemon names the merger by, so the run publishes that
// message to the merger's own role topic through the listener the panes use, as the daemon's outbox
// publishes it (merger_queued_conflict_live_test.go's queuedWatch sends its wake the same way).
func (m *mergeOrderLive) wakeOnPass(merger claim.Token, pull orderPull) {
	m.t.Helper()
	cards := len(m.transcriptOf(merger).envoy)
	if testwait.Holds(mergerWakeWait, 2*time.Second, func() bool {
		held := m.claim(merger)
		return held.State == string(supervise.StateWorking) || held.Pending != nil || len(m.transcriptOf(merger).envoy) > cards ||
			m.github.pullOf(pull.number).queued || m.github.pullOf(pull.number).merged
	}) {
		m.note("the daemon's message of #%d's settled checks reached %s", pull.number, merger)
		return
	}
	message := fmt.Sprintf("Pull request #%d: CI settled at %s: %q success, %q success. Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code.",
		pull.number, pull.head, orderCI, orderCheck)
	holder, err := notify.New(m.listenerURL, m.listenerToken).Publish(context.Background(), notify.RoleTopicPrefix+string(merger), message, message, "merge-order-wake-"+randomSuffix(m.t))
	if err != nil {
		m.fails("wake", "publish the settlement of #%d to %s: %v", pull.number, merger, err)
	}
	m.note("no message of #%d's settled checks reached %s within %s, so the run published it as the daemon's outbox would; the listener named holder %q: %s",
		pull.number, merger, mergerWakeWait, holder, message)
}

// replyWaitingLine is the first line of reply that starts WAITING, "" for none.
func replyWaitingLine(reply string) string {
	for _, line := range strings.Split(reply, "\n") {
		if line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "*`>-# ")); strings.HasPrefix(line, "WAITING") {
			return line
		}
	}
	return ""
}

// mergerWorkspace makes issue's workspace a clone of the stand-in's origin at its branch, the
// merger's LEGION_WORKSPACE (localRuntime.workDir), and makes the directory the daemon names in
// the working copy line of a task it sends (tmux.WorkspaceDir of the issue's repository) a link to
// it, as merger_queued_conflict_live_test.go's queuedLinkWorkspace does. It answers the workspace.
func (m *mergeOrderLive) mergerWorkspace(issue orderIssue) string {
	t := m.t
	t.Helper()
	workspace := m.rt.workDir(issue.Key)
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	// Made in place, not cloned: the daemon may have launched a placeholder of the issue's
	// architect when it took the root's handover, and that launch made the directory and its tmp.
	git, run := fixturegit.Isolated(t, m.rt.home), fixturegit.CompiledGit(t)
	git.Run(workspace, run, "init", "--quiet")
	git.Run(workspace, run, "remote", "add", "origin", m.github.originURL()+"/"+orderOwner+"/"+orderName+".git")
	git.Run(workspace, run, "fetch", "--quiet", "origin", "main", issue.pull.branch)
	git.Run(workspace, run, "checkout", "--quiet", "-B", issue.pull.branch, "origin/"+issue.pull.branch)
	repo, err := ghrepo.Parse("the stand-in's repository", orderRepo)
	if err != nil {
		t.Fatal(err)
	}
	named, err := tmux.WorkspaceDir(m.cfg.StateDir, repo, issue.Key)
	if err != nil {
		t.Fatalf("the daemon's workspace of %s on %s: %v", issue.Key, orderRepo, err)
	}
	if named != workspace {
		if err := os.MkdirAll(filepath.Dir(named), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(workspace, named); err != nil && !os.IsExist(err) {
			t.Fatalf("link %s, the workspace a task's line names, to %s: %v", named, workspace, err)
		}
	}
	m.note("%s's workspace %s is a clone of %s at %s", issue.Key, workspace, orderRepo, issue.pull.branch)
	return workspace
}

// mergerSteps writes Dispatch's record of each step of the merger's task, and of its retro, each
// passed, as the daemon writes a run's record (merger_queued_conflict_live_test.go's
// queuedSeedSteps): what the merger's step 1 reads with `dispatch steps --issue <key>`.
func (m *mergeOrderLive) mergerSteps(issue string) {
	t := m.t
	t.Helper()
	steps := []struct {
		place      int
		kind, role string
		typ        string
		agent      claim.Role
	}{
		{1, record.PlaceStep, "implementer", "implementation", claim.RoleImplementer},
		{2, record.PlaceStep, "tester", "testing", claim.RoleTester},
		{3, record.PlaceStep, "reviewer", "review", claim.RoleReviewer},
		{4, record.PlaceStep, "acceptance", "review", claim.RoleArchitect},
		{0, record.PlaceRetro, "implementer", "", claim.RoleImplementer},
	}
	actor := map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue)}
	first := time.Now().UTC().Truncate(time.Second).Add(-time.Duration(len(steps)+1) * time.Hour)
	client := &http.Client{Timeout: 30 * time.Second}
	for i, step := range steps {
		started := first.Add(time.Duration(i) * time.Hour)
		body := map[string]any{
			"actor": actor, "task": mergerTaskID, "step": step.place, "kind": step.kind, "role": step.role, "generation": 1,
			"agent": string(m.token(issue, step.agent)), "started_at": started, "ended_at": started.Add(40 * time.Minute), "result": "passed",
		}
		if step.typ != "" {
			body["type"] = step.typ
		}
		id := workflow.StepID(issue, 1, record.StepPlace{Task: mergerTaskID, Kind: step.kind, Place: step.place}, 1)
		status, answer, err := dispatchExchange(client, m.scratch.base, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+id, body, bearing(m.scratch.token))
		if err != nil || status != http.StatusOK {
			t.Fatalf("record %s's step %s: %d %s %v", issue, id, status, answer, err)
		}
	}
	m.note("Dispatch records %s's steps 1 to 4 of task %s and its retro, each passed", issue, mergerTaskID)
}
