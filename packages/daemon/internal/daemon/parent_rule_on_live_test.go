//go:build e2e

// The live proof's driver of the parent-status rule switched on for a project: a scratch Dispatch
// that starts with the project in DISPATCH_PARENT_STATUS_RULE_PROJECTS repairs the closed parent
// that holds an open child, refuses a parent's close while a child is open and reopens the closed
// ancestors of a reopened child, and the whole daemon starts nothing for the repaired parent and
// writes it done once its last child closed. With another project listed instead, each check
// must give its rule-absent verdict. scripts/e2e/parent-rule-on.sh builds this driver with
// `-tags e2e` and owns the nats-server; it runs against the PostgreSQL server the caller names.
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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// parentRuleOnOtherProject is the project the control lists in place of the rig's, so the rule is on
// in both runs and the control shows it acting on no project the list does not hold.
const parentRuleOnOtherProject = "WIDE"

// TestParentRuleOnLive runs the five checks on two rigs. Each check must give the rule's verdict
// when Dispatch restarts with the rig's project listed, and its rule-absent verdict when
// Dispatch restarts with another project listed.
//
//nolint:paralleltest // it gives the process back the operator's own environment (fixtureenv.Live) and names each run's daemon log with t.Setenv.
func TestParentRuleOnLive(t *testing.T) {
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
			p.judge("repair-counted-at-start", p.repairCounted)
			p.judge("repaired-parent-starts-nothing", p.repairedParentStartsNothing)
			p.judge("close-of-a-parent-with-an-open-child-refused", p.closeRefused)
			p.judge("reopen-of-a-closed-child-reopens-its-ancestors", p.reopenReopensAncestors)
			p.judge("repaired-parent-written-done-once-after-its-last-child-closes", p.doneOnceAfterLastChild)
		})
	}
}

