package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type scriptedDecisions struct {
	yes   []string
	picks map[string]string
	held  chan struct{}
	left  chan struct{}
}

type scriptedTitles string

func (s scriptedTitles) Write(context.Context, string, string) (string, int, error) {
	return string(s), 7, nil
}

func startChangePlanner(t *testing.T, served *server, first *scriptedDecisions, titles string, limit ...func(*AgentListener)) *atomic.Pointer[scriptedDecisions] {
	t.Helper()
	var current atomic.Pointer[scriptedDecisions]
	current.Store(first)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		script := current.Load()
		var asked struct {
			Questions map[string]agentloop.Question
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Errorf("decode the decision request: %v", err)
		}
		if script.held != nil {
			select {
			case script.held <- struct{}{}:
			case <-r.Context().Done():
			}
			<-r.Context().Done()
			close(script.left)
			return
		}
		answers := make(map[string]agentloop.Decision)
		for id, question := range asked.Questions {
			answer := agentloop.Decision{Type: question.Type, Confidence: 1}
			if question.Type == "noul" {
				if slices.Contains(script.yes, id) {
					answer.Noul = 1
				}
				answers[id] = answer
				continue
			}
			var options map[string]string
			if err := json.Unmarshal(question.Criteria, &options); err != nil {
				t.Errorf("read the options of %s: %v", id, err)
			}
			answer.Choice = script.picks[id]
			for _, usual := range []string{"none", "unchanged", "nobody", "any", "open"} {
				if _, offered := options[usual]; offered && answer.Choice == "" {
					answer.Choice = usual
				}
			}
			if answer.Choice == "" {
				answer.Choice = slices.Sorted(maps.Keys(options))[0]
			}
			if _, offered := options[answer.Choice]; !offered {
				t.Errorf("%s offers no %q: %v", id, answer.Choice, options)
			}
			answers[id] = answer
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-test", "answers": answers,
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	testcleanup.Add(t, provider.Close)
	served.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	served.deps.ChangeWriter = scriptedTitles(titles)
	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	planner := served.changePlanner(ctx)
	for _, set := range limit {
		set(planner)
	}
	go func() {
		defer close(stopped)
		planner.planChanges(ctx)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.ReceiveInCleanup(t, "the change planner to stop", stopped)
	})
	return &current
}

func TestAPanicOutsideThePlanningStopsNoServer(t *testing.T) {
	t.Parallel()
	broken := &server{deps: Deps{Logger: slog.New(slog.DiscardHandler)}, goingRunEvents: NewGoingRunEventSignal()}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	planner := broken.changePlanner(ctx)
	if _, refusal := planner.claimChange(ctx, "planner"); refusal == nil || refusal.Code != agentwire.CodeCallPanicked {
		t.Fatalf("a claim that panics answers %+v, want %s", refusal, agentwire.CodeCallPanicked)
	}
	held, release := context.WithCancel(ctx)
	planner.holdChange(held, release, "planner", agentwire.ClaimedRun{ID: "run"})
	if held.Err() == nil {
		t.Fatal("a hold that panics leaves its run at work")
	}
}

func (w commandWitness) ask(t *testing.T, input goingRunInput) string {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, "")
	requireCommandStatus(t, "start a command-bar run", res, http.StatusCreated)
	return commandBarRuns + "/" + decodeBody[struct{ ID string }](t, res).ID
}

func (w commandWitness) reaches(t *testing.T, path, state string) goingRunWithPlan {
	t.Helper()
	return testwait.Until(t, "the run to be "+state, func() (goingRunWithPlan, bool) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		if run.State == "failed" && state != "failed" {
			t.Fatalf("the run failed: %s", res.Body)
		}
		return run, run.State == state
	})
}

