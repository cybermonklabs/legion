package accesslog

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
)

var accessLogPage = filepath.Join("..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "dispatch", "server", "access-log.md")

func fieldKeys(line string) []string {
	var keys []string
	for _, member := range accesslogtest.Members(line) {
		keys = append(keys, member[0])
	}
	return keys
}

func lacking(have, want []string) []string {
	var lacks []string
	for _, key := range want {
		if !slices.Contains(have, key) {
			lacks = append(lacks, key)
		}
	}
	return lacks
}

func TestThePageSampleLineHasTheFieldsAnAccessLineCarries(t *testing.T) {
	page, err := os.ReadFile(accessLogPage)
	if err != nil {
		t.Fatal(err)
	}
	samples := accesslogtest.Lines(string(page))
	if len(samples) != 1 {
		t.Fatalf("%s shows %d access lines, want one sample:\n%s", accessLogPage, len(samples), strings.Join(samples, "\n"))
	}
	logged := capture(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", strings.NewReader("{}"))
	request.Host = "a.example.test"
	request.Header.Set("X-Forwarded-For", "203.0.113.9")
	request.Header.Set("User-Agent", "dispatch-cli/1.0")
	Handler("/api/v1/issues", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), KindSharedToken, "")
		Note(r.Context(), KindSession, "session-0123456789abcdef")
		w.WriteHeader(http.StatusCreated)
	}), nil).ServeHTTP(httptest.NewRecorder(), request)
	written := fieldKeys(line(t, logged))
	shown := fieldKeys(samples[0])
	if !slices.Equal(shown, written) {
		t.Fatalf("the sample line of %s has the keys\n\t%s\nwant those of the line write emits, in its order:\n\t%s\nthe sample lacks %q and shows %q, which the line does not carry",
			accessLogPage, strings.Join(shown, " "), strings.Join(written, " "), lacking(shown, written), lacking(written, shown))
	}
}
