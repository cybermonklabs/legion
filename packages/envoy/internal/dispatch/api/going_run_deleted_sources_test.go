package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w claimedQuestion) finishes(t *testing.T, reply string) {
	t.Helper()
	if err := w.Show(t.Context(), question.FrameReply, map[string]string{"text": reply}); err != nil {
		t.Fatal(err)
	}
	if _, refusal := w.a.end(t.Context(), agentwire.EndRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, State: agentwire.StateDone}); refusal != nil {
		t.Fatal(refusal)
	}
}

func (w claimedQuestion) reads(t *testing.T, path, held string) {
	t.Helper()
	read, err := w.Get(t.Context(), "Read "+path, path)
	if err != nil || read.Status != http.StatusOK || !strings.Contains(string(read.Body), held) {
		t.Fatalf("read %s: status %d (%v), want %q in %s", path, read.Status, err, held, read.Body)
	}
}

func TestAPostReadBeforeItsDeletionStaysASourceThoughTheHistoryTellsOfTheDeletion(t *testing.T) {
	t.Parallel()
	for _, post := range []struct{ kind, list string }{{"comments", "/comments"}, {"messages", "/messages"}} {
		for _, first := range []string{post.list, "/events"} {
			t.Run(post.kind+" read from "+first, func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
				written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+post.kind, map[string]any{"body": "The harbour code is " + harbourCode + "."}, "")
				requireCommandStatus(t, "write the post", written, http.StatusCreated)
				id := decodeBody[struct{ ID string }](t, written).ID

				run := w.claimed(t, w.bob, "what is the harbour code")
				run.reads(t, "/api/v2/issues/"+issue+first, harbourCode)
				requireCommandStatus(t, "delete the post", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/"+post.kind+"/"+id, nil, ""), http.StatusOK)
				run.reads(t, "/api/v2/issues/"+issue+"/events", ".deleted")
				run.finishes(t, "The harbour code is "+harbourCode+".")

				if reply := barRunReply(t, w.bob, run.run.ID); strings.Contains(reply, harbourCode) {
					t.Errorf("the answer made from a post that is deleted reads %q", reply)
				}
				c := w.converse(t, w.bob)
				c.last = run.run.ID
				if input := c.file(t, "file an issue for that in "+commandWitnessProject); strings.Contains(input, harbourCode) {
					t.Error("the words of a deleted post reach the writer of a later change")
				}
			})
		}
	}
}

func TestAPostDeletedBeforeTheQuestionWithholdsNoAnswer(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	for _, kind := range []string{"comments", "messages"} {
		written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/"+kind, map[string]any{"body": "The harbour code is " + harbourCode + "."}, "")
		requireCommandStatus(t, "write the post", written, http.StatusCreated)
		id := decodeBody[struct{ ID string }](t, written).ID
		requireCommandStatus(t, "delete the post", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/"+kind+"/"+id, nil, ""), http.StatusOK)
	}
	run := w.claimed(t, w.bob, "what happened on "+issue)
	run.reads(t, "/api/v2/issues/"+issue+"/comments", "deleted_at")
	run.reads(t, "/api/v2/issues/"+issue+"/messages", "deleted_at")
	run.reads(t, "/api/v2/issues/"+issue+"/events?limit=2", ".created")
	run.reads(t, "/api/v2/issues/"+issue+"/events", "message.deleted")
	run.finishes(t, "Two posts were deleted.")
	if reply := barRunReply(t, w.bob, run.run.ID); reply != "Two posts were deleted." {
		t.Errorf("an answer that read no word of the deleted posts reads %q", reply)
	}
}

func TestAnAnswerMadeFromTheListOfPeopleIsWithheldFromARestrictedMember(t *testing.T) {
	t.Parallel()
	const carol = "carol@d.example"
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	createTestIssue(t, w.alice, "VAULT", "Vault work")
	seedMember(t, w.db, w.server.deps, carol, "restricted", "VAULT")
	run := w.claimed(t, w.bob, "what is Carol's e-mail address")
	run.reads(t, "/api/v1/people", carol)
	run.finishes(t, "It is "+carol+".")
	if reply := barRunReply(t, w.bob, run.run.ID); !strings.Contains(reply, carol) {
		t.Fatalf("a member who may read the list of people is answered %q", reply)
	}
	seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", commandWitnessProject)
	requireCommandStatus(t, "the list of people as a restricted member", dispatchRequest(t, w.bob, http.MethodGet, "/api/v1/people", nil, ""), http.StatusForbidden)
	if reply := barRunReply(t, w.bob, run.run.ID); strings.Contains(reply, carol) {
		t.Errorf("a restricted member, who may not read the list of people, is answered %q", reply)
	}
}

func (w commandWitness) duringEachReadOf(path string, then func()) {
	reads := w.server.agentReads
	w.server.agentReads = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		reads.ServeHTTP(out, r)
		if r.URL.Path == path {
			then()
		}
	})
}

