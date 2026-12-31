//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func ReplyBlockMode(_, holder map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(string(refs.ReplyBlockOwner(apitest.MemberString(holder, "node"))))
}

func variantsOf(route core.ApiRouteForTest, cut string) []apitest.ReadVariant {
	variants := []apitest.ReadVariant{{Name: "as the target asks"}}
	if params := core.ApiRouteShapeForTest(route).Params; params != nil {
		shape := reflect.TypeOf(params)
		for shape.Kind() == reflect.Pointer {
			shape = shape.Elem()
		}
		for position := range shape.NumField() {
			field := shape.Field(position)
			key, _, _ := strings.Cut(field.Tag.Get("query"), ",")
			if !slices.Contains(apitest.VariantKeys, key) {
				continue
			}
			values := strings.Split(field.Tag.Get("enum"), ",")
			if field.Tag.Get("enum") == "" {
				if field.Type.Kind() != reflect.Bool {
					continue
				}
				values = []string{"true"}
			}
			for _, value := range values {
				variants = append(variants, apitest.ReadVariant{Name: key + "=" + value, Query: key + "=" + url.QueryEscape(value)})
			}
		}
	}
	variants = append(variants, apitest.ShapeVariants[route.Method+" "+route.Pattern]...)
	if route.Method == http.MethodGet && route.Read.AsOf == core.AsOfAnswersForTest {
		variants = append(variants, apitest.ReadVariant{Name: "as_of=" + cut, Query: "as_of=" + url.QueryEscape(cut)})
	}
	return variants
}

func (w *DriveWorld) DriveStoredText(t *testing.T, route core.ApiRouteForTest, targets []string, body any, paths []apitest.StoredTextPath, document map[string]any, cut string) int {
	t.Helper()
	name := route.Method + " " + route.Pattern
	for _, path := range paths {
		if path.NoReadFills(name) {
			continue
		}
		t.Run("the document declares the tree of "+path.At(), func(t *testing.T) {
			apitest.RequireTreeInRouteSchema(t, document, route.Method, route.Pattern, path.SchemaPath(), path.Entry.Form != apitest.TreeEventEnvelope)
		})
	}
	held := map[string]bool{}
	namedPlain, logged := map[string]bool{}, map[string]bool{}
	readings := 0
	for _, target := range targets {
		for _, variant := range variantsOf(route, cut) {
			at := apitest.WithQuery(target, variant.Query)
			bare := w.storedTextAnswer(t, route, at, body, false)
			if bare.Code == http.StatusBadRequest && apitest.ResponseCode(t, bare) == "AS_OF_NOT_SERVED" {
				t.Logf("%s %s (%s) serves no past time", route.Method, at, variant.Name)
				continue
			}
			if bare.Code != http.StatusOK {
				t.Errorf("%s %s (%s) answered %d, so this variant reads nothing: %s", route.Method, at, variant.Name, bare.Code, apitest.CutBody(bare.Body.String()))
				continue
			}
			if name == "GET /api/v1/issues/{key}" || name == "GET /api/v2/issues/{key}" || name == "GET /api/v2/issues/{key}/tree" {
				apitest.RequireNoTrees(t, name+" "+at+" ("+variant.Name+")", bare)
			}
			carried := w.storedTextAnswer(t, route, at, body, true)
			if carried.Code != http.StatusOK {
				t.Errorf("%s %s (%s) answered %d under the header and %d without it: %s",
					route.Method, at, variant.Name, carried.Code, bare.Code, apitest.CutBody(carried.Body.String()))
				continue
			}
			readings++
			if strings.HasSuffix(route.Pattern, "/reference-targets") {
				readPlainTargetNames(t, name+" "+at, carried, namedPlain)
			}
			// Each answer is decoded once and read at every path: a decode per path cost the
			// walk about a tenth of its CPU (INFRA-9347).
			carriedAnswer, bareAnswer := decodedAnswer(t, carried), decodedAnswer(t, bare)
			if name == apitest.WorkflowStoredTextRead {
				requireWorkflowTreeVariant(t, bare, carried, paths)
			}
			for _, path := range paths {
				texts := readStoredTexts(t, carriedAnswer, path)
				if len(texts) > 0 {
					held[path.At()] = true
				}
				t.Logf("%s %s (%s) %s: %d stored texts", name, at, variant.Name, path.At(), len(texts))
				for _, text := range texts {
					text.Check(t, name+" ("+variant.Name+")", path)
					for member := range text.Want {
						logged[text.Event+" "+member] = true
					}
				}
				for _, bareText := range readStoredTexts(t, bareAnswer, path) {
					if bareText.Tree != nil || len(bareText.Trees) != 0 {
						t.Errorf("%s (%s) carries %s of %s without the header: %s %v",
							name, variant.Name, path.TreeMember(), path.At(), bareText.Tree, bareText.Trees)
					}
				}
			}
		}
	}
	if strings.HasSuffix(route.Pattern, "/reference-targets") {
		for kind, why := range apitest.TargetNamesWithoutATree {
			if !namedPlain[kind] {
				t.Errorf("%s was read for no target of kind %s, whose name carries no tree (%s)", name, kind, why)
			}
		}
	}
	if strings.HasSuffix(route.Pattern, "/issues/{key}/events") {
		for _, text := range apitest.LoggedEventTexts {
			if !logged[text] {
				t.Errorf("%s answered no event holding %s: the seed holds no such event", name, text)
			}
		}
	}
	for _, path := range paths {
		why, exempt := apitest.NoTextAtPath[name][path.At()]
		if !exempt && strings.HasSuffix(path.At(), "replies.[].suggestion.replace_with") {
			why, exempt = apitest.NoSuggestionInAReply, true
		}
		switch {
		case held[path.At()] && exempt:
			t.Errorf("%s answers %s (%s) filled, and noTextAtPath exempts it (%s): take that entry off",
				name, path.At(), path.Entry.Reads, why)
		case held[path.At()], path.NoReadFills(name):
		case exempt:
			t.Logf("%s answers %s (%s), which no record of the seed fills: %s", name, path.At(), path.Entry.Reads, why)
		default:
			t.Errorf("%s answers %s (%s) and no variant's answer held a text there: the seed holds no such record",
				name, path.At(), path.Entry.Reads)
		}
	}
	return readings
}

