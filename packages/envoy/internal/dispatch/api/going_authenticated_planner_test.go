package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestJ1AuthenticatedPlannerSelfAssignment(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := j1UnassignedIssue(t, w)
	before := w.issues(t)
	judged := j1AssignmentDecider(t, w.server, issue)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	prose := goingtest.NewModel(t, goingtest.Reply{Text: "Assign the issue to unrelated@example.com."})
	stopWorker := s7StartWorker(t, client, agent.Config{
		PlanConfidence: .9,
		Model: agentloop.Model{ID: "j1-prose-fixture",
			Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: prose.URL}},
	})
	defer stopWorker()

	// Hold the issue, words, and judgments fixed while changing the signer.
	logins := make(map[string]bool, 2)
	for _, person := range []struct {
		name string
		http.Handler
	}{{"alice", w.alice}, {"bob", w.bob}} {
		who := dispatchRequest(t, person, http.MethodGet, "/api/v1/whoami", nil, "")
		requireCommandStatus(t, "identify signed-in person", who, http.StatusOK)
		actor := decodeBody[whoamiUser](t, who)
		if actor.Login == "" || actor.Kind != "user" || logins[actor.Login] {
			t.Fatalf("expected a distinct signed-in person: %s", who.Body)
		}
		logins[actor.Login] = true
		for _, pronoun := range []string{"me", "myself"} {
			t.Run(person.name+"/"+pronoun, func(t *testing.T) {
				input := goingRunInput{Words: "Assign " + issue + " to " + pronoun + ".", Line: agentwire.LineDo}
				j1RequireSelfAssignment(t, w, person.Handler, actor.Login, issue, input, before, judged, prose)
			})
		}
		if person.name == "alice" {
			t.Run("alice/page", func(t *testing.T) {
				input := goingRunInput{Words: "Assign this issue to me.", Line: agentwire.LineDo,
					Context: &goingContextInput{Issue: issue}}
				j1RequireSelfAssignment(t, w, person.Handler, actor.Login, issue, input, before, judged, prose)
			})
		}
	}
}

func j1RequireSelfAssignment(t *testing.T, w commandWitness, person http.Handler, login, issue string, input goingRunInput, before []commandIssue, judged *atomic.Int32, prose *goingtest.Model) {
	t.Helper()
	callsBefore := judged.Load()
	id := s7CreatedRun(t, dispatchRequest(t, person, http.MethodPost, commandBarRuns, input, ""))
	run := j1AwaitPlanOrEnd(t, w, id, login)
	j1RequireUnassigned(t, w, issue)
	w.unchanged(t, before)
	if run.State != agentwire.StateWaiting {
		t.Fatalf("authenticated Do run ended in %q (reason %v) without a waiting self-assignment plan", run.State, deref(run.StopReason))
	}
	if calls := judged.Load() - callsBefore; calls != 5 || run.Used.Calls != int(calls) || len(prose.Requests()) != 0 {
		t.Fatalf("draft needs five charged typed judgments and no prose: provider calls=%d, budget=%+v", calls, run.Used)
	}
	res := dispatchRequest(t, person, http.MethodGet, commandBarRuns+"/"+id+"/plan", nil, "")
	requireCommandStatus(t, "read stored self-assignment draft", res, http.StatusOK)
	plan := decodeBody[goingplan.Plan](t, res)
	if plan.Run != id || plan.State != agentwire.StateWaiting || len(plan.Rows) != 1 {
		t.Fatalf("expected one waiting row for the run: %s", res.Body)
	}
	row := plan.Rows[0]
	var args map[string]string
	want := map[string]string{"issue": issue, "assignee": login}
	if err := json.Unmarshal(row.Arguments, &args); err != nil || !maps.Equal(args, want) ||
		row.Tool != "dispatch_issue_update" || row.State != agentwire.StateWaiting || len(row.Needs) != 0 {
		t.Fatalf("wanted only the signed-in person's assignee %v, got %s", want, res.Body)
	}
}

func TestJ1AuthenticatedPlannerRefusesLostSigner(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := j1UnassignedIssue(t, w)
	before := w.issues(t)
	judged := j1AssignmentDecider(t, w.server, issue)
	input := goingRunInput{Words: "Assign " + issue + " to myself.", Line: agentwire.LineDo}
	unsigned := dispatchRequest(t, w.handler, http.MethodPost, commandBarRuns, input, "")
	if unsigned.Code != http.StatusUnauthorized && unsigned.Code != http.StatusForbidden {
		t.Fatalf("unsigned Do returned HTTP %d: %s", unsigned.Code, unsigned.Body)
	}
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, ""))
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	claim := s7Claim(t, client, id, "j1-lost-signer")
	who := dispatchRequest(t, w.alice, http.MethodGet, "/api/v1/whoami", nil, "")
	requireCommandStatus(t, "identify signed-in person", who, http.StatusOK)
	login := decodeBody[whoamiUser](t, who).Login
	if claim.ActingLogin == "" || claim.ActingLogin != login {
		t.Fatal("the private response did not bind the signed-in lease owner")
	}
	decision := agentwire.CallRequest{Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: commandJSON(t, map[string]string{"words": input.Words}),
			Questions: map[string]agentloop.Question{"kind:issue": {Type: "noul"}}}}
	live, err := client.Call(t.Context(), decision)
	if err != nil || live.Decision == nil || live.Decision.Answers["kind:issue"].Noul == nil ||
		*live.Decision.Answers["kind:issue"].Noul != .99 || judged.Load() != 1 {
		t.Fatalf("live signed lease did not reach the typed decision: %+v, %v", live, err)
	}
	sessions := peoplestore.NewPgSessionStore(w.db.Pool)
	if err := sessions.RevokeSessions(t.Context(), commandWitnessAlice); err != nil {
		t.Fatal(err)
	}
	lost, err := client.Call(t.Context(), decision)
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeGrantEnded || refusal.Reason != goingGrantSessionEnded ||
		lost.Decision != nil || judged.Load() != 1 {
		t.Fatalf("signed-out person still authorized a decision under the same lease: %+v, %v", lost, err)
	}
	plan := agentwire.CallRequest{Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindPlan, Step: 1,
		Proposal: &agentwire.PlanProposal{Summary: "Assign issue", Changes: []agentwire.PlanChange{{
			Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": issue, "assignee": login}),
		}}}, ParkPlan: &agentwire.Budget{}}
	_, err = client.Call(t.Context(), plan)
	workerTLSRequireCode(t, err, agentwire.CodeStaleLease)
	workerTLSRequireRefusalEnd(t, w.db, client, claim, agentwire.StateStopped, goingGrantSessionEnded)
	j1RequireUnassigned(t, w, issue)
	e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
	w.unchanged(t, before)
}