func TestAnAnswerMadeFromAListOpenToFullMembersIsWithheldFromARestrictedOne(t *testing.T) {
	t.Parallel()
	for path, reply := range map[string]string{
		"/api/v2/projects?limit=200": "The vault is called Harbour code " + harbourCode + ".",
		"/api/v2/priorities":         "VAULT has 1 issue under no priority.",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			createTestIssue(t, w.alice, "VAULT", "Vault work")
			seedExec(t, w.db, "name the vault", `update projects set name = $1 where key = 'VAULT'`, "Harbour code "+harbourCode)
			seedExec(t, w.db, "work in both projects", `update issues set status = 'in_progress'`)
			w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			run := w.claimed(t, w.bob, "what does the vault hold")
			run.reads(t, path, "VAULT")
			run.finishes(t, reply)
			if got := barRunReply(t, w.bob, run.run.ID); got != reply {
				t.Fatalf("a full member, whom %s answers, reads %q", path, got)
			}
			seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", commandWitnessProject)
			requireCommandStatus(t, "the list as a restricted member", dispatchRequest(t, w.bob, http.MethodGet, path, nil, ""), http.StatusForbidden)
			if got, said := barRunReply(t, w.bob, run.run.ID), barRunSays(t, w.bob, run.run.ID); got != goingWordsHidden || strings.Contains(said, reply) {
				t.Errorf("a restricted member, whom %s refuses, reads %q and the events:\n%s", path, got, said)
			}
		})
	}
}

func TestWhatAPersonLosesDuringAReadStaysASourceOfIt(t *testing.T) {
	t.Parallel()
	const carol = "carol@d.example"
	for _, tc := range []struct {
		name, path, held string
		lose             func(*testing.T, commandWitness)
	}{
		{"the list of people, as its reader is restricted", "/api/v1/people", carol, func(t *testing.T, w commandWitness) {
			seedMember(t, w.db, w.server.deps, commandWitnessBob, "restricted", commandWitnessProject)
		}},
		{"a count of every project's issues, as one turns private", "/api/v2/issues?limit=1&offset=2", `"total":2`, func(t *testing.T, w commandWitness) {
			w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, "VAULT", "Vault work")
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			seedMember(t, w.db, w.server.deps, carol, "restricted", "VAULT")
			run := w.claimed(t, w.bob, "what is there")
			path, _, _ := strings.Cut(tc.path, "?")
			w.duringEachReadOf(path, func() { tc.lose(t, w) })
			run.reads(t, tc.path, tc.held)
			run.finishes(t, "It holds "+tc.held+".")
			if reply := barRunReply(t, w.bob, run.run.ID); reply != goingWordsHidden {
				t.Errorf("an answer from what bob lost while it was read is shown to him: %q", reply)
			}
		})
	}
}

type streamingWriter struct{ recordedWriter }

