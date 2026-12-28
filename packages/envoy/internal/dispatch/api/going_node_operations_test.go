package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func TestGoingCatalogueUsesNodeAndDomainOperations(t *testing.T) {
	t.Parallel()
	t.Run("record and deliver an answer", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Harbour preparations")
		const question = "Which tide should the crew use?"
		const words = "We will depart on the evening tide."
		const asker = "session-harbour-asker"
		ask := openAskAs(t, w.handler, issue.Key, asker, question)
		read := func() model.Ask {
			t.Helper()
			res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/asks/"+ask, nil, "")
			requireCommandStatus(t, "read the actual ask", res, http.StatusOK)
			return decodeBody[model.Ask](t, res)
		}
		requireReadOnlyGoingDomain(t, w, "/api/v2/asks/"+ask, http.MethodPut, "/api/v2/asks/"+ask+"/state",
			map[string]any{"state": "answered", "text": words, "expected_edited_at": nil})
		path, client := planSignedDomainChange(t, w, "Answer the ask on "+issue.Key+" with "+words, "ask", ask)
		plan := w.readPlan(t, path)
		if row := plan.Rows[0]; row.Item != ask || !strings.Contains(string(row.Before), question) || !strings.Contains(string(row.After), words) {
			t.Fatalf("the plan did not display the question and its proposed answer: %+v", row)
		}
		if got := read(); got.Answer != nil || got.State != "open" {
			t.Fatalf("the ask changed before approval: %+v", got)
		}
		requireCommandStatus(t, "approve the answer", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		replayGoingDomainLanding(t, client, plan.Run, http.StatusOK)
		got := read()
		if got.State != "answered" || got.Answer == nil || got.Answer.Text == nil || *got.Answer.Text != words || got.Answer.User != commandWitnessAlice {
			t.Fatalf("stored answer = %+v, state = %q", got.Answer, got.State)
		}
		requireTheAnswerOnTheNode(t, w.db, "command answer", ask, "ask.answered")
		actor := latestAskEventActor(t, w.db, ask, "ask.answered")
		if actor.Kind != "user" || actor.ID != commandWitnessAlice || actor.Act == nil || actor.Act.Agent != model.ActAgentCommandBar {
			t.Fatalf("answer event actor = %+v, act = %+v", actor, actor.Act)
		}
		requireGoingDomainDestination(t, w, "ask.answered", "id", ask, asker)
		requireGoingDomainUndo(t, w, path, "answer", "answer recorded, not undone")
		if again := read(); again.Answer == nil || !again.Answer.At.Equal(got.Answer.At) {
			t.Fatalf("Undo rewrote the answer: %+v", again.Answer)
		}
	})

	t.Run("record a review at the displayed version", func(t *testing.T) {
		t.Parallel()
		f := seedCommandDocument(t, newCommandWitness(t))
		const reason = "Show the route to the accessible gangway."
		const requester = "session-harbour-review"
		request := sessionRequest(t, f.handler, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/approval-requests",
			map[string]any{"actor": model.Actor{Kind: "session", ID: requester}})
		requireCommandStatus(t, "open the ordinary approval request", request, http.StatusCreated)
		requested := decodeBody[struct{ Ask model.Ask }](t, request).Ask
		if requested.ID == "" || requested.State != "open" {
			t.Fatalf("approval request did not open: %s", request.Body)
		}
		read := func() []model.ArtifactReview {
			t.Helper()
			res := dispatchRequest(t, f.alice, http.MethodGet, "/api/v1/artifacts/"+f.artifact+"/reviews", nil, "")
			requireCommandStatus(t, "read the real review history", res, http.StatusOK)
			return decodeBody[[]model.ArtifactReview](t, res)
		}
		requireReadOnlyGoingDomain(t, f.commandWitness, "/api/v2/artifacts/"+f.artifact, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/reviews",
			map[string]any{"version": f.document(t).version, "state": "changes_requested", "reason": reason})
		path, client := planSignedDomainChange(t, f.commandWitness, "Request changes on the spec of "+f.issue+" with "+reason, "review", "changes_requested")
		plan := f.readPlan(t, path)
		if row := plan.Rows[0]; row.Item != f.artifact || !strings.Contains(string(row.After), reason) {
			t.Fatalf("the plan did not show the actual document and review reason: %+v", row)
		}
		if got := read(); len(got) != 0 {
			t.Fatalf("review recorded before approval: %+v", got)
		}
		requireCommandStatus(t, "approve the displayed review", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		replayGoingDomainLanding(t, client, plan.Run, http.StatusCreated)
		got := read()
		if len(got) != 1 || got[0].Version != f.document(t).version || got[0].State != "changes_requested" || got[0].Reason == nil || *got[0].Reason != reason ||
			got[0].Actor.Kind != "user" || got[0].Actor.ID != commandWitnessAlice || got[0].Actor.Act == nil || got[0].Actor.Act.Agent != model.ActAgentCommandBar ||
			got[0].AskID == nil || *got[0].AskID != requested.ID {
			t.Fatalf("want one signed-in review of the settled version, got %+v", got)
		}
		requireGoingDomainDestination(t, f.commandWitness, "ask.answered", "id", requested.ID, requester)
		requireGoingDomainUndo(t, f.commandWitness, path, "review", "review recorded, not undone")
		if again := read(); len(again) != 1 || again[0].ID != got[0].ID {
			t.Fatalf("Undo rewrote the review history: %+v", again)
		}
	})
}

func requireGoingDomainUndo(t *testing.T, w commandWitness, path, field, message string) {
	t.Helper()
	res := reverseCommand(w.alice, path)
	requireCommandStatus(t, "read the irreversible effect", res, http.StatusOK)
	result := decodeBody[goingplan.Undo](t, res)
	if len(result.Lines) != 1 || len(result.Lines[0].Fields) != 1 {
		t.Fatalf("want one recorded effect, got %+v", result)
	}
	if got := result.Lines[0].Fields[0]; got.Field != field || got.OK || got.Message != message {
		t.Fatalf("Undo report = %+v", got)
	}
}

func planSignedDomainChange(t *testing.T, w commandWitness, words, selector, choice string) (string, agentwire.Client) {
	t.Helper()
	judged := j1Decider(t, w.server, func(name string, q agentloop.Question) (agentloop.Decision, bool) {
		if name == "complete" && q.Type == "noul" {
			return agentloop.Decision{Type: "noul", Noul: new(1.0)}, true
		}
		if name != selector || q.Type != "choice" {
			return agentloop.Decision{}, false
		}
		var offered map[string]string
		if err := json.Unmarshal(q.Criteria, &offered); err != nil || offered[choice] == "" || offered["no-match"] == "" {
			t.Errorf("the typed provider was not offered its real target or an explicit refusal: %s, %v", q.Criteria, err)
			return agentloop.Decision{}, false
		}
		probabilities := make(map[string]float64, len(offered))
		for key := range offered {
			probabilities[key] = 0
		}
		probabilities[choice] = 1
		return agentloop.Decision{Type: "choice", Choice: choice, Probabilities: probabilities, Confidence: 1}, true
	})
	client := workerTLSClientFor(t, w.server)
	stop := s7StartWorker(t, client, agent.Config{PlanConfidence: .9})
	defer stop()
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns,
		goingRunInput{Words: words, Line: agentwire.LineDo}, ""))
	run := j1AwaitPlanOrEnd(t, w, id, commandWitnessAlice)
	if run.State != agentwire.StateWaiting || judged.Load() == 0 {
		t.Fatalf("expected a waiting signed-in plan and a real typed judgment, got state %s, reason %v", run.State, deref(run.StopReason))
	}
	return commandBarRuns + "/" + id, client
}

