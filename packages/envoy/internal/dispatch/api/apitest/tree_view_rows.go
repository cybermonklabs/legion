package apitest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func CheckTreeViews(t testing.TB, f TreeViewFixture, send TreeSend) {
	t.Helper()
	read := func(issue, view string) model.IssueTreeRead {
		page := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+issue+"/tree?view="+view, nil, ""))
		if page.View != view || page.Converted {
			t.Errorf("T03 selected unswitched view: got view=%q converted=%v", page.View, page.Converted)
		}
		return page
	}
	root := "issue:" + f.Issue
	r1, r2, unserved := "block:"+f.SpecKey+"#r1", "block:"+f.SpecKey+"#r2", "block:"+f.SpecKey+"#unserved"
	spec := read(f.Issue, "spec")
	TreeSelection(t, spec, "query", []string{"block:" + f.SpecKey + "#memo", r1, r2, unserved},
		[]string{root, "block:" + f.SpecKey + "#outer", "comment:" + f.OnRequirement, "block:" + f.SpecKey + "#d1", "constraint:" + f.Constraint})
	var order []string
	for _, node := range spec.Nodes {
		order = append(order, node.ID)
	}
	wantOrder := []string{f.Issue, f.SpecKey + "#memo", f.OnRequirement, f.SpecKey + "#outer", f.SpecKey + "#r1", f.SpecKey + "#r2", f.SpecKey + "#unserved", f.SpecKey + "#d1", f.Constraint}
	if !slices.Equal(order, wantOrder) {
		t.Errorf("T03 exact spec/context preorder: got %v, want %v", order, wantOrder)
	}
	verification := read(f.Issue, "verification")
	TreeSelection(t, verification, "query", []string{"block:" + f.VerificationKey + "#c1", "result:" + f.Result},
		[]string{root, "block:" + f.SpecKey + "#outer", r1, r2, unserved, "comment:" + f.OnRequirement, "comment:" + f.OnCheck,
			"issue:" + f.Child, "block:" + f.ChildVerificationKey + "#cx", "result:" + f.ChildResult, "block:" + f.SpecKey + "#d1", "constraint:" + f.Constraint})
	if err := TreeUnservedRequirementError(verification, f.SpecKey+"#unserved"); err != nil {
		t.Error(err)
	}
	TreeCheckViewPayloads(t, f, send, verification)
	decisions := read(f.Issue, "decisions")
	TreeSelection(t, decisions, "query", []string{"ask:" + f.Open, "ask:" + f.Answered, "ask:" + f.Declined,
		"block:" + f.SpecKey + "#d1", "block:" + f.SpecKey + "#g1", "block:" + f.Titled, "block:" + f.Untitled},
		[]string{root, "person:alice", "session:tree-titled", "session:tree-untitled"})
	for _, node := range decisions.Nodes {
		switch node.ID {
		case f.Open:
			if node.Text != "Open question?\nKeep its bytes." || node.Ask == nil || node.Ask.AnswerState != "open" || node.Ask.Answer != nil || node.Ask.Declined {
				t.Errorf("T04 verbatim open question: %+v", node)
			}
		case f.Answered:
			if node.Text != "Keep the source?" || node.Ask == nil || node.Ask.AnswerState != "answered" || node.Ask.Answer == nil || *node.Ask.Answer != "Keep it whole.\nNo rewrite." || node.Ask.Declined || node.Decision == nil {
				t.Errorf("T04 verbatim answered question: %+v", node)
			}
		case f.Declined:
			if node.Ask == nil || !node.Ask.Declined || node.Ask.Answer != nil || node.Decision != nil || node.Ask.Resolution == nil || node.Ask.Resolution.Kind != "declined" || node.Ask.DeclinedNote == nil || *node.Ask.DeclinedNote != "No change.\nKeep this note." {
				t.Errorf("T04 declined is not an answered question: %+v", node)
			}
		case f.Titled:
			if node.Decision == nil || node.Decision.DecidedBy == nil || *node.Decision.DecidedBy != (model.DecisionDecider{Kind: "session", ID: "tree-titled", Title: "The stamped tree title"}) {
				t.Errorf("T04 actual stamped decider title: %+v", node.Decision)
			}
		case f.Untitled:
			if node.Decision == nil || node.Decision.DecidedBy == nil || node.Decision.DecidedBy.ID != "tree-untitled" {
				t.Errorf("T04 actual untitled decider identity: %+v", node.Decision)
			} else {
				raw, err := json.Marshal(node.Decision.DecidedBy)
				if err != nil || strings.Contains(string(raw), `"title"`) {
					t.Errorf("T04 absent session title stays absent: %s (%v)", raw, err)
				}
			}
		case f.Approval:
			t.Error("T04 approval request is not a question-query member")
		}
		if node.Kind == "ask" && node.Ask != nil {
			if len(node.Ask.Options) != 2 || node.Ask.Options[0].Label != "Keep: exactly" || node.Ask.Options[1].Label != "Change: not now" {
				t.Errorf("T04 verbatim options: %+v", node.Ask.Options)
			}
		}
	}
	child := read(f.Child, "spec")
	TreeSelection(t, child, "query", []string{"block:" + f.ChildSpecKey + "#child-memo"},
		[]string{"issue:" + f.Child, r1, r2, "block:" + f.SpecKey + "#d1", "constraint:" + f.Constraint})
	for _, node := range child.Nodes {
		if node.ID == f.SpecKey+"#r1" || node.ID == f.SpecKey+"#r2" {
			if node.Issue != f.Issue || !node.ReadOnly {
				t.Errorf("T03 child ancestor requirement ownership: %+v", node)
			}
		}
		if node.Supertag == "check" {
			t.Errorf("T03 child checks are not spec query members: %+v", node)
		}
	}
}

