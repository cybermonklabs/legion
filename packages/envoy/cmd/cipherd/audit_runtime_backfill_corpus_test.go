//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const bfrCorpusSeed = 712324
const bfrCorpusRows = 2_000_000
const bfrCorpusIdentities = 10_000

func (b bfrScenario) copiedTiming(t *testing.T) {
	prepared := time.Now()
	// Each phase is recorded as it ends, so a run that a guard stops still shows where its time went.
	phase := func(name string) {
		b.e.record("", "copied-phase-"+name, auditPass, "information: when this phase of the copied-corpus timing ended, outside any claim", map[string]any{"seconds_since_start": time.Since(prepared).Seconds()})
	}
	corpus, templates, captureIdentity, ok := b.captureTemplates(t)
	if !ok {
		return
	}
	phase("templates-read")
	// The corpus holds every kind the previous release's capture holds, and no other.
	templateKinds := map[string]bool{}
	for _, row := range templates {
		templateKinds[row.Kind] = true
	}
	old := b.in
	old.broker = b.in.previous
	w := fieldsWriter(old, b.e)
	w.selected = map[string]bool{}
	r := w.rig(t, fieldsReviewEnv)
	by := r.login(writerService, writerLoginAccount, "")
	p := r.enroll(by, "backfill-corpus-source", "", "", "", false)
	a := fieldsSignedAsk(r, p, "WRITER_HUMAN", "immutable source authority")
	if a.Record == nil {
		t.Fatal("the preceding source writer made no authority record")
	}
	bfrStop(r)
	if r.count(`select count(*) from information_schema.columns where table_name='audit' and column_name in('facts','xact_id','source_generation')`) != 0 {
		t.Fatal("copied corpus source is not the preceding schema")
	}
	bfrExpandCorpus(t, r, p, a, templates, corpus.Substitutions)
	phase("corpus-expanded")
	const analyzeTables = `analyze audit;analyze enrollments;analyze requests;analyze request_secrets`
	bfrExec(t, r.db, analyzeTables)
	priorOriginal := bfrOriginal(t, r.db)
	priorCount := r.count(`select count(*) from audit`)
	preparation := time.Since(prepared)
	phase("corpus-prepared")
	// The destination is EMPTY. This is a logical dump/restore, not a createdb -T copy of the corpus.
	destination := storetest.Empty(t)
	copyStart := time.Now()
	copyBytes, dumpVersion := bfrLogicalCopy(t, storetest.AdminURL(t, r.dbURL), destination.AdminURL)
	copyElapsed := time.Since(copyStart)
	phase("logical-copy")
	copied := connectToBroker(t, destination.AdminURL)
	if bfrOriginal(t, copied) != priorOriginal {
		t.Fatal("logical copy changed original audit or signed authority bytes")
	}
	_ = r.db.Close(context.Background())
	r.db, r.dbURL = copied, destination.ServingURL
	for i, value := range r.env {
		if strings.HasPrefix(value, "BROKER_DATABASE_URL=") {
			r.env[i] = "BROKER_DATABASE_URL=" + destination.ServingURL
		}
	}
	// The previous real writer remains alive while the real expansion runs on the DESTINATION.
	r.boot(fieldsReviewEnv)
	if !fieldsMigrate(t, b.in, r) {
		t.Fatal("actual expansion failed on the restored destination")
	}
	phase("destination-expanded")
	cli := r.cliPod(by, "backfill-copied-old-writer")
	code, _ := r.cli(cli, "WRITER_AUTO", "--reason", "old writer after logical restore", "--", "sh", "-c", "exit 0")
	if code != 0 {
		t.Fatal("previous binary did not write through the restored expansion")
	}
	oldXid := r.count(`select count(*) from audit where facts is null and xact_id is not null`)
	b.rotate(r)
	code, _ = r.cli(cli, "WRITER_AUTO", "--reason", "old writer in the copied second generation", "--", "sh", "-c", "exit 0")
	if code != 0 {
		t.Fatal("previous binary did not write in the copied second generation")
	}
	w.in = b.in
	r.boot(fieldsReviewEnv)
	headLogin := r.login(writerService, writerLoginAccount, "-copy-head")
	headCLI := r.cliPod(headLogin, "backfill-copied-current-writer")
	_ = r.askCLI(headCLI, "copied-new-inline", "WRITER_AUTO")
	widePod := r.enroll(headLogin, "backfill-copied-wide", "", "", "", false)
	wideRequest := fieldsSignedAsk(r, widePod, "WRITER_HUMAN", "signed bounded oversized-fixture reason")
	bfrStop(r)
	phase("writers-wrote")
	// One dedicated wide migration-time fact. It is not multiplied into two million audit rows.
	bfrExec(t, r.db, `update requests set decision_detail=repeat('wide-界',1500000) where id=$1`, wideRequest.ID)
	bfrRows(r, 1, widePod.enrollmentID, wideRequest.ID)
	// The dump omits planner statistics. Analyze the destination before the oracle's correlated
	// join, as the source was analyzed before the dump.
	bfrExec(t, r.db, analyzeTables)
	phase("destination-analyzed")
	known, _ := fieldsKnownCredentials()
	bfrExpected(t, r.db)
	phase("expected-facts-captured")
	dimensions := bfrCorpusDimensions(t, r)
	phase("dimensions-captured")
	original := bfrOriginal(t, r.db)
	phase("original-bytes-captured")
	eligible := bfrMissing(r)
	preexisting := r.count(`select count(*) from audit_facts_backfill`)
	b.e.record("", "copied-corpus-prepared", auditPass, "scenario-owned prior-schema data logically copied before real destination expansion", map[string]any{"seed": bfrCorpusSeed, "source_fixture": captureIdentity, "source_rows": priorCount, "source_identities": bfrCorpusIdentities, "prepared_ns": preparation.Nanoseconds(), "logical_copy_ns": copyElapsed.Nanoseconds(), "logical_dump_bytes": copyBytes, "pg_dump_version": dumpVersion, "copy_original_bytes_equal": true, "old_writer_rows_with_xid": oldXid, "side_table_preexistence": preexisting, "dimensions": dimensions})
	// Time a complete initial pass over the full copied corpus, not an extrapolation from an interrupted prefix.
	observed, measuredDSN := bfrRelay(t, destination.MigrationURL)
	full := b.start(t, measuredDSN).result(t)
	b.recordRun("copied-initial-complete", full)
	phase("initial-complete")
	originalAfterFull := original == bfrOriginal(t, r.db)
	initialWinners := bfrWinnerWitness(t, r.db)

	// Retry still walks the entire copied history, including more than 2M existing winners.
	// Only this scenario-owned addition and its last-batch hold are outside the measured intervals.
	retryPrepared := time.Now()
	ids := bfrRows(r, 1003, "", "")
	retryEligible := bfrMissing(r)
	original = bfrOriginal(t, r.db)
	holder := bfrHold(t, r, ids[len(ids)-1])
	retryPreparation := time.Since(retryPrepared)
	interrupted := b.start(t, measuredDSN)
	_ = bfrWaiters(t, r, holder, 1)
	signalled := time.Now()
	if interrupted.cmd.Process.Signal(syscall.SIGTERM) != nil {
		t.Fatal("interrupt measured retry during its held active batch")
	}
	bounded := true
	select {
	case <-interrupted.done:
	case <-time.After(5 * time.Second):
		bounded = false
		_ = interrupted.cmd.Process.Kill()
		<-interrupted.done
	}
	first := interrupted.result(t)
	bfrDropHold(t, r, holder)
	b.recordRun("copied-retry-interrupted", first)
	phase("retry-interrupted")
	partial := r.count(`select count(*) from audit_facts_backfill`) - initialWinners.count
	witness, initialKept := initialWinners.witnessKeeping(t, r.db)
	originalAfterFirst := original == bfrOriginal(t, r.db)
	retry := b.start(t, measuredDSN).result(t)
	b.recordRun("copied-interrupted-retry-resumed", retry)
	phase("retry-resumed")
	all, keptAfterRetry := witness.witnessKeeping(t, r.db)
	originalAfterRetry := original == bfrOriginal(t, r.db)
	repeat := b.start(t, measuredDSN).result(t)
	b.recordRun("copied-no-op-repeat", repeat)
	phase("no-op-repeat")
	originalAfterRepeat := original == bfrOriginal(t, r.db)
	allWinnersKept := all.kept(t, r.db)
	mismatches, frozen, matches := bfrCompare(t, r.db, known)
	bounds := bfrBatchBounds(t, r.db)
	batchDimensions := bfrBatchDimensions(t, r.db)
	transactions := observed.Transactions()
	b.e.record("", "copied-command-transactions", auditPass, "actual backend BEGIN-to-COMMIT/ROLLBACK intervals, not durations inferred from parameters", map[string]any{
		"initial": bfrBatchTrace(transactions, full), "interrupted_retry": bfrBatchTrace(transactions, first), "resumed_retry": bfrBatchTrace(transactions, retry), "no_op": bfrBatchTrace(transactions, repeat),
	})
	remaining := bfrMissing(r)
	wideBytes := r.count(`select max(octet_length(facts::text)) from audit_facts_backfill`)
	finalDimensions := bfrCorpusDimensions(t, r)
	b.e.record("", "copied-corpus-final-dimensions", auditPass, "actual relation, index and TOAST bytes after all measured commands", finalDimensions)
	// Both current-writer inline forms must exist, keep their counts and never receive side-table facts.
	inlineEmpty, inlineNonempty := dimensions["inline_empty"].(int), dimensions["inline_nonempty"].(int)
	backfilledInline := r.count(`select count(*) from audit_facts_backfill b join audit a on a.source_generation=b.source_generation and a.id=b.audit_id where a.facts is not null`)
	inlineRetained := inlineEmpty > 0 && inlineNonempty > 0 && finalDimensions["inline_empty"] == inlineEmpty && finalDimensions["inline_nonempty"] == inlineNonempty && backfilledInline == 0
	validCorpus := priorCount >= bfrCorpusRows && oldXid > 0 && eligible >= bfrCorpusRows && preexisting == 0 && dimensions["kinds"] == len(templateKinds) && dimensions["generations"].(int) >= 2 && wideBytes > 8<<20 && inlineRetained
	commandsOK := full.complete(eligible) && bounded && first.valid && first.code == 1 && !first.receipt.Complete && first.receipt.Remaining == nil &&
		first.receipt.Inserted == int64(partial) && partial > 0 && int64(partial) < retryEligible &&
		retry.complete(retryEligible-int64(partial)) && repeat.complete(0)
	dataOK := remaining == 0 && frozen == eligible+int64(len(ids)) && mismatches == 0 && matches == 0 && bounds.OK &&
		initialKept && keptAfterRetry && allWinnersKept && originalAfterFull && originalAfterFirst && originalAfterRetry && originalAfterRepeat
	b.judge("backfill-copied-timing", "actual-copied-corpus-initial-retry-repeat", validCorpus && commandsOK && dataOK,
		"the complete copied >=2M-row/10k-identity initial pass and interrupted/resumed retries use actual receipts and timings, preserve all bytes and obey observed batch bounds",
		map[string]any{
			"seed": bfrCorpusSeed, "corpus": dimensions, "eligible_before": eligible, "retry_fixture_added_rows": len(ids), "retry_eligible": retryEligible, "frozen": frozen, "remaining": remaining,
			"initial_elapsed_ns": full.end.Sub(full.start).Nanoseconds(), "interrupted_retry_elapsed_ns": first.end.Sub(first.start).Nanoseconds(), "resumed_retry_elapsed_ns": retry.end.Sub(retry.start).Nanoseconds(), "no_op_elapsed_ns": repeat.end.Sub(repeat.start).Nanoseconds(),
			"cancel_observation_ns": first.end.Sub(signalled).Nanoseconds(), "initial_exit": full.code, "interrupted_retry_exit": first.code,
			"initial_committed_new": full.receipt.Inserted, "interrupted_committed_new": first.receipt.Inserted, "resumed_committed_new": retry.receipt.Inserted, "no_op_committed_new": repeat.receipt.Inserted,
			"cancel_within_five_seconds": bounded, "projection_mismatches": mismatches, "sentinel_matches": matches,
			"inline_empty": inlineEmpty, "inline_nonempty": inlineNonempty, "backfilled_inline_rows": backfilledInline, "inline_forms_retained": inlineRetained,
			"original_bytes_equal_each_run": []bool{originalAfterFull, originalAfterFirst, originalAfterRetry, originalAfterRepeat}, "earlier_winners_kept": initialKept && keptAfterRetry && allWinnersKept,
			"batch_bounds": bounds, "batch_dimensions": batchDimensions, "preparation_ns": preparation.Nanoseconds(), "copy_ns": copyElapsed.Nanoseconds(), "retry_fixture_preparation_ns": retryPreparation.Nanoseconds(), "logical_dump_bytes": copyBytes, "largest_fact_bytes": wideBytes,
		})
}

