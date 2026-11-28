package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// planTreeJSON is a wire object the fake serves to the real Dispatch client.
type planTreeJSON = map[string]any

// servePlanTree serves the issue read and the tree pages a case gives, through the real HTTP client.
func servePlanTree(t *testing.T, issue string, details planTreeJSON, page func(url.Values) (int, planTreeJSON)) *dispatch.HTTPClient {
	t.Helper()
	path := "/api/v1/issues/" + issue
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, answer := http.StatusOK, details
		switch r.URL.Path {
		case path:
		case path + "/tree":
			status, answer = page(r.URL.Query())
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer dispatch-test-token" {
			t.Errorf("Dispatch request %s %s: want an authenticated GET", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("serve Dispatch answer: %v", err)
		}
	}))
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)
	return dispatch.New(srv.URL, dispatch.BearerTransport("dispatch-test-token", nil))
}

// planQueryDetails names the plan query's artifact and the documents that give block addresses.
func planQueryDetails(artifactID string, artifacts ...planTreeJSON) planTreeJSON {
	queries := []planTreeJSON{{"query": "plan", "artifact_id": artifactID}}
	for _, artifact := range artifacts {
		if artifact["primary"] == true {
			queries = append(queries, planTreeJSON{"query": "spec", "artifact_id": artifact["id"]})
		}
	}
	return planTreeJSON{
		"queries":   queries,
		"artifacts": append([]planTreeJSON{{"id": artifactID, "slug": "plan-md", "primary": false}}, artifacts...),
	}
}

// planTreeEnd is Dispatch's address of the node that a parent or a tuple names.
func planTreeEnd(kind, id, supertag string) planTreeJSON {
	return planTreeJSON{"kind": kind, "id": id, "supertag": supertag, "first_line": ""}
}

// planTreeTask renders a task with its store key and fences. The caller adds document metadata
// for a role document. Other documents use their own slug as keySlug and omit that metadata.
func planTreeTask(issue, keySlug, id, attrs, body string, parent planTreeJSON) planTreeJSON {
	return planTreeJSON{"kind": "block", "id": issue + "/" + keySlug + "#" + id,
		"block_id": id, "supertag": "plan_task", "role": "query", "parent": parent,
		"text": ":::plan_task{#" + id + attrs + "}\n" + body + "\n:::"}
}

func planQueryTask(issue, artifactID, id string, position int, attrs, body string, parent planTreeJSON) planTreeJSON {
	task := planTreeTask(issue, "tree", id, attrs, body, parent)
	task["document"] = planTreeJSON{"artifact_id": artifactID, "slug": "plan-md", "position": position}
	return task
}

// planTreePage serves the plan view at a recorded version, with a cursor when another page follows.
func planTreePage(issue string, version int, cursor any, nodes ...planTreeJSON) planTreeJSON {
	return planTreeJSON{"issue": issue, "view": "plan", "version": version, "converted": true,
		"nodes": nodes, "tuples": []planTreeJSON{}, "cursor": cursor}
}

