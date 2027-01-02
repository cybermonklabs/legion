package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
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
	for _, served := range []bool{true, false} {
		t.Run(fmt.Sprintf("what each side gets, with role_service: %t", served), func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 200, `{"holder":"ses_live"}`)
			service := rolestandin.New(t, "legion", rolestandin.Delivers("ses_live", 0))
			const role = "legion-legion-controller"
			listener.holds(role, "ses_live")
			service.Holds(role, "ses_live", notify.StateLive, 0)
			p, pool := plan{project: "legion"}, isolatedOutboxPool(t)
			if served {
				p.roleService = service.Client()
			}
			for _, topic := range []string{notify.StateTopic("legion"), notify.WorkerTopic("legion"), notify.RoleTopicPrefix + role} {
				if _, err := p.roles(listener.url, pool, quietLogger()).Publish(t.Context(), topic, "words", map[string]string{}, "key of "+topic); err != nil {
					t.Fatalf("publish on %s: %v", topic, err)
				}
			}
			if _, err := p.roles(listener.url, pool, quietLogger()).PublishKept(t.Context(), notify.RoleTopicPrefix+role, "words", map[string]string{}, "kept"); err != nil {
				t.Fatalf("the kept send: %v", err)
			}
			if holder, err := p.roleHolder(listener.url, pool, quietLogger())(t.Context(), role); err != nil || holder.Session != "ses_live" {
				t.Fatalf("the holder = %+v, %v; want ses_live", holder, err)
			}
			if got := controllerProber(config.Config{EnvoyURL: listener.url}, p, pool, quietLogger()).Probe(t.Context(), "ses_live"); got != controller.Live {
				t.Fatalf("the controller is %s, want live", got)
			}
			both, roles := []string{notify.StateTopic("legion"), notify.WorkerTopic("legion")}, []string{notify.RoleTopicPrefix + role, notify.RoleTopicPrefix + role}
			published, asked := listener.topics()
			want, wantAsked, wantSends := both, 0, 2
			if !served {
				want, wantAsked, wantSends = slices.Concat(both, roles), 2, 0
			}
			if !slices.Equal(published, want) || len(asked) != wantAsked || len(service.Sends()) != wantSends || service.Asked() != 2-wantAsked {
				t.Fatalf("the listener got %v and %d questions, and the role service %d sends and %d questions; want %v and %d, and %d and %d",
					published, len(asked), len(service.Sends()), service.Asked(), want, wantAsked, wantSends, 2-wantAsked)
			}
		})
	}
	t.Run("a role message that the NATS client refuses for its length", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, "a role message").served(t, rolestandin.Delivers("ses_live", 0))
		if _, err := r.runner.pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{body}', to_jsonb(repeat('a', $2::int))) where id = $1`,
			r.id, rolestandin.MaxPayload); err != nil {
			t.Fatalf("make the message longer than the NATS server takes: %v", err)
		}
		seen := watched(r)
		r.run(t, 0)
		if r.waits(t) {
			t.Fatalf("the row waits for %q, want it to end: the client refuses the message however often it is sent", r.lastError(t))
		}
		if said := seen.logs.String(); !strings.Contains(said, messageRefusedLine) || !strings.Contains(said, nats.ErrMaxPayload.Error()) {
			t.Fatalf("the log is %q, want the message refused with %q", said, nats.ErrMaxPayload)
		}
		published, asked := r.listener.topics()
		if sends := r.service.Sends(); len(sends) != 0 || len(published) != 0 || len(asked) != 0 {
			t.Fatalf("the role service got %d sends, and the listener the publishes %v and the questions %v; want none", len(sends), published, asked)
		}
	})
	for _, row := range refusalRows {
		for _, tc := range []struct {
			reply rolestandin.Reply
			want  string
		}{
			{serviceUnclaimed(), twin(row, refusedUnclaimed)}, {serviceGone(), twin(row, refusedGone)}, {serviceLapsed(), twin(row, refusedLapsed)},
			{serviceMode(), twin(row, refusedCapability)}, {serviceTooLarge(), twin(row, refusedTooLarge)},
			{serviceKeyTaken(), twin(row, refusedLost)}, {serviceUnknownWord(), twin(row, refusedStopped)},
			{serviceUnavailable(), twin(row, answeredBusDown)}, {serviceLimited(), twin(row, answeredBusDown)}, {serviceMaybeStored(), twin(row, answeredMaybe)},
			{serviceBroken, twin(row, answeredClaimUnread)}, {serviceSilent, twin(row, answeredNot)},
			{serviceCaller(), newKey}, {serviceProject(), newKey}, {serviceUnreadable, newKey}, {serviceForbidden, newKey}, {serviceConflict, newKey},
			{serviceStored(), ends}, {serviceEnded(), ends},
		} {
			t.Run(row.name+", "+tc.reply.Name, func(t *testing.T) {
				t.Parallel()
				r := row.served(t, tc.reply)
				first := publishKey(t, r.runner.pool, r.id)
				r.run(t, 0)
				t.Cleanup(func() {
					if published, asked := r.listener.topics(); len(published) != 0 || len(asked) != 0 {
						t.Errorf("the listener got the publishes %v and the questions %v, want none", published, asked)
					}
				})
				waits := r.waits(t)
				if waits == (tc.want == ends) {
					t.Fatalf("after the answer the row waits: %t; want: %s", waits, tc.want)
				}
				if waits && !strings.Contains(r.lastError(t), string(notify.RoleService)) && !strings.Contains(r.lastError(t), "until the release's bound") {
					t.Fatalf("the row waits for %q, which does not name the role service", r.lastError(t))
				}
				if tc.want == ends {
					if keys := r.service.Keys(); !slices.Equal(keys, []string{first}) {
						t.Fatalf("the ended send went out under %v, want once under %s", keys, first)
					}
					return
				}
				r.service.Answers(rolestandin.Delivers(r.target, 0))
				r.run(t, 5*time.Minute)
				second := first
				if tc.want == newKey {
					second = record.AfterRefusals(first, 1)
				}
				if keys := r.service.Keys(); !slices.Equal(keys, []string{first, second}) || r.waits(t) {
					t.Fatalf("the send went out under %v and still waits: %t; want %s, then %s, and the row finished", keys, r.waits(t), first, second)
				}
				if reached := r.service.KeysThatReached(r.target); !slices.Equal(reached, []string{second}) {
					t.Fatalf("%s got the message under %v, want once under %s", r.target, reached, second)
				}
			})
		}
		t.Run(row.name+", the listener's error 503", func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			listener.answersAsRoleService(answeredBusDown)
			runner, id, topic := row.queue(t, listener)
			if role := strings.TrimPrefix(topic, notify.RoleTopicPrefix); row.heldMessage {
				listener.holds(role, launchSession(t, runner, role))
			}
			r := &servedRow{refusalRow: row, runner: runner, id: id}
			r.run(t, 0)
			if said := r.lastError(t); !strings.Contains(said, "listener") {
				t.Fatalf("the row waits for %q, which does not name the listener", said)
			}
		})
		restarts := []time.Duration{5 * time.Minute}
		if row.kind.KeptForRole() {
			restarts = append(restarts, 70*time.Minute)
		}
		for i := range 2 * len(restarts) {
			toService, after := i%2 == 0, restarts[i/2]
			t.Run(fmt.Sprintf("%s, no answer and %s later a restart with the other setting, to the role service: %t", row.name, after, toService), func(t *testing.T) {
				t.Parallel()
				listener := newListenerStandIn(t, 0, "")
				onListener := listener.answersAsRoleService(answeredNot)
				runner, id, topic := row.queue(t, listener)
				r := &servedRow{refusalRow: row, runner: runner, id: id, topic: topic, service: rolestandin.New(t, "legion", serviceSilent)}
				role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
				for held, session := range listener.holders {
					r.service.Holds(held, session, notify.StateLive, 0)
				}
				if row.heldMessage {
					listener.holds(role, launchSession(t, runner, role))
					r.service.Holds(role, launchSession(t, runner, role), notify.StateLive, 0)
				}
				if !toService {
					runner.notices = plan{roleService: r.service.Client()}.roles(listener.url, runner.pool, quietLogger())
				}
				r.run(t, 0)
				r.runner = restarted(runner)
				if toService {
					r.runner.notices = plan{roleService: r.service.Client()}.roles(listener.url, runner.pool, quietLogger())
				} else {
					r.runner.notices = listener.publisher
				}
				r.service.Answers(rolestandin.Example("delivered to a holder that the listener hides from the caller"))
				onListener.holderTakes()
				r.run(t, after)
				onTheListener, onTheService := listener.publishes(), r.service.Sends()
				if runner.release != nil {
					if len(onTheListener)+len(onTheService) != 1 || r.waits(t) {
						t.Fatalf("the listener got %d sends and the role service %d, and the row waits: %t; want no second ask of a release that the restart ended", len(onTheListener), len(onTheService), r.waits(t))
					}
					return
				}
				if len(onTheListener) != 1 || len(onTheService) != 1 || r.waits(t) {
					t.Fatalf("the listener got %d sends and the role service %d, and the row waits: %t; want one each and the row finished", len(onTheListener), len(onTheService), r.waits(t))
				}
				if a, b := onTheListener[0], onTheService[0]; a.DedupeKey != b.Key || rolecaller.OneLineSummary(a.Message) != b.Message || *a.Payload != b.Payload {
					t.Fatalf("the two sides got %q (%s, %s) and %q (%s, %s); want one id and one text", a.DedupeKey, a.Message, *a.Payload, b.Key, b.Message, b.Payload)
				}
			})
		}
	}
}

