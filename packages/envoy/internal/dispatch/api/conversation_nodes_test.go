package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestCanonicalCriterionKeepsRequirementsInTheSameExchange(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	create := map[string]any{
		"op": "create", "kind": "criterion", "under": source, "text": "Keep the order I chose.",
	}
	requireRefusedNaming(t, "a session cannot write the person's criterion",
		conversationOperation(r.issue.Key, create, r.asFirst), http.StatusBadRequest, "NODE_OPERATION_INPUT")
	criterion := createConversationNode(t, r, r.asAlice, create).Nodes[0]
	if criterion.State != "live" {
		t.Fatalf("the person's criterion is %q, want live", criterion.State)
	}
	first := createConversationNode(t, r, r.asFirst, requirementFrom(criterion.Address)).Nodes[0]
	second := createConversationNode(t, r, r.asFirst, requirementFrom(criterion.Address)).Nodes[0]
	check := createConversationNode(t, r, r.asFirst, map[string]any{
		"op": "create", "kind": "check", "under": first.Address,
		"serves": []string{first.Address, second.Address},
		"text": "Reload and compare the saved ordering",
		"fields": map[string]any{"negative_control": "Reverse the saved ordering"},
	}).Nodes[0]

	for _, as := range []sender{r.asAlice, r.asSecond} {
		read := as(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
		if read.Code != http.StatusOK {
			t.Fatalf("reopen the exchange: %d %s", read.Code, read.Body)
		}
		nodes := decodeBody[struct{ Nodes []model.GraphNode }](t, read).Nodes
		if len(nodes) != 4 {
			t.Fatalf("read %d nodes, want the criterion, two requirements and one shared check: %s", len(nodes), read.Body)
		}
		seen := make(map[string]bool, len(nodes))
		for _, node := range nodes {
			seen[node.Ref] = true
			if node.Parent == nil {
				t.Fatalf("reopened %s has no stored parent", node.Ref)
			}
			switch node.Ref {
			case criterion.Address:
				if node.Kind != "block" || node.Fields["type"] != "criterion" ||
					"dispatch://ask/"+node.Parent.ID != source || node.Text != "Keep the order I chose." ||
					len(node.MadeBy) != 1 || node.MadeBy[0].Kind != "user" || node.MadeBy[0].ID != "alice" {
					t.Fatalf("criterion identity or source changed on reload: %+v", node)
				}
			case first.Address, second.Address:
				if node.Parent.Ref != criterion.Address {
					t.Fatalf("requirement %s reopened under %s, want %s", node.Ref, node.Parent.Ref, criterion.Address)
				}
			case check.Address:
				if node.Parent.Ref != first.Address || len(node.Serves) != 2 ||
					!slices.Contains(node.Serves, first.Address) || !slices.Contains(node.Serves, second.Address) {
					t.Fatalf("the one shared check lost its placement or coverage: %+v", node)
				}
			default:
				t.Fatalf("unrelated node in reopened exchange: %s", node.Ref)
			}
		}
		for _, address := range []string{criterion.Address, first.Address, second.Address, check.Address} {
			if !seen[address] {
				t.Fatalf("reopened exchange omitted %s", address)
			}
		}
	}
	create["under"] = conversationSource(t, r, false)
	requireRefusedNaming(t, "criterion without a qualified exchange",
		conversationOperation(r.issue.Key, create, r.asAlice), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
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

func TestConversationStateRequiresTheReviewedRevisionAndAnOpenIssue(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	proposed := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0]
	edited := createConversationNode(t, r, r.asFirst, map[string]any{
		"op": "text", "node": proposed.Address, "text": "The reviewer did not see this wording",
	}).Nodes[0]
	settle := statePath(r.issue.Key, proposed.Address, "settle")
	requireRefusedNaming(t, "settle with stale revision", r.asAlice(http.MethodPost, settle, map[string]any{
		"revision": proposed.Revision,
	}), http.StatusConflict, "NODE_CHANGED")
	if state := storedNodeOf(t, r.database, proposed.Address).State; state != "proposed" {
		t.Fatalf("stale approval left %s", state)
	}
	if result := r.asAlice(http.MethodPost, settle, map[string]any{"revision": edited.Revision}); result.Code != http.StatusOK {
		t.Fatalf("settle the reviewed revision: %d %s", result.Code, result.Body)
	}
	reopen := statePath(r.issue.Key, proposed.Address, "state")
	requireRefusedNaming(t, "reopen with stale revision", r.asAlice(http.MethodPost, reopen, map[string]any{
		"state": "proposed", "revision": edited.Revision,
	}), http.StatusConflict, "NODE_CHANGED")
	second := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0]
	if _, err := r.database.Pool.Exec(t.Context(), `update issues set status = 'done' where key = $1`, r.issue.Key); err != nil {
		t.Fatal(err)
	}
	requireRefusedNaming(t, "settlement on a done issue",
		r.asAlice(http.MethodPost, statePath(r.issue.Key, second.Address, "settle"), nil),
		http.StatusConflict, "ISSUE_CLOSED")
	requireRefusedNaming(t, "reopen on a done issue", r.asAlice(http.MethodPost, reopen, map[string]any{
		"state": "proposed",
	}), http.StatusConflict, "ISSUE_CLOSED")
}

func TestConversationSelectionMustMatchTheLockedAnswerRevision(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	parent := conversationSource(t, r, true)
	ask := strings.TrimPrefix(parent, "dispatch://ask/")
	var answerAt time.Time
	if err := r.database.Pool.QueryRow(ctx, `select (answer->>'at')::timestamptz from asks where id=$1`, ask).Scan(&answerAt); err != nil {
		t.Fatal(err)
	}
	selection := func(quote string, occurrence int) map[string]any {
		op := requirementFrom(parent)
		op["selection"] = map[string]any{"quote": quote, "occurrence": occurrence, "answer_at": answerAt}
		return op
	}
	for _, bad := range []map[string]any{selection("Keep eight rows", 0), selection("Keep ten rows", 99), selection("**Keep**", 0)} {
		requireRefusedNaming(t, "a selected range must exist in the answer", conversationOperation(r.issue.Key, bad, r.asFirst),
			http.StatusBadRequest, "NODE_OPERATION_INPUT")
	}
	qualified := selection("Keep ten rows", 0)
	qualified["under"] = "dispatch://OTHER-1/ask/" + ask
	requireRefusedNaming(t, "an explicit issue qualifier must own the selected answer",
		conversationOperation(r.issue.Key, qualified, r.asFirst), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	ops := map[string]any{"ops": []any{selection("Keep ten rows", 0), selection("Keep eight rows", 0)}}
	requireRefusedNaming(t, "a failed second operation rolls back the first",
		r.asFirst(http.MethodPost, "/api/v2/issues/"+r.issue.Key+"/node-operations", ops),
		http.StatusBadRequest, "NODE_OPERATION_INPUT")
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `update asks set answer=answer || jsonb_build_object('text','Keep nine rows','at',clock_timestamp()+interval '1 second') where id=$1`, ask); err != nil {
		t.Fatal(err)
	}
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- conversationOperation(r.issue.Key, selection("Keep ten rows", 0), r.asFirst) }()
	storetest.WaitForLockWaiters(t, holder, 1)
	if _, err := holder.Exec(ctx, `set local lock_timeout = '1500ms'`); err != nil {
		t.Fatal(err)
	}
	if err := store.EnableGraphTransaction(holder, graphstore.WriterOf(model.Actor{Kind: "user", ID: "alice"})); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, holder, func(batch *store.WriteBatch) error {
		batch.RegisterGraphNode(graphstore.KindAsk, ask)
		batch.Queue("the catch-up writer opens its ask plan after holding the answer row", `select 1`)
		return nil
	}); err != nil {
		t.Fatalf("waiting authoring took the ask head before its answer row: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireRefusedNaming(t, "an edited answer refuses the previous selection", <-answer, http.StatusConflict, "NODE_CHANGED")
	var nodes, tuples int
	if err := r.database.Pool.QueryRow(ctx, `select (select count(*) from graph_nodes where kind='requirement'),
		(select count(*) from graph_tuples where from_kind='requirement')`).Scan(&nodes, &tuples); err != nil || nodes != 0 || tuples != 0 {
		t.Fatalf("refused selections left %d nodes and %d tuples: %v", nodes, tuples, err)
	}
}

func TestConversationCollectionChecksBoundLoginBeforePrivateIssueSight(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	node := createConversationNode(t, r, r.asFirst, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	read := "/api/v2/issues/" + r.issue.Key + "/conversation-nodes"
	alice, bob := "alice", "bob"
	if before := pressedAs(t, r.handler, http.MethodGet, read, nil, alice, &alice, ""); before.Code != http.StatusOK || !strings.Contains(before.Body.String(), node.Address) {
		t.Fatalf("Alice could not read the proposal with her own binding: %d %s", before.Code, before.Body)
	}
	makeConversationFixturePrivate(t, r.database)
	own := pressedAs(t, r.handler, http.MethodGet, read, nil, bob, &bob, "")
	requireRefusedNaming(t, "Bob cannot see the private issue", own, http.StatusNotFound, "ISSUE_NOT_FOUND")
	changed := pressedAs(t, r.handler, http.MethodGet, read, nil, bob, &alice, "")
	missing := pressedAs(t, r.handler, http.MethodGet, "/api/v2/issues/BRK-999999/conversation-nodes", nil, bob, &alice, "")
	requireRefusedNaming(t, "the stale binding is refused before the private issue is read", changed, http.StatusConflict, "LOGIN_CHANGED")
	if changed.Code != missing.Code || changed.Body.String() != missing.Body.String() {
		t.Errorf("the binding refusal distinguishes a private issue from a missing issue: %d %s and %d %s", changed.Code, changed.Body, missing.Code, missing.Body)
	}
}

func TestPrivateProjectRefusesReadingAndWritingConversationNodes(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	node := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0]
	read := "/api/v2/issues/" + r.issue.Key + "/conversation-nodes"
	if before := r.asSecond(http.MethodGet, read, nil); before.Code != http.StatusOK || !strings.Contains(before.Body.String(), node.Address) {
		t.Fatalf("the second credential did not see the public proposal: %d %s", before.Code, before.Body)
	}
	ctx := t.Context()
	privacy, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer privacy.Rollback(ctx)
	if err := store.LockOwner(ctx, privacy, store.ProjectOwner(brokerTestProject)); err != nil {
		t.Fatal(err)
	}
	racing := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		racing <- conversationOperation(r.issue.Key, requirementFrom(parent), r.asSecond)
	}()
	testwait.Until(t, "the authoring write to wait for the project owner lock", func() (int, bool) {
		select {
		case response := <-racing:
			t.Fatalf("authoring answered before the owner lock was released: %d %s", response.Code, response.Body)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, privacy)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting >= 1
	})
	if _, err := privacy.Exec(ctx, `with owner as (
		insert into people (email, member_kind) values ('outside-owner@example.test', 'full') returning email
	) update projects set owner=(select email from owner), visibility='private' where key=$1`, brokerTestProject); err != nil {
		t.Fatal(err)
	}
	if err := privacy.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	queued := <-racing
	fresh := conversationOperation(r.issue.Key, requirementFrom(parent), r.asSecond)
	requireRefusedNaming(t, "the typed write was queued behind the project becoming private",
		queued, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if queued.Code != fresh.Code || queued.Body.String() != fresh.Body.String() {
		t.Errorf("the queued refusal differs from the fresh refusal: %d %s; fresh: %d %s", queued.Code, queued.Body, fresh.Code, fresh.Body)
	}
	for _, response := range []*httptest.ResponseRecorder{
		r.asSecond(http.MethodGet, read, nil),
		conversationOperation(r.issue.Key, requirementFrom(parent), r.asSecond),
		r.asAlice(http.MethodPost, statePath(r.issue.Key, node.Address, "settle"), map[string]any{"revision": node.Revision}),
	} {
		if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), node.Address) {
			t.Fatalf("private typed node was exposed: %d %s", response.Code, response.Body)
		}
	}
	createDuplicateTestProject(t, r.handler, "PUB")
	open := requireCreatedIssue(t, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "PUB", "title": "A separate public issue"}, "alice"))
	var refusals []string
	for _, quote := range []string{"Keep ten rows", "Words absent from the answer"} {
		op := requirementFrom(parent)
		op["selection"] = map[string]any{"quote": quote, "occurrence": 0, "answer_at": time.Unix(1, 0).UTC()}
		response := conversationOperation(open.Key, op, r.asAlice)
		requireRefusedNaming(t, "a foreign private answer refuses before selection-dependent checks",
			response, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
		refusals = append(refusals, response.Body.String())
	}
	if refusals[0] != refusals[1] {
		t.Fatalf("source refusals differed for two selections: %q and %q", refusals[0], refusals[1])
	}
	standalone := uuid.NewString()
	if _, err := r.database.Pool.Exec(t.Context(), `insert into asks (id,artifact_id,author,question,state)
		values ($1,$2,'{"kind":"user","id":"alice"}','A document question','open')`, standalone, r.issue.PrimaryArtifactID); err != nil {
		t.Fatal(err)
	}
	requireRefusedNaming(t, "a document-only ask cannot be qualified as an issue answer",
		conversationOperation(open.Key, requirementFrom("dispatch://"+open.Key+"/ask/"+standalone), r.asAlice),
		http.StatusBadRequest, "NODE_NEEDS_SOURCE")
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

func TestAuthoredAncestorSourceAndServesRequireTheActingReader(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CHD", "parent": r.issue.Key, "title": "An authorized child issue"}, "alice"))
	parent := conversationSource(t, r, true)
	ask := strings.TrimPrefix(parent, "dispatch://ask/")
	var at time.Time
	if err := r.database.Pool.QueryRow(ctx, `select (answer->>'at')::timestamptz from asks where id=$1`, ask).Scan(&at); err != nil {
		t.Fatal(err)
	}
	requirement := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	selected := requirementFrom(parent)
	selected["selection"] = map[string]any{"quote": "Keep ten rows", "occurrence": 0, "answer_at": at}
	if created := conversationOperation(child.Key, selected, r.asAlice); created.Code != http.StatusOK {
		t.Fatalf("the parent is eligible and visible to Alice: %d %s", created.Code, created.Body)
	} else {
		node := decodeBody[conversationNodeAnswer](t, created).Nodes[0]
		seedExec(t, r.database, "a restricted reader with access to the child only", `
			insert into people (email, member_kind) values ('bob', 'restricted')
			on conflict (email) do update set member_kind = excluded.member_kind`)
		seedExec(t, r.database, "the child's access", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ('CHD', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
		read := "/api/v2/issues/" + child.Key + "/conversation-nodes"
		standalone := "/api/v1/references?to=" + url.QueryEscape(node.Address)
		for _, path := range []string{read, standalone} {
			full := dispatchRequest(t, r.handler, http.MethodGet, path, nil, "alice")
			if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "source_quote") {
				t.Fatalf("full reader did not see the authored selection at %s: %d %s", path, full.Code, full.Body)
			}
		}
		restricted := dispatchRequest(t, r.handler, http.MethodGet, read, nil, "bob")
		if restricted.Code != http.StatusOK || !strings.Contains(restricted.Body.String(), "Retain ten rows after reload") ||
			strings.Contains(restricted.Body.String(), "source_quote") || strings.Contains(restricted.Body.String(), ask) {
			t.Fatalf("restricted collection did not return only the derived wording: %d %s", restricted.Code, restricted.Body)
		}
		legacy := dispatchRequest(t, r.handler, http.MethodGet, standalone, nil, "bob")
		if legacy.Code != http.StatusForbidden || strings.Contains(legacy.Body.String(), node.Address) {
			t.Fatalf("legacy references must keep their restricted-reader denial: %d %s", legacy.Code, legacy.Body)
		}
		bob := model.BrowserActor("bob")
		viewer, err := access.Resolve(ctx, r.database.Pool, bob)
		if err != nil {
			t.Fatal(err)
		}
		bob.Viewer = &viewer
		sanitized, found, err := refs.Node(ctx, r.database.Pool, bob, graphstore.KindRequirement,
			strings.TrimPrefix(node.Address, "dispatch://requirement/"), true)
		if err != nil || !found || sanitized.Text != "Retain ten rows after reload" || sanitized.Parent != nil {
			t.Fatalf("shared node reader returned %+v, found=%t: %v", sanitized, found, err)
		}
		for field := range sanitized.Fields {
			if strings.HasPrefix(field, "source_") {
				t.Fatalf("shared node reader exposed %s without its parent", field)
			}
		}
		asBob := func(method, path string, data any) *httptest.ResponseRecorder {
			return dispatchRequest(t, r.handler, method, path, data, "bob")
		}
		for _, op := range []map[string]any{
			requirementFrom(parent), selected,
			{"op": "move", "node": node.Address, "under": parent},
			{"op": "set", "node": node.Address, "serves": []string{requirement.Address}},
			{"op": "create", "kind": "check", "text": "Observe the inherited rows", "serves": []string{requirement.Address},
				"fields": map[string]any{"negative_control": "Insert an extra row"}},
		} {
			requireRefusedNaming(t, "the acting reader cannot assert a hidden ancestor target", conversationOperation(child.Key, op, asBob),
				http.StatusBadRequest, "NODE_NEEDS_SOURCE")
		}
	}
}

func TestPersonalTokenDeletesOnlyItsOwnProposal(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	path := "/api/v2/issues/" + r.issue.Key + "/node-operations"
	first := personalTokenOwnedBy(t, r.database, "alice")
	second := personalTokenOwnedBy(t, r.database, "alice")
	send := func(token, session string, op map[string]any) *httptest.ResponseRecorder {
		body := map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "ops": []any{op}}
		return r.serve(brokerRequest(t, http.MethodPost, path, body, "Bearer "+token, ""))
	}
	const original = "unproved-authoring-session"
	response := send(first, original, requirementFrom(parent))
	if response.Code != http.StatusOK {
		t.Fatalf("the personal token could not create a proposal: %d %s", response.Code, response.Body)
	}
	node := decodeBody[conversationNodeAnswer](t, response).Nodes[0]
	remove := map[string]any{"op": "delete", "node": node.Address}
	requireRefusedNaming(t, "a second token cannot claim the original session", send(second, original, remove),
		http.StatusForbidden, "DELETE_NOT_PERMITTED")
	if result := send(first, "separate-unproved-session", remove); result.Code != http.StatusOK {
		t.Fatalf("the authenticated token could not delete its own proposal: %d %s", result.Code, result.Body)
	}
}

func makeConversationFixturePrivate(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "make the original project private to another owner", `
		with owner as (
			insert into people (email, member_kind) values ('outside-owner@example.test', 'full')
			returning email
		) update projects set owner=(select email from owner), visibility='private' where key='BRK'`)
}

