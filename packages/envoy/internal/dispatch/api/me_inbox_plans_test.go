package api

import (
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const meInboxPath = "/api/v2/me/inbox"

func readMeInbox(t *testing.T, handler http.Handler, query string) meInbox {
	t.Helper()
	res := dispatchRequest(t, handler, http.MethodGet, meInboxPath+query, nil, "")
	requireCommandStatus(t, "GET "+meInboxPath+query, res, http.StatusOK)
	return decodeBody[meInbox](t, res)
}

func inboxPlans(inbox meInbox) []meInboxEntry {
	var plans []meInboxEntry
	for _, item := range inbox.Items {
		if item.Kind == "plan" || item.Plan != nil {
			plans = append(plans, item)
		}
	}
	return plans
}

func requireWaitingConversationsAreTheInboxPlans(t *testing.T, handler http.Handler, want int) []goingConversation {
	t.Helper()
	inbox := readMeInbox(t, handler, "")
	plans := inboxPlans(inbox)
	listed := listGoingConversations(t, handler, "?state=waiting")
	if len(plans) != want || inbox.Counts.PlansWaiting != want || listed.Total != want || len(listed.Items) != want {
		t.Fatalf("the Inbox holds %d plans (counts %d) and %d of %d waiting conversations are listed; want %d of each",
			len(plans), inbox.Counts.PlansWaiting, len(listed.Items), listed.Total, want)
	}
	byRun := map[string]goingConversation{}
	for _, item := range listed.Items {
		if item.Plan == nil {
			t.Fatalf("the waiting conversation %+v has no plan", item)
		}
		byRun[item.Plan.Run] = item
	}
	for _, entry := range plans {
		shown := *entry.Plan
		item, found := byRun[shown.Run]
		at, err := time.Parse(time.RFC3339Nano, entry.At)
		if !found || err != nil || item.ID != shown.Conversation || item.Latest != shown.Run || item.State != "waiting" ||
			item.LatestTitle != shown.Title || !reflect.DeepEqual(item.LatestContext, shown.Context) ||
			item.Plan.Plan != shown.Plan || item.Plan.Version != shown.Version || item.Plan.State != "waiting" ||
			item.Plan.Changes != shown.Changes || item.Plan.Waiting != shown.Waiting || item.Plan.Issues != shown.Issues ||
			!item.Plan.At.Equal(at) {
			t.Fatalf("the Inbox plan %+v at %s is listed as %+v with plan %+v; want the same run, words, page, plan and time",
				shown, entry.At, item, item.Plan)
		}
	}
	return listed.Items
}

func TestTheWaitingConversationsAreTheInboxsPlansOneForOne(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	harbour := createTestIssue(t, w.alice, commandWitnessProject, "Harbour lights")
	another := func(title string) string {
		t.Helper()
		made := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]string{"project": commandWitnessProject, "title": title}, "")
		requireCommandStatus(t, "create "+title, made, http.StatusCreated)
		return decodeBody[struct{ Key string }](t, made).Key
	}
	ferry, quay := another("Ferry timetable"), another("Quay rota")
	first, _ := w.parkProposal(t, "Rename the harbour lights", e4Rename(t, harbour, "Harbour beacons"))
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 1)
	turnedDown := w.readPlan(t, commandBarRuns+"/"+first)
	rejected := dispatchRequest(t, w.alice, http.MethodPut, commandBarRuns+"/"+first+"/plan-review", goingReviewInput{
		Decision: "reject", Plan: turnedDown.Number, Version: turnedDown.Version}, "")
	requireCommandStatus(t, "turn the first plan down", rejected, http.StatusOK)
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 0)

	followUp, _ := w.parkProposalOf(t, goingRunInput{Words: "Then rename the ferry timetable\nIt is published now.", Continues: first,
		Context: &goingContextInput{Path: "/issues/" + ferry, Project: commandWitnessProject, Issue: ferry}},
		e4Rename(t, ferry, "Published timetable"), e4Rename(t, harbour, "Harbour beacons"))
	approved, _ := w.parkProposal(t, "Rename the quay rota", e4Rename(t, quay, "Quay roster"))
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 2)
	requireCommandStatus(t, "approve the quay plan", w.review(t, commandBarRuns+"/"+approved, w.readPlan(t, commandBarRuns+"/"+approved),
		commandTick{Row: 0, Tick: true}), http.StatusOK)

	listed := requireWaitingConversationsAreTheInboxPlans(t, w.alice, 1)
	if item := listed[0]; item.ID != first || item.Latest != followUp || item.TurnCount != 2 ||
		item.Title != "Rename the harbour lights" || item.LatestTitle != "Then rename the ferry timetable" ||
		item.Context == nil || item.Context.Issue != "" || item.LatestContext == nil || item.LatestContext.Issue != ferry ||
		item.Plan.Changes != 2 || item.Plan.Issues != 2 {
		t.Fatalf("the waiting conversation = %+v, plan %+v; want the first turn's title and page beside the follow-up's, "+
			"and the follow-up's plan of 2 changes on 2 issues", item, item.Plan)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.bob, 0)
}

