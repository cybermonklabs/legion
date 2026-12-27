package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pausedAnswerer struct {
	fakeAnswerer
	found  chan []going.Hit
	resume chan struct{}
}

func newPausedAnswerer(searches string) *pausedAnswerer {
	return &pausedAnswerer{fakeAnswerer: fakeAnswerer{searches: searches}, found: make(chan []going.Hit, 1), resume: make(chan struct{}, 1)}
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
	return a.fakeAnswerer.Run(ctx, request, emit)
}

func askUntilFound(t *testing.T, routes goingRoutesRig, answerer *pausedAnswerer, login, project string, want ...string) askedRun {
	t.Helper()
	response := routes.ask(t, login, map[string]any{"words": "Where do the pelicans land?", "project": project})
	requireTaken(t, "ask as "+login, response, http.StatusCreated)
	var found []string
	for _, hit := range testwait.Receive(t, "the search of the run", answerer.found) {
		found = append(found, hit.Kind+" "+hit.ID)
	}
	slices.Sort(found)
	slices.Sort(want)
	if !slices.Equal(found, want) {
		t.Fatalf("the search finds %q, want %q", found, want)
	}
	return decodeBody[askedRun](t, response)
}

func storedGoingSources(t *testing.T, routes goingRoutesRig, run string) []string {
	t.Helper()
	rows, err := routes.database.Pool.Query(t.Context(), `select kind || ' ' || item_id from going_request_sources where request_id = $1::uuid order by 1`, run)
	if err != nil {
		t.Fatal(err)
	}
	sources, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

// TestARunGoesOnWithoutADocumentThatWasRemoved: a document that the search found is removed before the run stores its
// sources. The run answers, and keeps the other document as its source. While every project is public, the answer also
// stays once that one is removed.
func TestARunGoesOnWithoutADocumentThatWasRemoved(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, login, kind string
		private           bool
	}{
		{"every project is public", "bob@example.com", "full", false},
		{"another project is private", "bob@example.com", "full", true},
		{"a limited member asks", "carol@example.com", "restricted", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			answerer := newPausedAnswerer("pelican")
			rig := newPrivateProjectRig(t, testServerOptions{answerer: answerer})
			routes := goingRoutesRig{handler: rig.handler, server: directServer(rig.deps), database: rig.database}
			limitedTo := ""
			if test.kind == "restricted" {
				limitedTo = brokerTestProject
			}
			seedMember(t, rig.database, rig.deps, test.login, test.kind, limitedTo)
			issue := rig.issue(t, brokerTestProject, "A survey of birds", nil)
			kept, removed := emptyDocument(t, rig.handler, issue, "Pelican landing"), emptyDocument(t, rig.handler, issue, "Pelican notes")
			if test.private {
				rig.makePrivate(t)
			}
			answerer.frames = []going.Event{
				going.Text("They land in spring."),
				going.Item(going.Hit{Kind: "document", ID: kept.ID, Title: kept.Name, Href: "/landing"}),
				going.End(4, 1),
			}
			run := askUntilFound(t, routes, answerer, test.login, brokerTestProject, "document "+kept.ID, "document "+removed.ID)
			removedDocument(t, rig.handler, removed.ID)
			answerer.resume <- struct{}{}

			want := []string{
				`1 text {"text":"They land in spring."}`,
				fmt.Sprintf(`2 item {"id":%q,"href":"/landing","kind":"document","title":%q}`, kept.ID, kept.Name),
				`3 end {"items":1,"words":4}`,
			}
			if frames := routes.awaitTerminal(t, run.ID); !slices.Equal(frames, want) {
				t.Fatalf("the run stores\n%s\nwant\n%s", strings.Join(frames, "\n"), strings.Join(want, "\n"))
			}
			if sources := storedGoingSources(t, routes, run.ID); !slices.Equal(sources, []string{"document " + kept.ID}) {
				t.Errorf("the run keeps the sources %q, want only the document %s that still exists", sources, kept.ID)
			}
			requireAnswer := func(when string) {
				t.Helper()
				if body := routes.stream(t, run.ID, test.login, "").Body.String(); !strings.Contains(body, "They land in spring.") || strings.Contains(body, contracts.GoingErrorAnswerWithdrawn) {
					t.Errorf("%s, the stream gives %q, want the answer", when, body)
				}
			}
			requireAnswer("after the run")
			if test.kind == "full" && !test.private {
				removedDocument(t, rig.handler, kept.ID)
				requireAnswer("once its source is removed too")
			}
		})
	}
}

// TestARunStopsWhenItsReaderLosesASource: to a reader who has lost its project, the only document that the search found
// looks like a removed one. The run stores no source and none of its words.
func TestARunStopsWhenItsReaderLosesASource(t *testing.T) {
	t.Parallel()
	answerer := newPausedAnswerer("pelican")
	answerer.frames = []going.Event{going.Text("They land in spring."), going.End(4, 0)}
	rig := newPrivateProjectRig(t, testServerOptions{answerer: answerer})
	routes := goingRoutesRig{handler: rig.handler, server: directServer(rig.deps), database: rig.database}
	seedMember(t, rig.database, rig.deps, "bob@example.com", "full", "")
	lost := emptyDocument(t, rig.handler, rig.issue(t, privateTestProject, "A survey of birds", nil), "Pelican landing")
	run := askUntilFound(t, routes, answerer, "bob@example.com", "", "document "+lost.ID)
	rig.makePrivate(t)
	answerer.resume <- struct{}{}

	want := []string{fmt.Sprintf(`1 %s {"code":%q}`, contracts.GoingEventError, contracts.GoingErrorAnswerFailed)}
	if frames := routes.awaitTerminal(t, run.ID); !slices.Equal(frames, want) {
		t.Errorf("the run stores\n%s\nwant\n%s", strings.Join(frames, "\n"), strings.Join(want, "\n"))
	}
	if sources := storedGoingSources(t, routes, run.ID); len(sources) != 0 {
		t.Errorf("the run keeps the sources %q of a document that its reader lost, want none", sources)
	}
}
