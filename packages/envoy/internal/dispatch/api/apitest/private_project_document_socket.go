//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func DocumentSocketAnswer(t *testing.T, url string, header http.Header) (status int, heard, code string) {
	t.Helper()
	connection, response, err := DialLive(t, gws.DefaultDialer, url, header)
	if connection != nil {
		_ = connection.Close()
		return response.StatusCode, "", ""
	}
	if response == nil {
		t.Fatalf("open the socket at %s: %v", url, err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	var refusal RefusalAnswer
	_ = json.Unmarshal(body, &refusal)
	return response.StatusCode, fmt.Sprintf("%s=%q Content-Type=%q %q", docs.ProcessHeader,
		response.Header.Get(docs.ProcessHeader), response.Header.Get("Content-Type"), body), refusal.Code
}
