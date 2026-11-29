//go:build e2e

// The live proof's driver for the group of each new issue: a project declares the experiment
// planning, whose arm a runs each issue as its owner gives it (plan owner), whose arm b runs the
// project's default steps (plan default), and whose arm c runs the one step implementer:owner, the
// owner doing the whole issue itself (plan owner-alone). The whole daemon records the group each
// new issue is drawn into, the operator reads it with the real `legion state`, the owner of an
// issue of a has its plan taken, the owner of an issue of b or of c is answered PLAN_NOT_TAKEN,
// and the one step of an issue of c is given to its owner, not to an implementer, and then its
// retro, the owner reporting each with complete_step until the issue reaches merging.
// scripts/e2e/experiment.sh builds this driver with `-tags e2e` and owns the nats-server and the
// PostgreSQL it runs against.
//
// Nothing of the draw's path is stood in for. Dispatch is the real server this checkout builds
// (startScratchDispatchOn), on a database of its own, its events on the script's broker, which the
// daemon consumes, as the person's handover proof runs it (personHandoverRig). The daemon is the
// whole daemon (run, through startDaemonLogging) with dispatch_url at that server. Each issue is
// created and handed to Legion as the person's todo through Dispatch's API, as at the dashboard;
// its owner writes its plan as the document plan.md with the real `dispatch artifact`
// (packages/envoy-client/bin/dispatch.ts under bun), as its prompt tells it to, and gives it with
// register_plan through the daemon's API, as its plugin does; the owner of the issue of c writes
// its step's handoff record with the real `dispatch handoff-write` under its own session and
// reports its step and its retro with complete_step through the same API, as its plugin does; and
// the operator reads the groups with the `legion` this checkout builds.
//
// What is stood in for lies outside the draw: GitHub's REST API (blockersGitHub, and from the
// third boot experimentGitHub, which also lists the pull request the owner of the issue of c opens
// on its branch), the Apps' tokens (workflowTokenRecorder), Envoy's listener (unreachable, as the
// rig leaves it), and the panes, which the package's fake runtime launches and nothing plays.
package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// experimentLive is one run of the proof: the person's handover rig with the daemon it boots, the
// checkout the two commands run out of, the `legion` this run built, the dispatch CLI's own home,
// and the issues the steps drove. The embedded liveProof gives the steps their `== <name>` and
// `ok <name>` lines and their notes, and nothing else of it is set.
type experimentLive struct {
	liveProof
	r       *personHandoverRig
	root    string
	legion  string
	cliHome string
	// drawnA are the two issues drawn into the arm a, the first of which its owner gives a plan,
	// and drawnB the issue drawn into the arm b after the second boot.
	drawnA []experimentIssue
	drawnB experimentIssue
}

// experimentIssue is one issue the proof handed to Legion, and a minter of the grants its
// architect's registered session holds.
type experimentIssue struct {
	scratchIssue
	grant func() string
}

// TestExperimentLive drives the proof's steps against one Dispatch and the daemon booted three
// times on one database: first with the experiment at mode on and the arm a, for two issues, then
// with the arm b, for a third, and last with the arm c, for a fourth. Each issue keeps the arm of
// its draw whatever the settings say later, which the operator's line after each later boot shows,
// and each record of a step names the variant of its issue, which `dispatch steps` prints. The
// admission cap is four, so the fourth issue takes a slot beside the first three.
func TestExperimentLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker for Dispatch's events; scripts/e2e/experiment.sh starts a nats-server and sets it", liveNATSURLEnv)
	}
	root := liveCLICheckout(t)
	options := scratchDispatchOptions{natsURL: natsURL, root: root}
	daemonLog := os.Getenv(liveDaemonLogEnv)
	if daemonLog != "" {
		options.log = evidenceFile(t, filepath.Join(filepath.Dir(daemonLog), "dispatch.log"))
	}
	r := newPersonHandoverRigOn(t, options, 4)
	if daemonLog != "" {
		r.daemonLog = evidenceFile(t, daemonLog)
	}
	l := &experimentLive{liveProof: liveProof{t: t}, r: r, root: root, legion: buildProofLegion(t, root, t.TempDir()), cliHome: t.TempDir()}
	l.declare("a")
	r.boot()
	l.note("Dispatch %s (database of its own, events on %s), project %s whose default repository is acme/widgets; daemon at %s, admission cap %d; the project declares the experiment planning at mode on, arm a",
		r.baseURL, natsURL, r.cfg.Project, r.d.base, r.cfg.AdmissionCap)
	l.step("group-recorded", l.groupRecorded)
	l.step("owner-plan-taken", l.ownerPlanTaken)
	l.step("default-not-taken", l.defaultNotTaken)
	l.step("variant-on-steps", l.variantOnSteps)
	l.step("owner-alone", l.ownerAlone)
}

