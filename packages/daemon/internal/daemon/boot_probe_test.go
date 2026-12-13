package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func TestAPendingImageProbeKeepsIntakeCurrentAndHoldsItsEffectsUntilItPasses(t *testing.T) {
	t.Parallel()
	r := newImageProbeRig(t)
	r.stopFirstBoot()
	r.seedProbeClaims()
	r.publishProbeEvents()
	b := r.launchProbeBoot(false, func(o *overrides) { o.restoreBeforeVerdict = true })
	shim := r.startProbeShim(r.bootToken)
	r.holdProbe(b, shim, false)
	b.gate.letGo()
	r.awaitServing(b)
	verdict := b.gate.verdictAt()
	r.requireProbeAcknowledgements(verdict, true)
	if t.Failed() {
		return
	}
	r.requireProbeEffects(b, "after image verdict")
	testwait.Eventually(t, "the held claim's hello or a retry of it admitted after the verdict", func() bool {
		return slices.ContainsFunc(shim.readings(), func(h imageProbeHello) bool { return h.admitted })
	})
	opened := b.opened.Load()
	if opened == nil {
		t.Fatal("the boot served with its hello gate never opened")
	}
	var due time.Time
	testwait.Eventually(t, "the held claim's registration deadline once its hello was admitted", func() bool {
		if machine, ok := b.sup.Load().Machine(r.heldClaim.Token); ok {
			due = machine.View().RegistrationDue
		}
		return !due.IsZero()
	})
	if due.Before(verdict.Add(imageProbeRegistration)) || due.Before(opened.Add(imageProbeRegistration)) {
		t.Errorf("probe control: registration deadline began before hello admission: claim=%s registration_due=%s verdict=%s hello_gate=%s full_timeout=%s",
			r.heldClaim.Token, probeTime(due), probeTime(verdict), probeTime(*opened), imageProbeRegistration)
	}
	r.watchToTheDeadline(b, due, *opened)
	t.Logf("held claim %s: verdict %s, hello gate %s, registration due %s, watched to %s, hello answers %+v",
		r.heldClaim.Token, probeTime(verdict), probeTime(*opened), probeTime(due), probeTime(time.Now()), shim.readings())
}

func TestARefusedImageProbeKeepsAcknowledgedEffectsForTheNextBoot(t *testing.T) {
	t.Parallel()
	r := newImageProbeRig(t)
	r.stopFirstBoot()
	r.seedProbeClaims()
	r.publishProbeEvents()
	b := r.launchProbeBoot(true)
	shim := r.startProbeShim(r.bootToken)
	r.holdProbe(b, shim, false)
	b.gate.letGo()
	err := testwait.Receive[error](t, "the refused boot's return", b.d.done)
	b.d.stopped.Store(true)
	if !errors.Is(err, imageProbeRefusal) {
		t.Fatalf("the boot whose image probe refused returned %v, want the probe's error %v", err, imageProbeRefusal)
	}
	r.requireJoined(b)
	shim.stop()
	r.requireProbeAcknowledgements(b.gate.verdictAt(), false)
	r.requireNoProbeEffects(b, shim, "refused image verdict", b.gate.verdictAt())
	if t.Failed() {
		return
	}
	r.requireProbeEffects(r.bootPassing(), "after next boot")
}

func TestAStopDuringAPendingImageProbeKeepsAcknowledgedEffectsForTheNextBoot(t *testing.T) {
	t.Parallel()
	r := newImageProbeRig(t)
	r.stopFirstBoot()
	r.seedProbeClaims()
	r.publishProbeEvents()
	b := r.launchProbeBoot(false)
	shim := r.startProbeShim(r.bootToken)
	r.holdProbe(b, shim, true)
	stopped := time.Now()
	b.d.stop()
	r.requireJoined(b)
	if verdict := b.gate.verdictAt(); !verdict.IsZero() {
		t.Fatalf("the stopped boot's image probe was given a verdict at %s", probeTime(verdict))
	}
	shim.stop()
	r.requireProbeAcknowledgements(stopped, false)
	r.requireNoProbeEffects(b, shim, "stop", stopped)
	if t.Failed() {
		return
	}
	r.requireProbeEffects(r.bootPassing(), "after next boot")
}

