package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agent/agenttest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startAttributionTurn starts alice's turn of words through POST /api/v1/going/runs, following
// continues where it names a turn, and answers the turn as the route wrote it.
func startAttributionTurn(t *testing.T, rig goingAgentRig, words, continues string) goingRun {
	t.Helper()
	body := map[string]any{"words": words, "level": "standard", "mode": "ask"}
	if continues != "" {
		body["continues"] = continues
	}
	response := dispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/going/runs", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("start the turn: %d %s", response.Code, response.Body.String())
	}
	return decodeBody[goingRun](t, response)
}

// requireAttributionEdge fails unless login's read of ref's references holds one changed_by_run
// edge to run's interaction where want, and none where not. The read holds none of words.
func requireAttributionEdge(t *testing.T, handler http.Handler, ref, run, login, words string, want bool) {
	t.Helper()
	response := referencesAt(t, handler, "from", ref, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's references of %s: %d %s", login, ref, response.Code, response.Body.String())
	}
	if words != "" && strings.Contains(response.Body.String(), words) {
		t.Fatalf("%s's references of %s show the turn's words: %s", login, ref, response.Body.String())
	}
	edges := decodeBody[model.GraphReferences](t, response).Edges
	count := 0
	for _, edge := range edges {
		if edge.Kind == graphstore.TupleChangedByRun && edge.Node.Kind == graphstore.KindInteraction && edge.Node.ID == run {
			count++
			if edge.Node.Ref != "dispatch://interaction/"+run {
				t.Errorf("the run's edge addresses %q", edge.Node.Ref)
			}
		}
	}
	if want && count != 1 || !want && count != 0 {
		t.Fatalf("%s reads %d changed_by_run edges from %s to %s, want present=%t: %+v", login, count, ref, run, want, edges)
	}
}

// requireTurnInteraction fails unless run's interaction node stands at state as a turn of
// conversation authored by alice, with source going_runs, and neither its node nor any fact out
// of it holds the turn's words, a frame or a deadline.
func requireTurnInteraction(t *testing.T, rig goingAgentRig, run, conversation, state, words string) {
	t.Helper()
	ctx := context.Background()
	node, exists, err := graphstore.ReadNode(ctx, rig.database.Pool, graphstore.KindInteraction, run)
	if err != nil || !exists || node.State != state || node.Attributes[graphstore.AttributeSource] != graphstore.InteractionSourceAgentRun ||
		node.Attributes[graphstore.AttributeConversation] != conversation {
		t.Fatalf("turn %s has interaction %+v (exists %t, %v), want %s, source %s, conversation %s",
			run, node, exists, err, state, graphstore.InteractionSourceAgentRun, conversation)
	}
	for _, attribute := range []string{graphstore.AttributeWords, graphstore.AttributeEndsAt, graphstore.AttributeFrame} {
		if _, held := node.Attributes[attribute]; held {
			t.Fatalf("turn %s's interaction holds %s: %+v", run, attribute, node.Attributes)
		}
		if values, err := graphstore.History(ctx, rig.database.Pool, graphstore.KindInteraction, run, attribute); err != nil || len(values) != 0 {
			t.Fatalf("turn %s's interaction states %s %+v, %v; want none", run, attribute, values, err)
		}
	}
	if values, err := graphstore.History(ctx, rig.database.Pool, graphstore.KindInteraction, run, graphstore.AttributeConversation); err != nil ||
		len(values) != 1 || values[0].ToID != conversation {
		t.Fatalf("turn %s states its conversation %+v, %v; want %s once", run, values, err, conversation)
	}
	authored, err := graphstore.History(ctx, rig.database.Pool, graphstore.KindInteraction, run, graphstore.TupleAuthoredBy)
	if err != nil || !slices.ContainsFunc(authored, func(tuple graphstore.Tuple) bool {
		return tuple.Asserted && tuple.ToKind == graphstore.KindPerson && tuple.ToID == "alice"
	}) {
		t.Fatalf("turn %s is authored by %+v, %v; want alice", run, authored, err)
	}
	if held := rig.count(t, `
		select (select count(*) from graph_nodes where kind = $1 and id = $2 and strpos(attributes::text, $3) > 0)
		     + (select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and strpos(to_id, $3) > 0)
	`, graphstore.KindInteraction, run, words); held != 0 {
		t.Fatalf("turn %s's interaction holds its words in %d places", run, held)
	}
}

