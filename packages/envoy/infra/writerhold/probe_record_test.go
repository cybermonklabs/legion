package writerhold

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/natsgrant"
)

// otherProbeToken names the operator's account and the audience of its token, signed by no one and
// named for an issuer no stack serves (holdtest.PlatformToken), and the stack's auth service refuses
// it for its own reason: it lists its own operator token alone, as a real one refuses a token another
// issuer minted or one with a bad signature. A check of the token's claims alone takes it for the
// admitted identity; a check of its signature against the recorded issuer's keys does not.
var otherProbeToken = holdtest.PlatformToken(holdrecordtest.OperatorAccount, []string{holdtest.ProbeAudience}, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))

// `hold prove` counts each restarted server's refusal of the probe as the hold's only through
// Operator.Probe's check against this hold's admitted-probe record, and checks the same before it
// writes anything: a probe token other than the one `hold set` admitted under prepare (one the hub
// refuses for its own reason, or one with the recorded account and audience) stops the prove
// UNKNOWN, naming (b), with nothing written and the row held. With the recorded token the prove is
// done, as before. Under an auth service whose held refusal is removed (decide.go's overlay), a
// prove with a token the hub refuses would be done and a listener admitted under the held row.
// Control: a `hold prove` that runs no check, under which both refused tokens give exit 0 and a
// done entry.
func TestHoldAProveCountsTheProbesRefusalOnlyForTheRecordedToken(t *testing.T) {
	for _, row := range []struct{ name, token, why string }{
		{"the recorded token", "", ""},
		{"a credential the hub refuses for its own reason", "not-a-listed-token", "(b)"},
		{"the recorded account and audience, another token", otherProbeToken, "(b)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHeldStack(t)
			h.seedProtectedStreams()
			id := h.hubRestoreHold()
			h.disks.Remake(0)
			if row.token != "" {
				h.probeWith(row.token)
			}
			before := h.journalCommands(id)
			code, _, stderr := h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(0)+"="+holdtest.Name(0))
			if row.why == "" {
				require.Zero(t, code, "the prove with the recorded token: %s", stderr)
				require.Equal(t, holdrecord.StateDone, latestState(h.journal(id), holdrecord.CommandProve))
				return
			}
			require.Equal(t, 2, code, "the prove with %s: %s", row.name, stderr)
			require.Contains(t, stderr, row.why)
			require.Equal(t, before, h.journalCommands(id), "the refused prove wrote an entry")
			require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
		})
	}
}

// RestartProveAndBarrier, which a rollback's `restore --finish` runs, reads the hold's admitted-probe
// record from the hold's signed journal and checks the probe's token against it before it restarts
// anything: with no record (a) or another token (b) it is UNKNOWN; with the recorded token it
// restarts and proves every server as before. Under decide.go's held refusal removed, a token the
// hub refuses would otherwise return nil with a listener admitted under the held row. Control: a
// RestartProveAndBarrier that takes no journal, which returns nil for that token.
func TestHoldRestartProveAndBarrierCountsTheProbesRefusalOnlyForTheRecordedToken(t *testing.T) {
	for _, row := range []struct {
		name, token, why string
		record           bool
	}{
		{"the recorded token", "", "", true},
		{"a credential the hub refuses for its own reason", "not-a-listed-token", "(b)", true},
		{"the recorded account and audience, another token", otherProbeToken, "(b)", true},
		{"a hold whose journal holds no admitted-probe record", "", "(a)", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHeldStack(t)
			h.seedProtectedStreams()
			h.awaitStreamLeaders()
			ctx := context.Background()
			id := h.s.Prepare(t, holdrecord.WorkflowRollback)
			var record map[string]string
			if row.record {
				record = h.stackProbeRecord(time.Time{})
			}
			_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandSet}, record)
			require.NoError(t, err)
			_, err = h.s.Records.MoveRow(ctx, h.row().Gen, natsgrant.OperatorPhaseHeld, id, "a rollback hold")
			require.NoError(t, err)
			require.NoError(t, h.s.Records.AppendDone(ctx, id, holdrecord.CommandSet, nil))
			if row.token != "" {
				h.probeWith(row.token)
			}
			restarted, err := RestartProveAndBarrier(ctx, h.s.Records, h.op, id)
			if row.why == "" {
				require.NoError(t, err, "RestartProveAndBarrier with the recorded token")
				require.Len(t, restarted, len(h.s.Cluster.Servers))
				return
			}
			var unknown *Unknown
			require.ErrorAs(t, err, &unknown, "RestartProveAndBarrier with %s", row.name)
			require.ErrorContains(t, err, row.why)
			require.Nil(t, restarted)
		})
	}
}