func (w *streamingWriter) Run(context.Context, going.Request, func(going.Event) error) error {
	return nil
}

func (w *streamingWriter) Prose(ctx context.Context, system, input string, _ func(string) error) (string, int, error) {
	return w.Write(ctx, system, input)
}

func TestAnAnswerThatNamesAProjectOfTheListIsWithheldOnceItsReaderLosesTheProject(t *testing.T) {
	t.Parallel()
	writesOfTheVault := func(t *testing.T, run claimedQuestion) error {
		_, err := run.Write(t.Context(), "rules", "Dispatch found no issue\nVAULT holds none.", nil)
		return err
	}
	for name, tc := range map[string]struct {
		before  func(*testing.T, claimedQuestion) error
		reply   string
		streams bool
		kept    bool
	}{
		"by its key":  {reply: "It holds VAULT."},
		"by its name": {reply: "One is called Harbour code " + harbourCode + "."},
		"in the title of a table": {reply: "There are none.", before: func(t *testing.T, run claimedQuestion) error {
			return run.Show(t.Context(), question.FrameBlock, going.BlockData{Kind: "table", Title: "Issues in VAULT"})
		}},
		"in what the writer was given":            {reply: "It has no issues.", before: writesOfTheVault},
		"in what a writer that streams was given": {reply: "It has no issues.", before: writesOfTheVault, streams: true},
		"not at all":                      {reply: "Only " + commandWitnessProject + " moves goods.", kept: true},
		"only as a part of a longer word": {reply: "The thief vaulted the gate.", kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			createTestIssue(t, w.alice, "VAULT", "Vault work")
			seedExec(t, w.db, "name the vault", `update projects set name = $1 where key = 'VAULT'`, "Harbour code "+harbourCode)
			w.server.deps.ChangeWriter = &recordedWriter{answer: tc.reply}
			if tc.streams {
				w.server.deps.Answerer = &streamingWriter{recordedWriter{answer: tc.reply}}
			}
			run := w.claimed(t, w.bob, "what does the vault hold")
			run.reads(t, "/api/v2/projects?limit=200", "VAULT")
			if tc.before != nil {
				if err := tc.before(t, run); err != nil {
					t.Fatal(err)
				}
			}
			run.finishes(t, tc.reply)
			if reply := barRunReply(t, w.bob, run.run.ID); reply != tc.reply {
				t.Fatalf("while bob sees VAULT he reads %q", reply)
			}
			w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			want := goingWordsHidden
			if tc.kept {
				want = tc.reply
			}
			if reply := barRunReply(t, w.bob, run.run.ID); reply != want {
				t.Errorf("after bob lost VAULT he reads %q, want %q", reply, want)
			}
		})
	}
}

