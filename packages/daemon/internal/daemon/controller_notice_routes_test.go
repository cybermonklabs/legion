package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

// daemonNoticeFixture is the path of a published controller notice golden from this package's
// directory: packages/contracts/fixtures/daemon-notice, which pi-envoy's tests read, so the
// controller's plugin and the daemon check one text.
func daemonNoticeFixture(name string) string {
	return filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-notice", name)
}

// daemonNoticeRewrite is the command that writes the published controller notice goldens again.
const daemonNoticeRewrite = "LEGION_TEST_PG_DSN=... go test ./internal/daemon/ -run 'AControllerNoticeIsPublishedWith' -update"

// routedOutbox is an outbox over a store with a registered controller whose session holds the
// controller's role live, so a notice that goes to the controller is published, and whose log is
// written to logged as JSON.
func routedOutbox(t *testing.T, logged *bytes.Buffer, now func() time.Time) (*outbox, *controllerRoleListener) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := &outbox{log: slog.New(slog.NewJSONHandler(logged, nil)), pool: pool, dispatchProject: "LEGION",
		records: record.NewStore(), notices: notify.New(server.URL, ""), project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	return runner, listener
}

func TestAPendingBoardWakeFromAnOlderBuildIsFinishedUnsent(t *testing.T) {
	t.Parallel()
	for _, kind := range []record.NoticeKind{
		record.TickNotice, record.TriageNotice, record.TodoNotice, record.SlotFreeNotice,
		record.ProjectPausedNotice, record.ProjectResumedNotice, "worker-died",
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC()
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			notice := record.ControllerNotice{Kind: kind}
			if kind == "worker-died" {
				notice.Role, notice.Reason = claim.RoleArchitect, "the root process ended"
			}
			if kind == record.ProjectPausedNotice || kind == record.ProjectResumedNotice {
				notice.Pause = &record.ProjectPause{ID: 1, By: record.PauseActor{Kind: record.PauseByOperator}, At: now.Add(-time.Minute)}
				if kind == record.ProjectPausedNotice {
					notice.Pause.Reason = "maintenance"
				}
			}
			enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-1", notice, now.Add(-time.Minute)))
			retiredID := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := listener.publishes(); len(got) != 0 {
				t.Errorf("sent retired notice %s to the controller: %+v", kind, got)
			}
			if got := outboxRows(t, runner.pool); got != 0 {
				t.Errorf("outbox has %d rows after settling retired row %d, want none", got, retiredID)
			}
			enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-1",
				record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree has not moved"}, now.Add(-time.Second)))
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := listener.publishes(); len(got) != 1 || got[0].Topic != controllerRoleTopic {
				t.Errorf("published %+v, want only the retained tree-stalled route", got)
			}
		})
	}
}

func TestADeadLetterSettlesOnlyItsExactRetiredControllerNotice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, seed := range []struct {
		id            int64
		project, kind string
	}{
		{27, "LEGION", "tick"},
		{28, "OTHER", "tick"},
		{29, "LEGION", "tree-stalled"},
	} {
		payload, err := json.Marshal(map[string]string{"kind": seed.kind, "key": record.OutboxPublishKey(seed.id, now)})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RetainControllerNotice(ctx, pool, seed.project, seed.id, seed.project+"-1", payload, now); err != nil {
			t.Fatal(err)
		}
	}
	var logged bytes.Buffer
	handler := controllerNoticeDeadLetters{project: "LEGION", log: slog.New(slog.NewJSONHandler(&logged, nil))}
	key := record.OutboxPublishKey(27, now)
	for _, letter := range []struct{ id, key string }{
		{"wrong-time", record.OutboxPublishKey(27, now.Add(time.Microsecond))},
		{"foreign-project", record.OutboxPublishKey(28, now)},
		{"still-active", record.OutboxPublishKey(29, now)},
		{"retired", key},
		{"retired", key},
	} {
		if _, err := intake.ApplyFact(ctx, pool, "envoy", letter.id, intake.ControllerNoticeDeadLetter{Key: letter.key}, handler); err != nil {
			t.Fatalf("apply %s: %v", letter.id, err)
		}
	}
	lines := loggedMessages(t, logged.String(), "controller delivery report matched a retired notice")
	if len(lines) != 1 || lines[0]["key"] != key || lines[0]["issue"] != "LEGION-1" || lines[0]["kind"] != "tick" {
		t.Fatalf("settlements = %+v, want one for LEGION-1's old tick under %s", lines, key)
	}
}

