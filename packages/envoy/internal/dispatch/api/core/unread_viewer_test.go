package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errNoAnswer = errors.New("the database gives no answer")

type unansweredQueries struct{ Queryer }

func (unansweredQueries) QueryRow(context.Context, string, ...any) pgx.Row { return unansweredRow{} }

type unansweredRow struct{}

func (unansweredRow) Scan(...any) error { return errNoAnswer }

func TestAWriteWhoseRequestsViewerNobodyHasReadIsJudgedByItsOwnCallersSight(t *testing.T) {
	t.Parallel()
	alice := modeltest.BrowserActor("alice")
	ctx := WithRequestViewer(t.Context(), alice)
	caller := RuleCaller{Actor: alice, Viewer: model.Viewer{Person: "alice", Open: true}}
	if viewer := caller.Reader(ctx).Viewer; viewer.Person != "alice" || !viewer.Open {
		t.Errorf("the rule's reader sees as %+v, want the caller's own viewer %+v", *viewer, caller.Viewer)
	}
	if err := RequireCreateProject(ctx, unansweredQueries{}, caller.Writing(alice), "FERRY"); !errors.Is(err, errNoAnswer) {
		t.Errorf("the create's project is judged with the error %v, want the error of the read of what the caller sees: %v", err, errNoAnswer)
	}
}

func TestARefusedTurnNamesItsBusyOwnerOnlyToARequestWhoseViewerIsRead(t *testing.T) {
	t.Parallel()
	none := httptest.NewRequest(http.MethodPost, "http://dispatch.test/ferries", nil)
	read := none.WithContext(WithHeldViewer(none.Context(), model.Viewer{Restricted: true, Sees: []string{"FERRY"}}))
	for _, owner := range []store.Owner{
		{Kind: store.OwnerProject, Key: "FERRY"}, {Kind: store.OwnerIssue, Key: "FERRY-1"}, {Kind: store.OwnerArtifact, Key: "a-document"},
	} {
		refused := &store.TurnRefusedError{Owner: owner, Full: true}
		if shown := (&Server{}).shownTurnRefusal(read, refused); shown.Owner != owner {
			t.Errorf("a caller who sees the project is told of the busy owner %+v, want %+v", shown.Owner, owner)
		}
		if shown := (&Server{}).shownTurnRefusal(none, refused); shown.Owner != (store.Owner{}) || !shown.Full {
			t.Errorf("a request that carries no viewer is told of %+v, want a full queue and no owner", shown)
		}
	}
}

func TestAnAnswersTagIsItsReadersOwnUnlessItIsSentAsItIs(t *testing.T) {
	t.Parallel()
	const etag = `"the ferries"`
	for _, sight := range []SightClass{SightOwn, SightDeployment, SightFiltered, SightPath, SightUnset} {
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/ferries", nil)
		mount := &Mount{Name: "GET /ferries as " + sight.String(), Route: &ApiRoute{RouteRow: RouteRow{Sight: sight}}}
		request = request.WithContext(context.WithValue(request.Context(), MountKey{}, mount))
		own, asItIs := httptest.NewRecorder(), httptest.NewRecorder()
		AnswerNotModified(own, request, etag)
		AnswerTagNotModified(asItIs, request, etag)
		if tag := own.Header().Get("ETag"); tag == "" || tag == etag {
			t.Errorf("%s: an answer whose reader's sight nobody has read has the tag %q, want one of its reader's own", mount.Name, tag)
		}
		if tag := asItIs.Header().Get("ETag"); tag != etag {
			t.Errorf("%s: an answer that is the same for each reader has the tag %q, want %q", mount.Name, tag, etag)
		}
	}
}