// captureTemplates reads the actual previous producer rows only after a distinct-release rule
// stricter than writerRun.compare's: the base is the build manifest's integration-base head and
// binary, the previous capture is the pinned image and the supplied previous binary, neither is the
// tested head or the other, and the two capture files differ.
func (b bfrScenario) captureTemplates(t *testing.T) (writerCorpus, []writerCapturedRow, map[string]string, bool) {
	t.Helper()
	unknown := func(name, why string) (writerCorpus, []writerCapturedRow, map[string]string, bool) {
		b.e.unknown("backfill-copied-timing", name, "complete actual producer capture inputs", why)
		return writerCorpus{}, nil, nil, false
	}
	previous := os.Getenv("AUDIT_COMPAT_PREVIOUS")
	base := os.Getenv("AUDIT_COMPAT_BASE")
	catalog := os.Getenv("AUDIT_WRITER_CATALOG")
	for _, path := range []string{previous, base, catalog} {
		if !filepath.IsAbs(path) {
			return unknown("capture-inputs", "AUDIT_COMPAT_PREVIOUS, AUDIT_COMPAT_BASE and AUDIT_WRITER_CATALOG must be absolute paths")
		}
	}
	c, err := writerReadCorpus(previous)
	if err != nil {
		return unknown("previous-capture", err.Error())
	}
	baseline, err := writerReadCorpus(base)
	if err != nil {
		return unknown("base-capture", err.Error())
	}
	catalogue, catalogSHA, err := writerCatalog(catalog)
	if err != nil {
		return unknown("producer-catalog", err.Error())
	}
	needs, err := writerCatalogNeeds(catalog)
	if err != nil {
		return unknown("producer-catalog", err.Error())
	}
	if c.CatalogSHA256 != catalogSHA || baseline.CatalogSHA256 != catalogSHA {
		return unknown("shared-catalog", "captures did not use this exact producer inventory")
	}
	var head struct {
		Writer struct {
			BaseBinaries string `json:"base_binaries"`
		} `json:"writer"`
	}
	var expectedBase struct {
		Head   string `json:"head"`
		Broker struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		} `json:"broker"`
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(b.in.broker), "manifest.json"))
	if err != nil || json.Unmarshal(raw, &head) != nil || !filepath.IsAbs(head.Writer.BaseBinaries) {
		return unknown("base-build-identity", "the tested binary manifest names no integration-base binaries")
	}
	raw, err = os.ReadFile(filepath.Join(head.Writer.BaseBinaries, "manifest.json"))
	if err != nil || json.Unmarshal(raw, &expectedBase) != nil || expectedBase.Head == "" || len(expectedBase.Broker.SHA256) != 64 {
		return unknown("base-build-identity", "the integration-base binary manifest is missing or incomplete")
	}
	baseBinary, err := writerHashFile(expectedBase.Broker.Path)
	if err != nil {
		return unknown("base-build-identity", "the integration-base binary cannot be hashed")
	}
	headBinary, err := writerHashFile(b.in.broker)
	if err != nil {
		return unknown("tested-binary", "the tested binary cannot be hashed")
	}
	previousBinary, err := writerHashFile(b.in.previous)
	if err != nil {
		return unknown("previous-binary", "the supplied previous binary cannot be hashed")
	}
	image, err := os.ReadFile(filepath.Join(b.in.scripts, "testdata", "audit-previous-broker-image"))
	if err != nil {
		return unknown("previous-image", "the pinned previous image identity cannot be read")
	}
	prevSHA, err := writerHashFile(previous)
	if err != nil {
		return unknown("previous-capture", "the previous capture cannot be hashed")
	}
	baseSHA, err := writerHashFile(base)
	if err != nil {
		return unknown("base-capture", "the base capture cannot be hashed")
	}
	headSource, _, _ := strings.Cut(os.Getenv("AUDIT_SOURCE_ID"), "+patch:")
	identity := map[string]string{"previous_source": c.Source, "previous_binary_sha256": c.BrokerSHA256, "previous_capture_sha256": prevSHA,
		"base_source": baseline.Source, "base_binary_sha256": baseline.BrokerSHA256, "base_capture_sha256": baseSHA, "catalog_sha256": catalogSHA}
	distinct := headSource != "" && baseline.Source == expectedBase.Head && baseline.BrokerSHA256 == expectedBase.Broker.SHA256 && baseBinary == expectedBase.Broker.SHA256 &&
		c.Source == strings.TrimSpace(string(image)) && c.BrokerSHA256 == previousBinary &&
		baseline.Source != headSource && baseline.BrokerSHA256 != headBinary &&
		baseline.Source != c.Source && baseSHA != prevSHA
	if !distinct {
		b.judge("backfill-copied-timing", "distinct-real-releases", false, "integration-base and pinned-production captures of their own binaries, neither replaced by the tested head or each other", identity)
		return writerCorpus{}, nil, nil, false
	}
	baseShapes := map[string]bool{}
	for _, one := range baseline.Cases {
		for _, row := range one.Rows {
			baseShapes[row.Kind+":"+bfrJSONShape(t, row.Detail)] = true
		}
	}
	kinds := map[string]bool{}
	differences := 0
	var rows []writerCapturedRow
	for _, one := range c.Cases {
		for _, row := range one.Rows {
			// Writer compatibility permits real release differences; record them instead of inventing a base-shape rule.
			if !baseShapes[row.Kind+":"+bfrJSONShape(t, row.Detail)] {
				differences++
			}
			kinds[row.Kind] = true
			rows = append(rows, row)
		}
	}
	// The previous release is held to the variants its own inventory names that the head's catalog
	// names too, but for a variant whose schema object its database lacked (writerMissingClaims), as
	// the writer scenario holds it.
	if missing := writerMissingClaims(c, catalogue, needs); c.Inventory == nil || len(missing) > 0 {
		return unknown("closed-source-catalog", "the actual previous capture omits a catalogue variant its own release can write")
	}
	held := map[string]bool{}
	for _, row := range c.Inventory.Rows {
		if !writerLacks(c, needs, row) {
			held[row.Kind] = true
		}
	}
	if len(kinds) != len(held) {
		return unknown("every-release-kind", fmt.Sprintf("the actual previous capture covers %d kinds; its release's inventory names %d it can write", len(kinds), len(held)))
	}
	identity["previous_rows_with_base_shape_difference"] = strconv.Itoa(differences)
	return c, rows, identity, true
}

