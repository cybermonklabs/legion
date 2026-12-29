package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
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
// the build's handlers (ciRecordRig): a read that fails answers an error and no states.
// A head the record holds no row of, current or former, is unknown for read_failed,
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
	readErr := errors.New("the CI record's tables do not answer")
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
			reader: failingCIReader{err: readErr}, failed: true},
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
			reader: failingCIReader{err: readErr}, failed: true},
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
		if err != nil {
			if len(answers) != 0 || !errors.Is(err, readErr) {
				t.Fatalf("%s: the read answered %d states and %v, want no states and the injected read error", row.name, len(answers), err)
			}
			pullRequest := "#" + strconv.Itoa(row.prs[0].number)
			if strings.Count(err.Error(), pullRequest) != 1 || !strings.Contains(err.Error(), repo) || !strings.Contains(err.Error(), sha) {
				t.Fatalf("%s: the error %v did not identify %s %s at %s once", row.name, err, repo, pullRequest, sha)
			}
			continue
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
	rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server at the head."))
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	evidence := rig.settler.evidence
	rig.settler.evidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	read := markIDs(marksHeld(t, rig.database, rig.issue))
	began := databaseNow(t, rig.database.Pool)
	failed := settleOwed(t, rig)
	ended := databaseNow(t, rig.database.Pool)
	left := marksHeld(t, rig.database, rig.issue)
	for _, mark := range left {
		if slices.Contains(read, mark.id) {
			t.Fatalf("the settle kept the mark %d it read, want each mark it read deleted", mark.id)
		}
	}
	wantRetryDuring(t, left, began, ended, rig.settler.schedule.retry)
	if len(failed) != 0 {
		t.Errorf("the first, failed CI read published %v, want no events", eventLines(failed))
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k3"); held {
		t.Errorf("the first, failed CI read stored %+v, want no published state", row)
	}

	rig.settler.evidence = evidence
	rig.exec(t, `update check_states_owed set due_at = now() where id = $1`, left[0].id)
	wantCISuccess(t, "the retry is the first completed read", settleOwed(t, rig), eachHeadH1)
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Errorf("the completed read left %d marks, want none", left)
	}
}

func ciMapOutageAtScale(t *testing.T) {
	t.Parallel()
	const heads, checks, firstPR = 10, 80, 70
	const changedPR, changedJob, rerunID = firstPR + 5, 17, 100_000
	checkID := func(job int) string { return fmt.Sprintf("k%d", job) }
	jobName := func(job int) string { return fmt.Sprintf("acme-job-%d", job) }
	var verification strings.Builder
	for job := range checks {
		verification.WriteString(checkStatesBlock(checkID(job), ciCheckOrdinary+` ci_check="`+jobName(job)+`"`, "CI runs "+jobName(job)+"."))
		verification.WriteByte('\n')
	}
	rig := newCheckStatesRig(t, verification.String())
	storeCIChecksMap(t, rig.database, ciJobRepository, ciMapCommit, nil, nil, nil)

	want := make(map[stateWant]bool, heads*checks)
	started, completed := ciTime(t, ciRunStartedAt), ciTime(t, ciRunCompletedAt)
	for number := firstPR; number < firstPR+heads; number++ {
		sha := ciRecordSHA(number)
		writeHead(t, rig.database, ciJobRepository, number, sha, "open", rig.issue)
		runs := make([]cieventstest.Run, checks)
		for job := range runs {
			runs[job] = cieventstest.Run{
				Repo: ciJobRepository, SHA: sha, Name: jobName(job), ID: int64(number*checks + job),
				SuiteID: int64(number), Conclusion: "success", StartedAt: started, CompletedAt: completed,
			}
			want[stateWant{checkID(job), sha, "yes", ""}] = true
		}
		rig.ci.w().Head(runs...)
	}
	baseline := settleOwed(t, rig)
	if len(baseline) != heads*checks {
		t.Fatalf("the baseline published %d check.state_changed events, want %d", len(baseline), heads*checks)
	}
	for _, event := range baseline {
		key := wantOf(event)
		if !want[key] || event.Issue != rig.issue || event.Payload.Repo != ciJobRepository ||
			event.Payload.CICase != "success" || !slices.Equal(event.Payload.Roles, []string{ciResultRole}) || event.Seq <= 0 {
			t.Fatalf("the baseline contained an unexpected or duplicate event: seq=%d, %s", event.Seq, event.line())
		}
		delete(want, key)
	}

	published := func() string {
		t.Helper()
		var count int
		var rows string
		err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(jsonb_agg(to_jsonb(s) order by head_sha, check_block_id), '[]')::text
			from check_states s where issue_key = $1 and repo = $2`,
			rig.issue, ciJobRepository).Scan(&count, &rows)
		if err != nil {
			t.Fatalf("read published states and their event sequences: %v", err)
		}
		if count != heads*checks {
			t.Errorf("found %d published check states, want %d", count, heads*checks)
		}
		return rows
	}
	before := published()
	rig.owe(t, rig.issue)
	restore := failCIMapQuery(t, rig)
	began := databaseNow(t, rig.database.Pool)
	failed := settleOwed(t, rig)
	ended := databaseNow(t, rig.database.Pool)
	afterFailure := published()
	retry := marksHeld(t, rig.database, rig.issue)
	restore()
	wantRetryDuring(t, retry, began, ended, rig.settler.schedule.retry)

	rig.exec(t, `update check_states_owed set due_at = now() where id = $1`, retry[0].id)
	recovered := settleOwed(t, rig)
	afterRecovery := published()
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Errorf("the completed retry left %d marks, want none", left)
	}

	changedSHA := ciRecordSHA(changedPR)
	rig.ci.webhook(ciJobRepository, changedSHA, jobName(changedJob), rerunID, "completed", "failure", completed.Add(5*time.Minute).Format(time.RFC3339))
	changed := settleOwed(t, rig)
	t.Logf("persisted check.state_changed counts: baseline=%d, failed read=%d, unchanged recovery=%d, failed rerun=%d",
		len(baseline), len(failed), len(recovered), len(changed))
	if len(failed) != 0 {
		t.Logf("first event during the failed read: %s", failed[0].line())
	}
	if len(recovered) != 0 {
		t.Logf("first event during recovery: %s", recovered[0].line())
	}
	if got := []int{len(failed), len(recovered), len(changed)}; !slices.Equal(got, []int{0, 0, 1}) {
		t.Errorf("failed read, unchanged recovery, and failed rerun published %v events, want [0 0 1]", got)
	}
	if afterFailure != before {
		t.Error("the failed map read changed published check states or their event sequences")
	}
	if afterRecovery != before {
		t.Error("the unchanged recovery changed published check states or their event sequences")
	}
	wantEvents(t, "one job failed on one head", changed, stateWant{checkID(changedJob), changedSHA, "no", "fail"})
	event := changed[0]
	if event.Issue != rig.issue || event.Payload.Repo != ciJobRepository || event.Payload.CICase != "failure" ||
		!slices.Equal(event.Payload.PullRequests, []int{changedPR}) ||
		!slices.Equal(event.Payload.Results, []string{fmt.Sprintf("ci-run:%d", rerunID)}) {
		t.Errorf("the failed rerun published %s, want the failure on %s#%d", event.Raw, ciJobRepository, changedPR)
	}
	wantPublished(t, "the failed rerun", rig, checkID(changedJob), ciJobRepository, changedSHA,
		stateAt{state: "no", reason: "fail", ciCase: "failure"})

	response := dispatchRequest(t, rig.handler, http.MethodGet,
		fmt.Sprintf("/api/v1/issues/%s/events?after=%d", rig.issue, baseline[len(baseline)-1].Seq), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue event feed: status=%d body=%s", response.Code, response.Body.String())
	}
	var sequences []int
	for _, listed := range decodeBody[[]model.Event](t, response) {
		if listed.Type == model.CheckStateChangedEventType {
			sequences = append(sequences, listed.Seq)
		}
	}
	if len(sequences) != 1 || int64(sequences[0]) != event.Seq {
		t.Errorf("the issue feed page after the baseline has %d check state events, want only event %d", len(sequences), event.Seq)
	}
}

func failCIMapQuery(t *testing.T, rig *checkStatesRig) func() {
	t.Helper()
	rig.exec(t, `alter table ci_check_map_heads rename to ci_check_map_heads_unavailable`)
	return func() {
		t.Helper()
		rig.exec(t, `alter table ci_check_map_heads_unavailable rename to ci_check_map_heads`)
	}
}

func wantLiveCheckReadsDiscloseAFailedCIMapRead(t *testing.T, rig *checkStatesRig) {
	t.Helper()
	handler := newRouteServer(t, rig)

	for _, route := range ciReadsRoutes {
		check := route.checks(t, handler, rig.issue)["k3"]
		if check.CI == nil || check.CI.Case != "success" || check.CI.Commit != eachHeadH1 || check.PassStands.Answer != "yes" {
			t.Errorf("%s before the map failure: ci=%+v, pass_stands=%+v; want yes at %s", route.name, check.CI, check.PassStands, eachHeadH1)
		}
	}

	restore := failCIMapQuery(t, rig)
	defer restore()
	for _, route := range ciReadsRoutes {
		check := route.checks(t, handler, rig.issue)["k3"]
		if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Case != ciCaseReadFailed || check.CI.Commit != eachHeadH1 ||
			!strings.Contains(check.CI.Detail, `relation "ci_check_map_heads" does not exist`) {
			t.Errorf("%s during the map failure: ci=%+v; want the PostgreSQL map error at %s", route.name, check.CI, eachHeadH1)
		}
		subjects := check.PassStands.Subjects
		if check.PassStands.Answer != "unknown" || len(check.Results) != 0 || len(subjects) != 1 ||
			subjects[0].Basis.Commit != eachHeadH1 || subjects[0].Answer != "unknown" || subjects[0].Reason != "read_failed" {
			t.Errorf("%s during the map failure: pass_stands=%+v, results=%+v; want unknown/read_failed at %s and no results",
				route.name, check.PassStands, check.Results, eachHeadH1)
		}
	}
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
		unreadRepo               string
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
			unreadRepo:     gadgets,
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
			if row.unreadRepo != "" {
				rig.settler.evidence = unreadCI{Reader: rig.settler.evidence, repo: row.unreadRepo}
				rig.owe(t, rig.issue)
				wantEvents(t, "one read failed at the shared commit", settleOwed(t, rig))
				wantPublished(t, "one read failed at the shared commit", rig, "k3", widgets, eachHeadH1, row.settlerWidgets)
				wantPublished(t, "one read failed at the shared commit", rig, "k3", gadgets, eachHeadH1, row.settlerG)
			}
		})
	}
}

type unreadCI struct {
	cievents.Reader
	repo, head string
}

func (r unreadCI) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	if (r.repo == "" || repo == r.repo) && (r.head == "" || sha == r.head) {
		return cievents.Head{}, errors.New("the CI record's tables do not answer")
	}
	return r.Reader.Read(ctx, repo, sha)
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
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*bus.Client, error) {
			return bus.Connect([]string{r.uri}, bus.WithName(name))
		},
		Pool:       r.database.Pool,
		Leases:     leases,
		GitHub:     r.served.deps.GitHub,
		Broker:     r.served.deps.Events,
		Attributor: r.served.deps.Attributor,
	})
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
// published no. Once the holder lets go, this build's intake takes the durable over, and the marking its
// bind starts (cievents.MarkOpenHeadsOwed) marks ACME-1, and the settle publishes k3 at H1 yes,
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
	jobA := cistore.Check{Name: checkStatesJob, CheckRunID: 901, AppID: contracts.GithubActionsAppID, SuiteID: "100",
		Status: "completed", Conclusion: "success", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt, ObservedAt: ciRunCompletedAt}
	state := cistore.State{Owner: owner, Repo: repo, Number: "70", SHA: eachHeadH1, Generation: 1, RunsWhole: true,
		Checks: map[string]cistore.Check{contracts.CheckNameKey(checkStatesJob): jobA}, SuiteFacts: bridgeSuiteFacts()}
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
	jobB := cistore.Check{Name: checkStatesJobB, CheckRunID: 902, AppID: contracts.GithubActionsAppID, SuiteID: "100",
		Status: "completed", Conclusion: "failure", StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt, ObservedAt: ciRunCompletedAt}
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

// TestOneAuthorityThatFailsLeavesTheOtherChecksSuperseded: agents answered k3 and k4 while neither
// job had run, and then both jobs fail. While the write that marks k3's agent result superseded is
// refused, the settle still marks k4's, publishes nothing, and keeps both states. Once the write
// works, both failures are published.
func TestOneAuthorityThatFailsLeavesTheOtherChecksSuperseded(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithTwoJobs)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ci.webhook(ciJobRepository, eachHeadH1, "lint", 901, "completed", "success", ciRunCompletedAt)
	fallback := map[string]string{}
	for _, check := range []string{"k3", "k4"} {
		response := recordResult(t, rig.handler, rig.issue, resultBody(check, "pass", eachHeadH1, map[string]any{"role": "tester"}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s's result while its job is absent: %d %s", check, response.Code, response.Body.String())
		}
		fallback[check] = decodeBody[recordedResult](t, response).Result.ID
	}
	settleOwed(t, rig)
	wantState := func(what, state string) {
		t.Helper()
		for _, check := range []string{"k3", "k4"} {
			if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != state {
				t.Fatalf("%s: %s is published as %+v (held=%t), want %s", what, check, row, held, state)
			}
		}
	}
	wantState("while neither job ran", "yes")

	rig.exec(t, `create function refuse_k3() returns trigger language plpgsql as $$
		begin
			raise exception 'the mark of k3 is refused';
		end $$`)
	rig.exec(t, `create trigger refuse_k3_superseded before update of ci_superseded on check_results for each row
		when (new.check_block_id = 'k3') execute function refuse_k3()`)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJobB, 903, "completed", "failure", ciRunCompletedAt)
	if events := settleOwed(t, rig); len(events) != 0 {
		t.Fatalf("the settle with one failed authority published %v, want nothing", events)
	}
	wantState("while k3's authority fails", "yes")
	wantCheckStatesSupersession(t, rig, fallback["k3"], ciNeverSuperseded)
	wantCheckStatesSupersession(t, rig, fallback["k4"], ciSupersededFailure)

	rig.exec(t, `drop trigger refuse_k3_superseded on check_results`)
	rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	events := settleOwed(t, rig)
	if len(events) != 2 || len(eventsOfCheck(events, "k3", eachHeadH1)) != 1 || len(eventsOfCheck(events, "k4", eachHeadH1)) != 1 {
		t.Fatalf("the settle once both authorities are read published %v, want one event of k3 and one of k4", events)
	}
	wantState("once both authorities are read", "no")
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
// whose head is the fork's commit (head_repo and read_via the rig's repository) is settled by the
// row's own key, while its CI record, where Dispatch holds none of the head under the parent, is the
// fork's, under the commit's repository:
//
//   - a: a batch of the CI lane at the fork's commit marks the issue the parent's row is attributed
//     to, through the row's head repository (check_states_owe_commit), and the settle publishes k3
//     yes at the subject, the fork's commit, naming the parent's pull request;
//   - b: the former heads of an open parent pull request are read by the row's own key, and their
//     subject is the commit of the fork, carrying the row's key beside its number.
//
// Mutants: the batch's mark reads no head repository (no mark, k3 stays unknown); the former heads'
// statement reads the subject's repository (no subject at the former head); a former head's
// subject counts as current (b, its current flag); a subject's pull request carries no row key (b).
func TestAParentHeadsSettleReadsItsRowByItsOwnKey(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, checkStatesWithCI)
	writeHead(t, rig.database, parent, 70, eachHeadH3, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $2, head_repo = $2, head_repo_id = 4242 where repo = $1 and number = 70`, parent, ciJobRepository)
	wantEvents(t, "the fork's commit with no row", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH3), stateWant{"k3", eachHeadH3, "unknown", "read_failed"})

	t.Run("a a batch at the fork's commit", func(t *testing.T) {
		rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks == 0 {
			t.Fatalf("the batch at %s's commit left no mark of %s, whose %s#70 has its head there", ciJobRepository, rig.issue, parent)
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
			Repo: parent, HeadRepo: ciJobRepository, Number: 70, HeadSHA: eachHeadH3, Open: true,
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
// acme-upstream/widgets, whose head is the fork's, are open at one commit H1 and attributed to
// ACME-1, so one subject, the fork's commit, holds two pull request rows of one number. The settle
// asks the parent's CI record for a fact of H1 once, finds none, reads the fork's once
// (NewestHead.CIRecordRepo), and publishes k3 at H1 yes, naming #70 once. Mutants: a read for each
// pull request row (a record read twice); a head's pull requests not folded by number ([70 70]).
func TestTheSettlerReadsSharedCIOnce(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, checkStatesWithCI)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $1, head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, ciJobRepository, parent)

	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	counting := &readsByRepository{reader: cievents.StoreReader{Queryer: rig.database.Pool}, reads: map[string]int{}}
	rig.settler.evidence = counting
	events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)

	if want := map[string]int{parent: 1, ciJobRepository: 1}; !maps.Equal(counting.held(), want) {
		t.Errorf("settling the shared head read the CI records %v, want %v", counting.held(), want)
	}
	wantCISuccess(t, "k3 at the shared head", events, eachHeadH1)
	if !slices.Equal(events[0].Payload.PullRequests, []int{70}) {
		t.Errorf("k3's event at the shared head names the pull requests %v, want [70]", events[0].Payload.PullRequests)
	}
}

