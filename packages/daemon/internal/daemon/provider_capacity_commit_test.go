package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProviderCapacityCountsTheCommittedThirdReceiptAfterItsReplyIsLost(t *testing.T) {
	const interval = 7500 * time.Millisecond
	r := newPacingLive(t, time.Now().Add(-time.Minute))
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
	// The daemon stamps its stop in the store before the test context closes the proxy.
	defer r.d.stop()
	awaitCapacityLiveAdmissions(t, r, 2, 1)
	testwait.Eventually(t, "one started claim", func() bool { return len(r.rt.launches()) == 1 })
	r.clock.advanceTo(r.origin.Add(interval))
	testwait.Eventually(t, "two started claims", func() bool { return len(r.rt.launches()) == 2 })
	first := connect(r.token(keys[0], claim.RoleArchitect), 0)
	second := connect(r.token(keys[1], claim.RoleArchitect), 1)
	first.start(1)
	first.end(1, 429)
	second.start(1)
	second.end(1, 529)
	if readCapacityLiveHold(t, r) != nil {
		t.Fatal("a hold already exists after only two refusals")
	}
	first.start(2)
	first.state("")
	testwait.Eventually(t, "first claim is idle after turn two", func() bool {
		m, ok := r.supervisor().Machine(first.token)
		return ok && m.Claim().State == supervise.StateIdle
	})
	end := turnEnd(first.generation, first.session, first.turn(2), 2)
	end.End.At = r.clock.Now()
	end.End.Reason = "failed"
	end.End.Error = &shimwire.LauncherTurnError{Code: "429", Message: "provider refused capacity"}
	const insertEnd = "insert into taskway_turn_ends"
	defer fault.Refuse(false)
	aborted := fault.Cut(insertEnd, testdb.CutBeforeCommit)
	first.send(end)
	answer, ok := first.receive().(shimwire.LauncherTurnEndedAnswer)
	testdb.Met(t, aborted)
	if !ok || answer.ID != end.ID || answer.Error == "" {
		t.Fatal("the aborted third receipt was not refused")
	}
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), "select count(*) from taskway_turn_ends where session = $1 and turn = $2",
		end.Session, end.End.Turn).Scan(&count); err != nil || count != 0 || readCapacityLiveHold(t, r) != nil {
		t.Fatal("the aborted third receipt wrote a row or opened a hold")
	}
	fired := fault.Cut(insertEnd, testdb.CutAfterCommitRefusing)
	first.send(end)
	answer, ok = first.receive().(shimwire.LauncherTurnEndedAnswer)
	testdb.Met(t, fired)
	if !ok || answer.ID != end.ID || !strings.Contains(answer.Error, pg.ErrCommitOutcomeUnknown.Error()) {
		t.Fatal("the committed third receipt did not return an unknown commit outcome")
	}
	first.checkSaved(end)
	if strings.Contains(r.logs.String(), `"msg":"provider capacity hold began"`) {
		t.Fatal("a hold opened before the commit outcome was known")
	}
	r.clock.advanceTo(r.clock.Now().Add(time.Second))
	fault.Refuse(false)
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"a hold after the committed third receipt's outcome was resolved without replay", func() bool {
			return readCapacityLiveHold(t, r) != nil
		})
	first.sendEnd(end)
	first.checkSaved(end)
	hold := readCapacityLiveHold(t, r)
	if hold == nil || !hold.Until.Equal(end.End.At.Add(2*time.Minute)) {
		t.Fatal("the recovered hold does not use the original receipt time")
	}
	checkCapacityLiveWitness(t, hold.Cause, []*capacityLiveLauncher{first, second, first}, []int{429, 529, 429}, end.End.At)
	testwait.Eventually(t, "one hold transition logged after recovering the original receipt", func() bool {
		return strings.Count(r.logs.String(), `"msg":"provider capacity hold began"`) == 1
	})
}
