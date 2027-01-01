//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireStoredCommentsOfBothBuilds(t *testing.T, js natsgo.JetStreamContext, head uint64, database *store.Store, issue string, count int, destinations ...commentDestination) {
	t.Helper()
	want, stored := readStoredComments(t, js, head, database, issue, count, destinations...)
	withoutProject := contracts.LegacyDispatchIssueSubject(issue, "comment.created")
	sent := stored[withoutProject]
	if inOrder := slices.DeleteFunc(slices.Clone(want), func(comment string) bool { return !slices.Contains(sent, comment) }); !slices.Equal(sent, inOrder) {
		t.Errorf("%s holds %v, want each comment there once in order %v", withoutProject, sent, inOrder)
	}
	delete(stored, withoutProject)
	requireCommentsOnTheirSubjects(t, want, stored, issue, destinations...)
}

// TestOneIssuesCommentsAreStoredOnceInOrderThroughARollAndItsRollback witnesses writes from
// both builds waiting on the same owner lock before either may commit. At each graceful handover,
// the incoming build also has a write waiting before the outgoing publisher is told to stop.
func TestOneIssuesCommentsAreStoredOnceInOrderThroughARollAndItsRollback(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	conn := testnats.Connect(t, builds.nats)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	previous := builds.startPrevious(t, nil)
	previous.awaitLoggedLine(t, outboxHoldTookLine)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "ORD")
	previous.createProject(t, project, "One issue across a roll")
	issue, _ := previous.createIssueIn(t, project, "Across a roll and its rollback", "")
	session := "ses_" + strings.ToLower(project)
	previous.call(t, http.MethodPatch, "/api/v1/issues/"+issue, fmt.Sprintf(`{"route":"session:%s"}`, session), http.StatusOK)
	waitForEveryEventPublished(t, builds.database)
	head := streamHead(t, js)
	route := commentDestination{session: session}

	written := 0
	beginWrite := func(writer *dispatchProcess) <-chan error {
		written++
		body := fmt.Sprintf(`{"body":"Comment %d."}`, written)
		answered := make(chan error, 1)
		go func() {
			_, err := writer.tryCall(http.MethodPost, "/api/v1/issues/"+issue+"/comments", body, http.StatusCreated)
			answered <- err
		}()
		return answered
	}
	receive := func(answered <-chan error) {
		t.Helper()
		if err := testwait.Receive(t, "the overlapping comment write", answered); err != nil {
			t.Fatalf("write a comment: %v", err)
		}
	}
	handOver := func(from, to *dispatchProcess) {
		t.Helper()
		for range 3 {
			waitForEveryEventPublished(t, builds.database)
			held := lockIssue(t, builds.database, issue)
			first, second := beginWrite(from), beginWrite(to)
			storetest.WaitForLockWaiters(t, held, 2)
			if err := held.Rollback(t.Context()); err != nil {
				t.Fatalf("let both builds commit their overlapping writes: %v", err)
			}
			receive(first)
			receive(second)
			select {
			case <-from.Exited:
				t.Fatalf("the outgoing %s exited before both writes committed", builds.buildName(from))
			default:
			}
		}
		waitForEveryEventPublished(t, builds.database)
		requireStoredCommentsOfBothBuilds(t, js, head, builds.database, issue, written, route)
		requireFaultCompatibility(t, builds.database, issue)

		held := lockIssue(t, builds.database, issue)
		answer := beginWrite(to)
		storetest.WaitForLockWaiters(t, held, 1)
		from.Terminate(t)
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatalf("let the incoming build commit while the publisher stops: %v", err)
		}
		receive(answer)
		from.WaitExit(t, "SIGTERM")
		to.awaitLoggedLine(t, outboxHoldTookLine)
		written++
		commentEvent(t, builds, to, issue, fmt.Sprintf("Comment %d.", written))
		waitForEveryEventPublished(t, builds.database)
		requireStoredCommentsOfBothBuilds(t, js, head, builds.database, issue, written, route)
		requireFaultCompatibility(t, builds.database, issue)
	}
	handOver(previous, current)
	handOver(current, builds.startPrevious(t, nil))
}
