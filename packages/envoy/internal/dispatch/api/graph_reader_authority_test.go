package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestChildCheckReadUsesTheRequestViewer(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, r.asAlice(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CHD", "parent": r.issue.Key, "title": "Public child",
	}))
	ancestor := requirementFrom(conversationSource(t, r, true))
	const private = "Only the parent reader can see these words"
	ancestor["text"] = private
	parent := createConversationNode(t, r, r.asAlice, ancestor).Nodes[0]
	c := r
	c.issue.Key = child.Key
	source := conversationSource(t, c, true)
	visible := createConversationNode(t, c, r.asAlice, requirementFrom(source)).Nodes[0]
	check := createConversationNode(t, c, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": source, "text": "Count rows in the child",
		"serves": []string{parent.Address, visible.Address}, "fields": map[string]any{"negative_control": "Insert an eleventh row"},
	}).Nodes[0]
	seedExec(t, r.database, "restrict the second reader", `insert into people (email, member_kind) values ('bob', 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`)
	seedExec(t, r.database, "grant only the child", `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('CHD','person','bob','{"kind":"user","id":"alice"}')`)
	for _, path := range []string{"/api/v2/issues/" + child.Key + "/checks", "/api/v1/issues/" + child.Key + "/results", "/api/v2/issues/" + child.Key + "/conversation-nodes"} {
		for _, login := range []string{"alice", "bob"} {
			res := dispatchRequest(t, r.handler, http.MethodGet, path, nil, login)
			body := res.Body.String()
			if login == "bob" && strings.HasPrefix(path, "/api/v1/") && res.Code == http.StatusForbidden {
				if strings.Contains(body, private) || strings.Contains(body, parent.Address) {
					t.Errorf("legacy refusal exposed parent: %s", body)
				}
				continue
			}
			if res.Code != http.StatusOK || !strings.Contains(body, visible.Address) || !strings.Contains(body, check.Address) {
				t.Errorf("%s cannot see the child's own check and requirement at %s: %d %s", login, path, res.Code, body)
			}
			if strings.Contains(body, parent.Address) != (login == "alice") || !strings.HasSuffix(path, "/conversation-nodes") && strings.Contains(body, private) != (login == "alice") {
				t.Errorf("%s received the wrong ancestor scope at %s: %s", login, path, body)
			}
		}
	}
}

func TestResultParentRequiresTheCheckProject(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	check := writeAuthoredCheck(t, r.handler, r.issue.Key, nil)
	res := recordResult(t, r.handler, r.issue.Key, resultBody(check, "pass", headCommit, nil))
	requireTaken(t, "record the private result", res, http.StatusCreated)
	id := decodeBody[recordedResult](t, res).Result.ID
	ctx := refs.WithResultNodes(t.Context())
	read := func(want, removed bool) {
		t.Helper()
		caller := model.BrowserActor("alice")
		viewer, err := access.Resolve(ctx, r.database.Pool, caller)
		if err != nil {
			t.Fatal(err)
		}
		caller.Viewer = &viewer
		node, held, err := refs.Node(ctx, r.database.Pool, caller, refs.ResultNodeKind, id, false)
		if err != nil || held != want || held && (node.Parent == nil || node.Parent.Ref != check || node.Parent.Removed != removed) {
			t.Fatalf("result %s visible=%v, want %v, parent=%+v, err=%v", id, held, want, node.Parent, err)
		}
	}
	read(true, false)
	deleted := conversationOperation(r.issue.Key, map[string]any{"op": "delete", "node": check}, r.asAlice)
	requireTaken(t, "delete the result's parent", deleted, http.StatusOK)
	read(true, true)
	makeConversationFixturePrivate(t, r.database)
	read(false, false)
}

