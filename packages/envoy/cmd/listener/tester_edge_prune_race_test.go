//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdPruneAtStanding holds the first prune pass (pruneEdgeInterests) that reads rig's
// repository clock: the pass reads it in standing, after its read of the session's admission (of)
// and before it asks whether a registration of the session is pending (registering). reached
// closes there, and the pass resumes once release is called, which the test's end also does. The
// clock is changed right after admissionServe, whose tick orders the refresh loop's reads of it
// before the change; the loop reads it again only after another tick, which no caller sends.
func holdPruneAtStanding(t *testing.T, rig *edgeRig) (<-chan struct{}, func()) {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	armed := &atomic.Bool{}
	armed.Store(true)
	now := rig.reader.now
	rig.reader.now = func() time.Time {
		if inPrunePass() && armed.CompareAndSwap(true, false) {
			close(reached)
			<-resume
		}
		return now()
	}
	return reached, release
}

func inPrunePass() bool {
	callers := make([]uintptr, 64)
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".pruneEdgeInterests") {
			return true
		}
		if !more {
			return false
		}
	}
}

// Witness for item 12 of the reviewer's pass at b3ffc563 (project_scope.go:862-864: the edge
// prune reads the session's admission and then, in another lock, whether a registration is
// pending, and its removal carries order 0). Schedule: on an edge listener serving INFRA and PRIV
// whose repository answers are complete (PRIV holds acme/pub and acme/two, INFRA holds acme/priv),
// a session registered at order 4 under a PRIV token is admitted to PRIV. A registration at order
// 5 under an INFRA and PRIV token adds the GitHub topic of acme/priv and is held right after its
// row write lands (INFRA pending). Once the listener's copy holds that row, a prune pass lists it,
// reads the admission (PRIV) and is held in standing (holdPruneAtStanding). The registration is
// released and answers 200, its admission settled (INFRA and PRIV, nothing pending); then the pass
// resumes. The leader's row must still hold acme/priv's topic, and an acme/priv event stored then
// must reach the session before a marker stored after it. At b3ffc563 the pass judges the row by
// PRIV, finds no registration pending and removes the topic. Controls: the registration settles
// before the pass starts; the pass ends while the registration stays pending.
func TestTesterTheEdgePruneKeepsARepositoryWhoseRegistrationSettledBetweenItsReads(t *testing.T) {
	t.Parallel()
	const privIssues, privRepo = "notifications.dispatch.issue.PRIV.>", "notifications.github.acme.priv.>"
	const settlesBetween, settledBefore, pendingThrough = "settles between", "settled before", "pending through"
	for _, tc := range []struct {
		name     string
		session  string
		schedule string
	}{
		{name: "the registration settles after the prune pass read the admission and before it asked whether a registration is pending", session: "ses_tester_prune_settles_between", schedule: settlesBetween},
		{name: "control: the registration settles before the prune pass starts", session: "ses_tester_prune_settled_before", schedule: settledBefore},
		{name: "control: the prune pass ends while the registration stays pending", session: "ses_tester_prune_pending_through", schedule: pendingThrough},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			admissionServe(t, rig, "INFRA", "PRIV")
			pruneReached, resumePrune := holdPruneAtStanding(t, rig)
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			requireStatus(t, rig.call(t, http.MethodPost, rig.projectsToken(tc.session, "priv", "PRIV"), "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssues)),
				http.StatusOK, "the registration at order 4 under a PRIV token")
			warmSession(t, rig, standIn, tc.session)
			wide, body := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV"), orderedRegistration(t, tc.session, 5, privIssues, privRepo)
			admission := func() string {
				projects, pending, _, admitted := rig.deps.consumers.admissions.heldOf(tc.session)
				return fmt.Sprintf("admitted %t to %v, pending %v (staged %t)", admitted, slices.Sorted(slices.Values(projects)), slices.Sorted(slices.Values(pending)), pending != nil)
			}
			startPrune := func() <-chan struct{} {
				pruned := make(chan struct{})
				go func() {
					defer close(pruned)
					pruneEdgeInterests(context.Background(), rig.deps, "test-machine")
				}()
				select {
				case <-pruneReached:
				case <-pruned:
					t.Fatalf("UNKNOWN: the prune pass ended without reading the repository answers of the session's admission (%s), so it was never held after its read of the admission", admission())
				case <-time.After(listenerWaitBound(t)):
					t.Fatalf("UNKNOWN: the prune pass did not read the repository answers of the session's admission within %s (%s)", listenerWaitBound(t), admission())
				}
				return pruned
			}
			holdRegistration := func() (func(), <-chan *httptest.ResponseRecorder) {
				reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 5, wide, body)
				awaitHold(t, reached, answered, "the registration at order 5 under an INFRA and PRIV token adding acme/priv's GitHub topic")
				testwait.Eventually(t, "UNKNOWN where it never does: the listener's copy of the session's row to hold "+privRepo+" after the registration at order 5 wrote it", func() bool {
					row, held := rig.deps.registry.Cached(tc.session)
					return held && slices.Contains(row.Topics, privRepo)
				})
				return release, answered
			}
			const pendingAdmission, settledAdmission = "admitted true to [PRIV], pending [INFRA] (staged true)", "admitted true to [INFRA PRIV], pending [] (staged false)"
			var answer *httptest.ResponseRecorder
			switch tc.schedule {
			case settlesBetween:
				release, answered := holdRegistration()
				pruned := startPrune()
				if held := admission(); held != pendingAdmission {
					t.Fatalf("UNKNOWN: while the prune pass was held after its read of the admission, the edge holds the session %s, want %s", held, pendingAdmission)
				}
				release()
				answer = testwait.Receive(t, "the answer of the registration at order 5", answered)
				if settled := admission(); answer.Code != http.StatusOK || settled != settledAdmission {
					t.Fatalf("UNKNOWN: the registration at order 5 released while the prune pass was held answered %d %s and the edge then holds the session %s, want 200 and %s: the registration did not settle between the pass's reads",
						answer.Code, strings.TrimSpace(answer.Body.String()), settled, settledAdmission)
				}
				resumePrune()
				testwait.Receive(t, "the end of the prune pass", pruned)
			case settledBefore:
				answer = rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", body)
				pruned := startPrune()
				resumePrune()
				testwait.Receive(t, "the end of the prune pass", pruned)
			case pendingThrough:
				release, answered := holdRegistration()
				pruned := startPrune()
				resumePrune()
				testwait.Receive(t, "the end of the prune pass", pruned)
				release()
				answer = testwait.Receive(t, "the answer of the registration at order 5", answered)
			}
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if answer.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 5 under an INFRA and PRIV token answered %s, want 200 (schedule: %s)", outcome, tc.schedule)
			}
			row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's row from the leader: %v", tc.session, err)
			}
			event := rig.storeGithubEvent(t, "acme/priv", "pr.1")
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			frames := receiveThrough(t, standIn, marker.EventID)
			filters := "unread"
			if info, err := rig.consumers.Info(testwait.Context(t), tc.session); err == nil {
				filters = fmt.Sprint(info.Config.FilterSubjects)
			}
			if !slices.Contains(row.Topics, privRepo) {
				t.Errorf("after the registration at order 5 under an INFRA and PRIV token answered %s (schedule: %s; the edge holds the session %s), the leader's row of the session holds %v at order %d, without %s: the edge prune removed a topic of the settled admission's project, judging the row by the admission it read before the registration settled",
					outcome, tc.schedule, admission(), row.Topics, row.InterestOrder, privRepo)
			}
			if !framesCarry(frames, event.EventID) {
				t.Errorf("after the registration at order 5 under an INFRA and PRIV token answered %s (schedule: %s), acme/priv's GitHub event %s did not reach the session before the marker stored after it (frames %v; the consumer filters on %s): the session lost the mail of INFRA's repository, which its settled admission holds",
					outcome, tc.schedule, event.EventID, frameEvents(frames), filters)
			}
		})
	}
}
