//go:build hotreadsprocess

package main

import (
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
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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

var pageAccountingRelations = []string{"pending_memberships", "pending_membership_generations", "credential_requests", "requests", "request_secrets", "enrollments", "launcher_credentials", "credential_request_events", "credential_request_dismissals", "grants"}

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
			err := s.stack.store.Pool.QueryRow(r.Context(), `select count(*) from pg_stat_activity where datname=current_database() and application_name='page-accounting-reader' and xact_start is not null and (query like '%with pending_generation as materialized%' or query like '%where cr.id = any(%' or query like 'begin isolation level repeatable read read only%')`).Scan(&open)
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
	membershipSQL(t, s.db, `create table page_accounting_source_checkpoint as select id,state,judge_until,pending_expires_at,decided_at from requests where record_id=any($1::text[])`, all)
	membershipSQL(t, s.db, `insert into credential_requests(id,body,kind,approver,created_at,expires_at)select encode(sha256(('page-unverifiable-'||i)::bytea),'hex'),'unverifiable','launcher_credential','alice@example.com',now()+interval '1 second',now()+case when i<4 then interval '1 hour'else interval '-1 hour'end from generate_series(1,5)i`)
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

// Only irrelevant history and the other approver grow at 10x. Selected record
// identities, timestamps, signatures, deadlines and bindings remain unchanged.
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
		}
		return err
	})
	membershipSQL(t, s.db, "analyze "+strings.Join(pageAccountingRelations, ","))
	counts := map[string]int64{}
	for _, table := range []string{"grants", "enrollments", "credential_requests", "pending_memberships", "credential_request_dismissals"} {
		var n int64
		if s.db.QueryRow(t.Context(), "select count(*)from "+table).Scan(&n) != nil {
			t.Fatal("read history counts")
		}
		counts[table] = n
	}
	if !s.e.smoke && (counts["grants"] < int64(1000000*factor) || counts["enrollments"] < 10000) {
		t.Fatal("required million-grant / 10000-enrollment corpus missing")
	}
	s.e.write(t, map[string]any{"kind": "history", "factor": factor, "counts": counts, "build_seconds": time.Since(start).Seconds(), "selected_stream_fixed": true})
}
func (s *pageAccountingSuite) physicalState(t testing.TB) json.RawMessage {
	t.Helper()
	var raw []byte
	if err := s.db.QueryRow(t.Context(), `select coalesce(json_agg(json_build_object('relation',c.relname,'relfilenode',c.relfilenode,'pages',c.relpages,'estimated_all_visible',c.relallvisible,'options',c.reloptions,'last_vacuum',st.last_vacuum,'last_autovacuum',st.last_autovacuum,'active_vacuum',exists(select 1 from pg_stat_progress_vacuum p where p.relid=c.oid))order by c.relname),'[]')from pg_class c left join pg_stat_all_tables st on st.relid=c.oid where c.oid=any(select to_regclass(x)from unnest($1::text[])x)`, pageAccountingRelations).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}
func (s *pageAccountingSuite) vacuum(t *testing.T) {
	t.Helper()
	for _, table := range pageAccountingRelations {
		membershipSQL(t, s.db, "vacuum (analyze) "+table)
	}
	s.e.write(t, map[string]any{"kind": "vacuum-completed", "scale": s.scale, "relations": pageAccountingRelations, "state": s.physicalState(t)})
}

func (s *pageAccountingSuite) restoreSource(t *testing.T) {
	t.Helper()
	membershipSQL(t, s.db, `update requests r set state=c.state,judge_until=c.judge_until,pending_expires_at=c.pending_expires_at,decided_at=c.decided_at from page_accounting_source_checkpoint c where r.id=c.id;
 delete from credential_request_events where record_id in(select id from credential_requests where body='unverifiable')`)
	s.e.write(t, map[string]any{"kind": "post-boot-source-restoration", "scale": s.scale, "state": s.physicalState(t), "purpose": "stage the identical unswept authoritative population after the real boot sweep, before either physical measurement"})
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