func TestTheSettlerReadsTheCIOfPullRequestsTheCheckAppliesTo(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	for _, scope := range []struct {
		name, attrs string
		want        stateAt
	}{
		{"unqualified branch", ` branches="legion/work"`, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}},
		{"no branch restriction", "", stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure}},
	} {
		t.Run(scope.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`+scope.attrs, "The unit tests pass."))
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
			rig.exec(t, `update pull_request_heads set head_ref = 'legion/work' where number = 70 and repo in ($1, $2)`, ciJobRepository, parent)
			rig.exec(t, `update pull_request_heads set read_via = $1, head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, ciJobRepository, parent)
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
			rig.ci.webhook(parent, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)

			settleOwed(t, rig)
			wantPublished(t, scope.name, rig, "k3", ciJobRepository, eachHeadH1, scope.want)
		})
	}
}

type readsByRepository struct {
	reader cievents.Reader
	mu     sync.Mutex
	reads  map[string]int
}

func (r *readsByRepository) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	r.mu.Lock()
	r.reads[repo]++
	r.mu.Unlock()
	return r.reader.Read(ctx, repo, sha)
}

func (r *readsByRepository) held() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.reads)
}

func TestCheckStatesSwitchAndRollbackUseOnlyTheSelectedCIRecord(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithTwoJobs, checkStatesRigOptions{})
	pool := rig.database.Pool
	ctx := t.Context()
	const generation = int64(1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.listener.webhook(ciSettlementOwner, ciSettlementName, 70, eachHeadH1, checkStatesJob, 900, "completed", "success", ciRunCompletedAt)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "failure", ciRunCompletedAt)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJobB, 902, "completed", "success", ciRunCompletedAt)
	wantLegacy := func(phase string) {
		t.Helper()
		wantPublished(t, phase, rig, "k3", ciJobRepository, eachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})
		wantPublished(t, phase, rig, "k4", ciJobRepository, eachHeadH1, stateAt{state: "no", reason: "no_result", ciCase: ciCaseAbsent})
	}
	settleOwed(t, rig)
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
	settleOwed(t, rig)
	wantPublished(t, "after the switch", rig, "k3", ciJobRepository, eachHeadH1, stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure})
	wantPublished(t, "after the switch", rig, "k4", ciJobRepository, eachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})

	if err := cievents.SetServing(ctx, pool, generation, false); err != nil {
		t.Fatalf("roll back to legacy evidence: %v", err)
	}
	settleOwed(t, rig)
	wantLegacy("after rollback")

	rig.exec(t, `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (2, 'activate', 'second-activation', 'test', $1, 1, 1, 'lane-control:2:second-activation', '{}')`,
		ciTime(t, ciRunCompletedAt).Add(time.Hour))
	if err := cievents.SetServing(ctx, pool, generation, true); !errors.Is(err, cievents.ErrServingRefused) {
		t.Fatalf("switch using the old generation: %v, want refusal", err)
	}
	switchTo(2)
	settleOwed(t, rig)
	for _, check := range []string{"k3", "k4"} {
		wantPublished(t, "after switching to the new generation without coverage at H1", rig,
			check, ciJobRepository, eachHeadH1, stateAt{state: "unknown", reason: "read_failed", ciCase: ciCaseReadFailed})
	}
}

type countingCIRecords struct {
	records interface {
		Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error)
	}
	reads atomic.Int32
}

func (c *countingCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	c.reads.Add(1)
	return c.records.Head(ctx, owner, repo, number, sha)
}

type listenerCIRig struct {
	t      *testing.T
	uri    string
	conn   *natsgo.Conn
	store  *cistore.Store
	reader *cistore.Reader
	ttl    time.Duration
}

func newListenerCIRig(t *testing.T) *listenerCIRig {
	t.Helper()
	return newListenerCIRigOf(t, false)
}

func newListenerCIRigOf(t *testing.T, verify bool) *listenerCIRig {
	t.Helper()
	const ttl = time.Hour
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	testcleanup.Add(t, conn.Close)
	store, err := cistore.Open(t.Context(), bustest.Fixture(conn), logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(ttl), cistore.WithVerify(verify), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	testcleanup.Add(t, store.StopWatch)
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	rig := &listenerCIRig{t: t, uri: uri, conn: conn, store: store, ttl: ttl}
	rig.reader = rig.open(conn)
	return rig
}

func (r *listenerCIRig) open(conn *natsgo.Conn) *cistore.Reader {
	r.t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	reader, err := cistore.OpenReader(conn, js, cistore.WithSettlerLookup(), cistore.WithReaderClock(clocktest.TimeoutsAtGiveUp(r.t, clock.Real())))
	if err != nil {
		r.t.Fatalf("open the settler's CI reader: %v", err)
	}
	return reader
}

func (r *listenerCIRig) webhook(owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) {
	r.t.Helper()
	r.runWebhook(owner, repo, number, sha, name, id, status, conclusion, observedAt)
	if status == "completed" {
		r.suiteEnds(owner, repo, number, sha, id, conclusion, observedAt)
	}
}

func (r *listenerCIRig) runWebhook(owner, repo string, number int, sha, name string, id uint64, status, conclusion, observedAt string) {
	r.t.Helper()
	completedAt := ""
	if status == "completed" {
		completedAt = observedAt
	}
	r.recordRun(contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		CheckName: contracts.CheckNameKey(name), CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt, CompletedAt: completedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(id, 10)})
	r.workflowRun(owner, repo, number, sha, id, ciWorkflowPath, "pull_request", id, 1, ciAttemptStartedAt)
}

func (r *listenerCIRig) suiteEnds(owner, repo string, number int, sha string, suite uint64, conclusion, observedAt string) {
	r.t.Helper()
	if _, err := r.store.RecordSuite(testnats.Context(r.t), ciSuiteCompleted(owner, repo, number, sha, suite, conclusion, observedAt)); err != nil {
		r.t.Fatalf("fold %s/%s#%d's check suite %d: %v", owner, repo, number, suite, err)
	}
}

func ciSuiteCompleted(owner, repo string, number int, sha string, suite uint64, conclusion, observedAt string) contracts.CIObservation {
	return contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(suite, 10), Status: "completed", Conclusion: conclusion,
		ObservedAt: observedAt, SuiteLatestRuns: 1}
}

func (r *listenerCIRig) actionsRun(owner, repo string, number int, sha, name string, id, suite uint64, status, conclusion, startedAt, completedAt string) {
	r.t.Helper()
	r.recordRun(contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
		CheckName: contracts.CheckNameKey(name), CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: cmp.Or(completedAt, startedAt), StartedAt: startedAt, CompletedAt: completedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(suite, 10)})
}

func (r *listenerCIRig) recordRun(observation contracts.CIObservation) {
	r.t.Helper()
	if _, err := r.store.Record(testnats.Context(r.t), observation); err != nil {
		r.t.Fatalf("record %s/%s#%s's run %d: %v", observation.Owner, observation.Repo, observation.Number, observation.CheckRunID, err)
	}
}

func (r *listenerCIRig) workflowRun(owner, repo string, number int, sha string, suite uint64, path, event string, runID uint64, attempt int, runStartedAt string) {
	r.t.Helper()
	if _, err := r.store.RecordSuiteEvent(testnats.Context(r.t), contracts.SuiteEventObservation{Owner: owner, Repo: repo,
		Number: strconv.Itoa(number), SHA: sha, SuiteID: strconv.FormatUint(suite, 10), Event: event, Path: path,
		RunID: strconv.FormatUint(runID, 10), Attempt: attempt, RunStartedAt: runStartedAt}); err != nil {
		r.t.Fatalf("fold %s/%s#%d's workflow run %d: %v", owner, repo, number, runID, err)
	}
}

func (r *listenerCIRig) overflow(owner, repo string, number int, sha string) {
	r.t.Helper()
	for i := range 200 {
		_, err := r.store.Record(testnats.Context(r.t), contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha,
			CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(1000 + i),
			Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"})
		if errors.Is(err, bus.ErrTooLarge) {
			return
		}
		if err != nil {
			r.t.Fatalf("record a run of %s/%s#%d: %v", owner, repo, number, err)
		}
	}
	r.t.Fatalf("200 runs of %s/%s#%d fit the record, want one refused past its bound", owner, repo, number)
}

func (r *listenerCIRig) bucket() jetstream.KeyValue {
	r.t.Helper()
	js, err := jetstream.New(r.conn)
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(r.t), bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

func (r *listenerCIRig) put(owner, repo string, number int, sha, value string) {
	r.t.Helper()
	if _, err := r.bucket().Put(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha), []byte(value)); err != nil {
		r.t.Fatalf("put a record of %s/%s#%d: %v", owner, repo, number, err)
	}
}

func (r *listenerCIRig) expiresAt(owner, repo string, number int, sha string) time.Time {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.t.Fatalf("read the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	return entry.Created().Add(r.ttl)
}

func (r *listenerCIRig) expire(owner, repo string, number int, sha string) {
	r.t.Helper()
	js, err := jetstream.New(r.conn)
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(r.t), "KV_"+bus.CIStateBucket)
	if err != nil {
		r.t.Fatalf("bind the CI bucket's stream: %v", err)
	}
	subject := "$KV." + bus.CIStateBucket + "." + cistore.Key(owner, repo, strconv.Itoa(number), sha)
	if err := stream.Purge(testnats.Context(r.t), jetstream.WithPurgeSubject(subject)); err != nil {
		r.t.Fatalf("expire the record of %s/%s#%d: %v", owner, repo, number, err)
	}
}

func fixtureListenerCheckRuns(t *testing.T) map[uint64]map[string]any {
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
	runs := map[uint64]map[string]any{}
	for _, run := range fixture.CheckRuns {
		if built, ok := run["name"].(map[string]any); ok {
			times, _ := built["times"].(float64)
			repeat, _ := built["repeat"].(string)
			then, _ := built["then"].(string)
			run["name"] = strings.Repeat(repeat, int(times)) + then
		}
		id, _ := run["id"].(float64)
		runs[uint64(id)] = run
	}
	return runs
}

// Each case of what the listener's record holds of a check CI proves at a head gives its
// state there, read through the settler's one read of CI (checkStatesCIAt) and a real reader of
// the listener's bucket (cistore.WithSettlerLookup), with each record the listener's own store
// wrote, but the two that no writer of this module writes, which are put under the head's key: a
// read that failed (the bus closed, a record that does not decode, one that names another head)
// answers an error and no states; an overflowed record is unknown for read_failed and settles; no record,
// at a current head and at a former one, is unknown for read_failed, its detail saying the bucket
// holds no record; a record without the job's run is no for absent; a run queued or in progress,
// and a rerun in progress after a success, no for not_completed; success yes of the role ci, also
// at a former head whose record holds no facts of the run's one suite, which cannot change the
// answer there; neutral, skipped and cancelled no for no_result; each failing conclusion no for
// fail, under its own word, and a conclusion the event's cases do not list under failure. The
// expiry of every record a read found comes back by pull request, the overflow's included, which
// carries the expiry of each key it matched. Then: one run copied
// onto two pull requests at one commit with no time, completed in one and in progress in the
// other, either way round and read in either order, is yes once; the two names of the listener's
// rules fixture past 2,048 runes are found under the key the listener cut them to; a `ci_check`
// padded with blanks is the run it names, and one of blanks alone is no check of CI's; of two
// blocks that name one job, the one holding a recorded result is an ordinary check, decided by
// that result, while the other is CI's; and a `ci_check` naming the merge bot's run or the merge
// window's is an ordinary check, never proved by that run, beside a check of the same head that is.
//
// What the settle does with its marks in each case (the overflow settles them; a read that failed
// deletes the marks it read and inserts a retry mark with failures 1, due 30 s on) is the
// settler's, and the subtest at the test's end holds it (ciRecordCasesSettle); the rows hold the
// answer the settle reads to choose (ciReadSettles). The settle's subtest fails at a settler that
// appends no check.state_changed: the state it waits for never comes.
func TestEachCIRecordCaseGivesItsStateInLegacyMode(t *testing.T) {
	t.Parallel()
	r := newListenerCIRig(t)
	const owner, repo = "acme", "widgets"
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
	type expiryWant func(sha string) map[checkStatePRRow]prExpiry
	none := func(string) map[checkStatePRRow]prExpiry { return nil }
	type row struct {
		name    string
		sha     string
		prs     []checkStatePullRequest
		checks  []displaymodel.CheckBlock
		write   func(sha string)
		reader  *cistore.Reader
		want    map[string]ciStateWant
		failed  bool
		settles bool
		expiry  expiryWant
		detail  string
	}
	down := testnats.Connect(t, r.uri)
	closed := r.open(down)
	rows := []row{
		{name: "the bus does not answer", prs: current(1), write: func(string) {}, reader: closed,
			failed: true, expiry: none},
		{name: "a record that does not decode", prs: current(2), write: func(sha string) { r.put(owner, repo, 2, sha, "not a record") },
			failed: true, expiry: none},
		{name: "a record that names another head", prs: current(3), write: func(sha string) {
			r.put(owner, repo, 3, sha, `{"owner":"acme","repo":"widgets","number":"4","sha":"`+sha+`","checks":{},"suites":{}}`)
		}, failed: true, expiry: none},
		{name: "an overflowed record shared by a current and former head",
			prs:   []checkStatePullRequest{{number: 5}, {number: 5, rowRepo: "upstream/widgets", isFormer: true}},
			write: func(sha string) { r.overflow(owner, repo, 5, sha) },
			want:  map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
				expires := r.expiresAt(owner, repo, 5, sha)
				return map[checkStatePRRow]prExpiry{
					{number: 5}:                           {earliest: expires, latest: expires},
					{repo: "upstream/widgets", number: 5}: {earliest: expires, latest: expires, isFormer: true},
				}
			}},
		{name: "an overflowed record beside a later success under another spelling", prs: current(6), write: func(sha string) {
			r.overflow("Acme", "Widgets", 6, sha)
			r.webhook(owner, repo, 6, sha, "acme-unit", 60, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": readFailed}, failed: true, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			return map[checkStatePRRow]prExpiry{{number: 6}: {earliest: r.expiresAt("Acme", "Widgets", 6, sha), latest: r.expiresAt(owner, repo, 6, sha), multiKey: true}}
		}},
		{name: "no record at a current head", prs: current(7), write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none, detail: "holds no record of"},
		{name: "no record at a former head", prs: []checkStatePullRequest{{number: 8, isFormer: true}}, write: func(string) {},
			want: map[string]ciStateWant{"k3": readFailed}, settles: true, expiry: none, detail: "holds no record of"},
		{name: "a success at a former head", prs: []checkStatePullRequest{{number: 9, isFormer: true}}, write: func(sha string) {
			r.webhook(owner, repo, 9, sha, "acme-unit", 90, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			expires := r.expiresAt(owner, repo, 9, sha)
			return map[checkStatePRRow]prExpiry{{number: 9}: {earliest: expires, latest: expires, isFormer: true}}
		}},
		{name: "a success at a former head whose record holds no facts of its suite", prs: []checkStatePullRequest{{number: 13, isFormer: true}},
			write: func(sha string) {
				r.actionsRun(owner, repo, 13, sha, "acme-unit", 130, 1300, "completed", "success", at, at)
			},
			want: map[string]ciStateWant{"k3": yes}, settles: true},
		{name: "a record without the job's run", prs: current(10), write: func(sha string) {
			r.webhook(owner, repo, 10, sha, "acme-lint", 100, "completed", "success", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "absent")}, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			expires := r.expiresAt(owner, repo, 10, sha)
			return map[checkStatePRRow]prExpiry{{number: 10}: {earliest: expires, latest: expires}}
		}},
		{name: "a rerun in progress after a success", prs: current(11), write: func(sha string) {
			r.webhook(owner, repo, 11, sha, "acme-unit", 110, "completed", "success", at)
			r.webhook(owner, repo, 11, sha, "acme-unit", 111, "in_progress", "", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonNoResult, "not_completed")}, settles: true},
		{name: "a conclusion the event's cases do not list", prs: current(12), write: func(sha string) {
			r.webhook(owner, repo, 12, sha, "acme-unit", 120, "completed", "a_conclusion_github_adds_later", at)
		}, want: map[string]ciStateWant{"k3": no(model.PassSubjectReasonFail, "failure")}, settles: true},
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
			r.webhook(owner, repo, number, sha, "acme-unit", uint64(number), run.status, run.conclusion, at)
		}, want: map[string]ciStateWant{"k3": want}, settles: true})
	}
	for index, order := range []struct {
		name      string
		completed int
		prs       []checkStatePullRequest
	}{
		{"#41 completed, read #40 first", 41, []checkStatePullRequest{{number: 40, isFormer: true}, {number: 41}}},
		{"#41 completed, read #41 first", 41, []checkStatePullRequest{{number: 41}, {number: 40, isFormer: true}}},
		{"#40 completed, read #40 first", 40, []checkStatePullRequest{{number: 40, isFormer: true}, {number: 41}}},
		{"#40 completed, read #41 first", 40, []checkStatePullRequest{{number: 41}, {number: 40, isFormer: true}}},
	} {
		sha := fmt.Sprintf("%040d", 400+index)
		rows = append(rows, row{name: "one run with no time at a commit two pull requests share, " + order.name, sha: sha, prs: order.prs, write: func(sha string) {
			for _, number := range []int{40, 41} {
				if number == order.completed {
					r.webhook(owner, repo, number, sha, "acme-unit", 4000, "completed", "success", "")
				} else {
					r.webhook(owner, repo, number, sha, "acme-unit", 4000, "in_progress", "", "")
				}
			}
		}, want: map[string]ciStateWant{"k3": yes}, settles: true, expiry: func(sha string) map[checkStatePRRow]prExpiry {
			return map[checkStatePRRow]prExpiry{
				{number: 40}: {earliest: r.expiresAt(owner, repo, 40, sha), latest: r.expiresAt(owner, repo, 40, sha), isFormer: true},
				{number: 41}: {earliest: r.expiresAt(owner, repo, 41, sha), latest: r.expiresAt(owner, repo, 41, sha)},
			}
		}})
	}
	long := fixtureListenerCheckRuns(t)
	failedName, passedName := long[130]["name"].(string), long[131]["name"].(string)
	if !strings.HasPrefix(passedName, failedName[:2048]) || contracts.CheckNameKey(failedName) == failedName {
		t.Fatalf("the fixture's runs 130 and 131 are not two names past 2,048 runes that share their first 2,048")
	}
	rows = append(rows,
		row{name: "two names past 2,048 runes that share their first 2,048", prs: current(50),
			checks: []displaymodel.CheckBlock{stateCheckBlock("k-long-a", failedName), stateCheckBlock("k-long-b", passedName)},
			write: func(sha string) {
				for _, id := range []uint64{130, 131} {
					object := long[id]
					object["head_sha"] = sha
					object["check_suite"] = map[string]any{"id": float64(id)}
					observation, ok := contracts.GithubCIObservation("check_run", object, owner, repo, "50")
					if !ok {
						t.Fatalf("the fixture's run %d maps to no observation", id)
					}
					r.recordRun(observation)
					r.workflowRun(owner, repo, 50, sha, id, ciWorkflowPath, "pull_request", id, 1, ciAttemptStartedAt)
				}
			},
			want: map[string]ciStateWant{"k-long-a": no(model.PassSubjectReasonFail, "failure"), "k-long-b": yes}, settles: true},
		row{name: "a ci_check padded with blanks, and one of blanks alone", prs: current(51),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k-padded", "  acme-unit  "),
				stateCheckBlock("k-blank", "   ", placedResult("k-blank", "tester", "pass", ciRecordSHA(51))),
			},
			write: func(sha string) { r.webhook(owner, repo, 51, sha, "acme-unit", 510, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-padded": yes, "k-blank": {state: model.PassStandsYes, roles: []string{"tester"}}}, settles: true},
		row{name: "two blocks that name one job, one holding a recorded result", prs: current(52),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k-recorded", "acme-unit", placedResult("k-recorded", "tester", "fail", ciRecordSHA(52))),
				stateCheckBlock("k-sibling", "acme-unit"),
			},
			write: func(sha string) { r.webhook(owner, repo, 52, sha, "acme-unit", 520, "completed", "success", at) },
			want:  map[string]ciStateWant{"k-recorded": {state: model.PassStandsNo, reason: model.PassSubjectReasonFail}, "k-sibling": yes}, settles: true},
		row{name: "a ci_check naming the merge bot's run or the window's", prs: current(53),
			checks: []displaymodel.CheckBlock{
				stateCheckBlock("k3", "acme-unit"),
				stateCheckBlock("k-bot", checknames.MergeBotCheck),
				stateCheckBlock("k-window", checknames.MergeWindowCheck),
			},
			write: func(sha string) {
				r.webhook(owner, repo, 53, sha, "acme-unit", 530, "completed", "success", at)
				r.webhook(owner, repo, 53, sha, checknames.MergeBotCheck, 531, "completed", "success", at)
				r.webhook(owner, repo, 53, sha, checknames.MergeWindowCheck, 532, "completed", "failure", at)
			},
			want: map[string]ciStateWant{"k3": yes, "k-bot": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult},
				"k-window": {state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult}}, settles: true},
	)
	down.Close()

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
		reader := row.reader
		if reader == nil {
			reader = r.reader
		}
		head := checkStateHead{repo: owner + "/" + repo, sha: sha, checks: checks, pullRequests: row.prs}
		answers, expiry, _, err := checkStatesListenerCIAt(t.Context(), reader, head)
		if failed := err != nil; failed != row.failed || ciReadSettles(err) != row.settles {
			t.Fatalf("%s: the read answered %v, want failed %t and settled %t", row.name, err, row.failed, row.settles)
		}
		if row.settles && row.failed {
			var overflow *cistore.OverflowError
			if !errors.As(err, &overflow) {
				t.Fatalf("%s: the read answered %v, want a *cistore.OverflowError", row.name, err)
			}
			for _, pr := range row.prs {
				key := checkStatePRRow{repo: pr.rowRepo, number: pr.number}
				want := prExpiry{earliest: overflow.ExpiresAt, latest: overflow.LastExpiresAt, multiKey: overflow.MultiKey, isFormer: pr.isFormer}
				if got, held := expiry.byPR[key]; !held || got != want {
					t.Fatalf("%s: the read's expiry of %s#%d is %+v (held %t), want the overflow's %+v", row.name, pr.rowRepo, pr.number, got, held, want)
				}
			}
		}
		if row.expiry != nil {
			if want := row.expiry(sha); !sameExpiry(expiry.byPR, want) {
				t.Fatalf("%s: the read's expiry is %+v, want %+v", row.name, expiry.byPR, want)
			}
		}
		if row.failed && !row.settles {
			place := owner + "/" + repo + " #" + strconv.Itoa(row.prs[0].number) + " at " + sha
			if len(answers) != 0 || strings.Count(err.Error(), place) != 1 {
				t.Fatalf("%s: the read answered %d states and %v, want no states and one error that names %s", row.name, len(answers), err, place)
			}
			continue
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
	t.Run("what a settle does with the marks it read", listenerCIRecordCasesSettle)
}

