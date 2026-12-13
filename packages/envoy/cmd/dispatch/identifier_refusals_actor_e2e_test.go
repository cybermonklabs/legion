//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Synthetic sessions for row 1 seeds. A seed names actorRowSeedSession so that nothing
// it writes carries a value the case under test sends.
const (
	actorRowSeedSession  = "0195d1a0-3242-7000-8000-00000000a001"
	actorRowOtherSession = "0195d1a0-3242-7000-8000-00000000a002"
)

type actorRowSpec struct {
	id      string
	method  string
	pattern string
	field   string
	branch  string
	build   func(c *actorRowCase) identifierBuiltRequest
}

type actorRowCase struct {
	t          *testing.T
	env        *identifierCaseEnv
	entry      identifierInventoryEntry
	form       string
	stack      *identifierRoleStack
	project    string
	actorID    string
	sideTokens []identifierSideTokenPair
	tag        string
	seeds      []actorRowSeed
}

func (c *actorRowCase) recordSeed(source, value string) {
	c.seeds = append(c.seeds, actorRowSeed{source: source, value: value})
}

var (
	actorRowInvOnce sync.Once
	actorRowInvByID map[string]identifierInventoryEntry
	actorRowSeedSeq atomic.Int64
)

// actorRowLoadInventory reads the inventory at registration time: each builder registers
// exactly the forms its entry names, so a form the inventory adds or drops is followed here.
func actorRowLoadInventory() map[string]identifierInventoryEntry {
	actorRowInvOnce.Do(func() {
		path := filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", "identifier-inventory.json")
		data, err := os.ReadFile(path)
		if err != nil {
			panic(fmt.Sprintf("actorRowLoadInventory read %s: %v", path, err))
		}
		var inv identifierInventoryFile
		if err := json.Unmarshal(data, &inv); err != nil {
			panic(fmt.Sprintf("actorRowLoadInventory decode %s: %v", path, err))
		}
		actorRowInvByID = make(map[string]identifierInventoryEntry, len(inv.Entries))
		for _, e := range inv.Entries {
			actorRowInvByID[e.ID] = e
		}
	})
	return actorRowInvByID
}

func actorRowFormsFor(id string) []string {
	entry, ok := actorRowLoadInventory()[id]
	if !ok {
		panic("actorRowFormsFor: unknown inventory id " + id)
	}
	// Ordinary, LF, CRLF and the already-refused compat forms run before the control forms, so a
	// lone-CR write H still accepts at the tests-only commit cannot change shared state (the
	// delivery settings row, a project's settings) before a B-to-H comparison reads it.
	required := requiredFormsForEntry(entry)
	var forms []string
	add := func(f string) {
		if slices.Contains(required, f) && !slices.Contains(forms, f) {
			forms = append(forms, f)
		}
	}
	add("ordinary")
	add("lf")
	add("crlf")
	for _, c := range entry.Compat {
		add(c.Form)
	}
	for _, f := range required {
		add(f)
	}
	return forms
}

func actorRowRegister(specs []actorRowSpec) {
	for _, spec := range specs {
		key := identifierEntryKey{Method: spec.method, Pattern: spec.pattern, Field: spec.field, Branch: spec.branch}
		build := spec.build
		registerIdentifierEntryBuilder(spec.id, key, actorRowFormsFor(spec.id), func(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
			t.Helper()
			return build(actorRowNewCase(t, env, entry, form))
		})
	}
}

func actorRowNewCase(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) *actorRowCase {
	t.Helper()
	val, tokens := actorRowValueAndTokens(entry.ID, entry.Field, form)
	return &actorRowCase{
		t:          t,
		env:        env,
		entry:      entry,
		form:       form,
		stack:      env.Stack,
		project:    actorRowProjectKey(entry.ID, env.Seq),
		actorID:    val,
		sideTokens: tokens,
		tag:        strings.ToLower(actorRowShortTag(entry.ID, form)),
	}
}

func actorRowShortTag(id, form string) string {
	sum := sha256.Sum256([]byte(id + "|" + form))
	return strings.ToUpper(hex.EncodeToString(sum[:4]))
}

// actorRowValueAndTokens is the body actor id a form sends, with distinct side tokens per entry
// and form around each lone CR. Clean forms carry no side token, so no ordinary write can put a
// token in a later refusal case's log window.
func actorRowValueAndTokens(id, field, form string) (string, []identifierSideTokenPair) {
	tag := actorRowShortTag(id, form)
	left := "AR1L" + tag
	right := "AR1R" + tag
	switch form {
	case "ordinary":
		return "sess-ord-" + strings.ToLower(tag), nil
	case "lf":
		return "sess-lf-" + strings.ToLower(tag) + "\nend", nil
	case "crlf":
		return "sess-crlf-" + strings.ToLower(tag) + "\r\nend", nil
	case "leading":
		return "\r" + right, []identifierSideTokenPair{{FieldID: field, Right: right}}
	case "trailing":
		return left + "\r", []identifierSideTokenPair{{FieldID: field, Left: left}}
	case "only":
		return "\r", nil
	default:
		return left + "\r" + right, []identifierSideTokenPair{{FieldID: field, Left: left, Right: right}}
	}
}

