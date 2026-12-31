//go:build !race && testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (tour *RouteTour) AtTheDecodeCap(t *testing.T, artifactID string) {
	t.Helper()
	documents := RoutedDocuments(t, tour.Served)
	if err := documents.Evict(t.Context(), artifactID); err != nil {
		t.Fatalf("close the room of %s before its history grows: %v", artifactID, err)
	}
	testcleanup.Add(t, func() {
		if err := documents.Evict(context.Background(), artifactID); err != nil {
			t.Errorf("close the room of %s, its history at the decode cap: %v", artifactID, err)
		}
	})
	topUp := apitest.TourDecodeCapMargin - apitest.LoadStoredDocument(t, tour.Database, artifactID).StructCount()
	if topUp < 0 {
		t.Fatalf("document %s holds %d items more than the %d the decode-cap filler leaves it", artifactID, -topUp, apitest.TourDecodeCapMargin)
	}
	if topUp > 0 {
		if err := docs.AppendStoredChangeForTest(t.Context(), tour.Database, artifactID, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
			apitest.FillDecodeCap(transaction, "decode-cap-top-up", topUp)
			return nil
		}); err != nil {
			t.Fatalf("top document %s up to the decode-cap filler's margin: %v", artifactID, err)
		}
	}
	if _, err := docs.NewPgVersioned(tour.Database).AppendUpdate(t.Context(), artifactID, apitest.DecodeCapFiller()); err != nil {
		t.Fatalf("fill document %s to the decode cap: %v", artifactID, err)
	}
}

func (tour *RouteTour) AskBlockAtTheDecodeCap(t *testing.T, issueKey string) string {
	t.Helper()
	document := tour.IssueDocument(t, issueKey, "decode-cap.md", apitest.TourDecodeCapAsk)
	apitest.SettleIssue(t, RoutedDocuments(t, tour.Served), issueKey)
	ask := apitest.BlockAskID(t, tour.Handler, issueKey, "tour-cap")
	tour.AtTheDecodeCap(t, document.ID)
	return ask
}

func (tour *RouteTour) HoldRoomOpen(t *testing.T, artifactID string) {
	t.Helper()
	documents := RoutedDocuments(t, tour.Served)
	sockets := &apitest.ServedSockets{Finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.Serve(func(w http.ResponseWriter, r *http.Request) {
		documents.ServeHTTP(w, r.WithContext(docs.WithSocketCaller(r.Context(), docs.PersonCaller("alice"))))
	}))
	testcleanup.Add(t, server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	socket, response, err := apitest.DialLive(t, gws.DefaultDialer, url, http.Header{apitest.SocketHeader: {artifactID}})
	if err != nil {
		t.Fatalf("open the room of %s: response=%v error=%v", artifactID, response, err)
	}
	testcleanup.Add(t, func() {
		if err := socket.Close(); err != nil {
			t.Errorf("close the socket to the room of %s: %v", artifactID, err)
		}
		testwait.Receive(t, "the document server to let go of the closed socket", sockets.Done(artifactID))
	})
}