func sameExpiry(got, want map[checkStatePRRow]prExpiry) bool {
	if len(got) != len(want) {
		return false
	}
	for key, w := range want {
		g, held := got[key]
		if !held || !g.earliest.Equal(w.earliest) || !g.latest.Equal(w.latest) || g.multiKey != w.multiKey || g.isFormer != w.isFormer {
			return false
		}
	}
	return true
}

// TestCarriesHeadAndSettlerUseLatestCreatedAcrossSpellings is the settler's half of cistore's
// test of the same name: #90 is open at H1 under acme/widgets, and the record of its run is under
// acme/widgets, put first, and under Acme/Widgets, put later. The first settle stores the later
// key's expiry, its put and the bucket's hour, as the pull request's ci_record_expires_at, and,
// the head's records being under two keys, of which the first can go while the second stays,
// leaves one mark due a second after the first key's expiry. It fails at a settler that appends no
// check.state_changed: the states it waits for never come.
// If this test fails because it is brittle, delete it.
func TestCarriesHeadAndSettlerUseLatestCreatedAcrossSpellings(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	rig.listener.webhook("acme", "widgets", 90, eachHeadH1, checkStatesJob, 7, "completed", "success", "2026-12-01T09:00:00Z")
	rig.listener.webhook("Acme", "Widgets", 90, eachHeadH1, "lint", 9, "completed", "success", "2026-12-01T09:00:00Z")
	earliest, latest := rig.listener.expiresAt("acme", "widgets", 90, eachHeadH1), rig.listener.expiresAt("Acme", "Widgets", 90, eachHeadH1)
	if !earliest.Before(latest) {
		t.Fatalf("the two keys expire at %s and %s, want the first before the second", earliest, latest)
	}
	writeHead(t, rig.database, "acme/widgets", 90, eachHeadH1, "open", rig.issue)
	wantEventSet(t, "#90 at H1", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"}, stateWant{"k3", eachHeadH1, "yes", ""})
	var stored time.Time
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select ci_record_expires_at from pull_request_heads where repo = 'acme/widgets' and number = 90`).Scan(&stored); err != nil || !stored.Equal(latest.Truncate(time.Microsecond)) {
		t.Fatalf("#90's ci_record_expires_at is %s (%v), want %s, the later key's expiry", stored, err, latest)
	}
	var due time.Time
	var marks int
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select count(*), coalesce(max(due_at), 'epoch') from check_states_owed where issue_key = $1`, rig.issue).Scan(&marks, &due); err != nil {
		t.Fatalf("read the marks of %s: %v", rig.issue, err)
	}
	if want := earliest.Add(time.Second); marks != 1 || due.Sub(want).Abs() > time.Microsecond {
		t.Fatalf("%s holds %d marks, the last due at %s; want one, due at %s, a second after the first key expires", rig.issue, marks, due, want)
	}
}

func listenerCIRecordCasesSettle(t *testing.T) {
	t.Parallel()
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	for _, row := range []struct {
		name  string
		write func(rig *checkStatesRig)
		retry bool
	}{
		{"an overflowed record", func(rig *checkStatesRig) { rig.listener.overflow(owner, name, 70, eachHeadH1) }, false},
		{"a record that names another head", func(rig *checkStatesRig) {
			rig.listener.put(owner, name, 70, eachHeadH1, `{"owner":"`+owner+`","repo":"`+name+`","number":"71","sha":"`+eachHeadH1+`","checks":{},"suites":{}}`)
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
			row.write(rig)
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			read := markIDs(marksHeld(t, rig.database, rig.issue))
			began := databaseNow(t, rig.database.Pool)
			var want []stateWant
			if !row.retry {
				want = []stateWant{{"k3", eachHeadH1, "unknown", "read_failed"}}
			}
			wantEvents(t, row.name, eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), want...)
			ended := databaseNow(t, rig.database.Pool)
			if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k3"); held == row.retry {
				t.Fatalf("%s: k3 at H1 has a published state: %t, want %t", row.name, held, !row.retry)
			}
			left := marksHeld(t, rig.database, rig.issue)
			for _, mark := range left {
				if slices.Contains(read, mark.id) {
					t.Fatalf("%s: the settle kept the mark %d it read, want each mark it read deleted", row.name, mark.id)
				}
			}
			switch {
			case !row.retry && len(left) != 0:
				t.Fatalf("%s: the settle left the marks %+v, want none", row.name, left)
			case row.retry:
				wantRetryDuring(t, left, began, ended, rig.settler.schedule.retry)
			}
		})
	}
}

// TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHeadInLegacyMode: ACME-1 holds acme/widgets#70 and
// acme/gadgets#70, open at one commit S. A subject's own run decides it, and another repository's
// result at S counts there only where a pass and a fail meet: with a success in acme/widgets and a
// run in progress in acme/gadgets, the settler publishes k3 yes in acme/widgets and no for
// not_completed in acme/gadgets, while the results route, which counts every repository's derived
// result at S, answers yes at both; with a success beside a failure both answer unknown for
// pass_and_fail at both; with a failure beside a run in progress, the settler publishes no for
// fail and no for not_completed, and the route no for fail at both. The settler's stand-in is asked
// nothing. It fails where no settler stores a state: it compares the states stored, not their
// events, so a settler that appends no check.state_changed passes it.
func TestARepositorysPassNeverCountsAtAnotherRepositorysPendingHeadInLegacyMode(t *testing.T) {
	t.Parallel()
	const widgets, gadgets = "acme/widgets", "acme/gadgets"
	completed := func(id int64, conclusion string) map[string]any { return completedRun(id, checkStatesJob, conclusion) }
	for _, row := range []struct {
		name                     string
		widgetsRun, gadgetsRun   map[string]any
		settlerWidgets, settlerG stateAt
		routeWidgets, routeG     stateAt
	}{
		{
			name:       "a success beside a run in progress",
			widgetsRun: completed(910, "success"), gadgetsRun: pendingRun(911, checkStatesJob, "in_progress"),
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
			widgetsRun: completed(914, "failure"), gadgetsRun: pendingRun(915, checkStatesJob, "in_progress"),
			settlerWidgets: stateAt{state: "no", reason: "fail", ciCase: "failure"},
			settlerG:       stateAt{state: "no", reason: "no_result", ciCase: ciCaseNotCompleted},
			routeWidgets:   stateAt{state: "no", reason: "fail", ciCase: "failure"},
			routeG:         stateAt{state: "no", reason: "fail", ciCase: ciCaseNotCompleted},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
			rig.exec(t, `update projects set default_repo = $1 where key = $2`, widgets, ciJobProject)
			route, github := newLegacyRouteServer(t, rig)
			for _, at := range []struct {
				repo string
				run  map[string]any
			}{{widgets, row.widgetsRun}, {gadgets, row.gadgetsRun}} {
				writeHead(t, rig.database, at.repo, 70, eachHeadH1, "open", rig.issue)
				owner, name, _ := strings.Cut(at.repo, "/")
				status, _ := at.run["status"].(string)
				conclusion, _ := at.run["conclusion"].(string)
				observed := ""
				if status == "completed" {
					observed = ciRunCompletedAt
				}
				rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, uint64(at.run["id"].(int64)), status, conclusion, observed)
				github.set(at.repo, eachHeadH1, at.run)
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

const (
	settledH5 = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	settledH6 = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	settledH7 = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	settledH8 = "b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8"
)

type ciSettlementRig struct {
	*checkStatesIntakeRig
	stopSummary func()
}

func newCISettlementRig(t *testing.T, verification string) *ciSettlementRig {
	t.Helper()
	return newCISettlementRigWith(t, verification, checkStatesRigOptions{})
}

func newCISettlementRigWith(t *testing.T, verification string, options checkStatesRigOptions) *ciSettlementRig {
	t.Helper()
	rig := newCheckStatesRigWith(t, verification, options)
	publisher, err := bus.ConnectOwningStream([]string{rig.listener.uri}, bus.WithName("listener-publisher"))
	if err != nil {
		t.Fatalf("connect the listener's publisher: %v", err)
	}
	testcleanup.Add(t, publisher.Close)
	settlement := &ciSettlementRig{checkStatesIntakeRig: &checkStatesIntakeRig{checkStatesRig: rig, uri: rig.listener.uri, publisher: publisher}}
	if !options.noSummaryLoop {
		settlement.startSummaryLoop(t)
	}
	return settlement
}

func (r *ciSettlementRig) startSummaryLoop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := cistore.StartSummaryLoop(ctx, r.listener.store, r.publisher, 20*time.Millisecond, 20*time.Millisecond,
		metrics.New().NewGauge("ci_legacy_held", "held"), logging.New("listener"))
	var stopSummaryOnce sync.Once
	r.stopSummary = func() {
		stopSummaryOnce.Do(func() {
			cancel()
			testwait.Receive(t, "the listener's summary loop to stop", done)
		})
	}
	testcleanup.Add(t, r.stopSummary)
}

func (r *ciSettlementRig) awaitDueMark(t *testing.T, issue string) {
	t.Helper()
	testwait.Until(t, "a due mark of "+issue, func() (int, bool) {
		marks := dueMarksHeld(t, r.database, issue)
		return marks, marks > 0
	})
}

func (r *ciSettlementRig) awaitDueMarks(t *testing.T, issue string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d due marks of %s", want, issue), func() (int, bool) {
		marks := dueMarksHeld(t, r.database, issue)
		return marks, marks >= want
	})
}

var ciSettlementOwner, ciSettlementName, _ = strings.Cut(ciJobRepository, "/")

func (r *ciSettlementRig) record(number int, sha, name string, id uint64, status, conclusion string) {
	r.t().Helper()
	observed := ""
	if status == "completed" {
		observed = ciRunCompletedAt
	}
	r.listener.webhook(ciSettlementOwner, ciSettlementName, number, sha, name, id, status, conclusion, observed)
}

func (r *ciSettlementRig) recordSuccess(number int, sha, name string, id uint64, taken func()) {
	r.t().Helper()
	r.listener.runWebhook(ciSettlementOwner, ciSettlementName, number, sha, name, id, "completed", "success", ciRunCompletedAt)
	taken()
	r.listener.suiteEnds(ciSettlementOwner, ciSettlementName, number, sha, id, "success", ciRunCompletedAt)
}

func (r *ciSettlementRig) t() *testing.T { return r.listener.t }

func (r *ciSettlementRig) startIntake(t *testing.T, holder string) {
	t.Helper()
	settleOwed(t, r.checkStatesRig)
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left before the intake starts, want none", left)
	}
	r.runIntake(t)
	testwait.Until(t, "the take-over's mark and the record watch's mark of "+holder, func() (int, bool) {
		marks := dueMarksHeld(t, r.database, holder)
		return marks, marks >= 2
	})
	if events := settleOwed(t, r.checkStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the startup marks published %v, want nothing: no state changed", eventLines(events))
	}
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left once the startup marks are settled, want none", left)
	}
}

func (r *ciSettlementRig) awaitSettlement(t *testing.T, number int, count uint64) {
	t.Helper()
	subject := contracts.GithubSubject(ciSettlementOwner, ciSettlementName, fmt.Sprintf("pr.%d.checks", number))
	last := testwait.Until(t, fmt.Sprintf("%d settlements of #%d on %s", count, number, subject), func() (uint64, bool) {
		info, err := r.publisher.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			return 0, false
		}
		return info.State.LastSeq, info.State.Subjects[subject] >= count
	})
	r.awaitAcked(t, last, fmt.Sprintf("the delivery intake acknowledging the settlement of #%d", number))
}