func readPlainTargetNames(t *testing.T, read string, response *httptest.ResponseRecorder, namedPlain map[string]bool) {
	t.Helper()
	for _, target := range ReferenceTargetMembers(t, response) {
		why, plain := apitest.TargetNamesWithoutATree[target.Kind]
		if !plain || target.Gone {
			continue
		}
		namedPlain[target.Kind] = true
		if target.NameTree != nil {
			t.Errorf("%s gives the target %s a name_tree, and %s", read, target.Ref, why)
		}
	}
}

func requireWorkflowTreeVariant(t *testing.T, bare, carried *httptest.ResponseRecorder, paths []apitest.StoredTextPath) {
	t.Helper()
	for _, response := range []*httptest.ResponseRecorder{bare, carried} {
		var varies bool
		for _, line := range response.Header().Values("Vary") {
			for _, field := range strings.Split(line, ",") {
				varies = varies || strings.EqualFold(strings.TrimSpace(field), texttrees.Header)
			}
		}
		if !varies {
			t.Errorf("workflow Vary = %v, want %s", response.Header().Values("Vary"), texttrees.Header)
		}
	}
	plain := apitest.DecodeBody[map[string]any](t, bare)
	shaped := apitest.DecodeBody[map[string]any](t, carried)
	for _, path := range paths {
		member := path.TreeMember()
		steps := append(slices.Clone(path.Steps[:len(path.Steps)-1]), member)
		apitest.EachPlace(plain, steps, 0, nil, nil, func(_, _ map[string]any, _ any) {
			t.Errorf("workflow answers %s without the header", strings.Join(steps, "."))
		})
		apitest.EachPlace(shaped, steps, 0, nil, nil, func(_, holder map[string]any, value any) {
			field := path.Steps[len(path.Steps)-1]
			switch path.Entry.Form {
			case apitest.TreeSiblingList:
				labels, _ := holder[field].([]any)
				trees, _ := value.([]any)
				if len(labels) == 0 || len(trees) != len(labels) {
					t.Errorf("workflow answers %s with %d trees for %d visible labels", strings.Join(steps, "."), len(trees), len(labels))
				}
			case apitest.TreeSibling:
				if apitest.MemberString(holder, field) == "" {
					t.Errorf("workflow answers %s with no visible text", strings.Join(steps, "."))
				}
			}
			delete(holder, member)
		})
	}
	if !reflect.DeepEqual(plain, shaped) {
		t.Errorf("the workflow header changes more than the display trees: %v", apitest.MemberDifferences("", plain, shaped, nil))
	}
}

