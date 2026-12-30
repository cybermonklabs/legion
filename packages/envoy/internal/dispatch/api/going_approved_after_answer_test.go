package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w commandWitness) setVisibility(t *testing.T, project, visibility, by string) {
	t.Helper()
	accessWrite(t, w.db, "make "+project+" "+visibility, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.server.deps.Events, project, visibility, model.Actor{Kind: "user", ID: by})
		return err
	})
}

func (w commandWitness) endOf(t *testing.T, path string) string {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (string, bool) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[struct {
			State  string `json:"state"`
			Reason string `json:"stop_reason"`
		}](t, res)
		return strings.TrimSpace(run.State + " " + run.Reason), run.State == "done" || run.State == "failed" || run.State == "stopped"
	})
}

func (w commandWitness) expireLease(t *testing.T, run string) {
	t.Helper()
	if _, err := w.db.Pool.Exec(t.Context(), `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
		t.Fatal(err)
	}
}

func (w commandWitness) growSavedReads(t *testing.T, run string) {
	t.Helper()
	var held int
	if err := w.db.Pool.QueryRow(t.Context(), `
		with read as (
			select body || jsonb_build_object('result', (body->>'result') || repeat(' ', 512 * 1024)) as body, note
			from going_run_steps where run_id = $1::uuid and kind = 'tool' order by step desc limit 1
		), grown as (
			insert into going_run_steps (run_id, step, kind, body, note, created_at)
			select $1::uuid, (select max(step) from going_run_steps where run_id = $1::uuid) + n, 'tool', read.body, read.note, now()
			from read, generate_series(1, 5) n returning octet_length(body::text) as size
		)
		select coalesce(sum(size), 0) from grown`, run).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held <= 2<<20 {
		t.Fatalf("the run holds %d bytes of saved reads, want more than 2 MiB", held)
	}
}

func TestAnApprovedChangeIsMadeWhateverTheAnswerBeforeItRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words string
		meanwhile   func(*testing.T, commandWitness, string)
		approved    func(*testing.T, commandWitness)
	}{
		{name: "it read only what was there", words: "why is FERRY-1 still open, and close it"},
		{name: "it read a word that only looks like an issue", words: "why does FERRY-1 break UTF-8 names, and close it"},
		{name: "it read a project that the person lost after the approval", words: "why does FERRY-1 wait for VAULT-1, and close FERRY-1",
			approved: func(t *testing.T, w commandWitness) {
				w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessBob)
			}},
		{name: "it read more than 2 MiB", words: "why is FERRY-1 still open, and close it",
			meanwhile: func(t *testing.T, w commandWitness, run string) { w.growSavedReads(t, run) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp sticks in frost")
			createTestIssue(t, w.alice, "VAULT", "Harbour gate waits for its key")
			writer := &recordedWriter{answer: "[" + issue + "](1) waits for a spare part."}
			startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks", "op:status"}, picks: map[string]string{"status:" + issue: "done"}},
				"", func(a *AgentListener) { a.s.deps.ChangeWriter = writer })
			path := w.ask(t, goingRunInput{Words: tc.words, Line: "do"})
			w.reaches(t, path, "waiting")
			if w.replies(t, path) == "" {
				t.Fatal("the run waits for its approval with no answer before it")
			}
			if tc.meanwhile != nil {
				tc.meanwhile(t, w, strings.TrimPrefix(path, commandBarRuns+"/"))
			}
			hold := w.holdWrites(t, path)
			w.approve(t, path)
			if tc.approved != nil {
				tc.approved(t, w)
			}
			hold.Release()
			end := w.endOf(t, path)
			var status string
			if err := w.db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if end != "done" || status != "done" {
				t.Fatalf("after the approval the run ends %q and %s is %q, want both done", end, issue, status)
			}
		})
	}
}

func TestAnAnswerCutByARestartIsGivenWhateverItHadRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key string
		grow      bool
	}{
		{name: "an issue", key: "FERRY-1"},
		{name: "nothing, for the issue was not there", key: "FERRY-999"},
		{name: "more than 2 MiB", key: "FERRY-1", grow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp sticks in frost")
			path := w.ask(t, goingRunInput{Words: "how is " + issue + " going", Line: "ask"})
			run := strings.TrimPrefix(path, commandBarRuns+"/")
			planner := w.server.changePlanner(ctx)
			claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "before-restart"})
			if refusal != nil || claim.Run == nil {
				t.Fatalf("claim the run: %+v, %v", claim, refusal)
			}
			if _, err := (questionWork{&changeWork{a: planner, run: *claim.Run}}).Get(ctx, "Read "+tc.key, "/api/v2/issues/"+tc.key); err != nil {
				t.Fatal(err)
			}
			if tc.grow {
				w.growSavedReads(t, run)
			}
			var saved int
			if err := w.db.Pool.QueryRow(ctx, `select max(step) from going_run_steps where run_id = $1::uuid`, run).Scan(&saved); err != nil {
				t.Fatal(err)
			}
			w.expireLease(t, run)
			writer := &recordedWriter{answer: "[" + issue + "](1) waits for a spare part."}
			startChangePlanner(t, w.server, &scriptedDecisions{}, "", func(a *AgentListener) { a.s.deps.ChangeWriter = writer })
			if end := w.endOf(t, path); end != "done" {
				t.Fatalf("the run ends %q after the restart, want done", end)
			}
			if got, want := w.replies(t, path), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
				t.Fatalf("the run replied %q after the restart, want %q", got, want)
			}
			var read, replied int
			if err := w.db.Pool.QueryRow(ctx, `select count(*) filter (where kind = 'tool'), count(*) filter (where note = 'Replied')
				from going_run_steps where run_id = $1::uuid and step > $2`, run, saved).Scan(&read, &replied); err != nil {
				t.Fatal(err)
			}
			if read == 0 || replied != 1 {
				t.Fatalf("after the restart the run saved %d reads and %d replies behind its step %d, want its reads and one reply", read, replied, saved)
			}
		})
	}
}

func TestAgentSocketTakesOverARunWhoseSavedReadFoundNothing(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	createTestIssue(t, mux, commandWitnessProject, "Ferry ramp sticks in frost")
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx := t.Context()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := startCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "first"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim = %+v, %v", claim, err)
	}
	for number, key := range []string{"FERRY-1", "UTF-8"} {
		arguments := json.RawMessage(`{"path":"/api/v2/issues/` + key + `"}`)
		read, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Step: number + 1, Call: 1,
			Kind: agentwire.KindRoute, Tool: questionReadTool, Arguments: arguments})
		if want := map[string]int{"FERRY-1": http.StatusOK, "UTF-8": http.StatusNotFound}[key]; err != nil || read.Status != want {
			t.Fatalf("read %s = status %d, %v; want %d", key, read.Status, err, want)
		}
		body, err := agentwire.SavedResultBody(questionReadTool, arguments, number+1, 1, read.Status, read.Body, read.Cut)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Step: number + 1,
			Kind: agentwire.StepTool, Body: body, Note: "Read " + key}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
		t.Fatal(err)
	}
	claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: "second"})
	if err != nil || claim.Run == nil || len(claim.Run.History) != 2 {
		t.Fatalf("the takeover of a run whose second read found nothing = %+v, %v; want the run with its two steps", claim, err)
	}
}
