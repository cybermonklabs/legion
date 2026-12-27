//go:build catchupload

package loadrun

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestCatchupLoadGuard(t *testing.T) {
	run := FromFlags(Run{Name: t.Name(), Replicas: 3, Offers: []Offer{{Kind: "register", PerSecond: 289, Contexts: 1}}, Duration: 150 * time.Second})
	expected := run.Offers[0].PerSecond * (run.Duration + run.WarmUp).Seconds()
	run.Offers[0].Contexts = int(math.Ceil(expected+6*math.Sqrt(expected))) + 32
	load := newLoad(t, run, options{})
	updates := load.clients["register"][:min(32, len(load.clients["register"]))]
	for _, c := range updates {
		if err := c.register(testnats.Context(t), []string{"notifications.team.guard.old.>"}); err != nil {
			t.Fatal(err)
		}
		c.used = true
	}
	load.beforeMeasured = func(ctx context.Context) func() {
		var workers sync.WaitGroup
		for _, c := range updates {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for ctx.Err() == nil {
					for _, verb := range []string{"follow", "unfollow"} {
						request := listenerwire.CatchupFollowRequest{RequestID: randomID(), Change: randomID(), Topics: []string{"notifications.team.guard.new.>"}}
						body := must(listenerwire.EncodeCatchup(request))
						if verb == "unfollow" {
							body = must(listenerwire.EncodeCatchup(listenerwire.CatchupUnfollowRequest(request)))
						}
						answer, err := c.send(ctx, verb, body)
						if ctx.Err() != nil {
							return
						}
						if err != nil {
							t.Error(err)
							return
						}
						if _, err := native.DecodeContextCommitAnswer(answer); err != nil {
							t.Errorf("guard-side %s: %s: %v", verb, answer, err)
							return
						}
					}
					if !waitUntil(ctx, time.Now().Add(100*time.Millisecond)) {
						return
					}
				}
			}()
		}
		return workers.Wait
	}
	load.execute(t, artifactDir(t))
	if err := load.Report.CheckAccounting(); err != nil {
		t.Error(err)
	}
	if load.Report.Latency.P99Seconds >= 10 {
		t.Errorf("registration p99 %.6fs is not below landing_wait 10s", load.Report.Latency.P99Seconds)
	}
	updateHeads := map[string]bool{}
	for _, c := range updates {
		updateHeads[testnats.KVSubject(native.ContextRecordsBucket, must(native.ContextHeadKey(c.sid, c.cid)))] = true
	}
	guarded := 0
	for guard, err := range load.Report.Guards.All() {
		if err != nil {
			t.Fatal(err)
		}
		if guard.Kind != "creation" {
			continue
		}
		guarded++
		listings, gets, listed := 0, 0, false
		for _, call := range guard.Calls {
			if call.Stream != "KV_"+native.ContextRecordsBucket {
				t.Errorf("guard %s read another stream %s", guard.Subject, call.Stream)
			}
			if call.Operation == "STREAM.INFO" {
				listings++
				listed = listed || call.Listed
				if call.Filter != guard.Subject {
					t.Errorf("guard %s listed filter %s", guard.Subject, call.Filter)
				}
				if updateHeads[call.Filter] {
					t.Errorf("ordinary follow/unfollow listed its head %s", call.Filter)
				}
			} else if call.Operation == "STREAM.MSG.GET" {
				gets++
				if call.LastBySubject != guard.Subject {
					t.Errorf("guard %s read another subject %s", guard.Subject, call.LastBySubject)
				}
			}
		}
		if listings > 1 || (listed && gets > 1) || (!listed && gets > 0) {
			t.Errorf("guarded first write %s: listings %d, gets %d, listed %t; want at most one listing and one get only if listed", guard.Subject, listings, gets, listed)
		}
	}
	registrations := map[string]bool{}
	for _, c := range load.clients["register"] {
		registrations[testnats.KVSubject(native.ContextRecordsBucket, must(native.ContextHeadKey(c.sid, c.cid)))] = true
	}
	for call, err := range load.Report.StreamCalls.All() {
		if err != nil {
			t.Fatal(err)
		}
		if call.Operation == "STREAM.INFO" && updateHeads[call.Filter] {
			t.Errorf("ordinary follow/unfollow listed its head %s", call.Filter)
		}
		if call.Guard == 0 && (registrations[call.Filter] || registrations[call.LastBySubject]) {
			t.Errorf("leader guard read %s %s%s belongs to no recorded guarded write", call.Operation, call.Filter, call.LastBySubject)
		}
	}
	if guarded == 0 {
		t.Fatal("no first-registration expect-zero guard was recorded")
	}
}
