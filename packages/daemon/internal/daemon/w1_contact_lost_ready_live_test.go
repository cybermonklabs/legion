//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestR1LostReadyFirstAnswerLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w1LeaseIsolated(t, false, false)
}

func TestR1LostReadyEveryAnswerLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w1LeaseIsolated(t, true, false)
}

func TestR1LostReadyRestartLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w1LeaseIsolated(t, false, true)
}

func w1LeaseIsolated(t *testing.T, everyReady, restart bool) {
	mode := w1LeaseSelection(t, false)
	row := 1
	if everyReady {
		row = 2
	}
	if restart {
		row = 4
	}
	x := w1LeaseNew(t, mode, fmt.Sprintf("scripts/e2e/daemon-wait-lost-ready-%d.sh", row), "Reply ANSWERED. Call no tool.", false)
	register := x.bootReporters()
	origin := x.firstReady(register, true)
	if everyReady {
		x.policy(x.rt.podUIDFor(x.target), w1LeaseReadyRoute, w1APIDropAnswer)
	}
	if restart {
		x.snapshot("before-real-daemon-restart")
		stopped, serving := x.restartDaemon()
		x.await("the restarted daemon's actual contact boot", time.Minute, func() bool { return x.supervisor != nil && !x.supervisor.deps.ContactBoot.Before(stopped) })
		origin = x.supervisor.deps.ContactBoot
		if origin.Before(stopped) || origin.After(time.Now()) {
			t.Fatalf("actual contact boot %s is outside this real restart, which stopped at %s", origin, stopped)
		}
		x.event("daemon-restarted", map[string]any{"stopped": stopped, "serving": serving, "actual_contact_boot": origin, "boot": x.boots})
		x.snapshot("after-real-daemon-restart")
		x.same()
		if !mode.control {
			leases := x.logs(func(record loggedRecord) bool {
				return record.Message == supervise.ContactLeaseLine && record.Attrs["claim"] == string(x.target) && record.Attrs["action"] == "boot" && record.Attrs["rig_boot"] == float64(x.boots)
			})
			if len(leases) != 1 || !w1CoreParseTime(t, leases[0].Attrs["origin"]).Equal(origin) {
				t.Fatalf("restart did not start the target lease at actual daemon boot: %+v", leases)
			}
		}
	}
	if mode.smoke {
		x.until(time.Now().Add(15*time.Second), "short-isolated-fault", x.liveCheck)
		x.smokeFinish(time.Now())
	} else if mode.control {
		x.until(origin.Add(70*time.Minute), "mutant-first-process-still-running-at-70m", x.liveCheck)
		x.unrenewed(origin)
		x.event("specified-mutant-observed", map[string]any{"row": row, "first_process_running_at": time.Now(), "origin": origin})
	} else {
		x.lapse(origin)
		x.unrenewed(origin)
		x.noCharge(x.reporters...)
		x.policy(x.rt.podUIDFor(x.target), "*", w1APIForward)
		x.apiProxy.set(x.rt.podUIDFor(x.target), w1LeaseReadyRoute, w1APIForward)
		x.awaitReady(x.target)
		if x.claim(x.target).Session != x.original.session {
			t.Fatal("lease lapse relaunched a different session")
		}
	}
	if everyReady && !mode.smoke {
		attempts := x.records(x.target, w1LeaseReadyRoute, origin, time.Now())
		applied := 0
		for _, attempt := range attempts {
			if attempt.Generation == x.original.generation && attempt.UpstreamStatus == http.StatusNoContent && attempt.Answer == "dropped-after-upstream" {
				applied++
			}
		}
		if applied < 3 {
			t.Fatalf("every-ready row forwarded and dropped only %d original-generation answers", applied)
		}
	}
	if x.episodeCount("start") != 0 {
		t.Fatal("an isolated lost-ready path acquired a shared-outage explanation")
	}
	x.finish("isolated-lost-ready-complete")
}

