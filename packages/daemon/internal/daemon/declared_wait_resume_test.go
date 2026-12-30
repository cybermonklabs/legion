package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAWorkerDownAtItsWaitsTimeIsWokenInItsSessionWithItsNextCheck(t *testing.T) {
	t.Parallel()
	const session = "ses-implementer-ci"
	r := newLeftRig(t)
	w := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, handlers: []intake.Handler{r.engine, r.admission},
		log: quietLogger()}
	r.sup.deps.WaitHolds = w.waitHolds
	r.sup.deps.WaitTaskCurrent = w.waitTaskCurrent
	token := r.implementing(session)

	var run record.Run
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.records.RunOfClaim(ctx, tx, leftRoot, 1, token)
		if err == nil && (!found || run.Mark != record.RunOpen) {
			t.Fatalf("the implementer works %+v (found %t), want its open run", run, found)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	declared := r.clock.Now().UTC()
	r.apply("wait-declared:ci", intake.WaitDeclared{Run: run.Ref, Claim: token, Session: session, ID: "ci-wait",
		WaitingOn: "CI on the head", At: declared, WakeAt: declared.Add(time.Hour), TakenEntry: run.Entry.Entry})
	sent := len(r.conns[token].Prompts())

	machine := r.machine(token)
	if err := machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: r.clock.Now()}}); err != nil {
		t.Fatalf("end the implementer's process: %v", err)
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	r.clock.advance(2 * time.Hour)
	r.drain()
	r.bringUp(token, session)
	r.settle()

	prompts := r.conns[token].Prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the relaunched implementer was sent nothing; it holds %#v", r.machine(token).Claim().Pending)
	}
	if first := prompts[0]; !strings.Contains(first.Message, "The time of your wait ci-wait came.") {
		t.Fatalf("the relaunched implementer's first prompt is %s: %q, want its wait's next check", first.DeliveryID, first.Message)
	}
	if got := r.machine(token).Claim(); got.Session != session || got.Role != claim.RoleImplementer {
		t.Fatalf("the relaunched claim records session %q, role %s; want %s, the session it waited in", got.Session, got.Role, session)
	}
}

func TestTheReportOfAWaitsWakeNamesTheWaitAndNotTheAgentsWords(t *testing.T) {
	t.Parallel()
	const waitingOn = "the remote check with the marked words"
	for _, tc := range []struct {
		name   string
		queued bool
	}{
		{name: "an agent with a start that an earlier daemon queued", queued: true},
		{name: "an agent that is live"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPauseDaemonRig(t, nil)
			issue := r.issue(1)
			worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
			if tc.queued {
				worker = r.stopped(issue, claim.RoleImplementer)
				worker.Generation = 2
			}
			r.seed(r.root(issue, phase.Implementing), worker)
			var run record.Run
			if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var found bool
				var err error
				run, found, err = r.records.RunOfClaim(ctx, tx, issue, 1, worker.Token)
				if err == nil && !found {
					t.Fatalf("%s works no stored run of %s", worker.Token, issue)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			declared := r.clock.Now().UTC().Add(-time.Minute)
			var sh *shim
			if tc.queued {
				if _, err := r.pool.Exec(r.ctx, `insert into claim_launches (claim, generation, role_profile)
					select $1, launch, 'rebuilt' from generate_series(1, $2::bigint) launch`, worker.Token, worker.Generation); err != nil {
					t.Fatalf("record the role profile of %s's launches: %v", worker.Token, err)
				}
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := r.records.PutRunWait(ctx, tx, run.Ref, worker.Token, record.RunWait{ID: "marked-wait", WaitingOn: waitingOn,
						WakeAt: declared.Add(time.Minute), DeclaredAt: declared, Session: worker.Session, TakenEntry: run.Entry.Entry}); err != nil {
						return err
					}
					_, err := r.records.EndRunWait(ctx, tx, run.Ref, "marked-wait", record.WaitTimeCame, "wait-due:marked-wait", r.clock.Now())
					return err
				}); err != nil {
					t.Fatalf("store the wait whose time came: %v", err)
				}
				text := "The time of your wait marked-wait came.\nYou waited on this: " + waitingOn
				r.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1, Task: text,
					WaitID: "marked-wait", WakeKind: pods.WakeWaitTime, WakeDetail: text})
				r.boot()
				for made := 1; len(r.rt.launchesOf(worker.Token)) == 0; made++ {
					r.runPacing(0, made, func(waveLaunch) {}, func(api.State) {})
				}
				sh = r.dialShim(lastLaunch(t, r.rt.Runtime, worker.Token).BootToken)
				c := r.awaitState(worker.Token, supervise.StateShimConnected, "the woken implementer's shim said hello")
				r.handle(worker.Token, supervise.RequestRegister{Claim: worker.Token, Generation: c.Generation, Session: worker.Session,
					SessionFile: worker.SessionFile, PluginContract: api.DaemonAPIVersion()})
				r.handle(worker.Token, supervise.RequestReady{Claim: worker.Token, Generation: c.Generation, Session: worker.Session})
			} else {
				r.boot()
				sh = r.dialShim(pauseRigBootToken(worker.Token))
				r.applyFact("api", "wait-declared:marked-wait", intake.WaitDeclared{Run: run.Ref, Claim: worker.Token, Session: worker.Session,
					ID: "marked-wait", WaitingOn: waitingOn, At: declared, WakeAt: declared.Add(time.Minute), TakenEntry: run.Entry.Entry})
			}

			prompt := sh.prompt()
			sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})

			if !strings.Contains(prompt.Message, "The time of your wait marked-wait came.") || !strings.Contains(prompt.Message, waitingOn) {
				t.Fatalf("the implementer was prompted %q, want its wait's time task with its own words %q", prompt.Message, waitingOn)
			}
			workerTopic, stateTopic := notify.WorkerTopic(r.project), notify.StateTopic(r.project)
			r.eventually("the reports of the wait's prompt and of its answer, and the end of each queued report", func() bool {
				return strings.Count(strings.Join(r.envoy.payloadsOn(workerTopic), "\n"), `"delivery":"`+prompt.DeliveryID+`"`) == 2 &&
					r.count(`select count(*) from outbox where kind = 'worker_event' or kind like 'state%'`) == 0
			})
			if reports := strings.Join(r.envoy.payloadsOn(workerTopic), "\n"); !strings.Contains(reports, `"reason":"wait due: marked-wait"`) {
				t.Errorf("the worker reports name no prompt for the wait marked-wait: %s", reports)
			}
			for _, topic := range []string{workerTopic, stateTopic} {
				reports := r.envoy.payloadsOn(topic)
				if len(reports) == 0 {
					t.Errorf("the daemon published no report on %s, so this check proves nothing", topic)
				}
				for _, report := range reports {
					if strings.Contains(report, waitingOn) {
						t.Errorf("a report on %s holds the agent's own words: %s", topic, report)
					}
				}
			}
		})
	}
}