func (w commandWitness) replies(t *testing.T, path string) string {
	t.Helper()
	var words string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data->>'text', ' ' order by sequence), '')
		from going_run_events where run_id = $1::uuid and name = 'reply'`, strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&words); err != nil {
		t.Fatal(err)
	}
	return words
}

func TestCommandBarPlansCarriesOutAndReversesAChange(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	before := w.issues(t)
	startChangePlanner(t, w.server, &scriptedDecisions{
		yes:   []string{"op:priority", "op:create"},
		picks: map[string]string{"priority:" + issue: "1", "parent:$0": issue, "project:$0": commandWitnessProject},
	}, `{"issues":[{"title":"Test the navigation beacon"}]}`)

	can := dispatchRequest(t, w.alice, http.MethodGet, "/api/v1/going/capability", nil, "")
	requireCommandStatus(t, "read the capability", can, http.StatusOK)
	if !decodeBody[goingCapability](t, can).CanChange {
		t.Fatalf("a server with both models says it plans no changes: %s", can.Body)
	}

	path := w.ask(t, goingRunInput{Words: "set " + issue + " to P1 and file a beacon test under it", Line: "do"})
	plan := w.reaches(t, path, "waiting").Plan
	w.unchanged(t, before)
	if plan == nil || len(plan.Rows) != 2 || plan.Titles[issue] != "Original ferry work" {
		t.Fatalf("plan = %+v, want the new priority and the new issue, with the issue's title", plan)
	}
	var ticks []commandTick
	create := -1
	for _, row := range plan.Rows {
		tick := commandTick{Row: row.Number, Tick: true}
		if row.Tool == "dispatch_issue" {
			create = row.Number
			tick.Values = map[string]string{"title": "Test the harbour beacon"}
		}
		ticks = append(ticks, tick)
	}
	requireCommandStatus(t, "approve the plan", w.review(t, path, *plan, ticks...), http.StatusOK)
	done := w.reaches(t, path, "done")
	made := done.Plan.Rows[create].Created
	if !done.Undoable || made == "" || done.Plan.Titles[made] != "Test the harbour beacon" {
		t.Fatalf("the carried-out run does not name what it made: %+v", done.Plan)
	}
	child := slices.IndexFunc(w.issues(t), func(i commandIssue) bool {
		return i.key == made && i.parent == issue && i.title == "Test the harbour beacon"
	})
	if child < 0 {
		t.Fatalf("the approved issue was not made under %s: %+v", issue, w.issues(t))
	}
	requireCommandStatus(t, "undo", reverseCommand(w.alice, path), http.StatusOK)
	if undone := w.issues(t)[child]; undone.status != "done" {
		t.Fatalf("Undo left the new issue open: %+v", undone)
	}
}

func TestCommandBarAsksAndTakesTheAnswerAsAFollowUp(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:status", "key:" + commandWitnessProject + "-999"},
		picks: map[string]string{"status:" + issue: "done"}}, "")

	first := w.ask(t, goingRunInput{Words: "close " + commandWitnessProject + "-999", Line: "do"})
	if run := w.reaches(t, first, "done"); run.Plan != nil {
		t.Fatalf("a request for an unknown issue made a plan: %+v", run.Plan)
	}
	if got, want := w.replies(t, first), "I cannot find "+commandWitnessProject+"-999. Which issue do you mean?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	second := w.ask(t, goingRunInput{Words: "I meant " + issue, Line: "do", Continues: strings.TrimPrefix(first, commandBarRuns+"/")})
	plan := w.reaches(t, second, "waiting").Plan
	if plan == nil || len(plan.Rows) != 1 || plan.Rows[0].Item != issue || !strings.Contains(string(plan.Rows[0].After), `"done"`) {
		t.Fatalf("the follow-up did not plan the first request on %s: %+v", issue, plan)
	}
}

func TestCommandBarStopsPlanningWhenThePersonStopsTheRun(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	held, left := make(chan struct{}), make(chan struct{})
	script := startChangePlanner(t, w.server, &scriptedDecisions{held: held, left: left}, "",
		func(a *AgentListener) { a.decisionTime = time.Hour })
	path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"})
	testwait.Receive(t, "the planner to ask for a decision", held)
	requireCommandStatus(t, "stop the run", dispatchRequest(t, w.alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
	if run := w.reaches(t, path, "stopped"); run.Plan != nil {
		t.Fatalf("a stopped run holds a plan: %+v", run.Plan)
	}
	stopped := time.Now()
	testwait.Receive(t, "the planner to give up its decision", left)
	if waited := time.Since(stopped); waited > goingCallTime/2 {
		t.Fatalf("the planner held its decision for %s after the stop", waited)
	}
	script.Store(&scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}})
	if run := w.reaches(t, w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"}), "waiting"); run.Plan == nil {
		t.Fatal("the planner took no run after a stopped one")
	}
}

func TestCommandBarAnswersNoQuestion(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	startChangePlanner(t, w.server, &scriptedDecisions{}, "")
	path := w.ask(t, goingRunInput{Words: "what changed this week?", Line: "ask"})
	w.reaches(t, path, "done")
	if got := w.replies(t, path); got != changeOnlyReply {
		t.Fatalf("reply = %q, want %q", got, changeOnlyReply)
	}
}

func (w commandWitness) approve(t *testing.T, path string) {
	t.Helper()
	plan := w.reaches(t, path, "waiting").Plan
	var ticks []commandTick
	for _, row := range plan.Rows {
		ticks = append(ticks, commandTick{Row: row.Number, Tick: true})
	}
	requireCommandStatus(t, "approve the plan", w.review(t, path, *plan, ticks...), http.StatusOK)
}

func (w commandWitness) requireRowsDone(t *testing.T, run goingRunWithPlan, count int) {
	t.Helper()
	if len(run.Plan.Rows) != count {
		t.Fatalf("plan = %+v, want %d rows", run.Plan, count)
	}
	for _, row := range run.Plan.Rows {
		if row.State != "done" || row.Reason != "" {
			t.Fatalf("change %d is %s: %s", row.Number+1, row.State, row.Reason)
		}
	}
}

func TestAFaultWhileAPlanIsApprovedIsNotAnEndedSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, plant, lift string }{
		{"before the review", `update going_run_grants set kind = 'unreadable'`, `update going_run_grants set kind = 'sign_in'`},
		{"after the review", `create function spoil_grant() returns trigger language plpgsql as $$
			begin
				update going_run_grants set kind = 'unreadable' where run_id = new.id;
				return new;
			end $$;
			create trigger spoil_grant after update on going_runs for each row execute function spoil_grant()`,
			`drop trigger spoil_grant on going_runs`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}}, "")
			path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"})
			plan := w.reaches(t, path, "waiting").Plan
			seedExec(t, w.db, "let the grant hold a kind no server reads", `alter table going_run_grants drop constraint going_run_grants_kind_check`)
			seedExec(t, w.db, "plant the fault", tc.plant)
			refused := w.review(t, path, *plan, commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "approve while the grant cannot be read", refused, http.StatusInternalServerError)
			if strings.Contains(refused.Body.String(), "sign-in") || strings.Contains(refused.Body.String(), "credential") {
				t.Fatalf("a fault reads as an ended sign-in: %s", refused.Body)
			}
			seedExec(t, w.db, "lift the fault", tc.lift)
			w.approve(t, path)
			w.requireRowsDone(t, w.reaches(t, path, "done"), 1)
		})
	}
}

func TestCommandBarMakesTwoChangesToOneIssueOnOneApproval(t *testing.T) {
	t.Parallel()
	for words, script := range map[string]scriptedDecisions{
		"claim %s and start it":        {yes: []string{"op:claim", "op:status", "claim:%s"}, picks: map[string]string{"status:%s": "in_progress"}},
		"close %s with the label late": {yes: []string{"op:status", "op:label_add", "add:%s:late"}, picks: map[string]string{"status:%s": "done"}},
	} {
		t.Run(words, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			named := scriptedDecisions{picks: map[string]string{}}
			for _, id := range script.yes {
				named.yes = append(named.yes, strings.ReplaceAll(id, "%s", issue))
			}
			for id, pick := range script.picks {
				named.picks[strings.ReplaceAll(id, "%s", issue)] = pick
			}
			startChangePlanner(t, w.server, &named, "")
			path := w.ask(t, goingRunInput{Words: strings.ReplaceAll(words, "%s", issue), Line: "do"})
			w.approve(t, path)
			w.requireRowsDone(t, w.reaches(t, path, "done"), 2)
		})
	}
}

func TestCommandBarWritesApprovedChangesOnceTheDatabaseTakesThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		rowTime time.Duration
		kills   int
	}{
		{"within the time of one change", time.Hour, 0},
		{"after the run went back to the queue", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			seedExec(t, w.db, "count refused writes", `create sequence refused_writes`)
			seedExec(t, w.db, "make the refusal", `create function refuse_write() returns trigger language plpgsql as $$
				begin
					if nextval('refused_writes') <= 1 then raise exception 'planted fault'; end if;
					return new;
				end $$`)
			seedExec(t, w.db, "refuse the first write", `create trigger refuse_write before insert on going_plan_landings
				for each row execute function refuse_write()`)
			startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}}, "",
				func(a *AgentListener) { a.rowTime = tc.rowTime })
			path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"})
			w.approve(t, path)
			w.requireRowsDone(t, w.reaches(t, path, "done"), 1)
			var tries, kills int
			if err := w.db.Pool.QueryRow(t.Context(), `select (select last_value from refused_writes), kills from going_runs where id = $1::uuid`,
				strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&tries, &kills); err != nil {
				t.Fatal(err)
			}
			if tries != 2 || kills != tc.kills {
				t.Fatalf("the change took %d writes and %d returns to the queue, want 2 and %d", tries, kills, tc.kills)
			}
		})
	}
}

func TestThePlannerReadsAsItsPerson(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	seedExec(t, w.db, "more issues than one page lists", `insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Repaint the hull', '{"kind":"user","id":"alice@d.example"}', 'U' || n from generate_series(100, 349) n`, commandWitnessProject)
	seedExec(t, w.db, "more comments than one read holds", `insert into comments (id, issue_key, author, body, created_at)
		select gen_random_uuid(), $1, '{"kind":"user","id":"bob@d.example"}', 'Remark ' || n || '.', now() - (100 - n) * interval '1 minute'
		from generate_series(1, 52) n`, issue)
	res := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "repaint", Line: "do"}, "")
	requireCommandStatus(t, "start a command-bar run", res, http.StatusCreated)
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := &changeWork{a: planner, run: *claim.Run}

	issues, total, err := work.Issues(ctx, changeplan.Filter{Project: commandWitnessProject})
	if err != nil || len(issues) != 251 || total != 251 {
		t.Fatalf("read %d of %d issues, %v; want all 251", len(issues), total, err)
	}
	told, err := work.Text(ctx, issue)
	if err != nil || !strings.HasPrefix(told, "\ncomment by "+commandWitnessBob+": Remark 52.") || !strings.Contains(told, "Remark 3.") || strings.Contains(told, "Remark 2.") {
		t.Fatalf("the issue's text is %q, %v; want its newest 50 comments, the newest first", told, err)
	}

	if _, err := work.Closest(ctx, commandWitnessProject, "hull paint"); err != nil {
		t.Fatal(err)
	}
	records := searchRecordsWhere(t, w.db, "words = $1", "hull paint")
	for _, record := range records {
		if record.Source != searchorigin.AnswererSource || record.CallerID != commandWitnessAlice {
			t.Errorf("the planner's search is recorded for %q from %q, want %s from the bar", record.CallerID, record.Source, commandWitnessAlice)
		}
	}
	if len(records) == 0 {
		t.Error("the planner's search left no record")
	}
	if _, err := work.read(ctx, "/api/v2/search-results", url.Values{"q": {"unsaid"}, "limit": {"-1"}}, new(struct{})); err == nil || strings.Contains(err.Error(), "unsaid") {
		t.Fatalf("a refused read says %v, want an error without the person's words", err)
	}

	for owner, readable := range map[string]bool{commandWitnessAlice: true, commandWitnessBob: false} {
		seedExec(t, w.db, "make the project private", `update projects set visibility = 'private', owner = $2 where key = $1`, commandWitnessProject, owner)
		if _, found, err := work.Issue(ctx, issue); err != nil || found != readable {
			t.Errorf("in a private project of %s the planner finds the issue: %t, %v; want %t", owner, found, err, readable)
		}
	}
}