// The tick must run after attach and before the probe observation is published, so -race exercises
// the capability hook's concurrent read as well as the delayed publication.
func (r *imageProbeRig) holdProbe(b *imageProbeBoot, shim *imageProbeShim, untilAcknowledged bool) {
	r.t.Helper()
	until := r.stopped.Add(imageProbeHold)
	ticksBefore := controllerTicks(r.t, r.st.Pool())
	tickSent, tickRead := false, false
	reported := map[string]bool{}
	poll := time.NewTicker(imageProbePoll)
	defer poll.Stop()
	wait := testwait.Context(r.t)
	for {
		all := r.readAcknowledgements()
		if all && !tickSent {
			r.ticks <- time.Now()
			tickSent = true
		}
		if tickSent && !tickRead && controllerTicks(r.t, r.st.Pool()) > ticksBefore {
			tickRead = r.readTickNotice()
		}
		r.observeProbeBoundary(b, shim, reported)
		if untilAcknowledged && tickRead {
			return
		}
		if !time.Now().Before(until) {
			if all && !tickRead {
				r.t.Fatalf("the controller tick sent once the three events were acknowledged wrote no tick notice before the hold ended at %s", probeTime(until))
			}
			return
		}
		select {
		case <-poll.C:
		case err := <-b.d.done:
			b.d.stopped.Store(true)
			r.t.Fatalf("the boot ended while its image probe was held until %s: %v", probeTime(until), err)
		case <-wait.Done():
			r.t.Fatalf("testwait.Context ended before the image probe's hold to %s", probeTime(until))
		}
	}
}

func (r *imageProbeRig) readTickNotice() bool {
	r.t.Helper()
	var payload []byte
	err := r.st.Pool().QueryRow(r.t.Context(), `select payload from outbox where kind = 'controller_notice'
		and payload->>'kind' = 'tick' order by id desc limit 1`).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var notice record.ControllerNotice
	if err := json.Unmarshal(payload, &notice); err != nil {
		r.t.Fatalf("decode the tick notice %s: %v", payload, err)
	}
	if !slices.Contains(notice.OpenCapabilities, string(capabilities.PoolCapacity)) {
		r.t.Errorf("the tick applied while the image probe was pending names open capabilities %v, want %s among them: no probe has reported",
			notice.OpenCapabilities, capabilities.PoolCapacity)
	}
	r.t.Logf("the controller tick applied while the image probe was pending wrote %s at %s", payload, probeTime(time.Now()))
	return true
}

