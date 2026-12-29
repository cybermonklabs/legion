//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const statesCIFromEventsGroup = "ci-from-events"

var statesCIFromEventsRows = []string{"failure-from-lane", "late-suite", "no-evidence", "status-from-app-hook", "repaired-through-lane", "two-workflows"}

var statesCIFromEventsIssues = []statesIssueSpec{
	{row: "failure-from-lane", title: "A failed run fed through the CI lane reads failed in every reader"},
	{row: "late-suite", title: "A suite that arrives after its run marks the head's states owed"},
	{row: "no-evidence", title: "A head no CI event reached reads unread and nothing reads it from GitHub"},
	{row: "no-evidence", title: "A different head proves receipt recovery ran while the quiet head stayed unread"},
	{row: "status-from-app-hook", title: "A commit status reaches the record only from the App's webhook"},
	{row: "repaired-through-lane", title: "A run's end the repair reads reaches every reader through the lane"},
	{row: "two-workflows", title: "One check name in two workflows reads ambiguous, never the newer pass"},
}

func init() {
	registerStatesCase(statesCase{
		Name: statesCIFromEventsGroup, Order: 11, Repo: liveRepo,
		Issues: statesCIFromEventsIssues, Run: (*statesProof).ciFromEvents,
	})
}

const statesWindowAppID = 5341305

const statesFailedTitle = "2 tests failed"

const statesExtraWorkflowPath = ".github/workflows/extra.yaml"

const statesNotificationStream = "ENVOY_NOTIFICATIONS"

type statesCIIntake struct{ stream, durable string }

var statesCopyIntake = statesCIIntake{cievidence.CopiesStream, cievidence.CopiesDurable}

var statesCIIntakes = []statesCIIntake{
	statesCopyIntake,
	{cievidence.ReceiptsStream, cievidence.ReceiptsDurable},
	{statesNotificationStream, cievidence.NotificationsDurable},
}

type ciEventsRows struct {
	*statesProof
	lane         *statesCILane
	daemonClient *dispatch.HTTPClient
}

func (r *statesProof) ciFromEvents() {
	started := time.Now()
	fmt.Printf("== %s\n", statesCIFromEventsGroup)
	statesRunIDs = max(statesRunIDs, int64(r.issues["failure-from-lane"][0].number)*100)
	g := &ciEventsRows{
		statesProof:  r,
		lane:         watchCILane(r),
		daemonClient: dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil)),
	}
	failed := len(r.failed)
	rows := map[string]func(){
		"failure-from-lane":     g.failureFromLane,
		"late-suite":            g.lateSuite,
		"no-evidence":           g.noEvidence,
		"status-from-app-hook":  g.statusFromAppHook,
		"repaired-through-lane": g.repairedThroughLane,
		"two-workflows":         g.twoWorkflows,
	}
	for _, name := range statesCIFromEventsRows {
		r.row(name, rows[name])
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesCIFromEventsGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesCIFromEventsGroup, int(time.Since(started).Seconds()))
}

func withOutput(hook map[string]any, title string) map[string]any {
	hook["check_run"].(map[string]any)["output"] = map[string]any{"title": title, "summary": nil}
	return hook
}

func runPage(head string, run statesRun) string {
	page, _ := statesRunObject(head, run)["html_url"].(string)
	return page
}

