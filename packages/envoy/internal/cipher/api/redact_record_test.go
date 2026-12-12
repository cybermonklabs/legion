package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The credentials a session puts in its own text below, each written in pieces so no line of this
// file holds a whole credential shape for a scanner to report, and none real: their
// random-looking parts spell NotASecret. A PEM key's check reads the one line of its body, which a
// JSON document's escaping of the block's newlines leaves as it is.
var (
	recordGitHubToken = strings.Join([]string{"gh", "p_", strings.Repeat("NotASecretGH", 3)}, "")
	recordAWSKey      = strings.Join([]string{"AK", "IA", "NOTASECRETAWS000"}, "")
	recordSlackToken  = strings.Join([]string{"xo", "xb-", "0000-NotASecretSlack"}, "")
	recordPEMBody     = "NotASecretPEM"
	recordPEMKey      = strings.Join([]string{"-----BEGIN ", "PRIVATE KEY-----\n", recordPEMBody, "\n-----END ", "PRIVATE KEY-----"}, "")
	// recordTokens are every credential the session's text holds, as a check looks for them.
	recordTokens = []string{recordGitHubToken, recordAWSKey, recordSlackToken, recordPEMBody}
)

// workerValue is the value newTestServer stores for WORKER_TOKEN: nine bytes, so a release of it
// redacts it wherever the release's own text holds it.
const workerValue = "worker-v1"

// noneOf fails t for each of secrets text holds, naming where the text is from and the secret by
// its length alone, so a failure prints no fixture credential.
func noneOf(t *testing.T, where, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds a secret of %d bytes a session put in its text", where, len(secret))
		}
	}
}

// recordedText is every record capture holds, its message and each attribute as Go prints it.
func recordedText(capture *logtest.Recorder) string {
	var text strings.Builder
	for _, r := range capture.Records() {
		text.WriteString(r.Message)
		r.Attrs(func(a slog.Attr) bool {
			fmt.Fprintf(&text, " %s=%v", a.Key, a.Value.Any())
			return true
		})
		text.WriteByte('\n')
	}
	return text.String()
}

// TestATokenInCallerTextReachesNoRecord drives a session's request whose signed reason holds a
// GitHub token, an AWS key id and a Slack token, and a release of its grant whose call's reason
// and command hold them too, a PEM private key, and the value the release handed out: none of
// them is in the release's grant.used row, in the grant-log route's answer, in a grant-log line or
// in the release's line. A grant.used and a request.judged row written before the broker
// redacted, inserted as they were, holding the tokens in their caller text and in a key no shape
// names, reach the route's answer redacted too.
func TestATokenInCallerTextReachesNoRecord(t *testing.T) {
	t.Parallel()
	ts, reviewToken, _ := newGrantLogServer(t)
	capture := &logtest.Recorder{}
	ts.machine.Log = slog.New(capture)
	period := closeGrantLogPeriod(t, ts)
	enrollmentID, key := ts.newSessionEnrollment(t, "box-"+t.Name(), testApprover)

	reason := "deploy with " + recordGitHubToken + " and " + recordAWSKey + " for " + recordSlackToken
	status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequestFor(t, key, ts.URL, reason, 3600, "WORKER_TOKEN")})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
		t.Fatalf("POST /v1/requests for WORKER_TOKEN = %d %s, want it granted at once", status, body)
	}
	grantID := *created.GrantID
	callReason := "rerun with " + recordSlackToken + " and " + workerValue
	command := []string{"curl", "-H", "Authorization: Bearer " + recordGitHubToken, "-u", "x:" + workerValue, "--key", recordPEMKey}
	if status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values",
		map[string]any{"command": command, "reason": callReason}); status != http.StatusOK {
		t.Fatalf("POST /v1/grants/%s/values = %d %s, want 200", grantID, status, body)
	}
	secrets := append([]string{workerValue}, recordTokens...)

	var used string
	if err := ts.Store.Pool.QueryRow(context.Background(),
		`select detail::text from audit where kind='grant.used' and grant_id=$1`, grantID).Scan(&used); err != nil {
		t.Fatalf("read the release's grant.used row: %v", err)
	}
	noneOf(t, "the release's grant.used row", used, secrets...)
	if !strings.Contains(used, "[redacted]") {
		t.Fatalf("the release's grant.used row holds no marker, so it is not the row of this release's text: %d bytes", len(used))
	}

	// Rows an older broker wrote, as they were: a release's row with its session's text as typed,
	// and a judge's verdict that quoted it, each with a key no shape of its kind names.
	legacy := map[string]string{
		"grant.used": `{"names":["WORKER_TOKEN"],"reason":"` + reason + `","call_reason":"` + recordSlackToken +
			`","command":["curl","` + recordGitHubToken + `"],"note":["` + recordAWSKey + `"]}`,
		"request.judged": `{"model":"m-1","asked":true,"reason":"it quoted ` + recordGitHubToken + `","calls":[{"key":"WORKER_TOKEN","reason":"` +
			recordAWSKey + `","verdict":"granted"}],"quoted":{"text":"` + recordSlackToken + `"}}`,
	}
	for kind, detail := range legacy {
		if _, err := ts.Store.Pool.Exec(context.Background(),
			`insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail) values ($1, $2, $3, $4, $5, $6::jsonb)`,
			kind, enrollmentID, created.RequestID, grantID, "session:"+enrollmentID, detail); err != nil {
			t.Fatalf("insert a %s row as an older broker wrote it: %v", kind, err)
		}
	}
	// The strict reader uses only frozen facts, so the expansion's real producer freezes
	// these older rows before the route reads them.
	if pass, err := store.BackfillAuditFacts(context.Background(), ts.Store); err != nil || !pass.Complete() || pass.Inserted != int64(len(legacy)) {
		t.Fatalf("freeze the older rows: %+v, %v", pass, err)
	}

	ts.closeByMark(t, period.until)
	status, body = ts.grantLog(t, reviewToken, period.params())
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grant-log = %d %s, want 200", status, body)
	}
	answer := decode[wireGrantLog](t, body)
	kinds := map[string]int{}
	for _, ev := range answer.Events {
		kinds[ev.Kind]++
	}
	if kinds["grant.used"] != 2 || kinds["request.judged"] != 1 || kinds["request.created"] != 1 {
		t.Fatalf("the grant log answered kinds %v, want the request, the release's row and the two older rows", kinds)
	}
	noneOf(t, "the grant-log route's answer", string(body), secrets...)

	lines := grantLogLines(t, capture)
	if len(lines) == 0 {
		t.Fatal("the request wrote no grant-log line, so none was read")
	}
	noneOf(t, "a grant-log line", recordedText(capture), secrets...)
	release := lastRelease(t, capture, grantID)
	if release["reason"] == nil || release["call_reason"] == nil || release["command"] == nil {
		t.Fatalf("the release's line = %v, want reason, call_reason and command", release)
	}
	noneOf(t, "the release's line", fmt.Sprint(release), secrets...)
}

