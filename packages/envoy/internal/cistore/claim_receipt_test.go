package cistore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// receiptCrash stops the real publishing path after the publisher stored its first envelope,
// before its final MarkSettled. Only production markPublishing creates the receipt.
func receiptCrash(t *testing.T) (*verifyOnRow, State, contracts.Envelope) {
	t.Helper()
	v := newVerifyOnRow(t, logging.New("test"))
	first := runStuck(t, func(pub Publisher) { v.za.pass(pub, logging.New("first"), v.now) })
	marked, _ := recordRunsStored(t, v.a)
	if !marked.publishingMarked() || !marked.Ext.Publishing.Receipt.complete() {
		t.Fatalf("the real publication stored no complete receipt: %+v", marked)
	}
	receipt := marked.Ext.Publishing.Receipt
	digest := sha256.Sum256([]byte(first.Payload))
	if receipt.Request != v.old || receipt.Stream != streamOf(t, v.r.writer) || receipt.Digest != hex.EncodeToString(digest[:]) {
		t.Fatalf("the receipt %+v does not bind the original request and exact stored Payload %s", receipt, first.Payload)
	}
	return v, marked, first
}

func deleteReceiptRequest(t *testing.T, v *verifyOnRow) uint64 {
	t.Helper()
	if err := v.r.writer.DoneVerifying(t.Context(), verifyHead, v.old); err != nil {
		t.Fatalf("DoneVerifying: %v", err)
	}
	if _, held := heldRequest(t, v.a); held {
		t.Fatal("DoneVerifying left the request key alive")
	}
	return testnats.LastSequence(t, v.r.conn, bus.CIStateBucket, verifyKeyPrefix+"."+verifyRecordKey)
}

func requireRequestUnchanged(t *testing.T, v *verifyOnRow, revision uint64) {
	t.Helper()
	if got := testnats.LastSequence(t, v.r.conn, bus.CIStateBucket, verifyKeyPrefix+"."+verifyRecordKey); got != revision {
		t.Fatalf("recovery wrote a forbidden new verify request: request subject moved from %d to %d", revision, got)
	}
}

func recoverReceipt(t *testing.T, v *verifyOnRow, original State) {
	t.Helper()
	_, revision := recordRunsStored(t, v.b)
	cachedAt(t, v.b, verifyRecordKey, revision)
	v.r.fake.Set(v.later)
	v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
	wait, held := waiting(v.zb)
	taken, _ := recordRunsStored(t, v.b)
	if !held || wait.requested != v.old || wait.stream != original.Ext.Publishing.Receipt.Stream || !wait.bound ||
		taken.Claim == nil || taken.Ext == nil || !sameClaim(*taken.Claim, SettlementClaim{
		ID: original.Claim.ID, Hash: original.Claim.Hash, Generation: original.Generation, ClaimedAt: v.later.UnixMilli(),
	}) || !reflect.DeepEqual(taken.Ext.Publishing, original.Ext.Publishing) || v.pubB.count() != 0 {
		t.Fatalf("takeover replaced the receipt, request or identity, or published before its fence: wait %+v, state %+v", wait, taken)
	}
	requireVerifyHolderFenced(t, v.a, original, v.old, v.later.UnixMilli())
	v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
}

func requireReceiptStop(t *testing.T, v *verifyOnRow, old State, at time.Time) State {
	t.Helper()
	stopped, _ := recordRunsStored(t, v.b)
	if stopped.Claim != nil || stopped.Generation != old.Generation+1 || stopped.SettledEmitted ||
		(stopped.Ext != nil && stopped.Ext.Publishing != nil) || stopped.VerifyStopped != old.Claim.Hash ||
		stopped.VerifyStops != 1 || stopped.VerifyRetryAt != at.UnixMilli()+verifyBackoffAfter(1).Milliseconds() || v.pubB.count() != 0 {
		t.Fatalf("unknown or unanswered history did not take the existing stop/gen/backoff fence: %+v, publications %d", stopped, v.pubB.count())
	}
	requireVerifyHolderFenced(t, v.a, old, v.old, at.UnixMilli())
	return stopped
}

func TestReceiptRecoveryKeepsAnsweredSurvivingAndNormallyDeletedRequestsDistinct(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		name := "answered surviving"
		if deleted {
			name = "answered normally deleted"
		}
		t.Run(name, func(t *testing.T) {
			v, original, first := receiptCrash(t)
			requestRevision := v.old
			if deleted {
				requestRevision = deleteReceiptRequest(t, v)
			}
			recoverReceipt(t, v, original)
			if v.pubB.count() != 1 {
				t.Fatalf("completed original authorization recovered %d publications, want one without another request or answer", v.pubB.count())
			}
			v.sameIdentity(t, first, v.pubB.last())
			settled, _ := recordRunsStored(t, v.b)
			if !settled.SettledEmitted || settled.Claim != nil || settled.Generation != original.Generation ||
				settled.SettledHash != original.Claim.Hash || (settled.Ext != nil && settled.Ext.Publishing != nil) {
				t.Fatalf("recovery failed to settle the original generation and clear its receipt: %+v", settled)
			}
			if deleted {
				requireRequestUnchanged(t, v, requestRevision)
				if _, held := heldRequest(t, v.b); held {
					t.Fatal("answered/deleted recovery recreated the request key")
				}
			}
		})
	}
}

