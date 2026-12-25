package agentedits_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/agentedits"
)

// The scanner `envoy-dispatch agent-edit-share` reads a day's access log with
// is held here to the lines a pod writes: every
// fixture of testdata/ was captured from production with the `gcloud logging read` command its
// README names, and cut there before it was written, since this repository is public.
//
// Each row below holds the scanner to one shape a line takes: an edit of the id route, an edit of
// the issue slug route, the same with no path, as the production file's cut leaves a slug route's
// line, an edit whose status is not 200, a `POST` of a route that is no edit route, a write that
// is no edit at all, a line whose `user_agent` the log quoted, and a line of another message.
// Each asserts the whole value the scanner answers, so a field it kept that it should not have
// fails the row; and every cut field's value carries the word `placeholder`, so a row also fails
// where a value of `caller`, `credential`, `host`, `address`, `peer` or `user_agent` reaches what
// the scanner keeps.
//
// This test imports the scanner directly. job.sh therefore runs it in its own package,
// rather than copying it into a comparison checkout without the scanner.
func TestAgentEditShareReadsTheAccessLogLines(t *testing.T) {
	t.Parallel()
	const (
		document  = "00000000-0000-4000-8000-000000000000"
		idRoute   = "/api/v1/artifacts/{id}/edits"
		slugRoute = "/api/v1/issues/{key}/artifacts/{slug}/edits"
	)
	for _, row := range []struct {
		fixture string
		want    agentedits.Line
	}{
		{
			fixture: "edit-id-route-200.txt",
			want: agentedits.Line{
				At: at(t, "2026-11-30T04:59:59.135Z"), Message: accesslog.Message, Method: "POST",
				Route: idRoute, Path: "/api/v1/artifacts/" + document + "/edits",
				CallerKind: accesslog.KindSession, Status: 200, ElapsedMS: 1403,
			},
		},
		{
			fixture: "edit-slug-route-200.txt",
			want: agentedits.Line{
				At: at(t, "2026-11-30T15:41:29.165Z"), Message: accesslog.Message, Method: "POST",
				Route: slugRoute, Path: "/api/v1/issues/ISSUE-1/artifacts/a-document/edits",
				CallerKind: accesslog.KindSession, Status: 200, ElapsedMS: 145,
			},
		},
		{
			fixture: "edit-slug-route-no-path.txt",
			want: agentedits.Line{
				At: at(t, "2026-11-30T15:41:29.165Z"), Message: accesslog.Message, Method: "POST",
				Route: slugRoute, CallerKind: accesslog.KindSession, Status: 200, ElapsedMS: 145,
			},
		},
		{
			// A line of a caller kind that is no agent session, which carries a quoted empty
			// caller and no credential field at all.
			fixture: "edit-not-200.txt",
			want: agentedits.Line{
				At: at(t, "2026-12-01T03:58:09.390Z"), Message: accesslog.Message, Method: "POST",
				Route: idRoute, Path: "/api/v1/artifacts/" + document + "/edits",
				CallerKind: accesslog.KindSharedToken, Status: 409, ElapsedMS: 5,
			},
		},
		{
			// The spaces and the escaped quote a quoted value carries: the scanner passes over
			// the whole of it, closing quote and all, and keeps the fields after it.
			fixture: "edit-quoted-user-agent.txt",
			want: agentedits.Line{
				At: at(t, "2026-12-01T03:59:57.002Z"), Message: accesslog.Message, Method: "POST",
				Route: idRoute, Path: "/api/v1/artifacts/" + document + "/edits",
				CallerKind: accesslog.KindSession, Status: 200, ElapsedMS: 1901,
			},
		},
		{
			fixture: "other-route-post.txt",
			want: agentedits.Line{
				At: at(t, "2026-12-01T03:59:58.363Z"), Message: accesslog.Message, Method: "POST",
				Route: "/api/v1/issues/{key}/comments", Path: "/api/v1/issues/ISSUE-1/comments",
				CallerKind: accesslog.KindSession, Status: 201, ElapsedMS: 724,
			},
		},
		{
			// A write that is no edit, of which the measurement keeps only the elapsed_ms, for
			// the guard on a write that ran longer than its server bound.
			fixture: "write-put.txt",
			want: agentedits.Line{
				At: at(t, "2026-11-30T04:59:55.844Z"), Message: accesslog.Message, Method: "PUT",
				Route: "/api/v1/me/documents/{id}/read", Path: "/api/v1/me/documents/" + document + "/read",
				CallerKind: accesslog.KindUser, Status: 200, ElapsedMS: 31,
			},
		},
		{
			// A line of another message, which the measurement counts and reads no field of.
			fixture: "other-message.txt",
			want: agentedits.Line{
				At: at(t, "2026-11-30T04:59:59.229Z"), Message: "dispatch outbox: sent batch",
			},
		},
	} {
		t.Run(row.fixture, func(t *testing.T) {
			t.Parallel()
			text := fixture(t, row.fixture)
			line, err := agentedits.Scan(text)
			if err != nil {
				t.Fatalf("the scanner refused the line: %v", err)
			}
			if !reflect.DeepEqual(line, row.want) {
				t.Errorf("the scanner read\n%+v\nwant\n%+v", line, row.want)
			}
			// The values of caller, credential, host, address, peer and user_agent each hold
			// the word below, so a field that reached the scanner's value shows here.
			for _, kept := range []string{line.Message, line.Method, line.Route, line.Path, line.CallerKind, line.WholeCauses} {
				if strings.Contains(kept, "placeholder") {
					t.Errorf("the scanner kept %q, which is a field it must pass over unread", kept)
				}
			}
			if line.Elapsed() != time.Duration(row.want.ElapsedMS)*time.Millisecond {
				t.Errorf("the line's elapsed is %v, want %d ms", line.Elapsed(), row.want.ElapsedMS)
			}
		})
	}

	// A read takes every line of its input in order, passes over a blank line, and refuses a
	// line it cannot read - one cut in the middle of a quoted value, as a collection cut
	// mid-line leaves it - naming that line's number and nothing of the line, which carries
	// callers and addresses.
	t.Run("a line cut in the middle of a quoted value", func(t *testing.T) {
		t.Parallel()
		first, second := fixture(t, "edit-id-route-200.txt"), fixture(t, "other-message.txt")
		var read []agentedits.Line
		if err := agentedits.Read(strings.NewReader(first+"\n\n"+second+"\n"), func(line agentedits.Line) {
			read = append(read, line)
		}); err != nil {
			t.Fatalf("read two lines with a blank line between them: %v", err)
		}
		if len(read) != 2 || read[0].Message != accesslog.Message || read[1].Message != "dispatch outbox: sent batch" {
			t.Fatalf("the read answered %d lines, want the two lines the blank line stands between: %+v", len(read), read)
		}

		// The third line is cut in the middle of its quoted user_agent, where a quoted value
		// holds a space and an escaped quote.
		quoted := fixture(t, "edit-quoted-user-agent.txt")
		cut, _, found := strings.Cut(quoted, `\"user agent`)
		if !found {
			t.Fatalf("the quoted-user-agent fixture holds no escaped quote to cut at:\n%s", quoted)
		}
		count := 0
		err := agentedits.Read(strings.NewReader(first+"\n"+second+"\n"+cut+"\n"), func(agentedits.Line) { count++ })
		if err == nil {
			t.Fatalf("the read took the cut line, want it refused; it read %d lines", count)
		}
		if count != 2 {
			t.Errorf("the read took %d lines before the cut one, want the two whole lines before it", count)
		}
		if !strings.Contains(err.Error(), "line 3") {
			t.Errorf("the refusal is %q, want it to name line 3, the cut line", err)
		}
		for _, held := range []string{"placeholder", "/api/v1/artifacts/", "caller", "user_agent", "session"} {
			if strings.Contains(err.Error(), held) {
				t.Errorf("the refusal %q holds %q, a part of the line: a refusal names its line's number alone", err, held)
			}
		}
	})
}

// fixture is the one line of a testdata file, without its newline.
func fixture(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	lines := strings.Split(strings.TrimRight(string(text), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("the fixture %s holds %d lines, want the one line it was captured as", name, len(lines))
	}
	return lines[0]
}

// at is a fixture's own time, as the line writes it.
func at(t *testing.T, stamp string) time.Time {
	t.Helper()
	when, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatalf("read the time %s: %v", stamp, err)
	}
	return when
}
