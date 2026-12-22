package config

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// natsgrantKinds are the kind names natsgrant owns.
var natsgrantKinds = []string{
	natsgrant.KindDispatch, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDaemon,
	natsgrant.KindMeasure, natsgrant.KindJSRead, natsgrant.KindProofFrontier, natsgrant.KindStepDown,
	natsgrant.KindOSSVFind, natsgrant.KindOSSVFindConsumers, natsgrant.KindTopology, natsgrant.KindEdgeListener,
	natsgrant.KindOperator, natsgrant.KindProbe, natsgrant.KindConsumerAge, natsgrant.KindConsumerDrill,
	natsgrant.KindCaptureRead, natsgrant.KindClickHouse, natsgrant.KindFanout, natsgrant.KindCatchupStore,
	natsgrant.KindCatchupAnswer, natsgrant.KindCatchupCensus, natsgrant.KindIntakeReceiver,
}

// kindsOutsideNatsgrant are the members of kinds whose string is no kind name natsgrant owns.
func kindsOutsideNatsgrant(kinds []NATSServiceKind) []NATSServiceKind {
	return slices.DeleteFunc(slices.Clone(kinds), func(kind NATSServiceKind) bool {
		return slices.Contains(natsgrantKinds, string(kind))
	})
}

// Every kind of a BROKER_NATS_SERVICES entry spells a kind name natsgrant owns, so the layout
// declaration, which places identities by natsgrant's names, and the auth service name each kind
// alike. A kind of the list above written as a string of its own is caught.
func TestEveryConfigKindIsANatsgrantKind(t *testing.T) {
	t.Parallel()
	kinds := []NATSServiceKind{
		NATSDispatch, NATSListener, NATSWebhookListener, NATSDaemon, NATSMeasure, NATSJSRead, NATSProofFrontier,
		NATSStepDown, NATSOSSVFind, NATSOSSVFindConsumers, NATSOperator, NATSProbe, NATSEdgeListener, NATSTopology,
		NATSConsumerAge, NATSConsumerDrill, NATSCaptureRead, NATSIntakeReceiver,
	}
	require.Empty(t, kindsOutsideNatsgrant(kinds))
	require.Equal(t, []NATSServiceKind{"lsitener"}, kindsOutsideNatsgrant(append(kinds, "lsitener")))
}
