package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type runReader func(*http.Request) *http.Request

func bobAtABrowser(request *http.Request) *http.Request { return withPerson(request, "bob") }

func bobWithAToken(t *testing.T, rig *privateProjectRig, projects ...string) runReader {
	t.Helper()
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "lists " + strings.Join(projects, " and "), "scopes": []string{model.ScopePerson}, "projects": projects}, "bob")
	requireTaken(t, "mint bob's token", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted).Token
	return func(request *http.Request) *http.Request {
		request.Header.Set("Authorization", "Bearer "+token)
		return request
	}
}

type runAnswer struct {
	*goingStreamSink
	status   atomic.Int64
	cancel   context.CancelFunc
	finished chan struct{}
}

func (a *runAnswer) WriteHeader(status int) { a.status.Store(int64(status)) }

func openRun(t *testing.T, rig *privateProjectRig, reader runReader, id, path, after string) *runAnswer {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	answer := &runAnswer{goingStreamSink: &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 16)}, cancel: cancel, finished: make(chan struct{})}
	request := reader(httptest.NewRequestWithContext(ctx, http.MethodGet, commandBarRuns+"/"+id+path, nil))
	if after != "" {
		request.Header.Set("Last-Event-ID", after)
	}
	go func() {
		defer close(answer.finished)
		rig.handler.ServeHTTP(answer, request)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the answer to end", answer.finished)
	})
	return answer
}

func readRun(t *testing.T, rig *privateProjectRig, reader runReader, id, path, after, shows string) (status int64, body string) {
	t.Helper()
	answer := openRun(t, rig, reader, id, path, after)
	answer.endsOrShows(t, shows)
	answer.cancel()
	testwait.Receive(t, "the answer to end", answer.finished)
	return answer.status.Load(), answer.text()
}

func (a *runAnswer) endsOrShows(t *testing.T, words string) (ended bool) {
	t.Helper()
	return testwait.Until(t, "the answer to end or to show "+words, func() (bool, bool) {
		select {
		case <-a.finished:
			return true, true
		default:
			return false, strings.Contains(a.text(), words)
		}
	})
}

func startRunFromProjects(t *testing.T, rig *privateProjectRig, words string, projects ...string) sourceRun {
	t.Helper()
	runner := newSourceRunner(t, rig)
	links := make([]string, len(projects))
	for index, project := range projects {
		issue := rig.issue(t, project, "The launch of "+project, nil)
		comment := createThreadComment(t, rig.handler, issue, map[string]any{"body": "The launch comment."}, "alice").ID
		links[index] = "[right here](dispatch://" + issue + "/comment/" + comment + ")"
	}
	run := runner.start(t)
	if err := run.reply(t, words+" It is described "+strings.Join(links, " and ")+"."); err != nil {
		t.Fatal(err)
	}
	if got := run.copied(t); !slices.Equal(got, projects) {
		t.Fatalf("the run names the projects %v, want those of its sources, %v", got, projects)
	}
	return run
}

// TestATokenOpensARunOnlyWhereItsListCoversEveryProjectOfTheRun: a person started the run at a browser, and it has read
// everything that they see. Their tokens name the same login. One that lists a part of the run's projects, or none, gets the
// answer of a missing run, while the run waits and after it has ended.
func TestATokenOpensARunOnlyWhereItsListCoversEveryProjectOfTheRun(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	requireTaken(t, "create the second project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": secondPrivateProject, "name": secondPrivateProject}), http.StatusCreated)
	rig.alsoPrivate = append(rig.alsoPrivate, secondPrivateProject)
	const words, proposed = "The launch moved to May.", "The launch in May"
	run := startRunFromProjects(t, rig, words, privateTestProject, secondPrivateProject)
	plan, err := run.client.Call(t.Context(), agentwire.CallRequest{Run: run.id, LeaseToken: run.token, Step: 2, Call: 1, Kind: agentwire.KindPlan,
		Proposal: &agentwire.PlanProposal{Summary: "Rename the launch", Changes: []agentwire.PlanChange{e4Rename(t, rig.issue(t, brokerTestProject, "The launch", nil), proposed)}}})
	if err != nil || plan.Status != http.StatusOK {
		t.Fatalf("propose the plan = %d %s, %v", plan.Status, plan.Body, err)
	}
	reads := []struct{ what, path, after, shows string }{
		{"the run", "", "", run.id},
		{"its plan", "/plan", "", proposed},
		{"its frames", "/events", "", words},
		{"its frames after the first", "/events", "1", "\nevent: "},
	}
	requireOpened := func(when string, reader runReader) {
		t.Helper()
		for _, read := range reads {
			if status, body := readRun(t, rig, reader, run.id, read.path, read.after, read.shows); !strings.Contains(body, read.shows) {
				t.Errorf("%s: %s = %d %s, want %q in it", when, read.what, status, body, read.shows)
			}
		}
	}
	unlisted := bobWithAToken(t, rig)
	requireOpened("control: a token without a list while every project is public", unlisted)

	rig.makePrivate(t)
	for _, project := range []string{privateTestProject, secondPrivateProject} {
		seedMember(t, rig.database, rig.deps, "bob", "full", project)
	}
	covering := bobWithAToken(t, rig, privateTestProject, secondPrivateProject)
	narrow := map[string]runReader{
		"a token without a list":                    unlisted,
		"a token that lists the first project":      bobWithAToken(t, rig, privateTestProject),
		"a token that lists the second project":     bobWithAToken(t, rig, secondPrivateProject),
		"a token that lists only another's project": bobWithAToken(t, rig, brokerTestProject),
	}
	require := func(when string) {
		t.Helper()
		requireOpened("the person at a browser "+when, bobAtABrowser)
		requireOpened("a token that lists both projects "+when, covering)
		for name, reader := range narrow {
			for _, read := range reads {
				status, body := readRun(t, rig, reader, run.id, read.path, read.after, read.shows)
				missing, want := readRun(t, rig, reader, missingResult, read.path, read.after, read.shows)
				if status != http.StatusNotFound || missing != http.StatusNotFound || body != want {
					t.Errorf("%s gets %s %s: %d %s; a missing run answers %d %s", name, read.what, when, status, body, missing, want)
				}
			}
		}
	}
	require("while the run waits")
	requireTaken(t, "stop the run", rig.serve(withPerson(brokerRequest(t, http.MethodPut, commandBarRuns+"/"+run.id+"/state",
		map[string]string{"state": "stopped"}, "", ""), "bob")), http.StatusOK)
	require("after the run has ended")
}

