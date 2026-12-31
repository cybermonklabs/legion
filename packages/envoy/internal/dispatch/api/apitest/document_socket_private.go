//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func OpenRigRoom(t *testing.T, server *httptest.Server, room string, header http.Header, who string) *docstest.Peer {
	t.Helper()
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?schema_version="+version, header, room, crdt.New())
	if _, err := peer.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate %s's socket of %s: %v", who, room, err)
	}
	return peer
}

func RequireRoomOpen(t *testing.T, what string, peer *docstest.Peer) {
	t.Helper()
	select {
	case <-peer.Ended:
		t.Fatalf("%s has ended (%s), want it open", what, peer.Ending())
	default:
	}
}

func LockArtifacts(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return HoldLock(t, database, "lock table public.artifacts in access exclusive mode")
}
