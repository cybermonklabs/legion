package requests

// Database triggers maintain payload-free intervals for pending-list membership. These tests
// compare them with the complete readers after source writes, transaction races and clock moves.

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPendingMembershipMatchesAuthoritativeListsAcrossWritersAndClockBoundaries holds the
// membership index to the complete lists. Each row runs one writer class through its actual code
// path, under the actor that runs it today, on a database of its own; only the rows that are SQL
// by definition (an older broker's statements, source deletions, event and dismissal updates,
// migration 0033's dismissal backfills and maintenance SQL) write by hand. Migration 0026 instead
// runs where it ran, in the explicit migrate of a separate database that migration 0025 left
// (membershipMigrationTwentySixHistory). After each write commits, or rolls back, requireEqual
// compares, for the approver and another person and for each of the four filters, the membership
// the index gives with the complete statement's rows and with PendingForApprover's answer: the
// same record ids in the same order key. It compares at the database's present, far in the
// future, and one microsecond before and at every judge-hold end and deadline a record can still
// cross; the clock-boundary rows add the microsecond after. Each comparison runs through a reader
// whose now() is a clock the test sets (membershipClockSchema), so no row sleeps.
func TestPendingMembershipMatchesAuthoritativeListsAcrossWritersAndClockBoundaries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *membershipRig)
	}{
		{"record_insert", membershipRecordInsert},
		{"request_insert_state_deadline_hold", membershipRequestInsertStateDeadlineHold},
		{"machine_terminal_event", membershipMachineTerminalEvent},
		{"dismissal", membershipDismissal},
		{"old_writer", membershipOldWriter},
		{"rollback", membershipRollback},
		{"backfill_dismiss_expire_adopt", membershipBackfillDismissExpireAdopt},
		{"exact_judge_boundary", membershipExactJudgeBoundary},
		{"exact_deadline_boundary", membershipExactDeadlineBoundary},
		{"source_delete", membershipSourceDelete},
		{"event_update_delete", membershipEventUpdateDelete},
		{"dismissal_update_delete", membershipDismissalUpdateDelete},
		{"migration_0026_0033_and_maintenance_sql", membershipMigrationsAndMaintenanceSQL},
		{"requests_then_terminal_event_same_record", membershipRequestsThenTerminalEvent},
		{"apply_decision_grant", membershipApplyDecisionGrant},
		{"apply_decision_deny", membershipApplyDecisionDeny},
		{"end_pending_requests_idempotent_event", membershipEndPendingRequestsIdempotentEvent},
		{"cancel_before_deadline", membershipCancelBeforeDeadline},
		{"cancel_at_or_after_deadline", membershipCancelAtOrAfterDeadline},
		{"cancel_null_deadline", membershipCancelNullDeadline},
		{"deny_undecidable", membershipDenyUndecidable},
		{"broker_moved_end", membershipBrokerMovedEnd},
		{"enrollment_end", membershipEnrollmentEnd},
		{"log_judged_handover", membershipLogJudgedHandover},
		{"dismiss_keeps_stored_pending", membershipDismissKeepsStoredPending},
		{"login_device_no_requests_row", membershipLoginDeviceNoRequestsRow},
		{"machine_nonterminal_event_ignored", membershipMachineNonterminalEventIgnored},
		{"expire_pending", membershipExpirePending},
		{"adopt_move_held_keys_unchanged", membershipAdoptMoveHeldKeysUnchanged},
		{"secret_record_without_request", membershipSecretRecordWithoutRequest},
		{"immediately_decided_no_record", membershipImmediatelyDecidedNoRecord},
		{"direct_fixture_write", membershipDirectFixtureWrite},
		{"restart", membershipRestart},
		{"initialized_reader_activation", membershipInitializedReaderActivation},
		{"active_lifetime", membershipActiveLifetime},
		{"active_delete_rights_rollback", membershipActiveDeleteRightsRollback},
		{"ready_missing_active_schema", membershipReadyMissingActiveSchema},
		{"current_generation_unready", membershipCurrentGenerationUnready},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newMembershipRig(t))
		})
	}
}

// membershipClockSchema is the comparison clock. A pool whose search_path lists membership_clock
// before pg_catalog resolves every unqualified now() of PendingForApprover's statements, and of
// the index's selection, to membership_clock.now(), the one row of membership_clock.at, so both
// sides compare at the one database time the test sets. The writers' pool keeps the server's
// now(): pg_catalog comes first on its path.
const membershipClockSchema = `create schema membership_clock;
create table membership_clock.at (at timestamptz not null);
insert into membership_clock.at values (now());
create function membership_clock.now() returns timestamptz language sql stable as 'select at from membership_clock.at'`

// membershipRig is one row's database and the services its writers run on: m, the fixture's
// Machine, on the writers' pool; reader, a Machine of the same configuration whose pool reads
// the comparison clock; and the machine-login and enrollment services over the writers' pool.
type membershipRig struct {
	m      *Machine
	st     *store.Store
	clock  *pgxpool.Pool
	reader *Machine
	enroll *enroll.Service
	logins *machine.Service
	serial int
	judge  bool
	person *uuid.UUID
	// multipleTerminal is a machine login that holds more than one terminal event, or "". The
	// complete statements read a login's state through a scalar subquery over its terminal event,
	// which refuses a second row, so a comparison that reaches it holds the index to leaving it off
	// the list whose statement refused, and PendingForApprover to refusing too.
	multipleTerminal string
}

func newMembershipRig(t *testing.T) *membershipRig {
	t.Helper()
	ctx := t.Context()
	// Room for a held lock, the migrate runner and three writers waiting behind them at once.
	m, _, _, _ := newAppFixtureOn(t, storetest.Open(t, "pool_max_conns=10"))
	r := &membershipRig{m: m, st: m.Store}
	var schema string
	if err := m.Store.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read the test schema: %v", err)
	}
	r.exec(t, membershipClockSchema)
	config := m.Store.Pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize() + ", membership_clock, pg_catalog"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the comparison clock's pool: %v", err)
	}
	t.Cleanup(pool.Close)
	r.clock = pool
	r.reader = machineOn(m, &store.Store{Pool: pool})
	// The control: the reader's now() is the clock's, not the server's, or no comparison below
	// would be at the time it names.
	control := time.Date(2001, 2, 3, 4, 5, 6, 7000, time.UTC)
	r.setClock(t, control)
	var now, server time.Time
	if err := pool.QueryRow(ctx, `select now(), pg_catalog.now()`).Scan(&now, &server); err != nil || !now.Equal(control) || server.Equal(control) {
		t.Fatalf("the reader's now() = %s and the server's %s (%v); want the clock's %s and not the server's", now, server, err, control)
	}
	r.enroll = &enroll.Service{Store: m.Store, Lease: time.Hour, Subjects: identities(t)}
	r.enroll.Chain = enroll.NewChainVerifier(m.Store, testAudience, time.Minute)
	r.logins = &machine.Service{Store: m.Store, Enroll: r.enroll, Policy: m.Policy, Audience: testAudience, Skew: time.Minute,
		PendingTTL: 10 * time.Minute, CredentialLifetime: 24 * time.Hour, Replay: r.enroll.Replay}
	return r
}

// machineOn is a Machine of m's configuration on st.
func machineOn(m *Machine, st *store.Store) *Machine {
	return &Machine{Store: st, Policy: m.Policy, Secrets: m.Secrets, PendingTTL: m.PendingTTL, Audience: m.Audience,
		Skew: m.Skew, Replay: replayer(st), ServicesByAccount: m.ServicesByAccount, Subjects: m.Subjects,
		Chain: m.Chain, Groups: m.Groups, Judge: m.Judge}
}

// repeatableRead is m on a pool whose transactions begin at REPEATABLE READ unless they name a
// level (storetest.RepeatableReadByDefault).
func (r *membershipRig) repeatableRead(t *testing.T) *Machine {
	t.Helper()
	return machineOn(r.m, &store.Store{Pool: storetest.RepeatableReadByDefault(t, r.st)})
}

func (r *membershipRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.st.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r *membershipRig) setClock(t *testing.T, at time.Time) {
	t.Helper()
	r.exec(t, `update membership_clock.at set at=$1`, at)
}

func (r *membershipRig) next() int {
	r.serial++
	return r.serial
}

// ask is newSecretRequest on an enrollment of its own, with its deadline at deadline when that is
// not zero: Create stamps the deadline from the Machine's clock (createPending).
func (r *membershipRig) ask(t *testing.T, deadline time.Time) Request {
	t.Helper()
	if !deadline.IsZero() {
		r.m.Clock = clocktest.New(deadline.Add(-r.m.PendingTTL))
		defer func() { r.m.Clock = nil }()
	}
	return newSecretRequest(t, r.m, fmt.Sprintf("membership-box-%d", r.next()))
}

// judges makes DEEL_API_KEY a key the model judge holds from now on (newJudgeFixture).
func (r *membershipRig) judges(t *testing.T) {
	t.Helper()
	if !r.judge {
		policytest.JudgeTags(t, fixtureStore(r.m), r.m.Policy, "DEEL_API_KEY", 900, "")
		r.m.Judge = func(PendingRequest) {}
		r.judge = true
	}
}

// askJudged is a pending DEEL_API_KEY request the judge holds, on an enrollment of its own.
func (r *membershipRig) askJudged(t *testing.T) Request {
	t.Helper()
	r.judges(t)
	enr, key := newEnrollment(t, r.st, "session", fmt.Sprintf("membership-judged-%d-%s", r.next(), t.Name()), new(fixtureOperator), nil)
	return pendingJudgeable(t, r.m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
}

// login opens the fixture operator's machine login through machine.Service.LoginDevice, as the
// device route does, with its deadline at expires (whole seconds, as LoginDevice stamps it) when
// that is not zero, and answers its record id and user code.
func (r *membershipRig) login(t *testing.T, expires time.Time) (string, string) {
	t.Helper()
	ctx := t.Context()
	n := r.next()
	code := fmt.Sprintf("MBRS-%04d", n)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := record.Sign(key, testAudience, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: fmt.Sprintf("membership-host-%d", n)}},
		"", fixtureOperator, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	obj, err := record.VerifyRequestObject(compact, testAudience, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	svc := *r.logins
	if !expires.IsZero() {
		svc.Clock = clocktest.New(expires.Add(-svc.PendingTTL))
	}
	tx, err := r.st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	form := url.Values{"request": {compact}, "dpop_jkt": {obj.Thumbprint}, "scope": {oauthwire.Scope}}
	if err := svc.LoginDevice(oauthstore.WithTx(ctx, tx), form, code); err != nil {
		t.Fatalf("LoginDevice: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := r.st.Pool.QueryRow(ctx, `select id from credential_requests where code=$1`, code).Scan(&id); err != nil {
		t.Fatalf("read the login %s: %v", code, err)
	}
	return id, code
}

// decideLogin decides a machine login as the fixture operator (machine.Service.ApplyDecision).
func (r *membershipRig) decideLogin(t *testing.T, id, code string, approve bool) (string, error) {
	t.Helper()
	state, _, err := r.logins.ApplyDecision(t.Context(), id, approve, fixtureOperator, code, store.IssuerSubject{}, nil, nil)
	return state, err
}

// dismiss is Dismiss of recordID by the fixture operator on m, which must write the dismissal.
func (r *membershipRig) dismiss(t *testing.T, m *Machine, recordID string) {
	t.Helper()
	if d, err := m.Dismiss(t.Context(), recordID, fixtureOperator); err != nil || !d.Wrote {
		t.Fatalf("Dismiss(%s) = %+v, %v; want the dismissal written", recordID, d, err)
	}
}

func (r *membershipRig) requestEnrollment(t *testing.T, requestID string) string {
	t.Helper()
	var enr string
	if err := r.st.Pool.QueryRow(t.Context(), `select enrollment_id::text from requests where id=$1`, requestID).Scan(&enr); err != nil {
		t.Fatalf("read request %s's enrollment: %v", requestID, err)
	}
	return enr
}

func (r *membershipRig) requestState(t *testing.T, requestID string) string {
	t.Helper()
	var state string
	if err := r.st.Pool.QueryRow(t.Context(), `select state from requests where id=$1`, requestID).Scan(&state); err != nil {
		t.Fatalf("read request %s's state: %v", requestID, err)
	}
	return state
}

func (r *membershipRig) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := r.st.Pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// revision is the anchor's revision, which every maintenance of the record increments.
func (r *membershipRig) revision(t *testing.T, recordID string) int64 {
	t.Helper()
	var revision int64
	if err := r.st.Pool.QueryRow(t.Context(), `select revision from pending_memberships where record_id=$1`, recordID).Scan(&revision); err != nil {
		t.Fatalf("read record %s's anchor: %v", recordID, err)
	}
	return revision
}

// timeOf reads one timestamptz column of the request requestID, or of the record for a login.
func (r *membershipRig) timeOf(t *testing.T, sql, id string) time.Time {
	t.Helper()
	var at time.Time
	if err := r.st.Pool.QueryRow(t.Context(), sql, id).Scan(&at); err != nil {
		t.Fatalf("%s (%s): %v", sql, id, err)
	}
	return at
}

// oldCreate is an older broker's create, by hand: the record, then, with withRequest, its request
// row, without any column a later migration added (notify, dispatch_scopes, judge_until,
// session_id), its deadline null where deadline is nil. Its request object is signed for this
// broker, so the record verifies and PendingForApprover lists it. It answers the record and
// request ids.
func (r *membershipRig) oldCreate(t *testing.T, enr string, key *ecdsa.PrivateKey, deadline *time.Time, withRequest bool) (string, string) {
	t.Helper()
	ctx := t.Context()
	var expires time.Time
	if deadline != nil {
		expires = *deadline
	} else {
		expires = r.present(t).Add(time.Hour).UTC()
	}
	body := record.Body{
		Request:      signRequest(t, r.m, key, "asked of an older broker", "DEEL_API_KEY"),
		Approver:     fixtureOperator,
		Enrollment:   record.Enrollment{Kind: "session", RuntimeID: "older-" + enr, Operator: fixtureOperator},
		RulesVersion: "rules-v1",
		ExpiresAt:    expires,
	}
	recordID, requestID := body.ID(), uuid.NewString()
	if err := pgx.BeginFunc(ctx, r.st.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at) values ($1,$2,'agent_secret',$3,$4,$5)`,
			recordID, body.Canonical(), fixtureOperator, enr, expires); err != nil {
			return err
		}
		if !withRequest {
			return nil
		}
		_, err := tx.Exec(ctx, `insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, pending_expires_at, record_id)
			values ($1,$2,'asked of an older broker','pending',$3,'rules-v1',$4,$5)`, requestID, enr, fixtureOperator, deadline, recordID)
		return err
	}); err != nil {
		t.Fatalf("an older broker's create: %v", err)
	}
	return recordID, requestID
}

// sessionEnrollment enrolls a session named session for the fixture operator through
// enroll.Service.Create, under one person's machine login, and answers its id and key. A second
// enrollment of the same session adopts what the first holds (enroll.adopt, moveHeld).
func (r *membershipRig) sessionEnrollment(t *testing.T, session string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := t.Context()
	if r.person == nil {
		id := uuid.New()
		r.exec(t, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
			values ($1,$2,'membership-devbox',$3,'{}'::jsonb, now() + interval '30 days')`, id, fixtureOperator, uuid.NewString())
		r.person = &id
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enr, err := r.enroll.Create(ctx, enroll.Credential{ID: *r.person, Operator: new(fixtureOperator)}, enroll.Enrollment{
		Kind: "session", RuntimeID: fmt.Sprintf("membership-session-box-%d", r.next()), Operator: new(fixtureOperator), Thumbprint: thumbprint, SessionID: &session,
	})
	if err != nil {
		t.Fatalf("enroll.Service.Create(session %s): %v", session, err)
	}
	return enr.ID.String(), key
}