func TestASendThatTheListenerCallsEndedIsNotRepeated(t *testing.T) {
	t.Parallel()
	for _, row := range refusalRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := row.served(t, serviceSilent)
			first, seen, listener := publishKey(t, r.runner.pool, r.id), watched(r), r.sentToTheListener(answeredNot)
			r.run(t, 0)
			if !r.waits(t) {
				t.Fatal("UNKNOWN: the message ended, though no answer has decided about it")
			}
			listener.answer(answeredEnded)
			r.run(t, 5*time.Minute)
			if keys := publishedKeys(r.listener); !slices.Equal(keys, []string{first, first}) || r.waits(t) {
				t.Fatalf("the message went out under %v and still waits: %t; want it twice under %s, and the row finished", keys, r.waits(t), first)
			}
			if lines := loggedMessages(t, seen.logs.String(), "outbox message ended"); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["reason"]), "has ended unread (expired)") {
				t.Errorf("the log tells of the end with %v, want one line with the listener's words", lines)
			}
			for _, event := range seen.events {
				if event.Session != "" {
					t.Errorf("the worker lane says that %s has the message: %+v", event.Session, event)
				}
			}
		})
	}
}

func TestStoredEndsTheSendAndTellsNobody(t *testing.T) {
	t.Parallel()
	rows := slices.Clone(refusalRows)
	for _, notice := range noticesNobodyHolds {
		rows = append(rows, notice.refusalRow)
	}
	for _, reply := range []rolestandin.Reply{serviceStored(), serviceEnded(), serviceEndedUnread()} {
		var reasons []any
		if reply.Answer.Reason != "" {
			reasons = []any{reply.Answer.Reason}
		}
		for _, row := range rows {
			t.Run(reply.Name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				r := row.served(t, reply)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
				seen := watched(r)
=======
				var told []workerevent.Event
				r.runner.queueWorkerEvent = func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
					told = append(told, event)
					return nil
				}
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
				starts := roleStarts(t, r.runner)
				r.run(t, 0)
				if sends := r.service.Sends(); len(sends) != 1 || r.waits(t) {
					t.Fatalf("the send went out %d times and the row waits: %t; want one send and the row finished", len(sends), r.waits(t))
				}
				for _, event := range seen.events {
					if reply.Name != serviceStored().Name {
						t.Errorf("the worker lane tells of a send that the service ended: %+v", event)
					}
					if event.Session != "" {
						t.Errorf("the worker lane says that %s has the message: %+v", event.Session, event)
					}
				}
				var warned []any
				for _, line := range loggedMessages(t, seen.logs.String(), "outbox message ended") {
					if line["level"] == slog.LevelWarn.String() {
						warned = append(warned, line["reason"])
					}
				}
				if !slices.Equal(warned, reasons) {
					t.Errorf("the log warns of an end for %v, want %v", warned, reasons)
				}
				if got := roleStarts(t, r.runner); got != starts || keptDecisionCount(t, r.runner) != 0 {
					t.Fatalf("the answer queued %d starts and parked %d decisions, want none", got-starts, keptDecisionCount(t, r.runner))
				}
			})
		}

		t.Run(reply.Name+", a conflict notice", func(t *testing.T) {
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

		t.Run(reply.Name+", a conflict notice whose answer is heard only once a new launch is ready", func(t *testing.T) {
			t.Parallel()
			unheard := reply
			unheard.Unheard = true
			r := rowNamed(t, "a merge-conflict notice").served(t, unheard)
			r.run(t, 0)
			first, err := r.runner.heldClaim(t.Context(), nil, claim.Token(r.role))
			if err != nil {
				t.Fatal(err)
			}
			relaunchedOn(t, r.runner, r.role, "ses_second")
			r.service.Holds(r.role, launchSession(t, r.runner, r.role), notify.StateLive, 0)
			r.runner = restarted(r.runner)
			r.service.Answers(reply)
			r.run(t, 5*time.Minute)
			if keys := r.service.Keys(); len(keys) != 2 || keys[0] != keys[1] || r.waits(t) {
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

		t.Run(reply.Name+", the decisions of a catch-up", func(t *testing.T) {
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
			service := rolestandin.New(t, "legion", reply)
			runner := ownerRunner(pool, records, service.Client(), sup, time.Now)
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

		t.Run(reply.Name+", the owner step", func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Second)
			r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)})
			if session := tellOwner(t, r, rolestandin.New(t, "legion", reply)); session != "" {
				t.Fatalf("the owner step counts as told to %s, want nobody", session)
			}
		})
	}
}

