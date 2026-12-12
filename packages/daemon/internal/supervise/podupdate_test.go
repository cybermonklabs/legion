package supervise

// An update round is the daemon asking a claim's role to do the steps of its update message
// (UpdateTask) and answer ready_for_update before the process holding that claim is replaced.
// These tests pin what the
// machine does with the round's events: a round that opens once, records its terms once and asks
// nothing of the machine's own — the sweep enqueues the ask to the role's Envoy topic, and the
// outbox marks it on the claim once it reached a session (PublishUpdateAsk) — a suspended claim
// recorded in the round and not revived for it, an answer that stands through every turn after
// it while the end of a turn answers nothing, the next task held back from the moment the worker
// answers and confirmed by no turn after a daemon restart, and the round's end — which releases
// that task, relaunches nothing, retires an older daemon's ask nothing read, and tells the worker
// of a pod round nothing of the daemon's own, since the pod that round was opened over is gone
// and the launch into its replacement is what starts that worker. The round the answer names is
// here too: an answer for
// the claim's own round counts, one for any other round is refused, and a round that replaces
// another under a turn in flight — a late turn, a restart's turn, a turn the daemon sent nothing
// for — switches all the same. The stale-plugin lane is here as well: a stale claim, the
// controller's among them, and a stale registration are each relaunched at once, whatever
// contract the claim records, since that lane asks its worker nothing. The last group is the
// claim the daemon started again in another pod while its pod round ran: the launch writes which
// round the claim left, and the answer it had given by then, if any, is the one it gave in the
// round's own pod — nothing of the new process writes one. Its part in that round is frozen
// there, the ask a restart left it still holding is dropped with every mark armed for it, a
// suspension afterwards changes none of it, only the round's end clears it, and the control
// beside it is a claim still in the round's own pod, which takes its full part.
//
// Each test drives the machine through Handle, as the daemon's sweep and the API do; no action is
// called directly.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

const (
	// testRoundPod is the uid of the pod testRound is the round of, and testOtherPod the uid of
	// the pod a claim is relaunched into once that one has died. A pod round names the pod every
	// claim of it runs in, so testRound is written from testRoundPod rather than beside it.
	testRoundPod = "9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22"
	testOtherPod = "4b8e1d60-3c92-4f7a-ae15-8d0c2b5f6a34"
	// testRound is a pod round's identity, as the daemon's sweep writes it.
	testRound = PodRoundPrefix + testRoundPod
	// testReasons is what the daemon found, as Claim.UpdateReasons holds it.
	testReasons = "image"
)

// updateHarness is a machine whose daemon speaks contract. The register() walk records that same
// number as the claim's own plugin contract, so contract decides whether this claim can answer an
// update round: PodUpdateContract and above can, anything below cannot.
func updateHarness(t *testing.T, contract int) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.PluginContract = contract
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

// openUpdate is the daemon's sweep posting the round over this claim, as it does at every tick
// while the round is open.
func (h *harness) openUpdate(round, reasons string) {
	h.t.Helper()
	h.must(PodUpdateOpen{Claim: h.token, Round: round, Reasons: reasons})
}

// leftAsk is the claim as this daemon restores it from an older daemon's record when that daemon
// asked round with a task and sent it: a delivery under an id of the round's own (updateTaskID),
// UpdateTaskedAt stamped as that daemon stamped it when it queued the task (markAsked), and the
// prompt on the claim's connection, which is that daemon's send. This daemon queues no such task
// and sends none (sendPending drops it). The deploy then replaces the daemon (restart), so the
// claim comes back holding the ask pending and unconfirmed, with the question a restart arms for
// it (askFirst): a turn that starts next is the turn the older daemon's prompt started. The
// claim is in round already, ready or idle.
func (h *harness) leftAsk(round string) Delivery {
	h.t.Helper()
	return h.olderDaemonsAsk(round, true)
}

// unsentAsk is leftAsk for an ask the older daemon queued and did not send: the claim could not
// take it then, in a turn of its agent's own or suspended, so that daemon held it for the end of
// that turn or for the resume. The claim is in round already, in the state the caller left it in.
func (h *harness) unsentAsk(round string) Delivery {
	h.t.Helper()
	return h.olderDaemonsAsk(round, false)
}

// olderDaemonsAsk is leftAsk and unsentAsk, sent saying which. set, when it is given, changes the
// ask as the older daemon stored it, for a case whose ask that daemon had moved on from its send:
// a ladder step it took after a provider error.
//
// The daemon the restart builds is the daemon the test set up: a test that writes h.m.deps
// before this call (a PluginContract this daemon speaks, apart from the claim's own) gets that
// daemon back. restart builds the new machine from h.deps, so h.m.deps is copied to h.deps
// first.
func (h *harness) olderDaemonsAsk(round string, sent bool, set ...func(*Delivery)) Delivery {
	h.t.Helper()
	h.markAsked(round)
	ask := Delivery{ID: updateTaskID(round), Task: UpdateTask(round, testReasons, epoch.Add(time.Hour)),
		QueuedAt: h.clock.Now()}
	if sent {
		if err := h.conn.Prompt(h.ctx, ask.ID, ask.Task); err != nil {
			h.t.Fatalf("the older daemon's send of its ask of %s: %v", round, err)
		}
		ask.DeliveredAt, ask.MarkedBy, ask.Prompted = h.clock.Now(), ask.ID, true
	}
	for _, change := range set {
		change(&ask)
	}
	if err := h.store.PutDelivery(h.ctx, h.token, ask); err != nil {
		h.t.Fatalf("store the older daemon's ask of %s: %v", round, err)
	}
	h.deps = h.m.deps
	h.restart()
	if p := h.claim().Pending; p == nil || p.ID != ask.ID {
		h.t.Fatalf("the restored claim holds %+v, want the older daemon's ask %s", p, ask.ID)
	}
	return ask
}

// carriesAsk is whether a prompt carries ask or any other ask of an update round: an update
// round's delivery id, which ask's own id is (updateTaskID), or ask's words.
func carriesAsk(p fake.Prompt, ask Delivery) bool {
	_, asks := updateRoundOf(p.DeliveryID)
	return asks || strings.Contains(p.Message, ask.Task)
}

// asksRound is whether a delivery id is an ask of round. Each ask of a round has an id of its own
// (updateTaskID), so a test names the round the id carries rather than the whole id.
func asksRound(id, round string) bool { return updatesRound(&Delivery{ID: id}, round) }

// signalUpdate is the worker answering ready_for_update through the API, for the round its claim
// stands in — the round the task the worker read named, which is the answer every worker that
// reads its newest task gives.
func (h *harness) signalUpdate(head string) {
	h.t.Helper()
	h.signalUpdateFor(h.claim().UpdateRound, head)
}

// signalUpdateFor is that same answer naming a round of the test's choosing: the round a worker
// read before a later one replaced it, or one no claim of this daemon is in.
func (h *harness) signalUpdateFor(round, head string) {
	h.t.Helper()
	h.must(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: round, Head: head})
}

func (h *harness) wantRound(want string) Claim {
	h.t.Helper()
	c := h.claim()
	if c.UpdateRound != want {
		h.t.Fatalf("UpdateRound = %q, want %q", c.UpdateRound, want)
	}
	return c
}

// podProcess is a process of the test's claim in the pod with this uid, as the Sandbox runtime
// hands one back: the claim's locator is the one record of which pod its worker runs in, and
// PodRound of that uid is the round of that pod.
func podProcess(pod string, generation uint64) runtime.Locator {
	return runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: testToken, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{
			Namespace: "legion", Name: "legion-legion-209", PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: generation,
		},
	}
}

// inPod brings the harness's claim up to ready in the pod with this uid, so the round the test
// opens over it is its own pod's.
func (h *harness) inPod(pod string) {
	h.t.Helper()
	h.rt.ScriptSpawn(fake.SpawnResult{Locator: podProcess(pod, 1)})
	h.reach(StateReady)
}

// diesIntoPod is the claim's pod dying under it and the relaunch coming up in another: the
// runtime reports the process gone, the machine relaunches it on its recorded session, and the
// Resume answers with a process in the pod named. The machine moves its own locator, as it does
// in the cluster — nothing here writes the claim behind the machine's back — and the walk back
// to ready is the one every relaunch takes.
func (h *harness) diesIntoPod(pod string) {
	h.t.Helper()
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(pod, 1)})
	h.observe(runtime.Gone)
	h.relaunched()
	if got := h.locator().Sandbox.PodUID; got != pod {
		h.t.Fatalf("the relaunched claim runs in pod %q, want %q", got, pod)
	}
}

// A round opened over a ready claim records itself — its id, its reasons and its own clock — and
// persists, and the machine gives the worker nothing: no task is queued and no prompt is sent. The
// round's ask is the sweep's, published to the role's Envoy topic once the claim records the
// round, and the publish mark is unset until that publish reached a session (PublishUpdateAsk).
func TestPodUpdateOpensARoundAndSendsTheWorkerNothing(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)

	h.openUpdate(testRound, testReasons)

	h.wantState(StateReady)
	c := h.wantRound(testRound)
	if c.UpdateReasons != testReasons {
		t.Errorf("UpdateReasons = %q, want %q", c.UpdateReasons, testReasons)
	}
	if c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(epoch) {
		t.Errorf("UpdateOpenedAt = %v, want the round's own clock at %v", c.UpdateOpenedAt, epoch)
	}
	if c.UpdateTaskedAt != nil {
		t.Errorf("UpdateTaskedAt = %v, want nil: the sweep has published no ask yet", c.UpdateTaskedAt)
	}
	if c.Pending != nil {
		t.Errorf("pending = %+v, want no task: the round's ask is a message on the role's topic", c.Pending)
	}
	h.wantPrompts(0)
	if stored := h.store.load(h.token); stored.UpdateRound != testRound || stored.UpdateReasons != testReasons {
		t.Errorf("the round was not persisted: stored claim %+v", stored)
	}
}

// The round's terms are fixed when it opens (dispatch://INFRA-2981 R9). The sweep posts the same
// round at every tick, and the drift it reads can move while the round runs, but a later post
// writes none of it: the reasons and the clock stay the first post's, the claim is written no
// more times, and the worker is sent nothing. So the ask the sweep publishes from the claim's
// record and the record an operator reads name one thing for one round id.
func TestPodUpdateALaterOpenOfTheSameRoundKeepsTheTermsItOpenedWith(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	settled := len(h.store.history())

	h.advance(time.Minute)
	h.openUpdate(testRound, testReasons+", resources")
	h.openUpdate(testRound, testReasons)

	c := h.wantRound(testRound)
	if c.UpdateReasons != testReasons {
		t.Errorf("UpdateReasons = %q, want the %q the round opened with", c.UpdateReasons, testReasons)
	}
	if c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(epoch) {
		t.Errorf("UpdateOpenedAt = %v, want the first post's %v", c.UpdateOpenedAt, epoch)
	}
	if got := len(h.store.history()); got != settled {
		t.Errorf("two later posts of the open round wrote the claim %d times, want none", got-settled)
	}
	if stored := h.store.load(h.token); stored.UpdateReasons != testReasons {
		t.Errorf("stored reasons = %q, want the %q the round opened with", stored.UpdateReasons, testReasons)
	}
	h.wantPrompts(0)
}