func TestJ1AuthenticatedPlannerRechecksSignInAfterPlanEvent(t *testing.T) {
	t.Parallel()
	for _, revoke := range []bool{false, true} {
		name := "live-sign-in"
		if revoke {
			name = "revoked-sign-in"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			held, release := heldUntilReleased(t)
			defer release()
			var membership *e4HeldMembership
			w := newCommandWitnessWithMembership(t, storetest.Open(t), false, func(people auth.PeopleStore) auth.PeopleStore {
				membership = &e4HeldMembership{PeopleStore: people, entered: make(chan string, 1), released: held}
				return membership
			})
			issue := j1UnassignedIssue(t, w)
			input := goingRunInput{Words: "Assign " + issue + " to myself.", Line: agentwire.LineDo}
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, ""))
			listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
			claim := s7Claim(t, client, id, "j1-final-sign-in")
			request := agentwire.CallRequest{Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindPlan, Step: 1,
				ParkPlan: &agentwire.Budget{}, Proposal: &agentwire.PlanProposal{
					Summary: "Assign issue", Changes: []agentwire.PlanChange{{
						Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": issue, "assignee": claim.ActingLogin}),
					}},
				}}
			membership.remaining.Store(3)
			result := e4CallPlanAsynchronously(ctx, client, request)
			select {
			case login := <-membership.entered:
				if login != commandWitnessAlice {
					t.Fatalf("confirmation checked %q instead of the signer", login)
				}
			case early := <-result:
				t.Fatalf("plan answered before confirmation: %+v", early)
			case <-ctx.Done():
				t.Fatal("the leased plan never reached confirmation")
			}
			var eventAppendHeld bool
			if err := w.db.Pool.QueryRow(ctx, `select exists (
				select from pg_locks where locktype='relation' and granted and mode='RowExclusiveLock'
					and database=(select oid from pg_database where datname=current_database())
					and relation='going_run_events'::regclass
			)`).Scan(&eventAppendHeld); err != nil || !eventAppendHeld {
				t.Fatalf("confirmation must keep the plan event uncommitted: held=%t, err=%v", eventAppendHeld, err)
			}
			e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
			if revoke {
				if err := peoplestore.NewPgSessionStore(w.db.Pool).RevokeSessions(ctx, commandWitnessAlice); err != nil {
					t.Fatal(err)
				}
			}
			release()
			out := testwait.Receive(t, "the draft after confirmation", result)
			j1RequireUnassigned(t, w, issue)
			if revoke {
				e4RequirePlanRefusal(t, out.answer, out.err, agentwire.CodeGrantEnded, goingGrantSessionEnded)
				e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
				return
			}
			if out.err != nil || out.answer.Status != http.StatusOK {
				t.Fatalf("live sign-in did not park the proposal: %+v", out)
			}
			e4RequirePlanCounts(t, w.db, id, e4PlanCounts{1, 1, 1})
		})
	}
}

func TestJ1AuthenticatedPlannerDoesNotTreatPersonalTokenAsSignIn(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := j1UnassignedIssue(t, w)
	token := personalTokenOwnedBy(t, w.db, commandWitnessAlice, model.ScopePerson)
	input := goingRunInput{Words: "Assign " + issue + " to myself.", Line: agentwire.LineDo, Context: &goingContextInput{Issue: issue}}
	id := s7CreatedRun(t, agentRequest(t, w.handler, http.MethodPost, commandBarRuns, input, token))
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	claim := s7Claim(t, client, id, "j1-personal-token")
	if claim.ActingLogin != "" || len(claim.Context) != 0 {
		t.Fatal("a token grant must not receive the private sign-in context")
	}
	_, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindIssueCandidates, Tool: "dispatch_read",
		Arguments: commandJSON(t, map[string]string{"issue": issue}),
	})
	workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
	_, err = client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindPlan, Step: 1, ParkPlan: &agentwire.Budget{},
		Proposal: &agentwire.PlanProposal{Summary: "Assign issue", Changes: []agentwire.PlanChange{{
			Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": issue, "assignee": commandWitnessAlice}),
		}}},
	})
	workerTLSRequireCode(t, err, agentwire.CodeCallRefused)
	workerTLSRequireRefusalEnd(t, w.db, client, claim, agentwire.StateFailed, agentwire.CodeCallRefused)
	e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
	j1RequireUnassigned(t, w, issue)
}