// The proof must see the daemon write after a full page even when the earlier page has no writes.
func TestParentRuleProofReadsDaemonWritesBeyondFirstPage(t *testing.T) {
	t.Parallel()
	const parent = "ACME-1"
	daemonActor := scratchActor{Kind: "session", ID: "legion-daemon:ACME"}
	events := make([]scratchEvent, 204)
	for i := range events {
		seq := int64(i + 1)
		events[i] = scratchEvent{ID: seq, Seq: seq, Type: "message.created"}
	}
	events[0] = scratchEvent{ID: 1, Seq: 1, Type: "issue.updated", Actor: daemonActor, Payload: json.RawMessage(`{"status":"todo","changed":["status"]}`)}
	events[201] = scratchEvent{ID: 202, Seq: 202, Type: "issue.closed", Actor: daemonActor, Payload: json.RawMessage(`{"status":"done"}`)}
	events[202] = scratchEvent{ID: 203, Seq: 203, Type: "issue.closed", Actor: scratchActor{Kind: "user", ID: "alice"}, Payload: json.RawMessage(`{"status":"done"}`)}
	events[203] = scratchEvent{ID: 204, Seq: 204, Type: "issue.updated", Actor: daemonActor, Payload: json.RawMessage(`{"status":"done","changed":["title"]}`)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/ACME-1/events" {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		after, afterErr := strconv.Atoi(query.Get("after"))
		limit, limitErr := strconv.Atoi(query.Get("limit"))
		if (query.Has("after") && afterErr != nil) || limitErr != nil || limit <= 0 || after < 0 || after > len(events) {
			http.Error(w, "invalid event page", http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(events[after:min(after+min(limit, 200), len(events))]); err != nil {
			t.Errorf("write the Dispatch events response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	p := &parentRuleOnRun{
		doneByChecksRig: &doneByChecksRig{stepRecordsRig: &stepRecordsRig{
			liveProof: liveProof{t: t},
			dispatch:  &scratchDispatch{base: server.URL},
		}},
		parent: parent, before: parentRuleOnBefore{seq: 1},
		eventClient: dispatch.New(server.URL, nil),
	}
	writes, err := p.daemonStatusWrites()
	if err != nil || !slices.Equal(writes, []string{record.DoneStatus}) {
		t.Fatalf("the proof read %v (%v), want the single daemon done on page two", writes, err)
	}
}

func TestParentRuleProofReadsRepairSummaryFieldsByName(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var issue scratchIssue
		switch r.URL.Path {
		case "/api/v1/issues/ACME-1":
			issue = scratchIssue{Key: "ACME-1", Status: record.DoneStatus}
		case "/api/v1/issues/ACME-2":
			issue = scratchIssue{Key: "ACME-2", Status: "backlog", Parent: new("ACME-1")}
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(issue); err != nil {
			t.Errorf("write the Dispatch issue response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	for _, tc := range []struct {
		name, fields string
		absent       bool
	}{
		{"reordered", "read_ms=7 failed=0 boot=second reopened=0", true},
		{"missing duration", "reopened=0 failed=0", false},
		{"malformed duration", "reopened=0 failed=0 read_ms=7ms", false},
		{"negative count", "reopened=-1 failed=0 read_ms=7", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := &syncBuffer{}
			if _, err := fmt.Fprintf(output, "level=INFO msg=\"dispatch: parent status repair finished\" %s\n", tc.fields); err != nil {
				t.Fatal(err)
			}
			p := &parentRuleOnRun{
				doneByChecksRig: &doneByChecksRig{stepRecordsRig: &stepRecordsRig{
					liveProof: liveProof{t: t},
					dispatch:  &scratchDispatch{base: server.URL, output: output},
				}},
				parent: "ACME-1", child: "ACME-2",
			}
			err := p.repairCounted()
			if tc.absent {
				var absent parentRuleOnAbsent
				if !errors.As(err, &absent) {
					t.Fatalf("reordered summary gave %v, want the rule-absent verdict", err)
				}
			} else {
				var unjudged parentRuleOnUnjudged
				if !errors.As(err, &unjudged) {
					t.Fatalf("incomplete or invalid summary gave %v, want an unjudged result", err)
				}
			}
		})
	}
}

// parentRuleOnRun is one run of the proof: the rig, the run's name, whether the rig's project is
// listed, the run's evidence directory, the person's CLI, and the issues and readings the checks
// judge.
type parentRuleOnRun struct {
	*doneByChecksRig
	name        string
	listed      bool
	evidence    string
	checkout    string
	cli         cliShell
	eventClient *dispatch.HTTPClient
	// parent is the rig's issue, which ran to done before child was filed under it; child stays
	// open in backlog. top, middle and leaf are a tree of three closed issues, and openParent an
	// issue in backlog with openChild open under it; no daemon runs any of the five.
	parent, child, top, middle, leaf, openParent, openChild string
	before                                                  parentRuleOnBefore
}

// parentRuleOnBefore is what the run read of the parent just before Dispatch started again.
type parentRuleOnBefore struct {
	record     record.Issue
	launches   int
	admissions int
	seq        int64
}

// newParentRuleOnRun makes a run's fixture. The rig walks its issue, the parent, through its merge
// and the pass of its check to done; while no project is listed, a person files the parent's child
// in backlog, makes the closed tree of top, middle and leaf and the open parent with its open
// child, and makes a second project. Dispatch then stops and starts again on the same database,
// listing the rig's project where listed says so and the second project otherwise. The daemon runs
// throughout, as it does across a deploy of Dispatch.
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
	listedProject := parentRuleOnOtherProject
	if listed {
		listedProject = r.cfg.Project
	}
	p := &parentRuleOnRun{doneByChecksRig: r, name: name, listed: listed, evidence: evidence, checkout: checkout, parent: r.key}
	p.note("Dispatch %s, project %s, daemon at dispatch_url %s; run %s: Dispatch starts again with DISPATCH_PARENT_STATUS_RULE_PROJECTS=%s",
		r.dispatch.base, r.cfg.Project, r.cfg.DispatchURL, name, listedProject)

	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	r.mergeOf(p.parent, doneByChecksPull, doneByChecksMergeCommit)
	closesOnPassOf(r, doneByChecksCheck, doneByChecksMergeCommit)
	p.child = fileParentStatusChild(r, p.parent, "Retain the downstream calculator", "backlog")
	p.top = p.fileRoot("Ship the widget catalogue", "backlog")
	p.middle = fileParentStatusChild(r, p.top, "Index the widget catalogue", "backlog")
	p.leaf = fileParentStatusChild(r, p.middle, "Sort the widget index", "backlog")
	for _, key := range []string{p.leaf, p.middle, p.top} {
		r.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": record.DoneStatus}, http.StatusOK, nil)
	}
	p.openParent = p.fileRoot("Catalogue the widget sizes", "backlog")
	p.openChild = fileParentStatusChild(r, p.openParent, "Measure the widget sizes", "backlog")
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": parentRuleOnOtherProject, "name": "Another project"}, http.StatusCreated, nil)
	var minted struct {
		Token string `json:"token"`
	}
	r.person(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "parent-rule-on-person", "scopes": []string{"person"}}, http.StatusCreated, &minted)
	if minted.Token == "" {
		t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	p.cli = cliShell{t: t, dir: t.TempDir(), session: "ses_parent_rule_on_person", base: r.dispatch.base, token: minted.Token}
	p.eventClient = dispatch.New(r.dispatch.base, dispatch.BearerTransport(p.cli.token, nil))

	parent, err := p.dispatchIssue(p.parent)
	if err != nil {
		t.Fatal(err)
	}
	child, err := p.dispatchIssue(p.child)
	if err != nil {
		t.Fatal(err)
	}
	if parent.Status != record.DoneStatus || child.Status != "backlog" || liveString(child.Parent) != p.parent {
		t.Fatalf("fixture: want %s done with its child %s open in backlog under it, got %+v and %+v", p.parent, p.child, parent, child)
	}
	// Both readers must find evidence from the parent's own walk before trusting a reading
	// of none after Dispatch starts again.
	p.before = parentRuleOnBefore{record: r.issueRow(p.parent), launches: len(r.issueLaunches(p.parent)),
		admissions: len(issueAdmissionLines(t, r.logs.String(), p.parent)), seq: parent.LastSeq}
	if p.before.launches == 0 {
		t.Fatalf("fixture: the runtime recorded no launch of %s from its own walk, so the launch reader is blind", p.parent)
	}
	if p.before.admissions == 0 {
		t.Fatalf("fixture: the daemon's log holds no %q line of %s from its own start, so the reader of admission lines is blind", issueAdmissionMessages, p.parent)
	}
	p.note("fixture: %s done at sequence %d, generation %d in %s, %d launches and %d admission lines; %s in backlog under it; %s, %s and %s done, each under the one before; %s in backlog with %s in backlog under it",
		p.parent, p.before.seq, p.before.record.Generation, p.before.record.Phase, p.before.launches, p.before.admissions, p.child, p.top, p.middle, p.leaf, p.openParent, p.openChild)

	r.dispatch.stop()
	r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+listedProject)
	r.dispatch.start()
	return p
}

// judge runs one check between its `== <run>/<name>` line and its one line of outcome. Each check
// names two verdicts: nil, the rule's, and parentRuleOnAbsent, the rule's absence from the rig's
// project. With the rig's project listed the check must answer nil, and with another project
// listed it must answer parentRuleOnAbsent; any other answer fails the test in both runs, so a
// control passes only on the reading the check names for it, never on a step that did not happen
// (parentRuleOnUnjudged) or on another fault.
func (p *parentRuleOnRun) judge(name string, run func() error) {
	p.t.Helper()
	full := p.name + "/" + name
	started := time.Now()
	fmt.Printf("== %s\n", full)
	err := run()
	took := int(time.Since(started).Seconds())
	var absent parentRuleOnAbsent
	var unjudged parentRuleOnUnjudged
	switch {
	case p.listed && err == nil:
		fmt.Printf("ok %s (%ds)\n", full, took)
	case !p.listed && errors.As(err, &absent):
		fmt.Printf("ok %s (%ds): the rule's absence: %v\n", full, took, err)
	case errors.As(err, &unjudged):
		fmt.Printf("FAIL %s (%ds): judged nothing: %v\n", full, took, err)
		p.t.Errorf("%s judged nothing: %v", full, err)
	case !p.listed && err == nil:
		fmt.Printf("FAIL %s (%ds): passes with another project listed\n", full, took)
		p.t.Errorf("%s passes with another project listed, so it cannot tell the rule on in the rig's project from on elsewhere", full)
	case !p.listed:
		fmt.Printf("FAIL %s (%ds): fails, but not on the rule's absence: %v\n", full, took, err)
		p.t.Errorf("%s fails with another project listed, but not on the rule's absence: %v", full, err)
	default:
		fmt.Printf("FAIL %s (%ds): %v\n", full, took, err)
		p.t.Errorf("%s: %v", full, err)
	}
}

// parentRuleOnAbsent is a check's reading of the rule's absence from the rig's project, the
// verdict the unlisted run requires.
type parentRuleOnAbsent struct{ error }

// parentRuleOnUnjudged is a check's failure that says nothing of the rule: a step the check needs
// did not happen, such as a command Dispatch's request log does not hold once, or a read of
// Dispatch that did not answer.
type parentRuleOnUnjudged struct{ error }

// repairCounted: Dispatch's log of this start names the repair with one issue reopened, the
// parent, which Dispatch shows in_progress from an event its repair wrote, with its child still in
// backlog under it; the closed tree of top, middle and leaf, which holds no open issue, is left
// closed. Absent: the line reads reopened=0 failed=0, and Dispatch shows the parent done with its
// child in backlog under it.
func (p *parentRuleOnRun) repairCounted() error {
	var summary string
	for line := range strings.Lines(p.dispatch.output.String()) {
		if textLogValue(line, "msg") == "dispatch: parent status repair finished" {
			summary = line
			break
		}
	}
	if summary == "" {
		return parentRuleOnUnjudged{errors.New("Dispatch's second start logged no repair summary, though the rule is on in both runs")}
	}
	reopened, reopenErr := strconv.ParseUint(textLogValue(summary, "reopened"), 10, 64)
	failed, failErr := strconv.ParseUint(textLogValue(summary, "failed"), 10, 64)
	readMS, readErr := strconv.ParseUint(textLogValue(summary, "read_ms"), 10, 64)
	if reopenErr != nil || failErr != nil || readErr != nil {
		return parentRuleOnUnjudged{fmt.Errorf("Dispatch's repair summary needs nonnegative integers for reopened, failed and read_ms: %s", strings.TrimSpace(summary))}
	}
	p.note("Dispatch's start log: reopened=%d failed=%d read_ms=%d", reopened, failed, readMS)
	parent, err := p.dispatchIssue(p.parent)
	if err != nil {
		return err
	}
	child, err := p.dispatchIssue(p.child)
	if err != nil {
		return err
	}
	childStays := child.Status == "backlog" && liveString(child.Parent) == p.parent
	if reopened == 0 && failed == 0 && parent.Status == record.DoneStatus && childStays {
		return parentRuleOnAbsent{fmt.Errorf("Dispatch's repair reopened 0, and shows %s done with %s in backlog under it", p.parent, p.child)}
	}
	if reopened != 1 || failed != 0 {
		return fmt.Errorf("Dispatch's repair reopened %d and failed %d, want 1 and 0", reopened, failed)
	}
	if parent.Status != "in_progress" {
		return fmt.Errorf("Dispatch shows %s %s after the repair, want in_progress", p.parent, parent.Status)
	}
	if !childStays {
		return fmt.Errorf("the repair moved %s or its link: %+v, want backlog under %s", p.child, child, p.parent)
	}
	for _, key := range []string{p.top, p.middle, p.leaf} {
		closed, err := p.dispatchIssue(key)
		if err != nil {
			return err
		}
		if closed.Status != record.DoneStatus {
			return fmt.Errorf("the repair moved %s, which holds no open issue below it, to %s", key, closed.Status)
		}
	}
	repair, repaired, err := p.repairEvent()
	if err != nil {
		return err
	}
	if !repaired {
		return fmt.Errorf("Dispatch holds no event of %s after sequence %d by %s/%s to in_progress", p.parent, p.before.seq, parentStatusRepairActor.Kind, parentStatusRepairActor.ID)
	}
	p.note("%s: %s event %d at sequence %d by %s/%s to %s; %s stays backlog under it; %s, %s and %s stay done",
		p.parent, repair.Type, repair.ID, repair.Seq, repair.Actor.Kind, repair.Actor.ID, repair.status(), p.child, p.top, p.middle, p.leaf)
	return nil
}

// repairedParentStartsNothing: once the daemon applied Dispatch's repair event of the parent, it
// holds the parent at the generation and phase its run ended in, reading Dispatch's in_progress,
// and in liveSettle more it logs no admission of the parent, launches no agent of it and lists it
// neither active nor waiting. Absent: Dispatch holds no repair event of the parent, and shows it
// done.
func (p *parentRuleOnRun) repairedParentStartsNothing() error {
	repair, found, err := p.repairEvent()
	if err != nil {
		return err
	}
	if !found {
		parent, err := p.dispatchIssue(p.parent)
		if err != nil {
			return err
		}
		if parent.Status == record.DoneStatus {
			return parentRuleOnAbsent{fmt.Errorf("Dispatch holds no repair event of %s after sequence %d, and shows it done", p.parent, p.before.seq)}
		}
		return fmt.Errorf("Dispatch holds no repair event of %s after sequence %d, and shows it %s", p.parent, p.before.seq, parent.Status)
	}
	if err := p.waitDispatchApplied(p.parent, repair); err != nil {
		return err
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
	if lines := issueAdmissionLines(p.t, p.logs.String(), p.parent); len(lines) > p.before.admissions {
		return fmt.Errorf("the daemon logged an admission of %s after the repair: %v", p.parent, lines[p.before.admissions:])
	}
	if launches := len(p.issueLaunches(p.parent)); launches != p.before.launches {
		return fmt.Errorf("the daemon launched %d agents of %s after the repair, want none", launches-p.before.launches, p.parent)
	}
	admission := p.d.state().Admission
	if slices.Contains(admission.Active, p.parent) || slices.Contains(admission.Waiting, p.parent) {
		return fmt.Errorf("the repair put %s in admission: active %v, waiting %v", p.parent, admission.Active, admission.Waiting)
	}
	p.note("in %s more: no admission line of %s, %d launches as before, and neither active nor waiting", liveSettle, p.parent, p.before.launches)
	return nil
}

// closeRefused: the person's `dispatch issue-update --status done` of the open parent, with the
// reason the command requires of a close, is refused 409 PARENT_STATUS_CONFLICT naming its open
// child, and Dispatch still shows the parent in backlog. Absent: the close is taken: the command
// exits 0, Dispatch answers 200 and shows the parent done.
func (p *parentRuleOnRun) closeRefused() error {
	printed, code, request, err := p.personWrite("close-open-parent", p.openParent, "--status", record.DoneStatus,
		"--reason", "The widget sizes are catalogued, so the parent is finished.")
	if err != nil {
		return err
	}
	parent, err := p.dispatchIssue(p.openParent)
	if err != nil {
		return err
	}
	switch {
	case code == 1 && request.status == http.StatusConflict && strings.Contains(printed, "PARENT_STATUS_CONFLICT") &&
		strings.Contains(printed, p.openChild) && parent.Status == "backlog":
		p.note("Dispatch answered %s, and shows %s backlog", request, p.openParent)
		return nil
	case code == 0 && request.status == http.StatusOK && parent.Status == record.DoneStatus:
		return parentRuleOnAbsent{fmt.Errorf("the person's close of %s was taken while %s was open: Dispatch answered %s and shows it done", p.openParent, p.openChild, request)}
	default:
		return fmt.Errorf("the person's close of %s exited %d, Dispatch answered %s and shows it %s: %s", p.openParent, code, request, parent.Status, printed)
	}
}

// reopenReopensAncestors: the person's `dispatch issue-update --status todo` of the closed leaf
// sets it todo and its closed middle and top in_progress, each link kept. Absent: the leaf is todo
// and its middle and top stay done, each link kept.
func (p *parentRuleOnRun) reopenReopensAncestors() error {
	printed, code, request, err := p.personWrite("reopen-leaf", p.leaf, "--status", "todo")
	if err != nil {
		return err
	}
	if code != 0 || request.status != http.StatusOK {
		return parentRuleOnUnjudged{fmt.Errorf("the person's reopen of %s exited %d and Dispatch answered %s: %s", p.leaf, code, request, printed)}
	}
	read := map[string]string{}
	for _, issue := range []struct{ key, parent string }{{p.leaf, p.middle}, {p.middle, p.top}, {p.top, ""}} {
		got, err := p.dispatchIssue(issue.key)
		if err != nil {
			return err
		}
		if parent := liveString(got.Parent); parent != issue.parent {
			return fmt.Errorf("after the reopen of %s, Dispatch shows %s under %q, want under %q", p.leaf, issue.key, parent, issue.parent)
		}
		read[issue.key] = got.Status
	}
	p.note("after the reopen: %s %s, %s %s, %s %s, each link kept", p.leaf, read[p.leaf], p.middle, read[p.middle], p.top, read[p.top])
	switch {
	case read[p.leaf] == "todo" && read[p.middle] == "in_progress" && read[p.top] == "in_progress":
		return nil
	case read[p.leaf] == "todo" && read[p.middle] == record.DoneStatus && read[p.top] == record.DoneStatus:
		return parentRuleOnAbsent{fmt.Errorf("after the reopen of %s, Dispatch shows %s and %s still done", p.leaf, p.middle, p.top)}
	default:
		return fmt.Errorf("after the reopen of %s, Dispatch shows %v, want %s todo and %s and %s in_progress", p.leaf, read, p.leaf, p.middle, p.top)
	}
}

// doneOnceAfterLastChild judges the daemon's status writes of the parent after it applies the
// child's close. The listed run expects no request while the child is open, then one request
// answered 200 and one stored done at the same generation. The unlisted run expects an already
// done parent and no request or stored status. The request log also counts refused writes.
func (p *parentRuleOnRun) doneOnceAfterLastChild() error {
	before, err := p.dispatchIssue(p.parent)
	if err != nil {
		return err
	}
	writes, err := p.daemonStatusWrites()
	if err != nil {
		return err
	}
	if requests := p.daemonStatusRequests(); len(requests) != 0 || len(writes) != 0 {
		return fmt.Errorf("while %s was open, the daemon asked %v of %s and Dispatch stored %v, want nothing", p.child, requests, p.parent, writes)
	}
	child, err := p.dispatchIssue(p.child)
	if err != nil {
		return err
	}
	printed, code, request, err := p.personWrite("close-child", p.child, "--status", record.DoneStatus,
		"--reason", "The downstream calculator is retained as it is.")
	if err != nil {
		return err
	}
	if code != 0 || request.status != http.StatusOK {
		return parentRuleOnUnjudged{fmt.Errorf("the person's close of %s exited %d and Dispatch answered %s: %s", p.child, code, request, printed)}
	}
	events, err := p.events(p.child, child.LastSeq)
	if err != nil {
		return err
	}
	closed := slices.IndexFunc(events, func(event scratchEvent) bool {
		return event.Type == "issue.closed" && event.status() == record.DoneStatus
	})
	if closed == -1 {
		return parentRuleOnUnjudged{fmt.Errorf("Dispatch holds no done event of %s after sequence %d", p.child, child.LastSeq)}
	}
	closeEvent := events[closed]
	if err := p.waitDispatchApplied(p.child, closeEvent); err != nil {
		return err
	}
	if before.Status == "in_progress" {
		testwait.Holds(doneByChecksReadWait, 200*time.Millisecond, func() bool { return len(p.daemonStatusRequests()) > 0 })
	}
	time.Sleep(liveSettle)
	requests := p.daemonStatusRequests()
	if writes, err = p.daemonStatusWrites(); err != nil {
		return err
	}
	parent, err := p.dispatchIssue(p.parent)
	if err != nil {
		return err
	}
	after := p.issueRow(p.parent)
	switch {
	case before.Status == "in_progress" && parent.Status == record.DoneStatus &&
		len(requests) == 1 && requests[0].status == http.StatusOK && slices.Equal(writes, []string{record.DoneStatus}) &&
		after.Phase == phase.Done && after.Generation == p.before.record.Generation:
		p.note("the daemon asked %v of %s after applying %s's close, and Dispatch stored %v; it holds generation %d done", requests, p.parent, p.child, writes, after.Generation)
		p.keepEvents(p.parent)
		return nil
	case before.Status == record.DoneStatus && parent.Status == record.DoneStatus && len(requests) == 0 && len(writes) == 0:
		return parentRuleOnAbsent{fmt.Errorf("%s stayed done: %s after applying %s's close, the daemon asked for no status of it and Dispatch stored none",
			p.parent, liveSettle, p.child)}
	default:
		return fmt.Errorf("after the daemon applied %s's close, %s went from %s to %s, with daemon requests %v, stored statuses %v, and generation %d in %s (generation before restart %d)",
			p.child, p.parent, before.Status, parent.Status, requests, writes, after.Generation, after.Phase, p.before.record.Generation)
	}
}

// personWrite runs `dispatch issue-update --issue <key> <args>` as the person, keeps what it
// printed and its exit code in the run's evidence as <name>.txt, and answers them with the one
// request the command sent that can write key's status, as Dispatch's request log names it. A
// command whose request the log does not hold once judged nothing: the CLI refuses some calls
// itself, before any request, with a code of Dispatch's form. Dispatch logs a request once it has
// answered it, so the read waits up to liveSettle for the line.
func (p *parentRuleOnRun) personWrite(name, key string, args ...string) (string, int, statusRequest, error) {
	p.t.Helper()
	args = append([]string{"issue-update", "--issue", key}, args...)
	out, code := p.cli.bun(nil, dispatchCLI(p.checkout), args...)
	printed := string(out.stdout) + string(out.stderr)
	p.keep(name+".txt", fmt.Sprintf("$ dispatch %s\nexit %d\n%s", strings.Join(args, " "), code, printed))
	p.note("dispatch %s: exit %d: %s", strings.Join(args, " "), code, strings.TrimSpace(printed))
	var requests []statusRequest
	testwait.Holds(liveSettle, 50*time.Millisecond, func() bool {
		requests = p.statusRequests(p.cli.session, key)
		return len(requests) > 0
	})
	if len(requests) != 1 {
		return printed, code, statusRequest{}, parentRuleOnUnjudged{fmt.Errorf("Dispatch's request log holds %v of the person's requests that can write %s's status, want the one `dispatch %s` sent; it printed: %s",
			requests, key, strings.Join(args, " "), printed)}
	}
	return printed, code, requests[0], nil
}

// dispatchIssue is key as Dispatch shows it to the person.
func (p *parentRuleOnRun) dispatchIssue(key string) (scratchIssue, error) {
	var read scratchIssue
	if err := p.personRead("/api/v1/issues/"+key, &read); err != nil {
		return read, parentRuleOnUnjudged{fmt.Errorf("read %s: %w", key, err)}
	}
	return read, nil
}

// events is key's Dispatch event log after sequence after, oldest first.
func (p *parentRuleOnRun) events(key string, after int64) ([]scratchEvent, error) {
	raw, err := p.eventClient.EventsAfter(p.t.Context(), key, after)
	if err != nil {
		return nil, parentRuleOnUnjudged{fmt.Errorf("read the events of %s after %d: %w", key, after, err)}
	}
	events := make([]scratchEvent, len(raw))
	for i, event := range raw {
		if err := json.Unmarshal(event, &events[i]); err != nil {
			return nil, parentRuleOnUnjudged{fmt.Errorf("decode event %d of %s after %d: %w", i+1, key, after, err)}
		}
	}
	return events, nil
}

// repairEvent is the event of the parent after the run's last reading of it before Dispatch
// started again that Dispatch's repair wrote, reopening it to in_progress, and whether there is
// one.
func (p *parentRuleOnRun) repairEvent() (scratchEvent, bool, error) {
	events, err := p.events(p.parent, p.before.seq)
	if err != nil {
		return scratchEvent{}, false, err
	}
	for _, event := range events {
		if event.Actor == parentStatusRepairActor && event.status() == "in_progress" {
			return event, true, nil
		}
	}
	return scratchEvent{}, false, nil
}

// waitDispatchApplied anchors negative observations to the daemon's application of a specific
// Dispatch event, rather than to Dispatch's write of it.
func (p *parentRuleOnRun) waitDispatchApplied(key string, event scratchEvent) error {
	id := event.factID()
	bound := testwait.Bounded(p.t, stepRecordsWait, testwait.Margin)
	if !testwait.Holds(bound, 100*time.Millisecond, func() bool {
		// Holds checks once more after its polling deadline. Keep that query live too.
		ctx, cancel := context.WithTimeout(p.t.Context(), 2*time.Second)
		defer cancel()
		var applied bool
		err := p.st.Pool().QueryRow(ctx,
			"select exists(select from processed_events where source = 'dispatch' and event_id = $1)", id).Scan(&applied)
		return err == nil && applied
	}) {
		return parentRuleOnUnjudged{fmt.Errorf("the daemon did not apply %s %s of %s within %s", event.Type, id, key, bound)}
	}
	p.note("the daemon applied %s %s of %s at sequence %d (processed_events)", event.Type, id, key, event.Seq)
	return nil
}

// daemonStatusWrites is each status Dispatch stored on the parent from the daemon's session since
// Dispatch started again, in order.
func (p *parentRuleOnRun) daemonStatusWrites() ([]string, error) {
	events, err := p.events(p.parent, p.before.seq)
	if err != nil {
		return nil, err
	}
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(p.parent)}
	var writes []string
	for _, event := range events {
		if event.Actor != actor {
			continue
		}
		if status := treeStatusChange(doneByChecksEvent{Type: event.Type, Payload: event.Payload}); status != "" {
			writes = append(writes, status)
		}
	}
	return writes, nil
}

// statusRequest is one request Dispatch's request log names: its method, its path and Dispatch's
// answer.
type statusRequest struct {
	method, path string
	status       int
}

// String is the request as the log shows it.
func (r statusRequest) String() string {
	return fmt.Sprintf("%s %s %d", r.method, r.path, r.status)
}

// statusRequests is each request of caller that can write key's status, as the request log of
// Dispatch's second start names it, in order.
func (p *parentRuleOnRun) statusRequests(caller, key string) []statusRequest {
	writers := []string{
		"PATCH /api/v1/issues/" + key,
		"PATCH /api/v2/issues/" + key,
		"POST /api/v1/issues/" + key + "/status-change",
		"POST /api/v1/issues/" + key + "/status-writes",
		"POST /api/v2/issues/" + key + "/status-writes",
	}
	var requests []statusRequest
	for line := range strings.Lines(p.dispatch.output.String()) {
		if textLogValue(line, "msg") != "dispatch: request" || textLogValue(line, "caller") != caller {
			continue
		}
		method, path := textLogValue(line, "method"), textLogValue(line, "path")
		if !slices.Contains(writers, method+" "+path) {
			continue
		}
		status, err := strconv.Atoi(textLogValue(line, "status"))
		if err != nil {
			p.t.Fatalf("Dispatch's request log names no status of %s %s: %q", method, path, line)
		}
		requests = append(requests, statusRequest{method: method, path: path, status: status})
	}
	return requests
}

// daemonStatusRequests is each request of the daemon's session that can write the parent's status
// (statusRequests).
func (p *parentRuleOnRun) daemonStatusRequests() []statusRequest {
	return p.statusRequests(dispatch.DaemonSession(p.parent), p.parent)
}

// fileRoot is a person filing an issue of the project with no parent, moved to status. It answers
// the issue's key.
func (p *parentRuleOnRun) fileRoot(title, status string) string {
	p.t.Helper()
	var filed createdIssue
	p.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": p.cfg.Project, "title": title}, http.StatusCreated, &filed)
	p.person(http.MethodPatch, "/api/v1/issues/"+filed.Key, map[string]string{"status": status}, http.StatusOK, nil)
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
