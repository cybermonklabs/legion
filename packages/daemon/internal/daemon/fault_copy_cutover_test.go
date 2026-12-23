package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	retiredArchitectFaultLine = "admission: the daemon cannot recover a root architect"
	retiredProviderFaultLine  = "supervise: a root architect's turns keep ending in a provider error"
	retiredMemoryFaultLine    = "workflow: the memory guard stopped a process in the controller's pod"
	retiredPodCopyLine        = "outbox: an old pod copy for the controller finished unsent"
)

func TestAPendingFaultNoticeFromAnOlderBuildIsSettledByItsKind(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-1", "LEGION-2"
	architect := mustClaimToken(t, root, claim.RoleArchitect)
	worker := mustClaimToken(t, root, claim.RoleImplementer)
	owed := record.ObligationRef{Kind: "step", Subject: "LEGION-2/default/2/checker/1", Episode: 7}
	configRefusal := record.ControllerNotice{Kind: "core-obligation-controller", Obligation: &owed,
		Reason: "the deployment no longer defines checker; no agent starts for it until the deployment's `roles` setting defines the role again, or the owner gives the step another role"}
	for _, tc := range []struct {
		name, issue string
		copy        record.ControllerNotice
		line, level string
		alreadyOwed bool
	}{
		{name: "architect-stalled/took-nothing", issue: root, copy: record.ControllerNotice{Kind: "architect-stalled", Role: claim.RoleArchitect,
			Reason: "the architect took nothing: the entry task has not been taken"}, line: retiredArchitectFaultLine, level: "ERROR"},
		{name: "architect-stalled/claim-unreachable", issue: root, copy: record.ControllerNotice{Kind: "architect-stalled", Role: claim.RoleArchitect,
			Reason: "the architect's claim cannot be reached: the root architect's claim failed"}, line: retiredArchitectFaultLine, level: "ERROR"},
		{name: "architect-stalled/slow-before-gate", issue: root, copy: record.ControllerNotice{Kind: "architect-stalled", Role: claim.RoleArchitect,
			Reason: "the root is slow before its gate: the root has been admitted for 90 minutes and has no design gate"}},
		{name: "provider-errors", issue: root, copy: record.ControllerNotice{Kind: "provider-errors", Role: claim.RoleArchitect,
			Reason: "6 turns in a row ended in a provider error"}, line: retiredProviderFaultLine, level: "ERROR"},
		{name: "memory-guard-kill", issue: "LEGION", copy: record.ControllerNotice{Kind: "memory-guard-kill", Role: claim.RoleController,
			Reason: "The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: `git` held 4 GiB."},
			line: retiredMemoryFaultLine, level: "ERROR"},
		{name: "core-obligation-controller", issue: child, copy: configRefusal},
		{name: "core-obligation-controller/already-queued", issue: child, copy: configRefusal, alreadyOwed: true},
		{name: "update-stalled", issue: root, copy: record.ControllerNotice{Kind: "update-stalled", Reason: "The update round is waiting on the kept pod pod-a.",
			Update: &record.UpdateStalled{Round: "pod:pod-a", Pod: "pod-a", Reasons: "new worker image",
				Waiting: []record.UpdateWaiting{{Claim: string(architect), Role: claim.RoleArchitect, State: "working"}}}},
			line: retiredPodCopyLine, level: "INFO"},
		{name: "pod-wait-held", issue: root, copy: record.ControllerNotice{Kind: "pod-wait-held", Role: claim.RoleImplementer,
			Reason: fmt.Sprintf("The launch of %s waits for the pod pod-a.", worker)}, line: retiredPodCopyLine, level: "INFO"},
		{name: "workspace-kept", issue: root, copy: record.ControllerNotice{Kind: "workspace-kept", Role: claim.RoleArchitect,
			Reason: "The daemon did not delete the pod of LEGION-1 (pod pod-a)."}},
		{name: "workspace-taken", issue: root, copy: record.ControllerNotice{Kind: "workspace-taken", Role: claim.RoleArchitect,
			Reason: "The daemon replaced pod pod-a of LEGION-1; its workspace may have held unpushed work."}},
		{name: "workspace-no-reader", issue: root, copy: record.ControllerNotice{Kind: "workspace-no-reader",
			Reason: "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now().UTC().Truncate(time.Microsecond)
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
			if tc.copy.Obligation != nil {
				installFaultCopyArchitect(t, runner)
			}
			at := clock.Add(-time.Minute)
			id := enqueueFaultCopy(t, runner, tc.issue, tc.copy, at, at)
			if tc.alreadyOwed {
				// The older writer queued an architect notice beside the controller copy. Keep it
				// pending while the converter checks whether the obligation episode already has one.
				enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, child,
					record.Notice{Kind: "core-obligation-config", Obligation: &owed, Reason: configRefusal.Reason}, clock.Add(time.Minute)))
			}
			var noticeWakes int
			runner.records = projectRecords{Store: runner.records, project: "LEGION", wake: func(issue string, kind record.OutboxKind) {
				if issue == child && kind == record.OutboxKindNotice {
					noticeWakes++
					if rows := outboxRowsOfKind(t, runner.pool, child, kind); rows != 1 {
						t.Errorf("the lane woke with %d committed configuration notices; want one", rows)
					}
				}
			}}
			drainFaultCopies(t, runner)
			assertNoFaultCopyToController(t, listener)
			var wantWake int
			if tc.copy.Obligation != nil && !tc.alreadyOwed {
				wantWake = 1
			}
			if noticeWakes != wantWake {
				t.Errorf("configuration notice lane woke %d times; want %d", noticeWakes, wantWake)
			}
			if old, found, err := store.PublishedControllerNotice(t.Context(), runner.pool, "LEGION", id, "", clock); err != nil || found {
				t.Errorf("controller read-back for old row %d = %s, found %t, error %v; want no retained publish", id, old.Payload, found, err)
			}
			clock = clock.Add(2 * time.Minute)
			drainFaultCopies(t, runner)
			if tc.copy.Obligation != nil {
				got := requireFaultCopyPublish(t, listener, architectTopic(t, root), "core-obligation-config on LEGION-2")
				if got.Obligation == nil || *got.Obligation != owed || got.Reason != tc.copy.Reason {
					t.Errorf("architect got obligation %v with reason %q; want %v with reason %q", got.Obligation, got.Reason, owed, tc.copy.Reason)
				}
			} else {
				if got := listener.attemptedTopics(); len(got) != 0 {
					t.Errorf("tried to publish %s to %v; want no recipient", tc.copy.Kind, got)
				}
				if tc.line == "" {
					if logged.Len() != 0 {
						t.Errorf("settling %s logged %s; want no line", tc.copy.Kind, &logged)
					}
				} else if tc.level == "ERROR" {
					assertRetiredFaultLine(t, &logged, tc.line, id, tc.copy)
				} else if lines := loggedMessages(t, logged.String(), tc.line); len(lines) != 1 || lines[0]["level"] != tc.level {
					t.Errorf("logged %v; want one %s line %q", lines, tc.level, tc.line)
				}
			}
			if left := outboxRows(t, runner.pool); left != 0 {
				t.Errorf("outbox holds %d rows after settling old row %d; want zero", left, id)
			}
		})
	}
	t.Run("tree-stalled still publishes", func(t *testing.T) {
		t.Parallel()
		clock := time.Now().UTC().Truncate(time.Microsecond)
		runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
		at := clock.Add(-time.Minute)
		id := enqueueFaultCopy(t, runner, root, record.ControllerNotice{Kind: "tree-stalled", Reason: "the tree has not moved"}, at, at)
		drainFaultCopies(t, runner)
		requireFaultCopyPublish(t, listener, controllerRoleTopic, "tree-stalled on LEGION-1")
		if _, found, err := store.PublishedControllerNotice(t.Context(), runner.pool, "LEGION", id, record.OutboxPublishKey(id, at), clock); err != nil || !found {
			t.Errorf("controller read-back for tree-stalled row %d: found %t, error %v; want its publish retained", id, found, err)
		}
	})
}

