package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestARetiredCloseKeepsOneAccountableReassessment(t *testing.T) {
	t.Parallel()
	t.Run("stopped architect", func(t *testing.T) {
		ctx := t.Context()
		d := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_EXACT_EDIT_OFFERS=on"}})
		key := scratchExactIssue(t, d, "LEGION", nil).Key
		ask := scratchExactOffer(t, d.base, key)
		guard := closeRecoveryBasis(t, d, key, ask)
		pool, records := isolatedOutboxPool(t), record.NewStore()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Tree: key, Project: "LEGION", Title: key, Phase: phase.Admitted,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"})
		}); err != nil {
			t.Fatal(err)
		}
		trees := outboxTreeStore(t, pool, key)
		sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
		sup.store, sup.deps.Store = trees, trees
		architect := mustClaimToken(t, key, claim.RoleArchitect)
		locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: architect, Project: "legion", Tree: key, Issue: key, Role: claim.RoleArchitect})
		if err != nil {
			t.Fatalf("launch the fixture's architect: %v", err)
		}
		const architectSession = "ses_reassess_architect"
		machine, created, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
			Token: architect, Project: "legion", Tree: key, Issue: key, Role: claim.RoleArchitect,
			Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Locator: &locator,
			Session: architectSession, SessionFile: t.TempDir() + "/architect.jsonl",
		}, "")
		if err != nil || !created {
			t.Fatalf("create the fixture's architect claim: %v", err)
		}
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: architect}); err != nil {
			t.Fatalf("start the architect's turn: %v", err)
		}
		persisted, found, err := trees.ClaimOfProject(ctx, "legion", architect)
		if err != nil || !found || persisted.State != supervise.StateWorking || persisted.Session != architectSession ||
			persisted.Locator == nil || persisted.Locator.Incarnation != locator.Incarnation || !holdsRole(machine.View()) {
			t.Fatalf("the architect must be a persisted working claim before workflow shutdown: %v", err)
		}
		controller := claim.ControllerToken("legion")
		const controllerSession = "ses_reassess_controller"
		registerProjectControllerAs(t, pool.Config().ConnString(), "LEGION", controllerSession)
		publisher := &holderPublisher{holder: func() string { return controllerSession }}
		publisher.holds(string(controller), controllerSession)
		log := &syncBuffer{}
		now := time.Now().UTC()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
		worker := closeRecoveryWorker(pool, records, d.base, d.token)
		worker.project, worker.supervisor, worker.trees, worker.notices = "legion", sup, trees, publisher
		worker.log, worker.handlers = slog.New(slog.NewJSONHandler(log, nil)), []intake.Handler{engine}
		worker.now, worker.coreNow = func() time.Time { return now }, func() time.Time { return now }
		client := closeRecoveryClient(d.base, d.token)

		const marker = "REASSESSMENT-ROUTING-CONTROL"
		positive := enqueueReassessmentFixture(t, pool, records, key, record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: marker})
		now = time.Now().UTC()
		if err := worker.runRow(ctx, record.OutboxRow{ID: positive}); err != nil {
			t.Fatal(err)
		}
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != notify.RoleTopicPrefix+string(controller) || delivered[0].holder != controllerSession ||
			!reassessmentFixturePayloadContains(t, delivered[0].payload, marker) {
			t.Fatal("the registered controller did not receive the production controller-notice positive control")
		}
		t.Logf("controller routing positive: %s received marker %s", controllerSession, marker)

		result, err := intake.ApplyFact(ctx, pool, "api", "close-reassessment-baseline", intake.CloseRoot{Issue: key, Reason: "Reassess the release as a person."}, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the architect could not queue the real root close: %+v, %v", result.Refusal, err)
		}
		suspend := closeReassessmentSuspendRow(t, pool, "legion", key, architect)
		if !recordOf(t, pool, records, key).Lingers() {
			t.Fatal("the architect's close did not enter the workflow's linger")
		}
		var closeID int64
		var original record.StatusWrite
		if err := pool.QueryRow(ctx, `select id, payload from outbox where issue=$1 and kind='dispatch_status'`, key).Scan(&closeID, &original); err != nil {
			t.Fatal(err)
		}
		now = time.Now().UTC()
		if err := worker.runRow(ctx, record.OutboxRow{ID: closeID}); err != nil {
			t.Fatal(err)
		}
		var held record.ExactCloseWait
		if err := pool.QueryRow(ctx, `select payload->'exactClose', next_at from outbox where id=$1`, closeID).Scan(&held, &now); err != nil || held.Guard != guard {
			t.Fatalf("the real close did not hold on the original exact offer: %v", err)
		}
		if err := worker.runRow(ctx, record.OutboxRow{ID: suspend}); err != nil {
			t.Fatal(err)
		}
		pending := machine.Claim()
		if pending.State != supervise.StateWorking || !pending.SuspensionHeld || pending.SuspensionHeldBy != supervise.SuspendedByDaemon ||
			len(rt.CallsOf("Suspend")) != 0 {
			t.Fatalf("linger row %d did not hold its architect's suspension during the turn: state=%s held=%t source=%s\n%s",
				suspend, pending.State, pending.SuspensionHeld, pending.SuspensionHeldBy, log.String())
		}
		if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: architect}); err != nil {
			t.Fatalf("finish the architect's turn after linger row %d: %v\n%s", suspend, err, log.String())
		}
		persisted, found, err = trees.ClaimOfProject(ctx, "legion", architect)
		if err != nil || !found || persisted.State != supervise.StateSuspended || persisted.SuspendedBy != supervise.SuspendedByDaemon ||
			!stoppedWithTree(true, machine.View()) {
			t.Fatalf("linger row %d did not stop its prior architect after its turn: state=%s source=%s, %v\n%s",
				suspend, persisted.State, persisted.SuspendedBy, err, log.String())
		}
		stops := rt.CallsOf("Suspend")
		if len(stops) != 1 || stops[0].Locator.Incarnation != locator.Incarnation || stops[0].Locator.Claim != architect {
			t.Fatalf("linger row %d did not stop the architect's process once: %+v", suspend, stops)
		}
		t.Logf("linger suspend row %d persisted the architect's daemon suspension after its turn ended", suspend)
		answerCloseRecoveryOffer(t, d, ask)
		if err := worker.runRow(ctx, record.OutboxRow{ID: closeID}); err != nil {
			t.Fatal(err)
		}
		notice := closeReassessmentNoticeRow(t, pool, key, ask)
		if err := worker.runRow(ctx, record.OutboxRow{ID: notice}); err != nil {
			t.Fatal(err)
		}
		requireCloseReassessmentState(t, client, pool, records, key, closeID, original.Reason)
		var stillQueued bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from outbox where id=$1)`, notice).Scan(&stillQueued); err != nil {
			t.Fatal(err)
		}
		if closeReassessmentSurvives(t, pool, key, ask, closeID) {
			return
		}
		_, delivered = publisher.snapshot()
		for _, delivery := range delivered {
			if reassessmentFixturePayloadContains(t, delivery.payload, ask) {
				t.Fatal("the target reached a publisher, so this fixture did not reproduce the stopped-recipient loss")
			}
		}
		if stillQueued || !closeReassessmentStoppedInLog(t, log.String(), notice) {
			t.Fatal("the exact retirement notice did not end on the baseline stopped-architect branch")
		}
		t.Fatalf("baseline stopped architect lost its pending close reassessment: issue=%s ask=%s close=%d notice=%d", key, ask, closeID, notice)
	})
}

func enqueueReassessmentFixture(t *testing.T, pool *store.Pool, records record.Store, issue string, payload record.OutboxPayload) int64 {
	t.Helper()
	row, err := record.NewOutboxRow(issue, payload, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil || id == 0 {
		t.Fatalf("enqueue the fixture delivery: %v", err)
	}
	return id
}

func closeReassessmentSuspendRow(t *testing.T, pool *store.Pool, project, key string, architect claim.Token) int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, payload from outbox where issue=$1 and kind='supervise' and payload->>'op'='suspend'`, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var body record.SuperviseRequest
		if err := rows.Scan(&id, &body); err != nil {
			t.Fatal(err)
		}
		token, err := body.ClaimOf(project, key)
		if err != nil {
			t.Fatal(err)
		}
		if token == architect {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 {
		t.Fatalf("linger produced %d per-claim suspend rows for the live architect", len(ids))
	}
	return ids[0]
}

