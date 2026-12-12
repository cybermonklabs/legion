//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/gcstest"
)

var fieldsRedactionProperties = []string{
	"redaction-request-reason", "redaction-legacy-raw", "authority-unchanged",
	"redaction-new-rows", "redaction-release-values", "redaction-caller-fields",
	"redaction-log-lines", "redaction-export", "sentinel-across-cuts",
}

func TestAuditRuntimeRedaction(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "redaction")
		return
	}
	in := childInputs(t)
	f := auditFieldsRun{in: in, e: openAuditEvidence(t, in), selected: runtimeProperties(t, fieldsRedactionProperties...)}
	if !f.tools(true) {
		return
	}
	finished := false
	t.Run("real-request-release-api-and-archive", func(t *testing.T) {
		finished = f.redaction(t)
	})
	if finished {
		f.e.record("", "scenario-complete", auditPass, true, true)
	}
}

// All values are synthetic. Shapes are assembled so source scanners never see a credential.
func fieldsKnownCredentials() ([]string, string) {
	github := strings.Join([]string{"gh", "p_", strings.Repeat("NotASecret", 4)[:36]}, "")
	aws := strings.Join([]string{"AK", "IA", "NOTASECRET000000"}, "")
	slack := strings.Join([]string{"xo", "xb-", "0000-NotASecretSlack"}, "")
	google := strings.Join([]string{"ya", "29.", "NotASecret-token_0"}, "")
	pemBody := "NotASecretPEM7123"
	pem := strings.Join([]string{"-----BEGIN ", "PRIVATE KEY-----\n", pemBody, "\n-----END ", "PRIVATE KEY-----"}, "")
	return []string{github, aws, slack, google, pemBody}, strings.Join([]string{github, aws, slack, google, strings.ReplaceAll(pem, "\n", " ")}, " ")
}