func tellOwner(t *testing.T, r *acceptanceRig, service *rolestandin.Service) (told string) {
	t.Helper()
	told, _ = tellOwnerLogged(t, r, service, nil)
	return told
}

func tellOwnerLogged(t *testing.T, r *acceptanceRig, service *rolestandin.Service, event workerEventQueue) (told string, superseded []map[string]any) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Key, Issue: r.issue.Key,
		Role: claim.RoleArchitect, State: supervise.StateIdle, Session: "ses-owner", SessionFile: "/tmp/ses-owner.jsonl", Generation: 1}); err != nil {
		t.Fatalf("create the owner's claim: %v", err)
	}
	runner := ownerRunner(r.pool, r.records, service.Client(), sup, time.Now)
	logs := &syncBuffer{}
	runner.log, runner.queueWorkerEvent = slog.New(slog.NewJSONHandler(logs, nil)), event
	step := &record.NoticeStep{Task: r.task, Kind: "step", Place: 5, Starts: 1}
	notice := record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleArchitect, Reason: "accept the widget", OwnerStep: step}
	row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, notice, time.Now()))
	if err := runner.notice(r.ctx, row, notice); err != nil {
		t.Fatalf("run the owner step's notice: %v", err)
	}
	if sends := service.Sends(); len(sends) != 1 {
		t.Fatalf("the owner step went out %d times, want once", len(sends))
	}
	if err := r.pool.QueryRow(r.ctx, `select owner_told_session from step_starts where issue = $1 and kind = 'step' and attempt = row(5, 1)::retained_attempt`,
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
			r := notice.served(t, rolestandin.Delivers("ses_live", tc.answers))
			seenEpoch(t, r.runner, r.role, tc.seen)
			const other = "legion-legion-legion-2-tester"
			seenEpoch(t, r.runner, other, 3)
			settled := func() {}
			if tc.raceTo != 0 {
				r.service.OnAnswer(func(rolestandin.Reply) { settled = raiseUntilTheWriteWaits(t, r, tc.raceTo) })
			}
			seen := watched(r)
			r.run(t, 0)
			settled()
			if keys := r.service.Keys(); len(keys) != 1 || r.waits(t) {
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
		r := notice.served(t, rolestandin.Delivers("ses_live", 6))
		seenEpoch(t, r.runner, r.role, 5)
		raised := make(chan error, 1)
		var overtaken bool
		var recorded []string
		r.runner.queueWorkerEvent = func(ctx context.Context, tx pgx.Tx, event workerevent.Event) error {
			pg.OnCommit(ctx, func() { recorded = append(recorded, event.Session) })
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
			testwait.Eventually(t, "the raise to epoch 7 to wait for the write that was compared with epoch 6, or to go past it", func() bool {
				select {
				case err := <-raised:
					overtaken = true
					raised <- err
					return true
				default:
				}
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
		if overtaken || !slices.Equal(recorded, []string{"ses_live"}) {
			t.Fatalf("epoch 7 was seen before the write that was compared with epoch 6 ended: %t, and that write recorded the sessions %v; want it to record ses_live before 7 can be seen",
				overtaken, recorded)
		}
		if got := epochOf(t, r.runner, claim.Token(r.role)); got != 7 || r.waits(t) {
			t.Fatalf("the highest epoch of the role is %d and the row waits: %t; want 7 and the row finished", got, r.waits(t))
		}
	})

	t.Run("a later answer with a higher number, for a notice whose record is written already", func(t *testing.T) {
		t.Parallel()
		r := notice.served(t, rolestandin.Delivers("ses_live", 6))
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
		withoutItsRecords := rolestandin.New(t, "legion", rolestandin.Delivers("ses_newer", 8))
		r.runner = restarted(runner)
		r.runner.queueWorkerEvent, r.runner.notices = runner.queueWorkerEvent, withoutItsRecords.Client()
		r.run(t, outboxLease+time.Second)
		if got := epochOf(t, runner, role); got != 8 || len(events) != 1 || len(withoutItsRecords.Sends()) != 1 || r.waits(t) {
			t.Fatalf("after the second answer the epoch is %d with the events %+v and the row waits: %t; want 8, the one record and the row finished", got, events, r.waits(t))
		}
	})

	t.Run("an answer about an earlier holder that comes again after a restart", func(t *testing.T) {
		t.Parallel()
		r := notice.served(t, rolestandin.Delivers("ses_live", 6))
		seenEpoch(t, r.runner, r.role, 7)
		seen := watched(r)
		r.runner.failFinish = func(record.OutboxRow) error { return fmt.Errorf("the daemon stopped before the finish") }
		r.run(t, 0)
		r.runner = restarted(r.runner)
		again := watched(r)
		r.run(t, outboxLease+time.Second)
		if keys := r.service.Keys(); len(keys) != 2 || keys[0] != keys[1] || r.waits(t) {
			t.Fatalf("the message went out under %v and waits: %t; want the same id twice and the row finished", keys, r.waits(t))
		}
		if len(seen.events)+len(again.events) != 0 {
			t.Fatalf("the record of whom the message reached holds %+v and %+v, want none", seen.events, again.events)
		}
	})

	for name, restarts := range map[string]bool{
		"an earlier holder, after a send that reached the later one":               false,
		"an earlier holder, after a send that reached the later one and a restart": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rowNamed(t, "a role message").served(t, rolestandin.Delivers("ses_live", 7))
			first := watched(r)
			r.run(t, 0)
			if r.waits(t) || len(first.events) != 1 || first.events[0].Session != "ses_live" {
				t.Fatalf("UNKNOWN: the first message waits: %t, with the records %+v; want it finished and recorded for ses_live, or this case tests nothing", r.waits(t), first.events)
			}
			enqueueOutbox(t, r.runner.pool, r.runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: r.role, Body: "another message"}, time.Now().Add(-time.Minute)))
			r.id = noticeRowID(t, r.runner.pool)
			if restarts {
				r.runner = restarted(r.runner)
			}
			r.service.Answers(rolestandin.Delivers("ses_former", 6))
			second := watched(r)
			r.run(t, 0)
			if sends := len(r.service.Sends()); sends != 2 || r.waits(t) {
				t.Fatalf("%d sends, and the second message waits: %t; want one for each message and both finished", sends, r.waits(t))
			}
			lines := loggedLines(t, second.logs.String(), "superseded")
			if len(second.events) != 0 || len(lines) != 1 || lines[0]["epoch"] != float64(6) || lines[0]["highestEpoch"] != float64(7) {
				t.Fatalf("the second message is recorded for %+v with the superseded lines %v; want nobody and one line with the epochs 6 and 7", second.events, lines)
			}
		})
	}

	for _, row := range refusalRows {
		if !row.heldMessage {
			continue
		}
		t.Run(row.name+", taken by an earlier holder", func(t *testing.T) {
			t.Parallel()
			r := row.served(t, rolestandin.Delivers("ses_former", 6))
			seenEpoch(t, r.runner, r.role, 7)
			first := publishKey(t, r.runner.pool, r.id)
			r.run(t, 0)
			if !r.waits(t) {
				t.Fatal("the message for one certain session ended on an answer that names another one")
			}
			r.runner = restarted(r.runner)
			r.service.Answers(rolestandin.Delivers(r.target, 7))
			r.run(t, 5*time.Minute)
			if reached := r.service.KeysThatReached(r.target); !slices.Equal(reached, []string{record.AfterRefusals(first, 1)}) || r.waits(t) {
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
				r := row.served(t, rolestandin.Delivers("ses_former", 6))
				seenEpoch(t, r.runner, r.role, 5)
				r.service.Holds(r.role, r.target, notify.StateLive, tc.question)
				seen := watched(r)
				r.run(t, 0)
				if keys := r.service.Keys(); len(keys) != 1 {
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
			told, lines := tellOwnerLogged(t, rig, rolestandin.New(t, "legion", rolestandin.Delivers("ses-owner", 6)), nil)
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
		told, lines := tellOwnerLogged(t, rig, rolestandin.New(t, "legion", rolestandin.Delivers("ses-owner", 6)), func(ctx context.Context, _ pgx.Tx, _ workerevent.Event) error {
			pg.OnCommit(ctx, func() { rig.exec(`update role_epochs set epoch = 7 where role = $1`, string(rig.token)) })
			return nil
		})
		if told != "" || len(lines) != 1 || lines[0]["epoch"] != float64(6) || lines[0]["highestEpoch"] != float64(7) {
			t.Fatalf("the owner step counts as told to %q with the superseded lines %v, want nobody and one line with the epochs 6 and 7", told, lines)
		}
	})

	t.Run("a message under the project's own key raises the controller's epoch", func(t *testing.T) {
		t.Parallel()
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		r := rowNamed(t, "a controller's notice").served(t, rolestandin.Delivers("ses_controller", 6))
=======
		r := toTheControllerRow.served(t, serviceDelivers("ses_controller", 6))
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
	t.Run("an answer that is repeated after a refusal named a later holder", anAnswerRepeatedAfterARefusalNamedALaterHolder)
	t.Run("an epoch that the store does not keep", anEpochThatIsNotKept)
	t.Run("the outbox and the claims that the daemon's start builds", theStartKeepsEachEpoch)
	t.Run("an answer without an epoch asks nothing of the store", func(t *testing.T) {
		t.Parallel()
		k := epochKeeper{Roles: rolestandin.New(t, "legion", rolestandin.Delivers("ses_live", 0)).Client(), log: quietLogger()}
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
		for _, reply := range []rolestandin.Reply{serviceUnavailable(), serviceSilent, serviceBroken, serviceGarbled()} {
			t.Run(row.name+", "+reply.Name+" for more than an hour", func(t *testing.T) {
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
				for _, key := range r.service.Keys() {
					if key != first {
						t.Fatalf("the send went out under %v, want each under %s", r.service.Keys(), first)
					}
				}
				if got := roleStarts(t, r.runner); got != starts || keptDecisionCount(t, r.runner) != 0 {
					t.Fatalf("no answer queued %d starts and parked %d decisions, want none", got-starts, keptDecisionCount(t, r.runner))
				}
				r.service.Answers(rolestandin.Delivers(r.target, 0))
				r.run(t, 5*time.Minute)
				if reached := r.service.KeysThatReached(r.target); !slices.Equal(reached, []string{first}) || r.waits(t) {
					t.Fatalf("%s got the message under %v once the service answered, and it waits: %t; want it once under %s", r.target, reached, r.waits(t), first)
				}
			})
		}
		if !kept {
			continue
		}
		for _, tc := range []struct {
			reply rolestandin.Reply
			ends  bool
		}{{serviceUnclaimed(), true}, {serviceLapsed(), true}, {serviceGone(), true}, {serviceMode(), true}, {serviceTooLarge(), true},
			{serviceKeyTaken(), true}, {serviceUnknownWord(), true}, {serviceForbidden, true}, {serviceConflict, true},
			{serviceCaller(), false}, {serviceProject(), false}, {serviceUnreadable, false}} {
			t.Run(row.name+", "+tc.reply.Name+" as the first answer after its hour", func(t *testing.T) {
				t.Parallel()
				r := row.served(t, serviceSilent)
				r.run(t, 0)
				r.service.Answers(tc.reply)
				r.run(t, 61*time.Minute)
				if waits := r.waits(t); waits == tc.ends {
					t.Fatalf("the message waits: %t after its hour, want: %t", waits, !tc.ends)
				}
			})
		}
	}

	for _, notice := range noticesNobodyHolds {
		for _, reply := range []rolestandin.Reply{serviceUnavailable(), serviceMaybeStored(), serviceSilent, serviceBroken, serviceGarbled()} {
			t.Run(notice.name+", "+reply.Name+", and then the answer that nobody holds its role", func(t *testing.T) {
				t.Parallel()
				r := notice.served(t, reply)
				before := roleStarts(t, r.runner)
				for range 4 {
					r.run(t, 25*time.Minute)
				}
				if parked, starts, sends := keptDecisionCount(t, r.runner), roleStarts(t, r.runner)-before, len(r.service.Keys()); parked != 0 || starts != 0 || sends != 4 || !r.waits(t) {
					t.Fatalf("%d sends without a decision parked %d decisions and queued %d starts, and the row waits: %t; want four, none, none and the row waiting",
						sends, parked, starts, r.waits(t))
				}
				r.service.Answers(serviceUnclaimed())
				r.run(t, 25*time.Minute)
				if parked, starts := keptDecisionCount(t, r.runner), roleStarts(t, r.runner)-before; parked != notice.parked || starts != notice.starts {
					t.Fatalf("UNKNOWN: the answer that nobody holds the role parked %d decisions and queued %d starts, want %d and %d, or this case tests nothing",
						parked, starts, notice.parked, notice.starts)
				}
			})
		}
	}

	t.Run("a message for an agent's phase that the daemon itself holds back ends at its hour", func(t *testing.T) {
		t.Parallel()
		runner, id, _, _ := queueForAnUnheldSession(t, func(tester claim.Token) record.OutboxPayload {
			return record.CapPrompt{Role: claim.RoleTester, Claim: tester, Body: "words"}
		})
		service := rolestandin.New(t, "legion", rolestandin.Delivers("ses-shared", 0))
		runner.notices = service.Client()
		runRowAt(t, runner, id, 0)
		if _, waits := outboxRowOf(t, runner.pool, id); !waits {
			t.Fatal("the held message ended within its hour")
		}
		runRowAt(t, runner, id, 61*time.Minute)
		if _, waits := outboxRowOf(t, runner.pool, id); waits || len(service.Keys()) != 0 {
			t.Fatalf("after its hour the held message waits: %t, and went out under %v; want it ended with no send", waits, service.Keys())
		}
	})

	for _, row := range refusalRows {
		if !row.heldMessage {
			continue
		}
		for name, unread := range map[string]func(*rolestandin.Service, string){
			"the service answers the question who holds the role with unavailable": func(s *rolestandin.Service, _ string) { s.AnswersEachQuestion(leaseUnavailable) },
			"the service answers the question who holds the role with not_allowed": func(s *rolestandin.Service, _ string) { s.AnswersEachQuestion(leaseNotAllowed) },
			"the answer to the question who holds the role cannot be read": func(s *rolestandin.Service, _ string) {
				s.BreaksEachQuestion(rolestandin.Reply{Unheard: true})
			},
			"the service answers the question who holds the role with the error 500": func(s *rolestandin.Service, _ string) {
				s.BreaksEachQuestion(rolestandin.Reply{Code: 500})
			},
			"the service answers the question who holds the role with the error 400": func(s *rolestandin.Service, _ string) {
				s.BreaksEachQuestion(rolestandin.Reply{Code: 400})
			},
			"no answer comes to the question who holds the role": func(s *rolestandin.Service, _ string) { s.Mute(true) },
			"another session that the service has given up holds the role": func(s *rolestandin.Service, role string) {
				s.Holds(role, "ses_deleted", string(native.HolderGone), 0)
			},
		} {
			t.Run(row.name+", "+name, func(t *testing.T) {
				t.Parallel()
				r := row.served(t, rolestandin.Delivers("ses_deleted", 0))
				unread(r.service, r.role)
				starts := roleStarts(t, r.runner)
				for range 3 {
					r.run(t, 25*time.Minute)
				}
				if keys := r.service.Keys(); len(keys) != 0 || !r.waits(t) {
					t.Fatalf("the message for one certain session went out under %v and waits: %t; want no send and the row waiting", keys, r.waits(t))
				}
				if got := roleStarts(t, r.runner); got != starts || keptDecisionCount(t, r.runner) != 0 {
					t.Fatalf("the unread question queued %d starts and parked %d decisions, want none", got-starts, keptDecisionCount(t, r.runner))
				}
			})
		}
	}
}

func TestNothingGoesOutBeforeTheTimeThatTheRoleServiceNames(t *testing.T) {
	t.Parallel()
	limited := func(wait uint64) rolestandin.Reply {
		reply := serviceLimited()
		reply.Answer.RetryAfterMS = wait
		return reply
	}
	ready := func(t *testing.T, r *servedRow) {
		t.Helper()
		if err := r.runner.releaseWaiting(context.Background(), claim.Token(r.role)); err != nil {
			t.Errorf("release the notices of %s: %v", r.role, err)
		}
	}
	const tenMinutes = 600_000
	for name, tc := range map[string]struct {
		sender string
		wait   uint64
		wake   func(t *testing.T, r *servedRow)
	}{
		"its architect is ready after the answer": {"an architect's notice", tenMinutes, func(t *testing.T, r *servedRow) {
			r.run(t, 0)
			ready(t, r)
		}},
		"its architect is ready during the send": {"an architect's notice", tenMinutes, func(t *testing.T, r *servedRow) {
			r.service.OnAnswer(func(rolestandin.Reply) { ready(t, r) })
			r.run(t, 0)
		}},
		"its architect is ready after a restart": {"an architect's notice", tenMinutes, func(t *testing.T, r *servedRow) {
			r.run(t, 0)
			r.runner = restarted(r.runner)
			ready(t, r)
		}},
		"its architect is ready, and the message waited for the setup before": {"an architect's notice", tenMinutes, func(t *testing.T, r *servedRow) {
			r.service.Answers(serviceCaller())
			r.run(t, 0)
			r.service.Answers(limited(tenMinutes))
			r.run(t, 5*time.Minute)
			ready(t, r)
		}},
		"its architect is ready before the daemon's own longer wait ends": {"an architect's notice", 1000, func(t *testing.T, r *servedRow) {
			if _, err := r.runner.pool.Exec(t.Context(), "update outbox set attempts = $2 where id = $1", r.id, manyAttempts); err != nil {
				t.Fatal(err)
			}
			r.run(t, 0)
			if at := rowStateOf(t, r.runner.pool, r.id).nextAt; !at.After(r.runner.now().Add(time.Second)) {
				t.Fatalf("UNKNOWN: the daemon's own wait ends at %s, within the second that the service names, so this case tests nothing", at)
			}
			ready(t, r)
		}},
		"its architect is ready, and the wait is the longest of the contract": {"an architect's notice", native.JSONSequenceMax, func(t *testing.T, r *servedRow) {
			r.run(t, 0)
			ready(t, r)
		}},
		"another message to the role ends": {"a role message", tenMinutes, func(t *testing.T, r *servedRow) {
			r.run(t, 0)
			enqueueOutbox(t, r.runner.pool, r.runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: r.role, Body: "another message"}, r.runner.now()))
			ids := outboxIDs(t, r.runner.pool)
			if err := r.runner.finish(t.Context(), claimedRow(t, r.runner, ids[len(ids)-1]), nil); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rowNamed(t, tc.sender).served(t, limited(tc.wait))
			tc.wake(t, r)
			if wait := rowStateOf(t, r.runner.pool, r.id).nextAt.UnixMilli() - r.runner.now().UnixMilli(); wait != int64(tc.wait) {
				t.Fatalf("the message goes out again %d ms after the answer, want the %d ms that the answer names", wait, tc.wait)
			}
		})
	}

	for name, answers := range map[string][]rolestandin.Reply{
		"control: its architect is ready, and the message waited for a holder":             {serviceUnclaimed()},
		"its architect is ready, and nobody held its role at the send after that answer":   {limited(tenMinutes), serviceUnclaimed()},
		"its architect is ready, and the setup was at fault at the send after that answer": {limited(tenMinutes), serviceCaller()},
		"its architect is ready, and no answer came to the send after that answer":         {limited(tenMinutes), serviceSilent},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := rowNamed(t, "an architect's notice").served(t, answers[0])
			for _, answer := range answers {
				r.service.Answers(answer)
				r.run(t, 11*time.Minute)
			}
			if sends := len(r.service.Sends()); sends != len(answers) || !r.waits(t) {
				t.Fatalf("UNKNOWN: %d sends, and the row waits: %t; want %d and the row waiting, or this case tests nothing", sends, r.waits(t), len(answers))
			}
			ready(t, r)
			var named bool
			if err := r.runner.pool.QueryRow(t.Context(), `select coalesce(send_fault ? 'not_before', false) from outbox where id = $1`, r.id).Scan(&named); err != nil {
				t.Fatal(err)
			}
			if at := rowStateOf(t, r.runner.pool, r.id).nextAt; named || at.After(r.runner.now()) {
				t.Fatalf("the row keeps the time that an earlier answer named: %t, and the message goes out again at %s; want it dropped, and the message sent at once", named, at)
			}
		})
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
	a.runner.notices, a.runner.owedDelivered, a.runner.corePoint, a.runner.coreNow = r.service.Client(), r.runner.owedDelivered, r.runner.corePoint, r.runner.coreNow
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
	return loggedLines(a.t, a.logs.String(), fleetalert.Prefix)
}

func (a *alertRig) wantOpened(when string, want int) {
	a.t.Helper()
	if lines := a.opened(); len(lines) != want {
		a.t.Fatalf("%s %d alerts have opened, want %d: %v", when, len(lines), want, lines)
	}
}

func (a *alertRig) openNames(fault string) []string {
	alert, _ := sendFaultAlert(fault)
	var names []string
	a.alerts.CloseEnded(alert, func(name string) bool {
		names = append(names, name)
		return true
	})
	return names
}

func (a *alertRig) wantClosed(when, fault string) {
	a.t.Helper()
	if names := a.openNames(fault); len(names) != 0 {
		a.t.Fatalf("%s the alert for %s is still open, under the names %q", when, fault, names)
	}
}

func (a *alertRig) wantStillOpen(when, fault string) {
	a.t.Helper()
	if !slices.Contains(a.openNames(fault), "") {
		a.t.Fatalf("%s the alert for %s is closed", when, fault)
	}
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
	for _, reply := range []rolestandin.Reply{serviceCaller(), serviceProject(), serviceUnreadable} {
		t.Run(reply.Name+" while the daemon runs", func(t *testing.T) {
			t.Parallel()
			r := rowNamed(t, "a hook prompt").served(t, reply)
			for i, role := range []claim.Role{claim.RoleReviewer, claim.RoleTester} {
				enqueueOutbox(t, r.runner.pool, r.runner.records, mustOutboxRow(t, "LEGION-208", record.CapPrompt{Role: role,
					Claim: mustClaimToken(t, "LEGION-208", role), Body: "words"}, time.Now().Add(time.Duration(i)*time.Second)))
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
			if names, want := strings.Contains(lastError, "ENVOY_ROLE_TRUSTED_SCOPES"), reply.Name == serviceCaller().Name; names != want || !strings.Contains(lastError, "do not fit") {
				t.Fatalf("the error of the waiting message is %q, want it to name releases that do not fit, and the setting: %t", lastError, want)
			}

			r.service.Answers(rolestandin.Delivers("ses_live", 0))
			a.at(95 * time.Minute)
			if reached := r.service.KeysThatReached("ses_live"); len(reached) != 3 {
				t.Fatalf("%d of the three messages reached their role once the setup was right: %v", len(reached), reached)
			}
			a.wantClosed("once nothing waits", fmt.Sprint(line["fault"]))
		})
	}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	for _, name := range []string{"a merge-conflict notice", "a controller's notice"} {
		t.Run(name+", refused at the question who holds the role", func(t *testing.T) {
			t.Parallel()
			r := rowNamed(t, name).served(t, rolestandin.Delivers("ses_live", 0))
			r.service.AnswersEachQuestion(leaseNotAllowed)
			a := r.alerting(t)
			a.at(5 * time.Minute)
			a.at(66 * time.Minute)
			a.wantOpened("after an hour of refused questions", 1)
			if line := a.opened()[0]; line["oldestRole"] != r.role || line["roles"] != float64(1) || len(r.service.Keys()) != 0 {
				t.Fatalf("the alert is %v and the message went out under %v, want %s alone in it and no send", line, r.service.Keys(), r.role)
			}
			r.service.AnswersEachQuestion(nil)
			r.service.Answers(rolestandin.Delivers(r.target, 0))
			a.at(80 * time.Minute)
			if r.waits(t) {
				t.Fatal("the message waits, though its role's holder can be read")
			}
			a.wantClosed("once nothing waits", notify.FaultCaller)
		})
	}
=======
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
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb

	const normal, short = 0, 300 * time.Millisecond
	const saidHolder, saidNoHolder = "role service: it said who holds", "role service: it answers, and does not say who holds"
	startOn := func(t *testing.T, service *rolestandin.Service, limit time.Duration) (ended chan error, logs *syncBuffer) {
		t.Helper()
		ended, logs = make(chan error, 1), &syncBuffer{}
		ctx, pool := withBootTimeout(t.Context(), limit), isolatedOutboxPool(t)
		p := plan{project: "legion", roleService: service.Client()}
		go func() {
			ended <- p.askRoleService(ctx, "", pool, slog.New(slog.NewJSONHandler(logs, nil)))
		}()
		return ended, logs
	}
	for name, row := range map[string]func(native.CanonicalScope) *native.CanonicalScope{
		"no row": func(native.CanonicalScope) *native.CanonicalScope { return nil },
		"a row with another scope": func(row native.CanonicalScope) *native.CanonicalScope {
			row.Projects = []string{"OTHER"}
			return &row
		},
	} {
		t.Run("a start with "+name, func(t *testing.T) {
			t.Parallel()
			service := rolestandin.New(t, "legion", serviceStored())
			service.Trusts(row)
			ended, _ := startOn(t, service, normal)
			if err := testwait.Receive(t, "the start to end", ended); err == nil || !strings.Contains(err.Error(), "ENVOY_ROLE_TRUSTED_SCOPES") || !strings.Contains(err.Error(), "role_service") {
				t.Fatalf("the start = %v, want it ended with an error that names both settings", err)
			}
			if asked := service.Asked(); asked != 1 {
				t.Fatalf("the start asked %d times, want once", asked)
			}
		})
	}
	t.Run("the whole daemon, first with no row and then with its row", func(t *testing.T) {
		t.Parallel()
		rig := newCheckWakeRig(t)
		listener := newListenerStandIn(t, http.StatusOK, `{"holder":""}`)
		service := rolestandin.On(t, rig.cfg.NatsURLs[0], rig.cfg.Project, serviceStored())
		rig.cfg.RoleService, rig.cfg.EnvoyURL = true, listener.url
		rig.cfg.NatsDaemonServiceTokenFile = tokenFile(t, testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour)))
		enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, rig.root, record.RoleMessage{Role: string(rig.implementer), Body: "words for the implementer"}, time.Now()))

		var own native.CanonicalScope
		service.Trusts(func(row native.CanonicalScope) *native.CanonicalScope { own = row; return nil })
		started := make(chan error, 1)
		go func() {
			started <- run(t.Context(), rig.cfg, quietLogger(), bootEnviron(rig.cfg, overrides{listen: heldListen, runtime: fakeRuntime(rig.rt, rig.built).runtime,
				clock: stillClock{}, workflowTokens: &workflowTokenRecorder{}, githubAPI: rig.github.url, owedRest: testOwedPassRest}))
		}()
		if err := testwait.Receive(t, "the daemon without a row to end", started); err == nil || !strings.Contains(err.Error(), "ENVOY_ROLE_TRUSTED_SCOPES") {
			t.Fatalf("the daemon without a row ended with %v, want an error that names ENVOY_ROLE_TRUSTED_SCOPES", err)
		}

		service.Trusts(func(native.CanonicalScope) *native.CanonicalScope { return &own })
		rebindHeldPorts(t, &rig.cfg)
		rig.boot(t)
		testwait.Eventually(t, "the daemon's message to reach the role service", func() bool { return len(service.Sends()) != 0 })
		if sent := service.Sends()[0]; sent.Topic != notify.RoleTopicPrefix+string(rig.implementer) {
			t.Fatalf("the role service got a send to %s, want the implementer's", sent.Topic)
		}
		published, asked := listener.topics()
		if strayed := slices.ContainsFunc(published, func(topic string) bool { return strings.HasPrefix(topic, notify.RoleTopicPrefix) }); strayed || len(asked) != 0 {
			t.Fatalf("the listener got the publishes %v and the questions %v, want no role's", published, asked)
		}
	})
	for name, silence := range map[string]func(s *rolestandin.Service, on bool){
		"no right at the auth service":      func(s *rolestandin.Service, on bool) { s.LetDaemonCall(!on) },
		"no service that answers questions": func(s *rolestandin.Service, on bool) { s.Mute(on) },
	} {
		t.Run("a start with "+name, func(t *testing.T) {
			t.Parallel()
			service := rolestandin.New(t, "legion", serviceStored())
			silence(service, true)
			ended, logs := startOn(t, service, short)
			testwait.Eventually(t, "the start to say what it waits for", func() bool {
				said := logs.String()
				return strings.Contains(said, "envoy.roles.v1.read.daemon.legion") && strings.Contains(said, "no role service answers there") && strings.Contains(said, "the auth service gives this daemon no right")
			})
			select {
			case err := <-ended:
				t.Fatalf("the start went on without an answer: %v", err)
			default:
			}
			silence(service, false)
			if err := testwait.Receive(t, "the start to go on", ended); err != nil {
				t.Fatalf("the start = %v once an answer comes, want it to go on", err)
			}
			if said := logs.String(); strings.Count(said, saidHolder) != 1 || strings.Contains(said, saidNoHolder) {
				t.Fatalf("the start said %s, want once that the service said who holds the role", said)
			}
		})
	}
	broken := func(reply rolestandin.Reply) func(*rolestandin.Service) {
		return func(s *rolestandin.Service) { s.BreaksEachQuestion(reply) }
	}
	for name, start := range map[string]struct {
		answers      func(*rolestandin.Service)
		said, unsaid string
	}{
		"a holder": {func(s *rolestandin.Service) {
			s.Holds(string(claim.ControllerToken("legion")), "ses_controller", notify.StateLive, 0)
		}, saidHolder + ` the controller's role","holder":"ses_controller"`, saidNoHolder},
		"no lease":                      {func(s *rolestandin.Service) { s.AnswersEachQuestion(nil) }, saidHolder, saidNoHolder},
		"unavailable":                   {func(s *rolestandin.Service) { s.AnswersEachQuestion(leaseUnavailable) }, saidNoHolder, saidHolder},
		"the error 400":                 {broken(rolestandin.Reply{Code: http.StatusBadRequest}), saidNoHolder, saidHolder},
		"the error 500":                 {broken(rolestandin.Reply{Code: http.StatusInternalServerError}), saidNoHolder, saidHolder},
		"an answer that cannot be read": {broken(rolestandin.Reply{Unheard: true}), saidNoHolder, saidHolder},
	} {
		t.Run("a start on "+name, func(t *testing.T) {
			t.Parallel()
			service := rolestandin.New(t, "legion", serviceStored())
			start.answers(service)
			ended, logs := startOn(t, service, normal)
			if err := testwait.Receive(t, "the start to go on", ended); err != nil || service.Asked() != 1 {
				t.Fatalf("the start = %v after %d questions, want it to go on after one", err, service.Asked())
			}
			if lines := logs.String(); strings.Count(lines, start.said) != 1 || strings.Contains(lines, start.unsaid) {
				t.Fatalf("the start said %s, want %q once and not %q", lines, start.said, start.unsaid)
			}
		})
	}

	t.Run("a repaired setup, and a message that then waits for its holder", func(t *testing.T) {
		t.Parallel()
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		r := rowNamed(t, "a controller's notice").served(t, serviceCaller())
=======
		r := rowNamed(t, "a merge-conflict notice").served(t, serviceCaller)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(50 * time.Minute)
		r.service.Answers(serviceUnclaimed())
		a.at(58 * time.Minute)
		a.at(70 * time.Minute)
		a.at(3 * time.Hour)
		a.wantOpened("while the message waits for its holder", 0)

		r.service.Answers(serviceCaller())
		a.at(4 * time.Hour)
		a.at(4*time.Hour + 50*time.Minute)
		a.wantOpened("within an hour of the second fault", 0)
		r.service.Answers(serviceSilent)
		a.at(5*time.Hour + 10*time.Minute)
		a.wantOpened("after an hour whose last send had no answer", 1)
		r.service.Answers(serviceUnclaimed())
		a.at(5*time.Hour + 30*time.Minute)
		a.wantClosed("once the message waits for its holder again", notify.FaultCaller)
		if !r.waits(t) {
			t.Fatal("the message ended, want it to wait for its holder")
		}
	})

	t.Run("a setup fault, and then a wait for the holder that the question alone says", func(t *testing.T) {
		t.Parallel()
		r := rowNamed(t, "a merge-conflict notice").served(t, serviceCaller())
		a := r.alerting(t)
		a.at(5 * time.Minute)
		a.at(50 * time.Minute)
		sends := len(r.service.Sends())
		r.service.Holds(r.role, "ses_other", notify.StateLive, 0)
		a.at(60 * time.Minute)
		a.at(3 * time.Hour)
		if again := len(r.service.Sends()); again != sends || sends == 0 || !r.waits(t) {
			t.Fatalf("%d and then %d sends reached the service and the row waits: %t; want none while another session holds the role, and the row waiting", sends, again-sends, r.waits(t))
		}
		a.wantOpened("while the message waits for its holder", 0)
	})

	t.Run("a message whose role changes while it waits for the setup", func(t *testing.T) {
		t.Parallel()
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		r := rowNamed(t, "a controller's notice").served(t, serviceCaller())
=======
		r := toTheControllerRow.served(t, serviceCaller)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		r := rowNamed(t, "a controller's notice").served(t, serviceCaller())
=======
		r := toTheControllerRow.served(t, serviceCaller)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
		a := r.alerting(t)
		a.at(time.Minute)
		a.at(63 * time.Minute)
		a.wantOpened("after an hour on the service's side", 1)
		listener := newListenerStandIn(t, 0, "")
		listener.answersAsRoleService(refusedUnclaimed)
		listener.holds(r.role, r.target)
		back := r.alerting(t)
		back.start, back.runner.notices, back.runner.records = a.start, listener.publisher, &faultsUnreadOnce{Store: back.runner.records}
		back.runner.now = func() time.Time { return a.start.Add(80 * time.Minute) }
		back.runner.sweep(t.Context())
		var marked int
		if err := back.runner.pool.QueryRow(t.Context(), `select count(*) from outbox where send_fault is not null`).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if marked != 0 {
			t.Fatalf("%d messages still wait for a fault of the role service after the first sweep on the listener's side, want none before a row has run", marked)
		}
		back.wantClosed("after the first sweep on the listener's side, though a read of the faults may fail", notify.FaultCaller)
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