// The one exception to the fixed terms: the daemon's first reading since its boot of a round an
// older daemon opened, which goes on over drift that breaks the pod, writes that round's reasons
// again (PodUpdateOpen.Restate, dispatch://INFRA-4754 R1), so they carry the marker of a drift that
// breaks. Only the reasons move: the round, its clock and its ask's mark stay, the claim is written
// once, and the worker is sent nothing. A restate of a round the claim is not in opens nothing.
func TestPodUpdateARestateWritesTheOpenRoundsReasonsAgain(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	settled := len(h.store.history())
	marked := runtime.BreakingDrift + testReasons

	h.advance(time.Minute)
	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: marked, Restate: true})
	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: marked, Restate: true})

	c := h.wantRound(testRound)
	if c.UpdateReasons != marked {
		t.Errorf("UpdateReasons = %q, want them written again as %q", c.UpdateReasons, marked)
	}
	if c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(epoch) {
		t.Errorf("UpdateOpenedAt = %v, want the first post's %v: a restate keeps the round's clock", c.UpdateOpenedAt, epoch)
	}
	if got := len(h.store.history()); got != settled+1 {
		t.Errorf("two restates of the open round wrote the claim %d times, want once", got-settled)
	}
	if stored := h.store.load(h.token); stored.UpdateReasons != marked {
		t.Errorf("stored reasons = %q, want %q", stored.UpdateReasons, marked)
	}
	h.wantPrompts(0)

	h.must(PodUpdateOpen{Claim: h.token, Round: "pod:another", Reasons: marked, Restate: true})
	if c := h.wantRound(testRound); c.UpdateReasons != marked {
		t.Errorf("a restate of another round moved this claim to round %q for %q, want it left in %q", c.UpdateRound, c.UpdateReasons, testRound)
	}
}

// A round records the repository its pod was built from beside its reasons, as its first post
// carries it, and keeps it as it keeps them: a later post of the same round that carries another
// repository, or none, writes nothing. A round that replaces it records only its own, here none,
// and the end of a round clears it in the claim and in the store. So no round of the claim reads
// a repository that it was not opened with.
func TestPodUpdateKeepsTheRepositoryItsRoundOpenedWithUntilTheRoundEnds(t *testing.T) {
	const second = "pod:1f0b4c8d-7e21-4a55-8c3b-9d2e6f0a4b13"
	const third = "pod:6a2d9e14-0b57-4c83-b1f6-3e8a5c7d2f90"
	built := ghrepo.MustParse("acme/widgets")
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)

	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: testReasons, Repository: built})
	settled := len(h.store.history())
	h.must(PodUpdateOpen{Claim: h.token, Round: testRound, Reasons: testReasons, Repository: ghrepo.MustParse("zeta/tools")})
	h.openUpdate(testRound, testReasons)

	if c := h.wantRound(testRound); c.UpdateRepository != built {
		t.Errorf("UpdateRepository = %q, want %q, the repository the round opened with", c.UpdateRepository, built)
	}
	if stored := h.store.load(h.token); stored.UpdateRepository != built {
		t.Errorf("stored repository = %q, want %q", stored.UpdateRepository, built)
	}
	if got := len(h.store.history()); got != settled {
		t.Errorf("two later posts of the open round wrote the claim %d times, want none", got-settled)
	}

	h.openUpdate(second, testReasons)
	if c := h.wantRound(second); !c.UpdateRepository.IsZero() {
		t.Errorf("the round that replaced it records the repository %q, want none: its post carried none", c.UpdateRepository)
	}

	h.must(PodUpdateOpen{Claim: h.token, Round: third, Reasons: testReasons, Repository: built})
	h.must(PodUpdateEnded{Claim: h.token, Round: third})
	if c := h.wantRound(""); !c.UpdateRepository.IsZero() {
		t.Errorf("the claim after the round's end records the repository %q, want none", c.UpdateRepository)
	}
	if stored := h.store.load(h.token); !stored.UpdateRepository.IsZero() {
		t.Errorf("the stored claim after the round's end records the repository %q, want none", stored.UpdateRepository)
	}
}

// A claim working a phase task keeps it: the round records itself, and the task in the worker's
// hands is neither displaced nor joined by a second one.
func TestPodUpdateLeavesTheTaskAWorkingClaimHolds(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	own := h.wantPrompts(1)[0]

	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnEnd{Claim: h.token})
	h.openUpdate(testRound, testReasons)

	h.wantRound(testRound)
	h.wantPrompts(1)
	if p := h.claim().Pending; p != nil && p.ID != own.DeliveryID {
		t.Fatalf("pending = %+v, want nothing but the worker's own task %q", p, own.DeliveryID)
	}
}

// A suspended claim is recorded in the round and is not revived for it, whoever suspended it: the
// ask is a message on the role's topic, a topic no live session holds is asked nothing, and the
// round ends at its bound whether or not the role answers (dispatch://INFRA-2981 R1).
func TestPodUpdateRecordsTheRoundOnASuspendedClaimAndRevivesNothing(t *testing.T) {
	for _, by := range []SuspendSource{SuspendedByDaemon, SuspendedByOperator} {
		t.Run(string(by), func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			h.must(RequestSuspend{Claim: h.token, By: by})
			h.wantState(StateSuspended)
			sent := len(h.prompts())

			h.openUpdate(testRound, testReasons)

			h.wantState(StateSuspended)
			h.wantCalls("Resume", 0)
			h.wantPrompts(sent)
			if c := h.wantRound(testRound); c.Pending != nil || c.UpdateTaskedAt != nil {
				t.Errorf("the suspended claim = %+v, want the round recorded and no task queued for it", c)
			}
		})
	}
}

// askPublisher is the outbox's publish of one ask as PublishUpdateAsk calls it: it answers
// delivered, or an error, and counts its calls.
type askPublisher struct {
	delivered bool
	err       error
	calls     int
}

func (p *askPublisher) publish(context.Context) (bool, error) {
	p.calls++
	return p.delivered, p.err
}

// markAsked is the outbox's ask of round reaching the claim's session, which marks the claim
// asked (PublishUpdateAsk with a publish a session took).
func (h *harness) markAsked(round string) {
	h.t.Helper()
	reached := &askPublisher{delivered: true}
	if outcome, err := h.m.PublishUpdateAsk(h.ctx, round, reached.publish); err != nil || outcome != UpdateAskDelivered {
		h.t.Fatalf("the ask of %s reaching the claim's session = %v, %v; want it delivered and marked", round, outcome, err)
	}
}

// A claim is asked its round once an ask reached a session (dispatch://INFRA-4109 R4,
// dispatch://INFRA-4131 R4), and the mark is written where the publish is (PublishUpdateAsk).
// An ask that reached a session marks the claim at the clock, durably, and the next ask of the
// round publishes nothing; an ask no session took marks nothing and the next ask publishes again;
// a round the claim is not in is published nothing; a publish that fails marks nothing; and a
// mark the store does not take stays in memory, owed, so the next ask writes it and publishes
// nothing, and answers an error until the write lands.
func TestPodUpdatePublishUpdateAskMarksOnlyAnAskThatReachedASession(t *testing.T) {
	t.Run("a delivered ask marks the claim once, and a later ask of the round publishes nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		h.advance(time.Minute)
		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskDelivered {
			t.Fatalf("the ask = %v, %v; want it delivered", outcome, err)
		}
		at := h.clock.Now()
		if c := h.claim(); c.UpdateTaskedAt == nil || !c.UpdateTaskedAt.Equal(at) {
			t.Fatalf("UpdateTaskedAt = %v, want the delivery's clock at %v", c.UpdateTaskedAt, at)
		}
		if stored := h.store.load(h.token); stored.UpdateTaskedAt == nil || !stored.UpdateTaskedAt.Equal(at) {
			t.Fatalf("stored UpdateTaskedAt = %v, want the mark at %v: the sweep reads the claims the store holds", stored.UpdateTaskedAt, at)
		}

		h.advance(time.Minute)
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskAlreadyDelivered {
			t.Fatalf("a second ask of the round = %v, %v; want it refused as already delivered", outcome, err)
		}
		if reached.calls != 1 {
			t.Fatalf("the ask was published %d times, want once", reached.calls)
		}
		if c := h.claim(); !c.UpdateTaskedAt.Equal(at) {
			t.Errorf("UpdateTaskedAt = %v after the second ask, want the first delivery's %v", c.UpdateTaskedAt, at)
		}
		h.wantPrompts(0)
	})

	t.Run("an ask no session took marks nothing, and the next ask publishes again", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		unheld := &askPublisher{}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, unheld.publish); err != nil || outcome != UpdateAskUndelivered {
			t.Fatalf("the ask no session took = %v, %v; want it undelivered", outcome, err)
		}
		if c, stored := h.claim(), h.store.load(h.token); c.UpdateTaskedAt != nil || stored.UpdateTaskedAt != nil {
			t.Fatalf("UpdateTaskedAt = %v, stored %v; want no mark: the ask reached nobody", c.UpdateTaskedAt, stored.UpdateTaskedAt)
		}
		h.markAsked(testRound)
	})

	t.Run("a round the claim is not in is published nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, PodRound(testOtherPod), reached.publish); err != nil || outcome != UpdateAskOutOfRound {
			t.Fatalf("the ask of another round = %v, %v; want it refused as out of the claim's round", outcome, err)
		}
		if reached.calls != 0 || h.claim().UpdateTaskedAt != nil {
			t.Fatalf("the ask of another round published %d times and marked %v, want neither", reached.calls, h.claim().UpdateTaskedAt)
		}
	})

	t.Run("a claim that has answered its round is published nothing and marked nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		h.signalUpdate("c0ffee")
		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskAnswered {
			t.Fatalf("the ask to a claim that answered = %v, %v; want UpdateAskAnswered", outcome, err)
		}
		if c, stored := h.claim(), h.store.load(h.token); reached.calls != 0 || c.UpdateTaskedAt != nil || stored.UpdateTaskedAt != nil {
			t.Fatalf("the ask to a claim that answered published %d times and marked %v, stored %v; want neither", reached.calls, c.UpdateTaskedAt, stored.UpdateTaskedAt)
		}
	})

	t.Run("a publish that fails marks nothing and answers the publisher's error", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		failing := &askPublisher{err: errBoom}
		if _, err := h.m.PublishUpdateAsk(h.ctx, testRound, failing.publish); !errors.Is(err, errBoom) {
			t.Fatalf("the failed publish = %v, want the publisher's error", err)
		}
		if c := h.claim(); c.UpdateTaskedAt != nil {
			t.Fatalf("UpdateTaskedAt = %v after a failed publish, want no mark", c.UpdateTaskedAt)
		}
	})

	t.Run("a mark the store does not take is written by the next ask, which publishes nothing", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateReady)
		h.openUpdate(testRound, testReasons)
		reached := &askPublisher{delivered: true}
		h.store.fail("PutClaim", errBoom)
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); !errors.Is(err, errBoom) || outcome != UpdateAskDelivered {
			t.Fatalf("the delivered ask over a failing write = %v, %v; want it delivered, with the store's error", outcome, err)
		}
		if c, stored := h.claim(), h.store.load(h.token); c.UpdateTaskedAt == nil || stored.UpdateTaskedAt != nil {
			t.Fatalf("UpdateTaskedAt = %v, stored %v; want the mark in memory and the write owed", c.UpdateTaskedAt, stored.UpdateTaskedAt)
		}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err == nil || outcome != UpdateAskAlreadyDelivered {
			t.Fatalf("the next ask while the write stays owed = %v, %v; want it refused as already delivered, with an error that keeps the row", outcome, err)
		}

		h.store.fail("PutClaim", nil)
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskAlreadyDelivered {
			t.Fatalf("the next ask once the store answers = %v, %v; want it refused as already delivered", outcome, err)
		}
		if stored := h.store.load(h.token); stored.UpdateTaskedAt == nil {
			t.Fatalf("stored UpdateTaskedAt = nil, want the owed mark written")
		}
		if reached.calls != 1 {
			t.Fatalf("the ask was published %d times, want once: the owed mark is no reason to publish again", reached.calls)
		}
	})
}