func TestAPendingFaultNoticeFromAnOlderBuildBecomesOneFault(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	cases := []struct {
		kind         record.NoticeKind
		reason, want string
	}{
		{record.IntakeGaveUpNotice, "", "intake-gave-up"},
		{record.MemoryGuardKillNotice, "The pod's kernel stopped one of your processes.", "memory-guard-kill"},
		{record.ArchitectStalledNotice, "the architect took nothing: the task of phase entry 9 is still queued", "architect-took-nothing"},
		{record.ArchitectStalledNotice, "the architect's claim cannot be reached: it failed", "architect-unreachable"},
		{record.ArchitectStalledNotice, "the root is slow before its gate: the phase entry is confirmed", ""},
		{record.ProviderErrorsNotice, "6 turns in a row ended in provider errors.", "provider-errors"},
		{record.CoreObligationControllerNotice, "The configured model is unavailable.", "core-obligation-config"},
		{record.WorkspaceNoReaderNotice, "No path could read the pod's disk.", "workspace-no-reader"},
		{record.WorkspaceKeptNotice, "The daemon kept the pod and its disk.", "workspace-kept"},
		{record.WorkspaceTakenNotice, "The pod is gone; the disk is a kept volume.", "workspace-taken"},
		{record.PodWaitHeldNotice, "Resume or stop that claim. Then the daemon replaces or removes the pod.", "idle-suspension-held"},
		{record.PodWaitHeldNotice, "The idle release of this deployment is off (idle_minutes: 0), so the daemon keeps that pod.", "idle-release-disabled"},
		{record.PodWaitHeldNotice, "The last read of its workspace failed. No role runs in the pod, so the daemon keeps the pod and opens no update round for it.", "idle-release-declined"},
		{record.PodWaitHeldNotice, "The last read of its workspace failed. The daemon keeps the pod and opens no update round of it while that read stands.", "update-workspace-declined"},
		{record.PodWaitHeldNotice, "Only the update round of the pod ends this wait. The pause of the project ended, but its hold of the pod stands.", ""},
		{record.PodWaitHeldNotice, "Only the update round of the pod ends this wait. The project's pod_update_limit (1) holds back that round now.", ""},
		{record.UpdateStalledNotice, "The bound of the update round is past. The daemon does not replace the pod until a resume lifts each of these suspensions.", "update-suspended"},
		{record.UpdateStalledNotice, "The bound of the update round is past. The claims of the issue record two pods. A replacement is in flight, and the round waits for it.", ""},
		{record.UpdateStalledNotice, "The bound of the update round is past. No claim of the issue records a process in the pod of the round. The daemon has no process to replace the pod through.", "update-no-process"},
		{record.UpdateStalledNotice, "The bound of the update round is past. The daemon cannot read the pod of the round from the runtime.", "update-pod-unread"},
		{record.UpdateStalledNotice, "The bound of the update round is past. The pod replacement failed.", "update-replacement-failed"},
		{record.UpdateStalledNotice, "The bound of the update round is past. The pod replacement waits for a role's machine, which was deciding something.", ""},
		{record.UpdateStalledNotice, "The bound of the update round is past. No claim of this issue records a process in a pod. The round waits for a resume of one of these agents.", "update-podless-suspended"},
		{record.UpdateStalledNotice, "A project's pause held pod pod-1 of LEGION-9. The round kept the pod and its disk, and ended.", "update-kept-after-pause"},
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%02d_%s", i, tc.kind), func(t *testing.T) {
			issue := fmt.Sprintf("LEGION-%d", i+1)
			notice := record.ControllerNotice{Kind: tc.kind, Reason: tc.reason}
			switch tc.kind {
			case record.IntakeGaveUpNotice:
				issue = "LEGION"
				notice.Count = 1
				notice.GiveUps = []record.NoticeGiveUp{{ID: 1, Consumer: "dispatch", Subject: "issue.LEGION-9"}}
			case record.CoreObligationControllerNotice:
				notice.Obligation = &record.ObligationRef{Kind: "step", Subject: "LEGION-9/default/2/implementer/1", Episode: 1}
			case record.MemoryGuardKillNotice:
				issue = "LEGION"
				notice.Role = claim.RoleController
			case record.UpdateStalledNotice:
				notice.Update = &record.UpdateStalled{Round: "pod:pod-1", Reasons: "image changed", Waiting: []record.UpdateWaiting{
					{Claim: string(mustClaimToken(t, issue, claim.RoleImplementer)), Role: claim.RoleImplementer, State: "idle"},
				}}
			}
			id := runLegacyFaultNotice(t, runner, issue, notice, now)
			assertRetiredFault(t, runner, id, tc.want, notice)
		})
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("legacy rows attempted controller delivery: %v", got)
	}
}

func TestAPendingEscalationWithNoTargetBecomesOneFault(t *testing.T) {
	t.Parallel()
	for _, kind := range []record.NoticeKind{"held", record.ArchitectEscalationNotice} {
		t.Run(string(kind), func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			const issue = "LEGION-1"
			notice := record.ControllerNotice{Kind: kind, Reason: "Please preserve the pod before releasing it"}
			if kind == "held" {
				notice.Phase, notice.Reason, notice.Escalation = phase.Implementing, string(record.HoldEscalated), notice.Reason
			}
			row := datedOutboxRow(t, issue, notice, now.Add(-time.Minute))
			enqueueOutbox(t, runner.pool, runner.records, row)
			row.ID = noticeRowID(t, runner.pool)
			if err := runner.runRow(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			assertRetiredFault(t, runner, row.ID, "escalation", notice)
			replayRetiredNotice(t, runner, row, notice)
			replayRetiredNotice(t, runner, row, notice)
			assertRetiredFault(t, runner, row.ID, "escalation", notice)
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("untargeted escalation attempted controller delivery: %v", got)
			}
		})
	}
}