func TestThePlannerFindsSubIssuesInEachProjectThePersonMaySee(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	parent := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	for project, owner := range map[string]*string{"SHOAL": nil, "HIDDEN": new(commandWitnessBob)} {
		seedExec(t, w.db, "another project", `insert into projects (key, name, default_assignee, visibility, owner)
			select $1, $1, $2, case when $3::text is null then 'public' else 'private' end, $3`, project, commandWitnessAlice, owner)
	}
	for _, project := range []string{commandWitnessProject, "SHOAL", "HIDDEN"} {
		seedExec(t, w.db, "a sub-issue", `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			values ($1 || '-50', $1, 50, 'Paint the hull', '{"kind":"user","id":"alice@d.example"}', 'U50', $2)`, project, parent)
	}
	w.ask(t, goingRunInput{Words: "close its sub-issues", Line: "do"})
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "source-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := &changeWork{a: planner, run: *claim.Run}
	children, _, err := work.Issues(ctx, changeplan.Filter{Parent: parent})
	var keys []string
	for _, child := range children {
		keys = append(keys, child.Key)
	}
	slices.Sort(keys)
	if want := []string{commandWitnessProject + "-50", "SHOAL-50"}; err != nil || !slices.Equal(keys, want) {
		t.Fatalf("the sub-issues are %q, %v; want %q", keys, err, want)
	}
	if _, _, err := work.Issues(ctx, changeplan.Filter{Project: "HIDDEN"}); err == nil {
		t.Fatal("a list the person may not read answers as an empty one")
	}
}

