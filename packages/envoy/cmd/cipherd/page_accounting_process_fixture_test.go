//go:build hotreadsprocess

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Direct clients and capture use the stack's database without pgxpool-only keys
// or TLS. Keep every other query pair's bytes, since pgx reads '+' literally.
// A nonempty name replaces application_name, the name pg_stat_activity shows for
// each connection: the visibility stand counts only page-accounting-reader's
// open transactions, so the oracle connects under a name of its own.
func pageAccountingDSN(t testing.TB, dsn, name string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid owned broker database URL")
	}
	// Leave other hosts unchanged so capture still refuses non-loopback targets.
	if u.Hostname() == "localhost" {
		host := "127.0.0.1"
		if port := u.Port(); port != "" {
			host = net.JoinHostPort(host, port)
		}
		u.Host = host
	}
	var kept []string
	for _, pair := range strings.Split(u.RawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		key, _ = url.PathUnescape(key)
		if pair != "" && !strings.HasPrefix(key, "pool_") && key != "sslmode" && (name == "" || key != "application_name") {
			kept = append(kept, pair)
		}
	}
	if name != "" {
		kept = append(kept, "application_name="+url.QueryEscape(name))
	}
	u.RawQuery = strings.Join(append(kept, "sslmode=disable"), "&")
	return u.String()
}

func TestPageAccountingDSN(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, host, want string
	}{
		{"localhost_port", "localhost:5433", "127.0.0.1:5433"},
		{"localhost_default_port", "localhost", "127.0.0.1"},
		{"loopback_ipv4", "127.0.0.2:5433", "127.0.0.2:5433"},
		{"loopback_ipv6", "[::1]:5433", "[::1]:5433"},
		{"non_loopback_dns", "postgres.internal.example:5433", "postgres.internal.example:5433"},
		{"non_loopback_ipv4", "192.0.2.10:5433", "192.0.2.10:5433"},
		{"non_loopback_ipv6", "[2001:db8::10]:5433", "[2001:db8::10]:5433"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const retained = "application_name=page-accounting&options=-c%20statement_timeout%3D5000"
			dsn := "postgres://broker:password@" + row.host + "/owned?" + retained + "&pool_max_conns=4&pool_max_conns=8&pool_min_conns=1&pool_max_conn_lifetime=1m&po%6Fl_future_setting=1&sslmode=require"
			want := "postgres://broker:password@" + row.want + "/owned?" + retained + "&sslmode=disable"
			if got := pageAccountingDSN(t, dsn, ""); got != want {
				t.Fatalf("normalized fixture DSN=%q want %q", got, want)
			}
		})
	}
	t.Run("default_sslmode", func(t *testing.T) {
		const dsn = "postgres://broker@localhost/owned"
		const want = "postgres://broker@127.0.0.1/owned?sslmode=disable"
		if got := pageAccountingDSN(t, dsn, ""); got != want {
			t.Fatalf("normalized fixture DSN=%q want %q", got, want)
		}
	})
	t.Run("application_name_replaced", func(t *testing.T) {
		const dsn = "postgres://broker@localhost:5433/owned?application_name=page-accounting&options=-c%20statement_timeout%3D5000&pool_max_conns=4"
		const want = "postgres://broker@127.0.0.1:5433/owned?options=-c%20statement_timeout%3D5000&application_name=page-accounting-oracle&sslmode=disable"
		if got := pageAccountingDSN(t, dsn, "page-accounting-oracle"); got != want {
			t.Fatalf("named fixture DSN=%q want %q", got, want)
		}
	})
}

var pageAccountingRelations = []string{"pending_memberships", "pending_membership_entries", "pending_membership_generations", "credential_requests", "requests", "request_secrets", "enrollments", "launcher_credentials", "credential_request_events", "credential_request_dismissals", "grants"}