func CheckTreeKinds(t testing.TB, f TreeViewFixture, send TreeSend) {
	t.Helper()
	cases := []struct {
		query             string
		members, contexts []string
	}{
		{"kind=callout", []string{"block:" + f.SpecKey + "#memo"}, []string{"issue:" + f.Issue}},
		{"kind=issue", []string{"issue:" + f.Child}, []string{"issue:" + f.Issue}},
		{"kind=constraint", []string{"constraint:" + f.Constraint}, []string{"issue:" + f.Issue}},
		{"kind=ask", []string{"ask:" + f.Open, "ask:" + f.Answered, "ask:" + f.Declined, "ask:" + f.Approval}, []string{"issue:" + f.Issue, "artifact:" + f.SpecKey, "person:alice"}},
		{"kind=check", []string{"block:" + f.VerificationKey + "#c1", "block:" + f.ChildVerificationKey + "#cx"},
			[]string{"issue:" + f.Issue, "issue:" + f.Child, "block:" + f.SpecKey + "#r1", "block:" + f.SpecKey + "#r2", "comment:" + f.OnRequirement, "comment:" + f.OnCheck}},
		{"kind=result", []string{"result:" + f.Result, "result:" + f.ChildResult},
			[]string{"issue:" + f.Issue, "block:" + f.VerificationKey + "#c1", "issue:" + f.Child, "block:" + f.ChildVerificationKey + "#cx", "comment:" + f.OnCheck}},
		{"kind=check&kind=result&kind=check", []string{"block:" + f.VerificationKey + "#c1", "result:" + f.Result, "block:" + f.ChildVerificationKey + "#cx", "result:" + f.ChildResult},
			[]string{"issue:" + f.Issue, "issue:" + f.Child, "block:" + f.SpecKey + "#r1", "block:" + f.SpecKey + "#r2", "comment:" + f.OnRequirement, "comment:" + f.OnCheck}},
	}
	// The no-view read is exercised, but it supplies none of the expected filtered members.
	whole := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree", nil, ""))
	if whole.View != "" {
		t.Error("T03 no view keeps the whole walk")
	}
	resultChecks := map[string]string{f.Result: f.VerificationKey + "#c1", f.ChildResult: f.ChildVerificationKey + "#cx"}
	for _, row := range cases {
		read := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+row.query, nil, ""))
		TreeSelection(t, read, "tree", row.members, row.contexts)
		CheckTreeResultsUnderChecks(t, read, resultChecks)
	}
	left := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=check&kind=result", nil, "")
	right := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=result&kind=check&kind=result", nil, "")
	if string(left.Body) != string(right.Body) {
		t.Error("T07 reordered/deduplicated OR filters must answer the same bytes")
	}
}

