//go:build multiprocess

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The writer scenario's per-variant comparison (writerCompare) on fixed captures: which release a
// head row is held to, which rows a release's own inventory leaves out, when a release may lack a
// case, and the approved exception's comparison views. The real captures, the three causal
// controls and the exception's named controls run in the writer scenario.

var (
	writerFixtureMoved   = writerCatalogRow{Kind: "grant.moved", Site: "enroll.moveHeld", Variant: "{from,to}"}
	writerFixtureCreated = writerCatalogRow{Kind: "request.created", Site: "requests.Machine.insertRequest", Variant: "state granted"}
	writerFixtureOld     = writerCatalogRow{Kind: "request.created", Site: "requests.Machine.insertRequest", Variant: "state pending"}
	// writerFixtureRenamed is a head-only variant of request.created's kind and site, and
	// writerFixtureNewKind a head-only variant of a kind and site no release row of these cases has.
	writerFixtureRenamed = writerCatalogRow{Kind: "request.created", Site: "requests.Machine.insertRequest", Variant: "with origin"}
	writerFixtureNewKind = writerCatalogRow{Kind: "grant.withheld", Site: "requests.Machine.revokeJudged", Variant: "{withheld, withheld_on}"}
	// writerFixtureCancelled and writerFixtureJudged are the variants of a request's cancellation
	// and of the judge's row after it, which the approved exception covers.
	writerFixtureCancelled = writerCatalogRow{Kind: "request.cancelled", Site: "store.EndPendingRequests via requests.Machine.Cancel", Variant: "{}"}
	writerFixtureJudged    = writerCatalogRow{Kind: "request.judged", Site: "requests.Machine.LogJudged", Variant: "applied absent"}
	// writerFixtureStrict is a head catalog that names the approved exception's variant, so the
	// exception is off and the comparison is the one without it.
	writerFixtureStrict = []writerCatalogRow{writerExemptEntry}
)

// writerFixtureCorpus is a complete release capture of cases, held to inventory of origin.
func writerFixtureCorpus(origin string, inventory []writerCatalogRow, cases ...writerCaptureCase) writerCorpus {
	return writerCorpus{Version: writerCorpusVersion, Complete: true, Source: "fixture-release", BrokerSHA256: strings.Repeat("a", 64), CatalogSHA256: "fixture-catalog",
		Inventory: &writerInventory{ReleaseCommit: "fixture-release", SourceCommit: "fixture-release", SHA256: strings.Repeat("b", 64), Origin: origin, Rows: inventory},
		Cases:     cases}
}

func writerFixtureCase(name, run string, rows ...writerCapturedRow) writerCaptureCase {
	c := writerCaptureCase{Name: name, Flow: "fixture flow", Run: run, Claims: []writerCatalogRow{}, Rows: rows}
	for _, row := range rows {
		c.Claims = append(c.Claims, row.Claims...)
	}
	return c
}

// writerFixtureRow is a row of claim's kind and site with detail, claiming claim, or nothing
// when claim names no variant.
func writerFixtureRow(claim writerCatalogRow, detail string) writerCapturedRow {
	row := writerCapturedRow{Kind: claim.Kind, Actor: "fixture", Site: claim.Site, Claims: []writerCatalogRow{}, Detail: json.RawMessage(detail)}
	if claim.Variant != "" {
		row.Claims = append(row.Claims, claim)
	}
	return row
}

// writerFixtureCompare is the verdict of the last of the head's cases, compared without the
// approved exception.
func writerFixtureCompare(t *testing.T, head []writerCaptureCase, base, previous writerCorpus) writerCaseVerdict {
	t.Helper()
	verdicts, extra := writerCompare(writerCorpus{Cases: head}, newWriterRelease("base", base), newWriterRelease("previous", previous), writerFixtureStrict)
	if len(extra) != 0 {
		t.Fatalf("the releases hold cases the head did not write: %v", extra)
	}
	return verdicts[len(verdicts)-1]
}

// The head rows both releases hold equal one release's rows for the whole case, never one release
// for each row. A case both hold whole keeps the whole-case rule, which reads no count of the
// release it does not equal.
func TestAuditWriterSharedRowsMatchOneReleaseForTheWholeCase(t *testing.T) {
	t.Parallel()
	inventory := []writerCatalogRow{writerFixtureMoved, writerFixtureCreated}
	head := writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`), writerFixtureRow(writerFixtureCreated, `{"state":"granted"}`))
	baseFirst := writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`), writerFixtureRow(writerFixtureCreated, `{"secrets":[],"state":"granted"}`))
	previousSecond := writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"c"}`), writerFixtureRow(writerFixtureCreated, `{"state":"granted"}`))
	if v := writerFixtureCompare(t, []writerCaptureCase{head}, writerFixtureCorpus(writerInventoryOwn, inventory, baseFirst), writerFixtureCorpus(writerInventoryOwn, inventory, previousSecond)); v.Status != auditFail {
		t.Fatalf("a whole case equal row by row to two releases = %s (%s); want FAIL", v.Status, v.Why)
	}
	longer := writerFixtureCase("case", "flow", append(slices.Clone(head.Rows), writerFixtureRow(writerFixtureCreated, `{"state":"granted"}`))...)
	if v := writerFixtureCompare(t, []writerCaptureCase{head}, writerFixtureCorpus(writerInventoryOwn, inventory, longer), writerFixtureCorpus(writerInventoryOwn, inventory, head)); v.Status != auditPass || v.Shared != "previous" {
		t.Fatalf("a whole case equal to the previous release = %s shared with %q (%s); want PASS with previous", v.Status, v.Shared, v.Why)
	}
	// A head-only variant, which no release holds or pairs, makes the case mixed: the rows both
	// releases hold are still held to one release together.
	mixed := writerFixtureCase("case", "flow", append(slices.Clone(head.Rows), writerFixtureRow(writerFixtureNewKind, `{"withheld":["X"],"withheld_on":["e"]}`))...)
	v := writerFixtureCompare(t, []writerCaptureCase{mixed}, writerFixtureCorpus(writerInventoryOwn, inventory, baseFirst), writerFixtureCorpus(writerInventoryOwn, inventory, previousSecond))
	if v.Status != auditFail || v.Shared != "" || !slices.Equal(v.Base.Unheld, []int{2}) || !slices.Equal(v.Previous.Unheld, []int{2}) || v.Base.Alignment != "" || v.Previous.Alignment != "" {
		t.Fatalf("mixed rows equal row by row to two releases = %s, unheld %v and %v (%s); want FAIL with row 2 unheld and both aligned", v.Status, v.Base.Unheld, v.Previous.Unheld, v.Why)
	}
	if v := writerFixtureCompare(t, []writerCaptureCase{mixed}, writerFixtureCorpus(writerInventoryOwn, inventory, baseFirst), writerFixtureCorpus(writerInventoryOwn, inventory, head)); v.Status != auditPass || v.Shared != "previous" {
		t.Fatalf("mixed rows equal to the previous release together = %s shared with %q (%s); want PASS with previous", v.Status, v.Shared, v.Why)
	}
}

// A head row that one release alone holds equals its aligned row of that release: the other
// release's row of the same kind and site, which that release's own inventory pairs and leaves
// out, cannot stand in for it.
func TestAuditWriterRowsOneReleaseHoldsMatchThatRelease(t *testing.T) {
	t.Parallel()
	head := writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureCreated, `{"state":"granted"}`), writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	previous := writerFixtureCorpus(writerInventoryOwn, []writerCatalogRow{writerFixtureMoved, writerFixtureOld},
		writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureOld, `{"state":"granted"}`), writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`)))
	baseInventory := []writerCatalogRow{writerFixtureMoved, writerFixtureCreated}
	v := writerFixtureCompare(t, []writerCaptureCase{head}, writerFixtureCorpus(writerInventoryOwn, baseInventory, head), previous)
	if v.Status != auditPass || !slices.Equal(v.Base.Held, []int{0, 1}) || !slices.Equal(v.Previous.Held, []int{1}) || !slices.Equal(v.Previous.Paired, [][2]int{{0, 0}}) {
		t.Fatalf("= %s, base held %v, previous held %v paired %v (%s); want PASS, the base holding both rows and the previous pairing row 0", v.Status, v.Base.Held, v.Previous.Held, v.Previous.Paired, v.Why)
	}
	changed := writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureCreated, `{"state":"granted","writer":"typed"}`), head.Rows[1])
	if v := writerFixtureCompare(t, []writerCaptureCase{head}, writerFixtureCorpus(writerInventoryOwn, baseInventory, changed), previous); v.Status != auditFail {
		t.Fatalf("a row only the base holds, unequal to the base's row = %s (%s); want FAIL", v.Status, v.Why)
	}
}