func TestADeadLetteredFaultNoticeIsSettledOnce(t *testing.T) {
	t.Parallel()
	const project, issue, id = "LEGION", "LEGION-1", 27
	clock := time.Now().UTC().Truncate(time.Microsecond)
	at := clock.Add(-time.Minute)
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	// This controller copy is the form the old provider-error producer wrote when an
	// implementer's claim was running a tester step and the role alone did not name it.
	old := record.ControllerNotice{Kind: "provider-errors", Role: claim.RoleTester,
		Claim: mustClaimToken(t, issue, claim.RoleImplementer), Reason: "6 turns in a row ended in a provider error"}
	key := retainFaultCopy(t, runner, id, issue, old, at, clock)
	activeKey := retainFaultCopy(t, runner, id+1, issue,
		record.ControllerNotice{Kind: "tree-stalled", Reason: "the tree has not moved"}, at, clock)
	applyFaultCopyDeadLetter(t, runner, "same-id-wrong-time", record.OutboxPublishKey(id, at.Add(time.Microsecond)))
	applyFaultCopyDeadLetter(t, runner, "still-active", activeKey)
	if lines := loggedMessages(t, logged.String(), "controller delivery report matched a retired notice"); len(lines) != 0 {
		t.Fatalf("unmatched and nonretired reports settled %v; want neither to settle", lines)
	}
	if lines := loggedMessages(t, logged.String(), retiredProviderFaultLine); len(lines) != 0 {
		t.Fatalf("unmatched and nonretired reports logged %v; want no fault line", lines)
	}
	// Different report event IDs can refer to the same publication. Intake's event deduplication
	// alone cannot make the fault settle once.
	applyFaultCopyDeadLetter(t, runner, "first-report", key)
	applyFaultCopyDeadLetter(t, runner, "another-report-of-the-same-publish", key)
	assertRetiredFaultLine(t, &logged, retiredProviderFaultLine, id, old)
	drainFaultCopies(t, runner)
	if left, topics := outboxRows(t, runner.pool), listener.attemptedTopics(); left != 0 || len(topics) != 0 {
		t.Errorf("dead letters left %d outbox rows and tried to publish to %v; want zero rows and no publish", left, topics)
	}
	if _, found, err := store.PublishedControllerNotice(t.Context(), runner.pool, project, id, key, clock); err != nil || !found {
		t.Errorf("read-back for original publication: found %t, error %v; want it retained within its lifetime", found, err)
	}
}

