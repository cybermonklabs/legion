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
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const lastV34Migration = 20261223125516

func TestAnUpgradeSettlesEscalatedHoldControllerCopiesAndKeepsOrdinaryNotices(t *testing.T) {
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
	marked := seed("controller_notice", "LEGION-2",
		`{"kind":"held","phase":"testing","summary":"task default, step 2","reason":"escalated","escalation":"Decide whether the runner may use the artifact store"}`, now)
	architect := seed("notice", "LEGION-2",
		`{"kind":"held","phase":"testing","summary":"task default, step 2","reason":"escalated","escalation":"Decide whether the runner may use the artifact store"}`, now.Add(time.Hour))
	closed := seed("controller_notice", "LEGION-4",
		`{"kind":"closed-check-failed","reason":"LEGION-4 closed by its checks, and check c-done then recorded a fail: result result-9."}`, now)
	nearMatch := seed("controller_notice", "LEGION-5", `{"kind":"production-check-held","role":"tester"}`, now.Add(time.Hour))

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	readRows := func() []int64 {
		t.Helper()
		var ids []int64
		if err := pool.QueryRow(ctx, `select coalesce(array_agg(id order by id), '{}') from outbox`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got, want := readRows(), []int64{architect, closed, nearMatch}; !slices.Equal(got, want) {
		t.Errorf("rows after the upgrade = %v, want %v: only the controller's escalated-hold copy %d should be removed", got, want, marked)
	}

	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := func() time.Time { return now }
	runner := &outbox{
		log: quietLogger(), pool: pool, records: record.NewStore(), notices: notify.New(server.URL, ""),
		project: "legion", dispatchProject: "LEGION", now: clock, coreNow: clock,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
	}
	registerProjectControllerAs(t, dsn, "legion", "ses_controller")
	if err := runner.RunOnce(ctx); err != nil {
		t.Errorf("run the outbox: %v", err)
	}
	var delivered []string
	for _, p := range listener.publishes() {
		if p.Topic != "notifications.role.legion-legion-controller" || p.Payload == nil {
			t.Errorf("unexpected outbox publication: %+v", p)
			continue
		}
		var payload struct{ Kind string }
		if err := json.Unmarshal([]byte(*p.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		delivered = append(delivered, payload.Kind)
	}
	t.Logf("controller deliveries: %v", delivered)
	if !slices.Equal(delivered, []string{"closed-check-failed"}) || len(listener.attemptedTopics()) != 1 {
		t.Errorf("want only the ordinary late check failure delivered and no other publish attempt; attempted %v", listener.attemptedTopics())
	}
	if got, want := readRows(), []int64{architect, nearMatch}; !slices.Equal(got, want) {
		t.Errorf("rows after outbox delivery = %v, want the original architect and near-match notices %v", got, want)
	}
}
