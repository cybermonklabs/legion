package apitest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TreeViewFixture's identities come from write receipts and source documents. No expected
// membership, count or role is learned from the tree route being checked.
type TreeViewFixture struct {
	Project, Issue, Spec, SpecKey, Verification, VerificationKey string
	Child, ChildSpec, ChildSpecKey, ChildVerificationKey         string
	Zero, ZeroSpec, ZeroSpecKey                                  string
	Open, Answered, Declined, Approval                           string
	Result, ChildResult                                          string
	OnRequirement, OnCheck, OnUnselectedText                     string
	Titled, Untitled, Constraint                                 string
}

func TreeRequire(t testing.TB, send TreeSend, method, path string, body any, session string, status int) TreeAnswer {
	t.Helper()
	answer := send(method, path, body, session)
	if answer.Status != status {
		t.Fatalf("fixture %s %s: status %d, want %d: %s", method, path, answer.Status, status, answer.Body)
	}
	return answer
}

func TreeWriteID(t testing.TB, answer TreeAnswer) string {
	t.Helper()
	var wrote struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.Body, &wrote); err != nil || wrote.ID == "" {
		t.Fatalf("fixture write id: %v: %d %s", err, answer.Status, answer.Body)
	}
	return wrote.ID
}

func TreeRecordResult(t testing.TB, send TreeSend, issue, check, verdict, commit string) model.CheckResult {
	t.Helper()
	project, _, _ := strings.Cut(issue, "-")
	TreeRequire(t, send, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders",
		map[string]any{"holders": []map[string]string{{"role": "tester", "session": "tree-recorder"}}},
		"legion-daemon:"+project, http.StatusOK)
	image, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jU1kAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	uploaded := TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		TreeUpload{Name: "result-image.png", ContentType: "image/png", Content: image}, "", http.StatusCreated)
	var picture struct {
		Artifact model.Artifact `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded.Body, &picture); err != nil || picture.Artifact.Kind != "image" {
		t.Fatalf("real result image fixture: %v: %s", err, uploaded.Body)
	}
	body := map[string]any{"check": check, "verdict": verdict, "commit": commit,
		"surface": "api", "run": "go test ./tree", "observed": "The real process answered.",
		"negative_control": "Remove the required node; the membership assertion fails.",
		"screenshots":      []string{"dispatch://" + issue + "/artifact/" + picture.Artifact.Slug}}
	if verdict == "fail" {
		body["failed"] = 2
		body["skipped"] = 1
		body["excluded"] = 1
	}
	answer := TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, "tree-recorder", http.StatusCreated)
	var wrote struct {
		Result model.CheckResult `json:"result"`
	}
	if err := json.Unmarshal(answer.Body, &wrote); err != nil || wrote.Result.ID == "" {
		t.Fatalf("fixture result receipt: %v: %s", err, answer.Body)
	}
	return wrote.Result
}

func SeedTreeViewFixture(t testing.TB, database Database, send TreeSend, project string) TreeViewFixture {
	t.Helper()
	ctx := context.Background()
	TreeRequire(t, send, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "Tree views"}, "", 201)
	f := TreeViewFixture{Project: project}
	spec := ":::callout{#memo}\nOpening memo.\n:::\n\n:::callout{#not-memo}\nNot the opening memo.\n:::\n\n" +
		"::::callout{#outer}\nRequirement context.\n\n:::requirement{#r1}\nFirst requirement.\n:::\n::::\n\n" +
		":::requirement{#r2}\nSecond requirement.\n:::\n\n:::requirement{#unserved}\nCompulsory unserved requirement.\n:::\n\n" +
		"::::decision{#d1 uncertainty=\"low\"}\nKeep the original sources.\n\n:::reading{#g1}\nThe recorded reading.\n:::\n::::\n"
	created := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Views of one walk", "spec": spec, "force": true}, "", 201)
	f.Issue, f.Spec = TreeCreatedIssue(t, created)
	f.SpecKey = TreeRefKey(t, database, f.Spec)
	verification := ":::check{#c1 serves=\"dispatch://" + f.Issue + "/spec#b-r1 dispatch://" + f.Issue + "/spec#b-r2\" surface=\"api\" run=\"go test ./tree\"}\nOwn check.\n:::\n"
	f.Verification = TreeUploadedDocument(t, send, f.Issue, "verification.md", verification)
	f.VerificationKey = TreeRefKey(t, database, f.Verification)
	f.Result = TreeRecordResult(t, send, f.Issue, "c1", "pass", strings.Repeat("a", 40)).ID
	child := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Child with its own spec", "parent": f.Issue, "spec": ":::callout{#child-memo}\nChild own spec.\n:::\n", "force": true}, "", 201)
	f.Child, f.ChildSpec = TreeCreatedIssue(t, child)
	f.ChildSpecKey = TreeRefKey(t, database, f.ChildSpec)
	childDocument := TreeUploadedDocument(t, send, f.Child, "verification.md", ":::check{#cx serves=\"dispatch://"+f.Issue+"/spec#b-r2 dispatch://"+f.Issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./child\"}\nChild check.\n:::\n")
	f.ChildVerificationKey = TreeRefKey(t, database, childDocument)
	f.ChildResult = TreeRecordResult(t, send, f.Child, "cx", "fail", strings.Repeat("b", 40)).ID
	zero := TreeRequire(t, send, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "No checks", "spec": ":::requirement{#z1}\nZero check one.\n:::\n\n:::requirement{#z2}\nZero check two.\n:::\n", "force": true}, "", 201)
	f.Zero, f.ZeroSpec = TreeCreatedIssue(t, zero)
	f.ZeroSpecKey = TreeRefKey(t, database, f.ZeroSpec)
	ask := func(question string) string {
		return TreeWriteID(t, TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+f.Issue+"/asks", map[string]any{
			"question": question, "options": []map[string]string{{"label": "Keep: exactly"}, {"label": "Change: not now"}}}, "", 201))
	}
	f.Open, f.Answered, f.Declined = ask("Open question?\nKeep its bytes."), ask("Keep the source?"), ask("Change the words?")
	TreeRequire(t, send, http.MethodPost, "/api/v1/asks/"+f.Answered+"/answer", map[string]any{"selected": []string{"Keep: exactly"}, "text": "Keep it whole.\nNo rewrite.", "expected_edited_at": nil}, "", 200)
	TreeRequire(t, send, http.MethodPost, "/api/v1/asks/"+f.Declined+"/decline", map[string]any{"note": "No change.\nKeep this note."}, "", 200)
	approval := TreeRequire(t, send, http.MethodPost, "/api/v1/artifacts/"+f.Spec+"/approval-requests", map[string]any{}, "tree-agent", 201)
	var requested struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(approval.Body, &requested); err != nil || requested.Ask.ID == "" {
		t.Fatalf("approval fixture: %v: %s", err, approval.Body)
	}
	f.Approval = requested.Ask.ID
	for index, id := range []string{f.Open, f.Answered, f.Declined, f.Approval} {
		if _, err := database.Exec(ctx, `update asks set created_at = $2 where id = $1::uuid`, id, time.Date(2026, 1, 2, 0, 0, index, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	anchored := func(document, quote string) string {
		return TreeWriteID(t, TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{"body": "On " + quote,
			"anchor": map[string]any{"artifact": document, "quote": quote}}, "tree-agent", 201))
	}
	f.OnRequirement, f.OnCheck, f.OnUnselectedText = anchored(f.Spec, "First requirement."), anchored(f.Verification, "Own check."), anchored(f.Spec, "Not the opening memo.")
	for index, id := range []string{f.OnRequirement, f.OnCheck, f.OnUnselectedText} {
		if _, err := database.Exec(ctx, `update comments set created_at = $2 where id = $1::uuid`, id, time.Date(2026, 1, 3, 0, 0, index, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	for _, doc := range []struct{ name, block, session, title string }{
		{"titled.md", "t1", "tree-titled", "The stamped tree title"}, {"untitled.md", "u1", "tree-untitled", ""},
	} {
		body := map[string]any{"name": doc.name, "content": ":::decision{#" + doc.block + "}\nA session's decision.\n:::\n"}
		if doc.title != "" {
			body["actor"] = map[string]any{"origin": map[string]any{"session_title": doc.title}}
		}
		answer := TreeRequire(t, send, http.MethodPost, "/api/v1/issues/"+f.Issue+"/artifacts", body, doc.session, 201)
		var uploaded struct {
			Artifact model.Artifact `json:"artifact"`
		}
		if err := json.Unmarshal(answer.Body, &uploaded); err != nil || uploaded.Artifact.ID == "" {
			t.Fatalf("session document fixture: %v %s", err, answer.Body)
		}
		id := TreeRefKey(t, database, uploaded.Artifact.ID) + "#" + doc.block
		if doc.title != "" {
			f.Titled = id
		} else {
			f.Untitled = id
		}
	}
	f.Constraint = uuid.NewString()
	if _, err := database.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('constraint', $1, 'constraint', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, f.Constraint); err != nil {
		t.Fatal(err)
	}
	for _, tuple := range []struct{ fromKind, from, kind, toKind, to string }{
		{"constraint", f.Constraint, "part_of", "issue", f.Issue}, {"constraint", f.Constraint, "text", "value", "Retain the complete context."},
		{"block", f.SpecKey + "#r1", "constrained_by", "constraint", f.Constraint}, {"block", f.SpecKey + "#d1", "shaped", "block", f.SpecKey + "#r1"},
	} {
		if _, err := database.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}', 0, true)`, tuple.fromKind, tuple.from, tuple.kind, tuple.toKind, tuple.to); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// TreeSelection checks exact selected preorder and the complete independent context set. It also
