package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The completion-phase entry's rows of this package's test tables (entryTestRows). The entry adds
// each issue's `completionPhase` and `completionRetroReport`, which only the claimed record route
// writes and no golden carries. So the entry adds one state body whose issues carry every phase
// word and both descriptor values (completionPhaseStates), and writes both keys on one issue of
// narrowingState (carry), so its band finds something to take there and writes its own line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  completionPhaseContract,
		states: func(*testing.T) []State { return []State{completionPhaseStates()} },
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				issue := issues[keys[0]]
				issue.CompletionPhase = phase.Testing
				issue.CompletionRetroReport = new(false)
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

// storedCompletionPhases is every phase a stored daemon can serve as completionPhase. These
// literal values are independent of the entry's enum and the selector.
var storedCompletionPhases = []phase.Phase{
	"admitted", "awaiting_person", "awaiting_children", "planning", "implementing",
	"testing", "reviewing", "step", "accepting", "retro", "merging", "verifying", "done", "held",
}

// completionPhaseStates carries all fourteen phase words and both descriptor values through the
// state and the actual claimed-record shape paths. The latter reads stored architect claims that
// run no run at the issue's generation, so each completion is of the phase its issue stands in,
// the architect's standing fallback, and served-retro markers rather than a copied selection
// result (completionShapeRecords).
func completionPhaseStates() State {
	at := time.Date(2026, 12, 7, 10, 55, 49, 0, time.UTC)
	issues := make(map[string]Issue, len(storedCompletionPhases))
	for i, value := range storedCompletionPhases {
		key := "COMPLETE-" + strconv.Itoa(i+1)
		retroReport := i%2 == 0
		issues[key] = Issue{
			Key: key, Generation: 1, Phase: value, Status: "in_progress", Tree: key,
			Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
			CompletionPhase:       value,
			CompletionRetroReport: &retroReport,
		}
	}
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1, FirstBootAt: at, StartedAt: at},
		Issues: issues,
	}
}

// completionShapeClaim is the stored claim the shape gate's caller names on a completion-bearing
// issue's record.
func completionShapeClaim(key string) claim.Token {
	token, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		panic(err)
	}
	return token
}

// completionRecords implements only the scope, run and retro reads required by completion
// metadata. An accidental PR, check or independent claim read cannot return a plausible empty
// answer. Most fixtures hold no run; run-bearing fixtures supply a canonical run read from the
// store, whose Phase method reads its immutable stored role and place.
type completionRecords struct {
	record.Store
	issues map[string]record.Issue
	rows   []record.PhaseRow
	plan   *record.StoredPlan
	retro  *record.RunRetro
	run    record.Run
	fail   string
}

func (f *completionRecords) reading(what string) error {
	if f.fail == what {
		return errors.New("record read failed")
	}
	return nil
}

func (f *completionRecords) Issue(_ context.Context, _ pgx.Tx, key string) (*record.Issue, error) {
	if err := f.reading("issue"); err != nil {
		return nil, err
	}
	issue, found := f.issues[key]
	if !found {
		return nil, nil
	}
	return &issue, nil
}

func (f *completionRecords) Phases(_ context.Context, _ pgx.Tx, _ string) ([]record.PhaseRow, error) {
	return f.rows, f.reading("rows")
}

func (f *completionRecords) Plan(_ context.Context, _ pgx.Tx, _ string, _ uint64) (*record.StoredPlan, error) {
	return f.plan, f.reading("plan")
}

func (f *completionRecords) RunOfClaim(_ context.Context, _ pgx.Tx, _ string, _ uint64, _ claim.Token) (record.Run, bool, error) {
	return f.run, f.run.Ref.Kind() != "", f.reading("run")
}

// RunOfEntry is the fixture's run where its claim, role and entry are the ones asked: the run a
// run-bearing fixture's claim serves is the run it runs.
func (f *completionRecords) RunOfEntry(_ context.Context, _ pgx.Tx, _ string, _ uint64, token claim.Token, role claim.Role, entry int64) (record.Run, bool, error) {
	found := f.run.Ref.Kind() != "" && f.run.Claim == token && f.run.Role == role && f.run.Entry.Entry == entry
	if !found {
		return record.Run{}, false, f.reading("entry run")
	}
	return f.run, true, f.reading("entry run")
}

