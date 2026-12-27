package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func writeAuthoredCheck(t *testing.T, handler http.Handler, issue string, fields map[string]any) string {
	t.Helper()
	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]string{"body": "Keep the ten visible rows."}, "alice")
	requireTaken(t, "author the source", comment, http.StatusCreated)
	under := "dispatch://" + issue + "/comment/" + decodeBody[struct{ ID string }](t, comment).ID
	write := func(op map[string]any) string {
		t.Helper()
		res := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []any{op}}, "alice")
		requireTaken(t, "write under the comment", res, http.StatusOK)
		return decodeBody[conversationNodeAnswer](t, res).Nodes[0].Address
	}
	requirement := write(requirementFrom(under))
	if fields == nil {
		fields = map[string]any{}
	}
	fields["negative_control"] = "Remove one saved row."
	return write(map[string]any{"op": "create", "kind": "check", "under": under, "serves": []string{requirement}, "text": "Reload and count the rows.", "fields": fields})
}

func TestGraphChecksReachMergeWithoutAnHTTPViewer(t *testing.T) {
	for _, document := range []string{"", gateCheck} {
		r := newGateRig(t, document)
		check := writeAuthoredCheck(t, r.handler, r.issue, nil)
		if document != "" {
			r.pass(t, "k1", headCommit)
		}
		assertGate := func(failing bool) {
			t.Helper()
			results, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70)
			if err != nil || !results.Read || slices.Contains(results.Failing, check) != failing || len(results.Failing) != map[bool]int{true: 1}[failing] {
				t.Fatalf("real merge read (%s) got %+v, %v; failing graph check=%t", check, results, err, failing)
			}
		}
		assertGate(true)
		id := r.pass(t, check, headCommit)
		assertGate(false)
		requireTaken(t, "retract the graph pass", retractAsPerson(t, r.handler, id, "Wrong binary"), http.StatusCreated)
		assertGate(true)
	}
}

func TestCloseRechecksGraphRevisionsAndRetractions(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		handler, db, s := closeCheckRunsServed(t, newCheckRunsFake().serve)
		issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A graph-backed close").Key
		head := closeCheckStoredMerge(t, db, issue)
		if mixed {
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			closeCheckResult(t, handler, issue, "k1", "pass", head)
		}
		check := writeAuthoredCheck(t, handler, issue, nil)
		blocked := func() {
			t.Helper()
			closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, strings.TrimPrefix(check, "dispatch://check/"))
			closeCheckStatus(t, db, issue, "triage", false)
		}
		blocked()
		for _, action := range []string{"retract", "edit"} {
			res := recordResult(t, handler, issue, resultBody(check, "pass", head, nil))
			requireTaken(t, "record graph result", res, http.StatusCreated)
			before, err := s.readCloseChecks(t.Context(), issue, nil)
			if err != nil || before == nil || before.refusal != nil {
				t.Fatalf("read a passing close before %s: %+v, %v", action, before, err)
			}
			if action == "retract" {
				id := decodeBody[recordedResult](t, res).Result.ID
				requireTaken(t, "retract during close", retractAsPerson(t, handler, id, "Wrong run"), http.StatusCreated)
			} else {
				edit := map[string]any{"op": "text", "node": check, "text": "Count rows after two reloads."}
				requireTaken(t, "edit during close", dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []any{edit}}, "alice"), http.StatusOK)
			}
			if _, err := s.confirmCloseCheckRead(t.Context(), db.Pool, issue, before); !errors.Is(err, errStaleCloseChecks) {
				t.Fatalf("%s escaped the close recheck: %v", action, err)
			}
			blocked()
		}
		closeCheckResult(t, handler, issue, check, "pass", head)
		requireTaken(t, "close on the new pass", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	}
}

func TestGraphCheckStatePublishesAfterPassAndRetraction(t *testing.T) {
	t.Parallel()
	r := newCheckStatesRig(t, "")
	writeHead(t, r.database, ciJobRepository, 70, headCommit, "open", r.issue)
	settleBy(t, r, r.settler)
	check := writeAuthoredCheck(t, r.handler, r.issue, nil)
	want := func(state string) {
		t.Helper()
		events := eventsOfCheck(settleBy(t, r, r.settler), check, headCommit)
		if len(events) != 1 || events[0].Payload.CheckArtifactID != nil || events[0].Payload.State == nil || *events[0].Payload.State != state {
			t.Fatalf("published %s: want %s with no document, got %v", check, state, eventLines(events))
		}
	}
	want("no")
	res := recordResult(t, r.handler, r.issue, resultBody(check, "pass", headCommit, nil))
	requireTaken(t, "record a graph pass", res, http.StatusCreated)
	want("yes")
	requireTaken(t, "retract the pass", retractAsPerson(t, r.handler, decodeBody[recordedResult](t, res).Result.ID, "Wrong fixture"), http.StatusCreated)
	want("no")
}

