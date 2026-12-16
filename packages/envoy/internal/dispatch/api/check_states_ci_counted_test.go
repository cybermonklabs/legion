package api

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// countedRig is a ciRecordRig with Dispatch's own writer of the bucket beside the listener's
// store: the listener records check runs, check suites and suite events from webhooks, and only
// Dispatch's CI reconcile records commit statuses (cistore.Writer.RecordStatusRead), so a row
// writes each through the writer that writes it in a deployment.
type countedRig struct {
	*ciRecordRig
	writer *cistore.Writer
}

func newCountedRig(t *testing.T) *countedRig {
	t.Helper()
	r := newCIRecordRig(t)
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("dispatch")
	writer, err := cistore.OpenWriter(r.conn, js, logger, cistore.NewVerifyWatch(logger))
	if err != nil {
		t.Fatalf("open Dispatch's CI writer: %v", err)
	}
	return &countedRig{ciRecordRig: r, writer: writer}
}

// countedHead is the head a row of these tests writes and reads: pull request number of
// acme/widgets at its own commit.
type countedHead struct {
	r      *countedRig
	number int
	sha    string
}

func (r *countedRig) head(number int) countedHead {
	return countedHead{r: r, number: number, sha: ciRecordSHA(number)}
}

// run records a check run of name in suite of app at h as the listener's webhook route does.
func (h countedHead) run(name string, id uint64, app, suite, status, conclusion string) {
	h.r.t.Helper()
	if err := h.r.store.Record(testnats.Context(h.r.t), contracts.CIObservation{Owner: "acme", Repo: "widgets",
		Number: strconv.Itoa(h.number), SHA: h.sha, AppID: app, SuiteID: suite, CheckName: contracts.CheckNameKey(name),
		CheckRunID: id, URL: "https://github.com/acme/widgets/runs/" + strconv.FormatUint(id, 10),
		Status: status, Conclusion: conclusion, ObservedAt: "2026-12-16T09:00:00Z"}); err != nil {
		h.r.t.Fatalf("record run %d of #%d: %v", id, h.number, err)
	}
}

// event records the GitHub Actions workflow event of suite at h as the listener's webhook route
// records a workflow_run delivery.
func (h countedHead) event(suite, event string) {
	h.r.t.Helper()
	if err := h.r.store.RecordSuiteEvent(testnats.Context(h.r.t), contracts.SuiteEventObservation{Owner: "acme", Repo: "widgets",
		Number: strconv.Itoa(h.number), SHA: h.sha, SuiteID: suite, Event: event}); err != nil {
		h.r.t.Fatalf("record the event of suite %s of #%d: %v", suite, h.number, err)
	}
}

// status records a commit status of context at h, created at createdAt by creator (login, id),
// as Dispatch's CI reconcile records a whole read of h's statuses that listed it and began now.
func (h countedHead) status(context, state, createdAt, login string, id int64) {
	h.r.t.Helper()
	observation, ok := contracts.NormalizeStatusObservation(contracts.StatusObservation{Owner: "acme", Repo: "widgets",
		Number: strconv.Itoa(h.number), SHA: h.sha, Context: context, State: state, CreatedAt: createdAt,
		URL: "https://ci.example.com/" + context, CreatorLogin: login, CreatorID: id})
	if !ok {
		h.r.t.Fatalf("a %s status of %s maps to no observation", state, context)
	}
	if _, err := h.r.writer.RecordStatusRead(testnats.Context(h.r.t), h.at(), []contracts.StatusObservation{observation}, h.marks()); err != nil {
		h.r.t.Fatalf("record the %s status of %s at #%d: %v", state, context, h.number, err)
	}
}

// statusesRead records a read of h's commit statuses that listed none and began now, as Dispatch's
// CI reconcile records one, whole or not.
func (h countedHead) statusesRead(whole bool) {
	h.r.t.Helper()
	var err error
	if whole {
		_, err = h.r.writer.RecordStatusRead(testnats.Context(h.r.t), h.at(), nil, h.marks())
	} else {
		_, err = h.r.writer.RecordStatusesUnread(testnats.Context(h.r.t), h.at())
	}
	if err != nil {
		h.r.t.Fatalf("record a status read (whole %v) of #%d: %v", whole, h.number, err)
	}
}

