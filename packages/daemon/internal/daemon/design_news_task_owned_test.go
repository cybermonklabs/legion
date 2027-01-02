package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A worker owed news of the approved design gets a news-only start. A worker's claim that the task
// path holds no launch of is a session an earlier release left: a start of it would serve a step the
// task workflow does not stand at, and the outbox refuses it. So the news queues no start of that
// claim and logs why; the told row stays owed for the claim's next start. A claim the task path holds
// still gets its start, which shows the read can see one.
func TestUnderTaskSynchronizationNewsQueuesNoStartOfAWorkerTheTaskPathHoldsNoLaunchOf(t *testing.T) {
	t.Parallel()
	worked := fmt.Sprintf("%s/%s@%s", reconcileChild, claim.RoleImplementer, phase.Implementing)
	for _, tc := range []struct {
		name   string
		held   bool
		starts []string
		owned  int
	}{
		{name: "a claim the task path holds", held: true, starts: []string{worked}},
		{name: "a claim of an earlier release", starts: []string{}, owned: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			r.member(reconcileChild, reconcileRoot, phase.Implementing)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			r.told(reconcileChild, record.AudienceHolder, 4)
			r.told(reconcileRoot, record.AudienceArchitect, 4)
			r.owesOpening(reconcileChild, record.AudienceHolder)
			r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, 1)
			worker := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
			r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)
			r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
				return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
			}
			logs, log := watchedLog()
			r.runner.log = log
			if !tc.held {
				r.leftByEarlierRelease = map[claim.Token]bool{worker: true}
			}
			if tc.held {
				r.inTx(func(tx pgx.Tx) error {
					_, err := tx.Exec(r.ctx, `with custody as (insert into task_issue_custody (issue) values ($1) returning team_run)
						insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
						select $1, 'converted-a', gen_random_uuid(), 1, $2, team_run from custody`, reconcileChild, string(worker))
					return err
				})
			}

			if err := r.reconcile(0); err != nil {
				t.Fatalf("settle the tree's news: %v", err)
			}

			if got := startsTo(r.newsStarts()); !slices.Equal(got, tc.starts) {
				t.Fatalf("the news queued the news-only starts %q, want %q", got, tc.starts)
			}
			lines := releaseLogLines(logs, newsTaskOwnedLine)
			if len(lines) != tc.owned {
				t.Fatalf("the news logged %q as starts of workers the task workflow owns, want %d", lines, tc.owned)
			}
			for _, line := range lines {
				if !strings.Contains(line, "claim="+string(worker)) || !strings.Contains(line, newsTaskOwnedReason) {
					t.Fatalf("the news logged %q, want it to name the claim %s and the reason %q", line, worker, newsTaskOwnedReason)
				}
			}
			if owed := r.toldOf(reconcileChild, record.AudienceHolder); tc.owned > 0 && !owed.OpeningOwed {
				t.Fatalf("the told row of %s's holder is %+v after the news queued no start, want its opening still owed", reconcileChild, owed)
			}
		})
	}
}

type workerApprovalNoticeStub struct {
	*changeSetDispatch
	reply func(string, claim.TaskLaunch, string, claim.TaskLaunchProof, string, string) (report.TaskLaunchNoticeReceipt, error)
}

func (s *workerApprovalNoticeStub) PostTaskLaunchNotice(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	return s.reply("POST", launch, session, proof, key, text)
}

func (s *workerApprovalNoticeStub) ReplayTaskLaunchNotice(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	return s.reply("PUT", launch, session, proof, key, text)
}