// TestRegisterPlanTakesTheVersionOfTheTree catches a read of the document instead of the tree,
// or needs read from the head. The controls use the document alone for registration and, separately,
// replace the needs at the version with the tree node's plan member.
func TestRegisterPlanTakesTheVersionOfTheTree(t *testing.T) {
	const issue = "LEGION-209"
	const ref = "dispatch://" + issue + "/artifact/plan-md"
	const steps = ` steps="implementer reviewer"`
	const treeText = "Take the tree's text.\n\nKeep the second paragraph."
	const requirement = "dispatch://" + issue + "/spec#b-r1"
	const cursor = "block:next +/#"
	w := newPlanWorld(t, true)
	statuses := w.h.handoffs
	statuses.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 3, Slug: "plan-md"}
	a, a1, b := taskBlock("a", "implementer reviewer"), taskBlock("a1", ""), taskBlock("b", "implementer reviewer")
	a1.Attributes["parent"] = ref + "#b-a"
	b.Attributes["needs"] = ref + "#b-%61@v3"
	statuses.givePlan(childDoc, 1, a, a1)
	a2 := taskBlock("a", "implementer reviewer")
	a2.Attributes["parent"] = requirement
	statuses.givePlan(childDoc, 2, a2, a1)
	statuses.givePlan(childDoc, 3, a, b)

	root := planTreeEnd("issue", issue, "issue")
	aEnd := planTreeEnd("block", issue+"/tree#a", "plan_task")
	bEnd := planTreeEnd("block", issue+"/tree#b", "plan_task")
	details := planQueryDetails(childDoc, planTreeJSON{"id": planDoc, "slug": "spec-md", "primary": true})
	tree := servePlanTree(t, issue, details, func(q url.Values) (int, planTreeJSON) {
		if q.Get("view") != "plan" {
			t.Errorf("view = %q, want plan", q.Get("view"))
		}
		child := planQueryTask(issue, childDoc, "a1", 2, ` parent="`+ref+`#b-a"`, a1.Text, aEnd)
		switch q.Get("v") {
		case "1":
			switch q.Get("cursor") {
			case "":
				contextTask := planQueryTask("LEGION-210", "child-plan", "child", 0, steps, "A child's task.", root)
				contextTask["issue"], contextTask["role"] = "LEGION-210", "context"
				return 200, planTreePage(issue, 1, cursor, planQueryTask(issue, childDoc, "a", 0, steps, treeText, root), contextTask)
			case cursor:
				return 200, planTreePage(issue, 1, nil, child)
			}
		case "2":
			requirementEnd := planTreeEnd("block", issue+"/tree#r1", "requirement")
			return 200, planTreePage(issue, 2, nil,
				planQueryTask(issue, childDoc, "a", 0, steps+` parent="`+requirement+`"`, a.Text, requirementEnd), child)
		case "3":
			task := planQueryTask(issue, childDoc, "b", 2, steps+` needs="`+b.Attributes["needs"]+`"`, b.Text, root)
			task["plan"] = planTreeJSON{"needs": []planTreeJSON{planTreeEnd("block", issue+"/tree#c", "plan_task")}}
			page := planTreePage(issue, 3, nil, planQueryTask(issue, childDoc, "a", 0, steps, a.Text, root), task)
			page["tuples"] = []planTreeJSON{{"kind": "needs", "from": bEnd, "to": aEnd}}
			return 200, page
		}
		t.Errorf("unexpected tree query %v", q)
		return 400, planTreeJSON{"code": "TEST_BAD_QUERY", "error": "unexpected tree query"}
	})
	statuses.tree = tree
	w.taken(t, w.root, 1, "give the version of the tree")
	var text string
	if err := w.h.store.Pool().QueryRow(t.Context(), `select block_text from plan_tasks
		where issue = $1 and generation = 1 and task = 'a'`, issue).Scan(&text); err != nil || text != treeText {
		t.Fatalf("stored task a body = %q, error %v, want the tree's body %q", text, err, treeText)
	}

	// Read the same input before the record can shadow it: generation 0 has no plan in this world.
	reader := server{dispatch: statuses, pool: w.h.store.Pool(), records: record.NewStore()}
	read := func(version int, want string) plan.Plan {
		t.Helper()
		got, source := reader.readGivenPlan(t.Context(), issue, 0, childDoc, ref, version)
		if source.how != want || source.refusal != nil || source.dispatchFailure != "" {
			t.Fatalf("version %d read = %+v, want %s without a refusal", version, source, want)
		}
		return got
	}
	first := read(1, "tree")
	if want := []plan.Task{{ID: "a", Steps: implementerReviewer, Text: treeText}}; !reflect.DeepEqual(first.Tasks, want) {
		t.Fatalf("tree tasks = %+v, want only a at the top with the tree body", first.Tasks)
	}
	if want := []plan.Element{{ID: "a1", Of: "a", Under: "a"}}; !reflect.DeepEqual(first.Elements, want) {
		t.Fatalf("tree elements = %+v, want a1 from page two under a", first.Elements)
	}
	for _, version := range []int{2, 3} {
		statuses.tree = tree
		fromTree := read(version, "tree")
		statuses.tree = nil
		fromDoc := read(version, "document")
		fromTree.Tree = false // Only the wording of a missing-parent refusal uses this marker.
		if !reflect.DeepEqual(fromTree, fromDoc) {
			t.Fatalf("version %d: tree plan %+v differs from document plan %+v", version, fromTree, fromDoc)
		}
		if version == 3 && (len(fromTree.Tasks) != 2 || !slices.Equal(fromTree.Tasks[1].Needs, []string{"a"})) {
			t.Fatalf("version 3 tasks = %+v, want b needing a from the version, not c from the head", fromTree.Tasks)
		}
	}
	// The tuple is redundant when the text names the same block by an escaped, pinned
	// reference. Without that text, the tuple itself must still give b its need of a.
	answer, err := tree.PlanTree(t.Context(), issue, childDoc, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := planTreeOf(answer).Blocks[1].Attributes["needs"]; got != b.Attributes["needs"] {
		t.Errorf("version 3 needs words = %q, want only the written reference %q", got, b.Attributes["needs"])
	}
	delete(answer.Nodes[1].Block.Attributes, "needs")
	tupleOnly := planTreeOf(answer)
	wantWord := dispatch.RoomRef(issue) + "#b-a"
	if got := tupleOnly.Blocks[1].Attributes["needs"]; got != wantWord {
		t.Errorf("version 3 tuple without a written needs word = %q, want %q", got, wantWord)
	}
	fromTuple, err := plan.FromTree(childDoc, 3, tupleOnly)
	if err != nil || len(fromTuple.Tasks) != 2 || !slices.Equal(fromTuple.Tasks[1].Needs, []string{"a"}) || len(fromTuple.Tasks[1].Unresolved) != 0 {
		t.Errorf("version 3 from the tuple alone = %+v, error %v, want b needing a", fromTuple, err)
	}
	if got := answer.Nodes[1].Block.Attributes["needs"]; got != "" {
		t.Errorf("adding a tuple changed Dispatch's block attributes: needs = %q", got)
	}
	for _, client := range []*dispatch.HTTPClient{tree, nil} {
		statuses.tree = client
		assertPlanRefused(t, registerPlan(w.h, w.root.grant(t), issue, childDoc, 3),
			PlanReason{Reason: "the plan has 2 tasks (a, b), and this release runs one task for each issue. This release of Legion does not carry it out yet."},
			PlanReason{Task: "b", Reason: "task b needs a. This release of Legion does not carry it out yet."})
	}
}

