package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A risk's three texts - its heading, its early warning and its prevention - are markdown. The
// write's own 201 answer and the lens read answer each beside its display tree when, and only
// when, the request holds `Dispatch-Trees: 1`, and the lens read does so wherever it answers the
// risk's lens: on the node, in a chain, and as the node itself. The write stores each text's tree
// behind its commit, whether or not its caller asked for the trees. The tree is the one
// pmdoc.ReadForDisplay makes of exactly that text, and the emitted document declares each where
// the lens read carries it.
func TestARisksTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	linked := "dispatch://" + rig.issue
	asked := []writtenText{
		{"heading", "The **migration** locks the table."},
		{"early_warning", "Writes queue, as in [the spec](" + linked + "/spec)."},
		{"prevention", "Build the index *concurrently*, as " + linked + " asks."},
	}
	unasked := []writtenText{
		{"heading", "The *cache* goes cold."},
		{"early_warning", "Reads take **twice** as long."},
		{"prevention", "Warm it first, as [the spec](" + linked + "/spec) says."},
	}
	premortem := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
	lens := map[string]any{"lens": premortem.Address}
	riskRoute := "/api/v1/issues/" + rig.issue + "/risks"

	written := postTrees(t, rig.handler, riskRoute, bodyOf(lens, asked), true, http.StatusCreated)
	requireTextTrees(t, "the risk's 201 answer", written, "", asked, nil)
	requireNoTrees(t, "the risk's 201 answer", postTrees(t, rig.handler, riskRoute, bodyOf(lens, unasked), false, http.StatusCreated))
	for _, text := range slices.Concat(asked, unasked) {
		requireStoredTree(t, rig.database, "a risk's "+text.field, text.markdown)
	}
	// A lens the pre-mortem triggered puts the pre-mortem in a chain of the spec's read.
	rig.invoke(rig.spec, "botec", "alice", map[string]any{"triggered_by": premortem.Address})

	risks := [][]writtenText{asked, unasked}
	for _, read := range []struct {
		on    string
		lists []string
	}{
		{rig.spec, []string{"lenses.0.risks.", "chains.0.lenses.0.risks."}},
		{premortem.Address, []string{"lens.risks."}},
	} {
		target := "/api/v1/lenses?on=" + url.QueryEscape(read.on)
		carrying := treesRequest(t, rig.handler, target, true)
		for _, at := range read.lists {
			requireListTrees(t, "GET "+target, carrying, at, risks)
		}
		requireNoTrees(t, "GET "+target, treesRequest(t, rig.handler, target, false))
	}

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, text := range asked {
		requireTreeInAnswerSchema(t, document, "/api/v1/lenses", "lenses.0.risks.0."+text.field+"_tree")
	}
}

