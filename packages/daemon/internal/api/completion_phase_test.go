package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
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

func (f *completionRecords) RunOfEntry(_ context.Context, _ pgx.Tx, _ string, _ uint64, token claim.Token, role claim.Role, entry int64) (record.Run, bool, error) {
	found := f.run.Ref.Kind() != "" && f.run.Claim == token && f.run.Role == role && f.run.Entry.Entry == entry
	if !found {
		return record.Run{}, false, f.reading("entry run")
	}
	return f.run, true, f.reading("entry run")
}

func (f *completionRecords) RetroOfAgent(_ context.Context, _ pgx.Tx, issue string, generation uint64, agent claim.Token) (*record.RunRetro, error) {
	if r := f.retro; r != nil && r.Issue == issue && r.Generation == generation && r.Agent == agent {
		return r, f.reading("retro")
	}
	return nil, f.reading("retro")
}

func (f *completionRecords) RetroOfTask(_ context.Context, _ pgx.Tx, key record.TaskRetroKey) (*record.RunRetro, error) {
	if r := f.retro; r != nil && r.Key() == key {
		return r, f.reading("retro")
	}
	return nil, f.reading("retro")
}

func recordNaming(t *testing.T, handler http.Handler, remote, key string, token claim.Token) map[string]json.RawMessage {
	t.Helper()
	target := "/legion/v1/issues/" + key + "/record"
	if token != "" {
		target += "?claim=" + url.QueryEscape(string(token))
	}
	response := asked(t, handler, remote, target)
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

func TestTheClaimedRecordAcceptsOnlyAStoredClaimOfItsIssue(t *testing.T) {
	t.Parallel()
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
		{name: "retired reviewer", change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleReviewer, supervise.StateQueued }, accepted: true},
		{name: "retired merger in verifying", at: phase.Verifying, change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleMerger, supervise.StateQueued }, accepted: true},
		{name: "stored architect on implementer token", change: func(c *supervise.Claim) { c.Role = claim.RoleArchitect }, accepted: true, want: "accepting"},
		{name: "retired architect in verifying", at: phase.Verifying, change: func(c *supervise.Claim) { c.Role, c.State = claim.RoleArchitect, supervise.StateQueued }, accepted: true, want: "verifying"},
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
			state := opts.State.(fakeSource)
			issue := state.state.Issues["LEGION-208"]
			issue.Workers = map[claim.Role]PhaseView{claim.RoleImplementer: {}}
			state.state.Issues["LEGION-208"] = issue
			opts.State = state
			handler := NewServer("127.0.0.1", 0, opts).Handler
			body := recordNaming(t, handler, "192.0.2.1:1", "LEGION-208", query)
			wantCompletionPhase(t, body, row.want)
			retroReport := ""
			if row.accepted {
				retroReport = "false"
			}
			wantCompletionRetroReport(t, body, retroReport)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRetroDescriptorIsServedRetroRunAloneAndNeedsNoPhase(t *testing.T) {
	t.Parallel()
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
	marked := func(c *supervise.Claim) { c.ServingRetroRun = 1 }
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
			body := recordNaming(t, handler, "192.0.2.1:1", "LEGION-208", token)
			wantCompletionPhase(t, body, row.wantPhase)
			wantCompletionRetroReport(t, body, row.wantReports)
			if string(body["phase"]) != `"merging"` {
				t.Fatalf("record phase = %s, want the issue's own standing unchanged", body["phase"])
			}
		})
	}
}

func TestTheClaimedRecordRefusesAnIncompleteSnapshot(t *testing.T) {
	t.Parallel()
	for _, failed := range []string{"source", "claim", "issue", "rows", "plan", "run", "retro", "commit"} {
		t.Run(failed, func(t *testing.T) {
			c := supervise.Claim{Token: "legion-legion-legion-208-tester", Project: "legion", Issue: "LEGION-208", Role: claim.RoleTester}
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
			response := asked(t, handler, "192.0.2.1:1", "/legion/v1/issues/LEGION-208/record?claim="+string(c.Token))
			if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "completionPhase") || strings.Contains(response.Body.String(), "completionRetroReport") {
				t.Fatalf("partial snapshot = %d %s, want 500 without metadata", response.Code, response.Body)
			}
			if failed != "commit" && (!tx.rolledBack || tx.committed) {
				t.Fatalf("failed read left transaction %+v", tx)
			}
		})
	}
}

func TestTheClaimedRecordCannotCreateAnIssueMissingFromTheState(t *testing.T) {
	t.Parallel()
	c := supervise.Claim{Token: "legion-legion-legion-209-tester", Project: "legion", Issue: "LEGION-209", Role: claim.RoleTester}
	records := &completionRecords{issues: map[string]record.Issue{"LEGION-209": {Key: "LEGION-209", Phase: phase.Testing}}}
	handler := NewServer("127.0.0.1", 0, completionRecordOptions(phase.Testing, c, records)).Handler
	response := asked(t, handler, "192.0.2.1:1", "/legion/v1/issues/LEGION-209/record?claim="+string(c.Token))
	var failure Failure
	if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusNotFound || failure.Code != recordNotFound {
		t.Fatalf("missing issue = %d %s, want 404 %s", response.Code, response.Body, recordNotFound)
	}
}
