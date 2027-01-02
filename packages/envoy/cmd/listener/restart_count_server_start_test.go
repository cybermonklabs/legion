//go:build testhooks

package main

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

// A server that starts again forgets which messages it was to send once more, and sends an unconfirmed
// one when AckWait has run out, so the rows use one that is shorter than the listener's minute.
const serverStartAckWait = 3 * time.Second

func newServerStartRig(t *testing.T, mode consumernames.Mode) (*restartRig, *testnats.Server) {
	t.Helper()
	server, url := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	landed := &landedCreateRig{admin: testnats.Connect(t, url), agent: contracts.LegacyAgentSubject(landedCreateSession)}
	if mode == consumernames.ModeFresh {
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), landed.admin, bustest.ConnRequester{Conn: landed.admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	named := []bus.ConnectOption{bus.WithConsumerNames(mode)}
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url, named...), url, url, named, nil)
	landed.outcomeRig = outcomeRigOver(relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))
	landed.deps.consumers.consumerCounts = newSessionConsumerCounts(landed.met)
	landed.relays.looksAsHolder()
	_, landed.lines = withRelayLog(t, landed.outcomeRig)
	landed.deps.consumers.consumers.SetAckWait(serverStartAckWait)
	landed.register(t, landedCreateSession)
	landed.run = &relayRun{id: "run-server-start", sessionID: landedCreateSession, done: make(chan struct{}), resume: make(chan uint64, 1), gain: &bindEvidence{}}
	landed.relays.relayFor(landedCreateSession, nil, landed.run, relayStartRegistration)
	r := &restartRig{landedCreateRig: landed, mode: mode, read: map[restartStep]uint64{}}
	r.starts(t)
	r.counts, r.wrote = r.reasons(t), len(r.recreatedRecords())
	return r, server
}

// The guide names one more window in which envoy_session_consumer_restarts_total is wrong, below its
// marked list, since it takes two events that do not cause each other: a NATS server that runs in no
// cluster starts again between a restart's two updates of AckWait, and before that another process makes
// the consumer again, or another process's restart sets AckWait back. The server then answers the second
// update from the time of its own start, with exactly the settings that the restart sent, so the restart
// takes the consumer that it keeps for another one, with a wrong creation time. One replacement counts
// under other, though another process's restart made none, and one more at the relay's next start, which
// reads the true time. No other reason counts, the relay's record holds as many replacements, and each
// message of the session comes. Controls: each of the three events alone counts what happened.
func TestAServerStartAndASecondEventInARestartCountOneReplacementTooMany(t *testing.T) {
	t.Parallel()
	const (
		nothing     = "no second event"
		makesAgain  = "another process makes the consumer again"
		setsAckWait = "another process's restart sets AckWait back"
	)
	for _, row := range []struct {
		second      string
		mode        consumernames.Mode
		serverStart bool
		first, next float64
	}{
		{second: nothing, mode: consumernames.ModeFixed, serverStart: true},
		{second: nothing, mode: consumernames.ModeFresh, serverStart: true},
		{second: makesAgain, mode: consumernames.ModeFixed, first: 1, next: 1},
		{second: setsAckWait, mode: consumernames.ModeFixed},
		{second: setsAckWait, mode: consumernames.ModeFresh},
		{second: makesAgain, mode: consumernames.ModeFixed, serverStart: true, first: 1, next: 2},
		{second: setsAckWait, mode: consumernames.ModeFixed, serverStart: true, first: 1, next: 2},
		{second: setsAckWait, mode: consumernames.ModeFresh, serverStart: true, first: 1, next: 2},
	} {
		t.Run(fmt.Sprintf("%s names, %s, the server starts again: %t", row.mode, row.second, row.serverStart), func(t *testing.T) {
			t.Parallel()
			r, server := newServerStartRig(t, row.mode)
			held := r.leavesMessage(t)
			before, other, consumers := r.info(t), r.otherProcess(t, row.mode), r.deps.consumers.consumers
			other.SetAckWait(serverStartAckWait)
			filters, played := before.Config.FilterSubjects, false
			consumers.SetRequeueHold(func(ctx context.Context) error {
				switch row.second {
				case makesAgain:
					r.vanishes(t)
					if start, err := other.Ensure(ctx, landedCreateSession, filters, before.AckFloor.Stream+1); err != nil || !start.Created {
						t.Errorf("the plant did not take: the other process's create = %+v, %v", start, err)
					}
				case setsAckWait:
					if start, err := other.RestartAtFloor(ctx, landedCreateSession, filters); err != nil || start.Created {
						t.Errorf("the plant did not take: the other process's restart = %+v, %v; want the consumer kept", start, err)
					}
				}
				if row.serverStart {
					server.FlipStored(t, bus.Stream)
				}
				played = true
				return nil
			})
			restarted := r.restart(t)
			consumers.SetRequeueHold(nil)
			if !played || restarted.pull == nil || restarted.start.Created {
				t.Fatalf("the plant did not take: the restart = %+v, played: %t; want the consumer kept", restarted, played)
			}
			stands := r.info(t).Created
			if remade := !stands.Equal(before.Created); remade != (row.second == makesAgain) {
				t.Fatalf("the plant did not take: the consumer was made again: %t", remade)
			}
			requireCounts := func(after string, replacements float64) {
				t.Helper()
				want := map[string]float64{}
				if replacements > 0 {
					want[metrics.Other] = replacements
				}
				if got := r.since(t); !maps.Equal(got, want) {
					t.Errorf("after %s: %s counted %v, want %v", after, consumerRestartsMetric, got, want)
				}
				if wrote := r.recreatedRecords()[r.wrote:]; float64(len(wrote)) != replacements {
					t.Errorf("after %s: the relay log holds %d consumer_recreated records, want %v: %v", after, len(wrote), replacements, wrote)
				}
			}
			requireMessage := func(after string, start landedRestart, want uint64) {
				t.Helper()
				msg, err := start.pull.Next(testwait.Context(t))
				if err != nil || msg.StreamSeq != want {
					t.Fatalf("after %s: the session's next message is %d, %v; want %d", after, msg.StreamSeq, err, want)
				}
				if err := msg.Ack(); err != nil {
					t.Fatalf("after %s: confirm message %d: %v", after, want, err)
				}
				start.pull.Stop()
				r.requests(t, false)
			}
			if named := restarted.start.CreatedAt.Equal(stands); named == (row.serverStart && row.second != nothing) {
				t.Errorf("the restart names the consumer of %s, and the one of %s stands", restarted.start.CreatedAt, stands)
			}
			requireCounts("the restart", row.first)
			requireMessage("the restart", restarted, held)

			_, later := storeAs(t, r.relayRig, landedCreateSession, "later-")
			next := r.restart(t)
			if next.pull == nil || next.start.Created || !next.start.CreatedAt.Equal(stands) {
				t.Fatalf("the relay's next start = %+v, want the consumer of %s kept", next, stands)
			}
			requireCounts("the relay's next start", row.next)
			requireMessage("the relay's next start", next, later)
			r.starts(t)
			requireCounts("the start after that", row.next)
		})
	}
}
