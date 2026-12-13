package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// premortemCapturePath is the capture of the graph pre-mortem of cybermonklabs/legion#3142, copied
// unchanged from that pull request's branch, from the repository root.
const premortemCapturePath = "packages/dispatch/e2e/fixtures/acme-1098-premortem.json"

// premortemCapture is what the capture records: the document's markdown, and the verdict and each
// risk's heading and section as its own capture read them.
type premortemCapture struct {
	Document struct {
		Markdown string `json:"markdown"`
	} `json:"document"`
	Verdict string `json:"verdict"`
	Risks   []struct {
		Index    int    `json:"index"`
		Title    string `json:"title"`
		Markdown string `json:"markdown"`
	} `json:"risks"`
}

func readPremortemCapture(t *testing.T) premortemCapture {
	t.Helper()
	raw := readRepositoryFile(t, repositoryRoot(t), premortemCapturePath)
	var capture premortemCapture
	if err := json.Unmarshal([]byte(raw), &capture); err != nil {
		t.Fatalf("decode the capture: %v", err)
	}
	if capture.Document.Markdown == "" || len(capture.Risks) == 0 {
		t.Fatalf("the capture holds no markdown or no risk: %d bytes, %d risks", len(capture.Document.Markdown), len(capture.Risks))
	}
	return capture
}

// TestTheParserReadsTheCapturedPremortem reads the captured pre-mortem's markdown and finds what
// the capture recorded of it: the verdict word for word, eleven risks numbered 0 to 10, each with
// the heading the capture names and the early warning and prevention its section holds, and the
// two closing sections word for word, which the lens's verdict carries after the document's own.
func TestTheParserReadsTheCapturedPremortem(t *testing.T) {
	t.Parallel()
	capture := readPremortemCapture(t)
	document, err := parsePremortem(capture.Document.Markdown, false)
	if err != nil {
		t.Fatalf("parse the captured pre-mortem: %v", err)
	}
	if document.verdict != capture.Verdict {
		t.Errorf("the verdict reads %q, want the capture's %q", document.verdict, capture.Verdict)
	}
	if len(document.risks) != 11 || len(capture.Risks) != 11 {
		t.Fatalf("the parser reads %d risks and the capture records %d, want eleven each", len(document.risks), len(capture.Risks))
	}
	for index, risk := range document.risks {
		recorded := capture.Risks[index]
		t.Logf("risk %d: %s", risk.number, risk.heading)
		if risk.number != index || recorded.Index != index {
			t.Errorf("risk %d is numbered %d, and the capture's %d, want %d", index, risk.number, recorded.Index, index)
		}
		if risk.heading != recorded.Title {
			t.Errorf("risk %d's heading reads %q, want the capture's %q", index, risk.heading, recorded.Title)
		}
		if risk.earlyWarning == "" || !strings.Contains(recorded.Markdown, "- **Early warning:** "+risk.earlyWarning+"\n") {
			t.Errorf("risk %d's early warning %q is not its section's item word for word", index, risk.earlyWarning)
		}
		if risk.prevention == "" || !strings.HasSuffix(recorded.Markdown, "- **Prevention:** "+risk.prevention) {
			t.Errorf("risk %d's prevention %q is not its section's last item word for word", index, risk.prevention)
		}
	}
	worldClass := "## What a world-class implementation looks like\n\n" + document.worldClass +
		"\n\n## The smallest first slice that proves the model\n\n"
	if !strings.HasPrefix(document.worldClass, "The pattern that works is **tuples as the internal log") ||
		!strings.HasSuffix(document.worldClass, "and a small set of named queries, each authorized per kind.") ||
		!strings.Contains(capture.Document.Markdown, worldClass) {
		t.Errorf("the first closing section is not the document's word for word: %q", document.worldClass)
	}
	if !strings.HasPrefix(document.firstSlice, "Two queries, one shared foundation;") ||
		!strings.HasSuffix(document.firstSlice, "neither cost a single breaking change to an agent.") ||
		!strings.HasSuffix(capture.Document.Markdown, "\n\n"+document.firstSlice+"\n") {
		t.Errorf("the second closing section is not the document's word for word: %q", document.firstSlice)
	}
	if want := capture.Verdict + "\n\n" + worldClass + document.firstSlice; document.lensVerdict() != want {
		t.Errorf("the lens's verdict reads %q, want the verdict and then both closing sections under their headings", document.lensVerdict())
	}

	t.Run("a section the document lacks is named", func(t *testing.T) {
		for _, missing := range []struct {
			cut   string
			names []string
		}{
			{"## Verdict (confidence: high)", []string{"## Verdict"}},
			{"## What a world-class implementation looks like", []string{"## What a world-class implementation looks like"}},
			{"- **Prevention:** additive only.", []string{"10", "**Prevention:**"}},
		} {
			_, err := parsePremortem(strings.Replace(capture.Document.Markdown, missing.cut, "Some prose.", 1), false)
			if err == nil || !graphstoretest.NamesAsAWord(err.Error(), missing.names...) {
				t.Errorf("the document without %q is refused %v, want it naming %q", missing.cut, err, missing.names)
			}
		}
	})
	t.Run("a heading inside a fenced code block is no heading", func(t *testing.T) {
		fenced := strings.Replace(capture.Document.Markdown, "## The ten ways it goes wrong",
			"```\n## Risk 11, a heading in code\n```\n\n## The ten ways it goes wrong", 1)
		read, err := parsePremortem(fenced, false)
		if err != nil || len(read.risks) != 11 {
			t.Fatalf("the document with a fenced heading reads %d risks (%v), want eleven", len(read.risks), err)
		}
	})
	t.Run("a heading inside a display formula is no heading in the math grammar alone", func(t *testing.T) {
		formula := strings.Replace(capture.Document.Markdown, "## The ten ways it goes wrong",
			"$$\n## Risk 11, a heading in a formula\n$$\n\n## The ten ways it goes wrong", 1)
		read, err := parsePremortem(formula, true)
		if err != nil || len(read.risks) != 11 {
			t.Fatalf("the document with a heading inside a formula reads %d risks (%v) in the math grammar, want eleven", len(read.risks), err)
		}
		if _, err := parsePremortem(formula, false); err == nil || !graphstoretest.NamesAsAWord(err.Error(), "11") {
			t.Errorf("the same document reads %v in the base grammar, want risk 11, a heading there, refused for want of its early warning", err)
		}
	})
	t.Run("a risk heading whose number strconv.Atoi cannot hold numbers no risk", func(t *testing.T) {
		const outOfRange = "999999999999999999999999999999999999"
		for _, heading := range []struct{ cut, with string }{
			{"## Risk 0,", "## Risk " + outOfRange + ","},
			{`### 1\.`, "### " + outOfRange + `\.`},
		} {
			markdown := strings.Replace(capture.Document.Markdown, heading.cut, heading.with, 1)
			for _, math := range []bool{false, true} {
				_, err := parsePremortem(markdown, math)
				if err == nil || !graphstoretest.NamesAsAWord(err.Error(), outOfRange, "numbers no risk") {
					t.Errorf("the document whose heading %q reads %q is refused %v in the grammar math %t names, want the heading numbering no risk",
						heading.cut, heading.with, err, math)
				}
			}
		}
	})
}