// The lock is taken without waiting: whatever holds it — a decision in flight, or a section that
// is no decision, so that Deciding reads nothing — the ask answers ErrMachineBusy at once, having
// published nothing and marked nothing, and the next ask once the lock is free is the first
// publish. The outbox runs this on its role-message lane, one row at a time, and a lock taken with
// waiting would hold that lane behind a relaunch for minutes (dispatch://INFRA-4109 R4).
//
// The negative control is a lock taken with waiting: the ask below does not return while the
// test holds the lock.
func TestPodUpdatePublishUpdateAskWaitsForNoLock(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	reached := &askPublisher{delivered: true}

	h.m.mu.Lock()
	if h.m.Deciding() != nil {
		h.m.mu.Unlock()
		t.Fatal("the machine decides something; want the lock held by no decision")
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish)
		done <- err
	}()
	select {
	case err := <-done:
		h.m.mu.Unlock()
		if !errors.Is(err, ErrMachineBusy) {
			t.Fatalf("the ask over a held lock = %v, want ErrMachineBusy", err)
		}
	case <-time.After(10 * time.Second):
		h.m.mu.Unlock()
		<-done
		t.Fatal("the ask over a held lock did not return: it waited for the lock")
	}
	if reached.calls != 0 || h.claim().UpdateTaskedAt != nil {
		t.Fatalf("the ask over a held lock published %d times and marked %v, want neither", reached.calls, h.claim().UpdateTaskedAt)
	}

	h.markAsked(testRound)
}

// An ask of the round to a claim the daemon suspended publishes nothing and marks nothing
// (dispatch://INFRA-4109 R1): the outbox's row ends at UpdateAskSuspended before the publish.
// Such a claim runs no process and no turn in the pod, so the ask would reach no session. A
// publish to a role with no holder is not free either: the Envoy listener raises a role wake for
// it, and that wake would bring back a pod the daemon released. Every source but the operator's
// is such a suspension: the daemon's, a root's exit, an idle release, the work hold's stop, and
// one older than its source. A root's exit and a source-less suspension reach no claim through
// RequestSuspend, so the store holds them and a restart restores them, as a boot does.
//
// The control is the operator's suspension, which the round still asks (dispatch://INFRA-2981
// R5): its ask is published as before, and the claim is marked asked.
func TestPublishUpdateAskPublishesNothingToAClaimTheDaemonSuspended(t *testing.T) {
	suspend := func(h *harness, by SuspendSource) {
		h.t.Helper()
		switch by {
		case SuspendedByOperator, SuspendedByDaemon, SuspendedByReleased:
			h.must(RequestSuspend{Claim: h.token, By: by})
		case SuspendedByHold:
			h.must(directHoldStop(h))
		default:
			h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon})
			c := h.claim()
			c.SuspendedBy = by
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				h.t.Fatal(err)
			}
			h.restart()
		}
		if c := h.claim(); c.State != StateSuspended || c.SuspendedBy != by {
			h.t.Fatalf("the claim is %s, suspended by %q, want it suspended by %q", c.State, c.SuspendedBy, by)
		}
	}
	for _, by := range []SuspendSource{SuspendedByDaemon, SuspendedByExit, SuspendedByReleased, SuspendedByHold, SuspendedByUnknown} {
		t.Run(string(by), func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			suspend(h, by)
			h.openUpdate(testRound, testReasons)
			h.wantRound(testRound)

			reached := &askPublisher{delivered: true}
			if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskSuspended {
				t.Fatalf("the ask to a claim suspended by %s = %v, %v; want UpdateAskSuspended", by, outcome, err)
			}
			if reached.calls != 0 {
				t.Fatalf("the ask to a claim suspended by %s was published %d times, want none", by, reached.calls)
			}
			if c, stored := h.claim(), h.store.load(h.token); c.UpdateTaskedAt != nil || stored.UpdateTaskedAt != nil {
				t.Fatalf("UpdateTaskedAt = %v, stored %v; want no mark: no ask reached the claim", c.UpdateTaskedAt, stored.UpdateTaskedAt)
			}
			h.wantState(StateSuspended)
		})
	}

	t.Run(string(SuspendedByOperator), func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateIdle)
		suspend(h, SuspendedByOperator)
		h.openUpdate(testRound, testReasons)
		h.wantRound(testRound)

		reached := &askPublisher{delivered: true}
		if outcome, err := h.m.PublishUpdateAsk(h.ctx, testRound, reached.publish); err != nil || outcome != UpdateAskDelivered {
			t.Fatalf("the ask to a claim the operator suspended = %v, %v; want it delivered", outcome, err)
		}
		if reached.calls != 1 {
			t.Fatalf("the ask to a claim the operator suspended was published %d times, want once", reached.calls)
		}
		if stored := h.store.load(h.token); stored.UpdateTaskedAt == nil {
			t.Fatal("stored UpdateTaskedAt = nil, want the ask marked")
		}
	})
}

// An ask an older daemon queued as a task for the round the claim is still in is dropped and
// never sent (dispatch://INFRA-2981 R1: no update task is sent for a round). That daemon queued
// it while the claim was in a turn, so the end of that turn was where that daemon sent it, and
// this daemon restores the claim holding it. Its text can tell the worker that the end of the
// turn answers the round, and the end of a turn is no answer, whatever contract the claim's
// plugin declared (R9): only the worker's ready_for_update call answers a round. This daemon
// never sends that text, and the role gets the round's Envoy ask. With no answer standing, the
// round holds nothing back, so the next task goes at once.
//
// The negative control is sendPending's drop narrowed to the rule before this one, an ask of a
// round the claim is not in now or has left (`asks && (round != m.claim.UpdateRound ||
// m.claim.LeftPodRound(round))`): the end of the turn then sends the ask, and a prompt carries it.
func TestPodUpdateTheEndOfTheTurnOfAnOlderDaemonsAskIsNoAnswer(t *testing.T) {
	const next = "review the pull request"
	for _, contract := range []int{PodUpdateContract - 1, PodUpdateContract} {
		t.Run("at contract "+strconv.Itoa(contract), func(t *testing.T) {
			h := updateHarness(t, contract)
			h.reach(StateReady)
			h.m.deps.PluginContract = PodUpdateContract
			h.openUpdate(testRound, testReasons)
			// A turn of the agent's own runs when the older daemon queues its ask, and the deploy
			// replaces that daemon before the turn ends.
			h.must(StreamTurnStart{Claim: h.token})
			ask := h.unsentAsk(testRound)
			// The daemon that restores the claim speaks this release's contract, and the claim
			// keeps the contract its plugin registered on: the contract this subtest names.
			if daemon, plugin := h.m.deps.PluginContract, h.claim().PluginContract; daemon != PodUpdateContract || plugin != contract {
				t.Fatalf("the daemon speaks contract %d and the claim's plugin %d, want %d and %d",
					daemon, plugin, PodUpdateContract, contract)
			}
			h.wantState(StateWorking)
			h.wantPrompts(0)

			h.must(StreamTurnEnd{Claim: h.token})

			for _, p := range h.prompts() {
				if carriesAsk(p, ask) {
					t.Fatalf("prompt %+v carries the older daemon's ask %s, want it dropped and never sent", p, ask.ID)
				}
			}
			c := h.wantRound(testRound)
			if c.Pending != nil {
				t.Fatalf("pending = %+v, want the older daemon's ask dropped at the end of the turn", c.Pending)
			}
			if d, held := h.store.delivery(h.token); held {
				t.Errorf("the store still holds %+v, want the older daemon's ask deleted", d)
			}
			if c.UpdateSignalledAt != nil {
				t.Fatalf("UpdateSignalledAt = %v after the turn ended with no call, want nil: the end of a turn is no answer", c.UpdateSignalledAt)
			}
			if stored := h.store.load(h.token); stored.UpdateSignalledAt != nil {
				t.Errorf("stored claim = %+v, want no answer written for the end of a turn", stored)
			}

			// No answer stands, so the round holds nothing back: the next task goes at once.
			h.must(RequestDeliver{Claim: h.token, Task: next})
			if sent := h.wantPrompts(1)[0]; sent.Message != next {
				t.Errorf("the prompt after the turn = %q, want the next task", sent.Message)
			}
		})
	}
}

// An operator suspended a claim of an open pod round under an older daemon, and that daemon queued
// its ask of the round as a task that waits for the operator's resume. This daemon restores the
// claim suspended and holding that task. While the suspension stands nothing is sent: the sweep's
// posts of the round revive nothing and hand the task to nobody. The resume relaunches the claim,
// and at ready the older daemon's task is dropped and never sent, though it names the round the
// claim is still in (dispatch://INFRA-2981 R1). The role gets the round's Envoy ask instead, which
// the sweep publishes and this machine does not. The one prompt the resume sends is the daemon's
// own delivery of what the operator's suspension ended (dispatch://INFRA-3276 R3): the drop leaves
// the claim holding nothing while that record tells (relaunchAfterDrop).
//
// The negative control is sendPending's drop narrowed to the rule before this one, an ask of a
// round the claim is not in now or has left (`asks && (round != m.claim.UpdateRound ||
// m.claim.LeftPodRound(round))`): the resume then sends the ask, and a prompt carries it.
func TestPodUpdateAnOperatorsSuspendedClaimDropsTheOlderDaemonsAskAtItsResume(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	sent := len(h.prompts())
	h.openUpdate(testRound, testReasons)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateSuspended)
	ask := h.unsentAsk(testRound)
	if c := h.claim(); c.State != StateSuspended || c.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the restored claim is %s, suspended by %q, want it suspended by the operator", c.State, c.SuspendedBy)
	}

	h.openUpdate(testRound, testReasons)
	h.wantState(StateSuspended)
	h.wantCalls("Resume", 0)
	h.wantPrompts(sent)
	if p := h.claim().Pending; p == nil || p.ID != ask.ID {
		t.Fatalf("pending = %+v while the operator's suspension stands, want the older daemon's ask %s held unsent", p, ask.ID)
	}

	h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()

	prompts := h.wantPrompts(sent + 1)
	for _, p := range prompts {
		if carriesAsk(p, ask) {
			t.Fatalf("prompt %+v carries the older daemon's ask %s, want it dropped at the resume and never sent", p, ask.ID)
		}
	}
	if told := prompts[sent]; !relaunchTask(told.DeliveryID) {
		t.Fatalf("the prompt at the resume is %+v, want the daemon's own delivery of what the suspension ended", told)
	}
	c := h.wantRound(testRound)
	if HoldsTask(c.Pending) {
		t.Fatalf("pending = %+v after the resume, want the older daemon's ask dropped", c.Pending)
	}
	if d, held := h.store.delivery(h.token); held && HoldsTask(&d) {
		t.Errorf("the store still holds %+v, want the older daemon's ask deleted", d)
	}
}

// Once the worker has answered, the next task is held rather than sent: it would be lost with the
// process (answeredOpenRound, dispatch://INFRA-2981 R5). The round's end releases it.
func TestPodUpdateHoldsTheNextTaskUntilTheRoundEnds(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")

	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})

	h.wantPrompts(0)
	h.wantState(StateReady)
	if got := h.pending().Task; got != "review the pull request" {
		t.Fatalf("pending task = %q, want the held next task", got)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	released := h.wantPrompts(1)[0]
	if released.Message != "review the pull request" {
		t.Errorf("the task after the round = %q, want the held one", released.Message)
	}
	c := h.wantRound("")
	if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil ||
		c.UpdateSignalledAt != nil || c.UpdateHead != "" || c.UpdateToldAt != nil {
		t.Errorf("claim after the round ended = %+v, want every update field cleared", c)
	}
	h.wantCalls("Resume", 0)
}