// declare sets the daemon's project to declare the experiment planning, its arms a, b and c
// (planningExperiment), at mode on, giving every new issue the arm onVariant; the daemon reads it
// at its next boot.
func (l *experimentLive) declare(onVariant string) {
	l.r.cfg.Projects[l.r.cfg.Project] = config.Project{Experiments: []config.Experiment{planningExperiment(config.ExperimentOn, onVariant)}}
}

// reboot stops the daemon, rebinds the ports it held and boots it again with its project declaring
// the experiment planning at the arm onVariant (declare), as an operator restarts it on new
// settings.
func (l *experimentLive) reboot(onVariant string) {
	l.t.Helper()
	l.r.d.stop()
	rebindHeldPorts(l.t, &l.r.cfg)
	l.declare(onVariant)
	l.r.boot()
}

// groupRecorded hands two issues to Legion with the arm a in force. `legion state` prints the
// line `planning: 2 issues — 2 a (on)`, and `legion state --json` shows on each issue its
// assignment of planning, the arm a at mode on with the instant of its draw and the group the arm
// set, `owner`. Control: before either issue, the same command prints `planning: none`.
func (l *experimentLive) groupRecorded() {
	before := l.legionState()
	if !slices.Contains(strings.Split(before, "\n"), "planning: none") {
		l.t.Fatalf("`legion state` before any issue printed no line `planning: none`:\n%s", before)
	}
	l.note("before any issue, `legion state` prints `planning: none`")
	for _, title := range []string{"Ledger reconciles nightly", "Billing exports quarterly totals"} {
		created := l.r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
		l.drawnA = append(l.drawnA, experimentIssue{scratchIssue: created, grant: l.r.admit(created.Key)})
	}
	const want = "planning: 2 issues — 2 a (on)"
	after := l.legionState()
	if !slices.Contains(strings.Split(after, "\n"), want) {
		l.t.Fatalf("`legion state` after two issues at the arm a printed no line %q:\n%s", want, after)
	}
	l.note("%s and %s handed to Legion; `legion state` prints %q", l.drawnA[0].Key, l.drawnA[1].Key, want)
	state := l.stateJSON()
	for _, issue := range l.drawnA {
		shown := l.planningShown(state, issue.Key, "a", config.PlanGroupOwner)
		l.note("`legion state --json` shows %s in planning, arm %s, mode %s, group %s, drawn at %s", issue.Key, shown.Variant, shown.Mode, shown.Plan, shown.DrawnAt)
	}
}