func TestR1LostReadyEpisodesLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1LeaseSelection(t, false)
	if !mode.smoke && (os.Getenv("LEGION_E2E_R1_EPISODES_ISSUE_POD") != "1" || os.Getenv("GITHUB_ACTIONS") == "true") {
		t.Fatal("the full eight-episode case and control require the explicit issue-pod entry, never a hosted row")
	}
	if !mode.smoke {
		guard := 9 * time.Hour
		if mode.control {
			guard = 2 * time.Hour
		}
		if deadline, ok := t.Deadline(); !ok || time.Until(deadline) < guard-time.Minute {
			t.Fatalf("this issue-pod mode requires its %s test guard", guard)
		}
	}
	x := w1LeaseNew(t, mode, "scripts/e2e/daemon-wait-lost-ready-3.sh", "Reply ANSWERED. Call no tool.", false)
	register := x.bootReporters()
	firstReady := x.firstReady(register, true)
	outage := x.interval(50*time.Minute, 100*time.Second)
	recovery := x.interval(2*time.Minute, 40*time.Second)
	firstOutage := time.Time{}
	for episode := 1; episode <= 8; episode++ {
		startCount, endCount := x.episodeCount("start"), x.episodeCount("end")
		x.policy("*", "*", w1APIRefuse)
		for _, token := range x.reporters {
			x.apiProxy.set(x.rt.podUIDFor(token), "*", w1APIRefuse)
		}
		began := time.Now()
		if firstOutage.IsZero() {
			firstOutage = began
		}
		x.event("outage-began", map[string]any{"number": episode, "at": began, "end_not_before": began.Add(outage)})
		if mode.control && !mode.smoke && episode == 2 {
			x.awaitOriginalCharged(began, began.Add(outage), "count-inside-episodes")
			if x.episodeCount("start") <= startCount {
				t.Fatal("the control stopped without a confirmed second shared episode")
			}
			x.event("specified-mutant-observed", "original stopped and charged during second outage")
			x.finish("episode-control-complete")
			return
		}
		x.until(began.Add(outage), fmt.Sprintf("all-pod-outage-%d", episode), x.liveCheck)
		x.awaitEpisode("start", startCount)
		x.unrenewed(firstReady)
		for _, token := range x.reporters {
			x.policy(x.rt.podUIDFor(token), "*", w1APIForward)
		}
		recovered := time.Now()
		x.until(recovered.Add(recovery), fmt.Sprintf("reporter-only-recovery-%d", episode), x.liveCheck)
		x.awaitEpisode("end", endCount)
		for _, token := range x.reporters {
			x.cadence(token, recovered, time.Now())
		}
		for _, attempt := range x.records(x.target, w1LeaseReadyRoute, began, time.Now()) {
			if !attempt.ForwardedAt.IsZero() {
				t.Fatalf("third ready reached the daemon during episode/reporter-only recovery %d: %+v", episode, attempt)
			}
		}
	}
	if !mode.smoke && time.Since(firstOutage) < 416*time.Minute {
		t.Fatal("the complete 416-minute timeline was shortened")
	}
	x.recoverOriginal(time.Now())
	if x.episodeCount("start") != 8 || x.episodeCount("end") != 8 {
		t.Fatalf("expected eight actual shared episodes with recovery evidence, got %d starts and %d ends", x.episodeCount("start"), x.episodeCount("end"))
	}
	x.finish("eight-uninterrupted-episodes-complete")
}

func TestR1LostReadyBeforeReadyThreeHoursLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w1LeaseThreeHours(t, false, false)
}

func TestR1LostReadyBeforeReadyThreeHoursControlLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w1LeaseThreeHours(t, false, true)
}

func TestR1LostReadyAfterReadyThreeHoursLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w1LeaseThreeHours(t, true, false)
}

func TestR1LostReadyAfterReadyThreeHoursControlLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w1LeaseThreeHours(t, true, true)
}

