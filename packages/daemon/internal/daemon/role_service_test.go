package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestEachSenderHasTheSameOutcomeOnEitherSide(t *testing.T) {
	t.Parallel()
	const ends, newKey, sameKey = "ends", "waits, and goes out under a new key", "waits, and goes out under the same key"
	twin := func(row refusalRow, listener listenerAnswer) string {
		switch {
		case listener == refusedMessage, listener == refusedTooLarge, slices.Contains(row.ends, listener):
			return ends
		case listener.refusal:
			return newKey
		}
		return sameKey
	}
	for _, row := range refusalRows {
		for _, tc := range []struct {
			reply roleReply
			want  string
		}{
			{serviceUnclaimed, twin(row, refusedUnclaimed)}, {serviceGone, twin(row, refusedGone)}, {serviceLapsed, twin(row, refusedLapsed)},
			{serviceMode, twin(row, refusedCapability)}, {serviceTooLarge, twin(row, refusedTooLarge)},
			{serviceKeyTaken, twin(row, refusedLost)}, {serviceUnknownWord, twin(row, refusedStopped)},
			{serviceUnavailable, twin(row, answeredBusDown)}, {serviceMaybeStored, twin(row, answeredMaybe)},
			{serviceBroken, twin(row, answeredClaimUnread)}, {serviceSilent, twin(row, answeredNot)},
			{serviceCaller, newKey}, {serviceProject, newKey}, {serviceUnreadable, newKey}, {serviceForbidden, newKey}, {serviceConflict, newKey},
			{serviceStored, ends}, {serviceEnded, ends},
		} {
			t.Run(row.name+", "+tc.reply.name, func(t *testing.T) {
				t.Parallel()
				r := row.served(t, tc.reply)
				first := publishKey(t, r.runner.pool, r.id)
				r.run(t, 0)
				if waits := r.waits(t); waits == (tc.want == ends) {
					t.Fatalf("after the answer the row waits: %t; want: %s", waits, tc.want)
				}
				if tc.want == ends {
					if keys := r.service.keys(); !slices.Equal(keys, []string{first}) {
						t.Fatalf("the ended send went out under %v, want once under %s", keys, first)
					}
					return
				}
				r.service.answers(serviceDelivers(r.target, 0))
				r.run(t, 5*time.Minute)
				second := first
				if tc.want == newKey {
					second = record.AfterRefusals(first, 1)
				}
				if keys := r.service.keys(); !slices.Equal(keys, []string{first, second}) || r.waits(t) {
					t.Fatalf("the send went out under %v and still waits: %t; want %s, then %s, and the row finished", keys, r.waits(t), first, second)
				}
				if reached := r.service.keysThatReached(r.target); !slices.Equal(reached, []string{second}) {
					t.Fatalf("%s got the message under %v, want once under %s", r.target, reached, second)
				}
			})
		}
		for _, toService := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, no answer and then a restart with the other setting, to the role service: %t", row.name, toService), func(t *testing.T) {
				t.Parallel()
				listener := newListenerStandIn(t, 0, "")
				onListener := listener.answersAsRoleService(answeredNot)
				runner, id, topic := row.queue(t, listener)
				r := &servedRow{refusalRow: row, runner: runner, id: id, topic: topic, service: newRoleService(t, serviceSilent)}
				role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
				for held, session := range listener.holders {
					r.service.holds(held, session, 0)
				}
				if row.heldMessage {
					listener.holds(role, launchSession(t, runner, role))
					r.service.holds(role, launchSession(t, runner, role), 0)
				}
				if !toService {
					runner.notices = r.service
				}
				r.run(t, 0)
				if toService {
					runner.notices = r.service
				} else {
					runner.notices = listener.publisher
				}
				r.service.answers(serviceDelivers("", 0))
				onListener.holderTakes()
				r.run(t, 5*time.Minute)
				onTheListener, onTheService := listener.publishes(), r.service.sends()
				if len(onTheListener) != 1 || len(onTheService) != 1 || r.waits(t) {
					t.Fatalf("the listener got %d sends and the role service %d, and the row waits: %t; want one each and the row finished", len(onTheListener), len(onTheService), r.waits(t))
				}
				if a, b := onTheListener[0], onTheService[0]; a.DedupeKey != b.key || a.Message != b.message || *a.Payload != b.payload {
					t.Fatalf("the two sides got %q (%s, %s) and %q (%s, %s); want one id and one text", a.DedupeKey, a.Message, *a.Payload, b.key, b.message, b.payload)
				}
			})
		}
	}
}