// TestASettledCIRunPublishesTheStateOfItsCheckInLegacyMode: #70 is open at H1 and attributed to ACME-1, whose
// k3 CI proves, while the run of k3's job goes on, and the settler publishes k3 at H1 no for
// not_completed. Dispatch's delivery intake runs on the NATS server of the listener's record, and
// the marks it makes at its start are settled first. The run concludes with success in the
// listener's record before its suite completes, and the record watch marks ACME-1 for that write,
// which leaves the record held for the suite; the suite completes, the listener's summary loop
// publishes its settlement of #70, and the intake leaves a second mark of ACME-1
// (handleChecksEnvelope). The settle that follows publishes k3 at H1 yes, from ci, with the CI
// case success, and leaves no mark; a settle whose transaction fails keeps the marks. A settlement of
// a pull request no issue holds, or of one that is not open, leaves no mark. The server's GitHub
// stand-in logs no request. Its cases that publish a state fail at a settler that appends no
// check.state_changed; with handleChecksEnvelope marking nothing, it fails at the settlement's mark.
func TestASettledCIRunPublishesTheStateOfItsCheckInLegacyMode(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *ciSettlementRig {
		t.Helper()
		rig := newCISettlementRig(t, checkStatesWithCI)
		rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		wantEvents(t, "k3 at H1 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "no_result"})
		rig.startIntake(t, rig.issue)
		return rig
	}
	settled := func(t *testing.T, rig *ciSettlementRig) {
		t.Helper()
		rig.listener.recordRun(contracts.CIObservation{Owner: ciSettlementOwner, Repo: ciSettlementName, Number: "70", SHA: eachHeadH1,
			CheckName: contracts.CheckNameKey(checkStatesJob), CheckRunID: 901, URL: fmt.Sprintf("https://github.com/%s/runs/901", ciJobRepository),
			Status: "completed", Conclusion: "success", ObservedAt: ciRunCompletedAt, CompletedAt: ciRunCompletedAt,
			AppID: contracts.GithubActionsAppID, SuiteID: "901"})
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		if _, err := rig.listener.store.RecordSuite(testnats.Context(t), ciSuiteCompleted(ciSettlementOwner, ciSettlementName, 70, eachHeadH1, 901, "success", ciRunCompletedAt)); err != nil {
			t.Fatalf("fold #70's check suite 901: %v", err)
		}
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, eachHeadH1)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 2 {
			t.Fatalf("the run's write of #70, which left its record held for its suite's completion, and its settlement left %d marks of %s, want 2", marks, rig.issue)
		}
	}
	t.Run("the run concluded", func(t *testing.T) {
		t.Parallel()
		rig := start(t)
		settled(t, rig)
		wantCISuccess(t, "k3's run concluded", settleOwed(t, rig.checkStatesRig), eachHeadH1)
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
		wantCISuccess(t, "the kept mark's next settle", settleOwed(t, rig.checkStatesRig), eachHeadH1)
	})
	t.Run("a pull request that no issue holds, or that is not open", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithCI)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, ciJobRepository, 99, eachHeadH2, "open", "")
		writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "closed", rig.issue)
		rig.startIntake(t, rig.issue)
		rig.record(99, eachHeadH2, checkStatesJob, 991, "completed", "success")
		rig.record(71, eachHeadH3, checkStatesJob, 711, "completed", "success")
		rig.awaitSettlement(t, 99, 1)
		rig.awaitSettlement(t, 71, 1)
		rig.awaitSettled(t, 99, eachHeadH2)
		rig.awaitSettled(t, 71, eachHeadH3)
		rig.record(99, eachHeadH2, "barrier-job", 992, "in_progress", "")
		rig.awaitRecordProcessed(t, 99, eachHeadH2)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the settlements of #99, which no issue holds, and of #71, which is closed, left %d marks, want none", marks)
		}
	})
}

// TestOneJobsResultIsPublishedWhileAnotherJobRunsInLegacyMode: k3 and k4 are checks CI proves, k3 naming job
// A and k4 job B, and #70 is open at H1, attributed to ACME-1, with the intake and the listener
// running and the startup marks settled. While job B still runs, job A's terminal success brings
// no settlement, so nothing but the record watch marks ACME-1 for it: at the current head, one
// settle publishes k3 yes while k4 stays no for not_completed; at a former head, once
// synchronize(before=H1, head=H2) has moved #70, A's late success at H1 beside B still running is
// published yes at H1 the same way. No mark is made by hand, and the server's GitHub stand-in logs
// no request. It fails at a settler that appends no check.state_changed; with the record watch's
// mark off, k3 stays no in both rows.
func TestOneJobsResultIsPublishedWhileAnotherJobRunsInLegacyMode(t *testing.T) {
	t.Parallel()
	const jobB = checkStatesJobB
	verification := checkStatesWithTwoJobs
	for _, former := range []bool{false, true} {
		name := "at the current head"
		if former {
			name = "at a former head"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRig(t, verification)
			rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
			rig.record(70, eachHeadH1, jobB, 902, "in_progress", "")
			pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
			if former {
				pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
			}
			settleOwed(t, rig.checkStatesRig)
			rig.startIntake(t, rig.issue)
			rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
			testwait.Until(t, "the record watch's mark of "+rig.issue+" for job A's success", func() (int, bool) {
				marks := dueMarksHeld(t, rig.database, rig.issue)
				return marks, marks >= 1
			})
			events := settleOwed(t, rig.checkStatesRig)
			wantCISuccess(t, "job A's success at H1 beside job B running", eventsOfCheck(events, "k3", eachHeadH1), eachHeadH1)
			if k4 := eventsOfCheck(events, "k4", eachHeadH1); len(k4) != 0 {
				t.Fatalf("job A's success published k4 at H1: %v, want k4 unchanged", eventLines(k4))
			}
			if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4"); !held || row.state != "no" || row.ciCase != ciCaseNotCompleted {
				t.Fatalf("k4 at H1 is published %+v (held %v), want no for not_completed", row, held)
			}
		})
	}
}

type reconcileStandIn struct {
	mu       sync.Mutex
	runs     map[string][]map[string]any
	statuses map[string]int
	holds    map[string]chan struct{}
	arrived  map[string]chan struct{}
	requests []string
}

func newReconcileStandIn(t *testing.T) (*reconcileStandIn, *githubapp.Client) {
	t.Helper()
	g := &reconcileStandIn{runs: map[string][]map[string]any{}, statuses: map[string]int{},
		holds: map[string]chan struct{}{}, arrived: map[string]chan struct{}{}}
	granted := map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"}
	mux := http.NewServeMux()
	encode := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("encode the reconcile stand-in's answer: %v", err)
		}
	}
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"id": 1, "app_slug": "check-states-reconcile", "permissions": granted})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{"token": "ghs_check_states_reconcile",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339Nano), "permissions": granted}); err != nil {
			t.Errorf("encode the reconcile stand-in's token: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		encode(w, map[string]any{"full_name": r.PathValue("owner") + "/" + r.PathValue("repo"), "id": 4242})
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			encode(w, []any{})
			return
		}
		encode(w, []any{map[string]any{"id": 1, "app_id": 1, "app_slug": "check-states-reconcile",
			"account": map[string]any{"login": ciSettlementOwner}, "permissions": granted}})
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		repositories := []any{map[string]any{"full_name": ciJobRepository}}
		if r.URL.Query().Get("page") != "1" {
			repositories = nil
		}
		encode(w, map[string]any{"total_count": len(repositories), "repositories": repositories})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		g.mu.Lock()
		runs, status, hold, arrived := g.runs[sha], g.statuses[sha], g.holds[sha], g.arrived[sha]
		delete(g.arrived, sha)
		g.mu.Unlock()
		if arrived != nil {
			close(arrived)
		}
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
			}
		}
		if status != 0 {
			http.Error(w, fmt.Sprintf(`{"message":%q}`, http.StatusText(status)), status)
			return
		}
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			runs = nil
		}
		encode(w, map[string]any{"total_count": len(runs), "check_runs": runs})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		g.mu.Lock()
		runs := g.runs[sha]
		g.mu.Unlock()
		suites := []any{}
		if page := r.URL.Query().Get("page"); page == "" || page == "1" {
			suites = standInSuites(sha, runs)
		}
		encode(w, map[string]any{"total_count": len(suites), "check_suites": suites})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		checkRuns := g.runs[r.URL.Query().Get("head_sha")]
		g.mu.Unlock()
		runs := []any{}
		listed := map[any]bool{}
		for _, run := range checkRuns {
			suite := run["check_suite"].(map[string]any)["id"]
			if page := r.URL.Query().Get("page"); listed[suite] || (page != "" && page != "1") {
				continue
			}
			listed[suite] = true
			runs = append(runs, map[string]any{"id": suite, "check_suite_id": suite, "event": "pull_request",
				"path": ciWorkflowPath, "run_attempt": 1, "run_started_at": ciAttemptStartedAt})
		}
		encode(w, map[string]any{"total_count": len(runs), "workflow_runs": runs})
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.requests = append(g.requests, r.Method+" "+r.URL.Path)
		g.mu.Unlock()
		if _, pattern := mux.Handler(r); pattern == "" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, g.releaseAll)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: fixtureAppPEM(t)}, server.URL)
	if err != nil {
		t.Fatalf("the reconcile's GitHub client: %v", err)
	}
	return g, client
}

func (g *reconcileStandIn) runsRead(sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := 0
	for _, request := range g.requests {
		if strings.HasSuffix(request, "/commits/"+sha+"/check-runs") {
			reads++
		}
	}
	return reads
}

func (g *reconcileStandIn) concluded(sha string, id int64, conclusion string) {
	g.set(sha, checkRunAnswer(sha, checkStatesJob, id, "completed", conclusion))
}

func (g *reconcileStandIn) running(sha string, id int64) {
	g.set(sha, checkRunAnswer(sha, checkStatesJob, id, "in_progress", ""))
}

func (g *reconcileStandIn) set(sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[sha] = runs
	delete(g.statuses, sha)
}

func (g *reconcileStandIn) answer(sha string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.statuses[sha] = status
}

func (g *reconcileStandIn) hold(sha string) (arrived <-chan struct{}, release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, reached := make(chan struct{}), make(chan struct{})
	g.holds[sha], g.arrived[sha] = held, reached
	return reached, sync.OnceFunc(func() {
		g.mu.Lock()
		delete(g.holds, sha)
		g.mu.Unlock()
		close(held)
	})
}

func (g *reconcileStandIn) releaseAll() {
	g.mu.Lock()
	holds := g.holds
	g.holds = map[string]chan struct{}{}
	g.mu.Unlock()
	for _, held := range holds {
		close(held)
	}
}

func checkRunAnswer(sha, name string, id int64, status, conclusion string) map[string]any {
	completed := any(nil)
	if status == "completed" {
		completed = ciRunCompletedAt
	}
	return map[string]any{
		"id": id, "name": name, "status": status, "conclusion": conclusion, "head_sha": sha,
		"started_at": ciRunCompletedAt, "completed_at": completed,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", ciJobRepository, id),
		"app":      map[string]any{"id": 15368}, "check_suite": map[string]any{"id": id, "head_branch": "legion/work"},
	}
}

func standInSuites(sha string, runs []map[string]any) []any {
	var order []any
	byID := map[any]map[string]any{}
	for _, run := range runs {
		id := run["check_suite"].(map[string]any)["id"]
		suite, held := byID[id]
		if !held {
			app := run["app"]
			if app == nil {
				app = map[string]any{"id": 15368}
			}
			suite = map[string]any{"id": id, "head_sha": sha, "status": "completed", "conclusion": "success",
				"app": app, "latest_check_runs_count": 0, "updated_at": ciRunCompletedAt}
			byID[id] = suite
			order = append(order, id)
		}
		suite["latest_check_runs_count"] = suite["latest_check_runs_count"].(int) + 1
		switch {
		case run["status"] != "completed":
			suite["status"], suite["conclusion"] = "in_progress", nil
		case suite["status"] == "completed" && run["conclusion"] != "success":
			suite["conclusion"] = run["conclusion"]
		}
	}
	suites := make([]any, 0, len(order))
	for _, id := range order {
		suites = append(suites, byID[id])
	}
	return suites
}