// A lens's verdict and each of its findings' texts are markdown. The lens create's and the
// finding write's own 201 answers, and the lens read, answer each beside its display tree when, and
// only when, the request holds `Dispatch-Trees: 1`, and the lens read the words of the lens's kind
// beside theirs too. Each write stores the tree of each text it wrote behind its commit, whether
// or not its caller asked for the trees. The tree is the one pmdoc.ReadForDisplay makes of exactly
// that text, and the emitted document declares each where the lens read carries it.
func TestALensesTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	linked := "dispatch://" + rig.issue
	verdict := "Keep **one** region, as [the spec](" + linked + "/spec) says."
	findings := []string{"A second region *doubles* the cost.", "Failover takes minutes, as " + linked + " found."}
	lensRoute := "/api/v1/issues/" + rig.issue + "/lenses"

	invoked := postTrees(t, rig.handler, lensRoute, map[string]any{
		"on": rig.spec, "kind": "trade-off", "verdict": verdict, "findings": findings,
	}, true, http.StatusCreated)
	requireTextTrees(t, "the lens's 201 answer", invoked, "", []writtenText{{"verdict", verdict}}, nil)
	requireListTrees(t, "the lens's 201 answer", invoked, "findings.", findingTexts(findings...))
	lens := decodeBody[lensInvoked](t, invoked)
	unaskedVerdict := "Measure *first*."
	requireNoTrees(t, "the second lens's 201 answer", postTrees(t, rig.handler, lensRoute, map[string]any{
		"on": rig.spec, "kind": "botec", "verdict": unaskedVerdict, "findings": []string{"The **p99** is unknown."},
	}, false, http.StatusCreated))

	findingRoute := "/api/v1/issues/" + rig.issue + nodePath("lens/"+lens.ID, "findings")
	added := []string{"The bill **doubles** too.", "And the *on-call* load, as " + linked + " says."}
	requireTextTrees(t, "the finding's 201 answer", postTrees(t, rig.handler, findingRoute, map[string]any{"text": added[0]}, true, http.StatusCreated),
		"", []writtenText{{"text", added[0]}}, nil)
	requireNoTrees(t, "the finding's 201 answer", postTrees(t, rig.handler, findingRoute, map[string]any{"text": added[1]}, false, http.StatusCreated))
	for _, text := range slices.Concat([]string{verdict, unaskedVerdict, "The **p99** is unknown."}, findings, added) {
		requireStoredTree(t, rig.database, "a lens's text", text)
	}

	target := "/api/v1/lenses?on=" + url.QueryEscape(rig.spec)
	read := treesRequest(t, rig.handler, target, true)
	requireTextTrees(t, "GET "+target, read, "lenses.0.", []writtenText{{"verdict", verdict}}, nil)
	requireTextTrees(t, "GET "+target, read, "lenses.0.kind.", []writtenText{{"words", lensKindWords(t, rig, "trade-off")}}, nil)
	requireListTrees(t, "GET "+target, read, "lenses.0.findings.", findingTexts(slices.Concat(findings, added)...))
	requireNoTrees(t, "GET "+target, treesRequest(t, rig.handler, target, false))

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, path := range []string{"lenses.0.verdict_tree", "lenses.0.kind.words_tree", "lenses.0.findings.0.text_tree"} {
		requireTreeInAnswerSchema(t, document, "/api/v1/lenses", path)
	}
}

// findingTexts is each of texts as the one text of a finding, under its field.
func findingTexts(texts ...string) [][]writtenText {
	findings := make([][]writtenText, len(texts))
	for index, text := range texts {
		findings[index] = []writtenText{{"text", text}}
	}
	return findings
}

// The pre-mortem conversion fills its lens's verdict and each risk's three texts from the
// document's own sections, so they are markdown. Its report answers each beside its display tree
// when, and only when, the request holds `Dispatch-Trees: 1`, a dry run's report as well as a
// conversion's. A conversion stores each text's tree behind its commit, whether or not its caller
// asked for the trees, and a dry run, which writes nothing, stores none. The lens read of the lens
// a conversion wrote then answers the same trees. Each is the tree pmdoc.ReadForDisplay makes of
// exactly that text.
func TestAConversionsLensAndRisksCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	parsed, err := parsePremortem(rig.capture.Document.Markdown)
	if err != nil {
		t.Fatalf("parse the captured pre-mortem: %v", err)
	}
	verdict := []writtenText{{"verdict", parsed.lensVerdict()}}
	risks := make([][]writtenText, len(parsed.risks))
	for index, risk := range parsed.risks {
		risks[index] = []writtenText{{"heading", risk.heading}, {"early_warning", risk.earlyWarning}, {"prevention", risk.prevention}}
	}
	written := slices.Concat(verdict, slices.Concat(risks...))
	// A second copy of the document, which a caller that asks for no trees converts.
	unasked := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "graph-premortem-unasked.md", rig.capture.Document.Markdown)
	convert := func(slug string, dryRun, trees bool) *httptest.ResponseRecorder {
		t.Helper()
		return postTrees(t, rig.handler, "/api/v1/issues/"+rig.issue+"/artifacts/"+slug+"/premortem-convert",
			map[string]any{"prevented_by": rig.premortemMap(), "dry_run": dryRun}, trees, http.StatusOK)
	}

	previewed := convert(rig.slug, true, true)
	requireTextTrees(t, "the dry run's report", previewed, "lens.", verdict, nil)
	requireListTrees(t, "the dry run's report", previewed, "risks.", risks)
	requireNoTrees(t, "the dry run's report", convert(rig.slug, true, false))
	for _, text := range written {
		if _, held := storedTreeOf(t, rig.database, text.markdown); held {
			t.Errorf("the dry run stored the tree of a %s %q, which it wrote nothing of", text.field, text.markdown)
		}
	}

	requireNoTrees(t, "the conversion's report", convert(unasked.Artifact.Slug, false, false))
	for _, text := range written {
		requireStoredTree(t, rig.database, "a converted "+text.field, text.markdown)
	}

	converted := convert(rig.slug, false, true)
	requireTextTrees(t, "the conversion's report", converted, "lens.", verdict, nil)
	requireListTrees(t, "the conversion's report", converted, "risks.", risks)
	lens := decodeBody[PremortemReport](t, converted).Lens.Address
	if lens == nil {
		t.Fatalf("the conversion names no lens: %s", converted.Body.String())
	}
	target := "/api/v1/lenses?on=" + url.QueryEscape(*lens)
	read := treesRequest(t, rig.handler, target, true)
	requireTextTrees(t, "GET "+target, read, "lens.", verdict, nil)
	requireListTrees(t, "GET "+target, read, "lens.risks.", risks)
	requireNoTrees(t, "GET "+target, treesRequest(t, rig.handler, target, false))
}