func (w *DriveWorld) storedTextAnswer(t *testing.T, route core.ApiRouteForTest, target string, body any, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if strings.Contains(route.Pattern, "{session_id}") || ReadRowDrives[route.Method+" "+route.Pattern].ProvenSession {
		request = w.Caller.Presenting(t, route.Method, target, w.Writer, body)
	} else {
		request = apitest.NewDispatchRequest(t, route.Method, target, body, apitest.DrivePerson)
	}
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	if route.Method != http.MethodGet {
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("stored-text-%d", apitest.StoredTextReadings.Add(1)))
	}
	return w.Rig.Serve(request)
}

var pieceFields = map[reflect.Type]apitest.PieceField{
	reflect.TypeOf(displaymodel.IssueTreeNode{}): {Field: "Text", Of: func(holder map[string]any) bool {
		return apitest.MemberString(holder, "kind") == "block"
	}},
	reflect.TypeOf(displaymodel.ItemBlock{}):                  {Field: "Text", Of: func(map[string]any) bool { return true }},
	reflect.TypeOf(displaymodel.ReferenceTargetPin{}):         {Field: "Text", Of: func(map[string]any) bool { return true }},
	reflect.TypeOf(issues.DecisionReadingForTest{}):           {Field: "Text", Of: func(map[string]any) bool { return true }},
	reflect.TypeOf(conversations.CommentBodyBlockV2ForTest{}): {Field: "Text", Of: func(map[string]any) bool { return true }},
	reflect.TypeOf(model.ReplyBlock{}): {Field: "Text", Of: func(holder map[string]any) bool {
		return refs.ItemBodyBlock(refs.ReplyBlockOwner(apitest.MemberString(holder, "node")))
	}},
}

func isPiece(path apitest.StoredTextPath, holder map[string]any) bool {
	rule, held := pieceFields[reflect.TypeOf(path.Entry.Row)]
	return held && rule.Field == path.Entry.Field && rule.Of(holder)
}

// decodedAnswer decodes an answer's body once, for readStoredTexts to read at each path. Nothing
// that reads it writes to it.
func decodedAnswer(t *testing.T, response *httptest.ResponseRecorder) any {
	t.Helper()
	var answer any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", apitest.CutBody(response.Body.String()), err)
	}
	return answer
}

func readStoredTexts(t *testing.T, answer any, path apitest.StoredTextPath) []apitest.StoredTextPlace {
	t.Helper()
	var places []apitest.StoredTextPlace
	tree := func(holder map[string]any, member string) json.RawMessage {
		raw, held := holder[member]
		if !held || raw == nil {
			return nil
		}
		return apitest.SameShape(t, apitest.MustEncode(t, raw))
	}
	apitest.EachPlace(answer, path.Steps, 0, nil, nil, func(above, holder map[string]any, value any) {
		if path.Entry.Only != nil && !path.Entry.Only(holder) {
			return
		}
		mode := pmdoc.DisplayLatest
		if path.Entry.Mode != nil {
			mode = path.Entry.Mode(above, holder)
		}
		switch path.Entry.Form {
		case apitest.TreeSiblingList:
			labels, _ := value.([]any)
			trees, _ := holder[path.TreeMember()].([]any)
			for index, label := range labels {
				text, _ := label.(string)
				if text == "" {
					continue
				}
				var beside json.RawMessage
				if index < len(trees) && trees[index] != nil {
					beside = apitest.SameShape(t, apitest.MustEncode(t, trees[index]))
				}
				places = append(places, apitest.StoredTextPlace{
					Text: text, Tree: beside, Mode: mode, Where: path.At() + "." + strconv.Itoa(index),
				})
			}
		case apitest.TreeUpSibling:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, apitest.StoredTextPlace{
				Text: text, Tree: tree(above, path.TreeMember()), Mode: mode, Where: path.At(),
			})
		case apitest.TreeHandoffFields:
			body, _ := value.(string)
			if body == "" {
				return
			}
			places = append(places, apitest.StoredTextPlace{
				Trees: apitest.TreesIn(t, holder[path.TreeMember()]), Want: handoffBodyTrees(t, body, mode), Where: path.At(),
			})
		case apitest.TreeAttributeFields:
			attributes, _ := value.(map[string]any)
			want := map[string]json.RawMessage{}
			var fields []string
			switch apitest.MemberString(holder, "kind") {
			case "constraint":
				fields = []string{"standard", "reference", "measurement", "value", "taken_where"}
			case "risk":
				fields = []string{"heading", "early_warning", "prevention"}
			case "lens":
				fields = []string{"verdict"}
			case "lens_kind", "interaction":
				fields = []string{"words"}
			}
			for _, field := range fields {
				if text := apitest.MemberString(attributes, field); text != "" {
					want[field] = apitest.SameShape(t, pmdoc.DisplayJSONWithout(text, mode, nil))
				}
			}
			trees := apitest.TreesIn(t, holder[path.TreeMember()])
			if len(want) == 0 && len(trees) == 0 {
				return
			}
			places = append(places, apitest.StoredTextPlace{
				Trees: trees, Want: want, Where: path.At() + " of " + apitest.MemberString(holder, "kind"),
			})
		case apitest.TreeEventEnvelope:
			want := expectedEventTrees(t, holder)
			trees := apitest.TreesIn(t, holder[path.TreeMember()])
			if len(want) == 0 && len(trees) == 0 {
				return
			}
			kind := apitest.MemberString(holder, "type")
			places = append(places, apitest.StoredTextPlace{
				Trees: trees, Want: want, Event: kind, Where: path.At() + " of " + kind,
			})
		default:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, apitest.StoredTextPlace{
				Text: text, Tree: tree(holder, path.TreeMember()), Mode: mode, Piece: isPiece(path, holder), Where: path.At(),
			})
		}
	})
	return places
}