func (r *imageProbeRig) observeProbeBoundary(b *imageProbeBoot, shim *imageProbeShim, reported map[string]bool) {
	r.t.Helper()
	once := func(kind string, format string, args ...any) {
		r.t.Helper()
		if !reported[kind] {
			reported[kind] = true
			r.t.Errorf(format, args...)
		}
	}
	for _, call := range b.rt.recordedCalls() {
		switch {
		case call.method == "Spawn" || call.method == "Resume":
			once("launch", "probe control: claim launched before image verdict: claim=%s call=%s at=%s stop=%s verdict=%s",
				call.token, call.method, probeTime(call.at), probeTime(r.stopped), probeTime(b.gate.verdictAt()))
		case call.method == "ReconcileOrphans" && cachesRepository(call.cached):
			once("cache", "probe control: repository cache requested before image verdict: repository=%s call=%s at=%s cache_set=%v stop=%s verdict=%s",
				liveRepo, call.method, probeTime(call.at), call.cached, probeTime(r.stopped), probeTime(b.gate.verdictAt()))
		}
	}
	for _, answer := range shim.readings() {
		if answer.admitted {
			once("hello", "probe control: shim hello admitted before image verdict: claim=%s hello_ack=%s attempt=%d stop=%s verdict=%s",
				r.heldClaim.Token, probeTime(answer.at), answer.attempt, probeTime(r.stopped), probeTime(b.gate.verdictAt()))
		}
	}
	sup := b.sup.Load()
	for _, seeded := range r.claimsUnderProbe() {
		if sup != nil {
			if machine, ok := sup.Machine(seeded.Token); ok {
				if due := machine.View().RegistrationDue; !due.IsZero() {
					once("deadline "+string(seeded.Token), "probe control: registration deadline began before hello admission: claim=%s registration_due=%s read_at=%s stop=%s verdict=%s full_timeout=%s",
						seeded.Token, probeTime(due), probeTime(time.Now()), probeTime(r.stopped), probeTime(b.gate.verdictAt()), imageProbeRegistration)
				}
			}
		}
		stored := r.readStoredClaim(seeded.Token)
		if stored.Generation != seeded.Generation || stored.Budgets.LaunchFailures != 0 || len(stored.LaunchFailureTimes) != 0 {
			once("charge "+string(seeded.Token), "probe control: registration deadline began before hello admission: claim=%s charged before image verdict: generation=%d (stored %d) launch_failures=%d charged_at=%v read_at=%s stop=%s verdict=%s full_timeout=%s",
				seeded.Token, stored.Generation, seeded.Generation, stored.Budgets.LaunchFailures, stored.LaunchFailureTimes,
				probeTime(time.Now()), probeTime(r.stopped), probeTime(b.gate.verdictAt()), imageProbeRegistration)
		}
	}
}

func cachesRepository(cached []ghrepo.Repository) bool {
	return slices.ContainsFunc(cached, func(repo ghrepo.Repository) bool { return repo.String() == liveRepo })
}

// Read late acknowledgements too: the consumers-late control must name the exceeded restart bound,
// not merely time out waiting for an acknowledgement.
func (r *imageProbeRig) requireProbeAcknowledgements(boundary time.Time, lateAllowed bool) {
	r.t.Helper()
	if lateAllowed {
		testwait.Eventually(r.t, "the three consumers' acknowledgements once the image verdict was given", r.readAcknowledgements)
	}
	for _, event := range r.events {
		r.t.Logf("%s on %s (stream message %d): stop %s, acknowledged %s, verdict or stop %s",
			event.id, event.consumer, event.seq, probeTime(r.stopped), probeTime(event.ack), probeTime(boundary))
		if event.consumer == "wake" && !event.ack.IsZero() && event.ack.Sub(r.stopped) > 600*time.Second {
			r.t.Errorf("probe control: wake acknowledgement exceeded 600s from stop: claim=%s event=%s stop=%s acknowledged=%s verdict=%s lag=%s",
				r.released.Token, event.id, probeTime(r.stopped), probeTime(event.ack), probeTime(boundary), event.ack.Sub(r.stopped))
		}
		if event.ack.IsZero() || !event.ack.Before(boundary) {
			r.t.Errorf("probe: %s acknowledgement of %s came after the image verdict or stop: stop=%s acknowledged=%s verdict_or_stop=%s",
				event.consumer, event.id, probeTime(r.stopped), probeTime(event.ack), probeTime(boundary))
		}
	}
}

func (r *imageProbeRig) requireJoined(b *imageProbeBoot) {
	r.t.Helper()
	select {
	case <-b.gate.joined:
	default:
		r.t.Error("run returned while its image probe had not returned")
	}
}

