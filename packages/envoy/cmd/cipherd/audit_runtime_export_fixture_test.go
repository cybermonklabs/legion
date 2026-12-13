//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// exportJudgedEntries is how many judge keys the oversized judged row's source request names,
// and how many prepared failed-call entries the row holds, one for each key.
const exportJudgedEntries = 2000

// exportJudgedFixture is the oversized request.judged row. Its source state is real: the brokers
// serve exportJudgedEntries memory-store keys with a judge tag, and the real CLI asks for all of
// them in one request, which stays pending, since no broker the fixture starts runs a judge
// (prepare). The row is fixture data: one typed audit.RequestJudged event with a prepared failed
// call for each key, which the test writes itself through store.AppendAudit, the broker's one
// audit writer, in one transaction of the fixture database (commit). Its entries are no
// observation of model calls.
type exportJudgedFixture struct {
	keys    []string
	secrets string
	// answer is every entry's raw answer: the deterministic reply outside the two verdict words,
	// 2,000 runes. callError is every entry's error, the one judge.Model.Ask writes for a reply
	// whose verdict is neither word.
	answer, callError string
	// requestID is the pending request prepare made, and enrollmentID the enrollment of the CLI
	// session that made it.
	requestID, enrollmentID string
}
type exportJudgedReference struct {
	Bytes  int64
	SHA256 [32]byte
	body   []byte
}

// exportJudgedObservation is what commit observed of the committed row against what it prepared
// and read: counts, lengths and flags, never the row's text, a request key or an identity.
type exportJudgedObservation struct {
	// Entries is how many entries the prepared event holds; Calls, UniqueKeys and FailedVerdicts
	// count the committed row's entries, its distinct keys and its failed calls with an error.
	Entries        int `json:"entries"`
	Calls          int `json:"calls"`
	UniqueKeys     int `json:"unique_keys"`
	FailedVerdicts int `json:"failed_verdicts"`
	// EntriesEqual counts the committed entries equal, field for field, to the prepared entry at
	// the same place; RawAnswerRunesOK holds when every committed raw answer is 2,000 runes.
	EntriesEqual     int  `json:"entries_equal"`
	RawAnswerRunesOK bool `json:"raw_answer_runes_ok"`
	// DetailEqual holds when the committed detail is the prepared event's, key for key.
	DetailEqual bool `json:"detail_equal"`
	DetailBytes int  `json:"detail_bytes"`
	// SourceState holds when the request the row names is the CLI session's request, still
	// pending, for every key in key order. FactsEqual holds when the facts the writer froze equal
	// the fixture's own read of that request, its enrollment and its secrets in the writer
	// transaction; FactsSecrets counts the frozen secrets.
	SourceState  bool `json:"source_state"`
	FactsEqual   bool `json:"facts_equal"`
	FactsSecrets int  `json:"facts_secrets"`
	// ProjectionBytes is the independent reference's length.
	ProjectionBytes int64 `json:"projection_bytes"`
	// OwnCommit holds when the server acknowledged the writer transaction's COMMIT, the row's
	// transaction ID then reads committed, and the committed row has the identity that
	// transaction read of it. commit ends its test before it answers without it.
	OwnCommit bool `json:"own_commit"`
	Complete  bool `json:"complete"`
}

func newExportJudgedFixture(t *testing.T) *exportJudgedFixture {
	t.Helper()
	f := &exportJudgedFixture{callError: `the model answered the verdict "outside", which is neither grant nor deny`}
	type secret struct {
		Name  string            `json:"name"`
		Tags  map[string]string `json:"tags"`
		Value string            `json:"value"`
	}
	secrets := []secret{{Name: testSecretsPrefix + "audit-export-release", Tags: map[string]string{"owner": "shared", "tier": "agent"}, Value: "audit-export-synthetic-value"}}
	for i := range exportJudgedEntries {
		name := fmt.Sprintf("AUDIT_J%04d", i)
		f.keys = append(f.keys, name)
		secrets = append(secrets, secret{Name: testSecretsPrefix + fmt.Sprintf("audit-j%04d", i), Tags: map[string]string{"owner": "audit-owner@example.com", "tier": "human", "judge": "900"}, Value: "synthetic-judge-value"})
	}
	body, err := json.Marshal(map[string]any{"secrets": secrets})
	if err != nil {
		t.Fatal(err)
	}
	f.secrets = exportWriteFixture(t, "export-2000-judge-keys.json", body)
	// The whole reply is exactly 2,000 runes. A failed call keeps it as its raw answer; a call
	// that granted or denied would keep none.
	const head = `{"verdict":"outside","reason":"`
	const tail = `"}`
	f.answer = head + strings.Repeat("界", 2000-utf8.RuneCountInString(head+tail)) + tail
	return f
}

