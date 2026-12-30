package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func barRunSays(t *testing.T, as http.Handler, run string) string {
	t.Helper()
	res := dispatchRequest(t, as, http.MethodGet, commandBarRuns+"/"+run+"/events", nil, "")
	requireCommandStatus(t, "read the run's events", res, http.StatusOK)
	return res.Body.String()
}

func barRunReply(t *testing.T, as http.Handler, run string) string {
	t.Helper()
	res := dispatchRequest(t, as, http.MethodGet, commandBarRuns+"/"+run, nil, "")
	requireCommandStatus(t, "read the run", res, http.StatusOK)
	return decodeBody[struct{ Reply string }](t, res).Reply
}

func barRunEnds(t *testing.T, as http.Handler, run string) string {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (string, bool) {
		res := dispatchRequest(t, as, http.MethodGet, commandBarRuns+"/"+run, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		ended := decodeBody[struct {
			State  string `json:"state"`
			Reason string `json:"stop_reason"`
		}](t, res)
		return strings.TrimSpace(ended.State + " " + ended.Reason), ended.State == "done" || ended.State == "failed" || ended.State == "stopped"
	})
}

type writerThatWaits struct {
	entered chan struct{}
	left    chan error
}

func (w writerThatWaits) Write(ctx context.Context, _ changeplan.Bound, _, _ string) (changeplan.Written, error) {
	w.entered <- struct{}{}
	<-ctx.Done()
	w.left <- context.Cause(ctx)
	return changeplan.Written{}, ctx.Err()
}

type writerThatFails struct{}

func (writerThatFails) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	return changeplan.Written{Tokens: 1}, errors.New("the model is not there")
}

