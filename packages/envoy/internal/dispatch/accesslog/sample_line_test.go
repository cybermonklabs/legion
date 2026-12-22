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

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
)

// accessLogPage is the server guide that shows a sample access line, from this package's
// directory, where go test runs the test; Bazel runs it in its runfiles, which hold the page as
// the test's data.
var accessLogPage = filepath.Join("..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "dispatch", "server", "access-log.md")

// lineField is one field of a line slog's text handler writes, with the space before it: its key,
// then its value, which the handler quotes where the value holds a space, a quote or an equals
// sign.
var lineField = regexp.MustCompile(`(?:^| )([^ ="]+)=(?:"(?:[^"\\]|\\.)*"|[^ ]*)`)

// fieldKeys is the keys of line's fields, in order. A line that is not a run of fields fails t.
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

// lacking is the keys of want that have does not hold.
func lacking(have, want []string) []string {
	var lacks []string
	for _, key := range want {
		if !slices.Contains(have, key) {
			lacks = append(lacks, key)
		}
	}
	return lacks
}

// An operator reads the name and the order of each field of the access line from the page's
// sample, so the sample holds the keys of a line write emits, in write's order. Every key the
// sample shows is one each line carries but credential, which a line carries only where Note kept
// a credential for the session, so the request here notes a session the shared token named.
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
	})).ServeHTTP(httptest.NewRecorder(), request)
	written := fieldKeys(t, line(t, logged))
	shown := fieldKeys(t, samples[0])
	if !slices.Equal(shown, written) {
		t.Fatalf("the sample line of %s has the keys\n\t%s\nwant those of the line write emits, in its order:\n\t%s\nthe sample lacks %q and shows %q, which the line does not carry",
			accessLogPage, strings.Join(shown, " "), strings.Join(written, " "), lacking(shown, written), lacking(written, shown))
	}
}