func TestACommandBarPlanThatWaitsIsInItsPersonsInboxAndAnApprovalHoursLaterResumesItsRunOnce(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	timetable := createTestIssue(t, w.alice, commandWitnessProject, "Dock timetable")
	made := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]string{"project": commandWitnessProject, "title": "Crew rota"}, "")
	requireCommandStatus(t, "create the crew rota", made, http.StatusCreated)
	rota := decodeBody[struct{ Key string }](t, made).Key
	words := "Rename the dock timetable and the crew rota\nBoth are published now."
	id, client := w.parkProposal(t, words, e4Rename(t, timetable, "Published timetable"), e4Rename(t, rota, "Published rota"))
	plan := w.readPlan(t, commandBarRuns+"/"+id)

	inbox := readMeInbox(t, w.alice, "")
	plans := inboxPlans(inbox)
	if len(plans) != 1 || plans[0].Kind != "plan" || plans[0].Type != "plan" || plans[0].Plan == nil {
		t.Fatalf("alice's Inbox holds %+v; want her one waiting plan", plans)
	}
	shown := *plans[0].Plan
	if shown.Run != id || shown.Conversation != id || shown.Title != "Rename the dock timetable and the crew rota" ||
		shown.Words != words || shown.Plan != plan.Number || shown.Version != plan.Version || shown.Changes != 2 ||
		shown.Waiting != 2 || shown.Issues != 2 || shown.Context == nil || shown.Context.Project != commandWitnessProject {
		t.Fatalf("the Inbox plan = %+v; want run %s, plan %d version %s with 2 changes on 2 issues", shown, id, plan.Number, plan.Version)
	}
	if counts := inbox.Counts; counts.PlansWaiting != 1 || counts.ByType["plan"] != 1 ||
		counts.NeedsYou != counts.AsksWaiting+counts.ThreadsUnread+1 {
		t.Fatalf("alice's Inbox counts = %+v; want one waiting plan in needs_you", counts)
	}
	if only := readMeInbox(t, w.alice, "?type=plan"); len(only.Items) != 1 || only.Items[0].Plan == nil || *only.Total != 1 {
		t.Fatalf("type=plan answers %+v; want the one plan", only)
	}
	if counted := readMeInbox(t, w.alice, "?shape=counts"); counted.Counts.PlansWaiting != 1 || counted.Counts.NeedsYou != inbox.Counts.NeedsYou {
		t.Fatalf("shape=counts answers %+v; want the list's counts %+v", counted.Counts, inbox.Counts)
	}
	if unread := readMeInbox(t, w.alice, "?state=unread"); len(inboxPlans(unread)) != 1 {
		t.Fatalf("state=unread leaves the waiting plan out: %+v", unread.Items)
	}
	if owned := readMeInbox(t, w.alice, "?issue="+timetable); len(inboxPlans(owned)) != 0 {
		t.Fatalf("issue=%s keeps a plan, which has no owner: %+v", timetable, owned.Items)
	}
	theirs := readMeInbox(t, w.bob, "")
	if len(inboxPlans(theirs)) != 0 || theirs.Counts.PlansWaiting != 0 {
		t.Fatalf("bob's Inbox holds alice's plan: %+v, counts %+v", theirs.Items, theirs.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 1)
	requireWaitingConversationsAreTheInboxPlans(t, w.bob, 0)

	for _, statement := range []string{
		`update going_runs set created_at = created_at - interval '5 hours' where id = $1`,
		`update going_run_events set created_at = created_at - interval '5 hours' where run_id = $1`,
		`update going_run_steps set created_at = created_at - interval '5 hours' where run_id = $1`,
	} {
		if _, err := w.db.Pool.Exec(t.Context(), statement, id); err != nil {
			t.Fatal(err)
		}
	}
	later := inboxPlans(readMeInbox(t, w.alice, "?type=plan"))
	if len(later) != 1 {
		t.Fatalf("five hours later alice's Inbox holds %+v; want the plan", later)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 1)
	if at, err := time.Parse(time.RFC3339Nano, later[0].At); err != nil || time.Since(at) < 5*time.Hour || time.Since(at) > 6*time.Hour {
		t.Fatalf("the plan is ordered at %s (%v); want when it was proposed, five hours ago", later[0].At, err)
	}

	fromInbox := goingplan.Plan{Number: later[0].Plan.Plan, Version: later[0].Plan.Version}
	approved := w.review(t, commandBarRuns+"/"+id, fromInbox, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true})
	requireCommandStatus(t, "approve from the Inbox five hours later", approved, http.StatusOK)
	if after := readMeInbox(t, w.alice, ""); len(inboxPlans(after)) != 0 || after.Counts.PlansWaiting != 0 || after.Counts.ByType["plan"] != 0 {
		t.Fatalf("the approved plan stays in the Inbox: %+v, counts %+v", inboxPlans(after), after.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 0)
	again := w.review(t, commandBarRuns+"/"+id, fromInbox, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true})
	requireCommandStatus(t, "approve the same plan again", again, http.StatusConflict)
	if code := decodeBody[struct{ Code string }](t, again).Code; code != apicode.GoingPlanChanged.Name() {
		t.Fatalf("a second approval answers %s; want %s", code, apicode.GoingPlanChanged)
	}

	applyCommandRows(t, client, id, []int{0, 1})
	if claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "inbox-approval-witness"}); err != nil || claim.Run != nil {
		t.Fatalf("a second claim after the approval = %+v, %v; want none", claim.Run, err)
	}
	e4IssueTitle(t, w.alice, timetable, "", "Published timetable")
	e4IssueTitle(t, w.alice, rota, "", "Published rota")
	run := decodeBody[goingrun.Run](t, dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns+"/"+id, nil, ""))
	if run.State != "done" || run.Used.WorkingMS > time.Hour.Milliseconds() {
		t.Fatalf("the resumed run = %+v; want it done with no charge for the five hours it waited", run)
	}
	if conversation := readGoingConversation(t, w.alice, id); conversation.TurnCount != 1 || conversation.Latest != id {
		t.Fatalf("the approval started a new turn: %+v", conversation.goingConversation)
	}
}

