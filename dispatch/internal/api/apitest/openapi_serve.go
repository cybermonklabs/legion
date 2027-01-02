//go:build testhooks

package apitest

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

type openAPIConditionalRead struct {
	Name  string
	Lines []string
	Match bool
}

func OpenAPIConditionalReads(tag, otherTag string) []openAPIConditionalRead {
	changedCase := tag
	if letter := strings.IndexAny(tag, "abcdef"); letter >= 0 {
		changedCase = tag[:letter] + strings.ToUpper(tag[letter:letter+1]) + tag[letter+1:]
	}
	return []openAPIConditionalRead{
		{"strong", []string{tag}, true},
		{"weak", []string{"W/" + tag}, true},
		{"list", []string{`"other", ` + tag}, true},
		{"comma-in-tag", []string{`"a,b", ` + tag}, true},
		{"empty-elements", []string{" ,\t, " + tag + " , ,"}, true},
		{"second-line", []string{`"other"`, tag}, true},
		{"wildcard", []string{"*"}, true},
		{"other-representation", []string{otherTag}, false},
		{"lowercase-weak", []string{"w/" + tag}, false},
		{"changed-case", []string{changedCase}, false},
		{"wildcard-in-list", []string{`"other", *`}, false},
		{"wildcard-on-second-line", []string{`"other"`, "*"}, false},
		{"unquoted", []string{"word"}, false},
		{"empty", []string{""}, false},
	}
}

func RequireServedOpenAPIHeaders(t *testing.T, response *httptest.ResponseRecorder, coding string) {
	t.Helper()
	header := response.Header()
	wantTag := fmt.Sprintf(`"%x"`, sha256.Sum256(response.Body.Bytes()))
	if header.Get("Content-Type") != "application/json" || header.Get("Content-Encoding") != coding || header.Get("Cache-Control") != "max-age=300" || header.Get("ETag") != wantTag {
		t.Errorf("document headers = %v, want JSON, coding %q, max-age=300 and ETag %s", header, coding, wantTag)
	}
	vary := map[string]int{}
	for _, line := range header.Values("Vary") {
		for field := range strings.SplitSeq(line, ",") {
			vary[strings.ToLower(strings.TrimSpace(field))]++
		}
	}
	if vary["accept-encoding"] != 1 || vary["dispatch-trees"] == 0 {
		t.Errorf("Vary = %q, want Accept-Encoding once and Dispatch-Trees", header.Values("Vary"))
	}
}