func TestAnOldIntakeBatchIsRoutedPerGiveUp(t *testing.T) {
	t.Parallel()
	const project, root, child, absent = "LEGION", "LEGION-1", "LEGION-2", "LEGION-999"
	const consumer = "legion-go-LEGION-dispatch"
	clock := time.Now().UTC().Truncate(time.Microsecond)
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	installFaultCopyArchitect(t, runner)
	gaveUpAt := clock.Add(-2 * time.Minute)
	storedAt := gaveUpAt.Add(-2 * time.Hour)
	failures := []struct {
		id, seq, event, deliveries int64
		issue                      string
	}{
		{80001, 41, 901, 21, child},
		{80002, 42, 902, 24, absent},
	}
	batch := record.ControllerNotice{Kind: "intake-gave-up", Count: 2}
	for _, failure := range failures {
		batch.GiveUps = append(batch.GiveUps, record.NoticeGiveUp{ID: failure.id, Consumer: consumer,
			Subject: "notifications.dispatch.issue.LEGION." + failure.issue + ".issue.updated"})
	}
	// The old writer stored this row on the project key and put only IDs, consumers and subjects
	// in the batch, not the source event, delivery count, or reason it had kept per give-up.
	batchID := enqueueFaultCopy(t, runner, project, batch, gaveUpAt, gaveUpAt.Add(time.Minute))
	for i, failure := range failures {
		subject := batch.GiveUps[i].Subject
		eventID := fmt.Sprintf("dispatch-%d", failure.event)
		event := fmt.Sprintf(`{"id":%d,"issue_key":%q,"project":"LEGION","seq":3,"type":"issue.updated","notify":true,
			"actor":{"kind":"user","id":"writer"},"payload":{"key":%q,"status":"in_progress","resolved_repo":"acme/widgets"}}`, failure.event, failure.issue, failure.issue)
		payload, err := json.Marshal(map[string]any{
			"event_id": eventID, "source": "dispatch", "source_event_id": strconv.FormatInt(failure.event, 10),
			"topic": subject, "dedupe_key": eventID, "issued_at": storedAt.UnixMilli(),
			"payload_summary": failure.issue + " issue updated", "payload": event, "trace_id": eventID,
		})
		if err != nil {
			t.Fatal(err)
		}
		// Seed what GiveUpIntakeMessage and the old batch writer left together. The error text
		// mentions a recorded issue in both rows; it is not evidence of ownership.
		if _, err := runner.pool.Exec(t.Context(), `insert into intake_failures (id, project, consumer, subject, stream_seq,
			stored_at, payload, event_source, event_id, first_failed_at, updated_at, deliveries, ended_delivery,
			last_error, given_up_at, give_up_reason, notice_id)
			values ($1, $2, $3, $4, $5, $6, $7, 'dispatch', $8, $6, $9, $10, $10,
			'reading the LEGION-2 gate failed', $9, 'bound', $11)`,
			failure.id, project, consumer, []byte(subject), failure.seq, storedAt, payload, eventID, gaveUpAt, failure.deliveries, batchID); err != nil {
			t.Fatalf("seed give-up %d: %v", failure.id, err)
		}
	}
	// An old publish can have been retained before its runner died without finishing the row.
	oldKey := retainFaultCopy(t, runner, batchID, project, batch, gaveUpAt, clock)
	drainFaultCopies(t, runner)
	clock = clock.Add(time.Minute)
	drainFaultCopies(t, runner)
	assertNoFaultCopyToController(t, listener)
	got := requireFaultCopyPublish(t, listener, architectTopic(t, root), "event-given-up on LEGION-2")
	if got.Role != claim.RoleArchitect || got.Claim != "" || got.Count != 0 || len(got.GiveUps) != 0 {
		t.Errorf("published %+v; want one issue-wide architect notice, not a claim or batch notice", got)
	}
	for _, part := range []string{consumer, batch.GiveUps[0].Subject, "80001", "41", "dispatch-901", "21", "bound", "legion intake"} {
		if !strings.Contains(got.Reason, part) {
			t.Errorf("owned give-up reason %q is missing %q from its record", got.Reason, part)
		}
	}
	if strings.Contains(got.Reason, "dispatch-902") || strings.Contains(got.Reason, "80002") {
		t.Errorf("owned give-up notice also names the unowned record: %q", got.Reason)
	}
	published := listener.publishes()[0]
	if id, at, ok := record.ParseOutboxKey(published.DedupeKey); !ok || at.IsZero() || id == batchID {
		t.Errorf("replacement key = %q; want the replacement's own time-bearing outbox key, not %q", published.DedupeKey, oldKey)
	}
	applyFaultCopyDeadLetter(t, runner, "late-intake-batch-report", oldKey)
	clock = clock.Add(time.Minute)
	drainFaultCopies(t, runner)
	if topics := listener.attemptedTopics(); !slices.Equal(topics, []string{architectTopic(t, root)}) {
		t.Errorf("publish attempts after the pending batch and its report = %v; want exactly one to the owning architect", topics)
	}
	if left := outboxRows(t, runner.pool); left != 0 {
		t.Errorf("outbox holds %d rows after the batch and its report; want zero", left)
	}
	var count int
	if err := runner.pool.QueryRow(t.Context(), `select count(*) from intake_failures where project = $1`, project).Scan(&count); err != nil || count != 2 {
		t.Fatalf("intake failure count = %d, error %v; want the two original records only", count, err)
	}
	for i, failure := range failures {
		var id int64
		if err := runner.pool.QueryRow(t.Context(), `select id from intake_failures where project = $1 and consumer = $2
			and stream_seq = $3 and stored_at = $4 and subject = $5 and event_id = $6
			and given_up_at = $7 and give_up_reason = 'bound' and closed_at is null`,
			project, consumer, failure.seq, storedAt, []byte(batch.GiveUps[i].Subject), fmt.Sprintf("dispatch-%d", failure.event), gaveUpAt).Scan(&id); err != nil || id != failure.id {
			t.Errorf("give-up with consumer %s, sequence %d, and stored time %s = %d, error %v; want unchanged open give-up %d", consumer, failure.seq, storedAt, id, err, failure.id)
		}
	}
}