func TestProposedGraphPassCannotBeCarried(t *testing.T) {
	r := newCarryRig(t, twoChecks)
	check := writeAuthoredCheck(t, r.handler, carryIssue, nil)
	requireTaken(t, "return check to proposed", writeStateAs(t, r.handler, carryIssue, check, "proposed", "alice"), http.StatusOK)
	_ = recordResultAsSession(t, r.handler, carryIssue, carrySession, resultBody(check, "pass", formerA, nil))
	r.writeHead(t, marksOwnRepo, 70, carryIssue, pushOf(formerA, formerB, 10))
	body := carryBody(formerA, formerB)
	body["check"] = check
	for _, path := range []string{carryWritePath + "/dry-run", carryWritePath} {
		requireCarryRefusal(t, bearerRequest(t, r.handler, http.MethodPost, path, body), http.StatusConflict, "CARRY_SOURCE_HAS_NO_PASS", formerA)
		r.requireNoCarryWrite(t)
	}
}

func TestGraphCheckBranchesAndCIAuthority(t *testing.T) {
	r := newGateRig(t, gateCheck)
	check := writeAuthoredCheck(t, r.handler, r.issue, map[string]any{"branches": "work/node legion/work"})
	got := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), strings.TrimPrefix(check, "dispatch://check/"))
	if !slices.Equal(got.Branches, []string{"work/node", "legion/work"}) {
		t.Fatalf("branch targets: %+v", got)
	}
	set := func(fields map[string]any) {
		t.Helper()
		op := map[string]any{"op": "set", "node": check, "fields": fields}
		answer := dispatchRequest(t, r.handler, http.MethodPost, "/api/v2/issues/"+r.issue+"/node-operations", map[string]any{"ops": []any{op}}, "alice")
		if answer.Code != http.StatusBadRequest {
			t.Fatalf("invalid fields %v: %d %s", fields, answer.Code, answer.Body)
		}
	}
	set(map[string]any{"branches": "bad..branch"})
	set(map[string]any{"ci_check": "go-checks", "run": "go test ./..."})
	set(map[string]any{"ci_check": "go-checks", "when": "after_merge"})
	set(map[string]any{"ci_check": "ci-ok"})
	r.pass(t, check, headCommit)
	set(map[string]any{"ci_check": "go-checks"})
	ci := writeAuthoredCheck(t, r.handler, r.issue, map[string]any{"ci_check": "go-checks"})
	manual := recordResult(t, r.handler, r.issue, resultBody(ci, "pass", formerB, nil))
	requireRefusedNaming(t, "a named job needs independent absent-job evidence", manual, http.StatusConflict, "CHECK_PROVED_BY_CI")
}