// A pre-mortem whose markdown starts with a byte order mark is read as the markdown without it, as
// the browser's reader drops the mark: the verdict's heading on the line behind the mark opens the
// verdict, and a fence there opens a code block whose heading is the code's own text, so both
// documents read as they do without the mark. A second mark is that line's first character, so
// the heading behind two marks is none and the document holds no verdict.
func TestTheParserReadsAPremortemBehindAByteOrderMark(t *testing.T) {
	t.Parallel()
	capture := readPremortemCapture(t)
	_, fromVerdict, found := strings.Cut(capture.Document.Markdown, "\n## Verdict")
	if !found {
		t.Fatal("the captured pre-mortem holds no line opening with \"## Verdict\"")
	}
	opensWithVerdict := "## Verdict" + fromVerdict
	for _, math := range []bool{false, true} {
		for _, markdown := range []string{
			opensWithVerdict,
			"```\n## Risk 11, a heading in code\n```\n\n" + opensWithVerdict,
		} {
			want, err := parsePremortem(markdown, math)
			if err != nil || len(want.risks) != 11 {
				t.Fatalf("the document opening with %.40q reads %d risks (%v), want eleven", markdown, len(want.risks), err)
			}
			got, err := parsePremortem("\ufeff"+markdown, math)
			if err != nil || got.verdict != want.verdict || got.worldClass != want.worldClass ||
				got.firstSlice != want.firstSlice || !slices.Equal(got.risks, want.risks) {
				t.Errorf("the document opening with %.40q behind a byte order mark reads %d risks (%v), want it read as without the mark",
					markdown, len(got.risks), err)
			}
		}
		if _, err := parsePremortem("\ufeff\ufeff"+opensWithVerdict, math); err == nil || !graphstoretest.NamesAsAWord(err.Error(), "## Verdict") {
			t.Errorf("the document behind two byte order marks is refused %v, want it naming %q", err, "## Verdict")
		}
	}
}

// premortemRig is the reasoning routes' issue (reasoningRig), its requirement r1 and its
// Verification document's checks k1 and k2, with a second issue of its project holding a
// Verification document of its own, and a pre-mortem document holding the capture's markdown on
// the first: what the conversion reads and points at.
type premortemRig struct {
	reasoningRig
	capture premortemCapture
	// otherIssue is the second issue's key.
	otherIssue string
	// slug is the pre-mortem's slug, refKey its store address, address its dispatch:// one and
	// documentID the id of its artifacts row.
	slug, refKey, address, documentID string
	// otherIssueCheck is a check of the second issue, a dispatch:// address, and each node id the
	// id a prevented_by tuple names its check by; otherIssueDocumentID is the id of the artifacts
	// row of the second issue's Verification document, which holds that check.
	otherIssueCheck, otherIssueDocumentID           string
	checkNode, secondCheckNode, otherIssueCheckNode string
}

func newPremortemRig(t *testing.T) premortemRig {
	t.Helper()
	rig := premortemRig{reasoningRig: newReasoningRig(t), capture: readPremortemCapture(t)}
	project := strings.Split(rig.issue, "-")[0]
	other := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": "The issue whose check a risk names",
		"spec": ":::requirement{#r9}\nEvery node kind has a predicate.\n:::\n",
	}, "alice")
	if other.Code != http.StatusCreated {
		t.Fatalf("create the second issue: status=%d body=%s", other.Code, other.Body.String())
	}
	rig.otherIssue = decodeBody[struct {
		Key string `json:"key"`
	}](t, other).Key
	_, rig.checkNode, _ = decodeNodeAddress(rig.check)
	_, rig.secondCheckNode, _ = decodeNodeAddress(rig.secondCheck)
	otherVerification := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.otherIssue, "verification.md",
		checkServing("k9", refs.BlockRef("dispatch://"+rig.otherIssue+"/spec", "r9")))
	rig.otherIssueCheck = refs.BlockRef("dispatch://"+rig.otherIssue+"/artifact/"+otherVerification.Artifact.Slug, "k9")
	rig.otherIssueCheckNode, rig.otherIssueDocumentID = otherVerification.Artifact.RefKey+"#k9", otherVerification.Artifact.ID
	premortem := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "graph-premortem.md", rig.capture.Document.Markdown)
	rig.slug, rig.refKey, rig.documentID = premortem.Artifact.Slug, premortem.Artifact.RefKey, premortem.Artifact.ID
	rig.address = "dispatch://" + rig.issue + "/artifact/" + rig.slug
	return rig
}

// otherProjectCheck is a check of an issue of a second project, FAR, in a Verification document
// of its own: its dispatch:// address, and the id a prevented_by tuple would name it by.
func (r premortemRig) otherProjectCheck() (address, node string) {
	r.t.Helper()
	issue := createInteractionIssue(r.t, r.handler, "FAR", "Another project's work",
		":::requirement{#r7}\nEvery project keeps its own checks.\n:::\n")
	verification := uploadDocument(r.t, r.handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkServing("k7", refs.BlockRef("dispatch://"+issue.Key+"/spec", "r7")))
	return refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+verification.Artifact.Slug, "k7"), verification.Artifact.RefKey + "#k7"
}