// marks is the count of reads that marked h's statuses unread, as a read takes it before it reads
// any of h's check evidence (cistore's Writer.StatusMarks).
func (h countedHead) marks() uint64 {
	h.r.t.Helper()
	marks, err := h.r.writer.StatusMarks("acme", "widgets", strconv.Itoa(h.number), h.sha)
	if err != nil {
		h.r.t.Fatalf("read the records of #%d: %v", h.number, err)
	}
	return marks.Of("acme", "widgets")
}

// at is h as the CI record keys it.
func (h countedHead) at() contracts.CIHead {
	return contracts.CIHead{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(h.number), SHA: h.sha}
}

// read is the settler's read of h's checks under the repository's CI checks map.
func (h countedHead) read(m cichecks.Map, checks ...displaymodel.CheckBlock) map[string]checkStateCI {
	h.r.t.Helper()
	head := checkStateHead{repo: "acme/widgets", sha: h.sha, checks: checks, pullRequests: []checkStatePullRequest{{number: h.number}}, ciMap: m}
	answers, _, err := checkStatesCIAt(h.r.t.Context(), h.r.reader, head)
	if err != nil {
		h.r.t.Fatalf("read #%d's CI: %v", h.number, err)
	}
	return answers
}

// countedWant is what one check's read must answer: its state and CI case, and the source of a
// derived result where one is derived (its id's prefix, ci-run: or ci-status:).
type countedWant struct {
	state, ciCase string
	source        string
}

var (
	countedYes        = countedWant{state: model.PassStandsYes, ciCase: "success", source: ciResultIDPrefix}
	countedFail       = countedWant{state: model.PassStandsNo, ciCase: "failure", source: ciResultIDPrefix}
	countedAbsent     = countedWant{state: model.PassStandsNo, ciCase: "absent"}
	countedNotEnded   = countedWant{state: model.PassStandsNo, ciCase: "not_completed"}
	countedUnread     = countedWant{state: model.PassStandsUnknown, ciCase: "read_failed"}
	statusYes         = countedWant{state: model.PassStandsYes, ciCase: "success", source: ciStatusResultIDPrefix}
	statusFail        = countedWant{state: model.PassStandsNo, ciCase: "failure", source: ciStatusResultIDPrefix}
	actionsApp        = contracts.GithubActionsAppID
	countedCheck      = stateCheckBlock("k-ci", "ci")
	trustedCreator    = &cichecks.StatusCreator{Login: "ci-bot[bot]", ID: 4242}
	mapOfActions      = cichecks.Map{}
	mapTrustingStatus = cichecks.Map{StatusCreator: trustedCreator}
)

// check holds the read of check at h to want, naming row.
func (h countedHead) check(row string, answers map[string]checkStateCI, check displaymodel.CheckBlock, want countedWant) {
	h.r.t.Helper()
	answer, proved := answers[check.BlockID]
	if !proved {
		h.r.t.Fatalf("%s: %s has no CI read", row, check.BlockID)
	}
	head := checkStateHead{repo: "acme/widgets", sha: h.sha, pullRequests: []checkStatePullRequest{{number: h.number}}}
	got := stateOfCheck(check, head, answer, true)
	source := ""
	if answer.result != nil {
		source, _, _ = strings.Cut(answer.result.ID, ":")
		source += ":"
	}
	if got.state != want.state || got.ciCase != want.ciCase || source != want.source {
		h.r.t.Fatalf("%s: %s reads %s (case %q, result source %q), want %s (case %q, result source %q); detail: %s",
			row, check.BlockID, got.state, got.ciCase, source, want.state, want.ciCase, want.source, answer.ci.Detail)
	}
}

