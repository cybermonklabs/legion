package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// shadowDay is the day the shadow tests read, and shadowRepo the repository.
var shadowDay = time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

const shadowRepo = "cybermonklabs/legion"

// shadowAt is a moment of shadowDay, hh:mm, or of the day after for an hour past 24.
func shadowAt(hour, minute int) time.Time {
	return shadowDay.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

// shadowRecords seeds the report's historical groups, outcomes and causes through the Store.
// Queue snapshots and GitHub base evidence are explicit database fixtures.
type shadowRecords struct {
	groups   []mergebot.Group
	reads    []mergebot.QueueRead
	outcomes []mergebot.Outcome
	causes   []mergebot.RunCause
	bases    map[string]string
}

// seed writes the records into database.
func (records shadowRecords) seed(t *testing.T, database *store.Store) {
	t.Helper()
	bot := mergebotstore.New(database.Pool)
	for _, group := range records.groups {
		group.Judgement = storetest.Judgement(t, database.Pool, group.PassAt)
		if recorded, err := bot.RecordGroup(t.Context(), group); err != nil || !recorded {
			t.Fatalf("record group %s: %t, %v", group.ID, recorded, err)
		}
	}
	if err := bot.RecordOutcomes(t.Context(), records.outcomes); err != nil {
		t.Fatalf("record the outcomes: %v", err)
	}
	for _, cause := range records.causes {
		if recorded, err := bot.RecordRunCause(t.Context(), cause); err != nil || !recorded {
			t.Fatalf("record cause %d/%d: %t, %v", cause.Run, cause.Attempt, recorded, err)
		}
	}
	for head, base := range records.bases {
		seedExec(t, database, "GitHub's tested group base",
			`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, 'queue/group', $3)`, shadowRepo, head, base)
	}
	for _, read := range records.reads {
		type entry struct {
			Number   int    `json:"number,omitempty"`
			Head     string `json:"head,omitempty"`
			Position int    `json:"position"`
		}
		type group struct {
			GroupSHA string  `json:"group_sha,omitempty"`
			Entries  []entry `json:"entries"`
		}
		groups := make([]group, len(read.Groups))
		for i, g := range read.Groups {
			groups[i] = group{GroupSHA: g.GroupSHA, Entries: []entry{}}
			for _, e := range g.Entries {
				groups[i].Entries = append(groups[i].Entries, entry{Number: e.Number, Head: e.Head, Position: e.Position})
			}
		}
		body, err := json.Marshal(groups)
		if err != nil {
			t.Fatalf("encode the queue read at %s: %v", read.ReadAt, err)
		}
		seedExec(t, database, "a queue read", `insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3)`,
			read.Repo, read.ReadAt, body)
	}
}

// shadowRun is one run the fake GitHub lists: its id, merge group commit (or branch for a push
// run), creation and conclusion, empty for one still running.
type shadowRun struct {
	id         int64
	sha        string
	branch     string
	created    time.Time
	conclusion string
	attempt    int
	started    time.Time
	event      string
}

func (run shadowRun) item() map[string]any {
	event := run.event
	if event == "" {
		event = "merge_group"
	}
	item := map[string]any{
		"id": run.id, "run_attempt": max(run.attempt, 1), "head_sha": run.sha, "head_branch": run.branch,
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", shadowRepo, run.id),
		"status":   "in_progress", "conclusion": nil, "event": event, "path": mergeBotShadowWorkflow,
		"created_at": run.created.Format(time.RFC3339), "updated_at": run.created.Format(time.RFC3339),
		"run_started_at": run.created.Format(time.RFC3339), "pull_requests": []any{},
	}
	if !run.started.IsZero() {
		item["run_started_at"] = run.started.Format(time.RFC3339)
	}
	if run.conclusion != "" {
		item["status"], item["conclusion"] = "completed", run.conclusion
	}
	return item
}

// shadowServer lists the CI workflow's runs by event and creation range, newest first.
// otherRuns holds non-merge-group events, defaulting to push where a test specifies none.
func shadowServer(t *testing.T, records *shadowRecords, groupRuns, otherRuns []shadowRun) (http.Handler, *store.Store) {
	t.Helper()
	available := slices.Clone(groupRuns)
	for _, run := range otherRuns {
		if run.event == "" {
			run.event = "push"
		}
		available = append(available, run)
	}
	slices.SortFunc(available, func(a, b shadowRun) int { return a.created.Compare(b.created) })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"actions":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/cybermonklabs/legion/actions/workflows/.github%2Fworkflows%2Fci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch query.Get("event") {
		case "merge_group", "push", "workflow_dispatch":
		default:
			t.Errorf("CI listing must use a supported event filter, got %q", query.Get("event"))
		}
		if want := shadowDay.Format(time.RFC3339) + ".." + shadowAt(23, 59).Add(59*time.Second).Format(time.RFC3339); query.Get("created") != want {
			t.Errorf("runs listed over %q, want the day, %q", query.Get("created"), want)
		}
		runs := []shadowRun{}
		for _, run := range available {
			event := run.event
			if event == "" {
				event = "merge_group"
			}
			if query.Get("event") == "" || query.Get("event") == event {
				runs = append(runs, run)
			}
		}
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
		app:              &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase:    githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP}),
		mergeWindowRepos: []string{shadowRepo},
	})
	records.seed(t, database)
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