func (r *checkStatesRig) reconciler(t *testing.T, client *githubapp.Client, wrap func(cireconcile.Writer) cireconcile.Writer) *cireconcile.Reconciler {
	t.Helper()
	js, err := r.listener.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("reconcile")
	requests := cistore.NewVerifyWatch(logger)
	testcleanup.Add(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	return &cireconcile.Reconciler{
		Pool: r.database.Pool, GitHub: client,
		Open: func() (cireconcile.Writer, error) {
			writer, err := cistore.OpenWriter(r.listener.conn, js, logger, requests, cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
			if err != nil {
				return nil, err
			}
			if wrap != nil {
				return wrap(writer), nil
			}
			return writer, nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func (r *ciSettlementRig) reconcilePass(t *testing.T, client *githubapp.Client) {
	t.Helper()
	r.reconciler(t, client, nil).Pass(t.Context())
}

func (r *ciSettlementRig) writeUnmarked(t *testing.T, number int, sha string, id uint64, status, conclusion string) {
	t.Helper()
	r.listener.unmarked(ciSettlementOwner, ciSettlementName, number, sha, checkStatesJob, id, status, conclusion)
}

func (r *listenerCIRig) writer() *cistore.Writer {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	logger := logging.New("reconcile")
	requests := cistore.NewVerifyWatch(logger)
	testcleanup.Add(r.t, func() { requests.End(testwait.Context(r.t)) })
	writer, err := cistore.OpenWriter(r.conn, js, logger, requests, cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(r.t, clock.Real())))
	if err != nil {
		r.t.Fatalf("open the reconcile's writer: %v", err)
	}
	return writer
}

func (r *listenerCIRig) unmarked(owner, repo string, number int, sha, name string, id uint64, status, conclusion string) {
	r.t.Helper()
	observed := ""
	if status == "completed" {
		observed = ciRunCompletedAt
	}
	head := contracts.CIHead{Owner: owner, Repo: repo, Number: strconv.Itoa(number), SHA: sha}
	suite := strconv.FormatUint(id, 10)
	writer := r.writer()
	if _, err := writer.RecordHeadRuns(testnats.Context(r.t), head, []contracts.CIObservation{{Owner: owner, Repo: repo,
		Number: head.Number, SHA: sha, CheckName: contracts.CheckNameKey(name), CheckRunID: id,
		Status: status, Conclusion: conclusion, ObservedAt: observed, CompletedAt: observed,
		AppID: contracts.GithubActionsAppID, SuiteID: suite}}); err != nil {
		r.t.Fatalf("write the unmarked record of %s/%s#%d: %v", owner, repo, number, err)
	}
	if _, err := writer.RecordWorkflowRuns(testnats.Context(r.t), head, []contracts.SuiteEventObservation{{Owner: owner, Repo: repo,
		Number: head.Number, SHA: sha, SuiteID: suite, Event: "pull_request", Path: ciWorkflowPath, RunID: suite, Attempt: 1,
		RunStartedAt: ciAttemptStartedAt}}, []string{suite}); err != nil {
		r.t.Fatalf("write the unmarked record's suite of %s/%s#%d: %v", owner, repo, number, err)
	}
	if status == "completed" {
		if _, err := writer.RecordSuite(testnats.Context(r.t), ciSuiteCompleted(owner, repo, number, sha, id, conclusion, observed)); err != nil {
			r.t.Fatalf("write the unmarked record's check suite of %s/%s#%d: %v", owner, repo, number, err)
		}
	}
}

func (r *listenerCIRig) status(owner, repo string, number int, sha, context, state string) {
	r.t.Helper()
	if _, err := r.writer().RecordStatus(testnats.Context(r.t), contracts.StatusObservation{Owner: owner, Repo: repo,
		Number: strconv.Itoa(number), SHA: sha, Context: context, State: state, CreatedAt: ciRunCompletedAt,
		URL: "https://example.test/status"}); err != nil {
		r.t.Fatalf("write the status of %s/%s#%d: %v", owner, repo, number, err)
	}
}

func (r *listenerCIRig) state(owner, repo string, number int, sha string) cistore.State {
	r.t.Helper()
	entry, err := r.bucket().Get(testnats.Context(r.t), cistore.Key(owner, repo, strconv.Itoa(number), sha))
	if err != nil {
		r.t.Fatalf("read the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		r.t.Fatalf("decode the record of %s/%s#%d: %v", owner, repo, number, err)
	}
	return st
}

func (r *listenerCIRig) settleRecord(owner, repo string, number int, sha string) {
	r.t.Helper()
	key := cistore.Key(owner, repo, strconv.Itoa(number), sha)
	st := r.state(owner, repo, number, sha)
	claimed, ok, err := r.store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
	if err != nil || !ok {
		r.t.Fatalf("claim the settlement of %s/%s#%d = %t, %v; want it claimed", owner, repo, number, ok, err)
	}
	if marked, err := r.store.MarkSettled(key, claimed); err != nil || !marked {
		r.t.Fatalf("mark the settlement of %s/%s#%d = %t, %v; want it marked", owner, repo, number, marked, err)
	}
}

// TestTheSettlerTakesCIResultsFromTheListenersRecordAlone: the settler reads each CI job's result
// from the listener's record of the head (cistore.Reader), with Dispatch's delivery intake on the
// record's NATS server and the server's GitHub client a stand-in that logs every request, answers
// 500 and fails the test on any; the CI reconcile, where a case runs it, has a stand-in of its own.
//
//  1. The record of H1 holds the run of k3's job concluded with success before the settler's first
//     settle, as at the deploy: that settle publishes k3 at H1 yes, from ci, with CI case success.
//  3. #70 at H5 holds k3's run in progress in a record no webhook marked, and its terminal event
//     never comes: one CI reconcile pass reads the concluded run from its stand-in and writes it
//     into the record, the listener settles the head, the intake marks the issue, and the settle
//     publishes yes.
//  4. (4a) #70 at H6 holds k3's run in progress in a record a webhook marked: a reconcile pass
//     stamps the head, which the record carries, and keeps when the record expires; the key then
//     expires with no other write, and once its deadline has passed one pass finds the record
//     gone, reads H6 again and writes the concluded run, the listener settles it, the intake marks
//     the issue, and the settle publishes yes. The rows after it hold every other way a record
//     that is gone, or that the listener will not settle, reaches the settler: the recovered record
//     expiring again (4a(i)-(iv)), a webhook's published yes expiring (4b, 4c), one key of a head
//     expiring beside another (4d), an overflowed key (4e), an App-wide rate limit in force before
//     the pass (4f), a process with no GitHub App key, where the record watch alone marks (4g), a
//     head GitHub refused for good (4h), and two pull requests sharing a head, each with its own
//     deadline (4i). The bucket keeps its hour in each of them, so no record leaves it on its own
//     however slow the machine, and each key expires where the row's story says, as the hour
//     would leave it (expireRecord, expireKey).
//  5. Case 5 is TestAFormerHeadOfAnOpenPullRequestKeepsItsStates's 5a and 5b.
//  6. A run of job B GitHub never delivered, on a head a webhook of job A carries, is no read
//     trigger of its own: beside a listener that marks records, with verification off (a) or with
//     job B's run created after the verify read (b), k4 stays no, absent; beside the older
//     listener, whose pass reads every open head, the pass recovers it and k4 is yes (c).
//
// In every case the server's stand-in logs no request. Its cases that publish a state fail at a
// settler that appends no check.state_changed; with handleChecksEnvelope marking nothing, cases 3
// to 4a fail at their settlement's mark.
// If this test fails because it is brittle, delete it.
func TestTheSettlerTakesCIResultsFromTheListenersRecordAlone(t *testing.T) {
	t.Parallel()
	t.Run("1 a result the record holds before the first settle", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithCI)
		rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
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
	t.Run("1a two keys of one head under the row's lower-cased name", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			write  func(rig *checkStatesRig)
			want   stateWant
			ciCase string
		}{
			{
				name: "an unmarked status-only record beside a webhook's success under GitHub's case",
				write: func(rig *checkStatesRig) {
					rig.listener.status("acme", "widgets", 70, eachHeadH1, "lint", "success")
					rig.listener.webhook("Acme", "Widgets", 70, eachHeadH1, checkStatesJob, 701, "completed", "success", ciRunCompletedAt)
				},
				want: stateWant{"k3", eachHeadH1, "yes", ""}, ciCase: "success",
			},
			{
				name: "an unmarked status-only record beside an unmarked success the reconcile recovered under GitHub's case",
				write: func(rig *checkStatesRig) {
					rig.listener.status("acme", "widgets", 70, eachHeadH1, "lint", "success")
					rig.listener.unmarked("Acme", "Widgets", 70, eachHeadH1, checkStatesJob, 701, "completed", "success")
				},
				want: stateWant{"k3", eachHeadH1, "yes", ""}, ciCase: "success",
			},
			{
				name: "a webhook's success settled after a newer run's webhook failure under GitHub's case",
				write: func(rig *checkStatesRig) {
					rig.listener.webhook("acme", "widgets", 70, eachHeadH1, checkStatesJob, 701, "completed", "success", "2026-12-01T09:00:00Z")
					rig.listener.webhook("Acme", "Widgets", 70, eachHeadH1, checkStatesJob, 702, "completed", "failure", "2026-12-01T09:05:00Z")
					rig.listener.settleRecord("acme", "widgets", 70, eachHeadH1)
					if lower, upper := rig.listener.revision("acme", "widgets", 70, eachHeadH1), rig.listener.revision("Acme", "Widgets", 70, eachHeadH1); lower <= upper {
						t.Fatalf("the settled success's key is at revision %d and the failure's at %d, want the success's later", lower, upper)
					}
				},
				want: stateWant{"k3", eachHeadH1, "no", "fail"}, ciCase: "failure",
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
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
	t.Run("3 a terminal event that never comes, written by the reconcile pass", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithCI)
		standIn, client := newReconcileStandIn(t)
		rig.writeUnmarked(t, 70, settledH5, 951, "in_progress", "")
		writeHead(t, rig.database, ciJobRepository, 70, settledH5, "open", rig.issue)
		rig.ageHead(t, 70)
		wantEvents(t, "k3 at H5 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH5),
			stateWant{"k3", settledH5, "no", "no_result"})
		rig.startIntake(t, rig.issue)
		standIn.concluded(settledH5, 951, "success")
		rig.reconciler(t, client, rig.markedWrites(t)).Pass(t.Context())
		if reads := standIn.runsRead(settledH5); reads == 0 {
			t.Fatal("the reconcile pass read nothing of H5 from GitHub")
		}
		rig.awaitSettlement(t, 70, 1)
		rig.awaitDueMarks(t, rig.issue, 2)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 2 {
			t.Fatalf("the reconcile's write of #70's run at H5, its suite's completion and its settlement left %d marks of %s, want 2", marks, rig.issue)
		}
		wantCISuccess(t, "the settle after the reconcile pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH5), settledH5)
	})
	t.Run("4a an expired current head, written again by the reconcile pass", func(t *testing.T) {
		t.Parallel()
		expiredAndRecovered(t)
	})
	t.Run("4a(i) the recovered record expires again with a rerun in progress", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun the pass wrote", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
	})
	t.Run("4a(ii) the recovered record expires again and GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.answer(settledH6, http.StatusInternalServerError)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass whose read failed, with no record left", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4a(iii) the recovered record expires again and GitHub answers no run", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client, _ := expiredAndRecovered(t)
		standIn.set(settledH6)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass GitHub answered with nothing", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4a(iii) a stamped head's record expires and GitHub answers no run", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		standIn.set(settledH6)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass GitHub answered with nothing, its stamp cleared", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4a(iv) the recovered record expires during the head's wait", func(t *testing.T) {
		t.Parallel()
		rig, standIn, _, reconciler := expiredAndRecovered(t)
		reads := standIn.runsRead(settledH6)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		reconciler.Pass(t.Context())
		if standIn.runsRead(settledH6) == reads {
			t.Fatal("the pass after the record expired during the head's wait read nothing of H6: the wait held it back")
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun the pass wrote at once", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
	})
	t.Run("4b a webhook's published yes expires and the pass writes a rerun in progress", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		standIn.running(settledH6, 962)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun the pass wrote", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
	})
	t.Run("4c(i) a webhook's published yes expires and GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		standIn.answer(settledH6, http.StatusInternalServerError)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		rig.reconcilePass(t, client)
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass whose read failed", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4c(ii) a stamped head's probe of its expired record fails", func(t *testing.T) {
		t.Parallel()
		rig, _, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		probes := &writerProbes{carriesErr: errors.New("the CI bucket answered no probe")}
		rig.reconciler(t, client, probes.wrap).Pass(t.Context())
		if probes.carried("70") == 0 {
			t.Fatal("the pass probed nothing of #70's expired record")
		}
		rig.awaitDueMark(t, rig.issue)
		if moved := rig.deadlinePassed(t, 70); moved {
			t.Fatal("#70's deadline is still passed after a probe that failed, want it moved on")
		}
		wantEvents(t, "a probe that failed", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4c(iii) a stamped head's deadline passes while the bucket cannot be bound", func(t *testing.T) {
		t.Parallel()
		rig, _, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		unbound := rig.reconciler(t, client, nil)
		unbound.Open = func() (cireconcile.Writer, error) { return nil, errors.New("the CI bucket is not there") }
		unbound.Pass(t.Context())
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a pass that could not bind the bucket", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4d one key of a current head expires while the other survives", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
		upper, upperName := strings.ToUpper(ciSettlementOwner[:1])+ciSettlementOwner[1:], strings.ToUpper(ciSettlementName[:1])+ciSettlementName[1:]
		rig.listener.webhook(upper, upperName, 70, settledH6, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		rig.listener.webhook(ciSettlementOwner, ciSettlementName, 70, settledH6, "other-job", 962, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		wantCISuccess(t, "k3 at H6 from the key under GitHub's case", eventsOfCheck(settleOwed(t, rig), "k3", settledH6), settledH6)
		first, last := rig.listener.expiresAt(upper, upperName, 70, settledH6), rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6)
		wantExpiresBefore(t, "#70's key under GitHub's case", first, "its key in the repository's case", last)
		if stored := rig.storedExpiry(t, 70); !stored.Equal(last.Truncate(time.Microsecond)) {
			t.Fatalf("#70's ci_record_expires_at is %s, want the later key's expiry %s", stored, last)
		}
		wantFutureMark(t, rig, first.Add(time.Second))
		rig.expireKey(t, upper, upperName, 70, settledH6)
		wantEvents(t, "k3 at H6 once the key that held its run expired", eventsOfCheck(settleWhenDue(t, rig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
		if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, settledH6, "k3"); row.ciCase != "absent" {
			t.Fatalf("k3 at H6 has ci_case %q, want absent", row.ciCase)
		}
	})
	t.Run("4e an overflowed key expires beside a key that holds the success", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
		upper, upperName := strings.ToUpper(ciSettlementOwner[:1])+ciSettlementOwner[1:], strings.ToUpper(ciSettlementName[:1])+ciSettlementName[1:]
		rig.listener.overflow(upper, upperName, 70, settledH6)
		rig.listener.webhook(ciSettlementOwner, ciSettlementName, 70, settledH6, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		wantEvents(t, "k3 at H6 beside the overflowed key", eventsOfCheck(settleOwed(t, rig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		overflowed := rig.listener.expiresAt(upper, upperName, 70, settledH6)
		wantExpiresBefore(t, "the overflowed key", overflowed, "the success's", rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6))
		wantFutureMark(t, rig, overflowed.Add(time.Second))
		rig.expireKey(t, upper, upperName, 70, settledH6)
		wantCISuccess(t, "k3 at H6 once the overflowed key expired", eventsOfCheck(settleWhenDue(t, rig), "k3", settledH6), settledH6)
	})
	t.Run("4e the same overflow at a former head schedules the same mark", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
		upper, upperName := strings.ToUpper(ciSettlementOwner[:1])+ciSettlementOwner[1:], strings.ToUpper(ciSettlementName[:1])+ciSettlementName[1:]
		rig.listener.overflow(upper, upperName, 70, settledH6)
		rig.listener.webhook(ciSettlementOwner, ciSettlementName, 70, settledH6, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		pushHead(t, rig.database, ciJobRepository, 70, "", settledH6, rig.issue, formerSecond(0))
		pushHead(t, rig.database, ciJobRepository, 70, settledH6, eachHeadH1, rig.issue, formerSecond(10))
		wantEvents(t, "k3 at the former head H6 beside the overflowed key", eventsOfCheck(settleOwed(t, rig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		overflowed := rig.listener.expiresAt(upper, upperName, 70, settledH6)
		wantExpiresBefore(t, "the overflowed key", overflowed, "the success's", rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6))
		wantFutureMark(t, rig, overflowed.Add(time.Second))
		rig.expireKey(t, upper, upperName, 70, settledH6)
		wantCISuccess(t, "k3 at the former head H6 once the overflowed key expired", eventsOfCheck(settleWhenDue(t, rig), "k3", settledH6), settledH6)
	})
	t.Run("4f(i) a stamped head's expired record under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.reconcilePass(t, client)
		if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
			t.Fatalf("the pass stamped #70 at %q, want H6", stamped)
		}
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		asked := standIn.requestCount()
		limited := rig.limitedReconciler(t, client, nil)
		limited.Pass(t.Context())
		if stamped := rig.stampedAt(t, 70); stamped != "" {
			t.Fatalf("the limited pass left #70 stamped at %q, want its stamp cleared", stamped)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "a limited pass over an expired stamped head", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		limited.Pass(t.Context())
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("a second limited pass left %d marks, want none", marks)
		}
		if after := standIn.requestCount(); after != asked {
			t.Fatalf("the limited passes asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4f(ii) 500 healthy heads before an expired one under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := publishedWebhookYes(t)
		rig.exec(t, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, ci_record_expires_at)
			select 'example-org/healthy', n, lpad(to_hex(n), 40, '0'), 'legion/work', 'main', 'open',
				now() - interval '1 hour', now(), now() + interval '1 hour'
			from generate_series(1001, 1500) as n`)
		rig.expireRecord(t, ciJobRepository, 70, settledH6)
		asked := standIn.requestCount()
		probes := &writerProbes{}
		rig.limitedReconciler(t, client, probes.wrap).Pass(t.Context())
		if others := probes.total() - probes.had("70") - probes.carried("70"); others != 0 {
			t.Fatalf("the limited pass probed %d records of the 500 healthy heads, want none", others)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the 501st head, expired, in one limited pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		if after := standIn.requestCount(); after != asked {
			t.Fatalf("the limited pass asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4f(iii) one repository's failure expires beside another's success under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		const widgets, gadgets = ciJobRepository, "example-org/gadgets"
		rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
		standIn, client := newReconcileStandIn(t)
		writeHead(t, rig.database, widgets, 70, settledH6, "open", rig.issue)
		writeHead(t, rig.database, gadgets, 80, settledH6, "open", rig.issue)
		rig.listener.webhook("example-org", "gadgets", 80, settledH6, checkStatesJob, 962, "completed", "failure", ciRunCompletedAt)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		settleOwed(t, rig.checkStatesRig)
		wantStateIn(t, "a success beside a failure", rig.checkStatesRig, widgets, settledH6, "unknown", "pass_and_fail")
		wantStateIn(t, "a failure beside a success", rig.checkStatesRig, gadgets, settledH6, "unknown", "pass_and_fail")
		rig.expireRecord(t, gadgets, 80, settledH6)
		rig.limitedReconciler(t, client, nil).Pass(t.Context())
		rig.awaitDueMark(t, rig.issue)
		settleOwed(t, rig.checkStatesRig)
		wantStateIn(t, "the success once the failure expired", rig.checkStatesRig, widgets, settledH6, "yes", "")
		wantStateIn(t, "the expired failure", rig.checkStatesRig, gadgets, settledH6, "unknown", "read_failed")
		if asked := standIn.requestCount(); asked != 0 {
			t.Fatalf("the limited pass asked GitHub %d times, want none", asked)
		}
	})
	t.Run("4f(iv) 500 refreshed keys before an expired one under an App-wide limit", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
		standIn, client := newReconcileStandIn(t)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		rig.ageHead(t, 70)
		wantCISuccess(t, "the webhook's success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
		rig.startIntake(t, rig.issue)
		const first, count = 1001, 500
		rig.exec(t, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
			select 'example-org/refreshed', n, lpad(to_hex(n), 40, '0'), 'legion/work', 'main', 'open', now() - interval '1 hour', now()
			from generate_series($1::int, $2::int) as n`, first, first+count-1)
		claims := make(map[int]cistore.State, count)
		for n := first; n < first+count; n++ {
			sha := fmt.Sprintf("%040x", n)
			rig.listener.webhook("example-org", "refreshed", n, sha, checkStatesJob, uint64(n), "completed", "success", ciRunCompletedAt)
			key := cistore.Key("example-org", "refreshed", strconv.Itoa(n), sha)
			st := rig.listener.state("example-org", "refreshed", n, sha)
			claimed, ok, err := rig.listener.store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
			if err != nil || !ok {
				t.Fatalf("claim the settlement of #%d = %t, %v; want it claimed", n, ok, err)
			}
			claims[n] = claimed
		}
		const refreshMargin = 5 * time.Second
		testwait.Until(t, "the record watch to write the 500 first deadlines", func() (int, bool) {
			written := rig.countRows(t, `select count(*) from pull_request_heads where repo = 'example-org/refreshed' and ci_record_expires_at is not null`)
			return written, written == count
		})
		rig.awaitRecordProcessed(t, 70, settledH6)
		var last time.Time
		for n := first; n < first+count; n++ {
			sha := fmt.Sprintf("%040x", n)
			if err := rig.database.Pool.QueryRow(t.Context(), `update pull_request_heads set ci_record_expires_at = now() + make_interval(secs => $2)
				where repo = 'example-org/refreshed' and number = $1 returning ci_record_expires_at`, n, refreshMargin.Seconds()).Scan(&last); err != nil {
				t.Fatalf("set the first deadline of #%d: %v", n, err)
			}
			before := rig.listener.revision("example-org", "refreshed", n, sha)
			marked, err := rig.listener.store.MarkSettled(cistore.Key("example-org", "refreshed", strconv.Itoa(n), sha), claims[n])
			if err != nil || !marked {
				t.Fatalf("mark the settlement of #%d = %t, %v; want it marked", n, marked, err)
			}
			if after := rig.listener.revision("example-org", "refreshed", n, sha); after <= before {
				t.Fatalf("the settlement of #%d left its key at revision %d, want past %d", n, after, before)
			}
			if put := rig.listener.expiresAt("example-org", "refreshed", n, sha).Add(-rig.listener.ttl); !put.Before(last) {
				t.Fatalf("the settlement of #%d was put at %s, not before the deadline %s set %s before it", n, put, last, refreshMargin)
			}
		}
		rig.exec(t, `update pull_request_heads set ci_record_expires_at = $2 where repo = $1 and number = 70`, ciJobRepository, last.Add(time.Second))
		testwait.Until(t, "the record watch to move the 500 deadlines past #70's", func() (int, bool) {
			moved := rig.countRows(t, `select count(*) from pull_request_heads h where h.repo = 'example-org/refreshed'
				and h.ci_record_expires_at > (select ci_record_expires_at from pull_request_heads where repo = $1 and number = 70)`, ciJobRepository)
			return moved, moved == count
		})
		rig.listener.expire(ciSettlementOwner, ciSettlementName, 70, settledH6)
		rig.awaitExpired(t, 70, settledH6)
		if due := rig.countRows(t, `select count(*) from pull_request_heads where repo = 'example-org/refreshed' and ci_record_expires_at <= now()`); due != 0 {
			t.Fatalf("%d of the refreshed heads are due once #70's record expired, want none", due)
		}
		asked := standIn.requestCount()
		probes := &writerProbes{}
		rig.limitedReconciler(t, client, probes.wrap).Pass(t.Context())
		if others := probes.total() - probes.had("70") - probes.carried("70"); others != 0 {
			t.Fatalf("the limited pass probed %d records of the 500 refreshed heads, want none", others)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the expired head behind 500 refreshed ones, in one limited pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
		if after := standIn.requestCount(); after != asked {
			t.Fatalf("the limited pass asked GitHub %d times, want none", after-asked)
		}
	})
	t.Run("4g(i) a success after the start, then its quiet expiry", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{currentHeadExpiry: true, noSummaryLoop: true})
		writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
		settleOwed(t, rig.checkStatesRig)
		if marks := rig.countRows(t, `select count(*) from check_states_owed`); marks != 0 {
			t.Fatalf("%d marks are left with no CI record, want none: no expiry is scheduled", marks)
		}
		rig.runWatchOnly(t, rig.listener.uri)
		rig.settleAttach(t)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		rig.awaitRecordProcessed(t, 70, settledH6)
		rig.awaitDueMark(t, rig.issue)
		wantCISuccess(t, "the success after the start", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
		wantFutureMark(t, rig.checkStatesRig, rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6).Add(time.Second))
		rig.expireKey(t, ciSettlementOwner, ciSettlementName, 70, settledH6)
		wantEvents(t, "k3 at H6 once its record expired", eventsOfCheck(settleWhenDue(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4g(ii) an overflow after the settlement", func(t *testing.T) {
		t.Parallel()
		rig := rig4g(t)
		rig.listener.settleRecord(ciSettlementOwner, ciSettlementName, 70, settledH6)
		rig.awaitRecordProcessed(t, 70, settledH6)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the claim and the settlement of #70 left %d marks, want none", marks)
		}
		overflowed := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, settledH6)
		if !overflowed.SettledEmitted {
			t.Fatalf("the record of #70 is not settled before its overflow: %+v", overflowed)
		}
		var runs []contracts.CIObservation
		longName := strings.Repeat("<", 2044)
		for i := range 60 {
			runs = append(runs, contracts.CIObservation{Owner: ciSettlementOwner, Repo: ciSettlementName,
				Number: "70", SHA: settledH6, CheckName: fmt.Sprintf("%s%04d", longName, i),
				CheckRunID: uint64(1000 + i), Status: "completed", Conclusion: "success", ObservedAt: ciRunCompletedAt})
		}
		head := contracts.CIHead{Owner: ciSettlementOwner, Repo: ciSettlementName, Number: "70", SHA: settledH6}
		if _, err := rig.listener.writer().RecordHeadRuns(testwait.Context(t), head, runs); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("write an oversized batch into the settled record: %v, want ErrTooLarge", err)
		}
		if st := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, settledH6); !st.Overflowed || !st.SettledEmitted {
			t.Fatalf("the refused batch left %+v, want the settled snapshot kept and marked overflowed", st)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the overflow after the settlement", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "unknown", "read_failed"})
	})
	t.Run("4g(iv) a rerun while the claim of the published settlement is attached", func(t *testing.T) {
		t.Parallel()
		rig := rig4g(t)
		key := cistore.Key(ciSettlementOwner, ciSettlementName, "70", settledH6)
		st := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, settledH6)
		claimed, ok, err := rig.listener.store.ClaimSettlement(key, st.Hash(), st.Generation, time.Now().Add(time.Hour).UnixMilli(), 0)
		if err != nil || !ok {
			t.Fatalf("claim the settlement of #70 = %t, %v; want it claimed", ok, err)
		}
		rig.awaitRecordProcessed(t, 70, settledH6)
		if marks := dueMarks(t, rig.database); marks != 0 {
			t.Fatalf("the claim of the current generation left %d marks, want none", marks)
		}
		rig.record(70, settledH6, checkStatesJob, 962, "in_progress", "")
		if rerun := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, settledH6); rerun.Claim == nil || rerun.Claim.Generation != claimed.Generation || rerun.Generation == claimed.Generation {
			t.Fatalf("the rerun left the record at generation %d with the claim %+v, want the claim of generation %d attached", rerun.Generation, rerun.Claim, claimed.Generation)
		}
		rig.awaitDueMark(t, rig.issue)
		wantEvents(t, "the rerun under the old claim", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
			stateWant{"k3", settledH6, "no", "no_result"})
		if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, settledH6, "k3"); row.ciCase != ciCaseNotCompleted {
			t.Fatalf("k3 at H6 has ci_case %q, want %s", row.ciCase, ciCaseNotCompleted)
		}
	})
	t.Run("4h(i) the refusal before the webhook's success", func(t *testing.T) {
		t.Parallel()
		refusedThenExpired(t, false)
	})
	t.Run("4h(ii) the webhook's success settles while the refused read is in flight", func(t *testing.T) {
		t.Parallel()
		refusedThenExpired(t, true)
	})
	for _, order := range []struct {
		name     string
		inFlight bool
	}{{"4h(iii) after (i)", false}, {"4h(iii) after (ii)", true}} {
		for _, marked := range []bool{true, false} {
			mode := "beside a listener that marks records"
			if !marked {
				mode = "beside the older listener"
			}
			t.Run(order.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				rig, standIn, client := refusedThenExpired(t, order.inFlight)
				refused, stamped := standIn.runsRead(settledH6), standIn.runsRead(settledH7)
				standIn.concluded(settledH7, 971, "success")
				if marked {
					rig.expireRecord(t, ciJobRepository, 71, settledH7)
					rig.listener.webhook(ciSettlementOwner, ciSettlementName, 72, settledH8, checkStatesJob, 981, "in_progress", "", "")
				} else {
					rig.listener.expire(ciSettlementOwner, ciSettlementName, 71, settledH7)
					rig.oldWebhook(t, 71, settledH7, 971, "in_progress", "")
					rig.awaitRecordProcessed(t, 71, settledH7)
					rig.wantFallbackOnly(t, 71, settledH7)
				}
				rig.reconcilePass(t, client)
				if reads := standIn.runsRead(settledH6); reads != refused {
					t.Fatalf("the pass read the refused H6 %d more times, want none", reads-refused)
				}
				if reads := standIn.runsRead(settledH7); reads == stamped {
					t.Fatal("the pass did not read the stamped H7 whose record expired")
				}
				if st := rig.listener.state(ciSettlementOwner, ciSettlementName, 71, settledH7); len(st.Checks) == 0 {
					t.Fatalf("the pass wrote H7 no record: %+v", st)
				}
			})
		}
	}
	for _, stamped71 := range []bool{true, false} {
		name := "4i(i) both stamped, the earlier key expires"
		if !stamped71 {
			name = "4i(ii) the healthy key's head unstamped, the earlier key expires"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
			standIn, client := newReconcileStandIn(t)
			rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
			rig.record(71, eachHeadH1, checkStatesJob, 902, "completed", "success")
			wantExpiresBefore(t, "#70's key", rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 70, eachHeadH1),
				"#71's", rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 71, eachHeadH1))
			for _, number := range []int{70, 71} {
				writeHead(t, rig.database, ciJobRepository, number, eachHeadH1, "open", rig.issue)
				rig.ageHead(t, number)
			}
			settleOwed(t, rig.checkStatesRig)
			for _, number := range []int{70, 71} {
				if stored, want := rig.storedExpiry(t, number), rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, number, eachHeadH1); !stored.Equal(want.Truncate(time.Microsecond)) {
					t.Fatalf("#%d's ci_record_expires_at is %s, want its own key's expiry %s", number, stored, want)
				}
			}
			rig.reconcilePass(t, client)
			for _, number := range []int{70, 71} {
				if stamped := rig.stampedAt(t, number); stamped != eachHeadH1 {
					t.Fatalf("the pass stamped #%d at %q, want H1", number, stamped)
				}
			}
			if !stamped71 {
				rig.exec(t, `update pull_request_heads set ci_read_sha = null where repo = $1 and number = 71`, ciJobRepository)
			}
			healthy := rig.storedExpiry(t, 71)
			rig.expireRecord(t, ciJobRepository, 70, eachHeadH1)
			standIn.concluded(eachHeadH1, 901, "success")
			probes := &writerProbes{}
			rig.reconciler(t, client, probes.wrap).Pass(t.Context())
			if stamped71 && probes.carried("71")+probes.had("71") != 0 {
				t.Fatalf("the pass probed the stamped, healthy #71 %d times, want none", probes.carried("71")+probes.had("71"))
			}
			if !stamped71 {
				if had := probes.had("71"); had != 0 {
					t.Fatalf("the check of expired heads probed the healthy #71 %d times, want none", had)
				}
				if probes.carried("71") == 0 {
					t.Fatal("the pass did not take up the unstamped #71")
				}
			}
			if after := rig.storedExpiry(t, 71); !after.Equal(healthy) {
				t.Fatalf("#71's deadline moved from %s to %s, want it untouched", healthy, after)
			}
			if reads := standIn.runsRead(eachHeadH1); reads == 0 {
				t.Fatal("the pass did not read #70's expired head from GitHub")
			}
			if st := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); len(st.Checks) == 0 {
				t.Fatalf("the pass wrote #70 no record: %+v", st)
			}
		})
	}
	t.Run("6(a) beside a listener that marks records, with verification off", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := jobBNeverDelivered(t, false)
		revision := rig.listener.revision(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
		rig.reconcilePass(t, client)
		if reads := standIn.runsRead(eachHeadH1); reads != 0 {
			t.Fatalf("the pass read H1 %d times, want none: its record carries it", reads)
		}
		if after := rig.listener.revision(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); after != revision {
			t.Fatalf("the pass wrote H1's record (revision %d to %d), want it unchanged", revision, after)
		}
		rig.owe(t, rig.issue)
		if events := settleOwed(t, rig.checkStatesRig); len(events) != 0 {
			t.Fatalf("a settle after the pass published %v, want nothing", eventLines(events))
		}
		wantJobBAbsent(t, rig)
	})
	t.Run("6(b) with verification on, job B's run created after the verify read", func(t *testing.T) {
		t.Parallel()
		rig, standIn, client := jobBNeverDelivered(t, true)
		reads := standIn.runsRead(eachHeadH1)
		if reads == 0 {
			t.Fatal("the verify pass read nothing of H1")
		}
		reconciler := rig.reconciler(t, client, nil)
		reconciler.Pass(t.Context())
		reconciler.Verify(t.Context())
		if after := standIn.runsRead(eachHeadH1); after != reads {
			t.Fatalf("the passes after the verify read H1 %d more times, want none", after-reads)
		}
		wantJobBAbsent(t, rig)
	})
	t.Run("6(c) beside the older listener, the pass reads the carried head", func(t *testing.T) {
		t.Parallel()
		rig := newCISettlementRig(t, checkStatesWithTwoJobs)
		standIn, client := newReconcileStandIn(t)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		rig.ageHead(t, 70)
		rig.startIntake(t, rig.issue)
		rig.oldWebhook(t, 70, eachHeadH1, 901, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		wantCISuccess(t, "job A's success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
		rig.exec(t, `update pull_request_heads set ci_read_sha = head_sha where repo = $1 and number = 70`, ciJobRepository)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		rig.wantFallbackOnly(t, 70, eachHeadH1)
		standIn.set(eachHeadH1, checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success"),
			checkRunAnswer(eachHeadH1, checkStatesJobB, 902, "completed", "success"))
		rig.reconcilePass(t, client)
		if reads := standIn.runsRead(eachHeadH1); reads == 0 {
			t.Fatal("the pass beside the older listener read nothing of H1")
		}
		rig.awaitSettlement(t, 70, 2)
		events := settleOwed(t, rig.checkStatesRig)
		wantEvents(t, "job B's run the pass recovered", eventsOfCheck(events, "k4", eachHeadH1), stateWant{"k4", eachHeadH1, "yes", ""})
	})
}

// TestAWriteWhileTheCIRecordWatchsConnectionIsReplacedSettles is case 4g(iii) of
// TestTheSettlerTakesCIResultsFromTheListenersRecordAlone: in a process with no GitHub App key,
// where the record watch alone marks, a record written while the watch's NATS connection is cut and
// replaced still marks the issue, and the settle publishes k3 at H6 yes; the watch keeps the shared
// hold it took once, across both connections, with no new take-over.
func TestAWriteWhileTheCIRecordWatchsConnectionIsReplacedSettles(t *testing.T) {
	t.Parallel()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	proxy := testnats.StartProxy(t, rig.listener.uri)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	settleOwed(t, rig.checkStatesRig)
	clients := rig.runWatchOnly(t, proxy.URL())
	rig.settleAttach(t)
	holder := rig.watchHolder(t)
	proxy.Cut()
	for _, client := range clients() {
		client.Connection().Close()
	}
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	proxy.Restore()
	rig.awaitDueMark(t, rig.issue)
	wantCISuccess(t, "the write in the gap", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	if again := rig.watchHolder(t); again != holder {
		t.Fatalf("the CI record watch's hold is %q after the replaced connection, want %q still: no new take-over", again, holder)
	}
}

// TestARecordMadeAgainAfterItsDeadlineIsReadWholeAtTheNextPass: with no CI record watch running,
// as in a process whose watch is detached, #70 of ACME-1 is open at H6 and stamped read, the record
// of k3's job's success that the settler published yes has expired with the deadline the row
// holds, and a webhook of job B makes the record again, whole and holding job B's run alone with
// its suite's facts. The settle reads k3 no, its CI case absent, and leaves the passed deadline as
// it is; the next reconcile pass, though that record carries the head, reads the head whole from
// GitHub, which lists both jobs' runs, and writes k3's job's run; and the settle after it
// publishes k3 yes. It fails where the settle moves a passed deadline on, where the pass moves on
// the deadline of a record still there with no read, and where the pass stamps a carried head
// whose deadline had passed with no read.
func TestARecordMadeAgainAfterItsDeadlineIsReadWholeAtTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	wantCISuccess(t, "the record before it expired", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	rig.exec(t, `update pull_request_heads set ci_read_sha = head_sha, ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = 70`, ciJobRepository)
	rig.listener.expire(ciSettlementOwner, ciSettlementName, 70, settledH6)
	rig.record(70, settledH6, checkStatesJobB, 962, "completed", "success")
	if again := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, settledH6); !again.RunsWhole || len(again.Checks) != 1 || len(again.Runs) != 0 {
		t.Fatalf("the record made again is %+v, want it whole and holding job B's run alone", again)
	}
	standIn.set(settledH6, checkRunAnswer(settledH6, checkStatesJob, 961, "completed", "success"),
		checkRunAnswer(settledH6, checkStatesJobB, 962, "completed", "success"))

	rig.owe(t, rig.issue)
	wantEvents(t, "k3 at H6 in the record made again", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
		stateWant{"k3", settledH6, "no", "no_result"})
	if row, _ := publishedRow(t, rig.database, rig.issue, ciJobRepository, settledH6, "k3"); row.ciCase != ciCaseAbsent {
		t.Fatalf("k3 at H6 has ci_case %q in the record made again, want %s", row.ciCase, ciCaseAbsent)
	}
	if !rig.deadlinePassed(t, 70) {
		t.Fatal("the settle moved #70's passed deadline on, so no pass finds the record made again")
	}

	rig.reconcilePass(t, client)
	if reads := standIn.runsRead(settledH6); reads != 1 {
		t.Fatalf("the pass read H6's check runs %d times, want once: a record that carries its head past the row's deadline is read whole", reads)
	}
	if run := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, settledH6).Checks[contracts.CheckNameKey(checkStatesJob)]; run.CheckRunID != 961 {
		t.Fatalf("the record after the pass holds k3's job's run %+v, want run 961", run)
	}

	rig.owe(t, rig.issue)
	wantCISuccess(t, "the settle after the pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
}

func expiredAndRecovered(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client, *cireconcile.Reconciler) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	rig.record(70, settledH6, checkStatesJob, 961, "in_progress", "")
	rig.awaitRecordProcessed(t, 70, settledH6)
	wantEvents(t, "k3 at H6 while its run goes on", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6),
		stateWant{"k3", settledH6, "no", "no_result"})
	reconciler := rig.reconciler(t, client, rig.markedWrites(t))
	reconciler.Pass(t.Context())
	if stamped := rig.stampedAt(t, 70); stamped != settledH6 {
		t.Fatalf("the first pass stamped #70 at %q, want H6, which the webhook's record carries", stamped)
	}
	rig.expireRecord(t, ciJobRepository, 70, settledH6)
	if left := dueMarks(t, rig.database); left != 0 {
		t.Fatalf("the record's expiry left %d marks, want none: no write marks it", left)
	}
	standIn.concluded(settledH6, 961, "success")
	reconciler.Pass(t.Context())
	rig.startSummaryLoop(t)
	rig.awaitSettlement(t, 70, 1)
	rig.awaitDueMarks(t, rig.issue, 3)
	if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 3 {
		t.Fatalf("the reconcile's write of #70's run at H6, the suite it added, the suite's completion and the settlement left %d marks of %s, want 3", marks, rig.issue)
	}
	rig.awaitSettled(t, 70, settledH6)
	rig.awaitRecordProcessed(t, 70, settledH6)
	wantCISuccess(t, "the settle after the reconcile pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	return rig, standIn, client, reconciler
}

func publishedWebhookYes(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRig(t, checkStatesWithCI)
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	rig.awaitSettlement(t, 70, 1)
	rig.awaitSettled(t, 70, settledH6)
	rig.awaitRecordProcessed(t, 70, settledH6)
	wantCISuccess(t, "the webhook's success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	return rig, standIn, client
}

type writerProbes struct {
	mu         sync.Mutex
	carries    map[string]int
	has        map[string]int
	carriesErr error
}

func (p *writerProbes) wrap(writer cireconcile.Writer) cireconcile.Writer {
	return &probedWriter{Writer: writer, probes: p}
}

func (p *writerProbes) carried(number string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.carries[number]
}

func (p *writerProbes) had(number string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.has[number]
}

type probedWriter struct {
	cireconcile.Writer
	probes *writerProbes
}

func (w *probedWriter) CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error) {
	w.probes.mu.Lock()
	if w.probes.carries == nil {
		w.probes.carries = map[string]int{}
	}
	w.probes.carries[number]++
	err := w.probes.carriesErr
	w.probes.mu.Unlock()
	if err != nil {
		return cistore.Carriage{}, err
	}
	return w.Writer.CarriesHead(owner, repo, number, sha)
}

func (w *probedWriter) HasRecord(ctx context.Context, owner, repo, number, sha string) (bool, time.Time, error) {
	w.probes.mu.Lock()
	if w.probes.has == nil {
		w.probes.has = map[string]int{}
	}
	w.probes.has[number]++
	w.probes.mu.Unlock()
	return w.Writer.HasRecord(ctx, owner, repo, number, sha)
}

func (r *ciSettlementRig) deadlinePassed(t *testing.T, number int) bool {
	t.Helper()
	var passed bool
	if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(ci_record_expires_at <= now(), false) from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&passed); err != nil {
		t.Fatalf("read the deadline of #%d: %v", number, err)
	}
	return passed
}

func (r *checkStatesRig) storedExpiry(t *testing.T, number int) time.Time {
	t.Helper()
	var at time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&at); err != nil {
		t.Fatalf("read the expiry of #%d: %v", number, err)
	}
	return at
}

func (r *checkStatesRig) expireKey(t *testing.T, owner, repo string, number int, sha string) {
	t.Helper()
	r.listener.expire(owner, repo, number, sha)
	r.exec(t, `update check_states_owed set due_at = now() where issue_key = $1 and due_at > now()`, r.issue)
}

func wantExpiresBefore(t *testing.T, firstName string, first time.Time, laterName string, later time.Time) {
	t.Helper()
	if !first.Before(later) {
		t.Fatalf("%s expires at %s and %s at %s, want %s first: it is put first", firstName, first, laterName, later, firstName)
	}
}

func wantFutureMark(t *testing.T, rig *checkStatesRig, due time.Time) {
	t.Helper()
	var marks, dueNow int
	var at time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where due_at <= now()), coalesce(max(due_at), 'epoch')
		from check_states_owed where issue_key = $1`, rig.issue).Scan(&marks, &dueNow, &at); err != nil {
		t.Fatalf("read the marks of %s: %v", rig.issue, err)
	}
	if marks != 1 || dueNow != 0 || at.Sub(due).Abs() > time.Microsecond {
		t.Fatalf("%s holds %d marks, %d due now, the last due at %s; want one, due at %s", rig.issue, marks, dueNow, at, due)
	}
}

func settleWhenDue(t *testing.T, rig *checkStatesRig) []checkStatesEvent {
	t.Helper()
	testwait.Until(t, "a mark of "+rig.issue+" to fall due", func() (int, bool) {
		due := dueCheckStateMarks(t, rig.database)
		return due, due > 0
	})
	return settleOwed(t, rig)
}

func (r *ciSettlementRig) ageHead(t *testing.T, number int) {
	t.Helper()
	r.exec(t, `update pull_request_heads set event_at = now() - interval '1 hour' where repo = $1 and number = $2`, ciJobRepository, number)
}

func (r *ciSettlementRig) stampedAt(t *testing.T, number int) string {
	t.Helper()
	var stamped *string
	if err := r.database.Pool.QueryRow(t.Context(), `select ci_read_sha from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&stamped); err != nil {
		t.Fatalf("read the stamp of #%d: %v", number, err)
	}
	if stamped == nil {
		return ""
	}
	return *stamped
}

