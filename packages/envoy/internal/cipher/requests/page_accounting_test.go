package requests

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var accountingLists = []struct {
	name   string
	states PendingStates
}{
	{"none", PendingStates{}}, {"pending", PendingStates{Pending: true}},
	{"expired", PendingStates{Expired: true}}, {"both", PendingStates{Pending: true, Expired: true}},
}

func accountingMode(mode string) string {
	return map[string]string{"custom": "force_custom_plan", "generic": "force_generic_plan", "default": "auto"}[mode]
}

type accountingStatement struct {
	explaintest.Statement
	pid    uint32
	status byte
}

type accountingTracer struct {
	mu               sync.Mutex
	sent             []accountingStatement
	active           map[uint32]bool
	visibilityChecks int
}

func (r *accountingTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	args := slices.Clone(data.Args)
	for i, arg := range args {
		if a, ok := arg.([]string); ok {
			args[i] = slices.Clone(a)
		}
	}
	pid := conn.PgConn().PID()
	r.sent = append(r.sent, accountingStatement{Statement: explaintest.Statement{SQL: data.SQL, Args: args}, pid: pid, status: conn.PgConn().TxStatus()})
	return ctx
}

func (r *accountingTracer) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active[conn.PgConn().PID()] = conn.PgConn().TxStatus() != 'I'
}

func (r *accountingTracer) take() []accountingStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

func (r *accountingTracer) requireClosed(t testing.TB) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.visibilityChecks++
	for pid, active := range r.active {
		if active {
			t.Errorf("external visibility called before page transaction on backend %d closed", pid)
		}
	}
}

// The visibility provider checks the transaction boundary at every question,
// including questions asked concurrently for the loaded records.
type accountingAccess struct {
	trace      *accountingTracer
	t          testing.TB
	restricted bool
	failErr    error
}

func (a *accountingAccess) MemberKind(context.Context, string) (string, error) {
	a.trace.requireClosed(a.t)
	if a.failErr != nil {
		return "", a.failErr
	}
	if a.restricted {
		return projectaccess.MemberRestricted, nil
	}
	return projectaccess.MemberFull, nil
}

func (a *accountingAccess) Access(_ context.Context, project, person string) (projectaccess.Answer, error) {
	a.trace.requireClosed(a.t)
	if a.failErr != nil {
		return projectaccess.Answer{}, a.failErr
	}
	return projectaccess.Answer{Project: project, Person: person, Visibility: projectaccess.VisibilityPrivate, Visible: person == alice, MemberKind: projectaccess.MemberFull}, nil
}

func (a *accountingAccess) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	out := map[string]projectaccess.Answer{}
	for _, project := range projects {
		answer, err := a.Access(ctx, project, "")
		if err != nil {
			return nil, err
		}
		out[project] = answer
	}
	return out, nil
}

// accountingList derives batches independently from both authoritative complete
// readers: SQL supplies all candidates before signature/visibility filtering and
// PendingForApprover supplies full visible summaries. No page SQL supplies keys.
type accountingList struct {
	name       string
	states     PendingStates
	candidates []PendingSummary
	complete   []PendingSummary
	visible    map[string]PendingSummary
}

func accountingOracle(t testing.TB, m *Machine, login, name string, states PendingStates) *accountingList {
	t.Helper()
	query := pendingForApproverQuery
	if states != (PendingStates{}) {
		query = pendingOrExpiredForApproverQuery
	}
	l := &accountingList{name: name, states: states, visible: map[string]PendingSummary{}}
	l.candidates = frozenPendingRows(t, m, query, login, states)
	complete, err := m.PendingForApprover(t.Context(), login, states)
	if err != nil {
		t.Fatal(err)
	}
	l.complete = complete
	for _, rows := range [][]PendingSummary{l.candidates, l.complete} {
		if !slices.IsSortedFunc(rows, func(a, b PendingSummary) int { return pendingPrimaryCompare(a, b, states != (PendingStates{})) }) {
			t.Fatalf("%s complete reader lost its primary order", name)
		}
		sort.Slice(rows, func(i, j int) bool { return pendingPrimaryLess(rows[i], rows[j], states != (PendingStates{})) })
	}
	for _, row := range l.complete {
		l.visible[row.RecordID] = row
	}
	return l
}

func (l *accountingList) key(row PendingSummary) pendingKey {
	return pendingKey{CreatedAt: row.RequestedAt, ID: row.RecordID, Expired: l.states != (PendingStates{}) && row.State == "expired"}
}

func (l *accountingList) after(row PendingSummary, key pendingKey) bool {
	if key.ID == "" {
		return true
	}
	if expired := row.State == "expired"; l.states != (PendingStates{}) && expired != key.Expired {
		return expired
	}
	if !row.RequestedAt.Equal(key.CreatedAt) {
		return row.RequestedAt.Before(key.CreatedAt)
	}
	return row.RecordID < key.ID
}

type accountingWant struct {
	batch []string
	rows  []PendingSummary
	next  *pendingKey
}

// derive is the study's a9List.derive rule, with no dependency on the page's
// candidate SQL, selected ids or cursor decision.
func (l *accountingList) derive(key pendingKey, limit int) accountingWant {
	var want accountingWant
	var batch []PendingSummary
	for _, row := range l.candidates {
		if len(batch) == limit+1 {
			break
		}
		if l.after(row, key) {
			batch = append(batch, row)
		}
	}
	for _, row := range batch {
		want.batch = append(want.batch, row.RecordID)
		if visible, ok := l.visible[row.RecordID]; ok {
			want.rows = append(want.rows, visible)
		}
	}
	switch {
	case len(want.rows) == limit+1:
		want.rows = want.rows[:limit]
		want.next = new(l.key(want.rows[limit-1]))
	case len(batch) == limit+1:
		want.next = new(l.key(batch[len(batch)-1]))
	}
	return want
}

type accountingFixture struct {
	m               *Machine
	login           string
	trace           *accountingTracer
	access          *accountingAccess
	bodyIDs         []string
	boundaryIDs     []string
	otherSeed       string
	condition       string
	physical        json.RawMessage
	callNumber      int
	vacuumCompleted bool
}

const accountingBoundaryLogin = "body-boundary@example.com"

var accountingRelations = []string{
	"pending_memberships", "pending_membership_entries", "pending_membership_generations", "credential_requests",
	"requests", "request_secrets", "enrollments", "credential_request_events",
	"credential_request_dismissals", "grants",
}

// Shared read fixtures also execute the selected baseline's migration-13 bridge.
// Launcher credentials and replay keys are populated by the original enrollment
// and signed-request path before BulkFixture. Keep accountingRelations unchanged:
// its consumers describe the accounting corpus, not the prevention inventory.
var readFixtureRelations = append(slices.Clone(accountingRelations),
	"broker_schema_migrations", "launcher_credentials", "proof_jtis")

// Only this fixture's disposable relations change. In particular, no server
// setting or shared template is changed to keep the post-write collection stable.
func accountingDisableVacuum(t testing.TB, st *store.Store) {
	t.Helper()
	t.Logf("disposable fixture prevention inventory=%v; autovacuum_enabled=false suppresses automatic VACUUM and ANALYZE, not explicit ANALYZE or anti-wraparound maintenance", readFixtureRelations)
	for _, relation := range readFixtureRelations {
		var toast bool
		if err := st.Pool.QueryRow(t.Context(), `select reltoastrelid<>0 from pg_class where oid=$1::regclass`, relation).Scan(&toast); err != nil {
			t.Fatal(err)
		}
		options := "autovacuum_enabled=false"
		if toast {
			options += ",toast.autovacuum_enabled=false"
		}
		if _, err := st.Pool.Exec(t.Context(), "alter table "+pgx.Identifier{relation}.Sanitize()+" set ("+options+")"); err != nil {
			t.Fatal(err)
		}
	}
}

// Each call retains relation options, catalog visibility counts, vacuum
// timestamps and active vacuums. Early prevention suppresses automatic maintenance;
// boundary snapshots alone cannot exclude transitions between observations.
// A relallvisible estimate or a stage label alone does not prove preservation.
func accountingPhysical(t testing.TB, f *accountingFixture) json.RawMessage {
	t.Helper()
	if strings.HasSuffix(f.condition, "/after-vacuum") && !f.vacuumCompleted {
		t.Errorf("after-vacuum provenance requires a completed explicit VACUUM")
	}
	if _, err := f.m.Store.Pool.Exec(t.Context(), `select pg_stat_clear_snapshot()`); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := f.m.Store.Pool.QueryRow(t.Context(), accountingPhysicalSQL, accountingRelations).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var relations []struct {
		Relation      string
		Options       []string
		ToastOptions  []string `json:"toast_options"`
		ActiveVacuums int      `json:"active_vacuums"`
		Visibility    struct {
			AllVisible int `json:"all_visible"`
		}
	}
	if err := json.Unmarshal(raw, &relations); err != nil || len(relations) != len(accountingRelations) {
		t.Fatalf("physical provenance: %s: %v", raw, err)
	}
	for _, r := range relations {
		if !slices.Contains(r.Options, "autovacuum_enabled=false") || r.ActiveVacuums != 0 ||
			len(r.ToastOptions) > 0 && !slices.Contains(r.ToastOptions, "autovacuum_enabled=false") {
			t.Fatalf("fixture vacuum prevention did not hold: %s", raw)
		}
		if (r.Relation == "pending_memberships" || r.Relation == "pending_membership_entries") && strings.HasSuffix(f.condition, "/post-write") && r.Visibility.AllVisible != 0 {
			t.Errorf("post-write membership pages became all-visible: %s", raw)
		}
	}
	return raw
}