// ownerPlanTaken: the owner of the first issue of the arm a writes plan.md with `dispatch
// artifact` and gives it with register_plan, which takes it; once its gate opens, the issue's run
// starts at implementing, the plan's first step, on the plan of the source owner.
func (l *experimentLive) ownerPlanTaken() {
	issue := l.drawnA[0]
	document := l.writePlan(issue.Key)
	if answer := l.r.givePlan(issue.Key, document, issue.grant); answer.status != http.StatusOK {
		l.t.Fatalf("register_plan on %s, of the arm a, answered %+v; want 200, the plan taken", issue.Key, answer)
	}
	l.note("register_plan on %s answered 200: the plan `implementer reviewer` is taken", issue.Key)
	ran := l.firstStep(issue)
	if ran.firstStep != phase.Implementing || ran.source != record.PlanSourceOwner || ran.variant != "a" || ran.plan != string(config.PlanGroupOwner) {
		l.t.Fatalf("%s came to %+v; want the arm a, whose plan is owner, and its run at implementing on the owner's plan", issue.Key, ran)
	}
	l.note("its gate opened: %s runs at %s on the plan of the source %s", issue.Key, ran.firstStep, ran.source)
}

// defaultNotTaken: the daemon is stopped and booted again with the arm b in force, and a third
// issue is handed to Legion. Its owner writes plan.md and gives it with register_plan twice, and
// each send is answered 409 PLAN_NOT_TAKEN with the group's sentence; once its gate opens, its run
// starts at planning, the project's default steps, on the plan of the source default. `legion
// state` then counts the two issues of a beside the one of b: each keeps the arm of its draw.
func (l *experimentLive) defaultNotTaken() {
	l.reboot("b")
	l.note("the daemon was stopped and booted again with the experiment planning at the arm b")
	created := l.r.create(asSession, "Search ranks fresher pages", map[string]any{"labels": []string{"legion"}})
	issue := experimentIssue{scratchIssue: created, grant: l.r.admit(created.Key)}
	l.drawnB = issue
	document := l.writePlan(issue.Key)
	l.refusedTwice(issue, document, "b", notTakenAnswer(issue.Key, "b", config.PlanGroupDefault))
	ran := l.firstStep(issue)
	if ran.firstStep != phase.Planning || ran.source != record.PlanSourceDefault || ran.variant != "b" || ran.plan != string(config.PlanGroupDefault) {
		l.t.Fatalf("%s came to %+v; want the arm b, whose plan is default, and its run at planning on the default steps", issue.Key, ran)
	}
	l.note("its gate opened: %s runs at %s on the plan of the source %s", issue.Key, ran.firstStep, ran.source)
	const counted = "planning: 3 issues — 2 a (on), 1 b (on)"
	if state := l.legionState(); !slices.Contains(strings.Split(state, "\n"), counted) {
		l.t.Fatalf("`legion state` after the second boot printed no line %q:\n%s", counted, state)
	}
	l.note("`legion state` prints %q: the issues drawn before the second boot keep the arm a", counted)
}

// variantOnSteps reads the variant of each issue as a person reads it, with the real `dispatch
// steps --issue <KEY>` under bun: the third issue, drawn at the arm b, prints `Experiment
// planning: variant b.` right after its header and before its first run, and the first, drawn at
// the arm a, `Experiment planning: variant a.` there. The daemon writes each step record of an
// issue in a group with the experiment and the variant of its draw (the workflow's stepWrite), and
// its outbox sends the pair after the record, on the record's experiment route of this checkout's
// Dispatch, so the line stands once that row has run: the command runs again until it prints the
// line, within the wait's bound, and the line must then stand in that place (variantPlace).
// Control: a daemon whose step write leaves the pair out prints neither line, and this step fails;
// a `dispatch steps` that prints the line after the runs fails it too, naming where the line stands.
func (l *experimentLive) variantOnSteps() {
	shell := cliShell{t: l.t, dir: l.cliHome, session: scratchSession, base: l.r.baseURL, token: scratchAgentToken}
	for _, want := range []struct {
		issue experimentIssue
		line  string
	}{
		{issue: l.drawnB, line: "Experiment planning: variant b."},
		{issue: l.drawnA[0], line: "Experiment planning: variant a."},
	} {
		var printed, out string
		if !testwait.Holds(testwait.Bounded(l.t, time.Minute, 5*time.Second), 500*time.Millisecond, func() bool {
			ran, code := shell.bun(nil, dispatchCLI(l.root), "steps", "--issue", want.issue.Key)
			printed = string(ran.stdout)
			out = printed + string(ran.stderr)
			return code == 0 && slices.Contains(strings.Split(printed, "\n"), want.line)
		}) {
			l.t.Fatalf("`dispatch steps --issue %s` never printed the line %q; its last run printed:\n%s", want.issue.Key, want.line, out)
		}
		if err := variantPlace(want.issue.Key, want.line, printed); err != nil {
			l.t.Fatalf("`dispatch steps --issue %s` printed the line %q out of its place: %v; it printed:\n%s", want.issue.Key, want.line, err, out)
		}
		l.note("`dispatch steps --issue %s` prints %q right after its header and before its first run", want.issue.Key, want.line)
	}
}