// premortemMap is a map of each of the document's eleven risks: risk 0 to both checks of the
// issue, risk 8 to the check of the second issue, and every other risk, risk 3 among them, to none.
func (r premortemRig) premortemMap() []PremortemEntry {
	entries := make([]PremortemEntry, 0, 11)
	for risk := range 11 {
		entry := PremortemEntry{Risk: risk, Checks: []string{}, Reason: fmt.Sprintf("No check of this tree covers risk %d.", risk)}
		switch risk {
		case 0:
			entry.Checks, entry.Reason = []string{r.check, r.secondCheck}, "Both checks fail a slice that ships nothing visible."
		case 8:
			entry.Checks, entry.Reason = []string{r.otherIssueCheck}, "The kind census fails a kind with no predicate."
		}
		entries = append(entries, entry)
	}
	return entries
}

// convert runs ConvertPremortem in a transaction of its own as the server's own credential, and
// commits it where it answered no error.
func (r premortemRig) convert(entries []PremortemEntry, dryRun bool) (PremortemReport, error) {
	r.t.Helper()
	ctx := context.Background()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		r.t.Fatalf("begin the conversion: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, events, err := ConvertPremortem(ctx, tx, PremortemConverter, PremortemConverter, r.issue, r.slug, entries, dryRun)
	if err != nil {
		return PremortemReport{}, err
	}
	retired := report.Lens.Address != nil && !report.AlreadyConverted
	if (!retired && len(events) != 0) || (retired && (len(events) != 1 || events[0].Type != model.DocumentRetiredEventType)) {
		r.t.Fatalf("the conversion answers the events %+v beside %+v, want the one document.retired of its retirement, and none where it retired nothing",
			events, report)
	}
	if err := tx.Commit(ctx); err != nil {
		r.t.Fatalf("commit the conversion: %v", err)
	}
	return report, nil
}

// storeCounts is every node and every tuple the store holds, which a conversion that writes nothing
// leaves as it found them.
func (r premortemRig) storeCounts() [2]int {
	r.t.Helper()
	var counts [2]int
	if err := r.database.Pool.QueryRow(context.Background(),
		`select (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).Scan(&counts[0], &counts[1]); err != nil {
		r.t.Fatalf("count the store's nodes and tuples: %v", err)
	}
	return counts
}

// retirements is the reason of each document.retired event of the document artifactID, in order.
func (r premortemRig) retirements(artifactID string) []string {
	r.t.Helper()
	reasons, err := readStrings(context.Background(), r.database.Pool, `
		select payload->>'reason' from events where type = $1 and payload->>'artifact_id' = $2 order by id
	`, model.DocumentRetiredEventType, artifactID)
	if err != nil {
		r.t.Fatalf("read the document.retired events of %s: %v", artifactID, err)
	}
	return reasons
}

// requireUnwritten fails r.t unless what, a conversion refused, left the store's nodes and tuples
// at before, moved the document's address nowhere, and left the document unretired and on the
// issue's list.
func (r premortemRig) requireUnwritten(what string, before [2]int) {
	r.t.Helper()
	if after := r.storeCounts(); after != before {
		r.t.Errorf("%s left %v nodes and tuples, want the %v it found", what, after, before)
	}
	if moved := r.current(graphstore.KindArtifact, r.refKey, graphstore.TupleMovedTo); len(moved) != 0 {
		r.t.Errorf("after %s the document's address moved to %v, want nowhere", what, moved)
	}
	if retirements := r.retirements(r.documentID); len(retirements) != 0 ||
		!slices.Contains(issueDocumentIDs(r.t, r.handler, r.issue), r.documentID) {
		r.t.Errorf("after %s the document holds the document.retired events %v, or left the issue's list; want it listed and none", what, retirements)
	}
}

// TestConvertPremortemWritesTheLensItsRisksAndTheirChecksOnce converts the captured pre-mortem.
// Every refusal of the map writes nothing; a dry run answers the lens, the eleven risks and their
// checks and writes nothing, the retirement among it; the conversion writes one lens of kind
// pre-mortem under the issue carrying the verdict and both closing sections, eleven risks flat
// under it in the order of their numbers with their headings, early warnings and preventions, the
// prevented_by tuples the map names - a check of another issue among them, and none for risk 3 -
// and one moved_to tuple from the document's address to the lens, and retires the document: it
// leaves the issue's document list, refuses new text 409 DOCUMENT_RETIRED naming its slug and its
// id, and holds one document.retired event whose reason names the lens. Its old address then
// answers the lens through GET /api/v1/references?to=, the closure of the issue whose comment
// cites that address holds the lens as its member, and the store census reads no difference and
// no unresolved far end. A second call finds that lens and writes nothing.
func TestConvertPremortemWritesTheLensItsRisksAndTheirChecksOnce(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	document, err := parsePremortem(rig.capture.Document.Markdown, false)
	if err != nil {
		t.Fatalf("parse the capture: %v", err)
	}
	before := rig.storeCounts()

	t.Run("each refusal of the map names its entry and writes nothing", func(t *testing.T) {
		withEntry := func(change func([]PremortemEntry) []PremortemEntry) []PremortemEntry {
			return change(rig.premortemMap())
		}
		unheld := "dispatch://" + rig.issue + "/artifact/verification-md#b-k404"
		// Each refusal is told by its entry and risk, and by what it names: the risks the document
		// holds, the entry that named a risk first, the check, the field. The refusal of a risk no
		// entry names is entry 0.
		for _, refused := range []struct {
			name        string
			entries     []PremortemEntry
			entry, risk int
			names       []string
		}{
			{"a risk the document does not hold", withEntry(func(entries []PremortemEntry) []PremortemEntry {
				return append(entries, PremortemEntry{Risk: 11, Checks: []string{}, Reason: "A risk the document lacks."})
			}), 12, 11, []string{"11", "0", "10"}},
			{"a number twice", withEntry(func(entries []PremortemEntry) []PremortemEntry {
				return append(entries, PremortemEntry{Risk: 4, Checks: []string{}, Reason: "Risk 4 again."})
			}), 12, 4, []string{"4", "5"}},
			{"a risk with no entry", withEntry(func(entries []PremortemEntry) []PremortemEntry {
				return slices.Delete(entries, 10, 11)
			}), 0, 10, nil},
			{"an address that names no block", withEntry(func(entries []PremortemEntry) []PremortemEntry {
				entries[2].Checks = []string{unheld}
				return entries
			}), 3, 2, []string{unheld}},
			{"a block that is no check", withEntry(func(entries []PremortemEntry) []PremortemEntry {
				entries[5].Checks = []string{rig.requirement}
				return entries
			}), 6, 5, []string{rig.requirement}},
			{"a blank reason", withEntry(func(entries []PremortemEntry) []PremortemEntry {
				entries[7].Reason = " "
				return entries
			}), 8, 7, []string{"reason"}},
			{"a check named twice", withEntry(func(entries []PremortemEntry) []PremortemEntry {
				entries[0].Checks = []string{rig.check, rig.check}
				return entries
			}), 1, 0, []string{rig.check}},
		} {
			_, err := rig.convert(refused.entries, false)
			t.Logf("%s: %v", refused.name, err)
			var mapError *PremortemMapError
			if !errors.As(err, &mapError) || mapError.Entry != refused.entry || mapError.Risk != refused.risk ||
				!graphstoretest.NamesAsAWord(mapError.Problem, refused.names...) {
				t.Errorf("%s is refused %v, want entry %d, risk %d, naming %q", refused.name, err, refused.entry, refused.risk, refused.names)
			}
			if after := rig.storeCounts(); after != before {
				t.Errorf("%s left %v nodes and tuples, want the %v it found", refused.name, after, before)
			}
		}
	})

	t.Run("a dry run answers what it would write and writes nothing", func(t *testing.T) {
		report, err := rig.convert(rig.premortemMap(), true)
		if err != nil {
			t.Fatalf("the dry run: %v", err)
		}
		t.Logf("the dry run: %s", report.Summary)
		if !report.DryRun || report.AlreadyConverted || report.Lens.Address != nil || report.Document.MovedTo != nil ||
			report.Document.Address != rig.address || report.Lens.Kind != graphstore.LensKindPreMortem ||
			report.Lens.Verdict == nil || *report.Lens.Verdict != document.lensVerdict() || len(report.Risks) != 11 {
			t.Fatalf("the dry run answers %+v", report)
		}
		if got := report.Risks[0].PreventedBy; !slices.Equal(got, []string{rig.check, rig.secondCheck}) {
			t.Errorf("the dry run's risk 0 is prevented by %v, want both checks", got)
		}
		if got := report.Risks[8].PreventedBy; !slices.Equal(got, []string{rig.otherIssueCheck}) {
			t.Errorf("the dry run's risk 8 is prevented by %v, want the second issue's check", got)
		}
		for _, risk := range report.Risks {
			if risk.Address != nil {
				t.Errorf("the dry run names risk %d at %s, an address nothing holds", risk.Number, *risk.Address)
			}
		}
		if after := rig.storeCounts(); after != before {
			t.Errorf("the dry run left %v nodes and tuples, want the %v it found", after, before)
		}
		if retirements := rig.retirements(report.Document.ID); len(retirements) != 0 ||
			!slices.Contains(issueDocumentIDs(t, rig.handler, rig.issue), report.Document.ID) {
			t.Errorf("after the dry run the document is listed %t and holds the document.retired events %v, want it listed and none",
				slices.Contains(issueDocumentIDs(t, rig.handler, rig.issue), report.Document.ID), retirements)
		}
	})

	createReferenceAPIComment(t, rig.handler, rig.otherIssue, "As "+rig.address+" warns.")
	report, err := rig.convert(rig.premortemMap(), false)
	if err != nil {
		t.Fatalf("convert the pre-mortem: %v", err)
	}
	t.Logf("the conversion: %s", report.Summary)
	if report.DryRun || report.AlreadyConverted || report.Lens.Address == nil || report.Document.MovedTo == nil ||
		*report.Document.MovedTo != *report.Lens.Address || len(report.Risks) != 11 {
		t.Fatalf("the conversion answers %+v", report)
	}
	lens := strings.TrimPrefix(*report.Lens.Address, "dispatch://"+graphstore.KindLens+"/")
	var verdict, visibility, state string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select attributes->>'`+graphstore.AttributeVerdict+`', visibility, state from graph_nodes where kind = $1 and id = $2
	`, graphstore.KindLens, lens).Scan(&verdict, &visibility, &state); err != nil {
		t.Fatalf("read the lens %s: %v", lens, err)
	}
	if verdict != document.lensVerdict() || !strings.HasPrefix(verdict, rig.capture.Verdict+"\n\n") ||
		!strings.Contains(verdict, "## What a world-class implementation looks like") ||
		!strings.Contains(verdict, "## The smallest first slice that proves the model") {
		t.Errorf("the lens's verdict reads %q, want the verdict and both closing sections", verdict)
	}
	if visibility != graphstore.VisibilityProject || state != graphstore.StateLive {
		t.Errorf("the lens is %s and %s, want project and live", visibility, state)
	}
	if got := rig.current(graphstore.KindLens, lens, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/" + graphstore.LensKindPreMortem}) {
		t.Errorf("the lens has kind %v, want lens_kind/pre-mortem", got)
	}
	if got := rig.current(graphstore.KindLens, lens, graphstore.TuplePartOf); !slices.Equal(got, []string{"issue/" + rig.issue}) {
		t.Errorf("the lens stands under %v, want the issue", got)
	}

	risks, err := readStrings(context.Background(), rig.database.Pool, `
		select from_id from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3 and from_kind = $4 order by seq
	`, graphstore.TuplePartOf, graphstore.KindLens, lens, graphstore.KindRisk)
	if err != nil {
		t.Fatalf("read the risks under the lens: %v", err)
	}
	if len(risks) != 11 {
		t.Fatalf("%d risks stand under the lens, want eleven", len(risks))
	}
	wantChecks := map[int][]string{
		0: {"block/" + rig.checkNode, "block/" + rig.secondCheckNode},
		8: {"block/" + rig.otherIssueCheckNode},
	}
	for index, id := range risks {
		parsed, answered := document.risks[index], report.Risks[index]
		if answered.Address == nil || *answered.Address != "dispatch://"+graphstore.KindRisk+"/"+id || answered.Number != index {
			t.Errorf("risk %d stands under the lens at %s, and the report names %+v", index, id, answered)
		}
		var heading, earlyWarning, prevention string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select attributes->>'`+graphstore.AttributeHeading+`', attributes->>'`+graphstore.AttributeEarlyWarning+`',
			       attributes->>'`+graphstore.AttributePrevention+`'
			from graph_nodes where kind = $1 and id = $2
		`, graphstore.KindRisk, id).Scan(&heading, &earlyWarning, &prevention); err != nil {
			t.Fatalf("read risk %d: %v", index, err)
		}
		if heading != rig.capture.Risks[index].Title || earlyWarning != parsed.earlyWarning || prevention != parsed.prevention {
			t.Errorf("risk %d holds %q, %q, %q, want its section's heading, early warning and prevention", index, heading, earlyWarning, prevention)
		}
		want := wantChecks[index]
		if want == nil {
			want = []string{}
		}
		slices.Sort(want)
		if got := rig.current(graphstore.KindRisk, id, graphstore.TuplePreventedBy); !slices.Equal(got, want) {
			t.Errorf("risk %d is prevented by %v, want %v", index, got, want)
		}
		if got := rig.current(graphstore.KindRisk, id, graphstore.TuplePartOf); !slices.Equal(got, []string{"lens/" + lens}) {
			t.Errorf("risk %d stands under %v, want the lens alone", index, got)
		}
	}
	if got := rig.current(graphstore.KindArtifact, rig.refKey, graphstore.TupleMovedTo); !slices.Equal(got, []string{"lens/" + lens}) {
		t.Errorf("the document's address moved to %v, want the lens", got)
	}

	if ids := issueDocumentIDs(t, rig.handler, rig.issue); slices.Contains(ids, report.Document.ID) {
		t.Errorf("the issue's document list is %v, which holds the converted document %s", ids, report.Document.ID)
	}
	ops := map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "More."}}, "summary": "edit"}
	requireRefusedNaming(t, "an edit of the converted document", dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+rig.issue+"/artifacts/"+rig.slug+"/edits", ops, "alice"), http.StatusConflict, "DOCUMENT_RETIRED", rig.slug, report.Document.ID)
	if retirements, want := rig.retirements(report.Document.ID), "converted into the pre-mortem lens "+*report.Lens.Address; len(retirements) != 1 || retirements[0] != want {
		t.Errorf("the converted document holds the document.retired events %q, want one whose reason is %q", retirements, want)
	}
	redirected := dispatchReferences(t, rig.handler, rig.address, "alice")
	if redirected.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?to=%s: status=%d body=%s", rig.address, redirected.Code, redirected.Body.String())
	}
	if node := decodeBody[model.GraphReferences](t, redirected).Node; node.Kind != graphstore.KindLens || node.ID != lens || node.Ref != *report.Lens.Address {
		t.Errorf("GET /api/v1/references?to=%s names %s %s (%s), want the lens %s", rig.address, node.Kind, node.ID, node.Ref, *report.Lens.Address)
	}
	closure := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.otherIssue+"/references", nil, "alice")
	if closure.Code != http.StatusOK {
		t.Fatalf("GET the closure of %s: status=%d body=%s", rig.otherIssue, closure.Code, closure.Body.String())
	}
	if members := decodeBody[model.IssueReferences](t, closure).Members; len(members) != 1 || members[0].Kind != graphstore.KindLens ||
		members[0].Address != *report.Lens.Address || members[0].Artifact.ID != report.Document.ID {
		t.Errorf("the closure of %s, whose comment cites %s, holds %+v; want the lens %s, the retired document beside it",
			rig.otherIssue, rig.address, members, *report.Lens.Address)
	}
	requireTheCensusAgreesOver(t, rig.database, "after the conversion")

	converted := rig.storeCounts()
	again, err := rig.convert(rig.premortemMap(), false)
	if err != nil {
		t.Fatalf("convert the pre-mortem again: %v", err)
	}
	t.Logf("the second call: %s", again.Summary)
	if !again.AlreadyConverted || again.Lens.Address == nil || *again.Lens.Address != *report.Lens.Address || len(again.Risks) != 0 {
		t.Errorf("the second call answers %+v, want the document already converted into %s", again, *report.Lens.Address)
	}
	if after := rig.storeCounts(); after != converted {
		t.Errorf("the second call left %v nodes and tuples, want the %v the conversion left", after, converted)
	}
}

// TestThePremortemRouteRefusesAnEntryNamingItsPosition calls the route with the eleven entries and
// one more for risk 11, which the document does not hold: 400 ARTIFACT_INPUT naming prevented_by,
// that entry by its position and its risk, and nothing written. An entry of the wrong type is
// refused naming its position and the member of the wrong type, an entry that leaves out a member
// naming its position, its risk and that member, and a body that is not JSON keeps 400
// INVALID_JSON. With the eleven entries and dry_run it answers the report and writes nothing.
func TestThePremortemRouteRefusesAnEntryNamingItsPosition(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	path := "/api/v1/issues/" + rig.issue + "/artifacts/" + rig.slug + "/premortem-convert"
	before := rig.storeCounts()

	withRisk11 := append(rig.premortemMap(), PremortemEntry{Risk: 11, Checks: []string{}, Reason: "A risk the document lacks."})
	requireRefusedNaming(t, "an entry for risk 11", dispatchRequest(t, rig.handler, http.MethodPost, path,
		map[string]any{"prevented_by": withRisk11}, "alice"),
		http.StatusBadRequest, "ARTIFACT_INPUT", "prevented_by", "12", "11")
	// Every refusal of an entry's shape holds the shape (premortemEntryShape), which names every
	// member, so each test below reads the member the refusal names outside the shape: a mistyped
	// member after it, a member left out before it.
	mistyped := []any{map[string]any{"risk": 0, "checks": []string{}, "reason": "None."}, map[string]any{"risk": "x", "checks": []string{}, "reason": "None."}}
	wrongType := requireRefusedNaming(t, "an entry whose risk is no number", dispatchRequest(t, rig.handler, http.MethodPost, path,
		map[string]any{"prevented_by": mistyped}, "alice"),
		http.StatusBadRequest, "ARTIFACT_INPUT", "prevented_by", "2", "risk")
	if named, cause, found := strings.Cut(wrongType.Error, premortemEntryShape); !found ||
		!graphstoretest.NamesAsAWord(named, "2") || !graphstoretest.NamesAsAWord(cause, "risk") {
		t.Fatalf("an entry whose risk is no number is refused %q, want the entry 2 named before the entry's shape and the member risk after it", wrongType.Error)
	}
	// An entry without its checks is refused naming the entry by its position and its risk, and the
	// member it leaves out.
	missing := requireRefusedNaming(t, "an entry without its checks", dispatchRequest(t, rig.handler, http.MethodPost, path,
		map[string]any{"prevented_by": []any{map[string]any{"risk": 3, "reason": "None."}}}, "alice"),
		http.StatusBadRequest, "ARTIFACT_INPUT", "prevented_by", "1", "3", "checks")
	if named, _, found := strings.Cut(missing.Error, premortemEntryShape); !found || !graphstoretest.NamesAsAWord(named, "1", "3", "checks") {
		t.Fatalf("an entry without its checks is refused %q, want the entry 1, its risk 3 and the member checks named before the entry's shape", missing.Error)
	}
	notJSON := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"prevented_by": [`))
	notJSON.Header.Set("Content-Type", "application/json")
	notJSON.Header.Set("X-Dispatch-User", "alice")
	answered := httptest.NewRecorder()
	rig.handler.ServeHTTP(answered, notJSON)
	requireRefusedNaming(t, "a body that is not JSON", answered, http.StatusBadRequest, "INVALID_JSON")
	if after := rig.storeCounts(); after != before {
		t.Errorf("the refused calls left %v nodes and tuples, want the %v they found", after, before)
	}

	previewed := dispatchRequest(t, rig.handler, http.MethodPost, path,
		map[string]any{"prevented_by": rig.premortemMap(), "dry_run": true}, "alice")
	if previewed.Code != http.StatusOK {
		t.Fatalf("the dry run: status=%d body=%s", previewed.Code, previewed.Body.String())
	}
	report := decodeBody[PremortemReport](t, previewed)
	if !report.DryRun || len(report.Risks) != 11 || report.Lens.Address != nil ||
		!slices.Equal(report.Risks[8].PreventedBy, []string{rig.otherIssueCheck}) || len(report.Risks[3].PreventedBy) != 0 {
		t.Errorf("the dry run answers %+v", report)
	}
	if after := rig.storeCounts(); after != before {
		t.Errorf("the dry run left %v nodes and tuples, want the %v it found", after, before)
	}
}

