package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type conversationNodeAnswer struct {
	Nodes []struct {
		Address  string `json:"address"`
		State    string `json:"state"`
		Revision string `json:"revision"`
	} `json:"nodes"`
}

func conversationSource(t *testing.T, r settleRig, answer bool) string {
	t.Helper()
	created := r.posted(t, "open a conversation source", "/asks", r.asFirst, map[string]any{
		"question": "How many rows should stay visible?",
	})
	ask := decodeBody[struct{ ID string }](t, created).ID
	if _, err := uuid.Parse(ask); err != nil {
		t.Fatalf("ask key %q: %v", ask, err)
	}
	if answer {
		response := r.asAlice(http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
			"selected": []string{}, "text": "Keep ten rows visible after reload.", "expected_edited_at": nil,
		})
		if response.Code != http.StatusOK {
			t.Fatalf("answer the source: %d %s", response.Code, response.Body.String())
		}
	}
	return "dispatch://ask/" + ask
}

func conversationOperation(key string, op map[string]any, as sender) *httptest.ResponseRecorder {
	return as(http.MethodPost, "/api/v2/issues/"+key+"/node-operations", map[string]any{"ops": []any{op}})
}

func createConversationNode(t *testing.T, r settleRig, as sender, op map[string]any) conversationNodeAnswer {
	t.Helper()
	result := conversationOperation(r.issue.Key, op, as)
	if result.Code != http.StatusOK {
		t.Fatalf("create %s: status %d, body %s", op["kind"], result.Code, result.Body.String())
	}
	answer := decodeBody[conversationNodeAnswer](t, result)
	if len(answer.Nodes) != 1 || answer.Nodes[0].Address == "" || answer.Nodes[0].Revision == "" {
		t.Fatalf("create must return the one written node and its committed revision: %s", result.Body.String())
	}
	return answer
}

func requirementFrom(parent string) map[string]any {
	return map[string]any{"op": "create", "kind": "requirement", "under": parent, "text": "Retain ten rows after reload"}
}

func TestARequirementUnderAnAnsweredAskIsWrittenProposedForASession(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	answer := createConversationNode(t, r, r.asFirst, requirementFrom(parent))
	node := answer.Nodes[0]
	if node.State != "proposed" {
		t.Fatalf("the session's requirement has state %q, want proposed", node.State)
	}
	requireRefusedNaming(t, "refuse a requirement without an answered parent", conversationOperation(r.issue.Key, requirementFrom(conversationSource(t, r, false)), r.asFirst), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	var parentID string
	if err := r.database.Pool.QueryRow(t.Context(), `select to_id from graph_tuples where from_kind = 'requirement' and from_id = split_part($1,'/',4) and kind = 'part_of' and asserted`, node.Address).Scan(&parentID); err != nil {
		t.Fatalf("read stored requirement parent: %v", err)
	}
	if parent != "dispatch://ask/"+parentID {
		t.Fatalf("requirement parent %q, want %q", parentID, parent)
	}
}

func TestOnlyApproveScopeSettlesARequirementOrACheck(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	requirement := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0].Address
	check := createConversationNode(t, r, r.asFirst, map[string]any{
		"op": "create", "kind": "check", "under": parent, "serves": []string{requirement},
		"text": "Reload and count the rows", "fields": map[string]any{"negative_control": "Seed eleven visible rows"},
	}).Nodes[0].Address
	personToken := personalTokenOwnedBy(t, r.database, "alice", model.ScopePerson)
	for _, address := range []string{requirement, check} {
		path := statePath(r.issue.Key, address, "settle")
		requireRefusedNaming(t, "its session cannot settle", r.asFirst(http.MethodPost, path, nil), http.StatusForbidden, "SETTLE_NOT_PERMITTED")
		response := r.serve(brokerRequest(t, http.MethodPost, path, nil, "Bearer "+personToken, ""))
		requireRefusedNaming(t, "person scope alone cannot settle", response, http.StatusForbidden, "SETTLE_NOT_PERMITTED")
		if stored := storedNodeOf(t, r.database, address); stored.State != "proposed" {
			t.Fatalf("a refused settle changed %s to %q", address, stored.State)
		}
		if settled := r.asAlice(http.MethodPost, path, nil); settled.Code != http.StatusOK {
			t.Fatalf("Alice settles %s: %d %s", address, settled.Code, settled.Body.String())
		}
		if stored := storedNodeOf(t, r.database, address); stored.State != "settled" {
			t.Fatalf("Alice's settle left %s in %q", address, stored.State)
		}
	}
	delegated := personalTokenOwnedBy(t, r.database, "alice", model.ScopePerson, model.ScopeApprove)
	proposal := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0]
	delegatedPath := statePath(r.issue.Key, proposal.Address, "settle")
	request := brokerRequest(t, http.MethodPost, delegatedPath, nil, "Bearer "+delegated, "")
	if response := r.serve(request); response.Code != http.StatusOK {
		t.Fatalf("delegated approve could not settle the session's proposal: %d %s", response.Code, response.Body)
	}
	read := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("second session's read after delegated approve: %d %s", read.Code, read.Body)
	}
	nodes := decodeBody[struct{ Nodes []model.GraphNode }](t, read).Nodes
	if !slices.ContainsFunc(nodes, func(node model.GraphNode) bool {
		return node.Ref == proposal.Address && node.State == "settled" && node.Revision != "" && node.Revision != proposal.Revision
	}) {
		t.Fatalf("the second session did not see the delegated settlement at a new revision: %s", read.Body)
	}
}

