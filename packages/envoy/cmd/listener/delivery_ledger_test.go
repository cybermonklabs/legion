package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
)

// A pod that starts with no lease delivers on a ledger it keeps in process and joins to its
// machine's shared one once it joins the lease (dedupe.Joining), and the join is handed that ledger
// typed as such (newDeliveryLedger); a pod that starts with a lease is on the shared ledger from
// the start (leaseLedger) and has none to join.
func TestADeliveryLedgerIsJoinableExactlyWhenThePodStartsWithoutALease(t *testing.T) {
	t.Parallel()
	ledger, joining := newDeliveryLedger(nil, leaseTestMachine, time.Second)
	if joining == nil || ledger != dedupe.Ledger(joining) {
		t.Fatalf("a pod with no lease got ledger %T and joinable ledger %v, want one in-process ledger that is the joinable one", ledger, joining)
	}
	var logs lockedBuffer
	l := startOwnLease(t, []string{testnats.URL(t)}, "pod-ledger-shared", &logs)
	ledger, joining = newDeliveryLedger(l, leaseTestMachine, time.Second)
	if _, shared := ledger.(*dedupe.KV); !shared || joining != nil {
		t.Fatalf("a pod with a lease got ledger %T and joinable ledger %v, want the shared ledger and none to join", ledger, joining)
	}
}
