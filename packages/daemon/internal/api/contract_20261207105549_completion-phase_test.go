package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

type completionRecordSource struct {
	fakeSource
	claims *store.Store
	key    string
}

func (s completionRecordSource) Record(ctx context.Context, tx pgx.Tx, _ string) (State, error) {
	issue, err := record.NewStore().Issue(ctx, tx, s.key)
	if err != nil {
		return State{}, err
	}
	state := State{Issues: map[string]Issue{}}
	if issue != nil {
		state.Issues[s.key] = Issue{Key: issue.Key, Tree: issue.Tree, Generation: issue.Generation, Phase: issue.Phase}
	}
	return state, nil
}

func (s completionRecordSource) Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error) {
	return s.claims.ClaimOfProjectTx(ctx, tx, testProject, token)
}

func completionMetadataHandler(h *harness, key string) http.Handler {
	return NewServer("127.0.0.1", 0, Options{
		Project: testProject, Record: record.NewStore(), StateTransactions: h.store.Pool(),
		State: completionRecordSource{claims: h.store, key: key}, OperatorToken: testOperatorToken,
	}).Handler
}