// ownerAlone: the daemon is stopped and booted a third time with the arm c in force, its GitHub
// the rig's own with the open pull request of one branch beside it (experimentGitHub), and a
// fourth issue is handed to Legion. Its owner writes plan.md and gives it with register_plan
// twice, and each send is answered 409 PLAN_NOT_TAKEN with the sentence of the group owner-alone;
// once its gate opens, its run starts at implementing on the plan of the source default whose one
// task, default, runs on the one step implementer:owner, and Legion gives that step to the owner,
// not to an implementer (givenToTheOwner): the implementer's phases row of step 1 holds the claim
// of the issue's architect, an owner-step notice of step 1 is queued for it, and the runtime
// launched or the outbox queued no start of the issue's implementer's claim. The owner opens its
// pull request on the issue's branch, which GitHub then lists, writes the step's implement handoff
// record under its own session, and reports that step with complete_step at step 1 through the
// daemon's API (POST /legion/v1/steps/complete), naming the run its owner-step notice tells, its
// commit and that record. Legion then gives the task of the retro to the owner the same way, and
// the owner reports the retro with complete_step at step 0 and a plan rating through the same
// route. Each report answers 200, and the issue reaches merging. `legion state` then counts the
// issues of a and of b beside the one of c, each keeping the arm of its draw, and `legion state
// --json` shows on the fourth issue its assignment of planning, the arm c at mode on with the
// instant of its draw and the group the arm set, `owner-alone`. A daemon that runs the group as
// default, or gives its step or its retro to an implementer's claim, fails this step, and so does
// one that refuses either report, naming the status, the code and the error it answered.
func (l *experimentLive) ownerAlone() {
	opened := &openPull{}
	l.r.github = experimentGitHub(l.t, l.r.github, opened)
	l.reboot("c")
	l.note("the daemon was stopped and booted a third time with the experiment planning at the arm c, its GitHub listing the open pull request of the fourth issue's branch once its owner opens it")
	created := l.r.create(asSession, "Onboarding emails welcome newcomers", map[string]any{"labels": []string{"legion"}})
	issue := experimentIssue{scratchIssue: created, grant: l.r.admit(created.Key)}
	document := l.writePlan(issue.Key)
	l.refusedTwice(issue, document, "c", notTakenAnswer(issue.Key, "c", config.PlanGroupOwnerAlone))
	ran := l.firstStep(issue)
	if ran.firstStep != phase.Implementing || ran.source != record.PlanSourceDefault || ran.variant != "c" ||
		ran.plan != string(config.PlanGroupOwnerAlone) || !slices.Equal(ran.tasks, ownerAloneTasks) {
		l.t.Fatalf("%s came to %+v; want the arm c, whose plan is owner-alone, and its run at implementing on a plan of the source default whose tasks are %q",
			issue.Key, ran, ownerAloneTasks)
	}
	l.note("its gate opened: %s runs at %s on the plan of the source %s, whose tasks are %q", issue.Key, ran.firstStep, ran.source, ran.tasks)
	owner := l.r.architectToken(issue.Key)
	work := l.r.readOwnersWork(issue.Key, ownerAloneStep)
	if err := givenToTheOwner(issue.Key, work, owner, phase.Implementing); err != nil {
		l.t.Fatal(err)
	}
	l.note("Legion gave %s of %s to its owner: the implementer's phases row holds %s at entry %d, the owner-step notices queued tell %q, and no start of an implementer's claim was launched or queued",
		placeWords(ownerAloneStep), issue.Key, work.claim, work.entry, work.told)
	branch := claim.IssueBranch(issue.Key)
	opened.open(branch, ownerAlonePull, ownerAloneHead)
	l.note("the owner opened pull request #%d on %s at %s, which GitHub now lists open on that branch", ownerAlonePull, branch, ownerAloneHead)
	written := l.writeHandoff(issue.Key)
	l.reportOwnersRun(issue, ownerAloneStep, phase.Implementing, api.CompleteStepRequest{Summary: ownerAloneSummary, Commit: ownerAloneHead,
		HandoffID: written.id, HandoffVersion: written.version})
	if at := l.r.record(issue.Key).Phase; at != phase.Retro {
		l.t.Fatalf("%s stands in %s after its owner reported %s; want retro, since its task runs no other step", issue.Key, at, placeWords(ownerAloneStep))
	}
	retro := l.r.readOwnersWork(issue.Key, ownerAloneRetro)
	if err := givenToTheOwner(issue.Key, retro, owner, phase.Retro); err != nil {
		l.t.Fatal(err)
	}
	l.note("Legion gave %s of %s to its owner: the implementer's phases row holds %s at entry %d, the owner-step notices queued tell %q, and no start of an implementer's claim was launched or queued",
		placeWords(ownerAloneRetro), issue.Key, retro.claim, retro.entry, retro.told)
	rating, reason := 4, "One step of the owner's own fit the whole of this work."
	l.reportOwnersRun(issue, ownerAloneRetro, phase.Retro, api.CompleteStepRequest{Summary: "Rated the plan of one step.", Commit: ownerAloneHead,
		PlanRating: &rating, PlanReason: &reason})
	if at := l.r.record(issue.Key).Phase; at != phase.Merging {
		l.t.Fatalf("%s stands in %s after its owner reported %s; want merging, which follows the retro of its one task", issue.Key, at, placeWords(ownerAloneRetro))
	}
	l.note("%s stands in %s once its owner reported its retro", issue.Key, phase.Merging)
	const counted = "planning: 4 issues — 2 a (on), 1 b (on), 1 c (on)"
	if state := l.legionState(); !slices.Contains(strings.Split(state, "\n"), counted) {
		l.t.Fatalf("`legion state` after the third boot printed no line %q:\n%s", counted, state)
	}
	l.note("`legion state` prints %q: the issues drawn before the third boot keep the arms a and b", counted)
	shown := l.planningShown(l.stateJSON(), issue.Key, "c", config.PlanGroupOwnerAlone)
	l.note("`legion state --json` shows %s in planning, arm %s, mode %s, group %s, drawn at %s", issue.Key, shown.Variant, shown.Mode, shown.Plan, shown.DrawnAt)
}

