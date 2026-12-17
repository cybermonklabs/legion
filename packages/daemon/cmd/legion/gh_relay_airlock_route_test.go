package main

import (
	"fmt"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The relay decides once per call how acme's requests reach GitHub (D6), from two inputs the line
// names: marked, acme's hosts.yml carries the airlock's marker, and armed, the role's launch named
// the keeper's mirror. Unarmed, it goes direct at once, the marker notwithstanding. Armed, it goes
// direct-fallback at once where the keeper's latest attempt failed; where the keeper has recorded
// no attempt yet it reads the mirror every 250 ms and takes the airlock once a release appears, or
// goes direct-fallback after 10 s. A --paginate call's pages wait once between them, not each.
// Each wait runs on the relay's clock, a fake here, so a timer armed on it is a wait, and the
// time the call took is how far the test moved it.
func TestTheRelayRoutesByArmedAndTheKeepersAttempt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		armed bool
		// before is what the keeper wrote before the call, and after what it writes once the call
		// has waited keeperAt, nil for nothing.
		before, after func(*testing.T, *ghAirlockRig)
		keeperAt      time.Duration
		pages         int
		took          time.Duration
		route         string
	}{
		{name: "marked, no variable", pages: 1, took: 0, route: ghRouteDirectWord,
			before: func(t *testing.T, rig *ghAirlockRig) { ghAirlockReleaseThrough(t, rig.mirror, rig.airlock) }},
		{name: "armed, the latest attempt failed", armed: true, pages: 1, took: 0, route: ghRouteDirectFallbackWord,
			before: func(t *testing.T, rig *ghAirlockRig) { ghAirlockAttempt(t, rig.mirror, "failed") }},
		{name: "armed, no attempt yet, the attempt recorded ok after 2 s", armed: true, pages: 1, took: 2*time.Second + 250*time.Millisecond, route: ghRouteAirlockWord,
			keeperAt: 2 * time.Second, after: func(t *testing.T, rig *ghAirlockRig) { ghAirlockReleaseThrough(t, rig.mirror, rig.airlock) }},
		{name: "armed, no attempt within 10 s", armed: true, pages: 1, took: 10 * time.Second, route: ghRouteDirectFallbackWord},
		{name: "a --paginate call of three pages, no attempt yet", armed: true, pages: 3, took: 10 * time.Second, route: ghRouteDirectFallbackWord},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGhAirlockRig(t, row.armed)
			fake := clocktest.New(time.Now())
			rig.call.relays.clock = fake
			start := fake.Now()
			if row.before != nil {
				row.before(t, rig)
			}
			const pulls = "/repos/acme/widgets/pulls"
			rig.direct.relayReplies("api.github.com", "GET", pulls+"?*", ghRelayReply{Body: "[]"})
			rig.airlock.relayReplies("api.github.com", "GET", pulls+"?*", ghRelayReply{Body: "[]"})
			kept := false
			for page := 1; page <= row.pages; page++ {
				received := rig.start(t, "GET", fmt.Sprintf("https://api.github.com%s?page=%d", pulls, page), "ghs_acme_write", nil, "")
				for {
					// Either gh has its answer, or the relay waits on its clock for its next read of
					// the mirror, which only a move of the fake ends.
					step := testwait.Until(t, fmt.Sprintf("page %d's answer, or the relay waiting on its clock", page), func() (*ghRelayAnswer, bool) {
						select {
						case answer := <-received:
							return &answer, true
						default:
						}
						return nil, len(fake.Armed()) > 0
					})
					if step != nil {
						ghAirlockAnswered(t, *step, http.StatusOK, "[]")
						break
					}
					if row.after != nil && !kept && fake.Now().Sub(start) >= row.keeperAt {
						row.after(t, rig)
						kept = true
					}
					fake.Advance(250 * time.Millisecond)
				}
			}
			if took := fake.Now().Sub(start); took != row.took {
				t.Errorf("the call took %s on the relay's clock, want %s", took, row.took)
			}
			throughAirlock, direct := rig.airlock.relayTake(), rig.direct.relayTake()
			viaAirlock := row.route == ghRouteAirlockWord
			if want := map[bool]int{true: row.pages, false: 0}; len(throughAirlock) != want[viaAirlock] || len(direct) != want[!viaAirlock] {
				t.Errorf("the airlock received %d pages and the direct path %d, want every page %s", len(throughAirlock), len(direct), row.route)
			}
			line := rig.line(t)
			if line["route"] != row.route || line["marked"] != true || line["armed"] != row.armed {
				t.Errorf("the call's line = %v, want route %s, marked true and armed %t", line, row.route, row.armed)
			}
		})
	}
}

// A broker that takes the relay's connection and never answers its CONNECT is one the relay cannot
// reach: once the setup bound passed, the request goes direct as gh made it. Without the bound
// net/http waits on that CONNECT for as long as gh does.
func TestTheRelayFallsBackDirectFromAnAirlockThatNeverAnswers(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	held := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			held <- conn
		}
	}()
	t.Cleanup(func() {
		select {
		case conn := <-held:
			_ = conn.Close()
		default:
		}
	})
	rig := newGhAirlockRig(t, true)
	// Any bound ends a wait that never ends; a short one keeps the test short.
	rig.call.relays.airlockSetup = 100 * time.Millisecond
	ghAirlockRelease(t, rig.mirror, listener.Addr().String(), nil)
	rig.direct.relayReplies("api.github.com", "GET", "/repos/acme/widgets/pulls/1", ghRelayReply{Body: `{"number":1}`})

	ghAirlockAnswered(t, rig.send(t, "GET", "https://api.github.com/repos/acme/widgets/pulls/1", "ghs_acme_write", nil, ""), http.StatusOK, `{"number":1}`)
	if direct := rig.direct.relayTake(); len(direct) != 1 || direct[0].auth != "token ghs_acme_write" {
		t.Fatalf("the direct path received %+v, want gh's request with the directory's token", direct)
	}
	if line := rig.line(t); line["route"] != ghRouteDirectFallbackWord || number(line, "fallback_requests") != 1 {
		t.Errorf("the call's line = %v, want route direct-fallback and fallback_requests 1", line)
	}
}