func TestCriterionMoveKeepsTheExchangeOfEachRequirement(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	first, second := conversationSource(t, r, true), conversationSource(t, r, true)
	criterion := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "criterion", "under": first, "text": "Keep the chosen order",
	}).Nodes[0]
	before := createConversationNode(t, r, r.asAlice, requirementFrom(criterion.Address)).Nodes[0]
	move := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "move", "node": criterion.Address, "under": second, "revision": criterion.Revision,
	}).Nodes[0]
	after := createConversationNode(t, r, r.asAlice, requirementFrom(criterion.Address)).Nodes[0]
	read := func(removed bool) {
		t.Helper()
		res := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
		requireTaken(t, "read both licensed placements", res, http.StatusOK)
		want := map[string]string{before.Address: first, after.Address: second}
		for _, node := range decodeBody[refs.ConversationPage](t, res).Nodes {
			if node.Ref == criterion.Address {
				if removed || node.Parent == nil || "dispatch://ask/"+node.Parent.ID != second {
					t.Fatalf("wrong current criterion placement: %+v", node)
				}
				continue
			}
			source, held := want[node.Ref]
			if !held || node.State != "settled" || node.Parent == nil || node.Parent.Ref != criterion.Address ||
				node.Parent.Removed != removed || node.Fields["source_exchange"] != source ||
				node.Ref == before.Address && node.Revision != before.Revision {
				t.Fatalf("placement %s lost its exchange %s (criterion removed=%t): %+v", node.Ref, source, removed, node)
			}
			delete(want, node.Ref)
		}
		if len(want) != 0 {
			t.Fatalf("missing licensed requirements: %v", want)
		}
	}
	read(false)
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "delete", "node": move.Address, "revision": move.Revision})
	read(true)
	makeConversationFixturePrivate(t, r.database)
	res := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
	if res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), first) || strings.Contains(res.Body.String(), second) {
		t.Fatalf("private exchange exposed through the deleted criterion: %d %s", res.Code, res.Body)
	}
}