// actorRowProjectKey gives each case a project of its own, named alike on B and H (both build a
// case with one Seq), so each case's issue keys and per-project counts start equal on both.
func actorRowProjectKey(entryID string, seq int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", entryID, seq)))
	return "AR" + strings.ToUpper(hex.EncodeToString(sum[:4]))
}

func (c *actorRowCase) isLoneCRForm() bool {
	switch c.form {
	case "leading", "interior", "trailing", "only":
		return true
	}
	return false
}

func (c *actorRowCase) isControlForm() bool {
	return c.entry.Control != nil && slices.Contains(c.entry.Control.Forms, c.form)
}

func (c *actorRowCase) isAnsweredByForm() bool {
	_, ok := c.entry.AnsweredBy[c.form]
	return ok
}

func (c *actorRowCase) actorMap() map[string]string {
	return map[string]string{"kind": "session", "id": c.actorID}
}

func actorRowSession(id string) map[string]string {
	return map[string]string{"kind": "session", "id": id}
}

// seedActorID is who a seed writes as when the case's own actor must own the seeded object: the
// case's actor for a clean form, and the seed session for a lone-CR form, whose ownership the seed
// then assigns in storage (a legacy row the warning build stored), never through a write path
// enforcement refuses.
func (c *actorRowCase) seedActorID() string {
	if c.isLoneCRForm() {
		return actorRowSeedSession
	}
	return c.actorID
}

func (c *actorRowCase) needsOwnershipRewrite() bool {
	return c.isLoneCRForm() && c.form != "only"
}

func (c *actorRowCase) extraTables() []string {
	var tables []string
	for _, eff := range c.entry.Effects {
		if strings.Contains(eff, ":") || eff == "blobs" {
			continue
		}
		if isSafeSQLIdent(eff) && !slices.Contains(tables, eff) {
			tables = append(tables, eff)
		}
	}
	return tables
}

func (c *actorRowCase) expectWarning() (bool, string, string) {
	route := c.entry.Method + " " + c.entry.Pattern
	switch {
	case c.isAnsweredByForm():
		target := actorRowLoadInventory()[c.entry.AnsweredBy[c.form]]
		return true, route, inventoryFieldWord(target.Field)
	case c.isControlForm():
		return true, route, "actor.id"
	}
	return false, "", ""
}

type actorRowReq struct {
	path    string
	body    any
	raw     string
	headers http.Header
	cred    identifierCredentialKind
	sources []actorRowSource
	stored  func(*testing.T, *identifierRoleStack, httpAnswer)
}

func (c *actorRowCase) built(r actorRowReq) identifierBuiltRequest {
	c.t.Helper()
	raw := r.raw
	if r.body != nil {
		b, err := json.Marshal(r.body)
		if err != nil {
			c.t.Fatalf("marshal body for %s: %v", c.entry.ID, err)
		}
		raw = string(b)
	}
	cred := r.cred
	if cred == "" {
		cred = credSharedAgent
	}
	warn, wRoute, wField := c.expectWarning()
	req := identifierBuiltRequest{
		Method:               c.entry.Method,
		Path:                 r.path,
		Body:                 raw,
		Headers:              r.headers,
		Credential:           cred,
		SideTokens:           c.sideTokens,
		ExtraTables:          c.extraTables(),
		ExpectWarning:        warn,
		ExpectedWarningRoute: wRoute,
		ExpectedWarningField: wField,
		IDPaths:              map[string]string{},
		TimestampPaths:       map[string]identifierTimestampBinding{},
	}
	if c.isControlForm() {
		stored := r.stored
		if stored == nil {
			stored = c.storedEventActor()
		}
		req.AfterWarningWrite = stored
	}
	sources := append(slices.Clone(r.sources), actorRowEventSources...)
	var seededAt time.Time
	if err := c.stack.Pool.QueryRow(context.Background(), `SELECT clock_timestamp()`).Scan(&seededAt); err != nil {
		c.t.Fatalf("read %s clock after seeding %s/%s: %v", c.stack.Role, c.entry.ID, c.form, err)
	}
	actorRowRecords.Store(actorRowRecordKey{stack: c.stack, id: c.entry.ID, form: c.form, seq: c.env.Seq}, &actorRowRecord{
		project:  c.project,
		tag:      c.tag,
		seeds:    slices.Clone(c.seeds),
		seededAt: seededAt,
	})
	id, form, seq := c.entry.ID, c.form, c.env.Seq
	req.AfterComparison = func(t *testing.T, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
		t.Helper()
		left := actorRowTakeRecord(t, leftStack, id, form, seq)
		right := actorRowTakeRecord(t, rightStack, id, form, seq)
		actorRowBindDifferences(t, built, leftStack, rightStack, left, right, leftAns, rightAns, binder, sources)
	}
	return req
}