func bfrJSONShape(t *testing.T, raw []byte) string {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value any
	if d.Decode(&value) != nil {
		t.Fatal("actual producer capture has invalid JSON")
	}
	var shape func(any) string
	shape = func(v any) string {
		switch v := v.(type) {
		case nil:
			return "null"
		case bool:
			return "bool"
		case string:
			return "string"
		case json.Number:
			return "number"
		case []any:
			items := make([]string, len(v))
			for i, x := range v {
				items[i] = shape(x)
			}
			return "[" + strings.Join(items, ",") + "]"
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var items []string
			for _, k := range keys {
				items = append(items, strconv.Quote(k)+":"+shape(v[k]))
			}
			return "{" + strings.Join(items, ",") + "}"
		default:
			panic("unexpected captured JSON type")
		}
	}
	return shape(value)
}

// bfrTemplate materializes a captured row: each linked identity's placeholder becomes its
// BFR_ marker, and every other placeholder one value the capture recorded for it. A capture is
// the union of many rigs, so one placeholder (a broker URL, a time) can stand for several raw
// values; the first in the capture's sorted substitutions is taken, so the rules stay one per
// placeholder.
func bfrTemplate(t *testing.T, row writerCapturedRow, substitutions []writerSubstitution, credential string) writerCapturedRow {
	t.Helper()
	var rules []writerSubstitution
	ruled := map[string]bool{}
	for _, s := range substitutions {
		if ruled[s.To] {
			continue
		}
		ruled[s.To] = true
		value := s.From
		switch {
		case strings.HasPrefix(s.To, "@enrollment:"):
			value = "BFR_ENROLLMENT"
		case strings.HasPrefix(s.To, "@request:"):
			value = "BFR_REQUEST"
		case strings.HasPrefix(s.To, "@grant:"):
			value = "BFR_GRANT"
		case strings.HasPrefix(s.To, "@record:"):
			value = "BFR_RECORD"
		case strings.HasPrefix(s.To, "@credential:"):
			value = credential
		case strings.HasPrefix(s.To, "@session-key:"):
			value = "BFR_THUMBPRINT"
		}
		rules = append(rules, writerSubstitution{From: s.To, To: value})
	}
	raw, err := writerNormalize(fieldsJSON(row), rules)
	if err != nil {
		t.Fatal("materialize only recorded capture placeholders")
	}
	var result writerCapturedRow
	if json.Unmarshal(raw, &result) != nil {
		t.Fatal("read materialized template")
	}
	if bfrJSONShape(t, row.Detail) != bfrJSONShape(t, result.Detail) {
		t.Fatal("template expansion changed captured optional keys or JSON types")
	}
	if bytes.Contains(result.Detail, []byte("@enrollment:")) || bytes.Contains(result.Detail, []byte("@request:")) || bytes.Contains(result.Detail, []byte("@grant:")) {
		t.Fatal("unresolved capture identity")
	}
	return result
}