func (r *imageProbeRig) requireNoProbeEffects(b *imageProbeBoot, shim *imageProbeShim, end string, at time.Time) {
	r.t.Helper()
	for _, call := range b.rt.recordedCalls() {
		if call.method == "Spawn" || call.method == "Resume" || call.method == "ReconcileOrphans" && cachesRepository(call.cached) {
			r.t.Errorf("the boot that ended at its %s (%s) called %s for claim %q at %s with cache set %v",
				end, probeTime(at), call.method, call.token, probeTime(call.at), call.cached)
		}
	}
	for _, answer := range shim.readings() {
		if answer.admitted {
			r.t.Errorf("the boot that ended at its %s (%s) admitted %s's hello at %s", end, probeTime(at), r.heldClaim.Token, probeTime(answer.at))
		}
	}
}

func (r *imageProbeRig) requireProbeEffects(b *imageProbeBoot, when string) {
	r.t.Helper()
	effect := func(event imageProbeEvent, holds func() bool) {
		r.t.Helper()
		if !testwait.Holds(min(imageProbeEffectWait, testwait.Remaining(r.t)), imageProbePoll, holds) {
			r.t.Fatalf("probe control: acknowledged effect missing %s: event=%s consumer=%s effect=%q acknowledged=%s stop=%s read_at=%s",
				when, event.id, event.consumer, event.effect, probeTime(event.ack), probeTime(r.stopped), probeTime(time.Now()))
		}
	}
	effect(r.events[0], func() bool { return r.recorded(r.dispatch.Key).Title == "the title changed while stopped" })
	effect(r.events[1], func() bool {
		start := r.openImplementerStart(r.implementer.Issue)
		return start.Starts == 2 && start.Run == record.RunOpen && r.admittedHellos(b, r.implementer.Token)
	})
	effect(r.events[2], func() bool { return r.admittedHellos(b, r.released.Token) })
	testwait.Eventually(r.t, "the unfinished launch's relaunch after the verdict", func() bool { return r.admittedHellos(b, r.unfinished.Token) })
	relaunched := []supervise.Claim{r.released, r.implementer, r.unfinished}
	for _, c := range relaunched {
		readyClaim(r.t, b.d, b.rt.Runtime, c.Token)
	}
	testwait.Eventually(r.t, "the events' starts to run", func() bool {
		return r.countSQL(`select count(*) from outbox where issue = any($1::text[]) and kind = 'supervise' and payload->>'op' = 'start'`,
			[]string{r.released.Issue, r.implementer.Issue}) == 0
	})
	if got := r.applies.Load(); got != 1 {
		r.t.Errorf("%s applied %d times across the boots, want once", r.events[0].id, got)
	}
	if got := r.openImplementerStart(r.implementer.Issue); got.Starts != 2 || got.Run != record.RunOpen {
		r.t.Errorf("%s left the implementer's run %+v, want one new open run", r.events[1].id, got)
	}
	if got := r.countSQL(`select count(*) from pod_resumes where issue = $1 and kind = 'role_message'`, r.released.Issue); got != 1 {
		r.t.Errorf("%s took %d resumes of %s, want one", r.events[2].id, got, r.released.Token)
	}
	for _, c := range relaunched {
		if got := len(launchesOf(b.rt.Runtime, c.Token)); got != 1 {
			r.t.Errorf("%s launched %d times once the image passed, want once", c.Token, got)
		}
	}
	for _, c := range r.claimsUnderProbe() {
		if stored := r.readStoredClaim(c.Token); stored.Budgets.LaunchFailures != 0 || len(stored.LaunchFailureTimes) != 0 {
			r.t.Errorf("%s was charged for the image probe's wait: launch_failures=%d charged_at=%v", c.Token, stored.Budgets.LaunchFailures, stored.LaunchFailureTimes)
		}
	}
	if !slices.ContainsFunc(b.rt.recordedCalls(), func(call imageProbeCall) bool {
		return call.method == "ReconcileOrphans" && cachesRepository(call.cached)
	}) {
		r.t.Errorf("the boot after the verdict made no ReconcileOrphans call while its cache set named %s", liveRepo)
	}
}

