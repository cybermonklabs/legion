package leakguard

import (
	"os"
	"path/filepath"
	"testing"
)

// readForkCapture reads a response verbatim. The curl stand-in prints those bytes, including CRLF.
func readForkCapture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "fork-read", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestReadRepositoryAnswerReadsEachCapture checks the fields and errors the credential helper's
// fork read relies on. In the fork-of-a-fork capture, the parent and source differ, so the test
// catches a swapped field.
func TestReadRepositoryAnswerReadsEachCapture(t *testing.T) {
	const forkSlug = "outside-author/sample-project"
	const missingSlug = "outside-author/no-such-repository"
	const rootSlug = "acme/sample-project"
	// The public source stays the same even when the direct parent is not public or is missing.
	source := RepositoryUpstream{FullName: rootSlug, Visibility: Public}
	for _, tc := range []struct {
		file, slug string
		fullName   string
		fork       bool
		parent     RepositoryUpstream
		source     RepositoryUpstream
		wantErr    string
	}{
		{
			file: "fork-of-a-served-repository.http", slug: forkSlug,
			fullName: forkSlug, fork: true, parent: source, source: source,
		},
		{
			file: "fork-of-a-fork.http", slug: forkSlug,
			fullName: forkSlug, fork: true, source: source,
			parent: RepositoryUpstream{FullName: "outside-org/sample-project", Visibility: Public},
		},
		{
			file: "not-a-fork.http", slug: "outside-org/sample-library",
			fullName: "Outside-Org/sample-library",
		},
		{
			file: "not-found.http", slug: missingSlug,
			wantErr: "GitHub answered the read of " + missingSlug + " with the status 404 (Not Found)",
		},
		{
			file: "moved.http", slug: "sjawhar/legion",
			wantErr: "GitHub answered the read of sjawhar/legion with the status 301 (Moved Permanently), pointing at https://api.github.com/repositories/1146927990, a redirect that is not followed",
		},
		{
			file: "bad-credentials.http", slug: forkSlug,
			wantErr: "GitHub answered the read of " + forkSlug + " with the status 401 (Bad credentials)",
		},
		{
			file: "core-limit-spent.http", slug: missingSlug,
			wantErr: "GitHub refused the read of " + missingSlug + ": the installation's rate limit is spent until 2026-11-14T06:00:00Z UTC",
		},
		{
			file: "secondary-limit.http", slug: missingSlug,
			wantErr: "GitHub refused the read of " + missingSlug + ": GitHub's secondary rate limit refused the read and asks for a wait of 60 s",
		},
		{
			file: "fork-of-a-private-parent.http", slug: forkSlug,
			fullName: forkSlug, fork: true, source: source,
			parent: RepositoryUpstream{FullName: rootSlug, Visibility: Private},
		},
		{
			file: "fork-of-an-internal-parent.http", slug: forkSlug,
			fullName: forkSlug, fork: true, source: source,
			parent: RepositoryUpstream{FullName: rootSlug, Visibility: Internal},
		},
		{
			file: "fork-with-no-parent.http", slug: forkSlug,
			fullName: forkSlug, fork: true, source: source,
		},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data := readForkCapture(t, tc.file)
			got, err := ReadRepositoryAnswer(CurlResponse{Exit: 0, Stdout: string(data)}, tc.slug)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("ReadRepositoryAnswer(%s) error = %v, want %q", tc.slug, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.FullName != tc.fullName || got.Parent != tc.parent || got.Source != tc.source {
				t.Errorf("ReadRepositoryAnswer(%s) name/parent/source = %q/%+v/%+v, want %q/%+v/%+v",
					tc.slug, got.FullName, got.Parent, got.Source, tc.fullName, tc.parent, tc.source)
			}
			if got.Fork == nil {
				t.Fatalf("ReadRepositoryAnswer(%s) fork = nil, want %t", tc.slug, tc.fork)
			}
			if *got.Fork != tc.fork {
				t.Errorf("ReadRepositoryAnswer(%s) fork = %t, want %t", tc.slug, *got.Fork, tc.fork)
			}
		})
	}
}

// TestReadRepositoryAnswerRejectsFailuresInOrder checks that a later problem in the response
// cannot replace the earlier failure the caller needs to report.
func TestReadRepositoryAnswerRejectsFailuresInOrder(t *testing.T) {
	const slug = "outside-author/sample-project"
	for _, tc := range []struct {
		name     string
		response CurlResponse
		want     string
	}{
		{
			name:     "curl got no answer",
			response: CurlResponse{Exit: 7, Stderr: "curl: (7) Failed to connect\n"},
			want:     "the read of " + slug + " failed: curl could not reach GitHub: exit 7: curl: (7) Failed to connect",
		},
		{
			name: "curl failed after an answer",
			response: CurlResponse{Exit: 28, Stdout: "HTTP/2 403\r\nRetry-After: 60\r\n\r\n",
				Stderr: "curl: (28) Operation timed out\n"},
			want: "curl's read of " + slug + " exited 28: curl: (28) Operation timed out",
		},
		{
			name:     "no status line",
			response: CurlResponse{Stdout: "not an HTTP response"},
			want:     "curl printed no status line for the read of " + slug,
		},
		{
			name:     "a non-200 with a body that is not JSON",
			response: CurlResponse{Stdout: "HTTP/2 502\r\n\r\n<bad gateway>"},
			want:     "GitHub answered the read of " + slug + " with the status 502",
		},
		{
			name:     "a 200 with a body that is not JSON",
			response: CurlResponse{Stdout: "HTTP/2 200\r\n\r\n<not JSON>"},
			want:     "GitHub's answer for " + slug + " is not JSON of one repository: invalid character '<' looking for beginning of value",
		},
		{
			name:     "an answer for another repository",
			response: CurlResponse{Stdout: "HTTP/2 200\r\n\r\n" + `{"full_name":"outside-author/other-project","fork":true}`},
			want:     "GitHub answered the read of " + slug + " with another repository, \"outside-author/other-project\"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadRepositoryAnswer(tc.response, slug)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("ReadRepositoryAnswer(%s) error = %v, want %q", slug, err, tc.want)
			}
		})
	}
}

// TestReadRepositoryAnswerLeavesAnOmittedForkFieldNil checks that the parser lets the caller
// distinguish a missing field from an explicit false, rather than deciding whether to accept it.
func TestReadRepositoryAnswerLeavesAnOmittedForkFieldNil(t *testing.T) {
	const slug = "outside-author/sample-project"
	response := CurlResponse{Stdout: "HTTP/2 200\r\n\r\n" + `{"full_name":"outside-author/sample-project"}`}
	got, err := ReadRepositoryAnswer(response, slug)
	if err != nil || got.FullName != slug || got.Fork != nil {
		t.Fatalf("ReadRepositoryAnswer(%s) = %+v, %v, want the repository name and no fork field", slug, got, err)
	}
}
