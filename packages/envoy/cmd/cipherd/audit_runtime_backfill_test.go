//go:build multiprocess

package main

//ci:reads packages/envoy/scripts/testdata/audit-mutants/backfill-*.patch TestAuditRuntimeBackfill judges the same properties against each supplied control binary
//ci:reads packages/envoy/scripts/testdata/audit-seeds/backfill-*.seed TestAuditRuntimeBackfill injects only the closed seeded faults
//ci:reads packages/envoy/internal/cipher/store/testdata/audit_partition_by_month.sql bfrPartition applies the actual isolated conversion through psql

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/gcstest"
)

var bfrProperties = []string{
	"backfill-projection", "backfill-redaction", "backfill-winner", "backfill-null-eligibility",
	"backfill-rollout-row", "backfill-completion", "backfill-authority", "backfill-cancel",
	"backfill-batch-atomicity", "backfill-byte-cut-single-walk", "backfill-generation-tie-single-walk",
	"backfill-original-bytes", "backfill-archive-v1", "backfill-reader-contract",
	"backfill-database-only", "backfill-partitioned", "backfill-copied-timing",
}

type bfrScenario struct {
	in       auditInputs
	e        *auditEvidence
	selected map[string]bool
	seed     string
}

func TestAuditRuntimeBackfill(t *testing.T) {
	// Not parallel: copied-corpus timing and the five-second process cancellation bound exclude competing package tests.
	if !auditChild() {
		runAuditScenario(t, "backfill")
		return
	}
	in := childInputs(t)
	allowed := append(append([]string(nil), bfrProperties...), "seed-fault-observed")
	b := bfrScenario{in: in, e: openAuditEvidence(t, in), selected: runtimeProperties(t, allowed...), seed: os.Getenv("AUDIT_SEED")}
	switch b.seed {
	case "":
	case "backfill-restricted-insert":
		if !b.selected["backfill-authority"] {
			t.Fatal("the restricted-INSERT seed requires backfill-authority")
		}
	case "backfill-deferred-commit":
		if !b.selected["backfill-batch-atomicity"] {
			t.Fatal("the deferred-COMMIT seed requires backfill-batch-atomicity")
		}
	default:
		t.Fatal("unknown backfill seed")
	}
	if !(auditFieldsRun{in: in, e: b.e, selected: b.selected}).tools(true) {
		return
	}
	finished := true
	run := func(name string, f func(*testing.T)) {
		complete := false
		t.Run(name, func(t *testing.T) { f(t); complete = true })
		finished = finished && complete
	}
	if b.any("backfill-projection", "backfill-redaction", "backfill-winner", "backfill-null-eligibility", "backfill-rollout-row", "backfill-original-bytes", "backfill-archive-v1", "backfill-reader-contract", "backfill-database-only", "backfill-partitioned") {
		run("prior-writer-expansion-and-compatible-readers", b.compatibility)
	}
	if b.selected["backfill-authority"] {
		run("actual-restricted-login", b.authority)
	}
	if b.any("backfill-cancel", "backfill-database-only") {
		run("signal-held-active-batch", b.cancellation)
	}
	if b.selected["backfill-batch-atomicity"] {
		run("deferred-commit-rollback-and-retry", b.atomicity)
	}
	if b.selected["backfill-completion"] {
		run("lower-id-commits-behind-walk", b.lateCommit)
	}
	if b.selected["backfill-byte-cut-single-walk"] || b.selected["backfill-generation-tie-single-walk"] {
		run("quiescent-byte-cut-and-partition-generation-tie", b.singleWalk)
	}
	if b.selected["backfill-copied-timing"] {
		run("logical-copy-two-million-row-timing", b.copiedTiming)
	}
	// Intended assertions fail controls. Only a fatal setup, panic or skip makes a run incomplete.
	if finished {
		b.e.record("", "scenario-complete", auditPass, true, true)
	}
}

