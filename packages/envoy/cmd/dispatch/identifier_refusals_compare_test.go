package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const wToBCompatibilityListV1Version = "w-to-b-compatibility-list-md@v1"

type identifierComparisonMode string

const (
	compareWToB identifierComparisonMode = "w-to-b"
	compareBToH identifierComparisonMode = "b-to-h"
	compareWToH identifierComparisonMode = "w-to-h"
)

type identifierTimeWindow struct {
	Start time.Time
	End   time.Time
}

func (w identifierTimeWindow) contains(t time.Time) bool {
	if w.Start.IsZero() && w.End.IsZero() {
		return true
	}
	return !t.Before(w.Start) && !t.After(w.End)
}

func (w identifierTimeWindow) containsHTTPDate(t time.Time) bool {
	if w.Start.IsZero() && w.End.IsZero() {
		return true
	}
	startSec := w.Start.UTC().Truncate(time.Second)
	endSec := w.End.UTC().Truncate(time.Second).Add(time.Second)
	return !t.UTC().Before(startSec) && !t.UTC().After(endSec)
}

// identifierIDBinder enforces a strict 1-to-1 correspondence between generated
// IDs created in left and right databases.
type identifierIDBinder struct {
	leftToRight map[string]string
	rightToLeft map[string]string
	leftSource  map[string]string
	rightSource map[string]string
}

func newIdentifierIDBinder() *identifierIDBinder {
	return &identifierIDBinder{
		leftToRight: map[string]string{},
		rightToLeft: map[string]string{},
		leftSource:  map[string]string{},
		rightSource: map[string]string{},
	}
}

// BindPair records a bijective generated-ID pair tied to its database source.
func (b *identifierIDBinder) BindPair(leftID, rightID, source string) error {
	if leftID == "" || rightID == "" {
		return fmt.Errorf("id binding for %s requires non-empty ids (left=%q right=%q)", source, leftID, rightID)
	}
	if prev, ok := b.leftToRight[leftID]; ok {
		if prev != rightID {
			return fmt.Errorf("non-bijective left id %q already bound to %q, cannot bind to %q (%s)", leftID, prev, rightID, source)
		}
		return nil
	}
	if prev, ok := b.rightToLeft[rightID]; ok && prev != leftID {
		return fmt.Errorf("non-bijective right id %q already bound to %q, cannot bind to %q (%s)", rightID, prev, leftID, source)
	}
	b.leftToRight[leftID] = rightID
	b.rightToLeft[rightID] = leftID
	b.leftSource[leftID] = source
	b.rightSource[rightID] = source
	return nil
}

func (b *identifierIDBinder) match(leftID, rightID string) (source string, ok bool) {
	if b == nil {
		return "", false
	}
	wantRight, exists := b.leftToRight[leftID]
	if !exists || wantRight != rightID {
		return "", false
	}
	return b.leftSource[leftID], true
}

type identifierTimestampBinding struct {
	SourceColumn    string
	LeftExpected    time.Time
	RightExpected   time.Time
	ImmutableReplay bool
	Preexisting     bool
}

type identifierBindingRecord struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

type identifierObservedAnswer struct {
	Method                 string
	Status                 int
	Header                 http.Header
	TransferEncoding       []string
	Body                   []byte
	Window                 identifierTimeWindow
	ServerTime             time.Time
	BuildCommit            string
	PairedGET              *identifierObservedAnswer
	HeadVolatileTimestamps []string
	Storage                map[string]string
	Effects                map[string]int64
}

type identifierEffectSnapshot struct {
	Tables          map[string]string                  `json:"tables"`
	Counts          map[string]int                     `json:"counts"`
	Probes          map[string]int64                   `json:"probes"`
	Rows            map[string]identifierSnapshotTable `json:"-"`
	StreamName      string                             `json:"-"`
	StreamSubjectAt func(uint64) (string, error)       `json:"-"`
	GitHubCalls     []identifierSnapshotGitHubCall     `json:"-"`
}

type identifierSnapshotTable struct {
	PrimaryKey []string
	Rows       map[string]map[string]json.RawMessage
}

type identifierSnapshotGitHubCall struct {
	Method string
	Path   string
	Status int
}

func identifierSnapshotProbeDiffs(before, after identifierEffectSnapshot, allowed map[string]bool) []string {
	var diffs []string
	for key, old := range before.Probes {
		next := after.Probes[key]
		if allowed[key] || old == next {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("probe %s changed: before=%d after=%d", key, old, next))
		switch key {
		case "nats_stream_head":
			for seq := old + 1; seq <= next; seq++ {
				subject := "<unavailable>"
				if after.StreamSubjectAt != nil {
					if found, err := after.StreamSubjectAt(uint64(seq)); err == nil {
						subject = strconv.Quote(found)
					}
				}
				diffs = append(diffs, fmt.Sprintf("probe nats_stream_head stream=%q seq=%d subject=%s", after.StreamName, seq, subject))
			}
		case "github_requests":
			if old >= 0 && next <= int64(len(after.GitHubCalls)) {
				for _, call := range after.GitHubCalls[old:next] {
					diffs = append(diffs, fmt.Sprintf("probe github_requests method=%q path=%q status=%d", call.Method, call.Path, call.Status))
				}
			}
		}
	}
	slices.Sort(diffs)
	return diffs
}

func identifierSnapshotTableDiffs(before, after identifierEffectSnapshot, allowed map[string]bool) []string {
	tables := map[string]bool{}
	for table := range before.Tables {
		tables[table] = true
	}
	for table := range after.Tables {
		tables[table] = true
	}
	var diffs []string
	for table := range tables {
		if allowed[table] {
			continue
		}
		beforeSHA, beforeExists := before.Tables[table]
		afterSHA, afterExists := after.Tables[table]
		if beforeExists == afterExists && beforeSHA == afterSHA && before.Counts[table] == after.Counts[table] {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("table %s changed (before count=%d sha=%s; after count=%d sha=%s)",
			table, before.Counts[table], beforeSHA, after.Counts[table], afterSHA))
		left, right := before.Rows[table], after.Rows[table]
		keys := left.PrimaryKey
		if len(keys) == 0 {
			keys = right.PrimaryKey
		}
		rowKeys := map[string]bool{}
		for key := range left.Rows {
			rowKeys[key] = true
		}
		for key := range right.Rows {
			rowKeys[key] = true
		}
		for key := range rowKeys {
			lRow, rRow := left.Rows[key], right.Rows[key]
			keyRow := lRow
			if keyRow == nil {
				keyRow = rRow
			}
			var pk []string
			for _, column := range keys {
				pk = append(pk, column+"="+identifierSnapshotValue(keyRow[column]))
			}
			if len(pk) == 0 {
				pk = append(pk, "no-primary-key row="+key)
			}
			columns := map[string]bool{}
			for column := range lRow {
				columns[column] = true
			}
			for column := range rRow {
				columns[column] = true
			}
			for column := range columns {
				lVal, rVal := lRow[column], rRow[column]
				if bytes.Equal(lVal, rVal) {
					continue
				}
				diffs = append(diffs, fmt.Sprintf("table %s pk={%s} column=%s before=%s after=%s",
					table, strings.Join(pk, ","), column, identifierSnapshotValue(lVal), identifierSnapshotValue(rVal)))
			}
		}
	}
	slices.Sort(diffs)
	return diffs
}

func identifierSnapshotRowKey(primaryKey []string, row map[string]json.RawMessage) (string, error) {
	if len(primaryKey) == 0 {
		encoded, err := json.Marshal(row)
		if err != nil {
			return "", err
		}
		return sha256HexString(string(encoded)), nil
	}
	key := make(map[string]json.RawMessage, len(primaryKey))
	for _, column := range primaryKey {
		raw, exists := row[column]
		if !exists {
			return "", fmt.Errorf("primary-key column %s missing from snapshot row", column)
		}
		key[column] = raw
	}
	encoded, err := json.Marshal(key)
	return string(encoded), err
}

func identifierSnapshotValue(raw json.RawMessage) string {
	if raw == nil {
		return "<absent>"
	}
	value, err := decodeStrictJSON(raw)
	if err == nil && len(raw) <= 128 {
		switch v := value.(type) {
		case nil, bool, json.Number:
			return string(raw)
		case string:
			if _, err := time.Parse(time.RFC3339Nano, v); err == nil {
				return strconv.Quote(v)
			}
		}
	}
	// Identifiers can contain either protected side token even after trimming; hash text as
	// well as large/structured values so diagnostic failures cannot disclose those tokens.
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("sha256=%x bytes=%d", sum, len(raw))
}

// identifierCompatibilityRule models an approved positive W-to-B contract (WB-1..WB-8).
type identifierCompatibilityRule struct {
	ID                     string
	Version                string
	ExpectWriteRecipients  *expectedWriteRecipients
	AllowVaryPrefer        bool
	AllowPreferenceApplied string
	AllowCanonicalEnvelope bool
	AllowProfileNull       bool
	AllowStatusChange      *struct{ LeftStatus, RightStatus int }
	AllowBodyTransform     func(left, right any, audit *[]identifierBindingRecord) (handled bool, err error)
}

type expectedWriteRecipients struct {
	Known    bool
	Items    []expectedRecipientItem
	EventIDs []int64
}

type expectedRecipientItem struct {
	Kind      string
	ID        string
	State     string
	SessionID *string
	Attempts  []expectedRecipientAttempt
}

type expectedRecipientAttempt struct {
	ItemID    string
	Target    string
	State     string
	Delivery  string
	SessionID *string
	Kept      bool
	Attempt   int64
}

// identifierR4Permission authorizes an exact Verification v5 R4 transformation at a JSON path.
type identifierR4Permission struct {
	RuleID string
	Path   string
	Check  func(left, right any) error
}

type identifierComparisonConfig struct {
	Mode              identifierComparisonMode
	IDBinder          *identifierIDBinder
	IDPaths           map[string]string
	TimestampPaths    map[string]identifierTimestampBinding
	ImmutablePaths    map[string]bool
	CompatRules       []identifierCompatibilityRule
	R4Permissions     []identifierR4Permission
	DeriveETag        func(left, right identifierObservedAnswer) (wantLeft, wantRight, source string)
	IgnoreStorageKeys map[string]bool
}

type identifierComparisonResult struct {
	Equal       bool                      `json:"equal"`
	Mode        identifierComparisonMode  `json:"mode"`
	CompatList  string                    `json:"compat_list,omitempty"`
	Bindings    []identifierBindingRecord `json:"bindings"`
	Differences []string                  `json:"differences"`
}

func compareIdentifierAnswers(left, right identifierObservedAnswer, cfg identifierComparisonConfig) identifierComparisonResult {
	res := identifierComparisonResult{
		Mode: cfg.Mode,
	}
	if cfg.Mode == compareWToB || cfg.Mode == compareWToH {
		res.CompatList = wToBCompatibilityListV1Version
	}

	// B-to-H must never accept W-to-B compatibility-list exclusions.
	if cfg.Mode == compareBToH && len(cfg.CompatRules) > 0 {
		res.Differences = append(res.Differences, "b-to-h comparison forbids w-to-b compatibility rules")
		return res
	}
	for _, rule := range cfg.CompatRules {
		if rule.Version != wToBCompatibilityListV1Version {
			res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s has unapproved version %q, want %q", rule.ID, rule.Version, wToBCompatibilityListV1Version))
		}
	}

	compareStatus(left, right, cfg, &res)
	pairedGETEqual := false
	if strings.EqualFold(left.Method, http.MethodHead) || strings.EqualFold(right.Method, http.MethodHead) {
		pairedGETEqual = verifyPairedGETs(left, right, cfg, &res)
	}
	bodyDifferences := len(res.Differences)
	compareBodies(left, right, cfg, &res)
	bodyEqual := len(res.Differences) == bodyDifferences
	compareHeaders(left, right, cfg, bodyEqual, pairedGETEqual, &res)
	compareStorageSnapshots(left.Storage, right.Storage, cfg, &res)
	compareEffectCounters(left.Effects, right.Effects, &res)

	res.Equal = len(res.Differences) == 0
	return res
}