func TestConversationStateRechecksAccessAfterWaitingForTheGraph(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"settle", "reopen"} {
		t.Run(action, func(t *testing.T) {
			r := newSettleRig(t)
			ctx := t.Context()
			node := createConversationNode(t, r, r.asFirst, requirementFrom(conversationSource(t, r, true))).Nodes[0]
			if action == "reopen" {
				settled := r.asAlice(http.MethodPost, statePath(r.issue.Key, node.Address, "settle"), map[string]any{"revision": node.Revision})
				if settled.Code != http.StatusOK {
					t.Fatalf("prepare a settled proposal: %d %s", settled.Code, settled.Body)
				}
			}
			before := storedNodeOf(t, r.database, node.Address)
			holder, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			id := strings.TrimPrefix(node.Address, "dispatch://requirement/")
			var revision string
			if err := holder.QueryRow(ctx, `select last_transaction_id::text from graph_node_heads
				where kind='requirement' and id=$1 for update`, id).Scan(&revision); err != nil {
				t.Fatal(err)
			}
			path := statePath(r.issue.Key, node.Address, "settle")
			input := map[string]any{"revision": revision}
			if action == "reopen" {
				path = statePath(r.issue.Key, node.Address, "state")
				input["state"] = "proposed"
			}
			racing := make(chan *httptest.ResponseRecorder, 1)
			go func() { racing <- r.asAlice(http.MethodPost, path, input) }()
			testwait.Until(t, "the state write to queue behind the graph head", func() (int, bool) {
				select {
				case early := <-racing:
					t.Fatalf("state write answered before the graph head was released: %d %s", early.Code, early.Body)
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting == 1
			})
			makeConversationFixturePrivate(t, r.database)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			held := <-racing
			fresh := r.asAlice(http.MethodPost, path, input)
			requireRefusedNaming(t, "a fresh request cannot see the private proposal", fresh, http.StatusNotFound, "ISSUE_NOT_FOUND")
			after := storedNodeOf(t, r.database, node.Address)
			if held.Code != fresh.Code || held.Body.String() != fresh.Body.String() || after.State != before.State {
				t.Fatalf("queued %s answered %d %s and left state %s; want 404 and unchanged %s", action, held.Code, held.Body, after.State, before.State)
			}
		})
	}
}