// Operator.Probe reads the token the probe presents at each dial and counts a refusal as the hold's
// only for a token that proves the probe identity this hold's signed journal recorded, within its
// life: the same op, the record read once, answers the refusal for the recorded token and for a
// rewrite of the same identity signed by the recorded issuer (a credential rotated mid-hold), is
// UNKNOWN naming (b) after the file holds a token of another issuer or of another subject, and
// UNKNOWN naming (a) with no record. An admitted dial is answered as it is. Each dial presents the
// token it read. Control: a go test -overlay copy of probe.go whose Probe skips the check answers
// the refusal for every token.
func TestTheProbeCountsARefusalOnlyForTheRecordedIdentityAtEachDial(t *testing.T) {
	ctx := context.Background()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "probe-key")
	mint := func(subject string, life time.Duration) string {
		claims := issuer.Claims(subject, holdtest.ProbeAudience)
		claims["exp"] = time.Now().Add(life).Unix()
		return issuer.Mint(t, key, claims)
	}
	recorded := mint(holdrecordtest.OperatorAccount, time.Hour)
	rewritten := mint(holdrecordtest.OperatorAccount, 2*time.Hour)
	another := mint("system:serviceaccount:envoy-operator:another-probe", time.Hour)
	credential, err := ProbeCredentialOf(ctx, recorded)
	require.NoError(t, err)
	require.Equal(t, holdrecordtest.OperatorAccount, credential.Subject)
	require.Equal(t, []string{holdtest.ProbeAudience}, credential.Audience)
	journal := holdrecord.Done{Ops: []holdrecord.Operation{
		{Command: holdrecord.CommandSet, State: holdrecord.StateIntent, Inputs: probeRecordInputs(credential)},
	}}
	current := recorded
	admit := false
	var presented []string
	op := &Operator{
		ProbeToken: func() (string, error) { return current, nil },
		probeDial: func(_ context.Context, _, token string) error {
			presented = append(presented, token)
			if admit {
				return nil
			}
			return fmt.Errorf("nats: %w", nats.ErrAuthorization)
		},
	}
	var unknown *Unknown

	err = op.Probe(ctx, "nats://hub")
	require.ErrorAs(t, err, &unknown, "a refusal with no record read")
	require.ErrorContains(t, err, "(a)")

	require.NoError(t, op.useProbeRecord(journal))
	require.ErrorIs(t, op.Probe(ctx, "nats://hub"), nats.ErrAuthorization, "the recorded token's refusal")

	current = rewritten
	require.ErrorIs(t, op.Probe(ctx, "nats://hub"), nats.ErrAuthorization, "the refusal of a rewrite of the recorded identity")

	for _, token := range []struct{ raw, check string }{{otherProbeToken, "issuer"}, {another, "subject"}} {
		current = token.raw
		err = op.Probe(ctx, "nats://hub")
		require.False(t, errors.Is(err, nats.ErrAuthorization), "a refusal of a token of another %s was answered as the hold's: %v", token.check, err)
		require.ErrorAs(t, err, &unknown)
		require.ErrorContains(t, err, "(b)")
		require.ErrorContains(t, err, token.check)
	}

	admit = true
	require.NoError(t, op.Probe(ctx, "nats://hub"), "an admitted dial")
	require.Equal(t, []string{recorded, recorded, rewritten, otherProbeToken, another, another}, presented, "a dial presented a token other than the one it read")
}