func TestReceiptRecoveryStopsUnansweredDeletedMarkedAndUnmarkedClaims(t *testing.T) {
	for _, marked := range []bool{false, true} {
		name := "unmarked"
		if marked {
			name = "older mark without a receipt"
		}
		t.Run(name, func(t *testing.T) {
			v := newPendingVerifyOnRow(t, logging.New("test"))
			if marked {
				changeRecord(t, v.a, "an older unanswered publishing mark", setPublishing)
			}
			old, _ := recordRunsStored(t, v.a)
			deleted := deleteReceiptRequest(t, v)
			v.r.fake.Set(v.later)
			_, revision := recordRunsStored(t, v.b)
			cachedAt(t, v.b, verifyRecordKey, revision)
			v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
			stopped := requireReceiptStop(t, v, old, v.later)
			answer(t, v.r.writer, v.old, v.a, v.b)
			v.za.pass(v.pubA, logging.New("late holder"), v.later.UnixMilli())
			v.zb.pass(v.pubB, logging.New("late answer"), v.later.UnixMilli())
			if after, _ := recordRunsStored(t, v.b); after.Claim != nil || after.Generation != stopped.Generation ||
				after.VerifyRetryAt != stopped.VerifyRetryAt || v.pubA.count() != 0 || v.pubB.count() != 0 {
				t.Fatalf("a late answer revived an unanswered/deleted episode: %+v", after)
			}
			requireRequestUnchanged(t, v, deleted)
		})
	}
}

func TestReceiptRecoveryFailsClosedWhenOriginalHistoryIsLost(t *testing.T) {
	for _, row := range []struct {
		name string
		lose func(*State)
	}{
		{"only digest lost", func(st *State) { st.Ext.Publishing.Receipt.Digest = "" }},
		{"complete digest mismatched", func(st *State) { st.Ext.Publishing.Receipt.Digest = strings.Repeat("0", 64) }},
		{"receipt lost", func(st *State) { st.Ext.Publishing.Receipt = nil }},
		{"mark lost", clearPublishing},
		{"entire extension lost", func(st *State) { st.Ext = nil }},
		{"wrong receipt request", func(st *State) { st.Ext.Publishing.Receipt.Request++ }},
		{"wrong receipt stream", func(st *State) { st.Ext.Publishing.Receipt.Stream++ }},
		{"wrong mark identity", func(st *State) { st.Ext.Publishing.ClaimID = claimIDPrefix + id.New() }},
		{"wrong mark generation", func(st *State) { st.Ext.Publishing.Generation++ }},
		{"wrong mark snapshot", func(st *State) { st.Ext.Publishing.Snapshot = strings.Repeat("0", 64) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			v, original, _ := receiptCrash(t)
			deleted := deleteReceiptRequest(t, v)
			changeRecord(t, v.a, row.name, row.lose)
			_, revision := recordRunsStored(t, v.b)
			cachedAt(t, v.b, verifyRecordKey, revision)
			v.r.fake.Set(v.later)
			v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
			// A complete but corrupted digest is detected when rebuilding the bound envelope.
			v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
			requireReceiptStop(t, v, original, v.later)
			requireRequestUnchanged(t, v, deleted)
		})
	}
}

// A merge-window run changes SummaryOf but not State.snapshot.
func receiptWindow(st *State, run checkRunID) {
	st.Checks["merge-window"] = Check{Name: "merge-window", CheckRunID: run, Status: "completed", Conclusion: "success", MergeWindow: true}
}

func receiptStatusObservation() contracts.StatusObservation {
	return contracts.StatusObservation{
		Owner: verifyHead.Owner, Repo: verifyHead.Repo, Number: verifyHead.Number, SHA: verifyHead.SHA,
		ID: "701", Context: "ci/receipt", State: "success", CreatedAt: "2026-11-22T00:04:00Z",
		URL: "https://ci.example.com/receipt", CreatorLogin: "ci-bot", CreatorID: "1",
	}
}

// receiptStatusRow adds a real terminal status before the episode's first authorization.
// A newer status of the same state can then change Payload metadata without changing Hash.
func receiptStatusRow(t *testing.T) (*verifyOnRow, contracts.StatusObservation) {
	t.Helper()
	v := newPendingVerifyOnRow(t, logging.New("test"))
	status := receiptStatusObservation()
	if changed, err := v.r.writer.RecordStatus(t.Context(), status); err != nil || !changed {
		t.Fatalf("record the status before the publication episode: changed %v, %v", changed, err)
	}
	_, revision := recordRunsStored(t, v.a)
	cachedAt(t, v.a, verifyRecordKey, revision)
	// The new context invalidated the original claim. Reclaim it, then claim the
	// new snapshot and write that new episode's ordinary first request.
	v.za.pass(v.pubA, logging.New("new snapshot"), v.now)
	v.za.pass(v.pubA, logging.New("new episode"), v.now)
	v.old = asked(t, v.za)
	answer(t, v.r.writer, v.old, v.a, v.b)
	v.claimed, _ = recordRunsStored(t, v.a)
	if v.claimed.Claim == nil || v.claimed.Statuses[status.Context].State != status.State ||
		v.claimed.publishingMarked() || v.pubA.count() != 0 {
		t.Fatalf("the status fixture is not an authorized, unpublished episode: %+v", v.claimed)
	}
	v.expired = time.UnixMilli(v.claimed.Claim.ClaimedAt).Add(verifyClaimWindow)
	v.later = v.expired.Add(time.Minute)
	return v, status
}

