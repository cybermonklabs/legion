package rolescenarios

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestZZAReceiptAndARefusalUnderALostLeaseHearClaimAgain(t *testing.T) {
	l := newRig(t).twoRoles()
	old, copies := l.running.epoch, l.running.reads()
	if len(copies) != 1 {
		t.Fatalf("%d copies wait, want 1", len(copies))
	}
	waiting := l.inMailbox()
	l.lose("KV_" + bus.RoleLeasesBucket)
	lost := roles.Group{Side: service, LeasesLostAt: l.clock.Now().UTC().Truncate(time.Millisecond)}
	l.serve(lost, lost)
	if got := l.running.receipt(copies[0]); got != native.RoleEndResultClaimAgain {
		t.Errorf("a receipt under the lost lease hears %s", got)
	}
	if got := l.running.refuses(copies[0]); got != native.RoleEndResultClaimAgain {
		t.Errorf("a refusal under the lost lease hears %s", got)
	}
	if got := l.running.page(0); got.Result != native.RoleCatchupResultClaimAgain {
		t.Errorf("a read under the lost lease hears %s", got.Result)
	}
	if n := l.inMailbox(); n != waiting {
		t.Errorf("%d copies wait, want %d: the two calls changed something", n, waiting)
	}
	l.clock.Pass(lossWait)
	if l.running.holds(); l.running.epoch <= old {
		t.Errorf("the epoch is %d, want one above %d", l.running.epoch, old)
	}
	if got := l.running.reads(); len(got) != 1 || got[0].Copy != copies[0].Copy || l.running.receipt(got[0]) != native.RoleEndResultDone {
		t.Errorf("under the new lease the holder reads %+v", got)
	}
}

type offClock struct {
	roleservice.GroupRecords
	off *time.Duration
}

func (g offClock) Read(ctx context.Context) (roleservice.Groups, error) {
	groups, err := g.GroupRecords.Read(ctx)
	groups.StoreTime = groups.StoreTime.Add(*g.off)
	return groups, err
}

func TestZZAReplicaWithAWrongClockGrantsNoRoleAndTheOtherOneDoes(t *testing.T) {
	for off, grants := range map[time.Duration]bool{8 * time.Second: true, -8 * time.Second: true, 12 * time.Second: false, -12 * time.Second: false} {
		t.Run(fmt.Sprint(off), func(t *testing.T) {
			opened := 0
			r := newRig(t, func(stores roleservice.Stores) roleservice.Stores {
				if opened++; opened == 1 {
					stores.Groups = offClock{stores.Groups, &off}
				}
				return stores
			})
			leases := func() uint64 {
				js, err := r.admin.JetStream()
				if err != nil {
					t.Fatal(err)
				}
				info, err := js.StreamInfo("KV_" + bus.RoleLeasesBucket)
				if err != nil {
					t.Fatal(err)
				}
				return info.State.LastSeq
			}
			before := leases()
			a := r.agent("ses_a")
			a.beat()
			r.onlyThrough(r.replicas[0], func() {
				for range 5 {
					got := a.triesToClaim(native.RoleClaimModeHard)
					t.Logf("the replica whose clock is off by %s answers %+v", off, got)
					if (got.Result == native.RoleClaimResultHeld) != grants || !grants && got.Result != native.RoleClaimResultUnavailable {
						t.Errorf("the replica answers %s, want a grant: %t", got.Result, grants)
					}
				}
			})
			if wrote := leases() != before; wrote != grants {
				t.Errorf("a lease was written: %t, want %t", wrote, grants)
			}
			if grants {
				return
			}
			r.onlyThrough(r.replicas[1], func() {
				if got := a.claim(native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld {
					t.Errorf("the replica with the right clock answers %+v", got)
				}
			})
			r.sent(r.agent("ses_sender").by, "one")
			r.onlyThrough(r.replicas[0], func() {
				if got := a.triesToRead(0); got.Result != native.RoleCatchupResultUnavailable {
					t.Errorf("the replica with the wrong clock answers a read with %+v", got)
				}
			})
			r.onlyThrough(r.replicas[1], func() {
				if got := a.reads(); len(got) != 1 {
					t.Errorf("the replica with the right clock hands out %d copies", len(got))
				}
			})
		})
	}
}

func (r *rig) zzChain(session string) []native.RoleChainRow {
	r.t.Helper()
	ask := native.RoleChainRequest{Kind: native.RoleChainKindChain, Session: session}
	var rows []native.RoleChainRow
	for pages := 1; ; pages++ {
		request, err := native.EncodeRoleChainRequest(ask)
		if err != nil {
			r.t.Fatal(err)
		}
		subject, err := native.RoleChainSubject(native.RoleChainCallerCatchup, "catchup-a")
		if err != nil {
			r.t.Fatal(err)
		}
		got := answered(r.t, func() native.RoleChainAnswer {
			answer, err := native.DecodeRoleChainAnswer(r.ask(r.catchup, subject, nil, request).Data, ask)
			if err != nil {
				r.t.Fatal(err)
			}
			return answer
		}, func(got native.RoleChainAnswer) bool { return got.Outcome == native.RoleChainOutcomeUnavailable })
		if rows = append(rows, got.Rows...); got.Continuation == "" {
			r.t.Logf("the chain of %s has %d rows on %d pages", session, len(rows), pages)
			return rows
		}
		ask.Continuation = got.Continuation
	}
}

func TestZZALongChainSaysWhichSessionsLive(t *testing.T) {
	const sessions = 60
	r := newRig(t)
	name := func(i int) string { return fmt.Sprintf("ses_%03d", i) }
	var agents []*agent
	for i := range sessions {
		a := r.agent(name(i))
		a.beat()
		var change []func(*native.RoleClaimRequest)
		if i > 0 {
			change = append(change, replaces(name(i-1)))
		}
		if got := a.claim(native.RoleClaimModeSoft, change...); got.Result != native.RoleClaimResultHeld {
			t.Fatalf("%s takes the place of the one before it and hears %+v", name(i), got)
		}
		agents = append(agents, a)
	}
	check := func(when string, lives func(i int) bool) {
		t.Helper()
		rows := r.zzChain(name(sessions - 1))
		if len(rows) != sessions-1 {
			t.Fatalf("%s: %d rows, want %d", when, len(rows), sessions-1)
		}
		count := map[string]int{}
		for n, row := range rows {
			i := sessions - 2 - n
			count[row.State]++
			if row.Predecessor != name(i) || row.Successor != name(i+1) || (row.State == native.RoleChainStateLive) != lives(i) {
				t.Errorf("%s: row %d is %+v, want %s, living: %t", when, n, row, name(i), lives(i))
			}
		}
		t.Logf("%s: %v", when, count)
	}
	check("right after the claims", func(int) bool { return true })
	r.clock.Pass(301 * time.Second)
	for _, i := range []int{3, 40} {
		agents[i].beat()
	}
	check("after 301 s in which two of them had a heartbeat", func(i int) bool { return i == 3 || i == 40 })
}