func closeReassessmentNoticeRow(t *testing.T, pool *store.Pool, key, ask string) int64 {
	t.Helper()
	var ids []int64
	rows, err := pool.Query(t.Context(), `select id from outbox where issue=$1 and kind='notice' and payload->>'kind'='message-refused' and strpos(payload->>'reason', $2)>0`, key, ask)
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	}
	if err != nil || len(ids) != 1 {
		t.Fatalf("retirement did not produce one notice for the original ask %s: %v", ask, err)
	}
	return ids[0]
}

func requireCloseReassessmentState(t *testing.T, client *dispatch.HTTPClient, pool *store.Pool, records record.Store, key string, closeID int64, reason string) {
	t.Helper()
	shown, err := client.IssueRow(t.Context(), key)
	if err != nil || shown.Status != "in_progress" || recordOf(t, pool, records, key).Status != record.DoneStatus || len(closeRecoveryCloseEvents(t, client, key)) != 0 {
		t.Fatalf("retired close must leave Dispatch in_progress, Legion done and zero close events: Dispatch=%s, %v", shown.Status, err)
	}
	bodies, err := client.NoticeBodiesSince(t.Context(), key, time.Time{})
	count := 0
	for _, body := range bodies {
		if strings.Contains(body.Body, reason) && strings.Contains(body.Body, record.MessageMarker(closeID)) {
			count++
		}
	}
	if err != nil || reason == "" || count != 1 {
		t.Fatalf("the retired close left %d copies of its original marked reason: %v", count, err)
	}
}

func reassessmentFixturePayloadContains(t *testing.T, payload any, marker string) bool {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(encoded), marker)
}

func closeReassessmentSurvives(t *testing.T, pool *store.Pool, key, ask string, closeID int64) bool {
	t.Helper()
	ctx := t.Context()
	var delivery, supported bool
	if err := pool.QueryRow(ctx, `select exists(select 1 from outbox where issue=$1 and kind in ('notice','controller_notice')
		and (strpos(payload->>'reason',$2)>0 or payload->>'reassesses'=$3::bigint::text)), to_regclass('close_reassessments') is not null`, key, ask, closeID).
		Scan(&delivery, &supported); err != nil {
		t.Fatal(err)
	}
	if supported {
		var obligation bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from close_reassessments where issue=$1 and close_row=$2)`, key, closeID).Scan(&obligation); err != nil {
			t.Fatal(err)
		}
		return obligation
	}
	return delivery
}

const stoppedCloseReassessmentMessage = "outbox notice finished undelivered: its architect stopped with its finished tree"

func closeReassessmentStoppedInLog(t *testing.T, log string, id int64) bool {
	t.Helper()
	matched := 0
	for _, entry := range loggedLines(t, log, stoppedCloseReassessmentMessage) {
		if entry["row"] == float64(id) && entry["msg"] == stoppedCloseReassessmentMessage {
			matched++
		}
	}
	return matched == 1
}