func TestAPendingRoutedEscalationKeepsItsTarget(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	const issue = "LEGION-2"
	notice := record.ControllerNotice{Kind: record.ArchitectEscalationNotice, Reason: "The parent can fix its dependency"}
	row := datedOutboxRow(t, issue, notice, now.Add(-time.Minute))
	enqueueOutbox(t, runner.pool, runner.records, row)
	row.ID = noticeRowID(t, runner.pool)
	target := record.Notice{Kind: record.ParentEscalationNotice, Reason: notice.Reason}
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, issue, target, row.CreatedAt))
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := runner.records.MarkProcessed(ctx, tx, "routed-escalation:parent", record.OutboxPublishKey(row.ID, row.CreatedAt))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.runRow(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	replayRetiredNotice(t, runner, row, notice)
	assertRetiredFault(t, runner, row.ID, "", notice)
	if left := alertRows(t, runner, row.ID); left != 0 {
		t.Fatalf("routed notice still has %d rows", left)
	}
	if left := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindNotice); left != 1 {
		t.Fatalf("target notice is not retained: got %d rows, want one", left)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("routed escalation attempted controller delivery: %v", got)
	}
}

func TestAPendingClosedCheckNoticeBecomesItsAsk(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	const issue = "LEGION-1"
	for _, result := range []string{"result-9", "result-10"} {
		notice := record.ControllerNotice{Kind: record.ClosedCheckFailedNotice, Reason: issue +
			" closed on its checks, and check c-done then recorded a fail: result " + result +
			". Legion opens and reopens nothing for it. Route the fail as you route any defect."}
		row := datedOutboxRow(t, issue, notice, now.Add(-time.Minute))
		enqueueOutbox(t, runner.pool, runner.records, row)
		row.ID = noticeRowID(t, runner.pool)
		if err := runner.runRow(t.Context(), row); err != nil {
			t.Fatal(err)
		}
		replayRetiredNotice(t, runner, row, notice)
		var ask record.PersonAsk
		err := runner.pool.QueryRow(t.Context(), `select payload from outbox
			where issue = $1 and kind = 'person_ask' and payload->>'episode' = $2`,
			issue, "closed-check-failed:"+result).Scan(&ask)
		if err != nil || !strings.Contains(ask.Question, result) || !strings.Contains(ask.Question, "c-done") ||
			!slices.Equal(ask.Options, []string{"Fix it in a new issue", "Not a defect"}) {
			t.Errorf("converted ask = %+v, %v; want the closed check and options for %s", ask, err, result)
		}
	}
	if got := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindPersonAsk); got != 2 {
		t.Errorf("queued %d asks for two closed-check results and their replays, want two", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("closed check attempted controller delivery: %v", got)
	}
}

func TestAPendingStaleHandoverSettlesWithoutAskingForARestart(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	root := retroRunningTree()
	root.Phase, root.Status, root.DispatchStatus = phase.Done, "icebox", "icebox"
	putOutboxIssue(t, runner.pool, runner.records, root)
	notice := record.ControllerNotice{
		Kind: record.ParkedDecisionNotice, Decision: record.DecisionDesignApproved,
		Root: root.Key, Ref: "dispatch://" + root.Key + "/spec", Actor: "user:fixture", Version: 2,
		Reason: fmt.Sprintf("the approval, at Dispatch event 9, came before a change of %[1]s's status: its status changed after the approval, by event 10, "+
			"so Legion did not queue %[1]s as the person's handover; set %[1]s to todo to bring it back", root.Key),
	}
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.AddParkedDecision(ctx, tx, record.ParkedDecision{
			Issue: root.Key, Ref: notice.Ref, Decision: notice.Decision, Actor: notice.Actor, At: now.Add(-time.Minute), Seq: 9, Version: 2,
		})
	}); err != nil {
		t.Fatal(err)
	}
	id := runLegacyFaultNotice(t, runner, root.Key, notice, now)
	row := datedOutboxRow(t, root.Key, notice, now.Add(-time.Minute))
	row.ID = id
	replayRetiredNotice(t, runner, row, notice)
	kept := keptDecisions(t, runner.pool, runner.records, root.Key)
	if len(kept) != 1 || kept[0].Seq != 9 || kept[0].Version != 2 {
		t.Fatalf("kept approvals = %+v, want the original decision", kept)
	}
	if got := outboxRows(t, runner.pool); got != 0 {
		t.Fatalf("stale approval left %d outbox rows, want no ask or status change", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("stale handover attempted controller delivery: %v", got)
	}
}