func TestARunsWordsAreShownOnlyWhileTheirReaderMaySeeAllTheyWereMadeFrom(t *testing.T) {
	t.Parallel()
	asked := func(words, line string, decisions *scriptedDecisions, writer ChangeWriter, ends string) func(*testing.T, commandWitness) string {
		return func(t *testing.T, w commandWitness) string {
			startChangePlanner(t, w.server, decisions, "", agentWrites(writer))
			run := startBarRun(t, w.bob, goingRunInput{Words: words, Line: line})
			if got := barRunEnds(t, w.bob, run); !strings.HasPrefix(got, ends) {
				t.Fatalf("the run ends %q, want %s", got, ends)
			}
			return run
		}
	}
	for _, tc := range []struct {
		name, says string
		run        func(*testing.T, commandWitness) string
	}{
		{"an answer", harbourAnswer, asked("what is VAULT-1 about", "ask", &scriptedDecisions{}, &recordedWriter{answer: harbourAnswer}, "done")},
		{"a run that failed after its reads", "VAULT-1", asked("what is VAULT-1 about", "ask", &scriptedDecisions{}, writerThatFails{}, "failed")},
		{"a question back", "I cannot find FERRY-999", asked("close VAULT-1 and FERRY-999", "do",
			&scriptedDecisions{yes: []string{"op:status", "key:VAULT-1", "key:FERRY-999"}, picks: map[string]string{"status:VAULT-1": "done"}}, &recordedWriter{}, "done")},
		{"a run that its person stopped while it wrote", "VAULT-1", func(t *testing.T, w commandWitness) string {
			writer := writerThatWaits{entered: make(chan struct{}, 1), left: make(chan error, 1)}
			startChangePlanner(t, w.server, &scriptedDecisions{}, "", agentWrites(writer))
			run := startBarRun(t, w.bob, goingRunInput{Words: "what is VAULT-1 about", Line: "ask"})
			testwait.Receive(t, "the answer to be asked for", writer.entered)
			requireCommandStatus(t, "stop the run", dispatchRequest(t, w.bob, http.MethodPut, commandBarRuns+"/"+run+"/state",
				map[string]string{"state": "stopped"}, ""), http.StatusOK)
			return run
		}},
		{"an answer and the plan after it", harbourAnswer, func(t *testing.T, w commandWitness) string {
			startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks", "op:status"}, picks: map[string]string{"status:VAULT-1": "done"}}, "",
				agentWrites(&recordedWriter{answer: harbourAnswer}))
			run := startBarRun(t, w.bob, goingRunInput{Words: "why is VAULT-1 still open, and close it", Line: "do"})
			testwait.Until(t, "the plan to wait", func() (string, bool) {
				res := dispatchRequest(t, w.bob, http.MethodGet, commandBarRuns+"/"+run, nil, "")
				state := decodeBody[struct{ State string }](t, res).State
				return state, state == "waiting"
			})
			requireCommandStatus(t, "stop the run", dispatchRequest(t, w.bob, http.MethodPut, commandBarRuns+"/"+run+"/state",
				map[string]string{"state": "stopped"}, ""), http.StatusOK)
			return run
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
			createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
			run := tc.run(t, w)
			whole, reply := barRunSays(t, w.bob, run), barRunReply(t, w.bob, run)
			if !strings.Contains(whole, tc.says) || strings.Contains(whole, goingWordsHidden) {
				t.Fatalf("while bob sees VAULT its run says:\n%s\nwant %q in it", whole, tc.says)
			}
			var bare int
			if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events e
				where e.run_id = $1::uuid and e.name not in ('plan', 'row', 'end') and not exists (select from going_run_steps s
				where s.run_id = e.run_id and s.body ? 'made_from' and s.created_at <= e.created_at)`, run).Scan(&bare); err != nil || bare != 0 {
				t.Errorf("%d words of the run were saved before what they were made from (%v)", bare, err)
			}

			w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			lost := barRunSays(t, w.bob, run)
			for _, word := range []string{harbourCode, "VAULT", "Harbour", tc.says} {
				if strings.Contains(lost, word) {
					t.Errorf("after bob lost VAULT its run still says %q:\n%s", word, lost)
				}
			}
			if strings.Count(lost, goingWordsHidden) != 1 || strings.Count(lost, "event: end\n") != 1 {
				t.Errorf("after bob lost VAULT its run says:\n%s\nwant the one fixed line and its end", lost)
			}
			hidden := goingWordsHidden
			if reply == "" {
				hidden = ""
			}
			if got := barRunReply(t, w.bob, run); got != hidden {
				t.Errorf("after bob lost VAULT the read of its run holds the reply %q, want %q", got, hidden)
			}
			if resumed := barRunSaysAfter(t, w.bob, run, 1); strings.Contains(resumed, "VAULT") || strings.Contains(resumed, harbourCode) {
				t.Errorf("a stream that goes on after its first event says:\n%s", resumed)
			}

			w.setVisibility(t, "VAULT", model.ProjectPublic, commandWitnessAlice)
			if again := barRunSays(t, w.bob, run); again != whole {
				t.Errorf("after bob got VAULT back its run says:\n%s\nwant what it said before:\n%s", again, whole)
			}
			if again := barRunReply(t, w.bob, run); again != reply {
				t.Errorf("after bob got VAULT back the read of its run holds the reply %q, want %q", again, reply)
			}
		})
	}
}

func barRunSaysAfter(t *testing.T, as http.Handler, run string, after int) string {
	t.Helper()
	res := dispatchRequest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Last-Event-ID", strconv.Itoa(after))
		as.ServeHTTP(w, r)
	}), http.MethodGet, commandBarRuns+"/"+run+"/events", nil, "")
	requireCommandStatus(t, "read the run's later events", res, http.StatusOK)
	return res.Body.String()
}

func TestATokenHearsOnlyARunWhoseSourcesTheTokenReads(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	c := w.converse(t, w.alice)
	c.ask(t, "what is VAULT-1 about", harbourAnswer, &scriptedDecisions{})
	vault := c.last
	c.ask(t, "what is FERRY-1 about", "The winter timetable is on its way.", &scriptedDecisions{})
	after := c.last
	token := w.tokenFor(t, commandWitnessProject)
	c.as, c.last = token, ""
	c.ask(t, "what is FERRY-1 about", "The winter timetable is on its way.", &scriptedDecisions{})
	ferry := c.last
	if browser := barRunSays(t, w.alice, vault); !strings.Contains(browser, harbourAnswer) {
		t.Fatalf("alice's browser hears:\n%s\nwant the answer", browser)
	}
	for name, run := range map[string]string{"an answer from VAULT": vault, "an answer that follows one from VAULT": after} {
		if limited := barRunSays(t, token, run); strings.Contains(limited, harbourCode) || strings.Contains(limited, "VAULT") || !strings.Contains(limited, goingWordsHidden) {
			t.Errorf("a token for %s alone hears %s:\n%s", commandWitnessProject, name, limited)
		}
		if reply := barRunReply(t, token, run); reply != goingWordsHidden {
			t.Errorf("a token for %s alone reads %s as %q", commandWitnessProject, name, reply)
		}
	}
	if limited := barRunSays(t, token, ferry); !strings.Contains(limited, "on its way") || strings.Contains(limited, goingWordsHidden) {
		t.Errorf("a token for %s alone hears an answer from %s as:\n%s\nwant it whole", commandWitnessProject, commandWitnessProject, limited)
	}
}

func TestARunThatSaysNothingOfWhatItReadIsShownWholeAndGivenToNoFollowUp(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	c.ask(t, "what is VAULT-1 about", harbourAnswer, &scriptedDecisions{})
	whole := barRunSays(t, w.bob, c.last)
	seedExec(t, w.db, "a run of the server before", `update going_run_steps set body = body - 'made_from' where run_id = $1`, c.last)
	if again := barRunSays(t, w.bob, c.last); again != whole || !strings.Contains(whole, harbourAnswer) {
		t.Errorf("the run says:\n%s\nwant what it said before:\n%s", again, whole)
	}
	c.requireEarlierAnswer(t, "with no list of what it was made from", false)
}

func TestARunOnWhatItsReaderNeverSawShowsItsWords(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	c := w.converse(t, w.bob)
	for _, words := range []string{"what is VAULT-1 about", "how many open issues does VAULT have", "what is NOWHERE-1 about"} {
		c.last = ""
		c.ask(t, words, "Nothing more is written there.", &scriptedDecisions{})
		if said := barRunSays(t, w.bob, c.last); strings.Contains(said, goingWordsHidden) || !strings.Contains(said, "event: reply\n") {
			t.Errorf("%q answers a reader who never saw VAULT:\n%s\nwant its own words, which do not say that VAULT is there", words, said)
		}
	}
}

func TestARunThatSaysWhatItReadIsJudgedByThatAndItsEndByTheNamesInIt(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	private := w.vaultIssue(t)
	token := w.ferryToken(t)
	const nowhere = "NOWHERE-1"
	reason := "CALL_FAILED: could not read " + private
	paths := map[string]string{}
	var client agentwire.Client
	for _, run := range []struct{ name, readFrom, named string }{
		{"names a hidden issue", commandWitnessProject, private},
		{"names an issue that is not there", commandWitnessProject, nowhere},
		{"was made from a hidden project", "VAULT", nowhere},
	} {
		path := w.ask(t, goingRunInput{Words: "what is the ferry work about", Line: "ask"})
		id := strings.TrimPrefix(path, commandBarRuns+"/")
		var lease string
		if len(paths) == 0 {
			var call agentwire.CallRequest
			client, call = e4Lease(t, w.server, id)
			lease = call.LeaseToken
		} else {
			claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "e4-plan-store"})
			if err != nil || claim.Run == nil || claim.Run.ID != id {
				t.Fatalf("claim the run that %s: %+v, %v", run.name, claim, err)
			}
			lease = claim.Run.LeaseToken
		}
		seedExec(t, w.db, "save what the run read", `insert into going_run_steps (run_id, step, kind, body, note)
			values ($1::uuid, 1, 'model', jsonb_build_object('made_from', jsonb_build_object('project', jsonb_build_array($2::text))), 'Read')`, id, run.readFrom)
		w.tell(t, path, calledFrame(t, "Read "+run.named), replyFrame(t, "The ferry work waits for "+run.named+"."))
		if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: lease, State: agentwire.StateFailed, Reason: agentwire.CodeCallFailed}); err != nil {
			t.Fatalf("end the run that %s: %v", run.name, err)
		}
		seedExec(t, w.db, "let the stored reason name the issue", `update going_runs set stop_reason = $2 where id = $1::uuid`, id, reason)
		seedExec(t, w.db, "let the stored end event name the issue",
			`update going_run_events set data = jsonb_set(data, '{reason}', to_jsonb($2::text)) where run_id = $1::uuid and name = 'end'`, id, reason)
		paths[run.name] = path
	}
	check := func(reader string, handler http.Handler, token string, sees bool) {
		t.Helper()
		for name, path := range paths {
			var res *httptest.ResponseRecorder
			if token == "" {
				res = dispatchRequest(t, handler, http.MethodGet, path, nil, "")
			} else {
				res = agentRequest(t, handler, http.MethodGet, path, nil, token)
			}
			requireCommandStatus(t, "read the run", res, http.StatusOK)
			run, told := decodeBody[goingRunWithPlan](t, res), replayEvents(t, handler, path, token, "")
			named := nowhere
			if name == "names a hidden issue" {
				named = private
			}
			reply := "The ferry work waits for " + named + "."
			events := []string{"call Read " + named, "reply " + reply}
			if !sees && name == "was made from a hidden project" {
				reply, events = goingWordsHidden, []string{"replace true", "reply " + goingWordsHidden}
			}
			events = append(events, "end failed")
			if sees {
				events[len(events)-1] += " " + reason
			}
			if run.Reply != reply || (run.StopReason != nil) != sees {
				t.Errorf("%s reads the run that %s as %s, want the reply %q and the reason told: %t", reader, name, res.Body, reply, sees)
			}
			if got := plainEvents(t, told); !slices.Equal(got, events) {
				t.Errorf("%s replays the run that %s as\n%q\nwant\n%q", reader, name, got, events)
			}
		}
	}
	check("control: alice", w.alice, "", true)
	check("a token for "+commandWitnessProject+" alone", w.handler, token, false)
	w.leaveVault(t, private)
	check("alice, who lost VAULT,", w.alice, "", false)
}

func plainEvents(t *testing.T, told []string) []string {
	t.Helper()
	plain := make([]string, len(told))
	for at, event := range told {
		name, data, _ := strings.Cut(event, " ")
		var held struct {
			Label, Text, State, Reason string
			Blocks                     bool
		}
		if err := json.Unmarshal([]byte(data), &held); err != nil {
			t.Fatalf("read the event %q: %v", event, err)
		}
		words := held.Label + held.Text + held.State
		if held.Blocks {
			words += "true"
		}
		plain[at] = strings.TrimSpace(name + " " + words + " " + held.Reason)
	}
	return plain
}

func TestTheReadOfARunHoldsItsAnswerAndTheQuestionAfterIt(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks", "op:status", "key:FERRY-1", "key:FERRY-999"},
		picks: map[string]string{"status:FERRY-1": "done"}}, "", agentWrites(&recordedWriter{answer: "The winter timetable waits for the harbour."}))
	run := startBarRun(t, w.bob, goingRunInput{Words: "why is FERRY-1 still open, and close FERRY-999", Line: "do"})
	if ends := barRunEnds(t, w.bob, run); ends != "done" {
		t.Fatalf("the run ends %q, want done", ends)
	}
	reply := barRunReply(t, w.bob, run)
	answer, question, both := strings.Cut(reply, "\n\nI cannot find FERRY-999.")
	if !both || !strings.Contains(answer, "The winter timetable waits for the harbour.") || strings.TrimSpace(question) != "Which issue do you mean?" {
		t.Errorf("the read of the run holds the reply %q, want its answer and then its question", reply)
	}
}
