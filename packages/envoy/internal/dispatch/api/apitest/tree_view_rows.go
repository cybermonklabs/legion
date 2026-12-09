package apitest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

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
			if node.Decision == nil || node.Decision.DecidedBy == nil || *node.Decision.DecidedBy != (model.IssueTreeDecider{Kind: "session", ID: "tree-titled", Title: "The stamped tree title"}) {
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
	for _, row := range cases {
		read := TreeJSON(t, send(http.MethodGet, "/api/v1/issues/"+f.Issue+"/tree?"+row.query, nil, ""))
		TreeSelection(t, read, "tree", row.members, row.contexts)
		for _, node := range read.Nodes {
			if node.Kind != "result" {
				continue
			}
			parent := f.VerificationKey + "#c1"
			if node.ID == f.ChildResult {
				parent = f.ChildVerificationKey + "#cx"
			}
			if node.Result == nil || node.Result.ID != node.ID || node.Parent == nil || node.Parent.Kind != "block" || node.Parent.ID != parent {
				t.Errorf("T03 kind=result keeps each real result under its check: %+v, want parent %s", node, parent)
			}
		}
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
		{"historical-spec-unavailable", "view=spec&v=1", "v"}, {"historical-verification-unavailable", "view=verification&v=1", "v"}, {"historical-decisions-unavailable", "view=decisions&v=1", "v"},
		{"empty-version-alias", "version=", "version"}, {"version-alias", "version=1", "version"}, {"version-with-view", "view=spec&version=1", "version"},
		{"duplicate-view", "view=spec&view=spec", "view"}, {"duplicate-v", "view=spec&v=1&v=1", "v"},
		{"duplicate-version", "version=1&version=1", "version"}, {"duplicate-cursor", "cursor=x&cursor=x", "cursor"},
		{"duplicate-comment-window", "comments_before=x&comments_before=x", "comments_before"}, {"duplicate-session", "session=x&session=x", "session"},
		{"malformed-cursor", "cursor=not-a-cursor", "cursor"}, {"empty-cursor", "cursor=", "cursor"},
		{"malformed-comment-window", "comments_before=not-a-window", "comments_before"}, {"empty-comment-window", "comments_before=", "comments_before"},
	}
}

func CheckTreeQueryError(t testing.TB, send TreeSend, issue string, row TreeQueryError) {
	t.Helper()
	answer := send(http.MethodGet, "/api/v1/issues/"+issue+"/tree?"+row.Query, nil, "")
	var refusal struct{ Code, Error string }
	if err := json.Unmarshal(answer.Body, &refusal); err != nil {
		t.Fatalf("T07 %s refusal JSON: %v: %s", row.Name, err, answer.Body)
	}
	if answer.Status != 400 || refusal.Code != "INVALID_QUERY" || !strings.Contains(refusal.Error, row.Parameter) {
		t.Errorf("T07 %s: got %d %s, want INVALID_QUERY naming %s", row.Name, answer.Status, answer.Body, row.Parameter)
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