// A check CI proves takes its run only from the check runs GitHub counts for the pull request: a
// run of GitHub Actions whose own suite's workflow ran on push, pull_request,
// pull_request_review, pull_request_target, deployment or deployment_status, a run of a suite
// whose event no writer learned, or a run of another App, and of those only the run of the App
// the repository's CI checks map names for the check (else its app_id, else GitHub Actions). A
// known workflow_dispatch run never decides, whichever of its run and its suite's event arrived
// first, and a running one holds nothing. It is the CI support of v-ci-counted-events, whose
// result comes only from its case group.
func TestACICheckUsesOnlyCountedWorkflowEvents(t *testing.T) {
	t.Parallel()
	r := newCountedRig(t)
	number := 100
	next := func() countedHead {
		number++
		return r.head(number)
	}

	h := next()
	h.event("10", "pull_request")
	h.event("20", "workflow_dispatch")
	h.run("ci", 1000, actionsApp, "10", "completed", "failure")
	h.run("ci", 2000, actionsApp, "20", "completed", "success")
	h.check("manual-newer", h.read(mapOfActions, countedCheck), countedCheck, countedFail)

	h = next()
	h.event("10", "pull_request")
	h.event("20", "workflow_dispatch")
	h.run("ci", 1000, actionsApp, "10", "completed", "success")
	h.run("ci", 2000, actionsApp, "20", "completed", "failure")
	h.check("manual-failure", h.read(mapOfActions, countedCheck), countedCheck, countedYes)

	h = next()
	h.run("ci", 2000, actionsApp, "20", "completed", "success")
	h.event("20", "workflow_dispatch")
	h.run("ci", 1000, actionsApp, "10", "completed", "failure")
	h.event("10", "pull_request")
	h.check("lower-id-counted-late", h.read(mapOfActions, countedCheck), countedCheck, countedFail)

	h = next()
	h.event("10", "pull_request")
	h.run("ci", 1000, actionsApp, "10", "completed", "failure")
	h.run("ci", 1001, actionsApp, "10", "completed", "success")
	h.check("rerun-same-suite", h.read(mapOfActions, countedCheck), countedCheck, countedYes)

	h = next()
	h.event("10", "pull_request")
	h.event("30", "push")
	h.run("ci", 1000, actionsApp, "10", "completed", "failure")
	h.run("ci", 1500, actionsApp, "30", "completed", "success")
	h.check("rerun-counted-suite", h.read(mapOfActions, countedCheck), countedCheck, countedYes)

	h = next()
	h.run("ci", 1000, actionsApp, "10", "completed", "failure")
	h.run("ci", 2000, actionsApp, "20", "completed", "success")
	h.check("late-classification, before the events", h.read(mapOfActions, countedCheck), countedCheck, countedYes)
	h.event("10", "pull_request")
	h.event("20", "workflow_dispatch")
	h.check("late-classification, after the events", h.read(mapOfActions, countedCheck), countedCheck, countedFail)

	h = next()
	h.run("ci", 2000, actionsApp, "40", "completed", "success")
	h.check("unknown-event, before its event", h.read(mapOfActions, countedCheck), countedCheck, countedYes)
	h.event("40", "workflow_dispatch")
	h.check("unknown-event, once workflow_dispatch", h.read(mapOfActions, countedCheck), countedCheck, countedAbsent)

	h = next()
	h.event("20", "workflow_dispatch")
	h.run("ci", 3000, actionsApp, "20", "in_progress", "")
	h.event("10", "pull_request")
	h.run("ci", 1000, actionsApp, "10", "completed", "success")
	h.check("uncounted-running", h.read(mapOfActions, countedCheck), countedCheck, countedYes)

	for index, event := range []string{"push", "pull_request", "pull_request_review", "pull_request_target", "deployment", "deployment_status"} {
		h = next()
		suite := strconv.Itoa(50 + index)
		h.event(suite, event)
		h.event("20", "workflow_dispatch")
		h.run("ci", 1000, actionsApp, suite, "completed", "failure")
		h.run("ci", 2000, actionsApp, "20", "completed", "success")
		h.check("a run of a "+event+" suite supplies the result", h.read(mapOfActions, countedCheck), countedCheck, countedFail)
	}

	h = next()
	codeQL := stateCheckBlock("k-codeql", "CodeQL")
	h.run("CodeQL", 900, "57789", "60", "completed", "success")
	h.run("CodeQL", 950, actionsApp, "61", "completed", "failure")
	h.check("another App's run, named by the map, needs no workflow event",
		h.read(cichecks.Map{Apps: map[string]int64{"CodeQL": 57789}}, codeQL), codeQL, countedYes)

	h = next()
	h.event("10", "pull_request")
	h.run("ci", 1000, actionsApp, "10", "completed", "failure")
	h.run("ci", 2000, "999", "70", "completed", "success")
	h.check("a same-named run of another App proves nothing", h.read(mapOfActions, countedCheck), countedCheck, countedFail)

	h = next()
	h.run("ci", 1000, "", "10", "completed", "success")
	h.check("a run that names no App proves nothing", h.read(mapOfActions, countedCheck), countedCheck, countedAbsent)
}