func TestARunThatRepliedBeforeARestartRepliesOnce(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	path := w.ask(t, goingRunInput{Words: "what changed this week?", Line: "ask"})
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "before-restart"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	if err := (&changeWork{a: planner, run: *claim.Run}).reply(ctx, "Said before the restart."); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, claim.Run.ID); err != nil {
		t.Fatal(err)
	}
	claim, refusal = planner.claim(ctx, agentwire.ClaimRequest{Instance: "after-restart"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run after the restart: %+v, %v", claim, refusal)
	}
	planner.workChange(ctx, "after-restart", *claim.Run)
	w.reaches(t, path, "done")
	if got := w.replies(t, path); got != "Said before the restart." {
		t.Fatalf("replies = %q, want the one from before the restart", got)
	}
}

func TestCommandBarFilesLikeTitlesOfOnePlanButNoCopyOfAnOlderIssue(t *testing.T) {
	t.Parallel()
	const basket = "Checkout loses basket after voucher redemption"
	for name, tc := range map[string]struct {
		older  string
		titles []string
	}{
		"two like titles": {"Dashboard: slow first load", []string{"CSV export: quote comma-containing fields in parser",
			"CSV export: quote comma-containing fields in writer", "Dashboard: slow first load"}},
		"five closer titles before the copy": {basket, []string{basket + " Safari iPhone", basket + " Chrome Android",
			basket + " Firefox Linux", basket + " Edge Windows", basket + " Opera macOS", basket}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			older := createTestIssue(t, w.alice, commandWitnessProject, tc.older)
			var issues []map[string]string
			for _, title := range tc.titles {
				issues = append(issues, map[string]string{"title": title})
			}
			written, err := json.Marshal(map[string]any{"issues": issues})
			if err != nil {
				t.Fatal(err)
			}
			startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:create"}}, string(written))
			path := w.ask(t, goingRunInput{Words: "file these for " + commandWitnessProject, Line: "do"})
			w.approve(t, path)
			rows := w.reaches(t, path, "done").Plan.Rows
			if len(rows) != len(tc.titles) {
				t.Fatalf("the plan has %d rows, want %d", len(rows), len(tc.titles))
			}
			for at, row := range rows[:len(rows)-1] {
				if row.State != "done" || row.Created == "" {
					t.Errorf("row %d, like the others of its plan, is %s %q, want it filed", at, row.State, row.Reason)
				}
			}
			if last := rows[len(rows)-1]; last.State != "failed" || !strings.HasPrefix(last.Reason, "possible duplicate of "+older) {
				t.Errorf("the copy of %s is %s %q, want it refused as its duplicate", older, last.State, last.Reason)
			}
		})
	}
}

