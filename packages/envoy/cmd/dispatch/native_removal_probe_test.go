package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const probesReadWithin = 10 * time.Second

type reportedProbe struct {
	Result string     `json:"result"`
	At     *time.Time `json:"at"`
	Reason *string    `json:"reason"`
}

type reportedProbes struct {
	Unfollow     reportedProbe `json:"probe"`
	TransferRead reportedProbe `json:"transfer_read_probe"`
}

func (p reportedProbes) read(unfollow, transferRead string) bool {
	return p.Unfollow.Result == unfollow && p.TransferRead.Result == transferRead && p.Unfollow.At != nil && p.TransferRead.At != nil
}

func (p reportedProbes) requireUnsent(t *testing.T, reason string) {
	t.Helper()
	for _, probe := range []reportedProbe{p.Unfollow, p.TransferRead} {
		require.Equal(t, "unknown", probe.Result)
		require.Nil(t, probe.At)
		require.NotNil(t, probe.Reason)
		require.Equal(t, reason, *probe.Reason)
	}
}

func (state *startupState) reportProbes(t *testing.T) func() reportedProbes {
	t.Helper()
	latch := api.NewLatch(nil, state.boot.NativeRemovalStep, state.boot.NATSInboxPrefix != "", "", clock.Real(), nil)
	state.probeNativeRemoval(latch)
	healthz := healthzHandler(nil, clock.Real(), clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil, latch)
	return func() reportedProbes {
		t.Helper()
		response := httptest.NewRecorder()
		healthz(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health struct {
			NativeRemoval reportedProbes `json:"native_removal"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &health), response.Body.String())
		return health.NativeRemoval
	}
}

func requireProbesWithin(t *testing.T, healthz func() reportedProbes, unfollow, transferRead string) reportedProbes {
	t.Helper()
	var probes reportedProbes
	testwait.WithinPolling(t, probesReadWithin, 20*time.Millisecond, "/healthz to report the unfollow probe "+unfollow+" and the transfer-read probe "+transferRead, func() bool {
		probes = healthz()
		return probes.read(unfollow, transferRead)
	})
	return probes
}

func dispatchGrantedNATS(t *testing.T, without ...string) (hub *testnats.Granted, seed string) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch(underDispatchsPrefix["ENVOY_MACHINE_ID"])
	for _, row := range without {
		require.Contains(t, grant.Publish, row)
	}
	publish := slices.DeleteFunc(slices.Clone(grant.Publish), func(row string) bool { return slices.Contains(without, row) })
	subscribe := slices.DeleteFunc(slices.Clone(grant.Subscribe), func(row string) bool { return row == nats.InboxPrefix+">" })
	require.Len(t, subscribe, len(grant.Subscribe)-1)
	return testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: append(subscribe, underDispatchsPrefix["DISPATCH_INBOX_PREFIX"]+".>"), Deny: grant.SubscribeDeny},
	}}), seed
}

func dispatchUnfollowSubject(t *testing.T) string {
	t.Helper()
	subject, err := listenerwire.CatchupDispatchUnfollowSubject("host%2Eexample")
	require.NoError(t, err)
	return subject
}

// Under Dispatch's grant without the publish row of its own unfollow subject, NATS refuses the
// probe's request, and the unfollow probe reads refused beside a permitted transfer-read probe.
func TestTheUnfollowProbeReadsRefusedWithoutThePublishRow(t *testing.T) {
	t.Parallel()
	hub, seed := dispatchGrantedNATS(t, dispatchUnfollowSubject(t))
	state := nativeRemovalStartup(t, hub.URL(), underDispatchsPrefix, map[string]string{"NATS_NKEY_SEED": seed})
	probes := requireProbesWithin(t, state.reportProbes(t), "refused", "permitted")
	require.Nil(t, probes.Unfollow.Reason)
	require.Nil(t, probes.TransferRead.Reason)
}

// A responder that takes the unfollow probe's request and never answers leaves the probe unknown
// for its timeout, on a server that refuses nothing, and holds back no other probe's result.
func TestTheUnfollowProbeReadsUnknownWhenNothingAnswers(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	responder := testnats.Connect(t, uri)
	heard := make(chan *nats.Msg, 1)
	_, err := responder.ChanSubscribe(dispatchUnfollowSubject(t), heard)
	require.NoError(t, err)
	require.NoError(t, responder.FlushWithContext(testnats.Context(t)))
	probes := requireProbesWithin(t, nativeRemovalStartup(t, uri, underDispatchsPrefix).reportProbes(t), "unknown", "permitted")
	require.NotNil(t, probes.Unfollow.Reason)
	require.Equal(t, "timeout", *probes.Unfollow.Reason)
	var request listenerwire.CatchupDispatchUnfollowRequest
	require.NoError(t, json.Unmarshal(testwait.Receive(t, "the unfollow probe's request", heard).Data, &request))
	require.NotRegexp(t, "^[0-9a-f]{32}$", request.Change, "the probe's request carries a change id catch-up may take")
}

// The transfer-read probe makes both of the transfer read's calls: it reads refused where Dispatch's
// grant lacks either of their rows, and permitted where it holds both, whether or not the bucket is
// there.
func TestTheTransferReadProbeReadsRefusedWithoutEitherRow(t *testing.T) {
	t.Parallel()
	reads := natsgrant.DispatchTransferReads()
	require.Len(t, reads, 2)
	for _, row := range []struct {
		name    string
		without []string
		bucket  bool
		want    string
	}{
		{"without both rows", reads, true, "refused"},
		{"with STREAM.INFO alone", reads[1:], true, "refused"},
		{"with both rows", nil, true, "permitted"},
		{"with both rows and no bucket", nil, false, "permitted"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub, seed := dispatchGrantedNATS(t, row.without...)
			if row.bucket {
				testnats.CreateKeyValueOn(t, testnats.Connect(t, hub.AdminURL), &nats.KeyValueConfig{Bucket: native.TransfersBucket})
			}
			state := nativeRemovalStartup(t, hub.URL(), underDispatchsPrefix, map[string]string{"NATS_NKEY_SEED": seed})
			requireProbesWithin(t, state.reportProbes(t), "permitted", row.want)
		})
	}
}

// A server that starts while NATS is down reports both probes unknown and sends none; once NATS
// comes up, its first connection makes both, with no restart.
func TestTheProbesRunAtAFirstConnectionMadeAfterStart(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	server.Stop(t)
	healthz := nativeRemovalStartup(t, uri, underDispatchsPrefix).reportProbes(t)
	healthz().requireUnsent(t, "not_probed")
	server.Start(t)
	requireProbesWithin(t, healthz, "permitted", "permitted")
}