func w1LeaseThreeHours(t *testing.T, afterReady, controlRoot bool) {
	mode := w1LeaseSelection(t, controlRoot)
	if mode.control != controlRoot {
		t.Fatal("the three-hour positive and mutation control have separate hosted roots")
	}
	row := 5
	if afterReady {
		row = 6
	}
	suffix := ""
	if controlRoot {
		suffix = "-control"
	}
	x := w1LeaseNew(t, mode, fmt.Sprintf("scripts/e2e/daemon-wait-lost-ready-%d%s.sh", row, suffix), "Reply ANSWERED. Call no tool.", false)
	register := x.bootReporters()
	var pending *w1APIGate
	if afterReady {
		x.firstReady(register, false)
		x.await("target's successful returned boot and marked contact", paneReady, func() bool { return len(x.reads(x.target, true, time.Time{}, time.Now())) > 0 })
	} else {
		pending = x.apiProxy.armClaim(x.target, x.rt.podUIDFor(x.target), w1LeaseReadyRoute, w1APIRequest, w1APIRefuse)
		x.t.Cleanup(pending.resume)
		register.resume()
		exchange := pending.await(t)
		c := x.snapshot("registered-before-any-ready-applied")
		if !exchange.ForwardedAt.IsZero() || c.LastReady != nil || c.State != string(supervise.StateRegistered) {
			t.Fatalf("before-ready row already applied ready: %+v %+v", exchange, c)
		}
		x.original = x.identity(x.target)
		x.watchdogEnvironment(x.target)
		x.event("original-before-ready", map[string]any{"claim": x.target, "pid": x.original.pane.pid, "start_ticks": x.original.shimTicks,
			"omp_pid": x.original.omp, "omp_start_ticks": x.original.ompTicks, "session": x.original.session,
			"generation": x.original.generation, "incarnation": x.original.pane.locator.Incarnation})
	}
	starts, ends := x.episodeCount("start"), x.episodeCount("end")
	x.policy("*", "*", w1APIRefuse)
	if pending != nil {
		pending.resume()
	}
	began := time.Now()
	end := began.Add(x.interval(3*time.Hour, 100*time.Second))
	charged := false
	check := x.liveCheck
	if mode.control && !mode.smoke {
		check = func() {
			if !x.original.pane.running() && !charged {
				x.await("capped-credit's charged original", time.Minute, func() bool { return x.claim(x.target).Budgets.LaunchFailures > x.initial[x.target].LaunchFailures })
				x.assertOriginalCharged(began, end)
				charged = true
				x.snapshot("capped-credit-original-charged-inside-outage")
			}
		}
	}
	x.until(end, fmt.Sprintf("complete-three-hour-shared-outage-%d", row), check)
	x.awaitEpisode("start", starts)
	if mode.control && !mode.smoke && !charged {
		t.Fatal("the capped-credit control did not stop/retire and charge the original inside the full three-hour outage")
	}
	if !mode.control || mode.smoke {
		if !afterReady {
			for _, attempt := range x.records(x.target, w1LeaseReadyRoute, began, end) {
				if !attempt.ForwardedAt.IsZero() {
					t.Fatal("a ready was forwarded during the before-ready outage")
				}
			}
		}
		x.recoverOriginal(time.Now())
	} else {
		x.policy("*", "*", w1APIForward)
		x.event("specified-mutant-observed", map[string]any{"row": row, "complete_outage": end.Sub(began).String(), "charged_original": charged})
	}
	x.awaitEpisode("end", ends)
	x.finish("three-hour-row-complete")
}

func TestR1LostReadyHealthyIdleLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	mode := w1LeaseSelection(t, false)
	x := w1LeaseNew(t, mode, "scripts/e2e/daemon-wait-lost-ready-7.sh", "Reply ANSWERED. Call no tool.", true)
	appliers := make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	supervising := x.opts.supervising
	x.opts.supervising = func(current *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		supervising(current, apply)
		appliers <- apply
	}
	register := x.bootReporters()
	firstReady := x.firstReady(register, false)
	x.awaitReady(x.target)
	x.await("fourth claim to finish its initial turn and become idle", paneReady, func() bool {
		c := x.claim(x.target)
		return c.State == string(supervise.StateIdle) && c.Pending == nil
	})
	stored, found, err := x.st.ReadClaim(context.Background(), x.target)
	if err != nil || !found || stored.ServingRun() == 0 {
		t.Fatalf("read the fourth claim's served initial task: found=%v err=%v claim=%+v", found, err, stored)
	}
	// The completion is the route's fact (routeFact): the task, the run it serves, whether the claim
	// is the role's own, and the report of the handoff record it names, under a record id of the
	// test's own, as the route writes one and names it.
	handoff := "healthy-idle-" + randomSuffix(t)
	completedAt := time.Now()
	fact, err := routeFact(context.Background(), x.st.Pool(), intake.HandoffComplete{
		Issue: stored.Issue, Role: stored.Role, Claim: x.target,
		Generation: stored.ServingRun(), Entry: stored.ServingEntry(stored.Role),
		Summary: "The initial reply is complete.", HandoffRecord: handoff, HandoffVersion: 1,
		Session: stored.Session,
	})
	if err != nil {
		t.Fatalf("build the fourth claim's completion as the route does: %v", err)
	}
	apply := <-appliers
	result, err := apply(context.Background(), "api", "healthy-idle-completion-"+randomSuffix(t), fact)
	if err != nil || result.Refusal != nil {
		t.Fatalf("complete the fourth claim's initial task through the workflow: result=%+v err=%v", result, err)
	}
	var row record.PhaseRow
	var owed bool
	if err := store.Transact(context.Background(), x.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := x.rig.records.Phases(ctx, tx, stored.Issue)
		if err != nil {
			return err
		}
		runs, err := x.rig.records.EntryRuns(ctx, tx, []string{stored.Issue})
		if err != nil {
			return err
		}
		row, _, _ = record.RoleRowNowRun(rows, runs, stored.Issue, stored.Role)
		issue, err := x.rig.records.Issue(ctx, tx, stored.Issue)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the fourth claim's issue %s is not recorded", stored.Issue)
		}
		owed, err = workflow.PhaseWorkerOwedTurn(ctx, x.rig.records, x.cfg.RepositoryRenames, tx, *issue, issue.Phase, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !row.Completed() || row.Claim != x.target || row.HandoffRecord != handoff || row.HandoffVersion != 1 || row.CompletedAt.Before(completedAt) || owed {
		t.Fatalf("the fourth claim's initial work is not durably complete with nothing owed: row=%+v owed=%v", row, owed)
	}
	x.event("healthy-idle-initial-work-completed", map[string]any{"claim": x.target, "phase": row, "owed": owed})
	from := time.Now()
	if mode.control && !mode.smoke {
		x.apiProxy.set(x.rt.podUIDFor(x.target), w1LeaseRegisterRoute, w1APIRefuse)
		x.lapse(firstReady)
		x.cadenceRequestsOnly(x.target, from, firstReady.Add(time.Hour))
		x.event("specified-mutant-observed", "healthy marked owed reads did not renew and the fourth original process lapsed")
	} else {
		x.until(from.Add(x.interval(2*time.Hour, 70*time.Second)), "healthy-idle-two-hours", func() {
			x.liveCheck()
			if c := x.claim(x.target); c.State != string(supervise.StateIdle) {
				t.Fatalf("the fourth claim did not stay idle: %s", c.State)
			}
		})
		x.cadence(x.target, from, time.Now())
	}
	x.finish("healthy-idle-complete")
}