// TestARunsWriteRecordsTheRunThatMadeIt: each turn of a conversation is an interaction node of
// its own, written as the turn starts, linked to the conversation and holding none of its words;
// a turn's approved plan changes an issue and files one, and each names that turn; a second turn's
// write names the second turn; Undo of the second turn changes no turn's record; and once the
// conversation is 7 days old the sweep states both nodes gone and keeps every tuple.
func TestARunsWriteRecordsTheRunThatMadeIt(t *testing.T) {
	t.Parallel()
	rig := newGoingPlanRig(t)
	changed := rig.issue(t, "Changed by both turns")
	const filedTitle = "Filed by the first turn"
	const firstWords = "Quartz lantern: rename the issue and file a new one"
	const secondWords = "Quartz lantern again: rename that issue once more"
	rig.loop.script.set(firstWords, func(n int) agenttest.Reply {
		if n == 1 {
			return proposing(goingChange("dispatch_issue_update", retitle(changed, "Renamed by the first turn")),
				goingChange("dispatch_issue", map[string]any{"project": "DEMO", "title": filedTitle, "force": true, "spec": "An issue the first turn files.\n"}))
		}
		return answered("Done.")
	})
	rig.loop.script.set(secondWords, func(n int) agenttest.Reply {
		if n == 1 {
			return proposing(goingChange("dispatch_issue_update", retitle(changed, "Renamed by the second turn")))
		}
		return answered("Done.")
	})
	turn := func(words, continues, conversation string) goingRun {
		t.Helper()
		run := startAttributionTurn(t, rig.goingAgentRig, words, continues)
		if conversation == "" {
			conversation = run.ID
		}
		if run.Conversation != conversation {
			t.Fatalf("turn %s belongs to conversation %s, want %s", run.ID, run.Conversation, conversation)
		}
		requireTurnInteraction(t, rig.goingAgentRig, run.ID, conversation, graphstore.StateLive, words)
		rig.waiting(t, run.ID)
		rig.answer(t, run.ID, "approve", map[string]any{"plan": 1})
		if record := rig.ended(t, run.ID, time.Minute); record.state != "done" {
			t.Fatalf("turn %s ended %s with %q; its calls were told %q", run.ID, record.state, record.reason, rig.toolResults(t, run.ID))
		}
		return run
	}

	first := turn(firstWords, "", "")
	filed := rig.textOf(t, `select key from issues where title = $1`, filedTitle)
	for _, issue := range []string{changed, filed} {
		requireAttributionEdge(t, rig.mux, "dispatch://"+issue, first.ID, "alice", firstWords, true)
		requireAttributionEdge(t, rig.mux, "dispatch://"+issue, first.ID, "bob", firstWords, false)
	}
	// The turn's own address answers alice its author and none of its words, and bob nothing.
	interaction := referencesAt(t, rig.mux, "from", "dispatch://interaction/"+first.ID, "alice")
	if interaction.Code != http.StatusOK || strings.Contains(interaction.Body.String(), firstWords) {
		t.Fatalf("alice's read of the turn answers %d %s, want 200 with none of its words", interaction.Code, interaction.Body.String())
	}
	read := decodeBody[model.GraphReferences](t, interaction)
	if read.Node.ID != first.ID || !slices.ContainsFunc(read.Edges, func(edge model.GraphEdge) bool {
		return edge.Kind == graphstore.TupleAuthoredBy && edge.Node.Kind == graphstore.KindPerson && edge.Node.ID == "alice"
	}) {
		t.Fatalf("alice's read of the turn is %+v, want its node and its authored_by to alice", read)
	}
	if hidden := referencesAt(t, rig.mux, "from", "dispatch://interaction/"+first.ID, "bob"); hidden.Code != http.StatusNotFound {
		t.Fatalf("bob's read of alice's turn answers %d %s, want 404", hidden.Code, hidden.Body.String())
	}
	// A fresh credential for the same person may read the turn, but ownership alone
	// does not grant its person scope. Check the node and the public issue's outgoing edge.
	for _, reader := range []struct {
		name   string
		scopes []string
		reads  bool
	}{
		{name: "the owner without person scope"},
		{name: "the owner with person scope", scopes: []string{model.ScopePerson}, reads: true},
	} {
		token := personalTokenOwnedBy(t, rig.database, "alice", reader.scopes...)
		response := bearerTokenRequest(t, rig.mux, http.MethodGet,
			"/api/v1/references?from=dispatch://"+changed, token, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("%s reading the public issue: %d %s", reader.name, response.Code, response.Body.String())
		}
		edges := decodeBody[model.GraphReferences](t, response).Edges
		visible := slices.ContainsFunc(edges, func(edge model.GraphEdge) bool {
			return edge.Kind == graphstore.TupleChangedByRun && edge.Node.ID == first.ID
		})
		if visible != reader.reads {
			t.Errorf("%s sees changed_by_run=%t, want %t", reader.name, visible, reader.reads)
		}
		response = bearerTokenRequest(t, rig.mux, http.MethodGet,
			"/api/v1/references?from=dispatch://interaction/"+first.ID, token, nil)
		wantStatus := http.StatusNotFound
		if reader.reads {
			wantStatus = http.StatusOK
		}
		if response.Code != wantStatus {
			t.Errorf("%s reading the turn: %d %s, want %d", reader.name, response.Code, response.Body.String(), wantStatus)
		}
	}

	second := turn(secondWords, first.ID, first.ID)
	if second.ID == first.ID {
		t.Fatalf("the follow-up is the first turn %s", first.ID)
	}
	requireAttributionEdge(t, rig.mux, "dispatch://"+changed, second.ID, "alice", secondWords, true)
	requireAttributionEdge(t, rig.mux, "dispatch://"+changed, first.ID, "alice", firstWords, true)
	requireAttributionEdge(t, rig.mux, "dispatch://"+filed, second.ID, "alice", secondWords, false)

	// Undo of the second turn names that turn: the issue it puts back stands changed by the two
	// turns alone, each once.
	if line := rig.undone(t, second.ID, "dispatch_issue_update")[0]; !line.Outcome.OK || rig.title(t, changed) != "Renamed by the first turn" {
		t.Fatalf("Undo of the second turn answered %+v and left the title %q", line, rig.title(t, changed))
	}
	if named := rig.count(t, `
		select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4`,
		graphstore.KindIssue, changed, graphstore.TupleChangedByRun, graphstore.KindInteraction); named != 2 {
		t.Fatalf("the issue holds %d changed_by_run tuples after Undo, want one to each turn", named)
	}
	requireAttributionEdge(t, rig.mux, "dispatch://"+changed, second.ID, "alice", secondWords, true)

	// Seven days on, the sweep removes the conversation, states each turn's node gone and keeps
	// every node and tuple.
	ctx := context.Background()
	var lastSeq int64
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&lastSeq); err != nil {
		t.Fatal(err)
	}
	tuples := rig.count(t, `select count(*) from graph_tuples`)
	nodes := rig.count(t, `select count(*) from graph_nodes`)
	rig.exec(t, `update going_runs set created_at = now() - interval '8 days' where id = any($1::uuid[])`, []string{first.ID, second.ID})
	if err := sweepGoingRuns(ctx, rig.database.Pool); err != nil {
		t.Fatalf("sweep the conversation: %v", err)
	}
	if left := rig.count(t, `select count(*) from going_runs where id = any($1::uuid[])`, []string{first.ID, second.ID}); left != 0 {
		t.Fatalf("the sweep left %d turns of the conversation", left)
	}
	if kept := rig.count(t, `select count(*) from graph_tuples where seq <= $1`, lastSeq); kept != tuples {
		t.Fatalf("the sweep left %d of the %d tuples", kept, tuples)
	}
	if got := rig.count(t, `select count(*) from graph_nodes`); got != nodes {
		t.Fatalf("the sweep changed the store's nodes from %d to %d", nodes, got)
	}
	for _, swept := range []struct{ run, words string }{{first.ID, firstWords}, {second.ID, secondWords}} {
		requireTurnInteraction(t, rig.goingAgentRig, swept.run, first.ID, graphstore.StateGone, swept.words)
		requireAttributionEdge(t, rig.mux, "dispatch://"+changed, swept.run, "alice", swept.words, false)
		if count := changedByRunCount(t, rig.database, graphstore.KindIssue, changed, swept.run); count != 1 {
			t.Fatalf("the swept turn %s keeps %d changed_by_run tuples from the issue, want 1", swept.run, count)
		}
	}
	if count := changedByRunCount(t, rig.database, graphstore.KindIssue, filed, first.ID); count != 1 {
		t.Fatalf("the filed issue keeps %d changed_by_run tuples to the first turn, want 1", count)
	}
}