func compareStatus(left, right identifierObservedAnswer, cfg identifierComparisonConfig, res *identifierComparisonResult) {
	if left.Status == right.Status {
		return
	}
	for _, rule := range cfg.CompatRules {
		if rule.AllowStatusChange != nil && rule.AllowStatusChange.LeftStatus == left.Status && rule.AllowStatusChange.RightStatus == right.Status {
			res.Bindings = append(res.Bindings, identifierBindingRecord{
				Path: "$.status", Kind: "compat", Source: rule.ID,
			})
			return
		}
	}
	res.Differences = append(res.Differences, fmt.Sprintf("status mismatch: left=%d right=%d", left.Status, right.Status))
}

func compareHeaders(left, right identifierObservedAnswer, cfg identifierComparisonConfig, bodyEqual, pairedGETEqual bool, res *identifierComparisonResult) {
	verifyContentLength("left", left, res)
	verifyContentLength("right", right, res)
	verifyHTTPDate("left", left, res)
	verifyHTTPDate("right", right, res)

	allKeys := map[string]struct{}{}
	for k := range left.Header {
		allKeys[http.CanonicalHeaderKey(k)] = struct{}{}
	}
	for k := range right.Header {
		allKeys[http.CanonicalHeaderKey(k)] = struct{}{}
	}
	keys := make([]string, 0, len(allKeys))
	for k := range allKeys {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	allowVaryPrefer := false
	allowPrefApplied := ""
	allowEnvelope := false
	for _, rule := range cfg.CompatRules {
		if rule.AllowVaryPrefer {
			allowVaryPrefer = true
		}
		if rule.AllowPreferenceApplied != "" {
			allowPrefApplied = rule.AllowPreferenceApplied
		}
		if rule.AllowCanonicalEnvelope {
			allowEnvelope = true
		}
	}

	if !slices.Equal(left.TransferEncoding, right.TransferEncoding) {
		res.Differences = append(res.Differences, fmt.Sprintf("Transfer-Encoding mismatch: left=%v right=%v", left.TransferEncoding, right.TransferEncoding))
	}
	for _, key := range keys {
		lVals, lPresent := headerValuesCanonical(left.Header, key)
		rVals, rPresent := headerValuesCanonical(right.Header, key)
		path := "header:" + key

		switch key {
		case "Date":
			if lPresent != rPresent {
				res.Differences = append(res.Differences, fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent))
				continue
			}
			if lPresent {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: path, Kind: "http-date", Source: "request-server-window",
				})
			}
			continue
		case "Content-Length":
			if lPresent != rPresent {
				res.Differences = append(res.Differences, fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent))
				continue
			}
			if lPresent {
				if !slices.Equal(lVals, rVals) {
					if strings.EqualFold(left.Method, http.MethodHead) || strings.EqualFold(right.Method, http.MethodHead) {
						if !pairedGETEqual || left.PairedGET == nil || right.PairedGET == nil {
							res.Differences = append(res.Differences, fmt.Sprintf("%s value mismatch on HEAD: left=%v right=%v", path, lVals, rVals))
							continue
						}
						res.Bindings = append(res.Bindings, identifierBindingRecord{
							Path: path, Kind: "derived-head-content-length", Source: "paired-get-comparison-and-exact-get-bytes",
						})
						continue
					}
					if !bodyEqual || len(left.Body) == len(right.Body) {
						res.Differences = append(res.Differences, fmt.Sprintf("%s value mismatch not derived from compared bodies: left=%v right=%v", path, lVals, rVals))
						continue
					}
					res.Bindings = append(res.Bindings, identifierBindingRecord{
						Path: path, Kind: "derived-content-length", Source: "compared-body-bindings-and-exact-wire-bytes",
					})
				}
			}
			continue
		case "Etag":
			if lPresent != rPresent {
				res.Differences = append(res.Differences, fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent))
				continue
			}
			if !lPresent {
				continue
			}
			if slices.Equal(lVals, rVals) && cfg.DeriveETag == nil {
				continue
			}
			wantLeft, wantRight, source := deriveExpectedETags(left, right, cfg, bodyEqual, pairedGETEqual)
			if wantLeft != "" && wantRight != "" && len(lVals) == 1 && len(rVals) == 1 && lVals[0] == wantLeft && rVals[0] == wantRight {
				if !slices.Equal(lVals, rVals) {
					res.Bindings = append(res.Bindings, identifierBindingRecord{
						Path: path, Kind: "derived-etag", Source: source,
					})
				}
				continue
			}
			res.Differences = append(res.Differences, fmt.Sprintf("%s value mismatch (wantLeft=%q wantRight=%q): left=%v right=%v", path, wantLeft, wantRight, lVals, rVals))
			continue
		case "Vary":
			if slices.Equal(lVals, rVals) && lPresent == rPresent {
				continue
			}
			if allowVaryPrefer && varyDiffersOnlyByPrefer(lVals, rVals) {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: path, Kind: "compat", Source: "WB-2/WB-3/WB-4:Vary-Prefer",
				})
				continue
			}
			res.Differences = append(res.Differences, fmt.Sprintf("%s mismatch: left=%v right=%v", path, lVals, rVals))
			continue
		case "Preference-Applied":
			if !lPresent && rPresent && allowPrefApplied != "" && len(rVals) == 1 && rVals[0] == allowPrefApplied {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: path, Kind: "compat", Source: "WB-3/WB-4:Preference-Applied",
				})
				continue
			}
		case "Content-Type":
			if !lPresent && rPresent && allowEnvelope && len(rVals) == 1 && rVals[0] == "application/json" {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: path, Kind: "compat", Source: "WB-3/WB-4:envelope-content-type",
				})
				continue
			}
		}

		if lPresent != rPresent {
			res.Differences = append(res.Differences, fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent))
			continue
		}
		if !slices.Equal(lVals, rVals) {
			if records, ok := compareIdentifierHeaderTokens(path, lVals, rVals, cfg.IDBinder); ok {
				res.Bindings = append(res.Bindings, records...)
			} else {
				res.Differences = append(res.Differences, fmt.Sprintf("%s value mismatch: left=%v right=%v", path, lVals, rVals))
			}
		}
	}
}

func compareIdentifierHeaderTokens(path string, left, right []string, binder *identifierIDBinder) ([]identifierBindingRecord, bool) {
	if binder == nil || len(left) != len(right) {
		return nil, false
	}
	var records []identifierBindingRecord
	isToken := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.'
	}
	for i, value := range left {
		var normalized strings.Builder
		for start := 0; start < len(value); {
			end := start + 1
			if !isToken(value[start]) {
				normalized.WriteByte(value[start])
				start = end
				continue
			}
			for end < len(value) && isToken(value[end]) {
				end++
			}
			token := value[start:end]
			replacement, bound := binder.leftToRight[token]
			if bound && binder.leftSource[token] != "" {
				normalized.WriteString(replacement)
				records = append(records, identifierBindingRecord{
					Path: fmt.Sprintf("%s[%d]", path, i), Kind: "id-bijection", Source: binder.leftSource[token],
				})
			} else {
				normalized.WriteString(token)
			}
			start = end
		}
		if normalized.String() != right[i] {
			return nil, false
		}
	}
	return records, len(records) > 0
}

// A HEAD has no representation bytes to compare. Its paired GET supplies those bytes; only
// declared, window-bound server timestamps may have different encoded widths within one side.
//
// Go's net/http (*chunkWriter).writeHeader (net/http/server.go) sets an automatic Content-Length
// only when w.handlerDone.Load() and bodyAllowedForStatus(w.status) (which (*response).bodyAllowed
// delegates to), i.e., when the full write fits inside response.w's 2048-byte
// bufferBeforeChunkingSize; larger responses flush first, omitting Content-Length on HEAD and
// switching GET to Transfer-Encoding: chunked.
func observedTransferEncoding(obs identifierObservedAnswer) string {
	if len(obs.TransferEncoding) > 0 {
		return strings.Join(obs.TransferEncoding, ",")
	}
	if vals, ok := headerValuesCanonical(obs.Header, "Transfer-Encoding"); ok && len(vals) > 0 {
		return strings.Join(vals, ",")
	}
	return "none"
}

func checkHEADContentLengthAgainstPairedGET(
	side string,
	headObs identifierObservedAnswer,
	getObs identifierObservedAnswer,
	cfg identifierComparisonConfig,
) (diffs []string, bindings []identifierBindingRecord) {
	headVals, headPresent := headerValuesCanonical(headObs.Header, "Content-Length")
	_, getPresent := headerValuesCanonical(getObs.Header, "Content-Length")
	if headPresent != getPresent {
		if !headPresent {
			diffs = append(diffs, fmt.Sprintf("%s HEAD absent Content-Length while paired GET carries Content-Length (body bytes=%d)", side, len(getObs.Body)))
		} else {
			diffs = append(diffs, fmt.Sprintf("%s HEAD carries Content-Length=%v while paired GET omits Content-Length (body bytes=%d transfer-encoding=%s)",
				side, headVals, len(getObs.Body), observedTransferEncoding(getObs)))
		}
		return diffs, bindings
	}
	if !headPresent {
		if len(headObs.HeadVolatileTimestamps) > 0 {
			if _, _, err := identifierHeadLengths(headObs, getObs, cfg); err != nil {
				diffs = append(diffs, fmt.Sprintf("%s HEAD length oracle: %v", side, err))
				return diffs, bindings
			}
		}
		bindings = append(bindings, identifierBindingRecord{
			Path:   "header:Content-Length",
			Kind:   "head-content-length-absent",
			Source: fmt.Sprintf("%s paired-get-bytes=%d transfer-encoding=%s", side, len(getObs.Body), observedTransferEncoding(getObs)),
		})
		return diffs, bindings
	}
	lengths, source, err := identifierHeadLengths(headObs, getObs, cfg)
	if err != nil {
		diffs = append(diffs, fmt.Sprintf("%s HEAD length oracle: %v", side, err))
		return diffs, bindings
	}
	if len(headVals) != 1 {
		diffs = append(diffs, fmt.Sprintf("%s HEAD Content-Length has %d values, want 1", side, len(headVals)))
		return diffs, bindings
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(headVals[0]))
	if err != nil || !slices.Contains(lengths, parsed) {
		diffs = append(diffs, fmt.Sprintf("%s HEAD Content-Length=%q outside allowed lengths=%v (%s)", side, headVals[0], lengths, source))
	} else if len(headObs.HeadVolatileTimestamps) > 0 {
		bindings = append(bindings, identifierBindingRecord{
			Path: "header:Content-Length", Kind: "derived-head-content-length", Source: side + " " + source,
		})
	}
	return diffs, bindings
}

func verifyPairedGETs(left, right identifierObservedAnswer, cfg identifierComparisonConfig, res *identifierComparisonResult) bool {
	if left.PairedGET == nil && right.PairedGET == nil {
		return false
	}
	if left.PairedGET == nil || right.PairedGET == nil {
		res.Differences = append(res.Differences, "paired GET must be present on both sides of a HEAD comparison")
		return false
	}
	before := len(res.Differences)
	checkSide := func(side string, headObs identifierObservedAnswer, getObs *identifierObservedAnswer) {
		if headObs.Status != getObs.Status {
			res.Differences = append(res.Differences, fmt.Sprintf("%s HEAD status=%d does not equal paired GET status=%d", side, headObs.Status, getObs.Status))
		}
		diffs, bindings := checkHEADContentLengthAgainstPairedGET(side, headObs, *getObs, cfg)
		res.Differences = append(res.Differences, diffs...)
		res.Bindings = append(res.Bindings, bindings...)
	}
	checkSide("left", left, left.PairedGET)
	checkSide("right", right, right.PairedGET)

	leftGET := *left.PairedGET
	rightGET := *right.PairedGET
	if leftGET.Method == "" {
		leftGET.Method = http.MethodGet
	}
	if rightGET.Method == "" {
		rightGET.Method = http.MethodGet
	}
	leftGET.PairedGET = nil
	rightGET.PairedGET = nil
	getCmp := compareIdentifierAnswers(leftGET, rightGET, cfg)
	if !getCmp.Equal {
		for _, d := range getCmp.Differences {
			res.Differences = append(res.Differences, "paired GET: "+d)
		}
		return false
	}
	for _, b := range getCmp.Bindings {
		b.Path = "paired-get:" + b.Path
		res.Bindings = append(res.Bindings, b)
	}
	return len(res.Differences) == before
}

