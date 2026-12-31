package githubrate

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

// cutBody gives its bytes and then fails, as a body the connection broke off does.
type cutBody struct{ io.Reader }

func (b *cutBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (*cutBody) Close() error { return nil }

const (
	ruleSecondary  = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	rulePrimary    = `{"message":"API rate limit exceeded for installation ID 7.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`
	rulePermission = `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest"}`
	ruleTooMany    = `{"message":"Resource not accessible by integration","errors":[{"message":"Too Many Requests"}]}`
	ruleTyped      = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`
)

// TestTheRefusalRuleReadsEachAnswer holds the rule every classifier of GitHub's answers keeps
// (ReadAnswer): whether an answer is a refusal, of which kind, and whether the body the rule needed
// was read whole (gap), for each branch of the rule, and that the body passes on unchanged.
func TestTheRefusalRuleReadsEachAnswer(t *testing.T) {
	t.Parallel()
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write([]byte(ruleSecondary))
	_ = writer.Close()
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}}
	waited := http.Header{"Retry-After": {"60"}, "X-Ratelimit-Remaining": {"4000"}}
	left := http.Header{"X-Ratelimit-Remaining": {"4000"}}
	padded := `{"message":"You have exceeded a secondary rate limit.","documentation_url":"` + strings.Repeat("a", limitPeek) + `"}`
	longData := `{"data":{"viewer":{"login":"` + strings.Repeat("a", 3*limitPeek) + `"}},"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`
	for _, row := range []struct {
		name    string
		status  int
		header  http.Header
		body    string
		cut     bool
		graphQL bool
		class   string
		gap     bool
	}{
		{"a 429 with no header and no documented message", http.StatusTooManyRequests, http.Header{}, `{"message":"slow down"}`, false, false, "unclassified", false},
		{"a 429 with no body", http.StatusTooManyRequests, http.Header{}, "", false, false, "unclassified", false},
		{"a 429 with Retry-After", http.StatusTooManyRequests, http.Header{"Retry-After": {"30"}}, "", false, false, "secondary", false},
		{"a 429 with no request remaining whose body names the secondary limit", http.StatusTooManyRequests, http.Header{"X-Ratelimit-Remaining": {"0"}, "Retry-After": {"30"}}, ruleSecondary, false, false, "primary", false},
		{"a 403 with no request remaining", http.StatusForbidden, spent, rulePrimary, false, false, "primary", false},
		{"a headerless 403 naming the installation's limit", http.StatusForbidden, http.Header{}, rulePrimary, false, false, "primary", false},
		{"a headerless 403 naming the limit as already exceeded", http.StatusForbidden, http.Header{}, `{"message":"API rate limit already exceeded for user ID 3."}`, false, false, "primary", false},
		{"a headerless 403 naming the secondary limit", http.StatusForbidden, http.Header{}, ruleSecondary, false, false, "secondary", false},
		{"a 403 naming abuse detection", http.StatusForbidden, left, `{"message":"You have triggered an abuse detection mechanism. Please wait a few minutes before you try again."}`, false, false, "secondary", false},
		{"a 403 with Retry-After naming the installation's limit", http.StatusForbidden, waited, rulePrimary, false, false, "secondary", false},
		{"a permission's 403 with no request remaining", http.StatusForbidden, spent, rulePermission, false, false, "", false},
		{"a permission's 403 with Retry-After", http.StatusForbidden, waited, rulePermission, false, false, "", false},
		{"an admin-rights 403 with no request remaining", http.StatusForbidden, spent, `{"message":"Must have admin rights to Repository."}`, false, false, "", false},
		{"a permission's 403 that quotes a limit's name", http.StatusForbidden, spent, `{"message":"Resource not accessible by integration for 'secondary rate limit'."}`, false, false, "", false},
		{"a headerless permission's 403", http.StatusForbidden, http.Header{}, rulePermission, false, false, "", false},
		{"a headerless permission's 403 whose errors name no limit", http.StatusForbidden, http.Header{}, `{"message":"Resource not accessible by integration","errors":[{"message":"Not Found"}]}`, false, false, "", false},
		{"a headerless permission's 403 whose errors say Too Many Requests", http.StatusForbidden, http.Header{}, ruleTooMany, false, false, "unclassified", false},
		{"a permission's 403 whose errors say Too Many Requests, with no request remaining", http.StatusForbidden, spent, ruleTooMany, false, false, "primary", false},
		{"a permission's 403 whose errors say Too Many Requests, with Retry-After", http.StatusForbidden, waited, ruleTooMany, false, false, "secondary", false},
		{"an admin-rights 403 whose errors say too many requests in another case", http.StatusForbidden, http.Header{}, `{"message":"Must have admin rights to Repository.","errors":[{"message":"429 too many requests"}]}`, false, false, "unclassified", false},
		{"a headerless permission's 403 whose errors are strings, one saying Too Many Requests", http.StatusForbidden, http.Header{}, `{"message":"Resource not accessible by integration","errors":["Validation Failed","Too Many Requests"]}`, false, false, "unclassified", false},
		{"a headerless permission's 403 whose errors say Too Many Requests after an entry of no known form", http.StatusForbidden, http.Header{}, `{"message":"Resource not accessible by integration","errors":[{"message":429},{"message":"Too Many Requests"}]}`, false, false, "unclassified", false},
		{"a headerless permission's 403 whose errors are strings naming no limit", http.StatusForbidden, http.Header{}, `{"message":"Resource not accessible by integration","errors":["Not Found"]}`, false, false, "", false},
		{"a headerless permission's 403 whose errors are strings naming the installation's limit", http.StatusForbidden, http.Header{}, `{"message":"Resource not accessible by integration","errors":["API rate limit exceeded for installation ID 7."]}`, false, false, "primary", false},
		{"a permission's 403 whose own message quotes Too Many Requests", http.StatusForbidden, http.Header{}, `{"message":"Resource not accessible by integration for 'Too Many Requests'."}`, false, false, "", false},
		{"a 403 of an undocumented message with requests remaining", http.StatusForbidden, left, `{"message":"Repository access blocked"}`, false, false, "unclassified", false},
		{"a 403 of an undocumented message with no request remaining", http.StatusForbidden, spent, `{"message":"Repository access blocked"}`, false, false, "primary", false},
		{"a headerless 403 of an undocumented message whose errors hold a permission message", http.StatusForbidden, http.Header{}, `{"message":"Repository access blocked","errors":[{"message":"Resource not accessible by integration"}]}`, false, false, "unclassified", false},
		{"a headerless 403 of an undocumented message whose string errors hold a permission message", http.StatusForbidden, http.Header{}, `{"message":"Repository access blocked","errors":["Must have admin rights to Repository."]}`, false, false, "unclassified", false},
		{"a headerless 403 of no message whose errors hold a permission message", http.StatusForbidden, http.Header{}, `{"errors":[{"message":"Resource not accessible by integration"}]}`, false, false, "unclassified", false},
		{"a 403 whose body is no JSON", http.StatusForbidden, http.Header{}, "<html>busy</html>", false, false, "unclassified", false},
		{"a 403 whose body was cut off", http.StatusForbidden, http.Header{}, ruleSecondary[:30], true, false, "unclassified", true},
		{"a permission's 403 whose body was cut off, with no request remaining", http.StatusForbidden, spent, rulePermission[:20], true, false, "primary", true},
		{"a 403 whose secondary message is past the inspection limit", http.StatusForbidden, http.Header{}, padded, false, false, "unclassified", true},
		{"a 403 with Retry-After whose message is past the inspection limit", http.StatusForbidden, waited, padded, false, false, "secondary", true},
		{"a gzipped 403 naming the secondary limit", http.StatusForbidden, http.Header{"Content-Encoding": {"gzip"}}, zipped.String(), false, false, "secondary", false},
		{"a 403 of an encoding the reader does not read", http.StatusForbidden, http.Header{"Content-Encoding": {"br"}}, "\x1b\x00", false, false, "unclassified", true},
		{"a query's 200 typed RATE_LIMITED with no header", http.StatusOK, http.Header{}, ruleTyped, false, true, "primary", false},
		{"a query's 200 typed RATE_LIMITED naming the secondary limit", http.StatusOK, http.Header{}, `{"errors":[{"type":"RATE_LIMITED","message":"You have exceeded a secondary rate limit."}]}`, false, true, "secondary", false},
		{"a query's 200 typed RATE_LIMITED naming no limit", http.StatusOK, http.Header{}, `{"errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`, false, true, "unclassified", false},
		{"a query's 200 typed RATE_LIMITED with Retry-After", http.StatusOK, http.Header{"Retry-After": {"60"}}, ruleTyped, false, true, "secondary", false},
		{"a query's 200 typed RATE_LIMITED past the inspection limit", http.StatusOK, http.Header{}, longData, false, true, "primary", false},
		{"a query's 200 typed RATE_LIMITED cut off", http.StatusOK, http.Header{}, ruleTyped[:40], true, true, "", true},
		{"a query's 200 that spends the last point", http.StatusOK, spent, `{"data":{"viewer":{"login":"RATE_LIMITED"}}}`, false, true, "", false},
		{"a query's 200 with another error", http.StatusOK, spent, `{"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository"}]}`, false, true, "", false},
		{"a query's 200 whose errors say Too Many Requests", http.StatusOK, spent, `{"errors":[{"message":"Too Many Requests"}]}`, false, true, "", false},
		{"a REST 200 holding the words", http.StatusOK, spent, ruleTyped, false, false, "", false},
		{"a 404", http.StatusNotFound, spent, rulePrimary, false, false, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var body io.ReadCloser = io.NopCloser(strings.NewReader(row.body))
			if row.cut {
				body = &cutBody{strings.NewReader(row.body)}
			}
			passed, reading := ReadAnswer(row.status, row.header, body, row.graphQL)
			got, err := io.ReadAll(passed)
			if string(got) != row.body || (err != nil) != row.cut {
				t.Fatalf("the body passed on as %d bytes (error %v); want the %d bytes GitHub sent", len(got), err, len(row.body))
			}
			_ = passed.Close()
			if class, gap := reading.Class(); class != row.class || gap != row.gap {
				t.Errorf("Class() = %q, gap %t; want %q, gap %t", class, gap, row.class, row.gap)
			}
		})
	}
}

// TestAnAnswerNotYetReadIsClassedByItsHeadersAsAGap: before its body has been read to its end or
// closed, a 403 is classed by its headers alone and named a gap; once read, by its body too.
func TestAnAnswerNotYetReadIsClassedByItsHeadersAsAGap(t *testing.T) {
	t.Parallel()
	passed, reading := ReadAnswer(http.StatusForbidden, http.Header{}, io.NopCloser(strings.NewReader(ruleSecondary)), false)
	if class, gap := reading.Class(); class != "unclassified" || !gap {
		t.Errorf("before the body was read, Class() = %q, gap %t; want unclassified, gap true", class, gap)
	}
	if _, err := io.Copy(io.Discard, passed); err != nil {
		t.Fatal(err)
	}
	if class, gap := reading.Class(); class != "secondary" || gap {
		t.Errorf("once the body was read, Class() = %q, gap %t; want secondary, gap false", class, gap)
	}
	var none *AnswerReading
	if class, gap := none.Class(); class != "" || gap {
		t.Errorf("a nil reading's Class() = %q, gap %t; want none", class, gap)
	}
	closed, reading := ReadAnswer(http.StatusForbidden, http.Header{"Retry-After": {"5"}}, io.NopCloser(strings.NewReader(ruleSecondary)), false)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if class, gap := reading.Class(); class != "secondary" || !gap {
		t.Errorf("a body closed unread: Class() = %q, gap %t; want secondary from Retry-After, gap true", class, gap)
	}
}
