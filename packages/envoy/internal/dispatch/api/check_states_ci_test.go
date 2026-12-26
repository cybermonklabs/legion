package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func stateCheckBlock(id, ciCheck string, results ...displaymodel.CheckResult) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{BlockID: id, IssueKey: "ACME-1", ArtifactID: "verification", Text: "The unit tests pass.",
		When: docs.CheckWhenBeforeMerge, NegativeControl: "Break a unit test.", CICheck: ciCheck, Version: 1, Results: results}
}

func placedResult(id, role, verdict, sha string) displaymodel.CheckResult {
	moved := false
	return displaymodel.CheckResult{ID: "result-" + id + "-" + role, IssueKey: "ACME-1", CheckIssueKey: "ACME-1", CheckArtifactID: "verification",
		CheckBlockID: id, CheckVersion: 1, Role: role, CommitSHA: sha, Verdict: verdict, CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		CommitStands: &model.ResultCommitStands{Answer: model.CommitAtBasis}, CheckWordsMoved: &moved}
}

type ciStateWant struct {
	state, reason, ciCase string
	roles                 []string
	proved                bool
}

func stateOfCheck(check displaymodel.CheckBlock, head checkStateHead, answer checkStateCI, proved bool) ciStateWant {
	placed := check
	placed.Results = slices.Clone(check.Results)
	var ci *model.CheckCI
	if proved {
		ci = answer.ci
		if answer.result != nil {
			derived := *answer.result
			moved := false
			derived.CommitStands, derived.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
			placed.Results = append(placed.Results, derived)
		}
	}
	number := head.pullRequests[0].number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: head.repo, Commit: head.sha, PullRequest: &number}
	subject := subjectState(placed, basis, head.repo, answer.fallback, passAndFailCommits(placed), ci)
	want := ciStateWant{state: subject.Answer, reason: subject.Reason, roles: subject.Roles, proved: proved}
	if ci != nil {
		want.ciCase = ci.Case
	}
	return want
}

