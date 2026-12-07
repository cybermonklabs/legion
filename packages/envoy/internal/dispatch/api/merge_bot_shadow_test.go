package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// shadowDay is the day the shadow tests read, and shadowRepo the repository.
var shadowDay = time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

const shadowRepo = "cybermonklabs/legion"

// shadowAt is a moment of shadowDay, hh:mm, or of the day after for an hour past 24.
func shadowAt(hour, minute int) time.Time {
	return shadowDay.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

// shadowRecords is a fake of the merge bot's records the shadow report reads: its groups, its
// queue reads and its outcomes, each read by the range the report asks for. It notes each day of
// queue reads asked for and each range of outcomes.
type shadowRecords struct {
	groups   []mergebot.Group
	reads    []mergebot.QueueRead
	outcomes []mergebot.Outcome

	mu        sync.Mutex
	readDays  []time.Time
	outcomeAt [][2]time.Time
}

func (f *shadowRecords) DayGroups(_ context.Context, repo string, day time.Time) ([]mergebot.Group, error) {
	var groups []mergebot.Group
	for _, group := range f.groups {
		if group.Repo == repo && !group.PassAt.Before(day) && group.PassAt.Before(day.Add(24*time.Hour)) {
			groups = append(groups, group)
		}
	}
	return groups, nil
}

func (f *shadowRecords) DayQueueReads(_ context.Context, repo string, day time.Time) ([]mergebot.QueueRead, error) {
	f.mu.Lock()
	f.readDays = append(f.readDays, day)
	f.mu.Unlock()
	var reads []mergebot.QueueRead
	for _, read := range f.reads {
		if read.Repo == repo && !read.ReadAt.Before(day) && read.ReadAt.Before(day.Add(24*time.Hour)) {
			reads = append(reads, read)
		}
	}
	return reads, nil
}

func (f *shadowRecords) OutcomesBetween(_ context.Context, repo string, from, to time.Time) ([]mergebot.Outcome, error) {
	f.mu.Lock()
	f.outcomeAt = append(f.outcomeAt, [2]time.Time{from, to})
	f.mu.Unlock()
	var outcomes []mergebot.Outcome
	for _, outcome := range f.outcomes {
		if outcome.Repo == repo && !outcome.At.Before(from) && outcome.At.Before(to) {
			outcomes = append(outcomes, outcome)
		}
	}
	return outcomes, nil
}

// shadowRun is one run the fake GitHub lists: its id, merge group commit (or branch for a push
// run), creation and conclusion, empty for one still running.
type shadowRun struct {
	id         int64
	sha        string
	branch     string
	created    time.Time
	conclusion string
}

func (run shadowRun) item() map[string]any {
	item := map[string]any{
		"id": run.id, "run_attempt": 1, "head_sha": run.sha, "head_branch": run.branch,
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", shadowRepo, run.id),
		"status": "in_progress", "conclusion": nil, "event": "merge_group", "path": mergeBotShadowWorkflow,
		"created_at": run.created.Format(time.RFC3339), "updated_at": run.created.Format(time.RFC3339),
		"run_started_at": run.created.Format(time.RFC3339), "pull_requests": []any{},
	}
	if run.conclusion != "" {
		item["status"], item["conclusion"] = "completed", run.conclusion
	}
	return item
}

// shadowServer is Dispatch with an App key and the merge bot's records, its GitHub listing
// ci.yaml's merge-group runs and push runs of shadowRepo as groupRuns and pushRuns, newest first
// as GitHub lists them, each listing holding the creation range it was asked for, and the
// database it runs on.
func shadowServer(t *testing.T, records *shadowRecords, groupRuns, pushRuns []shadowRun) (http.Handler, *store.Store) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"actions":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/cybermonklabs/legion/actions/workflows/.github%2Fworkflows%2Fci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if want := shadowDay.Format(time.RFC3339) + ".." + shadowAt(23, 59).Add(59*time.Second).Format(time.RFC3339); query.Get("created") != want {
			t.Errorf("runs listed over %q, want the day, %q", query.Get("created"), want)
		}
		runs := map[string][]shadowRun{"merge_group": groupRuns, "push": pushRuns}[query.Get("event")]
		items := []map[string]any{}
		if query.Get("page") == "1" {
			for _, run := range slices.Backward(runs) {
				items = append(items, run.item())
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": items}); err != nil {
			t.Errorf("encode the runs: %v", err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) })
	handler, database, _ := newTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP}),
		mergeBot:      records,
	})
	return handler, database
}

