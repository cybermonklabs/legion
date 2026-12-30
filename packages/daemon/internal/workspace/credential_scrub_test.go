package workspace

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type echoesTheToken struct {
	word, token, listed string
	end                 error
}

func basicCredential(token string) string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
}

func gitRepeating(token string) string {
	return "fatal: unable to access 'https://x-access-token:" + token + "@github.com/acme/widgets/': The requested URL returned error: 502\n" +
		"remote: Authorization: Basic " + basicCredential(token)
}

func (r echoesTheToken) Timeout() time.Duration { return time.Minute }

func (r echoesTheToken) Run(_ context.Context, command Command) (Result, error) {
	switch {
	case slices.Contains(command.Argv, r.word):
		said := gitRepeating(r.token)
		if r.end != nil {
			return Result{ExitCode: -1, Stderr: said}, r.end
		}
		return Result{ExitCode: 128, Stderr: said}, nil
	case slices.Contains(command.Argv, "ls-remote"):
		return Result{Stdout: cmp.Or(r.listed, strings.Repeat("a", 40)+"\tHEAD\n")}, nil
	case slices.Contains(command.Argv, "get"):
		return Result{Stdout: "false\n"}, nil
	}
	return Result{}, nil
}

func requireCredentialScrubbed(t *testing.T, said, token string) {
	t.Helper()
	if strings.Contains(said, token) || strings.Contains(said, basicCredential(token)) {
		t.Errorf("the failure carries the credential: %s", said)
	}
	if !strings.Contains(said, "x-access-token:***@github.com") || !strings.Contains(said, "Authorization: Basic ***") {
		t.Errorf("the failure = %s, want what git said with both forms of the credential scrubbed", said)
	}
}