func TestAnOldGitHubControllerBatchDoesNotGuessItsRecipients(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-2"
	const (
		consumer = "legion-go-LEGION-github"
		subject  = "notifications.github.acme.widgets.pr.41"
		eventID  = "old-github-pull-request"
		recordID = 80003
	)
	clock := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
	installFaultCopyArchitect(t, runner)
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, record.PullRequest{
			Repo: "acme/widgets", Number: 41, Issue: issue, Generation: 1,
			Branch: "legion/LEGION-2", HeadSHA: "a", State: record.PullRequestOpen,
		})
	}); err != nil {
		t.Fatalf("seed a local pull request association: %v", err)
	}
	at := clock.Add(-time.Minute)
	batch := record.ControllerNotice{Kind: "intake-gave-up", Count: 1, GiveUps: []record.NoticeGiveUp{
		{ID: recordID, Consumer: consumer, Subject: subject},
	}}
	batchID := enqueueFaultCopy(t, runner, project, batch, at, at)
	raw := `{"kind":"pr","action":"opened","repo":"acme/widgets","number":"41","head_repo":"acme/widgets","head_ref":"legion/LEGION-2","head_sha":"a","base_ref":"main"}`
	payload, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": "github", "source_event_id": "old-delivery-41",
		"topic": subject, "dedupe_key": "github.old-delivery-41", "issued_at": at.UnixMilli(),
		"payload_summary": "opened a pull request", "payload": raw, "trace_id": eventID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.pool.Exec(t.Context(), `insert into intake_failures
		(id, project, consumer, subject, stream_seq, stored_at, payload, event_source, event_id,
		 first_failed_at, updated_at, deliveries, ended_delivery, last_error, given_up_at, give_up_reason, notice_id)
		values ($1, $2, $3, $4, 41, $5, $6, 'github', $7, $5, $5, 21, 21, 'old failure', $5, 'bound', $8)`,
		recordID, project, consumer, []byte(subject), at, payload, eventID, batchID); err != nil {
		t.Fatalf("seed the historical GitHub failure: %v", err)
	}
	oldKey := retainFaultCopy(t, runner, batchID, project, batch, at, clock)
	drainFaultCopies(t, runner)
	applyFaultCopyDeadLetter(t, runner, "late-github-batch-report", oldKey)
	clock = clock.Add(time.Minute)
	drainFaultCopies(t, runner)
	assertNoFaultCopyToController(t, listener)
	if topics := listener.attemptedTopics(); len(topics) != 0 {
		t.Errorf("historical GitHub batch and late report attempted %v; want no publication without authoritative ownership", topics)
	}
	if left := outboxRows(t, runner.pool); left != 0 {
		t.Errorf("outbox holds %d rows after settling the historical batch; want zero", left)
	}
	var stillGivenUp bool
	if err := runner.pool.QueryRow(t.Context(), `select given_up_at is not null and closed_at is null
		from intake_failures where id = $1`, recordID).Scan(&stillGivenUp); err != nil || !stillGivenUp {
		t.Errorf("historical give-up remains available for replay: %t, error %v; want true", stillGivenUp, err)
	}
}

