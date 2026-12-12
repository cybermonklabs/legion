//go:build !race

// The inventory reads TestTheReferenceReadsAnswerAsTheBaseAnswers' tables, which are behind this
// same build constraint, so a race build leaves it out with them.

package api

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The readers of R3's matrix (dispatch://INFRA-7284/spec#b-r-same-answers, the visibility matrix of
// dispatch://INFRA-3862), and the two readers of a node reserved for its author, and the reader
// GET /api/v1/references serves with no credential at all.
const (
	readerListedMember    = "a full member on the private project's access list"
	readerUnlistedMember  = "a full member not on the private project's access list"
	readerListedLimited   = "a limited member listed on one project"
	readerUnlistedLimited = "a limited member listed on no project"
	readerNamingAgent     = "an agent token with no person whose project list names the private project"
	readerOtherAgent      = "an agent token with no person whose project list does not name the private project"
	readerPersonsToken    = "a token acting for a person"
	readerBrowser         = "a browser session"
	readerAuthor          = "the author of the reserved node"
	readerOtherReader     = "another reader of the reserved node"
	readerNobody          = "no reader at all"
)

// r3Readers is R3's list of readers, which TestTheReferenceReadsAnswerAsTheBaseAnswers must read
// as, each by name.
var r3Readers = []string{
	readerListedMember, readerUnlistedMember, readerListedLimited, readerUnlistedLimited,
	readerNamingAgent, readerOtherAgent, readerPersonsToken, readerBrowser,
	readerAuthor, readerOtherReader, readerNobody,
}

// The routes of the references reads, as referencesSizeForm.Route names them.
const (
	routeIssueReferencesV1    = "GET /api/v1/issues/{key}/references"
	routeIssueReferencesV2    = "GET /api/v2/issues/{key}/references"
	routeReferencesV1         = "GET /api/v1/references"
	routeReferencesV2         = "GET /api/v2/references"
	routeArtifactReferencesV1 = "GET /api/v1/artifacts/{id}/references"
)

// referenceForm is one form of a references route: the route, the request's parameters, and the
// form of TestTheReferenceReadsAnswerAsTheBaseAnswers' table whose read sends exactly what the
// request sends (compared).
type referenceForm struct {
	route, request, compared string
}

// TestEveryFormOfTheReferenceReadsIsMeasuredAndCompared is the inventory of dispatch://INFRA-7284's
// Phase 0: it builds the list of every form of the references routes from the code (everyReferenceForm)
// and fails, by name, for each form TestTheReferenceReadsAnswerAsTheBaseAnswers' table
// (baseAnswerFormTable) does not compare, for each form the Phase M program
// (referencesSizeForms, read through each form's read) does not read, for each form whose
// statement the merge base's copy holds none of, and for each reader of R3's list
// (r3Readers) that the table does not read as. It also fails for a form of the table no route
// sends, so the table names no form that is gone.
func TestEveryFormOfTheReferenceReadsIsMeasuredAndCompared(t *testing.T) {
	t.Parallel()
	forms := everyReferenceForm(t)

	compared := map[string]bool{}
	for _, form := range baseAnswerFormTable {
		compared[form] = true
	}
	sent := map[string]bool{}
	var uncompared []string
	requests := map[string][]string{}
	for _, form := range forms {
		sent[form.compared] = true
		if !compared[form.compared] {
			if len(requests[form.compared]) == 0 {
				uncompared = append(uncompared, form.compared)
			}
			requests[form.compared] = append(requests[form.compared], form.route+" "+form.request)
		}
	}
	for _, form := range uncompared {
		t.Errorf("TestTheReferenceReadsAnswerAsTheBaseAnswers compares no form %q (baseAnswerFormTable), which these requests send: %s",
			form, strings.Join(requests[form], "; "))
	}
	for _, form := range baseAnswerFormTable {
		if !sent[form] {
			t.Errorf("baseAnswerFormTable compares %q, which no form of the references routes sends", form)
		}
	}

	read := referencesSizeReads(t)
	for _, form := range forms {
		if !read[form.route][form.compared] {
			t.Errorf("the Phase M program (referencesSizeForms) does not read %s %s, which sends %s", form.route, form.request, form.compared)
		}
	}

	for _, form := range forms {
		if !strings.HasPrefix(form.compared, "edges ") {
			continue
		}
		base, err := mergeBaseEdgeForm(edgeFormQuery(t, form.compared, edgeProbeID(form.compared), baseAnswerWindow{1, 2}))
		if err != nil {
			t.Errorf("%s %s: %v", form.route, form.request, err)
			continue
		}
		if _, frozen := mergeBaseEdgeStatements[base]; !frozen {
			t.Errorf("the merge base's copy (%s) holds no statement of %s, the form %s %s sends", mergeBaseCommit, base, form.route, form.request)
		}
	}

	for _, reader := range r3Readers {
		if !slices.Contains(baseAnswerReaderTable, reader) {
			t.Errorf("TestTheReferenceReadsAnswerAsTheBaseAnswers reads as no %s (baseAnswerReaderTable), a reader of R3", reader)
		}
	}
	for _, reader := range baseAnswerReaderTable {
		if !slices.Contains(r3Readers, reader) {
			t.Errorf("baseAnswerReaderTable reads as %q, which R3's list does not name", reader)
		}
	}
	t.Logf("%d forms of the references routes, %d forms of TestTheReferenceReadsAnswerAsTheBaseAnswers' table", len(forms), len(baseAnswerFormTable))
}