func TestPendingMergeUnreadBecomesOneAskForItsStandingRead(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	issue := retroRunningTree()
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Done, "done", "done"
	putOutboxIssue(t, runner.pool, runner.records, issue)
	read := record.MergeRead{Issue: issue.Key, Generation: 1, Requester: record.RequesterPerson, Request: "Repair the build",
		Progress: record.MergeReadProgress{Stage: record.MergeReadStageLinks, State: record.MergeReadStateUnread, Resolved: issue.Repo}}
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, issue.Key, read, now.Add(-time.Hour)))
	var readID int64
	if err := runner.pool.QueryRow(t.Context(), `select id from outbox where issue = $1 and kind = 'merge_read'`, issue.Key).Scan(&readID); err != nil {
		t.Fatal(err)
	}
	notice := record.ControllerNotice{Kind: record.MergeUnreadNotice, Reason: "Legion cannot tell whether the work merged"}
	for range 2 {
		runLegacyFaultNotice(t, runner, issue.Key, notice, now)
	}
	var ask record.PersonAsk
	err := runner.pool.QueryRow(t.Context(), `select payload from outbox where issue = $1 and kind = 'person_ask'`, issue.Key).Scan(&ask)
	if err != nil || ask.Episode != fmt.Sprintf("merge-unread:%d", readID) || !strings.Contains(ask.Question, read.Request) {
		t.Fatalf("merge read ask = %+v, %v; want its standing request and read ID %d", ask, err, readID)
	}
	if got := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindPersonAsk); got != 1 {
		t.Fatalf("queued %d asks from two copies of one unread merge, want one", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("unread merge attempted controller delivery: %v", got)
	}
}

func replayRetiredNotice(t *testing.T, runner *outbox, row record.OutboxRow, notice record.ControllerNotice) {
	t.Helper()
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	payload, err := json.Marshal(struct {
		record.ControllerNotice
		Key string `json:"key"`
	}{notice, key})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RetainControllerNotice(t.Context(), runner.pool, runner.dispatchProject, row.ID, row.Issue, payload, row.CreatedAt); err != nil {
		t.Fatal(err)
	}
	handler := controllerNoticeDeadLetters{project: runner.dispatchProject, log: runner.log}
	if _, err := intake.ApplyFact(t.Context(), runner.pool, "controller-test", fmt.Sprint(time.Now().UnixNano()),
		intake.ControllerNoticeDeadLetter{Key: key}, handler); err != nil {
		t.Fatal(err)
	}
}

func TestALegacyProviderErrorsKeepTheirEvidence(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	root := record.Issue{
		Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
	}
	putOutboxIssue(t, runner.pool, runner.records, root)
	child := root
	child.Key, child.Parent, child.Title = "LEGION-2", &root.Key, "Child"
	putOutboxIssue(t, runner.pool, runner.records, child)
	for _, tc := range []struct {
		issue string
		role  claim.Role
		want  string
	}{
		{root.Key, claim.RoleImplementer, "provider-errors"},
		{child.Key, claim.RoleArchitect, "provider-errors"},
		{root.Key, claim.RoleArchitect, "provider-errors"},
	} {
		notice := record.ControllerNotice{Kind: record.ProviderErrorsNotice, Role: tc.role, Reason: "6 turns ended in the same provider error"}
		id := runLegacyFaultNotice(t, runner, tc.issue, notice, now)
		assertRetiredFault(t, runner, id, tc.want, notice)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("provider notices attempted controller delivery: %v", got)
	}
}

func TestAPendingIntakeNoticeBesideItsMinuteFaultsAddsNone(t *testing.T) {
	t.Parallel()
	checkLegacyIntakeNotice(t, 2)
}

func TestALegacyIntakeNoticeWithUncountedFailuresKeepsItsFault(t *testing.T) {
	t.Parallel()
	t.Run("no minute faults", func(t *testing.T) { checkLegacyIntakeNotice(t, 0) })
	t.Run("one minute fault", func(t *testing.T) { checkLegacyIntakeNotice(t, 1) })
}

