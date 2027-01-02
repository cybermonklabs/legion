//go:build testhooks

package closes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// TestStopFanOutLocksRecipientsWithTheStoppedIssue is review finding B2 at f16ced5b: a stop locked
// the stopped issue R first and each recipient C one at a time after it, while a concurrent writer
// that holds C and then asks for R in the owner lock order waits on the stop. Here C sorts before R.
// The writer holds C; the stop must wait on C, holding nothing, so the writer can then take R. At
// f16ced5b the stop holds R and waits on C, and the writer's lock of R times out (SQLSTATE 55P03).
// The stop then completes and notifies C once.
func TestStopFanOutLocksRecipientsWithTheStoppedIssue(t *testing.T) {
	t.Parallel()
	rig, child, root := stopLockOrderPair(t)
	putUnderForStopLockTest(t, rig, child, root)
	ctx := t.Context()

	holder, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		t.Fatalf("bound the concurrent writer's lock waits: %v", err)
	}
	if err := store.LockOwner(ctx, holder, store.IssueOwner(child)); err != nil {
		t.Fatalf("hold the first owner %s: %v", child, err)
	}
	request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+root,
		map[string]string{"status": "backlog"}, "", ""), apitest.BrokerTestPerson).WithContext(ctx)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- rig.Serve(request) }()
	waitForStopPatch(t, holder, responses)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(root)); err != nil {
		t.Fatalf("concurrent writer holding %s could not lock %s in owner order while the stop waited: %v", child, root, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("finish the concurrent write: %v", err)
	}
	stopped := apitest.AwaitResponse(t, responses)
	if stopped.Code != http.StatusOK {
		t.Fatalf("stop %s after the concurrent writer finished: HTTP %d %s", root, stopped.Code, stopped.Body)
	}
	if issue := apitest.DecodeBody[model.Issue](t, stopped); issue.Status != "backlog" {
		t.Fatalf("stop %s left status %q, want backlog", root, issue.Status)
	}
	checkBacklogNotices(t, root, stopNotices(t, rig), stopNoticeCase{
		name: "foreign_child",
		want: map[string]int{child: 1},
	})
}

// TestStopFanOutRefusesARecipientAddedWhileWaitingForItsLocks is the recheck. Every Dispatch writer
// that moves an issue takes the dependency locks a stop holds
// (TestAReparentBetweenAStopsRecheckAndItsCommitLandsAfterTheStop), so the move here is a direct
// update that skips them, the shape of a writer outside those locks. The stop read its recipients
// before it waited on the lock of R, and while it waits an issue is moved under R's child. The stop
// must refuse with 409 PARENT_CONTENDED and notify nobody, rather than lock the new recipient late.
// The stop carries an Idempotency-Key, and its retry under the same key must run again, not replay
// the refusal (request_keys.go storedAnswer; TestAContendedStatusWriteRunsAgainUnderItsKey is the
// same retry of an older PARENT_CONTENDED): it notifies both.
func TestStopFanOutRefusesARecipientAddedWhileWaitingForItsLocks(t *testing.T) {
	t.Parallel()
	rig, root, child := stopLockOrderPair(t)
	putUnderForStopLockTest(t, rig, child, root)
	newDescendant := rig.IssueIn(t, apitest.LegionOtherProject, "", "in_progress", "legion")
	ctx := t.Context()
	holder := holdRowForStopLockTest(t, rig, root)
	stop := func() *http.Request {
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+root,
			map[string]any{"labels": []string{}}, "", ""), apitest.BrokerTestPerson).WithContext(ctx)
		request.Header.Set(contracts.IdempotencyKeyHeader, "stop-"+root)
		return request
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- rig.Serve(stop()) }()
	waitForStopPatch(t, holder, responses)
	if _, err := rig.Database.Pool.Exec(ctx, `update issues set parent_key = $1 where key = $2`, child, newDescendant); err != nil {
		t.Fatalf("move %s under %s outside the dependency locks while the stop waits: %v", newDescendant, child, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the row of %s: %v", root, err)
	}
	refused := apitest.AwaitResponse(t, responses)
	if refused.Code != http.StatusConflict || apitest.RefusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() {
		t.Fatalf("stop %s after %s joined its descendants: HTTP %d %s, want 409 PARENT_CONTENDED",
			root, newDescendant, refused.Code, refused.Body)
	}
	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("refused stop notified %v, want no notices", reachedBy(notices))
	}
	accepted := rig.Serve(stop())
	if accepted.Code != http.StatusOK || apitest.Replayed(accepted) {
		t.Fatalf("retry the stop of %s under the same key: HTTP %d replayed=%v %s, want the stop run again",
			root, accepted.Code, apitest.Replayed(accepted), accepted.Body)
	}
	want := []string{child, newDescendant}
	slices.Sort(want)
	if got := reachedBy(stopNotices(t, rig)); !slices.Equal(got, want) {
		t.Fatalf("successful retry notified %v, want exactly %v", got, want)
	}
}

