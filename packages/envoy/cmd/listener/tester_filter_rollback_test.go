//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTesterARollbackAfterAnUnansweredConsumerReadKeepsASubjectTheFilterAlreadyHeld(t *testing.T) {
	t.Parallel()
	const (
		kept    = "notifications.team.rollback-kept"
		earlier = "notifications.team.rollback-earlier"
		added   = "notifications.team.rollback-added"
	)
	for _, tc := range []struct {
		name           string
		session        string
		unansweredRead bool
		rowWriteFails  bool
	}{
		{name: "the registration's read of its consumer is unanswered before it writes any filter", session: "ses_tester_rollback_unanswered_read", unansweredRead: true},
		{name: "control: the registration widens the filter and its row write fails", session: "ses_tester_rollback_row_write", rowWriteFails: true},
		{name: "control: the registration is answered", session: "ses_tester_rollback_answered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t)
			consumer, ok := bus.SessionConsumerName(tc.session)
			if !ok {
				t.Fatalf("UNKNOWN: %s names no session consumer", tc.session)
			}
			agent := contracts.LegacyAgentSubject(tc.session)
			earlierForms, addedForms := bus.SessionConsumerFilters(nil, []string{earlier}), bus.SessionConsumerFilters(nil, []string{added})
			filters := func() ([]string, error) {
				info, err := rig.consumers.Info(testwait.Context(t), tc.session)
				if err != nil {
					return nil, err
				}
				current := slices.Clone(info.Config.FilterSubjects)
				if info.Config.FilterSubject != "" {
					current = append(current, info.Config.FilterSubject)
				}
				return current, nil
			}
			holdsAll := func(current, forms []string) bool {
				return len(forms) > 0 && !slices.ContainsFunc(forms, func(form string) bool { return !slices.Contains(current, form) })
			}
			holdsAny := func(current, forms []string) bool {
				return slices.ContainsFunc(forms, func(form string) bool { return slices.Contains(current, form) })
			}
			register := func(order uint64, topics ...string) *httptest.ResponseRecorder {
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(orderedRegistration(t, tc.session, order, topics...))))
				return recorder
			}

			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			if first := register(1, kept, earlier); first.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 1 of %s and %s answered %d %s, want 200", kept, earlier, first.Code, first.Body.String())
			}
			warm, _ := rig.storeEvent(t, agent)
			if frames, reached := framesThrough(standIn, warm.EventID, listenerWaitBound(t)); !reached {
				t.Fatalf("UNKNOWN: the warm-up %s on the session's agent subject did not reach the session (frames %v), so its relay is not pulling", warm.EventID, frameEvents(frames))
			}
			// A removal that stores the row and writes no filter leaves earlier on the consumer and off the row, as an earlier failed release leaves a subject.
			if _, err := rig.deps.registry.RemoveOrdered(testwait.Context(t), tc.session, []string{earlier}, 2, store.RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("UNKNOWN: the removal of %s from the row at order 2 failed: %v", earlier, err)
			}
			before, beforeErr := filters()
			row, _, rowErr := rig.deps.registry.FromLeader(testwait.Context(t), tc.session)
			if beforeErr != nil || rowErr != nil || row.InterestOrder != 2 || slices.Contains(row.Topics, earlier) || !slices.Contains(row.Topics, kept) || !holdsAll(before, earlierForms) || holdsAny(before, addedForms) {
				t.Fatalf("UNKNOWN: before the registration at order 3 the leader holds the row at order %d with %v (%v) and the consumer filters on %v (%v), want order 2 with %s and without %s, and a filter that holds %v and none of %v",
					row.InterestOrder, row.Topics, rowErr, before, beforeErr, kept, earlier, earlierForms, addedForms)
			}

			var armed atomic.Bool
			var unansweredReads atomic.Int32
			rig.deps.consumers.consumers.SetInfoFault(func(name string) error {
				if name == consumer && armed.CompareAndSwap(true, false) {
					unansweredReads.Add(1)
					return bus.ErrReconnecting
				}
				return nil
			})
			t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
			rowArmed, rowRefused := failRowWrites(t, rig.deps.registry, tc.session, 3, errors.New("the server failed the write"))
			var widened []string
			var widenedErr error
			// Armed right before the consumer call, the fault meets the first read of the consumer that call makes: its prepare's, before any filter write.
			rig.deps.consumers.beforeRegister = func() { armed.Store(tc.unansweredRead) }
			rig.deps.consumers.afterRegisterFilter = func() { widened, widenedErr = filters() }
			rowArmed.Store(tc.rowWriteFails)
			answer := register(3, kept, earlier, added)
			rowArmed.Store(false)
			armed.Store(false)
			rig.deps.consumers.beforeRegister, rig.deps.consumers.afterRegisterFilter = nil, nil
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			failed := tc.unansweredRead || tc.rowWriteFails

			switch {
			case tc.unansweredRead && (unansweredReads.Load() != 1 || answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), bus.ErrReconnecting.Error())):
				t.Fatalf("UNKNOWN: the registration at order 3 answered %s after %d unanswered reads of its consumer, want a 503 naming %q from the one read of its prepare", outcome, unansweredReads.Load(), bus.ErrReconnecting)
			case tc.rowWriteFails && (rowRefused.Load() == 0 || answer.Code == http.StatusOK || answer.Code == http.StatusConflict):
				t.Fatalf("UNKNOWN: the registration at order 3 answered %s with %d failed row writes, want its row write failed and a failure other than a 409", outcome, rowRefused.Load())
			case tc.rowWriteFails && (widenedErr != nil || !holdsAll(widened, addedForms)):
				t.Fatalf("UNKNOWN: right after its consumer call the registration at order 3 left the filter %v (%v), want %v on it, which that call added", widened, widenedErr, addedForms)
			case !failed && answer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 3 answered %s, want 200", outcome)
			}
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); failed && (err != nil || row.InterestOrder != 2) {
				t.Fatalf("UNKNOWN: after the failed registration at order 3 (answered %s) the leader holds the row at order %d with %v (%v), want order 2", outcome, row.InterestOrder, row.Topics, err)
			}

			after, err := filters()
			if err != nil {
				t.Fatalf("UNKNOWN: the read of the session's consumer after the registration at order 3 failed: %v", err)
			}
			if !holdsAll(after, earlierForms) {
				t.Errorf("after the registration at order 3 answered %s, the session's consumer filters on %v, without %v: the filter held it before that registration (%v), which did not add it, and the registration's rollback removed it",
					outcome, after, earlierForms, before)
			}
			switch {
			case failed && holdsAny(after, addedForms):
				t.Errorf("after the failed registration at order 3 (answered %s), the session's consumer still filters on %v, which only that registration added: its rollback left it (filter %v)", outcome, addedForms, after)
			case !failed && !holdsAll(after, addedForms):
				t.Errorf("after the registration at order 3 answered %s, the session's consumer filters on %v, without %v, which that registration stored", outcome, after, addedForms)
			}

			earlierEvent, _ := rig.storeEvent(t, earlier)
			addedEvent, _ := rig.storeEvent(t, added)
			marker, _ := rig.storeEvent(t, agent)
			frames, reached := framesThrough(standIn, marker.EventID, listenerWaitBound(t))
			if !reached {
				t.Fatalf("UNKNOWN: the marker %s on the session's agent subject, stored after the registration at order 3, did not reach the session (frames %v)", marker.EventID, frameEvents(frames))
			}
			if !framesCarry(frames, earlierEvent.EventID) {
				t.Errorf("after the registration at order 3 answered %s, the message %s on %s, stored after it, did not reach the session before the marker %s (frames %v; the consumer filters on %v): the filter held %s before that registration, which did not add it",
					outcome, earlierEvent.EventID, earlier, marker.EventID, frameEvents(frames), after, earlier)
			}
			switch delivered := framesCarry(frames, addedEvent.EventID); {
			case failed && delivered:
				t.Errorf("after the failed registration at order 3 (answered %s), the message %s on %s, which only that registration added, reached the session before the marker %s (frames %v; the consumer filters on %v)",
					outcome, addedEvent.EventID, added, marker.EventID, frameEvents(frames), after)
			case !failed && !delivered:
				t.Errorf("after the registration at order 3 answered %s, the message %s on %s, which that registration stored, did not reach the session before the marker %s (frames %v; the consumer filters on %v)",
					outcome, addedEvent.EventID, added, marker.EventID, frameEvents(frames), after)
			}
		})
	}
}