// Each run keeps its first queue membership and each head's recorded outcome. Causes come from
// separate run records, including runs that end after midnight but within the reporting tail.
func TestTheShadowReportAnswersEachMergeGroupRunWithItsMembersOutcomeAndCause(t *testing.T) {
	t.Parallel()
	first, second := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	records := &shadowRecords{
		groups: []mergebot.Group{
			{Repo: shadowRepo, ID: first, PassAt: shadowAt(0, 30), BaseSHA: "base1", Size: 4, Mode: mergebot.ModePrint,
				Members: []mergebot.Member{{Number: 11, Head: "h11"}, {Number: 12, Head: "h12"}}, LeftOut: []mergebot.LeftOut{{Number: 13, Reason: mergebot.LeftOutNotApproved}}},
			{Repo: shadowRepo, ID: second, PassAt: shadowAt(2, 30), BaseSHA: "base2", Size: 4, Mode: mergebot.ModePrint,
				Members: []mergebot.Member{{Number: 13, Head: "h13"}, {Number: 14, Head: "h14"}}, LeftOut: []mergebot.LeftOut{}},
		},
		reads: []mergebot.QueueRead{
			shadowQueueRead(shadowAt(0, 59), "g1", 11, 12),
			shadowQueueRead(shadowAt(1, 10), "g1", 12),
			shadowQueueRead(shadowAt(2, 59), "g2", 13, 14),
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
		causes: []mergebot.RunCause{
			{Repo: shadowRepo, Run: 102, Attempt: 1, GroupSHA: "g2", At: shadowAt(3, 40), Verdict: "leaves", Named: []int{13}, Tests: []string{"//packages/envoy:api_test"}},
			{Repo: shadowRepo, Run: 103, Attempt: 1, GroupSHA: "g3", At: shadowAt(24, 20), Verdict: "lands"},
			{Repo: shadowRepo, Run: 105, Attempt: 1, GroupSHA: "g5", At: shadowAt(31, 0), Verdict: "leaves", Named: []int{16}, Tests: []string{"//packages/daemon:late_test"}},
		},
		bases: map[string]string{"g1": "base1", "g2": "base2"},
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
		!slices.Equal(run102.Cause.Named, []int{13}) || !slices.Equal(run102.Cause.Tests, []string{"//packages/envoy:api_test"}) {
		t.Errorf("run 102 = %+v cause %+v, want the second group beside it and #13's own failure named", run102, run102.Cause)
	}
	if cause := shadowRunOf(t, report, 103).Cause; cause == nil || !cause.Known || len(cause.Named) != 0 {
		t.Errorf("run 103 cause %+v, want known and naming no member", cause)
	}
	if run := shadowRunOf(t, report, 104); run.Cause != nil || run.MembersReadAt != nil {
		t.Errorf("run 104 = %+v, want a cancelled run with no cause and unknown members", run)
	}
	if cause := shadowRunOf(t, report, 105).Cause; cause == nil || cause.Known {
		t.Errorf("run 105 cause %+v, want unknown: its cause ended past the six hours after the day", cause)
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
	kinds := []string{}
	for _, failure := range report.Failures {
		kinds = append(kinds, failure.Kind)
	}
	if !slices.Equal(kinds, []string{shadowMembershipsUnknown}) ||
		!strings.Contains(report.Failures[0].Detail, "2 merge-group runs") {
		t.Fatalf("failures %+v, want only unknown memberships", report.Failures)
	}
	if len(report.Diagnostics) != 2 || report.Diagnostics[0].Kind != shadowGroupsNotTested || report.Diagnostics[1].Kind != shadowNoKnownCause {
		t.Fatalf("coverage facts must remain separate diagnostics: %+v", report.Diagnostics)
	}
}

func TestTheShadowDayRequiresNamedMemberHeads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		entries []mergebot.QueueEntry
		known   bool
	}{
		{name: "control named head", entries: []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}}, known: true},
		{name: "empty membership", entries: []mergebot.QueueEntry{}},
		{name: "unnamed entry", entries: []mergebot.QueueEntry{{Position: 1}}},
		{name: "missing number", entries: []mergebot.QueueEntry{{Head: "h1", Position: 1}}},
		{name: "missing head", entries: []mergebot.QueueEntry{{Number: 1, Position: 1}}},
		{name: "partly unnamed membership", entries: []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}, {Position: 2}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &shadowRecords{
				groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), Size: 4, Mode: mergebot.ModePrint,
					Members: []mergebot.Member{{Number: 1, Head: "h1"}}}},
				reads: []mergebot.QueueRead{{Repo: shadowRepo, ReadAt: shadowAt(0, 59),
					Groups: []mergebot.QueueGroup{{GroupSHA: "g1", Entries: row.entries}}}},
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: shadowAt(1, 0), conclusion: "success"}}, nil)
			report := shadowOf(t, handler, "alice")
			run := shadowRunOf(t, report, 101)
			if run.Members == nil || len(run.Members) != len(row.entries) {
				t.Fatalf("the queue read's entries must be retained: %+v", run.Members)
			}
			want := []string{}
			if !row.known {
				want = append(want, shadowMembershipsUnknown)
			}
			kinds := []string{}
			for _, failure := range report.Failures {
				kinds = append(kinds, failure.Kind)
			}
			if !slices.Equal(kinds, want) {
				t.Fatalf("entries %+v: day failures %v, want %v", row.entries, kinds, want)
			}
			if !row.known && !strings.Contains(report.Failures[0].Detail, "identifies every pull request and head") {
				t.Fatalf("unknown membership detail must explain unnamed entries, not deny the recorded queue read: %q", report.Failures[0].Detail)
			}
		})
	}
}