// storedEventActor proves the warning build stored the exact lone-CR actor.id it accepted: the
// write's event records the actor as sent.
func (c *actorRowCase) storedEventActor() func(*testing.T, *identifierRoleStack, httpAnswer) {
	return c.storedCount(`SELECT count(*) FROM events WHERE actor->>'id' = $1`, c.actorID)
}

func (c *actorRowCase) storedCount(query string, args ...any) func(*testing.T, *identifierRoleStack, httpAnswer) {
	id := c.entry.ID
	return func(t *testing.T, stack *identifierRoleStack, _ httpAnswer) {
		t.Helper()
		var n int
		if err := stack.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
			t.Fatalf("read %s storage of %s: %v", stack.Role, id, err)
		}
		if n == 0 {
			t.Fatalf("%s stored no row holding the accepted actor.id for %s", stack.Role, id)
		}
	}
}

func (c *actorRowCase) storedAbsent(query string, args ...any) func(*testing.T, *identifierRoleStack, httpAnswer) {
	id := c.entry.ID
	return func(t *testing.T, stack *identifierRoleStack, _ httpAnswer) {
		t.Helper()
		var n int
		if err := stack.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
			t.Fatalf("read %s storage of %s: %v", stack.Role, id, err)
		}
		if n != 0 {
			t.Fatalf("%s retained %d rows after %s", stack.Role, n, id)
		}
	}
}

// actorRowRecordKey names one build of one case on one stack. B and H build a case with one Seq,
// so the comparison finds both programs' records of the case it compares.
type actorRowRecordKey struct {
	stack *identifierRoleStack
	id    string
	form  string
	seq   int64
}

type actorRowSeed struct {
	source string
	value  string
}

// actorRowRecord is what one build of a case wrote before its request: the project and tag every
// row it owns is found by, each value its seeds created in order, and the database's clock once
// they had, which divides the times its seeds wrote from the times its request wrote.
type actorRowRecord struct {
	project  string
	tag      string
	seeds    []actorRowSeed
	seededAt time.Time
}

var actorRowRecords sync.Map

func actorRowTakeRecord(t *testing.T, stack *identifierRoleStack, id, form string, seq int64) *actorRowRecord {
	t.Helper()
	value, ok := actorRowRecords.LoadAndDelete(actorRowRecordKey{stack: stack, id: id, form: form, seq: seq})
	if !ok {
		t.Fatalf("no seed record of %s/%s (seq %d) on %s", id, form, seq, stack.Role)
	}
	return value.(*actorRowRecord)
}