func requireGoingDomainDestination(t *testing.T, w commandWitness, kind, key, item, session string) {
	t.Helper()
	var id int64
	var count int
	var notify bool
	err := w.db.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0), count(*), coalesce(bool_and(notify), false)
		from events where type = $1 and payload->>$2 = $3`, kind, key, item).Scan(&id, &count, &notify)
	if err != nil || count != 1 || !notify {
		t.Fatalf("want one notifying %s for %s, got %d, notify %t, %v", kind, item, count, notify, err)
	}
	destinations, err := outbox.SelectWriteDestinations(t.Context(), outbox.Deps{Store: w.db}, []int64{id})
	if err != nil || len(destinations) != 1 || !slices.ContainsFunc(destinations[0].Items, func(item model.WriteRecipient) bool {
		return item.Kind == "session" && item.ID == session && item.State == "routed"
	}) {
		t.Fatalf("%s did not route to its actual asker %q: %+v, %v", kind, session, destinations, err)
	}
}

func requireReadOnlyGoingDomain(t *testing.T, w commandWitness, readPath, method, writePath string, body any) {
	t.Helper()
	token := mintPersonalToken(t, w.bob, "", "records only", []string{"read", "person"})
	requireCommandStatus(t, "ordinary read of the same target as a reader", agentRequest(t, w.handler, http.MethodGet, readPath, nil, token.Token), http.StatusOK)
	requireCommandStatus(t, "the original route refuses the read-only credential", agentRequest(t, w.handler, method, writePath, body, token.Token), http.StatusForbidden)
	run := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Make the same change", Line: agentwire.LineDo}, token.Token)
	requireCommandStatus(t, "the reader cannot start a command that applies it", run, http.StatusForbidden)
}

func TestGoingDomainWritesRefuseStaleApprovedInputs(t *testing.T) {
	t.Parallel()
	t.Run("ask wording", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry access")
		const asker = "session-harbour-asker"
		ask := openAskAs(t, w.handler, issue.Key, asker, "Which pier should we use?")
		path, client := w.propose(t, "Answer about the pier", agentwire.PlanChange{
			Tool: "dispatch_answer", Arguments: commandJSON(t, map[string]string{
				"ask": ask, "text": "The south pier.", "edited_at": "null",
			}),
		})
		plan := w.readPlan(t, path)
		requireCommandStatus(t, "approve the answer to the original question", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		const question = "Which pier has the step-free gangway?"
		edited := sessionRequest(t, w.handler, http.MethodPatch, "/api/v2/asks/"+ask,
			map[string]any{"question": question, "actor": model.Actor{Kind: "session", ID: asker}})
		requireCommandStatus(t, "reword the question before the worker writes", edited, http.StatusOK)
		requireStaleGoingDomain(t, w, client, plan.Run)
		res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/asks/"+ask, nil, "")
		requireCommandStatus(t, "read the question after denial", res, http.StatusOK)
		if got := decodeBody[model.Ask](t, res); got.Question != question || got.Answer != nil || got.State != "open" {
			t.Fatalf("stale approval changed the ask: %s", res.Body)
		}
		var events int
		if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'ask.answered' and payload->>'id' = $1`, ask).Scan(&events); err != nil || events != 0 {
			t.Fatalf("stale approval created %d answer events, %v", events, err)
		}
	})
	t.Run("settled document version", func(t *testing.T) {
		t.Parallel()
		f := seedCommandDocument(t, newCommandWitness(t))
		path, client := f.propose(t, "Approve the spec as read", agentwire.PlanChange{
			Tool: "dispatch_review", Arguments: commandJSON(t, map[string]any{
				"issue": f.issue, "version": f.document(t).version, "verdict": "approved",
			}),
		})
		plan := f.readPlan(t, path)
		requireCommandStatus(t, "approve the original version", f.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		edited := dispatchRequest(t, f.bob, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": "Harbour access.", "with": "Updated harbour access."}},
			"summary": "Keep the later person's edit",
		}, "")
		requireCommandStatus(t, "the ordinary editor settled another version", edited, http.StatusOK)
		if f.document(t).version <= 1 {
			t.Fatal("the editing control did not advance the document version")
		}
		requireStaleGoingDomain(t, f.commandWitness, client, plan.Run)
		res := dispatchRequest(t, f.alice, http.MethodGet, "/api/v1/artifacts/"+f.artifact+"/reviews", nil, "")
		requireCommandStatus(t, "read the review history after refusal", res, http.StatusOK)
		if got := decodeBody[[]model.ArtifactReview](t, res); len(got) != 0 {
			t.Fatalf("stale approval produced a review: %s", res.Body)
		}
		var events int
		if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'artifact.approved' and payload->>'artifact_id' = $1`, f.artifact).Scan(&events); err != nil || events != 0 {
			t.Fatalf("stale approval created %d review events, %v", events, err)
		}
	})
}

func requireStaleGoingDomain(t *testing.T, w commandWitness, client agentwire.Client, id string) {
	t.Helper()
	run, step := claimCommandRows(t, client, id, []int{0})
	row := run.Rows[0]
	_, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindRoute,
		Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
	})
	requireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	landings, err := goingplan.Landings(t.Context(), w.db.Pool, id)
	if err != nil || len(landings) != 0 {
		t.Fatalf("a stale row has a committed landing: %+v, %v", landings, err)
	}
}

func TestGoingPersonRouteInventory(t *testing.T) {
	t.Parallel()
	s := &server{}
	routes := s.routes()
	if len(routes) == 0 {
		t.Fatal("no registered routes were enumerated")
	}
	type routeKey struct{ method, path string }
	typed := make(map[routeKey][]string)
	for _, tool := range goingtools.Writes() {
		for _, route := range tool.Routes {
			key := routeKey{route.Method, route.Pattern}
			typed[key] = append(typed[key], tool.Spec.Name)
		}
	}
	wanted := map[routeKey]string{
		{http.MethodPut, "/api/v2/asks/{id}/state"}:      "dispatch_answer",
		{http.MethodPost, "/api/v2/artifacts/{id}/reviews"}: "dispatch_review",
	}
	catalogue := goingtools.WritesV2()
	for _, route := range routes {
		key := routeKey{route.Method, route.Pattern}
		var legacy []string
		for tool, bindings := range catalogue {
			for _, binding := range bindings {
				if binding.Method == key.method && binding.Pattern == key.path {
					legacy = append(legacy, tool)
				}
			}
		}
		slices.Sort(legacy)
		t.Logf("%s\t%s\t%s\twrite=%v\trequest=%v\tworker-read-mount=%t", key.method, key.path, route.Caller.Kind, typed[key], legacy,
			key.method == http.MethodGet && goingAgentReadRoute(key.path))
		if name, ok := wanted[key]; ok {
			if !slices.Contains(typed[key], name) || !goingWriteRoute(key.method, key.path) {
				t.Errorf("%s %s cannot run the required typed operation %s", key.method, key.path, name)
			}
			delete(wanted, key)
		}
	}
	for route, name := range wanted {
		t.Errorf("required signed-in operation %s has no live %s %s route", name, route.method, route.path)
	}
}

func replayGoingDomainLanding(t *testing.T, client agentwire.Client, id string, status int) {
	t.Helper()
	run, nextStep := recordCommandRows(t, client, id, []int{0})
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: id, LeaseToken: run.LeaseToken, Step: nextStep - 1, Call: 1, Kind: agentwire.KindRoute,
		Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
	})
	if err != nil || answer.Status != status {
		t.Fatalf("replay the already committed row: HTTP %d, %v", answer.Status, err)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}