func TestJ1AuthenticatedPlannerRefusesStoppedLease(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := j1UnassignedIssue(t, w)
	input := goingRunInput{Words: "Assign " + issue + " to myself.", Line: agentwire.LineDo}
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, ""))
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	claim := s7Claim(t, client, id, "j1-stopped-lease")
	read := agentwire.CallRequest{Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindIssueCandidates,
		Tool: "dispatch_read", Arguments: commandJSON(t, map[string]string{"issue": issue})}
	if answer, err := client.Call(t.Context(), read); err != nil || answer.Status != http.StatusOK || len(answer.Body) == 0 {
		t.Fatalf("live lease did not read the candidate: %+v, %v", answer, err)
	}
	stop := dispatchRequest(t, w.alice, http.MethodPut, commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "")
	requireCommandStatus(t, "stop the Do run", stop, http.StatusOK)
	_, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindPlan, Step: 1, ParkPlan: &agentwire.Budget{},
		Proposal: &agentwire.PlanProposal{Summary: "Assign issue", Changes: []agentwire.PlanChange{{
			Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": issue, "assignee": claim.ActingLogin}),
		}}},
	})
	workerTLSRequireCode(t, err, agentwire.CodeStaleLease)
	j1RequireUnassigned(t, w, issue)
	e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
}

func TestJ1AuthenticatedPlannerRequiresExplicitPolicy(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := j1UnassignedIssue(t, w)
	before := w.issues(t)
	judged := j1AssignmentDecider(t, w.server, issue)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	prose := goingtest.NewModel(t, goingtest.Reply{Text: "No policy is needed."})
	defer s7Start(t, client, prose)()
	who := dispatchRequest(t, w.alice, http.MethodGet, "/api/v1/whoami", nil, "")
	requireCommandStatus(t, "identify signed-in person", who, http.StatusOK)
	login := decodeBody[whoamiUser](t, who).Login
	input := goingRunInput{Words: "Assign " + issue + " to me.", Line: agentwire.LineDo}
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, ""))
	run := j1AwaitPlanOrEnd(t, w, id, login)
	if run.State != agentwire.StateFailed || deref(run.StopReason) != agent.ReasonNoPlanPolicy ||
		judged.Load() != 0 || len(prose.Requests()) != 0 {
		t.Fatalf("Do without confidence policy must fail before any model call: %+v", run)
	}
	e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
	j1RequireUnassigned(t, w, issue)
	w.unchanged(t, before)
}

