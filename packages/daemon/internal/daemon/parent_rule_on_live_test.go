//go:build e2e

// The live proof's driver of the parent-status rule switched on for a project: a scratch Dispatch
// that starts with the project in DISPATCH_PARENT_STATUS_RULE_PROJECTS repairs the closed parent
// that holds an open child, refuses a parent's close while a child is open and reopens the closed
// ancestors of a reopened child, and the whole daemon starts nothing for the repaired parent and
// writes it done once its last child closed. The same run with the project unlisted is its
// control, and each of its checks must fail there. scripts/e2e/parent-rule-on.sh builds this
// driver with `-tags e2e` and owns the nats-server and the PostgreSQL it runs against.
//
// Dispatch is the real server this checkout builds, on a database of its own, with its events on
// the run's broker, which the daemon consumes. The daemon is the whole daemon with dispatch_url at
// that server, and the parent's run walks as the package's done-by-checks tests walk it
// (doneByChecksRig, done_by_checks_rig_test.go): each role over the worker stream and the daemon's
// own routes, the merge on the rig's GitHub stand-in, and the pass of the parent's check recorded
// in Dispatch. Every write a check judges is the real `dispatch` CLI
// (packages/envoy-client/bin/dispatch.ts under bun) run as a person of the project with a
// personal token that holds the person scope.
//
// What is stood in for lies outside the rule: GitHub's REST API, the Apps' tokens, Envoy's
// listener and the panes, which the package's fake runtime launches and the driver plays.
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// parentRuleOnRepaired is the line Dispatch logs at each start once its repair of the rule has
// run, with how many closed issues it reopened and how many it could not.
var parentRuleOnRepaired = regexp.MustCompile(`msg="dispatch: parent status repair finished" reopened=(\d+) failed=(\d+)`)

// parentRuleOnAdmissions are the daemon's log messages that admit an issue.
var parentRuleOnAdmissions = []string{
	"admission: slot taken",
	"admission: a request on a merged issue starts its next change",
	"admission: queued a person's handover",
}

// parentRuleOnRepairActor is the actor Dispatch's start-up repair writes as.
var parentRuleOnRepairActor = scratchActor{Kind: "system", ID: "parent-status-rule"}

// TestParentRuleOnLive runs the proof's five checks twice, each time on a rig of its own: with
// the rig's project listed in DISPATCH_PARENT_STATUS_RULE_PROJECTS when Dispatch starts again,
// where each check must pass, and with it unlisted, where each must fail.
func TestParentRuleOnLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment (fixtureenv.Live) and names each run's daemon log with t.Setenv.
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; scripts/e2e/parent-rule-on.sh starts a nats-server and sets it", liveNATSURLEnv)
	}
	checkout := liveCLICheckout(t)
	evidence := t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Dir(daemonLog)
	}
	for _, run := range []struct {
		name   string
		listed bool
	}{{"listed", true}, {"unlisted", false}} {
		t.Run(run.name, func(t *testing.T) {
			p := newParentRuleOnRun(t, natsURL, checkout, filepath.Join(evidence, run.name), run.name, run.listed)
			p.check("repair-counted-at-start", p.repairCounted)
			p.check("repaired-parent-starts-nothing", p.repairedParentStartsNothing)
			p.check("close-of-a-parent-with-an-open-child-refused", p.closeRefused)
			p.check("reopen-of-a-closed-child-reopens-its-ancestors", p.reopenReopensAncestors)
			p.check("repaired-parent-written-done-once-after-its-last-child-closes", p.doneOnceAfterLastChild)
		})
	}
}

// parentRuleOnRun is one run of the proof: the rig, the run's name, whether the project is
// listed, the run's evidence directory, the person's CLI, and the issues and readings the checks
// judge.
type parentRuleOnRun struct {
	*doneByChecksRig
	name     string
	listed   bool
	evidence string
	checkout string
	cli      cliShell
	// parent is the rig's issue, which ran to done before child was filed under it; child stays
	// open in backlog. top, middle and leaf are a tree of three closed issues no daemon runs.
	parent, child, top, middle, leaf string
	before                           parentRuleOnBefore
}

