package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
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
	document, err := parsePremortem(capture.Document.Markdown)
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
			_, err := parsePremortem(strings.Replace(capture.Document.Markdown, missing.cut, "Some prose.", 1))
			if err == nil || !graphstoretest.NamesAsAWord(err.Error(), missing.names...) {
				t.Errorf("the document without %q is refused %v, want it naming %q", missing.cut, err, missing.names)
			}
		}
	})
	t.Run("a heading inside a fenced code block is no heading", func(t *testing.T) {
		fenced := strings.Replace(capture.Document.Markdown, "## The ten ways it goes wrong",
			"```\n## Risk 11, a heading in code\n```\n\n## The ten ways it goes wrong", 1)
		read, err := parsePremortem(fenced)
		if err != nil || len(read.risks) != 11 {
			t.Fatalf("the document with a fenced heading reads %d risks (%v), want eleven", len(read.risks), err)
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
	for _, markdown := range []string{
		opensWithVerdict,
		"```\n## Risk 11, a heading in code\n```\n\n" + opensWithVerdict,
	} {
		want, err := parsePremortem(markdown)
		if err != nil || len(want.risks) != 11 {
			t.Fatalf("the document opening with %.40q reads %d risks (%v), want eleven", markdown, len(want.risks), err)
		}
		got, err := parsePremortem("\ufeff" + markdown)
		if err != nil || got.verdict != want.verdict || got.worldClass != want.worldClass ||
			got.firstSlice != want.firstSlice || !slices.Equal(got.risks, want.risks) {
			t.Errorf("the document opening with %.40q behind a byte order mark reads %d risks (%v), want it read as without the mark",
				markdown, len(got.risks), err)
		}
	}
	if _, err := parsePremortem("\ufeff\ufeff" + opensWithVerdict); err == nil || !graphstoretest.NamesAsAWord(err.Error(), "## Verdict") {
		t.Errorf("the document behind two byte order marks is refused %v, want it naming %q", err, "## Verdict")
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

// convert tests ConvertPremortem directly in a store-owned transaction.
// Dry runs must refuse Commit by name, not merely error.
func (r premortemRig) convert(entries []PremortemEntry, dryRun bool) (PremortemReport, error) {
	r.t.Helper()
	ctx := context.Background()
	if dryRun {
		ctx = store.WithRollbackOnly(ctx)
	}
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
	if err := tx.Commit(ctx); dryRun {
		if !errors.Is(err, store.ErrRollbackOnly) {
			r.t.Fatalf("commit the dry run: %v; want ErrRollbackOnly", err)
		}
	} else if err != nil {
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
	document, err := parsePremortem(rig.capture.Document.Markdown)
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
	unchanged := func(name string) {
		t.Helper()
		if after := rig.storeCounts(); after != before {
			t.Errorf("%s left %v nodes and tuples, want the %v it found", name, after, before)
		}
		if moved := rig.current(graphstore.KindArtifact, rig.refKey, graphstore.TupleMovedTo); len(moved) != 0 {
			t.Errorf("after %s the document's address moved to %v, want nowhere", name, moved)
		}
		if retirements := rig.retirements(rig.documentID); len(retirements) != 0 ||
			!slices.Contains(issueDocumentIDs(t, rig.handler, rig.issue), rig.documentID) {
			t.Errorf("after %s the document holds the document.retired events %v, or left the issue's list; want it listed and none", name, retirements)
		}
	}

	for _, dryRun := range []bool{true, false} {
		name := fmt.Sprintf("the conversion with dry run %t", dryRun)
		_, err := rig.convert(entries, dryRun)
		t.Logf("%s: %v", name, err)
		var mapError *PremortemMapError
		if !errors.As(err, &mapError) || !errors.Is(err, graphstore.ErrInvalidPointer) || mapError.Entry != 6 || mapError.Risk != 5 ||
			!graphstoretest.NamesAsAWord(err.Error(), names...) {
			t.Errorf("%s is refused %v, want the store's refusal of entry 6, risk 5, naming %q", name, err, names)
		}
		unchanged(name)

		name = fmt.Sprintf("the route with dry_run %t", dryRun)
		requireRefusedNaming(t, name, dispatchRequest(t, rig.handler, http.MethodPost, path,
			map[string]any{"prevented_by": entries, "dry_run": dryRun}, "alice"), http.StatusBadRequest, "INVALID_POINTER",
			append([]string{"6", "5"}, names...)...)
		unchanged(name)
	}
}

// premortemProofContext marks only the conversion's statements, not the fixture's
// background work or the concurrent risk assertion.
type premortemProofContext struct{}

type premortemPlanTrace struct {
	explaintest.BatchRecorder
	mu         sync.Mutex
	queries    []string
	beforeLock func()
}

type premortemPlanSnapshot struct {
	statements []string
	opens      [][]store.GraphNode
	documents  [][]string
	modes      [][]string
	late       []store.GraphNode
}

func (p *premortemPlanTrace) snapshot() premortemPlanSnapshot {
	p.mu.Lock()
	snapshot := premortemPlanSnapshot{statements: slices.Clone(p.queries)}
	p.mu.Unlock()
	for _, statement := range p.Statements() {
		snapshot.statements = append(snapshot.statements, statement.SQL)
		if strings.Contains(statement.SQL, "public.graph_tx_open(") {
			kinds, ids := statement.Args[3].([]string), statement.Args[4].([]string)
			nodes := make([]store.GraphNode, len(kinds))
			for index := range kinds {
				nodes[index] = store.GraphNode{Kind: kinds[index], ID: ids[index]}
			}
			snapshot.opens = append(snapshot.opens, nodes)
			snapshot.documents = append(snapshot.documents, slices.Clone(statement.Args[1].([]string)))
			snapshot.modes = append(snapshot.modes, slices.Clone(statement.Args[2].([]string)))
		}
		if strings.Contains(statement.SQL, "public.graph_tx_lock_nodes(") {
			kinds, ids := statement.Args[0].([]string), statement.Args[1].([]string)
			for index := range kinds {
				snapshot.late = append(snapshot.late, store.GraphNode{Kind: kinds[index], ID: ids[index]})
			}
		}
	}
	return snapshot
}

func (p *premortemPlanTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(premortemProofContext{}) == nil {
		return ctx
	}
	p.mu.Lock()
	p.queries = append(p.queries, data.SQL)
	var hook func()
	if strings.Contains(data.SQL, "public.owner_lock(") {
		hook = p.beforeLock
		p.beforeLock = nil
	}
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	return ctx
}

func (p *premortemPlanTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if ctx.Value(premortemProofContext{}) != nil {
		return p.BatchRecorder.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

// premortemEveryAttemptTrace runs change before the first owner lock of every attempt of a
// conversion, each attempt being a transaction of its own begun under the conversion's context,
// so each attempt's locked reread meets a changed plan. change runs on the conversion's own
// goroutine, before the attempt holds any lock, as premortemPlanTrace.beforeLock does.
type premortemEveryAttemptTrace struct {
	mu       sync.Mutex
	armed    bool
	attempts int
	change   func()
}

func (p *premortemEveryAttemptTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(premortemProofContext{}) == nil {
		return ctx
	}
	p.mu.Lock()
	var change func()
	switch {
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(data.SQL)), "begin"):
		p.armed = true
	case p.armed && strings.Contains(data.SQL, "public.owner_lock("):
		p.armed = false
		p.attempts++
		change = p.change
	}
	p.mu.Unlock()
	if change != nil {
		change()
	}
	return ctx
}

func (p *premortemEveryAttemptTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

// attempted is how many attempts reached their first owner lock.
func (p *premortemEveryAttemptTrace) attempted() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempts
}

func premortemProofStore(t *testing.T, rig premortemRig, trace *premortemPlanTrace) (*store.Store, uint32) {
	t.Helper()
	database := storetest.TracedStore(t, storetest.SingleConnection(t, rig.database), trace)
	var pid uint32
	if err := database.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return database, pid
}

// The shared assertion binds every conversion batch to the open's identity through
// its PostgreSQL xid. Protocol 0 must not publish a position or link any tuple.
func requirePremortemIdentity(t *testing.T, rig premortemRig, report PremortemReport, writer string, declared []store.GraphNode) {
	t.Helper()
	ctx := t.Context()
	if report.Lens.Address == nil || len(report.Risks) != 11 {
		t.Fatalf("conversion did not report its lens and eleven risks: %+v", report)
	}
	lens := strings.TrimPrefix(*report.Lens.Address, "dispatch://lens/")
	var identity, xid, foundWriter string
	var protocol int
	if err := rig.database.Pool.QueryRow(ctx, `
		select t.id::text, t.xid::text, coalesce(t.person_id, t.service), t.protocol
		from graph_node_heads h join graph_transactions t on t.xid = h.locked_xid
		where h.kind = 'lens' and h.id = $1
	`, lens).Scan(&identity, &xid, &foundWriter, &protocol); err != nil {
		t.Fatalf("conversion has no declared lens identity: %v", err)
	}
	if foundWriter != writer || protocol != 0 {
		t.Fatalf("conversion writer=%q protocol=%d; want %q and 0", foundWriter, protocol, writer)
	}
	var identities, positions, linked, outside, events int
	if err := rig.database.Pool.QueryRow(ctx, `
		select
			(select count(*) from graph_transactions where xid = $1::xid8),
			(select count(*) from graph_commit_positions where transaction_id = $2::uuid),
			(select count(*) from graph_tuple_transactions a join graph_tuples g using (seq)
			 where g.xmin::text::bigint = ($1::text::bigint % 4294967296)),
			((select count(*) from graph_tuples g
			  where g.xmin::text::bigint = ($1::text::bigint % 4294967296)
			  and not exists (select 1 from graph_node_heads h
				 where h.kind = g.from_kind and h.id = g.from_id and h.locked_xid = $1::xid8))
			 + (select count(*) from graph_nodes n
			    where n.xmin::text::bigint = ($1::text::bigint % 4294967296)
			    and not exists (select 1 from graph_node_heads h
				   where h.kind = n.kind and h.id = n.id and h.locked_xid = $1::xid8))),
			(select count(*) from graph_transaction_events where transaction_id = $2::uuid)
	`, xid, identity).Scan(&identities, &positions, &linked, &outside, &events); err != nil {
		t.Fatal(err)
	}
	if identities != 1 || positions != 0 || linked != 0 || outside != 0 || events != 0 {
		t.Fatalf("identity=%s identities=%d positions=%d linked=%d undeclared writes=%d linked events=%d",
			identity, identities, positions, linked, outside, events)
	}
	var retirements int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from events where type=$1 and payload->>'artifact_id'=$2
			and xmin::text::bigint=($3::text::bigint % 4294967296)
	`, model.DocumentRetiredEventType, rig.documentID, xid).Scan(&retirements); err != nil || retirements != 1 {
		t.Fatalf("conversion retirement did not use its one identity: events=%d, %v", retirements, err)
	}
	expected := []store.GraphNode{{Kind: graphstore.KindArtifact, ID: rig.refKey}, {Kind: graphstore.KindLens, ID: lens}}
	for _, risk := range report.Risks {
		if risk.Address == nil {
			t.Fatalf("conversion did not report risk %d's stored address", risk.Number)
		}
		expected = append(expected, store.GraphNode{Kind: graphstore.KindRisk, ID: strings.TrimPrefix(*risk.Address, "dispatch://risk/")})
	}
	if writer == "alice" {
		expected = append(expected, store.GraphNode{Kind: graphstore.KindPerson, ID: "alice"})
	}
	for _, node := range declared {
		if !slices.Contains(expected, node) {
			expected = append(expected, node)
		}
	}
	for _, node := range expected {
		var held, sameWrite bool
		if err := rig.database.Pool.QueryRow(ctx, `
			select exists (select 1 from graph_node_heads where kind=$1 and id=$2 and locked_xid=$3::xid8),
				exists (select 1 from graph_tuples where from_kind=$1 and from_id=$2
					and xmin::text::bigint=($3::text::bigint % 4294967296))
		`, node.Kind, node.ID, xid).Scan(&held, &sameWrite); err != nil {
			t.Fatal(err)
		}
		// Author rows may already carry identical facts, so restating one
		// need not append another tuple. Its head must still be declared and held.
		mustAppend := node.Kind == graphstore.KindArtifact || node.Kind == graphstore.KindLens || node.Kind == graphstore.KindRisk
		if !held || (mustAppend && !sameWrite) || (declared != nil && !slices.Contains(declared, node)) {
			t.Fatalf("conversion batch node %+v: held=%t same identity=%t declared=%t", node, held, sameWrite, slices.Contains(declared, node))
		}
	}
}

func TestAConversionPlansItsWholeTransactionBeforeItsFirstLock(t *testing.T) {
	t.Parallel()
	t.Run("union-before-first-lock", func(t *testing.T) {
		rig := newPremortemRig(t)
		registerEarlierBuildProcess(t, rig.database)
		// The rig's own work (each upload's document settlement, its detached, statistics and
		// document-service work) ends before the fixture takes its holders: a writer of the rig
		// that held an issue's owner lock would otherwise stand between the conversion and them.
		// The earlier build's registration above is one autocommit insert, done by now.
		awaitSettledDocuments(t, rig.database)
		t.Logf("union fixture: rig filed, earlier build registered, rig work drained")
		trace := new(premortemPlanTrace)
		database, pid := premortemProofStore(t, rig, trace)
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), premortemProofContext{}, true))
		defer cancel()
		owner, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer owner.Rollback(context.Background())
		checkOwner := store.IssueOwner(rig.otherIssue)
		if err := store.LockOwner(t.Context(), owner, checkOwner); err != nil {
			t.Fatal(err)
		}
		legacyOwner, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer legacyOwner.Rollback(context.Background())
		if tag, err := legacyOwner.Exec(t.Context(), `select 1 from issues where key=$1 for no key update`, rig.issue); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("hold the legacy issue-owner row: rows=%d err=%v", tag.RowsAffected(), err)
		}
		holder, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		// The advisory owner, legacy owner row and source graph node have
		// separate holders. No graph open may precede either owner phase.
		if tag, err := holder.Exec(t.Context(), `select 1 from graph_nodes where kind=$1 and id=$2 for no key update`,
			graphstore.KindArtifact, rig.refKey); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("hold the source graph-node row: rows=%d err=%v", tag.RowsAffected(), err)
		}
		t.Logf("union fixture: holders taken: check owner on backend %d, legacy owner row on backend %d, graph-node row on backend %d; the conversion runs on backend %d",
			owner.Conn().PgConn().PID(), legacyOwner.Conn().PgConn().PID(), holder.Conn().PgConn().PID(), pid)
		type answer struct {
			report PremortemReport
			err    error
		}
		done := make(chan answer, 1)
		exited := make(chan struct{})
		defer func() {
			cancel()
			_ = owner.Rollback(context.Background())
			_ = holder.Rollback(context.Background())
			_ = legacyOwner.Rollback(context.Background())
			<-exited
		}()
		// On a failure this runs before the rollbacks above, while the holders still hold: it names
		// what the conversion waits for, each backend that blocks it with its activity and granted
		// locks, and each issue's owner-lock holder with what that holder waits for
		// (readIssueOwnerLockHolder, storetest.LockWaitsOf), so a stop names its blocker.
		defer func() {
			if !t.Failed() {
				return
			}
			ctx := context.Background()
			diagnose, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Logf("union diagnostics: begin the reading: %v", err)
				return
			}
			defer diagnose.Rollback(ctx)
			waits, err := storetest.LockWaitsOf(ctx, diagnose, pid)
			t.Logf("union diagnostics: conversion backend %d waits for: %s (read error: %v)", pid, waits, err)
			rows, err := diagnose.Query(ctx, `
				select a.pid, coalesce(a.state, ''), coalesce(a.query, ''),
					coalesce((select string_agg(format('%s %s', l.locktype, l.mode), '; ' order by l.locktype, l.mode)
						from pg_locks l where l.pid = a.pid and l.granted), 'no lock')
				from pg_stat_activity a where a.pid = any(pg_blocking_pids($1))`, pid)
			if err != nil {
				t.Logf("union diagnostics: read the conversion's blockers: %v", err)
			} else {
				for rows.Next() {
					var blocker int32
					var state, query, granted string
					if err := rows.Scan(&blocker, &state, &query, &granted); err != nil {
						t.Logf("union diagnostics: read a blocker: %v", err)
						break
					}
					t.Logf("union diagnostics: blocker backend %d, state %q, query %q, holds: %s", blocker, state, query, granted)
				}
				rows.Close()
			}
			for _, issue := range []string{rig.issue, rig.otherIssue} {
				holding := readIssueOwnerLockHolder(t, rig.database, issue)
				if holding == nil {
					t.Logf("union diagnostics: no backend holds issue %s's owner lock", issue)
					continue
				}
				waits, err := storetest.LockWaitsOf(ctx, diagnose, uint32(holding.pid))
				t.Logf("union diagnostics: issue %s's owner lock is held by %s, which waits for: %s (read error: %v)", issue, holding, waits, err)
			}
		}()
		actor := model.Actor{Kind: "user", ID: "alice", Proven: true}
		go func() {
			defer close(exited)
			report, _, err := RunPremortemConversion(ctx, database.Pool, actor, actor, rig.issue, rig.slug, rig.premortemMap(), false)
			done <- answer{report, err}
		}()
		t.Logf("union fixture: conversion started; waiting for it to queue behind the check owner")
		if answer, early := storetest.WaitForQueuedBehind(t, owner, pid, done); early {
			t.Fatalf("conversion returned before its check's owner lock: %v", answer.err)
		}
		var ownerWait bool
		var ownerTransaction string
		var earlyGraphLocks []string
		if err := owner.QueryRow(t.Context(), `
			select exists (select 1 from pg_locks
				where pid=$1 and database=(select oid from pg_database where datname=current_database())
				and locktype='advisory' and classid=$2::oid and objid=hashtext($3)::oid and objsubid=2
				and not granted and pg_backend_pid()=any(pg_blocking_pids(pid))),
				(select virtualtransaction from pg_locks where pid=$1 and locktype='virtualxid' and granted),
				array(select distinct relation::regclass::text || ' ' || mode from pg_locks
					where pid=$1 and database=(select oid from pg_database where datname=current_database())
					and relation in ('graph_document_gates'::regclass, 'graph_node_heads'::regclass, 'graph_transactions'::regclass)
					and mode <> 'AccessShareLock' and granted order by 1)
		`, pid, store.OwnerLockNamespace, checkOwner.LockKey()).Scan(&ownerWait, &ownerTransaction, &earlyGraphLocks); err != nil {
			t.Fatal(err)
		}
		if !ownerWait {
			t.Fatalf("conversion backend %d did not wait directly on the held check-owner advisory lock", pid)
		}
		if len(earlyGraphLocks) != 0 {
			t.Fatalf("conversion opened graph before owner/domain locks: backend=%d locks=%v", pid, earlyGraphLocks)
		}
		if opens := trace.snapshot().opens; len(opens) != 0 {
			t.Fatalf("conversion sent a graph open before owner/domain locks: %v", opens)
		}
		if err := owner.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Logf("union fixture: check owner released; waiting for the conversion to queue behind the legacy owner row")
		if answer, early := storetest.WaitForQueuedBehind(t, legacyOwner, pid, done); early {
			t.Fatalf("conversion returned before its legacy owner-row lock: %v", answer.err)
		}
		var legacyWait bool
		var legacyGraphLocks int
		if err := legacyOwner.QueryRow(t.Context(), `
			select exists (select 1 from pg_locks w join pg_locks h using (transactionid)
				where w.pid=$1 and w.locktype='transactionid' and not w.granted
				and h.pid=pg_backend_pid() and h.locktype='transactionid' and h.mode='ExclusiveLock' and h.granted
				and pg_backend_pid()=any(pg_blocking_pids(w.pid))),
				(select count(*) from pg_locks
				 where pid=$1 and database=(select oid from pg_database where datname=current_database())
				 and relation in ('graph_document_gates'::regclass, 'graph_node_heads'::regclass, 'graph_transactions'::regclass)
				 and mode <> 'AccessShareLock' and granted)
		`, pid).Scan(&legacyWait, &legacyGraphLocks); err != nil {
			t.Fatal(err)
		}
		if !legacyWait || legacyGraphLocks != 0 || len(trace.snapshot().opens) != 0 {
			t.Fatalf("conversion opened graph before legacy owner/domain locks: waits=%t graph locks=%d opens=%v",
				legacyWait, legacyGraphLocks, trace.snapshot().opens)
		}
		if err := legacyOwner.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Logf("union fixture: legacy owner row released; waiting for the conversion to queue behind the graph-node row")
		if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
			t.Fatalf("conversion returned before its first graph-node row lock: %v", answer.err)
		}
		var nodeWait, openedBeforeLock bool
		var nodeTransaction, nodeXID string
		if err := holder.QueryRow(t.Context(), `
			select exists (select 1 from pg_locks w join pg_locks h using (transactionid)
				where w.pid=$1 and w.locktype='transactionid' and not w.granted
				and h.pid=pg_backend_pid() and h.locktype='transactionid' and h.mode='ExclusiveLock' and h.granted
				and pg_backend_pid()=any(pg_blocking_pids(w.pid))),
				(select virtualtransaction from pg_locks where pid=$1 and locktype='virtualxid' and granted),
				coalesce((select transactionid::text from pg_locks where pid=$1 and locktype='transactionid' and mode='ExclusiveLock' and granted), ''),
				exists (select 1 from pg_locks
					where pid=$1 and database=(select oid from pg_database where datname=current_database())
					and relation='graph_transactions'::regclass and mode='RowExclusiveLock' and granted)
				and exists (select 1 from pg_locks
					where pid=$1 and database=(select oid from pg_database where datname=current_database())
					and relation='graph_node_heads'::regclass and mode='RowExclusiveLock' and granted)
				and exists (select 1 from pg_locks
					where pid=$1 and database=(select oid from pg_database where datname=current_database())
					and relation='graph_document_gates'::regclass and mode='RowShareLock' and granted)
		`, pid).Scan(&nodeWait, &nodeTransaction, &nodeXID, &openedBeforeLock); err != nil {
			t.Fatal(err)
		}
		if !nodeWait || nodeTransaction != ownerTransaction {
			t.Fatalf("conversion did not advance the same transaction from owner to graph-node hold: backend=%d owner=%s node=%s waits=%t",
				pid, ownerTransaction, nodeTransaction, nodeWait)
		}
		// The backend is waiting inside the node-row statement, so the earlier
		// open has finished, not merely reached a query-start trace callback.
		held := trace.snapshot()
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		result := testwait.Receive(t, "the conversion after its graph-node row lock is released", done)
		if result.err != nil {
			t.Fatalf("conversion failed: %v", result.err)
		}
		if !openedBeforeLock {
			t.Fatal("conversion had no identity and complete held set before its first graph-node row lock")
		}
		snapshot := trace.snapshot()
		if len(held.opens) != 1 || len(snapshot.opens) != 1 || len(snapshot.late) != 0 {
			t.Fatalf("conversion opens before row lock=%d total=%d late nodes=%v; want one complete open", len(held.opens), len(snapshot.opens), snapshot.late)
		}
		if !slices.Equal(snapshot.documents[0], []string{rig.refKey}) || !slices.Equal(snapshot.modes[0], []string{"shared"}) {
			t.Fatalf("conversion gates=%v modes=%v; want source shared", snapshot.documents, snapshot.modes)
		}
		requirePremortemIdentity(t, rig, result.report, "alice", snapshot.opens[0])
		var sameXID bool
		lens := strings.TrimPrefix(*result.report.Lens.Address, "dispatch://lens/")
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select exists (select 1 from graph_node_heads h join graph_transactions t on t.xid=h.locked_xid
				where h.kind='lens' and h.id=$1 and t.xid::text::bigint % 4294967296 = $2::bigint)
		`, lens, nodeXID).Scan(&sameXID); err != nil || !sameXID {
			t.Fatalf("conversion identity did not commit the xid held at its first graph-node row lock: xid=%s same=%t err=%v", nodeXID, sameXID, err)
		}
	})
	t.Run("retracted-risks-changed", func(t *testing.T) {
		rig := newPremortemRig(t)
		held := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "premortem-with-a-check.md",
			rig.capture.Document.Markdown+"\n:::check{#pm9}\nThe conversion retires this check.\n:::\n")
		rig.slug, rig.refKey, rig.documentID = held.Artifact.Slug, held.Artifact.RefKey, held.Artifact.ID
		check := refs.BlockRef("dispatch://"+rig.issue+"/artifact/"+rig.slug, "pm9")
		lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", map[string]any{"verdict": "An existing risk."})
		trace := new(premortemPlanTrace)
		database, _ := premortemProofStore(t, rig, trace)
		var risk string
		trace.beforeLock = func() {
			response := rig.post("/risks", map[string]any{
				"lens": lens.Address, "heading": "Added after the unlocked read", "early_warning": "The plan changes.",
				"prevention": "Read the risks again under the owner lock.", "prevented_by": check,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("add the concurrent risk: status=%d body=%s", response.Code, response.Body.String())
			}
			risk = decodeBody[riskWritten](t, response).ID
		}
		ctx := context.WithValue(t.Context(), premortemProofContext{}, true)
		report, _, err := RunPremortemConversion(ctx, database.Pool, PremortemConverter, PremortemConverter,
			rig.issue, rig.slug, rig.premortemMap(), false)
		if err != nil {
			t.Fatalf("replanned conversion failed: %v", err)
		}
		node := store.GraphNode{Kind: graphstore.KindRisk, ID: risk}
		snapshot := trace.snapshot()
		if risk == "" || len(snapshot.opens) != 2 || slices.Contains(snapshot.opens[0], node) || !slices.Contains(snapshot.opens[1], node) {
			t.Fatalf("risk=%q plans=%v; want one aborted plan followed by a plan declaring the new risk", risk, snapshot.opens)
		}
		if pointers := rig.current(graphstore.KindRisk, risk, graphstore.TuplePreventedBy); len(pointers) != 0 {
			t.Fatalf("replanned retirement left the new risk prevented by %v", pointers)
		}
		var committed int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from graph_transactions where service='system:premortem-convert'`).Scan(&committed); err != nil || committed != 1 {
			t.Fatalf("aborted and replanned conversion left %d identities: %v", committed, err)
		}
		requirePremortemIdentity(t, rig, report, "system:premortem-convert", snapshot.opens[1])
	})
	// A plan that changes in every attempt answers 409 STATE_CONTENDED with Retry-After: 1 and
	// writes nothing, as the state route and the document removal do (replanned).
	t.Run("retracted-risks-change-in-every-attempt", func(t *testing.T) {
		rig := newPremortemRig(t)
		held := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "premortem-with-a-check.md",
			rig.capture.Document.Markdown+"\n:::check{#pm9}\nThe conversion retires this check.\n:::\n")
		rig.slug, rig.refKey, rig.documentID = held.Artifact.Slug, held.Artifact.RefKey, held.Artifact.ID
		check := refs.BlockRef("dispatch://"+rig.issue+"/artifact/"+rig.slug, "pm9")
		lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", map[string]any{"verdict": "An existing risk."})
		trace := &premortemEveryAttemptTrace{change: func() {
			response := rig.post("/risks", map[string]any{
				"lens": lens.Address, "heading": "Added after the unlocked read", "early_warning": "The plan changes.",
				"prevention": "Read the risks again under the owner lock.", "prevented_by": check,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Errorf("add the concurrent risk: status=%d body=%s", response.Code, response.Body.String())
			}
		}}
		deps := rig.deps
		deps.Store = storetest.TracedStore(t, rig.database, trace)
		handler, _ := oneConnectionHandler(t, deps)
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/artifacts/"+rig.slug+"/premortem-convert",
			map[string]any{"prevented_by": rig.premortemMap()}, "alice")
		request = request.WithContext(context.WithValue(request.Context(), premortemProofContext{}, true))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		requireStateContended(t, response)
		if attempts := trace.attempted(); attempts != statePlanAttempts {
			t.Fatalf("the conversion made %d attempts; want %d", attempts, statePlanAttempts)
		}
		if retirements := rig.retirements(rig.documentID); len(retirements) != 0 {
			t.Fatalf("the refused conversion left the document.retired events %v; want none", retirements)
		}
		if moved := rig.current(graphstore.KindArtifact, rig.refKey, graphstore.TupleMovedTo); len(moved) != 0 {
			t.Fatalf("the refused conversion moved the document's address to %v; want nowhere", moved)
		}
	})
	for _, surface := range []string{"route", "command"} {
		t.Run(surface, func(t *testing.T) {
			rig := newPremortemRig(t)
			report := premortemSurface(t, rig, surface, false)
			writer := "alice"
			if surface == "command" {
				writer = "system:premortem-convert"
			}
			requirePremortemIdentity(t, rig, report, writer, nil)
		})
	}
	t.Run("fault-controls", func(t *testing.T) {
		if raceEnabled {
			t.Skip("fault builds run in api_norace_counted_test")
		}
		premortemFaultBuild(t, "helpers-declare-independently", "union-before-first-lock", "node lens/")
		premortemFaultBuild(t, "graph-open-before-owners", "union-before-first-lock", "conversion opened graph before owner/domain locks")
		premortemFaultBuild(t, "skip-retraction-reread", "retracted-risks-changed", "node risk/")
	})
}

func premortemSurface(t *testing.T, rig premortemRig, surface string, dry bool) PremortemReport {
	t.Helper()
	if surface == "route" {
		response := dispatchRequest(t, rig.handler, http.MethodPost,
			"/api/v1/issues/"+rig.issue+"/artifacts/"+rig.slug+"/premortem-convert",
			map[string]any{"prevented_by": rig.premortemMap(), "dry_run": dry}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("route conversion failed: status=%d body=%s", response.Code, response.Body.String())
		}
		return decodeBody[PremortemReport](t, response)
	}
	stdout, stderr, err := premortemCommand(t, rig, rig.premortemMap(), dry)
	if err != nil {
		t.Fatalf("command conversion failed: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	var report PremortemReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("command report: %v\n%s", err, stdout)
	}
	return report
}

func premortemCommand(t *testing.T, rig premortemRig, entries []PremortemEntry, dry bool) (string, string, error) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch-premortem", Dir: "../../../cmd/dispatch"})
	var mapping strings.Builder
	for _, entry := range entries {
		checks := strings.Join(entry.Checks, " ")
		if checks == "" {
			checks = "none"
		}
		fmt.Fprintf(&mapping, "%d\t%s\t%s\n", entry.Risk, checks, entry.Reason)
	}
	file := filepath.Join(t.TempDir(), "prevented-by.tsv")
	if err := os.WriteFile(file, []byte(mapping.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"premortem-convert", "--issue", rig.issue, "--artifact", rig.slug, "--prevented-by", file}
	if dry {
		args = append(args, "--dry-run")
	}
	command := exec.CommandContext(testwait.Context(t), binary, args...)
	command.Dir = testcheckout.Dir(t)
	command.Env = append(os.Environ(), "DATABASE_URL="+rig.database.Pool.Config().ConnString())
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	return stdout.String(), stderr.String(), err
}

// Counts include protocol side tables, retirements and events, not just the lens
// and risks. The notification barrier below checks room-removal announcements.
func premortemEffects(t *testing.T, rig premortemRig) [8]int64 {
	t.Helper()
	var counts [8]int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from graph_nodes), (select count(*) from graph_tuples),
			(select count(*) from graph_transactions), (select count(*) from graph_node_heads),
			(select count(*) from graph_commit_positions), (select count(*) from graph_tuple_transactions),
			(select count(*) from artifact_retirements), (select count(*) from events)
	`).Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4], &counts[5], &counts[6], &counts[7]); err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestADryRunConvertsInARollbackOnlyTransaction(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"route", "command"} {
		t.Run(surface+"-dry-run", func(t *testing.T) {
			rig := newPremortemRig(t)
			// Listen before the dry run, then put a notification after it on the
			// same database. Seeing the barrier proves that no earlier committed
			// room-removal announcement was skipped by an immediate empty poll.
			listener, err := pgx.ConnectConfig(t.Context(), rig.database.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close(t.Context())
			if _, err := listener.Exec(t.Context(), "listen dispatch_doc_removed; listen premortem_proof_barrier"); err != nil {
				t.Fatal(err)
			}
			trace := new(premortemPlanTrace)
			if surface == "route" {
				database, _ := premortemProofStore(t, rig, trace)
				handler, _, _ := newTestServer(t, testServerOptions{store: database})
				rig.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), premortemProofContext{}, true)))
				})
			}
			before := premortemEffects(t, rig)
			report := premortemSurface(t, rig, surface, true)
			if !report.DryRun || report.Lens.Address != nil || report.Document.MovedTo != nil ||
				report.Lens.Verdict == nil || len(report.Risks) != 11 {
				t.Fatalf("dry-run report=%+v", report)
			}
			for _, risk := range report.Risks {
				if risk.Address != nil {
					t.Fatalf("dry run names a stored risk: %+v", risk)
				}
			}
			if surface == "route" {
				snapshot := trace.snapshot()
				if len(snapshot.opens) != 1 {
					t.Fatalf("route dry run did not open its real graph transaction: %v", snapshot.opens)
				}
				if !slices.Contains(snapshot.statements, "begin isolation level read committed") {
					t.Fatalf("route dry run did not begin at READ COMMITTED: %v", snapshot.statements)
				}
				for _, statement := range snapshot.statements {
					if statement == "commit" || strings.Contains(statement, "graph_tx_seal(") || strings.Contains(statement, "savepoint") {
						t.Fatalf("route dry run sent a commit, seal or savepoint: %s", statement)
					}
				}
			}
			if after := premortemEffects(t, rig); after != before {
				t.Fatalf("dry run committed effects: before=%v after=%v", before, after)
			}
			if !slices.Contains(issueDocumentIDs(t, rig.handler, rig.issue), rig.documentID) || len(rig.retirements(rig.documentID)) != 0 {
				t.Fatal("dry run retired the document or published a retirement")
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `select pg_notify('premortem_proof_barrier', $1)`, rig.documentID); err != nil {
				t.Fatal(err)
			}
			for {
				notification, err := listener.WaitForNotification(testwait.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				if notification.Channel == "premortem_proof_barrier" && notification.Payload == rig.documentID {
					break
				}
				if notification.Channel == "dispatch_doc_removed" && notification.Payload == rig.documentID {
					t.Fatal("dry run committed a room-removal announcement")
				}
			}
			// A write-only pointer rule must still run. This check of another
			// project is rejected by the real write, not just by map parsing.
			foreign, _ := rig.otherProjectCheck()
			entries := rig.premortemMap()
			entries[0].Checks = []string{foreign}
			if surface == "route" {
				requireRefusedNaming(t, "dry-run real pointer validation", dispatchRequest(t, rig.handler, http.MethodPost,
					"/api/v1/issues/"+rig.issue+"/artifacts/"+rig.slug+"/premortem-convert",
					map[string]any{"prevented_by": entries, "dry_run": true}, "alice"),
					http.StatusBadRequest, "INVALID_POINTER", foreign)
			} else {
				stdout, stderr, err := premortemCommand(t, rig, entries, true)
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || stdout != "" || !strings.Contains(stderr, foreign) {
					t.Fatalf("command dry run did not execute pointer validation: err=%v stdout=%s stderr=%s", err, stdout, stderr)
				}
			}
		})
	}
	t.Run("commit-refused", func(t *testing.T) {
		rig := newPremortemRig(t)
		trace := new(premortemPlanTrace)
		database, _ := premortemProofStore(t, rig, trace)
		ctx := store.WithRollbackOnly(context.WithValue(t.Context(), premortemProofContext{}, true))
		stepCalled := false
		ctx = store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { stepCalled = true; return nil })
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		before := premortemEffects(t, rig)
		if _, _, err := ConvertPremortem(ctx, tx, PremortemConverter, PremortemConverter, rig.issue, rig.slug, rig.premortemMap(), false); err != nil {
			t.Fatalf("real conversion in rollback-only transaction: %v", err)
		}
		var writes int
		if err := tx.QueryRow(ctx, `select count(*) from artifact_retirements where artifact_id=$1`, rig.documentID).Scan(&writes); err != nil || writes != 1 {
			t.Fatalf("rollback-only transaction did not execute the real retirement: %d, %v", writes, err)
		}
		// A different Commit context cannot remove the mark captured at Begin.
		commitContext := context.WithValue(t.Context(), premortemProofContext{}, true)
		if err := tx.Commit(commitContext); !errors.Is(err, store.ErrRollbackOnly) {
			t.Fatalf("rollback-only commit was not refused with ErrRollbackOnly: %v", err)
		}
		if stepCalled {
			t.Fatal("rollback-only commit ran BeforeCommit")
		}
		for _, statement := range trace.snapshot().statements {
			if statement == "commit" || strings.Contains(statement, "graph_tx_seal(") {
				t.Fatalf("rollback-only commit sent a seal or commit: %s", statement)
			}
		}
		if after := premortemEffects(t, rig); after != before {
			t.Fatalf("refused commit left effects: before=%v after=%v", before, after)
		}
		t.Run("begin-tx-and-prepare", func(t *testing.T) {
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, _, err := ConvertPremortem(ctx, tx, PremortemConverter, PremortemConverter,
				rig.issue, rig.slug, rig.premortemMap(), false); err != nil {
				t.Fatal(err)
			}
			gid := "premortem-must-not-prepare-" + rig.documentID
			err = store.PrepareTransaction(commitContext, tx, gid)
			if err == nil {
				if _, cleanup := rig.database.Pool.Exec(t.Context(), "rollback prepared "+store.QuoteLiteral(gid)); cleanup != nil {
					t.Fatalf("unexpected prepared conversion could not be rolled back: %v", cleanup)
				}
			}
			if !errors.Is(err, store.ErrRollbackOnly) {
				t.Fatalf("rollback-only prepare=%v; want ErrRollbackOnly", err)
			}
			if stepCalled || premortemEffects(t, rig) != before {
				t.Fatal("rollback-only prepare ran BeforeCommit or left effects")
			}
			for _, statement := range trace.snapshot().statements {
				if statement == "commit" || strings.HasPrefix(statement, "prepare transaction ") || strings.Contains(statement, "graph_tx_seal(") {
					t.Fatalf("rollback-only prepare sent a seal, commit or prepare: %s", statement)
				}
			}
		})
		t.Run("begin-func", func(t *testing.T) {
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, _, err := ConvertPremortem(ctx, tx, PremortemConverter, PremortemConverter,
					rig.issue, rig.slug, rig.premortemMap(), false)
				return err
			})
			if !errors.Is(err, store.ErrRollbackOnly) || stepCalled || premortemEffects(t, rig) != before {
				t.Fatalf("rollback-only BeginFunc=%v, BeforeCommit=%t; want refusal with no effects", err, stepCalled)
			}
		})
	})
	t.Run("fault-controls", func(t *testing.T) {
		if raceEnabled {
			t.Skip("fault builds run in api_norace_counted_test")
		}
		premortemFaultBuild(t, "savepoint-dry-run", "route-dry-run", "a graph write never runs inside a savepoint")
		premortemFaultBuild(t, "commit-through", "commit-refused", "rollback-only commit was not refused")
	})
}