func identifierHeadLengths(head, get identifierObservedAnswer, cfg identifierComparisonConfig) ([]int, string, error) {
	if len(head.HeadVolatileTimestamps) == 0 {
		return []int{len(get.Body)}, "exact-paired-get-bytes", nil
	}
	if head.Window.Start.IsZero() || head.Window.End.IsZero() || head.Window.End.Before(head.Window.Start) {
		return nil, "", fmt.Errorf("declared volatile timestamps require a bounded HEAD window")
	}
	if get.Window.Start.IsZero() || get.Window.End.IsZero() || get.Window.End.Before(get.Window.Start) {
		return nil, "", fmt.Errorf("declared volatile timestamps require a bounded paired GET window")
	}
	root, err := decodeStrictJSON(get.Body)
	if err != nil {
		return nil, "", fmt.Errorf("decode paired GET: %w", err)
	}
	lengths := []int{len(get.Body)}
	seen := map[string]bool{}
	for _, path := range head.HeadVolatileTimestamps {
		if seen[path] {
			return nil, "", fmt.Errorf("duplicate volatile timestamp path %s", path)
		}
		seen[path] = true
		binding, bound := cfg.TimestampPaths[path]
		if !bound || binding.Preexisting || binding.ImmutableReplay || cfg.ImmutablePaths[path] {
			return nil, "", fmt.Errorf("%s must have a request-window timestamp binding", path)
		}
		value, found := identifierJSONPathValue(root, path)
		raw, isString := value.(string)
		if !found || !isString {
			return nil, "", fmt.Errorf("%s must name a paired GET timestamp string", path)
		}
		stamp, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil || !get.Window.contains(stamp) {
			return nil, "", fmt.Errorf("%s timestamp is outside the paired GET window or invalid", path)
		}
		widths, err := identifierTimestampWidths(raw, stamp, head.Window)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", path, err)
		}
		next := map[int]bool{}
		for _, length := range lengths {
			for _, width := range widths {
				next[length-len(raw)+width] = true
			}
		}
		lengths = lengths[:0]
		for length := range next {
			lengths = append(lengths, length)
		}
		slices.Sort(lengths)
	}
	source := fmt.Sprintf("paths=%v window=[%s,%s]", head.HeadVolatileTimestamps,
		head.Window.Start.Format(time.RFC3339Nano), head.Window.End.Format(time.RFC3339Nano))
	return lengths, source, nil
}

func identifierJSONPathValue(value any, path string) (any, bool) {
	if !strings.HasPrefix(path, "$") {
		return nil, false
	}
	for rest := path[1:]; rest != ""; {
		switch rest[0] {
		case '.':
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			object, ok := value.(map[string]any)
			if !ok || end == 0 {
				return nil, false
			}
			value, ok = object[rest[:end]]
			if !ok {
				return nil, false
			}
			rest = rest[end:]
		case '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, false
			}
			index, err := strconv.Atoi(rest[1:end])
			array, ok := value.([]any)
			if err != nil || !ok || index < 0 || index >= len(array) {
				return nil, false
			}
			value = array[index]
			rest = rest[end+1:]
		default:
			return nil, false
		}
	}
	return value, true
}

func identifierTimestampWidths(raw string, stamp time.Time, window identifierTimeWindow) ([]int, error) {
	layout := time.RFC3339Nano
	location := time.UTC
	if !strings.HasSuffix(raw, "Z") {
		layout = "2006-01-02T15:04:05.999999999-07:00"
		_, offset := stamp.Zone()
		location = time.FixedZone("", offset)
	}
	if stamp.In(location).Format(layout) != raw {
		return nil, fmt.Errorf("timestamp must use canonical RFC3339Nano with its original zone form")
	}
	var widths []int
	// Precision k exists only at a multiple of its step that is not a multiple of the next coarser step.
	for precision, step := 0, time.Second; precision <= 9; precision, step = precision+1, step/10 {
		candidate := window.Start.Truncate(step)
		if candidate.Before(window.Start) {
			candidate = candidate.Add(step)
		}
		if precision > 0 && candidate.Nanosecond()%int(step*10) == 0 {
			candidate = candidate.Add(step)
		}
		if candidate.After(window.End) {
			continue
		}
		year := candidate.In(location).Year()
		if year < 0 || year > 9999 {
			return nil, fmt.Errorf("HEAD timestamp window is outside RFC3339 years")
		}
		width := len(candidate.In(location).Format(layout))
		if !slices.Contains(widths, width) {
			widths = append(widths, width)
		}
	}
	slices.Sort(widths)
	return widths, nil
}