func TestAStopReadsWhatItStopsAgainAfterItsWait(t *testing.T) {
	t.Parallel()
	unlabelled := map[string]any{"labels": []string{}}
	for _, tc := range []struct {
		name   string
		status string
		label  string
		fields map[string]any
		change func(ctx context.Context, pool *store.Pool, root, child, other string) error
		joined bool
	}{
		{"an issue joined its descendants", "in_progress", "legion", unlabelled, func(ctx context.Context, pool *store.Pool, _, child, other string) error {
			_, err := pool.Exec(ctx, `update issues set parent_key = $1 where key = $2`, child, other)
			return err
		}, true},
		{"it got the legion label", "in_progress", "urgent", unlabelled, func(ctx context.Context, pool *store.Pool, root, _, _ string) error {
			_, err := pool.Exec(ctx, `update issues set labels = array_append(labels, 'legion') where key = $1`, root)
			return err
		}, false},
		{"it left the parked statuses", "backlog", "legion", map[string]any{"status": "icebox"}, func(ctx context.Context, pool *store.Pool, root, _, _ string) error {
			_, err := pool.Exec(ctx, `update issues set status = 'in_progress' where key = $1`, root)
			return err
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{TestHooks: true})
			root := rig.IssueIn(t, apitest.BrokerTestProject, "", tc.status, tc.label)
			child := rig.IssueIn(t, apitest.BrokerTestProject, root, "in_progress", "legion")
			other := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
			holder := holdOwnerForStopLockTest(t, rig, root)
			stops := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				stops <- rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+root,
					tc.fields, "", ""), apitest.BrokerTestPerson).WithContext(t.Context()))
			}()
			waitForStopPatch(t, holder, stops)
			if err := tc.change(t.Context(), rig.Database.Pool, root, child, other); err != nil {
				t.Fatalf("change what the stop of %s stops while it waits: %v", root, err)
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatalf("release the owner of %s: %v", root, err)
			}
			if stopped := apitest.AwaitResponse(t, stops); stopped.Code != http.StatusOK {
				t.Fatalf("stop %s: HTTP %d %s", root, stopped.Code, stopped.Body)
			}
			want := []string{child}
			if tc.joined {
				want = append(want, other)
			}
			slices.Sort(want)
			if got := reachedBy(stopNotices(t, rig)); !slices.Equal(got, want) {
				t.Fatalf("the stop of %s notified %v, want exactly %v", root, got, want)
			}
		})
	}
}

