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
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	// index: the labels an answer chose (displaymodel.AskAnswerWithTree.SelectedTrees).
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
// that holds it, where that text's tree stands, the display mode that text is read in, and the
// reads that answer it. only, where it is set, is the condition under which the field holds a
// stored text at all.
type storedTextField struct {
	row   any
	field string
	form  treeForm
	mode  textMode
	reads string
	only  func(holder map[string]any) bool
}

// textMode is the display mode the text at one place of an answer is read in, read off that
// answer: the object that holds the text and the object that holds that one, as eachPlace hands
// them over. An entry with none names a text read in the latest mode, which is every stored text
// but a comment's, a message's, a broadcast's or a reply's body and the cuts and pieces of one
// (texttrees.ModeOfKind).
type textMode func(above, holder map[string]any) pmdoc.DisplayMode

// bodyMode is the mode of a body and of a block of one: the body mode, which draws the
// `<!-- legion: … -->` footer an agent appends as nothing where the latest mode keeps it
// (pmdoc.DisplayBody, displayTreeReader.body).
func bodyMode(_, _ map[string]any) pmdoc.DisplayMode { return pmdoc.DisplayBody }

// kindMode is the mode of a cut of the text of the item the row itself names: the mode of that
// row's own kind (texttrees.ModeOfKind), as a person's node row, a backlink, a search hit and a
// related item each name theirs.
func kindMode(_, holder map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(memberString(holder, "kind"))
}

// replyBlockMode is the mode of the excerpt of the block a reply answers: the mode of the item
// holding that block, read off the block's node id (replyBlockOwner, newReplyBlockRead).
func replyBlockMode(_, holder map[string]any) pmdoc.DisplayMode {
	return texttrees.ModeOfKind(string(replyBlockOwner(memberString(holder, "node"))))
}

// replyRowMode and replyLineMode are the modes of the subject of one row of the caller's replies
// read and of the first line of the reply under it. The subject is the first line of the thread's
// root, read in the mode of the row's own kind, an Agent row's texts being an agent's comments
// (readMyReplies). The reply is the ask's own answer, read in the latest mode as every ask's text
// is, or a post of the thread, whose line is a cut of a body - a message under a message row and
// a comment under every other, an ask's thread holding comments and an Agent row's reply being an
// agent's comment - and the reply says which it is (displaymodel.MyReplyReply.Kind). The line stands
// inside the reply, so its row is the object above it.
func replyRowMode(_, holder map[string]any) pmdoc.DisplayMode { return rowKindMode(holder) }

func replyLineMode(above, holder map[string]any) pmdoc.DisplayMode {
	if memberString(holder, "kind") == "answer" {
		return pmdoc.DisplayLatest
	}
	if memberString(above, "kind") == "message" {
		return texttrees.ModeOfKind("message")
	}
	return texttrees.ModeOfKind("comment")
}

// rowKindMode is the mode readMyReplies reads one row's texts in: the mode of its kind, with an
// Agent row's kind read as the comment kind its texts are.
func rowKindMode(row map[string]any) pmdoc.DisplayMode {
	kind := memberString(row, "kind")
	if kind == myReplyKindAgent {
		kind = "comment"
	}
	return texttrees.ModeOfKind(kind)
}

// ownNodeMode, pinnedNodeMode, edgeExcerptMode and rowNodeMode are the modes of the four texts a
// read of the reference graph draws for one node: the node's own text, the text its pin recorded,
// the excerpt of the edge that names it and the name an issue's references row gives it. A pin
// stands inside its node and an excerpt inside its edge, so each reads the node from the object
// above it, and a references row carries its node in a member of its own.
func ownNodeMode(_, holder map[string]any) pmdoc.DisplayMode { return nodeMode(holder) }

func pinnedNodeMode(above, _ map[string]any) pmdoc.DisplayMode { return nodeMode(above) }

func edgeExcerptMode(above, _ map[string]any) pmdoc.DisplayMode {
	return nodeMode(memberObject(above, "node"))
}

func rowNodeMode(_, holder map[string]any) pmdoc.DisplayMode {
	return nodeMode(memberObject(holder, "node"))
}

// nodeMode is the mode the texts of one reference-graph node are read in: the mode of the node's
// kind, and for a block the mode of the node holding it, its parent (graphTextMode).
func nodeMode(node map[string]any) pmdoc.DisplayMode {
	kind := memberString(node, "kind")
	if kind == "block" {
		if parent := memberObject(node, "parent"); parent != nil {
			kind = memberString(parent, "kind")
		}
	}
	return texttrees.ModeOfKind(kind)
}

// memberString and memberObject are the string and the object one member of a decoded answer
// holds, and the zero of each where it holds neither.
func memberString(holder map[string]any, member string) string {
	text, _ := holder[member].(string)
	return text
}

func memberObject(holder map[string]any, member string) map[string]any {
	object, _ := holder[member].(map[string]any)
	return object
}

// descriptionAct is the act of a priority's history that states a description, the one act whose
// value is a stored text: every other act states a title, an owner, a rank, a state, a visibility
// or an issue, none of which any writer stores a tree of.
func descriptionAct(holder map[string]any) bool {
	field, _ := holder["field"].(string)
	return field == "description"
}

// nameTreeTarget is a reference target that names a node of the node-model kinds and is not gone,
// the one member whose name the read gives a tree (nameTreeKinds, referenceTargetNameTrees): every
// other member's name is cut from a text no tree is read of.
func nameTreeTarget(holder map[string]any) bool {
	gone, _ := holder["gone"].(bool)
	return !gone && slices.Contains(nameTreeKinds, memberString(holder, "kind"))
}