// TestRegisterPlanRefusesWhatTheTreeCannotGive catches a refusal without the version, a missing
// written parent ignored in favor of the tree parent, and a written need dropped when no tuple
// holds it. Its control makes those three changes. It also catches a duplicate id across documents.
func TestRegisterPlanRefusesWhatTheTreeCannotGive(t *testing.T) {
	const issue = "LEGION-208"
	const steps = ` steps="implementer reviewer"`
	const parent = "dispatch://" + issue + "/artifact/plan-md#b-missing"
	const heading = "dispatch://" + issue + "/artifact/plan-md#b-h-why"
	const unrelated = "dispatch://" + issue + "/artifact/plan-md#b-r1"
	h, facts, statuses := planHarness(t)
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 9, Slug: "plan-md"}
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	root := planTreeEnd("issue", issue, "issue")
	details := planQueryDetails(planDoc, planTreeJSON{"id": childDoc, "slug": "legion-plan-md", "primary": false})
	statuses.tree = servePlanTree(t, issue, details, func(q url.Values) (int, planTreeJSON) {
		switch q.Get("v") {
		case "1":
			return 404, planTreeJSON{"code": "QUERY_VERSION_NOT_RECORDED", "error": "This query version has not been recorded."}
		case "2":
			return 200, planTreePage(issue, 2, nil, planQueryTask(issue, planDoc, "a", 0, steps+` parent="`+parent+`"`, "Do it.", root))
		case "3":
			return 200, planTreePage(issue, 3, nil, planQueryTask(issue, planDoc, "a", 0, steps+` needs="absent"`, "Do it.", root))
		case "4":
			return 200, planTreePage(issue, 4, nil,
				planQueryTask(issue, planDoc, "a", 0, steps, "Do it.", root),
				planTreeTask(issue, "legion-plan-md", "a", steps, "Do another thing.", root))
		case "5":
			return 403, planTreeJSON{"code": "TEST_TREE_DENIED", "error": "You cannot read this tree."}
		case "6":
			a := planQueryTask(issue, planDoc, "a", 0, steps, "Do it.", root)
			aEnd := planTreeEnd("block", issue+"/tree#a", "plan_task")
			outside := planTreeEnd("block", issue+"/tree#b-a", "requirement")
			outsideNode := planTreeJSON{"kind": "block", "id": outside["id"], "block_id": "b-a",
				"supertag": "requirement", "role": "context", "parent": root, "text": ":::requirement{#b-a}\nA requirement.\n:::",
				"document": planTreeJSON{"artifact_id": planDoc, "slug": "plan-md", "position": 2}}
			page := planTreePage(issue, 6, nil, a, outsideNode)
			page["tuples"] = []planTreeJSON{{"kind": "needs", "from": aEnd, "to": outside}}
			return 200, page
		case "7":
			// The plan view does not return the heading.
			return 200, planTreePage(issue, 7, nil, planQueryTask(issue, planDoc, "a", 1, steps+` parent="`+heading+`"`, "Do it.", root))
		case "8":
			r1 := planTreeEnd("block", issue+"/tree#r1", "requirement")
			requirement := planTreeJSON{"kind": "block", "id": r1["id"], "block_id": "r1",
				"supertag": "requirement", "role": "context", "parent": root, "text": ":::requirement{#r1}\nA requirement.\n:::",
				"document": planTreeJSON{"artifact_id": planDoc, "slug": "plan-md", "position": 0}}
			contextTask := planQueryTask("LEGION-210", "child-plan", "child", 0, steps, "A child's task.", r1)
			contextTask["issue"], contextTask["role"] = "LEGION-210", "context"
			return 200, planTreePage(issue, 8, nil, requirement, contextTask,
				planQueryTask(issue, planDoc, "a", 2, steps+` parent="`+unrelated+`"`, "Do it.", root))
		}
		t.Errorf("unexpected tree query %v", q)
		return 400, planTreeJSON{"code": "TEST_BAD_QUERY", "error": "unexpected tree query"}
	})
	for _, tc := range []struct {
		name    string
		version int
		task    string
		phrases []string
	}{
		{"not recorded", 1, "", []string{"version 1", "404 QUERY_VERSION_NOT_RECORDED", "This query version has not been recorded", "Give version 1 again once Dispatch records it, or write and give a later version", "Dispatch never records a version written before it converted the issue"}},
		{"missing written parent", 2, "a", []string{"task block a", parent, "does not hold that parent at version 2"}},
		{"missing written need", 3, "a", []string{"task a needs absent", "no task"}},
		{"same id across documents", 4, "", []string{"the id a", "names no one block"}},
		{"need tuple names a non-plan block", 6, "a", []string{"block:" + issue + "/tree#b-a", "no task"}},
		{"parent is a heading", 7, "a", []string{"task block a", heading, "does not hold that parent at version 7", "A heading is never such a node"}},
		{"parent belongs only to context", 8, "a", []string{"task block a", unrelated, "does not hold that parent at version 8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := registerPlan(h, architect.grant(t), issue, planDoc, tc.version)
			if response.Code != http.StatusConflict {
				t.Errorf("version %d = %d %s, want 409 PLAN_REFUSED", tc.version, response.Code, response.Body)
				return
			}
			var refused PlanRefusal
			decodeInto(t, response, &refused)
			if refused.Code != "PLAN_REFUSED" || len(refused.Reasons) != 1 || refused.Reasons[0].Task != tc.task {
				t.Fatalf("version %d refusal = %+v, want one reason for task %q", tc.version, refused, tc.task)
			}
			for _, phrase := range tc.phrases {
				if !strings.Contains(refused.Reasons[0].Reason, phrase) {
					t.Errorf("version %d reason = %q, want %q", tc.version, refused.Reasons[0].Reason, phrase)
				}
			}
		})
	}
	refusedSaying(t, registerPlan(h, architect.grant(t), issue, planDoc, 5), http.StatusBadGateway, "DISPATCH_FAILED",
		"Dispatch read of the plan of the tree of LEGION-208 at version 5 (Dispatch answered 403 TEST_TREE_DENIED) failed; retry register_plan")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("tree refusals recorded %+v, want nothing", got)
	}
}