func (f *completionRecords) RetroOfTask(_ context.Context, _ pgx.Tx, key record.TaskRetroKey) (*record.RunRetro, error) {
	if f.retro != nil && f.retro.Key() == key {
		return f.retro, f.reading("retro")
	}
	return nil, f.reading("retro")
}

func (f *completionRecords) RetrosOfRun(_ context.Context, _ pgx.Tx, issue string, generation uint64) ([]record.RunRetro, error) {
	if f.retro != nil && f.retro.Issue == issue && f.retro.Generation == generation {
		return []record.RunRetro{*f.retro}, f.reading("retro")
	}
	return nil, f.reading("retro")
}

// completionShapeRecords gives only completion-bearing shape states durable identity and issue
// inputs. Each true descriptor has a stored served-retro marker. Ordinary fixtures gain neither
// store inputs nor identities.
func completionShapeRecords(state State, claims []supervise.Claim) (record.Store, []supervise.Claim) {
	var records *completionRecords
	for _, key := range slices.Sorted(maps.Keys(state.Issues)) {
		issue := state.Issues[key]
		if issue.CompletionPhase == "" && issue.CompletionRetroReport == nil {
			continue
		}
		if records == nil {
			records = &completionRecords{issues: map[string]record.Issue{}}
			claims = slices.Clone(claims)
		}
		records.issues[key] = record.Issue{Key: key, Tree: key, Phase: issue.Phase, Generation: issue.Generation}
		c := supervise.Claim{
			Token: completionShapeClaim(key), Project: "legion", Issue: key, Tree: key,
			Role: claim.RoleArchitect, State: supervise.StateRetired,
		}
		if issue.CompletionRetroReport != nil && *issue.CompletionRetroReport {
			c.ServingRetroRun, c.ServingRetroTask = 1, "a"
		}
		claims = append(claims, c)
	}
	if records == nil {
		return nil, claims
	}
	return records, claims
}