// newGeneration starts a new membership generation, as a later derivation version does
// (TestExplicitMigrateResumesPendingMembershipWithoutBootBackfill's own control), and runs the
// explicit migrate command until its backfill stage, which a check on the stage refuses: the run
// re-seeds every anchor uncomputed and stops there, as one cut short after its seed would.
func (r *membershipRig) newGeneration(t *testing.T, version int) {
	t.Helper()
	r.exec(t, fmt.Sprintf(`create or replace function pending_membership_version() returns bigint language sql immutable as 'select %d::bigint'`, version))
	r.exec(t, `alter table pending_membership_generations add constraint membership_stop_before_backfill check (failing_stage <> 'backfill')`)
	if report, err := r.st.MigrateAll(t.Context()); err == nil || report.Ready || report.FailingStage != "backfill" {
		t.Fatalf("the migrate stopped before its backfill = %+v, %v; want it failed at its backfill stage", report, err)
	}
	r.exec(t, `alter table pending_membership_generations drop constraint membership_stop_before_backfill`)
	if n := r.count(t, `select count(*) from pending_memberships where not computed`); n == 0 {
		t.Fatal("the new generation's seed left no anchor uncomputed; the backfill below would prove nothing")
	}
}

// migrate runs the explicit migrate command, which must complete the current generation.
func (r *membershipRig) migrate(t *testing.T) {
	t.Helper()
	if report, err := r.st.MigrateAll(t.Context()); err != nil || !report.Ready {
		t.Fatalf("MigrateAll = %+v, %v; want the generation ready", report, err)
	}
}

// snapshot returns the generations and anchors as text, which any write changes.
func (r *membershipRig) snapshot(t *testing.T) string {
	t.Helper()
	var s string
	if err := r.st.Pool.QueryRow(t.Context(), `select jsonb_build_array((select jsonb_agg(to_jsonb(g) order by generation) from pending_membership_generations g),
		(select jsonb_agg(to_jsonb(a) order by record_id) from pending_memberships a),
		(select jsonb_agg(to_jsonb(e) order by record_id) from pending_membership_entries e))::text`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// requireActivated fails t unless the current generation is the one the new reader may activate
// on: tracking, reconciled, ready and completed, no anchor uncomputed, and its indexes valid.
func (r *membershipRig) requireActivated(t *testing.T) {
	t.Helper()
	var ready bool
	if err := r.st.Pool.QueryRow(t.Context(), `select g.tracking_active and g.reconciled and g.ready and g.completed_at is not null and g.failing_stage=''
		and not exists (select 1 from pending_memberships where not computed)
		and (select count(*)=11 and bool_and(i.indisvalid and i.indisready) from unnest(array['pending_memberships_pkey','pending_memberships_stored_pending',
			'pending_memberships_pending','pending_memberships_expired_stored','pending_memberships_expired_due','pending_memberships_uncomputed',
			'pending_membership_entries_pkey','pending_membership_entries_stored_pending','pending_membership_entries_pending',
			'pending_membership_entries_expired_stored','pending_membership_entries_expired_due']) n(name)
			join pg_index i on i.indexrelid=to_regclass(n.name))
		from pending_membership_generations g where g.generation=pending_membership_version()`).Scan(&ready); err != nil || !ready {
		t.Fatalf("the current membership generation is activatable = %v (%v); want ready, reconciled, computed and indexed", ready, err)
	}
}

// requireSerializationFailure fails t unless err is SQLSTATE 40001.
func requireSerializationFailure(t *testing.T, what string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "40001" {
		t.Fatalf("%s = %v; want SQLSTATE 40001, a serialization failure that commits nothing", what, err)
	}
}

// awaitBehind waits until n backends wait on a lock behind backend pid.
func (r *membershipRig) awaitBehind(t *testing.T, pid uint32, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d backends to wait behind %d", n, pid), func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, r.clock, pid)
		return waiting, len(waiting) >= n
	})
}

// migrationSQL is the text of one of the broker's migrations, as the migrate runner reads it.
func migrationSQL(t *testing.T, name string) string {
	t.Helper()
	sql, err := os.ReadFile(filepath.Join("..", "store", "migrations", name))
	if err != nil {
		t.Fatalf("read migration %s: %v", name, err)
	}
	return string(sql)
}

// migrateThrough brings the empty database st opens to migration through, as a broker of that
// release left it. In one transaction it applies each of the broker's migration files up to
// through, read where migrationSQL reads them, with the runner's own Exec, and records each in the
// base runner's integer broker_schema_migrations under the identity the runner records
// (pgmigrate.Record), as store's baseRunnerMigrate records an upgrade fixture's history: rows that
// Store.MigrateAll accepts and goes on from. It answers the whole set, in version order.
func migrateThrough(t *testing.T, st *store.Store, through int) []pgmigrate.Migration {
	t.Helper()
	ctx := t.Context()
	migrations, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join("..", "store")), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, st.Pool, func(tx pgx.Tx) error {
		if err := advisory.Xact(ctx, tx, advisory.Migrate()); err != nil {
			return err
		}
		if err := pgmigrate.Pin(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `create table broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), `+pgmigrate.IdentityColumns+`)`); err != nil {
			return err
		}
		for _, migration := range migrations {
			if migration.Version > through {
				break
			}
			if err := pgmigrate.Exec(ctx, tx, migration, st.Pool.Config().BeforeConnect); err != nil {
				return err
			}
			if err := pgmigrate.Record(ctx, tx, "broker_schema_migrations", migration); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("migrate an empty database through %04d: %v", through, err)
	}
	return migrations
}

// memberRow is one row of a list: its record, the creation time its order key reads (in
// microseconds, as Postgres keeps it), and its state, "" on the list that asks for no state.
type memberRow struct {
	id    string
	at    int64
	state string
}

func (m memberRow) String() string {
	return fmt.Sprintf("%.12s@%s=%s", m.id, time.UnixMicro(m.at).UTC().Format(time.RFC3339Nano), m.state)
}

// memberOrder is the pages' full order key: pending before expired, then created_at and id
// descending.
func memberOrder(a, b memberRow) int {
	rank := func(m memberRow) int {
		if m.state == "expired" {
			return 1
		}
		return 0
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(b.at, a.at), strings.Compare(b.id, a.id))
}

// inPrimaryOrder sorts a complete statement's rows by the full order key once it has checked
// their primary order: the complete statements order ties on created_at in no set order.
func inPrimaryOrder(rows []memberRow) ([]memberRow, error) {
	for i := 1; i < len(rows); i++ {
		a, b := rows[i-1], rows[i]
		if a.state == "expired" && b.state != "expired" || (a.state == "expired") == (b.state == "expired") && a.at < b.at {
			return nil, fmt.Errorf("rows %d and %d leave the statement's primary order: %v", i-1, i, rows)
		}
	}
	out := slices.Clone(rows)
	slices.SortStableFunc(out, memberOrder)
	return out, nil
}

var membershipFilters = []struct {
	name   string
	states PendingStates
}{
	{"no_state", PendingStates{}},
	{"pending_only", PendingStates{Pending: true}},
	{"expired_only", PendingStates{Expired: true}},
	{"both_states", bothStates},
}

// membershipViewers are the record's approver and a person no record of these rows waits on.
var membershipViewers = []string{fixtureOperator, otherPerson}

// membershipIndexStored and membershipIndexStates are the membership the index gives a viewer at
// the comparison time, over PendingForApprover's approver arms, in the pages' full order.
const membershipIndexStored = `select record_id, created_at, '' from pending_membership_entries
	where (approver=$1 or approver=$2 or approver=any($3::text[])) and stored_pending @> now()
	order by created_at desc, record_id desc`

const membershipIndexStates = `select a.record_id, a.created_at, f.state from pending_membership_entries a
	cross join lateral (values ('pending', a.pending, $4::boolean), ('expired', a.expired, $5::boolean)) f(state, during, asked)
	where (a.approver=$1 or a.approver=$2 or a.approver=any($3::text[])) and f.asked and f.during @> now()
	order by f.state='expired', a.created_at desc, a.record_id desc`

func (r *membershipRig) indexMembers(t *testing.T, where string, args []any, states PendingStates) []memberRow {
	t.Helper()
	query := membershipIndexStored
	if states != (PendingStates{}) {
		query, args = membershipIndexStates, append(slices.Clone(args), states.Pending, states.Expired)
	}
	rows, err := r.clock.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("%s: read the index: %v", where, err)
	}
	var out []memberRow
	var id, state string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &at, &state}, func() error {
		out = append(out, memberRow{id, at.UnixMicro(), state})
		return nil
	}); err != nil {
		t.Fatalf("%s: read the index: %v", where, err)
	}
	return out
}