// A round that replaces one the worker answered lifts the hold that answer put on the claim's next
// task (answeredOpenRound), and the switch sends that task: the claim is ready, nothing else holds
// the task back, and nothing else would send it before the claim's next observation. The new
// round's ask is the sweep's, on the role's topic, so the task is the one prompt.
func TestPodUpdateANewRoundSendsTheTaskTheAnsweredRoundHeld(t *testing.T) {
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.wantPrompts(0) // held: this worker has answered and waits to be replaced

	h.openUpdate(PodRound(testOtherPod), testReasons)

	c := h.wantRound(PodRound(testOtherPod))
	if c.UpdateSignalledAt != nil {
		t.Fatalf("UpdateSignalledAt = %v in the new round, want the old round's answer gone with it", c.UpdateSignalledAt)
	}
	if sent := h.wantPrompts(1)[0]; sent.Message != task {
		t.Errorf("the prompt after the switch = %q, want the task the old round's answer held, %q", sent.Message, task)
	}
}

// A task the open round holds is no turn's task, after a daemon restart too. The restored machine
// marks a pending, unconfirmed task askFirst — an earlier daemon may already have sent it, so the
// agent is asked before it is sent again — and the first turn of any kind is then taken as that
// task's turn: confirmed, its run served, and retired by that turn's end. Nobody ever sent a task
// the round holds, so the mark would destroy it and the worker would never read it at all.
//
// The notice's turn leaves the worker's answer standing (dispatch://INFRA-2981 R9), so the round
// still holds the task through that turn and after its end, and the round's end sends it. What
// this pins is that the task is still there to be given, once.
func TestPodUpdateARestartLeavesTheHeldTaskToNoTurnButItsOwn(t *testing.T) {
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: h.token, Task: task, Generation: 7})
	h.wantPrompts(0) // held: this worker has answered and waits to be replaced

	h.restart()

	// An Envoy notice reaches the worker: a turn the daemon sent nothing for, whose start names no
	// delivery, as no agent_start of a live turn does.
	h.must(StreamTurnStart{Claim: h.token})

	p := h.claim().Pending
	if p == nil || p.Task != task {
		t.Fatalf("pending during the notice's turn = %+v, want the held task %q", p, task)
	}
	if !p.ConfirmedAt.IsZero() {
		t.Fatalf("the notice's turn was taken as the held task's: %+v; no daemon ever sent that task", p)
	}
	// The answer stands through the notice's turn, so the round still holds the task
	// (openRoundHoldsTask): it is work the worker has not been handed, and it answers for nothing
	// that turn does.
	if c := h.claim(); c.UpdateSignalledAt == nil || !c.openRoundHoldsTask() {
		t.Fatalf("during the notice's turn the claim = %+v, want its answer standing and the task held", c)
	}
	if run := h.claim().ServingRun(); run != 0 {
		t.Fatalf("during the notice's turn the claim serves run %d, want none: the round holds the task that carries run 7", run)
	}

	h.must(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(0)

	p = h.claim().Pending
	if p == nil || p.Task != task {
		t.Fatalf("pending after the notice's turn = %+v, want the held task %q, which that turn never had", p, task)
	}
	if !p.ConfirmedAt.IsZero() {
		t.Fatalf("the held task is confirmed after a turn that was not its own: %+v", p)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")
	sent := h.prompts()
	if len(sent) != 1 || sent[0].Message != task {
		t.Fatalf("prompts = %+v, want the held task, once", sent)
	}
}

// The ask says when the pod goes and what that costs. It keeps the round's id, the drift and the
// push instruction, names the moment the round ends in RFC 3339 UTC, says that every answer
// brings that moment forward only while no role is in a turn and no role reports background work,
// and that no answer delays it, and names what goes with the pod then, each subagent, each
// background job and each named service that still runs included. It names the five steps in
// their order (dispatch://INFRA-4203 R2): push every commit to keep, let each subagent and each
// background job finish or stop it and push what it made, put code and scripts on the issue's
// branch and logs and evidence files in the storage the deployment names, linked from Dispatch,
// answer, and end the turn. It says the four things beside the steps: the round does
// not end early while a role reports background work, a service started with a name is in no
// report and goes with the pod, a pod the daemon replaces goes whatever runs in it, and work that
// finishes after the answer is pushed and answered again with the same round. It says that only
// the role's own push keeps its work, and that work not pushed before the pod goes is lost; it
// names no rescue branch. It says that the daemon reads the workspace before it replaces the pod,
// and that a read that finds work origin does not hold, or that fails, ends the round with no
// replacement and keeps the pod (R7 of #5285), also where the pod's disk is a volume
// that the issue's next pod mounts, so it no longer says that the pod and its disk go when the
// round ends whatever runs, and names no exception for such a volume. A role whose tool has no ready_for_update is
// told to do the first three steps, because the round ends at that moment whatever it does: the
// end of its turn is no answer. It does not say that the round ends early once no role is in a
// turn, or that only the background jobs of the turn in progress go with the pod.
func TestUpdateTaskNamesTheMomentThePodGoesAndWhatGoesWithIt(t *testing.T) {
	endsAt := time.Date(2026, 11, 13, 14, 30, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	text := UpdateTask(testRound, `image "sha256:1"`, endsAt)
	for _, want := range []string{
		"The round is " + testRound + ".",
		`The reasons are: image "sha256:1".`,
		"Push every commit that you want to keep to this issue's branch.",
		`Call the ` + "`legion`" + ` tool with op: "ready_for_update" and round: "` + testRound + `".`,
		"The round ends at 2026-11-13T12:30:00Z (UTC).",
		"If every role answers, the round can end before that moment.",
		"It then ends once each role's last report names no subagent and no background job that runs, and no role is in a turn.",
		"Your plugin sends that report at the end of each turn.",
		"If a role does not answer, the round still ends at 2026-11-13T12:30:00Z.",
		"A turn in progress does not delay that moment.",
		"A subagent or a background job that runs does not delay it either: when the daemon replaces the pod, the pod goes, whatever runs in it.",
		"When the round ends, the daemon reads the workspace on the pod's disk before it replaces the pod.",
		"If the read finds work that no branch or tag on origin holds, or the read fails, the daemon does not replace the pod: the round ends with no replacement, the pod and its disk stay, and every role keeps working in the pod on its old image and settings.",
		"This is also true when the pod's disk is a volume that the next pod of this issue mounts.",
		"If the read finds no such work, the daemon replaces the pod. It deletes the pod and the disk, unless the disk is a volume that the next pod of this issue mounts.",
		"These things go with the pod when the daemon replaces it:",
		"If a subagent or a background job finishes after you answer, commit and push what it made. Then call `ready_for_update` again with round: \"" + testRound + "\" before you end that turn.",
		"A service that you started with a name is not in the report. It does not delay the round, and it goes with the pod.",
		`If your ` + "`legion`" + ` tool has no "ready_for_update" operation, do steps 1, 2 and 3 now. Then end your turn.`,
		"The round ends at 2026-11-13T12:30:00Z whatever you do.",
		"- The turn that is in progress.",
		"- Each subagent, each background job and each named service that still runs.",
		"- Each commit and each file that you did not push.",
		"- The pod's test database.",
		"- The pod's caches.",
		"Only your own push keeps your work. Work that you do not push before the pod goes is lost.",
		"The daemon holds your next task until your process runs again, or until the round ends with no replacement.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the ask does not say %q:\n%s", want, text)
		}
	}
	// The five steps, each a line of its own, in this order: the push comes before the background
	// work, so a job that outlives the bound never keeps a role from pushing its own commits, and
	// the answer comes after that work.
	last := -1
	for _, step := range []string{
		"Do these five steps, in this order:\n",
		"\n1. Push every commit that you want to keep to this issue's branch.\n",
		"\n2. Let each subagent and each background job that you started finish. Stop one that cannot finish before 2026-11-13T12:30:00Z. Then commit and push what it made.\n",
		"\n3. Put code and scripts on this issue's branch. Put logs and evidence files in the storage that the deployment names, and link them from Dispatch.\n",
		"\n4. Call the `legion` tool with op: \"ready_for_update\" and round: \"" + testRound + "\".\n",
		"\n5. End your turn.\n",
	} {
		at := strings.Index(text, step)
		switch {
		case at < 0:
			t.Errorf("the ask does not give the step %q:\n%s", step, text)
		case at < last:
			t.Errorf("the ask gives the step %q before the step that comes ahead of it:\n%s", step, text)
		default:
			last = at
		}
	}
	for _, gone := range []string{
		"reads the end of this turn as your answer", "WAITING", "Each commit that the workspace holds and the remote does not have.",
		"Each file that .gitignore ignores.", "push check", "rescue",
		"- The background jobs of that turn.", "The round then ends when no role is in a turn.",
		"When the round ends, the daemon deletes the pod and the disk.", "when the round ends, the pod goes, whatever runs in it",
		"There is one exception.",
	} {
		if strings.Contains(text, gone) {
			t.Errorf("the ask still says %q, which this round does not do:\n%s", gone, text)
		}
	}
}

// The ask of a round over a drift that breaks the pod (runtime.BreakingDrift at the start of the
// round's reasons, R7 of #5285, spec v23) does not promise that a read which finds
// work keeps the pod: no role can keep working in that pod, so the daemon replaces it whatever the
// read finds, and tells the issue's architect what the read found. Only a volume that the next pod
// mounts keeps the work on the disk. GPT-6.1 Sol's non-blocking point on #5285 at 0259f8af.
func TestUpdateTaskOfARoundThatBreaksThePodPromisesNoKeep(t *testing.T) {
	endsAt := time.Date(2026, 11, 13, 14, 30, 0, 0, time.UTC)
	text := UpdateTask(testRound, runtime.BreakingDrift+"account default, now legion-worker", endsAt)
	for _, want := range []string{
		"The round is " + testRound + ".",
		"This round is over a change that stops each role from working in this pod. So when the round ends, the daemon replaces the pod whatever the workspace holds.",
		"Before it replaces the pod, the daemon reads the workspace on the pod's disk. If the read finds work that no branch or tag on origin holds, or the read fails, the daemon tells the issue's architect what the read found.",
		"The daemon deletes the pod and the disk, unless the disk is a volume that the next pod of this issue mounts.",
		"Only your own push keeps your work. Work that you do not push before the pod goes is lost.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the ask of a round that breaks the pod does not say %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{"the daemon does not replace the pod", "the pod and its disk stay", "or until the round ends with no replacement"} {
		if strings.Contains(text, gone) {
			t.Errorf("the ask of a round that breaks the pod says %q, which such a round never does:\n%s", gone, text)
		}
	}
}

// A stale plugin is relaunched at once, whatever contract the claim records: the lane asks its
// worker nothing, so a plugin that holds the ready_for_update op is relaunched exactly as one
// that does not. No round is opened and no task is sent. The relaunch keeps the pod and the
// disk, so what it costs is the turn alone.
func TestPodUpdateRelaunchesAStalePluginAtOnce(t *testing.T) {
	for _, contract := range []int{PodUpdateContract - 1, PodUpdateContract} {
		t.Run("at contract "+strconv.Itoa(contract), func(t *testing.T) {
			h := updateHarness(t, contract)
			h.reach(StateReady)
			h.m.deps.PluginContract = PodUpdateContract + 1

			h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

			h.wantState(StateLaunching)
			h.wantCalls("Resume", 1)
			h.wantPrompts(0)
			c := h.wantRound("")
			if c.PluginRelaunchFor != PodUpdateContract+1 {
				t.Errorf("PluginRelaunchFor = %d, want %d", c.PluginRelaunchFor, PodUpdateContract+1)
			}
		})
	}
}

// A stale registration keeps today's immediate relaunch whatever the claim's contract: the agent
// that registered is refused and its process ends on that refusal, so a round there would wait for
// a signal no running turn could send.
func TestPodUpdateRelaunchesAStaleRegistrationAtOnce(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.m.deps.PluginContract = PodUpdateContract + 1
	h.m.deps.PluginRelaunchable = true

	err := h.handle(RequestRegister{
		Claim:          h.token,
		Generation:     h.generation(),
		Session:        session,
		SessionFile:    sessionFile,
		CapabilityHash: []byte("capability"),
		PluginContract: PodUpdateContract,
	})

	if err == nil {
		t.Fatal("the stale registration was accepted, want the refusal that names both contracts")
	}
	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.wantPrompts(0)
	c := h.wantRound("")
	if c.PluginRelaunchFor != PodUpdateContract+1 {
		t.Errorf("PluginRelaunchFor = %d, want %d", c.PluginRelaunchFor, PodUpdateContract+1)
	}
}

