//go:build multiprocess

package main

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/gcstest"
)

// exportResidualCheckpoint records the drain's last confirmed index and what its restart did.
type exportResidualCheckpoint struct {
	exportIndexObject
	drained, settled, recreated bool
}

// drainResidual crashes the drain with its newest batch's index confirmed and CAS held, then
// restarts it and waits past that index before the caller appends its next batch.
func (r *exportRig) drainResidual(start audit.Cursor, expected []audit.Cursor) (exportResidualCheckpoint, bool) {
	// The held work's releases have committed their rows by now.
	newest := r.newest(start.Generation)
	// The steer holds each CAS of the drain while the test reads storage beside it. It makes every
	// run reach the interleaving where a stop leaves the drain's last index, the one ending at the
	// newest row, confirmed with no CAS: the crash lands while that batch's CAS is held. The
	// newest-row wait after the restart must then take the exporter past that index before newRows.
	casHolds := make(chan chan struct{}, 1)
	unsteer := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if !exportSQLIsCAS(s.SQL) {
			return pgrelay.Steering{}
		}
		gate := make(chan struct{})
		select {
		case casHolds <- gate:
			return pgrelay.Steering{Hold: gate}
		default:
			return pgrelay.Steering{}
		}
	})
	since, from := time.Now(), r.storage.callCount()
	r.start(0, true, false)
	residual, residualHold, found := exportAwaitResidual(r, casHolds, start.Generation, newest, from)
	if !found {
		unsteer()
		select {
		case gate := <-casHolds:
			close(gate)
		default:
		}
		r.actionStalled("the drain's CAS of the batch ending at the newest row", []string{"replay-reconciles"}, since, from, expected)
		return exportResidualCheckpoint{}, false
	}
	r.stop(0, true)
	close(residualHold)
	unsteer()
	restarted := r.storage.callCount()
	r.start(0, true, false)
	checkpoint := exportResidualCheckpoint{exportIndexObject: residual}
	checkpoint.drained = r.await(expected[len(expected)-1])
	checkpoint.settled = r.await(r.newest(start.Generation))
	r.stop(0, false)
	checkpoint.recreated = exportCreated(r.storage, restarted, residual.Key)
	return checkpoint, true
}

// exportAwaitResidual selects the held CAS whose confirmed index ends at end by metadata, never
// by its key. Every rejected CAS is released; selection shares exportAwaitAction's one bound.
func exportAwaitResidual(r *exportRig, holds <-chan chan struct{}, g audit.SourceGeneration, end audit.Cursor, from int) (exportIndexObject, chan struct{}, bool) {
	var residual exportIndexObject
	hold, found := exportAwaitAction(r, holds, func(hold chan struct{}) bool {
		if objects := exportIndexObjects(r.storage, from, g, "end_cursor", end.Position()); len(objects) > 0 {
			residual = objects[0]
			return true
		}
		close(hold)
		return false
	})
	return residual, hold, found
}

// judgeHeldBatch records the confirmed-index crash evidence and verdict. A missing drain or
// held-batch premise remains UNKNOWN, rather than supplying a successful replay control.
func (r *exportRig) judgeHeldBatch(residual exportResidualCheckpoint, old audit.Cursor, batch exportHeldBatch, expected, newRows []audit.Cursor, beforeCAS, replayed bool, createdBefore int) {
	x := r.x
	drained, settled, heldBatch := residual.drained, residual.settled, batch.Held
	createdAfter := exportCreatedCount(r.storage)
	rows := exportRecords(r.t, r.storage)
	observed := map[string]any{
		"cursor_old_before_crash": beforeCAS, "drained": replayed, "failed_round_classes": r.failedRoundClasses(),
		"creates_before": createdBefore, "creates_after": createdAfter, "once": exportAllOnce(rows, append(expected, newRows...)),
		"saved_cursor": old.Position(),
		"held_batch": map[string]any{
			"objects": batch.Objects, "key": batch.Key, "start": batch.Start, "end": batch.End, "rows": batch.Rows,
			"created_in_run": batch.CreatedInRun, "records_are_new_rows": batch.RecordsAreRows,
		},
		"residual": map[string]any{
			"key": residual.Key, "start": residual.Start, "end": residual.End,
			"created_in_run": residual.CreatedInRun, "recreated_after_restart": residual.recreated,
		},
		"settled_to_newest": settled,
	}
	if drained && !(settled && heldBatch) {
		observed["held_batch_is_new_rows"] = heldBatch
		x.unknownWith("replay-reconciles", "index-confirmed-before-cas", "restart reconciles the recorded deterministic index, uploads no new object and archives each identity once", "the premise that the held CAS is the CAS of the batch holding newRows was not established: the drain did not settle on the generation's newest row, or, when the CAS was held, the one index object starting at the saved cursor did not end at newRows' last row holding newRows alone, created by this run", observed)
	} else {
		x.judge("replay-reconciles", "index-confirmed-before-cas", drained && beforeCAS && replayed && createdAfter == createdBefore && exportAllOnce(rows, append(expected, newRows...)), "restart reconciles the recorded deterministic index, uploads no new object and archives each identity once", observed)
	}
}

func TestAuditExportAwaitResidualKeepsMatchingHoldWithinOneBound(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		matching bool
	}{
		{"matching hold", true},
		{"original bound after rejection", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			// Bounded reads the rig's test deadline, so keep that test outside the bubble.
			r := &exportRig{t: t, storage: newExportStorage(t)}
			synctest.Test(t, func(t *testing.T) {
				g := audit.SourceGeneration{1}
				end := audit.Cursor{Generation: g, Phase: audit.CursorXact, XactID: 7, AuditID: 3}
				earlierEnd := end
				earlierEnd.AuditID--
				seed := func(key string, cursor audit.Cursor) {
					r.storage.seed(key, gcstest.Seed{Metadata: map[string]string{
						"source_generation": g.String(), "end_cursor": cursor.Position(),
					}})
				}
				seed("earlier.ndjson", earlierEnd)
				holds := make(chan chan struct{}, 1)
				earlier, matching := make(chan struct{}), make(chan struct{})
				type result struct {
					object exportIndexObject
					hold   chan struct{}
					found  bool
					at     time.Time
				}
				done := make(chan result, 1)
				began := time.Now()
				go func() {
					object, hold, found := exportAwaitResidual(r, holds, g, end, 0)
					done <- result{object: object, hold: hold, found: found, at: time.Now()}
				}()
				synctest.Wait()
				time.Sleep(exportActionBound / 2)
				holds <- earlier
				synctest.Wait()
				select {
				case <-earlier:
				default:
					t.Error("the rejected earlier CAS hold was not released")
				}
				if c.matching {
					seed("opaque-checkpoint.ndjson", end)
					holds <- matching
				}
				got := <-done
				if c.matching {
					if !got.found || got.hold != matching || got.object.Key != "opaque-checkpoint.ndjson" {
						t.Errorf("selected object=%q hold=%p found=%v, want the matching held CAS", got.object.Key, got.hold, got.found)
					}
					select {
					case <-matching:
						t.Error("the matching CAS hold was released instead of retained")
					default:
						close(matching)
					}
				} else {
					if got.found || got.hold != nil {
						t.Errorf("selected hold=%p found=%v without a matching index", got.hold, got.found)
					}
					if elapsed := got.at.Sub(began); elapsed != exportActionBound {
						t.Errorf("rejection changed the wait's bound: elapsed=%v, want %v", elapsed, exportActionBound)
					}
				}
			})
		})
	}
}