func (b bfrScenario) any(properties ...string) bool {
	for _, p := range properties {
		if b.selected[p] {
			return true
		}
	}
	return false
}

func (b bfrScenario) judge(p, name string, ok bool, expected, observed any) {
	if b.selected[p] {
		b.e.judge(auditProperty(p), name, ok, expected, observed)
	}
}

func (b bfrScenario) fresh(t *testing.T) *writerRig {
	w := fieldsWriter(b.in, b.e)
	w.selected = map[string]bool{}
	r := w.rig(t, fieldsReviewEnv)
	if !fieldsMigrate(t, b.in, r) {
		t.Fatal("the actual expansion command failed")
	}
	return r
}

func bfrStop(r *writerRig) {
	if r.broker != nil {
		r.broker.Terminate(r.t)
		if r.broker.AwaitExit(r.t) != nil {
			r.t.Fatal("stop the scenario's actual serving broker")
		}
		r.broker = nil
	}
}

func bfrActive(r *writerRig) string {
	var active string
	if r.db.QueryRow(context.Background(), `select active::text from audit_generation_registry`).Scan(&active) != nil {
		r.t.Fatal("read active fixture generation")
	}
	return active
}

func (b bfrScenario) rotate(r *writerRig) string {
	next := uuid.NewString()
	p := bfrRunCommand(r.t, b.in.broker, r.dbURL, []string{"audit-generation", "rotate", next})
	if p.code != 0 || bfrActive(r) != next {
		r.t.Fatal("the real generation rotation failed")
	}
	return next
}

func bfrRows(r *writerRig, n int, enrollment, request string) []int64 {
	rows, err := r.db.Query(context.Background(), `insert into audit(kind,actor,enrollment_id,request_id,detail)
		select 'grant.revoked','broker',nullif($2,'')::uuid,nullif($3,'')::uuid,'{}'::jsonb from generate_series(1,$1::int) returning id`, n, enrollment, request)
	if err != nil {
		r.t.Fatal("append scenario-owned old-writer-form fixtures")
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) != nil {
			r.t.Fatal("read fixture identity")
		}
		ids = append(ids, id)
	}
	if rows.Err() != nil {
		r.t.Fatal("read fixture identities")
	}
	slices.Sort(ids)
	return ids
}