// rejects duplicate identities and tuples whose detached context has not arrived with the page.
func TreeSelection(t testing.TB, read model.IssueTreeRead, role string, members, contexts []string) {
	t.Helper()
	var selected, carried []string
	seen := map[string]bool{}
	for _, node := range read.Nodes {
		id := node.Kind + ":" + node.ID
		if seen[id] {
			t.Errorf("T03 one identity: %s returned twice", id)
		}
		seen[id] = true
		switch node.Role {
		case role:
			selected = append(selected, id)
		case "context":
			carried = append(carried, id)
		default:
			t.Errorf("selection returned unexpected role %s on %s", node.Role, id)
		}
	}
	if !slices.Equal(selected, members) {
		t.Errorf("T03 exact selected preorder: got %v, want %v", selected, members)
	}
	slices.Sort(carried)
	if want := slices.Sorted(slices.Values(contexts)); !slices.Equal(carried, want) {
		t.Errorf("T03 exact required context: got %v, want %v", carried, want)
	}
}

// TreeUnservedRequirementError is shared by the real API/native rows and their independent
// omission control. Its expected identity and zero come from the fixture, not the response.
func TreeUnservedRequirementError(read model.IssueTreeRead, id string) error {
	for _, node := range read.Nodes {
		if node.Kind == "block" && node.ID == id {
			if node.Role != "context" || node.Checks == nil || *node.Checks != 0 {
				return fmt.Errorf("T03 compulsory unserved requirement: %s has role=%s checks=%v, want context and 0", id, node.Role, node.Checks)
			}
			return nil
		}
	}
	return fmt.Errorf("T03 compulsory unserved requirement: %s is missing", id)
}

