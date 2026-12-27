package main

import (
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The unfollow probe reads permitted both with no catch-up serving and against a running catch-up
// process, which answers the probe bad_request and writes nothing for it. The recorder leaves out the
// rate slots, which each replica renews by itself.
func TestTheUnfollowProbeReadsPermittedWithAndWithoutCatchUp(t *testing.T) {
	t.Parallel()
	t.Run("without catch-up", func(t *testing.T) {
		t.Parallel()
		hub, seed := dispatchGrantedNATS(t)
		state := nativeRemovalStartup(t, hub.URL(), underDispatchsPrefix, map[string]string{"NATS_NKEY_SEED": seed})
		requireProbesWithin(t, state.reportProbes(t), "permitted", "permitted")
	})

	t.Run("with catch-up", func(t *testing.T) {
		t.Parallel()
		const identity = "host%2Eexample"
		program := catchuptest.StartProgram(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-catchup", Dir: "../catchup", Flags: []string{"-tags", "natslive"}}), []string{identity}, nil)
		cluster := program.Cluster
		recorder := cluster.Connect(t, 0, cluster.Operator)
		var mu sync.Mutex
		var written []string
		for _, bucket := range []string{native.ContextRecordsBucket, native.TransfersBucket} {
			_, err := recorder.Subscribe("$KV."+bucket+".>", func(msg *nats.Msg) {
				if strings.HasPrefix(msg.Subject, "$KV."+native.ContextRecordsBucket+".q.") {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				written = append(written, msg.Subject)
			})
			require.NoError(t, err)
		}
		user := cluster.Dispatch(t, identity)
		answers := make(chan listenerwire.CatchupDispatchUnfollowAnswer, 1)
		_, err := recorder.Subscribe(user.InboxPrefix+".>", func(msg *nats.Msg) {
			if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](msg.Data); err == nil {
				select {
				case answers <- answer:
				default:
				}
			}
		})
		require.NoError(t, err)
		require.NoError(t, recorder.FlushWithContext(testnats.Context(t)))

		state := nativeRemovalStartup(t, cluster.URLs()[0], underDispatchsPrefix, map[string]string{"NATS_NKEY_SEED": user.Seed})
		requireProbesWithin(t, state.reportProbes(t), "permitted", "permitted")
		answer := testwait.Receive(t, "catch-up's answer to the unfollow probe", answers)
		require.NotNil(t, answer.Refusal)
		require.Equal(t, listenerwire.CatchupRefusalBadRequest, answer.Refusal.Code)
		require.NoError(t, recorder.FlushWithContext(testnats.Context(t)))
		mu.Lock()
		defer mu.Unlock()
		require.Empty(t, written, "the probes wrote to a bucket")
	})
}