// actorRowBindDifferences binds each scalar that differs between B's and H's answers. A value one
// of the case's own seeds created binds to its counterpart from the other program's seeds, in seed
// order. Any other value binds only where a row this case owns in each program's own database
// holds it, from the sources the builder declared: an id as a generated id, a time as written by
// the request when both sides wrote it after their seeds (the comparator holds it to the
// operation window) and as preexisting when both sides wrote it before. A value no source holds
// for this case stays unbound, and the comparator reports it.
func actorRowBindDifferences(
	t *testing.T,
	built *identifierBuiltRequest,
	leftStack, rightStack *identifierRoleStack,
	left, right *actorRowRecord,
	leftAns, rightAns httpAnswer,
	binder *identifierIDBinder,
	sources []actorRowSource,
) {
	t.Helper()
	if len(left.seeds) != len(right.seeds) {
		t.Fatalf("%s seeded %d values and %s %d", leftStack.Role, len(left.seeds), rightStack.Role, len(right.seeds))
	}
	seedPairs := map[string]actorRowSeed{}
	for i := range left.seeds {
		l, r := left.seeds[i], right.seeds[i]
		if l.source != r.source {
			t.Fatalf("seed %d is %s on %s and %s on %s", i, l.source, leftStack.Role, r.source, rightStack.Role)
		}
		if l.value == r.value {
			continue
		}
		if err := binder.BindPair(l.value, r.value, l.source); err != nil {
			t.Fatalf("bind seed %d (%s): %v", i, l.source, err)
		}
		seedPairs[l.value] = r
	}
	if len(leftAns.body) == 0 || len(rightAns.body) == 0 {
		return
	}
	lVal, lErr := decodeStrictJSON(leftAns.body)
	rVal, rErr := decodeStrictJSON(rightAns.body)
	if lErr != nil || rErr != nil {
		return
	}
	bindScalar := func(path, ls, rs string) {
		if seed, ok := seedPairs[ls]; ok && seed.value == rs {
			built.IDPaths[path] = seed.source
			return
		}
		lt, ltErr := time.Parse(time.RFC3339Nano, ls)
		rt, rtErr := time.Parse(time.RFC3339Nano, rs)
		if ltErr == nil && rtErr == nil {
			for _, src := range sources {
				if !src.time || !actorRowOwnsValue(t, leftStack, left, src, lt) || !actorRowOwnsValue(t, rightStack, right, src, rt) {
					continue
				}
				leftWritten, rightWritten := !lt.Before(left.seededAt), !rt.Before(right.seededAt)
				if leftWritten != rightWritten {
					return
				}
				built.TimestampPaths[path] = identifierTimestampBinding{
					SourceColumn:  src.label(),
					LeftExpected:  lt,
					RightExpected: rt,
					Preexisting:   !leftWritten,
				}
				return
			}
			return
		}
		for _, src := range sources {
			if src.time || !actorRowOwnsValue(t, leftStack, left, src, ls) || !actorRowOwnsValue(t, rightStack, right, src, rs) {
				continue
			}
			if err := binder.BindPair(ls, rs, src.label()); err != nil {
				t.Fatalf("bind %s (%s): %v", path, src.label(), err)
			}
			built.IDPaths[path] = src.label()
			return
		}
	}
	var walk func(path string, l, r any)
	walk = func(path string, l, r any) {
		switch lv := l.(type) {
		case map[string]any:
			rv, ok := r.(map[string]any)
			if !ok {
				return
			}
			keys := make([]string, 0, len(lv))
			for k := range lv {
				if _, has := rv[k]; has {
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(path+"."+k, lv[k], rv[k])
			}
		case []any:
			rv, ok := r.([]any)
			if !ok || len(lv) != len(rv) {
				return
			}
			for i := range lv {
				walk(fmt.Sprintf("%s[%d]", path, i), lv[i], rv[i])
			}
		default:
			if jsonEqualExact(l, r) {
				return
			}
			ls, lok := jsonScalarString(l)
			rs, rok := jsonScalarString(r)
			if lok && rok && ls != "" && rs != "" {
				bindScalar(path, ls, rs)
			}
		}
	}
	walk("$", lVal, rVal)
}

// actorRowSource names a column a generated JSON value of an answer comes from.
type actorRowSource struct {
	table  string
	column string
	time   bool
	expr   string
}

func (s actorRowSource) label() string {
	return s.table + "." + s.column
}

const (
	actorRowCaseIssues    = `(SELECT key FROM issues WHERE project_key = $2)`
	actorRowCaseArtifacts = `(SELECT id FROM artifacts WHERE project_key = $2 OR issue_key IN ` + actorRowCaseIssues +
		` OR (session_id IS NOT NULL AND name ILIKE '%' || $3 || '%'))`
	actorRowCaseAsks     = `(SELECT id FROM asks WHERE issue_key IN ` + actorRowCaseIssues + ` OR artifact_id IN ` + actorRowCaseArtifacts + `)`
	actorRowCaseComments = `(SELECT id FROM comments WHERE issue_key IN ` + actorRowCaseIssues + ` OR artifact_id IN ` + actorRowCaseArtifacts + `)`
	actorRowCaseMessages = `(SELECT id FROM messages WHERE issue_key IN ` + actorRowCaseIssues + ` OR target ILIKE '%' || $3 || '%' OR id::text = ANY($4))`
	actorRowCaseResults  = `(SELECT id FROM check_results WHERE issue_key IN ` + actorRowCaseIssues + `)`
	actorRowCaseWorkflow = `(SELECT id FROM workflow_nodes WHERE id LIKE '%' || $2 || '%' OR attributes::text LIKE '%' || $2 || '%')`
)

// actorRowOwnedBy is, for each table a source reads, the rows that belong to one case: $2 is the
// case's project key, $3 its tag, which the names and ids of the global rows it writes carry, and
// $4 the values its seeds created, which name the direct messages it wrote to another session.
var actorRowOwnedBy = map[string]string{
	"issues":                   `project_key = $2`,
	"projects":                 `key = $2 OR key = 'AP' || substr($2, 3)`,
	"artifacts":                `id IN ` + actorRowCaseArtifacts,
	"artifact_versions":        `artifact_id IN ` + actorRowCaseArtifacts,
	"artifact_deletions":       `artifact_id IN ` + actorRowCaseArtifacts,
	"artifact_reviews":         `artifact_id IN ` + actorRowCaseArtifacts,
	"events":                   `issue_key IN ` + actorRowCaseIssues + ` OR project_key = $2 OR artifact_id IN ` + actorRowCaseArtifacts + ` OR payload::text ILIKE '%' || $3 || '%'`,
	"asks":                     `id IN ` + actorRowCaseAsks,
	"ask_followers":            `ask_id IN ` + actorRowCaseAsks,
	"comments":                 `id IN ` + actorRowCaseComments,
	"comment_deliveries":       `comment_id IN ` + actorRowCaseComments,
	"messages":                 `id IN ` + actorRowCaseMessages,
	"message_deliveries":       `message_id IN ` + actorRowCaseMessages,
	"check_results":            `id IN ` + actorRowCaseResults,
	"check_result_retractions": `result_id IN ` + actorRowCaseResults,
	"graph_nodes":              `project_key = $2`,
	"graph_tuples":             `(from_kind, from_id) IN (SELECT kind, id FROM graph_nodes WHERE project_key = $2)`,
	"handoffs":                 `issue_key IN ` + actorRowCaseIssues,
	"project_controllers":      `project_key = $2`,
	"architecture_sources":     `project_key = $2`,
	"spec_sources":             `project_key = $2`,
	"legion_settings":          `project = $2`,
	"delivery_settings":        `singleton`,
	"delivery_session_groups":  `name ILIKE '%' || $3 || '%'`,
	"priority_nodes":           `id ILIKE '%' || $3 || '%'`,
	"priority_tuples":          `from_id ILIKE '%' || $3 || '%'`,
	"workflow_nodes":           `id IN ` + actorRowCaseWorkflow,
	"workflow_tuples":          `from_id IN ` + actorRowCaseWorkflow,
}

func actorRowOwnsValue(t *testing.T, stack *identifierRoleStack, rec *actorRowRecord, src actorRowSource, val any) bool {
	t.Helper()
	owned, ok := actorRowOwnedBy[src.table]
	if !ok || !isSafeSQLIdent(src.table) || !isSafeSQLIdent(src.column) {
		t.Fatalf("source %s has no ownership rule", src.label())
	}
	expr := src.column
	if src.expr != "" {
		expr = src.expr
	}
	cmp := expr + `::text = $1::text`
	if src.time {
		cmp = expr + ` = $1::timestamptz`
	}
	var found bool
	// $2-$4 are typed before the rule reads them: a rule that names none of them (the delivery
	// settings' singleton) leaves Postgres no other place to infer their types from.
	query := fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE $2::text IS NOT NULL AND $3::text IS NOT NULL AND $4::text[] IS NOT NULL AND %s AND (%s))`, src.table, cmp, owned)
	seeded := make([]string, 0, len(rec.seeds))
	for _, seed := range rec.seeds {
		seeded = append(seeded, seed.value)
	}
	if err := stack.Pool.QueryRow(context.Background(), query, val, rec.project, rec.tag, seeded).Scan(&found); err != nil {
		t.Fatalf("read %s ownership of %s: %v", stack.Role, src.label(), err)
	}
	return found
}

func actorRowID(table, col string) actorRowSource {
	return actorRowSource{table: table, column: col}
}

func actorRowTimes(table string, cols ...string) []actorRowSource {
	out := make([]actorRowSource, 0, len(cols))
	for _, col := range cols {
		out = append(out, actorRowSource{table: table, column: col, time: true})
	}
	return out
}

func actorRowJoin(groups ...[]actorRowSource) []actorRowSource {
	var out []actorRowSource
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

var (
	actorRowEventSources = actorRowJoin(
		[]actorRowSource{actorRowID("events", "id")},
		actorRowTimes("events", "created_at"),
	)
	actorRowArtifactSources = actorRowJoin(
		[]actorRowSource{actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id")},
		actorRowTimes("artifacts", "created_at"),
		actorRowTimes("artifact_versions", "created_at"),
		actorRowTimes("artifact_deletions", "deleted_at"),
	)
	actorRowAskSources = actorRowJoin(
		[]actorRowSource{actorRowID("asks", "id"), actorRowID("artifacts", "id")},
		actorRowTimes("asks", "created_at", "edited_at"),
		[]actorRowSource{
			{table: "asks", column: "resolution", time: true, expr: "(resolution->>'at')::timestamptz"},
			{table: "ask_followers", column: "since", time: true},
		},
	)
	actorRowCommentSources = actorRowJoin(
		[]actorRowSource{
			actorRowID("comments", "id"), actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id"),
			actorRowID("comment_deliveries", "envelope_id"),
		},
		actorRowTimes("comments", "created_at", "edited_at", "deleted_at", "resolved_at"),
		actorRowTimes("comment_deliveries", "created_at", "claimed_at"),
	)
	actorRowMessageSources = actorRowJoin(
		[]actorRowSource{actorRowID("messages", "id"), actorRowID("message_deliveries", "envelope_id")},
		actorRowTimes("messages", "created_at", "edited_at", "deleted_at"),
		actorRowTimes("message_deliveries", "created_at", "claimed_at", "accepted_at"),
	)
	actorRowIssueSources = actorRowJoin(
		[]actorRowSource{actorRowID("artifacts", "id")},
		actorRowTimes("issues", "created_at", "updated_at", "claimed_at"),
	)
	actorRowGraphSources = actorRowJoin(
		[]actorRowSource{
			actorRowID("graph_nodes", "id"),
			{table: "graph_nodes", column: "address", expr: "'dispatch://' || kind || '/' || id"},
			actorRowID("graph_tuples", "seq"),
		},
		actorRowTimes("graph_nodes", "made_at"),
		actorRowTimes("graph_tuples", "at"),
	)
	actorRowResultSources = actorRowJoin(
		[]actorRowSource{actorRowID("check_results", "id"), actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id")},
		actorRowTimes("check_results", "created_at"),
		actorRowTimes("check_result_retractions", "created_at"),
	)
	actorRowProjectSources = actorRowJoin(
		actorRowTimes("projects", "created_at"),
		actorRowTimes("project_controllers", "written_at"),
		actorRowTimes("architecture_sources", "created_at", "last_sync_at"),
		actorRowTimes("spec_sources", "created_at", "updated_at"),
		actorRowTimes("delivery_settings", "updated_at"),
		actorRowTimes("legion_settings", "updated_at"),
	)
	actorRowSessionGroupSources = actorRowJoin(
		[]actorRowSource{actorRowID("delivery_session_groups", "id")},
		actorRowTimes("delivery_session_groups", "created_at", "updated_at"),
	)
	actorRowPrioritySources = actorRowJoin(
		[]actorRowSource{actorRowID("priority_nodes", "id")},
		actorRowTimes("priority_nodes", "made_at"),
		actorRowTimes("priority_tuples", "at"),
	)
	actorRowWorkflowSources = actorRowJoin(
		[]actorRowSource{actorRowID("workflow_nodes", "id")},
		actorRowTimes("workflow_nodes", "made_at"),
		actorRowTimes("workflow_tuples", "at"),
	)
	actorRowHandoffSources = actorRowJoin(
		[]actorRowSource{actorRowID("handoffs", "id")},
		actorRowTimes("handoffs", "created_at"),
	)
	actorRowReviewSources = actorRowJoin(
		[]actorRowSource{actorRowID("artifact_reviews", "id"), actorRowID("asks", "id"), actorRowID("artifacts", "id"), actorRowID("artifact_versions", "id")},
		actorRowTimes("artifact_reviews", "created_at"),
		actorRowTimes("asks", "created_at"),
		actorRowTimes("artifact_versions", "created_at"),
	)
)

// --- Seeds: ordinary API writes, with direct SQL only to give a seeded object a lone-CR owner. ---

func (c *actorRowCase) seedCall(method, path string, body any, cred identifierCredentialKind, wantStatuses ...int) httpAnswer {
	c.t.Helper()
	var raw string
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("seed marshal %s %s: %v", method, path, err)
		}
		raw = string(b)
	}
	h := c.stack.credentialHeaders(c.t, cred, method, path)
	h.Set("User-Agent", fmt.Sprintf("ar1-seed-%d", actorRowSeedSeq.Add(1)))
	ans := doHTTPRequest(c.t, c.stack.DirectHTTP, method, c.stack.Process.url(path), idRefCanonicalHost, h, raw)
	if !slices.Contains(wantStatuses, ans.status) {
		c.t.Fatalf("seed %s %s (%s/%s on %s): status=%d want %v body=%s",
			method, path, c.entry.ID, c.form, c.stack.Role, ans.status, wantStatuses, string(ans.body))
	}
	return ans
}

func (c *actorRowCase) seedSQL(query string, args ...any) {
	c.t.Helper()
	if _, err := c.stack.Pool.Exec(context.Background(), query, args...); err != nil {
		c.t.Fatalf("seed SQL for %s/%s on %s: %v", c.entry.ID, c.form, c.stack.Role, err)
	}
}

func (c *actorRowCase) ensureProject() string {
	c.t.Helper()
	c.stack.ensureSeedProject(c.t, c.project)
	return c.project
}

type actorRowIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

const actorRowSpecText = "alpha beta\n\ngamma delta\n"

func (c *actorRowCase) seedIssue() actorRowIssue {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": c.ensureProject(),
		"title":   "Actor row seed issue",
		"spec":    actorRowSpecText,
		"actor":   actorRowSession(actorRowSeedSession),
	}, credPersonalPerson, http.StatusCreated)
	var out actorRowIssue
	if err := json.Unmarshal(ans.body, &out); err != nil || out.Key == "" {
		c.t.Fatalf("decode seeded issue: err=%v body=%s", err, string(ans.body))
	}
	c.recordSeed("issues.key", out.Key)
	c.recordSeed("artifacts.id", out.PrimaryArtifactID)
	return out
}

func (c *actorRowCase) seedIssueTodo() actorRowIssue {
	c.t.Helper()
	issue := c.seedIssue()
	c.seedCall(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"status": "todo",
		"actor":  actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusOK)
	return issue
}

type actorRowArtifact struct {
	ID   string
	Slug string
	Name string
}

func (c *actorRowCase) seedDoc(ownerPath, name, content string) actorRowArtifact {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, ownerPath+"/artifacts", map[string]any{
		"name":    name,
		"content": content,
		"actor":   actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	var resp struct {
		ID       string `json:"id"`
		Slug     string `json:"slug"`
		Name     string `json:"name"`
		Artifact *struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
			Name string `json:"name"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(ans.body, &resp); err != nil {
		c.t.Fatalf("decode seeded artifact: %v (body=%s)", err, string(ans.body))
	}
	seeded := actorRowArtifact{ID: resp.ID, Slug: resp.Slug, Name: resp.Name}
	if resp.Artifact != nil && resp.Artifact.ID != "" {
		seeded = actorRowArtifact{ID: resp.Artifact.ID, Slug: resp.Artifact.Slug, Name: resp.Artifact.Name}
	}
	if seeded.ID == "" {
		c.t.Fatalf("seeded artifact missing id: %s", string(ans.body))
	}
	c.recordSeed("artifacts.id", seeded.ID)
	return seeded
}

