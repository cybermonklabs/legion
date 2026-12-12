package cistore

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// A published failure survives an unresolved interval in the persisted PR projection and either
// evidence expiry path. An equal observation from another source refreshes the PR record without
// changing evidence, so it outlives evidence. The surviving marker guards the recreated series
// above its old evidence sequence; neither a late success nor the real summary pass passes it.
func TestASettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiry(t *testing.T) {
	for _, path := range expiryPaths {
		t.Run(path.name, func(t *testing.T) {
			g := newGuardRig(t)
			r := g.bridgeRig
			o := capturedEvidenceRun(t)
			o.Conclusion = "failure"
			key := Key(o.Owner, o.Repo, o.Number, o.SHA)
			pub := &recPub{}
			logger := logging.New("test")
			logJSON := func(label string, value any) {
				t.Helper()
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s: %s", label, raw)
			}

			if _, err := r.store.Record(t.Context(), o); err != nil {
				t.Fatal(err)
			}
			failed := onlySettlement(t, r.settleNow(t, pub, logger, key), "initial failure")
			failedRun := runOf(t, failed, o.CheckName)
			if failedRun.ID != uint64(o.CheckRunID) || failedRun.Conclusion != "failure" {
				t.Fatalf("the initial settlement is not the captured run's failure: %+v", failed)
			}
			published := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
			logJSON("published failure", pub.last())
			logJSON("PR after failure publication", published)

			late := o
			late.Conclusion = "success"
			if _, err := r.store.Record(t.Context(), late); err != nil {
				t.Fatal(err)
			}
			unresolved := evidenceOf(t, r.store, o)
			if len(unresolved.Record.CheckRuns) != 1 {
				t.Fatalf("the unresolved evidence has %d runs, want one", len(unresolved.Record.CheckRuns))
			}
			run := unresolved.Record.CheckRuns[0]
			projection := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
			logJSON("unresolved evidence", unresolved)
			logJSON("PR during unresolved interval", projection)
			if !run.Unresolved || run.Conclusion != cievidence.ConclusionFailure {
				t.Fatalf("the differing observation did not leave the failed run unresolved: %+v", run)
			}
			if check := projection.Checks[o.CheckName]; check.Status != "in_progress" || check.Conclusion != "" || settlementReady(projection) {
				t.Fatalf("the unresolved PR projection is not running with an empty conclusion: %+v", projection)
			}
			if projection.Generation <= published.Generation || projection.Claim != nil || projection.SettledEmitted {
				t.Fatalf("the unresolved projection did not re-arm the published failure: %+v", projection)
			}

			// Dispatch's equal observation names the same PR from another source. Only that record's
			// listing changes, renewing its physical TTL without renewing evidence's deadline.
			_, _, beforeRefresh := storedRaw(t, r.store, key)
			r.fake.Advance(time.Hour)
			if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{late}); err != nil {
				t.Fatal(err)
			}
			retained := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
			_, _, refreshed := storedRaw(t, r.store, key)
			if refreshed <= beforeRefresh || retained.Ext == nil || retained.Ext.Listing.By != listedByRead ||
				evidenceOf(t, r.store, o).Seq != unresolved.Seq || retained.Generation != projection.Generation {
				t.Fatalf("the cross-source equal observation did not refresh only the PR record: %+v", retained)
			}
			priorSeq := retained.Ext.EvidenceSeq
			g.expire(t, path, o)
			if value, _, err := r.store.readEvidence(t.Context(), evidenceHeadOf(o)); err != nil || value.Seq != 0 {
				t.Fatalf("the evidence record did not expire: %+v, %v", value, err)
			}
			logJSON("PR retained across evidence expiry", getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA))
			g.discharge(t, o)
			if _, err := r.store.Record(t.Context(), late); err != nil {
				t.Fatal(err)
			}
			recreated := evidenceOf(t, r.store, o)
			logJSON("recreated evidence", recreated)
			logJSON("PR before attempted settlement", getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA))

			// No read answer or extra observation refreshes the projection before this actual pass.
			after := r.settleNow(t, pub, logger, key)
			logJSON("PR after attempted settlement", getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA))
			logJSON("all published envelopes", pub.all())
			for _, settlement := range after {
				got := runOf(t, settlement, o.CheckName)
				if settlement.Generation > failed.Generation && got.ID == failedRun.ID && got.Conclusion == "success" {
					t.Fatalf("published success for already-published failed run %d: failure generation %d snapshot %s; success generation %d snapshot %s; envelope %s",
						got.ID, failed.Generation, failed.Snapshot, settlement.Generation, settlement.Snapshot, pub.last().Payload)
				}
			}
			if recreated.Seq <= priorSeq {
				t.Fatalf("the recreated sequence %d does not exceed the retained PR record's %d", recreated.Seq, priorSeq)
			}
			if guard := liveGuard(t, recreated, o); guard.Seq != recreated.LowestSeq {
				t.Fatalf("the marker guarded at %d, want the new series' first version %d", guard.Seq, recreated.LowestSeq)
			}
			assertEvidenceAsk(t, r.store, o, true)
			g.assertSeeded(t, 1, o, recreated.Series, guardByMarker)
		})
	}
}