// TestAnAgentWriteMeetsTheInteractionCheck: the header gate reads an agent's turn in going_runs,
// not going_requests. A turn's plan approved hours after the short answers' window, under a
// credential that did not start it, writes for that turn under the grant the approval moved, and
// the turn writes no going_requests row.
func TestAnAgentWriteMeetsTheInteractionCheck(t *testing.T) {
	t.Parallel()
	rig := newGoingPlanRig(t)
	issue := rig.issue(t, "Before delayed approval")
	const words = "Rename this issue after I approve the plan"
	rig.loop.script.set(words, func(n int) agenttest.Reply {
		if n == 1 {
			return proposing(goingChange("dispatch_issue_update", retitle(issue, "Approved hours later")))
		}
		return answered("Done.")
	})
	run := startAttributionTurn(t, rig.goingAgentRig, words, "")
	rig.waiting(t, run.ID)
	// The short-answer stream and this turn are separate records. Expire and sweep the former
	// while the background plan waits, then approve from the same endpoint Inbox uses.
	quick, err := rig.served.recordGoingRequest(context.Background(), model.Actor{Kind: "user", ID: "alice"}, "", "A short answer")
	if err != nil {
		t.Fatal(err)
	}
	rig.exec(t, `update going_requests set created_at = now() - interval '4 hours', ends_at = now() - interval '3 hours' where id = $1::uuid`, quick.ID)
	rig.exec(t, `update going_runs set created_at = now() - interval '4 hours' where id = $1::uuid`, run.ID)
	if err := sweepGoingRequests(context.Background(), rig.database.Pool, nil); err != nil {
		t.Fatal(err)
	}
	approvalToken := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson, model.ScopeApprove)
	approved := bearerTokenRequest(t, rig.mux, http.MethodPost, "/api/v1/going/runs/"+run.ID+"/plan/approve",
		approvalToken, map[string]any{"plan": 1})
	if approved.Code != http.StatusOK {
		t.Fatalf("approve the delayed plan with a fresh credential: %d %s", approved.Code, approved.Body.String())
	}
	testwait.Eventually(t, "the delayed approved turn finishes", func() bool { return rig.record(t, run.ID).state == "done" })
	if title := rig.title(t, issue); title != "Approved hours later" {
		t.Fatalf("the delayed change left title %q; calls: %q", title, rig.toolResults(t, run.ID))
	}
	if kind := rig.textOf(t, `select kind from going_run_grants where run_id = $1::uuid`, run.ID); kind != goingGrantToken {
		t.Fatalf("the turn's grant is of kind %s after the token's approval, want %s", kind, goingGrantToken)
	}
	requireTurnInteraction(t, rig.goingAgentRig, run.ID, run.ID, graphstore.StateLive, words)
	requireAttributionEdge(t, rig.mux, "dispatch://"+issue, run.ID, "alice", words, true)
	if got := changedByRunCount(t, rig.database, graphstore.KindIssue, issue, quick.ID); got != 0 {
		t.Errorf("the background write was attributed to the short answer %d times", got)
	}
	if rows := rig.count(t, `select count(*) from going_requests where id = $1::uuid or words = $2`, run.ID, words); rows != 0 {
		t.Errorf("the turn wrote %d going_requests rows, want none", rows)
	}
}

