package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func applyStates(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue, repo, head string, serial int64, states ...intake.DispatchCheckState) {
	t.Helper()
	checkstatetest.Apply(t, testpg.ForProject(pool), issue, repo, head, serial, states, engine, admissionStub{})
}

func stateOf(check, state, reason string, roles ...string) intake.DispatchCheckState {
	return intake.DispatchCheckState{Check: check, State: state, Reason: reason, Roles: roles}
}

func passOf(check string, roles ...string) intake.DispatchCheckState {
	return stateOf(check, "yes", "", roles...)
}

func ofSet(state intake.DispatchCheckState, checks ...string) intake.DispatchCheckState {
	state.Checks = checks
	return state
}

func inCI(state intake.DispatchCheckState, ciCase string) intake.DispatchCheckState {
	state.CICase = ciCase
	return state
}

func failingOf(check, state, reason string) record.FailingCheck {
	return record.FailingCheck{Check: check, State: state, Reason: reason}
}

func checkIDs(failing []record.FailingCheck) []string {
	var ids []string
	for _, check := range failing {
		ids = append(ids, check.Check)
	}
	return ids
}

func carriesWord(s, word string) bool {
	return slices.Contains(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), word)
}

type statesRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	logged *bytes.Buffer
	tester claim.Token
}

func newStatesRig(t *testing.T, at phase.Phase) *statesRig {
	t.Helper()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo, Tree: "LEGION-208", Project: "LEGION",
		Title: "root", Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U"}, at)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	logged := &bytes.Buffer{}
	return &statesRig{t: t, pool: pool, engine: testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil))), logged: logged,
		tester: tester}
}

func (r *statesRig) lines(msg string) []map[string]any {
	r.t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(r.logged.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			r.t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			lines = append(lines, entry)
		}
	}
	return lines
}

func (r *statesRig) states(head string, serial int64, states ...intake.DispatchCheckState) {
	r.t.Helper()
	applyStates(r.t, r.pool, r.engine, "LEGION-208", statesRepo, head, serial, states...)
}

func applyFactOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, source, id string, fact intake.Fact) {
	t.Helper()
	if done, ok := fact.(intake.HandoffComplete); ok {
		if result := completeRaw(t, pool, engine, id, done); result.Refusal != nil {
			t.Fatalf("apply the completion %s: %+v", id, result.Refusal)
		}
		return
	}
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), source, id, fact, engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s (%T): %+v, %v", id, fact, result.Refusal, err)
	}
}

func (r *statesRig) apply(source, id string, fact intake.Fact) {
	r.t.Helper()
	applyFactOf(r.t, r.pool, r.engine, source, id, fact)
}

func (r *statesRig) complete(head string, serial int64) {
	r.t.Helper()
	r.apply("api", fmt.Sprintf("test-%s-%d", head, serial), intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: r.tester, Summary: "Every check passes.", Verdict: "pass",
		Commit: head, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(serial),
	})
}

func (r *statesRig) held(head string) record.HeadStates {
	r.t.Helper()
	var held record.HeadStates
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		held, err = record.NewStore().HeadStates(context.Background(), tx, "LEGION-208", statesRepo, head)
		return err
	})
	return held
}

func (r *statesRig) testerRow() record.PhaseRow {
	r.t.Helper()
	row := roleRowOf(r.t, r.pool, r.engine, "LEGION-208", claim.RoleTester)
	if !row.Completed() {
		r.t.Fatalf("the tester's row of LEGION-208 = %+v, want a completed one", row)
	}
	return row
}

func (r *statesRig) afterCompletion(d time.Duration) time.Time {
	r.t.Helper()
	return r.testerRow().CompletedAt.Add(d)
}

func (r *statesRig) read(head string, at time.Time) {
	r.t.Helper()
	r.apply("github", fmt.Sprintf("read-%s-%s", head, at.Format(time.RFC3339Nano)), intake.PullRequestMergeability{Repo: statesRepo, Number: 42,
		HeadSHA: head, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: at, SentAt: at})
}