// shadowOf reads the shadow report of shadowDay through the route, as login.
func shadowOf(t *testing.T, handler http.Handler, login string) mergeBotShadowV2 {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly), nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/merge-bot/shadow = %d %s, want 200", response.Code, response.Body.String())
	}
	return decodeStrict[mergeBotShadowV2](t, response)
}

// shadowQueueRead is a queue read at at holding one merge group, sha, of the entries numbers, each
// at head h<number>, front first.
func shadowQueueRead(at time.Time, sha string, numbers ...int) mergebot.QueueRead {
	group := mergebot.QueueGroup{GroupSHA: sha}
	for i, number := range numbers {
		group.Entries = append(group.Entries, mergebot.QueueEntry{Number: number, Head: fmt.Sprintf("h%d", number), Position: i + 1})
	}
	return mergebot.QueueRead{Repo: shadowRepo, ReadAt: at, Groups: []mergebot.QueueGroup{group}}
}

// shadowOutcome is the outcome of #number at head h<number>, decided by run, ended at at.
func shadowOutcome(number int, kind string, at time.Time, run int64, test string) mergebot.Outcome {
	return mergebot.Outcome{Repo: shadowRepo, Number: number, Head: fmt.Sprintf("h%d", number), Kind: kind, At: at, Run: run, Test: test}
}

// shadowRunOf is the run id the report answers, failing t where it answers none.
func shadowRunOf(t *testing.T, report mergeBotShadowV2, id int64) mergeBotShadowRunV2 {
	t.Helper()
	for _, run := range report.Runs {
		if run.ID == id {
			return run
		}
	}
	t.Fatalf("the report answers no run %d: %+v", id, report.Runs)
	return mergeBotShadowRunV2{}
}

// memberNumbers is the pull requests a run's members name, in order, and nil for unknown members.
func memberNumbers(run mergeBotShadowRunV2) []int {
	if run.Members == nil {
		return nil
	}
	numbers := []int{}
	for _, member := range run.Members {
		numbers = append(numbers, member.Number)
	}
	return numbers
}