func TestACloseRefusesAWaitingIssueAddedWhileItWaitsForItsLocks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{TestHooks: true})
	blocker := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
	waiting := rig.IssueIn(t, apitest.BrokerTestProject, "", "todo", "legion")
	ctx := t.Context()
	type standing struct {
		status                string
		lastSeq               int64
		events, waitingEvents int
	}
	read := func() standing {
		t.Helper()
		return standing{rig.IssueStatus(t, blocker), rig.LastSeqOf(t, blocker),
			apitest.EventCount(t, rig.Database, blocker), apitest.EventCount(t, rig.Database, waiting)}
	}
	closeBlocker := func() *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+blocker,
			map[string]string{"status": "done"}, "", ""), apitest.BrokerTestPerson).WithContext(ctx)
	}
	before := read()
	holder := holdRowForStopLockTest(t, rig, blocker)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- rig.Serve(closeBlocker()) }()
	waitForStopPatch(t, holder, responses)
	if _, err := holder.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiting, blocker); err != nil {
		t.Fatalf("make %s wait for %s outside the dependency locks while the close waits: %v", waiting, blocker, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the row of %s: %v", blocker, err)
	}
	refused := apitest.AwaitResponse(t, responses)
	want := "the issues that wait for " + blocker + " changed"
	if refused.Code != http.StatusConflict || apitest.RefusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() ||
		!strings.Contains(refused.Body.String(), want) {
		t.Fatalf("close %s after %s began to wait for it: HTTP %d %s, want 409 PARENT_CONTENDED naming %q", blocker, waiting, refused.Code, refused.Body, want)
	}
	if after := read(); after != before {
		t.Fatalf("the refused close left %+v, want %+v", after, before)
	}
	if accepted := rig.Serve(closeBlocker()); accepted.Code != http.StatusOK {
		t.Fatalf("close %s again: HTTP %d %s", blocker, accepted.Code, accepted.Body)
	}
	if got := rig.IssueStatus(t, blocker); got != "done" {
		t.Fatalf("the second close left %s %q, want done", blocker, got)
	}
	if got := apitest.IssueEventCount(t, rig.Database, waiting, model.IssueEligibilityChangedEventType); got != 1 {
		t.Fatalf("the close of %s wrote %d eligibility notices on %s, want 1", blocker, got, waiting)
	}
}

// TestAReparentBetweenAStopsRecheckAndItsCommitLandsAfterTheStop is the review of 2bf6bf08: a label
// removal took no dependency lock, so a reparent of a running issue X under a closed child I of the
// stopped issue R, whose owner the stop does not lock, could land between the stop's recheck of its
// recipients and its commit, and the stop committed with its old recipients: X ran on beneath the
// stopped R with no notice. The test holds the stop in that window: it holds the issues row of R's
// open child C, which the stop first writes with its notice to C, after the recheck. A reparent of X
// under I sent then must queue behind the stop, on the dependency locks every reparent takes, and
// land after it: the stop notifies C alone and X then stands under I. Without the lock the reparent
// lands while the stop is held, and the stop then commits with [C].
func TestAReparentBetweenAStopsRecheckAndItsCommitLandsAfterTheStop(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{TestHooks: true})
	testserver.SeedProject(t, rig.BrokerTokenRig, apitest.LegionOtherProject, "Other")
	root := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
	openChild := rig.IssueIn(t, apitest.BrokerTestProject, root, "in_progress", "legion")
	closedChild := rig.IssueIn(t, apitest.BrokerTestProject, root, "in_progress", "legion")
	rig.MoveAsPerson(t, closedChild, "done")
	running := rig.IssueIn(t, apitest.LegionOtherProject, "", "in_progress", "legion")
	ctx := t.Context()
	rowHolder := holdRowForStopLockTest(t, rig, openChild)
	stops := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		stops <- rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+root,
			map[string]any{"labels": []string{}}, "", ""), apitest.BrokerTestPerson).WithContext(ctx))
	}()
	waitForStopPatch(t, rowHolder, stops)
	var held string
	if err := rig.Database.Pool.QueryRow(ctx, `select coalesce(string_agg(left(regexp_replace(query, '\s+', ' ', 'g'), 160), ' | '), '')
		from pg_stat_activity where application_name = $1 and wait_event_type = 'Lock'`, issuekit.IssuePatchApplicationName).Scan(&held); err != nil {
		t.Fatalf("read the statement the stop waits in: %v", err)
	}
	t.Logf("MEASURED: the stop of %s waits behind the row of %s in: %s", root, openChild, held)
	reparents := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reparents <- rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+running,
			map[string]string{"parent": closedChild}, "", ""), apitest.BrokerTestPerson).WithContext(ctx))
	}()
	moved, landedEarly := storetest.AwaitWriterInMemory(t, rig.Database, "the reparent", reparents)
	if err := rowHolder.Commit(ctx); err != nil {
		t.Fatalf("release the row of %s: %v", openChild, err)
	}
	stopped := apitest.AwaitResponse(t, stops)
	if !landedEarly {
		moved = apitest.AwaitResponse(t, reparents)
	}
	notified := reachedBy(stopNotices(t, rig))
	if landedEarly {
		t.Fatalf("the reparent of %s under %s answered HTTP %d while the stop of %s was held between its recheck and its commit; "+
			"the stop then answered HTTP %d and notified %v, so %s runs on beneath the stopped %s with no notice",
			running, closedChild, moved.Code, root, stopped.Code, notified, running, root)
	}
	if stopped.Code != http.StatusOK {
		t.Fatalf("stop %s: HTTP %d %s", root, stopped.Code, stopped.Body)
	}
	if moved.Code != http.StatusOK {
		t.Fatalf("put %s under %s after the stop: HTTP %d %s", running, closedChild, moved.Code, moved.Body)
	}
	if !slices.Equal(notified, []string{openChild}) {
		t.Fatalf("the stop of %s notified %v, want exactly [%s]: %s moved in after it", root, notified, openChild, running)
	}
	var parent string
	if err := rig.Database.Pool.QueryRow(ctx, `select coalesce(parent_key, '') from issues where key = $1`, running).Scan(&parent); err != nil {
		t.Fatalf("read the parent of %s: %v", running, err)
	}
	if parent != closedChild {
		t.Fatalf("%s stands under %q after the reparent, want %s", running, parent, closedChild)
	}
}

