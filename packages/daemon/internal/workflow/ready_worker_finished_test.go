package workflow

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

const finishedSession = "ses"

var resumeRuleIssue = record.Issue{Key: entryIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
	Tree: entryIssue, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}

func testerAtEntry(t *testing.T, pool *pgxpool.Pool, given int64) claim.Token {
	t.Helper()
	seedIssue(t, pool, resumeRuleIssue)
	seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
	token := seedPhaseWorker(t, pool, entryIssue, claim.RoleTester, "")
	seedEntryRow(t, pool, claim.RoleTester, token)
	seedGivenEntry(t, pool, token, given)
	return token
}

func recordTaskFinished(t *testing.T, pool *pgxpool.Pool, token claim.Token) *supervise.Claim {
	t.Helper()
	st := releaseStore(t, pool)
	c, found, err := st.ReadClaim(t.Context(), token)
	if err != nil || !found {
		t.Fatalf("read claim %s: %+v, %v", token, c, err)
	}
	c.TaskWritten, c.TaskTaken, c.TaskFinished, c.TaskFinishedSession = 2, 2, 2, c.Session
	if err := st.PutClaim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	return &c
}

func readyTester(t *testing.T, pool *pgxpool.Pool, engine *Engine, launch int) {
	t.Helper()
	claimReady(t, pool, engine, entryIssue, claim.RoleTester, launch)
}

func oneWorkerStart(t *testing.T, pool *pgxpool.Pool, key, origin string) record.SuperviseRequest {
	t.Helper()
	starts := superviseRowsOf(t, pool, key, "start")
	if len(starts) != 1 {
		t.Fatalf("%s: starts = %+v, want one", key, starts)
	}
	assertStartOrigin(t, pool, key, origin)
	return starts[0]
}

func TestReadyWorkerTaskWritesNothingForAFinishedClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	token := testerAtEntry(t, pool, seededEntry)
	recordTaskFinished(t, pool, token)
	log := new(testlog.Buffer)
	e := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(log, nil)))
	readyTester(t, pool, e, 2)
	if got := superviseRowsOf(t, pool, entryIssue, "start"); len(got) != 0 {
		t.Fatalf("the ready of a finished claim queued %+v, want no start", got)
	}
	for _, part := range []string{"a ready worker that finished its last task in this session is given nothing", "claim=" + string(token), "task=2", "session=" + finishedSession} {
		if !strings.Contains(log.String(), part) {
			t.Errorf("the ready's log does not contain %q: %s", part, log.String())
		}
	}
}

func TestReadyWorkerTaskGivesAClaimNeverWrittenATaskItsResumeTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	testerAtEntry(t, pool, seededEntry)
	readyTester(t, pool, testEngine(config.DesignGateRootIssues, nil), 2)
	if start := oneWorkerStart(t, pool, entryIssue, supervise.OriginResume); !start.ResumeTask || start.Task == "" {
		t.Fatalf("start = %+v, want a resume task", start)
	}
}

func TestReadyWorkerTaskGivesAFreshSessionItsResumeTask(t *testing.T) {
	t.Parallel()
	testReplacementResume(t, nil)
}

func TestReadyWorkerTaskGivesAnAbandonedSessionReplacedItsResumeTask(t *testing.T) {
	t.Parallel()
	testReplacementResume(t, &supervise.AbandonedSession{Session: finishedSession, SessionFile: "/sessions/ses.jsonl", Why: "the session file is gone"})
}

func testReplacementResume(t *testing.T, abandoned *supervise.AbandonedSession) {
	t.Helper()
	pool := migratedPool(t)
	token := testerAtEntry(t, pool, seededEntry)
	c := recordTaskFinished(t, pool, token)
	c.Session, c.SessionFile = "ses-replacement", "/sessions/replacement.jsonl"
	if abandoned != nil {
		c.Abandoned = *abandoned
	}
	if err := releaseStore(t, pool).PutClaim(t.Context(), *c); err != nil {
		t.Fatal(err)
	}
	readyTester(t, pool, testEngine(config.DesignGateRootIssues, nil), 2)
	if start := oneWorkerStart(t, pool, entryIssue, supervise.OriginResume); !start.ResumeTask || start.Task == "" {
		t.Fatalf("start = %+v, want a resume task", start)
	}
}

