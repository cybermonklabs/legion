//go:build testhooks

package routedrives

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
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// StoredTextVariants are the variants in which the walk of the stored texts reads route: by each
// parameter of its own in apitest.VariantKeys, and a case by those of its entry.
func StoredTextVariants(route core.ApiRouteForTest) []apitest.ReadVariant {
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
				variant := apitest.ReadVariant{Name: key + "=" + value, Query: key + "=" + url.QueryEscape(value)}
				if needs, held := apitest.VariantNeeds[variant.Name]; held {
					variant.Name, variant.Query = variant.Name+"&"+needs, variant.Query+"&"+needs
				}
				variants = append(variants, variant)
			}
		}
	}
	return append(variants, apitest.ShapeVariants[route.Method+" "+route.Pattern]...)
}

type storedTextReading struct {
	at, variant string
	past        bool
}

func storedTextReadings(route core.ApiRouteForTest, targets, atTheCut []string, cut string) []storedTextReading {
	var readings []storedTextReading
	variants := StoredTextVariants(route)
	for _, target := range targets {
		for _, variant := range variants {
			if !takesVariant(route, target, variant) {
				continue
			}
			readings = append(readings, storedTextReading{at: apitest.WithQuery(target, variant.Query), variant: variant.Name})
		}
	}
	if !answersAtACut(route) {
		return readings
	}
	if len(atTheCut) == 0 {
		for _, target := range targets {
			if slices.Contains(route.Refusals, core.FormNotServedAtACutRefusal) {
				target = strings.Replace(target, "include=text,blocks", "include=blocks", 1)
			}
			atTheCut = append(atTheCut, target)
		}
	}
	for _, target := range atTheCut {
		readings = append(readings, storedTextReading{at: apitest.WithQuery(target, "as_of="+url.QueryEscape(cut)), variant: "as_of=" + cut, past: true})
	}
	return readings
}

func answersAtACut(route core.ApiRouteForTest) bool {
	return route.Method == http.MethodGet && route.Read.AsOf == core.AsOfAnswersForTest
}

func takesVariant(route core.ApiRouteForTest, target string, variant apitest.ReadVariant) bool {
	needs, named := apitest.VariantTargets[route.Method+" "+route.Pattern][variant.Name]
	if !named {
		return true
	}
	_, query, _ := strings.Cut(target, "?")
	held, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	wanted, err := url.ParseQuery(needs)
	if err != nil {
		return false
	}
	for key, values := range wanted {
		for _, value := range values {
			if !slices.Contains(held[key], value) {
				return false
			}
		}
	}
	return true
}