// rawMembers runs the complete statement PendingForApprover runs for states, with its arguments,
// at the comparison time, and answers every row it selects, verifying or not, or the statement's
// refusal.
func (r *membershipRig) rawMembers(t *testing.T, where string, args []any, states PendingStates) ([]memberRow, error) {
	t.Helper()
	byState := states != (PendingStates{})
	query := pendingForApproverQuery
	if byState {
		query, args = pendingOrExpiredForApproverQuery, append(slices.Clone(args), states.Pending, states.Expired)
	}
	rows, err := r.clock.Query(t.Context(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []memberRow
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("%s: read the complete statement: %v", where, err)
		}
		id, idOK := values[0].(string)
		at, atOK := values[4].(time.Time)
		state, stateOK := values[7].(string)
		if !idOK || !atOK || !stateOK {
			t.Fatalf("%s: the complete statement's row %v has no id, created_at or state where its scan reads them", where, values)
		}
		if !byState {
			state = ""
		}
		out = append(out, memberRow{id, at.UnixMicro(), state})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// listedMembers is PendingForApprover's answer on the clock's pool.
func (r *membershipRig) listedMembers(t *testing.T, where, viewer string, states PendingStates) []memberRow {
	t.Helper()
	listed, err := r.reader.PendingForApprover(t.Context(), viewer, states)
	if err != nil {
		t.Fatalf("%s: PendingForApprover: %v", where, err)
	}
	out := make([]memberRow, len(listed))
	for i, p := range listed {
		state := p.State
		if states == (PendingStates{}) {
			state = ""
		}
		out[i] = memberRow{p.RecordID, p.RequestedAt.UnixMicro(), state}
	}
	return out
}

// verifying is the rows whose signed request verifies for this broker: the ones PendingForApprover
// lists of what its statement selects, every row of these fixtures being visible to its approver.
func (r *membershipRig) verifying(t *testing.T, rows []memberRow, known map[string]bool) []memberRow {
	t.Helper()
	var out []memberRow
	for _, row := range rows {
		verifies, ok := known[row.id]
		if !ok {
			var body string
			var created time.Time
			if err := r.st.Pool.QueryRow(t.Context(), `select body, created_at from credential_requests where id=$1`, row.id).Scan(&body, &created); err != nil {
				t.Fatalf("read record %s: %v", row.id, err)
			}
			_, _, _, err := r.reader.requestedIdentifiers(body, created)
			verifies = err == nil
			known[row.id] = verifies
		}
		if verifies {
			out = append(out, row)
		}
	}
	return out
}

// requireEqualAt compares the index with both complete statements and PendingForApprover for
// every viewer and filter at the same database comparison time.
func (r *membershipRig) requireEqualAt(t *testing.T, label string, at time.Time, known map[string]bool) {
	t.Helper()
	r.setClock(t, at)
	for _, viewer := range membershipViewers {
		login := record.CanonicalLogin(viewer)
		args := []any{login, record.AnyoneApprover, r.reader.groupApprovers(login, true)}
		for _, f := range membershipFilters {
			where := fmt.Sprintf("%s, at %s, for %s, %s", label, at.UTC().Format(time.RFC3339Nano), viewer, f.name)
			index := r.indexMembers(t, where, args, f.states)
			rawRows, err := r.rawMembers(t, where, args, f.states)
			if err != nil {
				r.requireRefusedForMultipleTerminal(t, where, viewer, f.states, index, err)
				continue
			}
			raw, err := inPrimaryOrder(rawRows)
			if err != nil {
				t.Fatalf("%s: the complete statement: %v", where, err)
			}
			if !slices.Equal(index, raw) {
				t.Fatalf("%s: the index lists %v; the complete statement lists %v", where, index, raw)
			}
			listed, err := inPrimaryOrder(r.listedMembers(t, where, viewer, f.states))
			if err != nil {
				t.Fatalf("%s: PendingForApprover: %v", where, err)
			}
			if visible := r.verifying(t, index, known); !slices.Equal(listed, visible) {
				t.Fatalf("%s: the index lists %v of records that verify; PendingForApprover lists %v", where, visible, listed)
			}
		}
	}
}

// requireRefusedForMultipleTerminal accepts a complete statement's refusal only where it reads the
// state of r.multipleTerminal: a cardinality violation (SQLSTATE 21000) from its terminal-event
// subquery. The index must leave that login off the list, and PendingForApprover, which runs the
// same statement, must refuse as well.
func (r *membershipRig) requireRefusedForMultipleTerminal(t *testing.T, where, viewer string, states PendingStates, index []memberRow, refusal error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if r.multipleTerminal == "" || !errors.As(refusal, &pgErr) || pgErr.Code != "21000" {
		t.Fatalf("%s: run the complete statement: %v", where, refusal)
	}
	if slices.ContainsFunc(index, func(m memberRow) bool { return m.id == r.multipleTerminal }) {
		t.Fatalf("%s: the index lists machine login %.12s, whose terminal events are more than one; want no family", where, r.multipleTerminal)
	}
	if _, err := r.reader.PendingForApprover(t.Context(), viewer, states); !errors.As(err, &pgErr) || pgErr.Code != "21000" {
		t.Fatalf("%s: PendingForApprover returned %v; want the complete statement's SQLSTATE 21000", where, err)
	}
}

// comparisonTimes is the database's present, a time far past every deadline, each of extra, and
// one microsecond before and at every boundary time can still move a record across: the judge-hold
// end and deadline of each pending request, and the deadline of each machine login with no
// terminal event. Intervals are half-open, so membership changes only at a boundary itself.
func (r *membershipRig) comparisonTimes(t *testing.T, extra ...time.Time) []time.Time {
	t.Helper()
	var bounds []time.Time
	if err := r.st.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct b order by b), '{}') from (
			select pg_catalog.now() b union all select pg_catalog.now() + interval '1000 days'
			union all select judge_until from requests where state='pending'
			union all select pending_expires_at from requests where state='pending'
			union all select cr.expires_at from credential_requests cr where cr.kind='launcher_credential' and not exists (
				select 1 from credential_request_events ev where ev.record_id=cr.id and ev.event in ('approved','denied','expired','cancelled'))
		) s where b is not null`).Scan(&bounds); err != nil {
		t.Fatalf("read the clock boundaries: %v", err)
	}
	set := map[int64]bool{}
	for _, b := range append(bounds, extra...) {
		set[b.UnixMicro()-1], set[b.UnixMicro()] = true, true
	}
	micros := make([]int64, 0, len(set))
	for m := range set {
		micros = append(micros, m)
	}
	slices.Sort(micros)
	times := make([]time.Time, len(micros))
	for i, m := range micros {
		times[i] = time.UnixMicro(m).UTC()
	}
	return times
}

// requireAnchorsCurrent fails t unless every record has its anchor, under its own approver and
// creation time, every anchor is computed and equal to a fresh derivation from the source tables
// (the explicit runner's reconciliation), and tracking is active.
func (r *membershipRig) requireAnchorsCurrent(t *testing.T, label string) {
	t.Helper()
	var missing, uncomputed, identity, stale int
	var tracking bool
	if err := r.st.Pool.QueryRow(t.Context(), `select
		(select count(*) from credential_requests cr where not exists (select 1 from pending_memberships a where a.record_id=cr.id)),
		(select count(*) from pending_memberships where not computed),
		(select count(*) from credential_requests cr join pending_memberships a on a.record_id=cr.id
			where (a.approver, a.created_at) is distinct from (cr.approver, cr.created_at)),
		(select count(*) from pending_memberships a cross join lateral pending_membership_derive(array[a.record_id]) d
			where (a.stored_pending, a.pending, a.expired, a.dismissed) is distinct from (d.stored_pending, d.pending, d.expired, d.dismissed)),
		(select coalesce(bool_or(tracking_active), false) from pending_membership_generations)`).Scan(&missing, &uncomputed, &identity, &stale, &tracking); err != nil {
		t.Fatalf("%s: read the anchors: %v", label, err)
	}
	if missing != 0 || uncomputed != 0 || identity != 0 || stale != 0 || !tracking {
		t.Fatalf("%s: %d records have no anchor, %d anchors are uncomputed, %d carry another approver or creation time, %d differ from their sources' derivation, tracking active %v; want none and tracking",
			label, missing, uncomputed, identity, stale, tracking)
	}
	if n := r.count(t, `select count(*) from pending_memberships a full join pending_membership_entries e using(record_id)
		where (coalesce(not isempty(a.stored_pending),false) or coalesce(not isempty(a.pending),false) or coalesce(not isempty(a.expired),false))
			is distinct from (e.record_id is not null)
		or e.record_id is not null and (a.approver,a.created_at,a.stored_pending,a.pending,a.expired)
			is distinct from (e.approver,e.created_at,e.stored_pending,e.pending,e.expired)`); n != 0 {
		t.Fatalf("%s: %d active entries differ from the non-empty anchors", label, n)
	}
}

// requireEqual is requireAnchorsCurrent and requireEqualAt at every comparison time.
func (r *membershipRig) requireEqual(t *testing.T, label string, extra ...time.Time) {
	t.Helper()
	r.requireAnchorsCurrent(t, label)
	known := map[string]bool{}
	for _, at := range r.comparisonTimes(t, extra...) {
		r.requireEqualAt(t, label, at, known)
	}
}

// families is which lists the index puts record id on for the fixture operator at at, the
// no-state list, the pending one and the expired one; requireFamilies holds the complete
// statements to the same answer at that time, so a row names what each boundary must do.
func (r *membershipRig) requireFamilies(t *testing.T, label, id string, at time.Time, stored, pending, expired bool) {
	t.Helper()
	r.requireEqualAt(t, label, at, map[string]bool{})
	var got [3]bool
	if err := r.clock.QueryRow(t.Context(), `select coalesce(stored_pending @> now(), false), coalesce(pending @> now(), false), coalesce(expired @> now(), false)
		from pending_memberships where record_id=$1`, id).Scan(&got[0], &got[1], &got[2]); err != nil {
		t.Fatalf("%s: read record %s's anchor: %v", label, id, err)
	}
	if want := [3]bool{stored, pending, expired}; got != want {
		t.Fatalf("%s: record %.12s at %s is on the no-state, pending and expired lists %v; want %v", label, id, at.UTC().Format(time.RFC3339Nano), got, want)
	}
}

func (r *membershipRig) present(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	if err := r.st.Pool.QueryRow(t.Context(), `select pg_catalog.now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now
}

// pastDeadlineAt is a deadline an hour before the database's present.
func (r *membershipRig) pastDeadlineAt(t *testing.T) time.Time {
	t.Helper()
	return r.present(t).Add(-time.Hour).UTC()
}

func membershipRecordInsert(t *testing.T, r *membershipRig) {
	before := r.count(t, `select count(*) from pending_memberships`)
	req := r.ask(t, time.Time{})
	login, _ := r.login(t, time.Time{})
	if after := r.count(t, `select count(*) from pending_memberships`); after != before+2 {
		t.Fatalf("the two record inserts left %d anchors from %d; want one each", after, before)
	}
	for _, id := range []string{*req.RecordID, login} {
		if got := r.revision(t, id); got < 1 {
			t.Fatalf("record %s's anchor is at revision %d; want its insert to have computed it", id, got)
		}
	}
	r.requireEqual(t, "after Create's record and request inserts and LoginDevice's record insert")
	var columns []string
	if err := r.st.Pool.QueryRow(t.Context(), `select array_agg(attname::text order by attnum) from pg_attribute
		where attrelid='pending_memberships'::regclass and attnum>0 and not attisdropped`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	want := []string{"record_id", "approver", "created_at", "stored_pending", "pending", "expired", "dismissed", "computed", "revision", "stored_pending_from", "pending_from", "pending_until"}
	if !slices.Equal(columns, want) {
		t.Fatalf("membership anchor columns=%v; want payload-free identity, intervals, maintenance metadata and the intervals' generated bounds %v", columns, want)
	}
	var activeColumns []string
	if err := r.st.Pool.QueryRow(t.Context(), `select array_agg(attname::text order by attnum) from pg_attribute
		where attrelid='pending_membership_entries'::regclass and attnum>0 and not attisdropped`).Scan(&activeColumns); err != nil {
		t.Fatal(err)
	}
	wantActive := []string{"record_id", "approver", "created_at", "stored_pending", "pending", "expired", "stored_pending_from", "pending_from", "pending_until"}
	if !slices.Equal(activeColumns, wantActive) {
		t.Fatalf("active membership columns=%v; want payload-free identity, intervals and generated bounds %v", activeColumns, wantActive)
	}
	// pg_trigger.tgtype bits: ROW=1, BEFORE=2, INSERT=4, DELETE=8, UPDATE=16.
	// Records are immutable: their maintenance trigger has no UPDATE event,
	// and the existing BEFORE ROW guard must still refuse UPDATE and DELETE.
	const (
		afterRowInsertUpdate       = 1 | 4 | 16
		afterRowInsertDelete       = 1 | 4 | 8
		afterRowInsertUpdateDelete = afterRowInsertDelete | 16
		beforeRowUpdateDelete      = 1 | 2 | 8 | 16
	)
	for _, trigger := range []struct {
		table, name, function string
		kind                  int16
	}{
		{"credential_requests", "pending_membership_record", "pending_membership_track_record()", afterRowInsertDelete},
		{"requests", "pending_membership_request", "pending_membership_track_reference()", afterRowInsertUpdateDelete},
		{"credential_request_events", "pending_membership_event", "pending_membership_track_reference()", afterRowInsertUpdateDelete},
		{"credential_request_dismissals", "pending_membership_dismissal", "pending_membership_track_reference()", afterRowInsertUpdateDelete},
		{"pending_memberships", "pending_membership_entry", "pending_membership_sync_entry()", afterRowInsertUpdate},
		{"credential_requests", "credential_requests_no_update", "credential_requests_refuse_update()", beforeRowUpdateDelete},
	} {
		var enabled string
		var kind int16
		var function bool
		if err := r.st.Pool.QueryRow(t.Context(), `select t.tgenabled::text, t.tgtype, t.tgfoid=$3::regprocedure
			from pg_trigger t where t.tgrelid=$1::regclass and t.tgname=$2 and not t.tgisinternal`,
			trigger.table, trigger.name, trigger.function).Scan(&enabled, &kind, &function); err != nil {
			t.Fatalf("read trigger %s on %s: %v", trigger.name, trigger.table, err)
		}
		if (enabled != "O" && enabled != "A") || kind != trigger.kind || !function {
			t.Fatalf("trigger %s on %s: enabled=%q tgtype=%d expected function=%t; want enabled, tgtype=%d and %s",
				trigger.name, trigger.table, enabled, kind, function, trigger.kind, trigger.function)
		}
		t.Logf("catalog trigger %s on %s: enabled=%s tgtype=%d function=%s", trigger.name, trigger.table, enabled, kind, trigger.function)
	}
	// An interrupted generation may leave an uncomputed anchor with stale
	// intervals. It must not replace the active entry's authoritative values.
	id := *req.RecordID
	var authoritative string
	if err := r.st.Pool.QueryRow(t.Context(), `select to_jsonb(e)::text from pending_membership_entries e where record_id=$1`, id).Scan(&authoritative); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `update pending_memberships set computed=false,stored_pending=null,pending='empty'::tstzrange,
		expired=tstzrange(null,null,'[)') where record_id=$1`, id)
	var retained bool
	if err := r.st.Pool.QueryRow(t.Context(), `select to_jsonb(e)::text=$2 from pending_membership_entries e where record_id=$1`, id, authoritative).Scan(&retained); err != nil || !retained {
		t.Fatalf("uncomputed anchor overwrote its authoritative active entry: retained=%v error=%v", retained, err)
	}
	// Computing that same anchor must publish its actual intervals, not derive
	// them again from the still-pending source request.
	r.exec(t, `update pending_memberships set computed=true where record_id=$1`, id)
	if n := r.count(t, `select count(*) from pending_memberships a join pending_membership_entries e using(record_id)
		where a.record_id=$1 and a.computed and a.stored_pending is null and isempty(a.pending) and not isempty(a.expired)
		and (e.approver,e.created_at,e.stored_pending,e.pending,e.expired)
			is not distinct from (a.approver,a.created_at,a.stored_pending,a.pending,a.expired)`, id); n != 1 {
		t.Fatal("computing the anchor did not update its active entry from the anchor's own intervals")
	}
	r.exec(t, `update pending_memberships set expired='empty'::tstzrange where record_id=$1`, id)
	if n := r.count(t, `select count(*) from pending_membership_entries where record_id=$1`, id); n != 0 {
		t.Fatal("computing all-empty intervals retained an active entry")
	}
	r.exec(t, `select pending_membership_refresh($1)`, id)
	r.requireEqual(t, "after restoring the computed anchor and active entry from the source")
}

func membershipRequestInsertStateDeadlineHold(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	plain := r.ask(t, time.Time{})
	overdue := r.ask(t, r.pastDeadlineAt(t))
	held := r.askJudged(t)
	r.requireEqual(t, "after Create inserted requests with a deadline, one already passed, and a judge's hold")
	if _, err := r.m.ApplyDecision(ctx, *plain.RecordID, false, fixtureOperator); err != nil {
		t.Fatalf("deny the plain request: %v", err)
	}
	r.requireEqual(t, "after a denial changed one request's state")
	handOver(t, r.m, *held.RecordID)
	r.requireEqual(t, "after the judge's hand-over cleared the hold")
	if n, err := r.m.ExpirePending(ctx, r.present(t)); err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v; want the overdue request %s alone", n, err, overdue.ID)
	}
	r.requireEqual(t, "after the sweep changed the overdue request's state")
}

func membershipMachineTerminalEvent(t *testing.T, r *membershipRig) {
	approved, approvedCode := r.login(t, time.Time{})
	denied, deniedCode := r.login(t, time.Time{})
	r.requireEqual(t, "after two machine logins")
	if state, err := r.decideLogin(t, approved, approvedCode, true); err != nil || state != "issued" {
		t.Fatalf("approve the login = %q, %v; want issued", state, err)
	}
	r.requireEqual(t, "after the approved event")
	if state, err := r.decideLogin(t, denied, deniedCode, false); err != nil || state != "denied" {
		t.Fatalf("deny the login = %q, %v; want denied", state, err)
	}
	r.requireEqual(t, "after the denied event")
}