func (s *pageAccountingSuite) configure(t *testing.T) {
	t.Helper()
	s.secrets = filepath.Join(t.TempDir(), "page-secrets.json")
	var source struct {
		Secrets []memory.Secret `json:"secrets"`
	}
	pendingReadJSON(t, s.stack.brokerEnv["BROKER_MEMORY_SECRETS_FILE"], &source)
	extra := []memory.Secret{
		policytest.TypeSecret("APP_KEY", "alice@example.com", policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.Secret("HIDDEN_KEY", "hidden-viewer@example.com", policy.TierHuman, "synthetic"),
		policytest.Secret("TERMINAL_KEY", "terminal-viewer@example.com", policy.TierHuman, "synthetic"),
		policytest.Secret("BOUNDARY_KEY", "boundary-viewer@example.com", policy.TierHuman, "synthetic"),
	}
	// The normal stack has a secrets prefix; fixture secrets use that exact prefix.
	prefix := s.stack.brokerEnv["BROKER_SECRETS_PREFIX"]
	for i := range extra {
		extra[i].Name = prefix + strings.TrimPrefix(extra[i].Name, policytest.Prefix)
	}
	source.Secrets = append(source.Secrets, extra...)
	pendingJSON(t, s.secrets, source)
	s.profiles = filepath.Join(t.TempDir(), "page-profiles.json")
	if err := os.WriteFile(s.profiles, []byte(policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))), 0600); err != nil {
		t.Fatal(err)
	}
	s.accessToken = filepath.Join(t.TempDir(), "project-access-token")
	if err := os.WriteFile(s.accessToken, []byte(s.access.Token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(s.access.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	visibility := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.visibilityActive.Load() {
			var open int
			database, err := url.Parse(s.dsn)
			if err != nil {
				s.visibilityOpen.Store(true)
				return
			}
			err = s.stack.store.Pool.QueryRow(r.Context(), `select count(*) from pg_stat_activity where datname=$1 and application_name='page-accounting-reader' and xact_start is not null and (query like '%with pending_generation as materialized%' or query like '%where cr.id = any(%' or query like 'begin isolation level repeatable read read only%')`, strings.TrimPrefix(database.Path, "/")).Scan(&open)
			s.visibilityChecks.Add(1)
			if err != nil || open != 0 {
				s.visibilityOpen.Store(true)
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(visibility.Close)
	s.accessURL = visibility.URL
	for _, table := range pageAccountingRelations {
		membershipSQL(t, s.db, "alter table "+table+" set (autovacuum_enabled=false)")
		var toast bool
		if s.db.QueryRow(t.Context(), `select reltoastrelid<>0 from pg_class where oid=to_regclass($1)`, table).Scan(&toast) != nil {
			t.Fatal("read fixture TOAST identity")
		}
		if toast {
			membershipSQL(t, s.db, "alter table "+table+" set (toast.autovacuum_enabled=false)")
		}
	}
}
func (s *pageAccountingSuite) ask(t *testing.T, secret, reason string, locations []string) (id, request, state string) {
	t.Helper()
	signed, err := record.Sign(s.pod.Key, s.public, record.SecretDetails([]string{secret}, locations), reason, "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, answer := s.signed(t, "POST", "/v1/requests", map[string]string{"request": signed})
	_ = json.Unmarshal(answer["record_id"], &id)
	_ = json.Unmarshal(answer["request_id"], &request)
	_ = json.Unmarshal(answer["state"], &state)
	if status != 200 {
		t.Fatalf("supported source body returned status=%d state=%s", status, state)
	}
	return
}
func (s *pageAccountingSuite) clone(t *testing.T, secret, reason string, count int) []string {
	t.Helper()
	id, _, state := s.ask(t, secret, reason, nil)
	if id == "" || state != "pending" {
		t.Fatal("authentic corpus seed did not pend")
	}
	ids := storetest.ClonePendingRecords(t, s.stack.store, id, count)
	membershipSQL(t, s.db, `update requests set state='cancelled',decided_at=now()where record_id=any($1::text[])`, ids)
	return ids
}
func (s *pageAccountingSuite) corpus(t *testing.T) {
	t.Helper()
	s.bodies(t)
	count := 251
	if s.e.smoke {
		count = 12
	}
	s.visible = s.clone(t, "DEMO_API_KEY", "visible timestamp ties", count)
	private := s.clone(t, "DEMO_API_KEY", "PRIV-1 private project", 12)
	group := s.clone(t, "TEAM_KEY", "group approval", 12)
	anyone := s.clone(t, "SHARED_KEY", "anyone approval", 12)
	s.anyoneIDs = anyone
	terminal := s.clone(t, "TERMINAL_KEY", "full terminal", 100)
	// Create the visible tail FIRST. A later private run is strictly newer than it.
	tail := s.clone(t, "HIDDEN_KEY", "visible tail", 1)
	s.hidden = s.clone(t, "HIDDEN_KEY", "PRIV-1 hidden prefix", 1000)
	boundary := s.clone(t, "BOUNDARY_KEY", "exact boundary", 2)
	s.writerID = boundary[0]
	if s.db.QueryRow(t.Context(), `select id::text from requests where record_id=$1`, s.writerID).Scan(&s.writerRequest) != nil {
		t.Fatal("missing writer request")
	}
	all := slices.Concat(s.bodyIDs, s.visible, private, group, terminal, tail, s.hidden, boundary)
	membershipSQL(t, s.db, `update requests set state='pending',decided_at=null,pending_expires_at=now()+interval '12 hours'where record_id=any($1::text[])`, all)
	// Distinctions on the same signed payload population, not artificial answers.
	if len(s.visible) >= 12 {
		membershipSQL(t, s.db, `update requests set pending_expires_at=now()-interval '1 hour'where record_id=any($1::text[])`, s.visible[:5])
		membershipSQL(t, s.db, `update requests set state='expired',pending_expires_at=now()-interval '1 hour',decided_at=now()where record_id=$1`, s.visible[5])
		membershipSQL(t, s.db, `update requests set state='cancelled',pending_expires_at=now()-interval '1 hour',decided_at=now()where record_id=$1`, s.visible[6])
		membershipSQL(t, s.db, `update requests set state='cancelled',pending_expires_at=now()+interval '1 hour',decided_at=now()where record_id=$1`, s.visible[7])
		membershipSQL(t, s.db, `update requests set judge_until=now()+interval '1 hour'where record_id=$1`, s.visible[8])
		membershipSQL(t, s.db, `insert into credential_request_dismissals(record_id,dismissed_by)values($1,'broker')`, s.visible[0])
		membershipSQL(t, s.db, `update requests set pending_expires_at=null where record_id=$1`, s.visible[9])
		membershipSQL(t, s.db, `update requests set created_at=(select applied_at from broker_schema_migrations where version=13)-interval '1 hour'where record_id=any($1::text[])`, s.visible[10:12])
	}
	if len(s.bodyIDs) > 1 {
		membershipSQL(t, s.db, `update requests set pending_expires_at=now()-interval '1 hour'where record_id=any($1::text[])`, s.bodyIDs[len(s.bodyIDs)/2:])
	}
	membershipSQL(t, s.db, `update requests set pending_expires_at=now()-interval '1 hour'where record_id=any($1::text[])`, private[6:])
	membershipSQL(t, s.db, `update enrollments set lease_expires_at=now()+interval '7 days'where id=$1`, s.pod.EnrollmentID)
	s.widenCorpusHorizons(t)
	membershipSQL(t, s.db, `create table page_accounting_source_checkpoint as select id,record_id,state,judge_until,pending_expires_at,decided_at,clock_timestamp() checkpoint_at,record_id=any($2::text[]) anyone,clock_timestamp()+interval '12 hours' anyone_deadline from requests where record_id=any($1::text[])`, slices.Concat(all, anyone), anyone)
	s.e.require(t, "corpus/hidden_1000_then_one_visible", len(s.hidden) == 1000 && len(tail) == 1)
	s.e.write(t, map[string]any{"kind": "corpus", "visible_ids": s.visible, "private_ids": private, "group_ids": group, "anyone_ids": anyone, "terminal_ids": terminal, "hidden_prefix_ids": s.hidden, "visible_tail_ids": tail, "body_ids": s.bodyIDs, "producer": "actual cipherd signed POST /v1/requests and storetest.ClonePendingRecords"})
}
func (s *pageAccountingSuite) bodies(t *testing.T) {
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
		hash := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "final-location-%03d", i)))
		locations[i] = fmt.Sprintf("https://github.com/ada/final-%03d-%s%s", i, hash, hash[:26])
	}
	type sample struct {
		class, reason string
		n             int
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
	controls := []sample{{"real_writer/four-byte-0", string(runes), 0}, {"real_writer/ascii-0", strings.Repeat("a", 400), 0}, {"real_writer/four-byte-100", string(runes), 100}, {"real_writer/ascii-100", strings.Repeat("a", 400), 100}}
	if s.e.smoke {
		samples = []sample{{"empty_reason_denial", "", 0}, {"ordinary", "small", 0}}
	}
	samples = append(samples, controls...)
	denied := 0
	for i, sample := range samples {
		id, request, state := s.ask(t, "APP_KEY", sample.reason, locations[:sample.n])
		if sample.reason == "" {
			if id != "" || state != "denied" {
				t.Fatal("empty reason was not refused")
			}
			denied++
		} else {
			if id == "" || state != "pending" {
				t.Fatal("supported body was not accepted")
			}
			s.bodyIDs = append(s.bodyIDs, id)
			status, _ := s.signed(t, "POST", "/v1/requests/"+request+"/cancel", nil)
			if status != 200 {
				t.Fatal("source body cancellation failed")
			}
		}
		s.e.write(t, map[string]any{"kind": "supported-body", "index": i, "class": sample.class, "reason_runes": utf8.RuneCountInString(sample.reason), "locations": sample.n, "record_id": id, "state": state})
	}
	if denied != 1 || !s.e.smoke && (len(samples) != 606 || len(s.bodyIDs) != 605) {
		t.Fatal("body population lost one of 602 inputs or four real-writer controls")
	}
	s.e.require(t, "corpus/body_602_and_four_real_writer_controls", s.e.smoke || len(samples) == 606 && len(s.bodyIDs) == 605)
}

// Isolate obstruction cost at 10x by keeping ordinary selected identities,
// timestamps, signatures, deadlines and bindings unchanged.
func (s *pageAccountingSuite) history(t *testing.T, factor int) {
	t.Helper()
	start := time.Now()
	count := 1000000
	obstructions := 100000
	if s.e.smoke {
		count = 100
		obstructions = 300
	}
	copies := 1
	if factor == 10 {
		copies = 9
	}
	storetest.BulkFixture(t, s.stack.store, func(tx pgx.Tx) error {
		if factor == 1 {
			_, err := tx.Exec(t.Context(), `create table page_accounting_enrollments as select row_number()over()i,id from enrollments;
 insert into page_accounting_enrollments select i,gen_random_uuid()from generate_series((select count(*)::int+1 from page_accounting_enrollments),$1::int)i;
 insert into enrollments(id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at)select h.id,'session','page-history-'||h.i,e.operator,h.id::text,e.launcher_credential_id,now()+interval '1 day'from page_accounting_enrollments h cross join(select * from enrollments limit 1)e where not exists(select 1 from enrollments x where x.id=h.id)`, pgx.QueryExecModeSimpleProtocol, map[bool]int{true: 10, false: 10000}[s.e.smoke])
			if err != nil {
				return err
			}
		}
		_, err := tx.Exec(t.Context(), `create temporary table page_history on commit drop as select g.i,gen_random_uuid()request_id,gen_random_uuid()grant_id,h.id enrollment_id from generate_series(1,$1::int)g(i) join page_accounting_enrollments h on h.i=1+((g.i-1)%(select count(*)from page_accounting_enrollments));
 insert into credential_requests(id,body,kind,approver,enrollment_id,created_at,expires_at)select replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'page decided history','agent_secret',case when i%10=0 then 'alice@example.com'else 'history@example.com'end,enrollment_id,now()-interval '2 days',now()-interval '1 day'from page_history;
 insert into requests(id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at)select request_id,enrollment_id,replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'historical','granted','v1',case when i%4=0 then 43200 else 900 end,case when i%4=0 then(select applied_at from broker_schema_migrations where version=13)-interval '1 hour'else now()-interval '1 day'end from page_history;
 insert into request_secrets(request_id,name,decision,source)select request_id,'HISTORY_KEY','automatic','memory'from page_history;
 insert into grants(id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by)select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',case when i%2=0 then now()end,case when i%2=0 then 'broker'end from page_history;
 insert into bulk_fixture_affected(record_id)select replace(request_id::text,'-','')||replace(grant_id::text,'-','')from page_history on conflict do nothing`, pgx.QueryExecModeSimpleProtocol, count*copies)
		if err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), `create temporary table page_obstructions on commit drop as select i,encode(sha256(('page-obstruction-'||$1::text||'-'||i)::bytea),'hex')id from generate_series(1,$2::int)i;
 insert into credential_requests(id,body,kind,approver,enrollment_id,created_at,expires_at)select h.id,'page dismissed history','agent_secret','alice@example.com',e.id,now()-interval '30 days',now()-interval '1 day'from page_obstructions h cross join(select id from enrollments limit 1)e;
 insert into requests(id,enrollment_id,record_id,reason,state,pending_expires_at,decided_at,rules_version,created_at)select gen_random_uuid(),cr.enrollment_id,cr.id,'historical','expired',now()-interval '2 days',now()-interval '1 day','v1',cr.created_at from page_obstructions h join credential_requests cr on cr.id=h.id;
 insert into credential_request_dismissals(record_id,dismissed_by)select id,'broker'from page_obstructions;
 insert into bulk_fixture_affected(record_id)select id from page_obstructions on conflict do nothing;
 with changed as(insert into credential_requests(id,body,kind,approver,created_at,expires_at)select encode(sha256(('page-other-'||$1::text||'-'||i)::bytea),'hex'),'other approver','launcher_credential','other@example.com',now()+i*interval '1 microsecond',now()+interval '1 day'from generate_series(1,$3::int)i returning id)
 insert into bulk_fixture_affected(record_id)select id from changed on conflict do nothing`, pgx.QueryExecModeSimpleProtocol, factor, obstructions*copies, 5000*copies)
		if err != nil {
			return err
		}
		if factor == 1 {
			_, err = tx.Exec(t.Context(), `with changed as(insert into credential_requests(id,body,kind,approver,created_at,expires_at)select encode(sha256(('page-interleaved-'||i)::bytea),'hex'),'unverifiable interleaved','launcher_credential','sparse-viewer@example.com',now()+i*interval '1 microsecond',now()+case when i%1000=0 then interval '-1 hour'else interval '1 day'end from generate_series(1,5000)i returning id)
 insert into bulk_fixture_affected(record_id)select id from changed on conflict do nothing`)
		} else if s.e.label == "changed_tenfold_stream" {
			err = s.addTenfoldRecord(t, tx)
		}
		return err
	})
	membershipSQL(t, s.db, "analyze "+strings.Join(pageAccountingRelations, ","))
	if factor == 1 {
		membershipSQL(t, s.db, `create table page_accounting_lease_intent as select id,lease_expires_at,revoked_at,dormant_since from enrollments;
create table page_accounting_launcher_intent as select id,expires_at,clock_timestamp() checkpoint_at from credential_requests where kind='launcher_credential'`)
	} else {
		membershipSQL(t, s.db, `insert into page_accounting_launcher_intent select id,expires_at,clock_timestamp() from credential_requests where kind='launcher_credential' and id not in(select id from page_accounting_launcher_intent)`)
	}
	counts := map[string]int64{}
	for _, table := range []string{"grants", "enrollments", "credential_requests", "pending_memberships", "pending_membership_entries", "credential_request_dismissals"} {
		var n int64
		if s.db.QueryRow(t.Context(), "select count(*)from "+table).Scan(&n) != nil {
			t.Fatal("read history counts")
		}
		counts[table] = n
	}
	if !s.e.smoke && (counts["grants"] < int64(1000000*factor) || counts["enrollments"] < 10000) {
		t.Fatal("required million-grant / 10000-enrollment corpus missing")
	}
	s.e.write(t, map[string]any{"kind": "history", "factor": factor, "counts": counts, "build_seconds": time.Since(start).Seconds()})
}

