//go:build multiprocess

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

type exportJudgedFixture struct {
	keys                      []string
	secrets                   string
	model, dispatch, metadata *proxyrulestest.Service
	mu                        sync.Mutex
	signedBodyBytes           int
}
type exportJudgedReference struct {
	Bytes  int64
	SHA256 [32]byte
	body   []byte
}

type exportJudgedObservation struct {
	Asked            bool    `json:"asked"`
	HasError         bool    `json:"has_error"`
	ErrorClass       string  `json:"error_class"`
	HasNotPending    bool    `json:"has_not_pending"`
	Verdict          string  `json:"verdict"`
	DetailBytes      int     `json:"detail_bytes"`
	SignedBodyBytes  int     `json:"signed_body_bytes"`
	Calls            int     `json:"calls"`
	UniqueKeys       int     `json:"unique_keys"`
	RawAnswerRunesOK bool    `json:"raw_answer_runes_ok"`
	FailedVerdicts   int     `json:"failed_verdicts"`
	ProjectionBytes  int64   `json:"projection_bytes"`
	RunSeconds       float64 `json:"run_seconds"`
	CommitObserved   bool    `json:"commit_observed"`
	Complete         bool    `json:"complete"`

	Checks []exportJudgedCheckObservation `json:"checks"`
}

type exportJudgedCheckObservation struct {
	Check        string `json:"check"`
	Passed       bool   `json:"passed"`
	Final        bool   `json:"final"`
	FailureClass string `json:"failure_class"`
}

// exportJudgedErrorClass keeps recognized failure classes, never the generic classifier's
// format words: a failed check's detail can contain caller text or request keys.
func exportJudgedErrorClass(text string) string {
	class := auditRoundErrorClass(text)
	if strings.HasPrefix(class, auditRoundErrorOther+":") {
		return auditRoundErrorOther
	}
	return class
}