func TestEditedReceiptReportsTheCommittedWriterAndTime(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	created := createConversationNode(t, r, r.asFirst, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	const words = "Retain nine rows after reload"
	edited := createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": created.Address, "revision": created.Revision, "text": words}).Nodes[0]
	var actor string
	var changed time.Time
	err := r.database.Pool.QueryRow(t.Context(), `select tx.person_id, h.last_changed_at from graph_node_heads h
		join graph_transactions tx on tx.id=h.last_transaction_id where h.kind='requirement' and h.id=$1
		and h.last_transaction_id=$2 and tx.writer_kind='person'`, strings.TrimPrefix(edited.Address, "dispatch://requirement/"), edited.Revision).Scan(&actor, &changed)
	if err != nil || actor != "alice" || edited.Revision == created.Revision {
		t.Fatalf("revision %s must name Alice's write, got %q at %v: %v", edited.Revision, actor, changed, err)
	}
	res := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
	requireTaken(t, "read the saved edit as another reader", res, http.StatusOK)
	rows := decodeBody[refs.ConversationPage](t, res).Nodes
	if len(rows) != 1 {
		t.Fatalf("got %d nodes, want the edited requirement", len(rows))
	}
	node := rows[0]
	if node.Text != words || node.Ref != created.Address || node.Revision != edited.Revision || len(node.MadeBy) != 1 || node.MadeBy[0].ID != settleFirstSession ||
		len(node.ChangedBy) != 1 || node.ChangedBy[0].Kind != "user" || node.ChangedBy[0].ID != actor || node.MadeAt == nil || node.ChangedAt == nil ||
		!node.ChangedAt.Equal(changed) || !node.MadeAt.Before(changed) {
		t.Fatalf("maker, editor or revision differs from the stored write: %+v, want %s at %v", node, actor, changed)
	}
}

func TestProtectedCIJobsAreRejectedOnGraphCreateAndEdit(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	req := createConversationNode(t, r, r.asAlice, requirementFrom(source)).Nodes[0]
	plain := map[string]any{"op": "create", "kind": "check", "under": source, "text": "Count the rows", "serves": []string{req.Address},
		"fields": map[string]any{"negative_control": "Remove one row"}}
	check := createConversationNode(t, r, r.asAlice, plain).Nodes[0]
	for _, job := range []string{"  merge-bot ", "\tmerge-window ", " ci-ok\t"} {
		fields := map[string]any{"ci_check": job, "negative_control": "Remove one row"}
		plain["fields"] = fields
		for _, op := range []map[string]any{plain, {"op": "set", "node": check.Address, "fields": fields}} {
			response := conversationOperation(r.issue.Key, op, r.asAlice)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "NODE_OPERATION_INPUT") {
				t.Errorf("%s admitted protected job %q: %d %s", op["op"], job, response.Code, response.Body)
			}
		}
	}
	read := r.asAlice(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes?kind=check", nil)
	requireTaken(t, "read after invalid operations", read, http.StatusOK)
	checks := decodeBody[refs.ConversationPage](t, read).Nodes
	if len(checks) != 1 || checks[0].Revision != check.Revision || checks[0].Fields["ci_check"] != "" {
		t.Fatalf("rejected writes changed the stored checks: %+v", checks)
	}
}

func TestGraphJobAtAKnownHeadKeepsEvidenceOnItsOwnRevision(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	listener := &listenerBridgeFixture{}
	listener.set(settledBridgeFixture(""), true, nil)
	handler, db, deps, _ := newRegisteredTestServer(t, testServerOptions{ciRecords: listener, stagedCI: true})
	issue := issueInRepository(t, handler, "GRCI", repo, "Review evidence for a saved graph check").Key
	writeHead(t, db, repo, 70, headCommit, "open", issue)
	check := writeAuthoredCheck(t, handler, issue, map[string]any{"ci_check": " runme "})
	id := strings.TrimPrefix(check, "dispatch://check/")
	body := resultBody(check, "pass", headCommit, map[string]any{"role": "tester"})
	accepted := recordResult(t, handler, issue, body)
	requireTaken(t, "record at a known head only after verified absence", accepted, http.StatusCreated)
	old := decodeBody[recordedResult](t, accepted).Result
	var absent bool
	if err := db.Pool.QueryRow(t.Context(), `select ci_absent from check_results where id=$1 and commit_sha=$2 and commit_repo=$3`, old.ID, headCommit, repo).Scan(&absent); err != nil || !absent {
		t.Fatalf("result is not a verified absent-job result at the known head: %v, %v", absent, err)
	}
	listener.set(settledBridgeFixture("failure"), true, nil)
	refused := recordResult(t, handler, issue, body)
	requireRefusedNaming(t, "the real job must decide this head", refused, http.StatusConflict, "CHECK_PROVED_BY_CI")
	if !strings.Contains(refused.Body.String(), "listener records an Actions run") {
		t.Fatalf("wrong refusal for the known head: %s", refused.Body)
	}
	settler := checkStatesSettler{pool: db.Pool, docs: deps.Docs, heads: deps.Attributor, legacyCI: listener, stagedCI: true}
	state, ok := computedState(t, &settler, issue, repo, headCommit, check)
	if !ok || state.state != model.PassStandsNo || state.ciCase != "failure" {
		t.Fatalf("legacy state from real CI run: %+v, held=%v", state, ok)
	}
	listener.set(settledBridgeFixture(""), true, nil)
	prior := checkOf(t, readResults(t, handler, issue), id)
	if prior.PassStands.Answer == model.PassStandsYes || prior.CICheck != "runme" {
		t.Errorf("CI authority was lost after eviction: %+v", prior)
	}
	edit := map[string]any{"op": "text", "node": check, "text": "Count the rows after two reloads"}
	requireTaken(t, "revise the graph check", dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []any{edit}}, "alice"), http.StatusOK)
	current := checkOf(t, readResults(t, handler, issue), id)
	if current.SHA256 == prior.SHA256 || current.PassStands.Answer == model.PassStandsYes || len(current.Results) != 1 || current.Results[0].ID != old.ID || current.Results[0].CheckWordsMoved == nil || !*current.Results[0].CheckWordsMoved {
		t.Fatalf("the old revision's result still decides the new revision: %+v", current)
	}
	requireTaken(t, "new verified absence after a revision change", recordResult(t, handler, issue, body), http.StatusCreated)
	if fresh := checkOf(t, readResults(t, handler, issue), id); fresh.PassStands.Answer != model.PassStandsYes || fresh.SHA256 != current.SHA256 {
		t.Fatalf("a prior supersession leaked into the new revision: %+v", fresh)
	}
}

func TestGraphJobPublishesFromTheCurrentCIRecord(t *testing.T) {
	t.Parallel()
	r := newCheckStatesRig(t, "")
	check := writeAuthoredCheck(t, r.handler, r.issue, map[string]any{"ci_check": " " + checkStatesJob + " "})
	r.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
	writeHead(t, r.database, ciJobRepository, 70, eachHeadH1, "open", r.issue)
	wantEvents(t, "running graph check", eventsOfCheck(settleOwed(t, r), check, eachHeadH1), stateWant{check, eachHeadH1, "no", "no_result"})
	r.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	published := eventsOfCheck(settleOwed(t, r), check, eachHeadH1)
	wantEvents(t, "completed graph check", published, stateWant{check, eachHeadH1, "yes", ""})
	if published[0].Payload.CICase != "success" || published[0].Payload.CheckArtifactID != nil {
		t.Fatalf("wrong source or document identity: %+v", published[0].Payload)
	}
}