func TestStoredEndsTheSendAndTellsNobody(t *testing.T) {
	t.Parallel()
	for _, reply := range []roleReply{serviceStored, serviceEnded} {
		for _, row := range refusalRows {
			t.Run(reply.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				r := row.served(t, reply)
				var told []workerevent.Event
				r.runner.queueWorkerEvent = func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
					told = append(told, event)
					return nil
				}
				if r.runner.release != nil {
					r.runner.release.recorded(releaseAskHook{id: 7, bound: time.Now().Add(time.Hour), reached: func(token claim.Token) {
						t.Errorf("the release counts %s as asked, though no session has its ask", token)
					}})
				}
				starts := roleStarts(t, r.runner)
				r.run(t, 0)
				if sends := r.service.sends(); len(sends) != 1 || r.waits(t) {
					t.Fatalf("the send went out %d times and the row waits: %t; want one send and the row finished", len(sends), r.waits(t))
				}
				for _, event := range told {
					if event.Session != "" {
						t.Errorf("the worker lane says that %s has the message: %+v", event.Session, event)
					}
				}
				if got := roleStarts(t, r.runner); got != starts || keptDecisionCount(t, r.runner) != 0 {
					t.Fatalf("the answer queued %d starts and parked %d decisions, want none", got-starts, keptDecisionCount(t, r.runner))
				}
			})
		}

		t.Run(reply.name+", a conflict notice", func(t *testing.T) {
			t.Parallel()
			row := refusalRows[slices.IndexFunc(refusalRows, func(r refusalRow) bool { return r.name == "a merge-conflict notice" })]
			r := row.served(t, reply)
			r.run(t, 0)
			launch, err := r.runner.heldClaim(t.Context(), nil, claim.Token(r.role))
			if err != nil {
				t.Fatal(err)
			}
			var notice record.ConflictNoticeState
			if err := r.runner.pool.QueryRow(t.Context(), `select conflict_notice from pull_requests where number = 86`).Scan(&notice); err != nil {
				t.Fatal(err)
			}
			if notice.Delivered || notice.SentLaunch != launch.Generation {
				t.Fatalf("the notice is recorded as %+v, want it not delivered and sent to launch %d", notice, launch.Generation)
			}
			if again := roleMessageRows(t, r.runner.pool, "LEGION-208"); len(again) != 0 {
				t.Fatalf("a second conflict notice waits for the same launch: %+v", again)
			}
		})

		t.Run(reply.name+", the decisions of a catch-up", func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			noticeTree(t, pool, records, false)
			spec, at := "dispatch://LEGION-1/spec", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
			decision := record.ParkedDecision{Issue: "LEGION-1", Ref: spec, Decision: record.DecisionDesignApproved, Actor: "user:alice", At: at}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error { return records.AddParkedDecision(ctx, tx, decision) }); err != nil {
				t.Fatalf("keep the decision: %v", err)
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_arch")
			service := newRoleService(t, reply)
			runner := ownerRunner(pool, records, service, sup, time.Now)
			catchUp := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of LEGION-1", CatchUp: &record.CatchUp{
				Generation: 1, Launch: 1, Decided: "a person decided on the tree",
				Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: spec, At: at}}}}}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", catchUp, time.Now()))
			if _, err := pool.Exec(t.Context(), `update parked_decisions set claimed_by = $1`, row.ID); err != nil {
				t.Fatal(err)
			}
			if err := runner.notice(t.Context(), row, catchUp); err != nil {
				t.Fatalf("run the catch-up: %v", err)
			}
			var free int
			if err := pool.QueryRow(t.Context(), `select count(*) from parked_decisions where ref = $1 and claimed_by is null`, spec).Scan(&free); err != nil || free != 1 {
				t.Fatalf("%d decisions wait for the next catch-up (%v), want the one that this catch-up named", free, err)
			}
			if queued := outboxRowsOfKindAnywhere(t, pool, record.OutboxKindNotice); queued != 1 {
				t.Fatalf("%d notices are queued beside this catch-up, want none: the next launch brings the next one", queued-1)
			}
		})

		t.Run(reply.name+", the owner step", func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Second)
			r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)})
			if session := tellOwner(t, r, newRoleService(t, reply)); session != "" {
				t.Fatalf("the owner step counts as told to %s, want nobody", session)
			}
		})

		t.Run(reply.name+", the notices of a pod that no path can read", func(t *testing.T) {
			t.Parallel()
			service := newRoleService(t, reply)
			rig := newNoReaderReholdRig(t, false, service)
			registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
			service.holds(legionController, "ses_controller", 0)
			if err := rig.runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("run both notices: %v", err)
			}
			want := store.NoReaderStored
			if reply.answer.Outcome == "ended" {
				want = (&notify.EndedError{Reason: "expired"}).Error()
			}
			rig.wantOutcome(t, "after the answer", want, time.Time{})
			if got := rig.observed(t).Controller; got.Outcome != want || !got.DeliveredAt.IsZero() {
				t.Fatalf("the controller's record is %+v, want %q and no time of delivery", got, want)
			}
		})
	}
}

