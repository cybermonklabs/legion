// display_trees_routes_test.go holds every read of stored text to one rule: the read answers the
// display tree of that text, and answers it only under `Dispatch-Trees: 1`
// (TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader). Where
// display_trees_test.go names the reads it checks one by one, this walks the route table itself,
// so a read that answers a stored text with no tree beside it fails here by name, and a route
// added later joins the walk without a line written for it.
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A stored text is a text whose write stores its display tree (texttrees.StoreFor,
// server.storeDisplayTrees, docs' collectVersionText and the architecture importer's
// storeComponentTrees), or a cut or a piece of such a text that a read answers: an excerpt, a
// first line, a snippet, an item block's text, a string inside a handoff's body.
//
// Every other string of an answer is no stored text and stands in no registry below: a title, a
// label of the board or the settings, a route's or an action's description, a version's summary,
// `dispatch_words` (Dispatch's own words, of which texttrees.VisitAskTexts stores no tree), a
// table cell's text in a block list (the document's own tree holds it), a spec form's finding
// excerpt, a near-copy check's reason and a plan rating's reason, since no writer stores their
// trees.

// treeForm is how the tree of one stored text stands beside it in an answer.
type treeForm int

const (
	// treeSibling is `<field>_tree` beside the text, the shape every read shape of
	// display_trees.go uses.
	treeSibling treeForm = iota
	// treeSiblingList is `<field>_trees` beside a list of texts, one tree at each text's own
	// index: the labels an answer chose (model.AskAnswerWithTree.SelectedTrees).
	treeSiblingList
	// treeUpSibling is a tree one level above the text, named for the two steps that reach it:
	// the reason an issue's components give (`components.reason`) has its tree at the row's own
	// `components_reason_tree`, because model.Issue is an event payload and no payload gains a
	// field.
	treeUpSibling
	// treeHandoffFields is the `field_trees` map beside a handoff's body, keyed by each drawn
	// string's JSON Pointer into that body (handoffRead).
	treeHandoffFields
	// treeEventEnvelope is the event envelope's own `trees` map, keyed by the payload field's
	// path (attachEventTrees): the payload itself is the row the bus carries and gains no field.
	treeEventEnvelope
)

// storedTextField is one entry of the registry: the Go struct a stored text stands on, the field
// that holds it, where that text's tree stands, and the reads that answer it. only, where it is
// set, is the condition under which the field holds a stored text at all.
type storedTextField struct {
	row   any
	field string
	form  treeForm
	reads string
	only  func(holder map[string]any) bool
}

// descriptionAct is the act of a priority's history that states a description, the one act whose
// value is a stored text: every other act states a title, an owner, a rank, a state, a visibility
// or an issue, none of which any writer stores a tree of.
func descriptionAct(holder map[string]any) bool {
	field, _ := holder["field"].(string)
	return field == "description"
}

// storedTextRegistry is every stored text an answer of this API can carry, as the plan of
// dispatch://INFRA-7366 lists it, with the two entries the registry's own check adds
// (TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader, its last step): a
// reference row's name and a batched reference read's text, each of which already carries a
// `_tree` sibling on a route's response type.
var storedTextRegistry = []storedTextField{
	// A comment's body and a reply's, and the bodies a correction kept.
	{model.Comment{}, "Body", treeSibling, "the comment lists and threads, one comment, the inbox, the event logs", nil},
	{postHistoryEntry{}, "Body", treeSibling, "a comment's and a message's history and corrections entries", nil},
	{model.MyAnswerReply{}, "Body", treeSibling, "the reply of a row of the caller's answer history", nil},
	// A message's body.
	{model.Message{}, "Body", treeSibling, "the message lists and threads, one message, the agent's messages, the event logs", nil},
	// An item block's text, and the text of the block a reply answers.
	{model.ItemBlock{}, "Text", treeSibling, "the comment and message block reads, and include=blocks of /api/v2's reads of one", nil},
	{model.ReplyBlock{}, "Text", treeSibling, "the block a reply answers, on every read that carries a reply", nil},
	// A broadcast's body.
	{broadcast{}, "Body", treeSibling, "the broadcast list and one broadcast", nil},
	// An ask: its question, each option, the answer and the labels it chose, the resolution's
	// reason and the texts an edit replaced.
	{model.Ask{}, "Question", treeSibling, "every ask read", nil},
	{model.AskOption{}, "Label", treeSibling, "every ask read", nil},
	{model.AskOption{}, "Description", treeSibling, "every ask read", nil},
	{model.AskAnswer{}, "Text", treeSibling, "every read that answers an ask's answer", nil},
	{model.AskAnswer{}, "Selected", treeSiblingList, "every read that answers an ask's answer", nil},
	{model.AskResolution{}, "Reason", treeSibling, "every read that answers an ask's resolution", nil},
	{model.AskEditPrevious{}, "Question", treeSibling, "an ask's recorded rewordings", nil},
	{openAsk{}, "Question", treeSibling, "GET /api/v1/asks/open", nil},
	{model.MyAnswerRow{}, "Question", treeSibling, "the caller's answer history", nil},
	{model.SessionAnswer{}, "Text", treeSibling, "the session answers reads", nil},
	{model.SessionAnswer{}, "Selected", treeSiblingList, "the session answers reads", nil},
	{model.SessionAnswerAsk{}, "Question", treeSibling, "the session answers reads", nil},
	{model.TextAsk{}, "Answer", treeSibling, "the text reads' asks", nil},
	{model.TextAsk{}, "Selected", treeSiblingList, "the text reads' asks", nil},
	// A document: a version's markdown, and the reasons a review and an approval give.
	{artifactText{}, "Markdown", treeSibling, "the document text reads", nil},
	{artifactVersionText{}, "Markdown", treeSibling, "the version reads", nil},
	{artifactV2{}, "Markdown", treeSibling, "include=text of /api/v2's document reads", nil},
	{model.ArtifactApproval{}, "Reason", treeSibling, "every document read and the references reads", nil},
	{model.ArtifactReview{}, "Reason", treeSibling, "the reviews reads", nil},
	// A handoff's body strings.
	{model.Handoff{}, "Body", treeHandoffFields, "one handoff and the latest of a phase", nil},
	{handoffBody{}, "Body", treeHandoffFields, "the bodies of an issue's handoffs", nil},
	{handoffV2{}, "Body", treeHandoffFields, "include=body of GET /api/v2/issues/{key}/handoffs", nil},
	// The reason an issue's components give for touching none.
	{model.IssueComponents{}, "Reason", treeUpSibling, "the issue reads and the issue lists", nil},
	// A priority's description, and the description an act of its history states.
	{model.Priority{}, "Description", treeSibling, "the priority lists", nil},
	{model.PriorityAct{}, "Value", treeSibling, "the priority history and acts", descriptionAct},
	// The architecture model, the coverage, the decisions and the check results.
	{model.ArchitectureTreeComponent{}, "Prose", treeSibling, "the architecture reads", nil},
	{model.ArchitectureTreeNone{}, "Reason", treeSibling, "the architecture reads", nil},
	{model.RequirementCoverage{}, "Text", treeSibling, "the coverage reads", nil},
	{model.Decision{}, "Text", treeSibling, "the decisions reads", nil},
	{model.CheckBlock{}, "Text", treeSibling, "the results reads", nil},
	{model.CheckResult{}, "Observed", treeSibling, "the results reads", nil},
	// The reference graph: a node's text, the text a reference pinned, an edge's excerpt and a
	// backlink's.
	{model.GraphNode{}, "Text", treeSibling, "the references reads", nil},
	{model.BlockPin{}, "Text", treeSibling, "the references reads", nil},
	{model.GraphExcerpt{}, "Text", treeSibling, "the references reads", nil},
	{model.ReferencedBy{}, "Excerpt", treeSibling, "the artifact references reads", nil},
	// The two the registry's own check adds: a reference row's name already carries a `_tree`
	// sibling, on the row of the issue references read (model.ReferenceLink, which /api/v2's row
	// embeds) and on /api/v1's own shaped row, which declares the row's members itself.
	{model.ReferenceLink{}, "Name", treeSibling, "the issue references reads", nil},
	{referenceLinkRead{}, "Name", treeSibling, "GET /api/v1/issues/{key}/references", nil},
	// A reply row's subject and the first line of the reply under it.
	{model.MyReplyRow{}, "Subject", treeSibling, "the caller's replies read", nil},
	{model.MyReplyReply{}, "FirstLine", treeSibling, "the caller's replies read", nil},
	// A person's node title: the first line of a stored body.
	{personNode{}, "Title", treeSibling, "GET /api/v1/people/{login}/nodes and GET /api/v2/nodes", nil},
	// A search hit's snippet and a related read's.
	{model.SearchResult{}, "Snippet", treeSibling, "the search reads", nil},
	{model.WriteSuggestion{}, "Snippet", treeSibling, "the related reads", nil},
	// Each stored text an event's payload carries, whose trees ride in the envelope.
	{model.Event{}, "Payload", treeEventEnvelope, "the event logs", nil},
}

// storedTextIndex is the registry keyed by the Go struct and field each entry names. It fails for
// an entry naming a field its struct does not hold, so a field renamed in the model is a failure
// here rather than a path the walk never finds.
func storedTextIndex(t *testing.T) map[reflect.Type]map[string]storedTextField {
	t.Helper()
	index := map[reflect.Type]map[string]storedTextField{}
	for _, entry := range storedTextRegistry {
		row := reflect.TypeOf(entry.row)
		if _, held := row.FieldByName(entry.field); !held {
			t.Fatalf("the registry names %s.%s, which that type does not hold", row, entry.field)
		}
		if index[row] == nil {
			index[row] = map[string]storedTextField{}
		}
		index[row][entry.field] = entry
	}
	return index
}

// The steps of a path into an answer that are no field name: one element of a list, and one value
// of a map.
const (
	listStep = "[]"
	mapStep  = "{}"
)

// storedTextPath is one place a route's answer shape holds a stored text: the steps into the
// answer, each a JSON member name, listStep or mapStep, with the registry entry that stands
// there.
type storedTextPath struct {
	steps []string
	entry storedTextField
}

// at is the path as a reader names it.
func (p storedTextPath) at() string { return strings.Join(p.steps, ".") }

// jsonName is the JSON member name of a struct field, and false for one encoding/json leaves
// out. An embedded struct this package declares with a name of its own (`page[…]`, which a
// /api/v2 row embeds) writes its own exported members where it stands, so it is named here
// though the field itself is unexported.
func jsonName(field reflect.StructField) (string, bool) {
	if field.PkgPath != "" && !field.Anonymous {
		return "", false
	}
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	switch name {
	case "-":
		return "", false
	case "":
		return field.Name, true
	}
	return name, true
}

// walkStoredTexts lists each path of row at which a field of the registry stands, under steps.
// A type is not walked inside itself (walking), so a shape that holds itself is read once on each
// branch rather than for ever.
func walkStoredTexts(row reflect.Type, steps []string, index map[reflect.Type]map[string]storedTextField, walking map[reflect.Type]bool, found *[]storedTextPath) {
	for row.Kind() == reflect.Pointer {
		row = row.Elem()
	}
	switch row.Kind() {
	case reflect.Slice, reflect.Array:
		walkStoredTexts(row.Elem(), append(steps, listStep), index, walking, found)
		return
	case reflect.Map:
		walkStoredTexts(row.Elem(), append(steps, mapStep), index, walking, found)
		return
	case reflect.Struct:
	default:
		return
	}
	if walking[row] {
		return
	}
	walking[row] = true
	defer delete(walking, row)
	for position := range row.NumField() {
		field := row.Field(position)
		name, encoded := jsonName(field)
		if !encoded {
			continue
		}
		at := steps
		if field.Anonymous && field.Tag.Get("json") == "" {
			// An embedded struct with no name of its own writes its fields where it stands.
			walkStoredTexts(field.Type, at, index, walking, found)
			continue
		}
		at = append(slices.Clone(steps), name)
		if entry, registered := index[row][field.Name]; registered {
			*found = append(*found, storedTextPath{steps: at, entry: entry})
			continue
		}
		walkStoredTexts(field.Type, at, index, walking, found)
	}
}

// storedTextPathsOf is every path of the route's answers at which a stored text stands: its
// success body and each answer its shape names beside it (routeShape.Also), each path once.
func storedTextPathsOf(route apiRoute, index map[reflect.Type]map[string]storedTextField) []storedTextPath {
	shape := route.shape()
	bodies := []any{shape.Response}
	for _, answer := range shape.Also {
		bodies = append(bodies, answer.Body)
	}
	var found []storedTextPath
	for _, body := range bodies {
		if body == nil {
			continue
		}
		walkStoredTexts(reflect.TypeOf(body), nil, index, map[reflect.Type]bool{}, &found)
	}
	seen := map[string]bool{}
	paths := make([]storedTextPath, 0, len(found))
	for _, path := range found {
		if key := path.at(); !seen[key] {
			seen[key] = true
			paths = append(paths, path)
		}
	}
	sort.Slice(paths, func(left, right int) bool { return paths[left].at() < paths[right].at() })
	return paths
}

// treeMember is the JSON member that carries the tree of the text at path, and the member above
// it for a tree that stands one level up (treeUpSibling).
func (p storedTextPath) treeMember() string {
	last := p.steps[len(p.steps)-1]
	switch p.entry.form {
	case treeSiblingList:
		return last + "_trees"
	case treeUpSibling:
		return p.steps[len(p.steps)-2] + "_" + last + "_tree"
	case treeHandoffFields:
		return "field_trees"
	case treeEventEnvelope:
		return "trees"
	}
	return last + "_tree"
}

// schemaPath is the path the emitted document declares the tree at, as requireTreeInAnswerSchema
// reads one: a list element is `0`, a map value any name the schema's additionalProperties
// answers.
func (p storedTextPath) schemaPath() string {
	above := p.steps[:len(p.steps)-1]
	if p.entry.form == treeUpSibling {
		above = p.steps[:len(p.steps)-2]
	}
	steps := make([]string, 0, len(above)+2)
	for _, step := range above {
		switch step {
		case listStep:
			steps = append(steps, "0")
		case mapStep:
			steps = append(steps, "value")
		default:
			steps = append(steps, step)
		}
	}
	steps = append(steps, p.treeMember())
	switch p.entry.form {
	case treeSiblingList:
		steps = append(steps, "0")
	case treeHandoffFields:
		steps = append(steps, "value")
	}
	return strings.Join(steps, ".")
}

// eachPlace calls visit at every place of answer that steps reaches: with the object that holds
// the member, the object that holds that one, and the member's value.
func eachPlace(value any, steps []string, at int, above, holder map[string]any, visit func(above, holder map[string]any, value any)) {
	if at == len(steps) {
		visit(above, holder, value)
		return
	}
	switch steps[at] {
	case listStep:
		items, _ := value.([]any)
		for _, item := range items {
			eachPlace(item, steps, at+1, above, holder, visit)
		}
	case mapStep:
		values, _ := value.(map[string]any)
		for _, name := range sortedMembers(values) {
			eachPlace(values[name], steps, at+1, above, holder, visit)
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
		eachPlace(child, steps, at+1, holder, object, visit)
	}
}

// sortedMembers is the keys of a decoded JSON object in one order, whichever order the decoder
// left them in.
func sortedMembers(values map[string]any) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// --- the reads ---------------------------------------------------------------------------
//
// Each route pattern takes its target from a table built from the seeded records: the read drive's
// own registry (readRowDrives, read_class_drive_test.go), whose target names every wildcard of
// each GET row filled from the seed this world writes (driveWorld.seed), and the table below for
// the reads that registry does not drive - the two reads served over POST - and for a GET whose
// drive sends no stored text.

// storedTextRead is how this test calls one route: the target, with every wildcard filled from the
// seeded records and the query the route requires, and the body of a read served over POST.
type storedTextRead struct {
	target string
	body   any
	// why says what this entry answers that the read drive's own target does not.
	why string
}

// The two reads this API serves over POST, which answer stored text as a GET does.
const (
	relatedRead         = "POST /api/v1/projects/{key}/related"
	relatedSearchesRead = "POST /api/v2/projects/{key}/related-searches"
)

// storedTextReads is the target of each read this test sends that the read drive does not drive,
// and of each read whose drive answers no stored text.
var storedTextReads = map[string]storedTextRead{
	relatedRead: {
		target: "/api/v1/projects/$project/related",
		body:   map[string]any{"title": "The issue page lists every open ask", "text": "A related read over POST."},
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
	relatedSearchesRead: {
		target: "/api/v2/projects/$project/related-searches",
		body:   map[string]any{"title": "The issue page lists every open ask", "text": "A related read over POST."},
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
}

// --- the variants ------------------------------------------------------------------------
//
// A route is read once for each value of every query key that changes which fields its answer
// holds: include, order, thread and blocks, each value from the key's own enum (a boolean key
// takes `true`), and as_of at the seed's time on each route that answers at a cut (asOfAnswers),
// since a read at a cut answers the same fields from the shadow tables.
//
// Every other query key is sent by no variant, because it only narrows or pages the rows an
// answer already holds and changes no field of a row: limit, offset, cursor, before, after,
// state, kind, author, person, project, q, since, until, ids, ref, to, from, versions, download,
// direction and the rest of the filters. A row this test never reads is a row of the same shape
// as the rows it reads.

// variantKeys are the query keys whose values change which fields an answer holds.
var variantKeys = []string{"include", "order", "thread", "blocks"}

// readVariant is one reading of a route: the query it adds to the route's target, and its name.
type readVariant struct {
	name  string
	query string
}

// variantsOf is every variant of a route: the answer as the target asks for it, one reading for
// each value of each variant key the route's query declares, and the cut where the route answers
// one.
func variantsOf(route apiRoute, cut string) []readVariant {
	variants := []readVariant{{name: "as the target asks"}}
	if params := route.shape().Params; params != nil {
		shape := reflect.TypeOf(params)
		for shape.Kind() == reflect.Pointer {
			shape = shape.Elem()
		}
		for position := range shape.NumField() {
			field := shape.Field(position)
			key, _, _ := strings.Cut(field.Tag.Get("query"), ",")
			if !slices.Contains(variantKeys, key) {
				continue
			}
			values := strings.Split(field.Tag.Get("enum"), ",")
			if field.Tag.Get("enum") == "" {
				// A key whose declaration names no value: `true` where it is a boolean, and
				// nothing at all otherwise, since the route itself does not say what it takes
				// (eventListQuery's order, which asc and desc alone page the log by and which
				// changes no field of a row).
				if field.Type.Kind() != reflect.Bool {
					continue
				}
				values = []string{"true"}
			}
			for _, value := range values {
				variants = append(variants, readVariant{name: key + "=" + value, query: key + "=" + url.QueryEscape(value)})
			}
		}
	}
	if route.Method == http.MethodGet && route.Read.AsOf == asOfAnswers {
		variants = append(variants, readVariant{name: "as_of=" + cut, query: "as_of=" + url.QueryEscape(cut)})
	}
	return variants
}

// withQuery is target carrying one more query key.
func withQuery(target, query string) string {
	if query == "" {
		return target
	}
	if strings.Contains(target, "?") {
		return target + "&" + query
	}
	return target + "?" + query
}

// --- the walk ----------------------------------------------------------------------------

// TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader walks every GET route of the
// table under /api/v1 and /api/v2, and the two reads served over POST, for the paths at which a
// stored text of the registry stands in the Go type the route answers. For each such path, on each
// variant of the read: the emitted document of that version declares the tree beside it, a request
// carrying `Dispatch-Trees: 1` is answered the tree pmdoc.DisplayJSON makes of exactly the text
// beside it, and a request without the header is answered no tree at all.
//
// It fails naming a stored-text route with no target, so a new route joins the walk by failing;
// naming a route and a path that no variant's answer holds as a non-empty text, so a seed that
// misses a record cannot hide a route; and naming each field of a route's response type that
// carries a `_tree` sibling and stands in no registry entry.
func TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	index := storedTextIndex(t)
	requireRegistryHoldsEveryTreeField(t, index)

	world := newStoredTextWorld(t)
	cut := world.cut(t)
	documents := map[apiVersion]map[string]any{}
	for _, version := range openAPIVersions {
		tree, _ := readOpenAPITreeOf(t, version)
		documents[version], _ = tree.(map[string]any)
	}

	routes, reads := 0, 0
	for _, route := range (&server{}).routes() {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet && name != relatedRead && name != relatedSearchesRead {
			continue
		}
		paths := storedTextPathsOf(route, index)
		if len(paths) == 0 {
			continue
		}
		routes++
		read, driven := storedTextReads[name]
		if !driven {
			drive, held := readRowDrives[name]
			if !held {
				t.Errorf("%s answers stored text at %d paths and no table gives it a target: add one to storedTextReads",
					name, len(paths))
				continue
			}
			read = storedTextRead{target: drive.target}
		}
		target := world.fill(t, read.target)
		t.Run(name, func(t *testing.T) {
			reads += world.driveStoredText(t, route, target, read.body, paths, documents[route.Version], cut)
		})
	}
	for _, name := range []string{relatedRead, relatedSearchesRead} {
		if !slices.ContainsFunc((&server{}).routes(), func(route apiRoute) bool {
			return route.Method+" "+route.Pattern == name
		}) {
			t.Errorf("the table mounts no %s, which this test reads as a read served over POST", name)
		}
	}
	t.Logf("walked %d routes that answer stored text, in %d readings", routes, reads)
}

// driveStoredText reads one route in every variant and holds each stored text of its answer to the
// rule. It answers how many readings it made.
func (w *driveWorld) driveStoredText(t *testing.T, route apiRoute, target string, body any, paths []storedTextPath, document map[string]any, cut string) int {
	t.Helper()
	name := route.Method + " " + route.Pattern
	for _, path := range paths {
		t.Run("the document declares the tree of "+path.at(), func(t *testing.T) {
			requireTreeInRouteSchema(t, document, route.Method, route.Pattern, path.schemaPath(), path.entry.form != treeEventEnvelope)
		})
	}
	held := map[string]bool{}
	readings := 0
	for _, variant := range variantsOf(route, cut) {
		at := withQuery(target, variant.query)
		bare := w.storedTextAnswer(t, route, at, body, false)
		if bare.Code != http.StatusOK {
			t.Logf("%s %s (%s) answered %d, so this variant reads nothing: %s", route.Method, at, variant.name, bare.Code, cutBody(bare.Body.String()))
			continue
		}
		carried := w.storedTextAnswer(t, route, at, body, true)
		if carried.Code != http.StatusOK {
			t.Errorf("%s %s (%s) answered %d under the header and %d without it: %s",
				route.Method, at, variant.name, carried.Code, bare.Code, cutBody(carried.Body.String()))
			continue
		}
		readings++
		for _, path := range paths {
			texts := readStoredTexts(t, carried, path)
			if len(texts) > 0 {
				held[path.at()] = true
			}
			t.Logf("%s (%s) %s: %d stored texts", name, variant.name, path.at(), len(texts))
			for _, text := range texts {
				text.check(t, name+" ("+variant.name+")", path)
			}
			for _, bareText := range readStoredTexts(t, bare, path) {
				if bareText.tree != nil {
					t.Errorf("%s (%s) carries %s of %s without the header: %s",
						name, variant.name, path.treeMember(), path.at(), bareText.tree)
				}
			}
		}
	}
	for _, path := range paths {
		if !held[path.at()] && !slices.Contains(textsNoReadFills[reflect.TypeOf(path.entry.row)], path.entry.field) {
			t.Errorf("%s answers %s (%s) and no variant's answer held a text there: the seed holds no such record",
				name, path.at(), path.entry.reads)
		}
	}
	return readings
}

// storedTextAnswer is one reading of a route: sent by the seeded agent session on a route whose
// pattern names one, and by the person the seed writes as on every other, which is the caller of
// the `me` routes and of the inbox and an authorized reader of the rest. trees says whether it
// carries `Dispatch-Trees: 1`.
func (w *driveWorld) storedTextAnswer(t *testing.T, route apiRoute, target string, body any, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if strings.Contains(route.Pattern, "{session_id}") {
		request = w.caller.presenting(t, route.Method, target, w.writer, body)
	} else {
		request = newDispatchRequest(t, route.Method, target, body, drivePerson)
	}
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	if route.Method != http.MethodGet {
		// A keyed write claims its key, so each reading carries a key of its own and no reading
		// is answered another's recorded answer.
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("stored-text-%d", storedTextReadings.Add(1)))
	}
	return w.rig.serve(request)
}

// storedTextPlace is one stored text an answer holds, with the tree the answer carries beside it.
type storedTextPlace struct {
	text string
	tree json.RawMessage
	// trees, on a handoff's body and on an event, is every tree the answer carries for the texts
	// that body or that payload holds, keyed as the answer keys them, and want what those keys
	// and trees must be.
	trees, want map[string]json.RawMessage
	where       string
}

// textsNoReadFills is every registry field that no read of this API answers filled, which the
// rule above exempts - and that rule alone: wherever such a field does hold a text, the tree
// beside it is held to the same rule as every other, so a read that starts filling it is held at
// once.
//
// Both are a graph node's text and the text its pin recorded. A node of an edge list, of a block
// link, of a decision's links or of an issue references row is resolved by refs.resolveNodes
// (refs/graph.go), which sets neither: the nodes it answers carry their kind, their address and
// their facts, and the text it reads of a node goes into the edge's excerpt instead
// (refs/graph.go, where edge.Excerpt is set from node.name), and refs.BlockLinks builds a link's
// two ends from the same map (refs/blocks.go). The one node that carries a text is the node a
// references read names, and only where that node is a block (api/references.go, where
// blockReferenceNode and itemBlockReferenceNode set node.Text from refs.CurrentBlockText and
// refs.CurrentItemBlockText); model.GraphNode's own doc comment states the rule - "Text and Pin
// are set only on the node a reference read names". Each read drive names an issue or a document
// at every such route, so no target of this walk reaches that one node either.
var textsNoReadFills = map[reflect.Type][]string{
	reflect.TypeOf(model.GraphNode{}): {"Text"},
	reflect.TypeOf(model.BlockPin{}):  {"Text"},
}

// snippetFields are the two registry fields whose tree is the snippet's own reading rather than
// pmdoc.DisplayJSON of the text beside it: a search hit's snippet and a related item's, which
// carry the match marked (pmdoc.DisplaySnippetJSON, search.go's scanSearchRows, the rule
// TestASearchHitCarriesTheTreeOfItsSnippet holds). Every other field's tree is the plain reading
// of exactly the text beside it.
var snippetFields = map[reflect.Type]string{
	reflect.TypeOf(model.SearchResult{}):    "Snippet",
	reflect.TypeOf(model.WriteSuggestion{}): "Snippet",
}

// snippetSentinels writes the marks a snippet carries back as the sentinels ts_headline left
// around the match, which markSnippet (search.go) turned into <mark> and </mark>.
var snippetSentinels = strings.NewReplacer("<mark>", markStart, "</mark>", markEnd)

// snippetMarkdown is the markdown a snippet's tree is read from, recovered from the snippet the
// answer carries: markSnippet writes the headline HTML-escaped with its sentinels as <mark> and
// </mark>, so this is that writing undone, and it is what search.go hands
// pmdoc.DisplaySnippetJSON.
func snippetMarkdown(snippet string) string {
	return html.UnescapeString(snippetSentinels.Replace(snippet))
}

// check holds one place to the rule: the tree beside the text is the tree pmdoc.DisplayJSON makes
// of exactly that text, in the display mode of the read - or, beside a snippet, the tree that
// snippet's own rule makes (snippetFields) - and the keyed trees of a handoff's body and of an
// event's payload are the trees of exactly the texts they hold.
func (place storedTextPlace) check(t *testing.T, read string, path storedTextPath) {
	t.Helper()
	switch path.entry.form {
	case treeHandoffFields, treeEventEnvelope:
		if !reflect.DeepEqual(place.trees, place.want) {
			t.Errorf("%s %s %s =\n\t%v\nwant the tree of each stored text it holds\n\t%v",
				read, place.where, path.treeMember(), place.trees, place.want)
		}
		return
	}
	want := sameShape(t, pmdoc.DisplayJSON(place.text, pmdoc.DisplayLatest))
	if snippetFields[reflect.TypeOf(path.entry.row)] == path.entry.field {
		want = sameShape(t, pmdoc.DisplaySnippetJSON(snippetMarkdown(place.text), markStart, markEnd))
	}
	if place.tree == nil {
		t.Errorf("%s answers the stored text %s and carries no %s under the header", read, place.where, path.treeMember())
		return
	}
	if !bytes.Equal(place.tree, want) {
		t.Errorf("%s %s %s is\n\t%s\nwant the tree of %q\n\t%s", read, place.where, path.treeMember(), place.tree, place.text, want)
	}
}

// readStoredTexts is every stored text the answer holds at path, each with the tree the answer
// carries beside it. A member the answer does not hold, one that is null and one whose text is
// empty is no stored text and is no place.
func readStoredTexts(t *testing.T, response *httptest.ResponseRecorder, path storedTextPath) []storedTextPlace {
	t.Helper()
	var answer any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", cutBody(response.Body.String()), err)
	}
	var places []storedTextPlace
	tree := func(holder map[string]any, member string) json.RawMessage {
		raw, held := holder[member]
		if !held || raw == nil {
			return nil
		}
		return sameShape(t, mustEncode(t, raw))
	}
	eachPlace(answer, path.steps, 0, nil, nil, func(above, holder map[string]any, value any) {
		if path.entry.only != nil && !path.entry.only(holder) {
			return
		}
		switch path.entry.form {
		case treeSiblingList:
			labels, _ := value.([]any)
			trees, _ := holder[path.treeMember()].([]any)
			for index, label := range labels {
				text, _ := label.(string)
				if text == "" {
					continue
				}
				var beside json.RawMessage
				if index < len(trees) && trees[index] != nil {
					beside = sameShape(t, mustEncode(t, trees[index]))
				}
				places = append(places, storedTextPlace{
					text: text, tree: beside, where: path.at() + "." + strconv.Itoa(index),
				})
			}
		case treeUpSibling:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, storedTextPlace{text: text, tree: tree(above, path.treeMember()), where: path.at()})
		case treeHandoffFields:
			body, _ := value.(string)
			if body == "" {
				return
			}
			places = append(places, storedTextPlace{
				trees: treesIn(t, holder[path.treeMember()]), want: handoffBodyTrees(t, body), where: path.at(),
			})
		case treeEventEnvelope:
			var event model.Event
			if err := json.Unmarshal(mustEncode(t, holder), &event); err != nil {
				t.Fatalf("read the event %s: %v", mustEncode(t, holder), err)
			}
			want := map[string]json.RawMessage{}
			eventPayloadTexts(event, func(at, text string) {
				want[at] = sameShape(t, pmdoc.DisplayJSON(text, pmdoc.DisplayLatest))
			})
			if len(want) == 0 {
				return
			}
			places = append(places, storedTextPlace{
				trees: treesIn(t, holder[path.treeMember()]), want: want, where: path.at() + " of " + event.Type,
			})
		default:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, storedTextPlace{text: text, tree: tree(holder, path.treeMember()), where: path.at()})
		}
	})
	return places
}