// computeBodyETag matches internal/dispatch/api/conditional_reads.go:339-340 (taggingWriter.finish).
func computeBodyETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// computeListETag matches internal/dispatch/api/list_answers.go:264-268 (server.listETag):
// prefixBytes is the caller's exact pre-suffix hash input (e.g. commentListETag, issueCommentsV2ETag,
// artifactCommentsV2ETag, eventFeedETag, eventFeedV2ETag, referencesETag, or writePastListAnswer).
func computeListETag(prefixBytes []byte, trees bool, parserVersion int, buildCommit string) string {
	h := sha256.New()
	_, _ = h.Write(prefixBytes)
	_, _ = fmt.Fprintf(h, "trees=%t\nparser=%d\nbuild=%q\n", trees, parserVersion, buildCommit)
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

func deriveExpectedETags(left, right identifierObservedAnswer, cfg identifierComparisonConfig, bodyEqual, pairedGETEqual bool) (wantLeft, wantRight, source string) {
	isHead := strings.EqualFold(left.Method, http.MethodHead) && strings.EqualFold(right.Method, http.MethodHead)
	if cfg.DeriveETag != nil {
		if !bodyEqual || (isHead && (left.PairedGET != nil || right.PairedGET != nil) && !pairedGETEqual) {
			return "", "", ""
		}
		return cfg.DeriveETag(left, right)
	}
	if isHead {
		if pairedGETEqual && left.PairedGET != nil && right.PairedGET != nil &&
			len(left.PairedGET.Body) > 0 && len(right.PairedGET.Body) > 0 {
			return computeBodyETag(left.PairedGET.Body), computeBodyETag(right.PairedGET.Body), "paired-get-body-sha256"
		}
		return "", "", ""
	}
	if bodyEqual && !strings.EqualFold(left.Method, http.MethodHead) && !strings.EqualFold(right.Method, http.MethodHead) &&
		len(left.Body) > 0 && len(right.Body) > 0 {
		return computeBodyETag(left.Body), computeBodyETag(right.Body), "compared-body-sha256"
	}
	return "", "", ""
}

func headerValuesCanonical(h http.Header, canonical string) ([]string, bool) {
	if h == nil {
		return nil, false
	}
	for k, vals := range h {
		if http.CanonicalHeaderKey(k) == canonical {
			return vals, true
		}
	}
	return nil, false
}

func verifyContentLength(side string, obs identifierObservedAnswer, res *identifierComparisonResult) {
	vals, present := headerValuesCanonical(obs.Header, "Content-Length")
	if !present {
		return
	}
	if len(vals) != 1 {
		res.Differences = append(res.Differences, fmt.Sprintf("%s header:Content-Length has %d values, want 1", side, len(vals)))
		return
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(vals[0]))
	if err != nil || parsed < 0 {
		res.Differences = append(res.Differences, fmt.Sprintf("%s header:Content-Length %q invalid: %v", side, vals[0], err))
		return
	}
	if strings.EqualFold(obs.Method, http.MethodHead) {
		if len(obs.Body) != 0 {
			res.Differences = append(res.Differences, fmt.Sprintf("%s HEAD response carried %d body bytes, want 0", side, len(obs.Body)))
		}
		return
	}
	if parsed != len(obs.Body) {
		res.Differences = append(res.Differences, fmt.Sprintf("%s header:Content-Length=%d does not equal wire body bytes=%d", side, parsed, len(obs.Body)))
	}
}

func verifyHTTPDate(side string, obs identifierObservedAnswer, res *identifierComparisonResult) {
	vals, present := headerValuesCanonical(obs.Header, "Date")
	if !present {
		return
	}
	if len(vals) != 1 {
		res.Differences = append(res.Differences, fmt.Sprintf("%s header:Date has %d values, want 1", side, len(vals)))
		return
	}
	parsed, err := http.ParseTime(vals[0])
	if err != nil {
		res.Differences = append(res.Differences, fmt.Sprintf("%s header:Date %q invalid HTTP-date: %v", side, vals[0], err))
		return
	}
	if !obs.ServerTime.IsZero() {
		want := obs.ServerTime.UTC().Truncate(time.Second)
		diff := parsed.UTC().Sub(want)
		if diff < -time.Second || diff > time.Second {
			res.Differences = append(res.Differences, fmt.Sprintf("%s header:Date %s disagrees with server time %s", side, parsed.UTC().Format(http.TimeFormat), want.Format(http.TimeFormat)))
		}
	} else if !obs.Window.containsHTTPDate(parsed) {
		res.Differences = append(res.Differences, fmt.Sprintf("%s header:Date %s outside operation window [%s, %s]", side, parsed.UTC().Format(http.TimeFormat), obs.Window.Start.UTC().Format(time.RFC3339), obs.Window.End.UTC().Format(time.RFC3339)))
	}
}

func varyDiffersOnlyByPrefer(left, right []string) bool {
	lTokens := splitHeaderTokens(left)
	rTokens := splitHeaderTokens(right)
	for _, tok := range lTokens {
		if !slices.Contains(rTokens, tok) && !strings.EqualFold(tok, "Accept-Encoding") && !strings.EqualFold(tok, "Dispatch-Trees") {
			return false
		}
	}
	sawPrefer := false
	for _, tok := range rTokens {
		if strings.EqualFold(tok, "Prefer") {
			sawPrefer = true
			continue
		}
		if !slices.Contains(lTokens, tok) {
			return false
		}
	}
	return sawPrefer
}

func splitHeaderTokens(vals []string) []string {
	var out []string
	for _, v := range vals {
		for part := range strings.SplitSeq(v, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

func compareBodies(left, right identifierObservedAnswer, cfg identifierComparisonConfig, res *identifierComparisonResult) {
	if len(left.Body) == 0 && len(right.Body) == 0 {
		return
	}
	lHasLF := bytes.HasSuffix(left.Body, []byte{'\n'})
	rHasLF := bytes.HasSuffix(right.Body, []byte{'\n'})
	allowEnvelope := false
	for _, rule := range cfg.CompatRules {
		if rule.AllowCanonicalEnvelope {
			allowEnvelope = true
		}
	}
	if lHasLF != rHasLF && !allowEnvelope {
		res.Differences = append(res.Differences, fmt.Sprintf("body trailing-LF mismatch: left=%v right=%v", lHasLF, rHasLF))
	}

	lVal, lErr := decodeStrictJSON(left.Body)
	rVal, rErr := decodeStrictJSON(right.Body)
	if lErr != nil || rErr != nil {
		if !bytes.Equal(left.Body, right.Body) {
			res.Differences = append(res.Differences, fmt.Sprintf("non-JSON body mismatch (left len=%d err=%v, right len=%d err=%v)", len(left.Body), lErr, len(right.Body), rErr))
		}
		return
	}

	for _, rule := range cfg.CompatRules {
		if rule.AllowBodyTransform != nil {
			handled, err := rule.AllowBodyTransform(lVal, rVal, &res.Bindings)
			if err != nil {
				res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s body transform failed: %v", rule.ID, err))
				return
			}
			if handled {
				return
			}
		}
	}

	r4ByPath := map[string]identifierR4Permission{}
	for _, perm := range cfg.R4Permissions {
		r4ByPath[perm.Path] = perm
	}

	compareJSONValues("$", lVal, rVal, left, right, cfg, r4ByPath, res)
}

func decodeStrictJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return nil, fmt.Errorf("unexpected trailing JSON token")
	}
	return v, nil
}

func compareJSONValues(path string, left, right any, lObs, rObs identifierObservedAnswer, cfg identifierComparisonConfig, r4ByPath map[string]identifierR4Permission, res *identifierComparisonResult) {
	if perm, ok := r4ByPath[path]; ok {
		if err := perm.Check(left, right); err != nil {
			res.Differences = append(res.Differences, fmt.Sprintf("%s failed R4 rule %s: %v", path, perm.RuleID, err))
		} else {
			res.Bindings = append(res.Bindings, identifierBindingRecord{
				Path: path, Kind: "r4-permission", Source: perm.RuleID,
			})
		}
		return
	}

	if cfg.ImmutablePaths[path] {
		if !jsonEqualExact(left, right) {
			res.Differences = append(res.Differences, fmt.Sprintf("%s immutable replay value changed: left=%v right=%v", path, left, right))
		}
		return
	}

	if tsBind, ok := cfg.TimestampPaths[path]; ok {
		compareTimestampValue(path, left, right, lObs.Window, rObs.Window, tsBind, res)
		return
	}

	if idSrc, ok := cfg.IDPaths[path]; ok {
		compareBoundIDValue(path, left, right, idSrc, cfg.IDBinder, res)
		return
	}

	switch lv := left.(type) {
	case map[string]any:
		rv, ok := right.(map[string]any)
		if !ok {
			res.Differences = append(res.Differences, fmt.Sprintf("%s type mismatch: left=object right=%T", path, right))
			return
		}
		compareJSONObjects(path, lv, rv, lObs, rObs, cfg, r4ByPath, res)
	case []any:
		rv, ok := right.([]any)
		if !ok {
			res.Differences = append(res.Differences, fmt.Sprintf("%s type mismatch: left=array right=%T", path, right))
			return
		}
		if len(lv) != len(rv) {
			res.Differences = append(res.Differences, fmt.Sprintf("%s array length mismatch: left=%d right=%d", path, len(lv), len(rv)))
			return
		}
		for i := range lv {
			compareJSONValues(fmt.Sprintf("%s[%d]", path, i), lv[i], rv[i], lObs, rObs, cfg, r4ByPath, res)
		}
	default:
		if !jsonEqualExact(left, right) {
			res.Differences = append(res.Differences, fmt.Sprintf("%s value mismatch: left=%#v right=%#v", path, left, right))
		}
	}
}

func compareJSONObjects(path string, lv, rv map[string]any, lObs, rObs identifierObservedAnswer, cfg identifierComparisonConfig, r4ByPath map[string]identifierR4Permission, res *identifierComparisonResult) {
	allKeys := map[string]struct{}{}
	for k := range lv {
		allKeys[k] = struct{}{}
	}
	for k := range rv {
		allKeys[k] = struct{}{}
	}
	keys := make([]string, 0, len(allKeys))
	for k := range allKeys {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var wbRecipients *identifierCompatibilityRule
	allowProfileNull := false
	for i := range cfg.CompatRules {
		if cfg.CompatRules[i].ExpectWriteRecipients != nil {
			wbRecipients = &cfg.CompatRules[i]
		}
		if cfg.CompatRules[i].AllowProfileNull {
			allowProfileNull = true
		}
	}

	for _, k := range keys {
		childPath := path + "." + k
		lVal, lOK := lv[k]
		rVal, rOK := rv[k]

		if !lOK && rOK {
			if path == "$" && k == "write_recipients" && wbRecipients != nil {
				if err := validateWriteRecipients(rVal, *wbRecipients.ExpectWriteRecipients, cfg.IDBinder); err != nil {
					res.Differences = append(res.Differences, fmt.Sprintf("%s failed %s positive contract: %v", childPath, wbRecipients.ID, err))
				} else {
					res.Bindings = append(res.Bindings, identifierBindingRecord{
						Path: childPath, Kind: "compat", Source: wbRecipients.ID,
					})
				}
				continue
			}
			if k == "profile" && rVal == nil && allowProfileNull {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: childPath, Kind: "compat", Source: "WB-7:nullable-profile",
				})
				continue
			}
			res.Differences = append(res.Differences, fmt.Sprintf("%s unexpected member on right", childPath))
			continue
		}
		if lOK && !rOK {
			res.Differences = append(res.Differences, fmt.Sprintf("%s missing member on right", childPath))
			continue
		}
		if path == "$" && k == "write_recipients" {
			if err := validateWriteRecipientsSchema(lVal); err != nil {
				res.Differences = append(res.Differences, fmt.Sprintf("%s left schema violation: %v", childPath, err))
			}
			if err := validateWriteRecipientsSchema(rVal); err != nil {
				res.Differences = append(res.Differences, fmt.Sprintf("%s right schema violation: %v", childPath, err))
			}
		}
		compareJSONValues(childPath, lVal, rVal, lObs, rObs, cfg, r4ByPath, res)
	}
}

func validateWriteRecipientsSchema(v any) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("write_recipients must be object, got %T", v)
	}
	for k := range obj {
		switch k {
		case "known", "items", "event_ids":
		default:
			return fmt.Errorf("unknown write_recipients member %q", k)
		}
	}
	if _, ok := obj["known"].(bool); !ok {
		return fmt.Errorf("write_recipients.known must be bool")
	}
	items, ok := obj["items"].([]any)
	if !ok {
		return fmt.Errorf("write_recipients.items must be array, got %T", obj["items"])
	}
	eventIDs, ok := obj["event_ids"].([]any)
	if !ok {
		return fmt.Errorf("write_recipients.event_ids must be array, got %T", obj["event_ids"])
	}
	for i, rawID := range eventIDs {
		num, ok := rawID.(json.Number)
		if !ok {
			return fmt.Errorf("write_recipients.event_ids[%d] must be integer", i)
		}
		if _, err := num.Int64(); err != nil {
			return fmt.Errorf("write_recipients.event_ids[%d] invalid int64: %v", i, err)
		}
	}
	for i, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return fmt.Errorf("write_recipients.items[%d] must be object", i)
		}
		for k := range item {
			switch k {
			case "kind", "id", "state", "session_id", "attempts":
			default:
				return fmt.Errorf("unknown write_recipients.items[%d] member %q", i, k)
			}
		}
		for _, req := range []string{"kind", "id", "state"} {
			if _, ok := item[req].(string); !ok {
				return fmt.Errorf("write_recipients.items[%d].%s must be string", i, req)
			}
		}
		if rawSID, has := item["session_id"]; has {
			if _, ok := rawSID.(string); !ok {
				return fmt.Errorf("write_recipients.items[%d].session_id must be non-null string when present", i)
			}
		}
		if rawAttempts, has := item["attempts"]; has {
			attSlice, ok := rawAttempts.([]any)
			if !ok || len(attSlice) == 0 {
				return fmt.Errorf("write_recipients.items[%d].attempts must be non-empty array when present", i)
			}
			for j, rawAtt := range attSlice {
				att, ok := rawAtt.(map[string]any)
				if !ok {
					return fmt.Errorf("write_recipients.items[%d].attempts[%d] must be object", i, j)
				}
				for k := range att {
					switch k {
					case "item_id", "target", "state", "delivery", "session_id", "kept", "attempt":
					default:
						return fmt.Errorf("unknown attempt member %q", k)
					}
				}
				for _, req := range []string{"item_id", "target", "state", "delivery"} {
					if _, ok := att[req].(string); !ok {
						return fmt.Errorf("attempt.%s must be string", req)
					}
				}
				if rawSID, hasSID := att["session_id"]; hasSID {
					if _, ok := rawSID.(string); !ok {
						return fmt.Errorf("attempt.session_id must be non-null string when present")
					}
				}
				if _, ok := att["kept"].(bool); !ok {
					return fmt.Errorf("attempt.kept must be bool")
				}
				num, ok := att["attempt"].(json.Number)
				if !ok {
					return fmt.Errorf("attempt.attempt must be integer")
				}
				if _, err := num.Int64(); err != nil {
					return fmt.Errorf("attempt.attempt invalid int64: %v", err)
				}
			}
		}
	}
	return nil
}

func validateWriteRecipients(v any, want expectedWriteRecipients, binder *identifierIDBinder) error {
	if err := validateWriteRecipientsSchema(v); err != nil {
		return err
	}
	obj := v.(map[string]any)
	if obj["known"].(bool) != want.Known {
		return fmt.Errorf("known=%v want=%v", obj["known"], want.Known)
	}
	gotEvents := obj["event_ids"].([]any)
	if len(gotEvents) != len(want.EventIDs) {
		return fmt.Errorf("event_ids len=%d want=%d", len(gotEvents), len(want.EventIDs))
	}
	for i, raw := range gotEvents {
		gotID, _ := raw.(json.Number).Int64()
		if gotID != want.EventIDs[i] {
			if binder != nil {
				if _, ok := binder.match(strconv.FormatInt(want.EventIDs[i], 10), strconv.FormatInt(gotID, 10)); ok {
					continue
				}
			}
			return fmt.Errorf("event_ids[%d]=%d want=%d", i, gotID, want.EventIDs[i])
		}
	}
	gotItems := obj["items"].([]any)
	if len(gotItems) != len(want.Items) {
		return fmt.Errorf("items len=%d want=%d", len(gotItems), len(want.Items))
	}
	for i, rawItem := range gotItems {
		item := rawItem.(map[string]any)
		w := want.Items[i]
		if item["kind"] != w.Kind || item["id"] != w.ID || item["state"] != w.State {
			return fmt.Errorf("items[%d]={%v,%v,%v} want={%s,%s,%s}", i, item["kind"], item["id"], item["state"], w.Kind, w.ID, w.State)
		}
		rawSID, hasSID := item["session_id"]
		if (w.SessionID == nil) != !hasSID || (w.SessionID != nil && rawSID != *w.SessionID) {
			return fmt.Errorf("items[%d].session_id mismatch", i)
		}
		rawAttempts, hasAtt := item["attempts"]
		if (len(w.Attempts) == 0) != !hasAtt {
			return fmt.Errorf("items[%d].attempts presence mismatch", i)
		}
		if hasAtt {
			attSlice := rawAttempts.([]any)
			if len(attSlice) != len(w.Attempts) {
				return fmt.Errorf("items[%d].attempts len=%d want=%d", i, len(attSlice), len(w.Attempts))
			}
			for j, rawAtt := range attSlice {
				att := rawAtt.(map[string]any)
				wa := w.Attempts[j]
				gotNum, _ := att["attempt"].(json.Number).Int64()
				if att["item_id"] != wa.ItemID || att["target"] != wa.Target || att["state"] != wa.State || att["delivery"] != wa.Delivery || att["kept"] != wa.Kept || gotNum != wa.Attempt {
					return fmt.Errorf("items[%d].attempts[%d] mismatch", i, j)
				}
				attSID, hasAttSID := att["session_id"]
				if (wa.SessionID == nil) != !hasAttSID || (wa.SessionID != nil && attSID != *wa.SessionID) {
					return fmt.Errorf("items[%d].attempts[%d].session_id mismatch", i, j)
				}
			}
		}
	}
	return nil
}

func compareBoundIDValue(path string, left, right any, declaredSource string, binder *identifierIDBinder, res *identifierComparisonResult) {
	ls, lok := jsonScalarString(left)
	rs, rok := jsonScalarString(right)
	if !lok || !rok {
		res.Differences = append(res.Differences, fmt.Sprintf("%s id-bound path must hold string/integer, got left=%T right=%T", path, left, right))
		return
	}
	if src, ok := binder.match(ls, rs); ok {
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "id-bijection", Source: src,
		})
		return
	}
	res.Differences = append(res.Differences, fmt.Sprintf("%s unbound or non-bijective generated id (%s): left=%q right=%q", path, declaredSource, ls, rs))
}

func jsonScalarString(v any) (string, bool) {
	switch tv := v.(type) {
	case string:
		return tv, true
	case json.Number:
		return tv.String(), true
	default:
		return "", false
	}
}