// recordNaming is GET /legion/v1/issues/{key}/record on handler, asked from remote naming the
// claim token (`?claim=`, none where it is empty), stating contract where it is positive, decoded:
// the record must be a 200.
func recordNaming(t *testing.T, handler http.Handler, remote, key string, token claim.Token, contract int) map[string]json.RawMessage {
	t.Helper()
	target := "/legion/v1/issues/" + key + "/record"
	if token != "" {
		target += "?claim=" + url.QueryEscape(string(token))
	}
	response := asked(t, handler, remote, target, contract)
	if response.Code != http.StatusOK {
		t.Fatalf("record of %s = %d: %s", key, response.Code, response.Body)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func wantCompletionPhase(t *testing.T, body map[string]json.RawMessage, want string) {
	t.Helper()
	value, present := body["completionPhase"]
	if want == "" {
		if present {
			t.Fatalf("completionPhase = %s, want the whole key absent", value)
		}
		return
	}
	if string(value) != strconv.Quote(want) {
		t.Fatalf("completionPhase = %s, want %q", value, want)
	}
}

func wantCompletionRetroReport(t *testing.T, body map[string]json.RawMessage, want string) {
	t.Helper()
	value, present := body["completionRetroReport"]
	if want == "" {
		if present {
			t.Fatalf("completionRetroReport = %s, want the whole key absent", value)
		}
		return
	}
	if string(value) != want {
		t.Fatalf("completionRetroReport = %s, want %s", value, want)
	}
}

func completionRecordOptions(at phase.Phase, c supervise.Claim, records *completionRecords) Options {
	state := State{Issues: map[string]Issue{
		"LEGION-208": {Key: "LEGION-208", Generation: 1, Phase: at, Tree: "LEGION-208"},
	}}
	opts := stateOptions(state, []supervise.Claim{c})
	opts.Project, opts.Record = "legion", records
	return opts
}

// completionRecordSource supplies only the record's base issue view. Its values and the stored
// claim the request names come from the harness database through the route's transaction, not
// from a selection result. The actual record producer reads the task, the claim's run and the
// retro beside them through that transaction.
type completionRecordSource struct {
	fakeSource
	claims *store.Store
	key    string
}

// Record answers the base issue view and no placing claim: each request states its contract.
func (s completionRecordSource) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (State, []supervise.Claim, error) {
	issue, err := record.NewStore().Issue(ctx, tx, s.key)
	if err != nil {
		return State{}, nil, err
	}
	state := State{Issues: map[string]Issue{}}
	if issue != nil {
		state.Issues[s.key] = Issue{Key: issue.Key, Tree: issue.Tree, Generation: issue.Generation, Phase: issue.Phase}
	}
	return state, nil, nil
}

// Claim is the project's stored claim of token, read through the route's transaction.
func (s completionRecordSource) Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	return s.claims.ClaimOfProjectTx(ctx, tx, testProject, token)
}

// completionMetadataHandler serves the record of key from the harness's store, to a reader with
// the operator's bearer (asked's operatorRead), since every state read presents a credential.
func completionMetadataHandler(h *harness, key string) http.Handler {
	return NewServer("127.0.0.1", 0, Options{
		Project: testProject, Record: record.NewStore(), StateTransactions: h.store.Pool(),
		State: completionRecordSource{claims: h.store, key: key}, OperatorToken: testOperatorToken,
	}).Handler
}

// The stored project, issue and role accept a claim, never its token's role suffix, retired
// claims included. Each accepted claim here runs no run at the issue's generation: an accepted
// worker's claim reads the descriptor, false, and no completionPhase, since no phase is guessed
// for it from its role, its task or the issue, and an accepted architect's claim reads the phase
// its task stands in, the one standing fallback. Unknown, foreign, controller, no-issue and
// invalid-role claims, and a claim of an issue the store does not hold, add neither field.
func TestTheClaimedRecordAcceptsOnlyAStoredClaimOfItsIssue(t *testing.T) {
	base := supervise.Claim{Token: "legion-legion-legion-208-implementer", Project: "legion", Issue: "LEGION-208", Tree: "LEGION-208", Role: claim.RoleTester}
	for _, row := range []struct {
		name          string
		change        func(*supervise.Claim)
		query         claim.Token
		at            phase.Phase
		missingRecord bool
		accepted      bool
		want          string
	}{
		{name: "stored tester on implementer token", accepted: true},
		{name: "retired reviewer", change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleReviewer, supervise.StateRetired }, accepted: true},
		{name: "retired merger in verifying", at: phase.Verifying, change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleMerger, supervise.StateRetired }, accepted: true},
		{name: "stored architect on implementer token", change: func(c *supervise.Claim) { c.Role = claim.RoleArchitect }, accepted: true, want: "accepting"},
		{name: "retired architect in verifying", at: phase.Verifying, change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleArchitect, supervise.StateRetired }, accepted: true, want: "verifying"},
		{name: "unknown token", query: "legion-legion-legion-208-reviewer"},
		{name: "malformed unknown token", query: "not-a-claim"},
		{name: "wrong issue in same tree", change: func(c *supervise.Claim) { c.Issue = "LEGION-209" }},
		{name: "wrong project", change: func(c *supervise.Claim) { c.Project = "other" }},
		{name: "controller", change: func(c *supervise.Claim) { c.Role, c.Issue = claim.RoleController, "" }},
		{name: "no issue", change: func(c *supervise.Claim) { c.Issue = "" }},
		{name: "invalid stored role", change: func(c *supervise.Claim) { c.Role = "" }},
		{name: "no durable issue", missingRecord: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := base
			if row.change != nil {
				row.change(&c)
			}
			query := row.query
			if query == "" {
				query = c.Token
			}
			at := row.at
			if at == "" {
				at = phase.Accepting
			}
			records := &completionRecords{issues: map[string]record.Issue{}}
			if !row.missingRecord {
				records.issues["LEGION-208"] = record.Issue{Key: "LEGION-208", Phase: at, Generation: 1}
			}
			opts := completionRecordOptions(at, c, records)
			// A current worker projection contradicts the durable role deliberately.
			state := opts.State.(fakeSource)
			issue := state.state.Issues["LEGION-208"]
			issue.Workers = map[claim.Role]PhaseView{claim.RoleImplementer: {}}
			state.state.Issues["LEGION-208"] = issue
			opts.State = state
			handler := NewServer("127.0.0.1", 0, opts).Handler
			body := recordNaming(t, handler, "192.0.2.1:1", "LEGION-208", query, DaemonAPIVersion())
			wantCompletionPhase(t, body, row.want)
			retroReport := ""
			if row.accepted {
				retroReport = "false"
			}
			wantCompletionRetroReport(t, body, retroReport)
		})
	}
}