func TestGoingRunHeaderRejectsForeignEndedAndUnapprovedTurns(t *testing.T) {
	t.Parallel()
	rig := newGoingAgentRig(t, nil)
	rig.served.deps.Identity = headerIdentity(rig.database)
	issue := rig.issue(t, "Nothing unauthorized changes this")
	run := startAttributionTurn(t, rig, "A run whose authority is checked", "")
	claimed := rig.claim(t, "authority-agent")
	if claimed == nil || claimed.ID != run.ID {
		t.Fatalf("claim: %+v", claimed)
	}
	arguments := retitle(issue, "An unauthorized title")
	for _, login := range []string{"alice", "bob"} {
		response := requestForRun(t, rig.mux, http.MethodPatch, "/api/v1/issues/"+issue, arguments, login, run.ID)
		if response.Code != http.StatusNotFound {
			t.Fatalf("%s's network header without an approved server execution answered %d %s", login, response.Code, response.Body.String())
		}
	}
	_, err := rig.call(goingRouteCall(run.ID, claimed.LeaseToken, 1, 0, "dispatch_issue_update", arguments))
	requireAgentCode(t, err, agentwire.CodeWriteNotApproved, "a valid lease without an approved row")
	rig.approve(t, run.ID, "dispatch_issue_update", arguments)
	_, err = rig.call(goingRouteCall(run.ID, uuid.NewString(), 1, 1, "dispatch_issue_update", arguments))
	requireAgentCode(t, err, agentwire.CodeStaleLease, "another lease")
	// A lease is not a person's credential. Even a grant naming a different, valid person
	// cannot turn this run's lease into authority to act as that person.
	rig.exec(t, `update going_run_grants set login = 'bob' where run_id = $1::uuid`, run.ID)
	_, err = rig.call(goingRouteCall(run.ID, claimed.LeaseToken, 1, 2, "dispatch_issue_update", arguments))
	requireAgentCode(t, err, agentwire.CodeGrantEnded, "a grant belonging to another person")
	rig.exec(t, `update going_run_grants set login = 'alice' where run_id = $1::uuid`, run.ID)
	// The header gate independently checks the person and the person scope, even with a real run
	// and lease on an in-process request.
	refusedHeader := func(person model.Actor, what string) {
		t.Helper()
		spec, err := goingJSONRequest(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "A refused change"})
		if err != nil {
			t.Fatal(err)
		}
		landing := goingRunLanding{key: goingCallKey{run: run.ID, step: 2}, token: claimed.LeaseToken}
		request, err := spec.build(context.WithValue(context.Background(), goingLandingKey{}, landing), "")
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set(contracts.GoingRunHeader, run.ID)
		response, err := rig.served.goingDoer(goingBarCaller(person, true, run.ID), testServerURL).Do(request)
		if err != nil || response.StatusCode < http.StatusBadRequest {
			t.Fatalf("header admission of %s: response=%v error=%v", what, response, err)
		}
		response.Body.Close()
	}
	refusedHeader(model.Actor{Kind: "user", ID: "bob", Credential: personCredential, Proven: true}, "another person's live run")
	refusedHeader(model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: []string{model.ScopeApprove}}, Proven: true},
		"the turn's person without the person scope")
	for _, state := range []string{"done", "stopped", "failed"} {
		rig.exec(t, `update going_runs set state = $2 where id = $1::uuid`, run.ID, state)
		_, err = rig.call(goingRouteCall(run.ID, claimed.LeaseToken, 1, 3, "dispatch_issue_update", arguments))
		requireAgentCode(t, err, agentwire.CodeStaleLease, "an ended "+state+" run")
		refusedHeader(model.Actor{Kind: "user", ID: "alice", Credential: personCredential, Proven: true}, "an ended "+state+" run")
	}
	if title := rig.issueRead(t, issue).Title; title != "Nothing unauthorized changes this" {
		t.Errorf("a refused execution changed the title to %q", title)
	}
	if count := changedByRunCount(t, rig.database, graphstore.KindIssue, issue, run.ID); count != 0 {
		t.Errorf("refused executions left %d attribution facts", count)
	}
}