func checkLegacyIntakeNotice(t *testing.T, minuteFaults int) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	const issue = "LEGION"
	first := record.NoticeGiveUp{ID: 1, Consumer: "dispatch", Subject: "issue.LEGION-1"}
	second := record.NoticeGiveUp{ID: 2, Consumer: "dispatch", Subject: "issue.LEGION-2"}
	notice := record.ControllerNotice{Kind: record.IntakeGaveUpNotice, Count: 2, GiveUps: []record.NoticeGiveUp{first, second}}
	row := datedOutboxRow(t, issue, notice, now.Add(-time.Minute))
	enqueueOutbox(t, runner.pool, runner.records, row)
	row.ID = noticeRowID(t, runner.pool)
	err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, giveUp := range notice.GiveUps {
			at := now.Add(-time.Duration(2-i) * time.Minute).Add(-time.Second)
			if _, err := tx.Exec(ctx, `insert into intake_failures
				(id, project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at,
				 deliveries, given_up_at, give_up_reason, notice_id)
				values ($4, $1, $2, $3, $4, $5, ''::bytea, $5, $5, 1, $5, 'undecodable', $6)`,
				issue, giveUp.Consumer, []byte(giveUp.Subject), giveUp.ID, at, row.ID); err != nil {
				return err
			}
			if i < minuteFaults {
				// A consumer with a later timestamp can insert the minute fault first.
				if i == 0 {
					later := at.Add(time.Millisecond)
					const otherID = 3
					if _, err := tx.Exec(ctx, `insert into intake_failures
						(id, project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at,
						 deliveries, given_up_at, give_up_reason)
						values ($2, $1, 'dispatch', 'issue.LEGION-3'::bytea, $2, $3, ''::bytea, $3, $3, 1, $3, 'undecodable')`,
						issue, otherID, later); err != nil {
						return err
					}
					other := record.NoticeGiveUp{ID: otherID, Consumer: "dispatch", Subject: "issue.LEGION-3"}
					if err := record.NewStore().CountIntakeGiveUpFault(ctx, tx, issue, other, later); err != nil {
						return err
					}
				}
				if err := record.NewStore().CountIntakeGiveUpFault(ctx, tx, issue, giveUp, at); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.runRow(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	wantKind, wantFaults, wantTotal := "", minuteFaults, minuteFaults
	if minuteFaults > 0 {
		wantTotal++ // the independently counted give-up from the first minute
	}
	if minuteFaults != 2 {
		wantKind = "intake-gave-up"
		wantFaults++
		wantTotal += notice.Count
	}
	assertRetiredFault(t, runner, row.ID, wantKind, notice)
	var count, named int
	if err := runner.pool.QueryRow(t.Context(), `select count(*), coalesce(sum((evidence->>'count')::int), 0)
		from operator_faults where issue = 'LEGION'`).Scan(&count, &named); err != nil || count != wantFaults || named != wantTotal {
		t.Fatalf("got %d faults counting %d give-ups (%v), want %d faults counting %d", count, named, err, wantFaults, wantTotal)
	}
	if got := alertRows(t, runner, row.ID); got != 0 {
		t.Fatalf("old intake batch still has %d queued rows", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("old intake batch attempted controller delivery: %v", got)
	}
}

func TestAPendingFaultNoticeWaitsForACommittedFault(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	const issue = "LEGION-1"
	notice := record.ControllerNotice{Kind: record.PodWaitHeldNotice, Reason: "The idle release of this deployment is off (idle_minutes: 0)."}
	row := datedOutboxRow(t, issue, notice, now.Add(-time.Minute))
	enqueueOutbox(t, runner.pool, runner.records, row)
	row.ID = noticeRowID(t, runner.pool)
	lift := refusePodWaitHeld(t, runner.pool)
	if err := runner.runRow(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	assertRetiredFault(t, runner, row.ID, "", notice)
	if got := alertRows(t, runner, row.ID); got != 1 {
		t.Fatalf("fault could not commit but legacy row count = %d, want one retry", got)
	}
	lift()
	now = now.Add(time.Hour)
	if err := runner.runRow(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	assertRetiredFault(t, runner, row.ID, "idle-release-disabled", notice)
	if got := alertRows(t, runner, row.ID); got != 0 {
		t.Fatalf("legacy notice still has %d queued rows after the fault committed", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("fault retry attempted controller delivery: %v", got)
	}
}

func TestAPendingFaultNoticeBesideItsFaultAddsNone(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	const issue = "LEGION-1"
	legacy := record.ControllerNotice{Kind: record.WorkspaceKeptNotice, Reason: "The daemon kept its disk."}
	row := datedOutboxRow(t, issue, legacy, now.Add(-time.Minute))
	enqueueOutbox(t, runner.pool, runner.records, row)
	row.ID = noticeRowID(t, runner.pool)
	evidence := legacy
	evidence.Reason += " The architect did not receive the disk notice."
	err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := runner.records.RecordOperatorFault(ctx, tx, record.OperatorFault{
			Kind: "workspace-kept", Issue: issue, Dedupe: "made-by-s3", NoticeRow: &row.ID, Evidence: evidence, OpenedAt: now,
		}, true)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.runRow(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	assertRetiredFault(t, runner, row.ID, "workspace-kept", evidence)
	if got := matchingFaultIssuePosts(t, runner, issue, evidence.Reason); got != 1 {
		t.Fatalf("linked fault has %d issue posts, want one", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("linked legacy fault attempted controller delivery: %v", got)
	}
}

func TestADeadLetteredFaultNoticeBecomesOneFault(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	var logged bytes.Buffer
	runner, _ := routedOutbox(t, &logged, func() time.Time { return now })
	const issue = "LEGION-3"
	const id int64 = 123
	key := record.OutboxPublishKey(id, now.Add(-time.Minute))
	notice := record.ControllerNotice{Kind: record.WorkspaceTakenNotice, Reason: "The pod and its disk are gone."}
	// The retained publication predates origin, class, and sender markers.
	raw, err := json.Marshal(struct {
		record.ControllerNotice
		Key string `json:"key"`
	}{notice, key})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RetainControllerNotice(ctx, runner.pool, "LEGION", id, issue, raw, now); err != nil {
		t.Fatal(err)
	}
	handler := controllerNoticeDeadLetters{project: "LEGION", log: runner.log}
	for _, candidate := range []string{record.OutboxKey(id), record.OutboxPublishKey(id, now)} {
		if _, err := intake.ApplyFact(ctx, runner.pool, "controller-test", candidate, intake.ControllerNoticeDeadLetter{Key: candidate}, handler); err != nil {
			t.Fatal(err)
		}
	}
	if warnings := loggedMessages(t, logged.String(), "could not match a controller delivery report"); len(warnings) != 2 {
		t.Fatalf("unmatched controller reports = %+v, want a diagnostic for each refused key", warnings)
	}
	assertRetiredFault(t, runner, id, "", notice)
	for _, envelopeID := range []string{"first-delivery", "separate-report"} {
		if _, err := intake.ApplyFact(ctx, runner.pool, "controller-test", envelopeID, intake.ControllerNoticeDeadLetter{Key: key}, handler); err != nil {
			t.Fatal(err)
		}
	}
	assertRetiredFault(t, runner, id, "workspace-taken", notice)
	if got := matchingFaultIssuePosts(t, runner, issue, notice.Reason); got != 1 {
		t.Fatalf("the dead-lettered fault has %d issue posts, want one", got)
	}
}

func runLegacyFaultNotice(t *testing.T, runner *outbox, issue string, notice record.ControllerNotice, now time.Time) int64 {
	t.Helper()
	row := datedOutboxRow(t, issue, notice, now.Add(-time.Minute))
	enqueueOutbox(t, runner.pool, runner.records, row)
	if err := runner.pool.QueryRow(t.Context(), `select id from outbox where issue = $1 and kind = 'controller_notice'`, issue).Scan(&row.ID); err != nil {
		t.Fatal(err)
	}
	if err := runner.runRow(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if got := alertRows(t, runner, row.ID); got != 0 {
		t.Fatalf("legacy row %d still waits after the executor ran", row.ID)
	}
	return row.ID
}

func assertRetiredFault(t *testing.T, runner *outbox, id int64, kind string, notice record.ControllerNotice) {
	t.Helper()
	var gotKind string
	var evidence record.ControllerNotice
	var n int
	err := runner.pool.QueryRow(t.Context(), `select kind, evidence, count(*) over ()
		from operator_faults where notice_row = $1`, id).Scan(&gotKind, &evidence, &n)
	if kind == "" && errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil || n != 1 || gotKind != kind || !reflect.DeepEqual(evidence, notice) {
		t.Fatalf("faults for legacy row %d: count=%d kind=%q evidence=%+v err=%v; want %q with %+v",
			id, n, gotKind, evidence, err, kind, notice)
	}
}

// alertLines are the alert lines among the JSON log entries of logged.
func alertLines(t *testing.T, logged *bytes.Buffer) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, logged.String(), alertline.Message), func(entry map[string]any) bool {
		return entry["msg"] != alertline.Message
	})
}

// The remaining wake carries its origin and class even when its row predates those fields.
func TestAControllerNoticeIsPublishedWithTheDaemonsOriginAndItsClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		golden, issue string
		notice        record.ControllerNotice
		class         string
	}{
		{"controller-wake.json", "LEGION-1", record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree has not moved"}, "wake"},
	} {
		t.Run(tc.golden, func(t *testing.T) {
			t.Parallel()
			clock := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
			enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, tc.issue, tc.notice, clock))
			var stored string
			if err := runner.pool.QueryRow(context.Background(), "select payload::text from outbox where kind = 'controller_notice'").Scan(&stored); err != nil {
				t.Fatalf("read the stored row: %v", err)
			}
			if strings.Contains(stored, "origin") || strings.Contains(stored, `"class"`) {
				t.Fatalf("the stored row carries the mark, %s; want it added at the publish alone", stored)
			}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			published := listener.publishes()
			if len(published) != 1 || published[0].Payload == nil {
				t.Fatalf("published %+v, want the notice once, with a payload", published)
			}
			text := *published[0].Payload
			var payload map[string]any
			if err := json.Unmarshal([]byte(text), &payload); err != nil {
				t.Fatalf("decode the published payload %q: %v", text, err)
			}
			if payload["origin"] != "daemon" || payload["class"] != tc.class || payload["kind"] != string(tc.notice.Kind) ||
				payload["key"] != published[0].DedupeKey {
				t.Fatalf("published the payload %s, want kind %s with origin daemon and class %s", text, tc.notice.Kind, tc.class)
			}
			if lines := alertLines(t, &logged); len(lines) != 0 {
				t.Fatalf("logged the alert lines %v for a %s, want none: only an alert is one", lines, tc.class)
			}
			testgolden.CheckText(t, daemonNoticeFixture(tc.golden), []byte(text+"\n"), *updateStateFixtures, daemonNoticeRewrite)
		})
	}
}

// alertKinds are a controller notice of each alert kind (record.ClassAlert), as its row carries it.
var alertKinds = []record.ControllerNotice{
	{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer, Reason: "the store refused the write of the implementer's claim"},
	{Kind: "session-store-fault", Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "the session store could not be asked"},
	{Kind: "worker-stalled", Role: claim.RoleArchitect, Reason: "silent 3,600 s past its bound; the stop was not confirmed"},
	{Kind: record.StallStoppedNotice, Role: claim.RoleArchitect, Reason: "the architect of LEGION-208 has a `bash` call that its stall watch cannot recover from on its own"},
	{Kind: record.CoreObligationAlertNotice, Reason: "Obligation step LEGION-208/default/2/implementer/1 episode 1 remains open at its alert point; no agent carries it",
		Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}},
}

// An alert goes to its topic, never to a controller topic or the controller's read-back.
func TestAnAlertWithAnAlertTopicReachesNoController(t *testing.T) {
	t.Parallel()
	for _, notice := range alertKinds {
		t.Run(string(notice.Kind), func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			topic := &pubsubStandin{}
			runner.alerts = alertRouteTo(t, &logged, topic)
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, time.Now()))
			id := noticeRowID(t, runner.pool)
			key := fmt.Sprintf("outbox/%d/%d", id, rowCreatedAt(t, runner.pool, id).UnixMicro())
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("published to %v, want an alert to reach no controller", got)
			}
			_, messages := topic.state()
			if len(messages) != 1 || messages[0]["summary"] == "" {
				t.Fatalf("the alert topic took %v, want the alert once", messages)
			}
			if got := messages[0]["key"]; got != "legion/LEGION/"+key {
				t.Errorf("the alert topic's message has the key %v, want legion/LEGION/%s: the row's id and created_at", got, key)
			}
			if kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, "", time.Now()); err != nil || found {
				t.Fatalf("the read-back of row %d = %s, %t, %v; want no notice recorded for the controller", id, kept.Payload, found, err)
			}
			lines := alertLines(t, &logged)
			if len(lines) != 1 {
				t.Fatalf("logged the alert lines %v, want one", lines)
			}
			want := map[string]any{"level": "WARN", "project": "LEGION", "kind": string(notice.Kind), "issue": "LEGION-208", "key": key}
			for key, value := range want {
				if lines[0][key] != value {
					t.Errorf("the alert line's %s is %v, want %v", key, lines[0][key], value)
				}
			}
			if text, _ := lines[0]["text"].(string); !strings.Contains(text, notice.Reason) {
				t.Errorf("the alert line's text is %q, want it to carry the reason %q whole", text, notice.Reason)
			}
			if notice.Role != "" && lines[0]["role"] != string(notice.Role) {
				t.Errorf("the alert line's role is %v, want %s", lines[0]["role"], notice.Role)
			}
			assertAlertRowsSettled(t, runner, id, notice)
			if failed := loggedMessages(t, logged.String(), alertline.NoRecipientMessage); len(failed) != 0 {
				t.Fatalf("logged %v, want no line that the alert reached no one: the topic took it", failed)
			}
		})
	}
}