// Only a release whose inventory is its own pairs a head row it does not hold and leaves both out.
// Under a stand-in such a row leaves nothing out, and the comparison is UNKNOWN.
func TestAuditWriterOnlyAnOwnInventoryLeavesUnheldRowsOut(t *testing.T) {
	t.Parallel()
	head := writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureRenamed, `{"origin":"x","state":"granted"}`), writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	release := writerFixtureCase("case", "flow", writerFixtureRow(writerFixtureCreated, `{"state":"granted"}`), writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	inventory := []writerCatalogRow{writerFixtureMoved, writerFixtureCreated}
	own := writerFixtureCorpus(writerInventoryOwn, inventory, release)
	if v := writerFixtureCompare(t, []writerCaptureCase{head}, own, own); v.Status != auditPass || !slices.Equal(v.Base.Paired, [][2]int{{0, 0}}) {
		t.Fatalf("own inventories = %s, paired %v (%s); want PASS with head row 0 paired with release row 0", v.Status, v.Base.Paired, v.Why)
	}
	for _, origin := range []string{writerInventoryEarliestMain, writerInventoryHead} {
		v := writerFixtureCompare(t, []writerCaptureCase{head}, own, writerFixtureCorpus(origin, inventory, release))
		if v.Status != auditUnknown || v.Previous.Unknown == "" || len(v.Previous.Paired) != 0 {
			t.Fatalf("a %s stand-in that does not hold head row 0 = %s, paired %v (%s); want UNKNOWN with nothing left out", origin, v.Status, v.Previous.Paired, v.Why)
		}
	}
	// A stand-in that holds every head row is compared as before.
	held := writerFixtureCase("case", "flow", head.Rows[1])
	standIn := writerFixtureCorpus(writerInventoryHead, inventory, held)
	if v := writerFixtureCompare(t, []writerCaptureCase{held}, standIn, standIn); v.Status != auditPass {
		t.Fatalf("stand-ins holding every head row = %s (%s); want PASS", v.Status, v.Why)
	}
	// A release row that no pair takes stays among the release's aligned rows, and the counts differ.
	extra := writerFixtureCase("case", "flow", release.Rows[0], release.Rows[1], writerFixtureRow(writerFixtureOld, `{"state":"pending"}`))
	if v := writerFixtureCompare(t, []writerCaptureCase{head}, writerFixtureCorpus(writerInventoryOwn, inventory, extra), own); v.Status != auditFail || v.Base.Alignment == "" {
		t.Fatalf("a release row left after pairing = %s, alignment %q (%s); want FAIL", v.Status, v.Base.Alignment, v.Why)
	}
}