func TestApprovingTheDesignOfAParkedRootDoesNotLaunchOrNotifyAWorker(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"in_progress", "backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			worker := r.holder(reconcileRoot, claim.RolePlanner, supervise.StateIdle, 1)
			r.client.before = func(artifact string, version int) (int, error) {
				if artifact != reconcileDoc || version != 5 {
					return 0, fmt.Errorf("read history for %s before %d, want %s before version 5", artifact, version, reconcileDoc)
				}
				return 4, nil
			}
			stoppedBy := reconcileRoot
			if status == "in_progress" {
				stoppedBy = ""
			}
			r.inTx(func(tx pgx.Tx) error {
				if _, err := tx.Exec(r.ctx, `update issues set status = $2, dispatch_status = $2, stopped_by = $3 where key = $1`, reconcileRoot, status, stoppedBy); err != nil {
					return err
				}
				if _, err := tx.Exec(r.ctx, `with custody as (insert into task_issue_custody (issue) values ($1) returning team_run)
					insert into task_agent_launches (issue, task_key, attempt, launch, team_run, binding_id, claim_token, session, design_versions)
					select $1, 'plan', gen_random_uuid(), 1, team_run, gen_random_uuid(), $2, 'parked-worker',
						jsonb_build_object('spec:' || $3::text, 4) from custody`, reconcileRoot, worker, reconcileDoc); err != nil {
					return err
				}
				version := 5
				return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec,
					ArtifactID: reconcileDoc, LatestVersion: version, ApprovedVersion: &version, EverOpened: true})
			})
			var sends int
			r.runner.dispatch = &workerApprovalNoticeStub{changeSetDispatch: r.client,
				reply: func(method string, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, _ string) (report.TaskLaunchNoticeReceipt, error) {
					sends++
					if method != "POST" || session != "parked-worker" || launch.Issue != reconcileRoot || launch.Task != "plan" {
						t.Fatalf("unexpected approval %s for %s, launch %+v", method, session, launch)
					}
					return report.TaskLaunchNoticeReceipt{
						Issue: launch.Issue, Task: launch.Task, Run: launch.Attempt, Launch: launch.Launch,
						TeamRun: proof.TeamRun, BindingID: proof.BindingID, Session: session, NoticeKey: key,
						DeliveryState: report.TaskNoticeSent, EnvelopeID: "listener-envelope",
					}, nil
				}}
			if err := r.reconcile(0); err != nil {
				t.Fatal(err)
			}
			if err := r.runner.deliverWorkerApprovals(r.ctx, record.OutboxRow{Issue: reconcileRoot}); err != nil {
				t.Fatal(err)
			}
			if status == "in_progress" {
				if sends != 1 {
					t.Fatalf("approval of the active root sent %d worker notices, want one", sends)
				}
				return
			}
			if sends != 0 {
				t.Fatalf("approval of a parked root sent %d worker notices, want none", sends)
			}
			root := readIssue(t, r.pool, reconcileRoot)
			if root == nil || root.Status != status || root.StoppedBy != reconcileRoot || len(r.newsStarts()) != 0 {
				t.Fatalf("approval changed the parked root or launched a worker: root=%+v starts=%v", root, r.newsStarts())
			}
		})
	}
}