func tellOwner(t *testing.T, r *acceptanceRig, service *roleServiceStandIn) (told string) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Key, Issue: r.issue.Key,
		Role: claim.RoleArchitect, State: supervise.StateIdle, Session: "ses-owner", SessionFile: "/tmp/ses-owner.jsonl", Generation: 1}); err != nil {
		t.Fatalf("create the owner's claim: %v", err)
	}
	runner := ownerRunner(r.pool, r.records, service, sup, time.Now)
	step := &record.NoticeStep{Task: r.task, Kind: "step", Place: 5, Starts: 1}
	notice := record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleArchitect, Reason: "accept the widget", OwnerStep: step}
	row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, notice, time.Now()))
	if err := runner.notice(r.ctx, row, notice); err != nil {
		t.Fatalf("run the owner step's notice: %v", err)
	}
	if sends := service.sends(); len(sends) != 1 {
		t.Fatalf("the owner step went out %d times, want once", len(sends))
	}
	if err := r.pool.QueryRow(r.ctx, `select owner_told_session from step_starts where issue = $1 and kind = 'step' and place = 5 and starts = 1`,
		r.issue.Key).Scan(&told); err != nil {
		t.Fatalf("read whom the owner step reached: %v", err)
	}
	return told
}

func TestAFormerHolderChangesNothing(t *testing.T) {
	t.Parallel()
	notice := refusalRows[slices.IndexFunc(refusalRows, func(r refusalRow) bool { return r.name == "an architect's notice" })]
	type told struct {
		events []workerevent.Event
		logs   *syncBuffer
	}
	watched := func(r *servedRow) *told {
		seen := &told{logs: &syncBuffer{}}
		r.runner.log = slog.New(slog.NewJSONHandler(seen.logs, nil))
		r.runner.queueWorkerEvent = func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
			seen.events = append(seen.events, event)
			return nil
		}
		return seen
	}
	for _, tc := range []struct {
		name          string
		seen, answers uint64
		raceTo        uint64
		wantTold      bool
		wantEpoch     uint64
	}{
		{name: "an answer about an earlier holder", seen: 7, answers: 6, wantEpoch: 7},
		{name: "a newer holder seen between the answer and the write", seen: 5, answers: 6, raceTo: 7, wantEpoch: 7},
		{name: "control: the holder that the daemon has seen", seen: 6, answers: 6, wantTold: true, wantEpoch: 6},
		{name: "control: a newer holder", seen: 5, answers: 6, wantTold: true, wantEpoch: 6},
		{name: "control: an answer without a number", seen: 7, answers: 0, wantTold: true, wantEpoch: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := notice.served(t, serviceDelivers("ses_live", tc.answers))
			seenEpoch(t, r.runner, r.role, tc.seen)
			const other = "legion-legion-legion-2-tester"
			seenEpoch(t, r.runner, other, 3)
			if tc.raceTo != 0 {
				r.service.answered = func(roleReply) { seenEpoch(t, r.runner, r.role, tc.raceTo) }
			}
			seen := watched(r)
			r.run(t, 0)
			if keys := r.service.keys(); len(keys) != 1 || r.waits(t) {
				t.Fatalf("the message went out under %v and waits: %t; want one send and the row finished", keys, r.waits(t))
			}
			if got := len(seen.events) == 1; got != tc.wantTold {
				t.Fatalf("the record of whom the message reached holds %+v, want a record: %t", seen.events, tc.wantTold)
			}
			lines := loggedLines(t, seen.logs.String(), "superseded")
			if len(lines) != map[bool]int{true: 0, false: 1}[tc.wantTold] {
				t.Fatalf("the log has %d superseded lines, want one where the record is left out: %v", len(lines), lines)
			}
			for _, line := range lines {
				if line["role"] != r.role || line["epoch"] != float64(tc.answers) || line["highestEpoch"] != float64(tc.wantEpoch) {
					t.Errorf("the superseded line is %v, want the role %s with epochs %d and %d", line, r.role, tc.answers, tc.wantEpoch)
				}
			}
			if got := epochOf(t, r.runner, claim.Token(r.role)); got != tc.wantEpoch {
				t.Errorf("the highest epoch of the role is %d, want %d", got, tc.wantEpoch)
			}
			if got := epochOf(t, r.runner, other); got != 3 {
				t.Errorf("the highest epoch of another role is %d, want 3", got)
			}
		})
	}

	t.Run("an answer about an earlier holder that comes again after a restart", func(t *testing.T) {
		t.Parallel()
		r := notice.served(t, serviceDelivers("ses_live", 6))
		seenEpoch(t, r.runner, r.role, 7)
		seen := watched(r)
		r.runner.failFinish = func(record.OutboxRow) error { return fmt.Errorf("the daemon stopped before the finish") }
		r.run(t, 0)
		r.runner = restarted(r.runner)
		again := watched(r)
		r.run(t, outboxLease+time.Second)
		if keys := r.service.keys(); len(keys) != 2 || keys[0] != keys[1] || r.waits(t) {
			t.Fatalf("the message went out under %v and waits: %t; want the same id twice and the row finished", keys, r.waits(t))
		}
		if len(seen.events)+len(again.events) != 0 {
			t.Fatalf("the record of whom the message reached holds %+v and %+v, want none", seen.events, again.events)
		}
	})

	for _, row := range refusalRows {
		if !row.heldMessage {
			continue
		}
		t.Run(row.name+", taken by an earlier holder", func(t *testing.T) {
			t.Parallel()
			r := row.served(t, serviceDelivers("ses_former", 6))
			seenEpoch(t, r.runner, r.role, 7)
			first := publishKey(t, r.runner.pool, r.id)
			r.run(t, 0)
			if !r.waits(t) {
				t.Fatal("the message for one certain session ended on an answer that names another one")
			}
			r.runner = restarted(r.runner)
			r.service.answers(serviceDelivers(r.target, 7))
			r.run(t, 5*time.Minute)
			if reached := r.service.keysThatReached(r.target); !slices.Equal(reached, []string{record.AfterRefusals(first, 1)}) || r.waits(t) {
				t.Fatalf("%s got the message under %v and it waits: %t; want it once under a new key", r.target, reached, r.waits(t))
			}
		})
	}

	for _, tc := range []struct {
		name string
		seen uint64
		want string
	}{{"the owner step, on an answer about an earlier holder", 7, ""}, {"control: the owner step, on an answer about the present holder", 6, "ses-owner"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Second)
			rig := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)})
			rig.exec(`insert into role_epochs (role, epoch) values ($1, $2)`, string(rig.token), int64(tc.seen))
			if told := tellOwner(t, rig, newRoleService(t, serviceDelivers("ses-owner", 6))); told != tc.want {
				t.Fatalf("the owner step counts as told to %q, want %q", told, tc.want)
			}
		})
	}
}