// treesIn is a map of trees an answer carries, each read as the value it is, and an empty map
// where the answer carries none, so a comparison names what is missing rather than failing on a
// nil.
func treesIn(t *testing.T, value any) map[string]json.RawMessage {
	t.Helper()
	trees := map[string]json.RawMessage{}
	held, _ := value.(map[string]any)
	for name, tree := range held {
		trees[name] = sameShape(t, mustEncode(t, tree))
	}
	return trees
}

// mustEncode is value as the JSON it decoded from.
func mustEncode(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	return encoded
}

// handoffBodyTrees is the tree of each string a handoff's card draws from body, keyed by that
// string's JSON Pointer into it (handoffRead.FieldTrees): every top-level field that holds a
// string, each entry of a `proof` list that is one, and the root for a body that is no JSON
// object.
func handoffBodyTrees(t *testing.T, body string) map[string]json.RawMessage {
	t.Helper()
	tree := func(text string) json.RawMessage { return sameShape(t, pmdoc.DisplayJSON(text, pmdoc.DisplayLatest)) }
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil || fields == nil {
		return map[string]json.RawMessage{"": tree(body)}
	}
	trees := map[string]json.RawMessage{}
	for name, raw := range fields {
		pointer := "/" + handoffPointerToken.Replace(name)
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			if text != "" {
				trees[pointer] = tree(text)
			}
			continue
		}
		if name != handoffProofField {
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

// requireTreeInRouteSchema is requireTreeInAnswerSchema for a route of any method: the GET rows
// go through that helper, and a read served over POST is read the same way from its own
// operation. tree says whether the member the path reaches is the display tree itself; an
// event's `trees` map is a map of them, keyed by each text's path, and the document declares the
// map.
func requireTreeInRouteSchema(t *testing.T, document map[string]any, method, pattern, treePath string, tree bool) {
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

// requireMemberInAnswerSchema is requireTreeInAnswerSchema for a GET row whose member is a map
// of trees rather than one tree: it holds the row to declaring the member, and the trees inside
// it are raw JSON the emitter describes no further.
func requireMemberInAnswerSchema(t *testing.T, document map[string]any, method, pattern, treePath string, tree bool) {
	t.Helper()
	if tree {
		requireTreeInAnswerSchema(t, document, pattern, treePath)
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

// requireRegistryHoldsEveryTreeField fails for each field of a route's response type that carries
// a `_tree` or `_trees` sibling and stands in no entry of the registry, so a stored text that has
// a tree on one route cannot be missing from it.
func requireRegistryHoldsEveryTreeField(t *testing.T, index map[reflect.Type]map[string]storedTextField) {
	t.Helper()
	pairs := map[string]bool{}
	for _, route := range (&server{}).routes() {
		shape := route.shape()
		bodies := []any{shape.Response}
		for _, answer := range shape.Also {
			bodies = append(bodies, answer.Body)
		}
		for _, body := range bodies {
			if body != nil {
				walkTreeSiblings(reflect.TypeOf(body), index, map[reflect.Type]bool{}, pairs)
			}
		}
	}
	missing := make([]string, 0, len(pairs))
	for pair, registered := range pairs {
		if !registered {
			missing = append(missing, pair)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("these fields carry a tree on a route's response type and stand in no entry of the registry:\n\t%s",
			strings.Join(missing, "\n\t"))
	}
}

// treesWithNoTextBeside names each tree field of an answer whose text the answer carries
// nowhere, with the reason, so the registry's own check passes it: it stands in no entry because
// there is no member of the answer to read a text from and compare its tree with.
var treesWithNoTextBeside = map[string]string{
	"model.ReferenceTarget.TextTree": "it is the tree of the block's whole text, and the member beside it, name, is the block's stored excerpt alone",
}

// walkTreeSiblings records, for each field of row whose JSON name ends in `_tree` or `_trees`,
// whether the text it stands beside is in the registry. A tree whose text no type of the walk
// declares is recorded as missing under its own name, since nothing names the text it is of.
func walkTreeSiblings(row reflect.Type, index map[reflect.Type]map[string]storedTextField, walked map[reflect.Type]bool, pairs map[string]bool) {
	for row.Kind() == reflect.Pointer || row.Kind() == reflect.Slice || row.Kind() == reflect.Array || row.Kind() == reflect.Map {
		row = row.Elem()
	}
	if row.Kind() != reflect.Struct || walked[row] {
		return
	}
	walked[row] = true
	for position := range row.NumField() {
		field := row.Field(position)
		name, encoded := jsonName(field)
		if !encoded {
			continue
		}
		walkTreeSiblings(field.Type, index, walked, pairs)
		text, carries := strings.CutSuffix(name, "_tree")
		if !carries {
			if text, carries = strings.CutSuffix(name, "_trees"); !carries {
				continue
			}
		}
		if owner, held := declaringField(row, text); held {
			pairs[owner.row.String()+"."+owner.field+", the text "+row.String()+"."+field.Name+" stands beside"] = registered(index, owner)
			continue
		}
		if owner, held := treeOneLevelUp(row, text); held {
			pairs[owner.row.String()+"."+owner.field+", the text "+row.String()+"."+field.Name+" stands one level above"] = registered(index, owner)
			continue
		}
		at := row.String() + "." + field.Name
		if reason, excluded := treesWithNoTextBeside[at]; excluded {
			pairs[at+", whose text the answer carries nowhere ("+reason+")"] = true
			continue
		}
		pairs[at+", the trees of the texts "+row.String()+" holds in one member"] = holdsKeyedTrees(index, row)
	}
}

// fieldOwner is a struct and the Go field of it that one JSON member names.
type fieldOwner struct {
	row   reflect.Type
	field string
}

// declaringField is the struct and Go field one JSON member of row names, following the structs
// row embeds, and false where no field of row writes that member.
func declaringField(row reflect.Type, member string) (fieldOwner, bool) {
	for position := range row.NumField() {
		field := row.Field(position)
		name, encoded := jsonName(field)
		if !encoded {
			continue
		}
		if field.Anonymous && field.Tag.Get("json") == "" {
			embedded := field.Type
			for embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() != reflect.Struct {
				continue
			}
			if owner, held := declaringField(embedded, member); held {
				return owner, true
			}
			continue
		}
		if name == member {
			return fieldOwner{row: row, field: field.Name}, true
		}
	}
	return fieldOwner{}, false
}

// registered reports whether the registry holds the field owner names.
func registered(index map[reflect.Type]map[string]storedTextField, owner fieldOwner) bool {
	_, held := index[owner.row][owner.field]
	return held
}

// treeOneLevelUp is the struct and field one `<member>_<field>_tree` names: the text the tree
// stands one level above, as the reason an issue's components give stands inside its components
// and its tree beside the issue (treeUpSibling).
func treeOneLevelUp(row reflect.Type, text string) (fieldOwner, bool) {
	above, member, named := strings.Cut(text, "_")
	if !named {
		return fieldOwner{}, false
	}
	holder, held := declaringField(row, above)
	if !held {
		return fieldOwner{}, false
	}
	inside, _ := holder.row.FieldByName(holder.field)
	within := inside.Type
	for within.Kind() == reflect.Pointer || within.Kind() == reflect.Slice || within.Kind() == reflect.Array {
		within = within.Elem()
	}
	if within.Kind() != reflect.Struct {
		return fieldOwner{}, false
	}
	return declaringField(within, member)
}

// holdsKeyedTrees reports whether the registry holds an entry on row whose trees stand in one
// keyed member of the answer rather than beside each text: a handoff's body, whose trees are
// keyed by each drawn string's pointer into it.
func holdsKeyedTrees(index map[reflect.Type]map[string]storedTextField, row reflect.Type) bool {
	for _, entry := range index[row] {
		if entry.form == treeHandoffFields || entry.form == treeEventEnvelope {
			return true
		}
	}
	for position := range row.NumField() {
		field := row.Field(position)
		if !field.Anonymous || field.Tag.Get("json") != "" {
			continue
		}
		embedded := field.Type
		for embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		if embedded.Kind() == reflect.Struct && holdsKeyedTrees(index, embedded) {
			return true
		}
	}
	return false
}

// --- the seed ----------------------------------------------------------------------------

// newStoredTextWorld is the read drive's seeded world (newDriveWorld's rig and seed) with the
// records this walk needs beside it: the drive's seed writes an issue with its spec, documents in
// two versions, comments with a reply and a correction, messages with a correction, asks, a
// broadcast, a handoff, a priority, references and check results, and seedStoredTexts adds the
// texts no row of that seed holds.
func newStoredTextWorld(t *testing.T) *driveWorld {
	t.Helper()
	world := newDriveRig(t)
	world.seed(t)
	world.seedStoredTexts(t)
	awaitSettledDocuments(t, world.raw)
	return world
}

// storedTextReadings counts the readings this walk has made over every world of the package, so
// a read served over POST carries an idempotency key of its own on each of them and is answered
// afresh rather than handed the recorded answer of the reading before it.
var storedTextReadings atomic.Int64

// cut is the database's own present time, the cut each route that answers at a cut is read at:
// after every write of the seed, and never later than the database's now(), which such a route
// refuses.
func (w *driveWorld) cut(t *testing.T) string {
	t.Helper()
	var now string
	if err := w.raw.Pool.QueryRow(t.Context(), `select to_char(now() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&now); err != nil {
		t.Fatalf("read the database's present time, the cut this walk reads at: %v", err)
	}
	return now
}

// seedStoredTexts writes the stored texts the read drive's own seed does not hold: the reasons a
// review and an approval give, an ask with two options answered with a text, an ask declined with
// a reason, the reason an issue's components give for touching none, a priority description
// edited once, a handoff body holding strings and a proof list, and a check result with an
// observed text. Each write names its answer, so a seed that no longer writes what it wrote fails
// here rather than leaving a path with no text.
func (w *driveWorld) seedStoredTexts(t *testing.T) {
	t.Helper()
	issue, notes := w.values["issue"], w.values["notes"]
	write := func(what, method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, w.rig.handler, method, target, body, "alice")
		if response.Code != want {
			t.Errorf("seed %s (%s %s): status=%d body=%s, want %d", what, method, target, response.Code, cutBody(response.Body.String()), want)
		}
		return response
	}

	// A document review that asks for changes, with its reason, and the approval that follows it
	// with a reason of its own.
	write("a review asking for changes, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "The **rollback** step is missing."}, http.StatusCreated)
	write("the approval that follows it, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "approved", "reason": "The rollback step is *written* now."}, http.StatusCreated)

	// The anchored ask, reworded to carry two options with descriptions - which records the texts
	// the edit replaced - and answered with a text and a chosen label.
	ask := w.values["ask"]
	write("the ask reworded to carry two options", http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
		"question": "Is the **cut** in the right place?",
		"options": []map[string]string{
			{"label": "Yes, `keep it`", "description": "The cut stands where the *plan* put it."},
			{"label": "No, move it", "description": "The cut moves to the **next** block."},
		},
	}, http.StatusOK)
	answered := decodeBody[askRead](t, write("the ask read before it is answered", http.MethodGet, "/api/v1/asks/"+ask, nil, http.StatusOK))
	write("the answer with its text and its chosen label", http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Yes, `keep it`"}, "text": "Keeping it **here**.", "expected_edited_at": answered.Ask.EditedAt,
	}, http.StatusOK)

	// An open ask with two options carrying descriptions, which the inbox and the ask lists read,
	// and an ask declined with a reason.
	described := decodeBody[model.Ask](t, write("an open ask with two described options", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which **reading** does the page draw?",
			"options": []map[string]string{
				{"label": "The stored one", "description": "The tree the *write* stored."},
				{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
			},
		}, http.StatusCreated))
	declined := decodeBody[model.Ask](t, write("an ask to decline", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **stop** here?"}, http.StatusCreated))
	write("the decline with its reason", http.MethodPost, "/api/v1/asks/"+declined.ID+"/decline",
		map[string]any{"reason": "The drive **goes on**; nobody need answer."}, http.StatusOK)

	// The reason the issue's components give for touching none.
	write("the reason the issue's components give", http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"components": map[string]any{"mode": "none", "reason": "It touches no **component**: it changes a read alone."}}, http.StatusOK)

	// The priority's description, edited once, so its history holds an act stating one.
	write("the priority's description, edited once", http.MethodPatch, "/api/v1/priorities/"+w.values["priority"],
		map[string]any{"description": "Every read row is driven, and each **tree** read."}, http.StatusOK)

	// A handoff whose body holds strings and a proof list, the latest of its phase.
	w.asSession(t, driveSession, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/"+w.values["phase"],
		map[string]any{"body": `{"summary":"Shipped the **parser**.","proof":["` + "`go test ./...`" + ` passes.","The *second* proof."]}`},
		http.StatusCreated)

	// A check result carrying an observed text.
	if recorded := recordResult(t, w.rig.handler, issue, resultBody("k1", "pass", headCommit,
		map[string]any{"observed": "The server **recorded** the result."})); recorded.Code != http.StatusCreated {
		t.Errorf("seed a check result with an observed text: status=%d body=%s", recorded.Code, cutBody(recorded.Body.String()))
	}

	// A project document of the project the related reads name, so a related read answers a
	// snippet of a stored text.
	write("a comment whose head a reference excerpts", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "The guide names the **open ask** the issue page lists."}, http.StatusCreated)

	// A reply to the comment the drive's reads name, answering the one block that comment holds,
	// so every read that carries a reply answers a body and the text of the block it names.
	write("a reply answering the remark's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering the remark's **block**.", "reply_to": w.values["comment"], "reply_to_block": "b1",
	}, http.StatusCreated)
	// The same for the message the drive's reads name.
	write("a reply answering the message's block", http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
		"body": "Answering the message's **block**.", "in_reply_to": w.values["message"], "in_reply_to_block": "b1",
	}, http.StatusCreated)

	// The document's own asks, which the document ask reads answer: one with two described
	// options, answered with a text and a chosen label, and one declined with a reason.
	guideAsk := decodeBody[model.Ask](t, write("an ask on the guide with two described options", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/asks", map[string]any{
			"question": "Does the **guide** say how the drive runs?",
			"options": []map[string]string{
				{"label": "Yes, `it does`", "description": "The guide's *first* section says so."},
				{"label": "No, it does not", "description": "The **second** section is missing."},
			},
		}, http.StatusCreated))
	write("the answer the guide's ask carries", http.MethodPost, "/api/v1/asks/"+guideAsk.ID+"/answer", map[string]any{
		"selected": []string{"Yes, `it does`"}, "text": "It says so **plainly**.", "expected_edited_at": nil,
	}, http.StatusOK)
	guideDeclined := decodeBody[model.Ask](t, write("an ask on the guide to decline", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/asks",
		map[string]any{"question": "Shall the **guide** be split?"}, http.StatusCreated))
	write("the decline of the guide's ask, with its reason", http.MethodPost, "/api/v1/asks/"+guideDeclined.ID+"/decline",
		map[string]any{"reason": "The guide stands as **one** document."}, http.StatusOK)

	// A comment written in the anchored ask's thread, which every read of that ask's thread
	// answers, and a reply of it that answers the comment's block.
	inThread := decodeBody[model.Comment](t, write("a comment in the ask's thread", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A reply in the **ask's** thread.", "ask_id": ask}, http.StatusCreated))
	write("a reply answering that comment's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering it.", "reply_to": inThread.ID, "reply_to_block": "b1",
	}, http.StatusCreated)

	// The open ask reworded over its described options, so the content that edit replaced holds a
	// question and options with their descriptions, which every read of that ask's history shows.
	// It is the open one: an ask that has been answered is no longer open and is not edited.
	write("the open ask reworded over its described options", http.MethodPatch, "/api/v1/asks/"+described.ID, map[string]any{
		"question": "Which **reading** does the page draw first?",
		"options": []map[string]string{
			{"label": "The stored one", "description": "The tree the *write* stored, read back."},
			{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
		},
	}, http.StatusOK)

	// An ask resolved with a reason, which every read that answers a resolution shows.
	resolved := decodeBody[model.Ask](t, write("an ask to resolve", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **count** the rows twice?"}, http.StatusCreated))
	write("the resolution with its reason", http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The count stands in the **plan** already."}, http.StatusOK)

	// The person the reads are sent as answers an ask of her own with words, and writes in its
	// thread, which her answer history reads.
	hers := decodeBody[model.Ask](t, write("an ask the person answers with words", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which **row** does the page draw first?"}, http.StatusCreated))
	w.as(t, drivePerson, http.MethodPost, "/api/v1/asks/"+hers.ID+"/answer",
		map[string]any{"text": "The **first** row of the page.", "expected_edited_at": nil}, http.StatusOK)
	w.as(t, drivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Her **note** in the ask's thread.", "ask_id": hers.ID}, http.StatusCreated)

	// The guide's approval, with the reason its review gave, which every read of that document
	// and the references reads answer.
	write("the guide's approval, with its reason", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/reviews",
		map[string]any{"state": "approved", "reason": "The guide reads **well** enough."}, http.StatusCreated)
}
