//go:build multiprocess

package main

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/audit"
)

var fieldsFactsProperties = []string{
	"facts-at-append", "facts-unchanged", "facts-legacy-null", "facts-factless-empty",
	"facts-atomic", "facts-expansion-identity", "facts-previous-writer", "xid-before-clock", "facts-reader-contract",
}

func TestAuditRuntimeFacts(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "facts")
		return
	}
	in := childInputs(t)
	f := auditFieldsRun{in: in, e: openAuditEvidence(t, in), selected: runtimeProperties(t, fieldsFactsProperties...)}
	if !f.tools(false) {
		return
	}
	finished := true
	if f.selected["facts-at-append"] || f.selected["facts-unchanged"] || f.selected["facts-factless-empty"] {
		completed := false
		t.Run("fresh-real-producer-inventory", func(t *testing.T) { completed = f.freshFacts(t) })
		finished = finished && completed
	}
	if f.selected["facts-legacy-null"] || f.selected["facts-expansion-identity"] || f.selected["facts-previous-writer"] || f.selected["facts-reader-contract"] {
		if !f.tools(true) {
			finished = false
		} else {
			completed := false
			t.Run("preceding-schema-live-upgrade", func(t *testing.T) { completed = f.legacyFacts(t) })
			finished = finished && completed
		}
	}
	if f.selected["facts-atomic"] {
		completed := false
		t.Run("failed-commit-has-no-facts", func(t *testing.T) { completed = f.atomicFacts(t) })
		finished = finished && completed
	}
	if f.selected["xid-before-clock"] {
		completed := false
		t.Run("installed-default-controlled-interleaving", func(t *testing.T) { completed = f.xidBeforeClock(t) })
		finished = finished && completed
	}
	if finished {
		f.e.record("", "scenario-complete", auditPass, true, true)
	}
}

// This is the PRECEDING grant-log join, written independently of projectFacts and its
// constants. An AFTER INSERT trigger evaluates it in the actual broker transaction, at EACH
// append point, not from a pool after commit or at the end of a multi-event handover.
const fieldsFactsJoin = `select jsonb_strip_nulls(jsonb_build_object(
	'session',case when e.id is not null then jsonb_strip_nulls(jsonb_build_object('kind',nullif(e.kind,''),'session_id',nullif(e.session_id,''),'runtime_id',nullif(e.runtime_id,''))) end,
	'person',nullif(e.operator,''),'claimed_service',nullif(c.service,''),'service',nullif(created.detail->>'service',''),
	'secrets',s.secrets,'state',nullif(r.state,''),'approver',nullif(r.allowed_approver,''),'decided_by',nullif(r.decided_by,''),
	'lifetime_seconds',nullif(r.lifetime_seconds,0),'reason',nullif(r.reason,''),'detail',nullif(r.decision_detail,'')))
	from audit a
	left join enrollments e on e.id=a.enrollment_id
	left join launcher_credentials c on c.id=e.launcher_credential_id
	left join requests r on r.id=a.request_id
	left join lateral (select jsonb_agg(jsonb_build_object('name',rs.name,'decision',rs.decision) order by rs.name) secrets from request_secrets rs where rs.request_id=a.request_id) s on true
	left join lateral (select ca.detail from audit ca where ca.request_id=a.request_id and ca.kind='request.created' order by ca.id limit 1) created on true
	where a.id=`

func fieldsInstallFactsObserver(r *writerRig) {
	r.sql(`create table fields_facts_observation(audit_id bigint primary key,kind text not null,xact xid8 not null,joined jsonb not null,enrollment_id uuid,request_id uuid,grant_id uuid,enrollment_revoked boolean,grant_enrollment uuid);
		create function fields_facts_observe() returns trigger language plpgsql as $$ declare snapshot jsonb;begin
		` + fieldsFactsJoin + `new.id into snapshot;
		insert into fields_facts_observation select new.id,new.kind,pg_current_xact_id(),snapshot,new.enrollment_id,new.request_id,new.grant_id,
			(select revoked_at is not null from enrollments where id=case when new.kind='grant.moved' then (new.detail->>'from')::uuid else new.enrollment_id end),(select enrollment_id from grants where id=new.grant_id);
		return null;end $$;
		create trigger fields_facts_observe after insert on audit for each row execute function fields_facts_observe()`)
}