// everyReferenceForm is every form of the references routes, built from the code:
//
//   - GET /api/v1/issues/{key}/references with versions absent, all or latest
//     (getIssueReferences), and GET /api/v2/issues/{key}/references with each relation its query
//     names (issueReferencesV2Query) and each of its page parameters beside it: all of them send
//     refs.Closure, the backlinks read, and its members' or rows' documents, which page in Go.
//   - GET /api/v1/references and GET /api/v2/references for every node kind the graph edge read
//     sends a statement for (edgeStatementKinds), in each direction, with no kind and no
//     position, with a position (since; /api/v2's after), with kinds (kind=mentions, and
//     kind=replies_to, under which a comment's read folds its answers), and with both; and
//     /api/v2's parameters that it applies in Go after the read (before, sort, limit, offset),
//     each its own form of the default read. /api/v2's parameters are read from its query
//     (referencesV2Query), so a parameter this list does not place fails the inventory.
//   - GET /api/v1/artifacts/{id}/references: refs.Outgoing, and refs.ReferencedBy, which reads a
//     document's citers by their items (WholeDocuments), the one caller that sets it.
func everyReferenceForm(t *testing.T) []referenceForm {
	t.Helper()
	var forms []referenceForm
	for _, versions := range []string{"versions absent", "versions=all", "versions=latest"} {
		forms = append(forms, referenceForm{routeIssueReferencesV1, versions, routeIssueReferencesV1 + " " + versions})
	}
	var relations, pages []string
	for _, parameter := range queryParameters(reflect.TypeFor[issueReferencesV2Query]()) {
		switch parameter.name {
		case "relation":
			relations = strings.Split(parameter.field.Tag.Get("enum"), ",")
		case "limit", "offset":
			pages = append(pages, parameter.name)
		default:
			t.Errorf("%s takes %q, which this inventory does not place: name the statements it changes", routeIssueReferencesV2, parameter.name)
		}
	}
	for _, relation := range relations {
		compared := routeIssueReferencesV2 + " relation=" + relation
		forms = append(forms, referenceForm{routeIssueReferencesV2, "relation=" + relation, compared})
		for _, page := range pages {
			forms = append(forms, referenceForm{routeIssueReferencesV2, "relation=" + relation + ", " + page, compared})
		}
	}

	narrowings := []string{"", "kind=mentions", "kind=replies_to"}
	var inGo []string
	for _, parameter := range queryParameters(reflect.TypeFor[referencesV2Query]()) {
		switch parameter.name {
		case "to", "from", "kind", "after":
		case "before", "sort", "limit", "offset":
			inGo = append(inGo, parameter.name)
		default:
			t.Errorf("%s takes %q, which this inventory does not place: name the statements it changes", routeReferencesV2, parameter.name)
		}
	}
	kinds := edgeStatementKinds(t)
	for _, kind := range kinds {
		for _, end := range []struct{ parameter, direction string }{{"to", "in"}, {"from", "out"}} {
			for _, since := range []bool{false, true} {
				for _, narrowing := range narrowings {
					compared := "edges " + end.direction + " " + kind
					v1 := end.parameter + "=<" + kind + ">"
					v2 := v1
					if since {
						compared, v1, v2 = compared+" since", v1+", since", v2+", after"
					}
					if narrowing != "" {
						compared, v1, v2 = compared+" "+narrowing, v1+", "+narrowing, v2+", "+narrowing
					}
					forms = append(forms, referenceForm{routeReferencesV1, v1, compared}, referenceForm{routeReferencesV2, v2, compared})
					if !since && narrowing == "" {
						for _, parameter := range inGo {
							forms = append(forms, referenceForm{routeReferencesV2, v2 + ", " + parameter, compared})
						}
					}
				}
			}
		}
	}
	forms = append(forms,
		referenceForm{routeArtifactReferencesV1, "outgoing", "artifact outgoing"},
		referenceForm{routeArtifactReferencesV1, "referenced_by", "edges in artifact whole documents kind=mentions"},
	)
	requireTheRoutesQueries(t, kinds)
	return forms
}

