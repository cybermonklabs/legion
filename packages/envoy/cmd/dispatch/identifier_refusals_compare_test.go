package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"math/big"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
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
	// keys holds, by kind (a table and its integer key column, "post_body_history.id"), each pair
	// of that key that row pairing bound (identifierBindRowIdentity). Each table draws such numbers
	// from a sequence of its own, so one number can name a row of one table on the left and a row
	// of another table on the right, which the value maps above, one pair per value, cannot hold
	// at once.
	keys map[string]*identifierKeyPairs
}

// identifierKeyPairs is one kind's integer key pairs, one to one.
type identifierKeyPairs struct {
	leftToRight map[string]string
	rightToLeft map[string]string
}

func newIdentifierIDBinder() *identifierIDBinder {
	return &identifierIDBinder{
		leftToRight: map[string]string{},
		rightToLeft: map[string]string{},
		leftSource:  map[string]string{},
		rightSource: map[string]string{},
		keys:        map[string]*identifierKeyPairs{},
	}
}

// keyFree reports whether left may pair with right as kind's key: no pair of that kind, among the
// key pairs or among the values a source of that kind bound, holds either number with another.
func (b *identifierIDBinder) keyFree(kind, left, right string) bool {
	if r, ok := b.leftToRight[left]; ok && r != right && identifierIDKind(b.leftSource[left]) == kind {
		return false
	}
	if l, ok := b.rightToLeft[right]; ok && l != left && identifierIDKind(b.rightSource[right]) == kind {
		return false
	}
	pairs := b.keys[kind]
	if pairs == nil {
		return true
	}
	r, lHeld := pairs.leftToRight[left]
	l, rHeld := pairs.rightToLeft[right]
	return lHeld && rHeld && r == right && l == left || !lHeld && !rHeld
}

// bindKey records left to right among kind's key pairs, which must be free for it (keyFree), and
// reports whether the pair is new.
func (b *identifierIDBinder) bindKey(kind, left, right string) bool {
	pairs := b.keys[kind]
	if pairs == nil {
		pairs = &identifierKeyPairs{leftToRight: map[string]string{}, rightToLeft: map[string]string{}}
		b.keys[kind] = pairs
	}
	if _, held := pairs.leftToRight[left]; held {
		return false
	}
	pairs.leftToRight[left], pairs.rightToLeft[right] = right, left
	return true
}

// keyPairFor is the right value of a key pair whose left value is left, an integer under member of
// a row of table, where member holds an id of the pair's kind (identifierMemberHoldsIDKind): the
// kind's own key column, or a column that references that table's id. It answers the kind too.
func (b *identifierIDBinder) keyPairFor(table, member, left string) (string, string, bool) {
	if b == nil || len(b.keys) == 0 || !identifierDecimalInteger(left) {
		return "", "", false
	}
	for _, kind := range slices.Sorted(maps.Keys(b.keys)) {
		if right, held := b.keys[kind].leftToRight[left]; held && identifierMemberHoldsIDKind(table, member, kind) {
			return right, kind, true
		}
	}
	return "", "", false
}

// keyRightFor reports whether right, an integer under member of a row of table, is the right value
// of a key pair of a kind member holds (keyPairFor).
func (b *identifierIDBinder) keyRightFor(table, member, right string) bool {
	if b == nil || !identifierDecimalInteger(right) {
		return false
	}
	for kind, pairs := range b.keys {
		if _, held := pairs.rightToLeft[right]; held && identifierMemberHoldsIDKind(table, member, kind) {
			return true
		}
	}
	return false
}

// keyMatch reports whether kind's key pairs hold left to right.
func (b *identifierIDBinder) keyMatch(kind, left, right string) bool {
	if b == nil || b.keys[kind] == nil {
		return false
	}
	r, held := b.keys[kind].leftToRight[left]
	return held && r == right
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
	// Mapped names a value of the closed map of generated clock values
	// (identifierMappedClockPaths). It binds only through each side's own witness of the
	// operation that generated it, never through a window, a source column or an exact comparison.
	Mapped       *identifierMappedClock
	LeftWitness  *identifierClockWitness
	RightWitness *identifierClockWitness
	// Derived binds a value derived by an exact rule from witnessed clock samples
	// or from bytes of the same capture (identifier_refusals_clock_derived_test.go), in place of
	// every other binding of its path; permit is the R4 rule of the same path, nil where none.
	Derived func(path string, left, right any, permit func(left, right any) error, res *identifierComparisonResult)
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
	RequestEffects         *identifierRequestEffectDelta
	// BuiltCommit is the commit the harness built the answering stack's binary from
	// (identifierRoleInput.DispatchCommit), which BuildCommit, the stack's /healthz commit, must be.
	BuiltCommit string
	// Clocks is each mapped clock value of the answer, by JSON path, with this side's witness of
	// the operation that generated it.
	Clocks map[string]identifierClockValue
	// Exchange is the HTTP exchange the answer came back on, where its observer recorded it, so its
	// framing can be derived from its own bytes (identifierExchangedGETFraming).
	Exchange *identifierWitnessedExchange
	// Sent is the request this side sent for the answer, which the request_digest its keyed write
	// stored is recomputed from (identifierRequestDigest); nil where the harness kept none.
	Sent *identifierSentRequest
}

// identifierSentRequest is a request as its side sent it: the method, the route pattern the server
// mounts it on (an api route's Pattern, with no method), the escaped path without its query, the
// raw query, the Content-Type header and the body bytes.
type identifierSentRequest struct {
	Method, Pattern, Path, RawQuery, ContentType string
	Body                                         []byte
}

type identifierEffectSnapshot struct {
	Tables          map[string]string                    `json:"tables"`
	Counts          map[string]int                       `json:"counts"`
	Probes          map[string]int64                     `json:"probes"`
	Rows            map[string]identifierSnapshotTable   `json:"-"`
	StreamName      string                               `json:"-"`
	StreamSubjectAt func(uint64) (string, error)         `json:"-"`
	GitHubCalls     []identifierSnapshotGitHubCall       `json:"-"`
	Calls           map[string][]map[string]any          `json:"-"`
	StreamMessageAt func(uint64) (map[string]any, error) `json:"-"`
	// At is when the snapshot began to be read: a before snapshot's At precedes each write the
	// request makes, and an after snapshot's follows each.
	At time.Time `json:"-"`
	// Unlisted is the fingerprint of every table of schema public outside the snapshot's compared
	// set (Tables), by name, which identifierTableGuard holds unchanged; nil where no database was
	// read.
	Unlisted map[string]identifierTableFingerprint `json:"-"`
	// Partitions is, by project key, the meaning vector partition each project of the database maps
	// to and whether the catalog holds it attached, read after Unlisted (readProjectPartitions), by
	// which the table guard admits the partition of a window's own new project
	// (identifierProjectWindowPartition); nil where the database has no table meaning_vectors.
	Partitions map[string]identifierProjectPartition `json:"-"`
	// RenderStamps is, by the snapshot key of an artifact_versions row (identifierSnapshotRowKey),
	// the text of the xmin of the head doc_updates row the row's doc_update_row names, read beside
	// the row (docs.RenderStampValues), so doc_update_row is held to its own side's head row.
	RenderStamps map[string]string `json:"-"`
	// XactStart and XactEnd are the database's pg_current_snapshot() as the snapshot began and as it
	// ended to be read: a transaction id or snapshot a request's window wrote lies after its before
	// snapshot's XactEnd and no later than its after snapshot's XactStart (identifierXactWindow).
	XactStart, XactEnd string `json:"-"`
	// FillToken is search_text_versions_fill.token, the keyword fill's cursor row's token, read
	// beside the search_text_versions_spec rows the snapshot reads, "" where it reads none.
	FillToken string `json:"-"`
	// OwnerSeqs is, by owner as identifierEventOwner names it, the last_seq of each owner an events
	// row the snapshot reads names, where the snapshot reads no rows of the owner's table, read by the
	// owner's key after the rows (identifierReadOwnerSeqs).
	OwnerSeqs map[string]int64 `json:"-"`
	// DocRows is the rows a document compaction writes, read after Unlisted
	// (readIdentifierDocRows), by which the table guard names a compaction that wrote between two
	// snapshots (identifierCompactionLandings); nil where none were read.
	DocRows *identifierDocRows `json:"-"`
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

// identifierSnapshotTableDiffs names each compared table that changed between before and after,
// but those allowed names, and then each finding of the table guard (identifierTableGuard), which
// allowed does not lift.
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
	diffs = append(diffs, identifierTableGuard(before, after)...)
	slices.Sort(diffs)
	return diffs
}

func identifierSnapshotRowKey(primaryKey []string, row map[string]json.RawMessage) (string, error) {
	if len(primaryKey) == 0 {
		decoded := make(map[string]any, len(row))
		for column, raw := range row {
			value, err := decodeStrictJSON(raw)
			if err != nil {
				return "", fmt.Errorf("decode column %s of a keyless row: %w", column, err)
			}
			decoded[column] = value
		}
		return identifierKeylessRowKey(decoded)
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

// identifierKeylessRowKey is the key of a row of a table with no primary key: the SHA-256 of the
// row's decoded columns, the image a request-effect delta keeps, so a comparison recomputes it from
// that side's own row (identifierEffectContext.keylessKeys).
func identifierKeylessRowKey(row map[string]any) (string, error) {
	encoded, err := json.Marshal(row)
	if err != nil {
		return "", err
	}
	return sha256HexString(string(encoded)), nil
}

// identifierKeylessKey reports whether key is the key of a row of a table with no primary key:
// sixty-four hex digits, where a keyed row's key names its columns.
func identifierKeylessKey(key string) bool {
	return len(key) == 64 && strings.Trim(key, "0123456789abcdef") == ""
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

type identifierCompatHeaderCheck func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) (handled bool)

// identifierCompatibilityRule models an approved positive W-to-B contract (WB-1..WB-8).
type identifierCompatibilityRule struct {
	ID                     string
	Version                string
	ExpectWriteRecipients  *expectedWriteRecipients
	AllowPreferenceApplied string
	AllowCanonicalEnvelope bool
	AllowProfileNull       bool
	AllowStatusChange      *struct{ LeftStatus, RightStatus int }
	AllowBodyTransform     func(left, right any, audit *[]identifierBindingRecord) (handled bool, err error)
	WireCheck              func(left, right identifierObservedAnswer, res *identifierComparisonResult) error
	HeaderChecks           map[string]identifierCompatHeaderCheck
	UnwrapBody             func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (newLeft, newRight any, done bool, err error)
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

// identifierR4Permission authorizes an exact R4 transformation at a JSON path.
type identifierR4Permission struct {
	RuleID string
	Path   string
	Check  func(left, right any) error
	// Member, on a permission at a stored answer's bytes, is the JSON path in the answer of the one
	// string the permission lets differ: Check gets B's and H's strings there, and the bytes around
	// it compare as any stored answer's do (compareR4StoredMember).
	Member string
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
	Effects           identifierEffectConfig
	scopedCompat      []scopedCompatRule
	effect            *identifierEffectContext
	// r4TablePerms is, by table, the R4 table permissions of the R4 comparison an answer belongs to,
	// which its request-effect rows take as that comparison's own tables take them.
	r4TablePerms map[string]map[string]identifierR4Permission
	// r4EffectCopies is the R4 comparison's effect-call permissions of this answer, which its
	// request effects' calls take (identifierEffectContext.r4Copies).
	r4EffectCopies []identifierR4EffectCopy
	// storedMember is, while a stored answer's bytes are compared under a permission of one of its
	// members (compareR4StoredMember), the member's name and B's and H's strings there, which the
	// permission verified.
	storedMember [3]string
	// ownAttempts is each write_recipients attempt member the two answers give differently that
	// each side's own delivery row explains (identifierOwnDeliveryConfig), which a stored copy of
	// the answer takes as the answer does (identifierEffectContext.ownAttempt, ownAttemptToken).
	ownAttempts []identifierOwnAttemptValue
	// EffectPasses is the reconcile pass each side witnessed inside this answer's window, left
	// first (identifierDerivedConfig), through which every pass time the window's calls and its
	// rows' images after it print binds as the observed rows bind theirs
	// (identifierEffectContext.bindPassRow, bindPassCall). EffectPriorPasses is, on each side, the
	// earlier pass whose writes the rows' images before the window hold, by table, under "" for
	// every table it does not name; those images' times bind through it.
	EffectPasses      [2]*identifierReconcilePass
	EffectPriorPasses [2]map[string]*identifierReconcilePass
	// RateLimitWaits is, left first, the wait each side's GitHub stand-in named in Retry-After for
	// every rate limit this answer's window records, which each limit's end binds through on its
	// side (identifierEffectContext.bindRateLimitUntil); a zero wait binds no end.
	RateLimitWaits [2]time.Duration
}

// identifierR4EffectCopy is an effect-call permission (r4EffectCopyPermission) as an answer's
// request-effect comparison takes it: Stored reads each side's stored value the call's value
// copies, through the comparison's binder, and Check verifies the case's rule from B's value to
// H's.
type identifierR4EffectCopy struct {
	RuleID string
	At     r4Location
	Stored func(binder *identifierIDBinder) (left, right any, err error)
	Check  func(left, right any) error
}

// identifierEffectConfig is how a comparison binds the request effects its answers carry
// (compareIdentifierRequestEffects): compatibility list v1's clauses for stored rows, the calls
// whose order the producer does not fix, and the keys each signed credential is verified by. The
// listener interests reads a list entry explains follow from the comparison's own compatibility
// rules (identifierInterestReadsEntry).
type identifierEffectConfig struct {
	TableCompat     []r4TableCompatibilityRule
	ConcurrentCalls []identifierConcurrentCalls
	// TokenKeys verifies a JSON Web Token a call carries, by its issuer and key id
	// (identifierTokenKeyName).
	TokenKeys map[string]*rsa.PublicKey
	// S3Secret is the secret access key each stack signs its blob calls with.
	S3Secret string
}

// identifierConcurrentCalls names calls of one log that a producer makes at once, so their order
// is not part of what it does: each side's run of them is compared as a set. Source cites the code
// that makes them. Query, where set, is a query member each named call carries. Apart names calls
// one goroutine makes in order while another makes, in order, the calls of the kinds Beside names,
// or with BesideRest every call whose escaped path is none of the named calls' paths: the two
// sequences are compared each in its order, their interleaving is not part of what the producer
// does, and a call of the log neither names is one the cited code does not make. Sequence, where
// set, names the Apart goroutine's calls in place of Method and PathPrefix, each by its identity in
// the one order the cited code sends them: the goroutine's run takes each later one after those
// before it, once, and after a call of each Shared identity. Shared names calls both goroutines
// send alike, which no front tells apart: they are taken out of both sequences and compared as a
// group of their own, by count and content in their order. Pass names the other goroutine's calls
// on the named paths, which go in its sequence. Mint, where set, is the call that mints the token
// the log's other calls carry, which either goroutine can send, at most once each
// (identifierPairMints). Launched applies the spec only to the calls of a window that launched
// exactly one process (identifierRequestEffectDelta.Launched); elsewhere the log's calls keep their
// one order. SameKinds applies the spec only where the two sides' logs hold the same calls by kind
// and count (identifierSameCallKinds); elsewhere both logs keep their one order, so a call one
// side lacks is named where it falls rather than the other calls being ordered around the gap.
type identifierConcurrentCalls struct {
	Log        string
	Method     string
	PathPrefix string
	Query      string
	Apart      bool
	Beside     []identifierCallKind
	BesideRest bool
	Sequence   []identifierCallIdentity
	Shared     []identifierCallIdentity
	Pass       []identifierCallIdentity
	Mint       identifierCallIdentity
	Launched   bool
	SameKinds  bool
	Source     string
}

// identifierCallKind is a kind of call by its method and the prefix of its escaped path.
type identifierCallKind struct {
	Method, PathPrefix string
}

// identifierCallIdentity is a call by its method, its escaped path, in which a * segment stands for
// any one segment, and its whole raw query.
type identifierCallIdentity struct {
	Method, Path, Query string
}

// onPath reports whether call's escaped path is the identity's.
func (c identifierCallIdentity) onPath(call map[string]any) bool {
	path, _ := call["escaped_path"].(string)
	want, got := strings.Split(c.Path, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] != got[i] && (want[i] != "*" || got[i] == "") {
			return false
		}
	}
	return true
}

// matches reports whether call is of the identity: its method, escaped path and raw query.
func (c identifierCallIdentity) matches(call map[string]any) bool {
	query, _ := identifierEffectBytes(call["raw_query"])
	return c.Path != "" && call["method"] == c.Method && c.onPath(call) && string(query) == c.Query
}

func (c identifierConcurrentCalls) equal(o identifierConcurrentCalls) bool {
	return c.Log == o.Log && c.Method == o.Method && c.PathPrefix == o.PathPrefix && c.Query == o.Query &&
		c.Apart == o.Apart && slices.Equal(c.Beside, o.Beside) && c.BesideRest == o.BesideRest &&
		slices.Equal(c.Sequence, o.Sequence) && slices.Equal(c.Shared, o.Shared) && slices.Equal(c.Pass, o.Pass) &&
		c.Mint == o.Mint && c.Launched == o.Launched && c.SameKinds == o.SameKinds && c.Source == o.Source
}

// identifierRankIn is the index in identities of the first identity call is of, -1 where it is of
// none.
func identifierRankIn(identities []identifierCallIdentity, call map[string]any) int {
	return slices.IndexFunc(identities, func(identity identifierCallIdentity) bool { return identity.matches(call) })
}

type identifierComparisonResult struct {
	Equal           bool                      `json:"equal"`
	Mode            identifierComparisonMode  `json:"mode"`
	CompatList      string                    `json:"compat_list,omitempty"`
	Bindings        []identifierBindingRecord `json:"bindings"`
	Differences     []string                  `json:"differences"`
	facts           []identifierDifferenceFact
	uncomparedAreas []string
	unexaminedAreas []identifierEffectCaptureFailure
	// unexaminedDiffered counts the leading unexaminedAreas already made differences
	// (identifierUnexaminedDifferences).
	unexaminedDiffered int
	privateEffects     [2]*identifierRequestEffectDelta
	privateAnswers     identifierAnswerSides
}

// identifierAnswerSides is what a comparison compared, kept for the private answer store
// (identifierPrivateAnswerStore): each side's role and its answers by name.
type identifierAnswerSides struct {
	Roles   [2]string
	Answers [2]map[string]identifierObservedAnswer
}

// identifierModeRoles is the two builds each comparison mode compares, left first.
var identifierModeRoles = map[identifierComparisonMode][2]string{
	compareWToB: {"W", "B"},
	compareBToH: {"B", "H"},
	compareWToH: {"W", "H"},
}

func compareIdentifierAnswers(left, right identifierObservedAnswer, cfg identifierComparisonConfig) identifierComparisonResult {
	res := compareIdentifierAnswersUnrecorded(left, right, cfg)
	identifierInventoryObserve("answers", &res)
	identifierUnexaminedDifferences(&res)
	return res
}

// identifierUnexaminedDifferences makes each effect capture of res that failed, recorded as an
// unexamined area, a difference of its own: an effect nobody examined is no evidence that the two
// sides agree. A dimension the harness never collects (identifierNotCollected) is no failure, so it
// stays an uncompared area alone. Each failure becomes a difference once, so the inventory can
// record the failures it knows of before the caller adds the rest.
func identifierUnexaminedDifferences(res *identifierComparisonResult) {
	for _, f := range res.unexaminedAreas[res.unexaminedDiffered:] {
		if f.Stage == identifierNotCollected {
			continue
		}
		side := f.Side
		if side == "" {
			side = "neither side"
		}
		fact := identifierDifferenceFact{
			Kind: "unexamined-effect", Location: "effect:" + f.Area,
			Detail: f.Stage + " failed on " + side + ", so the effect was not examined",
		}
		switch {
		case f.Side == "":
		case f.right:
			fact.Right = identifierFactGenerated(f.ErrorSHA256)
		default:
			fact.Left = identifierFactGenerated(f.ErrorSHA256)
		}
		res.differ(fmt.Sprintf("%s: %s failed on %s (error sha256 %s), so the effect was not examined", fact.Location, f.Stage, side, f.ErrorSHA256), fact)
		res.Equal = false
	}
	res.unexaminedDiffered = len(res.unexaminedAreas)
}

// compareIdentifierAnswersUnrecorded is the comparison itself; a nested comparison (a paired GET,
// an R4 observation's answer) is recorded by the comparison that holds it.
func compareIdentifierAnswersUnrecorded(left, right identifierObservedAnswer, cfg identifierComparisonConfig) identifierComparisonResult {
	defer identifierMarkCompare()()
	res := identifierComparisonResult{
		Mode:            cfg.Mode,
		uncomparedAreas: identifierAnswerUncomparedAreas(left, right),
		privateAnswers: identifierAnswerSides{
			Roles:   identifierModeRoles[cfg.Mode],
			Answers: [2]map[string]identifierObservedAnswer{{"answer": left}, {"answer": right}},
		},
	}
	if cfg.Mode == compareWToB || cfg.Mode == compareWToH {
		res.CompatList = wToBCompatibilityListV1Version
	}

	// B-to-H must never accept W-to-B compatibility-list exclusions.
	if cfg.Mode == compareBToH && (len(cfg.CompatRules) > 0 || len(cfg.Effects.TableCompat) > 0) {
		res.Differences = append(res.Differences, "b-to-h comparison forbids w-to-b compatibility rules")
		return res
	}
	for _, rule := range cfg.CompatRules {
		if rule.Version != wToBCompatibilityListV1Version {
			res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s has unapproved version %q, want %q", rule.ID, rule.Version, wToBCompatibilityListV1Version))
		}
	}
	for _, rule := range cfg.CompatRules {
		if rule.WireCheck != nil {
			if err := rule.WireCheck(left, right, &res); err != nil {
				res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s wire check failed: %v", rule.ID, err))
			}
		}
	}
	cfg = identifierWitnessedClockConfig(left, right, cfg, &res)
	cfg = identifierOwnDeliveryConfig(left, right, cfg)
	cfg = identifierStoredErrorConfig(left, right, cfg)
	compareStatus(left, right, cfg, &res)
	var framing identifierDerivedFraming
	pairedGETEqual := false
	if strings.EqualFold(left.Method, http.MethodHead) || strings.EqualFold(right.Method, http.MethodHead) {
		pairedGETEqual, framing.head = verifyPairedGETs(left, right, cfg, &res)
	}
	getsGoverned := verifyExchangedGETFramings(left, right, &res)
	bodyDifferences := len(res.Differences)
	compareBodies(left, right, cfg, &res)
	bodyEqual := len(res.Differences) == bodyDifferences
	// A framing difference is only the bodies' own where those bodies compare equal.
	framing.get = getsGoverned && bodyEqual
	compareHeaders(left, right, cfg, bodyEqual, pairedGETEqual, framing, &res)
	compareStorageSnapshots(left.Storage, right.Storage, cfg, &res)
	compareEffectCounters(left.Effects, right.Effects, &res)
	compareIdentifierRequestEffects(left, right, cfg, &res)

	res.Equal = len(res.Differences) == 0
	return res
}

// A nil snapshot means the caller did not observe that area. An explicitly supplied empty map
// observes an empty set, so it can be compared without claiming unobserved effects are absent.
func identifierAnswerUncomparedAreas(left, right identifierObservedAnswer) []string {
	if identifierRequestEffectsObserved(left.RequestEffects) && identifierRequestEffectsObserved(right.RequestEffects) {
		areas := append([]string{"logs"}, identifierUnexaminedEffectDimensions(left.RequestEffects)...)
		areas = append(areas, identifierUnexaminedEffectDimensions(right.RequestEffects)...)
		slices.Sort(areas)
		return slices.Compact(areas)
	}
	areas := []string{"logs", "probes", "tables"}
	if left.Storage == nil || right.Storage == nil {
		areas = append(areas, "storage")
	}
	if left.Effects == nil || right.Effects == nil {
		areas = append(areas, "effects")
	}
	slices.Sort(areas)
	return areas
}

func identifierR4UncomparedAreas(left, right r4Observation) []string {
	missing := map[string]bool{}
	if left.Tables == nil || right.Tables == nil {
		missing["tables"] = true
	}
	if left.Logs == nil || right.Logs == nil {
		missing["logs"] = true
	}
	if left.Probes == nil || right.Probes == nil {
		missing["probes"] = true
	}
	names := sortedMapKeys(left.Answers, right.Answers)
	if len(names) == 0 {
		for _, area := range []string{"status", "headers", "body", "storage", "effects"} {
			missing[area] = true
		}
	}
	for _, name := range names {
		l, lok := left.Answers[name]
		r, rok := right.Answers[name]
		if !lok || !rok {
			for _, area := range []string{"status", "headers", "body", "storage", "effects"} {
				missing[area] = true
			}
			continue
		}
		if l.Storage == nil || r.Storage == nil {
			missing["storage"] = true
		}
		if l.Effects == nil || r.Effects == nil {
			missing["effects"] = true
		}
	}
	return slices.Sorted(maps.Keys(missing))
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
	res.differ(fmt.Sprintf("status mismatch: left=%d right=%d", left.Status, right.Status), identifierDifferenceFact{
		Kind: "status", Location: "status", Detail: "status mismatch",
		Left: identifierFactOf(left.Status), Right: identifierFactOf(right.Status),
	})
}

func compareHeaders(left, right identifierObservedAnswer, cfg identifierComparisonConfig, bodyEqual, pairedGETEqual bool, framing identifierDerivedFraming, res *identifierComparisonResult) {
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
	headerOwners := map[string][]struct {
		id string
		fn identifierCompatHeaderCheck
	}{}
	allowPrefApplied := ""
	allowEnvelope := false
	for _, rule := range cfg.CompatRules {
		if rule.AllowPreferenceApplied != "" {
			allowPrefApplied = rule.AllowPreferenceApplied
		}
		if rule.AllowCanonicalEnvelope {
			allowEnvelope = true
		}
		for hdr, fn := range rule.HeaderChecks {
			canon := http.CanonicalHeaderKey(hdr)
			headerOwners[canon] = append(headerOwners[canon], struct {
				id string
				fn identifierCompatHeaderCheck
			}{id: rule.ID, fn: fn})
			allKeys[canon] = struct{}{}
		}
	}
	keys = keys[:0]
	for k := range allKeys {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	if !framing.get && !slices.Equal(left.TransferEncoding, right.TransferEncoding) {
		res.differ(fmt.Sprintf("Transfer-Encoding mismatch: left=%v right=%v", left.TransferEncoding, right.TransferEncoding), identifierDifferenceFact{
			Kind: "header", Location: "header:Transfer-Encoding", Detail: "Transfer-Encoding mismatch",
			Left:  identifierFactPresence(len(left.TransferEncoding) > 0, left.TransferEncoding),
			Right: identifierFactPresence(len(right.TransferEncoding) > 0, right.TransferEncoding),
		})
	}
	r4Headers := map[string]identifierR4Permission{}
	for _, perm := range cfg.R4Permissions {
		if strings.HasPrefix(perm.Path, "header:") {
			r4Headers[perm.Path] = perm
		}
	}
	for _, key := range keys {
		lVals, lPresent := headerValuesCanonical(left.Header, key)
		rVals, rPresent := headerValuesCanonical(right.Header, key)
		path := "header:" + key
		if owners := headerOwners[key]; len(owners) > 0 {
			allHandled := true
			for _, owner := range owners {
				if !owner.fn(lVals, lPresent, rVals, rPresent, res) {
					allHandled = false
				}
			}
			if allHandled {
				continue
			}
		}
		if perm, ok := r4Headers[path]; ok {
			if lPresent && len(lVals) != 1 || rPresent && len(rVals) != 1 {
				res.Differences = append(res.Differences, fmt.Sprintf("%s R4 rule %s requires single header value: left=%d right=%d", path, perm.RuleID, len(lVals), len(rVals)))
				continue
			}
			var lv, rv any
			if lPresent {
				lv = lVals[0]
			}
			if rPresent {
				rv = rVals[0]
			}
			if err := perm.Check(lv, rv); err != nil {
				res.differ(fmt.Sprintf("%s failed R4 rule %s: %v", path, perm.RuleID, err), identifierDifferenceFact{
					Kind: "r4-permission", Location: path, Detail: "failed R4 rule " + perm.RuleID,
					Left: identifierFactPresence(lPresent, lv), Right: identifierFactPresence(rPresent, rv),
				})
			} else {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: path, Kind: "r4-permission", Source: perm.RuleID,
				})
			}
			continue
		}

		switch key {
		case "Date":
			if lPresent != rPresent {
				res.differ(fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent), identifierHeaderFact(path, "presence mismatch", lVals, lPresent, rVals, rPresent))
				continue
			}
			if lPresent {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: path, Kind: "http-date", Source: "request-server-window",
				})
			}
			continue
		case "Content-Length":
			if framing.get || framing.head[0] != nil && framing.head[1] != nil {
				// Each side's Content-Length is bound to what its own bytes, or for a HEAD one of its
				// own candidates, give it.
				continue
			}
			if lPresent != rPresent {
				res.differ(fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent), identifierHeaderFact(path, "presence mismatch", lVals, lPresent, rVals, rPresent))
				continue
			}
			if lPresent {
				if !slices.Equal(lVals, rVals) {
					if strings.EqualFold(left.Method, http.MethodHead) || strings.EqualFold(right.Method, http.MethodHead) {
						if !pairedGETEqual || left.PairedGET == nil || right.PairedGET == nil {
							res.differ(fmt.Sprintf("%s value mismatch on HEAD: left=%v right=%v", path, lVals, rVals), identifierHeaderFact(path, "value mismatch on HEAD", lVals, lPresent, rVals, rPresent))
							continue
						}
						res.Bindings = append(res.Bindings, identifierBindingRecord{
							Path: path, Kind: "derived-head-content-length", Source: "paired-get-comparison-and-exact-get-bytes",
						})
						continue
					}
					if !bodyEqual || len(left.Body) == len(right.Body) {
						res.differ(fmt.Sprintf("%s value mismatch not derived from compared bodies: left=%v right=%v", path, lVals, rVals), identifierHeaderFact(path, "value mismatch not derived from compared bodies", lVals, lPresent, rVals, rPresent))
						continue
					}
					res.Bindings = append(res.Bindings, identifierBindingRecord{
						Path: path, Kind: "derived-content-length", Source: "compared-body-bindings-and-exact-wire-bytes",
					})
				}
			}
			continue
		case "Content-Encoding":
			// A GET's encoding is derived from its own bytes, and a HEAD's whose candidates fall on
			// both sides of the compression threshold is bound with its length.
			if framing.get || framing.head[0] != nil && framing.head[1] != nil && (framing.head[0].encodingVaries() || framing.head[1].encodingVaries()) {
				continue
			}
		case "Etag":
			if lPresent != rPresent {
				res.differ(fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent), identifierHeaderFact(path, "presence mismatch", lVals, lPresent, rVals, rPresent))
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
			res.differ(fmt.Sprintf("%s value mismatch (wantLeft=%q wantRight=%q): left=%v right=%v", path, wantLeft, wantRight, lVals, rVals), identifierHeaderFact(path, "value differs from the recomputed ETag", lVals, lPresent, rVals, rPresent))
			continue
		case "Vary":
			if slices.Equal(lVals, rVals) && lPresent == rPresent {
				continue
			}
			res.differ(fmt.Sprintf("%s mismatch: left=%v right=%v", path, lVals, rVals), identifierHeaderFact(path, "Vary mismatch", lVals, lPresent, rVals, rPresent))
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
			res.differ(fmt.Sprintf("%s presence mismatch: left=%v right=%v", path, lPresent, rPresent), identifierHeaderFact(path, "presence mismatch", lVals, lPresent, rVals, rPresent))
			continue
		}
		if !slices.Equal(lVals, rVals) {
			if records, ok := compareIdentifierHeaderTokens(path, lVals, rVals, cfg.IDBinder); ok {
				res.Bindings = append(res.Bindings, records...)
			} else {
				res.differ(fmt.Sprintf("%s value mismatch: left=%v right=%v", path, lVals, rVals), identifierHeaderFact(path, "value mismatch", lVals, lPresent, rVals, rPresent))
			}
		}
	}
}

func identifierHeaderFact(path, detail string, lVals []string, lPresent bool, rVals []string, rPresent bool) identifierDifferenceFact {
	return identifierDifferenceFact{
		Kind: "header", Location: path, Detail: detail,
		Left: identifierFactPresence(lPresent, lVals), Right: identifierFactPresence(rPresent, rVals),
	}
}

// identifierOneSidedFact describes a wire check that reads one side alone.
func identifierOneSidedFact(side, kind, location, detail string, v any) identifierDifferenceFact {
	fact := identifierDifferenceFact{Kind: kind, Location: location, Detail: side + " " + detail}
	if side == "left" {
		fact.Left = identifierFactOf(v)
	} else {
		fact.Right = identifierFactOf(v)
	}
	return fact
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

// A HEAD has no representation bytes to compare. Its paired GET supplies those bytes; only a
// declared as_of the HEAD generated for itself may frame it apart from its paired GET
// (identifierHeadCandidateFramings).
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
) (diffs []string, bindings []identifierBindingRecord, framings identifierHeadFramings) {
	framings, source, err := identifierHeadCandidateFramings(headObs, getObs, cfg)
	if err != nil {
		return []string{fmt.Sprintf("%s HEAD answer: %v", side, err)}, nil, nil
	}
	if framings != nil {
		framing, err := identifierFramingHeadersOf(headObs.Header)
		if err != nil {
			return []string{fmt.Sprintf("%s HEAD answer: %v", side, err)}, nil, framings
		}
		if !framings[framing] {
			return []string{fmt.Sprintf("%s HEAD Content-Encoding=%q Content-Length=%q is no candidate answer's framing (%s)",
				side, framing.Encoding, framing.Length, source)}, nil, framings
		}
		return nil, []identifierBindingRecord{{Path: "header:Content-Length", Kind: "derived-head-content-length", Source: side + " " + source}}, framings
	}
	headVals, headPresent := headerValuesCanonical(headObs.Header, "Content-Length")
	_, getPresent := headerValuesCanonical(getObs.Header, "Content-Length")
	if headPresent != getPresent {
		if !headPresent {
			diffs = append(diffs, fmt.Sprintf("%s HEAD absent Content-Length while paired GET carries Content-Length (body bytes=%d)", side, len(getObs.Body)))
		} else {
			diffs = append(diffs, fmt.Sprintf("%s HEAD carries Content-Length=%v while paired GET omits Content-Length (body bytes=%d transfer-encoding=%s)",
				side, headVals, len(getObs.Body), observedTransferEncoding(getObs)))
		}
		return diffs, bindings, nil
	}
	if !headPresent {
		bindings = append(bindings, identifierBindingRecord{
			Path:   "header:Content-Length",
			Kind:   "head-content-length-absent",
			Source: fmt.Sprintf("%s paired-get-bytes=%d transfer-encoding=%s", side, len(getObs.Body), observedTransferEncoding(getObs)),
		})
		return diffs, bindings, nil
	}
	lengths, source := identifierHeadLengths(headObs, getObs)
	if len(headVals) != 1 {
		diffs = append(diffs, fmt.Sprintf("%s HEAD Content-Length has %d values, want 1", side, len(headVals)))
		return diffs, bindings, nil
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(headVals[0]))
	if err != nil || !slices.Contains(lengths, parsed) {
		diffs = append(diffs, fmt.Sprintf("%s HEAD Content-Length=%q outside allowed lengths=%v (%s)", side, headVals[0], lengths, source))
	} else if source == "not-found-method-name" {
		bindings = append(bindings, identifierBindingRecord{
			Path: "header:Content-Length", Kind: "derived-head-content-length", Source: side + " " + source,
		})
	}
	return diffs, bindings, nil
}

func verifyPairedGETs(left, right identifierObservedAnswer, cfg identifierComparisonConfig, res *identifierComparisonResult) (bool, [2]identifierHeadFramings) {
	var framings [2]identifierHeadFramings
	if left.PairedGET == nil && right.PairedGET == nil {
		return false, framings
	}
	if left.PairedGET == nil || right.PairedGET == nil {
		res.differ("paired GET must be present on both sides of a HEAD comparison", identifierDifferenceFact{
			Kind: "paired-get", Location: "paired-get", Detail: "paired GET must be present on both sides",
			Left: identifierFactPresence(left.PairedGET != nil, http.MethodGet), Right: identifierFactPresence(right.PairedGET != nil, http.MethodGet),
		})
		return false, framings
	}
	before := len(res.Differences)
	checkSide := func(side string, headObs identifierObservedAnswer, getObs *identifierObservedAnswer) identifierHeadFramings {
		if headObs.Status != getObs.Status {
			res.differ(fmt.Sprintf("%s HEAD status=%d does not equal paired GET status=%d", side, headObs.Status, getObs.Status),
				identifierOneSidedFact(side, "paired-get", "paired-get:status", "HEAD status does not equal its paired GET status", headObs.Status))
		}
		diffs, bindings, sideFramings := checkHEADContentLengthAgainstPairedGET(side, headObs, *getObs, cfg)
		for _, d := range diffs {
			fact := identifierDifferenceFact{Kind: "paired-get", Location: "header:Content-Length", Detail: side + " HEAD Content-Length does not follow its paired GET"}
			res.differ(d, fact)
		}
		res.Bindings = append(res.Bindings, bindings...)
		return sideFramings
	}
	framings[0] = checkSide("left", left, left.PairedGET)
	framings[1] = checkSide("right", right, right.PairedGET)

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
	getCmp := compareIdentifierAnswersUnrecorded(leftGET, rightGET, cfg)
	res.liftUnexamined(getCmp, "paired-get:")
	if !getCmp.Equal {
		res.absorb(getCmp, "paired GET: ", "paired-get:")
		return false, framings
	}
	for _, b := range getCmp.Bindings {
		b.Path = "paired-get:" + b.Path
		res.Bindings = append(res.Bindings, b)
	}
	return len(res.Differences) == before, framings
}

func isNoRouteGETBody(body []byte) bool {
	decoded, err := decodeStrictJSON(body)
	if err != nil {
		return false
	}
	obj, ok := decoded.(map[string]any)
	if !ok {
		return false
	}
	code, _ := obj["code"].(string)
	errMsg, _ := obj["error"].(string)
	// routes/router.go writeNoRoute emits "no route for " + req.Method + " " + req.URL.Path
	// with NOT_FOUND (v1) or NO_ROUTE (v2), so HEAD is exactly 1 byte longer than GET.
	return (code == "NOT_FOUND" || code == "NO_ROUTE") && strings.HasPrefix(errMsg, "no route for GET ")
}

func identifierHeadLengths(head, get identifierObservedAnswer) ([]int, string) {
	if head.Status == http.StatusNotFound && get.Status == http.StatusNotFound && isNoRouteGETBody(get.Body) {
		return []int{len(get.Body) + 1}, "not-found-method-name"
	}
	return []int{len(get.Body)}, "exact-paired-get-bytes"
}

// The rules net/http and compressAnswers frame a witnessed answer by, the same at W, B and this
// head: compressAnswers gzips an answer of at least compressibleMinimum bytes for a caller that
// accepts gzip, with a pooled gzip.BestSpeed writer, and drops any Content-Length it had
// (api/response_compression.go); and Go 1.27.3's net/http sends a Content-Length only for an
// answer whose bytes all fit its 2,048-byte buffer before the handler returns, and chunks a GET's
// longer answer (net/http/server.go's bufferBeforeChunkingSize and chunkWriter.writeHeader).
const (
	identifierFramingServerGo            = "go1.27.3"
	identifierCompressibleMinimum        = 1024
	identifierBufferBeforeChunkingLength = 2048
)

// identifierHeadFraming is how a HEAD frames its answer: its Content-Encoding and its
// Content-Length, each "" where the server sends none.
type identifierHeadFraming struct {
	Encoding string
	Length   string
}

func identifierFramingHeadersOf(header http.Header) (identifierHeadFraming, error) {
	var framing identifierHeadFraming
	for _, field := range []struct {
		name string
		into *string
	}{{"Content-Encoding", &framing.Encoding}, {"Content-Length", &framing.Length}} {
		values, present := headerValuesCanonical(header, field.name)
		if !present {
			continue
		}
		if len(values) != 1 || values[0] == "" {
			return framing, fmt.Errorf("its %s is %q, not one value", field.name, values)
		}
		*field.into = values[0]
	}
	return framing, nil
}

// identifierHeadFramings is the set of framings a HEAD's candidate answers give it.
type identifierHeadFramings map[identifierHeadFraming]bool

func (framings identifierHeadFramings) encodingVaries() bool {
	encoding, seen := "", false
	for framing := range framings {
		if seen && framing.Encoding != encoding {
			return true
		}
		encoding, seen = framing.Encoding, true
	}
	return false
}

// identifierHeadCandidateFramings is every framing a declared HEAD's own as_of sample can give it,
// or nil where its paired GET carries no such sample and the HEAD stays exact. Each instant inside
// the HEAD's own witness, written by the route's encoder, gives one candidate answer: the paired
// GET's uncompressed answer with that value as its as_of. A candidate is gzipped where the HEAD's
// caller accepts gzip (api.AcceptsEncoding) and it is at least compressibleMinimum bytes, and its
// Content-Length is the length of the bytes the server is given, where they fit net/http's buffer.
func identifierHeadCandidateFramings(head, get identifierObservedAnswer, cfg identifierComparisonConfig) (identifierHeadFramings, string, error) {
	if len(head.HeadVolatileTimestamps) == 0 {
		return nil, "", nil
	}
	root, err := decodeStrictJSON(get.Body)
	if err != nil {
		return nil, "", fmt.Errorf("decode paired GET: %w", err)
	}
	var sample, raw string
	var headClock identifierClockValue
	seen := map[string]bool{}
	for _, path := range head.HeadVolatileTimestamps {
		if seen[path] {
			return nil, "", fmt.Errorf("duplicate volatile timestamp path %s", path)
		}
		seen[path] = true
		getClock, mapped := get.Clocks[path]
		if !mapped || cfg.ImmutablePaths[path] {
			return nil, "", fmt.Errorf("%s is not a mapped clock value of the paired GET", path)
		}
		value, found := identifierJSONPathValue(root, path)
		if !found {
			continue
		}
		if sample != "" {
			return nil, "", fmt.Errorf("%s and %s: a HEAD generates one as_of", sample, path)
		}
		text, isString := value.(string)
		if !isString {
			return nil, "", fmt.Errorf("%s must name a paired GET timestamp string", path)
		}
		if err := identifierClockValueError(text, getClock.identifierMappedClock, getClock.Witness); err != nil {
			return nil, "", fmt.Errorf("%s paired GET: %w", path, err)
		}
		clock, witnessed := head.Clocks[path]
		if !witnessed || clock.Witness == nil {
			return nil, "", fmt.Errorf("%s: the HEAD has no witness of the value it generated", path)
		}
		if clock.Clock != getClock.Clock || clock.Precision != getClock.Precision || clock.Encoder != getClock.Encoder {
			return nil, "", fmt.Errorf("%s: the HEAD and its paired GET name different producers", path)
		}
		if err := clock.Witness.check(clock.Clock); err != nil {
			return nil, "", fmt.Errorf("%s HEAD: %w", path, err)
		}
		sample, raw, headClock = path, text, clock
	}
	if sample == "" {
		return nil, "", nil
	}
	witness := headClock.Witness
	if witness.Exchange == nil {
		return nil, "", fmt.Errorf("%s: the HEAD's witness records no exchange, so whether its caller accepts gzip is not known", sample)
	}
	served := witness.Alignment.GoVersion
	if served != identifierFramingServerGo {
		return nil, "", fmt.Errorf("changed producer: the HEAD was answered by a %q build, and the framing rules are those of %s's net/http", served, identifierFramingServerGo)
	}
	key := sample[strings.LastIndexByte(sample, '.')+1:]
	needle := `"` + key + `":"` + raw + `"`
	if strings.Count(string(get.Body), needle) != 1 {
		return nil, "", fmt.Errorf("%s does not appear in the paired GET exactly once as %s", sample, needle)
	}
	at := strings.Index(string(get.Body), needle)
	prefix, suffix := get.Body[:at+len(needle)-len(raw)-1], get.Body[at+len(needle)-1:]
	start, end := witness.Before.Wall, witness.After.Wall
	widths, err := identifierWindowWidths(start, end, headClock.Precision, headClock.Encoder)
	if err != nil {
		return nil, "", fmt.Errorf("%s HEAD: %w", sample, err)
	}
	if len(widths) == 0 {
		return nil, "", fmt.Errorf("%s HEAD: its window [%s, %s] holds no instant at %s", sample, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), headClock.Precision)
	}
	gzipCaller := api.AcceptsEncoding(witness.Exchange.AcceptEncoding, "gzip")
	framings := identifierHeadFramings{}
	frame := func(sent int, encoding string) {
		framing := identifierHeadFraming{Encoding: encoding}
		if sent <= identifierBufferBeforeChunkingLength {
			framing.Length = strconv.Itoa(sent)
		}
		framings[framing] = true
	}
	if !gzipCaller || len(prefix)+slices.Max(widths)+len(suffix) < identifierCompressibleMinimum {
		// No candidate is compressed, so a candidate's framing depends on its length alone.
		for _, width := range widths {
			frame(len(prefix)+width+len(suffix), "")
		}
	} else {
		if runtime.Version() != served {
			return nil, "", fmt.Errorf("the harness runs %s, so it cannot reproduce the gzip stream of a %s build byte for byte", runtime.Version(), served)
		}
		// compressAnswers' writer: gzip.NewWriterLevel at gzip.BestSpeed, reset for each answer.
		var stream bytes.Buffer
		writer, err := gzip.NewWriterLevel(&stream, gzip.BestSpeed)
		if err != nil {
			return nil, "", err
		}
		candidate := slices.Clone(prefix)
		for instant := start.Truncate(headClock.Precision); !instant.After(end); instant = instant.Add(headClock.Precision) {
			if instant.Before(start) {
				continue
			}
			encoded, err := headClock.Encoder.encode(instant)
			if err != nil {
				return nil, "", fmt.Errorf("%s HEAD: %w", sample, err)
			}
			candidate = append(append(candidate[:len(prefix)], encoded...), suffix...)
			if len(candidate) < identifierCompressibleMinimum {
				frame(len(candidate), "")
				continue
			}
			stream.Reset()
			writer.Reset(&stream)
			if _, err := writer.Write(candidate); err != nil {
				return nil, "", err
			}
			if err := writer.Close(); err != nil {
				return nil, "", err
			}
			frame(stream.Len(), "gzip")
		}
	}
	listed := make([]string, 0, len(framings))
	for framing := range framings {
		listed = append(listed, fmt.Sprintf("%q/%q", framing.Encoding, framing.Length))
	}
	slices.Sort(listed)
	return framings, fmt.Sprintf("paths=%v head-window=[%s, %s] widths=%v accept-gzip=%t server=%s framings=%v", head.HeadVolatileTimestamps,
		start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), widths, gzipCaller, served, listed), nil
}

// identifierDerivedFraming is what the comparison derived of each side's framing on its own, so
// compareHeaders compares none of those headers across sides: each side's HEAD candidates, and
// whether both sides are GETs whose framing follows their own bytes.
type identifierDerivedFraming struct {
	head [2]identifierHeadFramings
	get  bool
}

// identifierGETFraming is how an answer was framed: its Content-Encoding, its Content-Length and
// its transfer coding, each "" where the server sent none.
type identifierGETFraming struct {
	Encoding         string
	Length           string
	TransferEncoding string
}

// identifierFramedRoutes are the GET routes whose answer's framing is derived from its own bytes,
// each with the handler line that writes its answer at this head. Every one, refusals included
// (writeError and writeHandlerError, api/server.go:2868-2886 at B and :2871-2889 at H, and
// api/handler_errors.go:142-180), writes its whole answer once, through WriteJSON's json.Encoder
// (api/server.go:2842-2852 at B, :2845-2855 at H), and sets no Content-Length of its own. No layer
// routeHandler puts between it and net/http (api/server.go:1236-1279, and the routeLayers it
// calls, :1290-1433) flushes or sets one on a GET whose query names no as_of: typedWriter
// passes each write on (api/response_compression.go:289-297) and compressingWriter compresses it
// and drops any Content-Length (:206-222); taggingWriter holds a tagged read's JSON whole and
// writes it once, before the handler net/http called returns (api/conditional_reads.go:251-264,
// 333-363); the access-log recorder (accesslog/accesslog.go:266-276 at B, :268-278 at H) and
// /api/v1's successorWriter (api/v1_successor.go:345-348 at B, :350-353 at H) pass each write on.
// pastAnswer, which a query naming as_of brings in, holds and rewrites the answer
// (api/as_of_answer.go:230-311), so such a query reaches no framed route.
var identifierFramedRoutes = map[string]string{
	"/api/v2/settings/delivery":           "api/settings_delivery.go:26,32 getDeliverySettings",
	"/api/v1/references":                  "api/references.go:112 getReferences",
	"/api/v1/projects/{key}/architecture": "api/architecture_tree.go:121 getArchitectureTree",
	"/api/v2/projects/{key}/architecture": "api/v2_projects.go:350 getArchitectureTreeV2, through getArchitectureTree",
	"/api/v1/projects/{key}/results":      "api/spec_results.go:261 listSpecCheckResults",
	"/api/v1/delivery/timeline":           "api/delivery.go:191 getDeliveryTimeline",
	"/api/v2/delivery/timeline":           "api/delivery.go:191 getDeliveryTimeline",
	"/api/v1/delivery/measures":           "api/delivery_measures.go:62 getDeliveryMeasures",
	"/api/v2/delivery/measures":           "api/delivery_measures.go:62 getDeliveryMeasures",
	"/api/v1/delivery/pipeline":           "api/delivery_pipeline.go:71 getDeliveryPipeline",
	"/api/v2/delivery/pipeline":           "api/delivery_pipeline.go:71 getDeliveryPipeline",
	"/api/v1/me/replies":                  "api/replies.go:603 listMyReplies",
	"/api/v2/me/threads":                  "api/v2_logs.go:588 listMyThreadsV2",
	"/api/v2/asks":                        "api/v2_asks.go:741,769 listAsksV2",
}

// identifierFramedRoute is the pattern of the framed route (identifierFramedRoutes) a request
// reaches, or "" where it reaches none: another method, an unlisted path, or a query that names
// as_of. It returns the route's pattern, never the request's own path or query.
func identifierFramedRoute(method, target string) string {
	if method != http.MethodGet {
		return ""
	}
	parsed, err := url.ParseRequestURI(target)
	if err != nil {
		return ""
	}
	query, err := url.QueryUnescape(parsed.RawQuery)
	if err != nil || strings.Contains(query, "as_of") {
		return ""
	}
	segments := strings.Split(parsed.EscapedPath(), "/")
	for pattern := range identifierFramedRoutes {
		parts := strings.Split(pattern, "/")
		if len(parts) != len(segments) {
			continue
		}
		matched := true
		for i, part := range parts {
			if strings.HasPrefix(part, "{") && segments[i] != "" || part == segments[i] {
				continue
			}
			matched = false
			break
		}
		if matched {
			return pattern
		}
	}
	return ""
}

// identifierExchangedGETFraming is the framing compressAnswers and net/http give a GET answer of a
// framed route, derived from that answer's own bytes and the exchange recorded for it, on the
// answer or on the witness of one of its mapped clock values: Content-Encoding gzip where the
// caller accepts gzip and the uncompressed answer is at least compressibleMinimum bytes, and a
// Content-Length of the bytes sent where they fit net/http's buffer, chunked with none above it.
// governed is false for every other answer, which keeps exact framing: one with no recorded
// exchange (a live frame's witness records none), of no framed route, or of a status that carries
// no body.
func identifierExchangedGETFraming(obs identifierObservedAnswer) (want identifierGETFraming, exchange *identifierWitnessedExchange, governed bool, err error) {
	if !strings.EqualFold(obs.Method, http.MethodGet) {
		return want, nil, false, nil
	}
	exchange = obs.Exchange
	for _, path := range sortedMapKeys(obs.Clocks, nil) {
		if exchange != nil {
			break
		}
		if witness := obs.Clocks[path].Witness; witness != nil {
			exchange = witness.Exchange
		}
	}
	if exchange == nil || exchange.Route == "" || obs.Status < http.StatusOK || obs.Status == http.StatusNoContent || obs.Status == http.StatusNotModified {
		return want, nil, false, nil
	}
	if exchange.GoVersion != identifierFramingServerGo {
		return want, exchange, true, fmt.Errorf("changed producer: the answer was framed by a %q build, and the framing rules are those of %s's net/http", exchange.GoVersion, identifierFramingServerGo)
	}
	uncompressed := obs.Body
	if encodings, encoded := headerValuesCanonical(obs.Header, "Content-Encoding"); encoded {
		if !slices.Equal(encodings, []string{"gzip"}) {
			return want, exchange, true, fmt.Errorf("its Content-Encoding %q is none compressAnswers writes", encodings)
		}
		reader, err := gzip.NewReader(bytes.NewReader(obs.Body))
		if err == nil {
			uncompressed, err = io.ReadAll(reader)
		}
		if err != nil {
			return want, exchange, true, fmt.Errorf("its gzip body does not decompress: %w", err)
		}
	}
	if api.AcceptsEncoding(exchange.AcceptEncoding, "gzip") && len(uncompressed) >= identifierCompressibleMinimum {
		want.Encoding = "gzip"
	}
	if len(obs.Body) <= identifierBufferBeforeChunkingLength {
		want.Length = strconv.Itoa(len(obs.Body))
	} else {
		want.TransferEncoding = "chunked"
	}
	return want, exchange, true, nil
}

// verifyExchangedGETFramings checks each side's framing against the one its own bytes give it
// (identifierExchangedGETFraming), and reports whether both sides are such GETs.
func verifyExchangedGETFramings(left, right identifierObservedAnswer, res *identifierComparisonResult) bool {
	governed := 0
	for _, side := range []struct {
		name string
		obs  identifierObservedAnswer
	}{{"left", left}, {"right", right}} {
		want, exchange, isGoverned, err := identifierExchangedGETFraming(side.obs)
		if !isGoverned {
			continue
		}
		governed++
		var got identifierGETFraming
		if err == nil {
			var headers identifierHeadFraming
			headers, err = identifierFramingHeadersOf(side.obs.Header)
			got = identifierGETFraming{Encoding: headers.Encoding, Length: headers.Length, TransferEncoding: strings.Join(exchange.TransferEncoding, ",")}
		}
		if err != nil {
			res.differ(fmt.Sprintf("%s GET framing: %v", side.name, err),
				identifierOneSidedFact(side.name, "wire", "header:Content-Length", "framing cannot be derived from its own bytes", err.Error()))
			continue
		}
		if got != want {
			res.differ(fmt.Sprintf("%s GET framing Content-Encoding=%q Content-Length=%q Transfer-Encoding=%q is not the %q/%q/%q its own %d bytes give it",
				side.name, got.Encoding, got.Length, got.TransferEncoding, want.Encoding, want.Length, want.TransferEncoding, len(side.obs.Body)),
				identifierOneSidedFact(side.name, "wire", "header:Content-Length", "framing differs from the one its own bytes give it", got))
			continue
		}
		source := fmt.Sprintf("%s GET %s (%s) wire-bytes=%d accept-encoding=%q framing=%q/%q/%q server=%s", side.name, exchange.Route,
			identifierFramedRoutes[exchange.Route], len(side.obs.Body), exchange.AcceptEncoding, want.Encoding, want.Length, want.TransferEncoding, exchange.GoVersion)
		// Named so a run's audit shows how close live answers come to the buffer's edge.
		if distance := len(side.obs.Body) - identifierBufferBeforeChunkingLength; distance >= -30 && distance <= 30 {
			source += " within-30-bytes-of-2048"
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:Content-Length", Kind: "derived-get-framing", Source: source})
	}
	return governed == 2
}

// identifierWindowWidths is the byte length of every encoding encoder gives an instant at
// precision inside [start, end]. The producers' encoders drop trailing zeros, and the point with
// the last of them, so an instant's width is set by the position of its last nonzero fractional
// digit: for each position it is enough to find the first instant in the window whose last
// nonzero digit is there.
func identifierWindowWidths(start, end time.Time, precision time.Duration, encoder identifierClockEncoder) ([]int, error) {
	var widths []int
	for step := time.Second; step > 0 && step >= precision; step /= 10 {
		at := start.Truncate(step)
		if at.Before(start) {
			at = at.Add(step)
		}
		if step < time.Second && at.Truncate(10*step).Equal(at) {
			at = at.Add(step)
		}
		if at.After(end) {
			continue
		}
		encoded, err := encoder.encode(at)
		if err != nil {
			return nil, err
		}
		widths = append(widths, len(encoded))
	}
	return widths, nil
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

// computeBodyETag matches internal/dispatch/api/conditional_reads.go:339-340 (taggingWriter.finish).
func computeBodyETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// computeListETag matches internal/dispatch/api/list_answers.go:264-268 at W, :276-280 at B and H
// (server.listETag):
// prefixBytes is the caller's exact pre-suffix hash input (e.g. commentListETag, issueCommentsV2ETag,
// artifactCommentsV2ETag, eventFeedETag, eventFeedV2ETag, referencesETag, or writePastListAnswer).
func computeListETag(prefixBytes []byte, trees bool, parserVersion int, buildCommit string) string {
	h := sha256.New()
	_, _ = h.Write(prefixBytes)
	_, _ = fmt.Fprintf(h, "trees=%t\nparser=%d\nbuild=%q\n", trees, parserVersion, buildCommit)
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

// deriveExpectedETags is the ETag each side's answer must carry. A case's DeriveETag computes each
// side's tag from that side's own bytes, so it applies whether or not the bodies compare equal: a
// body difference stays reported at the body's own paths. The tag of a body's own bytes is the
// body's only where the bodies compare equal.
func deriveExpectedETags(left, right identifierObservedAnswer, cfg identifierComparisonConfig, bodyEqual, pairedGETEqual bool) (wantLeft, wantRight, source string) {
	if cfg.DeriveETag != nil {
		return cfg.DeriveETag(left, right)
	}
	isHead := strings.EqualFold(left.Method, http.MethodHead) && strings.EqualFold(right.Method, http.MethodHead)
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
		res.differ(fmt.Sprintf("%s header:Content-Length has %d values, want 1", side, len(vals)), identifierOneSidedFact(side, "wire", "header:Content-Length", "Content-Length has more than one value", vals))
		return
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(vals[0]))
	if err != nil || parsed < 0 {
		res.differ(fmt.Sprintf("%s header:Content-Length %q invalid: %v", side, vals[0], err), identifierOneSidedFact(side, "wire", "header:Content-Length", "Content-Length is not a length", vals))
		return
	}
	if strings.EqualFold(obs.Method, http.MethodHead) {
		if len(obs.Body) != 0 {
			res.differ(fmt.Sprintf("%s HEAD response carried %d body bytes, want 0", side, len(obs.Body)), identifierOneSidedFact(side, "wire", "$", "HEAD response carried body bytes", len(obs.Body)))
		}
		return
	}
	if parsed != len(obs.Body) {
		res.differ(fmt.Sprintf("%s header:Content-Length=%d does not equal wire body bytes=%d", side, parsed, len(obs.Body)), identifierOneSidedFact(side, "wire", "header:Content-Length", "Content-Length does not equal the wire body bytes", vals))
	}
}

func verifyHTTPDate(side string, obs identifierObservedAnswer, res *identifierComparisonResult) {
	vals, present := headerValuesCanonical(obs.Header, "Date")
	if !present {
		return
	}
	if len(vals) != 1 {
		res.differ(fmt.Sprintf("%s header:Date has %d values, want 1", side, len(vals)), identifierOneSidedFact(side, "wire", "header:Date", "Date has more than one value", vals))
		return
	}
	parsed, err := http.ParseTime(vals[0])
	if err != nil {
		res.differ(fmt.Sprintf("%s header:Date %q invalid HTTP-date: %v", side, vals[0], err), identifierOneSidedFact(side, "wire", "header:Date", "Date is not an HTTP-date", vals))
		return
	}
	if !obs.ServerTime.IsZero() {
		want := obs.ServerTime.UTC().Truncate(time.Second)
		diff := parsed.UTC().Sub(want)
		if diff < -time.Second || diff > time.Second {
			res.differ(fmt.Sprintf("%s header:Date %s disagrees with server time %s", side, parsed.UTC().Format(http.TimeFormat), want.Format(http.TimeFormat)), identifierOneSidedFact(side, "wire", "header:Date", "Date disagrees with the server time", vals))
		}
	} else if !obs.Window.containsHTTPDate(parsed) {
		res.differ(fmt.Sprintf("%s header:Date %s outside operation window [%s, %s]", side, parsed.UTC().Format(http.TimeFormat), obs.Window.Start.UTC().Format(time.RFC3339), obs.Window.End.UTC().Format(time.RFC3339)), identifierOneSidedFact(side, "wire", "header:Date", "Date outside the operation window", vals))
	}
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
	hasUnwrap := false
	for _, rule := range cfg.CompatRules {
		if rule.UnwrapBody != nil {
			hasUnwrap = true
			break
		}
	}
	if len(left.Body) == 0 && len(right.Body) == 0 {
		if hasUnwrap {
			for _, rule := range cfg.CompatRules {
				if rule.UnwrapBody == nil {
					continue
				}
				if _, _, _, err := rule.UnwrapBody(nil, nil, cfg, res); err != nil {
					res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s body unwrap failed: %v", rule.ID, err))
					return
				}
			}
		}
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
		res.differ(fmt.Sprintf("body trailing-LF mismatch: left=%v right=%v", lHasLF, rHasLF), identifierDifferenceFact{
			Kind: "body", Location: "$", Detail: "trailing-LF mismatch", Left: identifierFactOf(lHasLF), Right: identifierFactOf(rHasLF),
		})
	}

	var lVal any
	var lErr error
	if len(left.Body) == 0 && left.Status == http.StatusNoContent && hasUnwrap {
		lVal = nil
	} else {
		lVal, lErr = decodeStrictJSON(left.Body)
	}
	rVal, rErr := decodeStrictJSON(right.Body)
	if lErr != nil || rErr != nil {
		if !bytes.Equal(left.Body, right.Body) {
			res.differ(fmt.Sprintf("non-JSON body mismatch (left len=%d err=%v, right len=%d err=%v)", len(left.Body), lErr, len(right.Body), rErr), identifierDifferenceFact{
				Kind: "body", Location: "$", Detail: "non-JSON body mismatch",
				Left: identifierFactPresence(len(left.Body) > 0, left.Body), Right: identifierFactPresence(len(right.Body) > 0, right.Body),
			})
		}
		return
	}

	for _, rule := range cfg.CompatRules {
		if rule.UnwrapBody != nil {
			newL, newR, done, err := rule.UnwrapBody(lVal, rVal, cfg, res)
			if err != nil {
				res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s body unwrap failed: %v", rule.ID, err))
				return
			}
			lVal, rVal = newL, newR
			if done {
				return
			}
		}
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
	// A stored answer that is a JSON text takes the nested-JSON binding (nestedJSON) unless a
	// permission names one of its members, whose comparison binds the rest of it the same way.
	if perm, ok := r4ByPath[path]; ok && perm.Member != "" {
		compareR4StoredMember(path, left, right, lObs, rObs, cfg, perm, res)
		return
	}
	if bind, ok := cfg.TimestampPaths[path]; ok && bind.Derived != nil {
		bind.Derived(path, left, right, r4ByPath[path].Check, res)
		return
	}
	if bind, ok := cfg.TimestampPaths[path]; ok && bind.Mapped != nil {
		compareTimestampValue(path, left, right, lObs.Window, rObs.Window, bind, res)
		return
	}
	if perm, ok := r4ByPath[path]; ok {
		if err := perm.Check(left, right); err != nil {
			res.differ(fmt.Sprintf("%s failed R4 rule %s: %v", path, perm.RuleID, err), identifierDifferenceFact{
				Kind: "r4-permission", Location: path, Detail: "failed R4 rule " + perm.RuleID, Left: identifierFactOf(left), Right: identifierFactOf(right),
			})
		} else {
			res.Bindings = append(res.Bindings, identifierBindingRecord{
				Path: path, Kind: "r4-permission", Source: perm.RuleID,
			})
		}
		return
	}
	for i := range cfg.scopedCompat {
		sc := &cfg.scopedCompat[i]
		if sc.Path != path {
			continue
		}
		if sc.Rule.UnwrapBody != nil {
			if sc.Used != nil {
				*sc.Used = true
			}
			newL, newR, done, err := sc.Rule.UnwrapBody(left, right, cfg, res)
			if err != nil {
				res.Differences = append(res.Differences, fmt.Sprintf("%s compat rule %s body unwrap failed: %v", path, sc.Rule.ID, err))
				return
			}
			left, right = newL, newR
			if done {
				return
			}
			continue
		}
		if sc.Rule.AllowBodyTransform == nil {
			continue
		}
		handled, err := sc.Rule.AllowBodyTransform(left, right, &res.Bindings)
		if err != nil {
			if sc.Used != nil {
				*sc.Used = true
			}
			res.Differences = append(res.Differences, fmt.Sprintf("%s compat rule %s body transform failed: %v", path, sc.Rule.ID, err))
			return
		}
		if handled {
			if sc.Used != nil {
				*sc.Used = true
			}
			return
		}
	}

	if cfg.ImmutablePaths[path] {
		if !jsonEqualExact(left, right) {
			res.differ(fmt.Sprintf("%s immutable replay value changed: left=%v right=%v", path, left, right), identifierDifferenceFact{
				Kind: "json-immutable", Location: path, Detail: "immutable replay value changed", Left: identifierFactOf(left), Right: identifierFactOf(right),
			})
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

	if raw, isBytes := identifierEffectBytes(left); isBytes {
		other, otherIsBytes := identifierEffectBytes(right)
		equal := otherIsBytes && bytes.Equal(raw, other)
		if _, jsonBytes := left.(identifierRawJSONBytes); !equal && jsonBytes && otherIsBytes {
			equal = compareIdentifierRawJSON(path, raw, other, lObs, rObs, cfg, res)
		}
		if !equal {
			rightFact := identifierFactOf(right)
			if otherIsBytes {
				rightFact = identifierFactOf(other)
			}
			res.differ(path+" raw bytes differ outside verified value substitutions", identifierDifferenceFact{
				Kind: "raw-bytes", Location: path, Detail: "raw bytes differ outside verified value substitutions",
				Left: identifierFactOf(raw), Right: rightFact,
			})
		}
		return
	}
	switch lv := left.(type) {
	case map[string]any:
		rv, ok := right.(map[string]any)
		if !ok {
			res.differ(fmt.Sprintf("%s type mismatch: left=object right=%T", path, right), identifierJSONFact("json-type", path, "type mismatch", left, right))
			return
		}
		compareJSONObjects(path, lv, rv, lObs, rObs, cfg, r4ByPath, res)
	case []any:
		rv, ok := right.([]any)
		if !ok {
			res.differ(fmt.Sprintf("%s type mismatch: left=array right=%T", path, right), identifierJSONFact("json-type", path, "type mismatch", left, right))
			return
		}
		if len(lv) != len(rv) {
			res.differ(fmt.Sprintf("%s array length mismatch: left=%d right=%d", path, len(lv), len(rv)), identifierJSONFact("json-array-length", path, "array length mismatch", left, right))
			return
		}
		for i := range lv {
			compareJSONValues(fmt.Sprintf("%s[%d]", path, i), lv[i], rv[i], lObs, rObs, cfg, r4ByPath, res)
		}
	default:
		if !jsonEqualExact(left, right) {
			res.differ(fmt.Sprintf("%s value mismatch: left=%#v right=%#v", path, left, right), identifierJSONFact("json-value", path, "value mismatch", left, right))
		}
	}
}

func identifierJSONFact(kind, path, detail string, left, right any) identifierDifferenceFact {
	return identifierDifferenceFact{Kind: kind, Location: path, Detail: detail, Left: identifierFactOf(left), Right: identifierFactOf(right)}
}

type scopedCompatRule struct {
	Path string
	Rule identifierCompatibilityRule
	Used *bool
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
	var wbRecipientsUsed *bool
	allowProfileNull := false
	var profileUsed *bool
	for i := range cfg.CompatRules {
		if cfg.CompatRules[i].ExpectWriteRecipients != nil {
			wbRecipients = &cfg.CompatRules[i]
		}
		if cfg.CompatRules[i].AllowProfileNull {
			allowProfileNull = true
		}
	}
	for i := range cfg.scopedCompat {
		sc := &cfg.scopedCompat[i]
		if sc.Path != path {
			continue
		}
		if sc.Rule.ExpectWriteRecipients != nil {
			wbRecipients = &sc.Rule
			wbRecipientsUsed = sc.Used
		}
		if sc.Rule.AllowProfileNull {
			allowProfileNull = true
			profileUsed = sc.Used
		}
	}

	for _, k := range keys {
		childPath := path + "." + k
		lVal, lOK := lv[k]
		rVal, rOK := rv[k]

		if !lOK && rOK {
			if k == "write_recipients" && wbRecipients != nil && (path == "$" || wbRecipientsUsed != nil) {
				if wbRecipientsUsed != nil {
					*wbRecipientsUsed = true
				}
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
				if profileUsed != nil {
					*profileUsed = true
				}
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: childPath, Kind: "compat", Source: "WB-7:nullable-profile",
				})
				continue
			}
			res.differ(fmt.Sprintf("%s unexpected member on right", childPath), identifierDifferenceFact{
				Kind: "json-member", Location: childPath, Detail: "unexpected member on right", Left: identifierFactPresence(false, nil), Right: identifierFactOf(rVal),
			})
			continue
		}
		if lOK && !rOK {
			res.differ(fmt.Sprintf("%s missing member on right", childPath), identifierDifferenceFact{
				Kind: "json-member", Location: childPath, Detail: "missing member on right", Left: identifierFactOf(lVal), Right: identifierFactPresence(false, nil),
			})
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
		res.differ(fmt.Sprintf("%s id-bound path must hold string/integer, got left=%T right=%T", path, left, right), identifierGeneratedFact("generated-id", path, "id-bound path must hold a string or integer", left, right))
		return
	}
	if src, ok := binder.match(ls, rs); ok {
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "id-bijection", Source: src,
		})
		return
	}
	// A table's own integer key, and a column that names that table's id, takes the pair row
	// pairing bound for its kind, which the value pairs may not hold (identifierIDBinder.keys).
	if binder.keyMatch(identifierIDKind(declaredSource), ls, rs) {
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "id-bijection", Source: declaredSource,
		})
		return
	}
	if sources, ok := identifierEmbeddedBoundIDs(ls, rs, binder); ok {
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "embedded-id-bijection", Source: "carries " + strings.Join(sources, "+"),
		})
		return
	}
	res.differ(fmt.Sprintf("%s unbound or non-bijective generated id (%s): left=%q right=%q", path, declaredSource, ls, rs), identifierGeneratedFact("generated-id", path, "unbound or non-bijective generated id", left, right))
}

var identifierUUIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// identifierEmbeddedBoundIDs reports whether right is left with each generated id or key it
// embeds put for its counterpart, as a ref (dispatch://KEY/ask/<id>), an href or a stream message
// id (dispatch-<event id>) carries them: every token that differs is a pair the binder holds from
// a source, and at least one does. It answers the sources of the pairs it used.
func identifierEmbeddedBoundIDs(left, right string, binder *identifierIDBinder) ([]string, bool) {
	if binder == nil || left == right {
		return nil, false
	}
	var rebuilt strings.Builder
	var sources []string
	for _, token := range identifierEmbeddedTokens(left) {
		mapped, bound := binder.leftToRight[token]
		if bound && binder.leftSource[token] != "" && mapped != token {
			rebuilt.WriteString(mapped)
			sources = append(sources, binder.leftSource[token])
			continue
		}
		rebuilt.WriteString(token)
	}
	if len(sources) == 0 || rebuilt.String() != right {
		return nil, false
	}
	slices.Sort(sources)
	return slices.Compact(sources), true
}

// identifierEmbeddedTokens splits s into whole UUIDs, runs of letters, digits and underscores,
// percent escapes of a byte that is none of those, and single other bytes, so an id is found whole
// inside a key such as dispatch-657 or A12-1, and inside a path segment that escapes a ref's
// slashes (dispatch:%2F%2Flens%2F<id>): such an escape bounds a word as the byte it stands for
// does, while an escape of a word byte (%41) leaves the id after it inside a word.
func identifierEmbeddedTokens(s string) []string {
	var tokens []string
	isWord := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
	}
	escapesNonWord := func(i int) bool {
		if s[i] != '%' || i+3 > len(s) {
			return false
		}
		b, err := hex.DecodeString(s[i+1 : i+3])
		return err == nil && !isWord(b[0])
	}
	bounded := true
	for i := 0; i < len(s); {
		if m := identifierUUIDPattern.FindString(s[i:]); m != "" && bounded && (i+len(m) == len(s) || !isWord(s[i+len(m)])) {
			tokens = append(tokens, m)
			i += len(m)
			bounded = false
			continue
		}
		if escapesNonWord(i) {
			tokens = append(tokens, s[i:i+3])
			i += 3
			bounded = true
			continue
		}
		end := i + 1
		if isWord(s[i]) {
			for end < len(s) && isWord(s[end]) {
				end++
			}
		}
		tokens = append(tokens, s[i:end])
		bounded = !isWord(s[end-1])
		i = end
	}
	return tokens
}

func identifierGeneratedFact(kind, path, detail string, left, right any) identifierDifferenceFact {
	return identifierDifferenceFact{Kind: kind, Location: path, Detail: detail, Left: identifierFactGenerated(left), Right: identifierFactGenerated(right)}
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
		res.differ(fmt.Sprintf("%s timestamp must be RFC3339 string, got left=%T right=%T", path, left, right), identifierGeneratedFact("timestamp", path, "timestamp must be an RFC3339 string", left, right))
		return
	}
	if bind.Mapped != nil {
		compareWitnessedClock(path, ls, rs, bind, res)
		return
	}
	if bind.ImmutableReplay {
		if ls != rs {
			res.differ(fmt.Sprintf("%s immutable replay timestamp changed: left=%q right=%q", path, ls, rs), identifierGeneratedFact("timestamp", path, "immutable replay timestamp changed", left, right))
		}
		return
	}
	lt, lErr := time.Parse(time.RFC3339Nano, ls)
	rt, rErr := time.Parse(time.RFC3339Nano, rs)
	if lErr != nil || rErr != nil {
		res.differ(fmt.Sprintf("%s invalid RFC3339Nano timestamp: leftErr=%v rightErr=%v", path, lErr, rErr), identifierGeneratedFact("timestamp", path, "invalid RFC3339Nano timestamp", left, right))
		return
	}
	if !bind.LeftExpected.IsZero() && !lt.Equal(bind.LeftExpected) {
		res.differ(fmt.Sprintf("%s left timestamp %s does not match source column %s (%s)", path, ls, bind.SourceColumn, bind.LeftExpected.Format(time.RFC3339Nano)), identifierGeneratedFact("timestamp", path, "left timestamp does not match its source column", left, right))
		return
	}
	if !bind.RightExpected.IsZero() && !rt.Equal(bind.RightExpected) {
		res.differ(fmt.Sprintf("%s right timestamp %s does not match source column %s (%s)", path, rs, bind.SourceColumn, bind.RightExpected.Format(time.RFC3339Nano)), identifierGeneratedFact("timestamp", path, "right timestamp does not match its source column", left, right))
		return
	}
	if bind.Preexisting {
		if bind.SourceColumn == "" || bind.LeftExpected.IsZero() || bind.RightExpected.IsZero() {
			res.differ(fmt.Sprintf("%s preexisting timestamp requires both source-column values", path), identifierGeneratedFact("timestamp", path, "preexisting timestamp requires both source-column values", left, right))
			return
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "preexisting-timestamp", Source: bind.SourceColumn,
		})
		return
	}
	if !lWin.contains(lt) {
		res.differ(fmt.Sprintf("%s left timestamp %s outside operation window", path, ls), identifierGeneratedFact("timestamp", path, "left timestamp outside the operation window", left, right))
		return
	}
	if !rWin.contains(rt) {
		res.differ(fmt.Sprintf("%s right timestamp %s outside operation window", path, rs), identifierGeneratedFact("timestamp", path, "right timestamp outside the operation window", left, right))
		return
	}
	res.Bindings = append(res.Bindings, identifierBindingRecord{
		Path: path, Kind: "timestamp", Source: bind.SourceColumn,
	})
}

// identifierClock is the clock a generated value's producer samples.
type identifierClock string

const (
	identifierClockProcess  identifierClock = "dispatch-process-realtime"
	identifierClockDatabase identifierClock = "database"
)

// The two sources a witness reading may come from. The harness starts each Dispatch build as its
// own child on the same kernel, and Go's time.Now reads CLOCK_REALTIME, which no Linux time
// namespace offsets (time_namespaces(7)), so the harness's time.Now reads the clock the process
// reads. A database-clock value is read against clock_timestamp() of the same instance.
const (
	identifierHarnessClockSource  = "harness time.Now"
	identifierDatabaseClockSource = "select clock_timestamp()"
)

// identifierDefaultDeliveryWindow is api/delivery.go's defaultDeliveryWindow.
const identifierDefaultDeliveryWindow = 7 * 24 * time.Hour

// identifierMappedClock is one value of the closed map (identifierMappedClockPaths): its producer,
// the clock that producer samples, the precision and encoder of its value, and what the producer
// adds to its sample before it emits it.
type identifierMappedClock struct {
	Clock     identifierClock        `json:"clock"`
	Producer  string                 `json:"producer"`
	Precision time.Duration          `json:"precision_ns"`
	Encoder   identifierClockEncoder `json:"encoder"`
	Offset    time.Duration          `json:"offset_ns"`
}

// identifierClockEncoder is how a producer writes its clock value into its answer.
type identifierClockEncoder string

const (
	// identifierEncoderJSONTime is encoding/json's time.Time encoding (RFC3339Nano) of a value the
	// producer holds in UTC: delivery's time.Now().UTC() and the as_of the store scans in UTC.
	identifierEncoderJSONTime identifierClockEncoder = "encoding/json time.Time in UTC"
	// identifierEncoderTimestampValue is api/asks.go's timestampValue.
	identifierEncoderTimestampValue identifierClockEncoder = "api/asks.go timestampValue"
)

func (e identifierClockEncoder) encode(at time.Time) (string, error) {
	switch e {
	case identifierEncoderJSONTime:
		encoded, err := json.Marshal(at.UTC())
		if err != nil {
			return "", err
		}
		return strings.Trim(string(encoded), `"`), nil
	case identifierEncoderTimestampValue:
		return at.UTC().Format(time.RFC3339Nano), nil
	}
	return "", fmt.Errorf("unknown clock encoder %q", e)
}

// identifierClockValue is one side's mapped clock value with that side's witness, nil where the
// side captured none.
type identifierClockValue struct {
	identifierMappedClock
	Witness *identifierClockWitness `json:"witness"`
}

// identifierClockReading is one reading of a witness's clock. A harness reading keeps, beside its
// wall reading, the monotonic reading the same time.Now carried, as time since a fixed start; a
// database reading keeps clock_timestamp()'s own text and the instance the same statement ran on.
type identifierClockReading struct {
	Source   string                      `json:"source"`
	Wall     time.Time                   `json:"wall"`
	Mono     time.Duration               `json:"mono_ns,omitempty"`
	Raw      string                      `json:"raw,omitempty"`
	Instance *identifierDatabaseInstance `json:"instance,omitempty"`
}

// identifierClockWitness is independent evidence of when one operation generated its clock
// values: the producer's clock read just before the request was written and just after the whole
// answer was read, with the alignment record of the Dispatch process that answered.
type identifierClockWitness struct {
	Clock       identifierClock              `json:"clock"`
	Provenance  string                       `json:"provenance"`
	DispatchPID int                          `json:"dispatch_pid"`
	Before      identifierClockReading       `json:"before"`
	After       identifierClockReading       `json:"after"`
	WitnessDSN  *identifierDSNTarget         `json:"witness_dsn,omitempty"`
	Exchange    *identifierWitnessedExchange `json:"exchange,omitempty"`
	Alignment   *identifierProcessAlignment  `json:"-"`
}

// identifierWitnessedExchange is an HTTP exchange as far as its answer's framing reads it: the
// framed route the request reached (identifierFramedRoute), "" for any other; the request's
// Accept-Encoding as the server reads it (the first value, "" where it sent none); the transfer
// coding net/http's client reports apart from the answer's headers; and the Go release that built
// the answering process, from its alignment record. It holds no identifier value.
type identifierWitnessedExchange struct {
	Route            string   `json:"route"`
	AcceptEncoding   string   `json:"accept_encoding"`
	TransferEncoding []string `json:"transfer_encoding"`
	GoVersion        string   `json:"go_version"`
}

// identifierProcessAlignment is the record that aligns the harness's clock to one Dispatch
// process's, names the database the process was given and the Go release that built it, whose
// net/http frames its answers. It holds no identifier value.
type identifierProcessAlignment struct {
	Role                  string                     `json:"role"`
	BuildCommit           string                     `json:"build_commit"`
	GoVersion             string                     `json:"go_version"`
	HarnessPID            int                        `json:"harness_pid"`
	DispatchPID           int                        `json:"dispatch_pid"`
	DispatchPPID          int                        `json:"dispatch_ppid"`
	HarnessTimeNamespace  string                     `json:"harness_time_namespace"`
	DispatchTimeNamespace string                     `json:"dispatch_time_namespace"`
	KernelRelease         string                     `json:"kernel_release"`
	Healthz               []identifierHealthzBracket `json:"healthz"`
	DatabaseDSN           identifierDSNTarget        `json:"database_dsn"`
	DatabaseInstance      identifierDatabaseInstance `json:"database_instance"`
}

// identifierHealthzBracket is one GET /healthz to the process between two harness readings, with
// the Date net/http wrote on the answer from the process's own time.Now, in whole seconds.
type identifierHealthzBracket struct {
	Before        identifierClockReading `json:"before"`
	After         identifierClockReading `json:"after"`
	WallMinusMono time.Duration          `json:"wall_minus_mono_ns"`
	Status        int                    `json:"status"`
	Date          string                 `json:"date"`
}

// identifierDSNTarget is where a DSN connects. Its host is kept only as a digest.
type identifierDSNTarget struct {
	HostSHA256 string `json:"host_sha256"`
	Port       uint16 `json:"port"`
	Database   string `json:"database"`
}

// identifierDatabaseInstance is the PostgreSQL instance and database a connection reached.
type identifierDatabaseInstance struct {
	SystemIdentifier string `json:"system_identifier"`
	ServerAddr       string `json:"server_addr"`
	ServerPort       int    `json:"server_port"`
	PostmasterStart  string `json:"postmaster_start_time"`
	Database         string `json:"database"`
}

// identifierMappedClockPaths is the closed map of the clock values a request generates that no
// stored column holds: the process-clock samples of the HTTP delivery reads and
// database-clock as_of of three reads, by their producers at this head, and the as_of the HEAD
// form of those three reads generates and sends none of. Any other route, branch or path is not
// in it, however its value looks.
func identifierMappedClockPaths(method, target string) map[string]identifierMappedClock {
	if method == http.MethodHead {
		// The same mounted handler serves the HEAD, so it reads an as_of of its own.
		paths := map[string]identifierMappedClock{}
		for path, clock := range identifierMappedClockPaths(http.MethodGet, target) {
			if clock.Clock == identifierClockDatabase {
				clock.Producer = "HEAD form of " + clock.Producer
				paths[path] = clock
			}
		}
		return paths
	}
	if method != http.MethodGet {
		return nil
	}
	parsed, err := url.ParseRequestURI(target)
	if err != nil {
		return nil
	}
	query := parsed.Query()
	process := func(producer string, offset time.Duration) identifierMappedClock {
		return identifierMappedClock{Clock: identifierClockProcess, Producer: producer, Precision: time.Nanosecond, Encoder: identifierEncoderJSONTime, Offset: offset}
	}
	database := func(producer string, encoder identifierClockEncoder) identifierMappedClock {
		return identifierMappedClock{Clock: identifierClockDatabase, Producer: producer, Precision: time.Microsecond, Encoder: encoder}
	}
	paths := map[string]identifierMappedClock{}
	// An explicit to, and a from derived from one, stay exact: parseDeliveryWindow emits its own
	// clock sample only for an absent to.
	window := func(objects ...string) {
		if query.Has("to") {
			return
		}
		for _, object := range objects {
			paths[object+".to"] = process("api/delivery.go parseDeliveryWindow: time.Now().UTC() for an absent to", 0)
			if !query.Has("from") {
				paths[object+".from"] = process("api/delivery.go parseDeliveryWindow: to.Add(-defaultDeliveryWindow) for an absent from", -identifierDefaultDeliveryWindow)
			}
		}
	}
	switch parsed.Path {
	case "/api/v1/delivery/timeline", "/api/v2/delivery/timeline":
		window("$.window", "$.measures.window")
		paths["$.measures.computed_at"] = process("api/delivery.go (*server).getDeliveryTimeline: time.Now().UTC() after its population read", 0)
	case "/api/v1/delivery/measures", "/api/v2/delivery/measures":
		window("$.window")
		paths["$.computed_at"] = process("api/delivery_measures.go (*server).getDeliveryMeasures: time.Now().UTC() after its population read", 0)
	case "/api/v1/delivery/pipeline", "/api/v2/delivery/pipeline":
		paths["$.computed_at"] = process("api/delivery_pipeline.go (*server).getDeliveryPipeline: time.Now().UTC() after its population read", 0)
	case "/api/v1/me/replies", "/api/v2/me/threads", "/api/v2/asks":
		// A supplied as_of is refused, and a refusal carries no as_of of its own.
		if query.Has("as_of") {
			return nil
		}
		switch parsed.Path {
		case "/api/v1/me/replies":
			paths["$.as_of"] = database("api/replies.go (*server).readMyReplies: select now() of its read-only repeatable-read transaction", identifierEncoderJSONTime)
		case "/api/v2/me/threads":
			paths["$.as_of"] = database("api/v2_logs.go (*server).listMyThreadsV2: the AsOf of its own request's readMyReplies, select now()", identifierEncoderJSONTime)
		default:
			paths["$.as_of"] = database("api/v2_asks.go (*server).listAsksV2: select statement_timestamp() in its read transaction", identifierEncoderTimestampValue)
		}
	}
	return paths
}

// identifierWitnessedClocks is each of mapped's paths with witness, the one bracket of the
// operation that generated them all.
func identifierWitnessedClocks(mapped map[string]identifierMappedClock, witness *identifierClockWitness) map[string]identifierClockValue {
	if len(mapped) == 0 {
		return nil
	}
	clocks := make(map[string]identifierClockValue, len(mapped))
	for path, clock := range mapped {
		clocks[path] = identifierClockValue{identifierMappedClock: clock, Witness: witness}
	}
	return clocks
}

// identifierWitnessedClockConfig is cfg with a witnessed binding at each path either answer names
// as a mapped clock value, in place of any other binding of that path. A HEAD sends none of the
// values it generates; identifierHeadLengths binds them through its Content-Length.
func identifierWitnessedClockConfig(left, right identifierObservedAnswer, cfg identifierComparisonConfig, res *identifierComparisonResult) identifierComparisonConfig {
	if strings.EqualFold(left.Method, http.MethodHead) || strings.EqualFold(right.Method, http.MethodHead) ||
		len(left.Clocks) == 0 && len(right.Clocks) == 0 {
		return cfg
	}
	paths := make(map[string]identifierTimestampBinding, len(cfg.TimestampPaths)+len(left.Clocks)+len(right.Clocks))
	maps.Copy(paths, cfg.TimestampPaths)
	for _, path := range sortedMapKeys(left.Clocks, right.Clocks) {
		l, lok := left.Clocks[path]
		r, rok := right.Clocks[path]
		mapped := l.identifierMappedClock
		if !lok {
			mapped = r.identifierMappedClock
		}
		if lok && rok && l.identifierMappedClock != r.identifierMappedClock {
			res.differ(path+" the two sides name different producers for the mapped clock value", identifierDifferenceFact{
				Kind: "witnessed-clock", Location: path, Detail: "the two sides name different producers",
				Left: identifierFactOf(l.Producer), Right: identifierFactOf(r.Producer),
			})
		}
		paths[path] = identifierTimestampBinding{Mapped: &mapped, LeftWitness: l.Witness, RightWitness: r.Witness}
	}
	cfg.TimestampPaths = paths
	return cfg
}

// compareWitnessedClock binds a mapped clock value on each side through that side's own witness;
// the two values may differ only where both are witnessed.
func compareWitnessedClock(path, left, right string, bind identifierTimestampBinding, res *identifierComparisonResult) {
	fail := func(detail string) {
		res.differ(path+" "+detail, identifierGeneratedFact("witnessed-clock", path, detail, left, right))
	}
	if bind.LeftWitness == nil && bind.RightWitness == nil {
		fail("mapped clock value has no witness on either side")
		return
	}
	bound := true
	for _, side := range []struct {
		name, raw string
		witness   *identifierClockWitness
	}{{"left", left, bind.LeftWitness}, {"right", right, bind.RightWitness}} {
		if err := identifierClockValueError(side.raw, *bind.Mapped, side.witness); err != nil {
			fail(side.name + " " + err.Error())
			bound = false
		}
	}
	if bound {
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "witnessed-clock",
			Source: bind.Mapped.Producer + "; left " + bind.LeftWitness.summary() + "; right " + bind.RightWitness.summary(),
		})
	}
}

// identifierClockValueError says why raw, one side's mapped clock value, does not bind through w:
// it must be in its producer's native encoding, and the sample it was generated from must lie in
// the witness.
func identifierClockValueError(raw string, mapped identifierMappedClock, w *identifierClockWitness) error {
	if w == nil {
		return fmt.Errorf("mapped clock value has no witness")
	}
	if err := w.check(mapped.Clock); err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return fmt.Errorf("mapped clock value %q is no RFC3339 timestamp", raw)
	}
	if !strings.HasSuffix(raw, "Z") {
		return fmt.Errorf("mapped clock value %s is not UTC", raw)
	}
	want, err := mapped.Encoder.encode(at)
	if err != nil {
		return fmt.Errorf("mapped clock value %s: %w", raw, err)
	}
	if raw != want {
		return fmt.Errorf("mapped clock value %s is not in its producer's encoding (%s)", raw, mapped.Encoder)
	}
	if mapped.Precision <= 0 {
		return fmt.Errorf("mapped clock value names no native precision")
	}
	if at.Nanosecond()%int(mapped.Precision) != 0 {
		return fmt.Errorf("mapped clock value %s is finer than its native %s precision", raw, mapped.Precision)
	}
	sample, start, end := at.Add(-mapped.Offset), w.Before.Wall, w.After.Wall
	interval := "[" + start.Format(time.RFC3339Nano) + ", " + end.Format(time.RFC3339Nano) + "]"
	if sample.Before(start) {
		// A value cut to fewer digits than its producer writes lands before the instant it was cut
		// from, by less than one step of its last digit.
		if unit := identifierEncodedUnit(raw); unit > mapped.Precision && sample.Add(unit).After(start) {
			return fmt.Errorf("mapped clock value %s lost precision: written to %s, it falls before its witness %s", raw, unit, interval)
		}
		return fmt.Errorf("mapped clock value %s was generated before its witness %s", raw, interval)
	}
	if sample.After(end) {
		return fmt.Errorf("mapped clock value %s was generated after its witness %s", raw, interval)
	}
	return nil
}

// identifierEncodedUnit is the step of the last fractional digit of raw, an RFC3339 time in UTC,
// or a second where it has none.
func identifierEncodedUnit(raw string) time.Duration {
	unit := time.Second
	if dot := strings.IndexByte(raw, '.'); dot >= 0 {
		for range len(raw) - dot - len(".Z") {
			unit /= 10
		}
	}
	return unit
}

// check says why w witnesses no value its producer read from clock.
func (w *identifierClockWitness) check(clock identifierClock) error {
	if w.Clock != clock {
		return fmt.Errorf("its witness reads the %s clock, not the producer's %s clock", w.Clock, clock)
	}
	if w.Alignment == nil {
		return fmt.Errorf("its witness has no alignment record of the process that answered")
	}
	if w.Alignment.DispatchPID != w.DispatchPID {
		return fmt.Errorf("its witness's alignment record names pid %d, not the answering pid %d", w.Alignment.DispatchPID, w.DispatchPID)
	}
	switch clock {
	case identifierClockProcess:
		if err := identifierHarnessBracketError(w.Before, w.After); err != nil {
			return fmt.Errorf("its witness: %w", err)
		}
		if err := w.Alignment.processClockError(); err != nil {
			return fmt.Errorf("its witness's alignment record of pid %d: %w", w.DispatchPID, err)
		}
	case identifierClockDatabase:
		instance := w.Alignment.DatabaseInstance
		if instance.SystemIdentifier == "" {
			return fmt.Errorf("its witness's alignment record names no database instance")
		}
		for _, reading := range []identifierClockReading{w.Before, w.After} {
			if err := identifierReadingSourceError(reading, identifierDatabaseClockSource); err != nil {
				return fmt.Errorf("its witness: %w", err)
			}
			if reading.Raw == "" || reading.Instance == nil {
				return fmt.Errorf("its witness keeps no clock_timestamp() text or instance identity")
			}
			if *reading.Instance != instance {
				return fmt.Errorf("its witness read an instance identity other than the one read on the answering process's DATABASE_URL")
			}
		}
		if w.WitnessDSN == nil || *w.WitnessDSN != w.Alignment.DatabaseDSN {
			return fmt.Errorf("its witness connection does not name the host, port and database of the answering process's DATABASE_URL")
		}
		if w.After.Wall.Before(w.Before.Wall) {
			return fmt.Errorf("its witness ends before it starts")
		}
	default:
		return fmt.Errorf("its producer reads an unknown clock %q", clock)
	}
	return nil
}

// summary is the witness as a binding audit keeps it: its interval and provenance, both widths and
// their difference for the harness clock, and for the database clock_timestamp()'s own texts and
// the instance read beside them.
func (w *identifierClockWitness) summary() string {
	wall := w.After.Wall.Sub(w.Before.Wall)
	text := fmt.Sprintf("%s pid=%d %s [%s, %s] wall_width=%s", w.Clock, w.DispatchPID, w.Provenance,
		w.Before.Wall.Format(time.RFC3339Nano), w.After.Wall.Format(time.RFC3339Nano), wall)
	if w.Clock == identifierClockDatabase {
		return text + fmt.Sprintf(" raw=[%s, %s] system_identifier=%s", w.Before.Raw, w.After.Raw, w.Before.Instance.SystemIdentifier)
	}
	mono := w.After.Mono - w.Before.Mono
	return text + fmt.Sprintf(" mono_width=%s wall_minus_mono=%s", mono, wall-mono)
}

// processClockError says why the record aligns no harness reading to its process's clock: the
// process must be the harness's own child on a named kernel, and each of three /healthz answers
// must carry a Date inside the harness's bracket of that call, both truncated to seconds.
func (a *identifierProcessAlignment) processClockError() error {
	if a.HarnessPID <= 0 || a.DispatchPID <= 0 {
		return fmt.Errorf("it names no process")
	}
	if a.DispatchPPID != a.HarnessPID {
		return fmt.Errorf("pid %d is the child of pid %d, not of the harness pid %d", a.DispatchPID, a.DispatchPPID, a.HarnessPID)
	}
	if a.KernelRelease == "" {
		return fmt.Errorf("it names no kernel release")
	}
	if len(a.Healthz) != 3 {
		return fmt.Errorf("it holds %d /healthz brackets, want 3", len(a.Healthz))
	}
	for i, call := range a.Healthz {
		if err := identifierHarnessBracketError(call.Before, call.After); err != nil {
			return fmt.Errorf("/healthz call %d: %w", i+1, err)
		}
		if call.Status != http.StatusOK {
			return fmt.Errorf("/healthz call %d answered %d", i+1, call.Status)
		}
		date, err := http.ParseTime(call.Date)
		if err != nil {
			return fmt.Errorf("/healthz call %d: Date %q is no HTTP date", i+1, call.Date)
		}
		low, high := call.Before.Wall.Truncate(time.Second), call.After.Wall.Truncate(time.Second)
		if date.Before(low) || date.After(high) {
			return fmt.Errorf("/healthz call %d: Date %s is outside its bracket [%s, %s] truncated to seconds", i+1,
				date.Format(http.TimeFormat), low.Format(http.TimeFormat), high.Format(http.TimeFormat))
		}
	}
	return nil
}

// identifierHarnessBracketError says why two harness readings bound no interval. The wall and the
// monotonic clock are read apart, so their widths differ a little; only their order is held.
func identifierHarnessBracketError(before, after identifierClockReading) error {
	for _, reading := range []identifierClockReading{before, after} {
		if err := identifierReadingSourceError(reading, identifierHarnessClockSource); err != nil {
			return err
		}
	}
	if after.Wall.Before(before.Wall) {
		return fmt.Errorf("its wall end %s is before its start %s", after.Wall.Format(time.RFC3339Nano), before.Wall.Format(time.RFC3339Nano))
	}
	if after.Mono < before.Mono {
		return fmt.Errorf("its monotonic end is before its start")
	}
	return nil
}

func identifierReadingSourceError(reading identifierClockReading, want string) error {
	switch {
	case reading.Source == want:
		return nil
	case strings.HasPrefix(reading.Source, "$"):
		return fmt.Errorf("a mapped output (%s) cannot witness a value", reading.Source)
	}
	return fmt.Errorf("reading %q is not %s", reading.Source, want)
}

// identifierDefaultWindowError checks a delivery answer to a read that named neither from nor to
// against its producer's exact derivations within that one operation, which witness no clock:
// every window object is the same, from is to less defaultDeliveryWindow, and the later
// computation sample is no earlier than to.
func identifierDefaultWindowError(root any, windows []string, computedAt string) error {
	first, ok := identifierJSONPathValue(root, windows[0])
	if !ok {
		return fmt.Errorf("%s is absent", windows[0])
	}
	for _, path := range windows[1:] {
		if window, ok := identifierJSONPathValue(root, path); !ok || !jsonEqualExact(first, window) {
			return fmt.Errorf("%s is not the same window as %s", path, windows[0])
		}
	}
	object, _ := first.(map[string]any)
	fromRaw, _ := object["from"].(string)
	toRaw, _ := object["to"].(string)
	to, err := time.Parse(time.RFC3339Nano, toRaw)
	if err != nil {
		return fmt.Errorf("%s.to is no RFC3339 timestamp", windows[0])
	}
	if want := to.Add(-identifierDefaultDeliveryWindow).UTC().Format(time.RFC3339Nano); fromRaw != want {
		return fmt.Errorf("%s.from %s is not its to less %s, %s", windows[0], fromRaw, identifierDefaultDeliveryWindow, want)
	}
	value, _ := identifierJSONPathValue(root, computedAt)
	computedRaw, _ := value.(string)
	computed, err := time.Parse(time.RFC3339Nano, computedRaw)
	if err != nil {
		return fmt.Errorf("%s is no RFC3339 timestamp", computedAt)
	}
	if computed.Before(to) {
		return fmt.Errorf("%s %s is earlier than the window's to %s", computedAt, computedRaw, toRaw)
	}
	return nil
}

func TestIdentifierClockWitnessesRejectUnalignedValues(t *testing.T) {
	t.Parallel()
	const harnessPID, leftPID, rightPID = 4100, 4200, 4300
	const timeline, asks = "/api/v2/delivery/timeline", "/api/v2/asks?waiting_on=me"
	start := time.Date(2026, 12, 14, 6, 0, 0, 123456789, time.UTC)
	instance := identifierDatabaseInstance{SystemIdentifier: "7400000000000000001", ServerAddr: "127.0.0.1", ServerPort: 5432,
		PostmasterStart: "2026-12-14T05:00:00Z", Database: "clock_control"}
	dsn := identifierDSNTarget{HostSHA256: sha256HexString("127.0.0.1"), Port: 5432, Database: "clock_control"}
	harness := func(wall time.Time) identifierClockReading {
		return identifierClockReading{Source: identifierHarnessClockSource, Wall: wall, Mono: time.Hour + wall.Sub(start)}
	}
	database := func(wall time.Time) identifierClockReading {
		read := instance
		return identifierClockReading{Source: identifierDatabaseClockSource, Wall: wall, Raw: wall.Format("2006-01-02 15:04:05.999999-07"), Instance: &read}
	}
	alignment := func(pid int) *identifierProcessAlignment {
		record := &identifierProcessAlignment{Role: "control", BuildCommit: strings.Repeat("c", 40), HarnessPID: harnessPID, DispatchPID: pid,
			DispatchPPID: harnessPID, HarnessTimeNamespace: "absent: no time namespace", DispatchTimeNamespace: "absent: no time namespace",
			KernelRelease: "6.1.0-control", GoVersion: identifierFramingServerGo, DatabaseDSN: dsn, DatabaseInstance: instance}
		for call := range 3 {
			before := start.Add(time.Duration(call-3) * time.Second)
			record.Healthz = append(record.Healthz, identifierHealthzBracket{Before: harness(before), After: harness(before.Add(2 * time.Millisecond)),
				Status: http.StatusOK, Date: before.Format(http.TimeFormat)})
		}
		return record
	}
	processWitness := func(pid int, from time.Time) *identifierClockWitness {
		return &identifierClockWitness{Clock: identifierClockProcess, Provenance: "control harness bracket", DispatchPID: pid,
			Before: harness(from), After: harness(from.Add(5 * time.Millisecond)), Alignment: alignment(pid)}
	}
	databaseWitness := func(pid int, from time.Time) *identifierClockWitness {
		connected := dsn
		return &identifierClockWitness{Clock: identifierClockDatabase, Provenance: "control clock_timestamp() bracket", DispatchPID: pid,
			Before: database(from), After: database(from.Add(5 * time.Millisecond)), WitnessDSN: &connected, Alignment: alignment(pid)}
	}
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	encode := func(value any) []byte {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return append(body, '\n')
	}
	timelineBody := func(to time.Time, computedAt string) []byte {
		window := map[string]any{"from": stamp(to.Add(-identifierDefaultDeliveryWindow)), "to": stamp(to)}
		return encode(map[string]any{"window": window, "measures": map[string]any{"window": window, "computed_at": computedAt}})
	}
	answer := func(target string, body []byte, witness *identifierClockWitness) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: body, Clocks: identifierWitnessedClocks(identifierMappedClockPaths(http.MethodGet, target), witness)}
	}
	compare := func(left, right identifierObservedAnswer) identifierComparisonResult {
		return compareIdentifierAnswers(left, right, identifierComparisonConfig{Mode: compareBToH})
	}
	failsFor := func(t *testing.T, result identifierComparisonResult, reason string) {
		t.Helper()
		if result.Equal {
			t.Fatalf("an unaligned value compared equal; want it refused because of %q", reason)
		}
		if len(result.facts) != len(result.Differences) {
			t.Fatalf("failed with a difference no check names: %v", result.Differences)
		}
		for _, fact := range result.facts {
			if fact.Kind != "witnessed-clock" || !strings.Contains(fact.Detail, reason) {
				t.Fatalf("failed for another reason than %q: %v", reason, result.Differences)
			}
		}
	}

	leftStart, rightStart := start, start.Add(time.Hour)
	leftTo, inside := leftStart.Add(time.Millisecond+11), leftStart.Add(2*time.Millisecond+7)
	processLeft := func(computedAt string, change func(*identifierClockWitness)) identifierObservedAnswer {
		witness := processWitness(leftPID, leftStart)
		if change != nil {
			change(witness)
		}
		return answer(timeline, timelineBody(leftTo, computedAt), witness)
	}
	processRight := answer(timeline, timelineBody(rightStart.Add(time.Millisecond+3), stamp(rightStart.Add(3*time.Millisecond+1))), processWitness(rightPID, rightStart))
	leftDB, rightDB := start.Truncate(time.Microsecond), start.Truncate(time.Microsecond).Add(time.Hour)
	asOf := func(raw string) []byte { return encode(map[string]any{"as_of": raw, "items": []any{}}) }
	databaseLeft := func(raw string, change func(*identifierClockWitness)) identifierObservedAnswer {
		witness := databaseWitness(leftPID, leftDB)
		if change != nil {
			change(witness)
		}
		return answer(asks, asOf(raw), witness)
	}
	databaseRight := answer(asks, asOf(stamp(rightDB.Add(time.Millisecond))), databaseWitness(rightPID, rightDB))
	witnessed := func(result identifierComparisonResult) int {
		count := 0
		for _, binding := range result.Bindings {
			if binding.Kind == "witnessed-clock" {
				count++
			}
		}
		return count
	}

	t.Run("process-witness-with-a-valid-alignment-record-binds", func(t *testing.T) {
		left := processLeft(stamp(inside), nil)
		result := compare(left, processRight)
		if !result.Equal {
			t.Fatalf("aligned process-clock values did not bind: %v", result.Differences)
		}
		if got := witnessed(result); got != 5 {
			t.Fatalf("bound %d mapped values, want the 5 of a timeline read with no window", got)
		}
		for _, side := range []identifierObservedAnswer{left, processRight} {
			root, err := decodeStrictJSON(side.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := identifierDefaultWindowError(root, []string{"$.window", "$.measures.window"}, "$.measures.computed_at"); err != nil {
				t.Fatalf("a consistent default window failed its derivations: %v", err)
			}
		}
	})
	t.Run("database-witness-binds", func(t *testing.T) {
		for _, target := range []string{"/api/v1/me/replies", "/api/v2/me/threads", asks} {
			left := answer(target, asOf(stamp(leftDB.Add(2*time.Millisecond))), databaseWitness(leftPID, leftDB))
			right := answer(target, asOf(stamp(rightDB.Add(time.Millisecond))), databaseWitness(rightPID, rightDB))
			result := compare(left, right)
			if !result.Equal || witnessed(result) != 1 {
				t.Fatalf("%s: aligned database-clock as_of did not bind once: %v", target, result.Differences)
			}
		}
	})

	offset := time.FixedZone("", int(time.Hour/time.Second))
	for _, control := range []struct {
		name, reason string
		left, right  identifierObservedAnswer
	}{
		{"process-value-before-its-witness", "before its witness", processLeft(stamp(leftStart.Add(-time.Nanosecond)), nil), processRight},
		{"process-value-after-its-witness", "after its witness", processLeft(stamp(leftStart.Add(5*time.Millisecond+time.Nanosecond)), nil), processRight},
		{"database-value-before-its-witness", "before its witness", databaseLeft(stamp(leftDB.Add(-time.Microsecond)), nil), databaseRight},
		{"database-value-after-its-witness", "after its witness", databaseLeft(stamp(leftDB.Add(5*time.Millisecond+time.Microsecond)), nil), databaseRight},
		{"missing-witness-on-the-left", "left mapped clock value has no witness", answer(timeline, timelineBody(leftTo, stamp(inside)), nil), processRight},
		{"missing-witness-on-the-right", "right mapped clock value has no witness", databaseLeft(stamp(leftDB.Add(time.Millisecond)), nil),
			identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: asOf(stamp(rightDB))}},
		{"mapped-value-with-no-witness-at-all", "no witness on either side", answer(asks, asOf(stamp(leftDB)), nil), answer(asks, asOf(stamp(rightDB)), nil)},
		{"non-utc-process-value", "is not UTC", processLeft(inside.In(offset).Format(time.RFC3339Nano), nil), processRight},
		{"non-utc-database-value", "is not UTC", databaseLeft(leftDB.Add(time.Millisecond).In(offset).Format(time.RFC3339Nano), nil), databaseRight},
		{"process-value-that-lost-precision", "lost precision", processLeft(stamp(leftStart.Add(100*time.Microsecond).Truncate(time.Millisecond)), nil), processRight},
		{"database-value-that-lost-precision", "lost precision", databaseLeft(stamp(leftDB.Add(100*time.Microsecond).Truncate(time.Millisecond)), nil), databaseRight},
		{"database-value-finer-than-its-microseconds", "finer than its native", databaseLeft(stamp(leftDB.Add(time.Millisecond+7)), nil), databaseRight},
		{"alignment-record-with-a-date-outside-its-bracket", "outside its bracket", processLeft(stamp(inside), func(w *identifierClockWitness) {
			w.Alignment.Healthz[1].Date = w.Alignment.Healthz[1].Before.Wall.Add(2 * time.Second).Format(http.TimeFormat)
		}), processRight},
		{"alignment-record-of-another-pid", "names pid 4999", processLeft(stamp(inside), func(w *identifierClockWitness) {
			w.Alignment = alignment(4999)
		}), processRight},
		{"alignment-record-of-a-process-the-harness-did-not-start", "not of the harness pid", processLeft(stamp(inside), func(w *identifierClockWitness) {
			w.Alignment.DispatchPPID = 1
		}), processRight},
		{"process-witness-whose-wall-end-is-before-its-start", "wall end", processLeft(stamp(inside), func(w *identifierClockWitness) {
			w.After.Wall = w.Before.Wall.Add(-time.Nanosecond)
		}), processRight},
		{"database-witness-offered-for-a-process-value", "not the producer's dispatch-process-realtime clock",
			answer(timeline, timelineBody(leftTo, stamp(inside)), databaseWitness(leftPID, leftStart)), processRight},
		{"stored-column-time-offered-as-the-database-witness", "is not select clock_timestamp()", databaseLeft(stamp(leftDB.Add(time.Millisecond)), func(w *identifierClockWitness) {
			w.Before.Source, w.After.Source = "asks.created_at", "asks.created_at"
		}), databaseRight},
		{"database-witness-of-another-instance", "instance identity", databaseLeft(stamp(leftDB.Add(time.Millisecond)), func(w *identifierClockWitness) {
			w.After.Instance.SystemIdentifier = "7400000000000000002"
		}), databaseRight},
		{"database-witness-on-another-database", "host, port and database", databaseLeft(stamp(leftDB.Add(time.Millisecond)), func(w *identifierClockWitness) {
			other := *w.WitnessDSN
			other.Database = "another_database"
			w.WitnessDSN = &other
		}), databaseRight},
	} {
		t.Run(control.name, func(t *testing.T) {
			failsFor(t, compare(control.left, control.right), control.reason)
		})
	}
	t.Run("mapped-output-offered-as-the-witness-of-computed-at", func(t *testing.T) {
		left := processLeft(stamp(inside), nil)
		value := left.Clocks["$.measures.computed_at"]
		offered := *value.Witness
		output := identifierClockReading{Source: "$.window.to", Wall: leftTo}
		offered.Before, offered.After = output, output
		value.Witness = &offered
		left.Clocks["$.measures.computed_at"] = value
		failsFor(t, compare(left, processRight), "a mapped output ($.window.to) cannot witness")
	})
	t.Run("default-window-derivations", func(t *testing.T) {
		for _, control := range []struct {
			name, reason string
			change       func(root map[string]any)
		}{
			{"from-is-not-to-less-168-hours", "is not its to less", func(root map[string]any) {
				for _, object := range []map[string]any{root["window"].(map[string]any), root["measures"].(map[string]any)["window"].(map[string]any)} {
					object["from"] = stamp(leftTo.Add(-identifierDefaultDeliveryWindow - time.Nanosecond))
				}
			}},
			{"window-objects-differ", "is not the same window", func(root map[string]any) {
				root["measures"].(map[string]any)["window"].(map[string]any)["to"] = stamp(leftTo.Add(time.Nanosecond))
			}},
			{"computed-at-before-to", "earlier than the window's to", func(root map[string]any) {
				root["measures"].(map[string]any)["computed_at"] = stamp(leftTo.Add(-time.Nanosecond))
			}},
		} {
			t.Run(control.name, func(t *testing.T) {
				root, err := decodeStrictJSON(timelineBody(leftTo, stamp(inside)))
				if err != nil {
					t.Fatal(err)
				}
				control.change(root.(map[string]any))
				err = identifierDefaultWindowError(root, []string{"$.window", "$.measures.window"}, "$.measures.computed_at")
				if err == nil || !strings.Contains(err.Error(), control.reason) {
					t.Fatalf("an inconsistent default window gave %v, want a refusal because of %q", err, control.reason)
				}
			})
		}
	})
	t.Run("head-framing-follows-the-candidates-its-own-witness-allows", func(t *testing.T) {
		second := start.Truncate(time.Second)
		for _, encoder := range []identifierClockEncoder{identifierEncoderJSONTime, identifierEncoderTimestampValue} {
			for _, window := range []struct {
				start, end time.Time
				want       []int
			}{
				{second, second.Add(time.Second), []int{20, 22, 23, 24, 25, 26, 27}},
				{second.Add(-time.Microsecond), second, []int{20, 27}},
				{leftDB, leftDB.Add(3 * time.Microsecond), []int{27}},
			} {
				got, err := identifierWindowWidths(window.start, window.end, time.Microsecond, encoder)
				if err != nil || !slices.Equal(got, window.want) {
					t.Fatalf("%s: microsecond instants in [%s, %s] encode to widths %v (err=%v), want %v",
						encoder, stamp(window.start), stamp(window.end), got, err, window.want)
				}
			}
		}
		withLength := func(obs identifierObservedAnswer) identifierObservedAnswer {
			obs.Header = obs.Header.Clone()
			obs.Header.Set("Content-Length", strconv.Itoa(len(obs.Body)))
			return obs
		}
		head := func(get identifierObservedAnswer, framing identifierHeadFraming, witness *identifierClockWitness) identifierObservedAnswer {
			obs := identifierObservedAnswer{Method: http.MethodHead, Status: get.Status, Header: get.Header.Clone(), PairedGET: &get,
				HeadVolatileTimestamps: []string{"$.as_of"}}
			obs.Header.Del("Content-Length")
			if framing.Length != "" {
				obs.Header.Set("Content-Length", framing.Length)
			}
			if framing.Encoding != "" {
				obs.Header.Set("Content-Encoding", framing.Encoding)
			}
			if witness != nil {
				obs.Clocks = identifierWitnessedClocks(identifierMappedClockPaths(http.MethodHead, asks), witness)
			}
			return obs
		}
		sized := func(length int) identifierHeadFraming { return identifierHeadFraming{Length: strconv.Itoa(length)} }
		failsBecause := func(t *testing.T, result identifierComparisonResult, reason string) {
			t.Helper()
			if result.Equal || !slices.ContainsFunc(result.Differences, func(d string) bool { return strings.Contains(d, reason) }) {
				t.Fatalf("want a failure because of %q, got equal=%t: %v", reason, result.Equal, result.Differences)
			}
		}
		headWitness := func(pid int, from, to time.Time, acceptEncoding string) *identifierClockWitness {
			witness := databaseWitness(pid, from)
			witness.After = database(to)
			witness.Exchange = &identifierWitnessedExchange{AcceptEncoding: acceptEncoding}
			return witness
		}
		// Each HEAD ran just before its paired GET, so its own window is earlier than the GET's and
		// holds no whole second, tenth or hundredth: its as_of could only have been 24 to 27 bytes.
		leftHeadFrom, rightHeadFrom := leftDB.Add(-10*time.Millisecond), rightDB.Add(-10*time.Millisecond)
		leftHeadWitness := func() *identifierClockWitness {
			return headWitness(leftPID, leftHeadFrom, leftHeadFrom.Add(5*time.Millisecond), "")
		}
		rightHeadWitness := headWitness(rightPID, rightHeadFrom, rightHeadFrom.Add(5*time.Millisecond), "")
		leftRaw, rightRaw := stamp(leftDB.Add(2*time.Millisecond)), stamp(rightDB.Add(time.Millisecond))
		leftGET := withLength(databaseLeft(leftRaw, nil))
		rightGET := withLength(databaseRight)
		width := len(leftRaw)
		rightHead := head(rightGET, sized(len(rightGET.Body)-len(rightRaw)+24), rightHeadWitness)

		result := compare(head(leftGET, sized(len(leftGET.Body)-width+25), leftHeadWitness()), rightHead)
		if !result.Equal {
			t.Fatalf("HEAD lengths of candidates their own witnesses allow did not compare: %v", result.Differences)
		}
		if !slices.ContainsFunc(result.Bindings, func(b identifierBindingRecord) bool {
			return b.Kind == "derived-head-content-length" && strings.Contains(b.Source, "widths=[24 25 26 27] accept-gzip=false server="+identifierFramingServerGo)
		}) {
			t.Fatalf("the HEAD framing audit does not name the widths of the HEAD's own window: %+v", result.Bindings)
		}
		t.Run("window-whose-encodings-exclude-the-head-length", func(t *testing.T) {
			for _, excluded := range []int{20, 23} {
				failsBecause(t, compare(head(leftGET, sized(len(leftGET.Body)-width+excluded), leftHeadWitness()), rightHead), "is no candidate answer's framing")
			}
		})
		t.Run("window-narrow-enough-for-one-width-allows-only-it", func(t *testing.T) {
			narrow := func() *identifierClockWitness {
				return headWitness(leftPID, leftDB, leftDB.Add(3*time.Microsecond), "")
			}
			if result := compare(head(leftGET, sized(len(leftGET.Body)), narrow()), rightHead); !result.Equal {
				t.Fatalf("the one width a narrow HEAD window allows did not compare: %v", result.Differences)
			}
			failsBecause(t, compare(head(leftGET, sized(len(leftGET.Body)-1), narrow()), rightHead), "is no candidate answer's framing")
		})
		t.Run("head-with-no-witness", func(t *testing.T) {
			failsBecause(t, compare(head(leftGET, sized(len(leftGET.Body)-width+25), nil), rightHead), "the HEAD has no witness")
		})
		t.Run("head-witness-of-another-instance", func(t *testing.T) {
			other := leftHeadWitness()
			other.After.Instance.SystemIdentifier = "7400000000000000002"
			failsBecause(t, compare(head(leftGET, sized(len(leftGET.Body)-width+25), other), rightHead), "instance identity")
		})
		t.Run("head-witness-that-records-no-exchange", func(t *testing.T) {
			unrecorded := leftHeadWitness()
			unrecorded.Exchange = nil
			failsBecause(t, compare(head(leftGET, sized(len(leftGET.Body)-width+25), unrecorded), rightHead), "records no exchange")
		})
		t.Run("head-answered-by-a-build-of-another-go-release", func(t *testing.T) {
			other := leftHeadWitness()
			other.Alignment.GoVersion = "go1.27.2"
			failsBecause(t, compare(head(leftGET, sized(len(leftGET.Body)-width+25), other), rightHead), "changed producer")
		})
		t.Run("undeclared-width-difference", func(t *testing.T) {
			undeclared := head(leftGET, sized(len(leftGET.Body)-width+25), leftHeadWitness())
			undeclared.HeadVolatileTimestamps = nil
			failsBecause(t, compare(undeclared, rightHead), "outside allowed lengths")
		})
		unmapped := leftGET
		unmapped.Clocks = nil
		at, err := time.Parse(time.RFC3339Nano, leftRaw)
		if err != nil {
			t.Fatal(err)
		}
		for _, control := range []struct {
			name     string
			bindings map[string]identifierTimestampBinding
		}{
			{"difference-on-a-route-that-is-not-mapped", nil},
			{"window-binding-cannot-authorize-a-volatile-head-length", map[string]identifierTimestampBinding{"$.as_of": {SourceColumn: "request-time"}}},
			{"preexisting-timestamp-cannot-authorize-a-volatile-head-length", map[string]identifierTimestampBinding{
				"$.as_of": {SourceColumn: "request-time", LeftExpected: at, RightExpected: at, Preexisting: true}}},
		} {
			t.Run(control.name, func(t *testing.T) {
				result := compareIdentifierAnswers(head(unmapped, sized(len(unmapped.Body)-1), leftHeadWitness()), head(unmapped, sized(len(unmapped.Body)), leftHeadWitness()),
					identifierComparisonConfig{Mode: compareBToH, TimestampPaths: control.bindings})
				failsBecause(t, result, "not a mapped clock value of the paired GET")
			})
		}
		t.Run("declared-path-absent-from-a-refusal-stays-exact", func(t *testing.T) {
			refusal := func(get identifierObservedAnswer) identifierObservedAnswer {
				get.Body = []byte("{\"code\":\"ACTOR_SESSION_MISMATCH\",\"error\":\"session mismatch\"}\n")
				return withLength(get)
			}
			left, right := refusal(leftGET), refusal(rightGET)
			if result := compare(head(left, sized(len(left.Body)), leftHeadWitness()), head(right, sized(len(right.Body)), rightHeadWitness)); !result.Equal {
				t.Fatalf("an exact HEAD of a refusal with no as_of did not compare: %v", result.Differences)
			}
			failsBecause(t, compare(head(left, sized(len(left.Body)-1), leftHeadWitness()), head(right, sized(len(right.Body)), rightHeadWitness)), "outside allowed lengths")
		})

		padded := func(raw string, pad int) []byte {
			return encode(map[string]any{"as_of": raw, "items": []any{strings.Repeat("x", pad)}})
		}
		candidateLength := func(width, pad int) int { return len(padded(strings.Repeat("9", width), pad)) }
		paddedGETs := func(pad int) (identifierObservedAnswer, identifierObservedAnswer) {
			return withLength(answer(asks, padded(leftRaw, pad), databaseWitness(leftPID, leftDB))),
				withLength(answer(asks, padded(rightRaw, pad), databaseWitness(rightPID, rightDB)))
		}
		compressed := func(raw string, pad int) identifierHeadFraming {
			var stream bytes.Buffer
			writer, err := gzip.NewWriterLevel(&stream, gzip.BestSpeed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write(padded(raw, pad)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			return identifierHeadFraming{Encoding: "gzip", Length: strconv.Itoa(stream.Len())}
		}
		t.Run("content-length-absent-where-a-candidate-passes-2048-bytes", func(t *testing.T) {
			// Widths 24 and 25 fit net/http's buffer and are sent with a Content-Length; 26 and 27 are not.
			pad := identifierBufferBeforeChunkingLength - candidateLength(25, 0)
			left, right := paddedGETs(pad)
			absentRight := head(right, identifierHeadFraming{}, rightHeadWitness)
			if result := compare(head(left, sized(identifierBufferBeforeChunkingLength), leftHeadWitness()), absentRight); !result.Equal {
				t.Fatalf("a HEAD of 2,048 bytes and one sent with no Content-Length did not compare: %v", result.Differences)
			}
			failsBecause(t, compare(head(left, sized(identifierBufferBeforeChunkingLength+1), leftHeadWitness()), absentRight), "is no candidate answer's framing")
			narrow := headWitness(leftPID, leftDB, leftDB.Add(3*time.Microsecond), "")
			if result := compare(head(left, identifierHeadFraming{}, narrow), absentRight); !result.Equal {
				t.Fatalf("a HEAD whose every candidate passes 2,048 bytes sent with no Content-Length did not compare: %v", result.Differences)
			}
			failsBecause(t, compare(head(left, sized(candidateLength(27, pad)), narrow), absentRight), "is no candidate answer's framing")
		})
		t.Run("gzip-caller-is-sent-the-gzip-stream-of-a-candidate-of-1024-bytes-or-more", func(t *testing.T) {
			const pad = 1100
			left, right := paddedGETs(pad)
			leftAt, rightAt := leftDB.Add(-3*time.Millisecond), rightDB.Add(-3*time.Millisecond)
			gzipRight := head(right, compressed(stamp(rightAt), pad), headWitness(rightPID, rightAt, rightAt, "gzip"))
			only := headWitness(leftPID, leftAt, leftAt, "gzip")
			if result := compare(head(left, compressed(stamp(leftAt), pad), only), gzipRight); !result.Equal {
				t.Fatalf("HEADs framed as their candidates' gzip streams did not compare: %v", result.Differences)
			}
			failsBecause(t, compare(head(left, sized(candidateLength(len(stamp(leftAt)), pad)), only), gzipRight), "is no candidate answer's framing")
			offByOne := compressed(stamp(leftAt), pad)
			length, err := strconv.Atoi(offByOne.Length)
			if err != nil {
				t.Fatal(err)
			}
			offByOne.Length = strconv.Itoa(length + 1)
			failsBecause(t, compare(head(left, offByOne, only), gzipRight), "is no candidate answer's framing")
			refuses := headWitness(leftPID, leftAt, leftAt, "gzip;q=0")
			failsBecause(t, compare(head(left, compressed(stamp(leftAt), pad), refuses), gzipRight), "is no candidate answer's framing")
		})
		t.Run("compression-threshold-between-candidates-frees-only-the-encoding-it-splits", func(t *testing.T) {
			// A 24-byte as_of leaves the candidate at 1,023 bytes, sent as it is; 25 to 27 bytes are compressed.
			pad := identifierCompressibleMinimum - candidateLength(25, 0)
			left, right := paddedGETs(pad)
			leftWitness := headWitness(leftPID, leftHeadFrom, leftHeadFrom.Add(5*time.Millisecond), "gzip")
			gzipRight := head(right, compressed(stamp(rightHeadFrom), pad), headWitness(rightPID, rightHeadFrom, rightHeadFrom.Add(5*time.Millisecond), "gzip"))
			if result := compare(head(left, sized(candidateLength(24, pad)), leftWitness), gzipRight); !result.Equal {
				t.Fatalf("a HEAD sent as it is and one compressed, each one of its candidates, did not compare: %v", result.Differences)
			}
			failsBecause(t, compare(head(left, identifierHeadFraming{Encoding: "gzip", Length: strconv.Itoa(candidateLength(24, pad))}, leftWitness), gzipRight),
				"is no candidate answer's framing")
			failsBecause(t, compare(head(left, sized(identifierCompressibleMinimum), leftWitness), gzipRight), "is no candidate answer's framing")
		})
		t.Run("content-encoding-stays-exact-where-no-candidates-straddle-the-threshold", func(t *testing.T) {
			const pad = 1100
			left, right := paddedGETs(pad)
			plainLeft := head(left, sized(candidateLength(25, pad)), leftHeadWitness())
			gzipRight := head(right, compressed(stamp(rightHeadFrom), pad), headWitness(rightPID, rightHeadFrom, rightHeadFrom.Add(5*time.Millisecond), "gzip"))
			failsBecause(t, compare(plainLeft, gzipRight), "header:Content-Encoding")
		})
	})
	t.Run("get-framing-follows-its-own-bytes", func(t *testing.T) {
		padded := func(raw string, pad int) []byte {
			return encode(map[string]any{"as_of": raw, "items": []any{strings.Repeat("x", pad)}})
		}
		get := func(pid int, from time.Time, body []byte, acceptEncoding string, framing identifierGETFraming) identifierObservedAnswer {
			witness := databaseWitness(pid, from)
			witness.Exchange = &identifierWitnessedExchange{Route: identifierFramedRoute(http.MethodGet, asks), AcceptEncoding: acceptEncoding, GoVersion: identifierFramingServerGo}
			if framing.TransferEncoding != "" {
				witness.Exchange.TransferEncoding = []string{framing.TransferEncoding}
			}
			obs := answer(asks, body, witness)
			if framing.Length != "" {
				obs.Header.Set("Content-Length", framing.Length)
			}
			if framing.Encoding != "" {
				obs.Header.Set("Content-Encoding", framing.Encoding)
			}
			return obs
		}
		sized := func(length int) identifierGETFraming { return identifierGETFraming{Length: strconv.Itoa(length)} }
		chunked := identifierGETFraming{TransferEncoding: "chunked"}
		failsBecause := func(t *testing.T, result identifierComparisonResult, reason string) {
			t.Helper()
			if result.Equal || !slices.ContainsFunc(result.Differences, func(d string) bool { return strings.Contains(d, reason) }) {
				t.Fatalf("want a failure because of %q, got equal=%t: %v", reason, result.Equal, result.Differences)
			}
		}
		// A 26-byte as_of on the left and a 27-byte one on the right put the two answers on either
		// side of net/http's 2,048-byte buffer.
		shortRaw, longRaw := stamp(leftDB.Add(2*time.Millisecond+4*time.Microsecond)), stamp(rightDB.Add(time.Millisecond))
		pad := identifierBufferBeforeChunkingLength - len(padded(shortRaw, 0))
		leftBody, rightBody := padded(shortRaw, pad), padded(longRaw, pad)
		if len(leftBody) != identifierBufferBeforeChunkingLength || len(rightBody) != identifierBufferBeforeChunkingLength+1 {
			t.Fatalf("the boundary answers are %d and %d bytes, want 2,048 and 2,049", len(leftBody), len(rightBody))
		}
		left := func(framing identifierGETFraming) identifierObservedAnswer {
			return get(leftPID, leftDB, leftBody, "", framing)
		}
		right := func(framing identifierGETFraming) identifierObservedAnswer {
			return get(rightPID, rightDB, rightBody, "", framing)
		}

		recorded := right(chunked)
		recorded.TransferEncoding = []string{"chunked"}
		result := compare(left(sized(identifierBufferBeforeChunkingLength)), recorded)
		if !result.Equal {
			t.Fatalf("answers of 2,048 and 2,049 bytes, each framed as its own bytes give it, did not compare: %v", result.Differences)
		}
		if !slices.ContainsFunc(result.Bindings, func(b identifierBindingRecord) bool {
			return b.Kind == "derived-get-framing" && strings.HasPrefix(b.Source, "left GET /api/v2/asks (api/v2_asks.go:741,769 listAsksV2) wire-bytes=2048 ") &&
				strings.Contains(b.Source, "within-30-bytes-of-2048")
		}) {
			t.Fatalf("the framing audit does not name the left answer's bytes and their nearness to the buffer: %+v", result.Bindings)
		}
		t.Run("a-framing-its-own-bytes-do-not-allow", func(t *testing.T) {
			for _, control := range []struct {
				name        string
				left, right identifierObservedAnswer
			}{
				{"2048-bytes-chunked", left(chunked), right(chunked)},
				{"2048-bytes-with-length-and-chunked", left(identifierGETFraming{Length: "2048", TransferEncoding: "chunked"}), right(chunked)},
				{"2048-bytes-with-a-wrong-length", left(sized(identifierBufferBeforeChunkingLength - 1)), right(chunked)},
				{"2049-bytes-with-a-length", left(sized(identifierBufferBeforeChunkingLength)), right(sized(identifierBufferBeforeChunkingLength + 1))},
				{"2049-bytes-neither-chunked-nor-with-a-length", left(sized(identifierBufferBeforeChunkingLength)), right(identifierGETFraming{})},
			} {
				t.Run(control.name, func(t *testing.T) {
					failsBecause(t, compare(control.left, control.right), "bytes give it")
				})
			}
		})
		t.Run("gzip-caller-sent-an-uncompressed-answer-of-1024-bytes-or-more", func(t *testing.T) {
			uncompressed := get(leftPID, leftDB, leftBody, "gzip", sized(identifierBufferBeforeChunkingLength))
			failsBecause(t, compare(uncompressed, right(chunked)), "left GET framing")
		})
		t.Run("answer-framed-by-a-build-of-another-go-release", func(t *testing.T) {
			other := left(sized(identifierBufferBeforeChunkingLength))
			for _, clock := range other.Clocks {
				clock.Witness.Exchange.GoVersion = "go1.27.2"
			}
			failsBecause(t, compare(other, right(chunked)), "changed producer")
		})
		t.Run("answers-the-rule-does-not-govern-keep-exact-framing", func(t *testing.T) {
			unrouted := right(chunked)
			for _, clock := range unrouted.Clocks {
				clock.Witness.Exchange.Route = ""
			}
			failsBecause(t, compare(left(sized(identifierBufferBeforeChunkingLength)), unrouted), "header:Content-Length presence mismatch")
			unexchanged := right(chunked)
			for _, clock := range unexchanged.Clocks {
				clock.Witness.Exchange = nil
			}
			failsBecause(t, compare(left(sized(identifierBufferBeforeChunkingLength)), unexchanged), "header:Content-Length presence mismatch")
		})
		t.Run("an-exchange-recorded-on-the-answer-governs-a-read-with-no-mapped-clock", func(t *testing.T) {
			body := func(lastError string) []byte {
				return encode(map[string]any{"last_error": lastError, "repo": "acme/widgets"})
			}
			settings := func(body []byte, framing identifierGETFraming) identifierObservedAnswer {
				obs := identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body,
					Exchange: &identifierWitnessedExchange{Route: identifierFramedRoute(http.MethodGet, "/api/v2/settings/delivery"), GoVersion: identifierFramingServerGo}}
				if framing.TransferEncoding != "" {
					obs.Exchange.TransferEncoding = []string{framing.TransferEncoding}
				}
				if framing.Length != "" {
					obs.Header.Set("Content-Length", framing.Length)
				}
				return obs
			}
			// One side keeps a short last_error and the other the long corrected value a permission
			// allows, so only the second passes net/http's buffer.
			short, long := body(strings.Repeat("b", 700)), body(strings.Repeat("h", 4500))
			permitted := identifierComparisonConfig{Mode: compareBToH, R4Permissions: []identifierR4Permission{{
				RuleID: "control-corrected-last-error", Path: "$.last_error", Check: func(left, right any) error { return nil },
			}}}
			result := compareIdentifierAnswers(settings(short, sized(len(short))), settings(long, chunked), permitted)
			if !result.Equal {
				t.Fatalf("permitted bodies, each framed as its own bytes give it, did not compare: %v", result.Differences)
			}
			if !slices.ContainsFunc(result.Bindings, func(b identifierBindingRecord) bool {
				return b.Kind == "derived-get-framing" && strings.Contains(b.Source, "right GET /api/v2/settings/delivery (api/settings_delivery.go:26,32 getDeliverySettings)")
			}) {
				t.Fatalf("the framing audit does not name the route and its writer: %+v", result.Bindings)
			}
			failsBecause(t, compareIdentifierAnswers(settings(short, sized(len(short))), settings(long, sized(len(long))), permitted), "right GET framing")
			failsBecause(t, compareIdentifierAnswers(settings(short, chunked), settings(long, chunked), permitted), "left GET framing")
			failsBecause(t, compareIdentifierAnswers(settings(short, sized(len(short))), settings(long, chunked), identifierComparisonConfig{Mode: compareBToH}),
				"header:Content-Length presence mismatch")
			unexchanged := func(obs identifierObservedAnswer) identifierObservedAnswer {
				obs.Exchange = nil
				return obs
			}
			failsBecause(t, compareIdentifierAnswers(unexchanged(settings(short, sized(len(short)))), unexchanged(settings(long, chunked)), permitted),
				"header:Content-Length presence mismatch")
		})
		t.Run("framed-routes-are-the-derived-reads-alone", func(t *testing.T) {
			for _, control := range []struct{ method, target, want string }{
				{http.MethodGet, "/api/v2/settings/delivery", "/api/v2/settings/delivery"},
				{http.MethodGet, "/api/v2/asks?waiting_on=me", "/api/v2/asks"},
				{http.MethodGet, "/api/v1/projects/acme/architecture", "/api/v1/projects/{key}/architecture"},
				{http.MethodGet, "/api/v2/delivery/timeline?from=2026-12-07T06%3A00%3A00Z&to=2026-12-14T06%3A00%3A00Z", "/api/v2/delivery/timeline"},
				{http.MethodGet, "/api/v2/asks?as_of=2026-12-14T06:00:00Z", ""},
				{http.MethodGet, "/api/v2/asks?as%5Fof=2026-12-14T06:00:00Z", ""},
				{http.MethodGet, "/api/v1/projects/acme/architecture-sources", ""},
				{http.MethodGet, "/api/v1/projects//architecture", ""},
				{http.MethodGet, "/api/v2/settings/delivery/extra", ""},
				{http.MethodPut, "/api/v2/settings/delivery", ""},
			} {
				if got := identifierFramedRoute(control.method, control.target); got != control.want {
					t.Errorf("%s %s reaches framed route %q, want %q", control.method, control.target, got, control.want)
				}
			}
		})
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
			res.differ(fmt.Sprintf("storage:%s presence mismatch: left=%v right=%v", k, lok, rok), identifierDifferenceFact{
				Kind: "storage", Location: "storage:" + k, Detail: "table digest presence mismatch",
				Left: identifierFactPresence(lok, lv), Right: identifierFactPresence(rok, rv),
			})
			continue
		}
		if lv != rv {
			res.differ(fmt.Sprintf("storage:%s digest mismatch: left=%s right=%s", k, lv, rv), identifierGeneratedFact("storage", "storage:"+k, "table digest mismatch", lv, rv))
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
			res.differ(fmt.Sprintf("effect:%s mismatch: left=%d(%v) right=%d(%v)", k, lv, lok, rv, rok), identifierDifferenceFact{
				Kind: "effect", Location: "effect:" + k, Detail: "effect count mismatch",
				Left: identifierFactPresence(lok, lv), Right: identifierFactPresence(rok, rv),
			})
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

		// A case's DeriveETag derives each side's tag from that side's own bytes, so it binds the
		// header where the bodies differ too, and the body difference stays reported at its own path.
		ownCfg := cfg
		ownCfg.DeriveETag = func(l, r identifierObservedAnswer) (string, string, string) {
			return computeBodyETag(l.Body), computeBodyETag(r.Body), "sha256 of each side's own body"
		}
		changedBody := fmt.Sprintf("{\"created_at\":%q,\"extra\":1}\n", rt.Format(time.RFC3339Nano))
		changed := makeObs(changedBody, rightTime, nil)
		changed.Header.Set("ETag", computeBodyETag([]byte(changedBody)))
		etagDiffers := func(res identifierComparisonResult) bool {
			return slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool { return f.Location == "header:Etag" })
		}
		differing := compareIdentifierAnswers(left, changed, ownCfg)
		if differing.Equal || etagDiffers(differing) || !slices.ContainsFunc(differing.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "header:Etag" && b.Kind == "derived-etag"
		}) || !slices.ContainsFunc(differing.facts, func(f identifierDifferenceFact) bool { return f.Location == "$.extra" }) {
			t.Fatalf("each side's own ETag must bind over bodies that differ, the body difference reported alone at its path: %v", differing.Differences)
		}
		changed.Header.Set("ETag", computeBodyETag([]byte(leftBody)))
		if !etagDiffers(compareIdentifierAnswers(left, changed, ownCfg)) {
			t.Fatal("a right ETag computed over the left body must fail")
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

	t.Run("r4-complete-comparison-correct-transformations-pass", func(t *testing.T) {
		tok := "R4IDLEFT\rR4IDRIGHT"
		pathTok := "/api/v1/issues/ACME-1/followers/R4PLEFT\rR4PRIGHT"
		titleTok := "Agent\rTitle"
		question := "Approve spec\r.md (version 1)?"
		bLink := "</api/v2/issues/ACME-1/followers/R4PLEFT%0DR4PRIGHT>; rel=\"successor-version\""
		hLink := "</api/v2/issues/{key}/followers/{session_id}>; rel=\"successor-version\""
		bReconcileErr := "GET https://api.github.com/repos/acme/widgets/actions/workflows/dep%0Dloy.yml/runs: 404 Not Found: raw body"
		hReconcileErr := "GET " + r4LoneCRPathWords + ": status 404"

		mustJSON := func(v any) string {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw) + "\n"
		}
		bRefusalBody := mustJSON(map[string]any{
			"code":       "NOT_REMOVABLE",
			"error":      fmt.Sprintf("topic %q cannot be removed", tok),
			"id":         "id-b-1",
			"created_at": leftTime.Format(time.RFC3339Nano),
		})
		hRefusalBody := mustJSON(map[string]any{
			"code":       "NOT_REMOVABLE",
			"error":      fmt.Sprintf("topic %q cannot be removed", r4LoneCRWords),
			"id":         "id-h-1",
			"created_at": rightTime.Format(time.RFC3339Nano),
		})

		bAskBody := mustJSON(map[string]any{
			"code":  "APPROVAL_WAITS_ON_HUMAN",
			"error": fmt.Sprintf("the approval request already waits on the human, asking %q, resolve it first", question),
		})
		hAskBody := mustJSON(map[string]any{
			"code":  "APPROVAL_WAITS_ON_HUMAN",
			"error": fmt.Sprintf("the approval request already waits on the human, asking %q, resolve it first", r4QuotedQuestionWords),
		})

		makeAns := func(status int, body string, ts time.Time, extra map[string]string) identifierObservedAnswer {
			h := http.Header{
				"Content-Type":   {"application/json"},
				"Content-Length": {strconv.Itoa(len(body))},
				"Date":           {ts.UTC().Format(http.TimeFormat)},
			}
			for k, v := range extra {
				h.Set(k, v)
			}
			return identifierObservedAnswer{
				Method:     http.MethodDelete,
				Status:     status,
				Header:     h,
				Body:       []byte(body),
				Window:     window,
				ServerTime: ts,
			}
		}

		bObs := r4Observation{
			Role: "B",
			Answers: map[string]identifierObservedAnswer{
				"refusal":  makeAns(http.StatusConflict, bRefusalBody, leftTime, map[string]string{"Link": bLink}),
				"approval": makeAns(http.StatusConflict, bAskBody, leftTime, nil),
			},
			Tables: map[string][]r4TableRow{
				"events": {
					{
						Key: "id=101",
						Columns: map[string]any{
							"id":            json.Number("101"),
							"created_at":    leftTime.Format(time.RFC3339Nano),
							"publish_error": "role holder " + tok + " unavailable",
							"payload": map[string]any{
								"title": titleTok,
								"state": "failed",
							},
						},
					},
				},
				"delivery_settings": {
					{
						Key: "singleton=1",
						Columns: map[string]any{
							"last_error": "workflow " + pathTok + ": " + bReconcileErr,
							"repo":       "acme/widgets",
						},
					},
				},
			},
			Logs: map[string][]r4LogEntry{
				"access": parseR4LogEntries([]string{
					fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=DELETE route="/api/v1/issues/{key}/followers/{session_id}" path=%q status=409`, leftTime.Format(time.RFC3339Nano), pathTok),
				}, window),
				"outbox": parseR4LogEntries([]string{
					fmt.Sprintf(`time=%s level=WARN msg="fallback refused" destination=%q reason="invalid"`, leftTime.Format(time.RFC3339Nano), tok),
				}, window),
			},
			Probes: map[string]int64{"listener_sends": 2, "github_requests": 1},
			Window: window,
		}

		hObs := r4Observation{
			Role: "H",
			Answers: map[string]identifierObservedAnswer{
				"refusal":  makeAns(http.StatusConflict, hRefusalBody, rightTime, map[string]string{"Link": hLink}),
				"approval": makeAns(http.StatusConflict, hAskBody, rightTime, nil),
			},
			Tables: map[string][]r4TableRow{
				"events": {
					{
						Key: "id=205",
						Columns: map[string]any{
							"id":            json.Number("205"),
							"created_at":    rightTime.Format(time.RFC3339Nano),
							"publish_error": "role holder " + r4LoneCRWords + " unavailable",
							"payload": map[string]any{
								"title": "Agent\nTitle",
								"state": "failed",
							},
						},
					},
				},
				"delivery_settings": {
					{
						Key: "singleton=1",
						Columns: map[string]any{
							"last_error": "workflow " + pathTok + ": " + hReconcileErr,
							"repo":       "acme/widgets",
						},
					},
				},
			},
			Logs: map[string][]r4LogEntry{
				"access": parseR4LogEntries([]string{
					fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=DELETE route="/api/v1/issues/{key}/followers/{session_id}" path="/api/v1/issues/{key}/followers/{session_id}" status=409`, rightTime.Format(time.RFC3339Nano)),
				}, window),
				"outbox": parseR4LogEntries([]string{
					fmt.Sprintf(`time=%s level=WARN msg="fallback refused" destination=%q reason="invalid"`, rightTime.Format(time.RFC3339Nano), r4LoneCRWords),
				}, window),
			},
			Probes: map[string]int64{"listener_sends": 2, "github_requests": 1},
			Window: window,
		}

		bObs.Logs["reconcile"] = parseR4LogEntries([]string{
			fmt.Sprintf(`time=%s level=WARN msg="reconcile failed" scope=%q`, leftTime.Format(time.RFC3339Nano), "workflow "+pathTok),
		}, window)
		hObs.Logs["reconcile"] = parseR4LogEntries([]string{
			fmt.Sprintf(`time=%s level=WARN msg="reconcile failed" scope=%q`, rightTime.Format(time.RFC3339Nano), "workflow "+r4LoneCRPathWords),
		}, window)

		binder := newIdentifierIDBinder()
		if err := binder.BindPair("101", "205", "events.id"); err != nil {
			t.Fatal(err)
		}
		if err := binder.BindPair("id-b-1", "id-h-1", "refusal.id"); err != nil {
			t.Fatal(err)
		}
		cfg := r4ComparisonConfig{
			Mode:     compareBToH,
			IDBinder: binder,
			AnswerConfigs: map[string]identifierComparisonConfig{
				"refusal": {
					IDPaths: map[string]string{"$.id": "refusal.id"},
					TimestampPaths: map[string]identifierTimestampBinding{
						"$.created_at": {SourceColumn: "refusal.created_at", LeftExpected: leftTime, RightExpected: rightTime},
					},
				},
			},
			TableIDPaths: map[string]string{"events.id": "events.id"},
			TableTimestamps: map[string]identifierTimestampBinding{
				"events.created_at": {SourceColumn: "events.created_at", LeftExpected: leftTime, RightExpected: rightTime},
			},
			LogTimestampAttrs: map[string]identifierTimestampBinding{
				"access.time":    {SourceColumn: "slog.time"},
				"outbox.time":    {SourceColumn: "slog.time"},
				"reconcile.time": {SourceColumn: "slog.time"},
			},
			Permitted: []r4PermittedTransform{
				{RuleID: "D26/topic", Location: r4JSONLocation("refusal", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tok, Quoted: true},
				{RuleID: "D08/link", Location: r4HeaderLocation("refusal", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: hLink},
				{RuleID: "T35/question", Location: r4JSONLocation("approval", "$.error"), Kind: r4TransformQuotedQuestionWords, Slot: question},
				{RuleID: "D32/publish-error", Location: r4TableLocation("events", "id=101", "publish_error"), Kind: r4TransformWholeIdentifier, Slot: tok},
				{RuleID: "D28/title", Location: r4TableLocation("events", "id=101", "payload.title"), Kind: r4TransformLoneCRToLF},
				{RuleID: "D14/bounded-view", Location: r4TableLocation("delivery_settings", "singleton=1", "last_error"), Kind: r4TransformBoundedReconcileView, Slot: bReconcileErr, Expected: hReconcileErr},
				{RuleID: "D13/access-path", Location: r4LogLocation("access", 0, "path"), Kind: r4TransformAccessLogPath, Expected: "/api/v1/issues/{key}/followers/{session_id}"},
				{RuleID: "D30/fallback-dest", Location: r4LogLocation("outbox", 0, "destination"), Kind: r4TransformWholeIdentifier},
				{RuleID: "D14/workflow-scope", Location: r4LogLocation("reconcile", 0, "scope"), Kind: r4TransformRequestPath, Slot: pathTok},
			},
		}

		res := compareR4BToH(bObs, hObs, cfg)
		if !res.Equal {
			t.Fatalf("valid R4 complete comparison must pass, got differences:\n  %s", strings.Join(res.Differences, "\n  "))
		}
		for _, rule := range []string{"D26/topic", "D08/link", "T35/question", "D32/publish-error", "D28/title", "D14/bounded-view", "D13/access-path", "D30/fallback-dest", "D14/workflow-scope"} {
			if !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Source == rule }) {
				t.Fatalf("missing audit binding for permitted R4 rule %s", rule)
			}
		}

		wAns := makeAns(http.StatusOK, `{"ok":true}`+"\n", leftTime, nil)
		bAnsWithRecip := makeAns(http.StatusOK, `{"ok":true,"write_recipients":{"known":true,"items":[],"event_ids":[]}}`+"\n", rightTime, nil)
		wObs := r4Observation{Role: "W", Answers: map[string]identifierObservedAnswer{"write": wAns}, Probes: map[string]int64{"listener_sends": 1}, Window: window}
		bRecipObs := r4Observation{Role: "B", Answers: map[string]identifierObservedAnswer{"write": bAnsWithRecip}, Probes: map[string]int64{"listener_sends": 1}, Window: window}
		wbRes := compareR4WToB(wObs, bRecipObs, r4ComparisonConfig{
			CompatRules: []identifierCompatibilityRule{{
				ID:                    "WB-1",
				Version:               wToBCompatibilityListV1Version,
				ExpectWriteRecipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}},
			}},
		})
		if !wbRes.Equal || wbRes.CompatList != wToBCompatibilityListV1Version {
			t.Fatalf("W-to-B with WB-1 must pass and record compat list v1: equal=%v list=%q diffs=%v", wbRes.Equal, wbRes.CompatList, wbRes.Differences)
		}
		if badWB := compareR4WToB(wObs, bRecipObs, r4ComparisonConfig{}); badWB.Equal {
			t.Fatal("W-to-B without compatibility list v1 rule must fail on write_recipients difference")
		}
		if badWB := compareR4WToB(bObs, hObs, r4ComparisonConfig{Permitted: cfg.Permitted[:1]}); badWB.Equal {
			t.Fatal("W-to-B must reject R4 permitted transforms")
		}
		badBH := cfg
		badBH.CompatRules = []identifierCompatibilityRule{{ID: "WB-1", Version: wToBCompatibilityListV1Version}}
		if res := compareR4BToH(bObs, hObs, badBH); res.Equal {
			t.Fatal("B-to-H must reject W-to-B compatibility rules")
		}
	})

	t.Run("r4-complete-comparison-rejects-h-equal-to-b-at-permitted-location", func(t *testing.T) {
		tok := "R4EQLEFT\rR4EQRIGHT"
		rawJSONBytes, err := json.Marshal(map[string]any{"code": "NOT_REMOVABLE", "error": fmt.Sprintf("topic %q cannot be removed", tok)})
		if err != nil {
			t.Fatal(err)
		}
		rawBody := string(rawJSONBytes) + "\n"
		ans := func(ts time.Time, link string) identifierObservedAnswer {
			return identifierObservedAnswer{
				Method: http.MethodDelete,
				Status: http.StatusConflict,
				Header: http.Header{
					"Content-Type":   {"application/json"},
					"Content-Length": {strconv.Itoa(len(rawBody))},
					"Date":           {ts.UTC().Format(http.TimeFormat)},
					"Link":           {link},
				},
				Body:       []byte(rawBody),
				Window:     window,
				ServerTime: ts,
			}
		}
		bLink := "</api/v2/issues/ACME-1/followers/R4EQLEFT%0DR4EQRIGHT>; rel=\"successor-version\""
		hLink := "</api/v2/issues/{key}/followers/{session_id}>; rel=\"successor-version\""
		makeObsPair := func() (r4Observation, r4Observation) {
			b := r4Observation{
				Role:    "B",
				Answers: map[string]identifierObservedAnswer{"refusal": ans(leftTime, bLink)},
				Tables:  map[string][]r4TableRow{"events": {{Key: "id=1", Columns: map[string]any{"publish_error": "holder " + tok}}}},
				Logs:    map[string][]r4LogEntry{"outbox": {{Attrs: map[string]any{"destination": tok}, Window: window}}},
				Window:  window,
			}
			h := r4Observation{
				Role:    "H",
				Answers: map[string]identifierObservedAnswer{"refusal": ans(rightTime, bLink)},
				Tables:  map[string][]r4TableRow{"events": {{Key: "id=1", Columns: map[string]any{"publish_error": "holder " + tok}}}},
				Logs:    map[string][]r4LogEntry{"outbox": {{Attrs: map[string]any{"destination": tok}, Window: window}}},
				Window:  window,
			}
			return b, h
		}

		for _, tc := range []struct {
			name string
			perm r4PermittedTransform
		}{
			{"json-path", r4PermittedTransform{RuleID: "R-json", Location: r4JSONLocation("refusal", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tok, Quoted: true}},
			{"header", r4PermittedTransform{RuleID: "R-hdr", Location: r4HeaderLocation("refusal", "Link"), Kind: r4TransformUnfilledSuccessorLink, Expected: hLink}},
			{"table-column", r4PermittedTransform{RuleID: "R-tbl", Location: r4TableLocation("events", "id=1", "publish_error"), Kind: r4TransformWholeIdentifier, Slot: tok}},
			{"log-attribute", r4PermittedTransform{RuleID: "R-log", Location: r4LogLocation("outbox", 0, "destination"), Kind: r4TransformWholeIdentifier}},
		} {
			b, h := makeObsPair()
			res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{tc.perm}})
			if res.Equal {
				t.Fatalf("%s: H equal to B at permitted location must fail", tc.name)
			}
		}
	})

	t.Run("r4-complete-comparison-rejects-undeclared-transformation", func(t *testing.T) {
		tok := "R4UNDLEFT\rR4UNDRIGHT"
		makeSimpleAns := func(ts time.Time, errText, link string) identifierObservedAnswer {
			body := fmt.Sprintf(`{"code":"NOT_REMOVABLE","error":%q}`+"\n", errText)
			return identifierObservedAnswer{
				Method: http.MethodDelete,
				Status: http.StatusConflict,
				Header: http.Header{
					"Content-Type":   {"application/json"},
					"Content-Length": {strconv.Itoa(len(body))},
					"Date":           {ts.UTC().Format(http.TimeFormat)},
					"Link":           {link},
				},
				Body:       []byte(body),
				Window:     window,
				ServerTime: ts,
			}
		}
		bLink := "</api/v2/issues/ACME-1/followers/R4UNDLEFT%0DR4UNDRIGHT>; rel=\"successor-version\""
		hLink := "</api/v2/issues/{key}/followers/{session_id}>; rel=\"successor-version\""
		baseB := r4Observation{
			Role:    "B",
			Answers: map[string]identifierObservedAnswer{"refusal": makeSimpleAns(leftTime, "holder "+tok, bLink)},
			Tables:  map[string][]r4TableRow{"events": {{Key: "id=1", Columns: map[string]any{"publish_error": "holder " + tok}}}},
			Logs:    map[string][]r4LogEntry{"outbox": {{Attrs: map[string]any{"destination": tok}, Window: window}}},
			Window:  window,
		}

		hJSON := baseB
		hJSON.Role = "H"
		hJSON.Answers = map[string]identifierObservedAnswer{"refusal": makeSimpleAns(rightTime, "holder "+r4LoneCRWords, bLink)}
		if res := compareR4BToH(baseB, hJSON, r4ComparisonConfig{}); res.Equal {
			t.Fatal("undeclared JSON transformation must fail")
		}

		hHdr := baseB
		hHdr.Role = "H"
		hHdr.Answers = map[string]identifierObservedAnswer{"refusal": makeSimpleAns(rightTime, "holder "+tok, hLink)}
		if res := compareR4BToH(baseB, hHdr, r4ComparisonConfig{}); res.Equal {
			t.Fatal("undeclared header transformation must fail")
		}

		hTbl := baseB
		hTbl.Role = "H"
		hTbl.Tables = map[string][]r4TableRow{"events": {{Key: "id=1", Columns: map[string]any{"publish_error": "holder " + r4LoneCRWords}}}}
		if res := compareR4BToH(baseB, hTbl, r4ComparisonConfig{}); res.Equal {
			t.Fatal("undeclared table-column transformation must fail")
		}

		hLog := baseB
		hLog.Role = "H"
		hLog.Logs = map[string][]r4LogEntry{"outbox": {{Attrs: map[string]any{"destination": r4LoneCRWords}, Window: window}}}
		if res := compareR4BToH(baseB, hLog, r4ComparisonConfig{}); res.Equal {
			t.Fatal("undeclared log-attribute transformation must fail")
		}
	})

	t.Run("r4-complete-comparison-rejects-corrupted-unrelated-member-and-absent-permitted", func(t *testing.T) {
		tok := "R4CORLEFT\rR4CORRIGHT"
		makeAns := func(ts time.Time, body string) identifierObservedAnswer {
			return identifierObservedAnswer{
				Method: http.MethodPost,
				Status: http.StatusConflict,
				Header: http.Header{
					"Content-Type":   {"application/json"},
					"Content-Length": {strconv.Itoa(len(body))},
					"Date":           {ts.UTC().Format(http.TimeFormat)},
				},
				Body:       []byte(body),
				Window:     window,
				ServerTime: ts,
			}
		}
		mustJSON := func(v any) string {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw) + "\n"
		}
		bBody := mustJSON(map[string]any{"code": "ISSUE_CLAIMED", "error": "held by " + tok, "keep": "exact"})
		hBody := mustJSON(map[string]any{"code": "ISSUE_CLAIMED", "error": "held by " + r4LoneCRWords, "keep": "exact"})
		perm := r4PermittedTransform{RuleID: "P16/holder", Location: r4JSONLocation("claim", "$.error"), Kind: r4TransformWholeIdentifier, Slot: tok}
		mkBase := func() (r4Observation, r4Observation) {
			b := r4Observation{
				Role:    "B",
				Answers: map[string]identifierObservedAnswer{"claim": makeAns(leftTime, bBody)},
				Tables:  map[string][]r4TableRow{"events": {{Key: "id=1", Columns: map[string]any{"state": "sent"}}}},
				Logs:    map[string][]r4LogEntry{"dispatch": {{Attrs: map[string]any{"level": "WARN", "route": "/claim"}, Window: window}}},
				Probes:  map[string]int64{"listener_sends": 1},
				Window:  window,
			}
			h := r4Observation{
				Role:    "H",
				Answers: map[string]identifierObservedAnswer{"claim": makeAns(rightTime, hBody)},
				Tables:  map[string][]r4TableRow{"events": {{Key: "id=1", Columns: map[string]any{"state": "sent"}}}},
				Logs:    map[string][]r4LogEntry{"dispatch": {{Attrs: map[string]any{"level": "WARN", "route": "/claim"}, Window: window}}},
				Probes:  map[string]int64{"listener_sends": 1},
				Window:  window,
			}
			return b, h
		}

		b, h := mkBase()
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm}}); !res.Equal {
			t.Fatalf("clean baseline must pass: %v", res.Differences)
		}

		b, h = mkBase()
		h.Answers["claim"] = makeAns(rightTime, `{"code":"ISSUE_CLAIMED","error":"held by `+r4LoneCRWords+`","keep":"corrupted"}`+"\n")
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm}}); res.Equal {
			t.Fatal("corrupted unrelated JSON member must fail")
		}

		b, h = mkBase()
		h.Answers["claim"] = makeAns(rightTime, `{"code":"ISSUE_CLAIMED","error":"held by `+r4LoneCRWords+`","keep":"exact","extra":true}`+"\n")
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm}}); res.Equal {
			t.Fatal("unknown JSON member must fail")
		}

		b, h = mkBase()
		h.Tables["events"] = []r4TableRow{{Key: "id=1", Columns: map[string]any{"state": "failed"}}}
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm}}); res.Equal {
			t.Fatal("corrupted unrelated table column must fail")
		}

		b, h = mkBase()
		h.Logs["dispatch"] = []r4LogEntry{{Attrs: map[string]any{"level": "WARN", "route": "/claim", "extra": "1"}, Window: window}}
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm}}); res.Equal {
			t.Fatal("extra log attribute must fail")
		}

		b, h = mkBase()
		h.Probes["listener_sends"] = 2
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm}}); res.Equal {
			t.Fatal("changed probe count must fail")
		}

		b, h = mkBase()
		b.Tables["events"][0].Columns["publish_error"] = nil
		h.Tables["events"][0].Columns["publish_error"] = nil
		absentNullPerm := r4PermittedTransform{RuleID: "D32/null", Location: r4TableLocation("events", "id=1", "publish_error"), Kind: r4TransformWholeIdentifier}
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm, absentNullPerm}}); res.Equal {
			t.Fatal("null -> null at permitted location without AllowAbsent must fail")
		}
		absentNullPerm.AllowAbsent = true
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm, absentNullPerm}}); !res.Equal {
			t.Fatalf("null -> null with AllowAbsent=true must pass: %v", res.Differences)
		}

		b, h = mkBase()
		missingPerm := r4PermittedTransform{RuleID: "D32/missing", Location: r4TableLocation("events", "id=1", "missing_col"), Kind: r4TransformWholeIdentifier}
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm, missingPerm}}); res.Equal {
			t.Fatal("missing -> missing at permitted location without AllowAbsent must fail")
		}
		missingPerm.AllowAbsent = true
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{perm, missingPerm}}); !res.Equal {
			t.Fatalf("missing -> missing with AllowAbsent=true must pass: %v", res.Differences)
		}
	})

	t.Run("r4-table-custom-permissions-enforce-exact-transform-and-uniqueness", func(t *testing.T) {
		const (
			key      = "login=person,key=d25-contention"
			holderID = "D25HOLDLEFT\rD25HOLDRIGHT"
			title    = "Origin\rTitle"
		)
		loc := r4TableLocation("request_keys", key, "response.error")
		bErr := fmt.Sprintf("claim held by %s while updating %q", holderID, title)
		hErr := fmt.Sprintf("claim held by %s while updating %q", r4LoneCRWords, r4StringLoneCRToLF(title))
		bResp := map[string]any{"code": "ISSUE_CLAIMED", "error": bErr}
		hResp := map[string]any{"code": "ISSUE_CLAIMED", "error": hErr}
		mkObs := func() (r4Observation, r4Observation) {
			b := r4Observation{
				Role: "B",
				Tables: map[string][]r4TableRow{
					"request_keys": {{
						Key: key,
						Columns: map[string]any{
							"status":   json.Number("409"),
							"response": maps.Clone(bResp),
						},
					}},
				},
				Window: window,
			}
			h := r4Observation{
				Role: "H",
				Tables: map[string][]r4TableRow{
					"request_keys": {{
						Key: key,
						Columns: map[string]any{
							"status":   json.Number("409"),
							"response": maps.Clone(hResp),
						},
					}},
				},
				Window: window,
			}
			return b, h
		}
		customCheck := func(left, right any) error {
			bVal, bOK := left.(string)
			hVal, hOK := right.(string)
			if !bOK || !hOK {
				return fmt.Errorf("expected string values, got left=%T right=%T", left, right)
			}
			quotedTitle := strconv.Quote(title)
			if !strings.Contains(bVal, holderID) {
				return fmt.Errorf("B value missing holder slot (b_sha=%s)", sha256HexString(bVal)[:16])
			}
			if !strings.Contains(bVal, quotedTitle) {
				return fmt.Errorf("B value missing title slot (b_sha=%s)", sha256HexString(bVal)[:16])
			}
			wantH := strings.ReplaceAll(bVal, holderID, r4LoneCRWords)
			wantH = strings.ReplaceAll(wantH, quotedTitle, strconv.Quote(r4StringLoneCRToLF(title)))
			if hVal == bVal {
				return fmt.Errorf("H equals B at D25/stored-contention (sha256=%s)", sha256HexString(hVal)[:16])
			}
			if hVal != wantH {
				return fmt.Errorf("H does not equal D25 composed transform(B) (h_sha=%s want_sha=%s)",
					sha256HexString(hVal)[:16], sha256HexString(wantH)[:16])
			}
			return nil
		}
		customPerm := r4TablePermission{
			RuleID:   "D25/stored-contention",
			Location: loc,
			Check:    customCheck,
		}

		for _, tc := range []struct {
			name        string
			mutate      func(b, h *r4Observation, cfg *r4ComparisonConfig)
			wantPass    bool
			wantDiffSub string
		}{
			{
				name:     "composed-two-component-transform-passes",
				wantPass: true,
			},
			{
				name: "undeclared-table-transformation-fails",
				mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
					cfg.TablePermissions = nil
				},
				wantDiffSub: "value mismatch",
			},
			{
				name: "corrupted-unrelated-column-fails",
				mutate: func(_, h *r4Observation, _ *r4ComparisonConfig) {
					h.Tables["request_keys"][0].Columns["status"] = json.Number("500")
				},
				wantDiffSub: "request_keys[" + key + "].status",
			},
			{
				name: "corrupted-unrelated-jsonb-member-fails",
				mutate: func(_, h *r4Observation, _ *r4ComparisonConfig) {
					h.Tables["request_keys"][0].Columns["response"].(map[string]any)["code"] = "OTHER_CODE"
				},
				wantDiffSub: "request_keys[" + key + "].response.code",
			},
			{
				name: "b-value-missing-declared-slot-fails",
				mutate: func(b, h *r4Observation, _ *r4ComparisonConfig) {
					clean := fmt.Sprintf("claim held by clean-holder while updating %q", title)
					b.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = clean
					h.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = strings.ReplaceAll(clean, strconv.Quote(title), strconv.Quote(r4StringLoneCRToLF(title)))
				},
				wantDiffSub: "missing holder slot",
			},
			{
				name: "h-equal-to-b-fails",
				mutate: func(_, h *r4Observation, _ *r4ComparisonConfig) {
					h.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = bErr
				},
				wantDiffSub: "H equals B",
			},
			{
				name: "h-missing-second-component-transform-fails",
				mutate: func(_, h *r4Observation, _ *r4ComparisonConfig) {
					partial := strings.ReplaceAll(bErr, holderID, r4LoneCRWords)
					h.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = partial
				},
				wantDiffSub: "does not equal D25 composed transform",
			},
			{
				name: "duplicate-fixed-and-custom-at-same-location-refused",
				mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
					cfg.Permitted = []r4PermittedTransform{{
						RuleID: "D25/fixed-holder", Location: loc, Kind: r4TransformWholeIdentifier, Slot: holderID,
					}}
				},
				wantDiffSub: "duplicate permitted R4 location",
			},
			{
				name: "duplicate-custom-permissions-at-same-location-refused",
				mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
					cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{
						RuleID: "D25/duplicate", Location: loc, Check: customCheck,
					})
				},
				wantDiffSub: "duplicate permitted R4 location",
			},
			{
				name: "absent-location-without-allow-absent-fails",
				mutate: func(b, h *r4Observation, _ *r4ComparisonConfig) {
					delete(b.Tables["request_keys"][0].Columns["response"].(map[string]any), "error")
					delete(h.Tables["request_keys"][0].Columns["response"].(map[string]any), "error")
				},
				wantDiffSub: "was absent on both",
			},
			{
				name: "null-location-without-allow-absent-fails",
				mutate: func(b, h *r4Observation, _ *r4ComparisonConfig) {
					b.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = nil
					h.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = nil
				},
				wantDiffSub: "without AllowAbsent",
			},
			{
				name: "non-table-location-refused",
				mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
					cfg.TablePermissions = []r4TablePermission{{
						RuleID: "D25/wrong-kind", Location: r4JSONLocation("claim", "$.error"), Check: customCheck,
					}}
				},
				wantDiffSub: "requires table-column location",
			},
			{
				name: "nil-check-refused",
				mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
					cfg.TablePermissions = []r4TablePermission{{
						RuleID: "D25/nil-check", Location: loc,
					}}
				},
				wantDiffSub: "requires non-nil Check",
			},
			{
				name: "w-to-b-forbids-custom-table-permissions",
				mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
					cfg.Mode = compareWToB
				},
				wantDiffSub: "forbids R4 permitted transformations",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b, h := mkObs()
				cfg := r4ComparisonConfig{
					Mode:             compareBToH,
					TablePermissions: []r4TablePermission{customPerm},
				}
				if tc.mutate != nil {
					tc.mutate(&b, &h, &cfg)
				}
				var res identifierComparisonResult
				if cfg.Mode == compareWToB {
					res = compareR4WToB(b, h, cfg)
				} else {
					res = compareR4BToH(b, h, cfg)
				}
				if res.Equal != tc.wantPass {
					t.Fatalf("equal=%t, want %t: %v", res.Equal, tc.wantPass, res.Differences)
				}
				if tc.wantPass {
					if !slices.ContainsFunc(res.Bindings, func(rec identifierBindingRecord) bool {
						return rec.Path == loc.canonicalPath() && rec.Kind == "r4-permission" && rec.Source == "D25/stored-contention"
					}) {
						t.Fatalf("missing audited r4-permission binding at %s: %+v", loc.canonicalPath(), res.Bindings)
					}
				} else if tc.wantDiffSub != "" {
					joined := strings.Join(res.Differences, "; ")
					if !strings.Contains(joined, tc.wantDiffSub) {
						t.Fatalf("differences %q missing expected diagnostic %q", joined, tc.wantDiffSub)
					}
				}
			})
		}
		t.Run("allow-absent-accepts-both-absent-and-both-null", func(t *testing.T) {
			allowPerm := customPerm
			allowPerm.AllowAbsent = true

			b, h := mkObs()
			delete(b.Tables["request_keys"][0].Columns["response"].(map[string]any), "error")
			delete(h.Tables["request_keys"][0].Columns["response"].(map[string]any), "error")
			res := compareR4BToH(b, h, r4ComparisonConfig{TablePermissions: []r4TablePermission{allowPerm}})
			if !res.Equal {
				t.Fatalf("absent on both sides with AllowAbsent=true must pass: %v", res.Differences)
			}
			if !slices.ContainsFunc(res.Bindings, func(rec identifierBindingRecord) bool {
				return rec.Path == loc.canonicalPath() && rec.Kind == "r4-permission-absent" && rec.Source == "D25/stored-contention"
			}) {
				t.Fatalf("missing r4-permission-absent binding: %+v", res.Bindings)
			}

			b, h = mkObs()
			b.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = nil
			h.Tables["request_keys"][0].Columns["response"].(map[string]any)["error"] = nil
			if res := compareR4BToH(b, h, r4ComparisonConfig{TablePermissions: []r4TablePermission{allowPerm}}); !res.Equal {
				t.Fatalf("null on both sides with AllowAbsent=true must pass: %v", res.Differences)
			}
		})
	})

	t.Run("r4-table-jsonb-compatibility-is-location-scoped", func(t *testing.T) {
		decode := func(raw string) map[string]any {
			t.Helper()
			value, err := decodeStrictJSON([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			return value.(map[string]any)
		}
		const key = "login=person,key=1"
		location := r4TableLocation("request_keys", key, "response")
		rule := r4TableCompatibilityRule{
			Location: location,
			JSONPath: "$.stored",
			Rule: identifierCompatibilityRule{
				ID: "WB-1", Version: wToBCompatibilityListV1Version,
				ExpectWriteRecipients: &expectedWriteRecipients{Known: true},
			},
		}
		observations := func() (r4Observation, r4Observation) {
			w := r4Observation{Role: "W", Tables: map[string][]r4TableRow{
				"request_keys": {{Key: key, Columns: map[string]any{
					"response": decode(`{"stored":{"ok":true},"keep":"exact"}`),
					"recovery": decode(`{"keep":"unchanged"}`),
				}}},
			}}
			b := r4Observation{Role: "B", Tables: map[string][]r4TableRow{
				"request_keys": {{Key: key, Columns: map[string]any{
					"response": decode(`{"stored":{"ok":true,"write_recipients":{"known":true,"items":[],"event_ids":[]}},"keep":"exact"}`),
					"recovery": decode(`{"keep":"unchanged"}`),
				}}},
			}}
			return w, b
		}
		for _, tc := range []struct {
			name   string
			mutate func(w, b *r4Observation, cfg *r4ComparisonConfig)
			pass   bool
		}{
			{name: "declared-column", pass: true},
			{name: "undeclared-column", mutate: func(w, b *r4Observation, _ *r4ComparisonConfig) {
				w.Tables["request_keys"][0].Columns["recovery"] = w.Tables["request_keys"][0].Columns["response"]
				b.Tables["request_keys"][0].Columns["recovery"] = b.Tables["request_keys"][0].Columns["response"]
			}},
			{name: "undeclared-row", mutate: func(w, b *r4Observation, _ *r4ComparisonConfig) {
				w.Tables["request_keys"] = append(w.Tables["request_keys"], r4TableRow{Key: "login=person,key=2", Columns: w.Tables["request_keys"][0].Columns})
				b.Tables["request_keys"] = append(b.Tables["request_keys"], r4TableRow{Key: "login=person,key=2", Columns: b.Tables["request_keys"][0].Columns})
			}},
			{name: "undeclared-json-path", mutate: func(w, b *r4Observation, _ *r4ComparisonConfig) {
				wResponse := w.Tables["request_keys"][0].Columns["response"].(map[string]any)
				bResponse := b.Tables["request_keys"][0].Columns["response"].(map[string]any)
				wResponse["other"] = wResponse["stored"]
				bResponse["other"] = bResponse["stored"]
			}},
			{name: "unknown-member", mutate: func(_, b *r4Observation, _ *r4ComparisonConfig) {
				stored := b.Tables["request_keys"][0].Columns["response"].(map[string]any)["stored"].(map[string]any)
				stored["extra"] = true
			}},
			{name: "rule-not-exercised", mutate: func(w, b *r4Observation, _ *r4ComparisonConfig) {
				b.Tables["request_keys"] = w.Tables["request_keys"]
			}},
			{name: "missing-scope", mutate: func(w, b *r4Observation, _ *r4ComparisonConfig) {
				delete(w.Tables["request_keys"][0].Columns, "response")
				delete(b.Tables["request_keys"][0].Columns, "response")
			}},
			{name: "corrupted-write-recipients", mutate: func(_, b *r4Observation, _ *r4ComparisonConfig) {
				stored := b.Tables["request_keys"][0].Columns["response"].(map[string]any)["stored"].(map[string]any)
				stored["write_recipients"].(map[string]any)["known"] = false
			}},
			{name: "unapproved-version", mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
				cfg.TableCompatRules[0].Rule.Version = "unapproved"
			}},
			{name: "b-to-h-forbidden", mutate: func(_, _ *r4Observation, cfg *r4ComparisonConfig) {
				cfg.Mode = compareBToH
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w, b := observations()
				cfg := r4ComparisonConfig{Mode: compareWToB, TableCompatRules: []r4TableCompatibilityRule{rule}}
				if tc.mutate != nil {
					tc.mutate(&w, &b, &cfg)
				}
				var result identifierComparisonResult
				if cfg.Mode == compareBToH {
					result = compareR4BToH(w, b, cfg)
				} else {
					result = compareR4WToB(w, b, cfg)
				}
				if result.Equal != tc.pass {
					t.Fatalf("equal=%t, want %t: %v", result.Equal, tc.pass, result.Differences)
				}
				if tc.pass && !slices.ContainsFunc(result.Bindings, func(binding identifierBindingRecord) bool {
					return binding.Kind == "compat" && binding.Source == "WB-1" &&
						binding.Path == "table:request_keys["+key+"].response.stored.write_recipients"
				}) {
					t.Fatalf("missing positive WB-1 binding at declared column and JSON path: %v", result.Bindings)
				}
			})
		}
	})

	t.Run("compatibility-list-v1-constructors-enforce-exact-entries", func(t *testing.T) {
		const (
			preferHeader = `return=representation; include="dispatch-recipients"`
			canonicalHdr = "Dispatch-Canonical-Write-Value"
		)
		knownEmpty := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
		knownSub := expectedWriteRecipients{
			Known:    true,
			Items:    []expectedRecipientItem{{Kind: "session", ID: "ses-sub-a", State: "subscribed"}},
			EventIDs: []int64{42},
		}
		knownSubJSON := `{"known":true,"items":[{"kind":"session","id":"ses-sub-a","state":"subscribed"}],"event_ids":[42]}`
		knownEmptyJSON := `{"known":true,"items":[],"event_ids":[]}`
		unknownEmptyJSON := `{"known":false,"items":[],"event_ids":[]}`

		makeAns := func(status int, body string, ts time.Time, headers map[string][]string) identifierObservedAnswer {
			h := http.Header{"Date": {ts.UTC().Format(http.TimeFormat)}}
			if len(body) > 0 {
				h.Set("Content-Type", "application/json")
				h.Set("Content-Length", strconv.Itoa(len(body)))
			}
			for k, vals := range headers {
				if vals == nil {
					h.Del(k)
				} else {
					h[http.CanonicalHeaderKey(k)] = slices.Clone(vals)
				}
			}
			return identifierObservedAnswer{
				Method:     http.MethodPost,
				Status:     status,
				Header:     h,
				Body:       []byte(body),
				Window:     window,
				ServerTime: ts,
			}
		}
		baseVary := map[string][]string{"Vary": {"Accept-Encoding", "Dispatch-Trees"}}
		preferVary := map[string][]string{"Vary": {"Accept-Encoding", "Dispatch-Trees", "Prefer"}}
		replayHdr := map[string][]string{"Idempotency-Replayed": {"?1"}}

		type pairCase struct {
			name      string
			w, b      identifierObservedAnswer
			rule      identifierCompatibilityRule
			wrongRule identifierCompatibilityRule
			extraBad  func(b *identifierObservedAnswer)
			noDiff    bool
		}

		wb1W := makeAns(http.StatusOK, `{"ok":true}`+"\n", leftTime, nil)
		wb1B := makeAns(http.StatusOK, `{"ok":true,"write_recipients":`+knownEmptyJSON+`}`+"\n", rightTime, nil)

		wb2W204 := makeAns(http.StatusNoContent, "", leftTime, baseVary)
		wb2B204 := makeAns(http.StatusNoContent, "", rightTime, preferVary)
		wb2WArr := makeAns(http.StatusOK, `[{"repo":"acme/widgets"}]`+"\n", leftTime, baseVary)
		wb2BArr := makeAns(http.StatusOK, `[{"repo":"acme/widgets"}]`+"\n", rightTime, preferVary)

		wb3B204 := makeAns(http.StatusOK, `{"value":null,"write_recipients":`+knownSubJSON+`}`+"\n", rightTime, map[string][]string{
			"Vary": {"Accept-Encoding", "Dispatch-Trees", "Prefer"}, "Preference-Applied": {preferHeader},
		})
		wb3BArr := makeAns(http.StatusOK, `{"value":[{"repo":"acme/widgets"}],"write_recipients":`+knownEmptyJSON+`}`+"\n", rightTime, map[string][]string{
			"Vary": {"Accept-Encoding", "Dispatch-Trees", "Prefer"}, "Preference-Applied": {preferHeader},
		})

		wb4BNoPref204 := makeAns(http.StatusNoContent, "", rightTime, map[string][]string{"Vary": {"Prefer", "Prefer"}})
		wb4BNoPrefArr := makeAns(http.StatusOK, `[{"repo":"acme/widgets"}]`, rightTime, map[string][]string{"Vary": {"Prefer", "Prefer"}})
		wb4BPref204 := makeAns(http.StatusOK, `{"value":null,"write_recipients":`+knownSubJSON+`}`+"\n", rightTime, map[string][]string{
			"Vary": {"Prefer", "Prefer"}, "Preference-Applied": {preferHeader},
		})
		wb4BPrefArr := makeAns(http.StatusOK, `{"value":[{"repo":"acme/widgets"}],"write_recipients":`+knownEmptyJSON+`}`+"\n", rightTime, map[string][]string{
			"Vary": {"Prefer", "Prefer"}, "Preference-Applied": {preferHeader},
		})

		wb5W := makeAns(http.StatusOK, `{"key":"ACME-1"}`+"\n", leftTime, replayHdr)
		wb5B := makeAns(http.StatusOK, `{"key":"ACME-1","write_recipients":`+knownSubJSON+`}`+"\n", rightTime, replayHdr)

		wb6bW := makeAns(http.StatusOK, `{"issue":{"key":"ACME-1"},"changed":true}`+"\n", leftTime, replayHdr)
		wb6bB := makeAns(http.StatusOK, `{"issue":{"key":"ACME-1"},"changed":true,"write_recipients":`+unknownEmptyJSON+`}`+"\n", rightTime, replayHdr)
		wb6bWRes := makeAns(http.StatusOK, `{"issue":{"key":"ACME-1"},"changed":true}`+"\n", leftTime, nil)
		wb6bBRes := makeAns(http.StatusOK, `{"issue":{"key":"ACME-1"},"changed":true,"write_recipients":`+unknownEmptyJSON+`}`+"\n", rightTime, nil)

		wb7WOmit := makeAns(http.StatusOK, `{"id":"step-1","answers":{},"generation":1}`+"\n", leftTime, nil)
		wb7BOmit := makeAns(http.StatusOK, `{"id":"step-1","answers":{},"profile":null,"generation":1}`+"\n", rightTime, nil)
		wb7BValid := makeAns(http.StatusOK, `{"id":"step-1","answers":{},"profile":"rebuilt","generation":1}`+"\n", rightTime, nil)
		wb7BInvalid := makeAns(http.StatusBadRequest, `{"code":"`+contracts.StepInputCode+`","error":"step input: profile \"has space\" is not an agent's text: printable ASCII with no space, from 1 to 128 characters"}`+"\n", rightTime, nil)

		wb8W403 := makeAns(http.StatusForbidden, `{"code":"THREAD_FORBIDDEN","error":"session ses-caller is not in this direct conversation: its root targets another session and it has not replied in it"}`+"\n", leftTime, nil)
		wb8BNoRepl := makeAns(http.StatusForbidden, `{"code":"THREAD_FORBIDDEN","error":"session ses-caller is not in this direct conversation and did not replace its original recipient"}`+"\n", rightTime, nil)
		wb8BConfirmed := makeAns(http.StatusOK, `{"message":{"id":"msg-1"},"replies":[],"replaced_session":"ses-orig"}`+"\n", rightTime, nil)
		wb8BPending := makeAns(http.StatusServiceUnavailable, `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener cannot yet read which sessions replaced ses-orig, so Dispatch cannot tell whether this session may answer this delivery"}`+"\n", rightTime, nil)
		wb8B503 := makeAns(http.StatusServiceUnavailable, `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not say which sessions replaced ses-orig, so Dispatch cannot tell whether this session may answer this delivery: envoy listener unavailable: GET /v1/sessions/ses-orig/successors returned 503: envoy: the message bus did not answer"}`+"\n", rightTime, nil)

		cases := []pairCase{
			{
				name: "WB-1-fresh-object", w: wb1W, b: wb1B,
				rule:      wb1FreshObjectWriteRecipients(knownEmpty),
				wrongRule: wb5KeptObjectKeyReplay(knownEmpty),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("X-Extra", "1") },
			},
			{
				name: "WB-2-204", w: wb2W204, b: wb2B204,
				rule:      wb2UnkeyedNoPreferVary(),
				wrongRule: wb3UnkeyedPreferEnvelope(knownSub),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("Preference-Applied", preferHeader) },
			},
			{
				name: "WB-2-array", w: wb2WArr, b: wb2BArr,
				rule:      wb2UnkeyedNoPreferVary(),
				wrongRule: wb4KeyedWireNoPrefer(false),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`[{"repo":"other/repo"}]` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-3-204-envelope", w: wb2W204, b: wb3B204,
				rule:      wb3UnkeyedPreferEnvelope(knownSub),
				wrongRule: wb4KeyedWirePreferEnvelope(true, knownSub),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`{"value":null,"write_recipients":` + knownSubJSON + `,"extra":1}` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-3-array-envelope", w: wb2WArr, b: wb3BArr,
				rule:      wb3UnkeyedPreferEnvelope(knownEmpty),
				wrongRule: wb2UnkeyedNoPreferVary(),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`{"value":[{"repo":"other/repo"}],"write_recipients":` + knownEmptyJSON + `}` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-4-wire-no-prefer-204", w: wb2W204, b: wb4BNoPref204,
				rule:      wb4KeyedWireNoPrefer(true),
				wrongRule: wb2UnkeyedNoPreferVary(),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set(canonicalHdr, "No Content") },
			},
			{
				name: "WB-4-wire-no-prefer-array-no-lf", w: wb2WArr, b: wb4BNoPrefArr,
				rule:      wb4KeyedWireNoPrefer(false),
				wrongRule: wb2UnkeyedNoPreferVary(),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = append(slices.Clone(b.Body), '\n')
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-4-wire-prefer-204", w: wb2W204, b: wb4BPref204,
				rule:      wb4KeyedWirePreferEnvelope(true, knownSub),
				wrongRule: wb3UnkeyedPreferEnvelope(knownSub),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set(canonicalHdr, "No Content") },
			},
			{
				name: "WB-4-wire-prefer-array", w: wb2WArr, b: wb4BPrefArr,
				rule:      wb4KeyedWirePreferEnvelope(false, knownEmpty),
				wrongRule: wb3UnkeyedPreferEnvelope(knownEmpty),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("X-Extra", "1") },
			},
			{
				name: "WB-5-kept-object-replay", w: wb5W, b: wb5B,
				rule:      wb5KeptObjectKeyReplay(knownSub),
				wrongRule: wb1FreshObjectWriteRecipients(knownSub),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`{"key":"ACME-2","write_recipients":` + knownSubJSON + `}` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-6a-recovery-known", w: wb5W, b: wb5B,
				rule:      wb6aRecoveryKeyReplayKnown(knownSub),
				wrongRule: wb6bStatusChangeRecoveryUnknown(false),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Del("Idempotency-Replayed") },
			},
			{
				name: "WB-6b-lost-answer-unknown", w: wb6bW, b: wb6bB,
				rule:      wb6bStatusChangeRecoveryUnknown(false),
				wrongRule: wb6bStatusChangeRecoveryUnknown(true),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`{"issue":{"key":"ACME-1"},"changed":false,"write_recipients":` + unknownEmptyJSON + `}` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-6b-resumed-unknown", w: wb6bWRes, b: wb6bBRes,
				rule:      wb6bStatusChangeRecoveryUnknown(true),
				wrongRule: wb6dLegacyStatusChangeKeyUnknown(),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("Idempotency-Replayed", "?1") },
			},
			{
				name: "WB-6c-legacy-post-derived", w: wb5W, b: wb5B,
				rule:      wb6cLegacyPostKeyReplayDerived(knownSub),
				wrongRule: wb6dLegacyStatusChangeKeyUnknown(),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("X-Extra", "1") },
			},
			{
				name: "WB-6d-legacy-status-unknown", w: wb6bW, b: wb6bB,
				rule:      wb6dLegacyStatusChangeKeyUnknown(),
				wrongRule: wb6aRecoveryKeyReplayKnown(knownSub),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Del("Idempotency-Replayed") },
			},
			{
				name: "WB-7-profile-omitted", w: wb7WOmit, b: wb7BOmit,
				rule:      wb7StepProfileOmitted("$"),
				wrongRule: wb7StepProfileValid("rebuilt", "$"),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`{"id":"step-1","answers":{},"profile":null,"generation":2}` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-7-profile-valid", w: wb7WOmit, b: wb7BValid,
				rule:      wb7StepProfileValid("rebuilt", "$"),
				wrongRule: wb7StepProfileOmitted("$"),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`{"id":"step-1","answers":{},"profile":"rebuilt","generation":1,"extra":true}` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-7-profile-invalid", w: wb7WOmit, b: wb7BInvalid,
				rule:      wb7StepProfileInvalid("has space"),
				wrongRule: wb7StepProfileOmitted("$"),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("X-Extra", "1") },
			},
			{
				name: "WB-8-no-replacement", w: wb8W403, b: wb8BNoRepl,
				rule:      wb8DirectMessageNoReplacement("ses-caller"),
				wrongRule: wb8DirectMessagePendingRead("ses-caller", "ses-orig"),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("X-Extra", "1") },
			},
			{
				name: "WB-8-confirmed-replacement", w: wb8W403, b: wb8BConfirmed,
				rule:      wb8DirectMessageConfirmedReplacement("ses-caller", "ses-orig"),
				wrongRule: wb8DirectMessageNoReplacement("ses-caller"),
				extraBad: func(b *identifierObservedAnswer) {
					b.Body = []byte(`{"message":{"id":"msg-1"},"replies":[],"replaced_session":"ses-orig","extra":1}` + "\n")
					b.Header.Set("Content-Length", strconv.Itoa(len(b.Body)))
				},
			},
			{
				name: "WB-8-pending-read", w: wb8W403, b: wb8BPending,
				rule:      wb8DirectMessagePendingRead("ses-caller", "ses-orig"),
				wrongRule: wb8DirectMessageListener503("ses-caller", "ses-orig"),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("X-Extra", "1") },
			},
			{
				name: "WB-8-listener-503", w: wb8W403, b: wb8B503,
				rule:      wb8DirectMessageListener503("ses-caller", "ses-orig"),
				wrongRule: wb8DirectMessagePendingRead("ses-caller", "ses-orig"),
				extraBad:  func(b *identifierObservedAnswer) { b.Header.Set("X-Extra", "1") },
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if res := compareIdentifierAnswers(tc.w, tc.b, identifierComparisonConfig{Mode: compareWToB, CompatRules: []identifierCompatibilityRule{tc.rule}}); !res.Equal {
					t.Fatalf("exact entry difference must pass under %s: %v", tc.rule.ID, res.Differences)
				}
				if res := compareIdentifierAnswers(tc.w, tc.b, identifierComparisonConfig{Mode: compareWToB, CompatRules: []identifierCompatibilityRule{tc.wrongRule}}); res.Equal {
					t.Fatalf("difference must fail under wrong entry %s", tc.wrongRule.ID)
				}
				badB := tc.b
				badB.Header = tc.b.Header.Clone()
				badB.Body = slices.Clone(tc.b.Body)
				tc.extraBad(&badB)
				if res := compareIdentifierAnswers(tc.w, badB, identifierComparisonConfig{Mode: compareWToB, CompatRules: []identifierCompatibilityRule{tc.rule}}); res.Equal {
					t.Fatalf("extra unrelated change under %s must fail", tc.rule.ID)
				}
				// Absence of the entry's own difference (W == B) must fail.
				if res := compareIdentifierAnswers(tc.w, tc.w, identifierComparisonConfig{Mode: compareWToB, CompatRules: []identifierCompatibilityRule{tc.rule}}); res.Equal {
					t.Fatalf("missing entry difference (W == B) must fail under %s", tc.rule.ID)
				}
			})
		}

		// Stored table-row constructors: WB-1 stored response and WB-4 stored canonical envelope (204 and array).
		t.Run("WB-1-and-WB-4-stored-table-rules", func(t *testing.T) {
			decode := func(raw string) any {
				t.Helper()
				v, err := decodeStrictJSON([]byte(raw))
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			const pk = "login=person,key=wb4"
			wRow := r4Observation{Role: "W", Tables: map[string][]r4TableRow{
				"request_keys": {{Key: pk, Columns: map[string]any{
					"status":   json.Number("204"),
					"headers":  decode(`{"Vary":["Accept-Encoding","Dispatch-Trees"]}`),
					"response": nil,
				}}},
			}}
			bRow := r4Observation{Role: "B", Tables: map[string][]r4TableRow{
				"request_keys": {{Key: pk, Columns: map[string]any{
					"status":   json.Number("200"),
					"headers":  decode(`{"Content-Type":["application/json"],"Dispatch-Canonical-Write-Value":["No Content"],"Preference-Applied":["return=representation; include=\"dispatch-recipients\""],"Vary":["Prefer"]}`),
					"response": decode(`{"value":null,"write_recipients":` + knownSubJSON + `}`),
				}}},
			}}
			rules := []r4TableCompatibilityRule{
				wb4StoredStatusTableRule(r4TableLocation("request_keys", pk, "status")),
				wb4StoredHeadersTableRule(r4TableLocation("request_keys", pk, "headers"), true, true),
				wb4StoredResponseTableRule(r4TableLocation("request_keys", pk, "response"), "$", true, knownSub),
			}
			if res := compareR4WToB(wRow, bRow, r4ComparisonConfig{TableCompatRules: rules}); !res.Equal {
				t.Fatalf("WB-4 stored 204 canonical row must pass: %v", res.Differences)
			}
			// Wrong rule (WB-1 stored) must fail on WB-4 envelope row.
			wrongRules := []r4TableCompatibilityRule{
				wb4StoredStatusTableRule(r4TableLocation("request_keys", pk, "status")),
				wb4StoredHeadersTableRule(r4TableLocation("request_keys", pk, "headers"), true, true),
				wb1StoredResponseTableRule(r4TableLocation("request_keys", pk, "response"), "$", knownSub),
			}
			if res := compareR4WToB(wRow, bRow, r4ComparisonConfig{TableCompatRules: wrongRules}); res.Equal {
				t.Fatal("WB-4 stored canonical envelope must fail under WB-1 stored rule")
			}
			// Extra unrelated header in stored headers must fail.
			badHeadersB := r4Observation{Role: "B", Tables: map[string][]r4TableRow{
				"request_keys": {{Key: pk, Columns: map[string]any{
					"status":   json.Number("200"),
					"headers":  decode(`{"Content-Type":["application/json"],"Dispatch-Canonical-Write-Value":["No Content"],"Preference-Applied":["return=representation; include=\"dispatch-recipients\""],"Vary":["Prefer"],"X-Extra":["1"]}`),
					"response": decode(`{"value":null,"write_recipients":` + knownSubJSON + `}`),
				}}},
			}}
			if res := compareR4WToB(wRow, badHeadersB, r4ComparisonConfig{TableCompatRules: rules}); res.Equal {
				t.Fatal("extra stored header under WB-4 stored rule must fail")
			}
			// B-to-H must forbid stored rules.
			if res := compareR4BToH(wRow, bRow, r4ComparisonConfig{TableCompatRules: rules}); res.Equal {
				t.Fatal("B-to-H must refuse WB-4 stored rules")
			}
		})
	})

	t.Run("head-404-no-route-adds-one-byte-for-method-name", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			hint string
		}{
			{"v1-NOT_FOUND", "NOT_FOUND", "GET /api/v1 lists every route"},
			{"v2-NO_ROUTE", "NO_ROUTE", "GET /api/v2 lists every route"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				getBody := fmt.Sprintf(`{"code":%q,"error":"no route for GET /api/v1/me/asks/by-session","hint":%q}`+"\n", tc.code, tc.hint)
				getObs := identifierObservedAnswer{
					Method: http.MethodGet,
					Status: http.StatusNotFound,
					Header: http.Header{
						"Content-Type":   {"application/json"},
						"Content-Length": {strconv.Itoa(len(getBody))},
						"Date":           {leftTime.UTC().Format(http.TimeFormat)},
					},
					Body:       []byte(getBody),
					Window:     window,
					ServerTime: leftTime,
				}
				makeHead := func(delta int) identifierObservedAnswer {
					cp := getObs
					return identifierObservedAnswer{
						Method: http.MethodHead,
						Status: http.StatusNotFound,
						Header: http.Header{
							"Content-Type":   {"application/json"},
							"Content-Length": {strconv.Itoa(len(getBody) + delta)},
							"Date":           {leftTime.UTC().Format(http.TimeFormat)},
						},
						Window:     window,
						ServerTime: leftTime,
						PairedGET:  &cp,
					}
				}
				diffs, bindings, _ := checkHEADContentLengthAgainstPairedGET("W", makeHead(1), getObs, identifierComparisonConfig{})
				if len(diffs) != 0 {
					t.Fatalf("HEAD 404 +1 byte must pass, got diffs: %v", diffs)
				}
				if !slices.ContainsFunc(bindings, func(b identifierBindingRecord) bool {
					return b.Path == "header:Content-Length" && b.Kind == "derived-head-content-length" && strings.Contains(b.Source, "not-found-method-name")
				}) {
					t.Fatalf("HEAD 404 +1 must record not-found-method-name binding, got %+v", bindings)
				}
				if diffs, _, _ := checkHEADContentLengthAgainstPairedGET("W", makeHead(0), getObs, identifierComparisonConfig{}); len(diffs) == 0 {
					t.Fatal("HEAD 404 +0 bytes on no-route must fail")
				}
				if diffs, _, _ := checkHEADContentLengthAgainstPairedGET("W", makeHead(2), getObs, identifierComparisonConfig{}); len(diffs) == 0 {
					t.Fatal("HEAD 404 +2 bytes on no-route must fail")
				}
			})
		}
	})

	t.Run("difference-inventory-records-without-protected-values", func(t *testing.T) {
		tok := identifierSideTokenPair{FieldID: "title", Left: "INVSIDELEFTTOKEN", Right: "INVSIDERIGHTTOKEN"}
		protected := tok.Left + "\r" + tok.Right
		swapped := tok.Right + "\r" + tok.Left
		const fixtureWord = "acmefixture"
		answer := func(ts time.Time, body string, extra map[string]string) identifierObservedAnswer {
			h := http.Header{
				"Content-Type":   {"application/json"},
				"Content-Length": {strconv.Itoa(len(body))},
				"Date":           {ts.UTC().Format(http.TimeFormat)},
			}
			for k, v := range extra {
				h.Set(k, v)
			}
			return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: h, Body: []byte(body), Window: window, ServerTime: ts}
		}
		mustBody := func(v map[string]any) string {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw) + "\n"
		}
		readLines := func(t *testing.T, path string) []map[string]any {
			t.Helper()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var out []map[string]any
			for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
				if line == "" {
					continue
				}
				var rec map[string]any
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				out = append(out, rec)
			}
			return out
		}
		recordAt := func(t *testing.T, recs []map[string]any, location string) map[string]any {
			t.Helper()
			for _, rec := range recs {
				if rec["location"] == location {
					return rec
				}
			}
			t.Fatalf("no difference record at %s in %v", location, recs)
			return nil
		}
		side := func(rec map[string]any, name string) map[string]any { return rec[name].(map[string]any) }

		t.Run("unexplained-difference-produces-a-record", func(t *testing.T) {
			dir := t.TempDir()
			inv, err := newIdentifierDifferenceInventory(dir)
			if err != nil {
				t.Fatal(err)
			}
			wObs := answer(leftTime, mustBody(map[string]any{"id": "0195d1a0-3242-7000-8000-0000000000a1", "title": protected, "state": "open"}), nil)
			bObs := answer(rightTime, mustBody(map[string]any{"id": "0195d1a0-3242-7000-8000-0000000000a1", "title": swapped, "state": "open", "needs": []any{}}), map[string]string{"Cache-Control": "no-store"})
			cfg := identifierComparisonConfig{Mode: compareWToB}
			unrecorded := compareIdentifierAnswers(wObs, bObs, cfg)

			fake := &fakeInventoryT{name: "TestIdentifierRefusalsLive/r4/inventory-control/write"}
			inv.bind(fake, "request")
			res := compareIdentifierAnswers(wObs, bObs, cfg)
			bToH := compareIdentifierAnswers(wObs, bObs, identifierComparisonConfig{Mode: compareBToH})
			fake.end()
			if res.Equal || !slices.Equal(res.Differences, unrecorded.Differences) {
				t.Fatalf("recording must not change the comparison: recorded=%v unrecorded=%v", res.Differences, unrecorded.Differences)
			}
			if bToH.Equal || !slices.Equal(bToH.Differences, unrecorded.Differences) {
				t.Fatalf("B-to-H comparison must keep every difference: %v", bToH.Differences)
			}
			if _, err := inv.writeSummary(map[string]string{"mode": "unit"}); err != nil {
				t.Fatal(err)
			}

			recs := readLines(t, filepath.Join(dir, idRefInventoryDifferencesFile))
			if len(recs) != len(res.Differences) {
				t.Fatalf("got %d records for %d W-to-B differences (B-to-H must not be recorded): %v", len(recs), len(res.Differences), recs)
			}
			for _, rec := range recs {
				if rec["case_id"] != fake.name || rec["mode"] != string(compareWToB) || rec["compat_list"] != wToBCompatibilityListV1Version {
					t.Fatalf("record lacks case, mode or list version: %v", rec)
				}
			}
			needs := recordAt(t, recs, "$.needs")
			if needs["kind"] != "json-member" || side(needs, "left")["class"] != idRefInventoryClassAbsent || side(needs, "right")["class"] != idRefInventoryClassLiteral || fmt.Sprint(side(needs, "right")["literal"]) != "[]" {
				t.Fatalf("added empty array must be recorded as absent on W and the literal [] on B: %v", needs)
			}
			cache := recordAt(t, recs, "header:Cache-Control")
			if side(cache, "left")["present"] != false || fmt.Sprint(side(cache, "right")["literal"]) != "[no-store]" {
				t.Fatalf("added header must be recorded with its literal value: %v", cache)
			}
			title := recordAt(t, recs, "$.title")
			for _, name := range []string{"left", "right"} {
				s := side(title, name)
				if s["class"] != idRefInventoryClassFixture || s["literal"] != nil || len(s["sha256"].(string)) != 16 {
					t.Fatalf("protected value must be recorded as fixture-bound with a digest only: %v", title)
				}
			}
			cases := readLines(t, filepath.Join(dir, idRefInventoryCasesFile))
			if len(cases) != 1 || cases[0]["status"] != "compared" || cases[0]["w_to_b_comparisons"] != float64(1) || cases[0]["unexplained_differences"] != float64(len(recs)) {
				t.Fatalf("compared case record must count the one W-to-B comparison and its differences: %v", cases)
			}
		})

		t.Run("protected-value-never-appears-in-a-record", func(t *testing.T) {
			dir := t.TempDir()
			inv, err := newIdentifierDifferenceInventory(dir)
			if err != nil {
				t.Fatal(err)
			}
			inv.protect(fixtureWord)
			fake := &fakeInventoryT{name: "TestIdentifierRefusalsLive/r4/inventory-control/protected"}
			inv.bind(fake, "request")

			wAns := answer(leftTime, mustBody(map[string]any{"owner": fixtureWord, "title": protected}), map[string]string{"Link": "</api/v1/x/" + protected + ">"})
			bAns := answer(rightTime, mustBody(map[string]any{"owner": fixtureWord + "s", "title": swapped}), map[string]string{"Link": "</api/v1/x/" + swapped + ">"})
			leakingRule := identifierCompatibilityRule{ID: "WB-1", Version: wToBCompatibilityListV1Version, WireCheck: func(_, _ identifierObservedAnswer, _ *identifierComparisonResult) error {
				return fmt.Errorf("wire check saw %q", protected)
			}}
			if res := compareIdentifierAnswers(wAns, bAns, identifierComparisonConfig{Mode: compareWToB, CompatRules: []identifierCompatibilityRule{leakingRule}}); res.Equal {
				t.Fatal("answers carrying protected differences must not compare equal")
			}
			w := r4Observation{Role: "W", Window: window,
				Answers: map[string]identifierObservedAnswer{"claim": wAns},
				Tables: map[string][]r4TableRow{
					"events": {{Key: "id=1", Columns: map[string]any{"payload": map[string]any{protected: "kept", "title": protected}}}},
					"issues": {{Key: "key=" + protected, Columns: map[string]any{"title": protected}}},
				},
				Logs:   map[string][]r4LogEntry{"dispatch": {{Attrs: map[string]any{"msg": "expiry notice for " + protected}}}},
				Probes: map[string]int64{"listener_sends": 1},
			}
			b := r4Observation{Role: "B", Window: window,
				Answers: map[string]identifierObservedAnswer{"claim": bAns},
				Tables: map[string][]r4TableRow{
					"events": {{Key: "id=1", Columns: map[string]any{"payload": map[string]any{protected: "changed", "title": swapped, "needs": []any{}}}}},
					"issues": {{Key: "key=" + swapped, Columns: map[string]any{"title": swapped}}},
				},
				Logs:   map[string][]r4LogEntry{"dispatch": {{Attrs: map[string]any{"msg": "expiry notice for " + swapped}}}},
				Probes: map[string]int64{"listener_sends": 2},
			}
			if res := compareR4WToB(w, b, r4ComparisonConfig{}); res.Equal {
				t.Fatal("observations carrying protected differences must not compare equal")
			}
			fake.end()
			if _, err := inv.writeSummary(map[string]string{"mode": "unit"}); err != nil {
				t.Fatal(err)
			}

			recs := readLines(t, filepath.Join(dir, idRefInventoryDifferencesFile))
			for _, location := range []string{"table:events[#" + sha256HexString("id=1")[:12] + "].payload.needs", "log:dispatch[0].msg", "effect:listener_sends", "answer:claim:header:Link", "answer:claim:$.owner"} {
				recordAt(t, recs, location)
			}
			if owner := recordAt(t, recs, "answer:claim:$.owner"); side(owner, "left")["class"] != idRefInventoryClassFixture {
				t.Fatalf("a registered fixture value must be classed fixture-bound, not printed: %v", owner)
			}
			if !slices.ContainsFunc(recs, func(rec map[string]any) bool {
				return rec["kind"] == "compat-rule" && strings.Contains(rec["detail"].(string), "WB-1") && len(rec["message_sha256"].(string)) == 16
			}) {
				t.Fatalf("a rule failure without a structured check must still be recorded, naming its rule: %v", recs)
			}
			for _, name := range []string{idRefInventoryDifferencesFile, idRefInventoryCasesFile, idRefInventorySummaryFile} {
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				for _, raw := range []string{tok.Left, tok.Right, fixtureWord} {
					if bytes.Contains(data, []byte(raw)) {
						t.Fatalf("%s holds a protected value (sha256=%s)", name, sha256HexString(raw)[:16])
					}
				}
				lines := strings.Split(string(data), "\n")
				if findings := scanDispatchLogLines(lines, identifierLeakScanConfig{CaseID: "inventory/" + name, Tokens: []identifierSideTokenPair{tok}}); len(findings) != 0 {
					t.Fatalf("%s: layered scanner found protected side tokens: %s", name, formatLeakFindingsSummary(findings))
				}
			}
		})

		t.Run("case-ending-before-comparison-yields-not-compared", func(t *testing.T) {
			dir := t.TempDir()
			inv, err := newIdentifierDifferenceInventory(dir)
			if err != nil {
				t.Fatal(err)
			}
			parent := &fakeInventoryT{name: "TestIdentifierRefusalsLive/fam"}
			inv.bind(parent, "family")
			ends := []struct {
				fake   *fakeInventoryT
				phase  string
				noWToB string
				reason string
			}{
				{fake: &fakeInventoryT{name: "TestIdentifierRefusalsLive/fam/start", failed: true}, phase: "start", reason: "ended-by-start-failure"},
				{fake: &fakeInventoryT{name: "TestIdentifierRefusalsLive/fam/migration", failed: true}, phase: "migration", reason: "ended-by-migration-failure"},
				{fake: &fakeInventoryT{name: "TestIdentifierRefusalsLive/fam/sign-in", failed: true}, phase: "sign-in", reason: "ended-by-sign-in-failure"},
				{fake: &fakeInventoryT{name: "TestIdentifierRefusalsLive/fam/snapshot", failed: true}, phase: "snapshot", reason: "ended-by-harness-failure"},
				{fake: &fakeInventoryT{name: "TestIdentifierRefusalsLive/fam/skipped", skipped: true}, phase: "request", reason: "skipped"},
				{fake: &fakeInventoryT{name: "TestIdentifierRefusalsLive/warning-build/x/lone-cr"}, phase: "request", noWToB: "warning-build runs W alone", reason: idRefInventoryNoWToBReason},
			}
			for _, e := range ends {
				inv.bind(e.fake, e.phase)
				if e.noWToB != "" {
					inv.markNotCompared(inv.bind(e.fake, ""), idRefInventoryNoWToBReason, e.noWToB)
				}
				e.fake.end()
			}
			parent.end()
			inv.notComparedCase("inventory/issue-labels-create-v9", "not-built-at-head", "no registered builder")
			sum, err := inv.writeSummary(nil)
			if err != nil {
				t.Fatal(err)
			}

			cases := readLines(t, filepath.Join(dir, idRefInventoryCasesFile))
			byID := map[string]map[string]any{}
			for _, rec := range cases {
				byID[rec["case_id"].(string)] = rec
			}
			if _, ok := byID[parent.name]; ok {
				t.Fatalf("a case whose subtests are cases must not be listed itself: %v", byID[parent.name])
			}
			for _, e := range ends {
				rec, ok := byID[e.fake.name]
				if !ok || rec["status"] != "not-compared" || rec["reason"] != e.reason {
					t.Fatalf("%s must be listed as not compared with reason %s, got %v", e.fake.name, e.reason, rec)
				}
			}
			if rec := byID["inventory/issue-labels-create-v9"]; rec == nil || rec["reason"] != "not-built-at-head" {
				t.Fatalf("an entry with no builder must be listed as not built at this head: %v", rec)
			}
			if sum.CasesCompared != 0 || sum.CasesNotCompared != len(ends)+1 || sum.NotComparedByReason["not-built-at-head"] != 1 {
				t.Fatalf("summary must count every not-compared case by reason: %+v", sum)
			}
			if data, err := os.ReadFile(filepath.Join(dir, idRefInventoryCasesFile)); err != nil || sum.Files[idRefInventoryCasesFile] != sha256HexString(string(data)) {
				t.Fatalf("summary must hold the cases file digest (err=%v)", err)
			}
			if _, err := newIdentifierDifferenceInventory(dir); err == nil {
				t.Fatal("a directory holding an earlier run's summary must be refused")
			}
		})

		t.Run("refusal-build-w-to-b-records-unexplained-difference-and-binds-generated-ids", func(t *testing.T) {
			const wID, bID = "0195d1a0-3242-7000-8000-0000000000b1", "0195d1a0-3242-7000-8000-0000000000b2"
			caseName := "TestIdentifierRefusalsLive/refusal-build/issue-labels-create-v1/ordinary"
			wCreated, bCreated := leftTime.UTC().Format(time.RFC3339Nano), rightTime.UTC().Format(time.RFC3339Nano)
			wObs := answer(leftTime, mustBody(map[string]any{"id": wID, "created_at": wCreated, "state": "open"}), nil)
			bObs := answer(rightTime, mustBody(map[string]any{"id": bID, "created_at": bCreated, "state": "open", "needs": []any{}}), nil)
			idPaths := map[string]string{"$.id": "issues.id"}
			// The case's binder, run on W and B, holds B's source value on the right; W's comes from
			// the source check.
			tsPaths := map[string]identifierTimestampBinding{"$.created_at": {SourceColumn: "issues.created_at", RightExpected: rightTime, Preexisting: true}}
			record := func(t *testing.T, rows map[string]bool) []map[string]any {
				t.Helper()
				dir := t.TempDir()
				inv, err := newIdentifierDifferenceInventory(dir)
				if err != nil {
					t.Fatal(err)
				}
				stored := func(side, source string, value any) bool {
					if tv, ok := value.(time.Time); ok {
						value = tv.UTC().Format(time.RFC3339Nano)
					}
					return rows[side+" "+source+" "+fmt.Sprint(value)]
				}
				fake := &fakeInventoryT{name: caseName}
				inv.bind(fake, "request")
				if res := compareIdentifierAnswers(wObs, bObs, identifierRefusalBuildWToBConfig(wObs, bObs, identifierRefusalBuildWToB{IDPaths: idPaths, TimestampPaths: tsPaths, Stored: stored})); res.Equal {
					t.Fatal("the added member must leave W and B unequal")
				}
				fake.end()
				if _, err := inv.writeSummary(nil); err != nil {
					t.Fatal(err)
				}
				return readLines(t, filepath.Join(dir, idRefInventoryDifferencesFile))
			}
			hasLocation := func(recs []map[string]any, location string) bool {
				return slices.ContainsFunc(recs, func(rec map[string]any) bool { return rec["location"] == location })
			}

			stored := map[string]bool{"W issues.id " + wID: true, "B issues.id " + bID: true, "W issues.created_at " + wCreated: true}
			recs := record(t, stored)
			if needs := recordAt(t, recs, "$.needs"); needs["case_id"] != caseName || side(needs, "right")["class"] != idRefInventoryClassLiteral {
				t.Fatalf("an unexplained refusal-build W-to-B difference must be recorded under its case: %v", needs)
			}
			if hasLocation(recs, "$.id") || hasLocation(recs, "$.created_at") {
				t.Fatalf("a generated ID and timestamp bound to their source columns must produce no record: %v", recs)
			}

			delete(stored, "W issues.id "+wID)
			unbound := recordAt(t, record(t, stored), "$.id")
			if unbound["kind"] != "generated-id" || side(unbound, "left")["class"] != idRefInventoryClassGenerated || side(unbound, "right")["class"] != idRefInventoryClassGenerated {
				t.Fatalf("an ID W does not store must stay unbound and be recorded as a generated ID: %v", unbound)
			}
			stored["B issues.id "+wID] = true
			if !hasLocation(record(t, stored), "$.id") {
				t.Fatal("W's ID held in B's database, not W's, must stay unbound")
			}
			stored["W issues.id "+wID] = true
			delete(stored, "W issues.created_at "+wCreated)
			stored["B issues.created_at "+wCreated] = true
			if !hasLocation(record(t, stored), "$.created_at") {
				t.Fatal("W's timestamp held in B's database, not W's, must stay unbound")
			}
		})

		t.Run("uncompared-areas-are-not-no-difference", func(t *testing.T) {
			dir := t.TempDir()
			inv, err := newIdentifierDifferenceInventory(dir)
			if err != nil {
				t.Fatal(err)
			}
			obs := answer(leftTime, `{"state":"open"}`+"\n", nil)
			fullAnswer := obs
			fullAnswer.Storage = map[string]string{"issues": "same-digest"}
			fullAnswer.Effects = map[string]int64{"listener_sends": 0}
			full := r4Observation{
				Answers: map[string]identifierObservedAnswer{"write": fullAnswer},
				Tables:  map[string][]r4TableRow{},
				Logs:    map[string][]r4LogEntry{},
				Probes:  map[string]int64{},
			}
			missingLogs := full
			missingLogs.Logs = nil
			wantCases := map[string][]string{
				"TestIdentifierRefusalsLive/refusal-build/issue-labels-create-v1/ordinary": {"effects", "logs", "probes", "storage", "tables"},
				"TestIdentifierRefusalsLive/r4/full":                                       {},
				"TestIdentifierRefusalsLive/r4/missing-logs":                               {"logs"},
				"TestIdentifierRefusalsLive/r4/unattributed":                               {"effects", "logs", "probes", "storage", "tables"},
			}
			refusalCase := &fakeInventoryT{name: "TestIdentifierRefusalsLive/refusal-build/issue-labels-create-v1/ordinary"}
			inv.bind(refusalCase, "request")
			for range 2 {
				if res := compareIdentifierAnswers(obs, obs, identifierRefusalBuildWToBConfig(obs, obs, identifierRefusalBuildWToB{})); !res.Equal {
					t.Fatalf("area metadata must not change the answer verdict: %v", res.Differences)
				}
			}
			// A later complete comparison cannot erase an earlier comparison's skipped areas.
			if res := compareR4WToB(full, full, r4ComparisonConfig{}); !res.Equal {
				t.Fatal(res.Differences)
			}
			refusalCase.end()

			for _, tc := range []struct {
				name  string
				right r4Observation
			}{
				{name: "TestIdentifierRefusalsLive/r4/full", right: full},
				{name: "TestIdentifierRefusalsLive/r4/missing-logs", right: missingLogs},
			} {
				fake := &fakeInventoryT{name: tc.name}
				inv.bind(fake, "comparison")
				_ = compareR4WToB(full, tc.right, r4ComparisonConfig{})
				fake.end()
			}
			unattributed := inv.unattributedCase(1)
			unattributed.id = "TestIdentifierRefusalsLive/r4/unattributed"
			result := compareIdentifierAnswersUnrecorded(obs, obs, identifierComparisonConfig{Mode: compareWToB})
			inv.recordComparison(unattributed, "answers", &result)
			if _, err := inv.writeSummary(nil); err != nil {
				t.Fatal(err)
			}
			cases := readLines(t, filepath.Join(dir, idRefInventoryCasesFile))
			if len(cases) != len(wantCases) {
				t.Fatalf("got %d cases, want %d", len(cases), len(wantCases))
			}
			for _, rec := range cases {
				id := rec["case_id"].(string)
				want, ok := wantCases[id]
				if !ok {
					t.Fatalf("unexpected case %s", id)
				}
				var got []string
				if areas, exists := rec["uncompared_areas"]; exists {
					for _, area := range areas.([]any) {
						got = append(got, area.(string))
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s uncompared areas=%v, want %v", id, got, want)
				}
			}
			summaryBytes, err := os.ReadFile(filepath.Join(dir, idRefInventorySummaryFile))
			if err != nil {
				t.Fatal(err)
			}
			var summary struct {
				PartialCases int            `json:"cases_with_uncompared_areas"`
				Cases        map[string]int `json:"cases_by_uncompared_area"`
				Comparisons  map[string]int `json:"comparisons_by_uncompared_area"`
			}
			if err := json.Unmarshal(summaryBytes, &summary); err != nil {
				t.Fatal(err)
			}
			if summary.PartialCases != 3 ||
				!maps.Equal(summary.Cases, map[string]int{"effects": 2, "logs": 3, "probes": 2, "storage": 2, "tables": 2}) ||
				!maps.Equal(summary.Comparisons, map[string]int{"effects": 3, "logs": 4, "probes": 3, "storage": 3, "tables": 3}) {
				t.Fatalf("summary must count skipped areas per case and per comparison: %+v", summary)
			}
		})
		t.Run("request-effect-deltas-record-rows-probes-and-capture-failures", func(t *testing.T) {
			rawRow := func(id, title string) map[string]json.RawMessage {
				return map[string]json.RawMessage{"id": json.RawMessage(strconv.Quote(id)), "title": json.RawMessage(strconv.Quote(title))}
			}
			before := identifierEffectSnapshot{
				Rows: map[string]identifierSnapshotTable{"issues": {
					PrimaryKey: []string{"id"},
					Rows: map[string]map[string]json.RawMessage{
						"one": rawRow("one", "original"), "same": rawRow("same", fixtureWord), "gone": rawRow("gone", "original"),
					},
				}},
				Probes: map[string]int64{"listener_requests": 7},
				Calls:  map[string][]map[string]any{"listener": {{"method": "GET", "path": "/before"}}},
			}
			after := identifierEffectSnapshot{
				Rows: map[string]identifierSnapshotTable{"issues": {
					PrimaryKey: []string{"id"},
					Rows: map[string]map[string]json.RawMessage{
						"one": rawRow("one", protected), "same": rawRow("same", fixtureWord), "added": rawRow("added", "new"),
					},
				}},
				Probes: map[string]int64{"listener_requests": 8},
				Calls: map[string][]map[string]any{"listener": {
					{"method": "GET", "path": "/before"}, {"method": "POST", "path": "/" + protected, "status": 201,
						"payload": identifierEffectPayload([]byte(fmt.Sprintf("{\"text\":%q}\n", protected)))},
				}},
			}
			wDelta, err := identifierRequestEffectsDelta(before, after)
			if err != nil {
				t.Fatal(err)
			}
			if len(wDelta.Tables["issues"]) != 3 || len(wDelta.Calls["listener"]) != 1 || wDelta.Probes["listener_requests"] != 1 {
				t.Fatal("collection must retain only changed rows and request call/counter deltas")
			}
			operations := map[string]bool{}
			for _, row := range wDelta.Tables["issues"] {
				operations[row.Columns["operation"].(string)] = true
				if row.Key == "id=same" {
					t.Fatal("an unchanged accumulated row was retained")
				}
			}
			if !maps.Equal(operations, map[string]bool{"added": true, "changed": true, "deleted": true}) {
				t.Fatalf("missing row operations: %v", operations)
			}
			wObs := answer(leftTime, `{"code":"OK"}`+"\n", nil)
			bObs := answer(rightTime, `{"code":"OK"}`+"\n", nil)
			wObs.RequestEffects, bObs.RequestEffects = wDelta, wDelta
			if res := compareIdentifierAnswersUnrecorded(wObs, bObs, identifierComparisonConfig{Mode: compareWToB}); !res.Equal ||
				!slices.Contains(res.uncomparedAreas, "logs") || !slices.Contains(res.uncomparedAreas, "listener.query") ||
				!slices.Contains(res.uncomparedAreas, "nats.data") {
				t.Fatal("identical partial deltas must not claim uncollected logs, queries or notifications were observed")
			}
			after.Rows["issues"].Rows["one"]["title"] = json.RawMessage(strconv.Quote(swapped))
			after.Probes["listener_requests"] = 9
			after.Calls["listener"][1] = map[string]any{"method": "POST", "path": "/" + protected, "status": 500,
				"payload": identifierEffectPayload([]byte(fmt.Sprintf("{\"text\":%q}\n", swapped)))}
			bDelta, err := identifierRequestEffectsDelta(before, after)
			if err != nil {
				t.Fatal(err)
			}
			bObs.RequestEffects = bDelta
			dir := t.TempDir()
			inv, err := newIdentifierDifferenceInventory(dir)
			if err != nil {
				t.Fatal(err)
			}
			inv.protect(tok.Left, tok.Right, fixtureWord)
			fake := &fakeInventoryT{name: "TestIdentifierRefusalsLive/refusal-build/effect-control/ordinary"}
			inv.bind(fake, "request")
			if res := compareIdentifierAnswers(wObs, bObs, identifierComparisonConfig{Mode: compareWToB}); res.Equal {
				t.Fatal("a changed row column, call response and probe count must produce differences")
			}
			bObs.RequestEffects = identifierFailedEffects("after-quiesce", fmt.Errorf("boundary %s", protected))
			res := compareIdentifierAnswers(wObs, bObs, identifierComparisonConfig{Mode: compareWToB})
			if res.Equal || !slices.Contains(res.uncomparedAreas, "effects") || !slices.Contains(res.uncomparedAreas, "logs") || !slices.ContainsFunc(res.unexaminedAreas, func(f identifierEffectCaptureFailure) bool {
				return f.Side == "B" && f.Stage == "after-quiesce" && f.ErrorSHA256 == sha256HexString("boundary "+protected)
			}) || !slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool {
				return f.Kind == "unexamined-effect" && f.Location == "effect:effects" && !f.Left.Observed && f.Right.Value == sha256HexString("boundary "+protected)
			}) {
				t.Fatalf("a capture failure must stay an unexamined, uncompared area and be a difference of its own: %v", res.Differences)
			}
			fake.end()
			if _, err := inv.writeSummary(nil); err != nil {
				t.Fatal(err)
			}
			recs := readLines(t, filepath.Join(dir, idRefInventoryDifferencesFile))
			if !slices.ContainsFunc(recs, func(rec map[string]any) bool {
				location := rec["location"].(string)
				return strings.HasPrefix(location, "table:issues[") && strings.HasSuffix(location, ".after.title") &&
					side(rec, "left")["class"] == idRefInventoryClassFixture && side(rec, "right")["class"] == idRefInventoryClassFixture
			}) {
				t.Fatal("changed protected column must have a structured table-column record")
			}
			recordAt(t, recs, "effect:listener_requests")
			if capture := recordAt(t, recs, "effect:effects"); capture["kind"] != "unexamined-effect" || capture["detail"] != "after-quiesce failed on B, so the effect was not examined" ||
				side(capture, "left")["observed"] != false || side(capture, "right")["class"] != idRefInventoryClassGenerated {
				t.Fatalf("the capture failure must be recorded as a difference naming its side and stage: %v", capture)
			}
			if !slices.ContainsFunc(recs, func(rec map[string]any) bool {
				return strings.HasPrefix(rec["location"].(string), "effect:listener-calls[") && strings.HasSuffix(rec["location"].(string), ".status")
			}) {
				t.Fatal("changed probe call must have a structured effect record")
			}
			cases := readLines(t, filepath.Join(dir, idRefInventoryCasesFile))
			if len(cases) != 1 || !slices.ContainsFunc(cases[0]["unexamined_areas"].([]any), func(v any) bool {
				f := v.(map[string]any)
				return f["side"] == "B" && f["stage"] == "after-quiesce"
			}) {
				t.Fatal("capture failure must survive in the case metadata")
			}
			privatePath := filepath.Join(dir, fmt.Sprintf("private-request-effects-%s-1.json", sha256HexString(fake.name)[:16]))
			private, err := os.ReadFile(privatePath)
			if err != nil || !bytes.Contains(private, []byte(tok.Left)) {
				t.Fatal("complete compared effects must be retained in private evidence")
			}
			if info, err := os.Stat(privatePath); err != nil || info.Mode().Perm() != 0o600 {
				t.Fatal("raw effect evidence must be private")
			}
			var retained struct {
				W struct {
					Calls map[string][]struct {
						Payload struct{ Raw []byte }
					}
				}
			}
			if err := json.Unmarshal(private, &retained); err != nil ||
				len(retained.W.Calls["listener"]) != 1 ||
				string(retained.W.Calls["listener"][0].Payload.Raw) != fmt.Sprintf("{\"text\":%q}\n", protected) {
				t.Fatal("private evidence must round-trip the exact outbound payload bytes")
			}
			for _, name := range []string{idRefInventoryDifferencesFile, idRefInventoryCasesFile, idRefInventorySummaryFile} {
				data, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				if findings := scanDispatchLogLines(strings.Split(string(data), "\n"), identifierLeakScanConfig{CaseID: "effect-inventory/" + name, Tokens: []identifierSideTokenPair{tok}}); len(findings) != 0 {
					t.Fatalf("%s: %s", name, formatLeakFindingsSummary(findings))
				}
			}
		})
		t.Run("unexamined-effects-are-differences-of-recorded-comparisons", func(t *testing.T) {
			observed := func() *identifierRequestEffectDelta {
				return &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: window}
			}
			failed := identifierFailedEffects("after-snapshot", fmt.Errorf("snapshot read failed"))
			effects := func(ts time.Time, d *identifierRequestEffectDelta) identifierObservedAnswer {
				obs := answer(ts, `{"code":"OK"}`+"\n", nil)
				obs.RequestEffects = d
				return obs
			}
			rightUnexamined := func(res identifierComparisonResult, location string) bool {
				return !res.Equal && slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool {
					return f.Kind == "unexamined-effect" && f.Location == location && !f.Left.Observed && f.Right.Value == failed.Failure.ErrorSHA256
				})
			}

			bToH := identifierComparisonConfig{Mode: compareBToH}
			if res := compareIdentifierAnswers(effects(leftTime, observed()), effects(rightTime, observed()), bToH); !res.Equal {
				t.Fatalf("a B-to-H comparison whose captures both succeeded must stay equal: %v", res.Differences)
			}
			if res := compareIdentifierAnswers(effects(leftTime, observed()), effects(rightTime, failed), bToH); !rightUnexamined(res, "effect:effects") ||
				!slices.ContainsFunc(res.unexaminedAreas, func(f identifierEffectCaptureFailure) bool { return f.Side == "H" && f.Stage == "after-snapshot" }) {
				t.Fatalf("a B-to-H comparison whose H capture failed must fail on it, naming H: %v", res.Differences)
			}

			r4Window := func(d *identifierRequestEffectDelta) r4Observation {
				return r4Observation{Answers: map[string]identifierObservedAnswer{"window:claim": {
					Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: window, RequestEffects: d,
				}}}
			}
			if res := compareR4BToH(r4Window(observed()), r4Window(observed()), r4ComparisonConfig{}); !res.Equal {
				t.Fatalf("an R4 observation whose answers' captures succeeded must stay equal: %v", res.Differences)
			}
			if res := compareR4BToH(r4Window(observed()), r4Window(failed), r4ComparisonConfig{}); !rightUnexamined(res, "effect:answer:window:claim:effects") {
				t.Fatalf("an R4 observation whose answer's capture failed must fail on it: %v", res.Differences)
			}

			dir := t.TempDir()
			inv, err := newIdentifierDifferenceInventory(dir)
			if err != nil {
				t.Fatal(err)
			}
			fake := &fakeInventoryT{name: "TestIdentifierRefusalsLive/refusal-build/unexamined-control/ordinary"}
			inv.bind(fake, "request")
			wToB := identifierComparisonConfig{Mode: compareWToB}
			if res := compareIdentifierAnswers(effects(leftTime, observed()), effects(rightTime, observed()), wToB); !res.Equal {
				t.Fatalf("a W-to-B comparison whose private effects were written must stay equal: %v", res.Differences)
			}
			blocked := filepath.Join(dir, fmt.Sprintf("private-request-effects-%s-2.json", sha256HexString(fake.name)[:16]))
			if err := os.Mkdir(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			if res := compareIdentifierAnswers(effects(leftTime, observed()), effects(rightTime, observed()), wToB); res.Equal || !slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool {
				return f.Kind == "unexamined-effect" && f.Location == "effect:private-effects" && !f.Left.Observed && !f.Right.Observed
			}) {
				t.Fatalf("a W-to-B comparison whose private effects could not be written must fail on it: %v", res.Differences)
			}
			fake.end()
			if _, err := inv.writeSummary(nil); err != nil {
				t.Fatal(err)
			}
			if rec := recordAt(t, readLines(t, filepath.Join(dir, idRefInventoryDifferencesFile)), "effect:private-effects"); rec["kind"] != "unexamined-effect" {
				t.Fatalf("the failed private-effects write must be recorded as a difference: %v", rec)
			}
		})
		t.Run("private-answers-keep-every-comparison's-answers-byte-for-byte", func(t *testing.T) {
			invDir, answersDir := t.TempDir(), t.TempDir()
			inv, err := newIdentifierDifferenceInventory(invDir)
			if err != nil {
				t.Fatal(err)
			}
			store, err := newIdentifierPrivateAnswerStore(answersDir)
			if err != nil {
				t.Fatal(err)
			}
			fake := &fakeInventoryT{name: "TestIdentifierRefusalsLive/refusal-build/private-answers-control/head"}
			inv.bind(fake, "request")
			store.bind(fake)
			// Each body holds a lone CR, a byte that is not UTF-8 and a trailing LF, and each answer
			// repeats a header name with two values.
			head := func(side, build string) identifierObservedAnswer {
				header := func() http.Header {
					return http.Header{"Content-Type": {"application/json"}, "Vary": {"Accept-Encoding", "Prefer"}}
				}
				get := identifierObservedAnswer{
					Method: http.MethodGet, Status: http.StatusOK, Header: header(),
					Body: []byte("{\"text\":\"a\rb " + side + "\"}\xff\n"), Window: window, BuildCommit: build,
				}
				return identifierObservedAnswer{
					Method: http.MethodHead, Status: http.StatusOK, Header: header(), TransferEncoding: []string{"chunked"},
					Window: window, BuildCommit: build, PairedGET: &get,
					Sent: &identifierSentRequest{Method: http.MethodHead, Pattern: "/api/v1/issues/{key}", Path: "/api/v1/issues/K-1"},
				}
			}
			w, b, h := head("w", strings.Repeat("a", 40)), head("b", strings.Repeat("b", 40)), head("h", strings.Repeat("c", 40))
			// An R4 answer's listener call carries a payload with a lone CR and a byte that is not
			// UTF-8, which the store keeps beside the answer.
			callBody := func(side string) []byte { return []byte("{\"payload\":\"a\rb " + side + "\"}\xff\n") }
			withCalls := func(a identifierObservedAnswer, side string) identifierObservedAnswer {
				a.RequestEffects = &identifierRequestEffectDelta{
					Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Window: window,
					Calls: map[string][]map[string]any{"listener": {identifierProbeCall(http.MethodPost, "/v1/messages/send", http.StatusNotFound,
						&identifierCapturedRequest{Host: "listener.test", EscapedPath: "/v1/messages/send", RequestURI: "/v1/messages/send", Body: callBody(side)})}},
				}
				return a
			}
			wRead, bRead := withCalls(*w.PairedGET, "w"), withCalls(*b.PairedGET, "b")
			compareIdentifierAnswers(w, b, identifierComparisonConfig{Mode: compareWToB})
			compareIdentifierAnswers(b, h, identifierComparisonConfig{Mode: compareBToH})
			compareIdentifierAnswers(w, h, identifierComparisonConfig{Mode: compareWToH})
			compareR4WToB(r4Observation{Role: "W", Answers: map[string]identifierObservedAnswer{"read": wRead}},
				r4Observation{Role: "B", Answers: map[string]identifierObservedAnswer{"read": bRead}}, r4ComparisonConfig{})
			// A second B-to-H comparison's answers carry request effects whose rows hold a lone CR;
			// the store keeps each side's rows, H's among them, as they came.
			withRows := func(a identifierObservedAnswer, side string) identifierObservedAnswer {
				a.RequestEffects = &identifierRequestEffectDelta{
					Tables: map[string][]r4TableRow{"comments": {{Key: "id=c-" + side, Columns: map[string]any{
						"operation": "added", "after": map[string]any{"id": "c-" + side, "body": "a\rb " + side},
					}}}},
					Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: window,
				}
				return a
			}
			bRows, hRows := withRows(*b.PairedGET, "b"), withRows(*h.PairedGET, "h")
			compareIdentifierAnswers(bRows, hRows, identifierComparisonConfig{Mode: compareBToH})
			fake.end()
			if _, err := inv.writeSummary(nil); err != nil {
				t.Fatal(err)
			}
			sameAnswer := func(got identifierRetainedAnswer, want identifierObservedAnswer) bool {
				headersEqual := maps.EqualFunc(got.Header, want.Header, func(a, b []string) bool { return slices.Equal(a, b) })
				sentEqual := (got.Sent == nil) == (want.Sent == nil) && (got.Sent == nil || got.Sent.Method == want.Sent.Method && got.Sent.Pattern == want.Sent.Pattern && got.Sent.Path == want.Sent.Path)
				return got.Method == want.Method && got.Status == want.Status && headersEqual && sentEqual &&
					slices.Equal(got.TransferEncoding, want.TransferEncoding) && bytes.Equal(got.Body, want.Body) &&
					got.Window.Start.Equal(want.Window.Start) && got.Window.End.Equal(want.Window.End) && got.BuildCommit == want.BuildCommit
			}
			records := readLines(t, filepath.Join(invDir, idRefInventoryDifferencesFile))
			for _, tc := range []struct {
				mode        identifierComparisonMode
				comparison  int
				comparator  string
				answer      string
				left, right identifierObservedAnswer
				roles       [2]string
			}{
				{compareWToB, 1, "answers", "answer", w, b, [2]string{"W", "B"}},
				{compareWToB, 2, "r4-observations", "read", wRead, bRead, [2]string{"W", "B"}},
				{compareBToH, 1, "answers", "answer", b, h, [2]string{"B", "H"}},
				{compareWToH, 1, "answers", "answer", w, h, [2]string{"W", "H"}},
			} {
				path := filepath.Join(answersDir, fmt.Sprintf("private-answers-%s-%s-%d.json", sha256HexString(fake.name)[:16], tc.mode, tc.comparison))
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("%s %d: each comparison's answers must be kept in a private file: %v", tc.mode, tc.comparison, err)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var kept identifierPrivateAnswersFile
				if err := json.Unmarshal(raw, &kept); err != nil {
					t.Fatal(err)
				}
				lKept, rKept := kept.Left.Answers[tc.answer], kept.Right.Answers[tc.answer]
				if kept.CaseID != fake.name || kept.Mode != tc.mode || kept.Comparison != tc.comparison || kept.Comparator != tc.comparator ||
					kept.Left.Role != tc.roles[0] || kept.Right.Role != tc.roles[1] || !sameAnswer(lKept, tc.left) || !sameAnswer(rKept, tc.right) {
					t.Fatalf("%s %d: the kept answers must be the compared ones, every header in order and every byte as it came", tc.mode, tc.comparison)
				}
				if tc.left.PairedGET != nil && (lKept.PairedGET == nil || rKept.PairedGET == nil || !sameAnswer(*lKept.PairedGET, *tc.left.PairedGET) || !sameAnswer(*rKept.PairedGET, *tc.right.PairedGET)) {
					t.Fatalf("%s %d: a HEAD's paired GET must be kept with it", tc.mode, tc.comparison)
				}
				var keptCalls struct {
					Left, Right struct {
						Answers map[string]struct {
							Calls map[string][]struct{ Payload struct{ Raw []byte } }
						}
					}
				}
				if err := json.Unmarshal(raw, &keptCalls); err != nil {
					t.Fatal(err)
				}
				for i, side := range []struct {
					kept []struct{ Payload struct{ Raw []byte } }
					want identifierObservedAnswer
				}{
					{keptCalls.Left.Answers[tc.answer].Calls["listener"], tc.left},
					{keptCalls.Right.Answers[tc.answer].Calls["listener"], tc.right},
				} {
					if side.want.RequestEffects == nil {
						if side.kept != nil {
							t.Fatalf("%s %d: an answer with no request effects keeps no calls", tc.mode, tc.comparison)
						}
						continue
					}
					if len(side.kept) != 1 || !bytes.Equal(side.kept[0].Payload.Raw, callBody([]string{"w", "b"}[i])) {
						t.Fatalf("%s %d: an R4 answer's effect calls must be kept with it, every payload byte as it came", tc.mode, tc.comparison)
					}
				}
				if tc.mode != compareWToB {
					continue
				}
				joined := slices.ContainsFunc(records, func(rec map[string]any) bool {
					return rec["case_id"] == fake.name && rec["comparison"] == float64(tc.comparison)
				})
				if !joined || slices.ContainsFunc(records, func(rec map[string]any) bool {
					return rec["comparison"] == float64(tc.comparison) && rec["comparator"] != tc.comparator
				}) {
					t.Fatalf("W-to-B comparison %d: its kept answers must join its differences.jsonl records by case and comparison", tc.comparison)
				}
			}
			rowsRaw, err := os.ReadFile(filepath.Join(answersDir, fmt.Sprintf("private-answers-%s-%s-2.json", sha256HexString(fake.name)[:16], compareBToH)))
			if err != nil {
				t.Fatal(err)
			}
			var keptRows identifierPrivateAnswersFile
			if err := json.Unmarshal(rowsRaw, &keptRows); err != nil {
				t.Fatal(err)
			}
			for _, side := range []struct {
				role string
				kept identifierRetainedSide
				want identifierObservedAnswer
			}{{"B", keptRows.Left, bRows}, {"H", keptRows.Right, hRows}} {
				got, err := json.Marshal(side.kept.Answers["answer"].Tables)
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(side.want.RequestEffects.Tables)
				if err != nil {
					t.Fatal(err)
				}
				if side.kept.Role != side.role || !bytes.Equal(got, want) {
					t.Fatalf("B-to-H comparison 2: %s's request-effect rows must be kept beside its answer, every value as it came: got %s, want %s", side.role, got, want)
				}
			}

			failing, err := newIdentifierPrivateAnswerStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			taken := &fakeInventoryT{name: "TestIdentifierRefusalsLive/refusal-build/private-answers-control/taken"}
			failing.bind(taken)
			if err := os.WriteFile(filepath.Join(failing.dir, fmt.Sprintf("private-answers-%s-%s-1.json", sha256HexString(taken.name)[:16], compareBToH)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			res := compareIdentifierAnswers(b, b, identifierComparisonConfig{Mode: compareBToH})
			taken.end()
			if res.Equal || !slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool { return f.Kind == "private-answers" }) {
				t.Fatal("a comparison whose answers the store could not keep must fail")
			}
		})
		t.Run("private-store-keeps-each-w-process's-whole-stderr", func(t *testing.T) {
			store, err := newIdentifierPrivateAnswerStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			first := `time=2026-12-15T09:19:37.861Z level=INFO msg="dispatch: registered this server process" instance=91ab2579-8c79-4d61-8d51-846af89cf2c0` + "\n"
			second := "a line holding a lone CR \r and a byte \xff as written\n"
			for _, raw := range []string{first, second} {
				if err := store.retainStderr("W-reply", raw); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.retainStderr("W/r4 seed", first); err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]string{"private-stderr-W-reply-1.log": first, "private-stderr-W-reply-2.log": second, "private-stderr-W_r4_seed-1.log": first} {
				path := filepath.Join(store.dir, name)
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("%s: each W process's stderr must be kept in a private file of its own: %v", name, err)
				}
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Fatalf("%s: the kept stderr must be every byte the process wrote: %v", name, err)
				}
			}
			taken, err := newIdentifierPrivateAnswerStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(taken.dir, "private-stderr-W-1.log"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := taken.retainStderr("W", first); err == nil {
				t.Fatal("a stderr the store could not keep in a file of its own must be refused")
			}
		})
		t.Run("request-effect-bindings-use-only-verified-answer-sources", func(t *testing.T) {
			const wID, bID = "0195d1a0-3242-7000-8000-0000000000c1", "0195d1a0-3242-7000-8000-0000000000c2"
			wCreated, bCreated := leftTime.UTC().Format(time.RFC3339Nano), rightTime.UTC().Format(time.RFC3339Nano)
			wObs := answer(leftTime, mustBody(map[string]any{"id": wID, "created_at": wCreated}), nil)
			bObs := answer(rightTime, mustBody(map[string]any{"id": bID, "created_at": bCreated}), nil)
			delta := func(id, created string) *identifierRequestEffectDelta {
				return &identifierRequestEffectDelta{
					Tables: map[string][]r4TableRow{"issues": {{Key: "id=" + id, Columns: map[string]any{
						"operation": "added", "after": map[string]any{"id": id, "created_at": created},
					}}}},
					Probes: map[string]int64{},
					Calls: map[string][]map[string]any{"nats": {{
						"subject": "notifications.dispatch.test", "headers": map[string]any{},
						"data": identifierEffectPayload([]byte(fmt.Sprintf(`{"event_id":"dispatch-1","id":%q,"created_at":%q}`, id, created))),
					}}},
				}
			}
			wObs.RequestEffects, bObs.RequestEffects = delta(wID, wCreated), delta(bID, bCreated)
			config := func(verified bool) identifierComparisonConfig {
				return identifierRefusalBuildWToBConfig(wObs, bObs, identifierRefusalBuildWToB{
					IDPaths:        map[string]string{"$.id": "issues.id"},
					TimestampPaths: map[string]identifierTimestampBinding{"$.created_at": {SourceColumn: "issues.created_at", RightExpected: rightTime}},
					Stored: func(side, source string, value any) bool {
						return verified && ((side == "W" && source == "issues.id" && value == wID) ||
							(side == "B" && source == "issues.id" && value == bID) ||
							(side == "W" && source == "issues.created_at" && value == leftTime))
					},
				})
			}
			if res := compareIdentifierAnswersUnrecorded(wObs, bObs, config(true)); !res.Equal {
				t.Fatal("verified resource/event-source bindings and request windows must also bind effect values")
			}
			if res := compareIdentifierAnswersUnrecorded(wObs, bObs, config(false)); res.Equal {
				t.Fatal("an effect comparison must not invent a generated-ID or timestamp binding")
			}
		})
		t.Run("outbound-query-payload-and-notification-values-are-compared", func(t *testing.T) {
			observe := func(calls map[string][]map[string]any) identifierObservedAnswer {
				obs := answer(leftTime, `{"code":"OK"}`+"\n", nil)
				obs.RequestEffects = &identifierRequestEffectDelta{
					Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: calls,
				}
				return obs
			}
			calls := func() map[string][]map[string]any {
				return map[string][]map[string]any{
					"listener": {{
						"method": "POST", "path": "/v1/messages", "status": 201,
						"escaped_path": "/v1/messages", "raw_query": []byte("mode=aside"), "query": map[string]any{"mode": []any{"aside"}},
						"headers": map[string]any{"Content-Type": []any{"application/json"}}, "host": "listener.example",
						"payload": identifierEffectPayload([]byte(`{"text":"ordinary"}`)),
					}},
					"broker": {}, "broker-introspection": {}, "github": {}, "blob": {},
					"nats": {{"subject": "notifications.dispatch.test", "headers": map[string]any{}, "data": identifierEffectPayload([]byte(`{"event_id":"dispatch-1","text":"ordinary"}`))}},
				}
			}
			w := observe(calls())
			if res := compareIdentifierAnswersUnrecorded(w, observe(calls()), identifierComparisonConfig{Mode: compareWToB}); !res.Equal {
				t.Fatal("identical outbound values must compare equal")
			}
			for _, tc := range []struct {
				name   string
				change func(map[string][]map[string]any)
			}{
				{"query", func(c map[string][]map[string]any) {
					c["listener"][0]["query"] = map[string]any{"mode": []any{"steer"}}
				}},
				{"query-spelling", func(c map[string][]map[string]any) {
					c["listener"][0]["raw_query"] = []byte("mode=%61side")
				}},
				{"payload", func(c map[string][]map[string]any) {
					c["listener"][0]["payload"] = identifierEffectPayload([]byte(`{"text":"changed"}`))
				}},
				{"payload-whitespace", func(c map[string][]map[string]any) {
					c["listener"][0]["payload"] = identifierEffectPayload([]byte(`{ "text":"ordinary"}`))
				}},
				{"payload-escape", func(c map[string][]map[string]any) {
					c["listener"][0]["payload"] = identifierEffectPayload([]byte(`{"text":"\u006frdinary"}`))
				}},
				{"notification-data", func(c map[string][]map[string]any) {
					c["nats"][0]["data"] = identifierEffectPayload([]byte(`{"event_id":"dispatch-1","text":"changed"}`))
				}},
				{"notification-header", func(c map[string][]map[string]any) {
					c["nats"][0]["headers"] = map[string]any{"Nats-Msg-Id": []any{"changed"}}
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					b := calls()
					tc.change(b)
					if res := compareIdentifierAnswersUnrecorded(w, observe(b), identifierComparisonConfig{Mode: compareWToB}); res.Equal {
						t.Fatal("unchanged counts, method, path and status cannot hide changed outbound values")
					}
				})
			}
			b := calls()
			delete(b["listener"][0], "payload")
			res := compareIdentifierAnswersUnrecorded(w, observe(b), identifierComparisonConfig{Mode: compareWToB})
			if !slices.Contains(res.uncomparedAreas, "listener.payload") {
				t.Fatal("a missing payload observation must remain explicitly unexamined")
			}
		})
		t.Run("stored-answer-retains-and-compares-exact-json-spelling", func(t *testing.T) {
			const wID, bID = "0195d1a0-3242-7000-8000-0000000000d1", "0195d1a0-3242-7000-8000-0000000000d2"
			delta := func(body string) *identifierRequestEffectDelta {
				snap := identifierEffectSnapshot{
					Rows: map[string]identifierSnapshotTable{"request_keys": {
						PrimaryKey: []string{"key"}, Rows: map[string]map[string]json.RawMessage{
							"key": {"key": json.RawMessage(`"key"`), "response": json.RawMessage(strconv.Quote(`\x` + hex.EncodeToString([]byte(body))))},
						},
					}},
					Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
				}
				d, err := identifierRequestEffectsDelta(identifierEffectSnapshot{}, snap)
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			wBody := `{"id":"` + wID + `","text":"ordinary"}` + "\n"
			bBody := `{"id":"` + bID + `","text":"ordinary"}` + "\n"
			w, b := answer(leftTime, wBody, nil), answer(rightTime, bBody, nil)
			w.RequestEffects, b.RequestEffects = delta(wBody), delta(bBody)
			response := w.RequestEffects.Tables["request_keys"][0].Columns["after"].(map[string]any)["response"].(map[string]any)
			if raw, ok := response["raw"].(identifierRawJSONBytes); !ok || !bytes.Equal(raw, []byte(wBody)) || response["json"] == nil {
				t.Fatal("stored bytea must retain its exact bytes beside the decoded answer")
			}
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(wID, bID, "request_keys.response -> issues.id"); err != nil {
				t.Fatal(err)
			}
			cfg := identifierComparisonConfig{Mode: compareWToB, IDBinder: binder, IDPaths: map[string]string{"$.id": "issues.id"}}
			if res := compareIdentifierAnswersUnrecorded(w, b, cfg); !res.Equal {
				t.Fatal("an already verified ID pair may explain only its exact encoded value substitution")
			}
			for _, body := range []string{
				`{ "id":"` + bID + `","text":"ordinary"}` + "\n",
				`{"id":"` + bID + `","text":"\u006frdinary"}` + "\n",
				`{"id":"\u0030` + bID[1:] + `","text":"ordinary"}` + "\n",
				strings.TrimSuffix(bBody, "\n"),
				bBody + " ",
			} {
				b.RequestEffects = delta(body)
				res := compareIdentifierAnswersUnrecorded(w, b, cfg)
				if res.Equal || !slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool {
					return f.Kind == "raw-bytes" && strings.HasSuffix(f.Location, ".response.raw")
				}) {
					t.Fatal("whitespace, escape spelling and trailing bytes need an unexplained raw-byte difference")
				}
			}
			b.RequestEffects = delta(bBody)
			if res := compareIdentifierAnswersUnrecorded(w, b, identifierComparisonConfig{Mode: compareWToB}); res.Equal {
				t.Fatal("raw stored answers cannot invent a source binding")
			}
		})
		t.Run("authenticated-outbound-capture-preserves-body-and-read-errors", func(t *testing.T) {
			const body = `{"text":"ordinary"}`
			req, err := http.NewRequest(http.MethodPost, "http://listener.example/v1/messages?mode=%61side&mode=steer", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer synthetic-token")
			capture := captureIdentifierHTTPRequest(req)
			value := identifierProbeCall(req.Method, req.URL.Path, 201, capture)
			raw, err := io.ReadAll(req.Body)
			if err != nil || string(raw) != body || string(capture.Body) != body ||
				string(value["raw_query"].([]byte)) != "mode=%61side&mode=steer" ||
				!jsonEqualExact(value["query"], map[string]any{"mode": []any{"aside", "steer"}}) ||
				!jsonEqualExact(value["headers"], map[string]any{"Authorization": []any{"Bearer synthetic-token"}}) {
				t.Fatal("capture must retain actual authenticated values without changing the forwarded body")
			}
			req.Body = io.NopCloser(io.MultiReader(strings.NewReader(body), identifierReadError{io.ErrUnexpectedEOF}))
			failed := captureIdentifierHTTPRequest(req)
			raw, err = io.ReadAll(req.Body)
			if err != io.ErrUnexpectedEOF || string(raw) != body || failed.BodyError == "" {
				t.Fatal("capture must preserve a body read failure for the real receiver")
			}
			d := &identifierRequestEffectDelta{Calls: map[string][]map[string]any{
				"listener": {identifierProbeCall(req.Method, req.URL.Path, 0, failed)},
			}}
			if !slices.Contains(identifierUnexaminedEffectDimensions(d), "listener.payload") {
				t.Fatal("a partial body is not a complete payload observation")
			}
		})
		t.Run("notification-delta-retains-data-and-reader-failures", func(t *testing.T) {
			before := identifierEffectSnapshot{Probes: map[string]int64{"nats_stream_head": 10}}
			after := identifierEffectSnapshot{
				Probes: map[string]int64{"nats_stream_head": 11},
				StreamMessageAt: func(seq uint64) (map[string]any, error) {
					if seq != 11 {
						return nil, fmt.Errorf("read outside the request window")
					}
					return map[string]any{"subject": "notifications.dispatch.test", "headers": map[string]any{},
						"data": identifierEffectPayload([]byte(`{"text":"ordinary"}`))}, nil
				},
			}
			d, err := identifierRequestEffectsDelta(before, after)
			if err != nil || len(d.Calls["nats"]) != 1 {
				t.Fatal("the request delta must read only its newly stored notifications")
			}
			payload := d.Calls["nats"][0]["data"].(map[string]any)
			if raw, ok := payload["raw"].(identifierRawJSONBytes); !ok || string(raw) != `{"text":"ordinary"}` {
				t.Fatal("notification collection must retain full data bytes, not only its subject")
			}
			after.StreamMessageAt = func(uint64) (map[string]any, error) { return nil, io.ErrUnexpectedEOF }
			if _, err := identifierRequestEffectsDelta(before, after); err == nil {
				t.Fatal("a failed notification read cannot become an observed empty set")
			}
		})
		t.Run("agent-frames-are-compared-through-bound-pairs", func(t *testing.T) {
			const wSession, bSession, otherSession = "0195d1a0-3242-7000-8000-0000000000e1", "0195d1a0-3242-7000-8000-0000000000e2", "0195d1a0-3242-7000-8000-0000000000e3"
			const frame = `{"v":1,"type":"actrow"}`
			calls := func(session, turn, relayed string) map[string][]map[string]any {
				return map[string][]map[string]any{
					"listener": {}, "broker": {}, "broker-introspection": {}, "github": {}, "blob": {}, "nats": {},
					"agent-stream": {{"subject": "agentstream." + session + ".control", "headers": map[string]any{},
						"data": identifierEffectPayload([]byte(`{"v":1,"type":"interrupt","turnId":"` + turn + `"}`))}},
					"agent-relay": {{"session": session, "event": "frame", "data": identifierEffectPayload([]byte(relayed))}},
				}
			}
			observe := func(ts time.Time, c map[string][]map[string]any) identifierObservedAnswer {
				obs := answer(ts, `{"code":"OK"}`+"\n", nil)
				obs.RequestEffects = &identifierRequestEffectDelta{
					Tables: map[string][]r4TableRow{}, Probes: map[string]int64{"agent_stream_stops": 1, "agent_relay_frames": 1}, Calls: c,
				}
				return obs
			}
			w := observe(leftTime, calls(wSession, "turn-w", frame))
			res := compareIdentifierAnswersUnrecorded(w, observe(rightTime, calls(wSession, "turn-w", frame)), identifierComparisonConfig{Mode: compareWToB})
			if !res.Equal || slices.ContainsFunc(res.uncomparedAreas, func(area string) bool { return strings.HasPrefix(area, "agent-") }) {
				t.Fatalf("frames both sides kept whole must compare equal, with no agent dimension left uncompared: %v %v", res.Differences, res.uncomparedAreas)
			}
			binder := newIdentifierIDBinder()
			for _, pair := range [][3]string{{wSession, bSession, "agent_sessions.session_id"}, {"turn-w", "turn-b", "messages.turn_id"}} {
				if err := binder.BindPair(pair[0], pair[1], pair[2]); err != nil {
					t.Fatal(err)
				}
			}
			bound := identifierComparisonConfig{Mode: compareWToB, IDBinder: binder}
			if res := compareIdentifierAnswersUnrecorded(w, observe(rightTime, calls(bSession, "turn-b", frame)), bound); !res.Equal {
				t.Fatalf("session and turn ids each side's frames carry bind through the pairs the binder holds: %v", res.Differences)
			}
			twoSubjects := func(sessions ...string) map[string][]map[string]any {
				c := calls(wSession, "turn-w", frame)
				c["agent-stream"] = nil
				for _, session := range sessions {
					c["agent-stream"] = append(c["agent-stream"], map[string]any{"subject": "agentstream." + session + ".control", "headers": map[string]any{},
						"data": identifierEffectPayload([]byte(`{"v":1,"type":"interrupt","turnId":"turn-w"}`))})
				}
				return c
			}
			if res := compareIdentifierAnswersUnrecorded(observe(leftTime, twoSubjects(wSession, otherSession)), observe(rightTime, twoSubjects(otherSession, wSession)), identifierComparisonConfig{Mode: compareWToB}); !res.Equal {
				t.Fatalf("stop frames on two control subjects pair by subject, in whatever order two responders took them: %v", res.Differences)
			}
			for _, tc := range []struct {
				name  string
				right map[string][]map[string]any
				cfg   identifierComparisonConfig
			}{
				{"another-session", calls(otherSession, "turn-b", frame), bound},
				{"unbound-session", calls(bSession, "turn-w", frame), identifierComparisonConfig{Mode: compareWToB}},
				{"unbound-turn", calls(bSession, "turn-x", frame), bound},
				{"relayed-frame", calls(bSession, "turn-b", `{"v":1,"type":"changed"}`), bound},
				{"relayed-frame-missing", func() map[string][]map[string]any {
					c := calls(bSession, "turn-b", frame)
					c["agent-relay"] = []map[string]any{}
					return c
				}(), bound},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if res := compareIdentifierAnswersUnrecorded(w, observe(rightTime, tc.right), tc.cfg); res.Equal {
						t.Fatal("a frame that differs outside the pairs the binder holds must differ")
					}
				})
			}
			for _, tc := range []struct {
				name   string
				change func(*identifierRequestEffectDelta)
				want   []string
			}{
				{"all-collected", func(*identifierRequestEffectDelta) {}, nil},
				{"stops-counted-without-their-log", func(d *identifierRequestEffectDelta) { delete(d.Calls, "agent-stream") }, []string{"agent-stream.data", "agent-stream.headers", "agent-stream.subject"}},
				{"relayed-frame-without-event", func(d *identifierRequestEffectDelta) { delete(d.Calls["agent-relay"][0], "event") }, []string{"agent-relay.event"}},
				{"relay-counted-without-its-log", func(d *identifierRequestEffectDelta) { delete(d.Calls, "agent-relay") }, []string{"agent-relay.data", "agent-relay.event", "agent-relay.session"}},
				{"no-relay-viewer", func(d *identifierRequestEffectDelta) {
					delete(d.Calls, "agent-relay")
					delete(d.Probes, "agent_relay_frames")
				}, nil},
			} {
				t.Run("dimensions/"+tc.name, func(t *testing.T) {
					d := observe(leftTime, calls(wSession, "turn-w", frame)).RequestEffects
					tc.change(d)
					if got := identifierUnexaminedEffectDimensions(d); !slices.Equal(got, tc.want) {
						t.Fatalf("unexamined dimensions = %v, want %v", got, tc.want)
					}
				})
			}
		})
	})
}

type fakeInventoryT struct {
	name     string
	failed   bool
	skipped  bool
	cleanups []func()
}

func (f *fakeInventoryT) Name() string      { return f.name }
func (f *fakeInventoryT) Failed() bool      { return f.failed }
func (f *fakeInventoryT) Skipped() bool     { return f.skipped }
func (f *fakeInventoryT) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }

func (f *fakeInventoryT) end() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
}

type r4TransformKind string

const (
	r4TransformWholeIdentifier       r4TransformKind = "whole-identifier-words"
	r4TransformRequestPath           r4TransformKind = "request-path-words"
	r4TransformLoneCRToLF            r4TransformKind = "lone-cr-to-lf"
	r4TransformBoundedReconcileView  r4TransformKind = "bounded-reconcile-view"
	r4TransformUnfilledSuccessorLink r4TransformKind = "unfilled-successor-link"
	r4TransformAccessLogPath         r4TransformKind = "access-log-path"
	r4TransformQuotedQuestionWords   r4TransformKind = "quoted-question-words"
)

const (
	r4LoneCRWords         = "a value that holds a lone carriage return"
	r4LoneCRPathWords     = "a path that holds a lone carriage return"
	r4QuotedQuestionWords = "a question that holds a lone carriage return"
)

type r4LocationKind string

const (
	r4LocJSONPath     r4LocationKind = "json-path"
	r4LocHeader       r4LocationKind = "header"
	r4LocTableColumn  r4LocationKind = "table-column"
	r4LocLogAttribute r4LocationKind = "log-attribute"
	r4LocEffectCall   r4LocationKind = "effect-call"
)

type r4Location struct {
	Kind       r4LocationKind
	Answer     string
	Path       string
	Header     string
	Table      string
	PrimaryKey string
	Column     string
	LogStream  string
	LogIndex   int
	Attribute  string
	// CallLog and CallIndex name an effect-call location's call: the answer's call log and the
	// left side's index in it. Path is then the member of that call holding a JSON text (a
	// notification's data.json.payload, a listener call's payload.json.payload), and Member the JSON
	// path inside that text of the value the permission names.
	CallLog   string
	CallIndex int
	Member    string
}

func r4JSONLocation(answer, path string) r4Location {
	return r4Location{Kind: r4LocJSONPath, Answer: answer, Path: path}
}

func r4HeaderLocation(answer, header string) r4Location {
	return r4Location{Kind: r4LocHeader, Answer: answer, Header: http.CanonicalHeaderKey(header)}
}

func r4TableLocation(table, primaryKey, column string) r4Location {
	return r4Location{Kind: r4LocTableColumn, Table: table, PrimaryKey: primaryKey, Column: column}
}

func r4LogLocation(stream string, index int, attribute string) r4Location {
	return r4Location{Kind: r4LocLogAttribute, LogStream: stream, LogIndex: index, Attribute: attribute}
}

// r4EffectCallLocation is the value at member, a JSON path such as "$.payload.error", inside the
// JSON text at path of the index'th call of answer's call log (index on the left side).
func r4EffectCallLocation(answer, log string, index int, path, member string) r4Location {
	return r4Location{Kind: r4LocEffectCall, Answer: answer, CallLog: log, CallIndex: index, Path: path, Member: member}
}

func (l r4Location) canonicalPath() string {
	switch l.Kind {
	case r4LocJSONPath:
		return fmt.Sprintf("answer:%s:%s", l.Answer, l.Path)
	case r4LocHeader:
		return fmt.Sprintf("answer:%s:header:%s", l.Answer, http.CanonicalHeaderKey(l.Header))
	case r4LocTableColumn:
		path := fmt.Sprintf("table:%s[%s].%s", l.Table, l.PrimaryKey, l.Column)
		if l.Answer != "" {
			// A table location that names an answer is a row of that answer's window alone.
			return "answer:" + l.Answer + ":" + path
		}
		return path
	case r4LocLogAttribute:
		return fmt.Sprintf("log:%s[%d].%s", l.LogStream, l.LogIndex, l.Attribute)
	case r4LocEffectCall:
		return fmt.Sprintf("answer:%s:%s:%s", l.Answer, identifierEffectCallPath(l.CallLog, l.CallIndex, l.Path), l.Member)
	default:
		return fmt.Sprintf("unknown-location:%s", l.Kind)
	}
}

// identifierEffectCallPath is the path a request-effect comparison names a member of a call at:
// effect:<log>-calls[<index>].<member>.
func identifierEffectCallPath(log string, index int, member string) string {
	return fmt.Sprintf("effect:%s-calls[%d].%s", log, index, member)
}

type r4PermittedTransform struct {
	RuleID      string
	Location    r4Location
	Kind        r4TransformKind
	Slot        string
	Quoted      bool
	Expected    string
	AllowAbsent bool
}

type r4TableRow struct {
	Key     string
	Columns map[string]any
}

type r4LogEntry struct {
	Attrs  map[string]any
	Window identifierTimeWindow
}

type r4Observation struct {
	Role    string
	Answers map[string]identifierObservedAnswer
	Tables  map[string][]r4TableRow
	Logs    map[string][]r4LogEntry
	Probes  map[string]int64
	Window  identifierTimeWindow
}

type r4TableCompatibilityRule struct {
	Location r4Location
	JSONPath string
	Rule     identifierCompatibilityRule
}

// r4TablePermission is identifierR4Permission at a table-column location (a nested JSONB member
// such as response.error included), for a stored value that carries several approved component
// transforms at once: Check receives B and H, both present, and errors unless H is the value the
// rule computes from B. A location takes one permission, fixed (Permitted) or custom.
type r4TablePermission struct {
	RuleID      string
	Location    r4Location
	Check       func(left, right any) error
	AllowAbsent bool
	// Member, at a stored answer's bytes, names the one string of the answer the permission lets
	// differ, which Check then receives on both sides (identifierR4Permission.Member).
	Member string
}

// r4EffectCopyPermission lets the value at an effect-call location (r4EffectCallLocation) differ
// from B to H only as a copy of the stored text at Copies, a table-column location another R4
// permission of the comparison covers: on each side the call's value must equal that side's stored
// value, and Check, given B's and H's values, errors unless H's is the value the case's own rule
// (its kind and slot, or its projection) makes of B's, so the call's value differs exactly as the
// stored text does (r4EffectCopiesOf).
type r4EffectCopyPermission struct {
	RuleID   string
	Location r4Location
	Copies   r4Location
	Check    func(left, right any) error
}

type r4ComparisonConfig struct {
	Mode              identifierComparisonMode
	IDBinder          *identifierIDBinder
	AnswerConfigs     map[string]identifierComparisonConfig
	TableIDPaths      map[string]string
	TableTimestamps   map[string]identifierTimestampBinding
	LogIDAttrs        map[string]string
	LogTimestampAttrs map[string]identifierTimestampBinding
	LogRunScopedAttrs map[string]func(left, right string) error
	CompatRules       []identifierCompatibilityRule
	TableCompatRules  []r4TableCompatibilityRule
	Permitted         []r4PermittedTransform
	TablePermissions  []r4TablePermission
	EffectCopies      []r4EffectCopyPermission
	// LogLeftLineFeeds names log attributes by path (log:<stream>[<index>].<attr>) whose left value
	// every later check of the attribute reads with each lone CR written as LF.
	LogLeftLineFeeds map[string]bool
	effect           *identifierEffectContext
}

type r4TripleComparisonResult struct {
	BToH       identifierComparisonResult
	WToB       *identifierComparisonResult
	WObserved  bool
	CompatList string
}

func parseR4LogEntries(lines []string, window identifierTimeWindow) []r4LogEntry {
	out := make([]r4LogEntry, 0, len(lines))
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		attrs := map[string]any{}
		if strings.HasPrefix(trimmed, "{") {
			if decoded, err := decodeStrictJSON([]byte(trimmed)); err == nil {
				if obj, ok := decoded.(map[string]any); ok {
					attrs = obj
				}
			}
		}
		if len(attrs) == 0 {
			for k, v := range parseSlogTextLine(trimmed) {
				attrs[k] = v
			}
		}
		out = append(out, r4LogEntry{Attrs: attrs, Window: window})
	}
	return out
}

func compareR4BToH(b, h r4Observation, cfg r4ComparisonConfig) identifierComparisonResult {
	cfg.Mode = compareBToH
	return compareR4Observations(b, h, cfg)
}

func compareR4WToB(w, b r4Observation, cfg r4ComparisonConfig) identifierComparisonResult {
	cfg.Mode = compareWToB
	return compareR4Observations(w, b, cfg)
}

func compareR4Triple(w *r4Observation, b, h r4Observation, wToBCfg, bToHCfg r4ComparisonConfig) r4TripleComparisonResult {
	out := r4TripleComparisonResult{
		BToH: compareR4BToH(b, h, bToHCfg),
	}
	if w != nil {
		wb := compareR4WToB(*w, b, wToBCfg)
		out.WToB = &wb
		out.WObserved = true
		out.CompatList = wb.CompatList
	}
	return out
}

func logR4ComparisonSummary(t *testing.T, caseID string, result r4TripleComparisonResult) {
	t.Helper()
	identifierInventoryLabel(t, caseID)
	if !result.WObserved {
		identifierInventoryNoWToB(t, "W was not observed for this R4 case")
	}
	wStatus := "unobserved"
	if result.WObserved && result.WToB != nil {
		wStatus = fmt.Sprintf("equal=%t bindings=%d diffs=%d compat=%s",
			result.WToB.Equal, len(result.WToB.Bindings), len(result.WToB.Differences), result.CompatList)
	}
	t.Logf("r4-compare case=%s b_to_h(equal=%t bindings=%d diffs=%d) w_to_b(%s)",
		caseID, result.BToH.Equal, len(result.BToH.Bindings), len(result.BToH.Differences), wStatus)
}

func compareR4Observations(left, right r4Observation, cfg r4ComparisonConfig) identifierComparisonResult {
	res := compareR4ObservationsUnrecorded(left, right, cfg)
	identifierInventoryObserve("r4-observations", &res)
	identifierUnexaminedDifferences(&res)
	return res
}

func compareR4ObservationsUnrecorded(left, right r4Observation, cfg r4ComparisonConfig) identifierComparisonResult {
	roles := identifierModeRoles[cfg.Mode]
	if left.Role != "" && right.Role != "" {
		roles = [2]string{left.Role, right.Role}
	}
	res := identifierComparisonResult{
		Mode: cfg.Mode, uncomparedAreas: identifierR4UncomparedAreas(left, right),
		privateAnswers: identifierAnswerSides{Roles: roles, Answers: [2]map[string]identifierObservedAnswer{left.Answers, right.Answers}},
	}
	if cfg.Mode == compareWToB || cfg.Mode == compareWToH {
		res.CompatList = wToBCompatibilityListV1Version
	}
	if cfg.Mode == compareBToH && (len(cfg.CompatRules) > 0 || len(cfg.TableCompatRules) > 0) {
		res.Differences = append(res.Differences, "b-to-h R4 comparison forbids w-to-b compatibility rules")
		return res
	}
	if cfg.Mode == compareWToB && (len(cfg.Permitted) > 0 || len(cfg.TablePermissions) > 0 || len(cfg.EffectCopies) > 0 || len(cfg.LogLeftLineFeeds) > 0) {
		res.Differences = append(res.Differences, "w-to-b R4 comparison forbids R4 permitted transformations")
		return res
	}
	for _, rule := range cfg.CompatRules {
		if rule.Version != wToBCompatibilityListV1Version {
			res.Differences = append(res.Differences, fmt.Sprintf("compat rule %s has unapproved version %q, want %q", rule.ID, rule.Version, wToBCompatibilityListV1Version))
		}
	}
	tableCompatUsed := make([]bool, len(cfg.TableCompatRules))
	tableCompat := map[string][]scopedCompatRule{}
	for i, tc := range cfg.TableCompatRules {
		if tc.Rule.Version != wToBCompatibilityListV1Version {
			res.Differences = append(res.Differences, fmt.Sprintf("table compat rule %s has unapproved version %q, want %q", tc.Rule.ID, tc.Rule.Version, wToBCompatibilityListV1Version))
		}
		if tc.Location.Kind != r4LocTableColumn {
			res.Differences = append(res.Differences, fmt.Sprintf("table compat rule %s requires table-column location, got %q", tc.Rule.ID, tc.Location.Kind))
			continue
		}
		fullPath, err := r4TableCompatPath(tc.Location, tc.JSONPath)
		if err != nil {
			res.Differences = append(res.Differences, fmt.Sprintf("table compat rule %s invalid path: %v", tc.Rule.ID, err))
			continue
		}
		tableCompat[tc.Location.Table] = append(tableCompat[tc.Location.Table], scopedCompatRule{
			Path: fullPath,
			Rule: tc.Rule,
			Used: &tableCompatUsed[i],
		})
	}
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}

	used := make([]bool, len(cfg.Permitted))
	answerPerms := map[string][]identifierR4Permission{}
	tablePerms := map[string]map[string]identifierR4Permission{}
	// windowPerms is, by answer, the table permissions that hold for that answer's window rows
	// alone (a table location that names the answer); compareR4Answers adds them to that answer's.
	windowPerms := map[string]map[string]map[string]identifierR4Permission{}
	// tablePermsOf is the map a table location's permission goes in, by table and then by the path
	// of the row column the comparison reads.
	tablePermsOf := func(loc r4Location) map[string]identifierR4Permission {
		byTable := tablePerms
		if loc.Answer != "" {
			if windowPerms[loc.Answer] == nil {
				windowPerms[loc.Answer] = map[string]map[string]identifierR4Permission{}
			}
			byTable = windowPerms[loc.Answer]
		}
		if byTable[loc.Table] == nil {
			byTable[loc.Table] = map[string]identifierR4Permission{}
		}
		return byTable[loc.Table]
	}
	logPerms := map[string]map[int]map[string]int{}
	seenLoc := map[string]bool{}

	for idx, perm := range cfg.Permitted {
		canon := perm.Location.canonicalPath()
		if seenLoc[canon] {
			res.Differences = append(res.Differences, fmt.Sprintf("duplicate permitted R4 location %s", canon))
			continue
		}
		seenLoc[canon] = true
		i, p := idx, perm
		makeCheck := func(lv, rv any) error {
			used[i] = true
			return verifyR4Transform(p, lv, rv)
		}
		switch perm.Location.Kind {
		case r4LocJSONPath:
			answerPerms[perm.Location.Answer] = append(answerPerms[perm.Location.Answer], identifierR4Permission{
				RuleID: perm.RuleID, Path: perm.Location.Path, Check: makeCheck,
			})
		case r4LocHeader:
			answerPerms[perm.Location.Answer] = append(answerPerms[perm.Location.Answer], identifierR4Permission{
				RuleID: perm.RuleID, Path: "header:" + http.CanonicalHeaderKey(perm.Location.Header), Check: makeCheck,
			})
		case r4LocTableColumn:
			column := r4TableLocation(perm.Location.Table, perm.Location.PrimaryKey, perm.Location.Column).canonicalPath()
			tablePermsOf(perm.Location)[column] = identifierR4Permission{
				RuleID: perm.RuleID, Path: column, Check: makeCheck,
			}
		case r4LocLogAttribute:
			if logPerms[perm.Location.LogStream] == nil {
				logPerms[perm.Location.LogStream] = map[int]map[string]int{}
			}
			if logPerms[perm.Location.LogStream][perm.Location.LogIndex] == nil {
				logPerms[perm.Location.LogStream][perm.Location.LogIndex] = map[string]int{}
			}
			logPerms[perm.Location.LogStream][perm.Location.LogIndex][perm.Location.Attribute] = i
		default:
			res.Differences = append(res.Differences, fmt.Sprintf("permitted R4 rule %s has unsupported location kind %q", perm.RuleID, perm.Location.Kind))
		}
	}
	customUsed := make([]bool, len(cfg.TablePermissions))
	customRegistered := make([]bool, len(cfg.TablePermissions))
	for idx, perm := range cfg.TablePermissions {
		if perm.Location.Kind != r4LocTableColumn {
			res.Differences = append(res.Differences, fmt.Sprintf("custom R4 table permission %s requires table-column location, got %q", perm.RuleID, perm.Location.Kind))
			continue
		}
		if perm.Check == nil {
			res.Differences = append(res.Differences, fmt.Sprintf("custom R4 table permission %s requires non-nil Check", perm.RuleID))
			continue
		}
		canon := perm.Location.canonicalPath()
		if seenLoc[canon] {
			res.Differences = append(res.Differences, fmt.Sprintf("duplicate permitted R4 location %s", canon))
			continue
		}
		seenLoc[canon] = true
		customRegistered[idx] = true
		i, p := idx, perm
		column := r4TableLocation(p.Location.Table, p.Location.PrimaryKey, p.Location.Column).canonicalPath()
		// Null and presence framing match verifyR4Transform, so Check sees only values present on both sides.
		tablePermsOf(p.Location)[column] = identifierR4Permission{
			RuleID: p.RuleID,
			Path:   column,
			Member: p.Member,
			Check: func(lv, rv any) error {
				customUsed[i] = true
				if lv == nil && rv == nil {
					if p.AllowAbsent {
						return nil
					}
					return fmt.Errorf("absent/null on both B and H without AllowAbsent")
				}
				if lv == nil || rv == nil {
					return fmt.Errorf("presence mismatch: left_nil=%t right_nil=%t", lv == nil, rv == nil)
				}
				return p.Check(lv, rv)
			},
		}
	}
	// An effect-call permission holds only beside the permission that covers the stored text its
	// value copies, which either list may hold.
	copyUsed := make([]bool, len(cfg.EffectCopies))
	copyRegistered := make([]bool, len(cfg.EffectCopies))
	effectCopies := map[string][]identifierR4EffectCopy{}
	for idx, p := range cfg.EffectCopies {
		canon := p.Location.canonicalPath()
		switch {
		case p.Location.Kind != r4LocEffectCall || p.Location.Member == "" || p.Check == nil:
			res.Differences = append(res.Differences, fmt.Sprintf("R4 effect-call permission %s at %s needs an effect-call location with a member and a Check", p.RuleID, canon))
			continue
		case p.Copies.Kind != r4LocTableColumn || !seenLoc[p.Copies.canonicalPath()]:
			res.Differences = append(res.Differences, fmt.Sprintf("R4 effect-call permission %s at %s copies %s, which no R4 permission covers", p.RuleID, canon, p.Copies.canonicalPath()))
			continue
		case seenLoc[canon]:
			res.Differences = append(res.Differences, fmt.Sprintf("duplicate permitted R4 location %s", canon))
			continue
		}
		seenLoc[canon] = true
		copyRegistered[idx] = true
		i := idx
		effectCopies[p.Location.Answer] = append(effectCopies[p.Location.Answer], identifierR4EffectCopy{
			RuleID: p.RuleID, At: p.Location,
			Stored: func(binder *identifierIDBinder) (any, any, error) {
				return r4StoredCopies(left, right, p.Copies, binder)
			},
			Check: func(lv, rv any) error {
				copyUsed[i] = true
				if lv == nil || rv == nil {
					return fmt.Errorf("presence mismatch: left_nil=%t right_nil=%t", lv == nil, rv == nil)
				}
				return p.Check(lv, rv)
			},
		})
	}

	compareR4Answers(left, right, cfg, answerPerms, tablePerms, windowPerms, effectCopies, &res)
	compareR4Tables(left, right, cfg, tablePerms, tableCompat, &res)
	compareR4Logs(left, right, cfg, logPerms, used, &res)
	compareEffectCounters(left.Probes, right.Probes, &res)

	for i, tc := range cfg.TableCompatRules {
		if tableCompatUsed[i] {
			continue
		}
		res.Differences = append(res.Differences, fmt.Sprintf("table compat rule %s at %s (%s) was not exercised",
			tc.Rule.ID, tc.Location.canonicalPath(), tc.JSONPath))
	}

	for i, perm := range cfg.Permitted {
		if used[i] {
			continue
		}
		if perm.AllowAbsent {
			res.Bindings = append(res.Bindings, identifierBindingRecord{
				Path: perm.Location.canonicalPath(), Kind: "r4-transform-absent", Source: perm.RuleID,
			})
			continue
		}
		res.Differences = append(res.Differences, fmt.Sprintf("permitted R4 location %s (%s) was absent on both %s and %s",
			perm.Location.canonicalPath(), perm.RuleID, left.Role, right.Role))
	}
	for i, perm := range cfg.TablePermissions {
		if customUsed[i] || !customRegistered[i] {
			continue
		}
		if perm.AllowAbsent {
			res.Bindings = append(res.Bindings, identifierBindingRecord{
				Path: perm.Location.canonicalPath(), Kind: "r4-permission-absent", Source: perm.RuleID,
			})
			continue
		}
		res.Differences = append(res.Differences, fmt.Sprintf("permitted R4 location %s (%s) was absent on both %s and %s",
			perm.Location.canonicalPath(), perm.RuleID, left.Role, right.Role))
	}
	for i, perm := range cfg.EffectCopies {
		if !copyUsed[i] && copyRegistered[i] {
			res.Differences = append(res.Differences, fmt.Sprintf("permitted R4 location %s (%s) was absent on both %s and %s",
				perm.Location.canonicalPath(), perm.RuleID, left.Role, right.Role))
		}
	}
	res.Equal = len(res.Differences) == 0
	return res
}

// compareR4Answers compares each answer of an R4 comparison under the comparison's own answer
// permissions, and the rows its request effects changed under the comparison's own table
// permissions, as compareR4Tables takes them for the comparison's tables, with the table
// permissions that hold for that answer's window rows alone (windowPerms) beside them, and its
// calls under the effect-call permissions of that answer (effectCopies).
func compareR4Answers(left, right r4Observation, cfg r4ComparisonConfig, answerPerms map[string][]identifierR4Permission, tablePerms map[string]map[string]identifierR4Permission, windowPerms map[string]map[string]map[string]identifierR4Permission, effectCopies map[string][]identifierR4EffectCopy, res *identifierComparisonResult) {
	names := sortedMapKeys(left.Answers, right.Answers)
	for _, name := range names {
		lAns, lOK := left.Answers[name]
		rAns, rOK := right.Answers[name]
		if !lOK || !rOK {
			res.differ(fmt.Sprintf("answer:%s presence mismatch: left=%t right=%t", name, lOK, rOK), identifierDifferenceFact{
				Kind: "answer", Location: "answer:" + name, Detail: "answer presence mismatch",
				Left: identifierFactPresence(lOK, lAns.Status), Right: identifierFactPresence(rOK, rAns.Status),
			})
			continue
		}
		ansCfg := cfg.AnswerConfigs[name]
		ansCfg.Mode = cfg.Mode
		if ansCfg.IDBinder == nil {
			ansCfg.IDBinder = cfg.IDBinder
		}
		if len(cfg.CompatRules) > 0 {
			ansCfg.CompatRules = append(slices.Clone(cfg.CompatRules), ansCfg.CompatRules...)
		}
		if perms := answerPerms[name]; len(perms) > 0 {
			ansCfg.R4Permissions = append(slices.Clone(ansCfg.R4Permissions), perms...)
		}
		ansCfg.r4TablePerms = tablePerms
		if scoped := windowPerms[name]; len(scoped) > 0 {
			ansCfg.r4TablePerms = maps.Clone(tablePerms)
			for table, byPath := range scoped {
				merged := maps.Clone(tablePerms[table])
				if merged == nil {
					merged = map[string]identifierR4Permission{}
				}
				maps.Copy(merged, byPath)
				ansCfg.r4TablePerms[table] = merged
			}
		}
		ansCfg.r4EffectCopies = effectCopies[name]
		ansRes := compareIdentifierAnswersUnrecorded(lAns, rAns, ansCfg)
		for _, b := range ansRes.Bindings {
			b.Path = "answer:" + name + ":" + b.Path
			res.Bindings = append(res.Bindings, b)
		}
		res.absorb(ansRes, "answer:"+name+": ", "answer:"+name+":")
		res.liftUnexamined(ansRes, "answer:"+name+":")
	}
}

// r4StoredRows is obs's rows of at's table, a table-column location: the rows of the window of the
// answer at names, or the observation's own rows where it names none.
func r4StoredRows(obs r4Observation, at r4Location) map[string]r4TableRow {
	rows := obs.Tables[at.Table]
	if at.Answer != "" {
		rows = nil
		if effects := obs.Answers[at.Answer].RequestEffects; effects != nil {
			rows = effects.Tables[at.Table]
		}
	}
	byKey, _ := indexR4TableRows(rows)
	return byKey
}

// r4StoredCopies is each side's stored value at copies, a table-column location: the column, a
// JSON path below the row such as after.payload.error, of the row of copies' key (r4StoredRows).
// The right row is the one the left row pairs with through binder, as the comparison pairs it.
func r4StoredCopies(left, right r4Observation, copies r4Location, binder *identifierIDBinder) (any, any, error) {
	lByKey, rByKey := r4StoredRows(left, copies), r4StoredRows(right, copies)
	lRow, ok := lByKey[copies.PrimaryKey]
	if !ok {
		return nil, nil, fmt.Errorf("%s holds no left row", copies.canonicalPath())
	}
	rKey, ok := resolveR4RightRowKey(copies.Table, copies.PrimaryKey, rByKey, binder)
	if !ok {
		return nil, nil, fmt.Errorf("%s pairs with no right row", copies.canonicalPath())
	}
	lv, _ := identifierJSONPathValue(lRow.Columns, "$."+copies.Column)
	rv, _ := identifierJSONPathValue(rByKey[rKey].Columns, "$."+copies.Column)
	return lv, rv, nil
}

// r4EffectCopyTexts is, by call log, the member of a call that holds the JSON text a notification
// or a listener call carries: a notification's envelope payload and a listener call's body payload.
var r4EffectCopyTexts = map[string]string{"nats": "data.json.payload", "listener": "payload.json.payload"}

// r4EffectCopySource is a stored text a case permits H to change, and the rule it changes by: the
// table-column location of the left side's copy (Stored), which another permission of the case
// covers, the rule's id, and Transform, the value the rule makes of a B value.
type r4EffectCopySource struct {
	RuleID    string
	Stored    r4Location
	Transform func(bVal string) (string, error)
}

// r4EffectCopiesOf is the effect-call permissions (r4EffectCopyPermission) of the calls of answer
// that carry one of sources' stored texts: each call of a log of r4EffectCopyTexts on the left side
// whose JSON text holds, at one of members, the left side's stored value, permitted once as a copy
// of the first source that names it, under that source's rule. On the right side as many calls of
// each log must hold there the value the source's rule makes of that stored value, or it fails; the
// comparison then holds each paired call to its own side's stored value.
func r4EffectCopiesOf(left, right r4Observation, answer string, sources []r4EffectCopySource, members ...string) ([]r4EffectCopyPermission, error) {
	carriers := func(obs r4Observation, member, text string) map[string][]int {
		out := map[string][]int{}
		effects := obs.Answers[answer].RequestEffects
		if effects == nil {
			return out
		}
		for log, path := range r4EffectCopyTexts {
			for i, call := range effects.Calls[log] {
				held, _ := identifierJSONPathValue(call, "$."+path)
				raw, isText := held.(string)
				if !isText {
					continue
				}
				if doc, err := decodeStrictJSON([]byte(raw)); err == nil {
					if copied, _ := identifierJSONPathValue(doc, member); copied == any(text) {
						out[log] = append(out[log], i)
					}
				}
			}
		}
		return out
	}
	seen := map[string]bool{}
	var permits []r4EffectCopyPermission
	for _, source := range sources {
		at := source.Stored.canonicalPath()
		if source.Stored.Kind != r4LocTableColumn {
			return nil, fmt.Errorf("%s: an effect-call permission copies a stored table column", at)
		}
		row, ok := r4StoredRows(left, source.Stored)[source.Stored.PrimaryKey]
		if !ok {
			return nil, fmt.Errorf("%s holds no left row", at)
		}
		value, _ := identifierJSONPathValue(row.Columns, "$."+source.Stored.Column)
		lText, isText := value.(string)
		if !isText {
			return nil, fmt.Errorf("%s holds no stored text on the left", at)
		}
		rText, err := source.Transform(lText)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", at, err)
		}
		for _, member := range members {
			lCalls, rCalls := carriers(left, member, lText), carriers(right, member, rText)
			for _, log := range slices.Sorted(maps.Keys(r4EffectCopyTexts)) {
				if len(lCalls[log]) != len(rCalls[log]) {
					return nil, fmt.Errorf("answer %s: %d left %s calls carry %s's stored text at %s, %d right calls its rule's value", answer, len(lCalls[log]), log, at, member, len(rCalls[log]))
				}
				for _, i := range lCalls[log] {
					location := r4EffectCallLocation(answer, log, i, r4EffectCopyTexts[log], member)
					if seen[location.canonicalPath()] {
						continue
					}
					seen[location.canonicalPath()] = true
					permits = append(permits, r4EffectCopyPermission{RuleID: source.RuleID, Location: location, Copies: source.Stored, Check: r4RuleCheck(source.Transform)})
				}
			}
		}
	}
	return permits, nil
}

// r4RuleCheck is the check that H's value, given B's and H's, is the value transform makes of B's.
func r4RuleCheck(transform func(bVal string) (string, error)) func(left, right any) error {
	return func(left, right any) error {
		bVal, bOK := left.(string)
		hVal, hOK := right.(string)
		if !bOK || !hOK {
			return fmt.Errorf("expected string values, got left=%T right=%T", left, right)
		}
		want, err := transform(bVal)
		if err != nil {
			return err
		}
		if hVal != want {
			return fmt.Errorf("H is not the rule's value of B (b_sha=%s h_sha=%s want_sha=%s)", sha256HexString(bVal)[:16], sha256HexString(hVal)[:16], sha256HexString(want)[:16])
		}
		return nil
	}
}

func compareR4Tables(left, right r4Observation, cfg r4ComparisonConfig, tablePerms map[string]map[string]identifierR4Permission, tableCompat map[string][]scopedCompatRule, res *identifierComparisonResult) {
	tables := sortedMapKeys(left.Tables, right.Tables)
	for _, table := range tables {
		lRows, lOK := left.Tables[table]
		rRows, rOK := right.Tables[table]
		if !lOK || !rOK {
			res.differ(fmt.Sprintf("table:%s presence mismatch: left=%t right=%t", table, lOK, rOK), identifierDifferenceFact{
				Kind: "table", Location: "table:" + table, Detail: "table presence mismatch",
				Left: identifierFactPresence(lOK, len(lRows)), Right: identifierFactPresence(rOK, len(rRows)),
			})
			continue
		}
		lByKey, lDup := indexR4TableRows(lRows)
		rByKey, rDup := indexR4TableRows(rRows)
		if lDup != "" {
			res.Differences = append(res.Differences, fmt.Sprintf("table:%s duplicate left primary key %q", table, lDup))
			continue
		}
		if rDup != "" {
			res.Differences = append(res.Differences, fmt.Sprintf("table:%s duplicate right primary key %q", table, rDup))
			continue
		}

		lKeys := make([]string, 0, len(lByKey))
		for k := range lByKey {
			lKeys = append(lKeys, k)
		}
		slices.Sort(lKeys)
		matchedRight := map[string]bool{}

		for _, lKey := range lKeys {
			lRow := lByKey[lKey]
			rKey, ok := resolveR4RightRowKey(table, lKey, rByKey, cfg.IDBinder)
			if !ok {
				res.differ(fmt.Sprintf("table:%s[%s] missing on right", table, lKey), identifierDifferenceFact{
					Kind: "table-row", Location: fmt.Sprintf("table:%s[%s]", table, lKey), Detail: "row missing on right",
					Left: identifierFactOf(lRow.Columns), Right: identifierFactPresence(false, nil),
				})
				continue
			}
			if matchedRight[rKey] {
				res.Differences = append(res.Differences, fmt.Sprintf("table:%s[%s] non-bijective row key match to %s", table, lKey, rKey))
				continue
			}
			matchedRight[rKey] = true
			if rKey != lKey {
				res.Bindings = append(res.Bindings, identifierBindingRecord{
					Path: fmt.Sprintf("table:%s[%s]", table, lKey), Kind: "bound-row-key", Source: lKey + "->" + rKey,
				})
			}
			rRow := rByKey[rKey]
			rowRoot := fmt.Sprintf("table:%s[%s]", table, lKey)
			rowCfg := identifierComparisonConfig{
				Mode:           cfg.Mode,
				IDBinder:       cfg.IDBinder,
				IDPaths:        expandR4TablePaths(table, rowRoot, cfg.TableIDPaths),
				TimestampPaths: expandR4TablePaths(table, rowRoot, cfg.TableTimestamps),
				scopedCompat:   tableCompat[table],
				effect:         cfg.effect,
			}
			lObs := identifierObservedAnswer{Window: left.Window}
			rObs := identifierObservedAnswer{Window: right.Window}
			compareJSONValues(rowRoot, lRow.Columns, rRow.Columns, lObs, rObs, rowCfg, tablePerms[table], res)
		}

		rKeys := make([]string, 0, len(rByKey))
		for k := range rByKey {
			if !matchedRight[k] {
				rKeys = append(rKeys, k)
			}
		}
		slices.Sort(rKeys)
		for _, extra := range rKeys {
			res.differ(fmt.Sprintf("table:%s[%s] unexpected extra row on right", table, extra), identifierDifferenceFact{
				Kind: "table-row", Location: fmt.Sprintf("table:%s[%s]", table, extra), Detail: "unexpected extra row on right",
				Left: identifierFactPresence(false, nil), Right: identifierFactOf(rByKey[extra].Columns),
			})
		}
	}
}

func r4TableCompatPath(loc r4Location, jsonPath string) (string, error) {
	base := loc.canonicalPath()
	switch {
	case jsonPath == "" || jsonPath == "$":
		return base, nil
	case strings.HasPrefix(jsonPath, "$.") || strings.HasPrefix(jsonPath, "$["):
		return base + jsonPath[1:], nil
	default:
		return "", fmt.Errorf("JSONPath %q must be empty, \"$\", or start with \"$.\" or \"$[\"", jsonPath)
	}
}

func indexR4TableRows(rows []r4TableRow) (map[string]r4TableRow, string) {
	byKey := make(map[string]r4TableRow, len(rows))
	for _, row := range rows {
		if _, exists := byKey[row.Key]; exists {
			return nil, row.Key
		}
		byKey[row.Key] = row
	}
	return byKey, ""
}

func resolveR4RightRowKey(table, leftKey string, rightByKey map[string]r4TableRow, binder *identifierIDBinder) (string, bool) {
	if _, ok := rightByKey[leftKey]; ok {
		return leftKey, true
	}
	if binder == nil {
		return "", false
	}
	if mapped, ok := binder.leftToRight[leftKey]; ok {
		if _, exists := rightByKey[mapped]; exists {
			return mapped, true
		}
	}
	if candidate, rewrites := r4BoundRowKey(table, leftKey, binder); len(rewrites) > 0 {
		if _, exists := rightByKey[candidate]; exists {
			return candidate, true
		}
	}
	return "", false
}

// r4KeyRewrite is one column=value part of a row key that r4BoundRowKey writes as the right side's
// value, with the source of the pair it writes it by.
type r4KeyRewrite struct{ column, left, right, source string }

// r4BoundRowKey is leftKey, a row key of table, with each column=value part whose value the binder
// pairs written as the right side's value, and each part it wrote. An integer is written so only
// under a column that holds an id of its pair's kind (identifierMemberHoldsIDKind), as rowSignature
// writes one: a small integer of one kind is often the value of an unrelated key column too, as an
// events.id pair 1/2 meets message_deliveries.attempt 1. Such a column takes first the pair that
// row pairing bound for its kind (identifierIDBinder.keys), which the value pairs may not hold.
func r4BoundRowKey(table, leftKey string, binder *identifierIDBinder) (string, []r4KeyRewrite) {
	parts := strings.Split(leftKey, ",")
	var rewrites []r4KeyRewrite
	for i, part := range parts {
		column, value, hasEq := strings.Cut(part, "=")
		if !hasEq {
			continue
		}
		if mapped, kind, ok := binder.keyPairFor(table, column, value); ok {
			parts[i] = column + "=" + mapped
			rewrites = append(rewrites, r4KeyRewrite{column: column, left: value, right: mapped, source: kind})
			continue
		}
		mapped, ok := binder.leftToRight[value]
		if !ok {
			continue
		}
		source := binder.leftSource[value]
		if identifierDecimalInteger(value) && !identifierMemberHoldsIDKind(table, column, source) {
			continue
		}
		parts[i] = column + "=" + mapped
		rewrites = append(rewrites, r4KeyRewrite{column: column, left: value, right: mapped, source: source})
	}
	return strings.Join(parts, ","), rewrites
}

// r4BindWindowEvents binds, in binder, each events row a window of left wrote to the row right's
// window of the same answer (r4ObserveWindow) wrote of the same type for the same item: the message
// or comment a receipt names (payload.message_id, payload.comment_id) or the item a creation event
// carries (payload.id), the left's id of it as binder pairs it with the right's. Two sides that
// number their events apart, as two role stacks do, then pair those rows by key, and each value that
// names one of them, whatever else of the two rows differs. Rows of one type and item pair in id
// order where both windows hold as many of them, and none where they do not.
func r4BindWindowEvents(binder *identifierIDBinder, left, right r4Observation) {
	events := func(d *identifierRequestEffectDelta, item func(string) string) map[string][]int64 {
		out := map[string][]int64{}
		for _, row := range d.Tables["events"] {
			after, _ := row.Columns["after"].(map[string]any)
			number, _ := after["id"].(json.Number)
			id, err := number.Int64()
			kind, _ := after["type"].(string)
			payload, _ := after["payload"].(map[string]any)
			var named string
			for _, member := range []string{"message_id", "comment_id", "id"} {
				if named, _ = payload[member].(string); named != "" {
					break
				}
			}
			if err != nil || kind == "" || named == "" {
				continue
			}
			key := kind + "\x00" + item(named)
			out[key] = append(out[key], id)
		}
		for _, ids := range out {
			slices.Sort(ids)
		}
		return out
	}
	leftItem := func(id string) string {
		if partner, bound := binder.leftToRight[id]; bound {
			return partner
		}
		return id
	}
	for _, name := range sortedMapKeys(left.Answers, nil) {
		l, r := left.Answers[name].RequestEffects, right.Answers[name].RequestEffects
		if !identifierRequestEffectsObserved(l) || !identifierRequestEffectsObserved(r) {
			continue
		}
		lEvents, rEvents := events(l, leftItem), events(r, func(id string) string { return id })
		for _, key := range sortedMapKeys(lEvents, nil) {
			ls, rs := lEvents[key], rEvents[key]
			if len(ls) != len(rs) {
				continue
			}
			for i := range ls {
				if ls[i] != rs[i] {
					_ = binder.BindPair(strconv.FormatInt(ls[i], 10), strconv.FormatInt(rs[i], 10), "events.id")
				}
			}
		}
	}
}

// r4BoundSource is source, a name a window's delta gives a copied time by
// (identifierRequestEffectDelta.SourceTimes, "table.column[name=value,...]"), with each value binder
// pairs written as its partner: the right side's name of the same source, where a row is named by an
// id each side drew on its own.
func r4BoundSource(binder *identifierIDBinder, source string) string {
	head, rest, opened := strings.Cut(source, "[")
	body, closed := strings.CutSuffix(rest, "]")
	if !opened || !closed {
		return source
	}
	parts := strings.Split(body, ",")
	for i, part := range parts {
		name, value, _ := strings.Cut(part, "=")
		if partner, bound := binder.leftToRight[value]; bound {
			parts[i] = name + "=" + partner
		}
	}
	return head + "[" + strings.Join(parts, ",") + "]"
}

func expandR4TablePaths[T any](table, rowRoot string, src map[string]T) map[string]T {
	if len(src) == 0 {
		return nil
	}
	out := map[string]T{}
	prefix := table + "."
	for k, v := range src {
		if strings.HasPrefix(k, rowRoot+".") {
			out[k] = v
		} else if suffix, ok := strings.CutPrefix(k, prefix); ok {
			out[rowRoot+"."+suffix] = v
		}
	}
	return out
}

func compareR4Logs(left, right r4Observation, cfg r4ComparisonConfig, logPerms map[string]map[int]map[string]int, used []bool, res *identifierComparisonResult) {
	streams := sortedMapKeys(left.Logs, right.Logs)
	for _, stream := range streams {
		lEntries, lOK := left.Logs[stream]
		rEntries, rOK := right.Logs[stream]
		if !lOK || !rOK {
			res.differ(fmt.Sprintf("log:%s presence mismatch: left=%t right=%t", stream, lOK, rOK), identifierDifferenceFact{
				Kind: "log", Location: "log:" + stream, Detail: "log stream presence mismatch",
				Left: identifierFactPresence(lOK, len(lEntries)), Right: identifierFactPresence(rOK, len(rEntries)),
			})
			continue
		}
		if len(lEntries) != len(rEntries) {
			res.differ(fmt.Sprintf("log:%s line count mismatch: left=%d right=%d", stream, len(lEntries), len(rEntries)), identifierDifferenceFact{
				Kind: "log", Location: "log:" + stream, Detail: "log line count mismatch",
				Left: identifierFactOf(len(lEntries)), Right: identifierFactOf(len(rEntries)),
			})
			continue
		}
		for idx := range lEntries {
			lEntry := lEntries[idx]
			rEntry := rEntries[idx]
			lWin := lEntry.Window
			if lWin.Start.IsZero() && lWin.End.IsZero() {
				lWin = left.Window
			}
			rWin := rEntry.Window
			if rWin.Start.IsZero() && rWin.End.IsZero() {
				rWin = right.Window
			}
			attrs := sortedMapKeys(lEntry.Attrs, rEntry.Attrs)
			for _, attr := range attrs {
				path := fmt.Sprintf("log:%s[%d].%s", stream, idx, attr)
				lVal, lHas := lEntry.Attrs[attr]
				rVal, rHas := rEntry.Attrs[attr]

				if permIdx, hasPerm := logPerms[stream][idx][attr]; hasPerm {
					used[permIdx] = true
					perm := cfg.Permitted[permIdx]
					var lv, rv any
					if lHas {
						lv = lVal
					}
					if rHas {
						rv = rVal
					}
					if err := verifyR4Transform(perm, lv, rv); err != nil {
						res.differ(fmt.Sprintf("%s failed R4 rule %s: %v", path, perm.RuleID, err), identifierDifferenceFact{
							Kind: "r4-permission", Location: path, Detail: "failed R4 rule " + perm.RuleID,
							Left: identifierFactPresence(lHas, lVal), Right: identifierFactPresence(rHas, rVal),
						})
					} else {
						res.Bindings = append(res.Bindings, identifierBindingRecord{
							Path: path, Kind: "r4-transform:" + string(perm.Kind), Source: perm.RuleID,
						})
					}
					continue
				}
				if !lHas || !rHas {
					res.differ(fmt.Sprintf("%s presence mismatch: left=%t right=%t", path, lHas, rHas), identifierDifferenceFact{
						Kind: "log", Location: path, Detail: "log attribute presence mismatch",
						Left: identifierFactPresence(lHas, lVal), Right: identifierFactPresence(rHas, rVal),
					})
					continue
				}
				if cfg.LogLeftLineFeeds[path] {
					ls, ok := lVal.(string)
					if !ok {
						res.Differences = append(res.Differences, fmt.Sprintf("%s lone-CR-to-LF view expects a string: left=%T", path, lVal))
						continue
					}
					lVal = r4StringLoneCRToLF(ls)
				}
				attrKey := stream + "." + attr
				if tsBind, ok := cfg.LogTimestampAttrs[attrKey]; ok {
					compareTimestampValue(path, lVal, rVal, lWin, rWin, tsBind, res)
					continue
				}
				if idSrc, ok := cfg.LogIDAttrs[attrKey]; ok {
					compareBoundIDValue(path, lVal, rVal, idSrc, cfg.IDBinder, res)
					continue
				}
				if checkFn, ok := cfg.LogRunScopedAttrs[attrKey]; ok {
					ls, lStr := lVal.(string)
					rs, rStr := rVal.(string)
					if !lStr || !rStr {
						res.Differences = append(res.Differences, fmt.Sprintf("%s run-scoped attr expects strings: left=%T right=%T", path, lVal, rVal))
						continue
					}
					if err := checkFn(ls, rs); err != nil {
						res.Differences = append(res.Differences, fmt.Sprintf("%s run-scoped binding failed: %v", path, err))
					} else {
						res.Bindings = append(res.Bindings, identifierBindingRecord{
							Path: path, Kind: "log-run-scoped", Source: attrKey,
						})
					}
					continue
				}
				compareJSONValues(path, lVal, rVal, identifierObservedAnswer{Window: lWin}, identifierObservedAnswer{Window: rWin},
					identifierComparisonConfig{Mode: cfg.Mode, IDBinder: cfg.IDBinder}, nil, res)
			}
		}
	}
}

func verifyR4Transform(perm r4PermittedTransform, left, right any) error {
	if left == nil && right == nil {
		if perm.AllowAbsent {
			return nil
		}
		return fmt.Errorf("absent/null on both B and H without AllowAbsent")
	}
	if left == nil || right == nil {
		return fmt.Errorf("presence mismatch: left_nil=%t right_nil=%t", left == nil, right == nil)
	}
	bVal, bOK := left.(string)
	hVal, hOK := right.(string)
	if !bOK || !hOK {
		return fmt.Errorf("expected string values, got left=%T right=%T", left, right)
	}
	wantH, err := computeR4Expected(perm, bVal)
	if err != nil {
		return err
	}
	if hVal == bVal {
		return fmt.Errorf("H equals B at permitted location (missing R4 %s protection; sha256=%s len=%d)",
			perm.Kind, sha256HexString(hVal)[:16], len(hVal))
	}
	if hVal != wantH {
		return fmt.Errorf("H does not equal %s(B) (b_sha=%s b_len=%d h_sha=%s h_len=%d want_sha=%s want_len=%d)",
			perm.Kind, sha256HexString(bVal)[:16], len(bVal), sha256HexString(hVal)[:16], len(hVal), sha256HexString(wantH)[:16], len(wantH))
	}
	return nil
}

func computeR4Expected(perm r4PermittedTransform, bVal string) (string, error) {
	switch perm.Kind {
	case r4TransformWholeIdentifier:
		return computeR4PlaceholderExpected(bVal, perm.Slot, perm.Quoted, r4LoneCRWords)
	case r4TransformRequestPath:
		return computeR4PlaceholderExpected(bVal, perm.Slot, perm.Quoted, r4LoneCRPathWords)
	case r4TransformLoneCRToLF:
		if perm.Slot == "" {
			if !r4StringHoldsLoneCR(bVal) {
				return "", fmt.Errorf("B value holds no lone CR (sha256=%s len=%d)", sha256HexString(bVal)[:16], len(bVal))
			}
			return r4StringLoneCRToLF(bVal), nil
		}
		if !r4StringHoldsLoneCR(perm.Slot) {
			return "", fmt.Errorf("declared lone-cr-to-lf slot holds no lone CR")
		}
		needle, repl := perm.Slot, r4StringLoneCRToLF(perm.Slot)
		if perm.Quoted {
			needle = strconv.Quote(needle)
			repl = strconv.Quote(repl)
		}
		if !strings.Contains(bVal, needle) {
			return "", fmt.Errorf("B value does not contain declared lone-cr-to-lf slot (b_sha=%s)", sha256HexString(bVal)[:16])
		}
		return strings.ReplaceAll(bVal, needle, repl), nil
	case r4TransformBoundedReconcileView:
		if perm.Expected == "" {
			return "", fmt.Errorf("bounded-reconcile-view requires non-empty Expected")
		}
		if r4StringHoldsLoneCR(perm.Expected) || !strings.Contains(perm.Expected, r4LoneCRPathWords) {
			return "", fmt.Errorf("bounded-reconcile-view Expected must contain LoneCRPathWords and no lone CR")
		}
		if perm.Slot != "" {
			if !strings.Contains(bVal, perm.Slot) {
				return "", fmt.Errorf("B value does not contain declared bounded-reconcile-view slot (b_sha=%s)", sha256HexString(bVal)[:16])
			}
			return strings.ReplaceAll(bVal, perm.Slot, perm.Expected), nil
		}
		return perm.Expected, nil
	case r4TransformUnfilledSuccessorLink:
		if perm.Expected == "" || !strings.HasPrefix(perm.Expected, "</") ||
			!strings.Contains(perm.Expected, `>; rel="successor-version"`) ||
			!strings.Contains(perm.Expected, "{") || !strings.Contains(perm.Expected, "}") ||
			r4StringHoldsLoneCR(perm.Expected) || strings.Contains(strings.ToLower(perm.Expected), "%0d") {
			return "", fmt.Errorf("unfilled-successor-link Expected is not a clean template successor Link")
		}
		if !strings.HasPrefix(bVal, "</") || !strings.Contains(bVal, `>; rel="successor-version"`) {
			return "", fmt.Errorf("B value is not a successor-version Link header")
		}
		return perm.Expected, nil
	case r4TransformAccessLogPath:
		if perm.Expected == "" || r4StringHoldsLoneCR(perm.Expected) ||
			(perm.Expected != "-" && !strings.HasPrefix(perm.Expected, "/")) {
			return "", fmt.Errorf("access-log-path Expected must be '-' or a route pattern starting with '/'")
		}
		return perm.Expected, nil
	case r4TransformQuotedQuestionWords:
		return computeR4QuotedQuestionExpected(bVal, perm.Slot)
	default:
		return "", fmt.Errorf("unknown R4 transform kind %q", perm.Kind)
	}
}

func computeR4PlaceholderExpected(bVal, slot string, quoted bool, words string) (string, error) {
	if slot == "" {
		if !r4StringHoldsLoneCR(bVal) {
			return "", fmt.Errorf("B value holds no lone CR (sha256=%s len=%d)", sha256HexString(bVal)[:16], len(bVal))
		}
		return words, nil
	}
	if !r4StringHoldsLoneCR(slot) {
		return "", fmt.Errorf("declared slot holds no lone CR")
	}
	needle, repl := slot, words
	if quoted {
		needle = strconv.Quote(needle)
		repl = strconv.Quote(repl)
	}
	if !strings.Contains(bVal, needle) {
		return "", fmt.Errorf("B value does not contain declared lone-CR slot (b_sha=%s)", sha256HexString(bVal)[:16])
	}
	return strings.ReplaceAll(bVal, needle, repl), nil
}

func computeR4QuotedQuestionExpected(bVal, slot string) (string, error) {
	quotedPlaceholder := strconv.Quote(r4QuotedQuestionWords)
	if slot != "" {
		if r4StringHoldsLoneCR(slot) {
			quotedSlot := strconv.Quote(slot)
			if strings.Contains(bVal, quotedSlot) {
				return strings.ReplaceAll(bVal, quotedSlot, quotedPlaceholder), nil
			}
		}
		if r4RawQuotedHasLoneCR(slot) && strings.Contains(bVal, slot) {
			return strings.ReplaceAll(bVal, slot, quotedPlaceholder), nil
		}
		return "", fmt.Errorf("B value does not contain declared lone-CR quoted question slot (b_sha=%s)", sha256HexString(bVal)[:16])
	}
	start := 0
	if idx := strings.Index(bVal, `asking "`); idx >= 0 {
		start = idx + len("asking ")
	} else if !strings.HasPrefix(bVal, `"`) {
		return "", fmt.Errorf("B value does not contain a quoted approval question (b_sha=%s)", sha256HexString(bVal)[:16])
	}
	rest := bVal[start:]
	if quoted, err := strconv.QuotedPrefix(rest); err == nil {
		unq, err := strconv.Unquote(quoted)
		if err != nil || !r4StringHoldsLoneCR(unq) {
			return "", fmt.Errorf("quoted approval question on B holds no lone CR (b_sha=%s)", sha256HexString(bVal)[:16])
		}
		return bVal[:start] + quotedPlaceholder + rest[len(quoted):], nil
	}
	end := strings.Index(rest[1:], `"`)
	if end < 0 {
		return "", fmt.Errorf("unterminated quoted approval question on B (b_sha=%s)", sha256HexString(bVal)[:16])
	}
	seg := rest[:end+2]
	if !r4RawQuotedHasLoneCR(seg) {
		return "", fmt.Errorf("undecodable quoted segment on B holds no lone \\r escape (b_sha=%s)", sha256HexString(bVal)[:16])
	}
	return bVal[:start] + quotedPlaceholder + rest[len(seg):], nil
}

func r4StringHoldsLoneCR(s string) bool {
	for i := range len(s) {
		if s[i] == '\r' && (i+1 == len(s) || s[i+1] != '\n') {
			return true
		}
	}
	return false
}

func r4StringLoneCRToLF(s string) string {
	if !r4StringHoldsLoneCR(s) {
		return s
	}
	out := []byte(s)
	for i := range len(out) {
		if s[i] == '\r' && (i+1 == len(s) || s[i+1] != '\n') {
			out[i] = '\n'
		}
	}
	return string(out)
}

func r4RawQuotedHasLoneCR(seg string) bool {
	for i := 0; i+1 < len(seg); i++ {
		if seg[i] != '\\' {
			continue
		}
		if seg[i+1] == 'r' && !strings.HasPrefix(seg[i+2:], `\n`) {
			return true
		}
		i++
	}
	return false
}

// compareR4StoredMember compares a stored answer, its bytes or a JSON text a string holds, under an
// R4 permission of one of its members (identifierR4Permission.Member): Check verifies H's string at
// the member from B's, B's answer holds that string nowhere else, and the rest of the answer
// compares token by token under the comparison's verified id and time substitutions, with that one
// pair of strings taken as one more (compareIdentifierRawJSON).
func compareR4StoredMember(path string, left, right any, lObs, rObs identifierObservedAnswer, cfg identifierComparisonConfig, perm identifierR4Permission, res *identifierComparisonResult) {
	failed := func(err error) {
		res.differ(fmt.Sprintf("%s failed R4 rule %s: %v", path, perm.RuleID, err), identifierDifferenceFact{
			Kind: "r4-permission", Location: path, Detail: "failed R4 rule " + perm.RuleID, Left: identifierFactOf(left), Right: identifierFactOf(right),
		})
	}
	stored := func(v any) ([]byte, string, bool) {
		switch tv := v.(type) {
		case identifierRawJSONBytes:
			return tv, "raw bytes differ outside verified value substitutions", true
		case string:
			return []byte(tv), "nested JSON text differs outside verified value substitutions", identifierNestedJSON(tv)
		}
		return nil, "", false
	}
	lRaw, detail, lOK := stored(left)
	rRaw, rDetail, rOK := stored(right)
	if !lOK || !rOK || detail != rDetail {
		failed(fmt.Errorf("expected a stored JSON answer of one form on both sides, got left=%T right=%T", left, right))
		return
	}
	lDoc, lErr := decodeStrictJSON(lRaw)
	rDoc, rErr := decodeStrictJSON(rRaw)
	if lErr != nil || rErr != nil {
		failed(fmt.Errorf("stored answers are not one JSON text each (left: %v, right: %v)", lErr, rErr))
		return
	}
	lv, _ := identifierJSONAt(lDoc, "$."+perm.Member)
	rv, _ := identifierJSONAt(rDoc, "$."+perm.Member)
	ls, lText := lv.(string)
	rs, rText := rv.(string)
	if !lText || !rText {
		failed(fmt.Errorf("no string at %q on both sides", perm.Member))
		return
	}
	if held := identifierStringValues(lDoc, ls); held != 1 {
		failed(fmt.Errorf("B's stored answer holds the string at %q %d times", perm.Member, held))
		return
	}
	if err := perm.Check(ls, rs); err != nil {
		failed(err)
		return
	}
	cfg.storedMember = [3]string{perm.Member[strings.LastIndexByte(perm.Member, '.')+1:], ls, rs}
	if !compareIdentifierRawJSON(path, lRaw, rRaw, lObs, rObs, cfg, res) {
		res.differ(path+" "+detail, identifierDifferenceFact{
			Kind: "raw-bytes", Location: path, Detail: detail, Left: identifierFactOf(left), Right: identifierFactOf(right),
		})
		return
	}
	res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "r4-permission", Source: perm.RuleID})
}

// identifierStringValues counts the string values, not member names, of a decoded JSON value
// equal to s.
func identifierStringValues(v any, s string) int {
	switch tv := v.(type) {
	case string:
		if tv == s {
			return 1
		}
	case map[string]any:
		n := 0
		for _, member := range tv {
			n += identifierStringValues(member, s)
		}
		return n
	case []any:
		n := 0
		for _, element := range tv {
			n += identifierStringValues(element, s)
		}
		return n
	}
	return 0
}

func sortedMapKeys[V any](a, b map[string]V) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		seen[k] = struct{}{}
	}
	for k := range b {
		seen[k] = struct{}{}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

const (
	wbRecipientPreference  = `return=representation; include="dispatch-recipients"`
	wbCanonicalWriteHeader = "Dispatch-Canonical-Write-Value"
)

func wbCloneMapWithout(m map[string]any, drop string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != drop {
			out[k] = v
		}
	}
	return out
}

func jsonFinalTopLevelKey(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return "", err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return "", fmt.Errorf("expected JSON object, got %v", tok)
	}
	last := ""
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return "", err
		}
		k, ok := kTok.(string)
		if !ok {
			return "", fmt.Errorf("expected object key string, got %T", kTok)
		}
		last = k
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return "", err
		}
	}
	return last, nil
}

func wbRequireHeaderAbsentBoth(ruleID, header string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if lPresent || rPresent {
			res.Differences = append(res.Differences, fmt.Sprintf("header:%s (%s) must be absent on both W and B: left=%v right=%v", header, ruleID, lVals, rVals))
		}
		return true
	}
}

func wbRequireHeaderExactBoth(ruleID, header string, want []string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if !lPresent || !rPresent || !slices.Equal(lVals, want) || !slices.Equal(rVals, want) {
			res.Differences = append(res.Differences, fmt.Sprintf("header:%s (%s) must equal %v on both W and B: left=%v(%t) right=%v(%t)", header, ruleID, want, lVals, lPresent, rVals, rPresent))
		}
		return true
	}
}

func wbRequireHeaderAdded(ruleID, header string, want []string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if lPresent {
			res.Differences = append(res.Differences, fmt.Sprintf("header:%s (%s) must be absent on W, got %v", header, ruleID, lVals))
			return true
		}
		if !rPresent || !slices.Equal(rVals, want) {
			res.Differences = append(res.Differences, fmt.Sprintf("header:%s (%s) must equal %v on B, got %v(%t)", header, ruleID, want, rVals, rPresent))
			return true
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:" + header, Kind: "compat", Source: ruleID})
		return true
	}
}

// wbRequireVaryAddsPrefer is WB-2's and WB-3's Vary clause as list v1 states it: B sends W's Vary
// field lines and one more, Prefer. A B that joins the lines into one field line takes no entry.
func wbRequireVaryAddsPrefer(ruleID string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if !rPresent || slices.ContainsFunc(splitHeaderTokens(lVals), func(tok string) bool { return strings.EqualFold(tok, "Prefer") }) ||
			!slices.Equal(rVals, append(slices.Clone(lVals), "Prefer")) {
			res.Differences = append(res.Differences, fmt.Sprintf("header:Vary (%s) must be W's Vary field lines and one more, Prefer: left=%v right=%v", ruleID, lVals, rVals))
			return true
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:Vary", Kind: "compat", Source: ruleID})
		return true
	}
}

// wbRequireVaryDoublePrefer is WB-4's wire Vary clause as list v1 states it: B sends the two field
// lines Prefer and Prefer in place of W's.
func wbRequireVaryDoublePrefer(ruleID string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if !lPresent || slices.ContainsFunc(splitHeaderTokens(lVals), func(tok string) bool { return strings.EqualFold(tok, "Prefer") }) ||
			!rPresent || !slices.Equal(rVals, []string{"Prefer", "Prefer"}) {
			res.Differences = append(res.Differences, fmt.Sprintf("header:Vary (%s) must change W's Vary to the field lines Prefer, Prefer on B: left=%v right=%v", ruleID, lVals, rVals))
			return true
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:Vary", Kind: "compat", Source: ruleID})
		return true
	}
}

func wbRequire204To200ContentLength(ruleID string) identifierCompatHeaderCheck {
	return func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
		if lPresent || !rPresent || len(rVals) != 1 {
			res.Differences = append(res.Differences, fmt.Sprintf("header:Content-Length (%s) must be absent on W 204 and present on B 200: left=%v(%t) right=%v(%t)", ruleID, lVals, lPresent, rVals, rPresent))
			return true
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:Content-Length", Kind: "compat", Source: ruleID})
		return true
	}
}

func wbUnwrapObjectWriteRecipients(ruleID string, want expectedWriteRecipients, requireStatusChangeShape bool) func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
	return func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		lObj, lOK := left.(map[string]any)
		rObj, rOK := right.(map[string]any)
		if !lOK || !rOK {
			return nil, nil, false, fmt.Errorf("%s requires JSON objects on W and B, got left=%T right=%T", ruleID, left, right)
		}
		if _, hasOnW := lObj["write_recipients"]; hasOnW {
			return nil, nil, false, fmt.Errorf("%s requires W body to omit write_recipients", ruleID)
		}
		rawRecip, hasOnB := rObj["write_recipients"]
		if !hasOnB {
			return nil, nil, false, fmt.Errorf("%s requires B body to include write_recipients", ruleID)
		}
		if requireStatusChangeShape {
			if _, hasIssue := lObj["issue"]; !hasIssue {
				return nil, nil, false, fmt.Errorf("%s requires status-change {issue, changed} object on W", ruleID)
			}
			if _, hasChanged := lObj["changed"]; !hasChanged {
				return nil, nil, false, fmt.Errorf("%s requires status-change {issue, changed} object on W", ruleID)
			}
		}
		if err := validateWriteRecipients(rawRecip, want, cfg.IDBinder); err != nil {
			return nil, nil, false, fmt.Errorf("%s write_recipients contract failed: %w", ruleID, err)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.write_recipients", Kind: "compat", Source: ruleID})
		return lObj, wbCloneMapWithout(rObj, "write_recipients"), false, nil
	}
}

func wbCheckFinalWriteRecipientsWire(ruleID string) func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
	return func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
		if !bytes.HasSuffix(left.Body, []byte{'\n'}) || !bytes.HasSuffix(right.Body, []byte{'\n'}) {
			return fmt.Errorf("both W and B object answers must end with LF")
		}
		last, err := jsonFinalTopLevelKey(right.Body)
		if err != nil {
			return fmt.Errorf("inspect final top-level member on B: %w", err)
		}
		if last != "write_recipients" {
			return fmt.Errorf("write_recipients must be the final top-level member on B, got %q", last)
		}
		return nil
	}
}

func wbUnwrapCanonicalEnvelope(ruleID string, isNoContent bool, want expectedWriteRecipients) func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
	return func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		rObj, ok := right.(map[string]any)
		if !ok {
			return nil, nil, false, fmt.Errorf("%s requires canonical envelope object on B, got %T", ruleID, right)
		}
		if len(rObj) != 2 {
			return nil, nil, false, fmt.Errorf("%s canonical envelope must have exactly 2 keys (value, write_recipients), got %d", ruleID, len(rObj))
		}
		val, hasVal := rObj["value"]
		rawRecip, hasRecip := rObj["write_recipients"]
		if !hasVal || !hasRecip {
			return nil, nil, false, fmt.Errorf("%s canonical envelope missing value or write_recipients", ruleID)
		}
		if err := validateWriteRecipients(rawRecip, want, cfg.IDBinder); err != nil {
			return nil, nil, false, fmt.Errorf("%s write_recipients contract failed: %w", ruleID, err)
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.write_recipients", Kind: "compat", Source: ruleID})
		if isNoContent {
			if left != nil {
				return nil, nil, false, fmt.Errorf("%s 204 envelope requires empty/nil W body, got %T", ruleID, left)
			}
			if val != nil {
				return nil, nil, false, fmt.Errorf("%s 204 envelope requires value=null on B, got %T", ruleID, val)
			}
			return nil, nil, true, nil
		}
		if _, ok := left.([]any); !ok {
			return nil, nil, false, fmt.Errorf("%s array envelope requires bare JSON array on W, got %T", ruleID, left)
		}
		if _, ok := val.([]any); !ok {
			return nil, nil, false, fmt.Errorf("%s array envelope requires array value on B, got %T", ruleID, val)
		}
		return left, val, false, nil
	}
}

func wb1FreshObjectWriteRecipients(want expectedWriteRecipients) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:        "WB-1",
		Version:   wToBCompatibilityListV1Version,
		WireCheck: wbCheckFinalWriteRecipientsWire("WB-1"),
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Idempotency-Replayed": wbRequireHeaderAbsentBoth("WB-1", "Idempotency-Replayed"),
			"Preference-Applied":   wbRequireHeaderAbsentBoth("WB-1", "Preference-Applied"),
		},
		UnwrapBody: wbUnwrapObjectWriteRecipients("WB-1", want, false),
	}
}

func wb1StoredResponseTableRule(loc r4Location, jsonPath string, want expectedWriteRecipients) r4TableCompatibilityRule {
	return r4TableCompatibilityRule{
		Location: loc,
		JSONPath: jsonPath,
		Rule: identifierCompatibilityRule{
			ID:         "WB-1",
			Version:    wToBCompatibilityListV1Version,
			UnwrapBody: wbUnwrapObjectWriteRecipients("WB-1", want, false),
		},
	}
}

func wb2UnkeyedNoPreferVary() identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:      "WB-2",
		Version: wToBCompatibilityListV1Version,
		WireCheck: func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
			if left.Status != right.Status || (left.Status != http.StatusNoContent && left.Status != http.StatusOK) {
				return fmt.Errorf("WB-2 requires matching 204 or 200 status, got left=%d right=%d", left.Status, right.Status)
			}
			if left.Status == http.StatusNoContent {
				if len(left.Body) != 0 || len(right.Body) != 0 {
					return fmt.Errorf("WB-2 204 requires empty bodies on both sides")
				}
				return nil
			}
			if !bytes.HasSuffix(left.Body, []byte{'\n'}) || !bytes.HasSuffix(right.Body, []byte{'\n'}) {
				return fmt.Errorf("WB-2 array response requires trailing LF on both W and B")
			}
			lVal, err := decodeStrictJSON(left.Body)
			if err != nil {
				return err
			}
			if _, ok := lVal.([]any); !ok {
				return fmt.Errorf("WB-2 200 requires bare JSON array, got %T", lVal)
			}
			return nil
		},
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Vary":                 wbRequireVaryAddsPrefer("WB-2"),
			"Preference-Applied":   wbRequireHeaderAbsentBoth("WB-2", "Preference-Applied"),
			wbCanonicalWriteHeader: wbRequireHeaderAbsentBoth("WB-2", wbCanonicalWriteHeader),
		},
	}
}

func wb3UnkeyedPreferEnvelope(want expectedWriteRecipients) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:                     "WB-3",
		Version:                wToBCompatibilityListV1Version,
		AllowCanonicalEnvelope: true,
		AllowStatusChange:      &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusNoContent, RightStatus: http.StatusOK},
		WireCheck: func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
			if right.Status != http.StatusOK || (left.Status != http.StatusNoContent && left.Status != http.StatusOK) {
				return fmt.Errorf("WB-3 requires W 204/200 -> B 200, got left=%d right=%d", left.Status, right.Status)
			}
			if !bytes.HasSuffix(right.Body, []byte{'\n'}) {
				return fmt.Errorf("WB-3 requires B envelope with trailing LF")
			}
			if left.Status == http.StatusNoContent {
				if len(left.Body) != 0 {
					return fmt.Errorf("WB-3 204 requires empty W body")
				}
				return nil
			}
			if !bytes.HasSuffix(left.Body, []byte{'\n'}) {
				return fmt.Errorf("WB-3 200 array requires trailing LF on W")
			}
			return nil
		},
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Vary":                 wbRequireVaryAddsPrefer("WB-3"),
			"Preference-Applied":   wbRequireHeaderAdded("WB-3", "Preference-Applied", []string{wbRecipientPreference}),
			wbCanonicalWriteHeader: wbRequireHeaderAbsentBoth("WB-3", wbCanonicalWriteHeader),
			"Content-Type": func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
				if !lPresent && rPresent && slices.Equal(rVals, []string{"application/json"}) {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:Content-Type", Kind: "compat", Source: "WB-3"})
					return true
				}
				return lPresent && rPresent && slices.Equal(lVals, rVals)
			},
			"Content-Length": func(lVals []string, lPresent bool, rVals []string, rPresent bool, res *identifierComparisonResult) bool {
				if !lPresent && rPresent && len(rVals) == 1 {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "header:Content-Length", Kind: "compat", Source: "WB-3"})
					return true
				}
				return false
			},
		},
		UnwrapBody: func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			return wbUnwrapCanonicalEnvelope("WB-3", left == nil, want)(left, right, cfg, res)
		},
	}
}

func wb4KeyedWireNoPrefer(isNoContent bool) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:                     "WB-4",
		Version:                wToBCompatibilityListV1Version,
		AllowCanonicalEnvelope: !isNoContent,
		WireCheck: func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
			wantStatus := http.StatusOK
			if isNoContent {
				wantStatus = http.StatusNoContent
			}
			if left.Status != wantStatus || right.Status != wantStatus {
				return fmt.Errorf("WB-4 wire no-prefer requires status %d on both sides, got left=%d right=%d", wantStatus, left.Status, right.Status)
			}
			if isNoContent {
				if len(left.Body) != 0 || len(right.Body) != 0 {
					return fmt.Errorf("WB-4 restored 204 requires empty bodies")
				}
				return nil
			}
			if !bytes.HasSuffix(left.Body, []byte{'\n'}) {
				return fmt.Errorf("WB-4 array requires trailing LF on W")
			}
			if bytes.HasSuffix(right.Body, []byte{'\n'}) {
				return fmt.Errorf("WB-4 restored B array must omit trailing LF (301 vs 302 bytes)")
			}
			lVal, err := decodeStrictJSON(left.Body)
			if err != nil {
				return err
			}
			if _, ok := lVal.([]any); !ok {
				return fmt.Errorf("WB-4 restored array requires bare JSON array on W, got %T", lVal)
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.trailing_lf", Kind: "compat", Source: "WB-4"})
			return nil
		},
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Vary":                 wbRequireVaryDoublePrefer("WB-4"),
			"Preference-Applied":   wbRequireHeaderAbsentBoth("WB-4", "Preference-Applied"),
			wbCanonicalWriteHeader: wbRequireHeaderAbsentBoth("WB-4", wbCanonicalWriteHeader),
		},
	}
}

func wb4KeyedWirePreferEnvelope(isNoContent bool, want expectedWriteRecipients) identifierCompatibilityRule {
	hdrs := map[string]identifierCompatHeaderCheck{
		"Vary":                 wbRequireVaryDoublePrefer("WB-4"),
		"Preference-Applied":   wbRequireHeaderAdded("WB-4", "Preference-Applied", []string{wbRecipientPreference}),
		wbCanonicalWriteHeader: wbRequireHeaderAbsentBoth("WB-4", wbCanonicalWriteHeader),
	}
	var statusChange *struct{ LeftStatus, RightStatus int }
	if isNoContent {
		statusChange = &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusNoContent, RightStatus: http.StatusOK}
		hdrs["Content-Type"] = wbRequireHeaderAdded("WB-4", "Content-Type", []string{"application/json"})
		hdrs["Content-Length"] = wbRequire204To200ContentLength("WB-4")
	}
	return identifierCompatibilityRule{
		ID:                     "WB-4",
		Version:                wToBCompatibilityListV1Version,
		AllowCanonicalEnvelope: true,
		AllowStatusChange:      statusChange,
		WireCheck: func(left, right identifierObservedAnswer, res *identifierComparisonResult) error {
			wantLeft := http.StatusOK
			if isNoContent {
				wantLeft = http.StatusNoContent
			}
			if left.Status != wantLeft || right.Status != http.StatusOK {
				return fmt.Errorf("WB-4 wire prefer requires W %d -> B 200, got left=%d right=%d", wantLeft, left.Status, right.Status)
			}
			if !bytes.HasSuffix(right.Body, []byte{'\n'}) {
				return fmt.Errorf("WB-4 wire prefer envelope requires trailing LF on B")
			}
			if isNoContent && len(left.Body) != 0 {
				return fmt.Errorf("WB-4 wire prefer 204 requires empty W body")
			}
			if !isNoContent && !bytes.HasSuffix(left.Body, []byte{'\n'}) {
				return fmt.Errorf("WB-4 wire prefer array requires trailing LF on W")
			}
			return nil
		},
		HeaderChecks: hdrs,
		UnwrapBody:   wbUnwrapCanonicalEnvelope("WB-4", isNoContent, want),
	}
}

func wb4StoredResponseTableRule(loc r4Location, jsonPath string, isNoContent bool, want expectedWriteRecipients) r4TableCompatibilityRule {
	return r4TableCompatibilityRule{
		Location: loc,
		JSONPath: jsonPath,
		Rule: identifierCompatibilityRule{
			ID:         "WB-4",
			Version:    wToBCompatibilityListV1Version,
			UnwrapBody: wbUnwrapCanonicalEnvelope("WB-4", isNoContent, want),
		},
	}
}

func wb4StoredStatusTableRule(loc r4Location) r4TableCompatibilityRule {
	return r4TableCompatibilityRule{
		Location: loc,
		JSONPath: "$",
		Rule: identifierCompatibilityRule{
			ID:      "WB-4",
			Version: wToBCompatibilityListV1Version,
			UnwrapBody: func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
				lNum, lOK := left.(json.Number)
				rNum, rOK := right.(json.Number)
				if !lOK || !rOK || lNum.String() != "204" || rNum.String() != "200" {
					return nil, nil, false, fmt.Errorf("WB-4 stored status requires 204 -> 200, got left=%v right=%v", left, right)
				}
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: loc.canonicalPath(), Kind: "compat", Source: "WB-4"})
				return left, left, true, nil
			},
		},
	}
}

func wb4StoredHeadersTableRule(loc r4Location, isNoContent, firstRequestPreferred bool) r4TableCompatibilityRule {
	return r4TableCompatibilityRule{
		Location: loc,
		JSONPath: "$",
		Rule: identifierCompatibilityRule{
			ID:      "WB-4",
			Version: wToBCompatibilityListV1Version,
			UnwrapBody: func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
				lObj, lOK := left.(map[string]any)
				rObj, rOK := right.(map[string]any)
				if !lOK || !rOK {
					return nil, nil, false, fmt.Errorf("WB-4 stored headers require JSON objects, got left=%T right=%T", left, right)
				}
				canonVal := "OK"
				if isNoContent {
					canonVal = "No Content"
				}
				expectStringSlice := func(m map[string]any, key string, want []string) error {
					raw, ok := m[key]
					if !ok {
						return fmt.Errorf("missing %q on B stored headers", key)
					}
					arr, ok := raw.([]any)
					if !ok || len(arr) != len(want) {
						return fmt.Errorf("header %q=%v, want %v", key, raw, want)
					}
					for i := range want {
						if s, ok := arr[i].(string); !ok || s != want[i] {
							return fmt.Errorf("header %q[%d]=%v, want %q", key, i, arr[i], want[i])
						}
					}
					return nil
				}
				if _, has := lObj[wbCanonicalWriteHeader]; has {
					return nil, nil, false, fmt.Errorf("WB-4 stored headers must omit %s on W", wbCanonicalWriteHeader)
				}
				if err := expectStringSlice(rObj, wbCanonicalWriteHeader, []string{canonVal}); err != nil {
					return nil, nil, false, err
				}
				if err := expectStringSlice(rObj, "Vary", []string{"Prefer"}); err != nil {
					return nil, nil, false, err
				}
				if isNoContent {
					if _, has := lObj["Content-Type"]; has {
						return nil, nil, false, fmt.Errorf("WB-4 204 stored headers must omit Content-Type on W")
					}
					if err := expectStringSlice(rObj, "Content-Type", []string{"application/json"}); err != nil {
						return nil, nil, false, err
					}
				}
				if firstRequestPreferred {
					if _, has := lObj["Preference-Applied"]; has {
						return nil, nil, false, fmt.Errorf("WB-4 stored headers must omit Preference-Applied on W")
					}
					if err := expectStringSlice(rObj, "Preference-Applied", []string{wbRecipientPreference}); err != nil {
						return nil, nil, false, err
					}
				} else if _, has := rObj["Preference-Applied"]; has {
					return nil, nil, false, fmt.Errorf("WB-4 stored headers must omit Preference-Applied when first request did not prefer")
				}
				normL := wbCloneMapWithout(lObj, "Vary")
				normR := wbCloneMapWithout(rObj, wbCanonicalWriteHeader)
				normR = wbCloneMapWithout(normR, "Vary")
				if isNoContent {
					normR = wbCloneMapWithout(normR, "Content-Type")
				}
				if firstRequestPreferred {
					normR = wbCloneMapWithout(normR, "Preference-Applied")
				}
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: loc.canonicalPath(), Kind: "compat", Source: "WB-4"})
				return normL, normR, false, nil
			},
		},
	}
}

func wb5KeptObjectKeyReplay(want expectedWriteRecipients) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:        "WB-5",
		Version:   wToBCompatibilityListV1Version,
		WireCheck: wbCheckFinalWriteRecipientsWire("WB-5"),
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Idempotency-Replayed": wbRequireHeaderExactBoth("WB-5", "Idempotency-Replayed", []string{"?1"}),
		},
		UnwrapBody: wbUnwrapObjectWriteRecipients("WB-5", want, false),
	}
}

func wb6aRecoveryKeyReplayKnown(want expectedWriteRecipients) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:        "WB-6a",
		Version:   wToBCompatibilityListV1Version,
		WireCheck: wbCheckFinalWriteRecipientsWire("WB-6a"),
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Idempotency-Replayed": wbRequireHeaderExactBoth("WB-6a", "Idempotency-Replayed", []string{"?1"}),
		},
		UnwrapBody: func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if !want.Known || len(want.EventIDs) == 0 {
				return nil, nil, false, fmt.Errorf("WB-6a requires known=true with non-empty event_ids")
			}
			return wbUnwrapObjectWriteRecipients("WB-6a", want, false)(left, right, cfg, res)
		},
	}
}

func wb6bStatusChangeRecoveryUnknown(resumed bool) identifierCompatibilityRule {
	replayCheck := wbRequireHeaderExactBoth("WB-6b", "Idempotency-Replayed", []string{"?1"})
	if resumed {
		replayCheck = wbRequireHeaderAbsentBoth("WB-6b", "Idempotency-Replayed")
	}
	unknown := expectedWriteRecipients{Known: false, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	return identifierCompatibilityRule{
		ID:        "WB-6b",
		Version:   wToBCompatibilityListV1Version,
		WireCheck: wbCheckFinalWriteRecipientsWire("WB-6b"),
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Idempotency-Replayed": replayCheck,
		},
		UnwrapBody: wbUnwrapObjectWriteRecipients("WB-6b", unknown, true),
	}
}

func wb6cLegacyPostKeyReplayDerived(want expectedWriteRecipients) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:        "WB-6c",
		Version:   wToBCompatibilityListV1Version,
		WireCheck: wbCheckFinalWriteRecipientsWire("WB-6c"),
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Idempotency-Replayed": wbRequireHeaderExactBoth("WB-6c", "Idempotency-Replayed", []string{"?1"}),
		},
		UnwrapBody: func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if !want.Known || len(want.EventIDs) == 0 {
				return nil, nil, false, fmt.Errorf("WB-6c requires known=true with non-empty event_ids")
			}
			return wbUnwrapObjectWriteRecipients("WB-6c", want, false)(left, right, cfg, res)
		},
	}
}

func wb6dLegacyStatusChangeKeyUnknown() identifierCompatibilityRule {
	unknown := expectedWriteRecipients{Known: false, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	return identifierCompatibilityRule{
		ID:        "WB-6d",
		Version:   wToBCompatibilityListV1Version,
		WireCheck: wbCheckFinalWriteRecipientsWire("WB-6d"),
		HeaderChecks: map[string]identifierCompatHeaderCheck{
			"Idempotency-Replayed": wbRequireHeaderExactBoth("WB-6d", "Idempotency-Replayed", []string{"?1"}),
		},
		UnwrapBody: wbUnwrapObjectWriteRecipients("WB-6d", unknown, true),
	}
}

func wbCloneJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(x))
		for k, val := range x {
			cp[k] = wbCloneJSONValue(val)
		}
		return cp
	case []any:
		cp := make([]any, len(x))
		for i, val := range x {
			cp[i] = wbCloneJSONValue(val)
		}
		return cp
	default:
		return v
	}
}

func wbLookupJSONPath(root any, path string) (map[string]any, error) {
	cur := root
	if path != "$" {
		rest, ok := strings.CutPrefix(path, "$")
		if !ok {
			return nil, fmt.Errorf("path %q must start with '$'", path)
		}
		for len(rest) > 0 {
			if rest[0] == '.' {
				rest = rest[1:]
				end := strings.IndexAny(rest, ".[")
				if end < 0 {
					end = len(rest)
				}
				key := rest[:end]
				rest = rest[end:]
				obj, ok := cur.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("path %q segment %q expected object, got %T", path, key, cur)
				}
				next, exists := obj[key]
				if !exists {
					return nil, fmt.Errorf("path %q missing key %q", path, key)
				}
				cur = next
			} else if rest[0] == '[' {
				closeIdx := strings.IndexByte(rest, ']')
				if closeIdx < 0 {
					return nil, fmt.Errorf("path %q has unterminated '['", path)
				}
				idx, err := strconv.Atoi(rest[1:closeIdx])
				if err != nil {
					return nil, fmt.Errorf("path %q invalid index %q", path, rest[1:closeIdx])
				}
				rest = rest[closeIdx+1:]
				arr, ok := cur.([]any)
				if !ok || idx < 0 || idx >= len(arr) {
					return nil, fmt.Errorf("path %q index %d out of range", path, idx)
				}
				cur = arr[idx]
			} else {
				return nil, fmt.Errorf("invalid path %q near %q", path, rest)
			}
		}
	}
	obj, ok := cur.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("path %q expected object, got %T", path, cur)
	}
	return obj, nil
}

func wb7StepProfileRule(wantProfile *string, stepPaths ...string) identifierCompatibilityRule {
	paths := slices.Clone(stepPaths)
	if len(paths) == 0 {
		paths = []string{"$"}
	}
	return identifierCompatibilityRule{
		ID:      "WB-7",
		Version: wToBCompatibilityListV1Version,
		UnwrapBody: func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			newRight := wbCloneJSONValue(right)
			for _, p := range paths {
				lObj, err := wbLookupJSONPath(left, p)
				if err != nil {
					return nil, nil, false, fmt.Errorf("WB-7 left %w", err)
				}
				rObj, err := wbLookupJSONPath(newRight, p)
				if err != nil {
					return nil, nil, false, fmt.Errorf("WB-7 right %w", err)
				}
				if _, hasW := lObj["profile"]; hasW {
					return nil, nil, false, fmt.Errorf("WB-7 requires W step at %s to omit profile", p)
				}
				rProf, hasB := rObj["profile"]
				if !hasB {
					return nil, nil, false, fmt.Errorf("WB-7 requires B step at %s to include profile", p)
				}
				if wantProfile == nil {
					if rProf != nil {
						return nil, nil, false, fmt.Errorf("WB-7 omitted profile at %s must be null on B, got %#v", p, rProf)
					}
				} else {
					if s, ok := rProf.(string); !ok || s != *wantProfile {
						return nil, nil, false, fmt.Errorf("WB-7 valid profile at %s must equal %q on B, got %#v", p, *wantProfile, rProf)
					}
				}
				delete(rObj, "profile")
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: p + ".profile", Kind: "compat", Source: "WB-7"})
			}
			return left, newRight, false, nil
		},
	}
}

func wb7StepProfileOmitted(stepPaths ...string) identifierCompatibilityRule {
	return wb7StepProfileRule(nil, stepPaths...)
}

func wb7StepProfileValid(profile string, stepPaths ...string) identifierCompatibilityRule {
	return wb7StepProfileRule(&profile, stepPaths...)
}

func wb7StepProfileInvalid(badProfile string) identifierCompatibilityRule {
	wantErr := fmt.Sprintf("step input: profile %q is not an agent's text: printable ASCII with no space, from 1 to 128 characters", badProfile)
	return identifierCompatibilityRule{
		ID:                "WB-7",
		Version:           wToBCompatibilityListV1Version,
		AllowStatusChange: &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusOK, RightStatus: http.StatusBadRequest},
		WireCheck: func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
			if left.Status != http.StatusOK || right.Status != http.StatusBadRequest {
				return fmt.Errorf("WB-7 invalid profile requires W 200 -> B 400, got left=%d right=%d", left.Status, right.Status)
			}
			return nil
		},
		UnwrapBody: func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			lObj, lOK := left.(map[string]any)
			rObj, rOK := right.(map[string]any)
			if !lOK || !rOK {
				return nil, nil, false, fmt.Errorf("WB-7 invalid profile requires JSON objects")
			}
			if _, hasCode := lObj["code"]; hasCode {
				return nil, nil, false, fmt.Errorf("WB-7 invalid profile requires W to succeed (step object, not refusal)")
			}
			if len(rObj) != 2 || rObj["code"] != contracts.StepInputCode || rObj["error"] != wantErr {
				return nil, nil, false, fmt.Errorf("WB-7 invalid profile B refusal mismatch: got code=%v error=%v", rObj["code"], rObj["error"])
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-7"})
			return nil, nil, true, nil
		},
	}
}

func wb8CheckW403(left any, callerSession string) error {
	lObj, ok := left.(map[string]any)
	if !ok {
		return fmt.Errorf("WB-8 requires W 403 JSON object, got %T", left)
	}
	wantW := fmt.Sprintf("session %s is not in this direct conversation: its root targets another session and it has not replied in it", callerSession)
	if lObj["code"] != "THREAD_FORBIDDEN" || lObj["error"] != wantW {
		return fmt.Errorf("WB-8 W 403 body mismatch: got code=%v error=%v", lObj["code"], lObj["error"])
	}
	return nil
}

func wb8DirectMessageNoReplacement(callerSession string) identifierCompatibilityRule {
	wantB := fmt.Sprintf("session %s is not in this direct conversation and did not replace its original recipient", callerSession)
	return identifierCompatibilityRule{
		ID:      "WB-8",
		Version: wToBCompatibilityListV1Version,
		WireCheck: func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
			if left.Status != http.StatusForbidden || right.Status != http.StatusForbidden {
				return fmt.Errorf("WB-8 no-replacement requires 403 -> 403, got left=%d right=%d", left.Status, right.Status)
			}
			return nil
		},
		UnwrapBody: func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if err := wb8CheckW403(left, callerSession); err != nil {
				return nil, nil, false, err
			}
			rObj, ok := right.(map[string]any)
			if !ok || rObj["code"] != "THREAD_FORBIDDEN" || rObj["error"] != wantB {
				return nil, nil, false, fmt.Errorf("WB-8 no-replacement B 403 body mismatch")
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.error", Kind: "compat", Source: "WB-8"})
			return wbCloneMapWithout(left.(map[string]any), "error"), wbCloneMapWithout(rObj, "error"), false, nil
		},
	}
}

func wb8DirectMessageConfirmedReplacement(callerSession, originalSession string) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:                "WB-8",
		Version:           wToBCompatibilityListV1Version,
		AllowStatusChange: &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusForbidden, RightStatus: http.StatusOK},
		WireCheck: func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
			if left.Status != http.StatusForbidden || right.Status != http.StatusOK {
				return fmt.Errorf("WB-8 confirmed replacement requires W 403 -> B 200, got left=%d right=%d", left.Status, right.Status)
			}
			return nil
		},
		UnwrapBody: func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if err := wb8CheckW403(left, callerSession); err != nil {
				return nil, nil, false, err
			}
			rObj, ok := right.(map[string]any)
			if !ok {
				return nil, nil, false, fmt.Errorf("WB-8 confirmed replacement requires JSON object on B")
			}
			if len(rObj) != 3 {
				return nil, nil, false, fmt.Errorf("WB-8 confirmed replacement requires exact keys message, replies, replaced_session; got %d keys", len(rObj))
			}
			if _, ok := rObj["message"].(map[string]any); !ok {
				return nil, nil, false, fmt.Errorf("WB-8 confirmed replacement requires message object on B")
			}
			if _, ok := rObj["replies"].([]any); !ok {
				return nil, nil, false, fmt.Errorf("WB-8 confirmed replacement requires replies array on B")
			}
			if rs, ok := rObj["replaced_session"].(string); !ok || rs != originalSession {
				return nil, nil, false, fmt.Errorf("WB-8 confirmed replacement replaced_session=%v, want %q", rObj["replaced_session"], originalSession)
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-8"})
			return nil, nil, true, nil
		},
	}
}

func wb8DirectMessage503Rule(callerSession, wantErr string) identifierCompatibilityRule {
	return identifierCompatibilityRule{
		ID:                "WB-8",
		Version:           wToBCompatibilityListV1Version,
		AllowStatusChange: &struct{ LeftStatus, RightStatus int }{LeftStatus: http.StatusForbidden, RightStatus: http.StatusServiceUnavailable},
		WireCheck: func(left, right identifierObservedAnswer, _ *identifierComparisonResult) error {
			if left.Status != http.StatusForbidden || right.Status != http.StatusServiceUnavailable {
				return fmt.Errorf("WB-8 503 requires W 403 -> B 503, got left=%d right=%d", left.Status, right.Status)
			}
			return nil
		},
		UnwrapBody: func(left, right any, _ identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
			if err := wb8CheckW403(left, callerSession); err != nil {
				return nil, nil, false, err
			}
			rObj, ok := right.(map[string]any)
			if !ok || len(rObj) != 2 || rObj["code"] != "ENVOY_UNAVAILABLE" || rObj["error"] != wantErr {
				return nil, nil, false, fmt.Errorf("WB-8 B 503 body mismatch: got code=%v error=%v", rObj["code"], rObj["error"])
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$", Kind: "compat", Source: "WB-8"})
			return nil, nil, true, nil
		},
	}
}

func wb8DirectMessagePendingRead(callerSession, originalSession string) identifierCompatibilityRule {
	wantErr := fmt.Sprintf("the Envoy listener cannot yet read which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery", originalSession)
	return wb8DirectMessage503Rule(callerSession, wantErr)
}

func wb8DirectMessageListener503(callerSession, originalSession string) identifierCompatibilityRule {
	wantErr := fmt.Sprintf("the Envoy listener did not say which sessions replaced %s, so Dispatch cannot tell whether this session may answer this delivery: envoy listener unavailable: GET /v1/sessions/%s/successors returned 503: envoy: the message bus did not answer", originalSession, originalSession)
	return wb8DirectMessage503Rule(callerSession, wantErr)
}

// identifierDifferenceInventoryEnv names a directory where every W-to-B comparison records each
// unexplained difference, and every case records whether it was compared: the collect run, whose
// records are the evidence for amending the W-to-B compatibility list. In that run the refusal-build
// comparisons of W with B and with H record their differences in place of failing on them; every
// other comparison result, assertion and B-to-H comparison is unchanged.
const identifierDifferenceInventoryEnv = "IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY"

const (
	idRefInventoryDifferencesFile = "differences.jsonl"
	idRefInventoryCasesFile       = "cases.jsonl"
	idRefInventorySummaryFile     = "summary.json"

	idRefInventoryClassAbsent    = "absent"
	idRefInventoryClassLiteral   = "literal"
	idRefInventoryClassStructure = "structure"
	idRefInventoryClassText      = "text"
	idRefInventoryClassGenerated = "generated"
	idRefInventoryClassFixture   = "fixture-bound"

	idRefInventoryNoWToBReason = "no-w-to-b-comparison-in-case"
)

// identifierDifferenceFact is the structured form of one entry of
// identifierComparisonResult.Differences, kept beside the message so the inventory records what
// differs without printing the message, whose values may be protected.
type identifierDifferenceFact struct {
	index    int
	Kind     string
	Location string
	Detail   string
	Left     identifierFactSide
	Right    identifierFactSide
}

// identifierFactSide is one side of a difference. Observed is false where the check reads only
// the other side (a one-sided wire invariant) or reports no value.
type identifierFactSide struct {
	Observed  bool
	Present   bool
	Value     any
	Generated bool
}

func identifierFactOf(v any) identifierFactSide {
	return identifierFactSide{Observed: true, Present: true, Value: v}
}

func identifierFactPresence(present bool, v any) identifierFactSide {
	if !present {
		return identifierFactSide{Observed: true}
	}
	return identifierFactOf(v)
}

func identifierFactGenerated(v any) identifierFactSide {
	side := identifierFactOf(v)
	side.Generated = true
	return side
}

func (res *identifierComparisonResult) differ(msg string, fact identifierDifferenceFact) {
	fact.index = len(res.Differences)
	res.Differences = append(res.Differences, msg)
	res.facts = append(res.facts, fact)
}

// absorb appends a nested comparison's differences under msgPrefix, keeping their facts with
// locPrefix on each location.
func (res *identifierComparisonResult) absorb(inner identifierComparisonResult, msgPrefix, locPrefix string) {
	base := len(res.Differences)
	for _, d := range inner.Differences {
		res.Differences = append(res.Differences, msgPrefix+d)
	}
	for _, f := range inner.facts {
		f.index += base
		f.Location = locPrefix + f.Location
		res.facts = append(res.facts, f)
	}
}

// liftUnexamined keeps a nested comparison's unexamined areas in res, each area named under the
// nested comparison's place (at), since only a recorded comparison makes them differences
// (identifierUnexaminedDifferences), and a nested one equal apart from them is not absorbed.
func (res *identifierComparisonResult) liftUnexamined(inner identifierComparisonResult, at string) {
	for _, f := range inner.unexaminedAreas {
		f.Area = at + f.Area
		res.unexaminedAreas = append(res.unexaminedAreas, f)
	}
}

// identifierInventoryT is the part of *testing.T the inventory reads; the comparator self-test
// supplies a fake so a case can end before comparison without failing the test.
type identifierInventoryT interface {
	Name() string
	Failed() bool
	Skipped() bool
	Cleanup(func())
}

type identifierInventoryCase struct {
	inv             *identifierDifferenceInventory
	id              string
	t               identifierInventoryT
	phase           string
	reason          string
	detail          string
	labels          []string
	comparisons     int
	differences     int
	hasChild        bool
	finished        bool
	goroutines      []uint64
	uncomparedAreas []string
	unexaminedAreas []identifierEffectCaptureFailure
}

type identifierInventorySide struct {
	Role     string          `json:"role"`
	Observed bool            `json:"observed"`
	Present  bool            `json:"present"`
	Type     string          `json:"type,omitempty"`
	Class    string          `json:"class,omitempty"`
	Literal  json.RawMessage `json:"literal,omitempty"`
	Length   int             `json:"length,omitempty"`
	SHA256   string          `json:"sha256,omitempty"`
	Keys     []string        `json:"keys,omitempty"`
}

type identifierDifferenceRecord struct {
	Record        string                   `json:"record"`
	Mode          identifierComparisonMode `json:"mode"`
	CompatList    string                   `json:"compat_list,omitempty"`
	CaseID        string                   `json:"case_id"`
	Comparison    int                      `json:"comparison"`
	Comparator    string                   `json:"comparator"`
	Area          string                   `json:"area"`
	Kind          string                   `json:"kind"`
	Location      string                   `json:"location"`
	LocationGroup string                   `json:"location_group"`
	Detail        string                   `json:"detail"`
	Left          identifierInventorySide  `json:"left"`
	Right         identifierInventorySide  `json:"right"`
	MessageSHA256 string                   `json:"message_sha256"`
}

type identifierInventoryCaseRecord struct {
	Record          string                           `json:"record"`
	CaseID          string                           `json:"case_id"`
	Status          string                           `json:"status"`
	Reason          string                           `json:"reason,omitempty"`
	Detail          string                           `json:"detail,omitempty"`
	Comparisons     int                              `json:"w_to_b_comparisons"`
	Differences     int                              `json:"unexplained_differences"`
	UncomparedAreas []string                         `json:"uncompared_areas,omitempty"`
	UnexaminedAreas []identifierEffectCaptureFailure `json:"unexamined_areas,omitempty"`
	Failed          bool                             `json:"failed"`
	Skipped         bool                             `json:"skipped"`
	LastPhase       string                           `json:"last_phase,omitempty"`
	Labels          []string                         `json:"labels,omitempty"`
}

type identifierInventorySideShape struct {
	Role     string `json:"role"`
	Observed bool   `json:"observed"`
	Present  bool   `json:"present"`
	Type     string `json:"type,omitempty"`
	Class    string `json:"class,omitempty"`
}

type identifierInventoryGroup struct {
	Mode       identifierComparisonMode     `json:"mode"`
	Comparator string                       `json:"comparator"`
	Area       string                       `json:"area"`
	Kind       string                       `json:"kind"`
	Location   string                       `json:"location_group"`
	Detail     string                       `json:"detail"`
	Left       identifierInventorySideShape `json:"left"`
	Right      identifierInventorySideShape `json:"right"`
	Count      int                          `json:"count"`
	CaseCount  int                          `json:"case_count"`
	Cases      []string                     `json:"cases"`
	caseSet    map[string]bool
}

type identifierInventorySummary struct {
	Record                      string                      `json:"record"`
	CompatList                  string                      `json:"compat_list"`
	Run                         map[string]string           `json:"run,omitempty"`
	Comparisons                 int                         `json:"w_to_b_comparisons"`
	Differences                 int                         `json:"unexplained_differences"`
	CasesCompared               int                         `json:"cases_compared"`
	CasesNotCompared            int                         `json:"cases_not_compared"`
	NotComparedByReason         map[string]int              `json:"not_compared_by_reason"`
	CasesWithUncomparedAreas    int                         `json:"cases_with_uncompared_areas"`
	CasesByUncomparedArea       map[string]int              `json:"cases_by_uncompared_area"`
	ComparisonsByUncomparedArea map[string]int              `json:"comparisons_by_uncompared_area"`
	UnattributedCases           int                         `json:"unattributed_cases"`
	Groups                      []*identifierInventoryGroup `json:"difference_groups"`
	Files                       map[string]string           `json:"files_sha256"`
	WriteErrors                 int                         `json:"write_errors"`
}

// identifierDifferenceInventory writes differences.jsonl and cases.jsonl as comparisons and cases
// end, so a run that stops early keeps every record written before the stop, and summary.json at
// the end. No record holds a compared value except an exact literal (identifierInventorySide).
type identifierDifferenceInventory struct {
	dir                         string
	mu                          sync.Mutex
	diffs                       *os.File
	cases                       *os.File
	closed                      bool
	writeErr                    error
	writeErrs                   int
	byID                        map[string]*identifierInventoryCase
	prefixes                    map[string]bool
	protected                   map[string]bool
	comparisons                 int
	differences                 int
	compared                    int
	notCompared                 map[string]int
	groups                      map[string]*identifierInventoryGroup
	casesWithUncomparedAreas    int
	casesByUncomparedArea       map[string]int
	comparisonsByUncomparedArea map[string]int
	unattributed                map[uint64]*identifierInventoryCase
}

// idRefInventoryState binds goroutines to cases: the comparator takes no *testing.T and families
// outside the core call it directly, so the case a comparison belongs to is the case whose test
// last touched a core helper on that goroutine (each test runs on a goroutine of its own).
var idRefInventoryState struct {
	once     sync.Once
	global   *identifierDifferenceInventory
	err      error
	active   atomic.Int32
	bindings sync.Map
}

var (
	idRefInventoryUpperCodeRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	idRefInventoryLowerWordRe  = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)
	idRefInventoryEventNameRe  = regexp.MustCompile(`^[a-z][a-z_]*(\.[a-z][a-z_]*){1,4}$`)
	idRefInventoryDigitsRe     = regexp.MustCompile(`^[0-9]{1,12}$`)
	idRefInventoryHeaderListRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*(, ?[A-Za-z][A-Za-z0-9-]*)*$`)
	idRefInventoryMediaTypeRe  = regexp.MustCompile(`^[a-z]+/[a-z0-9.+-]+(; ?charset=[A-Za-z0-9-]+)?$`)
	idRefInventoryUUIDRe       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	idRefInventoryHexRe        = regexp.MustCompile(`^[0-9a-f]{16,}$`)
	idRefInventoryETagRe       = regexp.MustCompile(`^(W/)?"[^"]*"$`)
	idRefInventorySegmentRe    = regexp.MustCompile(`^[A-Za-z0-9_$:/*@+|-]{1,128}$`)
	idRefInventoryKeyRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)
)

func newIdentifierDifferenceInventory(dir string) (*identifierDifferenceInventory, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%s=%q must be an absolute directory", identifierDifferenceInventoryEnv, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create difference inventory directory: %w", err)
	}
	if _, err := os.Stat(filepath.Join(dir, idRefInventorySummaryFile)); err == nil {
		return nil, fmt.Errorf("difference inventory directory %s already holds %s; records of two runs must not mix", dir, idRefInventorySummaryFile)
	}
	open := func(name string) (*os.File, error) {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return nil, fmt.Errorf("difference inventory %s: %w", name, err)
		}
		return f, nil
	}
	diffs, err := open(idRefInventoryDifferencesFile)
	if err != nil {
		return nil, err
	}
	cases, err := open(idRefInventoryCasesFile)
	if err != nil {
		_ = diffs.Close()
		return nil, err
	}
	idRefInventoryState.active.Add(1)
	return &identifierDifferenceInventory{
		dir:                         dir,
		diffs:                       diffs,
		cases:                       cases,
		byID:                        map[string]*identifierInventoryCase{},
		prefixes:                    map[string]bool{},
		protected:                   map[string]bool{},
		notCompared:                 map[string]int{},
		casesByUncomparedArea:       map[string]int{},
		comparisonsByUncomparedArea: map[string]int{},
		groups:                      map[string]*identifierInventoryGroup{},
		unattributed:                map[uint64]*identifierInventoryCase{},
	}, nil
}

func identifierInventoryGlobal() (*identifierDifferenceInventory, error) {
	idRefInventoryState.once.Do(func() {
		dir := strings.TrimSpace(os.Getenv(identifierDifferenceInventoryEnv))
		if dir == "" {
			return
		}
		idRefInventoryState.global, idRefInventoryState.err = newIdentifierDifferenceInventory(dir)
	})
	return idRefInventoryState.global, idRefInventoryState.err
}

func identifierInventoryGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	fields := bytes.Fields(bytes.TrimPrefix(buf[:n], []byte("goroutine ")))
	if len(fields) == 0 {
		return 0
	}
	id, _ := strconv.ParseUint(string(fields[0]), 10, 64)
	return id
}

func identifierInventoryCurrentCase() *identifierInventoryCase {
	_, _ = identifierInventoryGlobal()
	if idRefInventoryState.active.Load() == 0 {
		return nil
	}
	if v, ok := idRefInventoryState.bindings.Load(identifierInventoryGoroutineID()); ok {
		return v.(*identifierInventoryCase)
	}
	return nil
}

// identifierInventoryStart opens the private answer store named by
// IDENTIFIER_REFUSALS_PRIVATE_ANSWERS and the inventory named by
// IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY for the live test, and writes the inventory's summary
// after every subtest and cleanup has ended.
func identifierInventoryStart(t *testing.T, run map[string]string) {
	t.Helper()
	answers, err := identifierPrivateAnswersGlobal()
	if err != nil {
		t.Fatalf("private answers: %v", err)
	}
	if answers != nil {
		answers.bind(t)
	}
	inv, err := identifierInventoryGlobal()
	if err != nil {
		t.Fatalf("difference inventory: %v", err)
	}
	if inv == nil {
		return
	}
	t.Cleanup(func() {
		sum, err := inv.writeSummary(run)
		if err != nil {
			t.Errorf("difference inventory: %v", err)
			return
		}
		t.Logf("difference inventory %s: %d W-to-B comparisons, %d unexplained differences in %d groups; %d cases compared, %d not compared %v; summary sha256=%s",
			inv.dir, sum.Comparisons, sum.Differences, len(sum.Groups), sum.CasesCompared, sum.CasesNotCompared, sum.NotComparedByReason, sum.Files[idRefInventorySummaryFile])
		t.Logf("difference inventory: %d cases have uncompared areas; cases by area=%v; comparisons by area=%v (not no-difference evidence)",
			sum.CasesWithUncomparedAreas, sum.CasesByUncomparedArea, sum.ComparisonsByUncomparedArea)
	})
	inv.bind(t, "harness")
}

// identifierInventoryPhase binds t's case to this goroutine and names the step it is in, so a
// case that ends before any W-to-B comparison names its start, migration, sign-in or harness step,
// and marks both for the mem line (identifierMarkCase).
func identifierInventoryPhase(t identifierInventoryT, phase string) {
	identifierPrivateAnswersBind(t)
	identifierMarkCase(t.Name(), phase)
	if inv, _ := identifierInventoryGlobal(); inv != nil {
		inv.bind(t, phase)
	}
}

// identifierCaseMark is the case a run is in and the step it is at, as the mem line names them
// (identifierMemLine): the case and step identifierInventoryPhase last named on any goroutine, and
// compare while a comparison runs (identifierMarkCompare). The inventory binds each goroutine to its
// case, which only that goroutine can read, and a tick is written from a goroutine no case runs on,
// so the mark is one value for the process.
type identifierCaseMark struct{ caseID, phase string }

var idRefCaseMark atomic.Pointer[identifierCaseMark]

// identifierMarkCase marks name's test as the case and phase as its step, or keeps the marked step
// where phase is empty. A name above the marked case keeps that case, as the inventory keeps it for
// a helper handed the parent test while a case runs.
func identifierMarkCase(name, phase string) {
	for {
		cur := idRefCaseMark.Load()
		next := &identifierCaseMark{caseID: name, phase: phase}
		if cur != nil && (cur.caseID == name || strings.HasPrefix(cur.caseID, name+"/")) {
			next.caseID = cur.caseID
			if phase == "" {
				next.phase = cur.phase
			}
		}
		if idRefCaseMark.CompareAndSwap(cur, next) {
			return
		}
	}
}

// identifierMarkCompare marks compare as the marked case's step until the func it returns puts the
// earlier mark back, which that func does only where no other mark came between.
func identifierMarkCompare() func() {
	for {
		cur := idRefCaseMark.Load()
		next := &identifierCaseMark{phase: "compare"}
		if cur != nil {
			next.caseID = cur.caseID
		}
		if idRefCaseMark.CompareAndSwap(cur, next) {
			return func() { idRefCaseMark.CompareAndSwap(next, cur) }
		}
	}
}

// identifierMemCase marks t's case (identifierMarkCase) and, once t and every cleanup t registers
// later have ended, writes its case-end mem line and marks its parent test, so a tick between two
// cases names neither.
func identifierMemCase(t identifierInventoryT) {
	name := t.Name()
	identifierMarkCase(name, "")
	t.Cleanup(func() {
		phase := ""
		if cur := idRefCaseMark.Load(); cur != nil && (cur.caseID == name || strings.HasPrefix(cur.caseID, name+"/")) {
			phase = cur.phase
			idRefCaseMark.CompareAndSwap(cur, &identifierCaseMark{caseID: name[:max(strings.LastIndexByte(name, '/'), 0)]})
		}
		identifierWriteMem("case-end", name, phase)
	})
}

// identifierMemTicker writes a tick mem line every 30 s until t and every cleanup t registers later
// have ended, so a case that never ends still names itself and the memory it holds: the remote test
// launcher summarizes its own samples only after the test command exits, and an OOM kill discards
// them.
func identifierMemTicker(t identifierInventoryT) {
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				var mark identifierCaseMark
				if cur := idRefCaseMark.Load(); cur != nil {
					mark = *cur
				}
				identifierWriteMem("tick", mark.caseID, mark.phase)
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

// identifierWriteMem writes one mem line to the process's standard output rather than a test's log:
// a tick is written from a goroutine that belongs to no case.
func identifierWriteMem(at, caseID, phase string) {
	_, _ = os.Stdout.WriteString(identifierMemLine(at, caseID, phase, identifierMemLive) + "\n")
}

// identifierMemSources is what each value of a mem line is read from; a value whose read fails is
// written as unread.
type identifierMemSources struct {
	goMetric   func(name string) (uint64, error)
	goroutines func() int
	rss        func() (uint64, error)
	children   func() (count int, rss uint64, err error)
	sandbox    func() (uint64, error)
	pgdata     func() (uint64, error)
}

// identifierMemLive reads the test process's runtime, its own VmRSS and its descendants', which are
// the Dispatch, listener and API-host processes it starts, its cgroup's memory as the remote test
// launcher's sampler reads it (the deployment repository's legion/remote-test/legion-remote-test.sh),
// which under gVisor is the whole sandbox's, PostgreSQL's and NATS's included, and the size of
// PostgreSQL's memory-backed data directory, which that launcher mounts read-only at /pgdata.
// PostgreSQL runs in another container, outside this process's /proc.
var identifierMemLive = identifierMemSources{
	goMetric:   identifierGoMetric,
	goroutines: runtime.NumGoroutine,
	rss:        func() (uint64, error) { return identifierProcRSS("/proc/self/status") },
	children:   func() (int, uint64, error) { return identifierProcChildren("/proc", os.Getpid()) },
	sandbox:    func() (uint64, error) { return identifierCgroupMemory("/sys/fs/cgroup") },
	pgdata:     func() (uint64, error) { return identifierTreeBytes("/pgdata") },
}

// identifierMemLine is one mem line: mem: at=<case-end|tick> case=<case> phase=<phase>
// go_heap=<B> go_goal=<B> go_total=<B> go_limit=<B> goroutines=<n> rss=<B> children=<n>
// children_rss=<B> sandbox=<B> pgdata=<B>, each value as src reads it, and unread where its read
// fails. go_limit is the soft memory limit in effect, unset where the runtime has none, which it
// reports as math.MaxInt64.
func identifierMemLine(at, caseID, phase string, src identifierMemSources) string {
	var b strings.Builder
	fmt.Fprintf(&b, "mem: at=%s case=%s phase=%s", at, caseID, phase)
	value := func(name string, v uint64, err error) {
		if err != nil {
			fmt.Fprintf(&b, " %s=unread", name)
			return
		}
		fmt.Fprintf(&b, " %s=%d", name, v)
	}
	for _, m := range [][2]string{
		{"go_heap", "/memory/classes/heap/objects:bytes"},
		{"go_goal", "/gc/heap/goal:bytes"},
		{"go_total", "/memory/classes/total:bytes"},
	} {
		v, err := src.goMetric(m[1])
		value(m[0], v, err)
	}
	switch limit, err := src.goMetric("/gc/gomemlimit:bytes"); {
	case err != nil:
		b.WriteString(" go_limit=unread")
	case limit == math.MaxInt64:
		b.WriteString(" go_limit=unset")
	default:
		fmt.Fprintf(&b, " go_limit=%d", limit)
	}
	fmt.Fprintf(&b, " goroutines=%d", src.goroutines())
	rss, err := src.rss()
	value("rss", rss, err)
	count, childRSS, err := src.children()
	value("children", uint64(count), err)
	value("children_rss", childRSS, err)
	sandbox, err := src.sandbox()
	value("sandbox", sandbox, err)
	pgdata, err := src.pgdata()
	value("pgdata", pgdata, err)
	return b.String()
}

// identifierGoMetric is the runtime/metrics count of name.
func identifierGoMetric(name string) (uint64, error) {
	sample := []metrics.Sample{{Name: name}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0, fmt.Errorf("this runtime keeps no count %s", name)
	}
	return sample[0].Value.Uint64(), nil
}

// identifierProcRSS is the VmRSS a /proc/<pid>/status file names, in bytes.
func identifierProcRSS(path string) (uint64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kb, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("%s: VmRSS %q: %w", path, rest, err)
			}
			return kb * 1024, nil
		}
	}
	return 0, fmt.Errorf("%s names no VmRSS", path)
}

// identifierProcChildren is how many processes of proc, a /proc, descend from root by the parent
// each one's stat names, and the sum of their VmRSS. A process whose status names no VmRSS, one that
// ended while the walk read it or a zombie, is not counted.
func identifierProcChildren(proc string, root int) (int, uint64, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return 0, 0, err
	}
	children := map[int][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(proc, entry.Name(), "stat"))
		if err != nil {
			continue
		}
		// The parent follows the command name, which is in parentheses and may hold either.
		end := bytes.LastIndexByte(stat, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(stat[end+1:]))
		if len(fields) < 2 {
			continue
		}
		if parent, err := strconv.Atoi(fields[1]); err == nil {
			children[parent] = append(children[parent], pid)
		}
	}
	count, total := 0, uint64(0)
	for queue := slices.Clone(children[root]); len(queue) > 0; queue = queue[1:] {
		pid := queue[0]
		queue = append(queue, children[pid]...)
		rss, err := identifierProcRSS(filepath.Join(proc, strconv.Itoa(pid), "status"))
		if err != nil {
			continue
		}
		count++
		total += rss
	}
	return count, total, nil
}

// identifierCgroupMemory is the memory of the cgroup under root, a /sys/fs/cgroup, as the remote
// test launcher's sampler reads it: on cgroup v2 memory.current less memory.stat's inactive_file,
// the working set as Kubernetes counts it, and on cgroup v1 memory/memory.usage_in_bytes.
func identifierCgroupMemory(root string) (uint64, error) {
	current, err := identifierFileUint(filepath.Join(root, "memory.current"))
	if err != nil {
		return identifierFileUint(filepath.Join(root, "memory", "memory.usage_in_bytes"))
	}
	statPath := filepath.Join(root, "memory.stat")
	stat, err := os.ReadFile(statPath)
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(stat), "\n") {
		if rest, ok := strings.CutPrefix(line, "inactive_file "); ok {
			inactive, err := strconv.ParseUint(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("%s: inactive_file %q: %w", statPath, rest, err)
			}
			return current - min(inactive, current), nil
		}
	}
	return 0, fmt.Errorf("%s names no inactive_file", statPath)
}

func identifierFileUint(path string) (uint64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
}

// The files that name the memory limit of the test process's cgroup: cgroup v2's, and cgroup v1's,
// which is read only where v2's is absent.
const (
	identifierCgroupV2MemoryMax   = "/sys/fs/cgroup/memory.max"
	identifierCgroupV1MemoryLimit = "/sys/fs/cgroup/memory/memory.limit_in_bytes"
)

// identifierNoCgroupMemoryLimit is the least limit a cgroup file can name that is read as none:
// cgroup v1 writes no limit as the largest page-aligned int64, and no container's limit comes near
// it. Below it, four fifths of a limit fits an int64, as debug.SetMemoryLimit takes it.
const identifierNoCgroupMemoryLimit = 1 << 62

// identifierSoftMemoryLimit is the soft memory limit the live run sets on itself, four fifths of
// the limit its cgroup names, rounded down to a whole byte, with that limit and the file read it
// from: memory.max, or cgroup v1's memory.limit_in_bytes where memory.max is absent. The other
// fifth is left to the processes the run starts, which share the cgroup. Both limits are 0 where
// the file names none: max, or a value of identifierNoCgroupMemoryLimit or more. read is
// os.ReadFile in a live run.
func identifierSoftMemoryLimit(read func(path string) ([]byte, error)) (soft, container uint64, path string, err error) {
	path = identifierCgroupV2MemoryMax
	raw, err := read(path)
	if errors.Is(err, fs.ErrNotExist) {
		path = identifierCgroupV1MemoryLimit
		if raw, err = read(path); err != nil {
			return 0, 0, path, fmt.Errorf("%s is absent, and %w", identifierCgroupV2MemoryMax, err)
		}
	}
	if err != nil {
		return 0, 0, path, err
	}
	text := strings.TrimSpace(string(raw))
	if text == "max" {
		return 0, 0, path, nil
	}
	container, err = strconv.ParseUint(text, 10, 64)
	if err != nil {
		return 0, 0, path, fmt.Errorf("%s: %w", path, err)
	}
	if container >= identifierNoCgroupMemoryLimit {
		return 0, 0, path, nil
	}
	return container * 4 / 5, container, path, nil
}

// identifierSetSoftMemoryLimit sets the soft memory limit identifierSoftMemoryLimit gives on this
// process until t ends, so the collector runs before the heap passes it rather than only once the
// heap is twice what it holds, and logs it with the cgroup's limit, or logs why it set none.
// debug.SetMemoryLimit sets no environment variable, so no process the run starts takes the limit.
func identifierSetSoftMemoryLimit(t *testing.T) {
	t.Helper()
	soft, container, path, err := identifierSoftMemoryLimit(os.ReadFile)
	switch {
	case err != nil:
		t.Logf("soft memory limit: none set: %v", err)
	case container == 0:
		t.Logf("soft memory limit: none set: %s names no limit", path)
	default:
		previous := debug.SetMemoryLimit(int64(soft))
		t.Cleanup(func() { debug.SetMemoryLimit(previous) })
		t.Logf("soft memory limit: %d bytes, four fifths of the %d bytes %s names", soft, container, path)
	}
}

// identifierTreeBytes is the apparent size of every file and directory under root, root included,
// as du -sb sums it. An entry that goes while the walk reads it, as PostgreSQL removes its files,
// is left out.
func identifierTreeBytes(root string) (uint64, error) {
	var total uint64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			if entry != nil && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		total += uint64(info.Size())
		return nil
	})
	return total, err
}

// identifierInventoryNoWToB records that t's case makes no W-to-B comparison by design.
func identifierInventoryNoWToB(t identifierInventoryT, why string) {
	identifierInventoryNotComparedReason(t, idRefInventoryNoWToBReason, why)
}

// identifierInventoryNotComparedReason names why t's case is listed as not compared if it ends
// without a W-to-B comparison.
func identifierInventoryNotComparedReason(t identifierInventoryT, reason, detail string) {
	identifierPrivateAnswersBind(t)
	if inv, _ := identifierInventoryGlobal(); inv != nil {
		inv.markNotCompared(inv.bind(t, ""), reason, detail)
	}
}

// identifierInventoryEnabled reports whether IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY is set: the
// collect run, whose refusal-build comparisons of W with B and with H record their differences in
// place of failing on them (identifierWarningComparisonFailure).
func identifierInventoryEnabled() bool {
	inv, _ := identifierInventoryGlobal()
	return inv != nil
}

// identifierInventoryLabel adds a family's own case ID to t's case record.
func identifierInventoryLabel(t identifierInventoryT, label string) {
	identifierPrivateAnswersBind(t)
	if inv, _ := identifierInventoryGlobal(); inv != nil {
		inv.addLabel(inv.bind(t, ""), label)
	}
}

// identifierInventoryNotCompared records a case that never ran at this head.
func identifierInventoryNotCompared(caseID, reason, detail string) {
	if inv, _ := identifierInventoryGlobal(); inv != nil {
		inv.notComparedCase(caseID, reason, detail)
	}
}

// identifierInventoryProtect classes every compared string holding one of values as fixture-bound.
func identifierInventoryProtect(values ...string) {
	inv, _ := identifierInventoryGlobal()
	if c := identifierInventoryCurrentCase(); c != nil {
		inv = c.inv
	}
	if inv != nil {
		inv.protect(values...)
	}
}

// identifierInventoryObserve records a finished comparison: its answers in the private answer store
// for every mode (identifierRetainAnswers), and its differences in the inventory for W-to-B alone.
// A comparison on an unbound goroutine is kept under an unattributed case, never dropped.
func identifierInventoryObserve(comparator string, res *identifierComparisonResult) {
	identifierRetainAnswers(comparator, res)
	if res.Mode != compareWToB {
		return
	}
	if global, _ := identifierInventoryGlobal(); global == nil && idRefInventoryState.active.Load() == 0 {
		return
	}
	c := identifierInventoryCurrentCase()
	if c == nil {
		inv, _ := identifierInventoryGlobal()
		if inv == nil {
			return
		}
		c = inv.unattributedCase(identifierInventoryGoroutineID())
	}
	c.inv.recordComparison(c, comparator, res)
}

// identifierPrivateAnswersEnv names the directory the comparator keeps every comparison's answers
// in, byte for byte (identifierPrivateAnswerStore). It is a store of its own: the difference
// inventory's records keep digests alone, and its switch turns on collection, which the proof does
// not run under.
const identifierPrivateAnswersEnv = "IDENTIFIER_REFUSALS_PRIVATE_ANSWERS"

// identifierPrivateAnswerStore writes one private-answers-<sha256(case id)[:16]>-<mode>-<n>.json
// file, mode 0600, for every comparison of every mode, where n counts the case's comparisons of
// that mode. A W-to-B file's (case_id, comparison) is the pair its differences.jsonl records and
// its private-request-effects file carry, since the inventory counts the case's W-to-B comparisons
// alike and attributes them to the same case.
type identifierPrivateAnswerStore struct {
	dir    string
	mu     sync.Mutex
	counts map[string]int
}

type identifierPrivateAnswersBinding struct {
	store  *identifierPrivateAnswerStore
	caseID string
}

// idRefPrivateAnswersState binds goroutines to the case their comparisons belong to, as
// idRefInventoryState does for the inventory, so the store attributes comparisons with the
// inventory off.
var idRefPrivateAnswersState struct {
	once     sync.Once
	global   *identifierPrivateAnswerStore
	err      error
	bindings sync.Map
	bound    atomic.Int32
}

// identifierPrivateAnswersFile is one comparison's answers as compared: each side's role and,
// by answer name ("answer" for an answer comparison, each R4 answer's own name), its answers.
type identifierPrivateAnswersFile struct {
	CaseID     string                   `json:"case_id"`
	Mode       identifierComparisonMode `json:"mode"`
	Comparison int                      `json:"comparison"`
	Comparator string                   `json:"comparator"`
	Left       identifierRetainedSide   `json:"left"`
	Right      identifierRetainedSide   `json:"right"`
}

type identifierRetainedSide struct {
	Role    string                              `json:"role"`
	Answers map[string]identifierRetainedAnswer `json:"answers"`
}

// identifierRetainedAnswer is an answer as its side observed it: every header with each name's
// values in order, and the body as bytes, which JSON writes in base64 so a lone CR, a line feed and
// a byte that is not UTF-8 are kept as they came. Calls is the answer's request effects' call logs
// as captured, whose byte members JSON writes in base64 alike, and Tables the rows those effects
// hold, each as its request found it and left it. The difference inventory keeps W's and B's rows
// of a W-to-B comparison alone (private-request-effects), so Tables is the only record of H's.
type identifierRetainedAnswer struct {
	Method           string                      `json:"method"`
	Status           int                         `json:"status"`
	Header           http.Header                 `json:"headers"`
	TransferEncoding []string                    `json:"transfer_encoding"`
	Body             []byte                      `json:"body"`
	Window           identifierTimeWindow        `json:"window"`
	BuildCommit      string                      `json:"build_commit"`
	Sent             *identifierSentRequest      `json:"sent,omitempty"`
	PairedGET        *identifierRetainedAnswer   `json:"paired_get,omitempty"`
	Calls            map[string][]map[string]any `json:"calls,omitempty"`
	Tables           map[string][]r4TableRow     `json:"tables,omitempty"`
	// EffectsError is the error text of the answer's failed effects capture, which every report
	// names only by its digest (identifierFailedEffects).
	EffectsError string `json:"effects_error,omitempty"`
}

func identifierRetainAnswer(a identifierObservedAnswer) identifierRetainedAnswer {
	out := identifierRetainedAnswer{
		Method: a.Method, Status: a.Status, Header: a.Header, TransferEncoding: a.TransferEncoding,
		Body: a.Body, Window: a.Window, BuildCommit: a.BuildCommit, Sent: a.Sent,
	}
	if a.PairedGET != nil {
		get := identifierRetainAnswer(*a.PairedGET)
		out.PairedGET = &get
	}
	if a.RequestEffects != nil {
		out.Calls, out.Tables = a.RequestEffects.Calls, a.RequestEffects.Tables
		out.EffectsError = a.RequestEffects.FailureError
	}
	return out
}

func newIdentifierPrivateAnswerStore(dir string) (*identifierPrivateAnswerStore, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%s=%q must be an absolute directory", identifierPrivateAnswersEnv, dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create private answers directory: %w", err)
	}
	return &identifierPrivateAnswerStore{dir: dir, counts: map[string]int{}}, nil
}

func identifierPrivateAnswersGlobal() (*identifierPrivateAnswerStore, error) {
	idRefPrivateAnswersState.once.Do(func() {
		if dir := strings.TrimSpace(os.Getenv(identifierPrivateAnswersEnv)); dir != "" {
			idRefPrivateAnswersState.global, idRefPrivateAnswersState.err = newIdentifierPrivateAnswerStore(dir)
		}
	})
	return idRefPrivateAnswersState.global, idRefPrivateAnswersState.err
}

func identifierPrivateAnswersBind(t identifierInventoryT) {
	if s, _ := identifierPrivateAnswersGlobal(); s != nil {
		s.bind(t)
	}
}

// bind makes t's test the case this goroutine's comparisons are kept under, by the inventory's rule
// (identifierDifferenceInventory.bind): a helper handed the parent test while a case runs leaves
// the case bound.
func (s *identifierPrivateAnswerStore) bind(t identifierInventoryT) {
	g := identifierInventoryGoroutineID()
	name := t.Name()
	if cur, ok := idRefPrivateAnswersState.bindings.Load(g); ok {
		if b := cur.(identifierPrivateAnswersBinding); b.store == s && (b.caseID == name || strings.HasPrefix(b.caseID, name+"/")) {
			return
		}
	}
	b := identifierPrivateAnswersBinding{store: s, caseID: name}
	idRefPrivateAnswersState.bindings.Store(g, b)
	idRefPrivateAnswersState.bound.Add(1)
	t.Cleanup(func() { idRefPrivateAnswersState.bindings.CompareAndDelete(g, b) })
}

// identifierRetainAnswers keeps res's answers in the store bound to this goroutine, or else the one
// IDENTIFIER_REFUSALS_PRIVATE_ANSWERS names, under the case the inventory attributes the
// comparison to where it holds one. A comparison whose answers the store could not keep differs:
// the proof would lack its record.
func identifierRetainAnswers(comparator string, res *identifierComparisonResult) {
	store, _ := identifierPrivateAnswersGlobal()
	if store == nil && idRefPrivateAnswersState.bound.Load() == 0 {
		return
	}
	g := identifierInventoryGoroutineID()
	caseID := ""
	if cur, ok := idRefPrivateAnswersState.bindings.Load(g); ok {
		b := cur.(identifierPrivateAnswersBinding)
		store, caseID = b.store, b.caseID
	}
	if store == nil {
		return
	}
	if c := identifierInventoryCurrentCase(); c != nil {
		caseID = c.id
	}
	if caseID == "" {
		caseID = fmt.Sprintf("unattributed/goroutine-%d", g)
	}
	if err := store.retain(caseID, comparator, res); err != nil {
		res.differ("answers not kept in the private answer store: "+err.Error(), identifierDifferenceFact{
			Kind: "private-answers", Location: "answer", Detail: "answers not kept in the private answer store",
		})
		res.Equal = false
	}
}

func (s *identifierPrivateAnswerStore) retain(caseID, comparator string, res *identifierComparisonResult) error {
	side := func(i int) identifierRetainedSide {
		out := identifierRetainedSide{Role: res.privateAnswers.Roles[i], Answers: map[string]identifierRetainedAnswer{}}
		for name, answer := range res.privateAnswers.Answers[i] {
			out.Answers[name] = identifierRetainAnswer(answer)
		}
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := caseID + "\x00" + string(res.Mode)
	s.counts[key]++
	file := identifierPrivateAnswersFile{
		CaseID: caseID, Mode: res.Mode, Comparison: s.counts[key], Comparator: comparator, Left: side(0), Right: side(1),
	}
	raw, err := json.Marshal(file)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("private-answers-%s-%s-%d.json", sha256HexString(caseID)[:16], res.Mode, file.Comparison)
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// retainStderr keeps raw, the whole stderr of one process of the stack label names, every byte as
// the process wrote it, in a private-stderr-<label>-<n>.log file, mode 0600, where n counts that
// label's processes and the label keeps only letters, digits, '.', '_' and '-'.
func (s *identifierPrivateAnswerStore) retainStderr(label, raw string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := "stderr\x00" + label
	s.counts[key]++
	safe := strings.Map(func(r rune) rune {
		if r == '.' || r == '_' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, label)
	f, err := os.OpenFile(filepath.Join(s.dir, fmt.Sprintf("private-stderr-%s-%d.log", safe, s.counts[key])), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(raw); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (inv *identifierDifferenceInventory) protect(values ...string) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	for _, v := range values {
		if len(v) >= 3 {
			inv.protected[v] = true
		}
	}
}

func (inv *identifierDifferenceInventory) bind(t identifierInventoryT, phase string) *identifierInventoryCase {
	g := identifierInventoryGoroutineID()
	name := t.Name()
	inv.mu.Lock()
	defer inv.mu.Unlock()
	// A helper may receive the top-level test for a long-lived stack while it runs inside a
	// case; the case keeps the goroutine and takes the phase.
	if cur, ok := idRefInventoryState.bindings.Load(g); ok {
		if c := cur.(*identifierInventoryCase); c.inv == inv && !c.finished && strings.HasPrefix(c.id, name+"/") {
			if phase != "" {
				c.phase = phase
			}
			return c
		}
	}
	c := inv.byID[name]
	if c == nil {
		c = &identifierInventoryCase{inv: inv, id: name, t: t, hasChild: inv.prefixes[name]}
		inv.byID[name] = c
		for p := name; ; {
			i := strings.LastIndexByte(p, '/')
			if i < 0 {
				break
			}
			p = p[:i]
			inv.prefixes[p] = true
			if parent := inv.byID[p]; parent != nil {
				parent.hasChild = true
			}
		}
		t.Cleanup(func() { inv.finishCase(c) })
	}
	if phase != "" {
		c.phase = phase
	}
	if !c.finished {
		idRefInventoryState.bindings.Store(g, c)
		if !slices.Contains(c.goroutines, g) {
			c.goroutines = append(c.goroutines, g)
		}
	}
	return c
}

func (inv *identifierDifferenceInventory) markNotCompared(c *identifierInventoryCase, reason, detail string) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	c.reason, c.detail = reason, detail
}

func (inv *identifierDifferenceInventory) addLabel(c *identifierInventoryCase, label string) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	if !slices.Contains(c.labels, label) {
		c.labels = append(c.labels, label)
	}
}

func (inv *identifierDifferenceInventory) unattributedCase(g uint64) *identifierInventoryCase {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	c := inv.unattributed[g]
	if c == nil {
		c = &identifierInventoryCase{inv: inv, id: fmt.Sprintf("unattributed/goroutine-%d", g)}
		inv.unattributed[g] = c
	}
	return c
}

func (inv *identifierDifferenceInventory) writeLineLocked(f *os.File, v any) {
	if inv.closed {
		inv.writeErrs++
		if inv.writeErr == nil {
			inv.writeErr = fmt.Errorf("record written after the summary")
		}
		return
	}
	line, err := json.Marshal(v)
	if err == nil {
		_, err = f.Write(append(line, '\n'))
	}
	if err != nil {
		inv.writeErrs++
		if inv.writeErr == nil {
			inv.writeErr = err
		}
	}
}

func (inv *identifierDifferenceInventory) recordComparison(c *identifierInventoryCase, comparator string, res *identifierComparisonResult) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	c.comparisons++
	inv.comparisons++
	if res.privateEffects[0] != nil || res.privateEffects[1] != nil {
		name := fmt.Sprintf("private-request-effects-%s-%d.json", sha256HexString(c.id)[:16], c.comparisons)
		raw, err := json.Marshal(struct {
			CaseID     string                        `json:"case_id"`
			Comparison int                           `json:"comparison"`
			Left       *identifierRequestEffectDelta `json:"W"`
			Right      *identifierRequestEffectDelta `json:"B"`
			Bindings   []identifierBindingRecord     `json:"bindings"`
		}{c.id, c.comparisons, res.privateEffects[0], res.privateEffects[1], res.Bindings})
		if err == nil {
			err = os.WriteFile(filepath.Join(inv.dir, name), append(raw, '\n'), 0o600)
		}
		if err != nil {
			res.uncomparedAreas = append(res.uncomparedAreas, "private-effects")
			res.unexaminedAreas = append(res.unexaminedAreas, identifierEffectCaptureFailure{
				Area: "private-effects", Stage: "write-private-evidence", ErrorSHA256: sha256HexString(err.Error()),
			})
		}
	}
	identifierUnexaminedDifferences(res)
	c.unexaminedAreas = append(c.unexaminedAreas, res.unexaminedAreas...)
	for _, area := range res.uncomparedAreas {
		inv.comparisonsByUncomparedArea[area]++
		if !slices.Contains(c.uncomparedAreas, area) {
			c.uncomparedAreas = append(c.uncomparedAreas, area)
		}
	}
	facts := make(map[int]identifierDifferenceFact, len(res.facts))
	for _, f := range res.facts {
		facts[f.index] = f
	}
	for i, msg := range res.Differences {
		fact, ok := facts[i]
		if !ok {
			fact = identifierFallbackFact(msg)
		}
		loc, group := inv.locationLocked(fact.Location)
		rec := identifierDifferenceRecord{
			Record:        "difference",
			Mode:          res.Mode,
			CompatList:    res.CompatList,
			CaseID:        c.id,
			Comparison:    c.comparisons,
			Comparator:    comparator,
			Area:          identifierInventoryArea(fact.Location),
			Kind:          fact.Kind,
			Location:      loc,
			LocationGroup: group,
			Detail:        fact.Detail,
			Left:          inv.sideLocked("W", fact.Left, fact.Location),
			Right:         inv.sideLocked("B", fact.Right, fact.Location),
			MessageSHA256: sha256HexString(msg)[:16],
		}
		inv.writeLineLocked(inv.diffs, rec)
		inv.groupLocked(rec)
		c.differences++
		inv.differences++
	}
}

func (inv *identifierDifferenceInventory) groupLocked(rec identifierDifferenceRecord) {
	shape := func(s identifierInventorySide) identifierInventorySideShape {
		return identifierInventorySideShape{Role: s.Role, Observed: s.Observed, Present: s.Present, Type: s.Type, Class: s.Class}
	}
	g := identifierInventoryGroup{
		Mode: rec.Mode, Comparator: rec.Comparator, Area: rec.Area, Kind: rec.Kind,
		Location: rec.LocationGroup, Detail: rec.Detail, Left: shape(rec.Left), Right: shape(rec.Right),
	}
	keyBytes, _ := json.Marshal(g)
	key := string(keyBytes)
	existing := inv.groups[key]
	if existing == nil {
		g.caseSet = map[string]bool{}
		existing = &g
		inv.groups[key] = existing
	}
	existing.Count++
	existing.caseSet[rec.CaseID] = true
}

func (inv *identifierDifferenceInventory) finishCase(c *identifierInventoryCase) {
	failed, skipped := false, false
	if c.t != nil {
		failed, skipped = c.t.Failed(), c.t.Skipped()
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	if c.finished {
		return
	}
	c.finished = true
	for _, g := range c.goroutines {
		idRefInventoryState.bindings.CompareAndDelete(g, c)
	}
	rec := identifierInventoryCaseRecord{
		Record: "case", CaseID: c.id, Comparisons: c.comparisons, Differences: c.differences,
		Failed: failed, Skipped: skipped, LastPhase: c.phase, Labels: c.labels,
		UncomparedAreas: c.uncomparedAreas,
		UnexaminedAreas: c.unexaminedAreas,
	}
	switch {
	case c.comparisons > 0:
		rec.Status = "compared"
	case c.hasChild:
		return
	default:
		rec.Status = "not-compared"
		rec.Reason, rec.Detail = c.notComparedReason(failed, skipped)
	}
	inv.writeCaseLocked(rec)
}

func (c *identifierInventoryCase) notComparedReason(failed, skipped bool) (string, string) {
	switch {
	case skipped:
		return "skipped", ""
	case c.reason != "":
		return c.reason, c.detail
	case failed:
		switch c.phase {
		case "start", "migration", "sign-in":
			return "ended-by-" + c.phase + "-failure", ""
		}
		return "ended-by-harness-failure", "last phase " + c.phase
	}
	return idRefInventoryNoWToBReason, ""
}

func (inv *identifierDifferenceInventory) notComparedCase(caseID, reason, detail string) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	inv.writeCaseLocked(identifierInventoryCaseRecord{Record: "case", CaseID: caseID, Status: "not-compared", Reason: reason, Detail: detail})
}

func (inv *identifierDifferenceInventory) writeCaseLocked(rec identifierInventoryCaseRecord) {
	if rec.Status == "compared" {
		inv.compared++
		slices.Sort(rec.UncomparedAreas)
		if len(rec.UncomparedAreas) > 0 {
			inv.casesWithUncomparedAreas++
		}
		for _, area := range rec.UncomparedAreas {
			inv.casesByUncomparedArea[area]++
		}
	} else {
		inv.notCompared[rec.Reason]++
	}
	inv.writeLineLocked(inv.cases, rec)
}

func (inv *identifierDifferenceInventory) writeSummary(run map[string]string) (identifierInventorySummary, error) {
	inv.mu.Lock()
	defer inv.mu.Unlock()
	if inv.closed {
		return identifierInventorySummary{}, fmt.Errorf("summary already written")
	}
	unattributed := make([]uint64, 0, len(inv.unattributed))
	for g := range inv.unattributed {
		unattributed = append(unattributed, g)
	}
	slices.Sort(unattributed)
	for _, g := range unattributed {
		c := inv.unattributed[g]
		inv.writeCaseLocked(identifierInventoryCaseRecord{
			Record: "case", CaseID: c.id, Status: "compared", Comparisons: c.comparisons, Differences: c.differences,
			UncomparedAreas: c.uncomparedAreas,
			UnexaminedAreas: c.unexaminedAreas,
		})
	}
	sum := identifierInventorySummary{
		Record:                      "summary",
		CompatList:                  wToBCompatibilityListV1Version,
		Run:                         run,
		Comparisons:                 inv.comparisons,
		Differences:                 inv.differences,
		CasesCompared:               inv.compared,
		NotComparedByReason:         maps.Clone(inv.notCompared),
		CasesWithUncomparedAreas:    inv.casesWithUncomparedAreas,
		CasesByUncomparedArea:       maps.Clone(inv.casesByUncomparedArea),
		ComparisonsByUncomparedArea: maps.Clone(inv.comparisonsByUncomparedArea),
		UnattributedCases:           len(unattributed),
		Files:                       map[string]string{},
	}
	for _, n := range inv.notCompared {
		sum.CasesNotCompared += n
	}
	for _, g := range inv.groups {
		g.CaseCount = len(g.caseSet)
		g.Cases = slices.Sorted(maps.Keys(g.caseSet))
		if len(g.Cases) > 50 {
			g.Cases = g.Cases[:50]
		}
		sum.Groups = append(sum.Groups, g)
	}
	slices.SortFunc(sum.Groups, func(a, b *identifierInventoryGroup) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Location+a.Kind+a.Detail, b.Location+b.Kind+b.Detail)
	})
	for _, f := range []*os.File{inv.diffs, inv.cases} {
		if err := f.Close(); err != nil && inv.writeErr == nil {
			inv.writeErr = err
			inv.writeErrs++
		}
	}
	inv.closed = true
	for _, name := range []string{idRefInventoryDifferencesFile, idRefInventoryCasesFile} {
		data, err := os.ReadFile(filepath.Join(inv.dir, name))
		if err != nil {
			return sum, fmt.Errorf("read %s: %w", name, err)
		}
		sum.Files[name] = sha256HexString(string(data))
	}
	sum.WriteErrors = inv.writeErrs
	data, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return sum, err
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(inv.dir, idRefInventorySummaryFile), data, 0o644); err != nil {
		return sum, err
	}
	sum.Files[idRefInventorySummaryFile] = sha256HexString(string(data))
	if inv.writeErr != nil {
		return sum, fmt.Errorf("%d inventory records failed to write: %w", inv.writeErrs, inv.writeErr)
	}
	return sum, nil
}

// identifierFallbackFact records a difference no check describes structurally (configuration
// and compatibility-rule failures): its location when the message starts with one, and only the
// message digest otherwise.
func identifierFallbackFact(msg string) identifierDifferenceFact {
	rest, prefix := msg, ""
	for {
		if after, ok := strings.CutPrefix(rest, "paired GET: "); ok {
			prefix += "paired-get:"
			rest = after
			continue
		}
		if strings.HasPrefix(rest, "answer:") {
			if i := strings.Index(rest, ": "); i > 0 && !strings.Contains(rest[:i], " ") {
				prefix += rest[:i] + ":"
				rest = rest[i+2:]
				continue
			}
		}
		break
	}
	loc := strings.TrimSuffix(prefix, ":")
	if token, _, _ := strings.Cut(rest, " "); identifierInventoryIsLocation(token) {
		loc = prefix + token
	}
	if id := idRefInventoryCompatRuleRe.FindStringSubmatch(rest); id != nil {
		return identifierDifferenceFact{Kind: "compat-rule", Location: loc, Detail: "compatibility-list rule " + id[1] + " did not hold (message digest only)"}
	}
	return identifierDifferenceFact{Kind: "unclassified", Location: loc, Detail: "difference without a structured check (message digest only)"}
}

// idRefInventoryCompatRuleRe finds the compatibility-list entry a rule failure names: "compat rule
// WB-4 ..." from the comparator, "(WB-4)" from a header check.
var idRefInventoryCompatRuleRe = regexp.MustCompile(`(?:compat rule |\()(WB-[0-9]+[a-z]?)\b`)

func identifierInventoryIsLocation(token string) bool {
	for _, p := range []string{"$", "header:", "table:", "log:", "storage:", "effect:", "answer:"} {
		if strings.HasPrefix(token, p) {
			return true
		}
	}
	return false
}

func identifierInventoryArea(loc string) string {
	rest := loc
	for {
		if after, ok := strings.CutPrefix(rest, "paired-get:"); ok {
			rest = after
			continue
		}
		if after, ok := strings.CutPrefix(rest, "answer:"); ok {
			i := strings.IndexByte(after, ':')
			if i < 0 {
				return "answer"
			}
			rest = after[i+1:]
			continue
		}
		break
	}
	switch {
	case rest == "status":
		return "status"
	case rest == "paired-get":
		return "paired-get"
	case strings.HasPrefix(rest, "$"):
		return "body"
	case strings.HasPrefix(rest, "header:"):
		return "header"
	case strings.HasPrefix(rest, "table:"):
		return "table"
	case strings.HasPrefix(rest, "log:"):
		return "log"
	case strings.HasPrefix(rest, "storage:"):
		return "storage"
	case strings.HasPrefix(rest, "effect:"):
		return "effect"
	}
	return "unknown"
}

// locationLocked keeps a location's schema words and replaces every row key, and every segment
// that is not a plain schema word, by a digest; group also folds array indexes and digests.
func (inv *identifierDifferenceInventory) locationLocked(loc string) (string, string) {
	var exact, group strings.Builder
	for i := 0; i < len(loc); {
		switch loc[i] {
		case '.':
			exact.WriteByte('.')
			group.WriteByte('.')
			i++
		case '[':
			end := strings.IndexByte(loc[i:], ']')
			if end < 0 {
				end = len(loc) - i
			}
			content := loc[i+1 : i+end]
			if idRefInventoryDigitsRe.MatchString(content) {
				exact.WriteString("[" + content + "]")
			} else {
				exact.WriteString("[#" + sha256HexString(content)[:12] + "]")
			}
			group.WriteString("[*]")
			i += end + 1
		default:
			j := i
			for j < len(loc) && loc[j] != '.' && loc[j] != '[' {
				j++
			}
			seg := loc[i:j]
			if idRefInventorySegmentRe.MatchString(seg) && !inv.holdsProtectedLocked(seg) {
				exact.WriteString(seg)
				group.WriteString(seg)
			} else {
				exact.WriteString("#" + sha256HexString(seg)[:12])
				group.WriteString("#*")
			}
			i = j
		}
	}
	return exact.String(), group.String()
}

func (inv *identifierDifferenceInventory) holdsProtectedLocked(s string) bool {
	for tok := range inv.protected {
		if s == tok || len(tok) >= 4 && strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

func identifierInventoryClassRank(class string) int {
	switch class {
	case idRefInventoryClassStructure:
		return 1
	case idRefInventoryClassText:
		return 2
	case idRefInventoryClassGenerated:
		return 3
	case idRefInventoryClassFixture:
		return 4
	}
	return 0
}

func identifierInventoryMaxClass(a, b string) string {
	if identifierInventoryClassRank(b) > identifierInventoryClassRank(a) {
		return b
	}
	return a
}

// stringClassLocked prints a string only when it is a code, an enum word, an event name, a
// count, or (in a header) a token list or media type, and is no fixture value.
func (inv *identifierDifferenceInventory) stringClassLocked(s string, generated, header bool) string {
	if strings.ContainsRune(s, '\r') || inv.holdsProtectedLocked(s) {
		return idRefInventoryClassFixture
	}
	if generated || idRefInventoryUUIDRe.MatchString(s) || idRefInventoryHexRe.MatchString(s) || idRefInventoryETagRe.MatchString(s) {
		return idRefInventoryClassGenerated
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return idRefInventoryClassGenerated
	}
	if len(s) >= 20 {
		if _, err := http.ParseTime(s); err == nil {
			return idRefInventoryClassGenerated
		}
	}
	if s == "" || idRefInventoryUpperCodeRe.MatchString(s) || idRefInventoryLowerWordRe.MatchString(s) ||
		idRefInventoryEventNameRe.MatchString(s) || idRefInventoryDigitsRe.MatchString(s) {
		return idRefInventoryClassLiteral
	}
	if header && len(s) <= 128 && (idRefInventoryHeaderListRe.MatchString(s) || idRefInventoryMediaTypeRe.MatchString(s)) {
		return idRefInventoryClassLiteral
	}
	return idRefInventoryClassText
}

func (inv *identifierDifferenceInventory) valueClassLocked(v any, generated, header bool, depth int) string {
	switch tv := v.(type) {
	case nil, bool:
		return idRefInventoryClassLiteral
	case json.Number:
		if generated {
			return idRefInventoryClassGenerated
		}
		return idRefInventoryClassLiteral
	case string:
		return inv.stringClassLocked(tv, generated, header)
	case []any:
		class := idRefInventoryClassLiteral
		for _, e := range tv {
			class = identifierInventoryMaxClass(class, inv.valueClassLocked(e, generated, header, depth+1))
		}
		if class == idRefInventoryClassLiteral && len(tv) > 0 && (len(tv) > 8 || depth >= 2) {
			class = idRefInventoryClassStructure
		}
		return class
	case map[string]any:
		class := idRefInventoryClassLiteral
		for k, e := range tv {
			if !idRefInventoryKeyRe.MatchString(k) || inv.holdsProtectedLocked(k) {
				keyClass := idRefInventoryClassText
				if strings.ContainsRune(k, '\r') || inv.holdsProtectedLocked(k) {
					keyClass = idRefInventoryClassFixture
				}
				class = identifierInventoryMaxClass(class, keyClass)
			}
			class = identifierInventoryMaxClass(class, inv.valueClassLocked(e, generated, header, depth+1))
		}
		if class == idRefInventoryClassLiteral && len(tv) > 0 && (len(tv) > 8 || depth >= 2) {
			class = idRefInventoryClassStructure
		}
		return class
	}
	return idRefInventoryClassText
}

func identifierInventoryNormalize(v any) any {
	switch tv := v.(type) {
	case []string:
		out := make([]any, len(tv))
		for i, s := range tv {
			out[i] = s
		}
		return out
	case int:
		return json.Number(strconv.Itoa(tv))
	case int64:
		return json.Number(strconv.FormatInt(tv, 10))
	case float64:
		return json.Number(strconv.FormatFloat(tv, 'g', -1, 64))
	}
	return v
}

func identifierInventoryType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case json.Number:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

func (inv *identifierDifferenceInventory) sideLocked(role string, s identifierFactSide, location string) identifierInventorySide {
	out := identifierInventorySide{Role: role, Observed: s.Observed}
	if !s.Observed {
		return out
	}
	out.Present = s.Present
	if !s.Present {
		out.Class = idRefInventoryClassAbsent
		return out
	}
	header := strings.Contains(location, "header:")
	if b, ok := s.Value.([]byte); ok {
		out.Type = "bytes"
		out.Class = inv.stringClassLocked(string(b), s.Generated, header)
		if out.Class == idRefInventoryClassLiteral {
			out.Literal, _ = json.Marshal(string(b))
		} else {
			out.Length = len(b)
			out.SHA256 = sha256HexString(string(b))[:16]
		}
		return out
	}
	v := identifierInventoryNormalize(s.Value)
	out.Type = identifierInventoryType(v)
	out.Class = inv.valueClassLocked(v, s.Generated, header, 0)
	raw, err := json.Marshal(v)
	if err != nil {
		out.Class = idRefInventoryClassText
		raw = []byte(fmt.Sprintf("%T", v))
	}
	if out.Class == idRefInventoryClassLiteral {
		out.Literal = raw
		return out
	}
	switch tv := v.(type) {
	case string:
		out.Length = len(tv)
		out.SHA256 = sha256HexString(tv)[:16]
		return out
	case []any:
		out.Length = len(tv)
	case map[string]any:
		out.Length = len(tv)
		keys := slices.Sorted(maps.Keys(tv))
		if !slices.ContainsFunc(keys, func(k string) bool { return !idRefInventoryKeyRe.MatchString(k) || inv.holdsProtectedLocked(k) }) {
			out.Keys = keys
		}
	}
	out.SHA256 = sha256HexString(string(raw))[:16]
	return out
}

// identifierWToBSourceCheck reports whether value (a generated ID string, or a time.Time) is held
// by source on side "W", or on the right side by its role, "B" or "H", in the form the declaration
// names source (identifierWToBSourceQuery), each side read from its own database.
type identifierWToBSourceCheck func(side, source string, value any) bool

// identifierRefusalBuildWToB is what a refusal-build comparison of W's stored answer binds by: the
// case's own binder run on W's stack and the right side's, W on the left (Binder, IDPaths,
// TimestampPaths), compatibility list v1's rules for the case (identifierRefusalBuildWToBRules), and
// the source check, which binds a declared value the binder left unbound only where each side holds
// its own value in the declared source. Mode is compareWToB, the default, or compareWToH: H
// incorporates B's main, so list v1's rules for the case explain W-to-H differences too, beside the
// builder's own W-to-H rules (CompatRules) and the case's R4 permissions, and nothing else may
// differ between W and H.
type identifierRefusalBuildWToB struct {
	Mode           identifierComparisonMode
	Binder         *identifierIDBinder
	IDPaths        map[string]string
	TimestampPaths map[string]identifierTimestampBinding
	Rules          identifierWToBRules
	CompatRules    []identifierCompatibilityRule
	R4Permissions  []identifierR4Permission
	DeriveETag     func(left, right identifierObservedAnswer) (string, string, string)
	Stored         identifierWToBSourceCheck
	Effects        identifierEffectConfig
}

// identifierRefusalBuildWToBConfig is the comparison of a refusal-build case's W answer with its B
// or H answer, which the case asserts outside collect mode (identifierWarningComparisonFailure). An
// ID path declared without a binding binds W's value to the right side's only where each side holds
// its value in the path's source, and a declared timestamp takes a side's value as expected only
// where that side holds it, so an unverified value stays a difference.
func identifierRefusalBuildWToBConfig(wObs, rightObs identifierObservedAnswer, in identifierRefusalBuildWToB) identifierComparisonConfig {
	mode := cmp.Or(in.Mode, compareWToB)
	roles := identifierModeRoles[mode]
	binder := in.Binder
	if binder == nil {
		binder = newIdentifierIDBinder()
	}
	effects := in.Effects
	effects.TableCompat = append(slices.Clone(effects.TableCompat), in.Rules.TableCompat...)
	cfg := identifierComparisonConfig{
		Mode:           mode,
		IDBinder:       binder,
		IDPaths:        maps.Clone(in.IDPaths),
		TimestampPaths: make(map[string]identifierTimestampBinding, len(in.TimestampPaths)),
		CompatRules:    append(slices.Clone(in.Rules.Answer), in.CompatRules...),
		R4Permissions:  in.R4Permissions,
		DeriveETag:     in.DeriveETag,
		Effects:        effects,
	}
	if cfg.IDPaths == nil {
		cfg.IDPaths = map[string]string{}
	}
	stored := in.Stored
	if stored == nil {
		stored = func(string, string, any) bool { return false }
	}
	pairs := [][2]any{{identifierDecodedBody(wObs), identifierDecodedBody(rightObs)}}
	if wObs.PairedGET != nil && rightObs.PairedGET != nil {
		pairs = append(pairs, [2]any{identifierDecodedBody(*wObs.PairedGET), identifierDecodedBody(*rightObs.PairedGET)})
	}
	for _, path := range slices.Sorted(maps.Keys(in.IDPaths)) {
		source := in.IDPaths[path]
		for _, p := range pairs {
			wv, wok := identifierJSONAt(p[0], path)
			rv, rok := identifierJSONAt(p[1], path)
			ws, wsOK := jsonScalarString(wv)
			rs, rsOK := jsonScalarString(rv)
			if !wok || !rok || !wsOK || !rsOK {
				continue
			}
			if _, bound := binder.match(ws, rs); bound || !stored(roles[0], source, ws) || !stored(roles[1], source, rs) {
				continue
			}
			// A pair the binder refuses as non-bijective stays unbound, so it is a difference.
			_ = binder.BindPair(ws, rs, string(mode)+" "+source)
		}
	}
	for path, b := range in.TimestampPaths {
		for _, p := range pairs {
			if b.SourceColumn == "" {
				break
			}
			for _, side := range []struct {
				name     string
				root     any
				expected *time.Time
			}{{roles[0], p[0], &b.LeftExpected}, {roles[1], p[1], &b.RightExpected}} {
				if !side.expected.IsZero() {
					continue
				}
				v, ok := identifierJSONAt(side.root, path)
				text, isString := v.(string)
				if !ok || !isString {
					continue
				}
				if at, err := time.Parse(time.RFC3339Nano, text); err == nil && stored(side.name, b.SourceColumn, at) {
					*side.expected = at
				}
			}
		}
		cfg.TimestampPaths[path] = b
	}
	return cfg
}

// identifierWarningComparisonFailure is the verdict on a refusal-build comparison of W's stored
// answer with B's or H's (res): what the case fails with, naming each difference, or "" where the
// answers compare equal or the run collects (collect, the difference inventory on), which records
// the comparison in place of asserting it, since a collect run gathers the differences the
// compatibility list does not yet name.
func identifierWarningComparisonFailure(res identifierComparisonResult, collect bool) string {
	if res.Equal || collect {
		return ""
	}
	roles := identifierModeRoles[res.Mode]
	return fmt.Sprintf("%s-to-%s comparison failed, and neither compatibility list %s nor the case's R4 permissions name these differences:\n  %s",
		roles[0], roles[1], res.CompatList, strings.Join(res.Differences, "\n  "))
}

// identifierWToBSourceQuery is the expression that reads value from source, a declaration's
// source in each form the case binders write, and the table it reads: table.column, a member of a
// JSON column as table.column.member, and the reference or link an ask or a comment is read by as
// asks.id:ref, asks.id:href and comments.id:href. It answers false for a source no expression
// reads, such as a "carries" label, whose ids bind one by one (identifierEmbeddedBoundIDs).
func identifierWToBSourceQuery(source string) (table, expr string, ok bool) {
	switch source {
	case "asks.id:ref":
		return "asks", `'dispatch://' || issue_key || '/ask/' || id::text`, true
	case "asks.id:href":
		return "asks", `'/issues/' || issue_key || '/asks/' || id::text`, true
	case "comments.id:href":
		return "comments", `'/issues/' || issue_key || '/comments/' || id::text`, true
	}
	parts := strings.Split(source, ".")
	for _, part := range parts {
		if !isSafeSQLIdent(part) {
			return "", "", false
		}
	}
	switch len(parts) {
	case 2:
		return parts[0], parts[1], true
	case 3:
		return parts[0], parts[1] + "->>'" + parts[2] + "'", true
	}
	return "", "", false
}

func isSafeSQLIdent(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func identifierDecodedBody(obs identifierObservedAnswer) any {
	v, err := decodeStrictJSON(obs.Body)
	if err != nil {
		return nil
	}
	return v
}

// identifierWToBRules is compatibility list v1 as it applies to one case: the rules of its answer,
// and those of the request_keys row it stored.
type identifierWToBRules struct {
	Answer      []identifierCompatibilityRule
	TableCompat []r4TableCompatibilityRule
}

// identifierWToBCase is what list v1's entries are chosen by for one refusal-build case: the
// request, each side's answer, and the rows B stored for it, which give WB-1's recipients.
type identifierWToBCase struct {
	Method   string
	Path     string
	Keyed    bool
	Prefer   bool
	W, B     identifierObservedAnswer
	BEffects *identifierRequestEffectDelta
}

var (
	identifierWB7WriteRoute = regexp.MustCompile(`^/api/v[12]/issues/[^/]+/steps/[^/]+(/(commit-set|rating|experiment))?$`)
	identifierWB7ReadRoute  = regexp.MustCompile(`^/api/v[12]/issues/[^/]+/steps$|^/api/v2/issues/[^/]+/step-tasks$`)
	identifierWB8ReadRoute  = regexp.MustCompile(`^/api/v[12]/messages/[^/]+$`)
)

// identifierRefusalBuildWToBRules applies each list v1 entry within its own text: an entry's rule
// is chosen only for the route, caller state and answer shape the entry names, and checks every
// clause of it, so a difference the entry does not name stays recorded.
func identifierRefusalBuildWToBRules(c identifierWToBCase) identifierWToBRules {
	var out identifierWToBRules
	route, rawQuery, _ := strings.Cut(c.Path, "?")
	query, _ := url.ParseQuery(rawQuery)
	if c.Method == http.MethodGet || c.Method == http.MethodHead {
		w, b := c.W, c.B
		if c.Method == http.MethodHead && c.W.PairedGET != nil && c.B.PairedGET != nil {
			w, b = *c.W.PairedGET, *c.B.PairedGET
		}
		if identifierWB7ReadRoute.MatchString(route) {
			if paths := identifierWB7ProfilePaths(identifierDecodedBody(w), identifierDecodedBody(b)); len(paths) > 0 {
				out.Answer = append(out.Answer, wb7StepProfileOmitted(paths...))
			}
		}
		if identifierWB8ReadRoute.MatchString(route) && query.Get("session") != "" && w.Status == http.StatusForbidden && b.Status == http.StatusForbidden {
			out.Answer = append(out.Answer, wb8DirectMessageNoReplacement(query.Get("session")))
		}
		return out
	}
	wVal, bVal := identifierDecodedBody(c.W), identifierDecodedBody(c.B)
	wObj, wIsObj := wVal.(map[string]any)
	bObj, bIsObj := bVal.(map[string]any)
	_, wHasRecipients := wObj["write_recipients"]
	_, bHasRecipients := bObj["write_recipients"]
	_, wIsArray := wVal.([]any)
	isNoContent := c.W.Status == http.StatusNoContent && len(c.W.Body) == 0
	succeeded := c.W.Status >= 200 && c.W.Status < 300
	switch {
	case succeeded && c.W.Status == c.B.Status && wIsObj && bIsObj && !wHasRecipients && bHasRecipients:
		if want, pattern, ok := identifierWB1Want(c.BEffects); ok {
			out.Answer = append(out.Answer, identifierWB1WithPattern(want, pattern))
			// WB-1's storage clause names B's stored answer; a route whose answer holds a secret
			// stores none on either side (api answerHoldsSecret), and its null columns compare
			// exactly.
			if key, found := identifierStoredRequestKey(c.BEffects); found && c.Keyed && identifierStoredResponseKept(c.BEffects, key) {
				out.TableCompat = append(out.TableCompat, identifierWB1StoredResponseRule(key, want))
			}
		}
		if c.Method == http.MethodPut && identifierWB7WriteRoute.MatchString(route) {
			if paths := identifierWB7ProfilePaths(wObj, wbCloneMapWithout(bObj, "write_recipients")); slices.Equal(paths, []string{"$"}) {
				out.Answer = append(out.Answer, wb7StepProfileOmitted("$"))
			}
		}
	case !succeeded || !(isNoContent || wIsArray):
	case !c.Keyed && !c.Prefer:
		out.Answer = append(out.Answer, wb2UnkeyedNoPreferVary())
	case !c.Keyed && c.Prefer:
		if want, _, ok := identifierWB1Want(c.BEffects); ok {
			out.Answer = append(out.Answer, wb3UnkeyedPreferEnvelope(want))
		}
	default:
		if c.Prefer {
			want, _, ok := identifierWB1Want(c.BEffects)
			if !ok {
				return out
			}
			out.Answer = append(out.Answer, wb4KeyedWirePreferEnvelope(isNoContent, want))
		} else {
			out.Answer = append(out.Answer, wb4KeyedWireNoPrefer(isNoContent))
		}
		if key, found := identifierStoredRequestKey(c.BEffects); found {
			out.TableCompat = append(out.TableCompat,
				wb4StoredStatusTableRule(r4TableLocation("request_keys", key, "after.status")),
				wb4StoredHeadersTableRule(r4TableLocation("request_keys", key, "after.headers"), isNoContent, c.Prefer))
		}
	}
	return out
}

// identifierWB7ProfilePaths is each step record in b that carries "profile": null where the record
// at the same path in w carries no profile: a record is an object holding answers and generation.
func identifierWB7ProfilePaths(w, b any) []string {
	var paths []string
	var walk func(path string, w, b any)
	walk = func(path string, w, b any) {
		switch bv := b.(type) {
		case map[string]any:
			wv, ok := w.(map[string]any)
			if !ok {
				return
			}
			profile, hasProfile := bv["profile"]
			_, hasAnswers := bv["answers"]
			_, hasGeneration := bv["generation"]
			if _, wHasProfile := wv["profile"]; hasProfile && profile == nil && hasAnswers && hasGeneration && !wHasProfile {
				paths = append(paths, path)
			}
			for _, k := range slices.Sorted(maps.Keys(bv)) {
				walk(path+"."+k, wv[k], bv[k])
			}
		case []any:
			wv, ok := w.([]any)
			if !ok || len(wv) != len(bv) {
				return
			}
			for i := range bv {
				walk(fmt.Sprintf("%s[%d]", path, i), wv[i], bv[i])
			}
		}
	}
	walk("$", w, b)
	return paths
}

// identifierStoredRequestKey is the row key of the one request_keys row a request stored.
func identifierStoredRequestKey(d *identifierRequestEffectDelta) (string, bool) {
	if d == nil {
		return "", false
	}
	var keys []string
	for _, row := range d.Tables["request_keys"] {
		if row.Columns["operation"] == "added" {
			keys = append(keys, row.Key)
		}
	}
	if len(keys) != 1 {
		return "", false
	}
	return keys[0], true
}

// identifierStoredResponseKept reports whether the request_keys row d stored under key keeps an
// answer.
func identifierStoredResponseKept(d *identifierRequestEffectDelta, key string) bool {
	for _, row := range d.Tables["request_keys"] {
		if row.Key == key {
			after, _ := row.Columns["after"].(map[string]any)
			return after["response"] != nil
		}
	}
	return false
}

// identifierWB1Want is the write_recipients value WB-1 holds B's fresh write answer to, read from
// the rows B stored for the write rather than from B's answer: event_ids are the events it
// appended, in id order, and an item is one an appended message or comment delivery event names,
// with each attempt read from its delivery row, as api/write_recipients.go addRecordedWriteRecipients
// reads them. A recipient no stored row of the write names (a listener subscriber, a person whose
// inbox lists an ask) has no source here, so a B answer naming one fails WB-1 and is recorded.
// The value is false where an appended delivery event names a delivery no stored row holds.
func identifierWB1Want(d *identifierRequestEffectDelta) (expectedWriteRecipients, string, bool) {
	want := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	if !identifierRequestEffectsObserved(d) {
		return want, "", false
	}
	type event struct {
		id      int64
		kind    string
		payload map[string]any
	}
	var events []event
	for _, row := range d.Tables["events"] {
		after, _ := row.Columns["after"].(map[string]any)
		if row.Columns["operation"] != "added" || after == nil {
			continue
		}
		number, ok := after["id"].(json.Number)
		if !ok {
			return want, "", false
		}
		id, err := number.Int64()
		if err != nil {
			return want, "", false
		}
		kind, _ := after["type"].(string)
		payload, _ := after["payload"].(map[string]any)
		events = append(events, event{id: id, kind: kind, payload: payload})
	}
	slices.SortFunc(events, func(a, b event) int { return cmp.Compare(a.id, b.id) })
	added := func(table string) []map[string]any {
		var rows []map[string]any
		for _, row := range d.Tables[table] {
			if after, ok := row.Columns["after"].(map[string]any); ok {
				rows = append(rows, after)
			}
		}
		return rows
	}
	messageTargets := map[string]string{}
	for _, m := range added("messages") {
		id, _ := m["id"].(string)
		target, _ := m["target"].(string)
		messageTargets[id] = target
	}
	addAttempt := func(attempt expectedRecipientAttempt) {
		item := expectedRecipientItem{Kind: "session", ID: strings.TrimPrefix(attempt.Target, "session:"), State: "attempted"}
		if role, ok := strings.CutPrefix(attempt.Target, "role:"); ok {
			item.Kind, item.ID, item.SessionID = "role", role, attempt.SessionID
			if attempt.SessionID == nil && !attempt.Kept {
				want.Known = false
			}
		}
		for i := range want.Items {
			if want.Items[i].Kind == item.Kind && want.Items[i].ID == item.ID {
				if !slices.ContainsFunc(want.Items[i].Attempts, func(a expectedRecipientAttempt) bool {
					return a.ItemID == attempt.ItemID && a.Attempt == attempt.Attempt
				}) {
					want.Items[i].Attempts = append(want.Items[i].Attempts, attempt)
				}
				return
			}
		}
		item.Attempts = []expectedRecipientAttempt{attempt}
		want.Items = append(want.Items, item)
	}
	attemptOf := func(row map[string]any, itemID, target string) (expectedRecipientAttempt, bool) {
		state, _ := row["state"].(string)
		delivery, _ := row["delivery"].(string)
		number, ok := row["attempt"].(json.Number)
		if !ok {
			return expectedRecipientAttempt{}, false
		}
		n, err := number.Int64()
		if err != nil {
			return expectedRecipientAttempt{}, false
		}
		attempt := expectedRecipientAttempt{ItemID: itemID, Target: target, State: state, Delivery: delivery, Kept: state == "queued", Attempt: n}
		if session, _ := row["session_id"].(string); session != "" {
			attempt.SessionID = &session
		}
		return attempt, true
	}
	for _, ev := range events {
		want.EventIDs = append(want.EventIDs, ev.id)
		id, _ := ev.payload["id"].(string)
		switch {
		case ev.kind == "message.created" && id != "" || ev.kind == "message.delivery":
			messageID := id
			attemptFilter := int64(0)
			if ev.kind == "message.delivery" {
				messageID, _ = ev.payload["message_id"].(string)
				if n, ok := ev.payload["attempt"].(json.Number); ok {
					attemptFilter, _ = n.Int64()
				}
			}
			target, known := messageTargets[messageID]
			found := false
			for _, row := range added("message_deliveries") {
				if row["message_id"] != messageID {
					continue
				}
				attempt, ok := attemptOf(row, messageID, target)
				if !ok || attemptFilter != 0 && attempt.Attempt != attemptFilter {
					continue
				}
				found = true
				addAttempt(attempt)
			}
			if !known || !found && ev.kind == "message.delivery" {
				return want, "", false
			}
		case ev.kind == "comment.created" && id != "" || ev.kind == "comment.delivery":
			commentID := id
			if ev.kind == "comment.delivery" {
				commentID, _ = ev.payload["comment_id"].(string)
			}
			found := false
			for _, row := range added("comment_deliveries") {
				if row["comment_id"] != commentID {
					continue
				}
				target, _ := row["target"].(string)
				attempt, ok := attemptOf(row, commentID, target)
				if !ok {
					continue
				}
				found = true
				addAttempt(attempt)
			}
			if !found && ev.kind == "comment.delivery" {
				return want, "", false
			}
		}
	}
	pattern, err := identifierWB1Pattern(want)
	if err != nil {
		return want, "", false
	}
	return want, pattern, true
}

// identifierWB1Pattern is the captured recipient pattern of list v1's positive value contract that
// want is, or an error where want is none of them. WB-1 clears a write_recipients value only where
// it is one: an unknown audience is WB-6b's and WB-6d's alone, and a subscriber has no source in
// the rows identifierWB1Want reads.
func identifierWB1Pattern(want expectedWriteRecipients) (string, error) {
	switch {
	case !want.Known:
		return "", fmt.Errorf("an unknown audience is no WB-1 pattern")
	case len(want.Items) == 0 && len(want.EventIDs) == 0:
		return "empty known audience", nil
	case len(want.Items) == 0:
		return "known event, no recipient", nil
	case len(want.Items) == 1 && len(want.EventIDs) == 2:
		item := want.Items[0]
		if item.Kind == "session" && item.State == "attempted" && item.SessionID == nil && len(item.Attempts) == 1 {
			a := item.Attempts[0]
			if a.ItemID != "" && a.Target == "session:"+item.ID && a.SessionID != nil && *a.SessionID == item.ID &&
				a.State == "sent" && !a.Kept && a.Attempt == 1 && a.Delivery == "steer" {
				return "direct message", nil
			}
		}
	}
	return "", fmt.Errorf("recipients match no captured pattern")
}

// identifierWB1WithPattern is WB-1 for want, recording beside its binding the captured pattern want
// is, for the value and for each item it clears.
func identifierWB1WithPattern(want expectedWriteRecipients, pattern string) identifierCompatibilityRule {
	rule := wb1FreshObjectWriteRecipients(want)
	unwrap := rule.UnwrapBody
	rule.UnwrapBody = func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
		newLeft, newRight, done, err := unwrap(left, right, cfg, res)
		if err != nil {
			return newLeft, newRight, done, err
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "$.write_recipients", Kind: "compat-pattern", Source: "WB-1 " + pattern})
		for i := range want.Items {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: fmt.Sprintf("$.write_recipients.items[%d]", i), Kind: "compat-pattern", Source: "WB-1 " + pattern})
		}
		return newLeft, newRight, done, nil
	}
	return rule
}

// identifierWB1StoredResponseRule is WB-1's storage clause for a keyed write's request_keys row:
// B's stored answer is W's with write_recipients appended as its final member, both as decoded
// JSON and as stored bytes.
func identifierWB1StoredResponseRule(key string, want expectedWriteRecipients) r4TableCompatibilityRule {
	unwrapJSON := wbUnwrapObjectWriteRecipients("WB-1", want, false)
	return r4TableCompatibilityRule{
		Location: r4TableLocation("request_keys", key, "after.response"),
		JSONPath: "$",
		Rule: identifierCompatibilityRule{
			ID:      "WB-1",
			Version: wToBCompatibilityListV1Version,
			UnwrapBody: func(left, right any, cfg identifierComparisonConfig, res *identifierComparisonResult) (any, any, bool, error) {
				lStored, lOK := left.(map[string]any)
				rStored, rOK := right.(map[string]any)
				if !lOK || !rOK {
					return nil, nil, false, fmt.Errorf("WB-1 stored answers must be decoded on both sides, got left=%T right=%T", left, right)
				}
				lJSON, rJSON, _, err := unwrapJSON(lStored["json"], rStored["json"], cfg, res)
				if err != nil {
					return nil, nil, false, err
				}
				raw, isRaw := rStored["raw"].(identifierRawJSONBytes)
				if !isRaw {
					return nil, nil, false, fmt.Errorf("WB-1 requires B's stored answer as JSON bytes")
				}
				cut, err := identifierCutFinalMember(raw, "write_recipients")
				if err != nil {
					return nil, nil, false, fmt.Errorf("WB-1 stored answer: %w", err)
				}
				return map[string]any{"raw": lStored["raw"], "json": lJSON}, map[string]any{"raw": identifierRawJSONBytes(cut), "json": rJSON}, false, nil
			},
		},
	}
}

// identifierCutFinalMember is raw, a JSON object, without its final member, which must be name:
// the bytes before the member's comma and those after its value, exactly as they are.
func identifierCutFinalMember(raw []byte, name string) ([]byte, error) {
	marker := []byte(`,"` + name + `":`)
	at := bytes.LastIndex(raw, marker)
	if at < 0 {
		return nil, fmt.Errorf("no %s member", name)
	}
	dec := json.NewDecoder(bytes.NewReader(raw[at+len(marker):]))
	var member json.RawMessage
	if err := dec.Decode(&member); err != nil {
		return nil, fmt.Errorf("%s member: %w", name, err)
	}
	end := at + len(marker) + int(dec.InputOffset())
	if rest := string(raw[end:]); rest != "}" && rest != "}\n" {
		return nil, fmt.Errorf("%s is not the final member", name)
	}
	return append(slices.Clone(raw[:at]), raw[end:]...), nil
}

// identifierJSONAt reads the value at a comparator path ("$", ".member", "[index]").
func identifierJSONAt(root any, path string) (any, bool) {
	rest, ok := strings.CutPrefix(path, "$")
	if !ok {
		return nil, false
	}
	cur := root
	for rest != "" {
		switch rest[0] {
		case '.':
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			obj, isObj := cur.(map[string]any)
			if !isObj {
				return nil, false
			}
			v, has := obj[rest[:end]]
			if !has {
				return nil, false
			}
			cur, rest = v, rest[end:]
		case '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, false
			}
			i, err := strconv.Atoi(rest[1:end])
			arr, isArr := cur.([]any)
			if err != nil || !isArr || i < 0 || i >= len(arr) {
				return nil, false
			}
			cur, rest = arr[i], rest[end+1:]
		default:
			return nil, false
		}
	}
	return cur, true
}

type identifierEffectCaptureFailure struct {
	Area        string `json:"area"`
	Side        string `json:"side,omitempty"`
	Stage       string `json:"stage"`
	ErrorSHA256 string `json:"error_sha256"`
	// right is whether Side is the comparison's right side, since an R4 observation can name its
	// sides by roles of its own.
	right bool
}

// identifierNotCollected is the stage of a dimension the harness never collects, such as the
// calls of a stand-in a stack runs without: no capture of it failed.
const identifierNotCollected = "not-collected"

type identifierRequestEffectDelta struct {
	Tables  map[string][]r4TableRow
	Probes  map[string]int64
	Calls   map[string][]map[string]any
	Failure *identifierEffectCaptureFailure
	// FailureError is the failed capture's error text, which Failure and every report name only by
	// its digest, since the text can hold an identifier; only the private evidence store writes a
	// delta (recordComparison), so the cause of a failure is read there.
	FailureError string
	// Window runs from the before snapshot to the after snapshot: every value the request had its
	// stack write or send falls inside it, on that stack's clock.
	Window identifierTimeWindow
	// StreamHead is the notification stream's last sequence at the before snapshot.
	StreamHead int64
	// Endpoints is, by call log, the host this stack's own stand-in answers that log's calls on.
	Endpoints map[string]string
	// BuildCommit and BuiltCommit are the /healthz commit of the stack an R4 window read the delta
	// on and the commit the harness built that stack's binary from, which the window's answer
	// carries as a role stack's answer does (identifierObservedAnswer.BuildCommit, BuiltCommit).
	BuildCommit, BuiltCommit string `json:"-"`
	// RenderStamps is, by artifact_versions row key and image ("before", "after"), the xmin text of
	// the head doc_updates row the image's doc_update_row names, as the snapshot that read the
	// image read it (identifierEffectSnapshot.RenderStamps).
	RenderStamps map[string]map[string]string
	// Transactions is the database's transaction snapshots at the window's two ends, which each
	// transaction id or snapshot a row holds is held to (identifierXactWindow).
	Transactions identifierXactWindow
	// FillTokens is, by image ("before", "after"), the token of the keyword fill's cursor row
	// (search_text_versions_fill.token) as the snapshot that read the image read it
	// (identifierEffectSnapshot.FillToken), which each search_text_versions_spec row is held to.
	FillTokens map[string]string
	// ReadHolds and PriorReadHolds are, by project, each hand-back of a state message holding the
	// project's owed read that the stack's own Dispatch log names inside the window and before it
	// (identifierReadHoldsOf), which each legion_event_cursors read holder is held to
	// (bindReadHold).
	ReadHolds, PriorReadHolds map[string][]identifierReadHold
	// SignInRefreshes is the email of each people row whose change on this side holds a sign-in
	// refresh that passed this side's check (identifierSignInRefreshesOf), whose refresh columns the
	// comparison leaves out (leaveOutSignInRefreshes).
	SignInRefreshes []string
	// SourceTimes is, by source column and row as both sides name the row
	// ("issues.created_at[key=K-1]"), each time an R4 window's last snapshot read that a writer
	// copies into a row the window wrote (r4WindowSourceTimes): a case binds the two sides' times of
	// one source as found before the window (r4BindWindows).
	SourceTimes map[string]time.Time
	// OwnerSeqs is, by the owner an events row the window wrote names (identifierEventOwner), the
	// owner's last_seq as the window's after snapshot holds it or read beside it
	// (identifierEffectSnapshot.OwnerSeqs), which the row's owed_seq is held to (judgeOwedSeqs).
	OwnerSeqs map[string]int64
	// DeliveryChangesSeqBefore is the highest delivery_changes.seq the snapshot before the window
	// held, which each change row a window judged on its own logs must pass
	// (identifierDeliveryChangesOwn).
	DeliveryChangesSeqBefore int64 `json:",omitempty"`
	// Launched is how many Dispatch processes the stack launched inside an R4 window, each named by
	// its own registration line (identifierWindowProcesses), whose start the window's calls may
	// hold (identifierStartReadingApart).
	Launched int `json:",omitempty"`
	// EffectConfig is how the stack this delta was read on signs the calls it sends, and the calls
	// its request makes at once, for a comparison whose own configuration names neither: an R4
	// window's (r4WindowFronts), whose case configures no answer's effects. A comparison takes it
	// only where both sides' deltas carry the same (identifierDeltaEffectConfig).
	EffectConfig *identifierEffectConfig `json:"-"`
	// Settings is, by name, each setting of identifierWindowSettings that the stack's Dispatch
	// process ran with, where the case recorded them (r4PreparedWindowSettings, and every request
	// capture's finishInventoryEffectCapture): a value a row or a call derives from one binds through
	// its own side's, and only where both sides carry them.
	Settings map[string]string `json:"-"`
}

func identifierFailedEffects(stage string, err error) *identifierRequestEffectDelta {
	return &identifierRequestEffectDelta{Failure: &identifierEffectCaptureFailure{
		Area: "effects", Stage: stage, ErrorSHA256: sha256HexString(err.Error()),
	}, FailureError: err.Error()}
}

func identifierRequestEffectsObserved(d *identifierRequestEffectDelta) bool {
	return d != nil && d.Failure == nil && d.Tables != nil && d.Probes != nil && d.Calls != nil
}

// Only changed rows survive collection. Table digests never establish cross-build equality.
// Snapshot closures and unchanged rows are not referenced by the returned delta.
func identifierRequestEffectsDelta(before, after identifierEffectSnapshot) (*identifierRequestEffectDelta, error) {
	d := &identifierRequestEffectDelta{
		Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
		Window: identifierTimeWindow{Start: before.At, End: after.At}, StreamHead: before.Probes["nats_stream_head"],
		Transactions: identifierXactWindow{Before: before.XactEnd, After: after.XactStart},
		FillTokens:   map[string]string{"before": before.FillToken, "after": after.FillToken},
	}
	for _, row := range before.Rows["delivery_changes"].Rows {
		if seq, err := strconv.ParseInt(string(row["seq"]), 10, 64); err == nil && seq > d.DeliveryChangesSeqBefore {
			d.DeliveryChangesSeqBefore = seq
		}
	}
	for _, table := range sortedMapKeys(before.Rows, after.Rows) {
		l, r := before.Rows[table], after.Rows[table]
		d.Tables[table] = []r4TableRow{}
		pk := l.PrimaryKey
		if len(pk) == 0 {
			pk = r.PrimaryKey
		}
		for _, key := range sortedMapKeys(l.Rows, r.Rows) {
			old, oldOK := l.Rows[key]
			next, nextOK := r.Rows[key]
			equal := oldOK == nextOK && len(old) == len(next)
			for col, value := range old {
				if !bytes.Equal(value, next[col]) {
					equal = false
					break
				}
			}
			if equal {
				continue
			}
			columns := map[string]any{}
			operation := "changed"
			if !oldOK {
				operation = "added"
			} else if !nextOK {
				operation = "deleted"
			}
			columns["operation"] = operation
			for _, side := range []struct {
				name string
				row  map[string]json.RawMessage
				has  bool
			}{{"before", old, oldOK}, {"after", next, nextOK}} {
				if !side.has {
					continue
				}
				decoded := make(map[string]any, len(side.row))
				for col, raw := range side.row {
					value, err := decodeStrictJSON(raw)
					if err != nil {
						return nil, fmt.Errorf("decode effect column %s.%s: %w", table, col, err)
					}
					if table == "request_keys" && col == "response" {
						if text, ok := value.(string); ok && strings.HasPrefix(text, `\x`) {
							body, err := hex.DecodeString(text[2:])
							if err != nil {
								return nil, fmt.Errorf("decode request_keys.response bytea: %w", err)
							}
							value = identifierEffectPayload(body)
						}
					}
					decoded[col] = value
				}
				columns[side.name] = decoded
			}
			keyRow := next
			if !nextOK {
				keyRow = old
			}
			var parts []string
			for _, col := range pk {
				value, err := decodeStrictJSON(keyRow[col])
				if err != nil {
					return nil, fmt.Errorf("decode effect primary key %s.%s: %w", table, col, err)
				}
				parts = append(parts, fmt.Sprintf("%s=%v", col, value))
			}
			rowKey := key
			if len(parts) > 0 {
				rowKey = strings.Join(parts, ",")
			}
			d.Tables[table] = append(d.Tables[table], r4TableRow{Key: rowKey, Columns: columns})
			if table == "artifact_versions" {
				for _, side := range []struct {
					image string
					snap  identifierEffectSnapshot
					has   bool
				}{{"before", before, oldOK}, {"after", after, nextOK}} {
					if stamp, ok := side.snap.RenderStamps[key]; ok && side.has {
						if d.RenderStamps == nil {
							d.RenderStamps = map[string]map[string]string{}
						}
						if d.RenderStamps[rowKey] == nil {
							d.RenderStamps[rowKey] = map[string]string{}
						}
						d.RenderStamps[rowKey][side.image] = stamp
					}
				}
			}
		}
	}
	d.OwnerSeqs = identifierOwnerSeqs(d.Tables["events"], after)
	for _, name := range sortedMapKeys(before.Probes, after.Probes) {
		old, lok := before.Probes[name]
		next, rok := after.Probes[name]
		if !lok || !rok || next < old {
			return nil, fmt.Errorf("effect counter %s unavailable or went backwards", name)
		}
		d.Probes[name] = next - old
	}
	for _, name := range sortedMapKeys(before.Calls, after.Calls) {
		l, r := before.Calls[name], after.Calls[name]
		if len(r) < len(l) {
			return nil, fmt.Errorf("effect call log %s went backwards", name)
		}
		d.Calls[name] = slices.Clone(r[len(l):])
	}
	start, end := before.Probes["nats_stream_head"], after.Probes["nats_stream_head"]
	if after.StreamMessageAt != nil {
		d.Calls["nats"] = []map[string]any{}
		for seq := start + 1; seq <= end; seq++ {
			message, err := after.StreamMessageAt(uint64(seq))
			if err != nil {
				return nil, fmt.Errorf("read NATS effect message: %w", err)
			}
			d.Calls["nats"] = append(d.Calls["nats"], message)
		}
	} else if end > start {
		return nil, fmt.Errorf("NATS message reader unavailable")
	}
	return d, nil
}

// identifierEffectPlace is where an effect value was read: a call the request made its stack send,
// or a column of a row as the request found it (before) or left it (after).
type identifierEffectPlace int

const (
	identifierEffectSent identifierEffectPlace = iota
	identifierEffectBefore
	identifierEffectAfter
)

// identifierEffectEpochMillis names the members of a notification envelope and of a wake report
// that hold a time as milliseconds since the epoch, sampled by their producer as it sends:
// contracts.Envelope's issued_at (contracts.NowMillis) and wakeReport's at
// (cmd/listener/wake.go).
var identifierEffectEpochMillis = map[string]bool{"issued_at": true, "at": true}

// identifierEffectContext binds each value of one comparison's request effects to its own side's
// source, never to the other side's: a pair the case's bindings hold, the row the request stored
// it in (pairRows), the side's capture window, notification stream head and stand-in endpoints,
// the issuer key or secret that signed a credential, and what the side's own answer carries: its
// operation window, its build and the request it sent.
type identifierEffectContext struct {
	cfg              identifierComparisonConfig
	binder           *identifierIDBinder
	left, right      *identifierRequestEffectDelta
	lAnswer, rAnswer identifierObservedAnswer
	// lCalls and rCalls are each side's call logs as compared: a call a list v1 rule took out of a
	// log (identifierInterestReads) is in none.
	lCalls, rCalls map[string][]map[string]any
	// priors is, for each side (left first) and by table and row key, the image before the window of
	// a row whose comparison does not hold it (identifierCounterChange).
	priors [2]map[string]map[string]any
	// call is the pair of calls being compared, which an effect-call permission names; copied is,
	// while a JSON text of that pair is compared, each (member, B value, H value) the permissions of
	// the pair verified (r4Copies).
	call   identifierEffectCallPair
	copied [][3]string
	// sources is each side's notifications' sources, left first (assignPublishes), and publishes their
	// positions (publishOrders), read the first time the stream positions of a pair of notifications
	// differ.
	sources   [2][]string
	publishes *[2]map[int64]identifierPublishPosition
	// announced is, by the path of a pair of server.started notifications, the envelope of its own
	// announcement row each side's window published (bindAnnouncement).
	announced map[string]*identifierAnnouncementPair
}

// identifierEffectCallPair is one pair of compared calls: the log, the left call's index, and the
// two calls.
type identifierEffectCallPair struct {
	log   string
	index int
	l, r  map[string]any
}

func (c *identifierEffectContext) windows() (identifierTimeWindow, identifierTimeWindow, bool) {
	l, r := c.left.Window, c.right.Window
	return l, r, !l.Start.IsZero() && !l.End.IsZero() && !r.Start.IsZero() && !r.End.IsZero()
}

// before is the image before the window of the row key of table on one side: the row's own, or
// where its comparison does not hold it, the image priors keeps.
func (c *identifierEffectContext) before(left bool, table, key string, image map[string]any) map[string]any {
	if image != nil {
		return image
	}
	side := 1
	if left {
		side = 0
	}
	return c.priors[side][table+"\x00"+key]
}

// bind declares how the differing value at path binds: in ids where a pair the binder holds or a
// string carrying only such pairs explains it, and in times where a time, epoch milliseconds, a
// signed credential, a nested JSON text or the answer's own judgement of a stored attempt member
// (ownAttempt) does. member is the JSON member the value sits under, label the table column it is
// stored in, and lPrev and rPrev the column as the request found it on each side, for a value read
// after the request. A value nothing binds is left for the comparison to compare exactly.
func (c *identifierEffectContext) bind(path, member, label string, l, r, lPrev, rPrev any, place identifierEffectPlace, ids map[string]string, times map[string]identifierTimestampBinding) {
	if binding, ok := c.ownAttempt(path, l, r); ok {
		times[path] = binding
		return
	}
	ls, lScalar := jsonScalarString(l)
	rs, rScalar := jsonScalarString(r)
	if lScalar && rScalar {
		if binding, ok := c.announcedMember(path, member); ok {
			times[path] = binding
			return
		}
		if jsonEqualExact(l, r) {
			return
		}
		if identifierYjsColumns[label] {
			times[path] = identifierTimestampBinding{Derived: c.yjsUpdate}
			return
		}
		if source, ok := c.binder.match(ls, rs); ok {
			ids[path] = source
			return
		}
		if table, _, stored := strings.Cut(label, "."); stored {
			if right, kind, ok := c.binder.keyPairFor(table, member, ls); ok && right == rs {
				ids[path] = kind
				return
			}
		}
		if binding, ok := c.timeBinding(label, l, r, lPrev, rPrev, place); ok {
			times[path] = binding
			return
		}
		_, lNumber := l.(json.Number)
		_, rNumber := r.(json.Number)
		if lNumber && rNumber {
			if place == identifierEffectSent && identifierEffectEpochMillis[member] {
				times[path] = identifierTimestampBinding{Derived: c.epochMillis}
			}
			return
		}
		if lNumber || rNumber {
			return
		}
		if identifierJWTPair(ls, rs) {
			times[path] = identifierTimestampBinding{Derived: c.signedToken}
			return
		}
		if sources, ok := identifierEmbeddedBoundIDs(ls, rs, c.binder); ok {
			ids[path] = "carries " + strings.Join(sources, "+")
			return
		}
		if identifierNestedJSON(ls) && identifierNestedJSON(rs) {
			times[path] = identifierTimestampBinding{Derived: c.nestedJSON}
		}
		return
	}
	switch lv := l.(type) {
	case map[string]any:
		rv, ok := r.(map[string]any)
		if !ok {
			return
		}
		lp, _ := lPrev.(map[string]any)
		rp, _ := rPrev.(map[string]any)
		for key, child := range lv {
			if rc, has := rv[key]; has {
				c.bind(path+"."+key, key, label, child, rc, lp[key], rp[key], place, ids, times)
			}
		}
	case []any:
		rv, ok := r.([]any)
		if !ok {
			return
		}
		lp, _ := lPrev.([]any)
		rp, _ := rPrev.([]any)
		for i := 0; i < len(lv) && i < len(rv); i++ {
			var lpi, rpi any
			if i < len(lp) {
				lpi = lp[i]
			}
			if i < len(rp) {
				rpi = rp[i]
			}
			c.bind(fmt.Sprintf("%s[%d]", path, i), member, label, lv[i], rv[i], lpi, rpi, place, ids, times)
		}
	}
}

// ownAttempt binds a member of a stored write answer, the response a request_keys row keeps, where
// the answer comparison bound the same values at the same place by each side's own delivery row
// (identifierOwnDeliveryConfig): a keyed write stores the answer it wrote, so its copy holds the
// state the answer read.
func (c *identifierEffectContext) ownAttempt(path string, l, r any) (identifierTimestampBinding, bool) {
	for _, own := range c.cfg.ownAttempts {
		if strings.HasSuffix(path, ".response.json."+own.At) && fmt.Sprint(l) == own.Left && fmt.Sprint(r) == own.Right {
			return identifierTimestampBinding{Derived: identifierOwnAttemptBinding(nil)}, true
		}
	}
	return identifierTimestampBinding{}, false
}

// ownAttemptToken reports whether two differing tokens of a stored answer's bytes, under member,
// are values the answer comparison bound by each side's own delivery row (ownAttempt).
func (c *identifierEffectContext) ownAttemptToken(member string, l, r any) bool {
	return slices.ContainsFunc(c.cfg.ownAttempts, func(own identifierOwnAttemptValue) bool {
		return own.Member == member && fmt.Sprint(l) == own.Left && fmt.Sprint(r) == own.Right
	})
}

// timeBinding binds two RFC 3339 times: to the answer's own binding of that time where the answer
// comparison bound exactly these two; as each side's stored value where the request found the
// row holding it, before the request or unchanged by it; and otherwise to each side's capture
// window, as a value its own request wrote or sent. A side with no capture window binds no time.
func (c *identifierEffectContext) timeBinding(label string, l, r, lPrev, rPrev any, place identifierEffectPlace) (identifierTimestampBinding, bool) {
	ls, lok := l.(string)
	rs, rok := r.(string)
	if !lok || !rok {
		return identifierTimestampBinding{}, false
	}
	lt, le := time.Parse(time.RFC3339Nano, ls)
	rt, re := time.Parse(time.RFC3339Nano, rs)
	if le != nil || re != nil {
		return identifierTimestampBinding{}, false
	}
	for _, binding := range c.cfg.TimestampPaths {
		if !binding.LeftExpected.IsZero() && !binding.RightExpected.IsZero() && lt.Equal(binding.LeftExpected) && rt.Equal(binding.RightExpected) {
			return binding, true
		}
	}
	stored := place == identifierEffectBefore ||
		place == identifierEffectAfter && lPrev != nil && rPrev != nil && jsonEqualExact(l, lPrev) && jsonEqualExact(r, rPrev)
	if stored {
		return identifierTimestampBinding{SourceColumn: label + " (as the request found it)", LeftExpected: lt, RightExpected: rt, Preexisting: true}, true
	}
	if _, _, ok := c.windows(); !ok {
		return identifierTimestampBinding{}, false
	}
	source := label
	if source == "" {
		source = "capture window"
	}
	return identifierTimestampBinding{SourceColumn: source}, true
}

// identifierRowDays names, by table, a date column the writer fills with the UTC date of a time
// column of the same row: store.RecordDefineUse writes word_questions.day as
// (written_at at time zone 'UTC')::date (internal/dispatch/store/word_questions.go:68).
var identifierRowDays = map[string]struct{ day, at string }{"word_questions": {"day", "written_at"}}

// identifierRowDayOwn reports whether image's day column is the UTC date of its own time column.
func identifierRowDayOwn(image map[string]any, day, at string) bool {
	d, _ := image[day].(string)
	ts, _ := image[at].(string)
	t, err := time.Parse(time.RFC3339Nano, ts)
	return err == nil && d == t.UTC().Format(time.DateOnly)
}

// identifierOwnRowDay binds each side's day column, equal on both sides or not, only where it is
// the UTC date of the same image's own time column (identifierRowDays); the time binds by the clock
// rule at its own path.
func identifierOwnRowDay(lImage, rImage map[string]any, day, at string) func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	return func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		if identifierRowDayOwn(lImage, day, at) && identifierRowDayOwn(rImage, day, at) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "row-derived", Source: "UTC date of the row's own " + at})
			return
		}
		res.differ(path+" is not the UTC date of its own row's "+at, identifierGeneratedFact("row-derived", path, "day is not the UTC date of its own row's time", left, right))
	}
}

// identifierRenderStampOwn reports whether image's doc_update_row is stamp, the xmin of the head
// doc_updates row its side's snapshot read beside the image (docs.RenderStampValues): the column
// is that row's writing transaction, a value of each side's own database, not a serial.
func identifierRenderStampOwn(image map[string]any, stamp string) bool {
	v, _ := image["doc_update_row"].(string)
	return stamp != "" && v == stamp
}

// identifierFillTokenOwn reports whether image's fill_token is token, the keyword fill's cursor
// row's token as the snapshot that read the image read it: a mark carries the token of the cursor
// row the fill pass wrote it under (store/migrations/20261202072449_search_text_versions_spec.up.sql:
// 39-40, textversions/specvectors.go), each side's own, so every mark of one cursor shares it.
func identifierFillTokenOwn(image map[string]any, token string) bool {
	v, _ := image["fill_token"].(string)
	return token != "" && v == token
}

// identifierHeldLine is legion intake's heldLine, logged each time a state message goes back to
// the stream holding its project's owed whole read, naming the message's stream sequence as
// streamSeq and which of the hold's hand-backs it is as handBack (internal/dispatch/legion/
// intake.go:169, :609-610 at W, :170, :610-611 at B and H). The intake records the same two values as
// legion_event_cursors.read_holder and read_holds in the transaction before it (legion/cursor.go
// owe).
const identifierHeldLine = "legion intake: a state message goes back to the stream until its project's owed whole read is due"

// identifierReadHold is one hand-back identifierHeldLine names.
type identifierReadHold struct {
	StreamSeq int64
	HandBack  int
}

// identifierReadHoldsOf reads, by project, each hand-back a Dispatch process's log names
// (identifierHeldLine).
func identifierReadHoldsOf(output string) map[string][]identifierReadHold {
	holds := map[string][]identifierReadHold{}
	for line := range strings.Lines(output) {
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil || parts[2] != identifierHeldLine {
			continue
		}
		attrs := map[string]string{}
		for _, attr := range identifierProcessLogAttr.FindAllStringSubmatch(parts[3], -1) {
			attrs[attr[1]] = strings.Trim(attr[2], `"`)
		}
		seq, seqErr := strconv.ParseInt(attrs["streamSeq"], 10, 64)
		back, backErr := strconv.Atoi(attrs["handBack"])
		if seqErr == nil && backErr == nil {
			holds[attrs["project"]] = append(holds[attrs["project"]], identifierReadHold{StreamSeq: seq, HandBack: back})
		}
	}
	return holds
}

// bindReadHold binds legion_event_cursors.read_holder and read_holds of a paired row to each side's
// own intake, never across sides: the holder is a stream sequence of the side's own notification
// stream. In each image a row holds a read on both sides or on neither. On each side no holder
// holds 0; a holder and count before the window must be a hand-back the side's own Dispatch log
// names for the row's project before the window (PriorReadHolds); after it, the row's holder and
// count before the window, or a hand-back that log names inside the window (ReadHolds).
func (c *identifierEffectContext) bindReadHold(root, table string, lBefore, rBefore, lAfter, rAfter map[string]any, times map[string]identifierTimestampBinding) {
	if table != "legion_event_cursors" {
		return
	}
	named := func(holds map[string][]identifierReadHold, image map[string]any) bool {
		project, _ := image["project"].(string)
		seq, seqErr := strconv.ParseInt(fmt.Sprint(image["read_holder"]), 10, 64)
		back, backErr := strconv.Atoi(fmt.Sprint(image["read_holds"]))
		return seqErr == nil && backErr == nil && slices.Contains(holds[project], identifierReadHold{StreamSeq: seq, HandBack: back})
	}
	own := func(d *identifierRequestEffectDelta, before, image map[string]any, after bool) bool {
		if image["read_holder"] == nil {
			return jsonEqualExact(image["read_holds"], json.Number("0"))
		}
		if !after {
			return named(d.PriorReadHolds, image)
		}
		if before != nil && jsonEqualExact(before["read_holder"], image["read_holder"]) && jsonEqualExact(before["read_holds"], image["read_holds"]) {
			return true
		}
		return named(d.ReadHolds, image)
	}
	for _, image := range []struct {
		name  string
		l, r  map[string]any
		after bool
	}{{"before", lBefore, rBefore, false}, {"after", lAfter, rAfter, true}} {
		if image.l == nil || image.r == nil {
			continue
		}
		bound := (image.l["read_holder"] == nil) == (image.r["read_holder"] == nil) &&
			own(c.left, lBefore, image.l, image.after) && own(c.right, rBefore, image.r, image.after)
		for _, col := range []string{"read_holder", "read_holds"} {
			times[root+"."+image.name+"."+col] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
				if bound {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "read-hold", Source: "each side's own intake hand-back, named by its own log"})
					return
				}
				res.differ(path+" is not a read hold its own side's log names", identifierGeneratedFact("read-hold", path, "read hold its own side's log does not name", left, right))
			}}
		}
	}
}

// identifierEffectDurations names the columns that hold a time the server measured between two
// samples of its own clock inside the request, the same at W, B and H: api duplicateGate's read_ms,
// the milliseconds from the near-copy gate's start to its read's end, truncated
// (internal/dispatch/api/duplicates.go:420-426, suggestions.go milliseconds), stored by
// writeNearCopyCheck (near_copy_checks.go:186); and a related check's keyword_ms, meaning_ms and
// total_ms (store/migrations/0139_related_checks.up.sql:50-52), its stages' and its own time on
// s.clock() (api/suggestions.go:394, :614-632 and :651-657 at B and H, :604-622 and :641-647 at W),
// which relatedCheckOf takes before the handler writes its answer (api/issue_create.go). A null
// stage time, a stage the check did not run, compares exactly.
var identifierEffectDurations = map[string]bool{
	"near_copy_checks.read_ms":  true,
	"related_checks.keyword_ms": true,
	"related_checks.meaning_ms": true,
	"related_checks.total_ms":   true,
}

// identifierDurationInside reports whether v is a whole number of milliseconds from 0 to the length
// of win, the answer's operation window: the harness's two readings of the clock the Dispatch
// process reads, just before it writes the request and just after it reads the whole answer
// (sendBuiltWitnessed), widened by identifierWindowMargin. The server's two samples fall between
// them, so their distance is no longer than win.
func identifierDurationInside(v any, win identifierTimeWindow) bool {
	n, ok := v.(json.Number)
	if !ok || win.Start.IsZero() || win.End.IsZero() {
		return false
	}
	ms, err := strconv.ParseInt(n.String(), 10, 64)
	return err == nil && ms >= 0 && ms <= win.End.Sub(win.Start).Milliseconds()
}

// identifierCounterColumns names, by table, the columns a writer increments from the value it finds
// rather than sets: a request's write moves them by an amount, and their value before it is each
// side's own history (B stores forms H refuses). The writers are the same lines at W 6cece6d2, B
// b8d58194 and H unless noted:
//   - search_coverage_counts.items: foldDeltas adds the folded deltas (embedqueue/counts.go:121);
//   - search_term_totals.items: the queue pass adds the items it counts (api/related_terms.go:251);
//   - search_term_stats.ndoc: the queue pass writes the stored ndoc plus the change
//     (api/related_terms.go:235);
//   - projects.next_number: an issue create adds one (api/issue_create.go:535 at W, :516 at B,
//     :519 at H);
//   - comment_watermarks.seq: comment_watermark_bump adds one
//     (store/migrations/20261106020619_comment_watermarks.up.sql:48, :52);
//   - user_threads.version: a reply adds one
//     (store/migrations/20261105093501_user_threads_record_dismissed.up.sql:70);
//   - embeddings.attempt_count and confirmed_failures: a retry adds one to the row's attempts and
//     to its confirmed failures (embedqueue/queue.go:887, :853-855 at W, :914, :880-882 at B and H)
//     and writes both (:869 at W, :896 at B and H).
var identifierCounterColumns = map[string][]string{
	"search_coverage_counts": {"items"},
	"search_term_totals":     {"items"},
	"search_term_stats":      {"ndoc"},
	"projects":               {"next_number"},
	"comment_watermarks":     {"seq"},
	"user_threads":           {"version"},
	"embeddings":             {"attempt_count", "confirmed_failures"},
}

// identifierCounterChange is row, a row of a table with counter columns (cols) that a window
// wrote, as the comparison reads it: a row the window added or changed is written, and holds its
// image after the window with each counter as its change in the window, an added row counting from
// zero; a deleted row holds its image before the window with each counter as its change to zero.
// Every other column keeps its value. The image before the window is each side's own history, so
// it is not compared; prior is that image, which the bindings still read to tell a value the
// request found from one it wrote (identifierEffectContext.priors). A counter that is not a whole
// number stays as it is, compared by value.
func identifierCounterChange(row r4TableRow, cols []string) (changed r4TableRow, prior map[string]any) {
	before, _ := row.Columns["before"].(map[string]any)
	after, _ := row.Columns["after"].(map[string]any)
	operation, image, from := "written", maps.Clone(after), before
	if after == nil {
		operation, image, from = "deleted", maps.Clone(before), nil
	}
	for _, col := range cols {
		now, err := strconv.ParseInt(fmt.Sprint(image[col]), 10, 64)
		if err != nil {
			continue
		}
		was := int64(0)
		if from != nil {
			if was, err = strconv.ParseInt(fmt.Sprint(from[col]), 10, 64); err != nil {
				continue
			}
		}
		if after == nil {
			now, was = 0, now
		}
		image[col] = json.Number(strconv.FormatInt(now-was, 10))
	}
	columns := map[string]any{"operation": operation}
	if after == nil {
		columns["before"] = image
	} else {
		columns["after"] = image
	}
	return r4TableRow{Key: row.Key, Columns: columns}, before
}

// identifierXidColumns names, by table and column, the columns that hold a value of the database's
// own transaction counter, the same at W, B and H: question_document_revisions.xid,
// question_owner_revisions.xid, question_project_revisions.xid and question_version_revisions.xid
// (store/migrations/20261203165018_question_map_revisions.up.sql:126, :134, :143, :151,
// pg_current_xact_id()), search_term_queue.xid (20261101182508_search_term_queue.up.sql:26), and
// search_term_totals.snapshot, the pg_current_snapshot() the queue pass took
// (api/related_terms.go:205, :254, :270, :284).
var identifierXidColumns = map[string]identifierXactKind{
	"question_document_revisions.xid": identifierXactID,
	"question_owner_revisions.xid":    identifierXactID,
	"question_project_revisions.xid":  identifierXactID,
	"question_version_revisions.xid":  identifierXactID,
	"search_term_queue.xid":           identifierXactID,
	"search_term_totals.snapshot":     identifierXactSnapshotKind,
}

// identifierXactKind is the kind of transaction value a column holds: one transaction id (xid8, or
// an xid of the current epoch), or a pg_snapshot.
type identifierXactKind int

const (
	identifierXactID identifierXactKind = iota
	identifierXactSnapshotKind
)

// identifierXactSnapshot is a pg_snapshot: xmin:xmax:xip, the oldest transaction still running,
// the first not yet started, and those between them still running.
type identifierXactSnapshot struct {
	xmin, xmax uint64
	xip        []uint64
}

func identifierParseXactSnapshot(s string) (identifierXactSnapshot, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return identifierXactSnapshot{}, false
	}
	xmin, err1 := strconv.ParseUint(parts[0], 10, 64)
	xmax, err2 := strconv.ParseUint(parts[1], 10, 64)
	if err1 != nil || err2 != nil || xmin > xmax {
		return identifierXactSnapshot{}, false
	}
	snap := identifierXactSnapshot{xmin: xmin, xmax: xmax}
	for _, part := range strings.Split(parts[2], ",") {
		if part == "" {
			continue
		}
		xip, err := strconv.ParseUint(part, 10, 64)
		if err != nil || xip < xmin || xip >= xmax {
			return identifierXactSnapshot{}, false
		}
		snap.xip = append(snap.xip, xip)
	}
	return snap, true
}

// identifierXactWindow is one side's transaction snapshots around a request: Before as its before
// snapshot ended, After as its after snapshot began. A transaction the window ran started after
// Before (at or past its xmax) and committed before After (below its xmax, and not running in it);
// a transaction the request found committed before Before.
type identifierXactWindow struct {
	Before, After string
}

func (w identifierXactWindow) bounds() (before, after identifierXactSnapshot, ok bool) {
	before, bok := identifierParseXactSnapshot(w.Before)
	after, aok := identifierParseXactSnapshot(w.After)
	return before, after, bok && aok && before.xmax <= after.xmax
}

// xidOwn reports whether x is a transaction id of this side's database at its place: one its
// window ran, or with found one committed before the window.
func (w identifierXactWindow) xidOwn(x uint64, found bool) bool {
	before, after, ok := w.bounds()
	if !ok {
		return false
	}
	if found {
		return x < before.xmax && !slices.Contains(before.xip, x)
	}
	return x >= before.xmax && x < after.xmax && !slices.Contains(after.xip, x)
}

// xid32Own is xidOwn for an xid, the low 32 bits of a transaction id, read in the epoch both ends
// of the window share; a window that crosses an epoch holds none.
func (w identifierXactWindow) xid32Own(x uint64, found bool) bool {
	before, after, ok := w.bounds()
	if !ok || x > 0xffffffff || before.xmax>>32 != after.xmax>>32 {
		return false
	}
	return w.xidOwn(before.xmax>>32<<32|x, found)
}

// snapshotOwn reports whether s is a snapshot this side's database took at its place: within the
// window, at or after Before and no later than After in both its xmin and its xmax, which never
// move back; with found, no later than Before.
func (w identifierXactWindow) snapshotOwn(s identifierXactSnapshot, found bool) bool {
	before, after, ok := w.bounds()
	if !ok {
		return false
	}
	if found {
		return s.xmin <= before.xmin && s.xmax <= before.xmax
	}
	return before.xmin <= s.xmin && s.xmin <= after.xmin && before.xmax <= s.xmax && s.xmax <= after.xmax
}

// identifierXactOwn reports whether v, a value of kind, is its side's own transaction value (w) at
// its place: found where the request found it, else written in the window.
func identifierXactOwn(w identifierXactWindow, kind identifierXactKind, v any, found bool) bool {
	s, ok := jsonScalarString(v)
	if !ok {
		return false
	}
	if kind == identifierXactSnapshotKind {
		snap, ok := identifierParseXactSnapshot(s)
		return ok && w.snapshotOwn(snap, found)
	}
	x, err := strconv.ParseUint(s, 10, 64)
	return err == nil && w.xidOwn(x, found)
}

// identifierEffectBuildColumns names the columns that hold the build of the process that wrote the
// row: writeNearCopyCheck stores the server's Deps.BuildCommit (near_copy_checks.go:186), and the
// Legion facts consumer stores its Deps.Build as issue_facts_computed.computed_build
// (internal/dispatch/legionfacts/consumer.go:870 at W, :973 at B and H), which the server gives as
// processBuild, the commit the build stamped into the binary (cmd/dispatch/build.go:37 at W, B and
// H; startup_late_background.go:34 at W, :41 at B and H). Each is the commit /healthz reports,
// which must be the commit the harness built for the stack (BuildCommit, BuiltCommit); a value is
// never compared across sides.
var identifierEffectBuildColumns = map[string]bool{
	"near_copy_checks.build_commit":       true,
	"issue_facts_computed.computed_build": true,
}

// epochMillis binds two epoch-millisecond times each inside its own side's capture window.
func (c *identifierEffectContext) epochMillis(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	lWin, rWin, ok := c.windows()
	inside := func(v any, win identifierTimeWindow) bool {
		n, isNumber := v.(json.Number)
		if !isNumber {
			return false
		}
		ms, err := n.Int64()
		at := time.UnixMilli(ms)
		return err == nil && !at.Before(win.Start.Truncate(time.Millisecond)) && !at.After(win.End)
	}
	if ok && inside(left, lWin) && inside(right, rWin) {
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "timestamp", Source: "epoch milliseconds in the capture window"})
		return
	}
	res.differ(fmt.Sprintf("%s epoch milliseconds outside the capture window", path), identifierGeneratedFact("timestamp", path, "epoch milliseconds outside the capture window", left, right))
}

// signedToken binds two JSON Web Tokens by identifierSignedTokens.
func (c *identifierEffectContext) signedToken(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	ls, _ := left.(string)
	rs, _ := right.(string)
	lWin, rWin, _ := c.windows()
	if err := identifierSignedTokens(ls, rs, lWin, rWin, c.cfg.Effects.TokenKeys); err != nil {
		res.differ(fmt.Sprintf("%s signed credential: %v", path, err), identifierGeneratedFact("signed-credential", path, "signed credential differs outside its issue time", left, right))
		return
	}
	res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "signed-credential", Source: "issuer key and capture window"})
}

// nestedJSON compares two JSON texts a string carries token by token, binding each differing token
// as an effect value, or as the copy an effect-call permission of the pair verified (r4Copies). A
// text at a location an R4 permission names is held to that permission alone, as compareJSONValues
// holds every other value a permission names.
func (c *identifierEffectContext) nestedJSON(path string, left, right any, permit func(left, right any) error, res *identifierComparisonResult) {
	if permit != nil {
		if err := permit(left, right); err != nil {
			res.differ(fmt.Sprintf("%s failed its R4 rule: %v", path, err), identifierDifferenceFact{
				Kind: "r4-permission", Location: path, Detail: "failed its R4 rule", Left: identifierFactOf(left), Right: identifierFactOf(right),
			})
			return
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "r4-permission", Source: "the R4 rule of its location"})
		return
	}
	ls, _ := left.(string)
	rs, _ := right.(string)
	lWin, rWin, _ := c.windows()
	cfg := identifierComparisonConfig{Mode: c.cfg.Mode, IDBinder: c.binder, effect: c}
	outer := c.copied
	c.copied = c.r4Copies(ls, rs, res)
	equal := compareIdentifierRawJSON(path+".text", []byte(ls), []byte(rs), identifierObservedAnswer{Window: lWin}, identifierObservedAnswer{Window: rWin}, cfg, res)
	c.copied = outer
	if equal {
		return
	}
	res.differ(path+" nested JSON text differs outside verified value substitutions", identifierDifferenceFact{
		Kind: "raw-bytes", Location: path, Detail: "nested JSON text differs outside verified value substitutions",
		Left: identifierFactOf(ls), Right: identifierFactOf(rs),
	})
}

// r4Copies is each (member, B value, H value) an effect-call permission of the compared pair
// (c.call) lets the JSON texts ls and rs differ by, where they are the texts at the permission's
// path of the two calls, as a call's member or inside its raw bytes: the value at the permission's
// member on each side, which must equal that side's stored value the permission copies, and must
// change from B to H as the permission's kind and slot do. A permission that fails is a difference,
// and lets the texts differ by nothing.
func (c *identifierEffectContext) r4Copies(ls, rs string, res *identifierComparisonResult) [][3]string {
	var out [][3]string
	for _, cp := range c.cfg.r4EffectCopies {
		if cp.At.CallLog != c.call.log || cp.At.CallIndex != c.call.index {
			continue
		}
		lText, _ := identifierJSONPathValue(c.call.l, "$."+cp.At.Path)
		rText, _ := identifierJSONPathValue(c.call.r, "$."+cp.At.Path)
		if lText != any(ls) || rText != any(rs) {
			continue
		}
		at := identifierEffectCallPath(cp.At.CallLog, cp.At.CallIndex, cp.At.Path) + ":" + cp.At.Member
		var lv, rv any
		lDoc, lErr := decodeStrictJSON([]byte(ls))
		rDoc, rErr := decodeStrictJSON([]byte(rs))
		lStored, rStored, err := cp.Stored(c.binder)
		if lErr == nil && rErr == nil {
			lv, _ = identifierJSONPathValue(lDoc, cp.At.Member)
			rv, _ = identifierJSONPathValue(rDoc, cp.At.Member)
		}
		switch {
		case lErr != nil || rErr != nil:
			err = fmt.Errorf("the call's text is no JSON: left=%v right=%v", lErr, rErr)
		case err != nil:
		case !jsonEqualExact(lv, lStored):
			err = fmt.Errorf("the left value is not its side's stored value")
		case !jsonEqualExact(rv, rStored):
			err = fmt.Errorf("the right value is not its side's stored value")
		default:
			err = cp.Check(lv, rv)
		}
		if err != nil {
			res.differ(fmt.Sprintf("%s failed R4 rule %s: %v", at, cp.RuleID, err), identifierDifferenceFact{
				Kind: "r4-permission", Location: at, Detail: "failed R4 rule " + cp.RuleID, Left: identifierFactOf(lv), Right: identifierFactOf(rv),
			})
			continue
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "r4-copy", Source: cp.RuleID})
		lStr, _ := lv.(string)
		rStr, _ := rv.(string)
		out = append(out, [3]string{cp.At.Member[strings.LastIndexAny(cp.At.Member, ".[")+1:], lStr, rStr})
	}
	return out
}

func identifierNestedJSON(s string) bool {
	trimmed := strings.TrimSpace(s)
	return (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(s))
}

// identifierYjsColumns are the columns that hold a document as Yjs update bytes (V1 encoding, ygo
// VersionedPersistence: store/migrations/0001_init.up.sql), whose client ids each Dispatch
// process draws at random.
var identifierYjsColumns = map[string]bool{"doc_updates.update": true, "doc_snapshots.state": true, "doc_checkpoints.state": true}

// yjsUpdate binds two stored Yjs updates that are one edit up to their client ids
// (identifierYjsUpdatesBind), each string either side holds as a time, such as a suggestion
// comment's createdAt, binding by the clock rule as a time a nested JSON text holds does.
func (c *identifierEffectContext) yjsUpdate(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	ls, _ := left.(string)
	rs, _ := right.(string)
	lb, lok := identifierByteaHex(ls)
	rb, rok := identifierByteaHex(rs)
	lWin, rWin, _ := c.windows()
	var timeBindings []identifierBindingRecord
	times := func(i int, lt, rt string) bool {
		binding, ok := c.timeBinding("", lt, rt, nil, nil, identifierEffectSent)
		if !ok {
			return false
		}
		at := fmt.Sprintf("%s.string[%d]", path, i)
		check := identifierComparisonResult{}
		if binding.Derived != nil {
			binding.Derived(at, lt, rt, nil, &check)
		} else {
			compareTimestampValue(at, lt, rt, lWin, rWin, binding, &check)
		}
		timeBindings = append(timeBindings, check.Bindings...)
		return len(check.Differences) == 0
	}
	err := fmt.Errorf("not bytea text")
	if lok && rok {
		err = identifierYjsUpdatesBind(lb, rb, c.binder, times)
	}
	if err == nil {
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "yjs-update", Source: "client ids paired one to one, every other value equal"})
		res.Bindings = append(res.Bindings, timeBindings...)
		return
	}
	res.differ(fmt.Sprintf("%s Yjs update differs: %v", path, err), identifierGeneratedFact("yjs-update", path, "Yjs update differs outside its client ids", left, right))
}

// identifierByteaHex reads Postgres's hex text of a bytea value (row_to_json writes `\x` and two hex
// digits a byte).
func identifierByteaHex(s string) ([]byte, bool) {
	rest, ok := strings.CutPrefix(s, `\x`)
	if !ok {
		return nil, false
	}
	b, err := hex.DecodeString(rest)
	return b, err == nil
}

// identifierYjsToken is one value of a Yjs update, in the order the update holds it: a client id
// (kind 'c'), a string ('s'), or any other number or bytes ('n'), which compare exactly.
type identifierYjsToken struct {
	kind   byte
	value  string
	client uint64
}

// identifierYjsSection is the structs of one client a Yjs update holds, or the ranges of one
// client its delete set holds: the client and the tokens that follow it.
type identifierYjsSection struct {
	client uint64
	tokens []identifierYjsToken
}

type identifierYjsUpdate struct {
	structs, deletes []identifierYjsSection
}

type identifierYjsReader struct {
	b   []byte
	at  int
	err error
}

func (r *identifierYjsReader) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf("byte %d: "+format, append([]any{r.at}, args...)...)
	}
}

func (r *identifierYjsReader) byte() byte {
	if r.err != nil || r.at >= len(r.b) {
		r.fail("ends early")
		return 0
	}
	r.at++
	return r.b[r.at-1]
}

// uint reads lib0's variable-length unsigned integer, which holds at most 53 bits.
func (r *identifierYjsReader) uint() uint64 {
	var v uint64
	for shift := uint(0); r.err == nil; shift += 7 {
		if shift > 49 {
			r.fail("integer longer than 53 bits")
			return 0
		}
		b := r.byte()
		v |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return v
		}
	}
	return 0
}

// count reads a count of entries, each at least one byte long.
func (r *identifierYjsReader) count() uint64 {
	n := r.uint()
	if n > uint64(len(r.b)-r.at) {
		r.fail("count %d past the remaining %d bytes", n, len(r.b)-r.at)
		return 0
	}
	return n
}

// int reads lib0's variable-length signed integer: a sign bit and six bits in its first byte.
func (r *identifierYjsReader) int() string {
	b := r.byte()
	negative, v := b&0x40 != 0, uint64(b&0x3f)
	for shift := uint(6); b&0x80 != 0 && r.err == nil; shift += 7 {
		if shift > 48 {
			r.fail("integer longer than 55 bits")
			return ""
		}
		b = r.byte()
		v |= uint64(b&0x7f) << shift
	}
	if negative {
		return "-" + strconv.FormatUint(v, 10)
	}
	return strconv.FormatUint(v, 10)
}

func (r *identifierYjsReader) fixed(n int) []byte {
	if r.err != nil || n > len(r.b)-r.at {
		r.fail("ends early")
		return nil
	}
	r.at += n
	return r.b[r.at-n : r.at]
}

func (r *identifierYjsReader) bytes() []byte {
	n := r.uint()
	if n > uint64(len(r.b)-r.at) {
		r.fail("length %d past the remaining %d bytes", n, len(r.b)-r.at)
		return nil
	}
	return r.fixed(int(n))
}

func (s *identifierYjsSection) number(v uint64) {
	s.tokens = append(s.tokens, identifierYjsToken{kind: 'n', value: strconv.FormatUint(v, 10)})
}

func (s *identifierYjsSection) raw(b []byte) {
	s.tokens = append(s.tokens, identifierYjsToken{kind: 'n', value: hex.EncodeToString(b)})
}

func (s *identifierYjsSection) text(b []byte) {
	s.tokens = append(s.tokens, identifierYjsToken{kind: 's', value: string(b)})
}

func (s *identifierYjsSection) id(r *identifierYjsReader) {
	s.tokens = append(s.tokens, identifierYjsToken{kind: 'c', client: r.uint()})
	s.number(r.uint())
}

// identifierParseYjsUpdate reads a Yjs update in the V1 encoding (Yjs's writeStructs and
// writeDeleteSet; ygo crdt/update.go decodeItem, decodeContent and readDeleteSet), keeping each
// value it holds and marking which ones are client ids.
func identifierParseYjsUpdate(b []byte) (identifierYjsUpdate, error) {
	r := &identifierYjsReader{b: b}
	var u identifierYjsUpdate
	for range r.count() {
		structs := r.count()
		s := identifierYjsSection{client: r.uint()}
		s.number(r.uint())
		for range structs {
			if r.err != nil {
				break
			}
			identifierParseYjsStruct(r, &s)
		}
		u.structs = append(u.structs, s)
	}
	for range r.count() {
		d := identifierYjsSection{client: r.uint()}
		ranges := r.count()
		d.number(ranges)
		for range ranges {
			d.number(r.uint())
			d.number(r.uint())
		}
		u.deletes = append(u.deletes, d)
	}
	if r.err == nil && r.at != len(b) {
		r.fail("%d bytes follow the delete set", len(b)-r.at)
	}
	return u, r.err
}

func identifierParseYjsStruct(r *identifierYjsReader, s *identifierYjsSection) {
	info := r.byte()
	s.number(uint64(info))
	tag := info & 0x1f
	if tag == 0 || tag == 10 {
		s.number(r.uint())
		return
	}
	if info&0x80 != 0 {
		s.id(r)
	}
	if info&0x40 != 0 {
		s.id(r)
	}
	if info&0xc0 == 0 {
		parent := r.byte()
		s.number(uint64(parent))
		if parent == 1 {
			s.text(r.bytes())
		} else {
			s.id(r)
		}
		if info&0x20 != 0 {
			s.text(r.bytes())
		}
	}
	switch tag {
	case 1:
		s.number(r.uint())
	case 2:
		n := r.count()
		s.number(n)
		for range n {
			s.text(r.bytes())
		}
	case 3:
		s.raw(r.bytes())
	case 4, 5:
		s.text(r.bytes())
	case 6:
		s.text(r.bytes())
		s.text(r.bytes())
	case 7:
		ref := r.byte()
		s.number(uint64(ref))
		switch {
		case ref == 3 || ref == 5:
			s.text(r.bytes())
		case ref > 6:
			r.fail("unknown type ref %d", ref)
		}
	case 8:
		n := r.count()
		s.number(n)
		for range n {
			identifierParseYjsAny(r, s, 0)
		}
	case 9:
		s.text(r.bytes())
		identifierParseYjsAny(r, s, 0)
	case 11:
		s.id(r)
		s.number(r.uint())
	default:
		r.fail("unknown content tag %d", tag)
	}
}

// identifierParseYjsAny reads one lib0 Any value.
func identifierParseYjsAny(r *identifierYjsReader, s *identifierYjsSection, depth int) {
	if depth > 64 {
		r.fail("Any nested past 64 levels")
		return
	}
	tag := r.byte()
	s.number(uint64(tag))
	switch tag {
	case 120, 121, 126, 127:
	case 125:
		s.tokens = append(s.tokens, identifierYjsToken{kind: 'n', value: r.int()})
	case 124:
		s.raw(r.fixed(4))
	case 122, 123:
		s.raw(r.fixed(8))
	case 119:
		s.text(r.bytes())
	case 116:
		s.raw(r.bytes())
	case 117:
		n := r.count()
		s.number(n)
		for range n {
			identifierParseYjsAny(r, s, depth+1)
		}
	case 118:
		n := r.count()
		s.number(n)
		for range n {
			s.text(r.bytes())
			identifierParseYjsAny(r, s, depth+1)
		}
	default:
		r.fail("unknown Any tag %d", tag)
	}
}

// canonical is u's tokens with each client id written as the order in which u first names it,
// once u's sections are sorted by what they hold apart from client ids: an update lists its
// clients by descending id, so two updates of one edit made by clients of other ids list them in
// other orders. clients is each client id u names, in that order.
func (u identifierYjsUpdate) canonical() (clients []uint64, tokens []identifierYjsToken) {
	masked := func(s identifierYjsSection) string {
		var b strings.Builder
		for _, t := range s.tokens {
			b.WriteByte(t.kind)
			if t.kind != 'c' {
				b.WriteString(strconv.Quote(t.value))
			}
		}
		return b.String()
	}
	index := map[uint64]int{}
	name := func(client uint64) identifierYjsToken {
		i, ok := index[client]
		if !ok {
			i = len(clients)
			index[client] = i
			clients = append(clients, client)
		}
		return identifierYjsToken{kind: 'c', value: strconv.Itoa(i)}
	}
	for part, sections := range [][]identifierYjsSection{u.structs, u.deletes} {
		sorted := slices.Clone(sections)
		slices.SortStableFunc(sorted, func(a, b identifierYjsSection) int {
			ai, aok := index[a.client]
			bi, bok := index[b.client]
			switch {
			case aok && bok:
				return cmp.Compare(ai, bi)
			case aok != bok:
				if aok {
					return -1
				}
				return 1
			}
			return strings.Compare(masked(a), masked(b))
		})
		for _, s := range sorted {
			tokens = append(tokens, identifierYjsToken{kind: 'n', value: strconv.Itoa(part)}, name(s.client))
			for _, t := range s.tokens {
				if t.kind == 'c' {
					t = name(t.client)
				}
				tokens = append(tokens, t)
			}
		}
	}
	return clients, tokens
}

// identifierYjsUpdatesBind reports whether two Yjs updates are one edit up to their client ids,
// which each Dispatch process draws at random: each client id of l pairs with one of r, one to one
// and as binder already pairs it, every string is equal, a pair binder holds, a pair of block ids
// (identifierYjsBlockIDAt) or a pair bindString binds (nil binds none), and every other value is
// equal. It adds each client pair and each block id pair to binder, one to one with every pair it
// already holds.
func identifierYjsUpdatesBind(l, r []byte, binder *identifierIDBinder, bindString func(i int, l, r string) bool) error {
	lu, err := identifierParseYjsUpdate(l)
	if err != nil {
		return fmt.Errorf("left update: %w", err)
	}
	ru, err := identifierParseYjsUpdate(r)
	if err != nil {
		return fmt.Errorf("right update: %w", err)
	}
	lClients, lTokens := lu.canonical()
	rClients, rTokens := ru.canonical()
	if len(lClients) != len(rClients) || len(lTokens) != len(rTokens) {
		return fmt.Errorf("updates of %d and %d clients hold %d and %d values", len(lClients), len(rClients), len(lTokens), len(rTokens))
	}
	var blockIDs [][2]string
	for i := range lTokens {
		a, b := lTokens[i], rTokens[i]
		switch {
		case a.kind != b.kind:
			return fmt.Errorf("value %d is of two kinds", i)
		case a.value == b.value:
		case a.kind != 's':
			return fmt.Errorf("value %d differs", i)
		default:
			if _, ok := binder.match(a.value, b.value); ok {
				continue
			}
			if _, ok := identifierEmbeddedBoundIDs(a.value, b.value, binder); ok {
				continue
			}
			if identifierYjsBlockIDAt(lTokens, i) && identifierBlockIDPattern.MatchString(a.value) && identifierBlockIDPattern.MatchString(b.value) {
				blockIDs = append(blockIDs, [2]string{a.value, b.value})
				continue
			}
			if bindString == nil || !bindString(i, a.value, b.value) {
				return fmt.Errorf("string %d differs outside the pairs the binder holds", i)
			}
		}
	}
	probe := newIdentifierIDBinder()
	maps.Copy(probe.leftToRight, binder.leftToRight)
	maps.Copy(probe.rightToLeft, binder.rightToLeft)
	for i := range lClients {
		if err := probe.BindPair(identifierYjsClient(lClients[i]), identifierYjsClient(rClients[i]), "yjs client id"); err != nil {
			return fmt.Errorf("client ids: %w", err)
		}
	}
	for _, pair := range blockIDs {
		if err := probe.BindPair(pair[0], pair[1], "pmdoc blockId"); err != nil {
			return fmt.Errorf("block ids: %w", err)
		}
	}
	for i := range lClients {
		_ = binder.BindPair(identifierYjsClient(lClients[i]), identifierYjsClient(rClients[i]), "yjs client id")
	}
	for _, pair := range blockIDs {
		_ = binder.BindPair(pair[0], pair[1], "pmdoc blockId")
	}
	return nil
}

// identifierBlockIDPattern is a block id as pmdoc mints it, a version 4 UUID in its canonical text
// (pmdoc/block_ids.go:83, the same at W, B and H).
var identifierBlockIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// identifierYjsBlockIDAt reports whether the string token i of a canonical Yjs update is the value
// of an element's blockId attribute: an attribute item names its key as its parentSub, then holds
// one lib0 Any string (tag 119). pmdoc writes each element's attributes sorted by name
// (pmdoc/attrs.go:993, :1030 at W, B and H; pmdoc/update.go:324 at W, :328 at B and H), so a
// heading's or a paragraph's blockId is its first: in a spec's first update, the root element's
// blockId is token 15.
func identifierYjsBlockIDAt(tokens []identifierYjsToken, i int) bool {
	return i >= 3 && tokens[i-3].kind == 's' && tokens[i-3].value == "blockId" &&
		tokens[i-2].kind == 'n' && tokens[i-2].value == "1" && tokens[i-1].kind == 'n' && tokens[i-1].value == "119"
}

// identifierYjsClient is how the binder holds a Yjs client id, apart from every number of another
// source.
func identifierYjsClient(client uint64) string {
	return "yjs-client:" + strconv.FormatUint(client, 10)
}

// bindRow declares the bindings of one paired row, keyed lKey and rKey on each side: each column as
// the request found it, and each as it left it, against the same side's column before the request,
// and in each image the columns the side's own row, database or request determine
// (bindRowDerived).
func (c *identifierEffectContext) bindRow(root, table, lKey, rKey string, l, r map[string]any, ids map[string]string, times map[string]identifierTimestampBinding) {
	lBefore, _ := l["before"].(map[string]any)
	rBefore, _ := r["before"].(map[string]any)
	if lBefore != nil && rBefore != nil {
		for col, lv := range lBefore {
			if rv, has := rBefore[col]; has {
				c.bind(root+".before."+col, col, table+"."+col, lv, rv, nil, nil, identifierEffectBefore, ids, times)
			}
		}
		c.bindRowDerived(root+".before", table, "before", lKey, rKey, lBefore, rBefore, times)
	}
	lAfter, _ := l["after"].(map[string]any)
	rAfter, _ := r["after"].(map[string]any)
	lPrior, rPrior := c.before(true, table, lKey, lBefore), c.before(false, table, rKey, rBefore)
	for col, lv := range lAfter {
		rv, has := rAfter[col]
		if !has {
			continue
		}
		var lPrev, rPrev any
		if lPrior != nil && rPrior != nil {
			lPrev, rPrev = lPrior[col], rPrior[col]
		}
		c.bind(root+".after."+col, col, table+"."+col, lv, rv, lPrev, rPrev, identifierEffectAfter, ids, times)
	}
	if lAfter != nil && rAfter != nil {
		c.bindRowDerived(root+".after", table, "after", lKey, rKey, lAfter, rAfter, times)
		c.bindTokenUse(root, table, lBefore, rBefore, lAfter, rAfter, times)
		c.bindBackoff(root, table, lPrior, rPrior, lAfter, rAfter, times)
		c.bindRosterExpiry(root, table, lPrior, rPrior, lAfter, rAfter, times)
		c.bindEditNoticeDue(root, table, lPrior, rPrior, lAfter, rAfter, times)
		c.bindRateLimitUntil(root, table, lPrior, rPrior, lAfter, rAfter, times)
	}
	c.bindTransactionValues(root, table, lPrior, rPrior, lAfter, rAfter, times)
	c.bindReadHold(root, table, lPrior, rPrior, lAfter, rAfter, times)
}

// bindBackoff binds the next_attempt_at of an event the window backed off on each side, one whose
// attempt_count the window raised, to its own row and its build's back-off: the record writes it as
// the database's now() plus the back-off of the attempt it counts (identifierOutboxBackoff), so the
// write time the clock rule holds inside the side's own window, plus that back-off's bounds, must
// hold it (identifierBackoffOwn).
func (c *identifierEffectContext) bindBackoff(root, table string, lPrior, rPrior, lAfter, rAfter map[string]any, times map[string]identifierTimestampBinding) {
	attempts := func(image map[string]any) int {
		text, _ := jsonScalarString(image["attempt_count"])
		n, _ := strconv.Atoi(text)
		return n
	}
	backedOff := func(prior, after map[string]any) bool { return attempts(after) > attempts(prior) }
	if table != "events" || lAfter["next_attempt_at"] == nil || rAfter["next_attempt_at"] == nil || !backedOff(lPrior, lAfter) || !backedOff(rPrior, rAfter) {
		return
	}
	lWin, rWin, windowed := c.windows()
	times[root+".after.next_attempt_at"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		lErr, rErr := identifierBackoffOwn(lAfter, lWin), identifierBackoffOwn(rAfter, rWin)
		if windowed && lErr == nil && rErr == nil {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "backoff", Source: "each side's own write time inside its window plus its build's back-off of the row's own attempt"})
			return
		}
		res.differ(fmt.Sprintf("%s is not its own write time plus its build's back-off: left=%v right=%v", path, lErr, rErr), identifierGeneratedFact("backoff", path, "next attempt is not its own write time plus its build's back-off", left, right))
	}}
}

// identifierOutboxBackoff is the bounds of the wait the events outbox puts after an event's
// attempt'th failed publish, jitter included: retry.Delay(attempt), which the record adds to the
// database's clock, next_attempt_at = now() + make_interval(secs => o.delay) (outbox/publisher.go
// backOffAttempt :827 and recordBatch :1058 at W 6cece6d2, :844 and :1075 at B b8d58194, :845 and
// :1076 at H). Delay is Backoff{Base: BaseDelay, Cap: MaxDelay}.Ceiling, one second doubled per
// attempt up to five minutes with no jitter (retry/retry.go:20, :24 and :34-35 at all three), so
// both bounds are that one wait.
func identifierOutboxBackoff(attempt int) (lo, hi time.Duration) {
	wait := time.Second
	for n := 1; n < attempt && wait < 5*time.Minute; n++ {
		wait *= 2
	}
	wait = min(wait, 5*time.Minute)
	return wait, wait
}

// identifierBackoffOwn is nil where image's next_attempt_at is a write time inside win plus a wait
// inside identifierOutboxBackoff of image's own attempt_count.
func identifierBackoffOwn(image map[string]any, win identifierTimeWindow) error {
	text, _ := jsonScalarString(image["next_attempt_at"])
	next, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return fmt.Errorf("next_attempt_at is no time: %w", err)
	}
	count, _ := jsonScalarString(image["attempt_count"])
	attempt, err := strconv.Atoi(count)
	if err != nil || attempt < 1 {
		return fmt.Errorf("attempt_count %q is no attempt", count)
	}
	lo, hi := identifierOutboxBackoff(attempt)
	if win.Start.IsZero() || win.End.IsZero() || next.Before(win.Start.Add(lo)) || next.After(win.End.Add(hi)) {
		return fmt.Errorf("next_attempt_at %s outside [%s, %s] of attempt %d", text, win.Start.Add(lo).Format(time.RFC3339Nano), win.End.Add(hi).Format(time.RFC3339Nano), attempt)
	}
	return nil
}

// The names of the settings of a stack's Dispatch process a value its window holds derives from
// (identifierWindowSettings).
const (
	identifierRouteRosterTTLSetting      = "DISPATCH_TEST_ROUTE_ROSTER_TTL"
	identifierCIReconcileIntervalSetting = "DISPATCH_TEST_CI_RECONCILE_INTERVAL"
	identifierEditNoticeQuietSetting     = "DISPATCH_TEST_EDIT_NOTICE_QUIET"
)

// identifierWindowSettings are the settings a window carries where its case records them
// (identifierRequestEffectDelta.Settings): the TTL of a stored listener answer (bindRosterExpiry),
// the CI reconcile's period (bindRunsListing) and a document edit notice's quiet
// (bindEditNoticeDue).
var identifierWindowSettings = []string{identifierRouteRosterTTLSetting, identifierCIReconcileIntervalSetting, identifierEditNoticeQuietSetting}

// identifierSettingDuration is the duration settings give name, a Go duration as the boot
// configuration reads it, or def, the build's own, where they name none.
func identifierSettingDuration(settings map[string]string, name string, def time.Duration) (time.Duration, error) {
	text, ok := settings[name]
	if !ok {
		return def, nil
	}
	return time.ParseDuration(text)
}

// The stored listener answer's two TTLs (api/issue_route_status.go routeRosterTTL and
// routeRosterSilenceTTL, :139-140 at W 6cece6d2 and B b8d58194, :140-141 at H): an answered fetch's,
// which DISPATCH_TEST_ROUTE_ROSTER_TTL replaces, and a silence's, which no setting changes.
const (
	identifierRouteRosterTTL        = 5 * time.Second
	identifierRouteRosterSilenceTTL = 5 * time.Second
)

// bindRosterExpiry binds the expires_at of route_roster's one row, where the window wrote it on each
// side, to its own row and its side's settings (identifierRosterExpiryOwn): storeRouteRosterQuery
// writes an answered fetch's expiry as its sent_at plus the answered TTL, and a silence's as the
// database's now() plus the silence TTL (api/issue_route_status.go:392-393, with the TTLs at :420,
// at W 6cece6d2 and B b8d58194; :393-394 and :421 at H). The answered TTL is
// DISPATCH_TEST_ROUTE_ROSTER_TTL where the side's settings name it, which each build reads
// (cmd/dispatch/boot_config_testing.go:27 at all three), hands on (startup_services.go:398 at W,
// :377 at B and H) and takes as the stored answer's TTL (api/server.go:1037 at W, :1118 at B and H,
// cmp.Or(deps.RouteRosterTTL, routeRosterTTL)), else routeRosterTTL.
func (c *identifierEffectContext) bindRosterExpiry(root, table string, lPrior, rPrior, lAfter, rAfter map[string]any, times map[string]identifierTimestampBinding) {
	written := func(prior, after map[string]any) bool {
		return after["expires_at"] != nil && (prior == nil || !jsonEqualExact(prior["expires_at"], after["expires_at"]))
	}
	if table != "route_roster" || !written(lPrior, lAfter) || !written(rPrior, rAfter) || c.left.Settings == nil || c.right.Settings == nil {
		return
	}
	lWin, rWin, windowed := c.windows()
	times[root+".after.expires_at"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		lErr, rErr := identifierRosterExpiryOwn(lAfter, c.left.Settings, lWin), identifierRosterExpiryOwn(rAfter, c.right.Settings, rWin)
		if windowed && lErr == nil && rErr == nil {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "roster-expiry", Source: "each side's own write time inside its window plus the TTL its settings give"})
			return
		}
		res.differ(fmt.Sprintf("%s is not its own write time plus its side's TTL: left=%v right=%v", path, lErr, rErr), identifierGeneratedFact("roster-expiry", path, "expiry is not its own write time plus its side's TTL", left, right))
	}}
}

// identifierRosterExpiryOwn is nil where image's expires_at is its own write time plus the TTL
// settings give (bindRosterExpiry): an answered row's sent_at, inside win, plus the answered TTL
// exactly; a silence's write time, which the row does not keep, inside win, plus the silence TTL.
func identifierRosterExpiryOwn(image map[string]any, settings map[string]string, win identifierTimeWindow) error {
	if win.Start.IsZero() || win.End.IsZero() {
		return fmt.Errorf("no capture window")
	}
	expiresText, _ := image["expires_at"].(string)
	expires, err := time.Parse(time.RFC3339Nano, expiresText)
	if err != nil {
		return fmt.Errorf("expires_at is no time: %w", err)
	}
	if image["answered"] != true {
		if written := expires.Add(-identifierRouteRosterSilenceTTL); !win.contains(written) {
			return fmt.Errorf("a silence's expires_at %s less %s is outside its window", expiresText, identifierRouteRosterSilenceTTL)
		}
		return nil
	}
	ttl, err := identifierSettingDuration(settings, identifierRouteRosterTTLSetting, identifierRouteRosterTTL)
	if err != nil {
		return fmt.Errorf("%s: %w", identifierRouteRosterTTLSetting, err)
	}
	sentText, _ := image["sent_at"].(string)
	sent, err := time.Parse(time.RFC3339Nano, sentText)
	if err != nil {
		return fmt.Errorf("sent_at is no time: %w", err)
	}
	if !win.contains(sent) {
		return fmt.Errorf("sent_at %s is outside its window", sentText)
	}
	if !expires.Equal(sent.Add(ttl)) {
		return fmt.Errorf("expires_at %s is not sent_at %s plus %s", expiresText, sentText, ttl)
	}
	return nil
}

// identifierEditNoticeQuiet is the document service's own quiet, which a process whose settings
// name no DISPATCH_TEST_EDIT_NOTICE_QUIET takes (internal/dispatch/docs/edit_notices.go:20
// defaultEditNoticeQuiet, applied at docs/service.go:1118-1121 at W 6cece6d2, :1168-1171 at B
// b8d58194 and H).
const identifierEditNoticeQuiet = 30 * time.Second

// bindEditNoticeDue binds the due_at of a document's edit notice, where the window wrote one on
// each side, to its own write time and its side's quiet (identifierEditNoticeDueOwn):
// openEditNotice and holdEditNotice write it as clock_timestamp() plus the quiet
// (internal/dispatch/docs/edit_notices.go:33 and :49 at W 6cece6d2, B b8d58194 and H), which is
// DISPATCH_TEST_EDIT_NOTICE_QUIET where the side's settings name it, which each build reads
// (cmd/dispatch/boot_config_testing.go:31 at W, :32 at B and H) and hands on
// (startup_services.go:250 at W, :260 at B and H), else identifierEditNoticeQuiet. A null due_at,
// a held notice's, and one the window left as it found it compare as any column does.
func (c *identifierEffectContext) bindEditNoticeDue(root, table string, lPrior, rPrior, lAfter, rAfter map[string]any, times map[string]identifierTimestampBinding) {
	written := func(prior, after map[string]any) bool {
		return after["due_at"] != nil && (prior == nil || !jsonEqualExact(prior["due_at"], after["due_at"]))
	}
	if table != "document_edit_notices" || !written(lPrior, lAfter) || !written(rPrior, rAfter) || c.left.Settings == nil || c.right.Settings == nil {
		return
	}
	lWin, rWin, windowed := c.windows()
	times[root+".after.due_at"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		lErr, rErr := identifierEditNoticeDueOwn(lAfter, c.left.Settings, lWin), identifierEditNoticeDueOwn(rAfter, c.right.Settings, rWin)
		if windowed && lErr == nil && rErr == nil {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "edit-notice-due", Source: "each side's own write time inside its window plus the quiet its settings give"})
			return
		}
		res.differ(fmt.Sprintf("%s is not its own write time plus its side's quiet: left=%v right=%v", path, lErr, rErr), identifierGeneratedFact("edit-notice-due", path, "due time is not its own write time plus its side's quiet", left, right))
	}}
}

// identifierEditNoticeDueOwn is nil where image's due_at less the quiet settings give
// (bindEditNoticeDue), its write time, lies inside win.
func identifierEditNoticeDueOwn(image map[string]any, settings map[string]string, win identifierTimeWindow) error {
	if win.Start.IsZero() || win.End.IsZero() {
		return fmt.Errorf("no capture window")
	}
	quiet, err := identifierSettingDuration(settings, identifierEditNoticeQuietSetting, identifierEditNoticeQuiet)
	if err != nil {
		return fmt.Errorf("%s: %w", identifierEditNoticeQuietSetting, err)
	}
	dueText, _ := image["due_at"].(string)
	due, err := time.Parse(time.RFC3339Nano, dueText)
	if err != nil {
		return fmt.Errorf("due_at is no time: %w", err)
	}
	if written := due.Add(-quiet); !win.contains(written) {
		return fmt.Errorf("due_at %s less %s is outside its window", dueText, quiet)
	}
	return nil
}

// bindRateLimitUntil binds the until of a GitHub rate limit the window recorded on each side to
// that row's own updated_at plus the wait its side's GitHub stand-in named
// (identifierComparisonConfig.RateLimitWaits): ratelimit.Store.Record writes until as the
// database's now() plus the wait and updated_at as that same now(), in one statement, keeping a
// later until already recorded (githubapp/ratelimit/ratelimit.go:116-118 at W 6cece6d2, B b8d58194
// and H), so an until the window moved is that now() plus the wait; the wait is Retry-After's
// whole seconds (rateLimitWait's serverwait.Read, githubapp/deliveries.go:449 at W, :473 at B and
// H; internal/serverwait/serverwait.go:55 at W, B and H). The clock rule holds updated_at inside
// its side's window. An until the window left as it found it compares as any column does.
func (c *identifierEffectContext) bindRateLimitUntil(root, table string, lPrior, rPrior, lAfter, rAfter map[string]any, times map[string]identifierTimestampBinding) {
	waits := c.cfg.RateLimitWaits
	written := func(prior, after map[string]any) bool {
		return after["until"] != nil && (prior == nil || !jsonEqualExact(prior["until"], after["until"]))
	}
	if table != "github_rate_limits" || waits[0] <= 0 || waits[1] <= 0 || !written(lPrior, lAfter) || !written(rPrior, rAfter) {
		return
	}
	times[root+".after.until"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		lErr, rErr := identifierRateLimitUntilOwn(lAfter, waits[0]), identifierRateLimitUntilOwn(rAfter, waits[1])
		if lErr == nil && rErr == nil {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "rate-limit-until",
				Source: fmt.Sprintf("each side's own updated_at plus the Retry-After its GitHub stand-in named; left %s, right %s", waits[0], waits[1])})
			return
		}
		res.differ(fmt.Sprintf("%s is not its own updated_at plus its side's Retry-After: left=%v right=%v", path, lErr, rErr),
			identifierGeneratedFact("rate-limit-until", path, "limit's end is not its own updated_at plus its side's Retry-After", left, right))
	}}
}

// identifierRateLimitUntilOwn is nil where image's until is its updated_at plus wait
// (bindRateLimitUntil).
func identifierRateLimitUntilOwn(image map[string]any, wait time.Duration) error {
	untilText, _ := image["until"].(string)
	updatedText, _ := image["updated_at"].(string)
	until, uErr := time.Parse(time.RFC3339Nano, untilText)
	updated, wErr := time.Parse(time.RFC3339Nano, updatedText)
	if uErr != nil || wErr != nil {
		return fmt.Errorf("until %q or updated_at %q is no time", untilText, updatedText)
	}
	if !until.Equal(updated.Add(wait)) {
		return fmt.Errorf("until %s is not updated_at %s plus %s", untilText, updatedText, wait)
	}
	return nil
}

// identifierTokenTables keep the personal tokens a request can present, each row one owner's token
// of one name: agent_tokens, and agent_read_tokens for a read-only token.
var identifierTokenTables = []string{"agent_tokens", "agent_read_tokens"}

// bindTokenUse binds the last_used_at of a paired token row to each side's own uses: as the request
// found it, null or a time; and as it left it, either unchanged or moved into its own side's capture
// window. Dispatch stamps a use only where the token's earlier last use is null or more than a
// minute old (api/agent_tokens.go agentTokenUse), so each side's own earlier value decides whether
// its use had to move it (identifierTokenUseOwed), the capture holds each side to that
// (identifierOwnRequestRowChanges), and the two sides need not agree.
func (c *identifierEffectContext) bindTokenUse(root, table string, lBefore, rBefore, lAfter, rAfter map[string]any, times map[string]identifierTimestampBinding) {
	if !slices.Contains(identifierTokenTables, table) {
		return
	}
	lWin, rWin, windowed := c.windows()
	asFound := func(image map[string]any) bool {
		if image["last_used_at"] == nil {
			return true
		}
		_, err := time.Parse(time.RFC3339Nano, fmt.Sprint(image["last_used_at"]))
		return err == nil
	}
	asLeft := func(before, after map[string]any, win identifierTimeWindow) bool {
		if jsonEqualExact(before["last_used_at"], after["last_used_at"]) {
			return true
		}
		used, err := time.Parse(time.RFC3339Nano, fmt.Sprint(after["last_used_at"]))
		return err == nil && windowed && win.contains(used)
	}
	if lBefore != nil && rBefore != nil {
		times[root+".before.last_used_at"] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
			if asFound(lBefore) && asFound(rBefore) {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "token-use", Source: "each side's own earlier last use, as its request found it"})
				return
			}
			res.differ(path+" earlier last use is no time", identifierGeneratedFact("token-use", path, "earlier last use is no time", l, r))
		}}
	}
	times[root+".after.last_used_at"] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
		if asLeft(lBefore, lAfter, lWin) && asLeft(rBefore, rAfter, rWin) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "token-use", Source: "each side's own last use, unchanged or moved inside its own capture window"})
			return
		}
		res.differ(path+" last use moved outside its own window", identifierGeneratedFact("token-use", path, "last use moved outside its own window", l, r))
	}}
}

// bindFixtureTokens binds each token row both sides' requests changed but did not add, by the
// identity the fixture tokens bind by (identifierBindFixtureTokens): one owner's one token of one
// name, in one table, on each side. A bound pair binds its prefix and token_hash with its id, the
// minted token's own values as actRowBindMintedTokenRow binds them, since each side's fixtures
// minted their own. An R4 window reaches the comparison with no stack to read the tokens from
// (bindFixtureTokenRows), so each side's own delta is the source.
func (c *identifierEffectContext) bindFixtureTokens() {
	rows := func(d *identifierRequestEffectDelta) (map[string]map[string][]identifierFixtureTokenRow, map[identifierFixtureTokenRow]map[string]any) {
		byOwner := map[string]map[string][]identifierFixtureTokenRow{}
		images := map[identifierFixtureTokenRow]map[string]any{}
		for _, table := range identifierTokenTables {
			for _, row := range d.Tables[table] {
				before, _ := row.Columns["before"].(map[string]any)
				owner, _ := before["owner"].(string)
				name, _ := before["name"].(string)
				id, _ := before["id"].(string)
				if row.Columns["operation"] != "changed" || owner == "" || name == "" || id == "" {
					continue
				}
				if byOwner[owner] == nil {
					byOwner[owner] = map[string][]identifierFixtureTokenRow{}
				}
				token := identifierFixtureTokenRow{Table: table, ID: id}
				byOwner[owner][name] = append(byOwner[owner][name], token)
				images[token] = before
			}
		}
		return byOwner, images
	}
	lOwners, lImages := rows(c.left)
	rOwners, rImages := rows(c.right)
	for _, owner := range slices.Sorted(maps.Keys(lOwners)) {
		lNames, rNames := lOwners[owner], rOwners[owner]
		identifierBindFixtureTokens(lNames, rNames, c.binder)
		for _, name := range slices.Sorted(maps.Keys(lNames)) {
			l, r := lNames[name], rNames[name]
			if len(l) != 1 || len(r) != 1 {
				continue
			}
			if _, bound := c.binder.match(l[0].ID, r[0].ID); !bound {
				continue
			}
			for _, col := range []string{"prefix", "token_hash"} {
				lv, _ := lImages[l[0]][col].(string)
				rv, _ := rImages[r[0]][col].(string)
				if lv != "" && rv != "" {
					_ = c.binder.BindPair(lv, rv, l[0].Table+"."+col)
				}
			}
		}
	}
}

// countersByChange writes each counter column of the rows the window wrote as its change in the
// window (identifierCounterChange, identifierCounterColumns), on copies of both deltas, so the two
// sides compare by what their requests added and not by what each side held before them, and keeps
// each row's image before the window in priors.
func (c *identifierEffectContext) countersByChange(res *identifierComparisonResult) {
	left, right := *c.left, *c.right
	left.Tables, right.Tables = maps.Clone(c.left.Tables), maps.Clone(c.right.Tables)
	for i, side := range []*identifierRequestEffectDelta{&left, &right} {
		c.priors[i] = map[string]map[string]any{}
		for _, table := range slices.Sorted(maps.Keys(identifierCounterColumns)) {
			rows, ok := side.Tables[table]
			if !ok {
				continue
			}
			changed := make([]r4TableRow, len(rows))
			for j, row := range rows {
				var prior map[string]any
				changed[j], prior = identifierCounterChange(row, identifierCounterColumns[table])
				c.priors[i][table+"\x00"+row.Key] = prior
				if i == 0 {
					for _, col := range identifierCounterColumns[table] {
						res.Bindings = append(res.Bindings, identifierBindingRecord{Path: fmt.Sprintf("table:%s[%s].%s", table, row.Key, col), Kind: "counter-change", Source: table + "." + col + " compared by its change in the window"})
					}
				}
			}
			side.Tables[table] = changed
		}
	}
	c.left, c.right = &left, &right
}

// keylessKeys fails each row of a table with no primary key whose key is not the digest of its own
// image (identifierKeylessRowKey), recomputed here from that side's row: such a row is paired only
// by its columns (identifierBindKeylessRows), so its key must be its own.
func (c *identifierEffectContext) keylessKeys(res *identifierComparisonResult) {
	for _, side := range []struct {
		name string
		d    *identifierRequestEffectDelta
	}{{"left", c.left}, {"right", c.right}} {
		for _, table := range slices.Sorted(maps.Keys(side.d.Tables)) {
			for _, row := range side.d.Tables[table] {
				if !identifierKeylessKey(row.Key) {
					continue
				}
				if key, err := identifierKeylessRowKey(identifierRowImage(row)); err == nil && key == row.Key {
					continue
				}
				at := fmt.Sprintf("table:%s[%s]", table, row.Key)
				res.differ(at+" "+side.name+" key is not the digest of its own row", identifierDifferenceFact{
					Kind: "row-key", Location: at, Detail: side.name + " key is not the digest of its own row",
				})
			}
		}
	}
}

// bindTransactionValues binds each column of a paired row that holds a value of its side's own
// transaction counter (identifierXidColumns), in each image both sides hold: a value the request
// found, in the image before it or unchanged after it, committed before the side's window, and
// any other one a transaction the side's window ran (identifierXactWindow). It binds
// search_coverage_issues.inputs by its parts (coverageInputs).
func (c *identifierEffectContext) bindTransactionValues(root, table string, lBefore, rBefore, lAfter, rAfter map[string]any, times map[string]identifierTimestampBinding) {
	for _, image := range []struct {
		name               string
		l, r, lPrev, rPrev map[string]any
	}{{"before", lBefore, rBefore, nil, nil}, {"after", lAfter, rAfter, lBefore, rBefore}} {
		if image.l == nil || image.r == nil {
			continue
		}
		found := func(prev map[string]any, col string, v any) bool {
			return image.name == "before" || prev != nil && jsonEqualExact(prev[col], v)
		}
		for col := range image.l {
			kind, ok := identifierXidColumns[table+"."+col]
			if !ok || image.l[col] == nil && image.r[col] == nil {
				continue
			}
			times[root+"."+image.name+"."+col] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
				if identifierXactOwn(c.left.Transactions, kind, left, found(image.lPrev, col, left)) && identifierXactOwn(c.right.Transactions, kind, right, found(image.rPrev, col, right)) {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "transaction-id", Source: "each side's own transaction counter at its place in its window"})
					return
				}
				res.differ(path+" is not a transaction value of its own side's window", identifierGeneratedFact("transaction-id", path, "transaction value outside its own side's window", left, right))
			}}
		}
		if table == "search_coverage_issues" && (image.l["inputs"] != nil || image.r["inputs"] != nil) {
			times[root+"."+image.name+".inputs"] = identifierTimestampBinding{Derived: c.coverageInputs(image.name == "before", image.lPrev, image.rPrev)}
		}
	}
}

// identifierCoverageInputs is search_coverage_issues.inputs in its parts, the same at W, B and H:
// search_coverage_issue_inputs (store/migrations/20261124011834_search_coverage_counts.up.sql:
// 195-199) writes the issue's created_at as seconds since the epoch, extract(epoch from
// created_at), a time on the database's clock, then its embeddings row's id and xmin, then
// issueSource (embedqueue/coverage.go:191, the migration's :257): the spec version's id and xmin,
// the embedding's content hash and the title, which may hold a colon. Each id and xmin is '-' where
// there is no row.
type identifierCoverageInputs struct {
	createdAt, embeddingID, embeddingXmin, specID, specXmin, contentHash, title string
}

func identifierParseCoverageInputs(v any) (identifierCoverageInputs, bool) {
	s, ok := v.(string)
	if !ok {
		return identifierCoverageInputs{}, false
	}
	parts := strings.SplitN(s, ":", 7)
	if len(parts) != 7 {
		return identifierCoverageInputs{}, false
	}
	return identifierCoverageInputs{parts[0], parts[1], parts[2], parts[3], parts[4], parts[5], parts[6]}, true
}

// identifierEpochSeconds reads extract(epoch from a timestamptz)::text: whole seconds and up to
// six decimals.
func identifierEpochSeconds(s string) (time.Time, bool) {
	whole, frac, _ := strings.Cut(s, ".")
	sec, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || len(frac) > 9 || strings.Trim(frac, "0123456789") != "" {
		return time.Time{}, false
	}
	nanos, _ := strconv.ParseInt(frac+strings.Repeat("0", 9-len(frac)), 10, 64)
	return time.Unix(sec, nanos), true
}

// coverageInputs binds two search_coverage_issues.inputs values part by part: created_at by the
// clock rule, inside its side's capture window where the window changed it and no later than the
// window's start where the request found it; each xmin by its side's transaction window
// (identifierXactWindow) the same way; the ids equal or a pair the binder holds; the hash and the
// title equal. before marks a before image, whose every part the request found; lPrev and rPrev
// are each side's before image, whose parts an after image may still hold.
func (c *identifierEffectContext) coverageInputs(before bool, lPrev, rPrev map[string]any) func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	return func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		lWin, rWin, windowed := c.windows()
		l, lok := identifierParseCoverageInputs(left)
		r, rok := identifierParseCoverageInputs(right)
		own := func(in identifierCoverageInputs, prev map[string]any, win identifierTimeWindow, xacts identifierXactWindow) bool {
			was, hadPrev := identifierParseCoverageInputs(prev["inputs"])
			at, ok := identifierEpochSeconds(in.createdAt)
			if !ok || !windowed {
				return false
			}
			if before || hadPrev && was.createdAt == in.createdAt {
				ok = !at.After(win.Start)
			} else {
				ok = win.contains(at)
			}
			for _, part := range [][2]string{{in.embeddingXmin, was.embeddingXmin}, {in.specXmin, was.specXmin}} {
				if part[0] == "-" {
					continue
				}
				x, err := strconv.ParseUint(part[0], 10, 32)
				ok = ok && err == nil && xacts.xid32Own(x, before || hadPrev && part[1] == part[0])
			}
			return ok
		}
		sameID := func(a, b string) bool {
			_, bound := c.binder.match(a, b)
			return a == b || bound
		}
		if lok && rok && own(l, lPrev, lWin, c.left.Transactions) && own(r, rPrev, rWin, c.right.Transactions) &&
			(l.embeddingXmin == "-") == (r.embeddingXmin == "-") && (l.specXmin == "-") == (r.specXmin == "-") &&
			sameID(l.embeddingID, r.embeddingID) && sameID(l.specID, r.specID) && l.contentHash == r.contentHash && l.title == r.title {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "coverage-inputs", Source: "created_at by the clock rule, xmins by each side's transaction window, ids bound"})
			return
		}
		res.differ(path+" coverage inputs differ outside their own sides' windows and bound ids", identifierGeneratedFact("coverage-inputs", path, "coverage inputs differ outside their own sides' windows and bound ids", left, right))
	}
}

// dropOneSidedTokenUses takes out of the comparison each token row whose only change is its
// last_used_at and whose counterpart the other side's request did not change. Dispatch stamps a use
// only where the token's earlier last use is null or more than a minute old (api/agent_tokens.go
// agentTokenUse), so each side's own earlier value decides whether its use must move it, must not or
// may (identifierTokenUseOwed): a move on one side alone is no difference, and the capture holds
// each side's move to its own rule (identifierOwnRequestRowChanges). A table left with no row
// leaves the comparison too, as a window's end leaves out a table with no changed row, so the other
// side's window holding no such table is no difference. The deltas themselves stay whole; the
// comparison reads copies.
func (c *identifierEffectContext) dropOneSidedTokenUses(res *identifierComparisonResult) {
	onlyUse := func(row r4TableRow) bool {
		before, _ := row.Columns["before"].(map[string]any)
		after, _ := row.Columns["after"].(map[string]any)
		var moved []string
		for _, col := range sortedMapKeys(before, after) {
			if !jsonEqualExact(before[col], after[col]) {
				moved = append(moved, col)
			}
		}
		return row.Columns["operation"] == "changed" && slices.Equal(moved, []string{"last_used_at"})
	}
	left, right := *c.left, *c.right
	left.Tables, right.Tables = maps.Clone(c.left.Tables), maps.Clone(c.right.Tables)
	reverse := &identifierIDBinder{leftToRight: c.binder.rightToLeft, leftSource: c.binder.rightSource}
	for _, table := range identifierTokenTables {
		lByKey, _ := indexR4TableRows(c.left.Tables[table])
		rByKey, _ := indexR4TableRows(c.right.Tables[table])
		keep := func(side string, rows []r4TableRow, other map[string]r4TableRow, binder *identifierIDBinder) []r4TableRow {
			kept := []r4TableRow{}
			for _, row := range rows {
				if _, counterpart := resolveR4RightRowKey(table, row.Key, other, binder); onlyUse(row) && !counterpart {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: fmt.Sprintf("table:%s[%s]", table, row.Key), Kind: "token-use-" + side, Source: "identifierTokenUseOwed"})
					continue
				}
				kept = append(kept, row)
			}
			return kept
		}
		put := func(tables map[string][]r4TableRow, rows []r4TableRow) {
			if len(rows) == 0 {
				delete(tables, table)
				return
			}
			tables[table] = rows
		}
		if rows, ok := c.left.Tables[table]; ok {
			put(left.Tables, keep("left", rows, rByKey, c.binder))
		}
		if rows, ok := c.right.Tables[table]; ok {
			put(right.Tables, keep("right", rows, lByKey, reverse))
		}
	}
	c.left, c.right = &left, &right
}

// leaveOutSignInRefreshes takes refresh_token and confirmed_at (identifierSignInRefreshColumns) out
// of the comparison of each people row whose change on its side holds a sign-in refresh that passed
// that side's check (identifierRequestEffectDelta.SignInRefreshes), and out of the other side's row
// of the same person where that row leaves the two unchanged, so a refresh on one side is no
// difference. A cookie request refreshes its person's confirmation once that side's own
// confirmed_at is an hour old on that side's own database clock: identity.Membership.Confirm
// returns at membership.go:75 while fresh holds (:137-138, ConfirmedAge, the now() - confirmed_at
// that store/people.go:184 reads, under MembershipMaxAge, one hour, :21), and refreshes otherwise
// (:92-127), the same lines at W 6cece6d2, B b8d58194 and H. Each side's confirmed_at is set by
// its own stack's sign-in (store/people.go SignIn :105-110, SignInSubject :132-157) and its own
// refreshes (:206-207, :219-220), so the two sides refresh at times of their own, and the two
// columns hold values of each side's own. Every other column of such a row stays compared, and a
// row whose change is then nothing leaves the comparison with a binding recorded. The deltas
// themselves stay whole; the comparison reads copies.
func (c *identifierEffectContext) leaveOutSignInRefreshes(res *identifierComparisonResult) {
	lRefreshed, rRefreshed := map[string]bool{}, map[string]bool{}
	for _, email := range c.left.SignInRefreshes {
		lRefreshed[email] = true
	}
	for _, email := range c.right.SignInRefreshes {
		rRefreshed[email] = true
	}
	if len(lRefreshed) == 0 && len(rRefreshed) == 0 {
		return
	}
	withoutRefresh := func(image map[string]any) map[string]any {
		if image == nil {
			return nil
		}
		image = maps.Clone(image)
		for _, column := range identifierSignInRefreshColumns {
			delete(image, column)
		}
		return image
	}
	strip := func(side string, rows []r4TableRow, own, other map[string]bool) []r4TableRow {
		kept := []r4TableRow{}
		for _, row := range rows {
			before, _ := row.Columns["before"].(map[string]any)
			after, _ := row.Columns["after"].(map[string]any)
			email := fmt.Sprint(before["email"])
			if after != nil {
				email = fmt.Sprint(after["email"])
			}
			unchanged := before != nil && after != nil && !slices.ContainsFunc(identifierSignInRefreshColumns, func(column string) bool {
				return !jsonEqualExact(before[column], after[column])
			})
			if !own[email] && !(other[email] && unchanged) {
				kept = append(kept, row)
				continue
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: fmt.Sprintf("table:people[%s]", row.Key), Kind: "sign-in-refresh-" + side, Source: "identifierSignInRefreshesOf"})
			before, after = withoutRefresh(before), withoutRefresh(after)
			if row.Columns["operation"] == "changed" && maps.EqualFunc(before, after, jsonEqualExact) {
				continue
			}
			columns := maps.Clone(row.Columns)
			if before != nil {
				columns["before"] = before
			}
			if after != nil {
				columns["after"] = after
			}
			kept = append(kept, r4TableRow{Key: row.Key, Columns: columns})
		}
		return kept
	}
	left, right := *c.left, *c.right
	left.Tables, right.Tables = maps.Clone(c.left.Tables), maps.Clone(c.right.Tables)
	lKept := strip("left", c.left.Tables["people"], lRefreshed, rRefreshed)
	rKept := strip("right", c.right.Tables["people"], rRefreshed, lRefreshed)
	if len(lKept) == 0 && len(rKept) == 0 {
		delete(left.Tables, "people")
		delete(right.Tables, "people")
	} else {
		left.Tables["people"], right.Tables["people"] = lKept, rKept
	}
	c.left, c.right = &left, &right
}

// identifierEventOwners are the columns of an events row that name its owner, each with the table
// and key column of the owner's row. An event's append sets the last_seq of the one owner it names
// to the event's own seq in the insert's own statement (events/broker.go:256, :260 and :262 at W
// 6cece6d2, :276, :280 and :282 at B b8d58194 and H); an event that names none advances nothing.
var identifierEventOwners = []struct{ column, table, key string }{
	{"issue_key", "issues", "key"}, {"artifact_id", "artifacts", "id"}, {"project_key", "projects", "key"},
}

// identifierEventOwner is the owner an events row image names, as "<column>=<value>", with the
// table and key column of the owner's row and the key's value; false where the image names none.
func identifierEventOwner(image map[string]any) (owner, table, key, value string, ok bool) {
	for _, o := range identifierEventOwners {
		if v := image[o.column]; v != nil {
			value = fmt.Sprint(v)
			return o.column + "=" + value, o.table, o.key, value, true
		}
	}
	return "", "", "", "", false
}

func identifierWholeNumber(v any) (int64, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%v is not a number", v)
	}
	return n.Int64()
}

// identifierOwnerSeqs is identifierRequestEffectDelta.OwnerSeqs: for the owner each events row of
// rows names in its after image, that owner's last_seq as snap read it, beside its rows
// (identifierEffectSnapshot.OwnerSeqs) or as a row of the owner's table. An owner snap holds no
// last_seq of, or one that is not a whole number, is left out.
func identifierOwnerSeqs(rows []r4TableRow, snap identifierEffectSnapshot) map[string]int64 {
	out := map[string]int64{}
	for _, row := range rows {
		after, _ := row.Columns["after"].(map[string]any)
		owner, table, key, value, ok := identifierEventOwner(after)
		if !ok {
			continue
		}
		if _, seen := out[owner]; seen {
			continue
		}
		if last, read := snap.OwnerSeqs[owner]; read {
			out[owner] = last
			continue
		}
		for _, ownerRow := range snap.Rows[table].Rows {
			if k, err := decodeStrictJSON(ownerRow[key]); err != nil || k == nil || fmt.Sprint(k) != value {
				continue
			}
			if seq, err := decodeStrictJSON(ownerRow["last_seq"]); err == nil {
				if last, err := identifierWholeNumber(seq); err == nil {
					out[owner] = last
				}
			}
			break
		}
	}
	return out
}

// judgeOwedSeqs holds each events.owed_seq a window wrote to its own side, then leaves it out of
// the cross-side comparison. The outbox's batch record writes the owner's last_seq that the batch
// read, only while the event is unpublished and under the outbox's hold (outbox/publisher.go:1064
// at W 6cece6d2, :1081 at B b8d58194, :1082 at H), so the value follows when the batch ran. On each
// side such a value must be null, or lie between the owner's last_seq the event's own append wrote,
// which is the event's seq (identifierEventOwners), and the owner's last_seq after the window
// (identifierRequestEffectDelta.OwnerSeqs); a value outside them is a difference, and so is a value
// whose owner's last_seq its side's capture does not hold. A row that passes leaves the comparison
// for this column alone, and leaves it whole, with a binding recorded, where its change is then
// nothing. An event that names no owner has no bounds and is compared whole. The deltas themselves
// stay whole; the comparison reads copies.
func (c *identifierEffectContext) judgeOwedSeqs(res *identifierComparisonResult) {
	withoutOwedSeq := func(image map[string]any) map[string]any {
		if image == nil {
			return nil
		}
		image = maps.Clone(image)
		delete(image, "owed_seq")
		return image
	}
	judged := false
	judge := func(side string, d *identifierRequestEffectDelta) []r4TableRow {
		kept := []r4TableRow{}
		for _, row := range d.Tables["events"] {
			before, _ := row.Columns["before"].(map[string]any)
			after, _ := row.Columns["after"].(map[string]any)
			owed, written := after["owed_seq"]
			owner, _, _, _, owned := identifierEventOwner(after)
			last, bounded := d.OwnerSeqs[owner]
			if !written || !owned || before != nil && jsonEqualExact(before["owed_seq"], owed) {
				kept = append(kept, row)
				continue
			}
			judged = true
			at := fmt.Sprintf("table:events[%s].after.owed_seq", row.Key)
			if owed != nil {
				seq, seqErr := identifierWholeNumber(after["seq"])
				value, err := identifierWholeNumber(owed)
				var failure, detail string
				switch {
				case !bounded:
					failure = fmt.Sprintf("names owner %s, whose last_seq its side's capture does not hold", owner)
					detail = "owed_seq whose owner's last_seq its side's capture does not hold"
				case seqErr != nil || err != nil || value < seq || value > last:
					failure = fmt.Sprintf("is not between its event's seq %v and its owner's last_seq %d after the window", after["seq"], last)
					detail = "owed_seq outside its event's seq and its owner's last_seq after the window"
				}
				if failure != "" {
					res.differ(fmt.Sprintf("%s %s owed_seq=%v %s", at, side, owed, failure), identifierDifferenceFact{Kind: "owed-seq", Location: at, Detail: side + " " + detail})
					kept = append(kept, row)
					continue
				}
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: at, Kind: "owed-seq-" + side, Source: "judgeOwedSeqs"})
			before, after = withoutOwedSeq(before), withoutOwedSeq(after)
			if row.Columns["operation"] == "changed" && maps.EqualFunc(before, after, jsonEqualExact) {
				continue
			}
			columns := maps.Clone(row.Columns)
			if before != nil {
				columns["before"] = before
			}
			columns["after"] = after
			kept = append(kept, r4TableRow{Key: row.Key, Columns: columns})
		}
		return kept
	}
	_, lHas := c.left.Tables["events"]
	_, rHas := c.right.Tables["events"]
	lKept, rKept := judge("left", c.left), judge("right", c.right)
	if !judged {
		return
	}
	left, right := *c.left, *c.right
	left.Tables, right.Tables = maps.Clone(c.left.Tables), maps.Clone(c.right.Tables)
	if len(lKept) == 0 && len(rKept) == 0 {
		delete(left.Tables, "events")
		delete(right.Tables, "events")
	} else {
		if lHas {
			left.Tables["events"] = lKept
		}
		if rHas {
			right.Tables["events"] = rKept
		}
	}
	c.left, c.right = &left, &right
}

// pairOwnProofs pairs the one dpop_proofs row each side's request inserted, where the two name one
// htu once every pair the binder already holds is put for its counterpart, as the raw comparison
// reads a string carrying bound ids (identifierEmbeddedBoundIDs): an htu holds the request's path,
// which can carry a generated id of each side's own, and an htu that differs anywhere outside a
// bound pair names another request. Each row is the proof its own request presented, whose jti the
// client drew at random, so the pair of jtis, with the pair of htus where they differ, is the row's
// identity. The capture holds each row to its own proof (identifierOwnRequestRowChanges).
func (c *identifierEffectContext) pairOwnProofs(res *identifierComparisonResult) {
	inserted := func(rows []r4TableRow) (map[string]any, string, bool) {
		var after map[string]any
		var key string
		count := 0
		for _, row := range rows {
			if row.Columns["operation"] == "added" {
				after, _ = row.Columns["after"].(map[string]any)
				key = row.Key
				count++
			}
		}
		return after, key, count == 1 && after != nil
	}
	l, lKey, lok := inserted(c.left.Tables["dpop_proofs"])
	r, _, rok := inserted(c.right.Tables["dpop_proofs"])
	if !lok || !rok {
		return
	}
	lJTI, _ := l["jti"].(string)
	rJTI, _ := r["jti"].(string)
	lHTU, _ := l["htu"].(string)
	rHTU, _ := r["htu"].(string)
	if lJTI == "" || rJTI == "" || lJTI == rJTI || lHTU == "" || rHTU == "" {
		return
	}
	pairs := [][3]string{{lJTI, rJTI, "dpop_proofs.jti"}}
	if lHTU != rHTU {
		if _, bound := identifierEmbeddedBoundIDs(lHTU, rHTU, c.binder); !bound {
			return
		}
		pairs = append(pairs, [3]string{lHTU, rHTU, "dpop_proofs.htu"})
	}
	probe := newIdentifierIDBinder()
	maps.Copy(probe.leftToRight, c.binder.leftToRight)
	maps.Copy(probe.rightToLeft, c.binder.rightToLeft)
	for _, p := range pairs {
		if probe.BindPair(p[0], p[1], p[2]) != nil {
			return
		}
	}
	for _, p := range pairs {
		_ = c.binder.BindPair(p[0], p[1], p[2])
	}
	res.Bindings = append(res.Bindings, identifierBindingRecord{Path: fmt.Sprintf("table:dpop_proofs[%s]", lKey), Kind: "row-identity", Source: "dpop_proofs.jti of each side's own proof, paired by htu through the bound pairs"})
}

// bindRowDerived declares, for one image of a paired row, each column whose value its own row, its
// side's database or its side's own request determines, held to its own side's value whether or
// not the two sides' values differ: a day to its own time's UTC date (identifierRowDays), a render
// stamp to its side's head doc_updates row, a measured duration to its own operation window
// (identifierEffectDurations), a build to its side's build (identifierEffectBuildColumns), and a
// keyed write's stored request_digest and ETag to the request its side sent and the answer it
// stored.
func (c *identifierEffectContext) bindRowDerived(at, table, image, lKey, rKey string, l, r map[string]any, times map[string]identifierTimestampBinding) {
	present := func(col string) bool { return l[col] != nil || r[col] != nil }
	if cols, ok := identifierRowDays[table]; ok && present(cols.day) {
		times[at+"."+cols.day] = identifierTimestampBinding{Derived: identifierOwnRowDay(l, r, cols.day, cols.at)}
	}
	if table == "search_text_versions_spec" && present("fill_token") {
		lToken, rToken := c.left.FillTokens[image], c.right.FillTokens[image]
		times[at+".fill_token"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			if identifierFillTokenOwn(l, lToken) && identifierFillTokenOwn(r, rToken) {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "fill-token", Source: "each side's own search_text_versions_fill.token, read by the same snapshot"})
				return
			}
			res.differ(path+" is not its own side's fill cursor token", identifierGeneratedFact("fill-token", path, "fill_token is not its own side's fill cursor token", left, right))
		}}
	}
	if table == "artifact_versions" && present("doc_update_row") {
		lStamp, rStamp := c.left.RenderStamps[lKey][image], c.right.RenderStamps[rKey][image]
		times[at+".doc_update_row"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			if identifierRenderStampOwn(l, lStamp) && identifierRenderStampOwn(r, rStamp) {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "render-stamp", Source: "xmin of each side's own head doc_updates row"})
				return
			}
			res.differ(path+" is not the xmin of its own side's head doc_updates row", identifierGeneratedFact("render-stamp", path, "doc_update_row is not its own side's head doc_updates row", left, right))
		}}
	}
	for col := range l {
		switch {
		case !present(col):
		case identifierEffectDurations[table+"."+col]:
			times[at+"."+col] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
				if identifierDurationInside(left, c.lAnswer.Window) && identifierDurationInside(right, c.rAnswer.Window) {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "duration", Source: "whole milliseconds inside each side's own operation window"})
					return
				}
				res.differ(path+" duration is no whole number of milliseconds inside its own operation window", identifierGeneratedFact("duration", path, "duration outside its own operation window", left, right))
			}}
		case identifierEffectBuildColumns[table+"."+col]:
			times[at+"."+col] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
				lb, rb := c.lAnswer.BuildCommit, c.rAnswer.BuildCommit
				if lb != "" && rb != "" && lb == c.lAnswer.BuiltCommit && rb == c.rAnswer.BuiltCommit && left == any(lb) && right == any(rb) {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "stack-build", Source: "build commit of each side's own process"})
					return
				}
				res.differ(path+" is not its own stack's build commit", identifierGeneratedFact("stack-build", path, "build is not its own stack's build commit", left, right))
			}}
		}
	}
	if table == "dpop_proofs" && image == "after" && present("expires_at") {
		lJTI, _ := l["jti"].(string)
		rJTI, _ := r["jti"].(string)
		times[at+".expires_at"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			_, lErr := time.Parse(time.RFC3339Nano, fmt.Sprint(left))
			_, rErr := time.Parse(time.RFC3339Nano, fmt.Sprint(right))
			if source, ok := c.binder.match(lJTI, rJTI); ok && source == "dpop_proofs.jti" && lErr == nil && rErr == nil {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "own-proof", Source: "expires_at of each side's own proof, held to it by the capture (identifierOwnRequestRowChanges)"})
				return
			}
			res.differ(path+" is not the expiry of its own request's proof", identifierGeneratedFact("own-proof", path, "expires_at is not the expiry of its own request's proof", left, right))
		}}
	}
	if table != "request_keys" || image != "after" {
		return
	}
	// Two equal stored values bind only as each side's own too: a B row holding the digest or tag of
	// W's request is byte-equal to W's row.
	if present("request_digest") {
		times[at+".request_digest"] = identifierTimestampBinding{Derived: c.requestDigest}
	}
	lHeaders, _ := l["headers"].(map[string]any)
	rHeaders, _ := r["headers"].(map[string]any)
	for name := range lHeaders {
		if _, both := rHeaders[name]; c.cfg.DeriveETag != nil && both && http.CanonicalHeaderKey(name) == "Etag" {
			times[at+".headers."+name+"[0]"] = identifierTimestampBinding{Derived: c.storedETag(lHeaders, rHeaders, l["response"], r["response"])}
		}
	}
}

// requestDigest binds two stored request_digest values, each to the digest of the request its own
// side sent (identifierRequestDigest), where the two sent requests are one request up to the pairs
// the binder holds (identifierSentRequestsBind), so a digest binds only through bound inputs.
func (c *identifierEffectContext) requestDigest(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	err := fmt.Errorf("no sent request kept for both sides")
	if l, r := c.lAnswer.Sent, c.rAnswer.Sent; l != nil && r != nil {
		err = identifierSentRequestsBind(*l, *r, c.binder)
		for _, side := range []struct {
			name   string
			stored any
			sent   identifierSentRequest
		}{{"left", left, *l}, {"right", right, *r}} {
			if err != nil {
				break
			}
			var want string
			if want, err = identifierRequestDigest(side.sent); err == nil && side.stored != any(want) {
				err = fmt.Errorf("%s digest is not its own sent request's", side.name)
			}
		}
	}
	if err == nil {
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "derived-digest", Source: "request_digest of each side's own sent request"})
		return
	}
	res.differ(fmt.Sprintf("%s request_digest: %v", path, err), identifierGeneratedFact("derived-digest", path, "request_digest is not its own sent request's", left, right))
}

// storedETag binds two ETags a keyed write stored, each to the tag the case's DeriveETag computes
// from the answer its own side stored beside it, as the answer comparison binds the ETag it sent
// (deriveExpectedETags).
func (c *identifierEffectContext) storedETag(lHeaders, rHeaders map[string]any, lResponse, rResponse any) func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	stored := func(headers map[string]any, response any) identifierObservedAnswer {
		h := http.Header{}
		for name, values := range headers {
			list, _ := values.([]any)
			for _, v := range list {
				s, _ := v.(string)
				h[name] = append(h[name], s)
			}
		}
		payload, _ := response.(map[string]any)
		body, _ := identifierEffectBytes(payload["raw"])
		return identifierObservedAnswer{Header: h, Body: body}
	}
	return func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		wantLeft, wantRight, source := c.cfg.DeriveETag(stored(lHeaders, lResponse), stored(rHeaders, rResponse))
		if wantLeft != "" && wantRight != "" && left == any(wantLeft) && right == any(wantRight) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "derived-etag", Source: source})
			return
		}
		res.differ(fmt.Sprintf("%s stored ETag differs from the tag of its own stored answer (wantLeft=%q wantRight=%q)", path, wantLeft, wantRight), identifierGeneratedFact("derived-etag", path, "stored ETag differs from the tag of its own stored answer", left, right))
	}
}

// bindCall declares the bindings of a pair of calls of one call log, at the left call's path: each
// value as sent; the call's own host and blob-store signature against the side's stand-in endpoint
// and signing secret; a notification's stream position against its place in its source's order
// (publishOrders); its Content-Length against its own body; a blob call's SDK invocation id
// (sdkInvocation); a listing of a workflow's runs' created range (bindRunsListing); and a
// notification's envelope draws (bindEnvelopeDraws), a keyed wake report's ids (bindKeyedWake) and
// a server.started notification's announcement row (bindAnnouncement), bound before the values
// that carry them are.
func (c *identifierEffectContext) bindCall(at, log string, l, r map[string]any, ids map[string]string, times map[string]identifierTimestampBinding) {
	if log == "nats" {
		c.bindEnvelopeDraws(l, r)
		c.bindKeyedWake(l, r)
		c.bindAnnouncement(at, l, r)
	}
	c.bind(at, "", "", l, r, nil, nil, identifierEffectSent, ids, times)
	if lh, rh := l["host"], r["host"]; !jsonEqualExact(lh, rh) {
		times[at+".host"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			if left != nil && left == any(c.left.Endpoints[log]) && right == any(c.right.Endpoints[log]) {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "stack-endpoint", Source: log + " stand-in of each stack"})
				return
			}
			res.differ(path+" host is not its own stack's stand-in", identifierGeneratedFact("stack-endpoint", path, "host is not its own stack's stand-in", left, right))
		}}
	}
	lHeaders, _ := l["headers"].(map[string]any)
	rHeaders, _ := r["headers"].(map[string]any)
	// Held whether or not the two values differ: two equal lengths of bodies of other lengths are not
	// both their own.
	if lHeaders["Content-Length"] != nil && rHeaders["Content-Length"] != nil {
		times[at+".headers.Content-Length[0]"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			if identifierCallLengthOwn(l, left) && identifierCallLengthOwn(r, right) {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "derived-content-length", Source: "length of each side's own call body"})
				return
			}
			res.differ(path+" is not the length of its own call body", identifierGeneratedFact("derived-content-length", path, "Content-Length is not the length of its own call body", left, right))
		}}
	}
	if log == "nats" {
		if ls, rs := l["sequence"], r["sequence"]; !jsonEqualExact(ls, rs) {
			times[at+".sequence"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
				orders := c.publishOrders(res)
				ln, _ := left.(json.Number)
				rn, _ := right.(json.Number)
				lv, le := ln.Int64()
				rv, re := rn.Int64()
				lp, lok := orders[0][lv]
				rp, rok := orders[1][rv]
				if le == nil && re == nil && lok && rok && lp == rp {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "stream-offset", Source: "place among each side's own " + lp.source + " notifications in its window"})
					return
				}
				res.differ(path+" stream position differs from its place in its source's order in each side's window", identifierGeneratedFact("stream-offset", path, "stream position differs from its place in its source's order in each side's window", left, right))
			}}
		}
	}
	if log == "blob" {
		if !jsonEqualExact(lHeaders["X-Amz-Date"], rHeaders["X-Amz-Date"]) {
			times[at+".headers.X-Amz-Date[0]"] = identifierTimestampBinding{Derived: c.amzDate}
		}
		if !jsonEqualExact(lHeaders["Authorization"], rHeaders["Authorization"]) {
			times[at+".headers.Authorization[0]"] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
				lErr := identifierSigV4Valid(l, c.cfg.Effects.S3Secret)
				rErr := identifierSigV4Valid(r, c.cfg.Effects.S3Secret)
				lScope, lScopeOK := identifierSigV4Scope(left)
				rScope, rScopeOK := identifierSigV4Scope(right)
				if lErr == nil && rErr == nil && lScopeOK && rScopeOK && lScope == rScope {
					res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "signed-credential", Source: "SigV4 of each side's own request"})
					return
				}
				res.differ(fmt.Sprintf("%s blob-store signature: left=%v right=%v", path, lErr, rErr), identifierGeneratedFact("signed-credential", path, "blob-store signature is not its own request's", left, right))
			}}
		}
		if !jsonEqualExact(lHeaders["Amz-Sdk-Invocation-Id"], rHeaders["Amz-Sdk-Invocation-Id"]) {
			times[at+".headers.Amz-Sdk-Invocation-Id[0]"] = identifierTimestampBinding{Derived: c.sdkInvocation(l, r)}
		}
	}
	if log == "github" {
		c.bindRunsListing(at, l, r, times)
		c.bindPassCall(at, l, r, times)
	}
}

// identifierPublishPosition is where a notification stands in its side's window: its source
// (identifierPublishSource) and its place among that side's notifications of that source, counted
// from one in stream order; a wake report's place is counted among its own report's copies alone.
type identifierPublishPosition struct {
	source string
	place  int
}

// identifierAnnouncementSubject is the subject of the server fleet's build announcement
// (startup.Subject, internal/dispatch/startup/started.go:39; started.go is one blob at W 6cece6d2,
// B b8d58194 and H).
const identifierAnnouncementSubject = "notifications.dispatch.server.started"

// identifierPublishSource is the source of a notification on a window's stream in a window of
// build's (identifierModeRoles), named by the form that build's code gives its envelope's event_id:
// dispatch-<events.id> is the outbox's (outbox/publisher.go envelope, :1903 at W 6cece6d2, :1961 at
// B b8d58194, :1962 at H); on a wake subject (bus.IsLegionWakeSubject), the wake reporter's is, at
// W, sixteen bytes in lowercase hex under the dedupe key legion.wake.<that event id>
// (cmd/listener/wake.go:225-226 and :269-271 at W), and at any other build the first 32 hex
// characters of the SHA-256 of the envelope's own dedupe key (keyedEventID,
// cmd/listener/role_keep.go:2406 at B and H, which publishWakeReport and storeKeyedWake name each
// report by, cmd/listener/wake.go:475 and :616 at B and H); sixteen bytes in lowercase hex
// (identifierEnvelopeDraw) is otherwise the listener's, which its send and publish routes draw
// (contracts.MessageEnvelope, internal/contracts/message_envelope.go:45 at W, B and H, from
// cmd/listener/api.go:1068 and :1773 at W, :1113 and :1864 at B, :1114 and :1865 at H) and its
// GitHub webhook route draws (internal/webhook/github.go:203 at W, :229 at B and H); and, on the
// announcement subject alone, dispatch-server-started-<commit>-<seq> the announcer's (started.go
// Envelope, :337 at W, B and H), only where its window published the row of
// server_build_announcements it names (announced, identifierAnnouncementsPublished). Any other form
// is no source's: "".
func identifierPublishSource(call map[string]any, announced map[string]identifierWindowAnnouncement, build string) string {
	envelope := identifierPublishEnvelope(call)
	event, _ := envelope["event_id"].(string)
	if id, ok := strings.CutPrefix(event, "dispatch-"); ok && id != "" && strings.Trim(id, "0123456789") == "" {
		return "outbox"
	}
	if subject, _ := call["subject"].(string); bus.IsLegionWakeSubject(subject) {
		key, _ := envelope["dedupe_key"].(string)
		wake := identifierEnvelopeDraw(event) && key == "legion.wake."+event
		if build != "W" {
			wake = key != "" && event == identifierKeyedEventID(key)
		}
		if wake {
			return "wake"
		}
	}
	if identifierEnvelopeDraw(event) {
		return "listener"
	}
	if _, published := announced[event]; published && call["subject"] == any(identifierAnnouncementSubject) {
		return "announcer"
	}
	return ""
}

// identifierKeyedEventID is the event id B's and H's listener names a keyed wake report by,
// keyedEventID of its dedupe key (cmd/listener/role_keep.go:2406-2409 at B b8d58194 and H): the
// first 16 bytes of the key's SHA-256, in lowercase hex.
func identifierKeyedEventID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

// identifierPublishEnvelope is the envelope a notification's data holds, nil where it holds none.
func identifierPublishEnvelope(call map[string]any) map[string]any {
	data, _ := call["data"].(map[string]any)
	envelope, _ := data["json"].(map[string]any)
	return envelope
}

// assignPublishes assigns every notification of each side's window to its source
// (identifierPublishSource), whether or not a stream position of any pair needs binding, and
// records on res each one of no source's form: a publish of a sender no rule names fails even where
// the two sides' orders agree.
func (c *identifierEffectContext) assignPublishes(res *identifierComparisonResult) {
	roles := identifierModeRoles[c.cfg.Mode]
	for i, side := range []struct {
		name  string
		calls map[string][]map[string]any
		delta *identifierRequestEffectDelta
	}{{"left", c.lCalls, c.left}, {"right", c.rCalls, c.right}} {
		calls, observed := side.calls["nats"]
		if !observed {
			continue
		}
		announced := identifierAnnouncementsPublished(side.delta)
		c.sources[i] = make([]string, len(calls))
		for index, call := range calls {
			if c.sources[i][index] = identifierPublishSource(call, announced, roles[i]); c.sources[i][index] != "" {
				continue
			}
			at := fmt.Sprintf("effect:nats-calls-%s[%d]", side.name, index)
			fact := identifierDifferenceFact{Kind: "stream-source", Location: at, Detail: "notification of no source's event id form", Left: identifierFactPresence(false, nil), Right: identifierFactPresence(false, nil)}
			if i == 0 {
				fact.Left = identifierFactOf(call)
			} else {
				fact.Right = identifierFactOf(call)
			}
			res.differ(at+" has an event id of no source's form: the outbox's dispatch-<events.id>, the listener's sixteen bytes in lowercase hex, on a wake subject the wake reporter's form of its side's build, or, on the announcement subject, the announcer's dispatch-server-started-<commit>-<seq> of a row its window published", fact)
		}
	}
}

// publishOrders is each side's notification positions by stream sequence, left first, through which
// the stream positions of a pair of notifications bind where the two differ: the outbox, the
// listener and the announcer publish to one stream at once, so only each source's own order is the
// order its code sent in, and the interleaving of the sources is set aside. Each wake report is
// published on a goroutine of its own (wakeReporter.report, cmd/listener/wake.go:686 at B and H,
// :398 at W; the agent delivery's report, unplaceable_delivery.go:267 at B and H; the sweep's,
// role_keep_sweep.go:747 at B and H; listener_ready's, wake.go:738 at B and H, :433 at W), so only
// its shared copy's place before its project copy (storeWakeCopies, wake.go:429 then :447 at B and
// H) is an order its code fixes, and every other order of a wake is set aside. It reads them once
// and records on res each fault that leaves a side with no such order: a notification with no
// stream sequence or one outside its window's range, which runs from past its stream head through
// as many messages as its counter took (as its log holds, where it keeps no counter), and a
// sequence of that range that no notification, or more than one, holds. A side with such a fault,
// or with a notification of no source (assignPublishes), has no positions, so no stream position of
// it binds.
func (c *identifierEffectContext) publishOrders(res *identifierComparisonResult) [2]map[int64]identifierPublishPosition {
	if c.publishes != nil {
		return *c.publishes
	}
	var orders [2]map[int64]identifierPublishPosition
	for i, side := range []struct {
		name  string
		calls []map[string]any
		delta *identifierRequestEffectDelta
	}{{"left", c.lCalls["nats"], c.left}, {"right", c.rCalls["nats"], c.right}} {
		at := "effect:nats-calls-" + side.name
		fault := func(msg, detail string, value any) {
			fact := identifierDifferenceFact{Kind: "stream-offset", Location: at, Detail: detail, Left: identifierFactPresence(false, nil), Right: identifierFactPresence(false, nil)}
			if i == 0 {
				fact.Left = identifierFactOf(value)
			} else {
				fact.Right = identifierFactOf(value)
			}
			res.differ(msg, fact)
		}
		head := side.delta.StreamHead
		last := head + int64(len(side.calls))
		if taken, ok := side.delta.Probes["nats_stream_head"]; ok {
			last = head + taken
		}
		sources := c.sources[i]
		held := map[int64]int{}
		whole := len(sources) == len(side.calls) && !slices.Contains(sources, "")
		for index, call := range side.calls {
			number, _ := call["sequence"].(json.Number)
			seq, err := number.Int64()
			switch {
			case err != nil:
				fault(fmt.Sprintf("%s[%d] has no stream sequence", at, index), "notification with no stream sequence", call)
			case seq <= head || seq > last:
				fault(fmt.Sprintf("%s[%d] sequence %d is outside its window's range %d..%d", at, index, seq, head+1, last), "stream sequence outside the window's range", seq)
			default:
				if earlier, repeated := held[seq]; repeated {
					fault(fmt.Sprintf("%s[%d] sequence %d is also %s[%d]'s", at, index, seq, at, earlier), "stream sequence two notifications hold", seq)
					break
				}
				held[seq] = index
				continue
			}
			whole = false
		}
		for seq := head + 1; seq <= last; seq++ {
			if _, filled := held[seq]; !filled {
				fault(fmt.Sprintf("%s sequence %d of its window's range %d..%d holds no notification", at, seq, head+1, last), "stream sequence of the window's range no notification holds", seq)
				whole = false
			}
		}
		if !whole {
			continue
		}
		positions := make(map[int64]identifierPublishPosition, len(held))
		places := map[string]int{}
		for seq := head + 1; seq <= last; seq++ {
			source := sources[held[seq]]
			counted := source
			if source == "wake" {
				event, _ := identifierPublishEnvelope(side.calls[held[seq]])["event_id"].(string)
				counted += " " + event
			}
			places[counted]++
			positions[seq] = identifierPublishPosition{source: source, place: places[counted]}
		}
		orders[i] = positions
	}
	c.publishes = &orders
	return orders
}

// identifierWindowAnnouncement is a row of server_build_announcements a window published: its seq,
// its commit and when the announcing process found every live process serving that commit.
type identifierWindowAnnouncement struct {
	seq         int64
	commit      string
	announcedAt time.Time
}

// identifierAnnouncementsPublished is, by the event id of its envelope, each row of
// server_build_announcements d's window published: a row the window found with published_at null
// and left with published_at set to a time inside the window, as a process's publish pass sets it
// once the stream took the envelope (started.go publish, :311 at W, B and H), its seq, commit and
// announced_at as the window found them, since the announcement was written before the window.
func identifierAnnouncementsPublished(d *identifierRequestEffectDelta) map[string]identifierWindowAnnouncement {
	out := map[string]identifierWindowAnnouncement{}
	for _, row := range d.Tables["server_build_announcements"] {
		before, _ := row.Columns["before"].(map[string]any)
		after, _ := row.Columns["after"].(map[string]any)
		if before == nil || after == nil || before["published_at"] != nil {
			continue
		}
		found := true
		for _, column := range []string{"seq", "commit", "announced_at"} {
			found = found && after[column] != nil && jsonEqualExact(before[column], after[column])
		}
		number, _ := after["seq"].(json.Number)
		seq, seqErr := number.Int64()
		commit, _ := after["commit"].(string)
		announcedText, _ := after["announced_at"].(string)
		publishedText, _ := after["published_at"].(string)
		announced, announcedErr := time.Parse(time.RFC3339Nano, announcedText)
		published, publishedErr := time.Parse(time.RFC3339Nano, publishedText)
		if !found || seqErr != nil || commit == "" || announcedErr != nil || publishedErr != nil || !d.Window.contains(published) {
			continue
		}
		out[fmt.Sprintf("dispatch-server-started-%s-%d", commit, seq)] = identifierWindowAnnouncement{seq: seq, commit: commit, announcedAt: announced}
	}
	return out
}

// identifierAnnouncementEnvelope is the data of the envelope started.go's Envelope builds of a row
// of server_build_announcements (internal/dispatch/startup/started.go:331-353, shortCommit
// :356-361, at W 6cece6d2, B b8d58194 and H): event_id, source_event_id, dedupe_key and trace_id
// dispatch-server-started-<commit>-<seq>, source dispatch, topic the announcement subject, issued_at
// announced_at cut to the second in epoch milliseconds, payload_summary naming the commit's first
// seven characters, and payload the JSON text of the commit and that second (started.go Payload,
// :48-51).
func identifierAnnouncementEnvelope(a identifierWindowAnnouncement) (map[string]any, error) {
	at := a.announcedAt.UTC().Truncate(time.Second)
	payload, err := json.Marshal(struct {
		Commit    string    `json:"commit"`
		StartedAt time.Time `json:"started_at"`
	}{a.commit, at})
	if err != nil {
		return nil, err
	}
	short := a.commit
	if len(short) > 7 {
		short = short[:7]
	}
	id := fmt.Sprintf("dispatch-server-started-%s-%d", a.commit, a.seq)
	return map[string]any{
		"event_id": id, "source": "dispatch", "source_event_id": id, "topic": identifierAnnouncementSubject, "dedupe_key": id,
		"issued_at": json.Number(strconv.FormatInt(at.UnixMilli(), 10)), "payload_summary": "dispatch serves " + short + " on every server process",
		"payload": string(payload), "trace_id": id,
	}, nil
}

// identifierAnnouncementPair is the envelope data of each side's own announcement row, left first,
// that a pair of server.started notifications carries (bindAnnouncement).
type identifierAnnouncementPair [2]map[string]any

// identifierAnnouncementMembers are the members of a server.started envelope whose value each
// side's row gives it beyond its whole commit, which the binder holds as it holds any whole id:
// the second it was announced, and the commit's first seven characters, in the summary and in the
// payload beside that second.
var identifierAnnouncementMembers = map[string]bool{"issued_at": true, "payload_summary": true, "payload": true}

// bindAnnouncement holds a pair of server.started notifications at at, each a published copy of its
// side's own stored row, to the envelope its side's own started.go builds of the row of
// server_build_announcements its window published (identifierAnnouncementsPublished,
// identifierAnnouncementEnvelope), where that row's commit is the build of the side's own process,
// as the stack-build rule holds a build column (identifierEffectBuildColumns), and the side's data
// is that envelope whole. Then the members the row alone gives each side bind to its own envelope,
// in the data and in its raw bytes (announcedMember); any other pair keeps every value to the
// comparison.
func (c *identifierEffectContext) bindAnnouncement(at string, l, r map[string]any) {
	var pair identifierAnnouncementPair
	for i, side := range []struct {
		call   map[string]any
		delta  *identifierRequestEffectDelta
		answer identifierObservedAnswer
	}{{l, c.left, c.lAnswer}, {r, c.right, c.rAnswer}} {
		data, _ := side.call["data"].(map[string]any)
		envelope, _ := data["json"].(map[string]any)
		event, _ := envelope["event_id"].(string)
		row, published := identifierAnnouncementsPublished(side.delta)[event]
		build := side.answer.BuildCommit
		if side.call["subject"] != any(identifierAnnouncementSubject) || !published || build == "" || build != side.answer.BuiltCommit || row.commit != build {
			return
		}
		want, err := identifierAnnouncementEnvelope(row)
		if err != nil || !jsonEqualExact(envelope, want) {
			return
		}
		pair[i] = want
	}
	if c.announced == nil {
		c.announced = map[string]*identifierAnnouncementPair{}
	}
	c.announced[at] = &pair
}

// announcedMember is the binding bindAnnouncement gives member of a pair of server.started
// notifications at path: the member in the data, or a token of the data's raw bytes under it. Each
// side's value must be its own envelope's, whether or not the two values differ.
func (c *identifierEffectContext) announcedMember(path, member string) (identifierTimestampBinding, bool) {
	call, rest, _ := strings.Cut(path, ".")
	pair := c.announced[call]
	if pair == nil || !identifierAnnouncementMembers[member] || (rest != "data.json."+member && !strings.HasPrefix(rest, "data.raw.token[")) {
		return identifierTimestampBinding{}, false
	}
	lWant, rWant := pair[0][member], pair[1][member]
	return identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		if jsonEqualExact(left, lWant) && jsonEqualExact(right, rWant) {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "announcement", Source: "each side's own server.started envelope of the announcement row its window published"})
			return
		}
		res.differ(path+" is not its side's own server.started envelope of the announcement row its window published", identifierGeneratedFact("announcement", path, "value is not its side's own server.started envelope of its published announcement row", left, right))
	}}, true
}

// The spans the CI reconcile's listings of a workflow's runs take from their clock
// (cireconcile/ciresults.go, the same values at W 6cece6d2, B b8d58194 and H): CIResultsRetention,
// the watermark's floor (:24 at W, :23 at B and H); CIResultsSweepReach, CIResultsRerunLimit,
// CIResultsRunTimeLimit and CIResultsRetention together (:51 at W, :50 at B and H, of :32, :41 and
// :24 at W, :31, :40 and :23 at B and H); CIResultsRecentReach (:63 at W, :62 at B and H); and
// Interval, the loop's period where DISPATCH_TEST_CI_RECONCILE_INTERVAL gives none
// (cireconcile.go:127 at W, :129 at B and H), which each build reads
// (cmd/dispatch/boot_config_testing.go:32 at W, :33 at B and H) and runs the loop and bounds each
// pass at (startup_github_loops.go:98 at W, startup_application.go:59 at B and H; PassTimeout,
// cireconcile.go:140 at W, :137 at B and H; Reconciler.period, cireconcile/cireconcile.go:415 at W,
// :437 at B and H).
const (
	identifierCIResultsRetention   = 7 * 24 * time.Hour
	identifierCIResultsSweepReach  = (30+35)*24*time.Hour + identifierCIResultsRetention
	identifierCIResultsRecentReach = time.Hour
	identifierCIReconcileInterval  = 5 * time.Minute
)

// identifierRunsListingPath is the escaped path of a listing of one workflow's runs
// (/repos/{owner}/{repo}/actions/workflows/{workflow_path}/runs).
var identifierRunsListingPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/[^/]+/runs$`)

// identifierRunsListingCreated is the created member of a call that lists a workflow's runs.
func identifierRunsListingCreated(call map[string]any) (string, bool) {
	path, _ := call["escaped_path"].(string)
	query, _ := call["query"].(map[string]any)
	values, _ := query["created"].([]any)
	if !identifierRunsListingPath.MatchString(path) || len(values) != 1 {
		return "", false
	}
	created, ok := values[0].(string)
	return created, ok
}

// bindRunsListing binds two paired listings of a workflow's runs: the created=<since>..<until>
// member fetchWorkflowRunsPage formats from the two ends it is handed (delivery/github_runs.go:264
// at W 6cece6d2, :317 at B b8d58194, :355 at H), the raw query and request URI that carry it, each
// byte of which outside the range compares exactly, and the time its GitHub front received the
// call (received_at). Each side's range and receive time bind to its own side's code and window,
// both sides' to one form of that code (identifierRunsListingOwn), whether or not the two sides'
// values are equal: two equal ranges are not both their own. It binds only where both windows
// carry their stacks' settings.
func (c *identifierEffectContext) bindRunsListing(at string, l, r map[string]any, times map[string]identifierTimestampBinding) {
	lCreated, lok := identifierRunsListingCreated(l)
	rCreated, rok := identifierRunsListingCreated(r)
	if !lok || !rok || c.left.Settings == nil || c.right.Settings == nil {
		return
	}
	lWin, rWin, _ := c.windows()
	lReceived, rReceived := identifierCallReceivedAt(l), identifierCallReceivedAt(r)
	own := func() error {
		lPeriod, lErr := identifierSettingDuration(c.left.Settings, identifierCIReconcileIntervalSetting, identifierCIReconcileInterval)
		rPeriod, rErr := identifierSettingDuration(c.right.Settings, identifierCIReconcileIntervalSetting, identifierCIReconcileInterval)
		if lErr != nil || rErr != nil {
			return fmt.Errorf("%s: left %v, right %v", identifierCIReconcileIntervalSetting, lErr, rErr)
		}
		lForm, lErr := identifierRunsListingOwn(lCreated, lReceived, lWin, lPeriod)
		rForm, rErr := identifierRunsListingOwn(rCreated, rReceived, rWin, rPeriod)
		switch {
		case lErr != nil || rErr != nil:
			return fmt.Errorf("left %v, right %v", lErr, rErr)
		case lForm != rForm:
			return fmt.Errorf("the left is a %s listing and the right a %s one", lForm, rForm)
		}
		return nil
	}
	const source = "each end of each side's range from its own CI reconcile's code and clock, before its front received the call"
	for _, member := range []string{"query.created[0]", "received_at"} {
		times[at+"."+member] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			if err := own(); err != nil {
				res.differ(fmt.Sprintf("%s created range is not its own side's: %v", path, err), identifierGeneratedFact("runs-listing", path, "created range is not its own side's", left, right))
				return
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "runs-listing", Source: source})
		}}
	}
	lEscaped, rEscaped := url.QueryEscape(lCreated), url.QueryEscape(rCreated)
	for _, member := range []string{"raw_query", "request_uri"} {
		times[at+"."+member] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			lb, _ := identifierEffectBytes(left)
			rb, _ := identifierEffectBytes(right)
			err := own()
			if err == nil && (strings.Count(string(lb), lEscaped) != 1 || strings.Replace(string(lb), lEscaped, rEscaped, 1) != string(rb)) {
				err = fmt.Errorf("the bytes differ outside the created range")
			}
			if err != nil {
				res.differ(fmt.Sprintf("%s created range is not its own side's: %v", path, err), identifierGeneratedFact("runs-listing", path, "created range is not its own side's", left, right))
				return
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "runs-listing", Source: source})
		}}
	}
}

// identifierMergedWindowPattern is the merged: window of the merged search's query, each bound UTC
// RFC3339 seconds (delivery/github_prs.go:537 mergedPullRequestQuery, at B b8d58194 and H).
var identifierMergedWindowPattern = regexp.MustCompile(` merged:(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)\.\.(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ)`)

// identifierPassCallWindow is the window a reconcile pass's GitHub call asks for: a workflow runs
// listing's created window, with the workflow path it lists (delivery/github_runs.go:317-319 at B
// b8d58194, :355-357 at H), or the merged search's merged: window, with no path.
type identifierPassCallWindow struct {
	WorkflowPath string
	Window       identifierWindowFragment
}

func identifierPassCallWindowOf(call map[string]any) (identifierPassCallWindow, bool) {
	if uri, ok := identifierEffectBytes(call["request_uri"]); ok {
		if created, err := identifierTargetWindows(string(uri)); err == nil && len(created) == 1 {
			return identifierPassCallWindow{WorkflowPath: created[0].WorkflowPath, Window: created[0].Window}, true
		}
	}
	q, _ := identifierJSONPathValue(call, "$.payload.json.variables.q")
	if text, ok := q.(string); ok && call["escaped_path"] == "/graphql" {
		if match := identifierMergedWindowPattern.FindStringSubmatch(text); match != nil {
			return identifierPassCallWindow{Window: identifierWindowFragment{From: match[1], To: match[2]}}, true
		}
	}
	return identifierPassCallWindow{}, false
}

// explained is nil where a sample of pass asks for w, by the derivation the observed rows' texts
// take (identifierPassSamples): a created window by a step that reads its workflow
// (identifierCreatedSamples), and a merged: window by the merged search's step, whole or halved
// (identifierRegularSamples).
func (w identifierPassCallWindow) explained(pass *identifierReconcilePass) error {
	within, err := identifierPassWithin(pass, "GitHub call's window")
	if err != nil {
		return err
	}
	var samples identifierSampleSet
	if w.WorkflowPath != "" {
		samples, err = identifierCreatedSamples([]identifierTargetCreated{{WorkflowPath: w.WorkflowPath, Window: w.Window}}, pass, within)
		if err != nil {
			return err
		}
	}
	for _, step := range pass.Steps {
		if w.WorkflowPath != "" || !strings.HasPrefix(step.Step, "merged_pull_requests/") {
			continue
		}
		stepSamples, err := identifierRegularSamples(w.Window, step, within)
		if err != nil {
			return err
		}
		samples = append(samples, stepSamples...)
	}
	if len(samples) == 0 {
		return fmt.Errorf("no sample of its pass in [%s, %s] asks for %s..%s", within.From.Format(time.RFC3339Nano), within.To.Format(time.RFC3339Nano), w.Window.From, w.Window.To)
	}
	return nil
}

// replaced is value, a text or the bytes of a call that asks for w, with w's window, as the call
// carries it decoded or query-escaped, put for to's; false where value carries it neither way.
func (w identifierPassCallWindow) replaced(value any, to identifierPassCallWindow) (string, bool) {
	text, ok := value.(string)
	if raw, isBytes := identifierEffectBytes(value); isBytes {
		text, ok = string(raw), true
	}
	from, into := w.Window.From+".."+w.Window.To, to.Window.From+".."+to.Window.To
	if !ok || !strings.Contains(text, from) && !strings.Contains(text, url.QueryEscape(from)) {
		return "", false
	}
	return strings.ReplaceAll(strings.ReplaceAll(text, from, into), url.QueryEscape(from), url.QueryEscape(into)), true
}

// bindPassCall binds, in a window whose answer names each side's witnessed reconcile pass
// (identifierComparisonConfig.EffectPasses), two paired GitHub calls of those passes that ask for
// a window, whether or not the two sides' windows are equal: a runs listing's created window in its
// created query member, raw query and request URI, and the merged search's merged: window in its
// query variable and body. Each side's window must be one a sample of its own pass asks for
// (identifierPassCallWindow.explained), and each member must be the left's with its window put
// for the right's, so a window of another pass, or one shifted, fails.
func (c *identifierEffectContext) bindPassCall(at string, l, r map[string]any, times map[string]identifierTimestampBinding) {
	lp, rp := c.cfg.EffectPasses[0], c.cfg.EffectPasses[1]
	lw, lok := identifierPassCallWindowOf(l)
	rw, rok := identifierPassCallWindowOf(r)
	if lp == nil && rp == nil || !lok && !rok {
		return
	}
	members := []string{"payload.json.variables.q", "payload.raw"}
	if lw.WorkflowPath != "" || rw.WorkflowPath != "" {
		members = []string{"query.created[0]", "raw_query", "request_uri"}
	}
	for _, member := range members {
		times[at+"."+member] = identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
			var err error
			switch {
			case !lok || !rok:
				err = fmt.Errorf("one side's call asks for no pass window")
			case lw.WorkflowPath != rw.WorkflowPath:
				err = fmt.Errorf("the two sides list %q and %q", lw.WorkflowPath, rw.WorkflowPath)
			}
			if err == nil {
				if lErr := lw.explained(lp); lErr != nil {
					err = fmt.Errorf("left %w", lErr)
				} else if rErr := rw.explained(rp); rErr != nil {
					err = fmt.Errorf("right %w", rErr)
				}
			}
			if err == nil {
				want, _ := rw.replaced(right, rw)
				if bound, ok := lw.replaced(left, rw); !ok || bound != want {
					err = fmt.Errorf("differs outside its pass window")
				}
			}
			if err != nil {
				res.differ(fmt.Sprintf("%s pass window is not its own pass's: %v", path, err), identifierGeneratedFact("pass-window", path, "pass window is not its own pass's", left, right))
				return
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "pass-window",
				Source: "the window each side's own reconcile pass asks for; left " + lp.summary(nil) + "; right " + rp.summary(nil)})
		}}
	}
}

// bindPassRow binds, in a window whose answer names each side's witnessed reconcile pass
// (identifierComparisonConfig.EffectPasses), each text of a row's image after the window that
// prints a pass time (identifierPrintsPassValue) through the two passes, as the observed rows bind
// theirs (identifierFragmentBinding), each such text of its image before the window through the
// earlier pass whose writes of the row's table the window found on each side (EffectPriorPasses),
// and a runs backfill's progress through after the window as the row each side's pass left
// (identifierBackfillThroughBinding).
func (c *identifierEffectContext) bindPassRow(root, table string, l, r map[string]any, times map[string]identifierTimestampBinding) {
	lp, rp := c.cfg.EffectPasses[0], c.cfg.EffectPasses[1]
	prior := func(side int) *identifierReconcilePass {
		if pass, ok := c.cfg.EffectPriorPasses[side][table]; ok {
			return pass
		}
		return c.cfg.EffectPriorPasses[side][""]
	}
	for image, passes := range map[string][2]*identifierReconcilePass{"after": c.cfg.EffectPasses, "before": {prior(0), prior(1)}} {
		if passes[0] == nil && passes[1] == nil {
			continue
		}
		found := map[string]bool{}
		identifierFragmentPaths(root+"."+image, l[image], found)
		identifierFragmentPaths(root+"."+image, r[image], found)
		for path := range found {
			times[path] = identifierFragmentBinding(passes[0], passes[1])
		}
	}
	if lp == nil && rp == nil {
		return
	}
	lAfter, _ := l["after"].(map[string]any)
	rAfter, _ := r["after"].(map[string]any)
	if step, _ := lAfter["step"].(string); table == "delivery_reconcile_progress" && strings.HasPrefix(step, "backfill/") {
		times[root+".after.through"] = identifierBackfillThroughBinding(lp, rp, lAfter, rAfter)
	}
}

// identifierBackfillThroughBinding binds a runs backfill's progress through after a window, on
// each side, to the row that side's pass left (identifierReconcileStep.Backfill), which a walk of
// whole windows from the row it found reaches (identifierBackfillWindows): a through of another
// pass, or one shifted, fails. lAfter and rAfter are the two rows after the window.
func identifierBackfillThroughBinding(lp, rp *identifierReconcilePass, lAfter, rAfter map[string]any) identifierTimestampBinding {
	explain := func(value any, image map[string]any, pass *identifierReconcilePass) (string, error) {
		text, _ := value.(string)
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return "", fmt.Errorf("holds no time")
		}
		within, err := identifierPassWithin(pass, "backfill progress")
		if err != nil {
			return "", err
		}
		for _, step := range pass.Steps {
			if step.Backfill == nil || step.Step != image["step"] || step.ProgressScope != image["scope"] {
				continue
			}
			_, _, samples, err := identifierBackfillWindows(step, within)
			if err != nil {
				return "", err
			}
			if !at.Equal(step.Backfill.After.Through) {
				return "", fmt.Errorf("is not the through %s its pass left", step.Backfill.After.Through.UTC().Format(time.RFC3339Nano))
			}
			return pass.summary(samples), nil
		}
		return "", fmt.Errorf("its pass walks no %v backfill of scope %v", image["step"], image["scope"])
	}
	return identifierTimestampBinding{Derived: func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		lsum, err := explain(left, lAfter, lp)
		if err != nil {
			res.differ(path+" left "+err.Error(), identifierGeneratedFact("backfill-through", path, err.Error(), left, right))
			return
		}
		rsum, err := explain(right, rAfter, rp)
		if err != nil {
			res.differ(path+" right "+err.Error(), identifierGeneratedFact("backfill-through", path, err.Error(), left, right))
			return
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "backfill-through",
			Source: "delivery/reconcile_backfill.go backfillRuns's through from the delivery_reconcile_progress row each side's pass left; left " + lsum + "; right " + rsum})
	}}
}

// identifierCallReceivedAt is the time a call's front received it (identifierCapturedRequest's
// ReceivedAt), zero where the front kept none.
func identifierCallReceivedAt(call map[string]any) time.Time {
	text, _ := call["received_at"].(string)
	at, _ := time.Parse(time.RFC3339Nano, text)
	return at
}

// identifierRunsListingOwn is the form of the code that wrote created, a listing's
// <since>..<until>, each end time.RFC3339 in UTC, on a side whose window is win, whose GitHub front
// received the call at received, and whose CI reconcile's period is period, or why it is no form
// of it. readCIResultsRuns takes until from the clock before it lists (cireconcile/ciresults.go:176
// at W 6cece6d2, :173 at B b8d58194 and H), so until lies in the window and is no later than the
// call's receive time, which itself lies in the window. since is a clock less a span, in one of
// three forms: recent, a process's first pass's recentSince, the clock as that pass began less the
// period and CIResultsRecentReach (r.clock().Add(-r.period() - CIResultsRecentReach), pass.go:234
// at W, :652 at B and H), so the pass's start is since plus that span, which lies in the window
// and is no later than until, since recentUntil is the until of that same pass (ciresults.go:249
// at W, :233 at B and H); sweep, until less CIResultsSweepReach (:311 at W, :295 at B and H); and
// retention, until less CIResultsRetention, where the watermark the process keeps in memory is
// earlier (:307 at W, :291 at B and H). The code reads no end from storage.
func identifierRunsListingOwn(created string, received time.Time, win identifierTimeWindow, period time.Duration) (string, error) {
	sinceText, untilText, ok := strings.Cut(created, "..")
	since, sErr := time.Parse(time.RFC3339, sinceText)
	until, uErr := time.Parse(time.RFC3339, untilText)
	if !ok || sErr != nil || uErr != nil {
		return "", fmt.Errorf("created %q is no range of two times", created)
	}
	if win.Start.IsZero() || win.End.IsZero() || received.IsZero() {
		return "", fmt.Errorf("no capture window or no receive time of the call")
	}
	if !win.contains(received) {
		return "", fmt.Errorf("the call's receive time %s is outside its window", received.Format(time.RFC3339Nano))
	}
	// The format cuts each clock sample to the second, so a sample cut to t lies in the window where
	// t plus a second is after its start; with the code's spans whole seconds, the cut keeps the
	// samples' order.
	sampled := func(t time.Time) bool { return t.Add(time.Second).After(win.Start) }
	if !sampled(until) || until.After(received) {
		return "", fmt.Errorf("until %s is outside its window or after the call's receive time", untilText)
	}
	switch {
	case since.Equal(until.Add(-identifierCIResultsSweepReach)):
		return "sweep", nil
	case since.Equal(until.Add(-identifierCIResultsRetention)):
		return "retention", nil
	}
	if began := since.Add(period + identifierCIResultsRecentReach); sampled(began) && !began.After(until) {
		return "recent", nil
	}
	return "", fmt.Errorf("since %s is no end its code takes for until %s", sinceText, untilText)
}

// identifierCallLengthOwn reports whether v, a call's Content-Length, is the length of the call's
// own captured body: a call's body is its payload's raw bytes (identifierProbeCall).
func identifierCallLengthOwn(call map[string]any, v any) bool {
	payload, _ := call["payload"].(map[string]any)
	body, ok := identifierEffectBytes(payload["raw"])
	return ok && v == any(strconv.Itoa(len(body)))
}

// identifierHeaderFirst is the first value of a captured header, by any spelling of its name.
func identifierHeaderFirst(headers map[string]any, name string) string {
	for key, values := range headers {
		if list, _ := values.([]any); strings.EqualFold(key, name) && len(list) > 0 {
			s, _ := list[0].(string)
			return s
		}
	}
	return ""
}

// sdkInvocation binds the Amz-Sdk-Invocation-Id values of two paired blob calls. The AWS SDK draws
// one UUID for each operation and sends it on every attempt of the operation (aws/middleware
// ClientRequestID), and SigV4 signs it as it signs every header but a few it ignores. Each side's
// value must be a UUID that its own call's valid signature covers and that only one operation's
// attempts carry (identifierInvocationOwn); the two bind one to one, so the attempts of one
// operation share one pair and two operations never share one.
func (c *identifierEffectContext) sdkInvocation(l, r map[string]any) func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	return func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		ls, _ := left.(string)
		rs, _ := right.(string)
		err := identifierInvocationOwn(l, ls, c.lCalls["blob"], c.cfg.Effects.S3Secret)
		if err == nil {
			err = identifierInvocationOwn(r, rs, c.rCalls["blob"], c.cfg.Effects.S3Secret)
		}
		if err == nil {
			err = c.binder.BindPair(ls, rs, "Amz-Sdk-Invocation-Id of the paired blob operation")
		}
		if err == nil {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "sdk-invocation", Source: "one blob operation's id on each side, paired one to one"})
			return
		}
		res.differ(fmt.Sprintf("%s SDK invocation id: %v", path, err), identifierGeneratedFact("sdk-invocation", path, "SDK invocation id is not one operation's own", left, right))
	}
}

// identifierInvocationOwn reports why id is not the invocation id of call's own operation: it must
// be a UUID, covered by call's valid signature under secret, and carried among the side's blob
// calls by one operation's attempts alone, numbered 1, 2, ... by their Amz-Sdk-Request header
// (aws/retry MetricsHeader), or by one call where they carry no number.
func identifierInvocationOwn(call map[string]any, id string, calls []map[string]any, secret string) error {
	if !idRefInventoryUUIDRe.MatchString(id) {
		return fmt.Errorf("not a UUID")
	}
	if err := identifierSigV4Valid(call, secret); err != nil {
		return err
	}
	headers, _ := call["headers"].(map[string]any)
	if _, signed, _, _ := identifierSigV4Fields(identifierHeaderFirst(headers, "Authorization")); !slices.Contains(strings.Split(signed, ";"), "amz-sdk-invocation-id") {
		return fmt.Errorf("no valid signature covers it")
	}
	var attempts []string
	for _, other := range calls {
		h, _ := other["headers"].(map[string]any)
		if identifierHeaderFirst(h, "Amz-Sdk-Invocation-Id") != id {
			continue
		}
		attempt := ""
		for part := range strings.SplitSeq(identifierHeaderFirst(h, "Amz-Sdk-Request"), ";") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(part), "attempt="); ok {
				attempt = v
			}
		}
		attempts = append(attempts, attempt)
	}
	if len(attempts) == 1 && attempts[0] == "" {
		return nil
	}
	for i, attempt := range attempts {
		if attempt != strconv.Itoa(i+1) {
			return fmt.Errorf("%d calls carry it that are not one operation's attempts", len(attempts))
		}
	}
	return nil
}

// identifierEnvelopeDraw reports whether s has the form of an envelope draw: id.New, sixteen random
// bytes in lowercase hex (internal/id/id.go).
func identifierEnvelopeDraw(s string) bool {
	return len(s) == 32 && strings.Trim(s, "0123456789abcdef") == ""
}

// bindEnvelopeDraws binds the source_event_id and trace_id of two paired notifications as draws of
// their envelope: contracts.MessageEnvelope draws event_id, source_event_id and trace_id together,
// each with id.New (internal/contracts/message_envelope.go:45-55). It binds them only where the
// binder holds the two event_ids from a delivery row each side's request wrote (a
// <table>_deliveries.envelope_id pair), each draw has id.New's form, and no call or row of its
// side's capture but the notification itself holds it: the notification's decoded data and its raw
// bytes are the one copy the producer makes. A draw that fails any of these stays unbound, so the
// comparison records it.
func (c *identifierEffectContext) bindEnvelopeDraws(l, r map[string]any) {
	envelope := func(call map[string]any) map[string]any {
		data, _ := call["data"].(map[string]any)
		env, _ := data["json"].(map[string]any)
		return env
	}
	lEnv, rEnv := envelope(l), envelope(r)
	lEvent, _ := lEnv["event_id"].(string)
	rEvent, _ := rEnv["event_id"].(string)
	source, bound := c.binder.match(lEvent, rEvent)
	if !bound || !strings.HasSuffix(source, "_deliveries.envelope_id") {
		return
	}
	for _, member := range []string{"source_event_id", "trace_id"} {
		lv, _ := lEnv[member].(string)
		rv, _ := rEnv[member].(string)
		if lv == rv || !identifierEnvelopeDraw(lv) || !identifierEnvelopeDraw(rv) ||
			identifierCapturePlaces(c.lCalls, c.left.Tables, lv) != 1 || identifierCapturePlaces(c.rCalls, c.right.Tables, rv) != 1 {
			continue
		}
		_ = c.binder.BindPair(lv, rv, member+" drawn with "+source)
	}
}

// bindKeyedWake binds the ids of two paired notifications that are each a copy of a wake report
// B's or H's listener names by its dedupe key (publishWakeReport and storeKeyedWake,
// cmd/listener/wake.go:475 and :616 at B b8d58194 and H). Such a report's event_id, which its
// source_event_id repeats (wakeReportEnvelope, wake.go:213-215), is identifierKeyedEventID of its
// dedupe_key, so it adds nothing once the two dedupe keys compare under the binder, as the
// comparison holds the keys themselves: each side's event_id, recomputed from its own key, binds.
// The report draws only its trace_id (id.New, wake.go:221), which binds as that report's draw
// where both have id.New's form and each side's capture holds it in that report's own copies
// alone, the notifications on a wake subject with its event_id: storeWakeCopies stores one
// envelope on the shared subject and, where the registry names the session's project, on that
// project's (wake.go:428-452). W's listener draws a wake's ids itself (identifierPublishSource), so
// a comparison with a W side binds none of them here.
func (c *identifierEffectContext) bindKeyedWake(l, r map[string]any) {
	for _, role := range identifierModeRoles[c.cfg.Mode] {
		if role != "B" && role != "H" {
			return
		}
	}
	type report struct{ key, event, trace string }
	keyed := func(call map[string]any) (report, bool) {
		subject, _ := call["subject"].(string)
		envelope := identifierPublishEnvelope(call)
		key, _ := envelope["dedupe_key"].(string)
		event, _ := envelope["event_id"].(string)
		source, _ := envelope["source_event_id"].(string)
		trace, _ := envelope["trace_id"].(string)
		return report{key, event, trace}, bus.IsLegionWakeSubject(subject) && key != "" && event == identifierKeyedEventID(key) && source == event
	}
	lReport, lok := keyed(l)
	rReport, rok := keyed(r)
	if !lok || !rok {
		return
	}
	if lReport.key != rReport.key {
		_, bound := c.binder.match(lReport.key, rReport.key)
		_, embedded := identifierEmbeddedBoundIDs(lReport.key, rReport.key, c.binder)
		if !bound && !embedded {
			return
		}
	}
	if lReport.event != rReport.event && c.binder.BindPair(lReport.event, rReport.event, "wake event_id keyed from its bound dedupe_key") != nil {
		return
	}
	copies := func(calls map[string][]map[string]any, rep report) int {
		n := 0
		for _, call := range calls["nats"] {
			subject, _ := call["subject"].(string)
			envelope := identifierPublishEnvelope(call)
			if bus.IsLegionWakeSubject(subject) && envelope["event_id"] == any(rep.event) && envelope["trace_id"] == any(rep.trace) {
				n++
			}
		}
		return n
	}
	if lReport.trace == rReport.trace || !identifierEnvelopeDraw(lReport.trace) || !identifierEnvelopeDraw(rReport.trace) ||
		identifierCapturePlaces(c.lCalls, c.left.Tables, lReport.trace) != copies(c.lCalls, lReport) ||
		identifierCapturePlaces(c.rCalls, c.right.Tables, rReport.trace) != copies(c.rCalls, rReport) {
		return
	}
	_ = c.binder.BindPair(lReport.trace, rReport.trace, "trace_id drawn with keyed wake "+lReport.event)
}

// identifierCapturePlaces counts the calls and table rows of one side's capture that hold value in
// any string or stored bytes.
func identifierCapturePlaces(calls map[string][]map[string]any, tables map[string][]r4TableRow, value string) int {
	var holds func(v any) bool
	holds = func(v any) bool {
		switch tv := v.(type) {
		case string:
			return strings.Contains(tv, value)
		case []byte:
			return bytes.Contains(tv, []byte(value))
		case identifierRawJSONBytes:
			return bytes.Contains(tv, []byte(value))
		case map[string]any:
			for _, child := range tv {
				if holds(child) {
					return true
				}
			}
		case []any:
			for _, child := range tv {
				if holds(child) {
					return true
				}
			}
		}
		return false
	}
	places := 0
	for _, log := range calls {
		for _, call := range log {
			if holds(call) {
				places++
			}
		}
	}
	for _, rows := range tables {
		for _, row := range rows {
			if holds(row.Columns) {
				places++
			}
		}
	}
	return places
}

// identifierRequestDigest is the request_digest a keyed write stores for sent, as
// api/request_keys.go computes it: sha256, in hex, over writeRequestFields' fields, each prefixed
// with its length as a uvarint - the method, the route pattern, each path wildcard's value
// (patternWildcards), the query re-encoded and the media type less a multipart boundary - then the
// body as bodyDigest writes it, each multipart boundary masked. The warning release, main and this
// head compute it alike; a build that computed it otherwise would fail this recomputation, never
// pass it. A request naming a run (contracts.GoingRunHeader) adds a field first that sent does not
// hold, so its stored digest is not this one.
func identifierRequestDigest(sent identifierSentRequest) (string, error) {
	values, err := identifierPathValues(sent.Pattern, sent.Path)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	field := func(value string) {
		var length [binary.MaxVarintLen64]byte
		digest.Write(length[:binary.PutUvarint(length[:], uint64(len(value)))])
		io.WriteString(digest, value)
	}
	field(sent.Method)
	field(sent.Pattern)
	for _, value := range values {
		field(value)
	}
	query, _ := url.ParseQuery(sent.RawQuery)
	field(query.Encode())
	contentType, body := identifierDigestedBody(sent)
	field(contentType)
	digest.Write(body)
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// identifierPathValues is each wildcard value of path under pattern, in the pattern's order, as
// net/http's ServeMux gives PathValue it: a segment unescaped, a {name...} wildcard the rest of the
// path unescaped, a segment that does not unescape as it is, and {$} no value.
func identifierPathValues(pattern, path string) ([]string, error) {
	unescape := func(s string) string {
		if v, err := url.PathUnescape(s); err == nil {
			return v
		}
		return s
	}
	rest := strings.TrimPrefix(path, "/")
	var values []string
	for segment := range strings.SplitSeq(strings.TrimPrefix(pattern, "/"), "/") {
		wildcard := len(segment) >= 3 && segment[0] == '{' && segment[len(segment)-1] == '}'
		if wildcard {
			switch name := segment[1 : len(segment)-1]; {
			case name == "$":
				return values, nil
			case strings.HasSuffix(name, "..."):
				return append(values, unescape(rest)), nil
			}
		}
		head, tail, found := strings.Cut(rest, "/")
		if head == "" && !found && segment != "" {
			return nil, fmt.Errorf("path %q is shorter than pattern %q", path, pattern)
		}
		if wildcard {
			values = append(values, unescape(head))
		}
		rest = tail
	}
	return values, nil
}

// identifierDigestedBody is the media type writeRequestFields digests for sent and the body bytes
// bodyDigest writes: a multipart boundary dropped from the one and masked in the other.
func identifierDigestedBody(sent identifierSentRequest) (string, []byte) {
	contentType := strings.TrimSpace(sent.ContentType)
	mediaType, parameters, err := mime.ParseMediaType(contentType)
	if err != nil {
		return contentType, sent.Body
	}
	body := sent.Body
	if boundary := parameters["boundary"]; strings.HasPrefix(mediaType, "multipart/") && boundary != "" {
		body = bytes.ReplaceAll(body, []byte(boundary), []byte("\x00boundary\x00"))
	}
	delete(parameters, "boundary")
	return mime.FormatMediaType(mediaType, parameters), body
}

// identifierSentRequestsBind reports why two sent requests are not one request up to the pairs the
// binder holds: one method, route and digested media type, a path and query equal or differing
// only by bound pairs, and bodies that, as the digest reads them, are equal or one JSON text up to
// bound pairs.
func identifierSentRequestsBind(l, r identifierSentRequest, binder *identifierIDBinder) error {
	if l.Method != r.Method || l.Pattern != r.Pattern {
		return fmt.Errorf("the requests are of two routes")
	}
	lType, lBody := identifierDigestedBody(l)
	rType, rBody := identifierDigestedBody(r)
	if lType != rType {
		return fmt.Errorf("the requests are of two media types")
	}
	for _, p := range [][2]string{{l.Path, r.Path}, {l.RawQuery, r.RawQuery}} {
		if p[0] == p[1] {
			continue
		}
		if _, ok := binder.match(p[0], p[1]); ok {
			continue
		}
		if _, ok := identifierEmbeddedBoundIDs(p[0], p[1], binder); !ok {
			return fmt.Errorf("the paths or queries differ outside the pairs the binder holds")
		}
	}
	if bytes.Equal(lBody, rBody) {
		return nil
	}
	if !compareIdentifierRawJSON("sent.body", lBody, rBody, identifierObservedAnswer{}, identifierObservedAnswer{}, identifierComparisonConfig{IDBinder: binder}, &identifierComparisonResult{}) {
		return fmt.Errorf("the bodies differ outside the pairs the binder holds")
	}
	return nil
}

// amzDate binds two SigV4 request times each inside its own side's capture window, to the second.
func (c *identifierEffectContext) amzDate(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
	lWin, rWin, ok := c.windows()
	inside := func(v any, win identifierTimeWindow) bool {
		s, _ := v.(string)
		at, err := time.Parse("20060102T150405Z", s)
		return err == nil && win.containsHTTPDate(at)
	}
	if ok && inside(left, lWin) && inside(right, rWin) {
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "timestamp", Source: "SigV4 request time in the capture window"})
		return
	}
	res.differ(path+" SigV4 request time outside the capture window", identifierGeneratedFact("timestamp", path, "SigV4 request time outside the capture window", left, right))
}

// identifierEffectBindings binds a differing value of a raw JSON token: through the effect
// context where the comparison carries one, and otherwise only to a pair the binder holds.
func identifierEffectBindings(path, member string, left, right any, cfg identifierComparisonConfig, ids map[string]string, times map[string]identifierTimestampBinding) {
	if cfg.effect != nil {
		cfg.effect.bind(path, member, "", left, right, nil, nil, identifierEffectSent, ids, times)
		return
	}
	ls, lok := jsonScalarString(left)
	rs, rok := jsonScalarString(right)
	if lok && rok && cfg.IDBinder != nil {
		if source, ok := cfg.IDBinder.match(ls, rs); ok {
			ids[path] = source
		}
	}
}

// pairRows pairs each row one side's request stored with the row the other side's request stored
// in its place, where no key or binding pairs them yet, and binds the identity (primary key) of
// each pair: a row is its own identity's source. Rows pair where their contents agree once each
// generated value is set aside (rowSignature), and only one-to-one; a group of rows alike pairs in
// each side's own order (identifierSortAlike) and is left unpaired where none orders it strictly.
// Pairing only proposes rows: every column of a pair is then compared exactly, under the bindings
// it may use. Binding one table's identities can pair another table's rows, so it repeats while a
// pass pairs a row by a pair the binder did not hold: each such pass binds a new pair of the rows' own
// values, of which there are finitely many, so it ends. A bind after which the left row's key still
// resolves to no key of the right row (resolveR4RightRowKey) pairs nothing and is a difference
// (identifierUnresolvedRowPair). A dpop_proofs row pairs only as its own request's proof
// (pairOwnProofs): its key holds the request's URL, whose generated ids the signature sets aside, so
// a signature would pair the proofs of two requests to different paths.
func (c *identifierEffectContext) pairRows(res *identifierComparisonResult) {
	left, right, binder := c.left.Tables, c.right.Tables, c.binder
	for progress := true; progress; {
		progress = false
		for _, table := range sortedMapKeys(left, right) {
			if table == "dpop_proofs" {
				continue
			}
			rByKey, dup := indexR4TableRows(right[table])
			if dup != "" {
				continue
			}
			matched := map[string]bool{}
			var lFree []r4TableRow
			for _, row := range left[table] {
				if key, ok := resolveR4RightRowKey(table, row.Key, rByKey, binder); ok {
					matched[key] = true
					continue
				}
				lFree = append(lFree, row)
			}
			lGroups := map[string][]r4TableRow{}
			for _, row := range lFree {
				sig := c.rowSignature(table, row, true)
				lGroups[sig] = append(lGroups[sig], row)
			}
			rGroups := map[string][]r4TableRow{}
			for _, row := range right[table] {
				if !matched[row.Key] {
					sig := c.rowSignature(table, row, false)
					rGroups[sig] = append(rGroups[sig], row)
				}
			}
			for _, sig := range slices.Sorted(maps.Keys(lGroups)) {
				ls, rs := lGroups[sig], rGroups[sig]
				if len(ls) != len(rs) {
					continue
				}
				if len(ls) > 1 && (!identifierSortAlike(table, ls, left) || !identifierSortAlike(table, rs, right)) {
					continue
				}
				for i := range ls {
					records, fresh := identifierBindRowIdentity(table, ls[i], rs[i], binder)
					if !fresh {
						continue
					}
					if key, ok := resolveR4RightRowKey(table, ls[i].Key, rByKey, binder); !ok || key != rs[i].Key {
						identifierUnresolvedRowPair(table, ls[i].Key, rs[i].Key, binder, res)
						continue
					}
					res.Bindings = append(res.Bindings, records...)
					progress = true
				}
			}
		}
	}
}

// identifierUnresolvedRowPair records two rows pairRows proposed and bound whose left key the binder
// still writes as no key of the right row: it names the table, both keys and each key part the
// binder rewrote away from the right row's, with the source of the pair it rewrote it by.
func identifierUnresolvedRowPair(table, lKey, rKey string, binder *identifierIDBinder, res *identifierComparisonResult) {
	candidate, rewrites := r4BoundRowKey(table, lKey, binder)
	right := map[string]string{}
	for part := range strings.SplitSeq(rKey, ",") {
		column, value, _ := strings.Cut(part, "=")
		right[column] = value
	}
	var parts []string
	for _, w := range rewrites {
		if right[w.column] != w.right {
			parts = append(parts, fmt.Sprintf("%s=%s as %s=%s (%s)", w.column, w.left, w.column, w.right, w.source))
		}
	}
	why := "the binder rewrote no key part away from the right row's"
	if len(parts) > 0 {
		why = "the binder rewrote " + strings.Join(parts, ", ")
	}
	at := fmt.Sprintf("table:%s[%s]", table, lKey)
	res.differ(fmt.Sprintf("%s pairs by its columns with the right row [%s], but its key resolves to [%s]: %s", at, rKey, candidate, why), identifierDifferenceFact{
		Kind: "row-pairing", Location: at, Detail: "the row's key resolves to no key of the row it pairs with",
		Left: identifierFactOf(lKey), Right: identifierFactOf(rKey),
	})
}

// identifierSortAlike orders a group of one side's rows that are alike once their generated values
// are set aside, and reports false where nothing orders it strictly: by their serial keys, the
// side's own insertion order; for graph_nodes, which has none, by the least graph_tuples.seq
// among the side's tuples that names each node (identifierSortByNamingTuples), each paired node's
// identity then binding every tuple that names it, so a pairing the two orders disagree on fails at
// the tuples; and for rows of a table with no primary key, by the seq each holds
// (identifierSortKeylessBySeq), each pair's columns then comparing exactly under the pairs the
// binder holds, so a pairing the two orders disagree on fails at the ids those rows name, as a
// comment_list_marks row's comment_id.
func identifierSortAlike(table string, rows []r4TableRow, tables map[string][]r4TableRow) bool {
	if identifierSortBySerialKey(rows) || identifierSortKeylessBySeq(rows) {
		return true
	}
	return table == "graph_nodes" && identifierSortByNamingTuples(rows, tables["graph_tuples"])
}

// identifierSortKeylessBySeq orders rows of a table with no primary key by the integer seq each
// row's own image holds, and reports false where a row is keyed, holds no such seq, or shares its
// seq with another. A comment_list_marks row's seq is the watermark value its write raised its
// list to (store/migrations/20261213074229_comment_list_marks.up.sql:57-83, the same at B b8d58194
// and H), so a reply's marks of itself and of the comment it answers, which one transaction's
// deferred triggers write (:87-116), stand in the order those triggers ran on each side.
func identifierSortKeylessBySeq(rows []r4TableRow) bool {
	keys := make([]int64, len(rows))
	taken := map[int64]bool{}
	for i, row := range rows {
		if !identifierKeylessKey(row.Key) {
			return false
		}
		n, ok := identifierRowImage(row)["seq"].(json.Number)
		if !ok {
			return false
		}
		v, err := n.Int64()
		if err != nil || taken[v] {
			return false
		}
		taken[v] = true
		keys[i] = v
	}
	identifierSortRowsBy(rows, keys)
	return true
}

// identifierSortByNamingTuples orders graph_nodes rows by the least seq of the tuples that name each
// node as their from or to end, the order the writer stated the nodes in, and reports false where a
// node no tuple names or two nodes share their least tuple.
func identifierSortByNamingTuples(nodes, tuples []r4TableRow) bool {
	least := map[[2]string]int64{}
	for _, tuple := range tuples {
		image := identifierRowImage(tuple)
		n, _ := image["seq"].(json.Number)
		seq, err := n.Int64()
		if err != nil {
			continue
		}
		for _, end := range [][2]string{{"from_kind", "from_id"}, {"to_kind", "to_id"}} {
			kind, _ := image[end[0]].(string)
			id, _ := image[end[1]].(string)
			if cur, has := least[[2]string{kind, id}]; !has || seq < cur {
				least[[2]string{kind, id}] = seq
			}
		}
	}
	keys := make([]int64, len(nodes))
	taken := map[int64]bool{}
	for i, node := range nodes {
		image := identifierRowImage(node)
		kind, _ := image["kind"].(string)
		id, _ := image["id"].(string)
		seq, named := least[[2]string{kind, id}]
		if !named || taken[seq] {
			return false
		}
		taken[seq] = true
		keys[i] = seq
	}
	identifierSortRowsBy(nodes, keys)
	return true
}

// identifierRowKeyColumns is the primary-key columns of a row as identifierRequestEffectsDelta
// writes its key: "column=value" joined by commas.
func identifierRowKeyColumns(key string) []string {
	var cols []string
	for part := range strings.SplitSeq(key, ",") {
		col, _, ok := strings.Cut(part, "=")
		if !ok || !isSafeSQLIdent(col) {
			return nil
		}
		cols = append(cols, col)
	}
	return cols
}

func identifierRowImage(row r4TableRow) map[string]any {
	if after, ok := row.Columns["after"].(map[string]any); ok {
		return after
	}
	before, _ := row.Columns["before"].(map[string]any)
	return before
}

// identifierSortBySerialKey orders rows by their one integer key column, and reports false where a
// row's key is not one integer.
func identifierSortBySerialKey(rows []r4TableRow) bool {
	keys := make([]int64, len(rows))
	for i, row := range rows {
		cols := identifierRowKeyColumns(row.Key)
		if len(cols) != 1 {
			return false
		}
		n, ok := identifierRowImage(row)[cols[0]].(json.Number)
		if !ok {
			return false
		}
		v, err := n.Int64()
		if err != nil {
			return false
		}
		keys[i] = v
	}
	identifierSortRowsBy(rows, keys)
	return true
}

// identifierSortRowsBy orders rows in place by keys, each row's own.
func identifierSortRowsBy(rows []r4TableRow, keys []int64) {
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(keys[a], keys[b]) })
	sorted := make([]r4TableRow, len(rows))
	for i, at := range order {
		sorted[i] = rows[at]
	}
	copy(rows, sorted)
}

// identifierBindRowIdentity binds each key column whose values differ between two rows pairRows
// proposes, as its own table and column's pair, and refuses the rows where a pair breaks the
// binder's one-to-one rule: a decimal-integer key's within its own table and column (the binder's
// key pairs), any other key's across every value the binder holds. It reports true only where it
// bound a pair the binder did not hold: pairRows repeats while a pass binds a new pair, and a pair
// it held already would repeat it without end.
func identifierBindRowIdentity(table string, l, r r4TableRow, binder *identifierIDBinder) ([]identifierBindingRecord, bool) {
	cols := identifierRowKeyColumns(l.Key)
	if len(cols) == 0 {
		return identifierBindKeylessRows(table, l, r, binder)
	}
	if !slices.Equal(cols, identifierRowKeyColumns(r.Key)) {
		return nil, false
	}
	lImage, rImage := identifierRowImage(l), identifierRowImage(r)
	// An R4 observation names a table it read at an earlier step after that step ("first|events"),
	// whose key is still that table's (identifierMemberHoldsIDKind).
	own := table[strings.LastIndexByte(table, '|')+1:]
	type pair struct{ l, r, source, kind string }
	var pairs []pair
	for _, col := range cols {
		lv, lok := jsonScalarString(lImage[col])
		rv, rok := jsonScalarString(rImage[col])
		if !lok || !rok {
			return nil, false
		}
		if lv != rv {
			p := pair{l: lv, r: rv, source: table + "." + col}
			if identifierDecimalInteger(lv) && identifierDecimalInteger(rv) {
				p.kind = own + "." + col
			}
			pairs = append(pairs, p)
		}
	}
	probe := newIdentifierIDBinder()
	maps.Copy(probe.leftToRight, binder.leftToRight)
	maps.Copy(probe.rightToLeft, binder.rightToLeft)
	for _, p := range pairs {
		if p.kind != "" {
			if !binder.keyFree(p.kind, p.l, p.r) {
				return nil, false
			}
			continue
		}
		if err := probe.BindPair(p.l, p.r, p.source); err != nil {
			return nil, false
		}
	}
	var records []identifierBindingRecord
	fresh := false
	for _, p := range pairs {
		if p.kind != "" {
			fresh = binder.bindKey(p.kind, p.l, p.r) || fresh
		} else if _, held := binder.match(p.l, p.r); !held {
			fresh = true
		}
		// A key pair is written among the values too where no value there holds either number,
		// so a reader that looks a value up there finds it.
		_ = binder.BindPair(p.l, p.r, p.source)
		records = append(records, identifierBindingRecord{Path: fmt.Sprintf("table:%s[%s]", table, l.Key), Kind: "row-identity", Source: p.source})
	}
	return records, fresh
}

// identifierBindKeylessRows binds two rows of a table with no primary key that row pairing proposes
// one to one by their columns once each generated value is set aside (pairRows): each row's key is
// the digest of its own image (identifierKeylessRowKey), and the binder then holds the two keys as
// one row, so the pair resolves (resolveR4RightRowKey) and its columns are compared. Each sequence
// or id number the row holds (identifierGeneratedNumberMember) binds pairwise, as a keyed row's
// key columns do: comment_list_marks.seq, the watermark value its write raised the list to
// (store/migrations/20261213074229_comment_list_marks.up.sql:36), is such a column of a keyless
// table. It reports, as identifierBindRowIdentity does, whether it bound a pair the binder did not
// hold.
func identifierBindKeylessRows(table string, l, r r4TableRow, binder *identifierIDBinder) ([]identifierBindingRecord, bool) {
	for _, row := range []r4TableRow{l, r} {
		key, err := identifierKeylessRowKey(identifierRowImage(row))
		if err != nil || !identifierKeylessKey(row.Key) || key != row.Key {
			return nil, false
		}
	}
	type pair struct{ l, r, source string }
	pairs := []pair{{l.Key, r.Key, table + " row"}}
	lImage, rImage := identifierRowImage(l), identifierRowImage(r)
	for _, col := range slices.Sorted(maps.Keys(lImage)) {
		lv, lok := lImage[col].(json.Number)
		rv, rok := rImage[col].(json.Number)
		if lok && rok && lv != rv && identifierGeneratedNumberMember(col, nil) {
			pairs = append(pairs, pair{lv.String(), rv.String(), table + "." + col})
		}
	}
	probe := newIdentifierIDBinder()
	maps.Copy(probe.leftToRight, binder.leftToRight)
	maps.Copy(probe.rightToLeft, binder.rightToLeft)
	for _, p := range pairs {
		if err := probe.BindPair(p.l, p.r, p.source); err != nil {
			return nil, false
		}
	}
	records := make([]identifierBindingRecord, 0, len(pairs))
	fresh := false
	for _, p := range pairs {
		if _, held := binder.match(p.l, p.r); !held {
			fresh = true
		}
		_ = binder.BindPair(p.l, p.r, p.source)
		records = append(records, identifierBindingRecord{Path: fmt.Sprintf("table:%s[%s]", table, l.Key), Kind: "row-identity", Source: p.source})
	}
	return records, fresh
}

// identifierGeneratedNumberMember reports whether a number under member is one a database
// generates for its own rows, which each side draws for itself: a key column's (keyCols), an id or
// a sequence.
func identifierGeneratedNumberMember(member string, keyCols []string) bool {
	return slices.Contains(keyCols, member) || member == "id" || member == "seq" || member == "source_event" ||
		strings.HasSuffix(member, "_id") || strings.HasSuffix(member, "_seq")
}

// identifierIDKindHolders names, for a kind of generated integer id a bound pair can carry, each
// member besides the kind's own column that holds an id of that kind. The schema is the same at W
// 6cece6d2, B b8d58194 and H (store/migrations). An events.id is held by:
//   - event_id: 0154_suggestion_outcome_cursor.up.sql:17, 20261101180039_comment_fallback_copies.up.sql:32,
//     20261116085957_project_access_changes.up.sql:23, 20261118115645_block_index_event_cursors.up.sql:45,50,
//     20261119050003_word_questions.up.sql:41,73, 20261120021308_search_text_versions.up.sql:73,90,
//     20261124134448_outbox_role_copy_expiries.up.sql:44,69 and 20261207134734_event_write_ids.up.sql:39,
//     and role.undelivered's payload (model/model.go:2176 at W, :2310 at B and H);
//   - source_event: 20261109013400_graph_store.up.sql:45,60, 20261112024320_priority_nodes.up.sql:50,63 and
//     20261116235202_workflow_nodes.up.sql:40,53;
//   - source_seq, the global events.id and not the owner's events.seq (0032_refs_provenance.up.sql:3-11,
//     0121_block_graph.up.sql:41, 0142_item_blocks.up.sql:109,123, 20261101143211_ask_blocks.up.sql:89), and
//     legacy_source_seq (20261109013400_graph_store.up.sql:61);
//   - event_ids, a write answer's write_recipients (model/write_recipients.go:8 at B and H; W has none);
//   - opened_event_id, an opened ask's (api/v2_asks.go:97 at W, B and H; model/model.go:2427 at W, :2629 at
//     B and H).
//
// last_seq, event_seq and found_seq hold an owner's own event sequence, events.seq, and no events.id
// (events/broker.go:122-131 at W, B and H; 20261120021308_search_text_versions.up.sql:20). A Yjs
// client id is held by doc_retired_clients.client (20261128234500_doc_retired_clients.up.sql:28).
var identifierIDKindHolders = map[string][]string{
	"events.id":     {"event_id", "event_ids", "legacy_source_seq", "opened_event_id", "source_event", "source_seq"},
	"yjs client id": {"client"},
}

var identifierIDKindPattern = regexp.MustCompile(`^([a-z][a-z0-9_]*)(?:\[[^\]]*\])?\.([a-z][a-z0-9_]*)`)

// identifierIDKind is the kind of id a bound pair's source names: the table and column it starts
// with ("events.id of <key>"; an IDPaths source after its comparison's mode, "b-to-h events.id"),
// with the selector of the row between them where a prepared case's source catalog names one
// ("events[architecture-source-sha256=<hex>].id", r4PreparedSourceCatalog.identity), or the whole
// source where it starts with none ("yjs client id").
func identifierIDKind(source string) string {
	for _, mode := range []identifierComparisonMode{compareWToB, compareBToH, compareWToH} {
		source = strings.TrimPrefix(source, string(mode)+" ")
	}
	if m := identifierIDKindPattern.FindStringSubmatch(source); m != nil {
		return m[1] + "." + m[2]
	}
	return source
}

// identifierMemberHoldsIDKind reports whether member, a column of a row of table or a member of a
// JSON value such a row holds, holds an id of the kind source binds: that kind's own column, or a
// member identifierIDKindHolders names for it. An R4 observation names a table it read at an earlier
// step of its case after that step ("first|events"), and the table is the part after the last "|".
func identifierMemberHoldsIDKind(table, member, source string) bool {
	table = table[strings.LastIndexByte(table, '|')+1:]
	kind := identifierIDKind(source)
	if own, column, ok := strings.Cut(kind, "."); ok && own == table && column == member {
		return true
	}
	return slices.Contains(identifierIDKindHolders[kind], member)
}

func identifierDecimalInteger(s string) bool {
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

// rowSignature is a row's columns with each value the binder pairs written as the right side's,
// each value its own row determines written as the rule that determines it where the value
// follows that rule (ownRowValues), and each generated value set aside: a UUID, an RFC 3339 time, a
// run of hex, the stored bytes of a value (a bytea column's hex text among them), an integer an id,
// key or sequence column holds, and each such value inside a nested JSON text, which is read as
// bind reads it (identifierNestedJSON). A bound pair of integers is written so only under a member
// that holds an id of its kind (identifierMemberHoldsIDKind): a small integer of one kind is often
// the value of an unrelated column too, as an events.id pair 10/7 meets
// artifact_versions.renderer_version 10. Such a member takes first the pair row pairing bound for
// its kind (identifierIDBinder.keys). Any other bound value names its one row wherever it stands.
func (c *identifierEffectContext) rowSignature(table string, row r4TableRow, left bool) string {
	binder := c.binder
	keyCols := identifierRowKeyColumns(row.Key)
	generatedNumber := func(member string) bool { return identifierGeneratedNumberMember(member, keyCols) }
	takes := func(member, value, source string) bool {
		return !identifierDecimalInteger(value) || identifierMemberHoldsIDKind(table, member, source)
	}
	var mask func(member string, v any) any
	mask = func(member string, v any) any {
		switch tv := v.(type) {
		case map[string]any:
			out := make(map[string]any, len(tv))
			for k, child := range tv {
				out[k] = mask(k, child)
			}
			return out
		case []any:
			out := make([]any, len(tv))
			for i, child := range tv {
				out[i] = mask(member, child)
			}
			return out
		case []byte, identifierRawJSONBytes:
			return "\x00bytes"
		case json.Number:
			// Both sides write a bound pair's right value: the left its partner, the right its own.
			if left {
				if mapped, _, ok := binder.keyPairFor(table, member, tv.String()); ok {
					return mapped
				}
				if mapped, ok := binder.leftToRight[tv.String()]; ok && takes(member, tv.String(), binder.leftSource[tv.String()]) {
					return mapped
				}
			} else if binder.keyRightFor(table, member, tv.String()) {
				return tv.String()
			} else if _, ok := binder.rightToLeft[tv.String()]; ok && takes(member, tv.String(), binder.rightSource[tv.String()]) {
				return tv.String()
			}
			if generatedNumber(member) {
				return "\x00number"
			}
			return tv.String()
		case string:
			if left {
				if mapped, ok := binder.leftToRight[tv]; ok && takes(member, tv, binder.leftSource[tv]) {
					tv = mapped
				}
			}
			if identifierNestedJSON(tv) {
				if nested, err := decodeStrictJSON([]byte(tv)); err == nil {
					return map[string]any{"\x00json": mask(member, nested)}
				}
			}
			if _, err := time.Parse(time.RFC3339Nano, tv); err == nil {
				return "\x00time"
			}
			if _, ok := identifierByteaHex(tv); ok {
				return "\x00bytes"
			}
			var b strings.Builder
			for _, token := range identifierEmbeddedTokens(tv) {
				if left {
					if mapped, ok := binder.leftToRight[token]; ok && takes(member, token, binder.leftSource[token]) {
						token = mapped
					}
				}
				switch {
				case identifierUUIDPattern.MatchString(token):
					token = "\x00uuid"
				case len(token) >= 16 && strings.Trim(strings.ToLower(token), "0123456789abcdef") == "":
					token = "\x00hex"
				}
				b.WriteString(token)
			}
			return b.String()
		}
		return v
	}
	sig, _ := json.Marshal(mask("", c.ownRowValues(table, row, left)))
	return string(sig)
}

// ownRowValues is row's columns with each value its own row, its side's database or its side's
// request determines (bindRowDerived) written as the rule that determines it, where the value
// follows that rule on its own side: a day that is its own time's UTC date (identifierRowDays), a
// render stamp that is its side's head doc_updates row, a measured duration inside its side's
// operation window (identifierEffectDurations), and a transaction value of its side's own window
// (identifierXidColumns). A value that breaks its rule stays as it is, so its row pairs only with a
// row holding that same value.
func (c *identifierEffectContext) ownRowValues(table string, row r4TableRow, left bool) map[string]any {
	side, answer := c.right, c.rAnswer
	if left {
		side, answer = c.left, c.lAnswer
	}
	before, _ := row.Columns["before"].(map[string]any)
	before = c.before(left, table, row.Key, before)
	out := maps.Clone(row.Columns)
	for _, name := range []string{"before", "after"} {
		image, ok := row.Columns[name].(map[string]any)
		if !ok {
			continue
		}
		image = maps.Clone(image)
		if cols, ok := identifierRowDays[table]; ok && identifierRowDayOwn(image, cols.day, cols.at) {
			image[cols.day] = "\x00UTC date of the row's own " + cols.at
		}
		if table == "search_text_versions_spec" && identifierFillTokenOwn(image, side.FillTokens[name]) {
			image["fill_token"] = "\x00the side's own fill cursor token"
		}
		if table == "artifact_versions" && identifierRenderStampOwn(image, side.RenderStamps[row.Key][name]) {
			image["doc_update_row"] = "\x00xmin of the side's own head doc_updates row"
		}
		for col, v := range image {
			if identifierEffectDurations[table+"."+col] && identifierDurationInside(v, answer.Window) {
				image[col] = "\x00duration inside the side's own operation window"
			}
			found := name == "before" || before != nil && jsonEqualExact(before[col], v)
			if kind, ok := identifierXidColumns[table+"."+col]; ok && v != nil && identifierXactOwn(side.Transactions, kind, v, found) {
				image[col] = "\x00transaction value of the side's own window"
			}
		}
		out[name] = image
	}
	return out
}

// identifierEffectCompatTables scopes compatibility list v1's stored-row rules by table, each with
// a flag the comparison sets once the rule's location was compared.
func identifierEffectCompatTables(rules []r4TableCompatibilityRule, res *identifierComparisonResult) (map[string][]scopedCompatRule, []bool) {
	used := make([]bool, len(rules))
	byTable := map[string][]scopedCompatRule{}
	for i, tc := range rules {
		if tc.Rule.Version != wToBCompatibilityListV1Version {
			res.Differences = append(res.Differences, fmt.Sprintf("table compat rule %s has unapproved version %q, want %q", tc.Rule.ID, tc.Rule.Version, wToBCompatibilityListV1Version))
			continue
		}
		fullPath, err := r4TableCompatPath(tc.Location, tc.JSONPath)
		if err != nil || tc.Location.Kind != r4LocTableColumn {
			res.Differences = append(res.Differences, fmt.Sprintf("table compat rule %s has no table-column location: %v", tc.Rule.ID, err))
			continue
		}
		byTable[tc.Location.Table] = append(byTable[tc.Location.Table], scopedCompatRule{Path: fullPath, Rule: tc.Rule, Used: &used[i]})
	}
	return byTable, used
}

// identifierInterestReadsEntry is the compatibility list v1 entry among a comparison's rules whose
// write answer B builds by reading the listener's interests in each subject it stored the write's
// events on (WB-1, WB-3, WB-4), or "" where the rules hold none of them. A core answer and an R4
// observation's answer each take their entry from their own rules here and lose those reads in
// identifierInterestReads alone, so the two paths cannot treat the same reads differently.
func identifierInterestReadsEntry(rules []identifierCompatibilityRule) string {
	for _, rule := range rules {
		switch rule.ID {
		case "WB-1", "WB-3", "WB-4":
			return rule.ID
		}
	}
	return ""
}

// identifierInterestReads takes from right's listener calls each interests read list v1's rule
// names: GET /v1/interests/ of a subject right stored a notification on within the same window.
// It answers the calls left and how many it took.
func identifierInterestReads(right *identifierRequestEffectDelta, rule string, res *identifierComparisonResult) ([]map[string]any, int64) {
	subjects := map[string]bool{}
	for _, msg := range right.Calls["nats"] {
		if subject, ok := msg["subject"].(string); ok {
			subjects[subject] = true
		}
	}
	var kept []map[string]any
	var taken int64
	for i, call := range right.Calls["listener"] {
		query, _ := call["query"].(map[string]any)
		values, _ := query["subject"].([]any)
		if call["method"] == http.MethodGet && call["escaped_path"] == "/v1/interests/" && len(values) == 1 && subjects[fmt.Sprint(values[0])] {
			taken++
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: fmt.Sprintf("effect:listener-calls(right)[%d]", i), Kind: "compat", Source: rule + ":interests-read"})
			continue
		}
		kept = append(kept, call)
	}
	return kept, taken
}

// identifierStrayCall is a call of one side's log that the log's concurrent-calls spec refuses: its
// index in the log as the side made it, and why.
type identifierStrayCall struct {
	Index  int
	Detail string
}

// identifierSameCallKinds reports whether l and r hold the same calls by their kind under spec
// (identifierCallKindUnder), each kind as many times.
func identifierSameCallKinds(spec identifierConcurrentCalls, l, r []map[string]any) bool {
	counts := map[string]int{}
	for _, call := range l {
		counts[identifierCallKindUnder(spec, call)]++
	}
	for _, call := range r {
		counts[identifierCallKindUnder(spec, call)]--
	}
	for _, n := range counts {
		if n != 0 {
			return false
		}
	}
	return true
}

// identifierCallKindUnder is call's kind under spec: the calls spec names, one of its Beside kinds,
// or else the call's method and escaped path.
func identifierCallKindUnder(spec identifierConcurrentCalls, call map[string]any) string {
	method, _ := call["method"].(string)
	path, _ := call["escaped_path"].(string)
	query, _ := call["query"].(map[string]any)
	if _, queried := query[spec.Query]; method == spec.Method && strings.HasPrefix(path, spec.PathPrefix) && (spec.Query == "" || queried) {
		return "named"
	}
	for _, kind := range spec.Beside {
		if method == kind.Method && strings.HasPrefix(path, kind.PathPrefix) {
			return "beside " + kind.Method + " " + kind.PathPrefix
		}
	}
	return "other " + method + " " + path
}

// identifierOrderConcurrent puts each run of calls spec names, which their producer makes at once,
// in the order of their escaped path and then their whole value, so the two sides' runs are
// compared as sets. For an Apart spec it moves the calls spec names after the log's other calls
// instead, each keeping its order, with the Shared calls, by identity and then in their order, and
// a Mint's calls, in their order, between the two, so the sequences compare whatever their
// interleaving and each in its own order, with every call counted. It answers too each call the
// spec refuses: one of neither goroutine's kinds (identifierConcurrentCalls.Beside, BesideRest,
// Pass), a call of a Sequence out of its order or before a call of each Shared identity, and,
// where the spec names a Mint, a call carrying an installation token that no mint before it in the
// log answered (answered_token, githubProxyCall.Answered). A mint's answered token leaves the call
// it orders: the tokens bind by the calls that carry them (identifierPairMints).
func identifierOrderConcurrent(calls []map[string]any, spec identifierConcurrentCalls) ([]map[string]any, []identifierStrayCall) {
	out := slices.Clone(calls)
	rank := func(call map[string]any) int { return identifierRankIn(spec.Sequence, call) }
	shared := func(call map[string]any) int { return identifierRankIn(spec.Shared, call) }
	onPath := func(call map[string]any) bool {
		if spec.Sequence != nil {
			return slices.ContainsFunc(slices.Concat(spec.Sequence, spec.Shared, spec.Pass), func(identity identifierCallIdentity) bool { return identity.onPath(call) })
		}
		path, _ := call["escaped_path"].(string)
		return strings.HasPrefix(path, spec.PathPrefix)
	}
	matches := func(call map[string]any) bool {
		if spec.Sequence != nil {
			return rank(call) >= 0
		}
		query, _ := call["query"].(map[string]any)
		_, queried := query[spec.Query]
		return call["method"] == spec.Method && onPath(call) && (spec.Query == "" || queried)
	}
	if spec.Apart {
		var stray []identifierStrayCall
		last := -1
		answered := map[string]bool{}
		sharedSeen := make([]bool, len(spec.Shared))
		for i, call := range calls {
			path, _ := call["escaped_path"].(string)
			beside := spec.BesideRest && !onPath(call) || identifierRankIn(spec.Pass, call) >= 0 || slices.ContainsFunc(spec.Beside, func(kind identifierCallKind) bool {
				return call["method"] == kind.Method && strings.HasPrefix(path, kind.PathPrefix)
			})
			if token := identifierInstallationToken(call); spec.Mint.Path != "" && token != "" && !answered[token] {
				stray = append(stray, identifierStrayCall{i, "call carrying an installation token no mint of its side answered before it"})
			}
			switch {
			case spec.Mint.matches(call):
				if token, _ := call["answered_token"].(string); token != "" {
					answered[token] = true
				}
			case shared(call) >= 0:
				sharedSeen[shared(call)] = true
			case matches(call):
				switch r := rank(call); {
				case spec.Sequence == nil:
				case r <= last || slices.Contains(sharedSeen, false):
					stray = append(stray, identifierStrayCall{i, "call of the sequence its code sends, out of that order"})
				default:
					last = r
				}
			case !beside:
				stray = append(stray, identifierStrayCall{i, "call of no goroutine the request's code runs"})
			}
		}
		pass := slices.DeleteFunc(slices.Clone(out), func(call map[string]any) bool {
			return matches(call) || shared(call) >= 0 || spec.Mint.matches(call)
		})
		var sharedCalls, mints []map[string]any
		for index := range spec.Shared {
			for _, call := range out {
				if shared(call) == index {
					sharedCalls = append(sharedCalls, call)
				}
			}
		}
		// The mints GitHub answered come before those it refused, so the answered pair as
		// identifierPairMints holds them and the refused compare as calls do, by count and content in
		// their order.
		for _, answered := range []bool{true, false} {
			for _, call := range out {
				if spec.Mint.matches(call) && identifierMintAnswered(call) == answered {
					mint := maps.Clone(call)
					delete(mint, "answered_token")
					mints = append(mints, mint)
				}
			}
		}
		named := slices.DeleteFunc(out, func(call map[string]any) bool { return !matches(call) })
		return slices.Concat(pass, sharedCalls, mints, named), stray
	}
	key := func(call map[string]any) string {
		raw, _ := json.Marshal(call)
		return fmt.Sprint(call["escaped_path"]) + "\x00" + string(raw)
	}
	for start := 0; start < len(out); {
		if !matches(out[start]) {
			start++
			continue
		}
		end := start
		for end < len(out) && matches(out[end]) {
			end++
		}
		slices.SortStableFunc(out[start:end], func(a, b map[string]any) int { return strings.Compare(key(a), key(b)) })
		start = end
	}
	return out, nil
}

// identifierPairMints holds the mints (identifierConcurrentCalls.Mint) of the two sides' logs, as
// identifierOrderConcurrent ordered them, of one window the spec applies to on both, and answers
// the two logs with the mints past the fewer side's count taken out. Token minting collapses no
// concurrent callers (githubapp/client.go:1200-1271 at B b8d58194 and H): each goroutine that finds
// no live token mints one, so a side holds at least one mint and at most one for each goroutine
// that carried an installation token, the Sequence's and the other's, whatever the other side
// holds, and none where no goroutine carried one (a webhook redelivery sweep reads with the App's
// JSON Web Token alone: DeliveryPage reads each page with it, githubapp/deliveries.go:63-74). A
// mint past the fewer side's count, with no partner on the other side, must be its side's first
// mint again but for its receipt time and its App JSON Web Token, which must verify under the
// side's App key and be live across the side's window (identifierSameMint); the rest pair in their
// order with the other side's, their tokens held by the signed-credential binding. The installation
// tokens each pair of calls at one place carries then bind as a generated pair, one to one, so a
// call carrying a token compares with the other side's call carrying its pair and with no other
// (identifierEmbeddedBoundIDs): a pair binds by the calls that carry it rather than by the mints'
// order, which is the two goroutines' interleaving. Only a mint the stand-in answered
// (identifierMintAnswered) is held so: a refused mint answers no token, so it stays with the other
// calls, compared by count and content in its order.
func identifierPairMints(spec identifierConcurrentCalls, left, right []map[string]any, keys map[string]*rsa.PublicKey, lWin, rWin identifierTimeWindow, binder *identifierIDBinder, res *identifierComparisonResult) ([]map[string]any, []map[string]any) {
	at := "effect:" + spec.Log + "-calls"
	answered := func(call map[string]any) bool { return spec.Mint.matches(call) && identifierMintAnswered(call) }
	mints := func(calls []map[string]any) int {
		return len(slices.DeleteFunc(slices.Clone(calls), func(call map[string]any) bool { return !answered(call) }))
	}
	carriers := func(calls []map[string]any) int {
		carried := map[bool]bool{}
		for _, call := range calls {
			if !spec.Mint.matches(call) && identifierRankIn(spec.Shared, call) < 0 && identifierInstallationToken(call) != "" {
				carried[identifierRankIn(spec.Sequence, call) >= 0] = true
			}
		}
		return len(carried)
	}
	lMints, rMints := mints(left), mints(right)
	keep := min(lMints, rMints)
	trim := func(side string, calls []map[string]any, count int, win identifierTimeWindow) []map[string]any {
		if goroutines := carriers(calls); count < min(goroutines, 1) || count > goroutines {
			res.differ(fmt.Sprintf("%s(%s): %d mints, want at least one where a goroutine carried an installation token and at most one for each of the %d that did", at, side, count, goroutines),
				identifierDifferenceFact{Kind: "effect-call", Location: at + "(" + side + ")", Detail: "mint count outside its goroutines' bounds", Left: identifierFactOf(count), Right: identifierFactOf(goroutines)})
		}
		var first map[string]any
		var kept []map[string]any
		seen := 0
		for i, call := range calls {
			if !answered(call) {
				kept = append(kept, call)
				continue
			}
			if seen++; seen == 1 {
				first = call
			}
			if seen <= keep {
				kept = append(kept, call)
				continue
			}
			if err := identifierSameMint(first, call, keys, win); err != nil {
				res.differ(fmt.Sprintf("%s(%s)[%d]: %v", at, side, i, err), identifierDifferenceFact{Kind: "effect-call", Location: fmt.Sprintf("%s(%s)[%d]", at, side, i),
					Detail: "an unpaired mint other than its side's first", Left: identifierFactOf(first), Right: identifierFactOf(call)})
			}
		}
		return kept
	}
	left, right = trim("left", left, lMints, lWin), trim("right", right, rMints, rWin)
	for i := range min(len(left), len(right)) {
		l, r := identifierInstallationToken(left[i]), identifierInstallationToken(right[i])
		if l == "" || r == "" {
			continue
		}
		if err := binder.BindPair(l, r, "installation token each side's mint answered, carried by one pair of calls"); err != nil {
			res.differ(fmt.Sprintf("%s[%d]: %v", at, i, err), identifierGeneratedFact("minted-token", fmt.Sprintf("%s[%d].headers.Authorization[0]", at, i), "carried tokens do not pair one to one", l, r))
		}
	}
	return left, right
}

// identifierMintAnswered is whether the stand-in answered call, a mint, with a token: a 2xx status,
// at which a GitHub front logs the token the answer carried (githubProxyCall.Answered).
func identifierMintAnswered(call map[string]any) bool {
	var status float64
	switch s := call["status"].(type) {
	case int:
		status = float64(s)
	case float64:
		status = s
	case json.Number:
		status, _ = s.Float64()
	}
	return status >= 200 && status < 300
}

// identifierSameMint is nil where mint, which pairs with no mint of the other side, is its side's
// first mint again: the same call but for the time the front received it and its App JSON Web
// Token, which a mint signs at its own send. That token must verify under the key keys holds for the
// issuer and key id the first mint's names, the App's key the signed-credential binding checks the
// side's paired tokens with (identifierSignedTokens), and be live across its side's window win.
func identifierSameMint(first, mint map[string]any, keys map[string]*rsa.PublicKey, win identifierTimeWindow) error {
	strip := func(call map[string]any) ([]byte, string) {
		call = maps.Clone(call)
		headers, _ := call["headers"].(map[string]any)
		headers = maps.Clone(headers)
		authorization := identifierHeaderFirst(headers, "Authorization")
		delete(headers, "Authorization")
		call["headers"] = headers
		delete(call, "received_at")
		raw, _ := json.Marshal(call)
		return raw, authorization
	}
	firstCall, firstAuth := strip(first)
	call, auth := strip(mint)
	if !identifierJWTPair(firstAuth, auth) {
		return fmt.Errorf("carries no App JSON Web Token of its side's first mint's scheme")
	}
	if !bytes.Equal(firstCall, call) {
		return fmt.Errorf("differs from its side's first mint")
	}
	keyName := func(token string) string {
		parts := strings.Split(token, ".")
		var header struct {
			Kid string `json:"kid"`
		}
		var claims struct {
			Iss string `json:"iss"`
		}
		rawHeader, _ := base64.RawURLEncoding.DecodeString(parts[0])
		rawClaims, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(rawHeader, &header)
		_ = json.Unmarshal(rawClaims, &claims)
		return identifierTokenKeyName(claims.Iss, header.Kid)
	}
	_, firstToken := identifierSplitCredential(firstAuth)
	_, token := identifierSplitCredential(auth)
	if keyName(token) != keyName(firstToken) {
		return fmt.Errorf("its App JSON Web Token names another issuer or key than its side's first mint's")
	}
	_, claims, err := identifierVerifiedJWT(token, keys)
	if err != nil {
		return fmt.Errorf("its App JSON Web Token: %w", err)
	}
	iat, iatErr := identifierClaimSeconds(claims, "iat")
	exp, expErr := identifierClaimSeconds(claims, "exp")
	if iatErr != nil || expErr != nil || win.Start.IsZero() || win.End.IsZero() || iat > win.End.Unix() || exp < win.Start.Unix() {
		return fmt.Errorf("its App JSON Web Token is not live across its side's window")
	}
	return nil
}

// identifierPairCalls pairs the calls of one log one to one: a notification, or an agent-stream
// frame, with the other side's of the same subject, the left subject's tokens written through the
// pairs the binder holds, in each side's order within that subject; a call of any other log with
// the other side's call at its place in the log. A stack's responders on two control subjects take
// their frames on goroutines of their own, so only the order within one subject is the order
// Dispatch sent them in. It answers the pairs, by their indexes, and each side's calls left
// unpaired, each of which differs: a call past the other side's last call, a wake past W's last
// call among them, is a call the other side never made.
func identifierPairCalls(log string, l, r []map[string]any, binder *identifierIDBinder) (pairs [][2]int, lFree, rFree []int) {
	if log != "nats" && log != "agent-stream" {
		for i := range max(len(l), len(r)) {
			switch {
			case i < len(l) && i < len(r):
				pairs = append(pairs, [2]int{i, i})
			case i < len(l):
				lFree = append(lFree, i)
			default:
				rFree = append(rFree, i)
			}
		}
		return pairs, lFree, rFree
	}
	subject := func(call map[string]any, left bool) string {
		s, _ := call["subject"].(string)
		if !left {
			return s
		}
		var b strings.Builder
		for _, token := range identifierEmbeddedTokens(s) {
			if mapped, bound := binder.leftToRight[token]; bound && binder.leftSource[token] != "" {
				token = mapped
			}
			b.WriteString(token)
		}
		return b.String()
	}
	waiting := map[string][]int{}
	for j, call := range r {
		waiting[subject(call, false)] = append(waiting[subject(call, false)], j)
	}
	for i, call := range l {
		key := subject(call, true)
		if queue := waiting[key]; len(queue) > 0 {
			pairs = append(pairs, [2]int{i, queue[0]})
			waiting[key] = queue[1:]
			continue
		}
		lFree = append(lFree, i)
	}
	for _, queue := range waiting {
		rFree = append(rFree, queue...)
	}
	slices.Sort(rFree)
	return pairs, lFree, rFree
}

func compareIdentifierRequestEffects(lAnswer, rAnswer identifierObservedAnswer, cfg identifierComparisonConfig, res *identifierComparisonResult) {
	left, right := lAnswer.RequestEffects, rAnswer.RequestEffects
	lWin, rWin := lAnswer.Window, rAnswer.Window
	res.privateEffects = [2]*identifierRequestEffectDelta{left, right}
	roles := identifierModeRoles[cfg.Mode]
	if roles[0] == "" {
		roles = [2]string{"left", "right"}
	}
	for i, d := range [2]*identifierRequestEffectDelta{left, right} {
		unexamined := func(f identifierEffectCaptureFailure) {
			f.Side, f.right = roles[i], i == 1
			res.unexaminedAreas = append(res.unexaminedAreas, f)
		}
		if d != nil && d.Failure != nil {
			unexamined(*d.Failure)
		}
		if identifierRequestEffectsObserved(d) {
			for _, area := range identifierUnexaminedEffectDimensions(d) {
				unexamined(identifierEffectCaptureFailure{Area: area, Stage: identifierNotCollected})
			}
			for _, name := range slices.Sorted(maps.Keys(d.Calls)) {
				for _, call := range d.Calls[name] {
					for _, field := range []struct{ member, dimension, stage string }{
						{"body_error_sha256", "payload", "read-outbound-body"},
						{"query_error_sha256", "query", "decode-outbound-query"},
					} {
						if digest, ok := call[field.member].(string); ok {
							unexamined(identifierEffectCaptureFailure{Area: name + "." + field.dimension, Stage: field.stage, ErrorSHA256: digest})
						}
					}
				}
			}
		}
	}
	if !identifierRequestEffectsObserved(left) || !identifierRequestEffectsObserved(right) {
		return
	}
	cfg.Effects = identifierDeltaEffectConfig(cfg.Effects, left, right)
	binder := cfg.IDBinder
	if binder == nil {
		binder = newIdentifierIDBinder()
	}
	ctx := &identifierEffectContext{cfg: cfg, binder: binder, left: left, right: right, lAnswer: lAnswer, rAnswer: rAnswer}
	if lCapture, rCapture, ok := ctx.windows(); ok {
		lWin, rWin = lCapture, rCapture
	}
	ctx.keylessKeys(res)
	ctx.countersByChange(res)
	ctx.bindFixtureTokens()
	ctx.dropOneSidedTokenUses(res)
	ctx.leaveOutSignInRefreshes(res)
	ctx.judgeOwedSeqs(res)
	left, right = ctx.left, ctx.right
	ctx.pairRows(res)
	ctx.pairOwnProofs(res)
	tableCfg := r4ComparisonConfig{Mode: cfg.Mode, IDBinder: binder, TableIDPaths: map[string]string{}, TableTimestamps: map[string]identifierTimestampBinding{}, effect: ctx}
	for table, lrows := range left.Tables {
		rrows, _ := indexR4TableRows(right.Tables[table])
		for _, row := range lrows {
			if key, ok := resolveR4RightRowKey(table, row.Key, rrows, binder); ok {
				root := fmt.Sprintf("table:%s[%s]", table, row.Key)
				ctx.bindRow(root, table, row.Key, key, row.Columns, rrows[key].Columns, tableCfg.TableIDPaths, tableCfg.TableTimestamps)
				ctx.bindPassRow(root, table, row.Columns, rrows[key].Columns, tableCfg.TableTimestamps)
			}
		}
	}
	tableCompat, used := identifierEffectCompatTables(cfg.Effects.TableCompat, res)
	compareR4Tables(r4Observation{Tables: left.Tables, Window: lWin}, r4Observation{Tables: right.Tables, Window: rWin}, tableCfg, cfg.r4TablePerms, tableCompat, res)
	for i, tc := range cfg.Effects.TableCompat {
		if !used[i] {
			res.Differences = append(res.Differences, fmt.Sprintf("table compat rule %s at %s (%s) was not exercised", tc.Rule.ID, tc.Location.canonicalPath(), tc.JSONPath))
		}
	}
	leftCalls, rightCalls := maps.Clone(left.Calls), maps.Clone(right.Calls)
	leftProbes, rightProbes := maps.Clone(left.Probes), maps.Clone(right.Probes)
	// The rule takes reads out of the listener log B observed; a log B never observed stays absent
	// rather than appearing as an observed empty log on one side.
	if entry := identifierInterestReadsEntry(cfg.CompatRules); entry != "" {
		if _, observed := rightCalls["listener"]; observed {
			kept, taken := identifierInterestReads(right, entry, res)
			rightCalls["listener"] = kept
			if _, ok := rightProbes["listener_requests"]; ok {
				rightProbes["listener_requests"] -= taken
			}
		}
	}
	for _, spec := range cfg.Effects.ConcurrentCalls {
		if spec.SameKinds && !identifierSameCallKinds(spec, leftCalls[spec.Log], rightCalls[spec.Log]) {
			continue
		}
		applied := 0
		for _, side := range []struct {
			name     string
			calls    map[string][]map[string]any
			launched int
		}{{"left", leftCalls, left.Launched}, {"right", rightCalls, right.Launched}} {
			calls, ok := side.calls[spec.Log]
			if !ok || spec.Launched && side.launched != 1 {
				continue
			}
			applied++
			ordered, stray := identifierOrderConcurrent(calls, spec)
			side.calls[spec.Log] = ordered
			for _, call := range stray {
				at := fmt.Sprintf("effect:%s-calls(%s)[%d]", spec.Log, side.name, call.Index)
				fact := identifierDifferenceFact{Kind: "effect-call", Location: at, Detail: call.Detail, Left: identifierFactOf(calls[call.Index]), Right: identifierFactPresence(false, nil)}
				if side.name == "right" {
					fact.Left, fact.Right = fact.Right, fact.Left
				}
				res.differ(at+" is a "+call.Detail, fact)
			}
		}
		if applied == 2 && spec.Mint.Path != "" {
			lCalls, rCalls := leftCalls[spec.Log], rightCalls[spec.Log]
			leftCalls[spec.Log], rightCalls[spec.Log] = identifierPairMints(spec, lCalls, rCalls, cfg.Effects.TokenKeys, lWin, rWin, binder, res)
			// The log's front counts every request it took, the mints that left the pairing among
			// them.
			probe := spec.Log + "_requests"
			if _, ok := leftProbes[probe]; ok {
				leftProbes[probe] -= int64(len(lCalls) - len(leftCalls[spec.Log]))
			}
			if _, ok := rightProbes[probe]; ok {
				rightProbes[probe] -= int64(len(rCalls) - len(rightCalls[spec.Log]))
			}
		}
		if applied > 0 {
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "effect:" + spec.Log + "-calls", Kind: "concurrent-set", Source: spec.Source})
		}
	}
	ctx.lCalls, ctx.rCalls = leftCalls, rightCalls
	ctx.assignPublishes(res)
	compareEffectCounters(leftProbes, rightProbes, res)
	for _, name := range sortedMapKeys(leftCalls, rightCalls) {
		l, lok := leftCalls[name]
		r, rok := rightCalls[name]
		path := "effect:" + name + "-calls"
		if !lok || !rok {
			res.differ(path+" call-log presence mismatch", identifierDifferenceFact{
				Kind: "effect-call", Location: path, Detail: "call-log presence mismatch",
				Left: identifierFactPresence(lok, len(l)), Right: identifierFactPresence(rok, len(r)),
			})
			continue
		}
		pairs, lFree, rFree := identifierPairCalls(name, l, r, binder)
		for _, p := range pairs {
			at := fmt.Sprintf("%s[%d]", path, p[0])
			callCfg := identifierComparisonConfig{Mode: cfg.Mode, IDBinder: binder, IDPaths: map[string]string{}, TimestampPaths: map[string]identifierTimestampBinding{}, effect: ctx}
			ctx.bindCall(at, name, l[p[0]], r[p[1]], callCfg.IDPaths, callCfg.TimestampPaths)
			ctx.call = identifierEffectCallPair{log: name, index: p[0], l: l[p[0]], r: r[p[1]]}
			compareJSONValues(at, l[p[0]], r[p[1]], identifierObservedAnswer{Window: lWin}, identifierObservedAnswer{Window: rWin}, callCfg, nil, res)
		}
		ctx.call = identifierEffectCallPair{}
		for _, i := range lFree {
			at := fmt.Sprintf("%s-left[%d]", path, i)
			res.differ(at+" pairs with no call of the right side", identifierDifferenceFact{
				Kind: "effect-call", Location: at, Detail: "call pairs with no call of the other side",
				Left: identifierFactOf(l[i]), Right: identifierFactPresence(false, nil),
			})
		}
		for _, j := range rFree {
			at := fmt.Sprintf("%s-right[%d]", path, j)
			res.differ(at+" pairs with no call of the left side", identifierDifferenceFact{
				Kind: "effect-call", Location: at, Detail: "call pairs with no call of the other side",
				Left: identifierFactPresence(false, nil), Right: identifierFactOf(r[j]),
			})
		}
	}
}

// identifierDeltaEffectConfig is effects where it names a token key, a blob secret or calls made at
// once, and otherwise the configuration left's and right's deltas carry
// (identifierRequestEffectDelta.EffectConfig) where the two carry the same keys, secret and
// concurrent calls: each side's calls then bind by what its own stack signs with, and only where the
// two stacks sign alike.
func identifierDeltaEffectConfig(effects identifierEffectConfig, left, right *identifierRequestEffectDelta) identifierEffectConfig {
	if effects.TokenKeys != nil || effects.S3Secret != "" || effects.ConcurrentCalls != nil {
		return effects
	}
	l, r := left.EffectConfig, right.EffectConfig
	if l == nil || r == nil || l.S3Secret != r.S3Secret || !slices.EqualFunc(l.ConcurrentCalls, r.ConcurrentCalls, identifierConcurrentCalls.equal) ||
		!maps.EqualFunc(l.TokenKeys, r.TokenKeys, func(a, b *rsa.PublicKey) bool { return a.Equal(b) }) {
		return effects
	}
	effects.TokenKeys, effects.S3Secret, effects.ConcurrentCalls = l.TokenKeys, l.S3Secret, l.ConcurrentCalls
	return effects
}

type identifierRawJSONBytes []byte

func identifierEffectBytes(v any) ([]byte, bool) {
	switch raw := v.(type) {
	case []byte:
		return raw, true
	case identifierRawJSONBytes:
		return raw, true
	default:
		return nil, false
	}
}

func identifierEffectPayload(raw []byte) map[string]any {
	out := map[string]any{"raw": []byte(raw)}
	if json.Valid(raw) {
		if value, err := decodeStrictJSON(raw); err == nil {
			out["raw"] = identifierRawJSONBytes(raw)
			out["json"] = value
		}
	}
	return out
}

func compareIdentifierRawJSON(path string, left, right []byte, lObs, rObs identifierObservedAnswer, cfg identifierComparisonConfig, res *identifierComparisonResult) bool {
	if bytes.Equal(left, right) {
		return true
	}
	if !json.Valid(left) || !json.Valid(right) {
		return false
	}
	token := func(raw []byte, start int) int {
		end := start + 1
		if raw[start] == '"' {
			for end < len(raw) {
				if raw[end] == '\\' {
					end += 2
				} else if raw[end] == '"' {
					return end + 1
				} else {
					end++
				}
			}
			return end
		}
		if strings.ContainsRune("{}[],: \t\r\n", rune(raw[start])) {
			return end
		}
		for end < len(raw) && !strings.ContainsRune("{}[],: \t\r\n", rune(raw[end])) {
			end++
		}
		return end
	}
	isKey := func(raw []byte, end int) bool {
		for end < len(raw) && strings.ContainsRune(" \t\r\n", rune(raw[end])) {
			end++
		}
		return end < len(raw) && raw[end] == ':'
	}
	var bindings []identifierBindingRecord
	member := ""
	// B's string a member permission verified must stand in B's bytes only at the one token H
	// changed to H's string: a member name a JSON text repeats hides a copy of it from the decoded
	// answer that compareR4StoredMember counts.
	storedAt := 0
	for i, j, n := 0, 0, 0; ; n++ {
		if i == len(left) || j == len(right) {
			if i != len(left) || j != len(right) || (cfg.storedMember[0] != "" && storedAt != 1) {
				return false
			}
			res.Bindings = append(res.Bindings, bindings...)
			return true
		}
		li, rj := token(left, i), token(right, j)
		lraw, rraw := left[i:li], right[j:rj]
		i, j = li, rj
		if bytes.Equal(lraw, rraw) {
			if isKey(left, li) {
				if key, err := decodeStrictJSON(lraw); err == nil {
					member, _ = key.(string)
				}
			} else if cfg.storedMember[0] != "" && lraw[0] == '"' {
				if text, _ := decodeStrictJSON(lraw); text == cfg.storedMember[1] {
					return false
				}
			}
			continue
		}
		if isKey(left, li) || isKey(right, rj) {
			return false
		}
		lv, le := decodeStrictJSON(lraw)
		rv, re := decodeStrictJSON(rraw)
		lcanonical, _ := json.Marshal(lv)
		rcanonical, _ := json.Marshal(rv)
		// Ahead of the type check, which no bool passes: an attempt's kept is one.
		if cfg.effect != nil && le == nil && re == nil && bytes.Equal(lraw, lcanonical) && bytes.Equal(rraw, rcanonical) && cfg.effect.ownAttemptToken(member, lv, rv) {
			bindings = append(bindings, identifierBindingRecord{
				Path: fmt.Sprintf("%s.token[%d]", path, n), Kind: "own-delivery-row",
				Source: member + ": the attempt member the answer comparison bound by each side's own delivery row",
			})
			continue
		}
		sameType := false
		switch lv.(type) {
		case string:
			_, sameType = rv.(string)
		case json.Number:
			_, sameType = rv.(json.Number)
		}
		if le != nil || re != nil || !sameType || !bytes.Equal(lraw, lcanonical) || !bytes.Equal(rraw, rcanonical) {
			return false
		}
		at := fmt.Sprintf("%s.token[%d]", path, n)
		if ls, isText := lv.(string); isText && cfg.storedMember[0] != "" {
			if rs, _ := rv.(string); cfg.storedMember == [3]string{member, ls, rs} {
				storedAt++
				bindings = append(bindings, identifierBindingRecord{Path: at, Kind: "r4-stored-member", Source: member + ": the stored answer's member its R4 permission verified"})
				continue
			}
		}
		if ls, isText := lv.(string); isText && cfg.effect != nil {
			if rs, _ := rv.(string); slices.Contains(cfg.effect.copied, [3]string{member, ls, rs}) {
				bindings = append(bindings, identifierBindingRecord{Path: at, Kind: "r4-copy", Source: member + ": the call's copy of its side's stored text, which an effect-call permission verified"})
				continue
			}
		}
		ids, times := map[string]string{}, map[string]identifierTimestampBinding{}
		identifierEffectBindings(at, member, lv, rv, cfg, ids, times)
		if source, ok := ids[at]; ok {
			bindings = append(bindings, identifierBindingRecord{Path: at, Kind: "raw-bound-id", Source: source})
			continue
		}
		if binding, ok := times[at]; ok {
			check := identifierComparisonResult{}
			if binding.Derived != nil {
				binding.Derived(at, lv, rv, nil, &check)
			} else {
				compareTimestampValue(at, lv, rv, lObs.Window, rObs.Window, binding, &check)
			}
			if len(check.Differences) == 0 {
				bindings = append(bindings, check.Bindings...)
				continue
			}
		}
		return false
	}
}

// identifierUnexaminedEffectDimensions names each field of d's call logs that d does not hold for
// every call. An agent log is held to its fields only where d has the log or the counter its stack
// keeps beside it: only a stack whose responders keep stop frames counts them, and only a hook
// stack, whose relay is the in-memory one the publish hook feeds, watches its relay
// (identifierAgentRelay).
func identifierUnexaminedEffectDimensions(d *identifierRequestEffectDelta) []string {
	missing := map[string]bool{}
	request := []string{"method", "path", "status", "escaped_path", "request_uri", "raw_query", "query", "headers", "host", "payload"}
	message := []string{"subject", "headers", "data"}
	for _, log := range []struct {
		name    string
		fields  []string
		counter string
	}{
		{"listener", request, ""}, {"broker", request, ""}, {"broker-introspection", request, ""},
		{"github", request, ""}, {"blob", request, ""}, {"nats", message, ""},
		{"agent-stream", message, "agent_stream_stops"}, {"agent-relay", []string{"session", "event", "data"}, "agent_relay_frames"},
	} {
		calls, observed := d.Calls[log.name]
		if _, counted := d.Probes[log.counter]; !observed && log.counter != "" && !counted {
			continue
		}
		for _, field := range log.fields {
			if !observed || slices.ContainsFunc(calls, func(call map[string]any) bool {
				_, has := call[field]
				return !has || (field == "payload" && call["body_error_sha256"] != nil) ||
					(field == "query" && call["query_error_sha256"] != nil)
			}) {
				missing[log.name+"."+field] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(missing))
}

// identifierCapturedRequest is one call as a front captured it. ReceivedAt is when the front
// received it, which the R4 GitHub front keeps (r4StartGitHubFront) to witness the clock ends a
// listing of runs carries (identifierRunsListingOwn), zero elsewhere.
type identifierCapturedRequest struct {
	Host        string
	EscapedPath string
	RawQuery    string
	RequestURI  string
	QueryError  string
	Query       map[string]any
	Header      map[string]any
	Body        []byte
	BodySHA256  string
	BodyError   string
	ReceivedAt  time.Time
}

func identifierEffectHeaders(header map[string][]string) map[string]any {
	out := make(map[string]any, len(header))
	for name, values := range header {
		items := make([]any, len(values))
		for i, value := range values {
			items[i] = value
		}
		out[name] = items
	}
	return out
}

type identifierReadError struct{ err error }

func (r identifierReadError) Read([]byte) (int, error) { return 0, r.err }

func captureIdentifierHTTPRequest(r *http.Request) *identifierCapturedRequest {
	query, queryErr := url.ParseQuery(r.URL.RawQuery)
	c := &identifierCapturedRequest{
		Host: r.Host, EscapedPath: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery, RequestURI: r.URL.RequestURI(),
		Query: identifierEffectHeaders(query), Header: identifierEffectHeaders(r.Header),
	}
	if r.RequestURI != "" {
		c.RequestURI = r.RequestURI
	}
	if queryErr != nil {
		c.QueryError = sha256HexString(queryErr.Error())
	}
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		c.Body = raw
		var reader io.Reader = bytes.NewReader(raw)
		if err != nil {
			c.BodyError = sha256HexString(err.Error())
			reader = io.MultiReader(reader, identifierReadError{err})
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{reader, r.Body}
	}
	sum := sha256.Sum256(c.Body)
	c.BodySHA256 = hex.EncodeToString(sum[:])
	return c
}

func identifierProbeCall(method, path string, status int, request *identifierCapturedRequest) map[string]any {
	out := map[string]any{"method": method, "path": path, "status": status}
	if request != nil {
		out["host"], out["escaped_path"] = request.Host, request.EscapedPath
		out["request_uri"] = []byte(request.RequestURI)
		out["raw_query"], out["query"] = []byte(request.RawQuery), request.Query
		out["headers"], out["payload"] = request.Header, identifierEffectPayload(request.Body)
		if request.QueryError != "" {
			out["query_error_sha256"] = request.QueryError
		}
		if request.BodyError != "" {
			out["body_error_sha256"] = request.BodyError
		}
		if !request.ReceivedAt.IsZero() {
			out["received_at"] = request.ReceivedAt.UTC().Format(time.RFC3339Nano)
		}
	}
	return out
}

// identifierSplitCredential is an Authorization value's scheme word and credential.
func identifierSplitCredential(v string) (scheme, credential string) {
	if scheme, credential, ok := strings.Cut(v, " "); ok {
		return scheme, credential
	}
	return "", v
}

// identifierJWTPair reports whether l and r are each a JSON Web Token, alone or after one scheme
// word the two share.
func identifierJWTPair(l, r string) bool {
	ls, lt := identifierSplitCredential(l)
	rs, rt := identifierSplitCredential(r)
	return ls == rs && identifierIsJWT(lt) && identifierIsJWT(rt)
}

func identifierIsJWT(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	return err == nil && json.Valid(header) && bytes.HasPrefix(bytes.TrimSpace(header), []byte("{"))
}

// identifierInstallationToken is the installation token a GitHub call carries: its
// Authorization's credential where that is no App JSON Web Token, and "" for a call that carries
// none.
func identifierInstallationToken(call map[string]any) string {
	headers, _ := call["headers"].(map[string]any)
	if _, credential := identifierSplitCredential(identifierHeaderFirst(headers, "Authorization")); credential != "" && !identifierIsJWT(credential) {
		return credential
	}
	return ""
}

// identifierSignedTokens binds two JSON Web Tokens of one credential that each side's stack sent:
// their headers and claims are equal but for when each was issued (iat, nbf) and expires (exp),
// each signature verifies under its issuer's key (keys, by iss), each was issued before its own
// side's capture window ended and expires after it began, and both have one lifetime.
func identifierSignedTokens(l, r string, lWin, rWin identifierTimeWindow, keys map[string]*rsa.PublicKey) error {
	ls, lt := identifierSplitCredential(l)
	rs, rt := identifierSplitCredential(r)
	if ls != rs {
		return fmt.Errorf("schemes %q and %q differ", ls, rs)
	}
	lHeader, lClaims, err := identifierVerifiedJWT(lt, keys)
	if err != nil {
		return fmt.Errorf("left: %w", err)
	}
	rHeader, rClaims, err := identifierVerifiedJWT(rt, keys)
	if err != nil {
		return fmt.Errorf("right: %w", err)
	}
	if !jsonEqualExact(lHeader, rHeader) {
		return fmt.Errorf("token headers differ")
	}
	lifetime := func(claims map[string]any, win identifierTimeWindow) (int64, error) {
		iat, iatErr := identifierClaimSeconds(claims, "iat")
		exp, expErr := identifierClaimSeconds(claims, "exp")
		if iatErr != nil || expErr != nil {
			return 0, fmt.Errorf("iat or exp is not seconds: %v %v", iatErr, expErr)
		}
		if win.Start.IsZero() || win.End.IsZero() || iat > win.End.Unix() || exp < win.Start.Unix() {
			return 0, fmt.Errorf("token issued at %d expiring at %d is not live across the window", iat, exp)
		}
		return exp - iat, nil
	}
	lLife, err := lifetime(lClaims, lWin)
	if err != nil {
		return fmt.Errorf("left: %w", err)
	}
	rLife, err := lifetime(rClaims, rWin)
	if err != nil {
		return fmt.Errorf("right: %w", err)
	}
	if lLife != rLife {
		return fmt.Errorf("token lifetimes %ds and %ds differ", lLife, rLife)
	}
	if lNbf, lErr := identifierClaimSeconds(lClaims, "nbf"); lErr == nil {
		rNbf, rErr := identifierClaimSeconds(rClaims, "nbf")
		lIat, _ := identifierClaimSeconds(lClaims, "iat")
		rIat, _ := identifierClaimSeconds(rClaims, "iat")
		if rErr != nil || lNbf-lIat != rNbf-rIat {
			return fmt.Errorf("nbf does not keep its distance from iat")
		}
	}
	for _, name := range sortedMapKeys(lClaims, rClaims) {
		if name == "iat" || name == "exp" || name == "nbf" {
			continue
		}
		if !jsonEqualExact(lClaims[name], rClaims[name]) {
			return fmt.Errorf("claim %s differs", name)
		}
	}
	return nil
}

func identifierClaimSeconds(claims map[string]any, name string) (int64, error) {
	n, ok := claims[name].(json.Number)
	if !ok {
		return 0, fmt.Errorf("no %s", name)
	}
	return n.Int64()
}

// identifierTokenKeyName names the key an issuer signs with under key id kid, "" where its tokens
// name none.
func identifierTokenKeyName(issuer, kid string) string {
	return issuer + "|" + kid
}

// identifierRSAJWK reads one JSON Web Key of a key set: its key id and, for an RSA key, its public
// key; a key of another type answers no key.
func identifierRSAJWK(raw []byte) (kid string, key *rsa.PublicKey, err error) {
	var jwk struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		N   string `json:"n"`
		E   string `json:"e"`
	}
	if err := json.Unmarshal(raw, &jwk); err != nil {
		return "", nil, err
	}
	if jwk.Kty != "RSA" {
		return jwk.Kid, nil, nil
	}
	n, err := base64.RawURLEncoding.DecodeString(jwk.N)
	if err != nil || len(n) == 0 {
		return "", nil, fmt.Errorf("key %q modulus: %v", jwk.Kid, err)
	}
	e, err := base64.RawURLEncoding.DecodeString(jwk.E)
	if err != nil || len(e) == 0 || len(e) > 4 {
		return "", nil, fmt.Errorf("key %q exponent of %d bytes: %v", jwk.Kid, len(e), err)
	}
	exponent := 0
	for _, b := range e {
		exponent = exponent<<8 | int(b)
	}
	return jwk.Kid, &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exponent}, nil
}

var identifierBroadcastRoute = regexp.MustCompile(`^/api/v[12]/broadcasts$`)

// identifierBroadcastLookups names the listener reads a request makes at once: a broadcast reads
// the registry entry of each session it names on a goroutine of its own, so their order is not
// part of what it does.
func identifierBroadcastLookups(method, path string) []identifierConcurrentCalls {
	route, _, _ := strings.Cut(path, "?")
	if method != http.MethodPost || !identifierBroadcastRoute.MatchString(route) {
		return nil
	}
	return []identifierConcurrentCalls{{
		Log: "listener", Method: http.MethodGet, PathPrefix: "/v1/registry/",
		Source: "internal/dispatch/api/broadcasts.go resolveBroadcastSessions (one errgroup read per session)",
	}}
}

var identifierIssueCommentRoute = regexp.MustCompile(`^/api/v[12]/issues/[^/]+/comments$`)

// identifierCommentSendsApart names the listener calls an issue comment's write makes on two
// goroutines at once, each call to its goroutine by its kind: once the comment commits, the handler
// queues each mention's send on the mention sender (api/comment_create.go:1246), which serves it
// on a goroutine of its own (comment_mention_sender.go:451 m.work.Go), reading the mention's
// target (envoy_resolve.go resolveDeliveryTarget, :182 and :187 at B b8d58194, :183 and :188 at H:
// a role's GET /v1/roles/, a session's GET /v1/registry/, envoy/client.go :898 and :1060 at B,
// :915 and :1077 at H) and sending to it (comment_delivery.go:268 Send and :401 PublishToRole, at
// both: POST /v1/messages/send and /v1/messages/publish, client.go :1139-1140 at B, :1169-1170 at
// H); the mention's resolution before the commit reads its target the same way, ahead of both
// goroutines' calls. Meanwhile the handler answers (comment_create.go:1254) through the writer
// that names the write's recipients (write_recipients.go:188), reading the listener's interests in
// each subject the write stored its events on, one after another (write_recipients.go:274; GET
// /v1/interests/?subject=, client.go :783 at B, :800 at H). W makes no interests read of a write
// (write_recipients.go is absent at 6cece6d2). Each goroutine's calls keep their order; only how
// the two interleave is not part of what the write does, and a call of neither goroutine's kinds
// fails. A message's write sends before it answers (messages.go:713 and :115 at B, :714 and :116
// at H), so its calls keep the one order the code fixes.
func identifierCommentSendsApart(method, path string) []identifierConcurrentCalls {
	route, _, _ := strings.Cut(path, "?")
	if method != http.MethodPost || !identifierIssueCommentRoute.MatchString(route) {
		return nil
	}
	return []identifierConcurrentCalls{{
		Log: "listener", Method: http.MethodGet, PathPrefix: "/v1/interests/", Query: "subject", Apart: true,
		Beside: []identifierCallKind{
			{http.MethodGet, "/v1/roles/"}, {http.MethodGet, "/v1/registry/"},
			{http.MethodPost, "/v1/messages/send"}, {http.MethodPost, "/v1/messages/publish"},
		},
		Source: "internal/dispatch/api comment_create.go:1246 queues the mention sends a goroutine of comment_mention_sender.go:451 serves, beside write_recipients.go:274's interests reads in the answer",
	}}
}

var identifierAskRewriteRoute = regexp.MustCompile(`^/api/v[12]/asks/[^/]+/rewrites$`)

// identifierAskRewriteRunApart names the listener calls a person's Rewrite of an ask makes on two
// goroutines at once: the handler starts the rewrite's run on a goroutine of its own before it
// answers, and the run reads the asking session's registry entry, while the answer reads the
// listener's interests in each subject the rewrite's event was stored on, one after another. Each
// goroutine's calls keep their order; only how the two interleave is not part of what the request
// does, and a call of neither goroutine's kinds fails. W reads no interests for a write's answer,
// so its log and another build's hold different calls, which SameKinds leaves in their one order.
func identifierAskRewriteRunApart(method, path string) []identifierConcurrentCalls {
	route, _, _ := strings.Cut(path, "?")
	if method != http.MethodPost || !identifierAskRewriteRoute.MatchString(route) {
		return nil
	}
	return []identifierConcurrentCalls{{
		Log: "listener", Method: http.MethodGet, PathPrefix: "/v1/interests/", Query: "subject", Apart: true,
		Beside:    []identifierCallKind{{http.MethodGet, "/v1/registry/"}},
		SameKinds: true,
		Source:    "internal/dispatch/api ask_rewrite.go:204 starts the run whose side question reads the registry (rewrite_define.go:55), beside write_recipients.go:274's interests reads in the answer",
	}}
}

// identifierRouteConcurrentCalls is every set of calls a request of method and path makes at once
// (identifierBroadcastLookups, identifierCommentSendsApart, identifierAskRewriteRunApart).
func identifierRouteConcurrentCalls(method, path string) []identifierConcurrentCalls {
	return slices.Concat(identifierBroadcastLookups(method, path), identifierCommentSendsApart(method, path), identifierAskRewriteRunApart(method, path))
}

// identifierStartReadingApart names, among an R4 window's GitHub calls, the start reading of the
// one Dispatch process the window launched, which reads GitHub on a goroutine of its own beside the
// pass the window holds. The process starts it as it starts (startup_github_loops.go:202, go
// runRateReading; ratereading.go:124 and :136), and its first pass runs at once (run, :208-:211),
// sending, in this order and each as that path sends it: the App's installation list (pass, :240;
// githubapp/client.go:829 ReadInstallations, :844 GET /app/installations?per_page=100&page=1), the
// App where the list names no App id and slug (:244, app, :400; client.go:882 AppIdentity, :890 GET
// /app), then, for the one installation each stand-in lists and with its token (read, :421,
// client.go:1188 Token), its first repository (core, :425; repository, :483 and :516 GET
// /installation/repositories?per_page=1), the core counter on that repository (:492-:493 GET
// /repos/<owner>/<repo>/actions/workflows?per_page=1) and the GraphQL counter (:432 GET
// /rate_limit), each read through client.go:1483 ReadPastHold; every line is the same at B
// b8d58194 and H.
//
// A pass sends two of those identities too, which no front tells from the reading's: its own
// installation list, through ListInstallations, whose cache a launched process holds cold
// (client.go:817-822, :837-845), from delivery/github_prs.go:431 and cireconcile/apps.go:49, and
// its App read (client.go:882-890) from prclose/records.go:214. So the list and the App read are
// Shared: their calls leave both sequences and compare as a group, by count and content. The
// reading's own calls from its repository on compare in the start path's order, each once, and
// each after a call of both. The installation's repository list those passes read next
// (delivery/github_prs.go:477, cireconcile/apps.go:57; client.go:967-980 GET
// /installation/repositories?per_page=100&page=1) is the pass's alone. Every other call is the
// pass's, but for a call on one of the named paths with another method or query, which is of
// neither. Each line is the same at B b8d58194 and H.
//
// The token mint (client.go:1233, POST /app/installations/<id>/access_tokens), which the reading
// or the pass may send, is a group of its own (identifierInstallationMint): token minting collapses
// no concurrent callers, so either goroutine that finds no live token mints, and each side's mints
// are held as identifierPairMints holds them. Each call carrying an installation token must carry
// one that a mint of its side answered before it, and the two sides' tokens pair one to one
// through the calls that carry them. A window that launched no process, or more than one, keeps its
// calls in one order, so a periodic reading inside it differs by its place, beside the window's own
// failure where it reaches a process's next reading (r4WindowReachesRateReading).
var identifierStartReadingApart = identifierConcurrentCalls{
	Log: "github", Apart: true, BesideRest: true, Launched: true,
	Shared: []identifierCallIdentity{
		{http.MethodGet, "/app/installations", "per_page=100&page=1"},
		{http.MethodGet, "/app", ""},
	},
	Sequence: []identifierCallIdentity{
		{http.MethodGet, "/installation/repositories", "per_page=1"},
		{http.MethodGet, "/repos/*/*/actions/workflows", "per_page=1"},
		{http.MethodGet, "/rate_limit", ""},
	},
	Pass:   []identifierCallIdentity{{http.MethodGet, "/installation/repositories", "per_page=100&page=1"}},
	Mint:   identifierInstallationMint,
	Source: "cmd/dispatch/startup_github_loops.go:202 starts the launched process's rate reading (ratereading.go:240, :400, :421, :516, :493, :432) beside the window's pass, which shares its installation list (delivery/github_prs.go:431, cireconcile/apps.go:49) and App read (prclose/records.go:214), at B b8d58194 and H",
}

// identifierInstallationMint is the call that mints an installation token (githubapp/client.go:1233
// at B b8d58194 and H), whose answer's token a GitHub front logs beside it (answered_token).
var identifierInstallationMint = identifierCallIdentity{http.MethodPost, "/app/installations/*/access_tokens", ""}

// identifierVerifiedJWT decodes an RS256 JSON Web Token whose signature verifies under the key its
// iss claim and kid header name (identifierTokenKeyName).
func identifierVerifiedJWT(token string, keys map[string]*rsa.PublicKey) (header, claims map[string]any, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil, fmt.Errorf("not a compact JSON Web Token")
	}
	decode := func(part string) (map[string]any, error) {
		raw, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			return nil, err
		}
		value, err := decodeStrictJSON(raw)
		if err != nil {
			return nil, err
		}
		object, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("not a JSON object")
		}
		return object, nil
	}
	if header, err = decode(parts[0]); err != nil {
		return nil, nil, fmt.Errorf("header: %w", err)
	}
	if claims, err = decode(parts[1]); err != nil {
		return nil, nil, fmt.Errorf("claims: %w", err)
	}
	if header["alg"] != "RS256" {
		return nil, nil, fmt.Errorf("algorithm %v is not RS256", header["alg"])
	}
	issuer, _ := claims["iss"].(string)
	kid, _ := header["kid"].(string)
	key := keys[identifierTokenKeyName(issuer, kid)]
	if key == nil {
		return nil, nil, fmt.Errorf("no key %q of issuer %q", kid, issuer)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, nil, fmt.Errorf("signature: %w", err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], signature); err != nil {
		return nil, nil, fmt.Errorf("signature does not verify under the issuer's key: %w", err)
	}
	return header, claims, nil
}

// identifierSigV4Fields is a SigV4 Authorization value's credential scope parts, signed headers and
// signature.
func identifierSigV4Fields(auth string) (credential []string, signedHeaders, signature string, ok bool) {
	rest, found := strings.CutPrefix(auth, "AWS4-HMAC-SHA256 ")
	if !found {
		return nil, "", "", false
	}
	for field := range strings.SplitSeq(rest, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(field), "=")
		switch name {
		case "Credential":
			credential = strings.Split(value, "/")
		case "SignedHeaders":
			signedHeaders = value
		case "Signature":
			signature = value
		}
	}
	return credential, signedHeaders, signature, len(credential) == 5 && signedHeaders != "" && signature != ""
}

// identifierSigV4Scope is a SigV4 Authorization value without its date and signature: the access
// key, region, service and signed headers.
func identifierSigV4Scope(v any) (string, bool) {
	auth, _ := v.(string)
	credential, signedHeaders, _, ok := identifierSigV4Fields(auth)
	if !ok {
		return "", false
	}
	return strings.Join([]string{credential[0], credential[2], credential[3], credential[4], signedHeaders}, "/"), true
}

// identifierSigV4Valid reports whether the SigV4 signature a captured blob-store call carries is
// the one its own request gives under secret: the canonical request of its method, escaped path,
// query, signed headers (host from the call's own host) and payload hash, signed for its own
// X-Amz-Date (AWS Signature Version 4).
func identifierSigV4Valid(call map[string]any, secret string) error {
	headers, _ := call["headers"].(map[string]any)
	header := func(name string) (string, bool) {
		for key, values := range headers {
			if !strings.EqualFold(key, name) {
				continue
			}
			list, _ := values.([]any)
			parts := make([]string, 0, len(list))
			for _, v := range list {
				parts = append(parts, strings.Join(strings.Fields(fmt.Sprint(v)), " "))
			}
			return strings.Join(parts, ","), true
		}
		return "", false
	}
	auth, _ := header("Authorization")
	credential, signedHeaders, signature, ok := identifierSigV4Fields(auth)
	if !ok {
		return fmt.Errorf("no SigV4 Authorization")
	}
	amzDate, hasDate := header("X-Amz-Date")
	payloadHash, hasHash := header("X-Amz-Content-Sha256")
	if !hasDate || !hasHash || len(amzDate) < 8 || credential[1] != amzDate[:8] {
		return fmt.Errorf("no X-Amz-Date or payload hash matching the credential scope")
	}
	var canonicalHeaders strings.Builder
	for name := range strings.SplitSeq(signedHeaders, ";") {
		value, present := header(name)
		if name == "host" {
			value, present = fmt.Sprint(call["host"]), call["host"] != nil
		}
		if !present {
			return fmt.Errorf("signed header %s was not captured", name)
		}
		canonicalHeaders.WriteString(name + ":" + value + "\n")
	}
	var rawQuery string
	switch q := call["raw_query"].(type) {
	case []byte:
		rawQuery = string(q)
	case identifierRawJSONBytes:
		rawQuery = string(q)
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	var canonicalQuery []string
	for _, key := range slices.Sorted(maps.Keys(query)) {
		values := slices.Sorted(slices.Values(query[key]))
		for _, value := range values {
			canonicalQuery = append(canonicalQuery, identifierAWSURIEncode(key)+"="+identifierAWSURIEncode(value))
		}
	}
	method, _ := call["method"].(string)
	escapedPath, _ := call["escaped_path"].(string)
	canonicalRequest := strings.Join([]string{method, escapedPath, strings.Join(canonicalQuery, "&"), canonicalHeaders.String(), signedHeaders, payloadHash}, "\n")
	requestSum := sha256.Sum256([]byte(canonicalRequest))
	scope := strings.Join(credential[1:], "/")
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(requestSum[:])
	sign := func(key []byte, data string) []byte {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(data))
		return mac.Sum(nil)
	}
	key := []byte("AWS4" + secret)
	for _, part := range credential[1:] {
		key = sign(key, part)
	}
	if want := hex.EncodeToString(sign(key, stringToSign)); want != signature {
		return fmt.Errorf("signature is not the one its own request gives")
	}
	return nil
}

// identifierAWSURIEncode is SigV4's URI encoding: every byte but an unreserved one as %XX.
func identifierAWSURIEncode(s string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// identifierWriteRecipientRows is what one side's database holds of the rows a write answer's
// write_recipients names: an events row's type and creation time by id, and a delivery attempt's
// creation time by the message or comment it delivers and its attempt number.
type identifierWriteRecipientRows struct {
	Event   func(id int64) (eventType string, createdAt time.Time, ok bool)
	Attempt func(itemID string, attempt int64) (createdAt time.Time, ok bool)
}

// identifierBindWriteRecipients binds the generated values of each side's write_recipients to the
// rows its own request wrote: the event id at each position of event_ids to the events row of that
// id on its side, of one type on both sides and created inside its side's request window, and each
// attempt's item_id to the delivery row of that item and attempt on its side, made inside its
// side's window. A value of another side's database, or of a row the request did not write, binds
// nothing and stays a difference.
func identifierBindWriteRecipients(lBody, rBody []byte, lWin, rWin identifierTimeWindow, l, r identifierWriteRecipientRows, binder *identifierIDBinder, idPaths map[string]string) {
	lRoot, lErr := decodeStrictJSON(lBody)
	rRoot, rErr := decodeStrictJSON(rBody)
	if lErr != nil || rErr != nil {
		return
	}
	lw, _ := identifierJSONAt(lRoot, "$.write_recipients")
	rw, _ := identifierJSONAt(rRoot, "$.write_recipients")
	lObj, lOK := lw.(map[string]any)
	rObj, rOK := rw.(map[string]any)
	if !lOK || !rOK {
		return
	}
	inside := func(win identifierTimeWindow, at time.Time) bool {
		return !win.Start.IsZero() && !win.End.IsZero() && win.contains(at)
	}
	lEvents, _ := lObj["event_ids"].([]any)
	rEvents, _ := rObj["event_ids"].([]any)
	for i := 0; i < len(lEvents) && i < len(rEvents); i++ {
		ln, lIsNumber := lEvents[i].(json.Number)
		rn, rIsNumber := rEvents[i].(json.Number)
		lid, le := ln.Int64()
		rid, re := rn.Int64()
		if !lIsNumber || !rIsNumber || le != nil || re != nil || lid == rid {
			continue
		}
		lType, lAt, lFound := l.Event(lid)
		rType, rAt, rFound := r.Event(rid)
		if !lFound || !rFound || lType != rType || !inside(lWin, lAt) || !inside(rWin, rAt) {
			continue
		}
		if binder.BindPair(ln.String(), rn.String(), "events.id") == nil {
			idPaths[fmt.Sprintf("$.write_recipients.event_ids[%d]", i)] = "events.id"
		}
	}
	lItems, _ := lObj["items"].([]any)
	rItems, _ := rObj["items"].([]any)
	for i := 0; i < len(lItems) && i < len(rItems); i++ {
		lAttempts, _ := identifierJSONAt(lItems[i], "$.attempts")
		rAttempts, _ := identifierJSONAt(rItems[i], "$.attempts")
		la, _ := lAttempts.([]any)
		ra, _ := rAttempts.([]any)
		for j := 0; j < len(la) && j < len(ra); j++ {
			lItem, _ := identifierJSONAt(la[j], "$.item_id")
			rItem, _ := identifierJSONAt(ra[j], "$.item_id")
			lNumber, _ := identifierJSONAt(la[j], "$.attempt")
			rNumber, _ := identifierJSONAt(ra[j], "$.attempt")
			ls, lIsString := lItem.(string)
			rs, rIsString := rItem.(string)
			ln, lIsNumber := lNumber.(json.Number)
			rn, rIsNumber := rNumber.(json.Number)
			if !lIsString || !rIsString || !lIsNumber || !rIsNumber || ls == rs || ln.String() != rn.String() {
				continue
			}
			attempt, err := ln.Int64()
			if err != nil {
				continue
			}
			path := fmt.Sprintf("$.write_recipients.items[%d].attempts[%d].item_id", i, j)
			if source, bound := binder.match(ls, rs); bound {
				idPaths[path] = source
				continue
			}
			lAt, lFound := l.Attempt(ls, attempt)
			rAt, rFound := r.Attempt(rs, attempt)
			if !lFound || !rFound || !inside(lWin, lAt) || !inside(rWin, rAt) {
				continue
			}
			if binder.BindPair(ls, rs, "delivery attempt item_id") == nil {
				idPaths[path] = "delivery attempt item_id"
			}
		}
	}
}

// identifierOwnAttemptValue is one member of a write_recipients attempt that the two answers give
// differently and each side's own delivery row explains (identifierOwnDeliveryConfig): At is its
// path below the answer's root, and Left and Right each side's value as fmt prints it.
type identifierOwnAttemptValue struct {
	At, Member, Left, Right string
}

// identifierOwnDeliveryConfig is cfg with a binding at each state and kept of a write_recipients
// attempt that the two answers give differently, judged on each side against that side's own
// message_deliveries row as its request effects left it. A broadcast answers once its messages
// commit and delivers behind its answer (api/broadcasts.go:247-268 at B b8d58194, :251-272 at H),
// and the answer reads each attempt's state as it then stands, its kept being state == "queued"
// (api/write_recipients.go:367-392 at B and H). The attempt's row is written pending
// (api/broadcasts.go:565 at B, :569 at H) and leaves pending once, for its settled state
// (api/message_delivery.go:836-837 and :605-606 at B, :837-838 and :606-607 at H, each updating
// only a pending row). So each side's state must be pending or its own row's settled state, its
// kept must follow that state, and the two rows must have settled alike; the rows themselves
// still compare exactly, and any other difference stays one.
func identifierOwnDeliveryConfig(left, right identifierObservedAnswer, cfg identifierComparisonConfig) identifierComparisonConfig {
	lItems, _ := identifierJSONAt(identifierDecodedBody(left), "$.write_recipients.items")
	rItems, _ := identifierJSONAt(identifierDecodedBody(right), "$.write_recipients.items")
	la, _ := lItems.([]any)
	ra, _ := rItems.([]any)
	paths := map[string]identifierTimestampBinding{}
	var own []identifierOwnAttemptValue
	for i := 0; i < len(la) && i < len(ra); i++ {
		lAttempts, _ := identifierJSONAt(la[i], "$.attempts")
		rAttempts, _ := identifierJSONAt(ra[i], "$.attempts")
		lAtt, _ := lAttempts.([]any)
		rAtt, _ := rAttempts.([]any)
		for j := 0; j < len(lAtt) && j < len(rAtt); j++ {
			l, _ := lAtt[j].(map[string]any)
			r, _ := rAtt[j].(map[string]any)
			if l == nil || r == nil || jsonEqualExact(l["state"], r["state"]) && jsonEqualExact(l["kept"], r["kept"]) {
				continue
			}
			lSettled, lErr := identifierOwnAttemptSettled(l, left.RequestEffects)
			rSettled, rErr := identifierOwnAttemptSettled(r, right.RequestEffects)
			var why error
			switch {
			case lErr != nil:
				why = fmt.Errorf("left: %w", lErr)
			case rErr != nil:
				why = fmt.Errorf("right: %w", rErr)
			case lSettled != rSettled:
				why = fmt.Errorf("the two delivery rows settled as %q and %q", lSettled, rSettled)
			}
			at := fmt.Sprintf("write_recipients.items[%d].attempts[%d]", i, j)
			for _, member := range []string{"state", "kept"} {
				if jsonEqualExact(l[member], r[member]) {
					continue
				}
				paths["$."+at+"."+member] = identifierTimestampBinding{Derived: identifierOwnAttemptBinding(why)}
				if why == nil {
					own = append(own, identifierOwnAttemptValue{At: at + "." + member, Member: member, Left: fmt.Sprint(l[member]), Right: fmt.Sprint(r[member])})
				}
			}
		}
	}
	if len(paths) == 0 {
		return cfg
	}
	merged := make(map[string]identifierTimestampBinding, len(cfg.TimestampPaths)+len(paths))
	maps.Copy(merged, cfg.TimestampPaths)
	maps.Copy(merged, paths)
	cfg.TimestampPaths, cfg.ownAttempts = merged, own
	return cfg
}

// identifierOwnAttemptSettled is the state that attempt's message_deliveries row, attempt being one
// attempt of a side's write_recipients, settled to in that side's request effects, or why the
// attempt's state and kept are not ones that row held: pending or the row's settled state, with
// kept true for queued alone.
func identifierOwnAttemptSettled(attempt map[string]any, effects *identifierRequestEffectDelta) (string, error) {
	state, _ := attempt["state"].(string)
	kept, isBool := attempt["kept"].(bool)
	item, _ := attempt["item_id"].(string)
	number, isNumber := attempt["attempt"].(json.Number)
	switch {
	case !isBool || item == "" || !isNumber:
		return "", fmt.Errorf("the attempt names no item, attempt number or kept")
	case kept != (state == "queued"):
		return "", fmt.Errorf("the attempt's kept %t does not follow its state %q", kept, state)
	case effects == nil:
		return "", fmt.Errorf("the side observed no request effects")
	}
	var settled []string
	for _, row := range effects.Tables["message_deliveries"] {
		image := identifierRowImage(row)
		if image["message_id"] == item && image["attempt"] == number {
			rowState, _ := image["state"].(string)
			settled = append(settled, rowState)
		}
	}
	switch {
	case len(settled) != 1:
		return "", fmt.Errorf("its request effects hold %d message_deliveries rows of the attempt", len(settled))
	case settled[0] == "pending":
		return "", fmt.Errorf("its delivery row has not left pending")
	case state != "pending" && state != settled[0]:
		return "", fmt.Errorf("the attempt's state %q is neither pending nor its own delivery row's settled state %q", state, settled[0])
	}
	return settled[0], nil
}

// identifierOwnAttemptBinding binds a member identifierOwnDeliveryConfig judged: why is nil where
// each side's own delivery row explains the member's value, and otherwise says why it does not.
func identifierOwnAttemptBinding(why error) func(path string, left, right any, permit func(left, right any) error, res *identifierComparisonResult) {
	return func(path string, left, right any, _ func(left, right any) error, res *identifierComparisonResult) {
		if why != nil {
			res.differ(fmt.Sprintf("%s is not a value its own delivery row explains: %v", path, why), identifierGeneratedFact("own-delivery-row", path, "not a value its own delivery row explains", left, right))
			return
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{
			Path: path, Kind: "own-delivery-row", Source: "pending or its own message_deliveries row's settled state on each side, both rows settled alike",
		})
	}
}

// identifierStoredErrorConfig is cfg with each side's stored copy of its answer judged under cfg's
// R4 permission at $.error, where cfg holds one: a refusal whose text the case lets the two sides
// word differently (api/results.go:1461,1469 at B b8d58194, :1464,1472 at H) is stored by its
// keyed write as the handler wrote it (api/request_keys.go:1758 at B, :1775 at H). So in the
// request_keys row the left side's request stored, after.response.json.error must be each side's
// own answer's error and after.response.raw each side's own answer's bytes, and the two errors
// must pass that permission. A permission the comparison already holds at either path
// (r4PermitStoredErrors) stays, and any other value there stays a difference.
func identifierStoredErrorConfig(left, right identifierObservedAnswer, cfg identifierComparisonConfig) identifierComparisonConfig {
	var perm identifierR4Permission
	for _, p := range cfg.R4Permissions {
		if p.Path == "$.error" && p.Member == "" {
			perm = p
		}
	}
	key, ok := identifierStoredRequestKey(left.RequestEffects)
	if perm.Check == nil || !ok || !identifierStoredResponseKept(left.RequestEffects, key) {
		return cfg
	}
	roles := identifierModeRoles[cfg.Mode]
	if roles[0] == "" {
		roles = [2]string{"left", "right"}
	}
	lErr, _ := identifierJSONAt(identifierDecodedBody(left), "$.error")
	rErr, _ := identifierJSONAt(identifierDecodedBody(right), "$.error")
	judge := func(what string, lOwn, rOwn bool) error {
		for i, own := range [2]bool{lOwn, rOwn} {
			if !own {
				return fmt.Errorf("%s's stored copy differs from its own answer's %s", roles[i], what)
			}
		}
		return perm.Check(lErr, rErr)
	}
	ownBytes := func(stored any, obs identifierObservedAnswer) bool {
		raw, ok := identifierEffectBytes(stored)
		return ok && bytes.Equal(raw, obs.Body)
	}
	byPath := maps.Clone(cfg.r4TablePerms["request_keys"])
	if byPath == nil {
		byPath = map[string]identifierR4Permission{}
	}
	for column, check := range map[string]func(l, r any) error{
		"after.response.json.error": func(l, r any) error { return judge("error", jsonEqualExact(l, lErr), jsonEqualExact(r, rErr)) },
		"after.response.raw":        func(l, r any) error { return judge("bytes", ownBytes(l, left), ownBytes(r, right)) },
	} {
		path := r4TableLocation("request_keys", key, column).canonicalPath()
		if _, held := byPath[path]; !held {
			byPath[path] = identifierR4Permission{RuleID: perm.RuleID, Path: path, Check: check}
		}
	}
	tables := maps.Clone(cfg.r4TablePerms)
	if tables == nil {
		tables = map[string]map[string]identifierR4Permission{}
	}
	tables["request_keys"] = byPath
	cfg.r4TablePerms = tables
	return cfg
}

// identifierSoftT is the testing.TB a W-to-B binder runs under: the difference inventory records
// the W-to-B comparison and never asserts it, so a binder check that fails there fails no test.
// It logs and counts each failure, and a fatal one stops the binder alone (identifierRunSoftly).
type identifierSoftT struct {
	testing.TB
	failures int
}

type identifierSoftStop struct{}

func (s *identifierSoftT) Error(args ...any) {
	s.failures++
	s.TB.Log(append([]any{"soft check failed:"}, args...)...)
}

func (s *identifierSoftT) Errorf(format string, args ...any) {
	s.failures++
	s.TB.Logf("soft check failed: "+format, args...)
}

func (s *identifierSoftT) Fatal(args ...any) {
	s.Error(args...)
	panic(identifierSoftStop{})
}

func (s *identifierSoftT) Fatalf(format string, args ...any) {
	s.Errorf(format, args...)
	panic(identifierSoftStop{})
}

func (s *identifierSoftT) Fail()                { s.failures++ }
func (s *identifierSoftT) Failed() bool         { return s.failures > 0 }
func (s *identifierSoftT) FailNow()             { s.failures++; panic(identifierSoftStop{}) }
func (s *identifierSoftT) Skip(...any)          { panic(identifierSoftStop{}) }
func (s *identifierSoftT) Skipf(string, ...any) { panic(identifierSoftStop{}) }
func (s *identifierSoftT) SkipNow()             { panic(identifierSoftStop{}) }

// identifierRunSoftly runs fn under an identifierSoftT of t and answers how many of its checks
// failed; a fatal check ends fn there.
func identifierRunSoftly(t testing.TB, fn func(testing.TB)) int {
	soft := &identifierSoftT{TB: t}
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, stopped := r.(identifierSoftStop); !stopped {
					panic(r)
				}
			}
		}()
		fn(soft)
	}()
	return soft.failures
}

// identifierMintedTokenMatches reports whether token is the plaintext of the agent_tokens row that
// stores prefix and hash: a personal token is "dsp_" and then the stored prefix
// (api/agent_tokens.go PersonalAgentTokenPrefix and the prefix it slices after it), and its SHA-256
// is the stored hash.
func identifierMintedTokenMatches(token, prefix string, hash []byte) bool {
	sum := sha256.Sum256([]byte(token))
	return prefix != "" && strings.HasPrefix(token, "dsp_"+prefix) && bytes.Equal(sum[:], hash)
}

// identifierTokenRow is what the agent_tokens row a token id names holds on one side: whose token
// it is and its name.
type identifierTokenRow struct{ Owner, Name string }

// identifierBindActTokenIDs binds each act.token_id two answers hold at one path to the
// agent_tokens row that minted it on its own side (lookup): both rows are one owner's token of one
// name, which the case's fixture mints once on each stack. An id no row of its own side holds, or
// whose row is another owner's or another name's token, binds nothing.
func identifierBindActTokenIDs(lRoot, rRoot any, lLookup, rLookup func(id string) (identifierTokenRow, bool), binder *identifierIDBinder, idPaths map[string]string) {
	var walk func(path, parent string, l, r any)
	walk = func(path, parent string, l, r any) {
		switch lv := l.(type) {
		case map[string]any:
			rv, ok := r.(map[string]any)
			if !ok {
				return
			}
			for key, child := range lv {
				if rc, has := rv[key]; has {
					walk(path+"."+key, key, child, rc)
				}
			}
		case []any:
			rv, ok := r.([]any)
			if !ok || len(rv) != len(lv) {
				return
			}
			for i := range lv {
				walk(fmt.Sprintf("%s[%d]", path, i), parent, lv[i], rv[i])
			}
		case string:
			rs, ok := r.(string)
			if !ok || lv == rs || !strings.HasSuffix(path, ".act.token_id") {
				return
			}
			if source, bound := binder.match(lv, rs); bound {
				idPaths[path] = source
				return
			}
			lRow, lFound := lLookup(lv)
			rRow, rFound := rLookup(rs)
			if !lFound || !rFound || lRow != rRow || binder.BindPair(lv, rs, "agent_tokens.id") != nil {
				return
			}
			idPaths[path] = "agent_tokens.id"
		}
	}
	walk("$", "", lRoot, rRoot)
}

// identifierR4TransformPermission is an answer path's R4 permission, held to one approved transform
// (verifyR4Transform) as the r4 families declare it through r4PermittedTransform.
func identifierR4TransformPermission(path string, transform r4PermittedTransform) identifierR4Permission {
	return identifierR4Permission{RuleID: transform.RuleID, Path: path, Check: func(left, right any) error {
		return verifyR4Transform(transform, left, right)
	}}
}

// TestIdentifierRefusalBuildBindingsRejectOtherSources holds each binding the refusal-build
// comparisons gained to its own side's source: every positive case binds, and a value bound to the
// other side's row, to a row the request did not write, or left unbound still fails.
func TestIdentifierRefusalBuildBindingsRejectOtherSources(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + time.Second)}
	answer := func(body string, win identifierTimeWindow, header http.Header) identifierObservedAnswer {
		if header == nil {
			header = http.Header{}
		}
		return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: header, Body: []byte(body), Window: win}
	}
	equal := func(l, r identifierObservedAnswer, cfg identifierComparisonConfig) bool {
		return compareIdentifierAnswersUnrecorded(l, r, cfg).Equal
	}

	t.Run("write-recipients-bind-to-each-side's-own-written-rows", func(t *testing.T) {
		body := func(events [2]int, item string) string {
			return fmt.Sprintf(`{"write_recipients":{"known":true,"items":[{"kind":"session","id":"s","state":"attempted","attempts":[{"item_id":%q,"target":"session:s","state":"sent","delivery":"steer","session_id":"s","kept":false,"attempt":1}]}],"event_ids":[%d,%d]}}`, item, events[0], events[1])
		}
		type event struct {
			kind string
			at   time.Time
		}
		rows := func(events map[int64]event, attempts map[string]time.Time) identifierWriteRecipientRows {
			return identifierWriteRecipientRows{
				Event: func(id int64) (string, time.Time, bool) {
					e, ok := events[id]
					return e.kind, e.at, ok
				},
				Attempt: func(item string, attempt int64) (time.Time, bool) {
					at, ok := attempts[item]
					return at, ok && attempt == 1
				},
			}
		}
		lRows := rows(map[int64]event{8: {"message.created", lWin.Start}, 9: {"message.delivery", lWin.End}}, map[string]time.Time{"m-l": lWin.Start})
		goodRight := func() (map[int64]event, map[string]time.Time) {
			return map[int64]event{2: {"message.created", rWin.Start}, 3: {"message.delivery", rWin.End}}, map[string]time.Time{"m-r": rWin.Start}
		}
		check := func(rEvents map[int64]event, rAttempts map[string]time.Time) bool {
			binder, ids := newIdentifierIDBinder(), map[string]string{}
			l, r := answer(body([2]int{8, 9}, "m-l"), lWin, nil), answer(body([2]int{2, 3}, "m-r"), rWin, nil)
			identifierBindWriteRecipients(l.Body, r.Body, lWin, rWin, lRows, rows(rEvents, rAttempts), binder, ids)
			return equal(l, r, identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: ids})
		}
		if !check(goodRight()) {
			t.Fatal("event ids and attempt items each side's own request wrote must bind")
		}
		for name, mutate := range map[string]func(map[int64]event, map[string]time.Time){
			"event-only-in-the-other-side's-database": func(e map[int64]event, _ map[string]time.Time) { delete(e, 3) },
			"event-written-before-the-request": func(e map[int64]event, _ map[string]time.Time) {
				e[3] = event{"message.delivery", rWin.Start.Add(-time.Hour)}
			},
			"event-of-another-type":                     func(e map[int64]event, _ map[string]time.Time) { e[3] = event{"message.edited", rWin.End} },
			"attempt-only-in-the-other-side's-database": func(_ map[int64]event, a map[string]time.Time) { delete(a, "m-r") },
			"attempt-made-before-the-request":           func(_ map[int64]event, a map[string]time.Time) { a["m-r"] = rWin.Start.Add(-time.Hour) },
		} {
			events, attempts := goodRight()
			mutate(events, attempts)
			if check(events, attempts) {
				t.Errorf("%s: the value must stay unbound", name)
			}
		}
	})

	t.Run("an-attempt-state-binds-as-one-its-own-delivery-row-held", func(t *testing.T) {
		// Each side's broadcast answer, kept in its own request_keys row, with the message_deliveries
		// row its request effects left for the attempt.
		side := func(item string, win identifierTimeWindow, state string, kept bool, settled string) identifierObservedAnswer {
			text := fmt.Sprintf(`{"id":"b","write_recipients":{"known":true,"items":[{"kind":"session","id":"s","state":"attempted","attempts":[{"item_id":%q,"target":"session:s","state":%q,"delivery":"btw","session_id":"s","kept":%t,"attempt":1}]}],"event_ids":[]}}`+"\n", item, state, kept)
			a := answer(text, win, http.Header{"Content-Length": {strconv.Itoa(len(text))}})
			a.RequestEffects = &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{
					"message_deliveries": {{Key: "message_id=" + item + ",attempt=1", Columns: map[string]any{"operation": "added", "after": map[string]any{
						"message_id": item, "attempt": json.Number("1"), "delivery": "btw", "session_id": "s", "state": settled,
					}}}},
					"request_keys": {{Key: "login=ada,idempotency_key=k", Columns: map[string]any{"operation": "added", "after": map[string]any{
						"login": "ada", "idempotency_key": "k", "response": identifierEffectPayload([]byte(text)),
					}}}},
				},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
			}
			return a
		}
		compare := func(l, r identifierObservedAnswer) identifierComparisonResult {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair("m-l", "m-r", "messages.id"); err != nil {
				t.Fatal(err)
			}
			return compareIdentifierAnswersUnrecorded(l, r, identifierComparisonConfig{
				Mode: compareBToH, IDBinder: binder, IDPaths: map[string]string{"$.write_recipients.items[0].attempts[0].item_id": "messages.id"},
			})
		}
		pending := side("m-l", lWin, "pending", false, "queued")
		if res := compare(pending, side("m-r", rWin, "queued", true, "queued")); !res.Equal {
			t.Fatalf("an answer that read its attempt pending and one that read it queued must bind, stored copies and lengths included, where both rows settled queued: %v", res.Differences)
		}
		for name, right := range map[string]identifierObservedAnswer{
			"a-state-its-own-row-never-held":      side("m-r", rWin, "failed", false, "queued"),
			"kept-that-does-not-follow-its-state": side("m-r", rWin, "queued", false, "queued"),
			"rows-that-settled-apart":             side("m-r", rWin, "failed", false, "failed"),
			"a-row-that-has-not-left-pending":     side("m-r", rWin, "queued", true, "pending"),
		} {
			if res := compare(pending, right); res.Equal {
				t.Errorf("%s: the answers must differ", name)
			}
		}
		if res := compare(side("m-l", lWin, "queued", true, "failed"), side("m-r", rWin, "queued", true, "queued")); res.Equal {
			t.Fatal("equal answers over delivery rows that settled apart must fail at the rows")
		}
	})

	t.Run("act-token-ids-bind-to-each-side's-minting-row", func(t *testing.T) {
		l := answer(`{"author":{"act":{"token_id":"tok-l"}}}`, lWin, nil)
		r := answer(`{"author":{"act":{"token_id":"tok-r"}}}`, rWin, nil)
		lRoot, rRoot := identifierDecodedBody(l), identifierDecodedBody(r)
		person := identifierTokenRow{Owner: "ada@example.test", Name: "idref-person"}
		lookup := func(rows map[string]identifierTokenRow) func(string) (identifierTokenRow, bool) {
			return func(id string) (identifierTokenRow, bool) { row, ok := rows[id]; return row, ok }
		}
		check := func(rRows map[string]identifierTokenRow) bool {
			binder, ids := newIdentifierIDBinder(), map[string]string{}
			identifierBindActTokenIDs(lRoot, rRoot, lookup(map[string]identifierTokenRow{"tok-l": person}), lookup(rRows), binder, ids)
			return equal(l, r, identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: ids})
		}
		if !check(map[string]identifierTokenRow{"tok-r": person}) {
			t.Fatal("token ids each side's own row minted for one owner and name must bind")
		}
		if check(map[string]identifierTokenRow{"tok-l": person}) {
			t.Fatal("a token id only the other side's database holds must stay unbound")
		}
		if check(map[string]identifierTokenRow{"tok-r": {Owner: person.Owner, Name: "actrow-approve"}}) {
			t.Fatal("a token id of another token must stay unbound")
		}
	})

	t.Run("minted-token-matches-its-own-row-only", func(t *testing.T) {
		token := "dsp_ABCDEFGHsecret"
		sum := sha256.Sum256([]byte(token))
		other := sha256.Sum256([]byte("dsp_ABCDEFGHother"))
		if !identifierMintedTokenMatches(token, "ABCDEFGH", sum[:]) {
			t.Fatal("a token is dsp_, its stored prefix and the rest, and hashes to its stored hash")
		}
		if identifierMintedTokenMatches(token, "ABCDEFGH", other[:]) || identifierMintedTokenMatches(token, "XXXXXXXX", sum[:]) {
			t.Fatal("a token another row's hash or prefix holds must not match")
		}
	})

	t.Run("stored-values-bind-only-their-own-side's-source", func(t *testing.T) {
		binder := newIdentifierIDBinder()
		if err := binder.BindPair("a", "X", "priority_nodes.rank"); err != nil {
			t.Fatal(err)
		}
		cfg := identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: map[string]string{"$.rank": "priority_nodes.rank"}}
		if !equal(answer(`{"rank":"a"}`, lWin, nil), answer(`{"rank":"X"}`, rWin, nil), cfg) {
			t.Fatal("a rank bound to each side's stored rank must bind")
		}
		if equal(answer(`{"rank":"a"}`, lWin, nil), answer(`{"rank":"Y"}`, rWin, nil), cfg) {
			t.Fatal("a rank its own side does not store must stay unbound")
		}
		stored := start.Add(-time.Hour)
		at := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
		for _, tc := range []struct {
			name        string
			binding     identifierTimestampBinding
			left, right time.Time
			wantEqual   bool
		}{
			{"read-through-written-by-each-request", identifierTimestampBinding{SourceColumn: "user_threads.read_through", LeftExpected: lWin.Start, RightExpected: rWin.Start}, lWin.Start, rWin.Start, true},
			{"read-through-another-row-holds", identifierTimestampBinding{SourceColumn: "user_threads.read_through", LeftExpected: lWin.Start, RightExpected: rWin.Start}, lWin.Start, rWin.End, false},
			{"updated-at-as-the-request-found-it", identifierTimestampBinding{SourceColumn: "issues.updated_at", LeftExpected: stored, RightExpected: stored.Add(time.Minute), Preexisting: true}, stored, stored.Add(time.Minute), true},
			{"updated-at-the-request-moved", identifierTimestampBinding{SourceColumn: "issues.updated_at", LeftExpected: lWin.Start, RightExpected: stored.Add(time.Minute), Preexisting: true}, stored, stored.Add(time.Minute), false},
			{"read-through-as-the-restore-found-it", identifierTimestampBinding{SourceColumn: "user_threads.read_through", LeftExpected: stored, RightExpected: stored.Add(2 * time.Minute), Preexisting: true}, stored, stored.Add(2 * time.Minute), true},
			{"read-through-another-thread-holds", identifierTimestampBinding{SourceColumn: "user_threads.read_through", LeftExpected: stored, RightExpected: stored.Add(2 * time.Minute), Preexisting: true}, stored, stored.Add(3 * time.Minute), false},
			{"read-through-found-before-the-window-not-declared-found", identifierTimestampBinding{SourceColumn: "user_threads.read_through", LeftExpected: stored, RightExpected: stored.Add(2 * time.Minute)}, stored, stored.Add(2 * time.Minute), false},
		} {
			got := equal(answer(`{"at":"`+at(tc.left)+`"}`, lWin, nil), answer(`{"at":"`+at(tc.right)+`"}`, rWin, nil),
				identifierComparisonConfig{Mode: compareBToH, TimestampPaths: map[string]identifierTimestampBinding{"$.at": tc.binding}})
			if got != tc.wantEqual {
				t.Errorf("%s: equal=%v, want %v", tc.name, got, tc.wantEqual)
			}
		}
	})

	t.Run("refs-bind-through-the-ids-they-embed", func(t *testing.T) {
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000e1", "0195d1a0-3242-7000-8000-0000000000e2"
		ref := func(id string) string { return `{"ref":"dispatch://K-1/ask/` + id + `"}` }
		for _, tc := range []struct {
			name      string
			bind      [2]string
			wantEqual bool
		}{
			{"embedded-id-bound-from-its-source", [2]string{lID, rID}, true},
			{"embedded-id-bound-to-another-row", [2]string{lID, "0195d1a0-3242-7000-8000-0000000000e9"}, false},
			{"embedded-id-unbound", [2]string{"0195d1a0-3242-7000-8000-0000000000e8", rID}, false},
		} {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(tc.bind[0], tc.bind[1], "asks.id"); err != nil {
				t.Fatal(err)
			}
			got := equal(answer(ref(lID), lWin, nil), answer(ref(rID), rWin, nil), identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: map[string]string{"$.ref": "asks.id:ref"}})
			if got != tc.wantEqual {
				t.Errorf("%s: equal=%v, want %v", tc.name, got, tc.wantEqual)
			}
		}
	})

	t.Run("compat-refusals-hold-to-their-approved-transform", func(t *testing.T) {
		const route = "PUT /api/v2/asks/{id}/followers/{session_id}"
		link := identifierR4TransformPermission("header:Link", r4PermittedTransform{
			RuleID: "R4/unfilled-successor-link", Kind: r4TransformUnfilledSuccessorLink,
			Expected: `</api/v2>; rel="successor-version"; title="` + route + `"`,
		})
		bLink := `</api/v2/asks/abc/followers/%0D>; rel="successor-version"`
		for _, tc := range []struct {
			name, hLink string
			wantEqual   bool
		}{
			{"unfilled-link-of-the-route", `</api/v2>; rel="successor-version"; title="` + route + `"`, true},
			{"filled-link-as-B-sends-it", bLink, false},
			{"unfilled-link-of-another-route", `</api/v2>; rel="successor-version"; title="DELETE /api/v2/asks/{id}/followers/{session_id}"`, false},
		} {
			got := equal(answer(`{}`, lWin, http.Header{"Link": {bLink}}), answer(`{}`, rWin, http.Header{"Link": {tc.hLink}}),
				identifierComparisonConfig{Mode: compareBToH, R4Permissions: []identifierR4Permission{link}})
			if got != tc.wantEqual {
				t.Errorf("%s: equal=%v, want %v", tc.name, got, tc.wantEqual)
			}
		}
		sent := "\rdispatch://K-1/artifact/shot-png"
		words := identifierR4TransformPermission("$.error", r4PermittedTransform{RuleID: "R4/whole-identifier", Kind: r4TransformWholeIdentifier, Slot: sent, Quoted: true})
		bErr := fmt.Sprintf(`{"error":%q}`, fmt.Sprintf("screenshot %q names no image document of K-1", sent))
		hErr := fmt.Sprintf(`{"error":%q}`, fmt.Sprintf("screenshot %q names no image document of K-1", r4LoneCRWords))
		if !equal(answer(bErr, lWin, nil), answer(hErr, rWin, nil), identifierComparisonConfig{Mode: compareBToH, R4Permissions: []identifierR4Permission{words}}) {
			t.Fatal("a refusal naming the screenshot as LoneCRWords must take the whole-identifier transform")
		}
		if equal(answer(bErr, lWin, nil), answer(bErr, rWin, nil), identifierComparisonConfig{Mode: compareBToH, R4Permissions: []identifierR4Permission{words}}) {
			t.Fatal("an H refusal that still names the raw screenshot must fail")
		}
	})

	t.Run("a-stored-refusal-copy-is-judged-as-its-own-side's-answer", func(t *testing.T) {
		// Each side's refusal of a recording's screenshot (api/results.go), text, with the copy the
		// request_keys row of its keyed write stored, stored.
		const key = "login=ada,idempotency_key=k"
		sent := "\rdispatch://K-1/artifact/shot-png"
		refusal := func(screenshot string) string {
			return fmt.Sprintf(`{"code":"RESULT_INPUT","error":%q}`, fmt.Sprintf("screenshot %q names no image document of K-1 or K-1", screenshot)) + "\n"
		}
		side := func(text, stored string, win identifierTimeWindow) identifierObservedAnswer {
			a := answer(text, win, nil)
			a.Status = http.StatusBadRequest
			a.RequestEffects = &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{"request_keys": {{Key: key, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"login": "ada", "idempotency_key": "k", "response": identifierEffectPayload([]byte(stored)),
				}}}}},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
			}
			return a
		}
		words := identifierR4TransformPermission("$.error", r4PermittedTransform{RuleID: "R4/whole-identifier", Kind: r4TransformWholeIdentifier, Slot: sent, Quoted: true})
		compare := func(mode identifierComparisonMode, l, r identifierObservedAnswer, perms ...identifierR4Permission) identifierComparisonResult {
			return compareIdentifierAnswersUnrecorded(l, r, identifierComparisonConfig{Mode: mode, R4Permissions: perms})
		}
		failsAt := func(res identifierComparisonResult, column string) bool {
			prefix := r4TableLocation("request_keys", key, column).canonicalPath() + " failed R4 rule R4/whole-identifier: "
			return slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, prefix) })
		}
		bText, hText := refusal(sent), refusal(r4LoneCRWords)
		b, h := side(bText, bText, lWin), side(hText, hText, rWin)
		for _, mode := range []identifierComparisonMode{compareBToH, compareWToH} {
			if res := compare(mode, b, h, words); !res.Equal {
				t.Fatalf("%s: stored refusals that each hold their own side's answer must take the case's $.error permission at the stored error and bytes: %v", mode, res.Differences)
			}
		}
		if compare(compareBToH, b, h).Equal {
			t.Fatal("refusals that differ where the comparison holds no $.error permission must fail")
		}
		for _, tc := range []struct {
			name, column string
			l, r         identifierObservedAnswer
		}{
			{"H's-stored-error-one-byte-off-its-answer's", "after.response.json.error", b, side(hText, strings.Replace(hText, "image", "imago", 1), rWin)},
			{"B's-stored-bytes-one-byte-off-its-answer's", "after.response.raw", side(bText, strings.Replace(bText, `"code":`, `"code": `, 1), lWin), h},
			{"H's-stored-copy-of-B's-refusal", "after.response.json.error", b, side(hText, bText, rWin)},
		} {
			if res := compare(compareBToH, tc.l, tc.r, words); !failsAt(res, tc.column) {
				t.Errorf("%s: must fail at the stored %s: %v", tc.name, tc.column, res.Differences)
			}
		}
	})

	t.Run("w-to-b-source-forms", func(t *testing.T) {
		for source, want := range map[string]string{
			"asks.id":                  "asks|id",
			"comments.anchor.block_id": "comments|anchor->>'block_id'",
			"asks.id:ref":              `asks|'dispatch://' || issue_key || '/ask/' || id::text`,
			"comments.id:href":         `comments|'/issues/' || issue_key || '/comments/' || id::text`,
		} {
			table, expr, ok := identifierWToBSourceQuery(source)
			if !ok || table+"|"+expr != want {
				t.Errorf("%s reads %s|%s (ok=%v), want %s", source, table, expr, ok, want)
			}
		}
		for _, source := range []string{"carries asks.id", "graph_nodes.address; drop", "asks"} {
			if _, _, ok := identifierWToBSourceQuery(source); ok {
				t.Errorf("%s must name no source query", source)
			}
		}
	})

	t.Run("list-v1-takes-only-its-own-text", func(t *testing.T) {
		w := answer("[]\n", lWin, http.Header{"Content-Type": {"application/json"}, "Vary": {"Accept-Encoding", "Dispatch-Trees"}})
		for name, tc := range map[string]struct {
			vary      []string
			wantEqual bool
		}{
			"separate-field-lines": {[]string{"Accept-Encoding", "Dispatch-Trees", "Prefer"}, true},
			"one-joined-line":      {[]string{"Accept-Encoding, Dispatch-Trees, Prefer"}, false},
		} {
			b := answer("[]\n", rWin, http.Header{"Content-Type": {"application/json"}, "Vary": tc.vary})
			if got := equal(w, b, identifierComparisonConfig{Mode: compareWToB, CompatRules: []identifierCompatibilityRule{wb2UnkeyedNoPreferVary()}}); got != tc.wantEqual {
				t.Errorf("WB-2 %s: equal=%v, want %v", name, got, tc.wantEqual)
			}
		}
		for name, want := range map[string]expectedWriteRecipients{
			"unknown-audience":         {Known: false, Items: []expectedRecipientItem{}, EventIDs: []int64{}},
			"queued-direct-message":    {Known: true, EventIDs: []int64{1, 2}, Items: []expectedRecipientItem{{Kind: "session", ID: "s", State: "attempted", Attempts: []expectedRecipientAttempt{{ItemID: "m", Target: "session:s", State: "queued", Delivery: "steer", Kept: true, Attempt: 1}}}}},
			"item-of-no-captured-kind": {Known: true, EventIDs: []int64{1}, Items: []expectedRecipientItem{{Kind: "person", ID: "ada", State: "inbox"}}},
		} {
			if pattern, err := identifierWB1Pattern(want); err == nil {
				t.Errorf("%s matched captured pattern %q", name, pattern)
			}
		}
		if pattern, err := identifierWB1Pattern(expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{7}}); err != nil || pattern != "known event, no recipient" {
			t.Errorf("an appended event with no recipient is the known-event pattern, got %q %v", pattern, err)
		}
	})

	t.Run("wb1-storage-clause-applies-only-to-a-kept-answer", func(t *testing.T) {
		const key = "idempotency_key=k,login=ada"
		wBody := `{"token":"dsp_secret"}` + "\n"
		bBody := `{"token":"dsp_secret","write_recipients":{"known":true,"items":[],"event_ids":[]}}` + "\n"
		stored := func(win identifierTimeWindow, response any) *identifierRequestEffectDelta {
			return &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{"request_keys": {{Key: key, Columns: map[string]any{
					"operation": "added", "after": map[string]any{"idempotency_key": "k", "login": "ada", "response": response},
				}}}},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
			}
		}
		check := func(wResponse, bResponse any) (identifierComparisonResult, int) {
			w, b := answer(wBody, lWin, nil), answer(bBody, rWin, nil)
			w.Status, b.Status = http.StatusCreated, http.StatusCreated
			w.RequestEffects, b.RequestEffects = stored(lWin, wResponse), stored(rWin, bResponse)
			rules := identifierRefusalBuildWToBRules(identifierWToBCase{Method: http.MethodPost, Path: "/api/v1/me/agent-tokens", Keyed: true, W: w, B: b, BEffects: b.RequestEffects})
			return compareIdentifierAnswersUnrecorded(w, b, identifierRefusalBuildWToBConfig(w, b, identifierRefusalBuildWToB{Rules: rules})), len(rules.TableCompat)
		}
		if res, clauses := check(nil, nil); !res.Equal || clauses != 0 {
			t.Fatalf("an answer neither side stored must take no WB-1 storage clause and compare equal: clauses=%d differences=%v", clauses, res.Differences)
		}
		if res, _ := check(nil, identifierEffectPayload([]byte(bBody))); res.Equal {
			t.Fatal("W storing no answer while B stores one must fail")
		}
		if res, _ := check(identifierEffectPayload([]byte(wBody)), nil); res.Equal {
			t.Fatal("B storing no answer while W stores one must fail")
		}
		if res, clauses := check(identifierEffectPayload([]byte(wBody)), identifierEffectPayload([]byte(bBody))); !res.Equal || clauses != 1 {
			t.Fatalf("answers both sides stored, B's with write_recipients appended, must meet WB-1's storage clause: clauses=%d differences=%v", clauses, res.Differences)
		}
	})

	t.Run("soft-binder-checks-fail-no-test", func(t *testing.T) {
		reached := false
		failures := identifierRunSoftly(t, func(tb testing.TB) {
			tb.Errorf("first")
			tb.Fatalf("second")
			reached = true
		})
		if failures != 2 || reached || t.Failed() {
			t.Fatalf("failures=%d reached=%v failed=%v: a soft check counts, a fatal one stops the binder alone", failures, reached, t.Failed())
		}
	})

	t.Run("w-to-b-binds-by-the-case-binder-run-on-w-and-b", func(t *testing.T) {
		const wID, bID = "0195d1a0-3242-7000-8000-0000000000f1", "0195d1a0-3242-7000-8000-0000000000f2"
		wAt, bAt := lWin.Start.Add(time.Second), rWin.Start.Add(time.Second)
		w := answer(fmt.Sprintf(`{"id":%q,"created_at":%q}`, wID, wAt.Format(time.RFC3339Nano)), lWin, nil)
		b := answer(fmt.Sprintf(`{"id":%q,"created_at":%q}`, bID, bAt.Format(time.RFC3339Nano)), rWin, nil)
		check := func(pair [2]string, left, right time.Time) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(pair[0], pair[1], "issues.id"); err != nil {
				t.Fatal(err)
			}
			return equal(w, b, identifierRefusalBuildWToBConfig(w, b, identifierRefusalBuildWToB{
				Binder:  binder,
				IDPaths: map[string]string{"$.id": "issues.id"},
				TimestampPaths: map[string]identifierTimestampBinding{
					"$.created_at": {SourceColumn: "issues.created_at", LeftExpected: left, RightExpected: right},
				},
			}))
		}
		if !check([2]string{wID, bID}, wAt, bAt) {
			t.Fatal("values the binder bound W-left from each side's own rows must bind")
		}
		if check([2]string{wID, "0195d1a0-3242-7000-8000-0000000000f9"}, wAt, bAt) {
			t.Fatal("an id bound to another row of B must stay unbound")
		}
		if check([2]string{wID, bID}, bAt, bAt) {
			t.Fatal("a W time bound to B's source value must fail")
		}
		if equal(w, b, identifierRefusalBuildWToBConfig(w, b, identifierRefusalBuildWToB{IDPaths: map[string]string{"$.id": "issues.id"}})) {
			t.Fatal("a generated id with no binding and no stored source must stay unbound")
		}
	})

	t.Run("w-comparisons-fail-outside-collect-mode-on-unexplained-differences", func(t *testing.T) {
		vary := func(win identifierTimeWindow, lines ...string) identifierObservedAnswer {
			return answer("[]\n", win, http.Header{"Content-Type": {"application/json"}, "Vary": lines})
		}
		w := vary(lWin, "Accept-Encoding", "Dispatch-Trees")
		compare := func(mode identifierComparisonMode, right identifierObservedAnswer) identifierComparisonResult {
			rules := identifierRefusalBuildWToBRules(identifierWToBCase{Method: http.MethodPost, Path: "/api/v1/issues", W: w, B: right})
			return compareIdentifierAnswersUnrecorded(w, right, identifierRefusalBuildWToBConfig(w, right, identifierRefusalBuildWToB{Mode: mode, Rules: rules}))
		}
		for _, mode := range []identifierComparisonMode{compareWToB, compareWToH} {
			if failure := identifierWarningComparisonFailure(compare(mode, vary(rWin, "Accept-Encoding", "Dispatch-Trees", "Prefer")), false); failure != "" {
				t.Errorf("%s: a difference list v1 names (WB-2) must pass: %s", mode, failure)
			}
			unlisted := compare(mode, vary(rWin, "Accept-Encoding, Dispatch-Trees, Prefer"))
			if identifierWarningComparisonFailure(unlisted, false) == "" {
				t.Errorf("%s: a difference list v1 does not name must fail outside collect mode", mode)
			}
			if failure := identifierWarningComparisonFailure(unlisted, true); failure != "" {
				t.Errorf("%s: collect mode must record the difference, not fail on it: %s", mode, failure)
			}
		}

		loneCR := identifierR4Permission{RuleID: "R4/lone-cr-as-lf", Path: "$.title", Check: func(l, r any) error {
			if ls, _ := l.(string); r4StringLoneCRToLF(ls) == r {
				return nil
			}
			return fmt.Errorf("H's value is not W's with each lone CR written as LF")
		}}
		wTitle, hTitle := answer(`{"title":"a\rb"}`+"\n", lWin, nil), answer(`{"title":"a\nb"}`+"\n", rWin, nil)
		toH := func(perms ...identifierR4Permission) identifierComparisonResult {
			return compareIdentifierAnswersUnrecorded(wTitle, hTitle, identifierRefusalBuildWToBConfig(wTitle, hTitle, identifierRefusalBuildWToB{Mode: compareWToH, R4Permissions: perms}))
		}
		if failure := identifierWarningComparisonFailure(toH(loneCR), false); failure != "" {
			t.Errorf("a W-to-H difference the case's R4 permission names must pass: %s", failure)
		}
		if identifierWarningComparisonFailure(toH(), false) == "" {
			t.Error("the same W-to-H difference with no R4 permission must fail outside collect mode")
		}
		elsewhere := loneCR
		elsewhere.Path = "$.name"
		if identifierWarningComparisonFailure(toH(elsewhere), false) == "" {
			t.Error("an R4 permission of another path must not cover the difference")
		}
	})
}

// TestIdentifierRequestEffectBindingsRejectOtherSources holds each binding of a request's effects
// to its own side's source: a value of each side's own stand-in, stream, capture window, issuer key
// or signing secret binds, and the same value taken from the other side, from outside the request's
// window, or from no source still fails. A people row whose change on its side holds a passing
// sign-in refresh is compared without its refresh_token and confirmed_at: refreshes made on each
// side at times of its own, or on one side alone, compare equal, while another column changed
// beside a refresh is still compared and fails where it differs, and a refresh that did not pass
// its side's check is compared whole.
func TestIdentifierRequestEffectBindingsRejectOtherSources(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	delta := func(win identifierTimeWindow, head int64, endpoints map[string]string, calls map[string][]map[string]any, tables map[string][]r4TableRow) *identifierRequestEffectDelta {
		if tables == nil {
			tables = map[string][]r4TableRow{}
		}
		return &identifierRequestEffectDelta{Tables: tables, Probes: map[string]int64{}, Calls: calls, Window: win, StreamHead: head, Endpoints: endpoints}
	}
	equal := func(l, r *identifierRequestEffectDelta, cfg identifierComparisonConfig) bool {
		cfg.Mode = compareWToB
		answer := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
			return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: d.Window, RequestEffects: d}
		}
		return compareIdentifierAnswersUnrecorded(answer(l), answer(r), cfg).Equal
	}
	header := func(pairs ...string) map[string]any {
		out := map[string]any{}
		for i := 0; i+1 < len(pairs); i += 2 {
			out[pairs[i]] = []any{pairs[i+1]}
		}
		return out
	}
	call := func(method, host, path string, h map[string]any) map[string]any {
		return identifierProbeCall(method, path, http.StatusOK, &identifierCapturedRequest{Host: host, EscapedPath: path, RequestURI: path, Header: h})
	}
	message := func(seq int64, data string) map[string]any {
		return map[string]any{
			"stream": "S", "sequence": json.Number(strconv.FormatInt(seq, 10)), "subject": "notifications.dispatch.issue.K-1.issue.created",
			"headers": map[string]any{}, "data": identifierEffectPayload([]byte(data)),
		}
	}

	t.Run("call-hosts-bind-to-each-stack's-own-stand-in", func(t *testing.T) {
		l := delta(lWin, 0, map[string]string{"listener": "127.0.0.1:1001"}, map[string][]map[string]any{"listener": {call(http.MethodGet, "127.0.0.1:1001", "/v1/interests/", nil)}}, nil)
		r := func(host string) *identifierRequestEffectDelta {
			return delta(rWin, 0, map[string]string{"listener": "127.0.0.1:2002"}, map[string][]map[string]any{"listener": {call(http.MethodGet, host, "/v1/interests/", nil)}}, nil)
		}
		if !equal(l, r("127.0.0.1:2002"), identifierComparisonConfig{}) {
			t.Fatal("each call to its own stack's stand-in must bind")
		}
		if equal(l, r("127.0.0.1:3003"), identifierComparisonConfig{}) {
			t.Fatal("a call to a host that is not its own stack's stand-in must fail")
		}
	})

	t.Run("stream-positions-bind-in-each-source-order", func(t *testing.T) {
		draw := strings.Repeat("a", 32)
		const created, copied, sent = "notifications.dispatch.issue.K-1.message.created", "notifications.dispatch.issue.P.K-1.message.created", "notifications.agent.s"
		type publish struct {
			seq            int64
			subject, event string
		}
		window := func(win identifierTimeWindow, head int64, publishes ...publish) *identifierRequestEffectDelta {
			calls := make([]map[string]any, 0, len(publishes))
			for _, p := range publishes {
				data, err := json.Marshal(map[string]string{"event_id": p.event, "topic": p.subject})
				if err != nil {
					t.Fatal(err)
				}
				calls = append(calls, map[string]any{
					"stream": "S", "sequence": json.Number(strconv.FormatInt(p.seq, 10)), "subject": p.subject,
					"headers": map[string]any{}, "data": identifierEffectPayload(data),
				})
			}
			return delta(win, head, nil, map[string][]map[string]any{"nats": calls}, nil)
		}
		compareIn := func(mode identifierComparisonMode, l, r *identifierRequestEffectDelta) identifierComparisonResult {
			answer := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
				return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: d.Window, RequestEffects: d}
			}
			return compareIdentifierAnswersUnrecorded(answer(l), answer(r), identifierComparisonConfig{Mode: mode})
		}
		compare := func(l, r *identifierRequestEffectDelta) identifierComparisonResult {
			return compareIn(compareWToB, l, r)
		}
		fails := func(res identifierComparisonResult, named string) bool {
			return !res.Equal && slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, named) })
		}
		one := window(lWin, 10, publish{11, created, "dispatch-3"})
		if res := compare(one, window(rWin, 40, publish{41, created, "dispatch-3"})); !res.Equal {
			t.Fatalf("one place in its source's order on each side must bind: %v", res.Differences)
		}
		if res := compare(one, window(rWin, 40, publish{42, created, "dispatch-3"})); !fails(res, "sequence 42 is outside its window's range 41..41") {
			t.Fatalf("a sequence past its window's range must fail, named: %v", res.Differences)
		}
		b := window(lWin, 10, publish{11, sent, draw}, publish{12, created, "dispatch-3"}, publish{13, copied, "dispatch-3"})
		if res := compare(b, window(rWin, 40, publish{41, created, "dispatch-3"}, publish{42, copied, "dispatch-3"}, publish{43, sent, draw})); !res.Equal {
			t.Fatalf("the listener's publish anywhere among the outbox's must bind, each source in its own order: %v", res.Differences)
		}
		if res := compare(b, window(rWin, 40, publish{41, copied, "dispatch-3"}, publish{42, created, "dispatch-3"}, publish{43, sent, draw})); !fails(res, "stream position differs from its place in its source's order") {
			t.Fatalf("two publishes of one source out of their order must fail: %v", res.Differences)
		}
		if res := compare(b, window(rWin, 40, publish{41, created, "dispatch-3"}, publish{42, copied, "dispatch-3"}, publish{43, sent, "dispatch-server-started-c-1"})); !fails(res, "effect:nats-calls-right[2] has an event id of no source's form") {
			t.Fatalf("a publish of no source's form must fail, named: %v", res.Differences)
		}
		if res := compare(window(lWin, 0, publish{1, sent, "r4p-ci-wh-7401-200"}), window(rWin, 0, publish{1, sent, "r4p-ci-wh-7401-200"})); !fails(res, "effect:nats-calls-left[0] has an event id of no source's form") {
			t.Fatalf("a publish of no source's form must fail though both sides hold it at one position: %v", res.Differences)
		}
		const commit = "b8d5819464c5977c9f4d0c0fa59c2c2935afe957"
		started := "dispatch-server-started-" + commit + "-1"
		announced := func(d *identifierRequestEffectDelta) *identifierRequestEffectDelta {
			found := map[string]any{"seq": json.Number("1"), "commit": commit, "announced_at": d.Window.Start.Add(-time.Second).Format(time.RFC3339Nano), "published_at": nil}
			published := maps.Clone(found)
			published["published_at"] = d.Window.Start.Add(time.Second).Format(time.RFC3339Nano)
			d.Tables["server_build_announcements"] = []r4TableRow{{Key: "seq=1", Columns: map[string]any{"operation": "changed", "before": found, "after": published}}}
			return d
		}
		if res := compare(announced(window(lWin, 10, publish{11, identifierAnnouncementSubject, started}, publish{12, created, "dispatch-3"})), announced(window(rWin, 40, publish{41, created, "dispatch-3"}, publish{42, identifierAnnouncementSubject, started}))); !res.Equal {
			t.Fatalf("the announcement of a row each window published is the announcer's, in its own order: %v", res.Differences)
		}
		if res := compare(window(lWin, 10, publish{11, identifierAnnouncementSubject, started}, publish{12, created, "dispatch-3"}), window(rWin, 40, publish{41, created, "dispatch-3"}, publish{42, identifierAnnouncementSubject, started})); !fails(res, "effect:nats-calls-right[1] has an event id of no source's form") {
			t.Fatalf("a server.started publish whose window published no row must fail as no source's: %v", res.Differences)
		}
		if res := compare(b, window(rWin, 40, publish{41, created, "dispatch-3"}, publish{42, copied, "dispatch-3"}, publish{44, sent, draw})); !fails(res, "sequence 43 of its window's range 41..43 holds no notification") {
			t.Fatalf("a sequence of the window's range no publish holds must fail, named: %v", res.Differences)
		}
		if res := compare(b, window(rWin, 40, publish{41, created, "dispatch-3"}, publish{42, copied, "dispatch-3"}, publish{42, sent, draw})); !fails(res, "sequence 42 is also effect:nats-calls-right[1]'s") {
			t.Fatalf("a sequence two publishes hold must fail, named: %v", res.Differences)
		}

		const wake, projectWake, kept = "notifications.legion.wake", "notifications.legion.P.wake", "notifications.envoy.kept.role.r"
		note := func(seq int64, subject, event, key string) map[string]any {
			data, err := json.Marshal(map[string]string{"event_id": event, "dedupe_key": key, "topic": subject})
			if err != nil {
				t.Fatal(err)
			}
			return map[string]any{
				"stream": "S", "sequence": json.Number(strconv.FormatInt(seq, 10)), "subject": subject,
				"headers": map[string]any{}, "data": identifierEffectPayload(data),
			}
		}
		notes := func(win identifierTimeWindow, head int64, calls ...map[string]any) *identifierRequestEffectDelta {
			return delta(win, head, nil, map[string][]map[string]any{"nats": calls}, nil)
		}
		keyed := func(key string) string {
			sum := sha256.Sum256([]byte(key))
			return hex.EncodeToString(sum[:16])
		}
		const position = "stream position differs from its place in its source's order"
		const roleKey, keptKey = "legion.wake.0123456789abcdef0123456789abcdef", "publish.k:role:r:aside"
		keptEvent, wForm := strings.Repeat("c", 32), strings.Repeat("e", 32)
		// A role publish with no holder: the left side published the role's wake before the role's
		// kept copy, the right side after it, since the two run on separate goroutines.
		swapped := func(mode identifierComparisonMode, lEvent, lKey, rEvent, rKey string) identifierComparisonResult {
			return compareIn(mode,
				notes(lWin, 10, note(11, created, "dispatch-3", "dispatch-3"), note(12, wake, lEvent, lKey), note(13, kept, keptEvent, keptKey)),
				notes(rWin, 40, note(41, created, "dispatch-3", "dispatch-3"), note(42, kept, keptEvent, keptKey), note(43, wake, rEvent, rKey)))
		}
		if res := swapped(compareBToH, keyed(roleKey), roleKey, keyed(roleKey), roleKey); !res.Equal {
			t.Fatalf("a wake report of B's and H's form takes no order against another source: %v", res.Differences)
		}
		if res := swapped(compareBToH, strings.Repeat("d", 32), roleKey, strings.Repeat("d", 32), roleKey); !fails(res, position) {
			t.Fatalf("a wake-subject publish whose event id is not made of its dedupe key must stay the listener's: %v", res.Differences)
		}
		if res := swapped(compareBToH, wForm, "legion.wake."+wForm, wForm, "legion.wake."+wForm); !fails(res, position) {
			t.Fatalf("W's form of a wake on B and H must stay the listener's: %v", res.Differences)
		}
		if res := swapped(compareWToB, wForm, "legion.wake."+wForm, keyed(roleKey), roleKey); slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, position) }) {
			t.Fatalf("W's wake of W's form and B's of B's are each the wake reporter's: %v", res.Differences)
		}
		if res := swapped(compareWToB, wForm, "legion.wake."+strings.Repeat("f", 32), keyed(roleKey), roleKey); !fails(res, position) {
			t.Fatalf("a W wake whose dedupe key names another id must stay the listener's: %v", res.Differences)
		}
		const reportKey = "legion.wake.fedcba9876543210fedcba9876543210"
		report := keyed(reportKey)
		if res := compareIn(compareBToH,
			notes(lWin, 10, note(11, created, "dispatch-3", "dispatch-3"), note(12, wake, report, reportKey), note(13, projectWake, report, reportKey)),
			notes(rWin, 40, note(41, created, "dispatch-3", "dispatch-3"), note(42, projectWake, report, reportKey), note(43, wake, report, reportKey)),
		); !fails(res, position) {
			t.Fatalf("a wake report's project copy before its shared copy must fail: %v", res.Differences)
		}
	})

	t.Run("epoch-milliseconds-bind-inside-each-window", func(t *testing.T) {
		at := func(win identifierTimeWindow, at time.Time) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{"nats": {message(1, fmt.Sprintf(`{"event_id":"dispatch-1","issued_at":%d}`, at.UnixMilli()))}}, nil)
		}
		l := at(lWin, lWin.Start.Add(500*time.Millisecond))
		if !equal(l, at(rWin, rWin.Start.Add(500*time.Millisecond)), identifierComparisonConfig{}) {
			t.Fatal("a time each side sent inside its own window must bind")
		}
		if equal(l, at(rWin, lWin.Start.Add(700*time.Millisecond)), identifierComparisonConfig{}) {
			t.Fatal("a time inside the other side's window must fail")
		}
	})

	t.Run("signed-credentials-verify-under-their-issuer's-key", func(t *testing.T) {
		const issuer = "http://127.0.0.1:9000"
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		other, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		sign := func(key *rsa.PrivateKey, claims map[string]any) string {
			body, err := json.Marshal(claims)
			if err != nil {
				t.Fatal(err)
			}
			signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"k1","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(body)
			sum := sha256.Sum256([]byte(signing))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
			if err != nil {
				t.Fatal(err)
			}
			return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
		}
		claims := func(sub string, iat time.Time, life time.Duration) map[string]any {
			return map[string]any{"iss": issuer, "sub": sub, "iat": iat.Unix(), "exp": iat.Add(life).Unix()}
		}
		token := func(win identifierTimeWindow, tok string) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{"listener": {call(http.MethodGet, "h", "/v1/registry/s", header("Authorization", "Bearer "+tok))}}, nil)
		}
		jwk, err := json.Marshal(map[string]string{
			"kty": "RSA", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		})
		if err != nil {
			t.Fatal(err)
		}
		kid, public, err := identifierRSAJWK(jwk)
		if err != nil || kid != "k1" || public == nil || !public.Equal(&key.PublicKey) {
			t.Fatalf("an RSA JSON Web Key reads as its key: kid=%q err=%v", kid, err)
		}
		if _, public, err := identifierRSAJWK([]byte(`{"kty":"EC","kid":"e1","crv":"P-256"}`)); err != nil || public != nil {
			t.Fatalf("a key of another type reads as no key: %v", err)
		}
		if _, _, err := identifierRSAJWK([]byte(`{"kty":"RSA","kid":"k2","n":"AQAB","e":""}`)); err == nil {
			t.Fatal("an RSA key with no exponent must be refused")
		}
		cfg := identifierComparisonConfig{Effects: identifierEffectConfig{TokenKeys: map[string]*rsa.PublicKey{identifierTokenKeyName(issuer, kid): public}}}
		l := token(lWin, sign(key, claims("dispatch", lWin.Start, time.Hour)))
		if !equal(l, token(rWin, sign(key, claims("dispatch", rWin.Start, time.Hour))), cfg) {
			t.Fatal("tokens of one credential each issued in its own window must bind")
		}
		for name, tok := range map[string]string{
			"signed-by-a-key-the-issuer-does-not-serve": sign(other, claims("dispatch", rWin.Start, time.Hour)),
			"another-subject":             sign(key, claims("other", rWin.Start, time.Hour)),
			"issued-after-its-own-window": sign(key, claims("dispatch", rWin.End.Add(time.Minute), time.Hour)),
			"another-lifetime":            sign(key, claims("dispatch", rWin.Start, 2*time.Hour)),
		} {
			if equal(l, token(rWin, tok), cfg) {
				t.Errorf("%s: the token must fail", name)
			}
		}
	})

	t.Run("blob-signatures-verify-under-each-stack's-secret", func(t *testing.T) {
		// AWS's published S3 example (Signature Version 4, "GET Object"): its secret, request and
		// signature check the signer below before the signer signs anything else. The access key
		// id is not signed, so a synthetic one stands in for AWS's example id.
		const (
			awsSecret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
			emptySHA  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
			awsSig    = "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
			scope     = "IDREFTESTKEYID/20130524/us-east-1/s3/aws4_request"
			signed    = "host;range;x-amz-content-sha256;x-amz-date"
		)
		blob := func(date, signature string) map[string]any {
			return call(http.MethodGet, "examplebucket.s3.amazonaws.com", "/test.txt", header(
				"Authorization", "AWS4-HMAC-SHA256 Credential="+scope+", SignedHeaders="+signed+", Signature="+signature,
				"Range", "bytes=0-9", "X-Amz-Content-Sha256", emptySHA, "X-Amz-Date", date,
			))
		}
		sigV4 := func(date, secret string) string {
			canonical := strings.Join([]string{
				http.MethodGet, "/test.txt", "",
				"host:examplebucket.s3.amazonaws.com\nrange:bytes=0-9\nx-amz-content-sha256:" + emptySHA + "\nx-amz-date:" + date + "\n",
				signed, emptySHA,
			}, "\n")
			sum := sha256.Sum256([]byte(canonical))
			mac := func(key []byte, data string) []byte {
				h := hmac.New(sha256.New, key)
				_, _ = h.Write([]byte(data))
				return h.Sum(nil)
			}
			key := []byte("AWS4" + secret)
			for _, part := range strings.Split(scope, "/")[1:] {
				key = mac(key, part)
			}
			return hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+date+"\n"+strings.Join(strings.Split(scope, "/")[1:], "/")+"\n"+hex.EncodeToString(sum[:])))
		}
		if got := sigV4("20130524T000000Z", awsSecret); got != awsSig {
			t.Fatalf("the test signer gives %s for AWS's example, want %s", got, awsSig)
		}
		if err := identifierSigV4Valid(blob("20130524T000000Z", awsSig), awsSecret); err != nil {
			t.Fatalf("AWS's example must verify: %v", err)
		}
		if identifierSigV4Valid(blob("20130524T000000Z", awsSig), "another-secret") == nil {
			t.Fatal("a signature under another secret must not verify")
		}
		day := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
		lDay := identifierTimeWindow{Start: day, End: day.Add(500 * time.Millisecond)}
		rDay := identifierTimeWindow{Start: day.Add(time.Second), End: day.Add(1500 * time.Millisecond)}
		cfg := identifierComparisonConfig{Effects: identifierEffectConfig{S3Secret: awsSecret}}
		l := delta(lDay, 0, nil, map[string][]map[string]any{"blob": {blob("20130524T000000Z", awsSig)}}, nil)
		r := func(signature string) *identifierRequestEffectDelta {
			return delta(rDay, 0, nil, map[string][]map[string]any{"blob": {blob("20130524T000001Z", signature)}}, nil)
		}
		if !equal(l, r(sigV4("20130524T000001Z", awsSecret)), cfg) {
			t.Fatal("each side's own valid signature, made inside its own window, must bind")
		}
		if equal(l, r(sigV4("20130524T000001Z", "another-secret")), cfg) {
			t.Fatal("a signature under another secret must fail")
		}
		late := identifierTimeWindow{Start: day.Add(2 * time.Second), End: day.Add(2500 * time.Millisecond)}
		signedAt := func(date string) *identifierRequestEffectDelta {
			return delta(late, 0, nil, map[string][]map[string]any{"blob": {blob(date, sigV4(date, awsSecret))}}, nil)
		}
		if !equal(l, signedAt("20130524T000002Z"), cfg) {
			t.Fatal("a call signed in its own window's start second must bind")
		}
		if equal(l, signedAt("20130524T000001Z"), cfg) {
			t.Fatal("a call signed one second before its own window's start second must fail: the window absorbs no clock skew")
		}
	})

	t.Run("concurrent-lookups-compare-as-a-set-only-where-declared", func(t *testing.T) {
		lookups := func(win identifierTimeWindow, ids ...string) *identifierRequestEffectDelta {
			calls := make([]map[string]any, 0, len(ids))
			for _, id := range ids {
				calls = append(calls, call(http.MethodGet, "h", "/v1/registry/"+id, nil))
			}
			return delta(win, 0, nil, map[string][]map[string]any{"listener": calls}, nil)
		}
		broadcast := identifierComparisonConfig{Effects: identifierEffectConfig{ConcurrentCalls: identifierBroadcastLookups(http.MethodPost, "/api/v2/broadcasts")}}
		message := identifierComparisonConfig{Effects: identifierEffectConfig{ConcurrentCalls: identifierBroadcastLookups(http.MethodPost, "/api/v2/messages")}}
		l := lookups(lWin, "a", "b")
		if !equal(l, lookups(rWin, "b", "a"), broadcast) {
			t.Fatal("a broadcast's lookups in another order must compare equal")
		}
		if equal(l, lookups(rWin, "b", "a"), message) {
			t.Fatal("lookups of a route that makes them in order must keep their order")
		}
		if equal(l, lookups(rWin, "b", "c"), broadcast) {
			t.Fatal("a broadcast that looks up another session must fail")
		}
	})

	t.Run("a-comment's-two-goroutines'-reads-compare-each-in-its-order-whatever-their-interleaving", func(t *testing.T) {
		interests := func(subject string) map[string]any {
			query := "subject=" + url.QueryEscape(subject)
			return identifierProbeCall(http.MethodGet, "/v1/interests/", http.StatusOK, &identifierCapturedRequest{
				Host: "h", EscapedPath: "/v1/interests/", RawQuery: query, RequestURI: "/v1/interests/?" + query,
				Query: map[string]any{"subject": []any{subject}}, Header: map[string]any{},
			})
		}
		role, publish := call(http.MethodGet, "h", "/v1/roles/r", nil), call(http.MethodPost, "h", "/v1/messages/publish", nil)
		a, b, c := interests("notifications.dispatch.issue.K-1.comment.created"), interests("notifications.dispatch.project.P.comment.created"), interests("notifications.dispatch.issue.K-2.comment.created")
		reads := func(win identifierTimeWindow, calls ...map[string]any) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{"listener": calls}, nil)
		}
		comment := identifierComparisonConfig{Effects: identifierEffectConfig{ConcurrentCalls: identifierRouteConcurrentCalls(http.MethodPost, "/api/v1/issues/K-1/comments")}}
		message := identifierComparisonConfig{Effects: identifierEffectConfig{ConcurrentCalls: identifierRouteConcurrentCalls(http.MethodPost, "/api/v1/issues/K-1/messages")}}
		l := reads(lWin, role, a, role, b, publish)
		if !equal(l, reads(rWin, role, role, a, publish, b), comment) {
			t.Fatal("a comment's interests reads and its mention send's reads in another interleaving must compare equal")
		}
		if equal(l, reads(rWin, role, role, a, publish, b), message) {
			t.Fatal("a message's reads, which its write makes in one order, must keep it")
		}
		for name, r := range map[string]*identifierRequestEffectDelta{
			"an-extra-interests-read":                    reads(rWin, role, a, role, b, c, publish),
			"an-extra-role-read":                         reads(rWin, role, a, role, role, b, publish),
			"interests-reads-out-of-the-handler's-order": reads(rWin, role, b, role, a, publish),
			"the-publish-before-its-role-read":           reads(rWin, role, a, publish, b, role),
		} {
			if equal(l, r, comment) {
				t.Errorf("%s: must fail", name)
			}
		}
		// A session's interests read is of neither goroutine's kinds: it fails though both sides
		// made it at the same place.
		stray := call(http.MethodGet, "h", "/v1/interests/s-1", nil)
		if equal(reads(lWin, role, a, stray, role, b, publish), reads(rWin, role, a, stray, role, b, publish), comment) {
			t.Error("a call no goroutine's kind assigns must fail, though both sides made it")
		}
		if !equal(reads(lWin, role, a, stray, role, b, publish), reads(rWin, role, a, stray, role, b, publish), message) {
			t.Error("a message's calls, compared in their one order, take no goroutine kinds")
		}
	})

	t.Run("an-ask-rewrite's-answer-reads-and-its-run's-registry-read-compare-each-in-its-order-only-between-like-calls", func(t *testing.T) {
		interests := func(subject string) map[string]any {
			query := "subject=" + url.QueryEscape(subject)
			return identifierProbeCall(http.MethodGet, "/v1/interests/", http.StatusOK, &identifierCapturedRequest{
				Host: "h", EscapedPath: "/v1/interests/", RawQuery: query, RequestURI: "/v1/interests/?" + query,
				Query: map[string]any{"subject": []any{subject}}, Header: map[string]any{},
			})
		}
		registry, send := call(http.MethodGet, "h", "/v1/registry/0195d1a0-3242-7000-8000-00000000e2e1", nil), call(http.MethodPost, "h", "/v1/messages/send", nil)
		a, b := interests("notifications.dispatch.issue.A1-1.ask.rewriting"), interests("notifications.dispatch.issue.A1.A1-1.ask.rewriting")
		reads := func(win identifierTimeWindow, calls ...map[string]any) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{"listener": calls}, nil)
		}
		routed := func(path string) identifierComparisonConfig {
			return identifierComparisonConfig{Effects: identifierEffectConfig{ConcurrentCalls: identifierRouteConcurrentCalls(http.MethodPost, path)}}
		}
		compare := func(l, r *identifierRequestEffectDelta, cfg identifierComparisonConfig) identifierComparisonResult {
			cfg.Mode = compareWToB
			answer := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
				return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: d.Window, RequestEffects: d}
			}
			return compareIdentifierAnswersUnrecorded(answer(l), answer(r), cfg)
		}
		differsFirst := func(res identifierComparisonResult) bool {
			return !res.Equal && slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "effect:listener-calls[0].") })
		}
		const ask = "/api/v1/asks/304b2552-f65c-48d5-90d3-b1219981985d"
		rewrite := routed(ask + "/rewrites")
		l := reads(lWin, a, registry, b)
		for _, path := range []string{ask + "/rewrites", "/api/v2/asks/304b2552-f65c-48d5-90d3-b1219981985d/rewrites?session=s"} {
			for _, r := range []*identifierRequestEffectDelta{reads(rWin, registry, a, b), reads(rWin, a, b, registry)} {
				if !equal(l, r, routed(path)) {
					t.Fatalf("%s: the answer's interests reads and the run's registry read in another interleaving must compare equal", path)
				}
			}
		}
		if res := compare(l, reads(rWin, registry, a, b), routed(ask+"/answer")); !differsFirst(res) {
			t.Fatalf("a route with no such rule must keep its calls' one order and differ at listener-calls[0], so this controls nothing: %v", res.Differences)
		}
		for name, r := range map[string]*identifierRequestEffectDelta{
			"an-extra-interests-read":                   reads(rWin, a, registry, b, b),
			"an-extra-registry-read":                    reads(rWin, a, registry, registry, b),
			"interests-reads-out-of-the-answer's-order": reads(rWin, b, registry, a),
			"a-call-of-neither-goroutine's-kinds":       reads(rWin, a, registry, b, send),
		} {
			if equal(l, r, rewrite) {
				t.Errorf("%s: must fail", name)
			}
		}
		if equal(reads(lWin, a, registry, b, send), reads(rWin, registry, a, b, send), rewrite) {
			t.Error("a call of neither goroutine's kinds must fail, though both sides made it")
		}
		// W's log holds no interests read: against another build's, the calls it lacks must fail
		// where they fall, with no concurrent set ordering the rest around them.
		for name, w := range map[string]*identifierRequestEffectDelta{
			"w's-registry-read-alone":         reads(lWin, registry),
			"a-log-lacking-an-interests-read": reads(lWin, registry, a),
		} {
			res := compare(w, reads(rWin, a, registry, b), rewrite)
			if !differsFirst(res) || slices.ContainsFunc(res.Bindings, func(binding identifierBindingRecord) bool { return binding.Kind == "concurrent-set" }) {
				t.Errorf("%s: a log of other calls must keep its one order and differ at listener-calls[0]: %v", name, res.Differences)
			}
		}
	})

	t.Run("a-launched-process's-start-reading-the-pass-and-the-mints-compare-each-in-its-order-whatever-their-interleaving", func(t *testing.T) {
		jwt := "Bearer " + base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + ".e30.c2ln"
		gh := func(method, path, query, auth string) map[string]any {
			uri := path
			if query != "" {
				uri += "?" + query
			}
			return identifierProbeCall(method, path, http.StatusOK, &identifierCapturedRequest{Host: "h", EscapedPath: path, RawQuery: query, RequestURI: uri, Header: header("Authorization", auth)})
		}
		list, app := gh(http.MethodGet, "/app/installations", "per_page=100&page=1", jwt), gh(http.MethodGet, "/app", "", jwt)
		install := gh(http.MethodGet, "/repos/acme/deploy/installation", "", jwt)
		mint := func(token string) map[string]any {
			call := gh(http.MethodPost, "/app/installations/1/access_tokens", "", jwt)
			call["answered_token"] = token
			return call
		}
		repos := func(token string) map[string]any {
			return gh(http.MethodGet, "/installation/repositories", "per_page=1", "Bearer "+token)
		}
		workflows := func(token string) map[string]any {
			return gh(http.MethodGet, "/repos/acme/deploy/actions/workflows", "per_page=1", "Bearer "+token)
		}
		rate := func(token string) map[string]any { return gh(http.MethodGet, "/rate_limit", "", "Bearer "+token) }
		pull := func(token string) map[string]any {
			return gh(http.MethodGet, "/repos/acme/deploy/pulls/1", "", "Bearer "+token)
		}
		reads := func(win identifierTimeWindow, launched int, calls ...map[string]any) *identifierRequestEffectDelta {
			d := delta(win, 0, nil, map[string][]map[string]any{"github": calls}, nil)
			d.Launched, d.Probes["github_requests"] = launched, int64(len(calls))
			return d
		}
		cfg := identifierComparisonConfig{Effects: identifierEffectConfig{ConcurrentCalls: []identifierConcurrentCalls{identifierStartReadingApart}}}
		const tok = "ghs_hour"
		l := reads(lWin, 1, install, list, app, mint(tok), repos(tok), pull(tok), workflows(tok), rate(tok))
		if !equal(l, reads(rWin, 1, list, install, mint(tok), app, pull(tok), repos(tok), workflows(tok), rate(tok)), cfg) {
			t.Fatal("a launched process's start reading, the pass and the mint in another interleaving must compare equal")
		}
		// Each token read mints where tokens expire at once, so the two goroutines' mints come in the
		// order they interleave, and each side's tokens are its own stand-in's.
		native := reads(lWin, 1, list, app, mint("ghs_r4_1"), mint("ghs_r4_2"), repos("ghs_r4_1"), install, pull("ghs_r4_2"), workflows("ghs_r4_1"), rate("ghs_r4_1"))
		if !equal(native, reads(rWin, 1, list, mint("ghs_r4_7"), app, mint("ghs_r4_8"), install, pull("ghs_r4_7"), repos("ghs_r4_8"), workflows("ghs_r4_8"), rate("ghs_r4_8")), cfg) {
			t.Fatal("each side's tokens, paired by the calls that carry them, must compare equal whatever order the mints came in")
		}
		// A pass lists the installations and reads the App as the reading does, and lists the
		// installation's repositories: the shared calls compare as a group whatever their place.
		passRepos := gh(http.MethodGet, "/installation/repositories", "per_page=100&page=1", "Bearer "+tok)
		shared := reads(lWin, 1, list, list, app, mint(tok), passRepos, repos(tok), app, pull(tok), workflows(tok), rate(tok))
		if !equal(shared, reads(rWin, 1, list, app, list, mint(tok), repos(tok), passRepos, pull(tok), app, workflows(tok), rate(tok)), cfg) {
			t.Fatal("the pass's own installation list, App read and repository list must compare equal in another interleaving")
		}
		if equal(shared, reads(rWin, 1, list, app, mint(tok), repos(tok), passRepos, pull(tok), app, workflows(tok), rate(tok)), cfg) {
			t.Error("a shared group one list short must fail")
		}
		// Token minting collapses no concurrent callers, so the reading and the pass may each mint. A
		// mint the other side has no partner for verifies under its side's App key, live across its
		// side's window, and is its side's first mint again.
		appKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		issuerKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		const appIssuer, otherIssuer = "Iv1.app", "http://127.0.0.1:9000"
		signed := func(key *rsa.PrivateKey, issuer string, iat time.Time) string {
			body, err := json.Marshal(map[string]any{"iss": issuer, "iat": iat.Unix(), "exp": iat.Add(10 * time.Minute).Unix()})
			if err != nil {
				t.Fatal(err)
			}
			signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(body)
			sum := sha256.Sum256([]byte(signing))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
			if err != nil {
				t.Fatal(err)
			}
			return "Bearer " + signing + "." + base64.RawURLEncoding.EncodeToString(signature)
		}
		keyed := cfg
		keyed.Effects.TokenKeys = map[string]*rsa.PublicKey{
			identifierTokenKeyName(appIssuer, ""): &appKey.PublicKey, identifierTokenKeyName(otherIssuer, ""): &issuerKey.PublicKey,
		}
		mintAs := func(path, auth string) map[string]any {
			call := gh(http.MethodPost, path, "", auth)
			call["answered_token"] = tok
			return call
		}
		const installationMint = "/app/installations/1/access_tokens"
		lMint, rMint := mintAs(installationMint, signed(appKey, appIssuer, lWin.Start)), mintAs(installationMint, signed(appKey, appIssuer, rWin.Start))
		raced := func(extra ...map[string]any) *identifierRequestEffectDelta {
			return reads(rWin, 1, slices.Concat([]map[string]any{install, list, app, rMint}, extra, []map[string]any{repos(tok), pull(tok), workflows(tok), rate(tok)})...)
		}
		lSigned := reads(lWin, 1, install, list, app, lMint, repos(tok), pull(tok), workflows(tok), rate(tok))
		rExtra := signed(appKey, appIssuer, rWin.Start.Add(time.Second))
		if !equal(lSigned, raced(mintAs(installationMint, rExtra)), keyed) {
			t.Fatal("a second mint the other goroutine raced to must compare equal")
		}
		unsigned := rExtra[:strings.LastIndex(rExtra, ".")] + ".c2ln"
		for name, extra := range map[string][]map[string]any{
			"more-mints-than-goroutines-that-carried-a-token":      {mintAs(installationMint, rExtra), mintAs(installationMint, rExtra)},
			"a-second-mint-of-another-installation":                {mintAs("/app/installations/2/access_tokens", rExtra)},
			"an-extra-mint-signed-by-a-key-the-App-does-not-serve": {mintAs(installationMint, signed(issuerKey, appIssuer, rWin.Start))},
			"an-extra-mint-signed-by-another-issuer's-key":         {mintAs(installationMint, signed(issuerKey, otherIssuer, rWin.Start))},
			"an-extra-mint-signed-by-no-key":                       {mintAs(installationMint, unsigned)},
			"an-extra-mint-issued-after-its-side's-window":         {mintAs(installationMint, signed(appKey, appIssuer, rWin.End.Add(time.Minute)))},
		} {
			if equal(lSigned, raced(extra...), keyed) {
				t.Errorf("%s: must fail", name)
			}
		}
		if equal(reads(lWin, 1, install, list, app, mint(tok)), reads(rWin, 1, list, install, app, mint(tok)), cfg) {
			t.Error("a mint in a window whose goroutines carried no installation token must fail")
		}
		for name, r := range map[string]*identifierRequestEffectDelta{
			"the-reading's-calls-out-of-the-start-path's-order": reads(rWin, 1, list, install, mint(tok), repos(tok), app, pull(tok), workflows(tok), rate(tok)),
			"a-pass-call-out-of-order":                          reads(rWin, 1, list, mint(tok), pull(tok), install, app, repos(tok), workflows(tok), rate(tok)),
			"an-extra-reading-call":                             reads(rWin, 1, install, list, app, mint(tok), repos(tok), pull(tok), workflows(tok), rate(tok), rate(tok)),
			"an-extra-pass-call":                                reads(rWin, 1, install, list, app, mint(tok), repos(tok), pull(tok), pull(tok), workflows(tok), rate(tok)),
			"a-call-carrying-the-token-before-its-mint":         reads(rWin, 1, install, list, app, pull(tok), mint(tok), repos(tok), workflows(tok), rate(tok)),
			"a-call-carrying-a-token-no-mint-answered":          reads(rWin, 1, install, list, app, mint(tok), repos(tok), pull("ghs_unminted"), workflows(tok), rate(tok)),
			"no-launch-on-the-right":                            reads(rWin, 0, install, list, app, mint(tok), repos(tok), pull(tok), workflows(tok), rate(tok)),
		} {
			if equal(l, r, cfg) {
				t.Errorf("%s: must fail", name)
			}
		}
		for name, r := range map[string]*identifierRequestEffectDelta{
			"a-call-carrying-the-other-side's-token": reads(rWin, 1, list, mint("ghs_r4_7"), app, mint("ghs_r4_8"), install, pull("ghs_r4_7"), repos("ghs_r4_1"), workflows("ghs_r4_8"), rate("ghs_r4_8")),
			"one-token-paired-with-two":              reads(rWin, 1, list, mint("ghs_r4_7"), app, mint("ghs_r4_8"), install, pull("ghs_r4_7"), repos("ghs_r4_8"), workflows("ghs_r4_7"), rate("ghs_r4_8")),
		} {
			if equal(native, r, cfg) {
				t.Errorf("%s: must fail", name)
			}
		}
		if equal(l, reads(rWin, 1, install, list, app, repos(tok), pull(tok), workflows(tok), rate(tok)), cfg) {
			t.Error("zero-mints: a side whose goroutines carried tokens it minted none of must fail")
		}
		if !equal(reads(lWin, 1, install, list, app), reads(rWin, 1, list, install, app), cfg) {
			t.Error("a window whose goroutines carried no installation token mints none, and must compare equal")
		}
		// A mint the stand-in refused answers no token: it leaves the mints' bound and compares by
		// count and content in its order after the answered mints, wherever it fell among the calls.
		refused := func() map[string]any {
			call := gh(http.MethodPost, "/app/installations/1/access_tokens", "", jwt)
			call["status"] = http.StatusInternalServerError
			return call
		}
		allRefused := reads(lWin, 1, install, list, refused(), app, refused())
		if !equal(allRefused, reads(rWin, 1, list, refused(), install, refused(), app), cfg) {
			t.Error("a window whose every mint was refused carried no token, and its refused mints must compare equal by count and content")
		}
		if !equal(reads(lWin, 1, install, list, app, refused(), mint(tok), repos(tok), pull(tok), workflows(tok), rate(tok)),
			reads(rWin, 1, list, install, mint(tok), app, pull(tok), refused(), repos(tok), workflows(tok), rate(tok)), cfg) {
			t.Error("a refused mint beside an answered one must leave the answered one to its goroutines' bound and compare in its own order")
		}
		for name, r := range map[string]*identifierRequestEffectDelta{
			"one-extra-refused-mint":         reads(rWin, 1, list, refused(), install, refused(), app, refused()),
			"one-refused-mint-short":         reads(rWin, 1, list, refused(), install, app),
			"a-refused-mint-of-another-path": reads(rWin, 1, list, refused(), install, gh(http.MethodPost, "/app/installations/2/access_tokens", "", jwt), app),
		} {
			if equal(allRefused, r, cfg) {
				t.Errorf("%s: must fail", name)
			}
		}
		for launched, name := range map[int]string{0: "a-window-that-launched-no-process", 2: "a-window-that-launched-two-processes"} {
			if equal(reads(lWin, launched, install, list, app, mint(tok), repos(tok), pull(tok)), reads(rWin, launched, list, install, mint(tok), app, pull(tok), repos(tok)), cfg) {
				t.Errorf("%s: its calls keep their one order, so another interleaving must fail", name)
			}
			if !equal(reads(lWin, launched, install, list, app, mint(tok), repos(tok), pull(tok)), reads(rWin, launched, install, list, app, mint(tok), repos(tok), pull(tok)), cfg) {
				t.Errorf("%s: calls in one order must compare equal", name)
			}
		}
		for name, stray := range map[string]map[string]any{
			"a-reading-path-with-another-method": gh(http.MethodPost, "/app/installations", "per_page=100&page=1", jwt),
			"a-reading-path-with-another-query":  gh(http.MethodGet, "/app/installations", "per_page=100&page=2", jwt),
		} {
			calls := func(win identifierTimeWindow) *identifierRequestEffectDelta {
				return reads(win, 1, list, install, stray, app, mint(tok), repos(tok))
			}
			if equal(calls(lWin), calls(rWin), cfg) {
				t.Errorf("%s: must fail, though both sides made it", name)
			}
		}
	})

	t.Run("effect-rows-pair-and-bind-their-own-identities", func(t *testing.T) {
		row := func(id int, kind string, at time.Time) map[string][]r4TableRow {
			return map[string][]r4TableRow{"events": {{Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{
				"operation": "added",
				"after":     map[string]any{"id": json.Number(strconv.Itoa(id)), "type": kind, "created_at": at.Format(time.RFC3339Nano)},
			}}}}
		}
		l := delta(lWin, 0, nil, map[string][]map[string]any{}, row(5, "issue.created", lWin.Start.Add(time.Second)))
		r := func(kind string, at time.Time) *identifierRequestEffectDelta {
			return delta(rWin, 0, nil, map[string][]map[string]any{}, row(9, kind, at))
		}
		if !equal(l, r("issue.created", rWin.Start.Add(time.Second)), identifierComparisonConfig{}) {
			t.Fatal("rows each request wrote, alike but for their generated values, must pair and bind")
		}
		if equal(l, r("issue.updated", rWin.Start.Add(time.Second)), identifierComparisonConfig{}) {
			t.Fatal("a row of other contents must not pair")
		}
		if equal(l, r("issue.created", rWin.Start.Add(-time.Hour)), identifierComparisonConfig{}) {
			t.Fatal("a time written before the request's window must fail")
		}
	})

	t.Run("a-define-use's-word-row-binds-its-id-key-and-time-to-its-own-side-and-its-day-to-its-own-time", func(t *testing.T) {
		const lDefinition, rDefinition = "0195d1a0-3242-7000-8000-0000000000c1", "0195d1a0-3242-7000-8000-0000000000c2"
		// Each window spans a UTC midnight, so a day one off its row's time is still a UTC day of the
		// window, and the two sides' captures fall on other days.
		lMid := identifierTimeWindow{Start: time.Date(2026, 12, 14, 23, 59, 59, 0, time.UTC), End: time.Date(2026, 12, 15, 0, 0, 1, 0, time.UTC)}
		rMid := identifierTimeWindow{Start: time.Date(2026, 12, 15, 23, 59, 59, 0, time.UTC), End: time.Date(2026, 12, 16, 0, 0, 1, 0, time.UTC)}
		lBefore, lAfter := lMid.Start.Add(500*time.Millisecond), lMid.End.Add(-500*time.Millisecond)
		rBefore, rAfter := rMid.Start.Add(500*time.Millisecond), rMid.End.Add(-500*time.Millisecond)
		dayOf := func(at time.Time) string { return at.UTC().Format(time.DateOnly) }
		row := func(id int, definition string, at time.Time, day string) map[string][]r4TableRow {
			return map[string][]r4TableRow{"word_questions": {{Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{
				"operation": "added",
				"after": map[string]any{
					"id": json.Number(strconv.Itoa(id)), "source": "define", "text_key": "define:" + definition,
					"written_at": at.Format(time.RFC3339Nano), "day": day, "words": []any{"transaction"},
				},
			}}}}
		}
		bound := func(lAt time.Time, lDay string, rWindow identifierTimeWindow, rAt time.Time, rDay string) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lDefinition, rDefinition, "definitions.id"); err != nil {
				t.Fatal(err)
			}
			return equal(
				delta(lMid, 0, nil, map[string][]map[string]any{}, row(5, lDefinition, lAt, lDay)),
				delta(rWindow, 0, nil, map[string][]map[string]any{}, row(9, rDefinition, rAt, rDay)),
				identifierComparisonConfig{IDBinder: binder},
			)
		}
		for name, tc := range map[string]struct{ lAt, rAt time.Time }{
			"both-before-midnight":           {lBefore, rBefore},
			"left-before-right-after":        {lBefore, rAfter},
			"left-after-right-before":        {lAfter, rBefore},
			"both-after-their-own-midnights": {lAfter, rAfter},
		} {
			if !bound(tc.lAt, dayOf(tc.lAt), rMid, tc.rAt, dayOf(tc.rAt)) {
				t.Errorf("%s: word rows whose days are their own times' UTC dates must pair and bind", name)
			}
		}
		if bound(lBefore, dayOf(lAfter), rMid, rBefore, dayOf(rBefore)) {
			t.Fatal("a left day one off its own row's time must fail, though it is a UTC day of its window")
		}
		if bound(lBefore, dayOf(lBefore), rMid, rBefore, dayOf(rAfter)) {
			t.Fatal("a right day one off its own row's time must fail, though it is a UTC day of its window")
		}
		if bound(lAfter, dayOf(lBefore), rMid, rAfter, dayOf(rBefore)) {
			t.Fatal("days one off their rows' times on both sides, across UTC midnight, must fail")
		}
		// Equal days on both sides pair, and the day is still held to its own row's time.
		if bound(lBefore, "2026-12-13", lMid, lBefore.Add(100*time.Millisecond), "2026-12-13") {
			t.Fatal("two equal days that are not their rows' UTC dates must fail")
		}
		if bound(lBefore, dayOf(lBefore), rMid, rMid.End.Add(time.Hour), dayOf(rMid.End.Add(time.Hour))) {
			t.Fatal("a time outside its own window must fail")
		}
	})

	t.Run("nested-json-binds-only-pairs-the-binder-holds", func(t *testing.T) {
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000a1", "0195d1a0-3242-7000-8000-0000000000a2"
		text := func(id string) string {
			raw, _ := json.Marshal(map[string]string{"event_id": "dispatch-1", "payload": fmt.Sprintf(`{"ask_id":%q}`, id)})
			return string(raw)
		}
		check := func(pair [2]string) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(pair[0], pair[1], "asks.id"); err != nil {
				t.Fatal(err)
			}
			return equal(
				delta(lWin, 0, nil, map[string][]map[string]any{"nats": {message(1, text(lID))}}, nil),
				delta(rWin, 0, nil, map[string][]map[string]any{"nats": {message(1, text(rID))}}, nil),
				identifierComparisonConfig{IDBinder: binder},
			)
		}
		if !check([2]string{lID, rID}) {
			t.Fatal("an id a nested JSON text carries must bind through the pair the binder holds")
		}
		if check([2]string{lID, "0195d1a0-3242-7000-8000-0000000000a9"}) {
			t.Fatal("an id the binder pairs with another value must fail")
		}
	})

	t.Run("yjs-updates-bind-their-client-ids-one-to-one", func(t *testing.T) {
		varUint := func(b []byte, v uint64) []byte {
			for v >= 0x80 {
				b = append(b, byte(v)|0x80)
				v >>= 7
			}
			return append(b, byte(v))
		}
		str := func(b []byte, s string) []byte { return append(varUint(b, uint64(len(s))), s...) }
		type item struct {
			client uint64
			text   string
			origin *[2]uint64
		}
		// update writes a V1 update of one string item per client, either at the start of the root
		// "prosemirror" or after origin, its clients by descending id as Yjs writes them.
		update := func(items ...item) []byte {
			sorted := slices.Clone(items)
			slices.SortFunc(sorted, func(a, b item) int { return cmp.Compare(b.client, a.client) })
			b := varUint(nil, uint64(len(sorted)))
			for _, it := range sorted {
				b = varUint(varUint(varUint(b, 1), it.client), 0)
				if it.origin != nil {
					b = varUint(varUint(append(b, 0x84), it.origin[0]), it.origin[1])
				} else {
					b = str(append(b, 0x04, 1), "prosemirror")
				}
				b = str(b, it.text)
			}
			return varUint(b, 0)
		}
		bind := func(l, r []byte, pre ...[2]uint64) (*identifierIDBinder, error) {
			binder := newIdentifierIDBinder()
			for _, p := range pre {
				if err := binder.BindPair(identifierYjsClient(p[0]), identifierYjsClient(p[1]), "yjs client id"); err != nil {
					t.Fatal(err)
				}
			}
			return binder, identifierYjsUpdatesBind(l, r, binder, nil)
		}
		binder, err := bind(update(item{111, "hi", nil}), update(item{222, "hi", nil}))
		if err != nil {
			t.Fatalf("one edit by clients of other ids must bind: %v", err)
		}
		if source, ok := binder.match(identifierYjsClient(111), identifierYjsClient(222)); !ok || source != "yjs client id" {
			t.Fatal("the client ids must be paired in the binder")
		}
		if _, err := bind(update(item{111, "hi", nil}), update(item{222, "ho", nil})); err == nil {
			t.Fatal("another text must fail")
		}
		if _, err := bind(update(item{111, "hi", nil}), update(item{222, "hi", nil}), [2]uint64{111, 333}); err == nil {
			t.Fatal("a client the binder pairs with another id must fail")
		}
		l := update(item{900, "a", nil}, item{100, "b", &[2]uint64{900, 0}})
		binder, err = bind(l, update(item{50, "a", nil}, item{700, "b", &[2]uint64{50, 0}}))
		if err != nil {
			t.Fatalf("two clients listed in other orders must bind: %v", err)
		}
		for _, p := range [][2]uint64{{900, 50}, {100, 700}} {
			if _, ok := binder.match(identifierYjsClient(p[0]), identifierYjsClient(p[1])); !ok {
				t.Errorf("client %d must pair with %d", p[0], p[1])
			}
		}
		if _, err := bind(l, update(item{50, "a", nil}, item{700, "b", &[2]uint64{700, 0}})); err == nil {
			t.Fatal("an item placed after another client's item must fail")
		}
		if _, err := bind(l, l[:5]); err == nil {
			t.Fatal("an update that ends early must fail")
		}

		const lArtifact, rArtifact = "0195d1a0-3242-7000-8000-0000000000b1", "0195d1a0-3242-7000-8000-0000000000b2"
		row := func(win identifierTimeWindow, artifact string, update []byte) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"doc_updates": {{
				Key: "artifact_id=" + artifact + ",version=1",
				Columns: map[string]any{"operation": "added", "after": map[string]any{
					"artifact_id": artifact, "version": json.Number("1"), "update": `\x` + hex.EncodeToString(update),
				}},
			}}})
		}
		stored := func(r []byte) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lArtifact, rArtifact, "artifacts.id"); err != nil {
				t.Fatal(err)
			}
			return equal(row(lWin, lArtifact, update(item{111, "hi", nil})), row(rWin, rArtifact, r), identifierComparisonConfig{IDBinder: binder})
		}
		if !stored(update(item{222, "hi", nil})) {
			t.Fatal("stored updates of one edit must bind")
		}
		if stored(update(item{222, "ho", nil})) {
			t.Fatal("a stored update of another edit must fail")
		}

		lCreated, rCreated := lWin.Start.Add(-48*time.Hour), rWin.Start.Add(-47*time.Hour)
		timed := func(lAt, rAt time.Time, cfg identifierComparisonConfig) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lArtifact, rArtifact, "artifacts.id"); err != nil {
				t.Fatal(err)
			}
			cfg.IDBinder = binder
			return equal(
				row(lWin, lArtifact, update(item{111, lAt.Format(time.RFC3339Nano), nil})),
				row(rWin, rArtifact, update(item{222, rAt.Format(time.RFC3339Nano), nil})),
				cfg,
			)
		}
		declared := identifierComparisonConfig{TimestampPaths: map[string]identifierTimestampBinding{
			"$.created_at": {SourceColumn: "comments.created_at", LeftExpected: lCreated, RightExpected: rCreated, Preexisting: true},
		}}
		if !timed(lWin.Start.Add(time.Second), rWin.Start.Add(time.Second), identifierComparisonConfig{}) {
			t.Fatal("a time each side wrote into its update inside its own window must bind")
		}
		if !timed(lCreated, rCreated, declared) {
			t.Fatal("a comment's createdAt bound exactly to each side's own row must bind")
		}
		if timed(lCreated, rCreated.Add(time.Millisecond), declared) {
			t.Fatal("another comment's time must fail")
		}
		if timed(lCreated, rCreated, identifierComparisonConfig{}) {
			t.Fatal("a time before the window that no binding names must fail")
		}
		if timed(lWin.Start.Add(time.Second), lWin.Start.Add(1500*time.Millisecond), identifierComparisonConfig{}) {
			t.Fatal("a right time inside the other side's window must fail")
		}

		// blocks writes a V1 update of one client's paragraphs at the start of the root
		// "prosemirror", each after the one before it, and each followed by one attribute, key,
		// holding its id, as pmdoc writes an element and then its attributes.
		blocks := func(client uint64, key string, ids ...string) []byte {
			b := varUint(varUint(varUint(varUint(nil, 1), uint64(2*len(ids))), client), 0)
			for i, id := range ids {
				if i == 0 {
					b = str(append(b, 0x07, 1), "prosemirror")
				} else {
					b = varUint(varUint(append(b, 0x87), client), uint64(2*i-2))
				}
				b = str(append(b, 3), "paragraph")
				b = str(varUint(varUint(append(b, 0x28, 0), client), uint64(2*i)), key)
				b = str(append(varUint(b, 1), 119), id)
			}
			return varUint(b, 0)
		}
		const (
			block1 = "6f1c2e3a-1b2c-4d3e-8f4a-5b6c7d8e9f01"
			block2 = "7a2d3f4b-2c3d-4e4f-9a5b-6c7d8e9f0a12"
			block3 = "8b3e4a5c-3d4e-4f5a-ab6c-7d8e9f0a1b23"
			block4 = "9c4f5b6d-4e5f-4a6b-bc7d-8e9f0a1b2c34"
			block5 = "ad5a6c7e-5f6a-4b7c-8d8e-9f0a1b2c3d45"
		)
		binder, err = bind(blocks(111, "blockId", block1, block2), blocks(222, "blockId", block3, block4))
		if err != nil {
			t.Fatalf("block ids each side minted must bind one to one: %v", err)
		}
		for _, p := range [][2]string{{block1, block3}, {block2, block4}} {
			if source, ok := binder.match(p[0], p[1]); !ok || source != "pmdoc blockId" {
				t.Errorf("block id %s must pair with %s", p[0], p[1])
			}
		}
		if _, err := bind(blocks(111, "blockId", block1, block2), blocks(222, "blockId", block3, block3)); err == nil {
			t.Fatal("two block ids paired with one id of the other side must fail")
		}
		if _, err := bind(blocks(111, "blockId", block1), blocks(222, "blockId", "0195d1a0-3242-7000-8000-0000000000b9")); err == nil {
			t.Fatal("a block id that is not a version 4 UUID, as pmdoc mints them, must fail")
		}
		if _, err := bind(blocks(111, "anchor", block1), blocks(222, "anchor", block3)); err == nil {
			t.Fatal("UUIDs under an attribute other than blockId must fail")
		}
		held := newIdentifierIDBinder()
		if err := held.BindPair(block1, block5, "document_blocks.block_id"); err != nil {
			t.Fatal(err)
		}
		if err := identifierYjsUpdatesBind(blocks(111, "blockId", block1), blocks(222, "blockId", block3), held, nil); err == nil {
			t.Fatal("a block id the binder pairs with another id must fail")
		}
		blockRows := func(r []byte) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lArtifact, rArtifact, "artifacts.id"); err != nil {
				t.Fatal(err)
			}
			return equal(row(lWin, lArtifact, blocks(111, "blockId", block1)), row(rWin, rArtifact, r), identifierComparisonConfig{IDBinder: binder})
		}
		if !blockRows(blocks(222, "blockId", block3)) {
			t.Fatal("stored updates whose block ids each side minted must bind")
		}
		if blockRows(blocks(222, "blockId", "not a block id")) {
			t.Fatal("a stored update whose block id does not pair must fail")
		}
	})

	compare := func(l, r identifierObservedAnswer, cfg identifierComparisonConfig) identifierComparisonResult {
		cfg.Mode = compareWToB
		return compareIdentifierAnswersUnrecorded(l, r, cfg)
	}
	answerOf := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
		return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: d.Window, RequestEffects: d}
	}
	located := func(res identifierComparisonResult, prefix string) bool {
		return slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool { return strings.HasPrefix(f.Location, prefix) })
	}
	rowUnpaired := func(res identifierComparisonResult, table string) bool {
		return slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool {
			return f.Kind == "table-row" && strings.HasPrefix(f.Location, "table:"+table+"[")
		})
	}
	note := func(seq int64, subject, data string, headers map[string]any) map[string]any {
		if headers == nil {
			headers = map[string]any{}
		}
		return map[string]any{
			"stream": "S", "sequence": json.Number(strconv.FormatInt(seq, 10)), "subject": subject,
			"headers": headers, "data": identifierEffectPayload([]byte(data)),
		}
	}
	const requestKey = "idempotency_key=k,login=ada"
	keyedRow := func(after map[string]any) map[string][]r4TableRow {
		after["idempotency_key"], after["login"] = "k", "ada"
		return map[string][]r4TableRow{"request_keys": {{Key: requestKey, Columns: map[string]any{"operation": "added", "after": after}}}}
	}

	t.Run("window-events-bind-by-type-and-the-item-they-name", func(t *testing.T) {
		const lMsg, rMsg = "0195d1a0-3242-7000-8000-0000000000e1", "0195d1a0-3242-7000-8000-0000000000e2"
		const create = "window:create"
		event := func(id int, kind, member, item string, destinations ...any) r4TableRow {
			return r4TableRow{Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{"operation": "added", "after": map[string]any{
				"id": json.Number(strconv.Itoa(id)), "type": kind, "payload": map[string]any{member: item}, "published_destinations": destinations,
			}}}
		}
		window := func(win identifierTimeWindow, answer string, seq, source int, events ...r4TableRow) r4Observation {
			tuple := r4TableRow{Key: fmt.Sprintf("seq=%d", seq), Columns: map[string]any{"operation": "added", "after": map[string]any{
				"seq": json.Number(strconv.Itoa(seq)), "from_kind": "issue", "from_id": "K-1", "kind": "state",
				"to_kind": "value", "to_id": "open", "source_event": json.Number(strconv.Itoa(source)),
			}}}
			return r4Observation{Answers: map[string]identifierObservedAnswer{answer: answerOf(delta(win, 0, nil, map[string][]map[string]any{},
				map[string][]r4TableRow{"events": events, "graph_tuples": {tuple}}))}}
		}
		messages := func() *identifierIDBinder {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lMsg, rMsg, "messages.id"); err != nil {
				t.Fatal(err)
			}
			return binder
		}
		bindsEvents := func(binder *identifierIDBinder, pairs ...[2]int) bool {
			for _, p := range pairs {
				if source, ok := binder.match(strconv.Itoa(p[0]), strconv.Itoa(p[1])); !ok || source != "events.id" {
					return false
				}
			}
			return true
		}
		// B publishes an issue's events on a second subject, so its rows' signatures differ from W's.
		w := window(lWin, create, 1, 3, event(3, "message.created", "id", lMsg, "issue"), event(4, "message.delivery", "message_id", lMsg, "issue"))
		b := window(rWin, create, 6, 10, event(10, "message.created", "id", rMsg, "issue", "project"), event(11, "message.delivery", "message_id", rMsg, "issue", "project"))
		bound := messages()
		r4BindWindowEvents(bound, w, b)
		if !bindsEvents(bound, [2]int{3, 10}, [2]int{4, 11}) {
			t.Fatal("each window's events rows of one type naming one message must bind")
		}
		elsewhere := func(f identifierDifferenceFact) bool {
			return !strings.HasSuffix(f.Location, ".after.published_destinations")
		}
		if res := compare(w.Answers[create], b.Answers[create], identifierComparisonConfig{IDBinder: bound}); len(res.facts) == 0 || slices.ContainsFunc(res.facts, elsewhere) {
			t.Fatalf("events rows numbered apart must pair, and the tuple naming one must bind, leaving the rows' own difference alone: %v", res.Differences)
		}
		if res := compare(w.Answers[create], b.Answers[create], identifierComparisonConfig{IDBinder: messages()}); !rowUnpaired(res, "events") {
			t.Fatalf("the same rows with their ids unbound must not pair: %v", res.Differences)
		}
		for _, c := range []struct {
			name    string
			binder  *identifierIDBinder
			right   r4Observation
			unbound [2]int
		}{
			{"message-ids-unbound", newIdentifierIDBinder(), b, [2]int{3, 10}},
			{"another-type", messages(), window(rWin, create, 6, 10, event(10, "message.updated", "id", rMsg), event(11, "message.delivery", "message_id", rMsg)), [2]int{3, 10}},
			{"more-rows-of-one-type-and-item", messages(), window(rWin, create, 6, 10, event(10, "message.created", "id", rMsg), event(11, "message.delivery", "message_id", rMsg), event(12, "message.delivery", "message_id", rMsg)), [2]int{4, 11}},
			{"another-window", messages(), window(rWin, "window:retry", 6, 10, event(10, "message.created", "id", rMsg), event(11, "message.delivery", "message_id", rMsg)), [2]int{3, 10}},
		} {
			r4BindWindowEvents(c.binder, w, c.right)
			if bindsEvents(c.binder, c.unbound) {
				t.Errorf("%s: the events rows must not bind", c.name)
			}
		}
		ordered := messages()
		r4BindWindowEvents(ordered,
			window(lWin, create, 1, 4, event(5, "message.delivery", "message_id", lMsg), event(4, "message.delivery", "message_id", lMsg)),
			window(rWin, create, 6, 11, event(11, "message.delivery", "message_id", rMsg), event(12, "message.delivery", "message_id", rMsg)))
		if !bindsEvents(ordered, [2]int{4, 11}, [2]int{5, 12}) {
			t.Fatal("rows of one type and message must bind in their id order")
		}
	})

	t.Run("a-copied-time's-source-is-named-on-the-right-as-the-binder-pairs-its-row", func(t *testing.T) {
		const lMsg, rMsg = "0195d1a0-3242-7000-8000-0000000000e3", "0195d1a0-3242-7000-8000-0000000000e4"
		binder := newIdentifierIDBinder()
		if err := binder.BindPair(lMsg, rMsg, "messages.id"); err != nil {
			t.Fatal(err)
		}
		if got, want := r4BoundSource(binder, "messages.created_at[id="+lMsg+"]"), "messages.created_at[id="+rMsg+"]"; got != want {
			t.Fatalf("the left's source is named %q on the right, want %q", got, want)
		}
		for _, source := range []string{"messages.created_at[id=" + rMsg + "]", "issues.created_at[key=K-1]", "document_search.created_at[issue=K-1,slug=d]", "messages.created_at"} {
			if got := r4BoundSource(binder, source); got != source {
				t.Errorf("a source that names no left id of a pair, %q, must stand as it is, got %q", source, got)
			}
		}
	})

	t.Run("effect-calls-pair-by-subject-in-stream-order", func(t *testing.T) {
		const issue, project, wake = "notifications.dispatch.issue.K-1.issue.created", "notifications.dispatch.project.P.issue.created", "notifications.legion.wake"
		natsCalls := func(win identifierTimeWindow, head int64, calls ...map[string]any) identifierObservedAnswer {
			return answerOf(delta(win, head, nil, map[string][]map[string]any{"nats": calls}, nil))
		}
		issued, woken := `{"event_id":"dispatch-1","k":"v"}`, `{"event_id":"`+strings.Repeat("b", 32)+`","kind":"agent"}`
		w := natsCalls(lWin, 10, note(11, issue, issued, nil), note(12, wake, woken, nil))
		if res := compare(w, natsCalls(rWin, 40, note(41, issue, issued, nil), note(42, wake, woken, nil)), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("calls that pair by subject in stream order must compare equal: %v", res.Differences)
		}
		shifted := compare(w, natsCalls(rWin, 40,
			note(41, issue, issued, nil), note(42, project, issued, nil),
			note(43, wake, woken, map[string]any{"Nats-Expected-Stream": []any{"S"}})), identifierComparisonConfig{})
		switch {
		case shifted.Equal || !located(shifted, "effect:nats-calls-right[1]"):
			t.Fatalf("a copy no call of W pairs with must fail on its own: %v", shifted.Differences)
		case !located(shifted, "effect:nats-calls[1].headers.Nats-Expected-Stream"):
			t.Fatalf("the wake past the copy must pair with W's wake and its member difference be recorded: %v", shifted.Differences)
		case located(shifted, "effect:nats-calls[1].subject") || located(shifted, "effect:nats-calls[1].data"):
			t.Fatalf("W's wake must not be compared with B's copy: %v", shifted.Differences)
		}
		if res := compare(natsCalls(lWin, 10, note(11, issue, issued, nil)), natsCalls(rWin, 40, note(41, issue, issued, nil), note(42, wake, woken, nil)), identifierComparisonConfig{}); res.Equal || !located(res, "effect:nats-calls-right[1]") {
			t.Fatalf("a wake past W's last call must fail: %v", res.Differences)
		}
		if res := compare(w, natsCalls(rWin, 40, note(41, issue, issued, nil)), identifierComparisonConfig{}); res.Equal || !located(res, "effect:nats-calls-left[1]") {
			t.Fatalf("a wake of W's that B never sent must fail: %v", res.Differences)
		}
		wakes := func(win identifierTimeWindow, head int64, first, second int) identifierObservedAnswer {
			report := func(n int) string {
				return fmt.Sprintf(`{"event_id":%q,"n":%d}`, strings.Repeat(strconv.Itoa(n), 32), n)
			}
			return natsCalls(win, head, note(head+1, wake, report(first), nil), note(head+2, wake, report(second), nil))
		}
		if res := compare(wakes(lWin, 10, 1, 2), wakes(rWin, 40, 1, 2), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("two wakes on one subject must pair in stream order: %v", res.Differences)
		}
		if compare(wakes(lWin, 10, 1, 2), wakes(rWin, 40, 2, 1), identifierComparisonConfig{}).Equal {
			t.Fatal("two wakes on one subject must pair in stream order, not by content")
		}
		listener := func(win identifierTimeWindow, paths ...string) identifierObservedAnswer {
			calls := make([]map[string]any, 0, len(paths))
			for _, path := range paths {
				calls = append(calls, call(http.MethodGet, "h", path, nil))
			}
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{"listener": calls}, nil))
		}
		if res := compare(listener(lWin, "/v1/a"), listener(rWin, "/v1/a", "/v1/b"), identifierComparisonConfig{}); res.Equal || !located(res, "effect:listener-calls-right[1]") {
			t.Fatalf("a call of another log past the other side's last call must fail on its own: %v", res.Differences)
		}
	})

	t.Run("call-content-lengths-bind-to-each-side's-own-body", func(t *testing.T) {
		send := func(win identifierTimeWindow, body string, length int) identifierObservedAnswer {
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{"listener": {identifierProbeCall(http.MethodPost, "/v1/messages/send", http.StatusOK, &identifierCapturedRequest{
				Host: "h", EscapedPath: "/v1/messages/send", RequestURI: "/v1/messages/send",
				Header: header("Content-Length", strconv.Itoa(length), "Content-Type", "application/json"), Body: []byte(body),
			})}}, nil))
		}
		body := func(at time.Time) string { return fmt.Sprintf(`{"created_at":%q}`, at.Format(time.RFC3339Nano)) }
		lBody, rBody := body(lWin.Start.Add(123450*time.Microsecond)), body(rWin.Start.Add(123456*time.Microsecond))
		if len(lBody) == len(rBody) {
			t.Fatal("the two bound times must print with other lengths")
		}
		w := send(lWin, lBody, len(lBody))
		if res := compare(w, send(rWin, rBody, len(rBody)), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("each call's Content-Length of its own body must bind: %v", res.Differences)
		}
		for name, length := range map[string]int{"the-left-body's-length": len(lBody), "its-own-length-plus-one": len(rBody) + 1} {
			if compare(w, send(rWin, rBody, length), identifierComparisonConfig{}).Equal {
				t.Errorf("%s: a Content-Length that is not its own body's must fail", name)
			}
		}
		if compare(w, send(rWin, strings.Replace(rBody, "created_at", "created_on", 1), len(rBody)), identifierComparisonConfig{}).Equal {
			t.Fatal("a body changed outside its bindings must still fail")
		}
	})

	t.Run("bound-numbers-pair-only-their-counterparts", func(t *testing.T) {
		side := func(win identifierTimeWindow, events []int, seq, source int) identifierObservedAnswer {
			rows := map[string][]r4TableRow{"graph_tuples": {{Key: fmt.Sprintf("seq=%d", seq), Columns: map[string]any{"operation": "added", "after": map[string]any{
				"seq": json.Number(strconv.Itoa(seq)), "from_kind": "issue", "from_id": "K-1", "kind": "state",
				"to_kind": "value", "to_id": "open", "source_event": json.Number(strconv.Itoa(source)),
			}}}}}
			for _, id := range events {
				rows["events"] = append(rows["events"], r4TableRow{Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": json.Number(strconv.Itoa(id)), "type": "issue.updated",
				}}})
			}
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, rows))
		}
		if res := compare(side(lWin, []int{5}, 1, 5), side(rWin, []int{9}, 7, 9), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("a tuple naming each side's own bound event must pair and bind: %v", res.Differences)
		}
		if res := compare(side(lWin, []int{5, 6}, 1, 5), side(rWin, []int{9, 10}, 7, 10), identifierComparisonConfig{}); res.Equal || !rowUnpaired(res, "graph_tuples") {
			t.Fatalf("a B tuple naming another bound event must not pair: %v", res.Differences)
		}
		if res := compare(side(lWin, nil, 1, 5), side(rWin, nil, 7, 9), identifierComparisonConfig{}); rowUnpaired(res, "graph_tuples") || !located(res, "table:graph_tuples[seq=1].after.source_event") {
			t.Fatalf("tuples naming events no pair binds must still pair, their numbers compared: %v", res.Differences)
		}
	})

	t.Run("a-bound-integer-pair-replaces-only-a-member-of-its-kind", func(t *testing.T) {
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000c1", "0195d1a0-3242-7000-8000-0000000000c2"
		const lArtifact, rArtifact = "0195d1a0-3242-7000-8000-0000000000c3", "0195d1a0-3242-7000-8000-0000000000c4"
		// The event pair of refusal-build issue-labels-create-v1/ordinary: B's create appended event
		// 10 and H's event 7, and both stamp their spec version renderer_version 10.
		bind := func() identifierComparisonConfig {
			binder := newIdentifierIDBinder()
			for _, p := range [][3]string{{"10", "7", "events.id"}, {lArtifact, rArtifact, "artifacts.id"}} {
				if err := binder.BindPair(p[0], p[1], p[2]); err != nil {
					t.Fatal(err)
				}
			}
			return identifierComparisonConfig{IDBinder: binder}
		}
		version := func(win identifierTimeWindow, id, artifact string, columns map[string]any) identifierObservedAnswer {
			after := map[string]any{"id": id, "artifact_id": artifact, "number": json.Number("1")}
			maps.Copy(after, columns)
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"artifact_versions": {{
				Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": after},
			}}}))
		}
		for name, columns := range map[string]map[string]any{
			"a-number-column":  {"renderer_version": json.Number("10")},
			"a-number-in-text": {"summary": "renderer 10"},
		} {
			if res := compare(version(lWin, lID, lArtifact, columns), version(rWin, rID, rArtifact, columns), bind()); !res.Equal {
				t.Errorf("%s: a value equal to a bound event id under a member of another kind must pair as it stands: %v", name, res.Differences)
			}
		}
		tuple := func(win identifierTimeWindow, seq, source int) identifierObservedAnswer {
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"graph_tuples": {{Key: fmt.Sprintf("seq=%d", seq), Columns: map[string]any{"operation": "added", "after": map[string]any{
				"seq": json.Number(strconv.Itoa(seq)), "from_kind": "issue", "from_id": "K-1", "kind": "state",
				"to_kind": "value", "to_id": "open", "source_event": json.Number(strconv.Itoa(source)),
			}}}}}))
		}
		if res := compare(tuple(lWin, 1, 10), tuple(rWin, 4, 7), bind()); !res.Equal {
			t.Fatalf("a source_event, which holds an events.id, must take the bound pair: %v", res.Differences)
		}
		if res := compare(tuple(lWin, 1, 10), tuple(rWin, 4, 10), bind()); res.Equal || !rowUnpaired(res, "graph_tuples") {
			t.Fatalf("a source_event equal to the left's, not its bound partner, must not pair: %v", res.Differences)
		}
		for _, c := range []struct {
			table, member, source string
			holds                 bool
		}{
			{"events", "id", "events.id of the request", true},
			{"graph_nodes", "source_event", "b-to-h events.id", true},
			{"request_keys", "event_ids", "events.id", true},
			{"issues", "last_seq", "events.id", false},
			{"artifact_versions", "renderer_version", "events.id", false},
			{"delivery_changes", "seq", "delivery_changes.seq", true},
			{"comment_list_marks", "seq", "delivery_changes.seq", false},
		} {
			if got := identifierMemberHoldsIDKind(c.table, c.member, c.source); got != c.holds {
				t.Errorf("%s.%s holds an id of %q: %v, want %v", c.table, c.member, c.source, got, c.holds)
			}
		}
	})

	// within is compare, failing the test where the comparison has not returned in 10 s: row pairing
	// that repeats without end would otherwise hold it to the binary's deadline.
	within := func(t *testing.T, l, r identifierObservedAnswer, cfg identifierComparisonConfig) identifierComparisonResult {
		t.Helper()
		answered := make(chan identifierComparisonResult, 1)
		go func() { answered <- compare(l, r, cfg) }()
		select {
		case res := <-answered:
			return res
		case <-time.After(10 * time.Second):
			t.Fatal("the comparison did not return in 10 s: row pairing repeats without end")
			return identifierComparisonResult{}
		}
	}
	bindPairs := func(t *testing.T, pairs ...[3]string) identifierComparisonConfig {
		t.Helper()
		binder := newIdentifierIDBinder()
		for _, p := range pairs {
			if err := binder.BindPair(p[0], p[1], p[2]); err != nil {
				t.Fatal(err)
			}
		}
		return identifierComparisonConfig{IDBinder: binder}
	}
	oneRow := func(win identifierTimeWindow, table, key string, after map[string]any) identifierObservedAnswer {
		return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{table: {{Key: key, Columns: map[string]any{"operation": "added", "after": after}}}}))
	}
	delivery := func(win identifierTimeWindow, message, attempt string) identifierObservedAnswer {
		return oneRow(win, "message_deliveries", "message_id="+message+",attempt="+attempt, map[string]any{
			"message_id": message, "attempt": json.Number(attempt), "delivery": "btw", "session_id": "s", "state": "sent",
		})
	}

	t.Run("a-row-key-takes-a-bound-integer-only-in-a-column-of-its-kind", func(t *testing.T) {
		const lMsg, rMsg = "0195d1a0-3242-7000-8000-0000000000f1", "0195d1a0-3242-7000-8000-0000000000f2"
		// Each side's request appended events of its own, and an events.id pair 1/2 meets the attempt
		// both deliveries number 1.
		if res := within(t, delivery(lWin, lMsg, "1"), delivery(rWin, rMsg, "1"), bindPairs(t, [3]string{"1", "2", "events.id"})); !res.Equal || rowUnpaired(res, "message_deliveries") {
			t.Fatalf("deliveries of one attempt must pair whatever events.id pair their attempt's number meets: %v", res.Differences)
		}
		undelivered := func(win identifierTimeWindow, event string) identifierObservedAnswer {
			return oneRow(win, "outbox_role_undelivered_notes", "event_id="+event+",role=reviewer", map[string]any{
				"event_id": json.Number(event), "role": "reviewer", "issue_key": "K-1", "event_type": "issue.updated", "keeps": json.Number("1"), "reason": "expired",
			})
		}
		if res := within(t, undelivered(lWin, "10"), undelivered(rWin, "7"), bindPairs(t, [3]string{"10", "7", "events.id"})); !res.Equal || rowUnpaired(res, "outbox_role_undelivered_notes") {
			t.Fatalf("an event_id key part, which holds an events.id, must take the bound pair and pair: %v", res.Differences)
		}
		// A prepared case's source catalog names the row of a source between its table and column
		// (r4PreparedSourceCatalog.identity), and an R4 observation names a table it read at an
		// earlier step after that step: B's event 2 and H's event 1 of one architecture source.
		catalogued := bindPairs(t, [3]string{"2", "1", "events[architecture-source-sha256=0a1b2c].id"}).IDBinder
		for _, table := range []string{"events", "first|events"} {
			if key, ok := resolveR4RightRowKey(table, "id=2", map[string]r4TableRow{"id=1": {Key: "id=1"}}, catalogued); !ok || key != "id=1" {
				t.Errorf("%s: an id bound by its catalogued events row must take the pair, got %q (%v)", table, key, ok)
			}
		}
		if key, ok := resolveR4RightRowKey("first|published", "event_id=2", map[string]r4TableRow{"event_id=1": {Key: "event_id=1"}}, catalogued); !ok || key != "event_id=1" {
			t.Errorf("an event_id bound by its catalogued events row must take the pair, got %q (%v)", key, ok)
		}
		if key, ok := resolveR4RightRowKey("message_deliveries", "message_id=m,attempt=2", map[string]r4TableRow{"message_id=m,attempt=1": {Key: "message_id=m,attempt=1"}}, catalogued); ok {
			t.Errorf("an attempt must not take a catalogued events id's pair, got %q", key)
		}
	})

	t.Run("a-row's-own-integer-key-pairs-within-its-own-table", func(t *testing.T) {
		const lMsg, rMsg, xMsg = "0195d1a0-3242-7000-8000-0000000000f5", "0195d1a0-3242-7000-8000-0000000000f6", "0195d1a0-3242-7000-8000-0000000000f7"
		// A message delete writes the message's repair row and its body history row, and each table
		// draws its id from a sequence of its own: B's earlier writes left both B sequences at 7 and
		// both H sequences at 4.
		deleted := func(win identifierTimeWindow, message, repair string, histories ...string) identifierObservedAnswer {
			at := win.Start.Add(time.Second).Format(time.RFC3339Nano)
			tables := map[string][]r4TableRow{"meaning_vectors_owner_repairs": {{Key: "id=" + repair, Columns: map[string]any{"operation": "added", "after": map[string]any{
				"id": json.Number(repair), "kind": "message_block", "owner_id": "message/" + message, "queued_at": at, "seen_at": nil,
			}}}}}
			for _, id := range histories {
				tables["post_body_history"] = append(tables["post_body_history"], r4TableRow{Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": json.Number(id), "message_id": message, "comment_id": nil, "body": "Seeded message body.",
					"edited_by": map[string]any{"kind": "session", "id": "sess-ord"}, "edited_at": at,
				}}})
			}
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, tables))
		}
		messages := [3]string{lMsg, rMsg, "messages.id"}
		if res := within(t, deleted(lWin, lMsg, "7", "7"), deleted(rWin, rMsg, "4", "4"), bindPairs(t, messages)); !res.Equal || rowUnpaired(res, "post_body_history") {
			t.Errorf("a history row whose id pair the repair row's table already bound must pair: %v", res.Differences)
		}
		queued := func(win identifierTimeWindow, id, item string) identifierObservedAnswer {
			return oneRow(win, "search_term_queue", "id="+id, map[string]any{
				"id": json.Number(id), "kind": "message", "item_id": item, "issue_key": "K-1", "artifact_id": nil, "old_search": "'bodi':3",
			})
		}
		// The request's own event took B's number 461 too, bound to H's event 434.
		if res := within(t, queued(lWin, "461", lMsg), queued(rWin, "452", rMsg), bindPairs(t, [3]string{"461", "434", "events.id"}, messages)); !res.Equal || rowUnpaired(res, "search_term_queue") {
			t.Errorf("a queue row whose left id an events.id pair holds must pair as its own table's: %v", res.Differences)
		}
		if res := within(t, deleted(lWin, lMsg, "7", "7", "8"), deleted(rWin, rMsg, "4", "4"), bindPairs(t, messages)); res.Equal || !rowUnpaired(res, "post_body_history") {
			t.Errorf("two alike left history rows must not share one right row: %v", res.Differences)
		}
		if res := within(t, deleted(lWin, lMsg, "7", "7"), deleted(rWin, rMsg, "4", "4"), bindPairs(t, messages, [3]string{"7", "5", "post_body_history.id"})); res.Equal || !rowUnpaired(res, "post_body_history") {
			t.Errorf("a history id its own table's pair already binds to another must not pair again: %v", res.Differences)
		}
		if res := within(t, deleted(lWin, lMsg, "7", "7"), deleted(rWin, xMsg, "4", "4"), bindPairs(t, messages)); res.Equal || !located(res, "table:post_body_history[id=7].after.message_id") {
			t.Errorf("a history row of another message than the bound one must fail at its message: %v", res.Differences)
		}
		// An event row pairs by its own table's pair while another kind's pair holds its left number,
		// and a column that names the event takes that pair: as a key part and as a value.
		appended := func(win identifierTimeWindow, event, named string) identifierObservedAnswer {
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{
				"events": {{Key: "id=" + event, Columns: map[string]any{"operation": "added", "after": map[string]any{"id": json.Number(event), "type": "issue.updated"}}}},
				"outbox_role_undelivered_notes": {{Key: "event_id=" + named + ",role=reviewer", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"event_id": json.Number(named), "role": "reviewer", "issue_key": "K-1", "event_type": "issue.updated", "keeps": json.Number("1"), "reason": "expired",
				}}}},
				"search_text_versions": {{Key: "kind=issue,id=K-1,event_seq=2", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"kind": "issue", "id": "K-1", "event_seq": json.Number("2"), "event_id": json.Number(named), "body": "Patched", "body_from": "event",
				}}}},
			}))
		}
		queue := [3]string{"461", "9", "search_term_queue.id"}
		if res := within(t, appended(lWin, "461", "461"), appended(rWin, "452", "452"), bindPairs(t, queue)); !res.Equal {
			t.Errorf("columns that name an event must take its row's own pair: %v", res.Differences)
		}
		if res := within(t, appended(lWin, "461", "461"), appended(rWin, "452", "453"), bindPairs(t, queue)); res.Equal || !rowUnpaired(res, "outbox_role_undelivered_notes") || !located(res, "table:search_text_versions[kind=issue,id=K-1,event_seq=2].after.event_id") {
			t.Errorf("columns that name another event than the bound one must fail: %v", res.Differences)
		}
	})

	t.Run("legion-reads-pair-by-their-columns-not-by-their-ids", func(t *testing.T) {
		// One settings wake reads every configured project at once, and each side numbers the reads
		// in the order they finish (identifierKeylessComparedTables).
		read := func(win identifierTimeWindow, id int, project, reason string, byID bool) r4TableRow {
			at := win.Start.Add(time.Duration(id) * time.Millisecond).Format(time.RFC3339Nano)
			image := map[string]any{
				"id": json.Number(strconv.Itoa(id)), "project": project, "kind": "read", "ok": false, "bytes": json.Number("0"),
				"error": "the Legion daemon could not be read", "reason": reason, "read_at": at, "recorded_at": at,
			}
			key := "id=" + strconv.Itoa(id)
			if !byID {
				var err error
				if key, err = identifierKeylessRowKey(image); err != nil {
					t.Fatal(err)
				}
			}
			return r4TableRow{Key: key, Columns: map[string]any{"operation": "added", "after": image}}
		}
		sweep := func(win identifierTimeWindow, byID bool, reads ...[2]string) identifierObservedAnswer {
			rows := make([]r4TableRow, 0, len(reads))
			for i, r := range reads {
				rows = append(rows, read(win, 7+i, r[0], r[1], byID))
			}
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"legion_reads": rows}))
		}
		lReads := [][2]string{{"P1", "retry"}, {"P2", "retry"}, {"P3", "start"}}
		rReads := [][2]string{{"P2", "retry"}, {"P3", "start"}, {"P1", "retry"}}
		if res := within(t, sweep(lWin, false, lReads...), sweep(rWin, false, rReads...), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("one sweep's reads, finished in another order on each side, must pair by project: %v", res.Differences)
		}
		if res := within(t, sweep(lWin, true, lReads...), sweep(rWin, true, rReads...), identifierComparisonConfig{}); res.Equal || !located(res, "table:legion_reads[id=7].after.project") {
			t.Fatalf("reads keyed by their ids must pair by equal ids across other projects: %v", res.Differences)
		}
		for name, right := range map[string][][2]string{
			"a-project-only-one-side-read":   {{"P2", "retry"}, {"P4", "start"}, {"P1", "retry"}},
			"retry-against-start":            {{"P2", "retry"}, {"P3", "start"}, {"P1", "start"}},
			"two-alike-reads-of-one-project": {{"P1", "retry"}, {"P1", "retry"}, {"P3", "start"}},
		} {
			left := lReads
			if name == "two-alike-reads-of-one-project" {
				left = [][2]string{{"P1", "retry"}, {"P1", "retry"}, {"P3", "start"}}
			}
			if res := within(t, sweep(lWin, false, left...), sweep(rWin, false, right...), identifierComparisonConfig{}); res.Equal || !rowUnpaired(res, "legion_reads") {
				t.Errorf("%s: the reads must not all pair: %v", name, res.Differences)
			}
		}
	})

	t.Run("row-pairing-ends-where-a-bind-leaves-the-left-key-on-no-right-row", func(t *testing.T) {
		// One message stands on both sides and the binder pairs it with another message, so once the
		// rows' attempts bind, the left key resolves to a delivery of that other message.
		const shared, other = "0195d1a0-3242-7000-8000-0000000000f3", "0195d1a0-3242-7000-8000-0000000000f4"
		res := within(t, delivery(lWin, shared, "1"), delivery(rWin, shared, "2"), bindPairs(t, [3]string{shared, other, "messages.id"}))
		lKey, rKey := "message_id="+shared+",attempt=1", "message_id="+shared+",attempt=2"
		named := slices.ContainsFunc(res.Differences, func(d string) bool {
			return strings.HasPrefix(d, "table:message_deliveries["+lKey+"] ") && strings.Contains(d, "right row ["+rKey+"]") &&
				strings.Contains(d, "message_id="+shared+" as message_id="+other+" (messages.id)")
		})
		if res.Equal || !named || !rowUnpaired(res, "message_deliveries") {
			t.Fatalf("a bind that leaves the left key on no right row must end pairing with a difference naming the table, both keys, the key part the binder rewrote and its pair's source: %v", res.Differences)
		}
	})

	t.Run("nested-json-times-are-set-aside-for-pairing", func(t *testing.T) {
		resolution := func(win identifierTimeWindow, seq int, kind string, at time.Time) identifierObservedAnswer {
			to, err := json.Marshal(map[string]string{"kind": kind, "at": at.Format(time.RFC3339Nano)})
			if err != nil {
				t.Fatal(err)
			}
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"graph_tuples": {{
				Key: fmt.Sprintf("seq=%d", seq), Columns: map[string]any{"operation": "added", "after": map[string]any{
					"seq": json.Number(strconv.Itoa(seq)), "from_kind": "ask", "from_id": "A-1", "kind": "resolution",
					"to_kind": "value", "to_id": string(to), "source_event": json.Number("0"),
				}},
			}}}))
		}
		w := resolution(lWin, 3, "resolved", lWin.Start.Add(time.Second))
		if res := compare(w, resolution(rWin, 8, "resolved", rWin.Start.Add(time.Second)), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("resolutions whose nested times fall in each side's own window must pair and bind: %v", res.Differences)
		}
		if res := compare(w, resolution(rWin, 8, "retracted", rWin.Start.Add(time.Second)), identifierComparisonConfig{}); res.Equal || !rowUnpaired(res, "graph_tuples") {
			t.Fatalf("a resolution of another kind must not pair: %v", res.Differences)
		}
		if res := compare(w, resolution(rWin, 8, "resolved", rWin.Start.Add(-time.Hour)), identifierComparisonConfig{}); res.Equal || rowUnpaired(res, "graph_tuples") || !located(res, "table:graph_tuples[seq=3].after.to_id") {
			t.Fatalf("a nested time before its own window must pair, then fail at its own column: %v", res.Differences)
		}
	})

	t.Run("render-stamps-bind-to-each-side's-head-row", func(t *testing.T) {
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000d1", "0195d1a0-3242-7000-8000-0000000000d2"
		const lArtifact, rArtifact = "0195d1a0-3242-7000-8000-0000000000d3", "0195d1a0-3242-7000-8000-0000000000d4"
		version := func(win identifierTimeWindow, id, artifact, stamp, witness string) *identifierRequestEffectDelta {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"artifact_versions": {{
				Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": id, "artifact_id": artifact, "head_version": json.Number("1"), "doc_update_row": stamp, "renderer_version": json.Number("9"),
				}},
			}}})
			if witness != "" {
				d.RenderStamps = map[string]map[string]string{"id=" + id: {"after": witness}}
			}
			return d
		}
		check := func(rStamp, rWitness string, byKey bool) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lArtifact, rArtifact, "artifacts.id"); err != nil {
				t.Fatal(err)
			}
			if byKey {
				if err := binder.BindPair(lID, rID, "artifact_versions.id"); err != nil {
					t.Fatal(err)
				}
			}
			return equal(version(lWin, lID, lArtifact, "6649", "6649"), version(rWin, rID, rArtifact, rStamp, rWitness), identifierComparisonConfig{IDBinder: binder})
		}
		if !check("44327", "44327", false) {
			t.Fatal("versions whose doc_update_row is each side's own head row's xmin must pair and bind")
		}
		if check("44328", "44327", false) {
			t.Fatal("a doc_update_row that is not its side's head row must not pair")
		}
		if check("44328", "44327", true) {
			t.Fatal("a doc_update_row that is not its side's head row must fail where the rows pair by key")
		}
		if check("6649", "44327", true) {
			t.Fatal("a right doc_update_row equal to the left's, not its own head row's, must fail")
		}
		if check("44327", "", true) {
			t.Fatal("a doc_update_row with no witness read beside it must fail")
		}
	})

	t.Run("near-copy-checks-bind-their-build-to-each-stack-and-their-read-to-each-operation", func(t *testing.T) {
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000e1", "0195d1a0-3242-7000-8000-0000000000e2"
		lBuild, rBuild, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
		capture := func(op identifierTimeWindow) identifierTimeWindow {
			return identifierTimeWindow{Start: op.Start.Add(-time.Minute), End: op.End.Add(time.Minute)}
		}
		side := func(op identifierTimeWindow, build, id, outcome string, readMS json.Number, rowBuild string) identifierObservedAnswer {
			a := answerOf(delta(capture(op), 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"near_copy_checks": {{
				Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": id, "outcome": outcome, "build_commit": rowBuild, "read_ms": readMS, "read_stage": "done",
				}},
			}}}))
			a.Window, a.BuildCommit, a.BuiltCommit = op, build, build
			return a
		}
		check := func(outcome string, readMS json.Number, rowBuild string, byKey bool) bool {
			binder := newIdentifierIDBinder()
			if byKey {
				if err := binder.BindPair(lID, rID, "near_copy_checks.id"); err != nil {
					t.Fatal(err)
				}
			}
			return compare(side(lWin, lBuild, lID, "passed", "3", lBuild), side(rWin, rBuild, rID, outcome, readMS, rowBuild), identifierComparisonConfig{IDBinder: binder}).Equal
		}
		if !check("passed", "5", rBuild, false) {
			t.Fatal("each row's own build and a read inside its own operation window must pair and bind")
		}
		if check("passed", "5", lBuild, false) {
			t.Fatal("a B row holding W's build must fail")
		}
		if check("passed", "5", other, false) {
			t.Fatal("a row holding a third build must fail")
		}
		for name, readMS := range map[string]json.Number{"longer-than-its-operation-window": "5000", "not-whole-milliseconds": "3.5", "negative": "-1"} {
			if check("passed", readMS, rBuild, true) {
				t.Errorf("%s: a read_ms outside 0 to its own operation window must fail, though the capture window is longer", name)
			}
		}
		if check("passed", "5000", rBuild, false) {
			t.Fatal("a read_ms outside its own operation window must not pair")
		}
		if check("nudged", "5", rBuild, false) {
			t.Fatal("a row of another outcome must not pair")
		}
	})

	t.Run("related-check-durations-lie-inside-each-operation-window", func(t *testing.T) {
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000e3", "0195d1a0-3242-7000-8000-0000000000e4"
		side := func(op identifierTimeWindow, id string, ms [3]any) identifierObservedAnswer {
			capture := identifierTimeWindow{Start: op.Start.Add(-time.Minute), End: op.End.Add(time.Minute)}
			a := answerOf(delta(capture, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"related_checks": {{
				Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": id, "outcome": "none", "keyword_ms": ms[0], "meaning_ms": ms[1], "total_ms": ms[2],
				}},
			}}}))
			a.Window = op
			return a
		}
		// durations is a check's keyword, meaning and total times, an empty one null: a stage the
		// check did not run.
		durations := func(keyword, meaning, total string) [3]any {
			var out [3]any
			for i, v := range []string{keyword, meaning, total} {
				if v != "" {
					out[i] = json.Number(v)
				}
			}
			return out
		}
		check := func(l, r [3]any) bool {
			return compare(side(lWin, lID, l), side(rWin, rID, r), identifierComparisonConfig{}).Equal
		}
		if !check(durations("3", "4", "9"), durations("1", "2000", "2000")) {
			t.Fatal("stage and check times inside each side's own operation window must pair and bind")
		}
		if !check(durations("3", "", "9"), durations("1", "", "5")) {
			t.Fatal("a stage neither side's check ran, null on both, must compare exactly and pass")
		}
		for name, r := range map[string][3]any{
			"total-longer-than-its-operation-window":   durations("1", "2", "2001"),
			"keyword-longer-than-its-operation-window": durations("5000", "2", "5"),
			"negative":               durations("-1", "2", "5"),
			"not-whole-milliseconds": durations("1", "2.5", "5"),
		} {
			if check(durations("3", "4", "9"), r) {
				t.Errorf("%s: a related check's time outside 0 to its own operation window must fail, though the capture window is longer", name)
			}
		}
		if check(durations("3", "4", "2001"), durations("1", "2", "5")) {
			t.Fatal("a left time longer than its own operation window must fail")
		}
		if check(durations("3", "", "9"), durations("1", "2", "5")) {
			t.Fatal("a stage time on one side against a null on the other must fail")
		}
	})

	t.Run("counters-compare-by-their-change-in-the-window", func(t *testing.T) {
		const key, added = "kind=issue,model=,matched=false,dead=false", -1
		counts := func(win identifierTimeWindow, before, after int) *identifierRequestEffectDelta {
			image := func(items int) map[string]any {
				return map[string]any{"kind": "issue", "model": "", "matched": false, "dead": false, "items": json.Number(strconv.Itoa(items))}
			}
			columns := map[string]any{"operation": "added", "after": image(after)}
			if before != added {
				columns["operation"], columns["before"] = "changed", image(before)
			}
			return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"search_coverage_counts": {{Key: key, Columns: columns}}})
		}
		if !equal(counts(lWin, 3, 4), counts(rWin, added, 1), identifierComparisonConfig{}) {
			t.Fatal("a count one side moved from 3 to 4 and the other added at 1 must compare alike")
		}
		if !equal(counts(lWin, 3, 4), counts(rWin, 0, 1), identifierComparisonConfig{}) {
			t.Fatal("counts each moved by one from their own earlier values must compare alike")
		}
		if equal(counts(lWin, 3, 4), counts(rWin, added, 2), identifierComparisonConfig{}) {
			t.Fatal("a count added at 2 against a change of 1 must fail")
		}
		if equal(counts(lWin, 3, 4), counts(rWin, 2, 4), identifierComparisonConfig{}) {
			t.Fatal("an equal count reached by a change of 2 against a change of 1 must fail")
		}
		project := func(win identifierTimeWindow, before, after int, name string) *identifierRequestEffectDelta {
			image := func(next int) map[string]any {
				return map[string]any{"key": "P", "name": name, "next_number": json.Number(strconv.Itoa(next))}
			}
			return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"projects": {{Key: "key=P", Columns: map[string]any{
				"operation": "changed", "before": image(before), "after": image(after),
			}}}})
		}
		if !equal(project(lWin, 4, 5, "Plan"), project(rWin, 1, 2, "Plan"), identifierComparisonConfig{}) {
			t.Fatal("next numbers each moved by one must compare alike")
		}
		if equal(project(lWin, 4, 5, "Plan"), project(rWin, 1, 3, "Plan"), identifierComparisonConfig{}) {
			t.Fatal("a next number moved by 2 against one moved by 1 must fail")
		}
		if equal(project(lWin, 4, 5, "Plan"), project(rWin, 1, 2, "Other"), identifierComparisonConfig{}) {
			t.Fatal("another column of a counter's row must still compare by value")
		}
	})

	const lRevised, rRevised = "0195d1a0-3242-7000-8000-0000000000f1", "0195d1a0-3242-7000-8000-0000000000f2"
	const lSpec, rSpec = "0195d1a0-3242-7000-8000-0000000000f3", "0195d1a0-3242-7000-8000-0000000000f4"
	// Each side's transaction snapshots around its request: the left's window ran the transactions
	// from 105 up to 112 but 111, still running at its after snapshot, and the right's from 203 up
	// to 210 but 207.
	lXacts := identifierXactWindow{Before: "100:105:", After: "110:112:111"}
	rXacts := identifierXactWindow{Before: "200:203:", After: "206:210:207"}
	xactEqual := func(t *testing.T, l, r map[string][]r4TableRow, rXacts identifierXactWindow) bool {
		t.Helper()
		binder := newIdentifierIDBinder()
		for _, p := range [][3]string{{lRevised, rRevised, "artifacts.id"}, {lSpec, rSpec, "artifact_versions.id"}} {
			if err := binder.BindPair(p[0], p[1], p[2]); err != nil {
				t.Fatal(err)
			}
		}
		lDelta, rDelta := delta(lWin, 0, nil, map[string][]map[string]any{}, l), delta(rWin, 0, nil, map[string][]map[string]any{}, r)
		lDelta.Transactions, rDelta.Transactions = lXacts, rXacts
		return equal(lDelta, rDelta, identifierComparisonConfig{IDBinder: binder})
	}
	// keyless is rows of a table with no primary key that a window added, each keyed as the
	// snapshot keys it (identifierKeylessRowKey).
	keyless := func(t *testing.T, table string, images ...map[string]any) map[string][]r4TableRow {
		t.Helper()
		rows := make([]r4TableRow, 0, len(images))
		for _, image := range images {
			key, err := identifierKeylessRowKey(image)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, r4TableRow{Key: key, Columns: map[string]any{"operation": "added", "after": image}})
		}
		return map[string][]r4TableRow{table: rows}
	}
	revision := func(artifact string, weight int, xid string) map[string]any {
		return map[string]any{"artifact_id": artifact, "weight": json.Number(strconv.Itoa(weight)), "xid": xid}
	}

	t.Run("transaction-values-bind-to-each-side's-own-window", func(t *testing.T) {
		revised := func(artifact, xid string) map[string][]r4TableRow {
			return keyless(t, "question_document_revisions", revision(artifact, 1, xid))
		}
		if !xactEqual(t, revised(lRevised, "107"), revised(rRevised, "205"), rXacts) {
			t.Fatal("revisions each written by a transaction of its own side's window must pair and bind")
		}
		for name, xid := range map[string]string{
			"committed-before-its-before-snapshot": "202",
			"running-at-its-after-snapshot":        "207",
			"later-than-its-after-snapshot":        "210",
			"the-other-side's-own":                 "107",
		} {
			if xactEqual(t, revised(lRevised, "107"), revised(rRevised, xid), rXacts) {
				t.Errorf("%s: a transaction id outside its own side's window must fail", name)
			}
		}
		if xactEqual(t, revised(lRevised, "107"), revised(rRevised, "205"), identifierXactWindow{}) {
			t.Fatal("a side whose transaction snapshots were not read must fail")
		}

		queued := func(found, xid string) map[string][]r4TableRow {
			columns := map[string]any{"operation": "added", "after": map[string]any{"id": json.Number("5"), "kind": "issue", "xid": xid}}
			if found != "" {
				columns["operation"], columns["before"] = "changed", map[string]any{"id": json.Number("5"), "kind": "document", "xid": found}
			}
			return map[string][]r4TableRow{"search_term_queue": {{Key: "id=5", Columns: columns}}}
		}
		if !xactEqual(t, queued("", "107"), queued("", "205"), rXacts) {
			t.Fatal("queue rows each written in its own side's window must bind")
		}
		if xactEqual(t, queued("", "107"), queued("", "202"), rXacts) {
			t.Fatal("an xid that predates its own side's before snapshot must fail where the rows pair by key")
		}
		if xactEqual(t, queued("", "107"), queued("", "210"), rXacts) {
			t.Fatal("an xid later than its own side's after snapshot must fail where the rows pair by key")
		}
		if !xactEqual(t, queued("90", "90"), queued("190", "190"), rXacts) {
			t.Fatal("an xid each request found, committed before its own side's window, must bind")
		}
		if xactEqual(t, queued("90", "90"), queued("205", "205"), rXacts) {
			t.Fatal("an xid a request found must predate its own side's window")
		}

		totals := func(before, after int, found, snapshot string) map[string][]r4TableRow {
			image := func(items int, snapshot string) map[string]any {
				return map[string]any{"project_key": "P", "items": json.Number(strconv.Itoa(items)), "snapshot": snapshot}
			}
			return map[string][]r4TableRow{"search_term_totals": {{Key: "project_key=P", Columns: map[string]any{
				"operation": "changed", "before": image(before, found), "after": image(after, snapshot),
			}}}}
		}
		left := totals(3, 4, "90:95:", "106:108:106")
		if !xactEqual(t, left, totals(0, 1, "190:195:", "204:206:"), rXacts) {
			t.Fatal("snapshots each taken in its own side's window must bind")
		}
		if xactEqual(t, left, totals(0, 1, "190:195:", "201:202:"), rXacts) {
			t.Fatal("a snapshot older than its own side's before snapshot must fail")
		}
		if xactEqual(t, left, totals(0, 1, "190:195:", "207:211:"), rXacts) {
			t.Fatal("a snapshot later than its own side's after snapshot must fail")
		}

		hash := strings.Repeat("ab", 32)
		inputs := func(at time.Time, xmin, spec, title string) map[string][]r4TableRow {
			in := fmt.Sprintf("%d.%06d:K-1:%s:%s:%s:%s:%s", at.Unix(), at.Nanosecond()/1000, xmin, spec, xmin, hash, title)
			return map[string][]r4TableRow{"search_coverage_issues": {{Key: "key=K-1", Columns: map[string]any{
				"operation": "added", "after": map[string]any{"key": "K-1", "has_text": true, "inputs": in},
			}}}}
		}
		lAt, rAt := lWin.Start.Add(500*time.Millisecond), rWin.Start.Add(500*time.Millisecond)
		lInputs := inputs(lAt, "107", lSpec, "Plan: labels")
		if !xactEqual(t, lInputs, inputs(rAt, "205", rSpec, "Plan: labels"), rXacts) {
			t.Fatal("coverage inputs whose times, xmins and spec ids are each side's own must bind")
		}
		for name, r := range map[string]map[string][]r4TableRow{
			"created-after-its-own-window":        inputs(rWin.End.Add(time.Hour), "205", rSpec, "Plan: labels"),
			"created-in-the-other-side's-window":  inputs(lAt, "205", rSpec, "Plan: labels"),
			"xmin-before-its-own-before-snapshot": inputs(rAt, "202", rSpec, "Plan: labels"),
			"xmin-later-than-its-after-snapshot":  inputs(rAt, "210", rSpec, "Plan: labels"),
			"spec-id-the-binder-does-not-pair":    inputs(rAt, "205", "0195d1a0-3242-7000-8000-0000000000f5", "Plan: labels"),
			"another-title":                       inputs(rAt, "205", rSpec, "Plan: other"),
		} {
			if xactEqual(t, lInputs, r, rXacts) {
				t.Errorf("%s: coverage inputs outside their own side's windows and bound ids must fail", name)
			}
		}
	})

	t.Run("keyless-rows-pair-one-to-one-by-their-own-columns", func(t *testing.T) {
		const table = "question_document_revisions"
		left := keyless(t, table, revision(lRevised, 1, "106"), revision(lRevised, 2, "107"))
		if !xactEqual(t, left, keyless(t, table, revision(rRevised, 1, "204"), revision(rRevised, 2, "205")), rXacts) {
			t.Fatal("keyless rows alike but for their transaction ids must pair one to one and bind")
		}
		if xactEqual(t, left, keyless(t, table, revision(rRevised, 1, "204"), revision(rRevised, 3, "205")), rXacts) {
			t.Fatal("a keyless row whose other columns match no row of the other side must fail")
		}
		tied := keyless(t, table, revision(lRevised, 1, "106"), revision(lRevised, 1, "107"))
		if xactEqual(t, tied, keyless(t, table, revision(rRevised, 1, "204"), revision(rRevised, 1, "205")), rXacts) {
			t.Fatal("keyless rows that differ only by their transaction ids tie and must fail")
		}
		wrong := keyless(t, table, revision(rRevised, 1, "204"), revision(rRevised, 2, "205"))
		other, err := identifierKeylessRowKey(revision(rRevised, 2, "208"))
		if err != nil {
			t.Fatal(err)
		}
		wrong[table][1].Key = other
		if xactEqual(t, left, wrong, rXacts) {
			t.Fatal("a keyless row keyed by a digest its own columns do not produce must fail")
		}
		stored, err := identifierSnapshotRowKey(nil, map[string]json.RawMessage{
			"artifact_id": json.RawMessage(`"` + rRevised + `"`), "weight": json.RawMessage(`2`), "xid": json.RawMessage(`"205"`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if want, err := identifierKeylessRowKey(revision(rRevised, 2, "205")); err != nil || stored != want {
			t.Fatalf("the snapshot keys a keyless row %q, want the digest the comparison recomputes from its image, %q (%v)", stored, want, err)
		}
	})

	t.Run("computed-builds-bind-to-each-stack's-built-commit", func(t *testing.T) {
		lBuild, rBuild, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
		side := func(win identifierTimeWindow, health, built, computed string) identifierObservedAnswer {
			a := answerOf(delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"issue_facts_computed": {{
				Key: "project_key=P", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"project_key": "P", "computed_rows": json.Number("3"), "computed_build": computed,
				}},
			}}}))
			a.BuildCommit, a.BuiltCommit = health, built
			return a
		}
		check := func(r identifierObservedAnswer) bool {
			return compare(side(lWin, lBuild, lBuild, lBuild), r, identifierComparisonConfig{}).Equal
		}
		if !check(side(rWin, rBuild, rBuild, rBuild)) {
			t.Fatal("each side's computed_build, its own stack's built commit, must bind")
		}
		if check(side(rWin, rBuild, rBuild, lBuild)) {
			t.Fatal("a computed_build equal to the other side's build must fail")
		}
		if check(side(rWin, rBuild, rBuild, other)) {
			t.Fatal("a computed_build of a third build must fail")
		}
		if check(side(rWin, rBuild, other, rBuild)) {
			t.Fatal("a health build that is not the commit the harness built must fail")
		}
		if check(side(rWin, rBuild, "", rBuild)) {
			t.Fatal("a side with no built commit must fail")
		}
	})

	t.Run("sequences-and-ids-bind-pairwise", func(t *testing.T) {
		const lComment, rComment = "0195d1a0-3242-7000-8000-0000000000f6", "0195d1a0-3242-7000-8000-0000000000f7"
		mark := func(comment, seq string) map[string]any {
			return map[string]any{"issue_key": "K-1", "artifact_id": nil, "comment_id": comment, "seq": json.Number(seq)}
		}
		marks := func(rSeq string, held ...[2]string) bool {
			binder := newIdentifierIDBinder()
			for _, p := range append([][2]string{{lComment, rComment}}, held...) {
				if err := binder.BindPair(p[0], p[1], "comments.id"); err != nil {
					t.Fatal(err)
				}
			}
			return equal(
				delta(lWin, 0, nil, map[string][]map[string]any{}, keyless(t, "comment_list_marks", mark(lComment, "5"))),
				delta(rWin, 0, nil, map[string][]map[string]any{}, keyless(t, "comment_list_marks", mark(rComment, rSeq))),
				identifierComparisonConfig{IDBinder: binder},
			)
		}
		if !marks("9") {
			t.Fatal("a comment list mark's seq must bind pairwise with the other side's")
		}
		if marks("9", [2]string{"5", "7"}) {
			t.Fatal("a mark's seq the binder pairs with another value must fail")
		}
		// A reply marks itself and the comment it answers in one list, so each side's window holds
		// two marks alike but for their comment ids and seqs.
		const lParent, rParent = "0195d1a0-3242-7000-8000-0000000000fa", "0195d1a0-3242-7000-8000-0000000000fb"
		replied := func(rMarks ...map[string]any) bool {
			binder := newIdentifierIDBinder()
			for _, p := range [][2]string{{lComment, rComment}, {lParent, rParent}} {
				if err := binder.BindPair(p[0], p[1], "comments.id"); err != nil {
					t.Fatal(err)
				}
			}
			return equal(
				delta(lWin, 0, nil, map[string][]map[string]any{}, keyless(t, "comment_list_marks", mark(lComment, "12"), mark(lParent, "14"))),
				delta(rWin, 0, nil, map[string][]map[string]any{}, keyless(t, "comment_list_marks", rMarks...)),
				identifierComparisonConfig{IDBinder: binder},
			)
		}
		if !replied(mark(rComment, "12"), mark(rParent, "14")) {
			t.Fatal("a reply's two marks must pair in the order of their own seqs and bind")
		}
		if !replied(mark(rParent, "19"), mark(rComment, "17")) {
			t.Fatal("two marks must pair in the order of their seqs, whatever order the rows are listed in")
		}
		if replied(mark(rComment, "14"), mark(rParent, "12")) {
			t.Fatal("marks whose seq order pairs each comment with the other side's other comment must fail at the comment ids")
		}
		if replied(mark(rComment, "12"), mark(rParent, "12")) {
			t.Fatal("two marks of one side that share a seq tie and must fail")
		}
		changes := func(lSeq, rSeq string, held ...[2]string) bool {
			row := func(win identifierTimeWindow, seq string) map[string][]r4TableRow {
				return map[string][]r4TableRow{"delivery_changes": {{Key: "seq=" + seq, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"seq": json.Number(seq), "at": win.Start.Add(time.Second).Format(time.RFC3339Nano), "kind": "settings",
				}}}}}
			}
			binder := newIdentifierIDBinder()
			for _, p := range held {
				if err := binder.BindPair(p[0], p[1], "delivery_changes.seq"); err != nil {
					t.Fatal(err)
				}
			}
			return equal(delta(lWin, 0, nil, map[string][]map[string]any{}, row(lWin, lSeq)), delta(rWin, 0, nil, map[string][]map[string]any{}, row(rWin, rSeq)), identifierComparisonConfig{IDBinder: binder})
		}
		if !changes("5", "9") {
			t.Fatal("a delivery change's seq must bind as its row's identity")
		}
		if changes("5", "9", [2]string{"5", "8"}) {
			t.Fatal("a delivery change's seq that does not pair must fail")
		}
	})

	t.Run("search-spec-fill-tokens-are-each-side's-cursor-token", func(t *testing.T) {
		const lToken, rToken = "0195d1a0-3242-7000-8000-0000000000f8", "0195d1a0-3242-7000-8000-0000000000f9"
		spec := func(win identifierTimeWindow, seq, token, cursor string) *identifierRequestEffectDelta {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"search_text_versions_spec": {{
				Key: "event_seq=" + seq + ",id=K-1", Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": "K-1", "event_seq": json.Number(seq), "spec_vector": "row", "spec_vector_bytes": nil, "fill_token": token,
				}},
			}}})
			d.FillTokens = map[string]string{"after": cursor}
			return d
		}
		check := func(r *identifierRequestEffectDelta) bool {
			return equal(spec(lWin, "5", lToken, lToken), r, identifierComparisonConfig{})
		}
		if !check(spec(rWin, "9", rToken, rToken)) {
			t.Fatal("spec rows each carrying its own side's cursor token must pair and bind")
		}
		if check(spec(rWin, "9", lToken, rToken)) {
			t.Fatal("a spec row carrying the other side's cursor token must fail")
		}
		if check(spec(rWin, "9", "0195d1a0-3242-7000-8000-0000000000fa", rToken)) {
			t.Fatal("a spec row whose token is not its side's cursor token must fail")
		}
		if check(spec(rWin, "9", rToken, "")) {
			t.Fatal("a spec row of a side whose cursor token was not read must fail")
		}
	})

	t.Run("read-holders-bind-to-each-side's-own-log", func(t *testing.T) {
		line := `time=2026-12-15T05:00:00.000Z level=INFO msg="` + identifierHeldLine + `" project=P streamSeq=77 delivery=1 handBack=1 delay=59s reason=setting run=r firstSeq=1 seq=3`
		if got := identifierReadHoldsOf(line + "\n"); !slices.Equal(got["P"], []identifierReadHold{{StreamSeq: 77, HandBack: 1}}) {
			t.Fatalf("the held line must name project P's holder 77, hand-back 1: %v", got)
		}
		cursor := func(holder, holds any) map[string]any {
			return map[string]any{"project": "P", "state_url": "https://legion.example/state", "read_holder": holder, "read_holds": holds}
		}
		side := func(win identifierTimeWindow, before, after map[string]any, prior, window []identifierReadHold) *identifierRequestEffectDelta {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"legion_event_cursors": {{
				Key: "project=P", Columns: map[string]any{"operation": "changed", "before": before, "after": after},
			}}})
			d.PriorReadHolds, d.ReadHolds = map[string][]identifierReadHold{"P": prior}, map[string][]identifierReadHold{"P": window}
			return d
		}
		none, held := cursor(nil, json.Number("0")), func(seq, back int) map[string]any {
			return cursor(json.Number(strconv.Itoa(seq)), json.Number(strconv.Itoa(back)))
		}
		left := side(lWin, none, held(41, 1), nil, []identifierReadHold{{StreamSeq: 41, HandBack: 1}})
		check := func(r *identifierRequestEffectDelta) bool { return equal(left, r, identifierComparisonConfig{}) }
		rLog := []identifierReadHold{{StreamSeq: 77, HandBack: 1}}
		if !check(side(rWin, none, held(77, 1), nil, rLog)) {
			t.Fatal("holders each side's own log names inside its window must bind")
		}
		if check(side(rWin, none, held(41, 1), nil, rLog)) {
			t.Fatal("a holder equal to the other side's, which its own log does not name, must fail")
		}
		if check(side(rWin, none, held(77, 2), nil, rLog)) {
			t.Fatal("a hand-back count its own log does not name must fail")
		}
		if check(side(rWin, none, held(77, 1), nil, nil)) {
			t.Fatal("a holder no line of its own log names must fail")
		}
		if check(side(rWin, none, held(77, 1), rLog, nil)) {
			t.Fatal("a holder its own log named only before the window must fail as one the window wrote")
		}
		if check(side(rWin, none, none, nil, rLog)) {
			t.Fatal("a row that holds a read on one side alone must fail")
		}
		found := side(lWin, held(30, 1), held(30, 1), []identifierReadHold{{StreamSeq: 30, HandBack: 1}}, nil)
		if !equal(found, side(rWin, held(60, 1), held(60, 1), []identifierReadHold{{StreamSeq: 60, HandBack: 1}}, nil), identifierComparisonConfig{}) {
			t.Fatal("holders each request found, named by its own log before the window, must bind")
		}
		if equal(found, side(rWin, held(60, 1), held(60, 1), nil, nil), identifierComparisonConfig{}) {
			t.Fatal("a holder the request found that its own log never named must fail")
		}
	})

	t.Run("request-digest-path-values-are-the-mux's", func(t *testing.T) {
		for _, tc := range []struct{ pattern, path string }{
			{"/api/v2/comments/{id}/body", "/api/v2/comments/abc%2Fdef/body"},
			{"/api/v1/issues/{key}/labels/{name}", "/api/v1/issues/K-1/labels/a%0Db"},
			{"/api/v1/files/{rest...}", "/api/v1/files/a/b%20c"},
			{"/api/v1/interests/{$}", "/api/v1/interests/"},
		} {
			var names []string
			for segment := range strings.SplitSeq(tc.pattern, "/") {
				if name := strings.TrimSuffix(strings.Trim(segment, "{}"), "..."); strings.HasPrefix(segment, "{") && name != "$" {
					names = append(names, name)
				}
			}
			var got []string
			mux := http.NewServeMux()
			mux.HandleFunc(tc.pattern, func(_ http.ResponseWriter, r *http.Request) {
				for _, name := range names {
					got = append(got, r.PathValue(name))
				}
			})
			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tc.path, nil))
			want, err := identifierPathValues(tc.pattern, tc.path)
			if err != nil || !slices.Equal(got, want) || len(got) != len(names) {
				t.Errorf("%s under %s: mux values %q, mirror %q (%v)", tc.path, tc.pattern, got, want, err)
			}
		}
		if _, err := identifierPathValues("/api/v2/comments/{id}/body", "/api/v2/comments"); err == nil {
			t.Fatal("a path shorter than its pattern must be refused")
		}
	})

	t.Run("request-digests-bind-to-each-side's-own-sent-request", func(t *testing.T) {
		const lID, rID, otherID = "0195d1a0-3242-7000-8000-0000000000f1", "0195d1a0-3242-7000-8000-0000000000f2", "0195d1a0-3242-7000-8000-0000000000f9"
		sent := func(id, bodyID string) identifierSentRequest {
			return identifierSentRequest{
				Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/body", Path: "/api/v2/comments/" + id + "/body",
				ContentType: "application/json", Body: []byte(fmt.Sprintf(`{"body":"text","comment":%q}`, bodyID)),
			}
		}
		digest := func(s identifierSentRequest) string {
			d, err := identifierRequestDigest(s)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		keyed := func(win identifierTimeWindow, s *identifierSentRequest, path, stored string) identifierObservedAnswer {
			a := answerOf(delta(win, 0, nil, map[string][]map[string]any{}, keyedRow(map[string]any{"method": http.MethodPut, "path": path, "request_digest": stored})))
			a.Sent = s
			return a
		}
		lSent := sent(lID, lID)
		check := func(rSent *identifierSentRequest, rStored string) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lID, rID, "comments.id"); err != nil {
				t.Fatal(err)
			}
			return compare(keyed(lWin, &lSent, lSent.Path, digest(lSent)), keyed(rWin, rSent, "/api/v2/comments/"+rID+"/body", rStored), identifierComparisonConfig{IDBinder: binder}).Equal
		}
		own := sent(rID, rID)
		if !check(&own, digest(own)) {
			t.Fatal("digests each of its own side's sent request must bind")
		}
		if check(&own, digest(lSent)) {
			t.Fatal("a right digest computed over the left request must fail")
		}
		other := sent(rID, otherID)
		if check(&other, digest(other)) {
			t.Fatal("a right request whose body carries an id the binder pairs with another value must fail")
		}
		if check(nil, digest(own)) {
			t.Fatal("a digest with no sent request kept must fail")
		}
		multipart := func(boundary string) identifierSentRequest {
			return identifierSentRequest{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/artifacts", Path: "/api/v1/issues/K-1/artifacts",
				ContentType: "multipart/form-data; boundary=" + boundary,
				Body:        []byte("--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nbytes\r\n--" + boundary + "--\r\n"),
			}
		}
		lPart, rPart := multipart("aaaaaaaa"), multipart("bbbbbbbb")
		if digest(lPart) != digest(rPart) {
			t.Fatal("a multipart boundary must be masked in the digest and dropped from its media type")
		}
		if res := compare(keyed(lWin, &lPart, lPart.Path, digest(lPart)), keyed(rWin, &rPart, rPart.Path, digest(rPart)), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("uploads of one file under other boundaries must bind: %v", res.Differences)
		}
		settle := func(lens string) identifierSentRequest {
			return identifierSentRequest{
				Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/nodes/{id}/settle", Path: "/api/v1/issues/K-1/nodes/dispatch:%2F%2Flens%2F" + lens + "/settle",
				ContentType: "application/json", Body: []byte("{}"),
			}
		}
		settled := func(rLens string) identifierComparisonResult {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lID, rID, "graph_nodes.id"); err != nil {
				t.Fatal(err)
			}
			l, r := settle(lID), settle(rLens)
			stored := func(lens string) string { return "/api/v1/issues/K-1/nodes/dispatch://lens/" + lens + "/settle" }
			return compare(keyed(lWin, &l, stored(lID), digest(l)), keyed(rWin, &r, stored(rLens), digest(r)), identifierComparisonConfig{IDBinder: binder})
		}
		if res := settled(rID); !res.Equal {
			t.Fatalf("digests of requests whose paths escape a ref's slashes around a bound id pair must bind: %v", res.Differences)
		}
		if res := settled(otherID); res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool {
			return strings.Contains(d, "request_digest: the paths or queries differ outside the pairs the binder holds")
		}) {
			t.Fatalf("an escaped path naming an id no pair binds must fail its digest as a path outside the bound pairs: %v", res.Differences)
		}
	})

	t.Run("stored-etags-bind-to-each-side's-own-stored-answer", func(t *testing.T) {
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000a5", "0195d1a0-3242-7000-8000-0000000000a6"
		body := func(id string) []byte { return []byte(fmt.Sprintf(`{"id":%q}`+"\n", id)) }
		keyed := func(win identifierTimeWindow, tag string, stored []byte) identifierObservedAnswer {
			return answerOf(delta(win, 0, nil, map[string][]map[string]any{}, keyedRow(map[string]any{
				"headers": map[string]any{"Etag": []any{tag}}, "response": identifierEffectPayload(stored),
			})))
		}
		cfg := func() identifierComparisonConfig {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(lID, rID, "comments.id"); err != nil {
				t.Fatal(err)
			}
			return identifierComparisonConfig{IDBinder: binder, DeriveETag: func(l, r identifierObservedAnswer) (string, string, string) {
				return computeBodyETag(l.Body), computeBodyETag(r.Body), "sha256 of each side's own body"
			}}
		}
		w := keyed(lWin, computeBodyETag(body(lID)), body(lID))
		if res := compare(w, keyed(rWin, computeBodyETag(body(rID)), body(rID)), cfg()); !res.Equal {
			t.Fatalf("stored ETags each of its own stored answer must bind: %v", res.Differences)
		}
		if compare(w, keyed(rWin, computeBodyETag(body(lID)), body(rID)), cfg()).Equal {
			t.Fatal("a right stored ETag computed over the left answer must fail")
		}
	})

	t.Run("copied-times-bind-to-each-side's-own-source-row", func(t *testing.T) {
		lSrc, rSrc := lWin.Start.Add(-48*time.Hour), rWin.Start.Add(-47*time.Hour)
		at := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
		declare := func(l, r time.Time, preexisting bool) identifierComparisonConfig {
			return identifierComparisonConfig{TimestampPaths: map[string]identifierTimestampBinding{
				"source:projects.created_at": {SourceColumn: "projects.created_at", LeftExpected: l, RightExpected: r, Preexisting: preexisting},
			}}
		}
		places := map[string]func(win identifierTimeWindow, id int, src time.Time) *identifierRequestEffectDelta{
			"notification-payload": func(win identifierTimeWindow, _ int, src time.Time) *identifierRequestEffectDelta {
				nested, _ := json.Marshal(map[string]string{"created_at": at(src)})
				data, _ := json.Marshal(map[string]string{"event_id": "dispatch-1", "payload": string(nested)})
				return delta(win, 0, nil, map[string][]map[string]any{"nats": {message(1, string(data))}}, nil)
			},
			"events-row": func(win identifierTimeWindow, id int, src time.Time) *identifierRequestEffectDelta {
				return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"events": {{
					Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{"operation": "added", "after": map[string]any{
						"id": json.Number(strconv.Itoa(id)), "type": "project.updated", "payload": map[string]any{"created_at": at(src)},
					}},
				}}})
			},
			"graph-tuples-row": func(win identifierTimeWindow, id int, src time.Time) *identifierRequestEffectDelta {
				return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"graph_tuples": {{
					Key: fmt.Sprintf("seq=%d", id), Columns: map[string]any{"operation": "added", "after": map[string]any{
						"seq": json.Number(strconv.Itoa(id)), "from_kind": "document", "from_id": "D", "kind": "state",
						"to_kind": "value", "to_id": "gone", "at": at(src), "source_event": json.Number("0"),
					}},
				}}})
			},
		}
		for name, place := range places {
			w := place(lWin, 5, lSrc)
			if !equal(w, place(rWin, 9, rSrc), declare(lSrc, rSrc, true)) {
				t.Errorf("%s: a time each side copied from its own source row must bind", name)
			}
			for wrong, tc := range map[string]struct {
				right time.Time
				cfg   identifierComparisonConfig
			}{
				"declared-from-the-other-side":    {rSrc, declare(lSrc, lSrc, true)},
				"another-row's-time":              {rSrc.Add(time.Millisecond), declare(lSrc, rSrc, true)},
				"declared-from-another-row":       {rSrc, declare(lSrc, rSrc.Add(time.Millisecond), true)},
				"declared-as-written-by-the-case": {rSrc, declare(lSrc, rSrc, false)},
				"undeclared":                      {rSrc, identifierComparisonConfig{}},
			} {
				if equal(w, place(rWin, 9, tc.right), tc.cfg) {
					t.Errorf("%s: %s must fail", name, wrong)
				}
			}
		}
	})

	t.Run("a-node-before-image-binds-its-source-event-through-the-seed-pair", func(t *testing.T) {
		node := func(win identifierTimeWindow, source int) *identifierRequestEffectDelta {
			image := func(state string) map[string]any {
				return map[string]any{"kind": "document", "id": "D", "state": state, "source_event": json.Number(strconv.Itoa(source))}
			}
			return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"graph_nodes": {{
				Key: "kind=document,id=D", Columns: map[string]any{"operation": "changed", "before": image("live"), "after": image("gone")},
			}}})
		}
		check := func(pair [2]string) bool {
			binder := newIdentifierIDBinder()
			if err := binder.BindPair(pair[0], pair[1], "events.id"); err != nil {
				t.Fatal(err)
			}
			return equal(node(lWin, 362), node(rWin, 490), identifierComparisonConfig{IDBinder: binder})
		}
		if !check([2]string{"362", "490"}) {
			t.Fatal("a before image's source_event must bind through the seed pair of each side's own event")
		}
		if check([2]string{"362", "491"}) {
			t.Fatal("a source_event the seed pair names with another event must fail")
		}
	})

	t.Run("a-stored-read-through-binds-as-the-restore-found-it", func(t *testing.T) {
		lStored, rStored := lWin.Start.Add(-time.Hour), rWin.Start.Add(-2*time.Hour)
		keyed := func(win identifierTimeWindow, at time.Time) *identifierRequestEffectDelta {
			body := fmt.Sprintf(`{"read_through":%q}`+"\n", at.Format(time.RFC3339Nano))
			return delta(win, 0, nil, map[string][]map[string]any{}, keyedRow(map[string]any{"response": identifierEffectPayload([]byte(body))}))
		}
		declared := func(right time.Time, preexisting bool) identifierComparisonConfig {
			return identifierComparisonConfig{TimestampPaths: map[string]identifierTimestampBinding{
				"$.read_through": {SourceColumn: "user_threads.read_through", LeftExpected: lStored, RightExpected: right, Preexisting: preexisting},
			}}
		}
		w := keyed(lWin, lStored)
		if !equal(w, keyed(rWin, rStored), declared(rStored, true)) {
			t.Fatal("a stored read_through each side's own thread held must bind")
		}
		if equal(w, keyed(rWin, rStored), declared(lStored, true)) {
			t.Fatal("a read_through declared from the other side's thread must fail")
		}
		if equal(w, keyed(rWin, rStored.Add(time.Minute)), declared(rStored, true)) {
			t.Fatal("a stored read_through holding another thread's time must fail")
		}
		if equal(w, keyed(rWin, rStored), declared(rStored, false)) {
			t.Fatal("a read_through found before the window but not declared found must fail")
		}
	})

	t.Run("blob-sdk-invocation-ids-bind-one-operation-to-one", func(t *testing.T) {
		const (
			secret   = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
			emptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
			idA      = "6f1c3a4e-6d2b-4f6e-9a1d-3c2b1a0f9e8d"
			idB      = "0a9b8c7d-6e5f-4a3b-8c2d-1e0f9a8b7c6d"
			idC      = "1b2c3d4e-5f60-4718-9a2b-3c4d5e6f7081"
			idD      = "2c3d4e5f-6071-4829-8b3c-4d5e6f708192"
			lDate    = "20130524T000000Z"
			rDate    = "20130524T000001Z"
		)
		mac := func(key []byte, data string) []byte {
			h := hmac.New(sha256.New, key)
			_, _ = h.Write([]byte(data))
			return h.Sum(nil)
		}
		// signed is a blob GET signed under secret at date, carrying an invocation id and an attempt
		// number, its signature covering the invocation id unless bare.
		signed := func(date, id, attempt string, bare bool) map[string]any {
			names := []string{"amz-sdk-invocation-id", "amz-sdk-request", "host", "x-amz-content-sha256", "x-amz-date"}
			if bare {
				names = names[1:]
			}
			values := map[string]string{
				"amz-sdk-invocation-id": id, "amz-sdk-request": "attempt=" + attempt + "; max=3", "host": "blob.test",
				"x-amz-content-sha256": emptySHA, "x-amz-date": date,
			}
			var canonical strings.Builder
			for _, name := range names {
				canonical.WriteString(name + ":" + values[name] + "\n")
			}
			signedHeaders := strings.Join(names, ";")
			scope := date[:8] + "/us-east-1/s3/aws4_request"
			sum := sha256.Sum256([]byte(strings.Join([]string{http.MethodGet, "/bucket/object", "", canonical.String(), signedHeaders, emptySHA}, "\n")))
			key := []byte("AWS4" + secret)
			for part := range strings.SplitSeq(scope, "/") {
				key = mac(key, part)
			}
			signature := hex.EncodeToString(mac(key, "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+hex.EncodeToString(sum[:])))
			return call(http.MethodGet, "blob.test", "/bucket/object", header(
				"Authorization", "AWS4-HMAC-SHA256 Credential=IDREFTESTKEYID/"+scope+", SignedHeaders="+signedHeaders+", Signature="+signature,
				"Amz-Sdk-Invocation-Id", id, "Amz-Sdk-Request", values["amz-sdk-request"],
				"X-Amz-Content-Sha256", emptySHA, "X-Amz-Date", date,
			))
		}
		day := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
		lDay := identifierTimeWindow{Start: day, End: day.Add(500 * time.Millisecond)}
		rDay := identifierTimeWindow{Start: day.Add(time.Second), End: day.Add(1500 * time.Millisecond)}
		cfg := identifierComparisonConfig{Effects: identifierEffectConfig{S3Secret: secret}}
		blobs := func(win identifierTimeWindow, calls ...map[string]any) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{"blob": calls}, nil)
		}
		if !equal(blobs(lDay, signed(lDate, idA, "1", false)), blobs(rDay, signed(rDate, idB, "1", false)), cfg) {
			t.Fatal("one operation's signed invocation id on each side must bind")
		}
		if !equal(blobs(lDay, signed(lDate, idA, "1", false), signed(lDate, idA, "2", false)), blobs(rDay, signed(rDate, idB, "1", false), signed(rDate, idB, "2", false)), cfg) {
			t.Fatal("the attempts of one operation share one id and bind as one pair")
		}
		for name, tc := range map[string]struct{ l, r []map[string]any }{
			"two-right-operations-share-one-id": {
				[]map[string]any{signed(lDate, idA, "1", false), signed(lDate, idC, "1", false)},
				[]map[string]any{signed(rDate, idB, "1", false), signed(rDate, idB, "1", false)},
			},
			"two-left-operations-share-one-id": {
				[]map[string]any{signed(lDate, idA, "1", false), signed(lDate, idA, "1", false)},
				[]map[string]any{signed(rDate, idB, "1", false), signed(rDate, idD, "1", false)},
			},
			"a-malformed-id":              {[]map[string]any{signed(lDate, idA, "1", false)}, []map[string]any{signed(rDate, "not-a-uuid", "1", false)}},
			"an-id-outside-the-signature": {[]map[string]any{signed(lDate, idA, "1", false)}, []map[string]any{signed(rDate, idB, "1", true)}},
			"a-retry-whose-attempt-is-lost": {
				[]map[string]any{signed(lDate, idA, "1", false), signed(lDate, idA, "3", false)},
				[]map[string]any{signed(rDate, idB, "1", false), signed(rDate, idB, "3", false)},
			},
		} {
			if equal(blobs(lDay, tc.l...), blobs(rDay, tc.r...), cfg) {
				t.Errorf("%s: the invocation ids must fail", name)
			}
		}
	})

	t.Run("envelope-draws-bind-with-their-delivered-event-id", func(t *testing.T) {
		draw := func(digit string) string { return strings.Repeat(digit, 32) }
		lEvent, rEvent, lSource, rSource, lTrace, rTrace := draw("1"), draw("2"), draw("3"), draw("4"), draw("5"), draw("6")
		const subject = "notifications.agent.session.s"
		envelope := func(event, source, trace string) string {
			raw, _ := json.Marshal(map[string]string{"event_id": event, "source_event_id": source, "trace_id": trace, "topic": "session.s"})
			return string(raw)
		}
		side := func(win identifierTimeWindow, event, source, trace string, copies int) *identifierRequestEffectDelta {
			var calls []map[string]any
			for i := range copies {
				calls = append(calls, note(int64(i+1), subject, envelope(event, source, trace), nil))
			}
			return delta(win, 0, nil, map[string][]map[string]any{"nats": calls}, nil)
		}
		check := func(source string, l, r *identifierRequestEffectDelta) bool {
			binder := newIdentifierIDBinder()
			if source != "" {
				if err := binder.BindPair(lEvent, rEvent, source); err != nil {
					t.Fatal(err)
				}
			}
			return equal(l, r, identifierComparisonConfig{IDBinder: binder})
		}
		const delivered = "message_deliveries.envelope_id"
		w := side(lWin, lEvent, lSource, lTrace, 1)
		if !check(delivered, w, side(rWin, rEvent, rSource, rTrace, 1)) {
			t.Fatal("draws of envelopes whose event ids bind from each side's delivery row must bind")
		}
		if check("asks.id", w, side(rWin, rEvent, rSource, rTrace, 1)) {
			t.Fatal("an event id bound from no delivery row must bind no draw")
		}
		if check("", w, side(rWin, rEvent, rSource, rTrace, 1)) {
			t.Fatal("an unbound event id must bind no draw")
		}
		if check(delivered, w, side(rWin, rEvent, rSource, rTrace[:31], 1)) {
			t.Fatal("a draw that is not id.New's form must fail")
		}
		if check(delivered, side(lWin, lEvent, lSource, lTrace, 2), side(rWin, rEvent, rSource, rTrace, 2)) {
			t.Fatal("a draw a second call of its side holds must fail")
		}
	})

	t.Run("keyed-wake-ids-bind-with-their-bound-dedupe-key", func(t *testing.T) {
		const session = "0195d1a0-3242-7000-8000-00000000a2f1"
		const wake, projectWake, agent = "notifications.legion.wake", "notifications.legion.P.wake", "notifications.agent.session." + session
		draw := func(digit string) string { return strings.Repeat(digit, 32) }
		lTrace, rTrace := draw("5"), draw("6")
		key := func(event int) string { return fmt.Sprintf("legion.wake.agent.%s.dispatch-%d", session, event) }
		type stored struct {
			subject, msgID string
			envelope       map[string]string
		}
		report := func(dedupe, trace string) stored {
			event := identifierKeyedEventID(dedupe)
			return stored{wake, dedupe, map[string]string{"event_id": event, "source": "envoy", "source_event_id": event, "dedupe_key": dedupe, "topic": wake, "trace_id": trace}}
		}
		with := func(s stored, member, value string) stored {
			s.envelope = maps.Clone(s.envelope)
			s.envelope[member] = value
			return s
		}
		on := func(s stored, subject string) stored {
			s = with(s, "topic", subject)
			s.subject = subject
			return s
		}
		projectCopy := func(s stored) stored {
			s = on(s, projectWake)
			s.msgID += ":" + projectWake
			return s
		}
		// The outbox's copy of the event the wake reports, its payload carrying trace.
		outbox := func(event, trace string) stored {
			id := "dispatch-" + event
			return stored{"notifications.dispatch.issue.K-1.ask.follower_added", id, map[string]string{
				"event_id": id, "source": "dispatch", "source_event_id": event, "dedupe_key": id,
				"topic": "dispatch.issue.K-1.ask.follower_added", "trace_id": id, "payload": "trace " + trace,
			}}
		}
		side := func(win identifierTimeWindow, copies ...stored) *identifierRequestEffectDelta {
			var calls []map[string]any
			for i, s := range copies {
				data, err := json.Marshal(s.envelope)
				if err != nil {
					t.Fatal(err)
				}
				calls = append(calls, note(int64(i+1), s.subject, string(data), header("Nats-Msg-Id", s.msgID)))
			}
			return delta(win, 0, nil, map[string][]map[string]any{"nats": calls}, nil)
		}
		compareIn := func(mode identifierComparisonMode, l, r *identifierRequestEffectDelta, events ...[2]string) identifierComparisonResult {
			binder := newIdentifierIDBinder()
			for _, pair := range events {
				if err := binder.BindPair(pair[0], pair[1], "events.id"); err != nil {
					t.Fatal(err)
				}
			}
			return compareIdentifierAnswersUnrecorded(answerOf(l), answerOf(r), identifierComparisonConfig{Mode: mode, IDBinder: binder})
		}
		boundBy := func(res identifierComparisonResult, path, source string) bool {
			return slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool { return b.Path == path && b.Source == source })
		}
		const at = "effect:nats-calls[0].data.json."
		eventIDs := [2]string{"111", "101"}
		l := side(lWin, report(key(111), lTrace))
		r := side(rWin, report(key(101), rTrace))
		if res := compareIn(compareBToH, l, r, eventIDs); !res.Equal || !boundBy(res, at+"event_id", "wake event_id keyed from its bound dedupe_key") ||
			!boundBy(res, at+"trace_id", "trace_id drawn with keyed wake "+identifierKeyedEventID(key(111))) {
			t.Fatalf("a B and an H wake report whose dedupe keys bind must bind its keyed event id and its trace draw: %v", res.Differences)
		}
		shared := func(win identifierTimeWindow, event int, trace string) *identifierRequestEffectDelta {
			return side(win, report(key(event), trace), projectCopy(report(key(event), trace)))
		}
		if res := compareIn(compareBToH, shared(lWin, 111, lTrace), shared(rWin, 101, rTrace), eventIDs); !res.Equal {
			t.Fatalf("a report's shared copy and its project copy, holding one event id and one trace id, must bind as one report: %v", res.Differences)
		}
		anotherKeyed := identifierKeyedEventID(key(102))
		wForm := draw("a")
		for name, c := range map[string]struct {
			mode    identifierComparisonMode
			l, r    *identifierRequestEffectDelta
			events  [][2]string
			members []string
		}{
			"an-event-id-keyed-from-another-key": {compareBToH, l, side(rWin, with(with(report(key(101), rTrace), "event_id", anotherKeyed), "source_event_id", anotherKeyed)),
				[][2]string{eventIDs}, []string{"event_id"}},
			"a-dedupe-key-naming-an-unbound-event": {compareBToH, l, side(rWin, report(key(102), rTrace)), [][2]string{eventIDs}, []string{"dedupe_key", "event_id"}},
			"a-source-event-id-not-its-event-id": {compareBToH, l, side(rWin, with(report(key(101), rTrace), "source_event_id", draw("7"))),
				[][2]string{eventIDs}, []string{"event_id"}},
			"a-trace-id-the-outbox's-copy-also-holds": {compareBToH, side(lWin, report(key(111), lTrace), outbox("111", lTrace)),
				side(rWin, report(key(101), rTrace), outbox("101", rTrace)), [][2]string{eventIDs}, []string{"trace_id"}},
			"a-trace-id-a-report-of-another-event-also-holds": {compareBToH, side(lWin, report(key(111), lTrace), report(key(112), lTrace)),
				side(rWin, report(key(101), rTrace), report(key(102), rTrace)), [][2]string{eventIDs, {"112", "102"}}, []string{"trace_id"}},
			"a-trace-id-not-of-id.New's-form": {compareBToH, l, side(rWin, report(key(101), rTrace[:31])), [][2]string{eventIDs}, []string{"trace_id"}},
			"a-w-to-b-comparison":             {compareWToB, l, r, [][2]string{eventIDs}, []string{"event_id", "trace_id"}},
			"a-w-to-h-comparison":             {compareWToH, l, r, [][2]string{eventIDs}, []string{"event_id", "trace_id"}},
			"w's-own-form-of-wake": {compareWToB, side(lWin, stored{wake, "legion.wake." + wForm, map[string]string{
				"event_id": wForm, "source": "envoy", "source_event_id": wForm, "dedupe_key": "legion.wake." + wForm, "topic": wake, "trace_id": lTrace,
			}}), r, [][2]string{eventIDs}, []string{"event_id", "trace_id"}},
			"fresh-wake-keys": {compareBToH, side(lWin, report("legion.wake."+draw("b"), lTrace)), side(rWin, report("legion.wake."+draw("c"), rTrace)),
				[][2]string{eventIDs}, []string{"dedupe_key", "event_id"}},
			"an-agent-subject": {compareBToH, side(lWin, on(report(key(111), lTrace), agent)), side(rWin, on(report(key(101), rTrace), agent)),
				[][2]string{eventIDs}, []string{"event_id", "trace_id"}},
		} {
			res := compareIn(c.mode, c.l, c.r, c.events...)
			for _, member := range c.members {
				if res.Equal || !located(res, at+member) {
					t.Errorf("%s: the wake's %s must stay a difference: %v", name, member, res.Differences)
				}
			}
		}
	})

	t.Run("alike-nodes-pair-in-the-order-of-the-tuples-naming-them", func(t *testing.T) {
		// The ids' own order disagrees with the order the tuples state the nodes in.
		const u1, u2 = "0195d1a0-3242-7000-8000-00000000a0a2", "0195d1a0-3242-7000-8000-00000000a0a1"
		const v1, v2 = "0195d1a0-3242-7000-8000-00000000b0b9", "0195d1a0-3242-7000-8000-00000000b0b1"
		type naming struct {
			seq         int
			kind, block string
		}
		side := func(win identifierTimeWindow, blocks []string, tuples ...naming) *identifierRequestEffectDelta {
			at := win.Start.Add(time.Second).Format(time.RFC3339Nano)
			rows := map[string][]r4TableRow{}
			for _, block := range blocks {
				rows["graph_nodes"] = append(rows["graph_nodes"], r4TableRow{Key: "kind=block,id=D#" + block, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"kind": "block", "id": "D#" + block, "supertag": "paragraph", "visibility": "visible", "state": "live",
					"attributes": map[string]any{}, "made_at": at, "made_by": map[string]any{}, "source_event": json.Number("0"),
				}}})
			}
			for _, n := range tuples {
				rows["graph_tuples"] = append(rows["graph_tuples"], r4TableRow{Key: fmt.Sprintf("seq=%d", n.seq), Columns: map[string]any{"operation": "added", "after": map[string]any{
					"seq": json.Number(strconv.Itoa(n.seq)), "from_kind": "block", "from_id": "D#" + n.block, "kind": n.kind,
					"to_kind": "document", "to_id": "D", "at": at, "who": map[string]any{}, "source_event": json.Number("0"),
				}}})
			}
			return delta(win, 0, nil, map[string][]map[string]any{}, rows)
		}
		w := answerOf(side(lWin, []string{u1, u2}, naming{1, "in_document", u1}, naming{2, "in_document", u2}, naming{3, "state", u1}, naming{4, "state", u2}))
		if res := compare(w, answerOf(side(rWin, []string{v1, v2}, naming{11, "in_document", v1}, naming{12, "in_document", v2}, naming{13, "state", v1}, naming{14, "state", v2})), identifierComparisonConfig{}); !res.Equal {
			t.Fatalf("alike nodes must pair in the order of the tuples naming them: %v", res.Differences)
		}
		swapped := compare(w, answerOf(side(rWin, []string{v1, v2}, naming{11, "in_document", v1}, naming{12, "in_document", v2}, naming{13, "state", v2}, naming{14, "state", v1})), identifierComparisonConfig{})
		if swapped.Equal || !located(swapped, "table:graph_tuples[seq=3].after.from_id") {
			t.Fatalf("a tuple naming the other alike node must fail at its reference: %v", swapped.Differences)
		}
		if res := compare(w, answerOf(side(rWin, []string{v1, v2}, naming{11, "in_document", v1}, naming{13, "state", v1})), identifierComparisonConfig{}); res.Equal || !rowUnpaired(res, "graph_nodes") {
			t.Fatalf("a node no tuple names must leave its alike group unpaired: %v", res.Differences)
		}
		tie := side(rWin, []string{v1, v2}, naming{11, "in_document", v1}, naming{12, "in_document", v2}, naming{13, "state", v1}, naming{14, "state", v2})
		first := tie.Tables["graph_tuples"][0].Columns["after"].(map[string]any)
		first["to_kind"], first["to_id"] = "block", "D#"+v2
		if res := compare(w, answerOf(tie), identifierComparisonConfig{}); res.Equal || !rowUnpaired(res, "graph_nodes") {
			t.Fatalf("two alike nodes whose least naming tuple is one tuple must stay unpaired: %v", res.Differences)
		}
	})

	t.Run("a-case's-r4-table-permissions-reach-its-window-rows", func(t *testing.T) {
		window := func(win identifierTimeWindow, text string) r4Observation {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"hub_verdicts": {{
				Key: "id=1", Columns: map[string]any{
					"operation": "changed",
					"before":    map[string]any{"id": json.Number("1"), "last_error": "old"},
					"after":     map[string]any{"id": json.Number("1"), "last_error": text},
				},
			}}})
			return r4Observation{Answers: map[string]identifierObservedAnswer{"window:claim": {
				Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win, RequestEffects: d,
			}}}
		}
		lineFeed := func(table string) r4TablePermission {
			return r4TablePermission{RuleID: "R4/lone-cr-as-lf", Location: r4TableLocation(table, "id=1", "after.last_error"), Check: func(l, r any) error {
				if ls, _ := l.(string); r4StringLoneCRToLF(ls) == r {
					return nil
				}
				return fmt.Errorf("H's value is not B's with each lone CR written as LF")
			}}
		}
		b, h := window(lWin, "a\rb"), window(rWin, "a\nb")
		if res := compareR4BToH(b, h, r4ComparisonConfig{TablePermissions: []r4TablePermission{lineFeed("hub_verdicts")}}); !res.Equal {
			t.Fatalf("a window row's change the case's table permission names must pass: %v", res.Differences)
		}
		if compareR4BToH(b, h, r4ComparisonConfig{}).Equal {
			t.Fatal("the same change with no permission must fail")
		}
		if compareR4BToH(b, h, r4ComparisonConfig{TablePermissions: []r4TablePermission{lineFeed("claims")}}).Equal {
			t.Fatal("a permission of another table must not cover it")
		}
	})

	t.Run("a-stored-answer's-top-level-error-takes-its-transform-in-the-encoder's-spelling", func(t *testing.T) {
		const slot, key = "HOLDA\rHOLDB", "login=agent-token,idempotency_key=k"
		rawPath := "answer:window:claim:table:request_keys[" + key + "].after.response.raw"
		words := func(l, r any) error {
			ls, _ := l.(string)
			want, err := computeR4Expected(r4PermittedTransform{Kind: r4TransformWholeIdentifier, Slot: slot}, ls)
			if err != nil {
				return err
			}
			if rs, _ := r.(string); rs == ls || rs != want {
				return fmt.Errorf("H's error is not B's with the holder written as words")
			}
			return nil
		}
		window := func(win identifierTimeWindow, body string) r4Observation {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"request_keys": {{
				Key: key, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"login": "agent-token", "idempotency_key": "k", "response": identifierEffectPayload([]byte(body)),
				}},
			}}})
			return r4Observation{Answers: map[string]identifierObservedAnswer{"window:claim": {Window: win, RequestEffects: d}}}
		}
		at := func(path string) r4Location {
			location := r4TableLocation("request_keys", key, path)
			location.Answer = "window:claim"
			return location
		}
		member := r4PermittedTransform{RuleID: "R4/holder", Location: at("after.response.json.error"), Kind: r4TransformWholeIdentifier, Slot: slot}
		raw := r4TablePermission{RuleID: "R4/holder-stored", Location: at("after.response.raw"), Member: "error", Check: words}
		compareStored := func(bBody, hBody string, perms ...r4TablePermission) identifierComparisonResult {
			return compareR4BToH(window(lWin, bBody), window(rWin, hBody), r4ComparisonConfig{Permitted: []r4PermittedTransform{member}, TablePermissions: perms})
		}
		bBody := `{"code":"ISSUE_CLAIMED","error":"session HOLDA\rHOLDB holds the claim"}` + "\n"
		hBody := `{"code":"ISSUE_CLAIMED","error":"session ` + r4LoneCRWords + ` holds the claim"}` + "\n"
		if res := compareStored(bBody, hBody, raw); !res.Equal {
			t.Fatalf("H's stored bytes that are B's with only the error transformed must pass: %v", res.Differences)
		}
		// The raw comparison takes a substitution only in the spelling Go's encoder gives by default,
		// which escapes < and > as the server's WriteJSON does.
		escaped := func(s string) string { return `{"error":"\u003c` + s + `\u003e"}` }
		if res := compareStored(escaped(`HOLDA\rHOLDB`), escaped(r4LoneCRWords), raw); !res.Equal {
			t.Fatalf("an error in the encoder's escaping on both sides must pass: %v", res.Differences)
		}
		if res := compareStored(bBody, hBody); res.Equal || !located(res, rawPath) {
			t.Fatalf("the stored bytes with no permission of their own must fail there: %v", res.Differences)
		}
		for name, pair := range map[string][2]string{
			"unescaped-on-both":               {`{"error":"<HOLDA\rHOLDB>"}`, `{"error":"<` + r4LoneCRWords + `>"}`},
			"escaped-otherwise":               {escaped(`HOLDA\rHOLDB`), `{"error":"<` + r4LoneCRWords + `>"}`},
			"another-member-changed":          {bBody, `{"code":"CLAIM_CONTENDED","error":"session ` + r4LoneCRWords + ` holds the claim"}` + "\n"},
			"members-reordered":               {bBody, `{"error":"session ` + r4LoneCRWords + ` holds the claim","code":"ISSUE_CLAIMED"}` + "\n"},
			"member-held-twice":               {`{"error":"HOLDA\rHOLDB","detail":{"error":"HOLDA\rHOLDB"}}`, `{"error":"` + r4LoneCRWords + `","detail":{"error":"HOLDA\rHOLDB"}}`},
			"member-name-repeated":            {`{"error":"HOLDA\rHOLDB","error":"HOLDA\rHOLDB"}`, `{"error":"HOLDA\rHOLDB","error":"` + r4LoneCRWords + `"}`},
			"member-name-repeated-both-taken": {`{"error":"HOLDA\rHOLDB","error":"HOLDA\rHOLDB"}`, `{"error":"` + r4LoneCRWords + `","error":"` + r4LoneCRWords + `"}`},
			"slot-absent-on-B":                {`{"error":"session HOLDA holds the claim"}`, `{"error":"session ` + r4LoneCRWords + ` holds the claim"}`},
			"not-a-json-text":                 {"session HOLDA\rHOLDB holds the claim", "session " + r4LoneCRWords + " holds the claim"},
		} {
			if res := compareStored(pair[0], pair[1], raw); res.Equal || !located(res, rawPath) {
				t.Errorf("%s: the stored bytes must fail there: %v", name, res.Differences)
			}
		}
	})

	t.Run("a-stored-answer's-member-takes-its-transform-and-the-rest-its-bindings", func(t *testing.T) {
		const key = "idempotency_key=k,login=ada"
		const lID, rID = "0195d1a0-3242-7000-8000-0000000000f8", "0195d1a0-3242-7000-8000-0000000000f9"
		rawPath := "answer:window:create:table:request_keys[" + key + "].after.response.raw"
		stamp := func(win identifierTimeWindow) string {
			return win.Start.Add(time.Second).UTC().Format(time.RFC3339Nano)
		}
		answer := func(id string, win identifierTimeWindow, session, title, extra string) string {
			return `{"id":"` + id + `","created_at":"` + stamp(win) + `","excluded":[{"session_id":"` + session + `","title":"` + title + `"}]` + extra + `}` + "\n"
		}
		window := func(win identifierTimeWindow, body string) r4Observation {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"request_keys": {{
				Key: key, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"login": "ada", "idempotency_key": "k", "response": identifierEffectPayload([]byte(body)),
				}},
			}}})
			return r4Observation{Answers: map[string]identifierObservedAnswer{"window:create": {Window: win, RequestEffects: d}}}
		}
		at := func(path string) r4Location {
			location := r4TableLocation("request_keys", key, path)
			location.Answer = "window:create"
			return location
		}
		lineFeeds := func(l, r any) error {
			ls, _ := l.(string)
			if rs, _ := r.(string); rs == ls || rs != r4StringLoneCRToLF(ls) {
				return fmt.Errorf("H's string is not B's with each lone CR written as LF")
			}
			return nil
		}
		compareStored := func(b, h r4Observation, bindIDs bool) identifierComparisonResult {
			binder := newIdentifierIDBinder()
			if bindIDs {
				if err := binder.BindPair(lID, rID, "broadcasts.id"); err != nil {
					t.Fatal(err)
				}
			}
			return compareR4BToH(b, h, r4ComparisonConfig{
				IDBinder:         binder,
				Permitted:        []r4PermittedTransform{{RuleID: "R4/title", Location: at("after.response.json.excluded[0].title"), Kind: r4TransformLoneCRToLF}},
				TablePermissions: []r4TablePermission{{RuleID: "R4/title-stored", Location: at("after.response.raw"), Member: "excluded[0].title", Check: lineFeeds}},
			})
		}
		b := window(lWin, answer(lID, lWin, "s1", `R4A\rR4B`, ""))
		h := window(rWin, answer(rID, rWin, "s1", `R4A\nR4B`, ""))
		res := compareStored(b, h, true)
		if !res.Equal || !slices.ContainsFunc(res.Bindings, func(r identifierBindingRecord) bool { return r.Kind == "r4-stored-member" }) {
			t.Fatalf("a stored answer whose ids and times bind and whose member takes its transform must pass: %v", res.Differences)
		}
		if res := compareStored(b, h, false); res.Equal || !located(res, rawPath) {
			t.Fatalf("a stored answer holding an unbound generated id beside its member must fail at its bytes: %v", res.Differences)
		}
		for name, pair := range map[string][2]r4Observation{
			"member-changed-otherwise": {b, window(rWin, answer(rID, rWin, "s1", `R4A\nR4BX`, ""))},
			"member-unchanged":         {b, window(rWin, answer(rID, rWin, "s1", `R4A\rR4B`, ""))},
			"a-sibling-member-changed": {b, window(rWin, answer(rID, rWin, "s2", `R4A\nR4B`, ""))},
			"member-held-twice": {window(lWin, answer(lID, lWin, "s1", `R4A\rR4B`, `,"title":"R4A\rR4B"`)),
				window(rWin, answer(rID, rWin, "s1", `R4A\nR4B`, `,"title":"R4A\rR4B"`))},
			"path-absent-on-B": {window(lWin, `{"id":"`+lID+`","excluded":[]}`), window(rWin, `{"id":"`+rID+`","excluded":[]}`)},
		} {
			if res := compareStored(pair[0], pair[1], true); res.Equal || !located(res, rawPath) {
				t.Errorf("%s: the stored answer must fail at its bytes: %v", name, res.Differences)
			}
		}
	})

	t.Run("a-permitted-json-text-column-is-held-to-its-permission", func(t *testing.T) {
		const key = "id=true"
		layout := func(separator string) string {
			return `{"V":2,` + separator + `"L":{"t":"p","w":80,"h":24,"x":0,"y":0,"I":"%30"}}`
		}
		window := func(win identifierTimeWindow, text string) r4Observation {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"route_roster": {{
				Key: key, Columns: map[string]any{"operation": "added", "after": map[string]any{
					"id": true, "sessions": []any{map[string]any{"session_id": "s-1", "tmux_place": map[string]any{"layout": text}}},
				}},
			}}})
			return r4Observation{Answers: map[string]identifierObservedAnswer{"first|v1": {
				Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win, RequestEffects: d,
			}}}
		}
		location := r4TableLocation("route_roster", key, "after.sessions[0].tmux_place.layout")
		location.Answer = "first|v1"
		permitted := r4ComparisonConfig{Permitted: []r4PermittedTransform{{RuleID: "P15-layout", Location: location, Kind: r4TransformLoneCRToLF}}}
		for name, separator := range map[string]string{"json-lone": "\r", "json-mixed": "\r\r\n"} {
			b := window(lWin, layout(separator))
			if res := compareR4BToH(b, window(rWin, layout(r4StringLoneCRToLF(separator))), permitted); !res.Equal {
				t.Fatalf("%s: H's JSON text with each lone CR written as LF must pass its permission: %v", name, res.Differences)
			}
			if res := compareR4BToH(b, window(rWin, layout(" ")), permitted); res.Equal || !located(res, "answer:first|v1:table:route_roster["+key+"].after.sessions[0].tmux_place.layout") {
				t.Fatalf("%s: H's JSON text that differs outside the permitted transform must fail there: %v", name, res.Differences)
			}
		}
	})

	bound := func(res identifierComparisonResult, kind, source string) bool {
		return slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Kind == kind && (source == "" || b.Source == source)
		})
	}
	effects := func(l, r *identifierRequestEffectDelta) identifierComparisonResult {
		return compare(answerOf(l), answerOf(r), identifierComparisonConfig{})
	}
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }

	t.Run("own-proofs-pair-by-htu-and-bind-their-expiry", func(t *testing.T) {
		const htu = "https://dispatch.example/api/v1/issues"
		proof := func(jti, htu string, expires time.Time) r4TableRow {
			return r4TableRow{Key: "jti=" + jti + ",htu=" + htu, Columns: map[string]any{
				"operation": "added", "after": map[string]any{"jti": jti, "htu": htu, "expires_at": stamp(expires)},
			}}
		}
		proofs := func(win identifierTimeWindow, rows ...r4TableRow) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"dpop_proofs": rows})
		}
		expiry := func(win identifierTimeWindow) time.Time {
			return win.End.Add(identifierProofAcceptance + identifierProofRetention)
		}
		l := proofs(lWin, proof("jti-left", htu, expiry(lWin)))
		if res := effects(l, proofs(rWin, proof("jti-right", htu, expiry(rWin)))); !res.Equal || !bound(res, "row-identity", "") || !bound(res, "own-proof", "") {
			t.Fatalf("each side's own proof of one htu must pair by its jti and bind its expiry: %v", res.Differences)
		}
		if effects(l, proofs(rWin, proof("jti-right", htu+"/K-1", expiry(rWin)))).Equal {
			t.Fatal("a jti another request presented, for another htu, must not pair")
		}
		if effects(l, proofs(rWin, proof("jti-right", htu, expiry(rWin)), proof("jti-other", htu, expiry(rWin)))).Equal {
			t.Fatal("a jti beside the side's own proof must leave both unpaired")
		}
		if effects(proofs(lWin, proof("jti-same", htu, expiry(lWin))), proofs(rWin, proof("jti-same", htu, expiry(lWin)))).Equal {
			t.Fatal("an expires_at whose row no own proof paired must fail, though both sides hold one value")
		}

		const (
			lArtifact, rArtifact = "0195d1a0-0000-7000-8000-0000000000c1", "0195d1a0-0000-7000-8000-0000000000c2"
			lOther, rOther       = "0195d1a0-0000-7000-8000-0000000000d1", "0195d1a0-0000-7000-8000-0000000000d2"
			lFree, rFree         = "0195d1a0-0000-7000-8000-0000000000e1", "0195d1a0-0000-7000-8000-0000000000e2"
		)
		artifact := func(id string) string { return "https://dispatch.example/api/v1/artifacts/" + id + "/versions" }
		withArtifacts := func(l, r *identifierRequestEffectDelta) identifierComparisonResult {
			binder := newIdentifierIDBinder()
			for _, p := range [][2]string{{lArtifact, rArtifact}, {lOther, rOther}} {
				if err := binder.BindPair(p[0], p[1], "artifacts.id"); err != nil {
					t.Fatal(err)
				}
			}
			return compare(answerOf(l), answerOf(r), identifierComparisonConfig{IDBinder: binder})
		}
		lPath := proofs(lWin, proof("jti-left", artifact(lArtifact), expiry(lWin)))
		if res := withArtifacts(lPath, proofs(rWin, proof("jti-right", artifact(rArtifact), expiry(rWin)))); !res.Equal || !bound(res, "row-identity", "") || !bound(res, "own-proof", "") {
			t.Fatalf("proofs whose paths differ only by a bound id pair must pair and bind their expiry: %v", res.Differences)
		}
		if withArtifacts(proofs(lWin, proof("jti-left", artifact(lFree), expiry(lWin))), proofs(rWin, proof("jti-right", artifact(rFree), expiry(rWin)))).Equal {
			t.Fatal("proofs whose paths differ by an id no pair binds must not pair")
		}
		if withArtifacts(lPath, proofs(rWin, proof("jti-right", artifact(rOther), expiry(rWin)))).Equal {
			t.Fatal("a path carrying the id of another bound pair must not pair")
		}
		escaped := func(id string) string {
			return "https://dispatch.example/api/v1/issues/K-1/nodes/dispatch:%2F%2Flens%2F" + id + "/settle"
		}
		lEscaped := proofs(lWin, proof("jti-left", escaped(lArtifact), expiry(lWin)))
		if res := withArtifacts(lEscaped, proofs(rWin, proof("jti-right", escaped(rArtifact), expiry(rWin)))); !res.Equal || !bound(res, "row-identity", "") || !bound(res, "own-proof", "") {
			t.Fatalf("proofs whose paths escape a ref's slashes around a bound id pair must pair and bind their expiry: %v", res.Differences)
		}
		if withArtifacts(proofs(lWin, proof("jti-left", escaped(lFree), expiry(lWin))), proofs(rWin, proof("jti-right", escaped(rFree), expiry(rWin)))).Equal {
			t.Fatal("proofs whose escaped paths differ by an id no pair binds must not pair")
		}
		if withArtifacts(lEscaped, proofs(rWin, proof("jti-right", escaped(rOther), expiry(rWin)))).Equal {
			t.Fatal("an escaped path carrying the id of another bound pair must not pair")
		}
		inWord := func(id string) string { return "https://dispatch.example/api/v1/issues/K-1/nodes/%41" + id + "/settle" }
		if res := withArtifacts(proofs(lWin, proof("jti-left", inWord(lArtifact), expiry(lWin))), proofs(rWin, proof("jti-right", inWord(rArtifact), expiry(rWin)))); res.Equal || bound(res, "row-identity", "") {
			t.Fatal("an id right after an escaped word byte is inside a word and must not pair")
		}
	})

	const (
		lTokenID     = "0195d1a0-0000-7000-8000-00000000a001"
		rTokenID     = "0195d1a0-0000-7000-8000-00000000b001"
		rOtherID     = "0195d1a0-0000-7000-8000-00000000b002"
		tokenOwner   = "ada@example.test"
		personToken  = "idref-person"
		approveToken = "actrow-approve"
	)
	lHash, rHash, rOtherHash := `\x`+strings.Repeat("a1", 32), `\x`+strings.Repeat("b1", 32), `\x`+strings.Repeat("b2", 32)
	token := func(id, name, hash string, created time.Time, used, moved, revoked any) r4TableRow {
		image := func(used, revoked any) map[string]any {
			return map[string]any{
				"id": id, "owner": tokenOwner, "name": name, "token_hash": hash, "prefix": "dsp_" + hash[2:10],
				"created_at": stamp(created), "last_used_at": used, "revoked_at": revoked,
			}
		}
		return r4TableRow{Key: "id=" + id, Columns: map[string]any{"operation": "changed", "before": image(used, nil), "after": image(moved, revoked)}}
	}
	tokens := func(win identifierTimeWindow, rows ...r4TableRow) *identifierRequestEffectDelta {
		return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"agent_tokens": append([]r4TableRow{}, rows...), "agent_read_tokens": {}})
	}
	lCreated, rCreated := start.Add(-2*time.Hour), start.Add(-90*time.Minute)
	lUsed, rUsed := stamp(start.Add(-time.Hour)), stamp(start.Add(-30*time.Minute))

	t.Run("token-last-uses-bind-to-each-side's-own-use", func(t *testing.T) {
		lMoved := token(lTokenID, personToken, lHash, lCreated, lUsed, stamp(lWin.Start.Add(time.Second)), nil)
		rMoved := func(at time.Time) r4TableRow {
			return token(rTokenID, personToken, rHash, rCreated, rUsed, stamp(at), nil)
		}
		if res := effects(tokens(lWin, lMoved), tokens(rWin)); !res.Equal || !bound(res, "token-use-left", "identifierTokenUseOwed") {
			t.Fatalf("a last use only the left side's own rule moved must pass with its binding recorded: %v", res.Differences)
		}
		if res := effects(tokens(lWin), tokens(rWin, rMoved(rWin.Start.Add(time.Second)))); !res.Equal || !bound(res, "token-use-right", "identifierTokenUseOwed") {
			t.Fatalf("a last use only the right side's own rule moved must pass with its binding recorded: %v", res.Differences)
		}
		revoked := token(lTokenID, personToken, lHash, lCreated, lUsed, stamp(lWin.Start.Add(time.Second)), stamp(lWin.Start.Add(time.Second)))
		if effects(tokens(lWin, revoked), tokens(rWin)).Equal {
			t.Fatal("a last use that moved together with another column must still be compared")
		}
		if res := effects(tokens(lWin, lMoved), tokens(rWin, rMoved(rWin.Start.Add(time.Second)))); !res.Equal || !bound(res, "bound-row-key", "") || !bound(res, "token-use", "") {
			t.Fatalf("last uses both sides moved, each into its own window, must pair and bind: %v", res.Differences)
		}
		if effects(tokens(lWin, lMoved), tokens(rWin, rMoved(lWin.Start.Add(time.Second)))).Equal {
			t.Fatal("a last use moved into the other side's window must fail")
		}
	})

	t.Run("a-token-table-left-with-no-row-leaves-the-comparison", func(t *testing.T) {
		noTokens := func(win identifierTimeWindow) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{}, nil)
		}
		lMoved := token(lTokenID, personToken, lHash, lCreated, lUsed, stamp(lWin.Start.Add(time.Second)), nil)
		rMoved := token(rTokenID, personToken, rHash, rCreated, rUsed, stamp(rWin.Start.Add(time.Second)), nil)
		if res := effects(tokens(lWin, lMoved), noTokens(rWin)); !res.Equal || !bound(res, "token-use-left", "identifierTokenUseOwed") {
			t.Fatalf("a token table whose only row is a left use must leave the comparison where the right window changed no token table: %v", res.Differences)
		}
		if res := effects(noTokens(lWin), tokens(rWin, rMoved)); !res.Equal || !bound(res, "token-use-right", "identifierTokenUseOwed") {
			t.Fatalf("a token table whose only row is a right use must leave the comparison where the left window changed no token table: %v", res.Differences)
		}
		revoked := token(lTokenID, personToken, lHash, lCreated, lUsed, stamp(lWin.Start.Add(time.Second)), stamp(lWin.Start.Add(time.Second)))
		if effects(tokens(lWin, revoked), noTokens(rWin)).Equal {
			t.Fatal("a token table that keeps a row must stay in the comparison")
		}
	})

	t.Run("a-backed-off-event's-next-attempt-binds-to-its-own-write-time-and-its-build's-back-off", func(t *testing.T) {
		if lo, hi := identifierOutboxBackoff(3); lo != 4*time.Second || hi != 4*time.Second {
			t.Fatalf("the third attempt's back-off is [%s, %s], want 4s", lo, hi)
		}
		if lo, hi := identifierOutboxBackoff(12); lo != 5*time.Minute || hi != 5*time.Minute {
			t.Fatalf("the twelfth attempt's back-off is [%s, %s], want the five-minute cap", lo, hi)
		}
		backedOff := func(win identifierTimeWindow, attempt int, wait time.Duration) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"events": {{Key: "id=7", Columns: map[string]any{
				"operation": "added",
				"after": map[string]any{"id": json.Number("7"), "attempt_count": json.Number(strconv.Itoa(attempt)),
					"next_attempt_at": stamp(win.Start.Add(500 * time.Millisecond).Add(wait))},
			}}}})
		}
		l := backedOff(lWin, 2, 2*time.Second)
		if res := effects(l, backedOff(rWin, 2, 2*time.Second)); !res.Equal || !bound(res, "backoff", "") {
			t.Fatalf("each side's own write time plus its second attempt's back-off must bind: %v", res.Differences)
		}
		for name, r := range map[string]*identifierRequestEffectDelta{
			"a-wait-past-its-attempt's-back-off": backedOff(rWin, 2, 5*time.Second),
			"the-first-attempt's-back-off":       backedOff(rWin, 2, time.Second),
			"a-write-time-in-the-left's-window":  backedOff(lWin, 2, 2*time.Second),
		} {
			r.Window = rWin
			if effects(l, r).Equal {
				t.Errorf("%s: a next attempt outside its own write time plus its back-off must fail", name)
			}
		}
	})

	t.Run("a-stored-roster's-expiry-binds-to-its-own-write-time-and-its-side's-ttl", func(t *testing.T) {
		roster := func(win identifierTimeWindow, answered bool, sent, expires time.Time, settings map[string]string) *identifierRequestEffectDelta {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"route_roster": {{Key: "id=true", Columns: map[string]any{
				"operation": "added",
				"after":     map[string]any{"id": true, "answered": answered, "sent_at": stamp(sent), "expires_at": stamp(expires)},
			}}}})
			d.Settings = settings
			return d
		}
		hour := map[string]string{identifierRouteRosterTTLSetting: "1h"}
		lSent, rSent := lWin.Start.Add(500*time.Millisecond), rWin.Start.Add(700*time.Millisecond)
		l := roster(lWin, true, lSent, lSent.Add(time.Hour), hour)
		if res := effects(l, roster(rWin, true, rSent, rSent.Add(time.Hour), hour)); !res.Equal || !bound(res, "roster-expiry", "") {
			t.Fatalf("each side's own sent_at plus the TTL its settings give must bind: %v", res.Differences)
		}
		unset := map[string]string{}
		if res := effects(roster(lWin, true, lSent, lSent.Add(identifierRouteRosterTTL), unset), roster(rWin, true, rSent, rSent.Add(identifierRouteRosterTTL), unset)); !res.Equal {
			t.Fatalf("a side whose settings name no TTL must bind its build's own: %v", res.Differences)
		}
		silent := func(win identifierTimeWindow, sent, written time.Time) *identifierRequestEffectDelta {
			return roster(win, false, sent, written.Add(identifierRouteRosterSilenceTTL), hour)
		}
		lSilent := silent(lWin, lSent, lWin.End.Add(-100*time.Millisecond))
		if res := effects(lSilent, silent(rWin, rSent, rWin.End.Add(-100*time.Millisecond))); !res.Equal || !bound(res, "roster-expiry", "") {
			t.Fatalf("a silence written inside each side's own window plus the silence TTL must bind: %v", res.Differences)
		}
		for name, c := range map[string]struct{ l, r *identifierRequestEffectDelta }{
			"one-second-past-its-ttl":     {l, roster(rWin, true, rSent, rSent.Add(time.Hour+time.Second), hour)},
			"one-second-short-of-its-ttl": {l, roster(rWin, true, rSent, rSent.Add(time.Hour-time.Second), hour)},
			"the-other-side's-ttl":        {l, roster(rWin, true, rSent, rSent.Add(time.Hour), map[string]string{identifierRouteRosterTTLSetting: "2s"})},
			"a-silence-a-second-later":    {lSilent, silent(rWin, rSent, rWin.End.Add(900*time.Millisecond))},
			"no-settings-recorded":        {roster(lWin, true, lSent, lSent.Add(time.Hour), nil), roster(rWin, true, rSent, rSent.Add(time.Hour), nil)},
		} {
			if effects(c.l, c.r).Equal {
				t.Errorf("%s: an expiry that is not its own write time plus its side's TTL must fail", name)
			}
		}
	})

	t.Run("a-document-edit-notice's-due-time-binds-to-its-own-write-time-and-its-side's-quiet", func(t *testing.T) {
		const artifact = "0195d1a0-3242-7000-8000-0000000000f1"
		// A window shorter than two seconds puts a write time a second off its own outside it.
		lShort := identifierTimeWindow{Start: lWin.Start, End: lWin.Start.Add(time.Second)}
		rShort := identifierTimeWindow{Start: rWin.Start, End: rWin.Start.Add(time.Second)}
		image := func(version int, due any) map[string]any {
			return map[string]any{"artifact_id": artifact, "from_version": json.Number("1"), "to_version": json.Number(strconv.Itoa(version)), "due_at": due}
		}
		notice := func(win identifierTimeWindow, before, after map[string]any, settings map[string]string) *identifierRequestEffectDelta {
			columns := map[string]any{"operation": "added", "after": after}
			if before != nil {
				columns = map[string]any{"operation": "changed", "before": before, "after": after}
			}
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"document_edit_notices": {{Key: "artifact_id=" + artifact, Columns: columns}}})
			d.Settings = settings
			return d
		}
		due := func(win identifierTimeWindow, at time.Time, settings map[string]string) *identifierRequestEffectDelta {
			return notice(win, nil, image(2, stamp(at)), settings)
		}
		day := map[string]string{identifierEditNoticeQuietSetting: "24h"}
		lWritten, rWritten := lShort.Start.Add(500*time.Millisecond), rShort.Start.Add(600*time.Millisecond)
		l := due(lShort, lWritten.Add(24*time.Hour), day)
		if res := effects(l, due(rShort, rWritten.Add(24*time.Hour), day)); !res.Equal || !bound(res, "edit-notice-due", "") {
			t.Fatalf("each side's own write time plus the quiet its settings give must bind: %v", res.Differences)
		}
		unset := map[string]string{}
		if res := effects(due(lShort, lWritten.Add(identifierEditNoticeQuiet), unset), due(rShort, rWritten.Add(identifierEditNoticeQuiet), unset)); !res.Equal || !bound(res, "edit-notice-due", "") {
			t.Fatalf("a side whose settings name no quiet must bind its build's own: %v", res.Differences)
		}
		for name, c := range map[string]struct{ l, r *identifierRequestEffectDelta }{
			"one-second-past-its-quiet":               {l, due(rShort, rWritten.Add(24*time.Hour+time.Second), day)},
			"one-second-short-of-its-quiet":           {l, due(rShort, rWritten.Add(24*time.Hour-time.Second), day)},
			"the-other-side's-quiet":                  {l, due(rShort, rWritten.Add(24*time.Hour), map[string]string{identifierEditNoticeQuietSetting: "12h"})},
			"a-30-s-quiet-while-its-settings-say-24h": {l, due(rShort, rWritten.Add(identifierEditNoticeQuiet), day)},
			"a-write-time-in-the-left's-window":       {l, due(rShort, lWritten.Add(24*time.Hour), day)},
			"no-settings-recorded":                    {due(lShort, lWritten.Add(24*time.Hour), nil), due(rShort, rWritten.Add(24*time.Hour), nil)},
		} {
			if effects(c.l, c.r).Equal {
				t.Errorf("%s: a due time that is not its own write time plus its side's quiet must fail", name)
			}
		}
		if effects(l, notice(rShort, nil, image(3, stamp(rWritten.Add(24*time.Hour))), day)).Equal {
			t.Error("another column of a notice whose due time binds must still be compared")
		}
		if res := effects(notice(lShort, nil, image(2, nil), day), notice(rShort, nil, image(2, nil), day)); !res.Equal || bound(res, "edit-notice-due", "") {
			t.Fatalf("a held notice's null due time must compare as written: %v", res.Differences)
		}
		if effects(l, notice(rShort, nil, image(2, nil), day)).Equal {
			t.Error("a null due time beside one its window wrote must fail")
		}
		lFound, rFound := stamp(lShort.Start.Add(-time.Hour)), stamp(rShort.Start.Add(-2*time.Hour))
		if res := effects(notice(lShort, image(1, lFound), image(2, lFound), day), notice(rShort, image(1, rFound), image(2, rFound), day)); !res.Equal || bound(res, "edit-notice-due", "") {
			t.Fatalf("a due time the window left as it found it must compare as found, not through the quiet: %v", res.Differences)
		}
	})

	t.Run("a-rate-limit's-end-binds-to-its-own-update-time-and-its-side's-retry-after", func(t *testing.T) {
		const scope = "installation:1"
		limit := func(win identifierTimeWindow, updated, until time.Time) *identifierRequestEffectDelta {
			return delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"github_rate_limits": {{Key: "scope=" + scope, Columns: map[string]any{
				"operation": "added", "after": map[string]any{"scope": scope, "until": stamp(until), "updated_at": stamp(updated), "strikes": nil, "struck_at": nil},
			}}}})
		}
		limited := func(l, r *identifierRequestEffectDelta, lWait, rWait time.Duration) identifierComparisonResult {
			return compare(answerOf(l), answerOf(r), identifierComparisonConfig{RateLimitWaits: [2]time.Duration{lWait, rWait}})
		}
		const wait = time.Minute
		lUpdated, rUpdated := lWin.Start.Add(500*time.Millisecond), rWin.Start.Add(700*time.Millisecond)
		l, r := limit(lWin, lUpdated, lUpdated.Add(wait)), limit(rWin, rUpdated, rUpdated.Add(wait))
		if res := limited(l, r, wait, wait); !res.Equal || !bound(res, "rate-limit-until", "") {
			t.Fatalf("each side's own updated_at plus the Retry-After its stand-in named must bind: %v", res.Differences)
		}
		if limited(l, r, 0, 0).Equal {
			t.Fatal("an end past its window that no wait binds compared equal, so this test controls nothing")
		}
		for name, r := range map[string]*identifierRequestEffectDelta{
			"one-second-past-its-wait":     limit(rWin, rUpdated, rUpdated.Add(wait+time.Second)),
			"one-second-short-of-its-wait": limit(rWin, rUpdated, rUpdated.Add(wait-time.Second)),
			"the-left's-update-time":       limit(rWin, rUpdated, lUpdated.Add(wait)),
		} {
			if limited(l, r, wait, wait).Equal {
				t.Errorf("%s: an end that is not its own updated_at plus its side's wait must fail", name)
			}
		}
		if limited(l, r, wait, wait+time.Second).Equal {
			t.Error("an end held to a wait its side's stand-in did not name must fail")
		}
	})

	t.Run("a-runs-listing's-created-range-binds-each-end-to-its-own-side's-code", func(t *testing.T) {
		const path = "/repos/acme/widgets/actions/workflows/ci-results.yaml/runs"
		listing := func(win identifierTimeWindow, since, until, received time.Time) *identifierRequestEffectDelta {
			created := since.UTC().Format(time.RFC3339) + ".." + until.UTC().Format(time.RFC3339)
			rawQuery := "created=" + url.QueryEscape(created) + "&per_page=10&page=1"
			call := identifierProbeCall(http.MethodGet, path, http.StatusOK, &identifierCapturedRequest{
				Host: "github.example", EscapedPath: path, RawQuery: rawQuery, RequestURI: path + "?" + rawQuery,
				Query:      map[string]any{"created": []any{created}, "per_page": []any{"10"}, "page": []any{"1"}},
				ReceivedAt: received,
			})
			d := delta(win, 0, nil, map[string][]map[string]any{"github": {call}}, nil)
			d.Settings = map[string]string{identifierCIReconcileIntervalSetting: "1s"}
			return d
		}
		// Each side's pass runs inside one second of its window, so an end a second off its own
		// falls outside that window or off its code's span.
		within := func(win identifierTimeWindow) identifierTimeWindow {
			return identifierTimeWindow{Start: win.Start.Add(200 * time.Millisecond), End: win.Start.Add(700 * time.Millisecond)}
		}
		lSec, rSec := within(lWin), within(rWin)
		lUntil, rUntil := lSec.Start.Add(100*time.Millisecond), rSec.Start.Add(200*time.Millisecond)
		forms := map[string]time.Duration{
			"recent":    time.Second + identifierCIResultsRecentReach,
			"sweep":     identifierCIResultsSweepReach,
			"retention": identifierCIResultsRetention,
		}
		another := map[string]string{"recent": "sweep", "sweep": "retention", "retention": "recent"}
		for form, span := range forms {
			at := func(win identifierTimeWindow, since, until time.Time) *identifierRequestEffectDelta {
				return listing(win, since, until, until.Add(100*time.Millisecond))
			}
			l := at(lSec, lUntil.Add(-span), lUntil)
			if res := effects(l, at(rSec, rUntil.Add(-span), rUntil)); !res.Equal || !bound(res, "runs-listing", "") {
				t.Fatalf("%s: each side's range from its own clock and its code's span must bind: %v", form, res.Differences)
			}
			elsewhere := at(rSec, rUntil.Add(-span), rUntil)
			call := elsewhere.Calls["github"][0]
			call["request_uri"] = append([]byte("/elsewhere"), call["request_uri"].([]byte)...)
			for name, r := range map[string]*identifierRequestEffectDelta{
				"since-a-second-earlier":         at(rSec, rUntil.Add(-span-time.Second), rUntil),
				"since-a-second-later":           at(rSec, rUntil.Add(-span+time.Second), rUntil),
				"until-a-second-earlier":         at(rSec, rUntil.Add(-span), rUntil.Add(-time.Second)),
				"until-a-second-later":           listing(rSec, rUntil.Add(-span), rUntil.Add(time.Second), rUntil.Add(100*time.Millisecond)),
				"bytes-outside-the-range":        elsewhere,
				"another-form-on-the-right":      at(rSec, rUntil.Add(-forms[another[form]]), rUntil),
				"the-left's-window-on-the-right": at(rSec, lUntil.Add(-span), lUntil),
				"no-receive-time":                listing(rSec, rUntil.Add(-span), rUntil, time.Time{}),
			} {
				if effects(l, r).Equal {
					t.Errorf("%s %s: a range off its own side's code must fail", form, name)
				}
			}
		}
		// In a window that spans two seconds, an until and a pass start in the second second can
		// still lie past the call's receive time in the first, which the code cannot write.
		wide := identifierTimeWindow{Start: rWin.Start.Add(200 * time.Millisecond), End: rWin.Start.Add(1700 * time.Millisecond)}
		until := wide.Start.Add(1100 * time.Millisecond)
		recent := forms["recent"]
		l := listing(lSec, lUntil.Add(-recent), lUntil, lUntil.Add(100*time.Millisecond))
		if res := effects(l, listing(wide, until.Add(-recent), until, until.Add(200*time.Millisecond))); !res.Equal {
			t.Fatalf("an until and a pass start before the call's receive time must bind: %v", res.Differences)
		}
		if effects(l, listing(wide, until.Add(-recent), until, until.Add(-400*time.Millisecond))).Equal {
			t.Error("an until and a pass start past the call's receive time must fail")
		}
	})

	t.Run("sign-in-refreshes-leave-out-only-their-two-columns", func(t *testing.T) {
		const person = "ada@example.test"
		signedIn := stamp(start.Add(-48 * time.Hour))
		row := func(confirmed, reconfirmed time.Time, sealed, resealed string, name, renamed any) r4TableRow {
			image := func(confirmed time.Time, sealed string, name any) map[string]any {
				return map[string]any{"email": person, "signed_in_at": signedIn, "sub": "sub-1", "confirmed_at": stamp(confirmed), "refresh_token": sealed, "name": name}
			}
			return r4TableRow{Key: "email=" + person, Columns: map[string]any{
				"operation": "changed", "before": image(confirmed, sealed, name), "after": image(reconfirmed, resealed, renamed),
			}}
		}
		people := func(win identifierTimeWindow, refreshed bool, rows ...r4TableRow) *identifierRequestEffectDelta {
			d := delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"people": rows})
			if refreshed {
				d.SignInRefreshes = []string{person}
			}
			return d
		}
		lLapsed, rLapsed := start.Add(-2*time.Hour), start.Add(-61*time.Minute)
		lAt, rAt := lWin.Start.Add(time.Second), rWin.Start.Add(500*time.Millisecond)
		lRefresh := row(lLapsed, lAt, "sealed-l1", "sealed-l2", nil, nil)
		rRefresh := row(rLapsed, rAt, "sealed-r1", "sealed-r2", nil, nil)
		if res := effects(people(lWin, true, lRefresh), people(rWin, true, rRefresh)); !res.Equal ||
			!bound(res, "sign-in-refresh-left", "identifierSignInRefreshesOf") || !bound(res, "sign-in-refresh-right", "identifierSignInRefreshesOf") {
			t.Fatalf("refreshes each side made at a time of its own must compare equal, their bindings recorded: %v", res.Differences)
		}
		if res := effects(people(lWin, true, lRefresh), delta(rWin, 0, nil, map[string][]map[string]any{}, nil)); !res.Equal || !bound(res, "sign-in-refresh-left", "") {
			t.Fatalf("a refresh on one side alone must compare equal: %v", res.Differences)
		}
		lRenamed := row(lLapsed, lAt, "sealed-l1", "sealed-l2", nil, "Ada")
		if res := effects(people(lWin, true, lRenamed), people(rWin, true, row(rLapsed, rAt, "sealed-r1", "sealed-r2", nil, "Ada"))); !res.Equal {
			t.Fatalf("one column both sides changed beside their refreshes must compare equal: %v", res.Differences)
		}
		if res := effects(people(lWin, true, lRenamed), people(rWin, false, row(rLapsed, rLapsed, "sealed-r1", "sealed-r1", nil, "Ada"))); !res.Equal {
			t.Fatalf("a refresh beside the column the other side changed alone must compare equal: %v", res.Differences)
		}
		if effects(people(lWin, true, lRenamed), people(rWin, true, row(rLapsed, rAt, "sealed-r1", "sealed-r2", nil, "Grace"))).Equal {
			t.Fatal("another column changed beside a refresh must still be compared and fail where the sides differ")
		}
		if effects(people(lWin, true, lRenamed), people(rWin, true, rRefresh)).Equal {
			t.Fatal("another column changed beside a refresh on one side alone must fail")
		}
		if effects(people(lWin, false, lRefresh), people(rWin, true, rRefresh)).Equal {
			t.Fatal("a row whose refresh columns moved without passing its side's check must be compared whole")
		}
	})

	t.Run("an-owed-seq-is-judged-on-its-own-side-then-left-out-of-the-comparison", func(t *testing.T) {
		raw := func(cols map[string]any) map[string]json.RawMessage {
			out := map[string]json.RawMessage{}
			for col, v := range cols {
				encoded, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				out[col] = encoded
			}
			return out
		}
		// Each side's event 5 took seq 5 and its owner's later events left the owner's last_seq at 7,
		// so a batch that read the event wrote 5, 6 or 7. The delta is read from the two snapshots, as
		// a window reads it: an issue's last_seq from the issues rows the snapshot reads, and an
		// artifact's or a project's, whose table no default snapshot reads, from what the capture
		// reads beside the rows (identifierEffectSnapshot.OwnerSeqs), unless captured is false.
		type ownerOf struct {
			column, key string
			captured    bool
		}
		issue := ownerOf{"issue_key", "K-1", true}
		artifact := ownerOf{"artifact_id", "0195d1a0-3242-7000-8000-0000000000f1", true}
		project := ownerOf{"project_key", "P", true}
		owed := func(win identifierTimeWindow, owner ownerOf, value any, kind string) *identifierRequestEffectDelta {
			snapshot := func(at time.Time, lastSeq int, events map[string]map[string]json.RawMessage) identifierEffectSnapshot {
				snap := identifierEffectSnapshot{At: at, Probes: map[string]int64{}}
				issueSeq := 3
				if owner == issue {
					issueSeq = lastSeq
				} else if owner.captured {
					snap.OwnerSeqs = map[string]int64{owner.column + "=" + owner.key: int64(lastSeq)}
				}
				snap.Rows = map[string]identifierSnapshotTable{
					"issues": {PrimaryKey: []string{"key"}, Rows: map[string]map[string]json.RawMessage{`{"key":"K-1"}`: raw(map[string]any{"key": "K-1", "last_seq": issueSeq})}},
					"events": {PrimaryKey: []string{"id"}, Rows: events},
				}
				return snap
			}
			event := map[string]any{"id": 5, "issue_key": nil, "artifact_id": nil, "project_key": nil, "seq": 5, "type": kind, "owed_seq": value}
			if owner.column != "" {
				event[owner.column] = owner.key
			}
			d, err := identifierRequestEffectsDelta(snapshot(win.Start, 4, nil), snapshot(win.End, 7, map[string]map[string]json.RawMessage{`{"id":5}`: raw(event)}))
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		judgedOut := func(res identifierComparisonResult, side string) bool {
			return slices.ContainsFunc(res.facts, func(f identifierDifferenceFact) bool {
				return f.Kind == "owed-seq" && strings.HasPrefix(f.Detail, side+" ")
			})
		}
		for _, owner := range []ownerOf{issue, artifact, project} {
			if res := effects(owed(lWin, owner, 5, "issue.created"), owed(rWin, owner, 7, "issue.created")); !res.Equal ||
				!bound(res, "owed-seq-left", "judgeOwedSeqs") || !bound(res, "owed-seq-right", "judgeOwedSeqs") {
				t.Fatalf("%s: values each side's batch wrote between its event's seq and its owner's last_seq must compare equal, their bindings recorded: %v", owner.column, res.Differences)
			}
			if res := effects(owed(lWin, owner, nil, "issue.created"), owed(rWin, owner, 6, "issue.created")); !res.Equal {
				t.Fatalf("%s: a null owed_seq must pass: %v", owner.column, res.Differences)
			}
			if res := effects(owed(lWin, owner, 8, "issue.created"), owed(rWin, owner, 8, "issue.created")); res.Equal || !judgedOut(res, "left") || !judgedOut(res, "right") {
				t.Fatalf("%s: a value above its owner's last_seq after the window must fail on its own side, though the sides agree: %v", owner.column, res.Differences)
			}
			if res := effects(owed(lWin, owner, 4, "issue.created"), owed(rWin, owner, 4, "issue.created")); res.Equal || !judgedOut(res, "left") || !judgedOut(res, "right") {
				t.Fatalf("%s: a value below the last_seq its event's own write set must fail on its own side, though the sides agree: %v", owner.column, res.Differences)
			}
		}
		res := effects(owed(lWin, issue, 5, "issue.created"), owed(rWin, issue, 7, "issue.updated"))
		if res.Equal || judgedOut(res, "left") || judgedOut(res, "right") ||
			!slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, ".after.type") }) ||
			slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "owed_seq") }) {
			t.Fatalf("a row whose owed_seq passes must still fail on another column's difference, and on it alone: %v", res.Differences)
		}
		uncaptured := ownerOf{artifact.column, artifact.key, false}
		if res := effects(owed(lWin, uncaptured, 5, "issue.created"), owed(rWin, uncaptured, 5, "issue.created")); res.Equal || !judgedOut(res, "left") || !judgedOut(res, "right") {
			t.Fatalf("an owed_seq whose owner's last_seq its side's capture does not hold must fail, though the sides agree: %v", res.Differences)
		}
		if res := effects(owed(lWin, ownerOf{}, 5, "issue.created"), owed(rWin, ownerOf{}, 7, "issue.created")); res.Equal || bound(res, "owed-seq-left", "") || judgedOut(res, "left") {
			t.Fatalf("an event that names no owner has no bounds, so its owed_seq must stay compared: %v", res.Differences)
		}
	})

	t.Run("fixture-token-rows-pair-by-name-in-r4-windows", func(t *testing.T) {
		window := func(win identifierTimeWindow, rows ...r4TableRow) r4Observation {
			return r4Observation{Answers: map[string]identifierObservedAnswer{"window:revoke": {
				Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win, RequestEffects: tokens(win, rows...),
			}}}
		}
		revoke := func(win identifierTimeWindow, id, name, hash string, created time.Time, used string) r4TableRow {
			at := stamp(win.Start.Add(time.Second))
			return token(id, name, hash, created, used, at, at)
		}
		b := window(lWin, revoke(lWin, lTokenID, personToken, lHash, lCreated, lUsed))
		if res := compareR4BToH(b, window(rWin, revoke(rWin, rTokenID, personToken, rHash, rCreated, rUsed)), r4ComparisonConfig{}); !res.Equal {
			t.Fatalf("the two sides' rows of one fixture token must pair by its name: %v", res.Differences)
		}
		if compareR4BToH(b, window(rWin, revoke(rWin, rOtherID, approveToken, rOtherHash, rCreated, rUsed)), r4ComparisonConfig{}).Equal {
			t.Fatal("another fixture token's row must not pair")
		}
		if compareR4BToH(b, window(rWin, revoke(rWin, rTokenID, personToken, rHash, rCreated, rUsed), revoke(rWin, rOtherID, personToken, rOtherHash, rCreated, rUsed)), r4ComparisonConfig{}).Equal {
			t.Fatal("two right rows of one name must leave the token unpaired")
		}
	})

	t.Run("an-answer-scoped-r4-table-permission-reaches-that-answer's-window-alone", func(t *testing.T) {
		row := func(text string) []r4TableRow {
			return []r4TableRow{{Key: "id=1", Columns: map[string]any{
				"operation": "changed",
				"before":    map[string]any{"id": json.Number("1"), "last_error": "old"},
				"after":     map[string]any{"id": json.Number("1"), "last_error": text},
			}}}
		}
		windows := func(win identifierTimeWindow, first, second string) r4Observation {
			answers := map[string]identifierObservedAnswer{}
			for name, text := range map[string]string{"sync-1": first, "sync-2": second} {
				answers[name] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win,
					RequestEffects: delta(win, 0, nil, map[string][]map[string]any{}, map[string][]r4TableRow{"hub_verdicts": row(text)})}
			}
			return r4Observation{Answers: answers}
		}
		at := func(answer string) r4Location {
			location := r4TableLocation("hub_verdicts", "id=1", "after.last_error")
			location.Answer = answer
			return location
		}
		lineFeed := func(answer string) r4TablePermission {
			return r4TablePermission{RuleID: "R4/lone-cr-as-lf", Location: at(answer), Check: func(l, r any) error {
				if ls, _ := l.(string); r4StringLoneCRToLF(ls) == r {
					return nil
				}
				return fmt.Errorf("H's value is not B's with each lone CR written as LF")
			}}
		}
		b, h := windows(lWin, "a\rb", "c\rd"), windows(rWin, "a\nb", "c\nd")
		res := compareR4BToH(b, h, r4ComparisonConfig{TablePermissions: []r4TablePermission{lineFeed("sync-1")}})
		if res.Equal {
			t.Fatal("a permission scoped to sync-1 must not cover the same row path in sync-2's window")
		}
		for _, difference := range res.Differences {
			if !strings.Contains(difference, "answer:sync-2:") {
				t.Fatalf("a permission scoped to sync-1 must cover sync-1's row: %v", res.Differences)
			}
		}
		if res := compareR4BToH(b, h, r4ComparisonConfig{TablePermissions: []r4TablePermission{lineFeed("sync-1"), lineFeed("sync-2")}}); !res.Equal {
			t.Fatalf("a permission scoped to each window must cover each: %v", res.Differences)
		}
		if res := compareR4BToH(b, h, r4ComparisonConfig{TablePermissions: []r4TablePermission{lineFeed("")}}); !res.Equal {
			t.Fatalf("an unscoped permission must cover every window's row, as before: %v", res.Differences)
		}
		copyAt := func(answer string) r4PermittedTransform {
			return r4PermittedTransform{RuleID: "R4/lone-cr-as-lf", Location: at(answer), Kind: r4TransformLoneCRToLF}
		}
		b, h = windows(lWin, "a\rb", "plain"), windows(rWin, "a\nb", "plain")
		if res := compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{copyAt("sync-1")}}); !res.Equal {
			t.Fatalf("a copy permitted in sync-1's window must not reach sync-2's row, which holds no copy: %v", res.Differences)
		}
		if compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{copyAt("")}}).Equal {
			t.Fatal("an unscoped copy permission reaches sync-2's row too, where H equals B, and must fail there as before")
		}
		if compareR4BToH(b, h, r4ComparisonConfig{Permitted: []r4PermittedTransform{copyAt("sync-2")}}).Equal {
			t.Fatal("a copy permitted in another window must not cover sync-1's row")
		}
		bCause, hCause := windows(lWin, "a\rb", "plain"), windows(rWin, "a\nb", "plain")
		for _, side := range []struct {
			obs  r4Observation
			text string
		}{{bCause, "x\ry"}, {hCause, "x\ny"}} {
			changed := side.obs.Answers["sync-1"].RequestEffects.Tables["hub_verdicts"][0]
			changed.Columns["after"].(map[string]any)["cause"] = side.text
		}
		res = compareR4BToH(bCause, hCause, r4ComparisonConfig{Permitted: []r4PermittedTransform{copyAt("sync-1")}})
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "after.cause") }) {
			t.Fatalf("the same change in another column of the permitted row must fail: %v", res.Differences)
		}
	})

	t.Run("an-effect-call-permission-lets-a-payload-differ-only-as-the-stored-text-it-copies", func(t *testing.T) {
		const slot = "A\rB"
		window := func(win identifierTimeWindow, stored, sent string) r4Observation {
			event, _ := json.Marshal(map[string]any{"id": 5, "payload": map[string]any{"error": sent}, "type": "message.delivery_failed"})
			data, _ := json.Marshal(map[string]any{"event_id": "dispatch-5", "payload": string(event)})
			d := delta(win, 0, nil, map[string][]map[string]any{"nats": {message(1, string(data))}}, map[string][]r4TableRow{"events": {{
				Key: "id=5", Columns: map[string]any{"operation": "added", "after": map[string]any{"id": json.Number("5"), "payload": map[string]any{"error": stored}}},
			}}})
			return r4Observation{Answers: map[string]identifierObservedAnswer{"window:message": {
				Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win, RequestEffects: d,
			}}}
		}
		stored := r4TableLocation("events", "id=5", "after.payload.error")
		stored.Answer = "window:message"
		storedPerm := r4PermittedTransform{RuleID: "R4/receipt-error", Location: stored, Kind: r4TransformWholeIdentifier, Slot: slot}
		rule := func(bVal string) (string, error) { return computeR4Expected(storedPerm, bVal) }
		copyPerm := r4EffectCopyPermission{RuleID: "R4/receipt-error", Location: r4EffectCallLocation("window:message", "nats", 0, "data.json.payload", "$.payload.error"),
			Copies: stored, Check: r4RuleCheck(rule)}
		both := func(copies ...r4EffectCopyPermission) r4ComparisonConfig {
			return r4ComparisonConfig{Permitted: []r4PermittedTransform{storedPerm}, EffectCopies: copies}
		}
		bText, hText := "session "+slot+" holds the claim", "session "+r4LoneCRWords+" holds the claim"
		b, h := window(lWin, bText, bText), window(rWin, hText, hText)
		if res := compareR4BToH(b, h, both(copyPerm)); !res.Equal || !bound(res, "r4-copy", "R4/receipt-error") {
			t.Fatalf("a payload each side copied from its own stored text, which differs as its permission allows, must pass: %v", res.Differences)
		}
		if compareR4BToH(b, h, both()).Equal {
			t.Fatal("the same payload with no effect-call permission must fail")
		}
		res := compareR4BToH(b, h, r4ComparisonConfig{EffectCopies: []r4EffectCopyPermission{copyPerm}})
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "which no R4 permission covers") }) {
			t.Fatalf("an effect-call permission copying a stored text no permission covers must fail: %v", res.Differences)
		}
		bSent, hSent := "session "+slot+" held the claim", "session "+r4LoneCRWords+" held the claim"
		res = compareR4BToH(window(lWin, bText, bSent), window(rWin, hText, hSent), both(copyPerm))
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "is not its side's stored value") }) {
			t.Fatalf("a payload that differs from its side's stored value must fail, though B's and H's payloads differ by the permission's rule: %v", res.Differences)
		}
		if compareR4WToB(b, h, r4ComparisonConfig{EffectCopies: []r4EffectCopyPermission{copyPerm}}).Equal {
			t.Fatal("a W-to-B comparison must refuse an effect-call permission")
		}

		source := []r4EffectCopySource{{RuleID: "R4/receipt-error", Stored: stored, Transform: rule}}
		permits, err := r4EffectCopiesOf(b, h, "window:message", source, "$.payload.error")
		if err != nil || len(permits) != 1 || permits[0].Location != copyPerm.Location || permits[0].Copies != stored {
			t.Fatalf("the helper must permit exactly the call each side copied its stored text into: %+v %v", permits, err)
		}
		if res := compareR4BToH(b, h, both(permits...)); !res.Equal {
			t.Fatalf("the helper's permissions beside the stored text's must pass: %v", res.Differences)
		}
		if _, err := r4EffectCopiesOf(b, window(rWin, hText, hSent), "window:message", source, "$.payload.error"); err == nil {
			t.Fatal("the helper must fail where the right side's call carries no copy of its stored text")
		}
		if permits, err := r4EffectCopiesOf(window(lWin, bText, bSent), window(rWin, hText, hSent), "window:message", source, "$.payload.error"); err != nil || len(permits) != 0 {
			t.Fatalf("the helper must permit no call that carries no copy of its side's stored text: %+v %v", permits, err)
		}
	})

	t.Run("interest-reads-leave-a-core-answer-and-an-r4-answer-alike", func(t *testing.T) {
		const stored = "notifications.dispatch.issue.K-1.issue.created"
		read := func(subject string) map[string]any {
			query := "subject=" + url.QueryEscape(subject)
			return identifierProbeCall(http.MethodGet, "/v1/interests/", http.StatusOK, &identifierCapturedRequest{
				Host: "127.0.0.1:2002", EscapedPath: "/v1/interests/", RawQuery: query, RequestURI: "/v1/interests/?" + query,
				Query: map[string]any{"subject": []any{subject}}, Header: map[string]any{},
			})
		}
		event := func(id int64) map[string][]r4TableRow {
			return map[string][]r4TableRow{"events": {{Key: fmt.Sprintf("id=%d", id), Columns: map[string]any{
				"operation": "added", "after": map[string]any{"id": json.Number(strconv.FormatInt(id, 10)), "type": "issue.created", "payload": map[string]any{}},
			}}}}
		}
		write := func(win identifierTimeWindow, body string, d *identifierRequestEffectDelta) identifierObservedAnswer {
			return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{}, Body: []byte(body), Window: win, RequestEffects: d}
		}
		const plain, withRecipients = `{"key":"K-1"}` + "\n", `{"key":"K-1","write_recipients":{"known":true,"items":[],"event_ids":[7]}}` + "\n"
		w := func(body string) identifierObservedAnswer {
			return write(lWin, body, delta(lWin, 10, map[string]string{"listener": "127.0.0.1:1001"},
				map[string][]map[string]any{"nats": {message(11, `{"event_id":"dispatch-1","k":"v"}`)}, "listener": {}}, event(3)))
		}
		b := func(reads ...map[string]any) identifierObservedAnswer {
			return write(rWin, withRecipients, delta(rWin, 40, map[string]string{"listener": "127.0.0.1:2002"},
				map[string][]map[string]any{"nats": {message(41, `{"event_id":"dispatch-1","k":"v"}`)}, "listener": append([]map[string]any{}, reads...)}, event(7)))
		}
		absorbed := func(res identifierComparisonResult, at string) []string {
			var reads []string
			for _, binding := range res.Bindings {
				if binding.Kind == "compat" && strings.HasSuffix(binding.Source, ":interests-read") {
					reads = append(reads, binding.Source+" "+strings.TrimPrefix(binding.Path, at))
				}
			}
			slices.Sort(reads)
			return reads
		}
		for _, c := range []struct {
			name   string
			w, b   identifierObservedAnswer
			absorb bool
		}{
			{"wb-1-with-a-read-of-a-subject-b-stored", w(plain), b(read(stored)), true},
			{"wb-1-with-a-read-of-a-subject-b-did-not-store", w(plain), b(read("notifications.dispatch.issue.K-2.issue.created")), false},
			{"no-wb-1-for-the-answer", w(withRecipients), b(read(stored)), false},
		} {
			t.Run(c.name, func(t *testing.T) {
				rules := identifierRefusalBuildWToBRules(identifierWToBCase{Method: http.MethodPost, Path: "/api/v1/issues", W: c.w, B: c.b, BEffects: c.b.RequestEffects})
				core := compareIdentifierAnswersUnrecorded(c.w, c.b, identifierRefusalBuildWToBConfig(c.w, c.b, identifierRefusalBuildWToB{Rules: rules}))
				r4 := compareR4WToB(r4Observation{Answers: map[string]identifierObservedAnswer{"write": c.w}}, r4Observation{Answers: map[string]identifierObservedAnswer{"write": c.b}}, r4ComparisonConfig{CompatRules: rules.Answer})
				coreReads, r4Reads := absorbed(core, ""), absorbed(r4, "answer:write:")
				if !slices.Equal(coreReads, r4Reads) || core.Equal != r4.Equal {
					t.Fatalf("the core and an R4 answer must treat B's interests reads alike: core equal=%v reads=%v, R4 equal=%v reads=%v\ncore: %v\nR4: %v",
						core.Equal, coreReads, r4.Equal, r4Reads, core.Differences, r4.Differences)
				}
				if took := len(coreReads) > 0; took != c.absorb || core.Equal != c.absorb {
					t.Fatalf("reads taken=%v and equal=%v, want both %v: %v", took, core.Equal, c.absorb, core.Differences)
				}
			})
		}
	})
}

// TestIdentifierAnnouncementBindsEachSidesOwnRow holds a pair of server.started notifications, each
// what its side's process publishes (startup.Envelope, encoded as the bus encodes an envelope) of
// the server_build_announcements row its window published, to that row (bindAnnouncement): the
// second the row was announced and its build's short commit bind only where each side's
// notification is its own row's envelope whole and the row's commit is its own process's build.
func TestIdentifierAnnouncementBindsEachSidesOwnRow(t *testing.T) {
	t.Parallel()
	const bBuild, hBuild, third = "b8d5819464c5977c9f4d0c0fa59c2c2935afe957", "3a5572c9c4d533bb2cdce69e6510d41e1de11e61", "6cece6d2631cdcae657df24b08c873a9acc6e08d"
	start := time.Date(2026, 12, 15, 23, 31, 18, 299_900_000, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(5 * time.Second), End: start.Add(7 * time.Second)}
	// answer is a window of a process of build holding the envelope startup.Envelope builds of a row
	// of commit announced 1.3 s before the window, as edit changes it, and, where published, that
	// row as the window found it unpublished and left it published.
	answer := func(win identifierTimeWindow, build, commit string, published bool, edit func(*contracts.Envelope)) identifierObservedAnswer {
		t.Helper()
		announced := win.Start.Add(-1300 * time.Millisecond)
		envelope, err := startup.Envelope(commit, 1, announced)
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			edit(&envelope)
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		tables := map[string][]r4TableRow{}
		if published {
			found := map[string]any{"seq": json.Number("1"), "commit": commit, "announced_at": announced.Format(time.RFC3339Nano), "published_at": nil}
			left := maps.Clone(found)
			left["published_at"] = win.Start.Add(time.Second).Format(time.RFC3339Nano)
			tables["server_build_announcements"] = []r4TableRow{{Key: "seq=1", Columns: map[string]any{"operation": "changed", "before": found, "after": left}}}
		}
		effects := &identifierRequestEffectDelta{Tables: tables, Probes: map[string]int64{}, Window: win, Calls: map[string][]map[string]any{"nats": {{
			"stream": "S", "sequence": json.Number("1"), "subject": startup.Subject, "headers": map[string]any{}, "data": identifierEffectPayload(data),
		}}}}
		return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win, RequestEffects: effects, BuildCommit: build, BuiltCommit: build}
	}
	compare := func(h identifierObservedAnswer) identifierComparisonResult {
		binder := newIdentifierIDBinder()
		if err := binder.BindPair(bBuild, hBuild, "text_tree_builds.build_commit"); err != nil {
			t.Fatal(err)
		}
		return compareIdentifierAnswersUnrecorded(answer(lWin, bBuild, bBuild, true, nil), h, identifierComparisonConfig{Mode: compareBToH, IDBinder: binder})
	}
	announcement := func(res identifierComparisonResult, path string) bool {
		return slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Kind == "announcement" && strings.HasPrefix(b.Path, path)
		})
	}
	res := compare(answer(rWin, hBuild, hBuild, true, nil))
	if !res.Equal {
		t.Fatalf("each side's announcement of the row its window published, by its own build, must bind: %v", res.Differences)
	}
	for _, member := range []string{"data.json.issued_at", "data.json.payload_summary", "data.json.payload", "data.raw.token["} {
		if !announcement(res, "effect:nats-calls[0]."+member) {
			t.Errorf("%s must bind as each side's own announcement: %v", member, res.Bindings)
		}
	}
	for name, h := range map[string]identifierObservedAnswer{
		"a-summary-naming-another-build's-short-commit": answer(rWin, hBuild, hBuild, true, func(e *contracts.Envelope) {
			e.PayloadSummary = "dispatch serves " + bBuild[:7] + " on every server process"
		}),
		"an-issued_at-a-second-off-its-own-row": answer(rWin, hBuild, hBuild, true, func(e *contracts.Envelope) { e.IssuedAt += 1000 }),
		"a-payload-naming-a-third-build": answer(rWin, hBuild, hBuild, true, func(e *contracts.Envelope) {
			e.Payload = strings.Replace(e.Payload, hBuild, third, 1)
		}),
		"a-window-that-published-no-row":      answer(rWin, hBuild, hBuild, false, nil),
		"a-row-of-a-build-its-process-is-not": answer(rWin, hBuild, third, true, nil),
	} {
		if res := compare(h); res.Equal || announcement(res, "effect:nats-calls[0]") {
			t.Errorf("%s: compared equal or bound as each side's own announcement: %v", name, res.Differences)
		}
	}
}

// TestIdentifierMemLineNamesEachReadingAndEachItCannotRead holds a mem line (identifierMemLine) to
// its form, each value as its source reads it, each value whose read fails as unread and a soft
// memory limit the runtime reports as math.MaxInt64 as unset, and each reader a live run uses to
// what its files name: VmRSS, the processes that descend from a pid by the parents their stat files
// name, the cgroup v2 working set or the cgroup v1 usage, and a tree's apparent size.
func TestIdentifierMemLineNamesEachReadingAndEachItCannotRead(t *testing.T) {
	t.Parallel()
	unreadable := errors.New("unreadable")
	src := identifierMemSources{
		goMetric: func(name string) (uint64, error) {
			switch name {
			case "/memory/classes/heap/objects:bytes":
				return 100, nil
			case "/gc/heap/goal:bytes":
				return 200, nil
			case "/memory/classes/total:bytes":
				return 300, nil
			case "/gc/gomemlimit:bytes":
				return 250, nil
			}
			return 0, unreadable
		},
		goroutines: func() int { return 7 },
		rss:        func() (uint64, error) { return 4096, nil },
		children:   func() (int, uint64, error) { return 3, 12288, nil },
		sandbox:    func() (uint64, error) { return 0, unreadable },
		pgdata:     func() (uint64, error) { return 2048, nil },
	}
	if got, want := identifierMemLine("tick", "TestIdentifierRefusalsLive/r4/a", "compare", src),
		"mem: at=tick case=TestIdentifierRefusalsLive/r4/a phase=compare go_heap=100 go_goal=200 go_total=300 go_limit=250 goroutines=7 rss=4096 children=3 children_rss=12288 sandbox=unread pgdata=2048"; got != want {
		t.Fatalf("mem line:\n got %s\nwant %s", got, want)
	}
	src.goMetric = func(string) (uint64, error) { return 0, unreadable }
	src.children = func() (int, uint64, error) { return 0, 0, unreadable }
	if got, want := identifierMemLine("case-end", "TestIdentifierRefusalsLive/r4/a", "", src),
		"mem: at=case-end case=TestIdentifierRefusalsLive/r4/a phase= go_heap=unread go_goal=unread go_total=unread go_limit=unread goroutines=7 rss=4096 children=unread children_rss=unread sandbox=unread pgdata=2048"; got != want {
		t.Fatalf("mem line with unreadable values:\n got %s\nwant %s", got, want)
	}
	src.goMetric = func(name string) (uint64, error) {
		if name == "/gc/gomemlimit:bytes" {
			return math.MaxInt64, nil
		}
		return 0, unreadable
	}
	if got, want := identifierMemLine("tick", "TestIdentifierRefusalsLive/r4/a", "snapshot", src),
		"mem: at=tick case=TestIdentifierRefusalsLive/r4/a phase=snapshot go_heap=unread go_goal=unread go_total=unread go_limit=unset goroutines=7 rss=4096 children=unread children_rss=unread sandbox=unread pgdata=2048"; got != want {
		t.Fatalf("mem line with no soft memory limit:\n got %s\nwant %s", got, want)
	}
	for _, name := range []string{"/memory/classes/heap/objects:bytes", "/gc/heap/goal:bytes", "/memory/classes/total:bytes", "/gc/gomemlimit:bytes"} {
		if _, err := identifierGoMetric(name); err != nil {
			t.Errorf("this runtime must keep %s: %v", name, err)
		}
	}

	dir := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proc := filepath.Join(dir, "proc")
	// 100 is the test binary, 101 and 102 its children and 103 a child of 102; 104, a zombie child of
	// 102, names no VmRSS, and 200 descends from none of them, though its command name holds a
	// parenthesis and the number 100.
	for pid, files := range map[string][2]string{
		"100": {"100 (dispatch.test) S 1 100 100", "Name:\tdispatch.test\nVmRSS:\t    1000 kB\n"},
		"101": {"101 (envoy-dispatch) S 100 100 100", "VmRSS:\t2 kB\n"},
		"102": {"102 (sh) S 100 100 100", "VmRSS:\t3 kB\n"},
		"103": {"103 (nats-server) S 102 100 100", "VmRSS:\t5 kB\n"},
		"104": {"104 (sh) Z 102 100 100", "Name:\tsh\nState:\tZ (zombie)\n"},
		"200": {"200 (a) S 100 (b) S 1 200 200", "VmRSS:\t50 kB\n"},
	} {
		write(filepath.Join(proc, pid, "stat"), files[0])
		write(filepath.Join(proc, pid, "status"), files[1])
	}
	write(filepath.Join(proc, "meminfo"), "MemTotal: 1 kB\n")
	if rss, err := identifierProcRSS(filepath.Join(proc, "100", "status")); err != nil || rss != 1000*1024 {
		t.Errorf("a VmRSS of 1000 kB reads as %d bytes (%v), want %d", rss, err, 1000*1024)
	}
	if _, err := identifierProcRSS(filepath.Join(proc, "104", "status")); err == nil {
		t.Error("a status that names no VmRSS must read as unread")
	}
	if n, rss, err := identifierProcChildren(proc, 100); err != nil || n != 3 || rss != 10*1024 {
		t.Errorf("the descendants of 100 read as %d processes of %d bytes (%v), want 3 of %d", n, rss, err, 10*1024)
	}
	if _, _, err := identifierProcChildren(filepath.Join(dir, "absent"), 100); err == nil {
		t.Error("a /proc that cannot be listed must read as unread")
	}

	v2, v1 := filepath.Join(dir, "cgroup-v2"), filepath.Join(dir, "cgroup-v1")
	write(filepath.Join(v2, "memory.current"), "5000\n")
	write(filepath.Join(v2, "memory.stat"), "anon 3000\nactive_file 800\ninactive_file 1200\n")
	write(filepath.Join(v1, "memory", "memory.usage_in_bytes"), "7000\n")
	for root, want := range map[string]uint64{v2: 3800, v1: 7000} {
		if got, err := identifierCgroupMemory(root); err != nil || got != want {
			t.Errorf("the cgroup memory under %s reads as %d (%v), want %d", root, got, err, want)
		}
	}
	if _, err := identifierCgroupMemory(filepath.Join(dir, "absent")); err == nil {
		t.Error("a cgroup with no memory file must read as unread")
	}

	pgdata := filepath.Join(dir, "pgdata")
	write(filepath.Join(pgdata, "PG_VERSION"), "17\n")
	write(filepath.Join(pgdata, "base", "1", "1259"), strings.Repeat("x", 8192))
	var want uint64
	for _, path := range []string{pgdata, filepath.Join(pgdata, "PG_VERSION"), filepath.Join(pgdata, "base"), filepath.Join(pgdata, "base", "1"), filepath.Join(pgdata, "base", "1", "1259")} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		want += uint64(info.Size())
	}
	if got, err := identifierTreeBytes(pgdata); err != nil || got != want {
		t.Errorf("the apparent size of %s reads as %d (%v), want %d", pgdata, got, err, want)
	}
	if _, err := identifierTreeBytes(filepath.Join(dir, "absent")); err == nil {
		t.Error("a tree that does not stand must read as unread")
	}
}

// TestIdentifierSoftMemoryLimitIsFourFifthsOfTheCgroupLimit holds the live run's soft memory limit
// (identifierSoftMemoryLimit) to four fifths of the limit memory.max names, rounded down to a whole
// byte, whatever whitespace and newline surround it, and to none where memory.max names max; to
// cgroup v1's memory.limit_in_bytes only where memory.max is absent, and to none where v1 names its
// no-limit value; and to an error naming each file it failed on, with no limit, where the file
// read names no number or cannot be read.
func TestIdentifierSoftMemoryLimitIsFourFifthsOfTheCgroupLimit(t *testing.T) {
	t.Parallel()
	v2, v1 := identifierCgroupV2MemoryMax, identifierCgroupV1MemoryLimit
	for _, c := range []struct {
		name            string
		files           map[string]string
		v2Denied        bool
		soft, container uint64
		path            string
		reads           []string
		errNames        []string
	}{
		{name: "v2-13Gi", files: map[string]string{v2: "13958643712\n"}, soft: 11166914969, container: 13958643712, path: v2, reads: []string{v2}},
		{name: "v2-rounds-down", files: map[string]string{v2: "1000000001"}, soft: 800000000, container: 1000000001, path: v2, reads: []string{v2}},
		{name: "v2-whitespace", files: map[string]string{v2: " \t4096 \n"}, soft: 3276, container: 4096, path: v2, reads: []string{v2}},
		{name: "v2-max", files: map[string]string{v2: "max\n", v1: "1000"}, path: v2, reads: []string{v2}},
		{name: "v2-empty", files: map[string]string{v2: ""}, path: v2, reads: []string{v2}, errNames: []string{v2}},
		{name: "v2-garbage", files: map[string]string{v2: "13G\n", v1: "1000"}, path: v2, reads: []string{v2}, errNames: []string{v2}},
		{name: "v2-unreadable", files: map[string]string{v1: "1000"}, v2Denied: true, path: v2, reads: []string{v2}, errNames: []string{v2}},
		{name: "v1-16Gi", files: map[string]string{v1: "17179869184\n"}, soft: 13743895347, container: 17179869184, path: v1, reads: []string{v2, v1}},
		{name: "v1-no-limit", files: map[string]string{v1: "9223372036854771712\n"}, path: v1, reads: []string{v2, v1}},
		{name: "v1-garbage", files: map[string]string{v1: "-1\n"}, path: v1, reads: []string{v2, v1}, errNames: []string{v1}},
		{name: "neither-file", path: v1, reads: []string{v2, v1}, errNames: []string{v2, v1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var reads []string
			read := func(path string) ([]byte, error) {
				reads = append(reads, path)
				if path == v2 && c.v2Denied {
					return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
				}
				text, ok := c.files[path]
				if !ok {
					return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
				}
				return []byte(text), nil
			}
			soft, container, path, err := identifierSoftMemoryLimit(read)
			if soft != c.soft || container != c.container || path != c.path || !slices.Equal(reads, c.reads) {
				t.Errorf("soft=%d container=%d path=%s reads=%v, want soft=%d container=%d path=%s reads=%v",
					soft, container, path, reads, c.soft, c.container, c.path, c.reads)
			}
			if (err != nil) != (c.errNames != nil) {
				t.Fatalf("err=%v, want an error: %t", err, c.errNames != nil)
			}
			for _, name := range c.errNames {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("error %q does not name %s", err, name)
				}
			}
		})
	}
}
