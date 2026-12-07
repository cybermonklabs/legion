package api

//ci:reads packages/contracts/fixtures/historical-tree/* TestHistoricalTreeFieldInventory writes them with -update (updateFixtures) and otherwise holds them to the inventory and the Go encoding of its example answers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// historicalTreeFixtures is where TestHistoricalTreeFieldInventory commits the inventory of the
// answer at a stored version and the Go encoding of its example answers, from this package's
// directory. packages/contracts' historical tree tests read them, so the schema a client reads an
// answer with is held to the members the Go types write, as data and not as Go source.
var historicalTreeFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "historical-tree")

// historicalTreeRewrite is the command that writes the fixtures again.
const historicalTreeRewrite = "go -C packages/envoy test -count=1 -run '^TestHistoricalTreeFieldInventory$' ./internal/dispatch/api -update"

var (
	historicalMarshaler = reflect.TypeFor[json.Marshaler]()
	historicalModelPath = reflect.TypeFor[model.HistoricalIssueTreeRead]().PkgPath()
)

// historicalReflectedMember is one member a Go type of the answer writes: the field that writes
// it, and the shape of the object it holds, or of each element where it holds a list of them.
type historicalReflectedMember struct {
	field openAPIJSONField
	shape string
	list  bool
}

// historicalReflectedShape is one object of the answer as its Go type writes it: its members, or,
// for a type that writes one of several forms, the forms' types (arms).
type historicalReflectedShape struct {
	members map[string]historicalReflectedMember
	arms    []string
}

// historicalTreeHeld is the object of the answer a field of type typ holds, a struct of package
// model, and whether the field holds a list of them; nil for a value, such as a time, a display
// tree or a map of strings.
func historicalTreeHeld(typ reflect.Type) (reflect.Type, bool) {
	list := false
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() == reflect.Slice && !typ.Implements(historicalMarshaler) {
		typ, list = typ.Elem(), true
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
	}
	if typ.Kind() != reflect.Struct || typ.PkgPath() != historicalModelPath {
		return nil, false
	}
	return typ, list
}

// historicalTreeReflected is every object model.HistoricalIssueTreeRead writes, by its Go type's
// name: each JSON member encoding/json writes for it (openAPIJSONFields), and, for a type that
// writes itself as one of its fields (json.Marshaler), those fields' types. It does not go into a
// member the inventory excludes, which the answer never carries.
func historicalTreeReflected(t *testing.T) map[string]historicalReflectedShape {
	t.Helper()
	shapes := map[string]historicalReflectedShape{}
	var visit func(typ reflect.Type)
	visit = func(typ reflect.Type) {
		if _, seen := shapes[typ.Name()]; seen {
			return
		}
		if typ.Implements(historicalMarshaler) {
			var arms []reflect.Type
			var names []string
			for index := range typ.NumField() {
				field := typ.Field(index)
				arm, list := historicalTreeHeld(field.Type)
				if arm == nil || list || field.Tag.Get("json") != "-" {
					t.Errorf("%s writes itself as one of its fields, and its field %s is no form of its own (a pointer to an object, tagged json:\"-\")", typ.Name(), field.Name)
					continue
				}
				arms, names = append(arms, arm), append(names, arm.Name())
			}
			shapes[typ.Name()] = historicalReflectedShape{arms: names}
			for _, arm := range arms {
				visit(arm)
			}
			return
		}
		members := map[string]historicalReflectedMember{}
		shapes[typ.Name()] = historicalReflectedShape{members: members}
		for _, field := range openAPIJSONFields(typ) {
			held, list := historicalTreeHeld(field.field.Type)
			member := historicalReflectedMember{field: field, list: list}
			if held != nil {
				member.shape = held.Name()
			}
			members[field.name] = member
			if held != nil && historicalTreeShapes[typ.Name()].members[field.name].class != contracts.HistoricalTreeMemberExcluded {
				visit(held)
			}
		}
	}
	visit(reflect.TypeFor[model.HistoricalIssueTreeRead]())
	return shapes
}

// historicalTreeOmittable reports whether encoding/json can leave member out of its object: its
// tag says omitempty or omitzero (openAPIOmitsEmpty), or a nil embedded pointer carries it.
func historicalTreeOmittable(member openAPIJSONField) bool {
	return member.throughPointer || openAPIOmitsEmpty(member.field.Tag.Get("json"))
}