func TestAGivenUpEventIsPublishedToTheExactClaim(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-2"
	const token = claim.Token("legion-legion-legion-2-grader-2")
	now := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	installFaultCopyArchitect(t, runner)
	for _, recipient := range []struct {
		claim   claim.Token
		session string
	}{
		{"legion-legion-legion-2-grader", "ses_grader_1"},
		{token, "ses_grader_2"},
	} {
		if _, _, err := createPinnedForTest(t, runner.supervisor, t.Context(), supervise.Claim{
			Token: recipient.claim, Project: "legion", Tree: "LEGION-1", Issue: issue,
			Role: claim.Role("grader"), Session: recipient.session, State: supervise.StateWorking,
		}, ""); err != nil {
			t.Fatalf("record grader claim %s: %v", recipient.claim, err)
		}
	}
	listener.answer("ses_grader_2", "live")
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue, record.Notice{
		Kind: record.EventGivenUpNotice, Role: claim.Role("grader"), Claim: token,
		Reason: "Legion could not process event wake-27. Read record 27 with legion intake.",
	}, now))
	drainFaultCopies(t, runner)
	got := requireFaultCopyPublish(t, listener, "notifications.role."+string(token), "event-given-up on "+issue)
	if got.Claim != token || got.Role != claim.Role("grader") {
		t.Fatalf("published failure names %s/%s; want the second grader claim %s", got.Claim, got.Role, token)
	}
}