// parentRuleOnBefore is what the run read of the parent just before Dispatch started again.
type parentRuleOnBefore struct {
	record     record.Issue
	launches   int
	admissions int
	seq        int64
}

// newParentRuleOnRun makes a run's fixture. The rig walks its issue, the parent, through its merge
// and the pass of its check to done; a person files the parent's child in backlog, which Dispatch
// takes while the project is unlisted, and makes the closed tree of top, middle and leaf. Dispatch
// then stops and starts again on the same database, with the project listed where listed says so.
// The daemon runs throughout, as it does across a deploy of Dispatch.
func newParentRuleOnRun(t *testing.T, natsURL, checkout, evidence, name string, listed bool) *parentRuleOnRun {
	t.Helper()
	if err := os.MkdirAll(evidence, 0o700); err != nil {
		t.Fatal(err)
	}
	// Each run starts on a broker with no stream: the scratch Dispatch provisions the stream with
	// its own settings, which a create over the run before's would be refused.
	testnats.Empty(t, natsURL)
	t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
	r := newDoneByChecksRigWith(t, doneByChecksOptions{
		natsURL:     natsURL,
		dispatchLog: evidenceFile(t, filepath.Join(evidence, "dispatch.log")),
		issues: []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: doneByChecksVerification,
			number: doneByChecksPull, head: stepRecordsHead}},
	})
	p := &parentRuleOnRun{doneByChecksRig: r, name: name, listed: listed, evidence: evidence, checkout: checkout, parent: r.key}
	p.note("Dispatch %s, project %s, daemon at dispatch_url %s; run %s: the project's key is in DISPATCH_PARENT_STATUS_RULE_PROJECTS when Dispatch starts again: %t",
		r.dispatch.base, r.cfg.Project, r.cfg.DispatchURL, name, listed)

	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	r.mergeOf(p.parent, doneByChecksPull, doneByChecksMergeCommit)
	closesOnPassOf(r, doneByChecksCheck, doneByChecksMergeCommit)
	p.child = p.file("Retain the downstream calculator", p.parent, "backlog")
	p.top = p.file("Ship the widget catalogue", "", "")
	p.middle = p.file("Index the widget catalogue", p.top, "")
	p.leaf = p.file("Sort the widget index", p.middle, "")
	for _, key := range []string{p.leaf, p.middle, p.top} {
		r.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": record.DoneStatus}, http.StatusOK, nil)
	}
	var minted struct {
		Token string `json:"token"`
	}
	r.person(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "parent-rule-on-person", "scopes": []string{"person"}}, http.StatusCreated, &minted)
	if minted.Token == "" {
		t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	p.cli = cliShell{t: t, dir: t.TempDir(), session: "ses_parent_rule_on_person", base: r.dispatch.base, token: minted.Token}

	parent, err := p.issue(p.parent)
	if err != nil {
		t.Fatal(err)
	}
	child, err := p.issue(p.child)
	if err != nil {
		t.Fatal(err)
	}
	if parent.Status != record.DoneStatus || child.Status != "backlog" || parentRuleOnParentOf(child) != p.parent {
		t.Fatalf("fixture: want %s done with its child %s open in backlog under it, got %+v and %+v", p.parent, p.child, parent, child)
	}
	// The reader of admission lines must find the parent's own admission before Dispatch starts
	// again, or a reading of none after it says nothing.
	p.before = parentRuleOnBefore{record: r.issueRow(p.parent), launches: p.launches(), admissions: len(p.admissionLines()), seq: parent.LastSeq}
	if p.before.admissions == 0 {
		t.Fatalf("fixture: the daemon's log holds no %q line of %s from its own start, so the reader of admission lines is blind", parentRuleOnAdmissions, p.parent)
	}
	p.note("fixture: %s done at sequence %d, generation %d in %s, %d launches and %d admission lines; %s in backlog under it; %s, %s and %s done, each under the one before",
		p.parent, p.before.seq, p.before.record.Generation, p.before.record.Phase, p.before.launches, p.before.admissions, p.child, p.top, p.middle, p.leaf)

	r.dispatch.stop()
	if listed {
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
	}
	r.dispatch.start()
	return p
}