// queryParameter is one parameter a /api/v2 query reads, by the name its query tag gives.
type queryParameter struct {
	name  string
	field reflect.StructField
}

// queryParameters is every parameter of the /api/v2 query type of, its embedded parts' included.
func queryParameters(of reflect.Type) []queryParameter {
	var parameters []queryParameter
	for index := range of.NumField() {
		field := of.Field(index)
		if field.Anonymous {
			parameters = append(parameters, queryParameters(field.Type)...)
			continue
		}
		if name, _, _ := strings.Cut(field.Tag.Get("query"), ","); name != "" {
			parameters = append(parameters, queryParameter{name, field})
		}
	}
	return parameters
}

// edgeStatementRecorder is a store.Queryer that records each statement and answers none, so a read
// stops at its first statement and a test reads what it would have sent.
type edgeStatementRecorder struct{ sent []string }

var errEdgeStatementRecorded = errors.New("recorded")

func (r *edgeStatementRecorder) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	r.sent = append(r.sent, sql)
	return nil, errEdgeStatementRecorded
}

func (r *edgeStatementRecorder) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	r.sent = append(r.sent, sql)
	return nil
}

// edgeStatement is the statement refs.Edges sends first for query, and whether it sends one
// starting with refs.EdgesTag at all: a kind no loader resolves sends none.
func edgeStatement(t *testing.T, query refs.Query) (string, bool) {
	t.Helper()
	recorder := &edgeStatementRecorder{}
	if _, err := refs.Edges(context.Background(), recorder, model.Actor{}, query); err != nil && !errors.Is(err, errEdgeStatementRecorded) {
		t.Fatalf("read %s %s: %v", query.Direction, query.Kind, err)
	}
	if len(recorder.sent) == 0 || !strings.HasPrefix(recorder.sent[0], refs.EdgesTag) {
		return "", false
	}
	return recorder.sent[0], true
}

// edgeProbeID is an id of the node kind form reads that names an item with blocks where the kind
// is an item's: a canonical uuid, the id every ask, comment and message carries.
func edgeProbeID(form string) string {
	if fields := strings.Fields(form); len(fields) > 2 && slices.Contains([]string{"ask", "comment", "message"}, fields[2]) || (len(fields) > 2 && fields[1] == "out" && fields[2] == "artifact") {
		return "00000000-0000-4000-8000-000000000000"
	}
	return "probe"
}