func TestAWorkerApprovalUsesACatchUpKeyOnlyAfterItsRetryWindowEnds(t *testing.T) {
	t.Parallel()
	const session = "original-worker"
	const original = "73eb230b-65a0-47a0-81a5-01bf2c251d02"
	const catchUp = "98c425a2-52b5-4ae5-944c-a2190e31596c"
	const later = "9a76829d-6622-4ced-b025-6e9e6ea56ed7"
	type reply struct {
		method, state, message string
		expired, uncertain     bool
		before                 func()
		lost, refused          bool
	}
	type notice struct{ key, text string }
	for _, scenario := range []string{"same approval", "newer approval", "receipt aged out", "stored before the lost reply",
		"stored during admission", "stored before catch-up relay", "retired before retry", "retired during expiry receipt", "retired after expiry receipt", "sent before retirement"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			worker := r.holder(reconcileRoot, claim.RolePlanner, supervise.StateWorking, 1)
			launch := claim.TaskLaunch{Issue: reconcileRoot, Task: "plan", Attempt: "4510e669-a5d7-4c21-8d7e-a5e614d4145d", Launch: 1}
			proof := claim.TaskLaunchProof{TeamRun: "1aa8d40c-caee-4040-a138-e07ceaba3d92", BindingID: "b7577c15-437b-4215-a53c-465cce4e0782"}
			const designVersion = "spec:artifact-600"
			r.inTx(func(tx pgx.Tx) error {
				if _, err := tx.Exec(r.ctx, `insert into task_issue_custody (issue, team_run) values ($1, $2)`, launch.Issue, proof.TeamRun); err != nil {
					return err
				}
				_, err := tx.Exec(r.ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, team_run, binding_id, claim_token, session, design_versions)
					values ($1, $2, $3, 1, $4, $5, $6, $7, jsonb_build_object($8::text, 4))`,
					launch.Issue, launch.Task, launch.Attempt, proof.TeamRun, proof.BindingID, worker, session, designVersion)
				return err
			})
			approve := func(version int) {
				r.inTx(func(tx pgx.Tx) error {
					return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: launch.Issue, Step: record.DesignStepSpec, ArtifactID: reconcileDoc,
						LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(30 + version)}, EverOpened: true})
				})
			}
			wantVersion := func(want int) {
				t.Helper()
				var version int
				err := r.pool.QueryRow(r.ctx, `select (design_versions->>$2)::int from task_agent_launches where binding_id = $1`, proof.BindingID, designVersion).Scan(&version)
				if err != nil || version != want {
					t.Fatalf("original binding has design version %d (%v), want %d", version, err, want)
				}
			}
			retire := func() {
				r.inTx(func(tx pgx.Tx) error {
					if _, err := tx.Exec(r.ctx, `update task_agent_launches set ended_at = now() where binding_id = $1`, proof.BindingID); err != nil {
						return err
					}
					_, err := tx.Exec(r.ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, team_run, claim_token, session, design_versions)
						values ($1, $2, $3, 2, $4, $5, 'replacement-worker', jsonb_build_object($6::text, 6))`,
						launch.Issue, launch.Task, launch.Attempt, proof.TeamRun, worker, designVersion)
					return err
				})
			}
			client := &workerApprovalNoticeStub{changeSetDispatch: r.client}
			r.runner.dispatch = client
			pass := func(wantErr string, replies ...reply) []notice {
				t.Helper()
				var notices []notice
				client.reply = func(method string, got claim.TaskLaunch, gotSession string, gotProof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
					if got != launch || gotSession != session || gotProof != proof || len(notices) >= len(replies) {
						t.Fatalf("unexpected approval %s %s for %+v session %s proof %+v", method, key, got, gotSession, gotProof)
					}
					response := replies[len(notices)]
					notices = append(notices, notice{key, text})
					if method != response.method {
						t.Fatalf("approval request %s %s, want %s", method, key, response.method)
					}
					if response.before != nil {
						response.before()
					}
					if response.lost {
						return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("Dispatch POST response was lost")
					}
					if response.refused {
						return report.TaskLaunchNoticeReceipt{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
					}
					receipt := report.TaskLaunchNoticeReceipt{MessageID: response.message, Issue: launch.Issue, Run: launch.Attempt,
						Launch: launch.Launch, Task: launch.Task, Session: session, TeamRun: proof.TeamRun, BindingID: proof.BindingID,
						NoticeKey: key, DeliveryState: response.state, RetryWindowEnded: response.expired, PreviousDeliveryUncertain: response.uncertain}
					switch response.state {
					case report.TaskNoticeSent, report.TaskNoticeQueued:
						receipt.EnvelopeID = "listener-envelope"
					case report.TaskNoticeFailed:
						receipt.DeliveryError = "listener refused this attempt"
					}
					return receipt, nil
				}
				err := r.runner.deliverWorkerApprovals(r.ctx, record.OutboxRow{Issue: reconcileRoot})
				if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
					t.Fatalf("approval reconcile returned %v, want error containing %q", err, wantErr)
				}
				if len(notices) != len(replies) {
					t.Fatalf("approval reconcile sent %d requests, want %d", len(notices), len(replies))
				}
				return notices
			}
			pending := "waits for the listener's receipt"
			failed := "listener refused this attempt"
			if scenario == "stored during admission" || scenario == "stored before catch-up relay" {
				initial := pass(failed, reply{method: "POST", state: report.TaskNoticeFailed, message: original})[0]
				agedOut := reply{method: "PUT", state: report.TaskNoticeFailed, message: original, expired: true, uncertain: true}
				pass("", agedOut)
				stored := reply{method: "PUT", state: report.TaskNoticeSent, message: original}
				var reads []notice
				if scenario == "stored during admission" {
					reads = pass("", agedOut, reply{method: "POST", refused: true}, stored)
				} else {
					pass(pending, agedOut, reply{method: "POST", state: report.TaskNoticePending, message: catchUp})
					reads = pass("", reply{method: "PUT", state: report.TaskNoticeFailed, message: catchUp}, stored)
				}
				if got := reads[len(reads)-1]; got != initial {
					t.Fatalf("recovering the predecessor read %+v, want the original %+v", got, initial)
				}
				wantVersion(5)
				pass("")
				return
			}
			if scenario == "same approval" || scenario == "newer approval" || scenario == "receipt aged out" {
				ambiguous := scenario == "receipt aged out"
				initial := pass(failed, reply{method: "POST", state: report.TaskNoticeFailed, message: original})[0]
				wantVersion(4)
				attempts := pass(pending,
					reply{method: "PUT", state: report.TaskNoticeFailed, message: original},
					reply{method: "POST", state: report.TaskNoticePending, message: original})
				if attempts[0] != initial || attempts[1] != initial {
					t.Fatalf("retry changed the request: PUT %+v, POST %+v, originally %+v", attempts[0], attempts[1], initial)
				}
				if got := pass("", reply{method: "PUT", state: report.TaskNoticeFailed, message: original, expired: true})[0]; got != initial {
					t.Fatalf("expiry read changed the request: %+v, originally %+v", got, initial)
				}
				wantVersion(4)
				if r.reconcilesQueued() == 0 {
					t.Fatal("the failed expiry did not queue a fresh read of owed approvals")
				}
				owed := 5
				if scenario == "newer approval" {
					owed = 6
					approve(owed)
				}
				requests := pass(pending,
					reply{method: "PUT", state: report.TaskNoticeFailed, message: original, expired: true, uncertain: ambiguous},
					reply{method: "POST", state: report.TaskNoticePending, message: catchUp})
				if requests[0] != initial {
					t.Fatalf("the catch-up first checked a different receipt: %+v, originally %+v", requests[0], initial)
				}
				next := requests[1]
				prefix := "design-news:" + proof.BindingID + ":"
				originalSet, initialKey := strings.CutPrefix(initial.key, prefix)
				latestSet, catchUpKey := strings.CutPrefix(next.key, prefix+"after:"+original+":")
				if !initialKey || originalSet == "" || strings.Contains(originalSet, ":after:") ||
					!catchUpKey || latestSet == "" || (latestSet == originalSet) != (owed == 5) ||
					!strings.Contains(next.text, fmt.Sprintf(": version %d,", owed)) {
					t.Fatalf("catch-up did not name the original message and latest approval: initial %+v, next %+v", initial, next)
				}
				const warning = "This may repeat an earlier notice of the same version because the listener no longer retains the original receipt."
				if strings.Contains(next.text, warning) != ambiguous {
					t.Fatalf("uncertainty warning in catch-up %q, typed miss %v", next.text, ambiguous)
				}
				wantVersion(4)
				approve(7)
				if got := pass("", reply{method: "PUT", state: report.TaskNoticeQueued, message: catchUp})[0]; got != next {
					t.Fatalf("catch-up recovery changed the request: %+v, originally %+v", got, next)
				}
				wantVersion(owed)
				if got := pass("", reply{method: "POST", state: report.TaskNoticeSent, message: later})[0]; !strings.Contains(got.text, ": version 7,") || strings.Contains(got.key, ":after:") {
					t.Fatalf("the next approval needed a separate notice: %+v", got)
				}
				wantVersion(7)
				pass("")
				return
			}
			if scenario == "stored before the lost reply" {
				initial := pass("Dispatch POST response was lost",
					reply{method: "POST", state: report.TaskNoticeSent, message: original, lost: true})[0]
				if got := pass("", reply{method: "PUT", state: report.TaskNoticeFailed, message: original, expired: true})[0]; got != initial {
					t.Fatalf("the expiry check did not read the original request: %+v, want %+v", got, initial)
				}
				wantVersion(4)
				if got := pass(pending, reply{method: "PUT", state: report.TaskNoticePending, message: original})[0]; got != initial {
					t.Fatalf("an unresolved original receipt checked %+v, want %+v", got, initial)
				}
				if got := pass("", reply{method: "PUT", state: report.TaskNoticeSent, message: original})[0]; got != initial {
					t.Fatalf("the recovered envelope was not read from the original request: %+v, want %+v", got, initial)
				}
				wantVersion(5)
				pass("")
				return
			}
			first := reply{method: "POST", state: report.TaskNoticePending, message: original}
			firstError := pending
			if scenario == "sent before retirement" {
				first.lost = true
				firstError = "Dispatch POST response was lost"
			}
			initial := pass(firstError, first)[0]
			want := reply{method: "PUT", state: report.TaskNoticeFailed, message: original}
			credit := 4
			switch scenario {
			case "retired before retry":
				retire()
			case "retired during expiry receipt":
				want.expired, want.before = true, retire
			case "retired after expiry receipt":
				if got := pass("", reply{method: "PUT", state: report.TaskNoticeFailed, message: original, expired: true})[0]; got != initial {
					t.Fatalf("the expired receipt read changed the request: %+v, originally %+v", got, initial)
				}
				if _, err := r.pool.Exec(r.ctx, `delete from outbox where kind = 'design_changes' and issue = $1`, reconcileRoot); err != nil {
					t.Fatal(err)
				}
				retire()
				want.state, credit = report.TaskNoticeSent, 5
			case "sent before retirement":
				retire()
				want.state, credit = report.TaskNoticeSent, 5
			}
			if got := pass("", want)[0]; got != initial {
				t.Fatalf("the old receipt read changed the request: %+v, originally %+v", got, initial)
			}
			wantVersion(credit)
			var inherited int
			err := r.pool.QueryRow(r.ctx, `select (design_versions->>$2)::int from task_agent_launches
				where issue = $1 and session = 'replacement-worker'`, reconcileRoot, designVersion).Scan(&inherited)
			if err != nil || inherited != 6 {
				t.Fatalf("replacement version %d (%v), want to preserve version 6", inherited, err)
			}
			if got := r.reconcilesQueued(); got != 0 {
				t.Fatalf("retired worker queued %d catch-ups, want none", got)
			}
			pass("")
		})
	}
}