func TestSharedCheckCoversBothSettledRequirements(t *testing.T) {
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	requirements := []string{createConversationNode(t, r, r.asAlice, requirementFrom(source)).Nodes[0].Address,
		createConversationNode(t, r, r.asAlice, requirementFrom(source)).Nodes[0].Address}
	check := createConversationNode(t, r, r.asAlice, map[string]any{
		"op": "create", "kind": "check", "under": requirements[0], "serves": requirements,
		"text": "Count both lists", "fields": map[string]any{"negative_control": "Remove a row"},
	}).Nodes[0]
	coverage := readCoverage(t, r.handler, r.issue.Key)
	if coverage.HasPlan || len(coverage.Requirements) != 2 || len(coverage.Gaps) != 2 {
		t.Fatalf("without a plan: %+v", coverage)
	}
	for _, row := range coverage.Requirements {
		if row.Checks != 1 || !slices.Contains(requirements, row.Ref) || !slices.Equal(row.Gaps, []string{"has no plan task"}) ||
			!slices.Contains(coverage.Gaps, row.Ref+" has no plan task") {
			t.Fatalf("expected coverage from one shared check: %+v", row)
		}
	}
	res := recordResult(t, r.handler, r.issue.Key, resultBody(check.Address, "pass", headCommit, nil))
	requireTaken(t, "record the shared result", res, http.StatusCreated)
	checks := readResultsAt(t, r.handler, r.issue.Key, headCommit).Checks
	slices.Sort(requirements)
	if len(checks) != 1 || checks[0].Ref != check.Address || !slices.Equal(checks[0].Serves, requirements) || len(checks[0].Requirements) != 2 || len(checks[0].Results) != 1 || checks[0].Results[0].ID != decodeBody[recordedResult](t, res).Result.ID {
		t.Fatalf("shared check or result identity lost: %+v", checks)
	}
	result, found, err := refs.Node(refs.WithResultNodes(t.Context()), r.database.Pool, model.Actor{Viewer: model.ServerViewer}, refs.ResultNodeKind, checks[0].Results[0].ID, false)
	if err != nil || !found || result.Parent == nil || result.Parent.Ref != check.Address {
		t.Fatalf("result parent %v, found %t, err %v, want %s", result.Parent, found, err, check.Address)
	}
	plan := uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue.Key, "plan.md", planTaskServing("both", strings.Join(requirements, " ")))
	ref := "dispatch://" + r.issue.Key + "/artifact/" + plan.Artifact.Slug + "#b-both"
	for _, state := range []string{"proposed", "live"} {
		requireTaken(t, "change the task state", writeStateAs(t, r.handler, r.issue.Key, ref, state, "alice"), http.StatusOK)
		got := readCoverage(t, r.handler, r.issue.Key)
		if !got.HasPlan || len(got.Requirements) != 2 {
			t.Fatalf("missing plan or requirements: %+v", got)
		}
		for _, row := range got.Requirements {
			if (row.PlanTasks == 0) != (state == "proposed") || slices.Contains(row.Gaps, noPlanTaskReason) != (state == "proposed") {
				t.Fatalf("task %s: %+v", state, row)
			}
		}
	}
}

func TestPrivateBlockEditIsIndistinguishableFromAnAbsentBlock(t *testing.T) {
	r := newSettleRig(t)
	createDuplicateTestProject(t, r.handler, "PUB")
	other := requireCreatedIssue(t, r.asAlice(http.MethodPost, "/api/v1/issues", map[string]any{"project": "PUB", "title": "Public"}))
	private := uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue.Key, "limits.md", twoRequirements)
	makeConversationFixturePrivate(t, r.database)
	for _, id := range []string{"r1", "nonexistent"} {
		target := "dispatch://" + r.issue.Key + "/artifact/" + private.Artifact.Slug + "#b-" + id
		op := map[string]any{"op": "text", "node": target, "text": "Do not store"}
		res := conversationOperation(other.Key, op, r.asAlice)
		requireRefusedNaming(t, "inaccessible private target", res, http.StatusNotFound, "NOT_FOUND")
	}
}

func TestOnlyAnOrdinaryPersonMessageQualifies(t *testing.T) {
	r := newSettleRig(t)
	message := func(as sender) string {
		posted := r.posted(t, "store the message", "/messages", as, map[string]any{"body": "Keep the original order."})
		return "dispatch://message/" + decodeBody[struct{ ID string }](t, posted).ID
	}
	requireRefusedNaming(t, "a session is not the person", conversationOperation(r.issue.Key, requirementFrom(message(r.asFirst)), r.asFirst), http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	createConversationNode(t, r, r.asFirst, requirementFrom(message(r.asAlice)))
}

func TestConversationQualifiesTheCommentActuallyAnswered(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	post := func(body string, parent, ask string, who sender) string {
		t.Helper()
		input := map[string]any{"body": body}
		if parent != "" {
			input["reply_to"] = parent
		}
		if ask != "" {
			input["ask_id"] = ask
		}
		return decodeBody[struct{ ID string }](t, r.posted(t, body, "/comments", who, input)).ID
	}
	root := post("How many?", "", "", r.asFirst)
	nested := post("How many exports?", root, "", r.asSecond)
	post("Both exports.", nested, "", r.asAlice)
	ask := strings.TrimPrefix(conversationSource(t, r, false), "dispatch://ask/")
	clarification := post("Do you mean archived exports?", "", ask, r.asFirst)
	post("Yes, both archived exports.", clarification, "", r.asAlice)
	refused := conversationOperation(r.issue.Key, requirementFrom("dispatch://comment/"+root), r.asFirst)
	requireRefusedNaming(t, "reply to a descendant is not a reply to its root", refused, http.StatusBadRequest, "NODE_NEEDS_SOURCE")
	for _, id := range []string{nested, clarification} {
		created := createConversationNode(t, r, r.asFirst, requirementFrom("dispatch://comment/"+id)).Nodes[0]
		if created.Address == "" || created.State != "proposed" {
			t.Fatalf("the actual answer to %s must qualify the stored parent: %+v", id, created)
		}
	}
}