// storedTextRegistry is every stored text an answer of this API can carry, with the two entries
// the registry's own check adds
// (TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader, its last step): the name
// of a reference row, on the row the issue references read answers (model.ReferenceLink.Name) and
// on /api/v1's own shaped row (referenceLinkRead.Name), each of which already carries a `_tree`
// sibling on a route's response type. The one tree field that check meets with no text beside it,
// displaymodel.ReferenceTarget.TextTree, stands in treesWithNoTextBeside instead.
var storedTextRegistry = []storedTextField{
	// A comment's body and a reply's, and the bodies a correction kept, each read in the body
	// mode its writer stored (storeBodyDisplayTrees).
	{model.Comment{}, "Body", treeSibling, bodyMode, "the comment lists and threads, one comment, the inbox, the event logs", nil},
	{postHistoryEntry{}, "Body", treeSibling, bodyMode, "a comment's and a message's history and corrections entries", nil},
	{displaymodel.MyAnswerReply{}, "Body", treeSibling, bodyMode, "the reply of a row of the caller's answer history", nil},
	// A message's body.
	{model.Message{}, "Body", treeSibling, bodyMode, "the message lists and threads, one message, the agent's messages, the event logs", nil},
	// An item block's text, which is a block of a comment's or a message's body, and the text of
	// the block a reply answers, which is a cut of the item holding it.
	{displaymodel.ItemBlock{}, "Text", treeSibling, bodyMode, "the comment and message block reads, and include=blocks of /api/v2's reads of one", nil},
	{model.ReplyBlock{}, "Text", treeSibling, replyBlockMode, "the block a reply answers, on every read that carries a reply", nil},
	// A broadcast's body.
	{broadcast{}, "Body", treeSibling, bodyMode, "the broadcast list and one broadcast", nil},
	// An ask: its question, each option, the answer and the labels it chose, the resolution's
	// reason and the texts an edit replaced. None is a body, so each is read in the latest mode.
	{model.Ask{}, "Question", treeSibling, nil, "every ask read", nil},
	{model.AskOption{}, "Label", treeSibling, nil, "every ask read", nil},
	{model.AskOption{}, "Description", treeSibling, nil, "every ask read", nil},
	{model.AskAnswer{}, "Text", treeSibling, nil, "every read that answers an ask's answer", nil},
	{model.AskAnswer{}, "Selected", treeSiblingList, nil, "every read that answers an ask's answer", nil},
	{model.AskResolution{}, "Reason", treeSibling, nil, "every read that answers an ask's resolution", nil},
	{model.AskEditPrevious{}, "Question", treeSibling, nil, "an ask's recorded rewordings", nil},
	{rewriteWordingRead{}, "Body", treeSibling, nil, "an ask rewrite's original question", nil},
	{openAsk{}, "Question", treeSibling, nil, "GET /api/v1/asks/open", nil},
	{displaymodel.MyAnswerItem{}, "Question", treeSibling, nil, "the caller's answer history, the row of /api/v2 and the item /api/v1's row embeds", nil},
	// An item of a session's answers is an ask's answer, a comment's body, a message's body or a
	// decline, so its text is read in the mode of the item's own kind.
	{displaymodel.SessionAnswerWithTrees{}, "Text", treeSibling, kindMode, "the session answers reads", nil},
	{displaymodel.SessionAnswerWithTrees{}, "Selected", treeSiblingList, nil, "the session answers reads", nil},
	{model.SessionAnswerAsk{}, "Question", treeSibling, nil, "the session answers reads", nil},
	{model.TextAsk{}, "Answer", treeSibling, nil, "the text reads' asks", nil},
	{model.TextAsk{}, "Selected", treeSiblingList, nil, "the text reads' asks", nil},
	// A document: a version's markdown, and the reasons a review and an approval give.
	{artifactText{}, "Markdown", treeSibling, nil, "the document text reads", nil},
	{artifactVersionText{}, "Markdown", treeSibling, nil, "the version reads", nil},
	{artifactV2{}, "Markdown", treeSibling, nil, "include=text of /api/v2's document reads", nil},
	{model.ArtifactApproval{}, "Reason", treeSibling, nil, "every document read", nil},
	{model.ArtifactReview{}, "Reason", treeSibling, nil, "the reviews reads", nil},
	// A handoff's body strings.
	{model.Handoff{}, "Body", treeHandoffFields, nil, "one handoff and the latest of a phase", nil},
	{handoffBody{}, "Body", treeHandoffFields, nil, "the bodies of an issue's handoffs", nil},
	{handoffV2{}, "Body", treeHandoffFields, nil, "include=body of GET /api/v2/issues/{key}/handoffs", nil},
	// The reason an issue's components give for touching none.
	{model.IssueComponents{}, "Reason", treeUpSibling, nil, "the issue reads and the issue lists", nil},
	// A priority's description, and the description an act of its history states.
	{displaymodel.Priority{}, "Description", treeSibling, nil, "the priority lists", nil},
	{displaymodel.PriorityAct{}, "Value", treeSibling, nil, "the priority history and acts", descriptionAct},
	// The architecture model, the coverage, the decisions and the check results.
	{model.ArchitectureTreeComponent{}, "Prose", treeSibling, nil, "the architecture reads", nil},
	{model.ArchitectureTreeNone{}, "Reason", treeSibling, nil, "the architecture reads", nil},
	{displaymodel.RequirementCoverage{}, "Text", treeSibling, nil, "the coverage reads", nil},
	{displaymodel.Decision{}, "Text", treeSibling, nil, "the decisions reads", nil},
	{decisionEntry{}, "Text", treeSibling, nil, "the decisions read", nil},
	{decisionEntry{}, "Answer", treeSibling, nil, "the decisions read", nil},
	{displaymodel.CheckBlock{}, "Text", treeSibling, nil, "the results reads", nil},
	{displaymodel.CheckResult{}, "Observed", treeSibling, nil, "the results reads", nil},
	// The reference graph: a node's text, the text a reference pinned, an edge's excerpt and a
	// backlink's, each read in the mode of the node it is the text of or was cut from.
	{model.GraphNode{}, "Text", treeSibling, ownNodeMode, "the references reads", nil},
	{model.BlockPin{}, "Text", treeSibling, pinnedNodeMode, "the references reads", nil},
	{model.GraphExcerpt{}, "Text", treeSibling, edgeExcerptMode, "the references reads", nil},
	{model.ReferencedBy{}, "Excerpt", treeSibling, kindMode, "the artifact references reads", nil},
	{artifactReferenceV2{}, "Excerpt", treeSibling, kindMode, "GET /api/v2/artifacts/{id}/references", nil},
	// The two the registry's own check adds: a reference row's name already carries a `_tree`
	// sibling, on the row of the issue references read (model.ReferenceLink, which /api/v2's row
	// embeds) and on /api/v1's own shaped row, which declares the row's members itself.
	{model.ReferenceLink{}, "Name", treeSibling, rowNodeMode, "the issue references reads", nil},
	{referenceLinkRead{}, "Name", treeSibling, rowNodeMode, "GET /api/v1/issues/{key}/references", nil},
	// A reply row's subject and the first line of the reply under it.
	{displaymodel.MyReplyRow{}, "Subject", treeSibling, replyRowMode, "the caller's replies read", nil},
	{displaymodel.MyReplyReply{}, "FirstLine", treeSibling, replyLineMode, "the caller's replies read", nil},
	// A person's node title: the first line of a stored body.
	{personNode{}, "Title", treeSibling, kindMode, "GET /api/v1/people/{login}/nodes and GET /api/v2/nodes", nil},
	// A search hit's snippet and a related read's.
	{displaymodel.SearchResult{}, "Snippet", treeSibling, kindMode, "the search reads", nil},
	{displaymodel.WriteSuggestion{}, "Snippet", treeSibling, kindMode, "the related reads", nil},
	// The node-model kinds, each text read in the latest mode: a constraint's five texts, a going
	// run's words, a lens's verdict, its findings' texts, its kind's words and its risks' three
	// texts, the same texts on the answers of their writes and of a pre-mortem's conversion, and a
	// lens kind's words and its sources' standard and reference. A reference target's name is read
	// in the mode of its member's kind, and only where it names a node of those kinds
	// (nameTreeTarget).
	{constraintRead{}, "Standard", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "Reference", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "Measurement", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "Value", treeSibling, nil, "the constraints read and its write", nil},
	{constraintRead{}, "TakenWhere", treeSibling, nil, "the constraints read and its write", nil},
	{goingRequest{}, "Words", treeSibling, nil, "the going requests' writes", nil},
	{lensRead{}, "Verdict", treeSibling, nil, "GET /api/v1/lenses", nil},
	{lensFindingRead{}, "Text", treeSibling, nil, "GET /api/v1/lenses", nil},
	{lensReadKind{}, "Words", treeSibling, nil, "GET /api/v1/lenses", nil},
	{riskTexts{}, "Heading", treeSibling, nil, "GET /api/v1/lenses, the risk write and the pre-mortem conversion", nil},
	{riskTexts{}, "EarlyWarning", treeSibling, nil, "GET /api/v1/lenses, the risk write and the pre-mortem conversion", nil},
	{riskTexts{}, "Prevention", treeSibling, nil, "GET /api/v1/lenses, the risk write and the pre-mortem conversion", nil},
	{lensInvoked{}, "Verdict", treeSibling, nil, "the lens write", nil},
	{lensFinding{}, "Text", treeSibling, nil, "the lens and finding writes", nil},
	{PremortemLens{}, "Verdict", treeSibling, nil, "the pre-mortem conversion", nil},
	{lensKindRead{}, "Words", treeSibling, nil, "the block schema reads", nil},
	{lensKindSourceRead{}, "Standard", treeSibling, nil, "the block schema reads", nil},
	{lensKindSourceRead{}, "Reference", treeSibling, nil, "the block schema reads", nil},
	{displaymodel.ReferenceTarget{}, "Name", treeSibling, kindMode, "the reference targets reads", nameTreeTarget},
	// An event envelope carries trees keyed by payload field; the test reads the seeded event
	// types' fields independently of the event tree writer.
	{model.Event{}, "Payload", treeEventEnvelope, nil, "the event logs", nil},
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
// seeded records and the query the route requires, the more targets of the same route it reads
// beside it, and the body of a read served over POST.
type storedTextRead struct {
	// target is the read's own target, and "" the read drive's for that route.
	target string
	// also are more targets of the same route, each read in every variant as target is: one
	// record cannot always hold every text a route answers - an ask is answered or resolved and
	// never both (ask_transitions.go, transitionAskTx, which refuses a resolution of an answered
	// ask), and a thread's root answers no reply_block - so such a route names the record of each.
	also []string
	body any
	// why says what this entry answers that the read drive's own target does not.
	why string
}

// The two reads this API serves over POST, which answer stored text as a GET does.
const (
	relatedRead         = "POST /api/v1/projects/{key}/related"
	relatedSearchesRead = "POST /api/v2/projects/{key}/related-searches"
)

// relatedAsked is the title and text every related read of this walk asks about. The check's
// three places, one to an owner, hold the two questions seedRelatedQuestions writes, each an ask
// item that carries its state and no text, and the drive issue ("The drive reads every row"),
// whose snippet, which matches "row", is the one related.[].snippet each related read answers.
var relatedAsked = map[string]any{
	"title": "The ledger and the rows of its page",
	"text":  "Which ledger posts each row, and which ledger does the page draw its rows from?",
}

// storedTextReads is the target of each read this test sends that the read drive does not drive,
// and of each read whose drive answers no stored text.
var storedTextReads = map[string]storedTextRead{
	relatedRead: {
		target: "/api/v1/projects/$project/related",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
	relatedSearchesRead: {
		target: "/api/v2/projects/$project/related-searches",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
	// The drive asks the related check of a project holding no work, which answers no item; this
	// walk asks it of the project the seed writes, so the check has items to offer.
	"GET /api/v1/projects/{key}/related": {
		target: "/api/v1/projects/$project/related?title=The+ledger+and+the+rows+of+its+page" +
			"&text=Which+ledger+posts+each+row%2C+and+which+ledger+does+the+page+draw+its+rows+from%3F",
		why: "the drive reads the related check of a project with no work at all, which offers no item",
	},
	// A read of one post answers the block its post replies to, and the drive names a thread's
	// root, which replies to none; the reply beside it is the post that names a block. The two
	// reads of a message by its id alone are not here: each answers the thread's root whatever
	// message its path names (readableThreadAs), so no target of them answers a reply.
	"GET /api/v1/comments/{id}": {also: []string{"/api/v1/comments/$blockReply", "/api/v1/comments/$pieceReply"},
		why: "the drive names a thread root, which answers no reply_block"},
	"GET /api/v2/comments/{id}": {also: []string{
		"/api/v2/comments/$blockReply?include=blocks", "/api/v2/comments/$footerComment?include=blocks",
		"/api/v2/comments/$pieceComment?include=blocks", "/api/v2/comments/$pieceReply",
	}, why: "the drive names a thread root, which answers no reply_block, and a comment that carries no footer"},
	"GET /api/v1/issues/{key}/messages/{id}": {also: []string{"/api/v1/issues/$issue/messages/$blockReplyMessage"},
		why: "the drive names a thread root, which answers no reply_block"},
	// A read of one conversation by its root answers it by a statement of its own
	// (agentConversationOfRoot), and the drive reads the window, which names no root.
	"GET /api/v1/agents/{session_id}/messages": {also: []string{"/api/v1/agents/$session/messages?root=$message"},
		why: "the drive reads the window, and a read by root answers its one conversation by a statement of its own"},
	// The blocks and the kept bodies of the comment whose body ends with an agent's footer
	// (agentFooter), which a body draws as nothing and a document keeps: the drive names a
	// comment holding none, whose every block and kept body reads the same in either mode. The
	// blocks of the comment whose second block starts with a U+FEFF, too, which a piece reads as
	// text (pieceFields).
	"GET /api/v1/comments/{id}/blocks": {also: []string{"/api/v1/comments/$footerComment/blocks", "/api/v1/comments/$pieceComment/blocks"},
		why: "the drive names a comment whose body holds no HTML and no U+FEFF, which reads alike in both modes and as a whole text or a piece"},
	"GET /api/v1/comments/{id}/history": {also: []string{"/api/v1/comments/$footerComment/history"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
	"GET /api/v2/comments/{id}/corrections": {also: []string{"/api/v2/comments/$footerComment/corrections"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
	// An ask is answered or resolved and never both, so the read of one ask reads each.
	"GET /api/v1/asks/{id}": {also: []string{"/api/v1/asks/$resolvedAsk"}, why: "the drive names an answered ask, which carries no resolution"},
	"GET /api/v2/asks/{id}": {also: []string{"/api/v2/asks/$resolvedAsk?include=thread"}, why: "the drive names an answered ask, which carries no resolution"},
	// The backlinks of the spec, which carry an excerpt of the item citing it: the drive reads
	// the other direction, the items the document cites, whose rows carry none.
	"GET /api/v2/artifacts/{id}/references": {also: []string{"/api/v2/artifacts/$spec/references"},
		why: "the drive reads direction=out, whose rows are cited items and carry no excerpt"},
	// The drive names the spec's requirement block, which is no ask; the notes' ask block is
	// answered with a text and a chosen label (seedStoredTexts).
	"GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness": {also: []string{fmt.Sprintf(
		"/api/v2/artifacts/$notes/blocks/notes-ask/readiness?schema_version=%d&schema_creatable=%d", pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())},
		why: "the drive names a block that is no ask, whose answer holds no ask"},
	// A listing of one priority's issues, advances=<id> with no other filter, is answered by a
	// statement and a read of its own (readPriorityPage) once priority_members is filled, which
	// newStoredTextWorld's fills are, and the drive reads the listing of a project. The v1 target
	// names the priority alone: read as it asks, it is the listing of that priority's issues, and
	// its limit variant (shapeVariants) is the page. GET /api/v2/issues answers a page whatever its
	// query, so its one target is that priority's page of 50.
	"GET /api/v1/issues": {also: []string{"/api/v1/issues?advances=$priority"},
		why: "the drive reads the listing of a project, and a listing of one priority's issues is answered by a read of its own"},
	"GET /api/v2/issues": {also: []string{"/api/v2/issues?advances=$priority&limit=50"},
		why: "the drive reads the listing of a project, and a page of one priority's issues is answered by a read of its own"},
	// The lenses the seed writes stand on the spec, and the drive reads the lenses on the issue,
	// which holds none. The read answers a lens whole only where on names the lens itself, so
	// each of the two is read too: the trade-off with its finding and the pre-mortem with its risk.
	"GET /api/v1/lenses": {also: []string{"/api/v1/lenses?on=$specRef", "/api/v1/lenses?on=$lensRef", "/api/v1/lenses?on=$premortemRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	// The v2 read answers what the v1 read answers, and its chain=<lens address> reads the whole
	// chain the trade-off stands in.
	"GET /api/v2/lenses": {also: []string{"/api/v2/lenses?on=$specRef", "/api/v2/lenses?on=$lensRef", "/api/v2/lenses?on=$premortemRef", "/api/v2/lenses?chain=$lensRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	// A reference target's name carries a tree only where it names a node of the node-model kinds
	// (nameTreeKinds), and the drive names an issue and a document.
	"GET /api/v1/reference-targets": {also: []string{"/api/v1/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
	"GET /api/v2/reference-targets": {also: []string{"/api/v2/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
}

// routeNamed is the route of the table that name spells ("<METHOD> <pattern>", as this file keys
// its tables), and false for a name the table mounts no route of.
func routeNamed(name string) (apiRoute, bool) {
	for _, route := range (&server{}).routes() {
		if route.Method+" "+route.Pattern == name {
			return route, true
		}
	}
	return apiRoute{}, false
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
// direction and the rest of the filters - but for the one key that changes the shape of an
// answer on one route alone (shapeVariants): `limit` on GET /api/v1/issues, whose answer is the
// bare list to a request naming neither limit nor offset and the page wrapper to one that names
// either (issue_page.go, and the route's own Also answer).
// A row this test never reads is a row of the same shape as the rows it reads, from the same
// handler. The one filter that hands its rows to a read of their own is `advances` naming one
// priority on GET /api/v1/issues and GET /api/v2/issues (readPriorityPage, once priority_members
// is filled), so a target of each route names that priority (storedTextReads), and the v1 route's
// limit variant reads the page.

// variantKeys are the query keys whose values change which fields an answer holds.
var variantKeys = []string{"include", "order", "thread", "blocks"}

// shapeVariants is, for one route, the reading of a query key that changes the shape of its
// answer rather than the rows the answer holds. `limit` is such a key on GET /api/v1/issues
// alone, where it asks for the page wrapper (displaymodel.IssueSummaryPage) in place of the bare list,
// and it narrows or pages the rows of every other route, which send it in no variant.
var shapeVariants = map[string][]readVariant{
	"GET /api/v1/issues": {{name: "limit=50", query: "limit=50"}},
}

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
	variants = append(variants, shapeVariants[route.Method+" "+route.Pattern]...)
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
		read := storedTextReads[name]
		if read.target == "" {
			drive, held := readRowDrives[name]
			if !held {
				t.Errorf("%s answers stored text at %d paths and no table gives it a target: add one to storedTextReads",
					name, len(paths))
				continue
			}
			read.target = drive.target
		}
		targets := make([]string, 0, 1+len(read.also))
		for _, at := range append([]string{read.target}, read.also...) {
			targets = append(targets, world.fill(t, at))
		}
		t.Run(name, func(t *testing.T) {
			reads += world.driveStoredText(t, route, targets, read.body, paths, documents[route.Version], cut)
		})
	}
	for _, name := range []string{relatedRead, relatedSearchesRead} {
		if !slices.ContainsFunc((&server{}).routes(), func(route apiRoute) bool {
			return route.Method+" "+route.Pattern == name
		}) {
			t.Errorf("the table mounts no %s, which this test reads as a read served over POST", name)
		}
	}
	for name, exempted := range noTextAtPath {
		route, found := routeNamed(name)
		if !found {
			t.Errorf("noTextAtPath names %s, which the table mounts no route of", name)
			continue
		}
		at := map[string]bool{}
		for _, path := range storedTextPathsOf(route, index) {
			at[path.at()] = true
		}
		for path := range exempted {
			if !at[path] {
				t.Errorf("noTextAtPath names %s at %s, where that route's answer shape holds no stored text", name, path)
			}
		}
	}
	t.Logf("walked %d routes that answer stored text, in %d readings", routes, reads)
}

// driveStoredText reads one route at each of its targets, in every variant of each, and holds each
// stored text of its answers to the rule. It answers how many readings it made, and a path holds
// where any target's answer held a text there.
func (w *driveWorld) driveStoredText(t *testing.T, route apiRoute, targets []string, body any, paths []storedTextPath, document map[string]any, cut string) int {
	t.Helper()
	name := route.Method + " " + route.Pattern
	for _, path := range paths {
		if path.noReadFills(name) {
			continue
		}
		t.Run("the document declares the tree of "+path.at(), func(t *testing.T) {
			requireTreeInRouteSchema(t, document, route.Method, route.Pattern, path.schemaPath(), path.entry.form != treeEventEnvelope)
		})
	}
	held := map[string]bool{}
	readings := 0
	for _, target := range targets {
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
				t.Logf("%s %s (%s) %s: %d stored texts", name, at, variant.name, path.at(), len(texts))
				for _, text := range texts {
					text.check(t, name+" ("+variant.name+")", path)
				}
				for _, bareText := range readStoredTexts(t, bare, path) {
					if bareText.tree != nil || len(bareText.trees) != 0 {
						t.Errorf("%s (%s) carries %s of %s without the header: %s %v",
							name, variant.name, path.treeMember(), path.at(), bareText.tree, bareText.trees)
					}
				}
			}
		}
	}
	for _, path := range paths {
		why, exempt := noTextAtPath[name][path.at()]
		switch {
		case held[path.at()] && exempt:
			t.Errorf("%s answers %s (%s) filled, and noTextAtPath exempts it (%s): take that entry off",
				name, path.at(), path.entry.reads, why)
		case held[path.at()], path.noReadFills(name):
		case exempt:
			t.Logf("%s answers %s (%s), which no record of the seed fills: %s", name, path.at(), path.entry.reads, why)
		default:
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

// storedTextPlace is one stored text an answer holds, with the tree the answer carries beside it
// and the display mode that text is read in (storedTextField.mode). piece is whether the text is
// a piece cut from inside a whole text (pieceFields).
type storedTextPlace struct {
	text  string
	tree  json.RawMessage
	mode  pmdoc.DisplayMode
	piece bool
	// trees, on a handoff's body and on an event, is every tree the answer carries for the texts
	// that body or that payload holds, keyed as the answer keys them, and want what those keys
	// and trees must be.
	trees, want map[string]json.RawMessage
	where       string
}

// textsNoReadFills is every registry field that no read of this API answers filled, and
// readsNeverFill every reason of noTextAtPath that says the route's own read never reads the text
// at that path. The walk asks neither that a record of the seed fills such a path nor that the
// document declares a tree beside it, since no answer holds such a text - and it asks nothing else
// less: wherever such a path does hold a text, the tree beside it is held to the same rule as
// every other (storedTextPlace.check), and a path noTextAtPath names that an answer fills fails
// on its own, so a read that starts filling one without its tree fails at once.
//
// The two fields are a graph node's text and the text its pin recorded. A node of an edge list,
// of a block link, of a decision's links or of an issue references row is resolved by
// refs.resolveNodes (refs/graph.go), which sets neither: the nodes it answers carry their kind,
// their address and their facts, and the text it reads of a node goes into the edge's excerpt
// instead (refs/graph.go, where edge.Excerpt is set from node.name), and refs.BlockLinks builds a
// link's two ends from the same map (refs/blocks.go). The one node that carries a text is the node
// a references read names, and only where that node is a block (api/references.go, where
// blockReferenceNode and itemBlockReferenceNode set node.Text from refs.CurrentBlockText and
// refs.CurrentItemBlockText); model.GraphNode's own doc comment states the rule - "Text and Pin
// are set only on the node a reference read names". Each read drive names an issue or a document
// at every such route, so no target of this walk reaches that one node either.
//
// The one reason is a document a references read cites (noTextOnACitedDocument): those reads
// build it from its artifact columns alone, with no approval and with no include, so neither its
// approval's reason, which every document read answers with its tree, nor its markdown and asks,
// which include=text reads, is a text of theirs.
var textsNoReadFills = map[reflect.Type][]string{
	reflect.TypeOf(model.GraphNode{}): {"Text"},
	reflect.TypeOf(model.BlockPin{}):  {"Text"},
}

var readsNeverFill = map[string]bool{noTextOnACitedDocument: true}

// noReadFills is whether no read of route answers path filled (textsNoReadFills, readsNeverFill).
func (path storedTextPath) noReadFills(route string) bool {
	return slices.Contains(textsNoReadFills[reflect.TypeOf(path.entry.row)], path.entry.field) ||
		readsNeverFill[noTextAtPath[route][path.at()]]
}

// The reasons a route fills a path with no record of this seed, each naming the code that shows
// it. They are shared because several routes answer one list under one rule.
const (
	// A conversation's artifacts are files and images; a markdown, an approval and an ask block
	// are a document's.
	noDocumentInAConversation = "an agent's conversation holds files and images alone " +
		"(agent_artifacts.go's agentOwnsFilesOnly, and artifacts.go: \"it holds no document\"), " +
		"and a markdown, an approval and an ask block are a document's"
	// A list whose rows are thread roots.
	noBlockAboveARoot = "the rows are thread roots, which reply to nothing, and a reply_block is the block the " +
		"post it replies to holds (hydrateThreadReplyBlocks, from in_reply_to_block)"
	// A list of open asks.
	noAnswerOnAnOpenAsk = "the rows are open asks, which have neither an answer nor a resolution " +
		"(asks.go's askOpenOf, and inbox.go's askThread: \"`answers` is empty on an Inbox row, which is an open ask\")"
	// An ask row read without its thread.
	noThreadOnTheseAsks = "these ask rows carry no thread: specOpenQuestions (decisions.go) sets none, and " +
		"openIssueAsksV2 (v2_issues.go) completes its rows with thread false (completeAsksV2)"
	// The open questions of the /api/v1 decisions read.
	noRewriteOnTheseAsks = "these ask rows carry no rewrite: specOpenQuestions (decisions.go) attaches none, " +
		"where the ask reads a person is shown queue it (queueAskReadDetails, loadAskReadDetails), " +
		"/api/v2's decisions read among them"
	// A document row of a reference read.
	noTextOnACitedDocument = "the document row is built from its artifact columns alone " +
		"(newArtifactV2 through loadReferenceRowsV2 and citedArtifactV2, refs.Outgoing and loadArtifactsByRefKey), " +
		"which read no approval, and a markdown and its asks are include=text's (artifactRowsV2)"
	// The cross-project leg of the related-item check.
	noSnippetAcrossProjects = "other_projects holds the answered questions of the other projects alone " +
		"(relatedOtherProjects reads asks), and an ask suggestion carries its state and no snippet " +
		"(suggestions.go, suggestionFromResult)"
	// A document row of the issue read.
	noTextOnTheIssuesDocuments = "the issue read builds its document rows with no include " +
		"(v2_issues.go, artifactRowsV2 with artifactV2Include{}), and a markdown and its asks are include=text's"
	// A broadcast's copy.
	noBlockAboveABroadcastCopy = "each recipient's message is the copy the broadcast sent, which replies to " +
		"nothing (broadcasts.go, which writes every copy with no in_reply_to)"
	// A read of a message by its id alone.
	noBlockAboveAThreadRead = "the read answers the thread's root whatever message its path names " +
		"(readableThreadAs, `select id::text from thread where in_reply_to is null`), and a root replies to nothing"
	// The changes a read of a session's answers after a cursor answers.
	noAfterInTheWalk = "the walk sends no after, whose value is a cursor only an earlier read answers " +
		"(listSessionAnswerChanges), so no reading reaches the changes it answers; each changed item is shaped by " +
		"shapeSessionAnswers, as each item of the full read this walk reads is"
)

// noTextAtPath is every path of a route that no record of this seed fills, with the reason that
// route can fill it from none, and it exempts those paths from that rule alone: wherever such a
// path does hold a text, the tree beside it is held to the same rule as every other, and a path
// held here that an answer does fill fails, so a read that starts filling one is met at once.
var noTextAtPath = map[string]map[string]string{
	"GET /api/v1/agents/{session_id}/artifacts":        {"[].approval.reason": noDocumentInAConversation},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": {"approval.reason": noDocumentInAConversation},
	"GET /api/v2/agents/{session_id}/artifacts": {
		"items.[].approval.reason":  noDocumentInAConversation,
		"items.[].markdown":         noDocumentInAConversation,
		"items.[].asks.[].answer":   noDocumentInAConversation,
		"items.[].asks.[].selected": noDocumentInAConversation,
	},
	"GET /api/v1/agents/{session_id}/answers": {
		"changed.[].ask.question": noAfterInTheWalk,
		"changed.[].selected":     noAfterInTheWalk,
		"changed.[].text":         noAfterInTheWalk,
	},
	"GET /api/v1/agents/{session_id}/messages": {"[].message.reply_block.text": noBlockAboveARoot},
	"GET /api/v2/agents/{session_id}/messages": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v1/issues/{key}/messages": {
		"[].message.reply_block.text":         noBlockAboveARoot,
		"threads.[].message.reply_block.text": noBlockAboveARoot,
	},
	"GET /api/v2/issues/{key}/messages": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v1/messages/{id}":         {"message.reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v2/messages/{id}":         {"reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v1/issues/{key}/comments": {"threads.[].comment.reply_block.text": noBlockAboveARoot},
	"GET /api/v1/broadcasts/{id}":       {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
	"GET /api/v2/broadcasts/{id}":       {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
	"GET /api/v1/inbox": {
		"[].answer.selected":            noAnswerOnAnOpenAsk,
		"[].answer.text":                noAnswerOnAnOpenAsk,
		"[].resolution.reason":          noAnswerOnAnOpenAsk,
		"[].thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"[].thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	// An ask entry is the item GET /api/v1/inbox answers, shaped by its shape half (shapeInboxAsks).
	"GET /api/v2/me/inbox": {
		"items.[].ask.answer.selected":            noAnswerOnAnOpenAsk,
		"items.[].ask.answer.text":                noAnswerOnAnOpenAsk,
		"items.[].ask.resolution.reason":          noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	"GET /api/v2/asks": {
		"items.[].answer.selected":            noAnswerOnAnOpenAsk,
		"items.[].answer.text":                noAnswerOnAnOpenAsk,
		"items.[].resolution.reason":          noAnswerOnAnOpenAsk,
		"items.[].thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"items.[].thread.answers.[].text":     noAnswerOnAnOpenAsk,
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
	relatedRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
	relatedSearchesRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
}

// snippetFields are the two registry fields whose tree is the snippet's own reading rather than
// pmdoc.DisplayJSON of the text beside it: a search hit's snippet and a related item's, which
// carry the match marked (pmdoc.DisplaySnippetJSON, search.go's scanSearchRows, the rule
// TestASearchHitCarriesTheTreeOfItsSnippet holds). Every other field's tree is the plain reading
// of exactly the text beside it.
var snippetFields = map[reflect.Type]string{
	reflect.TypeOf(displaymodel.SearchResult{}):    "Snippet",
	reflect.TypeOf(displaymodel.WriteSuggestion{}): "Snippet",
}

// pieceField names one registry field whose text is a piece cut from inside a whole text where
// of answers true for the object holding it.
type pieceField struct {
	field string
	of    func(holder map[string]any) bool
}

// pieceFields are the registry fields whose text is a piece of a comment's or a message's body,
// read as a piece (pmdoc.PieceMarkdown): a block's text, which an item's blocks read answers
// (shapeItemBlocks), and the excerpt of the block a reply answers where that block is one of a
// comment's or a message's body rather than a part of an ask (newReplyBlockRead, itemBodyBlock).
// A U+FEFF such a piece starts with is text inside the body, where the leading U+FEFF of a whole
// text is the byte order mark its read drops. Every other field's text is a whole text.
var pieceFields = map[reflect.Type]pieceField{
	reflect.TypeOf(displaymodel.ItemBlock{}): {"Text", func(map[string]any) bool { return true }},
	reflect.TypeOf(model.ReplyBlock{}): {"Text", func(holder map[string]any) bool {
		return itemBodyBlock(replyBlockOwner(memberString(holder, "node")))
	}},
}

// isPiece is whether the text path's entry names, held by holder, is a piece (pieceFields).
func isPiece(path storedTextPath, holder map[string]any) bool {
	rule, held := pieceFields[reflect.TypeOf(path.entry.row)]
	return held && rule.field == path.entry.field && rule.of(holder)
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
// of exactly that text, read as a piece where it is one (pieceFields), in the mode that place's
// text is read in (storedTextField.mode) - or, beside a snippet, the tree that snippet's own rule
// makes in that mode (snippetFields) - and the keyed trees of a handoff's body and of an event's
// payload are the trees of exactly the texts they hold.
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
	markdown, as := place.text, "a whole text"
	if place.piece {
		markdown, as = pmdoc.PieceMarkdown(place.text), "a piece"
	}
	want := sameShape(t, pmdoc.DisplayJSON(markdown, place.mode))
	if snippetFields[reflect.TypeOf(path.entry.row)] == path.entry.field {
		want = sameShape(t, pmdoc.DisplaySnippetJSON(snippetMarkdown(place.text), markStart, markEnd, place.mode))
	}
	if place.tree == nil {
		t.Errorf("%s answers the stored text %s and carries no %s under the header", read, place.where, path.treeMember())
		return
	}
	if !bytes.Equal(place.tree, want) {
		t.Errorf("%s %s %s is\n\t%s\nwant the tree of %q read as %s in %v\n\t%s",
			read, place.where, path.treeMember(), place.tree, place.text, as, place.mode, want)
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
		mode := pmdoc.DisplayLatest
		if path.entry.mode != nil {
			mode = path.entry.mode(above, holder)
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
					text: text, tree: beside, mode: mode, where: path.at() + "." + strconv.Itoa(index),
				})
			}
		case treeUpSibling:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, storedTextPlace{
				text: text, tree: tree(above, path.treeMember()), mode: mode, where: path.at(),
			})
		case treeHandoffFields:
			body, _ := value.(string)
			if body == "" {
				return
			}
			places = append(places, storedTextPlace{
				trees: treesIn(t, holder[path.treeMember()]), want: handoffBodyTrees(t, body, mode), where: path.at(),
			})
		case treeEventEnvelope:
			want := expectedEventTrees(t, holder)
			trees := treesIn(t, holder[path.treeMember()])
			if len(want) == 0 && len(trees) == 0 {
				return
			}
			places = append(places, storedTextPlace{
				trees: trees, want: want,
				where: path.at() + " of " + memberString(holder, "type"),
			})
		default:
			text, _ := value.(string)
			if text == "" {
				return
			}
			places = append(places, storedTextPlace{
				text: text, tree: tree(holder, path.treeMember()), mode: mode, piece: isPiece(path, holder), where: path.at(),
			})
		}
	})
	return places
}

// expectedEventTrees names the stored-text fields in the seeded event payloads. It deliberately
// reads the JSON fields rather than calling eventPayloadTexts or the ask-text visitor: otherwise
// a field the writer stops visiting disappears from the expected trees too.
func expectedEventTrees(t *testing.T, event map[string]any) map[string]json.RawMessage {
	t.Helper()
	want := map[string]json.RawMessage{}
	payload, _ := event["payload"].(map[string]any)
	add := func(object map[string]any, prefix, field string, mode pmdoc.DisplayMode) {
		if text, ok := object[field].(string); ok && text != "" {
			want[prefix+"."+field] = sameShape(t, pmdoc.DisplayJSON(text, mode))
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
	ask := func(object map[string]any, prefix string) {
		add(object, prefix, "question", pmdoc.DisplayLatest)
		options(object, prefix)
		add(child(object, "answer"), prefix+".answer", "text", pmdoc.DisplayLatest)
		add(child(object, "resolution"), prefix+".resolution", "reason", pmdoc.DisplayLatest)
	}
	kind := memberString(event, "type")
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
		selected, _ := previousAnswer["selected"].([]any)
		for index, raw := range selected {
			if text, ok := raw.(string); ok && text != "" {
				at := "payload.previous_answer.selected." + strconv.Itoa(index)
				want[at] = sameShape(t, pmdoc.DisplayJSON(text, pmdoc.DisplayLatest))
			}
		}
	case "comment.created", "comment.edited":
		add(payload, "payload", "body", pmdoc.DisplayBody)
		add(payload, "payload", "ask_question", pmdoc.DisplayLatest)
	case "message.answered", "message.created", "message.delivery", "message.edited":
		add(payload, "payload", "body", pmdoc.DisplayBody)
	case "architecture.synced", "artifact.approved", "artifact.changes_requested",
		"artifact.created", "artifact.version", "handoff.recorded", "issue.closed",
		"issue.created", "issue.pull_request_attribution_changed", "issue.role_holders_changed",
		"issue.updated", "plan.recorded", "priority.updated", "project.created", "project.updated",
		"result.recorded", "settings.architecture_source.updated", "settings.project_default_assignee.updated",
		"settings.spec_source.updated", "step.recorded", "user_agent_state.updated", "user_state.updated":
		// These seeded event types carry no stored text in their payload. A run's records
		// (plan.recorded, step.recorded) carry the plan and the step record as the plans and steps
		// reads answer them, which answer no tree of any of their fields.
	default:
		t.Errorf("the seed's event type %q has no independent tree expectation; add its text fields", kind)
	}
	return want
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

// handoffBodyTrees is the tree of each string a handoff's card draws from body, read in mode and
// keyed by that string's JSON Pointer into the body (handoffRead.FieldTrees): every top-level
// field that holds a string, each entry of a `proof` list that is one, and the root for a body
// that is no JSON object.
func handoffBodyTrees(t *testing.T, body string, mode pmdoc.DisplayMode) map[string]json.RawMessage {
	t.Helper()
	tree := func(text string) json.RawMessage { return sameShape(t, pmdoc.DisplayJSON(text, mode)) }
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
	"displaymodel.ReferenceTarget.TextTree": "it is the tree of the block's whole text, and the member beside it, name, is the block's stored excerpt alone",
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