func bfrExpandCorpus(t *testing.T, r *writerRig, p pod, a writerAsk, templates []writerCapturedRow, substitutions []writerSubstitution) {
	t.Helper()
	ctx := context.Background()
	var enrollment, request []byte
	var credential string
	if r.db.QueryRow(ctx, `select to_jsonb(e),e.launcher_credential_id::text from enrollments e where id=$1`, p.enrollmentID).Scan(&enrollment, &credential) != nil || r.db.QueryRow(ctx, `select to_jsonb(q) from requests q where id=$1`, a.ID).Scan(&request) != nil {
		t.Fatal("read real preceding-schema domain templates")
	}
	bfrExec(t, r.db, `create table bfr_identities(n integer primary key,enrollment_id uuid unique,request_id uuid unique,grant_id uuid unique,record_id text,thumbprint text);
		create table bfr_templates(n integer primary key,kind text,actor text,detail text,enrollment boolean,request boolean,grant_ref boolean)`)
	var identityRows, recordRows [][]any
	fixed := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	expiry := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	lifetime := 3600
	_, sentinels := fieldsKnownCredentials()
	for i := range bfrCorpusIdentities {
		identity := func(kind string) string {
			return uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("audit-backfill:%d:%s:%d", bfrCorpusSeed, kind, i))).String()
		}
		eid, rid, gid := identity("enrollment"), identity("request"), identity("grant")
		key := proofKey(t)
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal("build synthetic linked identity")
		}
		reason := "copied legacy fixture " + strconv.Itoa(i)
		if i%997 == 0 {
			reason += " " + sentinels
		}
		names := make([]string, 1+i%3)
		for j := range names {
			names[j] = fmt.Sprintf("BFR_KEY_%05d", i)
			if j > 0 {
				names[j] += "_" + strconv.Itoa(j+1)
			}
		}
		signed, err := record.Sign(key, r.front.URL, record.SecretDetails(names, nil), reason, "", &lifetime, fixed)
		if err != nil {
			t.Fatal("sign synthetic authority with the real signing API")
		}
		verified, err := record.VerifyRequestObject(signed, r.front.URL, time.Second, fixed)
		if err != nil || verified.Reason != reason || verified.Thumbprint != thumbprint || len(verified.Details) != len(names) {
			t.Fatal("verify generated signed authority before retaining it")
		}
		body := record.Body{Request: signed, Approver: ada, Enrollment: record.Enrollment{Kind: "pod", RuntimeID: fmt.Sprintf("bfr-pod-%05d", i), Operator: ada}, LifetimeSeconds: &lifetime, RulesVersion: "bfr-captured-scale-v1", ExpiresAt: expiry}
		canonical, id := body.Canonical(), body.ID()
		identityRows = append(identityRows, []any{i, eid, rid, gid, id, thumbprint})
		recordRows = append(recordRows, []any{id, canonical, "agent_secret", ada, eid, fixed, expiry})
	}
	if _, err := r.db.CopyFrom(ctx, pgx.Identifier{"bfr_identities"}, []string{"n", "enrollment_id", "request_id", "grant_id", "record_id", "thumbprint"}, pgx.CopyFromRows(identityRows)); err != nil {
		t.Fatal("load deterministic linked identities")
	}
	bfrExec(t, r.db, `insert into enrollments select (jsonb_populate_record(null::enrollments,$1::jsonb||jsonb_build_object('id',i.enrollment_id,'runtime_id','bfr-pod-'||lpad(i.n::text,5,'0'),'thumbprint',i.thumbprint,'operator',$2::text,'session_id','bfr-session-'||i.n,'lease_expires_at','2099-01-01T00:00:00Z','created_at','2026-10-15T12:00:00Z','revoked_at',null))).* from bfr_identities i`, string(enrollment), ada)
	if _, err := r.db.CopyFrom(ctx, pgx.Identifier{"credential_requests"}, []string{"id", "body", "kind", "approver", "enrollment_id", "created_at", "expires_at"}, pgx.CopyFromRows(recordRows)); err != nil {
		t.Fatal("load generated signed canonical records")
	}
	bfrExec(t, r.db, `insert into requests select (jsonb_populate_record(null::requests,$1::jsonb||jsonb_build_object('id',i.request_id,'enrollment_id',i.enrollment_id,'record_id',i.record_id,'reason','copied legacy fixture '||i.n||case when i.n%997=0 then ' '||$3::text else '' end,'state','granted','allowed_approver',$2::text,'decided_by',$2::text,'decision_detail','captured-scale decision','rules_version','bfr-captured-scale-v1','lifetime_seconds',3600,'created_at','2026-10-15T12:00:00Z','decided_at','2026-10-15T12:00:01Z','pending_expires_at','2099-01-01T00:00:00Z'))).* from bfr_identities i`, string(request), ada, sentinels)
	bfrExec(t, r.db, `insert into credential_request_events(record_id,event,actor,at) select record_id,'approved',$1,'2026-10-15T12:00:01Z' from bfr_identities`, ada)
	bfrExec(t, r.db, `insert into grants(id,request_id,enrollment_id,approver,created_at,expires_at) select grant_id,request_id,enrollment_id,$1,'2026-10-15T12:00:01Z','2099-01-01T00:00:00Z' from bfr_identities`, ada)
	bfrExec(t, r.db, `insert into request_secrets(request_id,name,decision,delivery,source) select i.request_id,'BFR_KEY_'||lpad(i.n::text,5,'0')||case when s=1 then '' else '_'||s end,case when s=1 then 'automatic' when s=2 then 'approval' else 'deny' end,'inject','fixture:captured-scale' from bfr_identities i cross join lateral generate_series(1,1+i.n%3) s`)
	var values [][]any
	for i, template := range templates {
		row := bfrTemplate(t, template, substitutions, credential)
		values = append(values, []any{i, row.Kind, row.Actor, string(row.Detail), row.EnrollmentID != "", row.RequestID != "", row.GrantID != ""})
	}
	if _, err := r.db.CopyFrom(ctx, pgx.Identifier{"bfr_templates"}, []string{"n", "kind", "actor", "detail", "enrollment", "request", "grant_ref"}, pgx.CopyFromRows(values)); err != nil {
		t.Fatal("retain validated producer templates")
	}
	// 100 interleaved identities per 20,000-row block, 200 events each. This distribution is recorded, not a claim about production.
	bfrExec(t, r.db, `insert into audit(at,kind,enrollment_id,request_id,grant_id,actor,detail)
		select '2026-10-15T12:00:00Z'::timestamptz+s.n*interval '1 millisecond',t.kind,
		case when t.enrollment then i.enrollment_id end,case when t.request then i.request_id end,case when t.grant_ref then i.grant_id end,
		replace(replace(replace(t.actor,'BFR_ENROLLMENT',i.enrollment_id::text),'BFR_REQUEST',i.request_id::text),'BFR_GRANT',i.grant_id::text),
		replace(replace(replace(replace(replace(t.detail,'BFR_ENROLLMENT',i.enrollment_id::text),'BFR_REQUEST',i.request_id::text),'BFR_GRANT',i.grant_id::text),'BFR_RECORD',i.record_id),'BFR_THUMBPRINT',i.thumbprint)::jsonb
		from generate_series(1,$1::int) as s(n)
		join bfr_identities i on i.n=(((s.n-1)/20000)*100+(s.n-1)%100)%10000
		join bfr_templates t on t.n=((s.n-1)/100+(s.n-1)%100+$2::int)%$3::int order by s.n`, bfrCorpusRows, bfrCorpusSeed, len(templates))
	invalid := r.count(`select count(*) from audit a left join enrollments e on e.id=a.enrollment_id left join requests q on q.id=a.request_id left join grants g on g.id=a.grant_id where a.enrollment_id is not null and e.id is null or a.request_id is not null and q.id is null or a.grant_id is not null and g.id is null`)
	if invalid != 0 || r.count(`select count(*) from bfr_identities i join enrollments e on e.id=i.enrollment_id join requests r on r.id=i.request_id join request_secrets s on s.request_id=r.id where s.name='BFR_KEY_'||lpad(i.n::text,5,'0')`) != bfrCorpusIdentities {
		t.Fatal("expanded corpus does not retain all 10000 valid linked identity references")
	}
}