// Verification failures and incomplete coverage are separate, fixed-code answers.
func TestTheShadowOfADayFailsForEachReasonItCannotStand(t *testing.T) {
	t.Parallel()
	after := shadowAt(30, 0)
	groups := []mergeBotGroupV2{{Members: []mergeBotMemberV2{{Number: 1, Head: "h1"}}}}
	good := mergeBotShadowRunV2{mergeBotRunV2: mergeBotRunV2{Conclusion: new("failure")},
		Members: []mergeBotShadowMemberV2{{Number: 1, Head: "h1"}}, BotVerdict: "lands",
		Cause: &mergeBotShadowCauseV2{Known: true, Verdict: "lands"}}
	unread := good
	unread.Members, unread.BotVerdict = nil, "not_tested"
	untested := good
	untested.BotVerdict = "not_tested"
	unexplained := good
	unexplained.BotVerdict, unexplained.Cause = "unknown", &mergeBotShadowCauseV2{}
	botRun := []mergeBotRunV2{{ID: 301, HeadBranch: mergeBotStagingBranches + "0193", CreatedAt: shadowAt(4, 0)}}
	for _, row := range []struct {
		name        string
		groups      []mergeBotGroupV2
		runs        []mergeBotShadowRunV2
		botRuns     []mergeBotRunV2
		now         time.Time
		want        []string
		diagnostics []string
	}{
		{name: "a day that stands", groups: groups, runs: []mergeBotShadowRunV2{good}, now: after},
		{name: "no group", runs: []mergeBotShadowRunV2{good}, now: after, want: []string{shadowNoGroup}},
		{name: "no run", groups: groups, now: after, want: []string{shadowNoRun}, diagnostics: []string{shadowNoKnownCause}},
		{name: "no membership known", groups: groups, runs: []mergeBotShadowRunV2{unread}, now: after, want: []string{shadowMembershipsUnknown}, diagnostics: []string{shadowGroupsNotTested}},
		{name: "empty groups", groups: []mergeBotGroupV2{{}}, runs: []mergeBotShadowRunV2{untested}, now: after, want: []string{shadowNoGroup}, diagnostics: []string{shadowGroupsNotTested}},
		{name: "no tested proposal", groups: groups, runs: []mergeBotShadowRunV2{untested}, now: after, diagnostics: []string{shadowGroupsNotTested}},
		{name: "no known failed cause", groups: groups, runs: []mergeBotShadowRunV2{unexplained}, now: after, diagnostics: []string{shadowGroupsNotTested, shadowNoKnownCause}},
		{name: "a CI run the bot started", groups: groups, runs: []mergeBotShadowRunV2{good}, botRuns: botRun, now: after, want: []string{shadowBotRanCI}},
		{name: "a day not over", groups: groups, runs: []mergeBotShadowRunV2{good}, now: shadowAt(12, 0), want: []string{shadowDayNotOver}},
	} {
		failures, diagnostics := shadowDayStatus(shadowRepo, shadowDay, shadowAt(23, 59), row.now, row.groups, row.runs, row.botRuns)
		var kinds []string
		for _, failure := range failures {
			kinds = append(kinds, failure.Kind)
		}
		if !slices.Equal(kinds, row.want) {
			t.Errorf("%s: failures %+v, want %v", row.name, failures, row.want)
		}
		kinds = nil
		for _, diagnostic := range diagnostics {
			kinds = append(kinds, diagnostic.Kind)
		}
		if !slices.Equal(kinds, row.diagnostics) {
			t.Errorf("%s: diagnostics %+v, want %v", row.name, diagnostics, row.diagnostics)
		}
	}
}

// TestTheShadowReportNamesACIRunTheBotStarted: a push run of ci.yaml on one of the bot's staging
// branches is a CI run the bot started, which the report answers and the day fails for, while a
// push run of main is none of the bot's. A report that read no push run answers none.
func TestTheShadowReportNamesACIRunTheBotStarted(t *testing.T) {
	t.Parallel()
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: 11, Head: "h11"}}, LeftOut: []mergebot.LeftOut{}}},
		reads:  []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 59), "g1", 11)},
		bases:  map[string]string{"g1": "base"},
		causes: []mergebot.RunCause{{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(1, 20), Verdict: "lands"}},
	}
	handler, _ := shadowServer(t, records,
		[]shadowRun{{id: 101, sha: "g1", branch: "gh-readonly-queue/main/pr-11-base1", created: shadowAt(1, 0), conclusion: "failure"}},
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
	privateOwn := deliveryrank.Base{Issue: "PRIV-7", Project: "PRIV", Board: "a0", CreatedAt: shadowDay, Private: true}
	publicOwn := deliveryrank.Base{Issue: "PUB-3", Project: "PUB", Board: "a1", CreatedAt: shadowDay}
	private := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", Priority: &priority, BoardRank: "a0",
		Ranked: deliveryrank.Ranked{Own: privateOwn, Effective: privateOwn}}
	public := mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "PUB-3", Project: "PUB", Priority: &priority, BoardRank: "a1",
		Ranked: deliveryrank.Ranked{Own: publicOwn, Effective: publicOwn}}
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), Size: 10, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: 21, Head: "h21", Rank: private}, {Number: 22, Head: "h22", Rank: public}},
			LeftOut: []mergebot.LeftOut{{Number: 23, Rank: private, Reason: mergebot.LeftOutCheckNotPassed, Check: "e2e PRIV-23"}}}},
		reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 59), "g1", 21, 22, 23)},
	}
	handler, database := shadowServer(t, records,
		[]shadowRun{{id: 101, sha: "g1", branch: "gh-readonly-queue/main/pr-22-base1", created: shadowAt(1, 0), conclusion: "success"}}, nil)
	createTestProject(t, handler, "PUB", "PRIV")
	seedExec(t, database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	ranked := func(own deliveryrank.Base) *mergeBotRankedV2 {
		base := mergeBotRankBaseV2{Issue: own.Issue, Project: own.Project, Board: own.Board, CreatedAt: own.CreatedAt}
		return &mergeBotRankedV2{Own: base, Effective: base}
	}
	wholePrivate := mergeBotRankV2{Known: true, HasIssue: true, IssueKey: "PRIV-7", Project: "PRIV", ResolvedPriority: &priority, BoardRank: "a0", Ranked: ranked(privateOwn)}
	wholePublic := mergeBotRankV2{Known: true, HasIssue: true, IssueKey: "PUB-3", Project: "PUB", ResolvedPriority: &priority, BoardRank: "a1", Ranked: ranked(publicOwn)}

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
		if want := (mergeBotLeftOutV2{Number: 23, Rank: row.private, Reason: "check_not_passed", Check: row.check}); !reflect.DeepEqual(group.LeftOut[0], want) {
			t.Errorf("%s: left out %+v, want %+v", row.login, group.LeftOut[0], want)
		}
		differences := shadowRunOf(t, report, 101).Differences
		want := mergeBotShadowDifferenceV2{Kind: "github_only", Number: 23, GitHub: "member", Bot: "left_out", Reason: "check_not_passed"}
		if !slices.Contains(differences, want) {
			t.Errorf("%s: no redacted #23 difference: %+v", row.login, differences)
		}
		body, err := json.Marshal(differences)
		if err != nil || strings.Contains(string(body), "PRIV") {
			t.Errorf("comparison exposes a private issue: %s, %v", body, err)
		}
	}
}