// Each control compiles the real source with exactly one fault, then runs the
// same named proof in that binary. The child runs only that subtest and never
// starts another control. No production flag or fixture response selects a fault.
func premortemFaultBuild(t *testing.T, fault, arm, refusal string) {
	t.Helper()
	if os.Getenv("DISPATCH_PREMORTEM_FAULT_CHILD") != "" {
		return
	}
	var path, from, to string
	switch fault {
	case "helpers-declare-independently":
		path = "premortem_convert.go"
		from = "if err := plan.open(ctx, tx, recorded); err != nil {"
		to = "if err := plan.useHelperDeclarations(ctx, tx, recorded); err != nil {"
	case "graph-open-before-owners":
		path = "premortem_convert.go"
		ownerLock := "\tif err := lockReasoningOwners(ctx, tx, key, checks); err != nil {\n" +
			"\t\treturn PremortemReport{}, nil, fmt.Errorf(\"take the owner locks of %s and of the documents of the checks its map names: %w\", key, err)\n\t}\n"
		graphOpen := "\tif err := plan.open(ctx, tx, recorded); err != nil {\n\t\treturn PremortemReport{}, nil, err\n\t}\n"
		from, to = ownerLock+graphOpen, graphOpen+ownerLock
	case "skip-retraction-reread":
		path = "premortem_convert.go"
		from = "if err := plan.revalidatePreventions(ctx, tx, recorded); err != nil {"
		to = "if err := error(nil); err != nil {"
	case "savepoint-dry-run":
		path = "premortem_convert.go"
		from = "\tretired, err := retireConvertedDocument(ctx, tx, source, key, lensID, lens, at, recorded)"
		// The route deliberately hides internal errors. The fault build logs
		// only the real typed refusal it observes, and still returns it to
		// the real route; the route's ordinary success assertion must fail.
		to = "\tif dryRun {\n\t\tnested, err := tx.Begin(ctx)\n\t\tif err != nil { return PremortemReport{}, nil, err }\n\t\tdefer nested.Rollback(ctx)\n\t\ttx = nested\n\t}\n" + from + "\n\tif dryRun && errors.Is(err, store.ErrGraphWriteInSavepoint) { fmt.Printf(\"observed dry-run fault: %v\\n\", err) }"
	case "commit-through":
		path = "../store/pool.go"
		from = "if t.rollbackOnly {"
		to = "if false && t.rollbackOnly {"
	default:
		t.Fatalf("unknown conversion fault %q", fault)
	}
	source := testcheckout.In(t, path)
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(original, []byte(from)) != 1 {
		t.Fatalf("fault %s has no unique source anchor %q", fault, from)
	}
	body := strings.Replace(string(original), from, to, 1)
	if fault == "helpers-declare-independently" {
		body += `
func (p *premortemConversionPlan) useHelperDeclarations(ctx context.Context, tx pgx.Tx, actor model.Actor) error {
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(actor)); err != nil { return err }
	var err error
	p.at, err = transactionNow(ctx, tx)
	return err
}
`
	}
	directory := t.TempDir()
	replacement := filepath.Join(directory, "replacement.go")
	if err := os.WriteFile(replacement, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{source: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(directory, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(directory, "api.test")
	buildContext := testwait.Context(t)
	release := cmdtest.LockBuild()
	output, err := countedWalkOutput(buildContext, nil, "go", "test", "-c", "-p=1", "-vet=off", "-overlay", overlayFile, "-o", binary, ".")
	release()
	if err != nil {
		t.Fatalf("build conversion fault %s: %v\n%s", fault, err, output)
	}
	top := "TestAConversionPlansItsWholeTransactionBeforeItsFirstLock"
	if arm == "route-dry-run" || arm == "commit-refused" {
		top = "TestADryRunConvertsInARollbackOnlyTransaction"
	}
	output, err = countedWalkOutput(testwait.Context(t), []string{"DISPATCH_PREMORTEM_FAULT_CHILD=" + fault},
		binary, "-test.run=^"+top+"$/^"+arm+"$", "-test.count=1", "-test.v")
	if err == nil || !strings.Contains(output, refusal) {
		t.Fatalf("fault %s must fail %s/%s with %q; err=%v\n%s", fault, top, arm, refusal, err, output)
	}
}
