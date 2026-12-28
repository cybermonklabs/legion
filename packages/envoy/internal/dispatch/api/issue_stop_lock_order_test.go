package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

	holder, err := rig.database.Pool.Begin(ctx)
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
	request := withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+root,
		map[string]string{"status": "backlog"}, "", ""), brokerTestPerson).WithContext(ctx)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- rig.serve(request) }()
	waitForStopPatch(t, holder, responses)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(root)); err != nil {
		t.Fatalf("concurrent writer holding %s could not lock %s in owner order while the stop waited: %v", child, root, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("finish the concurrent write: %v", err)
	}
	stopped := awaitResponse(t, responses)
	if stopped.Code != http.StatusOK {
		t.Fatalf("stop %s after the concurrent writer finished: HTTP %d %s", root, stopped.Code, stopped.Body)
	}
	if issue := decodeBody[model.Issue](t, stopped); issue.Status != "backlog" {
		t.Fatalf("stop %s left status %q, want backlog", root, issue.Status)
	}
	checkBacklogNotices(t, root, stopNotices(t, rig), stopNoticeCase{
		name: "foreign_child",
		want: map[string]int{child: 1},
	})
}

// TestStopFanOutRefusesARecipientAddedWhileWaitingForItsLocks is the recheck: the stop read its
// recipients before it waited on the lock of R, and while it waits an issue is moved under R's child.
// The stop must refuse with 409 PARENT_CONTENDED and notify nobody, rather than lock the new
// recipient late; the retry, with nothing waiting, notifies both.
func TestStopFanOutRefusesARecipientAddedWhileWaitingForItsLocks(t *testing.T) {
	t.Parallel()
	rig, root, child := stopLockOrderPair(t)
	putUnderForStopLockTest(t, rig, child, root)
	newDescendant := rig.issueIn(t, legionOtherProject, "", "in_progress", "legion")
	ctx := t.Context()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(root)); err != nil {
		t.Fatalf("hold the first owner %s: %v", root, err)
	}
	fields := map[string]any{"labels": []string{}}
	responses := make(chan *httptest.ResponseRecorder, 1)
	request := withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+root, fields, "", ""), brokerTestPerson).WithContext(ctx)
	go func() { responses <- rig.serve(request) }()
	waitForStopPatch(t, holder, responses)

	reparentCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reparent := withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+newDescendant,
		map[string]string{"parent": child}, "", ""), brokerTestPerson).WithContext(reparentCtx)
	if attached := rig.serve(reparent); attached.Code != http.StatusOK {
		t.Fatalf("put %s under %s while the stop waits: HTTP %d %s", newDescendant, child, attached.Code, attached.Body)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the first owner: %v", err)
	}
	refused := awaitResponse(t, responses)
	if refused.Code != http.StatusConflict || refusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() {
		t.Fatalf("stop %s after %s joined its descendants: HTTP %d %s, want 409 PARENT_CONTENDED",
			root, newDescendant, refused.Code, refused.Body)
	}
	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("refused stop notified %v, want no notices", reachedBy(notices))
	}
	accepted := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, fields)
	if accepted.Code != http.StatusOK {
		t.Fatalf("retry the stop of %s: HTTP %d %s", root, accepted.Code, accepted.Body)
	}
	want := []string{child, newDescendant}
	slices.Sort(want)
	if got := reachedBy(stopNotices(t, rig)); !slices.Equal(got, want) {
		t.Fatalf("successful retry notified %v, want exactly %v", got, want)
	}
}

// stopLockOrderPair makes two issues in two projects and returns them in owner lock order: the first
// sorts before the second (hashtext of the owner lock key, as store.LockOwners orders them).
func stopLockOrderPair(t *testing.T) (*legionStatusRig, string, string) {
	t.Helper()
	rig := newLegionStatusRigOn(t, testServerOptions{testHooks: true})
	seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
	first := rig.issueIn(t, brokerTestProject, "", "in_progress", "legion")
	second := rig.issueIn(t, legionOtherProject, "", "in_progress", "legion")
	var firstHash, secondHash int32
	if err := rig.database.Pool.QueryRow(t.Context(), `select hashtext($1), hashtext($2)`,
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

func putUnderForStopLockTest(t *testing.T, rig *legionStatusRig, child, root string) {
	t.Helper()
	attached := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"parent": root})
	if attached.Code != http.StatusOK {
		t.Fatalf("put %s under %s: HTTP %d %s", child, root, attached.Code, attached.Body)
	}
}

func waitForStopPatch(t *testing.T, holder pgx.Tx, responses <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the patch backend to block on the held owner lock", "the stop patch", responses, func() (int, bool) {
		waiting, err := storetest.LockWaitersFrom(t.Context(), holder, IssuePatchApplicationName)
		if err != nil {
			t.Fatalf("read PostgreSQL's lock waiters: %v", err)
		}
		return waiting, waiting == 1
	})
}
