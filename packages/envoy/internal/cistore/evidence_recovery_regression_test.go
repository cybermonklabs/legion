package cistore

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/logging"
)

// A published failure must survive an unresolved interval in the persisted PR projection,
// followed by evidence expiry and a late success for that same check-run id. The rig's clock
// advances by the evidence bucket's physical MaxAge (EvidenceBucketConfig) before the expiry, as
// the bucket's backstop removes a head's values only after it, so the late success's new series
// takes a sequence above the one the PR record holds.
func TestASettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiry(t *testing.T) {
	r := newBridgeRig(t)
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

	if err := r.store.Record(t.Context(), o); err != nil {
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
	if err := r.store.Record(t.Context(), late); err != nil {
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

	r.fake.Advance(EvidenceBucketConfig().TTL)
	r.expireEvidence(t)
	if value, _, err := r.store.readEvidence(t.Context(), evidenceHeadOf(o)); err != nil || value.Seq != 0 {
		t.Fatalf("the evidence record did not expire: %+v, %v", value, err)
	}
	logJSON("PR retained across evidence expiry", getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA))
	if err := r.store.Record(t.Context(), late); err != nil {
		t.Fatal(err)
	}
	logJSON("recreated evidence", evidenceOf(t, r.store, o))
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
}