func TreeCheckViewPayloads(t testing.TB, f TreeViewFixture, send TreeSend, read model.IssueTreeRead) {
	t.Helper()
	byID := map[string]model.IssueTreeNode{}
	for _, node := range read.Nodes {
		byID[node.ID] = node
	}
	for _, owner := range []string{f.Issue, f.Child} {
		answer := TreeRequire(t, send, http.MethodGet, "/api/v1/issues/"+owner+"/results", nil, "", 200)
		var legacy struct {
			Checks []model.CheckBlock `json:"checks"`
		}
		if err := json.Unmarshal(answer.Body, &legacy); err != nil {
			t.Fatal(err)
		}
		for _, check := range legacy.Checks {
			key := f.VerificationKey
			if owner == f.Child {
				key = f.ChildVerificationKey
			}
			node := byID[key+"#"+check.BlockID]
			if node.Check == nil || node.Check.TextSHA256 != check.SHA256 || node.Check.ChangedVersion != check.Version || !reflect.DeepEqual(node.Check.ComparedWith, check.ComparedWith) || node.Check.ComparedNothing != check.ComparedNothing || !reflect.DeepEqual(node.Check.PassStands, check.PassStands) || !reflect.DeepEqual(node.Check.CI, check.CI) {
				t.Errorf("C01 unchanged legacy check/comparison answer: %s got %+v, want %+v", node.ID, node.Check, check)
			}
			for _, result := range check.Results {
				got := byID[result.ID]
				if got.Result == nil || !reflect.DeepEqual(got.Result, &result) {
					t.Errorf("C03 complete result/provenance/retraction payload: %s got %+v, want %+v", result.ID, got.Result, result)
				}
				if got.Parent == nil || got.Parent.ID != key+"#"+check.BlockID {
					t.Errorf("C02 one result under its check: %+v", got)
				}
			}
		}
	}
	for _, requirement := range []struct {
		id    string
		count int
	}{{"r1", 2}, {"r2", 2}, {"unserved", 0}} {
		node := byID[f.SpecKey+"#"+requirement.id]
		if node.Checks == nil || *node.Checks != requirement.count {
			t.Errorf("C01 legacy serves counts: %s got %v, want %d", requirement.id, node.Checks, requirement.count)
		}
	}
	for _, id := range []string{f.ChildVerificationKey + "#cx", f.ChildResult} {
		node := byID[id]
		if node.Issue != f.Child || !node.ReadOnly || node.Role != "context" {
			t.Errorf("T03 foreign evidence issue/read-only context: %+v", node)
		}
	}
}

