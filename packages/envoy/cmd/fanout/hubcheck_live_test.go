//go:build natslive && testhooks

package main

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestOneSetTakesThreeConnectionsAndTwoSetsTakeFive(t *testing.T) {
	t.Parallel()
	storing, answering := natscred.FanoutUser+" ", natscred.FanoutAnswerUser+" "
	for sets, want := range map[int][][]string{
		1: {{storing + "envoy-fanout-log-write", storing + "envoy-fanout-log-read", answering + "envoy-fanout-log-answer"}},
		2: {{storing + "envoy-fanout-log-write", storing + "envoy-fanout-log-read", answering + "envoy-fanout-log-answer"},
			{storing + "envoy-fanout-mailboxes-write", storing + "envoy-fanout-mailboxes-read"}},
	} {
		t.Run(fmt.Sprintf("sets_%d", sets), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, sets)
			p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
			p.awaitServing(t, native.FanoutSlices)
			for i, side := range r.sides() {
				if got := side.opened(); !slices.Equal(got, want[i]) {
					t.Errorf("set %d took the connections %q, want %q", i+1, got, want[i])
				}
			}
			if got := r.ask(t, native.FanoutSlices, testwait.UntilGiveUp(t)); !slices.Equal(got, everySession()) {
				t.Errorf("the followers are %v, want one of each slice, %v", got, everySession())
			}
		})
	}
}

func TestARefusedBuildServesNothing(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		build     natsversion.HubBuild
		mailboxes bool
	}{
		"stock":                        {build: natsversion.HubBuild{Version: testnats.ServerVersion(), GitCommit: "0045630"}},
		"another_commit_of_the_tag":    {build: unlisted},
		"no_commit":                    {build: natsversion.HubBuild{Version: listed.Version}},
		"the_servers_of_the_mailboxes": {build: unlisted, mailboxes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 2)
			refused := r.log
			if row.mailboxes {
				refused = r.mailboxes
			}
			refused.name(row.build)
			p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
			testwait.Until(t, "the build to be refused or to serve", func() (string, bool) {
				_, body := p.readiness()
				return body, p.counted(hubRefusals) > 0 || p.taken() > 0
			})
			if status, body := p.readiness(); p.taken() > 0 || status == 200 {
				t.Fatalf("fan-out serves on a build that is not permitted: %d slices taken, /readyz %d %s", p.taken(), status, body)
			}
			if asks := refused.asks.Load(); asks != 0 {
				t.Errorf("a connection to a refused server asked %d questions, want none", asks)
			}
			refused.name(listed)
			p.clock.AwaitArmed(t, "the next try", 1)
			p.clock.Advance(time.Second)
			p.awaitServing(t, native.FanoutSlices)
		})
	}
}

func TestFanoutGoesOnOnABuildThatIsNotListedAndSaysSo(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		rule natsversion.HubRule
		log  float64
	}{
		"no_list":                       {natsversion.HubRule{}, 1},
		"listed_without_the_old_blocks": {hubRule, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 2)
			r.rule = row.rule
			r.mailboxes.name(firstTag)
			p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
			p.awaitServing(t, native.FanoutSlices)
			for servers, want := range map[string]float64{"log": row.log, "mailboxes": 1} {
				if got := p.counted(`envoy_fanout_hub_unlisted{servers="` + servers + `"}`); got != want {
					t.Errorf("the gauge of the %s servers is %v, want %v", servers, got, want)
				}
			}
		})
	}
}

func TestAReplacementOnARefusedBuildNeverServes(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	first := p.stores(t)
	r.mailboxes.name(unlisted)
	p.at(t, 9*time.Minute)
	testwait.Until(t, "the replacement to be refused or to serve", func() (float64, bool) {
		refusals := p.counted(hubRefusals)
		return refusals, refusals > 0 || p.stores(t) != first
	})
	if p.stores(t) != first {
		t.Fatal("the slices moved to a connection on a build that is not permitted")
	}
	if status, body := p.readiness(); status != 200 {
		t.Fatalf("not ready while the first connections are valid: %d %s", status, body)
	}
	p.at(t, 10*time.Minute)
	if first.Valid() {
		t.Fatal("the first connections are valid past their end")
	}
	if status, body := p.readiness(); status == 200 || !strings.Contains(body, natsversion.ErrHubNotFixed.Error()) {
		t.Fatalf("/readyz %d %s without a permitted connection, want 503 with the refusal", status, body)
	}
}

