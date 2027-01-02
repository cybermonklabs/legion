//go:build unix

package natscallout

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

var bucketsJob = serviceOccupant(config.NATSBuckets)

// bucketsStreamCreates are the stream create of each operator-managed bucket, written by hand apart
// from natsgrant.BucketsCreate.
func bucketsStreamCreates() []string {
	var calls []string
	for _, bucket := range bus.CopiedBuckets() {
		calls = append(calls, "$JS.API.STREAM.CREATE.KV_"+bucket)
	}
	return calls
}

// The buckets Job keeps the stream create of each operator-managed bucket with
// BROKER_NATS_STREAMS_OPERATOR_MADE on and off, at no step and at each step, and its answer holds no
// restore: no stream restore and no restore chunk, of any stream. A listener entry in the same broker
// loses its stream calls with the setting on and keeps them with it off, the control.
func TestTheBucketsJobKeepsItsStreamCreateAndGetsNoRestore(t *testing.T) {
	t.Parallel()
	require.NotEmpty(t, bus.CopiedBuckets())
	require.NotEqual(t, natsgrant.BucketsCreate(), natsgrant.ForCallout(natsgrant.BucketsCreate()), "the setting could take nothing from the buckets grant")
	for _, operatorMade := range []bool{false, true} {
		t.Run(fmt.Sprintf("streams operator-made %t", operatorMade), func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSBuckets, config.NATSListener)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.deps.StreamsOperatorMade = operatorMade
			for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
				decision, user, refused := r.placed(t, bucketsJob, tags...)
				require.Nil(t, refused, "from a server tagged %q", tags)
				require.Equal(t, natsgrant.BucketsCreate(), decision.Grant, "from a server tagged %q", tags)
				require.Equal(t, r.services[0].Name(), user.Name)
				for _, allowed := range user.Pub.Allow {
					require.NotContains(t, allowed, "RESTORE", "from a server tagged %q", tags)
				}
				for _, call := range bucketsStreamCreates() {
					require.Contains(t, []string(user.Pub.Allow), call, "from a server tagged %q", tags)
					require.NotContains(t, []string(user.Pub.Deny), call, "from a server tagged %q", tags)
				}
				require.NotContains(t, []string(user.Pub.Deny), "$JS.API.STREAM.CREATE.>")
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

// The buckets Job is admitted only while the writer hold reads released, and by a broker with no hold
// view (BROKER_NATS_HOLD_READ false), which reads no row and decides as if it read released, as it
// does for every other client: it is placed in CLIENTS at each step and in the broker's account at
// no step. While the hold reads prepare or held it is refused buckets_not_released, and while the
// row is missing or cannot be read, hold_unknown. Both labels are written out, as a dashboard reads them.
func TestTheBucketsJobIsAdmittedOnlyWhileTheHoldIsReleased(t *testing.T) {
	t.Parallel()
	inPhase := func(phase natsgrant.OperatorPhase) func(*testing.T, *placementRig) {
		return func(t *testing.T, r *placementRig) { r.setPhase(t, phase) }
	}
	for name, row := range map[string]struct {
		set     func(t *testing.T, r *placementRig)
		refused string
	}{
		"released":  {set: inPhase(natsgrant.OperatorPhaseReleased)},
		"no-view":   {set: func(_ *testing.T, r *placementRig) { r.deps.Hold = nil }},
		"prepare":   {set: inPhase(natsgrant.OperatorPhasePrepare), refused: "buckets_not_released"},
		"held":      {set: inPhase(natsgrant.OperatorPhaseHeld), refused: "buckets_not_released"},
		"no-row":    {set: func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{}) }, refused: "hold_unknown"},
		"no-answer": {set: func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{err: errors.New("no answer")}) }, refused: "hold_unknown"},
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

// clickHousePlatformToken is the platform token of the placement rig's clickhouse entry: a JWT whose
// header names RS256, as a Kubernetes ServiceAccount token's and a Google identity token's do, which
// no NATS key signs, so the auth service takes it for the reader's platform token and not for its
// NATS user JWT.
var clickHousePlatformToken = func() string {
	part := func(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }
	return part(`{"alg":"RS256","kid":"example","typ":"JWT"}`) + "." + part(`{"sub":"`+placementAccountOf(config.NATSClickHouse)+`"}`) + "." + part("signature")
}()

// clickHouseToken is the request of ClickHouse's reader that presents the platform token of the
// rig's clickhouse entry, from a server whose tags are tags.
func (r *placementRig) clickHouseToken(tags ...string) Request {
	req := serviceRequest(clickHousePlatformToken)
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
	require.Len(t, strings.Split(r.clickHouseToken().Password, "."), 3, "the reader's platform token is shaped as a JWT")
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
		user, err := jwt.DecodeUserClaims(jwtRequest.Password)
		require.NoError(t, err)
		require.Equal(t, "clickhouse/"+user.Subject, decision.Name)
		require.Equal(t, natsgrant.ForCallout(natsgrant.ClickHouse()), decision.Grant)
		require.False(t, decision.Drawn)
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

// Both new service logins have their length drawn as every other service login, and ClickHouse's
// reader on its NATS user JWT keeps its whole length: each answer is issued through admit once with
// no draw and once with a draw of 0, and the two users end at different times for the buckets Job
// and the reader's platform token alone.
func TestTheNewServiceLoginsAreDrawnAndTheClickHouseJWTIsNot(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSBuckets, config.NATSClickHouse)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for name, row := range map[string]struct {
		req   Request
		drawn bool
	}{
		"buckets":          {r.request(t, bucketsJob, nil), true},
		"clickhouse-token": {r.clickHouseToken(), true},
		"clickhouse-jwt":   {r.request(t, clickHouseOccupant, nil), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decision, err := Decide(t.Context(), r.deps, r.services, row.req)
			require.NoError(t, err)
			require.Equal(t, row.drawn, decision.Drawn)
			whole, refused := admit(placementAccount, fixtureInventory(t), natslevel.Newest(), row.req, decision, nil, r.deps.now(), nil)
			require.Nil(t, refused)
			least, refused := admit(placementAccount, fixtureInventory(t), natslevel.Newest(), row.req, decision, nil, r.deps.now(), func() float64 { return 0 })
			require.Nil(t, refused)
			require.Equal(t, row.drawn, least.Expires < whole.Expires, "the user ends at %d with no draw and at %d with a draw of 0", whole.Expires, least.Expires)
		})
	}
}