func fixtureCheckRuns(t *testing.T) map[int64]map[string]any {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "checks-settlement", "listener-rules.json"))
	if err != nil {
		t.Fatalf("read the listener's rules fixture: %v", err)
	}
	var fixture struct {
		CheckRuns []map[string]any `json:"checkRuns"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the listener's rules fixture: %v", err)
	}
	runs := map[int64]map[string]any{}
	for _, run := range fixture.CheckRuns {
		if built, ok := run["name"].(map[string]any); ok {
			times, _ := built["times"].(float64)
			repeat, _ := built["repeat"].(string)
			then, _ := built["then"].(string)
			run["name"] = strings.Repeat(repeat, int(times)) + then
		}
		id, _ := run["id"].(float64)
		runs[int64(id)] = run
	}
	return runs
}

// Each case of what Dispatch's CI record holds of a check CI proves at a head gives its state
// there, read through the settler's one read of CI (checkStatesCIAt) and the reader of the record
// in its database (cievents.StoreReader), each record written as the CI-lane intake writes it, by
// the build's handlers (ciRecordRig): a read that fails is unknown for read_failed and answers the
// read's error; a head the record holds no row of, current or former, is unknown for read_failed,
// its detail saying the record holds no row of the head, and answers no error, since no read
// failed; a record without the job's run is no for absent; a run queued or in progress, and a
// rerun in progress after a success, no for not_completed; success yes of the role ci, at a
// current head, at a former one, and where the run's rows stand under another spelling of the
// repository's name; neutral, skipped and cancelled no for no_result; each failing conclusion no
// for fail, under its own word, and a conclusion the event's cases do not list under failure.
// Then: one run with no time at a commit two pull requests share, delivered completed and in
// progress, in either order, and read with either pull request first, is yes once; the two names
// of the listener's rules fixture past 2,048 runes are two names; a `ci_check` padded with blanks
// is the run it names, and one of blanks alone is no check of CI's; of two blocks that name one
// job, the one holding a recorded result is an ordinary check, decided by that result, while the
// other is CI's; and a `ci_check` naming the merge bot's run or the merge
// window's is an ordinary check, never proved by that run, beside a check of the same head that is.
//
// What a settle does with the marks it read where its read fails (it deletes them and inserts a
// retry mark with failures 1, due 30 s on) is the settler's, and the subtest at the test's end
// holds it (ciRecordCasesSettle).
func TestEachCIRecordCaseGivesItsState(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	r := newCIRecordRig(t)
	r.attach(database.Pool)
	reader := cievents.StoreReader{Queryer: database.Pool}
	const repo = "acme/widgets"
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)
	unit := func(results ...displaymodel.CheckResult) []displaymodel.CheckBlock {
		return []displaymodel.CheckBlock{stateCheckBlock("k3", "acme-unit", results...)}
	}
	readFailed := ciStateWant{state: model.PassStandsUnknown, reason: model.PassSubjectReasonReadFailed, ciCase: "read_failed", proved: true}
	no := func(reason, ciCase string) ciStateWant {
		return ciStateWant{state: model.PassStandsNo, reason: reason, ciCase: ciCase, proved: true}
	}
	yes := ciStateWant{state: model.PassStandsYes, ciCase: "success", roles: []string{ciResultRole}, proved: true}
	current := func(numbers ...int) []checkStatePullRequest {
		prs := make([]checkStatePullRequest, len(numbers))
		for index, number := range numbers {
			prs[index] = checkStatePullRequest{number: number}
		}
		return prs
	}
	type row struct {
		name   string
		sha    string
		prs    []checkStatePullRequest
		checks []displaymodel.CheckBlock
		write  func(sha string)
		reader cievents.Reader
		want   map[string]ciStateWant
		failed bool
		detail string
	}
	rows := []row{
		{name: "a read that fails", prs: current(1), write: func(string) {},
			reader: failingCIReader{err: errors.New("the CI record's tables do not answer")},
			want:   map[string]ciStateWant{"k3": readFailed}, failed: true},
		{name: "a success under another spelling of the repository's name", prs: current(6), write: func(sha string) {
			r.webhook("Acme/Widgets", sha, "acme-unit", 60, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}},
		{name: "no row at a current head", prs: current(7), write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, detail: "the record holds no row of the head"},
		{name: "no row at a former head", prs: []checkStatePullRequest{{number: 8, isFormer: true}}, write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, detail: "the record holds no row of the head"},
		{name: "a success at a former head", prs: []checkStatePullRequest{{number: 9, isFormer: true}}, write: func(sha string) {
			r.webhook(repo, sha, "acme-unit", 90, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}},
		{name: "a record without the job's run", prs: current(10), write: func(sha string) {
			r.webhook(repo, sha, "acme-lint", 100, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "absent")}},
		{name: "a read that fails at a commit one number's current and former rows share",
			prs:    []checkStatePullRequest{{number: 5}, {number: 5, rowRepo: "upstream/widgets", isFormer: true}},
			write:  func(string) {},
			reader: failingCIReader{err: errors.New("the CI record's tables do not answer")},
			want:   map[string]ciStateWant{"k3": readFailed}, failed: true, detail: "of acme/widgets #5 at "},
		{name: "a rerun in progress after a success", prs: current(11), write: func(sha string) {
			r.webhook(repo, sha, "acme-unit", 110, "completed", "success", at)
			r.webhook(repo, sha, "acme-unit", 111, "in_progress", "", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "not_completed")}},
		{name: "a conclusion the event's cases do not list", prs: current(12), write: func(sha string) {
			r.webhook(repo, sha, "acme-unit", 120, "completed", "a_conclusion_github_adds_later", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonFail, "failure")}},
	}
	for index, run := range []struct{ status, conclusion string }{
		{"queued", ""}, {"in_progress", ""}, {"completed", "success"},
		{"completed", "neutral"}, {"completed", "skipped"}, {"completed", "cancelled"},
		{"completed", "failure"}, {"completed", "timed_out"}, {"completed", "action_required"}, {"completed", "startup_failure"}, {"completed", "stale"},
	} {
		number := 20 + index
		want := no(model.PassSubjectReasonFail, run.conclusion)
		switch run.conclusion {
		case "":
			want = no(model.PassSubjectReasonNoResult, "not_completed")
		case "success":
			want = yes
		case "neutral", "skipped", "cancelled":
			want = no(model.PassSubjectReasonNoResult, run.conclusion)
		}
		rows = append(rows, row{name: "a run " + run.status + " " + run.conclusion, prs: current(number), write: func(sha string) {
			r.webhook(repo, sha, "acme-unit", int64(number), run.status, run.conclusion, at)
		}, want: map[string]ciStateWant{"k3": want}})
	}
	for index, order := range []struct {
		name           string
		completedFirst bool
		prs            []checkStatePullRequest
	}{
		{"delivered in progress, then completed, read #40 first", false, []checkStatePullRequest{{number: 40, isFormer: true}, {number: 41}}},
		{"delivered in progress, then completed, read #41 first", false, []checkStatePullRequest{{number: 41}, {number: 40, isFormer: true}}},
		{"delivered completed, then in progress, read #40 first", true, []checkStatePullRequest{{number: 40, isFormer: true}, {number: 41}}},
		{"delivered completed, then in progress, read #41 first", true, []checkStatePullRequest{{number: 41}, {number: 40, isFormer: true}}},
	} {
		sha := fmt.Sprintf("%040d", 400+index)
		id := int64(4000 + index)
		rows = append(rows, row{name: "one run with no time at a commit two pull requests share, " + order.name, sha: sha, prs: order.prs, write: func(sha string) {
			if order.completedFirst {
				r.webhook(repo, sha, "acme-unit", id, "completed", "success", "")
				r.webhook(repo, sha, "acme-unit", id, "in_progress", "", "")
				return
			}
			r.webhook(repo, sha, "acme-unit", id, "in_progress", "", "")
			r.webhook(repo, sha, "acme-unit", id, "completed", "success", "")
		}, want: map[string]ciStateWant{"k3": yes}})
	}
	long := fixtureCheckRuns(t)
	failedName, passedName := long[130]["name"].(string), long[131]["name"].(string)
	if !strings.HasPrefix(passedName, failedName[:2048]) || contracts.CheckNameKey(failedName) == failedName {
		t.Fatalf("the fixture's runs 130 and 131 are not two names past 2,048 runes that share their first 2,048")
	}
	rows = append(rows,
		row{name: "two names past 2,048 runes that share their first 2,048", prs: current(50),
			checks: []displaymodel.CheckBlock{stateCheckBlock("k-long-a", failedName), stateCheckBlock("k-long-b", passedName)},
			write:  func(sha string) { deliverCIRuns(t, r, repo, sha, []map[string]any{long[130], long[131]}) },
			want:   map[string]ciStateWant{"k-long-a": no(model.PassSubjectReasonFail, "failure"), "k-long-b": yes}},
		row{name: "a ci_check padded with blanks, and one of blanks alone", prs: current(51),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k-padded", "  acme-unit  "),
				stateCheckBlock("k-blank", "   ", placedResult("k-blank", "tester", "pass", ciRecordSHA(51))),
			},
			write: func(sha string) { r.webhook(repo, sha, "acme-unit", 510, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-padded": yes, "k-blank": {state: model.PassStandsYes, roles: []string{"tester"}}}},
		row{name: "two blocks that name one job, one holding a recorded result", prs: current(52),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k-recorded", "acme-unit", placedResult("k-recorded", "tester", "fail", ciRecordSHA(52))),
				stateCheckBlock("k-sibling", "acme-unit"),
			},
			write: func(sha string) { r.webhook(repo, sha, "acme-unit", 520, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-recorded": {state: model.PassStandsNo, reason: model.PassSubjectReasonFail}, "k-sibling": yes}},
		row{name: "a ci_check naming the merge bot's run or the window's", prs: current(53),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k3", "acme-unit"),
				stateCheckBlock("k-bot", checknames.MergeBotCheck),
				stateCheckBlock("k-window", checknames.MergeWindowCheck),
			},
			write: func(sha string) {
				r.webhook(repo, sha, "acme-unit", 530, "completed", "success", at)
				r.webhook(repo, sha, checknames.MergeBotCheck, 531, "completed", "success", at)
				r.webhook(repo, sha, checknames.MergeWindowCheck, 532, "completed", "failure", at)
			},
			want: map[string]ciStateWant{"k3": yes, "k-bot": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult},
				"k-window": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult}}},
	)

	for _, row := range rows {
		sha := row.sha
		if sha == "" {
			sha = ciRecordSHA(row.prs[0].number)
		}
		row.write(sha)
		checks := row.checks
		if checks == nil {
			checks = unit()
		}
		read := row.reader
		if read == nil {
			read = reader
		}
		head := checkStateHead{repo: repo, sha: sha, checks: checks, pullRequests: row.prs}
		answers, err := checkStatesCIAt(t.Context(), read, cievents.DispatchChecks{}, head)
		if failed := err != nil; failed != row.failed {
			t.Fatalf("%s: the read answered %v, want failed %t", row.name, err, row.failed)
		}
		for _, check := range checks {
			answer, proved := answers[check.BlockID]
			got := stateOfCheck(check, head, answer, proved)
			want := row.want[check.BlockID]
			if got.state != want.state || got.reason != want.reason || got.ciCase != want.ciCase || got.proved != want.proved || !slices.Equal(got.roles, want.roles) {
				t.Fatalf("%s: %s is %+v, want %+v (the read: %+v)", row.name, check.BlockID, got, want, answer.ci)
			}
		}
		if row.detail != "" {
			if answer := answers["k3"]; answer.ci == nil || !strings.Contains(answer.ci.Detail, row.detail) {
				t.Fatalf("%s: k3 reads %+v, want a detail holding %q", row.name, answer.ci, row.detail)
			}
		}
		if len(answers) != countProved(row.want) {
			t.Fatalf("%s: the read answered %d checks, want %d", row.name, len(answers), countProved(row.want))
		}
	}
	t.Run("what a settle does with the marks it read", ciRecordCasesSettle)
}

func countProved(want map[string]ciStateWant) int {
	count := 0
	for _, w := range want {
		if w.proved {
			count++
		}
	}
	return count
}

func ciRecordCasesSettle(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	rig.settler.evidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	read := markIDs(marksHeld(t, rig.database, rig.issue))
	began := databaseNow(t, rig.database.Pool)
	wantEvents(t, "a read that fails", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	ended := databaseNow(t, rig.database.Pool)
	left := marksHeld(t, rig.database, rig.issue)
	for _, mark := range left {
		if slices.Contains(read, mark.id) {
			t.Fatalf("the settle kept the mark %d it read, want each mark it read deleted", mark.id)
		}
	}
	wantRetryDuring(t, left, began, ended, rig.settler.schedule.retry)
}

// TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead: ACME-1 holds acme/widgets#70 and
// acme/gadgets#70, open at one commit S. A subject's own run decides it, and another repository's
// result at S counts there only where a pass and a fail meet: with a success in acme/widgets and a
// run in progress in acme/gadgets, the settler publishes k3 yes in acme/widgets and no for
// not_completed in acme/gadgets, while the results route, which counts every repository's derived
// result at S, answers yes at both; with a success beside a failure both answer unknown for
// pass_and_fail at both; with a failure beside a run in progress, the settler publishes no for
// fail and no for not_completed, and the route no for fail at both. Both read Dispatch's CI record
// of each repository at S, and neither asks GitHub for CI. It fails where no settler stores a
// state: it compares the states stored, not their events, so a settler that appends no
// check.state_changed passes it.
func TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHead(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	type run struct {
		id                 int64
		status, conclusion string
	}
	completed := func(id int64, conclusion string) run { return run{id: id, status: "completed", conclusion: conclusion} }
	inProgress := func(id int64) run { return run{id: id, status: "in_progress"} }
	for _, row := range []struct {
		name                     string
		widgetsRun, gadgetsRun   run
		settlerWidgets, settlerG stateAt
		routeWidgets, routeG     stateAt
	}{
		{
			name:       "a success beside a run in progress",
			widgetsRun: completed(910, "success"), gadgetsRun: inProgress(911),
			settlerWidgets: stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted},
			routeWidgets:   stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}},
			routeG:         stateAt{state: "yes", ciCase: ciCaseNotCompleted, roles: []string{ciResultRole}},
		},
		{
			name:       "a success beside a failure",
			widgetsRun: completed(912, "success"), gadgetsRun: completed(913, "failure"),
			settlerWidgets: stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			settlerG:       stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
			routeWidgets:   stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "success"},
			routeG:         stateAt{state: "unknown", reason: "pass_and_fail", ciCase: "failure"},
		},
		{
			name:       "a failure beside a run in progress",
			widgetsRun: completed(914, "failure"), gadgetsRun: inProgress(915),
			settlerWidgets: stateAt{state: "no", reason: "fail", ciCase: "failure"},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted},
			routeWidgets:   stateAt{state: "no", reason: "fail", ciCase: "failure"},
			routeG:         stateAt{state: "no", reason: "fail", ciCase: ciCaseNotCompleted},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesWithCI)
			rig.exec(t, `update projects set default_repo = $1 where key = $2`, widgets, ciJobProject)
			route := newRouteServer(t, rig)
			for _, at := range []struct {
				repo string
				run  run
			}{{widgets, row.widgetsRun}, {gadgets, row.gadgetsRun}} {
				writeHead(t, rig.database, at.repo, 70, eachHeadH1, "open", rig.issue)
				observed := ""
				if at.run.status == "completed" {
					observed = ciRunCompletedAt
				}
				rig.ci.webhook(at.repo, eachHeadH1, checkStatesJob, at.run.id, at.run.status, at.run.conclusion, observed)
			}
			settleOwed(t, rig)
			wantPublished(t, row.name, rig, "k3", widgets, eachHeadH1, row.settlerWidgets)
			wantPublished(t, row.name, rig, "k3", gadgets, eachHeadH1, row.settlerG)
			subjects := routeSubjects(t, route, rig.issue, "k3", widgets)
			for repo, want := range map[string]stateAt{widgets: row.routeWidgets, gadgets: row.routeG} {
				subject, held := subjects[repo+"@"+eachHeadH1]
				if got := (stateAt{subject.state, subject.reason, subject.ciCase, subject.roles}); !held || !got.same(want) {
					t.Fatalf("%s: the results route answers k3 at %s %s (held %v), want %s", row.name, repo, got, held, want)
				}
			}
		})
	}
}

const checkStatesJobB = "acme-integration"

var checkStatesWithTwoJobs = checkStatesWithCI + "\n" +
	checkStatesBlock("k4", ciCheckOrdinary+` ci_check="`+checkStatesJobB+`"`, "CI runs the integration tests at the head.")

func dueMarks(t *testing.T, database *store.Store) int {
	t.Helper()
	return dueCheckStateMarks(t, database)
}

func dueMarksHeld(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from check_states_owed where issue_key = $1 and due_at <= now()`, issue).Scan(&count); err != nil {
		t.Fatalf("count the due marks of %s: %v", issue, err)
	}
	return count
}

