package storetest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

// SeedBulkHistory writes the decided history the broker's read-plan tests hold their block bounds
// on, in plain SQL on st: 9,999 more session enrollments beside the store's one, so 10,000 in all,
// and 1,000,000 historical secret requests spread over them in turn, each granted, with its one
// request secret and its grant. One historical record in ten names the approver of the store's
// credential requests, so that approver has 100,000 decided records behind whatever it waits on;
// the others name history@example.com. Every historical record was made two days ago and passed
// its deadline a day ago; a quarter of the requests carry a 12-hour lifetime and were made an hour
// before migration 13 applied, the rest a 15-minute one, made a day ago; every grant expired an
// hour ago, and every second one was revoked by the broker. The scratch tables hot_enrollments
// and hot_history stay in the database.
//
// It exists so that the requests package's plan tests and the api package's traced pending-route
// test measure one corpus, not two copies of its SQL that drift apart. The store must hold exactly
// one enrollment, which the new ones copy their operator and machine login from, and credential
// requests of exactly one approver; it fails t before it writes anything otherwise.
//
// It writes some five million rows and runs for minutes. Never run a test that calls it on a
// developer pod's small PostgreSQL: such a test runs in CI, on a server of its own.
func SeedBulkHistory(t testing.TB, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	var enrollments, approvers int
	if err := st.Pool.QueryRow(ctx, `select (select count(*) from enrollments),(select count(distinct approver) from credential_requests)`).Scan(&enrollments, &approvers); err != nil {
		t.Fatal(err)
	}
	if enrollments != 1 || approvers != 1 {
		t.Fatalf("SeedBulkHistory needs one enrollment and credential requests of one approver; the store holds %d enrollments and %d approvers", enrollments, approvers)
	}
	for _, sql := range []string{
		`create table hot_enrollments as select 1 i,id from enrollments
		 union all select i,gen_random_uuid() id from generate_series(2,10000) i`,
		`insert into enrollments (id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at)
		 select h.id,'session','hot-history-'||h.i,e.operator,h.id::text,e.launcher_credential_id,now()+interval '1 day'
		 from hot_enrollments h cross join (select * from enrollments limit 1) e where h.i>1`,
		`create table hot_history as select g.i,gen_random_uuid() request_id,gen_random_uuid() grant_id,h.id enrollment_id
		 from generate_series(1,1000000) g(i) join hot_enrollments h on h.i=1+((g.i-1)%10000)`,
		`insert into credential_requests (id,body,kind,approver,enrollment_id,expires_at,created_at)
		 select replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'historical','agent_secret',
		 case when i%10=0 then (select approver from credential_requests limit 1) else 'history@example.com' end,
		 enrollment_id,now()-interval '1 day',now()-interval '2 days' from hot_history`,
		`insert into requests (id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at)
		 select request_id,enrollment_id,replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'hot-history','granted','v1',case when i%4=0 then 43200 else 900 end,
		 case when i%4=0 then (select applied_at from broker_schema_migrations where version=13)-interval '1 hour' else now()-interval '1 day' end from hot_history`,
		`insert into request_secrets (request_id,name,decision,source) select request_id,'HISTORY_KEY','automatic','memory' from hot_history`,
		`insert into grants (id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by)
		 select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',
		 case when i%2=0 then now() end,case when i%2=0 then 'broker' end from hot_history`,
	} {
		if _, err := st.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
}
