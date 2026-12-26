package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

func shortCardReplayFixtureRun(t *testing.T, f projectAccessFixture, login, kind, id, marker string) string {
	t.Helper()
	run, err := f.served.recordGoingRequest(t.Context(), model.Actor{Kind: "user", ID: login}, "", "Where is it?")
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []going.Event{going.Text(marker), going.Item(going.Hit{Kind: kind, ID: id, Title: marker, Href: "/source/" + id})} {
		if _, err := appendGoingEvent(t.Context(), f.database.Pool, run.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := endGoingRun(t.Context(), f.database.Pool, run.ID, going.End(3, 1)); err != nil {
		t.Fatal(err)
	}
	return run.ID
}

func reserveShortCardReplaySource(t *testing.T, f projectAccessFixture, kind, id string) {
	t.Helper()
	tx, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if kind == "document" {
		kind = graphstore.KindArtifact
		if err := tx.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, id).Scan(&id); err != nil {
			t.Fatal(err)
		}
	}
	if err := graphseedtest.SeedAuthorOnly(t.Context(), tx, graphstore.Node{
		Kind: kind, ID: id, Supertag: kind, State: graphstore.StateLive,
		MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func shortCardReplayGraphFrames(t *testing.T, f projectAccessFixture, run, login string) []model.GraphFrame {
	t.Helper()
	reader := recordedReader(t, f.database.Pool, model.Actor{Kind: "user", ID: login})
	node, found, err := refs.Node(t.Context(), f.database.Pool, reader, graphstore.KindInteraction, run, false)
	if err != nil || !found {
		t.Fatalf("interaction %s as %s: found %t, error %v", run, login, found, err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, direction := range []string{"from", "to"} {
			for _, trees := range []bool{false, true} {
				target := "/api/" + version + "/references?" + url.Values{direction: {"dispatch://interaction/" + run}}.Encode()
				request := httptest.NewRequest(http.MethodGet, target, nil)
				request.Header.Set("X-Dispatch-User", login)
				if trees {
					request.Header.Set("Dispatch-Trees", "1")
				}
				response := httptest.NewRecorder()
				f.handler.ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("interaction %s as %s trees=%t: %d %s", target, login, trees, response.Code, response.Body.String())
				}
				var answer struct {
					Node model.GraphNode `json:"node"`
				}
				decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
				decoder.UseNumber()
				if err := decoder.Decode(&answer); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(answer.Node.Frames, node.Frames) {
					t.Errorf("interaction %s trees=%t frames %+v, want direct node frames %+v", target, trees, answer.Node.Frames, node.Frames)
				}
			}
		}
	}
	return node.Frames
}

func TestShortCardAuthorReservedSourcesWithdrawSavedFrames(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{true, false} {
		name := "every-project"
		if private {
			name = "held-project"
		}
		t.Run(name, func(t *testing.T) {
			f := seedProjectAccess(t, private)
			for _, item := range f.items["OPEN"][:5] {
				kind, id, _ := strings.Cut(item, " ")
				t.Run(kind, func(t *testing.T) {
					const marker = "author-reserved source marker"
					run := shortCardReplayFixtureRun(t, f, "bob", kind, id, marker)
					authorsRun := shortCardReplayFixtureRun(t, f, "alice", kind, id, marker)
					before := shortCardReplayGraphFrames(t, f, run, "bob")
					wantOriginal := []model.GraphFrame{
						{Sequence: 1, Name: "text", Data: map[string]any{"text": marker}},
						{Sequence: 2, Name: "item", Data: map[string]any{"kind": kind, "id": id, "title": marker, "href": "/source/" + id}},
						{Sequence: 3, Name: "end", Data: map[string]any{"words": json.Number("3"), "items": json.Number("1")}},
					}
					if !reflect.DeepEqual(before, wantOriginal) {
						t.Errorf("non-author before reservation frames %+v, want saved frames %+v", before, wantOriginal)
					}
					if got := shortCardReplayGraphFrames(t, f, authorsRun, "alice"); !reflect.DeepEqual(got, wantOriginal) {
						t.Errorf("author before reservation frames %+v, want saved frames %+v", got, wantOriginal)
					}
					wantStream := []model.GraphFrame{
						{Sequence: 1, Name: "text", Data: map[string]any{"text": marker}},
						{Sequence: 2, Name: "item", Data: map[string]any{"kind": kind, "id": id, "title": marker, "href": "/source/" + id}},
						{Sequence: 3, Name: "end", Data: map[string]any{"words": float64(3), "items": float64(1)}},
					}
					nonAuthorStream := wantStatus(t, "non-author source before reservation", dispatchRequest(t, f.handler, http.MethodGet,
						"/api/v2/going-requests/"+run+"/stream", nil, "bob"), http.StatusOK)
					if got := streamedFrames(t, nonAuthorStream.Body.String()); !reflect.DeepEqual(got, wantStream) {
						t.Errorf("non-author before reservation stream %+v, want saved frames %+v", got, wantStream)
					}
					beforeStream := wantStatus(t, "author source before reservation", dispatchRequest(t, f.handler, http.MethodGet,
						"/api/v2/going-requests/"+authorsRun+"/stream", nil, "alice"), http.StatusOK)
					streamFrames := streamedFrames(t, beforeStream.Body.String())
					if !reflect.DeepEqual(streamFrames, wantStream) {
						t.Errorf("author before reservation stream %+v, want saved frames %+v", streamFrames, wantStream)
					}
					reserveShortCardReplaySource(t, f, kind, id)
					want := streamedFrames(t, withdrawnGoingStream(3))
					if got := shortCardReplayGraphFrames(t, f, run, "bob"); !reflect.DeepEqual(got, want) {
						t.Errorf("non-author replays %+v, want withdrawal %+v", got, want)
					}
					stream := wantStatus(t, "reserved-source stream", dispatchRequest(t, f.handler, http.MethodGet, "/api/v2/going-requests/"+run+"/stream", nil, "bob"), http.StatusOK)
					if got := streamedFrames(t, stream.Body.String()); !reflect.DeepEqual(got, want) {
						t.Errorf("non-author stream replays %+v, want withdrawal %+v", got, want)
					}
					if got := shortCardReplayGraphFrames(t, f, authorsRun, "alice"); !reflect.DeepEqual(got, before) || !reflect.DeepEqual(got, wantOriginal) {
						t.Errorf("author frames %+v, want original %+v", got, wantOriginal)
					}
					authorStream := wantStatus(t, "author source stream", dispatchRequest(t, f.handler, http.MethodGet, "/api/v2/going-requests/"+authorsRun+"/stream", nil, "alice"), http.StatusOK)
					if got := streamedFrames(t, authorStream.Body.String()); !reflect.DeepEqual(got, streamFrames) || !reflect.DeepEqual(got, wantStream) {
						t.Errorf("author stream %+v, want original %+v", got, wantStream)
					}
					wantStatus(t, "another credential's run", dispatchRequest(t, f.handler, http.MethodGet, "/api/v2/going-requests/"+run+"/stream", nil, "alice"), http.StatusNotFound)
					wantStatus(t, "another credential's interaction", dispatchRequest(t, f.handler, http.MethodGet, "/api/v2/references?from="+url.QueryEscape("dispatch://interaction/"+run), nil, "alice"), http.StatusNotFound)
				})
			}
		})
	}
}

type firstShortCardReplayFlush struct {
	*httptest.ResponseRecorder
	once  sync.Once
	flush func()
}

func (w *firstShortCardReplayFlush) Flush() {
	w.once.Do(w.flush)
	w.ResponseRecorder.Flush()
}

func TestShortCardSweptRunNeverAuthorizesBufferedFrames(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, model.ProjectPublic)
	key := strings.TrimPrefix(f.items["VAULT"][0], "issue ")
	run := shortCardReplayFixtureRun(t, f, "bob", "issue", key, "swept private source marker")
	setVaultVisibility(t, f, model.ProjectPrivate)
	firstFlush, proceed := make(chan struct{}), make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(proceed) }) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer unblock()
	response := &firstShortCardReplayFlush{ResponseRecorder: httptest.NewRecorder(), flush: func() { close(firstFlush); <-proceed }}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+run+"/stream", nil).WithContext(ctx)
	request.Header.Set("X-Dispatch-User", "bob")
	done := make(chan bool, 1)
	go func() { f.handler.ServeHTTP(response, request); done <- true }()
	select {
	case <-firstFlush:
	case <-done:
		t.Fatalf("stream ended before its first flush: %d %s", response.Code, response.Body.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	lock, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if _, err := lock.Exec(ctx, `lock table project_access in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	unblock()
	testwait.UntilBeforeAnswer(t, "the stream source check blocked in fresh viewer resolution", "stream", done, func() (bool, bool) {
		var blocked bool
		err := f.database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and query like '/* project access: VisibleProjectsSQL%')`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if gone, err := goRunGone(ctx, f.database.Pool, run); err != nil || !gone.removed {
		t.Fatalf("sweep the buffered run: %+v, error %v", gone, err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the swept stream finishes", func() (bool, bool) {
		select {
		case <-done:
			return true, true
		default:
			return false, false
		}
	})
	if body := response.Body.String(); strings.Contains(body, "swept private source marker") || strings.Contains(body, key) {
		t.Errorf("stream emitted its buffered revoked text or item after sweep: %s", body)
	}
}
