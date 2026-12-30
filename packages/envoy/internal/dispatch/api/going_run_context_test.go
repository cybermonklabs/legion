package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestACommandBarRunKeepsTheTickedIssuesTheSelectionAndTheAgentOnThePage(t *testing.T) {
	t.Parallel()
	mux, db, _, _ := newRegisteredTestServer(t, testServerOptions{})
	ticked := func(count int) []string {
		keys := make([]string, count)
		for n := range keys {
			keys[n] = fmt.Sprintf("FERRY-%d", n+1)
		}
		return keys
	}
	blocks := func(count int) []string {
		refs := make([]string, count)
		for n := range refs {
			refs[n] = fmt.Sprintf("dispatch://FERRY-1/spec#b-c%d", n+1)
		}
		return refs
	}
	for name, tc := range map[string]struct {
		context goingContextInput
		refusal string
	}{
		"51 ticked issues":       {goingContextInput{Issues: ticked(51)}, "context.issues holds 51 issues, and one plan changes at most 50; select fewer"},
		"a ticked word":          {goingContextInput{Issues: []string{"FERRY-1", "ferry"}}, "context.issues must hold issue keys only"},
		"a session with a space": {goingContextInput{Session: "ses one"}, "context.session must be an agent session id or empty"},
		"a bare block id":        {goingContextInput{Block: "c1"}, "context.block and context.blocks must hold references of blocks of documents"},
		"a bare block id among blocks": {goingContextInput{Blocks: []string{"dispatch://FERRY-1/spec#b-c1", "c2"}},
			"context.block and context.blocks must hold references of blocks of documents"},
		"21 blocks":                  {goingContextInput{Blocks: blocks(21)}, "context.blocks holds 21 blocks, and a selection touches at most 20; select less text"},
		"4001 selected characters":   {goingContextInput{Blocks: blocks(1), Selection: strings.Repeat("a", 4001)}, "context.selection is longer than 4000 characters"},
		"2001 selected faces":        {goingContextInput{Blocks: blocks(1), Selection: strings.Repeat("\U0001F600", 2001)}, "context.selection is longer than 4000 characters"},
		"a selection with no blocks": {goingContextInput{Selection: "nightly"}, "context.selection needs context.blocks"},
		"a block that is not the first of blocks": {goingContextInput{Block: blocks(2)[1], Blocks: blocks(2)},
			"context.block must be the first of context.blocks"},
	} {
		res := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: "close these", Context: &tc.context}, "alice")
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), tc.refusal) {
			t.Errorf("%s: start a run = %d %s, want 400 %q", name, res.Code, res.Body, tc.refusal)
		}
	}
	for name, tc := range map[string]struct {
		context goingContextInput
		want    goingrun.Context
	}{
		"50 ticked issues": {goingContextInput{Issues: ticked(50)}, goingrun.Context{Issues: ticked(50)}},
		"the whole screen": {
			goingContextInput{Project: "FERRY", Issues: []string{" FERRY-2", "FERRY-1", "FERRY-2"}, Block: "dispatch://FERRY-1/spec#b-c1", Session: "ses_01"},
			goingrun.Context{Project: "FERRY", Issues: []string{"FERRY-2", "FERRY-1"}, Block: "dispatch://FERRY-1/spec#b-c1",
				Blocks: []string{"dispatch://FERRY-1/spec#b-c1"}, Session: "ses_01"},
		},
		"20 blocks and 4000 selected characters": {
			goingContextInput{Blocks: blocks(20), Selection: strings.Repeat("a", 4000)},
			goingrun.Context{Block: blocks(1)[0], Blocks: blocks(20), Selection: strings.Repeat("a", 4000)},
		},
		"blocks, a repeat and the first of them as block": {
			goingContextInput{Block: blocks(1)[0], Blocks: append(blocks(2), blocks(1)...), Selection: " nightly at 02:00. It takes "},
			goingrun.Context{Block: blocks(1)[0], Blocks: blocks(2), Selection: "nightly at 02:00. It takes"},
		},
	} {
		res := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: "close these", Context: &tc.context}, "alice")
		if res.Code != http.StatusCreated {
			t.Errorf("%s: start a run = %d %s, want 201", name, res.Code, res.Body)
			continue
		}
		var raw []byte
		if err := db.Pool.QueryRow(t.Context(), `select context from going_runs where id = $1::uuid`, decodeBody[struct{ ID string }](t, res).ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var kept goingrun.Context
		if err := json.Unmarshal(raw, &kept); err != nil {
			t.Fatal(err)
		}
		if kept.Path != tc.want.Path || kept.Project != tc.want.Project || kept.Issue != tc.want.Issue || kept.Block != tc.want.Block ||
			kept.Session != tc.want.Session || !slices.Equal(kept.Issues, tc.want.Issues) || !slices.Equal(kept.Blocks, tc.want.Blocks) ||
			kept.Selection != tc.want.Selection {
			t.Errorf("%s: the run keeps %+v, want %+v", name, kept, tc.want)
		}
	}
}