func (r *ciSettlementRig) expireRecord(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	r.awaitRecordProcessedOf(t, repo, number, sha)
	r.listener.expire(owner, name, number, sha)
	r.exec(t, `update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = $2`, repo, number)
	r.awaitExpiredOf(t, repo, number, sha)
}

func (r *ciSettlementRig) awaitExpired(t *testing.T, number int, sha string) {
	t.Helper()
	r.awaitExpiredOf(t, ciJobRepository, number, sha)
}

func (r *ciSettlementRig) awaitExpiredOf(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	key := cistore.Key(owner, name, strconv.Itoa(number), sha)
	bucket := r.listener.bucket()
	testwait.Until(t, fmt.Sprintf("the record of %s#%d at %.6s to expire and its deadline to pass", repo, number, sha), func() (bool, bool) {
		_, err := bucket.Get(t.Context(), key)
		if !errors.Is(err, jetstream.ErrKeyNotFound) {
			return false, false
		}
		passed := r.countRows(t, `select count(*) from pull_request_heads where repo = $1 and number = $2 and ci_record_expires_at <= now()`, repo, number) == 1
		return passed, passed
	})
}

func (r *checkStatesRig) countRows(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return count
}

func (g *reconcileStandIn) requestCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

func (p *writerProbes) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for _, count := range p.carries {
		total += count
	}
	for _, count := range p.has {
		total += count
	}
	return total
}