// edgeStatementKinds is every node kind the registry holds (refs.VisibilityKinds) whose edge
// read sends a statement, in both directions alike: a kind with no loader (supertag, attribute)
// sends none, and its read answers nothing. It also holds the statement of each kind's read with
// kinds to the two forms that name kinds: every edge kind the route takes sends the statement of
// kind=mentions or of kind=replies_to, so those two are every form a kind filter sends.
func edgeStatementKinds(t *testing.T) []string {
	t.Helper()
	var kinds []string
	for _, kind := range refs.VisibilityKinds() {
		_, in := edgeStatement(t, edgeFormQuery(t, "edges in "+kind, edgeProbeID("edges in "+kind), baseAnswerWindow{}))
		_, out := edgeStatement(t, edgeFormQuery(t, "edges out "+kind, edgeProbeID("edges out "+kind), baseAnswerWindow{}))
		if in != out {
			t.Errorf("the edge read of %s sends a statement in one direction and none in the other (in %v, out %v)", kind, in, out)
		}
		if !in {
			continue
		}
		kinds = append(kinds, kind)
		for _, direction := range []string{"in", "out"} {
			form := "edges " + direction + " " + kind
			named := map[string]bool{}
			for _, narrowing := range []string{"kind=mentions", "kind=replies_to"} {
				statement, _ := edgeStatement(t, edgeFormQuery(t, form+" "+narrowing, edgeProbeID(form), baseAnswerWindow{}))
				named[statement] = true
			}
			for _, edgeKind := range model.GraphEdgeKinds {
				query := edgeFormQuery(t, form+" kind="+edgeKind, edgeProbeID(form), baseAnswerWindow{})
				if statement, _ := edgeStatement(t, query); !named[statement] {
					t.Errorf("%s with kind=%s sends a statement neither kind=mentions nor kind=replies_to sends: name it as a form", form, edgeKind)
				}
			}
		}
	}
	return kinds
}

// referencesQuerySamples is a reference of each node kind a dispatch:// reference names, which
// the routes read with referencesQueryFor.
var referencesQuerySamples = map[string]string{
	"issue":         "dispatch://CORE-1",
	"artifact":      "dispatch://CORE-1/spec",
	"block":         "dispatch://CORE-1/spec#b-r1",
	"ask":           "dispatch://CORE-1/ask/00000000-0000-4000-8000-000000000000",
	"ask_block":     "dispatch://CORE-1/ask/00000000-0000-4000-8000-000000000000#b-b1",
	"comment":       "dispatch://CORE-1/comment/00000000-0000-4000-8000-000000000000",
	"comment_block": "dispatch://CORE-1/comment/00000000-0000-4000-8000-000000000000#b-b1",
	"message":       "dispatch://CORE-1/message/00000000-0000-4000-8000-000000000000",
	"message_block": "dispatch://CORE-1/message/00000000-0000-4000-8000-000000000000#b-b1",
	"component":     "dispatch://CORE/component/web",
	"constraint":    "dispatch://constraint/00000000-0000-4000-8000-000000000000",
	"interaction":   "dispatch://interaction/00000000-0000-4000-8000-000000000000",
	"lens":          "dispatch://lens/00000000-0000-4000-8000-000000000000",
	"lens_block":    "dispatch://lens/00000000-0000-4000-8000-000000000000#b-b1",
	"lens_kind":     "dispatch://lens_kind/pre-mortem",
	"result":        "dispatch://result/00000000-0000-4000-8000-000000000000",
	"risk":          "dispatch://risk/00000000-0000-4000-8000-000000000000",
}