func TestARunOfAPersonalTokenReadsOnlyTheTokensProjects(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	listed := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	other := createTestIssue(t, w.alice, "HARBOUR", "Repaint the pier")
	seedExec(t, w.db, "a restricted member", `update people set member_kind = 'restricted' where email = $1`, commandWitnessAlice)
	seedExec(t, w.db, "who owns both projects", `update projects set owner = $1`, commandWitnessAlice)
	minted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "command starter", "projects": []string{commandWitnessProject}}, "")
	requireCommandStatus(t, "make a token for one of them", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted)
	created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "close " + listed, Line: "do"}, token.Token)
	requireCommandStatus(t, "start a run with the token", created, http.StatusCreated)
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "token-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := &changeWork{a: planner, run: *claim.Run}
	for key, readable := range map[string]bool{listed: true, other: false} {
		if _, found, err := work.Issue(ctx, key); err != nil || found != readable {
			t.Errorf("the token's run finds %s: %t, %v; want %t", key, found, err, readable)
		}
	}
}

func TestAFaultInARowsChecksIsNotAMissingApproval(t *testing.T) {
	t.Parallel()
	for want, faults := range map[string][]error{
		agentwire.CodeWriteNotApproved:  {goingplan.Refusal{Reason: "gone"}, goingGrantEnded{Reason: goingGrantSessionEnded}, errorf(apicode.GoingPlanChanged, "your sign-in ended")},
		agentwire.CodeSignInUnavailable: {fmt.Errorf("confirm: %w", identity.ErrSignInUnavailable)},
		agentwire.CodeCallFailed:        {errors.New("connection reset"), context.DeadlineExceeded},
	} {
		for _, fault := range faults {
			if refusal := goingRowCheckRefusal("run", "gone", fault); refusal.Code != want {
				t.Errorf("%v is %s, want %s", fault, refusal.Code, want)
			}
		}
	}
}

