package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type socketDoor struct {
	room, path, url string
	process         string
}

type socketAnswer struct {
	opened bool
	status int
	header http.Header
	body   string
}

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
