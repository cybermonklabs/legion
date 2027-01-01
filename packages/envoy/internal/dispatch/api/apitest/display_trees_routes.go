//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type treeForm int

const (
	TreeSibling treeForm = iota
	TreeSiblingList
	TreeUpSibling
	TreeHandoffFields
	TreeEventEnvelope
	TreeAttributeFields
)

type StoredTextField struct {
	Row   any
	Field string
	Form  treeForm
	Mode  textMode
	Reads string
	Only  func(holder map[string]any) bool
}

type textMode func(above, holder map[string]any) pmdoc.DisplayMode

func MemberString(holder map[string]any, member string) string {
	text, _ := holder[member].(string)
	return text
}

const (
	ListStep = "[]"
	MapStep  = "{}"
)

type StoredTextPath struct {
	Steps []string
	Entry StoredTextField
}

func (p StoredTextPath) At() string { return strings.Join(p.Steps, ".") }

func (p StoredTextPath) TreeMember() string {
	last := p.Steps[len(p.Steps)-1]
	switch p.Entry.Form {
	case TreeSiblingList:
		return last + "_trees"
	case TreeUpSibling:
		return p.Steps[len(p.Steps)-2] + "_" + last + "_tree"
	case TreeHandoffFields:
		return "field_trees"
	case TreeEventEnvelope:
		return "trees"
	case TreeAttributeFields:
		return "attribute_trees"
	}
	return last + "_tree"
}

func (p StoredTextPath) SchemaPath() string {
	above := p.Steps[:len(p.Steps)-1]
	if p.Entry.Form == TreeUpSibling {
		above = p.Steps[:len(p.Steps)-2]
	}
	steps := make([]string, 0, len(above)+2)
	for _, step := range above {
		switch step {
		case ListStep:
			steps = append(steps, "0")
		case MapStep:
			steps = append(steps, "value")
		default:
			steps = append(steps, step)
		}
	}
	steps = append(steps, p.TreeMember())
	switch p.Entry.Form {
	case TreeSiblingList:
		steps = append(steps, "0")
	case TreeHandoffFields, TreeAttributeFields:
		steps = append(steps, "value")
	}
	return strings.Join(steps, ".")
}

func EachPlace(value any, steps []string, at int, above, holder map[string]any, visit func(above, holder map[string]any, value any)) {
	if at == len(steps) {
		visit(above, holder, value)
		return
	}
	switch steps[at] {
	case ListStep:
		items, _ := value.([]any)
		for _, item := range items {
			EachPlace(item, steps, at+1, above, holder, visit)
		}
	case MapStep:
		values, _ := value.(map[string]any)
		for _, name := range sortedMembers(values) {
			EachPlace(values[name], steps, at+1, above, holder, visit)
		}
	default:
		object, isObject := value.(map[string]any)
		if !isObject {
			return
		}
		child, held := object[steps[at]]
		if !held {
			return
		}
		EachPlace(child, steps, at+1, holder, object, visit)
	}
}

func sortedMembers(values map[string]any) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

const WorkflowStoredTextRead = "GET /api/v2/issues/{key}/workflow"

const (
	RelatedRead         = "POST /api/v1/projects/{key}/related"
	RelatedSearchesRead = "POST /api/v2/projects/{key}/related-searches"
)

var VariantKeys = []string{"include", "order", "thread", "blocks"}

var ShapeVariants = map[string][]ReadVariant{
	"GET /api/v1/issues": {{Name: "limit=50", Query: "limit=50"}},
}

type ReadVariant struct {
	Name  string
	Query string
}

func WithQuery(target, query string) string {
	if query == "" {
		return target
	}
	if strings.Contains(target, "?") {
		return target + "&" + query
	}
	return target + "?" + query
}

type StoredTextPlace struct {
	Text        string
	Tree        json.RawMessage
	Mode        pmdoc.DisplayMode
	Piece       bool
	Trees, Want map[string]json.RawMessage
	Where       string
	Event       string
}

var textsNoReadFills = map[reflect.Type][]string{
	reflect.TypeOf(model.GraphNode{}): {"Text"},
	reflect.TypeOf(model.BlockPin{}):  {"Text"},
}

var readsNeverFill = map[string]bool{noTextOnACitedDocument: true}

var nodeTextsAReadFills = map[string][]string{
	"GET /api/v1/references":             {"node.text"},
	"GET /api/v2/references":             {"node.text"},
	"GET /api/v1/issues/{key}/decisions": {"entries.[].shaped.[].to.text", "decisions.[].links.[].to.text"},
	"GET /api/v2/issues/{key}/decisions": {"entries.[].shaped.[].to.text", "items.[].links.[].to.text"},
}