func TestReceiptRecoveryRejectsHashNeutralPayloadDrift(t *testing.T) {
	t.Run("the same terminal status without metadata drift recovers", func(t *testing.T) {
		v, _ := receiptStatusRow(t)
		first := runStuck(t, func(pub Publisher) { v.za.pass(pub, logging.New("first"), v.now) })
		original, _ := recordRunsStored(t, v.a)
		deleted := deleteReceiptRequest(t, v)
		recoverReceipt(t, v, original)
		if v.pubB.count() != 1 {
			t.Fatalf("the unchanged status receipt recovered %d publications, want one", v.pubB.count())
		}
		v.sameIdentity(t, first, v.pubB.last())
		settled, _ := recordRunsStored(t, v.b)
		if !settled.SettledEmitted || settled.Generation != original.Generation || settled.Claim != nil ||
			(settled.Ext != nil && settled.Ext.Publishing != nil) {
			t.Fatalf("the no-drift pair did not finish the original episode and clear its receipt: %+v", settled)
		}
		requireRequestUnchanged(t, v, deleted)
	})
	v, status := receiptStatusRow(t)
	first := runStuck(t, func(pub Publisher) { v.za.pass(pub, logging.New("first"), v.now) })
	original, _ := recordRunsStored(t, v.a)
	deleted := deleteReceiptRequest(t, v)
	status.ID, status.CreatedAt = "702", "2026-11-22T00:06:00Z"
	status.URL, status.Description = "https://ci.example.com/receipt-new", "new metadata, same terminal state"
	if changed, err := v.r.writer.RecordStatus(t.Context(), status); err != nil || !changed {
		t.Fatalf("record hash-neutral status metadata drift: changed %v, %v", changed, err)
	}
	drifted, revision := recordRunsStored(t, v.b)
	candidate, err := settlementEnvelope(drifted, v.now)
	if err != nil || drifted.Generation != original.Generation || drifted.Hash() != original.Hash() || candidate.Payload == first.Payload ||
		!reflect.DeepEqual(drifted.Ext.Publishing, original.Ext.Publishing) || !sameClaim(*drifted.Claim, *original.Claim) {
		t.Fatalf("the fixture must change Payload without changing snapshot: %v, before %s, after %s", err, first.Payload, candidate.Payload)
	}
	cachedAt(t, v.b, verifyRecordKey, revision)
	v.r.fake.Set(v.later)
	v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
	v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
	requireReceiptStop(t, v, original, v.later)
	requireRequestUnchanged(t, v, deleted)
}

func TestReceiptMarkCASBindsItsOwnPayloadAndTheLaterReadOnlyFences(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		name := "drift between authorization and mark"
		if conflict {
			name = "drift conflicts with the first mark CAS"
		}
		t.Run(name, func(t *testing.T) {
			v := newVerifyOnRow(t, logging.New("test"))
			var basis State
			if conflict {
				v.a.casHook = func(key string) {
					v.a.casHook = nil
					changeRecord(t, v.b, "change Payload before the mark CAS commits", func(st *State) { receiptWindow(st, 901) })
				}
			}
			v.a.markHook = func(committed bool) {
				if !committed {
					if !conflict {
						changeRecord(t, v.b, "change Payload before the mark", func(st *State) { receiptWindow(st, 901) })
					}
					return
				}
				basis, _ = recordRunsStored(t, v.a)
				changeRecord(t, v.b, "change Payload after the bound mark", func(st *State) { receiptWindow(st, 902) })
			}
			v.za.pass(v.pubA, logging.New("holder"), v.now)
			v.a.markHook, v.a.casHook = nil, nil
			if v.pubA.count() != 1 || basis.Claim == nil || basis.Checks["merge-window"].CheckRunID != 901 {
				t.Fatalf("the CAS did not bind the record it replaced: basis %+v, publications %d", basis, v.pubA.count())
			}
			payload, err := json.Marshal(SummaryOf(basis))
			if err != nil || v.pubA.last().Payload != string(payload) {
				t.Fatalf("the later fence rerendered different Payload: %v, published %s, bound %s", err, v.pubA.last().Payload, payload)
			}
			settled, _ := recordRunsStored(t, v.a)
			if settled.Generation != basis.Generation+1 || settled.SettledEmitted || settled.EmittedCount != 1 || settled.Claim != nil ||
				settled.SettledHash != basis.Claim.Hash || (settled.Ext != nil && settled.Ext.Publishing != nil) {
				t.Fatalf("final MarkSettled lost the post-mark merge-window rearm: %+v", settled)
			}
		})
	}
}