// check runs one check between its `== <run>/<name>` line and its one line of outcome. With the
// project listed the check must pass, and with it unlisted it must fail on what it judges; the
// outcome line says which happened, and a run of the wrong outcome fails the test. A check that
// could not judge (parentRuleOnUnjudged) fails in both runs, so a control never passes on a
// command Dispatch did not answer or a read that did not answer.
func (p *parentRuleOnRun) check(name string, run func() error) {
	p.t.Helper()
	full := p.name + "/" + name
	started := time.Now()
	fmt.Printf("== %s\n", full)
	err := run()
	took := int(time.Since(started).Seconds())
	var unjudged parentRuleOnUnjudged
	switch {
	case errors.As(err, &unjudged):
		fmt.Printf("FAIL %s (%ds): judged nothing: %v\n", full, took, err)
		p.t.Errorf("%s judged nothing: %v", full, err)
	case p.listed && err == nil:
		fmt.Printf("ok %s (%ds)\n", full, took)
	case p.listed:
		fmt.Printf("FAIL %s (%ds): %v\n", full, took, err)
		p.t.Errorf("%s: %v", full, err)
	case err != nil:
		fmt.Printf("ok %s (%ds): fails with the project unlisted: %v\n", full, took, err)
	default:
		fmt.Printf("FAIL %s (%ds): passes with the project unlisted\n", full, took)
		p.t.Errorf("%s passes with the project unlisted, so it cannot tell the rule on from off", full)
	}
}

// parentRuleOnUnjudged is a check's failure that says nothing of the rule: Dispatch answered no
// command of the check, or a read of Dispatch did not answer.
type parentRuleOnUnjudged struct{ error }

// repairCounted: Dispatch's log of this start names the repair with one issue reopened, the
// parent, which Dispatch shows in_progress from an event its repair wrote, with its child still in
// backlog under it; the closed tree of top, middle and leaf, which holds no open issue, is left
// closed.
func (p *parentRuleOnRun) repairCounted() error {
	started := p.dispatch.output.String()
	found := parentRuleOnRepaired.FindStringSubmatch(started)
	if found == nil {
		return fmt.Errorf("Dispatch's start log holds no line `dispatch: parent status repair finished`")
	}
	p.note("Dispatch's start log: %s", found[0])
	if found[1] != "1" || found[2] != "0" {
		return fmt.Errorf("Dispatch's repair reopened %s and failed %s, want 1 and 0", found[1], found[2])
	}
	parent, err := p.issue(p.parent)
	if err != nil {
		return err
	}
	child, err := p.issue(p.child)
	if err != nil {
		return err
	}
	if parent.Status != "in_progress" {
		return fmt.Errorf("Dispatch shows %s %s after the repair, want in_progress", p.parent, parent.Status)
	}
	if child.Status != "backlog" || parentRuleOnParentOf(child) != p.parent {
		return fmt.Errorf("the repair moved %s or its link: %+v, want backlog under %s", p.child, child, p.parent)
	}
	for _, key := range []string{p.top, p.middle, p.leaf} {
		closed, err := p.issue(key)
		if err != nil {
			return err
		}
		if closed.Status != record.DoneStatus {
			return fmt.Errorf("the repair moved %s, which holds no open issue below it, to %s", key, closed.Status)
		}
	}
	repair, err := p.repairEvent()
	if err != nil {
		return err
	}
	p.note("%s: %s event %d at sequence %d by %s/%s to %s; %s stays backlog under it; %s, %s and %s stay done",
		p.parent, repair.Type, repair.ID, repair.Seq, repair.Actor.Kind, repair.Actor.ID, repair.status(), p.child, p.top, p.middle, p.leaf)
	return nil
}