func compareTimestampValue(path string, left, right any, lWin, rWin identifierTimeWindow, bind identifierTimestampBinding, res *identifierComparisonResult) {
	ls, lok := left.(string)
	rs, rok := right.(string)
	if !lok || !rok {
		res.Differences = append(res.Differences, fmt.Sprintf("%s timestamp must be RFC3339 string, got left=%T right=%T", path, left, right))
		return
	}
	if bind.ImmutableReplay {
		if ls != rs {
			res.Differences = append(res.Differences, fmt.Sprintf("%s immutable replay timestamp changed: left=%q right=%q", path, ls, rs))
		}
		return
	}
	lt, lErr := time.Parse(time.RFC3339Nano, ls)
	rt, rErr := time.Parse(time.RFC3339Nano, rs)
	if lErr != nil || rErr != nil {
		res.Differences = append(res.Differences, fmt.Sprintf("%s invalid RFC3339Nano timestamp: leftErr=%v rightErr=%v", path, lErr, rErr))
		return
	}
	if !bind.LeftExpected.IsZero() && !lt.Equal(bind.LeftExpected) {
		res.Differences = append(res.Differences, fmt.Sprintf("%s left timestamp %s does not match source column %s (%s)", path, ls, bind.SourceColumn, bind.LeftExpected.Format(time.RFC3339Nano)))
		return
	}
	if !bind.RightExpected.IsZero() && !rt.Equal(bind.RightExpected) {
		res.Differences = append(res.Differences, fmt.Sprintf("%s right timestamp %s does not match source column %s (%s)", path, rs, bind.SourceColumn, bind.RightExpected.Format(time.RFC3339Nano)))
		return
	}
	if bind.Preexisting {
		if bind.SourceColumn == "" || bind.LeftExpected.IsZero() || bind.RightExpected.IsZero() {
			res.Differences = append(res.Differences, fmt.Sprintf("%s preexisting timestamp requires both source-column values", path))
			return
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "preexisting-timestamp", Source: bind.SourceColumn,
		})
		return
	}
	if !lWin.contains(lt) {
		res.Differences = append(res.Differences, fmt.Sprintf("%s left timestamp %s outside operation window", path, ls))
		return
	}
	if !rWin.contains(rt) {
		res.Differences = append(res.Differences, fmt.Sprintf("%s right timestamp %s outside operation window", path, rs))
		return
	}
	res.Bindings = append(res.Bindings, identifierBindingRecord{
		Path: path, Kind: "timestamp", Source: bind.SourceColumn,
	})
}

func compareStorageSnapshots(left, right map[string]string, cfg identifierComparisonConfig, res *identifierComparisonResult) {
	if len(left) == 0 && len(right) == 0 {
		return
	}
	allKeys := map[string]struct{}{}
	for k := range left {
		allKeys[k] = struct{}{}
	}
	for k := range right {
		allKeys[k] = struct{}{}
	}
	keys := make([]string, 0, len(allKeys))
	for k := range allKeys {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if cfg.IgnoreStorageKeys[k] {
			continue
		}
		lv, lok := left[k]
		rv, rok := right[k]
		if lok != rok {
			res.Differences = append(res.Differences, fmt.Sprintf("storage:%s presence mismatch: left=%v right=%v", k, lok, rok))
			continue
		}
		if lv != rv {
			res.Differences = append(res.Differences, fmt.Sprintf("storage:%s digest mismatch: left=%s right=%s", k, lv, rv))
		}
	}
}

func compareEffectCounters(left, right map[string]int64, res *identifierComparisonResult) {
	if len(left) == 0 && len(right) == 0 {
		return
	}
	allKeys := map[string]struct{}{}
	for k := range left {
		allKeys[k] = struct{}{}
	}
	for k := range right {
		allKeys[k] = struct{}{}
	}
	keys := make([]string, 0, len(allKeys))
	for k := range allKeys {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		lv, lok := left[k]
		rv, rok := right[k]
		if lok != rok || lv != rv {
			res.Differences = append(res.Differences, fmt.Sprintf("effect:%s mismatch: left=%d(%v) right=%d(%v)", k, lv, lok, rv, rok))
		}
	}
}