func (s *pageAccountingSuite) addTenfoldRecord(t *testing.T, tx pgx.Tx) error {
	t.Helper()
	first := s.visible[9]
	var canonical string
	if err := tx.QueryRow(t.Context(), `select body from credential_requests where id=$1`, first).Scan(&canonical); err != nil {
		return err
	}
	body, err := record.ParseBody(canonical)
	if err != nil {
		return err
	}
	body.Enrollment.RuntimeID = "page-accounting-changed-tenfold-stream"
	s.changedRecord = body.ID()
	tag, err := tx.Exec(t.Context(), `insert into credential_requests(id,body,kind,approver,enrollment_id,expires_at,created_at,notify)
 select $2,$3,kind,approver,enrollment_id,expires_at,created_at,notify from credential_requests where id=$1;
 insert into requests(id,enrollment_id,reason,state,allowed_approver,rules_version,lifetime_seconds,record_id,pending_expires_at,created_at,session_id)
 select gen_random_uuid(),enrollment_id,reason,state,allowed_approver,rules_version,lifetime_seconds,$2,pending_expires_at,created_at,session_id from requests where record_id=$1;
 insert into request_secrets
 select (jsonb_populate_record(null::request_secrets,to_jsonb(s)||jsonb_build_object('request_id',r.id))).*
 from request_secrets s cross join requests r
 where s.request_id=(select id from requests where record_id=$1)and r.record_id=$2;
 insert into page_accounting_source_checkpoint
 select id,record_id,state,judge_until,pending_expires_at,decided_at,clock_timestamp(),false,clock_timestamp()+interval '12 hours'
 from requests where record_id=$2;
 insert into bulk_fixture_affected(record_id)values($2)`, pgx.QueryExecModeSimpleProtocol, first, s.changedRecord, body.Canonical())
	if err == nil {
		s.e.write(t, map[string]any{"kind": "control-mutation", "label": s.e.label, "record_id": s.changedRecord, "seed_record_id": first, "affected_key_tag": tag.String()})
	}
	return err
}