// The owner of the fourth issue works its step as an implementer works one: it stands on the
// commit ownerAloneHead, which heads the pull request ownerAlonePull it opens on the issue's
// branch, and its report of the step and the implement handoff record it writes both say
// ownerAloneSummary.
const (
	ownerAloneHead    = "c0ffee0123456789abcdef0123456789abcdef04"
	ownerAlonePull    = 4
	ownerAloneSummary = "Built the onboarding email."
)

// writeHandoff writes the implement handoff record of key with the real `dispatch handoff-write`,
// run as its owner's session runs it: the session admit registered for key's architect, the one
// the daemon holds the record of the owner's report to (api's handoffRecord). It answers the record
// the command reported (parseWritten); a session admit did not register fails the proof.
func (l *experimentLive) writeHandoff(key string) handoffWritten {
	l.t.Helper()
	architect, ok := l.r.architects[key]
	if !ok {
		l.t.Fatalf("no architect of %s was launched and registered by admit", key)
	}
	file := filepath.Join(l.cliHome, "implement-"+key+".json")
	body := fmt.Sprintf("{\"schemaVersion\": 1, \"phase\": \"implement\", \"issue\": %q, \"summary\": %q}\n", key, ownerAloneSummary)
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		l.t.Fatalf("write the implement handoff of %s: %v", key, err)
	}
	shell := cliShell{t: l.t, dir: l.cliHome, session: architect.session, base: l.r.baseURL, token: scratchAgentToken}
	ran, code := shell.bun(nil, dispatchCLI(l.root), "handoff-write", "--issue", key, "--phase", "implement", "--body-file", file)
	written := parseWritten(l.t, string(ran.stdout)+string(ran.stderr), code)
	l.note("`dispatch handoff-write --issue %s --phase implement` as %s, its owner's session: %s", key, architect.session, written.line)
	return written
}

