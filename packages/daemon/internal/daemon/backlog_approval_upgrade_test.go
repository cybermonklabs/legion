package daemon

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnOlderBuildsApprovalTodoIsRetiredAtUpgrade(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 3)
	ctx := t.Context()
	r.cfg.PostgresDSN = testdb.Database(t, "approval_upgrade")
	raw, err := pgxpool.New(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	r.pool = testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(r.pool.Close)
	prepareApprovalUpgradeDatabase(t, r)

	person := scratchActor{Kind: "user", ID: "smoke"}
	labelled := map[string]any{"labels": []string{"legion"}}
	approved := r.create(asSession, "Beacon calibration", labelled)
	approved = r.setStatus(approved.Key, "backlog")
	review := r.approve(approved.PrimaryArtifactID)
	approvalEvent := r.newestEvent(approved.Key, "artifact.approved", func(e scratchEvent) bool { return e.version() == review.Version })
	if approvalEvent.Actor != person || approvalEvent.Seq <= approved.LastSeq || review.CarriesVersion != nil || review.CreatedAt.IsZero() {
		t.Fatalf("approval on %s = %+v, review %+v; want the person's own approval after the park", approved.Key, approvalEvent, review)
	}

	triage := r.create(asPerson, "Harbor dredging", nil)
	triage = r.addLabel(triage.Key, asPerson, "legion")
	labelEvent := r.newestEvent(triage.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == triage.LastSeq })
	if triage.Status != "triage" || triage.Parent != nil || labelEvent.Actor != person {
		t.Fatalf("label on %s at %s = %+v; want the person's label on a root still in triage", triage.Key, triage.Status, labelEvent)
	}

	if approved.Parent != nil || approved.Status != "backlog" || !slices.Contains(approved.Labels, "legion") {
		t.Fatalf("fixture %s = %+v; want a labelled backlog root", approved.Key, approved)
	}
	approvalMark := record.EventMark{Seq: approvalEvent.Seq, At: review.CreatedAt}

	var approvalRow, triageRow int64
	records := record.NewStore()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{
			Key: approved.Key, Tree: approved.Key, Project: r.cfg.Project, Title: approved.Key, Generation: 1,
			Status: "backlog", DispatchStatus: "backlog", Rank: "U", HandedOver: true, LastDispatchSeq: approved.LastSeq,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		}, phase.Done); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: approved.Key, Step: record.DesignStepSpec,
			ArtifactID: approved.PrimaryArtifactID, LatestVersion: review.Version, ApprovedVersion: &review.Version,
			ApprovedMark: approvalMark, EverOpened: true}); err != nil {
			return err
		}
		for _, event := range []scratchEvent{approvalEvent, labelEvent} {
			if _, err := records.MarkProcessed(ctx, tx, "dispatch", event.factID()); err != nil {
				return err
			}
		}
		const insert = `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('dispatch_status', $1, $2::jsonb, 0, now(), '') returning id`
		if err := tx.QueryRow(ctx, insert, approved.Key, `{"kind":"person-handover","status":"todo","observedStatus":"backlog"}`).Scan(&approvalRow); err != nil {
			return err
		}
		return tx.QueryRow(ctx, insert, triage.Key, `{"kind":"person-handover","status":"todo","observedStatus":"triage"}`).Scan(&triageRow)
	}); err != nil {
		t.Fatalf("seed the parked issues and pending status writes: %v", err)
	}

	var ranTriageRow atomic.Bool
	r.tune = func(o *overrides) {
		o.beforeOutboxStatusWrite = func(row record.OutboxRow) {
			if row.ID == triageRow {
				ranTriageRow.Store(true)
			}
		}
	}
	r.boot()
	testwait.Eventually(t, "both historical status rows to settle", func() bool {
		var pending bool
		if err := r.pool.QueryRow(ctx, `select exists (select 1 from outbox where id in ($1, $2))`, approvalRow, triageRow).Scan(&pending); err != nil {
			t.Fatalf("read the two historical status rows: %v", err)
		}
		return !pending
	})
	isTodo := func(e scratchEvent) bool { return e.Type == "issue.updated" && e.status() == "todo" }
	triageTodos := slices.DeleteFunc(r.issueEvents(triage.Key), func(e scratchEvent) bool { return !isTodo(e) })
	daemonActor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(triage.Key)}
	if !ranTriageRow.Load() || len(triageTodos) != 1 || triageTodos[0].Actor != daemonActor || triageTodos[0].Seq <= labelEvent.Seq {
		t.Fatalf("triage row %d reached the executor: %t; Dispatch todo events: %+v; want one todo by %s after the person's label",
			triageRow, ranTriageRow.Load(), triageTodos, daemonActor.ID)
	}
	for _, event := range r.issueEvents(approved.Key) {
		if isTodo(event) {
			t.Fatalf("Dispatch recorded a todo for approved backlog root %s during upgrade (actor %+v, sequence %d); want no todo before the person's write",
				approved.Key, event.Actor, event.Seq)
		}
	}
	if got := r.issue(approved.Key).Status; got != "backlog" {
		t.Fatalf("Dispatch shows %s at %s after upgrade; want backlog", approved.Key, got)
	}
	gate := r.gates(approved.Key)[record.DesignStepSpec]
	if gate.ArtifactID != approved.PrimaryArtifactID || gate.ApprovedVersion == nil || *gate.ApprovedVersion != review.Version ||
		gate.ApprovedMark.Seq != approvalMark.Seq || !gate.ApprovedMark.At.Equal(approvalMark.At) || !record.GateOpen(gate) {
		t.Fatalf("the upgraded gate of %s = %+v; want the same open gate with approval of version %d", approved.Key, gate, review.Version)
	}

	latest := r.revise(approved.PrimaryArtifactID, "behind a flag", "only for opted-in accounts")
	if latest <= review.Version {
		t.Fatalf("revising the approved spec returned version %d, want a version after %d", latest, review.Version)
	}
	testwait.Eventually(t, "the gate to settle the revised spec without a new approval", func() bool {
		gate := r.gates(approved.Key)[record.DesignStepSpec]
		return gate.LatestVersion == latest && !record.GateOpen(gate) && !record.ToldStanding(gate)
	})

	firstTask := func(root scratchIssue) (storedTask, string) {
		t.Helper()
		r.handovers.hold(root.Key, 2)
		r.admit(root.Key)
		if moved := r.newestEvent(root.Key, "issue.updated", isTodo); moved.Actor != person {
			t.Fatalf("todo for %s = %+v; want the person's own write", root.Key, moved)
		}
		held := r.heldStartTask(root.Key)
		var text string
		if err := r.pool.QueryRow(ctx, `select task from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
			string(r.architectToken(root.Key)), held.ID).Scan(&text); err != nil {
			t.Fatalf("read the first architect task of %s: %v", root.Key, err)
		}
		return held, text
	}
	held, text := firstTask(approved)
	wantApproval := record.KeptApproval{Step: record.DesignStepSpec, Artifact: approved.PrimaryArtifactID, Approved: review.Version, Latest: latest}
	wantReview := fmt.Sprintf("A person approved version %d of the primary document, and the primary document is now at version %d.", review.Version, latest)
	if held.Kept.KeptApproval != wantApproval || !strings.Contains(text, wantReview) {
		t.Errorf("first architect task of %s keeps %+v and says %q; want approval %+v named in the task", approved.Key, held.Kept.KeptApproval, text, wantApproval)
	}
}

func TestTheSenderSettlesLateParkedAnswerRowsWithoutDelivery(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			ctx := t.Context()
			const root = "LEGION-208"
			client := &outboxDispatch{issue: dispatch.Issue{Key: root, Status: status, Labels: []string{"legion"}, HandedOver: true}}
			runner.dispatch = client
			lateStatus := mustOutboxRow(t, root, record.PersonHandoverStatusWrite("todo", status), time.Now())
			enqueueOutbox(t, runner.pool, runner.records, lateStatus)
			const copiedWords = "The decision is already recorded in Dispatch."
			lateDecision := func(key string) record.OutboxRow {
				row := record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: key, NextAt: time.Now(),
					Payload: fmt.Appendf(nil, `{"kind":"parked-decision","root":%q,"decision":"ask-answered","actor":"user:alice","ref":"dispatch://%s/ask/example","reason":%q}`, key, key, copiedWords)}
				if _, err := record.DecodeOutboxPayload(row); err == nil || !strings.Contains(err.Error(), `unknown field "root"`) {
					t.Fatalf("strictly decode the old %s notice: %v; want rejection of the retired root field", key, err)
				}
				return row
			}
			enqueueOutbox(t, runner.pool, runner.records, lateDecision(root))
			const escalationWords = "The parent must decide which test owns the lock."
			const stallWords = "The architect cannot recover its current step."
			for kind, reason := range map[string]string{"architect-escalation": escalationWords, "stall-stopped": stallWords} {
				enqueueOutbox(t, runner.pool, runner.records, record.OutboxRow{
					Kind: record.OutboxKindControllerNotice, Issue: root, NextAt: time.Now(),
					Payload: fmt.Appendf(nil, `{"kind":%q,"role":"architect","reason":%q}`, kind, reason),
				})
			}
			const peerRoot = "CIVIC-208"
			putOutboxIssue(t, runner.pool, runner.records, record.Issue{Key: peerRoot, Tree: peerRoot, Project: "CIVIC",
				Title: "Another project's parked root", Phase: phase.Done, Status: "backlog", Generation: 1, Rank: "A",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			registerProjectControllerAs(t, runner.pool.Config().ConnString(), "civic", "ses_civic_controller")
			enqueueOutbox(t, runner.pool, runner.records, lateDecision(peerRoot))
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, peerRoot, record.PersonHandoverStatusWrite("todo", "backlog"), time.Now()))
			type queuedRows struct {
				count int
				json  string
			}
			peerRows := func() queuedRows {
				t.Helper()
				var rows queuedRows
				if err := runner.pool.QueryRow(ctx, `select count(*), coalesce(jsonb_agg(to_jsonb(outbox) order by id)::text, '[]')
					from outbox where project = 'CIVIC' and issue = $1`, peerRoot).Scan(&rows.count, &rows.json); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			before := peerRows()
			if before.count != 2 {
				t.Fatalf("seeded %d peer rows (%s), want two", before.count, before.json)
			}
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, root,
				record.RoleMessage{Role: legionController, Body: "Please review LEGION's priorities."}, time.Now()))
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			var want []string
			if status == "triage" {
				want = []string{"todo"}
			}
			if !slices.Equal(client.statuses, want) {
				t.Errorf("Dispatch received status writes %v; want %v", client.statuses, want)
			}
			untouched := peerRows()
			if untouched != before {
				t.Errorf("LEGION changed CIVIC's queued rows: %s; want %s", untouched.json, before.json)
			}
			listener.answer("ses_civic_controller", notify.StateLive)
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, peerRoot,
				record.RoleMessage{Role: "legion-civic-controller", Body: "Please review CIVIC's priorities."}, time.Now()))
			peerClient := &outboxDispatch{issue: dispatch.Issue{Key: peerRoot, Status: "backlog", Labels: []string{"legion"}, HandedOver: true}}
			peer := &outbox{log: runner.log, pool: runner.pool, records: runner.records, notices: runner.notices,
				dispatch: peerClient, dispatchProject: "CIVIC", project: "civic", now: runner.now,
				owedDelivered: runner.owedDelivered, corePoint: runner.corePoint, coreNow: runner.coreNow}
			if err := peer.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			after := peerRows()
			if len(peerClient.statuses) != 0 || after.count != 0 {
				t.Errorf("CIVIC sent status writes %v and left %s, want no writes and no rows", peerClient.statuses, after.json)
			}
			if strings.Contains(logged.String(), copiedWords) {
				t.Error("a sender logged the retired controller copy of the Dispatch answer")
			}
			var warnings []string
			for _, line := range loggedMessages(t, logged.String(), retiredNoticeDropped) {
				if line["level"] != "WARN" {
					t.Errorf("retired notice log has level %v; want WARN", line["level"])
				}
				warnings = append(warnings, fmt.Sprintf("%s: %s", line["kind"], line["reason"]))
			}
			slices.Sort(warnings)
			if want := []string{"architect-escalation: " + escalationWords, "stall-stopped: " + stallWords}; !slices.Equal(warnings, want) {
				t.Errorf("retired notice warnings are %q; want %q and no parked-answer warning", warnings, want)
			}
			attempts := listener.attemptedTopics()
			if want := []string{controllerRoleTopic, "notifications.role.legion-civic-controller"}; !slices.Equal(attempts, want) {
				t.Errorf("sender attempted %v; want one addressed message per project, %v", attempts, want)
			}
			published := listener.publishes()
			if len(published) != 2 || published[0].Message != "Please review LEGION's priorities." || published[1].Message != "Please review CIVIC's priorities." {
				t.Errorf("listener received %+v; want only the two addressed messages", published)
			}
			for _, kind := range []record.OutboxKind{record.OutboxKindDispatchStatus, record.OutboxKindControllerNotice} {
				if n := outboxRowsOfKindAnywhere(t, runner.pool, kind); n != 0 {
					t.Errorf("%s has %d rows left; want the late copy settled", kind, n)
				}
			}
			t.Logf("Dispatch writes: LEGION=%v CIVIC=%v; CIVIC rows: seeded=%d after LEGION=%d after CIVIC=%d; controller attempts: %v; retirement warnings: %v",
				client.statuses, peerClient.statuses, before.count, untouched.count, after.count, attempts, warnings)
		})
	}
}

func prepareApprovalUpgradeDatabase(t *testing.T, r *personHandoverRig) {
	t.Helper()
	st, err := testpg.OpenStore(t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the database for the old schema: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("prepare the shared schema before the project boots: %v", err)
	}
}
