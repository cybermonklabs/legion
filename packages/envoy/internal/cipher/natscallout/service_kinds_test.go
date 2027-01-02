//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

var bucketsJob = serviceOccupant(config.NATSBuckets)

// bucketsStreamCalls are the stream create and restore of each operator-managed bucket, written by
// hand apart from natsgrant.Buckets.
func bucketsStreamCalls() []string {
	var calls []string
	for _, bucket := range bus.CopiedBuckets() {
		calls = append(calls, "$JS.API.STREAM.CREATE.KV_"+bucket, "$JS.API.STREAM.RESTORE.KV_"+bucket)
	}
	return calls
}

func TestTheBucketsJobKeepsItsStreamCreateAndRestoreWhereAnotherServiceLosesThem(t *testing.T) {
	t.Parallel()
	require.NotEmpty(t, bus.CopiedBuckets())
	require.NotEqual(t, natsgrant.Buckets(), natsgrant.ForCallout(natsgrant.Buckets()), "the setting could take nothing from the buckets grant")
	for _, operatorMade := range []bool{false, true} {
		t.Run(fmt.Sprintf("streams operator-made %t", operatorMade), func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSBuckets, config.NATSListener)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.deps.StreamsOperatorMade = operatorMade
			for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
				decision, user, refused := r.placed(t, bucketsJob, tags...)
				require.Nil(t, refused, "from a server tagged %q", tags)
				require.Equal(t, natsgrant.Buckets(), decision.Grant, "from a server tagged %q", tags)
				require.Equal(t, r.services[0].Name(), user.Name)
				for _, call := range bucketsStreamCalls() {
					require.Contains(t, []string(user.Pub.Allow), call, "from a server tagged %q", tags)
					require.NotContains(t, []string(user.Pub.Deny), call, "from a server tagged %q", tags)
				}
				require.NotContains(t, []string(user.Pub.Deny), "$JS.API.STREAM.CREATE.>")
				require.NotContains(t, []string(user.Pub.Deny), "$JS.API.STREAM.RESTORE.>")
			}

			other, _, refused := r.placed(t, serviceOccupant(config.NATSListener))
			require.Nil(t, refused)
			whole, err := scopeGrant(r.services[1], serviceGrant(r.services[1]))
			require.NoError(t, err)
			require.NotEqual(t, whole, natsgrant.ForCallout(whole), "the other service's grant holds no stream call for the setting to take")
			if operatorMade {
				require.Equal(t, natsgrant.ForCallout(whole), other.Grant)
			} else {
				require.Equal(t, whole, other.Grant)
			}
		})
	}
}

func TestTheBucketsJobIsRefusedWhileTheHoldReadsHeldOrCannotBeRead(t *testing.T) {
	t.Parallel()
	inPhase := func(phase natsgrant.OperatorPhase) func(*testing.T, *placementRig) {
		return func(t *testing.T, r *placementRig) { r.setPhase(t, phase) }
	}
	for name, row := range map[string]struct {
		set     func(t *testing.T, r *placementRig)
		refused string
	}{
		"released":  {set: inPhase(natsgrant.OperatorPhaseReleased)},
		"prepare":   {set: inPhase(natsgrant.OperatorPhasePrepare)},
		"not-read":  {set: func(_ *testing.T, r *placementRig) { r.deps.Hold = nil }},
		"held":      {set: inPhase(natsgrant.OperatorPhaseHeld), refused: labelBucketsHeld},
		"no-row":    {set: func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{}) }, refused: labelHoldUnknown},
		"no-answer": {set: func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{err: errors.New("no answer")}) }, refused: labelHoldUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSBuckets)
			r.deps.StreamsOperatorMade = true
			row.set(t, r)
			for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
				if row.refused != "" {
					r.refusedAs(t, row.refused, bucketsJob, tags...)
					continue
				}
				want := natslayout.ClientsAccount
				if tags == nil {
					want = placementAccount
				}
				require.Equal(t, want, r.account(t, bucketsJob, tags...), "from a server tagged %q", tags)
			}
		})
	}
}