func expectedEventTrees(t *testing.T, event map[string]any) map[string]json.RawMessage {
	t.Helper()
	want := map[string]json.RawMessage{}
	payload, _ := event["payload"].(map[string]any)
	add := func(object map[string]any, prefix, field string, mode pmdoc.DisplayMode) {
		if text, ok := object[field].(string); ok && text != "" {
			want[prefix+"."+field] = apitest.SameShape(t, pmdoc.DisplayJSONWithout(text, mode, nil))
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
				want[prefix+".selected."+strconv.Itoa(index)] = apitest.SameShape(t, pmdoc.DisplayJSONWithout(text, pmdoc.DisplayLatest, nil))
			}
		}
	}
	piece := func(object map[string]any, at, field string, mode pmdoc.DisplayMode) {
		if text := apitest.MemberString(object, field); text != "" {
			want[at+"."+field] = apitest.SameShape(t, pmdoc.DisplayJSONWithout(pmdoc.PieceMarkdown(text), mode, nil))
		}
	}
	replyBlock := func() {
		block := child(payload, "reply_block")
		mode := ReplyBlockMode(nil, block)
		if refs.ItemBodyBlock(refs.ReplyBlockOwner(apitest.MemberString(block, "node"))) {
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
	kind := apitest.MemberString(event, "type")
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
	case "architecture.synced", "artifact.created", "artifact.version", "handoff.recorded",
		"issue.pull_request_attribution_changed", "issue.role_holders_changed",
		"plan.recorded", "priority.updated", "project.created", "project.updated", "pull_request.finalized",
		"result.recorded", "settings.architecture_source.updated", "settings.project_default_assignee.updated",
		"settings.spec_source.updated", "step.recorded", "user_agent_state.updated", "user_state.updated",
		"workflow.task.changed", "workflow.report.accepted", "workflow.wait.declared":
	default:
		t.Errorf("the seed's event type %q has no independent tree expectation; add its text fields", kind)
	}
	return want
}

func handoffBodyTrees(t *testing.T, body string, mode pmdoc.DisplayMode) map[string]json.RawMessage {
	t.Helper()
	tree := func(text string) json.RawMessage {
		return apitest.SameShape(t, pmdoc.DisplayJSONWithout(text, mode, nil))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil || fields == nil {
		return map[string]json.RawMessage{"": tree(body)}
	}
	trees := map[string]json.RawMessage{}
	for name, raw := range fields {
		pointer := "/" + core.HandoffPointerTokenForTest.Replace(name)
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			if text != "" {
				trees[pointer] = tree(text)
			}
			continue
		}
		if name != core.HandoffProofFieldForTest {
			continue
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			continue
		}
		for index, entry := range entries {
			var held string
			if err := json.Unmarshal(entry, &held); err == nil && held != "" {
				trees[pointer+"/"+strconv.Itoa(index)] = tree(held)
			}
		}
	}
	return trees
}