// historicalTreeShapeMember is the member name of the object shape, or of the first of its forms
// that holds one.
func historicalTreeShapeMember(shape, name string) (historicalTreeMember, bool) {
	for _, form := range append([]string{shape}, historicalTreeShapes[shape].arms...) {
		if member, held := historicalTreeShapes[form].members[name]; held {
			return member, true
		}
	}
	return historicalTreeMember{}, false
}

// historicalTreeMemberAt is the inventory's member a concrete pointer into an answer names, read
// from the answer's own shape down: each token a member of its object's shape, and, below a
// member holding a list, the decimal index of one element. A pointer that names an element, a
// member no shape holds, or one below a value is an error.
func historicalTreeMemberAt(pointer string) (historicalTreeMember, error) {
	if !strings.HasPrefix(pointer, "/") {
		return historicalTreeMember{}, fmt.Errorf("%q is no JSON pointer to a member", pointer)
	}
	tokens := pointerTokens(pointer)
	shape := historicalTreeRoot
	for index := 0; ; index++ {
		member, held := historicalTreeShapeMember(shape, tokens[index])
		switch {
		case !held:
			return historicalTreeMember{}, fmt.Errorf("%s: %s holds no member %q", pointer, shape, tokens[index])
		case index == len(tokens)-1:
			return member, nil
		case member.shape == "":
			return historicalTreeMember{}, fmt.Errorf("%s goes below %q, which holds no object", pointer, tokens[index])
		case member.list:
			index++
			if element, err := strconv.Atoi(tokens[index]); err != nil || element < 0 || strconv.Itoa(element) != tokens[index] {
				return historicalTreeMember{}, fmt.Errorf("%s: %q is no index of the list %q", pointer, tokens[index], tokens[index-1])
			}
			if index == len(tokens)-1 {
				return historicalTreeMember{}, fmt.Errorf("%s names an element of a list, not a member of an object", pointer)
			}
		}
		shape = member.shape
	}
}

