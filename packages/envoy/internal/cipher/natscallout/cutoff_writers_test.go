//go:build unix

package natscallout

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// cutoffWritersFile is the list selection-ttl-cutoff.sh reads to class a hub's connections the
// auth service admitted: each kind of BROKER_NATS_SERVICES entry with whether a grant the service
// admits it with, in any phase of the writer hold's row, writes a key of the session consumers'
// selection bucket, and the same for a session's token. The read holds every connection of a kind
// marked true to selection-ttl and the TTL build, and reads a connection of a kind the list does
// not name as unknown.
const cutoffWritersFile = "../../../scripts/lib/selection-ttl-cutoff-writer-kinds.json"

// cutoffWriters is the read's list as the read takes it. Session is a pointer so a list that
// leaves it out is told from one that says false.
type cutoffWriters struct {
	Kinds   map[string]bool `json:"kinds"`
	Session *bool           `json:"session"`
}

// TestTheCutoffReadCountsEveryCalloutKindWhoseGrantWritesTheSelectionBucket: selection-ttl-cutoff.sh's
// list of writer kinds classifies every kind config declares, and no other, by whether this service
// admits it with a grant that writes a key of envoy_session_consumers, read by the auth service's
// own rule (writesSessionConsumers, which requireNameWords holds to selection-ttl) from the grants
// themselves (serviceGrant, scopeGrant and guard), the operator's under every phase natsgrant
// declares for the hold row; and a session's token the same way. So a kind config gains fails this
// test until the list classifies it, and so does a kind whose grant, in any phase, starts or stops
// writing the bucket. It fails when the list and the grants disagree on any kind.
func TestTheCutoffReadCountsEveryCalloutKindWhoseGrantWritesTheSelectionBucket(t *testing.T) {
	t.Parallel()
	kinds := declaredValues[config.NATSServiceKind](t, kindConversion)
	for _, known := range []config.NATSServiceKind{config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener, config.NATSOperator, config.NATSDispatch} {
		require.Contains(t, kinds, known, "the read of config's source found the kinds %q, and not %s", kinds, known)
	}
	phases := declaredValues[natsgrant.OperatorPhase](t, noConversion)
	require.Contains(t, phases, natsgrant.OperatorPhaseHeld, "the read of natsgrant's source found the phases %q", phases)
	want := map[string]bool{}
	for _, kind := range kinds {
		want[string(kind)] = slices.ContainsFunc(admittedServiceGrants(kind, phases), writesSessionConsumers)
	}
	// The kinds the rule already holds to the word on a real hub and in its own tests write the
	// bucket here too, so a list that marks every kind false does not pass on a read that found none.
	for _, writer := range []config.NATSServiceKind{config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener, config.NATSOperator} {
		require.True(t, want[string(writer)], "the %s grant writes no key of envoy_session_consumers in any phase", writer)
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	wantSession := guard(session) == nil && writesSessionConsumers(session)
	wantJSON, err := json.Marshal(cutoffWriters{Kinds: want, Session: &wantSession})
	require.NoError(t, err)

	raw, err := os.ReadFile(cutoffWritersFile)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var list cutoffWriters
	require.NoError(t, decoder.Decode(&list))
	require.Equal(t, want, list.Kinds, "%s must classify every kind config declares, and no other, by whether a grant it is admitted with writes a key of envoy_session_consumers: write %s", cutoffWritersFile, wantJSON)
	require.NotNil(t, list.Session, "%s must say whether a session's grant writes a key of envoy_session_consumers: write %s", cutoffWritersFile, wantJSON)
	require.Equal(t, wantSession, *list.Session, "%s must say whether a session's grant writes a key of envoy_session_consumers: write %s", cutoffWritersFile, wantJSON)
}