func membershipDismissal(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	rr := r.repeatableRead(t)
	expire := func(tx pgx.Tx, requestID string) error {
		_, err := store.EndPendingRequests(ctx, tx, store.RequestByID, requestID,
			store.RequestEnd{State: "expired", Actor: "broker", Detail: "no answer before the request expired"})
		return err
	}

	// The dismissal commits, then the sweep's expiry writes.
	first := r.ask(t, r.pastDeadlineAt(t))
	r.dismiss(t, r.m, *first.RecordID)
	if n, err := r.m.ExpirePending(ctx, r.present(t)); err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v; want the dismissed overdue request", n, err)
	}
	r.requireEqual(t, "dismissal then expiry, READ COMMITTED")

	// The same order at REPEATABLE READ: the expiry's snapshot predates the dismissal's commit,
	// so its derivation would miss the dismissal. It is refused, and commits nothing.
	second := r.ask(t, r.pastDeadlineAt(t))
	stale, err := rr.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stale.Rollback(ctx)
	if _, err := stale.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	r.dismiss(t, r.m, *second.RecordID)
	revision := r.revision(t, *second.RecordID)
	requireSerializationFailure(t, "a REPEATABLE READ expiry whose snapshot predates the dismissal", expire(stale, second.ID))
	if err := stale.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if state, got := r.requestState(t, second.ID), r.revision(t, *second.RecordID); state != "pending" || got != revision {
		t.Fatalf("the refused expiry left the request %s and its anchor at revision %d; want pending at %d", state, got, revision)
	}
	r.requireEqual(t, "dismissal then a stale expiry, REPEATABLE READ")

	// The expiry commits, then the dismissal writes.
	third := r.ask(t, r.pastDeadlineAt(t))
	if _, err := r.m.ExpirePending(ctx, r.present(t)); err != nil {
		t.Fatalf("ExpirePending: %v", err)
	}
	r.dismiss(t, r.m, *third.RecordID)
	r.requireEqual(t, "expiry then dismissal, READ COMMITTED")

	// The same order at REPEATABLE READ: the dismissal's snapshot predates the expiry's commit.
	fourth := r.ask(t, r.pastDeadlineAt(t))
	held, err := r.st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	if err := expire(held, fourth.ID); err != nil {
		t.Fatalf("expire the fourth request: %v", err)
	}
	dismissed := make(chan error, 1)
	go func() {
		_, err := rr.Dismiss(ctx, *fourth.RecordID, fixtureOperator)
		dismissed <- err
	}()
	storetest.AwaitLockWaiters(t, r.clock, held, 1)
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireSerializationFailure(t, "a REPEATABLE READ dismissal whose snapshot predates the expiry", testwait.Receive(t, "the stale dismissal", dismissed))
	if n := r.count(t, `select count(*) from credential_request_dismissals where record_id=$1`, *fourth.RecordID); n != 0 {
		t.Fatalf("the refused dismissal wrote %d rows; want none", n)
	}
	r.requireEqual(t, "expiry then a stale dismissal, REPEATABLE READ")

	// A machine login's dismissal after its sweep.
	login, _ := r.login(t, r.present(t).Add(-time.Minute))
	if err := r.logins.ExpirePending(ctx, r.present(t)); err != nil {
		t.Fatal(err)
	}
	r.dismiss(t, r.m, login)
	r.requireEqual(t, "a machine login's dismissal")
}

func membershipOldWriter(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	enr, key := newEnrollment(t, r.st, "session", "older-box-"+t.Name(), new(fixtureOperator), nil)
	deadline := r.present(t).Add(time.Hour).UTC()
	recordID, requestID := r.oldCreate(t, enr, key, &deadline, true)
	r.requireEqual(t, "after an older broker's create")
	// An older broker's enrollment end cancelled the request and wrote no event.
	r.exec(t, `update requests set state='cancelled', decided_at=now(), decided_by='broker', decision_detail='the requesting enrollment ended' where id=$1`, requestID)
	if n := r.count(t, `select count(*) from credential_request_events where record_id=$1`, recordID); n != 0 {
		t.Fatalf("the older cancel wrote %d events; want none", n)
	}
	r.requireEqual(t, "after an older broker's cancel with no event")
	// An older broker's machine login, written before dispatch_scopes, and its sweep's event.
	insertMachineLogin(t, r.m, fixtureOperator, "older-host", "OLDR-0001", r.present(t).Add(-time.Minute))
	insertMachineLogin(t, r.m, fixtureOperator, "older-live-host", "OLDR-0002", r.present(t).Add(time.Hour))
	insertLoginRecord(t, r.m, record.AnyoneApprover, "", record.AuthorizationDetail{
		Type: record.KindLauncherCredential, Identifier: "older-service-host", Service: fixtureService,
	}, "OLDR-0003", r.present(t).Add(time.Hour))
	r.requireEqual(t, "after an older broker's machine logins")
	r.exec(t, `insert into credential_request_events (record_id, event, actor) select id, 'expired', 'broker' from credential_requests
		where kind='launcher_credential' and expires_at < now() on conflict do nothing`)
	r.requireEqual(t, "after an older broker's sweep event")

	// An older writer's REPEATABLE READ snapshot taken before tracking became active is refused:
	// it could see a seeded anchor but not the tracking generation.
	before := requestRow(t, r.m, requestID)
	r.exec(t, `update pending_memberships set computed=false where record_id=$1`, recordID)
	r.exec(t, `update pending_membership_generations set tracking_active=false`)
	rr := storetest.RepeatableReadByDefault(t, r.st)
	seeded, err := rr.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seeded.Rollback(ctx)
	var computed bool
	if err := seeded.QueryRow(ctx, `select computed from pending_memberships where record_id=$1`, recordID).Scan(&computed); err != nil || computed {
		t.Fatalf("the pre-tracking snapshot must see the uncomputed seed: computed=%v error=%v", computed, err)
	}
	r.exec(t, `update pending_membership_generations set tracking_active=true`)
	_, err = seeded.Exec(ctx, `update requests set reason='stale pre-tracking writer' where id=$1`, requestID)
	requireSerializationFailure(t, "a REPEATABLE READ writer that sees the seed but not tracking", err)
	if err := seeded.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := requestRow(t, r.m, requestID); after != before {
		t.Fatalf("the pre-tracking writer changed its source: before=%s after=%s", before, after)
	}
	if n := r.count(t, `select count(*) from pending_memberships where record_id=$1 and not computed`, recordID); n != 1 {
		t.Fatal("the refused writer marked the seed computed")
	}
	r.exec(t, `update requests set reason=reason where id=$1`, requestID)
	r.exec(t, `update pending_membership_generations set tracking_active=false`)
	old, err := rr.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `select count(*) from credential_requests`); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `update pending_membership_generations set tracking_active=true`)
	_, err = old.Exec(ctx, `insert into credential_requests (id, body, kind, approver, expires_at) values ('older-snapshot','{}','launcher_credential',$1,now()+interval '1 hour')`, fixtureOperator)
	requireSerializationFailure(t, "an older writer whose snapshot predates tracking", err)
	if err := old.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.count(t, `select count(*) from credential_requests where id='older-snapshot'`); n != 0 {
		t.Fatal("the refused older writer's record was committed")
	}

	// The source predates the snapshot, but its seeded anchor commits after that snapshot.
	// Keeping the source visible also lets the event's existing foreign key check succeed.
	fresh, _ := r.login(t, time.Time{})
	r.exec(t, `delete from pending_memberships where record_id=$1`, fresh)
	invisible, err := rr.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer invisible.Rollback(ctx)
	if _, err := invisible.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `insert into pending_memberships(record_id,approver,created_at)
		select id,approver,created_at from credential_requests where id=$1`, fresh)
	r.exec(t, `select pending_membership_refresh($1)`, fresh)
	_, err = invisible.Exec(ctx, `insert into credential_request_events(record_id,event,actor) values($1,'expired','broker')`, fresh)
	requireSerializationFailure(t, "a writer whose snapshot cannot see the record's anchor", err)
	if err := invisible.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.count(t, `select count(*) from credential_request_events where record_id=$1`, fresh); n != 0 {
		t.Fatal("the writer with an invisible anchor committed an event")
	}
	r.requireEqual(t, "after the refused older writer")
}

func membershipRollback(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	// A decision that rolls back changes no anchor.
	first := r.ask(t, time.Time{})
	revision := r.revision(t, *first.RecordID)
	r.m.testHoldCommit = func(uint32) error { return errors.New("the test rolls the decision back") }
	if _, err := r.m.ApplyDecision(ctx, *first.RecordID, true, fixtureOperator); err == nil {
		t.Fatal("the decision the test rolled back answered success")
	}
	r.m.testHoldCommit = nil
	if got := r.revision(t, *first.RecordID); got != revision || r.requestState(t, first.ID) != "pending" {
		t.Fatalf("the rolled-back decision left the anchor at revision %d (was %d); want it and the request unchanged", got, revision)
	}
	r.requireEqual(t, "after a decision rolled back")

	// The decision holds the anchor and rolls back while a dismissal waits on it: the dismissal
	// derives only what is committed.
	second := r.ask(t, time.Time{})
	holding, release := make(chan uint32, 1), make(chan error)
	defer close(release)
	r.m.testHoldCommit = func(backend uint32) error {
		holding <- backend
		return <-release
	}
	decided := make(chan error, 1)
	go func() {
		_, err := r.m.ApplyDecision(ctx, *second.RecordID, true, fixtureOperator)
		decided <- err
	}()
	backend := testwait.Receive(t, "the held decision", holding)
	dismissed := make(chan error, 1)
	go func() {
		_, err := r.st.Pool.Exec(ctx, `insert into credential_request_dismissals (record_id, dismissed_by) values ($1, 'broker')`, *second.RecordID)
		dismissed <- err
	}()
	r.awaitBehind(t, backend, 1)
	release <- errors.New("the test rolls the decision back")
	if err := testwait.Receive(t, "the rolled-back decision", decided); err == nil {
		t.Fatal("the decision the test rolled back answered success")
	}
	if err := testwait.Receive(t, "the waiting dismissal", dismissed); err != nil {
		t.Fatalf("the dismissal behind the rolled-back decision: %v", err)
	}
	r.m.testHoldCommit = nil
	if state := r.requestState(t, second.ID); state != "pending" {
		t.Fatalf("the rolled-back decision left the request %s", state)
	}
	r.requireEqual(t, "after a decision rolled back while a dismissal waited on its anchor")

	// The other order: a dismissal holds the anchor and rolls back while the decision waits.
	third := r.ask(t, time.Time{})
	holder, err := r.st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `insert into credential_request_dismissals (record_id, dismissed_by) values ($1, 'broker')`, *third.RecordID); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := r.m.ApplyDecision(ctx, *third.RecordID, true, fixtureOperator)
		decided <- err
	}()
	storetest.AwaitLockWaiters(t, r.clock, holder, 1)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the decision behind the rolled-back dismissal", decided); err != nil {
		t.Fatalf("the decision behind the rolled-back dismissal: %v", err)
	}
	r.requireEqual(t, "after a dismissal rolled back while a decision waited on its anchor")
}