func (r *imageProbeRig) admittedHellos(b *imageProbeBoot, token claim.Token) bool {
	return b.rt.admittedHellos(token) > 0
}

func (r *imageProbeRig) watchToTheDeadline(b *imageProbeBoot, due, opened time.Time) {
	r.t.Helper()
	poll := time.NewTicker(imageProbePoll)
	defer poll.Stop()
	wait := testwait.Context(r.t)
	for time.Now().Before(due) {
		for _, c := range r.claimsUnderProbe() {
			stored := r.readStoredClaim(c.Token)
			relaunched := c.Token == r.heldClaim.Token && (stored.Generation != c.Generation || len(launchesOf(b.rt.Runtime, c.Token)) != 0)
			if relaunched || stored.Budgets.LaunchFailures != 0 || len(stored.LaunchFailureTimes) != 0 {
				r.t.Errorf("probe control: registration deadline began before hello admission: claim=%s charged or relaunched before the held deadline: generation=%d (seeded %d) launches=%d launch_failures=%d charged_at=%v read_at=%s registration_due=%s verdict=%s hello_gate=%s full_timeout=%s",
					c.Token, stored.Generation, c.Generation, len(launchesOf(b.rt.Runtime, c.Token)), stored.Budgets.LaunchFailures,
					stored.LaunchFailureTimes, probeTime(time.Now()), probeTime(due), probeTime(b.gate.verdictAt()), probeTime(opened), imageProbeRegistration)
				return
			}
		}
		select {
		case <-poll.C:
		case <-wait.Done():
			r.t.Fatalf("testwait.Context ended before the held claim's registration deadline %s", probeTime(due))
		}
	}
}

func TestAMarkStoredBeforeTheMachinesAreBuiltReachesTheRestoredMachine(t *testing.T) {
	t.Parallel()
	r := newImageProbeRig(t)
	r.stopFirstBoot()
	var claims []supervise.Claim
	for n := range 3 {
		key := r.key(n + 1)
		r.seedRoot(r.rootAt(key, phase.Implementing))
		c, _ := r.seedLiveClaim(key, claim.RoleImplementer, 3)
		r.markRelease(c)
		r.finishRelease(c)
		claims = append(claims, c)
	}
	holdStarts := func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindSupervise }
	}
	installed, marksRead := make(chan struct{}), make(chan struct{})
	var install sync.Once
	b := r.launchProbeBoot(false, holdStarts, func(o *overrides) {
		o.beforeRestoreMarks = func(ctx context.Context) {
			install.Do(func() { close(installed) })
			select {
			case <-marksRead:
			case <-ctx.Done():
			case <-r.t.Context().Done():
			}
		}
	})
	earliest := time.Now().UTC().Truncate(time.Millisecond)
	mark := func(n int, at time.Time, when string) {
		t.Helper()
		id := fmt.Sprintf("%s-mark-%d-%d", r.cfg.Project, n, at.UnixMilli())
		r.imageProbeAcknowledged("wake", r.publishRoleWake(claims[n], id, at), "the listener's mark on "+string(claims[n].Token)+" "+when)
	}
	mark(0, earliest, "before any machine exists")
	if sup := b.sup.Load(); sup == nil || len(sup.supervised()) != 0 {
		t.Fatal("the first mark was not committed while the pending probe left every machine unbuilt")
	}
	b.gate.letGo()
	testwait.Receive[struct{}](t, "the last restored member installed", installed)
	mark(1, earliest, "between the install and the read of the standing marks")
	close(marksRead)
	r.awaitServing(b)
	mark(2, earliest, "after the install")
	for n := range claims {
		mark(n, earliest.Add(time.Second), "later than its standing mark")
	}
	carried := func(sup *supervisor, when string) {
		t.Helper()
		for _, c := range claims {
			var view supervise.ClaimView
			testwait.Eventually(t, fmt.Sprintf("%s %s carrying the mark of %s and waking in the message queue", c.Token, when, probeTime(earliest)), func() bool {
				machine, ok := sup.Machine(c.Token)
				if !ok {
					return false
				}
				view = machine.View()
				return view.MessageMarkAt.Equal(earliest) && supervise.WakeQueue(&view.Claim) == wakepace.First
			})
		}
	}
	carried(b.sup.Load(), "restored by the boot")
	b.d.stop()
	next := r.bootPassing(holdStarts)
	carried(next.sup.Load(), "restored after a second stop")
}

