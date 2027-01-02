package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ranOutRoot is a root whose architect's admission start the runtime refused three times, so the architect's claim
// failed with its launch budget spent and the daemon asked the root's assignee one question. Every launch of the
// architect stays refused, so each launch after that end counts in launches.
//
// No failure budget ends an architect now (supervise's exhausts): INFRA-3570's hourly hold holds its launch at the
// limit. So the failed claim here is one that a release before the hourly hold ended and stored. The first daemon
// stops with the architect held after its three refused launches. The claim is then stored as that release stored
// it, failed with its launch budget spent and no exhausted_at. A second daemon boots on the store, replays that end
// (replayTerminal), and asks the root's assignee.
type ranOutRoot struct {
	r             *p0StartLive
	clock         *hourClock
	launches      *atomic.Int64
	key           string
	architect     claim.Token
	ended         supervise.Claim
	firstRefusal  time.Time
	questions     string
	hourInRelease *hourInSlotRelease
}

// newRanOutRoot makes the ranOutRoot. Each sequence in took is a re-admission of the root that the stored claim took
// before it ran out, as a claim a release before the hourly hold brought back and that then ran out again.
func newRanOutRoot(t *testing.T, took ...int64) *ranOutRoot {
	t.Helper()
	r := &p0StartLive{liveProof: newLiveProofOn(t, workflowNATS(t)), logs: &syncBuffer{}}
	r.cfg.AdmissionCap = 1
	o := &ranOutRoot{r: r, clock: &hourClock{}, launches: &atomic.Int64{}}
	o.hourInRelease = &hourInSlotRelease{clock: o.clock}
	var refusals sync.Mutex
	rt := fake.NewRuntime()
	rt.InPod = true
	rt.OnSpawn = func(context.Context) error {
		o.launches.Add(1)
		refusals.Lock()
		if o.firstRefusal.IsZero() {
			o.firstRefusal = o.clock.Now()
		}
		refusals.Unlock()
		return errors.New("the runtime refuses this launch")
	}
	opts := fakeRuntime(rt, &built{})
	opts.clock = o.clock
	// The hour of the failed launches passes on the daemon's clock, and the workflow keeps the real clock. Admission
	// times each of its passes on the workflow's clock, and the owed-pass timer rests twice the work of a cycle of
	// passes before the next owed pass: an hour that passed inside a pass would count as an hour of work and hold the
	// next owed pass back about two hours.
	opts.workflowClock = time.Now
	opts.outboxSweep = 100 * time.Millisecond
	opts.workflowTokens = &workflowTokenRecorder{}
	opts.githubAPI = admissionIssuesGitHub(t)
	opts.storeTracer = o.hourInRelease
	r.d = startDaemonLogging(t, r.cfg, opts, r.log())

	o.key = r.handOver(1, "", p0StartOwnP2)
	architect, err := claim.NewToken(r.project, o.key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	o.architect, o.questions = architect, "/api/v2/issues/"+o.key+"/messages"
	var held supervise.Claim
	testwait.Eventually(t, o.key+"'s architect to be held after its three refused launches", func() bool {
		var found bool
		held, found, err = r.st.ReadClaim(context.Background(), architect)
		return err == nil && found && o.launches.Load() == 3 && !supervise.IsGone(held.State)
	})
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	if held, _, err = r.st.ReadClaim(context.Background(), architect); err != nil || o.launches.Load() != 3 {
		t.Fatalf("premise: %s's architect after the first daemon stopped: %+v, %v, after %d launches, want 3", o.key, held, err,
			o.launches.Load())
	}
	ended := held
	ended.State, ended.Generation, ended.FailureCause = supervise.StateFailed, held.Generation+1, supervise.CauseLaunchRefused
	ended.Failure, ended.FailedAt = "launch failures ran out: the runtime refuses this launch", o.clock.Now()
	for _, seq := range took {
		ended.Readmissions = ended.Readmissions.With(supervise.Readmission{Issue: o.key, Seq: seq})
	}
	if _, err := r.st.PutClaim(context.Background(), ended); err != nil {
		t.Fatalf("store %s's architect as a release before the hourly hold ended it: %v", o.key, err)
	}
	r.d = startDaemonLogging(t, r.cfg, opts, r.log())
	testwait.Eventually(t, o.key+"'s architect to be failed after the boot", func() bool {
		got, found, err := r.st.ReadClaim(context.Background(), architect)
		return err == nil && found && got.State == supervise.StateFailed && got.Generation == ended.Generation
	})
	if o.ended, _, err = r.st.ReadClaim(context.Background(), architect); err != nil {
		t.Fatal(err)
	}
	if o.ended.Failure != "launch failures ran out: the runtime refuses this launch" || o.launches.Load() != 3 {
		t.Fatalf("premise: %s's architect failed with %q after %d launches, want %q after 3",
			o.key, o.ended.Failure, o.launches.Load(), "launch failures ran out: the runtime refuses this launch")
	}
	if !testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool { return len(ranOutQuestionsTo(o.questions)) == 1 }) {
		t.Fatalf("premise: Dispatch took the questions %v about %s's ended claim, want one", ranOutQuestionsTo(o.questions), o.key)
	}
	return o
}