func TestThePlannerReadsTheTickedIssuesAndTheSelectedTextAsThePerson(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	first := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	second := decodeBody[model.Issue](t, createIssueRequest(t, w.alice, map[string]any{"project": commandWitnessProject, "title": "Pier work"})).Key
	blockOf := func(issue model.Issue) string {
		t.Helper()
		ids := blockIDsByText(t, w.alice, issue.PrimaryArtifactID)
		if len(ids) != 1 {
			t.Fatalf("the spec of %s holds the blocks %v, want one", issue.Key, ids)
		}
		for _, id := range ids {
			return "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(id)
		}
		return ""
	}
	shown := createSpecIssue(t, w.alice, commandWitnessProject, "The ferry leaves at noon.\n")
	createTestIssue(t, w.alice, "VAULT", "Vault work")
	vault := createSpecIssue(t, w.alice, "VAULT", "The vault opens at dawn.\n")
	shownBlock, vaultBlock := blockOf(shown), blockOf(vault)
	seedExec(t, w.db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob)
	requireCommandStatus(t, "control: alice cannot read "+vault.Key, dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""), http.StatusNotFound)
	heard := &shownStates{}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:status", "selected"},
		picks: map[string]string{"status:" + first: "done", "status:" + second: "done"}, shown: heard}, "")
	events := func(path string) string {
		t.Helper()
		var told string
		if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data::text, ' | ' order by sequence), '') from going_run_events where run_id = $1::uuid`,
			strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&told); err != nil {
			t.Fatal(err)
		}
		return told
	}

	path := w.ask(t, goingRunInput{Words: "close these", Line: "do", Context: &goingContextInput{Project: commandWitnessProject,
		Issues: []string{first, vault.Key, second}, Block: shownBlock}})
	w.reaches(t, path, "waiting")
	var planned []string
	for _, row := range w.readPlan(t, path).Rows {
		planned = append(planned, row.Issue)
	}
	if want := []string{first, second}; !slices.Equal(planned, want) {
		t.Errorf("the plan changes %v, want the readable ticked issues %v", planned, want)
	}
	told := events(path)
	for _, want := range []string{"Left out: " + vault.Key + ", which you selected and I cannot find", "Read the selected text"} {
		if !strings.Contains(told, want) {
			t.Errorf("the run's events do not say %q:\n%s", want, told)
		}
	}
	if strings.Contains(told, "vault opens") {
		t.Errorf("the run's events tell of %s, which alice cannot read:\n%s", vault.Key, told)
	}
	if states := heard.all(); !strings.Contains(states, "The ferry leaves at noon.") || strings.Contains(states, vault.Key) {
		t.Errorf("the planner was shown %s, want the selected text of %s and nothing of %s", states, shown.Key, vault.Key)
	}

	hidden := w.ask(t, goingRunInput{Words: "close these", Line: "do", Context: &goingContextInput{Project: commandWitnessProject,
		Issues: []string{first}, Block: vaultBlock}})
	w.reaches(t, hidden, "waiting")
	if told := events(hidden); strings.Contains(told, "Read the selected text") || strings.Contains(heard.all(), "vault opens") {
		t.Errorf("the planner read a block of %s, which alice cannot read:\n%s\n%s", vault.Key, told, heard.all())
	}
}

func TestThePlannerKeepsTheSelectedTextOnlyWhereThePersonMayReadBlocksThatHoldIt(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	first := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	refsOf := func(issue model.Issue, words ...string) []string {
		t.Helper()
		ids := blockIDsByText(t, w.alice, issue.PrimaryArtifactID)
		refs := make([]string, len(words))
		for n, word := range words {
			for shown, id := range ids {
				if strings.Contains(shown, word) {
					refs[n] = "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(id)
				}
			}
			if refs[n] == "" {
				t.Fatalf("the spec of %s holds no block with %q: %v", issue.Key, word, ids)
			}
		}
		return refs
	}
	shown := createSpecIssue(t, w.alice, commandWitnessProject, "The ferry leaves at noon.\n\nIt returns at [dusk](https://example.com/dusk).\n")
	createTestIssue(t, w.alice, "VAULT", "Vault work")
	vault := createSpecIssue(t, w.alice, "VAULT", "The vault opens at dawn.\n")
	ferry, hidden := refsOf(shown, "ferry leaves", "returns"), refsOf(vault, "vault opens")[0]
	seedExec(t, w.db, "make VAULT bob's private project", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob)
	requireCommandStatus(t, "control: alice cannot read "+vault.Key, dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""), http.StatusNotFound)
	script := startChangePlanner(t, w.server, &scriptedDecisions{}, "")
	for name, tc := range map[string]struct {
		blocks    []string
		block     string
		selection string
		kept      string
		read      []string
	}{
		"two blocks that hold the text":   {blocks: ferry, selection: "leaves at noon.\n\nIt returns at dusk", kept: "leaves at noon.\n\nIt returns at dusk", read: ferry},
		"a text the blocks do not hold":   {blocks: ferry, selection: "leaves at midnight", read: ferry},
		"a block the person may not read": {blocks: []string{ferry[1], hidden}, selection: "It returns at dusk. The vault opens", read: ferry[1:]},
		"block alone, from an older page": {block: ferry[0], read: ferry[:1]},
	} {
		heard := &shownStates{}
		script.Store(&scriptedDecisions{yes: []string{"op:status", "selected"}, picks: map[string]string{"status:" + first: "done"}, shown: heard})
		path := w.ask(t, goingRunInput{Words: "close these: " + name, Line: "do", Context: &goingContextInput{Project: commandWitnessProject,
			Issues: []string{first}, Block: tc.block, Blocks: tc.blocks, Selection: tc.selection}})
		w.reaches(t, path, "waiting")
		heard.Lock()
		states := slices.Clone(heard.states)
		heard.Unlock()
		if len(states) == 0 {
			t.Fatalf("%s: the planner asked the model nothing", name)
		}
		shown := false
		for _, state := range states {
			var given struct {
				Text   *string `json:"selected_text"`
				Blocks *[]struct {
					Ref  string `json:"ref"`
					Text string `json:"text"`
				} `json:"selected_blocks"`
			}
			if err := json.Unmarshal([]byte(state), &given); err != nil {
				t.Fatal(err)
			}
			var read []string
			if given.Blocks != nil {
				shown = true
				for _, block := range *given.Blocks {
					read = append(read, block.Ref)
				}
			}
			switch {
			case tc.kept == "" && given.Text != nil:
				t.Errorf("%s: the planner was shown the selected text %q, want none", name, *given.Text)
			case tc.kept != "" && given.Blocks != nil && (given.Text == nil || *given.Text != tc.kept):
				t.Errorf("%s: the planner was shown %s, want the selected text %q", name, state, tc.kept)
			case given.Blocks != nil && !slices.Equal(read, tc.read):
				t.Errorf("%s: the planner was shown the blocks %q, want %q", name, read, tc.read)
			case strings.Contains(state, "vault opens"):
				t.Errorf("%s: the planner was shown %s, which tells of %s that alice cannot read", name, state, vault.Key)
			default:
				continue
			}
			break
		}
		if !shown {
			t.Errorf("%s: no judgment showed the selected blocks:\n%s", name, strings.Join(states, "\n"))
		}
	}
}