// A round opened over a claim with no registered agent records itself and sends nothing, as it
// sends nothing to any claim: the round's ask is the sweep's, on the role's own topic.
func TestPodUpdateRecordsTheRoundOnAClaimWithNoAgent(t *testing.T) {
	for _, state := range []ClaimState{StateQueued, StateLaunching, StateShimConnected} {
		t.Run(string(state), func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(state)

			h.openUpdate(testRound, testReasons)

			h.wantState(state)
			h.wantPrompts(0)
			if c := h.wantRound(testRound); c.UpdateTaskedAt != nil {
				t.Errorf("UpdateTaskedAt = %v, want nil: no agent has registered", c.UpdateTaskedAt)
			}
		})
	}
}

// The worker's answer is fenced as every other request an agent makes is: it ends a round, and a
// round ending deletes the pod's disk, so a process of a superseded generation or of another
// session must never be what says the work is pushed.
func TestPodUpdateSignalIsFenced(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: "ses_intruder", Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, claim.SameAgentRefusal) {
		t.Errorf("ready_for_update as another session returned %v, want the same-agent refusal", err)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the refused signal = %+v, want the round still waiting for its answer", c)
	}

	// The relaunch moves the claim to the next generation; the process of the one before it is the
	// stale one.
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)

	err = h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation() - 1, Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, claim.StaleGeneration) {
		t.Errorf("ready_for_update at the superseded generation returned %v, want the stale-generation refusal", err)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the stale signal = %+v, want the round still waiting for its answer", c)
	}
}

// A claim that retires while a round is open leaves no round behind: a worker that finished its
// phase and exited, and a claim the workflow stopped, each take their round with them. A round
// left recorded on a retired claim outlives the pod it was opened over, and the daemon's sweep
// reads it against the pod that replaced it at every tick it runs.
func TestPodUpdateARetiredClaimLeavesNoRoundBehind(t *testing.T) {
	for name, retire := range map[string]func(*harness){
		"the agent reports its exit": func(h *harness) { h.exit() },
		"the workflow stops it":      func(h *harness) { h.must(RequestStop{Claim: h.token, By: SuspendedByOperator}) },
	} {
		t.Run(name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			h.openUpdate(testRound, testReasons)
			h.signalUpdate("c0ffee")
			h.wantRound(testRound)

			retire(h)

			h.wantState(StateRetired)
			c := h.wantRound("")
			if c.UpdateSignalledAt != nil || c.UpdateHead != "" || c.UpdateOpenedAt != nil ||
				c.UpdateTaskedAt != nil || c.UpdateReasons != "" {
				t.Errorf("retired claim = %+v, want every update field cleared with the round", c)
			}
			stored := h.store.load(h.token)
			if stored.UpdateRound != "" || stored.UpdateSignalledAt != nil || stored.UpdateHead != "" {
				t.Errorf("stored claim = %+v, want the round cleared in the store too", stored)
			}
		})
	}
}

// The round ends for a failed claim as it ends for every other: the pod it was opened over has
// been replaced, so the round goes. Nothing is sent — the process that would have read a task died
// — and the claim stays failed for the workflow's retry to decide. The deaths are charged to the
// phase task the claim holds, which is what fails it.
func TestPodUpdateEndedOnAFailedClaimClearsTheRoundAndSendsNothing(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	for death := 1; death < testLimits().LaunchFailures; death++ {
		h.observe(runtime.Gone)
		h.relaunched()
	}
	h.observe(runtime.Gone)
	h.wantState(StateFailed)
	h.wantRound(testRound)
	sent := len(h.prompts())

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantState(StateFailed)
	h.wantPrompts(sent)
	c := h.wantRound("")
	if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil {
		t.Errorf("failed claim after the round ended = %+v, want every update field cleared", c)
	}
	if stored := h.store.load(h.token); stored.UpdateRound != "" || stored.State != StateFailed {
		t.Errorf("stored claim = %+v, want the round cleared and the claim still failed", stored)
	}
}

// An answer stands for its round through every turn after it (dispatch://INFRA-2981 R9). An
// Envoy notice delivered into the worker's session, or a person's steer, starts a turn the daemon
// sent nothing for, and that turn can commit work the answer said was pushed: a commit that turn
// does not push is lost with the pod, and the answer is not taken back for it. So the answer, its
// head and the ask's publish mark all stand, in memory and in the store, through the turn, the
// sweep's next post and the turn's end. The machine itself sends nothing.
func TestPodUpdateAnAnswerStandsThroughATurnTheDaemonDidNotPrompt(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.markAsked(testRound)
	h.signalUpdate("c0ffee")
	answered := h.claim().UpdateSignalledAt
	if answered == nil {
		t.Fatalf("claim after the answer = %+v, want the answer recorded", h.claim())
	}
	stands := func(when string, c Claim) {
		t.Helper()
		if c.UpdateSignalledAt == nil || !c.UpdateSignalledAt.Equal(*answered) || c.UpdateHead != "c0ffee" || c.UpdateTaskedAt == nil {
			t.Fatalf("claim %s = %+v, want the answer of %v, its head and the publish mark standing", when, c, *answered)
		}
	}

	h.must(StreamTurnStart{Claim: h.token})

	h.wantState(StateWorking)
	stands("in a turn of the agent's own", h.wantRound(testRound))
	stands("in the store, in that turn", h.store.load(h.token))

	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnEnd{Claim: h.token})

	stands("after that turn ended", h.wantRound(testRound))
	h.wantPrompts(0)
}

// An answered claim is handed no task until its round ends, and a turn the daemon did not prompt
// changes nothing of that (dispatch://INFRA-2981 R5, R9): the answer stands through the turn, so
// the hold does too. The task queued after the answer stays held and unconfirmed through that
// turn and after its end, and the round's end releases it.
func TestPodUpdateATurnTheDaemonDidNotPromptLeavesTheAnsweredClaimsNextTaskHeld(t *testing.T) {
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.wantPrompts(0)

	h.must(StreamTurnStart{Claim: h.token})

	if c := h.claim(); c.UpdateSignalledAt == nil {
		t.Fatal("the turn the daemon did not prompt took the answer back")
	}
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending = %+v, want the next task held and unconfirmed", p)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(0)
	if p := h.pending(); p.Task != task || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after that turn ended = %+v, want the next task still held", p)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	if released := h.wantPrompts(1)[0]; released.Message != task {
		t.Errorf("the task after the round = %q, want the held one", released.Message)
	}
}

// An ask an older daemon queued as a task goes when the round ends, in the same step. A claim
// left holding it would hold every task of the claim's next phase behind it (ErrDeliveryPending)
// until some send dropped it.
//
// The claim has no connection, so the send that runs after the end (leaveRound) stops before its
// drop of every `update:` task and leaves the ask where it is: only the end's own take-back
// (dropUpdateTask) can remove it. The negative control is that call removed from leaveRound:
// the ask then stays pending.
func TestPodUpdateAnEndedRoundLeavesNoTaskPending(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	if got := h.pending().ID; !asksRound(got, testRound) {
		t.Fatalf("pending delivery = %q, want the older daemon's ask of the round %q", got, testRound)
	}
	h.conns.Remove(h.token)

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})

	h.wantRound("")
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the ask nobody read taken back with the round", p)
	}
	if d, held := h.store.delivery(h.token); held {
		t.Errorf("the store still holds %+v, want the ended round's ask deleted", d)
	}

	// The claim takes its next phase task, which nothing of the ended round is in the way of.
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})
	if got := h.pending().Task; got != "review the pull request" {
		t.Errorf("pending task = %q, want the next phase's", got)
	}
}

// A round that replaces an earlier one takes the earlier round's unread ask with it — an ask an
// older daemon queued as a task — and clears the publish mark, so the sweep publishes the new
// round's ask. The claim holds one task at a time, so an ask of a round that is over would hold
// every task of the claim's next phase behind it (ErrDeliveryPending).
//
// The claim has no connection, so the send that runs after the round switch stops before its
// drop of every `update:` task: only the switch's own take-back (openPodUpdate's dropUpdateTask)
// can remove the ask. The negative control is that call removed from openPodUpdate: the ask
// then stays pending.
func TestPodUpdateANewRoundReplacesTheEarlierRoundsUnreadAsk(t *testing.T) {
	const second = "pod:1f0b4c8d-7e21-4a55-8c3b-9d2e6f0a4b13"
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	sent := len(h.prompts())
	h.conns.Remove(h.token)

	h.openUpdate(second, "image, resources")

	c := h.wantRound(second)
	if c.UpdateOpenedAt == nil || c.UpdateReasons != "image, resources" {
		t.Fatalf("claim in the second round = %+v, want it opened with its own reasons", c)
	}
	if c.UpdateTaskedAt != nil {
		t.Errorf("UpdateTaskedAt = %v, want nil: the sweep has not asked the second round yet", c.UpdateTaskedAt)
	}
	if c.Pending != nil {
		t.Fatalf("pending = %+v, want the first round's unread ask taken back", c.Pending)
	}
	h.wantPrompts(sent)
}

// The project controller's own claim keeps the immediate relaunch whatever contract it records,
// and it keeps it mid-turn. Every other worker's turn is waited out because what that turn
// would lose is work it has not pushed; the controller's pod holds no issue workspace, so it
// has nothing to push and nothing to wait for.
func TestPodUpdateRelaunchesTheControllersStalePluginAtOnce(t *testing.T) {
	h := newBareHarness(t)
	h.deps.PluginContract = PodUpdateContract
	c := queuedClaim()
	c.Token, c.Role, c.Issue, c.Tree = claim.ControllerToken("legion"), claim.RoleController, "", ""
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.m.deps.PluginContract = PodUpdateContract + 1

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.wantPrompts(0)
	got := h.wantRound("")
	if got.PluginRelaunchFor != PodUpdateContract+1 {
		t.Errorf("PluginRelaunchFor = %d, want the contract the relaunch was made for %d",
			got.PluginRelaunchFor, PodUpdateContract+1)
	}
}

