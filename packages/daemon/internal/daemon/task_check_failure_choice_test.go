package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type ciRolePublisher struct {
	notify.Roles
	publish func(context.Context, string, string, any, string) (notify.Published, error)
}

func (p ciRolePublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	return p.publish(ctx, topic, message, payload, key)
}

type ciBriefReadFailsOnce struct {
	record.Store
	err error
}

func (s *ciBriefReadFailsOnce) PreparedTaskBrief(ctx context.Context, tx pgx.Tx, binding string) (string, error) {
	if s.err != nil {
		err := s.err
		s.err = nil
		return "", err
	}
	return s.Store.PreparedTaskBrief(ctx, tx, binding)
}

type ciFailureChoiceCase struct {
	vacant, genericOnly, lost, storeFault, olderDispatch, oldPublish bool
	cancelTester, crash, gone, runningRetro                          bool
	briefMarkFault, briefWriteFault, briefWithoutCheck               bool
	handover                                                         bool
	readAfterCrash, staleRetry                                       bool
	reportedProducer                                                 string
}

// ciFailureUnreadSuccessor is the reported-producer case whose producer ends with the first send
// still unread.
const ciFailureUnreadSuccessor = "successor holds the reported role after an accepted reply was lost, unread"

func TestACIFailureChoosesTheNamedCheckerBeforeItsFirstSend(t *testing.T) {
	t.Run("vacant generic role", func(t *testing.T) { testCIFailureChoice(t, ciFailureChoiceCase{vacant: true}) })
	t.Run("occupied generic role", func(t *testing.T) { testCIFailureChoice(t, ciFailureChoiceCase{}) })
}

func TestACIFailureWithoutANamedCheckerReachesTheGenericHolder(t *testing.T) {
	t.Run("live holder", func(t *testing.T) { testCIFailureChoice(t, ciFailureChoiceCase{genericOnly: true}) })
	t.Run("holder arrives later", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{vacant: true, genericOnly: true})
	})
	t.Run("implementer hears the failure while the retrospective runs", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{genericOnly: true, runningRetro: true})
	})
}

func TestACIFailureChoosesTheArchitectWhenItsTesterIsCancelled(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{cancelTester: true})
}

func TestACIFailureRecoversAfterACrashBeforeTheFirstRequest(t *testing.T) {
	t.Run("original holder stays", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{crash: true})
	})
	t.Run("replacement holds the role", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{crash: true, gone: true})
	})
}

func TestACIFailureWaitingForItsHolderLetsLaterRoleMessagesThrough(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{crash: true, handover: true})
}

func TestACIFailureKeepsItsFirstGenericRecipientAfterALostReply(t *testing.T) {
	t.Run("named brief omits the failure", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{lost: true, briefWithoutCheck: true})
	})
	t.Run("named checker already read the failure", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{lost: true})
	})
}

func TestACIFailureInANamedBriefSettlesAnUnsentGenericPublication(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{crash: true, readAfterCrash: true})
}

func TestACIFailureAlreadyReceivedIsNotRepeatedWhenItsHeadReturns(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{lost: true, staleRetry: true})
}

func TestACIFailureReachesTheRoleOfAReportedProducerOnlyWhileItCanReceive(t *testing.T) {
	for _, state := range []string{"live", "launch ended", "execution ended", "role vacant"} {
		t.Run(state, func(t *testing.T) {
			testCIFailureChoice(t, ciFailureChoiceCase{reportedProducer: state})
		})
	}
}

func TestACIFailureRetriesASavedReportedProducer(t *testing.T) {
	for _, state := range []string{"request never arrived", "accepted reply lost", "execution end not recorded", "successor holds the reported role",
		ciFailureUnreadSuccessor} {
		t.Run(state, func(t *testing.T) {
			testCIFailureChoice(t, ciFailureChoiceCase{reportedProducer: state})
		})
	}
}