func bfrLogicalCopy(t *testing.T, source, destination string) (int64, string) {
	t.Helper()
	// The dump is a file of the scenario's own directory, which the client writes and then reads.
	dir := t.TempDir()
	path := filepath.Join(dir, "scenario-prior-schema.dump")
	if code, _ := bfrPG(t, source, dir, true, "pg_dump", "--format=custom", "--compress=1", "--no-owner", "--no-privileges", "--file="+path); code != 0 {
		t.Fatal("PG18 logical pg_dump failed (database URL and payload withheld)")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal("stat scenario logical dump")
	}
	if code, _ := bfrPG(t, destination, dir, false, "pg_restore", "--exit-on-error", "--clean", "--if-exists", "--no-owner", "--no-privileges", "--role=cipher_migrate", "--dbname="+bfrDatabaseName(t, destination), path); code != 0 {
		t.Fatal("PG18 logical pg_restore failed (payload withheld)")
	}
	admin := connectToBroker(t, destination)
	bfrExec(t, admin, `alter schema broker_test owner to current_user;
		revoke all on schema broker_test from public;
		grant usage,create on schema broker_test to cipher_migrate;
		grant usage on schema broker_test to cipher_serving`)
	code, out := bfrPG(t, source, "", false, "pg_dump", "--version")
	if code != 0 {
		t.Fatal("read logical copy tool version")
	}
	return info.Size(), strings.TrimSpace(out)
}