// A registration that already speaks this daemon's contract ends a plugin round open over the
// claim: what the round waited for has happened. The ask nothing read goes with it, and the task
// the round was holding back is sent. A round left open here would hold that task until a sweep
// ended the round, over a process that is already current.
func TestPodUpdateACurrentRegistrationEndsThePluginRound(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	// The walk to idle delivers a phase task and works it, so one prompt is already sent.
	sent := len(h.prompts())
	round := PluginRoundPrefix + strconv.Itoa(PodUpdateContract+1)
	h.openUpdate(round, testReasons)
	h.leftAsk(round)
	h.wantPrompts(sent + 1)
	// The worker reads the ask, answers it and ends its turn, which retires the round's own task.
	// The next phase task then arrives while the round holds it back.
	h.must(StreamTurnStart{Claim: h.token})
	h.signalUpdate("c0ffee")
	h.must(StreamTurnEnd{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request"})
	h.wantPrompts(sent + 1)
	h.m.deps.PluginContract = PodUpdateContract + 1
	h.m.deps.PluginRelaunchable = true

	h.must(RequestRegister{
		Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: PodUpdateContract + 1,
	})

	c := h.wantRound("")
	if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil || c.UpdateSignalledAt != nil {
		t.Errorf("claim after the current registration = %+v, want every update field cleared", c)
	}
	if stored := h.store.load(h.token); stored.UpdateRound != "" {
		t.Errorf("stored claim = %+v, want the round cleared in the store too", stored)
	}
	released := h.wantPrompts(sent + 2)[sent+1]
	if released.Message != "review the pull request" {
		t.Errorf("the task after the registration = %q, want the one the round held back", released.Message)
	}
	h.wantCalls("Resume", 0)
}

// A claim an earlier daemon left in a plugin update round leaves that round at the end this
// release's boot posts for it, whatever state it is in, and the task the round was holding back
// is released (dispatch://INFRA-2712 R5, internal/daemon's endPluginRounds). Nothing of this
// release opens a plugin round, and nothing of it carries one either: the sweep reads pod rounds
// alone (reconcilePodUpdates), so a round left standing would hold the claim's next task behind
// it for as long as the claim lives. The end takes the round whole — the ask nothing read, every
// field the round wrote, the claim's write — and launches nothing of its own: a plugin round's
// process is the lane's to replace at a paced wake, not this end's (endPodUpdate, leaveRound).
//
// Both states are driven because the boot posts for every claim in a round, not only the live
// ones: a suspended claim's round is as durable as a live one's and holds the task it will be
// resumed for. The live claim's task goes at the end itself, the suspended claim's at the resume
// that brings its process back, which is where every task of a suspended claim goes.
//
// The daemon here can relaunch onto no plugin (PluginRelaunchable false, LEGION-164's degraded
// Kubernetes mode), which is what makes the release readable as a prompt: on a daemon that can,
// the released task meets the refresh lane's own hold and goes at the ready of the process that
// lane's relaunch starts instead (sendPending's staleRefusesClaim,
// TestAStaleClaimHoldsItsTaskUntilItsReplacementRegistersOnThisDaemonsContract).
//
// The negative control is the end made to pass over a plugin round (`if m.claim.InPluginRound()
// { return nil }` at the head of endPodUpdate): the round then stands, and with it the hold its
// answer puts on the claim's task, which both halves of this test read at the prompts.
func TestAPluginRoundAnEarlierDaemonLeftEndsAndReleasesTheTaskItHeld(t *testing.T) {
	const next = "review the pull request"
	round := PluginRoundPrefix + strconv.Itoa(PodUpdateContract+1)
	for _, tc := range []struct {
		name    string
		suspend bool
	}{
		{name: "live"},
		{name: "suspended", suspend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateIdle)
			// The walk to idle delivers a phase task and works it, so one prompt is already sent.
			sent := len(h.prompts())
			// This daemon speaks the contract the round was opened for; the claim's process
			// still speaks the one it registered on. PluginRelaunchable is left false.
			h.m.deps.PluginContract = PodUpdateContract + 1
			// The round an earlier daemon opened, answered by the worker and holding the task
			// the claim was handed next: the state this boot finds the claim in.
			h.openUpdate(round, testReasons)
			h.leftAsk(round)
			if daemon, plugin := h.m.deps.PluginContract, h.claim().PluginContract; daemon != PodUpdateContract+1 || plugin != PodUpdateContract {
				t.Fatalf("the daemon speaks contract %d and the claim's plugin %d, want %d and %d",
					daemon, plugin, PodUpdateContract+1, PodUpdateContract)
			}
			h.wantPrompts(sent + 1)
			h.must(StreamTurnStart{Claim: h.token})
			h.signalUpdate("c0ffee")
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})
			h.wantPrompts(sent + 1)
			if tc.suspend {
				h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})
				h.wantState(StateSuspended)
			}

			h.must(PodUpdateEnded{Claim: h.token, Round: round})

			c := h.wantRound("")
			if c.UpdateReasons != "" || c.UpdateOpenedAt != nil || c.UpdateTaskedAt != nil ||
				c.UpdateSignalledAt != nil || c.UpdateHead != "" {
				t.Errorf("the claim after the end = %+v, want every field the round wrote cleared", c)
			}
			if stored := h.store.load(h.token); stored.UpdateRound != "" {
				t.Errorf("the stored claim = %+v, want the round cleared in the store too: a restart must not read it back",
					stored)
			}
			h.wantCalls("Resume", 0)
			if p := h.claim().Pending; p == nil || p.Task != next {
				t.Fatalf("the claim after the end holds %+v, want the task %q the round was holding back", p, next)
			}

			if tc.suspend {
				// A suspended claim is handed nothing, as it is handed nothing in any other
				// round or none (sendPending): the resume is what brings its process back and
				// sends the task the round no longer holds.
				h.wantPrompts(sent + 1)
				h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
				h.relaunched()
			}

			// The suspension let a process go that had run a turn and left no report the daemon
			// took (its plugin is stale here), so the resumed claim's task carries the sentence
			// of what it may have ended (dispatch://INFRA-3276 R3); the live claim's process was
			// never let go, and its task goes as it was queued.
			want := next
			if tc.suspend {
				want = relaunchSentence(h.claim().EndedWork, true) + "\n\n" + next
			}
			if got := h.wantPrompts(sent + 2)[sent+1]; got.Message != want {
				t.Fatalf("the prompt after the end is %+v, want the task %q the round held back", got, want)
			}
		})
	}
}

// The sweep posts the end from what it read at the start of a tick, so a claim whose round ended
// in between is posted an end for a round that is already over. That post decides nothing: it
// writes the claim nothing, and a claim in no round has nothing left for an end to take.
func TestPodUpdateEndedOnAClaimInNoRoundDecidesNothing(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.signalUpdate("c0ffee")
	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})
	h.wantRound("")
	writes := len(h.store.history())

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	h.wantCalls("Resume", 0)
	if got := len(h.store.history()); got != writes {
		t.Errorf("the second end wrote the claim %d times, want none: it decides nothing", got-writes)
	}
}

// An answer counts for the round whose task the worker read, and for no other: the task names
// the round, and the answer carries that id back (UpdateTask, PodUpdateSignalled). An answer for
// any other round is refused, names both rounds, and records nothing — neither the answer nor
// the head it reported — so the round it named cannot be ended by it and the round the claim is
// in is still waiting for an answer of its own.
func TestPodUpdateAnAnswerForARoundTheClaimIsNotInIsRefused(t *testing.T) {
	other := PodRound(testOtherPod)
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	writes := len(h.store.history())

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: other, Head: "c0ffee"})

	if !errors.Is(err, ErrForeignUpdateRound) {
		t.Fatalf("the answer for another round returned %v, want the foreign-round refusal", err)
	}
	for _, name := range []string{other, testRound} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal %q names neither the round answered nor the round the claim is in; want both, missing %q", err, name)
		}
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the refused answer = %+v, want the round still waiting for an answer of its own", c)
	}
	if got := len(h.store.history()); got != writes {
		t.Errorf("the refused answer wrote the claim %d times, want none", got-writes)
	}

	// A claim in no round at all is the same case: the answer names a round it is not in.
	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})
	h.wantRound("")

	err = h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, ErrForeignUpdateRound) || !strings.Contains(err.Error(), testRound) {
		t.Fatalf("the answer to a claim in no round returned %v, want the foreign-round refusal naming %q", err, testRound)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the answer it was asked nothing for = %+v, want nothing of the answer recorded", c)
	}
}

// The answer that names the round the claim stands in is taken, exactly as it was before the id
// travelled with it: the signal and the head the worker reported are recorded, and the round's
// own sweep is what acts on them.
func TestPodUpdateAnAnswerForTheClaimsOwnRoundIsRecorded(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)

	h.signalUpdateFor(testRound, "c0ffee")

	c := h.wantRound(testRound)
	if c.UpdateSignalledAt == nil || !c.UpdateSignalledAt.Equal(epoch) {
		t.Errorf("UpdateSignalledAt = %v, want the answer's own clock at %v", c.UpdateSignalledAt, epoch)
	}
	if c.UpdateHead != "c0ffee" {
		t.Errorf("UpdateHead = %q, want the head the worker reported", c.UpdateHead)
	}
	if stored := h.store.load(h.token); stored.UpdateSignalledAt == nil {
		t.Errorf("the answer was not persisted: stored claim %+v", stored)
	}
}

// A worker answers the round its task named, so a round never takes the answer of the round it
// replaced, however the two meet. Each round names a pod of its own, and the pushing a worker
// did for the pod it was told of says nothing about the pod the next round deletes. The switch
// happens the moment the daemon opens the second round, whatever turn is in flight, and the
// answer the worker gives under the first round's words is refused by its id rather than
// recorded against the round that replaced it — which would have the sweep replace a pod no
// worker has pushed for. The sweep then publishes the new round's own words, and the answer to
// that round counts.
//
// The two turns are the two ways a turn can be in flight across a switch on a claim this daemon
// restored holding an older daemon's ask: the turn that daemon's prompt started, which this
// daemon reads through the question a restart leaves open (askFirst); and a turn the daemon sent
// nothing for, an Envoy notice or a person's steer. With the id carried, the daemon has to know
// nothing about either.
func TestPodUpdateARoundDoesNotTakeTheAnswerOfTheRoundItReplaced(t *testing.T) {
	first := PodRound(testOtherPod)
	for name, turn := range map[string]func(*harness){
		"the turn the older daemon's prompt started": func(h *harness) {
			if !h.m.askFirst {
				h.t.Fatal("the restored claim has nothing to ask its agent; this test needs the question a restart leaves open")
			}
			h.must(StreamTurnStart{Claim: h.token})
		},
		"a turn the daemon sent nothing for": func(h *harness) {
			// The older daemon's ask had its turn, which ended without an answer, and a turn of
			// the agent's own starts after it.
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(StreamTurnStart{Claim: h.token})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateReady)
			h.openUpdate(first, testReasons)
			h.leftAsk(first)
			h.wantPrompts(1)
			turn(h)
			h.wantState(StateWorking)

			h.openUpdate(testRound, testReasons)

			c := h.wantRound(testRound)
			if c.UpdateSignalledAt != nil || c.UpdateHead != "" {
				t.Fatalf("claim in the second round = %+v, want the first round's fields left behind with it", c)
			}

			err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: first, Head: "c0ffee"})

			if !errors.Is(err, ErrForeignUpdateRound) || !strings.Contains(err.Error(), first) ||
				!strings.Contains(err.Error(), testRound) {
				t.Fatalf("the answer under the first round's words returned %v, want the refusal naming %q and %q", err, first, testRound)
			}
			if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
				t.Fatalf("claim after the refused answer = %+v, want the second round still waiting for an answer of its own", c)
			}

			// The worker's turn ends and the sweep posts the round again. The machine sends no
			// ask of the second round: the publish mark is clear, so the sweep publishes that
			// round's own words on the role's topic. The answer to that round is the one that
			// counts.
			h.must(StreamTurnEnd{Claim: h.token})
			h.openUpdate(testRound, testReasons)

			for _, p := range h.prompts() {
				if asksRound(p.DeliveryID, testRound) {
					t.Errorf("prompt %+v asks the second round; want the machine to queue no ask of it", p)
				}
			}
			if c := h.claim(); c.UpdateTaskedAt != nil {
				t.Errorf("UpdateTaskedAt = %v, want nil: the sweep has not published the second round's ask yet", c.UpdateTaskedAt)
			}
			h.signalUpdateFor(testRound, "c0ffee")
			if c := h.claim(); c.UpdateSignalledAt == nil || c.UpdateHead != "c0ffee" {
				t.Errorf("claim after the second round's own answer = %+v, want that answer recorded", c)
			}
		})
	}
}