// clickHouseToken is the request of ClickHouse's reader that presents the platform token of the
// rig's clickhouse entry, from a server whose tags are tags.
func (r *placementRig) clickHouseToken(tags ...string) Request {
	req := serviceRequest(string(config.NATSClickHouse) + "-token")
	req.User, req.Received, req.ServerTags = natscred.ClickHouseUser, r.deps.now(), tags
	return req
}

func TestTheClickHouseUserIsRoutedByItsPassword(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSClickHouse)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	r.deps.StreamsOperatorMade = true
	jwtRequest := r.request(t, clickHouseOccupant, nil)
	require.Equal(t, credentialClickHouse, credentialKind(jwtRequest))
	require.Equal(t, credentialService, credentialKind(r.clickHouseToken()))

	t.Run("a platform token is answered as the clickhouse entry, without the ClickHouse issuer", func(t *testing.T) {
		t.Parallel()
		deps := r.deps
		deps.ClickHouseIssuer = ""
		decision, err := Decide(t.Context(), deps, r.services, r.clickHouseToken())
		require.NoError(t, err)
		require.Equal(t, "clickhouse/"+placementAccountOf(config.NATSClickHouse), decision.Name)
		require.Equal(t, natsgrant.ForCallout(natsgrant.ClickHouse()), decision.Grant)
		require.Equal(t, natsgrant.ClickHouseOwner(), decision.Owner)
		require.True(t, decision.Drawn)
	})
	t.Run("a NATS user JWT is answered on the JWT path, without a platform token read", func(t *testing.T) {
		t.Parallel()
		deps := r.deps
		deps.ServiceToken = func(context.Context, string) (identity.Caller, error) {
			t.Error("a NATS user JWT was read as a platform token")
			return identity.Caller{}, errors.New("not a platform token")
		}
		decision, err := Decide(t.Context(), deps, r.services, jwtRequest)
		require.NoError(t, err)
		require.Equal(t, "clickhouse/"+jwtRequest.UserNkey, decision.Name)
		require.Equal(t, natsgrant.ForCallout(natsgrant.ClickHouse()), decision.Grant)
	})
	t.Run("both forms are placed in ClickHouse's account at each step", func(t *testing.T) {
		t.Parallel()
		for step, tag := range stepTags {
			_, token, refused := r.answered(t, r.clickHouseToken(tag))
			require.Nil(t, refused, step)
			require.Equal(t, natslayout.ClickHouseAccount, token.Audience, step)
			require.Equal(t, natslayout.ClickHouseAccount, r.account(t, clickHouseOccupant, tag), step)
		}
	})
	t.Run("a platform token is refused while the hold cannot be read", func(t *testing.T) {
		t.Parallel()
		unread := newPlacementRig(t, config.NATSClickHouse)
		unread.hold.set(holdAnswer{err: errors.New("no answer")})
		_, _, refused := unread.answered(t, unread.clickHouseToken())
		require.NotNil(t, refused)
		require.Equal(t, labelHoldUnknown, refused.Label)
	})
}

func TestAPlatformTokenOfAnAccountNotListedForTheUserIsRefused(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSBuckets, config.NATSClickHouse)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	buckets, reader := placementAccountOf(config.NATSBuckets), placementAccountOf(config.NATSClickHouse)

	asClickHouse := serviceRequest(string(config.NATSBuckets) + "-token")
	asClickHouse.User = natscred.ClickHouseUser
	_, err := Decide(t.Context(), r.deps, r.services, asClickHouse)
	requireNotListed(t, err, "service not listed: "+buckets+" as user clickhouse")

	asService := serviceRequest(string(config.NATSClickHouse) + "-token")
	_, err = Decide(t.Context(), r.deps, r.services, asService)
	requireNotListed(t, err, "service not listed: "+reader)
}
