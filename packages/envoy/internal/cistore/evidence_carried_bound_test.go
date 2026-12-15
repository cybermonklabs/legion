package cistore

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
)

// The largest carried-and-sparse set keeps two rows per carried run, plus an internal bridge map
// for unknown displays. Output of a last-full row never gives way to make that value fit.
func testCarriedRowsWithinBound(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	random := rand.New(rand.NewPCG(41, 42))
	full := make([]cievidence.CheckRun, 300)
	for i := range full {
		full[i] = evidenceRun(capturedRunAt(t, "in_progress"))
		full[i].ID += int64(i)
		full[i].Output.Summary = randomText(random, cievidence.OutputRunes)
	}
	valueOf := func(n int) evidenceValue {
		value := evidenceValue{Kind: evidenceKind, Series: "carried", Seq: 2, LowestSeq: 1,
			Record:   cievidence.Record{Head: evidenceHead(capturedEvidenceRun(t))},
			LastFull: map[int64]cievidence.CheckRun{}, LowerBounds: map[int64]uint64{}}
		for _, run := range full[:n] {
			value.LastFull[run.ID] = run
			sparse := run
			sparse.Status, sparse.Conclusion, sparse.Held, sparse.Seq = cievidence.RunCompleted, cievidence.ConclusionSuccess, true, 2
			sparse.Output = cievidence.Output{}
			value.Record.CheckRuns = append(value.Record.CheckRuns, sparse)
		}
		for i := range n {
			run := full[i]
			run.ID += 10000
			run.Held, run.Status, run.Output = true, cievidence.RunQueued, cievidence.Output{}
			run.StartedAt, run.CompletedAt = full[i].CompletedAt, full[i].CompletedAt
			value.Record.CheckRuns = append(value.Record.CheckRuns, run)
			value.LowerBounds[run.ID] = 1
		}
		fillCarriedConflicts(&value)
		return value
	}
	fits := func(n int) bool {
		value := valueOf(n)
		data, _, err := recordBytes(&value)
		if err != nil {
			t.Fatal(err)
		}
		return data != nil && len(data) <= maxRecordBytes
	}
	low, high := 1, len(full)
	if !fits(low) || fits(high) {
		t.Fatal("the carried set does not straddle the record bound")
	}
	for high-low > 1 {
		if mid := (low + high) / 2; fits(mid) {
			low = mid
		} else {
			high = mid
		}
	}
	largest := valueOf(low)
	data, err := r.store.encodeEvidence(&largest)
	if err != nil || len(largest.LastFull) != low || len(largest.LowerBounds) != low {
		t.Fatalf("the largest carried set was not kept whole: %v", err)
	}
	for _, run := range full[:low] {
		if !reflect.DeepEqual(largest.LastFull[run.ID], run) {
			t.Fatal("a last-full row was trimmed to fit")
		}
	}
	over := valueOf(high)
	if _, err := r.store.encodeEvidence(&over); !errors.Is(err, bus.ErrTooLarge) || len(over.LastFull) != high {
		t.Fatalf("one carried run over the bound answered %v, kept %d rows; want refusal without dropping a row", err, len(over.LastFull))
	}
	t.Logf("carried bound: %d full rows, %d sparse rows, %d lower-bound rows and map entries fit in %d stored bytes; %d carried rows refuse", low, low, low, len(data), high)
}