// TestTheShadowReportWithNoMergeBotRecordsIsFeatureOff: a Dispatch whose Deps hold no merge bot
// records answers the report 404 FEATURE_OFF, as a credential route on a Dispatch with no broker
// answers, and asks GitHub nothing; a handler that read through the nil records would panic.
func TestTheShadowReportWithNoMergeBotRecordsIsFeatureOff(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{noMergeBot: true})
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
// before anything is read, and /api/v1 serves no such route.
func TestTheShadowReportNeedsAnIdentityAndIsNoV1Route(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	query := "?repo=" + shadowRepo + "&day=2026-12-06"
	assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	if v1 := dispatchRequest(t, handler, http.MethodGet, "/api/v1/merge-bot/shadow"+query, nil, "alice"); v1.Code != http.StatusNotFound {
		t.Errorf("GET /api/v1/merge-bot/shadow = %d %s; want 404, a row /api/v2 alone serves", v1.Code, v1.Body.String())
	}
}

func TestTheShadowReportIncludesEarlierEntriesInACumulativeMergeGroup(t *testing.T) {
	t.Parallel()
	read := mergebot.QueueRead{Repo: shadowRepo, ReadAt: shadowAt(1, 0), Groups: []mergebot.QueueGroup{
		{GroupSHA: "g1", Entries: []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}}},
		{GroupSHA: "g2", Entries: []mergebot.QueueEntry{{Number: 2, Head: "h2", Position: 2}}},
		{Entries: []mergebot.QueueEntry{{Number: 3, Head: "h3", Position: 3}}},
	}}
	members := mergeGroupMembers([]mergebot.QueueRead{read})
	if got := members.first["g1"].entries; !reflect.DeepEqual(got, []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}}) {
		t.Fatalf("first merge group members = %+v, want only #1", got)
	}
	want := []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}, {Number: 2, Head: "h2", Position: 2}}
	if got := members.first["g2"].entries; !reflect.DeepEqual(got, want) {
		t.Fatalf("second cumulative merge group members = %+v, want #1 then #2", got)
	}
}

// A queue read torn across pages while the queue moved repeats a place. It holds no merge group, so
// a group's members come from the next read that orders it.
func TestTheShadowReportTakesNoMembersFromAReadWithARepeatedPlace(t *testing.T) {
	t.Parallel()
	torn := mergebot.QueueRead{Repo: shadowRepo, ReadAt: shadowAt(1, 0), Groups: []mergebot.QueueGroup{
		{GroupSHA: "g1", Entries: []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}}},
		{GroupSHA: "g2", Entries: []mergebot.QueueEntry{{Number: 2, Head: "h2", Position: 1}}},
	}}
	later := mergebot.QueueRead{Repo: shadowRepo, ReadAt: shadowAt(2, 0), Groups: []mergebot.QueueGroup{
		{GroupSHA: "g1", Entries: []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}}},
		{GroupSHA: "g2", Entries: []mergebot.QueueEntry{{Number: 2, Head: "h2", Position: 2}}},
	}}
	members := mergeGroupMembers([]mergebot.QueueRead{torn, later})
	want := []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}, {Number: 2, Head: "h2", Position: 2}}
	if got := members.first["g2"]; !got.at.Equal(later.ReadAt) || !reflect.DeepEqual(got.entries, want) {
		t.Fatalf("merge group g2 = %+v at %s, want %+v at %s, the later read's", got.entries, got.at, want, later.ReadAt)
	}
}

func TestTheShadowReportDoesNotUseAnOutcomeFromAnEarlierQueueEntry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		conclusion string
		verdict    string
		groupSHA   string
	}{
		{name: "later success", conclusion: "success", verdict: "lands", groupSHA: "earlier"},
		{name: "later member failure", conclusion: "failure", verdict: "leaves", groupSHA: "earlier"},
		{name: "waiting exit before later success", conclusion: "success", verdict: "lands"},
		{name: "waiting exit before later member failure", conclusion: "failure", verdict: "leaves"},
	} {
		t.Run(row.name, func(t *testing.T) {
			earlier := shadowOutcome(1, mergebot.OutcomeLeftOther, shadowAt(1, 20), 99, "")
			earlier.GroupSHA = row.groupSHA
			if row.groupSHA == "" {
				earlier.Run = 0
			}
			records := &shadowRecords{
				groups: []mergebot.Group{
					{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "old-base", Size: 4, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}},
					{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(2, 30), BaseSHA: "new-base", Size: 4, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}},
				},
				reads: []mergebot.QueueRead{
					shadowQueueRead(shadowAt(1, 0), row.groupSHA, 1),
					{Repo: shadowRepo, ReadAt: shadowAt(2, 0), Groups: []mergebot.QueueGroup{}},
					shadowQueueRead(shadowAt(3, 0), "later", 1),
				},
				outcomes: []mergebot.Outcome{earlier},
				bases:    map[string]string{"later": "new-base"},
			}
			if row.conclusion == "failure" {
				records.causes = []mergebot.RunCause{{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "later", At: shadowAt(3, 10), Verdict: "leaves", Named: []int{1}, Tests: []string{"//packages/envoy:api_test"}}}
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "later", created: shadowAt(3, 1), conclusion: row.conclusion}}, nil)
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if run.BotVerdict != row.verdict || len(run.Members) != 1 {
				t.Fatalf("later run = %+v, want one known member and verdict %s", run, row.verdict)
			}
			if run.Members[0].Outcome != nil {
				t.Errorf("earlier entry's outcome was attached to the later run: %+v", run.Members[0].Outcome)
			}
			want := mergeBotShadowDifferenceV2{Kind: "unknown", Number: 1, GitHub: "unknown", Bot: row.verdict, Reason: "outcome_not_recorded"}
			if !slices.Contains(run.Differences, want) || slices.ContainsFunc(run.Differences, func(d mergeBotShadowDifferenceV2) bool { return d.Kind == "outcome" }) {
				t.Errorf("later run differences = %+v, want an unknown comparison rather than an old entry's verdict", run.Differences)
			}
		})
	}
}