func TestJ1AuthenticatedPlannerSplitRequiresAllChildren(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	parent := j1UnassignedIssue(t, w)
	const privateProject, privateTitle = "JHIDE", "Unshared ferry work"
	project := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": privateProject, "name": privateProject,
	}, "")
	requireCommandStatus(t, "create second project", project, http.StatusCreated)
	child := func(project, title string) string {
		t.Helper()
		res := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]string{
			"project": project, "title": title, "parent": parent,
		}, "")
		requireCommandStatus(t, "create child", res, http.StatusCreated)
		return decodeBody[struct{ Key string }](t, res).Key
	}
	publicChild := child(commandWitnessProject, "Ferry terminal")
	privateChild := child(privateProject, privateTitle)
	seedExec(t, w.db, "make the child's project private", `update projects set visibility='private' where key='JHIDE'`)
	before := w.issues(t)

	judged := j1SplitDecider(t, w.server, parent, publicChild, privateChild)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	words := `Split ` + parent + ` into two child issues titled "Server" and "Web" and move all its sub-issues under the appropriate new issue.`
	input := goingRunInput{Words: words, Line: agentwire.LineDo}
	loginOf := func(person http.Handler) string {
		t.Helper()
		res := dispatchRequest(t, person, http.MethodGet, "/api/v1/whoami", nil, "")
		requireCommandStatus(t, "identify signed-in person", res, http.StatusOK)
		return decodeBody[whoamiUser](t, res).Login
	}

	probeID := s7CreatedRun(t, dispatchRequest(t, w.bob, http.MethodPost, commandBarRuns, input, ""))
	probe := s7Claim(t, client, probeID, "j1-split-coverage")
	answer, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: probeID, LeaseToken: probe.LeaseToken, Kind: agentwire.KindIssueCandidates, Tool: "dispatch_read",
		Arguments: commandJSON(t, map[string]string{"ref": "dispatch://" + parent + "/children"}),
	})
	var evidence struct{ Children []map[string]any }
	if err != nil || answer.Status != http.StatusOK || answer.Cut || answer.CompleteChildren ||
		strings.Contains(string(answer.Body), privateChild) || strings.Contains(string(answer.Body), privateTitle) ||
		json.Unmarshal(answer.Body, &evidence) != nil || len(evidence.Children) != 1 ||
		!maps.Equal(evidence.Children[0], map[string]any{"key": publicChild, "title": "Ferry terminal", "status": "triage"}) {
		t.Fatalf("the leased read must omit the private child and not attest coverage: %+v, %v", answer, err)
	}
	people, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: probeID, LeaseToken: probe.LeaseToken, Kind: agentwire.KindPeopleCandidates,
		Arguments: commandJSON(t, map[string]any{"query": loginOf(w.alice), "limit": 50}),
	})
	var matches []directoryPerson
	if err != nil || people.Status != http.StatusOK || people.Cut || json.Unmarshal(people.Body, &matches) != nil ||
		len(matches) != 1 || matches[0].Email != loginOf(w.alice) {
		t.Fatalf("the leased directory read must return only the candidate: %+v, %v", people, err)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: probeID, LeaseToken: probe.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}

	defer s7StartWorker(t, client, agent.Config{PlanConfidence: .9})()
	bob := s7CreatedRun(t, dispatchRequest(t, w.bob, http.MethodPost, commandBarRuns, input, ""))
	refused := j1AwaitPlanOrEnd(t, w, bob, loginOf(w.bob))
	if refused.State != agentwire.StateFailed || deref(refused.StopReason) != agent.ReasonIncompleteChildren || judged.Load() != 2 {
		t.Fatalf("incomplete children must fail before target judgments: %+v, calls=%d", refused, judged.Load())
	}
	e4RequirePlanCounts(t, w.db, bob, e4PlanCounts{})
	alice := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, ""))
	waiting := j1AwaitPlanOrEnd(t, w, alice, loginOf(w.alice))
	if waiting.State != agentwire.StateWaiting || judged.Load() != 8 || waiting.Used.Calls != 6 {
		t.Fatalf("complete coverage must park the split: %+v, calls=%d", waiting, judged.Load())
	}
	res := dispatchRequest(t, w.alice, http.MethodGet, commandBarRuns+"/"+alice+"/plan", nil, "")
	requireCommandStatus(t, "read the waiting split", res, http.StatusOK)
	plan := decodeBody[goingplan.Plan](t, res)
	want := []map[string]string{
		{"project": commandWitnessProject, "parent": parent, "title": "Server"},
		{"project": commandWitnessProject, "parent": parent, "title": "Web"},
		{"issue": publicChild, "parent": "$0"},
		{"issue": privateChild, "parent": "$1"},
	}
	if plan.State != agentwire.StateWaiting || len(plan.Rows) != len(want) {
		t.Fatalf("split lost its review state or rows: %s", res.Body)
	}
	moveRows := make(map[string]bool, 2)
	for i, row := range plan.Rows {
		var args map[string]string
		if row.State != agentwire.StateWaiting || json.Unmarshal(row.Arguments, &args) != nil {
			t.Fatalf("invalid waiting row: %s", res.Body)
		}
		if i < 2 {
			if row.Tool != "dispatch_issue" || len(row.Needs) != 0 || !maps.Equal(args, want[i]) {
				t.Fatalf("invalid create row: %s", res.Body)
			}
			continue
		}
		key := args["issue"]
		expected, dependency := 2, 0
		if key == privateChild {
			expected, dependency = 3, 1
		}
		if moveRows[key] || row.Tool != "dispatch_issue_update" || !slices.Equal(row.Needs, []int{dependency}) || !maps.Equal(args, want[expected]) {
			t.Fatalf("invalid move row: %s", res.Body)
		}
		moveRows[key] = true
	}
	w.unchanged(t, before)
	var stillParent string
	if err := w.db.Pool.QueryRow(t.Context(), `select parent_key from issues where key=$1`, privateChild).Scan(&stillParent); err != nil || stillParent != parent {
		t.Fatalf("unapproved private child move: parent=%q, err=%v", stillParent, err)
	}
	path := commandBarRuns + "/" + alice
	requireCommandStatus(t, "approve the complete split", w.review(t, path, plan,
		commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true},
		commandTick{Row: 2, Tick: true}, commandTick{Row: 3, Tick: true}), http.StatusOK)
	if state := s7Wait(t, w.db, alice); state != agentwire.StateDone {
		t.Fatalf("private worker did not execute the approved split: %+v", workerTLSReadRun(t, w.db, alice))
	}
	var applied, signed int
	if err := w.db.Pool.QueryRow(t.Context(), `select
		(select count(*) from issues child join issues created on created.key = child.parent_key
			where created.parent_key = $1 and ((child.key=$2 and created.title='Server') or (child.key=$3 and created.title='Web'))),
		(select count(*) from going_plan_landings l join going_plans p using(run_id, plan)
			where l.run_id=$4 and l.effect is not null and p.approver_kind='sign_in')`,
		parent, publicChild, privateChild, alice).Scan(&applied, &signed); err != nil || applied != 2 || signed != 4 {
		t.Fatalf("wanted two moved children and four signed effects, got %d and %d: %v", applied, signed, err)
	}
	requireCommandStatus(t, "undo the split", reverseCommand(w.alice, path), http.StatusOK)
	var restored, closed int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*) filter (where key in ($2, $3)),
		count(*) filter (where title in ('Server', 'Web') and status='done')
		from issues where parent_key=$1`, parent, publicChild, privateChild).Scan(&restored, &closed); err != nil || restored != 2 || closed != 2 {
		t.Fatalf("Undo restored %d children and closed %d new issues: %v", restored, closed, err)
	}
}

func TestCommandWorkerSignedInAnswer(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	const title = "The ferry leaves from the east pier"
	issue := createTestIssue(t, w.alice, commandWitnessProject, title)
	before := w.issues(t)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, func(context.Context) (string, error) {
		return workerChatCanary, nil
	})
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	prose := goingtest.NewModel(t, goingtest.Reply{Text: title})
	defer s7Start(t, client, prose)()
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
		goingRunInput{Line: "ask", Words: "What is the title of " + issue + "?"}, ""))
	if state := s7Wait(t, w.db, id); state != agentwire.StateDone || !strings.Contains(s7Replies(t, w.db, id), title) {
		t.Fatalf("signed-in answer did not arrive: %+v", workerTLSReadRun(t, w.db, id))
	}
	requests := prose.Requests()
	if len(requests) != 1 || !strings.Contains(string(requests[0].Body), title) || len(requests[0].Tools) != 0 {
		t.Fatalf("model did not receive the live title from the authenticated read: %d requests", len(requests))
	}
	var released bool
	if err := w.db.Pool.QueryRow(t.Context(), `select exists (select from going_run_sources s join going_run_grants g using(run_id)
		where s.run_id=$1 and g.login=$2 and g.kind='sign_in' and s.path=$3)`, id, commandWitnessAlice, "/api/v2/issues/"+issue).Scan(&released); err != nil || !released {
		t.Fatalf("the server did not record the signed-in source: %v", err)
	}
	w.unchanged(t, before)
}

func TestCommandWorkerAnswersFromCurrentPage(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	const title = "Tide tables are at the customs office"
	issue := createTestIssue(t, w.alice, commandWitnessProject, title)
	listener, roots, file, _, _ := newWorkerTLSFixture(t, w.server, func(context.Context) (string, error) {
		return workerChatCanary, nil
	})
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, file, roots)
	prose := goingtest.NewModel(t, goingtest.Reply{Text: title})
	defer s7Start(t, client, prose)()
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
		goingRunInput{Line: "ask", Words: "What is the title of this issue?", Context: &goingContextInput{Issue: issue}}, ""))
	if state := s7Wait(t, w.db, id); state != agentwire.StateDone || !strings.Contains(s7Replies(t, w.db, id), title) {
		t.Fatalf("page question did not use its visible issue: %+v", workerTLSReadRun(t, w.db, id))
	}
	if calls := prose.Requests(); len(calls) != 1 || !strings.Contains(string(calls[0].Body), title) {
		t.Fatalf("worker did not send the current issue to the prose provider: %d requests", len(calls))
	}
	seedExec(t, w.db, "withdraw the issue", `update projects set visibility='private' where key=$1`, commandWitnessProject)
	hidden := s7CreatedRun(t, dispatchRequest(t, w.bob, http.MethodPost, commandBarRuns,
		goingRunInput{Line: "ask", Words: "What is the title of this issue?", Context: &goingContextInput{Issue: issue}}, ""))
	if state := s7Wait(t, w.db, hidden); state != agentwire.StateFailed || len(prose.Requests()) != 1 || s7Replies(t, w.db, hidden) != "" {
		t.Fatalf("an unreadable issue reached the model or the answer: %+v", workerTLSReadRun(t, w.db, hidden))
	}
}

func TestCommandHistoryUsesOwnerAndNewestTurn(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	queue := func(person http.Handler, words, continues string) string {
		return s7CreatedRun(t, dispatchRequest(t, person, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Continues: continues}, ""))
	}
	first := queue(w.alice, "First turn", "")
	stop := dispatchRequest(t, w.alice, http.MethodPut, commandBarRuns+"/"+first+"/state", map[string]string{"state": "stopped"}, "")
	requireCommandStatus(t, "end the first turn", stop, http.StatusOK)
	second := queue(w.alice, "Current turn", first)
	old := queue(w.alice, "Expired question", "")
	other := queue(w.bob, "Bob's question", "")
	s7Exec(t, w.db, `update going_runs set created_at=now()-interval '8 days' where id in ($1,$2)`, first, old)
	read := func(person http.Handler, query string, total int, want ...string) {
		t.Helper()
		res := dispatchRequest(t, person, http.MethodGet, commandBarRuns+query, nil, "")
		requireCommandStatus(t, "read server history", res, http.StatusOK)
		page := decodeBody[struct {
			Items []struct{ ID, Conversation string }
			Total int
		}](t, res)
		var got []string
		for _, item := range page.Items {
			got = append(got, item.ID)
			if item.ID == second && item.Conversation != first {
				t.Fatal("the follow-up lost its original conversation")
			}
		}
		if !slices.Equal(got, want) || page.Total != total || strings.Contains(res.Body.String(), "Expired question") {
			t.Fatalf("history returned wrong owner, lifetime or page: %s", res.Body)
		}
	}
	read(w.bob, "", 1, other)
	read(w.alice, "", 2, second, first)
	read(w.alice, "?limit=1&offset=1", 2, first)
	read(w.alice, "?limit=1&offset=2", 2)
	s7Exec(t, w.db, `update going_runs set created_at=now()-interval '8 days' where id=$1`, second)
	read(w.alice, "", 0)
}

func TestSignedInWorkerRevisesSpec(t *testing.T) {
	t.Parallel()
	const structuralAfter = "Harbour access.\n\nNorth gate opens at nine.\n\nKeep the tide notice here.\n\nBring a printed tide table.\n\nBoard at pier three.\n"
	for _, name := range []string{"suggest", "direct", "structural", "structural_later", "structural_suggestion", "structural_revision", "suggest_and_message", "message_omitted"} {
		structural := strings.HasPrefix(name, "structural")
		revising := name == "structural_revision"
		direct := name == "direct" || structural && name != "structural_suggestion" && !revising
		message := name == "suggest_and_message" || name == "message_omitted" || revising
		const body = "Please review the proposed ferry schedule."
		words := commandDocumentWords
		if message {
			words += ` Send the issue's agent a BTW: "` + body + `"`
		}
		after, diffText := commandDocumentAfter, "See the current ferry map."
		if structural {
			words = "Change the north gate opening time to nine, remove the obsolete ferry map paragraph, and add separate notices about bringing a printed tide table and boarding at pier three."
			after, diffText = structuralAfter, "+Board at pier three."
		}
		if direct {
			words = "Edit the spec directly. " + words
		}
		t.Run(name, func(t *testing.T) {
			w := newCommandWitness(t)
			f := seedCommandDocument(t, w)
			if message {
				s7Exec(t, w.db, `update issues set claimed_by='{"kind":"session","id":"ses_ferry"}', claimed_at=now() where key=$1`, f.issue)
			}
			requireMessages := func(want int) {
				t.Helper()
				var total, sent int
				if err := w.db.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where body=$2 and target='session:ses_ferry')
					from messages where issue_key=$1`, f.issue, body).Scan(&total, &sent); err != nil || total != want || sent != want {
					t.Fatalf("want %d reviewed messages on the original issue; got %d in total, %d matching: %v", want, total, sent, err)
				}
			}
			before := f.document(t)
			j1Decider(t, w.server, func(question string, q agentloop.Question) (agentloop.Decision, bool) {
				if q.Type == "choice" && question == "target:"+f.issue {
					return agentloop.Decision{Type: "choice", Choice: f.issue, Confidence: .99,
						Probabilities: map[string]float64{f.issue: .99, "no-match": .01}}, true
				}
				if q.Type == "choice" && question == "delivery" && message {
					return agentloop.Decision{Type: "choice", Choice: "btw", Confidence: .99,
						Probabilities: map[string]float64{"btw": .99, "aside": .005, "steer": .005}}, true
				}
				p := .99
				switch question {
				case "kind:message":
					if !message {
						p = .01
					}
				case "kind:issue":
					p = .01
				case "operation:dispatch_doc_edit":
					if !direct {
						p = .01
					}
				case "kind:document", "scope:named", "complete":
				default:
					return agentloop.Decision{}, false
				}
				return agentloop.Decision{Type: "noul", Noul: &p}, true
			})
			prose := goingtest.NewModel(t, goingtest.Reply{Text: after}, goingtest.Reply{Text: commandDocumentRationale}, goingtest.Reply{Text: body})
			listener, roots, file, _, _ := newWorkerTLSFixture(t, w.server, func(context.Context) (string, error) {
				return workerChatCanary, nil
			})
			client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, file, roots)
			defer s7StartWorker(t, client, agent.Config{PlanConfidence: .9,
				Model: agentloop.Model{ID: "spec-draft", Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: prose.URL}}})()
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
				goingRunInput{Line: agentwire.LineDo, Words: words, Context: &goingContextInput{Issue: f.issue}}, ""))
			run := j1AwaitPlanOrEnd(t, w, id, commandWitnessAlice)
			if run.State != agentwire.StateWaiting {
				t.Fatalf("signed-in spec change did not reach review: %+v", workerTLSReadRun(t, w.db, id))
			}
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			wantRows, wantCalls := 1, 2
			if message {
				wantRows, wantCalls = 2, 3
			}
			if len(plan.Rows) != wantRows || plan.Rows[0].Item != f.artifact || !strings.Contains(string(plan.Rows[0].After), diffText) {
				t.Fatalf("the signed-in review did not include the live spec and its diff: %+v", plan)
			}
			if req := prose.Requests(); len(req) != wantCalls || !strings.Contains(string(req[0].Body), "Keep the tide notice here.") || len(req[0].Tools) != 0 {
				t.Fatalf("expected the guarded document in the prose request and no tools, got %d requests", len(req))
			}
			f.requireDocument(t, "before approval", before)
			if structural && direct {
				token := readDocumentPrecondition(t, w.alice, f.artifact).Token
				var args editArtifactInput
				if err := json.Unmarshal(plan.Rows[0].Arguments, &args); err != nil ||
					plan.Rows[0].Tool != commandDocumentEditTool || args.Precondition == nil || args.Precondition.Document != token {
					t.Fatalf("expected an explicit edit guarded by the reviewed document token: %+v (%v)", plan.Rows[0], err)
				}
			}
			f.requireSuggestions(t, 0, 0)
			ticks := []commandTick{{Row: 0, Tick: true}}
			wantMessages := 0
			if message {
				row := plan.Rows[1]
				if row.Tool != "dispatch_message" || !slices.Equal(row.Needs, []int{0}) ||
					!strings.Contains(string(row.After), body) || !strings.Contains(string(row.After), "session:ses_ferry") || !strings.Contains(string(row.After), "btw") {
					t.Fatalf("review did not bind the text, recipient, delivery and dependency: %+v", row)
				}
				requireMessages(0)
				if name == "suggest_and_message" {
					ticks = append(ticks, commandTick{Row: 1, Tick: true})
					wantMessages = 1
				}
			}
			var revisedText string
			if revising {
				var proposal struct {
					ReplaceWith string `json:"replace_with"`
				}
				if err := json.Unmarshal(plan.Rows[0].Arguments, &proposal); err != nil ||
					!strings.Contains(proposal.ReplaceWith, "Board at pier three.") {
					t.Fatalf("waiting plan did not expose the proposed wording: %s (%v)", plan.Rows[0].Arguments, err)
				}
				revisedText = strings.Replace(proposal.ReplaceWith, "Board at pier three.", "Board at pier four.", 1)
				previous := plan
				request := map[string]any{
					"plan": previous.Number, "version": previous.Version, "row": 0,
					"replace_with": revisedText,
				}
				requireCommandStatus(t, "another signed-in person cannot revise the draft",
					dispatchRequest(t, w.bob, http.MethodPost, path+"/plan-revisions", request, ""), http.StatusNotFound)
				request["row"] = 1
				requireCommandStatus(t, "a document revision cannot alter the message row",
					dispatchRequest(t, w.alice, http.MethodPost, path+"/plan-revisions", request, ""), http.StatusBadRequest)
				request["row"] = 0
				res := dispatchRequest(t, w.alice, http.MethodPost, path+"/plan-revisions", request, "")
				requireCommandStatus(t, "save a revised waiting draft", res, http.StatusCreated)
				plan = w.readPlan(t, path)
				if plan.State != "waiting" || plan.Version == previous.Version || len(plan.Rows) != 2 ||
					!strings.Contains(string(plan.Rows[0].After), "+Board at pier four.") ||
					strings.Contains(string(plan.Rows[0].After), "+Board at pier three.") ||
					!goingplan.SameValue(plan.Rows[1].Arguments, previous.Rows[1].Arguments) ||
					!slices.Equal(plan.Rows[1].Needs, []int{0}) {
					t.Fatalf("the revised proposal changed the wrong rows or diff: %+v", plan)
				}
				requireCommandStatus(t, "refuse approval of the predecessor", w.review(t, path, previous, ticks...), http.StatusConflict)
				requireCommandStatus(t, "refuse a second revision of the predecessor",
					dispatchRequest(t, w.alice, http.MethodPost, path+"/plan-revisions", request, ""), http.StatusConflict)
				f.requireDocument(t, "after revision and stale approval", before)
				f.requireSuggestions(t, 0, 0)
				requireMessages(0)
			}
			requireCommandStatus(t, "approve the displayed revision", w.review(t, path, plan, ticks...), http.StatusOK)
			if state := s7Wait(t, w.db, id); state != agentwire.StateDone {
				t.Fatalf("signed-in worker did not complete the approved change: %+v", workerTLSReadRun(t, w.db, id))
			}
			if direct {
				f.requireDocument(t, "after explicit direct edit", commandDocumentState{after, 2, 2})
				f.requireSuggestions(t, 0, 0)
				if structural {
					blocks := readDocumentPreconditionBlocks(t, w.alice, f.artifact)
					if len(blocks) != 5 || blocks[0] != f.blocks[0] || blocks[1].ID != f.blocks[1].ID || blocks[2] != f.blocks[3] {
						t.Fatalf("rewrite should keep the opening, gate and tide block IDs and leave the opening and tide block tokens unchanged: %+v", blocks)
					}
					want := commandDocumentState{commandDocumentBefore, 3, 3}
					later := name == "structural_later"
					if later {
						res := dispatchRequest(t, w.bob, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/edits", map[string]any{
							"ops":     []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Bob's harbour notice."}},
							"summary": "Update the opening paragraph",
						}, "")
						requireCommandStatus(t, "edit a different block as Bob", res, http.StatusOK)
						want.markdown = strings.Replace(after, "Harbour access.", "Bob's harbour notice.", 1)
					}
					res := reverseCommand(w.alice, path)
					requireCommandStatus(t, "undo the structural edit", res, http.StatusOK)
					undo := decodeBody[goingplan.Undo](t, res)
					if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) != 1 {
						t.Fatalf("expected one document reversal result: %s", res.Body)
					}
					field := undo.Lines[0].Fields[0]
					if field.Field != "document" || field.OK == later || later && (field.By == nil || field.By.ID != commandWitnessBob) {
						t.Fatalf("Undo did not report the document outcome or its later writer: %+v", field)
					}
					f.requireDocument(t, "after undo", want)
				}
				return
			}
			f.requireDocument(t, "suggestion has not been accepted", before)
			f.requireSuggestions(t, 1, 1)
			if revising {
				var actual string
				if err := w.db.Pool.QueryRow(t.Context(), `select suggestion->>'replace_with' from comments
					where anchor->>'artifact_id' = $1 and suggestion is not null`, f.artifact).Scan(&actual); err != nil || actual != revisedText {
					t.Fatalf("stored suggestion wording = %q, want %q (%v)", actual, revisedText, err)
				}
			}
			requireMessages(wantMessages)
			undo := reverseCommand(w.alice, path)
			requireCommandStatus(t, "undo the suggestion", undo, http.StatusOK)
			if wantMessages != 0 && !strings.Contains(undo.Body.String(), "sent, not undone") {
				t.Fatalf("Undo did not account for the sent message: %s", undo.Body)
			}
			requireMessages(wantMessages)
			f.requireSuggestions(t, 1, 0)
			f.requireDocument(t, "after undo", before)
		})
	}
}

func j1UnassignedIssue(t *testing.T, w commandWitness) string {
	t.Helper()
	project := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": commandWitnessProject, "name": commandWitnessProject,
	}, "")
	requireCommandStatus(t, "create project", project, http.StatusCreated)
	created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": commandWitnessProject, "title": "Ferry timetable", "unassigned": true,
	}, "")
	requireCommandStatus(t, "create unassigned issue", created, http.StatusCreated)
	issue := decodeBody[struct{ Key string }](t, created).Key
	j1RequireUnassigned(t, w, issue)
	return issue
}

func j1RequireUnassigned(t *testing.T, w commandWitness, issue string) {
	t.Helper()
	var assignee *string
	if err := w.db.Pool.QueryRow(t.Context(), `select assignee from issues where key = $1`, issue).Scan(&assignee); err != nil {
		t.Fatal(err)
	}
	if assignee != nil {
		t.Fatalf("issue %s is already assigned to %q without approval", issue, *assignee)
	}
}

func j1AwaitPlanOrEnd(t *testing.T, w commandWitness, id, login string) goingrun.Run {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		run, err := goingrun.Read(ctx, w.db.Pool, id, login)
		if err != nil {
			t.Fatal(err)
		}
		if run.State == agentwire.StateWaiting || goingrun.Ended(run.State) {
			return run
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("Do run never parked a plan or ended; last state %q", run.State)
		}
	}
}

func TestSignedCommandChangesClaimsAndBlockers(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"claim", "release", "block", "unblock"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			parent := j1UnassignedIssue(t, w)
			target := w.newChild(t, "Dock the ferry", parent)
			blocker := w.newChild(t, "Check the soundings", parent)
			words := operation + " " + target
			if operation == "release" {
				s7Exec(t, w.db, `update issues set claimed_by=jsonb_build_object('kind','user','id',$2::text), claimed_at=now() where key=$1`, target, commandWitnessAlice)
			}
			if operation == "block" || operation == "unblock" {
				words += " with " + blocker
			}
			if operation == "unblock" {
				s7Exec(t, w.db, `insert into issue_links (issue_key,kind,target_key) values ($1,'blocked_by',$2)`, target, blocker)
			}
			read := func() bool {
				t.Helper()
				var claimed, blocked bool
				if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(claimed_by->>'id'=$2,false), exists(
					select from issue_links where issue_key=$1 and kind='blocked_by' and target_key=$3)
					from issues where key=$1`, target, commandWitnessAlice, blocker).Scan(&claimed, &blocked); err != nil {
					t.Fatal(err)
				}
				if operation == "claim" || operation == "release" {
					return claimed
				}
				return blocked
			}
			before := read()
			j1Decider(t, w.server, func(name string, q agentloop.Question) (agentloop.Decision, bool) {
				if q.Type == "noul" {
					p := 0.0
					if name == "kind:issue" || name == "complete" {
						p = 1
					}
					return agentloop.Decision{Type: "noul", Noul: &p}, true
				}
				pick := operation
				if name == "changed_issue" {
					pick = target
				}
				var options map[string]string
				if err := json.Unmarshal(q.Criteria, &options); err != nil {
					t.Error(err)
				}
				probs := make(map[string]float64)
				for key := range options {
					probs[key] = 0
				}
				probs[pick] = 1
				return agentloop.Decision{Type: "choice", Choice: pick, Probabilities: probs, Confidence: 1}, true
			})
			client := workerTLSClientFor(t, w.server)
			defer s7StartWorker(t, client, agent.Config{PlanConfidence: .9})()
			id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Line: "do"}, ""))
			run := j1AwaitPlanOrEnd(t, w, id, commandWitnessAlice)
			if run.State != "waiting" || read() != before {
				t.Fatalf("%s did not wait for review: %+v", operation, workerTLSReadRun(t, w.db, id))
			}
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			requireCommandStatus(t, "approve the displayed action", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			if s7Wait(t, w.db, id) != "done" || read() == before {
				var evidence string
				if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(l))::text,'[]')
					from going_plan_landings l where run_id=$1`, id).Scan(&evidence); err != nil {
					t.Fatal(err)
				}
				t.Fatalf("approved %s did not reach its target: %+v; landed %s", operation, workerTLSReadRun(t, w.db, id), evidence)
			}
			requireCommandStatus(t, "undo the reviewed change", reverseCommand(w.alice, path), http.StatusOK)
			if read() != before {
				t.Fatalf("Undo did not reverse %s", operation)
			}
		})
	}
}

func j1AssignmentDecider(t *testing.T, served *server, issue string) *atomic.Int32 {
	t.Helper()
	return j1Decider(t, served, func(name string, q agentloop.Question) (agentloop.Decision, bool) {
		switch {
		case q.Type == "choice" && name == "target:"+issue:
			return agentloop.Decision{Type: "choice", Choice: issue, Confidence: .99,
				Probabilities: map[string]float64{issue: .99, "no-match": .01}}, true
		case q.Type == "noul":
			probability := 0.0
			switch name {
			case "kind:issue", "operation:dispatch_issue_update:assignee", "scope:named", "complete":
				probability = .99
			case "kind:document", "kind:message", "operation:dispatch_issue", "operation:dispatch_issue_update", "operation:dispatch_issue_update:status", "operation:dispatch_issue_update:priority":
			default:
				return agentloop.Decision{}, false
			}
			return agentloop.Decision{Type: "noul", Noul: &probability}, true
		default:
			t.Errorf("the model must not choose a login: unexpected question %q of type %q", name, q.Type)
			return agentloop.Decision{}, false
		}
	})
}

func j1SplitDecider(t *testing.T, served *server, parent, publicChild, privateChild string) *atomic.Int32 {
	t.Helper()
	return j1Decider(t, served, func(name string, q agentloop.Question) (agentloop.Decision, bool) {
		switch q.Type {
		case "noul":
			probability := 0.0
			switch name {
			case "kind:issue", "operation:dispatch_issue", "operation:dispatch_issue_update",
				"target:" + publicChild, "target:" + privateChild, "complete":
				probability = .99
			case "kind:document", "kind:message", "operation:dispatch_issue_update:assignee", "operation:dispatch_issue_update:priority", "operation:dispatch_issue_update:status":
			default:
				return agentloop.Decision{}, false
			}
			return agentloop.Decision{Type: "noul", Noul: &probability}, true
		case "choice":
			var selected string
			switch name {
			case "target:parent", "parent:server", "parent:web":
				selected = parent
			case "project:server", "project:web":
				selected = commandWitnessProject
			case "placement:" + publicChild:
				selected = "server"
			case "placement:" + privateChild:
				selected = "web"
			default:
				return agentloop.Decision{}, false
			}
			var criteria map[string]string
			if json.Unmarshal(q.Criteria, &criteria) != nil || criteria[selected] == "" || len(criteria) < 2 {
				return agentloop.Decision{}, false
			}
			probabilities := make(map[string]float64, len(criteria))
			for key := range criteria {
				probabilities[key] = .01 / float64(len(criteria)-1)
			}
			probabilities[selected] = .99
			return agentloop.Decision{Type: "choice", Choice: selected, Confidence: .99, Probabilities: probabilities}, true
		}
		return agentloop.Decision{}, false
	})
}

func j1Decider(t *testing.T, served *server, decide func(string, agentloop.Question) (agentloop.Decision, bool)) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("read typed questions: %v", err)
			http.Error(w, "invalid decision input", http.StatusBadRequest)
			return
		}
		answers := make(map[string]agentloop.Decision, len(request.Questions))
		for name, q := range request.Questions {
			answer, ok := decide(name, q)
			if !ok {
				t.Errorf("unexpected typed judgment %q of type %q", name, q.Type)
				http.Error(w, "unexpected judgment", http.StatusBadRequest)
				return
			}
			answers[name] = answer
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "typed-test", "answers": answers,
			"usage": map[string]int{"input_tokens": 12, "output_tokens": 3}}); err != nil {
			t.Errorf("write typed judgments: %v", err)
		}
	}))
	testcleanup.Add(t, endpoint.Close)
	served.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "typed-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: endpoint.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
	}}}
	return &calls
}