func TestAShownTableNamedAfterAListedProjectIsWithheldThoughNoReplyFollows(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	createTestIssue(t, w.alice, "VAULT", "Vault work")
	run := w.claimed(t, w.bob, "what does the vault hold")
	run.reads(t, "/api/v2/projects?limit=200", "VAULT")
	if err := run.Show(t.Context(), question.FrameBlock, going.BlockData{Kind: "table", Title: "Issues in VAULT"}); err != nil {
		t.Fatal(err)
	}
	if _, refusal := run.a.end(t.Context(), agentwire.EndRequest{Run: run.run.ID, LeaseToken: run.run.LeaseToken, State: agentwire.StateFailed}); refusal != nil {
		t.Fatal(refusal)
	}
	if says := barRunSays(t, w.bob, run.run.ID); !strings.Contains(says, "Issues in VAULT") {
		t.Fatalf("while bob sees VAULT the run's events do not show its table:\n%s", says)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	if says := barRunSays(t, w.bob, run.run.ID); strings.Contains(says, "Issues in VAULT") || !strings.Contains(says, goingWordsHidden) {
		t.Errorf("after bob lost VAULT the events of a run that showed a table named after it and ended with no reply are:\n%s", says)
	}
}

func TestAListedProjectThatItsReaderNeverSawStopsNoRunOfTheirs(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	createTestIssue(t, w.alice, "VAULT", "Vault work")
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	const reply = "Dispatch holds nothing of VAULT that you can see."
	w.server.deps.ChangeWriter = &recordedWriter{answer: reply}
	run := w.claimed(t, w.bob, "what does VAULT hold")
	run.reads(t, "/api/v2/projects?limit=200", "VAULT")
	if _, err := run.Write(t.Context(), "rules", "The question: what does VAULT hold", nil); err != nil {
		t.Fatalf("the writer of bob's answer is refused: %v", err)
	}
	run.finishes(t, reply)
	if got := barRunReply(t, w.bob, run.run.ID); got != reply {
		t.Errorf("bob reads %q", got)
	}
}

func TestAReaderWhomNoListOfProjectsNamesLosesWhatTheyReadOfEach(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v2/projects", "/api/v2/priorities"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			w := newCookieCommandWitness(t, db, false, func(options *testServerOptions) {
				options.identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(db.Pool)}
			})
			createTestIssue(t, w.alice, "VAULT", "Vault work")
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			seedExec(t, w.db, "work in both projects", `update issues set status = 'in_progress'`)
			seedExec(t, w.db, "forget bob", `delete from people where email = $1`, commandWitnessBob)
			run := w.claimed(t, w.bob, "what is there")
			run.reads(t, path, "VAULT")
			run.finishes(t, "It holds VAULT.")
			if reply := barRunReply(t, w.bob, run.run.ID); reply != "It holds VAULT." {
				t.Fatalf("while every project is open bob reads %q", reply)
			}
			w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
			requireCommandStatus(t, "an issue of the project that bob lost", dispatchRequest(t, w.bob, http.MethodGet, "/api/v2/issues/VAULT-1", nil, ""), http.StatusNotFound)
			if reply := barRunReply(t, w.bob, run.run.ID); reply != goingWordsHidden {
				t.Errorf("an answer from what bob lost is shown to him: %q", reply)
			}
		})
	}
}

func TestNoModelIsGivenWordsWhoseSourceTheirPersonLost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, held, given string }{
		{"/api/v2/issues/VAULT-1", harbourCode, harbourCode},
		{"/api/v2/projects?limit=200", "VAULT", "It names no project."},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			requireNoModelIsGivenWhatIsLost(t, tc.path, tc.held, tc.given)
		})
	}
}