// DriveStoredText reads the route at each target, in every variant of it that the target takes
// (apitest.VariantTargets), and at the cut: at the targets of atTheCut where it names any, since a
// route may refuse a form of the present there, and at the same targets otherwise. A route that
// answers a past time fails where no answer at the cut held a stored text. The targets of a case lie
// at the address of its route, whose document declares what the case answers.
func (w *DriveWorld) DriveStoredText(t *testing.T, route core.ApiRouteForTest, targets, atTheCut []string, body any, paths []apitest.StoredTextPath, document map[string]any, cut string) int {
	t.Helper()
	name := route.Method + " " + route.Pattern
	method, pattern := route.CalledAddress()
	for _, path := range paths {
		if path.NoReadFills(name) {
			continue
		}
		t.Run("the document declares the tree of "+path.At(), func(t *testing.T) {
			apitest.RequireTreeInRouteSchema(t, document, method, pattern, path.SchemaPath(), path.Entry.Form != apitest.TreeEventEnvelope)
		})
	}
	held := map[string]bool{}
	namedPlain, logged := map[string]bool{}, map[string]bool{}
	readings, pastTexts := 0, 0
	for _, reading := range storedTextReadings(route, targets, atTheCut, cut) {
		at, variant := reading.at, reading.variant
		bare := w.storedTextAnswer(t, route, method, at, body, false)
		if bare.Code != http.StatusOK {
			t.Errorf("%s %s (%s) answered %d, so this variant reads nothing: %s", route.Method, at, variant, bare.Code, apitest.CutBody(bare.Body.String()))
			continue
		}
		if name == "GET /api/v1/issues/{key}" || name == "GET /api/v2/issues/{key}" || name == "GET /api/v2/issues/{key}/tree" {
			apitest.RequireNoTrees(t, name+" "+at+" ("+variant+")", bare)
		}
		carried := w.storedTextAnswer(t, route, method, at, body, true)
		if carried.Code != http.StatusOK {
			t.Errorf("%s %s (%s) answered %d under the header and %d without it: %s",
				route.Method, at, variant, carried.Code, bare.Code, apitest.CutBody(carried.Body.String()))
			continue
		}
		readings++
		if strings.HasSuffix(route.Pattern, "/reference-targets") {
			readPlainTargetNames(t, name+" "+at, carried, namedPlain)
		}
		carriedAnswer, bareAnswer := decodedAnswer(t, carried), decodedAnswer(t, bare)
		if name == apitest.WorkflowStoredTextRead {
			requireWorkflowTreeVariant(t, bare, carried, paths)
		}
		for _, path := range paths {
			texts := readStoredTexts(t, carriedAnswer, path)
			if len(texts) > 0 {
				held[path.At()] = true
			}
			if reading.past {
				pastTexts += len(texts)
			}
			t.Logf("%s %s (%s) %s: %d stored texts", name, at, variant, path.At(), len(texts))
			for _, text := range texts {
				text.Check(t, name+" ("+variant+")", path)
				for member := range text.Want {
					logged[text.Event+" "+member] = true
				}
			}
			for _, bareText := range readStoredTexts(t, bareAnswer, path) {
				if bareText.Tree != nil || len(bareText.Trees) != 0 {
					t.Errorf("%s (%s) carries %s of %s without the header: %s %v",
						name, variant, path.TreeMember(), path.At(), bareText.Tree, bareText.Trees)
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
	readable := false
	for _, path := range paths {
		why, exempt := apitest.NoTextAtPath[name][path.At()]
		if !exempt && strings.HasSuffix(path.At(), "replies.[].suggestion.replace_with") {
			why, exempt = apitest.NoSuggestionInAReply, true
		}
		readable = readable || !exempt && !path.NoReadFills(name)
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
	if answersAtACut(route) && readable && pastTexts == 0 {
		t.Errorf("%s answers a past time, and no answer at %s held a stored text", name, cut)
	}
	return readings
}

func readPlainTargetNames(t *testing.T, read string, response *httptest.ResponseRecorder, namedPlain map[string]bool) {
	t.Helper()
	for _, target := range apitest.ReferenceTargetMembers(t, response) {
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

func (w *DriveWorld) storedTextAnswer(t *testing.T, route core.ApiRouteForTest, method, target string, body any, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if strings.Contains(route.Pattern, "{session_id}") || ReadRowDrives[route.Method+" "+route.Pattern].ProvenSession {
		request = w.Caller.Presenting(t, method, target, w.Writer, body)
	} else {
		request = apitest.NewDispatchRequest(t, method, target, body, apitest.DrivePerson)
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
	reflect.TypeOf(nodes.DecisionReadingForTest{}):            {Field: "Text", Of: func(map[string]any) bool { return true }},
	reflect.TypeOf(conversations.CommentBodyBlockV2ForTest{}): {Field: "Text", Of: func(map[string]any) bool { return true }},
	reflect.TypeOf(model.ReplyBlock{}): {Field: "Text", Of: func(holder map[string]any) bool {
		return refs.ItemBodyBlock(refs.ReplyBlockOwner(apitest.MemberString(holder, "node")))
	}},
}

func isPiece(path apitest.StoredTextPath, holder map[string]any) bool {
	rule, held := pieceFields[reflect.TypeOf(path.Entry.Row)]
	return held && rule.Field == path.Entry.Field && rule.Of(holder)
}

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
			want := apitest.ExpectedEventTrees(t, holder)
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
		pointer := "/" + documentkit.HandoffPointerTokenForTest.Replace(name)
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			if text != "" {
				trees[pointer] = tree(text)
			}
			continue
		}
		if name != documentkit.HandoffProofFieldForTest {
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
