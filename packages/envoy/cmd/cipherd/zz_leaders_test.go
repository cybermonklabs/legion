//go:build unix && testhooks

package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func TestZZLeadersOfTheStores(t *testing.T) {
	rounds, err := strconv.Atoi(os.Getenv("ZZ_ROUNDS"))
	if err != nil {
		t.Fatal(err)
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "hubprocess", Target: "../../internal/testnats/cmd/hubprocess"})
	for n := range rounds {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			t.Parallel()
			keys := testnats.NewCalloutKeys(t)
			seed, key := testnats.User(t)
			hubs := testnats.StartCalloutHubProcesses(t, binary, keys, func(_, address string) string { return address },
				testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
			s := &reachStand{setsStand: &setsStand{makerSeed: seed}, makers: map[string]*nats.Conn{}}
			for _, hub := range hubs {
				s.todays = append(s.todays, hub.URL())
			}
			s.signsInMaker(t, "", hubs[0].URL(), seed)
			began := time.Now()
			s.makesReachStores(t)
			made := time.Now()
			js := jetStreamOf(t, s.makers[""])
			var names []string
			for name := range js.StreamNames() {
				names = append(names, name)
			}
			var mu sync.Mutex
			var lines []string
			say := func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				lines = append(lines, fmt.Sprintf(format, args...))
			}
			var done sync.WaitGroup
			for _, name := range names {
				done.Go(func() {
					leader, lastGood, late := "", made, false
					for first := true; time.Since(made) < 15*time.Second; time.Sleep(200 * time.Millisecond) {
						ctx, cancel := context.WithTimeout(t.Context(), time.Second)
						info, err := js.StreamInfo(name, nats.Context(ctx))
						cancel()
						if err != nil || info.Cluster == nil || info.Cluster.Leader == "" {
							late = true
							continue
						}
						if gap := time.Since(lastGood); gap > 1500*time.Millisecond && late {
							say("GAP %s: no answer for %s until +%s, leader %s -> %s", name, gap.Round(10*time.Millisecond), time.Since(made).Round(10*time.Millisecond), leader, info.Cluster.Leader)
						} else if leader != "" && leader != info.Cluster.Leader {
							say("CHANGE %s at +%s: leader %s -> %s", name, time.Since(made).Round(10*time.Millisecond), leader, info.Cluster.Leader)
						}
						behind := ""
						for _, replica := range info.Cluster.Replicas {
							if !replica.Current || replica.Offline || replica.Active > 3*time.Second {
								behind += fmt.Sprintf(" %s(current %t, offline %t, active %s, lag %d)", replica.Name, replica.Current, replica.Offline, replica.Active.Round(time.Millisecond), replica.Lag)
							}
						}
						if behind != "" {
							say("BEHIND %s at +%s, leader %s:%s", name, time.Since(made).Round(10*time.Millisecond), info.Cluster.Leader, behind)
						}
						leader, lastGood, late, first = info.Cluster.Leader, time.Now(), false, false
					}
					if late {
						say("GAP %s: no answer at the end, for %s", name, time.Since(lastGood).Round(10*time.Millisecond))
					}
				})
			}
			done.Go(func() {
				for number := 0; time.Since(made) < 15*time.Second; number++ {
					at := time.Now()
					ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
					_, err := kvpublish.Update(ctx, s.maker("KV_"+topology.SessionRecordsBucket), "$KV."+topology.SessionRecordsBucket+".zz."+strconv.Itoa(number), []byte("x"), 0)
					cancel()
					if took := time.Since(at); err != nil || took > time.Second {
						say("WRITE of the records at +%s took %s: %v", at.Sub(made).Round(10*time.Millisecond), took.Round(10*time.Millisecond), err)
					}
					time.Sleep(100 * time.Millisecond)
				}
			})
			done.Wait()
			mu.Lock()
			defer mu.Unlock()
			bad := false
			for _, line := range lines {
				bad = bad || !strings.HasPrefix(line, "BEHIND")
			}
			t.Logf("ZZ round %d: stores made in %s, %d streams, bad %t, %d lines\n%s", n, made.Sub(began).Round(10*time.Millisecond), len(names), bad, len(lines), strings.Join(lines[:min(40, len(lines))], "\n"))
			if bad {
				for _, hub := range hubs {
					if err := os.WriteFile(fmt.Sprintf("%s/round%d-%s.log", os.Getenv("ZZ_OUT"), n, hub.Name()), []byte(hub.Log()), 0o600); err != nil {
						t.Error(err)
					}
				}
				_ = os.WriteFile(fmt.Sprintf("%s/round%d.txt", os.Getenv("ZZ_OUT"), n), []byte("made "+made.UTC().Format(time.RFC3339Nano)+"\n"+strings.Join(lines, "\n")), 0o600)
			}
		})
	}
}