// A nameless padding run puts a head at the decoded bound without growing its PR record. Keeping a
// carried run's old full row then exceeds that bound. The sparse commit must refuse and renew the
// ask outside the commit; a full read in that same bridge clears the row before the final judgment.
func testCarriedRowBoundRefusal(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	running := capturedRunAt(t, "in_progress")
	running.OutputTitle, running.OutputSummary = "last full", "must stay whole"
	head := evidenceHeadOf(running)
	observeEvidence(t, r.store, running)
	padding := evidenceRun(running)
	padding.ID++
	padding.Name = "padding"
	answer := func(pad int, completed bool) error {
		point := cievidence.ReadPoint{Boundary: boundaryOf(t, r.writer, head), ReadAt: evidenceReadTime()}
		padRun := padding
		padRun.Name += strings.Repeat("Z", pad)
		runs := []cievidence.CheckRun{padRun}
		if completed {
			whole := running
			whole.Status, whole.Conclusion = "completed", "success"
			whole.CompletedAt, whole.ObservedAt = running.StartedAt, running.StartedAt
			runs = append(runs, evidenceRun(whole))
		}
		_, _, err := r.writer.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: head, Read: point, CheckRuns: runs})
		return err
	}
	if err := answer(0, false); err != nil {
		t.Fatal(err)
	}
	base := r.snapshot(t, head).source
	completion := running
	completion.Status, completion.Conclusion = "completed", "success"
	completion.CompletedAt, completion.ObservedAt = running.StartedAt, running.StartedAt
	legacy := State{Checks: map[string]Check{running.CheckName: evidenceCheck(evidenceRun(completion))}, Ext: &RecordExt{EvidenceSeq: base.Seq}}
	advanced := base.clone()
	advanced.bridgeRecord(legacy, base.Seq+1)
	advanced.askForHeldRuns()
	advanced.Seq++
	repaired := advanced.clone()
	whole := evidenceRun(completion)
	whole.Read = &cievidence.ReadPoint{Boundary: base.Seq, ReadAt: evidenceReadTime()}
	repaired.takeRun(whole, base.Seq+2)
	// The sizing fixture assumes the required post-read state. The real answer below must
	// independently clear its retained row before its own final size judgment.
	repaired.LastFull = nil
	repaired.AskReason = ""
	size := func(value evidenceValue) int {
		plain, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return len(plain)
	}
	growth, repairGrowth := size(advanced)-size(base), size(repaired)-size(base)
	if growth <= repairGrowth+100 {
		t.Fatalf("the sparse commit grows %d bytes, repair %d; no room for the at-bound schedule", growth, repairGrowth)
	}
	pad := cievidence.DecodedRevisionBytes - size(base) - (growth+repairGrowth)/2
	if err := answer(pad, false); err != nil {
		t.Fatal(err)
	}
	before := r.snapshot(t, head)
	if len(before.source.LastFull) != 0 {
		t.Fatal("the base already retains a row")
	}
	if listed, asked := askedAt(t, r.store, head); asked {
		doneAsking(t, r.writer, head, listed)
	}
	assertEvidenceAsk(t, r.store, running, false)
	main := openStore(t, r.conn)
	if err := main.Record(t.Context(), completion); err != nil {
		t.Fatal(err)
	}
	_, wire, pending := storedRaw(t, r.store, keyOf(running))
	if string(wire["schema"]) != "1" || wire["ext"] != nil {
		t.Fatalf("the sparse input is not a legacy record: schema %s, ext %s", wire["schema"], wire["ext"])
	}
	_, err := r.store.bridgeBeforeClaim(keyOf(running))
	if !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("the sparse carried-row write answered %v, want its bound refusal", err)
	}
	assertEvidenceAsk(t, r.store, running, true)
	after := r.snapshot(t, head)
	if after.frontier != before.frontier || !reflect.DeepEqual(after.source.Record, before.source.Record) {
		t.Fatal("the refused commit changed the evidence or lost the last full source state")
	}
	if _, _, revision := storedRaw(t, r.store, keyOf(running)); revision != pending {
		t.Fatal("the refused evidence commit consumed the pending sparse PR input")
	}
	lines := loggedLines(r.logs, "ci evidence record refused")
	if len(lines) != 1 || lines[0]["refusal"] != refusedDecodedBound || r.store.refusals.count(head.Owner+"/"+head.Repo, refusedDecodedBound) != 1 {
		t.Fatalf("the bound refusal was not counted and logged once: %+v", lines)
	}
	if err := answer(pad, true); err != nil {
		t.Fatalf("the full read failed final post-fold size judgment: %v", err)
	}
	fixed := r.snapshot(t, head)
	if len(fixed.source.LastFull) != 0 || runIn(t, fixed.source, running).Held || !fixed.source.Complete {
		t.Fatal("the full read did not clear the retained row and complete the record")
	}
	// A workflow event supplies a real, small source change on this still nearly full head.
	later := running
	later.Number, later.Status, later.SuiteID, later.WorkflowEvent = "", "", "99", "push"
	if err := r.store.RecordSuite(t.Context(), later); err != nil {
		t.Fatalf("a subsequent head write still refuses: %v", err)
	}
	if current := r.snapshot(t, head); current.source.Seq <= fixed.source.Seq || len(current.source.LastFull) != 0 {
		t.Fatal("the subsequent head write did not commit after the repair")
	}
	_, frame := r.storedSource(t, head)
	decoded, err := inflateValue(frame.record)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("carried refusal: base %d decoded bytes, sparse growth %d, repair growth %d; full repair and later write fit in %d decoded bytes, limit %d", size(before.source), growth, repairGrowth, len(decoded), cievidence.DecodedRevisionBytes)
	if count := r.store.refusals.count(head.Owner+"/"+head.Repo, refusedDecodedBound); count != 1 {
		t.Fatalf("repair left %d bound refusals, want only the original", count)
	}
	if !slices.ContainsFunc(fixed.source.Record.CheckRuns, func(run cievidence.CheckRun) bool {
		return run.ID == int64(running.CheckRunID) && run.Status == cievidence.RunCompleted
	}) {
		t.Fatal("the repaired record lost the carried run")
	}
}