func TestTheEndOfOneConnectionEndsThemAllAndMovesNoSlice(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	first, before := p.stores(t), r.copies(t)
	r.log.end("log-read")
	testwait.Until(t, "the connections to the mailboxes to end or the copying on them to go on", func() (uint64, bool) {
		now := r.copies(t)
		return now, first.Context().Err() != nil || now > before+100
	})
	if first.Context().Err() == nil {
		t.Fatal("the slices went on storing on the old connection to the mailboxes after one to the log's servers ended")
	}
	testwait.Eventually(t, "every slice to go on with the next connections", func() bool {
		running := p.running()
		return len(running) == native.FanoutSlices && !slices.ContainsFunc(slices.Collect(maps.Values(running)), func(c *copier) bool { return c.moved() == 0 })
	})
	if p.taken() != native.FanoutSlices {
		t.Fatalf("%d takes of %d slices: new connections moved a slice", p.taken(), native.FanoutSlices)
	}
	after := r.copies(t)
	testwait.Eventually(t, "the copying to go on", func() bool { return r.copies(t) > after+native.FanoutSlices })
	testwait.Eventually(t, "the old connections to close", func() bool {
		return r.mailboxes.open("mailboxes-write") == 1 && r.mailboxes.open("mailboxes-read") == 1 && r.log.open("log-write") == 1 && r.log.open("log-answer") == 1
	})
}

func TestNothingIsStoredUntilBothSetsPassAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	first := p.stores(t)
	r.log.name(unlisted)
	r.log.end("log-read")
	testwait.Receive(t, "the end of the storing connections", first.Context().Done())
	testwait.Eventually(t, "the next connections to be refused", func() bool { return p.counted(hubRefusals) > 0 })
	testwait.Eventually(t, "the connections to the mailboxes to close", func() bool {
		return r.mailboxes.open("") == 0
	})
	before := r.copies(t)
	testwait.Span(t, 300*time.Millisecond, "a slice that still stores does so every 20 ms")
	if after := r.copies(t); after != before {
		t.Fatalf("%d copies were stored while the log's servers are refused", after-before)
	}
	if status, _ := p.readiness(); status == 200 {
		t.Fatal("ready while the log's servers are refused")
	}
	r.log.name(listed)
	testwait.Eventually(t, "the copying to go on once both sets pass", func() bool {
		p.clock.Advance(time.Second)
		return r.copies(t) > before
	})
}

func TestASecondProcessTakesTheSlicesWhileTheLogsServersAreAway(t *testing.T) {
	t.Parallel()
	r := newRigAging(t, 2, 2*time.Second)
	token := tokenUntil(t, start.Add(time.Hour))
	first := r.start(t, token)
	first.awaitServing(t, native.FanoutSlices)
	other := &rig{log: newSideOn(t, r.log.conn.ConnectedUrl()), mailboxes: r.mailboxes, rule: r.rule}
	second := other.start(t, token)
	first.awaitServing(t, native.FanoutSlices/2)
	second.awaitServing(t, native.FanoutSlices/2)
	r.log.leave(true)
	second.awaitServing(t, native.FanoutSlices)
	if len(first.running()) != 0 {
		t.Fatalf("the process without the log's servers still runs %d slices", len(first.running()))
	}
	lost := 0.0
	for slice := range native.FanoutSlices {
		lost += first.counted(fmt.Sprintf(`envoy_fanout_ownership_lost_total{partition="%d",reason="liveness_unproven"}`, slice))
	}
	if lost < native.FanoutSlices/2 {
		t.Errorf("%v claims counted as lost, want at least %d", lost, native.FanoutSlices/2)
	}
}

func TestAReplicaWithoutALivenessKeyIsNotReady(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	js, err := r.mailboxes.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteKeyValue(topology.FanoutLivenessBucket); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the replica to be not ready", func() bool { return !p.ready() })
}

func TestALoginWithoutAKnownEndNeverServes(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		set  func(*side)
		move time.Duration
	}{
		"no_answer":          {func(n *side) { n.login.Arm(math.MaxInt) }, 5 * time.Second},
		"no_end":             {func(n *side) { n.expires.Store(0) }, 0},
		"an_end_in_the_past": {func(n *side) { n.expires.Store(-1) }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1)
			row.set(r.log)
			p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
			noEnd := `envoy_fanout_openings_refused_total{login="fanout",reason="no_end"}`
			testwait.Until(t, "the login to be refused or to serve", func() (string, bool) {
				p.clock.Advance(row.move)
				_, body := p.readiness()
				return body, p.counted(noEnd) > 0 || p.taken() > 0
			})
			if p.taken() > 0 {
				t.Fatal("a slice runs on a login without a known end")
			}
			if p.ready() {
				t.Fatal("ready on a login without a known end")
			}
		})
	}
}