// reportOwnersRun sends report as issue's owner reports its run of place, in the phase at, with
// complete_step through the daemon's API (POST /legion/v1/steps/complete), as its plugin sends it:
// under a fresh grant of the session admit registered for the issue's architect, and naming the
// run the newest owner-step notice of that place tells (toldRun) by its place, 1 for step 1 and 0
// for the retro, its task and its count of starts. Any answer but 200 fails the proof, naming the
// status, the code and the error.
func (l *experimentLive) reportOwnersRun(issue experimentIssue, place record.StepPlace, at phase.Phase, report api.CompleteStepRequest) {
	l.t.Helper()
	told := l.toldRun(issue.Key, place, at)
	step, run := told.Place, told.Starts
	report.GrantID, report.Issue, report.Step, report.Task, report.Run = issue.grant(), issue.Key, &step, told.Task, &run
	status, body := l.r.d.request(http.MethodPost, "/legion/v1/steps/complete", report, false)
	if status != http.StatusOK {
		var failure api.Failure
		if err := json.Unmarshal(body, &failure); err != nil {
			l.t.Fatalf("complete_step on %s at step %d of task %s, run %d (%s), answered %d with a body that is no failure (%v): %s; want 200",
				issue.Key, step, told.Task, run, placeWords(place), status, err, body)
		}
		l.t.Fatalf("complete_step on %s at step %d of task %s, run %d (%s), answered %d %s: %s; want 200, the owner's report taken",
			issue.Key, step, told.Task, run, placeWords(place), status, failure.Code, failure.Error)
	}
	l.note("complete_step on %s at step %d of task %s, run %d (%s), %s, answered 200", issue.Key, step, told.Task, run, placeWords(place), reportWords(report))
}

// toldRun is the run of place of key's task, in the phase at, that the newest owner-step notice
// queued on key tells (record.NoticeStep): the run the owner's report names, read from the
// notices readOwnersWork reads (noticesOfKind). A key with no such notice fails the proof.
func (l *experimentLive) toldRun(key string, place record.StepPlace, at phase.Phase) record.NoticeStep {
	l.t.Helper()
	var told *record.NoticeStep
	for _, notice := range noticesOfKind(l.t, l.r.pool, key, record.OwnerStepNotice) {
		if notice.OwnerStep != nil && notice.OwnerStep.StepPlace() == place && notice.Phase == at {
			told = notice.OwnerStep
		}
	}
	if told == nil {
		l.t.Fatalf("no owner-step notice queued on %s tells %s", key, toldWords(place, at))
	}
	return *told
}

// reportWords is what an owner's report carries beside its run, as a note names it: its commit,
// and its handoff record or its rating of the plan where it names one.
func reportWords(report api.CompleteStepRequest) string {
	words := "commit " + report.Commit
	if report.HandoffID != "" {
		words += fmt.Sprintf(", handoff record %s version %d", report.HandoffID, report.HandoffVersion)
	}
	if report.PlanRating != nil && report.PlanReason != nil {
		words += fmt.Sprintf(", plan rating %d, %q", *report.PlanRating, *report.PlanReason)
	}
	return words
}