func TestWhatCannotBeReadIsNeverNobody(t *testing.T) {
	t.Parallel()
	for _, row := range refusalRows {
		kept := slices.Contains([]record.OutboxKind{record.OutboxKindHookPrompt, record.OutboxKindPhaseEnded, record.OutboxKindCapPrompt}, row.kind)
		for _, reply := range []roleReply{serviceUnavailable, serviceSilent, serviceBroken} {
			t.Run(row.name+", "+reply.name+" for more than an hour", func(t *testing.T) {
				t.Parallel()
				r := row.served(t, reply)
				starts := roleStarts(t, r.runner)
				first := publishKey(t, r.runner.pool, r.id)
				for range 4 {
					r.run(t, 25*time.Minute)
					if !r.waits(t) {
						t.Fatal("the message ended, though no answer has decided about it")
					}
				}
				for _, key := range r.service.keys() {
					if key != first {
						t.Fatalf("the send went out under %v, want each under %s", r.service.keys(), first)
					}
				}
				if got := roleStarts(t, r.runner); got != starts || keptDecisionCount(t, r.runner) != 0 {
					t.Fatalf("no answer queued %d starts and parked %d decisions, want none", got-starts, keptDecisionCount(t, r.runner))
				}
				r.service.answers(serviceDelivers(r.target, 0))
				r.run(t, 5*time.Minute)
				if reached := r.service.keysThatReached(r.target); len(reached) != 1 || r.waits(t) {
					t.Fatalf("%s got the message %d times once the service answered, and it waits: %t; want it once", r.target, len(reached), r.waits(t))
				}
			})
		}
		if !kept {
			continue
		}
		for _, tc := range []struct {
			reply roleReply
			ends  bool
		}{{serviceUnclaimed, true}, {serviceLapsed, true}, {serviceMode, true}, {serviceKeyTaken, true}, {serviceForbidden, true},
			{serviceCaller, false}, {serviceProject, false}, {serviceUnreadable, false}} {
			t.Run(row.name+", "+tc.reply.name+" as the first answer after its hour", func(t *testing.T) {
				t.Parallel()
				r := row.served(t, serviceSilent)
				r.run(t, 0)
				r.service.answers(tc.reply)
				r.run(t, 61*time.Minute)
				if waits := r.waits(t); waits == tc.ends {
					t.Fatalf("the message waits: %t after its hour, want: %t", waits, !tc.ends)
				}
			})
		}
	}

	for _, row := range refusalRows {
		if !row.heldMessage {
			continue
		}
		for name, unread := range map[string]func(*roleServiceStandIn, string){
			"who holds the role cannot be read": func(s *roleServiceStandIn, _ string) { s.unread = errServiceNotReadIn },
			"another session that the service has given up holds the role": func(s *roleServiceStandIn, role string) {
				s.holders[role] = notify.Holder{Session: "ses_deleted", State: "gone", Gone: true, Side: notify.RoleService}
			},
		} {
			t.Run(row.name+", "+name, func(t *testing.T) {
				t.Parallel()
				r := row.served(t, serviceDelivers("ses_deleted", 0))
				unread(r.service, r.role)
				for range 3 {
					r.run(t, 25*time.Minute)
				}
				if keys := r.service.keys(); len(keys) != 0 || !r.waits(t) {
					t.Fatalf("the message for one certain session went out under %v and waits: %t; want no send and the row waiting", keys, r.waits(t))
				}
			})
		}
	}
}