func TestARunUnderTheProvisioningCredentialReturnsItsTokenScrubbed(t *testing.T) {
	t.Parallel()
	const token = "ghs_provisioningTokenThatMustNotLeak"
	killed := exec.Command("sh", "-c", "kill -KILL $$").Run()
	for _, ending := range []struct {
		name string
		end  error
	}{{"exited 128", nil}, {"killed", killed}} {
		t.Run("the shared clone's fetch, "+ending.name, func(t *testing.T) {
			source, err := newProvisioningCredential(t.TempDir(), token)
			if err != nil {
				t.Fatal(err)
			}
			err = ensureFetchConfiguration(context.Background(), echoesTheToken{word: "fetch", token: token, end: ending.end}, t.TempDir(), source)
			requireCredentialScrubbed(t, fmt.Sprint(err), token)
		})
		t.Run("the clone from GitHub, "+ending.name, func(t *testing.T) {
			source, err := newProvisioningCredential(t.TempDir(), token)
			if err != nil {
				t.Fatal(err)
			}
			cloneDir := filepath.Join(t.TempDir(), "repos", "acme", "widgets")
			err = ensureRepoClone(context.Background(), echoesTheToken{word: "clone", token: token, end: ending.end}, clock.Real(), cloneDir, "https://github.com/acme/widgets", source)
			requireCredentialScrubbed(t, fmt.Sprint(err), token)
		})
		t.Run("the clone's format read, "+ending.name, func(t *testing.T) {
			source, err := newProvisioningCredential(t.TempDir(), token)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = source.remove() }()
			cloneDir := filepath.Join(t.TempDir(), "repos", "acme", "widgets")
			err = ensureRepoClone(t.Context(), echoesTheToken{word: "ls-remote", token: token, end: ending.end}, clock.Real(), cloneDir, "https://github.com/acme/widgets", source)
			requireCredentialScrubbed(t, fmt.Sprint(err), token)
		})
		t.Run("a fetch whose token was renewed, "+ending.name, func(t *testing.T) {
			file := tokenFile(t, token)
			var logged []string
			req := fetchRequest(t)
			req.Token, req.Log = tokenFrom(file), func(line string) { logged = append(logged, line) }
			req.Clock = &rewritingClock{testClock: newTestClock(), file: file, token: "ghs_renewed"}
			err := Fetch(t.Context(), echoesTheToken{word: "ls-remote", token: token, end: ending.end}, req)
			if ending.end == nil && len(logged) != len(fetchBackoff) {
				t.Errorf("the fetch logged %q, want a line for each of its %d retries", logged, len(fetchBackoff))
			}
			for _, said := range append(logged, fmt.Sprint(err)) {
				requireCredentialScrubbed(t, said, token)
			}
		})
		t.Run("a fetch from the git cache, "+ending.name, func(t *testing.T) {
			run := echoesTheToken{word: "fetch", token: token, end: ending.end}
			cache := GitCache{URL: "https://git-cache.example.test/acme/widgets"}
			err := fetchFromGitCache(t.Context(), run, cache, staticToken(token), t.TempDir(), time.Minute, nil, "+refs/heads/main:refs/heads/main")
			requireCredentialScrubbed(t, fmt.Sprint(err), token)
		})
	}
	t.Run("the clone's format read, refused for what it lists", func(t *testing.T) {
		source, err := newProvisioningCredential(t.TempDir(), token)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = source.remove() }()
		cloneDir := filepath.Join(t.TempDir(), "repos", "acme", "widgets")
		run := echoesTheToken{word: "clone", token: token, listed: token + " " + basicCredential(token) + "\tHEAD\n"}
		err = ensureRepoClone(t.Context(), run, clock.Real(), cloneDir, "https://github.com/acme/widgets", source)
		if err == nil || !strings.Contains(err.Error(), `listed HEAD at "*** ***", which is no whole commit id`) {
			t.Errorf("ensureRepoClone = %v, want the listing refused with both forms of the credential scrubbed", err)
		}
	})
	for _, tc := range []struct{ name, listed, refused string }{
		{"an id that is no commit id", token + " " + basicCredential(token) + "\tHEAD\n",
			`read GitHub's default branch of acme/widgets: git ls-remote listed HEAD at "*** ***", which is no whole commit id`},
		{"a HEAD outside the branches", "ref: refs/" + token + "/" + basicCredential(token) + "\tHEAD\n",
			`GitHub's HEAD of acme/widgets names "refs/***/***", not a branch`},
		{"a HEAD at a branch it does not list", "ref: refs/heads/" + token + "/" + basicCredential(token) + "\tHEAD\n",
			`GitHub's HEAD of acme/widgets names "refs/heads/***/***", not a branch`},
	} {
		t.Run("a listing of GitHub, refused for "+tc.name, func(t *testing.T) {
			source, err := newProvisioningCredential(t.TempDir(), token)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = source.remove() }()
			req := fetchRequest(t)
			run := echoesTheToken{word: "fetch", token: token, listed: tc.listed}
			_, err = issuePodDefaults(t.Context(), run, req, t.TempDir(), "main", newFetchCredential(source, staticToken(token)), req.Clock.Now().Add(req.bound()))
			if err == nil || err.Error() != tc.refused {
				t.Errorf("issuePodDefaults = %v, want %s", err, tc.refused)
			}
		})
	}
}

type taskCheckoutReply struct {
	Runner
	stderr string
}

func (r taskCheckoutReply) Run(context.Context, Command) (Result, error) {
	return Result{ExitCode: 255, Stderr: r.stderr}, nil
}

func TestATaskRestoreDistinguishesLazyOriginAuthFailureFromLocalCheckoutFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stderr  string
		outside bool
	}{
		{"promisor origin: exit status: 128; fatal: Authentication failed for 'https://github.com/acme/widgets/'", true},
		{"Error: Failed to update working copy paths\nCaused by: Permission denied (os error 13)", false},
	} {
		argv := []string{"jj", "sparse", "reset"}
		run := taskRestoreRunner{Runner: taskCheckoutReply{stderr: tc.stderr}}
		result, err := run.Run(t.Context(), Command{Argv: argv})
		_, err = checkedResult(argv, result, err)
		if err == nil || errors.Is(err, ErrOutsideVolume) != tc.outside {
			t.Errorf("checkout tried %q: error %v, want outside the volume = %t", tc.stderr, err, tc.outside)
		}
	}
}
