package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withDeadline(t *testing.T, handler http.Handler) http.Handler {
	bound := testwait.Context(t)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(bound, cancel)
		defer stop()
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

func TestConcurrentAnchoredWritesDoNotWedgeTheirPool(t *testing.T) {
	t.Parallel()
	const maxConns = 4
	for _, writers := range []int{maxConns, maxConns * 2} {
		t.Run(fmt.Sprintf("writers=%d", writers), func(t *testing.T) {
			t.Parallel()
			// The service's timers run on a fake clock nothing moves, so no settlement runs by
			// itself and takes a connection of the pool beside the writes. The pool, its database
			// and the service are this row's own, so the two rows run beside each other.
			handler, _, _ := pooledDocumentHandlerWith(t, maxConns, docs.Deps{Clock: clocktest.Held()}, nil)
			handler = withDeadline(t, handler)
			issue := createInteractionIssue(t, handler, "TEST", "Anchored concurrency",
				"alpha bravo charlie delta echo foxtrot golf hotel")
			quotes := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel"}

			statuses := make([]int, writers)
			var group sync.WaitGroup
			for index := range writers {
				group.Add(1)
				go func(index int) {
					defer group.Done()
					anchor := map[string]string{"artifact": "spec", "quote": quotes[index%len(quotes)]}
					if index%2 == 0 {
						statuses[index] = dispatchRequest(t, handler, http.MethodPost,
							"/api/v1/issues/"+issue.Key+"/comments",
							map[string]any{"anchor": anchor, "body": fmt.Sprintf("comment %d", index)}, "alice").Code
						return
					}
					statuses[index] = dispatchRequest(t, handler, http.MethodPost,
						"/api/v1/issues/"+issue.Key+"/asks",
						map[string]any{
							"anchor":   anchor,
							"options":  []map[string]string{{"label": "Yes"}},
							"question": fmt.Sprintf("ask %d?", index),
						}, "alice").Code
				}(index)
			}
			testwait.Returns(t, fmt.Sprintf("the %d concurrent anchored writes to answer (a wedged pool never lets them)", writers), group.Wait)

			for index, status := range statuses {
				if status != http.StatusCreated {
					t.Errorf("anchored write %d: status=%d, want 201", index, status)
				}
			}
		})
	}
}

type gatedMarkQuote struct {
	docs.API
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedMarkQuote) MarkQuote(
	ctx context.Context,
	artifactID string,
	mark docs.MarkSpec,
	quote string,
	occurrence *int,
) (docs.Anchored, error) {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	return g.API.MarkQuote(ctx, artifactID, mark, quote, occurrence)
}

func TestSettlementsBehindAnAnchoredWriteDoNotWedgeThePool(t *testing.T) {
	t.Parallel()
	const maxConns = 4
	gate := &gatedMarkQuote{entered: make(chan struct{}), release: make(chan struct{})}
	// The service's timers run on a fake clock nothing moves, so no settlement a write arms runs by
	// itself: the spec's own never runs, and the only settlements that run are the siblings'
	// the test asks for below.
	handler, service, database := pooledDocumentHandlerWith(t, maxConns, docs.Deps{Clock: clocktest.Held()},
		func(service *docs.Service) docs.API {
			gate.API = service
			return gate
		})
	handler = withDeadline(t, handler)
	var released sync.Once
	release := func() { released.Do(func() { close(gate.release) }) }
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "Settlement contention",
		"alpha bravo charlie delta")
	siblings := make([]string, 0, maxConns-1)
	for index := range maxConns - 1 {
		response := dispatchRequest(t, handler, http.MethodPost,
			"/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"content": fmt.Sprintf("# Sibling %d\n\nfirst body\n", index),
				"name":    fmt.Sprintf("sibling-%d.md", index),
			}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create sibling %d: status=%d body=%s", index, response.Code, response.Body.String())
		}
		siblings = append(siblings, decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response).Artifact.ID)
	}
	if err := service.Evict(context.Background(), issue.PrimaryArtifactID); err != nil {
		t.Fatalf("evict document room: %v", err)
	}

	statuses := make([]int, 2)
	var writes sync.WaitGroup
	writes.Add(1)
	go func() {
		defer writes.Done()
		statuses[0] = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{
				"anchor": map[string]string{"artifact": "spec", "quote": "alpha"},
				"body":   "held write",
			}, "alice").Code
	}()
	testwait.Receive(t, "the first anchored write to reach MarkQuote, holding a connection and the issue row", gate.entered)

	queued := make(chan int, 1)
	writes.Add(1)
	go func() {
		defer writes.Done()
		queued <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{
				"anchor": map[string]string{"artifact": "spec", "quote": "bravo"},
				"body":   "queued write",
			}, "alice").Code
	}()
	if status, early := storetest.AwaitWriterInMemory(t, database, "the queued write", queued); early {
		t.Fatalf("the queued write answered %d while the held write kept the issue", status)
	}

	// SettleNow arms each sibling's settlement with no delay, so it runs at once, on the fake too,
	// and queues on the issue row behind the held write holding a connection.
	for _, artifactID := range siblings {
		service.SettleNow(artifactID)
	}
	waitForAcquiredConns(t, database, maxConns)

	release()
	testwait.Returns(t, "the held anchored write and the write queued behind it to answer once released (a wedged pool never lets them)", writes.Wait)
	statuses[1] = <-queued

	for index, status := range statuses {
		if status != http.StatusCreated {
			t.Errorf("anchored write %d: status=%d, want 201", index, status)
		}
	}
}

func waitForAcquiredConns(t *testing.T, database *store.Store, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the pool to hand out %d connections (the connections it had out)", want), func() (int32, bool) {
		acquired := database.Pool.Stat().AcquiredConns()
		return acquired, acquired >= want
	})
}
