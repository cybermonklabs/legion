package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *priorityWakeRig) observeOutside(c supervise.Claim) {
	r.t.Helper()
	m, _ := r.sup.Machine(c.Token)
	if err := m.Handle(r.t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now(), EndReading: runtime.PodEndNotOurs,
	}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *priorityWakeRig) boots() []supervise.Claim {
	r.t.Helper()
	r.sup.stop()

	r.st = outboxTreeStore(r.t, r.pool)
	claims, err := snapshotClaims(r.t.Context(), r.st, "legion")
	if err != nil {
		r.t.Fatal(err)
	}
	r.open()
	unfinished, err := r.sup.restore(r.t.Context(), claims)
	if err != nil {
		r.t.Fatal(err)
	}
	s := supervision{supervisor: r.sup, log: quietLogger()}
	if refused := s.launchUnfinished(r.t.Context(), waitingLaunches(unfinished), recordedDeaths(claims)...); len(refused) != 0 {
		r.t.Fatalf("boot relaunches refused: %v", refused)
	}
	return claims
}

func (r *priorityWakeRig) wantQueueLines(want map[claim.Token]string) {
	r.t.Helper()
	for token, queue := range want {
		if line, ok := wakeLineOf(r.t, r.logged, token); !ok || line["queue"] != queue {
			r.t.Fatalf("the relaunch of %s wrote %v; want the %s queue", token, line, queue)
		}
	}
}

func TestADeathRelaunchGoesAheadOfRelaunchesAfterEndsFromOutsideThePod(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	var outside []claim.Token
	for range 4 {
		c := r.seed(supervise.StateWorking)
		r.observeOutside(c)
		outside = append(outside, c.Token)
	}
	dead := r.seed(supervise.StateWorking)
	r.observe(dead, false)
	launches := r.run(5)
	wantWakeOrder(t, launches, append([]claim.Token{dead.Token}, outside...))
	if !launches[0].at.Equal(wakeOrigin.Add(testWakeInterval)) {
		t.Fatalf("charged relaunch ran at %s; want the earliest held turn", launches[0].at)
	}
	want := map[claim.Token]string{dead.Token: "message"}
	for _, token := range outside {
		want[token] = "other"
		if m, _ := r.sup.Machine(token); m.Claim().Budgets != (supervise.Budgets{}) {
			t.Fatalf("the relaunch after the end from outside the pod of %s left budgets %+v; want nothing charged", token, m.Claim().Budgets)
		}
	}
	r.wantQueueLines(want)
}

func TestARestartPlacesTheRelaunchAfterAnEndFromOutsideThePodInTheSecondQueue(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	early := r.start(pods.WakeChecks)
	outside := r.seed(supervise.StateWorking)
	r.observeOutside(outside)
	late := r.start(pods.WakeChecks)
	dead := r.seed(supervise.StateWorking)
	r.observe(dead, false)

	claims := r.boots()

	i := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Token == outside.Token })
	if i < 0 {
		t.Fatalf("the boot read no claim %s", outside.Token)
	}
	if c := claims[i]; !c.DeathCharged || !c.EndedWork.FromOutside || c.EndedWork.Generation != c.Generation {
		t.Fatalf("the store holds %s decided %v with the record %+v at generation %d; want the end decided from outside the pod",
			c.Token, c.DeathCharged, c.EndedWork, c.Generation)
	}
	second := []claim.Token{early.Token, outside.Token, late.Token}
	slices.Sort(second)
	wantWakeOrder(t, r.run(4), append([]claim.Token{dead.Token}, second...))
	r.wantQueueLines(map[claim.Token]string{dead.Token: "message", early.Token: "other", outside.Token: "other", late.Token: "other"})
}