func (w commandWitness) unseenIssue(t *testing.T) string {
	t.Helper()
	unseen := createTestIssue(t, w.bob, "MOAT", "Moat work")
	seedExec(t, w.db, "make MOAT private", `update projects set owner = $1, visibility = 'private' where key = 'MOAT'`, commandWitnessBob)
	requireCommandStatus(t, "alice never reads "+unseen, dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+unseen, nil, ""), http.StatusNotFound)
	return unseen
}

func (w commandWitness) tells(t *testing.T, path string, ended bool) (planCode int, said string) {
	t.Helper()
	run := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
	requireCommandStatus(t, "read the run", run, http.StatusOK)
	plan := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
	said = run.Body.String() + "\n" + plan.Body.String()
	if ended {
		said += "\n" + strings.Join(replayEvents(t, w.alice, path, "", ""), "\n")
	}
	return plan.Code, said
}

func TestARunThatReadANameItsReaderNeverSawStillTellsHerItsWords(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	unseen, private := w.unseenIssue(t), w.vaultIssue(t)
	naming := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work after "+unseen)
	created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues", map[string]string{"project": commandWitnessProject, "title": "Ferry work"}, "")
	requireCommandStatus(t, "create the issue to rename", created, http.StatusCreated)
	renamed := decodeBody[struct{ Key string }](t, created).Key
	planner := w.server.changePlanner(ctx)
	planned := func(says string, keys ...string) (string, *changeWork) {
		path := w.ask(t, goingRunInput{Words: says, Line: "do"})
		claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "planner-names"})
		if refusal != nil || claim.Run == nil || commandBarRuns+"/"+claim.Run.ID != path {
			t.Fatalf("claim %s: %+v, %v", path, claim, refusal)
		}
		work := &changeWork{a: planner, run: *claim.Run}
		for _, key := range keys {
			if _, found, err := work.Issue(ctx, key); err != nil || !found {
				t.Fatalf("control: the planner reads %s: found %t, %v", key, found, err)
			}
		}
		return path, work
	}
	replied := func(says, words string, keys ...string) string {
		path, work := planned(says, keys...)
		if err := work.reply(ctx, words); err != nil {
			t.Fatal(err)
		}
		if _, refusal := planner.end(ctx, agentwire.EndRequest{Run: work.run.ID, LeaseToken: work.run.LeaseToken, State: agentwire.StateDone}); refusal != nil {
			t.Fatal(refusal)
		}
		return path
	}
	worked := func(says, words string, keys ...string) string {
		path := w.ask(t, goingRunInput{Words: says, Line: "do"})
		client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
		for at, key := range keys {
			read := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+key, nil, "")
			requireCommandStatus(t, "alice reads "+key, read, http.StatusOK)
			body := commandJSON(t, map[string]any{
				"call":   map[string]any{"tool": "dispatch_read", "arguments": map[string]string{"path": "/api/v2/issues/" + key}},
				"result": fmt.Sprintf("step %d, call 1: status 200\n%s", at+1, read.Body)})
			if _, err := client.Step(ctx, agentwire.StepRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, Step: at + 1,
				Kind: agentwire.StepTool, Body: body, Note: "Read " + key}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
			Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": words})}}}); err != nil {
			t.Fatal(err)
		}
		if err := client.End(ctx, agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateDone}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	type told struct {
		path, words string
		vault       bool
	}
	runs := []told{
		{replied("what is the ferry work", "The planner read the ferry work", naming), "The planner read the ferry work", false},
		{replied("what is the vault work", "The planner read the vault work", naming, private), "The planner read the vault work", true},
		{worked("what is the ferry work", "The agent read the ferry work", naming), "The agent read the ferry work", false},
		{worked("what is the vault work", "The agent read the vault work", naming, private), "The agent read the vault work", true},
	}
	proposed, proposer := planned("rename the ferry work", naming)
	const title = "Ferry work renamed"
	request := proposer.request(agentwire.KindPlan)
	request.Proposal = &agentwire.PlanProposal{Summary: "rename it", Changes: []agentwire.PlanChange{e4Rename(t, renamed, title)}}
	if _, refusal := proposer.retried(ctx, request); refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := planner.end(ctx, agentwire.EndRequest{Run: proposer.run.ID, LeaseToken: proposer.run.LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
		t.Fatal(refusal)
	}
	check := func(lost bool) {
		for _, run := range runs {
			_, said := w.tells(t, run.path, true)
			if shown := strings.Contains(said, run.words); shown != !(lost && run.vault) {
				t.Errorf("with VAULT lost %t, a run that read %s (and VAULT-1 %t) tells alice %s; want %q shown %t",
					lost, naming, run.vault, said, run.words, !(lost && run.vault))
			}
		}
		if code, said := w.tells(t, proposed, false); code != http.StatusOK || !strings.Contains(said, title) {
			t.Errorf("with VAULT lost %t, the plan made from a read of %s answers HTTP %d and the run tells %s, want the plan with %q", lost, naming, code, said, title)
		}
	}
	check(false)
	w.leaveVault(t, private)
	check(true)
}

