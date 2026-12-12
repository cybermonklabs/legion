//go:build !envoy_observation_test

package bus

import (
	"time"

	"github.com/nats-io/nats.go"
)

// Normal builds neither retain observation controls nor change request accounting.
func apiCountsOff(*JetStreamAPIBank) bool                                         { return false }
func observeAPI(*JetStreamAPIBank, string, uint8, uint8, JetStreamCaller, uint16) {}
func observeAPIPage(string, int, error)                                           {}
func observeAPIPeriodic(*Client)                                                  {}
func observeAPIOperation(*JetStreamAPIBank, operationKey)                         {}
func observeAPICutCopied(*JetStreamAPIBank, time.Time, apiOwnerCut)               {}
func observeSDKRequestBeforeAccounting(apiTraceBank, string, []byte) uint64       { return 0 }
func observeSDKRequestHookReturned(apiTraceBank, string, []byte, uint64)          {}

// Normal builds keep no owner of a request: the bank's ledger field is empty, takes no space and
// does no work.
type (
	apiOwner       struct{}
	apiOwnerLedger struct{}
	apiOwnerCut    struct{}
)

func (*apiOwnerLedger) attempt(apiOwner) {}
func (*apiOwnerLedger) answer(apiOwner)  {}
func (*apiOwnerLedger) cut() apiOwnerCut { return apiOwnerCut{} }

// apiTraceBank is the bank a JetStream context's trace counts in: in normal builds the bank itself.
type apiTraceBank = *JetStreamAPIBank

func traceBank(b *JetStreamAPIBank, _ *nats.Conn) apiTraceBank { return b }
