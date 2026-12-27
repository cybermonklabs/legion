package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pausedAnswerer struct {
	Answerer
	found  chan []going.Hit
	resume chan struct{}
}

func (a *pausedAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	bodies := request.Bodies
	request.Bodies = func(ctx context.Context, hits []going.Hit) (map[string]going.Body, error) {
		a.found <- hits
		select {
		case <-a.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return bodies(ctx, hits)
	}
	return a.Answerer.Run(ctx, request, emit)
}

const landingDocument = "Pelican landing"

type removedSourceRig struct {
	*privateProjectRig
	routes   goingRoutesRig
	answerer *pausedAnswerer
	model    *goingtest.Model
}

func newRemovedSourceRig(t *testing.T) *removedSourceRig {
	t.Helper()
	reply := goingtest.Reply{Final: &goingtest.Final{
		Answer: "The pelicans land by the lake, and the document Dispatch holds says so: [" + landingDocument + "](1).",
	}}
	answerer, model := newGoingModelAnswerer(t, reply, reply)
	paused := &pausedAnswerer{Answerer: answerer, found: make(chan []going.Hit, 1), resume: make(chan struct{}, 1)}
	rig := newPrivateProjectRig(t, testServerOptions{answerer: paused})
	return &removedSourceRig{privateProjectRig: rig, answerer: paused, model: model,
		routes: goingRoutesRig{handler: rig.handler, server: directServer(rig.deps), database: rig.database}}
}

func (rig *removedSourceRig) landing(t *testing.T, project string) string {
	t.Helper()
	return emptyDocument(t, rig.handler, rig.issue(t, project, "A survey of birds", nil), landingDocument).ID
}

func (rig *removedSourceRig) askUntilFound(t *testing.T, login, project, document string) string {
	t.Helper()
	response := rig.routes.ask(t, login, map[string]any{"words": "Where is the pelican landing?", "project": project})
	requireTaken(t, "ask as "+login, response, http.StatusCreated)
	hits := testwait.Receive(t, "the search of the run", rig.answerer.found)
	if len(hits) != 1 || hits[0].Kind != "document" || hits[0].ID != document {
		t.Fatalf("the search finds %+v, want only the document %s", hits, document)
	}
	return decodeBody[askedRun](t, response).ID
}

func (rig *removedSourceRig) storedSources(t *testing.T, run string) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select kind || ' ' || item_id from going_request_sources where request_id = $1::uuid`, run)
	if err != nil {
		t.Fatal(err)
	}
	sources, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

const storedWithdrawal = `1 error {"code":"ANSWER_WITHDRAWN"}`

// TestARunIsWithdrawnOnceItsDocumentIsRemoved: whoever asked, the stream gives the withdrawal alone. A document that is
// gone before the run stores its sources ends the run there, with no source and before the model is called.
func TestARunIsWithdrawnOnceItsDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, login, kind, project string
		private                    bool
	}{
		{name: "every project is public", login: "bob@example.com", kind: "full"},
		{name: "another project is private", login: "bob@example.com", kind: "full", private: true},
		{name: "a limited member asks", login: "carol@example.com", kind: "restricted", project: brokerTestProject, private: true},
	} {
		prepare := func(t *testing.T) (*removedSourceRig, string, string) {
			t.Helper()
			rig := newRemovedSourceRig(t)
			seedMember(t, rig.database, rig.deps, test.login, test.kind, test.project)
			document := rig.landing(t, brokerTestProject)
			if test.private {
				rig.makePrivate(t)
			}
			return rig, rig.askUntilFound(t, test.login, brokerTestProject, document), document
		}
		requireWithdrawal := func(t *testing.T, rig *removedSourceRig, run string, sequence int) {
			t.Helper()
			if body, want := rig.routes.stream(t, run, test.login, "").Body.String(), withdrawnGoingStream(sequence); body != want {
				t.Errorf("the stream gives %q, want the withdrawal alone %q", body, want)
			}
		}
		t.Run(test.name+"/before the run stores its sources", func(t *testing.T) {
			t.Parallel()
			rig, run, document := prepare(t)
			removedDocument(t, rig.handler, document)
			rig.answerer.resume <- struct{}{}
			if frames := rig.routes.awaitTerminal(t, run); !slices.Equal(frames, []string{storedWithdrawal}) {
				t.Errorf("the run stores %q, want only %q", frames, storedWithdrawal)
			}
			if sources, calls := rig.storedSources(t, run), rig.model.Calls(); len(sources) != 0 || calls != 0 {
				t.Errorf("the run stores the sources %q and calls the model %d times, want neither", sources, calls)
			}
			requireWithdrawal(t, rig, run, 1)
		})
		t.Run(test.name+"/after the answer", func(t *testing.T) {
			t.Parallel()
			rig, run, document := prepare(t)
			rig.answerer.resume <- struct{}{}
			frames := rig.routes.awaitTerminal(t, run)
			if body := rig.routes.stream(t, run, test.login, "").Body.String(); !strings.Contains(body, landingDocument) {
				t.Fatalf("the stream gives %q, want an answer that names %q", body, landingDocument)
			}
			removedDocument(t, rig.handler, document)
			requireWithdrawal(t, rig, run, len(frames))
		})
	}
}

// TestARunIsWithdrawnOnceItsReaderLosesItsDocument: the open stream of a reader who loses the document's project gives
// the withdrawal alone. A stream that they open afterwards answers as for a run that does not exist.
func TestARunIsWithdrawnOnceItsReaderLosesItsDocument(t *testing.T) {
	t.Parallel()
	const reader = "bob@example.com"
	rig := newRemovedSourceRig(t)
	seedMember(t, rig.database, rig.deps, reader, "full", "")
	run := rig.askUntilFound(t, reader, "", rig.landing(t, privateTestProject))
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v2/going-requests/"+run+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", reader)
	stream, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	rig.makePrivate(t)
	body, err := io.ReadAll(stream.Body)
	if want := withdrawnGoingStream(1); err != nil || stream.StatusCode != http.StatusOK || string(body) != want {
		t.Errorf("the open stream answers %d %q (%v), want the withdrawal alone %q", stream.StatusCode, body, err, want)
	}
	rig.answerer.resume <- struct{}{}
	if frames := rig.routes.awaitTerminal(t, run); !slices.Equal(frames, []string{storedWithdrawal}) {
		t.Errorf("the run stores %q, want only %q", frames, storedWithdrawal)
	}
	later, missing := rig.routes.stream(t, run, reader, ""), rig.routes.stream(t, missingResult, reader, "")
	if later.Code != missing.Code || later.Body.String() != missing.Body.String() {
		t.Errorf("a later stream answers %d %s, and that of a missing run %d %s", later.Code, later.Body, missing.Code, missing.Body)
	}
}
