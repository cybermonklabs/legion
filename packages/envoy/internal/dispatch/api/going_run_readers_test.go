package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startRunFromPrivateSource(t *testing.T, rig *privateProjectRig, words string) sourceRun {
	t.Helper()
	runner := newSourceRunner(t, rig)
	issue := rig.issue(t, privateTestProject, "The launch", nil)
	comment := createThreadComment(t, rig.handler, issue, map[string]any{"body": "The launch comment."}, "alice").ID
	run := runner.start(t)
	if err := run.reply(t, words+" It is described [right here](dispatch://"+issue+"/comment/"+comment+")."); err != nil {
		t.Fatal(err)
	}
	if got := run.copied(t); !slices.Equal(got, []string{privateTestProject}) {
		t.Fatalf("the run names the projects %v, want the source's", got)
	}
	return run
}

func changeReaderOfSource(t *testing.T, rig *privateProjectRig, what string,
	change func(context.Context, pgx.Tx, *privateProjectRig, model.Actor) error) {
	t.Helper()
	accessWrite(t, rig.database, what, func(tx pgx.Tx) error {
		return change(t.Context(), tx, rig, model.BrowserActor(brokerTestPerson))
	})
}

func grantSourceToBob(ctx context.Context, tx pgx.Tx, rig *privateProjectRig, by model.Actor) error {
	_, _, err := access.AddPrincipal(ctx, tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, "bob", by)
	return err
}

// TestARunIsMissingForATokenHeldToOtherProjects: the person who asked owns the run, and one of their tokens does not reach
// the project of a source. It reads neither the run nor its frames, from the start or after a frame. The control is a token
// of the same person that is held to no project.
func TestARunIsMissingForATokenHeldToOtherProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const words = "The launch moved to May."
	run := startRunFromPrivateSource(t, rig, words)
	run.end(t)
	rig.makePrivate(t)
	changeReaderOfSource(t, rig, "give bob the source's project", grantSourceToBob)

	mint := func(name string, projects ...string) string {
		t.Helper()
		body := map[string]any{"name": name, "scopes": []string{model.ScopePerson}}
		if len(projects) != 0 {
			body["projects"] = projects
		}
		minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", body, "bob")
		requireTaken(t, "mint "+name, minted, http.StatusCreated)
		return decodeBody[agentTokenResponse](t, minted).Token
	}
	whole, narrow := mint("a token of every project"), mint("a token of another project", brokerTestProject)
	get := func(token, id, path, after string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, commandBarRuns+"/"+id+path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		if after != "" {
			request.Header.Set("Last-Event-ID", after)
		}
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	for _, read := range []struct{ what, path, after, shows string }{
		{"the run", "", "", run.id},
		{"its frames", "/events", "", words},
		{"its frames after the first", "/events", "1", "event: end"},
	} {
		if reached := get(whole, run.id, read.path, read.after); reached.Code != http.StatusOK || !strings.Contains(reached.Body.String(), read.shows) {
			t.Errorf("control: %s for the token of every project = %d %s, want %q in it", read.what, reached.Code, reached.Body, read.shows)
		}
		hidden, missing := get(narrow, run.id, read.path, read.after), get(narrow, missingResult, read.path, read.after)
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s for the token of another project = %d %s, and a missing run = %d %s", read.what, hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
	}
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
		{"the reader's grant is taken back", func(t *testing.T, rig *privateProjectRig) {
			rig.makePrivate(t)
			changeReaderOfSource(t, rig, "give bob the source's project", grantSourceToBob)
		}, func(t *testing.T, rig *privateProjectRig) {
			changeReaderOfSource(t, rig, "take the source's project from bob", func(ctx context.Context, tx pgx.Tx, rig *privateProjectRig, by model.Actor) error {
				_, _, err := access.RemovePrincipal(ctx, tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, "bob", by)
				return err
			})
		}},
	} {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{})
			const opening, late = "The launch moved to May.", "The launch is cancelled."
			run := startRunFromPrivateSource(t, rig, opening)
			loss.before(t, rig)

			sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 16)}
			reading, cancel := context.WithCancel(t.Context())
			request := withPerson(httptest.NewRequestWithContext(reading, http.MethodGet, commandBarRuns+"/"+run.id+"/events", nil), "bob")
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				rig.handler.ServeHTTP(sink, request)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the stream to end", finished)
			})
			testwait.Until(t, "the stream's opening frame", func() (string, bool) {
				body := sink.text()
				return body, strings.Contains(body, opening)
			})

			loss.lose(t, rig)
			data, err := json.Marshal(map[string]string{"text": late})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := goingrun.Append(store.WithSystemWork(t.Context()), rig.database.Pool, run.id, run.token, []goingrun.Frame{{Name: goingReplyFrame, Data: data}}); err != nil {
				t.Fatal(err)
			}
			rig.served.goingRunEvents.Notify(run.id)
			ended := testwait.Until(t, "the stream to end or to show the late frame", func() (bool, bool) {
				select {
				case <-finished:
					return true, true
				default:
					return false, strings.Contains(sink.text(), late)
				}
			})
			if body := sink.text(); !ended || strings.Contains(body, late) {
				t.Errorf("the open stream ended %t and holds %s, want its end without the late frame", ended, body)
			}
			again := rig.serve(withPerson(brokerRequest(t, http.MethodGet, commandBarRuns+"/"+run.id+"/events", nil, "", ""), "bob"))
			requireTaken(t, "open the stream again", again, http.StatusNotFound)
		})
	}
}
