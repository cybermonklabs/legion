package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// unreadableCause is one way a stored outbox row is one this build cannot read.
type unreadableCause string

const (
	causeKind        unreadableCause = "unknown kind"
	causeCrit        unreadableCause = "unknown crit name"
	causeEnum        unreadableCause = "unknown enumerated value"
	causeType        unreadableCause = "wrong JSON type"
	causeRequired    unreadableCause = "missing required key"
	causeGrammar     unreadableCause = "word outside a grammar"
	causeCombination unreadableCause = "refused combination"
	causeUndecodable unreadableCause = "right JSON type that does not decode"
	causeLane        unreadableCause = "stored lane this build does not run"
	causeAlias       unreadableCause = "aliased JSON key"
)

// unreadableCauses is every cause, in the order a case plants its rows.
var unreadableCauses = []unreadableCause{causeKind, causeCrit, causeEnum, causeType, causeRequired, causeGrammar, causeCombination, causeUndecodable, causeLane, causeAlias}

// sqlExpressible is whether the predicate of readable rows excludes this cause without decoding.
func (c unreadableCause) sqlExpressible() bool {
	return c == causeKind || c == causeCrit || c == causeEnum || c == causeType || c == causeRequired || c == causeLane
}

// planted is whether a case plants a row of the cause with no edit of its own: a kind no build
// declares, or a lane no build runs, under the readable row's payload.
func (c unreadableCause) planted() bool { return c == causeKind || c == causeLane }

// decodeRefuses is whether the decode of the row's kind and payload refuses the cause, which the
// row's stored lane does not reach.
func (c unreadableCause) decodeRefuses() bool { return c != "" && c != causeLane }

// unknownOutboxKind is a kind no build declares.
const unknownOutboxKind = "probe_unknown_kind"

// unknownOutboxLane is a lane no build runs.
const unknownOutboxLane = "probe_unknown_lane"

// causeEdit is how the payload of a cause's row differs from its statement's readable row: set
// writes keys, drop removes them, aliasOf adds an uppercase copy of an exact key, and whole,
// where it is not empty, replaces the payload.
type causeEdit struct {
	set     map[string]string
	drop    []string
	aliasOf string
	whole   string
}