func bfrDatabaseName(t *testing.T, dsn string) string {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse scenario database name")
	}
	return cfg.Database
}

func bfrCorpusDimensions(t *testing.T, r *writerRig) map[string]any {
	t.Helper()
	result := map[string]any{"seed": bfrCorpusSeed, "interleave_identities": 100, "events_per_generated_identity": 200}
	perKind := map[string]int64{}
	rows, err := r.db.Query(context.Background(), `select kind,count(*) from audit group by kind order by kind`)
	if err != nil {
		t.Fatal("read actual per-kind corpus dimensions")
	}
	var count int64
	for rows.Next() {
		var kind string
		var n int64
		if rows.Scan(&kind, &n) != nil {
			t.Fatal("read actual per-kind count")
		}
		perKind[kind] = n
		count += n
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal("read all corpus kind dimensions")
	}
	result["rows"], result["kinds"], result["per_kind"] = count, len(perKind), perKind
	for name, query := range map[string]string{"generations": `select count(distinct source_generation) from audit`, "enrollments": `select count(*) from enrollments`, "requests": `select count(*) from requests`, "request_secret_links": `select count(*) from request_secrets`, "inline_empty": `select count(*) from audit where facts='{}'::jsonb`, "inline_nonempty": `select count(*) from audit where facts is not null and facts<>'{}'::jsonb`, "null_facts": `select count(*) from audit where facts is null`, "null_facts_with_xid": `select count(*) from audit where facts is null and xact_id is not null`} {
		result[name] = r.count(query)
	}
	var minFan, maxFan int
	var avgFan float64
	if r.db.QueryRow(context.Background(), `select min(n),max(n),avg(n)::float8 from (select count(*) n from request_secrets group by request_id) s`).Scan(&minFan, &maxFan, &avgFan) != nil {
		t.Fatal("observe actual secret join fan-out")
	}
	result["secrets_per_request"] = map[string]any{"min": minFan, "max": maxFan, "mean": avgFan}
	sizes := map[string]any{}
	rows, err = r.db.Query(context.Background(), `select c.relname,pg_relation_size(c.oid),pg_indexes_size(c.oid),case when c.reltoastrelid=0 then 0 else pg_total_relation_size(c.reltoastrelid) end,pg_total_relation_size(c.oid) from pg_class c where c.oid=any(array['audit'::regclass,'audit_facts_backfill'::regclass,'enrollments'::regclass,'requests'::regclass,'request_secrets'::regclass,'credential_requests'::regclass,'credential_request_events'::regclass,'grants'::regclass]) order by c.relname`)
	if err != nil {
		t.Fatal("read actual relation/index/TOAST sizes")
	}
	for rows.Next() {
		var name string
		var heap, index, toast, total int64
		if rows.Scan(&name, &heap, &index, &toast, &total) != nil {
			t.Fatal("read relation size")
		}
		sizes[name] = map[string]int64{"heap_bytes": heap, "index_bytes": index, "toast_bytes": toast, "total_bytes": total}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal("read all relation dimensions")
	}
	result["relations"] = sizes
	return result
}