func (path StoredTextPath) NoReadFills(route string) bool {
	if slices.Contains(nodeTextsAReadFills[route], path.At()) {
		return false
	}
	return slices.Contains(textsNoReadFills[reflect.TypeOf(path.Entry.Row)], path.Entry.Field) ||
		readsNeverFill[NoTextAtPath[route][path.At()]]
}

const (
	noDocumentInAConversation = "an agent's conversation holds files and images alone " +
		"(agent_artifacts.go's agentOwnsFilesOnly, refused by artifacts.go), " +
		"and a markdown, an approval and an ask block are a document's"
	noBlockAboveARoot = "the rows are thread roots, which reply to nothing, and a reply_block is the block the " +
		"post it replies to holds (hydrateThreadReplyBlocks, from in_reply_to_block)"
	NoSuggestionInAReply = "a write that replies, to a comment or in an ask's thread, may suggest no replacement (comment_create.go)"
	noAnswerOnAnOpenAsk  = "the rows are open asks, which have neither an answer nor a resolution"
	noThreadOnTheseAsks  = "these ask rows carry no thread: specOpenQuestions (decisions.go) sets none, and " +
		"openIssueAsksV2 (v2_issues.go) completes its rows without one"
	noRewriteOnTheseAsks = "these ask rows carry no rewrite: specOpenQuestions (decisions.go) attaches none, " +
		"where the ask reads a person is shown read it (asks.Reads.Queue), " +
		"/api/v2's decisions read among them"
	noTextOnACitedDocument = "the document row is built from its artifact columns alone " +
		"(newArtifactV2 through loadReferenceRowsV2, refs.Outgoing and loadArtifactsByRefKey), " +
		"which read no approval, and a markdown and its asks are include=text's (artifactRowsV2)"
	noSnippetAcrossProjects = "other_projects holds the answered questions of the other projects alone " +
		"(relatedOtherProjects reads asks), and an ask suggestion carries its state and no snippet " +
		"(suggestions.go, suggestionFromResult)"
	noTextOnTheIssuesDocuments = "the issue read builds its document rows with no include " +
		"(v2_issues.go, artifactRowsV2 with artifactV2Include{}), and a markdown and its asks are include=text's"
	noBlockAboveABroadcastCopy = "each recipient's message is the copy the broadcast sent, which replies to " +
		"nothing (broadcasts.go, which writes every copy with no in_reply_to)"
	noBlockAboveAThreadRead = "the read answers the thread's root whatever message its path names " +
		"(readableThreadAs, `select id::text from thread where in_reply_to is null`), and a root replies to nothing"
)

