//go:build testhooks

package catchup_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

var refusesEachBuild = natsversion.HubRule{
	Hold:    []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut},
	Patched: []natsversion.HubBuild{{Version: "0.0.1", GitCommit: "0000000"}},
}

func TestARefusedBuildStopsTheMailAloneAndTheReplicaIsNotReady(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{
		calls:    readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) { return benchStored, noCleanup, nil }),
		prepare:  func(s *catchup.Service) { s.GateBy(refusesEachBuild) },
		notReady: "LoadLastSeq",
	})
	refusals := []*native.SessionCallRefusal{
		b.list(t, endsItsList, stating(t, native.RoleRequestAuthority{Scope: &benchScope})).Refusal,
		b.mail(t).Refusal, b.receipt(t).Refusal, b.refuse(t).Refusal, b.read(t).Refusal,
	}
	for _, refusal := range refusals {
		require.NotNil(t, refusal)
		require.Equal(t, native.SessionCallRefusalUnavailable, refusal.Code)
		requireWait(t, refusal.RetryAfterMs, calls.RetryMin, calls.RetryMax)
	}

	answer := b.beat(t, "c1", &native.HeartbeatMailRequest{})
	require.Equal(t, native.HeartbeatPresenceStands, answer.Presence)
	require.NotNil(t, answer.Mail)
	require.Equal(t, native.HeartbeatMailStateUnknown, answer.Mail.State)
	requireWait(t, answer.Mail.RetryAfterMs, calls.RetryMin, calls.RetryMax)
	require.Equal(t, "c1", b.presence(t, "c1").ClientInstanceID)
	require.Zero(t, b.calls.asked.Load())
	require.EqualValues(t, len(refusals)+1, b.metric(t, `envoy_catchup_cases_total{case="build_refused"}`))
	status, _ := b.get("/healthz")
	require.Equal(t, http.StatusOK, status, "a refused build does not end the process")
}

func TestARefusedBuildIsLoggedOnceUntilTheGateServesOrGivesAnotherReason(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{
		calls: &fakeCalls{
			list: func(calls.Caller, native.SessionListRequest, func() error) (native.SessionListResult, error) {
				return listEnded, nil
			},
			stands: func(string) (native.HeartbeatMail, error) { return native.HeartbeatMail{}, errors.New("a fault") },
		},
		prepare:  func(s *catchup.Service) { s.GateBy(refusesEachBuild) },
		notReady: "LoadLastSeq",
	})
	own := stating(t, native.RoleRequestAuthority{Scope: &benchScope})
	gate := func(rule natsversion.HubRule, connections ...func() *natsgo.Conn) *bus.HubGate {
		return bus.NewHubGateForTest(natsversion.ServiceCatchUp, rule, connections...)
	}
	const each = 20
	refused, logged := 0, 0
	for _, now := range []struct {
		what    string
		gate    *bus.HubGate
		refuses bool
		lines   int
	}{
		{"a refused build", nil, true, 1},
		{"a build that is served", gate(natsversion.HubRule{}, b.service.StorageLogin), false, 0},
		{"the refused build again", gate(refusesEachBuild, b.service.StorageLogin), true, 1},
		{"a build that cannot be read", gate(refusesEachBuild), true, 1},
		{"the same in other words", gate(refusesEachBuild, func() *natsgo.Conn { return b.conn }), true, 0},
	} {
		if now.gate != nil {
			b.service.GateNow(now.gate)
		}
		for range each {
			require.Equal(t, now.refuses, b.list(t, endsItsList, own).Refusal != nil, now.what)
			b.beat(t, "c1", &native.HeartbeatMailRequest{})
		}
		if now.refuses {
			refused += 2 * each
		}
		logged += now.lines
		require.EqualValues(t, refused, b.metric(t, `envoy_catchup_cases_total{case="build_refused"}`), now.what)
		require.Equal(t, logged, strings.Count(b.logs.String(), `"case":"build_refused"`), now.what)
	}
}