func newExportJudgedFixture(t *testing.T) *exportJudgedFixture {
	t.Helper()
	f := &exportJudgedFixture{}
	type secret struct {
		Name  string            `json:"name"`
		Tags  map[string]string `json:"tags"`
		Value string            `json:"value"`
	}
	secrets := []secret{{Name: testSecretsPrefix + "audit-export-release", Tags: map[string]string{"owner": "shared", "tier": "agent"}, Value: "audit-export-synthetic-value"}}
	for i := range 2000 {
		name := fmt.Sprintf("AUDIT_J%04d", i)
		f.keys = append(f.keys, name)
		secrets = append(secrets, secret{Name: testSecretsPrefix + fmt.Sprintf("audit-j%04d", i), Tags: map[string]string{"owner": "audit-owner@example.com", "tier": "human", "judge": "900", "guidance": "return the deterministic audit fixture answer"}, Value: "synthetic-judge-value"})
	}
	body, err := json.Marshal(map[string]any{"secrets": secrets})
	if err != nil {
		t.Fatal(err)
	}
	f.secrets = exportWriteFixture(t, "export-2000-judge-keys.json", body)
	// The complete rejected final response is exactly 2,000 runes. A valid
	// grant/deny response would discard raw_answer and cannot prove this case.
	const head = `{"verdict":"outside","reason":"`
	const tail = `"}`
	answer := head + strings.Repeat("界", 2000-utf8.RuneCountInString(head+tail)) + tail
	model := proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{Text: answer}})
	f.model = startPlainService(t, model.Answer)
	f.dispatch = startPlainService(t, proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{}).Answer)
	f.metadata = startPlainService(t, proxyrulestest.NewMetadataStand(proxyrulestest.MetadataOptions{}).Answer)
	return f
}
func (f *exportJudgedFixture) configure(r *exportRig) {
	token := judgeTokenFile(r.t)
	if err := os.Chmod(token, 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.files = append(r.files, f.secrets, token)
	r.env = append(r.env, "BROKER_MEMORY_SECRETS_FILE="+f.secrets, "BROKER_JUDGE_MODEL_URL="+f.model.URL(), "BROKER_JUDGE_MODEL="+testJudgeModel, "BROKER_JUDGE_MODEL_AUDIENCE="+testJudgeAudience, "BROKER_JUDGE_DISPATCH_URL="+f.dispatch.URL(), "BROKER_JUDGE_DISPATCH_TOKEN_FILE="+token, "GCE_METADATA_HOST="+f.metadata.Addr())
	// Capture only the length of the actual signed POST, not a reconstructed
	// estimate. The original bytes continue unchanged to the serving broker.
	original := r.front.Config.Handler
	r.front.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/requests" {
			data, err := io.ReadAll(io.LimitReader(req.Body, (1<<20)+1))
			if err != nil {
				http.Error(w, "fixture request read", 400)
				return
			}
			f.mu.Lock()
			f.signedBodyBytes = len(data)
			f.mu.Unlock()
			req.Body = io.NopCloser(bytes.NewReader(data))
		}
		original.ServeHTTP(w, req)
	})
}
func (f *exportJudgedFixture) commit(t *testing.T, r *exportRig) (auditPublished, exportJudgedReference, time.Time, exportJudgedObservation) {
	t.Helper()
	session := r.cliSession()
	start := time.Now()
	args := append([]string{"request"}, f.keys...)
	args = append(args, "--reason", "audit large judged row fixture", "--json")
	code, out, _ := exportCLI(t, r.x.in.agentSecrets, r.front.URL, session.keyDir, args...)
	var answer struct {
		ID     string  `json:"request_id"`
		Record *string `json:"record_id"`
		State  string  `json:"state"`
	}
	if err := json.Unmarshal(out, &answer); err != nil || code != cliExitPending || answer.ID == "" {
		// The CLI's exit code and the answer's state word name why, and nothing of its text.
		r.x.e.record("", "judged-fixture-request", auditUnknown, map[string]any{"exit": cliExitPending, "state": "pending"}, map[string]any{"exit": code, "state": answer.State, "answer_parsed": err == nil, "request_id": answer.ID != ""})
		t.Fatal("the actual signed 2000-key request did not enter the pending judge path")
	}
	var g, xid, at, actor, detail, facts string
	var id int64
	var enrollment, request, grant *string
	visible := auditWait(90*time.Second, func() bool {
		err := r.db.QueryRow(r.ctx, `select source_generation::text,xact_id::text,id,at::text,coalesce(actor,''),detail::text,coalesce(facts::text,'null'),enrollment_id::text,request_id::text,grant_id::text from audit where kind='request.judged' and request_id=$1 order by id desc limit 1`, answer.ID).Scan(&g, &xid, &id, &at, &actor, &detail, &facts, &enrollment, &request, &grant)
		return err == nil
	})
	if !visible {
		r.x.e.record("", "judged-fixture-row", auditUnknown, "a committed request.judged row within 90 seconds", map[string]any{"seconds": time.Since(start).Seconds()})
		t.Fatal("the real judge produced no committed request.judged row within its existing run budget")
	}
	var timestamp time.Time
	if err := r.db.QueryRow(r.ctx, "select at from audit where id=$1", id).Scan(&timestamp); err != nil {
		t.Fatal(err)
	}
	generation, err := audit.ParseSourceGeneration(g)
	if err != nil {
		t.Fatal(err)
	}
	transaction, _ := strconv.ParseUint(xid, 10, 64)
	p := auditPublished{Identity: audit.ProjectionIdentity{SourceGeneration: generation, AuditID: id, At: timestamp}, Cursor: audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: transaction, AuditID: id}}
	var judged struct {
		Asked      bool                `json:"asked"`
		Checks     []audit.JudgedCheck `json:"checks"`
		Error      *string             `json:"error"`
		NotPending *string             `json:"not_pending"`
		Verdict    string              `json:"verdict"`
		Calls      []struct {
			Key     string `json:"key"`
			Verdict string `json:"verdict"`
			Raw     string `json:"raw_answer"`
			Error   string `json:"error"`
		} `json:"calls"`
	}
	if err := json.Unmarshal([]byte(detail), &judged); err != nil {
		t.Fatal("read the committed judged-call inventory")
	}
	seen := map[string]bool{}
	validRaw := true
	failed := 0
	for _, call := range judged.Calls {
		seen[call.Key] = true
		validRaw = validRaw && utf8.RuneCountInString(call.Raw) == 2000
		if call.Verdict == string(audit.CallFailed) && call.Error != "" {
			failed++
		}
	}
	allKeys := len(seen) == len(f.keys)
	for _, key := range f.keys {
		allKeys = allKeys && seen[key]
	}
	f.mu.Lock()
	bodyBytes := f.signedBodyBytes
	f.mu.Unlock()
	var projection bytes.Buffer
	fmt.Fprintf(&projection, `{"source_generation":%s,"audit_id":%d,"at":%s,"xact_id":%s,"kind":"request.judged","enrollment_id":%s,"request_id":%s,"grant_id":%s,"actor":%s,"detail":`, exportJSON(g), id, exportJSON(timestamp.UTC().Format(time.RFC3339Nano)), exportJSON(xid), exportNullableJSON(enrollment), exportNullableJSON(request), exportNullableJSON(grant), exportJSON(actor))
	if err := exportReferenceJSON(&projection, []byte(detail), "judged"); err != nil {
		t.Fatal(err)
	}
	projection.WriteString(`,"facts":`)
	if err := exportReferenceJSON(&projection, []byte(facts), "facts"); err != nil {
		t.Fatal(err)
	}
	projection.WriteByte('}')
	ref := exportJudgedReference{Bytes: int64(projection.Len()), body: projection.Bytes(), SHA256: sha256.Sum256(projection.Bytes())}
	// A COMMIT answer from the real request/judge transaction, not a fabricated
	// new-commit timestamp on the pre-existing 128-MiB fixture.
	var committed time.Time
	auditWait(time.Second, func() bool {
		for _, relay := range r.relays {
			for _, tx := range relay.Transactions() {
				if tx.Begin.Before(start) || tx.End.IsZero() {
					continue
				}
				appended, commit := false, false
				for _, s := range tx.Statements {
					sql := sourceSQL(s.SQL)
					appended = appended || strings.HasPrefix(sql, "insert into audit (")
					commit = commit || s.Tag == "COMMIT"
				}
				if appended && commit && tx.End.After(committed) {
					committed = tx.End
				}
			}
		}
		return !committed.IsZero()
	})
	observation := exportJudgedObservation{SignedBodyBytes: bodyBytes, Calls: len(judged.Calls), UniqueKeys: len(seen), RawAnswerRunesOK: validRaw, FailedVerdicts: failed, ProjectionBytes: ref.Bytes, RunSeconds: time.Since(start).Seconds(), CommitObserved: !committed.IsZero()}
	observation.Asked, observation.DetailBytes = judged.Asked, len(detail)
	observation.HasError, observation.HasNotPending = judged.Error != nil, judged.NotPending != nil
	if judged.Error != nil {
		observation.ErrorClass = exportJudgedErrorClass(*judged.Error)
	}
	observation.Checks = make([]exportJudgedCheckObservation, 0, len(judged.Checks))
	for _, check := range judged.Checks {
		name := "other"
		switch check.Check {
		case "judge-tag", "lifetime", "policy", "admin", "withheld", "project", "dispatch":
			name = check.Check
		}
		c := exportJudgedCheckObservation{Check: name, Passed: check.Passed, Final: check.Final}
		if !check.Passed {
			c.FailureClass = exportJudgedErrorClass(check.Detail)
		}
		observation.Checks = append(observation.Checks, c)
	}
	switch judged.Verdict {
	case "", requests.JudgedGranted, requests.JudgedRefused, requests.JudgedHandedOver, requests.JudgedNotPending, requests.AppliedUnknown:
		observation.Verdict = judged.Verdict
	default:
		observation.Verdict = "other"
	}
	observation.Complete = bodyBytes > 0 && bodyBytes <= 1<<20 && len(judged.Calls) == 2000 && allKeys && validRaw && failed == 2000 && ref.Bytes > 8<<20 && observation.RunSeconds <= 90 && observation.CommitObserved
	return p, ref, committed, observation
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
func exportReferenceJSON(w io.Writer, input []byte, policy string) error {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value func(string) error
	value = func(policy string) error {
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
	// exportMarkedBoundary is the output offset where caller fill 4 of an oversized row begins.
	exportMarkedBoundary = 3 * audit.ProjectionFragmentBytes
)

// exportNominalAt is the timestamp a layout assumes before the row exists: six fractional
// digits, the longest RFC3339Nano form of a PostgreSQL timestamptz, 27 bytes. Every legal `at`
// formats to 20 bytes (no fraction) or 22 to 27 bytes (one to six digits), so the actual
// timestamp moves later bytes between zero and seven bytes earlier.
var exportNominalAt = time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)

