//go:build natslive

package catchup_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// servingObservation is longer than a replica whose hub check passes takes from its start to serve:
// one pause of the sending dialer and its first dial.
const servingObservation = sendingRetryPause + sendingRouteAllowance

func passingBut(kind string, announce func(*testnats.Proxy)) hubConnections {
	reads := all(announced(listedBuild))
	reads.sending = announced(listedBuild)
	switch kind {
	case "pinned":
		reads.pinned = announce
	case "storage":
		reads.storage = announce
	case "answering":
		reads.answering = announce
	case "sending":
		reads.sending = announce
	}
	return reads
}

func (p *replica) proxyOf(kind string) *testnats.Proxy {
	switch kind {
	case "pinned":
		return p.pinned
	case "storage":
		return p.proxy
	}
	return p.answer
}

// A replica one of whose connections to the hub reads a refused server INFO at its start, while
// every other reads a passing one, serves nothing, under a hold that names catch-up. In turn the
// refused one is its pinned, its storage and its answering connection: the run of the hub check at
// the start logs the unlisted build of that one and the listed build of the others, and refuses,
// and the replica serves nothing for longer than a passing one takes to serve; once that connection
// reaches a passing server the replica serves, with no restart. Where it is its sending connection,
// dialled through a proxy of its own, the replica's own check passes and readiness answers 200,
// while each sending dial logs the unlisted build with its refusal and is dialled again, and the
// replica takes no rate slot past a renewal's due time and a take round; once a dial reaches a
// passing server it serves.
func TestARefusedServerOnOneConnectionAloneStopsServing(t *testing.T) {
	r := newRig(t, startCallers)
	kinds := []string{"pinned", "storage", "answering"}
	for _, refused := range kinds {
		t.Run(refused, func(t *testing.T) {
			h := r.launchHub(t, heldRule(), passingBut(refused, announced(unlistedBuild)), replicaConfig{})
			check := h.startCheck(t)
			for _, kind := range kinds {
				build := listedBuild
				if kind == refused {
					build = unlistedBuild
				}
				requireRead(t, check, build, kind)
			}
			if verdict(check) == catchup.HubCheckPasses {
				t.Errorf("the hub check passed with the %s connection alone on an unlisted build, under a hold that names catch-up", refused)
			}
			holdsWithin(t, servingObservation, "the replica to serve, or the time in which one that its hub check lets serve does", func() bool {
				return catchup.ServingForTest(h.service)
			})
			if catchup.ServingForTest(h.service) {
				t.Errorf("the replica serves with its %s connection alone on an unlisted build, under a hold that names catch-up", refused)
			}
			h.requireRefuses(t, r)

			after := len(h.hubChecks(t))
			replaced(h.proxyOf(refused), announced(listedBuild))
			if v := verdict(h.afterEvent(t, r, after, refused, readOn(refused, listedBuild), nil)); v != catchup.HubCheckPasses {
				t.Errorf("the hub check after the %s connection reached a passing server refused: %q", refused, v)
			}
			h.requireServes(t, r)
		})
	}
	t.Run("sending", func(t *testing.T) {
		h := r.launchHub(t, heldRule(), passingBut("sending", announced(unlistedBuild)), replicaConfig{})
		check := h.startCheck(t)
		requireRead(t, check, listedBuild, kinds...)
		if v := verdict(check); v != catchup.HubCheckPasses {
			t.Errorf("the replica's own hub check refused with its sending connection alone on an unlisted build: %q", v)
		}
		dials := testwait.Until(t, "two sending dials to log their hub check, or the replica to serve", func() ([]map[string]any, bool) {
			dials := sendingHubChecks(t, h.logs)
			return dials, len(dials) >= 2 || catchup.ServingForTest(h.service)
		})
		if len(dials) < 2 {
			t.Fatalf("with every sending connection on an unlisted build, the replica serves after the dials %v", dials)
		}
		for _, dial := range dials {
			requireRead(t, dial, unlistedBuild, "sending")
			if verdict(dial) == catchup.HubCheckPasses {
				t.Errorf("a sending dial's hub check passed the unlisted build under a hold that names catch-up: %v", dial)
			}
		}
		for range (catchup.SlotRenewal + catchup.SlotPingEvery + catchup.SlotTakeWait) / time.Second {
			h.slotRun.Step(t, time.Second)
		}
		if sent := startWrites(h.sending.TakeSubjects(t)); len(sent) > 0 {
			t.Errorf("while each sending dial is refused, the refused connections published %v, want nothing", sent)
		}
		h.requireServesNothing(t, r, "while each sending dial is refused", http.StatusOK, servedKeySubject, native.CatchupWitnessSubject)
		if held := counter(t, h.service, catchup.SlotsHeldSeries); held != 0 {
			t.Errorf("while each sending dial is refused, the replica holds %d rate slots, want none", held)
		}

		announced(listedBuild)(h.sending)
		h.requireServes(t, r)
	})
}
