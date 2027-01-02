package daemon

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALauncherTurnEndTakesTheCapacityReceiptOnlyForTheStatus429Or529(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		ended    shimwire.LauncherTurnEnded
		code     string
		capacity bool
	}{
		{name: "a 429 of the present run", ended: turnEnd(8, "ses-8", "turn-1", 1), code: "429", capacity: true},
		{name: "a first 529 of generation 7 while 8 runs", ended: turnEnd(7, "ses-7", "turn-7", 3), code: "529", capacity: true},
		{name: "a first 429 of a conversation that the launcher dropped", ended: turnEnd(8, "ses-dropped", "turn-d", 1), code: "429", capacity: true},
		{name: "a 503", ended: turnEnd(8, "ses-8", "turn-2", 2), code: "503"},
		{name: "a 500", ended: turnEnd(8, "ses-8", "turn-7", 7), code: "500"},
		{name: "a capacity label", ended: turnEnd(8, "ses-8", "turn-3", 3), code: "rate_limit"},
		{name: "a protocol code", ended: turnEnd(8, "ses-8", "turn-4", 4), code: "acp_429"},
		{name: "a 429 with a leading zero", ended: turnEnd(8, "ses-8", "turn-5", 5), code: "0429"},
		{name: "a 529 with a sign", ended: turnEnd(8, "ses-8", "turn-6", 6), code: "+529"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorder := &endRecorder{}
			runs, token := turnEndRuns(t, recorder, at)
			var mu sync.Mutex
			var receipts []savedEnd
			runs.useCapacityTurnEnds(func(_ context.Context, owner claim.Token, ended shimwire.LauncherTurnEnded, received time.Time) (bool, error) {
				mu.Lock()
				defer mu.Unlock()
				receipts = append(receipts, savedEnd{owner, ended, received})
				return true, nil
			})
			ended := tc.ended
			ended.End.Reason = "failed"
			ended.End.Error = &shimwire.LauncherTurnError{Code: tc.code, Message: "the provider refused the request"}
			if err := runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
				t.Fatalf("the failed end with the code %q = %v, want it saved and answered", tc.code, err)
			}
			mu.Lock()
			defer mu.Unlock()
			ordinary := recorder.ends()
			counted := len(receipts) == 1 && receipts[0].token == token && receipts[0].ended.End.Turn == ended.End.Turn && receipts[0].at.Equal(at)
			if tc.capacity && (!counted || len(ordinary) != 0) || !tc.capacity && (len(receipts) != 0 || len(ordinary) != 1) {
				t.Fatalf("the failed end with the code %q went to the capacity receipt as %+v and to the ordinary save as %+v; "+
					"want it saved once, as a capacity receipt at %s: %t", tc.code, receipts, ordinary, at, tc.capacity)
			}
		})
	}
}

func TestAStoredCapacityRefusalCountsAtItsStoredReceiptTimeWhenStorageCrossesTheMinute(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost bool
	}{
		{name: "a slow commit"},
		{name: "a commit whose reply is lost", lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const (
				interval  = 7500 * time.Millisecond
				insertEnd = "insert into taskway_turn_ends"
			)
			r := newPacingLive(t, time.Now().Add(-3*time.Minute))
			through, fault := testdb.CommitFaults(t, r.cfg.PostgresDSN)
			r.cfg.PostgresDSN = through
			r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 2, 8, 1
			r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
			r.o.githubAPI = admissionIssuesGitHub(t)
			keys := []string{r.key(1), r.key(2)}
			for _, key := range keys {
				r.board.show(key, "todo")
			}
			connect := providerCapacityLaunchers(t, r, keys)()
			defer r.d.stop()
			awaitCapacityLiveAdmissions(t, r, 2, 1)
			testwait.Eventually(t, "one started claim", func() bool { return len(r.rt.launches()) == 1 })
			r.clock.advanceTo(r.origin.Add(interval))
			testwait.Eventually(t, "two started claims", func() bool { return len(r.rt.launches()) == 2 })
			first := connect(r.token(keys[0], claim.RoleArchitect), 0)
			second := connect(r.token(keys[1], claim.RoleArchitect), 1)
			first.start(1)
			first.end(1, 429)
			first.start(2)
			second.start(1)
			second.end(1, 529)
			second.start(2)
			window := r.clock.Now()
			r.clock.advanceTo(window.Add(59 * time.Second))
			received := r.clock.Now()
			first.state("")
			testwait.Eventually(t, "first claim is idle after turn two", func() bool {
				m, ok := r.supervisor().Machine(first.token)
				return ok && m.Claim().State == supervise.StateIdle
			})
			end := turnEnd(first.generation, first.session, first.turn(2), 2)
			end.End.At = received.Add(-30 * time.Second)
			end.End.Reason = "failed"
			end.End.Error = &shimwire.LauncherTurnError{Code: "429", Message: "provider refused capacity"}
			defer fault.Refuse(false)
			if tc.lost {
				fired := fault.Cut(insertEnd, testdb.CutAfterCommitRefusing)
				first.send(end)
				answer, ok := first.receive().(shimwire.LauncherTurnEndedAnswer)
				testdb.Met(t, fired)
				if !ok || answer.ID != end.ID || !strings.Contains(answer.Error, pg.ErrCommitOutcomeUnknown.Error()) {
					t.Fatalf("the committed third receipt answered %+v, want an unknown commit outcome", answer)
				}
				r.clock.advanceTo(window.Add(61 * time.Second))
				fault.Refuse(false)
			} else {
				held := fault.HoldReply(insertEnd, 2*time.Second)
				first.send(end)
				testdb.Met(t, held)
				r.clock.advanceTo(window.Add(61 * time.Second))
				if answer, ok := first.receive().(shimwire.LauncherTurnEndedAnswer); !ok || answer.ID != end.ID || answer.Error != "" {
					t.Fatalf("the slowly committed third receipt answered %+v, want it saved", answer)
				}
			}
			var recorded time.Time
			if err := r.st.Pool().QueryRow(t.Context(), "select recorded_at from taskway_turn_ends where session = $1 and turn = $2",
				end.Session, end.End.Turn).Scan(&recorded); err != nil || !recorded.Equal(received) {
				t.Fatalf("the third receipt was stored at %s (%v), want the time %s at which the daemon received it", recorded, err, received)
			}
			until := received.Add(2 * time.Minute)
			cause := []capacityLiveRefusal{
				{Claim: string(first.token), Status: 429, At: window},
				{Claim: string(second.token), Status: 529, At: window},
				{Claim: string(first.token), Status: 429, At: received},
			}
			var hold *capacityLiveHold
			if !testwait.Holds(testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll, func() bool {
				hold = readCapacityLiveHold(t, r)
				return hold != nil && hold.Until.Equal(until) && sameCapacityLiveCause(hold.Cause, cause)
			}) {
				t.Fatalf("at +%s after the first two refusals, the hold is %+v; want the deadline %s and the cause %+v, "+
					"from the receipt time that the daemon stored", r.clock.Now().Sub(window), hold, until, cause)
			}
		})
	}
}