// A constraint's fields are markdown: a standard with its reference, or a measurement with its
// value and where it was taken. The constraint list, and the write's own 201 answer, carry each
// field the constraint holds beside its display tree when, and only when, the request holds
// `Dispatch-Trees: 1`; a field of the other shape, which the constraint holds none of, carries no
// tree. The write stores each field's tree behind its commit, whether or not its caller asked for
// the trees. The tree is the one pmdoc.ReadForDisplay makes of exactly that text, and the emitted
// document declares each on the constraint the list answers, which is the shape the write answers
// too (constraintRead).
func TestAConstraintsTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	linked := "dispatch://" + rig.issue
	standard := []writtenText{
		{"standard", "RFC **9110**"},
		{"reference", "section 9.2.2, as [the spec](" + linked + "/spec) cites it"},
	}
	measurement := []writtenText{
		{"measurement", "p99 *write* latency"},
		{"value", "**41** ms"},
		{"taken_where", "staging, in the run " + linked + " names"},
	}
	target := "/api/v1/issues/" + rig.issue + "/constraints"

	written := postTrees(t, rig.handler, target, bodyOf(nil, standard), true, http.StatusCreated)
	requireTextTrees(t, "the standard's 201 answer", written, "", standard, fieldsOf(measurement))
	requireNoTrees(t, "the measurement's 201 answer", postTrees(t, rig.handler, target, bodyOf(nil, measurement), false, http.StatusCreated))
	for _, text := range slices.Concat(standard, measurement) {
		requireStoredTree(t, rig.database, "a constraint's "+text.field, text.markdown)
	}

	listed := treesRequest(t, rig.handler, target, true)
	requireTextTrees(t, "GET "+target, listed, "constraints.0.", standard, fieldsOf(measurement))
	requireTextTrees(t, "GET "+target, listed, "constraints.1.", measurement, fieldsOf(standard))
	requireNoTrees(t, "GET "+target, treesRequest(t, rig.handler, target, false))

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, text := range slices.Concat(standard, measurement) {
		requireTreeInAnswerSchema(t, document, "/api/v1/issues/{key}/constraints", "constraints.0."+text.field+"_tree")
	}
}

// writtenText is one text field of a node and the markdown a test wrote into it.
type writtenText struct{ field, markdown string }

// fieldsOf is the field of each of texts.
func fieldsOf(texts []writtenText) []string {
	fields := make([]string, len(texts))
	for index, text := range texts {
		fields[index] = text.field
	}
	return fields
}