func (b bfrScenario) compatibility(t *testing.T) {
	known, text := fieldsKnownCredentials()
	old := b.in
	old.broker = b.in.previous
	w := fieldsWriter(old, b.e)
	w.selected = map[string]bool{}
	r := w.rig(t, fieldsReviewEnv)
	by := r.login(writerService, writerLoginAccount, "")
	p := r.enroll(by, "backfill-prior-authority", "", "", "", false)
	a := fieldsSignedAsk(r, p, "WRITER_HUMAN", "legacy reason "+text)
	if a.Record == nil {
		t.Fatal("the real prior writer made no authority record")
	}
	authority := fieldsReadAuthority(r, a.ID)
	legacy := r.count(`select count(*) from audit`)
	if !fieldsMigrate(t, b.in, r) {
		t.Fatal("the real expansion command failed on the preceding schema")
	}
	cli := r.cliPod(by, "backfill-prior-cli")
	code, _ := r.cli(cli, "WRITER_AUTO", "--reason", "rollout reason "+text, "--", "sh", "-c", "exit 0")
	if code != 0 {
		t.Fatal("real previous-writer release failed after expansion")
	}
	rollout := bfrIDs(r, `facts is null and xact_id is not null`)
	g0 := bfrActive(r)
	g1 := b.rotate(r)
	code, _ = r.cli(cli, "WRITER_AUTO", "--reason", "second generation "+text, "--", "sh", "-c", "exit 0")
	if code != 0 {
		t.Fatal("real previous writer failed in the second generation")
	}
	w.in = b.in
	r.boot(fieldsReviewEnv)
	current := r.login(writerService, writerLoginAccount, "-head")
	newCLI := r.cliPod(current, "backfill-current-cli")
	_ = r.askCLI(newCLI, "inline", "WRITER_AUTO")
	empty := r.count(`select count(*) from audit where facts='{}'::jsonb`)
	inline := r.count(`select count(*) from audit where facts is not null and facts<>'{}'::jsonb`)
	// A closed-period HTTP fixture keeps the current numeric cursor and cap observable without changing any default.
	at := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	bfrExec(t, r.db, `insert into audit(at,kind,actor,enrollment_id,request_id,detail) select $1,'request.created','fixture',$2,$3,'{}'::jsonb from generate_series(1,1003)`, at, p.enrollmentID, a.ID)
	var statusBefore int
	var bodyBefore []byte
	var envelopeBefore map[string]json.RawMessage
	var codeBefore, errorBefore string
	var decodedBefore, eventsBefore, partBefore, errorOnlyBefore, previousReady bool
	numericIDs := func(page []store.GrantLogEvent) bool {
		for i := 1; i < len(page); i++ {
			if page[i-1].ID >= page[i].ID {
				return false
			}
		}
		return true
	}
	lastID := func(page []store.GrantLogEvent) int64 {
		if len(page) == 0 {
			return 0
		}
		return page[len(page)-1].ID
	}
	// nextAfter decodes a successful page's own next_after as a JSON integer. A missing, null,
	// fractional, string or out-of-range cursor is not decoded.
	nextAfter := func(body []byte) (int64, bool) {
		var page struct {
			Next *int64 `json:"next_after"`
		}
		if json.Unmarshal(body, &page) != nil || page.Next == nil {
			return 0, false
		}
		return *page.Next, true
	}
	// readerPages is one reader's first page at one stage and the tail read after that page's
	// returned next_after. Its raw bodies stay private to the equality checks.
	type readerPages struct {
		status, tailStatus int
		body, tailBody     []byte
		page, tail         []store.GrantLogEvent
		next, tailNext     int64
		nextOK, tailNextOK bool
	}
	// The tail resumes only after the cursor the first page returned: a missing or malformed
	// cursor reads no tail, and no locally computed id stands in for it.
	readPages := func() readerPages {
		var o readerPages
		o.status, o.body, o.page = fieldsGrantLog(r, at, 0, 5000)
		if o.status == 200 {
			o.next, o.nextOK = nextAfter(o.body)
		}
		if o.nextOK {
			o.tailStatus, o.tailBody, o.tail = fieldsGrantLog(r, at, o.next, 1000)
			if o.tailStatus == 200 {
				o.tailNext, o.tailNextOK = nextAfter(o.tailBody)
			}
		}
		return o
	}
	// paged holds the 1000-row cap and numeric id order, each returned next_after equal to its
	// page's final event id, and a tail of three that starts strictly after the first page's cursor.
	paged := func(o readerPages) bool {
		return o.status == 200 && len(o.page) == 1000 && numericIDs(o.page) && o.nextOK && o.next == lastID(o.page) &&
			o.tailStatus == 200 && len(o.tail) == 3 && o.tail[0].ID > o.next && numericIDs(o.tail) && o.tailNextOK && o.tailNext == lastID(o.tail)
	}
	// pagesSeen is a reader's evidence: statuses, counts, cursor numbers and booleans, never a body.
	pagesSeen := func(o readerPages) map[string]any {
		return map[string]any{"statuses": []int{o.status, o.tailStatus}, "events": []int{len(o.page), len(o.tail)}, "next_after": []int64{o.next, o.tailNext}, "next_after_decoded": []bool{o.nextOK, o.tailNextOK}, "last_ids": []int64{lastID(o.page), lastID(o.tail)}, "paged": paged(o)}
	}
	var oldBefore, strictAfter readerPages
	previousExpected := "the pinned previous HTTP reader keeps its 1000-row cap and numeric id order, answers next_after equal to each page's final event id, reads a tail of three strictly after the first page's returned next_after, and gives equal page and tail answers before and after side-table facts appear"
	observePrevious := func(name string, observe func()) bool {
		bfrStop(r)
		complete := false
		// A failed previous-binary boot must record UNKNOWN without replacing it with the head.
		t.Run(name, func(t *testing.T) {
			parent := r.t
			r.t = t
			defer func() { r.t = parent }()
			defer bfrStop(r)
			w.in = old
			r.boot(fieldsReviewEnv)
			observe()
			bfrStop(r)
			complete = true
		})
		w.in = b.in
		if !complete {
			b.e.unknown("backfill-reader-contract", "previous-reader-side-table-arrival", previousExpected, "the pinned previous broker did not complete its boot/read observation")
		}
		return complete
	}
	if b.selected["backfill-reader-contract"] {
		statusBefore, bodyBefore, _ = fieldsGrantLog(r, at, 0, 5000)
		decodedBefore = json.Unmarshal(bodyBefore, &envelopeBefore) == nil &&
			json.Unmarshal(envelopeBefore["code"], &codeBefore) == nil &&
			json.Unmarshal(envelopeBefore["error"], &errorBefore) == nil
		_, eventsBefore = envelopeBefore["events"]
		_, partBefore = envelopeBefore["part"]
		// Only the error envelope is allowed: no part, cursor or other success framing.
		errorOnlyBefore = decodedBefore && len(envelopeBefore) == 2
		info, err := os.Stat(b.in.previous)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			b.e.unknown("backfill-reader-contract", "previous-reader-side-table-arrival", previousExpected, "the pinned previous broker executable is missing or not executable")
		} else {
			previousReady = observePrevious("previous-reader-before-backfill", func() {
				oldBefore = readPages()
			})
		}
		w.in = b.in
		r.boot(fieldsReviewEnv)
	}
	bucket := gcstest.ServeGCS(t, "backfill-compatible-archive")
	var archived map[int64][]byte
	archiveOK := true
	if b.selected["backfill-archive-v1"] {
		r.boot("BROKER_AUDIT_EXPORT_BUCKET=backfill-compatible-archive", "BROKER_AUDIT_TEST_GCS_URL="+bucket.URL())
		var valid bool
		archived, _, valid = fieldsWaitArchive(r, bucket)
		archiveOK = valid
	}
	bfrStop(r)
	if b.selected["backfill-database-only"] {
		usage := bfrRunCommand(t, b.in.broker, r.dbURL, []string{"audit-facts", "backfill", "select 1"})
		b.judge("backfill-database-only", "fixed-command-no-sql-argument", usage.code == 2 && usage.stdout == "" && strings.Count(usage.stderr, "\n") == 1, "extra argv, including general SQL, is usage and produces no receipt", map[string]any{"exit": usage.code, "stdout_empty": usage.stdout == "", "stderr_lines": strings.Count(usage.stderr, "\n")})
	}
	before := bfrOriginal(t, r.db)
	bfrExpected(t, r.db)
	eligible := bfrMissing(r)
	first := b.command(t, r, "initial", nil)
	mismatches, count, matches := bfrCompare(t, r.db, known)
	b.judge("backfill-projection", "canonical-migration-time-snapshot", first.complete(eligible) && mismatches == 0 && count == eligible, "every legacy side-table row equals the independent preceding join at migration time", map[string]any{"eligible": eligible, "frozen": count, "mismatches": mismatches, "receipt_valid": first.valid, "initial_generations": []string{g0, g1}, "prior_rows": legacy})
	b.judge("backfill-redaction", "frozen-known-shape-projections", count > 0 && matches == 0, "no known-shape sentinel in any frozen caller-text projection", map[string]any{"rows": count, "sentinel_matches": matches})
	wrongNull := r.count(`select count(*) from audit a left join audit_facts_backfill b on b.source_generation=a.source_generation and b.audit_id=a.id where a.facts is null and (b.audit_id is null or (a.request_id is not null and b.facts='{}'::jsonb))`)
	wrongInline := r.count(`select count(*) from audit a join audit_facts_backfill b on b.source_generation=a.source_generation and b.audit_id=a.id where a.facts is not null`)
	b.judge("backfill-null-eligibility", "sql-null-is-not-explicit-empty", eligible > 0 && empty > 0 && inline > 0 && wrongNull == 0 && wrongInline == 0, "only NULL facts are filled, keyed legacy rows are not empty, inline facts stay inline", map[string]any{"eligible": eligible, "explicit_empty": empty, "new_inline": inline, "wrong_null": wrongNull, "backfilled_inline": wrongInline})
	filledRollout := bfrFilledIDs(r, rollout)
	b.judge("backfill-rollout-row", "real-old-writer-with-xid", len(rollout) > 0 && filledRollout == len(rollout), "all actual previous-binary rollout rows with non-NULL xid receive facts", map[string]int{"rollout_rows": len(rollout), "filled": filledRollout})
	if b.selected["backfill-reader-contract"] {
		var oldAfter readerPages
		if previousReady {
			previousReady = observePrevious("previous-reader-after-backfill", func() {
				oldAfter = readPages()
			})
		}
		r.boot(fieldsReviewEnv)
		strictAfter = readPages()
		b.judge("backfill-reader-contract", "strict-missing-facts-then-frozen-numeric-pages", statusBefore == 500 && decodedBefore && codeBefore == "AUDIT_FACTS_MISSING" && !eventsBefore && !partBefore && errorOnlyBefore && paged(strictAfter), "the tested HTTP reader refuses missing facts with HTTP 500 AUDIT_FACTS_MISSING and only the code/error envelope, with no events, part or partial-success payload, then returns 1000 frozen events in numeric id order with next_after equal to the final event id, and a tail of three strictly after that returned next_after whose own next_after is its final event id", map[string]any{"error_status": statusBefore, "error_decoded": decodedBefore, "error_code": codeBefore, "error_events_present": eventsBefore, "error_part_present": partBefore, "error_envelope_only": errorOnlyBefore, "after_backfill": pagesSeen(strictAfter)})
		if previousReady {
			b.judge("backfill-reader-contract", "previous-reader-side-table-arrival", paged(oldBefore) && paged(oldAfter) && fieldsEqualJSON(oldBefore.body, oldAfter.body) && fieldsEqualJSON(oldBefore.tailBody, oldAfter.tailBody), previousExpected, map[string]any{"before_backfill": pagesSeen(oldBefore), "after_backfill": pagesSeen(oldAfter), "answer_equal": fieldsEqualJSON(oldBefore.body, oldAfter.body), "tail_answer_equal": fieldsEqualJSON(oldBefore.tailBody, oldAfter.tailBody)})
		}
		bfrStop(r)
	}
	winners := bfrWinners(t, r.db)
	repeat := b.command(t, r, "no-op-repeat", nil)
	b.judge("backfill-winner", "no-op-repeat", repeat.complete(0) && reflect.DeepEqual(winners, bfrWinners(t, r.db)), "repeat inserts zero and preserves every first facts/frozen_at winner", map[string]any{"inserted": repeat.receipt.Inserted, "winners_unchanged": reflect.DeepEqual(winners, bfrWinners(t, r.db))})
	bfrExec(t, r.db, `update requests set state='expired',decision_detail='later model detail',decided_by='later-actor',allowed_approver='later@example.com',lifetime_seconds=7;
		update request_secrets set decision='deny';update enrollments set operator='later@example.com',session_id='later-'||id::text,runtime_id='later-'||id::text;update launcher_credentials set service='later-service'`)
	changed := b.command(t, r, "live-domain-changes", nil)
	b.judge("backfill-winner", "live-domain-changes", changed.complete(0) && reflect.DeepEqual(winners, bfrWinners(t, r.db)), "live join changes never replace stored winners or freeze times", map[string]any{"inserted": changed.receipt.Inserted, "winners_unchanged": reflect.DeepEqual(winners, bfrWinners(t, r.db))})
	if b.selected["backfill-reader-contract"] {
		r.boot(fieldsReviewEnv)
		status, repeatBody, repeatPage := fieldsGrantLog(r, at, 0, 5000)
		b.judge("backfill-reader-contract", "strict-repeat-after-live-domain-changes", status == 200 && bytes.Equal(strictAfter.body, repeatBody) && numericIDs(repeatPage), "the tested HTTP reader repeats the complete post-backfill response byte for byte after live-domain changes, including frozen provenance", map[string]any{"status": status, "body_bytes": []int{len(strictAfter.body), len(repeatBody)}, "bytes_equal": bytes.Equal(strictAfter.body, repeatBody)})
		bfrStop(r)
	}
	// requests.reason, canonical bodies, signed requests and their hashes were not changed by the domain mutation.
	unchanged := before == bfrOriginal(t, r.db) && reflect.DeepEqual(authority, fieldsReadAuthority(r, a.ID))
	b.judge("backfill-original-bytes", "all-command-boundaries", unchanged, "all audit fields, inline facts, signed authority and canonical bytes are unchanged", map[string]any{"original_bytes_equal": before == bfrOriginal(t, r.db), "authority_equal": reflect.DeepEqual(authority, fieldsReadAuthority(r, a.ID))})
	if b.selected["backfill-winner"] {
		b.race(t, r, winners)
	}
	if b.selected["backfill-partitioned"] {
		bfrPartition(t, b.in, r)
		bfrRows(r, 5, "", "")
		partitioned := b.command(t, r, "partitioned", nil)
		b.judge("backfill-partitioned", "same-command-after-conversion", partitioned.complete(5) && bfrMissing(r) == 0 && bfrKeeps(winners, bfrWinners(t, r.db)), "the same binary fills the partitioned form and preserves earlier winners", map[string]any{"remaining": bfrMissing(r), "inserted": partitioned.receipt.Inserted, "winners_kept": bfrKeeps(winners, bfrWinners(t, r.db))})
	}
	if b.selected["backfill-archive-v1"] {
		// Replay the SAME immutable source against the SAME conditional-create objects. No audit row is rewritten.
		bfrExec(t, r.db, `update audit_export_cursor set phase='legacy',xact_id=null,last_id=0,confirmed_object=null,confirmed_object_generation=null`)
		r.boot()
		after, _, valid := fieldsWaitArchive(r, bucket)
		same := len(archived) > 0
		for id, raw := range archived {
			if !bytes.Equal(raw, after[id]) {
				same = false
			}
		}
		b.judge("backfill-archive-v1", "same-v1-bytes-on-reconciliation", archiveOK && valid && same, "re-rendered archive v1 rows remain byte-identical after backfill and live-domain changes", map[string]any{"original_rows": len(archived), "rows_after": len(after), "original_v1_bytes_equal": same, "reconciled": valid})
	}
}