// TestAStopTheWriteDidNotPlanIsRefusedAndItsRetryStops covers the stop the plan before the locks can
// miss: a label list without legion, sent while R carries no legion, is no stop when it is read; a
// concurrent write adds legion before the request locks R, so the write removes it. That stop holds
// neither the dependency locks nor its recipients' owners, so it is refused with 409
// PARENT_CONTENDED and changes nothing; the retry plans it and stops R.
//
// With no open descendant the recheck under the locks finds the recipients the plan read (none), so
// the unplanned-stop refusal is the only one left and the case pins its message. With an open child
// the recheck refuses as well, so that case shows the refusal holds whichever check answers.
func TestAStopTheWriteDidNotPlanIsRefusedAndItsRetryStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		openChild   bool
		wantMessage string
	}{
		{name: "no_open_descendant", wantMessage: "so its stop was not locked"},
		{name: "an_open_child", openChild: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const write = "the unplanned stop"
			trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
				return s.Request == write && strings.HasPrefix(s.SQL, "select labels from issues")
			})
			defer trace.Release()
			rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{TestHooks: true, Tracer: trace, Settle: time.Hour})
			root := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "urgent")
			var want []string
			if tc.openChild {
				want = []string{rig.IssueIn(t, apitest.BrokerTestProject, root, "in_progress", "legion")}
			}
			ctx := t.Context()
			fields := map[string]any{"labels": []string{"urgent"}}
			responses := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				responses <- rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+root, fields, "", ""),
					apitest.BrokerTestPerson).WithContext(apitest.CrossRankMark(ctx, write)))
			}()
			testwait.Receive(t, "the write to read the labels of its issue", trace.Arrived)
			if _, err := rig.Database.Pool.Exec(ctx, `update issues set labels = array_append(labels, 'legion') where key = $1`, root); err != nil {
				t.Fatalf("add legion to %s before the write takes its lock: %v", root, err)
			}
			trace.Release()
			refused := apitest.AwaitResponse(t, responses)
			if refused.Code != http.StatusConflict || apitest.RefusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() ||
				!strings.Contains(refused.Body.String(), tc.wantMessage) {
				t.Fatalf("the unplanned stop of %s: HTTP %d %s, want 409 PARENT_CONTENDED naming %q", root, refused.Code, refused.Body, tc.wantMessage)
			}
			if notices := stopNotices(t, rig); len(notices) != 0 {
				t.Fatalf("the refused stop notified %v, want no notices", reachedBy(notices))
			}
			if labels := issueLabelsForStopLockTest(t, rig, root); !core.CarriesLegionForTest(labels) {
				t.Fatalf("the refused stop left %s with labels %v, want legion kept", root, labels)
			}
			accepted := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+root, fields)
			if accepted.Code != http.StatusOK {
				t.Fatalf("retry the stop of %s: HTTP %d %s", root, accepted.Code, accepted.Body)
			}
			if labels := issueLabelsForStopLockTest(t, rig, root); core.CarriesLegionForTest(labels) {
				t.Fatalf("the retried stop left %s with labels %v, want legion removed", root, labels)
			}
			if got := reachedBy(stopNotices(t, rig)); !slices.Equal(got, want) {
				t.Fatalf("the retried stop of %s notified %v, want exactly %v", root, got, want)
			}
		})
	}
}