// historicalTreeFixtureMember and historicalTreeFixtureShape are the inventory as fields.json
// writes it.
type historicalTreeFixtureMember struct {
	Class  string `json:"class"`
	Shape  string `json:"shape,omitempty"`
	List   bool   `json:"list,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type historicalTreeFixtureShape struct {
	Members map[string]historicalTreeFixtureMember `json:"members,omitempty"`
	Arms    []string                               `json:"arms,omitempty"`
}

// historicalTreeExample is one answer at a version as the Go types write it, with the members it
// leaves out, by their concrete pointers. It is a fixture of the contract, never an answer a
// route gave: no route serves the tree at a version yet.
type historicalTreeExample struct {
	name   string
	answer model.HistoricalIssueTreeRead
	absent []string
}

func historyTime(t *testing.T, text string) *time.Time {
	t.Helper()
	return new(parseTimestamp(t, text))
}

// The fixture ids and literals the examples name besides A1; A2 and A10 are pmdoctest's, which
// docs' tests read too.
const (
	historyA2   = pmdoctest.HistoryA2
	historyA3   = "80720000-0000-4000-8000-000000000003"
	historyA4   = "80720000-0000-4000-8000-000000000004"
	historyA5   = "80720000-0000-4000-8000-000000000005"
	historyA8   = "80720000-0000-4000-8000-000000000008"
	historyA10  = pmdoctest.HistoryA10
	historyS2   = "80720000-0000-4000-8000-000000000021"
	historyS9   = "80720000-0000-4000-8000-000000000023"
	historyQ    = "80720000-0000-4000-8000-000000000101"
	historyZ    = "80720000-0000-4000-8000-000000000201"
	historyA4MD = ":::decision{#d-one uncertainty=\"high\" uncertainty_reason=\"Need evidence.\"}\nKeep café.\n:::\n"
	historyA3MD = ":::check{#c-one serves=\"dispatch://HIST-1/spec#b-r-one@v1\" surface=\"api\" run=\"printf ok\" when=\"before_merge\" negative_control=\"print bad\"}\nPass café.\n:::\n"
	historyA8MD = ":::requirement{#r-eight}\nEight <span data-proof=\"comment\" data-id=\"m-eight\" data-by=\"user:alice\">saved</span>.\n:::\n"
	historyKSum = "ba98c6558ae461c37395c5cf6760982f82b75c69dd628645e0291790b574a4c5"
)

// historicalComplete is the history of a version its own recording event bounds and whose
// membership is complete.
func historicalComplete(content string) model.HistoricalTreeHistory {
	return model.HistoricalTreeHistory{
		Content: content, Boundary: contracts.HistoricalTreeBoundaryRecordingEvent,
		Membership: contracts.HistoricalTreeMembershipComplete, Incomplete: []model.HistoricalTreeIncomplete{},
	}
}

// historicalUnplaced is each member of a node that no record of a stored version's blocks gives,
// and that an example leaves out of a node with no record of its own of it: its placement, its
// authors, its state and visibility, its creation and its whole value map.
var historicalUnplaced = []string{"parent", "rank", "placement_seq", "author", "state", "visibility", "made_at", "attributes"}

// historicalBlockNodes is each typed block of a stored version as an answer of view's query holds
// it, through the one factory of historical identities (docs.BuildLegacySourceView): its store
// address or its projection-only identity, its words as the version's bytes cut them, and its
// place in the version's whole block list. What no record of such a version gives is left out
// (historicalUnplaced, and no_conversation), each pointer from the node at index first on.
func historicalBlockNodes(t *testing.T, version docs.LegacyVersion, slug string, first int) ([]model.HistoricalTreeNode, []string) {
	t.Helper()
	view, err := docs.BuildLegacySourceView(version)
	if err != nil {
		t.Fatalf("build the source view of version %d of %s: %v", version.Number, version.ArtifactID, err)
	}
	var nodes []model.HistoricalTreeNode
	var absent []string
	for position, block := range view.Blocks {
		if block.Typed == nil {
			continue
		}
		prefix := "/nodes/" + strconv.Itoa(first+len(nodes)) + "/"
		for _, member := range historicalUnplaced {
			absent = append(absent, prefix+member)
		}
		absent = append(absent, prefix+"no_conversation")
		if block.Type == "requirement" {
			absent = append(absent, prefix+"checks")
		}
		nodes = append(nodes, model.HistoricalTreeNode{
			Kind: "block", ID: block.ID, BlockID: block.BlockID, Supertag: block.Type, Role: "query",
			Text:     view.Markdown[block.Typed.From:block.Typed.To],
			Document: &model.HistoricalTreeDocument{ArtifactID: view.ArtifactID, Slug: slug, Position: position},
		})
	}
	return nodes, absent
}

// historicalTreeExamples are the answers the fixtures hold: A1's spec, whose two unnamed
// requirements take projection-only identities, and its pinned comment with no saved mark; the
// first page of A8's eventless version 2, whose membership is incomplete; A9's version 1, a file's
// bytes, and A10's, which records nothing; and an answer no view gives, which puts every object of
// the contract through the Go encoder once.
func historicalTreeExamples(t *testing.T) []historicalTreeExample {
	t.Helper()
	a1 := uuid.MustParse(pmdoctest.HistoryA1)
	alice := model.Actor{Kind: "user", ID: "alice"}

	spec := model.HistoricalIssueTreeRead{
		Issue: "HIST-1", View: "spec", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentMarkdown),
		Documents: &model.HistoricalTreeDocuments{Spec: new(pmdoctest.HistoryA1)}, Tuples: []model.HistoricalTreeTuple{},
	}
	nodes, specAbsent := historicalBlockNodes(t, docs.LegacyVersion{ArtifactID: a1, Number: 1, RefKey: pmdoctest.HistoryA1RefKey, Markdown: pmdoctest.HistoryA1Markdown}, "spec", 0)
	spec.Nodes = append(nodes, model.HistoricalTreeNode{
		Kind: "comment", ID: "80720000-0000-4000-8000-000000000304", Supertag: "comment", Role: "context",
		Parent: &model.HistoricalTreeParent{Kind: "block", ID: "HIST-1/spec#r-one", Supertag: "requirement", FirstLine: "Café 🧪 echo echo."},
		Author: []model.Actor{alice}, MadeAt: historyTime(t, "2026-10-01T00:00:20Z"), Text: "Comment.",
		Anchor: &model.HistoricalTreeAnchor{Document: &model.HistoricalTreeDocumentAnchor{
			ArtifactID: pmdoctest.HistoryA1, BlockID: new("r-one"), MarkID: "m-lost", Version: 1, Quote: "echo",
		}},
	})
	comment := "/nodes/" + strconv.Itoa(len(nodes)) + "/"
	specAbsent = append(specAbsent, "/view_of", "/tuples",
		comment+"rank", comment+"placement_seq", comment+"state", comment+"visibility", comment+"attributes", comment+"anchor/occurrence")

	eventless := model.HistoricalIssueTreeRead{
		Issue: "HIST-8", View: "spec", Version: 2,
		History: model.HistoricalTreeHistory{
			Content: contracts.HistoricalTreeContentMarkdown, Boundary: contracts.HistoricalTreeBoundaryNone, Membership: contracts.HistoricalTreeMembershipIncomplete,
			Incomplete: []model.HistoricalTreeIncomplete{
				{Part: contracts.HistoricalTreePartComments, Reason: contracts.HistoricalTreeReasonNoRecordingEvent},
				{Part: contracts.HistoricalTreePartContext, Reason: contracts.HistoricalTreeReasonNoRecordingEvent},
			},
		},
		Documents: &model.HistoricalTreeDocuments{Spec: new(historyA8)}, Cursor: new("page 2 of HIST-8 spec at version 2"),
	}
	eventlessNodes, eventlessAbsent := historicalBlockNodes(t, docs.LegacyVersion{ArtifactID: uuid.MustParse(historyA8), Number: 2, RefKey: "HIST-8/spec", Markdown: historyA8MD}, "spec", 0)
	eventless.Nodes = eventlessNodes
	eventlessAbsent = append(eventlessAbsent, "/view_of", "/tuples", "/remaining", "/comments_before")

	file := model.HistoricalIssueTreeRead{
		Issue: "HIST-9", View: "plan", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentFile),
		Documents: &model.HistoricalTreeDocuments{Spec: new(historyS9)}, Nodes: []model.HistoricalTreeNode{},
	}
	missing := model.HistoricalIssueTreeRead{
		Issue: "HIST-10", View: "spec", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentMissing),
		Documents: &model.HistoricalTreeDocuments{Spec: new(historyA10)}, Nodes: []model.HistoricalTreeNode{},
	}

	shapes, shapesAbsent := historicalEveryShape(t)
	return []historicalTreeExample{
		{name: "a1-spec-v1", answer: spec, absent: specAbsent},
		{name: "a8-spec-v2-page-1", answer: eventless, absent: eventlessAbsent},
		{name: "a9-plan-v1-file", answer: file, absent: []string{"/view_of", "/tuples"}},
		{name: "a10-spec-v1-missing", answer: missing, absent: []string{"/view_of", "/tuples"}},
		{name: "every-shape", answer: shapes, absent: shapesAbsent},
	}
}

// historicalEveryShape is an answer no view gives: HIST-4's decisions at version 1 holding, beside
// its decision, an ask a person answered and one declined, a result and its check, a plan task and
// an issue with its two halves, a comment with an orphaned document anchor and an edit, a deleted
// one with a node anchor and its segments, and a session, with actors that carry every optional
// member they record. Each member it leaves out is one a version may not record.
func historicalEveryShape(t *testing.T) (model.HistoricalIssueTreeRead, []string) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	var absent []string
	leaveOut := func(index int, members ...string) {
		for _, member := range members {
			absent = append(absent, "/nodes/"+strconv.Itoa(index)+"/"+member)
		}
	}
	decision := model.HistoricalTreeNode{
		Kind: "block", ID: "HIST-4/spec#d-one", BlockID: "d-one", Supertag: "decision", Role: "query", Text: historyA4MD,
		Document: &model.HistoricalTreeDocument{ArtifactID: historyA4, Slug: "spec"},
		Decision: &model.HistoricalTreeDecision{
			Decision: model.Decision{
				BlockID: "d-one", Heading: "Keep café.", Ref: "dispatch://HIST-4/spec#b-d-one", Text: historyA4MD,
				TextSHA256: sha256Hex(historyA4MD), Kind: "agent", Unsure: true, Asks: []string{},
				Links: []model.DecisionLink{{
					FromBlock: "d-one", CreatedVersion: 1, CreatedAt: *historyTime(t, "2026-10-01T00:00:05Z"), Event: new(int64(7)),
					To: model.GraphNode{
						Kind: "block", ID: "HIST-1/spec#r-one", BlockID: "r-one", IssueKey: new("HIST-1"), Project: "HIST",
						Ref: "dispatch://HIST-1/spec#b-r-one", Document: "dispatch://HIST-1/spec", ChangedVersion: 1,
						Parent:        &model.NodeParent{Kind: "artifact", ID: pmdoctest.HistoryA1, Ref: "dispatch://HIST-1/spec"},
						ParentVersion: new(1),
						Pin:           &model.BlockPin{Version: 1, Ref: "dispatch://HIST-1/spec#b-r-one@v1", Text: "Café 🧪 echo echo."},
					},
				}},
				ChangedVersion: 1, ChangedAt: historyTime(t, "2026-10-01T00:00:00Z"),
				Kept: &model.DecisionKeep{ArtifactID: historyA4, BlockID: "d-one", ChangedVersion: 1, KeptBy: "alice"},
			},
			Uncertainty: new("high"), UncertaintyReason: new("Need evidence."),
		},
	}
	leaveOut(0, historicalUnplaced...)
	leaveOut(0, "no_conversation", "decision/waiting_review", "decision/waiting_change", "decision/kept/kept_at",
		"decision/links/0/stale", "decision/links/0/changed_since_tie", "decision/links/0/to/made_by", "decision/links/0/to/made_at",
		"decision/links/0/to/changed_by", "decision/links/0/to/changed_at", "decision/links/0/to/state", "decision/links/0/to/visibility",
		"decision/links/0/to/pin/state")
	answered := model.HistoricalTreeNode{
		Kind: "ask", ID: historyQ, Supertag: "ask", Role: "query", Text: "Choose café?",
		Author: []model.Actor{{Kind: "session", ID: "asker"}}, MadeAt: historyTime(t, "2026-10-01T00:00:10Z"),
		Ask: &model.HistoricalTreeAsk{
			Options: []model.AskOption{{Label: "A"}, {Label: "B", Description: "The second."}}, Urgency: "med",
			Answer: new("B, exactly."), Selected: []string{"B"}, AnsweredBy: new("alice"),
			AnsweredAt: historyTime(t, "2026-10-01T00:01:00Z"),
		},
		Decision: &model.HistoricalTreeDecision{Decision: model.Decision{
			BlockID: "q-one", Heading: "Choose café?", Ref: "dispatch://HIST-4/ask/" + historyQ, Text: "Choose café?",
			TextSHA256: sha256Hex("Choose café?"), Kind: "person", Asks: []string{historyQ}, Links: []model.DecisionLink{},
		}},
		BlockAnchor: &model.HistoricalTreeBlockAnchor{ArtifactID: pmdoctest.HistoryA1, BlockID: "r-one"},
	}
	leaveOut(1, "parent", "rank", "placement_seq", "state", "visibility", "attributes", "ask/options/0/id", "ask/options/1/id",
		"decision/changed_version", "decision/changed_at")
	declined := model.HistoricalTreeNode{
		Kind: "ask", ID: "80720000-0000-4000-8000-000000000103", Supertag: "ask", Role: "query", Text: "Choose again?",
		Ask: &model.HistoricalTreeAsk{},
	}
	leaveOut(2, historicalUnplaced...)
	leaveOut(2, "ask/options", "ask/urgency", "ask/multiple")
	result := model.HistoricalTreeNode{
		Kind: "result", ID: historyZ, Supertag: "result", Issue: "HIST-3", Role: "context", Text: "ok",
		Parent: &model.HistoricalTreeParent{Kind: "block", ID: "HIST-3/verification-md#c-one", Supertag: "check", FirstLine: "Pass café.", Issue: "HIST-3"},
		Author: []model.Actor{{Kind: "session", ID: "tester"}}, MadeAt: historyTime(t, "2026-10-01T00:00:40Z"),
		Attributes: map[string]string{
			"surface": "api", "run": "printf ok", "observed": "ok", "commit": "1111111111111111111111111111111111111111",
			"role": "tester", "failed": "0", "skipped": "0", "excluded": "0", "negative_control": "print bad",
			"check_version": "1", "check_sha256": historyKSum, "verdict": "pass",
		},
		Result: &model.HistoricalTreeResult{
			Verdict: "pass", CheckVersion: 1, CheckSHA256: historyKSum,
			Retracted: &model.CheckResultRetracted{Reason: "wrong environment", Actor: alice, CreatedAt: *historyTime(t, "2026-10-01T00:03:00Z")},
		},
	}
	leaveOut(3, "rank", "placement_seq", "state", "visibility")
	check := model.HistoricalTreeNode{
		Kind: "block", ID: "HIST-3/verification-md#c-one", BlockID: "c-one", Supertag: "check", Issue: "HIST-3", Role: "context",
		Text:     strings.TrimSuffix(historyA3MD, "\n"),
		Document: &model.HistoricalTreeDocument{ArtifactID: historyA3, Slug: "verification-md"},
		Check:    &model.HistoricalTreeCheck{TextSHA256: historyKSum, ChangedVersion: 1},
	}
	leaveOut(4, historicalUnplaced...)
	leaveOut(4, "no_conversation")
	task := model.HistoricalTreeNode{
		Kind: "block", ID: "HIST-2/plan-md#t2", BlockID: "t2", Supertag: "plan_task", Issue: "HIST-2", Role: "context",
		Text:     ":::plan_task{#t2 parent=\"dispatch://HIST-2/artifact/plan-md#b-t1\" needs=\"dispatch://HIST-2/artifact/plan-md#b-t1\"}\nCheck.\n:::",
		Document: &model.HistoricalTreeDocument{ArtifactID: historyA2, Slug: "plan-md", Position: 2},
		Plan: &model.HistoricalTreePlan{
			Needs: []model.HistoricalTreeNeed{{Kind: "block", ID: "HIST-2/plan-md#t1"}, {Kind: "issue", ID: "HIST-9", Half: "done"}},
			Size:  "8h", Skills: []string{"go"}, Docs: []string{},
		},
	}
	leaveOut(5, historicalUnplaced...)
	leaveOut(5, "no_conversation", "plan/position", "plan/cycle")
	issue := model.HistoricalTreeNode{
		Kind: "issue", ID: "HIST-2", Supertag: "issue", Issue: "HIST-2", Role: "context", Text: "History two",
		Rank: new("V"), PlacementSeq: new(int64(42)), Author: []model.Actor{{Kind: "user", ID: "alice", Proven: true}},
		State: "live", Visibility: "project", MadeAt: historyTime(t, "2026-09-30T12:00:00Z"), Attributes: map[string]string{},
		Plan: &model.HistoricalTreePlan{
			Position: new(0), Needs: []model.HistoricalTreeNeed{}, Skills: []string{}, Docs: []string{},
			Start: &model.HistoricalTreePlan{Position: new(1), Needs: []model.HistoricalTreeNeed{}, Skills: []string{}, Docs: []string{}},
			Done:  &model.HistoricalTreePlan{Needs: []model.HistoricalTreeNeed{}, Skills: []string{}, Docs: []string{}},
		},
		HistoricalTreeIssue: &model.HistoricalTreeIssue{
			Documents: &model.HistoricalTreeDocuments{Spec: new(historyS2), Plan: new(historyA2)},
		},
	}
	leaveOut(6, "view_of", "plan/done/position", "plan/done/cycle")
	orphaned := model.HistoricalTreeNode{
		Kind: "comment", ID: "80720000-0000-4000-8000-000000000301", Supertag: "comment", Role: "context", Text: "Comment.",
		Parent: &model.HistoricalTreeParent{
			Kind: "block", ID: "HIST-5/spec#r-mark", Supertag: "requirement", Issue: "HIST-5",
			FirstLine: "echo <span data-proof=\"comment\" data-id=\"m-second\" data-by=\"user:alice\">echo</span> café.",
		},
		Author: []model.Actor{{
			Kind: "session", ID: "messenger", Owner: new("alice"), Service: new("system:serviceaccount:legion:messenger"),
			Project: new("HIST"), Proven: true,
			Origin: &model.ActorOrigin{Host: "box", Machine: "machine-1", Cwd: "/work", Tmux: "main", Pane: "%1", SessionTitle: "First title"},
		}},
		MadeAt: historyTime(t, "2026-10-01T00:00:30Z"), EditedAt: historyTime(t, "2026-10-01T00:05:00Z"),
		Anchor: &model.HistoricalTreeAnchor{Document: &model.HistoricalTreeDocumentAnchor{
			ArtifactID: historyA5, BlockID: new("r-mark"), MarkID: "m-second", Version: 1, Quote: "echo", Orphaned: true,
			ContainerNodeID: "HIST-5/spec#r-mark",
		}},
	}
	leaveOut(7, "rank", "placement_seq", "state", "visibility", "attributes")
	finding := "lens/80720000-0000-4000-8000-000000000501#b1"
	deleted := model.HistoricalTreeNode{
		Kind: "comment", ID: "80720000-0000-4000-8000-000000000302", Supertag: "comment", Role: "context",
		Author: []model.Actor{{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{
			Session: "historical-session", SessionProven: true, TokenID: "token-1", TokenName: "laptop", Scopes: []string{"person", "approve"},
		}}},
		MadeAt: historyTime(t, "2026-10-01T00:00:35Z"), DeletedAt: historyTime(t, "2026-10-01T00:04:00Z"), DeletedBy: &alice,
		Anchor: &model.HistoricalTreeAnchor{Node: &model.HistoricalTreeNodeAnchor{
			Node: model.HistoricalTreeAnchorNode{Kind: "block", ID: finding}, Quote: "risk words",
			Segments: []model.HistoricalTreeSegment{{Block: finding, From: 0, To: 10}},
		}},
	}
	leaveOut(8, "parent", "rank", "placement_seq", "state", "visibility", "attributes", "anchor/node/state")
	session := model.HistoricalTreeNode{
		Kind: "session", ID: "historical-session", Supertag: "session", Role: "context", Title: new("First title"),
	}
	leaveOut(9, historicalUnplaced...)
	leaveOut(9, "text")

	return model.HistoricalIssueTreeRead{
		Issue: "HIST-4", View: "decisions", Version: 1, History: historicalComplete(contracts.HistoricalTreeContentMarkdown),
		Documents: &model.HistoricalTreeDocuments{Spec: new(historyA4)},
		Nodes:     []model.HistoricalTreeNode{decision, answered, declined, result, check, task, issue, orphaned, deleted, session},
		Tuples: []model.HistoricalTreeTuple{{
			Kind: "part_of", From: model.HistoricalTreeEnd{Kind: "block", ID: "HIST-2/plan-md#t2"}, To: model.HistoricalTreeEnd{Kind: "issue", ID: "HIST-2"},
		}},
		Cursor: new("page 2 of HIST-4 decisions at version 1"), Remaining: new(3),
		CommentsBefore: new("2026-10-01T00:00:30.000000Z,80720000-0000-4000-8000-000000000301"),
	}, absent
}

// historicalTreeFixture writes body to the fixture name under -update (updateFixtures), and
// otherwise requires the committed fixture to hold exactly body.
func historicalTreeFixture(t *testing.T, name string, body []byte) {
	t.Helper()
	path := filepath.Join(historicalTreeFixtures, name)
	if *updateFixtures {
		if err := os.MkdirAll(historicalTreeFixtures, 0o755); err != nil {
			t.Fatalf("make %s: %v", historicalTreeFixtures, err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		t.Logf("wrote %s", path)
		return
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", path, historicalTreeRewrite, err)
	}
	if !bytes.Equal(committed, body) {
		t.Errorf("%s is not what this build writes; when the change is meant, write it again with %s, and run packages/contracts' "+
			"src/dispatch-api-history.test.ts, which reads it. This build writes:\n%s", path, historicalTreeRewrite, body)
	}
}

// The answer of the issue tree at a stored version has one inventory of its members
// (historicalTreeShapes), which says of each whether it is always written, may be unknown, may not
// apply, or either, and the Go types that write the answer (model.HistoricalIssueTreeRead) hold
// exactly its members: a field the inventory does not name, a row that names no field, a row whose
// object or list is not the field's, a member that must always be written but can be left out, one
// that must be left out where it does not apply but cannot be, and a member that can be unknown
// with no reason each fail here. The inventory and the Go encoding of five example answers are
// written into packages/contracts' fixtures, which hold the client's schema to the same members.
// Each example leaves out only members the inventory lets be unknown, and its projection-only
// block identities are refused by the decoder of every node route's address, so no write reaches a
// node through one, while a store address beside them decodes.
func TestHistoricalTreeFieldInventory(t *testing.T) {
	t.Parallel()
	examples := historicalTreeExamples(t)

	t.Run("one row for each member", func(t *testing.T) {
		reflected := historicalTreeReflected(t)
		for _, name := range slices.Sorted(maps.Keys(reflected)) {
			shape, row := reflected[name], historicalTreeShapes[name]
			if row.members == nil && row.arms == nil {
				t.Errorf("the answer writes the object %s, which the inventory holds no shape for", name)
				continue
			}
			if shape.arms != nil || row.arms != nil {
				if !slices.Equal(shape.arms, row.arms) {
					t.Errorf("%s is written as one of %v, and the inventory names the forms %v", name, shape.arms, row.arms)
				}
				continue
			}
			for _, member := range slices.Sorted(maps.Keys(shape.members)) {
				field, rule := shape.members[member], row.members[member]
				switch rule.class {
				case "":
					t.Errorf("%s writes %s, which the inventory does not name: say whether a stored version records it", name, member)
					continue
				case contracts.HistoricalTreeMemberRequired, contracts.HistoricalTreeMemberUnknown, contracts.HistoricalTreeMemberInapplicable,
					contracts.HistoricalTreeMemberUnknownOrInapplicable, contracts.HistoricalTreeMemberExcluded:
				default:
					t.Errorf("%s.%s has the class %q, which packages/contracts does not name", name, member, rule.class)
				}
				if rule.class != contracts.HistoricalTreeMemberExcluded && (rule.shape != field.shape || rule.list != field.list) {
					t.Errorf("%s.%s holds the object %q (a list: %t), and the inventory says %q (a list: %t)", name, member, field.shape, field.list, rule.shape, rule.list)
				}
				omittable := historicalTreeOmittable(field.field)
				switch rule.class {
				case contracts.HistoricalTreeMemberRequired:
					if omittable {
						t.Errorf("%s.%s is always written, and its Go field can be left out", name, member)
					}
				case contracts.HistoricalTreeMemberInapplicable, contracts.HistoricalTreeMemberUnknownOrInapplicable, contracts.HistoricalTreeMemberExcluded:
					if !omittable {
						t.Errorf("%s.%s is left out where it does not apply, and its Go field cannot be (omitempty, omitzero or an embedded pointer)", name, member)
					}
				}
				givesReason := rule.class == contracts.HistoricalTreeMemberUnknown || rule.class == contracts.HistoricalTreeMemberUnknownOrInapplicable ||
					rule.class == contracts.HistoricalTreeMemberExcluded
				if givesReason != (rule.reason != "") {
					t.Errorf("%s.%s, of class %s, has the reason %q: a member that can be unknown, or is excluded, says why, and no other does", name, member, rule.class, rule.reason)
				}
			}
			for _, member := range slices.Sorted(maps.Keys(row.members)) {
				if _, written := shape.members[member]; !written {
					t.Errorf("the inventory names %s.%s, which no field of %s writes", name, member, name)
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(historicalTreeShapes)) {
			if _, written := reflected[name]; !written {
				t.Errorf("the inventory names the object %s, which the answer never writes", name)
			}
		}
	})

	t.Run("fixtures", func(t *testing.T) {
		fields := make(map[string]historicalTreeFixtureShape, len(historicalTreeShapes))
		for name, shape := range historicalTreeShapes {
			written := historicalTreeFixtureShape{Arms: shape.arms}
			if shape.members != nil {
				written.Members = make(map[string]historicalTreeFixtureMember, len(shape.members))
				for member, rule := range shape.members {
					written.Members[member] = historicalTreeFixtureMember{Class: rule.class, Shape: rule.shape, List: rule.list, Reason: rule.reason}
				}
			}
			fields[name] = written
		}
		encoded, err := json.MarshalIndent(fields, "", "  ")
		if err != nil {
			t.Fatalf("encode the inventory: %v", err)
		}
		historicalTreeFixture(t, "fields.json", append(encoded, '\n'))

		for _, example := range examples {
			for _, pointer := range example.absent {
				member, err := historicalTreeMemberAt(pointer)
				if err != nil {
					t.Errorf("%s leaves out %s: %v", example.name, pointer, err)
				} else if member.class != contracts.HistoricalTreeMemberUnknown && member.class != contracts.HistoricalTreeMemberUnknownOrInapplicable {
					t.Errorf("%s leaves out %s as unknown, and the inventory's class of it is %s", example.name, pointer, member.class)
				}
			}
			full, err := json.Marshal(example.answer)
			if err != nil {
				t.Fatalf("encode %s: %v", example.name, err)
			}
			body, err := asof.OmitAbsent(full, example.absent)
			if err != nil {
				t.Fatalf("leave out the absent members of %s: %v", example.name, err)
			}
			encoded, err := json.MarshalIndent(struct {
				Header string          `json:"header"`
				Body   json.RawMessage `json:"body"`
			}{Header: asof.HeaderValue(example.absent), Body: body}, "", "  ")
			if err != nil {
				t.Fatalf("encode the fixture of %s: %v", example.name, err)
			}
			historicalTreeFixture(t, example.name+".json", append(encoded, '\n'))
		}
	})

	t.Run("projection ids name no mutable node", func(t *testing.T) {
		projection := regexp.MustCompile(contracts.HistoryProjectionIDPattern)
		projected, addressed := 0, 0
		for _, example := range examples {
			for _, node := range example.answer.Nodes {
				_, _, decoded := decodeNodeAddress(node.ID)
				switch {
				case projection.MatchString(node.ID):
					projected++
					if decoded {
						t.Errorf("%s: the projection-only id %q decodes as the address of a node a write could reach", example.name, node.ID)
					}
				case strings.Contains(node.ID, "#"):
					addressed++
					if !decoded {
						t.Errorf("%s: the store address %q does not decode, so this row would pass for want of decoding any", example.name, node.ID)
					}
				}
			}
		}
		if projected == 0 || addressed == 0 {
			t.Fatalf("the examples hold %d projection-only ids and %d store addresses of blocks, want some of each", projected, addressed)
		}
	})
}
