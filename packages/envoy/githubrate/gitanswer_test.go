package githubrate

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TestGitsHostRefusesForARateOnlyOnItsRateEvidence holds ReadGitAnswer, the rule read on an answer
// of github.com, the host git fetches and pushes over: a 403 is a rate refusal only where its
// headers or a documented message of its body, in GitHub's JSON or as a line of its text, name a
// limit; one of a documented non-rate message is none whatever its headers say; one that names no
// limit has no class; and every other answer's body passes on unread. Each body passes on unchanged.
func TestGitsHostRefusesForARateOnlyOnItsRateEvidence(t *testing.T) {
	t.Parallel()
	const secondaryText = "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.\n"
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write([]byte(secondaryText))
	_ = writer.Close()
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}}
	waited := http.Header{"Retry-After": {"60"}}
	padded := secondaryText + strings.Repeat("a", limitPeek)
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		body   string
		cut    bool
		class  string
		gap    bool
	}{
		{"a 403 with no request remaining", http.StatusForbidden, spent, "Repository access blocked\n", false, "primary", false},
		{"a 403 with Retry-After", http.StatusForbidden, waited, "Repository access blocked\n", false, "secondary", false},
		{"a 403 with Retry-After whose text names the installation's limit", http.StatusForbidden, waited, "API rate limit exceeded for installation ID 7.\n", false, "secondary", false},
		{"a headerless 403 whose text names the installation's limit", http.StatusForbidden, http.Header{}, "API rate limit exceeded for installation ID 7.\n", false, "primary", false},
		{"a headerless 403 whose text names the limit as already exceeded", http.StatusForbidden, http.Header{}, "API rate limit already exceeded for user ID 3.", false, "primary", false},
		{"a headerless 403 whose text names the secondary limit on a later line", http.StatusForbidden, http.Header{}, "error: refused\r\n  " + secondaryText, false, "secondary", false},
		{"a headerless 403 whose text names abuse detection", http.StatusForbidden, http.Header{}, "You have triggered an abuse detection mechanism.\n", false, "secondary", false},
		{"a headerless 403 whose JSON names the secondary limit", http.StatusForbidden, http.Header{}, ruleSecondary, false, "secondary", false},
		{"a gzipped headerless 403 naming the secondary limit", http.StatusForbidden, http.Header{"Content-Encoding": {"gzip"}}, zipped.String(), false, "secondary", false},
		{"a headerless 403 whose text names a limit only after words of its own", http.StatusForbidden, http.Header{}, "fatal: API rate limit exceeded\n", false, "", false},
		{"a permission's 403 in text with no request remaining", http.StatusForbidden, spent, "Resource not accessible by integration\n", false, "", false},
		{"a permission's 403 in JSON with Retry-After", http.StatusForbidden, waited, rulePermission, false, "", false},
		{"a permission's 403 whose other line names a limit", http.StatusForbidden, http.Header{}, "Resource not accessible by integration\nAPI rate limit exceeded for installation ID 7.\n", false, "primary", false},
		{"a headerless 403 of git's own permission text", http.StatusForbidden, http.Header{}, "Permission to zed/widget.git denied to app[bot].\n", false, "", false},
		{"a headerless 403 with no body", http.StatusForbidden, http.Header{}, "", false, "", false},
		{"a headerless 403 whose body was cut off", http.StatusForbidden, http.Header{}, secondaryText[:30], true, "", true},
		{"a 403 with Retry-After whose body was cut off", http.StatusForbidden, waited, secondaryText[:30], true, "secondary", true},
		{"a headerless 403 whose message is past the inspection limit", http.StatusForbidden, http.Header{}, padded, false, "", true},
		{"a 403 of an encoding the reader does not read", http.StatusForbidden, http.Header{"Content-Encoding": {"br"}}, "\x1b\x00", false, "", true},
		{"a 429 with Retry-After", http.StatusTooManyRequests, waited, secondaryText, false, "", false},
		{"a 200's pack", http.StatusOK, spent, "0008NAK\n", false, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var body io.ReadCloser = io.NopCloser(strings.NewReader(row.body))
			if row.cut {
				body = &cutBody{strings.NewReader(row.body)}
			}
			passed, reading := ReadGitAnswer(row.status, row.header, body)
			got, err := io.ReadAll(passed)
			if string(got) != row.body || (err != nil) != row.cut {
				t.Fatalf("the body passed on as %d bytes (error %v); want the %d bytes github.com sent", len(got), err, len(row.body))
			}
			_ = passed.Close()
			if class, gap := reading.Class(); class != row.class || gap != row.gap {
				t.Errorf("Class() = %q, gap %t; want %q, gap %t", class, gap, row.class, row.gap)
			}
		})
	}
}

// TestAGitAnswerWithNoBodyIsClassedByItsHeaders: a 403 of github.com with no body, as a HEAD of
// git's ref advertisement gets, is read whole: classed by its headers alone, with no class where
// they name no limit, and no gap.
func TestAGitAnswerWithNoBodyIsClassedByItsHeaders(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		header http.Header
		body   io.ReadCloser
		class  string
	}{
		{"no request remaining", http.Header{"X-Ratelimit-Remaining": {"0"}}, http.NoBody, "primary"},
		{"Retry-After and a nil body", http.Header{"Retry-After": {"60"}}, nil, "secondary"},
		{"no rate header", http.Header{}, http.NoBody, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			passed, reading := ReadGitAnswer(http.StatusForbidden, row.header, row.body)
			if passed != row.body {
				t.Fatalf("the body passed on as %#v; want %#v, untouched", passed, row.body)
			}
			if class, gap := reading.Class(); class != row.class || gap {
				t.Errorf("Class() = %q, gap %t; want %q, gap false", class, gap, row.class)
			}
		})
	}
}

// TestAGitAnswerNotYetReadIsClassedByItsHeadersAsAGap: before its body has been read to its end or
// closed, a 403 of github.com is classed by its headers alone, with no class where they name no
// limit, and named a gap; once read, by its body too.
func TestAGitAnswerNotYetReadIsClassedByItsHeadersAsAGap(t *testing.T) {
	t.Parallel()
	const secondaryText = "You have exceeded a secondary rate limit.\n"
	passed, reading := ReadGitAnswer(http.StatusForbidden, http.Header{}, io.NopCloser(strings.NewReader(secondaryText)))
	if class, gap := reading.Class(); class != "" || !gap {
		t.Errorf("before the body was read, Class() = %q, gap %t; want no class, gap true", class, gap)
	}
	if _, err := io.Copy(io.Discard, passed); err != nil {
		t.Fatal(err)
	}
	if class, gap := reading.Class(); class != "secondary" || gap {
		t.Errorf("once the body was read, Class() = %q, gap %t; want secondary, gap false", class, gap)
	}
	closed, reading := ReadGitAnswer(http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, io.NopCloser(strings.NewReader(secondaryText)))
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if class, gap := reading.Class(); class != "primary" || !gap {
		t.Errorf("a body closed unread: Class() = %q, gap %t; want primary from X-RateLimit-Remaining 0, gap true", class, gap)
	}
}