// An ask's delivery id is the one record of which round it is of. Three paths rotate a pending
// id in the middle of a round — a late agent_start, Oh My Pi's "Agent is already processing"
// refusal, and a death mid-turn — and the rotation keeps the round (rotateTaskID). An ask that
// lost it would read as a phase task, and the relaunch's ready would send the older daemon's
// words to the worker again. The death is the path a restored claim meets: the older daemon's
// prompt started the turn, and the claim's process dies in it. The relaunch comes up in the
// round's own pod, so the claim is still in the round, and its ready drops the ask rather than
// send it. The one prompt the ready sends is the daemon's own delivery of what the death ended
// (dispatch://INFRA-3276 R3): the drop leaves the claim holding nothing while that record tells
// (relaunchAfterDrop).
func TestPodUpdateAnAskKeepsItsRoundWhenItsIdRotates(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	ask := h.leftAsk(testRound)
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.ID != ask.ID || p.ConfirmedAt.IsZero() {
		t.Fatalf("pending = %+v, want the older daemon's ask confirmed by the turn its prompt started", p)
	}
	sent := len(h.prompts())

	// The process dies in that turn: the ask goes back to waiting under a new id the shim of the
	// relaunched process has no record of.
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testRoundPod, 1)})
	h.observe(runtime.Gone)

	rotated := h.pending()
	if rotated.ID == ask.ID {
		t.Fatalf("pending = %q, want an id of its own after the death took the ask back", rotated.ID)
	}
	if !asksRound(rotated.ID, testRound) {
		t.Fatalf("the rotated id = %q, want it still an ask of the round %q", rotated.ID, testRound)
	}

	h.relaunched()

	h.wantRound(testRound)
	if c := h.claim(); c.UpdateLeftRound != "" {
		t.Fatalf("the claim left %q, want it still in the round: its process came up in the round's own pod", c.UpdateLeftRound)
	}
	prompts := h.wantPrompts(sent + 1)
	for _, p := range prompts {
		if p.DeliveryID == rotated.ID {
			t.Fatalf("prompt %+v carries the rotated ask, want it dropped and never sent", p)
		}
	}
	if told := prompts[sent]; !relaunchTask(told.DeliveryID) {
		t.Fatalf("the prompt at the relaunch's ready is %+v, want the daemon's own delivery of what the death ended", told)
	}
	if p := h.claim().Pending; HoldsTask(p) {
		t.Fatalf("pending after the relaunch's ready = %+v, want the older daemon's ask dropped", p)
	}
	if d, held := h.store.delivery(h.token); held && HoldsTask(&d) {
		t.Errorf("the store still holds %+v, want the older daemon's ask deleted", d)
	}
}

// A round's end tells its worker nothing of the daemon's own. The pod the round was opened over
// is gone by the time the end is posted — this round replaced it, or something else did — so the
// worker comes back on a new session and a new disk, where the launch is what starts it, and a
// task telling it to continue would lift the ask's "start no new work" over a workspace that
// holds none of its work. The older daemon's ask here was confirmed by the restart's question on a
// turn that named no delivery, so that confirmation rests on no result and waits for one; with
// none, the bound takes the ask back and the send drops it, as it drops every older daemon's ask,
// so nothing is queued and nothing is sent.
func TestPodUpdateARoundThatReplacedThePodTellsItsWorkerNothing(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)
	h.must(StreamTurnStart{Claim: h.token})
	h.signalUpdate("c0ffee")
	h.must(StreamTurnEnd{Claim: h.token})

	h.must(PodUpdateEnded{Claim: h.token, Round: h.claim().UpdateRound})
	h.advance(pastARestartsBound)

	h.wantRound("")
	h.wantPrompts(1)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending after the round that replaced the pod = %+v, want nothing queued for a worker the launch starts", p)
	}
}

// A pod dies and the claim comes up in another one while the round opened over the dead pod is
// still recorded on it. The worker now running holds none of the work that round asks about, so
// the claim's part in the round is frozen unanswered: the sweep's next post asks nothing, and an
// answer given from the new pod is refused. An answer counted there would report work as pushed
// that nobody pushed. The older daemon's ask the dead pod never read is dropped at the new
// process's ready, not because the claim left the pod: sendPending drops every `update:` task.
func TestPodUpdateAnUnansweredClaimRelaunchedIntoAnotherPodIsAskedNothingMore(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)

	h.diesIntoPod(testOtherPod)

	h.wantPrompts(1)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the older daemon's ask dropped rather than sent in the new pod", p)
	}
	if d, held := h.store.delivery(h.token); held {
		t.Errorf("the store holds %+v, want the older daemon's ask deleted", d)
	}
	if c := h.wantRound(testRound); c.UpdateSignalledAt != nil {
		t.Errorf("claim = %+v, want its part in the round still unanswered", c)
	}

	// The sweep posts the round at every tick while it is open; this claim is asked nothing.
	h.advance(2 * time.Hour)
	h.openUpdate(testRound, testReasons)

	h.wantPrompts(1)
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending = %+v, want no ask of the round in the new pod", p)
	}

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, ErrLeftPodRound) {
		t.Fatalf("the answer from the new pod returned %v, want the refusal of a process in another pod", err)
	}
	// The refusal names one round, the round the claim left, which is the round the answer
	// carried. It names no round of the pod the claim came up in: no round is open over that
	// pod, and a worker that answered the id of one would be refused again, as answering a
	// round that is not its claim's (foreignRoundRefusal).
	if !strings.Contains(err.Error(), testRound) {
		t.Errorf("refusal = %q, want it to name the round the claim left, %q", err, testRound)
	}
	if of := PodRound(testOtherPod); strings.Contains(err.Error(), of) {
		t.Errorf("refusal = %q, want it to name no round of the pod the claim came up in, %q", err, of)
	}
	if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("claim after the refused answer = %+v, want nothing of it recorded", c)
	}
}

// The older daemon's ask goes, and the question a restart armed for it goes with it. That ask
// is dropped at the new process's ready, because sendPending drops every `update:` task. A
// daemon that died between the write of ready in the new pod and the write of that drop — or
// whose RetireDelivery failed, which leaves exactly the same two rows — comes back holding the
// ask, pending and unconfirmed, and marks it askFirst: the agent may already be in the turn an
// earlier daemon's prompt started. The next send drops the ask. Left armed over nothing
// pending, that question would make the claim's next task the running turn's — confirmed by a
// turn of another cause, never prompted, and retired unsent by that turn's end — and the worker
// would never receive the task at all.
func TestPodUpdateADroppedAskLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)

	// The pod dies and the claim comes up in another one, but the drop's write fails, so the
	// store holds the claim ready in the new pod with the dead pod's ask still pending.
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 1)})
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session}); !errors.Is(err, errBoom) {
		t.Fatalf("ready over a failing retirement returned %v, want the store's error", err)
	}
	h.store.fail("RetireDelivery", nil)

	h.restart()
	if !h.m.askFirst {
		t.Fatal("the restored claim has nothing to ask its agent; this test needs the question a restart leaves open")
	}
	// The daemon's next observation of the live process runs sendPending, which drops every
	// `update:` task: the older daemon's ask goes, whatever pod or round it names.
	h.observe(runtime.Alive)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the dead pod's ask dropped in the new pod", p)
	}

	// A turn of another cause — an Envoy notice, a person's steer — is running, one this daemon
	// never saw begin, and the workflow hands the claim the task of its next phase.
	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	sent := h.wantPrompts(2)[1]
	if sent.Message != task {
		t.Errorf("the second prompt carried %q, want the next task %q", sent.Message, task)
	}
}

// The round's own record of a claim that left it: the round it left, written where the launch
// records which pod the claim's process came up in, with the answer the claim already had
// standing beside it. The two are the whole of what the claim's part in that round is read from
// afterwards.
func TestPodUpdateRecordsTheRoundAClaimLeavesAndWhetherItHadAnswered(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers bool
	}{
		{name: "a claim that had not answered the round", answers: false},
		{name: "a claim that had answered the round", answers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.leftAsk(testRound)
			h.wantPrompts(1)
			if tc.answers {
				h.must(StreamTurnStart{Claim: h.token})
				h.signalUpdate("c0ffee")
				h.must(StreamTurnEnd{Claim: h.token})
			}

			h.diesIntoPod(testOtherPod)

			c := h.wantRound(testRound)
			if c.UpdateLeftRound != testRound || (c.UpdateSignalledAt != nil) != tc.answers {
				t.Fatalf("the claim in the new pod left %q with answered=%t, want the round %q left with answered=%t",
					c.UpdateLeftRound, c.UpdateSignalledAt != nil, testRound, tc.answers)
			}
			if s := h.store.load(h.token); s.UpdateLeftRound != testRound || (s.UpdateSignalledAt != nil) != tc.answers {
				t.Errorf("the stored claim left %q with answered=%t, want the record durable: a restart reads it from the store alone",
					s.UpdateLeftRound, s.UpdateSignalledAt != nil)
			}
		})
	}
}

// The control for the record: a claim whose process comes up in its round's own pod has left no
// round, and a claim in no round leaves none whatever pod it comes up in.
func TestPodUpdateRecordsNoLeftRoundWhereNoRoundWasLeft(t *testing.T) {
	t.Run("the claim comes up in its round's own pod", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.inPod(testRoundPod)
		h.openUpdate(testRound, testReasons)
		h.leftAsk(testRound)
		h.wantPrompts(1)

		h.diesIntoPod(testRoundPod)

		if c := h.wantRound(testRound); c.UpdateLeftRound != "" {
			t.Fatalf("the claim back in the round's own pod left %q, want no round left", c.UpdateLeftRound)
		}
	})
	t.Run("the claim is in no round", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.inPod(testRoundPod)

		h.diesIntoPod(testOtherPod)

		if c := h.wantRound(""); c.UpdateLeftRound != "" {
			t.Fatalf("the claim in another pod left %q, want no round left: it was in none", c.UpdateLeftRound)
		}
	})
}

// A suspension does not bring a claim back into the round it left. The suspension lets the
// claim's process go (letGo clears the locator), which is where a part of the round read from
// that locator thawed: the claim read as one that had never left, and the late answer of the
// worker in the pod that replaced the round's own was counted — work that died with a disk
// reported as pushed.
func TestPodUpdateASuspensionKeepsAClaimOutOfTheRoundItLeft(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)
	h.diesIntoPod(testOtherPod)

	h.must(RequestSuspend{Claim: h.token, By: SuspendedByOperator})

	h.wantState(StateSuspended)
	c := h.claim()
	if c.Locator != nil {
		t.Fatalf("the suspended claim records the process %+v; this test is about the claim whose locator the suspension took", c.Locator)
	}
	if c.UpdateLeftRound != testRound || c.UpdateSignalledAt != nil {
		t.Fatalf("the suspended claim left %q with answered=%t, want the round it left standing unanswered",
			c.UpdateLeftRound, c.UpdateSignalledAt != nil)
	}

	err := h.handle(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: testRound, Head: "c0ffee"})

	if !errors.Is(err, ErrLeftPodRound) {
		t.Fatalf("the late answer after the suspension returned %v, want the refusal of a claim that left the round", err)
	}
	if !strings.Contains(err.Error(), testRound) {
		t.Errorf("refusal = %q, want it to name the round %q the answer carried", err, testRound)
	}
	if c := h.wantRound(testRound); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("the claim after the refused answer = %+v, want nothing of that answer recorded", c)
	}
}

// Only the round's end forgets the round a claim left, and it forgets it with every other field
// that round wrote. The claim's part in a round that is over says nothing about the round the
// sweep opens next over the pod the claim runs in now, which it takes its full part in.
func TestPodUpdateTheRoundsEndClearsTheRoundTheClaimLeft(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)
	h.diesIntoPod(testOtherPod)
	if c := h.claim(); c.UpdateLeftRound != testRound {
		t.Fatalf("the claim in the new pod left %q, want the round %q", c.UpdateLeftRound, testRound)
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	if c := h.wantRound(""); c.UpdateLeftRound != "" {
		t.Fatalf("the claim after the round ended left %q, want the record cleared with the round", c.UpdateLeftRound)
	}

	h.openUpdate(PodRound(testOtherPod), testReasons)
	h.signalUpdate("c0ffee")

	if c := h.wantRound(PodRound(testOtherPod)); c.UpdateSignalledAt == nil || c.UpdateHead != "c0ffee" {
		t.Fatalf("the claim in the round of its own pod = %+v, want its answer counted", c)
	}
}

