package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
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
	seedExec(t, r.database, "grant the ancestor until after the review", `insert into project_access (project_key,principal_kind,principal,added_by)
		values ($1,'person','bob','{"kind":"user","id":"alice"}')`, brokerTestProject)
	saved := takeSpecSnapshot(t, c)
	history := "/api/v2/issues/" + child.Key + "/requirements?revision=" + strconv.FormatInt(saved.Revision, 10)
	allowed := dispatchRequest(t, r.handler, http.MethodGet, history, nil, "bob")
	if allowed.Code != http.StatusOK || !strings.Contains(allowed.Body.String(), private) || !strings.Contains(allowed.Body.String(), parent.Address) {
		t.Fatalf("saved answer omitted the granted parent: %d %s", allowed.Code, allowed.Body)
	}
	for _, path := range []string{"/api/v2/issues/" + child.Key + "/requirements?complete_targets=true", history + "&complete_targets=true"} {
		requireTaken(t, "read all targets while Bob can see the ancestor", dispatchRequest(t, r.handler, http.MethodGet, path, nil, "bob"), http.StatusOK)
	}
	seedExec(t, r.database, "withdraw the ancestor after the review", `delete from project_access where principal='bob' and project_key=$1`, brokerTestProject)
	for _, path := range []string{"/api/v2/issues/" + child.Key + "/requirements?complete_targets=true", history + "&complete_targets=true"} {
		allowed := dispatchRequest(t, r.handler, http.MethodGet, path, nil, "alice")
		requireTaken(t, "read all targets with both projects visible", allowed, http.StatusOK)
		if body := allowed.Body.String(); !strings.Contains(body, parent.Address) || !strings.Contains(body, visible.Address) {
			t.Fatalf("complete read dropped a visible target: %s", body)
		}
		refused := dispatchRequest(t, r.handler, http.MethodGet, path, nil, "bob")
		if body := refused.Body.String(); refused.Code != http.StatusNotFound || !strings.Contains(body, "ISSUE_NOT_FOUND") ||
			strings.Contains(body, private) || strings.Contains(body, parent.Address) {
			t.Errorf("read with one target hidden: %d %s", refused.Code, body)
		}
	}
	for _, path := range []string{"/api/v2/issues/" + child.Key + "/checks", "/api/v1/issues/" + child.Key + "/results",
		"/api/v2/issues/" + child.Key + "/conversation-nodes", "/api/v2/issues/" + child.Key + "/requirements", history} {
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

func TestCoverageRechecksTheAncestorGrantBehindPlanTasks(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	createDuplicateTestProject(t, r.handler, "CHD")
	child := requireCreatedIssue(t, r.asAlice(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CHD", "parent": r.issue.Key, "title": "Child plan",
	}))
	ancestorPath := "/api/v1/issues/" + r.issue.Key
	uploadDocument(t, r.handler, ancestorPath, "spec.md", twoRequirements)
	req := createConversationNode(t, r, r.asAlice, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	uploadDocument(t, r.handler, "/api/v1/issues/"+child.Key, "plan.md",
		planTaskServing("native", req.Address)+"\n"+planTaskServing("legacy", r.spec+"#b-r1"))
	seedExec(t, r.database, "restrict the reader", `insert into people (email,member_kind) values ('bob','restricted')
		on conflict (email) do update set member_kind=excluded.member_kind`)
	seedExec(t, r.database, "grant both projects", `insert into project_access (project_key,principal_kind,principal,added_by)
		select project_key,'person','bob','{"kind":"user","id":"alice"}'::jsonb from issues where key in ($1,$2)`, r.issue.Key, child.Key)
	observe := func(stage, login string, orphan bool) {
		t.Helper()
		res := dispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/"+child.Key+"/coverage", nil, login)
		requireTaken(t, stage, res, http.StatusOK)
		got := decodeBody[displaymodel.IssueCoverage](t, res)
		if got.Issue != child.Key || !got.HasPlan {
			t.Fatalf("%s lost the child's plan: %+v", stage, got)
		}
		for _, task := range []string{"native", "legacy"} {
			if slices.Contains(got.Gaps, task+" serves no requirement") != orphan {
				t.Errorf("%s: %s task visibility differs for %s, gaps %v", stage, task, login, got.Gaps)
			}
		}
	}
	observe("both grants", "bob", false)
	observe("warm", "bob", false)
	seedExec(t, r.database, "revoke the ancestor only", `delete from project_access where principal='bob' and project_key=$1`, brokerTestProject)
	observe("ancestor revoked", "bob", true)
	observe("retained access", "alice", false)
	createConversationNode(t, r, r.asAlice, map[string]any{"op": "delete", "node": req.Address, "revision": req.Revision})
	uploadDocument(t, r.handler, ancestorPath, "spec.md", "The old document requirement was removed.\n")
	observe("targets removed", "alice", true)
	observe("still revoked", "bob", true)
}

func TestSignedChangesKeepTheRecordedActorForAnotherReader(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	node := createConversationNode(t, r, r.asFirst, requirementFrom(conversationSource(t, r, true))).Nodes[0]
	check := func(as sender, kind, person, session string, proven, token bool) {
		t.Helper()
		node = createConversationNode(t, r, as, map[string]any{
			"op": "text", "node": node.Address, "revision": node.Revision, "text": "Edited by " + kind + session,
		}).Nodes[0]
		var storedKind, storedPerson, storedSession, credential string
		var signed bool
		err := r.database.Pool.QueryRow(t.Context(), `select tx.writer_kind, coalesce(tx.person_id,''),
			coalesce(tx.session_id,''), tx.session_proven, coalesce(tx.acting_credential_id,'')
			from graph_node_heads h join graph_transactions tx on tx.id=h.last_transaction_id
			where h.kind='requirement' and h.id=$1 and tx.id=$2`, strings.TrimPrefix(node.Address, "dispatch://requirement/"),
			node.Revision).Scan(&storedKind, &storedPerson, &storedSession, &signed, &credential)
		if err != nil || storedKind != kind || storedPerson != person || storedSession != session || signed != proven || (credential != "") != token {
			t.Fatalf("wrong fixture writer %s %s %s signed=%t token=%t: %v", storedKind, storedPerson, storedSession, signed, credential != "", err)
		}
		res := r.asSecond(http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/conversation-nodes", nil)
		requireTaken(t, "read the signed change", res, http.StatusOK)
		rows := decodeBody[refs.ConversationPage](t, res).Nodes
		if len(rows) != 1 || rows[0].Revision != node.Revision || len(rows[0].ChangedBy) != 1 {
			t.Fatalf("second reader lost the edited revision: %+v", rows)
		}
		actor := rows[0].ChangedBy[0]
		if kind == "session" {
			if actor.Kind != "session" || actor.ID != storedSession || actor.Proven != signed || actor.Owner == nil || *actor.Owner != storedPerson {
				t.Errorf("lost the signed session or owner: %+v", actor)
			}
		} else if actor.Kind != "user" || actor.ID != storedPerson || actor.Act == nil || actor.Act.Session != storedSession || actor.Act.SessionProven != signed || actor.Act.TokenID != credential {
			t.Errorf("lost who acted for the person: %+v act=%+v", actor, actor.Act)
		}
	}
	check(r.asFirst, "session", settleFirstPerson, settleFirstSession, true, false)
	caller := newBrokerCaller(t)
	const acting = "approved-graph-writer-session"
	r.broker.Says(acting, personScopedTokenAnswer(caller.jkt))
	check(func(method, path string, body any) *httptest.ResponseRecorder {
		return r.serve(caller.presenting(t, method, path, acting, body))
	}, "person", brokerTestPerson, brokerTestSession, true, false)
	personal := personalTokenOwnedBy(t, r.database, "alice", model.ScopePerson, model.ScopeApprove)
	check(func(method, path string, body any) *httptest.ResponseRecorder {
		return r.serve(brokerRequest(t, method, path, body, "Bearer "+personal, ""))
	}, "person", "alice", "", false, true)
}

func TestWarmGraphReadsFollowTupleOnlyCompatibilityWrites(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	parent := conversationSource(t, r, true)
	one := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	two := createConversationNode(t, r, r.asAlice, requirementFrom(parent)).Nodes[0]
	check := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": parent, "serves": []string{one.Address},
		"text": "Check both counts", "fields": map[string]any{"negative_control": "Add a row"},
	}).Nodes[0]
	id := strings.TrimPrefix(two.Address, "dispatch://requirement/")
	checkID := strings.TrimPrefix(check.Address, "dispatch://check/")
	observe := func(stage string, want int) {
		t.Helper()
		got := readCoverage(t, r.handler, r.issue.Key)
		if len(got.Requirements) != 2 || requirementOf(t, got, strings.TrimPrefix(one.Address, "dispatch://requirement/")).Checks != 1 {
			t.Fatalf("%s lost the original serve: %+v", stage, got)
		}
		if n := requirementOf(t, got, id).Checks; n != want {
			t.Errorf("%s warm coverage got %d, want %d", stage, n, want)
		}
		results := readResults(t, r.handler, r.issue.Key).Checks
		if len(results) != 1 || results[0].Ref != check.Address || !slices.Contains(results[0].Serves, one.Address) {
			t.Fatalf("%s lost the original check: %+v", stage, results)
		}
		if slices.Contains(results[0].Serves, two.Address) != (want == 1) || len(results[0].Requirements) != 1+want {
			t.Errorf("%s warm results lost the current links: %v", stage, results[0].Serves)
		}
	}
	observe("first", 0)
	observe("warm", 0)
	for _, action := range []string{"rollback", "commit", "retract"} {
		tx, err := r.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		assert := action != "retract"
		if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
			FromKind: "check", FromID: checkID, Kind: "serves", ToKind: "requirement", ToID: id,
			Who: model.BrowserActor("alice"), At: time.Now(), Asserted: assert,
		}}); err != nil {
			t.Fatalf("%s compatibility append: %v", action, err)
		}
		var asserted bool
		var revision string
		err = tx.QueryRow(ctx, `select t.asserted, h.last_transaction_id::text from graph_tuples t
			join graph_node_heads h on h.kind=t.from_kind and h.id=t.from_id
			where t.from_kind='check' and t.from_id=$1 and t.kind='serves' and t.to_kind='requirement' and t.to_id=$2
			order by t.seq desc limit 1`, checkID, id).Scan(&asserted, &revision)
		if err != nil || asserted != assert || revision != check.Revision {
			t.Fatalf("%s did not exercise the tuple-only writer: asserted=%t revision=%s err=%v", action, asserted, revision, err)
		}
		if action == "rollback" {
			inside, err := r.served.issueCoverage(ctx, tx, model.BrowserActor("alice"), r.issue.Key, nil)
			if err != nil || requirementOf(t, inside, id).Checks != 1 {
				t.Fatalf("uncommitted serve not visible inside its writer: %+v, %v", inside, err)
			}
			err = tx.Rollback(ctx)
		} else {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if action == "commit" {
			want = 1
		}
		observe(action, want)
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

func TestTheSpecQueryOrdersNodesAndHashesTheSettledOnes(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	earlier := conversationSource(t, r, true)
	later := conversationSource(t, r, true)
	last := createConversationNode(t, r, r.asAlice, requirementFrom(later)).Nodes[0]
	first := createConversationNode(t, r, r.asAlice, requirementFrom(earlier)).Nodes[0]
	second := createConversationNode(t, r, r.asAlice, requirementFrom(earlier)).Nodes[0]
	check := func(links ...string) string {
		t.Helper()
		return createConversationNode(t, r, r.asAlice, map[string]any{
			"op": "create", "kind": "check", "under": later, "text": "Count rows", "serves": links,
			"fields": map[string]any{"negative_control": "Remove a row"},
		}).Nodes[0].Address
	}
	older := check(last.Address)
	shared := check(last.Address, first.Address)
	read := func() specquery.Query {
		t.Helper()
		q, err := specquery.Read(t.Context(), r.database.Pool, r.issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	before := read()
	if len(before.Requirements) != 3 || before.Requirements[0].Ref != first.Address ||
		before.Requirements[1].Ref != second.Address || before.Requirements[2].Ref != last.Address ||
		len(before.Checks) != 2 || before.Checks[0].Ref != shared || before.Checks[1].Ref != older ||
		len(before.Checks[0].Serves) != 2 || before.Requirements[0].Revision != first.Revision {
		t.Fatalf("lost parent order, shared check identity or committed revision: %+v", before)
	}
	original := specquery.Digest(specquery.Record(before))
	proposal := createConversationNode(t, r, r.asFirst, requirementFrom(earlier)).Nodes[0]
	withProposal := read()
	if len(withProposal.Requirements) != 4 || withProposal.Requirements[2].Ref != proposal.Address ||
		specquery.Digest(specquery.Record(withProposal)) != original {
		t.Fatalf("a proposal disappeared or changed the approved record: %+v", withProposal)
	}
	edit := func(words string) {
		t.Helper()
		createConversationNode(t, r, r.asAlice, map[string]any{"op": "text", "node": first.Address, "text": words})
	}
	edit("Six rows")
	if specquery.Digest(specquery.Record(read())) == original {
		t.Fatal("the settled edit left the digest unchanged")
	}
	edit(before.Requirements[0].Text)
	if reverted := read(); reverted.Requirements[0].Revision == first.Revision || specquery.Digest(specquery.Record(reverted)) != original {
		t.Fatal("restoring the words must restore the digest at a new revision")
	}
}

func TestApprovalRecordFramesUTF8OnceAndSortsServedTargets(t *testing.T) {
	t.Parallel()
	q := specquery.Query{
		Requirements: []specquery.Node{
			{ID: "R", Kind: "requirement", State: "settled", ParentID: "a", Rank: "b", Text: "hé"},
			{ID: "S", Kind: "requirement", State: "settled", ParentID: "a", Rank: "c", Text: "see"},
		},
		Checks: []specquery.Node{
			{ID: "X", Kind: "check", State: "settled", ParentID: "a", Rank: "d", Text: "test",
				Fields: map[string]string{"run": "run", "negative_control": "no"}, Serves: []string{"S", "R"}},
		},
	}
	const want = "1 R11 requirement1 a1 b3 hé1 S11 requirement1 a1 c3 see1 X5 check1 a1 d2 no3 run4 test6 serves1 R6 serves1 S"
	record := specquery.Record(q)
	if string(record) != want || specquery.Digest(record) != "5913b2891bc65af774c1f9f07ebf1bb99d8fe539bba49305ad3a979b4d355f9f" {
		t.Fatalf("wrong approval record %q or digest %s", record, specquery.Digest(record))
	}
	if !slices.Equal(q.Checks[0].Serves, []string{"S", "R"}) {
		t.Fatal("recording approval changed the caller's display order")
	}
}