// TestTheShadowReportAnswersEachMergeGroupRunWithItsMembersOutcomeAndCause: a known day of GitHub's
// merge-group runs, read beside the bot's records of it. Each run's members are the entries of the
// first queue read that holds its merge group, read the next day for a run created just before
// midnight; each member carries its head's outcome; a failed run's cause names each member whose
// own failure the outcomes name, none where they name none, and is unknown where no outcome names
// the run; a run no queue read holds has unknown members. An outcome past the six hours after the
// day is not read, so run 105's cause stays unknown. The day fails nothing.
//
// A report that matched members by the run's branch, or took the last read, answers other members;
// one that read no day after the day answers run 103's members unknown; one that read outcomes
// past mergeBotShadowTail answers run 105's cause known; one that took every outcome of a run as
// its cause names #14 beside #13.
func TestTheShadowReportAnswersEachMergeGroupRunWithItsMembersOutcomeAndCause(t *testing.T) {
	t.Parallel()
	first, second := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	records := &shadowRecords{
		groups: []mergebot.Group{
			{Repo: shadowRepo, ID: first, PassAt: shadowAt(0, 30), BaseSHA: "base1", Size: 10, Sample: 0, Mode: mergebot.ModePrint,
				Members: []mergebot.Member{{Number: 11, Head: "h11"}, {Number: 12, Head: "h12"}}, LeftOut: []mergebot.LeftOut{{Number: 13, Reason: mergebot.LeftOutNotApproved}}},
			{Repo: shadowRepo, ID: second, PassAt: shadowAt(2, 30), BaseSHA: "base2", Size: 10, Mode: mergebot.ModePrint,
				Members: []mergebot.Member{{Number: 13, Head: "h13"}, {Number: 14, Head: "h14"}}, LeftOut: []mergebot.LeftOut{}},
		},
		reads: []mergebot.QueueRead{
			shadowQueueRead(shadowAt(0, 59), "g1", 11, 12),
			shadowQueueRead(shadowAt(1, 10), "g1", 12),
			shadowQueueRead(shadowAt(3, 2), "g2", 13, 14),
			shadowQueueRead(shadowAt(6, 1), "g5", 16),
			shadowQueueRead(shadowAt(24, 5), "g3", 15),
		},
		outcomes: []mergebot.Outcome{
			shadowOutcome(11, mergebot.OutcomeLanded, shadowAt(1, 30), 101, ""),
			shadowOutcome(12, mergebot.OutcomeLanded, shadowAt(1, 30), 101, ""),
			shadowOutcome(13, mergebot.OutcomeLeftOwnFailure, shadowAt(3, 40), 102, "//packages/envoy:api_test"),
			shadowOutcome(14, mergebot.OutcomeLeftOther, shadowAt(3, 40), 102, ""),
			shadowOutcome(15, mergebot.OutcomeLeftOther, shadowAt(24, 20), 103, ""),
			shadowOutcome(16, mergebot.OutcomeLeftOwnFailure, shadowAt(31, 0), 105, "//packages/daemon:late_test"),
		},
	}
	handler, _ := shadowServer(t, records, []shadowRun{
		{id: 101, sha: "g1", branch: "gh-readonly-queue/main/pr-12-base1", created: shadowAt(1, 0), conclusion: "success"},
		{id: 102, sha: "g2", branch: "gh-readonly-queue/main/pr-14-base2", created: shadowAt(3, 0), conclusion: "failure"},
		{id: 104, sha: "g4", branch: "gh-readonly-queue/main/pr-17-base2", created: shadowAt(5, 0), conclusion: "cancelled"},
		{id: 105, sha: "g5", branch: "gh-readonly-queue/main/pr-16-base2", created: shadowAt(6, 0), conclusion: "failure"},
		{id: 103, sha: "g3", branch: "gh-readonly-queue/main/pr-15-base3", created: shadowAt(23, 50), conclusion: "failure"},
	}, []shadowRun{{id: 201, sha: "m1", branch: "main", created: shadowAt(4, 0), conclusion: "success"}})

	report := shadowOf(t, handler, "alice")

	var ids []int64
	for _, run := range report.Runs {
		ids = append(ids, run.ID)
	}
	if !slices.Equal(ids, []int64{101, 102, 104, 105, 103}) {
		t.Errorf("runs %v, want 101, 102, 104, 105, 103: oldest first", ids)
	}
	for id, want := range map[int64][]int{101: {11, 12}, 102: {13, 14}, 103: {15}, 104: nil, 105: {16}} {
		if got := memberNumbers(shadowRunOf(t, report, id)); !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("run %d members %v, want %v", id, got, want)
		}
	}
	if run := shadowRunOf(t, report, 101); run.MembersReadAt == nil || !run.MembersReadAt.Equal(shadowAt(0, 59)) ||
		run.BotGroup == nil || *run.BotGroup != first.String() || run.Cause != nil {
		t.Errorf("run 101 = %+v, want its members read at 00:59, the bot's first group beside it and no cause", run)
	}
	if run := shadowRunOf(t, report, 101); run.Members[0].Outcome == nil || run.Members[0].Outcome.Kind != mergebot.OutcomeLanded {
		t.Errorf("run 101's #11 outcome %+v, want landed", run.Members[0].Outcome)
	}
	run102 := shadowRunOf(t, report, 102)
	if run102.BotGroup == nil || *run102.BotGroup != second.String() || run102.Cause == nil || !run102.Cause.Known ||
		!slices.Equal(run102.Cause.Named, []mergeBotShadowNamedV2{{Number: 13, Test: "//packages/envoy:api_test"}}) {
		t.Errorf("run 102 = %+v cause %+v, want the second group beside it and #13's own failure named", run102, run102.Cause)
	}
	if cause := shadowRunOf(t, report, 103).Cause; cause == nil || !cause.Known || len(cause.Named) != 0 {
		t.Errorf("run 103 cause %+v, want known and naming no member", cause)
	}
	if run := shadowRunOf(t, report, 104); run.Cause != nil || run.MembersReadAt != nil {
		t.Errorf("run 104 = %+v, want a cancelled run with no cause and unknown members", run)
	}
	if cause := shadowRunOf(t, report, 105).Cause; cause == nil || cause.Known {
		t.Errorf("run 105 cause %+v, want unknown: its one outcome ended past the six hours after the day", cause)
	}
	if len(report.Groups) != 2 || report.Groups[0].ID != first.String() || len(report.Groups[0].LeftOut) != 1 {
		t.Errorf("groups %+v, want the day's two, the first leaving #13 out", report.Groups)
	}
	if len(report.QueueReads) != 4 || len(report.Outcomes) != 4 {
		t.Errorf("%d queue reads and %d outcomes, want the day's 4 and 4", len(report.QueueReads), len(report.Outcomes))
	}
	if len(report.BotRuns) != 0 || len(report.Failures) != 0 {
		t.Errorf("bot runs %+v, failures %+v, want none", report.BotRuns, report.Failures)
	}
	records.mu.Lock()
	defer records.mu.Unlock()
	if want := [][2]time.Time{{shadowDay, shadowAt(30, 0)}}; !slices.Equal(records.outcomeAt, want) {
		t.Errorf("outcomes read over %v, want %v: the day and the six hours after it", records.outcomeAt, want)
	}
}