// A rebuilt project's controller notice of an alert kind never reaches its controller, even while
// the daemon's alert route has no topic: nothing is published on any
// listener topic and nothing is recorded for the controller's read-back, so the controller's
// plugin has no notice to show. The alert reaches no person either, and that is no success and no
// silent loss: the route writes the alert line with the reason whole and a line at ERROR, and the
// row ends refused at its first run, with the outbox's own line at ERROR that it finished
// undelivered, rather than retry on its issue's board lane, where it would hold the issue's later
// writes and the controller's wakes behind it for ever.
func TestARebuiltProjectsAlertWithNoAlertTopicReachesNoOneAndSaysSo(t *testing.T) {
	t.Parallel()
	for _, notice := range alertKinds {
		t.Run(string(notice.Kind), func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			route, err := alertline.NewRoute(context.Background(), runner.log, "LEGION", "")
			if err != nil {
				t.Fatalf("NewRoute with no topic: %v", err)
			}
			runner.alerts = route
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, time.Now()))
			id := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("published to %v, want a rebuilt project's alert to reach no controller", got)
			}
			if kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, "", time.Now()); err != nil || found {
				t.Fatalf("the read-back of row %d = %s, %t, %v; want no notice recorded for the controller", id, kept.Payload, found, err)
			}
			lines := alertLines(t, &logged)
			if len(lines) != 1 || lines[0]["kind"] != string(notice.Kind) {
				t.Fatalf("logged the alert lines %v, want the alert's one", lines)
			}
			if text, _ := lines[0]["text"].(string); !strings.Contains(text, notice.Reason) {
				t.Errorf("the alert line's text is %q, want it to carry the reason %q whole", text, notice.Reason)
			}
			failed := loggedMessages(t, logged.String(), alertline.NoRecipientMessage)
			if len(failed) != 1 || failed[0]["level"] != "ERROR" || failed[0]["kind"] != string(notice.Kind) {
				t.Fatalf("logged %v, want one line at ERROR that the alert reached no one", failed)
			}
			undelivered := loggedMessages(t, logged.String(), "outbox alert finished undelivered")
			if len(undelivered) != 1 || undelivered[0]["level"] != "ERROR" || undelivered[0]["kind"] != string(notice.Kind) {
				t.Fatalf("logged %v, want one line at ERROR that the row finished undelivered, a refused finish and not a delivery", undelivered)
			}
			assertAlertRowsSettled(t, runner, id, notice)
		})
	}
}