func (g *ciEventsRows) failureFromLane() {
	issue := g.issues["failure-from-lane"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	g.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	run := nextRun("completed", "failure", time.Now().Add(-time.Minute))
	g.github.holds(head, run)
	delivered := time.Now()
	g.listener.post("check_run", withOutput(checkRunHook("completed", pull, head, run), statesFailedTitle))
	g.completeSuite(pull, head, run)
	g.note("posted acme-unit's terminal failure at %.12s (check run %d, output title %q), its workflow run %d and its suite %d to the listener",
		head, run.id, statesFailedTitle, run.workflowRunID(), run.suiteID())
	no := g.requireState(issue, head, delivered, "the failure's delivery", "no-from-lane", "no", "fail", "failure")
	g.requireNeverYes(issue, head, from, "no-from-lane")
	g.requireCopies(head, delivered, "copies-on-lane", "check_run", "workflow_run", "check_suite")
	g.requireLaneOnly(head, from, no)

	reads := g.reads(issue, "routes-read-fail")
	g.requireReads(reads, head, "routes-read-fail", ciEventsWant{
		state: "fail", ciCase: "failure", result: "ci-run:" + strconv.FormatInt(run.id, 10),
		detail: []string{fmt.Sprintf("CI run %s concluded failure at %s", statesCIJob, head)},
		answer: "no", reason: "fail",
	})
	g.requireDerived(reads, head, run, "fail", "conclusion: failure\n"+statesFailedTitle+"\n"+runPage(head, run), "routes-read-fail")
	g.daemonHoldsState(issue, no)
	g.noSettlerRequests(from)
}

func (r *statesProof) ciApplied(assertion string, intakes ...statesCIIntake) {
	r.t.Helper()
	var held []string
	if !testwait.Holds(statesWait, 100*time.Millisecond, func() bool {
		held = nil
		for _, intake := range intakes {
			info, err := r.bus.js.ConsumerInfo(intake.stream, intake.durable)
			switch {
			case err != nil:
				held = append(held, fmt.Sprintf("%s on %s: %v", intake.durable, intake.stream, err))
			case info.NumPending > 0 || info.NumAckPending > 0:
				held = append(held, fmt.Sprintf("%s on %s: %d pending, %d unacknowledged", intake.durable, intake.stream, info.NumPending, info.NumAckPending))
			}
		}
		return len(held) == 0
	}) {
		r.fail(assertion, "Dispatch's CI intake did not drain within %s: %s", statesWait, strings.Join(held, "; "))
	}
}

func (g *ciEventsRows) marksTaken(issue *statesIssue, assertion string) {
	g.t.Helper()
	var marks int
	var readErr error
	if !testwait.Holds(statesWait, 100*time.Millisecond, func() bool {
		readErr = g.dispatchDB.QueryRow(context.Background(), `select count(*) from check_states_owed where issue_key = $1`, issue.key).Scan(&marks)
		return readErr == nil && marks == 0
	}) {
		g.fail(assertion, "check_states_owed still holds %d marks of %s after %s (last read: %v)", marks, issue.key, statesWait, readErr)
	}
}

func (g *ciEventsRows) lateSuite() {
	issue := g.issues["late-suite"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	g.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	run := nextRun("completed", "success", time.Now().Add(-time.Minute))
	g.github.holds(head, run)
	runPosted := time.Now()
	g.listener.post("check_run", checkRunHook("completed", pull, head, run))
	g.ciApplied("unread-without-suite", statesCIIntakes...)
	g.marksTaken(issue, "unread-without-suite")
	g.note("posted acme-unit's terminal success at %.12s (check run %d) alone; Dispatch's CI intake applied it and the settler took every mark of %s", head, run.id, issue.key)
	g.requireReads(g.reads(issue, "unread-without-suite"), head, "unread-without-suite", ciEventsWant{
		state: "unread", ciCase: "read_failed", detail: []string{fmt.Sprintf("check suite %d", run.suiteID())},
		answer: "unknown", reason: "read_failed",
	})
	if state, reason, ciCase, held := g.publishedState(issue.key, "k3", head); !held || state == "yes" {
		g.fail("unread-without-suite", "Dispatch's check_states holds k3 at %.12s as %q (%s/%s, held %t) while the record lacks its run's suite", head, state, reason, ciCase, held)
	}
	if reads := g.feedingReads(head, from); len(reads) > 0 {
		g.fail("unread-without-suite", "UNKNOWN: %.12s was read from GitHub before its suite's delivery, so the row cannot show what the delivery marks: %s", head, requestLines(reads))
	}

	listenerDown := false
	defer func() {
		if listenerDown {
			g.listener.start()
		}
	}()
	suitePosted := time.Now()
	g.completeSuite(pull, head, run)
	g.listener.kill()
	listenerDown = true
	g.note("posted the workflow run %d and the suite %d of check run %d, then killed the listener before its summary loop could settle #%d", run.workflowRunID(), run.suiteID(), run.id, pull.number)
	yes := g.requireState(issue, head, suitePosted, "the suite's delivery", "yes-from-suite-fact", "yes", "", "success")
	if settled := g.bus.settlementsOf(pull.number, runPosted); len(settled) > 0 {
		g.fail("no-listener-settlement", "UNKNOWN: the listener published %d settlements of #%d after the run's delivery, so a mark of the delivery intake may have settled the head", len(settled), pull.number)
	}
	g.requireLaneOrRepairOnly(head, from, yes)
	g.requireCopies(head, suitePosted, "copies-on-lane", "workflow_run", "check_suite")
	reads := g.reads(issue, "routes-read-pass")
	g.requireReads(reads, head, "routes-read-pass", ciEventsWant{
		state: "pass", ciCase: "success", result: "ci-run:" + strconv.FormatInt(run.id, 10), answer: "yes",
	})
	g.requireDerived(reads, head, run, "pass", "conclusion: success\n"+runPage(head, run), "routes-read-pass")
	g.listener.start()
	listenerDown = false
	g.note("started the listener again")
	g.daemonHoldsState(issue, yes)
	g.noSettlerRequests(from)
}

func (g *ciEventsRows) noEvidence() {
	issue := g.issues["no-evidence"][0]
	from := time.Now()
	head := issue.head("opened")
	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	g.github.holds(head, success)
	opened := time.Now()
	pull := g.open(issue, head, opened)
	g.note("opened #%d at %.12s; GitHub holds acme-unit's terminal success there (check run %d), its suite and its workflow run, and no webhook of them reaches the listener",
		pull.number, head, success.id)
	unread := g.requireState(issue, head, from, "the opened delivery", "unread-not-absent", "unknown", "read_failed", "read_failed")

	witness := g.issues["no-evidence"][1]
	witnessHead := witness.head("opened")
	terminal := nextRun("completed", "success", time.Now().Add(-time.Minute))
	witnessPull := g.open(witness, witnessHead, time.Now())
	g.github.holds(witnessHead, terminal)
	g.completeSuite(witnessPull, witnessHead, terminal)
	lost := g.loseTerminalCopy(witnessPull, witnessHead, terminal)
	g.awaitReceiptRepair(witnessHead, terminal, lost, "quiet-head-receipt-witness")
	g.requireState(witness, witnessHead, lost.from, "receipt recovery", "quiet-head-witness-yes", "yes", "", "success")
	g.requireReads(g.reads(issue, "routes-read-unread"), head, "routes-read-unread", ciEventsWant{
		state: "unread", ciCase: "read_failed", detail: []string{"no row of the head"}, answer: "unknown", reason: "read_failed",
	})
	if reads := g.github.readsOf(head, from); len(reads) > 0 {
		g.fail("no-read-of-head", "the stand-in of GitHub was asked for %.12s, which no CI event reached: %s", head, requestLines(reads))
	}
	for _, kind := range []string{"check_suite", "receipt", "repair"} {
		if len(g.lane.of(kind, witnessHead, from)) == 0 {
			g.fail("no-read-of-head", "UNKNOWN: the CI lane recorded no %s of the witness head %.12s, so its silence about %.12s shows nothing: %s",
				kind, witnessHead, head, copyLines(g.lane.naming(witnessHead, from)))
		}
	}
	if copies := g.lane.naming(head, from); len(copies) > 0 {
		g.fail("no-read-of-head", "the CI lane carried messages naming %.12s: %s", head, copyLines(copies))
	}
	g.requireNeverYes(issue, head, from, "no-read-of-head")
	g.note("read back: receipt recovery ran for %.12s; no read or copy of quiet head %.12s; k3 there: %s",
		witnessHead, head, eventLines(g.bus.statesOf(issue.key, "k3", head, from)))
	g.daemonHoldsState(issue, unread)
	g.noSettlerRequests(from)
}

type statesStatus struct {
	id                int64
	context, state    string
	createdAt         time.Time
	sender            string
	senderID          int64
	targetURL, detail string
}

func statusHook(pull statesPull, head string, status statesStatus) map[string]any {
	made := status.createdAt.UTC().Format(time.RFC3339)
	return map[string]any{
		"id": status.id, "sha": head, "name": liveRepo, "context": status.context, "state": status.state,
		"target_url": status.targetURL, "description": status.detail, "created_at": made, "updated_at": made,
		"branches":   []any{map[string]any{"name": pull.branch, "commit": map[string]any{"sha": head}}},
		"repository": statesRepositoryHook(),
		"sender":     map[string]any{"login": status.sender, "id": status.senderID, "type": "User"},
	}
}

type statesStatusRow struct {
	context, state string
}

func (g *ciEventsRows) statusRows(head string) []statesStatusRow {
	g.t.Helper()
	rows, err := g.dispatchDB.Query(context.Background(), `select context, coalesce(state, '')
		from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 order by context`, liveRepo, head)
	if err != nil {
		g.t.Fatalf("read Dispatch's record of the statuses of %s: %v", head, err)
	}
	defer rows.Close()
	var out []statesStatusRow
	for rows.Next() {
		var row statesStatusRow
		if err := rows.Scan(&row.context, &row.state); err != nil {
			g.t.Fatalf("read a status row of %s: %v", head, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		g.t.Fatalf("read Dispatch's record of the statuses of %s: %v", head, err)
	}
	return out
}

func (g *ciEventsRows) statusFromAppHook() {
	issue := g.issues["status-from-app-hook"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.requireState(issue, head, from, "the opened delivery", "head-state", "unknown", "read_failed", "read_failed")
	status := statesStatus{
		id: int64(pull.number)*100 + 1, context: statesCIJob, state: "success", createdAt: time.Now().Add(-time.Minute),
		sender: "acme-ci-bot", senderID: int64(pull.number)*100 + 2,
		targetURL: fmt.Sprintf("https://ci.example.com/%s/%s", liveRepo, head), detail: "The unit tests passed.",
	}

	posted := time.Now()
	g.listener.postAs("status", fmt.Sprintf("check-states-status-repository-%d", time.Now().UnixNano()), statusHook(pull, head, status), statesHookTarget{kind: "repository", id: statesRepositoryID})
	g.note("posted a status %s of context %s at %.12s, sent by %s, as the webhook of repository %d sends it", status.state, status.context, head, status.sender, statesRepositoryID)
	var ignored string
	if testwait.Holds(statesHold, 100*time.Millisecond, func() bool {
		switch {
		case len(g.lane.of("status", head, posted)) > 0:
			ignored = "the CI lane received a copy"
		case len(g.statusRows(head)) > 0:
			ignored = "Dispatch stored a status"
		case len(g.bus.statesOf(issue.key, "k3", head, posted)) > 0:
			ignored = "Dispatch published a change to k3"
		}
		return ignored != ""
	}) {
		g.fail("repository-hook-ignored", "repository webhook for %.12s was not ignored: %s", head, ignored)
	}
	g.note("read back: for %s no status of %.12s on the lane, none in Dispatch's record, and k3 there still %s", statesHold, head, first)

	appPosted := time.Now()
	g.listener.postAs("status", fmt.Sprintf("check-states-status-app-%d", time.Now().UnixNano()), statusHook(pull, head, status), statesHookTarget{kind: "integration", id: statesWindowAppID})
	g.note("posted the same status as the webhook of App %d sends it", statesWindowAppID)
	if !testwait.Holds(statesHold, 100*time.Millisecond, func() bool {
		return len(g.lane.of("status", head, appPosted)) > 0
	}) {
		g.fail("app-hook-copied", "within %s the CI lane carried no status of %.12s from App %d", statesHold, head, statesWindowAppID)
	}
	g.requireCopies(head, appPosted, "app-hook-copied", "status")
	want := []statesStatusRow{{context: status.context, state: status.state}}
	var rows []statesStatusRow
	if !testwait.Holds(statesHold, 100*time.Millisecond, func() bool {
		rows = g.statusRows(head)
		return slices.Equal(rows, want)
	}) {
		g.fail("status-row", "within %s Dispatch stored %+v for %.12s, want %+v", statesHold, rows, head, want)
	}
	g.note("read back: Dispatch's record holds the status %s of %s at %.12s", status.state, status.context, head)
	var events []statesEvent
	if testwait.Holds(statesHold, 100*time.Millisecond, func() bool {
		events = g.bus.statesOf(issue.key, "k3", head, appPosted)
		return len(events) > 0
	}) {
		g.fail("status-proves-no-check", "k3 at %.12s changed after the App webhook's status: %s", head, eventLines(events))
	}
	g.requireNeverYes(issue, head, from, "status-proves-no-check")
	for _, read := range g.feedingReads(head, from) {
		g.fail("lane-only", "%.12s was read from GitHub (%s), so the state does not show the deliveries alone: %s", head, read, requestLines(g.github.readsOf(head, from)))
	}
	g.requireReads(g.reads(issue, "routes-read-status"), head, "routes-read-status", ciEventsWant{
		state: "unread", ciCase: "read_failed", detail: []string{"a commit status proves no check", fmt.Sprintf("%q", statesCIJob)},
		answer: "unknown", reason: "read_failed",
	})
	g.daemonHoldsState(issue, first)
	g.noSettlerRequests(from)
}

func (g *ciEventsRows) requireRepairAnswer(head string, run statesRun, lost statesLostRun) {
	g.t.Helper()
	answers := g.lane.of("repair", head, lost.from)
	if len(answers) != 1 || answers[0].repair == nil {
		g.fail("repair-on-lane", "expected one object repair answer at %.12s, saw %s", head, copyLines(answers))
	}
	answer := answers[0].repair
	if answer.Kind != "check_run" || answer.ObjectID != run.id || answer.Status != http.StatusOK ||
		answer.Need != "11" || answer.Reason != "overdue" {
		g.fail("repair-on-lane", "receipt #%d: expected a successful receipt recovery of check run %d, saw %s", lost.receipt, run.id, answers[0])
	}
	g.note("read back: GitHub's lane carried the receipt recovery's answer of %.12s: %s", head, answers[0])
}

func (g *ciEventsRows) repairedThroughLane() {
	issue := g.issues["repaired-through-lane"][0]
	from := time.Now()
	head := issue.head("opened")
	running := nextRun("in_progress", "", time.Now())
	pull := issue.pullAt(head, time.Now())
	g.github.holds(head, running)
	g.listener.post("check_run", checkRunHook("created", pull, head, running))
	g.open(issue, head, pull.updatedAt)
	done := running
	done.status, done.conclusion, done.completedAt = "completed", "failure", time.Now()
	g.github.holds(head, done)
	g.completeSuite(pull, head, done)
	lost := g.loseTerminalCopy(pull, head, done)
	read := g.awaitReceiptRepair(head, done, lost, "lane-receipt-repair")
	no := g.requireState(issue, head, lost.from, "receipt recovery", "no-from-repair", "no", "fail", "failure")
	if no.at.Before(read.at) {
		g.fail("no-from-repair", "%s came before the receipt repair's read of %.12s (%s)", no, head, read)
	}
	g.requireRepairAnswer(head, done, lost)
	g.requireLaneOrRepairOnly(head, from, no)
	g.requireNeverYes(issue, head, from, "no-from-repair")

	reads := g.reads(issue, "routes-read-fail")
	g.requireReads(reads, head, "routes-read-fail", ciEventsWant{
		state: "fail", ciCase: "failure", result: "ci-run:" + strconv.FormatInt(done.id, 10),
		detail: []string{fmt.Sprintf("CI run %s concluded failure at %s", statesCIJob, head)},
		answer: "no", reason: "fail",
	})
	g.requireDerived(reads, head, done, "fail", "conclusion: failure\n"+runPage(head, done), "routes-read-fail")
	g.daemonHoldsState(issue, no)
	g.noSettlerRequests(from)
}

func inWorkflow(hook map[string]any, path string) map[string]any {
	hook["workflow_run"].(map[string]any)["path"] = path
	return hook
}

func (g *ciEventsRows) listenerCheck(number int, head, name string) (id, conclusion string, found bool) {
	g.t.Helper()
	owner, repo, _ := strings.Cut(liveRepo, "/")
	entry, err := g.ciRecords.Get(fmt.Sprintf("%s.%s.pr%d.%s", owner, repo, number, head))
	if err != nil {
		return "", "", false
	}
	var record struct {
		Checks map[string]struct {
			CheckRunID json.RawMessage `json:"check_run_id"`
			Conclusion string          `json:"conclusion"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		g.t.Fatalf("decode the listener's record of #%d at %s: %v", number, head, err)
	}
	check, held := record.Checks[name]
	if !held {
		return "", "", false
	}
	return strings.Trim(string(check.CheckRunID), `"`), check.Conclusion, true
}

func (g *ciEventsRows) twoWorkflows() {
	issue := g.issues["two-workflows"][0]
	from := time.Now()
	head := issue.head("opened")
	pull := g.open(issue, head, time.Now())
	first := g.awaitState(issue, head, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	g.note("opened #%d at %.12s: k3 there is %s", pull.number, head, first)

	inCI := nextRun("completed", "failure", time.Now().Add(-3*time.Minute))
	inCI.completedAt = inCI.startedAt.Add(time.Minute)
	inExtra := nextRun("completed", "success", time.Now().Add(-time.Minute))
	g.github.holds(head, inCI, inExtra)
	posted := time.Now()
	g.listener.post("check_run", checkRunHook("completed", pull, head, inCI))
	g.completeSuite(pull, head, inCI)
	g.listener.post("check_run", checkRunHook("completed", pull, head, inExtra))
	g.listener.post("workflow_run", inWorkflow(workflowRunHook(pull, head, inExtra), statesExtraWorkflowPath))
	g.listener.post("check_suite", checkSuiteHook(pull, head, inExtra))
	g.note("posted acme-unit's failure in %s (check run %d, suite %d) and its later success in %s (check run %d, suite %d) at %.12s, each with its workflow run and its suite",
		statesWorkflowPath, inCI.id, inCI.suiteID(), statesExtraWorkflowPath, inExtra.id, inExtra.suiteID(), head)

	ambiguous := g.requireState(issue, head, posted, "the two workflows' runs", "ambiguous", "no", "no_result", "ambiguous")
	g.requireNeverYes(issue, head, from, "never-the-newer-pass")
	g.requireLaneOnly(head, from, ambiguous)
	g.requireReads(g.reads(issue, "routes-read-ambiguous"), head, "routes-read-ambiguous", ciEventsWant{
		state: "no_result", ciCase: "ambiguous",
		detail: []string{
			fmt.Sprintf("check run %d of %s", inCI.id, statesWorkflowPath),
			fmt.Sprintf("check run %d of %s", inExtra.id, statesExtraWorkflowPath),
		},
		answer: "no", reason: "no_result",
	})

	id, conclusion, found := g.listenerCheck(pull.number, head, statesCIJob)
	if !found || id != strconv.FormatInt(inExtra.id, 10) || conclusion != "success" {
		g.fail("listener-record-control", "the listener's record of #%d at %.12s keeps acme-unit as check run %q concluded %q (found %t), want the newer pass %d alone, the answer a reader of that record would give",
			pull.number, head, id, conclusion, found, inExtra.id)
	}
	g.note("read back: the listener's record of #%d at %.12s keeps acme-unit as check run %s, %s: the newer pass, which Dispatch's record does not take", pull.number, head, id, conclusion)
	g.daemonHoldsState(issue, ambiguous)
	g.noSettlerRequests(from)
}
