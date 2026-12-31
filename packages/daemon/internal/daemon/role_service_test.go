package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
			row := rowNamed(t, "a merge-conflict notice")
			r := row.served(t, reply)
			r.run(t, 0)
			token := claim.Token(r.role)
			launch, err := r.runner.heldClaim(t.Context(), nil, token)
			if err != nil {
				t.Fatal(err)
			}
			if launch.Generation == 0 {
				t.Fatal("the conflict notice's role has no launch")
			}
			var notice record.ConflictNoticeState
			if err := r.runner.pool.QueryRow(t.Context(), `select conflict_notice from pull_requests where number = 86`).Scan(&notice); err != nil {
				t.Fatal(err)
			}
			if notice.Delivered || notice.SentLaunch != launch.Generation {
				t.Fatalf("the notice is recorded as %+v, want it not delivered and sent to launch %d", notice, launch.Generation)
			}
			delivery := record.ConflictDelivery{Generation: notice.Generation, Phase: notice.Phase,
				Repo: "acme/widgets", Number: 86, Head: "sha-1"}
			const issue, base = "LEGION-208", "main"
			now := time.Now().UTC()
			for i, read := range []struct {
				mergeability record.Mergeability
				state        record.MergeState
				first        *record.ConflictRead
				confirmed    string
			}{
				{mergeability: record.MergeabilityMergeable, state: record.MergeStateClean},
				{mergeability: record.MergeabilityConflicting, state: record.MergeStateDirty,
					first: &record.ConflictRead{Head: delivery.Head, Base: base, At: now.Add(time.Minute)}},
				{mergeability: record.MergeabilityConflicting, state: record.MergeStateDirty, confirmed: delivery.Head},
			} {
				at := now.Add(time.Duration(i) * time.Minute)
				err := store.TransactScoped(t.Context(), r.runner.pool, "recheck the conflict notice after a pull request read", treelock.Exclusive(),
					func(ctx context.Context, tx pgx.Tx) error {
						records := r.runner.records
						pr, err := records.PullRequestByNumber(ctx, tx, delivery.Repo, delivery.Number)
						if err != nil {
							return err
						}
						if pr == nil || pr.Issue != issue || pr.HeadSHA != delivery.Head || pr.Base != base {
							return fmt.Errorf("read %s#%d for %s at %s with base %s: got %+v", delivery.Repo, delivery.Number, issue, delivery.Head, base, pr)
						}
						pr.Mergeability, pr.MergeState = read.mergeability, read.state
						pr.StateReadAt, pr.EvidenceReadAt = at, at
						pr.ConflictRead, pr.ConflictingHead = read.first, read.confirmed
						if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
							return err
						}
						if read.confirmed != "" {
							owed, _, err := workflow.ConflictNoticeAt(ctx, records, tx, issue, delivery, token)
							if err != nil {
								return err
							}
							if owed == nil {
								return fmt.Errorf("the confirmed conflict of %s#%d owes no notice to %s", delivery.Repo, delivery.Number, token)
							}
						}
						return workflow.ConflictNoticeEnded(ctx, records, tx, issue, delivery, token, false, 0, launch.Generation, at)
					})
				if err != nil {
					t.Fatalf("recheck the conflict notice after read %d: %v", i+1, err)
				}
			}
			if again := roleMessageRows(t, r.runner.pool, issue); len(again) != 0 {
				t.Fatalf("a second conflict notice waits for the same launch: %+v", again)
			}
		})

		t.Run(reply.name+", a conflict notice whose answer is heard only once a new launch is ready", func(t *testing.T) {
			t.Parallel()
			unheard := reply
			unheard.unheard = true
			r := rowNamed(t, "a merge-conflict notice").served(t, unheard)
			r.run(t, 0)
			first, err := r.runner.heldClaim(t.Context(), nil, claim.Token(r.role))
			if err != nil {
				t.Fatal(err)
			}
			relaunchedOn(t, r.runner, r.role, "ses_second")
			r.service.holds(r.role, launchSession(t, r.runner, r.role), 0)
			r.runner = restarted(r.runner)
			r.service.answers(reply)
			r.run(t, 5*time.Minute)
			if keys := r.service.keys(); len(keys) != 2 || keys[0] != keys[1] || r.waits(t) {
				t.Fatalf("the notice went out under %v and waits: %t; want one id twice and the row finished", keys, r.waits(t))
			}
			var notice record.ConflictNoticeState
			if err := r.runner.pool.QueryRow(t.Context(), `select conflict_notice from pull_requests where number = 86`).Scan(&notice); err != nil {
				t.Fatal(err)
			}
			if notice.Delivered || notice.SentLaunch != first.Generation {
				t.Fatalf("the notice is recorded as %+v, want it sent to launch %d, which it was meant for", notice, first.Generation)
			}
			if again := roleMessageRows(t, r.runner.pool, "LEGION-208"); len(again) != 1 {
				t.Fatalf("%d conflict notices wait for the new launch, want one: %+v", len(again), again)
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
	}
}

func tellOwner(t *testing.T, r *acceptanceRig, service *roleServiceStandIn) (told string) {
	t.Helper()
	told, _ = tellOwnerLogged(t, r, service, nil)
	return told
}

func tellOwnerLogged(t *testing.T, r *acceptanceRig, service *roleServiceStandIn, event workerEventQueue) (told string, superseded []map[string]any) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Key, Issue: r.issue.Key,
		Role: claim.RoleArchitect, State: supervise.StateIdle, Session: "ses-owner", SessionFile: "/tmp/ses-owner.jsonl", Generation: 1}); err != nil {
		t.Fatalf("create the owner's claim: %v", err)
	}
	runner := ownerRunner(r.pool, r.records, service, sup, time.Now)
	logs := &syncBuffer{}
	runner.log, runner.queueWorkerEvent = slog.New(slog.NewJSONHandler(logs, nil)), event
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
	return told, loggedLines(t, logs.String(), "superseded")
}