func (f auditFieldsRun) redaction(t *testing.T) bool {
	known, text := fieldsKnownCredentials()
	closedAt := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	old := f.in
	old.broker = f.in.previous
	w := fieldsWriter(old, f.e)
	r := w.rig(t, fieldsReviewEnv)
	// Dating is a fixture-only INSERT default, installed BEFORE any review fixture is written.
	// No immutable audit row is updated. Facts/default-ordering uses no such change.
	r.sql(fmt.Sprintf(`alter table audit alter column at set default '%s'::timestamptz`, closedAt.Format(time.RFC3339)))
	by := r.login(writerService, writerLoginAccount, "")
	p := r.enroll(by, "redaction-legacy-pod", "", "", "", false)
	legacyRequest := fieldsSignedAsk(r, p, "WRITER_HUMAN", "legacy reason "+text)
	// This stored legacy command ends an argument inside a token, contains a null
	// item encoding/json reads as "", and exceeds the recorded argument limit.
	legacyCommand := make([]any, record.MaxCommandArguments+3)
	for i := range legacyCommand {
		legacyCommand[i] = "legacy-arg"
	}
	legacyCommand[0], legacyCommand[1] = "curl", text
	legacyCommand[2] = strings.Repeat("a", 248) + known[0][:8]
	legacyCommand[3] = nil
	legacy := map[int64][]byte{}
	for _, fixture := range []struct {
		kind   string
		detail any
	}{
		{"grant.used", map[string]any{"names": []string{"WRITER_HUMAN"}, "reason": text, "call_reason": text, "command": legacyCommand, "unknown": map[string]any{"leaves": []any{text, 7.5, true, nil}}}},
		{"request.denied", map[string]any{"detail": text, "record_id": "legacy-fixture", "unknown": []string{text}}},
		{"request.judged", map[string]any{"reason": text, "error": text, "raw_answer": text, "model": "fixture-model", "calls": []any{map[string]any{"key": "WRITER_HUMAN", "reason": text, "error": text, "raw_answer": text, "verdict": "failed"}}, "unknown": map[string]any{"text": text}}},
		{"legacy.unknown", map[string]any{"nested": []any{map[string]string{"leaf": text}, nil, false, 42}}},
	} {
		raw := fieldsJSON(fixture.detail)
		var id int64
		if r.db.QueryRow(context.Background(), `insert into audit(kind,enrollment_id,request_id,actor,detail) values($1,$2,$3,'fixture',$4::jsonb) returning id`, fixture.kind, p.enrollmentID, legacyRequest.ID, string(raw)).Scan(&id) != nil {
			t.Fatal("insert immutable legacy fixture")
		}
		projected, err := audit.ProjectDetail(audit.Kind(fixture.kind), raw)
		if err != nil {
			t.Fatal("prepare independent legacy expectation")
		}
		legacy[id] = projected
	}
	largeID, largeWant, sourceCut := fieldsLargeLegacy(r, closedAt, known[0])
	if !fieldsMigrate(t, f.in, r) {
		for property := range f.selected {
			f.unknown(property, "real-expansion", "the supplied broker's migrate command failed")
		}
		return false
	}
	w.in = f.in
	// The real target replaces the old process behind the SAME signed public audience.
	r.boot(fieldsReviewEnv)
	r.sql(fmt.Sprintf(`alter table audit alter column at set default '%s'::timestamptz`, closedAt.Format(time.RFC3339)))
	values := []string{"seven7b", "eight8b8", "worker-v1-handed", `{"user":"app","auth":{"password":"not-a-secret-pw-0001"},"host":"db"}`, "abcdefghij", "efghijklmn"}
	names := []string{"REDACTION_SHORT", "REDACTION_EIGHT", "REDACTION_LONG", "REDACTION_JSON", "REDACTION_OVERLAP_A", "REDACTION_OVERLAP_B"}
	var additions []map[string]any
	for i, value := range values {
		additions = append(additions, map[string]any{"name": testSecretsPrefix + strings.ReplaceAll(strings.ToLower(names[i]), "_", "-"), "tags": map[string]string{"owner": writerService, "tier": "agent"}, "value": value})
	}
	fieldsAppendSecrets(r, additions)
	r.boot(fieldsReviewEnv)
	by = r.login(writerService, writerLoginAccount, "")
	p = r.enroll(by, "redaction-authority-pod", "", "", "", false)
	signed, err := record.Sign(p.key, r.front.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "WRITER_HUMAN", Actions: []string{"inject"}}}, "signed reason "+text, "", nil, time.Now())
	if err != nil {
		t.Fatal("sign authority fixture")
	}
	status, answer := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": signed})
	writerStatus(t, status, 200)
	a := r.asked(answer, "redaction-authority")
	if a.Record == nil {
		t.Fatal("signed fixture made no canonical record")
	}
	// The approval page is where a person decides a secret request; the API route refuses it.
	r.decide(a, true)
	before := fieldsReadAuthority(r, a.ID)
	sum := sha256.Sum256([]byte(before.Body))
	original := before.Reason == "signed reason "+text && strings.Contains(before.Body, "request: "+signed+"\n") && hex.EncodeToString(sum[:]) == before.RecordID
	var granted string
	if r.db.QueryRow(context.Background(), `select id::text from grants where request_id=$1`, a.ID).Scan(&granted) != nil {
		t.Fatal("read approved authority fixture grant")
	}
	status, _ = r.call(http.MethodPost, "/v1/grants/"+granted+"/values", nil, &p, map[string]any{"reason": "call reason " + text, "command": []string{"curl", text}})
	writerStatus(t, status, 200)

	// The supplied CLI signs requests and releases the six actual stored values to a real command.
	cli := r.cliPod(by, "redaction-cli-pod")
	args := append([]string{"request"}, names...)
	args = append(args, "--reason", "request reason "+text, "--json")
	code, body := r.cli(cli, args...)
	if code != 0 {
		t.Fatalf("supplied CLI request exited %d (all output withheld)", code)
	}
	cliAsk := r.asked(body, "redaction-cli")
	if cliAsk.Grant == nil {
		t.Fatal("CLI request made no automatic grant")
	}
	callReason := "call " + text + " " + values[0] + " " + values[1] + " " + values[2] + " not-a-secret-pw-0001 abcdefghijklmn!"
	command := []string{"sh", "-c", "exit 0", "fixture", text, values[0], values[1], values[2], "postgresql://app:not-a-secret-pw-0001@db/app", "abcdefghijklmn!", strings.Repeat("a", 250) + known[0], strings.Repeat("b", 248) + values[2]}
	command = append(command, strings.Join([]string{"-----BEGIN ", "PRIVATE KEY-----\n", known[4], "\n-----END ", "PRIVATE KEY-----"}, ""))
	args = append(append(append([]string{}, names...), "--reason", callReason, "--"), command...)
	code, _ = r.cli(cli, args...)
	if code != 0 {
		t.Fatalf("supplied CLI release exited %d (all output withheld)", code)
	}
	var usedDetail, usedFacts []byte
	if r.db.QueryRow(context.Background(), `select detail,facts from audit where kind='grant.used' and grant_id=$1 order by id desc limit 1`, *cliAsk.Grant).Scan(&usedDetail, &usedFacts) != nil {
		t.Fatal("read real CLI release row")
	}
	var used struct {
		Reason     string   `json:"reason"`
		CallReason string   `json:"call_reason"`
		Command    []string `json:"command"`
	}
	writerDecode(t, usedDetail, &used)
	removed := append(append([]string{}, known...), values[1], values[2], "not-a-secret-pw-0001", values[4], values[5])
	matches := fieldsMatches(usedDetail, removed)
	boundary := len(used.Command) == len(command) && used.Command[5] == values[0] && used.Command[6] == "[redacted]" && used.Command[7] == "[redacted]" && used.Command[8] == "postgresql://app:[redacted]@db/app" && used.Command[9] == "[redacted]!" && used.Command[10] == strings.Repeat("a", 250)+"[redac" && used.Command[11] == strings.Repeat("b", 248)+"[redacte"
	f.judge("redaction-release-values", "seven-eight-and-above-json-overlap-clipping", matches == 0 && boundary && strings.Contains(used.CallReason, values[0]), "exact >=8-byte values and JSON leaves removed; shorter value kept; union and clipping exact", map[string]any{"credential_matches": matches, "exact_command_matches": boundary, "short_value_kept": strings.Contains(used.CallReason, values[0]), "command_arguments": len(used.Command)})
	var releaseLine map[string]any
	lineObserved := auditWait(10*time.Second, func() bool {
		lines := recordsWith(r.broker.Log(), "broker: released a grant", map[string]any{"grant": *cliAsk.Grant})
		if len(lines) == 0 {
			return false
		}
		releaseLine = lines[len(lines)-1]
		return true
	})
	lineEqual := lineObserved && fieldsEqualJSON(fieldsJSON(releaseLine["command"]), fieldsJSON(used.Command)) && releaseLine["reason"] == used.Reason && releaseLine["call_reason"] == used.CallReason
	f.judge("redaction-release-values", "actual-release-line-exact-boundaries", lineEqual && fieldsMatches(fieldsJSON(releaseLine), removed) == 0, "actual release line equals the exact redacted row, including eight-byte and clipping boundaries", map[string]any{"line_observed": lineObserved, "projection_equal": lineEqual, "credential_matches": fieldsMatches(fieldsJSON(releaseLine), removed)})
	f.judge("redaction-new-rows", "actual-release-detail-and-facts", fieldsMatches(append(append([]byte{}, usedDetail...), usedFacts...), known) == 0, "known shapes absent from actual detail and facts", map[string]int{"detail_bytes": len(usedDetail), "facts_bytes": len(usedFacts), "matches": fieldsMatches(append(append([]byte{}, usedDetail...), usedFacts...), known)})

	releaseLog := r.broker.Log()
	// Exercise the real model's caller fields too: denial writes a decision detail/reason;
	// an unparsable final answer writes raw_answer and error, including nested call fields.
	fieldsNewModelRows(t, f, r, cli, text, known)
	var allNew []byte
	if r.db.QueryRow(context.Background(), `select jsonb_agg(jsonb_build_object('detail',detail,'facts',facts)) from audit where facts is not null`).Scan(&allNew) != nil {
		t.Fatal("read all new typed projections")
	}
	f.judge("redaction-new-rows", "all-actual-new-detail-and-facts", len(allNew) > 0 && fieldsMatches(allNew, known) == 0, "every new typed detail and frozen facts projection contains no known sentinel", map[string]int{"projection_bytes": len(allNew), "matches": fieldsMatches(allNew, known)})
	if !bfrRunCommand(t, f.in.broker, r.dbURL, []string{"audit-facts", "backfill"}).complete(-1) {
		for property := range f.selected {
			f.unknown(property, "actual-api-backfill", "the supplied broker's real backfill did not complete before the read")
		}
		return false
	}
	// Every row above is dated closedAt, two days back; the tested broker's own mark tick closes
	// its period.
	awaitGrantLogPeriodClosed(t, r.dbURL, closedAt.Add(time.Hour))
	status, apiBody, events := fieldsGrantLog(r, closedAt, 0, 1000)
	requestObserved := false
	for _, ev := range events {
		if ev.RequestID == a.ID && ev.Kind == "request.created" {
			requestObserved = strings.Contains(ev.Reason, "[redacted]")
		}
	}
	// Frozen facts are already redacted at freeze, so actual-grant-log-line below is the case
	// that catches the request-reason mutant; this API case is not independent proof of it.
	f.judge("redaction-request-reason", "actual-api-top-level", status == 200 && requestObserved && fieldsMatches(apiBody, known) == 0, "HTTP 200, the actual request's projected reason, and no sentinel", map[string]any{"status": status, "events": len(events), "request_observed": requestObserved, "matches": fieldsMatches(apiBody, known)})
	seen := 0
	legacyOK := status == 200
	for _, ev := range events {
		if want, ok := legacy[ev.ID]; ok {
			seen++
			legacyOK = legacyOK && fieldsEqualJSON(ev.Raw, want) && fieldsMatches(ev.Raw, known) == 0
		}
	}
	f.judge("redaction-legacy-raw", "actual-api-legacy-top-level-and-raw", legacyOK && seen == len(legacy), "every immutable legacy shape projected through the API, including raw and unknown leaves", map[string]any{"expected_rows": len(legacy), "observed_rows": seen, "all_projections_equal": legacyOK})
	logOK := auditWait(10*time.Second, func() bool {
		return len(recordsWith(releaseLog+r.broker.Log(), store.GrantLogMessage, nil)) > 0 && len(recordsWith(releaseLog, "broker: released a grant", nil)) > 0
	})
	for _, message := range []string{store.GrantLogMessage, "broker: released a grant"} {
		lines := recordsWith(releaseLog+r.broker.Log(), message, nil)
		lineBytes := fieldsJSON(lines)
		f.judge("redaction-log-lines", message, logOK && len(lines) > 0 && fieldsMatches(lineBytes, known) == 0, "actual line exists and no known-shape credential reaches it", map[string]int{"lines": len(lines), "matches": fieldsMatches(lineBytes, known)})
	}
	// Independently assert request reason on the actual line, so keeping command redaction
	// cannot hide the request-reason mutant.
	grantLines := fieldsJSON(recordsWith(releaseLog+r.broker.Log(), store.GrantLogMessage, nil))
	f.judge("redaction-request-reason", "actual-grant-log-line", fieldsMatches(grantLines, known) == 0, "no request-reason sentinel on the grant-log line", map[string]int{"matches": fieldsMatches(grantLines, known)})

	// The export phase feeds redaction-export and sentinel-across-cuts alone.
	if f.selected["redaction-export"] || f.selected["sentinel-across-cuts"] {
		bucket := gcstest.ServeGCS(t, "audit-redaction-fixture")
		r.boot("BROKER_AUDIT_EXPORT_BUCKET=audit-redaction-fixture", "BROKER_AUDIT_TEST_GCS_URL="+bucket.URL())
		archived, fragments, archiveOK := fieldsWaitArchive(r, bucket)
		exportMatches := 0
		contentOK := archiveOK
		for id, raw := range archived {
			exportMatches += fieldsMatches(raw, known)
			var projection struct {
				Detail json.RawMessage `json:"detail"`
			}
			if json.Unmarshal(raw, &projection) != nil {
				contentOK = false
				continue
			}
			if want, ok := legacy[id]; ok {
				contentOK = contentOK && fieldsEqualJSON(projection.Detail, want)
			}
		}
		f.judge("redaction-export", "real-exporter-reconstructed-content", contentOK && exportMatches == 0 && len(archived) > len(legacy), "actual exporter objects reconstruct all rows with valid lengths/hashes and redacted legacy content", map[string]any{"rows": len(archived), "fragmented_rows": fragments, "known_shape_matches": exportMatches, "content_equal": contentOK})
		large := archived[largeID]
		var projection struct {
			Detail struct {
				Note string `json:"note"`
			} `json:"detail"`
		}
		largeOK := json.Unmarshal(large, &projection) == nil && projection.Detail.Note == largeWant
		marker := bytes.Index(large, []byte("[redacted]"))
		across := marker < audit.ProjectionFragmentBytes && marker+len("[redacted]") > audit.ProjectionFragmentBytes
		f.judge("sentinel-across-cuts", "legacy-token-spans-four-mib-fragments", sourceCut && largeOK && across && fragments > 0, "source token and redacted marker cross a real 4-MiB fragment cut, with complete expected content", map[string]any{"source_straddles": sourceCut, "marker_straddles": across, "complete_content_equal": largeOK, "rendered_bytes": len(large), "fragmented_rows": fragments})
	}
	after := fieldsReadAuthority(r, a.ID)
	f.judge("authority-unchanged", "signed-object-authority-canonical-hash-events", original && before == after, "original signed request, authority reason, canonical record, hash and events unchanged", map[string]any{"original_signed_bytes_present": original, "reason_equal": before.Reason == after.Reason, "record_id_equal": before.RecordID == after.RecordID, "canonical_equal": before.Body == after.Body, "events_equal": before.Events == after.Events})
	return true
}