func TestTheShadowReportAttachesAnUnobservedMergeAtOrAfterItsMembershipRead(t *testing.T) {
	t.Parallel()
	for _, offset := range []time.Duration{0, time.Minute} {
		t.Run(offset.String(), func(t *testing.T) {
			t.Parallel()
			readAt := shadowAt(1, 0)
			landed := shadowOutcome(1, mergebot.OutcomeLanded, readAt.Add(offset), 0, "")
			records := &shadowRecords{
				groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}}},
				reads: []mergebot.QueueRead{
					shadowQueueRead(readAt, "g", 1),
				},
				outcomes: []mergebot.Outcome{landed},
				bases:    map[string]string{"g": "base"},
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g", created: readAt, conclusion: "success"}}, nil)
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if run.BotVerdict != "lands" || len(run.Members) != 1 || run.Members[0].Outcome == nil || run.Members[0].Outcome.Kind != mergebot.OutcomeLanded {
				t.Fatalf("unobserved merge at or after membership was not attached: %+v", run)
			}
			if len(run.Differences) != 0 {
				t.Errorf("known merge acquired a false difference: %+v", run.Differences)
			}
		})
	}
}

func TestTheShadowReportComparesAnOutcomeFromACumulativePredecessor(t *testing.T) {
	t.Parallel()
	first := shadowOutcome(1, mergebot.OutcomeLanded, shadowAt(3, 0), 99, "")
	first.GroupSHA = "predecessor"
	second := shadowOutcome(2, mergebot.OutcomeLanded, shadowAt(3, 0), 101, "")
	second.GroupSHA = "later"
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}, {Number: 2, Head: "h2"}}}},
		reads: []mergebot.QueueRead{
			shadowQueueRead(shadowAt(1, 0), "predecessor", 1),
			{Repo: shadowRepo, ReadAt: shadowAt(2, 0), Groups: []mergebot.QueueGroup{
				{GroupSHA: "predecessor", Entries: []mergebot.QueueEntry{{Number: 1, Head: "h1", Position: 1}}},
				{GroupSHA: "later", Entries: []mergebot.QueueEntry{{Number: 2, Head: "h2", Position: 2}}},
			}},
		},
		outcomes: []mergebot.Outcome{first, second},
		bases:    map[string]string{"later": "base"},
	}
	handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "later", created: shadowAt(2, 1), conclusion: "success"}}, nil)
	run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
	if run.BotVerdict != "lands" || len(run.Members) != 2 {
		t.Fatalf("cumulative run = %+v, want its two known members and lands", run)
	}
	if run.Members[0].Outcome == nil || run.Members[0].Outcome.Kind != mergebot.OutcomeLanded || run.Members[1].Outcome == nil {
		t.Errorf("cumulative outcomes = %+v, want both the predecessor's and this group's outcomes", run.Members)
	}
	if len(run.Differences) != 0 {
		t.Errorf("cumulative differences = %+v, want the recorded outcomes compared as agreement", run.Differences)
	}
}

func TestTheShadowReportDoesNotInventACauseFromAnEndedHead(t *testing.T) {
	t.Parallel()
	records := &shadowRecords{
		reads:    []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 0), "g1", 1)},
		outcomes: []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLeftOther, shadowAt(1, 30), 101, "")},
	}
	handler, _ := shadowServer(t, records, []shadowRun{
		{id: 101, sha: "g1", created: shadowAt(1, 0), conclusion: "failure"},
	}, nil)
	run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
	if len(run.Members) != 1 || run.Members[0].Outcome == nil || run.Members[0].Outcome.Kind != mergebot.OutcomeLeftOther {
		t.Fatalf("known ended-head outcome was not attached: %+v", run.Members)
	}
	cause := run.Cause
	if cause == nil || cause.Known {
		t.Fatalf("unrecorded run cause = %+v, want unknown despite a left_other outcome", cause)
	}
}

