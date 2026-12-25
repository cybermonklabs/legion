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

func TestAnUpgradeSettlesEscalatedHoldCopiesAndDeliversAnAddressedMessage(t *testing.T) {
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
	marked := seed("controller_notice", "LEGION-2", heldPayload, now)
	architect := seed("notice", "LEGION-2", heldPayload, now)
	const addressedText = "I sent the migration report for your review."
	addressed := seed("role_message", "LEGION-4",
		`{"role":"legion-legion-controller","body":"`+addressedText+`"}`, now)
	const nearMatchPayload = `{"kind":"production-check-held","role":"tester"}`
	seed("controller_notice", "LEGION-5", nearMatchPayload, now.Add(time.Hour))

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
	if got, want := readRows(), []int64{architect, addressed}; !slices.Equal(got, want) {
		t.Errorf("rows after the upgrade = %v, want %v: the escalated-hold controller copy %d and the retired check copy should be removed", got, want, marked)
	}

	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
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
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
	}
	registerProjectControllerAs(t, dsn, "legion", "ses_controller")
	if err := runner.RunOnce(ctx); err != nil {
		t.Errorf("run the outbox: %v", err)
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
	if got := readRows(); len(got) != 0 {
		t.Fatalf("rows after both deliveries = %v, want none", got)
	}

	if _, err := pool.Exec(ctx, wayBackOf(t, "_retire_held_controller_copies.up.sql")); err != nil {
		t.Fatalf("remove only the held-copy migration's version record: %v", err)
	}
	seed("controller_notice", "LEGION-2", heldPayload, now)
	nearMatch := seed("controller_notice", "LEGION-5", nearMatchPayload, now.Add(time.Hour))
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("reapply only the held-copy migration: applied %d migrations, error %v", applied, err)
	}
	if got, want := readRows(), []int64{nearMatch}; !slices.Equal(got, want) {
		t.Errorf("rows after the held-copy migration alone = %v, want only the near-match row %v", got, want)
	}
}