// TestRegisterPlanReadsTheDocumentWhereDispatchServesNoTree catches loss of the document read
// for versions where Dispatch serves no tree of that document. Its control uses the tree alone.
func TestRegisterPlanReadsTheDocumentWhereDispatchServesNoTree(t *testing.T) {
	const issue = "LEGION-208"
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	statuses.documents[childDoc] = issue
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 9, Slug: "plan-md"}
	statuses.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 9, Slug: "legion-plan-md"}
	root := planTreeEnd("issue", issue, "issue")
	for _, tc := range []struct {
		name      string
		artifact  string
		version   int
		wantTrees int32
		converted bool
		oldServer bool
	}{
		{"issue not converted", planDoc, 1, 1, false, false},
		{"given document is not the query", childDoc, 2, 0, true, false},
		{"role document has no query node", planDoc, 3, 1, true, false},
		{"Dispatch has no queries or tree route", planDoc, 4, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var trees atomic.Int32
			details := planQueryDetails(planDoc, planTreeJSON{"id": childDoc, "slug": "legion-plan-md", "primary": false})
			if tc.oldServer {
				delete(details, "queries")
			}
			statuses.tree = servePlanTree(t, issue, details, func(q url.Values) (int, planTreeJSON) {
				trees.Add(1)
				switch {
				case tc.oldServer:
					return 404, planTreeJSON{"code": "NOT_FOUND", "error": "no route for GET /api/v1/issues/" + issue + "/tree", "hint": "GET /api/v1 lists every route"}
				case q.Get("v") == "":
					return 200, planTreeJSON{"issue": issue, "view": "plan", "converted": tc.converted, "version": nil, "nodes": []planTreeJSON{}, "tuples": []planTreeJSON{}, "cursor": nil}
				case tc.artifact != planDoc:
					return 200, planTreePage(issue, tc.version, nil,
						planQueryTask(issue, planDoc, "other", 0, ` steps="implementer reviewer"`, "Do other work.", root))
				default:
					return 404, planTreeJSON{"code": "QUERY_VERSION_NOT_FOUND", "error": "There is no plan query at this version."}
				}
			})
			statuses.givePlan(tc.artifact, tc.version, taskBlock("a", "implementer reviewer"))
			before := len(statuses.reads)
			response := registerPlan(h, architect.grant(t), issue, tc.artifact, tc.version)
			if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != planAnswer(tc.version, "") {
				t.Fatalf("version %d = %d %s, want 200 with the given document's task a", tc.version, response.Code, response.Body)
			}
			if got := statuses.reads[before:]; !slices.Contains(got, "plan:"+planVersion(tc.artifact, tc.version)) {
				t.Fatalf("reads = %v, want the given document at version %d", got, tc.version)
			}
			if got := trees.Load(); got != tc.wantTrees {
				t.Errorf("tree reads = %d, want %d", got, tc.wantTrees)
			}
			got := facts.recorded()
			want := givenPlan(issue, 1, architect.token, tc.artifact, tc.version, implementerReviewer...)
			if len(got) == 0 || !reflect.DeepEqual(got[len(got)-1], want) {
				t.Fatalf("recorded %+v, want the document's plan %+v", got, want)
			}
		})
	}
}