// TestAConversionMapNamingACheckOfAnotherProjectWritesNothing maps risk 5 to a check of another
// project than the issue's (spec requirement r-premortem-nodes): the conversion is
// refused, in a dry run as in a real one, through the function and through its route, with 400
// INVALID_POINTER naming the entry, risk 5, the check by its address and both projects, and the
// store holds no node or tuple of it - no lens, no risk, no prevented_by, no moved_to - and the
// document stays listed and unretired.
func TestAConversionMapNamingACheckOfAnotherProjectWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	foreign, _ := rig.otherProjectCheck()
	entries := rig.premortemMap()
	entries[5].Checks, entries[5].Reason = []string{foreign}, "A check of another project."
	names := []string{graphstore.TuplePreventedBy, foreign, "RSN", "FAR"}
	path := "/api/v1/issues/" + rig.issue + "/artifacts/" + rig.slug + "/premortem-convert"
	before := rig.storeCounts()
	for _, dryRun := range []bool{true, false} {
		name := fmt.Sprintf("the conversion with dry run %t", dryRun)
		_, err := rig.convert(entries, dryRun)
		t.Logf("%s: %v", name, err)
		var mapError *PremortemMapError
		if !errors.As(err, &mapError) || !errors.Is(err, graphstore.ErrInvalidPointer) || mapError.Entry != 6 || mapError.Risk != 5 ||
			!graphstoretest.NamesAsAWord(err.Error(), names...) {
			t.Errorf("%s is refused %v, want the store's refusal of entry 6, risk 5, naming %q", name, err, names)
		}
		rig.requireUnwritten(name, before)

		name = fmt.Sprintf("the route with dry_run %t", dryRun)
		requireRefusedNaming(t, name, dispatchRequest(t, rig.handler, http.MethodPost, path,
			map[string]any{"prevented_by": entries, "dry_run": dryRun}, "alice"), http.StatusBadRequest, "INVALID_POINTER",
			append([]string{"6", "5"}, names...)...)
		rig.requireUnwritten(name, before)
	}
}

