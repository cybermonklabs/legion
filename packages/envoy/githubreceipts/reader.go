// Package githubreceipts reads the native-cost receipts that githubrate's ReceiptStream writes,
// against a prospectively registered manifest and an independent membership census; the contract
// is githubrate's native-cost.md. It is a package of its own so that the programs that write
// receipts, the Go legion among them, do not link the log reader it reads them through.
package githubreceipts

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/githubrate"
)

const (
	ManifestSchema   = "github-native-cost-manifest/v1"
	MembershipSchema = "github-native-cost-membership/v1"
)

// NativeManifest fixes the prospective question, not a sampled installation limit.
// Paths are relative to the manifest; membership is separate, independent evidence.
type NativeManifest struct {
	Schema        string         `json:"schema"`
	Registration  string         `json:"registration"`
	ApprovedAt    time.Time      `json:"approved_at"`
	Start         time.Time      `json:"start"`
	End           time.Time      `json:"end"`
	Revision      string         `json:"revision"`
	App           string         `json:"app"`
	Caller        string         `json:"caller"`
	Repositories  []string       `json:"repositories"`
	Installations []string       `json:"installations"`
	Population    string         `json:"population"`
	Membership    string         `json:"membership"`
	Receipts      []string       `json:"receipts"`
	Budgets       []NativeBudget `json:"budgets"`
}

type NativeBudget struct {
	Installation string `json:"installation"`
	API          string `json:"api"`
	Unit         string `json:"unit"`
	Limit        *int64 `json:"limit"`
}

// NativeMembership is an operator-supplied census of ALL eligible processes,
// including zero-request processes and processes that joined or left. The reader
// checks this assertion against receipts; it cannot authenticate its completeness.
type NativeMembership struct {
	Schema       string              `json:"schema"`
	Evidence     string              `json:"evidence"`
	Population   string              `json:"population"`
	Start        time.Time           `json:"start"`
	End          time.Time           `json:"end"`
	Participants []NativeParticipant `json:"participants"`
}

// NativeParticipant names one process and its membership interval.
type NativeParticipant struct {
	githubrate.ProcessIdentity
	Joined time.Time  `json:"joined"`
	Left   *time.Time `json:"left"`
}