func (r *statesRig) synchronize(before, after string) {
	r.t.Helper()
	r.apply("github", fmt.Sprintf("synchronize-%s-%s", before, after),
		intake.PullRequestSynchronized{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", Before: before, HeadSHA: after})
}

func (r *statesRig) headReads() []testingRow[record.TestingHeadRead] {
	r.t.Helper()
	return testingRows[record.TestingHeadRead](r.t, r.pool, record.OutboxKindTestingHeadRead)
}

func (r *statesRig) waitBounds() []testingRow[record.TestingWaitBound] {
	r.t.Helper()
	return testingRows[record.TestingWaitBound](r.t, r.pool, record.OutboxKindTestingWaitBound)
}

type testingRow[P record.OutboxPayload] struct {
	id      int64
	due     time.Time
	payload P
}

func testingRows[P record.OutboxPayload](t *testing.T, pool *pgxpool.Pool, kind record.OutboxKind) []testingRow[P] {
	t.Helper()
	var rows []testingRow[P]
	for _, row := range issueOutboxOf(t, pool, "LEGION-208", string(kind)) {
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: kind, Issue: "LEGION-208", Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the %s row %d: %v", kind, row.id, err)
		}
		payload, ok := decoded.(P)
		if !ok {
			t.Fatalf("the %s row %d decodes as %#v", kind, row.id, decoded)
		}
		rows = append(rows, testingRow[P]{id: row.id, due: row.nextAt, payload: payload})
	}
	return rows
}

func (r *statesRig) seedHeadAt(head string, readAt time.Time) {
	r.t.Helper()
	var sent *record.SentRead
	if !readAt.IsZero() {
		sent = &record.SentRead{Head: head, At: readAt}
	}
	seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: head, CheckedHead: head, Failing: []string{}, StateReadAt: readAt, SentRead: sent})
}

func (r *statesRig) waitsFor(head, waitsFor string, checks ...string) {
	r.t.Helper()
	assertPhase(r.t, r.pool, phase.Testing)
	if starts := len(superviseRowsOf(r.t, r.pool, "LEGION-208", "start")); starts != 0 {
		r.t.Fatalf("the waiting move started %d workers, want none", starts)
	}
	notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished")
	if len(notices) != 1 || notices[0].Role != claim.RoleTester || notices[0].Phase != phase.Testing || notices[0].Summary != "Every check passes." ||
		notices[0].Head != head || notices[0].WaitsFor != waitsFor || !slices.Equal(notices[0].Waiting, checks) || len(notices[0].Failing) != 0 {
		r.t.Fatalf("phase-finished notices = %+v, want one of the tester's testing, with its summary, the head %q, waits_for %q and waiting %v", notices, head, waitsFor, checks)
	}
}

func (r *statesRig) movedBackFailing(head string, failing ...record.FailingCheck) {
	r.t.Helper()
	assertPhase(r.t, r.pool, phase.Implementing)
	if starts := len(roleStartsOf(r.t, r.pool, "LEGION-208", claim.RoleImplementer)); starts != 1 {
		r.t.Fatalf("the move back started the implementer %d times, want once", starts)
	}
	notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished")
	var back []record.Notice
	for _, notice := range notices {
		if notice.WaitsFor == "" {
			back = append(back, notice)
		}
	}
	if len(back) != 1 || notices[len(notices)-1].WaitsFor != "" {
		r.t.Fatalf("phase-finished notices = %+v, want the move back's one notice, written last", notices)
	}
	last := back[0]
	if last.Role != claim.RoleTester || last.Phase != phase.Testing || last.Head != head || !slices.Equal(last.Failing, failing) || len(last.Waiting) != 0 {
		r.t.Fatalf("the tester's phase-finished notice of the move back = %+v, want the head %q and failing %+v", last, head, failing)
	}
	if task := startTask(r.t, r.pool, claim.RoleImplementer); last.Reason == "" || !strings.Contains(task, last.Reason) {
		r.t.Fatalf("the implementer's task %q does not carry the reason %q the notice of the move back gives", task, last.Reason)
	}
}

func (r *statesRig) taskNames(named []string, unnamed ...string) {
	r.t.Helper()
	task := startTask(r.t, r.pool, claim.RoleImplementer)
	for _, check := range named {
		if !carriesWord(task, check) {
			r.t.Fatalf("the implementer's task %q does not name %s", task, check)
		}
	}
	for _, check := range unnamed {
		if carriesWord(task, check) {
			r.t.Fatalf("the implementer's task %q names %s, want it not named", task, check)
		}
	}
}
