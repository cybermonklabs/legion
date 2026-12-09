package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TreeAnswer is a real HTTP answer captured by a tree fixture's caller.
type TreeAnswer struct {
	Status int
	Header http.Header
	Body   []byte
}

// TreeSend sends JSON or a TreeUpload to Dispatch. An empty session acts as alice; a nonempty
// session uses the harness's agent credential and names that session in the body.
type TreeSend func(method, path string, body any, session string) TreeAnswer

// TreeUpload carries real file bytes through the artifact upload route.
type TreeUpload struct {
	Name, ContentType string
	Content           []byte
}

// TreeExpected is an independently enumerated node, its parent and, on a reply that names one,
// the block of its parent it names (replies_to_block). IDs come from write receipts or the
// fixture's document identities, never from a tree answer.
type TreeExpected struct {
	Kind       string              `json:"kind"`
	ID         string              `json:"id"`
	ParentKind string              `json:"parent_kind,omitempty"`
	ParentID   string              `json:"parent_id,omitempty"`
	ReplyBlock *model.IssueTreeEnd `json:"replies_to_block,omitempty"`
}

// String is the node as a failure prints it: `<kind>:<id> under <kind>:<id> re <kind>:<id>`.
func (e TreeExpected) String() string {
	text := e.Kind + ":" + e.ID
	if e.ParentKind != "" {
		text += " under " + e.ParentKind + ":" + e.ParentID
	}
	if e.ReplyBlock != nil {
		text += " re " + e.ReplyBlock.Kind + ":" + e.ReplyBlock.ID
	}
	return text
}

// TreeFixture is the unswitched owner's fixture manifest used by the in-process and named-build
// process tests. Order is the exact preorder of the tree nodes; Contexts is the exact set of the
// nodes a first page answers as context, each `<kind>:<id>`.
type TreeFixture struct {
	Issue          string                             `json:"issue"`
	Spec           string                             `json:"spec"`
	SpecKey        string                             `json:"spec_key"`
	Verification   string                             `json:"verification"`
	Plan           string                             `json:"plan"`
	Notes          string                             `json:"notes"`
	Answered       string                             `json:"answered"`
	Declined       string                             `json:"declined"`
	Approval       string                             `json:"approval"`
	Head           string                             `json:"head_comment"`
	Reply          string                             `json:"reply"`
	NestedReply    string                             `json:"nested_reply"`
	BlockReply     string                             `json:"block_reply"`
	AskComment     string                             `json:"ask_comment"`
	AskReply       string                             `json:"ask_thread_reply"`
	TextComment    string                             `json:"text_context_comment"`
	Message        string                             `json:"message"`
	MessageBlock   string                             `json:"message_block_reply"`
	Excluded       []string                           `json:"excluded"`
	Order          []TreeExpected                     `json:"order"`
	Contexts       []string                           `json:"contexts"`
	Documents      model.IssueTreeDocuments           `json:"documents"`
	Placement      map[string]int64                   `json:"placement"`
	BlockDocuments map[string]model.IssueTreeDocument `json:"block_documents"`
	Texts          map[string]string                  `json:"texts"`
	Authors        map[string]model.Actor             `json:"authors"`
	MadeAt         map[string]time.Time               `json:"made_at"`
}

