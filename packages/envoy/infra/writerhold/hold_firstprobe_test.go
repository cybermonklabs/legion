package writerhold

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/natsgrant"
)

// `hold set` runs its probe once outside the hold, with the row still prepare, and requires it
// admitted, so a refusal in a hold cannot come from a bad credential. A probe credential the hub
// refuses outside the hold (here a token the stack's issuer signed for the operator's identity,
// which the auth service does not list, as it refuses an expired token, an operator entry missing
// from BROKER_NATS_SERVICES or, in a release with no hold-probe user, that user, in every phase of
// the row) stops `hold set` there, naming the probe's error, before its intent and its row move: the
// row stays prepare and the journal holds no `hold set` entry. (A token that does not verify against
// its issuer's keys stops it UNKNOWN before the dial:
// TestHoldAProveCountsARewrittenTokenOnlyForTheRecordedIdentity's checks.) The control is a `hold
// set` with no first run: every later probe step reads the credential's own refusal as the hold's,
// so it passes, and under an auth service whose held refusal is removed (decide.go overlay) a
// listener is admitted under held.
func TestHoldTheProbesFirstRunMustConnect(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	require.NoError(t, h.probe(h.s.Cluster.URL()), "the stack's own probe is refused outside a hold")
	h.probeWith(h.s.MintProbeToken(holdrecordtest.OperatorAccount, []string{holdtest.ProbeAudience}, time.Now().Add(time.Hour)))
	require.ErrorIs(t, h.probe(h.s.Cluster.URL()), nats.ErrAuthorization, "the unlisted credential is admitted outside a hold")

	code, _, stderr := h.run(actionSet, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "a probe whose credential cannot connect")
	require.Equal(t, 1, code, "hold set with a probe credential the hub refuses outside the hold")
	require.Contains(t, stderr, "probe: ")
	require.Contains(t, strings.ToLower(stderr), "authorization violation", "the refusal does not name the probe's error")
	row := h.row()
	require.Equal(t, natsgrant.OperatorPhasePrepare, row.Phase, "hold set moved the row past prepare")
	require.Empty(t, h.journalCommands(row.HoldID), "hold set wrote a journal entry")
}