func wantCISuccess(t *testing.T, what string, events []checkStatesEvent, head string) {
	t.Helper()
	wantEvents(t, what, events, stateWant{"k3", head, "yes", ""})
	if !slices.Equal(events[0].Payload.Roles, []string{ciResultRole}) || events[0].Payload.CICase != "success" {
		t.Fatalf("%s: k3 at %.6s has roles %v and ci_case %q, want [ci] and success", what, head, events[0].Payload.Roles, events[0].Payload.CICase)
	}
}

type checkStatesIntakeRig struct {
	*checkStatesRig
	uri       string
	publisher *bus.Client
}

func newCheckStatesIntakeRig(t *testing.T, verification string) *checkStatesIntakeRig {
	t.Helper()
	rig := newCheckStatesRig(t, verification)
	_, uri := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{uri}, bus.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	return &checkStatesIntakeRig{checkStatesRig: rig, uri: uri, publisher: publisher}
}

func (r *checkStatesIntakeRig) startIntake(t *testing.T, holder string) {
	t.Helper()
	settleOwed(t, r.checkStatesRig)
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left before the intake starts, want none", left)
	}
	r.runIntake(t)
	testwait.Until(t, "the take-over's mark of "+holder, func() (int, bool) {
		marks := dueMarksHeld(t, r.database, holder)
		return marks, marks >= 1
	})
	if events := settleOwed(t, r.checkStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the take-over's mark published %v, want nothing: no state changed", eventLines(events))
	}
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left once the take-over's mark is settled, want none", left)
	}
}

func (r *checkStatesIntakeRig) runIntake(t *testing.T) {
	t.Helper()
	leases, err := delivery.ReserveIntakeLeases(r.callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{r.uri}, bus.WithName(name))
	}, r.database.Pool, leases, r.served.deps.GitHub, r.served.deps.Events, nil, nil, r.served.deps.Attributor, nil, nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
}

func (r *checkStatesIntakeRig) awaitAcked(t *testing.T, last uint64, what string) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return true, err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0
	})
}

func (r *checkStatesIntakeRig) pushed(t *testing.T, number int, before, head, issue string, at time.Time) uint64 {
	t.Helper()
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "synchronize", "repo": ciJobRepository, "number": strconv.Itoa(number), "author": "octocat",
		"state": "open", "before": before, "head_sha": head, "head_ref": "legion/work", "base_ref": "main",
		"title": issue + ": a change", "url": fmt.Sprintf("https://github.com/%s/pull/%d", ciJobRepository, number),
		"updated_at": at.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("encode the push of #%d: %v", number, err)
	}
	id := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
	stored, err := r.publisher.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id,
		Topic:   contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(number)),
		Payload: string(payload), TraceID: id, IssuedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("publish the push of #%d: %v", number, err)
	}
	return stored.Sequence
}

func (r *checkStatesIntakeRig) holderBefore(t *testing.T) (letGo func()) {
	t.Helper()
	inbox := natsgo.NewInbox()
	before, err := r.publisher.Conn.Subscribe(inbox, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if err != nil {
		t.Fatalf("subscribe the holder before: %v", err)
	}
	if _, err := r.publisher.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: bus.DispatchDeliveryDurable, DeliverSubject: inbox, FilterSubject: "notifications.github.>",
		AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the durable the holder before delivers from: %v", err)
	}
	return func() {
		t.Helper()
		if err := before.Unsubscribe(); err != nil {
			t.Fatalf("the holder before letting go: %v", err)
		}
		testwait.Until(t, "the holder before letting the durable go", func() (bool, bool) {
			info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
			return true, err == nil && !info.PushBound
		})
	}
}

func (r *checkStatesIntakeRig) formerHeads(t *testing.T, number int) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(),
		`select head_sha from pull_request_former_heads where lower(repo) = lower($1) and number = $2 order by head_sha`, ciJobRepository, number)
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	return heads
}

// TestASettledCIRunPublishesTheStateOfItsCheck: #70 is open at H1 and attributed to ACME-1, whose
// k3 CI proves, while the run of k3's job goes on, and the settler publishes k3 at H1 no for
// not_completed. The run concludes with success in a batch of the CI lane, which marks ACME-1 in
// its own transaction (cievents.MarkOwed, check_states_owe_commit), exactly once, since the batch
// is the one that changed the record: the settle that follows publishes k3 at H1 yes, from ci,
// with the CI case success, and leaves no mark; a settle whose transaction fails keeps the mark. A
// run of a pull request no issue holds, or of one that is not open, leaves no mark. The settler's
// GitHub stand-in logs no request. Its cases that publish a state fail at a settler that appends
// no check.state_changed; with the writer of these deliveries calling no cievents.MarkOwed
// (cieventstest.Writer), it fails at the batch's mark.
func TestASettledCIRunPublishesTheStateOfItsCheck(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *checkStatesRig {
		t.Helper()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		wantEvents(t, "k3 at H1 while its run goes on", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "no_result"})
		return rig
	}
	settled := func(t *testing.T, rig *checkStatesRig) {
		t.Helper()
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 1 {
			t.Fatalf("the batch that concluded #70's run left %d marks of %s, want 1", marks, rig.issue)
		}
	}
	t.Run("the run concluded", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		wantCISuccess(t, "k3's run concluded", settleOwed(t, rig), eachHeadH1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 0 {
			t.Fatalf("the settle left %d marks of %s, want none", marks, rig.issue)
		}
	})
	t.Run("the settle's transaction failed", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		before := markIDs(marksHeld(t, rig.database, rig.issue))
		after := lastEventID(t, rig.database)
		ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
		defer cancel()
		rig.settler.hooks.afterCompute = func(string) { cancel() }
		rig.settler.pass(ctx)
		rig.settler.hooks.afterCompute = nil
		if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
			t.Fatalf("a settle whose transaction failed published %v, want nothing", eventLines(events))
		}
		if kept := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(kept, before) {
			t.Fatalf("after a settle whose transaction failed %s holds the marks %v, want them as they were: %v", rig.issue, kept, before)
		}
		wantCISuccess(t, "the kept mark's next settle", settleOwed(t, rig), eachHeadH1)
	})
	t.Run("a pull request that no issue holds, or that is not open", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, ciJobRepository, 99, eachHeadH2, "open", "")
		writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "closed", rig.issue)
		settleOwed(t, rig)
		rig.ci.webhook(ciJobRepository, eachHeadH2, checkStatesJob, 991, "completed", "success", ciRunCompletedAt)
		rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 711, "completed", "success", ciRunCompletedAt)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the runs of #99, which no issue holds, and of #71, which is closed, left %d marks, want none", marks)
		}
	})
}

// TestARecordWriteTheBuildBeforeLeftUnmarkedIsPublishedAfterTheTakeOver: during a rolling release
// the build before this one writes Dispatch's CI record from the CI lane and marks no issue for
// it, and its delivery intake holds the delivery durable until this build's takes it over. #70 is
// attributed to ACME-1 at H1 while the run of k3's job goes on, and the settler publishes k3 at H1
// no for not_completed. While a holder before -- a subscriber bound to the durable that
// acknowledges every message and marks nothing -- holds the durable, the run's success is written
// into the record with no mark (the marks of this build's batch are deleted), and k3 stays
// published no. Once the holder lets go, this build's intake takes the durable over, which marks
// ACME-1 before it binds the durable (cievents.MarkOpenHeadsOwed), and the settle publishes k3 at H1 yes,
// with roles [ci] and ci_case success. The CI intake marks so too after its bind (a delivery test).
// It fails at a settler that appends no check.state_changed, and where the take-over marks none.
func TestARecordWriteTheBuildBeforeLeftUnmarkedIsPublishedAfterTheTakeOver(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesIntakeRig(t, checkStatesWithCI)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "k3 at H1 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "no", "no_result"})

	letGo := rig.holderBefore(t)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)
	wantPublished(t, "the success the build before wrote with no mark", rig.checkStatesRig, "k3", ciJobRepository, eachHeadH1,
		stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted})
	letGo()

	rig.runIntake(t)
	testwait.Until(t, "the take-over's mark of "+rig.issue, func() (int, bool) {
		marks := dueMarksHeld(t, rig.database, rig.issue)
		return marks, marks >= 1
	})
	wantCISuccess(t, "the settle after the take-over", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
}