func (c *actorRowCase) seedIssueDoc(issueKey, name string) actorRowArtifact {
	return c.seedDoc("/api/v1/issues/"+issueKey, name, "# Seed document\n\nalpha beta\n")
}

func (c *actorRowCase) seedProjectDoc(name string) actorRowArtifact {
	return c.seedDoc("/api/v1/projects/"+c.ensureProject(), name, "# Seed document\n\nalpha beta\n")
}

func (c *actorRowCase) docName(prefix string) string {
	return fmt.Sprintf("%s-%s.md", prefix, strings.ToLower(actorRowShortTag(c.entry.ID, c.form)))
}

func (c *actorRowCase) rewriteAuthor(table, id string) {
	c.t.Helper()
	if !c.needsOwnershipRewrite() {
		return
	}
	c.seedSQL(fmt.Sprintf(`UPDATE %s SET author = $1::jsonb WHERE id = $2::uuid`, table), actorRowMarshal(c.t, c.actorMap()), id)
}

func (c *actorRowCase) seedAsk(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": "Should this batch ship today?",
		"actor":    actorRowSession(author),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("asks.id", id)
	if owned {
		c.rewriteAuthor("asks", id)
	}
	return id
}

func (c *actorRowCase) seedComment(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":  "Seeded comment body.",
		"actor": actorRowSession(author),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("comments.id", id)
	if owned {
		c.rewriteAuthor("comments", id)
	}
	return id
}