// repairedParentStartsNothing: once the daemon applied Dispatch's repair event of the parent, it
// holds the parent at the generation and phase its run ended in, reading Dispatch's in_progress,
// and in liveSettle more it logs no admission of the parent, launches no agent of it and lists it
// neither active nor waiting.
func (p *parentRuleOnRun) repairedParentStartsNothing() error {
	repair, err := p.repairEvent()
	if err != nil {
		return err
	}
	var applied bool
	testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		err := p.st.Pool().QueryRow(p.t.Context(),
			"select exists(select from processed_events where source = 'dispatch' and event_id = $1)", repair.factID()).Scan(&applied)
		return err == nil && applied
	})
	if !applied {
		return fmt.Errorf("the daemon applied no repair event %s of %s within %s", repair.factID(), p.parent, stepRecordsWait)
	}
	time.Sleep(liveSettle)
	after := p.issueRow(p.parent)
	p.note("%s after the repair event %s: generation %d in %s, Dispatch status %s at sequence %d; before it generation %d in %s",
		p.parent, repair.factID(), after.Generation, after.Phase, after.DispatchStatus, after.LastDispatchSeq, p.before.record.Generation, p.before.record.Phase)
	if after.Generation != p.before.record.Generation || after.Phase != phase.Done {
		return fmt.Errorf("the repair started %s again: generation %d in %s, want generation %d done", p.parent, after.Generation, after.Phase, p.before.record.Generation)
	}
	if after.DispatchStatus != "in_progress" || after.LastDispatchSeq < repair.Seq {
		return fmt.Errorf("the daemon reads %s %s at sequence %d, want the repair's in_progress at %d or later", p.parent, after.DispatchStatus, after.LastDispatchSeq, repair.Seq)
	}
	if lines := p.admissionLines(); len(lines) > p.before.admissions {
		return fmt.Errorf("the daemon logged an admission of %s after the repair: %v", p.parent, lines[p.before.admissions:])
	}
	if launches := p.launches(); launches != p.before.launches {
		return fmt.Errorf("the daemon launched %d agents of %s after the repair, want none", launches-p.before.launches, p.parent)
	}
	admission := p.d.state().Admission
	if slices.Contains(admission.Active, p.parent) || slices.Contains(admission.Waiting, p.parent) {
		return fmt.Errorf("the repair put %s in admission: active %v, waiting %v", p.parent, admission.Active, admission.Waiting)
	}
	p.note("in %s more: no admission line of %s, %d launches as before, and neither active nor waiting", liveSettle, p.parent, p.before.launches)
	return nil
}

// closeRefused: the person's `dispatch issue-update --status done` of the parent, with the reason
// the command requires of a close, is refused 409 PARENT_STATUS_CONFLICT naming its open child, and
// Dispatch still shows the parent in_progress.
func (p *parentRuleOnRun) closeRefused() error {
	printed, code, err := p.run("close-parent", "issue-update", "--issue", p.parent, "--status", record.DoneStatus,
		"--reason", "The widgets report their merge, so the parent is finished.")
	if err != nil {
		return err
	}
	if code == 0 {
		return fmt.Errorf("the person's close of %s was taken: %s", p.parent, printed)
	}
	if !strings.Contains(printed, "PARENT_STATUS_CONFLICT") || !strings.Contains(printed, p.child) {
		return fmt.Errorf("the person's close of %s exited %d without PARENT_STATUS_CONFLICT naming %s: %s", p.parent, code, p.child, printed)
	}
	parent, err := p.issue(p.parent)
	if err != nil {
		return err
	}
	if parent.Status != "in_progress" {
		return fmt.Errorf("Dispatch shows %s %s after the refused close, want in_progress", p.parent, parent.Status)
	}
	return nil
}

// reopenReopensAncestors: the person's `dispatch issue-update --status todo` of the closed leaf
// sets it todo and its closed middle and top in_progress, each link kept.
func (p *parentRuleOnRun) reopenReopensAncestors() error {
	printed, code, err := p.run("reopen-leaf", "issue-update", "--issue", p.leaf, "--status", "todo")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the person's reopen of %s exited %d: %s", p.leaf, code, printed)
	}
	for _, want := range []struct{ key, status, parent string }{
		{p.leaf, "todo", p.middle}, {p.middle, "in_progress", p.top}, {p.top, "in_progress", ""},
	} {
		got, err := p.issue(want.key)
		if err != nil {
			return err
		}
		parent := parentRuleOnParentOf(got)
		if got.Status != want.status || parent != want.parent {
			return fmt.Errorf("after the reopen of %s, Dispatch shows %s %s under %q, want %s under %q", p.leaf, want.key, got.Status, parent, want.status, want.parent)
		}
		p.note("%s %s under %q", want.key, got.Status, parent)
	}
	return nil
}