// TestGoingUndoAttributesReverseWritesToTheUndoneTurn: a turn the previous build ran and ended,
// with no interaction node and a write that named no turn, gets its node from its going_runs row
// when its person presses Undo, and the reverse write names that turn. No claim of this build
// reaches an ended turn, so Undo is the only repair before its reverse write.
func TestGoingUndoAttributesReverseWritesToTheUndoneTurn(t *testing.T) {
	t.Parallel()
	rig := newGoingPlanRig(t)
	ctx := context.Background()
	issue := rig.issue(t, "Before the previous build's change")
	const words = "Garnet ledger: the previous build renamed the issue"
	run, token := uuid.NewString(), uuid.NewString()
	// Recorded as the previous build recorded a turn: one statement, working under its agent's
	// lease, so this build's agent never claims it, and with no interaction node.
	rig.exec(t, `
		insert into going_runs (id, author_login, words, conversation_id, level, mode, state, shape, created_at,
		  lease_token, lease_owner, lease_ends_at)
		values ($1::uuid, 'alice', $2, $1::uuid, 'standard', 'ask', 'working', $3, clock_timestamp(),
		  $4::uuid, 'the-previous-build', now() + interval '10 minutes')
	`, run, words, goingRunShape, token)
	rig.exec(t, `insert into going_run_grants (run_id, kind, login) values ($1::uuid, 'header', 'alice')`, run)
	var stripped atomic.Bool
	rig.hooks.set(t, http.MethodPatch, "/api/v1/issues/"+issue, func(w http.ResponseWriter, r *http.Request, inner http.Handler) {
		// The previous build's write named no turn.
		if stripped.CompareAndSwap(false, true) {
			r.Header.Del(contracts.GoingRunHeader)
		}
		inner.ServeHTTP(w, r)
	})
	arguments := retitle(issue, "The previous build's change")
	rig.approve(t, run, "dispatch_issue_update", arguments)
	if answer, err := rig.call(goingRouteCall(run, token, 1, 0, "dispatch_issue_update", arguments)); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("land the previous build's write: %+v, %v", answer, err)
	}
	rig.exec(t, `update going_runs set state = 'done', lease_token = null, lease_owner = null, lease_ends_at = null, finished_at = now()
		where id = $1::uuid`, run)
	noNode := func(when string) {
		t.Helper()
		if _, exists, err := graphstore.ReadNode(ctx, rig.database.Pool, graphstore.KindInteraction, run); err != nil || exists {
			t.Fatalf("%s the previous build's turn has a node (%t), %v; want none", when, exists, err)
		}
	}
	noNode("before Undo")
	if count := changedByRunCount(t, rig.database, graphstore.KindIssue, issue, run); count != 0 {
		t.Fatalf("the previous build's write already names the turn %d times", count)
	}
	if status, _ := rig.undo(t, "bob", run); status != http.StatusNotFound {
		t.Fatalf("another person's Undo answered %d", status)
	}
	noNode("after bob's refused Undo")
	if line := rig.undone(t, run, "dispatch_issue_update")[0]; !line.Outcome.OK || rig.title(t, issue) != "Before the previous build's change" {
		t.Fatalf("Undo answered %+v and left the title %q", line, rig.title(t, issue))
	}
	requireTurnInteraction(t, rig.goingAgentRig, run, run, graphstore.StateLive, words)
	if count := changedByRunCount(t, rig.database, graphstore.KindIssue, issue, run); count != 1 {
		t.Fatalf("the reverse write names the turn %d times, want 1", count)
	}
	requireAttributionEdge(t, rig.mux, "dispatch://"+issue, run, "alice", words, true)
	requireAttributionEdge(t, rig.mux, "dispatch://"+issue, run, "bob", words, false)
}