// TestOneJobsResultIsPublishedWhileAnotherJobRuns: k3 and k4 are checks CI proves, k3 naming job
// A and k4 job B, and #70 is open at H1, attributed to ACME-1. While job B still runs, the batch of
// the CI lane that concludes job A with success marks ACME-1 once: at the current head, the settle
// publishes k3 yes while k4 stays no for not_completed; at a former head, once
// synchronize(before=H1, head=H2) has moved #70, A's late success at H1 beside B still running is
// marked through H1's former head row and published yes at H1 the same way. No mark is made by
// hand, and the settler's GitHub stand-in logs no request. It fails at a settler that appends no
// check.state_changed; with check_states_owe_commit marking no former head, k3 stays no in the
// second row.
func TestOneJobsResultIsPublishedWhileAnotherJobRuns(t *testing.T) {
	t.Parallel()
	for _, former := range []bool{false, true} {
		name := "at the current head"
		if former {
			name = "at a former head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJobB, 902, "in_progress", "", "")
			pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
			if former {
				pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
			}
			settleOwed(t, rig)
			if left := dueMarks(t, rig.database); left != 0 {
				t.Fatalf("%d marks are left before job A concludes, want none", left)
			}
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
			if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 1 {
				t.Fatalf("the batch of job A's success left %d marks of %s, want 1", marks, rig.issue)
			}
			events := settleOwed(t, rig)
			wantCISuccess(t, "job A's success at H1 beside job B running", eventsOfCheck(events, "k3", eachHeadH1), eachHeadH1)
			if k4 := eventsOfCheck(events, "k4", eachHeadH1); len(k4) != 0 {
				t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", eventLines(k4))
			}
			if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state != "no" || row.ciCase != ciCaseNotCompleted {
				t.Fatalf("k4 at H1 is published %+v (held %v), want no for not_completed", row, held)
			}
		})
	}
	t.Run("a failed rollup while its suite is still running", func(t *testing.T) {
		t.Parallel()
		const rollup = "ci"
		rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="ci"`, "Run the individual check.")+
			"\n"+checkStatesBlock("k4", ciCheckOrdinary+` ci_check="`+checkStatesJobB+`"`, "Run integration.")+
			"\n"+checkStatesBlock("k5", ciCheckOrdinary+` ci_check="unit"`, "Run the mapped individual check."))
		writeHead(t, rig.database, ciLaneFedRepo, ciLaneFedNumber, ciLaneFedHead, "open", rig.issue)
		storeCIChecksMap(t, rig.database, ciLaneFedRepo, ciMapCommit, nil, nil, map[string][]string{"unit": {rollup}})
		lane := newCILaneFedRig(t, rig.database.Pool)
		workflow := ciLaneFedWorkflowRun()
		workflow["action"] = "in_progress"
		run := workflow["workflow_run"].(map[string]any)
		run["status"], run["conclusion"] = "in_progress", nil
		suite := ciLaneFedSuite()
		suite["action"] = "requested"
		fields := suite["check_suite"].(map[string]any)
		fields["status"], fields["conclusion"], fields["latest_check_runs_count"] = "in_progress", nil, 2
		lane.deliver("check_suite", suite)
		lane.deliver("workflow_run", workflow)
		job := func(id int64, name, status string) {
			t.Helper()
			data := ciLaneFedFailedRun()
			fields := data["check_run"].(map[string]any)
			fields["id"], fields["name"], fields["status"] = id, name, status
			if status == "in_progress" {
				data["action"] = "created"
				fields["conclusion"], fields["completed_at"] = nil, nil
			}
			lane.deliver("check_run", data)
		}
		job(ciLaneFedRunID+1, checkStatesJobB, "in_progress")
		job(ciLaneFedRunID, rollup, "in_progress")
		lane.settle("the two running jobs")
		for _, event := range settleOwed(t, rig) {
			if event.Payload.CICase == ciCaseFailure {
				t.Fatalf("the running jobs published a failure: %+v", event.Payload)
			}
		}
		checks := []string{"k3", "k5"}
		before := make(map[string]publishedState, len(checks))
		for _, check := range checks {
			state, held := publishedRow(t, rig.database, rig.issue, ciLaneFedRepo, ciLaneFedHead, check)
			if !held {
				t.Fatalf("no individual standing was published for %s while the jobs were running", check)
			}
			before[check] = state
		}
		job(ciLaneFedRunID, rollup, "completed")
		lane.settle("the rollup job failure")
		recorded := lane.read()
		var siblingRunning, rollupFailed bool
		for _, run := range recorded.Runs {
			siblingRunning = siblingRunning || run.Name == checkStatesJobB && string(run.Status) == "in_progress"
			rollupFailed = rollupFailed || run.ID == ciLaneFedRunID && string(run.Conclusion) == "failure"
		}
		if recorded.Whole() || !siblingRunning || !rollupFailed {
			t.Fatalf("CI intake did not record one failure and one running job in an unsettled suite: %+v", recorded)
		}
		events := settleOwed(t, rig)
		for _, check := range checks {
			failed := eventsOfCheck(events, check, ciLaneFedHead)
			if len(failed) != 1 || failed[0].Payload.CICase != ciCaseFailure ||
				!slices.Equal(failed[0].Payload.FailedCIRunIDs, []int64{ciLaneFedRunID}) ||
				failed[0].Payload.Reason == model.PassSubjectReasonFail {
				t.Errorf("the failed rollup published %v for %s; want one failure with its run ID, without deciding the individual check", eventLines(failed), check)
			}
			prior := before[check]
			if state, held := publishedRow(t, rig.database, rig.issue, ciLaneFedRepo, ciLaneFedHead, check); !held ||
				state.state != prior.state || state.reason != prior.reason || !slices.Equal(state.roles, prior.roles) {
				t.Errorf("the rollup failure changed standing for %s: before=%+v after=%+v (held=%t)", check, prior, state, held)
			}
		}
		job(ciLaneFedRunID, rollup, "completed")
		lane.settle("a repeat of the same rollup failure")
		events = settleOwed(t, rig)
		for _, check := range checks {
			if repeated := eventsOfCheck(events, check, ciLaneFedHead); len(repeated) != 0 {
				t.Errorf("the repeated rollup failure published %v for %s, want no new event", eventLines(repeated), check)
			}
		}
	})
	t.Run("a distinct failed run publishes even when standing is unchanged", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
		pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		for _, id := range []int64{901, 903} {
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, id, "completed", "failure", ciRunCompletedAt)
			events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
			if len(events) != 1 || events[0].state() != model.PassStandsNo ||
				!slices.Equal(events[0].Payload.FailedCIRunIDs, []int64{id}) {
				t.Errorf("failure of run %d at the same head published %v", id, eventLines(events))
			}
		}
	})
	t.Run("a passing mapped job is not evidence for the failure notice", func(t *testing.T) {
		t.Parallel()
		const passingName = "go / unit"
		rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="ci"`, "Run the suite.")+
			"\n"+checkStatesBlock("k4", ciCheckOrdinary+` ci_check="unit"`, "Run the individual check."))
		writeHead(t, rig.database, ciLaneFedRepo, ciLaneFedNumber, ciLaneFedHead, "open", rig.issue)
		storeCIChecksMap(t, rig.database, ciLaneFedRepo, ciMapCommit, nil, nil, map[string][]string{"unit": {"ci", passingName}})
		lane := newCILaneFedRig(t, rig.database.Pool)
		rollup := ciLaneFedFailedRun()
		rollup["check_run"].(map[string]any)["name"] = "ci"
		passed := ciLaneFedFailedRun()
		passedRun := passed["check_run"].(map[string]any)
		passedRun["id"], passedRun["name"], passedRun["conclusion"] = ciLaneFedRunID+1, passingName, "success"
		suite := ciLaneFedSuite()
		suite["check_suite"].(map[string]any)["latest_check_runs_count"] = 2
		lane.deliver("check_run", rollup)
		lane.deliver("check_run", passed)
		lane.deliver("check_suite", suite)
		lane.deliver("workflow_run", ciLaneFedWorkflowRun())
		lane.settle("the failed rollup and passing individual job")
		events := settleOwed(t, rig)
		for _, check := range []string{"k3", "k4"} {
			got := eventsOfCheck(events, check, ciLaneFedHead)
			if len(got) != 1 || got[0].Payload.CICase != ciCaseFailure {
				t.Fatalf("check %s: want one failure event, got %v", check, eventLines(got))
			}
			payload := got[0].Payload
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var notice struct {
				RunIDs []int64 `json:"failed_ci_run_ids"`
			}
			if err := json.Unmarshal(encoded, &notice); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(notice.RunIDs, []int64{ciLaneFedRunID}) {
				t.Errorf("check %s: notice named run IDs %v, want only %d; results=%v", check, notice.RunIDs, ciLaneFedRunID, payload.Results)
			}
			if check == "k4" && (*payload.State != model.PassStandsYes ||
				!slices.Equal(payload.Results, []string{fmt.Sprintf("ci-run:%d", ciLaneFedRunID+1)})) {
				t.Errorf("the mapped check must count only the individual pass; got state=%s results=%v", *payload.State, payload.Results)
			}
		}
	})
}