func TestReadyWorkerTaskStillWritesAPhaseStartAndAWakeTaskOnce(t *testing.T) {
	t.Parallel()
	t.Run("a phase start", func(t *testing.T) {
		pool := migratedPool(t)
		token := testerAtEntry(t, pool, seededEntry-1)
		recordTaskFinished(t, pool, token)
		e := testEngine(config.DesignGateRootIssues, nil)
		readyTester(t, pool, e, 2)
		readyTester(t, pool, e, 3)
		if start := oneWorkerStart(t, pool, entryIssue, supervise.OriginPhaseStart); start.Task != seededEntryTask || start.Entry != seededEntry {
			t.Fatalf("start = %+v, want the owed entry's task", start)
		}
	})
	t.Run("a wake task", func(t *testing.T) {
		rig := newWakeRig(t)
		token := wakeToken(t, claim.RoleImplementer)
		recordTaskFinished(t, rig.pool, token)
		rig.apply("settled", settlement("head1", "build"))
		start := oneWorkerStart(t, rig.pool, entryIssue, supervise.OriginWake)
		if _, err := rig.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, entryIssue); err != nil {
			t.Fatal(err)
		}
		st := releaseStore(t, rig.pool)
		if err := st.PutDelivery(t.Context(), token, supervise.Delivery{ID: "outbox:1", Task: start.Task, Number: 3, Origin: supervise.OriginWake, QueuedAt: wakeAt}); err != nil {
			t.Fatal(err)
		}
		rig.apply("ready", intake.ClaimReady{Issue: entryIssue, Role: claim.RoleImplementer, Launch: 2})
		if starts := superviseRowsOf(t, rig.pool, entryIssue, "start"); len(starts) != 0 {
			t.Fatalf("ready while the wake is pending queued %+v", starts)
		}
	})
}

func bootTester(t *testing.T, pool *pgxpool.Pool, e *Engine) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, e, admissionStub{}); err != nil {
		t.Fatal(err)
	}
}

func TestBootedResumesAFinishedClaimWithNoTask(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		name := "the finished session"
		if fresh {
			name = "a new session"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			token := testerAtEntry(t, pool, seededEntry)
			c := recordTaskFinished(t, pool, token)
			c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByDaemon
			origin := ""
			if fresh {
				c.Session, c.SessionFile, origin = "ses-new", "/sessions/new.jsonl", supervise.OriginResume
			}
			if err := releaseStore(t, pool).PutClaim(t.Context(), *c); err != nil {
				t.Fatal(err)
			}
			bootTester(t, pool, testEngine(config.DesignGateRootIssues, nil))
			start := oneWorkerStart(t, pool, entryIssue, origin)
			if start.Role != claim.RoleTester || !start.RuleResume || start.Phase != phase.Testing || start.Entry != 0 ||
				(start.Task != "") != fresh || start.ResumeTask != fresh || start.NeedsSlot != fresh {
				t.Fatalf("boot start in %s = %+v", name, start)
			}
		})
	}
}

func TestReadyWorkerAndBootedResumeAfterForgettingAnUnfinishedSession(t *testing.T) {
	t.Parallel()
	for _, atBoot := range []bool{false, true} {
		name := "ready"
		if atBoot {
			name = "boot"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			token := testerAtEntry(t, pool, seededEntry)
			st := releaseStore(t, pool)
			c, found, err := st.ReadClaim(t.Context(), token)
			if err != nil || !found {
				t.Fatalf("read claim %s: %+v, %v", token, c, err)
			}
			c.TaskWritten = 1
			c.Session, c.SessionFile = "", ""
			if atBoot {
				c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByDaemon
			}
			if err := st.PutClaim(t.Context(), c); err != nil {
				t.Fatal(err)
			}

			e := testEngine(config.DesignGateRootIssues, nil)
			if atBoot {
				bootTester(t, pool, e)
			} else {
				readyTester(t, pool, e, 2)
			}
			start := oneWorkerStart(t, pool, entryIssue, supervise.OriginResume)
			if !start.ResumeTask || start.Task == "" || start.RuleResume != atBoot {
				t.Fatalf("start = %+v, want a resume task (rule resume: %t)", start, atBoot)
			}
		})
	}
}

func TestWaitingWorkerSilenceRepairWritesOriginSilenceInBothBranches(t *testing.T) {
	t.Parallel()
	for _, given := range []int64{silenceEntry - 1, silenceEntry} {
		name := "behind its entry"
		if given == silenceEntry {
			name = "level with its entry"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			rec := aSilentTester()
			rec.given = given
			issue := seedSilence(t, pool, rec)
			recordTaskFinished(t, pool, silenceToken(t, claim.RoleTester))
			e := testEngine(config.DesignGateRootIssues, nil)
			if err := applySilence(t, pool, e, aSilenceOf(claim.RoleTester, 1)); err != nil {
				t.Fatal(err)
			}
			start := oneWorkerStart(t, pool, issue.Key, supervise.OriginSilence)
			wantEntry, wantTask := int64(silenceEntry), silenceEntryTask
			if given == silenceEntry {
				wantEntry, wantTask = 0, phaseResumeTask(t, pool, e, issue.Key)
			}
			if start.Task != wantTask || start.Entry != wantEntry || start.ResumeTask != (given == silenceEntry) {
				t.Fatalf("silence start = %+v, want task %q at entry %d", start, wantTask, wantEntry)
			}
		})
	}
}

// startTold starts role's worker of issue on the first scope of its run (firstScope), told task as
// written (record.WaitedStart.StartTask).
func startTold(ctx context.Context, tx pgx.Tx, e *Engine, issue record.Issue, role claim.Role, task string) error {
	s, err := firstScope(ctx, tx, e, issue)
	if err != nil {
		return err
	}
	return e.start(ctx, tx, s, role, record.WaitedStart{StartTask: task})
}