const accountingPhysicalSQL = `select jsonb_agg(jsonb_build_object(
	'relation',c.relname,'oid',c.oid,'options',c.reloptions,'toast_options',tc.reloptions,
	'pages',pg_relation_size(c.oid)/current_setting('block_size')::int,
	'visibility_source','pg_class_catalog',
	'visibility',jsonb_build_object('all_visible',c.relallvisible,'all_frozen',c.relallfrozen),
	'last_vacuum',pg_stat_get_last_vacuum_time(c.oid),
	'last_autovacuum',pg_stat_get_last_autovacuum_time(c.oid),
	'toast_last_vacuum',pg_stat_get_last_vacuum_time(tc.oid),
	'toast_last_autovacuum',pg_stat_get_last_autovacuum_time(tc.oid),
	'active_vacuums',(select count(*) from pg_stat_progress_vacuum p
		where p.datid=(select oid from pg_database where datname=current_database())
		and p.relid in (c.oid,c.reltoastrelid)))
	order by c.relname)
	from pg_class c left join pg_class tc on tc.oid=c.reltoastrelid
	where c.oid in (select name::regclass from unnest($1::text[]) names(name))`

func accountingCheckPhysical(t testing.TB, f *accountingFixture, label, phase string) {
	t.Helper()
	raw := accountingPhysical(t, f)
	t.Logf("%s physical_phase=%s vacuum_completed=%t physical=%s", label, phase, f.vacuumCompleted, raw)
	if len(f.physical) > 0 && !bytes.Equal(f.physical, raw) {
		t.Errorf("physical state changed during %s: baseline=%s current=%s", f.condition, f.physical, raw)
	}
}

func accountingTracePool(t testing.TB, m *Machine, mode string, trace *accountingTracer) func() {
	t.Helper()
	original := m.Store.Pool
	config := original.Config()
	config.ConnConfig.Tracer = trace
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = accountingMode(mode)
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	m.Store.Pool = pool
	var once sync.Once
	restore := func() { once.Do(func() { m.Store.Pool = original; pool.Close() }) }
	t.Cleanup(restore)
	return restore
}

