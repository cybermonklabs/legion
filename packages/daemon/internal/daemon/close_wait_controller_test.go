package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type closeWaitClock struct{ hourClock }

func (c *closeWaitClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	if d == tasksRigLoadSettle {
		return time.AfterFunc(d, f)
	}
	return c.hourClock.AfterFunc(d, f)
}

type closeWaitPods struct{ *releaseRuntime }

func (p closeWaitPods) IssueSandbox(issue string) (string, bool) {
	uid, read := p.IssuePod(issue)
	return uid, read && uid != ""
}

func (p closeWaitPods) ReleaseIssue(ctx context.Context, issue, pod string, authorize func(context.Context) (bool, error), writing func(context.Context) error) (bool, error) {
	released, err := p.releaseRuntime.ReleaseIssue(ctx, issue, pod, authorize, writing)
	if released {
		p.ScriptIssuePod(issue, "")
	}
	return released, err
}

func TestAMergedIssueWaitsForItsCheckWithoutWakingItsOwner(t *testing.T) {
	t.Parallel()
	run, wait := subtestsAtOnce(t)
	for _, tt := range []struct {
		name       string
		production claim.Role
		unowned    bool
		open       bool
	}{
		{name: "only_the_owner_exits"},
		{name: "no_live_claims", unowned: true},
		{name: "production_check_ended", production: claim.RoleTester},
		{name: "production_check_open", production: claim.RoleTester, open: true},
	} {
		run(tt.name, func(t *testing.T) {
			mergedIssueWaitsForCheck(t, tt.production, tt.unowned, tt.open)
		})
	}
	wait()
}