func TestTheStartFindsAWrongSetupAndNoMessageIsLost(t *testing.T) {
	t.Parallel()
	for _, reply := range []roleReply{serviceCaller, serviceProject, serviceUnreadable} {
		t.Run(reply.name+" while the daemon runs", func(t *testing.T) {
			t.Parallel()
			row := refusalRows[slices.IndexFunc(refusalRows, func(r refusalRow) bool { return r.name == "a hook prompt" })]
			r := row.served(t, reply)
			for i, role := range []claim.Role{claim.RoleReviewer, claim.RoleTester} {
				enqueueOutbox(t, r.runner.pool, r.runner.records, mustOutboxRow(t, "LEGION-208", record.PhaseEnded{Role: role, From: endedByTheWait.From,
					To: endedByTheWait.To, Reason: endedByTheWait.Reason}, time.Now().Add(time.Duration(i)*time.Second)))
			}
			logs := &syncBuffer{}
			alerts := fleetalert.New(slog.New(slog.NewJSONHandler(logs, nil)), "LEGION")
			r.runner.setupAlerts = alerts
			start := time.Now()
			at := func(after time.Duration) {
				t.Helper()
				r.runner.now = func() time.Time { return start.Add(after) }
				if err := r.runner.RunOnce(t.Context()); err != nil {
					t.Fatalf("run the due rows: %v", err)
				}
				r.runner.watchSendFaults(t.Context())
			}
			opened := func() []map[string]any { return loggedLines(t, logs.String(), fleetalert.Prefix) }

			at(time.Minute)
			at(30 * time.Minute)
			if lines := opened(); len(lines) != 0 {
				t.Fatalf("an alert opened after half an hour: %v", lines)
			}
			at(62 * time.Minute)
			at(90 * time.Minute)
			lines := opened()
			if len(lines) != 1 {
				t.Fatalf("%d alerts opened for one fault, want one: %v", len(lines), lines)
			}
			if lines[0]["roles"] != float64(3) || lines[0]["oldestRole"] != r.role || !strings.Contains(fmt.Sprint(lines[0]["case"]), fmt.Sprint(lines[0]["fault"])) {
				t.Fatalf("the alert is %v, want it to name the fault, three roles and %s as the oldest", lines[0], r.role)
			}
			if queued := outboxRowsOfKindAnywhere(t, r.runner.pool, record.OutboxKindControllerNotice); queued != 0 {
				t.Fatalf("%d notices wait for the controller, want none", queued)
			}
			var lastError string
			if err := r.runner.pool.QueryRow(t.Context(), `select last_error from outbox where id = $1`, r.id).Scan(&lastError); err != nil {
				t.Fatalf("the message is lost: %v", err)
			}
			if want := map[bool]string{true: "do not fit", false: "ENVOY_ROLE_TRUSTED_SCOPES"}[reply.code != 0]; !strings.Contains(lastError, want) {
				t.Fatalf("the error of the waiting message is %q, want it to name %s", lastError, want)
			}

			r.service.answers(serviceDelivers("ses_live", 0))
			at(95 * time.Minute)
			if reached := r.service.keysThatReached("ses_live"); len(reached) != 3 {
				t.Fatalf("%d of the three messages reached their role once the setup was right: %v", len(reached), reached)
			}
			if again := alerts.Open(fleetalert.SendFault(fmt.Sprint(lines[0]["fault"])), ""); !again {
				t.Fatal("the alert is still open, though nothing waits for the fault")
			}
		})
	}

	t.Run("control: a message that waits for its holder raises no alert", func(t *testing.T) {
		t.Parallel()
		row := refusalRows[slices.IndexFunc(refusalRows, func(r refusalRow) bool { return r.name == "a controller's notice" })]
		r := row.served(t, serviceUnclaimed)
		logs := &syncBuffer{}
		r.runner.setupAlerts = fleetalert.New(slog.New(slog.NewJSONHandler(logs, nil)), "LEGION")
		for range 4 {
			r.run(t, 25*time.Minute)
			r.runner.watchSendFaults(t.Context())
		}
		if lines := loggedLines(t, logs.String(), fleetalert.Prefix); len(lines) != 0 {
			t.Fatalf("a wait for a holder raised %v", lines)
		}
	})
}