func (s *pageAccountingSuite) compareScaleLists(t *testing.T) {
	t.Helper()
	lists := map[string]pageAccountingOracle{}
	for _, filter := range pageAccountingFilters() {
		for _, viewer := range pageAccountingViewers(s.configuration, filter.name) {
			lists[viewer.login+"/"+filter.name] = s.oracle(t, viewer.login, filter.states)
		}
	}
	s.recordScaleLists(t, lists)
}

func (s *pageAccountingSuite) recordScaleLists(t *testing.T, lists map[string]pageAccountingOracle) {
	t.Helper()
	if s.fixedLists == nil {
		s.fixedLists = map[string]map[string]pageAccountingOracle{}
	}
	if s.scale == "one_times" {
		if _, exists := s.fixedLists[s.configuration]; exists {
			t.Fatal("duplicate one-times list baseline")
		}
		s.fixedLists[s.configuration] = lists
		s.e.write(t, map[string]any{"kind": "scale-list-baseline", "scale": s.scale, "configuration": s.configuration, "lists": len(lists)})
		return
	}
	baseline := s.fixedLists[s.configuration]
	comparison := pageAccountingCompareLists(baseline, lists)
	if s.e.label == "changed_tenfold_stream" {
		if s.configuration == "primary" {
			changed := []string{"alice@example.com/both", "alice@example.com/no_state", "alice@example.com/pending"}
			eligible := s.changedRecord != ""
			for _, name := range changed {
				eligible = eligible && pageAccountingAddedRecord(baseline[name], lists[name], s.changedRecord)
			}
			mismatch := comparison.complete() && slices.Equal(comparison.CandidateChanges, changed) && slices.Equal(comparison.VisibleChanges, changed)
			s.e.cause(t, "changed_record/eligible", eligible)
			s.e.cause(t, "changed_record/oracle_mismatch", mismatch)
			s.e.cause(t, "cross_scale/primary", eligible && mismatch && !comparison.fixed())
		} else {
			s.e.cause(t, "cross_scale/anyone_queue", comparison.fixed())
		}
	}
	fixed := comparison.fixed()
	row := "cross_scale_fixed_list/" + s.configuration
	s.e.rows[row] = fixed
	s.e.write(t, map[string]any{"kind": "cross-scale-lists", "row": row, "passed": fixed, "scale": s.scale, "baseline_scale": "one_times", "configuration": s.configuration, "comparison": comparison, "selected_stream_fixed": fixed})
	if !fixed {
		s.e.fail(t, "cross_scale_fixed_list", fmt.Sprintf("%s candidate-key or complete visible lists differ: %+v", s.configuration, comparison))
	}
}