// Both keys are removed whole for a caller below the entry, stating its contract or placed by its
// pod's claims, for every stored phase value, and an explicit false with them. An unclaimed
// record and the global state carry neither, and an old read changes neither the next current
// answer nor the source's state.
func TestTheCompletionMetadataIsNarrowedWholeForEveryStoredPhase(t *testing.T) {
	before := entryNumber(completionPhaseContract) - 1
	for _, at := range storedCompletionPhases {
		t.Run(string(at), func(t *testing.T) {
			c := supervise.Claim{Token: "legion-legion-legion-208-architect", Project: "legion", Issue: "LEGION-208", Role: claim.RoleArchitect}
			records := &completionRecords{issues: map[string]record.Issue{"LEGION-208": {Key: "LEGION-208", Phase: at}}}
			opts := completionRecordOptions(at, c, records)
			src := opts.State.(fakeSource)
			src.claims = append(src.claims, podClaims(pauseContract)...)
			opts.State = src
			handler := NewServer("127.0.0.1", 0, opts).Handler
			for _, contract := range []int{before, entryNumber(completionPhaseContract), 0} {
				want, retroReport := string(at), "false"
				if contract == before {
					want, retroReport = "", ""
				}
				body := recordNaming(t, handler, "192.0.2.1:1", c.Issue, c.Token, contract)
				wantCompletionPhase(t, body, want)
				wantCompletionRetroReport(t, body, retroReport)
			}
			legacy := recordNaming(t, handler, statePodAddr+":1", c.Issue, c.Token, 0)
			wantCompletionPhase(t, legacy, "")
			wantCompletionRetroReport(t, legacy, "")
			unclaimed := recordNaming(t, handler, "192.0.2.1:1", c.Issue, "", DaemonAPIVersion())
			wantCompletionPhase(t, unclaimed, "")
			wantCompletionRetroReport(t, unclaimed, "")
			if body := stateAsked(t, handler, "192.0.2.1:1"); strings.Contains(string(body), "completionPhase") || strings.Contains(string(body), "completionRetroReport") {
				t.Fatalf("global state carries completion metadata: %s", body)
			}
			// An old read must not mutate the next current response or the source's map.
			current := recordNaming(t, handler, "192.0.2.1:1", c.Issue, c.Token, DaemonAPIVersion())
			wantCompletionPhase(t, current, string(at))
			wantCompletionRetroReport(t, current, "false")
			if src.state.Issues[c.Issue].CompletionPhase != "" || src.state.Issues[c.Issue].CompletionRetroReport != nil {
				t.Fatal("the route mutated its state source")
			}
		})
	}
}