func (e causeEdit) apply(t *testing.T, payload []byte) []byte {
	t.Helper()
	if e.whole != "" {
		return []byte(e.whole)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range e.drop {
		delete(fields, key)
	}
	for key, value := range e.set {
		fields[key] = json.RawMessage(value)
	}
	if e.aliasOf != "" {
		value, ok := fields[e.aliasOf]
		if !ok {
			t.Fatalf("cannot alias missing key %q in %s", e.aliasOf, payload)
		}
		fields[strings.ToUpper(e.aliasOf)] = value
	}
	edited, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return edited
}

func setKey(key, value string) causeEdit { return causeEdit{set: map[string]string{key: value}} }

func aliasKey(exact string) causeEdit { return causeEdit{aliasOf: exact} }

var critEdit = causeEdit{set: map[string]string{"crit": `["probeKey"]`, "probeKey": `1`}}

// superviseStartCauses are the causes a supervise start can carry beside the keys its statements
// read.
var superviseStartCauses = map[unreadableCause]causeEdit{
	causeCrit:        critEdit,
	causeEnum:        setKey("wakeKind", `"probe-unknown-word"`),
	causeType:        setKey("tree", `5`),
	causeRequired:    {drop: []string{"tree"}},
	causeGrammar:     setKey("branch", `"probe unknown word"`),
	causeCombination: setKey("reported", `true`),
	causeUndecodable: setKey("generation", `1.5`),
	causeAlias:       aliasKey("tree"),
}

// pauseStopCauses are superviseStartCauses for a pause's stop, whose claim is the word of a
// grammar it carries and whose required key the case names.
func pauseStopCauses(required string) map[unreadableCause]causeEdit {
	return withCauses(superviseStartCauses, map[unreadableCause]causeEdit{
		causeRequired: {drop: []string{required}},
		causeGrammar:  setKey("claim", `"probe unknown word"`),
	}, nil)
}

var noticeCauses = map[unreadableCause]causeEdit{
	causeCrit:        critEdit,
	causeType:        setKey("reason", `5`),
	causeCombination: setKey("root", `"LEGION-1"`),
	causeUndecodable: setKey("version", `1.5`),
	causeAlias:       aliasKey("kind"),
}

var catchUpCannot = map[unreadableCause]string{
	causeEnum:     "kind is a notice's one enumerated key, and the statement selects catch-ups by it",
	causeRequired: "kind is the one key a notice requires, and the statement selects catch-ups by it",
	causeGrammar:  "a notice holds no word of a grammar",
}

var mergeReadCauses = map[unreadableCause]causeEdit{
	causeCrit:        critEdit,
	causeEnum:        setKey("requester", `"probe-unknown-word"`),
	causeType:        setKey("request", `5`),
	causeRequired:    {drop: []string{"request"}},
	causeGrammar:     setKey("issue", `"probe unknown word"`),
	causeCombination: {set: map[string]string{"requester": `"controller"`, "person": `"user:a-person"`}},
	causeUndecodable: setKey("generation", `1.5`),
	causeAlias:       aliasKey("issue"),
}

var taskBranchHead = "0123456789abcdef0123456789abcdef01234567"

// endedObligation is the obligation whose points the drop of an ended obligation's points selects.
var endedObligation = record.ObligationRef{Kind: "step", Subject: "LEGION-1/default/2/implementer/1", Episode: 1}

// withCauses is base with overrides written over it and the causes of cannot removed.
func withCauses(base, overrides map[unreadableCause]causeEdit, cannot map[unreadableCause]string) map[unreadableCause]causeEdit {
	causes := maps.Clone(base)
	maps.Copy(causes, overrides)
	for cause := range cannot {
		delete(causes, cause)
	}
	return causes
}

// unchangedRow is one row a case plants: its cause ("" for the readable row), kind, issue, payload
// as stored, and the lane it is stored on ("" for the one it is planted with).
type unchangedRow struct {
	id      int64
	cause   unreadableCause
	kind    string
	issue   string
	payload []byte
	lane    string
}

func (r unchangedRow) name() string {
	if r.cause == "" {
		return "the readable row"
	}
	return fmt.Sprintf("the row of cause %q", r.cause)
}

func (r unchangedRow) outboxRow() record.OutboxRow {
	return record.OutboxRow{ID: r.id, Kind: record.OutboxKind(r.kind), Issue: r.issue, Payload: r.payload}
}

// outboxState is what a statement must leave as it is on a row it cannot read.
type outboxState struct {
	present     bool
	payload     string
	attempts    int
	nextAt      time.Time
	lastError   string
	leaseToken  string
	leaseUntil  *time.Time
	heldByPause *int64
	lane        *string
}

func (s outboxState) String() string {
	if !s.present {
		return "gone"
	}
	lane := "none"
	if s.lane != nil {
		lane = strconv.Quote(*s.lane)
	}
	return fmt.Sprintf("payload %s, attempts %d, next_at %s, last_error %q, lease_token %q, lease_until %v, held_by_pause %v, lane %s",
		s.payload, s.attempts, s.nextAt.Format(time.RFC3339Nano), s.lastError, s.leaseToken, s.leaseUntil, s.heldByPause, lane)
}

func (s outboxState) equal(o outboxState) bool {
	sameTime := func(a, b *time.Time) bool { return (a == nil) == (b == nil) && (a == nil || a.Equal(*b)) }
	sameHeld := func(a, b *int64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	sameLane := func(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return s.present == o.present && s.payload == o.payload && s.attempts == o.attempts && s.nextAt.Equal(o.nextAt) &&
		s.lastError == o.lastError && s.leaseToken == o.leaseToken && sameTime(s.leaseUntil, o.leaseUntil) && sameHeld(s.heldByPause, o.heldByPause) &&
		sameLane(s.lane, o.lane)
}

// unchangedEnv is one case's database, the record over it, its clock and the lease token its
// leased rows hold.
type unchangedEnv struct {
	ctx     context.Context
	st      *store.Store
	records *record.Postgres
	now     time.Time
	lease   string
	pause   int64
	// last is the last row of a release a case marked, which its wake starts stand above.
	last int64
	// head is the readable state row FinishStateRows finishes.
	head record.OutboxRow
}

func newUnchangedEnv(t *testing.T) *unchangedEnv {
	t.Helper()
	return &unchangedEnv{
		ctx:     context.Background(),
		st:      testpg.CloneStore(t, "legion_outbox_unreadable"),
		records: record.NewStore(),
		now:     time.Now().UTC().Truncate(time.Microsecond),
		lease:   "lease-of-the-test",
	}
}

func (e *unchangedEnv) inTx(t *testing.T, write func(tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(e.ctx, e.st.Pool(), func(_ context.Context, tx pgx.Tx) error { return write(tx) }); err != nil {
		t.Fatal(err)
	}
}

func (e *unchangedEnv) state(t *testing.T, id int64) outboxState {
	t.Helper()
	s := outboxState{present: true}
	err := e.st.Pool().QueryRow(e.ctx, `select payload::text, attempts, next_at, last_error, lease_token, lease_until, held_by_pause, lane
		from outbox where id = $1`, id).Scan(&s.payload, &s.attempts, &s.nextAt, &s.lastError, &s.leaseToken, &s.leaseUntil, &s.heldByPause, &s.lane)
	if errors.Is(err, pgx.ErrNoRows) {
		return outboxState{}
	}
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// payloadKey is the JSON of key in the stored payload of row id.
func (e *unchangedEnv) payloadKey(t *testing.T, id int64, key string) string {
	t.Helper()
	var value *string
	if err := e.st.Pool().QueryRow(e.ctx, `select (payload->$2)::text from outbox where id = $1`, id, key).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value == nil {
		return ""
	}
	return *value
}

// unchangedCase is one statement that changes stored outbox rows, run over a readable row and a
// row of each cause it can select.
type unchangedCase struct {
	owner, name string
	kind        record.OutboxKind
	// issue is the issue of the row of cause ("" for the readable row).
	issue   func(cause unreadableCause) string
	payload func(env *unchangedEnv, issue string) record.OutboxPayload
	causes  map[unreadableCause]causeEdit
	// cannot says, for each cause no row the statement selects can carry, why.
	cannot map[unreadableCause]string
	// due is when every planted row is due, from the case's clock.
	due time.Duration
	// leased plants every row under the case's lease token, marked queued again where marked.
	leased, marked bool
	setup          func(t *testing.T, env *unchangedEnv)
	plant          func(t *testing.T, env *unchangedEnv, rows []unchangedRow) []unchangedRow
	run            func(t *testing.T, env *unchangedEnv, readable unchangedRow, causes []unchangedRow)
	changed        func(t *testing.T, env *unchangedEnv, readable unchangedRow, before, after outboxState)
}

func oneIssue(issue string) func(unreadableCause) string {
	return func(unreadableCause) string { return issue }
}

// issuePerRow gives the readable row prefix-1 and each cause's row an issue of its own.
func issuePerRow(prefix string) func(unreadableCause) string {
	return func(cause unreadableCause) string {
		return prefix + strconv.Itoa(2+slices.Index(unreadableCauses, cause))
	}
}

// projectPerRow gives the readable row the project key LEGION and each cause's row a project key
// of its own.
func projectPerRow(cause unreadableCause) string {
	if cause == "" {
		return "LEGION"
	}
	return "CAUSE" + string(rune('A'+slices.Index(unreadableCauses, cause)))
}

func superviseStart(_ *unchangedEnv, issue string) record.OutboxPayload {
	return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1, Task: "Write the spec."}
}

func catchUpNotice(*unchangedEnv, string) record.OutboxPayload {
	return record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree", CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}
}

func mergeReadPayload(_ *unchangedEnv, issue string) record.OutboxPayload {
	return record.MergeRead{Issue: issue, Generation: 3, Requester: record.RequesterPerson, Request: "issue.updated todo by user:a-person"}
}

func pauseStopPayload(env *unchangedEnv, issue string) record.OutboxPayload {
	return record.SuperviseRequest{Op: "pause_stop", Tree: issue, Role: claim.RoleImplementer, Generation: 1, Pause: env.pause}
}

func wakeStart(_ *unchangedEnv, issue string) record.OutboxPayload {
	return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1, Task: "the wake's task",
		WakeKind: pods.WakeRoleMessage, WakeDetail: "the wake's detail"}
}

// rowGone is the change of a readable row a statement deletes.
func rowGone(t *testing.T, _ *unchangedEnv, readable unchangedRow, _, after outboxState) {
	t.Helper()
	if after.present {
		t.Errorf("%s is still in the outbox (%s), want it deleted", readable.name(), after)
	}
}

// nextAtMovedToNow is the change of a readable row a statement makes due at the case's clock.
func nextAtMovedToNow(t *testing.T, env *unchangedEnv, readable unchangedRow, _, after outboxState) {
	t.Helper()
	if !after.present || !after.nextAt.Equal(env.now) {
		t.Errorf("%s is %s, want it due at %s", readable.name(), after, env.now.Format(time.RFC3339Nano))
	}
}

// keyBecomes is the change of a readable row whose payload key the statement writes as want.
func keyBecomes(key, want string) func(t *testing.T, env *unchangedEnv, readable unchangedRow, before, after outboxState) {
	return func(t *testing.T, env *unchangedEnv, readable unchangedRow, _, after outboxState) {
		t.Helper()
		if !after.present {
			t.Fatalf("%s is gone, want its %s written", readable.name(), key)
		}
		if got := env.payloadKey(t, readable.id, key); got != want {
			t.Errorf("%s holds %s = %s, want %s", readable.name(), key, got, want)
		}
	}
}

// eachRow runs one call of the case's function for every row, the readable row's last, each in a
// transaction of its own, and reports the error of each call without stopping at the first.
func eachRow(call func(t *testing.T, env *unchangedEnv, tx pgx.Tx, row unchangedRow, readable bool) error) func(*testing.T, *unchangedEnv, unchangedRow, []unchangedRow) {
	return func(t *testing.T, env *unchangedEnv, readable unchangedRow, causes []unchangedRow) {
		t.Helper()
		for _, row := range append(slices.Clone(causes), readable) {
			if err := store.Transact(env.ctx, env.st.Pool(), func(_ context.Context, tx pgx.Tx) error {
				return call(t, env, tx, row, row.cause == "")
			}); err != nil {
				t.Errorf("%s: %v", row.name(), err)
			}
		}
	}
}

// once runs the case's function once, in one transaction.
func once(call func(t *testing.T, env *unchangedEnv, tx pgx.Tx) error) func(*testing.T, *unchangedEnv, unchangedRow, []unchangedRow) {
	return func(t *testing.T, env *unchangedEnv, _ unchangedRow, _ []unchangedRow) {
		t.Helper()
		env.inTx(t, func(tx pgx.Tx) error { return call(t, env, tx) })
	}
}

// insertOutboxRow plants row with the case's columns, created at createdAt.
func (tc unchangedCase) insertOutboxRow(t *testing.T, env *unchangedEnv, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, row unchangedRow, createdAt time.Time) int64 {
	t.Helper()
	token := ""
	var until *time.Time
	if tc.leased {
		token = env.lease
		if tc.marked {
			token += "+queued-again"
		}
		later := env.now.Add(time.Hour)
		until = &later
	}
	var id int64
	if err := q.QueryRow(env.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
		values ($1, $2, $3, 0, $4, '', $5, $6, $7) returning id`,
		row.kind, row.issue, string(row.payload), env.now.Add(tc.due), createdAt, token, until).Scan(&id); err != nil {
		t.Fatalf("plant %s: %v", row.name(), err)
	}
	return id
}

// rows builds the rows of the case: one of each cause it can carry, then the readable row.
func (tc unchangedCase) rows(t *testing.T, env *unchangedEnv) []unchangedRow {
	t.Helper()
	encode := func(issue string) []byte {
		row, err := record.NewOutboxRow(issue, tc.payload(env, issue), env.now)
		if err != nil {
			t.Fatalf("encode the readable payload of %s: %v", issue, err)
		}
		return row.Payload
	}
	var rows []unchangedRow
	for _, cause := range unreadableCauses {
		issue := tc.issue(cause)
		row := unchangedRow{cause: cause, kind: string(tc.kind), issue: issue, payload: encode(issue)}
		switch edit, ok := tc.causes[cause]; {
		case cause == causeKind:
			row.kind = unknownOutboxKind
		case cause == causeLane:
			row.lane = unknownOutboxLane
		case ok:
			row.payload = edit.apply(t, row.payload)
		default:
			continue
		}
		rows = append(rows, row)
	}
	issue := tc.issue("")
	return append(rows, unchangedRow{kind: string(tc.kind), issue: issue, payload: encode(issue)})
}

// TestEveryOutboxRowChangeLeavesARowOfEachUnreadableCauseUnchanged runs every statement of the
// daemon that deletes, updates or upserts stored outbox rows (outboxChanges) over rows its own
// conditions select: one this build reads, and one of each cause of refusal it can select. Each
// cause's row keeps its payload, attempts, next_at, last_error, lease, and the pause that holds
// it, and stays in the outbox where the statement deletes; the readable row changes as the
// statement means. The predicate of readable rows leaves out each row of a cause SQL can express
// and admits the others, which only the decode that outboxread.LockReadable makes refuses.
func TestEveryOutboxRowChangeLeavesARowOfEachUnreadableCauseUnchanged(t *testing.T) {
	t.Parallel()
	changes := outboxChanges(t)
	cases := unchangedCases()
	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.owner] = true
		if _, ok := changes[tc.owner]; !ok {
			t.Errorf("case %s/%s names a function that runs no outbox-changing statement", tc.owner, tc.name)
		}
	}
	for owner := range changes {
		if !covered[owner] {
			t.Errorf("%s changes outbox rows and has no case here", owner)
		}
	}
	for _, tc := range cases {
		t.Run(tc.owner+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			for _, cause := range unreadableCauses {
				if cause.planted() {
					continue
				}
				_, carried := tc.causes[cause]
				_, refused := tc.cannot[cause]
				if carried == refused {
					t.Fatalf("the case must either plant a row of cause %q or say why it cannot", cause)
				}
			}
			env := newUnchangedEnv(t)
			if tc.setup != nil {
				tc.setup(t, env)
			}
			rows := tc.rows(t, env)
			if tc.plant != nil {
				rows = tc.plant(t, env, rows)
			} else {
				for i := range rows {
					rows[i].id = tc.insertOutboxRow(t, env, env.st.Pool(), rows[i], env.now.Add(time.Duration(i-len(rows))*time.Minute))
				}
			}
			for _, row := range rows {
				if row.lane == "" {
					continue
				}
				if _, err := env.st.Pool().Exec(env.ctx, `update outbox set lane = $2 where id = $1`, row.id, row.lane); err != nil {
					t.Fatalf("store %s on lane %s: %v", row.name(), row.lane, err)
				}
			}
			for _, row := range rows {
				_, unread := record.DecodeOutboxPayload(row.outboxRow())
				if (unread != nil) != row.cause.decodeRefuses() {
					t.Fatalf("%s (%s) decodes with verdict %v", row.name(), row.payload, unread)
				}
				if row.cause == causeAlias && unread.Why != record.UnreadableAlias {
					t.Fatalf("%s (%s) decodes with verdict %v, want %s", row.name(), row.payload, unread, record.UnreadableAlias)
				}
				var readable bool
				if err := env.st.Pool().QueryRow(env.ctx, `select `+record.OutboxReadableSQL()+` from outbox where id = $1`, row.id).Scan(&readable); err != nil {
					t.Fatalf("judge %s by the predicate of readable rows: %v", row.name(), err)
				}
				if want := row.cause == "" || !row.cause.sqlExpressible(); readable != want {
					t.Errorf("the predicate of readable rows judges %s (%s) %t, want %t", row.name(), row.payload, readable, want)
				}
			}
			before := map[int64]outboxState{}
			for _, row := range rows {
				before[row.id] = env.state(t, row.id)
			}
			readable, causes := rows[len(rows)-1], rows[:len(rows)-1]
			tc.run(t, env, readable, causes)
			for _, row := range causes {
				if after := env.state(t, row.id); !after.equal(before[row.id]) {
					t.Errorf("%s was %s and is %s, want it unchanged", row.name(), before[row.id], after)
				}
			}
			tc.changed(t, env, readable, before[readable.id], env.state(t, readable.id))
		})
	}
}