// UnmarshalJSON requires left to be present; explicit null means no departure.
func (p *NativeParticipant) UnmarshalJSON(body []byte) error {
	type plain NativeParticipant
	var wire struct {
		plain
		Left json.RawMessage `json:"left"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	if len(wire.Left) == 0 {
		return fmt.Errorf("membership participant lacks required left")
	}
	if err := json.Unmarshal(wire.Left, &wire.plain.Left); err != nil {
		return err
	}
	*p = NativeParticipant(wire.plain)
	return nil
}

// NativeAmount bounds a native-unit total; a nil upper bound is unknown.
type NativeAmount struct {
	Lower int64  `json:"lower"`
	Upper *int64 `json:"upper"`
}

// NativeTotal reports attempts and native amounts for one caller and API.
type NativeTotal struct {
	Installation string `json:"installation"`
	Credential   string `json:"credential"`
	Caller       string `json:"caller"`
	API          string `json:"api"`
	Unit         string `json:"unit"`
	Status       string `json:"status"`
	Attempts     int64  `json:"http_attempts"`
	Answered     int64  `json:"answered"`
	Unanswered   int64  `json:"unanswered"`
	Unpriced     int64  `json:"unpriced"`
	Unfinished   int64  `json:"unfinished"`
	NativeAmount
}

// NativeBudgetResult compares a native amount with its registered budget.
type NativeBudgetResult struct {
	NativeBudget
	NativeAmount
	Verdict string `json:"verdict"`
}

// NativeCostResult reports evidence completeness, totals and the budget verdict.
type NativeCostResult struct {
	Schema   string               `json:"schema"`
	Verdict  string               `json:"verdict"`
	Complete bool                 `json:"complete"`
	Start    time.Time            `json:"start"`
	End      time.Time            `json:"end"`
	App      string               `json:"app"`
	Caller   string               `json:"caller"`
	Totals   []NativeTotal        `json:"totals"`
	Budgets  []NativeBudgetResult `json:"budgets"`
	Problems []string             `json:"problems"`
}

// ExitCode returns 0 for PASS, 3 for FAIL and 4 for UNKNOWN.
func (r NativeCostResult) ExitCode() int {
	switch r.Verdict {
	case "PASS":
		return 0
	case "FAIL":
		return 3
	default:
		return 4
	}
}

type nativeKey struct{ installation, credential, caller, api string }
type budgetKey struct{ installation, api string }
type receiptAttempt struct {
	start      githubrate.Receipt
	answeredAt time.Time
}
type receiptProcess struct {
	identity githubrate.ProcessIdentity
	sequence uint64
	last     time.Time
	opened   time.Time
	coverage time.Time
	closed   bool
	open     map[uint64]*receiptAttempt
}
type costReader struct {
	manifest  NativeManifest
	result    NativeCostResult
	processes map[string]*receiptProcess
	totals    map[nativeKey]*NativeTotal
}

func newCostReader() *costReader {
	return &costReader{result: NativeCostResult{Schema: "github-native-cost-result/v1", Verdict: "UNKNOWN",
		Totals: []NativeTotal{}, Budgets: []NativeBudgetResult{}, Problems: []string{}},
		processes: map[string]*receiptProcess{}, totals: map[nativeKey]*NativeTotal{}}
}

func (r *costReader) problem(format string, args ...any) {
	r.result.Problems = append(r.result.Problems, fmt.Sprintf(format, args...))
}

// ReadNativeCost is the only native accumulator and verdict implementation.
// It streams receipt files in per-process sequence order, holding only open
// attempts, participant state and caller/installation totals. Every stream must
// begin at open/sequence 1, even when the approved interval starts much later.
func ReadNativeCost(path string) NativeCostResult {
	r := newCostReader()
	if err := readNativeJSON(path, &r.manifest); err != nil {
		r.problem("manifest: %v", err)
		return r.result
	}
	m := r.manifest
	r.result.Start, r.result.End, r.result.App, r.result.Caller = m.Start, m.End, m.App, m.Caller
	budgets := r.validateManifest()
	resolve := func(name string) string {
		if filepath.IsAbs(name) {
			return name
		}
		return filepath.Join(filepath.Dir(path), name)
	}
	var membership NativeMembership
	if err := readNativeJSON(resolve(m.Membership), &membership); err != nil {
		r.problem("membership: %v", err)
	}
	seenFiles := map[string]bool{}
	for _, name := range m.Receipts {
		file := resolve(name)
		if seenFiles[file] {
			r.problem("receipt file listed twice: %s", name)
			continue
		}
		seenFiles[file] = true
		f, err := os.Open(file)
		if err != nil {
			r.problem("receipt file %s: %v", name, err)
			continue
		}
		r.readReceipts(f, name)
		_ = f.Close()
	}
	r.checkMembership(membership)
	for _, process := range r.processes {
		for _, attempt := range process.open {
			if attempt.start.At.Before(m.End) {
				r.problem("process %s has unmatched attempt %d", process.identity.Instance, attempt.start.Attempt)
			}
			r.addAttempt(attempt, nil, "unfinished")
		}
	}
	for key, total := range r.totals {
		if key.caller == m.Caller && key.credential == "installation" {
			if _, ok := budgets[budgetKey{key.installation, key.api}]; !ok {
				r.problem("missing applicable budget for installation %s API %s", key.installation, key.api)
			}
		}
		total.Status = "PRICED"
		if total.Upper == nil {
			total.Status = "UNKNOWN"
		}
		r.result.Totals = append(r.result.Totals, *total)
	}
	slices.SortFunc(r.result.Totals, func(a, b NativeTotal) int {
		return cmp.Or(cmp.Compare(a.Installation, b.Installation), cmp.Compare(a.Credential, b.Credential),
			cmp.Compare(a.Caller, b.Caller), cmp.Compare(a.API, b.API))
	})
	slices.Sort(r.result.Problems)
	r.result.Complete = len(r.result.Problems) == 0
	allWithin, exceeded := true, false
	for _, budget := range m.Budgets {
		zero := int64(0)
		amount := NativeAmount{Upper: &zero}
		if total := r.totals[nativeKey{budget.Installation, "installation", m.Caller, budget.API}]; total != nil {
			amount = total.NativeAmount
		}
		if !r.result.Complete {
			amount.Upper = nil
		}
		verdict := "UNKNOWN"
		if r.result.Complete && budget.Limit != nil && amount.Upper != nil {
			switch {
			case amount.Lower > *budget.Limit:
				verdict, exceeded = "FAIL", true
			case *amount.Upper <= *budget.Limit:
				verdict = "PASS"
			}
		}
		allWithin = allWithin && verdict == "PASS"
		r.result.Budgets = append(r.result.Budgets, NativeBudgetResult{budget, amount, verdict})
	}
	if r.result.Complete {
		if exceeded {
			r.result.Verdict = "FAIL"
		} else if allWithin {
			r.result.Verdict = "PASS"
		}
	}
	return r.result
}

func readNativeJSON(path string, dest any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected one JSON object")
	}
	return nil
}

func nativeUnit(api string) string {
	if api == "graphql" {
		return githubrate.GraphQLPoints
	}
	return githubrate.RESTRequests
}

func (r *costReader) validateManifest() map[budgetKey]NativeBudget {
	m := r.manifest
	if m.Schema != ManifestSchema || m.Start.IsZero() || !m.End.After(m.Start) || m.Revision == "" ||
		m.Registration == "" || m.ApprovedAt.IsZero() || !m.ApprovedAt.Before(m.Start) || m.App == "" ||
		m.Caller == "" || len(m.Repositories) == 0 || len(m.Installations) == 0 || m.Population == "" ||
		m.Membership == "" || len(m.Receipts) == 0 {
		r.problem("manifest lacks a valid schema, prospective registration, fixed interval, revision, App, caller, repositories, installations, population or evidence paths")
	}
	repositories := map[string]bool{}
	for _, repository := range m.Repositories {
		if repository == "" || repositories[repository] {
			r.problem("empty or duplicate registered repository")
		}
		repositories[repository] = true
	}
	installations := map[string]bool{}
	for _, id := range m.Installations {
		if id == "" || installations[id] {
			r.problem("empty or duplicate sending installation")
		}
		installations[id] = true
	}
	budgets := map[budgetKey]NativeBudget{}
	for _, b := range m.Budgets {
		key := budgetKey{b.Installation, b.API}
		if _, exists := budgets[key]; exists || !installations[b.Installation] ||
			(b.API != "rest" && b.API != "graphql") || b.Unit != nativeUnit(b.API) || b.Limit == nil || *b.Limit < 0 {
			r.problem("invalid, duplicate or unit-mismatched native budget")
		}
		budgets[key] = b
	}
	for id := range installations {
		for _, api := range []string{"rest", "graphql"} {
			if _, ok := budgets[budgetKey{id, api}]; !ok {
				r.problem("missing applicable budget for installation %s API %s", id, api)
			}
		}
	}
	return budgets
}

func (r *costReader) readReceipts(input io.Reader, name string) {
	const marker = "github-native-cost-receipt/"
	const lineLimit = 64 << 10
	reader := bufio.NewReaderSize(input, lineLimit)
	line := 0
	for {
		body, err := reader.ReadSlice('\n')
		if len(body) == 0 && err == io.EOF {
			return
		}
		line++
		hasMarker := bytes.Contains(body, []byte(marker))
		oversized := err == bufio.ErrBufferFull
		for err == bufio.ErrBufferFull {
			// Keep only a marker-sized boundary while draining this line.
			// ReadSlice reuses its buffer, so save the suffix before reading.
			var boundary [2 * (len(marker) - 1)]byte
			n := 0
			if !hasMarker {
				n = copy(boundary[:], body[len(body)-(len(marker)-1):])
			}
			body, err = reader.ReadSlice('\n')
			if !hasMarker {
				n += copy(boundary[n:], body[:min(len(body), len(marker)-1)])
				hasMarker = bytes.Contains(body, []byte(marker)) || bytes.Contains(boundary[:n], []byte(marker))
			}
		}
		if err != nil && err != io.EOF {
			r.problem("receipt file %s cannot be read completely: %v", name, err)
			return
		}
		// Production stderr includes ordinary JSON/text logs and old readings.
		if !hasMarker {
			continue
		}
		if oversized {
			r.problem("%s:%d receipt line must be shorter than %d bytes before its newline", name, line, lineLimit)
			continue
		}
		body = bytes.TrimSpace(body)
		message, attrs, logErr := dispatchlog.JSONRecord(string(body))
		// A bare receipt, written with no log envelope, is read too: JSONRecord refuses it as a log
		// line but returns its members, which receiptFields takes only where each is one of
		// githubrate.Receipt's, so a refused envelope's time, level or message still makes the line
		// malformed.
		if attrs == nil || logErr == nil && message != githubrate.ReceiptMsg {
			r.problem("%s:%d malformed receipt", name, line)
			continue
		}
		receipt, err := receiptFields(attrs)
		if err != nil {
			r.problem("%s:%d malformed receipt: %v", name, line, err)
			continue
		}
		r.receive(receipt)
	}
}

// receiptMembers is each member name of a receipt, from githubrate.Receipt's json tags, with its
// field's index, so a field added to githubrate.Receipt is read without another change here.
var receiptMembers = func() map[string][]int {
	members := map[string][]int{}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[githubrate.Receipt]()) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.Anonymous && name != "" && name != "-" {
			members[name] = field.Index
		}
	}
	return members
}()

func receiptFields(fields map[string]jsontext.Value) (githubrate.Receipt, error) {
	var receipt githubrate.Receipt
	into := reflect.ValueOf(&receipt).Elem()
	for key, value := range fields {
		index, known := receiptMembers[key]
		if !known {
			return githubrate.Receipt{}, fmt.Errorf("unknown field %q", key)
		}
		if err := json.Unmarshal(value, into.FieldByIndex(index).Addr().Interface()); err != nil {
			return githubrate.Receipt{}, fmt.Errorf("field %s: %w", key, err)
		}
	}
	return receipt, nil
}

func (r *costReader) receive(event githubrate.Receipt) {
	if event.Schema != githubrate.ReceiptSchema || event.Instance == "" || event.Program == "" || event.Process == "" || event.At.IsZero() {
		r.problem("malformed receipt identity/schema/time")
		return
	}
	p := r.processes[event.Instance]
	if p == nil {
		p = &receiptProcess{identity: event.ProcessIdentity, open: map[uint64]*receiptAttempt{}}
		r.processes[event.Instance] = p
	}
	if event.ProcessIdentity != p.identity || event.Sequence != p.sequence+1 || p.closed {
		r.problem("process %s has conflicting identity, sequence or records after close", event.Instance)
	}
	p.sequence = event.Sequence
	if event.At.After(p.last) {
		p.last = event.At
	}
	if !p.opened.IsZero() && event.At.Before(p.opened) {
		r.problem("process %s has a receipt before its opening time", event.Instance)
	}
	if p.opened.IsZero() && (event.Kind != "open" || event.Sequence != 1) {
		r.problem("process %s lacks its opening receipt", event.Instance)
	}
	attempt := p.open[event.Attempt]
	switch event.Kind {
	case "open":
		if !p.opened.IsZero() || event.Sequence != 1 || event.Open == nil || *event.Open != 0 {
			r.problem("process %s has an invalid opening receipt", event.Instance)
		}
		p.opened = event.At
	case "checkpoint", "close":
		if event.Open == nil || *event.Open != int64(len(p.open)) {
			r.problem("process %s has a conflicting open-attempt checkpoint", event.Instance)
		}
		p.coverage = event.At
		p.closed = event.Kind == "close"
	case "attempt":
		if event.Attempt != event.Sequence || attempt != nil || event.Caller == "" ||
			(event.API != "rest" && event.API != "graphql") ||
			!slices.Contains([]string{"installation", "app", "user", "unknown", "none"}, event.Credential) ||
			(event.Credential == "installation") != (event.Installation != "") {
			r.problem("process %s has a malformed attempt", event.Instance)
			return
		}
		p.open[event.Attempt] = &receiptAttempt{start: event}
	case "answer":
		if attempt == nil || !attempt.answeredAt.IsZero() || event.Status < 100 || event.Status > 599 || event.At.Before(attempt.start.At) {
			r.problem("process %s has an unmatched answer", event.Instance)
			return
		}
		attempt.answeredAt = event.At
		if attempt.start.API == "rest" {
			if event.Amount == nil || *event.Amount != 1 {
				r.problem("process %s has an invalid REST request unit", event.Instance)
			}
			r.addAttempt(attempt, event.Amount, "answered")
			delete(p.open, event.Attempt)
		} else if event.Amount != nil {
			r.problem("process %s mixes GraphQL points and HTTP answers", event.Instance)
		}
	case "price":
		if attempt == nil || attempt.answeredAt.IsZero() || attempt.start.API != "graphql" ||
			event.At.Before(attempt.answeredAt) ||
			(event.Outcome != "priced" && event.Outcome != "unpriced" && event.Outcome != "timeout") ||
			(event.Outcome == "priced" && event.Amount == nil) || event.Amount != nil && *event.Amount < 0 ||
			(event.Outcome == "unpriced" && event.Amount != nil) {
			r.problem("process %s has an unmatched or malformed price", event.Instance)
			return
		}
		r.addAttempt(attempt, event.Amount, event.Outcome)
		delete(p.open, event.Attempt)
	case "unanswered":
		if attempt == nil || !attempt.answeredAt.IsZero() || event.Amount != nil || event.At.Before(attempt.start.At) ||
			(event.Outcome != "timeout" && event.Outcome != "canceled" && event.Outcome != "transport") {
			r.problem("process %s has an unmatched unanswered attempt", event.Instance)
			return
		}
		r.addAttempt(attempt, nil, "unanswered")
		delete(p.open, event.Attempt)
	default:
		r.problem("process %s has an unknown receipt kind", event.Instance)
	}
}

func (r *costReader) addAttempt(a *receiptAttempt, amount *int64, outcome string) {
	m, start := &r.manifest, &a.start
	if !start.At.Before(m.End) || !a.answeredAt.IsZero() && a.answeredAt.Before(m.Start) && outcome != "timeout" {
		return
	}
	key := nativeKey{start.Installation, start.Credential, start.Caller, start.API}
	total := r.totals[key]
	if total == nil {
		zero := int64(0)
		total = &NativeTotal{Installation: start.Installation, Credential: start.Credential, Caller: start.Caller,
			API: start.API, Unit: nativeUnit(start.API), NativeAmount: NativeAmount{Upper: &zero}}
		r.totals[key] = total
	}
	total.Attempts++
	if !a.answeredAt.IsZero() {
		total.Answered++
	}
	switch outcome {
	case "unanswered":
		total.Unanswered++
	case "unfinished":
		total.Unfinished++
	case "unpriced", "timeout":
		total.Unpriced++
	}
	if start.Credential == "unknown" {
		r.problem("unknown installation on process %s attempt %d", start.Instance, start.Attempt)
		total.Upper = nil
	}
	if start.Caller == githubrate.Other && m.Caller != githubrate.Other &&
		slices.Contains(m.Installations, start.Installation) {
		r.problem("unknown caller on process %s attempt %d", start.Instance, start.Attempt)
		total.Upper = nil
	}
	if amount == nil {
		total.Upper = nil
		// Retain other callers separately; missing price on the judged caller
		// cannot become zero or a timeout-based upper bound.
		if start.Caller == m.Caller && chargesInstallation(start.Credential) {
			r.problem("%s %s attempt on process %s has no bounded native amount", outcome, start.API, start.Instance)
		}
		return
	}
	if *amount < 0 || total.Lower > math.MaxInt64-*amount || total.Upper != nil && *total.Upper > math.MaxInt64-*amount {
		r.problem("native amount overflow or negative amount")
		total.Upper = nil
		return
	}
	if total.Upper != nil {
		*total.Upper += *amount
	}
	if !start.At.Before(m.Start) && !a.answeredAt.IsZero() && a.answeredAt.Before(m.End) {
		total.Lower += *amount
	}
	if outcome == "timeout" {
		total.Upper = nil
		if start.Caller == m.Caller && chargesInstallation(start.Credential) {
			r.problem("GraphQL timeout penalty is unbounded on process %s attempt %d", start.Instance, start.Attempt)
		}
	}
}

// chargesInstallation says whether a call made with credential can spend an installation's
// budget: an installation token's, or a token no registration names. An App JWT, a person's user
// access token and a call with no token spend none.
func chargesInstallation(credential string) bool {
	return credential == "installation" || credential == "unknown"
}

// closeSkew is how long before a participant's closing boundary, the earlier of the interval's
// end and its leave, its stream's close can come and still cover it. After the close no attempt
// of a client on the counter goes to GitHub without a receipt, but for one daemon exception.
// Dispatch closes it when main returns (cmd/dispatch/main.go, deferred), without waiting for its
// GitHub loops, and its three installation-token clients (the API's, the CI reconcile's and the
// merge-group cancel App's) stay on the counter, so an attempt any of them makes after the close
// is refused (errReceiptStreamClosed). Its webhook redelivery sweep calls with the App's JWT
// alone, which GitHub charges to no installation, and is on no counter.
// The daemon closes it last in its workflow's stop
// (packages/daemon/internal/daemon/workflow_lifecycle.go), after it takes the counter off its REST
// transport. The exception: a daemon API handler that outlives the API drain's deadline (8 s of
// the 10 s stop budget, stopBudget in packages/daemon/internal/daemon/daemon.go) can reach GitHub
// through the default client after the stop, until the process exits, with no receipt. After
// the close the process exits within the 30 s a pod gets between SIGTERM and SIGKILL, so a leave
// the census measures at the exit follows the close by less than that, and one minute leaves
// room for the census's own clock. A close further before the boundary disagrees with the
// census, as a missed restart does, and stays UNKNOWN. The residual risk: a restart the census
// missed in the last minute before the boundary, with the replacement's receipts absent, still
// passes.
const closeSkew = time.Minute

func (r *costReader) checkMembership(m NativeMembership) {
	interval := r.manifest
	if m.Schema != MembershipSchema || m.Evidence == "" || m.Population != interval.Population ||
		m.Start.IsZero() || m.Start.After(interval.Start) || m.End.Before(interval.End) || len(m.Participants) == 0 {
		r.problem("independent membership lacks population, evidence or complete interval coverage")
	}
	listed := map[string]bool{}
	for _, participant := range m.Participants {
		id := participant.Instance
		if id == "" || listed[id] || participant.Program == "" || participant.Process == "" ||
			participant.Revision == "" || participant.Revision != interval.Revision || participant.Joined.IsZero() ||
			!participant.Joined.Before(interval.End) || participant.Left != nil && (!participant.Left.After(participant.Joined) || !participant.Left.After(interval.Start)) {
			r.problem("malformed, conflicting or out-of-interval membership participant %s", id)
		}
		listed[id] = true
		p := r.processes[id]
		if p == nil {
			r.problem("membership-listed process %s has no receipts", id)
			continue
		}
		if p.identity != participant.ProcessIdentity || p.opened.IsZero() || p.opened.Before(participant.Joined) {
			r.problem("process %s conflicts with membership identity/join", id)
		}
		// A join's open precedes all sending clients. An already-running
		// participant, however, needs opening coverage before the interval.
		if !participant.Joined.After(interval.Start) && p.opened.After(interval.Start) {
			r.problem("process %s has no opening coverage at interval start", id)
		}
		end := interval.End
		if participant.Left != nil && participant.Left.Before(end) {
			end = *participant.Left
		}
		covered := !p.coverage.Before(end) || p.closed && !p.coverage.Before(end.Add(-closeSkew))
		if !covered {
			r.problem("process %s has no closing coverage", id)
		}
		if participant.Left != nil && p.last.After(*participant.Left) {
			r.problem("process %s emits after its membership leave", id)
		}
	}
	for id, p := range r.processes {
		if !listed[id] && p.opened.Before(interval.End) && (!p.closed || !p.last.Before(interval.Start)) {
			r.problem("receipt process %s is absent from independent membership", id)
		}
	}
}