// bodyOf is a write's body: each member of fixed, and each of texts under its field.
func bodyOf(fixed map[string]any, texts []writtenText) map[string]any {
	body := make(map[string]any, len(fixed)+len(texts))
	maps.Copy(body, fixed)
	for _, text := range texts {
		body[text.field] = text.markdown
	}
	return body
}

// postTrees sends body to target as alice, with `Dispatch-Trees: 1` where trees is true, and
// answers the response, failing on any status but want.
func postTrees(t *testing.T, handler http.Handler, target string, body map[string]any, trees bool, want int) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, target, body, "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("POST %s %v (trees=%v): status=%d body=%s, want %d", target, body, trees, response.Code, response.Body.String(), want)
	}
	return response
}

// requireListTrees is requireTextTrees for each item of the list the answer holds under at, the
// item at index i holding the texts items[i], and no item past them.
func requireListTrees(t *testing.T, what string, answer *httptest.ResponseRecorder, at string, items [][]writtenText) {
	t.Helper()
	for index, texts := range items {
		requireTextTrees(t, what, answer, at+strconv.Itoa(index)+".", texts, nil)
	}
	if _, held := valueAt(t, answer, at+strconv.Itoa(len(items))); held {
		t.Errorf("%s holds more than the %d items written under %s: %s", what, len(items), at, answer.Body.String())
	}
}

// requireTextTrees fails unless the answer holds, under the path at, each of texts as it was
// written with the tree pmdoc.ReadForDisplay makes of exactly that text beside it, at
// `<field>_tree`, and null at each field of empty with no tree beside it.
func requireTextTrees(t *testing.T, what string, answer *httptest.ResponseRecorder, at string, texts []writtenText, empty []string) {
	t.Helper()
	for _, text := range texts {
		raw, held := valueAt(t, answer, at+text.field)
		var markdown string
		if !held || json.Unmarshal(raw, &markdown) != nil || markdown != text.markdown {
			t.Fatalf("%s carries %s at %s, want the text written there, %q: %s", what, raw, at+text.field, text.markdown, answer.Body.String())
		}
		got, held := valueAt(t, answer, at+text.field+"_tree")
		if !held {
			t.Errorf("%s carries no %s: %s", what, at+text.field+"_tree", answer.Body.String())
			continue
		}
		if want := sameShape(t, pmdoc.DisplayJSON(markdown, pmdoc.DisplayLatest)); !bytes.Equal(got, want) {
			t.Errorf("%s: %s is\n\t%s\nwant ReadForDisplay's tree of %q\n\t%s", what, at+text.field+"_tree", got, markdown, want)
		}
	}
	for _, field := range empty {
		if raw, _ := valueAt(t, answer, at+field); string(raw) != "null" {
			t.Fatalf("%s carries %s at %s, want null: %s", what, raw, at+field, answer.Body.String())
		}
		if tree, held := valueAt(t, answer, at+field+"_tree"); held {
			t.Errorf("%s carries %s beside a field that holds no text: %s", what, at+field+"_tree", tree)
		}
	}
}

// requireNoTrees fails unless the answer holds no key, at any depth, whose name ends in `_tree`:
// an answer to a caller that sent no `Dispatch-Trees: 1` carries no tree at all.
func requireNoTrees(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	var value any
	if err := json.Unmarshal(answer.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s %s: %v", what, answer.Body.String(), err)
	}
	if keys := treeKeys(value, ""); len(keys) > 0 {
		slices.Sort(keys)
		t.Errorf("%s without the header carries %v: %s", what, keys, answer.Body.String())
	}
}

// treeKeys is the path of every key of value, at any depth, whose name ends in `_tree`, dotted
// as valueAt reads one.
func treeKeys(value any, path string) []string {
	var found []string
	switch held := value.(type) {
	case map[string]any:
		for key, child := range held {
			at := key
			if path != "" {
				at = path + "." + key
			}
			if strings.HasSuffix(key, "_tree") {
				found = append(found, at)
			}
			found = append(found, treeKeys(child, at)...)
		}
	case []any:
		for index, child := range held {
			found = append(found, treeKeys(child, path+"."+strconv.Itoa(index))...)
		}
	}
	return found
}