// TreeViewPages uses the route's existing two bounds and exact continuation counts for a supplied
// view/filter. The fixture supplies total membership independently; the page is never its oracle.
func TreeViewPages(t testing.TB, send TreeSend, issue string, selection url.Values, cap int) []model.IssueTreeRead {
	t.Helper()
	query := url.Values{}
	for key, values := range selection {
		query[key] = slices.Clone(values)
	}
	var pages []model.IssueTreeRead
	seen, cursors := map[string]bool{}, map[string]bool{}
	for {
		answer := send(http.MethodGet, "/api/v1/issues/"+issue+"/tree?"+query.Encode(), nil, "")
		if len(answer.Body) > contracts.TreePageMaxBytes {
			t.Fatal("T09 page byte bound includes selected context")
		}
		page := TreeJSON(t, answer)
		if len(page.Nodes) > cap {
			t.Fatalf("T09 page node bound includes selected context: %d > %d", len(page.Nodes), cap)
		}
		for _, node := range page.Nodes {
			id := node.Kind + ":" + node.ID
			if seen[id] {
				t.Fatalf("T08 selected node appears twice: %s", id)
			}
			seen[id] = true
		}
		for _, tuple := range page.Tuples {
			if tuple.To.Kind == "constraint" || tuple.To.Kind == "person" || tuple.To.Kind == "session" {
				if !seen[tuple.To.Kind+":"+tuple.To.ID] {
					t.Errorf("T06 context on first tuple-reference page: %+v", tuple)
				}
			}
		}
		pages = append(pages, page)
		if page.Cursor == nil {
			if page.Remaining != nil {
				t.Fatal("T08 final remaining must be null")
			}
			break
		}
		if page.Remaining == nil || *page.Remaining <= 0 || cursors[*page.Cursor] {
			t.Fatal("T08 cursor must advance with positive remaining")
		}
		cursors[*page.Cursor] = true
		query.Set("cursor", *page.Cursor)
	}
	remaining := 0
	for index := len(pages) - 1; index >= 0; index-- {
		if pages[index].Cursor != nil && *pages[index].Remaining != remaining {
			t.Errorf("T08 exact selected continuation count: got %d, want %d", *pages[index].Remaining, remaining)
		}
		remaining += len(pages[index].Nodes)
	}
	return pages
}