// TestAGiveAfterConversionKeepsTheTaskAtItsRunningStep catches a reread of the version in force
// and a stored parent taken from placement rather than the block's text. Its control does both:
// the read refuses the old version and the new placement is judged a change of the running task.
func TestAGiveAfterConversionKeepsTheTaskAtItsRunningStep(t *testing.T) {
	const issue = "LEGION-209"
	const requirement = "dispatch://" + issue + "/spec#b-r1"
	const task = "dispatch://" + issue + "/artifact/plan-md#b-a"
	w := newPlanWorld(t, true)
	statuses := w.h.handoffs
	statuses.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	a, a1 := taskBlock("a", "implementer reviewer"), taskBlock("a1", "")
	a.Attributes["serves"], a1.Attributes["parent"] = requirement, task
	statuses.givePlan(childDoc, 1, a, a1)
	w.taken(t, w.root, 1, "take the document while Dispatch serves no tree")
	w.firstStep(t)
	before := w.phaseOf(t)
	var versionOneReads atomic.Int32
	details := planQueryDetails(childDoc, planTreeJSON{"id": planDoc, "slug": "spec-md", "primary": true})
	statuses.tree = servePlanTree(t, issue, details, func(q url.Values) (int, planTreeJSON) {
		switch q.Get("v") {
		case "1":
			versionOneReads.Add(1)
			return 404, planTreeJSON{"code": "QUERY_VERSION_NOT_RECORDED", "error": "This query version predates conversion."}
		case "2":
			requirementEnd := planTreeEnd("block", issue+"/tree#r1", "requirement")
			taskEnd := planTreeEnd("block", issue+"/tree#a", "plan_task")
			return 200, planTreePage(issue, 2, nil,
				planQueryTask(issue, childDoc, "a", 0, ` steps="implementer reviewer" serves="`+requirement+`"`, a.Text, requirementEnd),
				planQueryTask(issue, childDoc, "a1", 2, ` parent="`+task+`"`, "The element now says something else.", taskEnd))
		}
		t.Errorf("unexpected tree query %v", q)
		return 400, planTreeJSON{"code": "TEST_BAD_QUERY", "error": "unexpected tree query"}
	})
	// Check both gives even if one fails, so the control shows both independent regressions.
	for _, version := range []int{1, 2} {
		response := registerPlan(w.h, w.root.grant(t), issue, childDoc, version)
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != planAnswer(version, atImplementer) {
			t.Errorf("version %d = %d %s, want 200 with task a still at implementer step 1", version, response.Code, response.Body)
		}
	}
	if got := versionOneReads.Load(); got != 0 {
		t.Errorf("Dispatch tree reads of the version in force = %d, want none", got)
	}
	if versions := w.versionsOf(t, 1); !reflect.DeepEqual(versions, []versionRow{ownersVersion(1, w.root), ownersVersion(2, w.root)}) {
		t.Errorf("plan versions = %+v, want held version 2 after version 1", versions)
	}
	if after := w.phaseOf(t); after != before {
		t.Errorf("phase after version 2 = %v, want unchanged at %v", after, before)
	}
}