func TestTheShadowReportExplainsMembershipOrderAndOutcomeDifferences(t *testing.T) {
	t.Parallel()
	id := uuid.Must(uuid.NewV7())
	records := &shadowRecords{
		groups: []mergebot.Group{
			{Repo: shadowRepo, ID: id, PassAt: shadowAt(1, 0), Size: 10, Mode: mergebot.ModePrint,
				Members: []mergebot.Member{{Number: 2, Head: "h2"}, {Number: 1, Head: "h1"}, {Number: 3, Head: "h3"}},
				LeftOut: []mergebot.LeftOut{{Number: 4, Reason: mergebot.LeftOutNotApproved}}},
			{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(2, 1), Size: 10, Mode: mergebot.ModePrint},
		},
		reads:    []mergebot.QueueRead{shadowQueueRead(shadowAt(2, 0), "g1", 1, 2, 4)},
		outcomes: []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLeftOther, shadowAt(2, 30), 101, "")},
	}
	handler, _ := shadowServer(t, records, []shadowRun{
		{id: 101, sha: "g1", created: shadowAt(2, 0), conclusion: "success"},
	}, nil)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("shadow route = %d %s", response.Code, response.Body.String())
	}
	var report struct {
		Runs []struct {
			BotGroup    *string `json:"bot_group"`
			Differences []struct {
				Kind   string `json:"kind"`
				Number int    `json:"number"`
				Reason string `json:"reason"`
			} `json:"differences"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Runs) != 1 || report.Runs[0].BotGroup == nil || *report.Runs[0].BotGroup != id.String() {
		t.Fatalf("run must use the bot's last group before its start: %+v", report.Runs)
	}
	want := map[string]bool{"github_only:4": false, "bot_only:3": false, "order:0": false, "outcome:1": false}
	for _, difference := range report.Runs[0].Differences {
		key := fmt.Sprintf("%s:%d", difference.Kind, difference.Number)
		if _, ok := want[key]; ok && difference.Reason != "" {
			want[key] = true
		}
		if key == "github_only:4" && difference.Reason != "not_approved" {
			t.Errorf("#4's reason = %q, want not_approved", difference.Reason)
		}
	}
	for key, found := range want {
		if !found {
			t.Errorf("no explained %s difference: %+v", key, report.Runs[0].Differences)
		}
	}
}

func TestTheShadowReportReadsTheRecordedCauseOfTheExactRunAttempt(t *testing.T) {
	t.Parallel()
	records := &shadowRecords{causes: []mergebot.RunCause{
		{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(1, 20), Verdict: "leaves", Named: []int{1}, Tests: []string{"//old:test"}},
		{Repo: shadowRepo, Run: 101, Attempt: 2, GroupSHA: "g1", At: shadowAt(1, 40), Verdict: "unknown"},
		{Repo: shadowRepo, Run: 102, Attempt: 1, GroupSHA: "g2", At: shadowAt(2, 20), Verdict: "splits", Named: []int{2, 3}, Tests: []string{"//shared:test"}, Cancelled: true},
		{Repo: shadowRepo, Run: 103, Attempt: 1, GroupSHA: "g3", At: shadowAt(3, 20), Verdict: "lands", Tests: []string{"//unrelated:test"}},
	}}
	handler, _ := shadowServer(t, records, []shadowRun{
		{id: 101, attempt: 2, sha: "g1", created: shadowAt(1, 0), conclusion: "failure"},
		{id: 102, sha: "g2", created: shadowAt(2, 0), conclusion: "failure"},
		{id: 103, sha: "g3", created: shadowAt(3, 0), conclusion: "failure"},
	}, nil)
	report := shadowOf(t, handler, "alice")
	if cause := shadowRunOf(t, report, 101).Cause; cause == nil || cause.Known || len(cause.Named) != 0 {
		t.Errorf("attempt 2's unexplained cause = %+v, want unknown, not attempt 1's blame", cause)
	}
	if cause := shadowRunOf(t, report, 102).Cause; cause == nil || !cause.Known || cause.Verdict != "splits" ||
		!slices.Equal(cause.Named, []int{2, 3}) || !slices.Equal(cause.Tests, []string{"//shared:test"}) || !cause.Cancelled {
		t.Errorf("shared failure's cause = %+v, want both members, the failed target and cancellation, without any ended head", cause)
	}
	if cause := shadowRunOf(t, report, 103).Cause; cause == nil || !cause.Known || cause.Verdict != "lands" ||
		len(cause.Named) != 0 || !slices.Equal(cause.Tests, []string{"//unrelated:test"}) {
		t.Errorf("unrelated failure's cause = %+v, want known and naming no member", cause)
	}
}

func TestTheShadowReportComparesAnEarlyRunWithTheGroupCarriedFromYesterday(t *testing.T) {
	t.Parallel()
	id := uuid.Must(uuid.NewV7())
	records := &shadowRecords{
		groups: []mergebot.Group{{Repo: shadowRepo, ID: id, PassAt: shadowAt(-1, 50), Size: 10, Mode: mergebot.ModePrint,
			Members: []mergebot.Member{{Number: 1, Head: "h1"}}}},
		reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(0, 4), "g1", 1)},
	}
	handler, _ := shadowServer(t, records, []shadowRun{
		{id: 101, sha: "g1", created: shadowAt(0, 5), conclusion: "success"},
	}, nil)
	report := shadowOf(t, handler, "alice")
	if run := shadowRunOf(t, report, 101); run.BotGroup == nil || *run.BotGroup != id.String() {
		t.Fatalf("early run bot group = %+v, want yesterday's unchanged group %s", run.BotGroup, id)
	}
	if len(report.Groups) != 0 || !slices.ContainsFunc(report.Failures, func(f mergeBotShadowFailureV2) bool { return f.Kind == shadowNoGroup }) {
		t.Fatalf("a carried group must not count as a group recorded today: %+v", report)
	}
}

func TestTheShadowReportUsesTheMembershipReadInsteadOfTheRunsClock(t *testing.T) {
	t.Parallel()
	first, second := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	records := &shadowRecords{
		groups: []mergebot.Group{
			{Repo: shadowRepo, ID: first, PassAt: shadowAt(0, 30), BaseSHA: "old-base", Size: 4, Mode: mergebot.ModePrint,
				Members: []mergebot.Member{{Number: 1, Head: "h1"}}},
			{Repo: shadowRepo, ID: second, PassAt: shadowAt(1, 30), BaseSHA: "new-base", Size: 4, Mode: mergebot.ModePrint,
				Members: []mergebot.Member{{Number: 1, Head: "h1"}}},
			{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(2, 0), BaseSHA: "new-base", Size: 4, Mode: mergebot.ModePrint},
		},
		reads: []mergebot.QueueRead{
			shadowQueueRead(shadowAt(0, 50), "old-group", 1),
			{Repo: shadowRepo, ReadAt: shadowAt(1, 10)},
			shadowQueueRead(shadowAt(1, 30), "g1", 1),
			{Repo: shadowRepo, ReadAt: shadowAt(1, 40)},
		},
		bases: map[string]string{"g1": "new-base"},
	}
	handler, _ := shadowServer(t, records, []shadowRun{
		{id: 101, attempt: 2, sha: "g1", created: shadowAt(1, 0), started: shadowAt(3, 0), conclusion: "success"},
	}, nil)
	if run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101); run.BotGroup == nil || *run.BotGroup != second.String() || run.BotVerdict != "lands" {
		t.Fatalf("run = %+v, want the proposal at its database membership read, %s", run, second)
	}
}

func TestTheShadowComparisonKeepsAgreementAndUnknownVerdictsDistinct(t *testing.T) {
	t.Parallel()
	group := mergebot.Group{Members: []mergebot.Member{{Number: 1, Head: "h1"}}}
	for _, row := range []struct {
		name, verdict, head, outcome string
		cause                        *mergeBotShadowCauseV2
		want                         []mergeBotShadowDifferenceV2
	}{
		{name: "merged as the bot would land", verdict: "lands", head: "h1", outcome: mergebot.OutcomeLanded},
		{name: "removed as the cause names", verdict: "leaves", head: "h1", outcome: mergebot.OutcomeLeftOwnFailure,
			cause: &mergeBotShadowCauseV2{Known: true, Named: []int{1}}},
		{name: "merged despite the bot removing it", verdict: "leaves", head: "h1", outcome: mergebot.OutcomeLanded,
			cause: &mergeBotShadowCauseV2{Known: true, Named: []int{1}},
			want:  []mergeBotShadowDifferenceV2{{Kind: "outcome", Number: 1, GitHub: "landed", Bot: "remove", Reason: "bot_cause_names_member"}}},
		{name: "split requires another test", verdict: "splits", head: "h1", outcome: mergebot.OutcomeLanded,
			want: []mergeBotShadowDifferenceV2{{Kind: "outcome", Number: 1, GitHub: "landed", Bot: "retest", Reason: "bot_would_retest"}}},
		{name: "unexplained removal is not a known verdict", verdict: "unknown", head: "h1", outcome: mergebot.OutcomeLeftOther,
			want: []mergeBotShadowDifferenceV2{{Kind: "outcome", Number: 1, GitHub: "left_other", Bot: "unknown", Reason: "bot_verdict_unknown"}}},
		{name: "changed head cannot reuse a verdict", verdict: "lands", head: "new-head", outcome: mergebot.OutcomeLeftOther,
			want: []mergeBotShadowDifferenceV2{{Kind: "head", Number: 1, GitHub: "new-head", Bot: "h1", Reason: "head_changed"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := mergeBotShadowRunV2{
				BotVerdict: row.verdict, Cause: row.cause,
				Members: []mergeBotShadowMemberV2{{Number: 1, Head: row.head, Outcome: &mergeBotOutcomeV2{Kind: row.outcome}}},
			}
			if got := shadowDifferences(run, group, true, ""); !slices.Equal(got, row.want) {
				t.Fatalf("differences = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestTheShadowVerdictBelongsOnlyToTheTestedGroup(t *testing.T) {
	t.Parallel()
	one := mergebot.Member{Number: 1, Head: "h1"}
	two := mergebot.Member{Number: 2, Head: "h2"}
	for _, row := range []struct {
		name       string
		proposed   []mergebot.Member
		actual     []int
		unknown    bool
		failed     bool
		wantBot    string
		wantActual string
	}{
		{name: "control same tested membership", proposed: []mergebot.Member{one}, actual: []int{1}, wantBot: "lands", wantActual: "lands"},
		{name: "bot adds an untested member", proposed: []mergebot.Member{one, two}, actual: []int{1}, wantBot: "not_tested", wantActual: "lands"},
		{name: "bot leaves out a tested member", proposed: []mergebot.Member{one}, actual: []int{1, 2}, wantBot: "not_tested", wantActual: "lands"},
		{name: "bot changes a tested head", proposed: []mergebot.Member{{Number: 1, Head: "another-head"}}, actual: []int{1}, wantBot: "not_tested", wantActual: "lands"},
		{name: "bot changes the tested order", proposed: []mergebot.Member{two, one}, actual: []int{1, 2}, wantBot: "not_tested", wantActual: "lands"},
		{name: "unknown actual members prove no proposal", proposed: []mergebot.Member{one}, actual: []int{1}, unknown: true, wantBot: "not_tested", wantActual: "lands"},
		{name: "control same failed membership", proposed: []mergebot.Member{one}, actual: []int{1}, failed: true, wantBot: "leaves", wantActual: "leaves"},
		{name: "failure cannot blame an untested proposal", proposed: []mergebot.Member{one, two}, actual: []int{1}, failed: true, wantBot: "not_tested", wantActual: "leaves"},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &shadowRecords{groups: []mergebot.Group{{
				Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 0), BaseSHA: "base", Size: 4,
				Mode: mergebot.ModePrint, Members: row.proposed,
			}}}
			if !row.unknown {
				records.reads = []mergebot.QueueRead{shadowQueueRead(shadowAt(2, 0), "g1", row.actual...)}
			}
			conclusion := "success"
			if row.failed {
				conclusion = "failure"
				records.causes = []mergebot.RunCause{{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1",
					At: shadowAt(2, 30), Verdict: "leaves", Named: []int{1}, Tests: []string{"//one:test"}}}
			}
			for _, number := range row.actual {
				kind := mergebot.OutcomeLanded
				if row.failed {
					kind = mergebot.OutcomeLeftOwnFailure
				}
				records.outcomes = append(records.outcomes, shadowOutcome(number, kind, shadowAt(2, 30), 101, ""))
			}
			handler, database := shadowServer(t, records, []shadowRun{
				{id: 101, sha: "g1", created: shadowAt(2, 0), conclusion: conclusion},
			}, nil)
			seedExec(t, database, "the tested merge-group base",
				`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, 'g1', 'queue/group', 'base')`, shadowRepo)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo="+shadowRepo+"&day="+shadowDay.Format(time.DateOnly), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("shadow route = %d %s", response.Code, response.Body.String())
			}
			var report struct {
				Runs []struct {
					BotVerdict string                 `json:"bot_verdict"`
					Conclusion string                 `json:"conclusion"`
					Cause      *mergeBotShadowCauseV2 `json:"cause"`
				} `json:"runs"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil || len(report.Runs) != 1 {
				t.Fatalf("decode run: %+v, %v", report, err)
			}
			run := report.Runs[0]
			if run.BotVerdict != row.wantBot {
				t.Errorf("actual %v %s, proposed %+v: bot verdict = %q, want %q", row.actual, conclusion, row.proposed, run.BotVerdict, row.wantBot)
			}
			if run.Conclusion != conclusion {
				t.Errorf("actual group's conclusion = %q, want %q independently of the proposal", run.Conclusion, conclusion)
			}
			if row.failed && (run.Cause == nil || !run.Cause.Known || run.Cause.Verdict != row.wantActual || !slices.Equal(run.Cause.Named, []int{1})) {
				t.Errorf("actual failed group's cause was lost: %+v", run.Cause)
			}
		})
	}
}

