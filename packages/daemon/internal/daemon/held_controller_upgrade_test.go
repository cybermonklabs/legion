package daemon

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const lastV34Migration = 20261223125516

func TestAnUpgradeSettlesOnlyEachProjectsHeldControllerCopies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	dsn := testdb.Database(t, "legion_held_upgrade")
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool { return m.Version > lastV34Migration }))
	pool := st.Pool()
	seed := func(kind, issue, payload string, due time.Time) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at)
			values ($1, $2, $3::jsonb, 0, $4, '', $5) returning id`, kind, issue, payload, due, now.Add(-time.Minute)).Scan(&id); err != nil {
			t.Fatalf("seed the %s row of %s: %v", kind, issue, err)
		}
		return id
	}
	const escalation = "Decide whether the runner may use the artifact store"
	const heldPayload = `{"kind":"held","phase":"testing","summary":"task default, step 2","reason":"escalated","escalation":"` + escalation + `"}`
	alpha := seed("controller_notice", "LEGION-2", heldPayload, now)
	beta := seed("controller_notice", "BETA-2", heldPayload, now)
	later := now.Add(time.Minute)
	retrying := seed("controller_notice", "LEGION-3", heldPayload, later)
	leased := seed("controller_notice", "LEGION-4", heldPayload, now)
	if _, err := pool.Exec(ctx, `update outbox set attempts = 1, last_error = 'connection reset',
		first_publish = '{"message":"held on LEGION-3","payload":"{\"kind\":\"held\"}","dedupe_key":"held-retry"}'
		where id = $1`, retrying); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update outbox set lease_token = 'previous-daemon', lease_until = $2 where id = $1`, leased, later); err != nil {
		t.Fatal(err)
	}
	architect := seed("notice", "LEGION-2", heldPayload, later)
	const addressedText = "I sent the migration report for your review."
	addressed := seed("role_message", "LEGION-5",
		`{"role":"legion-legion-controller","body":"`+addressedText+`"}`, later)
	const betaText = "This message is for the second project."
	betaAddressed := seed("role_message", "BETA-5",
		`{"role":"legion-beta-controller","body":"`+betaText+`"}`, now)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	readRows := func() []int64 {
		t.Helper()
		var ids []int64
		if err := pool.QueryRow(ctx, `select coalesce(array_agg(id order by id), '{}') from outbox where `+notStateRows).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	beforeDrain := []int64{alpha, beta, retrying, leased, architect, addressed, betaAddressed}
	if got, want := readRows(), beforeDrain; !slices.Equal(got, want) {
		t.Fatalf("rows after upgrading the shared store = %v, want %v before either project drains", got, want)
	}
	late := seed("controller_notice", "LEGION-6", heldPayload, later)
	const legacyFieldPayload = `{"kind":"held","root":"LEGION-2","reason":"escalated"}`
	legacy := seed("controller_notice", "LEGION-7", legacyFieldPayload, later)
	if _, err := record.DecodeOutboxPayload(record.OutboxRow{
		ID: legacy, Kind: record.OutboxKindControllerNotice, Issue: "LEGION-7", Payload: json.RawMessage(legacyFieldPayload),
	}); err == nil {
		t.Fatal("strict decoding accepts the fixture's retired root field; the pre-decode control would test nothing")
	}
	whileReleased := append(slices.Clone(beforeDrain), late, legacy)

	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-2", supervise.StateWorking, "ses_arch")
	clock := func() time.Time { return now }
	runner := &outbox{
		log: quietLogger(), pool: pool, records: records, notices: notify.New(server.URL, ""), supervisor: sup,
		project: "legion", dispatchProject: "LEGION", now: clock, coreNow: clock,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, release: releasedMark(t),
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readRows(); !slices.Equal(got, whileReleased) {
		t.Errorf("rows while LEGION's release is active = %v, want %v", got, whileReleased)
	}
	var tried string
	if err := pool.QueryRow(ctx, "select last_error from outbox where id = $1", alpha).Scan(&tried); err != nil || tried == "" {
		t.Errorf("expected LEGION's held copy to reach the release gate: last_error %q, read error %v", tried, err)
	}

	runner.release = nil
	now = now.Add(45 * time.Second)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := readRows(), []int64{beta, retrying, leased, architect, addressed, betaAddressed, late, legacy}; !slices.Equal(got, want) {
		t.Errorf("rows after LEGION drains with its controller vacant = %v, want %v", got, want)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Errorf("LEGION attempted to publish %v while retiring the held copy, want no attempts", got)
	}

	now = later
	listener.answer("ses_controller", notify.StateLive)
	registerProjectControllerAs(t, dsn, "legion", "ses_controller")
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	published := listener.publishes()
	var addressedDelivered, architectDelivered bool
	for _, p := range published {
		switch p.Topic {
		case "notifications.role.legion-legion-controller":
			addressedDelivered = p.Message == addressedText
		case "notifications.role.legion-legion-legion-2-architect":
			var payload struct{ Escalation string }
			if p.Payload != nil && json.Unmarshal([]byte(*p.Payload), &payload) == nil {
				architectDelivered = payload.Escalation == escalation
			}
		}
	}
	if len(published) != 2 || len(listener.attemptedTopics()) != 2 || !addressedDelivered || !architectDelivered {
		t.Errorf("want only the original architect notice and addressed controller message; publications: %+v, attempts: %v", published, listener.attemptedTopics())
	}
	if got, want := readRows(), []int64{beta, betaAddressed}; !slices.Equal(got, want) {
		t.Errorf("rows after LEGION drains the retry and expired lease = %v, want both BETA rows %v", got, want)
	}

	betaListener := newControllerRoleListener()
	betaListener.answer("ses_beta", notify.StateLive)
	betaServer := httptest.NewServer(betaListener)
	t.Cleanup(betaServer.Close)
	betaRunner := &outbox{
		log: quietLogger(), pool: pool, records: records, notices: notify.New(betaServer.URL, ""),
		project: "beta", dispatchProject: "BETA", now: clock, coreNow: clock,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
	}
	if err := betaRunner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got := betaListener.publishes()
	if len(got) != 1 || got[0].Topic != "notifications.role.legion-beta-controller" || got[0].Message != betaText ||
		len(betaListener.attemptedTopics()) != 1 {
		t.Errorf("BETA publications = %+v, want only the addressed message", got)
	}
	if got := readRows(); len(got) != 0 {
		t.Errorf("rows after both projects drain = %v, want none", got)
	}
}

func TestASecondProjectCanQueueAHeldCopyAfterTheFirstProjectDrains(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := store.Open(ctx, testdb.Database(t, "legion_held_late_project"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	pool := st.Pool()
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	clock := func() time.Time { return now }
	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := func(project, dispatch string) *outbox {
		return &outbox{
			log: quietLogger(), pool: pool, records: records, notices: notify.New(server.URL, ""),
			project: project, dispatchProject: dispatch, now: clock, coreNow: clock,
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
		}
	}
	enqueueHeld := func(issue string) int64 {
		t.Helper()
		enqueueOutbox(t, pool, records, record.OutboxRow{
			Kind: record.OutboxKindControllerNotice, Issue: issue, NextAt: now,
			Payload: json.RawMessage(`{"kind":"held","phase":"testing","reason":"escalated","escalation":"Decide how to review the report"}`),
		})
		return noticeRowID(t, pool)
	}
	drain := func(sender *outbox) {
		t.Helper()
		if err := sender.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}

	legion := runner("legion", "LEGION")
	alpha := enqueueHeld("LEGION-2")
	if got := outboxIDs(t, pool); !slices.Equal(got, []int64{alpha}) {
		t.Fatalf("rows before LEGION drains = %v, want its held copy %d", got, alpha)
	}
	drain(legion)
	if got := outboxIDs(t, pool); len(got) != 0 {
		t.Fatalf("rows after LEGION cuts over = %v, want none", got)
	}

	beta := enqueueHeld("BETA-2")
	drain(legion)
	if got := outboxIDs(t, pool); !slices.Equal(got, []int64{beta}) {
		t.Fatalf("rows after BETA's new write and another LEGION drain = %v, want BETA's row %d", got, beta)
	}
	drain(runner("beta", "BETA"))
	if got := outboxIDs(t, pool); len(got) != 0 {
		t.Errorf("rows after BETA drains = %v, want none", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Errorf("retirement attempted to publish to %v, want no attempts", got)
	}
}

func TestOldWorkerQuestionsAndDecisionsDoNotReachTheController(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := &outbox{
		log: quietLogger(), pool: pool, records: records, notices: notify.New(server.URL, ""),
		project: "legion", dispatchProject: "LEGION", now: clock, coreNow: clock,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
	}

	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", historicalControllerQuestion("LEGION-1"), now))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.ControllerNotice{
		Kind: "agent-decision", Role: "tester",
		AgentDecision: &record.AgentDecision{ID: "legacy-decision", Issue: "LEGION-2", Session: "ses_tester",
			Asker: "user:operator", Ref: "dispatch://LEGION-2/comment/legacy-answer", Text: "Use the second option."},
	}, now))
	enqueueOutbox(t, pool, records, record.OutboxRow{
		Kind: record.OutboxKindControllerNotice, Issue: "LEGION-3", NextAt: now,
		Payload: json.RawMessage(`{"kind":"agent-question","root":"LEGION-3","question":{"id":"legacy-question","issue":"LEGION-3","session":"ses_tester","text":"Did the review start?"}}`),
	})
	const addressed = "Please review the project priorities."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-4",
		record.RoleMessage{Role: "legion-legion-controller", Body: addressed}, now))
	if rows := outboxRows(t, pool); rows != 4 {
		t.Fatalf("queued %d rows, want the three historical copies and the addressed message", rows)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	var explicit int
	for _, p := range listener.publishes() {
		if p.Topic == "notifications.role.legion-legion-controller" && p.Message == addressed {
			explicit++
			t.Logf("explicit controller delivery on %s: %s", p.Topic, p.Message)
		} else {
			t.Errorf("unexpected automatic controller delivery on %s: %s", p.Topic, p.Message)
		}
	}
	if explicit != 1 {
		t.Errorf("explicitly addressed controller deliveries = %d, want one", explicit)
	}
	if got := listener.attemptedTopics(); !slices.Equal(got, []string{"notifications.role.legion-legion-controller"}) {
		t.Errorf("publish attempts = %v, want only the explicitly addressed message", got)
	}
	if got := outboxIDs(t, pool); len(got) != 0 {
		t.Errorf("rows after the drain = %v, want no pending or retried historical copies", got)
	}
}
