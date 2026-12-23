package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// socketDoor is GET /ws/doc/{room} on one server, for a room that server's signed-in person can
// open, with the host name its document service named on the 101 it answered that person's
// cookie with: the process every refusal at the door must name too (docs.ProcessHeader).
type socketDoor struct {
	// room is the room the door opens, path the door's path, which a DPoP proof for it is signed
	// for, and url the address knock sends the upgrade to.
	room, path, url string
	process         string
}

// socketAnswer is what one upgrade was answered: whether a socket opened (101), which knock
// closes at once, and the answer's status, headers and body.
type socketAnswer struct {
	opened bool
	status int
	header http.Header
	body   string
}

// knock sends door one upgrade that carries headers and nothing else, and answers what the
// upgrade was answered. The upgrade is a plain request with a websocket handshake's own headers
// (RFC 6455 Section 4.1), not gorilla's dial, which keeps only the first 1024 bytes of the body of
// an upgrade it was refused: an approve-only token's refusal names every route of the approve list
// in both versions (server.approveRefusal) and runs past that, and each row reads the whole body,
// as JSON and for any credential it repeats. A socket that opens is closed at once.
func (door socketDoor) knock(t *testing.T, headers http.Header) socketAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, door.url, nil)
	if err != nil {
		t.Fatalf("build the upgrade at %s: %v", door.path, err)
	}
	for name, values := range headers {
		request.Header[name] = values
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Version", "13")
	// RFC 6455 Section 1.3's example nonce: the server checks the key's form, not its value.
	request.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	transport := &http.Transport{DisableKeepAlives: true, DisableCompression: true}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("the upgrade at %s got no answer: %v", door.path, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusSwitchingProtocols {
		return socketAnswer{opened: true, status: response.StatusCode, header: response.Header}
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to the upgrade at %s: %v", door.path, err)
	}
	return socketAnswer{status: response.StatusCode, header: response.Header, body: string(body)}
}

// openedDoor is the door to artifactID's room on server, read off the 101 the server answers the
// signed-in person's cookie with: the process the document service names there. That 101 is also
// the control of every row sent to the door: the same server opens the same room's socket for a
// sign-in, so a refusal there is the credential's and not the room's.
func openedDoor(t *testing.T, server *httptest.Server, artifactID string, cookie *http.Cookie) socketDoor {
	t.Helper()
	door := socketDoor{room: artifactID, path: "/ws/doc/" + artifactID}
	door.url = server.URL + door.path
	signedIn := door.knock(t, http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}})
	if !signedIn.opened {
		t.Fatalf("the signed-in person's cookie at %s answered %d %s, want 101", door.path, signedIn.status, strings.TrimSpace(signedIn.body))
	}
	if door.process = signedIn.header.Get(docs.ProcessHeader); door.process == "" {
		t.Fatalf("the 101 at %s names no process (%s), so a refusal that names none could not be told from one that names it", door.path, docs.ProcessHeader)
	}
	return door
}

func (door socketDoor) presenting(t *testing.T, caller *brokerCaller, token string) http.Header {
	t.Helper()
	return presentingAt(t, caller, door.room, token)
}

// credentialsIn is the text of each credential headers carries: an Authorization header's token,
// past its scheme, a DPoP proof, and a cookie's value.
func credentialsIn(headers http.Header) []string {
	var credentials []string
	for _, authorization := range headers.Values("Authorization") {
		if _, token, _ := strings.Cut(authorization, " "); token != "" {
			credentials = append(credentials, token)
		}
	}
	for _, proof := range headers.Values("DPoP") {
		if proof != "" {
			credentials = append(credentials, proof)
		}
	}
	for _, cookie := range (&http.Request{Header: headers}).Cookies() {
		credentials = append(credentials, cookie.Value)
	}
	return credentials
}
