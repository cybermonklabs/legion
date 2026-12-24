package projectaccesstest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type RefusalBody string

const (
	RefusalOversized RefusalBody = "past 64 KiB"
	RefusalCutShort  RefusalBody = "cut short of its Content-Length"
)

var RefusalBodies = []RefusalBody{RefusalOversized, RefusalCutShort}

func NewRefusing(t testing.TB, status int, body RefusalBody) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if body == RefusalOversized {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"code":"ACCESS_ACCOUNT_REQUIRED","error":"%s"}`, strings.Repeat("x", 70<<10))
			return
		}
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack the refusal's connection: %v", err)
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprintf(buffered, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n{\"code\":\"ACCESS_ACC", status, http.StatusText(status))
		_ = buffered.Flush()
	}))
	t.Cleanup(server.Close)
	return server.URL
}