func (x *w1LeaseRun) cadenceRequestsOnly(token claim.Token, from, until time.Time) {
	x.t.Helper()
	previous := from
	reads := x.reads(token, true, from, until)
	for _, read := range reads {
		if read.RequestedAt.Sub(previous) > 40*time.Second {
			x.t.Fatalf("healthy control %s missed marked contact for %s", token, read.RequestedAt.Sub(previous))
		}
		previous = read.RequestedAt
	}
	if until.Sub(previous) > 40*time.Second {
		x.t.Fatalf("healthy control %s stopped sending marked reads before lapse", token)
	}
}

func (x *w1LeaseRun) assertOriginalCharged(from, until time.Time) {
	x.t.Helper()
	if x.original.pane.running() {
		x.t.Fatal("the control's original process still runs")
	}
	found := false
	for _, record := range x.logs(func(record loggedRecord) bool {
		return record.Attrs["claim"] == string(x.target) && record.Attrs["incarnation"] == x.original.pane.locator.Incarnation &&
			(record.Message == supervise.ContactLapseLine || strings.Contains(record.Message, "; retired its process"))
	}) {
		if !record.at.Before(from) && record.at.Before(until) {
			found = true
			x.event("specified-control-end", record)
		}
	}
	stored, exists, err := x.st.ReadClaim(context.Background(), x.target)
	if !found || err != nil || !exists || stored.Budgets.LaunchFailures <= x.initial[x.target].LaunchFailures ||
		(stored.PendingCause != supervise.CauseDied && stored.PendingCause != supervise.CauseNeverRegistered) {
		x.t.Fatalf("control has no specified original-process end/charge inside its interval: end=%v exists=%v budgets=%+v cause=%s err=%v", found, exists, stored.Budgets, stored.PendingCause, err)
	}
	x.event("specified-control-charge", map[string]any{"claim": x.target, "budgets": stored.Budgets, "pending_cause": stored.PendingCause})
}

func (x *w1LeaseRun) awaitOriginalCharged(from, until time.Time, label string) {
	x.t.Helper()
	nextSnapshot := time.Now()
	for x.original.pane.running() {
		if !time.Now().Before(until) {
			x.t.Fatal("the specified mutation never ended the original process inside its required outage")
		}
		if !time.Now().Before(nextSnapshot) {
			x.snapshot(label)
			nextSnapshot = time.Now().Add(30 * time.Second)
		}
		time.Sleep(time.Second)
	}
	x.await("the control's charged failure", time.Minute, func() bool { return x.claim(x.target).Budgets.LaunchFailures > x.initial[x.target].LaunchFailures })
	x.assertOriginalCharged(from, until)
	x.snapshot(label + "-charged")
}
