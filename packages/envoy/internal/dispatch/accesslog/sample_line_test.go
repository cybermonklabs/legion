package accesslog

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
)

var accessLogPage = filepath.Join("..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "dispatch", "server", "access-log.md")

var lineField = regexp.MustCompile(`(?:^| )([^ ="]+)=(?:"(?:[^"\\]|\\.)*"|[^ ]*)`)

func fieldKeys(t *testing.T, line string) []string {
	t.Helper()
	var keys []string
	var read strings.Builder
	for _, field := range lineField.FindAllStringSubmatch(line, -1) {
		keys = append(keys, field[1])
		read.WriteString(field[0])
	}
	if read.String() != line {
		t.Fatalf("line %q is not a run of key=value fields", line)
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
	written := fieldKeys(t, line(t, logged))
	shown := fieldKeys(t, samples[0])
	if !slices.Equal(shown, written) {
		t.Fatalf("the sample line of %s has the keys\n\t%s\nwant those of the line write emits, in its order:\n\t%s\nthe sample lacks %q and shows %q, which the line does not carry",
			accessLogPage, strings.Join(shown, " "), strings.Join(written, " "), lacking(shown, written), lacking(written, shown))
	}
}