type bfrWinnerProof struct {
	digest string
	count  int
	frozen time.Time
}

func bfrWinnerWitness(t *testing.T, db *pgx.Conn) bfrWinnerProof {
	t.Helper()
	var p bfrWinnerProof
	if db.QueryRow(context.Background(), `select count(*),coalesce(max(frozen_at),'epoch'::timestamptz) from audit_facts_backfill`).Scan(&p.count, &p.frozen) != nil {
		t.Fatal("read committed winner witness")
	}
	p.digest = bfrWinnerDigest(t, db, p.frozen)
	return p
}
func bfrWinnerDigest(t *testing.T, db *pgx.Conn, until time.Time) string {
	return bfrDigestQuery(t, db, `select jsonb_build_array(source_generation,audit_id,at,facts,frozen_at)::text from audit_facts_backfill where frozen_at<='`+until.UTC().Format(time.RFC3339Nano)+`'::timestamptz order by source_generation,audit_id`)
}
func (p bfrWinnerProof) kept(t *testing.T, db *pgx.Conn) bool {
	return p.digest == bfrWinnerDigest(t, db, p.frozen)
}

// witnessKeeping is bfrWinnerWitness and p.kept read in one ordered pass over the committed
// winners, for a caller that wrote nothing between the two reads: every row is in the new
// witness, and the rows frozen by p.frozen are p's.
func (p bfrWinnerProof) witnessKeeping(t *testing.T, db *pgx.Conn) (bfrWinnerProof, bool) {
	t.Helper()
	var w bfrWinnerProof
	if db.QueryRow(context.Background(), `select count(*),coalesce(max(frozen_at),'epoch'::timestamptz) from audit_facts_backfill`).Scan(&w.count, &w.frozen) != nil {
		t.Fatal("read committed winner witness")
	}
	rows, err := db.Query(context.Background(), `select jsonb_build_array(source_generation,audit_id,at,facts,frozen_at)::text,frozen_at from audit_facts_backfill where frozen_at<=$1 order by source_generation,audit_id`, w.frozen)
	if err != nil {
		t.Fatal("open private immutable-byte observation")
	}
	defer rows.Close()
	all, earlier := sha256.New(), sha256.New()
	for rows.Next() {
		var raw string
		var frozen time.Time
		if rows.Scan(&raw, &frozen) != nil {
			t.Fatal("read private immutable-byte observation")
		}
		bfrDigestWrite(all, raw)
		if !frozen.After(p.frozen) {
			bfrDigestWrite(earlier, raw)
		}
	}
	if rows.Err() != nil {
		t.Fatal("read complete immutable-byte observation")
	}
	w.digest = hex.EncodeToString(all.Sum(nil))
	return w, p.digest == hex.EncodeToString(earlier.Sum(nil))
}