// TestAConversionCutsByTheStampAndWritesEachCutInTheInputGrammar converts pre-mortems whose
// versions are stamped in one grammar on builds that write the other, and in one grammar on both
// sides. A base-stamped `$x$` converted on a build that creates math is stored escaped and reads as
// text there. A formula of a math-stamped version, converted on a build that creates no math, and a
// code block whose language is math, of a base-stamped or a math-stamped version, converted on a
// build that creates math, which reads such a fence as a formula, are refused naming their section,
// in a dry run as in a real one, and nothing is written and the document stays listed. So are a
// math-stamped version the math grammar's parser refuses, which the base grammar's line scan
// would convert, and, on a build that creates math, a base-stamped version whose verdict a
// heading inside a typed block cuts to `:::decision{#d1}\nCosts $5.`, which does not read on its
// own. A math-stamped version converted on a build that creates math keeps a display formula
// holding the line `## Verdict` inside its section, byte for byte: inside the verdict, which the
// lens's verdict carries, and inside risk 0's section, whose early warning and prevention follow
// it. A display formula in a list item of such a version's verdict ends inside that item, so the
// headings after it still cut risk 0 and the closing sections.
func TestAConversionCutsByTheStampAndWritesEachCutInTheInputGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process's creation policy.
	rig := premortemRig{reasoningRig: newReasoningRig(t)}
	entries := []PremortemEntry{{Risk: 0, Checks: []string{}, Reason: "No check of this tree covers risk 0."}}
	const (
		worldClass   = "A plan that holds."
		firstSlice   = "One call."
		earlyWarning = "The cost grows."
		prevention   = "Price it first."
		items        = "- **Early warning:** " + earlyWarning + "\n- **Prevention:** " + prevention
		formula      = "$$\n## Verdict\nx^2\n$$"
	)
	// premortemOf is a pre-mortem whose verdict is verdict, whose one risk, risk 0, holds risk, and
	// whose closing sections are worldClass and firstSlice.
	premortemOf := func(verdict, risk string) string {
		return "# Pre-mortem\n\n## " + premortemVerdictHeading + " (confidence: high)\n\n" + verdict +
			"\n\n## Risk 0, the price\n\n" + risk + "\n\n## " + premortemWorldClassHeading + "\n\n" + worldClass +
			"\n\n## " + premortemFirstSliceHeading + "\n\n" + firstSlice + "\n"
	}
	priced := premortemOf("The plan holds.", "- **Early warning:** The cost reads $x$ a day.\n- **Prevention:** Price it first.")
	coded := premortemOf("The cost is:\n\n```math\nx^2\n```", items)
	// converting is the rig converting the document uploaded, for t.
	converting := func(t *testing.T, uploaded uploadedArtifact) premortemRig {
		document := rig
		document.reasoningRig.t = t
		document.slug, document.refKey, document.documentID = uploaded.Artifact.Slug, uploaded.Artifact.RefKey, uploaded.Artifact.ID
		document.address = "dispatch://" + rig.issue + "/artifact/" + uploaded.Artifact.Slug
		return document
	}
	// stamped uploads markdown as the document name of the rig's issue, on the build t runs on,
	// stamps its version stamp, and answers the rig converting that document for t.
	stamped := func(t *testing.T, name, markdown string, stamp int) premortemRig {
		t.Helper()
		uploaded := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, name, markdown)
		stampVersion(t, rig.database, uploaded.Artifact.ID, uploaded.Version.Number, &stamp)
		return converting(t, uploaded)
	}
	// storedAs uploads a pre-mortem as the document name, as stamped does, then stores markdown as
	// its version, stamped stamp (storeVersionAs): bytes an upload refuses or writes otherwise, as a
	// build of that stamp's renderer could have stored them.
	storedAs := func(t *testing.T, name, markdown string, stamp int) premortemRig {
		t.Helper()
		uploaded := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, name, premortemOf("The plan holds.", items))
		storeVersionAs(t, rig.database, uploaded.Artifact.ID, uploaded.Version.Number, markdown, &stamp)
		return converting(t, uploaded)
	}
	// refused converts document, in a dry run and in a real one, and fails unless each is refused
	// with a PremortemDocumentError naming each of names, and the conversions wrote nothing and left
	// the document listed (requireUnwritten).
	refused := func(t *testing.T, document premortemRig, names ...string) {
		t.Helper()
		before := document.storeCounts()
		for _, dryRun := range []bool{true, false} {
			_, err := document.convert(entries, dryRun)
			t.Logf("the conversion with dry run %t: %v", dryRun, err)
			var refusal *PremortemDocumentError
			if !errors.As(err, &refusal) || refusal.Missing || !graphstoretest.NamesAsAWord(refusal.Problem, names...) {
				t.Errorf("the conversion with dry run %t answers %v, want a PremortemDocumentError naming %q", dryRun, err, names)
			}
		}
		document.requireUnwritten("the refused conversions", before)
	}
	// convertsWithMath uploads, on a build that creates math, a math-stamped pre-mortem whose
	// verdict is verdict and whose risk 0 holds risk, converts it there, and fails unless the lens's
	// verdict is verdict followed by the closing sections and risk 0 holds earlyWarning and
	// prevention. It answers the conversion's report.
	convertsWithMath := func(t *testing.T, name, verdict, risk string) PremortemReport {
		t.Helper()
		defer pmdoc.CreateStagedForTest()()
		document := stamped(t, name, premortemOf(verdict, risk), pmdoc.MathRendererVersion)
		report, err := document.convert(entries, false)
		if err != nil {
			t.Fatalf("convert the math-stamped pre-mortem on a build that creates math: %v", err)
		}
		want := premortem{verdict: verdict, worldClass: worldClass, firstSlice: firstSlice}.lensVerdict()
		if report.Lens.Address == nil || report.Lens.Verdict == nil || *report.Lens.Verdict != want {
			t.Fatalf("the conversion answers %+v, want the lens whose verdict is %q", report, want)
		}
		if len(report.Risks) != 1 || report.Risks[0].EarlyWarning != earlyWarning || report.Risks[0].Prevention != prevention {
			t.Errorf("the conversion answers the risks %+v, want risk 0 with the early warning %q and the prevention %q",
				report.Risks, earlyWarning, prevention)
		}
		return report
	}

	t.Run("a base-stamped $x$ converted on a build that creates math is stored escaped and reads as text", func(t *testing.T) {
		document := stamped(t, "priced-base.md", priced, pmdoc.RendererVersion)
		defer pmdoc.CreateStagedForTest()()
		report, err := document.convert(entries, false)
		if err != nil {
			t.Fatalf("convert the base-stamped pre-mortem on a build that creates math: %v", err)
		}
		if len(report.Risks) != 1 || report.Risks[0].Address == nil || report.Lens.Address == nil {
			t.Fatalf("the conversion answers %+v, want one risk and the lens, each at its address", report)
		}
		const escaped = `The cost reads \$x\$ a day.`
		var stored string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select attributes->>'`+graphstore.AttributeEarlyWarning+`' from graph_nodes where kind = $1 and id = $2
		`, graphstore.KindRisk, strings.TrimPrefix(*report.Risks[0].Address, "dispatch://"+graphstore.KindRisk+"/")).Scan(&stored); err != nil {
			t.Fatalf("read risk 0's early warning: %v", err)
		}
		if stored != escaped || report.Risks[0].EarlyWarning != escaped {
			t.Errorf("risk 0's early warning is stored %q and answered %q, want %q, the version's text written in the math grammar",
				stored, report.Risks[0].EarlyWarning, escaped)
		}
		lens := treesRequest(t, rig.handler, "/api/v1/lenses?on="+url.QueryEscape(*report.Lens.Address), true)
		tree, held := valueAt(t, lens, "lens.risks.0.early_warning_tree")
		if !held {
			t.Fatalf("the lens read carries no tree of risk 0's early warning: %s", lens.Body.String())
		}
		requireDollarTree(t, tree, false)
	})

	t.Run("a math-stamped formula converted on a build that creates no math is refused", func(t *testing.T) {
		refused(t, stamped(t, "priced-math.md", priced, pmdoc.MathRendererVersion), "formula", "early warning", "risk 0")
	})

	t.Run("a base-stamped math-language code block converted on a build that creates math is refused", func(t *testing.T) {
		document := stamped(t, "coded-base.md", coded, pmdoc.RendererVersion)
		defer pmdoc.CreateStagedForTest()()
		refused(t, document, "code block", "math", "verdict")
	})

	t.Run("a display formula holding the line ## Verdict stays inside its section", func(t *testing.T) {
		report := convertsWithMath(t, "bounded.md", "The cost is bounded:\n\n"+formula, formula+"\n\n"+items)
		var stored string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select attributes->>'`+graphstore.AttributeVerdict+`' from graph_nodes where kind = $1 and id = $2
		`, graphstore.KindLens, strings.TrimPrefix(*report.Lens.Address, "dispatch://"+graphstore.KindLens+"/")).Scan(&stored); err != nil {
			t.Fatalf("read the lens's verdict: %v", err)
		}
		if stored != *report.Lens.Verdict {
			t.Errorf("the lens's verdict is stored %q, want %q, the verdict's formula whole", stored, *report.Lens.Verdict)
		}
	})

	t.Run("a display formula in a list item keeps the headings after it", func(t *testing.T) {
		convertsWithMath(t, "listed-formula.md", "- $$\n  x\n  $$", items)
	})

	t.Run("a math-stamped version the math grammar's parser refuses is refused", func(t *testing.T) {
		// The base grammar's line scan parses no block, so it would convert this version.
		document := storedAs(t, "future-block.md",
			premortemOf("The plan holds.\n\n:::future_block{#f1}\nA block of a later build.\n:::", items), pmdoc.MathRendererVersion)
		refused(t, document, "grammar cannot read it", "future_block")
	})

	t.Run("a base-stamped cut that does not read alone, converted on a build that creates math, is refused", func(t *testing.T) {
		// The heading of risk 0 stands inside the decision block, whose closing line comes after
		// it, so the line scan cuts the verdict there, to a typed block no line closes.
		document := storedAs(t, "cut-decision.md", premortemOf(":::decision{#d1}\nCosts $5.", items+"\n:::"), pmdoc.RendererVersion)
		defer pmdoc.CreateStagedForTest()()
		refused(t, document, "verdict", "cannot be read on its own in its version's grammar", "unclosed")
	})

	t.Run("a math-stamped math-language code block converted on a build that creates math is refused", func(t *testing.T) {
		document := stamped(t, "coded-math.md", coded, pmdoc.MathRendererVersion)
		defer pmdoc.CreateStagedForTest()()
		refused(t, document, "code block", "math", "verdict")
	})
}