func mergedIssueWaitsForCheck(t *testing.T, production claim.Role, unowned, open bool) {
	t.Helper()
	clock := &closeWaitClock{}
	ticks := make(chan time.Time)
	var rig *doneByChecksRig
	r := newDoneByChecksRigWith(t, doneByChecksOptions{
		production: production,
		issues: []doneByChecksIssueSpec{
			{title: "Widgets wait for their check", verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
			{title: "Gadgets wait for their check", verification: doneByChecksVerification, number: doneByChecksGadgetsPull, head: doneByChecksGadgetsHead},
		},
		beforeBoot: func(r *doneByChecksRig, issues []madeIssue) {
			rig = r
			r.clock = clock
			for _, issue := range issues {
				var documents []struct{ ID, Slug string }
				r.person(http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts", nil, http.StatusOK, &documents)
				idx := slices.IndexFunc(documents, func(doc struct{ ID, Slug string }) bool { return doc.Slug == "verification-md" })
				if idx < 0 || documents[idx].ID == "" {
					t.Fatalf("%s has no Verification document to approve", issue.Key)
				}
				var review struct {
					State   string
					Version int
				}
				r.person(http.MethodPost, "/api/v1/artifacts/"+documents[idx].ID+"/reviews",
					map[string]string{"state": "approved"}, http.StatusCreated, &review)
				if review.State != "approved" || review.Version != 1 {
					t.Fatalf("%s's Verification review = %+v, want approved at version 1", issue.Key, review)
				}
			}
			r.cfg.Runtime = kubernetesConfig(t, r.cfg.EnvoyURL).Runtime
			r.cfg.ProductionCheckBound = 90 * time.Minute
			if open {
				r.cfg.ProductionCheckBound = 5 * 24 * time.Hour
			}
			r.cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 60}
			recordOutboxWrites(t, r.st.Pool())
		},
		tune: func(o *overrides) {
			pods := closeWaitPods{&releaseRuntime{Runtime: rig.rt, image: runtime.PodImageConfigured}}
			for _, issue := range rig.issues {
				pods.ScriptIssuePod(issue.key, "pod-"+issue.key)
			}
			o.runtime = fakeRuntime(pods, rig.built).runtime
			o.podLoadSettle = tasksRigLoadSettle
			o.controllerTicks, o.idleTick, o.outboxSweep = ticks, 250*time.Millisecond, 100*time.Millisecond
			o.entrySweep = time.Hour
		},
	})
	ctx := testwait.Context(t)
	pool := r.st.Pool()
	bringDue := func(issue string, kinds ...string) {
		if _, err := pool.Exec(ctx, `update outbox set next_at = now()
			where issue = $1 and kind = any($2) and attempts = 0 and lease_token = ''
			and next_at > now() and next_at <= $3`, issue, kinds, clock.Now()); err != nil {
			t.Fatalf("bring %s's %v writes due on the outbox's wall clock: %v", issue, kinds, err)
		}
	}
	reportListener := func() {
		at := clock.Now()
		id := fmt.Sprintf("close-wait-listener-%d", at.UnixMilli())
		result, err := r.apply(ctx, "envoy", id, intake.ListenerWake{Kind: intake.ListenerWakeReady, At: at, Report: id})
		if err != nil || result.Refusal != nil {
			t.Fatalf("the listener readiness report was not applied: %+v, %v", result, err)
		}
	}
	reportListener()
	m, n := r.issues[0].key, r.issues[1].key
	var dispatchNotices, launchMark int
	daemonNoticeCount := func(issue string) int {
		t.Helper()
		posted, err := r.daemonNotices(issue)
		if err != nil {
			t.Fatal(err)
		}
		return len(posted)
	}
	var wake time.Time
	merge := func(issue string, pull int, head, commit string) time.Time {
		r.on(issue)
		r.walkToMerging(pull, head)
		mergedAt, status, body := r.mergeAndComplete(pull, commit)
		if issue == m {
			launchMark = len(r.rt.Calls())
		}
		row := r.issueRow(issue)
		if row.Phase != phase.Verifying {
			t.Fatalf("%s after merge: phase %s, want verifying while %s has no pass", issue, row.Phase, doneByChecksCheck)
		}
		if status != http.StatusOK {
			t.Fatalf("the merger's completion of %s after its merge = %d %s, want 200", issue, status, body)
		}
		if row.Merge.MergedAt.IsZero() {
			t.Fatalf("the daemon stored no GitHub merge time for %s", issue)
		}
		r.awaitCloseRead(issue, "the merge", mergedAt, noResultAtMerge(doneByChecksCheck, commit))
		testwait.Eventually(t, "Dispatch to mark the merged issue testing", func() bool {
			status, err := r.dispatchStatus(issue)
			return err == nil && status == "testing"
		})
		return row.Merge.MergedAt
	}
	mAt := merge(m, doneByChecksPull, stepRecordsHead, doneByChecksMergeCommit)
	nAt := merge(n, doneByChecksGadgetsPull, doneByChecksGadgetsHead, doneByChecksGadgetsMerge)
	endOwner := func(issue string) {
		owner := r.claims[r.tokenOf(issue, claim.RoleArchitect)]
		held := r.d.claim(owner.token)
		if held.Session != owner.session || held.Locator == nil {
			t.Fatalf("the owner of %s must have its registered session and process before it ends: %+v", issue, held)
		}
		exit := claim.ExitRequest{ClaimToken: owner.token, SessionID: owner.session, Secret: owner.secret,
			Generation: held.Generation, Reason: "The owner ended its session"}
		if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
			t.Fatalf("the exit of %s's owner = %d %s, want 204", issue, status, body)
		}
		owner.disconnect()
		testwait.Eventually(t, "the owner of "+issue+" to stop by its own exit", func() bool {
			stopped := r.d.claim(owner.token)
			return stopped.State == string(supervise.StateSuspended) && stopped.SuspendedBy == string(supervise.SuspendedByExit) && stopped.Locator == nil
		})
	}
	if production != "" {
		r.on(n)
		checker := r.worker(production)
		opened, lookID, _ := r.lookOf(checker, 1, stepRecordsWait)
		r.reportLook(checker, opened, 1, lookID, "pass", nil)
		checker.endTurn()

		r.on(m)
		checker = r.worker(production)
		opened, lookID, _ = r.lookOf(checker, 1, stepRecordsWait)
		check := readProductionCheck(t, pool, r.records, m)
		if open {
			wake = clock.Now().Add(84 * time.Hour).Truncate(time.Second)
			r.reportLook(checker, opened, 1, lookID, "pending", &wake)
			checker.endTurn()
			if still := readProductionCheck(t, pool, r.records, m); !still.Open() || still.LookOpen {
				t.Fatalf("%s's production check after its first look = %+v, want open between looks", m, still)
			}
		} else {
			r.reportLook(checker, opened, 1, lookID, "pending", &check.BoundAt)
			checker.endTurn()
			clock.pass(check.BoundAt.Sub(clock.Now()))
			reportListener()
			bringDue(m, string(record.OutboxKindCheckBound))
			testwait.Eventually(t, "the bound to open "+m+"'s last look", func() bool {
				last := readProductionCheck(t, pool, r.records, m)
				return last.Looks == 2 && last.LookOpen
			})
			bringDue(m, string(record.OutboxKindSupervise))
			_, lastID, _ := r.lookOf(checker, 2, stepRecordsWait)
			endedAt := r.reportLook(checker, opened, 2, lastID, "pending", nil)
			checker.endTurn()
			if last := readProductionCheck(t, pool, r.records, m); last.Open() || last.Outcome != record.CheckNotRun {
				t.Fatalf("%s's production check after its last look = %+v, want closed not_run", m, last)
			}
			bringDue(m, string(record.OutboxKindCloseRead))
			r.awaitCloseRead(m, "production check end", endedAt, noResultAtMerge(doneByChecksCheck, doneByChecksMergeCommit))
			bringDue(m, string(record.OutboxKindNotice))
		}
		launchMark = len(r.rt.Calls())
	}
	testwait.Eventually(t, "the notice and worker lanes to finish "+m+"'s pre-exit messages", func() bool {
		var drained bool
		if err := pool.QueryRow(ctx, `select not exists (
			select 1 from outbox where (kind = 'notice' and issue = $1)
			or (kind = 'worker_event' and issue = $2
				and payload->'events' @> jsonb_build_array(jsonb_build_object('issue', $1::text)))
		)`, m, r.cfg.Project).Scan(&drained); err != nil {
			t.Fatal(err)
		}
		return drained
	})
	ended := 0
	if production != "" && !open {
		ended = 1
	}
	if got := writtenNotices(t, pool, m, record.CloseWaitNoResultNotice); len(got) != ended {
		t.Fatalf("%s's production-check-end notices = %+v, want %d", m, got, ended)
	}
	noticeMark := len(writtenNotices(t, pool, m, ""))
	if got := writtenNotices(t, pool, m, record.PostMergeCheckOverdueNotice); len(got) != 0 {
		t.Fatalf("%s got an overdue check notice before the boundary: %+v", m, got)
	}
	queuedFor := func() (starts, controller, role, dispatch int) {
		if err := pool.QueryRow(ctx, `select count(*) filter (where kind = $2 and payload->>'op' = 'start'),
			count(*) filter (where kind = $3), count(*) filter (where kind = $4), count(*) filter (where kind = $5)
			from outbox_written where issue = $1`, m, string(record.OutboxKindSupervise), string(record.OutboxKindControllerNotice),
			string(record.OutboxKindRoleMessage), string(record.OutboxKindDispatchMessage)).Scan(&starts, &controller, &role, &dispatch); err != nil {
			t.Fatal(err)
		}
		return starts, controller, role, dispatch
	}
	startsMark, controllerMark, roleMark, dispatchMark := queuedFor()
	dispatchNotices = daemonNoticeCount(m)
	r.notices.mu.Lock()
	messageMark := len(r.notices.accepted)
	r.notices.mu.Unlock()
	endOwner(m)
	if unowned {
		for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
			token := r.tokenOf(m, role)
			held, found, err := r.st.ReadClaim(ctx, token)
			if err != nil {
				t.Fatal(err)
			}
			if found && held.Locator != nil {
				theOperatorStops(t, r.d, token)
			}
		}
	}
	endOwner(n)
	testwait.Eventually(t, "the pod of "+m+" to have the expected claims after the owner's exit", func() bool {
		var live int
		if err := pool.QueryRow(ctx, `select count(*) from claims where issue = $1 and
			(state not in ('failed', 'retired', 'suspended') or locator is not null)`, m).Scan(&live); err != nil {
			t.Fatal(err)
		}
		return (live == 0) == unowned
	})
	candidates, err := r.st.UnownedPods(ctx, r.cfg.Project, r.project, record.OutOfWorkflowStatuses)
	if err != nil || slices.Contains(candidates, m) != unowned {
		t.Fatalf("before the notice can resume the architect: unowned release candidates = %v, %v; want %s included: %t", candidates, err, m, unowned)
	}
	pod, known := r.rt.IssuePod(m)
	if !known || pod == "" {
		t.Fatalf("%s has no pod after the owner ended: %q (read %t)", m, pod, known)
	}
	if r.controllerSession == "" {
		t.Fatal("the project controller never registered")
	}
	points := outboxWrites(t, pool, m, record.OutboxKindCorePoint)
	writtenKinds := func() map[string]int {
		rows, err := pool.Query(ctx, `select kind, count(*) from outbox_written where issue = $1 group by kind`, m)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		kinds := map[string]int{}
		for rows.Next() {
			var kind string
			var count int
			if err := rows.Scan(&kind, &count); err != nil {
				t.Fatal(err)
			}
			kinds[kind] = count
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return kinds
	}
	waitKinds := map[string]bool{string(record.OutboxKindCloseRead): true, string(record.OutboxKindCloseWaitPublish): true,
		string(record.OutboxKindDispatchStatus): true}
	waitKinds[string(record.OutboxKindNotice)] = true
	kindsMark := writtenKinds()
	var statusMark int64
	if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from outbox_written where issue = $1`, m).Scan(&statusMark); err != nil {
		t.Fatal(err)
	}
	classifyWrites := func(resumes int) (int, map[string]int) {
		rejected := make(map[string]int)
		observed := 0
		for kind, count := range writtenKinds() {
			extra := count - kindsMark[kind]
			if extra <= 0 {
				continue
			}
			observed += extra
			if waitKinds[kind] || kind == string(record.OutboxKindRoleHoldersPublish) && extra == 1 && resumes == 1 {
				continue
			}
			rejected[kind] = extra
		}
		return observed, rejected
	}
	architect := r.tokenOf(m, claim.RoleArchitect)
	architectTopic := notify.RoleTopicPrefix + string(architect)
	overdueMessage := noticeSummary(record.PostMergeCheckOverdueNotice, m)
	checkWait := func(when string) int {
		t.Helper()
		if got := outboxWrites(t, pool, m, record.OutboxKindCorePoint); got != points {
			t.Errorf("%s: daemon scheduled obligation points while %s waited: %d new rows", when, m, got-points)
		}
		overdue := 0
		for _, notice := range writtenNotices(t, pool, m, "")[noticeMark:] {
			if notice.Kind == record.PostMergeCheckOverdueNotice && notice.Role == claim.RoleArchitect &&
				strings.Contains(notice.Reason, doneByChecksCheck) {
				overdue++
				continue
			}
			t.Errorf("%s: unexpected notice for %s: %s: %s", when, m, notice.Kind, notice.Reason)
		}
		if overdue != 1 {
			t.Errorf("%s: %s crossed its 24-hour boundary once and queued %d overdue notices, want one", when, m, overdue)
		}
		if starts, controller, role, dispatch := queuedFor(); starts != startsMark || controller != controllerMark || role != roleMark || dispatch != dispatchMark {
			t.Errorf("%s: after its owner's exit the daemon queued for %s %d session starts, %d controller notices, %d role messages and %d Dispatch comments",
				when, m, starts-startsMark, controller-controllerMark, role-roleMark, dispatch-dispatchMark)
		}
		rows, err := pool.Query(ctx, `select payload->>'status' from outbox_written where issue = $1 and kind = $2 and id > $3 order by id`,
			m, string(record.OutboxKindDispatchStatus), statusMark)
		if err != nil {
			t.Fatal(err)
		}
		statuses, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, status := range statuses {
			if status != "testing" {
				t.Errorf("%s: the daemon queued the Dispatch status %q for %s while it waited, want testing", when, status, m)
			}
		}
		r.notices.mu.Lock()
		messages := slices.Clone(r.notices.accepted[messageMark:])
		r.notices.mu.Unlock()
		stateTopic, workerTopic := notify.StateTopic(r.project), notify.WorkerTopic(r.project)
		var sentOverdue, reportedOverdue int
		for _, message := range messages {
			if message.Topic == stateTopic || !strings.Contains(message.Message+message.Payload, m) {
				continue
			}
			if message.Topic == workerTopic {
				if reports, ok := closeWaitWorkerReports(message.Payload, m); ok {
					reportedOverdue += reports
					continue
				}
			}
			if message.Topic == architectTopic && message.Message == overdueMessage {
				sentOverdue++
				continue
			}
			t.Errorf("%s: Envoy got a message about the passive wait for %s: %+v", when, m, message)
		}
		if sentOverdue != 1 {
			t.Errorf("%s: Envoy accepted %d overdue messages to %s, want exactly one", when, sentOverdue, architect)
		}
		if reportedOverdue > 1 {
			t.Errorf("%s: the worker stream reported %d overdue notices for %s, want at most one", when, reportedOverdue, m)
		}
		if got := daemonNoticeCount(m); got != dispatchNotices {
			t.Errorf("%s: Dispatch recorded %d daemon comments for %s, want unchanged at %d", when, got, m, dispatchNotices)
		}
		var resumes int
		for _, call := range r.rt.Calls()[launchMark:] {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == m {
				if call.Method == "Resume" && call.Spec.Claim == architect && resumes == 0 {
					resumes++
					continue
				}
				t.Errorf("%s: the runtime was asked to %s %s while its check waited", when, call.Method, call.Spec.Claim)
			}
		}
		_, rejected := classifyWrites(resumes)
		for kind, count := range rejected {
			t.Errorf("%s: the daemon wrote %d %s rows under %s's key while it waited", when, count, kind, m)
		}
		return resumes
	}

	for day := 1; day <= 3; day++ {
		at := mAt.Add(time.Duration(day) * 24 * time.Hour)
		clock.pass(at.Sub(clock.Now()))
		reportListener()
		before := controllerTicks(t, pool)
		select {
		case ticks <- clock.Now():
		case <-ctx.Done():
			t.Fatal("the running daemon did not take its reconciliation tick")
		}
		testwait.Eventually(t, "the daemon to commit the reconciliation tick", func() bool { return controllerTicks(t, pool) > before })
		bringDue(m, "close_read", "dispatch_message")
		r.awaitCloseRead(m, fmt.Sprintf("the day %d tick", day), at, noResultAtMerge(doneByChecksCheck, doneByChecksMergeCommit))
		if day == 1 && unowned {
			testwait.Eventually(t, "the unowned pod to hold for the pending notice", func() bool {
				hold := r.d.state().Issues[m].PodHold
				return hold != nil && hold.Reason == workflow.IdleHoldUnownedDelivery.String() && !hold.At.Before(at)
			})
			t.Logf("day 1: %s held as %s before the overdue notice was made due", m, workflow.IdleHoldUnownedDelivery)
		}
		bringDue(m, "notice")
		if day == 1 {
			testwait.Eventually(t, "the listener to accept the overdue notice for "+m+"'s architect", func() bool {
				return slices.ContainsFunc(r.notices.acceptedOn(architectTopic), func(message listenerPublish) bool {
					return message.Message == overdueMessage
				})
			})
			t.Logf("day 1: the listener accepted the overdue notice for %s's architect", m)
		}
		if status, err := r.dispatchStatus(m); err != nil || status != "testing" {
			t.Errorf("day %d: Dispatch status of %s = %q, %v; want testing", day, m, status, err)
		}
		state := r.d.state()
		if !slices.ContainsFunc(state.Admission.Held, func(held record.HeldIssue) bool {
			return held.Issue == m && held.Reason == record.HeldCloseWaits
		}) {
			t.Errorf("day %d: %s is missing from admission's close_waits: %+v", day, m, state.Admission.Held)
		}
		if issue := state.Issues[m]; issue.Phase != phase.Verifying || issue.Slot != nil {
			t.Errorf("day %d: %s = %s, want verifying with no slot", day, m, stateOf(issue))
		}
		if got, read := r.rt.IssuePod(m); !read || got != pod {
			t.Errorf("day %d: %s's pod = %q (read %t), want the original running pod %q", day, m, got, read, pod)
		}
		var obligations int
		if err := pool.QueryRow(ctx, `select count(*) from core_live_obligations where issue = $1`, m).Scan(&obligations); err != nil {
			t.Fatal(err)
		}
		if obligations != 0 {
			t.Errorf("day %d: %s has %d live obligations while waiting", day, m, obligations)
		}
		checkWait(fmt.Sprintf("day %d", day))
		if open {
			if c := readProductionCheck(t, pool, r.records, m); !c.Open() || c.LookOpen || c.Looks != 1 || c.WakeAt == nil || !c.WakeAt.Equal(wake) {
				t.Errorf("day %d: %s's production check = %+v, want open between looks after look 1, its next look at %s", day, m, c, wake)
			}
		}
		if t.Failed() {
			return
		}
		var hold *api.PodHoldView
		if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
			hold = r.d.state().Issues[m].PodHold
			return outboxWrites(t, pool, m, record.OutboxKindIssueRelease) > 0 ||
				hold != nil && hold.Reason == workflow.IdleHoldVerifying.String() && !hold.At.Before(at)
		}) {
			t.Fatalf("day %d: no idle pass recorded %s's own verifying hold within %s; its hold is %+v", day, m, stepRecordsWait, hold)
		}
		if got := outboxWrites(t, pool, m, record.OutboxKindIssueRelease); got != 0 {
			t.Fatalf("day %d: release requested for %s's pod: %d rows (its hold then %+v)", day, m, got, hold)
		}
		t.Logf("day %d: %s status, held row, pod %q, launches, notices and obligations read", day, m, pod)

		if day == 1 {
			clock.pass(nAt.Add(24*time.Hour + 10*time.Minute).Sub(clock.Now()))
			r.on(n)
			result := r.record("pass", doneByChecksGadgetsMerge)
			r.awaitResultFact(result)
			bringDue(n, "close_read", "close_wait_publish", "notice")
			r.awaitIssue(n, "the pass after one day and ten minutes", inPhase(phase.Done))
			bringDue(n, "close_wait_publish", "dispatch_status", "notice")
			testwait.Eventually(t, "Dispatch to show the issue with the pass as done", func() bool {
				status, err := r.dispatchStatus(n)
				return err == nil && status == "done"
			})
			t.Logf("%s closed after Dispatch recorded its pass: %s", n, result)
		}
	}
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		var due int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and next_at <= now()`, m).Scan(&due); err != nil {
			t.Fatal(err)
		}
		return due == 0
	}) {
		t.Fatalf("after day 3: %s's due outbox rows did not finish within %s", m, stepRecordsWait)
	}
	resumes := checkWait("after day 3")
	if t.Failed() {
		return
	}
	captured := mustOutboxRow(t, m, record.MessagePost{Body: "Unexpected outbox write control."}, clock.Now().Add(time.Hour))
	enqueueOutbox(t, pool, r.records, captured)
	observed, rejected := classifyWrites(resumes)
	if len(rejected) != 1 || rejected[string(record.OutboxKindDispatchMessage)] != 1 {
		t.Fatalf("injected outbox write: observed %d rows, want exactly the injected Dispatch message rejected, got %v", observed, rejected)
	}
	t.Logf("injected outbox write: %d rows observed, %d allowed, 1 rejected (%s)", observed, observed-1, record.OutboxKindDispatchMessage)
}

func closeWaitWorkerReports(payload, issue string) (int, bool) {
	var message record.WorkerEvent
	if json.Unmarshal([]byte(payload), &message) != nil {
		return 0, false
	}
	seen, overdue := false, 0
	for _, event := range message.Events {
		if event.Issue != issue {
			continue
		}
		seen = true
		switch {
		case event.Kind == workerevent.End:
		case event.Kind == workerevent.Notice && event.Role == string(claim.RoleArchitect) &&
			event.Notice == string(record.PostMergeCheckOverdueNotice):
			overdue++
		default:
			return 0, false
		}
	}
	return overdue, seen
}