func assertAlertRowsSettled(t *testing.T, runner *outbox, id int64, notice record.ControllerNotice) {
	t.Helper()
	want := 1
	if notice.Kind == "session-store-fault" || notice.Kind == record.CoreObligationAlertNotice {
		want = 0
	}
	if rows := outboxRows(t, runner.pool); rows != want || alertRows(t, runner, id) != 0 ||
		matchingFaultIssuePosts(t, runner, "LEGION-208", notice.Reason) != want {
		t.Fatalf("alert %s settled with %d outbox rows, want %d issue posts and no alert row", notice.Kind, rows, want)
	}
}

// The tree-stalled wake still reaches the controller with or without an alert topic.
func TestARebuiltProjectsControllerIsToldItsTreeStalledWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		issue  string
		notice record.ControllerNotice
		class  record.NoticeClass
	}{
		{"LEGION-1", record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree has not moved"}, record.ClassWake},
	} {
		for _, withTopic := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, alert topic %t", tc.notice.Kind, withTopic), func(t *testing.T) {
				t.Parallel()
				var logged bytes.Buffer
				runner, listener := routedOutbox(t, &logged, time.Now)
				if withTopic {
					runner.alerts = alertRouteTo(t, &logged, &pubsubStandin{})
				} else {
					route, err := alertline.NewRoute(context.Background(), runner.log, "LEGION", "")
					if err != nil {
						t.Fatalf("NewRoute with no topic: %v", err)
					}
					runner.alerts = route
				}
				enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, tc.issue, tc.notice, time.Now()))
				id := noticeRowID(t, runner.pool)
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run the outbox: %v", err)
				}
				published := listener.publishes()
				if len(published) != 1 || published[0].Topic != controllerRoleTopic || published[0].Payload == nil {
					t.Fatalf("published %+v, want the %s notice once on %s", published, tc.notice.Kind, controllerRoleTopic)
				}
				var payload map[string]any
				if err := json.Unmarshal([]byte(*published[0].Payload), &payload); err != nil {
					t.Fatalf("decode the published payload: %v", err)
				}
				if payload["origin"] != "daemon" || payload["class"] != string(tc.class) || payload["kind"] != string(tc.notice.Kind) {
					t.Fatalf("published the payload %v, want the %s notice marked by the daemon with class %s", payload, tc.notice.Kind, tc.class)
				}
				if _, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, published[0].DedupeKey, time.Now()); err != nil || !found {
					t.Fatalf("the read-back of row %d is found %t, %v; want the published notice recorded", id, found, err)
				}
				if lines := alertLines(t, &logged); len(lines) != 0 {
					t.Fatalf("logged the alert lines %v for a %s, want none", lines, tc.class)
				}
				if rows := outboxRows(t, runner.pool); rows != 0 {
					t.Fatalf("%d outbox rows once the controller was told, want none", rows)
				}
			})
		}
	}
}