// completionRetroReport is true for the stored claim's retro marker or for the generation,
// entry and agent of a retained turn on an open retro, and false once that retro closes
// without a marker. It needs no phase: the implementer here runs no run
// at the issue's generation, so no phase is selected for it, and a served retro still reads true.
// It never moves completionPhase either: the architect, which runs no run, keeps the phase its
// issue stands in, retro served or not, and a claim of no task of the plan reads none.
func TestTheRetroDescriptorIsServedRetroRunAloneAndNeedsNoPhase(t *testing.T) {
	const token claim.Token = "legion-legion-legion-208-implementer"
	opened := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	ended := opened.Add(time.Hour)
	twoSinks := &record.StoredPlan{
		Tasks: []record.PlanTask{
			{Task: "a", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			{Task: "b", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		},
		Steps: map[string][]record.PlanStep{
			"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
			"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		},
	}
	marked := func(c *supervise.Claim) { c.ServingRetroRun, c.ServingRetroTask = 1, "a" }
	for _, row := range []struct {
		name        string
		role        claim.Role
		change      func(*supervise.Claim)
		retro       *record.RunRetro
		plan        *record.StoredPlan
		wantPhase   string
		wantReports string
	}{
		{name: "a served marker with no phase selected", change: marked, wantReports: "true"},
		{name: "the retained turn on an open retro", change: func(c *supervise.Claim) { c.ServingGeneration, c.ServedEntry = 1, 2 },
			retro: &record.RunRetro{Issue: "LEGION-208", Generation: 1, Agent: token, Entry: 2, OpenedAt: &opened}, wantReports: "true"},
		{name: "the retained turn once its retro closed", change: func(c *supervise.Claim) { c.ServingGeneration, c.ServedEntry = 1, 2 },
			retro:       &record.RunRetro{Issue: "LEGION-208", Generation: 1, Agent: token, Entry: 2, OpenedAt: &opened, EndedAt: &ended, EndedBy: record.RetroEndReport},
			wantReports: "false"},
		{name: "another agent's open retro", change: func(c *supervise.Claim) { c.ServingGeneration, c.ServedEntry = 1, 2 },
			retro: &record.RunRetro{Issue: "LEGION-208", Generation: 1, Agent: "legion-legion-legion-208-merger", Entry: 2, OpenedAt: &opened}, wantReports: "false"},
		{name: "no retro served", wantReports: "false"},
		{name: "an architect's served marker keeps its standing phase", role: claim.RoleArchitect, change: marked, wantPhase: "merging", wantReports: "true"},
		{name: "an architect serving none", role: claim.RoleArchitect, wantPhase: "merging", wantReports: "false"},
		{name: "a served marker of a claim of no task of the plan", change: marked, plan: twoSinks, wantReports: "true"},
		{name: "an architect's served marker of no task of the plan", role: claim.RoleArchitect, change: marked, plan: twoSinks, wantReports: "true"},
		{name: "a claim of no task of the plan serving none", plan: twoSinks, wantReports: "false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			role := row.role
			if role == "" {
				role = claim.RoleImplementer
			}
			c := supervise.Claim{Token: token, Project: "legion", Issue: "LEGION-208", Tree: "LEGION-208", Role: role}
			if row.change != nil {
				row.change(&c)
			}
			records := &completionRecords{
				issues: map[string]record.Issue{"LEGION-208": {Key: "LEGION-208", Tree: "LEGION-208", Phase: phase.Merging, Generation: 1}},
				plan:   row.plan,
				retro:  row.retro,
			}
			handler := NewServer("127.0.0.1", 0, completionRecordOptions(phase.Merging, c, records)).Handler
			body := recordNaming(t, handler, "192.0.2.1:1", "LEGION-208", token, DaemonAPIVersion())
			wantCompletionPhase(t, body, row.wantPhase)
			wantCompletionRetroReport(t, body, row.wantReports)
			if string(body["phase"]) != `"merging"` {
				t.Fatalf("record phase = %s, want the issue's own standing unchanged", body["phase"])
			}
		})
	}
}

// Every read of the claimed record's snapshot is the answer's: a failed read of the source, the
// claim, the issue, its phases rows, its plan, the claim's run or the retro, and a commit that
// fails, answer 500 with no metadata and leave no transaction open.
func TestTheClaimedRecordRefusesAnIncompleteSnapshot(t *testing.T) {
	for _, failed := range []string{"source", "claim", "issue", "rows", "plan", "run", "retro", "commit"} {
		t.Run(failed, func(t *testing.T) {
			c := supervise.Claim{Token: "legion-legion-legion-208-tester", Project: "legion", Issue: "LEGION-208", Role: claim.RoleTester}
			c.ServingRetroRun, c.ServingRetroTask = 1, "a"
			tx := &fakeTx{}
			if failed == "commit" {
				tx.commitErr = pgx.ErrTxCommitRollback
			}
			records := &completionRecords{issues: map[string]record.Issue{"LEGION-208": {Key: "LEGION-208", Phase: phase.Implementing}}, fail: failed}
			opts := completionRecordOptions(phase.Implementing, c, records)
			opts.StateTransactions = &fakeStateTransactions{tx: tx}
			src := opts.State.(fakeSource)
			switch failed {
			case "source":
				src.err = errors.New("source failed")
			case "claim":
				src.claimErr = errors.New("claim read failed")
			}
			opts.State = src
			handler := NewServer("127.0.0.1", 0, opts).Handler
			response := asked(t, handler, "192.0.2.1:1", "/legion/v1/issues/LEGION-208/record?claim="+string(c.Token), DaemonAPIVersion())
			if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "completionPhase") || strings.Contains(response.Body.String(), "completionRetroReport") {
				t.Fatalf("partial snapshot = %d %s, want 500 without metadata", response.Code, response.Body)
			}
			if failed != "commit" && (!tx.rolledBack || tx.committed) {
				t.Fatalf("failed read left transaction %+v", tx)
			}
		})
	}
}

// A stored claim and issue the state does not record make no record: the route answers its 404.
func TestTheClaimedRecordCannotCreateAnIssueMissingFromTheState(t *testing.T) {
	c := supervise.Claim{Token: "legion-legion-legion-209-tester", Project: "legion", Issue: "LEGION-209", Role: claim.RoleTester}
	records := &completionRecords{issues: map[string]record.Issue{"LEGION-209": {Key: "LEGION-209", Phase: phase.Testing}}}
	handler := NewServer("127.0.0.1", 0, completionRecordOptions(phase.Testing, c, records)).Handler
	response := asked(t, handler, "192.0.2.1:1", "/legion/v1/issues/LEGION-209/record?claim="+string(c.Token), DaemonAPIVersion())
	var failure Failure
	if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusNotFound || failure.Code != recordNotFound {
		t.Fatalf("missing issue = %d %s, want 404 %s", response.Code, response.Body, recordNotFound)
	}
}

// The claimed record names the phase of the run its stored claim ran, read from the store: the
// reviewer whose request for changes ended its run of reviewing, step 4 of the default plan, and
// moved the task back to implementing reads `completionPhase: reviewing`, the phase the completion
// route reads its late completion against (TestHandoffCompleteHoldsALateCompletionToTheRecordOfThePhaseItLeft),
// while the record's own phase stays implementing; and the implementer, whose run the seed opened
// at implementing, reads implementing. Each run is read back first, so the case stands on the
// runs the store holds and on no phase the test assumes.
func TestTheClaimedRecordNamesThePhaseOfTheRunItsStoredClaimRan(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	ranStep(t, h, "LEGION-208", plan.DefaultTask, 4, freshSessionToken(t, "LEGION-208", claim.RoleReviewer), false)
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	for token, want := range map[claim.Token]phase.Phase{reviewer.token: phase.Reviewing, implementer.token: phase.Implementing} {
		if of, ran := runPhaseOf(t, h, "LEGION-208", token); !ran || of != want {
			t.Fatalf("the run of %s is of %q (ran: %t), want %s: this case proves nothing", token, of, ran, want)
		}
	}
	handler := completionMetadataHandler(h, "LEGION-208")

	late := recordNaming(t, handler, "192.0.2.1:1", "LEGION-208", reviewer.token, DaemonAPIVersion())
	wantCompletionPhase(t, late, "reviewing")
	wantCompletionRetroReport(t, late, "false")
	if string(late["phase"]) != `"implementing"` {
		t.Fatalf("record phase = %s, want implementing: no metadata changes the issue's standing", late["phase"])
	}
	current := recordNaming(t, handler, "192.0.2.1:1", "LEGION-208", implementer.token, DaemonAPIVersion())
	wantCompletionPhase(t, current, "implementing")
	wantCompletionRetroReport(t, current, "false")
}

// An open run of an earlier generation names no phase at the issue's generation: the issue's
// tester ran testing, step 3 of the default plan, at generation 1, and the issue was then entered
// at generation 2 in implementing while the store still holds that run open. The claimed record
// of the tester's claim names no completionPhase, as for any claim other than an architect's that
// runs no run at the issue's generation, and the independent descriptor still reads false; the
// implementer's run of generation 2 beside it reads implementing, and the record's own phase stays
// implementing. The open runs are read back first through record.Store.OpenRuns, not the resolver
// under test, so the case stands on the stale run the store holds. Its control:
// record.Store.RunOfClaim's `generation = $3 and claim = $2` read as
// `claim = $2 and (run = 'open' or generation = $3)`, under which the tester's record names
// testing, the phase of its run of generation 1.
func TestTheClaimedRecordNamesNoPhaseFromAnOpenRunOfAnEarlierGeneration(t *testing.T) {
	const key = "LEGION-208"
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, key, phase.Testing)
	h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: testProject, Title: key,
		Phase: phase.Implementing, Generation: 2, Status: "in_progress"})
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	var open []record.Run
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = record.NewStore().OpenRuns(ctx, tx, []string{key})
		return err
	}); err != nil {
		t.Fatalf("read the open runs of %s: %v", key, err)
	}
	runs := make(map[claim.Token]string, len(open))
	for _, run := range open {
		at, _ := run.Phase()
		runs[run.Claim] = "generation " + strconv.FormatUint(run.Ref.Generation(), 10) + " " + string(at)
	}
	if want := map[claim.Token]string{tester.token: "generation 1 testing", implementer.token: "generation 2 implementing"}; !maps.Equal(runs, want) {
		t.Fatalf("the open runs of %s = %v, want %v: this case proves nothing", key, runs, want)
	}
	handler := completionMetadataHandler(h, key)

	stale := recordNaming(t, handler, "192.0.2.1:1", key, tester.token, DaemonAPIVersion())
	wantCompletionPhase(t, stale, "")
	wantCompletionRetroReport(t, stale, "false")
	if string(stale["phase"]) != `"implementing"` {
		t.Fatalf("record phase = %s, want implementing: no metadata changes the issue's standing", stale["phase"])
	}
	current := recordNaming(t, handler, "192.0.2.1:1", key, implementer.token, DaemonAPIVersion())
	wantCompletionPhase(t, current, "implementing")
	wantCompletionRetroReport(t, current, "false")
}