// Seed the old wire format in the migrated store; do not ask this build's producers to write a retired kind.
func enqueueFaultCopy(t *testing.T, runner *outbox, issue string, copy record.ControllerNotice, createdAt, nextAt time.Time) int64 {
	t.Helper()
	payload, err := json.Marshal(copy)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = runner.records.EnqueueID(ctx, tx, record.OutboxRow{
			Kind: record.OutboxKindControllerNotice, Issue: issue, Payload: payload, CreatedAt: createdAt, NextAt: nextAt,
		})
		return err
	}); err != nil {
		t.Fatalf("seed old %s controller row: %v", copy.Kind, err)
	}
	return id
}

func retainFaultCopy(t *testing.T, runner *outbox, id int64, issue string, copy record.ControllerNotice, createdAt, publishedAt time.Time) string {
	t.Helper()
	key := record.OutboxPublishKey(id, createdAt)
	payload, err := json.Marshal(markedNotice{Notice: record.Notice(copy), Origin: "daemon", Class: "wake", Key: key})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RetainControllerNotice(t.Context(), runner.pool, runner.dispatchProject, id, issue, payload, publishedAt); err != nil {
		t.Fatalf("retain old %s publication: %v", copy.Kind, err)
	}
	return key
}

func applyFaultCopyDeadLetter(t *testing.T, runner *outbox, event, key string) {
	t.Helper()
	handler := controllerNoticeDeadLetters{project: runner.dispatchProject, log: runner.log, records: runner.records}
	if _, err := intake.ApplyFact(t.Context(), runner.pool, "envoy-controller-report", event, intake.ControllerNoticeDeadLetter{Key: key}, handler); err != nil {
		t.Fatalf("apply report %s for %s: %v", event, key, err)
	}
}

func installFaultCopyArchitect(t *testing.T, runner *outbox) {
	t.Helper()
	root := noticeTree(t, runner.pool, runner.records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, root.Key, supervise.StateWorking, "ses_arch")
	runner.supervisor = sup
}

func drainFaultCopies(t *testing.T, runner *outbox) {
	t.Helper()
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("drain the outbox: %v", err)
	}
}

func assertNoFaultCopyToController(t *testing.T, listener *controllerRoleListener) {
	t.Helper()
	if topics := listener.attemptedTopics(); slices.Contains(topics, controllerRoleTopic) {
		t.Errorf("tried to publish a retired fault to the controller: %v; want no controller publish", topics)
	}
}