// writePlan writes ownersPlan as the document plan.md of key with the real `dispatch artifact`,
// run as the owner's session runs it, and answers the document's id, which register_plan names,
// from Dispatch's listing of the issue's documents.
func (l *experimentLive) writePlan(key string) string {
	l.t.Helper()
	shell := cliShell{t: l.t, dir: l.cliHome, session: scratchSession, base: l.r.baseURL, token: scratchAgentToken}
	ran, code := shell.bun(nil, dispatchCLI(l.root), "artifact", "--issue", key, "--name", "plan.md", "--content", ownersPlan)
	out := string(ran.stdout) + string(ran.stderr)
	if code != 0 {
		l.t.Fatalf("`dispatch artifact --issue %s --name plan.md` exited %d:\n%s", key, code, out)
	}
	l.note("`dispatch artifact --issue %s --name plan.md`: %s", key, strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	var documents []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	dispatchCall(l.t, l.r.baseURL, http.MethodGet, "/api/v1/issues/"+key+"/artifacts", nil, &documents)
	for _, document := range documents {
		if document.Name == "plan.md" {
			return document.ID
		}
	}
	l.t.Fatalf("Dispatch lists no plan.md among the documents of %s: %+v", key, documents)
	return ""
}

// refusedTwice has issue's owner give document with register_plan twice, as its plugin sends it
// again, and fails the proof unless each send is answered want, the refusal of the arm variant
// (notTakenAnswer).
func (l *experimentLive) refusedTwice(issue experimentIssue, document, variant string, want planAnswer) {
	l.t.Helper()
	for send := 1; send <= 2; send++ {
		if answer := l.r.givePlan(issue.Key, document, issue.grant); answer != want {
			l.t.Fatalf("send %d of register_plan on %s, of the arm %s, answered %+v; want %+v", send, issue.Key, variant, answer, want)
		}
		l.note("send %d of register_plan on %s answered %d %s: %s", send, issue.Key, want.status, want.failure.Code, want.failure.Error)
	}
}

// firstStep opens issue's gate as the person does, waits for its run to start, and reads from the
// daemon's database the row of planning it holds, the phase its run started in and the source of
// the plan it walks.
func (l *experimentLive) firstStep(issue experimentIssue) drawnIssue {
	l.t.Helper()
	l.r.registerGate(issue.Key, issue.PrimaryArtifactID, issue.grant)
	l.r.approve(issue.PrimaryArtifactID)
	settled(l.t, l.r.d, "start the first step of "+issue.Key, func(s api.State) bool {
		started := s.Issues[issue.Key].Phase
		return started != "" && started != phase.Admitted
	})
	ran := drawnIssue{key: issue.Key}
	l.r.readDrawn(&ran)
	return ran
}

// planningShown is key's assignment of planning as state, read with `legion state --json`, shows
// it, failing the proof unless it is the arm variant at mode on, with the instant of its draw and
// the group the arm set.
func (l *experimentLive) planningShown(state api.State, key, variant string, group config.PlanGroup) api.AssignmentView {
	l.t.Helper()
	assignments := state.Issues[key].Assignments
	at := slices.IndexFunc(assignments, func(a api.AssignmentView) bool { return a.Experiment == "planning" })
	if at < 0 || assignments[at].Variant != variant || assignments[at].Mode != string(config.ExperimentOn) || assignments[at].DrawnAt == nil || assignments[at].Plan != string(group) {
		l.t.Fatalf("`legion state --json` shows %s's assignments as %+v; want planning at the arm %s, mode on, with the instant of its draw and the group %s", key, assignments, variant, group)
	}
	return assignments[at]
}

// legionState runs the `legion state` this run built, with args, as an operator's shell runs it
// against the daemon, and answers what it printed; a run that fails fails the proof.
func (l *experimentLive) legionState(args ...string) string {
	l.t.Helper()
	command := exec.Command(l.legion, append([]string{"state"}, args...)...)
	command.Dir = l.cliHome
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + l.cliHome, "LEGION_DAEMON_URL=" + l.r.d.base}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			l.t.Fatalf("`legion state %s` exited %d:\n%s%s", strings.Join(args, " "), exit.ExitCode(), stdout.String(), stderr.String())
		}
		l.t.Fatalf("run `legion state %s`: %v", strings.Join(args, " "), err)
	}
	return stdout.String()
}

