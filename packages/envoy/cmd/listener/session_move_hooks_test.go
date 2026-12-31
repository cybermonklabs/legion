//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestThatWaitsIsDroppedOnceTheSideIsKnownAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_request_waits"
	for name, leave := range map[string]func(t *testing.T, rig *relayRig, run *relayRun, consumer string){
		"a relay handed over": func(_ *testing.T, _ *relayRig, run *relayRun, _ string) {
			run.requestLeft = time.Now().Add(time.Hour)
		},
		"a relay that found no consumer looks again": func(_ *testing.T, _ *relayRig, run *relayRun, _ string) {
			run.missingUntil = time.Now().Add(time.Hour)
		},
		"a pull ended with its connection": func(t *testing.T, rig *relayRig, run *relayRun, consumer string) {
			pull, err := rig.consumers.Pull(testwait.Context(t), session, consumer)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pull.Stop)
			if err := rig.consumers.ForceReconnect(); err != nil {
				t.Fatal(err)
			}
			run.lost = pull
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			records := followMoves(t, rig.sessionConsumerRig)
			rig.subscribe(t, consumerRegistration(session, "epoch-1"))
			info, err := rig.consumers.Info(testwait.Context(t), session)
			if err != nil {
				t.Fatal(err)
			}
			conn := testnats.Connect(t, rig.url)
			t.Cleanup(conn.Close)
			if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+info.Name, conn.NewRespInbox(), []byte(`{"batch":1,"expires":600000000000}`)); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the pull request to wait at the consumer", func() bool {
				waits, err := rig.consumers.Info(testwait.Context(t), session)
				return err == nil && waits.NumWaiting == 1
			})
			run := &relayRun{sessionID: session, resume: make(chan uint64, 1)}
			leave(t, rig, run, info.Name)
			restart := func() {
				t.Helper()
				_, pull, _ := rig.relays.restart(testwait.Context(t), run)
				if pull == nil {
					t.Fatal("the restart began no pull")
				}
				pull.Stop()
				run.lost = nil
			}
			records.reads.fail.Store(true)
			restart()
			rig.requireSameConsumer(t, session, info.Created)
			records.reads.fail.Store(false)
			restart()
			if created := rig.created(t, session); created.Equal(info.Created) {
				t.Fatal("the consumer still holds the pull request that nobody answers")
			}
		})
	}
}