func membershipBackfillDismissExpireAdopt(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	overdueLogin, _ := r.login(t, r.present(t).Add(-time.Minute))
	overdue := r.ask(t, r.pastDeadlineAt(t))
	session := "membership-adopted-" + uuid.NewString()
	from, fromKey := r.sessionEnrollment(t, session)
	moved, err := r.m.Create(ctx, from, signRequest(t, r.m, fromKey, "asked before the move", "DEEL_API_KEY"), "")
	if err != nil || moved.State != "pending" || moved.RecordID == nil {
		t.Fatalf("Create on the first enrollment of the session = %+v, %v", moved, err)
	}
	cancelled := r.ask(t, time.Time{})
	r.requireEqual(t, "before the new generation")

	// A writer holds an anchor while the backfill runs: SKIP LOCKED leaves it uncomputed, the
	// run does not complete, and the rerun after the writer's commit does.
	r.newGeneration(t, 3)
	writer, err := r.st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	actor := "session:" + r.requestEnrollment(t, cancelled.ID)
	if _, err := store.EndPendingRequests(ctx, writer, store.RequestByID, cancelled.ID,
		store.RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: "cancelled by the requesting session"}); err != nil {
		t.Fatal(err)
	}
	report, err := r.st.MigrateAll(ctx)
	if err == nil || !strings.Contains(err.Error(), "remain locked") || report.Ready || report.UncomputedRows != 1 {
		t.Fatalf("MigrateAll beside the writer holding an anchor = %+v, %v; want one uncomputed anchor left and no completion", report, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r.migrate(t)
	r.requireEqual(t, "after the backfill skipped the writer's anchor and the rerun completed")

	// The backfill holds its batch's anchors, then the dismissal, the sweep's expiry and the
	// adoption wait: each derives after the backfill's commit.
	r.newGeneration(t, 4)
	lock, err := r.st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	// The backfill's derivation reads the dismissals, so this lock stops it holding its anchors.
	if _, err := lock.Exec(ctx, `lock table credential_request_dismissals in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	migrated := make(chan error, 1)
	go func() {
		report, err := r.st.MigrateAll(ctx)
		if err == nil && !report.Ready {
			err = fmt.Errorf("the run answered %+v", report)
		}
		migrated <- err
	}()
	runner := storetest.AwaitLockWaiters(t, r.clock, lock, 1)[0]
	writes := make(chan error, 3)
	go func() {
		_, err := r.m.Dismiss(ctx, overdueLogin, fixtureOperator)
		writes <- err
	}()
	sweepAt := r.present(t)
	go func() {
		_, err := r.m.ExpirePending(ctx, sweepAt)
		writes <- err
	}()
	go func() {
		_, err := r.enroll.Create(ctx, enroll.Credential{ID: *r.person, Operator: new(fixtureOperator)}, enroll.Enrollment{
			Kind: "session", RuntimeID: "membership-adopting-box", Operator: new(fixtureOperator), Thumbprint: uuid.NewString(), SessionID: &session,
		})
		writes <- err
	}()
	storetest.AwaitLockWaiters(t, r.clock, lock, 4)
	var behind int
	if err := r.clock.QueryRow(ctx, `select count(*) from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, int32(runner)).Scan(&behind); err != nil || behind < 2 {
		t.Fatalf("%d writers wait on the backfill's anchors (%v); want the expiry and the adoption", behind, err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := testwait.Receive(t, "a writer behind the backfill", writes); err != nil {
			t.Fatalf("a writer behind the backfill: %v", err)
		}
	}
	if err := testwait.Receive(t, "the backfill", migrated); err != nil {
		t.Fatalf("the backfill: %v", err)
	}
	if holder := r.requestEnrollment(t, moved.ID); holder == from {
		t.Fatal("the adoption moved no request")
	}
	if state := r.requestState(t, overdue.ID); state != "expired" {
		t.Fatalf("the expiry behind the backfill left the overdue request %s", state)
	}
	r.requireEqual(t, "after the dismissal, expiry and adoption waited on the backfill")
}

func membershipExactJudgeBoundary(t *testing.T, r *membershipRig) {
	held := r.askJudged(t)
	// A hold that outlasts the request's deadline: the pending interval is empty.
	r.m.PendingTTL = time.Minute
	short := r.askJudged(t)
	r.m.PendingTTL = 12 * time.Hour
	const holdSQL = `select judge_until from requests where id=$1`
	const deadlineSQL = `select pending_expires_at from requests where id=$1`
	j, sj, sd := r.timeOf(t, holdSQL, held.ID), r.timeOf(t, holdSQL, short.ID), r.timeOf(t, deadlineSQL, short.ID)
	if !sd.Before(sj) {
		t.Fatalf("the short request's deadline %s is not before its hold's end %s", sd, sj)
	}
	micro := time.Microsecond
	for _, c := range []struct {
		id                       string
		at                       time.Time
		stored, pending, expired bool
	}{
		{*held.RecordID, j.Add(-micro), false, false, false},
		{*held.RecordID, j, true, true, false},
		{*held.RecordID, j.Add(micro), true, true, false},
		{*short.RecordID, sd.Add(-micro), false, false, false},
		{*short.RecordID, sd, false, false, true},
		{*short.RecordID, sj.Add(-micro), false, false, true},
		{*short.RecordID, sj, true, false, true},
		{*short.RecordID, sj.Add(micro), true, false, true},
	} {
		r.requireFamilies(t, "at a judge hold's exact end", c.id, c.at, c.stored, c.pending, c.expired)
	}
	r.requireEqual(t, "around both judge holds' ends")
}

func membershipExactDeadlineBoundary(t *testing.T, r *membershipRig) {
	req := r.ask(t, r.present(t).Add(time.Hour).UTC())
	login, _ := r.login(t, r.present(t).Add(2*time.Hour).UTC().Truncate(time.Second))
	d := r.timeOf(t, `select pending_expires_at from requests where id=$1`, req.ID)
	e := r.timeOf(t, `select expires_at from credential_requests where id=$1`, login)
	micro := time.Microsecond
	for _, c := range []struct {
		id                       string
		at                       time.Time
		stored, pending, expired bool
	}{
		{*req.RecordID, d.Add(-micro), true, true, false},
		{*req.RecordID, d, true, false, true},
		{*req.RecordID, d.Add(micro), true, false, true},
		{login, e.Add(-micro), true, true, false},
		{login, e, true, false, true},
		{login, e.Add(micro), true, false, true},
	} {
		r.requireFamilies(t, "at an exact deadline", c.id, c.at, c.stored, c.pending, c.expired)
	}
	r.requireEqual(t, "around both deadlines")
}

func membershipSourceDelete(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	req := r.ask(t, time.Time{})
	login, _ := r.login(t, time.Time{})
	overdue, _ := r.login(t, r.present(t).Add(-time.Minute))
	r.requireEqual(t, "before the deletions")
	r.exec(t, `delete from request_secrets where request_id=$1`, req.ID)
	r.exec(t, `delete from requests where id=$1`, req.ID)
	r.requireEqual(t, "after a request row's deletion")
	if err := r.logins.ExpirePending(ctx, r.present(t)); err != nil {
		t.Fatal(err)
	}
	r.requireEqual(t, "after the sweep's expired event")
	r.exec(t, `delete from credential_request_events where record_id=$1`, overdue)
	r.requireEqual(t, "after the terminal event's deletion")
	r.dismiss(t, r.m, overdue)
	r.requireEqual(t, "after the dismissal")
	r.exec(t, `delete from credential_request_dismissals where record_id=$1`, overdue)
	r.requireEqual(t, "after the dismissal's deletion")
	// A record is append-only; only a writer that disables its guard deletes one.
	r.exec(t, `alter table credential_requests disable trigger credential_requests_no_update`)
	r.exec(t, `delete from credential_requests where id=$1`, login)
	r.exec(t, `alter table credential_requests enable trigger credential_requests_no_update`)
	if n := r.count(t, `select count(*) from pending_memberships where record_id=$1 and stored_pending is null and pending is null and expired is null`, login); n != 1 {
		t.Fatal("the deleted record's anchor is gone or still holds an interval; want it kept, empty")
	}
	r.requireEqual(t, "after the record's deletion")
}

func membershipEventUpdateDelete(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	a, _ := r.login(t, r.present(t).Add(-time.Minute))
	b, _ := r.login(t, r.present(t).Add(time.Hour))
	if err := r.logins.ExpirePending(ctx, r.present(t)); err != nil {
		t.Fatal(err)
	}
	r.requireEqual(t, "after the sweep's expired event")
	r.exec(t, `update credential_request_events set event='revoked' where record_id=$1`, a)
	r.requireEqual(t, "after the terminal event became a nonterminal one")
	r.exec(t, `update credential_request_events set event='denied' where record_id=$1`, a)
	r.requireEqual(t, "after the nonterminal event became a denial")
	r.exec(t, `update credential_request_events set record_id=$2 where record_id=$1`, a, b)
	r.requireEqual(t, "after the denial moved to another record")
	r.exec(t, `delete from credential_request_events where record_id=$1`, b)
	r.requireEqual(t, "after the terminal event's deletion")
}

func membershipDismissalUpdateDelete(t *testing.T, r *membershipRig) {
	a, _ := r.login(t, r.present(t).Add(-time.Minute))
	b, _ := r.login(t, r.present(t).Add(-time.Minute))
	secret := r.ask(t, r.pastDeadlineAt(t))
	r.dismiss(t, r.m, a)
	r.dismiss(t, r.m, *secret.RecordID)
	r.requireEqual(t, "after two dismissals")
	r.exec(t, `update credential_request_dismissals set record_id=$2 where record_id=$1`, a, b)
	r.requireEqual(t, "after a dismissal moved to another record")
	r.exec(t, `update credential_request_dismissals set dismissed_by='broker' where record_id=$1`, *secret.RecordID)
	r.requireEqual(t, "after a dismissal's other column changed")
	r.exec(t, `delete from credential_request_dismissals where record_id=$1`, b)
	r.exec(t, `delete from credential_request_dismissals where record_id=$1`, *secret.RecordID)
	r.requireEqual(t, "after both dismissals' deletion")
}

func membershipMigrationsAndMaintenanceSQL(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	membershipMigrationTwentySixHistory(t, r)

	// 0033's backfill dismisses what the sweep had already taken out of the lists. Its file, like
	// 0026's, ran before membership existed, but its two data statements still find their targets
	// among the final schema's expired and cancelled records. So each is replayed here, after the
	// cutover, on records no one has dismissed yet, and must dismiss at least one of them; its
	// create table and foreign key, which the migrate already applied, are not replayed.
	expired := r.ask(t, r.pastDeadlineAt(t))
	late := r.ask(t, r.pastDeadlineAt(t))
	if err := r.m.Cancel(ctx, late.ID, r.requestEnrollment(t, late.ID)); err != nil {
		t.Fatalf("cancel after the deadline: %v", err)
	}
	if n, err := r.m.ExpirePending(ctx, r.present(t)); err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v; want one", n, err)
	}
	login, _ := r.login(t, r.present(t).Add(-time.Minute))
	if err := r.logins.ExpirePending(ctx, r.present(t)); err != nil {
		t.Fatal(err)
	}
	r.ask(t, r.pastDeadlineAt(t)) // overdue and still pending: 0033 leaves it listed
	ended := []string{*expired.RecordID, *late.RecordID, login}
	if n := r.count(t, `select count(*) from credential_request_dismissals where record_id = any($1::text[])`, ended); n != 0 {
		t.Fatalf("%d of the three records the sweep had ended are dismissed before migration 0033's backfill; want none", n)
	}
	r.requireEqual(t, "before migration 0033's backfill")
	inserts := 0
	for _, statement := range pgmigrate.Statements(migrationSQL(t, "0033_credential_request_dismissals.up.sql")) {
		if !strings.HasPrefix(statement, "insert into credential_request_dismissals") {
			continue
		}
		inserts++
		tag, err := r.st.Pool.Exec(ctx, statement)
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("migration 0033's dismissal backfill %d dismissed %d records (%v); want at least one", inserts, tag.RowsAffected(), err)
		}
		t.Logf("migration 0033 dismissal backfill %d: RowsAffected=%d", inserts, tag.RowsAffected())
		r.requireEqual(t, fmt.Sprintf("after migration 0033's dismissal backfill %d", inserts))
	}
	if inserts != 2 {
		t.Fatalf("migration 0033 holds %d dismissal backfills; want its two", inserts)
	}
	if n := r.count(t, `select count(*) from credential_request_dismissals where record_id = any($1::text[])`, ended); n != 3 {
		t.Fatalf("migration 0033's backfill dismissed %d of the three records the sweep had ended; want all three", n)
	}

	// The maintenance SQL of packages/envoy/scripts/judge-check.sh: forge_judged_approval writes
	// the record's approved event and then moves the request, in one transaction, and a control
	// rewrites a decided request's decided_by.
	forged := r.ask(t, time.Time{})
	if err := pgx.BeginFunc(ctx, r.st.Pool, func(tx pgx.Tx) error {
		judge := record.JudgeActor(judgeModel)
		if _, err := tx.Exec(ctx, `insert into credential_request_events (record_id, event, login, actor) values ($1, 'approved', null, $2)`, *forged.RecordID, judge); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update requests set state='granted', decided_at=now(), decided_by=$2, pending_expires_at=null where id=$1`, forged.ID, judge)
		return err
	}); err != nil {
		t.Fatalf("forge_judged_approval: %v", err)
	}
	r.requireEqual(t, "after judge-check's forged approval")
	r.exec(t, `update requests set decided_by='someone-else@example.com' where id=$1`, forged.ID)
	r.requireEqual(t, "after judge-check's decided_by rewrite")
}

// membershipMigrationTwentySixHistory runs migration 0026 where it ran. Its file sorts before every
// membership migration, so it ran before the membership relations, triggers and initialization
// existed, and it never runs after the cutover: the kind check it narrows refuses every vm
// enrollment it retires. So it runs on a separate database that the real files brought to
// migration 0025, recorded as the runner records them (migrateThrough). That database holds what
// 0026 changes: a live vm enrollment, a live grant under it and a pending request linked to its
// immutable record, its deadline an hour ahead, beside a live session enrollment that 0026 leaves
// as it was. Store.MigrateAll then applies 0026, every later file and the membership
// initialization, as the explicit migrate command does. Each of 0026's effects is read on its
// own. Then the initialized generation must be activatable and every record must have its anchor,
// equal to its derivation, with the active entries equal to the non-empty anchors. A request
// cancelled before its deadline is on no list, so only its record's anchor shows that the
// initialization reached the record.
func membershipMigrationTwentySixHistory(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	// The reason 0026 writes on each request it cancels, in its decision, its audit row and its
	// record's cancelled event.
	const reason = "the requesting enrollment ended: the broker no longer enrols a VM"
	hist, err := store.Open(ctx, storetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hist.Close)
	migrations := migrateThrough(t, hist, 25)
	through := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version > 25 })
	type version struct {
		Version                 int64
		Name, Checksum, Applied string
	}
	// requireRecorded fails t unless broker_schema_migrations records exactly the first n files of
	// the set, in order, each under the identity the runner records and the checksum of its text.
	requireRecorded := func(label string, n int) {
		t.Helper()
		rows, err := hist.Pool.Query(ctx, `select version::bigint, name, checksum, applied_checksum from broker_schema_migrations order by version`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[version])
		if err != nil {
			t.Fatal(err)
		}
		ok := len(got) == n
		for i := 0; ok && i < n; i++ {
			id := migrations[i].RecordedIdentity()
			ok = got[i] == version{int64(migrations[i].Version), id.Name, id.Checksum, migrations[i].Checksum}
		}
		if !ok {
			t.Fatalf("migration 0026 history %s: broker_schema_migrations records %+v; want the set's first %d files under the identities the runner records", label, got, n)
		}
	}
	require := func(what, sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := hist.Pool.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("migration 0026 history: %s = %v (%v); want true", what, ok, err)
		}
	}

	// These are rows a broker at 0025 wrote, in that release's columns. The launcher credential and
	// both enrollments take the columns TestMigrationTwentySixRetiresVMEnrollmentsAndDropsTheKind
	// writes, the vm's thumbprint that of the key that signed its record's request. The record comes
	// before the request that links it, the order Create writes them in. The grant is under a
	// request of its own, decided at once, which links no record.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	credential, vm, session, request, granted, grant := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	h := &membershipRig{st: hist}
	deadline := h.present(t).Add(time.Hour).UTC().Truncate(time.Second)
	body := record.Body{
		Request:      signRequest(t, r.m, key, "asked from a vm", "DEEL_API_KEY"),
		Approver:     fixtureOperator,
		Enrollment:   record.Enrollment{Kind: "vm", RuntimeID: "vm-1"},
		RulesVersion: "rules-v1",
		ExpiresAt:    deadline,
	}
	recordID := body.ID()
	if err := pgx.BeginFunc(ctx, hist.Pool, func(tx pgx.Tx) error {
		for _, write := range []struct {
			sql  string
			args []any
		}{
			{`insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, subject, expires_at)
				values ($1, 'example-fleet', 'example-project/example-zone-a/example-vm-1', 'tp-launcher', '{}'::jsonb,
					'example-fleet@example-project.iam.gserviceaccount.com@example-project/example-zone-a/1', now() + interval '1 day')`, []any{credential}},
			{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
				values ($1, 'vm', 'vm-1', $2, $3, now() + interval '1 hour')`, []any{vm, thumbprint, credential}},
			{`insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
				values ($1, 'session', 'session-1', 'tp-session', $2, now() + interval '1 hour')`, []any{session, credential}},
			{`insert into credential_requests (id, body, kind, approver, enrollment_id, expires_at) values ($1, $2, 'agent_secret', $3, $4, $5)`,
				[]any{recordID, body.Canonical(), fixtureOperator, vm, deadline}},
			{`insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, pending_expires_at, record_id)
				values ($1, $2, 'asked from a vm', 'pending', $3, 'rules-v1', $4, $5)`, []any{request, vm, fixtureOperator, deadline, recordID}},
			{`insert into requests (id, enrollment_id, reason, state, rules_version, decided_at) values ($1, $2, 'granted to a vm', 'granted', 'rules-v1', now())`,
				[]any{granted, vm}},
			{`insert into grants (id, request_id, enrollment_id, expires_at) values ($1, $2, $3, now() + interval '1 hour')`, []any{grant, granted, vm}},
		} {
			if _, err := tx.Exec(ctx, write.sql, write.args...); err != nil {
				return fmt.Errorf("%s: %w", write.sql, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("migration 0026 history: write the rows of a broker at 0025: %v", err)
	}
	requireRecorded("at 0025", through)
	require("the database at 0025 holds a live vm enrollment with a live grant and a pending request, due in the future and linked to the only record, a live session enrollment, no event, no audit row and no membership relation",
		`select exists (select 1 from enrollments where id=$1 and kind='vm' and revoked_at is null)
			and exists (select 1 from grants where id=$2 and enrollment_id=$1 and revoked_at is null and expires_at>now())
			and exists (select 1 from requests where id=$3 and enrollment_id=$1 and state='pending' and record_id=$4 and pending_expires_at>now() and decided_at is null)
			and exists (select 1 from credential_requests where id=$4 and enrollment_id=$1) and (select count(*) from credential_requests)=1
			and exists (select 1 from enrollments where id=$5 and kind='session' and revoked_at is null)
			and not exists (select 1 from credential_request_events) and not exists (select 1 from audit)
			and to_regclass('pending_memberships') is null`, vm, grant, request, recordID, session)
	var control string
	if err := hist.Pool.QueryRow(ctx, `select to_jsonb(e)::text from enrollments e where id=$1`, session).Scan(&control); err != nil {
		t.Fatal(err)
	}

	report, err := hist.MigrateAll(ctx)
	if err != nil || !report.Ready {
		t.Fatalf("migration 0026 history: MigrateAll = %+v, %v; want every file after 0025 applied and the generation ready", report, err)
	}
	requireRecorded("after MigrateAll", len(migrations))
	require("0026 retired the vm enrollment: revoked, and a session from then on",
		`select kind='session' and revoked_at is not null from enrollments where id=$1`, vm)
	require("0026 revoked the vm enrollment's live grant, by the broker",
		`select revoked_at is not null and revoked_by='broker' from grants where id=$1`, grant)
	require("0026 cancelled the pending request, decided by the broker with its reason, its deadline and record kept",
		`select state='cancelled' and decided_at<pending_expires_at and decided_by='broker' and decision_detail=$2 and pending_expires_at=$3 and record_id=$4
			from requests where id=$1`, request, reason, deadline, recordID)
	require("0026 wrote the record's one cancelled event, by the broker with the reason",
		`select count(*)=1 and bool_and(record_id=$1 and event='cancelled' and actor='broker' and detail=$2 and login is null) from credential_request_events`, recordID, reason)
	require("0026 audited the request's cancellation and the enrollment's revocation, by the broker with their reasons, and nothing else",
		`select count(*)=2
			and count(*) filter (where kind='request.cancelled' and enrollment_id=$1 and request_id=$2 and actor='broker' and detail=jsonb_build_object('reason', $3::text))=1
			and count(*) filter (where kind='enrollment.revoked' and enrollment_id=$1 and request_id is null and actor='broker'
				and detail=jsonb_build_object('reason', 'the broker no longer enrols a VM'))=1
			from audit`, vm, request, reason)
	require("0026 left every field the session enrollment had at 0025 as it was",
		`select to_jsonb(e) @> $2::jsonb from enrollments e where id=$1`, session, control)

	h.requireActivated(t)
	h.requireAnchorsCurrent(t, "migration 0026 history")
	require("the cancelled request's record has its computed anchor, on no list, and no active entry",
		`select a.computed and coalesce(isempty(a.stored_pending), true) and coalesce(isempty(a.pending), true) and coalesce(isempty(a.expired), true)
			and not exists (select 1 from pending_membership_entries e where e.record_id=a.record_id)
			from pending_memberships a where a.record_id=$1`, recordID)
	var effects string
	if err := hist.Pool.QueryRow(ctx, `select jsonb_build_object('enrollments', (select jsonb_agg(to_jsonb(e) order by e.kind, e.revoked_at) from enrollments e),
		'grants', (select jsonb_agg(to_jsonb(g)) from grants g), 'requests', (select jsonb_agg(to_jsonb(q) order by q.state) from requests q),
		'events', (select jsonb_agg(to_jsonb(v)) from credential_request_events v), 'audit', (select jsonb_agg(to_jsonb(a) order by a.id) from audit a),
		'anchors', (select jsonb_agg(to_jsonb(m)) from pending_memberships m), 'entries', (select count(*) from pending_membership_entries))::text`).Scan(&effects); err != nil {
		t.Fatal(err)
	}
	t.Logf("migration 0026 history: MigrateAll = %+v; sources and membership after it: %s", report, effects)
}

func membershipRequestsThenTerminalEvent(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	rr := r.repeatableRead(t)
	// The decision updates the request and then inserts the record's terminal event in one
	// transaction. A dismissal of the same record commits after the decision's snapshot and before
	// its writes (testAdoptionHook runs in that window).
	for _, c := range []struct {
		name   string
		m      *Machine
		refuse bool
	}{{"READ COMMITTED", r.m, false}, {"REPEATABLE READ", rr, true}} {
		req := r.ask(t, time.Time{})
		c.m.testAdoptionHook = func() {
			r.exec(t, `insert into credential_request_dismissals (record_id, dismissed_by) values ($1, 'broker')`, *req.RecordID)
		}
		_, err := c.m.ApplyDecision(ctx, *req.RecordID, true, fixtureOperator)
		c.m.testAdoptionHook = nil
		if c.refuse {
			requireSerializationFailure(t, "a REPEATABLE READ decision whose snapshot predates the dismissal", err)
			if state := r.requestState(t, req.ID); state != "pending" {
				t.Fatalf("the refused decision left the request %s", state)
			}
		} else if err != nil {
			t.Fatalf("the decision beside the dismissal, %s: %v", c.name, err)
		}
		r.requireEqual(t, "a dismissal committed inside the decision's transaction, "+c.name)
	}
	// The other order: the decision commits both writes, then a writer whose snapshot predates
	// that commit writes the same record.
	for _, c := range []struct {
		name   string
		level  pgx.TxIsoLevel
		refuse bool
	}{{"READ COMMITTED", pgx.ReadCommitted, false}, {"REPEATABLE READ", pgx.RepeatableRead, true}} {
		req := r.ask(t, time.Time{})
		writer, err := r.st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: c.level})
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback(ctx)
		if _, err := writer.Exec(ctx, `select 1`); err != nil {
			t.Fatal(err)
		}
		if _, err := r.m.ApplyDecision(ctx, *req.RecordID, true, fixtureOperator); err != nil {
			t.Fatalf("approve: %v", err)
		}
		_, err = writer.Exec(ctx, `insert into credential_request_dismissals (record_id, dismissed_by) values ($1, 'broker')`, *req.RecordID)
		if c.refuse {
			requireSerializationFailure(t, "a REPEATABLE READ writer whose snapshot predates the decision", err)
			_ = writer.Rollback(ctx)
		} else if err != nil {
			t.Fatalf("the writer after the decision, %s: %v", c.name, err)
		} else if err := writer.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		r.requireEqual(t, "a writer after the decision's commit, "+c.name)
	}
	// The shared ending path writes the request and the record's event in one statement.
	req := r.ask(t, time.Time{})
	actor := "session:" + r.requestEnrollment(t, req.ID)
	if err := pgx.BeginFunc(ctx, r.st.Pool, func(tx pgx.Tx) error {
		_, err := store.EndPendingRequests(ctx, tx, store.RequestByID, req.ID,
			store.RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: "cancelled by the requesting session"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.requireEqual(t, "after the shared end path's one statement")
}

func membershipApplyDecisionGrant(t *testing.T, r *membershipRig) {
	req := r.ask(t, time.Time{})
	r.ask(t, time.Time{})
	r.requireEqual(t, "before the approval")
	if dec, err := r.m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator); err != nil || dec.State != "granted" {
		t.Fatalf("approve = %+v, %v; want granted", dec, err)
	}
	r.requireEqual(t, "after the approval")
}

func membershipApplyDecisionDeny(t *testing.T, r *membershipRig) {
	req := r.ask(t, time.Time{})
	r.ask(t, time.Time{})
	r.requireEqual(t, "before the denial")
	if dec, err := r.m.ApplyDecision(t.Context(), *req.RecordID, false, fixtureOperator); err != nil || dec.State != "denied" {
		t.Fatalf("deny = %+v, %v; want denied", dec, err)
	}
	r.requireEqual(t, "after the denial")
}

func membershipEndPendingRequestsIdempotentEvent(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	overdue := r.ask(t, r.pastDeadlineAt(t))
	if n, err := r.m.ExpirePending(ctx, r.present(t)); err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v; want one", n, err)
	}
	r.requireEqual(t, "after the sweep's expiry")
	revision := r.revision(t, *overdue.RecordID)
	if n, err := r.m.ExpirePending(ctx, r.present(t)); err != nil || n != 0 {
		t.Fatalf("a second ExpirePending = %d, %v; want none", n, err)
	}
	actor := "session:" + r.requestEnrollment(t, overdue.ID)
	if err := pgx.BeginFunc(ctx, r.st.Pool, func(tx pgx.Tx) error {
		ended, err := store.EndPendingRequests(ctx, tx, store.RequestByID, overdue.ID,
			store.RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: "cancelled by the requesting session"})
		if err == nil && len(ended) != 0 {
			err = fmt.Errorf("ended %v", ended)
		}
		return err
	}); err != nil {
		t.Fatalf("the shared end path on an ended request: %v", err)
	}
	if got, events := r.revision(t, *overdue.RecordID), r.count(t, `select count(*) from credential_request_events where record_id=$1`, *overdue.RecordID); got != revision || events != 1 {
		t.Fatalf("the repeated ends left the anchor at revision %d (was %d) and %d events; want both unchanged, one event", got, revision, events)
	}
	login, _ := r.login(t, r.present(t).Add(-time.Minute))
	if err := r.logins.ExpirePending(ctx, r.present(t)); err != nil {
		t.Fatal(err)
	}
	revision = r.revision(t, login)
	if err := r.logins.ExpirePending(ctx, r.present(t)); err != nil {
		t.Fatal(err)
	}
	if got := r.revision(t, login); got != revision {
		t.Fatalf("the login sweep's repeated ON CONFLICT insert moved its anchor from revision %d to %d", revision, got)
	}
	r.requireEqual(t, "after the repeated ends")
}