// A release's rows align with the head's in order. Each head row the release holds takes the
// release's next row; a head row it does not hold pairs with its next row of the same kind and site
// only when no held row, before or after it, needs that row, or else takes none. A held row that
// changed stays aligned with the row it takes and fails there: it is never paired away or matched
// by its value.
func TestAuditWriterAlignmentKeepsBothOrders(t *testing.T) {
	t.Parallel()
	granted := writerFixtureRow(writerFixtureCreated, `{"state":"granted"}`)
	changed := writerFixtureRow(writerFixtureCreated, `{"state":"granted","writer":"typed"}`)
	renamed := writerFixtureRow(writerFixtureRenamed, `{"origin":"x","state":"pending"}`)
	old := writerFixtureRow(writerFixtureOld, `{"state":"pending"}`)
	moved := writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`)
	rows := func(r ...writerCapturedRow) []writerCapturedRow { return r }
	inventory := []writerCatalogRow{writerFixtureCreated, writerFixtureOld, writerFixtureMoved}
	for _, c := range []struct {
		name          string
		head, release []writerCapturedRow
		want          auditStatus
		paired        [][2]int
	}{
		{"a held row before an unheld one", rows(granted, renamed), rows(granted, old), auditPass, [][2]int{{1, 1}}},
		{"an unheld row before a held one", rows(renamed, granted), rows(old, granted), auditPass, [][2]int{{0, 0}}},
		{"an added unheld row before a held one of its kind and site", rows(renamed, granted), rows(granted), auditPass, [][2]int{}},
		{"an added unheld row after a held one of its kind and site", rows(granted, renamed), rows(granted), auditPass, [][2]int{}},
		{"an unheld row between duplicate held rows", rows(granted, renamed, granted), rows(granted, old, granted), auditPass, [][2]int{{1, 1}}},
		{"duplicate unheld rows before a held one", rows(renamed, renamed, granted), rows(old, old, granted), auditPass, [][2]int{{0, 0}, {1, 1}}},
		{"a changed held row before an unheld one", rows(changed, renamed), rows(granted, old), auditFail, [][2]int{{1, 1}}},
		{"a changed held row after an unheld one", rows(renamed, changed), rows(old, granted), auditFail, [][2]int{{0, 0}}},
		{"a changed held row after an added unheld one", rows(renamed, changed), rows(granted), auditFail, [][2]int{}},
	} {
		release := writerFixtureCorpus(writerInventoryOwn, inventory, writerFixtureCase("case", "flow", c.release...))
		v := writerFixtureCompare(t, []writerCaptureCase{writerFixtureCase("case", "flow", c.head...)}, release, release)
		if v.Status != c.want || !slices.Equal(v.Base.Paired, c.paired) || v.Base.Alignment != "" {
			t.Errorf("%s = %s, paired %v, alignment %q (%s); want %s pairing %v", c.name, v.Status, v.Base.Paired, v.Base.Alignment, v.Why, c.want, c.paired)
		}
	}
	// Rows that keep no common order do not align: the release's row of the unheld head row's kind
	// and site comes after the row the later held head row takes.
	release := writerFixtureCorpus(writerInventoryOwn, inventory, writerFixtureCase("case", "flow", moved, old))
	if v := writerFixtureCompare(t, []writerCaptureCase{writerFixtureCase("case", "flow", renamed, moved)}, release, release); v.Status != auditFail || v.Base.Alignment == "" {
		t.Errorf("rows in another order = %s, alignment %q (%s); want FAIL with no alignment", v.Status, v.Base.Alignment, v.Why)
	}
}

// A release may lack a case only when it holds none of its head rows and its own route refused an
// earlier or the same step of that flow with a 4xx answer. Coverage of the same variant in another
// case never stands in for a held row.
func TestAuditWriterAReleaseLacksACaseOnlyAfterItsOwnRefusal(t *testing.T) {
	t.Parallel()
	inventory := []writerCatalogRow{writerFixtureMoved, writerFixtureCreated}
	whole := append(slices.Clone(inventory), writerFixtureNewKind)
	first := writerFixtureCase("first", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	heldLater := writerFixtureCase("later", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	newLater := writerFixtureCase("later", "flow", writerFixtureRow(writerFixtureNewKind, `{"withheld":["X"],"withheld_on":["e"]}`))
	refused := first
	refused.Refusal = &writerResponse{Method: "POST", Path: "/v1/requests", Status: 403}
	for _, c := range []struct {
		name string
		head []writerCaptureCase
		base []writerCaptureCase
		want auditStatus
	}{
		{"unheld rows after the release's refusal", []writerCaptureCase{first, newLater}, []writerCaptureCase{refused}, auditPass},
		{"held rows after the release's refusal", []writerCaptureCase{first, heldLater}, []writerCaptureCase{refused}, auditFail},
		{"unheld rows with no refusal", []writerCaptureCase{first, newLater}, []writerCaptureCase{first}, auditFail},
	} {
		v := writerFixtureCompare(t, c.head, writerFixtureCorpus(writerInventoryOwn, inventory, c.base...), writerFixtureCorpus(writerInventoryOwn, whole, c.head...))
		if v.Status != c.want || !v.Base.Lacks {
			t.Errorf("%s = %s, lacks %t (%s); want %s", c.name, v.Status, v.Base.Lacks, v.Why, c.want)
		}
	}
	// A refusal of another flow, or of a later step of the same flow, is no refusal before the case.
	otherFlow := refused
	otherFlow.Name, otherFlow.Run = "other", "other-flow"
	head := []writerCaptureCase{otherFlow, newLater}
	if v := writerFixtureCompare(t, head, writerFixtureCorpus(writerInventoryOwn, inventory, otherFlow), writerFixtureCorpus(writerInventoryOwn, whole, head...)); v.Status != auditFail {
		t.Errorf("a case lacking after another flow's refusal = %s (%s); want FAIL", v.Status, v.Why)
	}
	afterward := refused
	afterward.Name = "afterward"
	head = []writerCaptureCase{newLater, afterward}
	verdicts, _ := writerCompare(writerCorpus{Cases: head}, newWriterRelease("base", writerFixtureCorpus(writerInventoryOwn, inventory, afterward)),
		newWriterRelease("previous", writerFixtureCorpus(writerInventoryOwn, whole, head...)), writerFixtureStrict)
	if verdicts[0].Status != auditFail {
		t.Errorf("a case lacking before its flow's refused step = %s (%s); want FAIL", verdicts[0].Status, verdicts[0].Why)
	}
}

// Under a stand-in, a head row the release does not hold makes that release's comparison UNKNOWN
// in a case the release lacks as in one it has: the earlier refusal of the same flow, which lets a
// release with its own inventory lack a case of rows it does not hold, leaves nothing out. A case
// the stand-in release lacks with a held row, or with no refusal before it, still fails.
func TestAuditWriterAStandInLeavesNoMissingCaseOut(t *testing.T) {
	t.Parallel()
	first := writerFixtureCase("first", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	newLater := writerFixtureCase("later", "flow", writerFixtureRow(writerFixtureNewKind, `{"withheld":["X"],"withheld_on":["e"]}`))
	heldLater := writerFixtureCase("later", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"c"}`))
	mixedLater := writerFixtureCase("later", "flow", heldLater.Rows[0], newLater.Rows[0])
	refused := first
	refused.Refusal = &writerResponse{Method: "POST", Path: "/v1/requests", Status: 403}
	whole := []writerCatalogRow{writerFixtureMoved, writerFixtureNewKind}
	moved := []writerCatalogRow{writerFixtureMoved}
	for _, origin := range []string{writerInventoryEarliestMain, writerInventoryHead} {
		v := writerFixtureCompare(t, []writerCaptureCase{first, newLater}, writerFixtureCorpus(origin, moved, refused), writerFixtureCorpus(writerInventoryOwn, whole, first, newLater))
		if v.Status != auditUnknown || !v.Base.Lacks || v.Base.Unknown == "" || v.Base.Problem != "" {
			t.Errorf("a %s stand-in lacking a case of rows it does not hold, after its refusal = %s (%s); want UNKNOWN", origin, v.Status, v.Why)
		}
		for name, later := range map[string]writerCaptureCase{"a held row": heldLater, "held and unheld rows": mixedLater} {
			v := writerFixtureCompare(t, []writerCaptureCase{first, later}, writerFixtureCorpus(origin, moved, refused), writerFixtureCorpus(writerInventoryOwn, whole, first, later))
			if v.Status != auditFail || v.Base.Problem == "" {
				t.Errorf("a %s stand-in lacking a case of %s = %s (%s); want FAIL", origin, name, v.Status, v.Why)
			}
		}
		v = writerFixtureCompare(t, []writerCaptureCase{first, newLater}, writerFixtureCorpus(origin, moved, first), writerFixtureCorpus(writerInventoryOwn, whole, first, newLater))
		if v.Status != auditFail || v.Base.Problem == "" {
			t.Errorf("a %s stand-in lacking a case with no refusal before it = %s (%s); want FAIL", origin, v.Status, v.Why)
		}
	}
	if v := writerFixtureCompare(t, []writerCaptureCase{first, newLater}, writerFixtureCorpus(writerInventoryOwn, moved, refused), writerFixtureCorpus(writerInventoryOwn, whole, first, newLater)); v.Status != auditPass {
		t.Errorf("a release's own inventory lacking a case of rows it does not hold, after its refusal = %s (%s); want PASS", v.Status, v.Why)
	}
}