func TestConversationStateHidesClosedAndGoneTargetsAfterAccessIsLost(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct{ state, code string }{
		{"closed", "ISSUE_CLOSED"},
		{"gone", "NODE_GONE"},
	} {
		t.Run(scenario.state, func(t *testing.T) {
			r := newSettleRig(t)
			ctx := t.Context()
			node := createConversationNode(t, r, r.asFirst, requirementFrom(conversationSource(t, r, true))).Nodes[0]
			if scenario.state == "gone" {
				createConversationNode(t, r, r.asAlice, map[string]any{"op": "delete", "node": node.Address})
			} else {
				seedExec(t, r.database, "close the issue", `update issues set status='done' where key='BRK-1'`)
			}
			path := statePath(r.issue.Key, node.Address, "settle")
			control := r.asAlice(http.MethodPost, path, nil)
			if !strings.Contains(control.Body.String(), `"`+scenario.code+`"`) {
				t.Fatalf("visible target returned %d %s, want %s", control.Code, control.Body, scenario.code)
			}
			holder, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.IssueOwner(r.issue.Key)); err != nil {
				t.Fatal(err)
			}
			racing := make(chan *httptest.ResponseRecorder, 1)
			go func() { racing <- r.asAlice(http.MethodPost, path, nil) }()
			storetest.WaitForLockWaiters(t, holder, 1)
			makeConversationFixturePrivate(t, r.database)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			held := <-racing
			fresh := r.asAlice(http.MethodPost, path, nil)
			requireRefusedNaming(t, "a fresh request cannot see the issue", fresh, http.StatusNotFound, "ISSUE_NOT_FOUND")
			if held.Code != fresh.Code || held.Body.String() != fresh.Body.String() {
				t.Fatalf("queued request exposed %s: %d %s; fresh %d %s", scenario.state, held.Code, held.Body, fresh.Code, fresh.Body)
			}
		})
	}
}