func requireNoModelIsGivenWhatIsLost(t *testing.T, path, held, given string) {
	t.Helper()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode)
	run, decided, writer := w.claimed(t, w.bob, "what is the harbour code"), 0, &recordedWriter{answer: harbourAnswer}
	provider := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		decided++
		_, _ = out.Write([]byte(`{"model":"jev-test","answers":{"asks":{"type":"noul","noul":1}},"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	testcleanup.Add(t, provider.Close)
	run.agent.Writer, run.agent.Proser = writer, nil
	w.server.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	run.reads(t, path, held)
	calls := map[string]func() error{
		"the writer of a change":  func() error { _, err := run.work.Write(t.Context(), "rules", given); return err },
		"the writer of an answer": func() error { _, err := run.Write(t.Context(), "rules", given, nil); return err },
		"the decision model": func() error {
			_, err := run.Decide(t.Context(), json.RawMessage(`{"request":"`+given+`"}`), question.AsksQuestions())
			return err
		},
	}
	for name, call := range calls {
		if err := call(); err != nil {
			t.Fatalf("while bob sees VAULT %s is refused: %v", name, err)
		}
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	written, judged := writer.count(), decided
	for name, call := range calls {
		var refusal *agentwire.Error
		if err := call(); !errors.As(err, &refusal) || refusal.Reason != goingGrantSourceLost {
			t.Errorf("after bob lost VAULT %s answers %v, want %s", name, err, goingGrantSourceLost)
		}
	}
	if written != 2 || judged != 1 || writer.count() != written || decided != judged {
		t.Errorf("the writers were asked %d times and then %d, the decision model %d and then %d", written, writer.count(), judged, decided)
	}
}

func TestAModelIsTriedAgainOnlyWhileThePersonSeesTheSources(t *testing.T) {
	t.Parallel()
	for sender, send := range map[string]func(context.Context, claimedQuestion) error{
		"a decision": func(ctx context.Context, run claimedQuestion) error {
			_, err := run.Decide(ctx, json.RawMessage(`{"request":"`+harbourCode+`"}`), question.AsksQuestions())
			return err
		},
		"the words of a change": func(ctx context.Context, run claimedQuestion) error {
			_, err := run.work.Write(ctx, "Write a title.", harbourCode)
			return err
		},
		"the words of an answer": func(ctx context.Context, run claimedQuestion) error {
			_, err := run.Write(ctx, "Answer the question.", harbourCode, func(string) error { return nil })
			return err
		},
	} {
		for _, lost := range []bool{false, true} {
			t.Run(sender+map[bool]string{true: " after a source is lost", false: " while the sources are seen"}[lost], func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
				createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode)
				run := w.claimed(t, w.bob, "what is the harbour code")
				run.reads(t, "/api/v2/issues/VAULT-1", harbourCode)
				var asked atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
					if asked.Add(1) == 1 && lost {
						w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
					}
					out.Header().Set("Retry-After", "0")
					out.WriteHeader(http.StatusTooManyRequests)
				}))
				testcleanup.Add(t, provider.Close)
				served := func(kind agentloop.Kind) agentloop.Model {
					return agentloop.Model{ID: "going-test-deployment", Endpoint: agentloop.Endpoint{
						Kind: kind, BaseURL: provider.URL, Token: func(context.Context) (string, error) { return goingModelBearer, nil },
					}}
				}
				answerer, err := going.NewAnswerer(going.AnswererConfig{Model: goingagent.CheckedModel(served(agentloop.OpenAIChat))})
				if err != nil {
					t.Fatal(err)
				}
				w.server.deps.Decider = &Decider{timeout: 5 * time.Second, model: served(agentloop.SystemOne)}
				run.agent.Writer = &changeplan.Writer{Model: goingagent.CheckedModel(served(agentloop.OpenAIChat))}
				run.agent.Proser = answerer
				ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
				defer stop()
				err = send(ctx, run)
				var refusal *agentwire.Error
				gone := errors.As(err, &refusal) && refusal.Reason == goingGrantSourceLost
				if got := asked.Load(); gone != lost || (lost && got != 1) || (!lost && got < 2) {
					t.Errorf("the model is asked %d times and the run is told %v", got, err)
				}
			})
		}
	}
}

func TestAnEarlierAnswerLostDuringARunReachesNoWriter(t *testing.T) {
	t.Parallel()
	for line, words := range map[string]string{"do": "file an issue for that in " + commandWitnessProject, "ask": "and who wrote it"} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode)
			first := w.claimed(t, w.bob, "what is the harbour code")
			first.reads(t, "/api/v2/issues/VAULT-1", harbourCode)
			first.finishes(t, harbourAnswer)
			w.duringEachReadOf("/api/v2/projects", func() { w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice) })
			c := w.converse(t, w.bob)
			c.script.Store(&scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
			c.writer.say(`{"issues":[{"title":"Change the lock of the gate"}]}`)
			run := startBarRun(t, w.bob, goingRunInput{Words: words, Line: line, Continues: first.run.ID})
			ended := testwait.Until(t, "the run to stop or to make something", func() (string, bool) {
				read := dispatchRequest(t, w.bob, http.MethodGet, commandBarRuns+"/"+run, nil, "")
				requireCommandStatus(t, "read the run", read, http.StatusOK)
				got := decodeBody[struct {
					State  string `json:"state"`
					Reason string `json:"stop_reason"`
				}](t, read)
				return got.State + " " + got.Reason, slices.Contains([]string{"waiting", "done", "failed", "stopped"}, got.State)
			})
			if given := c.writer.since(0); strings.Contains(given, harbourCode) || ended != "stopped "+(goingGrantEnded{Reason: goingGrantSourceLost}).Error() {
				t.Errorf("the run is %q, and its writer was given:\n%s", ended, given)
			}
		})
	}
}

func (w commandWitness) planFromTheVault(t *testing.T, summary, title string) string {
	t.Helper()
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode)
	run := w.claimed(t, w.bob, "change the ferry title from the vault")
	run.reads(t, "/api/v2/issues/VAULT-1", harbourCode)
	var step int
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(max(step), 0) + 1 from going_run_steps where run_id = $1::uuid`, run.run.ID).Scan(&step); err != nil {
		t.Fatal(err)
	}
	request := agentwire.CallRequest{Run: run.run.ID, LeaseToken: run.run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindPlan,
		Proposal: &agentwire.PlanProposal{Summary: summary, Changes: []agentwire.PlanChange{e4Rename(t, "FERRY-1", title)}}}
	if _, refusal := run.a.call(t.Context(), request); refusal != nil {
		t.Fatal(refusal)
	}
	if _, refusal := run.a.end(t.Context(), agentwire.EndRequest{Run: run.run.ID, LeaseToken: run.run.LeaseToken, State: agentwire.StateWaiting}); refusal != nil {
		t.Fatal(refusal)
	}
	return commandBarRuns + "/" + run.run.ID
}