// A refusal is only a 4xx answer of the release's own route, and it ends its flow: a capture that
// records a 5xx answer, no answer or a redirect as a refusal, or a case after its flow's refused
// step, is no complete capture. A capture rig stops a flow only at such an answer, which a step's
// action received last; a head rig never does.
func TestAuditWriterOnlyTheReleasesOwn4xxStopsACaptureFlow(t *testing.T) {
	t.Parallel()
	refused := writerFixtureCase("refused", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	refused.Refusal = &writerResponse{Method: "POST", Path: "/v1/requests", Status: 404}
	later := writerFixtureCase("later", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	other := writerFixtureCase("other", "other-flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	inventory := []writerCatalogRow{writerFixtureMoved}
	read := func(c writerCorpus) error {
		t.Helper()
		path := filepath.Join(t.TempDir(), "corpus.json")
		if err := writerSaveCorpus(path, c); err != nil {
			t.Fatal(err)
		}
		_, err := writerReadCorpus(path)
		return err
	}
	if err := read(writerFixtureCorpus(writerInventoryOwn, inventory, refused, other)); err != nil {
		t.Fatalf("a 4xx refusal that ends its flow was refused: %v", err)
	}
	for name, status := range map[string]int{"a 5xx answer": 503, "no answer": 0, "a redirect": 303} {
		c := refused
		c.Refusal = &writerResponse{Method: "POST", Path: "/v1/requests", Status: status}
		if read(writerFixtureCorpus(writerInventoryOwn, inventory, c, other)) == nil {
			t.Errorf("%s was accepted as a refusal", name)
		}
	}
	// The airlock proxy's own answer to a CONNECT names the host and port the CONNECT asked for.
	connect := refused
	connect.Refusal = &writerResponse{Method: "CONNECT", Path: "api.writer.test:443", Status: 407}
	if err := read(writerFixtureCorpus(writerInventoryOwn, inventory, connect, other)); err != nil {
		t.Errorf("the airlock proxy's own 407 to a CONNECT was refused as a refusal: %v", err)
	}
	for name, answer := range map[string]writerResponse{
		"a CONNECT that names a path":      {Method: "CONNECT", Path: "/v1/requests", Status: 407},
		"a request that names no path":     {Method: "GET", Path: "api.writer.test:443", Status: 403},
		"a CONNECT that names no host":     {Method: "CONNECT", Path: "", Status: 407},
		"an answer of no request's method": {Method: "", Path: "/v1/requests", Status: 403},
	} {
		c := refused
		c.Refusal = &answer
		if read(writerFixtureCorpus(writerInventoryOwn, inventory, c, other)) == nil {
			t.Errorf("%s was accepted as a refusal", name)
		}
	}
	if read(writerFixtureCorpus(writerInventoryOwn, inventory, refused, later)) == nil {
		t.Error("a case after its flow's refused step was accepted")
	}
	if read(writerFixtureCorpus(writerInventoryOwn, inventory, other, other)) == nil {
		t.Error("a case name written twice was accepted")
	}
	unversioned := writerFixtureCorpus(writerInventoryOwn, inventory, other)
	unversioned.Version = 1
	if read(unversioned) == nil {
		t.Error("a version 1 corpus was accepted")
	}
	uninventoried := writerFixtureCorpus(writerInventoryOwn, inventory, other)
	uninventoried.Inventory = nil
	if read(uninventoried) == nil {
		t.Error("a capture with no release inventory was accepted")
	}

	capture := &writerRig{t: t, w: &writerRun{capture: true}}
	stopped := capture.act(func() {
		capture.answered(writerResponse{Method: "POST", Path: "/v1/requests", Status: 409}, true)
		capture.fatalf("an expectation failed after the release's answer")
	})
	if stopped == nil || stopped.Status != 409 || stopped.Path != "/v1/requests" {
		t.Fatalf("a capture step whose release answered 409 = %+v; want that refusal", stopped)
	}
	for name, answer := range map[string]*writerAnswer{
		"a 5xx answer":           {writerResponse{Method: "POST", Path: "/v1/requests", Status: 503}, true},
		"the front's own 502":    {writerResponse{Method: "POST", Path: "/v1/requests", Status: 502}, false},
		"a 2xx answer":           {writerResponse{Method: "POST", Path: "/v1/requests", Status: 200}, true},
		"a 4xx not the broker's": {writerResponse{Method: "POST", Path: "/v1/requests", Status: 404}, false},
	} {
		capture.inStep, capture.last = true, answer
		if _, ok := capture.refusal(); ok {
			t.Errorf("%s stopped a capture flow", name)
		}
	}
	capture.inStep, capture.last = false, &writerAnswer{writerResponse{Method: "POST", Path: "/v1/requests", Status: 404}, true}
	if _, ok := capture.refusal(); ok {
		t.Error("a 4xx answer outside a step's action stopped a capture flow")
	}
	head := &writerRig{t: t, w: &writerRun{}, inStep: true, last: &writerAnswer{writerResponse{Method: "POST", Path: "/v1/requests", Status: 404}, true}}
	if _, ok := head.refusal(); ok {
		t.Error("a 4xx answer stopped a head run's flow")
	}
	w := &writerRun{capture: true}
	w.run(t, "refused-flow", func(*testing.T) { panic(writerFlowRefused{}) })
	if w.interrupted || w.failed {
		t.Error("a flow that ended at its release's refusal left the capture incomplete")
	}
}

// An answer a check accepts, a 4xx it expects included, is no refusal for a later failed check of
// the same step, which is bound only to an answer of its own operation. A failed status check and
// a failed CLI run stop the step at the release's own 4xx answer that they received.
func TestAuditWriterAnAcceptedAnswerIsNoRefusal(t *testing.T) {
	t.Parallel()
	capture := &writerRig{t: t, w: &writerRun{capture: true}}
	expected := writerResponse{Method: "POST", Path: "/v1/oauth/token", Status: 400}
	refused := writerResponse{Method: "POST", Path: "/v1/requests", Status: 403}
	for name, accept := range map[string]func(){
		"an expected 400 status":    func() { capture.status(400, 400) },
		"a CLI run's accepted exit": func() { capture.exited("CLI request", cliExitDenied, 0, cliExitPending, cliExitDenied) },
	} {
		capture.inStep, capture.last = true, &writerAnswer{expected, true}
		accept()
		if answer, ok := capture.refusal(); ok {
			t.Errorf("%s left its answer %+v a refusal", name, answer)
		}
	}
	for name, action := range map[string]func(){
		"a check after an accepted 400": func() {
			capture.answered(expected, true)
			capture.status(400, 400)
			capture.answered(refused, true)
			capture.fatalf("a later check failed after the release's own 403")
		},
		"a failed status check": func() {
			capture.answered(refused, true)
			capture.status(403, 200)
		},
		"a failed CLI run": func() {
			capture.answered(refused, true)
			capture.exited("CLI request", 1, 0)
		},
	} {
		if stopped := capture.act(action); stopped == nil || *stopped != refused {
			t.Errorf("%s stopped the step at %+v; want the release's own 403", name, stopped)
		}
	}
}

// A capture's flow passes only when it ended, or stopped at its release's own refusal, and failed
// no expectation. One that ended after a failed expectation fails writer-compatibility, as one that
// stopped otherwise does, and a skipped one is UNKNOWN.
func TestAuditWriterACaptureFlowPassesOnlyWhenItEndsAndPasses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		completed, passed bool
		want              auditStatus
	}{
		{true, true, auditPass},
		{true, false, auditFail},
		{false, false, auditFail},
		{false, true, auditUnknown},
	} {
		if got, why := writerCaptureFlow(c.completed, c.passed); got != c.want || (got == auditPass) != (why == "") {
			t.Errorf("a flow that completed=%t and passed=%t = %s (%q); want %s", c.completed, c.passed, got, why, c.want)
		}
	}
}

// Each comparison keeps claims, sites, optional-key absence, primitive types and array order.
func TestAuditWriterComparisonKeepsClaimsAndJSONDistinctions(t *testing.T) {
	t.Parallel()
	normalized := func(raw string) string {
		t.Helper()
		got, err := writerNormalize([]byte(raw), nil)
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	row := writerFixtureRow(writerFixtureCreated, normalized(`{"state":"granted","items":["a","b"],"applied":false}`))
	if !writerSameRow(row, writerFixtureRow(writerFixtureCreated, normalized(`{"applied":false,"items":["a","b"],"state":"granted"}`))) {
		t.Fatal("a row normalized from the same JSON in another key order differs")
	}
	for name, other := range map[string]writerCapturedRow{
		"a null optional key":   writerFixtureRow(writerFixtureCreated, normalized(`{"state":"granted","items":["a","b"],"applied":false,"person":null}`)),
		"a string for false":    writerFixtureRow(writerFixtureCreated, normalized(`{"state":"granted","items":["a","b"],"applied":"false"}`)),
		"another array order":   writerFixtureRow(writerFixtureCreated, normalized(`{"state":"granted","items":["b","a"],"applied":false}`)),
		"another claimed shape": writerFixtureRow(writerFixtureOld, string(row.Detail)),
		"no claim":              writerFixtureRow(writerCatalogRow{Kind: row.Kind, Site: row.Site}, string(row.Detail)),
		"another site":          writerFixtureRow(writerCatalogRow{Kind: row.Kind, Site: "requests.Machine.other", Variant: writerFixtureCreated.Variant}, string(row.Detail)),
	} {
		if writerSameRow(row, other) {
			t.Errorf("%s matched the row", name)
		}
		release := writerFixtureCorpus(writerInventoryHead, []writerCatalogRow{writerFixtureCreated}, writerFixtureCase("case", "flow", other))
		if v := writerFixtureCompare(t, []writerCaptureCase{writerFixtureCase("case", "flow", row)}, release, release); v.Status != auditFail {
			t.Errorf("a case whose release row has %s = %s (%s); want FAIL", name, v.Status, v.Why)
		}
	}
}

// The seed removes from its copy of the base capture the first case that the base holds a head row
// of and whose variants other base cases still claim, so the copy stays complete and only the
// comparison can catch it. A capture is complete when it claims every variant that both its
// inventory and the head's catalog name.
func TestAuditWriterSeedRemovesAHeldCaseThatOtherCasesStillClaim(t *testing.T) {
	t.Parallel()
	catalog := []writerCatalogRow{writerFixtureMoved, writerFixtureCreated, writerFixtureNewKind}
	onlyCreated := writerFixtureCase("only-created", "flow", writerFixtureRow(writerFixtureCreated, `{"state":"granted"}`))
	firstMoved := writerFixtureCase("first-moved", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	againMoved := writerFixtureCase("again-moved", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"c"}`))
	base := writerFixtureCorpus(writerInventoryOwn, []writerCatalogRow{writerFixtureMoved, writerFixtureCreated, writerFixtureOld}, onlyCreated, firstMoved, againMoved)
	if missing := writerMissingClaims(base, catalog); len(missing) != 0 {
		t.Fatalf("a capture claiming every variant its inventory and the catalog name misses %v", missing)
	}
	head := writerCorpus{Cases: []writerCaptureCase{onlyCreated, firstMoved, againMoved}}
	if got := writerHeldCaseToRemove(head, base, catalog); got != "first-moved" {
		t.Fatalf("the seed removes %q; want first-moved, whose variant again-moved still claims", got)
	}
	lacking := base
	lacking.Cases = []writerCaptureCase{firstMoved}
	if missing := writerMissingClaims(lacking, catalog); !slices.Equal(missing, []writerCatalogRow{writerFixtureCreated}) {
		t.Fatalf("a capture lacking its only state-granted row misses %v; want the state-granted variant alone", missing)
	}
	single := base
	single.Cases = []writerCaptureCase{onlyCreated, firstMoved}
	if got := writerHeldCaseToRemove(writerCorpus{Cases: single.Cases}, single, catalog); got != "" {
		t.Fatalf("the seed removes %q from a capture each of whose cases alone claims a variant; want none", got)
	}
}

// A capture is held to the first recorded inventory file that declares everyAuditRow, as
// writerCatalog parses it: the release's own, or after a file of the release or of main that names
// everyAuditRow only in a comment and a string, the earliest declaration of main's, or the head's
// while none declares it. An unresolved record, a record out of the order own, main, head, a file
// that differs from its record or does not parse, and a head file that declares none are no
// inventory, never a stand-in.
func TestAuditWriterReleaseInventoryReadsTheRecordedFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	type file struct{ path, sha string }
	write := func(name, text string) file {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		sum, err := writerHashFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return file{path, sum}
	}
	declared := write("declared.go", "package store\n\nvar everyAuditRow = []auditRow{\n\t{\"grant.moved\", \"enroll.moveHeld\", \"{from,to}\"},\n}\n")
	mentioned := write("mentioned.go", "// everyAuditRow arrives in a later commit.\npackage store\n\nvar planned = \"everyAuditRow\"\n")
	unrelated := write("unrelated.go", "package store\n\nvar unrelated = 1\n")
	malformed := write("malformed.go", "package store\n\nvar everyAuditRow = []auditRow{\n")
	head := write("head.go", "package store\n\nvar everyAuditRow = []auditRow{{\"request.created\", \"requests.Machine.insertRequest\", \"state granted\"}}\n")
	type entry struct {
		origin, commit string
		file           file
	}
	own := func(f file) entry { return entry{writerInventoryOwn, "release", f} }
	onMain := func(commit string, f file) entry { return entry{writerInventoryEarliestMain, commit, f} }
	headFile := entry{writerInventoryHead, "head-commit", head}
	record := func(entries ...entry) string {
		t.Helper()
		candidates := []map[string]string{}
		for _, e := range entries {
			candidates = append(candidates, map[string]string{"origin": e.origin, "commit": e.commit, "sha256": e.file.sha, "file": e.file.path})
		}
		data, err := json.Marshal(map[string]any{"state": "resolved", "release_commit": "release", "candidates": candidates})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, c := range []struct {
		name, record, origin, source string
		rows                         []writerCatalogRow
	}{
		{"the release's own declaration", record(own(declared), onMain("main-declared", head), headFile), writerInventoryOwn, "release", []writerCatalogRow{writerFixtureMoved}},
		{"a release whose file names everyAuditRow only in a comment and a string", record(own(mentioned), onMain("main-unrelated", unrelated), onMain("main-mentioned", mentioned), onMain("main-declared", declared), onMain("main-later", head), headFile),
			writerInventoryEarliestMain, "main-declared", []writerCatalogRow{writerFixtureMoved}},
		{"a release with no file of its own", record(onMain("main-declared", declared), headFile), writerInventoryEarliestMain, "main-declared", []writerCatalogRow{writerFixtureMoved}},
		{"a main that only names everyAuditRow", record(own(mentioned), onMain("main-mentioned", mentioned), headFile), writerInventoryHead, "head-commit", []writerCatalogRow{writerFixtureCreated}},
	} {
		inventory, err := writerReleaseInventory(c.record)
		if err != nil || inventory.Origin != c.origin || inventory.SourceCommit != c.source || inventory.ReleaseCommit != "release" ||
			!slices.Equal(inventory.Rows, c.rows) || inventory.standIn() != (c.origin != writerInventoryOwn) {
			t.Errorf("%s = %+v, %v; want the %s inventory read at %s", c.name, inventory, err, c.origin, c.source)
		}
	}
	for name, r := range map[string]string{
		"a record that lists no file":         record(),
		"a record that is no JSON":            "inventory",
		"a record the build could not read":   `{"state":"unknown","release_commit":"release","reason":"fixture reason"}`,
		"a release file that does not parse":  record(own(malformed), onMain("main-declared", declared), headFile),
		"a main file that does not parse":     record(onMain("main-malformed", malformed), onMain("main-declared", declared), headFile),
		"a file that differs from its record": record(own(file{declared.path, head.sha}), headFile),
		"a head file that declares none":      record(entry{writerInventoryHead, "head-commit", mentioned}),
		"no head file":                        record(own(declared), onMain("main-declared", declared)),
		"a head file before main's":           record(headFile, onMain("main-declared", declared)),
		"an own file after main's":            record(onMain("main-declared", declared), own(declared), headFile),
		"an own file of another commit":       record(entry{writerInventoryOwn, "main-declared", declared}, headFile),
		"an origin of no kind":                record(entry{"guessed", "release", declared}, headFile),
		"a relative file":                     record(own(file{"declared.go", declared.sha}), headFile),
	} {
		if _, err := writerReleaseInventory(r); err == nil {
			t.Errorf("%s was read as a release inventory", name)
		}
	}
}

// A declared inventory that the literal parser cannot read is not a source that predates the
// inventory: the release cannot fall back to a valid head inventory.
func TestAuditWriterDeclaredInventoryCannotFallBack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entry := func(name, source, origin, commit string) map[string]string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		sum, err := writerHashFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return map[string]string{"file": path, "sha256": sum, "origin": origin, "commit": commit}
	}
	head := entry("head.go", "package store\nvar everyAuditRow = []auditRow{{\"grant.moved\", \"enroll.moveHeld\", \"{from,to}\"}}\n", writerInventoryHead, "head")
	for _, c := range []struct{ name, source string }{
		{"no-initializer", "package store\nvar everyAuditRow []auditRow\n"},
		{"shared-no-initializer-first", "package store\nvar everyAuditRow, other []auditRow\n"},
		{"shared-no-initializer-last", "package store\nvar other, everyAuditRow []auditRow\n"},
		{"shared-values-first", "package store\nvar everyAuditRow, other = []auditRow{{\"grant.moved\", \"enroll.moveHeld\", \"{from,to}\"}}, 1\n"},
		{"shared-values-last", "package store\nvar other, everyAuditRow = 1, []auditRow{{\"grant.moved\", \"enroll.moveHeld\", \"{from,to}\"}}\n"},
		{"shared-computed-initializer", "package store\nvar everyAuditRow, other = inventory()\n"},
		{"multiple-initializers", "package store\nvar everyAuditRow = []auditRow{}, []auditRow{}\n"},
		{"computed-inventory", "package store\nvar everyAuditRow = make([]auditRow, 1)\n"},
	} {
		own := entry(c.name+".go", c.source, writerInventoryOwn, "release")
		if _, _, err := writerCatalog(own["file"]); err == nil || errors.Is(err, errWriterNoInventory) {
			t.Errorf("%s was not refused as an unsupported inventory declaration: %v", c.name, err)
		}
		record, err := json.Marshal(map[string]any{"state": "resolved", "release_commit": "release", "candidates": []map[string]string{own, head}})
		if err != nil {
			t.Fatal(err)
		}
		if inventory, err := writerReleaseInventory(string(record)); err == nil {
			t.Errorf("%s selected %+v instead of refusing the declared inventory", c.name, inventory)
		}
	}
}

// writerFixtureNotPending is the detail of the judged row the approved exception recognizes.
const writerFixtureNotPending = `{"asked":false,"checks":[],"model":"fixture-model","not_pending":"the request was cancelled","priced":false,"reason":"","verdict":"not pending"}`

// writerFixtureCancellation is a request's creation, its cancellation and the row its judge logged
// after it: the cancellation the approved exception covers.
func writerFixtureCancellation() []writerCapturedRow {
	created := writerFixtureRow(writerFixtureOld, `{"state":"pending"}`)
	cancelled := writerFixtureRow(writerFixtureCancelled, `{}`)
	judged := writerFixtureRow(writerFixtureJudged, writerFixtureNotPending)
	judged.Claims = append(judged.Claims, writerExemptEntry)
	rows := []writerCapturedRow{created, cancelled, judged}
	for i := range rows {
		rows[i].RequestID = "@request:one"
	}
	return rows
}

// writerFixtureNotPendingWith is writerFixtureNotPending with change made to its keys.
func writerFixtureNotPendingWith(t *testing.T, change func(detail map[string]json.RawMessage)) json.RawMessage {
	t.Helper()
	var detail map[string]json.RawMessage
	if err := json.Unmarshal([]byte(writerFixtureNotPending), &detail); err != nil {
		t.Fatal(err)
	}
	change(detail)
	changed, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

// writerExemptFixtureCompare is the verdict of head compared with base and previous under catalog.
func writerExemptFixtureCompare(head writerCaptureCase, base, previous writerCorpus, catalog []writerCatalogRow) writerCaseVerdict {
	verdicts, _ := writerCompare(writerCorpus{Cases: []writerCaptureCase{head}}, newWriterRelease("base", base), newWriterRelease("previous", previous), catalog)
	return verdicts[0]
}

// The approved exception recognizes a row from its captured fields alone: its kind and site, its
// detail's exact keys and values, and an earlier cancellation with the same non-empty request_id
// in the same case. A row that misses any one condition is kept, whatever it claims.
func TestAuditWriterExceptionRecognizesOnlyItsCapturedFields(t *testing.T) {
	t.Parallel()
	rows := writerFixtureCancellation()
	if !writerExempt(rows, 2) || writerExempt(rows, 0) || writerExempt(rows, 1) {
		t.Fatal("the exception does not recognize exactly the judged row after its request's cancellation")
	}
	unclaimed := slices.Clone(rows)
	unclaimed[2].Claims = []writerCatalogRow{}
	if !writerExempt(unclaimed, 2) {
		t.Error("a judged row that claims no variant is not recognized, so its claims decide")
	}
	with := func(j int, change func(row *writerCapturedRow)) []writerCapturedRow {
		changed := slices.Clone(rows)
		change(&changed[j])
		return changed
	}
	detail := func(change func(detail map[string]json.RawMessage)) []writerCapturedRow {
		changed := writerFixtureNotPendingWith(t, change)
		return with(2, func(row *writerCapturedRow) { row.Detail = changed })
	}
	set := func(key, raw string) []writerCapturedRow {
		return detail(func(d map[string]json.RawMessage) { d[key] = json.RawMessage(raw) })
	}
	unset := func(key string) []writerCapturedRow {
		return detail(func(d map[string]json.RawMessage) { delete(d, key) })
	}
	emptied := with(1, func(row *writerCapturedRow) { row.RequestID = "" })
	emptied[2].RequestID = ""
	swapped := detail(func(d map[string]json.RawMessage) {
		delete(d, "checks")
		d["applied"] = json.RawMessage(`false`)
	})
	for _, c := range []struct {
		name string
		rows []writerCapturedRow
		at   int
	}{
		{"another kind", with(2, func(row *writerCapturedRow) { row.Kind = "request.denied" }), 2},
		{"another site", with(2, func(row *writerCapturedRow) { row.Site = "requests.Machine.applyDecisionAttempt" }), 2},
		{"asked true", set("asked", `true`), 2},
		{"asked null", set("asked", `null`), 2},
		{"asked the string false", set("asked", `"false"`), 2},
		{"another verdict", set("verdict", `"refused"`), 2},
		{"a verdict that is no string", set("verdict", `["not pending"]`), 2},
		{"an extra key", set("applied", `false`), 2},
		{"a missing key", unset("checks"), 2},
		{"a missing key beside an extra one", swapped, 2},
		{"not_pending absent", unset("not_pending"), 2},
		{"not_pending empty", set("not_pending", `""`), 2},
		{"not_pending null", set("not_pending", `null`), 2},
		{"not_pending a number", set("not_pending", `1`), 2},
		{"a detail that is no object", with(2, func(row *writerCapturedRow) { row.Detail = json.RawMessage(`["asked"]`) }), 2},
		{"no earlier cancellation", []writerCapturedRow{rows[0], rows[2]}, 1},
		{"a cancellation only later", []writerCapturedRow{rows[0], rows[2], rows[1]}, 1},
		{"an expiry before it", with(1, func(row *writerCapturedRow) { row.Kind = "request.expired" }), 2},
		{"a cancellation of another request", with(1, func(row *writerCapturedRow) { row.RequestID = "@request:two" }), 2},
		{"an empty request_id on both rows", emptied, 2},
	} {
		if writerExempt(c.rows, c.at) {
			t.Errorf("a judged row with %s is recognized", c.name)
		}
	}
}

// Under the approved exception each release is compared through a view of its case without the
// recognized row. A pair names its release row by the view's index and the omission by the
// original one; the release still holds the variants the omitted row claims; and neither the raw
// capture nor the head's case changes.
func TestAuditWriterExceptionComparesReleaseViewsOnly(t *testing.T) {
	t.Parallel()
	cancellation := writerFixtureCancellation()
	// The release row after the omitted one is original row 3 and view row 2.
	later := writerFixtureRow(writerFixtureOld, `{"state":"pending"}`)
	release := writerFixtureCorpus(writerInventoryOwn, []writerCatalogRow{writerFixtureOld, writerFixtureCancelled},
		writerFixtureCase("case", "flow", append(slices.Clone(cancellation), later)...))
	head := writerFixtureCase("case", "flow", cancellation[0], cancellation[1], writerFixtureRow(writerFixtureRenamed, `{"origin":"x","state":"pending"}`))
	before, err := json.Marshal([]any{release, head})
	if err != nil {
		t.Fatal(err)
	}
	omitted := func(release string) []writerOmission {
		return []writerOmission{{Release: release, Case: "case", OriginalRow: 2, Rule: writerExemptRule}}
	}
	v := writerExemptFixtureCompare(head, release, release, nil)
	if v.Status != auditPass || !slices.Equal(v.Base.Held, []int{0, 1}) || !slices.Equal(v.Base.Unheld, []int{2}) || !slices.Equal(v.Base.Paired, [][2]int{{2, 2}}) ||
		!slices.Equal(v.Base.Omitted, omitted("base")) || !slices.Equal(v.Previous.Omitted, omitted("previous")) {
		t.Fatalf("= %s, held %v, unheld %v, paired %v, omitted %v and %v (%s); want PASS, head row 2 paired with view row 2, and original row 2 omitted from each release",
			v.Status, v.Base.Held, v.Base.Unheld, v.Base.Paired, v.Base.Omitted, v.Previous.Omitted, v.Why)
	}
	after, err := json.Marshal([]any{release, head})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the comparison changed the raw capture or the head's case")
	}
	exempt := newWriterRelease("base", release).exempt()
	if len(exempt.corpus.Cases[0].Rows) != 4 || len(exempt.view[0].Rows) != 3 || !exempt.held(cancellation[2]) {
		t.Fatalf("the release keeps %d captured rows and a view of %d, holding the omitted row's variants %t; want 4, 3 and true",
			len(exempt.corpus.Cases[0].Rows), len(exempt.view[0].Rows), exempt.held(cancellation[2]))
	}
}

// A view's Claims are its retained rows' claims in row order, repetitions included, and a variant
// the omitted row also claims included; the whole-case rule holds the head to them. A judged row
// before its request's cancellation is retained.
func TestAuditWriterExceptionViewClaimsKeepEveryRetainedClaim(t *testing.T) {
	t.Parallel()
	cancellation := writerFixtureCancellation()
	rows := []writerCapturedRow{cancellation[2], cancellation[1], cancellation[2], cancellation[1]}
	release := writerFixtureCorpus(writerInventoryOwn, []writerCatalogRow{writerFixtureCancelled, writerFixtureJudged, writerExemptEntry}, writerFixtureCase("case", "flow", rows...))
	exempt := newWriterRelease("base", release).exempt()
	claims := []writerCatalogRow{writerFixtureJudged, writerExemptEntry, writerFixtureCancelled, writerFixtureCancelled}
	if !slices.Equal(exempt.view[0].Claims, claims) || !slices.Equal(exempt.omitted[0], []writerOmission{{Release: "base", Case: "case", OriginalRow: 2, Rule: writerExemptRule}}) {
		t.Fatalf("the view claims %v and omits %v; want %v, with original row 2 alone omitted", exempt.view[0].Claims, exempt.omitted[0], claims)
	}
	head := writerFixtureCase("case", "flow", rows[0], rows[1], rows[3])
	if v := writerExemptFixtureCompare(head, release, release, nil); v.Status != auditPass || len(v.Guard) != 0 {
		t.Fatalf("the retained rows = %s, guard %v (%s); want PASS", v.Status, v.Guard, v.Why)
	}
	for _, c := range []struct {
		name   string
		claims []writerCatalogRow
	}{
		{"without the repetition", []writerCatalogRow{writerFixtureJudged, writerExemptEntry, writerFixtureCancelled}},
		{"less the omitted row's variants", []writerCatalogRow{writerFixtureCancelled, writerFixtureCancelled}},
	} {
		changed := head
		changed.Claims = c.claims
		if v := writerExemptFixtureCompare(changed, release, release, nil); v.Status != auditFail {
			t.Errorf("a head case claiming the retained rows' claims %s = %s (%s); want FAIL", c.name, v.Status, v.Why)
		}
	}
}

// While the head catalog does not name the exception's variant, a head row the exception
// recognizes fails its case, by its original index, before the whole-case rule and before a
// stand-in's UNKNOWN. While the catalog names it, no release row is omitted and no head row is
// rejected: the comparison is the one without the exception.
func TestAuditWriterExceptionGuardsTheHeadAndFollowsTheCatalog(t *testing.T) {
	t.Parallel()
	cancellation := writerFixtureCancellation()
	inventory := []writerCatalogRow{writerFixtureOld, writerFixtureCancelled, writerFixtureJudged, writerExemptEntry}
	release := writerFixtureCorpus(writerInventoryOwn, inventory, writerFixtureCase("case", "flow", cancellation...))
	retained := writerFixtureCase("case", "flow", cancellation[:2]...)
	whole := writerFixtureCase("case", "flow", cancellation...)
	for _, c := range []struct {
		name    string
		head    writerCaptureCase
		catalog []writerCatalogRow
		want    auditStatus
		guard   []int
		omitted int
	}{
		{"the retained rows under the exception", retained, nil, auditPass, nil, 1},
		{"the retained rows without it", retained, writerFixtureStrict, auditFail, nil, 0},
		{"the whole case without it", whole, writerFixtureStrict, auditPass, nil, 0},
		{"the whole case under the exception", whole, nil, auditFail, []int{2}, 1},
	} {
		v := writerExemptFixtureCompare(c.head, release, release, c.catalog)
		if v.Status != c.want || !slices.Equal(v.Guard, c.guard) || len(v.Base.Omitted) != c.omitted || len(v.Previous.Omitted) != c.omitted {
			t.Errorf("%s = %s, guard %v, omitted %v and %v (%s); want %s, guard %v and %d row omitted from each release",
				c.name, v.Status, v.Guard, v.Base.Omitted, v.Previous.Omitted, v.Why, c.want, c.guard, c.omitted)
		}
	}
	// A stand-in that does not hold head row 3 makes the case UNKNOWN without the exception. Under
	// it, head row 2, which it recognizes, fails the case first.
	mixed := writerFixtureCase("case", "flow", append(slices.Clone(cancellation), writerFixtureRow(writerFixtureNewKind, `{"withheld":["X"],"withheld_on":["e"]}`))...)
	standIn := writerFixtureCorpus(writerInventoryHead, inventory, writerFixtureCase("case", "flow", cancellation...))
	if v := writerExemptFixtureCompare(mixed, release, standIn, writerFixtureStrict); v.Status != auditUnknown || len(v.Guard) != 0 {
		t.Errorf("a stand-in not holding a head row, without the exception = %s, guard %v (%s); want UNKNOWN", v.Status, v.Guard, v.Why)
	}
	if v := writerExemptFixtureCompare(mixed, release, standIn, nil); v.Status != auditFail || !slices.Equal(v.Guard, []int{2}) || v.Previous.Unknown == "" {
		t.Errorf("a stand-in not holding a head row, under the exception = %s, guard %v, unknown %q (%s); want FAIL on head row 2 before the UNKNOWN", v.Status, v.Guard, v.Previous.Unknown, v.Why)
	}
}

// The approved exception's named controls on fixture captures of the cancellation: the positive
// twin passes with each release's row 2 omitted, every other control fails for its own cause, and
// the captures stay unchanged. Captures that lack the cancellation's case fail every control.
func TestAuditWriterExceptionControlsObserveTheirCause(t *testing.T) {
	t.Parallel()
	cancellation := writerFixtureCancellation()
	inventory := []writerCatalogRow{writerFixtureMoved, writerFixtureOld, writerFixtureCancelled, writerFixtureJudged, writerExemptEntry}
	moved := writerFixtureCase("moved", "flow", writerFixtureRow(writerFixtureMoved, `{"from":"a","to":"b"}`))
	base := writerFixtureCorpus(writerInventoryOwn, inventory, moved, writerFixtureCase(writerExemptCase, writerExemptRun, cancellation...))
	// The previous release's creation row differs, so the head is made of one release's rows.
	previousRows := slices.Clone(cancellation)
	previousRows[0].Detail = json.RawMessage(`{"secrets":[],"state":"pending"}`)
	previous := writerFixtureCorpus(writerInventoryHead, inventory, moved, writerFixtureCase(writerExemptCase, writerExemptRun, previousRows...))
	before, err := json.Marshal([]writerCorpus{base, previous})
	if err != nil {
		t.Fatal(err)
	}
	results := writerExemptControlResults(base, previous, []writerCatalogRow{writerFixtureMoved, writerExemptEntry})
	passes := 0
	for _, r := range results {
		if !r.ok() {
			t.Errorf("control %s observed %+v (%s); want %+v", r.Control, r.Actual, r.Why, r.Expected)
		}
		if r.Expected.Status == auditPass {
			passes++
		}
	}
	if passes != 1 || len(results) != len(writerExemptControls) {
		t.Fatalf("%d of %d results require a PASS, of %d controls; want the positive twin alone", passes, len(results), len(writerExemptControls))
	}
	after, err := json.Marshal([]writerCorpus{base, previous})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the controls changed the captures")
	}
	lacking := base
	lacking.Cases = []writerCaptureCase{moved}
	for _, r := range writerExemptControlResults(lacking, previous, nil) {
		if r.ok() || r.Actual.Status != auditUnknown || r.Why == "" {
			t.Errorf("control %s without the base's cancellation case = %+v (%s); want UNKNOWN, which fails the control", r.Control, r.Actual, r.Why)
		}
	}
}