func TestConversationSelectionCannotProbeAPublicAncestorAfterGrantRevocation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	r := newSettleRigOn(t, testServerOptions{store: storetest.TracedStore(t, database, gate)})
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CHD", "parent": r.issue.Key, "title": "A public child"}, "alice"))
	parent := conversationSource(t, r, true)
	seedExec(t, database, "restrict Bob to two public project grants", `
		insert into people (email, member_kind) values ('bob', 'restricted')
		on conflict (email) do update set member_kind='restricted'`)
	seedExec(t, database, "grant Bob access to both projects", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('CHD','person','bob','{"kind":"user","id":"alice"}'),
		       ('BRK','person','bob','{"kind":"user","id":"alice"}')`)
	op := requirementFrom(parent)
	op["selection"] = map[string]any{"quote": "Do not expose the answer", "occurrence": 0, "answer_at": time.Unix(1, 0).UTC()}
	asBob := func(method, path string, input any) *httptest.ResponseRecorder {
		return dispatchRequest(t, r.handler, method, path, input, "bob")
	}
	var answerAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select (answer->>'at')::timestamptz from asks where id=$1`,
		strings.TrimPrefix(parent, "dispatch://ask/")).Scan(&answerAt); err != nil {
		t.Fatal(err)
	}
	visible := requirementFrom(parent)
	visible["selection"] = map[string]any{"quote": "Keep ten rows", "occurrence": 0, "answer_at": answerAt}
	childRig := r
	childRig.issue.Key = child.Key
	written := createConversationNode(t, childRig, asBob, visible).Nodes[0]
	if node := storedNodeOf(t, database, written.Address); node.Project != "CHD" {
		t.Fatalf("the still-authorized selection wrote to %q, want CHD", node.Project)
	}
	requireRefusedNaming(t, "before revocation Bob reaches the quote revision check",
		conversationOperation(child.Key, op, asBob), http.StatusConflict, "NODE_CHANGED")
	var revoked bool
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "select a.answer from asks a join issues i")
	}, func(_ context.Context, _ *pgx.Conn) {
		seedExec(t, database, "revoke only the public ancestor grant", `
			delete from project_access where project_key='BRK' and principal_kind='person' and principal='bob'`)
		revoked = true
	})
	racing := conversationOperation(child.Key, op, asBob)
	if !revoked {
		t.Fatal("did not revoke the grant at the answer read")
	}
	fresh := conversationOperation(child.Key, op, asBob)
	requireRefusedNaming(t, "after revocation Bob cannot probe the answer", fresh, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	if racing.Code != fresh.Code || racing.Body.String() != fresh.Body.String() {
		t.Fatalf("queued request exposed the answer: %d %s; fresh %d %s", racing.Code, racing.Body, fresh.Code, fresh.Body)
	}
}