func requireFaultCopyPublish(t *testing.T, listener *controllerRoleListener, topic, summary string) record.Notice {
	t.Helper()
	published := listener.publishes()
	if len(published) != 1 || published[0].Topic != topic || published[0].Message != summary || published[0].Payload == nil {
		t.Fatalf("published %+v; want only %q on %s with a payload", published, summary, topic)
	}
	var notice record.Notice
	if err := json.Unmarshal([]byte(*published[0].Payload), &notice); err != nil {
		t.Fatalf("decode %q payload: %v", summary, err)
	}
	kind, _, _ := strings.Cut(summary, " on ")
	if string(notice.Kind) != kind {
		t.Errorf("payload kind = %q; want %q", notice.Kind, kind)
	}
	return notice
}

func assertRetiredFaultLine(t *testing.T, logged *bytes.Buffer, message string, id int64, notice record.ControllerNotice) {
	t.Helper()
	lines := loggedMessages(t, logged.String(), message)
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["retired_row"] != float64(id) || lines[0]["reason"] != notice.Reason {
		t.Errorf("logged %v; want one ERROR %q for retired row %d, reason %q", lines, message, id, notice.Reason)
		return
	}
	if notice.Claim != "" && lines[0]["claim"] != string(notice.Claim) {
		t.Errorf("log claim = %v; want the old notice's claim %s", lines[0]["claim"], notice.Claim)
	}
}

type replacedFaultCopyLease struct {
	record.Store
	reached chan struct{}
	resume  chan struct{}
}

func (s replacedFaultCopyLease) pauseAtFence(ctx context.Context) error {
	close(s.reached)
	select {
	case <-s.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s replacedFaultCopyLease) OutboxLeased(ctx context.Context, tx pgx.Tx, id int64, token string) (bool, error) {
	leased, err := s.Store.OutboxLeased(ctx, tx, id, token)
	if leased && err == nil {
		err = s.pauseAtFence(ctx)
	}
	return leased, err
}

func (s replacedFaultCopyLease) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, token string) error {
	if err := s.pauseAtFence(ctx); err != nil {
		return err
	}
	return s.Store.FinishLeasedOutbox(ctx, tx, id, token)
}

func TestARetiredFaultCopyCannotActAfterLosingItsLease(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	runner, _ := routedOutbox(t, &logged, time.Now)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	now := runner.now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	notice := record.ControllerNotice{Kind: record.ProviderErrorsNotice, Role: claim.RoleArchitect, Reason: "6 turns in a row ended in a provider error"}
	const issue = "LEGION-1"
	id := enqueueFaultCopy(t, runner, issue, notice, now, now)
	token := leaseOutboxRow(t, runner.pool, id)
	fence := replacedFaultCopyLease{Store: runner.records, reached: make(chan struct{}), resume: make(chan struct{})}
	runner.records = fence
	settled := make(chan bool, 1)
	go func() {
		handled, _ := runner.convertQueuedControllerNotice(ctx, record.OutboxRow{
			ID: id, Issue: issue, CreatedAt: now, LeaseToken: token,
		}, notice)
		settled <- handled
	}()
	select {
	case <-fence.reached:
	case <-ctx.Done():
		t.Fatal("the converter never reached its lease check")
	}
	result, err := runner.pool.Exec(ctx, "update outbox set lease_token = 'replacement' where id = $1", id)
	close(fence.resume)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("replace the lease on row %d = %v, %v; want one row", id, result, err)
	}
	select {
	case handled := <-settled:
		if !handled {
			t.Fatal("the retired kind was not recognized")
		}
	case <-ctx.Done():
		t.Fatal("the converter did not stop after lease replacement")
	}
	if logged.Len() != 0 {
		t.Fatalf("the retired copy acted after the replacement took its lease:\n%s", logged.String())
	}
	var publication bool
	key := "LEGION/" + record.OutboxPublishKey(id, now)
	if err := runner.pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = 'retired-controller-notice' and event_id = $1)`, key).
		Scan(&publication); err != nil || publication {
		t.Fatalf("the stale lease settled row %d = %t, %v; want no settlement receipt", id, publication, err)
	}
}