type TreeQueryError struct{ Name, Query, Parameter string }

func TreeQueryErrors() []TreeQueryError {
	return []TreeQueryError{
		{"empty-kind", "kind=", "kind"}, {"unknown-kind", "kind=unknown", "kind"}, {"generic-block", "kind=block", "kind"},
		{"empty-view", "view=", "view"}, {"unknown-view", "view=unknown", "view"}, {"plan-not-served", "view=plan", "view"},
		{"kind-with-view", "kind=check&view=spec", "kind"}, {"kind-with-empty-view", "kind=check&view=", "kind"},
		{"kind-with-v", "kind=check&v=1", "kind"}, {"kind-with-empty-v", "kind=check&v=", "kind"},
		{"v-without-view", "v=1", "v"}, {"empty-v-without-view", "v=", "v"},
		{"empty-v", "view=spec&v=", "v"}, {"noninteger-v", "view=spec&v=no", "v"}, {"zero-v", "view=spec&v=0", "v"},
		{"negative-v", "view=spec&v=-1", "v"}, {"overflow-v", "view=spec&v=2147483648", "v"},
		{"historical-spec-unavailable", "view=spec&v=1", "v"}, {"historical-verification-unavailable", "view=verification&v=1", "v"}, {"historical-decisions-unavailable", "view=decisions&v=1", "v"}, {"historical-conversation-unavailable", "view=conversation&v=1", "v"}, {"historical-graph-unavailable", "view=graph&v=1", "v"},
		{"empty-version-alias", "version=", "version"}, {"version-alias", "version=1", "version"}, {"version-with-view", "view=spec&version=1", "version"},
		{"duplicate-view", "view=spec&view=spec", "view"}, {"duplicate-v", "view=spec&v=1&v=1", "v"},
		{"duplicate-version", "version=1&version=1", "version"}, {"duplicate-cursor", "cursor=x&cursor=x", "cursor"},
		{"duplicate-comment-window", "comments_before=x&comments_before=x", "comments_before"}, {"duplicate-session", "session=x&session=x", "session"},
		{"malformed-cursor", "cursor=not-a-cursor", "cursor"}, {"empty-cursor", "cursor=", "cursor"},
		{"malformed-comment-window", "comments_before=not-a-window", "comments_before"}, {"empty-comment-window", "comments_before=", "comments_before"},
		{"frame-without-view", "frame=1", "frame"}, {"frame-empty-without-view", "frame=", "frame"}, {"frame-with-kind", "kind=check&frame=1", "frame"},
		{"frame-empty-with-view", "view=spec&frame=", "frame"}, {"frame-invalid", "view=spec&frame=yes", "frame"}, {"duplicate-frame", "view=spec&frame=1&frame=1", "frame"},
	}
}

func CheckTreeQueryError(t testing.TB, send TreeSend, version, issue string, row TreeQueryError) {
	t.Helper()
	answer := send(http.MethodGet, version+"/issues/"+issue+"/tree?"+row.Query, nil, "")
	var refusal struct{ Code, Error string }
	if err := json.Unmarshal(answer.Body, &refusal); err != nil {
		t.Fatalf("T07 %s %s refusal JSON: %v: %s", version, row.Name, err, answer.Body)
	}
	if answer.Status != 400 || refusal.Code != "INVALID_QUERY" || !treeRefusalNames(refusal.Error, row.Parameter) {
		t.Errorf("T07 %s %s: got %d %s, want INVALID_QUERY naming %s", version, row.Name, answer.Status, answer.Body, row.Parameter)
	}
}