func TestReceiptRecoveryKeepsOriginalRequestWhenItsKeyIsReplaced(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "valid receipt"
		if lost {
			name = "newer answer cannot repair a lost receipt"
		}
		t.Run(name, func(t *testing.T) {
			v, original, first := receiptCrash(t)
			deleteReceiptRequest(t, v)
			newer, err := v.b.requestVerify(t.Context(), verifyHead, original.Generation+1, claimIDPrefix+id.New())
			if err != nil {
				t.Fatal(err)
			}
			answer(t, v.r.writer, newer, v.a, v.b)
			if lost {
				changeRecord(t, v.a, "lose the original digest before an unrelated newer answer", func(st *State) { st.Ext.Publishing.Receipt.Digest = "" })
				_, revision := recordRunsStored(t, v.b)
				cachedAt(t, v.b, verifyRecordKey, revision)
				v.r.fake.Set(v.later)
				v.zb.pass(v.pubB, logging.New("successor"), v.later.UnixMilli())
				requireReceiptStop(t, v, original, v.later)
			} else {
				recoverReceipt(t, v, original)
				if v.pubB.count() != 1 {
					t.Fatalf("original completed authorization did not recover: %d publications", v.pubB.count())
				}
				v.sameIdentity(t, first, v.pubB.last())
			}
			if got := storedRequest(t, v.b); got != newer {
				t.Fatalf("recovery replaced or deleted the unrelated newer request at %d: got %d", newer, got)
			}
			requireRequestUnchanged(t, v, newer)
		})
	}
}