var NoTextAtPath = map[string]map[string]string{
	"GET /api/v1/agents/{session_id}/artifacts":        {"[].approval.reason": noDocumentInAConversation},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": {"approval.reason": noDocumentInAConversation},
	"GET /api/v2/agents/{session_id}/artifacts": {
		"items.[].approval.reason":  noDocumentInAConversation,
		"items.[].markdown":         noDocumentInAConversation,
		"items.[].asks.[].answer":   noDocumentInAConversation,
		"items.[].asks.[].selected": noDocumentInAConversation,
	},
	"GET /api/v1/agents/{session_id}/messages": {"[].message.reply_block.text": noBlockAboveARoot},
	"GET /api/v2/agents/{session_id}/messages": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v1/issues/{key}/messages": {
		"[].message.reply_block.text":         noBlockAboveARoot,
		"threads.[].message.reply_block.text": noBlockAboveARoot,
	},
	"GET /api/v2/issues/{key}/messages":        {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v2/issues/{key}/message-threads": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v1/messages/{id}":                {"message.reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v2/messages/{id}":                {"reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v1/issues/{key}/comments":        {"threads.[].comment.reply_block.text": noBlockAboveARoot},
	"GET /api/v2/issues/{key}/comment-threads": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v1/broadcasts/{id}":              {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
	"GET /api/v2/broadcasts/{id}":              {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
	"GET /api/v1/inbox": {
		"[].answer.selected":            noAnswerOnAnOpenAsk,
		"[].answer.text":                noAnswerOnAnOpenAsk,
		"[].resolution.reason":          noAnswerOnAnOpenAsk,
		"[].thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"[].thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	"GET /api/v2/me/inbox": {
		"items.[].ask.answer.selected":            noAnswerOnAnOpenAsk,
		"items.[].ask.answer.text":                noAnswerOnAnOpenAsk,
		"items.[].ask.resolution.reason":          noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	"GET /api/v1/issues/{key}": {
		"open_asks.[].answer.selected":   noAnswerOnAnOpenAsk,
		"open_asks.[].answer.text":       noAnswerOnAnOpenAsk,
		"open_asks.[].resolution.reason": noAnswerOnAnOpenAsk,
	},
	"GET /api/v2/issues/{key}": {
		"open_asks.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_asks.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_asks.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_asks.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_asks.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_asks.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_asks.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_asks.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
		"artifacts.[].markdown":                                        noTextOnTheIssuesDocuments,
		"artifacts.[].asks.[].answer":                                  noTextOnTheIssuesDocuments,
		"artifacts.[].asks.[].selected":                                noTextOnTheIssuesDocuments,
	},
	"GET /api/v1/issues/{key}/decisions": {
		"open_questions.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_questions.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_questions.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_questions.[].rewrite.original.body":                           noRewriteOnTheseAsks,
		"open_questions.[].rewrite.original.options.[].description":         noRewriteOnTheseAsks,
		"open_questions.[].rewrite.original.options.[].label":               noRewriteOnTheseAsks,
		"open_questions.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_questions.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
	},
	"GET /api/v2/issues/{key}/decisions": {
		"open_questions.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_questions.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_questions.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_questions.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_questions.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
	},
	"GET /api/v1/issues/{key}/references": {"members.[].artifact.approval.reason": noTextOnACitedDocument},
	"GET /api/v2/issues/{key}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
	"GET /api/v1/artifacts/{id}/references": {"outgoing.[].artifact.approval.reason": noTextOnACitedDocument},
	"GET /api/v2/artifacts/{id}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
	"GET /api/v1/projects/{key}/related": {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
	RelatedRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
	RelatedSearchesRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
}

var snippetFields = map[reflect.Type]string{
	reflect.TypeOf(displaymodel.SearchResult{}):    "Snippet",
	reflect.TypeOf(displaymodel.WriteSuggestion{}): "Snippet",
}

type PieceField struct {
	Field string
	Of    func(holder map[string]any) bool
}

var snippetSentinels = strings.NewReplacer("<mark>", MarkStart, "</mark>", MarkEnd)

func snippetMarkdown(snippet string) string {
	return html.UnescapeString(snippetSentinels.Replace(snippet))
}

func (place StoredTextPlace) Check(t *testing.T, read string, path StoredTextPath) {
	t.Helper()
	switch path.Entry.Form {
	case TreeHandoffFields, TreeEventEnvelope, TreeAttributeFields:
		if !reflect.DeepEqual(place.Trees, place.Want) {
			t.Errorf("%s %s %s =\n\t%v\nwant the tree of each stored text it holds\n\t%v",
				read, place.Where, path.TreeMember(), place.Trees, place.Want)
		}
		return
	}
	markdown, as := place.Text, "a whole text"
	if place.Piece {
		markdown, as = pmdoc.PieceMarkdown(place.Text), "a piece"
	}
	want := SameShape(t, pmdoc.DisplayJSONWithout(markdown, place.Mode, nil))
	if snippetFields[reflect.TypeOf(path.Entry.Row)] == path.Entry.Field {
		want = SameShape(t, pmdoc.DisplaySnippetJSON(snippetMarkdown(place.Text), MarkStart, MarkEnd, place.Mode))
	}
	if place.Tree == nil {
		t.Errorf("%s answers the stored text %s and carries no %s under the header", read, place.Where, path.TreeMember())
		return
	}
	tree := place.Tree
	if strings.Contains(read, "/versions/{number}") {
		tree = WithoutBlockIDs(t, tree)
	}
	if !bytes.Equal(tree, want) {
		t.Errorf("%s %s %s is\n\t%s\nwant the tree of %q read as %s in %v\n\t%s",
			read, place.Where, path.TreeMember(), place.Tree, place.Text, as, place.Mode, want)
	}
}

func WithoutBlockIDs(t *testing.T, tree json.RawMessage) json.RawMessage {
	t.Helper()
	var root any
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	var strip func(value any)
	strip = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if attrs, ok := value["attrs"].(map[string]any); ok {
				delete(attrs, "blockId")
				if len(attrs) == 0 {
					delete(value, "attrs")
				}
			}
			for _, member := range value {
				strip(member)
			}
		case []any:
			for _, member := range value {
				strip(member)
			}
		}
	}
	strip(root)
	return SameShape(t, MustEncode(t, root))
}

func ExpectedEventTrees(t *testing.T, event map[string]any) map[string]json.RawMessage {
	t.Helper()
	want := map[string]json.RawMessage{}
	payload, _ := event["payload"].(map[string]any)
	add := func(object map[string]any, prefix, field string, mode pmdoc.DisplayMode) {
		if text, ok := object[field].(string); ok && text != "" {
			want[prefix+"."+field] = SameShape(t, pmdoc.DisplayJSONWithout(text, mode, nil))
		}
	}
	child := func(object map[string]any, name string) map[string]any {
		value, _ := object[name].(map[string]any)
		return value
	}
	options := func(object map[string]any, prefix string) {
		values, _ := object["options"].([]any)
		for index, raw := range values {
			option, _ := raw.(map[string]any)
			at := prefix + ".options." + strconv.Itoa(index)
			add(option, at, "label", pmdoc.DisplayLatest)
			add(option, at, "description", pmdoc.DisplayLatest)
		}
	}
	selected := func(object map[string]any, prefix string) {
		labels, _ := object["selected"].([]any)
		for index, raw := range labels {
			if text, ok := raw.(string); ok && text != "" {
				want[prefix+".selected."+strconv.Itoa(index)] = SameShape(t, pmdoc.DisplayJSONWithout(text, pmdoc.DisplayLatest, nil))
			}
		}
	}
	piece := func(object map[string]any, at, field string, mode pmdoc.DisplayMode) {
		if text := MemberString(object, field); text != "" {
			want[at+"."+field] = SameShape(t, pmdoc.DisplayJSONWithout(pmdoc.PieceMarkdown(text), mode, nil))
		}
	}
	replyBlock := func() {
		block := child(payload, "reply_block")
		mode := ReplyBlockMode(nil, block)
		if refs.ItemBodyBlock(refs.ReplyBlockOwner(MemberString(block, "node"))) {
			piece(block, "payload.reply_block", "text", mode)
			return
		}
		add(block, "payload.reply_block", "text", mode)
	}
	ask := func(object map[string]any, prefix string) {
		add(object, prefix, "question", pmdoc.DisplayLatest)
		options(object, prefix)
		add(child(object, "answer"), prefix+".answer", "text", pmdoc.DisplayLatest)
		selected(child(object, "answer"), prefix+".answer")
		add(child(object, "resolution"), prefix+".resolution", "reason", pmdoc.DisplayLatest)
	}
	kind := MemberString(event, "type")
	switch kind {
	case "ask.opened", "ask.answered", "ask.edited", "ask.resolved",
		"ask.rewriting", "ask.rewrite_failed":
		add(payload, "payload", "body", pmdoc.DisplayLatest)
		ask(payload, "payload")
		original := child(child(payload, "rewrite"), "original")
		add(original, "payload.rewrite.original", "body", pmdoc.DisplayLatest)
		options(original, "payload.rewrite.original")
		ask(child(payload, "previous"), "payload.previous")
		previousAnswer := child(payload, "previous_answer")
		add(previousAnswer, "payload.previous_answer", "text", pmdoc.DisplayLatest)
		selected(previousAnswer, "payload.previous_answer")
	case "comment.created", "comment.edited", "suggestion.accepted", "suggestion.rejected":
		add(payload, "payload", "body", pmdoc.DisplayBody)
		add(child(payload, "suggestion"), "payload.suggestion", "replace_with", pmdoc.DisplayBody)
		add(payload, "payload", "ask_question", pmdoc.DisplayLatest)
		replyBlock()
	case "message.answered", "message.created", "message.delivery", "message.edited":
		add(payload, "payload", "body", pmdoc.DisplayBody)
		if child(payload, "reply_block") != nil {
			piece(payload, "payload", "reply_body", pmdoc.DisplayBody)
		} else {
			add(payload, "payload", "reply_body", pmdoc.DisplayBody)
		}
		replyBlock()
	case "artifact.approved", "artifact.changes_requested":
		add(payload, "payload", "reason", pmdoc.DisplayLatest)
	case "artifact.renamed":
		add(child(child(payload, "artifact"), "approval"), "payload.artifact.approval", "reason", pmdoc.DisplayLatest)
	case "issue.closed", "issue.created", "issue.updated":
		add(child(payload, "components"), "payload.components", "reason", pmdoc.DisplayLatest)
		add(payload, "payload", "reason", pmdoc.DisplayBody)
	case "plan.recorded":
		tasks, _ := payload["tasks"].([]any)
		for index, raw := range tasks {
			task, _ := raw.(map[string]any)
			at := "payload.tasks." + strconv.Itoa(index)
			add(task, at, "text", pmdoc.DisplayLatest)
			add(task, at, "role_prompt", pmdoc.DisplayLatest)
		}
	case "node.changed":
		nodes, _ := payload["nodes"].([]any)
		for index, raw := range nodes {
			node, _ := raw.(map[string]any)
			mode := pmdoc.DisplayLatest
			if MemberString(node, "kind") == "comment" {
				mode = pmdoc.DisplayBody
			}
			add(node, "payload.nodes."+strconv.Itoa(index), "text", mode)
		}
	case "architecture.synced", "artifact.created", "artifact.version", "handoff.recorded",
		"issue.pull_request_attribution_changed", "issue.role_holders_changed",
		"priority.updated", "project.created", "project.updated", "pull_request.finalized",
		"result.recorded", "settings.architecture_source.updated", "settings.project_default_assignee.updated",
		"settings.spec_source.updated", "step.recorded", "user_agent_state.updated", "user_state.updated",
		"workflow.task.changed", "workflow.report.accepted", "workflow.wait.declared":
	case "node.changed":
		// No reader of the event attaches a tree to a node's words (core's eventTextsReader names no
		// node.changed), so a seed that names a node with words needs an expectation of its own.
		nodes, _ := payload["nodes"].([]any)
		for _, raw := range nodes {
			node, _ := raw.(map[string]any)
			if MemberString(node, "text") != "" {
				t.Errorf("the seed's node.changed names a %s with words, which no tree expectation covers; add its text fields", MemberString(node, "kind"))
			}
		}
	default:
		t.Errorf("the seed's event type %q has no independent tree expectation; add its text fields", kind)
	}
	return want
}

func TreesIn(t *testing.T, value any) map[string]json.RawMessage {
	t.Helper()
	trees := map[string]json.RawMessage{}
	held, _ := value.(map[string]any)
	for name, tree := range held {
		trees[name] = SameShape(t, MustEncode(t, tree))
	}
	return trees
}

func MustEncode(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return encoded
}

func RequireTreeInRouteSchema(t *testing.T, document map[string]any, method, pattern, treePath string, tree bool) {
	t.Helper()
	if method == http.MethodGet {
		requireMemberInAnswerSchema(t, document, method, pattern, treePath, tree)
		return
	}
	paths, _ := document["paths"].(map[string]any)
	item, _ := paths[pattern].(map[string]any)
	operation, _ := item[strings.ToLower(method)].(map[string]any)
	responses, _ := operation["responses"].(map[string]any)
	schema := map[string]any{}
	for _, status := range []string{"200", "201"} {
		answer, _ := responses[status].(map[string]any)
		content, _ := answer["content"].(map[string]any)
		body, _ := content["application/json"].(map[string]any)
		if declared, isObject := body["schema"].(map[string]any); isObject {
			schema = declared
			break
		}
	}
	if len(schema) == 0 {
		t.Fatalf("the document declares no JSON answer for %s %s", method, pattern)
	}
	for _, step := range strings.Split(treePath, ".") {
		child := openAPISchemaChild(document, schema, step)
		if child == nil {
			t.Fatalf("the answer schema of %s %s reaches no %q on the way to %s", method, pattern, step, treePath)
		}
		schema = child
	}
	if !tree {
		return
	}
	if want := displayTreeSchema(t); !reflect.DeepEqual(schema, want) {
		t.Errorf("%s %s declares %s as %v, and the display tree is %v", method, pattern, treePath, schema, want)
	}
}

func requireMemberInAnswerSchema(t *testing.T, document map[string]any, method, pattern, treePath string, tree bool) {
	t.Helper()
	if tree {
		RequireTreeInAnswerSchema(t, document, pattern, treePath)
		return
	}
	schema := openAPIAnswerSchema(t, document, pattern)
	for _, step := range strings.Split(treePath, ".") {
		child := openAPISchemaChild(document, schema, step)
		if child == nil {
			t.Fatalf("the 200 schema of %s %s reaches no %q on the way to %s", method, pattern, step, treePath)
		}
		schema = child
	}
}

var TargetNamesWithoutATree = map[string]string{
	"issue":     "an issue's title is plain text",
	"artifact":  "a document's name is plain text",
	"component": "a component's title is plain text",
	"block":     "text_tree draws the block the name is cut from",
}

var LoggedEventTexts = []string{
	"artifact.approved payload.reason",
	"artifact.changes_requested payload.reason",
	"artifact.renamed payload.artifact.approval.reason",
	"ask.answered payload.answer.selected.0",
	"comment.created payload.reply_block.text",
	"issue.closed payload.components.reason",
	"issue.closed payload.reason",
	"issue.created payload.components.reason",
	"issue.updated payload.components.reason",
	"issue.updated payload.reason",
	"message.answered payload.reply_block.text",
	"message.answered payload.reply_body",
}

func ReplyBlockMode(_, holder map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(string(refs.ReplyBlockOwner(MemberString(holder, "node"))))
}