func TestACIFailureRetriesANativeRoleRefusal(t *testing.T) {
	for _, tc := range []struct {
		name                                                      string
		successor, fallback, lost, accepted, unread, vacantAtMove bool
	}{
		{name: "the same worker reclaims the named role"},
		{name: "the next worker claims the named role", successor: true},
		{name: "the architect reclaims the fallback role", fallback: true},
		{name: "the same worker reclaims a role vacated before its first send", lost: true},
		{name: "the worker reclaims the role after an accepted reply was lost", lost: true, accepted: true},
		{name: "the next worker is not told of a send that the worker read after its accepted reply was lost", successor: true, lost: true, accepted: true},
		{name: "the next worker claims the role after the worker left unread a send whose accepted reply was lost", successor: true, lost: true, accepted: true, unread: true},
		{name: "the next worker is told under a key of its own after the role refused the first key at the move", lost: true, vacantAtMove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const project, issue, task = "LEGION", "LEGION-208", "default/check"
			role := mustClaimToken(t, issue, claim.RoleArchitect)
			if !tc.fallback {
				var err error
				role, err = claim.AgentToken("legion", issue, "named-checker")
				if err != nil {
					t.Fatal(err)
				}
			}
			live := newRealServiceRigFor(t, project, nil, string(role))
			session, epoch := live.claims(t, string(role))
			conn := live.daemon(t, tokenAccount, true)
			service, err := notify.NewRoleService(project, func() *nats.Conn { return conn })
			if err != nil {
				t.Fatal(err)
			}
			pub := notify.BySide(service, notify.New(live.listener.url, live.listener.bearer))
			st := openOutboxStore(t, isolatedOutboxPool(t))
			records := record.NewStore()
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $2, $1, 'Check the pull request', 'testing', 1, 'in_progress', 'A', 1)`, issue, project); err != nil {
				t.Fatal(err)
			}
			if _, err := st.OpenTreeLifecycle(ctx, project, issue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
			definition := dispatch.WorkflowTask{ID: "check", Role: string(claim.RoleTester), Agent: "named-checker", Repository: liveRepo, PullRequest: pull.Number}
			board := &ciFailureCommandBoard{snapshot: dispatch.WorkflowSnapshot{
				Issue: issue, Open: true, Plan: &dispatch.WorkflowPlan{}, PullRequests: []dispatch.WorkflowPull{pull},
				Checks: []dispatch.WorkflowCheckSet{{Repository: liveRepo, Head: pull.Head, Current: true, Serial: 1,
					Checks: []dispatch.WorkflowCheck{{ID: reloadFailureCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}},
			}}
			var launch store.SavedTaskLaunch
			if !tc.fallback {
				take, err := st.ReserveTaskTake(ctx, issue, task, 1)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
					t.Fatal(err)
				}
				id := claim.TaskLaunch{Issue: issue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
				launch, err = st.ReserveTaskLaunch(ctx, id, take.TeamRun, role)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskSession(ctx, launch, session); err != nil {
					t.Fatal(err)
				}
				board.snapshot.Plan.Tasks = []dispatch.WorkflowTask{definition}
				board.snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: definition.ID, Key: task, Role: definition.Role, Attempt: id.Attempt}}
				board.snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: id.Attempt, TaskKey: task, Definition: definition, Current: true}}
			}
			now := time.Now().UTC()
			reopen := func() *outbox {
				return &outbox{pool: st.Pool(), records: record.NewStore(), dispatch: board, project: "legion", dispatchProject: project,
					notices: pub, log: quietLogger(), now: func() time.Time { return now }}
			}
			first := reopen()
			work := &workflowRuntime{pool: st.Pool(), records: records, outbox: first, log: quietLogger(), now: first.now}
			if err := work.tellTaskCheckFailures(ctx, board.snapshot); err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1 and task_check_failure is not null`, issue).Scan(&id); err != nil {
				t.Fatal(err)
			}
			release := func() {
				t.Helper()
				request, err := native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{
					HeldRole: native.HeldRole{Role: string(role), Project: project, HolderEpoch: epoch}, Mode: native.RoleReleaseModeRelease,
				})
				if err != nil {
					t.Fatal(err)
				}
				if answer, err := native.DecodeRoleEndAnswer(live.calls(t, session, native.RoleCallVerbRelease, request)); err != nil || answer.Result != native.RoleEndResultDone {
					t.Fatalf("release %s: %+v (%v)", role, answer, err)
				}
			}
			readRoleMail := func(reader string, holderEpoch uint64) native.RoleCatchupAnswer {
				t.Helper()
				request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{
					HeldRole: native.HeldRole{Role: string(role), Project: project, HolderEpoch: holderEpoch},
				})
				if err != nil {
					t.Fatal(err)
				}
				page, err := native.DecodeRoleCatchupAnswer(live.calls(t, reader, native.RoleCallVerbCatchup, request))
				if err != nil || page.Result != native.RoleCatchupResultPage || page.More {
					t.Fatalf("%s reads the mailbox of %s: %+v, %v", reader, role, page, err)
				}
				return page
			}
			// The first worker's launch ends after a send whose reply was lost, and the next worker takes
			// the role and the task. The first worker read that send, or left it unread in the role's mailbox.
			moved := tc.successor && tc.accepted
			readByFirst := moved && !tc.unread
			var firstKey, firstMessage, firstCopy string
			var firstPayload any
			first.notices = ciRolePublisher{pub, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
				if topic != notify.RoleTopicPrefix+string(role) || firstKey != "" {
					t.Fatalf("unexpected first publish to %s with key %q", topic, key)
				}
				firstKey, firstMessage, firstPayload = key, message, payload
				if holder, err := pub.RoleHolder(ctx, string(role)); err != nil || holder.Session != session || holder.State != notify.StateLive {
					t.Fatalf("role holder before the publish=%+v (%v), want live %s", holder, err, session)
				}
				if !tc.lost {
					release()
					return pub.Publish(ctx, topic, message, payload, key)
				}
				if tc.accepted {
					if got, err := pub.Publish(ctx, topic, message, payload, key); err != nil || got.Holder != session {
						t.Fatalf("native first send=%+v (%v), want %s", got, err, session)
					}
				}
				return notify.Published{}, notify.ErrNoAnswer
			}}
			row := claimedRow(t, first, id)
			answer := first.execute(ctx, row)
			first.settle(ctx, row, answer)
			summary := "at " + pull.Head + "."
			if tc.lost {
				if !errors.Is(answer, notify.ErrNoAnswer) {
					t.Fatalf("lost first answer=%v", answer)
				}
				count := 0
				if tc.accepted {
					count = 1
				}
				live.wantStored(t, "before the vacancy", summary, 0, count)
				if readByFirst {
					// The worker reads the copy and gives its receipt before it lets the role go, so the
					// role service records the first key as read, and the role's mailbox keeps nothing
					// for the next worker.
					page := readRoleMail(session, epoch)
					if len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, summary) {
						t.Fatalf("%s reads %+v, want the one copy of the notice", session, page.Copies)
					}
					firstCopy = page.Copies[0].Copy
					request, err := native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{
						HeldRole: native.HeldRole{Role: string(role), Project: project, HolderEpoch: epoch}, Copy: firstCopy, Seq: page.Copies[0].Seq,
					})
					if err != nil {
						t.Fatal(err)
					}
					if done, err := native.DecodeRoleEndAnswer(live.calls(t, session, native.RoleCallVerbReceipt, request)); err != nil || done.Result != native.RoleEndResultDone {
						t.Fatalf("the receipt of %s for copy %s = %+v, %v; want it done", session, firstCopy, done, err)
					}
					live.wantStored(t, "after the worker's receipt", summary, 0, 0)
				}
				release()
				if tc.vacantAtMove {
					// The worker's process ends after the send whose reply was lost, and the next worker's launch
					// is recorded while the role is vacant. The notice moves on under the first key, and the role
					// service refuses it for good. The key is given up with that refusal, so once the next worker
					// holds the role the notice reaches it under a key of its own, not the refused one again.
					const next = "ses_claims_next"
					if err := st.EndUnstartedTaskLaunch(ctx, launch); err != nil {
						t.Fatal(err)
					}
					tag, err := st.Pool().Exec(ctx, `update task_agent_launches set execution_ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("record the end of the first worker's process: %v (%v)", tag, err)
					}
					nextID := launch.TaskLaunch
					nextID.Launch++
					nextLaunch, err := st.ReserveTaskLaunch(ctx, nextID, launch.TeamRun, role)
					if err != nil {
						t.Fatal(err)
					}
					if err := st.RecordTaskSession(ctx, nextLaunch, next); err != nil {
						t.Fatal(err)
					}
					var keys []string
					send := func(what string) error {
						t.Helper()
						now = now.Add(time.Hour)
						after := reopen()
						after.notices = ciRolePublisher{pub, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
							keys = append(keys, key)
							return pub.Publish(ctx, topic, message, payload, key)
						}}
						row := claimedRow(t, after, id)
						answer := after.execute(ctx, row)
						after.settle(ctx, row, answer)
						t.Logf("%s: keys %q, answer %v", what, keys, answer)
						return answer
					}
					if answer := send("the move while the role is vacant"); !errors.Is(answer, notify.ErrNoHolder) {
						t.Fatalf("the moved notice at vacancy = %v, want the unclaimed refusal", answer)
					}
					if len(keys) != 1 || keys[0] != firstKey {
						t.Fatalf("the moved notice went out as %q, want the first key %q", keys, firstKey)
					}
					nextEpoch := live.claimsAs(t, string(role), next)
					keys = nil
					send("the retry once the next worker holds the role")
					if len(keys) != 1 || keys[0] == firstKey {
						t.Fatalf("the retry went out as %q, want a key of %s in place of the refused first key %q", keys, next, firstKey)
					}
					if page := readRoleMail(next, nextEpoch); len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, summary) {
						t.Fatalf("%s reads %+v, want exactly one copy of the notice", next, page.Copies)
					}
					if _, pending := outboxRowOf(t, st.Pool(), id); pending {
						t.Fatal("the notice remained pending")
					}
					return
				}
				if !moved {
					now = now.Add(time.Hour)
					after := reopen()
					var replayed bool
					after.notices = ciRolePublisher{pub, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
						if key != firstKey {
							t.Fatalf("retry after no answer used key %q, want %q", key, firstKey)
						}
						replayed = true
						return pub.Publish(ctx, topic, message, payload, key)
					}}
					row = claimedRow(t, after, id)
					answer = after.execute(ctx, row)
					after.settle(ctx, row, answer)
					if !replayed {
						t.Fatalf("replayed the key at vacancy=%t, answer=%v", replayed, answer)
					}
					t.Logf("replayed %q at vacancy, native mailbox copies=%d, answer=%v", firstKey, count, answer)
				}
			}
			if !tc.accepted {
				if !errors.Is(answer, notify.ErrPublishRefused) || !errors.Is(answer, notify.ErrNoHolder) {
					t.Fatalf("native send at vacancy=%v, want its definite unclaimed refusal", answer)
				}
				live.wantStored(t, "while the role is vacant", summary, 0, 0)
			}
			recipient := session
			var recipientEpoch uint64
			if tc.successor {
				recipient, recipientEpoch = live.claims(t, string(role))
				if err := st.EndUnstartedTaskLaunch(ctx, launch); err != nil {
					t.Fatal(err)
				}
				if moved {
					// The worker's process ended, so the notice whose reply was lost leaves its launch.
					tag, err := st.Pool().Exec(ctx, `update task_agent_launches set execution_ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("record the end of the first worker's process: %v (%v)", tag, err)
					}
				}
				nextID := launch.TaskLaunch
				nextID.Launch++
				next, err := st.ReserveTaskLaunch(ctx, nextID, launch.TeamRun, role)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskSession(ctx, next, recipient); err != nil {
					t.Fatal(err)
				}
			} else {
				live.claimsAs(t, string(role), session)
			}
			if !tc.accepted {
				proof, err := pub.Publish(ctx, notify.RoleTopicPrefix+string(role), firstMessage, firstPayload, firstKey)
				if !errors.Is(err, notify.ErrNoHolder) || !errors.Is(err, notify.ErrPublishRefused) {
					t.Fatalf("native replay of the old key after %s took the role = %+v (%v), want the saved unclaimed refusal", recipient, proof, err)
				}
				now = now.Add(time.Hour)
				after := reopen()
				var retryKey, holder string
				after.notices = ciRolePublisher{pub, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
					got, err := pub.Publish(ctx, topic, message, payload, key)
					retryKey, holder = key, got.Holder
					return got, err
				}}
				row = claimedRow(t, after, id)
				answer = after.execute(ctx, row)
				after.settle(ctx, row, answer)
				t.Logf("after restart, the first key %q retried as %q for %s: holder=%q, answer=%v", firstKey, retryKey, recipient, holder, answer)
				base, counted := strings.CutSuffix(retryKey, ":r1")
				if !counted || (base != firstKey) != tc.successor || holder != recipient {
					t.Errorf("the retry must count the refusal, use the key for its session, and reach %s", recipient)
				}
			}
			wantMailbox := 1
			if moved {
				// The notice goes out again under the first key. Where the first worker read it, the role
				// service answers the retry from the outcome it recorded and stores nothing: an accepted
				// notice does not follow a successor launch (TestAnAcceptedCIFailureDoesNotFollowASuccessorLaunch),
				// and the lost reply changes nothing there. Where the first worker left it unread, the copy in
				// the role's mailbox is the next worker's, and the role service stores no other.
				now = now.Add(time.Hour)
				after := reopen()
				var retryKey, holder string
				after.notices = ciRolePublisher{pub, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
					got, err := pub.Publish(ctx, topic, message, payload, key)
					retryKey, holder = key, got.Holder
					return got, err
				}}
				row = claimedRow(t, after, id)
				answer = after.execute(ctx, row)
				after.settle(ctx, row, answer)
				page := readRoleMail(recipient, recipientEpoch)
				t.Logf("the first key %q reached %s (read=%t, copy %q); after %s took the role, the retry went out as %q: holder=%q, answer=%v, copies for %s=%d",
					firstKey, session, readByFirst, firstCopy, recipient, retryKey, holder, answer, recipient, len(page.Copies))
				if firstKey != taskCheckFailureSendKey(row, session, 0) {
					t.Errorf("the first key %q is not the key of the session %s", firstKey, session)
				}
				if retryKey != firstKey {
					t.Errorf("the retry went out as %q, want the first key %q", retryKey, firstKey)
				}
				if readByFirst {
					wantMailbox = 0
					if len(page.Copies) != 0 {
						t.Errorf("%s reads %+v, want no copy: %s read copy %s of the accepted notice", recipient, page.Copies, session, firstCopy)
					}
				} else if len(page.Copies) != 1 || !strings.Contains(page.Copies[0].Body, summary) {
					t.Errorf("%s reads %+v, want exactly one copy of the notice", recipient, page.Copies)
				}
			}
			if _, pending := outboxRowOf(t, st.Pool(), id); pending {
				t.Error("the notice remained pending")
			}
			live.wantStored(t, "after the role has a holder again", summary, 0, wantMailbox)
			restarted := reopen()
			work.outbox, work.records = restarted, restarted.records
			if err := work.tellTaskCheckFailures(ctx, board.snapshot); err != nil {
				t.Fatal(err)
			}
			if err := restarted.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			live.wantStored(t, "after reconsidering the same failure from another outbox", summary, 0, wantMailbox)
			t.Logf("%d native mailbox copies and no listener copies remain after reconsidering the same failure", wantMailbox)
		})
	}
}