// TestAnOpenStreamEndsOnceItsReaderLosesASource: a frame is stored after the reader has lost the project of a source. The
// stream that was open before ends without it, and a new one finds no run.
func TestAnOpenStreamEndsOnceItsReaderLosesASource(t *testing.T) {
	t.Parallel()
	for _, loss := range []struct {
		name         string
		before, lose func(*testing.T, *privateProjectRig)
	}{
		{"the project becomes private", func(*testing.T, *privateProjectRig) {}, func(t *testing.T, rig *privateProjectRig) { rig.makePrivate(t) }},
		{"the person's grant is taken back", func(t *testing.T, rig *privateProjectRig) {
			rig.makePrivate(t)
			seedMember(t, rig.database, rig.deps, "bob", "full", privateTestProject)
		}, func(t *testing.T, rig *privateProjectRig) {
			accessWrite(t, rig.database, "take the source's project from bob", func(tx pgx.Tx) error {
				taken, err := tx.Exec(t.Context(), `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = 'bob'`, privateTestProject)
				if err != nil {
					return err
				}
				if taken.RowsAffected() != 1 {
					t.Errorf("took %d grants from bob, want one", taken.RowsAffected())
				}
				return store.AnnounceAccessChange(t.Context(), tx)
			})
		}},
	} {
		for _, credential := range []struct {
			name string
			of   func(*testing.T, *privateProjectRig) runReader
		}{
			{"at a browser", func(*testing.T, *privateProjectRig) runReader { return bobAtABrowser }},
			{"with a token that lists the project", func(t *testing.T, rig *privateProjectRig) runReader { return bobWithAToken(t, rig, privateTestProject) }},
		} {
			t.Run(loss.name+" "+credential.name, func(t *testing.T) {
				t.Parallel()
				rig := newPrivateProjectRig(t, testServerOptions{})
				const opening, late = "The launch moved to May.", "The launch is cancelled."
				run := startRunFromProjects(t, rig, opening, privateTestProject)
				loss.before(t, rig)
				reader := credential.of(t, rig)
				stream := openRun(t, rig, reader, run.id, "/events", "")
				if stream.endsOrShows(t, opening) {
					t.Fatalf("the stream ended before the loss: %d %s", stream.status.Load(), stream.text())
				}

				loss.lose(t, rig)
				data, err := json.Marshal(map[string]string{"text": late})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := goingrun.Append(store.WithSystemWork(t.Context()), rig.database.Pool, run.id, run.token, []goingrun.Frame{{Name: goingReplyFrame, Data: data}}); err != nil {
					t.Fatal(err)
				}
				rig.served.goingRunEvents.Notify(run.id)
				if ended := stream.endsOrShows(t, late); !ended || strings.Contains(stream.text(), late) {
					t.Errorf("the open stream ended %t and holds %s, want its end without the late frame", ended, stream.text())
				}
				again := rig.serve(reader(httptest.NewRequest(http.MethodGet, commandBarRuns+"/"+run.id+"/events", nil)))
				requireTaken(t, "open the stream again", again, http.StatusNotFound)
			})
		}
	}
}
