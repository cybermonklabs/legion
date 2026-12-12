package cistore_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// The state table supplies its webhook row from this package so cistore's internal tests never
// import a package that depends on cistore.
func TestTheRevisionStateTable(t *testing.T) {
	cistore.RevisionStateTableForTest(t, TestTwoSlotsBackpressureAThirdHealthyRecordCommit)
}

// signGitHub is GitHub's signature of body under secret, its X-Hub-Signature-256.
func signGitHub(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// deliverCheckRun is the listener's webhook answer to a delivery of the captured check run
// (contracts/testdata/ci/check_run-completed.json) as run id, queued, on capturedEvidenceRun's head:
// changed are check_run.id, its status, conclusion and completion, and the repository's owner.
func deliverCheckRun(t *testing.T, handler func(*httptest.ResponseRecorder, []byte, string), id uint64, delivery string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := os.ReadFile("../contracts/testdata/ci/check_run-completed.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	run := body["check_run"].(map[string]any)
	run["id"], run["status"], run["conclusion"], run["completed_at"] = id, "queued", nil, nil
	run["app"].(map[string]any)["slug"] = cistore.CapturedEvidenceRunForTest(t).AppSlug
	body["action"] = "created"
	body["repository"].(map[string]any)["owner"].(map[string]any)["login"] = cistore.CapturedEvidenceRunForTest(t).Owner
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	handler(rr, encoded, delivery)
	return rr
}

// Two slots backpressure a third healthy change while the stream takes revisions: with the head's
// kept and current revisions owed, the third change waits before it commits, and commits once the
// stream's acknowledgement of the kept one frees a slot; a third change whose deadline passes first
// commits nothing, its refusal counted and logged and its webhook delivery answered failed, and the
// same delivery again commits and is published in order. No head ever owes a third revision.
func TestTwoSlotsBackpressureAThirdHealthyRecordCommit(t *testing.T) {
	r := cistore.NewRevisionRigForTest(t, cistore.EvidenceBucketConfigForTest())
	r.MakeStreamForTest(t, nil)
	durable := r.DurableForTest(t)
	writes := cistore.WatchHeadWritesForTest(t, r.ConnectionForTest())
	handle := &cistore.RevisionPublishHandleForTest{JetStream: r.JetStreamForTest()}
	r.StartLoopForTest(t, r.StoreForTest(), cistore.RevisionLoopConfig{Revisions: handle, Send: true})
	waiting := make(chan struct{}, 16)
	r.SetSlotHookForTest(func(cievidence.Head) {
		select {
		case waiting <- struct{}{}:
		default:
		}
	})
	const secret = "s"
	gh := webhook.GitHubHandler(secret, "@legion", "", nil, r.StoreForTest(), bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	handler := func(rr *httptest.ResponseRecorder, body []byte, delivery string) {
		req := httptest.NewRequest("POST", "/webhook/github", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Delivery", delivery)
		req.Header.Set("X-GitHub-Event", "check_run")
		req.Header.Set("X-Hub-Signature-256", signGitHub(secret, body))
		gh.ServeHTTP(rr, req)
	}

	o := cistore.CapturedRunAtForTest(t, "queued")
	head := cievidence.Head{Owner: o.Owner, Repo: o.Repo, SHA: o.SHA}
	cistore.ObserveEvidenceForTest(t, r.StoreForTest(), o)
	r.ReceiveForTest(t, durable, 1)
	r.AwaitSnapshotForTest(t, head, "the first revision marked", func(snap cistore.RevisionHeadSnapshotForTest) bool {
		return snap.ActivatedForTest() && len(snap.OwedForTest()) == 0
	})

	// fill holds the next publish and fills both slots: the change in progress, whose send is held,
	// and a second run's change, which keeps it.
	fill := func(changes ...contracts.CIObservation) (func(), []uint64) {
		entered := make(chan int, 4)
		release := handle.HoldPublishesForTest(entered)
		var seqs []uint64
		for i, change := range changes {
			cistore.ObserveEvidenceForTest(t, r.StoreForTest(), change)
			seqs = append(seqs, r.SnapshotForTest(t, head).SourceSeqForTest())
			if i == 0 {
				testwait.Receive(t, "the held publish of the first change", entered)
			}
		}
		snap := r.SnapshotForTest(t, head)
		if owed := snap.OwedForTest(); len(owed) != 2 || owed[0].Seq != seqs[0] || owed[1].Seq != seqs[1] {
			t.Fatalf("the two changes owe %+v, want the held one kept and the second current", owed)
		}
		return release, seqs
	}

	second := cistore.CapturedRunAtForTest(t, "queued")
	second.CheckRunID += 10
	release, held := fill(cistore.CapturedRunAtForTest(t, "in_progress"), second)
	frontier := r.SnapshotForTest(t, head).FrontierForTest()
	third := cistore.CapturedRunAtForTest(t, "queued")
	third.CheckRunID += 20
	done := make(chan error, 1)
	go func() {
		_, err := r.StoreForTest().Record(context.Background(), third)
		done <- err
	}()
	testwait.Receive(t, "the third change to wait for a slot", waiting)
	if snap := r.SnapshotForTest(t, head); snap.FrontierForTest() != frontier {
		t.Fatalf("the third change wrote the head (frontier %d, was %d) before a slot freed", snap.FrontierForTest(), frontier)
	}
	release()
	if err := testwait.Receive(t, "the third change once a slot freed", done); err != nil {
		t.Fatalf("the third change failed once a slot freed: %v", err)
	}
	// The head's ledger numbers its transitions in the order they committed. The watch records each
	// write on its subscription's own goroutine, which Record's return does not wait for, so the
	// order is read once the watch holds both transitions.
	type slotOrder struct{ ackAt, thirdAt uint64 }
	order := testwait.Until(t, "the acknowledgement that freed a slot and the third change among the head's writes", func() (slotOrder, bool) {
		var at slotOrder
		for _, msg := range writes.AllForTest() {
			ledger := cistore.LedgerOfForTest(t, msg)
			switch {
			case ledger.Delta.Kind == cistore.RevisionTransitionAckForTest && ledger.Delta.Seq == held[0]:
				at.ackAt = ledger.Transition
			case ledger.Delta.Kind == cistore.RevisionTransitionChangeForTest && ledger.Delta.Seq > held[1] && at.thirdAt == 0:
				at.thirdAt = ledger.Transition
			}
		}
		return at, at.ackAt != 0 && at.thirdAt != 0
	})
	if order.ackAt == 0 || order.thirdAt <= order.ackAt {
		t.Fatalf("the third change committed at %d, the acknowledgement that freed its slot at %d", order.thirdAt, order.ackAt)
	}
	got := r.ReceiveForTest(t, durable, 3)
	committed := r.SnapshotForTest(t, head).SourceSeqForTest()
	for i, want := range []uint64{held[0], held[1], committed} {
		if got[i].RevisionForTest().Seq != want || got[i].RevisionForTest().LowestSeq != want {
			t.Fatalf("revision %d covers %d to %d, want the change %d alone", i, got[i].RevisionForTest().LowestSeq, got[i].RevisionForTest().Seq, want)
		}
	}
	r.AwaitSnapshotForTest(t, head, "every revision marked", func(snap cistore.RevisionHeadSnapshotForTest) bool { return len(snap.OwedForTest()) == 0 })

	// A third change whose deadline passes before a slot frees commits nothing.
	fourth := cistore.CapturedRunAtForTest(t, "queued")
	fourth.CheckRunID += 30
	fifth := cistore.CapturedRunAtForTest(t, "completed")
	fifth.CheckRunID += 30
	release, held = fill(fourth, fifth)
	frontier = r.SnapshotForTest(t, head).FrontierForTest()
	refusedID := cistore.CapturedEvidenceRunForTest(t).CheckRunID + 40
	if rr := deliverCheckRun(t, handler, refusedID, "refused"); rr.Code == 200 {
		t.Fatalf("the delivery whose change found no slot was answered %d, want it failed for the redelivery", rr.Code)
	}
	if snap := r.SnapshotForTest(t, head); snap.FrontierForTest() != frontier {
		t.Fatal("the refused change wrote the head")
	}
	repo := head.Owner + "/" + head.Repo
	if n := r.RefusalsForTest(repo, cistore.RevisionRefusedSlotsFullForTest); n != 1 {
		t.Fatalf("%d refusals counted for full slots, want one", n)
	}
	lines := cistore.LoggedLinesForTest(r.LogsForTest(), "ci evidence record refused")
	if len(lines) != 1 || lines[0]["refusal"] != cistore.RevisionRefusedSlotsFullForTest || lines[0]["sha"] != head.SHA || lines[0]["repo"] != repo {
		t.Fatalf("the refusal's lines: %v", lines)
	}
	release()
	if rr := deliverCheckRun(t, handler, refusedID, "redelivered"); rr.Code != 200 {
		t.Fatalf("the delivery again was answered %d, want it taken", rr.Code)
	}
	got = r.ReceiveForTest(t, durable, 3)
	committed = r.SnapshotForTest(t, head).SourceSeqForTest()
	for i, want := range []uint64{held[0], held[1], committed} {
		if got[i].RevisionForTest().Seq != want {
			t.Fatalf("revision %d is %d, want %d", i, got[i].RevisionForTest().Seq, want)
		}
	}
	carried := false
	for _, run := range got[2].RevisionForTest().Record.CheckRuns {
		carried = carried || uint64(run.ID) == refusedID
	}
	if !carried {
		t.Fatalf("the redelivered change's revision does not carry its run %d", refusedID)
	}
	cistore.AssertNoHeadOwesAThirdForTest(t, r.EvidenceForTest(), writes)
}