func (s *pageAccountingSuite) dropMembershipIndexes(t *testing.T) {
	t.Helper()
	indexes := []string{"pending_membership_entries_stored_pending", "pending_membership_entries_pending", "pending_membership_entries_expired_stored", "pending_membership_entries_expired_due"}
	tx, err := s.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	var before, after int
	var valid bool
	if err := tx.QueryRow(t.Context(), `select count(*),coalesce(bool_and(indisvalid and indisready),false)from pg_index where indexrelid=any(select to_regclass(x)from unnest($1::text[])x)`, indexes).Scan(&before, &valid); err != nil || before != len(indexes) || !valid {
		t.Fatal("dropped-index control requires all four valid ready membership indexes")
	}
	var tags []string
	for _, index := range indexes {
		tag, err := tx.Exec(t.Context(), "drop index "+pgx.Identifier{index}.Sanitize())
		if err != nil {
			t.Fatal(err)
		}
		tags = append(tags, tag.String())
	}
	if err := tx.QueryRow(t.Context(), `select count(*)from unnest($1::text[])x where to_regclass(x)is not null`, indexes).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.e.write(t, map[string]any{"kind": "control-mutation", "label": s.e.label, "scale": s.scale, "indexes": indexes, "before": before, "after": after, "native_tags": tags})
	s.e.cause(t, "indexes_dropped/"+s.scale, before == len(indexes) && valid && after == 0)
}
func (s *pageAccountingSuite) physicalState(t testing.TB) json.RawMessage {
	t.Helper()
	var raw []byte
	if err := s.db.QueryRow(t.Context(), pageAccountingPhysicalSQL, pageAccountingRelations).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

const pageAccountingPhysicalSQL = `select coalesce(json_agg(json_build_object(
	'relation',c.relname,'relfilenode',c.relfilenode,'pages',c.relpages,
	'estimated_all_visible',c.relallvisible,'heap_bytes',pg_relation_size(c.oid),
	'total_bytes',pg_total_relation_size(c.oid),'estimated_live_tuples',st.n_live_tup,
	'estimated_dead_tuples',st.n_dead_tup,'options',c.reloptions,
	'last_vacuum',st.last_vacuum,'last_autovacuum',st.last_autovacuum,
	'toast_oid',c.reltoastrelid::bigint,'toast_options',tc.reloptions,
	'toast_last_vacuum',pg_stat_get_last_vacuum_time(tc.oid),
	'toast_last_autovacuum',pg_stat_get_last_autovacuum_time(tc.oid),
	'active_vacuum',exists(select 1 from pg_stat_progress_vacuum p
		where p.datid=(select oid from pg_database where datname=current_database())
		and p.relid in (c.oid,c.reltoastrelid))) order by c.relname),'[]')
	from pg_class c left join pg_stat_all_tables st on st.relid=c.oid
	left join pg_class tc on tc.oid=c.reltoastrelid
	where c.oid=any(select to_regclass(x)from unnest($1::text[])x)`

func (s *pageAccountingSuite) vacuum(t *testing.T) {
	t.Helper()
	config, err := pgx.ParseConfig(s.dsn)
	if err != nil {
		t.Fatal("invalid owned vacuum URL")
	}
	var notices []string
	config.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		notices = append(notices, n.Message+"\n"+n.Detail+"\n"+n.Hint)
	}
	db, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal("connect owned vacuum backend")
	}
	defer db.Close(context.WithoutCancel(t.Context()))
	before := s.physicalState(t)
	for _, table := range pageAccountingRelations {
		tag, err := db.Exec(t.Context(), "vacuum (verbose, analyze) "+table)
		s.e.write(t, map[string]any{"kind": "vacuum-output", "configuration": s.configuration, "relation": table, "command_tag": tag.String(), "sqlstate": membershipSQLState(err), "notices": notices})
		notices = nil
		if err != nil {
			t.Fatal("owned vacuum failed: ", membershipSQLState(err))
		}
	}
	s.e.write(t, map[string]any{"kind": "vacuum-completed", "scale": s.scale, "configuration": s.configuration, "guard_held": s.guard != nil, "relations": pageAccountingRelations, "before": before, "state": s.physicalState(t)})
}

