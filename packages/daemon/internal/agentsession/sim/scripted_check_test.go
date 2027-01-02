package sim

import (
	"bytes"
	"embed"
	"math/big"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// The states a random walk does not reach, read from the model's own scripted runs at
// 58872dfbbf84739f70dd979a8db102937895232d. scripted-witness.sh writes these; every step is
// labelled "scripted" because `quint test` emits no action names, so the checks below read rows
// and state and never a step's name.
//
//go:embed testdata/n7-scripted/*.itf.json
var n7Scripted embed.FS

func scriptedTrace(t *testing.T, run string) modelreplay.Trace {
	t.Helper()
	data, err := n7Scripted.ReadFile("testdata/n7-scripted/" + run + ".itf.json")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := modelreplay.ReadITF(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return trace
}

// logOf is a state's rows.
func logOf(t *testing.T, st modelreplay.State) []entry {
	t.Helper()
	s, err := readModel(st.Vars)
	if err != nil {
		t.Fatal(err)
	}
	return s.Log
}

// addedEntries is what the step at i committed.
func addedEntries(t *testing.T, trace modelreplay.Trace, i int) []entry {
	t.Helper()
	before, now := logOf(t, trace.States[i-1]), logOf(t, trace.States[i])
	if len(now) < len(before) {
		t.Fatalf("state %d holds %d rows after %d: the log is not append-only", i, len(now), len(before))
	}
	return now[len(before):]
}

// olderLossDischargesLastTest stops at the report for the newer generation: the wait stays open
// because the lost first generation is still owed. The boundary matters, because the discharge
// itself lives in a different run, so this test fails if the run ever grows a group report.
func TestANewerReportLeavesAnOlderLossOwed(t *testing.T) {
	trace := scriptedTrace(t, "olderLossDischargesLastTest")
	last := trace.States[len(trace.States)-1]
	lost, ended, group := int64(0), int64(0), 0
	for _, e := range logOf(t, last) {
		switch {
		case e.Kind == "processes_lost":
			lost = e.Generation
		case e.Kind == "processes_ended" && e.Generation != 0:
			ended = e.Generation
		case e.Kind == "processes_ended" && e.Generation == 0:
			group++
		}
	}
	if lost == 0 || ended <= lost {
		t.Fatalf("the run lost generation %d and reported generation %d; want a report for a newer one", lost, ended)
	}
	if got := settledThrough(t, last, 1); got != 0 {
		t.Fatalf("the report for generation %d cleared the wait to %d while generation %d is still lost", ended, got, lost)
	}
	if group != 0 {
		t.Fatalf("the run now delivers %d group report(s), so it reaches the discharge its sibling run owns; "+
			"the basis it settles on can be credited and this boundary is stale", group)
	}
}

// olderLossThenGroupEvidenceTest carries the same prefix past the group evidence that covers the
// lost generation. The aggregate must land in that transaction, not after it.
func TestGroupEvidenceForAnOlderLossSettlesWithIt(t *testing.T) {
	trace := scriptedTrace(t, "olderLossThenGroupEvidenceTest")
	settled := -1
	for i := 1; i < len(trace.States); i++ {
		if settledThrough(t, trace.States[i], 1) != settledThrough(t, trace.States[i-1], 1) {
			settled = i
			break
		}
	}
	if settled < 0 {
		t.Fatal("the run never clears the wait, so it does not reach the discharge it exists to show")
	}
	group := false
	for _, e := range addedEntries(t, trace, settled) {
		if e.Kind == "processes_ended" && e.Generation == 0 {
			group = true
		}
	}
	if !group {
		t.Fatalf("step %d cleared the wait committing %v: the aggregate is in a different transaction from "+
			"the group evidence that discharged it", settled, kindsOfLog(t, trace.States[settled]))
	}
	if got := settledThrough(t, trace.States[len(trace.States)-1], 1); got != 2 {
		t.Fatalf("the run ends settled through generation %d, want 2", got)
	}
	if got := settledBasis(t, trace.States[len(trace.States)-1], 1); got != "session_cgroup" {
		t.Fatalf("the run ends on basis %q, want session_cgroup: group evidence covered the lost generation", got)
	}
}

// revokedBesideGroupCoveredLossTest is the mixed case, and it is a different run from the one
// above on purpose: a generation discharged by revocation alone, with no report of its own, must
// not drag the basis down while group evidence covers the lost generation.
func TestARevokedGenerationDoesNotDragTheBasisDown(t *testing.T) {
	trace := scriptedTrace(t, "revokedBesideGroupCoveredLossTest")
	last := trace.States[len(trace.States)-1]
	reserved, reported := map[int64]bool{}, map[int64]bool{}
	lost := int64(0)
	for _, e := range logOf(t, last) {
		switch {
		case e.Kind == "launch_reserved":
			reserved[e.Generation] = true
		case e.Kind == "processes_lost":
			lost = e.Generation
		case e.Kind == "processes_ended" && e.Generation != 0:
			reported[e.Generation] = true
		}
	}
	if lost == 0 {
		t.Fatal("the run loses no generation, so there is nothing for group evidence to cover")
	}
	revoked := int64(0)
	for g := range reserved {
		if g != lost && !reported[g] {
			revoked = g
		}
	}
	if revoked == 0 {
		t.Fatalf("every reserved generation %v has a report or is the lost one (%d); the revoked-only "+
			"generation this run exists to show is missing", reserved, lost)
	}
	if got := settledBasis(t, last, 1); got != "session_cgroup" {
		t.Fatalf("generation %d was discharged by revocation alone and the basis came out %q, not session_cgroup: "+
			"a revoked generation is dragging the basis down", revoked, got)
	}
	if got := settledThrough(t, last, 1); got != 2 {
		t.Fatalf("the run ends settled through generation %d, want 2", got)
	}
}

// A fence clears the wait by itself, so there is no aggregate owed at a fence and no prefix to
// cut. ImplA1 states this rather than my taking it from the model's text: the run completes its
// stop with no settlement row and no aggregate at all.
func TestAFenceClosesTheCallWithNoSettlement(t *testing.T) {
	trace := scriptedTrace(t, "reaperLossThenFenceClosesCallTest")
	last := trace.States[len(trace.States)-1]
	fenced, completed := false, false
	for _, e := range logOf(t, last) {
		switch e.Kind {
		case "calls_fenced":
			fenced = true
		case "stop_complete":
			completed = true
		case "evidence_settled":
			t.Fatalf("the fenced run writes an evidence_settled row, so the fence does not clear the wait by itself")
		}
	}
	if !fenced || !completed {
		t.Fatalf("the run has fence=%v stop_complete=%v; want a fence that completes the stop", fenced, completed)
	}
	if got := settledThrough(t, last, 1); got != 0 {
		t.Fatalf("the fenced run settles through generation %d; a fence clears the wait without an aggregate", got)
	}
}

// An abort that closes the last open right discharges in its own transition: the aggregate moves
// in the same step the right closes, never a step later.
func TestAnAbortSettlesWithTheRightItCloses(t *testing.T) {
	trace := scriptedTrace(t, "abortedRightOpensDrainTest")
	settled := -1
	for i := 1; i < len(trace.States); i++ {
		if settledThrough(t, trace.States[i], 1) != settledThrough(t, trace.States[i-1], 1) {
			settled = i
			break
		}
	}
	if settled < 0 {
		t.Fatal("the run never settles, so it does not reach the abort's discharge")
	}
	before, err := readModel(trace.States[settled-1].Vars)
	if err != nil {
		t.Fatal(err)
	}
	now, err := readModel(trace.States[settled].Vars)
	if err != nil {
		t.Fatal(err)
	}
	if len(now.ClosedLaunch) <= len(before.ClosedLaunch) {
		t.Fatalf("step %d settles without closing a right (closed %d, was %d): the aggregate is in a later "+
			"transaction than the abort that discharged it", settled, len(now.ClosedLaunch), len(before.ClosedLaunch))
	}
}

// settledBasis is what the incarnation's settlement rests on.
func settledBasis(t *testing.T, st modelreplay.State, inc int64) string {
	t.Helper()
	m, ok := st.Vars[protocolVar+"settledBasis"].(modelreplay.Map)
	if !ok {
		t.Fatal("the model state has no settledBasis map")
	}
	for _, e := range m {
		if k, ok := e.Key.(*big.Int); ok && k.Int64() == inc {
			return str(e.Value)
		}
	}
	t.Fatalf("settledBasis has no incarnation %d", inc)
	return ""
}