func TestABeforeMergeCheckWithoutANegativeControlIsRefusedAtCreation(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	requirement := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0].Address
	for _, fields := range []map[string]any{nil, {"negative_control": " \t "}} {
		op := map[string]any{"op": "create", "kind": "check", "under": parent, "serves": []string{requirement}, "text": "Reload and count the rows"}
		if fields != nil {
			op["fields"] = fields
		}
		requireRefusedNaming(t, "refuse check creation without its control", conversationOperation(r.issue.Key, op, r.asFirst), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
	}
	var writes int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from graph_nodes where kind = 'check'`).Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("refused creates left %d check nodes, err=%v", writes, err)
	}
}

func TestAnEditWithoutApproveMakesASettledNodeProposed(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	if node.State != "settled" {
		t.Fatalf("the browser's requirement is %s; want settled", node.State)
	}
	edit := map[string]any{"op": "text", "node": node.Address, "revision": node.Revision, "text": "Retain nine rows after reload"}
	result := createConversationNode(t, r, r.asFirst, edit).Nodes[0]
	if result.State != "proposed" || result.Revision == node.Revision || result.Address != node.Address {
		t.Fatalf("editing left %+v, want the same node proposed at a new revision", result)
	}
}

func TestARevisionTakenBeforeASettleIsRefusedAfter(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	node := createConversationNode(t, r, r.asFirst, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	if settled := r.asAlice(http.MethodPost, statePath(r.issue.Key, node.Address, "settle"), nil); settled.Code != http.StatusOK {
		t.Fatalf("settle: %d %s", settled.Code, settled.Body.String())
	}
	edit := map[string]any{"op": "text", "node": node.Address, "revision": node.Revision, "text": "This stale edit needs to retry"}
	requireRefusedNaming(t, "stale edit", conversationOperation(r.issue.Key, edit, r.asFirst), http.StatusConflict, "NODE_CHANGED")
	if got := storedNodeOf(t, r.database, node.Address).State; got != "settled" {
		t.Fatalf("stale edit left %s, want settled", got)
	}
}

func TestAMoveChecksTheNewParentAgain(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	node := createConversationNode(t, r, r.asFirst, requirementFrom(source)).Nodes[0]
	unanswered := conversationSource(t, r, false)
	move := map[string]any{"op": "move", "node": node.Address, "under": unanswered, "revision": node.Revision}
	requireRefusedNaming(t, "unlicensed move", conversationOperation(r.issue.Key, move, r.asAlice), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	move["under"] = conversationSource(t, r, true)
	moved := createConversationNode(t, r, r.asAlice, move).Nodes[0]
	if moved.Address != node.Address || moved.Revision == node.Revision {
		t.Fatalf("move changed address or kept revision: %+v", moved)
	}
}

func TestOnlyItsAuthorOrAPersonDeletesAProposal(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	for _, mayDelete := range []sender{r.asFirst, r.asAlice} {
		node := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0]
		remove := map[string]any{"op": "delete", "node": node.Address, "revision": node.Revision}
		requireRefusedNaming(t, "different author cannot delete", conversationOperation(r.issue.Key, remove, r.asSecond), http.StatusForbidden, "DELETE_NOT_PERMITTED")
		if gone := createConversationNode(t, r, mayDelete, remove).Nodes[0]; gone.State != "gone" {
			t.Fatalf("authorized delete left %s, want gone", gone.State)
		}
	}
}

func TestAKindOtherThanRequirementOrCheckIsNotServed(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	create := requirementFrom(conversationSource(t, r, true))
	create["kind"] = "issue"
	requireRefusedNaming(t, "unserved kind", conversationOperation(r.issue.Key, create, r.asAlice), http.StatusBadRequest, "NODE_KIND_NOT_SERVED")
}

func TestAGoneNodeTakesNoOperation(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	node := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "delete", "node": node.Address})
	edit := map[string]any{"op": "text", "node": node.Address, "text": "Do not revive the gone node"}
	requireRefusedNaming(t, "gone node cannot change", conversationOperation(r.issue.Key, edit, r.asAlice), http.StatusConflict, "NODE_GONE")
}

func TestADoneIssueTakesNoOperation(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	if _, err := r.database.Pool.Exec(t.Context(), `update issues set status = 'done' where key = $1`, r.issue.Key); err != nil {
		t.Fatal(err)
	}
	requireRefusedNaming(t, "done issue cannot receive native authoring", conversationOperation(r.issue.Key, requirementFrom(parent), r.asFirst), http.StatusConflict, "ISSUE_CLOSED")
}

func TestNodeOperationsWriteOneGraphTransaction(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	before := graphTransactionIDs(t, r.database)
	response := r.asFirst(http.MethodPost, "/api/v2/issues/"+r.issue.Key+"/node-operations", map[string]any{
		"ops": []any{requirementFrom(parent), requirementFrom(parent)},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("create two nodes: %d %s", response.Code, response.Body.String())
	}
	after := slices.DeleteFunc(graphTransactionIDs(t, r.database), func(id string) bool { return slices.Contains(before, id) })
	nodes := decodeBody[conversationNodeAnswer](t, response).Nodes
	if len(after) != 1 || len(nodes) != 2 || nodes[0].Address == nodes[1].Address ||
		nodes[0].Revision != after[0] || nodes[1].Revision != after[0] {
		t.Fatalf("batch committed %d identities %v and answered %+v", len(after), after, nodes)
	}
}

func TestKeyedConversationOperationsReturnTheCommittedRevision(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	path := "/api/v2/issues/" + r.issue.Key + "/node-operations"
	send := func(key string, operation map[string]any) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodPost, path, map[string]any{"ops": []any{operation}}, "alice")
		request.Header.Set("Idempotency-Key", key)
		return r.serve(request)
	}
	check := func(response *httptest.ResponseRecorder) conversationNodeAnswer {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("keyed write: %d %s", response.Code, response.Body)
		}
		answer := decodeBody[conversationNodeAnswer](t, response)
		if len(answer.Nodes) != 1 {
			t.Fatalf("keyed write returned %d nodes", len(answer.Nodes))
		}
		node := answer.Nodes[0]
		var revision string
		err := r.database.Pool.QueryRow(t.Context(), `select last_transaction_id::text from graph_node_heads
			where kind='requirement' and id=split_part($1, '/', 4)`, node.Address).Scan(&revision)
		if err != nil || node.Revision == "" || revision != node.Revision {
			t.Fatalf("keyed write answered revision %q and committed %q: %v", node.Revision, revision, err)
		}
		return answer
	}
	created := check(send("create-conversation-node", requirementFrom(parent))).Nodes[0]
	edit := map[string]any{"op": "text", "node": created.Address, "revision": created.Revision, "text": "Keep only nine rows"}
	firstEdit := send("edit-conversation-node", edit)
	edited := check(firstEdit).Nodes[0]
	if created.Address != edited.Address || created.Revision == edited.Revision {
		t.Fatalf("edit changed address or retained revision: %+v to %+v", created, edited)
	}
	if again := send("edit-conversation-node", edit); again.Code != http.StatusOK || again.Body.String() != firstEdit.Body.String() {
		t.Fatalf("replaying the key returned %d %s, want the original answer %s", again.Code, again.Body, firstEdit.Body)
	}
}

func TestConversationReadLinksAProposedCheckToItsAnswerAndRequirement(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	requirement := createConversationNode(t, r, r.asFirst, requirementFrom(source)).Nodes[0]
	check := createConversationNode(t, r, r.asFirst, map[string]any{
		"op": "create", "kind": "check", "under": source, "serves": []string{requirement.Address},
		"text": "Check the saved row count", "fields": map[string]any{"negative_control": "Insert an eleventh row"},
	}).Nodes[0]
	for _, as := range []sender{r.asSecond, r.asAlice} {
		read := as(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
		if read.Code != http.StatusOK {
			t.Fatalf("linked read: %d %s", read.Code, read.Body)
		}
		structured := decodeBody[struct {
			Nodes []struct {
				Ref, State, Revision, Text string
				Serves                     []string
				Parent                     struct{ ID string }
				Fields                     map[string]string
			}
		}](t, read)
		if len(structured.Nodes) != 2 {
			t.Fatalf("linked read answered %d nodes, want requirement and check: %s", len(structured.Nodes), read.Body)
		}
		for _, held := range structured.Nodes {
			if held.Ref != check.Address {
				continue
			}
			if held.State != "proposed" || held.Revision != check.Revision || held.Text != "Check the saved row count" ||
				"dispatch://ask/"+held.Parent.ID != source || !slices.Equal(held.Serves, []string{requirement.Address}) ||
				held.Fields["negative_control"] != "Insert an eleventh row" {
				t.Fatalf("wrong linked check: %+v", held)
			}
		}
		if !slices.ContainsFunc(structured.Nodes, func(node struct {
			Ref, State, Revision, Text string
			Serves                     []string
			Parent                     struct{ ID string }
			Fields                     map[string]string
		}) bool {
			return node.Ref == check.Address
		}) {
			t.Fatalf("linked read omitted check %s", check.Address)
		}
	}
}

func TestRemovingAConstraintKeepsTheAuthoredRequirementAndReadsItsRemovedSource(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := r.posted(t, "create a project-visible constraint", "/constraints", r.asAlice, map[string]any{
		"standard": "Keep the retention limit documented", "reference": "Synthetic operating standard",
	})
	constraint := decodeBody[constraintRead](t, source)
	requirement := createConversationNode(t, r, r.asFirst, requirementFrom(constraint.Address)).Nodes[0]
	removed := r.asAlice(http.MethodPost, statePath(r.issue.Key, constraint.Address, "state"), map[string]any{"state": "gone"})
	if removed.Code != http.StatusOK {
		t.Fatalf("remove the source constraint: %d %s", removed.Code, removed.Body)
	}
	read := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read after removing the source: %d %s", read.Code, read.Body)
	}
	held := decodeBody[struct{ Nodes []model.GraphNode }](t, read).Nodes
	if len(held) != 1 || held[0].Ref != requirement.Address || held[0].State != "proposed" ||
		held[0].Parent == nil || !held[0].Parent.Removed || held[0].Parent.Ref != constraint.Address {
		t.Fatalf("removed source changed identity or lost its mark: %s", read.Body)
	}
}

func TestMovingACheckValidatesItsNewParentAndServesTogether(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	first := createConversationNode(t, r, r.asAlice, requirementFrom(source)).Nodes[0]
	second := createConversationNode(t, r, r.asAlice, requirementFrom(source)).Nodes[0]
	check := createConversationNode(t, r, r.asFirst, map[string]any{
		"op": "create", "kind": "check", "under": first.Address, "serves": []string{first.Address},
		"text": "Count rows", "fields": map[string]any{"negative_control": "Add a row"},
	}).Nodes[0]
	move := map[string]any{"op": "move", "node": check.Address, "revision": check.Revision, "under": second.Address}
	requireRefusedNaming(t, "a check cannot stand under an unserved requirement",
		conversationOperation(r.issue.Key, move, r.asFirst), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	move["serves"] = []string{second.Address}
	moved := createConversationNode(t, r, r.asFirst, move).Nodes[0]
	if moved.Address != check.Address || moved.Revision == check.Revision {
		t.Fatalf("moving a check returned %+v from %+v", moved, check)
	}
	read := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read moved check: %d %s", read.Code, read.Body)
	}
	held := decodeBody[struct{ Nodes []model.GraphNode }](t, read).Nodes
	if !slices.ContainsFunc(held, func(node model.GraphNode) bool {
		return node.Ref == check.Address && node.Parent != nil && node.Parent.Ref == second.Address &&
			slices.Equal(node.Serves, []string{second.Address})
	}) {
		t.Fatalf("move did not persist its whole placement: %s", read.Body)
	}
}