func TestACIFailureRollsBackItsChosenRecipientWhenPublicationCannotBeStored(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{storeFault: true})
}

func TestACIFailureChosenBeforePublicationWaitsForOlderDispatchBriefReadback(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{olderDispatch: true})
}

func TestACIFailureWaitsForTheSavedBriefMarkOnOlderDispatch(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{olderDispatch: true, briefMarkFault: true})
}

func TestACIFailureReservesTheBriefBeforeOlderDispatchConfirms(t *testing.T) {
	t.Run("worker reads the failure in the reserved brief", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{olderDispatch: true, briefWriteFault: true})
	})
	t.Run("worker reads a reserved brief without the failure", func(t *testing.T) {
		testCIFailureChoice(t, ciFailureChoiceCase{olderDispatch: true, briefWriteFault: true, briefWithoutCheck: true})
	})
}

func TestACIFailureWithAnOldUnpinnedPublicationKeepsItsGenericRole(t *testing.T) {
	testCIFailureChoice(t, ciFailureChoiceCase{oldPublish: true})
}

func testCIFailureChoice(t *testing.T, tc ciFailureChoiceCase) {
	t.Helper()
	ctx := t.Context()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	issue := fmt.Sprintf("LEGION-%d", uint64(time.Now().UnixNano())%1000000000)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Check the pull request', 'testing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		t.Fatal(err)
	}
	workerRole := claim.RoleTester
	if tc.runningRetro || tc.reportedProducer != "" {
		workerRole = claim.RoleImplementer
	}
	generic, err := claim.NewToken(project, issue, workerRole)
	if err != nil {
		t.Fatal(err)
	}
	named, err := claim.AgentToken(project, issue, "named-checker")
	if err != nil || named == generic {
		t.Fatalf("named checker %s, generic checker %s: %v", named, generic, err)
	}
	bus := workflowNATS(t)
	sessions := &idleWakeRig{t: t, natsURL: bus, listener: startIdleRigListener(t, bus, "checker-comparison-"+randomSuffix(t))}
	genericSession := sessions.startController("generic-checker-"+randomSuffix(t), true)
	// One reported producer does not read, so the listener still holds its copy of the first send when it ends.
	namedSession := sessions.startController("named-checker-"+randomSuffix(t), tc.reportedProducer != ciFailureUnreadSuccessor)
	register := func(receiver *idleRigController, token claim.Token) {
		t.Helper()
		receiver.beat(nil)
		if status, body := sessions.listener.call("/v1/roles/set", map[string]any{"session_id": receiver.session, "role": string(token)}); status != http.StatusOK {
			t.Fatalf("register role %s: %d %s", token, status, body)
		}
	}
	if !tc.vacant {
		register(genericSession, generic)
	}
	publisher := notify.New(sessions.listener.url, dispatch.DaemonSession("LEGION"))
	sender := publisher
	if tc.lost {
		target, err := url.Parse(sessions.listener.url)
		if err != nil {
			t.Fatal(err)
		}
		forward := httputil.NewSingleHostReverseProxy(target)
		accepted := make(chan int, 1)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodPost {
				forward.ServeHTTP(w, req)
				return
			}
			reply := httptest.NewRecorder()
			forward.ServeHTTP(reply, req)
			select {
			case accepted <- reply.Code:
				http.Error(w, "the listener's answer was lost", http.StatusBadGateway)
			default:
				w.WriteHeader(reply.Code)
				_, _ = w.Write(reply.Body.Bytes())
			}
		}))
		t.Cleanup(proxy.Close)
		sender = notify.NewWithTransport(proxy.URL, http.DefaultTransport, dispatch.DaemonSession("LEGION"))
		defer func() {
			if t.Failed() {
				return
			}
			if status := testwait.Receive(t, "the listener's answer before it was lost", accepted); status != http.StatusOK {
				t.Fatalf("the listener answered %d before the reply was lost, want 200", status)
			}
		}()
	}
	const task = "default/check"
	definition := dispatch.WorkflowTask{ID: "check", Role: string(workerRole), Agent: "named-checker", Text: "Check the pull request.", Repository: liveRepo, PullRequest: reloadFailurePull}
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	board := &ciFailureCommandBoard{snapshot: dispatch.WorkflowSnapshot{Issue: issue, Open: true,
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{definition}}, PullRequests: []dispatch.WorkflowPull{pull},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: definition.ID, Key: task, Role: definition.Role}},
		Checks: []dispatch.WorkflowCheckSet{{Repository: pull.Repository, Head: pull.Head, Current: true, Serial: 1,
			Checks: []dispatch.WorkflowCheck{{ID: reloadFailureCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 1}}}},
	}}
	if tc.runningRetro {
		retro, err := claim.NewToken(project, issue, claim.RoleRetro)
		if err != nil {
			t.Fatal(err)
		}
		register(namedSession, retro)
		const retroTask = "generated/retro/1/work"
		definition := dispatch.WorkflowTask{ID: retroTask, Role: string(claim.RoleRetro)}
		board.snapshot.Tasks = append(board.snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: retroTask, Key: retroTask, Role: definition.Role})
		board.snapshot.Attempts = []dispatch.WorkflowAttempt{{
			ID: custodyTestAttempt, TaskKey: retroTask, Current: true, Definition: definition,
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: namedSession.session}},
		}}
	}
	now := time.Now().UTC()
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), supervisor: r.sup, dispatch: board, project: r.project,
		dispatchProject: "LEGION", notices: sender, log: quietLogger(), now: func() time.Time { return now },
		readNoticeSession: publisher.ReadSessionRegistration}
	var sends []outboxPublish
	if tc.lost {
		runner.notices = ciRolePublisher{sender, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
			sends = append(sends, outboxPublish{topic: topic, key: key})
			return sender.Publish(ctx, topic, message, payload, key)
		}}
	}
	w := &workflowRuntime{pool: st.Pool(), records: runner.records, bootStore: st, dispatch: board, outbox: runner, log: quietLogger(), now: runner.now}
	if err := w.tellTaskCheckFailures(ctx, board.snapshot); err != nil {
		t.Fatal(err)
	}
	var rowID int64
	var role, pickedAttempt string
	if err := st.Pool().QueryRow(ctx, `select id, payload->>'role', coalesce(task_check_failure->>'attempt', '') from outbox
		where issue = $1 and kind = 'role_message' and first_publish is null and task_check_failure is not null`, issue).Scan(&rowID, &role, &pickedAttempt); err != nil {
		t.Fatal(err)
	}
	if role != string(generic) || pickedAttempt != "" {
		t.Fatalf("before the take, notice picked role %q and attempt %q, want generic %q and no attempt", role, pickedAttempt, generic)
	}
	body := workflow.CheckFailureMessage(issue, pull.Repository, pull.Number, reloadFailureCheck, pull.Head)
	var legacyPayload bool
	if err := st.Pool().QueryRow(ctx, `select payload = jsonb_build_object('role', $2::text, 'body', $3::text) from outbox where id = $1`,
		rowID, string(generic), body).Scan(&legacyPayload); err != nil {
		t.Fatal(err)
	}
	if !legacyPayload {
		t.Fatal("the queued role message has fields an older daemon cannot decode")
	}
	summary, _, _ := strings.Cut(body, "\n")
	if tc.vacant || tc.lost || tc.oldPublish {
		row := claimedRow(t, runner, rowID)
		var answer error
		if tc.oldPublish {
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			first := record.FirstPublish{Message: body, Payload: string(encoded), DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt)}
			if _, err := st.Pool().Exec(ctx, `update outbox set first_publish = $2 where id = $1`, row.ID, first); err != nil {
				t.Fatal(err)
			}
			if _, err := publisher.Publish(ctx, notify.RoleTopicPrefix+string(generic), body, body, first.DedupeKey); err != nil {
				t.Fatal(err)
			}
			answer = errors.New("the older daemon lost its first publish answer")
		} else {
			answer = runner.execute(ctx, row)
		}
		if tc.vacant && !wait.OnlyRoutine(answer) {
			t.Fatalf("unheld generic role did not wait: %v", answer)
		}
		if tc.lost && (answer == nil || wait.OnlyRoutine(answer)) {
			t.Fatalf("the reply loss did not leave an unsettled send: %v", answer)
		}
		runner.settle(ctx, row, answer)
		now = now.Add(time.Hour)
	}
	if tc.staleRetry {
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession}, []int{1})
		countMarks := func(want int) {
			t.Helper()
			var count int
			if err := st.Pool().QueryRow(ctx, `select count(*) from processed_events
				where starts_with(event_id, $1) and strpos(event_id, $2) > 0`, issue+":", pull.Head).Scan(&count); err != nil || count != want {
				t.Fatalf("head %s notice marks=%d, want %d: %v", pull.Head, count, want, err)
			}
			t.Logf("current head=%s, original head notice marks=%d", board.snapshot.PullRequests[0].Head, count)
		}
		countMarks(2)
		board.snapshot.PullRequests[0].Head = reloadFailureOtherHead
		restarted := &outbox{pool: st.Pool(), records: runner.records, supervisor: r.sup, dispatch: board, project: r.project,
			dispatchProject: "LEGION", notices: runner.notices, log: quietLogger(), now: runner.now}
		row := claimedRow(t, restarted, rowID)
		restarted.settle(ctx, row, restarted.execute(ctx, row))
		if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
			t.Fatal("the stale retry did not settle")
		}
		if len(sends) != 1 {
			t.Fatalf("the stale retry published instead of discarding: %+v", sends)
		}
		countMarks(0)
		board.snapshot.PullRequests[0].Head = pull.Head
		if err := w.tellTaskCheckFailures(ctx, board.snapshot); err != nil {
			t.Fatal(err)
		}
		var next int64
		if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'role_message'`, issue).Scan(&next); err != nil || next == rowID {
			t.Fatalf("the returning head did not queue a new row: old=%d new=%d: %v", rowID, next, err)
		}
		row = claimedRow(t, restarted, next)
		restarted.settle(ctx, row, restarted.execute(ctx, row))
		if _, pending := outboxRowOf(t, st.Pool(), next); pending {
			t.Fatal("the new row did not settle")
		}
		t.Logf("old row=%d, returning head row=%d, publications=%+v", rowID, next, sends)
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession}, []int{1})
		return
	}
	var replacement *idleRigController
	if tc.lost {
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession}, []int{1})
		if status, body := sessions.listener.freeClaims(genericSession.session); status != http.StatusNoContent {
			t.Fatalf("free the generic role held by the first receiver: %d %s", status, body)
		}
		replacement = sessions.startController("replacement-checker-"+randomSuffix(t), true)
		register(replacement, generic)
	}
	if tc.cancelTester {
		board.snapshot.Tasks[0].Cancelled = true
		architect, err := claim.NewToken(project, issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		register(namedSession, architect)
		runner.notices = ciRolePublisher{publisher, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
			var original, saved, picked string
			if err := st.Pool().QueryRow(ctx, `select first_publish->>'queued_role', payload->>'role', first_publish->'task_notice_target'->>'role'
				from outbox where id = $1`, rowID).Scan(&original, &saved, &picked); err != nil {
				return notify.Published{}, err
			}
			t.Logf("queued role=%s, saved role=%s, selected role=%s", original, saved, picked)
			if original != string(generic) || saved != string(architect) || picked != saved || topic != notify.RoleTopicPrefix+saved {
				return notify.Published{}, fmt.Errorf("stored queued role=%q, selected role=%q, topic=%q", original, picked, topic)
			}
			return publisher.Publish(ctx, topic, message, payload, key)
		}}
		row := claimedRow(t, runner, rowID)
		runner.settle(ctx, row, runner.execute(ctx, row))
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, namedSession}, []int{0, 1})
		return
	}
	var savedKey string
	var row record.OutboxRow
	if tc.crash {
		crashed := errors.New("daemon stopped after saving the recipient and before making the request")
		runner.notices = ciRolePublisher{publisher, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
			var pinned, saved string
			if err := st.Pool().QueryRow(ctx, `select first_publish->'task_notice_target'->>'session',
				first_publish->>'dedupe_key' from outbox where id = $1`, rowID).Scan(&pinned, &saved); err != nil {
				return notify.Published{}, err
			}
			if pinned != genericSession.session || saved == "" || topic != notify.RoleTopicPrefix+string(generic) || key != saved {
				return notify.Published{}, fmt.Errorf("before request: stored session=%q stored key=%q topic=%q key=%q", pinned, saved, topic, key)
			}
			savedKey = key
			return notify.Published{}, crashed
		}}
		row = claimedRow(t, runner, rowID)
		if answer := runner.execute(ctx, row); !errors.Is(answer, crashed) {
			t.Fatalf("first execution did not stop before the request: %v", answer)
		}
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession}, []int{0})
	}
	if tc.readAfterCrash {
		now = now.Add(time.Hour)
		runner = &outbox{pool: st.Pool(), records: runner.records, supervisor: r.sup, dispatch: board, project: r.project,
			dispatchProject: "LEGION", notices: publisher, log: quietLogger(), now: runner.now,
			readNoticeSession: publisher.ReadSessionRegistration}
	}
	if tc.crash && !tc.readAfterCrash {
		recipient := genericSession
		if tc.gone {
			releaseCIFailureClaim(t, sessions, genericSession)
			genericSession.end()
			deleted, err := publisher.DeleteSession(ctx, genericSession.session, notify.DeleteConditions{NotRegisteredAfter: time.Now()})
			if err != nil || !deleted.Deleted {
				t.Fatalf("remove the departed receiver's registration: %+v, %v", deleted, err)
			}
			recipient = sessions.startController("replacement-checker-"+randomSuffix(t), true)
			register(recipient, generic)
		}
		now = now.Add(time.Hour)
		after := &outbox{pool: st.Pool(), records: runner.records, supervisor: r.sup, dispatch: board, project: r.project,
			dispatchProject: "LEGION", log: quietLogger(), now: runner.now,
			readNoticeSession: publisher.ReadSessionRegistration,
			notices: ciRolePublisher{publisher, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
				if message == body && key != savedKey {
					return notify.Published{}, fmt.Errorf("retry changed the message key to %q from %q", key, savedKey)
				}
				return publisher.Publish(ctx, topic, message, payload, key)
			}}}
		queueRoleMessage := func(message string) int64 {
			t.Helper()
			enqueueOutbox(t, st.Pool(), runner.records, mustOutboxRow(t, issue, record.RoleMessage{Role: string(generic), Body: message}, now))
			var id int64
			if err := st.Pool().QueryRow(ctx, `select id from outbox where issue = $1 and payload->>'body' = $2`, issue, message).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		following := "A later message for the same role."
		followingID := queueRoleMessage(following)
		if tc.handover {
			releaseCIFailureClaim(t, sessions, genericSession)
			replacement := sessions.startController("replacement-checker-"+randomSuffix(t), true)
			register(replacement, generic)
			row = claimedRow(t, after, rowID)
			answer := after.execute(ctx, row)
			after.settle(ctx, row, answer)
			if _, pending := outboxRowOf(t, st.Pool(), rowID); !pending || !wait.OnlyRoutine(answer) {
				t.Fatalf("notice pending=%t while B holds the role, answer=%v", pending, answer)
			}
			later := claimedRow(t, after, followingID)
			answer = after.execute(ctx, later)
			after.settle(ctx, later, answer)
			if _, pending := outboxRowOf(t, st.Pool(), followingID); pending || answer != nil {
				t.Errorf("B's ordinary message pending=%t, answer=%v", pending, answer)
			}
			receivers := []*idleRigController{genericSession, replacement}
			assertCIFailureChoiceReceipts(t, publisher, following, receivers, []int{0, 1})
			assertCIFailureChoiceReceipts(t, publisher, summary, receivers, []int{0, 0})
			if _, pending := outboxRowOf(t, st.Pool(), rowID); !pending {
				t.Fatal("the notice settled before A returned")
			}
			if t.Failed() {
				return
			}
			releaseCIFailureClaim(t, sessions, replacement)
			register(genericSession, generic)
			forReturningHolder := "A later message for the returning holder."
			returningID := queueRoleMessage(forReturningHolder)
			returning := claimedRow(t, after, returningID)
			answer = after.execute(ctx, returning)
			after.settle(ctx, returning, answer)
			if _, pending := outboxRowOf(t, st.Pool(), returningID); !pending || !wait.OnlyRoutine(answer) {
				t.Fatalf("A's ordinary message did not wait for A's notice: pending=%t, answer=%v", pending, answer)
			}
			assertCIFailureChoiceReceipts(t, publisher, forReturningHolder, receivers, []int{0, 0})
			now = now.Add(time.Hour)
			row = claimedRow(t, after, rowID)
			after.settle(ctx, row, after.execute(ctx, row))
			if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
				t.Fatal("the notice stayed queued after A returned")
			}
			returning = claimedRow(t, after, returningID)
			answer = after.execute(ctx, returning)
			after.settle(ctx, returning, answer)
			if _, pending := outboxRowOf(t, st.Pool(), returningID); pending || answer != nil {
				t.Fatalf("A's ordinary message stayed queued after A's notice settled: pending=%t, answer=%v", pending, answer)
			}
			assertCIFailureChoiceReceipts(t, publisher, forReturningHolder, receivers, []int{1, 0})
			assertCIFailureChoiceReceipts(t, publisher, summary, receivers, []int{1, 0})
			assertCIFailureChoiceReceipts(t, publisher, following, receivers, []int{0, 1})
			return
		}
		for range 2 {
			row = claimedRow(t, after, rowID)
			answer := after.execute(ctx, row)
			after.settle(ctx, row, answer)
			t.Logf("retry of the saved CI notice: %v", answer)
			if _, pending := outboxRowOf(t, st.Pool(), rowID); !pending {
				break
			}
			now = now.Add(time.Hour)
		}
		row = claimedRow(t, after, followingID)
		answer := after.execute(ctx, row)
		after.settle(ctx, row, answer)
		t.Logf("delivery of the later message: %v", answer)
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{recipient}, []int{1})
		assertCIFailureChoiceReceipts(t, publisher, following, []*idleRigController{recipient}, []int{1})
		for _, id := range []int64{rowID, followingID} {
			if _, pending := outboxRowOf(t, st.Pool(), id); pending {
				t.Errorf("outbox row %d remained pending", id)
			}
		}
		return
	}
	if tc.genericOnly {
		if tc.vacant {
			var unattempted bool
			if err := st.Pool().QueryRow(ctx, `select first_publish is null from outbox where id = $1`, rowID).Scan(&unattempted); err != nil {
				t.Fatal(err)
			}
			register(genericSession, generic)
			defer func() {
				if !unattempted {
					t.Error("vacancy stored a first publish before there was any recipient")
				}
			}()
		}
		row := claimedRow(t, runner, rowID)
		runner.settle(ctx, row, runner.execute(ctx, row))
		if tc.runningRetro {
			assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, namedSession}, []int{1, 0})
		} else {
			assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession}, []int{1})
		}
		if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
			t.Fatal("generic notice did not settle")
		}
		return
	}
	if tc.olderDispatch {
		definition.Role = string(claim.RoleImplementer)
		board.snapshot.Plan.Tasks[0], board.snapshot.Tasks[0].Role = definition, definition.Role
	}
	take, err := st.ReserveTaskTake(ctx, issue, task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: named, Project: r.project,
		Issue: issue, Tree: issue, Role: claim.Role(definition.Role), State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(named, conn)
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: named}); err != nil {
		t.Fatal(err)
	}
	generation := m.Claim().Generation
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: named, Generation: generation, Session: namedSession.session,
			SessionFile: "/sessions/named-checker.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: named, Generation: generation, Session: namedSession.session},
	} {
		if err := m.Handle(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	register(namedSession, named)
	key := claim.TaskLaunch{Issue: issue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, named)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, generation); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, namedSession.session); err != nil {
		t.Fatal(err)
	}
	placement := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: pull.Repository, PullRequest: pull.Number, Revision: pull.Head}
	attempt := dispatch.WorkflowAttempt{ID: key.Attempt, Task: definition.ID, TaskKey: key.Task, Definition: definition, Current: true, TeamRun: take.TeamRun,
		Launches: []dispatch.WorkflowLaunch{{Number: key.Launch, Session: namedSession.session, Placement: placement}}}
	board.snapshot.Attempts, board.snapshot.Tasks[0].Attempt = []dispatch.WorkflowAttempt{attempt}, key.Attempt
	if tc.reportedProducer != "" {
		board.snapshot.Attempts[0].Report = &report.Receipt{Facts: report.Facts{
			Commit: pull.Head, PullRequest: &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number},
		}}
		switch tc.reportedProducer {
		case "request never arrived", "accepted reply lost", "execution end not recorded", "successor holds the reported role", ciFailureUnreadSuccessor:
			unread := tc.reportedProducer == ciFailureUnreadSuccessor
			successorHolds := tc.reportedProducer == "successor holds the reported role" || unread
			arrived := tc.reportedProducer == "accepted reply lost" || tc.reportedProducer == "execution end not recorded" || unread
			unprovenEnd := tc.reportedProducer == "execution end not recorded"
			architect, err := claim.NewToken(project, issue, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			fallback := sessions.startController("ci-fallback-"+randomSuffix(t), true)
			register(fallback, architect)
			target, err := url.Parse(sessions.listener.url)
			if err != nil {
				t.Fatal(err)
			}
			forward := httputil.NewSingleHostReverseProxy(target)
			statuses := make(chan int, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
					forward.ServeHTTP(w, req)
					return
				}
				status := 0
				if arrived {
					reply := httptest.NewRecorder()
					forward.ServeHTTP(reply, req)
					status = reply.Code
				}
				statuses <- status
				http.Error(w, "Envoy's reply was lost", http.StatusBadGateway)
			}))
			t.Cleanup(proxy.Close)
			cut := notify.New(proxy.URL, dispatch.DaemonSession("LEGION"))
			var firstKey string
			runner.notices = ciRolePublisher{cut, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
				var savedRole, savedSession, savedAttempt string
				if err := st.Pool().QueryRow(ctx, `select first_publish->'task_notice_target'->>'role',
					first_publish->'task_notice_target'->>'session', first_publish->'task_notice_target'->>'attempt'
					from outbox where id = $1`, rowID).Scan(&savedRole, &savedSession, &savedAttempt); err != nil {
					return notify.Published{}, err
				}
				if savedRole != string(named) || savedSession != namedSession.session || savedAttempt != "" || topic != notify.RoleTopicPrefix+savedRole {
					return notify.Published{}, fmt.Errorf("the first publication did not save the named producer's role and session")
				}
				firstKey = key
				return cut.Publish(ctx, topic, message, payload, key)
			}}
			row := claimedRow(t, runner, rowID)
			answer := runner.execute(ctx, row)
			var undecided undecidedTaskNoticeSend
			if !errors.As(answer, &undecided) {
				t.Fatalf("the first publish with a lost reply returned %v, want an undecided send", answer)
			}
			wantStatus, wantNamed := 0, 0
			if arrived {
				wantStatus, wantNamed = http.StatusOK, 1
			}
			if got := testwait.Receive(t, "the first publish at the proxy", statuses); got != wantStatus {
				t.Fatalf("the first publish got status %d from Envoy, want %d", got, wantStatus)
			}
			runner.settle(ctx, row, answer)
			var retained bool
			if err := st.Pool().QueryRow(ctx, `select coalesce(send_fault ? 'undecided_before', false) and lease_token = ''
				from outbox where id = $1`, rowID).Scan(&retained); err != nil || !retained {
				t.Fatalf("the settled retry retained undecided_before and released its lease = %t, error %v", retained, err)
			}
			t.Logf("first publish: Envoy status=%d, undecided_before=%t", wantStatus, retained)
			receivers := []*idleRigController{fallback, namedSession, genericSession}
			if unread {
				// The producer does not read, so it records no frame, and the receipt barrier cannot pass it.
				assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{fallback, genericSession}, []int{0, 0})
			} else {
				assertCIFailureChoiceReceipts(t, publisher, summary, receivers, []int{0, wantNamed, 0})
			}
			board.snapshot.Tasks[0].ClosedAt = new(now)
			releaseCIFailureClaim(t, sessions, namedSession)
			namedSession.beat(nil)
			tag, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = now(),
				execution_ended_at = case when $2 then now() end where binding_id = $1::uuid`, launch.BindingID, !unprovenEnd)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("record the reported producer's launch end: %v (%v)", tag, err)
			}
			var successor *idleRigController
			if successorHolds {
				successor = sessions.startController("ci-successor-"+randomSuffix(t), true)
				register(successor, named)
				registration, err := publisher.ReadSessionRegistration(ctx, namedSession.session)
				if err != nil || !registration.Registered || registration.Gone {
					t.Fatalf("the ended producer's registration = %+v, %v, want it still present", registration, err)
				}
				holder, err := publisher.RoleHolder(ctx, string(named))
				if err != nil || holder.Session != successor.session || holder.State != notify.StateLive {
					t.Fatalf("the reported role's holder = %+v, %v, want live successor %s", holder, err, successor.session)
				}
				const nextAttempt = "00000000-0000-4000-8000-000000000017"
				take, err := st.ReserveTaskTake(ctx, issue, task, 2)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskTake(ctx, take, nextAttempt); err != nil {
					t.Fatal(err)
				}
				next, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: nextAttempt, Launch: 1}, take.TeamRun, named)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskSession(ctx, next, successor.session); err != nil {
					t.Fatal(err)
				}
				board.snapshot.Attempts[0].Current = false
				board.snapshot.Attempts = append(board.snapshot.Attempts, dispatch.WorkflowAttempt{ID: nextAttempt,
					Task: definition.ID, TaskKey: task, Definition: definition, Current: true, TeamRun: take.TeamRun})
				board.snapshot.Tasks[0].Attempt, board.snapshot.Tasks[0].ClosedAt = nextAttempt, nil
				if unread {
					// The listener hands the producer's unread copy of the first send to the next holder of
					// its role, under the first key, before the outbox sends again.
					testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the listener to hand the producer's unread copy to its successor", func() bool {
						return successor.framesOf(summary) > 0
					})
					t.Logf("before the outbox retry, %s has %d copies that the listener handed on from %s", successor.session, successor.framesOf(summary), namedSession.session)
				}
			}
			var namedRetries int
			var retryKeys, retryHolders []string
			reopen := func() *outbox {
				return &outbox{pool: st.Pool(), records: record.NewStore(), supervisor: r.sup, dispatch: board, project: r.project,
					dispatchProject: "LEGION", notices: ciRolePublisher{publisher, func(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
						if unprovenEnd && topic == notify.RoleTopicPrefix+string(named) {
							if key != firstKey {
								t.Fatalf("direct HTTP retry used key %q, want %q", key, firstKey)
							}
							namedRetries++
						}
						got, err := publisher.Publish(ctx, topic, message, payload, key)
						if topic == notify.RoleTopicPrefix+string(named) {
							retryKeys, retryHolders = append(retryKeys, key), append(retryHolders, got.Holder)
						}
						return got, err
					}}, log: quietLogger(), now: runner.now,
					readNoticeSession: publisher.ReadSessionRegistration}
			}
			after := reopen()
			now = now.Add(time.Hour)
			row = claimedRow(t, after, rowID)
			answer = after.execute(ctx, row)
			after.settle(ctx, row, answer)
			var saved bool
			var earlier string
			if err := st.Pool().QueryRow(ctx, `select first_publish is not null, coalesce(task_check_failure->>'earlier_key', '')
				from outbox where id = $1`, rowID).Scan(&saved, &earlier); err != nil {
				t.Fatal(err)
			}
			if successorHolds {
				t.Logf("successor holds the role: saved publication=%t, first key=%q, earlier key=%q, answer=%v", saved, firstKey, earlier, answer)
				if saved {
					t.Error("the notice kept the ended producer pinned")
				}
				if unread && earlier != firstKey {
					t.Errorf("the released notice keeps the earlier key %q, want the first send's key %q", earlier, firstKey)
				}
				now = now.Add(time.Minute)
				row = claimedRow(t, after, rowID)
				after.settle(ctx, row, after.execute(ctx, row))
				if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
					t.Error("the notice did not settle with the successor holding the role")
				}
				t.Logf("sends to the reported role after its producer ended: keys=%q, holders=%q", retryKeys, retryHolders)
				if !unread {
					assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{namedSession, successor, fallback}, []int{0, 1, 0})
					return
				}
				if len(retryKeys) != 1 || retryKeys[0] != firstKey || retryHolders[0] != successor.session {
					t.Errorf("the notice went out again under the keys %q to %q, want one send under the first key %q to %s", retryKeys, retryHolders, firstKey, successor.session)
				}
				// The successor has the copy that the listener handed on, and the send under the same
				// key is a repeat for the same holder, which the listener drops.
				assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{successor, fallback}, []int{1, 0})
				return
			}
			t.Logf("retry against the vacant role: saved publication=%t, answer=%v", saved, answer)
			if !errors.Is(answer, notify.ErrNoHolder) || !errors.Is(answer, notify.ErrPublishRefused) || saved != unprovenEnd {
				t.Errorf("the definite vacancy kept the saved publication=%t, want %t: %v", saved, unprovenEnd, answer)
			}
			now = now.Add(time.Hour)
			row = claimedRow(t, after, rowID)
			answer = after.execute(ctx, row)
			after.settle(ctx, row, answer)
			_, pending := outboxRowOf(t, st.Pool(), rowID)
			t.Logf("final retry: pending=%t, answer=%v", pending, answer)
			if pending != unprovenEnd {
				t.Errorf("after retry: pending=%t, want %t", pending, unprovenEnd)
			}
			wantFallback := 1
			if unprovenEnd {
				wantFallback = 0
			}
			assertCIFailureChoiceReceipts(t, publisher, summary, receivers, []int{wantFallback, wantNamed, 0})
			if pending {
				if unprovenEnd {
					register(namedSession, named)
					now = now.Add(time.Hour)
					row = claimedRow(t, after, rowID)
					after.settle(ctx, row, after.execute(ctx, row))
					if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
						t.Error("the notice did not settle after the producer returned")
					}
					if namedRetries < 2 {
						t.Errorf("made %d retries to the reported role, want retries both while vacant and after the session returned", namedRetries)
					}
					t.Logf("direct HTTP reused %q for %d retries and the returning session still has one copy", firstKey, namedRetries)
					assertCIFailureChoiceReceipts(t, publisher, summary, receivers, []int{0, 1, 0})
				}
				return
			}

			restarted := reopen()
			w.records, w.outbox = restarted.records, restarted
			if err := w.tellTaskCheckFailures(ctx, board.snapshot); err != nil {
				t.Fatal(err)
			}
			queued := func() []int64 {
				t.Helper()
				var ids []int64
				if err := st.Pool().QueryRow(ctx, `select array(select id from outbox where issue = $1 and task_check_failure is not null)`, issue).Scan(&ids); err != nil {
					t.Fatal(err)
				}
				return ids
			}
			if got := queued(); len(got) != 0 {
				t.Fatalf("after restarting the outbox, the same failure queued %v, want no rows", got)
			}
			assertCIFailureChoiceReceipts(t, publisher, summary, receivers, []int{1, wantNamed, 0})
			board.snapshot.PullRequests[0].Head = reloadFailureOtherHead
			board.snapshot.Checks[0].Head = reloadFailureOtherHead
			if err := w.tellTaskCheckFailures(ctx, board.snapshot); err != nil {
				t.Fatal(err)
			}
			ids := queued()
			if len(ids) != 1 {
				t.Fatalf("new failing head queued %v, want one notice", ids)
			}
			row = claimedRow(t, restarted, ids[0])
			answer = restarted.execute(ctx, row)
			restarted.settle(ctx, row, answer)
			if _, pending := outboxRowOf(t, st.Pool(), ids[0]); pending || answer != nil {
				t.Fatalf("new failing head did not settle: pending=%t, answer=%v", pending, answer)
			}
			assertCIFailureChoiceReceipts(t, publisher, ciFailureSummary(reloadFailureOtherHead), receivers, []int{1, 0, 0})
			return
		}
		switch tc.reportedProducer {
		case "launch ended":
			tag, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("end the reported launch: %v (%v)", tag, err)
			}
		case "execution ended":
			tag, err := st.Pool().Exec(ctx, `update task_agent_launches set execution_ended_at = now() where binding_id = $1::uuid`, launch.BindingID)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("record the end of the reported execution: %v (%v)", tag, err)
			}
			releaseCIFailureClaim(t, sessions, namedSession)
		case "role vacant":
			releaseCIFailureClaim(t, sessions, namedSession)
		}
		row := claimedRow(t, runner, rowID)
		answer := runner.execute(ctx, row)
		runner.settle(ctx, row, answer)
		_, pending := outboxRowOf(t, st.Pool(), rowID)
		t.Logf("reported producer: pending=%t, answer=%v", pending, answer)
		want := []int{1, 0}
		if tc.reportedProducer == "live" {
			want = []int{0, 1}
		}
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, namedSession}, want)
		if pending || answer != nil {
			t.Fatalf("the reported producer's notice did not settle: pending=%t, answer=%v", pending, answer)
		}
		return
	}
	briefSnapshot := board.snapshot
	if tc.storeFault || tc.briefWithoutCheck {
		briefSnapshot.Checks = nil
	}
	brief, err := renderTaskLaunchBrief(briefSnapshot, attempt, launch, report.Confirmation{Placement: placement},
		taskTextOptions{TaskByCommand: tc.olderDispatch})
	if err != nil {
		t.Fatal(err)
	}
	namedBrief := strings.Count(brief, summary)
	if tc.olderDispatch {
		r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return c.Token == named }
		binder := &ciFailureBriefBinding{text: report.SavedTaskText{BoundAt: new(now)}}
		binding := report.Binding{BindingID: launch.BindingID, TeamRun: launch.TeamRun}
		if tc.briefWriteFault {
			if _, err := st.Pool().Exec(ctx, `create sequence brief_write_attempt;
				create function reject_first_brief_write() returns trigger language plpgsql as $$
				begin
					if nextval('brief_write_attempt') = 1 then raise exception 'brief write unavailable'; end if;
					return new;
				end $$;
				create trigger reject_first_brief_write before update of prepared_task_brief on task_agent_launches
					for each row execute function reject_first_brief_write()`); err != nil {
				t.Fatal(err)
			}
			_, err := w.bindTaskText(ctx, binder, launch, binding, board.snapshot, report.Confirmation{}, brief)
			if err == nil || !strings.Contains(err.Error(), "brief write unavailable") || binder.confirmations != 0 {
				t.Fatalf("failed reservation returned %v after %d confirmations", err, binder.confirmations)
			}
			w = &workflowRuntime{bootStore: st}
		}
		if _, err := w.bindTaskText(ctx, binder, launch, binding, board.snapshot, report.Confirmation{}, brief); err != nil {
			t.Fatal(err)
		}
		board.launch, board.proof, board.session = key, launch.TaskLaunchProof, namedSession.session
		saved := binder.text
		namedBrief = strings.Count(saved.Text, summary)
		saved.Text, saved.ReadAt = "", new(now)
		board.text = saved
		down := errors.New("brief read unavailable")
		if tc.briefMarkFault {
			runner.records = &ciBriefReadFailsOnce{Store: runner.records, err: down}
		} else {
			board.err = down
		}
		row := claimedRow(t, runner, rowID)
		answer := runner.execute(ctx, row)
		if !errors.Is(answer, down) {
			t.Fatalf("the notice did not wait for the transient brief read failure: %v", answer)
		}
		runner.settle(ctx, row, answer)
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, namedSession}, []int{0, 0})
		board.err = nil
		now = now.Add(time.Hour)
	} else {
		if err := m.Handle(ctx, supervise.RequestDeliver{Claim: named, ID: launch.BindingID, Task: brief, PlanTask: task,
			TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the named checker to receive its brief", m.Wait)
		prompts := conn.Prompts()
		if len(prompts) != 1 || prompts[0].DeliveryID != launch.BindingID {
			t.Fatalf("named checker's prompt was not delivered: %+v", prompts)
		}
		if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: named, DeliveryID: launch.BindingID}); err != nil {
			t.Fatal(err)
		}
		namedBrief = strings.Count(prompts[0].Message, summary)
	}
	if tc.vacant {
		register(genericSession, generic)
	}
	if tc.storeFault {
		fault := &pinFailsOnce{Store: runner.records}
		runner.records = fault
		row := claimedRow(t, runner, rowID)
		answer := runner.execute(ctx, row)
		runner.settle(ctx, row, answer)
		var first bool
		if err := st.Pool().QueryRow(ctx, `select payload->>'role', coalesce(task_check_failure->>'attempt', ''), first_publish is not null
			from outbox where id = $1`, rowID).Scan(&role, &pickedAttempt, &first); err != nil {
			t.Fatal(err)
		}
		if !fault.failed.Load() || answer == nil || role != string(generic) || pickedAttempt != "" || first {
			t.Fatalf("recipient did not roll back: role=%q attempt=%q first=%t error=%v", role, pickedAttempt, first, answer)
		}
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, namedSession}, []int{0, 0})
		t.Log("first publication write failed: generic role retained, empty attempt, no first publication and no receipts")
		now = now.Add(time.Hour)
		runner.notices = ciRolePublisher{publisher, func(ctx context.Context, topic, message string, payload any, sentKey string) (notify.Published, error) {
			var savedTask, target, targetRole, savedKey string
			if err := st.Pool().QueryRow(ctx, `select payload->>'role', task_check_failure->>'task', task_check_failure->>'attempt',
				first_publish->'task_notice_target'->>'session', first_publish->'task_notice_target'->>'role', first_publish->>'dedupe_key',
				payload = jsonb_build_object('role', $2::text, 'body', $3::text)
				from outbox where id = $1`, rowID, string(named), body).Scan(&role, &savedTask, &pickedAttempt, &target, &targetRole, &savedKey, &legacyPayload); err != nil {
				return notify.Published{}, err
			}
			if !legacyPayload || role != string(named) || targetRole != role || savedTask != key.Task ||
				pickedAttempt != key.Attempt || target != namedSession.session || topic != notify.RoleTopicPrefix+role || sentKey != savedKey {
				return notify.Published{}, fmt.Errorf("at send: compatible payload=%t role=%q task=%q attempt=%q session=%q topic=%q key=%q",
					legacyPayload, role, savedTask, pickedAttempt, target, topic, sentKey)
			}
			t.Log("retry saved the named role, attempt, session and publication key before sending")
			return publisher.Publish(ctx, topic, message, payload, sentKey)
		}}
	}
	if tc.lost && tc.briefWithoutCheck {
		row := claimedRow(t, runner, rowID)
		answer := runner.execute(ctx, row)
		runner.settle(ctx, row, answer)
		if _, pending := outboxRowOf(t, st.Pool(), rowID); !pending || !wait.OnlyRoutine(answer) || len(sends) != 1 {
			t.Fatalf("the uncertain notice did not wait for its pinned holder: pending=%t sends=%d error=%v", pending, len(sends), answer)
		}
		assertCIFailureChoiceReceipts(t, publisher, summary, []*idleRigController{genericSession, replacement}, []int{1, 0})
		releaseCIFailureClaim(t, sessions, replacement)
		register(genericSession, generic)
		now = now.Add(time.Hour)
	}
	row = claimedRow(t, runner, rowID)
	runner.settle(ctx, row, runner.execute(ctx, row))
	if _, pending := outboxRowOf(t, st.Pool(), rowID); pending {
		t.Fatal("the original role row did not settle")
	}
	receivers := []*idleRigController{genericSession, namedSession}
	want := []int{0, 0}
	wantBrief := 1
	if tc.lost {
		receivers = append(receivers, replacement)
		want = []int{1, 0, 0}
		wantSends := 1
		if tc.briefWithoutCheck {
			wantSends = 2
		}
		if len(sends) != wantSends || sends[0].topic != notify.RoleTopicPrefix+string(generic) ||
			sends[0].key == "" || wantSends == 2 && (sends[1].topic != sends[0].topic || sends[1].key != sends[0].key) {
			t.Errorf("the uncertain send was retried with a different recipient or identity: %+v", sends)
		}
	}
	if tc.oldPublish {
		want[0] = 1
	}
	if tc.storeFault || tc.briefWithoutCheck {
		wantBrief = 0
	}
	if tc.storeFault || tc.briefWithoutCheck && !tc.lost {
		want[1] = 1
	}
	t.Logf("named brief=%d", namedBrief)
	if namedBrief != wantBrief {
		t.Fatalf("named brief told the failure %d times, want %d", namedBrief, wantBrief)
	}
	assertCIFailureChoiceReceipts(t, publisher, summary, receivers, want)
}

func assertCIFailureChoiceReceipts(t *testing.T, publisher *notify.HTTPPublisher, summary string, receivers []*idleRigController, want []int) {
	t.Helper()
	for i, receiver := range receivers {
		marker := fmt.Sprintf("checker observation %s %s", receiver.session, time.Now())
		if err := publisher.Send(t.Context(), notify.Message{Target: receiver.session, Text: marker, IdempotencyKey: marker}); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "the checker receipt barrier", func() bool { return receiver.framesOf(marker) == 1 })
		got := receiver.framesOf(summary)
		t.Logf("%s Envoy=%d", receiver.session, got)
		if got != want[i] {
			t.Errorf("%s received %d Envoy copies, want %d", receiver.session, got, want[i])
		}
	}
}