type fieldsFactsRow struct {
	id            int64
	kind          string
	facts, joined []byte
}

func fieldsObservedFacts(r *writerRig) []fieldsFactsRow {
	rows, err := r.db.Query(context.Background(), `select a.id,a.kind,a.facts,o.joined from audit a join fields_facts_observation o on o.audit_id=a.id order by a.id`)
	if err != nil {
		r.t.Fatal("read append-point observations")
	}
	var result []fieldsFactsRow
	for rows.Next() {
		var row fieldsFactsRow
		if rows.Scan(&row.id, &row.kind, &row.facts, &row.joined) != nil {
			rows.Close()
			r.t.Fatal("scan append-point observation")
		}
		result = append(result, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		r.t.Fatal("read append-point observation")
	}
	return result
}

func fieldsFactsSnapshot(r *writerRig) map[int64]string {
	result := map[int64]string{}
	rows, err := r.db.Query(context.Background(), `select id,facts::text from audit order by id`)
	if err != nil {
		r.t.Fatal("read frozen bytes")
	}
	for rows.Next() {
		var id int64
		var value *string
		if rows.Scan(&id, &value) != nil {
			rows.Close()
			r.t.Fatal("scan frozen bytes")
		}
		if value == nil {
			result[id] = "NULL"
		} else {
			result[id] = *value
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		r.t.Fatal("read frozen bytes")
	}
	return result
}

func (f auditFieldsRun) compareFacts(r *writerRig, name string) {
	rows := fieldsObservedFacts(r)
	mismatches := 0
	factless := 0
	wrongEmpty := 0
	createdPending := 0
	granted := 0
	verified := 0
	for _, row := range rows {
		var joined audit.Facts
		writerDecode(r.t, row.joined, &joined)
		// The scenario's release reasons contain no exact release value. The zero redactor is
		// therefore the independent known-shape oracle for each captured observation.
		joined = (audit.Redactor{}).Facts(joined)
		if !fieldsEqualJSON(row.facts, fieldsJSON(joined)) {
			mismatches++
		}
		if strings.HasPrefix(row.kind, "launcher_credential.") {
			factless++
			if string(row.facts) != "{}" {
				wrongEmpty++
			}
		} else if string(row.facts) == "{}" || row.facts == nil {
			wrongEmpty++
		}
		if row.kind == "request.created" && joined.State == "pending" {
			createdPending++
		}
		if row.kind == "request.granted" && joined.State == "granted" {
			granted++
		}
		if joined.Service != "" {
			verified++
		}
	}
	f.judge("facts-at-append", name, len(rows) > 0 && mismatches == 0, "every actual append equals the preceding join at its own transaction observation point", map[string]int{"observations": len(rows), "mismatches": mismatches, "pending_creation_snapshots": createdPending, "granted_snapshots": granted, "verified_service_snapshots": verified})
	if factless > 0 {
		f.judge("facts-factless-empty", name, wrongEmpty == 0, "only keyless credential kinds have explicit empty facts; keyed events have snapshots", map[string]int{"factless_rows": factless, "wrong_empty_or_null": wrongEmpty})
	}
}

func (f auditFieldsRun) freshFacts(t *testing.T) bool {
	w := fieldsWriter(f.in, f.e)
	w.selected = map[string]bool{}
	if !fieldsSourceCatalog(t, f.in, w) {
		f.unknown("facts-at-append", "producer-catalog", "the actual shared producer catalog could not be read")
		return false
	}
	allKinds := map[string]int{}
	handover := 0
	pending := 0
	granted := 0
	verified := 0
	rigs := 0
	finished := true
	w.rigReady = func(r *writerRig) {
		if !fieldsMigrate(r.t, f.in, r) {
			r.t.Fatal("real expansion concurrent-index command failed")
		}
		fieldsInstallFactsObserver(r)
		rigs++
	}
	w.afterStep = func(r *writerRig, c writerCaptureCase) { f.compareFacts(r, c.Name) }
	w.rigDone = func(r *writerRig) {
		observationsComplete := false
		defer func() {
			if !observationsComplete {
				finished = false
			}
		}()
		if r.t.Skipped() {
			finished = false
		}
		f.compareFacts(r, "rig-final")
		for _, row := range fieldsObservedFacts(r) {
			allKinds[row.kind]++
			var facts audit.Facts
			writerDecode(r.t, row.joined, &facts)
			if row.kind == "request.created" && facts.State == "pending" {
				pending++
			}
			if row.kind == "request.granted" && facts.State == "granted" {
				granted++
			}
			if facts.Service != "" {
				verified++
			}
		}
		// A handover must capture grant.moved BEFORE the old enrollment is revoked, and
		// the matching end AFTER it changes, in the SAME transaction. Comparing final
		// state alone would not detect moving every append to the end of the transaction.
		handover += r.count(`select count(*) from fields_facts_observation moved join fields_facts_observation ended on ended.xact=moved.xact and ended.enrollment_id=(select (detail->>'from')::uuid from audit where id=moved.audit_id) and ended.audit_id>moved.audit_id
			where moved.kind='grant.moved' and moved.enrollment_revoked=false and moved.grant_enrollment=moved.enrollment_id and ended.kind in ('enrollment.revoked','enrollment.expired') and ended.enrollment_revoked=true
			and exists(select 1 from fields_facts_observation adopted where adopted.xact=moved.xact and adopted.kind='enrollment.adopted' and adopted.audit_id>moved.audit_id)`)
		before := fieldsFactsSnapshot(r)
		// Change every domain source AFTER recording all frozen bytes. The historical audit
		// and observer tables stay immutable. Stop sweeps so they cannot append unrelated rows.
		// A broker a later boot started registered its cleanup after this one, so it has already
		// stopped: only a broker still running is signalled.
		select {
		case <-r.broker.Exited:
		default:
			r.broker.Terminate(r.t)
			_ = r.broker.AwaitExit(r.t)
		}
		r.sql(`update requests set state='expired',reason='later reason',decision_detail='later detail',decided_by='later-actor',allowed_approver='later@example.com',lifetime_seconds=1;
			update request_secrets set decision='deny';
			insert into request_secrets(request_id,name,decision,source) select id,'LATER_FACTS_KEY','deny','fixture:later' from requests;
			update enrollments set operator='later@example.com',session_id='later-'||id::text,runtime_id='later-'||id::text;
			update launcher_credentials set service='later-service'`)
		after := fieldsFactsSnapshot(r)
		var changed int
		if r.db.QueryRow(context.Background(), `select count(*) from fields_facts_observation o join audit oa on oa.id=o.audit_id where oa.enrollment_id is not null and o.joined<>(`+fieldsFactsJoin+`oa.id)`).Scan(&changed) != nil {
			r.t.Fatal("compare changed live join with append observations")
		}
		keyed := r.count(`select count(*) from audit where enrollment_id is not null`)
		f.judge("facts-unchanged", "all-domain-sources-change", reflect.DeepEqual(before, after) && (keyed == 0 || changed > 0), "stored facts remain byte-identical while keyed rows' old live join changes", map[string]any{"snapshots": len(before), "bytes_unchanged": reflect.DeepEqual(before, after), "keyed_rows": keyed, "changed_live_joins": changed})
		observationsComplete = true
	}
	w.producerFlows(t)
	var missing []string
	for _, kind := range []string{"launcher_credential.token_login", "launcher_credential.retired", "launcher_credential.revoked", "enrollment.created", "enrollment.adopted", "enrollment.revoked", "enrollment.expired", "enrollment.carry_expired", "grant.moved", "grant.revoked", "grant.withheld", "grant.used", "request.created", "request.cancelled", "request.expired", "request.judged", "request.granted", "request.denied", "request.refused", "grant.release_refused"} {
		if allKinds[kind] == 0 {
			missing = append(missing, kind)
		}
	}
	sort.Strings(missing)
	f.judge("facts-at-append", "complete-producer-state-and-handover-coverage", len(missing) == 0 && handover > 0 && pending > 0 && granted > 0 && verified > 0, "every catalogued kind, pending/granted event states, verified service and before/after handover observations", map[string]any{"rigs": rigs, "missing_kinds": missing, "handover_transactions": handover, "pending_creation_snapshots": pending, "granted_snapshots": granted, "verified_service_snapshots": verified})
	return finished && !w.interrupted
}

func (f auditFieldsRun) legacyFacts(t *testing.T) bool {
	old := f.in
	old.broker = f.in.previous
	w := fieldsWriter(old, f.e)
	r := w.rig(t, fieldsReviewEnv)
	by := r.login(writerService, writerLoginAccount, "")
	cli := r.cliPod(by, "facts-old-live-pod")
	a := r.askCLI(cli, "preceding-request", "WRITER_AUTO")
	if a.Grant == nil {
		t.Fatal("preceding broker made no grant")
	}
	var beforeRows string
	var beforeRelation uint32
	var beforeTrigger string
	if r.db.QueryRow(context.Background(), `select pg_relation_filenode('audit'),(select tgenabled::text from pg_trigger where tgrelid='audit'::regclass and tgname='audit_append_only'),(select jsonb_agg(jsonb_build_array(id,ctid::text,at,detail) order by id)::text from audit)`).Scan(&beforeRelation, &beforeTrigger, &beforeRows) != nil {
		t.Fatal("read preceding physical identities")
	}
	var last int64
	if r.db.QueryRow(context.Background(), `select max(id) from audit`).Scan(&last) != nil {
		t.Fatal("read preceding high identity")
	}
	if !fieldsMigrate(t, f.in, r) {
		for property := range f.selected {
			f.unknown(property, "real-expansion", "the supplied migrate command failed")
		}
		return false
	}
	var afterRows string
	var afterRelation uint32
	var afterTrigger string
	if r.db.QueryRow(context.Background(), `select pg_relation_filenode('audit'),(select tgenabled::text from pg_trigger where tgrelid='audit'::regclass and tgname='audit_append_only'),(select jsonb_agg(jsonb_build_array(id,ctid::text,at,detail) order by id)::text from audit where id<=$1)`, last).Scan(&afterRelation, &afterTrigger, &afterRows) != nil {
		t.Fatal("read expanded physical identities")
	}
	indexes := r.count(`select count(*) from pg_index i join pg_class c on c.oid=i.indexrelid where i.indrelid='audit'::regclass and c.relname in('audit_at_id','audit_generation_xact','audit_generation_legacy') and i.indisready and i.indisvalid and not i.indisunique`)
	f.judge("facts-expansion-identity", "real-concurrent-runner-fast-generation-add", beforeRelation == afterRelation && beforeRows == afterRows && beforeTrigger == "O" && afterTrigger == "O" && indexes == 3, "same relation/tuples/ids/at/detail, enabled append-only trigger and all three ready concurrent indexes", map[string]any{"relfilenode_equal": beforeRelation == afterRelation, "tuples_equal": beforeRows == afterRows, "trigger_before_enabled": beforeTrigger == "O", "trigger_after_enabled": afterTrigger == "O", "ready_indexes": indexes})
	legacyCount := r.count(`select count(*) from audit where id<=$1 and facts is null and xact_id is null and source_generation=(select active from audit_generation_registry)`, last)
	f.judge("facts-legacy-null", "preceding-rows-still-null", legacyCount == r.count(`select count(*) from audit where id<=$1`, last), "every preceding row keeps NULL facts and xid in the initial generation", map[string]int{"null_legacy_rows": legacyCount, "preceding_rows": r.count(`select count(*) from audit where id<=$1`, last)})
	// The PREVIOUS PROCESS remains alive throughout migrate. This is its actual CLI release
	// against the expanded table, not a handwritten INSERT approximating an old writer.
	code, _ := r.cli(cli, "WRITER_AUTO", "--reason", "old writer through real expansion", "--", "sh", "-c", "exit 0")
	newOld := r.count(`select count(*) from audit where id>$1 and facts is null and xact_id is not null and source_generation=(select active from audit_generation_registry)`, last)
	f.judge("facts-previous-writer", "live-prior-binary-after-expansion", code == 0 && newOld > 0, "old broker continues serving and its omitted columns receive generation/xid with NULL facts", map[string]int{"cli_exit": code, "old_writer_rows_with_defaults": newOld})
	f.judge("facts-legacy-null", "old-binary-new-row-still-null", newOld > 0 && r.count(`select count(*) from audit where id>$1 and facts is not null`, last) == 0, "old-binary inserts distinguish NULL from explicit empty facts", map[string]int{"null_new_old_rows": newOld, "non_null_new_old_rows": r.count(`select count(*) from audit where id>$1 and facts is not null`, last)})
	w.in = f.in
	r.boot(fieldsReviewEnv)
	if f.selected["facts-reader-contract"] {
		return fieldsReaderContract(f, r)
	}
	return true
}

func fieldsReaderContract(f auditFieldsRun, r *writerRig) bool {
	ctx := context.Background()
	// Insert immutable fixtures with explicit historical at values; no default is changed here.
	// The identifier-before-clock proof reads the installed defaults on a rig of its own.
	at := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	ids := []int64{}
	for range 3 {
		var id int64
		if r.db.QueryRow(ctx, `insert into audit(at,kind,actor,detail) values($1,'launcher_credential.retired','fixture','{}') returning id`, at).Scan(&id) != nil {
			r.t.Fatal("insert closed-period read fixture")
		}
		ids = append(ids, id)
	}
	if !bfrRunCommand(r.t, f.in.broker, r.dbURL, []string{"audit-facts", "backfill"}).complete(-1) {
		f.unknown("facts-reader-contract", "existing-id-cursor-page-and-period-close", "the supplied broker's real backfill did not complete before the read")
		return false
	}
	// The fixtures' period ended two days ago; the tested broker's own mark tick closes it.
	awaitGrantLogPeriodClosed(r.t, r.dbURL, at.Add(time.Hour))
	status, _, first := fieldsGrantLog(r, at, 0, 2)
	nextStatus, _, next := fieldsGrantLog(r, at, ids[1], 2)
	// A period that ends an hour from now has no mark later than its end, so it is still open.
	params := url.Values{"since": {time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)}, "until": {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}
	const reviewer = "system:serviceaccount:example:audit-review"
	token := accountToken(r.t, r.issuer, r.key, reviewer)
	openStatus, _ := writerHTTP(r.t, http.DefaultClient, http.MethodGet, r.front.URL+"/v1/grant-log?"+params.Encode(), "", map[string]string{"Authorization": "Bearer " + token}, nil)
	pageOK := len(first) == 2 && first[0].ID == ids[0] && first[1].ID == ids[1] && len(next) == 1 && next[0].ID == ids[2]
	f.judge("facts-reader-contract", "existing-id-cursor-page-and-period-close", status == 200 && nextStatus == 200 && pageOK && openStatus == 400, "numeric exclusive id cursor and actual page size unchanged, a period a mark has closed answered and one no mark has closed refused", map[string]any{"page_status": status, "next_status": nextStatus, "page_contract_equal": pageOK, "open_period_status": openStatus})
	r.sql(`insert into audit(at,kind,actor,detail) select $1,'launcher_credential.retired','fixture','{}'::jsonb from generate_series(1,1001)`, at)
	if !bfrRunCommand(r.t, f.in.broker, r.dbURL, []string{"audit-facts", "backfill"}).complete(-1) {
		f.unknown("facts-reader-contract", "existing-effective-page-cap", "the supplied broker's real backfill did not complete before the read")
		return false
	}
	capStatus, _, capped := fieldsGrantLog(r, at, 0, 5000)
	f.judge("facts-reader-contract", "existing-effective-page-cap", capStatus == 200 && len(capped) == 1000, "the unchanged route clamps large limits to 1000", map[string]int{"status": capStatus, "events": len(capped)})
	return true
}

func (f auditFieldsRun) atomicFacts(t *testing.T) bool {
	w := fieldsWriter(f.in, f.e)
	r := w.rig(t)
	if !fieldsMigrate(t, f.in, r) {
		f.unknown("facts-atomic", "real-expansion", "the real migrate command failed")
		return false
	}
	fieldsInstallFactsObserver(r)
	by := r.login(writerService, writerLoginAccount, "")
	p := r.enroll(by, "facts-atomic-pod", "", "", "", false)
	a := r.ask(p, "facts-atomic", "WRITER_HUMAN")
	if a.Record == nil {
		t.Fatal("atomic fixture made no canonical record")
	}
	r.sql(`create sequence fields_facts_failure_seen;
		create function fields_facts_failure() returns trigger language plpgsql as $$ begin if new.kind='request.granted' then perform nextval('fields_facts_failure_seen');raise exception 'fixture deferred facts failure' using errcode='23514';end if;return null;end $$;
		create constraint trigger fields_facts_failure after insert on audit deferrable initially deferred for each row execute function fields_facts_failure()`)
	before := r.decisionSnapshot(a.ID)
	observedBefore := r.count(`select count(*) from fields_facts_observation`)
	// The approval page is where a person decides a secret request; the API route refuses it.
	status, location := r.decideOnPage(a, true)
	after := r.decisionSnapshot(a.ID)
	fired := r.count(`select count(*) from fields_facts_failure_seen where is_called`) == 1
	f.judge("facts-atomic", "deferred-real-decision-commit", fired && reflect.DeepEqual(before, after) && observedBefore == r.count(`select count(*) from fields_facts_observation`), "failed COMMIT leaves request, grant, authority events, audit facts and append observations unchanged", map[string]any{"failure_trigger_fired": fired, "all_domain_and_audit_equal": reflect.DeepEqual(before, after), "observer_rows_equal": observedBefore == r.count(`select count(*) from fields_facts_observation`), "page_status": status, "page_refused": strings.Contains(location, "&refused=")})
	return true
}

func (f auditFieldsRun) xidBeforeClock(t *testing.T) bool {
	w := fieldsWriter(f.in, f.e)
	r := w.rig(t)
	if !fieldsMigrate(t, f.in, r) {
		f.unknown("xid-before-clock", "real-expansion", "the supplied migrate command failed")
		return false
	}
	ctx := context.Background()
	// Use pg_get_expr of the INSTALLED at default. Calling audit_at by name would let a
	// direct-clock-default mutant pass. Nothing here assumes column-default evaluation order.
	var atDefault, xidDefault string
	if r.db.QueryRow(ctx, `select pg_get_expr(d.adbin,d.adrelid) from pg_attrdef d join pg_attribute a on a.attrelid=d.adrelid and a.attnum=d.adnum where a.attrelid='audit'::regclass and a.attname='at'`).Scan(&atDefault) != nil {
		t.Fatal("read installed timestamp default")
	}
	if r.db.QueryRow(ctx, `select pg_get_expr(d.adbin,d.adrelid) from pg_attrdef d join pg_attribute a on a.attrelid=d.adrelid and a.attnum=d.adnum where a.attrelid='audit'::regclass and a.attname='xact_id'`).Scan(&xidDefault) != nil {
		t.Fatal("read installed xid default")
	}
	probe, err := pgx.Connect(ctx, r.dbURL)
	if err != nil {
		t.Fatal("open XID-free probe connection")
	}
	defer probe.Close(ctx)
	tx, err := probe.Begin(ctx)
	if err != nil {
		t.Fatal("begin XID-free probe")
	}
	defer tx.Rollback(ctx)
	var before, after *string
	if tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned()::text`).Scan(&before) != nil {
		t.Fatal("observe initial XID state")
	}
	var at time.Time
	if tx.QueryRow(ctx, "select "+atDefault).Scan(&at) != nil {
		t.Fatal("execute installed at default")
	}
	if tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned()::text`).Scan(&after) != nil {
		t.Fatal("observe post-clock XID state")
	}
	// Another connection reads the clock, then allocates its marker XID, before this
	// transaction evaluates the xid default. Bare clock_timestamp therefore gets a later
	// XID paired with an earlier timestamp and fails this exact controlled interleaving.
	var markerAt time.Time
	var markerXID string
	if r.db.QueryRow(ctx, `select clock_timestamp()`).Scan(&markerAt) != nil {
		t.Fatal("read marker clock")
	}
	if r.db.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&markerXID) != nil {
		t.Fatal("allocate marker transaction id")
	}
	var ownXID string
	var lower bool
	if tx.QueryRow(ctx, "select ("+xidDefault+")::text").Scan(&ownXID) != nil {
		t.Fatal("execute installed xid default")
	}
	if r.db.QueryRow(ctx, `select $1::text::xid8<$2::text::xid8`, ownXID, markerXID).Scan(&lower) != nil {
		t.Fatal("compare observed transaction ordering")
	}
	f.judge("xid-before-clock", "installed-default-before-marker-before-xid-expression", before == nil && after != nil && lower && at.Before(markerAt), "installed at default assigns XID before clock; marker allocated before separate xid-default evaluation remains later", map[string]any{"initially_xid_free": before == nil, "assigned_after_timestamp": after != nil, "probe_xid_before_marker": lower, "probe_clock_before_marker": at.Before(markerAt)})
	return true
}