// TestTheShadowOfADayWhoseEveryMembershipIsUnknownFailsIt: c-shadow's negative control. A day of
// GitHub's merge-group runs none of whose merge groups any queue read holds compares no group, so
// the report marks every run's members unknown and names the day's failure, rather than answering
// a day that agrees. A report that counted runs with no members as agreeing names no failure.
func TestTheShadowOfADayWhoseEveryMembershipIsUnknownFailsIt(t *testing.T) {
	t.Parallel()
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), Size: 10, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: 11, Head: "h11"}}, LeftOut: []mergebot.LeftOut{}}},
		reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 59), "another-group", 11)},
	}
	handler, _ := shadowServer(t, records, []shadowRun{
		{id: 101, sha: "g1", branch: "gh-readonly-queue/main/pr-11-base1", created: shadowAt(1, 0), conclusion: "success"},
		{id: 102, sha: "g2", branch: "gh-readonly-queue/main/pr-12-base1", created: shadowAt(2, 0), conclusion: "failure"},
	}, nil)

	report := shadowOf(t, handler, "alice")

	for _, run := range report.Runs {
		if run.Members != nil {
			t.Errorf("run %d members %+v, want unknown", run.ID, run.Members)
		}
	}
	if len(report.Failures) != 1 || report.Failures[0].Kind != shadowMembershipsUnknown || !strings.Contains(report.Failures[0].Detail, "2 merge-group runs") {
		t.Fatalf("failures %+v, want the one that no run's members are known, naming the 2 runs", report.Failures)
	}
}