func fieldsSignedAsk(r *writerRig, p pod, name, reason string) writerAsk {
	signed, err := record.Sign(p.key, r.front.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}}, reason, "", nil, time.Now())
	if err != nil {
		r.t.Fatal("sign private fixture request")
	}
	status, data := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": signed})
	writerStatus(r.t, status, 200)
	return r.asked(data, "fields-"+name)
}

func fieldsLargeLegacy(r *writerRig, at time.Time, token string) (int64, string, bool) {
	var id int64
	if r.db.QueryRow(context.Background(), `select nextval(pg_get_serial_sequence('audit','id'))`).Scan(&id) != nil {
		r.t.Fatal("reserve immutable legacy identity")
	}
	prefix := fmt.Sprintf(`{"source_generation":"00000000-0000-0000-0000-000000000000","audit_id":%d,"at":"%s","xact_id":null,"kind":"request.judged","enrollment_id":null,"request_id":null,"grant_id":null,"actor":"fixture","detail":{"note":"`, id, at.Format(time.RFC3339Nano))
	padding := strings.Repeat(" ", audit.ProjectionFragmentBytes-len(prefix)-6)
	// The tail starts with a space: a token's shape runs on through the characters it may hold,
	// so a letter against the token would be redacted with it.
	tail := strings.Repeat(" z", (5<<20)/2)
	note := padding + token + tail
	if _, err := r.db.Exec(context.Background(), `insert into audit(id,at,kind,actor,detail) values($1,$2,'request.judged','fixture',$3::jsonb)`, id, at, string(fieldsJSON(map[string]string{"note": note}))); err != nil {
		r.t.Fatal("insert immutable large legacy fixture (content withheld)")
	}
	return id, padding + "[redacted]" + tail, len(prefix)+len(padding) < audit.ProjectionFragmentBytes && len(prefix)+len(padding)+len(token) > audit.ProjectionFragmentBytes
}