// TestTheSettlerTakesCIResultsFromDispatchsRecordAlone: the settler reads each CI job's result
// from Dispatch's CI record of the head (cievents.Read), with the server's GitHub client a
// stand-in that logs every request, answers 500 and fails the test on any.
//
//  1. The record of H1 holds the run of k3's job concluded with success before the settler's first
//     settle, as at the deploy: that settle publishes k3 at H1 yes, from ci, with CI case success.
//     1a. Runs stored under two spellings of the repository's name, the row's and GitHub's, are one
//     head's: a success under GitHub's case beside another job's run under the row's is yes; a
//     success under the row's case and a newer run's failure under GitHub's is no for fail.
//     1b. A push this deploy's intake never delivered makes no former head: once a build before this
//     one has acknowledged the push that made H1 the head, the intake's start publishes H1's
//     states and records no former head of #70; a push after it records H1 as a former head, keeps
//     H1's states published and publishes H2's.
//  2. #70 at H4 holds k3's run in progress and its terminal event is withheld: k3 is no for
//     not_completed, and a later settle publishes no yes. The CI lane then brings the terminal
//     success, its batch marks ACME-1 once, and the settle that follows publishes yes.
//
// In every case the server's stand-in logs no request. Its cases that publish a state fail at a
// settler that appends no check.state_changed; with the writer of these deliveries calling no
// cievents.MarkOwed, case 2 fails at the batch's mark; with the record read under the row's
// spelling alone, 1a's cases read absent and yes.
func TestTheSettlerTakesCIResultsFromDispatchsRecordAlone(t *testing.T) {
	t.Parallel()
	t.Run("1 a result the record holds before the first settle", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		after := lastEventID(t, rig.database)
		passed := make(chan struct{})
		waits := 0
		rig.served.checkStatesHooks.waiting = func(time.Time, bool) {
			waits++
			if waits == 2 {
				close(passed)
			}
		}
		leases, err := rig.callers.For("startup check states")
		if err != nil {
			t.Fatalf("reserve the startup loop's lease connection: %v", err)
		}
		background := rig.served.background()
		stop := runCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) {
			background.RunCheckStates(ctx, leases, wake)
		}, nil)
		testwait.Receive(t, "the initial background pass to end with no wake", passed)
		stop()
		wantCISuccess(t, "the initial background pass", eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k3", eachHeadH1), eachHeadH1)
	})
	t.Run("1a two spellings of one head's repository", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			write  func(rig *checkStatesRig)
			want   stateWant
			ciCase string
		}{
			{
				name: "a success under GitHub's case beside another job's run under the row's",
				write: func(rig *checkStatesRig) {
					rig.ci.webhook("acme/widgets", eachHeadH1, "lint", 700, "completed", "success", ciRunCompletedAt)
					rig.ci.webhook("Acme/Widgets", eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
				},
				want: stateWant{"k3", eachHeadH1, "yes", ""}, ciCase: "success",
			},
			{
				name: "a success under the row's case, then a newer run's failure under GitHub's",
				write: func(rig *checkStatesRig) {
					rig.ci.webhook("acme/widgets", eachHeadH1, checkStatesJob, 701, "completed", "success", "2026-12-01T09:00:00Z")
					rig.ci.webhook("Acme/Widgets", eachHeadH1, checkStatesJob, 702, "completed", "failure", "2026-12-01T09:05:00Z")
				},
				want: stateWant{"k3", eachHeadH1, "no", "fail"}, ciCase: "failure",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newCheckStatesRig(t, checkStatesWithCI)
				row.write(rig)
				writeHead(t, rig.database, "acme/widgets", 70, eachHeadH1, "open", rig.issue)
				events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
				wantEvents(t, row.name, events, row.want)
				if events[0].Payload.CICase != row.ciCase {
					t.Fatalf("%s: k3 at H1 has ci_case %q, want %q", row.name, events[0].Payload.CICase, row.ciCase)
				}
			})
		}
	})
	t.Run("1b no former head from before the deploy", func(t *testing.T) {
		t.Parallel()
		const formerH0 = "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"
		rig := newCheckStatesIntakeRig(t, checkStatesWithCI)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", formerH0, "")
		storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", eachHeadH1, "")
		letGo := rig.holderBefore(t)
		before := rig.pushed(t, 70, formerH0, eachHeadH1, rig.issue, time.Now().Add(-time.Hour))
		rig.awaitAcked(t, before, "the holder before acknowledging the pre-deploy push")
		letGo()
		rig.startIntake(t, rig.issue)
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "yes" {
			t.Fatalf("k1 at H1 after the first start is %+v (held %v), want yes", row, held)
		}
		if formers := rig.formerHeads(t, 70); len(formers) != 0 {
			t.Fatalf("#70 has the former heads %v after the first start, want none: no push of this deploy named one", formers)
		}
		if at := eventsAt(checkStateEventsAfter(t, rig.database, 0), ciJobRepository, formerH0); len(at) != 0 {
			t.Fatalf("the first start published %v at H0, want nothing", eventLines(at))
		}
		after := rig.pushed(t, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now().Add(time.Minute))
		rig.awaitAcked(t, after, "the intake acknowledging the push after the deploy")
		if formers := rig.formerHeads(t, 70); !slices.Equal(formers, []string{eachHeadH1}) {
			t.Fatalf("#70 has the former heads %v after a push of this deploy, want H1", formers)
		}
		events := settleOwed(t, rig.checkStatesRig)
		if at := eventsAt(events, ciJobRepository, eachHeadH1); len(at) != 0 {
			t.Fatalf("the push published %v at H1, want nothing: its states stay published", eventLines(at))
		}
		if at := eventsAt(events, ciJobRepository, eachHeadH2); len(at) == 0 {
			t.Fatal("the push published nothing at H2")
		}
	})
	t.Run("2 a late terminal event", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		rig.ci.webhook(ciJobRepository, eachHeadH4, checkStatesJob, 941, "in_progress", "", "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH4, "open", rig.issue)
		wantEvents(t, "k3 at H4 while its run goes on", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH4),
			stateWant{"k3", eachHeadH4, "no", "no_result"})
		rig.owe(t, rig.issue)
		if events := settleOwed(t, rig); len(events) != 0 {
			t.Fatalf("a settle while the terminal event is withheld published %v, want nothing", eventLines(events))
		}
		rig.ci.webhook(ciJobRepository, eachHeadH4, checkStatesJob, 941, "completed", "success", ciRunCompletedAt)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 1 {
			t.Fatalf("the batch of the late terminal event at H4 left %d marks of %s, want 1", marks, rig.issue)
		}
		wantCISuccess(t, "the settle after the late event", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH4), eachHeadH4)
	})
}

// TestALaneBatchThatChangesAHeadMarksTheIssuesThere: #70 of the rig's repository is open at H1,
// attributed to ACME-1 and linked by a second issue, whose own repository is another. k3's run at
// H1 is in progress, and the settler published k3 there no for not_completed. A batch of the CI
// lane that concludes the run with success, applied as the intake applies one (the build's
// handlers, then cievents.MarkOwed in the batch's transaction), marks ACME-1 and the linking issue
// owed, one mark each, and the settle that reads them publishes k3 at H1 yes, from ci, with no
// request to GitHub. The same delivery again is a batch that changes nothing the record serves, and
// marks no issue. Mutants: cieventstest.Writer calls no MarkOwed, or check_states_owe_commit marks
// nothing (no mark after the batch, and k3 stays no); MarkOwed marks a head whose served facts did
// not change (a mark after the same delivery again). Tests in delivery mutate the CI intake's call.
func TestALaneBatchThatChangesAHeadMarksTheIssuesThere(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	linked := rig.fileIssue(t, "A change that links the pull request")
	rig.exec(t, `update issues set repo = 'acme/docs' where key = $1`, linked)
	rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		linked, "https://github.com/"+ciJobRepository+"/pull/70")
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 701, "in_progress", "", "")
	wantEvents(t, "k3 at H1 while its run goes on", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "no", "no_result"})
	if left := dueMarks(t, rig.database); left != 0 {
		t.Fatalf("%d marks are left before the batch, want none", left)
	}

	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
	if attributed, links := dueMarksHeld(t, rig.database, rig.issue), dueMarksHeld(t, rig.database, linked); attributed != 1 || links != 1 {
		t.Fatalf("the batch that concluded k3's run left %d marks of %s and %d of %s, want one each", attributed, rig.issue, links, linked)
	}
	wantCISuccess(t, "the settle of the batch's marks", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
	if logged := rig.github.logged(); len(logged) != 0 {
		t.Fatalf("the settle asked GitHub %v, want nothing", logged)
	}

	rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 701, 701, "completed", "success", "", ciRunCompletedAt)
	if marks := dueMarks(t, rig.database); marks != 0 {
		t.Fatalf("the same delivery again left %d marks, want none: it changed nothing the record serves", marks)
	}
}