func TestAPlansSummaryIsWithheldWithTheWordsItWasMadeFrom(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	path := w.planFromTheVault(t, "Harbour code "+harbourCode, "Ferry work rewritten")
	if before := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, ""); !strings.Contains(before.Body.String(), harbourCode) {
		t.Fatalf("the plan does not show its summary: %s", before.Body)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	after := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, "")
	requireCommandStatus(t, "read the plan", after, http.StatusOK)
	if strings.Contains(after.Body.String(), harbourCode) || !strings.Contains(after.Body.String(), goingPlanSummaryWords) {
		t.Errorf("a plan made from an issue its person no longer sees reads %s", after.Body)
	}
}

func TestAChangeIsNotWrittenWhenItsWordsAreLostBetweenItsCheckAndItsWrite(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]bool{"kept": false, "lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			path := w.planFromTheVault(t, "Changes 1 issue", "Harbour code "+harbourCode)
			w.server.agentSockets.Add(1)
			read := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, "")
			requireCommandStatus(t, "read the plan", read, http.StatusOK)
			requireCommandStatus(t, "approve the plan", w.approveEveryRow(t, w.bob, path, decodeBody[goingplan.Plan](t, read)), http.StatusOK)
			writes, called := w.server.goingWrites, false
			between := http.NewServeMux()
			between.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				called = true
				if lost {
					w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
				}
				writes.ServeHTTP(out, r)
			})
			w.server.goingWrites = between
			w.plannerCarriesOut(t, 0)
			var title string
			if err := w.db.Pool.QueryRow(t.Context(), `select title from issues where key = 'FERRY-1'`).Scan(&title); err != nil {
				t.Fatal(err)
			}
			if !called || strings.Contains(title, harbourCode) == lost {
				t.Fatalf("the write was reached: %v, and the title is %q", called, title)
			}
			done := dispatchRequest(t, w.bob, http.MethodGet, path+"/plan", nil, "")
			requireCommandStatus(t, "read the plan again", done, http.StatusOK)
			if state, want := decodeBody[goingplan.Plan](t, done).Rows[0].State, map[bool]string{false: "done", true: "skipped"}[lost]; state != want {
				t.Errorf("the change is %s, want %s", state, want)
			}
		})
	}
}