// requireTheRoutesQueries holds the queries TestTheReferenceReadsAnswerAsTheBaseAnswers builds
// for each form (edgeFormQuery) to the ones the routes build (referencesQueryFor), for every node
// kind a dispatch:// reference names: the same kind, kinds and exclusions. A node kind of the
// store's own (graphstore.KindPerson and its siblings) has no address, and the route's rule
// leaves out nothing of its read; any other kind must have a sample here.
func requireTheRoutesQueries(t *testing.T, kinds []string) {
	t.Helper()
	store := []string{graphstore.KindPerson, graphstore.KindSession, graphstore.KindRole, graphstore.KindPage}
	for _, kind := range kinds {
		reference, addressed := referencesQuerySamples[kind]
		if !addressed {
			if !slices.Contains(store, kind) {
				t.Errorf("the node kind %s has no sample reference (referencesQuerySamples) and is none of the store's own kinds", kind)
			}
			for _, direction := range []string{"in", "out"} {
				if excluded := routeEdgeExclusions(direction, kind, nil); excluded != nil {
					t.Errorf("the %s read of the store's %s leaves out %q, which no route rule names", direction, kind, excluded)
				}
			}
			continue
		}
		for _, end := range []struct{ to, from, direction string }{{reference, "", "in"}, {"", reference, "out"}} {
			for _, narrowing := range []string{"", "mentions", "replies_to"} {
				routed, _, unknown, err := referencesQueryFor(end.to, end.from, narrowing, testOrigins)
				if err != nil || len(unknown) > 0 {
					t.Errorf("the route reads %s %s with kind %q: %v (unknown kinds %q)", end.direction, reference, narrowing, err, unknown)
					continue
				}
				form := "edges " + end.direction + " " + kind
				if narrowing != "" {
					form += " kind=" + narrowing
				}
				built := edgeFormQuery(t, form, routed.ID, baseAnswerWindow{})
				if routed.Kind != kind || routed.Direction != end.direction || !slices.Equal(routed.Kinds, built.Kinds) || !slices.Equal(routed.ExcludeKinds, built.ExcludeKinds) {
					t.Errorf("the route reads %s %s with kind %q as %+v, and the comparison builds %+v", end.direction, reference, narrowing, routed, built)
				}
			}
		}
	}
}

// referencesSizeReads is what the Phase M program reads, by route: each referencesSizeForm, read
// through its read, mapped to the forms of TestTheReferenceReadsAnswerAsTheBaseAnswers' table that
// send the same statements. A backlinks form is the table's form of its own name; an edge read,
// `edges <direction>` and its variant (sizeEdgeVariants), reads that form for every node kind its
// sample holds, which is every kind of the registry; and the document's references read reads its
// two reads.
func referencesSizeReads(t *testing.T) map[string]map[string]bool {
	t.Helper()
	kinds := refs.VisibilityKinds()
	read := map[string]map[string]bool{}
	reads := func(route string, forms ...string) {
		if read[route] == nil {
			read[route] = map[string]bool{}
		}
		for _, form := range forms {
			read[route][form] = true
		}
	}
	edgeReads := map[string]bool{sizeReadEdgesIn: true, sizeReadEdgesOut: true}
	for _, variant := range sizeEdgeVariants {
		edgeReads[sizeReadEdgesIn+" "+variant], edgeReads[sizeReadEdgesOut+" "+variant] = true, true
	}
	for _, form := range referencesSizeForms {
		switch {
		case form.read == sizeReadBacklinks || form.read == sizeReadBacklinksLatest || form.read == sizeReadBacklinksV2:
			reads(form.Route, form.Route+" "+form.Form)
		case edgeReads[form.read]:
			direction, variant, _ := strings.Cut(strings.TrimPrefix(form.read, "edges "), " ")
			for _, kind := range kinds {
				name := "edges " + direction + " " + kind
				if variant != "" {
					name += " " + variant
				}
				reads(form.Route, name)
			}
		case form.read == sizeReadArtifact:
			reads(form.Route, "artifact outgoing", "edges in artifact whole documents kind=mentions")
		default:
			t.Errorf("the Phase M form %s %s reads %q, which this inventory does not know", form.Route, form.Form, form.read)
		}
	}
	return read
}