func TestListenerSettlementSupersedesAnOpenHeadWithoutAResultsRead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesIntakeRig(t, checkStatesWithTwoJobs)
	records := &listenerBridgeFixture{repository: ciJobRepository, commit: eachHeadH1}
	handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{
		store: rig.database, stagedCI: true, ciRecords: records,
	})
	rig.settler = rig.settlerOf(t, deps, "legacy listener supersession", checkStatesHooks{})
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	owner, repo, _ := strings.Cut(ciJobRepository, "/")
	jobA := cistore.Check{Name: checkStatesJob, CheckRunID: 901, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: ciRunCompletedAt}
	state := cistore.State{Owner: owner, Repo: repo, Number: "70", SHA: eachHeadH1, Generation: 1,
		Checks: map[string]cistore.Check{contracts.CheckNameKey(checkStatesJob): jobA}}
	state.SettledHash = state.Hash()
	records.set(state, true, nil)
	rig.startIntake(t, rig.issue)
	id := recordCheckStatesFallback(t, handler, rig.checkStatesRig)

	stale := state
	stale.SettledHash = strings.Repeat("0", len(state.SettledHash))
	folded := state
	folded.HeadRecords = []cistore.State{state, stale}
	records.set(folded, true, nil)
	rig.owe(t, rig.issue)
	settleOwed(t, rig.checkStatesRig)
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state != "unknown" || row.ciCase != ciCaseReadFailed {
		t.Fatalf("published state with a stale listener hash: %+v (held=%t), want unread", row, held)
	}
	wantCheckStatesSupersession(t, rig.checkStatesRig, id, ciNeverSuperseded)

	state.Generation++
	jobB := cistore.Check{Name: checkStatesJobB, CheckRunID: 902, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "failure", ObservedAt: ciRunCompletedAt}
	state.Checks = map[string]cistore.Check{contracts.CheckNameKey(checkStatesJob): jobA, contracts.CheckNameKey(checkStatesJobB): jobB}
	state.SettledHash = state.Hash()
	records.set(state, true, nil)
	payload, err := json.Marshal(cistore.SummaryOf(state))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := rig.publisher.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: t.Name(), Source: "github", SourceEventID: t.Name(), TraceID: t.Name(),
		Topic: contracts.GithubSubject(owner, repo, "pr.70.checks"), Payload: string(payload), IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("publish the listener settlement: %v", err)
	}
	rig.awaitAcked(t, stored.Sequence, "intake of the listener settlement")
	requireCheckStatesCIFailure(t, rig.checkStatesRig, id)
}

func TestEventFedCIQueuesAndSupersedesAnOpenHeadWithoutAResultsRead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	id := recordCheckStatesFallback(t, rig.handler, rig)

	rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJobB, 902, 902, "queued", "", ciRunStartedAt, "")
	rig.ci.workflowRun(ciJobRepository, eachHeadH1, 902, ciWorkflowPath, "schedule", 902, 1, ciAttemptStartedAt)
	recorded, err := rig.settler.evidence.Read(t.Context(), ciJobRepository, eachHeadH1)
	if err != nil {
		t.Fatal(err)
	}
	at := delivery.NewestHead{Repo: ciJobRepository, HeadSHA: eachHeadH1, Number: 70}
	selected, _ := ciSelect(recorded, rig.settler.dispatch, cichecks.Map{}, []string{checkStatesJobB}, true, at)
	if !eventAbsenceVerified(recorded) || selected[checkStatesJobB].Case != cichecks.CaseAbsent {
		t.Fatalf("ordinary selection with the filtered queued run: %+v, want absent from a complete record", selected[checkStatesJobB])
	}
	settleOwed(t, rig)
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state == "yes" || row.ciCase == ciCaseAbsent {
		t.Fatalf("published state while job B is queued: %+v (held=%t), want the fallback not to count", row, held)
	}
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJobB, 903, "completed", "failure", ciRunCompletedAt)
	requireCheckStatesCIFailure(t, rig, id)
}

func TestACISupersessionOfAHolderThatLostItsLeaseIsNotStored(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	id := recordCheckStatesFallback(t, rig.handler, rig)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJobB, 902, "completed", "failure", ciRunCompletedAt)

	held := newHoldOnce(t)
	rig.settler.hooks.afterMarks = held.hook
	settled := make(chan [3]bool, 1)
	ctx := poolguard.WithTransactionTracking(t.Context())
	go func() {
		ran, failed, owed := rig.settler.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	held.await(t, "the former holder's settle")
	pool, lease := rig.database.Pool, checkStatesLeasePrefix+rig.issue
	dutytest.LoseLease(t, pool, lease)
	if _, err := duty.AdvanceGeneration(t.Context(), pool, lease); err != nil {
		t.Fatalf("the successor's take of the lease: %v", err)
	}
	held.release()
	if outcome := testwait.Receive(t, "the former holder's settle", settled); outcome != [3]bool{false, true, false} {
		t.Fatalf("the former holder's settle answered ran, failed, owed = %v, want a settle its refused write ended", outcome)
	}
	wantCheckStatesSupersession(t, rig, id, ciNeverSuperseded)
	requireCheckStatesCIFailure(t, rig, id)
}

func recordCheckStatesFallback(t *testing.T, handler http.Handler, rig *checkStatesRig) string {
	t.Helper()
	response := recordResult(t, handler, rig.issue, resultBody("k4", "pass", eachHeadH1, map[string]any{"role": "tester"}))
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result while job B is absent: %d %s", response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	settleOwed(t, rig)
	wantCheckStatesSupersession(t, rig, id, ciNeverSuperseded)
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state != "yes" || row.ciCase != "" {
		t.Fatalf("published state before job B appears: %+v (held=%t), want a pass from the verified absence", row, held)
	}
	return id
}

func wantCheckStatesSupersession(t *testing.T, rig *checkStatesRig, id string, want ciSupersession) {
	t.Helper()
	var value int16
	if err := rig.database.Pool.QueryRow(t.Context(), `select ci_superseded from check_results where id=$1::uuid`, id).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if got := ciSupersession(value); got != want {
		t.Fatalf("stored supersession=%d, want %d", got, want)
	}
}

func requireCheckStatesCIFailure(t *testing.T, rig *checkStatesRig, id string) {
	t.Helper()
	if marks := dueMarksHeld(t, rig.database, rig.issue); marks == 0 {
		t.Fatal("the CI delivery left no mark for the open head")
	}
	settleOwed(t, rig)
	wantCheckStatesSupersession(t, rig, id, ciSupersededFailure)
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state != "no" || row.ciCase != ciCaseFailure {
		t.Errorf("published state after job B: %+v (held=%t), want the CI failure", row, held)
	}
}

// TestTheSettlerReadsUnreadOnlyTheNamesAGapTouches: k3 names job A and k4 job B, and #70 is open
// at H1. Dispatch's CI record holds job A's success in a whole suite of its own, and job B's
// success in suite 9002, which it holds no completion of: a gap of that suite, which touches the
// names of its runs and every name the head does not hold, job A's not among them. The settle
// publishes k3 yes from job A's run and k4 unknown for read_failed, its detail naming suite 9002.
// Once the suite's workflow run and completion land, their batch marks ACME-1, and the settle
// publishes k4 yes and leaves k3 as it was. Mutant: the gap read as a mark of the whole head (k3
// unknown for read_failed too).
func TestTheSettlerReadsUnreadOnlyTheNamesAGapTouches(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJobB, 902, 9002, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	events := settleOwed(t, rig)
	wantCISuccess(t, "job A's run, which no gap touches", eventsOfCheck(events, "k3", eachHeadH1), eachHeadH1)
	wantEvents(t, "job B's run in a suite the record holds no completion of", eventsOfCheck(events, "k4", eachHeadH1),
		stateWant{"k4", eachHeadH1, "unknown", "read_failed"})
	answers, err := checkStatesCIAt(t.Context(), cievents.StoreReader{Queryer: rig.database.Pool}, cievents.DispatchChecks{},
		checkStateHead{repo: ciJobRepository, sha: eachHeadH1, pullRequests: []checkStatePullRequest{{number: 70}},
			checks: []displaymodel.CheckBlock{stateCheckBlock("k3", checkStatesJob), stateCheckBlock("k4", checkStatesJobB)}})
	if err != nil {
		t.Fatalf("the settler's read of H1: %v", err)
	}
	if ci := answers["k3"].ci; ci.Case != "success" {
		t.Fatalf("k3 reads %s/%s %q, want job A's success", ci.State, ci.Case, ci.Detail)
	}
	if ci := answers["k4"].ci; ci.State != model.CIStateUnread || ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "9002") {
		t.Fatalf("k4 reads %s/%s %q, want unread for read_failed naming suite 9002", ci.State, ci.Case, ci.Detail)
	}

	rig.ci.workflowRun(ciJobRepository, eachHeadH1, 9002, ".github/workflows/integration.yaml", "pull_request", 79002, 1, ciAttemptStartedAt)
	if marks := dueMarksHeld(t, rig.database, rig.issue); marks == 0 {
		t.Fatalf("the batch of suite 9002's completion left no mark of %s", rig.issue)
	}
	events = settleOwed(t, rig)
	wantEvents(t, "suite 9002's completion landed", eventsOfCheck(events, "k4", eachHeadH1), stateWant{"k4", eachHeadH1, "yes", ""})
	if k3 := eventsOfCheck(events, "k3", eachHeadH1); len(k3) != 0 {
		t.Fatalf("suite 9002's completion moved k3: %v, want it as it was", eventLines(k3))
	}
}