// queue queues the supervise row a producer of the workflow writes, built with the issue as the producer reads it.
func (o *ranOutRoot) queue(t *testing.T, build func(issue record.Issue) record.SuperviseRequest) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), o.r.d.storePool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, o.key)
		if err != nil || issue == nil {
			return errors.Join(err, errors.New("no issue record"))
		}
		row, err := record.NewOutboxRow(o.key, build(*issue), time.Now())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the start of %s: %v", o.key, err)
	}
}

// passTheHour keeps each supervise row of the root due, which passes every outbox backoff and every wait of a row,
// and passes the hour of the failed launches on the daemon's clock, which fires a launch held for them. The workflow
// does not read that clock (newRanOutRoot).
func (o *ranOutRoot) passTheHour(t *testing.T, span time.Duration) {
	t.Helper()
	hourAfter := o.firstRefusal.Add(launchFailureHour)
	for deadline := time.Now().Add(span); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := o.r.d.storePool().Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and next_at > now()`,
			o.key, string(record.OutboxKindSupervise)); err != nil {
			t.Fatalf("make the supervise rows of %s due now: %v", o.key, err)
		}
		o.clock.passTheHold(hourAfter)
	}
}

func (o *ranOutRoot) rows(t *testing.T, field, value string) int {
	t.Helper()
	var n int
	if err := o.r.d.storePool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>$3 = $4`,
		o.key, string(record.OutboxKindSupervise), field, value).Scan(&n); err != nil {
		t.Fatalf("count %s's supervise rows with %s %s: %v", o.key, field, value, err)
	}
	return n
}

// showEndedWait shows on Dispatch's board a wait the root's architect declared on a person's ask, whose deadline
// passed, and answers the workflow snapshot that holds it: the wait person_wait.go answers with a start that carries
// its task.
func (o *ranOutRoot) showEndedWait(t *testing.T) dispatch.WorkflowSnapshot {
	t.Helper()
	link := "dispatch://" + o.key + "/ask/a-7"
	deadline := time.Now().Add(-time.Minute).UTC()
	declared := dispatch.WorkflowPeopleSource{EventID: 41, Sequence: 2, Actor: dispatch.Actor{Kind: "session", ID: "architect"}}
	people := dispatch.WorkflowPeople{
		Asks: []dispatch.WorkflowAsk{{ID: "a-7", Link: link, State: "open", WaitingOn: "human", Revision: 3}},
		Waits: []dispatch.WorkflowWait{{ID: "wait-7", Current: true, AskID: "a-7", AskRevision: 3, Declared: &declared, Link: link,
			Deadline: &deadline}},
	}
	o.r.board.mu.Lock()
	defer o.r.board.mu.Unlock()
	o.r.board.people = map[string]map[string]any{o.key: {"asks": people.Asks, "waits": people.Waits}}
	return dispatch.WorkflowSnapshot{Issue: o.key, Project: o.r.cfg.Project, Open: true, Status: "in_progress", People: &people}
}