func TestGoingConversationSweepKeepsGraphHistory(t *testing.T) {
	t.Parallel()
	rig := newGoingAgentRig(t, nil)
	rig.served.deps.Identity = headerIdentity(rig.database)
	const firstWords, secondWords = "An old first turn", "Its younger follow-up"
	first := startAttributionTurn(t, rig, firstWords, "")
	issue := rig.issue(t, "A change whose graph history outlives its turn")
	claimed := rig.claim(t, "sweep-attribution-agent")
	if claimed == nil || claimed.ID != first.ID {
		t.Fatalf("claim: %+v", claimed)
	}
	arguments := retitle(issue, "Kept after the conversation expires")
	rig.approve(t, first.ID, "dispatch_issue_update", arguments)
	answer, err := rig.call(goingRouteCall(first.ID, claimed.LeaseToken, 1, 0, "dispatch_issue_update", arguments))
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("run the change before its sweep: %+v, %v", answer, err)
	}
	requireAttributionEdge(t, rig.mux, "dispatch://"+issue, first.ID, "alice", firstWords, true)
	rig.exec(t, `update going_runs set state = 'done', finished_at = now() where id = $1::uuid`, first.ID)
	second := startAttributionTurn(t, rig, secondWords, first.ID)
	rig.exec(t, `update going_runs set created_at = now() - interval '9 days' where id = $1::uuid`, first.ID)
	if err := sweepGoingRuns(context.Background(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	if count := rig.count(t, `select count(*) from going_runs where id = any($1::uuid[])`, []string{first.ID, second.ID}); count != 2 {
		t.Fatalf("the sweep split a conversation with a young follow-up: %d turns remain", count)
	}
	rig.exec(t, `update going_runs set created_at = now() - interval '8 days' where id = $1::uuid`, second.ID)
	beforeNodes := rig.count(t, `select count(*) from graph_nodes`)
	beforeTuples := rig.count(t, `select count(*) from graph_tuples`)
	// A failed row removal must roll back the gone facts too, not leave a visible History
	// conversation whose interaction nodes have already disappeared.
	rig.exec(t, `create function refuse_conversation_removal() returns trigger language plpgsql as $$ begin raise exception 'held conversation'; end $$`)
	rig.exec(t, `create trigger refuse_conversation_removal before delete on going_runs for each row execute function refuse_conversation_removal()`)
	rig.exec(t, `create trigger keep_graph_nodes before delete on graph_nodes for each row execute function refuse_conversation_removal()`)
	rig.exec(t, `create trigger keep_graph_tuples before delete on graph_tuples for each row execute function refuse_conversation_removal()`)
	if err := sweepGoingRuns(context.Background(), rig.database.Pool); err == nil {
		t.Fatal("the sweep ignored the refused conversation deletion")
	}
	requireTurnInteraction(t, rig, first.ID, first.ID, graphstore.StateLive, firstWords)
	requireTurnInteraction(t, rig, second.ID, first.ID, graphstore.StateLive, secondWords)
	if got := rig.count(t, `select count(*) from graph_tuples`); got != beforeTuples {
		t.Fatalf("failed sweep changed tuple history from %d to %d", beforeTuples, got)
	}
	rig.exec(t, `drop trigger refuse_conversation_removal on going_runs`)
	if err := sweepGoingRuns(context.Background(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	if got := rig.count(t, `select count(*) from going_runs where id = any($1::uuid[])`, []string{first.ID, second.ID}); got != 0 {
		t.Fatalf("expired conversation still has %d turns", got)
	}
	if got := rig.count(t, `select count(*) from graph_nodes`); got != beforeNodes {
		t.Fatalf("the sweep changed graph-node count from %d to %d", beforeNodes, got)
	}
	if got := rig.count(t, `select count(*) from graph_tuples`); got <= beforeTuples {
		t.Fatalf("the sweep appended no gone history: before=%d after=%d", beforeTuples, got)
	}
	if count := changedByRunCount(t, rig.database, graphstore.KindIssue, issue, first.ID); count != 1 {
		t.Fatalf("the sweep lost the incoming changed_by_run history: %d facts", count)
	}
	requireAttributionEdge(t, rig.mux, "dispatch://"+issue, first.ID, "alice", firstWords, false)
	for _, swept := range []struct{ run, words string }{{first.ID, firstWords}, {second.ID, secondWords}} {
		requireTurnInteraction(t, rig, swept.run, first.ID, graphstore.StateGone, swept.words)
		response := referencesAt(t, rig.mux, "from", "dispatch://interaction/"+swept.run, "alice")
		if response.Code != http.StatusNotFound {
			t.Fatalf("a swept interaction still reads: %d %s", response.Code, response.Body.String())
		}
	}
	// A turn the previous build recorded with no node, which no claim of this build reached, is
	// given its node from its row and stated gone in the same sweep.
	const legacyWords = "A legacy turn with no graph node"
	legacy := rig.queued(t, "alice", goingRunShape, legacyWords)
	rig.exec(t, `update going_runs set created_at = now() - interval '8 days' where id = $1::uuid`, legacy)
	if err := sweepGoingRuns(context.Background(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	requireTurnInteraction(t, rig, legacy, legacy, graphstore.StateGone, legacyWords)
}