// exportFillStart is the output offset where caller fill j of an oversized row begins, for
// j >= 3: the stage fill and the short fill that completes the second fragment come first, and
// each later fill refills exactly one audit.ProjectionFragmentBytes fragment.
func exportFillStart(j int) int64 { return int64(j-1) * audit.ProjectionFragmentBytes }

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

// exportTrailingToken is an AWS-shaped token of 1 MiB that ends its string, with only " stop" after
// it: knownCredential matches AKIA[A-Z0-9]{16,} greedily (credentialTokens in
// internal/cipher/audit/redact.go), so findKnown's one FindReaderIndex scan reads through the
// token to the space in the string's last piece, which is the confirming scan exportPrefixTrace
// counts.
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
// and a 4-MiB fill begins inside it. An AWS-shaped token and an unterminated PEM block are matches
// whose bytes only the match reader reads; their marked element places a fill boundary inside
// its first mark, so that fill's first source read is the scan of the candidate at piece 1.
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

// exportConfirmedBlockLayout places an unterminated PEM block's own redaction mark across fill
// 4's boundary. Fill 3 scans the block in one findKnown call, which caches match bounds covering
// it, and starts the mark; fill 4's header FETCH then runs with those bounds still cached, since
// writeScalar clears them only when the mark is complete.
func exportConfirmedBlockLayout(name string, header int64) exportErrorLayout {
	l := exportErrorLayout{marked: 1, ownMark: true, prefixed: -1}
	l.elements = []exportStateElement{exportSafeFiller(), exportUnterminatedBlock()}
	l.finish(name, header)
	return l
}

// exportPrefixedLayout puts 8 MiB of plain text before candidate, a match from its string's start
// that ends in the string's last piece, in one string: an unterminated PEM block, which runs to the
// string's end, or a trailing AWS-shaped token. The string's first writeScalar runs findKnown from
// offset 0 in one call: the scan reads the prefix and the match through its end, into the string's
// last piece, and caches bounds covering the match. The output reader then reads the prefix, first
// from the lookahead and then through a backward reposition to piece 0, and the prefix is long
// enough that a later fill begins inside its output; matches stay ready throughout, since
// writeScalar clears them only after the match's mark.
func exportPrefixedLayout(name string, candidate exportStateElement) exportErrorLayout {
	prefix := int64(8 << 20)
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
		fill := int(l.boundary/audit.ProjectionFragmentBytes) + 1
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
