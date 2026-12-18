package cistore

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

func comparisonRequest(t *testing.T, writer *Writer) contracts.CIVerifyRequest {
	t.Helper()
	requests, err := writer.VerifyRequests(t.Context())
	if err != nil || len(requests) != 1 {
		t.Fatalf("the real listener request: %+v, %v", requests, err)
	}
	return requests[0]
}

func TestVerifyComparisonDistinguishesAuthorizedReplayFromRefusal(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	store := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, store)
	z := testSummarizer(store, 0)
	z.pass(t.Context(), &recPub{}, logging.New("test"), fake.Now().UnixMilli())
	request := comparisonRequest(t, writer)
	if outcome, err := writer.MarkVerifyComparison(t.Context(), request); err != nil || outcome != VerifyComparisonRecorded {
		t.Fatalf("eligible comparison = %v, %v", outcome, err)
	}
	if outcome, err := writer.MarkVerifyComparison(t.Context(), request); err != nil || outcome != VerifyComparisonAnswered {
		t.Fatalf("authorized replay = %v, %v, want already answered", outcome, err)
	}
	request.ClaimID = "not-the-claim"
	if outcome, err := writer.MarkVerifyComparison(t.Context(), request); err != nil || outcome != VerifyComparisonRefused {
		t.Fatalf("rejected comparison = %v, %v, want refused, not answered", outcome, err)
	}
}

func TestVerifyComparisonChecksItsCapturedClaimInsideEveryCAS(t *testing.T) {
	for _, variant := range []string{"claim-id-only", "generation-only"} {
		t.Run(variant, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			store := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn)
			readyHead(t, store)
			z := testSummarizer(store, 0)
			z.pass(t.Context(), &recPub{}, logging.New("test"), fake.Now().UnixMilli())
			request := comparisonRequest(t, writer)
			var once sync.Once
			var changeErr error
			attempts := 0
			writer.store.casHook = func(string) {
				attempts++
				once.Do(func() {
					state, _ := recordRunsStored(t, store)
					if variant == "claim-id-only" {
						state.Claim.ID = "replacement-claim"
					} else {
						state.Generation++
						state.Claim.Generation = state.Generation
					}
					var data []byte
					data, changeErr = json.Marshal(state)
					if changeErr == nil {
						_, changeErr = writer.store.kv().Put(verifyRecordKey, data)
					}
				})
			}
			outcome, err := writer.MarkVerifyComparison(t.Context(), request)
			writer.store.casHook = nil
			if changeErr != nil {
				t.Fatal(changeErr)
			}
			if attempts != 1 || err != nil || outcome != VerifyComparisonRefused {
				t.Fatalf("%s CAS retry ignored its captured fence: writes %d, outcome %v, error %v", variant, attempts, outcome, err)
			}
			state, _ := recordRunsStored(t, store)
			if state.VerifiedRev != 0 || state.VerifiedStream != 0 {
				t.Fatalf("%s stale comparison changed verification: %+v", variant, state)
			}
		})
	}
}

func TestVerifyComparisonDoesNotRecreateAMissingRecord(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	store := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, store)
	z := testSummarizer(store, 0)
	z.pass(t.Context(), &recPub{}, logging.New("test"), fake.Now().UnixMilli())
	request := comparisonRequest(t, writer)
	if err := writer.store.kv().Delete(verifyRecordKey); err != nil {
		t.Fatal(err)
	}
	if outcome, err := writer.MarkVerifyComparison(t.Context(), request); err != nil || outcome != VerifyComparisonRefused {
		t.Fatalf("missing-record comparison = %v, %v", outcome, err)
	}
	if _, err := writer.store.kv().Get(verifyRecordKey); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("comparison recreated the absent record: %v", err)
	}
}