func fieldsNewModelRows(t *testing.T, f auditFieldsRun, r *writerRig, cli requesterSession, text string, known []string) {
	model := proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{})
	endpoint := startPlainService(t, model.Answer)
	dispatch := startPlainService(t, proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{}).Answer)
	metadata := startPlainService(t, proxyrulestest.NewMetadataStand(proxyrulestest.MetadataOptions{}).Answer)
	fieldsAppendSecrets(r, []map[string]any{
		{"name": testSecretsPrefix + "redaction-model-deny", "tags": map[string]string{"owner": ada, "tier": "human", "judge": "900", "guidance": "deny the synthetic request"}, "value": "fixture-deny-value"},
		{"name": testSecretsPrefix + "redaction-model-garbled", "tags": map[string]string{"owner": ada, "tier": "human", "judge": "900", "guidance": "read the synthetic request"}, "value": "fixture-garbled-value"},
	})
	r.boot("BROKER_JUDGE_MODEL_URL="+endpoint.URL(), "BROKER_JUDGE_MODEL="+testJudgeModel, "BROKER_JUDGE_MODEL_AUDIENCE="+testJudgeAudience, "BROKER_JUDGE_DISPATCH_URL="+dispatch.URL(), "BROKER_JUDGE_DISPATCH_TOKEN_FILE="+judgeTokenFile(t), "GCE_METADATA_HOST="+metadata.Addr())
	for _, c := range []struct{ name, answer string }{{"REDACTION_MODEL_DENY", string(fieldsJSON(map[string]string{"verdict": "deny", "reason": text}))}, {"REDACTION_MODEL_GARBLED", "invalid verdict " + text}} {
		model.Answers(proxyrulestest.ModelAnswer{Text: c.answer})
		code, body := r.cli(cli, "request", c.name, "--reason", "ACME-7123 request "+text, "--json")
		if code != cliExitPending {
			t.Fatalf("model request exited %d (body withheld)", code)
		}
		a := r.asked(body, "redaction-model")
		complete := auditWait(60*time.Second, func() bool {
			return r.count(`select count(*) from audit where request_id=$1 and kind='request.judged'`, a.ID) > 0
		})
		var raw []byte
		if complete {
			if r.db.QueryRow(context.Background(), `select jsonb_agg(jsonb_build_object('kind',kind,'detail',detail,'facts',facts)) from audit where request_id=$1`, a.ID).Scan(&raw) != nil {
				t.Fatal("read actual model projections")
			}
		}
		var shape bool
		if complete {
			if r.db.QueryRow(context.Background(), `select case when $2 then detail ? 'raw_answer' and detail ? 'error' and jsonb_array_length(detail->'calls')>0 else detail->>'applied'='false' and jsonb_array_length(detail->'calls')>0 end from audit where request_id=$1 and kind='request.judged' order by id desc limit 1`, a.ID, c.name == "REDACTION_MODEL_GARBLED").Scan(&shape) != nil {
				t.Fatal("read model caller-field presence")
			}
		}
		f.judge("redaction-caller-fields", c.name, complete && shape && fieldsMatches(raw, known) == 0, "real model caller fields, including nested calls and failed raw answer, contain no sentinel", map[string]any{"row_observed": complete, "caller_fields_present": shape, "known_shape_matches": fieldsMatches(raw, known)})
	}
}