func TestControllerNoticeReadReturnsOnlyTheDaemonsOwnProjectNotice(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
	const reason = "the tree has not moved"
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-1",
		record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: reason}, time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	published := listener.publishes()
	if len(published) != 1 {
		t.Fatalf("outbox published %d notices, want one", len(published))
	}
	for _, tc := range []struct {
		name, project string
		at            time.Time
		want          int
	}{
		{"same project", "LEGION", clock, http.StatusOK},
		{"another project", "ACME", clock, http.StatusNotFound},
		{"expired", "LEGION", clock.Add(73 * time.Hour), http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grants := credential.New(nil)
			grant, err := grants.MintController("ses_controller", 1)
			if err != nil {
				t.Fatal(err)
			}
			handler := api.NewServer("127.0.0.1", 0, api.Options{
				Pool: runner.pool, Project: strings.ToLower(tc.project), DispatchProject: tc.project,
				Grants: grants, Now: func() time.Time { return tc.at },
			}).Handler
			body, err := json.Marshal(api.ControllerNoticeRequest{GrantID: grant.ID, Key: published[0].DedupeKey})
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/legion/v1/controller/notice", bytes.NewReader(body)))
			if response.Code != tc.want {
				t.Fatalf("read notice: got %d %s, want %d", response.Code, response.Body, tc.want)
			}
			if tc.want == http.StatusOK {
				var answer api.ControllerNoticeResponse
				var notice markedNotice
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(answer.Notice, &notice); err != nil {
					t.Fatal(err)
				}
				if answer.Issue != "LEGION-1" || notice.Reason != reason {
					t.Fatalf("read notice: got issue %q and reason %q", answer.Issue, notice.Reason)
				}
				testgolden.Check(t, filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", "controller-notice.json"),
					answer, *updateStateFixtures, "go test ./internal/daemon -run ControllerNoticeReadReturnsOnly -update")
			} else {
				var failure api.Failure
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
					t.Fatal(err)
				}
				if failure.Code != "NOTICE_NOT_FOUND" {
					t.Fatalf("read notice: got refusal %q", failure.Code)
				}
			}
		})
	}
}
