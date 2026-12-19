// live_document_private_project_test.go holds the /ws/live document view and the follower's
// document socket to the rule of who reads a project (access.Resolve), on the private-document rig
// of private_project_documents_test.go, as private_project_document_socket_test.go holds the
// document socket to it.
package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestADocumentViewServesAPrivateProjectsDocumentOnlyToAPersonWhoReadsTheProject: the unlisted
// person's view of the private project's document is refused ARTIFACT_TEXT_NOT_FOUND, as the text
// read and a view of an id no document has are refused, with no start and no frame of the document
// (documentReadBy, textNotFound). The
// listed person's view of that document starts, and so does the unlisted person's view of the
// public project's document, on the socket that refused the private one.
func TestADocumentViewServesAPrivateProjectsDocumentOnlyToAPersonWhoReadsTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + liveSocketPattern + "?" + contracts.LiveSocketWebBuildParam + "=dev"
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, url, asUser(login)).servedBy(rig.database).read()
	}

	unlisted := dial(unlistedPerson)
	unlisted.send(t, liveSubscribe("hidden", documentView(rig.private.document), ""))
	if got := awaitDocumentRefusal(t, unlisted, "hidden"); got.Code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("the unlisted person's view of the private project's document is refused %+v, want %s, as an id no document has",
			got, apicode.ArtifactTextNotFound.V1Name())
	}
	subscribeDocument(t, unlisted, "public", rig.public.document)

	listed := dial(listedPerson)
	subscribeDocument(t, listed, "listed", rig.private.document)
}

// TestTheFollowerSocketOpensOnlyForAPersonWhoReadsTheProject: the follower's socket of the private
// project's document answers the unlisted person exactly as the follower's socket of a room no
// document has, one 404 with the same headers and body, and opens for the person the project's
// access list names and, on the public project's document, for the unlisted person
// (seenDocumentSocket through followSocket).
func TestTheFollowerSocketOpensOnlyForAPersonWhoReadsTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	// open is the follower socket's answer to room for login: its status and, for a refused
	// upgrade, the process header, the content type and the body.
	open := func(room, login string) (int, string) {
		t.Helper()
		connection, response, err := dialLive(t, gws.DefaultDialer, socket+room+contracts.DocumentFollowSocketSuffix, asUser(login))
		if connection != nil {
			_ = connection.Close()
			return response.StatusCode, ""
		}
		if response == nil {
			t.Fatalf("open the follower socket of %s: %v", room, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response.StatusCode, fmt.Sprintf("%s=%q Content-Type=%q %q", docs.ProcessHeader,
			response.Header.Get(docs.ProcessHeader), response.Header.Get("Content-Type"), body)
	}

	hiddenStatus, hidden := open(rig.private.document, unlistedPerson)
	missingStatus, missing := open(missingDocument, unlistedPerson)
	if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != missing {
		t.Errorf("the private project's follower socket answers the unlisted person %d %s, and a room no document has %d %s, want one 404",
			hiddenStatus, hidden, missingStatus, missing)
	}
	for _, reader := range []struct {
		who, room, login string
	}{
		{"the person the private project's access list names", rig.private.document, listedPerson},
		{"the unlisted person, on the public project's document,", rig.public.document, unlistedPerson},
	} {
		if status, body := open(reader.room, reader.login); status != http.StatusSwitchingProtocols {
			t.Errorf("%s opens the follower socket %d %q, want 101", reader.who, status, body)
		}
	}
}