func (r *ciSettlementRig) limitedReconciler(t *testing.T, client *githubapp.Client, wrap func(cireconcile.Writer) cireconcile.Writer) *cireconcile.Reconciler {
	t.Helper()
	reconciler := r.reconciler(t, client, wrap)
	reconciler.Limits = ratelimit.New(r.database.Pool)
	if _, err := reconciler.Limits.Record(t.Context(), githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record an App-wide rate limit: %v", err)
	}
	return reconciler
}

func wantStateIn(t *testing.T, what string, rig *checkStatesRig, repo, head, state, reason string) {
	t.Helper()
	row, held := publishedRow(t, rig.database, rig.issue, repo, head, "k3")
	if !held || row.state != state || row.reason != reason {
		t.Fatalf("%s: k3 at %s@%.7s is published %+v (held %v), want %s for %q", what, repo, head, row, held, state, reason)
	}
}

func (r *ciSettlementRig) awaitSettled(t *testing.T, number int, sha string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener marking the record of #%d at %.7s settled", number, sha), func() (bool, bool) {
		settled := r.listener.state(ciSettlementOwner, ciSettlementName, number, sha).SettledEmitted
		return settled, settled
	})
}

func (r *ciSettlementRig) runWatchOnly(t *testing.T, url string) (clients func() []*bus.Client) {
	t.Helper()
	leases, err := delivery.ReserveIntakeLeases(r.callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	var mu sync.Mutex
	var connected []*bus.Client
	ctx, cancel := context.WithCancel(context.Background())
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*bus.Client, error) {
			client, err := bus.Connect([]string{url}, bus.WithName(name))
			if err == nil {
				mu.Lock()
				connected = append(connected, client)
				mu.Unlock()
			}
			return client, err
		},
		Pool:       r.database.Pool,
		Leases:     leases,
		Broker:     r.served.deps.Events,
		Attributor: r.served.deps.Attributor,
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes with no GitHub App key: %v", err)
	}
	testcleanup.Add(t, func() {
		cancel()
		stop()
	})
	return func() []*bus.Client {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(connected)
	}
}

func (r *ciSettlementRig) settleAttach(t *testing.T) {
	t.Helper()
	r.awaitDueMark(t, r.issue)
	if events := settleOwed(t, r.checkStatesRig); len(events) != 0 {
		t.Fatalf("the settle of the watch's attach mark published %v, want nothing: no state changed", eventLines(events))
	}
	if left := dueMarks(t, r.database); left != 0 {
		t.Fatalf("%d marks are left once the attach mark is settled, want none", left)
	}
}

func (r *ciSettlementRig) watchHolder(t *testing.T) string {
	t.Helper()
	var holder string
	if err := r.database.Pool.QueryRow(t.Context(),
		`select holder::text from duty_holds where name = 'dispatch-ci-record-watch' and expires_at > now()`).Scan(&holder); errors.Is(err, pgx.ErrNoRows) {
		return ""
	} else if err != nil {
		t.Fatalf("read the CI record watch's hold: %v", err)
	}
	return holder
}

func rig4g(t *testing.T) *ciSettlementRig {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{noSummaryLoop: true})
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	settleOwed(t, rig.checkStatesRig)
	rig.runWatchOnly(t, rig.listener.uri)
	rig.settleAttach(t)
	rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
	rig.awaitRecordProcessed(t, 70, settledH6)
	rig.awaitDueMark(t, rig.issue)
	wantCISuccess(t, "the success after the start", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	return rig
}

func refusedThenExpired(t *testing.T, inFlight bool) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRig(t, checkStatesWithCI)
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, settledH6, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, settledH7, "open", "")
	rig.ageHead(t, 70)
	rig.ageHead(t, 71)
	rig.startIntake(t, rig.issue)
	rig.record(71, settledH7, checkStatesJob, 971, "completed", "success")
	rig.awaitSettlement(t, 71, 1)
	rig.awaitSettled(t, 71, settledH7)
	rig.awaitRecordProcessed(t, 71, settledH7)
	standIn.answer(settledH6, http.StatusNotFound)
	settle := func() {
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, settledH6)
		rig.awaitRecordProcessed(t, 70, settledH6)
		wantCISuccess(t, "the webhook's success at H6", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", settledH6), settledH6)
	}
	gaveUp := func() {
		t.Helper()
		if given := rig.countRows(t, `select count(*) from pull_request_heads where repo = $1 and number = 70 and ci_gave_up_sha = head_sha`, ciJobRepository); given != 1 {
			t.Fatal("the pass did not give up #70 at H6, which GitHub refused")
		}
		if stamped := rig.stampedAt(t, 71); stamped != settledH7 {
			t.Fatalf("the pass stamped #71 at %q, want H7", stamped)
		}
	}
	if !inFlight {
		rig.reconcilePass(t, client)
		gaveUp()
		rig.awaitDueMark(t, rig.issue)
		settleOwed(t, rig.checkStatesRig)
		settle()
	} else {
		arrived, release := standIn.hold(settledH6)
		passed := make(chan struct{})
		go func() {
			defer close(passed)
			rig.reconcilePass(t, client)
		}()
		testwait.Until(t, "the pass's read of H6", func() (bool, bool) {
			select {
			case <-arrived:
				return true, true
			default:
				return false, false
			}
		})
		settle()
		if marks := rig.countRows(t, `select count(*) from check_states_owed where issue_key = $1`, rig.issue); marks != 0 {
			t.Fatalf("the settle before the refusal left %d marks of %s, want none: the head was not given up then", marks, rig.issue)
		}
		release()
		testwait.Until(t, "the pass to end", func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
				return false, false
			}
		})
		gaveUp()
		rig.awaitDueMark(t, rig.issue)
		if events := settleOwed(t, rig.checkStatesRig); len(events) != 0 {
			t.Fatalf("the settle of the refusal's mark published %v, want nothing: k3 at H6 stays yes", eventLines(events))
		}
	}
	wantFutureMark(t, rig.checkStatesRig, rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6).Add(time.Second))
	rig.expireKey(t, ciSettlementOwner, ciSettlementName, 70, settledH6)
	rig.exec(t, `update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = 70`, ciJobRepository)
	wantEvents(t, "k3 at the given-up H6 once its record expired", eventsOfCheck(settleWhenDue(t, rig.checkStatesRig), "k3", settledH6),
		stateWant{"k3", settledH6, "unknown", "read_failed"})
	return rig, standIn, client
}

func jobBNeverDelivered(t *testing.T, verify bool) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithTwoJobs, checkStatesRigOptions{ciVerify: verify})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	rig.record(70, eachHeadH1, checkStatesJob, 901, "in_progress", "")
	rig.awaitDueMark(t, rig.issue)
	settleOwed(t, rig.checkStatesRig)
	jobA := checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success")
	jobB := checkRunAnswer(eachHeadH1, checkStatesJobB, 902, "completed", "success")
	if verify {
		standIn.set(eachHeadH1, jobA)
	} else {
		standIn.set(eachHeadH1, jobA, jobB)
	}
	rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
	if verify {
		verifyRead(t, rig.reconciler(t, client, nil), standIn, eachHeadH1, 0)
		standIn.set(eachHeadH1, jobA, jobB)
	}
	rig.awaitSettlement(t, 70, 1)
	wantCISuccess(t, "job A's late success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
	wantJobBAbsent(t, rig)
	return rig, standIn, client
}

func wantJobBAbsent(t *testing.T, rig *ciSettlementRig) {
	t.Helper()
	row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k4")
	if !held || row.state != "no" || row.ciCase != "absent" {
		t.Fatalf("k4 at H1 is published %+v (held %v), want no with CI case absent: job B's run was never recovered", row, held)
	}
}

// TestAnUnsuccessfulVerificationAtACurrentHeadPublishesTheRecordState: with the listener's
// verification on (ENVOY_CI_VERIFY), #70 of ACME-1 is open at H1, whose success of k3's job a verify
// pass read, the listener settled and the settler published yes. A rerun starts in a suite of its
// own: its workflow_run delivery lands first, and the mark the record watch leaves for the suite's
// facts is settled with nothing to publish (suiteRequested). The rerun's first check-run webhook is
// its terminal failure: the record stays settlement-ready, and the record watch marks ACME-1 once
// for that write, which moves the success into the record's other runs (cistore.State.Runs) that
// the selection reads; the listener asks Dispatch to verify the new snapshot.
//
//   - (a) GitHub refuses the read for good (404): the verify pass marks ACME-1 before it deletes
//     the request, a mark beside the rerun's, and never marks the record verified, and the settle
//     publishes k3 no for fail.
//   - (b) GitHub answers 500 to every read, the request is then deleted unanswered, as Dispatch
//     deletes one whose read it gives up, and the listener gives the episode up at the request's
//     next timeout: its record holds the give-up (VerifyStopped, the snapshot's hash, with no
//     claim) and no settlement. The record watch marks ACME-1 for that write, beside the rerun's
//     mark, and the settle publishes k3 no for fail while GitHub still answers 500.
//   - (c) GitHub answers the failure: the verify pass marks the record verified and the listener
//     settles it. Neither the verify pass nor the record watch marks beyond the rerun's write, so
//     ACME-1's two marks are the rerun's and the settlement's (handleChecksEnvelope), and the
//     settle publishes k3 no for fail.
//
// The server's stand-in logs no request. It fails at a settler that appends no
// check.state_changed; with the verify pass's mark of a refusal off, (a) publishes nothing.
func TestAnUnsuccessfulVerificationAtACurrentHeadPublishesTheRecordState(t *testing.T) {
	t.Parallel()
	t.Run("(a) GitHub refuses the read for good", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, eachHeadH1, 902)
		before := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
		standIn.answer(eachHeadH1, http.StatusNotFound)
		reads := standIn.runsRead(eachHeadH1)
		rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
		verifyRead(t, reconciler, standIn, eachHeadH1, reads)
		rig.awaitDueMarks(t, rig.issue, 2)
		if after := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1); after.VerifiedRev != before.VerifiedRev {
			t.Fatalf("the refused verify marked the record verified (revision %d to %d), want it left", before.VerifiedRev, after.VerifiedRev)
		}
		wantEvents(t, "the refused rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "fail"})
	})
	t.Run("(b) the listener gives the episode up while GitHub answers 500", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, eachHeadH1, 902)
		rig.stopSummary()
		fake, passes := rig.summaryOnFakeClock(t)
		standIn.answer(eachHeadH1, http.StatusInternalServerError)
		reads := standIn.runsRead(eachHeadH1)
		rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
		passes.awaitRecord(t, fake, rig.listener, 70, eachHeadH1)
		writer := rig.listener.writer()
		request := testwait.Until(t, "the listener's first verify request for the rerun", func() (contracts.CIVerifyRequest, bool) {
			fake.Advance(20 * time.Millisecond)
			requests, err := writer.VerifyRequests(testwait.Context(t))
			if err != nil {
				t.Fatalf("read verify requests: %v", err)
			}
			if len(requests) == 1 {
				return requests[0], true
			}
			return contracts.CIVerifyRequest{}, false
		})
		verifyRead(t, reconciler, standIn, eachHeadH1, reads)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		if marks := dueMarks(t, rig.database); marks != 1 {
			t.Fatalf("the rerun and a verify read that failed left %d marks, want the rerun's alone", marks)
		}
		if err := writer.DoneVerifying(testwait.Context(t), request); err != nil {
			t.Fatalf("delete the unanswered verify request as Dispatch does when it gives its read up: %v", err)
		}
		passes.awaitRecord(t, fake, rig.listener, 70, eachHeadH1)
		passes.advance(t, fake, 2*time.Minute+20*time.Millisecond)
		stopped := testwait.Until(t, "the listener giving the episode up", func() (cistore.State, bool) {
			fake.Advance(20 * time.Millisecond)
			st := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
			return st, st.VerifyStops > 0
		})
		if stopped.Claim != nil || stopped.VerifyStopped != stopped.Hash() || stopped.VerifyStops != 1 || stopped.SettledEmitted {
			t.Fatalf("the listener's give-up of its deleted request left %+v, want the episode stopped once without a claim or settlement", stopped)
		}
		rig.awaitDueMarks(t, rig.issue, 2)
		wantEvents(t, "the given-up rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "fail"})
	})
	t.Run("(c) GitHub answers the failure", func(t *testing.T) {
		t.Parallel()
		rig, standIn, reconciler := verifiedYes(t)
		rig.suiteRequested(t, 70, eachHeadH1, 902)
		standIn.set(eachHeadH1, checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success"),
			checkRunAnswer(eachHeadH1, checkStatesJob, 902, "completed", "failure"))
		reads := standIn.runsRead(eachHeadH1)
		rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
		verifyRead(t, reconciler, standIn, eachHeadH1, reads)
		rig.awaitSettlement(t, 70, 2)
		rig.awaitSettled(t, 70, eachHeadH1)
		rig.awaitRecordProcessed(t, 70, eachHeadH1)
		if marks := dueMarksHeld(t, rig.database, rig.issue); marks != 2 {
			t.Fatalf("the verified failure left %d marks of %s, want 2: the rerun's and the settlement's", marks, rig.issue)
		}
		wantEvents(t, "the verified rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
			stateWant{"k3", eachHeadH1, "no", "fail"})
	})
}

func (r *ciSettlementRig) suiteRequested(t *testing.T, number int, sha string, id uint64) {
	t.Helper()
	r.listener.workflowRun(ciSettlementOwner, ciSettlementName, number, sha, id, ciWorkflowPath, "pull_request", id, 1, ciAttemptStartedAt)
	r.awaitRecordProcessed(t, number, sha)
	settleOwed(t, r.checkStatesRig)
}

func TestAReadWithoutAnAppKeepsTheWebhookRunApp(t *testing.T) {
	t.Parallel()
	rig, standIn, reconciler := verifiedYes(t)
	failed := checkRunAnswer(eachHeadH1, checkStatesJob, 902, "completed", "failure")
	failed["app"] = nil
	standIn.set(eachHeadH1, checkRunAnswer(eachHeadH1, checkStatesJob, 901, "completed", "success"), failed)
	reads := standIn.runsRead(eachHeadH1)
	rig.record(70, eachHeadH1, checkStatesJob, 902, "completed", "failure")
	verifyRead(t, reconciler, standIn, eachHeadH1, reads)
	st := rig.listener.state(ciSettlementOwner, ciSettlementName, 70, eachHeadH1)
	if got := st.Checks[checkStatesJob]; got.CheckRunID != 902 || got.AppID != contracts.GithubActionsAppID {
		t.Fatalf("the verify read left check %+v, want run 902 from App %s", got, contracts.GithubActionsAppID)
	}
	rig.awaitSettlement(t, 70, 2)
	rig.awaitSettled(t, 70, eachHeadH1)
	wantEvents(t, "the verified rerun", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "no", "fail"})
}

