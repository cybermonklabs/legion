package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// endlessLog is an event log that always has a page more, each page one event above the last.
type endlessLog struct {
	tickDispatch
	pages atomic.Int64
}

func (d *endlessLog) EventsPage(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
	d.pages.Add(1)
	event := json.RawMessage(fmt.Sprintf(`{"seq":%d,"type":"comment.created","payload":{}}`, after+1))
	return dispatch.EventPage{Events: []json.RawMessage{event}, Last: after + 1, More: true}, nil
}

// A read of a blocker's history stops at blockerReadPages pages, of Dispatch's event log and of
// GitHub's events of a pull request alike, and answers an error, which holds what the read decides
// for a later read, rather than reading for as long as its time bound allows. A history that ends
// within the bound is read whole.
func TestABlockerHistoryReadStopsAtItsPageBound(t *testing.T) {
	t.Parallel()
	log := &endlessLog{}
	w := &workflowRuntime{dispatch: log}
	if events, err := w.blockerEvents(context.Background(), "OTHER-9", 0); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("an endless event log read %d events with error %v, want the page bound's error", len(events), err)
	}
	if got := log.pages.Load(); got != blockerReadPages {
		t.Fatalf("the event log read took %d pages, want the bound of %d", got, blockerReadPages)
	}

	var gets atomic.Int64
	var endless atomic.Bool
	endless.Store(true)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		n := gets.Add(1)
		if endless.Load() || n < 3 {
			rw.Header().Set("Link", fmt.Sprintf(`<%s%s?page=%d>; rel="next"`, server.URL, req.URL.Path, n+1))
		}
		_, _ = rw.Write([]byte(`[{"event":"merged"}]`))
	}))
	t.Cleanup(server.Close)
	client := githubrest.Client{Token: "test", API: githubrest.RepositoryAPI(server.URL, ghrepo.MustParse("acme/widgets"))}
	if events, err := blockerPages[record.BlockerPREvent](context.Background(), client, "/issues/7/events?per_page=100"); err == nil {
		t.Fatalf("an endless list of pull request events read %d events and no error, want the page bound's error", len(events))
	}
	if got := gets.Load(); got != blockerReadPages {
		t.Fatalf("the pull request's events took %d GETs, want the bound of %d", got, blockerReadPages)
	}

	endless.Store(false)
	gets.Store(0)
	events, err := blockerPages[record.BlockerPREvent](context.Background(), client, "/issues/7/events?per_page=100")
	if err != nil || len(events) != 3 {
		t.Fatalf("a list of three pages read %d events, %v; want all three", len(events), err)
	}
}