// treeRefusalNames reports whether a refusal's message names parameter: its first word, the text
// before its first space, is exactly parameter or parameter followed by "'s". A whole word is
// compared, so v never matches a message that opens with view, nor view one that opens with v.
func treeRefusalNames(message, parameter string) bool {
	word, _, _ := strings.Cut(message, " ")
	return word == parameter || word == parameter+"'s"
}

// CheckTreeResultsUnderChecks fails unless every result node of read is its complete result
// standing under the check block parents names for it, by result id. A result parents does not
// name fails too.
func CheckTreeResultsUnderChecks(t testing.TB, read model.IssueTreeRead, parents map[string]string) {
	t.Helper()
	for _, node := range read.Nodes {
		if node.Kind != "result" {
			continue
		}
		parent, named := parents[node.ID]
		if !named || node.Result == nil || node.Result.ID != node.ID || node.Parent == nil || node.Parent.Kind != "block" || node.Parent.ID != parent {
			t.Errorf("T03 kind=result keeps each real result under its check: %+v, want parent %s", node, parent)
		}
	}
}

// TreeKindCursor is the cursor the first page of f's issue answers under kind=check&kind=result,
// read through send at a page cap the selected checks and results do not fit in.
func TreeKindCursor(t testing.TB, f TreeViewFixture, send TreeSend) string {
	t.Helper()
	first := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?kind=check&kind=result", nil, ""))
	if first.Cursor == nil {
		t.Fatal("the kind=check&kind=result fixture must require a continuation")
	}
	return *first.Cursor
}

// TreeKindCursorError is the row name's refusal of cursor, a TreeKindCursor, sent back beside the
// filter it was answered for: one sent by another reader, to another issue, or once its source
// changed.
func TreeKindCursorError(name, cursor string) TreeQueryError {
	return TreeQueryError{Name: name, Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"}
}

// TreeCursorQueryErrors are the refusals of cursor, a TreeKindCursor of f's issue, sent back
// beside another kind filter, beside one that walks the same nodes, beside a view, and beside
// another comment window. f holds no plan task, so beside kind=plan_task the read walks the
// cursor's own nodes and its source digest agrees: only the cursor's own filter refuses it.
func TreeCursorQueryErrors(f TreeViewFixture, cursor string) []TreeQueryError {
	return []TreeQueryError{
		{Name: "wrong-filter", Query: url.Values{"kind": {"ask"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"},
		{Name: "same-walk-other-filter", Query: url.Values{"kind": {"check", "plan_task", "result"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"},
		{Name: "wrong-view", Query: url.Values{"view": {"spec"}, "cursor": {cursor}}.Encode(), Parameter: "cursor"},
		{Name: "wrong-comment-window", Query: url.Values{"kind": {"check", "result"}, "cursor": {cursor}, "comments_before": {TreePagePosition(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), f.OnRequirement)}}.Encode(), Parameter: "cursor"},
	}
}

// CheckTreeKindCursor fails unless cursor, a TreeKindCursor, names the block its next page starts
// at apart from the sorted filter it was answered for.
func CheckTreeKindCursor(t testing.TB, cursor string) {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		t.Fatal(err)
	}
	var held struct {
		Kind  string   `json:"k"`
		Kinds []string `json:"kinds"`
	}
	if err := json.Unmarshal(raw, &held); err != nil {
		t.Fatal(err)
	}
	if held.Kind != "block" || !slices.Equal(held.Kinds, []string{"check", "result"}) {
		t.Errorf("the cursor must keep its continuation node's kind apart from its canonical filter: %s", raw)
	}
}

// CheckTreeChangedSourceCursor rewords f's own check through send and fails unless cursor, a
// TreeKindCursor read before, is then refused naming cursor.
func CheckTreeChangedSourceCursor(t testing.TB, f TreeViewFixture, send TreeSend, cursor string) {
	t.Helper()
	TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+f.Verification+"/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Own check.", "with": "Own check changed."}}}, "", 200)
	CheckTreeQueryError(t, send, "/api/v1", f.Issue, TreeKindCursorError("changed-source", cursor))
}

// CheckTreeEquivalentKindCursors reads f's issue through send under kind=check&kind=result at a
// page cap of capNodes: the reordered, repeated filter answers the same next page from the same
// cursor, and the pages hold exactly the selected checks and results and their context.
func CheckTreeEquivalentKindCursors(t testing.TB, f TreeViewFixture, send TreeSend, capNodes int) {
	t.Helper()
	cursor := TreeKindCursor(t, f, send)
	left := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+url.Values{"kind": {"check", "result"}, "cursor": {cursor}}.Encode(), nil, "")
	right := send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+url.Values{"kind": {"result", "check", "result"}, "cursor": {cursor}}.Encode(), nil, "")
	if left.Status != 200 || right.Status != 200 || !bytes.Equal(left.Body, right.Body) {
		t.Errorf("equivalent canonical kind filters must share continuation cursors: %d %s / %d %s", left.Status, left.Body, right.Status, right.Body)
	}
	pages := TreeViewPages(t, send, f.Issue, url.Values{"kind": {"check", "result"}}, capNodes)
	TreeSelection(t, TreeJoinPages(pages), "tree",
		[]string{"block:" + f.VerificationKey + "#c1", "result:" + f.Result, "block:" + f.ChildVerificationKey + "#cx", "result:" + f.ChildResult},
		[]string{"issue:" + f.Issue, "issue:" + f.Child, "block:" + f.SpecKey + "#r1", "block:" + f.SpecKey + "#r2", "comment:" + f.OnRequirement, "comment:" + f.OnCheck})
}