// TestTheSettlerReadsEveryCheckUnreadAtAHeadWithNoRow: k3 names job A and k4 job B, and #70 is
// open at H1, of which Dispatch's CI record holds no row: no GitHub delivery, repair or backfill
// answer of its CI has reached Dispatch. The settle publishes k3 and k4 unknown for read_failed,
// each detail saying the record holds no row of the head, and leaves no mark, since no read failed:
// the lane's first batch at H1 marks the issue. That batch, job A's success, marks ACME-1, and the
// settle publishes k3 yes and k4 no for absent: a head the record holds names no run of job B.
// Mutant: a head with no row read as a head with no runs (k3 and k4 no for absent at once).
func TestTheSettlerReadsEveryCheckUnreadAtAHeadWithNoRow(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	events := settleOwed(t, rig)
	for _, check := range []string{"k3", "k4"} {
		at := eventsOfCheck(events, check, eachHeadH1)
		wantEvents(t, check+" at a head with no row", at, stateWant{check, eachHeadH1, "unknown", "read_failed"})
		if at[0].Payload.CICase != ciCaseReadFailed {
			t.Fatalf("%s at a head with no row has ci_case %q, want %s", check, at[0].Payload.CICase, ciCaseReadFailed)
		}
	}
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the settle of a head with no row left %d marks of %s, want none: no read failed", left, rig.issue)
	}
	answers, err := checkStatesCIAt(t.Context(), cievents.StoreReader{Queryer: rig.database.Pool}, cievents.DispatchChecks{},
		checkStateHead{repo: ciJobRepository, sha: eachHeadH1, pullRequests: []checkStatePullRequest{{number: 70}},
			checks: []displaymodel.CheckBlock{stateCheckBlock("k3", checkStatesJob), stateCheckBlock("k4", checkStatesJobB)}})
	if err != nil {
		t.Fatalf("the settler's read of H1: %v", err)
	}
	for _, check := range []string{"k3", "k4"} {
		if ci := answers[check].ci; ci.State != model.CIStateUnread || ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "no row") {
			t.Fatalf("%s reads %s/%s %q, want unread for read_failed saying the record holds no row of H1", check, ci.State, ci.Case, ci.Detail)
		}
	}

	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	if marks := dueMarksHeld(t, rig.database, rig.issue); marks == 0 {
		t.Fatalf("the lane's first batch at H1 left no mark of %s", rig.issue)
	}
	events = settleOwed(t, rig)
	wantCISuccess(t, "job A's success", eventsOfCheck(events, "k3", eachHeadH1), eachHeadH1)
	wantEvents(t, "job B, which the head does not hold", eventsOfCheck(events, "k4", eachHeadH1), stateWant{"k4", eachHeadH1, "no", "no_result"})
	if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); row.ciCase != ciCaseAbsent {
		t.Fatalf("k4 at H1 has ci_case %q once the head holds a row, want %s", row.ciCase, ciCaseAbsent)
	}
}

// A parent's pull request Dispatch keeps under the parent's own repository (acme-upstream/widgets)
// and reads as the commit of the fork it was learned through (read_via, the rig's repository) is
// settled by the row's own key, while its CI record is the fork's, under the commit's repository:
//
//   - a: a batch of the CI lane at the fork's commit marks the issue the parent's row is attributed
//     to, through the row's read_via (check_states_owe_commit), and the settle publishes k3 yes at
//     the subject, the fork's commit, naming the parent's pull request;
//   - b: the former heads of an open parent pull request are read by the row's own key, and their
//     subject is the commit of the fork, carrying the row's key beside its number.
//
// Mutants: the batch's mark reads no read_via (no mark, k3 stays unknown); the former heads'
// statement reads the subject's repository (no subject at the former head); a former head's
// subject counts as current (b, its current flag); a subject's pull request carries no row key (b).
func TestAParentHeadsSettleReadsItsRowByItsOwnKey(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, checkStatesWithCI)
	writeHead(t, rig.database, parent, 70, eachHeadH3, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $2 where repo = $1 and number = 70`, parent, ciJobRepository)
	wantEvents(t, "the fork's commit with no row", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH3), stateWant{"k3", eachHeadH3, "unknown", "read_failed"})

	t.Run("a a batch at the fork's commit", func(t *testing.T) {
		rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks == 0 {
			t.Fatalf("the batch at %s's commit left no mark of %s, whose %s#70 reads it through read_via", ciJobRepository, rig.issue, parent)
		}
		events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH3)
		wantCISuccess(t, "the fork's success", events, eachHeadH3)
		if events[0].Payload.Repo != ciJobRepository || !slices.Equal(events[0].Payload.PullRequests, []int{70}) {
			t.Fatalf("k3's event names %s %v, want the fork's %s and the parent's #70", events[0].Payload.Repo, events[0].Payload.PullRequests, ciJobRepository)
		}
	})

	t.Run("b the former heads of an open parent pull request", func(t *testing.T) {
		const formerH5 = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
		rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`, parent, formerH5)

		subjects, err := checkStateSubjects(t.Context(), rig.settler.pool, []delivery.AttributedHead{{
			Repo: ciJobRepository, PullRepo: parent, Number: 70, HeadSHA: eachHeadH3, Open: true,
		}})
		if err != nil {
			t.Fatalf("read the subjects of %s#70: %v", parent, err)
		}
		want := map[string]struct {
			pull    checkStatePullRequest
			current bool
		}{
			formerH5:   {checkStatePullRequest{number: 70, isFormer: true, rowRepo: parent}, false},
			eachHeadH3: {checkStatePullRequest{number: 70, isFormer: false, rowRepo: parent}, true},
		}
		seen := map[string]bool{}
		for _, subject := range subjects {
			wanted, held := want[subject.head]
			if !held || seen[subject.head] || subject.repo != ciJobRepository || subject.current != wanted.current ||
				len(subject.pullRequests) != 1 || subject.pullRequests[0] != wanted.pull {
				t.Errorf("a subject of %s#70 = %+v, want one subject at each of %s (current) and %s (former), the commit of %s holding %+v, current %v",
					parent, subject, eachHeadH3, formerH5, ciJobRepository, wanted.pull, wanted.current)
			}
			seen[subject.head] = true
		}
		if len(seen) != len(want) {
			t.Errorf("the subjects of %s#70 = %+v, want one at its head %s and one at its former head %s", parent, subjects, eachHeadH3, formerH5)
		}
	})
}

// TestTheSettlerReadsSharedCIOnce: #70 of the rig's repository and #70 of its parent,
// acme-upstream/widgets, which Dispatch reads through the fork (read_via), are open at one commit
// H1 and attributed to ACME-1, so one subject holds two pull request rows of one number. The settle
// reads Dispatch's CI record of H1 once and publishes k3 at H1 yes, naming #70 once. Mutants: a
// read for each pull request row (two reads); a head's pull requests not folded by number ([70 70]).
func TestTheSettlerReadsSharedCIOnce(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, checkStatesWithCI)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, ciJobRepository, parent)

	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	counting := &countingCIReader{reader: cievents.StoreReader{Queryer: rig.database.Pool}}
	rig.settler.evidence = counting
	events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)

	if reads := counting.reads.Load(); reads != 1 {
		t.Errorf("settling the shared head read %d CI records, want 1", reads)
	}
	wantCISuccess(t, "k3 at the shared head", events, eachHeadH1)
	if !slices.Equal(events[0].Payload.PullRequests, []int{70}) {
		t.Errorf("k3's event at the shared head names the pull requests %v, want [70]", events[0].Payload.PullRequests)
	}
}

func TestTheSettlerReadsSharedCIOnceAndStoresExpiryOnBothPullRequestRows(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newLegacyCheckStatesRig(t, checkStatesWithCI, false)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, ciJobRepository, parent)
	_, want := rig.legacySuccess(t, ciJobRepository, eachHeadH1, checkStatesJob, 901)
	counting := &countingLegacyCIReader{CIRecords: rig.settler.legacyCI}
	rig.settler.legacyCI = counting
	settleOwed(t, rig.checkStatesRig)
	if counting.reads != 1 {
		t.Errorf("settling the shared head read %d legacy CI records, want 1", counting.reads)
	}
	for _, repo := range []string{parent, ciJobRepository} {
		var stored *time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads
			where repo = $1 and number = 70 and head_sha = $2`, repo, eachHeadH1).Scan(&stored); err != nil {
			t.Fatalf("read the deadline of %s#70: %v", repo, err)
		}
		if stored == nil || stored.Sub(want).Abs() > time.Microsecond {
			t.Errorf("%s#70's ci_record_expires_at = %v, want the shared record's expiry %s", repo, stored, want)
		}
	}
}

type countingLegacyCIReader struct {
	delivery.CIRecords
	reads int
}

func (r *countingLegacyCIReader) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	r.reads++
	return r.CIRecords.Head(ctx, owner, repo, number, sha)
}

type legacyCheckStatesRig struct {
	*checkStatesRig
	listener *cistore.Store
	bucket   jetstream.KeyValue
	stream   jetstream.Stream
}

func newLegacyCheckStatesRig(t *testing.T, verification string, currentHeadExpiry bool) *legacyCheckStatesRig {
	t.Helper()
	rig := newCheckStatesRig(t, verification)
	_, uri := testnats.Start(t)
	conn := bustest.Fixture(testnats.Connect(t, uri))
	testcleanup.Add(t, conn.Close)
	ctx := testnats.Context(t)
	listener, err := cistore.Open(ctx, conn, logging.New("listener"), cistore.WithReplicas(1), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	if err := listener.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the listener's CI cache: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("bind the legacy reader's JetStream: %v", err)
	}
	reader, err := cistore.OpenReader(conn, js, cistore.WithSettlerLookup(), cistore.WithReaderClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the settler's legacy CI reader: %v", err)
	}
	kv, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("bind the legacy CI fixture's JetStream: %v", err)
	}
	bucket, err := kv.KeyValue(ctx, bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the legacy CI bucket: %v", err)
	}
	stream, err := kv.Stream(ctx, "KV_"+bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the legacy CI bucket's stream: %v", err)
	}
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: rig.database, stagedCI: true, ciRecords: reader, checkStatesCurrentHeadExpiry: currentHeadExpiry,
	})
	rig.settler = rig.settlerOf(t, served.deps, "staged CI check states", checkStatesHooks{})
	return &legacyCheckStatesRig{checkStatesRig: rig, listener: listener, bucket: bucket, stream: stream}
}

func (r *legacyCheckStatesRig) legacySuccess(t *testing.T, repository, sha, job string, id uint64) (string, time.Time) {
	t.Helper()
	const number = "70"
	owner, repo, _ := strings.Cut(repository, "/")
	ctx := testnats.Context(t)
	if err := r.listener.Record(ctx, contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: sha, CheckName: contracts.CheckNameKey(job),
		CheckRunID: id, Status: "completed", Conclusion: "success", ObservedAt: ciRunCompletedAt,
	}); err != nil {
		t.Fatalf("record the legacy success of %s: %v", job, err)
	}
	key := cistore.Key(owner, repo, number, sha)
	entry, err := r.bucket.Get(ctx, key)
	if err != nil {
		t.Fatalf("read the legacy key %s: %v", key, err)
	}
	return key, entry.Created().Add(bus.CIStateBucketMaxAge)
}

func TestALegacyCIExpiryOfAHolderThatLostItsLeaseIsNotStored(t *testing.T) {
	t.Parallel()
	rig := newLegacyCheckStatesRig(t, checkStatesWithCI, true)
	pool, lease := rig.database.Pool, checkStatesLeasePrefix+rig.issue
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	rig.legacySuccess(t, ciJobRepository, eachHeadH1, checkStatesJob, 7)
	stored := func() *time.Time {
		t.Helper()
		var expires *time.Time
		if err := pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads
			where repo = $1 and number = 70`, ciJobRepository).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		return expires
	}
	held := newHoldOnce(t)
	rig.settler.hooks.afterMarks = held.hook
	settled := make(chan [3]bool, 1)
	ctx := poolguard.WithTransactionTracking(t.Context())
	go func() {
		ran, failed, owed := rig.settler.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	held.await(t, "the former holder's settle")
	dutytest.LoseLease(t, pool, lease)
	if _, err := duty.AdvanceGeneration(t.Context(), pool, lease); err != nil {
		t.Fatalf("the successor's take of the lease: %v", err)
	}
	held.release()
	if outcome := testwait.Receive(t, "the former holder's settle", settled); outcome != [3]bool{false, true, false} {
		t.Fatalf("the former holder's settle answered ran, failed, owed = %v, want a settle its refused write ended", outcome)
	}
	if expires := stored(); expires != nil {
		t.Fatalf("the former holder stored the legacy record's expiry %s after a successor took its lease", expires)
	}
	settleOwed(t, rig.checkStatesRig)
	if stored() == nil {
		t.Fatal("control: a settle that holds its lease stored no expiry of the legacy record")
	}
}