// A start that reaches a tree root architect's claim that failed with a failure budget spent launches nothing, and
// the root's assignee, asked once, is not asked again, whichever producer of the workflow queued it: a person's wait
// that ended at its deadline (person_wait.go), a person's answer the root's architect hears with the design gate off
// (ResumeAwaitedRoot), or a start of the architect queued before its claim ended. Only a person brings the claim
// back: a re-admission of the root launches it, and so does `legion claims retry`, which reaches the claim without an
// outbox row.
func TestAStartOfARanOutRootArchitectLaunchesItOnlyWhenAPersonBringsItBack(t *testing.T) {
	t.Parallel()
	const waitID = "person/wait-7/41/deadline/41"
	answered := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		queue func(t *testing.T, o *ranOutRoot)
		// waits is the wait id of a start that waits for the architect a person brings back, since its task is
		// nowhere else.
		waits string
	}{
		{name: "a person's wait that ended at its deadline", waits: waitID, queue: func(t *testing.T, o *ranOutRoot) {
			// The reconcile of the root reads the ended wait in Dispatch's workflow snapshot and queues the start
			// that carries it (reconcilePersonWaits). This board keeps no event log of the root, so the reconcile's
			// read of the root's history stops before it; the test hands that producer the snapshot the board serves.
			snapshot := o.showEndedWait(t)
			producer := &workflowRuntime{pool: o.r.d.storePool(), records: record.NewStore(), dispatchProject: o.r.cfg.Project, now: o.clock.Now}
			if err := producer.reconcilePersonWaits(context.Background(), snapshot); err != nil {
				t.Fatalf("reconcile the ended wait of %s: %v", o.key, err)
			}
			// The reconcile marks the wait's start processed in the transaction that queues it, so the mark shows the
			// start was queued whatever the outbox has done with it since.
			var took bool
			if err := o.r.d.storePool().QueryRow(context.Background(), `select exists (select 1 from processed_events
				where source = 'person-wait-reconciliation' and event_id = $1)`, o.key+"/"+waitID).Scan(&took); err != nil || !took {
				t.Fatalf("premise: the reconcile of %s's ended wait queued no start of it, %s (%v)", o.key, waitID, err)
			}
		}},
		{name: "a person's answer heard with the design gate off", queue: func(t *testing.T, o *ranOutRoot) {
			o.queue(t, func(issue record.Issue) record.SuperviseRequest {
				return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
					Generation: issue.GenerationOf("start", claim.RoleArchitect), Entry: 1,
					Awaiting: &record.Awaiting{Ask: "design", GateVersion: 2, AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
						AnsweredDetail: "the design gate is off"}}
			})
		}},
		{name: "a start of the architect queued before its claim ended", queue: func(t *testing.T, o *ranOutRoot) {
			o.queue(t, func(issue record.Issue) record.SuperviseRequest {
				return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
					Generation: issue.GenerationOf("start", claim.RoleArchitect)}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := newRanOutRoot(t)
			tc.queue(t, o)
			o.passTheHour(t, 5*time.Second)
			held, _, err := o.r.st.ReadClaim(context.Background(), o.architect)
			if err != nil {
				t.Fatal(err)
			}
			if got := o.launches.Load(); got != 3 || held.State != supervise.StateFailed || held.Generation != o.ended.Generation {
				t.Fatalf("%s: %s's architect was launched %d times, and its claim is %s at generation %d, after its claim failed with 3 "+
					"launch failures at generation %d; want 3 launches and the claim failed at generation %d", tc.name, o.key, got,
					held.State, held.Generation, o.ended.Generation, o.ended.Generation)
			}
			if asked := ranOutQuestionsTo(o.questions); len(asked) != 1 {
				t.Errorf("%s: Dispatch took %d questions about %s's ended claim, want the one asked when it ended", tc.name, len(asked), o.key)
			}
			if tc.waits != "" {
				if queued := o.rows(t, "waitId", tc.waits); queued != 1 {
					t.Errorf("%s: %s's outbox holds %d starts of the ended wait %s, want its start waiting for the architect a person brings back",
						tc.name, o.key, queued, tc.waits)
				}
			}
		})
	}
	t.Run("control: a person's re-admission of the root starts it", func(t *testing.T) {
		t.Parallel()
		o := newRanOutRoot(t)
		o.queue(t, func(issue record.Issue) record.SuperviseRequest {
			return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
				Generation: issue.GenerationOf("start", claim.RoleArchitect), Readmission: &record.Readmission{Issue: issue.Key, Seq: 99}}
		})
		if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
			o.passTheHour(t, 100*time.Millisecond)
			return o.launches.Load() > 3
		}) {
			t.Fatalf("control: %s's re-admission start launched its architect %d times in all, want a launch after the 3 that ended its claim",
				o.key, o.launches.Load())
		}
	})
	t.Run("control: legion claims retry starts it", func(t *testing.T) {
		t.Parallel()
		o := newRanOutRoot(t)
		status, body := o.r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(o.architect)+"/retry", nil, true)
		if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool { return o.launches.Load() > 3 }) {
			t.Fatalf("control: the operator's retry of %s answered %d %s and launched the architect %d times in all, "+
				"want a launch after the 3 that ended its claim", o.architect, status, strings.TrimSpace(string(body)), o.launches.Load())
		}
	})
}

// The question says the daemon does not start the ended architect again by itself, and names every way it starts
// again: the person's retry, the project controller's retry (an agent action, which the daemon does not refuse), and a
// re-admission of the root after a park.
func TestARanOutRootArchitectsQuestionNamesEveryWayItStartsAgain(t *testing.T) {
	t.Parallel()
	o := newRanOutRoot(t)
	bodies := ranOutQuestionBodiesTo(o.questions)
	ways := "The architect of " + o.key + " stopped, and the daemon does not start it again automatically: its claim spent a failure budget. " +
		"It starts again only when you or the project's controller agent retry the claim, or when " + o.key + " moves back to todo after a park."
	if len(bodies) != 1 || !strings.Contains(bodies[0], ways) {
		t.Errorf("Dispatch took the questions %q about %s's ended claim, want one that says %q", bodies, o.key, ways)
	}
}
