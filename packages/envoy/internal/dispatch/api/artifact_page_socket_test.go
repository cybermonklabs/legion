package api

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The two upgrades carry the same synthetic person's cookie. Only Origin changes.
func TestADocumentSocketRefusesANullOrigin(t *testing.T) {
	rig := newDocumentSocketTokenRig(t, time.Minute, nil)
	rig.createSpec(t)
	url := "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	header := http.Header{"Cookie": {rig.cookie.String()}, "Origin": {"null"}}
	connection, response, err := gws.DefaultDialer.Dial(url, header)
	if connection != nil {
		_ = connection.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("null Origin: response %v error %v; want 403", response, err)
	}
	if response.Body != nil {
		_ = response.Body.Close()
	}

	header.Set("Origin", rig.server.URL)
	connection, response, err = gws.DefaultDialer.Dial(url, header)
	if err != nil {
		t.Fatalf("same Origin: response %v error %v; want an open socket", response, err)
	}
	_ = connection.Close()
}

func TestALiveSocketRefusesANullOriginWithCookie(t *testing.T) {
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
	}, nil)
	oneSettledBuild(t, database)
	generation, err := sessions.EnsureSession(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{"Cookie": {cookie.String()}, "Origin": {"null"}}
	if status := rig.refusedBuild(t, "dev", header); status != http.StatusForbidden {
		t.Fatalf("null Origin: status %d, want 403", status)
	}
	header.Set("Origin", "http://"+rig.host)
	client := rig.dialBuild(t, "dev", header)
	client.send(t, LiveUnsubscribe{Type: "unsubscribe"})
	client.refusal(t, "", "INVALID_FRAME")
}