// TestTheShadowOfADayFailsForEachReasonItCannotStand: a day with no group the bot recorded, a day
// with no merge-group run, a day the bot started CI on, and a day not over each fail as a
// print-only day, and a day of groups and known runs fails none. Each case leaves out one reason a
// report that omits it would not name.
func TestTheShadowOfADayFailsForEachReasonItCannotStand(t *testing.T) {
	t.Parallel()
	after := shadowAt(30, 0)
	botRun := []mergeBotRunV2{{ID: 301, HeadBranch: mergeBotStagingBranches + "0193", CreatedAt: shadowAt(4, 0)}}
	for _, row := range []struct {
		name                string
		groups, runs, known int
		botRuns             []mergeBotRunV2
		now                 time.Time
		want                []string
	}{
		{name: "a day that stands", groups: 3, runs: 5, known: 4, now: after, want: nil},
		{name: "no group", groups: 0, runs: 5, known: 4, now: after, want: []string{shadowNoGroup}},
		{name: "no run", groups: 3, runs: 0, known: 0, now: after, want: []string{shadowNoRun}},
		{name: "no membership known", groups: 3, runs: 5, known: 0, now: after, want: []string{shadowMembershipsUnknown}},
		{name: "a CI run the bot started", groups: 3, runs: 5, known: 4, botRuns: botRun, now: after, want: []string{shadowBotRanCI}},
		{name: "a day not over", groups: 3, runs: 5, known: 4, now: shadowAt(12, 0), want: []string{shadowDayNotOver}},
	} {
		failures := shadowFailures(shadowRepo, shadowDay, shadowAt(23, 59), row.now, row.groups, row.runs, row.known, row.botRuns)
		var kinds []string
		for _, failure := range failures {
			kinds = append(kinds, failure.Kind)
		}
		if !slices.Equal(kinds, row.want) {
			t.Errorf("%s: failures %+v, want %v", row.name, failures, row.want)
		}
	}
}

// TestTheShadowReportNamesACIRunTheBotStarted: a push run of ci.yaml on one of the bot's staging
// branches is a CI run the bot started, which the report answers and the day fails for, while a
// push run of main is none of the bot's. A report that read no push run answers none.
func TestTheShadowReportNamesACIRunTheBotStarted(t *testing.T) {
	t.Parallel()
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), Size: 10, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: 11, Head: "h11"}}, LeftOut: []mergebot.LeftOut{}}},
		reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 59), "g1", 11)},
	}
	handler, _ := shadowServer(t, records,
		[]shadowRun{{id: 101, sha: "g1", branch: "gh-readonly-queue/main/pr-11-base1", created: shadowAt(1, 0), conclusion: "success"}},
		[]shadowRun{
			{id: 201, sha: "m1", branch: "main", created: shadowAt(2, 0), conclusion: "success"},
			{id: 202, sha: "s1", branch: mergeBotStagingBranches + "0193f0aa", created: shadowAt(3, 0)},
		})

	report := shadowOf(t, handler, "alice")

	if len(report.BotRuns) != 1 || report.BotRuns[0].ID != 202 {
		t.Errorf("bot runs %+v, want run 202 alone", report.BotRuns)
	}
	if len(report.Failures) != 1 || report.Failures[0].Kind != shadowBotRanCI || !strings.Contains(report.Failures[0].Detail, "202") {
		t.Errorf("failures %+v, want the bot's CI run 202 named", report.Failures)
	}
}