func TestTheShadowReportRequiresTheTestedBase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, proposedBase, actualBase, headRef, repo string
		record, destroyed                             bool
		wantBot                                       string
		wantDifference                                *mergeBotShadowDifferenceV2
	}{
		{name: "control same tested base", proposedBase: "base-a", actualBase: "base-a", headRef: "queue/group", record: true, wantBot: "lands"},
		{name: "same heads but different base", proposedBase: "base-b", actualBase: "base-a", headRef: "queue/group", record: true, wantBot: "not_tested",
			wantDifference: &mergeBotShadowDifferenceV2{Kind: "head", GitHub: "base base-a", Bot: "base base-b", Reason: "head_changed"}},
		{name: "known run base unknown proposal", actualBase: "base-a", headRef: "queue/group", record: true, wantBot: "not_tested",
			wantDifference: &mergeBotShadowDifferenceV2{Kind: "unknown", GitHub: "base base-a", Bot: "base unknown", Reason: "fact_not_read"}},
		{name: "actual base absent", proposedBase: "base-a", wantBot: "not_tested",
			wantDifference: &mergeBotShadowDifferenceV2{Kind: "unknown", GitHub: "base unknown", Bot: "base base-a", Reason: "fact_not_read"}},
		{name: "queue fallback is not the tested base", proposedBase: "base-a", actualBase: "base-a", record: true, wantBot: "not_tested",
			wantDifference: &mergeBotShadowDifferenceV2{Kind: "unknown", GitHub: "base unknown", Bot: "base base-a", Reason: "fact_not_read"}},
		{name: "webhook base empty", proposedBase: "base-a", headRef: "queue/group", record: true, wantBot: "not_tested",
			wantDifference: &mergeBotShadowDifferenceV2{Kind: "unknown", GitHub: "base unknown", Bot: "base base-a", Reason: "fact_not_read"}},
		{name: "control historical destroyed group", proposedBase: "base-a", actualBase: "base-a", headRef: "queue/group", record: true, destroyed: true, wantBot: "lands"},
		{name: "another repository proves no base", proposedBase: "base-a", actualBase: "base-a", headRef: "queue/group", repo: "another/repo", record: true, wantBot: "not_tested",
			wantDifference: &mergeBotShadowDifferenceV2{Kind: "unknown", GitHub: "base unknown", Bot: "base base-a", Reason: "fact_not_read"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &shadowRecords{
				groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 50), BaseSHA: row.proposedBase,
					Size: 4, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}}},
				reads:    []mergebot.QueueRead{shadowQueueRead(shadowAt(2, 0), "g1", 1)},
				outcomes: []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLanded, shadowAt(2, 30), 101, "")},
			}
			handler, database := shadowServer(t, records, []shadowRun{
				{id: 101, sha: "g1", created: shadowAt(2, 0), started: shadowAt(2, 20), conclusion: "success"},
			}, nil)
			if row.record {
				repo := shadowRepo
				if row.repo != "" {
					repo = row.repo
				}
				seedExec(t, database, "the actual merge-group base",
					`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, destroyed_at)
					 values ($1, 'g1', $2, $3, case when $4 then now() else null end)`, repo, row.headRef, row.actualBase, row.destroyed)
				var base, headRef string
				if err := database.Pool.QueryRow(t.Context(),
					`select base_sha, head_ref from merge_window_merge_groups where repo = $1 and head_sha = 'g1'`, repo).Scan(&base, &headRef); err != nil ||
					base != row.actualBase || headRef != row.headRef {
					t.Fatalf("actual group record = %q/%q, %v; want %q/%q", base, headRef, err, row.actualBase, row.headRef)
				}
			}
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if len(run.Members) != 1 || run.Members[0].Number != 1 || run.Members[0].Head != "h1" {
				t.Fatalf("actual membership must remain #1 at h1: %+v", run.Members)
			}
			if run.BotVerdict != row.wantBot {
				t.Errorf("actual base %q, proposal base %q, same head h1: verdict = %q, want %q", row.actualBase, row.proposedBase, run.BotVerdict, row.wantBot)
			}
			if row.wantDifference == nil {
				if len(run.Differences) != 0 {
					t.Errorf("matching base and heads must have no differences: %+v", run.Differences)
				}
			} else if !slices.Contains(run.Differences, *row.wantDifference) {
				t.Errorf("differences = %+v, want %+v", run.Differences, *row.wantDifference)
			}
			if run.Conclusion == nil || *run.Conclusion != "success" {
				t.Errorf("actual run conclusion changed: %+v", run.Conclusion)
			}
		})
	}
}