func verifiedYes(t *testing.T) (*ciSettlementRig, *reconcileStandIn, *cireconcile.Reconciler) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithCI, checkStatesRigOptions{ciVerify: true})
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.startIntake(t, rig.issue)
	standIn.concluded(eachHeadH1, 901, "success")
	rig.record(70, eachHeadH1, checkStatesJob, 901, "completed", "success")
	reconciler := rig.reconciler(t, client, nil)
	verifyRead(t, reconciler, standIn, eachHeadH1, 0)
	rig.awaitSettlement(t, 70, 1)
	rig.awaitSettled(t, 70, eachHeadH1)
	wantCISuccess(t, "the verified success", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1), eachHeadH1)
	return rig, standIn, reconciler
}

func verifyRead(t *testing.T, reconciler *cireconcile.Reconciler, standIn *reconcileStandIn, sha string, reads int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a verify pass reading %.7s", sha), func() (int, bool) {
		reconciler.Verify(t.Context())
		read := standIn.runsRead(sha)
		return read, read > reads
	})
}

func formerHeadsRig(t *testing.T, options checkStatesRigOptions) (*ciSettlementRig, *reconcileStandIn, *githubapp.Client) {
	t.Helper()
	rig := newCISettlementRigWith(t, checkStatesWithCI, options)
	standIn, client := newReconcileStandIn(t)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ageHead(t, 70)
	rig.startIntake(t, rig.issue)
	standIn.concluded(eachHeadH1, 701, "success")
	return rig, standIn, client
}

func goPass(t *testing.T, reconciler *cireconcile.Reconciler) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		reconciler.Pass(t.Context())
	}()
	testcleanup.Add(t, func() { testwait.Receive(t, "the reconcile pass to stop", done) })
	return done
}

func goVerify(t *testing.T, reconciler *cireconcile.Reconciler, arrived <-chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			reconciler.Verify(t.Context())
			select {
			case <-arrived:
				return
			case <-t.Context().Done():
				return
			default:
			}
			if _, reached := testwait.Within(arrived, 20*time.Millisecond); reached {
				return
			}
		}
	}()
	testcleanup.Add(t, func() { testwait.Receive(t, "the verify pass to stop", done) })
	return done
}

func awaitClosed(t *testing.T, what string, closed <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, what, closed)
}

func wantNoRecord(t *testing.T, rig *ciSettlementRig, number int, sha string) {
	t.Helper()
	if key := cistore.Key(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha); rig.listener.holds(key) {
		t.Fatalf("the bucket holds a record of #%d at %.7s, want none: the read the move overtook wrote nothing", number, sha)
	}
}

func (r *listenerCIRig) holds(key string) bool {
	r.t.Helper()
	_, err := r.bucket().Get(testnats.Context(r.t), key)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatalf("read %s: %v", key, err)
	}
	return true
}

func (r *ciSettlementRig) readRequest(t *testing.T, number int, sha string) string {
	t.Helper()
	value, err := json.Marshal(map[string]string{"kind": "read", "owner": ciSettlementOwner, "repo": ciSettlementName,
		"number": strconv.Itoa(number), "sha": sha})
	if err != nil {
		t.Fatalf("encode the read request: %v", err)
	}
	key := "read." + cistore.Key(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha)
	if _, err := r.listener.bucket().Create(testnats.Context(t), key, value); err != nil {
		t.Fatalf("write the read request of #%d: %v", number, err)
	}
	return key
}

func (g *reconcileStandIn) askedAbout(sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := 0
	for _, request := range g.requests {
		if strings.Contains(request, sha) {
			asked++
		}
	}
	return asked
}

func (r *ciSettlementRig) headOf(t *testing.T, number int) string {
	t.Helper()
	var head string
	if err := r.database.Pool.QueryRow(t.Context(), `select head_sha from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&head); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	return head
}

func (r *ciSettlementRig) markedWrites(t *testing.T) func(cireconcile.Writer) cireconcile.Writer {
	return func(writer cireconcile.Writer) cireconcile.Writer { return &markedWriter{Writer: writer, t: t, rig: r} }
}

type markedWriter struct {
	cireconcile.Writer
	t   *testing.T
	rig *ciSettlementRig
}

func (w *markedWriter) marked(write func() (bool, error)) (bool, error) {
	w.t.Helper()
	before := dueMarksHeld(w.t, w.rig.database, w.rig.issue)
	changed, err := write()
	if changed {
		w.rig.awaitDueMarks(w.t, w.rig.issue, before+1)
	}
	return changed, err
}

func (w *markedWriter) RecordWorkflowRuns(ctx context.Context, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	return w.marked(func() (bool, error) { return w.Writer.RecordWorkflowRuns(ctx, head, runs, suites) })
}

func (w *markedWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	return w.marked(func() (bool, error) { return w.Writer.RecordHeadRuns(ctx, head, observations) })
}

type gatedWriter struct {
	entered, release chan struct{}
	once             sync.Once
	letGo            func()
}

func (g *gatedWriter) wrap(writer cireconcile.Writer) cireconcile.Writer {
	return &gatedRecordWriter{Writer: writer, gate: g}
}

type gatedRecordWriter struct {
	cireconcile.Writer
	gate *gatedWriter
}

func (w *gatedRecordWriter) hold() {
	w.gate.once.Do(func() {
		close(w.gate.entered)
		<-w.gate.release
	})
}

func (w *gatedRecordWriter) RecordWorkflowRuns(ctx context.Context, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	w.hold()
	return w.Writer.RecordWorkflowRuns(ctx, head, runs, suites)
}

func (w *gatedRecordWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, observations []contracts.CIObservation) (bool, error) {
	w.hold()
	return w.Writer.RecordHeadRuns(ctx, head, observations)
}

func (r *ciSettlementRig) awaitRecordProcessed(t *testing.T, number int, sha string) {
	t.Helper()
	r.awaitRecordProcessedOf(t, ciJobRepository, number, sha)
}

func (r *ciSettlementRig) awaitRecordProcessedOf(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	want := r.listener.expiresAt(owner, name, number, sha).Truncate(time.Microsecond)
	testwait.Until(t, "the record watch applying the latest put", func() (bool, bool) {
		var applied bool
		if err := r.database.Pool.QueryRow(testwait.Context(t), `select coalesce(ci_record_expires_at >= $3, false)
			from pull_request_heads where repo = $1 and number = $2`, repo, number, want).Scan(&applied); err != nil {
			t.Fatalf("read the record watch's deadline: %v", err)
		}
		return applied, applied
	})
}

type ciSummaryPasses struct {
	ended               atomic.Int64
	scheduled, revision atomic.Uint64
}

func (p *ciSummaryPasses) SummaryScheduled(_ string, revision uint64, _ string) {
	p.scheduled.Store(revision)
}
func (p *ciSummaryPasses) SummaryPassEnded() {
	p.revision.Store(p.scheduled.Load())
	p.ended.Add(1)
}

func (p *ciSummaryPasses) advance(t *testing.T, fake *clocktest.Fake, by time.Duration) {
	t.Helper()
	before := p.ended.Load()
	fake.Advance(by)
	testwait.Until(t, "the natural summary pass to finish and arm its next timer", func() (int64, bool) {
		ended := p.ended.Load()
		return ended, ended > before
	})
}

func (r *ciSettlementRig) summaryOnFakeClock(t *testing.T) (*clocktest.Fake, *ciSummaryPasses) {
	t.Helper()
	fake, passes := clocktest.New(time.Now()), &ciSummaryPasses{}
	listener, err := cistore.Open(testwait.Context(t), r.listener.conn, logging.New("timed-listener"),
		cistore.WithReplicas(1), cistore.WithTTL(r.listener.ttl), cistore.WithVerify(true),
		cistore.WithClock(fake), cistore.WithSummaryObserver(passes))
	if err != nil {
		t.Fatalf("open the listener on its fake clock: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	if err := listener.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the timed listener's cache: %v", err)
	}
	r.listener.store = listener
	ctx, cancel := context.WithCancel(t.Context())
	done := cistore.StartSummaryLoop(ctx, listener, r.publisher, 20*time.Millisecond, 20*time.Millisecond,
		metrics.New().NewGauge("ci_timed_held", "held"), logging.New("timed-listener"))
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the timed listener to stop", done)
	})
	return fake, passes
}

func (p *ciSummaryPasses) awaitRecord(t *testing.T, fake *clocktest.Fake, ci *listenerCIRig, number int, sha string) {
	t.Helper()
	revision := ci.revision(ciSettlementOwner, ciSettlementName, number, sha)
	testwait.Until(t, "a completed summary decision on the latest record revision", func() (uint64, bool) {
		fake.Advance(20 * time.Millisecond)
		seen := p.revision.Load()
		return seen, seen >= revision
	})
}

func (r *ciSettlementRig) oldWebhook(t *testing.T, number int, sha string, id uint64, status, conclusion string) {
	t.Helper()
	fake := clocktest.New(time.Now().Add(-cireconcile.MarkWindow - time.Hour))
	listener, err := cistore.Open(testwait.Context(t), r.listener.conn, logging.New("older-listener"),
		cistore.WithTTL(r.listener.ttl), cistore.WithClock(clocktest.WithNow(clock.Real(), fake.Now)))
	if err != nil {
		t.Fatalf("open a listener with an old webhook clock: %v", err)
	}
	testcleanup.Add(t, listener.StopWatch)
	completedAt := ""
	if status == "completed" {
		completedAt = ciRunCompletedAt
	}
	suite := strconv.FormatUint(id, 10)
	if _, err := listener.Record(testwait.Context(t), contracts.CIObservation{
		Owner: ciSettlementOwner, Repo: ciSettlementName, Number: strconv.Itoa(number), SHA: sha,
		CheckName: checkStatesJob, CheckRunID: id, Status: status, Conclusion: conclusion, ObservedAt: ciRunCompletedAt,
		CompletedAt: completedAt, AppID: contracts.GithubActionsAppID, SuiteID: suite,
	}); err != nil {
		t.Fatalf("record the old-clock webhook: %v", err)
	}
	if _, err := listener.RecordSuiteEvent(testwait.Context(t), contracts.SuiteEventObservation{
		Owner: ciSettlementOwner, Repo: ciSettlementName, Number: strconv.Itoa(number), SHA: sha,
		SuiteID: suite, Event: "pull_request", Path: ciWorkflowPath, RunID: suite, Attempt: 1, RunStartedAt: ciAttemptStartedAt,
	}); err != nil {
		t.Fatalf("fold the old-clock workflow run: %v", err)
	}
	if status == "completed" {
		if _, err := listener.RecordSuite(testwait.Context(t), ciSuiteCompleted(ciSettlementOwner, ciSettlementName, number, sha, id, conclusion, ciRunCompletedAt)); err != nil {
			t.Fatalf("fold the old-clock check suite: %v", err)
		}
	}
}

func (r *ciSettlementRig) wantFallbackOnly(t *testing.T, number int, sha string) {
	t.Helper()
	writer := r.listener.writer()
	carriage, err := writer.CarriesHead(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha)
	if err != nil || !carriage.Carried || carriage.Overflowed {
		t.Fatalf("the old-clock webhook carries #%d: %+v, %v; want carried, not overflowed", number, carriage, err)
	}
	marks, err := writer.ReadMarks(testwait.Context(t), time.Now(), time.Now().Add(-cireconcile.MarkWindow), cistore.MarksCursor{})
	if err != nil || marks.Cursor.At.IsZero() || (!marks.Newest.IsZero() && time.Since(marks.Newest) < cireconcile.MarkWindow) {
		t.Fatalf("the read of the last hour's marks is %+v, %v; want a successful read with no recent webhook", marks, err)
	}
	var onlyFallback bool
	if err := r.database.Pool.QueryRow(testwait.Context(t), `select ci_read_sha = head_sha and ci_gave_up_sha is distinct from head_sha
		and ci_record_expires_at > now() from pull_request_heads where repo = $1 and number = $2 and head_sha = $3`,
		ciJobRepository, number, sha).Scan(&onlyFallback); err != nil || !onlyFallback {
		t.Fatalf("#%d is selectable only by the stamped-head fallback: %t, %v", number, onlyFallback, err)
	}
}

// A parent's pull request Dispatch keeps under the parent's own repository (acme-upstream/widgets)
// and reads as the commit of the fork it was learned through (read_via, the rig's repository) is
// settled by the row's own key, while its CI record is the fork's, under the commit's repository:
//
//   - a: a head the CI reconcile gave up for good (ci_gave_up_sha): the fork's webhook success at it
//     settles (the listener's settlement marks the issue, through read_via), the settle stores when
//     its record expires on the parent's row (ci_record_expires_at), and schedules the mark a second
//     after that expiry that case 4h schedules for a given-up head of the issue's own repository;
//   - b: the former heads of an open parent pull request are read by the row's own key, and their
//     subject is the commit of the fork, carrying the row's key beside its number.
//
// Mutants: the expiry's update reads the subject's repository (no deadline, no mark); the former
// heads' statement reads the subject's repository (no subject at the former head); a former head's
// subject counts as current (b, its current flag); the settlement's mark reads no read_via (no
// settle).
func TestAParentHeadsSettleReadsItsRowByItsOwnKeyInLegacyMode(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCISettlementRig(t, checkStatesWithCI)
	writeHead(t, rig.database, parent, 70, settledH6, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $2, ci_gave_up_sha = $3, event_at = now() - interval '1 hour'
		where repo = $1 and number = 70`, parent, ciJobRepository, settledH6)
	writeHead(t, rig.database, ciJobRepository, 99, settledH7, "open", "")

	t.Run("a the expiry of a given-up parent head", func(t *testing.T) {
		rig.startIntake(t, rig.issue)
		rig.record(70, settledH6, checkStatesJob, 961, "completed", "success")
		rig.awaitSettlement(t, 70, 1)
		rig.awaitSettled(t, 70, settledH6)
		rig.record(99, settledH7, checkStatesJob, 991, "in_progress", "")
		rig.awaitRecordProcessed(t, 99, settledH7)

		settleOwed(t, rig.checkStatesRig)

		want := rig.listener.expiresAt(ciSettlementOwner, ciSettlementName, 70, settledH6)
		var stored *time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = $1 and number = 70`,
			parent).Scan(&stored); err != nil {
			t.Fatalf("read the deadline of %s#70: %v", parent, err)
		}
		if stored == nil || !stored.Equal(want.Truncate(time.Microsecond)) {
			t.Fatalf("%s#70's ci_record_expires_at = %v, want the record's expiry %s", parent, stored, want)
		}
		wantFutureMark(t, rig.checkStatesRig, want.Add(time.Second))
	})

	t.Run("b the former heads of an open parent pull request", func(t *testing.T) {
		const formerH5 = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
		rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`, parent, formerH5)

		subjects, err := checkStateSubjects(t.Context(), rig.database.Pool, []delivery.AttributedHead{{
			Repo: parent, HeadRepo: ciJobRepository, Number: 70, HeadSHA: settledH6, Open: true,
		}})
		if err != nil {
			t.Fatalf("read the subjects of %s#70: %v", parent, err)
		}
		want := map[string]struct {
			pull    checkStatePullRequest
			current bool
		}{
			formerH5:  {checkStatePullRequest{number: 70, isFormer: true, rowRepo: parent}, false},
			settledH6: {checkStatePullRequest{number: 70, isFormer: false, rowRepo: parent}, true},
		}
		seen := map[string]bool{}
		for _, subject := range subjects {
			wanted, held := want[subject.head]
			if !held || seen[subject.head] || subject.repo != ciJobRepository || subject.current != wanted.current ||
				len(subject.pullRequests) != 1 || subject.pullRequests[0] != wanted.pull {
				t.Errorf("a subject of %s#70 = %+v, want one subject at each of %s (current) and %s (former), the commit of %s holding %+v, current %v",
					parent, subject, settledH6, formerH5, ciJobRepository, wanted.pull, wanted.current)
			}
			seen[subject.head] = true
		}
		if len(seen) != len(want) {
			t.Errorf("the subjects of %s#70 = %+v, want one at its head %s and one at its former head %s", parent, subjects, settledH6, formerH5)
		}
	})
}

func TestTheSettlerReadsSharedCIOnceAndStoresExpiryOnBothPullRequestRows(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, parent, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, ciJobRepository, parent)

	owner, name, _ := strings.Cut(ciJobRepository, "/")
	rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	want := rig.listener.expiresAt(owner, name, 70, eachHeadH1).Truncate(time.Microsecond)
	counting := &countingCIRecords{records: rig.listener.reader}
	rig.settler.ciRecords = counting
	settleOwed(t, rig)

	// k3 names no ci_repo, and the parent's row is read through the fork (read_via), so k3 reads the
	// fork's record of #70, which both rows share, once, as main read it; the settle asks the
	// listener nothing of the parent.
	if reads := counting.reads.Load(); reads != 1 {
		t.Errorf("settling the shared head read %d CI records, want 1", reads)
	}
	for _, repo := range []string{parent, ciJobRepository} {
		var stored *time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads
			where repo = $1 and number = 70 and head_sha = $2`, repo, eachHeadH1).Scan(&stored); err != nil {
			t.Fatalf("read the deadline of %s#70: %v", repo, err)
		}
		if stored == nil || !stored.Equal(want) {
			t.Errorf("%s#70's ci_record_expires_at = %v, want the shared record's expiry %s", repo, stored, want)
		}
	}
}