func raiseUntilTheWriteWaits(t *testing.T, r *servedRow, epoch uint64) (ended func()) {
	t.Helper()
	pool := r.runner.pool
	raised, stop, committed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		committed <- store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update role_epochs set epoch = $2 where role = $1`, r.role, int64(epoch)); err != nil {
				return err
			}
			close(raised)
			for waits := false; !waits; {
				select {
				case <-stop:
					return nil
				case <-time.After(10 * time.Millisecond):
				}
				if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting+`)`).Scan(&waits); err != nil {
					return err
				}
			}
			return nil
		})
	}()
	testwait.Receive(t, "the transaction to raise the epoch", raised)
	return func() {
		close(stop)
		if err := testwait.Receive(t, "the transaction that raised the epoch to commit", committed); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAFormerHolderChangesNothing(t *testing.T) {
	t.Parallel()
	notice := rowNamed(t, "an architect's notice")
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
			settled := func() {}
			if tc.raceTo != 0 {
				r.service.answered = func(roleReply) { settled = raiseUntilTheWriteWaits(t, r, tc.raceTo) }
			}
			seen := watched(r)
			r.run(t, 0)
			settled()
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

	t.Run("a newer holder cannot be seen between the comparison and the commit of the write that it allows", func(t *testing.T) {
		t.Parallel()
		r := notice.served(t, serviceDelivers("ses_live", 6))
		seenEpoch(t, r.runner, r.role, 5)
		raised := make(chan error, 1)
		r.runner.queueWorkerEvent = func(ctx context.Context, tx pgx.Tx, _ workerevent.Event) error {
			var writing int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writing); err != nil {
				return err
			}
			raising := make(chan int32, 1)
			go func() {
				raised <- store.Transact(t.Context(), r.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
					var pid int32
					if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
						return err
					}
					raising <- pid
					return store.RaiseRoleEpoch(ctx, tx, r.role, 7)
				})
			}()
			pid := testwait.Receive(t, "the newer holder's transaction to begin", raising)
			testwait.Eventually(t, "the raise to epoch 7 to wait for the write that was compared with epoch 6", func() bool {
				var waits bool
				if err := r.runner.pool.QueryRow(ctx, `select $2 = any(pg_blocking_pids($1))`, pid, writing).Scan(&waits); err != nil {
					t.Error(err)
					return true
				}
				return waits
			})
			return nil
		}
		r.run(t, 0)
		if err := testwait.Receive(t, "the raise to epoch 7 to commit", raised); err != nil {
			t.Fatal(err)
		}
		if got := epochOf(t, r.runner, claim.Token(r.role)); got != 7 || r.waits(t) {
			t.Fatalf("the highest epoch of the role is %d and the row waits: %t; want 7 and the row finished", got, r.waits(t))
		}
	})

	t.Run("a later answer with a higher number, for a notice whose record is written already", func(t *testing.T) {
		t.Parallel()
		r := notice.served(t, serviceDelivers("ses_live", 6))
		runner, role := r.runner, claim.Token(r.role)
		var events []workerevent.Event
		runner.queueWorkerEvent = func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
			events = append(events, event)
			return nil
		}
		runner.failFinish = func(record.OutboxRow) error { return fmt.Errorf("the daemon stopped before the finish") }
		r.run(t, 0)
		if got := epochOf(t, runner, role); got != 6 || len(events) != 1 {
			t.Fatalf("UNKNOWN: after the first answer the epoch is %d with the events %+v, want 6 and one record, or this case tests nothing", got, events)
		}
		withoutItsRecords := newRoleService(t, serviceDelivers("ses_newer", 8))
		r.runner = restarted(runner)
		r.runner.queueWorkerEvent, r.runner.notices = runner.queueWorkerEvent, withoutItsRecords
		r.run(t, outboxLease+time.Second)
		if got := epochOf(t, runner, role); got != 8 || len(events) != 1 || len(withoutItsRecords.sends()) != 1 || r.waits(t) {
			t.Fatalf("after the second answer the epoch is %d with the events %+v and the row waits: %t; want 8, the one record and the row finished", got, events, r.waits(t))
		}
	})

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

	for _, row := range slices.DeleteFunc(slices.Clone(refusalRows), func(r refusalRow) bool { return !r.heldMessage }) {
		for _, tc := range []struct {
			name     string
			question uint64
			wantTold bool
		}{
			{"on an answer below the one to the question who holds the role", 7, false},
			{"control: on the answer that the question gave", 6, true},
		} {
			t.Run(row.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				r := row.served(t, serviceDelivers("ses_former", 6))
				seenEpoch(t, r.runner, r.role, 5)
				r.service.holds(r.role, r.target, tc.question)
				seen := watched(r)
				r.run(t, 0)
				if keys := r.service.keys(); len(keys) != 1 {
					t.Fatalf("UNKNOWN: the message went out under %v, want one send, or this case tests nothing", keys)
				}
				if told := len(seen.events) == 1; told != tc.wantTold {
					t.Fatalf("the record of whom the message reached holds %+v, want a record: %t", seen.events, tc.wantTold)
				}
				if lines := loggedLines(t, seen.logs.String(), "superseded"); tc.wantTold != (len(lines) == 0) ||
					len(lines) > 0 && (len(lines) != 1 || lines[0]["role"] != r.role || lines[0]["epoch"] != float64(6) || lines[0]["highestEpoch"] != float64(7)) {
					t.Fatalf("the superseded lines are %v, want one with the role %s and the epochs 6 and 7 where the record is left out", lines, r.role)
				}
				if got := epochOf(t, r.runner, claim.Token(r.role)); got != tc.question {
					t.Fatalf("the highest epoch of the role is %d, want %d", got, tc.question)
				}
			})
		}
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
			told, lines := tellOwnerLogged(t, rig, newRoleService(t, serviceDelivers("ses-owner", 6)), nil)
			if told != tc.want {
				t.Fatalf("the owner step counts as told to %q, want %q", told, tc.want)
			}
			if want := map[bool]int{true: 2, false: 0}[tc.want == ""]; len(lines) != want {
				t.Fatalf("the log has %d superseded lines, want %d, one for each record that is left out: %v", len(lines), want, lines)
			}
		})
	}

	t.Run("the owner step, a newer holder seen between the notice's record and the mark", func(t *testing.T) {
		t.Parallel()
		base := time.Now().UTC().Truncate(time.Second)
		rig := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)})
		told, lines := tellOwnerLogged(t, rig, newRoleService(t, serviceDelivers("ses-owner", 6)), func(ctx context.Context, _ pgx.Tx, _ workerevent.Event) error {
			pg.OnCommit(ctx, func() { rig.exec(`update role_epochs set epoch = 7 where role = $1`, string(rig.token)) })
			return nil
		})
		if told != "" || len(lines) != 1 || lines[0]["epoch"] != float64(6) || lines[0]["highestEpoch"] != float64(7) {
			t.Fatalf("the owner step counts as told to %q with the superseded lines %v, want nobody and one line with the epochs 6 and 7", told, lines)
		}
	})

	t.Run("a message under the project's own key raises the controller's epoch", func(t *testing.T) {
		t.Parallel()
		r := toTheControllerRow.served(t, serviceDelivers("ses_controller", 6))
		if _, err := r.runner.pool.Exec(t.Context(), `update outbox set issue = 'LEGION' where id = $1`, r.id); err != nil {
			t.Fatal(err)
		}
		// The keeper writes to a closed pool, so it keeps no epoch: only the commit of the record of
		// whom the message reached can raise it, which is what a key that is no issue's must still do.
		closed := isolatedOutboxPool(t)
		closed.Close()
		r.runner.notices = epochKeeper{Roles: r.service, pool: closed, log: quietLogger()}
		seen := watched(r)
		r.run(t, 0)
		if len(seen.events) != 0 || r.waits(t) {
			t.Fatalf("the worker lane has %+v and the message waits: %t; want no event for a key that is no issue's, and the row finished", seen.events, r.waits(t))
		}
		if got := epochOf(t, r.runner, claim.Token(r.role)); got != 6 {
			t.Fatalf("the highest epoch of the controller is %d, want 6 from the record's own commit", got)
		}
	})

	t.Run("a running controller whose fresh session is refused starts again at its keeper's next pass", func(t *testing.T) {
		t.Parallel()
		pool, sup, rt, held := runningControllerHeldElsewhere(t)
		token := held.Token
		asked := 0
		sup.deps.RoleHolder = func(context.Context, string) (notify.Holder, error) {
			asked++
			if asked == 2 {
				seenEpoch(t, &outbox{pool: pool}, string(token), 6)
				return notify.Holder{Session: "ses_other", State: notify.StateLive, Epoch: 5, Side: notify.RoleService}, nil
			}
			return notify.Holder{Session: "ses_other", State: notify.StateLive, Epoch: uint64(min(4+asked, 6)), Side: notify.RoleService}, nil
		}
		startHeldController(t, sup, held)
		k := newControllerKeeper(t.Context(), sup, "legion", controllerRetryFirst, quietLogger())
		m, _ := sup.Machine(token)
		if err := m.Handle(t.Context(), supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator}); !errors.Is(err, supervise.ErrForgetWaitsForRole) {
			t.Fatalf("the fresh session = %v, want it refused, since a newer holder was seen after the process ended", err)
		}
		if c := controllerOf(t, sup); c.Session != held.Session || c.State != supervise.StateQueued {
			t.Fatalf("UNKNOWN: the refused clear left the controller %s on %q, want it queued on %s, or this case tests nothing", c.State, c.Session, held.Session)
		}
		keepOnce(t, k)
		testwait.Returns(t, "the controller's decisions in flight to end", m.Wait)
		if c := controllerOf(t, sup); c.Session != "" || c.Abandoned.Session != held.Session || len(rt.CallsOf("Spawn")) != 1 || len(rt.CallsOf("Resume")) != 0 {
			t.Fatalf("after the keeper's pass the controller is %s on %q with %d spawns and %d resumes, want one fresh agent and %s left behind",
				c.State, c.Session, len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")), held.Session)
		}
	})

	t.Run("a fresh session whose second question is answered with a lower epoch than its first", aFreshSessionAnsweredLowerTheSecondTime)
	t.Run("a record that is written again after a question named a higher epoch", anOwedRecordAfterAHigherEpoch)
	t.Run("an epoch that the store does not keep", anEpochThatIsNotKept)
	t.Run("the outbox and the claims that the daemon's start builds", theStartKeepsEachEpoch)
	t.Run("an answer without an epoch asks nothing of the store", func(t *testing.T) {
		t.Parallel()
		k := epochKeeper{Roles: newRoleService(t, serviceDelivers("ses_live", 0)), log: quietLogger()}
		if _, err := k.Publish(t.Context(), notify.RoleTopicPrefix+"legion-legion-controller", "words", "words", "key"); err != nil {
			t.Fatal(err)
		}
		if _, err := k.RoleHolder(t.Context(), "legion-legion-controller"); err != nil {
			t.Fatal(err)
		}
	})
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

	t.Run("a message for an agent's phase that the daemon itself holds back ends at its hour", func(t *testing.T) {
		t.Parallel()
		runner, id, _, _ := queueForAnUnheldSession(t, func(claim.Token) record.OutboxPayload {
			return record.PhaseEnded{Role: claim.RoleTester, From: endedByTheWait.From, To: endedByTheWait.To, Reason: endedByTheWait.Reason}
		})
		service := newRoleService(t, serviceDelivers("ses-shared", 0))
		runner.notices = service
		runRowAt(t, runner, id, 0)
		if _, waits := outboxRowOf(t, runner.pool, id); !waits {
			t.Fatal("the held message ended within its hour")
		}
		runRowAt(t, runner, id, 61*time.Minute)
		if _, waits := outboxRowOf(t, runner.pool, id); waits || len(service.keys()) != 0 {
			t.Fatalf("after its hour the held message waits: %t, and went out under %v; want it ended with no send", waits, service.keys())
		}
	})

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

type alertRig struct {
	t      *testing.T
	runner *outbox
	alerts *fleetalert.Writer
	logs   *syncBuffer
	start  time.Time
}

func (r *servedRow) alerting(t *testing.T) *alertRig {
	t.Helper()
	a := &alertRig{t: t, logs: &syncBuffer{}, start: time.Now()}
	a.alerts = fleetalert.New(slog.New(slog.NewJSONHandler(a.logs, nil)), "LEGION")
	sup := r.runner.supervisor
	if sup == nil {
		sup, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	}
	w := &workflowRuntime{pool: r.runner.pool, records: r.runner.records, projectID: r.runner.project, dispatchProject: r.runner.dispatchProject,
		stateDir: t.TempDir(), log: quietLogger()}
	w.attach(&supervision{supervisor: sup, log: quietLogger(), alerts: a.alerts})
	a.runner = w.outbox
	a.runner.notices, a.runner.owedDelivered, a.runner.corePoint, a.runner.coreNow = r.service, r.runner.owedDelivered, r.runner.corePoint, r.runner.coreNow
	return a
}

func (a *alertRig) at(after time.Duration) {
	a.t.Helper()
	a.runner.now = func() time.Time { return a.start.Add(after) }
	if err := a.runner.RunOnce(a.t.Context()); err != nil {
		a.t.Fatalf("run the due rows: %v", err)
	}
	a.runner.sweep(a.t.Context())
}

func (a *alertRig) opened() []map[string]any {
	a.t.Helper()
	return slices.DeleteFunc(loggedLines(a.t, a.logs.String(), fleetalert.Prefix), func(line map[string]any) bool { return line["probe"] != nil })
}

func (a *alertRig) wantOpened(when string, want int) {
	a.t.Helper()
	if lines := a.opened(); len(lines) != want {
		a.t.Fatalf("%s %d alerts have opened, want %d: %v", when, len(lines), want, lines)
	}
}

func (a *alertRig) wantClosed(when, fault string) {
	a.t.Helper()
	alert, _ := sendFaultAlert(fault)
	if !a.alerts.Open(alert, "", "probe", true) {
		a.t.Fatalf("%s the alert for %s is still open", when, fault)
	}
	a.alerts.Close(alert, "")
}

type faultsUnreadOnce struct {
	record.Store
	failed bool
}

func (s *faultsUnreadOnce) SendFaults(ctx context.Context, tx pgx.Tx, project string) ([]record.WaitingFault, error) {
	if !s.failed {
		s.failed = true
		return nil, errors.New("the store did not answer")
	}
	return s.Store.SendFaults(ctx, tx, project)
}

func rowNamed(t *testing.T, name string) refusalRow {
	t.Helper()
	i := slices.IndexFunc(refusalRows, func(r refusalRow) bool { return r.name == name })
	if i < 0 {
		t.Fatalf("UNKNOWN: no sender is called %q", name)
	}
	return refusalRows[i]
}

// toTheControllerRow is a message someone sends the project's controller. The daemon sends its
// controller no notice of its own; a message addressed to the controller goes out to its role.
var toTheControllerRow = refusalRow{name: "a role message to the controller", kind: record.OutboxKind("role_message"), queue: queueToTheController}

func queueToTheController(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener.holds("legion-legion-controller", "ses_controller")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "legion-legion-controller", Body: "LEGION-2 waits for its planner"}, time.Now()))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: listener.publisher,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return runner, noticeRowID(t, pool), "notifications.role.legion-legion-controller"
}

func TestTheStartFindsAWrongSetupAndNoMessageIsLost(t *testing.T) {
	t.Parallel()
	for _, reply := range []roleReply{serviceCaller, serviceProject, serviceUnreadable} {
		t.Run(reply.name+" while the daemon runs", func(t *testing.T) {
			t.Parallel()
			r := rowNamed(t, "a hook prompt").served(t, reply)
			for i, role := range []claim.Role{claim.RoleReviewer, claim.RoleTester} {
				enqueueOutbox(t, r.runner.pool, r.runner.records, mustOutboxRow(t, "LEGION-208", record.PhaseEnded{Role: role, From: endedByTheWait.From,
					To: endedByTheWait.To, Reason: endedByTheWait.Reason}, time.Now().Add(time.Duration(i)*time.Second)))
			}
			a := r.alerting(t)
			a.at(time.Minute)
			a.at(30 * time.Minute)
			a.wantOpened("after half an hour", 0)
			a.at(62 * time.Minute)
			a.at(90 * time.Minute)
			a.wantOpened("for one fault", 1)
			line := a.opened()[0]
			if line["roles"] != float64(3) || line["oldestRole"] != r.role || !strings.Contains(fmt.Sprint(line["case"]), fmt.Sprint(line["fault"])) {
				t.Fatalf("the alert is %v, want it to name the fault, three roles and %s as the oldest", line, r.role)
			}
			if queued := outboxRowsOfKindAnywhere(t, r.runner.pool, record.OutboxKindControllerNotice); queued != 0 {
				t.Fatalf("%d notices wait for the controller, want none", queued)
			}
			var lastError string
			if err := r.runner.pool.QueryRow(t.Context(), `select last_error from outbox where id = $1`, r.id).Scan(&lastError); err != nil {
				t.Fatalf("the message is lost: %v", err)
			}
			if names, want := strings.Contains(lastError, "ENVOY_ROLE_TRUSTED_SCOPES"), reply.name == serviceCaller.name; names != want || !strings.Contains(lastError, "do not fit") {
				t.Fatalf("the error of the waiting message is %q, want it to name releases that do not fit, and the setting: %t", lastError, want)
			}

			r.service.answers(serviceDelivers("ses_live", 0))
			a.at(95 * time.Minute)
			if reached := r.service.keysThatReached("ses_live"); len(reached) != 3 {
				t.Fatalf("%d of the three messages reached their role once the setup was right: %v", len(reached), reached)
			}
			a.wantClosed("once nothing waits", fmt.Sprint(line["fault"]))
		})
	}

	t.Run("a merge-conflict notice, refused at the question who holds the role", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, "a merge-conflict notice").served(t, serviceDelivers("ses_live", 0))
		r.service.unread = &notify.SetupError{Fault: notify.FaultCaller, Role: r.role, Fix: "a row is missing"}
		a := r.alerting(t)
		a.at(5 * time.Minute)
		a.at(66 * time.Minute)
		a.wantOpened("after an hour of refused questions", 1)
		if line := a.opened()[0]; line["oldestRole"] != r.role || line["roles"] != float64(1) || len(r.service.keys()) != 0 {
			t.Fatalf("the alert is %v and the message went out under %v, want %s alone in it and no send", line, r.service.keys(), r.role)
		}
		r.service.unread = nil
		r.service.answers(serviceDelivers(r.target, 0))
		a.at(80 * time.Minute)
		if r.waits(t) {
			t.Fatal("the message waits, though its role's holder can be read")
		}
		a.wantClosed("once nothing waits", notify.FaultCaller)
	})

	t.Run("a repaired setup, and a message that then waits for its holder", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, "a merge-conflict notice").served(t, serviceCaller)
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(50 * time.Minute)
		r.service.answers(serviceUnclaimed)
		a.at(58 * time.Minute)
		a.at(70 * time.Minute)
		a.at(3 * time.Hour)
		a.wantOpened("while the message waits for its holder", 0)

		r.service.answers(serviceCaller)
		a.at(4 * time.Hour)
		a.at(4*time.Hour + 50*time.Minute)
		a.wantOpened("within an hour of the second fault", 0)
		r.service.answers(serviceUnavailable)
		a.at(5*time.Hour + 10*time.Minute)
		a.wantOpened("after an hour whose last answer decided nothing", 1)
		r.service.answers(serviceUnclaimed)
		a.at(5*time.Hour + 30*time.Minute)
		a.wantClosed("once the message waits for its holder again", notify.FaultCaller)
		if !r.waits(t) {
			t.Fatal("the message ended, want it to wait for its holder")
		}
	})

	t.Run("a setup fault, and then a wait for the holder that the question alone says", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, "a merge-conflict notice").served(t, serviceCaller)
		a := r.alerting(t)
		a.at(5 * time.Minute)
		a.at(50 * time.Minute)
		sends := len(r.service.sends())
		r.service.holds(r.role, "ses_other", 0)
		a.at(60 * time.Minute)
		a.at(3 * time.Hour)
		if again := len(r.service.sends()); again != sends || sends == 0 || !r.waits(t) {
			t.Fatalf("%d and then %d sends reached the service and the row waits: %t; want none while another session holds the role, and the row waiting", sends, again-sends, r.waits(t))
		}
		a.wantOpened("while the message waits for its holder", 0)
	})

	t.Run("a message whose role changes while it waits for the setup", func(t *testing.T) {
		t.Parallel()
		r := toTheControllerRow.served(t, serviceCaller)
		row := claimedRow(t, r.runner, r.id)
		since := time.Now().UTC().Truncate(time.Second)
		for i, role := range []string{"legion-legion-legion-1-architect", "legion-legion-legion-2-architect"} {
			if err := store.Transact(t.Context(), r.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.runner.records.SettleSendFault(ctx, tx, row.ID, row.LeaseToken, &record.SendFault{Fault: notify.FaultCaller, Role: role, Since: since.Add(time.Duration(i) * time.Hour)})
			}); err != nil {
				t.Fatal(err)
			}
		}
		waiting, err := store.ReadOnly(t.Context(), r.runner.pool, "read the setup faults", func(ctx context.Context, tx pgx.Tx) ([]record.WaitingFault, error) {
			return r.runner.records.SendFaults(ctx, tx, r.runner.dispatchProject)
		})
		if err != nil || len(waiting) != 1 || waiting[0].Role != "legion-legion-legion-2-architect" || !waiting[0].Since.Equal(since) {
			t.Fatalf("the faults are %+v, %v; want the second architect's, met since %s", waiting, err, since)
		}
	})

	t.Run("the way back to the listener", func(t *testing.T) {
		t.Parallel()
		r := toTheControllerRow.served(t, serviceCaller)
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(63 * time.Minute)
		a.wantOpened("after an hour on the service's side", 1)
		listener := newListenerStandIn(t, 0, "")
		listener.answersAsRoleService(refusedUnclaimed)
		listener.holds(r.role, r.target)
		a.runner.notices, a.runner.records = listener.publisher, &faultsUnreadOnce{Store: a.runner.records}
		a.runner.now = func() time.Time { return a.start.Add(80 * time.Minute) }
		a.runner.sweep(t.Context())
		var marked int
		if err := a.runner.pool.QueryRow(t.Context(), `select count(*) from outbox where send_fault is not null`).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if marked != 0 {
			t.Fatalf("%d messages still wait for a fault of the role service after the first sweep on the listener's side, want none before a row has run", marked)
		}
		a.wantClosed("after the first sweep on the listener's side, though a read of the faults may fail", notify.FaultCaller)
	})
}

func queueForAnUnheldSession(t *testing.T, payload func(tester claim.Token) record.OutboxPayload) (runner *outbox, id int64, topic string, freed func()) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, true)
	putOutboxIssue(t, pool, records, runningRoot("LEGION-209", endedByTheWait.From))
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateQueued, Generation: 1, Session: "ses-shared"}
	if _, err := st.PutClaim(t.Context(), c); err != nil {
		t.Fatalf("store the tester's claim: %v", err)
	}
	other := mustClaimToken(t, "LEGION-210", claim.RoleTester)
	if holders, err := st.HoldSessions(t.Context(), "legion", other, supervise.RecordedHolds(c.Session, c.SessionFile)); err != nil || holders[0] != other {
		t.Fatalf("UNKNOWN: hold the session for another claim: %v %v", holders, err)
	}
	loadOverMachine(t, sup, token)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-209", payload(token), time.Now()))
	runner = &outbox{supervisor: sup, project: "legion", dispatchProject: "LEGION", pool: pool, records: records, log: quietLogger(), now: time.Now}
	return runner, noticeRowID(t, pool), notify.RoleTopicPrefix + string(token), func() {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `delete from claim_sessions where claim = $1`, string(other)); err != nil {
			t.Fatalf("end the hold: %v", err)
		}
	}
}

func TestASendAfterTheDaemonsOwnHoldKeepsItsKey(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("a kept message: %t", keep), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			runner, id, topic, freed := queueForAnUnheldSession(t, func(tester claim.Token) record.OutboxPayload {
				return record.RoleMessage{Role: string(tester), Body: "message"}
			})
			first := publishKey(t, runner.pool, id)
			listener := newListenerStandIn(t, 0, "")
			listener.answersAsRoleService(answeredTaken).holderTakes()
			runner.notices = listener.publisher
			send := runner.publishTo
			if keep {
				send = runner.publishKept
			}
			row := claimedRow(t, runner, id)
			_, held := send(ctx, row, topic, "message", "message")
			if held == nil || len(listener.publishes()) != 0 {
				t.Fatalf("UNKNOWN: the held topic was published to: %v", held)
			}
			if err := runner.retry(ctx, row, held); err != nil {
				t.Fatalf("settle the held attempt: %v", err)
			}
			freed()
			later := time.Now().Add(5 * time.Minute)
			runner.now = func() time.Time { return later }
			if _, err := send(ctx, claimedRow(t, runner, id), topic, "message", "message"); err != nil {
				t.Fatalf("the send after the hold = %v", err)
			}
			if keys := publishedKeys(listener); !slices.Equal(keys, []string{first}) {
				t.Fatalf("the send after the hold went out under %v, want once under %s", keys, first)
			}
		})
	}
}
