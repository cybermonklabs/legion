package leakguard

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func TestAGhReadsOutputTakesTheRESTReadsStandardErrorAndEndsOnceWithItsStatus(t *testing.T) {
	t.Parallel()
	const added = "* an invented line the answered environment asks for\n"
	headers := []string{"Content-Type: application/json; charset=utf-8", "X-Ratelimit-Remaining: 4999"}
	for _, tc := range []struct {
		name, status, body, stderr string
		exit                       int
		want                       Visibility
		fails                      string
	}{
		{name: "an answer", status: "HTTP/2.0 200 OK", body: "public\n", want: Public},
		{name: "a 404", status: "HTTP/2.0 404 Not Found", body: `{"message":"Not Found","status":"404"}`, stderr: "gh: Not Found (HTTP 404)\n", exit: 1,
			fails: "GitHub answers 404 for " + theRepo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			real := filepath.Join(t.TempDir(), "real-gh")
			script := "#!/bin/sh\n" + printsResponse(tc.status, headers, "") +
				"if [ -n \"${INVENTED_ADDS-}\" ]; then printf '%s' " + shQuote(added) + " >&2; fi\n" +
				"printf '%s' " + shQuote(tc.body) + "\n"
			if tc.stderr != "" {
				script += "printf '%s' " + shQuote(tc.stderr) + " >&2\n"
			}
			script += fmt.Sprintf("exit %d\n", tc.exit)
			if err := testexec.WriteFile(real, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			var fed bytes.Buffer
			var outputs int
			var ends []int
			read := func(answer GhReadChild) (Visibility, error) {
				return New(Options{
					RoleState: t.TempDir(),
					Env:       append(fixtureenv.Isolated(t.TempDir()), "XDG_STATE_HOME="+t.TempDir()),
					GhRead:    func(string, []string) (GhReadChild, error) { return answer, nil },
				}).Visibility(bound(t), theRepo)
			}
			path := "PATH=" + os.Getenv("PATH")
			plain, plainErr := read(GhReadChild{Program: real, Env: []string{path}})
			visibility, err := read(GhReadChild{
				Program: real,
				Env:     []string{path, "INVENTED_ADDS=1"},
				Output: func(stderr io.Writer) (io.Writer, func(int)) {
					outputs++
					return &fed, func(status int) {
						ends = append(ends, status)
						for line := range strings.Lines(fed.String()) {
							if line != added {
								_, _ = io.WriteString(stderr, line)
							}
						}
					}
				},
			})
			if visibility != plain || fmt.Sprint(err) != fmt.Sprint(plainErr) {
				t.Errorf("read %q, %v through Output; want what the read answers with none, %q, %v", visibility, err, plain, plainErr)
			}
			if plain != tc.want || (tc.fails == "") != (plainErr == nil) || (plainErr != nil && !strings.Contains(plainErr.Error(), tc.fails)) {
				t.Errorf("the read with no Output answered %q, %v; want %q and an error saying %q where one is named", plain, plainErr, tc.want, tc.fails)
			}
			if got, want := fed.String(), added+tc.stderr; got != want {
				t.Errorf("gh wrote through Output's writer\n%q\nwant its standard error alone, in the order it wrote it\n%q", got, want)
			}
			if outputs != 1 {
				t.Errorf("Output was called %d times, want once, for the REST read", outputs)
			}
			if want := []int{tc.exit}; !slices.Equal(ends, want) {
				t.Errorf("the end Output answered was called with %v, want once with gh's exit status, %v", ends, want)
			}
		})
	}
}