func (c *actorRowCase) seedResolvedComment(issueKey string) string {
	c.t.Helper()
	id := c.seedComment(issueKey, false)
	c.seedCall(http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{
		"actor": actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusOK)
	return id
}

func (c *actorRowCase) seedSuggestion(issueKey string) string {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":       "Suggested wording",
		"anchor":     map[string]any{"artifact": "spec", "quote": "alpha beta"},
		"suggestion": map[string]string{"replace_with": "omega"},
		"actor":      actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("comments.id", id)
	return id
}

func (c *actorRowCase) seedMessage(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body":  "Seeded message body.",
		"actor": actorRowSession(author),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("messages.id", id)
	if owned {
		c.rewriteAuthor("messages", id)
	}
	return id
}

// seedMentionedComment writes a comment mentioning actorRowOtherSession, which the stack's
// listener knows, so attempt 1 is a real delivery that session owns.
func (c *actorRowCase) seedMentionedComment(issueKey string) (commentID, target string) {
	c.t.Helper()
	c.stack.ensureListenerSession(c.t, actorRowOtherSession)
	target = "session:" + actorRowOtherSession
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":     "A question for the other session.",
		"mentions": []map[string]string{{"target": target}},
		"delivery": "steer",
		"actor":    actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	commentID = actorRowExtractID(c.t, ans.body)
	c.recordSeed("comments.id", commentID)
	return commentID, target
}

// seedTargetedMessage writes an issue message targeting actorRowOtherSession, which the stack's
// listener knows, so attempt 1 is a real delivery that session owns.
func (c *actorRowCase) seedTargetedMessage(issueKey string) string {
	c.t.Helper()
	c.stack.ensureListenerSession(c.t, actorRowOtherSession)
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", map[string]any{
		"body":     "A message for the other session.",
		"target":   "session:" + actorRowOtherSession,
		"delivery": "steer",
		"actor":    actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("messages.id", id)
	return id
}

// seedDirectMessage writes a person's direct message to actorRowOtherSession, which the stack's
// listener knows, so the send's own first attempt is that session's. No session id holding a
// control character can own a delivery (model.ParseRoute), so every form of an accept is sent
// against this delivery a clean session owns.
func (c *actorRowCase) seedDirectMessage() string {
	c.t.Helper()
	c.stack.ensureListenerSession(c.t, actorRowOtherSession)
	ans := c.seedCall(http.MethodPost, "/api/v1/agents/"+url.PathEscape(actorRowOtherSession)+"/messages", map[string]any{
		"body":     "A direct message from the person.",
		"delivery": "steer",
	}, credPersonCookie, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("messages.id", id)
	return id
}

func (c *actorRowCase) seedSessionGroup() string {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name":     fmt.Sprintf("seed-grp-%s-%d", strings.ToLower(actorRowShortTag(c.entry.ID, c.form)), c.env.Seq),
		"sessions": []string{fmt.Sprintf("seed-member-%s-%d", strings.ToLower(actorRowShortTag(c.entry.ID, c.form)), c.env.Seq)},
		"actor":    actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	c.recordSeed("delivery_session_groups.id", id)
	return id
}

func (c *actorRowCase) priorityID(prefix string) string {
	return fmt.Sprintf("%s-%s-%d", prefix, strings.ToLower(actorRowShortTag(c.entry.ID, c.form)), c.env.Seq)
}

func (c *actorRowCase) seedPriority() string {
	c.t.Helper()
	id := c.priorityID("seed")
	c.seedCall(http.MethodPost, "/api/v1/priorities", map[string]any{
		"id":    id,
		"title": "Seed priority",
		"actor": actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	c.recordSeed("priority_nodes.id", id)
	return id
}

const actorRowVerificationDoc = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe suite passes.\n:::\n"

func (c *actorRowCase) seedVerificationIssue() actorRowIssue {
	c.t.Helper()
	issue := c.seedIssue()
	c.seedDoc("/api/v1/issues/"+issue.Key, "verification.md", actorRowVerificationDoc)
	return issue
}

func actorRowResultBody(actor map[string]string) map[string]any {
	return map[string]any{
		"check":            "k1",
		"surface":          "cli",
		"run":              "go test ./...",
		"observed":         "every test passed",
		"commit":           idRefGitHubCommit,
		"negative_control": "broke the check and watched it fail",
		"verdict":          "pass",
		"actor":            actor,
	}
}

func (c *actorRowCase) seedResult(issueKey string, owned bool) string {
	c.t.Helper()
	author := actorRowSeedSession
	if owned {
		author = c.seedActorID()
	}
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/results", actorRowResultBody(actorRowSession(author)), credSharedAgent, http.StatusCreated)
	id := actorRowExtractID(c.t, ans.body)
	if owned && c.needsOwnershipRewrite() {
		c.seedSQL(`UPDATE check_results SET session = $1, actor = $2::jsonb WHERE id = $3::uuid`,
			c.actorID, actorRowMarshal(c.t, c.actorMap()), id)
	}
	c.recordSeed("check_results.id", id)
	return id
}

type actorRowLens struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

func (c *actorRowCase) seedLens(issueKey, kind string) actorRowLens {
	c.t.Helper()
	ans := c.seedCall(http.MethodPost, "/api/v1/issues/"+issueKey+"/lenses", map[string]any{
		"on":    "dispatch://" + issueKey + "/spec",
		"kind":  kind,
		"actor": actorRowSession(actorRowSeedSession),
	}, credSharedAgent, http.StatusCreated)
	var out actorRowLens
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		c.t.Fatalf("decode seeded lens: err=%v body=%s", err, string(ans.body))
	}
	c.recordSeed("graph_nodes.id", out.ID)
	c.recordSeed("graph_nodes.address", out.Address)
	return out
}

// multipartUpload is an upload's multipart body: a name, the actor as a form field or in the
// query (where the v1 reader's r.FormValue takes the query first), and one file part.
func (c *actorRowCase) multipartUpload(ownerPath, name, fileType, fileContent string, actorInQuery bool) (string, string, http.Header) {
	c.t.Helper()
	actorJSON := actorRowMarshal(c.t, c.actorMap())
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("name", name); err != nil {
		c.t.Fatal(err)
	}
	if !actorInQuery {
		if err := mw.WriteField("actor", actorJSON); err != nil {
			c.t.Fatal(err)
		}
	}
	partHeader := make(textproto.MIMEHeader)
	partHeader.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, name))
	partHeader.Set("Content-Type", fileType)
	part, err := mw.CreatePart(partHeader)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := part.Write([]byte(fileContent)); err != nil {
		c.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		c.t.Fatal(err)
	}
	path := ownerPath + "/artifacts"
	if actorInQuery {
		path += "?actor=" + url.QueryEscape(actorJSON)
	}
	return path, buf.String(), http.Header{"Content-Type": {mw.FormDataContentType()}}
}

func actorRowMarshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func actorRowExtractID(t *testing.T, body []byte) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("decode id response: %v (body=%s)", err, string(body))
	}
	if id, ok := obj["id"].(string); ok && id != "" {
		return id
	}
	for _, key := range []string{"ask", "comment", "message", "result", "group", "priority", "artifact"} {
		if sub, ok := obj[key].(map[string]any); ok {
			if id, ok := sub["id"].(string); ok && id != "" {
				return id
			}
		}
	}
	t.Fatalf("response holds no id: %s", string(body))
	return ""
}