func newAccountingFixture(t *testing.T, large bool) *accountingFixture {
	t.Helper()
	stages := storetest.NewSetupStages(t, "accounting_fixture")
	var m *Machine
	var login string
	if large {
		m, _, login = hotReadFixture(t)
	} else {
		st := storetest.Open(t)
		accountingDisableVacuum(t, st)
		m, _, _, login = newAppFixtureOn(t, st)
	}
	captureRecords(m)
	f := &accountingFixture{m: m, login: login, trace: &accountingTracer{active: map[uint32]bool{}}}
	ctx := t.Context()
	var version int
	if err := m.Store.Pool.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil || version/10000 != 18 {
		t.Fatalf("page accounting requires PostgreSQL 18: version=%d err=%v", version, err)
	}
	group := func(name, label, operator, secret, reason string, count int) []string {
		t.Helper()
		var ids []string
		if err := stages.Run(name, func() error {
			enrollment, key := newEnrollment(t, m.Store, "session", "accounting-"+label, new(operator), nil)
			req, err := m.Create(ctx, enrollment, signRequest(t, m, key, reason, secret), "")
			if err != nil || req.RecordID == nil || req.State != "pending" {
				t.Fatalf("%s seed: %+v: %v", label, req, err)
			}
			ids = storetest.ClonePendingRecords(t, m.Store, *req.RecordID, count)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	// Live rows are separated into runs of visible/hidden candidates with ties.
	if err := stages.Run("body_matrix", func() error {
		f.bodyIDs, f.boundaryIDs = accountingBodies(t, m)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The oldest run spans every stored state, hold and dismissal distinction.
	va := group("visible_old", "visible-old", fixtureOperator, "DEEL_API_KEY", "old visible", 24)
	exec := func(sql string, ids []string) {
		t.Helper()
		if _, err := m.Store.Pool.Exec(ctx, sql, ids); err != nil {
			t.Fatal(err)
		}
	}
	const expired = `update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`
	exec(expired, va[5:10])
	exec(`update requests set state='expired',pending_expires_at=now()-interval '1 hour',decided_at=now() where record_id=any($1::text[])`, va[10:12])
	exec(`update requests set state='cancelled',pending_expires_at=now()-interval '1 hour',decided_at=now() where record_id=any($1::text[])`, va[12:14])
	exec(`update requests set state='cancelled',pending_expires_at=now()+interval '1 hour',decided_at=now() where record_id=any($1::text[])`, va[14:15])
	exec(`update requests set judge_until=now()+interval '1 hour' where record_id=any($1::text[])`, va[15:17])
	exec(`update requests set created_at=(select applied_at from broker_schema_migrations where version=13)-interval '1 hour' where record_id=any($1::text[])`, va[20:])
	exec(expired, va[17:20])
	exec(`insert into credential_request_dismissals(record_id,dismissed_by) select unnest($1::text[]),'broker'`, va[17:20])
	ha := group("hidden_anyone", "hidden-anyone", alice, "SHARED_KEY", "another responsible person", 12)
	exec(expired, ha[6:])
	vb := group("visible_new", "visible-new", fixtureOperator, "DEEL_API_KEY", "new visible", 12)
	exec(expired, vb[6:])
	hb := group("hidden_private", "hidden-private", fixtureOperator, "DEEL_API_KEY", "PRIV-1 private text", 12)
	exec(expired, hb[6:])
	fixtureStore(m).Put(policytest.Secret("ACCOUNTING_TEAM", approversForm, policy.TierHuman, "team"))
	directory := groupstest.New()
	directory.Set(approversGroup, login)
	m.Groups = directory
	loader := policytest.Loader(fixtureStore(m), fixtureService)
	loader.Groups = directory
	current, err := policy.NewCurrent(ctx, loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m.Policy = current
	hg := group("hidden_group", "hidden-group", alice, "ACCOUNTING_TEAM", "group queue other responsible person", 12)
	exec(expired, hg[6:])
	// Supported inputs are generated through the actual real writer, not captures.
	// The body corpus was written first so the boundary approver's two
	// maximum-sized bodies follow every shared candidate in creation order.
	exec(expired, f.bodyIDs[len(f.bodyIDs)/2:])
	other := group("other_approver", "other-approver", fixtureOperator, "ALICE_KEY", "other approver", 1)
	f.otherSeed = other[0]
	if _, err := m.Store.Pool.Exec(ctx, `insert into credential_requests(id,body,kind,approver,expires_at,created_at)
		select encode(sha256(('unverifiable-'||i)::bytea),'hex'),'unverifiable','launcher_credential',$1,
			now()+case when i<=3 then interval '1 hour' else interval '-1 hour' end,now()+interval '1 second'
		from generate_series(1,5) i`, login); err != nil {
		t.Fatal(err)
	}
	if err := stages.Run("obstructions", func() error {
		accountingObstructions(t, f, 1, large)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.access = &accountingAccess{trace: f.trace, t: t}
	m.Projects = f.access
	return f
}

// accountingBodies preserves the study's 602 signed inputs plus all four
// real-writer controls. Every Sign creates a fresh JTI. Cancel prevents coalescing
// between matrix rows; the fixture then restores their pending read population.
// The two boundary bodies need neither: Create writes each one overdue.
func accountingBodies(t *testing.T, m *Machine) ([]string, []string) {
	t.Helper()
	if record.MaxReasonRunes != 400 || record.MaxTargetLocations != 100 {
		t.Fatal("body matrix requires the supported 400-rune / 100-location limits")
	}
	fixtureStore(m).Put(requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierHuman, ""))
	boundarySecret := requestTypeSecret("BOUNDARY_KEY", policy.TypeGitHubApp, policy.TierHuman, "")
	boundarySecret.Tags[policy.TagOwner] = accountingBoundaryLogin
	fixtureStore(m).Put(boundarySecret)
	m.Policy = policytest.ProfiledCurrent(t, fixtureStore(m), policytest.ProfilesFile(policytest.AppProfile("APP_KEY"), policytest.AppProfile("BOUNDARY_KEY")), fixtureService)
	enrollment, key := newEnrollment(t, m.Store, "session", "accounting-bodies", new(fixtureOperator), nil)
	runes := make([]rune, 0, 400)
	x := uint32(0x8227cafe)
	for len(runes) < 400 {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		r := rune(0x10000 + x%0x100000)
		if !record.ReasonRefuses(r) && utf8.RuneLen(r) == 4 {
			runes = append(runes, r)
		}
	}
	locations := make([]string, 100)
	for i := range locations {
		suffix := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "final-location-%03d", i)))
		locations[i] = fmt.Sprintf("https://github.com/ada/final-%03d-%s%s", i, suffix, suffix[:26])
	}
	// The two maximum supported boundary bodies are written before the matrix,
	// so they stay the last candidates of their approver's expired list. Each
	// has an enrollment of its own, so Create never coalesces them and no Cancel
	// is needed. Create stamps the pending deadline from the writer's clock,
	// which is set PendingTTL and an hour back: each request row is inserted
	// already an hour overdue, as one tuple version no later update replaces.
	var boundaryIDs []string
	func() {
		prior := m.Clock
		m.Clock = clocktest.New(time.Now().Add(-m.PendingTTL - time.Hour))
		defer func() { m.Clock = prior }()
		for i := range 2 {
			boundaryEnrollment, boundaryKey := newEnrollment(t, m.Store, "session", fmt.Sprintf("accounting-boundary-%d", i), new(accountingBoundaryLogin), nil)
			compact, err := record.Sign(boundaryKey, m.Audience, record.SecretDetails([]string{"BOUNDARY_KEY"}, locations), string(runes), "", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			req, err := m.Create(t.Context(), boundaryEnrollment, compact, "")
			if err != nil || req.RecordID == nil || req.State != "pending" || req.Coalesced {
				t.Fatalf("maximum supported boundary body %d: %+v: %v", i, req, err)
			}
			var canonical string
			if err := m.Store.Pool.QueryRow(t.Context(), `select body from credential_requests where id=$1`, *req.RecordID).Scan(&canonical); err != nil {
				t.Fatal(err)
			}
			body, err := record.VerifyBodyReproducesID(canonical, *req.RecordID)
			if err != nil || body.Request != compact {
				t.Fatalf("maximum supported boundary body %d canonical verification: %v", i, err)
			}
			boundaryIDs = append(boundaryIDs, *req.RecordID)
		}
	}()
	type sample struct {
		name      string
		reason    string
		locations int
	}
	var samples []sample
	for n := 0; n <= 400; n++ {
		samples = append(samples, sample{"four_byte_reason_sweep", string(runes[:n]), 0})
	}
	for n := 0; n <= 100; n++ {
		samples = append(samples, sample{"ascii_full_limit_location_sweep", strings.Repeat("a", 400), n})
	}
	for n := 1; n <= 100; n++ {
		samples = append(samples, sample{"four_byte_full_limit_location_sweep", string(runes), n})
	}
	for _, shape := range []sample{{"control/four-byte-0", string(runes), 0}, {"control/ascii-0", strings.Repeat("a", 400), 0}, {"control/four-byte-100", string(runes), 100}, {"control/ascii-100", strings.Repeat("a", 400), 100}} {
		samples = append(samples, shape)
	}
	var ids []string
	for i, s := range samples {
		compact, err := record.Sign(key, m.Audience, record.SecretDetails([]string{"APP_KEY"}, locations[:s.locations]), s.reason, "", nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("signed_input index=%d class=%s runes=%d locations=%d request_sha256=%x", i, s.name, utf8.RuneCountInString(s.reason), s.locations, sha256.Sum256([]byte(compact)))
		req, err := m.Create(t.Context(), enrollment, compact, "")
		if s.reason == "" {
			if err != nil || req.State != "denied" || req.RecordID != nil || len(req.Secrets) != 1 || req.Secrets[0].Decision != "deny" {
				t.Fatalf("empty-reason denial control: %+v: %v", req, err)
			}
			continue
		}
		if err != nil || req.RecordID == nil || req.State != "pending" || req.Coalesced {
			t.Fatalf("body %d %s runes=%d locations=%d: %+v: %v", i, s.name, utf8.RuneCountInString(s.reason), s.locations, req, err)
		}
		var canonical string
		if err := m.Store.Pool.QueryRow(t.Context(), `select body from credential_requests where id=$1`, *req.RecordID).Scan(&canonical); err != nil {
			t.Fatal(err)
		}
		body, err := record.VerifyBodyReproducesID(canonical, *req.RecordID)
		if err != nil || body.Request != compact {
			t.Fatalf("body %d canonical verification: %v", i, err)
		}
		ids = append(ids, *req.RecordID)
		if err := m.Cancel(t.Context(), req.ID, enrollment); err != nil {
			t.Fatal(err)
		}
	}
	if len(samples) != 606 || len(ids) != 605 {
		t.Fatalf("body matrix signed=%d accepted=%d; want 602 inputs, one denial, four additional accepted controls", len(samples), len(ids))
	}
	storetest.BulkFixture(t, m.Store, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `with changed as (
			update requests set state='pending',decided_at=null,pending_expires_at=now()+interval '12 hours' where record_id=any($1::text[]) returning record_id
		) insert into bulk_fixture_affected(record_id) select record_id from changed on conflict do nothing`, ids)
		return err
	})
	t.Logf("assertion=body_boundary_602 signed_inputs=602 empty_reason_denials=1 accepted_matrix=601 real_writer_controls=4 total_bodies=%d", len(ids))
	t.Log("assertion=real_writer_controls_4 evidence_kind=ordinary_real_writer; control/ display labels are not negative controls")
	return ids, boundaryIDs
}

// factor grows only obstruction. Decided and dismissed-expired records have no
// membership in any selected list; the other approver's live records have another
// key. The no-state list is therefore unchanged too. BulkFixture derives anchors
// set-wise and runs the actual migrate reconciliation before declaring ready.
func accountingObstructions(t *testing.T, f *accountingFixture, factor int, large bool) {
	t.Helper()
	start := time.Now()
	stages := storetest.NewSetupStages(t, "accounting_obstructions")
	count := 12000
	if large {
		count = 100000
	}
	delta := 1
	if factor > 1 {
		delta = factor - 1
	}
	// Each temporary table is written in its key order, so the inserts that read
	// it fill the target B-trees and heaps in order rather than at random.
	storetest.BulkFixture(t, f.m.Store, func(tx pgx.Tx) error {
		if err := stages.Exec("create_obstructions", tx, `create temporary table accounting_obstructions on commit drop as
			select i,gen_random_uuid() request_id,encode(sha256(('accounting-'||$1::text||'-'||i)::bytea),'hex') record_id
			from generate_series(1,$2::int) i order by record_id`, pgx.QueryExecModeSimpleProtocol, factor, count*delta); err != nil {
			return err
		}
		if err := stages.Exec("obstruction_credential_requests", tx, `insert into credential_requests(id,body,kind,approver,enrollment_id,created_at,expires_at)
			select h.record_id,'irrelevant decided history','agent_secret',cr.approver,cr.enrollment_id,now()-interval '30 days',now()-interval '1 day'
			from accounting_obstructions h cross join lateral(select * from credential_requests where id=$1) cr`, pgx.QueryExecModeSimpleProtocol, f.bodyIDs[0]); err != nil {
			return err
		}
		if err := stages.Exec("obstruction_requests", tx, `insert into requests(id,enrollment_id,record_id,reason,state,decided_at,pending_expires_at,rules_version,created_at)
			select h.request_id,cr.enrollment_id,h.record_id,'accounting obstruction',case when i%2=0 then 'expired' else 'granted' end,now()-interval '1 day',now()-interval '2 days','v1',now()-interval '30 days'
			from accounting_obstructions h join credential_requests cr on cr.id=h.record_id`, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
		if err := stages.Exec("obstruction_dismissals", tx, `insert into credential_request_dismissals(record_id,dismissed_by) select record_id,'broker' from accounting_obstructions where i%2=0`, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
		if err := stages.Exec("obstruction_affected_keys", tx, `insert into bulk_fixture_affected(record_id) select record_id from accounting_obstructions on conflict do nothing`, pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
		if large && factor == 10 {
			// record_id begins with request_id's hex digits, so request_id's
			// order is record_id's order too.
			if err := stages.Exec("create_history_grants", tx, `create temporary table accounting_grants on commit drop as
				select h.*,replace(request_id::text,'-','')||replace(grant_id::text,'-','') record_id from (
					select gen_random_uuid() request_id,gen_random_uuid() grant_id,h.enrollment_id,h.i
					from hot_history h cross join generate_series(1,9) copies
				) h order by request_id`, pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			if err := stages.Exec("history_credential_requests", tx, `insert into credential_requests(id,body,kind,approver,enrollment_id,created_at,expires_at)
				select record_id,'historical','agent_secret',
					case when i%10=0 then (select approver from credential_requests where id=$1) else 'history@example.com' end,
					enrollment_id,now()-interval '2 days',now()-interval '1 day' from accounting_grants`, pgx.QueryExecModeSimpleProtocol, f.bodyIDs[0]); err != nil {
				return err
			}
			if err := stages.Exec("history_requests", tx, `insert into requests(id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at)
				select request_id,enrollment_id,record_id,'hot-history','granted','v1',
					case when i%4=0 then 43200 else 900 end,
					case when i%4=0 then migration.cutoff else now()-interval '1 day' end
				from accounting_grants
				cross join (select applied_at-interval '1 hour' as cutoff from broker_schema_migrations where version=13) migration`, pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			if err := stages.Exec("history_request_secrets", tx, `insert into request_secrets(request_id,name,decision,source) select request_id,'HISTORY_KEY','automatic','memory' from accounting_grants`, pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			if err := stages.Exec("history_grants", tx, `insert into grants(id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by)
				select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',
					case when i%2=0 then now() end,case when i%2=0 then 'broker' end from accounting_grants order by grant_id`, pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
			if err := stages.Exec("history_affected_keys", tx, `insert into bulk_fixture_affected(record_id) select record_id from accounting_grants on conflict do nothing`,
				pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
		}
		// Other approvers' newer live rows and sparse interleaved live keys
		// obstruct a global scan without changing the measured candidate stream.
		if err := stages.Exec("other_credential_requests", tx, `with changed as (
			insert into credential_requests(id,body,kind,approver,enrollment_id,created_at,expires_at)
			select encode(sha256(('other-'||$1::text||'-'||i)::bytea),'hex'),'other approver live','agent_secret',cr.approver,cr.enrollment_id,now()+i*interval '1 microsecond',now()+interval '1 day'
			from generate_series(1,$2::int) i cross join lateral(select * from credential_requests where id=$3) cr returning id
			) insert into bulk_fixture_affected(record_id) select id from changed on conflict do nothing`, pgx.QueryExecModeSimpleProtocol, factor, 5000*delta, f.otherSeed); err != nil {
			return err
		}
		return stages.Exec("other_requests", tx, `with changed as (
				insert into requests(id,enrollment_id,record_id,reason,state,pending_expires_at,rules_version,created_at)
				select gen_random_uuid(),cr.enrollment_id,cr.id,'other approver live','pending',now()+interval '1 day','v1',cr.created_at
				from credential_requests cr where cr.body='other approver live' and not exists(select 1 from requests r where r.record_id=cr.id) returning record_id
			) insert into bulk_fixture_affected(record_id) select record_id from changed on conflict do nothing`, pgx.QueryExecModeSimpleProtocol)
	})
	if err := stages.Exec("analyze", f.m.Store.Pool, `analyze pending_memberships,credential_requests,requests,grants,enrollments,request_secrets,credential_request_dismissals`); err != nil {
		t.Fatal(err)
	}
	var records, anchors, grants, enrollments int64
	if err := stages.Run("counts", func() error {
		return f.m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from credential_requests),(select count(*) from pending_memberships),(select count(*) from grants),(select count(*) from enrollments)`).Scan(&records, &anchors, &grants, &enrollments)
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("obstruction factor=%d build_duration=%s records=%d anchors=%d grants=%d enrollments=%d", factor, time.Since(start), records, anchors, grants, enrollments)
}

func accountingCheckOperations(t testing.TB, sent []accountingStatement, c int) {
	t.Helper()
	selections, loads := 0, 0
	for _, s := range sent {
		switch {
		case strings.Contains(s.SQL, "with pending_generation as materialized"):
			selections++
		case strings.HasPrefix(s.SQL, pendingLoadFrom):
			loads++
		case s.SQL == "begin isolation level repeatable read read only", s.SQL == "commit":
		default:
			t.Errorf("uncharged page SQL: %s", s.SQL)
		}
	}
	if selections != 1 {
		t.Errorf("second_batch: selection statements=%d; want exactly one", selections)
	}
	wantLoads := 0
	if c > 0 {
		wantLoads = 1
	}
	if loads != wantLoads {
		t.Errorf("per_record_sql: loading statements=%d; want %d for C=%d", loads, wantLoads, c)
	}
}

func accountingDistinct(t testing.TB, ids []string) []string {
	t.Helper()
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	if len(ids) != len(unique) {
		t.Errorf("duplicate_allowance: candidates=%v; allowance counts only %d distinct records", ids, len(unique))
	}
	return unique
}

func accountingCheckBatch(t testing.TB, ids, want []string, limit int) {
	t.Helper()
	if len(ids) > limit+1 || len(ids) > MaxPendingPage+1 {
		t.Errorf("extra_lookahead: selected=%d; limit=%d permits only L+1", len(ids), limit)
	}
	if len(ids) < len(want) {
		t.Errorf("artificial_small_batch: selected=%d; independent oracle requires %d", len(ids), len(want))
	}
	if !slices.Equal(ids, want) {
		t.Errorf("candidate identities/order=%v; independent oracle=%v", ids, want)
	}
}

func accountingCheckLoading(t testing.TB, c int, e explaintest.Envelope) {
	t.Helper()
	if c == 0 {
		if len(e.Raw) != 0 || e.SharedBlocks() != 0 {
			t.Errorf("missing_loading_work: C=0 must execute and charge no loading")
		}
	} else if len(e.Raw) == 0 || e.SerializationFormat != "text" {
		t.Errorf("missing_loading_work: C=%d requires the complete SERIALIZE TEXT loading envelope; got %q", c, e.SerializationFormat)
	}
}

// The index's deadline key is lower(expired), not a column named due_at.
// Use the shared JSON plan walker; do not parse or reconstruct an EXPLAIN here.
var accountingDueBound = regexp.MustCompile(`lower\((?:[a-zA-Z_][a-zA-Z_0-9]*\.)?expired\) <= now\(\)`)

func accountingDueScans(t testing.TB, e explaintest.Envelope) []explaintest.Node {
	t.Helper()
	var scans []explaintest.Node
	for _, node := range explaintest.Nodes(t, e.Plan) {
		if node.Index == "pending_membership_entries_expired_due" {
			if !accountingDueBound.MatchString(node.IndexCond) {
				t.Errorf("expired_family_excludes_future_index_entries: %s has no deadline <= comparison time in Index Cond: %s", node, node.IndexCond)
			}
			t.Logf("assertion=expired_family_excludes_future_index_entries index=%s index_cond=%q rows=%g removed_by_filter=%g loops=%g", node.Index, node.IndexCond, node.Rows, node.RowsRemovedByFilter, node.Loops)
			scans = append(scans, node)
		}
	}
	return scans
}

func accountingReadCandidates(t testing.TB, tx pgx.Tx, statement explaintest.Statement) []string {
	t.Helper()
	selected, err := tx.Query(t.Context(), statement.SQL, statement.Args...)
	if err != nil {
		t.Fatal(err)
	}
	defer selected.Close()
	var ids []string
	for selected.Next() {
		var generation int64
		var ready bool
		var id, family *string
		var at *time.Time
		if err := selected.Scan(&generation, &ready, &id, &at, &family); err != nil || !ready {
			t.Fatalf("replay selection: ready=%t err=%v", ready, err)
		}
		if id != nil {
			ids = append(ids, *id)
		}
	}
	if err := selected.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func accountingCheckBounds(t testing.TB, label string, c int, selection, loading explaintest.Envelope) {
	t.Helper()
	accountingCheckBudgetCounts(t, label, c, selection.SharedBlocks(), loading.SharedBlocks())
}

func accountingCheckBudgetCounts(t testing.TB, label string, c int, s, h float64) {
	t.Helper()
	if c > 101 || s >= 457 || h > 41*float64(c) || s+h > 4597 || c == 0 && h != 0 {
		t.Errorf("%s C=%d S=%.0f H=%.0f T=%.0f; want C<=101 S<457 H<=41*C T<=4597 and H=0 at C=0", label, c, s, h, s+h)
	}
}

func accountingLog(t testing.TB, label, phase string, statement explaintest.Statement, e explaintest.Envelope) {
	t.Helper()
	bindings, err := json.Marshal(statement.Args)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := json.Marshal(statement.SQL)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s phase=%s mode=%s prepared_warmups=%d sha256=%x bindings=%s root=%.0f outside=%.0f planning=%.0f serialize=%s total=%.0f sql=%s raw=%s", label, phase, e.Mode, e.Warmups, sha256.Sum256([]byte(statement.SQL)), bindings, e.Root.SharedBlocks(), e.OutsideRoot.SharedBlocks(), e.Planning.SharedBlocks(), e.SerializationFormat, e.SharedBlocks(), sql, e.Raw)
}

// accountingCall captures the real public page call before replaying its exact
// statements and bindings together on one read-only REPEATABLE READ snapshot.
func accountingCall(t *testing.T, f *accountingFixture, l *accountingList, mode string, key pendingKey, limit int) ([]PendingSummary, string, explaintest.Envelope, explaintest.Envelope) {
	t.Helper()
	want := l.derive(key, limit)
	after := ""
	if key.ID != "" {
		after = encodePendingCursor(key, f.login, l.states)
	}
	label := fmt.Sprintf("%s/%s/%s/limit=%d/after=%s", f.condition, l.name, mode, limit, key.ID)
	hiddenBefore := 0
	for _, id := range want.batch {
		if _, ok := l.visible[id]; !ok {
			hiddenBefore++
		}
	}
	t.Logf("scenario_before_measurement label=%s expected_C=%d expected_visible=%d expected_hidden=%d first=%t empty=%t lookahead=%t short_nonterminal=%t all_hidden_nonterminal=%t", label, len(want.batch), len(want.rows), hiddenBefore, key.ID == "", len(want.batch) == 0, len(want.batch)-hiddenBefore == limit+1, want.next != nil && len(want.rows) < limit, want.next != nil && len(want.rows) == 0)
	accountingCheckPhysical(t, f, label, "before")
	defer accountingCheckPhysical(t, f, label, "after")
	priorTB := f.access.t
	f.access.t = t
	defer func() { f.access.t = priorTB }()
	f.trace.mu.Lock()
	checksBefore := f.trace.visibilityChecks
	f.trace.mu.Unlock()
	f.trace.take()
	rows, next, err := f.m.PendingPageForApprover(t.Context(), f.login, l.states, limit, after)
	sent := f.trace.take()
	pageErr := err
	if f.access.failErr != nil {
		if err == nil || rows != nil || next != nil {
			t.Errorf("visibility_failure_fails_the_page_and_records_raw_total: rows=%v next=%v err=%v; want error and no partial answer", rows, next, err)
		}
		t.Logf("assertion=visibility_failure_fails_the_page_and_records_raw_total rows_nil=%t next_nil=%t error=%v", rows == nil, next == nil, err)
	} else {
		if err != nil || next == nil {
			t.Fatalf("%s %s actual page: next=%v err=%v", l.name, mode, next, err)
		}
		if !reflect.DeepEqual(rows, want.rows) && !(len(rows) == 0 && len(want.rows) == 0) {
			t.Fatalf("%s %s page does not equal independent complete-reader oracle: got=%+v want=%+v batch=%v", l.name, mode, rows, want.rows, want.batch)
		}
		if want.next == nil {
			if *next != "" {
				t.Fatal("short candidate batch must terminate")
			}
		} else if got, err := decodePendingCursor(*next, f.login, l.states); err != nil || got.ID != want.next.ID || !got.CreatedAt.Equal(want.next.CreatedAt) || got.Expired != want.next.Expired {
			t.Fatalf("oracle continuation=%+v actual=%+v err=%v", want.next, got, err)
		}
	}
	var captured []map[string]any
	for _, s := range sent {
		captured = append(captured, map[string]any{"sql": s.SQL, "bindings": s.Args, "backend_pid": s.pid, "tx_status": string(s.status)})
	}
	traceJSON, marshalErr := json.Marshal(captured)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	t.Logf("%s evidence_kind=captured_public_page_sql trace=%s", label, traceJSON)
	accountingCheckOperations(t, sent, len(want.batch))
	count := 3
	if len(want.batch) > 0 {
		count++
	}
	if len(sent) != count || sent[0].SQL != "begin isolation level repeatable read read only" || sent[len(sent)-1].SQL != "commit" {
		t.Fatalf("page sent %+v; want one read-only REPEATABLE READ selection batch, at most one loading statement, commit and no other SQL", sent)
	}
	for _, s := range sent {
		if s.pid != sent[0].pid {
			t.Fatal("page batch used multiple backends")
		}
	}
	selection := sent[1].Statement
	expected := pendingSelections[pendingSelectionShape{states: l.states, after: key.ID != "", expired: key.Expired}]
	if selection.SQL != expected || len(selection.Args) < 2 || selection.Args[1] != limit+1 || sent[1].status != 'T' {
		t.Fatalf("selection shape, snapshot or L+1 binding changed: %+v", sent[1])
	}
	f.trace.mu.Lock()
	checks := f.trace.visibilityChecks - checksBefore
	f.trace.mu.Unlock()
	if f.access.failErr != nil && checks == 0 {
		t.Error("injected visibility failure was not exercised")
	}
	t.Logf("assertion=no_transaction_open_during_visibility label=%s checked_questions=%d", label, checks)
	config := f.m.Store.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(t.Context()))
	tx, err := conn.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	ids := accountingReadCandidates(t, tx, selection)
	c := len(accountingDistinct(t, ids))
	accountingCheckBatch(t, ids, want.batch, limit)
	warmups := 0
	if mode == "default" {
		warmups = 5
	}
	var freshS, freshH explaintest.Envelope
	if mode == "default" {
		freshS = explaintest.ExplainEnvelopeIn(t, t.Context(), tx, selection, "auto", "none", 0)
		accountingLog(t, f.condition+"/"+l.name+"/default-fresh", "selection", selection, freshS)
	}
	if mode == "default" && l.states.Expired {
		accountingDueScans(t, freshS)
	}
	s := explaintest.ExplainEnvelopeIn(t, t.Context(), tx, selection, accountingMode(mode), "none", warmups)
	var h explaintest.Envelope
	accountingLog(t, label, "selection", selection, s)
	if l.states.Expired {
		accountingDueScans(t, s)
	}
	if len(ids) > 0 {
		loading := sent[2].Statement
		loadSQL := pendingLoadQuery
		if l.states != (PendingStates{}) {
			loadSQL = pendingStatesLoadQuery
		}
		if loading.SQL != loadSQL || len(loading.Args) != 1 || !reflect.DeepEqual(loading.Args[0], ids) || sent[2].status != 'T' {
			t.Fatalf("loading must use exactly the distinct selected ids in the same snapshot: %+v, ids=%v", sent[2], ids)
		}
		if mode == "default" {
			freshH = explaintest.ExplainEnvelopeIn(t, t.Context(), tx, loading, "auto", "text", 0)
			accountingLog(t, f.condition+"/"+l.name+"/default-fresh", "loading", loading, freshH)
		}
		h = explaintest.ExplainEnvelopeIn(t, t.Context(), tx, loading, accountingMode(mode), "text", warmups)
		accountingLog(t, label, "loading", loading, h)
	}
	t.Logf("assertion=selection_loading_one_snapshot label=%s backend_pid=%d isolation=repeatable_read access=read_only candidates=%v", label, sent[0].pid, ids)
	accountingCheckLoading(t, c, h)
	if mode == "default" {
		accountingCheckLoading(t, c, freshH)
		accountingCheckBounds(t, label+"/fresh", c, freshS, freshH)
	}
	accountingCheckBounds(t, label, c, s, h)
	hidden := 0
	for _, id := range ids {
		if _, ok := l.visible[id]; !ok {
			hidden++
		}
	}
	continuation := ""
	if next != nil {
		continuation = *next
	}
	fanout := 1 + 1 + len(f.m.groupApprovers(f.login, true))
	if mode == "default" {
		t.Logf("%s/fresh C=%d S=%.0f H=%.0f T=%.0f approver_fanout=%d candidates=%v", label, c, freshS.SharedBlocks(), freshH.SharedBlocks(), freshS.SharedBlocks()+freshH.SharedBlocks(), fanout, ids)
	}
	t.Logf("%s C=%d S=%.0f H=%.0f T=%.0f approver_fanout=%d backend_pid=%d candidates=%v visible=%d hidden=%d first=%t empty=%t lookahead=%t short_nonterminal=%t all_hidden_nonterminal=%t", label, c, s.SharedBlocks(), h.SharedBlocks(), s.SharedBlocks()+h.SharedBlocks(), fanout, sent[0].pid, ids, len(rows), hidden, key.ID == "", len(ids) == 0, len(ids)-hidden == limit+1, continuation != "" && len(rows) < limit, continuation != "" && len(rows) == 0)
	f.callNumber++
	packet, marshalErr := json.Marshal(map[string]any{
		"label": label, "call": f.callNumber, "approver": f.login, "approver_fanout": fanout,
		"candidate_ids": ids, "oracle_batch": want.batch, "oracle_rows": want.rows, "oracle_next": want.next,
		"rows": rows, "next": next, "error": fmt.Sprint(pageErr), "captured_sql": captured,
		"selection": s, "loading": h, "fresh_selection": freshS, "fresh_loading": freshH,
		"physical_baseline": f.physical, "vacuum_completed": f.vacuumCompleted, "visibility_checks": checks,
	})
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	accountingSaveCapture(t, fmt.Sprintf("%s-call-%04d", f.condition, f.callNumber), packet)
	return rows, continuation, s, h
}

func accountingBodyBoundaries(t *testing.T, f *accountingFixture, mode string) {
	t.Helper()
	login := f.login
	f.login = accountingBoundaryLogin
	defer func() { f.login = login }()
	l := accountingOracle(t, f.m, f.login, "supported_body_boundary", PendingStates{Expired: true})
	n := len(l.candidates)
	if n < 3 || !slices.Contains(f.boundaryIDs, l.candidates[n-1].RecordID) || !slices.Contains(f.boundaryIDs, l.candidates[n-2].RecordID) {
		t.Fatal("the two maximum supported writer bodies must be the last boundary candidates")
	}
	for _, c := range []int{2, 1} {
		t.Run(fmt.Sprintf("supported_body_C=%d/%s", c, mode), func(t *testing.T) {
			key := l.key(l.candidates[n-c-1])
			if want := l.derive(key, 1); len(want.batch) != c {
				t.Fatalf("boundary has C=%d; want %d", len(want.batch), c)
			}
			accountingCall(t, f, l, mode, key, 1)
		})
	}
}

func accountingVisibilityFailure(t *testing.T, f *accountingFixture, mode string) {
	t.Helper()
	t.Run("visibility_failure_fails_the_page_and_records_raw_total/"+mode, func(t *testing.T) {
		defer func() { f.access.failErr = nil }()
		for _, shape := range accountingLists {
			l := accountingOracle(t, f.m, f.login, shape.name+"/visibility-failure", shape.states)
			// The leading no-state batch can contain only unverifiable
			// records, which ask no visibility question. Choose a real
			// visible row's batch using only the complete-reader oracle.
			key := pendingKey{}
			for _, candidate := range l.candidates {
				if len(l.derive(key, 3).rows) > 0 {
					break
				}
				key = l.key(candidate)
			}
			if len(l.derive(key, 3).rows) == 0 {
				t.Fatal("visibility failure needs a verifiable visible candidate")
			}
			f.access.failErr = errors.New("injected visibility failure")
			accountingCall(t, f, l, mode, key, 3)
			f.access.failErr = nil
		}
	})
}

func accountingRun(t *testing.T, f *accountingFixture, fixed map[string]*accountingList) {
	t.Helper()
	for _, mode := range warmedModes {
		restore := accountingTracePool(t, f.m, mode, f.trace)
		accountingBodyBoundaries(t, f, mode)
		accountingVisibilityFailure(t, f, mode)
		for _, shape := range accountingLists {
			l := accountingOracle(t, f.m, f.login, shape.name, shape.states)
			if prior := fixed[shape.name]; prior != nil {
				if !reflect.DeepEqual(prior.candidates, l.candidates) || !reflect.DeepEqual(prior.complete, l.complete) {
					t.Fatal("obstruction expansion changed the selected stream or authoritative answer")
				}
			} else {
				fixed[shape.name] = l
			}
			// Whole traversals measure every body, the real first/continuation
			// bindings, and both pending/expired transition directions.
			var joined []PendingSummary
			key := pendingKey{}
			for calls := 0; ; calls++ {
				if calls > len(l.candidates)+1 {
					t.Fatal("page traversal did not terminate")
				}
				rows, after, _, _ := accountingCall(t, f, l, mode, key, MaxPendingPage)
				joined = append(joined, rows...)
				if after == "" {
					break
				}
				var err error
				key, err = decodePendingCursor(after, f.login, l.states)
				if err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(joined, l.complete) {
				t.Fatalf("%s traversal != complete authoritative answer", l.name)
			}
			// Find actual short-nonterminal, all-hidden, visible-lookahead,
			// short-terminal and empty batches independently of page SQL.
			const limit = 3
			covered := map[string]bool{}
			positions := []pendingKey{{}}
			for _, row := range l.candidates {
				positions = append(positions, l.key(row))
			}
			for _, key := range positions {
				w := l.derive(key, limit)
				// derive truncates returned rows, so count visible candidates.
				visible := 0
				for _, id := range w.batch {
					if _, ok := l.visible[id]; ok {
						visible++
					}
				}
				kind := ""
				switch {
				case len(w.batch) == 0:
					kind = "empty"
				case len(w.batch) < limit+1:
					kind = "short-terminal"
				case len(w.rows) == 0:
					kind = "all-hidden-nonterminal"
				case len(w.rows) < limit:
					kind = "short-nonterminal"
				case visible == limit+1:
					kind = "visible-lookahead"
				}
				if kind != "" && !covered[kind] {
					accountingCall(t, f, l, mode, key, limit)
					covered[kind] = true
				}
			}
			for _, kind := range []string{"empty", "short-terminal", "all-hidden-nonterminal", "short-nonterminal", "visible-lookahead"} {
				if !covered[kind] {
					t.Errorf("%s has no %s population", l.name, kind)
				}
			}
			f.access.restricted = true
			restricted := accountingOracle(t, f.m, f.login, shape.name+"/restricted", shape.states)
			rows, next, _, _ := accountingCall(t, f, restricted, mode, pendingKey{}, MaxPendingPage)
			f.access.restricted = false
			if len(rows) != 0 || next == "" {
				t.Fatal("restricted-member candidates must be charged as an empty nonterminal page")
			}
		}
		restore()
	}
}

func accountingControls(t *testing.T, f *accountingFixture, large bool) {
	t.Helper()
	// Exact boundary counts test the shared validator, not PostgreSQL plans.
	// Keep these supplementary controls separate from the executed SQL controls.
	t.Run("supplementary_numeric_boundaries", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			c      int
			s, h   float64
			refuse bool
		}{
			{"selection_below_ceiling", 0, 456, 0, false},
			{"strict_selection_ceiling_457", 0, 457, 0, true},
			{"loading_at_allowance_C1", 1, 0, 41, false},
			{"strict_loading_allowance_41C_plus_1_C1", 1, 0, 42, true},
			{"loading_at_allowance_C2", 2, 0, 82, false},
			{"strict_loading_allowance_41C_plus_1_C2", 2, 0, 83, true},
			{"maximum_derived_total", 101, 456, 4141, false},
			{"candidate_count_above_101", 102, 0, 0, true},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Logf("evidence_kind=supplementary_count_validator executed_sql=false C=%d S=%.0f H=%.0f T=%.0f refuse=%t", row.c, row.s, row.h, row.s+row.h, row.refuse)
				check := func(tb testing.TB) { accountingCheckBudgetCounts(tb, row.name, row.c, row.s, row.h) }
				if row.refuse {
					explaintest.RequireControlFails(t, row.name, "supplementary count-only boundary", "a valid count from this forbidden boundary", nil, check)
				} else {
					check(t)
				}
			})
		}
	})
	l := accountingOracle(t, f.m, f.login, "negative-control", PendingStates{Expired: true})
	selection := explaintest.Statement{
		SQL:  pendingSelections[pendingSelectionShape{states: l.states}],
		Args: []any{pendingIdentities(f.login, f.m.groupApprovers(f.login, true)), 4},
	}
	want := l.derive(pendingKey{}, 3).batch
	if len(want) != 4 {
		t.Fatal("SQL controls require a full four-candidate oracle batch")
	}
	for _, name := range []string{"second_batch", "extra_lookahead", "duplicate_allowance", "per_record_sql", "artificial_small_batch"} {
		t.Run(name, func(t *testing.T) {
			restore := accountingTracePool(t, f.m, "custom", f.trace)
			defer restore()
			f.trace.take()
			tx, err := f.m.Store.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(t.Context()))
			statement := explaintest.Statement{SQL: selection.SQL, Args: slices.Clone(selection.Args)}
			switch name {
			case "extra_lookahead":
				statement.Args[1] = 5
			case "artificial_small_batch":
				statement.Args[1] = 3
			case "duplicate_allowance":
				statement.Args[1] = 1
				statement.SQL = "with duplicate_candidate as materialized (" + selection.SQL + ") select * from duplicate_candidate union all select * from duplicate_candidate"
			}
			ids := accountingReadCandidates(t, tx, statement)
			selections := []explaintest.Statement{statement}
			if name == "second_batch" {
				accountingReadCandidates(t, tx, statement)
				selections = append(selections, statement)
			}
			unique := slices.Clone(ids)
			slices.Sort(unique)
			unique = slices.Compact(unique)
			loads := []explaintest.Statement{{SQL: pendingStatesLoadQuery, Args: []any{unique}}}
			if name == "per_record_sql" {
				loads = nil
				for _, id := range unique {
					loads = append(loads, explaintest.Statement{SQL: pendingStatesLoadQuery, Args: []any{[]string{id}}})
				}
			}
			for _, load := range loads {
				if _, err := tx.Exec(t.Context(), load.SQL, load.Args...); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			sent := f.trace.take()
			// These are actual altered SQL operations, not a mutated public
			// page implementation or a fabricated QueryTracer history.
			for i, s := range sent {
				t.Logf("negative_control=%s evidence_kind=captured_sql_operation index=%d sql=%q bindings=%v backend_pid=%d tx_status=%c", name, i, s.SQL, s.Args, s.pid, s.status)
			}
			var s, h float64
			var plan json.RawMessage
			for i, statement := range selections {
				e := explaintest.ExplainEnvelope(t, t.Context(), f.m.Store.Pool, statement, "force_custom_plan", "none", 0)
				accountingLog(t, f.condition+"/negative-control/"+name, fmt.Sprintf("selection[%d]", i), statement, e)
				s += e.SharedBlocks()
				plan = e.Plan
			}
			for i, load := range loads {
				e := explaintest.ExplainEnvelope(t, t.Context(), f.m.Store.Pool, load, "force_custom_plan", "text", 0)
				accountingCheckLoading(t, len(unique), e)
				accountingLog(t, f.condition+"/negative-control/"+name, fmt.Sprintf("loading[%d]", i), load, e)
				h += e.SharedBlocks()
			}
			t.Logf("negative_control=%s evidence_kind=executed_sql C=%d S=%.0f H=%.0f T=%.0f candidates=%v distinct_candidates=%v selection_statements=%d loading_statements=%d", name, len(unique), s, h, s+h, ids, unique, len(selections), len(loads))
			explaintest.RequireControlFails(t, name, "executed SQL alteration", "the required page operation from this altered operation", plan, func(tb testing.TB) {
				switch name {
				case "second_batch", "per_record_sql":
					accountingCheckOperations(tb, sent, len(unique))
				case "duplicate_allowance":
					accountingDistinct(tb, ids)
				default:
					accountingCheckBatch(tb, ids, want, 3)
				}
			})
		})
	}
	t.Run("dropped_membership_indexes", func(t *testing.T) {
		tx, err := f.m.Store.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context()))
		for _, index := range []string{"pending_membership_entries_stored_pending", "pending_membership_entries_pending", "pending_membership_entries_expired_stored", "pending_membership_entries_expired_due"} {
			if _, err := tx.Exec(t.Context(), "drop index "+index); err != nil {
				t.Fatal(err)
			}
		}
		statement := explaintest.Statement{SQL: selection.SQL, Args: []any{selection.Args[0], 101}}
		control := explaintest.ExplainEnvelopeIn(t, t.Context(), tx, statement, "force_custom_plan", "none", 0)
		accountingLog(t, f.condition+"/negative-control/dropped_membership_indexes", "selection", statement, control)
		if large {
			explaintest.RequireControlFails(t, "selection block bound", "dropped membership indexes", "a keyed page from a whole membership scan", control.Plan, func(tb testing.TB) { accountingCheckBounds(tb, "dropped indexes", 0, control, explaintest.Envelope{}) })
		} else {
			if !explaintest.SeqScansRelation(t, control.Plan, "pending_membership_entries") {
				t.Fatal("dropped-index smoke did not detect a whole membership scan")
			}
			t.Logf("small-corpus dropped-index causal control: whole membership scan caught, blocks=%.0f; not a large-corpus bound proof", control.SharedBlocks())
		}
	})
	t.Run("missing_loading_work", func(t *testing.T) {
		target := f.bodyIDs[len(f.bodyIDs)-2]
		load := explaintest.Statement{SQL: pendingStatesLoadQuery, Args: []any{[]string{target}}}
		full := explaintest.ExplainEnvelope(t, t.Context(), f.m.Store.Pool, load, "force_generic_plan", "text", 0)
		none := explaintest.ExplainEnvelope(t, t.Context(), f.m.Store.Pool, load, "force_generic_plan", "none", 0)
		accountingLog(t, f.condition+"/negative-control/missing_loading_work", "complete-loading", load, full)
		accountingLog(t, f.condition+"/negative-control/missing_loading_work", "SERIALIZE-NONE", load, none)
		accountingCheckLoading(t, 1, full)
		if full.OutsideRoot.SharedBlocks() == 0 || full.SharedBlocks() <= none.SharedBlocks() {
			t.Fatalf("supported large-body SERIALIZE NONE control proves no omitted cost: complete=%.0f none=%.0f outside=%.0f", full.SharedBlocks(), none.SharedBlocks(), full.OutsideRoot.SharedBlocks())
		}
		explaintest.RequireControlFails(t, "missing_loading_work", "executed SERIALIZE NONE", "complete TOAST output from an unserialized payload", none.Plan, func(tb testing.TB) {
			accountingCheckLoading(tb, 1, none)
		})
	})
}

func accountingPopulations(t *testing.T, f *accountingFixture) {
	t.Helper()
	for _, row := range []struct {
		name, sql string
		minimum   int
	}{
		{"stored_expired_and_cancelled", `select count(*) from requests r join pending_memberships p on p.record_id=r.record_id where r.reason='old visible' and r.state in ('expired','cancelled') and r.pending_expires_at<=now() and p.expired @> now()`, 4},
		{"dismissed_expired_history", `select count(*) from credential_request_dismissals d join credential_requests cr on cr.id=d.record_id where cr.body='irrelevant decided history' and not exists(select 1 from pending_memberships p where p.record_id=cr.id and (p.stored_pending @> now() or p.pending @> now() or p.expired @> now()))`, 6000},
		{"other_approver_5000_newer_live", `select count(*) from credential_requests cr join requests r on r.record_id=cr.id where cr.body='other approver live' and cr.approver<>$1 and r.state='pending' and r.pending_expires_at>now() and cr.created_at>(select max(created_at) from credential_requests where id=any($2::text[]))`, 5000},
		{"interleaved_live_before_expired", `select exists(select 1 from pending_memberships live join pending_memberships expired on live.created_at>expired.created_at where live.approver=$1 and expired.approver=$1 and live.pending @> now() and expired.expired @> now())::int`, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var n int
			args := []any{}
			if strings.Contains(row.sql, "$1") {
				args = append(args, f.login)
			}
			if strings.Contains(row.sql, "$2") {
				args = append(args, f.bodyIDs)
			}
			if err := f.m.Store.Pool.QueryRow(t.Context(), row.sql, args...).Scan(&n); err != nil || n < row.minimum {
				t.Fatalf("%s population=%d; minimum=%d: %v", row.name, n, row.minimum, err)
			}
			t.Logf("assertion=%s count=%d minimum=%d diagnostic_sql=%q", row.name, n, row.minimum, row.sql)
		})
	}
	t.Run("body_boundary_602", func(t *testing.T) {
		if len(f.bodyIDs) != 605 {
			t.Fatalf("want 601 accepted matrix bodies plus four real-writer bodies; got %d", len(f.bodyIDs))
		}
		t.Log("assertion=body_boundary_602 signed_inputs=602 accepted=601 empty_reason_denials=1")
	})
	t.Run("real_writer_controls_4", func(t *testing.T) {
		t.Logf("assertion=real_writer_controls_4 evidence_kind=ordinary_real_writer candidates=%v", f.bodyIDs[len(f.bodyIDs)-4:])
	})
}

func accountingFutureDeadlines(t *testing.T, f *accountingFixture) {
	t.Helper()
	expired := accountingOracle(t, f.m, f.login, "expired", PendingStates{Expired: true})
	pending := accountingOracle(t, f.m, f.login, "pending", PendingStates{Pending: true})
	if len(expired.candidates) == 0 || len(pending.candidates) == 0 {
		t.Fatal("future-deadline comparison needs both pending and expired candidates")
	}
	shapes := []struct {
		name   string
		states PendingStates
		key    pendingKey
	}{
		{"expired-first", PendingStates{Expired: true}, pendingKey{}},
		{"expired-continuation", PendingStates{Expired: true}, expired.key(expired.candidates[0])},
		{"both-first", PendingStates{Pending: true, Expired: true}, pendingKey{}},
		{"both-pending-continuation", PendingStates{Pending: true, Expired: true}, pending.key(pending.candidates[len(pending.candidates)-1])},
		{"both-expired-continuation", PendingStates{Pending: true, Expired: true}, expired.key(expired.candidates[0])},
	}
	for _, mode := range warmedModes {
		t.Run("future_deadlines_do_not_increase_due_index_work/"+mode, func(t *testing.T) {
			tx, err := f.m.Store.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(t.Context()))
			warmups := 0
			if mode == "default" {
				warmups = 5
			}
			var statements []explaintest.Statement
			var before []explaintest.Envelope
			for _, shape := range shapes {
				statement := explaintest.Statement{
					SQL:  pendingSelections[pendingSelectionShape{states: shape.states, after: shape.key.ID != "", expired: shape.key.Expired}],
					Args: []any{pendingIdentities(f.login, f.m.groupApprovers(f.login, true)), 4},
				}
				if shape.key.ID != "" {
					statement.Args = append(statement.Args, shape.key.CreatedAt, shape.key.ID)
				}
				statements = append(statements, statement)
				e := explaintest.ExplainEnvelopeIn(t, t.Context(), tx, statement, accountingMode(mode), "none", warmups)
				before = append(before, e)
				accountingLog(t, "future-deadlines/"+shape.name, "before", statement, e)
				t.Logf("future-deadlines/%s mode=%s phase=before evidence_kind=diagnostic_candidate_replay candidates=%v", shape.name, mode, accountingReadCandidates(t, tx, statement))
			}
			if _, err := tx.Exec(t.Context(), `insert into credential_requests(id,body,kind,approver,expires_at,created_at)
				select encode(sha256(('future-deadline-proof-'||i)::bytea),'hex'),'future deadline fixture','launcher_credential',$1,now()+interval '100 years',now()+interval '1 day'
				from generate_series(1,5000) i`, f.login); err != nil {
				t.Fatal(err)
			}
			var future int
			if err := tx.QueryRow(t.Context(), `select count(*) from pending_membership_entries where approver=$1 and lower(expired)>now() and record_id in (select id from credential_requests where body='future deadline fixture')`, f.login).Scan(&future); err != nil || future != 5000 {
				t.Fatalf("future source rows did not become future due-index entries: count=%d err=%v", future, err)
			}
			for i, statement := range statements {
				after := explaintest.ExplainEnvelopeIn(t, t.Context(), tx, statement, accountingMode(mode), "none", warmups)
				accountingLog(t, "future-deadlines/"+shapes[i].name, "after-5000-future-pending", statement, after)
				t.Logf("future-deadlines/%s mode=%s phase=after-5000-future-pending evidence_kind=diagnostic_candidate_replay candidates=%v", shapes[i].name, mode, accountingReadCandidates(t, tx, statement))
				left, right := accountingDueScans(t, before[i]), accountingDueScans(t, after)
				if len(left) == 0 || len(left) != len(right) {
					t.Fatalf("%s due-index scan count before=%d after=%d", shapes[i].name, len(left), len(right))
				}
				for j, b := range left {
					a := right[j]
					if a.Rows*a.Loops > b.Rows*b.Loops || a.RowsRemovedByFilter*a.Loops > b.RowsRemovedByFilter*b.Loops {
						t.Errorf("future deadlines increased due-index work for %s: before=%+v after=%+v", shapes[i].name, b, a)
					}
					t.Logf("assertion=expired_family_excludes_future_index_entries shape=%s mode=%s added_future_pending=%d before_rows=%g before_removed=%g before_loops=%g after_rows=%g after_removed=%g after_loops=%g before_index_cond=%q after_index_cond=%q", shapes[i].name, mode, future, b.Rows, b.RowsRemovedByFilter, b.Loops, a.Rows, a.RowsRemovedByFilter, a.Loops, b.IndexCond, a.IndexCond)
				}
			}
		})
	}
}

func accountingCatalog(t testing.TB, f *accountingFixture, phase string) []byte {
	t.Helper()
	var diagnostic []byte
	if err := f.m.Store.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'version',version(),'captured_at',clock_timestamp(),'database',current_database(),
		'settings',(select jsonb_object_agg(name,setting) from pg_settings where name in ('server_version_num','block_size','shared_buffers','work_mem','jit','plan_cache_mode','autovacuum','autovacuum_naptime','autovacuum_vacuum_threshold','autovacuum_vacuum_scale_factor','max_parallel_workers_per_gather')),
		'relations',(select jsonb_agg(jsonb_build_object('relation',c.relname,'pages',c.relpages,'all_visible_pages',c.relallvisible,'all_frozen_pages',c.relallfrozen,'tuples',c.reltuples,'options',c.reloptions,'bytes',pg_relation_size(c.oid)) order by c.relname)
			from pg_class c where c.oid in ('pending_memberships'::regclass,'pending_membership_entries'::regclass,'credential_requests'::regclass,'requests'::regclass,'enrollments'::regclass)),
		'indexes',(select jsonb_agg(jsonb_build_object('name',c.relname,'valid',i.indisvalid,'ready',i.indisready,'definition',pg_get_indexdef(c.oid)) order by c.relname)
			from pg_index i join pg_class c on c.oid=i.indexrelid where i.indrelid in ('pending_memberships'::regclass,'pending_membership_entries'::regclass)),
		'statistics',(select jsonb_agg(jsonb_build_object('relation',relname,'last_vacuum',last_vacuum,'last_autovacuum',last_autovacuum,'live_rows',n_live_tup,'dead_rows',n_dead_tup) order by relname)
			from pg_stat_user_tables where relname in ('pending_memberships','pending_membership_entries','credential_requests','requests')),
		'body_covering_indexes',(select count(*) from pg_index i where i.indrelid='credential_requests'::regclass and
			(select attnum from pg_attribute where attrelid=i.indrelid and attname='body')=any(i.indkey)))`).Scan(&diagnostic); err != nil {
		t.Fatal(err)
	}
	t.Logf("page_condition=%s phase=%s catalog=%s", f.condition, phase, diagnostic)
	accountingSaveCapture(t, f.condition+"-catalog-"+phase, diagnostic)
	return diagnostic
}

// A completed VACUUM does not guarantee that every heap page is all-visible.
// Retain its completion separately from the unchanged per-call catalog state.
// index_cleanup on removes dead index entries even when dead rows sit on fewer
// than 2% of a table's pages, where the default skips the index pass.
func accountingVacuum(t testing.TB, f *accountingFixture) {
	t.Helper()
	command := "vacuum (index_cleanup on, analyze) " + strings.Join(accountingRelations, ",")
	t.Logf("physical_operation=%q condition=%s", command, f.condition)
	if _, err := f.m.Store.Pool.Exec(t.Context(), command); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Store.Pool.Exec(t.Context(), `select pg_stat_force_next_flush()`); err != nil {
		t.Fatal(err)
	}
	f.vacuumCompleted = true
	t.Logf("physical_operation_completed=%q condition=%s", command, f.condition)
}

// Each physical condition retains the same ordered candidates, visible answers,
// page keys and statement bindings. Catalog/statistics reads are diagnostics
// outside the measured call, not an uncharged SQL phase of the call.
func accountingConditions(t *testing.T, f *accountingFixture, fixed map[string]*accountingList, scale string, large bool) {
	t.Helper()
	accountingPopulations(t, f)
	for _, condition := range []string{"post-write", "after-vacuum"} {
		f.condition = scale + "/" + condition
		f.vacuumCompleted = false
		accountingCatalog(t, f, "before-"+condition)
		if condition == "after-vacuum" {
			accountingVacuum(t, f)
		}
		f.physical = accountingPhysical(t, f)
		accountingSaveCapture(t, f.condition+"-physical-baseline", f.physical)
		diagnostic := accountingCatalog(t, f, "collection-start")
		if os.Getenv("PENDING_ACCOUNTING_EVIDENCE_DIR") != "" {
			var inputs []byte
			if err := f.m.Store.Pool.QueryRow(t.Context(), `with selected as materialized (
				select * from credential_requests where body not in ('historical','irrelevant decided history','other approver live'))
				select jsonb_build_object(
					'records',(select jsonb_agg(to_jsonb(s) order by id) from selected s),
					'requests',(select jsonb_agg(to_jsonb(r) order by r.id) from requests r join selected s on s.id=r.record_id),
					'enrollments',(select jsonb_agg(to_jsonb(e) order by e.id) from enrollments e where e.id in (select enrollment_id from selected)),
					'secrets',(select jsonb_agg(to_jsonb(rs) order by rs.request_id,rs.name) from request_secrets rs join requests r on r.id=rs.request_id join selected s on s.id=r.record_id),
					'memberships',(select jsonb_agg(to_jsonb(a) order by record_id) from pending_memberships a join selected s on s.id=a.record_id))`).Scan(&inputs); err != nil {
				t.Fatal(err)
			}
			accountingSaveCapture(t, f.condition+"-inputs", inputs)
		}
		var catalog struct {
			Indexes             []struct{ Valid, Ready bool }
			BodyCoveringIndexes int `json:"body_covering_indexes"`
		}
		if err := json.Unmarshal(diagnostic, &catalog); err != nil || catalog.BodyCoveringIndexes != 0 || len(catalog.Indexes) < 5 {
			t.Fatalf("invalid page fixture catalog: %s: %v", diagnostic, err)
		}
		for _, index := range catalog.Indexes {
			if !index.Valid || !index.Ready {
				t.Fatalf("page fixture contains an invalid or unready index: %s", diagnostic)
			}
		}
		accountingRun(t, f, fixed)
		accountingControls(t, f, large)
		accountingCheckPhysical(t, f, f.condition, "collection-end")
		accountingCatalog(t, f, "collection-end")
	}
}

// Optional retained captures belong to the caller's evidence directory. Normal
// tests keep the same evidence in their test log and create no repository files.
func accountingSaveCapture(t testing.TB, name string, raw []byte) {
	t.Helper()
	if directory := os.Getenv("PENDING_ACCOUNTING_EVIDENCE_DIR"); directory != "" {
		path := filepath.Join(directory, strings.ReplaceAll(name, "/", "-")+".json")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		t.Logf("retained_capture name=%s sha256=%x path=%s", name, sha256.Sum256(raw), path)
	}
}

func TestPendingPageAccountingStaysWithinApprovedBounds(t *testing.T) {
	t.Parallel()
	f := newAccountingFixture(t, true)
	fixed := map[string]*accountingList{}
	accountingConditions(t, f, fixed, "one-times", true)
	// The single fixture is expanded once per binary, after the one-times
	// measurements. This keeps every selected key, body and binding fixed.
	accountingObstructions(t, f, 10, true)
	accountingConditions(t, f, fixed, "tenfold", true)
}

func TestPendingPageAccountingPostgres18Smoke(t *testing.T) {
	t.Parallel()
	f := newAccountingFixture(t, false)
	accountingConditions(t, f, map[string]*accountingList{}, "small", false)
}

func TestPendingPageAccountingControlsPostgres18(t *testing.T) {
	t.Parallel()
	f := newAccountingFixture(t, false)
	f.condition = "focused-controls/post-write"
	accountingControls(t, f, false)
}

func TestPendingPageAccountingVisibilityFailurePostgres18(t *testing.T) {
	t.Parallel()
	f := newAccountingFixture(t, false)
	f.condition = "focused-visibility/post-write"
	f.physical = accountingPhysical(t, f)
	accountingCatalog(t, f, "collection-start")
	for _, mode := range warmedModes {
		restore := accountingTracePool(t, f.m, mode, f.trace)
		accountingVisibilityFailure(t, f, mode)
		restore()
	}
	accountingCatalog(t, f, "collection-end")
}

func TestPendingPageAccountingFutureDeadlinesPostgres18(t *testing.T) {
	t.Parallel()
	f := newAccountingFixture(t, false)
	f.condition = "focused-future/post-write"
	accountingFutureDeadlines(t, f)
}

func TestPendingPageAccountingPhysicalProvenancePostgres18(t *testing.T) {
	t.Parallel()
	f := newAccountingFixture(t, false)
	for _, condition := range []string{"post-write", "after-vacuum"} {
		f.condition = "focused-provenance/" + condition
		f.vacuumCompleted = false
		if condition == "after-vacuum" {
			t.Run("missing_completed_vacuum_witness", func(t *testing.T) {
				t.Log("evidence_kind=supplementary_completion_validator; no vacuum operation is fabricated")
				explaintest.RequireControlFails(t, "after-vacuum provenance", "missing completion witness", "a completed VACUUM from a collection label alone", nil, func(tb testing.TB) {
					accountingPhysical(tb, f)
				})
			})
			accountingVacuum(t, f)
		}
		f.physical = accountingPhysical(t, f)
		accountingSaveCapture(t, f.condition+"-physical-baseline", f.physical)
		accountingCatalog(t, f, "collection-start")
		restore := accountingTracePool(t, f.m, "custom", f.trace)
		for _, shape := range accountingLists {
			l := accountingOracle(t, f.m, f.login, shape.name, shape.states)
			accountingCall(t, f, l, "custom", pendingKey{}, 3)
		}
		restore()
		accountingCheckPhysical(t, f, f.condition, "collection-end")
		accountingCatalog(t, f, "collection-end")
	}
}

// frozenCurrentCredentialQuery is the loading statement's current-credential
// read from before cur was joined only for moved requests: cur on every
// request's enrollment, whether or not it moved.
const frozenCurrentCredentialQuery = `select cr.id, coalesce(cur.kind, ''), cur.operator, cur.subject, cur.issuer, coalesce(cur.projects, '{}')
	from credential_requests cr
	left join requests req on req.record_id = cr.id
	left join enrollments cur on cur.id = req.enrollment_id
	where cr.id = any($1::text[])`

// The loading statement reads enr in cur's stead for a request still on the
// enrollment that asked. Every row must answer the current credential the
// unconditional join answered: an unmoved request; a moved one whose current
// enrollment has a null operator, subject and issuer where the asking one has
// none null; a moved one whose current enrollment row is missing, which the
// schema forbids and this test's own database allows by dropping the foreign
// key; a request whose record names no enrollment; and machine logins, which
// have no request, with and without an enrollment on the record.
func TestPendingLoadingReadsTheCurrentCredentialTheUnconditionalJoinRead(t *testing.T) {
	t.Parallel()
	m, _, _, login := newFixture(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := m.Store.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(name string) (string, string) {
		t.Helper()
		enrollment, key := newEnrollment(t, m.Store, "session", "parity-"+name, new(fixtureOperator), new("subject-"+name))
		req, err := m.Create(ctx, enrollment, signRequest(t, m, key, "parity "+name, "DEEL_API_KEY"), "")
		if err != nil || req.RecordID == nil || req.State != "pending" {
			t.Fatalf("%s request: %+v: %v", name, req, err)
		}
		exec(`update enrollments set issuer=$2, projects=$3 where id=$1`, enrollment, "https://"+name+".example", []string{strings.ToUpper(name)})
		return enrollment, *req.RecordID
	}
	_, unmoved := ask("unmoved")
	_, moved := ask("moved")
	bare, _ := newEnrollment(t, m.Store, "session", "parity-bare", nil, nil)
	exec(`update requests set enrollment_id=$2 where record_id=$1`, moved, bare)
	asker, missing := ask("missing")
	exec(`alter table requests drop constraint requests_enrollment_id_fkey`)
	exec(`update requests set enrollment_id=gen_random_uuid() where record_id=$1`, missing)
	const unasked, loginNone, loginEnrolled = "parity-unasked", "parity-login-none", "parity-login-enrolled"
	exec(`insert into credential_requests(id,body,kind,approver,enrollment_id,expires_at) values
		($1,'{}','agent_secret',$4,null,now()+interval '1 hour'),
		($2,'{}','launcher_credential',$4,null,now()+interval '1 hour'),
		($3,'{}','launcher_credential',$4,$5::uuid,now()+interval '1 hour')`, unasked, loginNone, loginEnrolled, login, asker)
	exec(`insert into requests(id,enrollment_id,record_id,reason,state,pending_expires_at,rules_version)
		values (gen_random_uuid(),$2,$1,'parity unasked','pending',now()+interval '1 hour','v1')`, unasked, bare)
	ids := []string{unmoved, moved, missing, unasked, loginNone, loginEnrolled}

	type credentials struct{ asked, current enrollmentRow }
	loaded := map[string]credentials{}
	rows, err := m.Store.Pool.Query(ctx, pendingStatesLoadQuery, ids)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var c credentials
		dest := []any{&id}
		for range len(rows.FieldDescriptions()) - 11 {
			dest = append(dest, new(any))
		}
		dest = append(append(dest, c.asked.credentialDest()...), c.current.credentialDest()...)
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		loaded[id] = c
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	frozen := map[string]enrollmentRow{}
	rows, err = m.Store.Pool.Query(ctx, frozenCurrentCredentialQuery, ids)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var e enrollmentRow
		if err := rows.Scan(append([]any{&id}, e.credentialDest()...)...); err != nil {
			t.Fatal(err)
		}
		frozen[id] = e
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(loaded) != len(ids) || len(frozen) != len(ids) {
		t.Fatalf("loaded %d and frozen %d of %d records", len(loaded), len(frozen), len(ids))
	}
	for _, id := range ids {
		if got, want := loaded[id].current, frozen[id]; !reflect.DeepEqual(got, want) {
			t.Errorf("record %s: current credential %+v; the unconditional join read %+v", id, got, want)
		}
	}
	// Each row is the case it is named for, so the comparison above covers it:
	// a credential's operator, subject and issuer are all set or all null.
	nulls := func(e enrollmentRow) [3]bool { return [3]bool{e.Operator == nil, e.Subject == nil, e.Issuer == nil} }
	for _, row := range []struct {
		id                 string
		askedKind, curKind string
		askedSet, curSet   bool
	}{
		{unmoved, "session", "session", true, true},
		{moved, "session", "session", true, false},
		{missing, "session", "", true, false},
		{unasked, "", "session", false, false},
		{loginNone, "", "", false, false},
		{loginEnrolled, "session", "", true, false},
	} {
		c := loaded[row.id]
		if c.asked.Kind != row.askedKind || c.current.Kind != row.curKind ||
			nulls(c.asked) != [3]bool{!row.askedSet, !row.askedSet, !row.askedSet} ||
			nulls(c.current) != [3]bool{!row.curSet, !row.curSet, !row.curSet} {
			t.Errorf("record %s is not its case: asked=%+v current=%+v", row.id, c.asked, c.current)
		}
	}
	if unmovedRow := loaded[unmoved]; !reflect.DeepEqual(unmovedRow.asked, unmovedRow.current) {
		t.Errorf("unmoved record's current credential %+v; want the asking one %+v", unmovedRow.current, unmovedRow.asked)
	}
}
