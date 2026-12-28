package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type nodeOperationsRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	issue    string
}

type nodeOperationAnswer struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}

type nodeOperationsAnswer struct {
	Nodes []nodeOperationAnswer `json:"nodes"`
}

const nodeOperationsAgent = ""

func newNodeOperationsRig(t *testing.T) nodeOperationsRig {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	return nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
}

func (r nodeOperationsRig) send(login string, ops ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.sendTo(r.issue, login, ops...)
}

func (r nodeOperationsRig) sendTo(issue, login string, ops ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	path := "/api/v2/issues/" + issue + "/node-operations"
	if login == nodeOperationsAgent {
		return sessionRequest(r.t, r.handler, http.MethodPost, path, map[string]any{"ops": ops, "actor": sessionActor()})
	}
	if strings.HasPrefix(login, "dsp_") {
		return agentRequest(r.t, r.handler, http.MethodPost, path, map[string]any{
			"ops": ops, "actor": map[string]any{"kind": "session", "id": "ses_tree_writer01"},
		}, login)
	}
	return dispatchRequest(r.t, r.handler, http.MethodPost, path, map[string]any{"ops": ops}, login)
}

func (r nodeOperationsRig) write(name, login string, ops ...map[string]any) []nodeOperationAnswer {
	r.t.Helper()
	response := r.send(login, ops...)
	if response.Code != http.StatusOK {
		r.t.Fatalf("%s: status=%d body=%s, want 200", name, response.Code, response.Body.String())
	}
	return decodeBody[nodeOperationsAnswer](r.t, response).Nodes
}

func (r nodeOperationsRig) create(name, login string, op map[string]any) nodeOperationAnswer {
	r.t.Helper()
	op["op"] = "create"
	return r.write(name, login, op)[0]
}

func (r nodeOperationsRig) refused(name string, response *httptest.ResponseRecorder, status int, code string) {
	r.t.Helper()
	r.t.Logf("%s: status=%d body=%s", name, response.Code, response.Body.String())
	if response.Code != status {
		r.t.Fatalf("%s: status=%d body=%s, want %d %s", name, response.Code, response.Body.String(), status, code)
	}
	if got := decodeBody[refusalAnswer](r.t, response).Code; got != code {
		r.t.Fatalf("%s is refused %s, want %s", name, got, code)
	}
}

func (r nodeOperationsRig) item(kind, path string, body map[string]any, login string) string {
	r.t.Helper()
	var response *httptest.ResponseRecorder
	if login == nodeOperationsAgent {
		body["actor"] = sessionActor()
		response = sessionRequest(r.t, r.handler, http.MethodPost, path, body)
	} else {
		response = dispatchRequest(r.t, r.handler, http.MethodPost, path, body, login)
	}
	if response.Code != http.StatusCreated {
		r.t.Fatalf("write the %s: status=%d body=%s", kind, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		ID string `json:"id"`
	}](r.t, response).ID
}

func (r nodeOperationsRig) message(login string, body map[string]any) string {
	r.t.Helper()
	return "dispatch://" + r.issue + "/message/" + r.item("message", "/api/v1/issues/"+r.issue+"/messages", body, login)
}

func (r nodeOperationsRig) comment(login string, body map[string]any) string {
	r.t.Helper()
	return "dispatch://" + r.issue + "/comment/" + r.item("comment", "/api/v1/issues/"+r.issue+"/comments", body, login)
}

func (r nodeOperationsRig) source() string {
	r.t.Helper()
	return r.message("alice", map[string]any{"body": "Every write keeps its order."})
}

func (r nodeOperationsRig) requirement(login, under string) nodeOperationAnswer {
	r.t.Helper()
	return r.create("create a requirement", login, map[string]any{"kind": "requirement", "text": "Writes keep their order.", "under": under})
}

func (r nodeOperationsRig) check(login string, serves ...string) nodeOperationAnswer {
	r.t.Helper()
	return r.create("create a check", login, map[string]any{
		"kind": "check", "text": "Two writes read back in order.", "serves": serves,
		"fields": map[string]string{"when": "after_merge"},
	})
}

func (r nodeOperationsRig) storedNodes() (nodes, tuples int64) {
	r.t.Helper()
	nodes = countRows(r.t, r.database, `select count(*) from graph_nodes where kind in ('requirement', 'check')`)
	tuples = countRows(r.t, r.database, `select count(*) from graph_tuples where from_kind in ('requirement', 'check')`)
	return nodes, tuples
}