func (b bfrScenario) singleWalk(t *testing.T) {
	r := b.fresh(t)
	by := r.login(writerService, writerLoginAccount, "")
	p := r.enroll(by, "backfill-wide", "", "", "", false)
	a := fieldsSignedAsk(r, p, "WRITER_HUMAN", "wide fixture signed reason")
	bfrStop(r)
	// The source is deliberately wide, not multiplied across the bulk corpus. Signed authority stays fixed.
	bfrExec(t, r.db, `update requests set decision_detail=repeat('wide-界',1500000) where id=$1`, a.ID)
	if b.selected["backfill-byte-cut-single-walk"] {
		bfrRows(r, 1, p.enrollmentID, a.ID)
		bfrRows(r, 2001, "", "")
		relay, dsn := bfrRelay(t, r.dbURL)
		result := b.commandDSN(t, r, "byte-cut-single-walk", dsn, nil)
		counts := bfrCountStatements(relay)
		dimensions := bfrBatchDimensions(t, r.db)
		b.judge("backfill-byte-cut-single-walk", "first-fresh-count-is-zero", result.complete(-1) && bfrMissing(r) == 0 && counts == 1 && dimensions["largest_complete_row_bytes"].(int64) > 8<<20, "quiescent byte-cut corpus finishes at the first fresh missing-facts count", map[string]any{"count_statements": counts, "remaining": bfrMissing(r), "complete": result.receipt.Complete, "batch_dimensions": dimensions})
	}
	if b.selected["backfill-generation-tie-single-walk"] {
		// First fill ordinary rows so the tie is the only newly eligible wide pair.
		_ = b.command(t, r, "tie-prefix", nil)
		bfrPartition(t, b.in, r)
		g0 := bfrActive(r)
		next := "ffffffff-ffff-4fff-bfff-ffffffffffff"
		if strings.Compare(g0, next) >= 0 {
			t.Fatal("fixture rotation UUID does not sort after its predecessor")
		}
		ids := bfrRows(r, 1, p.enrollmentID, a.ID)
		firstID := ids[0]
		rotation := bfrRunCommand(t, b.in.broker, r.dbURL, []string{"audit-generation", "rotate", next})
		if rotation.code != 0 {
			t.Fatal("partitioned tie rotation failed")
		}
		bfrExec(t, r.db, `insert into audit(id,kind,actor,detail) values($1,'grant.revoked','fixture','{}'::jsonb)`, firstID)
		bfrRows(r, 2001, "", "")
		relay, dsn := bfrRelay(t, r.dbURL)
		result := b.commandDSN(t, r, "generation-tie-single-walk", dsn, nil)
		var tied, filled int
		if r.db.QueryRow(context.Background(), `select count(*),count(b.audit_id) from audit a left join audit_facts_backfill b on b.source_generation=a.source_generation and b.audit_id=a.id where a.id=$1`, firstID).Scan(&tied, &filled) != nil {
			t.Fatal("read partition generation tie")
		}
		counts := bfrCountStatements(relay)
		dimensions := bfrBatchDimensions(t, r.db)
		b.judge("backfill-generation-tie-single-walk", "partitioned-tie-straddles-byte-cut", result.complete(-1) && tied == 2 && filled == 2 && bfrMissing(r) == 0 && counts == 1 && dimensions["largest_complete_row_bytes"].(int64) > 8<<20, "both same-id generations across the byte-cut boundary are filled in one walk", map[string]any{"same_id_rows": tied, "filled": filled, "first_postwalk_count_executions": counts, "remaining": bfrMissing(r), "batch_dimensions": dimensions})
	}
}

func bfrCountStatements(relay *pgrelay.Relay) int {
	n := 0
	for _, s := range relay.Statements() {
		sql := strings.ToLower(s.SQL)
		if strings.Contains(sql, "count(*)") && strings.Contains(sql, "audit_generations") && strings.Contains(sql, "audit_facts_backfill") {
			n++
		}
	}
	return n
}

func bfrPartition(t *testing.T, in auditInputs, r *writerRig) {
	t.Helper()
	path := filepath.Join(in.source, "packages/envoy/internal/cipher/store/testdata/audit_partition_by_month.sql")
	if code, _ := bfrPG(t, r.dbURL, filepath.Dir(path), false, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-f", path); code != 0 {
		t.Fatal("the actual isolated partition conversion failed")
	}
	if r.count(`select count(*) from pg_partitioned_table where partrelid='audit'::regclass`) != 1 {
		t.Fatal("conversion did not produce the partitioned form")
	}
}