// signedRecord is what the broker holds of a request that decides who may have what: the reason
// its requests row keeps (the reason the policy and the approval read), its record's id and
// canonical body (which holds the signed request object verbatim), and the record's events.
type signedRecord struct {
	reason, recordID, body string
	events                 []string
}

// readSignedRecord reads the signed record of requestID and recordID.
func readSignedRecord(t *testing.T, ts *testServer, requestID, recordID string) signedRecord {
	t.Helper()
	ctx := context.Background()
	var held signedRecord
	if err := ts.Store.Pool.QueryRow(ctx, `select r.reason, c.id, c.body from requests r join credential_requests c on c.id = r.record_id where r.id=$1 and c.id=$2`,
		requestID, recordID).Scan(&held.reason, &held.recordID, &held.body); err != nil {
		t.Fatalf("read the request's record: %v", err)
	}
	rows, err := ts.Store.Pool.Query(ctx, `select to_jsonb(e)::text from credential_request_events e where record_id=$1 order by id`, recordID)
	if err != nil {
		t.Fatalf("read the record's events: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("read the record's events: %v", err)
		}
		held.events = append(held.events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the record's events: %v", err)
	}
	return held
}

// TestAuditRedactionLeavesTheSignedRequestUnchanged: a request whose signed reason holds a token,
// approved by its person, released with a call's reason and a command holding tokens, and read
// through the grant log, leaves the broker holding exactly what was signed: the reason its
// requests row keeps for authority, the record's canonical body with the signed request object
// in it, the body's hash as the record's id, and the record's events are the same bytes before and
// after the projections that redacted copies of them.
func TestAuditRedactionLeavesTheSignedRequestUnchanged(t *testing.T) {
	t.Parallel()
	ts, reviewToken, _ := newGrantLogServer(t)
	ts.machine.Log = slog.New(&logtest.Recorder{})
	period := closeGrantLogPeriod(t, ts)
	enrollmentID, key := ts.newSessionEnrollment(t, "box-"+t.Name(), testApprover)

	reason := "approve with " + recordGitHubToken + " and " + recordAWSKey
	signed := signAgentSecretRequestFor(t, key, ts.URL, reason, 3600, "DEEL_API_KEY")
	status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": signed})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests for DEEL_API_KEY = %d %s, want a pending record", status, body)
	}
	ts.decide(t, testApprover, *created.RecordID, true)
	status, body = ts.session(t, key, enrollmentID, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
	read := decode[wireRequestStatus](t, body)
	if status != http.StatusOK || read.State != "granted" || read.GrantID == nil {
		t.Fatalf("GET /v1/requests/%s after approval = %d %s, want granted with a grant", created.RequestID, status, body)
	}

	before := readSignedRecord(t, ts, created.RequestID, *created.RecordID)
	if before.reason != reason {
		t.Fatalf("the requests row keeps a reason of %d bytes, want the %d the session signed", len(before.reason), len(reason))
	}
	if sum := sha256.Sum256([]byte(before.body)); hex.EncodeToString(sum[:]) != before.recordID || !strings.Contains(before.body, "request: "+signed+"\n") {
		t.Fatal("the record's body does not hold the signed request object verbatim under its own hash")
	}

	if status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+*read.GrantID+"/values",
		map[string]any{"command": []string{"curl", "-H", "Authorization: Bearer " + recordGitHubToken}, "reason": "again with " + recordSlackToken}); status != http.StatusOK {
		t.Fatalf("POST /v1/grants/%s/values = %d %s, want 200", *read.GrantID, status, body)
	}
	ts.closeByMark(t, period.until)
	status, body = ts.grantLog(t, reviewToken, period.params())
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grant-log = %d %s, want 200", status, body)
	}
	answered := eventFor(t, decode[wireGrantLog](t, body).Events, "request.created", created.RequestID)
	if answered.Reason == reason || !strings.Contains(answered.Reason, "[redacted]") {
		t.Fatalf("the grant log answered the request's reason as signed (%d bytes): the projection this test holds the record against redacted nothing", len(answered.Reason))
	}

	if after := readSignedRecord(t, ts, created.RequestID, *created.RecordID); !reflect.DeepEqual(after, before) {
		t.Errorf("the signed record changed across the release and the grant-log read: reason %d → %d bytes, body %d → %d bytes, id equal %t, events %d → %d",
			len(before.reason), len(after.reason), len(before.body), len(after.body), before.recordID == after.recordID, len(before.events), len(after.events))
	}
}
