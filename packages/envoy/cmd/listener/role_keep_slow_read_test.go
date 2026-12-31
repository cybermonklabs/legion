package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	keptSlowReadLine = "listener kept role read a lane slowly; a read by the sweep holds the sweep's next read of a kept lane"
	keptSlowWalkLine = "listener kept role sweep ended its walk of the kept copies at a slow read, so the next pass reads on from there"
)

// TestASlowReadBySubjectOfAKeptLaneIsLoggedWithItsSubjectAndStart holds at a proxy for 1.2 s,
// in turn, a sweep pass's read of a lane's open stretch, a drain's read of a lane's open stretch
// through the index, both of which read from one kept message to the next (NextKeptMessage), and a
// pass's read of the kept prefix. Each must log one line that names the lane's subject and the
// read's start. Each control row makes the same read unheld and must log no line.
func TestASlowReadBySubjectOfAKeptLaneIsLoggedWithItsSubjectAndStart(t *testing.T) {
	t.Parallel()
	type site struct {
		name  string
		setup func(t *testing.T, ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) (read func(), subject string)
		line  string
		where func(role string) map[string]any
	}
	laneWhere := func(site string) func(string) map[string]any {
		return func(role string) map[string]any {
			return map[string]any{"role": role, "site": site, "subject": bus.KeptRoleSubject(role)}
		}
	}
	sites := []site{
		{
			name: "a pass's read of a lane's open stretch",
			setup: func(t *testing.T, ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) (func(), string) {
				keepUnended(t, cfg.client, role)
				keepUnended(t, cfg.client, role)
				sweep := newKeptRoleSweep()
				return func() { sweepPassEnded(ctx, cfg, sweep) }, bus.KeptTopicPrefix + ">"
			},
			line:  keptSlowReadLine,
			where: laneWhere("stretch"),
		},
		{
			name: "a drain's read of a lane's open stretch",
			setup: func(t *testing.T, ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) (func(), string) {
				lane := keptLane{role: role}
				first := keepUnended(t, cfg.client, role)
				last := keepUnended(t, cfg.client, role)
				stream, err := cfg.client.StreamID(ctx)
				if err != nil {
					t.Fatal(err)
				}
				stored, err := cfg.client.StoredMessageAtInTurn(ctx, last)
				if err != nil {
					t.Fatal(err)
				}
				leader, err := cfg.client.StreamLeader(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var walk keptCopyWalk
				walk.add(lane, walkedKeptCopy{seq: first})
				walk.openLane(lane, keptOpenRange{from: first + 1, through: last})
				cfg.keptIndex.publish(walk, 0, last, stored.Time, stream, leader)
				return func() {
					if _, _, err := nextKeptCopy(ctx, cfg, lane, first, bus.KeptSearch{}); err != nil {
						t.Errorf("read role %s's lane past %d: %v", role, first, err)
					}
				}, bus.KeptTopicPrefix + ">"
			},
			line:  keptSlowReadLine,
			where: laneWhere("drain"),
		},
		{
			name: "a pass's read of the kept prefix",
			setup: func(t *testing.T, ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) (func(), string) {
				keepEnded(t, cfg.client, role, 0)
				sweep := newKeptRoleSweep()
				sweepPassEnded(ctx, cfg, sweep)
				keepEnded(t, cfg.client, role+"-later", 0)
				return func() { sweepPassEnded(ctx, cfg, sweep) }, bus.KeptTopicPrefix + ">"
			},
			line: keptSlowWalkLine,
			where: func(string) map[string]any {
				return map[string]any{"filter": bus.KeptTopicPrefix + ">"}
			},
		},
	}
	for i, site := range sites {
		for _, held := range []bool{false, true} {
			name := "control: unheld, " + site.name
			if held {
				name = site.name + " held 1.2 s"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				url := testnats.URL(t)
				proxy := testnats.StartProxy(t, url)
				harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
				cfg := harness.config
				cfg.keptScanMax = 1
				ctx := testwait.Context(t)
				role := "slow-read-site-" + string(rune('a'+i))
				read, subject := site.setup(t, ctx, cfg, role)
				if held {
					encoded, err := json.Marshal(subject)
					if err != nil {
						t.Fatal(err)
					}
					withheld := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":`+string(encoded))
					t.Cleanup(withheld.Release)
					ended := make(chan struct{})
					go func() {
						defer close(ended)
						read()
					}()
					testwait.Receive(t, "the read by "+subject, withheld.Held())
					time.Sleep(roleKeepSlowRead + 200*time.Millisecond)
					withheld.Release()
					testwait.Receive(t, "the read to end", ended)
				} else {
					read()
				}
				lines := linesIn(harness.logs.String(), site.line, site.where(role))
				if !held {
					if len(lines) != 0 {
						t.Fatalf("with no read held the listener logged %v, want no line %q", lines, site.line)
					}
					return
				}
				if len(lines) == 0 {
					t.Fatalf("the read by %s took over %v and the listener logged no line %q with %v", subject, roleKeepSlowRead, site.line, site.where(role))
				}
				for _, key := range []string{"start", "took"} {
					if _, ok := lines[0][key]; !ok {
						t.Errorf("the line %v names no %s", lines[0], key)
					}
				}
			})
		}
	}
}