func TestARejectedCommandBarPlanLeavesTheInboxAndStopsItsRun(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Harbour lights")
	id, _ := w.parkProposal(t, "Rename the harbour lights", e4Rename(t, issue, "Harbour beacons"))
	plans := inboxPlans(readMeInbox(t, w.alice, "?type=plan"))
	if len(plans) != 1 {
		t.Fatalf("alice's Inbox holds %+v; want the waiting plan", plans)
	}
	rejected := dispatchRequest(t, w.alice, http.MethodPut, commandBarRuns+"/"+id+"/plan-review", goingReviewInput{
		Decision: "reject", Plan: plans[0].Plan.Plan, Version: plans[0].Plan.Version}, "")
	requireCommandStatus(t, "reject from the Inbox", rejected, http.StatusOK)
	after := readMeInbox(t, w.alice, "")
	if len(inboxPlans(after)) != 0 || after.Counts.PlansWaiting != 0 {
		t.Fatalf("the rejected plan stays in the Inbox: %+v, counts %+v", inboxPlans(after), after.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 0)
	run := decodeBody[goingrun.Run](t, dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns+"/"+id, nil, ""))
	if run.State != "stopped" {
		t.Fatalf("the rejected run = %+v; want it stopped", run)
	}
	e4IssueTitle(t, w.alice, issue, "", "Harbour lights")
}

func TestAnExpiredCommandBarPlanLeavesTheInbox(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Pier rota")
	id, _ := w.parkProposal(t, "Rename the pier rota", e4Rename(t, issue, "Pier schedule"))
	if _, err := w.db.Pool.Exec(t.Context(), `update going_runs set created_at = now() - interval '7 days 1 minute' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	inbox := readMeInbox(t, w.alice, "")
	if plans := inboxPlans(inbox); len(plans) != 0 || inbox.Counts.PlansWaiting != 0 ||
		slices.ContainsFunc(inbox.Items, func(item meInboxEntry) bool { return item.Type == "plan" }) {
		t.Fatalf("a plan kept past its conversation's seven days is in the Inbox: %+v, counts %+v", plans, inbox.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 0)
}

func TestAStoppedCommandBarRunTakesItsPlanOutOfTheInbox(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Slipway rota")
	id, _ := w.parkProposal(t, "Rename the slipway rota", e4Rename(t, issue, "Slipway schedule"))
	if plans := inboxPlans(readMeInbox(t, w.alice, "?type=plan")); len(plans) != 1 {
		t.Fatalf("alice's Inbox holds %+v; want the waiting plan", plans)
	}
	stopped := dispatchRequest(t, w.alice, http.MethodPut, commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "")
	requireCommandStatus(t, "stop the waiting run", stopped, http.StatusOK)
	after := readMeInbox(t, w.alice, "")
	if len(inboxPlans(after)) != 0 || after.Counts.PlansWaiting != 0 {
		t.Fatalf("the plan of a stopped run stays in the Inbox: %+v, counts %+v", inboxPlans(after), after.Counts)
	}
	requireWaitingConversationsAreTheInboxPlans(t, w.alice, 0)
}