func nodeOp(op string, node nodeOperationAnswer, extra ...any) map[string]any {
	body := map[string]any{"op": op, "node": node.Address, "revision": node.Revision}
	for index := 0; index+1 < len(extra); index += 2 {
		body[extra[index].(string)] = extra[index+1]
	}
	return body
}

// If this test fails because it is brittle, delete it.
func TestANodeStandsOnlyUnderASourceOfItsIssue(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	needs := func(name, under string) {
		t.Helper()
		rig.refused(name, rig.send("alice", map[string]any{"op": "create", "kind": "requirement", "text": "A rule.", "under": under}),
			http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	}
	takes := func(name, under string) {
		t.Helper()
		if written := rig.requirement("alice", under); written.State != graphstore.StateSettled {
			t.Fatalf("%s: the requirement is %s, want settled", name, written.State)
		}
	}

	takes("a person's message", rig.source())
	targeted := rig.source()
	if _, err := rig.database.Pool.Exec(context.Background(), `update messages set target = 'session:s1' where id = $1::uuid`,
		targeted[len(targeted)-36:]); err != nil {
		t.Fatalf("target the message: %v", err)
	}
	takes("a person's message to a session", targeted)

	agentMessage := rig.message(nodeOperationsAgent, map[string]any{"body": "I would keep the order."})
	needs("an agent's message no person replied to", agentMessage)
	rig.message("alice", map[string]any{"body": "Yes, keep it.", "in_reply_to": agentMessage[len(agentMessage)-36:]})
	takes("an agent's message a person replied to", agentMessage)

	agentComment := rig.comment(nodeOperationsAgent, map[string]any{"body": "The order matters."})
	needs("an agent's comment no person replied to", agentComment)
	rig.comment("alice", map[string]any{"body": "Agreed.", "reply_to": agentComment[len(agentComment)-36:]})
	takes("an agent's comment a person replied to", agentComment)
	needs("a comment anchored to the spec", rig.comment("alice", map[string]any{
		"body": "On the fox.", "anchor": map[string]string{"artifact": "spec", "quote": "brown fox"},
	}))

	ask := rig.item("ask", "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
		"question": "Keep the order?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, nodeOperationsAgent)
	needs("an ask no one answered", "dispatch://"+rig.issue+"/ask/"+ask)
	wantStatus(t, "alice answers the ask", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"selected": []string{"Yes"}}, "alice"), http.StatusOK)
	takes("an ask a person answered", "dispatch://"+rig.issue+"/ask/"+ask)

	constraint := func(issue string, extra map[string]any) string {
		body := map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}
		for key, value := range extra {
			body[key] = value
		}
		written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/constraints", body, "alice")
		wantStatus(t, "write a constraint", written, http.StatusCreated)
		return decodeBody[constraintRead](t, written).Address
	}
	takes("a constraint every reader sees", constraint(rig.issue, nil))
	needs("a constraint its author alone sees", constraint(rig.issue, map[string]any{"visibility": graphstore.VisibilityAuthor}))

	other := createTestIssue(t, rig.handler, "ELSE", "Another issue")
	needs("a constraint of another issue", constraint(other, nil))
	needs("a message of another issue", "dispatch://"+other+"/message/"+rig.item("message", "/api/v1/issues/"+other+"/messages",
		map[string]any{"body": "Elsewhere."}, "alice"))
	here := rig.message("alice", map[string]any{"body": "Here."})
	first, second := rig.requirement("alice", here), rig.requirement("alice", here)
	elsewhere := decodeBody[nodeOperationsAnswer](t, rig.sendTo(other, "alice", map[string]any{
		"op": "create", "kind": "requirement", "text": "Its own rule.",
		"under": "dispatch://" + other + "/message/" + rig.item("message", "/api/v1/issues/"+other+"/messages", map[string]any{"body": "There."}, "alice"),
	})).Nodes
	if len(elsewhere) != 1 {
		t.Fatalf("the other issue's requirement was not written")
	}
	rig.refused("a check serving a requirement of another issue", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "A check.", "under": here, "serves": []string{elsewhere[0].Address},
		"fields": map[string]string{"when": "after_merge"},
	}), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a check under a requirement of another issue", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "A check.", "under": elsewhere[0].Address, "serves": []string{first.Address},
		"fields": map[string]string{"when": "after_merge"},
	}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")

	var firstRank, secondRank string
	for _, node := range []struct {
		address string
		rank    *string
	}{{first.Address, &firstRank}, {second.Address, &secondRank}} {
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select to_id from graph_tuples where from_kind = 'requirement' and from_id = $1 and kind = $2 order by seq desc limit 1
		`, node.address[len(node.address)-36:], graphstore.AttributeRank).Scan(node.rank); err != nil {
			t.Fatalf("read the rank of %s: %v", node.address, err)
		}
	}
	if firstRank >= secondRank {
		t.Fatalf("the second requirement under one source ranks %q, not after the first's %q", secondRank, firstRank)
	}
}

// If this test fails because it is brittle, delete it.
func TestOnlyACredentialThatHoldsApproveSettlesARequirement(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()

	proposal := rig.requirement(nodeOperationsAgent, source)
	if proposal.State != graphstore.StateProposed {
		t.Fatalf("an agent's requirement is %s, want proposed", proposal.State)
	}
	person := personalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)
	byToken := agentRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/node-operations", map[string]any{"ops": []map[string]any{{
		"op": "create", "kind": "requirement", "text": "A person's rule, by token.", "under": source,
	}}}, person)
	if byToken.Code != http.StatusOK || decodeBody[nodeOperationsAnswer](t, byToken).Nodes[0].State != graphstore.StateProposed {
		t.Fatalf("a person's token without approve writes: status=%d body=%s, want a proposed requirement", byToken.Code, byToken.Body.String())
	}
	rig.refused("an agent settles its proposal", rig.send(nodeOperationsAgent, nodeOp("settle", proposal)), http.StatusForbidden, "SETTLE_NOT_PERMITTED")

	settled := rig.write("alice settles the proposal", "alice", nodeOp("settle", proposal))[0]
	if settled.State != graphstore.StateSettled || settled.Revision == proposal.Revision {
		t.Fatalf("the settled requirement answers %+v, want settled at a new revision", settled)
	}
	rig.refused("settle a settled requirement", rig.send("alice", nodeOp("settle", settled)), http.StatusConflict, "NODE_NOT_PROPOSED")
	rig.refused("an agent unsettles it", rig.send(nodeOperationsAgent, nodeOp("unsettle", settled)), http.StatusForbidden, "SETTLE_NOT_PERMITTED")

	edited := rig.write("an agent edits the settled requirement", nodeOperationsAgent, nodeOp("text", settled, "text", "Writes keep the order they were sent in."))[0]
	if edited.State != graphstore.StateProposed || edited.Revision == settled.Revision {
		t.Fatalf("an agent's edit of a settled requirement answers %+v, want it proposed at a new revision", edited)
	}
	rig.refused("unsettle a proposed requirement", rig.send("alice", nodeOp("unsettle", edited)), http.StatusConflict, "NODE_NOT_SETTLED")

	again := rig.write("alice settles it again", "alice", nodeOp("settle", edited))[0]
	unsettled := rig.write("alice unsettles it", "alice", nodeOp("unsettle", again))[0]
	if unsettled.State != graphstore.StateProposed || unsettled.Revision == again.Revision {
		t.Fatalf("an unsettled requirement answers %+v, want proposed at a new revision", unsettled)
	}
	gone := rig.write("alice deletes it", "alice", nodeOp("delete", unsettled))[0]
	rig.refused("unsettle a gone requirement", rig.send("alice", nodeOp("unsettle", gone)), http.StatusConflict, "NODE_GONE")
	rig.refused("edit a gone requirement", rig.send("alice", nodeOp("text", gone, "text", "Changed.")), http.StatusConflict, "NODE_GONE")
}

// If this test fails because it is brittle, delete it.
func TestTheStoreRefusesASettleByAWriterWithoutApprove(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	proposal := rig.requirement(nodeOperationsAgent, rig.source())
	id := proposal.Address[len(proposal.Address)-36:]
	settle := func(writer model.Actor) error {
		ctx := context.Background()
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		node, found, err := graphstore.ReadAnyNode(ctx, tx, graphstore.KindRequirement, id)
		if err != nil || !found {
			t.Fatalf("read the requirement: found=%v err=%v", found, err)
		}
		node.State, node.Restates, node.KeepsCause, node.Changed = graphstore.StateSettled, false, true, true
		node.MadeBy, node.MadeAt, node.SourceEvent = writer, time.Now().UTC(), graphstore.NoEvent
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef", Credential: &model.Credential{Scopes: []string{}}}
	var permission *graphstore.ConversationPermissionError
	if err := settle(agent); !errors.As(err, &permission) {
		t.Fatalf("the store settles a requirement for a writer without approve: %v", err)
	}
	if err := settle(model.BrowserActor("alice")); err != nil {
		t.Fatalf("the store refuses a settle by a writer with approve: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestADeleteAndARestoreFollowTheNodesAuthorAndItsFormerState(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()

	shared := rig.requirement(nodeOperationsAgent, source)
	rig.refused("the shared bearer, which proves no author, deletes its proposal", rig.send(nodeOperationsAgent, nodeOp("delete", shared)),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")

	agent := personalTokenOwnedBy(t, rig.database, "alice")
	own := rig.requirement(agent, source)
	if own.State != graphstore.StateProposed {
		t.Fatalf("a requirement written on a token without approve is %s, want proposed", own.State)
	}
	ownGone := rig.write("an agent deletes its proposal", agent, nodeOp("delete", own))[0]
	if ownGone.State != graphstore.StateGone {
		t.Fatalf("the agent's deleted proposal is %s", ownGone.State)
	}
	restored := rig.write("the agent restores it", agent, nodeOp("restore", ownGone))[0]
	if restored.State != graphstore.StateProposed {
		t.Fatalf("the agent's restored proposal is %s, want proposed", restored.State)
	}
	rig.refused("restore a node that is not gone", rig.send("bob", nodeOp("restore", restored)), http.StatusConflict, "NODE_NOT_GONE")

	settled := rig.requirement("bob", source)
	rig.refused("an agent deletes another's settled requirement", rig.send(agent, nodeOp("delete", settled)),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")
	others := rig.write("bob unsettles his requirement", "bob", nodeOp("unsettle", settled))[0]
	rig.refused("an agent deletes another's proposal", rig.send(agent, nodeOp("delete", others)),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")

	settledAgain := rig.requirement("bob", source)
	byBob := rig.write("bob deletes the agent's proposal and his settled requirement", "bob",
		nodeOp("delete", restored), nodeOp("delete", settledAgain))
	rig.refused("an agent restores what bob deleted", rig.send(agent, nodeOp("restore", byBob[0])),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")
	back := rig.write("bob restores both", "bob", nodeOp("restore", byBob[0]), nodeOp("restore", byBob[1]))
	if back[0].State != graphstore.StateProposed || back[1].State != graphstore.StateSettled {
		t.Fatalf("the restored nodes are %s and %s, want proposed and settled as before their delete", back[0].State, back[1].State)
	}
}

// If this test fails because it is brittle, delete it.
func TestAStaleRevisionIsRefusedNamingTheCurrentOne(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	written := rig.requirement("alice", rig.source())
	moved := rig.write("change the text", "alice", nodeOp("text", written, "text", "Writes keep their order, always."))[0]
	if moved.Revision == written.Revision {
		t.Fatalf("a text change kept the revision %s", written.Revision)
	}
	stale := rig.send("alice", nodeOp("text", written, "text", "A stale change."))
	if stale.Code != http.StatusConflict {
		t.Fatalf("a stale revision: status=%d body=%s, want 409", stale.Code, stale.Body.String())
	}
	body := decodeBody[struct {
		Code            string `json:"code"`
		Node            string `json:"node"`
		CurrentRevision string `json:"current_revision"`
	}](t, stale)
	if body.Code != "NODE_CHANGED" || body.Node != written.Address || body.CurrentRevision != moved.Revision {
		t.Fatalf("a stale revision answers %+v, want NODE_CHANGED naming %s at %s", body, written.Address, moved.Revision)
	}

	start := make(chan struct{})
	answers := make([]*httptest.ResponseRecorder, 2)
	var wait sync.WaitGroup
	for index := range answers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			answers[index] = rig.send("alice", nodeOp("text", moved, "text", "A racing change."))
		}()
	}
	close(start)
	wait.Wait()
	codes := []int{answers[0].Code, answers[1].Code}
	slices.Sort(codes)
	if codes[0] != http.StatusOK || codes[1] != http.StatusConflict {
		t.Fatalf("two writers at one revision answer %v, want one 200 and one 409", codes)
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedOpWritesNothingAndAClosedIssueTakesNoWrite(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	nodes, tuples := rig.storedNodes()
	rig.refused("a batch whose third op fails", rig.send("alice",
		map[string]any{"op": "create", "kind": "requirement", "text": "First.", "under": source},
		map[string]any{"op": "create", "kind": "requirement", "text": "Second.", "under": source},
		map[string]any{"op": "create", "kind": "check", "text": "Third.", "under": source, "serves": []string{"dispatch://requirement/not-a-uuid"}},
	), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	if afterNodes, afterTuples := rig.storedNodes(); afterNodes != nodes || afterTuples != tuples {
		t.Fatalf("a refused batch left %d nodes and %d tuples, want %d and %d", afterNodes, afterTuples, nodes, tuples)
	}

	requirement := rig.requirement("alice", source)
	rig.refused("a before_merge check without a negative control", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Runs before merge.", "serves": []string{requirement.Address},
	}), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
	rig.refused("a check field outside its choices", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Runs someday.", "serves": []string{requirement.Address},
		"fields": map[string]string{"when": "someday"},
	}), http.StatusBadRequest, "INVALID_ATTRIBUTE_VALUE")
	check := rig.create("a before_merge check with its negative control", "alice", map[string]any{
		"kind": "check", "text": "Runs before merge.", "serves": []string{requirement.Address},
		"fields": map[string]string{"negative_control": "Reverse the order and watch it fail."},
	})
	rig.refused("a set that clears when", rig.send("alice", nodeOp("set", check, "fields", map[string]string{"when": ""})),
		http.StatusBadRequest, "NODE_OPERATION_INPUT")
	rig.refused("a check under a requirement it does not serve", rig.send("alice", map[string]any{
		"op": "create", "kind": "check", "text": "Misplaced.", "under": requirement.Address,
		"serves": []string{rig.requirement("alice", source).Address}, "fields": map[string]string{"when": "after_merge"},
	}), http.StatusBadRequest, "NODE_NEEDS_SOURCE")

	closeIssue(t, rig.handler, rig.issue)
	rig.refused("a write to a closed issue", rig.send("alice", nodeOp("text", requirement, "text", "After the close.")),
		http.StatusConflict, "ISSUE_CLOSED")
}

// If this test fails because it is brittle, delete it.
func TestEveryCheckKeepsARequirementItServes(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	requirement := rig.requirement("alice", source)
	check := rig.check(nodeOperationsAgent, requirement.Address)
	nodes, tuples := rig.storedNodes()

	alone := rig.send("alice", nodeOp("delete", requirement))
	if alone.Code != http.StatusConflict {
		t.Fatalf("delete a requirement its check serves alone: status=%d body=%s, want 409", alone.Code, alone.Body.String())
	}
	refusal := decodeBody[struct {
		Code   string   `json:"code"`
		Checks []string `json:"checks"`
	}](t, alone)
	if refusal.Code != "REQUIREMENT_HAS_CHECKS" || !slices.Equal(refusal.Checks, []string{check.Address}) {
		t.Fatalf("delete a requirement its check serves alone answers %+v, want REQUIREMENT_HAS_CHECKS naming %s", refusal, check.Address)
	}
	if afterNodes, afterTuples := rig.storedNodes(); afterNodes != nodes || afterTuples != tuples {
		t.Fatalf("a refused delete left %d nodes and %d tuples, want %d and %d", afterNodes, afterTuples, nodes, tuples)
	}

	both := rig.write("delete the requirement and its check", "alice", nodeOp("delete", requirement), nodeOp("delete", check))
	if both[0].State != graphstore.StateGone || both[1].State != graphstore.StateGone {
		t.Fatalf("the deleted pair is %s and %s", both[0].State, both[1].State)
	}
	rig.refused("restore the check alone", rig.send("alice", nodeOp("restore", both[1])), http.StatusConflict, "REQUIREMENT_HAS_CHECKS")
	back := rig.write("restore the requirement and its check", "alice", nodeOp("restore", both[0]), nodeOp("restore", both[1]))
	if back[0].State != graphstore.StateSettled || back[1].State != graphstore.StateProposed {
		t.Fatalf("the restored pair is %s and %s, want settled and proposed as before", back[0].State, back[1].State)
	}

	second := rig.requirement("alice", source)
	shared := rig.check("alice", back[0].Address, second.Address)
	kept := rig.write("delete one of two requirements a check serves", "alice", nodeOp("delete", second))
	if kept[0].State != graphstore.StateGone {
		t.Fatalf("the second requirement is %s, want gone", kept[0].State)
	}
	rig.refused("delete the requirement both checks still serve", rig.send("alice", nodeOp("delete", back[0])),
		http.StatusConflict, "REQUIREMENT_HAS_CHECKS")
	third := rig.requirement("alice", source)
	rig.refused("a check's serves moved off the requirement it stands under", rig.send("alice",
		nodeOp("set", shared, "serves", []string{third.Address})), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	moved := rig.write("move the check's serves and its place to a new requirement", "alice",
		nodeOp("set", shared, "serves", []string{third.Address}),
		map[string]any{"op": "move", "node": shared.Address, "under": third.Address})
	if moved[1].State != graphstore.StateSettled || moved[1].Revision == shared.Revision {
		t.Fatalf("the check whose serves and place moved answers %+v, want settled at a new revision", moved[1])
	}
}