// A peer has a different physical address but the original public audience.
// Sign the public URL that server.proofSubject verifies, not the transport URL.
func (s *pageAccountingSuite) signed(t *testing.T, method, path string, body any) (int, map[string]json.RawMessage) {
	t.Helper()
	signed, err := proof.Sign(s.pod.Key, s.pod.EnrollmentID, method, s.public+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, s.base+path, membershipJSONReader(t, body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Proof", signed)
	req.Header.Set("Content-Type", "application/json")
	response, err := brokerHTTP.Do(req)
	if err != nil {
		t.Fatal("actual source writer transport failed")
	}
	defer response.Body.Close()
	var answer map[string]json.RawMessage
	if response.StatusCode != http.StatusNoContent && json.NewDecoder(response.Body).Decode(&answer) != nil {
		t.Fatal("actual source writer returned invalid JSON")
	}
	return response.StatusCode, answer
}

// This finite observer window does not assert that either unmeasured scale fits.
// Neither a delayed history build nor a slow matrix may rebase corpus timestamps.
const pageAccountingEpochLimit = 60 * time.Minute

type pageAccountingFingerprint struct {
	Rows   int64  `json:"rows"`
	SHA256 string `json:"sha256"`
}

type pageAccountingEpoch struct {
	Start, End time.Time
	Intended   map[string]pageAccountingFingerprint
}

type pageAccountingGuard struct {
	db       *pgx.Conn
	tx       pgx.Tx
	pid      uint32
	xid      string
	released bool
}

type pageAccountingWitnessDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Each part is independent of the live list oracle and includes missing rows
// through a LEFT JOIN. Historical granted requests cannot be changed by either
// expiry path; their enrollment cohort instead excludes endEnrollment's grant
// revocation path. No million-grant per-call hash is needed.
var pageAccountingWitnessParts = []struct{ name, query string }{
	{"keys", `select record_id k,to_jsonb(k)::text v from page_accounting_epoch_keys k`},
	{"records", `select k.record_id k,to_jsonb(cr)::text v from page_accounting_epoch_keys k left join credential_requests cr on cr.id=k.record_id`},
	{"requests", `select k.record_id k,to_jsonb(r)::text v from page_accounting_epoch_keys k left join requests r on r.record_id=k.record_id`},
	{"events", `select e.id::text k,to_jsonb(e)::text v from credential_request_events e join page_accounting_epoch_keys k on k.record_id=e.record_id`},
	{"dismissals", `select k.record_id k,to_jsonb(d)::text v from page_accounting_epoch_keys k left join credential_request_dismissals d on d.record_id=k.record_id`},
	{"anchors", `select k.record_id k,to_jsonb(a)::text v from page_accounting_epoch_keys k left join pending_memberships a on a.record_id=k.record_id`},
	{"enrollments", `select id::text k,jsonb_build_array(id,lease_expires_at,revoked_at,dormant_since)::text v from enrollments`},
}

const pageAccountingFingerprintSQL = `select count(*),encode(sha256(convert_to(coalesce(string_agg(encode(sha256(convert_to(coalesce(v,'<missing>'),'UTF8')),'hex'),'' order by k),''),'UTF8')),'hex') from `

func pageAccountingFingerprintQuery(ctx context.Context, db pageAccountingWitnessDB, query string, args ...any) (pageAccountingFingerprint, error) {
	var f pageAccountingFingerprint
	err := db.QueryRow(ctx, pageAccountingFingerprintSQL+`(`+query+`) witness`, args...).Scan(&f.Rows, &f.SHA256)
	return f, err
}

func pageAccountingRemoveEvents(ctx context.Context, tx pgx.Tx, deletion string) (pageAccountingFingerprint, error) {
	var f pageAccountingFingerprint
	err := tx.QueryRow(ctx, `with removed as (`+deletion+` returning e.*) `+pageAccountingFingerprintSQL+`(select id::text k,to_jsonb(removed)::text v from removed) witness`).Scan(&f.Rows, &f.SHA256)
	return f, err
}

func pageAccountingReadWitness(ctx context.Context, db pageAccountingWitnessDB) (map[string]pageAccountingFingerprint, error) {
	result := make(map[string]pageAccountingFingerprint, len(pageAccountingWitnessParts))
	for _, part := range pageAccountingWitnessParts {
		fingerprint, err := pageAccountingFingerprintQuery(ctx, db, part.query)
		if err != nil {
			return nil, err
		}
		result[part.name] = fingerprint
	}
	return result, nil
}

func pageAccountingCheckWitness(want, got map[string]pageAccountingFingerprint) error {
	if len(want) != len(pageAccountingWitnessParts) || len(got) != len(want) {
		return pageAccountingRefuse("intended_state_drift", "incomplete independent witness")
	}
	for _, part := range pageAccountingWitnessParts {
		if got[part.name] != want[part.name] {
			return pageAccountingRefuse("intended_state_drift", "%s changed: intended=%+v observed=%+v", part.name, want[part.name], got[part.name])
		}
	}
	return nil
}

func pageAccountingCheckWindow(ctx context.Context, db pageAccountingWitnessDB, epoch *pageAccountingEpoch) (time.Time, error) {
	var at time.Time
	var leases, windows bool
	err := db.QueryRow(ctx, `select clock_timestamp(),
 not exists(select 1 from enrollments where revoked_at is null and(dormant_since is not null or lease_expires_at<=$1)),
 not exists(select 1 from page_accounting_epoch_windows where (future and at<=$1) or (not future and at>$2))`, epoch.End, epoch.Start).Scan(&at, &leases, &windows)
	if err != nil {
		return at, err
	}
	if at.Before(epoch.Start) || !at.Before(epoch.End) || !leases || !windows {
		return at, pageAccountingRefuse("epoch_clock_window", "at=%s start=%s end=%s lease_margin=%t intended_windows=%t", at, epoch.Start, epoch.End, leases, windows)
	}
	return at, nil
}

func (s *pageAccountingSuite) observeEpoch(t *testing.T, side string) (map[string]any, bool) {
	t.Helper()
	if s.epoch == nil {
		return nil, true // Original writers, boundaries and causal controls are unguarded.
	}
	guardLive := s.configuration != "primary" && s.configuration != "anyone_queue"
	if s.guard != nil {
		if err := s.db.QueryRow(t.Context(), `select exists(select 1 from pg_stat_activity where pid=$1 and xact_start is not null and backend_xid is not null)`, s.guard.pid).Scan(&guardLive); err != nil {
			t.Fatal("observe owned guard transaction: ", membershipSQLState(err))
		}
	}
	if !guardLive {
		s.e.fail(t, "expiry_guard_lost", "the dedicated guard transaction is no longer open")
	}
	at, clockErr := pageAccountingCheckWindow(t.Context(), s.db, s.epoch)
	got, err := pageAccountingReadWitness(t.Context(), s.db)
	if err != nil {
		t.Fatal("independent epoch witness failed: ", membershipSQLState(err))
	}
	stateErr := pageAccountingCheckWitness(s.epoch.Intended, got)
	ok := s.e.check(t, clockErr) && guardLive
	ok = s.e.check(t, stateErr) && ok
	row := map[string]any{"kind": "intended-state-witness", "call": s.e.calls, "side": side, "configuration": s.configuration, "at": at, "epoch_end": s.epoch.End, "intended": s.epoch.Intended, "observed": got, "guard_live": guardLive, "clock_valid": clockErr == nil, "state_equal": stateErr == nil, "passed": ok}
	s.e.write(t, row)
	return row, ok
}

func (s *pageAccountingSuite) stagePopulation(t *testing.T, ctx context.Context) (*pageAccountingEpoch, map[string]any) {
	t.Helper()
	if s.guard != nil || s.epoch != nil {
		t.Fatal("previous epoch was not released")
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	// A capped lease may be restored; a missing, unexpectedly revoked or dormant
	// enrollment must never be repaired into a passing fixture.
	var unchanged bool
	var terminalsPreserved bool
	if err := tx.QueryRow(ctx, `select not exists(select 1 from page_accounting_lease_intent c full join enrollments e using(id) where c.id is null or e.id is null or (e.revoked_at,e.dormant_since) is distinct from(c.revoked_at,c.dormant_since))`).Scan(&unchanged); err != nil || !unchanged {
		t.Fatal("enrollment cohort ended or changed before lease intent restoration")
	}
	if _, err := tx.Exec(ctx, `update enrollments e set lease_expires_at=c.lease_expires_at from page_accounting_lease_intent c where e.id=c.id and e.lease_expires_at is distinct from c.lease_expires_at`); err != nil {
		t.Fatal(err)
	}
	anyone := s.configuration == "anyone_queue"
	if _, err := tx.Exec(ctx, `update requests r set state=case when c.anyone and $1 then 'pending' else c.state end,judge_until=c.judge_until,pending_expires_at=case when c.anyone and $1 then c.anyone_deadline else c.pending_expires_at end,decided_at=case when c.anyone and $1 then null else c.decided_at end from page_accounting_source_checkpoint c where r.id=c.id`, anyone); err != nil {
		t.Fatal(err)
	}
	removed, err := pageAccountingRemoveEvents(ctx, tx, `delete from credential_request_events e using page_accounting_source_checkpoint c,credential_requests cr,requests r where e.record_id=c.record_id and cr.id=c.record_id and cr.kind='agent_secret' and r.id=c.id and r.state='pending' and e.event='cancelled'`)
	if err != nil {
		t.Fatal("normalize obsolete fixture cancellations: ", membershipSQLState(err))
	}
	// Only these five explicitly staged unswept launcher rows are restored.
	// In particular the interleaved overdue rows' boot-expiry events survive.
	unswept, err := pageAccountingRemoveEvents(ctx, tx, `delete from credential_request_events e using credential_requests cr where cr.id=e.record_id and cr.kind='launcher_credential' and cr.body='unverifiable' and e.event='expired'`)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select
 not exists(select 1 from page_accounting_source_checkpoint c left join requests r on r.id=c.id left join credential_requests cr on cr.id=c.record_id where r.id is null or cr.id is null),
 not exists(select 1 from page_accounting_launcher_intent c left join credential_requests cr using(id) where cr.id is null or cr.expires_at is distinct from c.expires_at or cr.body='unverifiable interleaved' and c.expires_at<clock_timestamp() and not exists(select 1 from credential_request_events e where e.record_id=c.id and e.event='expired' and e.actor='broker'))`).Scan(&unchanged, &terminalsPreserved); err != nil || !unchanged || !terminalsPreserved {
		t.Fatal("staging lost intended source rows or real interleaved boot-expiry events")
	}
	if _, err := tx.Exec(ctx, `create table page_accounting_epoch_keys(record_id text primary key);
insert into page_accounting_epoch_keys select record_id from page_accounting_source_checkpoint union select id from credential_requests where kind='launcher_credential' union select record_id from requests where state='pending' and record_id is not null;
create table page_accounting_guard_requests as select id from requests where state='pending';
create table page_accounting_epoch_windows as select record_id,'judge'::text boundary,judge_until at,judge_until>checkpoint_at future from page_accounting_source_checkpoint where judge_until is not null
union all select record_id,'deadline',case when anyone and $1 then anyone_deadline else pending_expires_at end,case when anyone and $1 then anyone_deadline else pending_expires_at end>checkpoint_at from page_accounting_source_checkpoint where pending_expires_at is not null or anyone and $1
union all select id,'launcher',expires_at,expires_at>checkpoint_at from page_accounting_launcher_intent;
create table page_accounting_epoch_checkpoint(part text primary key,rows bigint,sha256 text)`, pgx.QueryExecModeSimpleProtocol, anyone); err != nil {
		t.Fatal("atomic epoch staging failed: ", membershipSQLState(err))
	}
	if err := tx.QueryRow(ctx, membershipAuthoritative+`
select not exists(select 1 from expected e join page_accounting_epoch_keys k on k.record_id=e.id left join pending_memberships a on a.record_id=e.id
where a.record_id is null or not a.computed or (a.approver,a.created_at)is distinct from(e.approver,e.created_at)
or coalesce(a.stored_pending @>now(),false)is distinct from coalesce(e.stored,false)
or coalesce(a.pending @>now(),false)is distinct from coalesce(e.state='pending',false)
or coalesce(a.expired @>now(),false)is distinct from coalesce(e.state='expired' and not e.dismissed,false))`).Scan(&unchanged); err != nil || !unchanged {
		t.Fatal("staged anchors do not match independently intended source state")
	}
	epoch := &pageAccountingEpoch{}
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&epoch.Start); err != nil {
		t.Fatal(err)
	}
	epoch.End = epoch.Start.Add(pageAccountingEpochLimit)
	if _, err := pageAccountingCheckWindow(ctx, tx, epoch); err != nil {
		t.Fatal(err)
	}
	epoch.Intended, err = pageAccountingReadWitness(ctx, tx)
	if err != nil {
		t.Fatal("capture independent intended witness: ", membershipSQLState(err))
	}
	for part, value := range epoch.Intended {
		if _, err := tx.Exec(ctx, `insert into page_accounting_epoch_checkpoint values($1,$2,$3)`, part, value.Rows, value.SHA256); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return epoch, map[string]any{"kind": "epoch-staged-committed", "configuration": s.configuration, "scale": s.scale, "epoch": epoch, "normalized_cancelled_agent_events": removed, "restored_explicit_unswept_launcher_events": unswept, "observer_limit_seconds": pageAccountingEpochLimit.Seconds()}
}

func pageAccountingLockIDs(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, args ...any) ([]string, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func pageAccountingSubset(targets, guarded []string) error {
	covered := make(map[string]bool, len(guarded))
	for _, id := range guarded {
		covered[id] = true
	}
	for _, id := range targets {
		if !covered[id] {
			return pageAccountingRefuse("expiry_guard_coverage", "unguarded expiry target %s", id)
		}
	}
	return nil
}

func (s *pageAccountingSuite) acquireGuard(t *testing.T, ctx context.Context, epoch *pageAccountingEpoch) map[string]any {
	t.Helper()
	if epoch == nil || s.guard != nil {
		t.Fatal("guard must follow one committed intended population")
	}
	g := &pageAccountingGuard{db: membershipConnect(t, s.dsn)}
	tx, err := g.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g.tx, g.pid = tx, g.db.PgConn().PID()
	s.guard = g
	t.Cleanup(func() { s.closeGuard(t, g) })
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&g.xid); err != nil {
		t.Fatal(err)
	}
	requests, err := pageAccountingLockIDs(ctx, tx, `select r.id::text from requests r join page_accounting_guard_requests g using(id) order by r.id for update of r`)
	if err != nil {
		t.Fatal("acquire request row guards: ", membershipSQLState(err))
	}
	records, err := pageAccountingLockIDs(ctx, tx, `select cr.id from credential_requests cr join page_accounting_epoch_keys k on k.record_id=cr.id where cr.kind='launcher_credential' and cr.expires_at<=$1 order by cr.id for update of cr`, epoch.End)
	if err != nil {
		t.Fatal("acquire event-only expiry row guards: ", membershipSQLState(err))
	}
	// Derive the actual production selection predicates independently on the
	// observer connection, not from the rows returned by the lock statements.
	requestTargets, err := pageAccountingLockIDs(ctx, s.db, `select id::text from requests where state='pending' and pending_expires_at<$1 order by id`, epoch.End)
	if err != nil {
		t.Fatal(err)
	}
	recordTargets, err := pageAccountingLockIDs(ctx, s.db, `select id from credential_requests where kind='launcher_credential' and expires_at<$1 order by id`, epoch.End)
	if err != nil {
		t.Fatal(err)
	}
	if err := pageAccountingSubset(requestTargets, requests); err != nil {
		t.Fatal(err)
	}
	if err := pageAccountingSubset(recordTargets, records); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"kind": "guard-acquired", "configuration": s.configuration, "backend_pid": g.pid, "transaction": g.xid, "request_guards": requests, "machine_login_guards": records, "request_expiry_targets": requestTargets, "machine_login_expiry_targets": recordTargets, "coverage": true}
}

func (s *pageAccountingSuite) closeGuard(t testing.TB, g *pageAccountingGuard) {
	t.Helper()
	if g == nil || g.released {
		return
	}
	ctx, cancel := testdb.DropContext(t)
	defer cancel()
	err := g.tx.Rollback(ctx)
	closeErr := g.db.Close(ctx)
	g.released = true
	s.e.write(t, map[string]any{"kind": "guard-released", "backend_pid": g.pid, "transaction": g.xid, "rollback_sqlstate": membershipSQLState(err), "close_sqlstate": membershipSQLState(closeErr)})
	if err != nil && err != pgx.ErrTxClosed || closeErr != nil {
		t.Error("owned expiry guard did not release cleanly")
	}
}

func (s *pageAccountingSuite) releaseGuard(t testing.TB) {
	t.Helper()
	s.closeGuard(t, s.guard)
	s.guard = nil
}

// copySource follows the existing file-copy template lifecycle. The source is
// this driver's disposable database, never a shared template or caller's DB.
// Its paused original broker cannot reconnect while its identified sessions
// are drained; an unknown session is a failure, not permission to kill it.
func (s *pageAccountingSuite) copySource(t *testing.T) string {
	t.Helper()
	testwait.Until(t, "owned source broker to be stopped before its connections are drained", func() (bool, bool) {
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", s.sourcePID))
		stopped := err == nil && strings.Contains(string(status), "State:\tT")
		return stopped, stopped
	})
	u, err := url.Parse(s.dsn)
	if err != nil {
		t.Fatal("invalid source database URL")
	}
	name := strings.TrimPrefix(u.Path, "/")
	adminURL := *u
	adminURL.Path = "/postgres"
	admin := membershipConnect(t, adminURL.String())
	var oid uint32
	var owner string
	var allowed bool
	if err := admin.QueryRow(t.Context(), `select oid,pg_get_userbyid(datdba),datallowconn from pg_database where datname=$1`, name).Scan(&oid, &owner, &allowed); err != nil || !allowed {
		t.Fatal("source database identity or connection state is invalid")
	}
	s.stack.store.Close()
	ctx, cancel := testdb.DropContext(t)
	if err := s.db.Close(ctx); err != nil {
		t.Fatal("close owned source observer")
	}
	cancel()
	membershipSQL(t, admin, "alter database "+pgx.Identifier{name}.Sanitize()+" allow_connections false")
	restored := false
	restore := func() {
		if restored {
			return
		}
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		_, err := admin.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" allow_connections true")
		if err != nil {
			t.Error("restore owned source database connections: ", membershipSQLState(err))
			return
		}
		restored = true
	}
	defer restore()
	type session struct {
		PID             int32
		User, App, Kind string
		Client          string
		Port            int
		Started         time.Time
	}
	rows, err := admin.Query(t.Context(), `select pid,usename,application_name,backend_type,coalesce(host(client_addr),''),coalesce(client_port,0),backend_start from pg_stat_activity where datid=$1 order by pid`, oid)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[session])
	if err != nil {
		t.Fatal(err)
	}
	var ports []int
	if len(sessions) > 0 {
		ports = processTCPPorts(t, s.sourcePID, "01")
	}
	for _, backend := range sessions {
		address := net.ParseIP(backend.Client)
		if backend.User != owner || backend.Kind != "client backend" || !slices.Contains(ports, backend.Port) || address == nil || !address.IsLoopback() {
			t.Fatal("unaccounted source database session; refusing broader drain")
		}
	}
	s.e.write(t, map[string]any{"kind": "source-template-drain", "database": name, "oid": oid, "owner": owner, "paused_broker_pid": s.sourcePID, "broker_established_ports": ports, "sessions": sessions})
	for _, backend := range sessions {
		var terminated bool
		if err := admin.QueryRow(t.Context(), `select pg_terminate_backend(pid) from pg_stat_activity where pid=$1 and datid=$2 and usename=$3 and backend_start=$4 and backend_type='client backend' and client_port=$5`, backend.PID, oid, owner, backend.Started, backend.Port).Scan(&terminated); err != nil || !terminated {
			t.Fatal("identified owned broker backend did not terminate")
		}
	}
	testwait.Until(t, "owned source connections to drain before file copy", func() (bool, bool) {
		var empty bool
		err := admin.QueryRow(t.Context(), `select not exists(select 1 from pg_stat_activity where datid=$1)`, oid).Scan(&empty)
		return empty, err == nil && empty
	})
	templateDSN := testdb.DatabaseOn(t, adminURL.String(), name, "page_accounting_pristine")
	templateURL, err := url.Parse(templateDSN)
	if err != nil {
		t.Fatal("invalid owned template URL")
	}
	restore()
	if !restored {
		t.Fatal("owned source connections remain disabled")
	}
	s.db = membershipConnect(t, s.dsn)
	s.stack.store, err = store.Open(t.Context(), s.stack.brokerEnv["BROKER_DATABASE_URL"])
	if err != nil {
		t.Fatal("reopen owned source pool")
	}
	t.Cleanup(s.stack.store.Close)
	s.e.write(t, map[string]any{"kind": "source-template-copied", "source_database": name, "source_oid": oid, "template": strings.TrimPrefix(templateURL.Path, "/"), "source_connections_restored": restored})
	return strings.TrimPrefix(templateURL.Path, "/")
}

func pageAccountingProcessIdentity(t testing.TB, pid int) map[string]any {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal("read owned process identity")
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		t.Fatal("invalid owned process stat")
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 4 {
		t.Fatal("incomplete owned process stat")
	}
	return map[string]any{"pid": pid, "state": fields[0], "ppid": fields[1], "pgid": fields[2], "sid": fields[3]}
}