func jsonEqualExact(a, b any) bool {
	switch av := a.(type) {
	case nil:
		return b == nil
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case json.Number:
		bv, ok := b.(json.Number)
		return ok && av.String() == bv.String()
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !jsonEqualExact(av[i], bv[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, v := range av {
			bvItem, exists := bv[k]
			if !exists || !jsonEqualExact(v, bvItem) {
				return false
			}
		}
		return true
	default:
		return fmt.Sprintf("%#v", a) == fmt.Sprintf("%#v", b)
	}
}

type identifierSideTokenPair struct {
	FieldID string
	Left    string
	Right   string
}

type identifierStructuredException struct {
	JSONPath      string
	CallerReadSHA string
}

type identifierLeakScanConfig struct {
	CaseID               string
	Tokens               []identifierSideTokenPair
	StructuredExceptions []identifierStructuredException
}

// identifierLeakFinding records a leak using only case/field IDs, layer names,
// counts and SHA-256 digests so evidence never prints protected values.
type identifierLeakFinding struct {
	CaseID        string `json:"case_id"`
	FieldID       string `json:"field_id"`
	Surface       string `json:"surface"`
	Location      string `json:"location"`
	Layer         string `json:"layer"`
	TokenSide     string `json:"token_side"`
	SurfaceSHA256 string `json:"surface_sha256"`
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func scanIdentifierLeaks(body []byte, header http.Header, logLines []string, cfg identifierLeakScanConfig) []identifierLeakFinding {
	var findings []identifierLeakFinding
	findings = append(findings, scanRefusalBody(body, cfg)...)
	findings = append(findings, scanRefusalHeaders(header, cfg)...)
	findings = append(findings, scanDispatchLogLines(logLines, cfg)...)
	return findings
}

func scanRefusalBody(body []byte, cfg identifierLeakScanConfig) []identifierLeakFinding {
	if len(body) == 0 {
		return nil
	}
	exceptions := map[string]identifierStructuredException{}
	for _, ex := range cfg.StructuredExceptions {
		exceptions[ex.JSONPath] = ex
	}

	val, err := decodeStrictJSON(body)
	if err != nil {
		return scanLayeredString(string(body), "refusal-body", "$", cfg)
	}

	var findings []identifierLeakFinding
	var walk func(path string, node any)
	walk = func(path string, node any) {
		if ex, ok := exceptions[path]; ok {
			// Verify the exempt member matches the caller's read snapshot by digest;
			// a mismatch is reported instead of silently exempted.
			encoded, _ := json.Marshal(node)
			var candidateSHA string
			if s, isStr := node.(string); isStr {
				candidateSHA = sha256HexString(s)
			} else {
				candidateSHA = sha256HexString(string(encoded))
			}
			if candidateSHA == ex.CallerReadSHA {
				return
			}
			findings = append(findings, identifierLeakFinding{
				CaseID:        cfg.CaseID,
				FieldID:       path,
				Surface:       "refusal-body",
				Location:      path,
				Layer:         "structured-exception-digest-mismatch",
				TokenSide:     "exception",
				SurfaceSHA256: candidateSHA,
			})
			return
		}
		switch tv := node.(type) {
		case map[string]any:
			keys := make([]string, 0, len(tv))
			for k := range tv {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				findings = append(findings, scanLayeredString(k, "refusal-body-key", path+"."+k, cfg)...)
				walk(path+"."+k, tv[k])
			}
		case []any:
			for i, elem := range tv {
				walk(fmt.Sprintf("%s[%d]", path, i), elem)
			}
		case string:
			findings = append(findings, scanLayeredString(tv, "refusal-body", path, cfg)...)
		}
	}
	walk("$", val)

	// When no structured exceptions exist, also scan the raw wire bytes directly so
	// double-escaped JSON spellings outside parsed strings cannot hide.
	if len(exceptions) == 0 {
		rawFindings := scanLayeredString(string(body), "refusal-body-raw", "$", cfg)
		findings = appendUniqueLeakFindings(findings, rawFindings)
	}
	return findings
}

func scanRefusalHeaders(header http.Header, cfg identifierLeakScanConfig) []identifierLeakFinding {
	if len(header) == 0 {
		return nil
	}
	keys := make([]string, 0, len(header))
	for k := range header {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var findings []identifierLeakFinding
	for _, k := range keys {
		for idx, val := range header[k] {
			loc := fmt.Sprintf("%s[%d]", k, idx)
			findings = append(findings, scanLayeredString(val, "refusal-header", loc, cfg)...)
		}
	}
	return findings
}

func scanDispatchLogLines(lines []string, cfg identifierLeakScanConfig) []identifierLeakFinding {
	var findings []identifierLeakFinding
	for i, line := range lines {
		loc := fmt.Sprintf("line[%d]", i)
		findings = append(findings, scanLayeredString(line, "dispatch-log-raw", loc, cfg)...)
		fields := parseSlogTextLine(line)
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			findings = appendUniqueLeakFindings(findings, scanLayeredString(fields[k], "dispatch-log-attr", fmt.Sprintf("%s.%s", loc, k), cfg))
		}
	}
	return findings
}

// scanLayeredString repeatedly decodes raw bytes, percent-encoding, JSON string
// escapes and Go/slog quoting, matching either side token at every layer.
func scanLayeredString(input, surface, location string, cfg identifierLeakScanConfig) []identifierLeakFinding {
	type layerItem struct {
		name string
		text string
	}
	seen := map[string]struct{}{input: {}}
	queue := []layerItem{{name: "raw", text: input}}
	var findings []identifierLeakFinding
	const maxLayers = 12

	for step := 0; step < len(queue) && step < maxLayers; step++ {
		cur := queue[step]
		for _, tok := range cfg.Tokens {
			if tok.Left != "" && strings.Contains(cur.text, tok.Left) {
				findings = append(findings, identifierLeakFinding{
					CaseID:        cfg.CaseID,
					FieldID:       tok.FieldID,
					Surface:       surface,
					Location:      location,
					Layer:         cur.name,
					TokenSide:     "left",
					SurfaceSHA256: sha256HexString(input),
				})
			}
			if tok.Right != "" && strings.Contains(cur.text, tok.Right) {
				findings = append(findings, identifierLeakFinding{
					CaseID:        cfg.CaseID,
					FieldID:       tok.FieldID,
					Surface:       surface,
					Location:      location,
					Layer:         cur.name,
					TokenSide:     "right",
					SurfaceSHA256: sha256HexString(input),
				})
			}
		}

		enqueue := func(name, next string) {
			if next == "" || next == cur.text {
				return
			}
			if _, ok := seen[next]; ok {
				return
			}
			seen[next] = struct{}{}
			queue = append(queue, layerItem{name: cur.name + "->" + name, text: next})
		}

		if dec, ok := percentDecodeAll(cur.text); ok {
			enqueue("percent", dec)
		}
		if dec, err := url.PathUnescape(cur.text); err == nil {
			enqueue("path-unescape", dec)
		}
		if dec, ok := unquoteJSONStringOrEmbedded(cur.text); ok {
			enqueue("json-unquote", dec)
		}
		if dec, ok := unquoteGoQuotedOrEmbedded(cur.text); ok {
			enqueue("go-unquote", dec)
		}
	}
	return findings
}

func percentDecodeAll(s string) (string, bool) {
	if !strings.ContainsRune(s, '%') {
		return "", false
	}
	var out bytes.Buffer
	out.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := fromHexDigit(s[i+1])
			lo, ok2 := fromHexDigit(s[i+2])
			if ok1 && ok2 {
				out.WriteByte((hi << 4) | lo)
				i += 3
				changed = true
				continue
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String(), changed
}

func fromHexDigit(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

func unquoteJSONStringOrEmbedded(s string) (string, bool) {
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		var out string
		if err := json.Unmarshal([]byte(s), &out); err == nil {
			return out, out != s
		}
	}
	if !strings.Contains(s, `\`) {
		return "", false
	}
	// Replace JSON string escapes inside an already-decoded string (e.g. a JSON body or %q quote).
	var out string
	if err := json.Unmarshal([]byte(`"`+strings.ReplaceAll(s, `"`, `\"`)+`"`), &out); err == nil && out != s {
		return out, true
	}
	return "", false
}

func unquoteGoQuotedOrEmbedded(s string) (string, bool) {
	if unq, err := strconv.Unquote(s); err == nil && unq != s {
		return unq, true
	}
	if !strings.ContainsRune(s, '"') {
		return "", false
	}
	var b strings.Builder
	changed := false
	for i := 0; i < len(s); {
		if s[i] == '"' {
			if prefix, err := strconv.QuotedPrefix(s[i:]); err == nil {
				if unq, err := strconv.Unquote(prefix); err == nil {
					b.WriteString(unq)
					i += len(prefix)
					changed = true
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), changed
}

func appendUniqueLeakFindings(dst, extra []identifierLeakFinding) []identifierLeakFinding {
	for _, f := range extra {
		dup := false
		for _, existing := range dst {
			if existing.CaseID == f.CaseID && existing.FieldID == f.FieldID && existing.Surface == f.Surface && existing.Location == f.Location && existing.TokenSide == f.TokenSide {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, f)
		}
	}
	return dst
}

func formatLeakFindingsSummary(findings []identifierLeakFinding) string {
	if len(findings) == 0 {
		return "0 leak findings"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d leak finding(s):", len(findings))
	for _, f := range findings {
		fmt.Fprintf(&b, " [case=%s field=%s surface=%s loc=%s layer=%s side=%s sha256=%s]",
			f.CaseID, f.FieldID, f.Surface, f.Location, f.Layer, f.TokenSide, f.SurfaceSHA256)
	}
	return b.String()
}

func percentEncodeEveryByte(s string) string {
	var b strings.Builder
	for i := range len(s) {
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

func TestIdentifierComparisonsRejectUnexplainedValues(t *testing.T) {
	t.Parallel()

	baseTime := time.Date(2026, 12, 13, 17, 20, 0, 0, time.UTC)
	leftTime := baseTime.Add(120 * time.Millisecond)
	rightTime := baseTime.Add(340 * time.Millisecond)
	window := identifierTimeWindow{Start: baseTime, End: baseTime.Add(2 * time.Second)}

	makeObs := func(body string, ts time.Time, storage map[string]string) identifierObservedAnswer {
		h := http.Header{
			"Content-Type":   {"application/json"},
			"Content-Length": {strconv.Itoa(len(body))},
			"Date":           {ts.UTC().Format(http.TimeFormat)},
			"Vary":           {"Accept-Encoding", "Dispatch-Trees"},
		}
		return identifierObservedAnswer{
			Status:     http.StatusCreated,
			Header:     h,
			Body:       []byte(body),
			Window:     window,
			ServerTime: ts,
			Storage:    storage,
			Effects:    map[string]int64{"listener_requests": 1},
		}
	}

	t.Run("positive-bound-comparison-passes-and-audits-paths", func(t *testing.T) {
		binder := newIdentifierIDBinder()
		if err := binder.BindPair("11111111-1111-7111-8111-111111111111", "22222222-2222-7222-8222-222222222222", "issues.id"); err != nil {
			t.Fatal(err)
		}
		if err := binder.BindPair("101", "202", "events.id"); err != nil {
			t.Fatal(err)
		}

		leftBody := `{"id":"11111111-1111-7111-8111-111111111111","key":"KAAA-1","created_at":"2026-12-13T17:20:00.12Z","write_recipients":{"known":true,"items":[{"kind":"session","id":"sess-alpha","state":"subscribed"}],"event_ids":[101]}}` + "\n"
		rightBody := `{"id":"22222222-2222-7222-8222-222222222222","key":"KAAA-1","created_at":"2026-12-13T17:20:00.34Z","write_recipients":{"known":true,"items":[{"kind":"session","id":"sess-alpha","state":"subscribed"}],"event_ids":[202]}}` + "\n"

		res := compareIdentifierAnswers(
			makeObs(leftBody, leftTime, map[string]string{"issues": "sha-same"}),
			makeObs(rightBody, rightTime, map[string]string{"issues": "sha-same"}),
			identifierComparisonConfig{
				Mode:     compareBToH,
				IDBinder: binder,
				IDPaths: map[string]string{
					"$.id":                            "issues.id",
					"$.write_recipients.event_ids[0]": "events.id",
				},
				TimestampPaths: map[string]identifierTimestampBinding{
					"$.created_at": {
						SourceColumn:  "issues.created_at",
						LeftExpected:  leftTime,
						RightExpected: rightTime,
					},
				},
			},
		)
		if !res.Equal {
			t.Fatalf("expected bound comparison to pass, got differences: %v", res.Differences)
		}
		if len(res.Bindings) < 4 {
			t.Fatalf("expected binding audit entries for Date, id, event_id and created_at, got %+v", res.Bindings)
		}
	})

	t.Run("corrupted-recipient-value-fails", func(t *testing.T) {
		leftBody := `{"key":"KAAA-1","write_recipients":{"known":true,"items":[{"kind":"session","id":"sess-alpha","state":"subscribed"}],"event_ids":[101]}}` + "\n"
		rightBody := `{"key":"KAAA-1","write_recipients":{"known":true,"items":[{"kind":"session","id":"sess-corrupted","state":"subscribed"}],"event_ids":[101]}}` + "\n"

		res := compareIdentifierAnswers(
			makeObs(leftBody, leftTime, nil),
			makeObs(rightBody, rightTime, nil),
			identifierComparisonConfig{Mode: compareBToH},
		)
		if res.Equal {
			t.Fatal("corrupted recipient value must fail comparison")
		}
	})

	t.Run("injected-unknown-member-fails", func(t *testing.T) {
		leftBody := `{"key":"KAAA-1","write_recipients":{"known":true,"items":[],"event_ids":[]}}` + "\n"
		rightBody := `{"key":"KAAA-1","unexpected_extra":true,"write_recipients":{"known":true,"items":[],"event_ids":[]}}` + "\n"

		res := compareIdentifierAnswers(
			makeObs(leftBody, leftTime, nil),
			makeObs(rightBody, rightTime, nil),
			identifierComparisonConfig{Mode: compareBToH},
		)
		if res.Equal {
			t.Fatal("injected unknown member must fail comparison")
		}
	})

	t.Run("changed-immutable-replay-value-fails", func(t *testing.T) {
		leftBody := `{"key":"KAAA-1","updated_at":"2026-12-13T17:20:00.12Z"}` + "\n"
		rightBody := `{"key":"KAAA-1","updated_at":"2026-12-13T17:20:00.34Z"}` + "\n"

		res := compareIdentifierAnswers(
			makeObs(leftBody, leftTime, nil),
			makeObs(rightBody, rightTime, nil),
			identifierComparisonConfig{
				Mode: compareBToH,
				TimestampPaths: map[string]identifierTimestampBinding{
					"$.updated_at": {
						SourceColumn:    "issues.updated_at",
						ImmutableReplay: true,
					},
				},
			},
		)
		if res.Equal {
			t.Fatal("changed immutable replay timestamp must fail comparison instead of rebinding")
		}
	})

	t.Run("preexisting-timestamps-bind-to-columns-not-request-window", func(t *testing.T) {
		seededLeft := leftTime.Add(-time.Hour)
		seededRight := rightTime.Add(-2 * time.Hour)
		leftBody := fmt.Sprintf("{\"created_at\":%q}\n", seededLeft.Format(time.RFC3339Nano))
		rightBody := fmt.Sprintf("{\"created_at\":%q}\n", seededRight.Format(time.RFC3339Nano))
		binding := identifierTimestampBinding{
			SourceColumn:  "issues.created_at",
			LeftExpected:  seededLeft,
			RightExpected: seededRight,
			Preexisting:   true,
		}
		compare := func(b identifierTimestampBinding) identifierComparisonResult {
			return compareIdentifierAnswers(
				makeObs(leftBody, leftTime, nil),
				makeObs(rightBody, rightTime, nil),
				identifierComparisonConfig{
					Mode:           compareBToH,
					TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": b},
				},
			)
		}
		if result := compare(binding); !result.Equal {
			t.Fatalf("seeded timestamps matching source columns must pass: %v", result.Differences)
		}
		fresh := binding
		fresh.Preexisting = false
		if result := compare(fresh); result.Equal {
			t.Fatal("fresh timestamps outside their request windows must fail")
		}
		mismatched := binding
		mismatched.RightExpected = seededRight.Add(time.Second)
		if result := compare(mismatched); result.Equal {
			t.Fatal("preexisting timestamp differing from its source column must fail")
		}
		for _, missing := range []identifierTimestampBinding{
			{SourceColumn: "issues.created_at", LeftExpected: seededLeft, Preexisting: true},
			{SourceColumn: "issues.created_at", RightExpected: seededRight, Preexisting: true},
			{LeftExpected: seededLeft, RightExpected: seededRight, Preexisting: true},
		} {
			if result := compare(missing); result.Equal {
				t.Fatal("preexisting timestamp without both source values and column must fail")
			}
		}
	})

	t.Run("headers-use-only-source-bound-complete-id-tokens", func(t *testing.T) {
		leftID := "11111111-1111-4111-8111-111111111111"
		rightID := "22222222-2222-4222-8222-222222222222"
		binder := newIdentifierIDBinder()
		if err := binder.BindPair(leftID, rightID, "tasks.id"); err != nil {
			t.Fatal(err)
		}
		body := "{\"ok\":true}\n"
		left := makeObs(body, leftTime, nil)
		right := makeObs(body, rightTime, nil)
		for _, name := range []string{"Link", "Location", "X-Resource"} {
			left.Header.Set(name, "</api/v2/tasks/"+leftID+">; rel=\"successor-version\"")
			right.Header.Set(name, "</api/v2/tasks/"+rightID+">; rel=\"successor-version\"")
		}
		cfg := identifierComparisonConfig{Mode: compareBToH, IDBinder: binder}
		if result := compareIdentifierAnswers(left, right, cfg); !result.Equal {
			t.Fatalf("source-bound IDs in headers must compare: %v", result.Differences)
		}
		if result := compareIdentifierAnswers(left, right, identifierComparisonConfig{Mode: compareBToH}); result.Equal {
			t.Fatal("unbound header IDs must fail")
		}
		right.Header.Set("Link", "</api/v2/tasks/"+rightID+">; rel=\"changed\"")
		if result := compareIdentifierAnswers(left, right, cfg); result.Equal {
			t.Fatal("header bytes outside bound tokens must stay exact")
		}
		left.Header.Set("Link", "</api/v2/tasks/prefix-"+leftID+">")
		right.Header.Set("Link", "</api/v2/tasks/prefix-"+rightID+">")
		if result := compareIdentifierAnswers(left, right, cfg); result.Equal {
			t.Fatal("a bound ID appearing only inside a larger token must fail")
		}
	})

	t.Run("content-length-difference-derived-from-bound-body", func(t *testing.T) {
		lt := baseTime.Add(120 * time.Millisecond)
		rt := baseTime.Add(123456789 * time.Nanosecond)
		leftBody := fmt.Sprintf("{\"created_at\":%q}\n", lt.Format(time.RFC3339Nano))
		rightBody := fmt.Sprintf("{\"created_at\":%q}\n", rt.Format(time.RFC3339Nano))
		left := makeObs(leftBody, leftTime, nil)
		right := makeObs(rightBody, rightTime, nil)
		cfg := identifierComparisonConfig{
			Mode: compareBToH,
			TimestampPaths: map[string]identifierTimestampBinding{
				"$.created_at": {SourceColumn: "issues.created_at", LeftExpected: lt, RightExpected: rt},
			},
		}
		result := compareIdentifierAnswers(left, right, cfg)
		if !result.Equal {
			t.Fatalf("exact wire lengths derived from bound timestamps must pass: %v", result.Differences)
		}
		if !slices.ContainsFunc(result.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "header:Content-Length" && b.Kind == "derived-content-length"
		}) {
			t.Fatal("derived content length must be audited")
		}
		if result := compareIdentifierAnswers(left, right, identifierComparisonConfig{Mode: compareBToH}); result.Equal {
			t.Fatal("length difference from an unexplained body value must fail")
		}
		right.Header.Set("Content-Length", strconv.Itoa(len(rightBody)-1))
		if result := compareIdentifierAnswers(left, right, cfg); result.Equal {
			t.Fatal("bound body does not permit an incorrect wire length")
		}
	})

	t.Run("head-content-length-requires-zero-body-and-equal-length", func(t *testing.T) {
		headObs := func(ts time.Time, length string, body []byte) identifierObservedAnswer {
			return identifierObservedAnswer{
				Method: http.MethodHead,
				Status: http.StatusOK,
				Header: http.Header{
					"Content-Type":   {"application/json"},
					"Content-Length": {length},
					"Date":           {ts.UTC().Format(http.TimeFormat)},
				},
				Body:       body,
				Window:     window,
				ServerTime: ts,
			}
		}
		if res := compareIdentifierAnswers(headObs(leftTime, "128", nil), headObs(rightTime, "128", nil), identifierComparisonConfig{Mode: compareBToH}); !res.Equal {
			t.Fatalf("matching HEAD responses with empty body must pass: %v", res.Differences)
		}
		if res := compareIdentifierAnswers(headObs(leftTime, "128", nil), headObs(rightTime, "128", []byte("x")), identifierComparisonConfig{Mode: compareBToH}); res.Equal {
			t.Fatal("HEAD response carrying body bytes must fail")
		}
		if res := compareIdentifierAnswers(headObs(leftTime, "128", nil), headObs(rightTime, "129", nil), identifierComparisonConfig{Mode: compareBToH}); res.Equal {
			t.Fatal("HEAD responses advertising different lengths must fail")
		}
		if res := compareIdentifierAnswers(headObs(leftTime, "-1", nil), headObs(rightTime, "-1", nil), identifierComparisonConfig{Mode: compareBToH}); res.Equal {
			t.Fatal("negative HEAD Content-Length must fail")
		}
	})

	t.Run("head-content-length-derived-from-clean-paired-gets", func(t *testing.T) {
		lt := baseTime.Add(120 * time.Millisecond)
		rt := baseTime.Add(123456789 * time.Nanosecond)
		leftBody := fmt.Sprintf("{\"created_at\":%q}\n", lt.Format(time.RFC3339Nano))
		rightBody := fmt.Sprintf("{\"created_at\":%q}\n", rt.Format(time.RFC3339Nano))
		leftGET := makeObs(leftBody, leftTime, nil)
		rightGET := makeObs(rightBody, rightTime, nil)
		leftGET.Method = http.MethodGet
		rightGET.Method = http.MethodGet
		leftGET.Header.Set("ETag", computeBodyETag([]byte(leftBody)))
		rightGET.Header.Set("ETag", computeBodyETag([]byte(rightBody)))

		makeHead := func(ts time.Time, getObs identifierObservedAnswer, length string) identifierObservedAnswer {
			cp := getObs
			return identifierObservedAnswer{
				Method: http.MethodHead,
				Status: getObs.Status,
				Header: http.Header{
					"Content-Type":   {"application/json"},
					"Content-Length": {length},
					"Date":           {ts.UTC().Format(http.TimeFormat)},
					"ETag":           {getObs.Header.Get("ETag")},
					"Vary":           {"Accept-Encoding", "Dispatch-Trees"},
				},
				Window:     window,
				ServerTime: ts,
				PairedGET:  &cp,
			}
		}
		cfg := identifierComparisonConfig{
			Mode: compareBToH,
			TimestampPaths: map[string]identifierTimestampBinding{
				"$.created_at": {SourceColumn: "issues.created_at", LeftExpected: lt, RightExpected: rt},
			},
		}
		leftHead := makeHead(leftTime, leftGET, strconv.Itoa(len(leftBody)))
		rightHead := makeHead(rightTime, rightGET, strconv.Itoa(len(rightBody)))
		res := compareIdentifierAnswers(leftHead, rightHead, cfg)
		if !res.Equal {
			t.Fatalf("HEAD with clean paired GETs must pass: %v", res.Differences)
		}
		if !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "header:Content-Length" && b.Kind == "derived-head-content-length"
		}) {
			t.Fatal("derived HEAD Content-Length must be audited as derived-head-content-length")
		}
		if !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "header:Etag" && b.Kind == "derived-etag"
		}) {
			t.Fatal("HEAD ETag derived from paired GETs must be audited as derived-etag")
		}

		// Unexplained paired GET body difference must fail HEAD comparison.
		if res := compareIdentifierAnswers(leftHead, rightHead, identifierComparisonConfig{Mode: compareBToH}); res.Equal {
			t.Fatal("HEAD length difference without clean paired GET comparison must fail")
		}

		// HEAD Content-Length != len(GET body) must fail.
		badLen := makeHead(rightTime, rightGET, strconv.Itoa(len(rightBody)+1))
		if res := compareIdentifierAnswers(leftHead, badLen, cfg); res.Equal {
			t.Fatal("HEAD Content-Length not matching paired GET body length must fail")
		}

		// HEAD status != paired GET status must fail.
		badStatus := rightHead
		badStatus.Status = http.StatusAccepted
		if res := compareIdentifierAnswers(leftHead, badStatus, cfg); res.Equal {
			t.Fatal("HEAD status differing from paired GET status must fail")
		}

		// HEAD carrying non-empty body must still fail even with clean paired GETs.
		nonEmpty := rightHead
		nonEmpty.Body = []byte("x")
		if res := compareIdentifierAnswers(leftHead, nonEmpty, cfg); res.Equal {
			t.Fatal("HEAD response carrying body bytes must fail")
		}
	})

	t.Run("head-volatile-timestamp-length-is-window-bounded", func(t *testing.T) {
		getTime := baseTime.Add(123450000 * time.Nanosecond)
		body := fmt.Sprintf("{\"as_of\":%q,\"items\":[]}\n", getTime.Format(time.RFC3339Nano))
		getObs := makeObs(body, getTime, nil)
		getObs.Method = http.MethodGet
		head := func(at time.Time, length int, declared bool) identifierObservedAnswer {
			obs := getObs
			obs.Method = http.MethodHead
			obs.Body = nil
			obs.Header = getObs.Header.Clone()
			obs.Header.Set("Content-Length", strconv.Itoa(length))
			obs.Window = identifierTimeWindow{Start: at, End: at}
			obs.PairedGET = &getObs
			if declared {
				obs.HeadVolatileTimestamps = []string{"$.as_of"}
			}
			return obs
		}
		cfg := identifierComparisonConfig{
			Mode: compareBToH,
			TimestampPaths: map[string]identifierTimestampBinding{
				"$.as_of": {SourceColumn: "request-time"},
			},
		}
		left := head(baseTime.Add(123400000*time.Nanosecond), len(body)-1, true)
		right := head(baseTime.Add(123456000*time.Nanosecond), len(body)+1, true)
		result := compareIdentifierAnswers(left, right, cfg)
		if !result.Equal {
			t.Fatalf("declared trailing-zero width change inside HEAD windows must pass: %v", result.Differences)
		}
		if !slices.ContainsFunc(result.Bindings, func(b identifierBindingRecord) bool {
			return b.Kind == "derived-head-content-length" &&
				strings.Contains(b.Source, "$.as_of") && strings.Contains(b.Source, "window=")
		}) {
			t.Fatal("volatile HEAD length audit must name the declared path and HEAD window")
		}
		bad := left
		bad.Header = left.Header.Clone()
		bad.Header.Set("Content-Length", strconv.Itoa(len(body)))
		if result := compareIdentifierAnswers(bad, right, cfg); result.Equal {
			t.Fatal("off-by-one outside the window-derived length set must fail")
		}
		undeclared := left
		undeclared.HeadVolatileTimestamps = nil
		if result := compareIdentifierAnswers(undeclared, right, cfg); result.Equal {
			t.Fatal("the same width difference without a declaration must fail")
		}
		if result := compareIdentifierAnswers(left, right, identifierComparisonConfig{Mode: compareBToH}); result.Equal {
			t.Fatal("declared timestamp without an operation-window binding must fail")
		}
		preexisting := cfg
		preexisting.TimestampPaths = map[string]identifierTimestampBinding{
			"$.as_of": {SourceColumn: "request-time", Preexisting: true},
		}
		if result := compareIdentifierAnswers(left, right, preexisting); result.Equal {
			t.Fatal("preexisting timestamp cannot authorize a volatile HEAD length")
		}
	})

	t.Run("head-content-length-presence-matches-paired-get", func(t *testing.T) {
		largeBody := `{"items":[` + strings.Repeat(`"item",`, 500) + `"end"]}` + "\n"
		smallBody := `{"items":["one"]}` + "\n"
		makeSide := func(ts time.Time, body string, headCL, getCL bool, getTE []string) identifierObservedAnswer {
			getObs := makeObs(body, ts, nil)
			getObs.Method = http.MethodGet
			getObs.TransferEncoding = slices.Clone(getTE)
			if !getCL {
				getObs.Header.Del("Content-Length")
			}
			headObs := identifierObservedAnswer{
				Method:     http.MethodHead,
				Status:     getObs.Status,
				Header:     getObs.Header.Clone(),
				Window:     window,
				ServerTime: ts,
				PairedGET:  &getObs,
			}
			if headCL {
				headObs.Header.Set("Content-Length", strconv.Itoa(len(body)))
			} else {
				headObs.Header.Del("Content-Length")
			}
			return headObs
		}
		cfg := identifierComparisonConfig{Mode: compareBToH}

		// 1. Both HEAD and paired GET carry Content-Length.
		bothPresentL := makeSide(leftTime, smallBody, true, true, nil)
		bothPresentR := makeSide(rightTime, smallBody, true, true, nil)
		if res := compareIdentifierAnswers(bothPresentL, bothPresentR, cfg); !res.Equal {
			t.Fatalf("HEAD and paired GET both carrying Content-Length must pass: %v", res.Differences)
		}

		// 2. Both HEAD and paired GET omit Content-Length (chunked large response).
		bothAbsentL := makeSide(leftTime, largeBody, false, false, []string{"chunked"})
		bothAbsentR := makeSide(rightTime, largeBody, false, false, []string{"chunked"})
		absentRes := compareIdentifierAnswers(bothAbsentL, bothAbsentR, cfg)
		if !absentRes.Equal {
			t.Fatalf("HEAD and chunked paired GET both omitting Content-Length must pass: %v", absentRes.Differences)
		}
		wantBytes := fmt.Sprintf("paired-get-bytes=%d", len(largeBody))
		if !slices.ContainsFunc(absentRes.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "header:Content-Length" &&
				b.Kind == "head-content-length-absent" &&
				strings.Contains(b.Source, wantBytes) &&
				strings.Contains(b.Source, "transfer-encoding=chunked")
		}) {
			t.Fatalf("both-absent HEAD must record head-content-length-absent with GET length and Transfer-Encoding, got bindings=%+v", absentRes.Bindings)
		}

		// 3. HEAD omits Content-Length while paired GET carries it.
		headAbsentGetPresent := makeSide(rightTime, smallBody, false, true, nil)
		if res := compareIdentifierAnswers(bothPresentL, headAbsentGetPresent, cfg); res.Equal {
			t.Fatal("HEAD omitting Content-Length while paired GET carries it must fail")
		}
		if res := compareIdentifierAnswers(makeSide(leftTime, smallBody, false, true, nil), headAbsentGetPresent, cfg); res.Equal {
			t.Fatal("both sides having HEAD absent while paired GET carries Content-Length must fail")
		}

		// 4. HEAD carries Content-Length while paired GET omits it.
		headPresentGetAbsent := makeSide(rightTime, largeBody, true, false, []string{"chunked"})
		if res := compareIdentifierAnswers(bothAbsentL, headPresentGetAbsent, cfg); res.Equal {
			t.Fatal("HEAD carrying Content-Length while paired GET omits it must fail")
		}
		if res := compareIdentifierAnswers(makeSide(leftTime, largeBody, true, false, []string{"chunked"}), headPresentGetAbsent, cfg); res.Equal {
			t.Fatal("both sides having HEAD present while paired GET omits Content-Length must fail")
		}

		// B-to-H compares presence: one side present vs the other absent must fail.
		if res := compareIdentifierAnswers(
			makeSide(leftTime, largeBody, true, true, nil),
			makeSide(rightTime, largeBody, false, false, []string{"chunked"}),
			cfg,
		); res.Equal {
			t.Fatal("B-to-H Content-Length presence mismatch between present and absent sides must fail")
		}
	})

	t.Run("snapshot-diff-names-primary-key-and-changed-columns", func(t *testing.T) {
		moment := `"2026-12-13T19:40:47.398Z"`
		before := identifierEffectSnapshot{
			Tables: map[string]string{"events": "before"}, Counts: map[string]int{"events": 1},
			Rows: map[string]identifierSnapshotTable{
				"events": {PrimaryKey: []string{"id"}, Rows: map[string]map[string]json.RawMessage{
					`{"id":41}`: {"id": json.RawMessage(`41`), "published_at": json.RawMessage(`null`), "attempt_count": json.RawMessage(`0`)},
				}},
			},
		}
		after := identifierEffectSnapshot{
			Tables: map[string]string{"events": "after"}, Counts: map[string]int{"events": 1},
			Rows: map[string]identifierSnapshotTable{
				"events": {PrimaryKey: []string{"id"}, Rows: map[string]map[string]json.RawMessage{
					`{"id":41}`: {"id": json.RawMessage(`41`), "published_at": json.RawMessage(moment), "attempt_count": json.RawMessage(`1`)},
				}},
			},
		}
		diff := strings.Join(identifierSnapshotTableDiffs(before, after, nil), "\n")
		for _, want := range []string{"table events", "pk={id=41}", "column=published_at", "before=null", "after=" + moment, "column=attempt_count", "before=0", "after=1"} {
			if !strings.Contains(diff, want) {
				t.Fatalf("snapshot diff missing %q: %s", want, diff)
			}
		}
		before.Rows["events"].Rows[`{"id":41}`]["payload"] = json.RawMessage(`"` + strings.Repeat("PRIVATE", 30) + `"`)
		after.Rows["events"].Rows[`{"id":41}`]["payload"] = json.RawMessage(`"changed"`)
		diff = strings.Join(identifierSnapshotTableDiffs(before, after, nil), "\n")
		if !strings.Contains(diff, "column=payload") || !strings.Contains(diff, "sha256=") || strings.Contains(diff, "PRIVATE") {
			t.Fatalf("snapshot diff must identify changed payloads by digest: %s", diff)
		}
	})

	t.Run("snapshot-probe-diff-names-stream-sequence-and-subject", func(t *testing.T) {
		before := identifierEffectSnapshot{Probes: map[string]int64{"nats_stream_head": 41, "github_requests": 0}}
		var lookedUp []uint64
		after := identifierEffectSnapshot{
			Probes:     map[string]int64{"nats_stream_head": 44, "github_requests": 1},
			StreamName: "ENVOY_NOTIFICATIONS",
			StreamSubjectAt: func(seq uint64) (string, error) {
				lookedUp = append(lookedUp, seq)
				switch seq {
				case 42:
					return "notifications.legion.wake", nil
				case 43:
					return "notifications.dispatch.project.IDRF.architecture.synced", nil
				default:
					return "", fmt.Errorf("PRIVATE payload must never be printed")
				}
			},
			GitHubCalls: []identifierSnapshotGitHubCall{{Method: "GET", Path: "/app/hook/deliveries", Status: 404}},
		}
		diff := strings.Join(identifierSnapshotProbeDiffs(before, after, nil), "\n")
		for _, want := range []string{
			"probe nats_stream_head changed: before=41 after=44",
			`stream="ENVOY_NOTIFICATIONS" seq=42 subject="notifications.legion.wake"`,
			`stream="ENVOY_NOTIFICATIONS" seq=43 subject="notifications.dispatch.project.IDRF.architecture.synced"`,
			`stream="ENVOY_NOTIFICATIONS" seq=44 subject=<unavailable>`,
			`method="GET" path="/app/hook/deliveries" status=404`,
		} {
			if !strings.Contains(diff, want) {
				t.Fatalf("probe diff missing %q: %s", want, diff)
			}
		}
		if !slices.Equal(lookedUp, []uint64{42, 43, 44}) || strings.Contains(diff, "PRIVATE") {
			t.Fatalf("probe diff must read only appended subjects, never message payloads or lookup errors: lookups=%v diff=%s", lookedUp, diff)
		}
		if diff := identifierSnapshotProbeDiffs(before, after, map[string]bool{"nats_stream_head": true, "github_requests": true}); len(diff) != 0 {
			t.Fatalf("permitted case effects must not be reported: %v", diff)
		}
	})

	t.Run("derived-etag-checks-exact-recomputation-for-body-and-list-etags", func(t *testing.T) {
		lt := baseTime.Add(120 * time.Millisecond)
		rt := baseTime.Add(340 * time.Millisecond)
		leftBody := fmt.Sprintf("{\"created_at\":%q}\n", lt.Format(time.RFC3339Nano))
		rightBody := fmt.Sprintf("{\"created_at\":%q}\n", rt.Format(time.RFC3339Nano))
		left := makeObs(leftBody, leftTime, nil)
		right := makeObs(rightBody, rightTime, nil)
		left.Header.Set("ETag", computeBodyETag([]byte(leftBody)))
		right.Header.Set("ETag", computeBodyETag([]byte(rightBody)))
		cfg := identifierComparisonConfig{
			Mode: compareBToH,
			TimestampPaths: map[string]identifierTimestampBinding{
				"$.created_at": {SourceColumn: "issues.created_at", LeftExpected: lt, RightExpected: rt},
			},
		}
		res := compareIdentifierAnswers(left, right, cfg)
		if !res.Equal {
			t.Fatalf("body-derived ETags over bound bodies must pass: %v", res.Differences)
		}
		if !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "header:Etag" && b.Kind == "derived-etag"
		}) {
			t.Fatal("derived ETag must be audited")
		}

		// Arbitrary well-formed ETag must fail.
		badRight := makeObs(rightBody, rightTime, nil)
		badRight.Header.Set("ETag", `"deadbeef"`)
		if res := compareIdentifierAnswers(left, badRight, cfg); res.Equal {
			t.Fatal("arbitrary well-formed ETag not matching exact recomputation must fail")
		}

		// Exact listETag recomputation across different BuildCommits (GET or HEAD) passes only when matching.
		leftList := makeObs(leftBody, leftTime, nil)
		rightList := makeObs(rightBody, rightTime, nil)
		leftList.BuildCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		rightList.BuildCommit = "hhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhh"
		prefix := []byte("version=v2\nissue=IDRF-1\ncreated=100\nfilter=\nwatermark=1\nlast_seq=1\nlimit=50\noffset=0\n")
		leftList.Header.Set("ETag", computeListETag(prefix, false, 9, leftList.BuildCommit))
		rightList.Header.Set("ETag", computeListETag(prefix, false, 9, rightList.BuildCommit))
		listCfg := cfg
		listCfg.DeriveETag = func(l, r identifierObservedAnswer) (string, string, string) {
			return computeListETag(prefix, false, 9, l.BuildCommit), computeListETag(prefix, false, 9, r.BuildCommit), "listETag"
		}
		if res := compareIdentifierAnswers(leftList, rightList, listCfg); !res.Equal {
			t.Fatalf("exact listETag recomputation across commits must pass: %v", res.Differences)
		}
		rightList.Header.Set("ETag", computeListETag(prefix, false, 9, leftList.BuildCommit))
		if res := compareIdentifierAnswers(leftList, rightList, listCfg); res.Equal {
			t.Fatal("listETag recomputed with wrong build commit must fail")
		}
	})

	t.Run("content-length-and-absent-header-rules-fail-on-mismatch", func(t *testing.T) {
		body := `{"key":"KAAA-1"}` + "\n"
		left := makeObs(body, leftTime, nil)
		right := makeObs(body, rightTime, nil)
		right.Header.Set("Content-Length", strconv.Itoa(len(body)-1))

		res := compareIdentifierAnswers(left, right, identifierComparisonConfig{Mode: compareBToH})
		if res.Equal {
			t.Fatal("Content-Length not matching sent bytes must fail")
		}

		rightAbsent := makeObs(body, rightTime, nil)
		rightAbsent.Header.Del("Content-Length")
		resAbsent := compareIdentifierAnswers(left, rightAbsent, identifierComparisonConfig{Mode: compareBToH})
		if resAbsent.Equal {
			t.Fatal("absent Content-Length vs present Content-Length must fail")
		}
	})

	t.Run("non-bijective-id-binding-is-refused", func(t *testing.T) {
		binder := newIdentifierIDBinder()
		if err := binder.BindPair("id-a", "id-1", "issues.id"); err != nil {
			t.Fatal(err)
		}
		if err := binder.BindPair("id-b", "id-1", "issues.id"); err == nil {
			t.Fatal("duplicate right ID mapping must be refused")
		}
	})

	t.Run("layered-scanner-catches-raw-json-quoted-log-and-fully-percent-encoded-link", func(t *testing.T) {
		tok := identifierSideTokenPair{
			FieldID: "session_id",
			Left:    "SIDELEFTTOKENA",
			Right:   "SIDERIGHTTOKENB",
		}
		cfg := identifierLeakScanConfig{
			CaseID: "scanner-controls",
			Tokens: []identifierSideTokenPair{tok},
		}

		// Control 1: %q-quoted lone-CR slot raw in JSON refusal body.
		quotedSlot := strconv.Quote(tok.Left + "\r" + tok.Right)
		refusalBody, err := json.Marshal(map[string]string{
			"code":  "FOLLOWER_INPUT",
			"error": "session " + quotedSlot + " is invalid",
		})
		if err != nil {
			t.Fatal(err)
		}
		if findings := scanRefusalBody(refusalBody, cfg); len(findings) == 0 {
			t.Fatal("scanner must catch a Go-quoted lone-CR slot inside JSON refusal body")
		}

		// Control 2: %q-quoted lone-CR slot raw in a slog log attribute.
		logLine := fmt.Sprintf(`time=2026-12-13T17:20:02.000Z level=WARN msg="dispatch: refusal" detail=%s`, strconv.Quote("bad "+quotedSlot))
		if findings := scanDispatchLogLines([]string{logLine}, cfg); len(findings) == 0 {
			t.Fatal("scanner must catch a Go-quoted lone-CR slot inside a log attribute")
		}

		// Control 3: fully percent-encoded successor Link header (every byte of both side tokens encoded).
		encodedLink := "</api/v2/asks/1/followers/" + percentEncodeEveryByte(tok.Left+"\r"+tok.Right) + `>; rel="successor-version"`
		if findings := scanRefusalHeaders(http.Header{"Link": {encodedLink}}, cfg); len(findings) == 0 {
			t.Fatal("scanner must catch a fully percent-encoded successor Link header")
		}

		// Control 4: named structured-member exception is exempt ONLY at its exact JSON path
		// when matching caller's read digest.
		legacyVal := tok.Left + "\r" + tok.Right
		exceptBody, err := json.Marshal(map[string]any{
			"code":  "ISSUE_CLAIMED",
			"error": "issue is already claimed by another session",
			"claim": map[string]any{
				"actor": map[string]any{
					"kind": "session",
					"id":   legacyVal,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		cfgWithException := identifierLeakScanConfig{
			CaseID: "scanner-exception",
			Tokens: []identifierSideTokenPair{tok},
			StructuredExceptions: []identifierStructuredException{
				{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString(legacyVal)},
			},
		}
		if findings := scanRefusalBody(exceptBody, cfgWithException); len(findings) != 0 {
			t.Fatalf("named structured exception matching caller read digest should pass, got: %s", formatLeakFindingsSummary(findings))
		}
		cfgWrongDigest := cfgWithException
		cfgWrongDigest.StructuredExceptions = []identifierStructuredException{
			{JSONPath: "$.claim.actor.id", CallerReadSHA: sha256HexString("wrong-value")},
		}
		if findings := scanRefusalBody(exceptBody, cfgWrongDigest); len(findings) == 0 {
			t.Fatal("structured exception with mismatched caller-read digest must fail")
		}

		// Evidence summary prints no protected side token.
		summary := formatLeakFindingsSummary(scanRefusalHeaders(http.Header{"Link": {encodedLink}}, cfg))
		if strings.Contains(summary, tok.Left) || strings.Contains(summary, tok.Right) {
			t.Fatalf("leak summary must never print side tokens: %s", summary)
		}
	})
}