func TestThePlannerKeepsWhatItReadOfFiveThousandIssues(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	seedExec(t, w.db, "five thousand issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Ferry task ' || n, '{"kind":"user","id":"alice@d.example"}', 'U' || lpad(n::text, 5, '0')
		from generate_series(2, 5000) as n`, commandWitnessProject)
	path := w.ask(t, goingRunInput{Words: "close every ferry task", Line: "do"})
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "planner-five-thousand"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := &changeWork{a: planner, run: *claim.Run}
	started := time.Now()
	issues, total, err := work.Issues(ctx, changeplan.Filter{Project: commandWitnessProject})
	read := time.Since(started)
	if err != nil || len(issues) != 5000 || total != 5000 {
		t.Fatalf("the planner reads %d of %d issues, %v; want 5000", len(issues), total, err)
	}
	const words = "Read every ferry task"
	started = time.Now()
	if err := work.reply(ctx, words); err != nil {
		t.Fatal(err)
	}
	kept := time.Since(started)
	if _, refusal := planner.end(ctx, agentwire.EndRequest{Run: work.run.ID, LeaseToken: work.run.LeaseToken, State: agentwire.StateDone}); refusal != nil {
		t.Fatal(refusal)
	}
	var size, names int
	if err := w.db.Pool.QueryRow(ctx, `select coalesce(sum(octet_length(body->>'read')), 0), coalesce(sum(cardinality(regexp_split_to_array(body->>'read', ' '))), 0)
		from going_run_steps where run_id = $1::uuid and body->>'read' is not null`, work.run.ID).Scan(&size, &names); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	_, said := w.tells(t, path, true)
	checked := time.Since(started)
	t.Logf("5000 issues: read in %s; kept %d names in %d bytes in %s; the run and its events read back in %s", read, names, size, kept, checked)
	if names < 5000 || !strings.Contains(said, words) {
		t.Errorf("the planner kept %d names in %d bytes, and the run tells %s; want every key it read and its reply", names, size, said)
	}
}

func TestWhatThePlannerWroteFromAProjectsLabelsReachesOnlyAReaderWhoStillSeesIt(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	private := w.vaultIssue(t)
	const label = "quartz lantern signal"
	seedExec(t, w.db, "label the private issue", `update issues set labels = array[$2] where key = $1`, private, label)
	path := w.ask(t, goingRunInput{Words: "what labels does the vault use", Line: "do"})
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "planner-labels"})
	if refusal != nil || claim.Run == nil || commandBarRuns+"/"+claim.Run.ID != path {
		t.Fatalf("claim %s: %+v, %v", path, claim, refusal)
	}
	work := &changeWork{a: planner, run: *claim.Run}
	if labels, err := work.Labels(ctx, "VAULT"); err != nil || !slices.Contains(labels, label) {
		t.Fatalf("control: the planner reads the labels of VAULT as %q, %v; want %q", labels, err, label)
	}
	if err := work.reply(ctx, "Read "+label); err != nil {
		t.Fatal(err)
	}
	if _, refusal := planner.end(ctx, agentwire.EndRequest{Run: work.run.ID, LeaseToken: work.run.LeaseToken, State: agentwire.StateDone}); refusal != nil {
		t.Fatal(refusal)
	}
	if _, said := w.tells(t, path, true); !strings.Contains(said, label) {
		t.Fatalf("control: the run tells %s, want its reply", said)
	}
	w.leaveVault(t, private)
	if _, said := w.tells(t, path, true); strings.Contains(said, label) {
		t.Errorf("after alice lost VAULT the run whose planner read the labels of VAULT tells %s", said)
	}
}

func TestARunMayRepeatANameThatStoodInTextItsReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	renamed := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	unseen, source := w.unseenIssue(t), w.vaultIssue(t)
	filed := dispatchRequest(t, w.bob, http.MethodPost, "/api/v1/issues", map[string]string{"project": "MOAT", "title": "Drain the north cistern"}, "")
	requireCommandStatus(t, "bob files a second MOAT issue", filed, http.StatusCreated)
	never := decodeBody[struct{ Key string }](t, filed).Key
	title := "Public report about " + unseen
	seedExec(t, w.db, "the readable issue names the unseen one", `update issues set title = $2 where key = $1`, source, title)
	read := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+source, nil, "")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), title) {
		t.Fatalf("control: alice reads %s as HTTP %d %s, want %q", source, read.Code, read.Body, title)
	}
	planner := w.server.changePlanner(ctx)
	planned := func(says string) (string, *changeWork) {
		path := w.ask(t, goingRunInput{Words: says, Line: "do"})
		claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "planner-mentions"})
		if refusal != nil || claim.Run == nil || commandBarRuns+"/"+claim.Run.ID != path {
			t.Fatalf("claim %s: %+v, %v", path, claim, refusal)
		}
		work := &changeWork{a: planner, run: *claim.Run}
		if got, found, err := work.Issue(ctx, source); err != nil || !found || got.Title != title {
			t.Fatalf("control: the planner reads %s as %+v (found %t, %v), want %q", source, got, found, err, title)
		}
		return path, work
	}
	ended := func(work *changeWork, state string) {
		if _, refusal := planner.end(ctx, agentwire.EndRequest{Run: work.run.ID, LeaseToken: work.run.LeaseToken, State: state}); refusal != nil {
			t.Fatal(refusal)
		}
	}
	replied := func(words string) string {
		path, work := planned("what does the report say")
		if err := work.reply(ctx, words); err != nil {
			t.Fatal(err)
		}
		ended(work, agentwire.StateDone)
		return path
	}
	worked := func(kind string, body map[string]any, words string) string {
		path := w.ask(t, goingRunInput{Words: "what does the report say", Line: "do"})
		client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
		if _, err := client.Step(ctx, agentwire.StepRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, Step: 1,
			Kind: kind, Body: commandJSON(t, body), Note: "Read the report"}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: lease.Run, LeaseToken: lease.LeaseToken,
			Frames: []agentwire.Frame{{Name: "reply", Data: commandJSON(t, map[string]string{"text": words})}}}); err != nil {
			t.Fatal(err)
		}
		if err := client.End(ctx, agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateDone}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	type told struct {
		name, path, words string
		readable          bool
	}
	runs := []told{
		{"the planner repeats the title it read", replied(title), title, true},
		{"a worker repeats the title it read", worked(agentwire.StepTool, map[string]any{
			"call":   map[string]any{"tool": "dispatch_read", "arguments": map[string]string{"path": "/api/v2/issues/" + source}},
			"result": "step 1, call 1: status 200\n" + read.Body.String()}, "Read "+title), "Read " + title, true},
		{"the planner names an issue that stood in nothing it read", replied("Read " + never), "Read " + never, false},
		{"a worker's model step claims to have read about an issue", worked(agentwire.StepModel, map[string]any{
			"read": "", "mentioned": never}, "Read "+never), "Read " + never, false},
		{"a worker's tool step claims to have read about an issue", worked(agentwire.StepTool, map[string]any{
			"call":   map[string]any{"tool": "dispatch_read", "arguments": map[string]string{"path": "/api/v2/issues/" + renamed}},
			"result": "step 1, call 1: status 200\nnothing", "mentioned": never}, "Read "+never), "Read " + never, false},
	}
	proposed, proposer := planned("rename the ferry work after the report")
	request := proposer.request(agentwire.KindPlan)
	request.Proposal = &agentwire.PlanProposal{Summary: "rename it", Changes: []agentwire.PlanChange{e4Rename(t, renamed, title)}}
	if _, refusal := proposer.retried(ctx, request); refusal != nil {
		t.Fatal(refusal)
	}
	ended(proposer, agentwire.StateWaiting)
	check := func(lost bool) {
		for _, run := range runs {
			want := run.readable && !lost
			if _, said := w.tells(t, run.path, true); strings.Contains(said, run.words) != want {
				t.Errorf("with VAULT lost %t, %s: the run tells %s; want %q shown %t", lost, run.name, said, run.words, want)
			}
		}
		code, said := w.tells(t, proposed, false)
		if lost && (code != http.StatusNotFound || strings.Contains(said, title)) {
			t.Errorf("after alice lost VAULT the plan made from the report answers HTTP %d and the run tells %s, want 404 and no %q", code, said, title)
		}
		if !lost && (code != http.StatusOK || !strings.Contains(said, title)) {
			t.Errorf("the plan that renames %s to the report's title answers HTTP %d and the run tells %s, want the plan with %q", renamed, code, said, title)
		}
	}
	check(false)
	w.leaveVault(t, source)
	check(true)
}