// doneOnceAfterLastChild: while the child is open the daemon writes no status of the parent; the
// person's `dispatch issue-update --status done` of the child, with its reason, is taken, and the
// daemon then writes the parent done, once, and holds it at the generation its run ended in.
func (p *parentRuleOnRun) doneOnceAfterLastChild() error {
	writes, err := p.daemonStatusWrites()
	if err != nil {
		return err
	}
	if len(writes) != 0 {
		return fmt.Errorf("the daemon wrote %v on %s while %s was open, want nothing", writes, p.parent, p.child)
	}
	printed, code, err := p.run("close-child", "issue-update", "--issue", p.child, "--status", record.DoneStatus,
		"--reason", "The downstream calculator is retained as it is.")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the person's close of %s exited %d: %s", p.child, code, printed)
	}
	var read error
	testwait.Holds(doneByChecksReadWait, 200*time.Millisecond, func() bool {
		writes, read = p.daemonStatusWrites()
		return read == nil && len(writes) > 0
	})
	if read != nil {
		return read
	}
	if len(writes) == 0 {
		return fmt.Errorf("the daemon wrote no status of %s within %s of %s's close", p.parent, doneByChecksReadWait, p.child)
	}
	time.Sleep(liveSettle)
	if writes, read = p.daemonStatusWrites(); read != nil {
		return read
	}
	if !slices.Equal(writes, []string{record.DoneStatus}) {
		return fmt.Errorf("the daemon's status writes of %s after %s's close are %v, want one done", p.parent, p.child, writes)
	}
	parent, err := p.issue(p.parent)
	if err != nil {
		return err
	}
	after := p.issueRow(p.parent)
	if parent.Status != record.DoneStatus || after.Phase != phase.Done || after.Generation != p.before.record.Generation {
		return fmt.Errorf("after the daemon's done: Dispatch shows %s %s, and the daemon holds generation %d in %s, want done at generation %d",
			p.parent, parent.Status, after.Generation, after.Phase, p.before.record.Generation)
	}
	p.note("the daemon wrote %s %v once %s closed; it holds generation %d done", p.parent, writes, p.child, after.Generation)
	p.keepEvents(p.parent)
	return nil
}

// run runs `dispatch <args>` as the person, keeps what it printed and its exit code in the run's
// evidence as <name>.txt, and answers them. A command that Dispatch did not answer, one that exits
// neither 0 nor 1 with a refusal code of Dispatch's, it answers as parentRuleOnUnjudged too.
func (p *parentRuleOnRun) run(name string, args ...string) (string, int, error) {
	p.t.Helper()
	out, code := p.cli.bun(nil, dispatchCLI(p.checkout), args...)
	printed := string(out.stdout) + string(out.stderr)
	p.keep(name+".txt", fmt.Sprintf("$ dispatch %s\nexit %d\n%s", strings.Join(args, " "), code, printed))
	p.note("dispatch %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(printed))
	if code != 0 && (code != 1 || !parentRuleOnDispatchCode.MatchString(printed)) {
		return printed, code, parentRuleOnUnjudged{fmt.Errorf("Dispatch answered no `dispatch %s`: exit %d: %s", strings.Join(args, " "), code, printed)}
	}
	return printed, code, nil
}

// parentRuleOnDispatchCode is the line of a refusal Dispatch answered. The CLI prints Dispatch's
// code and exits 1 for it, exits 1 too where it reached no Dispatch or its token trade failed, and
// exits 2 for a call it refused before any request (packages/envoy-client/README.md).
var parentRuleOnDispatchCode = regexp.MustCompile(`(?m)^[A-Z][A-Z0-9_]+: `)

// issue is key as Dispatch shows it to the person.
func (p *parentRuleOnRun) issue(key string) (scratchIssue, error) {
	var read scratchIssue
	if err := p.personRead("/api/v1/issues/"+key, &read); err != nil {
		return read, parentRuleOnUnjudged{fmt.Errorf("read %s: %w", key, err)}
	}
	return read, nil
}

// events is key's Dispatch event log after sequence after, oldest first, read a page at a time.
func (p *parentRuleOnRun) events(key string, after int64) ([]scratchEvent, error) {
	const page = 200
	var all []scratchEvent
	for {
		var events []scratchEvent
		if err := p.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=%d", key, after, page), &events); err != nil {
			return nil, parentRuleOnUnjudged{fmt.Errorf("read the events of %s: %w", key, err)}
		}
		all = append(all, events...)
		if len(events) < page {
			return all, nil
		}
		after = events[len(events)-1].Seq
	}
}