// stateJSON is the daemon's state as the operator reads it with `legion state --json`; output that
// does not decode fails the proof.
func (l *experimentLive) stateJSON() api.State {
	l.t.Helper()
	var state api.State
	if err := json.Unmarshal([]byte(l.legionState("--json")), &state); err != nil {
		l.t.Fatalf("decode `legion state --json`: %v", err)
	}
	return state
}

// openPull is the one pull request experimentGitHub lists open: the branch it is open on, its
// number, the commit it heads and when it opened, and none while branch is empty. The step sets it
// once its issue's owner opens the pull request, and the stand-in reads it on its server's own
// goroutines, so a mutex holds it.
type openPull struct {
	mu     sync.Mutex
	branch string
	number int
	head   string
	at     time.Time
}

// open lists the pull request number, heading head, open on branch from now on.
func (p *openPull) open(branch string, number int, head string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.branch, p.number, p.head, p.at = branch, number, head, time.Now().UTC()
}

// listing is GitHub's answer to request where request lists the open pull requests of the branch
// p is open on, as GitHub answers GET /repos/<owner>/<name>/pulls?head=<owner>:<branch>&state=open
// (githubrest's OpenPullRequestOn, which the owner's report of an implementer step reads, api's
// openPullRequestRead), and false for every other request: another path, the listing of another
// branch, and every listing before the pull request opens.
func (p *openPull) listing(request *http.Request) (string, bool) {
	rest, isRepository := strings.CutPrefix(request.URL.Path, "/repos/")
	parts := strings.Split(rest, "/")
	_, branch, _ := strings.Cut(request.URL.Query().Get("head"), ":")
	p.mu.Lock()
	defer p.mu.Unlock()
	if request.Method != http.MethodGet || !isRepository || len(parts) != 3 || parts[2] != "pulls" || p.branch == "" || branch != p.branch {
		return "", false
	}
	repository := parts[0] + "/" + parts[1]
	return fmt.Sprintf(`[{"number":%d,"state":"open","html_url":"https://github.com/%s/pull/%d","head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"},"updated_at":%q}]`,
		p.number, repository, p.number, p.branch, p.head, repository, p.at.Format(time.RFC3339)), true
}

// experimentGitHub is GitHub's REST API as the third boot of the proof's daemon reads it: the
// listing of the open pull request opened holds (openPull.listing), and every other request
// forwarded to standIn, the rig's own stand-in (blockersGitHub), whose answer it is. So until the
// fourth issue's owner opens its pull request the daemon reads GitHub as the two boots before it
// did, and after that it reads the pull request on that issue's branch alone: the listing of any
// other branch is still the stand-in's 404, and blockersGitHub serves every other proof of the rig
// as before.
func experimentGitHub(t *testing.T, standIn string, opened *openPull) string {
	t.Helper()
	target, err := url.Parse(standIn)
	if err != nil {
		t.Fatalf("parse the URL of the rig's GitHub stand-in %q: %v", standIn, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if listed, ok := opened.listing(r); ok {
			_, _ = io.WriteString(w, listed)
			return
		}
		// The stand-in sets its own content type, and the forward adds each header of its answer
		// to this one's, so the header set here goes and the answer is the stand-in's alone.
		w.Header().Del("Content-Type")
		forward.ServeHTTP(w, r)
	}})
}
