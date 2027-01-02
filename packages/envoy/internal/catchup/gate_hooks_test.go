//go:build testhooks

package catchup_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmail"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

var refusesEachBuild = natsversion.HubRule{
	Hold:    []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut},
	Patched: []natsversion.HubBuild{{Version: "0.0.1", GitCommit: "0000000"}},
}

func buildOf(t *testing.T, url string) natsversion.HubBuild {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "nats://"))
	require.NoError(t, err)
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadString('\n')
	require.NoError(t, err)
	var info struct {
		Version   string `json:"version"`
		GitCommit string `json:"git_commit"`
	}
	require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "INFO ")), &info))
	return natsversion.HubBuild{Version: info.Version, GitCommit: info.GitCommit}
}

func TestARefusedBuildStopsTheMailAloneAndTheReplicaIsNotReady(t *testing.T) {
	t.Parallel()
	for name, servers := range map[string]struct {
		twoSets bool
		refused topology.ServerSet
		passes  func(*catchup.Service) *natsgo.Conn
	}{
		"one set":                                {},
		"two sets refused where the log stands":  {true, topology.LogServers, nativeStorageLogin},
		"two sets refused where the mail stands": {true, topology.NativeServers, storageLogin},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rule := refusesEachBuild
			with := benchWith{
				calls:    readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) { return benchStored, noCleanup, nil }),
				prepare:  func(s *catchup.Service) { s.GateBy(rule) },
				notReady: "LoadLastSeq",
				twoSets:  servers.twoSets,
			}
			if servers.twoSets {
				with.dials = func(set topology.ServerSet, url string) string {
					if set == servers.refused {
						return testnats.StripCommitRelay(t, url)
					}
					rule.Patched = []natsversion.HubBuild{buildOf(t, url)}
					return url
				}
			}
			b := startBench(t, with)
			if servers.twoSets {
				other := bus.NewHubGateForTest(natsversion.ServiceCatchUp, rule, func() *natsgo.Conn { return servers.passes(b.service) })
				require.NoError(t, other.Serving(testnats.Context(t)), "the other set alone")
			}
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
		})
	}
}

func TestAReportComesOnARefusedBuild(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{
		calls:    answersTheOperator(),
		prepare:  func(s *catchup.Service) { s.GateBy(refusesEachBuild) },
		notReady: "LoadLastSeq",
	})
	operator, ctx := b.operator(t), testwait.Context(t)
	report, err := operator.Report(ctx, benchSession)
	require.NoError(t, err)
	require.Len(t, report.Reasons, 1)
	require.EqualValues(t, calls.BuildRefused, report.Reasons[0].Code)
	_, err = operator.GiveAgain(ctx, sessionmail.GiveRequest{RequestID: benchID(), Session: benchSession, Since: 7})
	requireAskAgain(t, err)
	_, err = operator.SetPlace(ctx, benchID(), benchSession)
	requireAskAgain(t, err)
	require.EqualValues(t, 1, b.calls.asked.Load())
	require.EqualValues(t, 2, b.metric(t, `envoy_catchup_cases_total{case="build_refused"}`), "a report finds nothing new")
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