// TestTheShadowReportNamesAPullRequestsIssueOnlyToACallerWhoSeesItsProject: the report's groups
// are answered to the projects the caller sees, resolved from its credential. PRIV is private to
// alice: she reads #21's rank whole and #23's check, and bob, who does not see PRIV, reads #21 as
// a known rank holding an issue and nothing of it, and #23 with its code and no check; #22, whose
// issue is in the public PUB, reads whole to both. A handler that answered every caller as the
// server's own viewer gives bob PRIV-7 and fails his half.
func TestTheShadowReportNamesAPullRequestsIssueOnlyToACallerWhoSeesItsProject(t *testing.T) {
	t.Parallel()
	priority := 2
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0"}
	public := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PUB-3", Project: "PUB", Priority: &priority, BoardRank: "a1"}
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), Size: 10, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: 21, Head: "h21", Rank: private}, {Number: 22, Head: "h22", Rank: public}},
			LeftOut: []mergebot.LeftOut{{Number: 23, Rank: private, Reason: mergebot.LeftOutCheckNotPassed, Check: "e2e PRIV-23"}}}},
		reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 59), "g1", 21, 22)},
	}
	handler, database := shadowServer(t, records,
		[]shadowRun{{id: 101, sha: "g1", branch: "gh-readonly-queue/main/pr-22-base1", created: shadowAt(1, 0), conclusion: "success"}}, nil)
	createTestProject(t, handler, "PUB", "PRIV")
	seedExec(t, database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	wholePrivate := mergeBotRankV2{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", ResolvedPriority: &priority, BoardRank: "a0"}
	wholePublic := mergeBotRankV2{Known: true, HasIssue: true, IssueKey: "PUB-3", Project: "PUB", ResolvedPriority: &priority, BoardRank: "a1"}

	for _, row := range []struct {
		login   string
		private mergeBotRankV2
		check   string
	}{
		{login: "alice", private: wholePrivate, check: "e2e PRIV-23"},
		{login: "bob", private: mergeBotRankV2{Known: true, HasIssue: true}, check: ""},
	} {
		report := shadowOf(t, handler, row.login)
		if len(report.Groups) != 1 || len(report.Groups[0].Members) != 2 || len(report.Groups[0].LeftOut) != 1 {
			t.Fatalf("%s: groups %+v, want the one group of two members and one left out", row.login, report.Groups)
		}
		group := report.Groups[0]
		if !reflect.DeepEqual(group.Members[0].Rank, row.private) || !reflect.DeepEqual(group.Members[1].Rank, wholePublic) {
			t.Errorf("%s: ranks %+v and %+v, want %+v and %+v", row.login, group.Members[0].Rank, group.Members[1].Rank, row.private, wholePublic)
		}
		if want := (mergeBotLeftOutV2{Number: 23, Reason: "check_not_passed", Check: row.check}); group.LeftOut[0] != want {
			t.Errorf("%s: left out %+v, want %+v", row.login, group.LeftOut[0], want)
		}
	}
}

// TestTheShadowReportWithNoMergeBotRecordsIsFeatureOff: a Dispatch whose Deps hold no merge bot
// records answers the report 404 FEATURE_OFF, as a credential route on a Dispatch with no broker
// answers, and asks GitHub nothing; a handler that read through the nil records would panic.
func TestTheShadowReportWithNoMergeBotRecordsIsFeatureOff(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day=2026-12-06", nil, "alice")
	assertRankRouteRefusal(t, response, http.StatusNotFound, "FEATURE_OFF")
}

// TestTheShadowReportRefusesADayThatIsNoDate: a day that is no UTC date YYYY-MM-DD is 400
// INVALID_QUERY, before any record or GitHub is read.
func TestTheShadowReportRefusesADayThatIsNoDate(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, day := range []string{"2026-12-6", "yesterday", "2026-12-06T00:00:00Z"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+day, nil, "alice")
		assertRankRouteRefusal(t, response, http.StatusBadRequest, "INVALID_QUERY")
	}
}

// TestTheShadowReportNeedsAnIdentityAndIsNoV1Route: a caller with no identity is 401 NO_IDENTITY
// before anything is read, and /api/v1 serves no such route. A handler that skipped the identity
// check answers the first request 404 FEATURE_OFF; a row served in both versions answers the
// second.
func TestTheShadowReportNeedsAnIdentityAndIsNoV1Route(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	query := "?repo=" + shadowRepo + "&day=2026-12-06"
	assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	if v1 := dispatchRequest(t, handler, http.MethodGet, "/api/v1/merge-bot/shadow"+query, nil, "alice"); v1.Code != http.StatusNotFound {
		t.Errorf("GET /api/v1/merge-bot/shadow = %d %s; want 404, a row /api/v2 alone serves", v1.Code, v1.Body.String())
	}
}