type bfrBounds struct {
	OK              bool  `json:"ok"`
	Rows            int64 `json:"rows"`
	Batches         int   `json:"batches"`
	MaxRows         int   `json:"max_rows"`
	MaxCompactBytes int64 `json:"max_compact_bytes"`
}

func bfrBatchBounds(t *testing.T, db *pgx.Conn) bfrBounds {
	t.Helper()
	rows, err := db.Query(context.Background(), `select frozen_at,facts from audit_facts_backfill order by frozen_at,audit_id,source_generation`)
	if err != nil {
		t.Fatal("read actual batch byte bounds")
	}
	defer rows.Close()
	bounds := bfrBounds{OK: true}
	var current time.Time
	var count int
	var size, last int64
	var compact bytes.Buffer
	finish := func() {
		if count == 0 {
			return
		}
		bounds.Batches++
		bounds.MaxRows = max(bounds.MaxRows, count)
		bounds.MaxCompactBytes = max(bounds.MaxCompactBytes, size)
		if count > 1000 || size-last >= 8<<20 {
			bounds.OK = false
		}
	}
	for rows.Next() {
		var at time.Time
		var raw []byte
		if rows.Scan(&at, &raw) != nil {
			t.Fatal("read complete committed facts bytes")
		}
		if !at.Equal(current) {
			finish()
			current = at
			count = 0
			size = 0
		}
		compact.Reset()
		if json.Compact(&compact, raw) != nil {
			t.Fatal("stored facts are not JSON")
		}
		last = int64(compact.Len())
		size += last
		count++
		bounds.Rows++
	}
	if rows.Err() != nil {
		t.Fatal("read all committed batch bytes")
	}
	finish()
	return bounds
}

// Pure input regression: it checks no broker or database and may run in the pod's final narrow checks.
func TestBackfillCorpusShapeKeepsOptionalKeysAndTypes(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{`{}`, `{"optional":null}`}, {`{"applied":false}`, `{"applied":"false"}`}, {`{"n":9007199254740993}`, `{"n":"9007199254740993"}`}, {`{"a":[]}`, `{"a":null}`}} {
		if bfrJSONShape(t, []byte(pair[0])) == bfrJSONShape(t, []byte(pair[1])) {
			t.Fatal("shape oracle erased an optional-key or JSON-type distinction")
		}
	}
	raw := writerCapturedRow{Kind: "grant.used", Actor: "session:@enrollment:one", EnrollmentID: "@enrollment:one", RequestID: "@request:one", GrantID: "@grant:one", Detail: json.RawMessage(`{"reason":"@request:one","names":["A"],"optional":null,"applied":false,"n":9007199254740993}`)}
	got := bfrTemplate(t, raw, []writerSubstitution{{From: "old-e", To: "@enrollment:one"}, {From: "old-r", To: "@request:one"}, {From: "old-g", To: "@grant:one"}}, "credential")
	if got.EnrollmentID != "BFR_ENROLLMENT" || !bytes.Contains(got.Detail, []byte(`9007199254740993`)) || bfrJSONShape(t, got.Detail) != bfrJSONShape(t, raw.Detail) {
		t.Fatal("materialization lost a captured identity or JSON distinction")
	}
}

func bfrBatchTrace(transactions []pgrelay.Transaction, run bfrResult) map[string]any {
	var durations []int64
	maxProjectors, maxPage := 0, 0
	committed, failed := 0, 0
	for _, tx := range transactions {
		if tx.Begin.Before(run.start) || tx.Begin.After(run.end) {
			continue
		}
		write, commit := false, false
		projectors := 0
		for _, s := range tx.Statements {
			q := strings.ToLower(strings.TrimSpace(s.SQL))
			if strings.HasPrefix(q, "insert into audit_facts_backfill") {
				write = true
			}
			if strings.Contains(q, "from unnest($1::text[], $2::text[])") {
				projectors++
			}
			if strings.HasPrefix(q, "select p.id, p.source_generation") {
				maxPage = max(maxPage, s.Rows)
			}
			if q == "commit" && s.Code == "" && s.Tag == "COMMIT" {
				commit = true
			}
		}
		if !write {
			continue
		}
		maxProjectors = max(maxProjectors, projectors)
		if !tx.End.IsZero() {
			durations = append(durations, tx.End.Sub(tx.Begin).Nanoseconds())
		}
		if commit {
			committed++
		} else {
			failed++
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	var median, longest int64
	if len(durations) > 0 {
		median = durations[len(durations)/2]
		longest = durations[len(durations)-1]
	}
	// The lock timeout is the command's configured bound, not a measurement.
	return map[string]any{"completed_writing_transactions": committed, "failed_or_interrupted_writing_transactions": failed, "observed_transaction_durations": len(durations), "median_transaction_ns": median, "max_transaction_ns": longest, "max_projectFacts_statements_per_batch": maxProjectors, "max_page_rows": maxPage, "configured_lock_timeout_ms": 5000, "execution_budget": "the invoking test/Job deadline; no command timeout argument"}
}