func TestASendAfterTheDaemonsOwnHoldKeepsItsKey(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("a kept message: %t", keep), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			st := openClaimsStore(t, pool)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			onTheClaimsStore(sup, st, true)
			putOutboxIssue(t, pool, records, runningRoot("LEGION-209", endedByTheWait.From))
			token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
			c := putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209",
				Role: claim.RoleTester, Session: "ses-shared"})
			other := mustClaimToken(t, "LEGION-210", claim.RoleTester)
			held := supervise.RecordedHolds(c.Session, c.SessionFile)
			if holders, err := st.HoldSessions(ctx, "legion", other, held); err != nil || holders[0] != other {
				t.Fatalf("UNKNOWN: hold the session for another claim: %v %v", holders, err)
			}
			loadOverMachine(t, sup, token)
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-209", record.RoleMessage{Role: string(token), Body: "message"}, time.Now()))
			id := noticeRowID(t, pool)
			first := publishKey(t, pool, id)
			listener := newListenerStandIn(t, 0, "")
			listener.answersAsRoleService(answeredTaken).holderTakes()
			runner := &outbox{supervisor: sup, project: "legion", pool: pool, records: records, log: quietLogger(), notices: listener.publisher, now: time.Now}
			row := claimedRow(t, runner, id)
			send := runner.publishTo
			if keep {
				send = runner.publishKept
			}
			if _, err := send(ctx, row, notify.RoleTopicPrefix+string(token), "message", "message"); err == nil || len(listener.publishes()) != 0 {
				t.Fatalf("UNKNOWN: the held topic was published to: %v", err)
			}
			if _, err := pool.Exec(ctx, `delete from claim_sessions where claim = $1`, string(other)); err != nil {
				t.Fatalf("end the hold: %v", err)
			}
			if _, err := send(ctx, row, notify.RoleTopicPrefix+string(token), "message", "message"); err != nil {
				t.Fatalf("the send after the hold = %v", err)
			}
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{first}) {
				t.Fatalf("the send after the hold went out under %v, want once under %s", keys, first)
			}
		})
	}
}
