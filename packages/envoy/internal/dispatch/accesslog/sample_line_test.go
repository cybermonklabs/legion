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

func pageFieldKeys(t *testing.T, page string) []string {
	t.Helper()
	var blocks [][]string
	inFence := false
	var current []string
	for _, raw := range strings.Split(page, "\n") {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			if inFence {
				blocks = append(blocks, current)
				current = nil
				inFence = false
			} else {
				inFence = true
			}
			continue
		}
		if inFence && trimmed != "" {
			current = append(current, strings.Fields(trimmed)...)
		}
	}
	if inFence {
		t.Fatalf("%s has an unclosed fenced block", accessLogPage)
	}
	if len(blocks) != 1 || len(blocks[0]) == 0 {
		t.Fatalf("%s has %d fenced key blocks, want one non-empty key list", accessLogPage, len(blocks))
	}
	return blocks[0]
}

func attributesAfterMessage(t *testing.T, keys []string) []string {
	t.Helper()
	header := []string{"time", "level", "msg"}
	if len(keys) < len(header) || !slices.Equal(keys[:len(header)], header) {
		t.Fatalf("access-log line keys %q do not begin with %q", keys, header)
	}
	return keys[len(header):]
}

func TestThePageSampleLineHasTheFieldsAnAccessLineCarries(t *testing.T) {
	page, err := os.ReadFile(accessLogPage)
	if err != nil {
		t.Fatal(err)
	}
	shown := pageFieldKeys(t, string(page))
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
	written := attributesAfterMessage(t, fieldKeys(t, line(t, logged)))
	want := append(slices.Clone(shown), fieldCredential)
	if !slices.Equal(want, written) {
		required := slices.DeleteFunc(slices.Clone(written), func(key string) bool { return key == fieldCredential })
		t.Fatalf("the key list of %s has\n\t%s\nwant the attributes write emits after its message (with optional %q for this request), in its order:\n\t%s\nthe page lacks %q and lists %q, which the line does not carry",
			accessLogPage, strings.Join(shown, " "), fieldCredential, strings.Join(written, " "), lacking(shown, required), lacking(required, shown))
	}
}