func TestCheckStatesSwitchAndRollbackUseOnlyTheSelectedCIRecord(t *testing.T) {
	t.Parallel()
	rig := newLegacyCheckStatesRig(t, checkStatesWithTwoJobs, false)
	pool := rig.database.Pool
	ctx := t.Context()
	const generation = int64(1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.legacySuccess(t, ciJobRepository, eachHeadH1, checkStatesJob, 900)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "failure", ciRunCompletedAt)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJobB, 902, "completed", "success", ciRunCompletedAt)
	wantLegacy := func(phase string) {
		t.Helper()
		wantPublished(t, phase, rig.checkStatesRig, "k3", ciJobRepository, eachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})
		wantPublished(t, phase, rig.checkStatesRig, "k4", ciJobRepository, eachHeadH1, stateAt{state: "no", reason: "no_result", ciCase: ciCaseAbsent})
	}
	settleOwed(t, rig.checkStatesRig)
	wantLegacy("before the switch")

	if err := cievents.SetServing(ctx, pool, generation, true); !errors.Is(err, cievents.ErrServingRefused) {
		t.Fatalf("switch without a full backfill: %v, want refusal", err)
	}
	rig.exec(t, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		select $2, 0, stream_epoch, stream_seq, now(), now() from ci_lane_controls where generation = $1
		on conflict (durable, worker) do update set stream_epoch = excluded.stream_epoch`, generation, bus.DispatchCIDurable)
	if err := cievents.RecordFullBackfill(ctx, pool, generation, bus.DispatchCIDurable); err != nil {
		t.Fatalf("seed the backfill against the legacy cursor: %v", err)
	}
	if err := cievents.SetServing(ctx, pool, generation, true); !errors.Is(err, cievents.ErrServingRefused) {
		t.Fatalf("a matching legacy cursor cannot prove the dedicated notification intake's progress: %v", err)
	}
	switchTo := func(next int64) {
		t.Helper()
		rig.exec(t, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
			select $2, 0, stream_epoch, stream_seq, now(), now() from ci_lane_controls where generation = $1
			on conflict (durable, worker) do update set stream_epoch = excluded.stream_epoch, last_applied_seq = excluded.last_applied_seq,
				last_applied_published_at = excluded.last_applied_published_at, last_commit_at = excluded.last_commit_at`, next, bus.DispatchCINotificationsDurable)
		if err := cievents.RecordFullBackfill(ctx, pool, next, bus.DispatchCINotificationsDurable); err != nil {
			t.Fatalf("record the completed backfill for generation %d: %v", next, err)
		}
		if err := cievents.SetServing(ctx, pool, next, true); err != nil {
			t.Fatalf("switch to event evidence for generation %d: %v", next, err)
		}
	}
	switchTo(generation)
	settleOwed(t, rig.checkStatesRig)
	wantPublished(t, "after the switch", rig.checkStatesRig, "k3", ciJobRepository, eachHeadH1, stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure})
	wantPublished(t, "after the switch", rig.checkStatesRig, "k4", ciJobRepository, eachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})

	if err := cievents.SetServing(ctx, pool, generation, false); err != nil {
		t.Fatalf("roll back to legacy evidence: %v", err)
	}
	settleOwed(t, rig.checkStatesRig)
	wantLegacy("after rollback")

	rig.exec(t, `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (2, 'activate', 'second-activation', 'test', $1, 1, 1, 'lane-control:2:second-activation', '{}')`,
		ciTime(t, ciRunCompletedAt).Add(time.Hour))
	if err := cievents.SetServing(ctx, pool, generation, true); !errors.Is(err, cievents.ErrServingRefused) {
		t.Fatalf("switch using the old generation: %v, want refusal", err)
	}
	switchTo(2)
	settleOwed(t, rig.checkStatesRig)
	for _, check := range []string{"k3", "k4"} {
		wantPublished(t, "after switching to the new generation without coverage at H1", rig.checkStatesRig,
			check, ciJobRepository, eachHeadH1, stateAt{state: "unknown", reason: "read_failed", ciCase: ciCaseReadFailed})
	}
}

func TestCheckStatesLegacyExpiryUsesEachSpellingAndKeepsTheFormerHead(t *testing.T) {
	t.Parallel()
	for _, former := range []bool{false, true} {
		name := "keyless current head"
		if former {
			name = "former head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLegacyCheckStatesRig(t, checkStatesWithCI, !former)
			pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
			if former {
				pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
			}
			firstKey, first := rig.legacySuccess(t, ciJobRepository, eachHeadH1, checkStatesJob, 7)
			lastKey, latest := rig.legacySuccess(t, strings.ToUpper(ciJobRepository), eachHeadH1, "lint", 9)
			if !first.Before(latest) {
				t.Fatalf("the first key expires at %s, want it before the other key at %s", first, latest)
			}
			wantCISuccess(t, "the first key's success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
			if !former {
				var stored time.Time
				if err := rig.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads
					where repo = $1 and number = 70`, ciJobRepository).Scan(&stored); err != nil || stored.Sub(latest).Abs() > time.Microsecond {
					t.Fatalf("the stored legacy expiry is %s (%v), want the later key's expiry %s", stored, err, latest)
				}
			}
			wantExpiryMark := func(when time.Time) {
				t.Helper()
				marks := marksHeld(t, rig.database, rig.issue)
				if len(marks) != 1 || marks[0].dueAt.Sub(when.Add(time.Second)).Abs() > time.Microsecond {
					t.Fatalf("marks after the settle: %+v, want one due a second after the key expires at %s", marks, when)
				}
			}
			wantExpiryMark(first)
			expire := func(key string) {
				t.Helper()
				if err := rig.stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject("$KV."+bus.CIStateBucket+"."+key)); err != nil {
					t.Fatalf("expire legacy key %s: %v", key, err)
				}
				rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
			}
			expire(firstKey)
			settleOwed(t, rig.checkStatesRig)
			wantPublished(t, "after the key holding the success expired", rig.checkStatesRig, "k3", ciJobRepository, eachHeadH1,
				stateAt{state: "no", reason: "no_result", ciCase: ciCaseAbsent})
			wantExpiryMark(latest)
			expire(lastKey)
			settleOwed(t, rig.checkStatesRig)
			wantPublished(t, "after both keys expired", rig.checkStatesRig, "k3", ciJobRepository, eachHeadH1,
				stateAt{state: "unknown", reason: "read_failed", ciCase: ciCaseReadFailed})
			if former && !slices.Equal(computedPullRequests(t, rig.checkStatesRig, ciJobRepository, eachHeadH1), []int{70}) {
				t.Fatal("the legacy expiry removed H1 from the open pull request's former heads")
			}
		})
	}
}