func TestAStepEndBeforeTheMachinesAreBuiltNamesTheStoredSession(t *testing.T) {
	t.Parallel()
	r := newImageProbeRig(t)
	r.stopFirstBoot()
	ended, live := r.key(1), r.key(2)
	var claims []supervise.Claim
	for _, key := range []string{ended, live} {
		r.seedRoot(r.rootAt(key, phase.Implementing))
		c, _ := r.seedLiveClaim(key, claim.RoleImplementer, 3)
		r.seedOpenImplementerRun(c)
		if _, err := r.st.HoldSessions(t.Context(), r.project, c.Token, supervise.RecordedHolds(c.Session, c.SessionFile)); err != nil {
			t.Fatal(err)
		}
		claims = append(claims, c)
	}
	finished := claims[0]
	r.execSQL(`update claims set state = 'suspended', suspended_by = 'released', locator = null where token = $1`, string(finished.Token))
	r.execSQL(`update step_starts set start_totals = jsonb_set(start_totals, '{live}', 'false'::jsonb) where issue = $1`, ended)
	r.seed("the ended launch's final totals", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.KeepFinal(ctx, tx, record.LaunchKey{Claim: finished.Token, Generation: finished.Generation}, record.LaunchRead{
			At: time.Now().UTC(), Totals: shimwire.Totals{Read: 1, SetModel: "first/first-model",
				Counts: []shimwire.ModelCount{{Model: "first/first-model", Calls: 7}}}}, "")
	})
	b := r.launchProbeBoot(false)
	for _, c := range claims {
		event := r.issueUpdated(c.Issue, "backlog", 2)
		r.store(event)
		r.imageProbeAcknowledged("dispatch", r.publish(event), "the stop of "+c.Issue+" that ends its implementer's step")
	}
	if sup := b.sup.Load(); sup == nil || len(sup.supervised()) != 0 {
		t.Fatal("the steps did not end while the pending probe left every machine unbuilt")
	}
	for _, c := range claims {
		var payload []byte
		if err := r.st.Pool().QueryRow(t.Context(), `select payload from outbox where issue = $1 and kind = 'step_record'
			and payload->>'agent' = $2 and payload ? 'ended_at' order by id desc limit 1`, c.Issue, string(c.Token)).Scan(&payload); err != nil {
			t.Fatalf("read the end of %s's step: %v", c.Token, err)
		}
		var step record.StepRecord
		if err := json.Unmarshal(payload, &step); err != nil {
			t.Fatalf("decode the end of %s's step %s: %v", c.Token, payload, err)
		}
		if step.Session == nil || *step.Session != c.Session || step.Model != nil {
			t.Errorf("the end of %s's step, written while no machine existed, is %s; want the held session %s and no model", c.Token, payload, c.Session)
		}
		switch c.Token {
		case finished.Token:
			if step.Answers == nil || !slices.Equal(*step.Answers, []record.ModelCalls{{Model: "first/first-model", Calls: 7}}) {
				t.Errorf("the end of %s's step is %s; want the ended launch's stored final totals, 7 calls of first/first-model", c.Token, payload)
			}
		default:
			if step.Answers != nil {
				t.Errorf("the end of %s's step is %s; want its live launch's counts unknown, with no connection to read", c.Token, payload)
			}
		}
	}
}