// TreeVerificationPages reads f's Verification view through send in pages of at most capNodes
// nodes, which must take more than one page, and checks the compulsory unserved requirement and
// the check and result payloads of the pages joined. It answers the pages and their join.
func TreeVerificationPages(t testing.TB, f TreeViewFixture, send TreeSend, capNodes int) ([]model.IssueTreeRead, model.IssueTreeRead) {
	t.Helper()
	pages := TreeViewPages(t, send, f.Issue, url.Values{"view": {"verification"}}, capNodes)
	read := TreeJoinPages(pages)
	if len(pages) < 2 {
		t.Fatal("the Verification view fixture must span more than one bounded page")
	}
	if err := TreeUnservedRequirementError(read, f.SpecKey+"#unserved"); err != nil {
		t.Error(err)
	}
	TreeCheckViewPayloads(t, f, send, read)
	return pages, read
}

// CheckTreeUnservedControl is the omission control of TreeUnservedRequirementError: read without
// f's unserved requirement must fail that assertion by its name.
func CheckTreeUnservedControl(t testing.TB, f TreeViewFixture, read model.IssueTreeRead) {
	t.Helper()
	fault := read
	fault.Nodes = slices.DeleteFunc(slices.Clone(read.Nodes), func(node model.IssueTreeNode) bool { return node.ID == f.SpecKey+"#unserved" })
	err := TreeUnservedRequirementError(fault, f.SpecKey+"#unserved")
	if err == nil || !strings.Contains(err.Error(), "T03 compulsory unserved requirement") {
		t.Fatalf("the drop-unserved-requirement control must fail its named assertion, got %v", err)
	}
}

func TreeJoinPages(pages []model.IssueTreeRead) model.IssueTreeRead {
	var read model.IssueTreeRead
	for _, page := range pages {
		read.Nodes = append(read.Nodes, page.Nodes...)
		read.Tuples = append(read.Tuples, page.Tuples...)
	}
	return read
}
