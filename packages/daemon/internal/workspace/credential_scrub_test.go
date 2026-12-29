package workspace

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

type echoesTheToken struct {
	words []string
	token string
	end   error
}

func (r echoesTheToken) Timeout() time.Duration { return time.Minute }

func (r echoesTheToken) Run(_ context.Context, command Command) (Result, error) {
	switch {
	case slices.ContainsFunc(r.words, func(word string) bool { return slices.Contains(command.Argv, word) }):
		said := "fatal: unable to access 'https://x-access-token:" + r.token + "@github.com/acme/widgets/': The requested URL returned error: 502"
		if r.end != nil {
			return Result{ExitCode: -1, Stderr: said}, r.end
		}
		return Result{ExitCode: 128, Stderr: said}, nil
	case slices.Contains(command.Argv, "get"):
		return Result{Stdout: "false\n"}, nil
	}
	return Result{}, nil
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
			err = ensureFetchConfiguration(context.Background(), echoesTheToken{words: []string{"fetch"}, token: token, end: ending.end}, t.TempDir(), source)
			if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "x-access-token:***@github.com") {
				t.Errorf("ensureFetchConfiguration = %v, want the failure with its token scrubbed", err)
			}
		})
		t.Run("the clone from GitHub, "+ending.name, func(t *testing.T) {
			source, err := newProvisioningCredential(t.TempDir(), token)
			if err != nil {
				t.Fatal(err)
			}
			cloneDir := filepath.Join(t.TempDir(), "repos", "acme", "widgets")
			err = ensureRepoClone(context.Background(), echoesTheToken{words: []string{"clone"}, token: token, end: ending.end}, clock.Real(), cloneDir, "https://github.com/acme/widgets", source)
			if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "x-access-token:***@github.com") {
				t.Errorf("ensureRepoClone = %v, want the failure with its token scrubbed", err)
			}
		})
		t.Run("the clone from GitHub and the format read after it, "+ending.name, func(t *testing.T) {
			source, err := newProvisioningCredential(t.TempDir(), token)
			if err != nil {
				t.Fatal(err)
			}
			cloneDir := filepath.Join(t.TempDir(), "repos", "acme", "widgets")
			err = ensureRepoClone(context.Background(), echoesTheToken{words: []string{"clone", "ls-remote"}, token: token, end: ending.end}, clock.Real(), cloneDir, "https://github.com/acme/widgets", source)
			if err == nil || strings.Contains(err.Error(), token) || strings.Count(err.Error(), "x-access-token:***@github.com") != 2 ||
				!strings.Contains(err.Error(), "jj git clone https://github.com/acme/widgets") || !strings.Contains(err.Error(), "ls-remote --symref https://github.com/acme/widgets") {
				t.Errorf("ensureRepoClone = %v, want the clone's failure and the read's, each with its token scrubbed", err)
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