func issueLabelsForStopLockTest(t *testing.T, rig *testserver.LegionStatusRig, key string) []string {
	t.Helper()
	var labels []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select labels from issues where key = $1`, key).Scan(&labels); err != nil {
		t.Fatalf("read the labels of %s: %v", key, err)
	}
	return labels
}

func holdOwnerForStopLockTest(t *testing.T, rig *testserver.LegionStatusRig, key string) pgx.Tx {
	t.Helper()
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(key)); err != nil {
		t.Fatalf("hold the owner of %s: %v", key, err)
	}
	return holder
}

func holdRowForStopLockTest(t *testing.T, rig *testserver.LegionStatusRig, key string) pgx.Tx {
	t.Helper()
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select 1 from issues where key = $1 for update`, key); err != nil {
		t.Fatalf("hold the issues row of %s: %v", key, err)
	}
	return holder
}

// stopLockOrderPair makes two issues in two projects and returns them in owner lock order: the first
// sorts before the second (hashtext of the owner lock key, as store.LockOwners orders them).
func stopLockOrderPair(t *testing.T) (*testserver.LegionStatusRig, string, string) {
	t.Helper()
	rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{TestHooks: true})
	testserver.SeedProject(t, rig.BrokerTokenRig, apitest.LegionOtherProject, "Other")
	first := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
	second := rig.IssueIn(t, apitest.LegionOtherProject, "", "in_progress", "legion")
	var firstHash, secondHash int32
	if err := rig.Database.Pool.QueryRow(t.Context(), `select hashtext($1), hashtext($2)`,
		store.IssueOwner(first).LockKey(), store.IssueOwner(second).LockKey()).Scan(&firstHash, &secondHash); err != nil {
		t.Fatalf("read the owner lock order: %v", err)
	}
	if firstHash == secondHash {
		t.Fatalf("the owners of %s and %s share a lock", first, second)
	}
	if firstHash > secondHash {
		first, second = second, first
	}
	return rig, first, second
}

func putUnderForStopLockTest(t *testing.T, rig *testserver.LegionStatusRig, child, root string) {
	t.Helper()
	attached := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"parent": root})
	if attached.Code != http.StatusOK {
		t.Fatalf("put %s under %s: HTTP %d %s", child, root, attached.Code, attached.Body)
	}
}

func waitForStopPatch(t *testing.T, holder pgx.Tx, responses <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the patch backend to block on the held owner lock", "the stop patch", responses, func() (int, bool) {
		waiting, err := storetest.LockWaitersFrom(t.Context(), holder, issuekit.IssuePatchApplicationName, storetest.ConnOf(holder).Config().RuntimeParams["application_name"])
		if err != nil {
			t.Fatalf("read PostgreSQL's lock waiters: %v", err)
		}
		return waiting, waiting == 1
	})
}