func TestReceiptOfARecreatedStreamCannotAuthorizeRecovery(t *testing.T) {
	v, original, _ := receiptCrash(t)
	deleteReceiptRequest(t, v)
	if err := v.r.js.DeleteKeyValue(t.Context(), bus.CIStateBucket); err != nil {
		t.Fatal(err)
	}
	if _, err := v.r.js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{v.a, v.b} {
		if err := s.Rewatch(t.Context(), v.r.conn); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	putRaw(t, v.b, verifyRecordKey, raw)
	_, revision := recordRunsStored(t, v.b)
	cachedAt(t, v.b, verifyRecordKey, revision)
	if current := streamOf(t, v.r.writer); current == original.Ext.Publishing.Receipt.Stream {
		t.Fatal("the fixture did not recreate the stream")
	}
	v.r.fake.Set(v.later)
	v.zb = testSummarizer(v.b, 0)
	v.zb.pass(v.pubB, logging.New("new stream"), v.later.UnixMilli())
	requireReceiptStop(t, v, original, v.later)
	if _, held := heldRequest(t, v.b); held {
		t.Fatal("an old-stream receipt wrote a request in the recreated stream")
	}
}

func TestReceiptSurvivesCurrentRestoreWithoutTakingOwnershipAndClearsOnRearm(t *testing.T) {
	v, original, first := receiptCrash(t)
	deleteReceiptRequest(t, v)
	changeRecord(t, v.a, "retain only the complete mark beside legacy record fields", func(st *State) {
		st.Ext = &RecordExt{Publishing: st.Ext.Publishing}
	})
	run := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	if _, err := v.r.writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil {
		t.Fatal(err)
	}
	restored, _ := recordRunsStored(t, v.b)
	if derivedExt(restored.Ext) == nil || !sameClaim(*restored.Claim, *original.Claim) || restored.Generation != original.Generation ||
		!reflect.DeepEqual(restored.Ext.Publishing, original.Ext.Publishing) {
		t.Fatalf("the restoring writer dropped receipt fields or took ownership: before %+v, after %+v", original, restored)
	}
	recoverReceipt(t, v, restored)
	if v.pubB.count() != 1 {
		t.Fatalf("the restored complete receipt did not recover: %d publications", v.pubB.count())
	}
	v.sameIdentity(t, first, v.pubB.last())
}

func TestReceiptIsClearedByTheLegacyGuardRearmWithoutTakingOwnership(t *testing.T) {
	v, original, _ := receiptCrash(t)
	v.r.expireEvidence(t)
	changeRecord(t, v.a, "retain a receipt on a legacy-shaped record", func(st *State) { st.Ext = &RecordExt{Publishing: st.Ext.Publishing} })
	run := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	if _, err := v.r.writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil {
		t.Fatal(err)
	}
	guarded, _ := recordRunsStored(t, v.b)
	if guarded.Generation != original.Generation+1 || guarded.Claim == nil || !sameClaim(*guarded.Claim, *original.Claim) ||
		guarded.Ext == nil || guarded.Ext.Publishing != nil || settlementReady(guarded) {
		t.Fatalf("the legacy guard failed to clear the obsolete receipt at its rearm or took ownership: %+v", guarded)
	}
}

func TestReceiptLostBeforeTheSameHoldersRetryCannotBeMintedAgain(t *testing.T) {
	v := newVerifyOnRow(t, logging.New("test"))
	pub := &storingThenFailingPub{fails: 1}
	v.za.pass(pub, logging.New("first"), v.now)
	original, _ := recordRunsStored(t, v.a)
	if !original.publishingMarked() || !original.Ext.Publishing.Receipt.complete() {
		t.Fatal("the ambiguous publication did not retain its receipt")
	}
	deleted := deleteReceiptRequest(t, v)
	changeRecord(t, v.a, "older writer drops the complete extension", func(st *State) { st.Ext = nil })
	_, revision := recordRunsStored(t, v.a)
	cachedAt(t, v.a, verifyRecordKey, revision)
	retry := time.UnixMilli(v.now).Add(authorizationRetry)
	v.r.fake.Set(retry)
	v.za.pass(pub, logging.New("retry"), retry.UnixMilli())
	if copies := pub.copies(); len(copies) != 1 {
		t.Fatalf("unknown earlier bytes were certified by minting another receipt: %+v", copies)
	}
	requireReceiptStop(t, v, original, retry)
	requireRequestUnchanged(t, v, deleted)
}

func TestReceiptAtTheRecordBoundStopsWithoutDroppingEvidence(t *testing.T) {
	v, status := receiptStatusRow(t)
	base, _ := recordRunsStored(t, v.a)
	raw, _, _ := storedRaw(t, v.a, verifyRecordKey)
	// Terminal status descriptions occur in both Statuses and AllStatuses. Fill those
	// actual evidence fields, leaving room for a sequence digit but no receipt.
	status.ID, status.CreatedAt = "702", "2026-11-22T00:06:00Z"
	status.Description = strings.Repeat("x", (maxRecordBytes-len(raw)-64)/2)
	if changed, err := v.r.writer.RecordStatus(t.Context(), status); err != nil || !changed {
		t.Fatalf("fill real status evidence to the existing record bound: changed %v, %v", changed, err)
	}
	original, revision := recordRunsStored(t, v.a)
	before, _, _ := storedRaw(t, v.a, verifyRecordKey)
	if len(before) > maxRecordBytes || len(before) < maxRecordBytes-128 ||
		original.Generation != base.Generation || original.Hash() != base.Hash() || !sameClaim(*original.Claim, *base.Claim) {
		t.Fatalf("the boundary input is not a full, authorized record with unchanged identity: bytes %d, state %+v", len(before), original)
	}
	cachedAt(t, v.a, verifyRecordKey, revision)
	_, _, held, refusal := v.a.markPublishing(verifyRecordKey, *original.Claim, v.old, streamOf(t, v.r.writer), v.now, 0, false)
	if held || !errors.Is(refusal, bus.ErrTooLarge) {
		t.Fatalf("a receipt beyond the existing encoded record bound was accepted: held %v, %v", held, refusal)
	}
	v.za.pass(v.pubB, logging.New("bounded"), v.now)
	stopped := requireReceiptStop(t, v, original, time.UnixMilli(v.now))
	if !reflect.DeepEqual(stopped.Checks, original.Checks) || !reflect.DeepEqual(stopped.Suites, original.Suites) ||
		!reflect.DeepEqual(stopped.Statuses, original.Statuses) || !reflect.DeepEqual(stopped.Ext, original.Ext) {
		t.Fatal("the committed stop after receipt refusal dropped or changed evidence")
	}
	after, _, _ := storedRaw(t, v.a, verifyRecordKey)
	if len(after) > maxRecordBytes {
		t.Fatalf("the bounded refusal did not commit a bounded stopped record: %d bytes", len(after))
	}
	claim, err := json.Marshal(original.Claim)
	if err != nil {
		t.Fatal(err)
	}
	removed := len(claim) + len(`,"claim":`)
	added := len(after) - len(before) + removed
	if added > removed || len(after) >= len(before) {
		t.Fatalf("releasing the existing claim did not provide room for the stop: before %d, claim %d, added stop/gen fields %d, after %d",
			len(before), removed, added, len(after))
	}
	t.Logf("receipt refusal committed without losing evidence: before=%d B, removed claim=%d B, added stop/gen fields=%d B, after=%d B, bound=%d B; refusal=%v",
		len(before), removed, added, len(after), maxRecordBytes, refusal)
}

func TestReceiptEncodingHasAFixedBound(t *testing.T) {
	mark := PublishingMark{ClaimID: claimIDPrefix + strings.Repeat("f", 32), Generation: math.MaxUint64, Snapshot: strings.Repeat("f", 64)}
	before, err := json.Marshal(mark)
	if err != nil {
		t.Fatal(err)
	}
	mark.Receipt = &publicationReceipt{Request: math.MaxUint64, Stream: math.MinInt64, Digest: strings.Repeat("f", 64)}
	after, err := json.Marshal(mark)
	if err != nil || len(after)-len(before) != 149 {
		t.Fatalf("receipt encoding added %d bytes, want its 149-byte maximum: %v", len(after)-len(before), err)
	}
	var decoded PublishingMark
	if err := json.Unmarshal(after, &decoded); err != nil || !reflect.DeepEqual(mark, decoded) {
		t.Fatalf("the complete receipt did not survive record encoding/decoding: %+v, %v", decoded, err)
	}
}

func TestReceiptCannotBeBoundBeforeAuthorization(t *testing.T) {
	v := newPendingVerifyOnRow(t, logging.New("test"))
	_, env, marked, err := v.a.markPublishing(verifyRecordKey, *v.claimed.Claim, v.old, streamOf(t, v.r.writer), v.now, 0, false)
	if err != nil || marked || env.Payload != "" {
		t.Fatalf("the mark CAS bound unanswered bytes: marked %v, envelope %+v, %v", marked, env, err)
	}
	stored, _ := recordRunsStored(t, v.a)
	if stored.publishingMarked() || !sameClaim(*stored.Claim, *v.claimed.Claim) || storedRequest(t, v.a) != v.old {
		t.Fatalf("the refused binding changed the claim or request: %+v", stored)
	}
}

func TestTheOriginalHolderBindsAnAnswerDeletedBeforeItsFirstPublication(t *testing.T) {
	v := newVerifyOnRow(t, logging.New("test"))
	deleted := deleteReceiptRequest(t, v)
	v.za.pass(v.pubA, logging.New("original holder"), v.now)
	if v.pubA.count() != 1 {
		t.Fatalf("the original holder lost its completed answer when DoneVerifying deleted the key: %d publications", v.pubA.count())
	}
	settled, _ := recordRunsStored(t, v.a)
	if !settled.SettledEmitted || settled.Generation != v.claimed.Generation || settled.Claim != nil ||
		(settled.Ext != nil && settled.Ext.Publishing != nil) {
		t.Fatalf("the original holder did not settle and clear its receipt: %+v", settled)
	}
	requireRequestUnchanged(t, v, deleted)
}

func TestAnAnsweredSurvivingRequestCannotReplaceALostFirstPayloadReceipt(t *testing.T) {
	for _, restore := range []bool{false, true} {
		name := "older writer dropped the whole extension"
		if restore {
			name = "current writer restored evidence after receipt loss"
		}
		t.Run(name, func(t *testing.T) {
			v, original, _ := receiptCrash(t)
			changeRecord(t, v.a, "lose first-Payload history but keep the answered request", func(st *State) {
				st.Ext = nil
				st.EmittedCount++
			})
			if restore {
				run := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
				if _, err := v.r.writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil {
					t.Fatal(err)
				}
			}
			_, revision := recordRunsStored(t, v.b)
			cachedAt(t, v.b, verifyRecordKey, revision)
			v.r.fake.Set(v.later)
			v.zb.pass(v.pubB, logging.New("unknown history"), v.later.UnixMilli())
			requireReceiptStop(t, v, original, v.later)
			if v.pubA.count() != 0 {
				t.Fatal("the earlier holder published after losing its first-Payload history")
			}
		})
	}
}

func TestTheOriginalClaimantAdoptsItsAnsweredFirstRequestAfterALostReply(t *testing.T) {
	v := newPendingVerifyOnRow(t, logging.New("test"))
	wait, held := waiting(v.za)
	if !held || !wait.newClaim || wait.fresh || wait.bound {
		t.Fatalf("the fixture did not acquire and write its ordinary first request: %+v", wait)
	}
	// The real first Put is stored. Model only the missing reply in the local wait;
	// the key and the completed answer are written through their real store paths.
	wait.requested = 0
	v.za.keepWait(verifyRecordKey, wait)
	answer(t, v.r.writer, v.old, v.a, v.b)
	_, next, scheduled := v.za.pass(v.pubA, logging.New("adopt the lost reply"), v.now)
	if got := asked(t, v.za); got != v.old || storedRequest(t, v.a) != v.old || v.pubA.count() != 0 {
		t.Fatalf("the original claimant rewrote or lost its answered first request: got %d, want %d", got, v.old)
	}
	if !scheduled || next <= v.now {
		t.Fatalf("the adopted request has no future scheduled check: next %d, scheduled %v, now %d", next, scheduled, v.now)
	}
	// Adoption writes no record, so that pass consumed the answer's change notification.
	// Let the existing scheduler wake the retained wait without another request or answer.
	v.r.fake.Set(time.UnixMilli(next))
	v.za.pass(v.pubA, logging.New("publish the first answer"), next)
	if v.pubA.count() != 1 || v.pubA.last().DedupeKey != settlementKey(v.claimed.Generation) {
		t.Fatalf("the original claimant did not publish its first completed answer under the original identity: %+v", v.pubA.all())
	}
}

func TestAStaleCopyBeforeTheReceiptCannotStopTheSameHoldersRetry(t *testing.T) {
	v := newVerifyOnRow(t, logging.New("test"))
	original := v.a.watcher.KV()
	beforeMark, err := original.WatchHandle().Get(testnats.Context(t), verifyRecordKey)
	if err != nil {
		t.Fatal(err)
	}
	pub := &storingThenFailingPub{fails: 1}
	v.za.pass(pub, logging.New("first"), v.now)
	kept, _ := recordRunsStored(t, v.a)
	if !kept.publishingMarked() || !kept.Ext.Publishing.Receipt.complete() || len(pub.copies()) != 1 {
		t.Fatalf("the first publication did not retain its real receipt: %+v", kept)
	}
	// Only the next direct Get is stale. Authorization and the refusal-confirming
	// leader read still use the real bucket, as in stale_copy_test.go's existing rig.
	kv := &staleOnceKV{KeyValue: original.Legacy(), key: verifyRecordKey}
	useKV(t, v.a, kv)
	t.Cleanup(func() { useKV(t, v.a, original.Legacy()) })
	kv.arm(legacyEntry{beforeMark})
	v.r.fake.Advance(authorizationRetry)
	v.za.pass(pub, logging.New("retry"), v.r.fake.Now().UnixMilli())
	requireOneSettlementIdentity(t, pub.copies(), 2, "retry after a stale copy answered before the first receipt")
	settled, _ := recordRunsStored(t, v.a)
	if kv.staleReads() != 1 || !settled.SettledEmitted || settled.Generation != kept.Generation || settled.Claim != nil ||
		(settled.Ext != nil && settled.Ext.Publishing != nil) || settled.VerifyStops != 0 {
		t.Fatalf("a stale copy's missing receipt stopped or changed a valid retry: served %d, state %+v", kv.staleReads(), settled)
	}
}

func TestAFullUnclaimedRecordRefusesAVerifyClaimWithoutLosingEvidence(t *testing.T) {
	r := newBridgeRig(t)
	s := r.verifyingStore(t)
	readyHead(t, s)
	status := receiptStatusObservation()
	if changed, err := r.writer.RecordStatus(t.Context(), status); err != nil || !changed {
		t.Fatalf("record the unclaimed status: changed %v, %v", changed, err)
	}
	base, _, _ := storedRaw(t, s, verifyRecordKey)
	status.ID, status.CreatedAt = "702", "2026-11-22T00:06:00Z"
	status.Description = strings.Repeat("x", (maxRecordBytes-len(base)-64)/2)
	if changed, err := r.writer.RecordStatus(t.Context(), status); err != nil || !changed {
		t.Fatalf("fill the unclaimed record with real evidence: changed %v, %v", changed, err)
	}
	before, _, revision := storedRaw(t, s, verifyRecordKey)
	if len(before) > maxRecordBytes || len(before) < maxRecordBytes-128 {
		t.Fatalf("the unclaimed boundary input is %d bytes, want just below %d", len(before), maxRecordBytes)
	}
	cachedAt(t, s, verifyRecordKey, revision)
	z, pub := testSummarizer(s, 0), &recPub{}
	var logs logtest.Buffer
	z.pass(pub, logging.NewWithWriter("capacity", &logs), r.fake.Now().UnixMilli())
	after, _, written := storedRaw(t, s, verifyRecordKey)
	if written != revision || !reflect.DeepEqual(after, before) || pub.count() != 0 {
		t.Fatalf("the refused first claim changed the bounded evidence or published: before %d bytes at %d, after %d at %d, publications %d",
			len(before), revision, len(after), written, pub.count())
	}
	if _, held := heldRequest(t, s); held {
		t.Fatal("the refused first claim wrote a verify request")
	}
	if len(warnings(&logs, "checks claim failed")) != 1 ||
		!strings.Contains(logs.String(), bus.ErrTooLarge.Error()) || !strings.Contains(logs.String(), "record would be") {
		t.Fatalf("the caller swallowed the capacity refusal instead of reporting its reason: %s", logs.String())
	}
	t.Logf("unclaimed first-claim capacity refusal: input=%d B, bound=%d B, record revision unchanged at %d; caller output:\n%s",
		len(before), maxRecordBytes, written, logs.String())
}

func TestTheFirstReceiptCannotSubstituteAnotherRequestStream(t *testing.T) {
	v := newVerifyOnRow(t, logging.New("test"))
	wait, held := waiting(v.za)
	request := listedRequest(t, v.r.writer, v.old)
	if !held || wait.requested != request.Revision || wait.stream != request.Stream {
		t.Fatalf("the first wait did not capture its real request revision and stream: wait %+v, request %+v", wait, request)
	}
	// A revision number alone is not an authorization point in another stream.
	wait.stream++
	v.za.keepWait(verifyRecordKey, wait)
	v.za.pass(v.pubB, logging.New("wrong original stream"), v.now)
	requireReceiptStop(t, v, v.claimed, time.UnixMilli(v.now))
	requireRequestUnchanged(t, v, v.old)
}

func TestAPermanentPublishRefusalClearsTheReceiptAndFitsTheRecordBound(t *testing.T) {
	v, status := receiptStatusRow(t)
	var filled int
	v.a.markHook = func(committed bool) {
		if !committed {
			return
		}
		raw, _, _ := storedRaw(t, v.a, verifyRecordKey)
		status.ID, status.CreatedAt = "702", "2026-11-22T00:06:00Z"
		status.Description = strings.Repeat("x", (maxRecordBytes-len(raw)-4)/2)
		if changed, err := v.r.writer.RecordStatus(t.Context(), status); err != nil || !changed {
			t.Fatalf("fill metadata after the real receipt CAS: changed %v, %v", changed, err)
		}
		stored, _, _ := storedRaw(t, v.a, verifyRecordKey)
		filled = len(stored)
		if filled > maxRecordBytes || filled <= maxRecordBytes-len(`,"overflowed":true`) {
			t.Fatalf("the terminal-refusal fixture is %d bytes, want a valid record with no room for its overflow flag", filled)
		}
	}
	pub := &failingPub{err: bus.ErrRefused}
	v.za.pass(pub, logging.New("permanent refusal"), v.now)
	v.a.markHook = nil
	stopped, _ := recordRunsStored(t, v.a)
	raw, _, _ := storedRaw(t, v.a, verifyRecordKey)
	if filled == 0 || pub.count() != 1 || !stopped.Overflowed || len(raw) > maxRecordBytes ||
		stopped.Generation != v.claimed.Generation || stopped.Claim == nil || !sameClaim(*stopped.Claim, *v.claimed.Claim) ||
		stopped.Ext == nil || stopped.Ext.Publishing != nil || stopped.Statuses[status.Context].Description != status.Description ||
		stopped.Ext.AllStatuses[status.Context].Description != status.Description {
		t.Fatalf("the permanent refusal lost evidence or its terminal fence, or overflowed the encoded bound: filled %d, final %d, state %+v",
			filled, len(raw), stopped)
	}
	v.za.pass(pub, logging.New("still refused"), v.now)
	if pub.count() != 1 {
		t.Fatalf("the permanently refused head published %d times, want one attempt", pub.count())
	}
	t.Logf("terminal refusal kept all evidence: marked=%d B, overflowed with receipt cleared=%d B, bound=%d B", filled, len(raw), maxRecordBytes)
}

func TestAVerifyWaitCannotBecomeANonVerifyPublication(t *testing.T) {
	v, original, _ := receiptCrash(t)
	changeRecord(t, v.a, "lose verify mode without changing the holder or snapshot", func(st *State) {
		st.Claim.Verify = false
		st.EmittedCount++
	})
	changed, _ := recordRunsStored(t, v.a)
	if changed.Generation != original.Generation || changed.Hash() != original.Hash() || !sameClaim(*changed.Claim, *original.Claim) {
		t.Fatal("the fixture changed more than verify mode and hash-neutral Payload metadata")
	}
	// Keep the ordinary (non-verify) claim window live too, so verify mode, not age,
	// is the guard this publication must fail.
	v.za.debounce = time.Minute
	if !claimLive(changed.Claim, v.now, v.za.debounce) {
		t.Fatal("the changed-mode fixture is not live under the ordinary claim window")
	}
	outcome := v.za.publish(v.pubA, logging.New("not a mode conversion"), verifyRecordKey, original.SHA,
		original.Generation, original.Claim.Hash, original.Claim.ID, original.Claim.ClaimedAt, v.old, v.now)
	if outcome != publishRefused || v.pubA.count() != 0 {
		t.Fatalf("a verify wait became a non-verify publication under the old identity: outcome %v, publications %+v", outcome, v.pubA.all())
	}
	if _, held, err := v.a.ClaimStillHeld(verifyRecordKey, original.Generation, original.Claim.Hash, original.Claim.ID,
		original.Claim.ClaimedAt, v.old, v.now, v.za.debounce); err != nil || held {
		t.Fatalf("the verify authorization point accepted a non-verify claim: %v, %v", held, err)
	}
	_, revision := recordRunsStored(t, v.b)
	cachedAt(t, v.b, verifyRecordKey, revision)
	v.r.fake.Set(v.later)
	v.zb.pass(v.pubB, logging.New("mode mismatch generation fence"), v.later.UnixMilli())
	fenced, _ := recordRunsStored(t, v.b)
	if fenced.Generation != original.Generation+1 || fenced.Claim != nil ||
		(fenced.Ext != nil && fenced.Ext.Publishing != nil) || v.pubB.count() != 0 {
		t.Fatalf("the existing mode-mismatch reclaim did not fence the old publication: %+v", fenced)
	}
}

func TestAVerifyPublicationRequiresItsMatchingHolderTimestamp(t *testing.T) {
	v := newVerifyOnRow(t, logging.New("test"))
	wait, held := waiting(v.za)
	if !held {
		t.Fatal("the real claim has no local wait")
	}
	replaced := wait
	replaced.claimedAt++
	v.za.keepWait(verifyRecordKey, replaced)
	outcome := v.za.publish(v.pubA, logging.New("another wait holder"), verifyRecordKey, v.claimed.SHA,
		wait.generation, wait.hash, wait.claimID, wait.claimedAt, wait.requested, v.now)
	if outcome != publishRefused || v.pubA.count() != 0 {
		t.Fatalf("a wait for another holder authorized publication: outcome %v, publications %+v", outcome, v.pubA.all())
	}
}

func TestARefreshedReceiptHolderPublishesWithItsUpdatedLocalWait(t *testing.T) {
	v := newVerifyOnRow(t, logging.New("test"))
	pub := &storingThenFailingPub{fails: 1}
	v.za.pass(pub, logging.New("first"), v.now)
	original, _ := recordRunsStored(t, v.a)
	if !original.publishingMarked() || !original.Ext.Publishing.Receipt.complete() || len(pub.copies()) != 1 {
		t.Fatalf("the first stored publication did not keep its receipt and claim: %+v", original)
	}
	checked := false
	pub.setOnPublish(func(contracts.Envelope) {
		checked = true
		current, _ := recordRunsStored(t, v.a)
		wait, held := waiting(v.za)
		if !held || wait.claimedAt != current.Claim.ClaimedAt || wait.claimedAt != v.later.UnixMilli() ||
			wait.requested != v.old || wait.stream != original.Ext.Publishing.Receipt.Stream || storedRequest(t, v.a) != v.old {
			t.Fatalf("the refreshed holder published without its matching original-request wait: state %+v, wait %+v", current, wait)
		}
		requireVerifyHolderFenced(t, v.a, original, v.old, v.later.UnixMilli())
	})
	v.r.fake.Set(v.later)
	v.za.pass(pub, logging.New("refreshed holder"), v.later.UnixMilli())
	requireOneSettlementIdentity(t, pub.copies(), 2, "the original stored copy and the refreshed holder's retry")
	settled, _ := recordRunsStored(t, v.a)
	if !checked || !settled.SettledEmitted || settled.Generation != original.Generation || settled.Claim != nil ||
		(settled.Ext != nil && settled.Ext.Publishing != nil) {
		t.Fatalf("the refreshed holder failed to complete the original episode: %+v", settled)
	}
}