// repairEvent is the event of the parent after the run's last reading of it before Dispatch
// started again that Dispatch's repair wrote, reopening it to in_progress.
func (p *parentRuleOnRun) repairEvent() (scratchEvent, error) {
	events, err := p.events(p.parent, p.before.seq)
	if err != nil {
		return scratchEvent{}, err
	}
	for _, event := range events {
		if event.Actor == parentRuleOnRepairActor && event.status() == "in_progress" {
			return event, nil
		}
	}
	return scratchEvent{}, fmt.Errorf("Dispatch holds no event of %s after sequence %d by %s/%s to in_progress", p.parent, p.before.seq, parentRuleOnRepairActor.Kind, parentRuleOnRepairActor.ID)
}

// daemonStatusWrites is each status the daemon's session wrote on the parent since Dispatch
// started again, in order.
func (p *parentRuleOnRun) daemonStatusWrites() ([]string, error) {
	events, err := p.events(p.parent, p.before.seq)
	if err != nil {
		return nil, err
	}
	daemonActor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(p.parent)}
	var writes []string
	for _, event := range events {
		if event.Actor != daemonActor {
			continue
		}
		if status := parentRuleOnStatusChange(event); status != "" {
			writes = append(writes, status)
		}
	}
	return writes, nil
}

// parentRuleOnStatusChange is the status an event of an issue's log moved the issue to, "" for an
// event that moved no status.
func parentRuleOnStatusChange(event scratchEvent) string {
	switch event.Type {
	case "issue.closed":
		return event.status()
	case "issue.updated":
		var payload struct {
			Changed []string `json:"changed"`
		}
		if json.Unmarshal(event.Payload, &payload) == nil && slices.Contains(payload.Changed, "status") {
			return event.status()
		}
	}
	return ""
}

// parentRuleOnParentOf is the key of issue's parent as Dispatch shows it, "" for none.
func parentRuleOnParentOf(issue scratchIssue) string {
	if issue.Parent == nil {
		return ""
	}
	return *issue.Parent
}

// admissionLines is each line of the daemon's log that admits the parent (parentRuleOnAdmissions).
func (p *parentRuleOnRun) admissionLines() []map[string]any {
	logs := p.logs.String()
	var lines []map[string]any
	for _, admission := range parentRuleOnAdmissions {
		for _, line := range loggedMessages(p.t, logs, admission) {
			if line["issue"] == p.parent {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

// launches is how many agents of the parent the runtime spawned or resumed.
func (p *parentRuleOnRun) launches() int {
	count := 0
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range p.rt.CallsOf(method) {
			if call.Spec.Issue == p.parent {
				count++
			}
		}
	}
	return count
}

// file is a person filing an issue of the project under parent ("" for none), moved to status
// where it names one. It answers the issue's key.
func (p *parentRuleOnRun) file(title, parent, status string) string {
	p.t.Helper()
	body := map[string]string{"project": p.cfg.Project, "title": title}
	if parent != "" {
		body["parent"] = parent
	}
	var filed createdIssue
	p.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &filed)
	if status != "" {
		p.person(http.MethodPatch, "/api/v1/issues/"+filed.Key, map[string]string{"status": status}, http.StatusOK, nil)
	}
	return filed.Key
}

// keep writes content to name in the run's evidence directory.
func (p *parentRuleOnRun) keep(name, content string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.evidence, name), []byte(content), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

// keepEvents keeps key's whole Dispatch event log in the run's evidence as events-<key>.json.
func (p *parentRuleOnRun) keepEvents(key string) {
	p.t.Helper()
	events, err := p.events(key, 0)
	if err != nil {
		p.t.Fatal(err)
	}
	encoded, err := json.MarshalIndent(events, "", "  ")
	if err != nil {
		p.t.Fatal(err)
	}
	p.keep("events-"+key+".json", string(encoded))
}