// The round's end drops the ask the worker never read, and the question a restart armed for that
// ask goes with it. A daemon that comes back with the ask pending and unconfirmed marks it
// askFirst — the agent may already be in the turn an earlier daemon's prompt started — and the
// round's end lands before any sweep can ask, so the end is what drops the ask (leaveRound).
// Left armed over nothing pending, that question would make the claim's next task the running
// turn's: confirmed by a turn of another cause, never prompted, and retired unsent by that
// turn's end, so the worker would never receive the task at all.
func TestPodUpdateTheRoundsEndLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)

	h.restart()
	if !h.m.askFirst {
		t.Fatal("the restored claim has nothing to ask its agent; this test needs the question a restart leaves open")
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	h.wantRound("")
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the ask nothing read dropped with the round", p)
	}

	// A turn of another cause — an Envoy notice, a person's steer — is running, one this daemon
	// never saw begin, and the workflow hands the claim the task of its next phase.
	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	sent := h.wantPrompts(2)[1]
	if sent.Message != task {
		t.Errorf("the second prompt carried %q, want the next task %q", sent.Message, task)
	}
}

// The same question, armed by a restart after the drop itself: the round's end dropped the ask
// and the write of that drop failed, which leaves the store holding the round and its ask
// exactly as a daemon that died between the two writes does. The restart restores both and marks
// the ask askFirst, and the end the next sweep posts drops it for real.
func TestPodUpdateARestartAfterAFailedDropLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)

	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(PodUpdateEnded{Claim: h.token, Round: testRound}); !errors.Is(err, errBoom) {
		t.Fatalf("the round's end over a failing retirement returned %v, want the store's error", err)
	}
	h.store.fail("RetireDelivery", nil)

	h.restart()
	if !h.m.askFirst {
		t.Fatal("the restored claim has nothing to ask its agent; this test needs the question a restart leaves open")
	}

	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the ask nothing read dropped with the round", p)
	}

	h.conn.SetStreaming(true)
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	sent := h.wantPrompts(2)[1]
	if sent.Message != task {
		t.Errorf("the second prompt carried %q, want the next task %q", sent.Message, task)
	}
}

// A round that replaces another drops the old round's ask — one an older daemon queued as a task
// — and the question a restart armed for that ask goes in the same step. The agent is in a turn
// of another cause here, so the answer moves the claim to working. A question left armed would
// make the claim's next task the turn's instead — confirmed by it, never prompted, and retired by
// its end — and the worker would never receive that task at all. The new round's own ask is the
// sweep's, on the role's topic, so the switch leaves the publish mark clear.
func TestPodUpdateARoundThatReplacesAnotherLeavesNoQuestionArmedForTheNextTask(t *testing.T) {
	const task = "review the pull request"
	h := updateHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.leftAsk(testRound)
	h.wantPrompts(1)

	h.restart()
	if !h.m.askFirst {
		t.Fatal("the restored claim has nothing to ask its agent; this test needs the question a restart leaves open")
	}

	second := PodRound(testOtherPod)
	h.conn.SetStreaming(true)
	h.openUpdate(second, testReasons)

	h.wantState(StateWorking)
	if c := h.wantRound(second); c.Pending != nil || c.UpdateTaskedAt != nil {
		t.Fatalf("claim in the round that replaced the other = %+v, want the old ask dropped and the publish mark clear", c)
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	sent := h.wantPrompts(2)[1]
	if sent.Message != task {
		t.Errorf("the second prompt carried %q, want the next task %q", sent.Message, task)
	}
}

// An open round holds a task back from its worker only once that worker has answered it
// (sendPending's answeredOpenRound), so only then is a task no work of the claim's. A claim that
// has not answered — here one whose turn of an older daemon's ask ended with no call, which is
// no answer (dispatch://INFRA-2981 R9) — is a claim the daemon hands its task to, and INFRA-264
// is what refusing its completion looks like — a tester whose first turn an Envoy message started
// ran its whole phase and was answered that it belonged to no run.
//
// The third shape, an open round nobody has answered with a phase task pending, holds nothing
// back either: the hold reads the worker's answer alone, and the round's ask is a message on the
// role's topic rather than a task the claim holds (TestPodUpdateLeavesTheTaskAWorkingClaimHolds).
func TestPodUpdateAnOpenRoundHoldsATaskOnlyFromAWorkerThatAnsweredIt(t *testing.T) {
	const task = "review the pull request"
	for _, tc := range []struct {
		name string
		// answers is whether the worker calls ready_for_update in the turn of the round's ask,
		// before the task is delivered. A turn that ends with no call answers nothing.
		answers  bool
		wantRun  uint64
		wantHeld bool
	}{
		{name: "a round whose ask's turn ended with no call", wantRun: 7},
		{name: "a round the worker answered", answers: true, wantRun: 0, wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateReady)
			h.openUpdate(testRound, testReasons)
			h.leftAsk(testRound)
			h.wantPrompts(1)
			// The worker reads the round's ask in a turn of its own, and answers in it or not; the
			// end of that turn retires the ask, so the phase's task is delivered behind it.
			h.must(StreamTurnStart{Claim: h.token})
			if tc.answers {
				h.signalUpdate("c0ffee")
			}
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(RequestDeliver{Claim: h.token, Task: task, Generation: 7})

			claim := h.claim()
			if claim.openRoundHoldsTask() != tc.wantHeld {
				t.Fatalf("openRoundHoldsTask = %v, want %v: the hold is the worker's answer, not the round's being open",
					claim.openRoundHoldsTask(), tc.wantHeld)
			}
			if run := claim.ServingRun(); run != tc.wantRun {
				t.Fatalf("the claim serves run %d, want %d: a completion of this turn is judged by it", run, tc.wantRun)
			}
			if p := claim.Pending; p == nil || p.Task != task {
				t.Fatalf("pending = %+v, want the task %q, which no case here consumes", p, task)
			}
		})
	}
}

// The round asks a claim again (PodUpdateAskedAgain) once the work hold no longer keeps the pod of
// a round over a drift that breaks the pod, whether or not the hold lifted the claim's answer
// (UpdateHoldToldAt, PodUpdateHoldTold): a claim the hold lifted; a claim whose answer the hold
// did not lift, since no agent of it was ready while the pod was kept; and a claim that never
// answered, as a claim the hold's opening started never did (the Legion reviewer's finding
// PRRT_kwDORFy7ds69Beqt). Each loses its answer, its ask mark and its lift mark, carries the
// moment of the ask again, durably, as the start of the round's new bound (UpdateAskedAgainAt),
// and is handed the task its answer held. A second call at that same moment asks nothing again,
// so the answer given to the ask again stands, and a later ask again takes that answer back. A
// claim that left the round and carries no lift mark is asked nothing: the round asks it nothing.
func TestPodUpdateTheRoundAsksAClaimAgainWhetherOrNotTheHoldLiftedItsAnswer(t *testing.T) {
	const task = "review the pull request"
	breaking := runtime.DriftReasons{runtime.AccountDriftReason("default", "legion-worker")}.String()
	for _, tc := range []struct {
		name            string
		answers, lifted bool
	}{
		{name: "a claim whose answer the hold lifted", answers: true, lifted: true},
		{name: "a claim whose answer the hold did not lift", answers: true},
		{name: "a claim that never answered", answers: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.reach(StateReady)
			h.openUpdate(testRound, breaking)
			h.markAsked(testRound)
			if tc.answers {
				h.signalUpdate("c0ffee")
				h.must(RequestDeliver{Claim: h.token, Task: task})
				h.wantPrompts(0) // held: the claim answered a round that is open
			}
			if tc.lifted {
				if lifted, err := h.m.PodUpdateHoldTold(h.ctx, testRound, func(context.Context) error { return nil }); err != nil || !lifted {
					t.Fatalf("the hold's lift of the answer = %t, %v; want it made", lifted, err)
				}
			}

			at := h.clock.Now().Add(time.Minute)
			if asked, err := h.m.PodUpdateAskedAgain(h.ctx, testRound, at); err != nil || !asked {
				t.Fatalf("PodUpdateAskedAgain = %t, %v; want the claim asked again", asked, err)
			}
			c := h.wantRound(testRound)
			if c.UpdateSignalledAt != nil || c.UpdateHead != "" || c.UpdateTaskedAt != nil || c.UpdateHoldToldAt != nil ||
				c.UpdateAskedAgainAt == nil || !c.UpdateAskedAgainAt.Equal(at) {
				t.Fatalf("the claim asked again answered at %v (head %q), asked at %v, lifted at %v, asked again at %v; want no answer, no ask, no lift and the ask again at %s",
					c.UpdateSignalledAt, c.UpdateHead, c.UpdateTaskedAt, c.UpdateHoldToldAt, c.UpdateAskedAgainAt, at)
			}
			if s := h.store.load(h.token); s.UpdateSignalledAt != nil || s.UpdateAskedAgainAt == nil || !s.UpdateAskedAgainAt.Equal(at) {
				t.Errorf("the stored claim answered at %v and was asked again at %v, want the ask again durable: a restart reads the new bound from it",
					s.UpdateSignalledAt, s.UpdateAskedAgainAt)
			}
			if tc.answers {
				// The send runs on the machine's own goroutine (sendPending), so it is waited out
				// before the prompts are counted, as Handle's callers wait for it.
				h.m.Wait()
				if sent := h.wantPrompts(1)[0]; sent.Message != task {
					t.Errorf("the claim was handed %q, want the task its answer held, %q", sent.Message, task)
				}
			}

			h.markAsked(testRound)
			h.signalUpdate("f00d")
			if asked, err := h.m.PodUpdateAskedAgain(h.ctx, testRound, at); err != nil || asked {
				t.Fatalf("a second PodUpdateAskedAgain at the same moment = %t, %v; want nothing asked again", asked, err)
			}
			if c := h.claim(); c.UpdateSignalledAt == nil || c.UpdateHead != "f00d" {
				t.Fatalf("the answer to the ask again is %v (head %q), want it standing", c.UpdateSignalledAt, c.UpdateHead)
			}
			later := at.Add(time.Minute)
			if asked, err := h.m.PodUpdateAskedAgain(h.ctx, testRound, later); err != nil || !asked {
				t.Fatalf("a later PodUpdateAskedAgain = %t, %v; want the claim asked again", asked, err)
			}
			if c := h.claim(); c.UpdateSignalledAt != nil || c.UpdateAskedAgainAt == nil || !c.UpdateAskedAgainAt.Equal(later) {
				t.Fatalf("after a later ask again the claim answered at %v and was asked again at %v, want no answer and %s",
					c.UpdateSignalledAt, c.UpdateAskedAgainAt, later)
			}
		})
	}

	t.Run("a claim that left the round and carries no lift mark", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.inPod(testRoundPod)
		h.openUpdate(testRound, breaking)
		h.markAsked(testRound)
		h.signalUpdate("c0ffee")
		h.diesIntoPod(testOtherPod)

		if asked, err := h.m.PodUpdateAskedAgain(h.ctx, testRound, h.clock.Now()); err != nil || asked {
			t.Fatalf("PodUpdateAskedAgain = %t, %v; want nothing asked of a claim that left the round", asked, err)
		}
		if c := h.wantRound(testRound); !c.LeftPodRound(testRound) || c.UpdateSignalledAt == nil || c.UpdateAskedAgainAt != nil {
			t.Fatalf("the claim that left answered at %v and was asked again at %v; want the answer it left with and no ask again",
				c.UpdateSignalledAt, c.UpdateAskedAgainAt)
		}
	})
}