// premortemReadError passes a panic of pmdoc's (pmdoc.ErrPanic) on as no refusal of the document,
// which writePremortemConvertError answers as writeHandlerError answers a fault, an internal error,
// and any other error as the refusal writePremortemConvertError answers 400 ARTIFACT_INPUT, saying
// the refusal's problem words and the error.
func TestPremortemReadErrorPassesAPanicOnAsA500AndARefusalAsA400(t *testing.T) {
	t.Parallel()
	source := premortemSource{address: "dispatch://ACME-1/artifact/premortem", version: 3}
	const problem = "cannot be converted on this build"
	panicked := fmt.Errorf("%w: reading markdown: boom", pmdoc.ErrPanic)
	for _, test := range []struct {
		name string
		err  error
		// status and code are the answer, and says is what its error text holds.
		status int
		code   apicode.Code
		says   []string
	}{
		{
			name:   "a panic, wrapped as a stage wraps it",
			err:    fmt.Errorf("%s: %w", "the verdict", panicked),
			status: http.StatusInternalServerError, code: apicode.InternalError, says: []string{"internal server error"},
		},
		{
			name:   "a refusal",
			err:    errors.New("refused"),
			status: http.StatusBadRequest, code: apicode.ArtifactInput, says: []string{problem, "refused"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := premortemReadError(source, test.err, problem)
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/ACME-1/artifacts/premortem/premortem-convert", nil)
			(&server{}).writePremortemConvertError(response, request, err)
			code, text := refusalOf(t, response)
			if response.Code != test.status || code != test.code.V1Name() {
				t.Errorf("the route answers %v with %d %s %q, want %d %s", err, response.Code, code, text, test.status, test.code.V1Name())
			}
			for _, says := range test.says {
				if !strings.Contains(text, says) {
					t.Errorf("the route answers %v with %q, want it to say %q", err, text, says)
				}
			}
		})
	}
}
