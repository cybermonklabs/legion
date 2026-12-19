//go:build !envoy_observation_test

package bus

import "github.com/nats-io/nats.go"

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