func TestConversationSelectionCannotProbeAnAncestorThatJustBecamePrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	r := newSettleRigOn(t, testServerOptions{store: storetest.TracedStore(t, database, gate)})
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CHD", "parent": r.issue.Key, "title": "A public child"}, "alice"))
	parent := conversationSource(t, r, true)
	ask := strings.TrimPrefix(parent, "dispatch://ask/")
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select (answer->>'at')::timestamptz from asks where id=$1`, ask).Scan(&at); err != nil {
		t.Fatal(err)
	}
	op := requirementFrom(parent)
	op["selection"] = map[string]any{"quote": "Unseen answer text", "occurrence": 0, "answer_at": at}
	requireRefusedNaming(t, "the public source answers the quote check", conversationOperation(child.Key, op, r.asAlice),
		http.StatusBadRequest, "NODE_OPERATION_INPUT")
	var switched bool
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "select a.answer from asks a join issues i")
	}, func(_ context.Context, _ *pgx.Conn) {
		makeConversationFixturePrivate(t, database)
		switched = true
	})
	racing := conversationOperation(child.Key, op, r.asAlice)
	if !switched {
		t.Fatal("the ancestor did not turn private before the answer query")
	}
	fresh := conversationOperation(child.Key, op, r.asAlice)
	requireRefusedNaming(t, "a new request cannot see the private source", fresh, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	if racing.Code != fresh.Code || racing.Body.String() != fresh.Body.String() {
		t.Fatalf("the in-flight request exposed a different answer: %d %s; fresh request: %d %s", racing.Code, racing.Body, fresh.Code, fresh.Body)
	}
}

func TestConversationCheckRetainsItsVisibleRemovedServedRequirement(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	requirement := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CHD", "parent": r.issue.Key, "title": "A check in another project"}, "alice"))
	childRig := r
	childRig.issue.Key = child.Key
	check := createConversationNode(t, childRig, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": parent, "serves": []string{requirement.Address},
		"text": "Count the visible rows", "fields": map[string]any{"negative_control": "Add a row"},
	}).Nodes[0]
	deleteResult := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "delete", "node": requirement.Address, "revision": requirement.Revision,
	}).Nodes[0]
	if deleteResult.State != "gone" {
		t.Fatalf("delete returned %+v", deleteResult)
	}
	paths := []string{
		"/api/v2/issues/" + child.Key + "/conversation-nodes",
		"/api/v1/references?to=" + url.QueryEscape(check.Address),
	}
	for _, path := range paths {
		held := r.asAlice(http.MethodGet, path, nil)
		if held.Code != http.StatusOK || !strings.Contains(held.Body.String(), check.Address) ||
			!strings.Contains(held.Body.String(), `"serves":["`+requirement.Address+`"]`) ||
			!strings.Contains(held.Body.String(), `"removed_serves":["`+requirement.Address+`"]`) {
			t.Errorf("the check lost its removed served requirement at %s: %d %s", path, held.Code, held.Body)
		}
	}
	makeConversationFixturePrivate(t, r.database)
	for _, path := range paths {
		held := r.asAlice(http.MethodGet, path, nil)
		if held.Code != http.StatusOK || !strings.Contains(held.Body.String(), check.Address) ||
			strings.Contains(held.Body.String(), requirement.Address) || strings.Contains(held.Body.String(), "removed_serves") {
			t.Errorf("the check exposed the private removed requirement at %s: %d %s", path, held.Code, held.Body)
		}
	}
}

func TestConversationSelectionRequiresAnExplicitOccurrence(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	var at time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `select (answer->>'at')::timestamptz from asks where id=$1`,
		strings.TrimPrefix(parent, "dispatch://ask/")).Scan(&at); err != nil {
		t.Fatal(err)
	}
	for _, variant := range []string{"absent", "null", "zero"} {
		t.Run(variant, func(t *testing.T) {
			op := requirementFrom(parent)
			selection := map[string]any{"quote": "Keep ten rows", "answer_at": at}
			if variant == "zero" {
				selection["occurrence"] = 0
			} else if variant == "null" {
				selection["occurrence"] = nil
			}
			op["selection"] = selection
			if variant == "zero" {
				createConversationNode(t, r, r.asAlice, op)
				return
			}
			requireRefusedNaming(t, "a source range needs an explicit occurrence", conversationOperation(r.issue.Key, op, r.asAlice),
				http.StatusBadRequest, "NODE_OPERATION_INPUT")
		})
	}
}

func TestConversationOrdinaryWritesRecheckEveryTargetAfterThePlanWait(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CHD", "parent": r.issue.Key, "title": "A public child"}, "alice"))
	ancestorAsk := conversationSource(t, r, true)
	ancestorRequirement := createConversationNode(t, r, r.asAlice, requirementFrom(ancestorAsk)).Nodes[0].Address
	childRig := r
	childRig.issue.Key = child.Key
	childAsk := conversationSource(t, childRig, true)
	childRequirement := createConversationNode(t, childRig, r.asAlice, requirementFrom(childAsk)).Nodes[0].Address
	seedExec(t, r.database, "restrict Bob to public projects with grants", `
		insert into people (email, member_kind) values ('bob', 'restricted')
		on conflict (email) do update set member_kind='restricted'`)
	seedExec(t, r.database, "grant Bob the child project", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('CHD','person','bob','{"kind":"user","id":"alice"}')`)
	asBob := func(method, path string, input any) *httptest.ResponseRecorder {
		return dispatchRequest(t, r.handler, method, path, input, "bob")
	}
	heldCheck := createConversationNode(t, childRig, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": childAsk, "text": "Count rows from the child",
		"serves": []string{childRequirement}, "fields": map[string]any{"negative_control": "Add a row"},
	}).Nodes[0]
	graphWrites := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := r.database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where from_kind in ('requirement','check')`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	for _, scenario := range []struct {
		name, kind, ref string
		op              map[string]any
	}{
		{"source without selection", "ask", ancestorAsk, requirementFrom(ancestorAsk)},
		{"second served requirement", "requirement", ancestorRequirement, map[string]any{
			"op": "create", "kind": "check", "under": childAsk, "text": "Count both requirements",
			"serves": []string{childRequirement, ancestorRequirement},
			"fields": map[string]any{"negative_control": "Add a row"},
		}},
		{"move to the ancestor answer", "ask", ancestorAsk, map[string]any{
			"op": "move", "node": childRequirement, "under": ancestorAsk,
		}},
		{"set served requirements", "requirement", ancestorRequirement, map[string]any{
			"op": "set", "node": heldCheck.Address, "serves": []string{childRequirement, ancestorRequirement},
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			seedExec(t, r.database, "grant Bob the public ancestor", `
				insert into project_access (project_key, principal_kind, principal, added_by)
				values ('BRK','person','bob','{"kind":"user","id":"alice"}')`)
			if scenario.op["op"] == "create" {
				createConversationNode(t, childRig, asBob, scenario.op)
			}
			before := graphWrites(t)
			holder, err := r.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			var head string
			if err := holder.QueryRow(ctx, `select last_transaction_id::text from graph_node_heads
				where kind=$1 and id=$2 for update`, scenario.kind,
				strings.TrimPrefix(scenario.ref, "dispatch://"+scenario.kind+"/")).Scan(&head); err != nil {
				t.Fatal(err)
			}
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- conversationOperation(child.Key, scenario.op, asBob) }()
			testwait.Until(t, "authoring to queue at the ancestor's graph head", func() (int, bool) {
				select {
				case early := <-answer:
					t.Fatalf("write answered before the held target was released: %d %s", early.Code, early.Body)
				default:
				}
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting == 1
			})
			seedExec(t, r.database, "revoke only the public ancestor", `
				delete from project_access where project_key='BRK' and principal_kind='person' and principal='bob'`)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			held := <-answer
			fresh := conversationOperation(child.Key, scenario.op, asBob)
			requireRefusedNaming(t, "a fresh request cannot use the ancestor", fresh, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
			if held.Code != fresh.Code || held.Body.String() != fresh.Body.String() {
				t.Fatalf("queued write returned %d %s; fresh write returned %d %s", held.Code, held.Body, fresh.Code, fresh.Body)
			}
			if after := graphWrites(t); after != before {
				t.Errorf("refused writes changed the tuple count from %d to %d", before, after)
			}
		})
	}
}

func TestConversationReadsHideTheAddressedPrivateNode(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	parent := conversationSource(t, r, true)
	const privateText = "The address alone must not expose these words"
	requirementOp := requirementFrom(parent)
	requirementOp["text"] = privateText
	requirement := createConversationNode(t, r, r.asFirst, requirementOp).Nodes[0]
	check := createConversationNode(t, r, r.asFirst, map[string]any{
		"op": "create", "kind": "check", "under": parent, "text": privateText,
		"serves": []string{requirement.Address}, "fields": map[string]any{"negative_control": "Add a row"},
	}).Nodes[0]
	var paths []string
	for _, node := range []struct{ kind, address string }{
		{"requirement", requirement.Address}, {"check", check.Address},
	} {
		paths = append(paths, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes?kind="+node.kind)
		for _, version := range []string{"v1", "v2"} {
			for _, direction := range []string{"to", "from"} {
				path := "/api/" + version + "/references?" + direction + "=" + url.QueryEscape(node.address)
				paths = append(paths, path)
				if version == "v1" {
					paths = append(paths, path+"&view=node")
				}
			}
		}
	}
	for _, path := range paths {
		visible := r.asAlice(http.MethodGet, path, nil)
		if visible.Code != http.StatusOK || !strings.Contains(visible.Body.String(), privateText) {
			t.Errorf("visible %s returned %d %s", path, visible.Code, visible.Body)
		}
	}
	requirementBefore := storedNodeOf(t, r.database, requirement.Address)
	checkBefore := storedNodeOf(t, r.database, check.Address)
	makeConversationFixturePrivate(t, r.database)
	for _, path := range paths {
		hidden := r.asAlice(http.MethodGet, path, nil)
		code := "NOT_FOUND"
		if strings.Contains(path, "/conversation-nodes?") {
			code = "ISSUE_NOT_FOUND"
		}
		if hidden.Code != http.StatusNotFound || !strings.Contains(hidden.Body.String(), `"`+code+`"`) ||
			strings.Contains(hidden.Body.String(), privateText) {
			t.Errorf("hidden %s returned %d %s, want %s", path, hidden.Code, hidden.Body, code)
		}
	}
	for _, address := range []string{requirement.Address, check.Address} {
		requireRefusedNaming(t, "the hidden node cannot be moved", conversationOperation(r.issue.Key,
			map[string]any{"op": "move", "node": address, "under": parent}, r.asAlice), http.StatusNotFound, "ISSUE_NOT_FOUND")
		requireRefusedNaming(t, "the hidden node cannot be settled",
			r.asAlice(http.MethodPost, statePath(r.issue.Key, address, "settle"), nil), http.StatusNotFound, "ISSUE_NOT_FOUND")
	}
	if node := storedNodeOf(t, r.database, requirement.Address); node.State != requirementBefore.State {
		t.Errorf("hidden requirement changed state to %s", node.State)
	}
	if node := storedNodeOf(t, r.database, check.Address); node.State != checkBefore.State {
		t.Errorf("hidden check changed state to %s", node.State)
	}
}

func TestConversationReferenceKeepsItsExcerptWhenWholeTextTimesOut(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			gate := storetest.NewStatementGate()
			r := newSettleRigOn(t, testServerOptions{
				store: storetest.TracedStore(t, database, gate), testHooks: true,
			})
			plan := createIssueDocument(t, r.handler, r.issue.Key, "plan.md", ":::plan_task{#rows}\nKeep the rows.\n:::\n")
			const cut = "- [x] <!-- -->"
			seeded := r.asAlice(http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/_test/block-cut",
				map[string]any{"block_id": "rows", "excerpt": cut, "text": taskFormTask})
			if seeded.Code != http.StatusOK {
				t.Fatalf("seed the visible plan task's excerpt: %d %s", seeded.Code, seeded.Body)
			}
			source := conversationSource(t, r, true)
			op := requirementFrom(source)
			op["serves"] = []string{"dispatch://" + r.issue.Key + "/artifact/plan-md#b-rows"}
			node := createConversationNode(t, r, r.asAlice, op).Nodes[0]
			seedExec(t, database, "make a slow relation for the optional excerpt query", `
				create schema slow_excerpt;
				create view slow_excerpt.document_block_texts as
				select artifact_id, block_id, version, text
				from public.document_block_texts cross join pg_sleep(3)`)
			path := "/api/" + version + "/references?kind=serves&from=" + url.QueryEscape(node.Address)
			read := func() graphExcerptRead {
				t.Helper()
				response := treesRequest(t, r.handler, path, true)
				answer := decodeBody[struct {
					Edges []graphEdgeRead `json:"edges"`
					Items []graphEdgeRead `json:"items"`
				}](t, response)
				edges := answer.Edges
				if version == "v2" {
					edges = answer.Items
				}
				if len(edges) != 1 || edges[0].Kind != "serves" ||
					edges[0].Excerpt == nil || edges[0].Excerpt.BlockID != "rows" {
					t.Fatalf("expected the served plan task and its excerpt: %s", response.Body)
				}
				return *edges[0].Excerpt
			}
			requireExcerptDrawing(t, "with the whole plan task available", read(), cut, true, []int{6}, 0)

			var slowed bool
			gate.Arm(func(query pgx.TraceQueryStartData) bool {
				return strings.Contains(query.SQL, "select d.node_id, d.artifact_id::text, d.block_id, held.text")
			}, func(ctx context.Context, conn *pgx.Conn) {
				if _, err := conn.PgConn().Exec(ctx, `set local search_path = slow_excerpt, public`).ReadAll(); err != nil {
					t.Fatalf("use the slow relation for the whole-text query: %v", err)
				}
				slowed = true
			})
			requireExcerptDrawing(t, "with the whole plan task timed out", read(), cut, true, nil, 0)
			if !slowed {
				t.Fatal("the fixture never reached the whole-text query")
			}
		})
	}
}

func TestConversationReferenceRechecksTheReaderWhenTheNodeLoads(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			gate := storetest.NewStatementGate()
			r := newSettleRigOn(t, testServerOptions{store: storetest.TracedStore(t, database, gate)})
			parent := conversationSource(t, r, true)
			node := createConversationNode(t, r, r.asFirst, requirementFrom(parent)).Nodes[0]
			path := "/api/" + version + "/references?to=" + url.QueryEscape(node.Address)
			before := r.asAlice(http.MethodGet, path, nil)
			if before.Code != http.StatusOK || !strings.Contains(before.Body.String(), "Retain ten rows after reload") {
				t.Fatalf("the public source did not load: %d %s", before.Code, before.Body)
			}
			var revoked bool
			gate.Arm(func(query pgx.TraceQueryStartData) bool {
				return strings.Contains(query.SQL, "select held.id, held.made_by, held.made_at, held.state, held.visibility")
			}, func(_ context.Context, _ *pgx.Conn) {
				makeConversationFixturePrivate(t, database)
				revoked = true
			})
			held := r.asAlice(http.MethodGet, path, nil)
			if !revoked {
				t.Fatal("the project did not change before the query that reads the addressed node")
			}
			fresh := r.asAlice(http.MethodGet, path, nil)
			requireRefusedNaming(t, "a fresh read cannot see the private address", fresh, http.StatusNotFound, "NOT_FOUND")
			if held.Code != fresh.Code || held.Body.String() != fresh.Body.String() {
				t.Errorf("in-flight read returned %d %s; fresh read returned %d %s", held.Code, held.Body, fresh.Code, fresh.Body)
			}
			absent := uuid.NewString()
			id := strings.TrimPrefix(node.Address, "dispatch://requirement/")
			missingPath := strings.Replace(path, id, absent, 1)
			missing := r.asAlice(http.MethodGet, missingPath, nil)
			requireRefusedNaming(t, "an unknown address gets the same refusal", missing, http.StatusNotFound, "NOT_FOUND")
			if strings.ReplaceAll(fresh.Body.String(), id, absent) != missing.Body.String() {
				t.Errorf("the refusal exposes whether the node exists: hidden %s; missing %s", fresh.Body, missing.Body)
			}
		})
	}
}

func TestConversationOutgoingReferencesHideAPrivateAncestor(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CHD", "parent": r.issue.Key, "title": "Public child"}, "alice"))
	rChild := r
	rChild.issue.Key = child.Key
	ancestorAsk := conversationSource(t, r, true)
	ancestorID := strings.TrimPrefix(ancestorAsk, "dispatch://ask/")
	requirement := createConversationNode(t, rChild, r.asAlice, requirementFrom(ancestorAsk)).Nodes[0]
	check := createConversationNode(t, rChild, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": ancestorAsk, "serves": []string{requirement.Address},
		"text": "Count rows", "fields": map[string]any{"negative_control": "Add one"},
	}).Nodes[0]
	var paths []string
	for _, version := range []string{"v1", "v2"} {
		for _, address := range []string{requirement.Address, check.Address} {
			paths = append(paths, "/api/"+version+"/references?from="+url.QueryEscape(address))
		}
	}
	for _, path := range paths {
		visible := r.asAlice(http.MethodGet, path, nil)
		if visible.Code != http.StatusOK || !strings.Contains(visible.Body.String(), ancestorID) {
			t.Errorf("the visible ancestor was not returned for %s: %d %s", path, visible.Code, visible.Body)
		}
	}
	makeConversationFixturePrivate(t, r.database)
	for _, path := range paths {
		hidden := r.asAlice(http.MethodGet, path, nil)
		if hidden.Code != http.StatusOK || strings.Contains(hidden.Body.String(), ancestorID) {
			t.Errorf("the public child revealed the private ancestor at %s: %d %s", path, hidden.Code, hidden.Body)
		}
	}
}

func TestConversationReferenceCannotMixAPublicNodeWithLaterPrivateFields(t *testing.T) {
	t.Parallel()
	for _, query := range []struct {
		name, version, view  string
		throughAsk, proposed bool
	}{
		{"v1", "v1", "&view=node", false, false},
		{"v2", "v2", "", false, false},
		{"v1 through the ask", "v1", "&kind=part_of", true, false},
		{"v2 through the ask", "v2", "&kind=part_of", true, false},
		{"v1 proposed list", "v1", "", false, true},
	} {
		t.Run(query.name, func(t *testing.T) {
			database := storetest.Open(t)
			gate := storetest.NewStatementGate()
			r := newSettleRigOn(t, testServerOptions{store: storetest.TracedStore(t, database, gate)})
			sourceRig := r
			if query.throughAsk {
				createDuplicateTestProject(t, r.handler, "PUB")
				source := requireCreatedIssue(t, r.asAlice(http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "PUB", "title": "A public conversation"}))
				child := requireCreatedIssue(t, r.asAlice(http.MethodPost, "/api/v1/issues",
					map[string]any{"project": brokerTestProject, "parent": source.Key, "title": "A reviewable check"}))
				sourceRig.issue.Key, r.issue.Key = source.Key, child.Key
			}
			parent := conversationSource(t, sourceRig, true)
			requirement := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
			checkAuthor := r.asAlice
			if query.proposed {
				checkAuthor = r.asFirst
			}
			check := createConversationNode(t, r, checkAuthor, map[string]any{
				"op": "create", "kind": "check", "under": parent, "serves": []string{requirement.Address},
				"text": "Count rows", "fields": map[string]any{"negative_control": "Public condition"},
			}).Nodes[0]
			const privateCondition = "Condition added after access was revoked"
			address := check.Address
			if query.throughAsk {
				address = "dispatch://" + sourceRig.issue.Key + "/ask/" + strings.TrimPrefix(parent, "dispatch://ask/")
			}
			path := "/api/" + query.version + "/references?to=" + url.QueryEscape(address) + query.view
			if query.proposed {
				path = "/api/v1/issues/" + r.issue.Key + "/proposed"
			}
			before := r.asAlice(http.MethodGet, path, nil)
			if before.Code != http.StatusOK || !strings.Contains(before.Body.String(), "Public condition") {
				t.Fatalf("the public fields were not returned: %d %s", before.Code, before.Body)
			}
			var changed bool
			gate.Arm(func(data pgx.TraceQueryStartData) bool {
				return strings.Contains(data.SQL, "select node.kind,node.id,value.kind,value.to_id")
			}, func(_ context.Context, _ *pgx.Conn) {
				makeConversationFixturePrivate(t, database)
				seedExec(t, database, "allow Bob to edit the now-private fixture", `
					insert into project_access (project_key, principal_kind, principal, added_by)
					values ('BRK','person','bob','{"kind":"user","id":"bob"}')`)
				requireChanged := conversationOperation(r.issue.Key, map[string]any{
					"op": "set", "node": check.Address, "fields": map[string]any{"negative_control": privateCondition},
				}, func(method, path string, body any) *httptest.ResponseRecorder {
					return dispatchRequest(t, r.handler, method, path, body, "bob")
				})
				if requireChanged.Code != http.StatusOK {
					t.Fatalf("the authorized private edit failed: %d %s", requireChanged.Code, requireChanged.Body)
				}
				changed = true
			})
			read := r.asAlice(http.MethodGet, path, nil)
			if !changed {
				t.Fatal("the private value was not committed before the field query")
			}
			if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "Public condition") ||
				strings.Contains(read.Body.String(), privateCondition) {
				t.Errorf("the admitted response did not use the original view: %d %s", read.Code, read.Body)
			}
			fresh := r.asAlice(http.MethodGet, path, nil)
			if query.throughAsk {
				if fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), check.Address) ||
					strings.Contains(fresh.Body.String(), privateCondition) {
					t.Errorf("the public ask exposed a now-private check: %d %s", fresh.Code, fresh.Body)
				}
			} else if query.proposed {
				requireRefusedNaming(t, "a fresh request cannot read the private proposal list", fresh, http.StatusNotFound, "ISSUE_NOT_FOUND")
			} else {
				requireRefusedNaming(t, "a fresh request cannot read the private check", fresh, http.StatusNotFound, "NOT_FOUND")
			}
		})
	}
}

func TestConversationMoveLosesDestinationAccessWhileWaitingForTheGraph(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	parent := conversationSource(t, r, true)
	moved := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	alternative := conversationSource(t, r, true)
	var targetRevision string
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := holder.QueryRow(ctx, `select last_transaction_id::text from graph_node_heads
		where kind='ask' and id=$1 for update`, strings.TrimPrefix(alternative, "dispatch://ask/")).Scan(&targetRevision); err != nil {
		t.Fatal(err)
	}
	write := map[string]any{"op": "move", "node": moved.Address, "under": alternative, "revision": moved.Revision}
	waiting := make(chan *httptest.ResponseRecorder, 1)
	go func() { waiting <- conversationOperation(r.issue.Key, write, r.asAlice) }()
	testwait.Until(t, "the move to wait on its new source", func() (int, bool) {
		select {
		case early := <-waiting:
			t.Fatalf("the move did not wait: %d %s", early.Code, early.Body)
		default:
		}
		count, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return count, count == 1
	})
	makeConversationFixturePrivate(t, r.database)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	answer := <-waiting
	fresh := conversationOperation(r.issue.Key, write, r.asAlice)
	requireRefusedNaming(t, "a fresh move cannot see the destination", fresh, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if answer.Code != fresh.Code || answer.Body.String() != fresh.Body.String() {
		t.Errorf("the queued refusal differs: %d %s; fresh: %d %s", answer.Code, answer.Body, fresh.Code, fresh.Body)
	}
	var revision, heldParent string
	if err := r.database.Pool.QueryRow(ctx, `select heads.last_transaction_id::text, relation.to_id
		from graph_node_heads heads cross join lateral (`+refs.CurrentFarEndSQL("heads.kind", "heads.id", graphstore.TuplePartOf)+`)
		relation where heads.kind='requirement' and heads.id=$1`, strings.TrimPrefix(moved.Address, "dispatch://requirement/")).
		Scan(&revision, &heldParent); err != nil {
		t.Fatal(err)
	}
	if revision != moved.Revision || heldParent != strings.TrimPrefix(parent, "dispatch://ask/") {
		t.Errorf("the refused move changed the revision or parent: %s %s", revision, heldParent)
	}
}