// SeedTreeFixture writes every fixture object through Dispatch, one request after another, so the
// order of its writes is the order of the creation times the tree orders siblings by. database
// serves reads alone: the reference keys, the independent placement census and the creation times
// the manifest expects. It creates a memo, requirement, decision and reading, verification check
// and plan task sharing one document-local block id, ordinary unopened notes, answered and
// declined questions, an approval ask, comments, message replies, an admitted agent thread and
// excluded daemon and agent-only message threads.
func SeedTreeFixture(t testing.TB, database Database, send TreeSend) TreeFixture {
	t.Helper()
	ctx := context.Background()
	request := func(method, path string, body any, session string, status int) TreeAnswer {
		a := send(method, path, body, session)
		if a.Status != status {
			t.Fatalf("fixture %s %s: status %d, want %d: %s", method, path, a.Status, status, a.Body)
		}
		return a
	}
	decodeID := func(a TreeAnswer) string {
		var row struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(a.Body, &row); err != nil || row.ID == "" {
			t.Fatalf("fixture write has no id: %v: %s", err, a.Body)
		}
		return row.ID
	}
	request(http.MethodPost, "/api/v1/projects", map[string]any{"key": "RUONE", "name": "Tree sources"}, "", http.StatusCreated)
	spec := ":::callout{#memo}\nRead the existing sources.\n:::\n\n:::requirement{#r1}\nKeep the whole answer.\n:::\n\n::::decision{#d1 uncertainty=\"low\"}\nUse the source readers.\n\n:::reading{#g1}\nThe reader preserves identities.\n:::\n::::\n"
	a := request(http.MethodPost, "/api/v1/issues", map[string]any{"project": "RUONE", "title": "An unswitched tree", "spec": spec, "force": true}, "", http.StatusCreated)
	key, document := TreeCreatedIssue(t, a)
	f := TreeFixture{Issue: key, Spec: document, Placement: map[string]int64{}}
	f.SpecKey = TreeRefKey(t, database, f.Spec)
	upload := func(name, content string) (string, string) {
		id := TreeUploadedDocument(t, send, f.Issue, name, content)
		return id, TreeRefKey(t, database, id)
	}
	verification, verifyKey := upload("verification.md", ":::check{#same serves=\"dispatch://"+f.Issue+"/spec#b-r1\" surface=\"api\" run=\"go test ./tree\"}\nRead the tree.\n:::\n")
	plan, planKey := upload("plan.md", ":::plan_task{#same}\nShip the read.\n:::\n")
	f.Verification, f.Plan = verification, plan
	f.Notes, _ = upload("notes.md", "Notes one.\n\nNotes two.\n")
	f.Documents = model.IssueTreeDocuments{Spec: &f.Spec, Verification: &f.Verification, Plan: &f.Plan}
	ask := func(question string) string {
		return decodeID(request(http.MethodPost, "/api/v1/issues/"+f.Issue+"/asks", map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, "", http.StatusCreated))
	}
	f.Answered, f.Declined = ask("Keep the source?"), ask("Change its words?")
	request(http.MethodPost, "/api/v1/asks/"+f.Answered+"/answer", map[string]any{"selected": []string{"Yes"}, "text": "Keep it whole.", "expected_edited_at": nil}, "", http.StatusOK)
	request(http.MethodPost, "/api/v1/asks/"+f.Declined+"/decline", map[string]any{"note": "No change is needed."}, "", http.StatusOK)
	approval := request(http.MethodPost, "/api/v1/artifacts/"+f.Spec+"/approval-requests", map[string]any{}, "tree-agent", http.StatusCreated)
	var opened struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(approval.Body, &opened); err != nil || opened.Ask.ID == "" {
		t.Fatalf("fixture approval ask: %v: %s", err, approval.Body)
	}
	f.Approval = opened.Ask.ID
	comment := func(body string, fields map[string]any) string {
		return TreeComment(t, send, f.Issue, body, fields)
	}
	message := func(body, parent, block, session string) string {
		input := map[string]any{"body": body}
		if parent != "" {
			input["in_reply_to"] = parent
		}
		if block != "" {
			input["in_reply_to_block"] = block
		}
		return decodeID(request(http.MethodPost, "/api/v1/issues/"+f.Issue+"/messages", input, session, http.StatusCreated))
	}
	// Each write stamps its row's created_at as it runs, and each request waits for the answer to
	// the one before it, so the order of these writes defines the expected sibling order
	// independently of the tree reader: the three asks above, five comments, the eight messages,
	// the reply to a reply and the reply in the question's thread, then the agent's note.
	f.Head = comment("A comment block.", nil)
	f.Reply = comment("A reply.", map[string]any{"reply_to": f.Head})
	f.BlockReply = comment("A block reply.", map[string]any{"reply_to": f.Head, "reply_to_block": "b1"})
	f.AskComment = comment("Question discussion.", map[string]any{"ask_id": f.Answered})
	anchor := map[string]any{"artifact": f.Spec, "quote": "Keep the whole answer."}
	docComment := comment("Document discussion.", map[string]any{"anchor": anchor})
	f.Message = message("A message block.", "", "", "")
	messageReply := message("A message reply.", f.Message, "", "")
	f.MessageBlock = message("A message block reply.", f.Message, "b1", "")
	agent := message("An agent thread.", "", "", "tree-agent")
	human := message("A person joins.", agent, "", "")
	daemon := message("A workflow notice.", "", "", "legion-daemon:RUONE")
	daemonReply := message("A person in the daemon thread.", daemon, "", "")
	lonely := message("An agent-only thread.", "", "", "tree-agent")
	f.Excluded = []string{daemon, daemonReply, lonely}
	// A reply to a reply: the server keeps the thread's head in reply_to and the reply it
	// answers in answers. A reply to a comment of an ask's thread: it keeps the ask in ask_id,
	// the comment in answers and no reply_to (api's threadHeadFrom). The route refuses a comment
	// that sets reply_to and ask_id both.
	f.NestedReply = comment("A nested reply.", map[string]any{"reply_to": f.Reply})
	f.AskReply = comment("A reply in the question's thread.", map[string]any{"reply_to": f.AskComment})
	// An agent's note on the Verification document's returned text, in a thread no person wrote
	// in: context, which imports nothing, not even the document its loader places it under.
	f.TextComment = decodeID(request(http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"body": "An agent note on returned text.", "anchor": map[string]any{"artifact": f.Verification, "quote": "Read the tree."},
	}, "tree-agent", http.StatusCreated))
	root := func(kind, id string) TreeExpected {
		return TreeExpected{Kind: kind, ID: id, ParentKind: "issue", ParentID: f.Issue}
	}
	under := func(kind, id, parentKind, parentID string) TreeExpected {
		return TreeExpected{Kind: kind, ID: id, ParentKind: parentKind, ParentID: parentID}
	}
	// A reply's parent is the post it answers; the block it names is its pointer, never its
	// parent.
	naming := func(expected TreeExpected, blockKind, blockID string) TreeExpected {
		expected.ReplyBlock = &model.IssueTreeEnd{Kind: blockKind, ID: blockID}
		return expected
	}
	f.Order = []TreeExpected{
		{Kind: "issue", ID: f.Issue}, root("block", f.SpecKey+"#memo"),
		root("ask", f.Answered), under("comment", f.AskComment, "ask", f.Answered),
		under("comment", f.AskReply, "comment", f.AskComment), root("ask", f.Declined),
		under("ask", f.Approval, "artifact", f.SpecKey),
		root("comment", f.Head), under("comment", f.Reply, "comment", f.Head),
		under("comment", f.NestedReply, "comment", f.Reply),
		naming(under("comment", f.BlockReply, "comment", f.Head), "comment_block", "comment/"+f.Head+"#b1"),
		under("comment", docComment, "artifact", f.SpecKey),
		root("message", f.Message), under("message", messageReply, "message", f.Message),
		naming(under("message", f.MessageBlock, "message", f.Message), "message_block", "message/"+f.Message+"#b1"),
		root("message", agent), under("message", human, "message", agent),
		root("block", f.SpecKey+"#r1"), root("block", f.SpecKey+"#d1"),
		under("block", f.SpecKey+"#g1", "block", f.SpecKey+"#d1"),
		root("block", verifyKey+"#same"), root("block", planKey+"#same"),
	}
	// The spec's document, which the approval ask and the document comment stand under; the
	// person who decided the answered ask and the decision; and the agent's note on returned text.
	f.Contexts = []string{"artifact:" + f.SpecKey, "comment:" + f.TextComment, "person:alice"}
	for _, node := range f.Order {
		if node.Kind != "block" {
			continue
		}
		var seq int64
		if err := database.QueryRow(ctx, `select t.seq from graph_tuples t where t.from_kind = 'block' and t.from_id = $1 and t.kind = 'part_of' and t.asserted order by t.seq desc limit 1`, node.ID).Scan(&seq); err != nil {
			t.Fatalf("fixture placement of %s: %v", node.ID, err)
		}
		f.Placement[node.ID] = seq
	}
	f.Texts = map[string]string{
		f.Issue: "An unswitched tree", f.Answered: "Keep the source?", f.Declined: "Change its words?",
		f.Head: "A comment block.", f.Reply: "A reply.", f.NestedReply: "A nested reply.", f.BlockReply: "A block reply.",
		f.AskComment: "Question discussion.", f.AskReply: "A reply in the question's thread.", docComment: "Document discussion.",
		f.Message: "A message block.", messageReply: "A message reply.", f.MessageBlock: "A message block reply.",
		agent: "An agent thread.", human: "A person joins.",
	}
	f.Authors = map[string]model.Actor{}
	for _, expected := range f.Order {
		f.Authors[expected.ID] = model.Actor{Kind: "user", ID: "alice", Proven: true}
	}
	f.Authors[f.Approval] = model.Actor{Kind: "session", ID: "tree-agent"}
	f.Authors[agent] = model.Actor{Kind: "session", ID: "tree-agent"}
	f.MadeAt = map[string]time.Time{}
	for _, expected := range f.Order {
		var at time.Time
		var err error
		switch expected.Kind {
		case "issue":
			err = database.QueryRow(ctx, `select created_at from issues where key = $1`, expected.ID).Scan(&at)
		case "block":
			err = database.QueryRow(ctx, `select made_at from graph_nodes where kind = 'block' and id = $1`, expected.ID).Scan(&at)
		case "ask", "comment", "message":
			err = database.QueryRow(ctx, `select created_at from `+expected.Kind+`s where id = $1::uuid`, expected.ID).Scan(&at)
		}
		if err != nil {
			t.Fatalf("fixture creation time of %s: %v", expected.ID, err)
		}
		f.MadeAt[expected.ID] = at
	}
	f.BlockDocuments = map[string]model.IssueTreeDocument{}
	for _, doc := range []struct {
		id, key, slug string
		ids           []string
	}{
		{f.Spec, f.SpecKey, "spec", []string{"memo", "r1", "d1", "g1"}},
		{f.Verification, verifyKey, "verification-md", []string{"same"}},
		{f.Plan, planKey, "plan-md", []string{"same"}},
	} {
		text := request(http.MethodGet, "/api/v1/artifacts/"+doc.id+"/text", nil, "", http.StatusOK)
		var source struct {
			Markdown string `json:"markdown"`
		}
		if err := json.Unmarshal(text.Body, &source); err != nil {
			t.Fatal(err)
		}
		listed := request(http.MethodGet, "/api/v1/artifacts/"+doc.id+"/blocks", nil, "", http.StatusOK)
		var blocks []model.ArtifactBlock
		if err := json.Unmarshal(listed.Body, &blocks); err != nil {
			t.Fatal(err)
		}
		for _, id := range doc.ids {
			found := false
			for position, block := range blocks {
				if block.ID != id {
					continue
				}
				found = true
				address := doc.key + "#" + id
				f.BlockDocuments[address] = model.IssueTreeDocument{ArtifactID: doc.id, Slug: doc.slug, Position: position}
				f.Texts[address] = source.Markdown[block.From:block.To]
			}
			if !found {
				t.Fatalf("fixture source has no explicit block %s#%s", doc.id, id)
			}
		}
	}
	// A decision's own text excludes the readings it contains. The old Decisions endpoint is
	// the independent source of that representation, not the new tree being checked.
	decisions := request(http.MethodGet, "/api/v1/issues/"+f.Issue+"/decisions", nil, "", http.StatusOK)
	var existing struct {
		Entries []struct {
			Node struct {
				ID string `json:"id"`
			} `json:"node"`
			Text string `json:"text"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(decisions.Body, &existing); err != nil {
		t.Fatal(err)
	}
	for _, entry := range existing.Entries {
		if entry.Node.ID == f.SpecKey+"#d1" {
			f.Texts[entry.Node.ID] = entry.Text
		}
	}
	return f
}

// CheckTreeFixture compares a complete first page with the fixture's own manifest. It also checks
// the encoded presence of false and the absent placement_seq on sources that store none.
func CheckTreeFixture(t testing.TB, f TreeFixture, answer TreeAnswer) model.IssueTreeRead {
	t.Helper()
	if answer.Status != http.StatusOK {
		t.Fatalf("tree status: %d: %s", answer.Status, answer.Body)
	}
	read := TreeJSON(t, answer)
	var encoded struct {
		Converted *bool                        `json:"converted"`
		Nodes     []map[string]json.RawMessage `json:"nodes"`
	}
	if err := json.Unmarshal(answer.Body, &encoded); err != nil {
		t.Fatal(err)
	}
	if encoded.Converted == nil || *encoded.Converted || !reflect.DeepEqual(read.Documents, &f.Documents) {
		t.Errorf("unswitched marker and role-document ids: got converted=%v documents=%+v, want false and %+v", encoded.Converted, read.Documents, f.Documents)
	}
	var got []TreeExpected
	seen := map[string]bool{}
	for index, node := range read.Nodes {
		key := node.Kind + ":" + node.ID
		if seen[key] {
			t.Errorf("node returned twice: %s", key)
		}
		seen[key] = true
		if node.Role != "tree" {
			continue
		}
		got = append(got, treeExpectedOf(node))
		if len(node.Author) == 0 || node.MadeAt == nil || node.State == "" || node.Visibility == "" || node.Attributes == nil {
			t.Errorf("stored node fields: %s has %+v", key, node)
		}
		if seq, placed := f.Placement[node.ID]; placed {
			if node.PlacementSeq == nil || *node.PlacementSeq != seq {
				t.Errorf("placement_seq: %s got %v, want %d", key, node.PlacementSeq, seq)
			}
		} else if _, present := encoded.Nodes[index]["placement_seq"]; present {
			t.Errorf("placement_seq must be absent for %s, not null or zero", key)
		}
		if node.Kind == "block" && (node.ID == node.BlockID || node.Document == nil) {
			t.Errorf("block store id and document placement: %+v", node)
		}
		if node.State != "live" || node.Visibility != "project" {
			t.Errorf("exact stored state/visibility: %s has %s/%s, want live/project", key, node.State, node.Visibility)
		}
		if want, held := f.Authors[node.ID]; held && !reflect.DeepEqual(node.Author, []model.Actor{want}) {
			t.Errorf("exact author: %s got %+v, want %+v", key, node.Author, want)
		}
		if want, held := f.MadeAt[node.ID]; held && (node.MadeAt == nil || !node.MadeAt.Equal(want)) {
			t.Errorf("exact creation time: %s got %v, want %s", key, node.MadeAt, want)
		}
		if want, held := f.Texts[node.ID]; held && node.Text != want {
			t.Errorf("exact source text: %s got %q, want %q", key, node.Text, want)
		}
		if want, held := f.BlockDocuments[node.ID]; held && (node.Document == nil || *node.Document != want) {
			t.Errorf("exact role-document position: %s got %+v, want %+v", key, node.Document, want)
		}
		if node.Kind == "issue" && (node.Converted == nil || *node.Converted || !reflect.DeepEqual(node.Documents, &f.Documents)) {
			t.Error("issue node must repeat converted:false and role-document ids")
		}
		if node.Supertag == "check" && (node.Attributes["surface"] != "api" || node.Attributes["run"] != "go test ./tree") {
			t.Errorf("exact typed attributes: %s got %+v", key, node.Attributes)
		}
	}
	if !reflect.DeepEqual(got, f.Order) {
		t.Errorf("exact tree nodes, parents and order: got %v, want %v", got, f.Order)
	}
	// Each reply's parent is the post it answers, and the block it names is its pointer alone.
	for _, reply := range []struct {
		what, id string
	}{
		{"message reply naming a block", f.MessageBlock},
		{"comment reply naming a block", f.BlockReply},
		{"reply to a reply stands under the reply it answers (answers before reply_to)", f.NestedReply},
		{"reply in an ask's thread stands under the comment it answers (answers before ask_id)", f.AskReply},
	} {
		var want, held TreeExpected
		for _, expected := range f.Order {
			if expected.ID == reply.id {
				want = expected
			}
		}
		for _, node := range read.Nodes {
			if node.ID == reply.id {
				held = treeExpectedOf(node)
			}
		}
		if !reflect.DeepEqual(held, want) {
			t.Errorf("%s: got %v, want %v", reply.what, held, want)
		}
	}
	CheckTreeContexts(t, f.Contexts, read)
	contextComment := false
	for _, node := range read.Nodes {
		if node.ID == f.TextComment {
			contextComment = true
			if node.Role != "context" || node.Parent != nil || node.Text != "An agent note on returned text." {
				t.Errorf("comment on returned text without a human participant is context: %+v", node)
			}
		}
	}
	if !contextComment {
		t.Error("comment on returned text without a human participant is missing")
	}
	for _, tuple := range read.Tuples {
		if !seen[tuple.From.Kind+":"+tuple.From.ID] || !seen[tuple.To.Kind+":"+tuple.To.ID] {
			t.Errorf("context must be on first tuple-reference page: %+v", tuple)
		}
	}
	for _, id := range f.Excluded {
		if strings.Contains(string(answer.Body), id) {
			t.Errorf("daemon-root or agent-only subtree leaked: %s", id)
		}
	}
	if read.Cursor != nil || read.Remaining != nil || read.CommentsBefore != nil {
		t.Errorf("complete fixture has a cursor: %+v", read)
	}
	if len(read.DocumentNodes) != 1 || read.DocumentNodes[0] != (model.IssueTreeDocumentNode{ArtifactID: f.Notes, Slug: "notes-md", BlockCount: 2}) {
		t.Errorf("unopened document counts: %+v", read.DocumentNodes)
	}
	for _, id := range []string{f.Answered, f.Declined, f.Approval} {
		for _, node := range read.Nodes {
			if node.ID != id {
				continue
			}
			switch id {
			case f.Answered:
				if node.Ask == nil || node.Ask.Answer == nil || *node.Ask.Answer != "Keep it whole." || node.Decision == nil {
					t.Errorf("answered ask payload: %+v", node)
				}
			case f.Declined:
				if node.Ask == nil || !node.Ask.Declined || node.Ask.Answer != nil || node.Decision != nil {
					t.Errorf("declined ask has no answer or decision: %+v", node)
				}
			case f.Approval:
				if node.Ask != nil || node.Decision != nil {
					t.Errorf("approval ask is a node with no decision payload: %+v", node)
				}
			}
		}
	}
	return read
}

// treeExpectedOf is node as the manifest names it: its identity, its parent and its pointer.
func treeExpectedOf(node model.IssueTreeNode) TreeExpected {
	expected := TreeExpected{Kind: node.Kind, ID: node.ID, ReplyBlock: node.RepliesToBlock}
	if node.Parent != nil {
		expected.ParentKind, expected.ParentID = node.Parent.Kind, node.Parent.ID
	}
	return expected
}

// CheckTreeContexts fails unless the nodes read answers as context are exactly want, each
// `<kind>:<id>`: a context node another context imported, or one hidden, is one too many.
func CheckTreeContexts(t testing.TB, want []string, read model.IssueTreeRead) {
	t.Helper()
	var got []string
	for _, node := range read.Nodes {
		if node.Role == "context" {
			got = append(got, node.Kind+":"+node.ID)
		}
	}
	slices.Sort(got)
	if expected := slices.Sorted(slices.Values(want)); !slices.Equal(got, expected) {
		t.Errorf("exact context nodes: got %v, want %v", got, expected)
	}
}

// TreeComment writes a person's comment and returns its write-receipt id.
func TreeComment(t testing.TB, send TreeSend, issue, body string, fields ...map[string]any) string {
	t.Helper()
	id, _ := treeComment(t, send, issue, body, fields...)
	return id
}

// treeComment writes a person's comment through the comment route and returns the id and the
// created_at of its write receipt: the time the comment writer read under the issue's owner lock
// and stored on the row.
func treeComment(t testing.TB, send TreeSend, issue, body string, fields ...map[string]any) (string, time.Time) {
	t.Helper()
	input := map[string]any{"body": body}
	for _, extra := range fields {
		for key, value := range extra {
			input[key] = value
		}
	}
	a := send(http.MethodPost, "/api/v1/issues/"+issue+"/comments", input, "")
	var row struct {
		ID        string    `json:"id"`
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(a.Body, &row); err != nil || a.Status != http.StatusCreated || row.ID == "" || row.CreatedAt.IsZero() {
		t.Fatalf("fixture comment: %v: %d %s", err, a.Status, a.Body)
	}
	return row.ID, row.CreatedAt
}

// TreeActorBody copies a JSON request body and names its acting session.
func TreeActorBody(t testing.TB, body any, session string) map[string]any {
	t.Helper()
	input := map[string]any{}
	if body != nil {
		raw, _ := json.Marshal(body)
		if err := json.Unmarshal(raw, &input); err != nil {
			t.Fatal(err)
		}
	}
	actor := map[string]any{"kind": "session", "id": session}
	if supplied, ok := input["actor"].(map[string]any); ok {
		if origin, held := supplied["origin"]; held {
			actor["origin"] = origin
		}
	}
	input["actor"] = actor
	return input
}

// TreeCreatedIssue reads an issue and its primary document from a create receipt.
func TreeCreatedIssue(t testing.TB, answer TreeAnswer) (string, string) {
	t.Helper()
	var row struct {
		Key      string `json:"key"`
		Document string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(answer.Body, &row); err != nil || answer.Status != http.StatusCreated || row.Key == "" || row.Document == "" {
		t.Fatalf("fixture create: %v: %d %s", err, answer.Status, answer.Body)
	}
	return row.Key, row.Document
}

// TreeUploadedDocument uploads a document through the route that admits the Markdown limit.
func TreeUploadedDocument(t testing.TB, send TreeSend, issue, name, content string) string {
	t.Helper()
	a := send(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": name, "content": content}, "")
	var wrote struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(a.Body, &wrote); err != nil || a.Status != http.StatusCreated || wrote.Artifact.ID == "" {
		t.Fatalf("fixture upload: %v: %d %.500s", err, a.Status, a.Body)
	}
	return wrote.Artifact.ID
}

// TreeRefKey reads the reference key assigned by the artifact trigger.
func TreeRefKey(t testing.TB, database Database, id string) string {
	t.Helper()
	var key string
	if err := database.QueryRow(context.Background(), `select ref_key from artifacts where id = $1::uuid`, id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

// SeedTreeComments writes count comments by a person on issue through the comment route, one
// request each, with the bodies `Comment 000`, `Comment 001` and so on. It returns, in creation
// order, each comment's id and the created_at the server stored. The comment writer reads that
// time under the issue's owner lock, so each comment is newer than the one written before it.
func SeedTreeComments(t testing.TB, send TreeSend, issue string, count int) ([]string, []time.Time) {
	t.Helper()
	ids, made := make([]string, count), make([]time.Time, count)
	for index := range ids {
		ids[index], made[index] = treeComment(t, send, issue, fmt.Sprintf("Comment %03d", index))
	}
	return ids, made
}

// TreeWorkflow seeds a real default plan and a started step through the daemon's supported paths:
// the plan's one step, at place 1, since a plan's steps count from 1.
func TreeWorkflow(t testing.TB, send TreeSend, issue string) []string {
	t.Helper()
	plan, step := uuid.NewString(), uuid.NewString()
	for _, write := range []struct {
		path string
		body map[string]any
	}{
		{"/plans/" + plan, map[string]any{"generation": 1, "source": "default", "tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}}},
		{"/steps/" + step, map[string]any{"generation": 1, "task": "default", "step": 1, "kind": "step", "role": "implementer", "started_at": "2026-01-01T00:00:00Z"}},
	} {
		a := send(http.MethodPut, "/api/v1/issues/"+issue+write.path, write.body, "legion-daemon:RUONE")
		if a.Status != http.StatusOK {
			t.Fatalf("workflow fixture %s: %d %s", write.path, a.Status, a.Body)
		}
	}
	return []string{plan, step}
}

// TreeJSON decodes one real tree response without deriving any expectation from it.
func TreeJSON(t testing.TB, answer TreeAnswer) model.IssueTreeRead {
	t.Helper()
	var read model.IssueTreeRead
	if answer.Status != http.StatusOK {
		t.Fatalf("tree answer: %d %s", answer.Status, answer.Body)
	}
	if err := json.Unmarshal(answer.Body, &read); err != nil {
		t.Fatalf("tree JSON: %v: %s", err, answer.Body)
	}
	return read
}

// TreePagePosition writes a comment position at Postgres's precision.
func TreePagePosition(at time.Time, id string) string {
	return fmt.Sprintf("%s,%s", at.UTC().Format("2006-01-02T15:04:05.000000Z"), id)
}