// With no counted run of a check's name from its CI App at the head, the check reads the newest
// commit status of that context, in any state, and takes it only where its creator is the
// repository's CI status identity, the login and account id its CI checks map names: a trusted
// success passes, a failure or an error fails, a newer pending holds, and an untrusted newest
// status, a status of no creator, a map that names no identity and a status named for a verdict
// check run all read no result, with no search back for an older trusted status. Where the last
// read of the head's statuses did not take them all, the kept status decides nothing and the check
// is unread, until a whole read is written. A counted run of the name, in any state, an unknown-event
// run among them, keeps the status out; a known workflow_dispatch run does not. It is the CI
// support of v-ci-status-fallback, whose result comes only from its case group.
func TestACICheckUsesTheNewestStatusOnlyFromCIAndWithoutACheckRun(t *testing.T) {
	t.Parallel()
	r := newCountedRig(t)
	number := 200
	next := func() countedHead {
		number++
		return r.head(number)
	}
	at := func(minute int) string {
		return time.Date(2026, 12, 16, 9, minute, 0, 0, time.UTC).Format(time.RFC3339)
	}
	login, id := trustedCreator.Login, trustedCreator.ID

	h := next()
	h.status("ci", "success", at(1), login, id)
	answers := h.read(mapTrustingStatus, countedCheck)
	h.check("trusted-success", answers, countedCheck, statusYes)
	source, err := url.ParseQuery(strings.TrimPrefix(answers[countedCheck.BlockID].result.ID, ciStatusResultIDPrefix))
	if err != nil {
		t.Fatalf("trusted-success: the derived result's id %q does not read: %v", answers[countedCheck.BlockID].result.ID, err)
	}
	if source.Get("context") != "ci" || source.Get("created_at") != at(1) || source.Get("creator") != login || source.Get("creator_id") != strconv.FormatInt(id, 10) {
		t.Fatalf("trusted-success: the derived result's id names %v, want context ci, created_at %s, creator %s (%d)", source, at(1), login, id)
	}
	ci := answers[countedCheck.BlockID].ci
	if ci.Repo != "acme/widgets" || ci.Commit != h.sha {
		t.Fatalf("trusted-success: the answer names %s at %s, want acme/widgets at %s", ci.Repo, ci.Commit, h.sha)
	}
	for _, word := range []string{"commit status", "ci", at(1), login, strconv.FormatInt(id, 10)} {
		if !strings.Contains(ci.Detail, word) {
			t.Fatalf("trusted-success: the detail %q does not name %q", ci.Detail, word)
		}
	}

	h = next()
	h.status("ci", "success", at(1), "someone", 7)
	h.check("wrong-writer, alone", h.read(mapTrustingStatus, countedCheck), countedCheck, countedAbsent)
	for _, earlier := range []string{"success", "failure"} {
		h = next()
		h.status("ci", earlier, at(1), login, id)
		h.status("ci", "success", at(2), "someone", 7)
		h.check("wrong-writer, after a trusted "+earlier, h.read(mapTrustingStatus, countedCheck), countedCheck, countedAbsent)
	}

	h = next()
	h.status("ci", "success", at(1), login, id)
	h.status("ci", "pending", at(2), login, id)
	h.check("newer-pending", h.read(mapTrustingStatus, countedCheck), countedCheck, countedNotEnded)

	for _, state := range []string{"failure", "error"} {
		h = next()
		h.status("ci", "success", at(1), login, id)
		h.status("ci", state, at(2), login, id)
		h.check("newer-"+state, h.read(mapTrustingStatus, countedCheck), countedCheck, statusFail)
	}

	h = next()
	h.status("ci", "success", at(2), login, id)
	h.status("ci", "failure", at(1), login, id)
	h.check("older-delivery", h.read(mapTrustingStatus, countedCheck), countedCheck, statusYes)

	for _, run := range []struct {
		status, conclusion string
		want               countedWant
	}{
		{"queued", "", countedNotEnded}, {"in_progress", "", countedNotEnded},
		{"completed", "failure", countedFail}, {"completed", "success", countedYes},
	} {
		h = next()
		h.event("10", "pull_request")
		h.run("ci", 1000, actionsApp, "10", run.status, run.conclusion)
		h.status("ci", "success", at(1), login, id)
		h.check("counted-run-wins, a run "+run.status+" "+run.conclusion, h.read(mapTrustingStatus, countedCheck), countedCheck, run.want)
	}
	h = next()
	h.run("ci", 1000, actionsApp, "40", "completed", "failure")
	h.status("ci", "success", at(1), login, id)
	h.check("counted-run-wins, an unknown-event run", h.read(mapTrustingStatus, countedCheck), countedCheck, countedFail)

	for _, conclusion := range []string{"success", "failure"} {
		h = next()
		h.event("20", "workflow_dispatch")
		h.run("ci", 2000, actionsApp, "20", "completed", conclusion)
		h.status("ci", "success", at(1), login, id)
		h.check("excluded-run-ignored, its run "+conclusion, h.read(mapTrustingStatus, countedCheck), countedCheck, statusYes)
	}

	h = next()
	h.status("ci", "success", at(1), login, id)
	h.check("no-identity", h.read(cichecks.Map{AppID: new(int64(15368))}, countedCheck), countedCheck, countedAbsent)
	h.check("an identity that names an App id alone", h.read(cichecks.Map{StatusCreator: &cichecks.StatusCreator{Login: login, ID: 15368}}, countedCheck),
		countedCheck, countedAbsent)

	h = next()
	h.status("ci", "success", at(1), "", 0)
	h.check("incomplete-record", h.read(mapTrustingStatus, countedCheck), countedCheck, countedAbsent)

	h = next()
	h.status("lint", "success", at(1), login, id)
	h.check("no-status", h.read(mapTrustingStatus, countedCheck), countedCheck, countedAbsent)

	h1, h2 := next(), r.head(number)
	h2.sha = strings.Repeat("e", 40)
	h1.status("lint", "success", at(1), login, id)
	h2.status("ci", "success", at(1), login, id)
	h1.check("other-head", h1.read(mapTrustingStatus, countedCheck), countedCheck, countedAbsent)
	h2.check("other-head, at its own head", h2.read(mapTrustingStatus, countedCheck), countedCheck, statusYes)

	for _, name := range []string{"Legion verification", contracts.LegionVerdictCheck, "tester", "architect"} {
		h = next()
		check := stateCheckBlock("k-verdict", name)
		h.status(name, "success", at(1), login, id)
		h.check("verdict-status "+name, h.read(mapTrustingStatus, check), check, countedAbsent)
	}

	h = next()
	h.status("ci", "success", at(1), login, id)
	h.check("unread-statuses, before the failed read", h.read(mapTrustingStatus, countedCheck), countedCheck, statusYes)
	h.statusesRead(false)
	h.check("unread-statuses, a failed read reuses no earlier success", h.read(mapTrustingStatus, countedCheck), countedCheck, countedUnread)
	h.check("unread-statuses, under a map that trusts no status", h.read(mapOfActions, countedCheck), countedCheck, countedAbsent)
	h.statusesRead(true)
	h.check("unread-statuses, after a whole read", h.read(mapTrustingStatus, countedCheck), countedCheck, statusYes)
	h.event("10", "pull_request")
	h.run("ci", 1000, actionsApp, "10", "completed", "failure")
	h.statusesRead(false)
	h.check("unread-statuses, beside a counted run", h.read(mapTrustingStatus, countedCheck), countedCheck, countedFail)
}