// configure has every broker r starts after it serve the fixture's keys.
func (f *exportJudgedFixture) configure(r *exportRig) {
	r.files = append(r.files, f.secrets)
	r.env = append(r.env, "BROKER_MEMORY_SECRETS_FILE="+f.secrets)
}

// prepare makes the row's referenced source state through the real CLI and the serving broker:
// one request of the rig's CLI session for every key, which stays pending for its person. It is
// setup, made before anything is timed.
func (f *exportJudgedFixture) prepare(t *testing.T, r *exportRig) {
	t.Helper()
	session := r.cliSession()
	args := append([]string{"request"}, f.keys...)
	args = append(args, "--reason", "audit large judged row fixture", "--json")
	code, out, _ := exportCLI(t, r.x.in.agentSecrets, r.front.URL, session.keyDir, args...)
	var answer struct {
		ID    string `json:"request_id"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(out, &answer); err != nil || code != cliExitPending || answer.State != "pending" || answer.ID == "" {
		// The CLI's exit code and the answer's state word name why, and nothing of its text.
		r.x.e.record("", "judged-fixture-source-request", auditUnknown, map[string]any{"exit": cliExitPending, "state": "pending"}, map[string]any{"exit": code, "state": answer.State, "answer_parsed": err == nil, "request_id": answer.ID != ""})
		t.Fatal("the CLI's request for every fixture key, the judged row's source state, is not pending")
	}
	f.requestID, f.enrollmentID = answer.ID, session.enrollmentID
}

// event is the row's typed event, as requests.Machine.LogJudged writes one for a request its
// judge hands over: the enrollment the request names, the judge's actor, and the verdict a
// pending request reads. Each key's entry is a failed call with the fixture's error and raw
// answer, in the request's key order; the run's error and raw answer are the first call's, as
// the judge's combine reports them.
func (f *exportJudgedFixture) event(enrollment string) audit.RequestJudged {
	calls := make([]audit.JudgedCall, len(f.keys))
	for i, key := range f.keys {
		calls[i] = audit.JudgedCall{Error: new(f.callError), Key: key, RawAnswer: f.answer, Verdict: audit.CallFailed}
	}
	return audit.RequestJudged{EnrollmentID: enrollment, RequestID: f.requestID, Actor: record.JudgeActor(testJudgeModel), Judged: audit.Judged{
		Asked: true, Calls: calls, Error: new("the call deciding " + f.keys[0] + ": " + f.callError),
		Model: testJudgeModel, RawAnswer: f.answer, Verdict: requests.JudgedHandedOver,
	}}
}

// source is the fixture's own read, in the writer transaction tx before its append, of the grant
// log's fields of the source request and its enrollment: the facts the writer must freeze,
// redacted as audit.FreezeFacts redacts a request.judged row's. The request's row is taken for
// share, as requests.Machine.LogJudged takes it, so no decision changes it before the append
// reads it again. enrollment is the enrollment the request names, and ok reports whether the
// request is the intended one: the CLI session's, still pending, for every key in key order.
func (f *exportJudgedFixture) source(ctx context.Context, tx pgx.Tx) (want audit.Facts, enrollment string, ok bool, err error) {
	err = tx.QueryRow(ctx, `select e.id::text, coalesce(e.kind, ''), coalesce(e.session_id, ''), coalesce(e.runtime_id, ''),
			coalesce(e.operator, ''), coalesce(c.service, ''), coalesce(req.state, ''), coalesce(req.allowed_approver, ''),
			coalesce(req.decided_by, ''), coalesce(req.lifetime_seconds, 0), coalesce(req.reason, ''), coalesce(req.decision_detail, '')
		from requests req join enrollments e on e.id = req.enrollment_id
		left join launcher_credentials c on c.id = e.launcher_credential_id
		where req.id = $1 for share of req`, f.requestID).
		Scan(&enrollment, &want.Session.Kind, &want.Session.SessionID, &want.Session.RuntimeID, &want.Person, &want.ClaimedService,
			&want.State, &want.Approver, &want.DecidedBy, &want.LifetimeSeconds, &want.Reason, &want.Detail)
	if err != nil {
		return audit.Facts{}, "", false, err
	}
	if err = tx.QueryRow(ctx, `select coalesce((select detail->>'service' from audit where request_id = $1 and kind = 'request.created' order by id limit 1), '')`, f.requestID).Scan(&want.Service); err != nil {
		return audit.Facts{}, "", false, err
	}
	rows, err := tx.Query(ctx, `select name, decision from request_secrets where request_id = $1 order by name`, f.requestID)
	if err != nil {
		return audit.Facts{}, "", false, err
	}
	if want.Secrets, err = pgx.CollectRows(rows, pgx.RowToStructByPos[audit.FactsSecret]); err != nil {
		return audit.Facts{}, "", false, err
	}
	ok = enrollment == f.enrollmentID && want.State == "pending" && len(want.Secrets) == len(f.keys)
	for i, s := range want.Secrets {
		ok = ok && i < len(f.keys) && s.Name == f.keys[i] && s.Decision != ""
	}
	return (audit.Redactor{}).Facts(want), enrollment, ok, nil
}

// commit writes the oversized row: the fixture's one typed event, through one store.AppendAudit
// call in one transaction of the fixture database, which freezes the row's facts from the request
// prepare made. The row is the one request.judged row of that request the transaction inserted,
// read in it by its own transaction ID. The time answered is when the transaction's COMMIT was
// sent, no later than the commit itself, and is answered only after the server acknowledged that
// COMMIT and the row's transaction ID reads committed. A write, COMMIT or read-back that is not
// proved records UNKNOWN and ends t, so nothing is timed from it. The observation says whether
// the committed entries, facts and independent reference meet the fixture's preconditions.
func (f *exportJudgedFixture) commit(t *testing.T, r *exportRig) (auditPublished, exportJudgedReference, time.Time, exportJudgedObservation) {
	t.Helper()
	if f.requestID == "" {
		t.Fatal("the judged fixture commits only after prepare made its source request")
	}
	unproved := func(stage string, err error) {
		t.Helper()
		r.x.e.record("", "judged-fixture-write", auditUnknown, "one store.AppendAudit transaction of the fixture database that inserted the row, whose COMMIT the server acknowledged and whose transaction ID then reads committed", map[string]any{"stage": stage, "facts_source_missing": errors.Is(err, store.ErrAuditFactsSourceMissing)})
		t.Fatalf("the judged fixture's writer transaction is unproved at %s", stage)
	}
	tx, err := r.db.Begin(r.ctx)
	if err != nil {
		unproved("begin", err)
	}
	// A no-op once the COMMIT below is acknowledged.
	defer func() { _ = tx.Rollback(context.Background()) }()
	want, enrollment, sourceOK, err := f.source(r.ctx, tx)
	if err != nil {
		unproved("source-state", err)
	}
	event := f.event(enrollment)
	if err := store.AppendAudit(r.ctx, tx, nil, event); err != nil {
		unproved("append", err)
	}
	var g, xid string
	var id int64
	var at time.Time
	rows, err := tx.Query(r.ctx, `select source_generation::text, xact_id::text, id, at from audit
		where kind = 'request.judged' and request_id = $1 and xact_id = pg_current_xact_id()`, f.requestID)
	if err != nil {
		unproved("own-row", err)
	}
	own := 0
	for rows.Next() {
		own++
		if err := rows.Scan(&g, &xid, &id, &at); err != nil {
			rows.Close()
			unproved("own-row", err)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		unproved("own-row", err)
	}
	if own != 1 {
		unproved("own-row", fmt.Errorf("the transaction holds %d request.judged rows of its request", own))
	}
	// Encode these expectations before the COMMIT's send time, outside the delivery window.
	prepared := event.Judged
	preparedJSON, preparedErr := json.Marshal(prepared)
	wantJSON, wantErr := json.Marshal(want)
	sent := time.Now()
	if err := tx.Commit(r.ctx); err != nil {
		unproved("commit", err)
	}
	var status *string
	if err := r.db.QueryRow(r.ctx, `select pg_xact_status($1::xid8)`, xid).Scan(&status); err != nil {
		unproved("xact-status", err)
	}
	if status == nil || *status != "committed" {
		unproved("xact-status", errors.New("the row's transaction ID does not read committed"))
	}
	var readGeneration, readXID, actor string
	var detail, facts []byte
	var readAt time.Time
	var enrollmentID, requestID, grantID *string
	if err := r.db.QueryRow(r.ctx, `select source_generation::text, xact_id::text, at, coalesce(actor, ''), detail::text, coalesce(facts::text, 'null'),
		enrollment_id::text, request_id::text, grant_id::text from audit where id = $1 and kind = 'request.judged'`, id).
		Scan(&readGeneration, &readXID, &readAt, &actor, &detail, &facts, &enrollmentID, &requestID, &grantID); err != nil {
		unproved("read-back", err)
	}
	if readGeneration != g || readXID != xid || !readAt.Equal(at) {
		unproved("read-back", errors.New("the committed row's identity differs from what its transaction read"))
	}
	generation, err := audit.ParseSourceGeneration(g)
	if err != nil {
		unproved("identity", err)
	}
	transaction, err := strconv.ParseUint(xid, 10, 64)
	if err != nil {
		unproved("identity", err)
	}
	p := auditPublished{Identity: audit.ProjectionIdentity{SourceGeneration: generation, AuditID: id, At: at}, Cursor: audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: transaction, AuditID: id}}
	obs := exportJudgedObservation{Entries: len(prepared.Calls), DetailBytes: len(detail), SourceState: sourceOK, OwnCommit: true}
	if preparedErr == nil {
		obs.DetailEqual = fieldsEqualJSON(detail, preparedJSON)
	}
	var persisted audit.Judged
	if err := json.Unmarshal(detail, &persisted); err == nil {
		keys := make(map[string]bool, len(persisted.Calls))
		obs.Calls, obs.RawAnswerRunesOK = len(persisted.Calls), len(persisted.Calls) > 0
		for i, call := range persisted.Calls {
			keys[call.Key] = true
			obs.RawAnswerRunesOK = obs.RawAnswerRunesOK && utf8.RuneCountInString(call.RawAnswer) == 2000
			if call.Verdict == audit.CallFailed && call.Error != nil && *call.Error != "" {
				obs.FailedVerdicts++
			}
			if i < len(prepared.Calls) && reflect.DeepEqual(call, prepared.Calls[i]) {
				obs.EntriesEqual++
			}
		}
		obs.UniqueKeys = len(keys)
	}
	var frozen audit.Facts
	if err := json.Unmarshal(facts, &frozen); err == nil {
		obs.FactsSecrets = len(frozen.Secrets)
		if wantErr == nil {
			obs.FactsEqual = fieldsEqualJSON(facts, wantJSON)
		}
	}
	var projection bytes.Buffer
	fmt.Fprintf(&projection, `{"source_generation":%s,"audit_id":%d,"at":%s,"xact_id":%s,"kind":"request.judged","enrollment_id":%s,"request_id":%s,"grant_id":%s,"actor":%s,"detail":`, exportJSON(g), id, exportJSON(at.UTC().Format(time.RFC3339Nano)), exportJSON(xid), exportNullableJSON(enrollmentID), exportNullableJSON(requestID), exportNullableJSON(grantID), exportJSON(actor))
	if err := exportReferenceJSON(&projection, detail, "judged", audit.KindRequestJudged); err != nil {
		t.Fatal(err)
	}
	projection.WriteString(`,"facts":`)
	if err := exportReferenceJSON(&projection, facts, "facts", audit.KindRequestJudged); err != nil {
		t.Fatal(err)
	}
	projection.WriteByte('}')
	ref := exportJudgedReference{Bytes: int64(projection.Len()), body: projection.Bytes(), SHA256: sha256.Sum256(projection.Bytes())}
	obs.ProjectionBytes = ref.Bytes
	n := exportJudgedEntries
	obs.Complete = obs.SourceState && obs.Entries == n && obs.Calls == n && obs.UniqueKeys == n && obs.EntriesEqual == n && obs.FailedVerdicts == n &&
		obs.RawAnswerRunesOK && obs.DetailEqual && obs.FactsEqual && obs.FactsSecrets == n && ref.Bytes > 8<<20
	return p, ref, sent, obs
}

func exportJSON(s string) string { v, _ := json.Marshal(s); return string(v) }
func exportNullableJSON(s *string) string {
	if s == nil {
		return "null"
	}
	return exportJSON(*s)
}

// This unmeasured oracle uses encoding/json and the established whole-string
// redactor. It preserves PostgreSQL's emitted key/number order and never calls
// the streaming Projection, native span helper, Window or archive decoder.
func exportReferenceJSON(w io.Writer, input []byte, policy string, kind audit.Kind) error {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value func(string) error
	value = func(policy string) error {
		if policy == "command" {
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				return err
			}
			var args []string
			if json.Unmarshal(raw, &args) != nil || args == nil {
				return exportReferenceJSON(w, raw, "text", kind)
			}
			encoded, err := json.Marshal((audit.Redactor{}).Command(args).Args())
			if err != nil {
				return err
			}
			_, err = w.Write(encoded)
			return err
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token := token.(type) {
		case json.Delim:
			switch token {
			case '{':
				if _, err := io.WriteString(w, "{"); err != nil {
					return err
				}
				first := true
				for decoder.More() {
					keyToken, err := decoder.Token()
					if err != nil {
						return err
					}
					key, ok := keyToken.(string)
					if !ok {
						return fmt.Errorf("reference object key")
					}
					if !first {
						_, _ = io.WriteString(w, ",")
					}
					first = false
					_, _ = io.WriteString(w, exportJSON(key)+":")
					next := "text"
					if policy == "keep" {
						next = "keep"
					} else if policy == "grant-used" {
						switch key {
						case "airlock", "names":
							next = "keep"
						case "command":
							next = "command"
						}
					} else if policy == "judged" {
						switch key {
						case "applied", "applied_unknown", "asked", "checks", "model", "not_applied", "not_pending", "priced", "tokens", "verdict":
							next = "keep"
						case "calls":
							next = "calls"
						}
					} else if policy == "call" {
						if key == "key" || key == "verdict" {
							next = "keep"
						}
					} else if policy == "facts" {
						switch key {
						case "session", "person", "service", "claimed_service", "secrets", "state", "approver", "decided_by", "lifetime_seconds":
							next = "keep"
						case "raw":
							switch kind {
							case audit.KindGrantUsed:
								next = "grant-used"
							case audit.KindRequestJudged:
								next = "judged"
							}
						}
					}
					if err := value(next); err != nil {
						return err
					}
				}
				end, err := decoder.Token()
				if err != nil || end != json.Delim('}') {
					return fmt.Errorf("reference object end")
				}
				_, err = io.WriteString(w, "}")
				return err
			case '[':
				_, _ = io.WriteString(w, "[")
				first := true
				next := policy
				if next == "calls" {
					next = "call"
				} else if next == "grant-used" {
					// Only a detail object selects grant.used's field rules.
					next = "text"
				}
				for decoder.More() {
					if !first {
						_, _ = io.WriteString(w, ",")
					}
					first = false
					if err := value(next); err != nil {
						return err
					}
				}
				end, err := decoder.Token()
				if err != nil || end != json.Delim(']') {
					return fmt.Errorf("reference array end")
				}
				_, err = io.WriteString(w, "]")
				return err
			}
		case string:
			if policy != "keep" {
				token = (audit.Redactor{}).Text(token).String()
			}
			_, err = io.WriteString(w, exportJSON(token))
			return err
		case json.Number:
			_, err = io.WriteString(w, token.String())
			return err
		case bool:
			_, err = io.WriteString(w, strconv.FormatBool(token))
			return err
		case nil:
			_, err = io.WriteString(w, "null")
			return err
		}
		return fmt.Errorf("reference token")
	}
	if err := value(policy); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("reference trailing content")
	}
	return nil
}

var exportErrorStates = []string{"unfinished-pem-header", "aws-token-candidate", "unterminated-pem-block"}

// exportPieceBytes is the native piece width of projection v1's span helper: payload piece i of a
// scalar holds its bytes [i*exportPieceBytes, (i+1)*exportPieceBytes). The fixture probe checks
// that every string descriptor of a matrix fixture declares it.
const exportPieceBytes = 262144

// The fixtures' credential shapes are written in parts, so no source line holds a whole one.
const (
	exportPEMHeader = "-----BEGIN " + "PRIVATE KEY-----\n"
	exportPEMEnd    = "-----END " + "PRIVATE KEY-----"
	// exportAWSShape is an AWS-access-key-shaped token: AKIA and 16 more characters.
	exportAWSShape = "AK" + "IA" + "AAAAAAAAAAAAAAAA"
	// exportMarkedFill is the caller fill of an oversized row whose start a marked layout's
	// first mark straddles and a prefixed layout's plain prefix holds: fill 3, the earliest fill
	// whose predecessor is a full later fill. Fill 2, the first fill after the classification,
	// fills the stage through its auditexport.FillFragments fragments (exportFillStart) and
	// returns ended buffer. These cells named fill 4 while each later fill held one fragment,
	// since fill 2 then held only the few hundred bytes that complete the second fragment; they
	// moved to fill 3, which needs no third fill before the boundary.
	exportMarkedFill = 3
	// exportPrefixBytes is a prefixed layout's plain prefix, a full fill's FillFragments
	// fragments (exportFillCapBytes): the string begins after the 8.3-MiB filler, inside fill 2,
	// so the prefix holds the start of fill 3, 4 MiB × (1 + FillFragments), on a whole piece.
	exportPrefixBytes = exportFillCapBytes
)

// exportMarkedBoundary is the output offset where caller fill exportMarkedFill begins.
var exportMarkedBoundary = exportFillStart(exportMarkedFill)

// exportNominalAt is the timestamp a layout assumes before the row exists: six fractional
// digits, the longest RFC3339Nano form of a PostgreSQL timestamptz, 27 bytes. Every legal `at`
// formats to 20 bytes (no fraction) or 22 to 27 bytes (one to six digits), so the actual
// timestamp moves later bytes between zero and seven bytes earlier.
var exportNominalAt = time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)

// exportFillStart is the output offset where caller fill j of an oversized row begins, for j >= 3,
// when no fill before it stopped on time (store.AuditProjection's stop rule ends a fill early at a
// fragment boundary): the classification fill takes the stage's inlineRowBytes, a few hundred
// bytes short of 8 MiB, the next fill completes the stage's auditexport.FillFragments fragments,
// through 4 MiB × (1 + FillFragments), and each later fill stages FillFragments fragments more.
// With FillFragments 1 this is (j - 1) × 4 MiB.
func exportFillStart(j int) int64 {
	return audit.ProjectionFragmentBytes * (1 + auditexport.FillFragments*int64(j-2))
}

// exportStateElement is one detail string of an error fixture. A state element's candidate is
// the scalar byte interval [start, end) whose bytes are the named credential candidate.
type exportStateElement struct {
	parts      []auditFixturePart
	start, end int64
	state      bool
}

func exportPartsBytes(parts []auditFixturePart) int64 {
	var n int64
	for _, p := range parts {
		n += int64(len(p.Text)) * int64(p.Count)
	}
	return n
}

// pieces is the inclusive range of payload pieces whose bytes all lie inside the candidate.
func (e exportStateElement) pieces() (first, last int64, ok bool) {
	length := exportPartsBytes(e.parts)
	if !e.state {
		return 0, -1, false
	}
	first = (e.start + exportPieceBytes - 1) / exportPieceBytes
	last = first - 1
	for p := first; p*exportPieceBytes < length && min((p+1)*exportPieceBytes, length) <= e.end; p++ {
		last = p
	}
	return first, last, first <= last
}

// exportPieceAlignedPEM is a short AWS-shaped token, a separator and a terminated PEM private key
// block ending exactly at the scalar's first piece boundary. The redactor marks the token and the
// block separately, and finding the block it already scans one match ahead, so after the token's
// mark the next scan starts at piece 1.
func exportPieceAlignedPEM() []auditFixturePart {
	parts := []auditFixturePart{{"AK" + "IA" + "0000000000000000", 1}, {" ", 1}, {exportPEMHeader, 1},
		{"B ", (exportPieceBytes - 21 - len(exportPEMHeader) - len(exportPEMEnd)) / 2}, {exportPEMEnd, 1}}
	if exportPartsBytes(parts) != exportPieceBytes {
		panic("the piece-aligned PEM prefix does not end at the first piece boundary")
	}
	return parts
}

// exportErrorLayout is one matrix state's fixture recipe. Element 0 is safe filler whose output
// passes 8 MiB, so a confirmed fragment precedes every candidate read.
type exportErrorLayout struct {
	fixture  auditFixture
	elements []exportStateElement
	outputs  []int64
	// marked is the element whose first redaction mark straddles the fill boundary at boundary
	// bytes of output; -1 for a layout whose candidate output is verbatim.
	marked   int
	boundary int64
	// ownMark is true when the straddling mark is the candidate's own: the scan that confirmed
	// the candidate ran in the fill before the boundary, so its match bounds are cached when the
	// next fill starts. Otherwise the mark is a prefix match's and the candidate is not yet read.
	ownMark bool
	// prefixed is the element whose candidate follows a plain prefix of start bytes, which the
	// output reader reads while the candidate's confirmed bounds are cached; -1 for none.
	prefixed int
}

// exportUnterminatedBlock is an unterminated PEM private key block of 6 MiB: a match from its
// header to the scalar's end.
func exportUnterminatedBlock() exportStateElement {
	return exportStateElement{parts: []auditFixturePart{{exportPEMHeader, 1}, {"A ", 3 << 20}}, end: int64(len(exportPEMHeader)) + 6<<20, state: true}
}

// exportTrailingToken is an AWS-shaped token of 1 MiB near its string's end, with only " stop"
// after it: knownCredential matches AKIA[A-Z0-9]{16,} greedily (credentialTokens in
// internal/cipher/audit/redact.go). findKnown's bounded search locates the literal anchor, then an
// anchored regexp trial reads through the token to the space in the string's last piece.
// exportPrefixTrace counts that confirming native read run.
func exportTrailingToken() exportStateElement {
	return exportStateElement{parts: []auditFixturePart{{"AKIA", 1}, {"A", 1 << 20}, {" stop", 1}}, end: 4 + 1<<20, state: true}
}

// exportSafeFiller is a layout's element 0: safe filler, a fresh one per layout, which finish sizes.
func exportSafeFiller() exportStateElement {
	return exportStateElement{parts: []auditFixturePart{{"safe-界\\\"<&-", 350000}}}
}

// exportErrorLayoutFor builds state's layout for a row whose output bytes before its detail value
// number header. Each state element has a candidate starting at a scalar start and a mid-scalar
// run of candidate pieces. A scan's initial reads can reuse the last FETCH window without a
// native reposition. An unfinished PEM header is not a match, so its candidate output is verbatim
// and a later fill begins inside it (exportHeaderPlan). An AWS-shaped token and an unterminated PEM
// block are matches whose bytes only the match reader reads; their marked element places the
// start of fill exportMarkedFill inside its first mark, so that fill's first source read is the
// scan of the candidate at piece 1.
func exportErrorLayoutFor(state, name string, header int64) exportErrorLayout {
	l := exportErrorLayout{marked: -1, prefixed: -1}
	l.elements = []exportStateElement{exportSafeFiller()}
	switch state {
	case "unfinished-pem-header":
		for range 4 {
			l.elements = append(l.elements, exportStateElement{parts: []auditFixturePart{{"-----BEGIN ", 1}, {"A ", 3 << 20}, {"x", 1}}, end: 11 + 6<<20, state: true})
		}
	case "aws-token-candidate":
		l.elements = append(l.elements,
			exportStateElement{parts: []auditFixturePart{{"AKIA", 1}, {"A", 5 << 20}, {" stop", 1}}, end: 4 + 5<<20, state: true},
			exportStateElement{parts: append(exportPieceAlignedPEM(), auditFixturePart{"AKIA", 1}, auditFixturePart{"A", 1 << 20}, auditFixturePart{" stop", 1}), start: exportPieceBytes, end: exportPieceBytes + 4 + 1<<20, state: true})
		l.marked = 2
	case "unterminated-pem-block":
		l.elements = append(l.elements,
			exportUnterminatedBlock(),
			exportStateElement{parts: append(exportPieceAlignedPEM(), auditFixturePart{exportPEMHeader, 1}, auditFixturePart{"A ", 1 << 19}), start: exportPieceBytes, end: exportPieceBytes + int64(len(exportPEMHeader)) + 1<<20, state: true})
		l.marked = 2
	default:
		panic("unknown matrix state " + state)
	}
	l.finish(name, header)
	return l
}

// exportConfirmedBlockLayout places an unterminated PEM block's own redaction mark across the start
// of fill exportMarkedFill. Fill 2, the fill before it, scans the block in one findKnown call,
// which caches match bounds covering it, and starts the mark; the header FETCH of fill
// exportMarkedFill then runs with those bounds still cached, since writeScalar clears them only
// when the mark is complete.
func exportConfirmedBlockLayout(name string, header int64) exportErrorLayout {
	l := exportErrorLayout{marked: 1, ownMark: true, prefixed: -1}
	l.elements = []exportStateElement{exportSafeFiller(), exportUnterminatedBlock()}
	l.finish(name, header)
	return l
}

// exportPrefixedLayout puts exportPrefixBytes of plain text before candidate, a match from its
// string's start that ends in the string's last piece, in one string: an unterminated PEM block,
// which runs to the string's end, or a trailing AWS-shaped token. The string's first writeScalar
// runs findKnown from offset 0 in one call: the scan reads the prefix and the match through its
// end, into the string's last piece, and caches bounds covering the match. The output reader then
// reads the prefix, first from the lookahead and then through a backward reposition to piece 0,
// and the prefix is long enough that a later fill, exportMarkedFill, begins inside its output;
// matches stay ready throughout, since writeScalar clears them only after the match's mark.
func exportPrefixedLayout(name string, candidate exportStateElement) exportErrorLayout {
	prefix := int64(exportPrefixBytes)
	candidate.parts = append([]auditFixturePart{{"q", int(prefix)}}, candidate.parts...)
	candidate.start, candidate.end = prefix, prefix+candidate.end
	l := exportErrorLayout{marked: -1, prefixed: 1}
	l.elements = []exportStateElement{exportSafeFiller(), candidate}
	l.finish(name, 0)
	return l
}

// finish measures the layout, sizes the filler for its marked element and builds the fixture.
func (l *exportErrorLayout) finish(name string, header int64) {
	l.measure()
	if l.marked >= 0 {
		// The marked element's first mark must start between ten bytes and one byte before the
		// boundary. The caller reads the row's audit_id and xact_id in the publishing
		// transaction, so only the timestamp's length varies, by 0 to 7 bytes earlier. Starting
		// the nominal mark two bytes before the boundary keeps every legal timestamp at 2 to 9
		// bytes before it, with one byte to spare on each side.
		l.boundary = exportMarkedBoundary
		pad := l.boundary - 2 - l.contentStart(header, l.marked)
		if pad < 0 {
			panic("the matrix filler is longer than its engineered boundary")
		}
		l.elements[0].parts = append(l.elements[0].parts, auditFixturePart{"f", int(pad)})
		l.outputs[0] += pad
	}
	values := make([]auditFixtureValue, len(l.elements))
	for i, e := range l.elements {
		values[i] = fixtureString(e.parts...)
	}
	l.fixture = auditFixture{Name: name, Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("note", fixtureArray(1, values...)))}
}

// exportMarkPrefixStored reports whether a confirmed fragment that ends at a fill boundary ends
// with a string's opening quote and then the first emitted bytes of the redaction mark, 1 to 9 of
// its 10 bytes: stored evidence that the match was confirmed and its mark started before the next
// fill, whose continuation then still holds the match bounds.
func exportMarkPrefixStored(part []byte, emitted int64) bool {
	n := int64(len(part))
	return n == audit.ProjectionFragmentBytes && emitted >= 1 && emitted < int64(len("[redacted]")) &&
		part[n-emitted-1] == '"' && string(part[n-emitted:]) == "[redacted]"[:emitted]
}

// measure records each element's output bytes: its whole-string redaction as encoding/json
// writes it, which is what the reference writer emits.
func (l *exportErrorLayout) measure() {
	l.outputs = make([]int64, len(l.elements))
	for i, e := range l.elements {
		encoded, err := json.Marshal((audit.Redactor{}).Text(fixtureParts(e.parts)).String())
		if err != nil {
			panic(err)
		}
		l.outputs[i] = int64(len(encoded))
	}
}

// contentStart is the output offset of element i's first content byte, after its opening quote.
func (l exportErrorLayout) contentStart(header int64, i int) int64 {
	at := header + int64(len(`{"note":[`))
	for m := range i {
		at += l.outputs[m] + 1
	}
	return at + 1
}

// exportHeaderBytes is the reference's output before the detail value of a row published as p.
func exportHeaderBytes(p auditPublished) int64 {
	w := &auditCountWriter{Writer: io.Discard}
	if err := (auditFixture{Detail: fixtureNull()}).writeReference(w, p); err != nil {
		panic(err)
	}
	return w.N - int64(len("null")+len(`,"facts":null}`))
}

// exportHeaderPlan is the fill whose first source read the layout places on candidate rows for
// the row actually published as p, with its safe evidence. ok also requires the layout's
// arithmetic to reproduce the independent reference's length.
func (l exportErrorLayout) exportHeaderPlan(p auditPublished) (int, map[string]any, bool) {
	return l.exportHeaderPlanFor(p, l.fixture.reference(p).Bytes)
}

// exportHeaderPlanFor is exportHeaderPlan for a caller that already holds the independent
// reference of the row published as p, reference bytes long.
func (l exportErrorLayout) exportHeaderPlanFor(p auditPublished, reference int64) (int, map[string]any, bool) {
	header := exportHeaderBytes(p)
	total := header + int64(len(`{"note":[`)+len(`]}`)+len(`,"facts":null}`)) + int64(len(l.outputs)-1)
	for _, n := range l.outputs {
		total += n
	}
	evidence := map[string]any{"header_bytes": header, "layout_bytes": total, "reference_bytes": reference}
	if total != reference {
		return 0, evidence, false
	}
	if l.prefixed >= 0 {
		// The first fill that begins strictly after the prefixed string's content start, on a
		// piece wholly inside its verbatim plain prefix: the scan ran in an earlier fill.
		prefix := l.elements[l.prefixed].start
		for j := 3; exportFillStart(j) < total; j++ {
			offset := exportFillStart(j) - l.contentStart(header, l.prefixed)
			if piece := offset / exportPieceBytes; offset > 0 && (piece+1)*exportPieceBytes <= prefix {
				evidence["element"], evidence["prefix_offset"], evidence["prefix_piece"] = l.prefixed, offset, piece
				return j, evidence, true
			}
		}
		return 0, evidence, false
	}
	if l.marked >= 0 {
		mark := l.contentStart(header, l.marked)
		evidence["mark_offset"], evidence["boundary"], evidence["own_candidate_mark"] = mark, l.boundary, l.ownMark
		// finish put the boundary at exportFillStart(exportMarkedFill).
		fill := exportMarkedFill
		// A prefix mark may end exactly at the boundary: the next fill then starts with the
		// candidate's scan. The candidate's own mark must still be unfinished there, so that the
		// next fill starts with its bounds cached.
		low := l.boundary - int64(len("[redacted]"))
		if l.ownMark {
			low++
		}
		return fill, evidence, mark >= low && mark <= l.boundary-1
	}
	for j := 3; exportFillStart(j) < total; j++ {
		for i, e := range l.elements {
			first, last, ok := e.pieces()
			if !ok {
				continue
			}
			offset := exportFillStart(j) - l.contentStart(header, i)
			if piece := offset / exportPieceBytes; offset >= 0 && piece >= first && piece <= last {
				evidence["element"], evidence["scalar_offset"], evidence["piece"] = i, offset, piece
				return j, evidence, true
			}
		}
	}
	return 0, evidence, false
}

func exportCutFixture(name string) auditFixture {
	return auditFixture{Name: name, Kind: "audit.resource.fixture", Detail: fixtureObject(
		fixtureMember("n", fixtureNumber("900719925474099312345678901234567890")),
		fixtureMember("b", fixtureBool(true)), fixtureMember("z", fixtureNull()),
		fixtureMember("note", fixtureArray(1,
			fixtureString(auditFixturePart{Text: "界\\\"\n<&", Count: 500000}),
			fixtureString(auditFixturePart{Text: "-----BEGIN ", Count: 1}, auditFixturePart{Text: "A ", Count: 4194304}, auditFixturePart{Text: "x", Count: 1}),
			fixtureString(auditFixturePart{Text: "q", Count: (4 << 20) - 9}, auditFixturePart{Text: exportAWSShape, Count: 1}, auditFixturePart{Text: " tail界\\\"", Count: 1}),
			fixtureText(exportPEMHeader+"synthetic unterminated fixture"))),
	)}
}
func exportSeedEnv() string { return os.Getenv("AUDIT_SEED") }