func TestASessionDoesNotRepeatStoredApprovalAfterTakingAnotherTask(t *testing.T) {
	t.Parallel()
	checkTaskApprovalWhileBindingChanges(t, false, false)
}

func TestAReplacementSessionWaitsForItsPredecessorsApprovalReceipt(t *testing.T) {
	t.Parallel()
	checkTaskApprovalWhileBindingChanges(t, true, false)
}

func TestAReplacementSessionInheritsAnUnresolvedReceiptThroughAnotherTask(t *testing.T) {
	t.Parallel()
	checkTaskApprovalWhileBindingChanges(t, true, true)
}

func checkTaskApprovalWhileBindingChanges(t *testing.T, replacement, throughAnotherTask bool) {
	t.Helper()
	for _, scenario := range []struct {
		name       string
		stored     bool
		crossIssue bool
	}{
		{name: "stored", stored: true},
		{name: "not stored"},
		{name: "stored across issues", stored: true, crossIssue: true},
		{name: "not stored across issues", crossIssue: true},
	} {
		if replacement && scenario.crossIssue {
			continue
		}
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			worker := r.holder(reconcileRoot, claim.RolePlanner, supervise.StateWorking, 1)
			firstIssue, firstWorker := reconcileRoot, worker
			if scenario.crossIssue {
				firstIssue = reconcileChild
				r.member(firstIssue, reconcileRoot, phase.Implementing)
				firstWorker = r.holder(firstIssue, claim.RoleImplementer, supervise.StateWorking, 1)
			}
			st, err := testpg.OpenStore(r.ctx, r.pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			const firstSession = "continuing-worker"
			nextSession := firstSession
			const versionKey = "spec:artifact-600"
			const firstID = "73eb230b-65a0-47a0-81a5-01bf2c251d02"
			const nextID = "98c425a2-52b5-4ae5-944c-a2190e31596c"
			first := claim.TaskLaunch{Issue: firstIssue, Task: "plan", Attempt: "4510e669-a5d7-4c21-8d7e-a5e614d4145d", Launch: 1}
			next := claim.TaskLaunch{Issue: reconcileRoot, Task: "build", Attempt: "6f3ac539-0ca4-46fa-ab78-f62de4503dc7", Launch: 1}
			if throughAnotherTask {
				nextSession = "replacement-worker"
			} else if replacement {
				nextSession, next.Task = "replacement-worker", first.Task
			}
			firstProof := claim.TaskLaunchProof{TeamRun: "1aa8d40c-caee-4040-a138-e07ceaba3d92", BindingID: "b7577c15-437b-4215-a53c-465cce4e0782"}
			nextProof := claim.TaskLaunchProof{TeamRun: firstProof.TeamRun, BindingID: "741f2caa-6372-41a1-9380-914de8ed596d"}
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `insert into task_issue_custody (issue, team_run) values ($1, $2)`, reconcileRoot, firstProof.TeamRun)
				return err
			})
			bind := func(launch claim.TaskLaunch, proof claim.TaskLaunchProof, token claim.Token, session string) {
				t.Helper()
				r.inTx(func(tx pgx.Tx) error {
					if _, err := tx.Exec(r.ctx, `insert into task_issue_custody (issue) values ($1) on conflict do nothing`, launch.Issue); err != nil {
						return err
					}
					_, err := tx.Exec(r.ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, team_run, binding_id, claim_token)
						values ($1, $2, $3, $4, $5, $6, $7)`,
						launch.Issue, launch.Task, launch.Attempt, launch.Launch, proof.TeamRun, proof.BindingID, token)
					return err
				})
				if err := st.RecordTaskSession(r.ctx, store.SavedTaskLaunch{TaskLaunch: launch, TaskLaunchProof: proof, Claim: token}, session); err != nil {
					t.Fatalf("bind %s's %s to %s: %v", launch.Issue, launch.Task, session, err)
				}
			}
			retire := func(proof claim.TaskLaunchProof) {
				t.Helper()
				r.inTx(func(tx pgx.Tx) error {
					_, err := tx.Exec(r.ctx, `update task_agent_launches set ended_at = now() where binding_id = $1`, proof.BindingID)
					return err
				})
			}
			approve := func(version int) {
				t.Helper()
				r.inTx(func(tx pgx.Tx) error {
					return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: reconcileRoot, Step: record.DesignStepSpec,
						ArtifactID: reconcileDoc, LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(30 + version)}, EverOpened: true})
				})
			}
			approvalOf := func(proof claim.TaskLaunchProof) int {
				t.Helper()
				var version int
				if err := r.pool.QueryRow(r.ctx, `select coalesce((design_versions->>$2)::int, 0) from task_agent_launches where binding_id = $1`,
					proof.BindingID, versionKey).Scan(&version); err != nil {
					t.Fatal(err)
				}
				return version
			}
			approve(4)
			if scenario.crossIssue {
				previous := claim.TaskLaunch{Issue: reconcileRoot, Task: "research", Attempt: "ef2334a6-3136-4d9c-ab7d-1c59a5452531", Launch: 1}
				previousProof := claim.TaskLaunchProof{TeamRun: firstProof.TeamRun, BindingID: "c664408e-77ee-4983-8409-a56085d31497"}
				bind(previous, previousProof, worker, firstSession)
				if version := approvalOf(previousProof); version != 4 {
					t.Fatalf("the earlier task started at version %d, want 4", version)
				}
				retire(previousProof)
			}
			bind(first, firstProof, firstWorker, firstSession)
			approve(5)
			client := &workerApprovalNoticeStub{changeSetDispatch: r.client}
			r.runner.dispatch = client
			logs, logger := watchedLog()
			r.runner.log = logger
			reconcile := func() error {
				return r.runner.deliverWorkerApprovals(r.ctx, record.OutboxRow{Issue: reconcileRoot})
			}
			sent := func(launch claim.TaskLaunch, proof claim.TaskLaunchProof, session, id, key string) report.TaskLaunchNoticeReceipt {
				return report.TaskLaunchNoticeReceipt{MessageID: id, Issue: launch.Issue, Run: launch.Attempt, Launch: launch.Launch,
					Task: launch.Task, Session: session, TeamRun: proof.TeamRun, BindingID: proof.BindingID, NoticeKey: key,
					DeliveryState: report.TaskNoticeSent, EnvelopeID: "envelope-" + id}
			}
			var initialKey, initialText string
			var deliveries int
			client.reply = func(method string, launch claim.TaskLaunch, recipient string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
				if method != "POST" || launch != first || proof != firstProof || recipient != firstSession || initialKey != "" || !strings.Contains(text, ": version 5,") {
					t.Fatalf("unexpected initial send %s %s to %s", method, key, recipient)
				}
				initialKey, initialText = key, text
				if scenario.stored {
					deliveries++
				}
				return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("lost approval response")
			}
			if err := reconcile(); initialKey == "" || err == nil || !strings.Contains(err.Error(), "lost approval response") {
				t.Fatalf("the first notice did not lose its response: %v", err)
			}
			retire(firstProof)
			if throughAnotherTask {
				middle := claim.TaskLaunch{Issue: reconcileRoot, Task: next.Task, Attempt: "1d73d9b1-3fc5-490d-90c1-8c6fccc649c9", Launch: 1}
				middleProof := claim.TaskLaunchProof{TeamRun: firstProof.TeamRun, BindingID: "0bb79d48-7e44-4a0e-8fd4-4a8a2ad829c4"}
				bind(middle, middleProof, worker, firstSession)
				if version := approvalOf(middleProof); version != 4 {
					t.Fatalf("the intermediate binding started at version %d while the receipt was unresolved, want 4", version)
				}
				retire(middleProof)
			}
			bind(next, nextProof, worker, nextSession)
			if version := approvalOf(nextProof); version != 4 {
				t.Fatalf("the new binding started at version %d with the version 5 receipt unresolved, want 4", version)
			}
			var replays int
			var receiptAvailable bool
			client.reply = func(method string, launch claim.TaskLaunch, recipient string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
				if method != "PUT" || launch != first || proof != firstProof || recipient != firstSession || key != initialKey || text != initialText {
					t.Fatalf("continuing worker got a fresh send before the original receipt settled: %s %s", method, key)
				}
				replays++
				if !receiptAvailable {
					return report.TaskLaunchNoticeReceipt{DeliveryState: report.TaskNoticePending}, nil
				}
				if scenario.stored {
					return sent(first, firstProof, firstSession, firstID, key), nil
				}
				return report.TaskLaunchNoticeReceipt{}, &dispatch.Error{Status: http.StatusNotFound, Code: "RUN_REPORT_NOT_FOUND"}
			}
			if err := reconcile(); err == nil || !strings.Contains(err.Error(), "waits for the listener's receipt") || replays != 1 {
				t.Fatalf("the new task did not wait for the original receipt: replays=%d, error=%v", replays, err)
			}
			receiptAvailable = true
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `update outbox set lease_until = now() + interval '1 hour' where kind = 'design_changes' and issue = $1`, reconcileRoot)
				return err
			})
			queued := r.reconcilesQueued()
			if err := reconcile(); err != nil || replays != 2 || r.reconcilesQueued() <= queued {
				t.Fatalf("resolve the original receipt and recheck the current binding: replays=%d, error=%v", replays, err)
			}
			var sends int
			client.reply = func(method string, launch claim.TaskLaunch, recipient string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
				if scenario.stored || method != "POST" || launch != next || proof != nextProof || recipient != nextSession || key == initialKey ||
					!strings.Contains(text, "version 5, since version 4, which your task last took") {
					t.Fatalf("unexpected notice after original lookup: %s %s", method, key)
				}
				sends++
				deliveries++
				return sent(next, nextProof, nextSession, nextID, key), nil
			}
			if err := reconcile(); err != nil || (sends == 0) != scenario.stored || sends > 1 {
				t.Fatalf("continuing session sent %d new notices after stored=%t: %v", sends, scenario.stored, err)
			}
			if err := reconcile(); err != nil || (sends == 0) != scenario.stored || sends > 1 {
				t.Fatalf("repeated reconcile sent another approval: sends=%d, error=%v", sends, err)
			}
			if version := approvalOf(nextProof); version != 5 || deliveries != 1 {
				t.Fatalf("the current binding has version %d and this session saw %d effective notices, want version 5 and one", version, deliveries)
			}
			var receivedFirst, receivedNext int
			err = r.pool.QueryRow(r.ctx, `select coalesce((original.design_received_versions->>$3)::int, 0),
				coalesce((successor.design_received_versions->>$3)::int, 0)
				from task_agent_launches original cross join task_agent_launches successor
				where original.binding_id = $1 and successor.binding_id = $2`,
				firstProof.BindingID, nextProof.BindingID, versionKey).Scan(&receivedFirst, &receivedNext)
			if err != nil || receivedFirst+receivedNext != 5 || (receivedFirst == 5) != scenario.stored {
				t.Fatalf("exact receipts credited original=%d successor=%d, stored original=%v: %v", receivedFirst, receivedNext, scenario.stored, err)
			}
			reached := releaseLogLines(logs, "task approval notice reached a worker")
			if len(reached) != 1 || !strings.Contains(reached[0], "level=INFO") {
				t.Fatalf("one accepted receipt must log one worker reached at INFO: %q", reached)
			}
			passed := releaseLogLines(logs, "task approval notice passed over a worker")
			if scenario.stored {
				if len(passed) != 0 {
					t.Fatalf("the stored original was never passed over: %q", passed)
				}
			} else if len(passed) != 1 || !strings.Contains(passed[0], "level=INFO") ||
				!strings.Contains(passed[0], "reason=RUN_REPORT_NOT_FOUND") {
				t.Fatalf("the old binding was passed over once at INFO with Dispatch's reason: %q", passed)
			}
			if scenario.crossIssue && !scenario.stored {
				retire(nextProof)
				returning := claim.TaskLaunch{Issue: firstIssue, Task: "review", Attempt: "84f645ac-6c18-423d-9191-d4050cc8a8d4", Launch: 1}
				returningProof := claim.TaskLaunchProof{TeamRun: firstProof.TeamRun, BindingID: "04544e67-ff66-4b66-9c28-25d193172bf6"}
				bind(returning, returningProof, firstWorker, firstSession)
				if version := approvalOf(returningProof); version != 5 {
					t.Fatalf("the task in the earlier issue inherited version %d, want the current session's version 5", version)
				}
			}
		})
	}
}

func TestAnOwedTaskApprovalSurvivesProjectPause(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	worker := r.holder(reconcileRoot, claim.RolePlanner, supervise.StateWorking, 1)
	r.bindApprovalWorker(reconcileRoot, worker)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.record(reconcilePair, "")
	now := time.Now().UTC()
	r.runner.now = func() time.Time { return now }
	openLegionPause(t, r.pool, now)
	st, err := testpg.OpenStore(r.ctx, r.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	var sends int
	r.runner.dispatch = &workerApprovalNoticeStub{changeSetDispatch: r.client,
		reply: func(method string, launch claim.TaskLaunch, session string, _ claim.TaskLaunchProof, _, text string) (report.TaskLaunchNoticeReceipt, error) {
			sends++
			if method != http.MethodPost || launch.Issue != reconcileRoot || launch.Task != "work" || session != "ses" ||
				!strings.Contains(text, "version 5, since version 4, which your task last took") {
				t.Fatalf("unexpected approval %s %s for %s: %s", method, launch.Task, session, text)
			}
			return report.TaskLaunchNoticeReceipt{DeliveryState: report.TaskNoticeSent, EnvelopeID: "accepted"}, nil
		}}
	row := mustOutboxRow(t, reconcileRoot, record.DesignNewsReconcile{}, now)
	r.inTx(func(tx pgx.Tx) error {
		var err error
		row.ID, err = r.records.EnqueueID(r.ctx, tx, row)
		return err
	})
	if err := r.runner.runRow(r.ctx, row); err != nil {
		t.Fatal(err)
	}
	if sends != 0 {
		t.Fatalf("the worker received %d notices while the project was paused", sends)
	}
	var due time.Time
	if err := r.pool.QueryRow(r.ctx, `select next_at from outbox where id = $1`, row.ID).Scan(&due); err != nil {
		t.Fatalf("the original approval reconcile must still be owed during the pause: %v", err)
	}
	if _, err := st.Resume(r.ctx, store.ResumeRequest{Project: "LEGION",
		By: store.PauseActor{Kind: store.PauseByOperator}, At: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	now = due.Add(time.Second)
	rows, err := r.runner.listDue(r.ctx, reconcileRoot, []record.OutboxKind{record.OutboxKindDesignChanges}, now)
	if err != nil || !slices.ContainsFunc(rows, func(due record.OutboxRow) bool { return due.ID == row.ID }) {
		t.Fatalf("the original reconcile %d did not become due after resume: %v (%v)", row.ID, rows, err)
	}
	for _, due := range rows {
		if err := r.runner.runRow(r.ctx, due); err != nil {
			t.Fatal(err)
		}
	}
	if sends != 1 || r.reconcilesQueued() != 0 {
		t.Fatalf("the resumed worker received %d notices and owes %d reconciliations, want one notice and nothing left", sends, r.reconcilesQueued())
	}
}

func TestAnApprovalSendWaitsWhenProjectPausesDuringTheChangeRead(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	worker := r.holder(reconcileRoot, claim.RolePlanner, supervise.StateWorking, 1)
	r.bindApprovalWorker(reconcileRoot, worker)
	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		openLegionPause(t, r.pool, time.Now().UTC())
		return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []documents.ArtifactSectionChange{{Heading: "Design", Change: documents.ChangeChanged}}}, nil
	}
	r.runner.dispatch = &workerApprovalNoticeStub{changeSetDispatch: r.client,
		reply: func(method string, _ claim.TaskLaunch, _ string, _ claim.TaskLaunchProof, _, _ string) (report.TaskLaunchNoticeReceipt, error) {
			t.Fatalf("the paused project still issued %s for its approval notice", method)
			return report.TaskLaunchNoticeReceipt{}, nil
		}}
	err := r.runner.deliverWorkerApprovals(r.ctx, record.OutboxRow{Issue: reconcileRoot})
	if err == nil || !strings.Contains(err.Error(), "wait for project LEGION to resume") {
		t.Fatalf("approval reconcile returned %v, want the project pause to hold it", err)
	}
}

func TestAQueuedPhaseNewsStartCannotStartTheCurrentTaskWorker(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	token := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
	r.bindApprovalWorker(reconcileChild, token)
	issue := readIssue(t, r.pool, reconcileChild)
	original := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, News: true, Task: "old phase task", RetroRun: 1}
	row := record.OutboxRow{Issue: reconcileChild, CreatedAt: r.runner.now()}
	_, finished, err := r.runner.startNewsOf(r.ctx, row, *issue, original, record.Run{}, nil, false, token)
	var turnsInto *finishedWith
	if !finished || !errors.As(err, &turnsInto) {
		t.Fatalf("the old phase start must finish as an opening message, got finished=%t and %v", finished, err)
	}
	var queued record.AgentMessage
	if err := json.Unmarshal(turnsInto.successor.Payload, &queued); err != nil || queued.Of == nil ||
		queued.Of.Agent != token || queued.Of.Request.Op != tellPhaseOpening {
		t.Fatalf("the successor is not an opening message for %s: %+v (%v)", token, queued, err)
	}
	delivery, why, err := r.runner.startWords(r.ctx, 1, *queued.Of, nil, "")
	if err != nil || why != "" || delivery.Task != "" || delivery.RetroRun != 0 {
		t.Fatalf("the opening message retained old task text or retro instructions: %+v, %q, %v", delivery, why, err)
	}
}

func TestTaskApprovalAlsoClearsTheSameSessionsPhaseNews(t *testing.T) {
	t.Parallel()
	checkTaskApprovalPhaseNews(t, false)
}

func TestTaskApprovalDoesNotClearAPhaseOpeningThatCameDuringSend(t *testing.T) {
	t.Parallel()
	checkTaskApprovalPhaseNews(t, true)
}

func checkTaskApprovalPhaseNews(t *testing.T, laterOpening bool) {
	t.Helper()
	r := newNewsReconcileRig(t)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	worker := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.owesOpening(reconcileChild, record.AudienceHolder)
	r.record(reconcilePair, "")
	issue := readIssue(t, r.pool, reconcileChild)
	request := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Task: "Continue the work."}
	before, err := r.runner.newsForStart(r.ctx, *issue, request, worker)
	if err != nil || len(before.news) == 0 {
		t.Fatalf("the phase start must carry a real debt before the task delivery: %s, %v", before.news, err)
	}
	r.bindApprovalWorker(reconcileChild, worker)
	var sends int
	r.runner.dispatch = &workerApprovalNoticeStub{changeSetDispatch: r.client,
		reply: func(method string, launch claim.TaskLaunch, session string, _ claim.TaskLaunchProof, _, text string) (report.TaskLaunchNoticeReceipt, error) {
			if method != http.MethodPost || launch.Issue != reconcileChild || session != "ses" {
				t.Fatalf("unexpected task approval %s for %s to %s", method, launch.Issue, session)
			}
			if !strings.Contains(text, "The design gate of "+reconcileRoot+" opened") {
				t.Fatalf("the task notice must carry the phase opening it settles: %q", text)
			}
			inFlight, err := r.runner.newsForStart(r.ctx, *issue, request, worker)
			if err != nil || len(inFlight.news) != 0 {
				t.Errorf("while the task approval waits for its receipt the phase start gets %s, %v", inFlight.news, err)
			}
			if laterOpening {
				r.owesOpening(reconcileChild, record.AudienceHolder)
			}
			sends++
			return report.TaskLaunchNoticeReceipt{DeliveryState: report.TaskNoticeSent, EnvelopeID: "accepted"}, nil
		}}
	if err := r.runner.deliverWorkerApprovals(r.ctx, record.OutboxRow{Issue: reconcileRoot}); err != nil {
		t.Fatal(err)
	}
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update task_agent_launches set ended_at = now() where claim_token = $1`, worker)
		return err
	})
	news, err := r.runner.newsForStart(r.ctx, *issue, request, worker)
	if err != nil {
		t.Fatal(err)
	}
	if told := r.toldOf(reconcileChild, record.AudienceHolder); sends != 1 ||
		told.Versions[record.DesignStepSpec] != 5 || told.OpeningOwed != laterOpening || (len(news.news) != 0) != laterOpening {
		t.Fatalf("after %d task approvals the phase holder has %+v and its next news is %s, want version 5 and opening owed=%t",
			sends, told, news.news, laterOpening)
	}
}

func (r *newsReconcileRig) bindApprovalWorker(issue string, worker claim.Token) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `with custody as (insert into task_issue_custody (issue) values ($1) returning team_run)
			insert into task_agent_launches (issue, task_key, attempt, launch, team_run, claim_token, session, design_versions)
			select $1, 'work', gen_random_uuid(), 1, team_run, $2, 'ses', jsonb_build_object('spec:' || $3::text, 4) from custody`,
			issue, worker, reconcileDoc)
		return err
	})
}
