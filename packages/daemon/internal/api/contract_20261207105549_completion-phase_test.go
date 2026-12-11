package api

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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

// These literal values are independent of the entry's enum and the selector.
var legacyCompletionPhases = []phase.Phase{
	"admitted", "awaiting_person", "awaiting_children", "planning", "implementing",
	"testing", "reviewing", "step", "accepting", "retro", "merging", "verifying", "done", "held",
}

// completionPhaseStates carries all fourteen phase words and both descriptor values through the
// state and actual claimed-record shape paths. The latter uses stored architect claims and
// served-retro markers rather than a copied selection result.
func completionPhaseStates() State {
	at := time.Date(2026, 12, 7, 10, 55, 49, 0, time.UTC)
	issues := make(map[string]Issue, len(legacyCompletionPhases))
	for i, value := range legacyCompletionPhases {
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

func completionShapeClaim(key string) claim.Token {
	token, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		panic(err)
	}
	return token
}

// completionRecords implements only the scope, retro and running-fix reads required by completion
// metadata. An accidental PR, check or independent claim read cannot return a plausible empty
// answer.
type completionRecords struct {
	record.Store
	issues map[string]record.Issue
	rows   []record.PhaseRow
	plan   *record.StoredPlan
	retro  *record.RunRetro
	fix    *record.TaskFix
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

func (f *completionRecords) NewestRetroAfterClose(_ context.Context, _ pgx.Tx, _ string) (*record.RunRetro, error) {
	return f.retro, f.reading("retro")
}

func (f *completionRecords) RunningFix(_ context.Context, _ pgx.Tx, _ string, _ uint64, _ string) (*record.TaskFix, error) {
	return f.fix, f.reading("fix")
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
			c.ServingRetroRun = 1
		}
		claims = append(claims, c)
	}
	if records == nil {
		return nil, claims
	}
	return records, claims
}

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

// Every expected row is literal. In particular, architect fallback is not an
// authorization assertion, and held-from-merging is held, not an inferred retro.
func TestTheClaimedRecordDescribesTheLegacyRolePhaseMatrix(t *testing.T) {
	matrix := []struct {
		role claim.Role
		want []string
	}{
		{claim.RolePlanner, []string{"planning", "planning", "planning", "planning", "planning", "planning", "planning", "planning", "planning", "planning", "planning", "planning", "planning", "planning"}},
		{claim.RoleImplementer, []string{"implementing", "implementing", "implementing", "implementing", "implementing", "implementing", "implementing", "implementing", "implementing", "retro", "retro", "retro", "implementing", "implementing"}},
		{claim.RoleTester, []string{"testing", "testing", "testing", "testing", "testing", "testing", "testing", "testing", "testing", "testing", "testing", "testing", "testing", "testing"}},
		{claim.RoleReviewer, []string{"reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing", "reviewing"}},
		{claim.RoleMerger, []string{"merging", "merging", "merging", "merging", "merging", "merging", "merging", "merging", "merging", "merging", "merging", "merging", "merging", "merging"}},
		{claim.RoleArchitect, []string{"admitted", "awaiting_person", "awaiting_children", "planning", "implementing", "testing", "reviewing", "step", "accepting", "retro", "merging", "verifying", "done", "held"}},
		// A role the deployment defines, which no constant names.
		{"checker", []string{"step", "step", "step", "step", "step", "step", "step", "step", "step", "step", "step", "step", "step", "step"}},
	}
	for _, row := range matrix {
		for i, at := range legacyCompletionPhases {
			t.Run(string(row.role)+"/"+string(at), func(t *testing.T) {
				c := supervise.Claim{Token: "legion-legion-legion-208-implementer", Project: "legion", Issue: "LEGION-208", Role: row.role}
				records := &completionRecords{issues: map[string]record.Issue{
					"LEGION-208": {Key: "LEGION-208", Tree: "LEGION-208", Generation: 1, Phase: at, Hold: &record.Hold{From: phase.Merging}},
				}}
				handler := NewServer("127.0.0.1", 0, completionRecordOptions(at, c, records)).Handler
				body := recordNaming(t, handler, "192.0.2.1:1", c.Issue, c.Token, DaemonAPIVersion())
				wantCompletionPhase(t, body, row.want[i])
				wantCompletionRetroReport(t, body, "false")
			})
		}
	}
}

func TestTheClaimedRecordUsesStoredIdentityIncludingRetiredClaims(t *testing.T) {
	base := supervise.Claim{Token: "legion-legion-legion-208-implementer", Project: "legion", Issue: "LEGION-208", Tree: "LEGION-208", Role: claim.RoleTester}
	for _, row := range []struct {
		name          string
		change        func(*supervise.Claim)
		query         claim.Token
		at            phase.Phase
		missingRecord bool
		want          string
	}{
		{name: "stored tester on implementer token", want: "testing"},
		{name: "retired reviewer", change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleReviewer, supervise.StateRetired }, want: "reviewing"},
		{name: "retired merger in verifying", at: phase.Verifying, change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleMerger, supervise.StateRetired }, want: "merging"},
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
			if row.want != "" {
				retroReport = "false"
			}
			wantCompletionRetroReport(t, body, retroReport)
		})
	}
}

func TestTheCompletionFieldIsNarrowedWholeForEveryLegacyValue(t *testing.T) {
	before := entryNumber(completionPhaseContract) - 1
	for _, at := range legacyCompletionPhases {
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