func TestTheShadowReportRecoversTheTestedBaseAfterAQueueFallback(t *testing.T) {
	t.Parallel()
	for _, fallback := range []bool{false, true} {
		name := "control webhook first"
		if fallback {
			name = "queue fallback then authoritative webhook"
		}
		t.Run(name, func(t *testing.T) {
			records := &shadowRecords{
				groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 50), BaseSHA: "base-a",
					Size: 4, Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}}},
				reads:    []mergebot.QueueRead{shadowQueueRead(shadowAt(2, 0), "g1", 1)},
				outcomes: []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLanded, shadowAt(2, 30), 101, "")},
			}
			handler, database := shadowServer(t, records, []shadowRun{
				{id: 101, sha: "g1", created: shadowAt(2, 0), started: shadowAt(2, 20), conclusion: "success"},
			}, nil)
			if fallback {
				seedExec(t, database, "a queue-reader fallback",
					`insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, 'g1', '', 'current-main')`, shadowRepo)
				if run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101); run.BotVerdict != "not_tested" {
					t.Fatalf("the fallback itself proved the proposal: %+v", run)
				}
			}
			payload := fmt.Sprintf(`{"kind":"merge_group","action":"checks_requested","repo":%q,"head_sha":"g1","head_ref":"queue/group","base_sha":"base-a"}`, shadowRepo)
			changed, err := delivery.RecordWindowEnvelope(t.Context(), database.Pool, []string{shadowRepo}, payload)
			if err != nil {
				t.Fatal(err)
			}
			var base, headRef string
			if err := database.Pool.QueryRow(t.Context(), `select base_sha, head_ref from merge_window_merge_groups
				where repo = $1 and head_sha = 'g1'`, shadowRepo).Scan(&base, &headRef); err != nil {
				t.Fatal(err)
			}
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if !changed || base != "base-a" || headRef != "queue/group" || run.BotVerdict != "lands" {
				t.Fatalf("authoritative evidence did not recover: changed=%t base=%q ref=%q verdict=%q", changed, base, headRef, run.BotVerdict)
			}
			if changed, err := delivery.RecordWindowEnvelope(t.Context(), database.Pool, []string{shadowRepo}, payload); err != nil || changed {
				t.Errorf("redelivered authoritative event = changed %t, %v; want no change", changed, err)
			}
		})
	}
}