func membershipCancelBeforeDeadline(t *testing.T, r *membershipRig) {
	req := r.ask(t, time.Time{})
	r.requireEqual(t, "before the cancel")
	if err := r.m.Cancel(t.Context(), req.ID, r.requestEnrollment(t, req.ID)); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	r.requireEqual(t, "after a cancel before the deadline")
}

func membershipCancelAtOrAfterDeadline(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	late := r.ask(t, r.pastDeadlineAt(t))
	if err := r.m.Cancel(ctx, late.ID, r.requestEnrollment(t, late.ID)); err != nil {
		t.Fatalf("Cancel after the deadline: %v", err)
	}
	r.requireFamilies(t, "a cancel after the deadline", *late.RecordID, r.present(t), false, false, true)
	// The shared ending path with its decided_at at, and a microsecond before, the deadline.
	for _, c := range []struct {
		name    string
		early   time.Duration
		expired bool
	}{{"at the deadline", 0, true}, {"a microsecond before the deadline", time.Microsecond, false}} {
		deadline := r.present(t).Add(time.Hour).UTC()
		req := r.ask(t, deadline)
		decidedAt := deadline.Add(-c.early)
		actor := "session:" + r.requestEnrollment(t, req.ID)
		if err := pgx.BeginFunc(ctx, r.st.Pool, func(tx pgx.Tx) error {
			_, err := store.EndPendingRequests(ctx, tx, store.RequestByID, req.ID,
				store.RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, DecidedAt: &decidedAt, Detail: "cancelled by the requesting session"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r.requireFamilies(t, "a cancel "+c.name, *req.RecordID, r.present(t), false, false, c.expired)
	}
	r.requireEqual(t, "after cancels at and after the deadline")
}

func membershipCancelNullDeadline(t *testing.T, r *membershipRig) {
	enr, key := newEnrollment(t, r.st, "session", "null-deadline-box-"+t.Name(), new(fixtureOperator), nil)
	recordID, requestID := r.oldCreate(t, enr, key, nil, true)
	far := r.present(t).Add(1000 * 24 * time.Hour)
	r.requireFamilies(t, "a pending request with no deadline", recordID, far, true, true, false)
	r.requireEqual(t, "before the cancel of a request with no deadline")
	if err := r.m.Cancel(t.Context(), requestID, enr); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	r.requireFamilies(t, "a cancelled request with no deadline", recordID, far, false, false, false)
	r.requireEqual(t, "after the cancel of a request with no deadline")
}

func membershipDenyUndecidable(t *testing.T, r *membershipRig) {
	r.ask(t, time.Time{})
	r.ask(t, r.pastDeadlineAt(t))
	r.requireEqual(t, "before the sign-in-off sweep")
	r.m.SignInOff = true
	ended, err := r.m.denyUndecidable(t.Context(), r.present(t))
	r.m.SignInOff = false
	if err != nil || len(ended) != 2 {
		t.Fatalf("denyUndecidable = %v, %v; want both pending requests denied", ended, err)
	}
	r.requireEqual(t, "after the sign-in-off sweep's denials")
}

func membershipBrokerMovedEnd(t *testing.T, r *membershipRig) {
	enr, key := newEnrollment(t, r.st, "session", "moved-broker-box-"+t.Name(), new(fixtureOperator), nil)
	stale := askOfAnotherBroker(t, r.m, enr, key, "DEEL_API_KEY")
	r.requireEqual(t, "with a request signed for another broker")
	again, err := r.m.Create(t.Context(), enr, signRequest(t, r.m, key, "asked again", "DEEL_API_KEY"), "")
	if err != nil || again.State != "pending" {
		t.Fatalf("Create again = %+v, %v; want a new pending request", again, err)
	}
	requireEndedAsBrokerMoved(t, r.m, stale)
	r.requireEqual(t, "after Create ended the request signed for another broker")
}

func membershipEnrollmentEnd(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	revoked, lapsed := r.ask(t, time.Time{}), r.ask(t, time.Time{})
	r.requireEqual(t, "before the enrollments end")
	if err := r.enroll.Revoke(ctx, enroll.Credential{Operator: new(fixtureOperator)}, r.requestEnrollment(t, revoked.ID), "session ended"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	r.requireEqual(t, "after an enrollment's revoke")
	r.exec(t, `update enrollments set lease_expires_at = now() - interval '1 second' where id=$1`, r.requestEnrollment(t, lapsed.ID))
	if _, err := r.enroll.EndLapsed(ctx); err != nil {
		t.Fatalf("EndLapsed: %v", err)
	}
	for _, req := range []Request{revoked, lapsed} {
		if state := r.requestState(t, req.ID); state != "cancelled" {
			t.Fatalf("the ended enrollment's request %s is %s; want cancelled", req.ID, state)
		}
	}
	r.requireEqual(t, "after a lapsed enrollment's end")
}

func membershipLogJudgedHandover(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	plain := r.ask(t, time.Time{})
	held := r.askJudged(t)
	r.requireEqual(t, "while the judge holds a request")
	revision := r.revision(t, *plain.RecordID)
	if _, err := r.m.LogJudged(ctx, *plain.RecordID, judgeModel, map[string]any{"verdict": "deny", "error": "the model did not answer"}); err != nil {
		t.Fatalf("LogJudged of a request no judge holds: %v", err)
	}
	if got := r.revision(t, *plain.RecordID); got != revision {
		t.Fatalf("a verdict on a request no judge held moved its anchor from revision %d to %d", revision, got)
	}
	r.requireFamilies(t, "before the hand-over", *held.RecordID, r.present(t), false, false, false)
	handOver(t, r.m, *held.RecordID)
	r.requireFamilies(t, "after the hand-over", *held.RecordID, r.present(t), true, true, false)
	r.requireEqual(t, "after the hand-over")
}

func membershipDismissKeepsStoredPending(t *testing.T, r *membershipRig) {
	overdue := r.ask(t, r.pastDeadlineAt(t))
	login, _ := r.login(t, r.present(t).Add(-time.Minute))
	r.dismiss(t, r.m, *overdue.RecordID)
	r.dismiss(t, r.m, login)
	now := r.present(t)
	for _, id := range []string{*overdue.RecordID, login} {
		r.requireFamilies(t, "an unswept dismissed record", id, now, true, false, false)
	}
	r.requireEqual(t, "after dismissals of an unswept request and machine login")
}

func membershipLoginDeviceNoRequestsRow(t *testing.T, r *membershipRig) {
	login, _ := r.login(t, time.Time{})
	if n := r.count(t, `select count(*) from requests where record_id=$1`, login); n != 0 {
		t.Fatalf("LoginDevice wrote %d request rows; want none", n)
	}
	r.requireFamilies(t, "a machine login", login, r.present(t), true, true, false)
	r.requireEqual(t, "after LoginDevice")
}

func membershipMachineNonterminalEventIgnored(t *testing.T, r *membershipRig) {
	login, _ := r.login(t, time.Time{})
	revision := r.revision(t, login)
	// No writer of this tree writes one; the events table admits it and an older broker could.
	r.exec(t, `insert into credential_request_events (record_id, event, actor) values ($1, 'revoked', 'broker')`, login)
	r.exec(t, `update credential_request_events set actor='broker:maintenance' where record_id=$1`, login)
	if got := r.revision(t, login); got != revision {
		t.Fatalf("a nonterminal event moved the anchor from revision %d to %d", revision, got)
	}
	r.requireEqual(t, "after a nonterminal event and its update")
	r.exec(t, `delete from credential_request_events where record_id=$1`, login)
	if got := r.revision(t, login); got != revision {
		t.Fatalf("a nonterminal event's deletion moved the anchor from revision %d to %d", revision, got)
	}
	r.requireEqual(t, "after a nonterminal event's deletion")
}

func membershipExpirePending(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	// The sweep's Go clock is ahead of the database's: its committed expired event is expired
	// membership with no lower bound, though the database's clock has not reached the deadline.
	// The deadline is an hour past the database's present, and the sweep's clock two hours past it.
	now := r.present(t)
	ahead, _ := r.login(t, now.Add(time.Hour).UTC().Truncate(time.Second))
	if err := r.logins.ExpirePending(ctx, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	r.requireFamilies(t, "an expired event before the database's deadline", ahead, r.present(t), false, false, true)
	r.requireEqual(t, "after the sweep ahead of the database's clock")
	// Hold the first writer inside its AFTER trigger. The other writer then waits on the
	// uncommitted terminal event's unique-index entry. Exercise both actual commit orders.
	for _, expiryFirst := range []bool{false, true} {
		id, code := r.login(t, time.Time{})
		revision := r.revision(t, id)
		gate, err := r.st.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer gate.Rollback(ctx)
		if _, err := gate.Exec(ctx, `select record_id from pending_memberships where record_id=$1 for update`, id); err != nil {
			t.Fatal(err)
		}
		decided, swept := make(chan error, 1), make(chan error, 1)
		decide := func() {
			state, err := r.decideLogin(t, id, code, false)
			if err == nil && state != "denied" {
				err = fmt.Errorf("the denial answered state=%q", state)
			}
			decided <- err
		}
		// The login's deadline is LoginDevice's, off the process clock: the sweep runs far past it.
		sweep := func() { swept <- r.logins.ExpirePending(ctx, time.Now().Add(1000*time.Hour)) }
		if expiryFirst {
			go sweep()
		} else {
			go decide()
		}
		storetest.AwaitLockWaiters(t, r.clock, gate, 1)
		if expiryFirst {
			go decide()
		} else {
			go sweep()
		}
		storetest.AwaitLockWaiters(t, r.clock, gate, 2)
		if err := gate.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the racing machine sweep", swept); err != nil {
			t.Fatalf("ExpirePending(expiry first=%v): %v", expiryFirst, err)
		}
		err = testwait.Receive(t, "the racing machine decision", decided)
		if expiryFirst {
			if !errors.Is(err, machine.ErrLoginExpired) {
				t.Fatalf("the decision after the expiry = %v; want machine.ErrLoginExpired", err)
			}
		} else if err != nil {
			t.Fatalf("the decision before the expiry: %v", err)
		}
		if got := r.revision(t, id); got != revision+1 {
			t.Fatalf("the losing event insertion changed the anchor: revision was %d, is %d; want only the inserted event's increment", revision, got)
		}
		r.requireEqual(t, fmt.Sprintf("after the machine event race, expiry first=%v", expiryFirst))
	}
}

func membershipAdoptMoveHeldKeysUnchanged(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	session := "membership-adopt-" + uuid.NewString()
	from, key := r.sessionEnrollment(t, session)
	req, err := r.m.Create(ctx, from, signRequest(t, r.m, key, "asked before the move", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v", req, err)
	}
	keys := func() string {
		var s string
		if err := r.st.Pool.QueryRow(ctx, `select record_id || ' ' || approver || ' ' || created_at::text from pending_memberships where record_id=$1`, *req.RecordID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := keys()
	r.requireEqual(t, "before the adoption")
	to, _ := r.sessionEnrollment(t, session)
	if holder := r.requestEnrollment(t, req.ID); holder != to {
		t.Fatalf("the request hangs off %s after the adoption; want the adopting enrollment %s", holder, to)
	}
	if after := keys(); after != before {
		t.Fatalf("the adoption changed the anchor's keys from %q to %q", before, after)
	}
	r.requireEqual(t, "after the adoption")
}

func membershipSecretRecordWithoutRequest(t *testing.T, r *membershipRig) {
	enr, key := newEnrollment(t, r.st, "session", "record-alone-box-"+t.Name(), new(fixtureOperator), nil)
	recordID, _ := r.oldCreate(t, enr, key, nil, false)
	far := r.present(t).Add(1000 * 24 * time.Hour)
	for _, at := range []time.Time{r.present(t), far} {
		r.requireFamilies(t, "a secret record with no request row", recordID, at, false, false, false)
	}
	r.requireEqual(t, "after a secret record with no request row")
}

func membershipImmediatelyDecidedNoRecord(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	before := r.count(t, `select count(*) from pending_memberships`)
	enr, key := newEnrollment(t, r.st, "session", "decided-at-once-box-"+t.Name(), new(fixtureOperator), nil)
	granted, err := r.m.Create(ctx, enr, signRequest(t, r.m, key, "automatic", "AUTO_TOKEN"), "")
	if err != nil || granted.State != "granted" || granted.RecordID != nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted with no record", granted, err)
	}
	denied, err := r.m.Create(ctx, enr, signRequest(t, r.m, key, "need it", "DEEL_API_KEY", "SERVICE_KEY"), "")
	if err != nil || denied.State != "denied" || denied.RecordID != nil {
		t.Fatalf("Create(DEEL_API_KEY, SERVICE_KEY) = %+v, %v; want denied with no record", denied, err)
	}
	if after := r.count(t, `select count(*) from pending_memberships`); after != before {
		t.Fatalf("requests decided at once left %d anchors from %d; want none added", after, before)
	}
	r.requireEqual(t, "after requests decided at once")
}

func membershipDirectFixtureWrite(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	// The approved records the chain tampers below rewrite, decided before the judge holds the key,
	// under TestValuesRefusesAChainTheBrokerDidNotWrite's session-long default lifetime.
	sessionDefaultFixture(t, r.m)
	tampered, second := r.ask(t, time.Time{}), r.ask(t, time.Time{})
	for _, req := range []Request{tampered, second} {
		if _, err := r.m.ApplyDecision(ctx, *req.RecordID, true, fixtureOperator); err != nil {
			t.Fatalf("approve: %v", err)
		}
	}
	approvedLogin, code := r.login(t, time.Time{})
	if state, err := r.decideLogin(t, approvedLogin, code, true); err != nil || state != "issued" {
		t.Fatalf("approve the login = %q, %v; want issued", state, err)
	}
	for _, copyRecord := range []func(testing.TB, *store.Store, string) string{
		storetest.ForgeRequestSignature, storetest.CopyAsOtherKind,
	} {
		linked := r.ask(t, time.Time{})
		copyID := copyRecord(t, r.st, *linked.RecordID)
		r.exec(t, `update requests set record_id=$2 where id=$1`, linked.ID, copyID)
		r.requireEqual(t, "after a fixture reassigned the request's record link")
	}
	insertMachineLogin(t, r.m, fixtureOperator, "fixture-host", "FXTR-0001", r.present(t).Add(time.Hour))
	overdue := r.ask(t, time.Time{})
	pastDeadline(t, r.m, overdue.ID)
	cloned := r.ask(t, time.Time{})
	storetest.ClonePendingRecords(t, r.st, *cloned.RecordID, 4)
	held := r.askJudged(t)
	endHold(t, r.m, held.ID)
	r.requireEqual(t, "after the package's direct fixture writes")
	// TestValuesRefusesAChainTheBrokerDidNotWrite's tampers of an approved record: a body the
	// append-only guard was disabled to rewrite, and a second terminal event once the index that
	// refuses one is dropped. Neither changes what the request row says of the record.
	storetest.Exec(
		`alter table credential_requests disable trigger credential_requests_no_update`,
		`update credential_requests set body = replace(body, 'lifetime_seconds: -', 'lifetime_seconds: 43200')
			where id=$1 and body like '%lifetime_seconds: -%'`,
	)(t, r.st, *tampered.RecordID)
	storetest.Exec(
		`drop index credential_request_decision`,
		`insert into credential_request_events (record_id, event, login, actor) values ($1, 'denied', 'sami@example.com', 'human:sami@example.com')`,
	)(t, r.st, *second.RecordID)
	r.requireEqual(t, "after the chain tampers")

	// TestChainVerificationRefusesADecisionTheBrokerDidNotWrite's tamper of an approved machine
	// login: a second terminal event beside its approval, the decision index already dropped. The
	// write succeeds, the anchor gives the login no family, and the comparisons hold the index to
	// the complete statements wherever they answer (requireRefusedForMultipleTerminal).
	revision := r.revision(t, approvedLogin)
	storetest.Exec(
		`insert into credential_request_events (record_id, event, login, actor) values ($1, 'denied', 'sami@example.com', 'human:sami@example.com')`,
	)(t, r.st, approvedLogin)
	r.multipleTerminal = approvedLogin
	if got := r.revision(t, approvedLogin); got <= revision {
		t.Fatalf("the second terminal event left the login's anchor at revision %d (was %d); want it maintained", got, revision)
	}
	for _, at := range []time.Time{r.present(t), r.present(t).Add(1000 * 24 * time.Hour)} {
		r.requireFamilies(t, "a machine login with two terminal events", approvedLogin, at, false, false, false)
	}
	r.requireEqual(t, "after a machine login's second terminal event")
	// The explicit runner refuses to activate a new generation over that source multiplicity, as
	// it refuses a record with more than one request row.
	r.exec(t, `create or replace function pending_membership_version() returns bigint language sql immutable as 'select 3::bigint'`)
	report, err := r.st.MigrateAll(ctx)
	if err == nil || report.Ready || report.FailingStage != "reconciliation" || !strings.Contains(err.Error(), "and 1 machine-login terminal-event multiplicities") {
		t.Fatalf("MigrateAll over a machine login with two terminal events = %+v, %v; want reconciliation to refuse its multiplicity", report, err)
	}
	var ready bool
	if err := r.st.Pool.QueryRow(ctx, `select ready from pending_membership_generations where generation=3`).Scan(&ready); err != nil || ready {
		t.Fatalf("the refused generation is ready=%v (%v); want not ready", ready, err)
	}
	// Removing the extra event repairs the source, and the rerun activates the generation.
	r.exec(t, `delete from credential_request_events where record_id=$1 and event='denied'`, approvedLogin)
	r.multipleTerminal = ""
	r.migrate(t)
	r.requireActivated(t)
	r.requireEqual(t, "after the extra terminal event's removal and the activated rerun")
}

func membershipRestart(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	pending := r.ask(t, time.Time{})
	overdue := r.ask(t, r.pastDeadlineAt(t))
	login, _ := r.login(t, time.Time{})
	r.requireEqual(t, "before the interrupted migrate")
	r.newGeneration(t, 3)
	// The serving boot leaves the incomplete generation as it is.
	before := r.snapshot(t)
	if err := r.st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if after := r.snapshot(t); after != before {
		t.Fatalf("the serving boot changed the incomplete generation: %s, then %s", before, after)
	}
	// Writers keep maintaining membership while the generation is incomplete.
	r.ask(t, time.Time{})
	if err := r.m.Cancel(ctx, pending.ID, r.requestEnrollment(t, pending.ID)); err != nil {
		t.Fatal(err)
	}
	r.dismiss(t, r.m, *overdue.RecordID)
	if _, err := r.decideLogin(t, login, r.loginCode(t, login), false); err != nil {
		t.Fatal(err)
	}
	r.migrate(t)
	r.requireEqual(t, "after the restarted migrate completed")
	before = r.snapshot(t)
	r.migrate(t)
	if after := r.snapshot(t); after != before {
		t.Fatal("a completed generation's rerun wrote again")
	}
	r.ask(t, time.Time{})
	r.requireEqual(t, "after a write once the restarted migrate completed")
}

// loginCode is a machine login's user code.
func (r *membershipRig) loginCode(t *testing.T, id string) string {
	t.Helper()
	var code string
	if err := r.st.Pool.QueryRow(t.Context(), `select code from credential_requests where id=$1`, id).Scan(&code); err != nil {
		t.Fatal(err)
	}
	return code
}

func membershipInitializedReaderActivation(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	// Every store test database starts on the explicit runner's completed generation.
	r.requireActivated(t)
	r.ask(t, time.Time{})
	r.ask(t, r.pastDeadlineAt(t))
	r.askJudged(t)
	r.login(t, time.Time{})
	r.requireEqual(t, "on the initialized generation")
	// A new generation is not activatable until its run completes.
	r.newGeneration(t, 3)
	var ready bool
	if err := r.st.Pool.QueryRow(ctx, `select ready from pending_membership_generations where generation=3`).Scan(&ready); err != nil || ready {
		t.Fatalf("the interrupted generation is ready=%v (%v); want not ready", ready, err)
	}
	r.dismiss(t, r.m, *r.ask(t, r.pastDeadlineAt(t)).RecordID)
	// The login's deadline is LoginDevice's, off the process clock: the sweep runs far past it.
	if err := r.logins.ExpirePending(ctx, time.Now().Add(1000*time.Hour)); err != nil {
		t.Fatal(err)
	}
	r.migrate(t)
	r.requireActivated(t)
	r.requireEqual(t, "at the new generation's activation")
}

func membershipActiveLifetime(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	held := r.askJudged(t)
	if n := r.count(t, `select count(*) from pending_membership_entries
		where record_id=$1 and lower(stored_pending)>now() and not isempty(stored_pending)`, *held.RecordID); n != 1 {
		t.Fatal("a future judge-held interval must remain active before it is eligible")
	}
	r.requireEqual(t, "with a future held interval")
	req := r.ask(t, time.Time{})
	id := *req.RecordID
	revision := r.revision(t, id)
	before := r.snapshot(t)
	tx, err := r.st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update requests set state='denied' where id=$1`, req.ID); err != nil {
		t.Fatal(err)
	}
	var active bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from pending_membership_entries where record_id=$1)`, id).Scan(&active); err != nil || active {
		t.Fatalf("all-empty anchor retained an active entry inside the ending transaction: active=%v error=%v", active, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := r.snapshot(t); after != before || r.requestState(t, req.ID) != "pending" {
		t.Fatal("rollback did not restore the source, anchor and active entry together")
	}
	r.exec(t, `update requests set state='denied' where id=$1`, req.ID)
	if n := r.count(t, `select count(*) from pending_memberships a where record_id=$1 and computed
		and revision>$2 and stored_pending is null and pending is null and expired is null
		and not exists(select 1 from pending_membership_entries e where e.record_id=a.record_id)`, id, revision); n != 1 {
		t.Fatal("ending the final family must remove only the active entry, retaining its versioned anchor")
	}
	r.requireEqual(t, "after active deletion")
	r.exec(t, `update requests set state='pending' where id=$1`, req.ID)
	r.requireEqual(t, "after active reinsertion")
	if n := r.count(t, `select count(*) from pending_membership_entries where record_id=$1`, id); n != 1 {
		t.Fatal("a reappearing family did not reinsert exactly one active entry")
	}
}

func membershipActiveDeleteRightsRollback(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	req := r.ask(t, time.Time{})
	role := "membership_writer_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	r.exec(t, `create role `+role+`; grant `+role+` to current_user`)
	t.Cleanup(func() {
		if _, err := r.st.Pool.Exec(context.Background(), `drop owned by `+role+`; drop role `+role); err != nil {
			t.Errorf("drop restricted test role %s: %v", role, err)
		}
	})
	var schema string
	if err := r.st.Pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `grant usage on schema `+pgx.Identifier{schema}.Sanitize()+` to `+role+`;
		grant select on credential_requests,requests,credential_request_events,credential_request_dismissals,pending_membership_generations to `+role+`;
		grant update on requests to `+role+`;
		grant select,insert,update on pending_memberships,pending_membership_entries to `+role+`;
		grant execute on function pending_membership_require_tracking(),pending_membership_refresh(text),pending_membership_derive(text[]) to `+role)
	var anchorDelete, activeDelete, markerWrite bool
	if err := r.st.Pool.QueryRow(ctx, `select has_table_privilege($1,'pending_memberships','DELETE'),
		has_table_privilege($1,'pending_membership_entries','DELETE'),
		has_table_privilege($1,'pending_membership_generations','UPDATE')`, role).Scan(&anchorDelete, &activeDelete, &markerWrite); err != nil || anchorDelete || activeDelete || markerWrite {
		t.Fatalf("restricted writer rights: anchor DELETE=%v active DELETE=%v marker UPDATE=%v error=%v", anchorDelete, activeDelete, markerWrite, err)
	}
	end := func() error {
		return pgx.BeginTxFunc(ctx, r.st.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role `+role); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update requests set state='denied' where id=$1`, req.ID)
			return err
		})
	}
	before := r.snapshot(t)
	var refused *pgconn.PgError
	if err := end(); !errors.As(err, &refused) || refused.Code != "42501" || !strings.Contains(refused.Message, "pending_membership_entries") {
		t.Fatalf("ending without active DELETE returned %v, want SQLSTATE 42501 on pending_membership_entries", err)
	}
	if after := r.snapshot(t); after != before || r.requestState(t, req.ID) != "pending" {
		t.Fatal("missing active DELETE did not roll back source, anchor and active changes together")
	}
	r.exec(t, `grant delete on pending_membership_entries to `+role)
	if err := end(); err != nil {
		t.Fatalf("ending with only the missing inventoried active DELETE restored: %v", err)
	}
	if n := r.count(t, `select count(*) from pending_membership_entries where record_id=$1`, *req.RecordID); n != 0 {
		t.Fatal("the authorized ending retained an all-empty active entry")
	}
	r.requireEqual(t, "after the restricted writer's committed ending")
}

// Until the split activates, a fresh boot's explicit page is refused for the generation this build
// reads and reads no list, while the complete in-process reader keeps the complete membership.
func TestPendingMembershipFreshBootRefusesPagesUntilSplitActivation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := store.Open(ctx, storetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var bootstrapped bool
	if err := st.Pool.QueryRow(ctx, `select to_regclass('pending_memberships') is not null and to_regclass('pending_membership_entries') is not null
		and exists(select 1 from pending_membership_generations where generation=pending_membership_version() and not ready)`).Scan(&bootstrapped); err != nil || !bootstrapped {
		t.Fatalf("fresh boot must create both membership relations and the incomplete current generation before its first concurrent-index file: created=%v error=%v", bootstrapped, err)
	}
	m, _, _, _ := newAppFixtureOn(t, st)
	first := newSecretRequest(t, m, "fresh-split-request")
	want := storetest.ClonePendingRecords(t, st, *first.RecordID, 251)
	logged, registry := &logtest.Recorder{}, metrics.New()
	m.Log = slog.New(logged)
	m.PendingGenerationUnready = NewPendingGenerationUnready(registry)
	for attempt := range 2 {
		// A second serving boot before explicit migrate leaves the generation unready.
		if attempt != 0 {
			if err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
		}
		page, next, err := m.PendingPageForApprover(ctx, fixtureOperator, PendingStates{}, 100, "")
		var notReady PendingGenerationNotReady
		if !errors.As(err, &notReady) || notReady.Generation != store.PendingMembershipGeneration || page != nil || next != "" {
			t.Fatalf("unready attempt %d: rows=%d next=%q error=%v, want PendingGenerationNotReady for generation %d with no page or continuation", attempt, len(page), next, err, store.PendingMembershipGeneration)
		}
		complete, err := m.PendingForApprover(ctx, fixtureOperator, PendingStates{})
		if err != nil || len(complete) != len(want) {
			t.Fatalf("unready attempt %d: complete reader rows=%d error=%v, want complete 251 rows", attempt, len(complete), err)
		}
		got := make([]string, len(complete))
		for i, row := range complete {
			got[i] = row.RecordID
		}
		slices.Sort(got)
		if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Fatal("unready generation changed complete membership")
		}
	}
	if records := logged.Records(); len(records) != 2 || records[0].Level != slog.LevelWarn || records[1].Level != slog.LevelWarn {
		t.Fatalf("unready refusal WARN records=%v, want one per refused page", records)
	}
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), "broker_pending_generation_unready_total{generation=\"2\"} 2\n") {
		t.Fatalf("unready refusal did not count the reader's unready generation: %s", scrape.Body.String())
	}
	if report, err := st.MigrateAll(ctx); err != nil || !report.Ready || report.Generation != 2 {
		t.Fatalf("split initialization report=%+v error=%v", report, err)
	}
	page, next, err := m.PendingPageForApprover(ctx, fixtureOperator, PendingStates{}, 100, "")
	if err != nil || len(page) != 100 || next == "" {
		t.Fatalf("same machine after activation: rows=%d next=%q error=%v", len(page), next, err)
	}
	for i, row := range page {
		if row.RecordID != want[i] {
			t.Fatalf("activated row %d=%s, want %s", i, row.RecordID, want[i])
		}
	}
	if len(logged.Records()) != 2 {
		t.Fatal("the initialized reader logged another refusal")
	}
}

// A fresh serving boot's explicit read of an empty list sends only its read-only transaction and the
// one selection that reads the generation guard, and is refused: no readiness or schema query, no
// loading and no legacy complete statement. After the explicit phase the same Machine's read sends
// that selection alone and ends the empty list with an empty continuation.
func TestPendingMembershipFreshBootEmptyAnswersSendNoExtraStatement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := store.Open(ctx, storetest.DatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	m, _, _, _ := newAppFixtureOn(t, st)
	m.Log = slog.New(&logtest.Recorder{})
	read := func(label string, states PendingStates) ([]PendingSummary, string, error) {
		t.Helper()
		trace := &accountingTracer{active: map[uint32]bool{}}
		restore := accountingTracePool(t, m, "default", trace)
		rows, next, err := m.PendingPageForApprover(ctx, fixtureOperator, states, 100, "")
		sent := trace.take()
		restore()
		got := make([]string, len(sent))
		for i, s := range sent {
			got[i] = s.SQL
		}
		want := []string{"begin", pendingSelections[pendingSelectionShape{states: states}], "commit"}
		same := len(got) == len(want)
		for i := 0; same && i < len(want); i++ {
			same = got[i] == want[i] || i == 0 && strings.HasPrefix(got[i], "begin ")
		}
		if !same {
			t.Fatalf("%s sent %q, want %q", label, got, want)
		}
		return rows, next, err
	}
	for _, list := range accountingLists {
		rows, next, err := read(list.name+" before activation", list.states)
		var notReady PendingGenerationNotReady
		if !errors.As(err, &notReady) || notReady.Generation != store.PendingMembershipGeneration || rows != nil || next != "" {
			t.Fatalf("%s before activation: rows=%d next=%q error=%v, want PendingGenerationNotReady with no page or continuation", list.name, len(rows), next, err)
		}
	}
	if report, err := st.MigrateAll(ctx); err != nil || !report.Ready || report.Generation != 2 {
		t.Fatalf("split initialization report=%+v error=%v", report, err)
	}
	for _, list := range accountingLists {
		if rows, next, err := read(list.name+" after activation", list.states); err != nil || len(rows) != 0 || next != "" {
			t.Fatalf("%s after activation: rows=%d next=%q error=%v, want an empty terminal page", list.name, len(rows), next, err)
		}
	}
}

func membershipReadyMissingActiveSchema(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	req := r.ask(t, time.Time{})
	logged := &logtest.Recorder{}
	r.m.Log = slog.New(logged)
	r.exec(t, `alter table pending_membership_entries rename to missing_active_entries`)
	page, next, err := r.m.PendingPageForApprover(ctx, fixtureOperator, PendingStates{}, 100, "")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42P01" || page != nil || next != "" {
		t.Fatalf("ready generation with missing active schema returned rows=%d next=%q error=%v; want SQLSTATE 42P01 with no page, cursor or refusal", len(page), next, err)
	}
	if len(logged.Records()) != 0 {
		t.Fatal("missing schema in a completed generation was mislabeled as an unready refusal")
	}
	r.exec(t, `alter table missing_active_entries rename to pending_membership_entries`)
	page, next, err = r.m.PendingPageForApprover(ctx, fixtureOperator, PendingStates{}, 100, "")
	if err != nil || len(page) != 1 || page[0].RecordID != *req.RecordID || next != "" {
		t.Fatalf("restored ready generation returned rows=%d next=%q error=%v", len(page), next, err)
	}
}

