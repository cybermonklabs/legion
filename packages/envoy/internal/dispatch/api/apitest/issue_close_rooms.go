//go:build testhooks

package apitest

import (
	"context"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func RunDocumentRoomSync(t *testing.T, database *store.Store, documentService *docs.Service) {
	t.Helper()
	listening := RunDocumentRoomSyncDialing(t, documentService, DocumentListenerDial(database, documentService))
	testwait.Receive(t, "the document service's listener hub to listen", listening)
}

func DocumentListenerDial(database *store.Store, documentService *docs.Service) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, store.ListenerApplicationPrefix+documentService.ProcessID())
	}
}

func RunDocumentRoomSyncDialing(
	t *testing.T, documentService *docs.Service, dial func(context.Context) (*pgx.Conn, error),
) (listening <-chan struct{}) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "dispatch test", Dial: dial}
	run := documentService.RegisterRoomSync(hub)
	connected := make(chan struct{}, 1)
	hub.OnConnected(func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Add(2)
	go func() {
		defer running.Done()
		run(ctx)
	}()
	go func() {
		defer running.Done()
		hub.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Returns(t, "the document service's room sync and its listener hub to stop", running.Wait)
	})
	return connected
}

func WaitPastOnTheDatabasesClock(t *testing.T, database *store.Store, span time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `select pg_sleep($1)`, (span + 10*time.Millisecond).Seconds()); err != nil {
		t.Fatalf("wait %s on the database's clock: %v", span, err)
	}
}

func StoredDocumentText(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select update from doc_updates where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		t.Fatalf("read the stored document updates: %v", err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the stored document updates: %v", err)
	}
	document := crdt.New()
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("apply a stored document update: %v", err)
		}
	}
	return RenderDocument(t, document)
}

func WaitForDocumentConnectionClose(t *testing.T, connection *gws.Conn) {
	t.Helper()
	closed := make(chan error, 1)
	go func() {
		for {
			if _, _, err := connection.ReadMessage(); err != nil {
				closed <- err
				return
			}
		}
	}()
	testwait.Receive(t, "the server to close the document connection once the issue closed", closed)
}