func TestWarmGraphReadsRecheckTheServedRevisionAndParent(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	comment := r.posted(t, "state the requirement", "/comments", r.asAlice, map[string]any{"body": "Keep the visible rows"})
	id := decodeBody[struct{ ID string }](t, comment).ID
	parent := "dispatch://" + r.issue.Key + "/comment/" + id
	req := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	check := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": parent, "text": "Count rows", "serves": []string{req.Address},
		"fields": map[string]any{"negative_control": "Remove one row"},
	}).Nodes[0]
	observe := func(text string, removed bool) {
		t.Helper()
		coverage := readCoverage(t, r.handler, r.issue.Key)
		if len(coverage.Requirements) != 1 || coverage.Requirements[0].Text != text || coverage.Requirements[0].Checks != 1 ||
			coverage.Requirements[0].Parent == nil || coverage.Requirements[0].Parent.Removed != removed {
			t.Fatalf("coverage did not track requirement and source: %+v", coverage)
		}
		rows := readResults(t, r.handler, r.issue.Key).Checks
		if len(rows) != 1 || rows[0].Ref != check.Address || len(rows[0].Requirements) != 1 || rows[0].Requirements[0].Text != text ||
			rows[0].Parent == nil || rows[0].Parent.Removed != removed {
			t.Fatalf("check did not track its served node and source: %+v", rows)
		}
	}
	observe("Retain ten rows after reload", false)
	observe("Retain ten rows after reload", false)
	createInteractionIssue(t, r.handler, "OTH", "Another visible issue", "No relationship to the check.")
	observe("Retain ten rows after reload", false)
	requireTaken(t, "reopen the check", writeStateAs(t, r.handler, r.issue.Key, check.Address, "proposed", "alice"), http.StatusOK)
	if got := readCoverage(t, r.handler, r.issue.Key); len(got.Requirements) != 1 || got.Requirements[0].Checks != 0 || !slices.Contains(got.Gaps, req.Address+" has no check") {
		t.Fatalf("a proposed check still covers its requirement: %+v", got)
	}
	requireTaken(t, "settle the same check", r.asAlice(http.MethodPost, statePath(r.issue.Key, check.Address, "settle"), nil), http.StatusOK)
	observe("Retain ten rows after reload", false)
	const updated = "Show only the fifth row"
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": req.Address, "text": updated})
	observe(updated, false)
	deleted := r.asAlice(http.MethodDelete, "/api/v1/comments/"+id, nil)
	if deleted.Code < 200 || deleted.Code >= 300 {
		t.Fatalf("delete the source without editing either graph node: %d %s", deleted.Code, deleted.Body)
	}
	observe(updated, true)
}

func TestDecisionKeepsDistinctDocumentAndGraphTargets(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	req := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	key := r.issue.Key
	agentUploadAs(t, r.handler, key, "notes.md", ":::requirement{#legacy}\nKeep the heading.\n:::\n", nil)
	document := "dispatch://" + key + "/artifact/notes-md#b-legacy"
	tie := func(targets string) {
		t.Helper()
		agentUploadAs(t, r.handler, key, "choices.md", ":::decision{#both shaped=\""+targets+"\"}\nKeep both.\n:::\n", nil)
	}
	entry := func() decisionEntry {
		t.Helper()
		return requireEntry(t, readEntries(t, r.handler, key), "the shared decision", "block:"+key+"/choices-md#both")
	}
	tie(document + " " + req.Address)
	id := strings.TrimPrefix(req.Address, "dispatch://requirement/")
	block := key + "/notes-md#legacy"
	first := entry()
	legacy, native := shapedLink(t, first, block), shapedLink(t, first, id)
	if len(first.Shaped) != 2 || legacy.To.Ref != document || legacy.TextChangedEvent == nil ||
		native.To.Ref != req.Address || native.To.Text != "Retain ten rows after reload" || native.ChangedSinceTie ||
		native.TextChangedAt == nil || native.CreatedVersion == 0 || native.To.Document != "" {
		t.Fatalf("mixed targets lost their text, identity or change history: %+v", first.Shaped)
	}
	const changed = "Show the first five rows."
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": req.Address, "text": changed})
	next := entry()
	edited := shapedLink(t, next, id)
	if len(next.Shaped) != 2 || edited.To.Text != changed || !edited.ChangedSinceTie ||
		!edited.CreatedAt.Equal(native.CreatedAt) || shapedLink(t, next, block).ChangedSinceTie {
		t.Fatalf("editing one target changed the other or replaced the tie: %+v", next.Shaped)
	}
	tie(document)
	if got := shapedTargets(entry()); !slices.Equal(got, []string{block}) {
		t.Fatalf("a retracted tie survived the document edit: %v", got)
	}
}