func membershipCurrentGenerationUnready(t *testing.T, r *membershipRig) {
	ctx := t.Context()
	req := r.ask(t, time.Time{})
	logged := &logtest.Recorder{}
	r.m.Log = slog.New(logged)
	r.exec(t, `insert into pending_membership_generations(generation,seed_trigger_installed,seed_complete,tracking_active,reconciled,ready,completed_at)
			values(1,true,true,true,true,true,now());
		update pending_membership_generations set ready=false where generation=2;
		update pending_membership_entries set stored_pending=null`)
	page, next, err := r.m.PendingPageForApprover(ctx, fixtureOperator, PendingStates{}, 100, "")
	var notReady PendingGenerationNotReady
	if !errors.As(err, &notReady) || notReady.Generation != store.PendingMembershipGeneration || page != nil || next != "" {
		t.Fatalf("current generation 2 unready with old ready 1 returned rows=%d next=%q error=%v; want PendingGenerationNotReady for generation %d", len(page), next, err, store.PendingMembershipGeneration)
	}
	complete, err := r.m.PendingForApprover(ctx, fixtureOperator, PendingStates{})
	if err != nil || len(complete) != 1 || complete[0].RecordID != *req.RecordID {
		t.Fatalf("current generation 2 unready: complete reader rows=%d error=%v; want the one request", len(complete), err)
	}
	records := logged.Records()
	if len(records) != 1 || records[0].Level != slog.LevelWarn {
		t.Fatalf("current-generation refusal WARN records=%v", records)
	}
	r.exec(t, `select pending_membership_refresh($1)`, *req.RecordID)
	r.migrate(t)
	page, next, err = r.m.PendingPageForApprover(ctx, fixtureOperator, PendingStates{}, 100, "")
	if err != nil || len(page) != 1 || page[0].RecordID != *req.RecordID || next != "" {
		t.Fatalf("same machine after real generation 2 activation returned rows=%d next=%q error=%v", len(page), next, err)
	}
	if len(logged.Records()) != 1 {
		t.Fatal("real generation 2 activation kept refusing")
	}
}