func TestALateAnswerGivesNoExtraLife(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	r.log.expires.Store(int64(100 * time.Second))
	hold := make(chan struct{})
	r.log.hold.Store(&hold)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	testwait.Eventually(t, "the question for the login's end", func() bool { return r.log.asks.Load() == 1 })
	p.clock.Advance(3 * time.Second)
	close(hold)
	p.awaitServing(t, native.FanoutSlices)
	on := p.stores(t)
	r.log.name(unlisted)
	p.at(t, 100*time.Second-time.Millisecond)
	if !on.Valid() {
		t.Fatal("the connections ended before the time that the server named")
	}
	p.at(t, 100*time.Second)
	if on.Valid() || p.ready() {
		t.Fatal("a late answer gave the login more life than the server named")
	}
}

func TestTheAnswersEndWithTheStoringConnections(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	if got := r.ask(t, native.FanoutSlices, testwait.UntilGiveUp(t)); !slices.Equal(got, everySession()) {
		t.Fatalf("the followers are %v before the end, want %v", got, everySession())
	}
	on := p.stores(t)
	r.mailboxes.name(unlisted)
	r.mailboxes.end("mailboxes-write")
	testwait.Receive(t, "the end of the storing connections", on.Context().Done())
	testwait.Eventually(t, "the next storing connections to be refused", func() bool { return p.counted(hubRefusals) > 0 })
	if got := r.ask(t, 1, 500*time.Millisecond); len(got) != 0 {
		t.Fatalf("fan-out still answers after its storing connections ended: %v", got)
	}
	testwait.Eventually(t, "the answering connection to close", func() bool { return r.log.open("log-answer") == 0 })
}

func TestTheAnsweringConnectionIsRenewedAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	r.draws <- 1
	r.draws <- 0
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	on := p.stores(t)
	p.clock.AwaitArmedAt(t, "the renewal of the answering connection", start.Add(378*time.Second))
	p.at(t, 378*time.Second)
	testwait.Eventually(t, "a second answering connection and the end of the first", func() bool {
		return len(r.log.opened()) == 4 && r.log.open("log-answer") == 1
	})
	testwait.Eventually(t, "the program to be ready", p.ready)
	if got := r.ask(t, native.FanoutSlices, testwait.UntilGiveUp(t)); !slices.Equal(got, everySession()) {
		t.Fatalf("the followers are %v after the renewal, want %v", got, everySession())
	}
	if p.stores(t) != on || !on.Valid() {
		t.Fatal("the renewal of the answering connection touched the storing ones")
	}
}

func TestARenewalMovesNoSliceAndLeavesNoGap(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	r.draws <- 0
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	first := p.stores(t)
	p.at(t, 378*time.Second)
	testwait.Eventually(t, "every slice to go on with the next connections", func() bool {
		return !slices.ContainsFunc(slices.Collect(maps.Values(p.running())), func(c *copier) bool { return c.stores() == first })
	})
	if !first.Valid() || !p.ready() {
		t.Fatal("the old connections ended before their time, or the program is not ready")
	}
	if p.taken() != native.FanoutSlices || len(p.running()) != native.FanoutSlices {
		t.Fatalf("%d takes and %d running slices, want %d of each", p.taken(), len(p.running()), native.FanoutSlices)
	}
	testwait.Eventually(t, "the answering connection of the next ones", func() bool {
		return len(r.log.opened()) == 6 && r.log.open("log-answer") == 1
	})
	p.at(t, 420*time.Second)
	if first.Valid() || !p.ready() {
		t.Fatal("the old connections outlived their end, or the program is not ready")
	}
}

func TestASilentConnectionIsEndedAndCounted(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	p := r.start(t, tokenUntil(t, start.Add(time.Hour)))
	p.awaitServing(t, native.FanoutSlices)
	on := p.stores(t)
	r.log.silence("log-answer")
	testwait.Eventually(t, "the silent connection to be counted", func() bool {
		return p.counted(`envoy_fanout_silent_connections_total{servers="log",connection="answer"}`) == 1
	})
	if !on.Valid() {
		t.Fatal("a silent answering connection ended the storing ones")
	}
}