// The retro Legion runs after a done issue's close is a task of no phase, and its implementer runs
// no run at the generation, which the case reads back first: the claimed record names no
// completionPhase, since no phase is guessed from the role or the done issue, and the independent
// descriptor says the claim serves that retro, true with no phase, which routes the rated call to
// its report. A caller below the entry reads neither key. The claim keeps its served marker once
// the report is recorded, so the descriptor stays true and the rated replay is answered as already
// recorded; the completion route decides each call again from its own snapshot.
func TestTheClaimedRecordDescribesTheRetroAfterACloseAndItsRatedReplay(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	worker, _ := newRetroAfterCloseClaim(t, h)
	if of, ran := runPhaseOf(t, h, worker.issue, worker.token); ran {
		t.Fatalf("the retro's implementer runs a run of %s: this case proves nothing", of)
	}
	handler := completionMetadataHandler(h, worker.issue)
	current := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, current, "")
	wantCompletionRetroReport(t, current, "true")
	legacy := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, entryNumber(completionPhaseContract)-1)
	wantCompletionPhase(t, legacy, "")
	wantCompletionRetroReport(t, legacy, "")

	completion(t, h.complete(retroReportBy(worker.grant(t))))
	reported := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, reported, "")
	wantCompletionRetroReport(t, reported, "true")
	refused(t, h.complete(retroReportBy(worker.grant(t))), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	assertIssuePhase(t, h, phase.Done)
}
