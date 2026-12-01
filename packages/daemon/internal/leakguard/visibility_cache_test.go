package leakguard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

type visibilityTestClock struct {
	now   time.Time
	waits []time.Duration
}

func (c *visibilityTestClock) Now() time.Time { return c.now }

func (c *visibilityTestClock) Sleep(ctx context.Context, wait time.Duration) error {
	c.waits = append(c.waits, wait)
	c.now = c.now.Add(wait)
	return ctx.Err()
}

// Kept answers can only make a guard scan more, never let it skip a scan. A cache entry outside
// the guard's owned, private directory or anything other than public is therefore a cache miss.
func TestKeptVisibilityRejectsUntrustedEntries(t *testing.T) {
	const slug = "invented-org/invented-repo"
	writeEntry := func(t *testing.T, path string, visibility Visibility) {
		t.Helper()
		encoded, err := json.Marshal(visibilityCacheEntry{Visibility: visibility})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, prepare := range map[string]func(*testing.T, string, string){
		"symlinked file": func(t *testing.T, path, dir string) {
			target := filepath.Join(t.TempDir(), "entry")
			writeEntry(t, target, Public)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		},
		// The link's target is a private directory of this user holding a public entry, so the
		// link alone makes the entry untrusted. Every t.TempDir is made 0777 less the umask, and one
		// that others can read would be refused for its mode whatever the link.
		"symlinked directory": func(t *testing.T, path, dir string) {
			target := t.TempDir()
			if err := os.Chmod(target, 0o700); err != nil {
				t.Fatal(err)
			}
			writeEntry(t, filepath.Join(target, filepath.Base(path)), Public)
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dir); err != nil {
				t.Fatal(err)
			}
		},
		"group-writable directory": func(t *testing.T, path, dir string) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, 0o770); err != nil {
				t.Fatal(err)
			}
			writeEntry(t, path, Public)
		},
		"private entry": func(t *testing.T, path, dir string) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(struct {
				Visibility Visibility `json:"visibility"`
				CachedAt   time.Time  `json:"cached_at"`
			}{Visibility: Private, CachedAt: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		// A FIFO where the guard's state directory or its entry should be is no state: the read
		// refuses it at once, where an open that waits for a writer would hang every push.
		"fifo in place of the directory": func(t *testing.T, _, dir string) {
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(dir, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"fifo in place of the entry": func(t *testing.T, path, dir string) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), "XDG_STATE_HOME="+state)})
			path := guard.visibilityCachePath(slug)
			prepare(t, path, filepath.Dir(path))
			var visibility Visibility
			var ok bool
			answered(t, "the kept visibility read", func() { visibility, ok = guard.keptVisibility(slug) })
			if ok {
				t.Errorf("kept visibility = %q, true; want cache miss", visibility)
			}
		})
	}
}

// boundPastAWait is a test's bound with room for the guard's wait for a near reset of at most
// rateLimitWaitBound and the reads after it, which the guard waits only where the caller's bound
// leaves (waitFits). The test clock's wait itself takes no time.
func boundPastAWait(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), rateLimitWaitBound+lsRemoteBound+time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// A rate limit reset close enough to the call's bound is waited out once, then the visibility is
// read again rather than treating an unchecked call as safe.
func TestVisibilityRetriesRateLimitAtNearReset(t *testing.T) {
	clock := &visibilityTestClock{now: time.Date(2026, 11, 14, 5, 0, 0, 0, time.UTC)}
	reset := clock.Now().Add(time.Minute)
	var reads int
	visibility, err := New(Options{
		Clock: clock,
		Env:   append(fixtureenv.Isolated(t.TempDir()), "XDG_STATE_HOME="+t.TempDir()),
		Visibility: func(context.Context, string) (Visibility, error) {
			reads++
			if reads == 1 {
				return "", &rateLimitError{reset: reset}
			}
			return Public, nil
		},
	}).Visibility(boundPastAWait(t), "invented-org/invented-repo")
	if err != nil || visibility != Public {
		t.Fatalf("read visibility = %q, %v; want public after the reset", visibility, err)
	}
	if reads != 2 {
		t.Errorf("the visibility was read %d times, want the failed read and one retry", reads)
	}
	if want := []time.Duration{time.Minute}; !slices.Equal(clock.waits, want) {
		t.Errorf("the waits are %v, want %v", clock.waits, want)
	}
}

// A near reset whose retried read is still refused for the spent limit is not waited out again:
// the guard reads the visibility through GraphQL, and only where GraphQL's own limit is spent
// through git's ls-remote. The call waits once, makes the REST read twice and the GraphQL read
// once. GraphQL's answer stands, as does ls-remote's, and where ls-remote cannot answer either,
// the refusal names the reset of the retried read, the latest GitHub gave, rather than the one
// already waited out.
func TestVisibilityReadsWithoutRESTWhenTheRetryIsStillLimited(t *testing.T) {
	for _, tc := range []struct {
		name string
		// graphql is what the stand-in gh's GraphQL read does, given the file it records its call
		// in; git is what the stand-in git does after it records its call, gitRuns how many times
		// it runs, and want the answer of the call, empty where the call is refused.
		graphql func(record string) string
		git     string
		gitRuns int
		want    Visibility
	}{
		{
			name:    "GraphQL answers",
			graphql: func(record string) string { return graphQLAnswers(record, "PRIVATE") },
			git:     answersTheRefs,
			want:    Private,
		},
		{name: "GraphQL is rate-limited and ls-remote answers", graphql: graphQLRateLimited, git: answersTheRefs, gitRuns: 1, want: Public},
		{name: "GraphQL is rate-limited and ls-remote fails", graphql: graphQLRateLimited, git: cannotConnect, gitRuns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &visibilityTestClock{now: time.Date(2026, 11, 14, 5, 0, 0, 0, time.UTC)}
			first := clock.Now().Add(time.Minute)
			latest := first.Add(time.Hour)
			bin, records := t.TempDir(), t.TempDir()
			graphql, record := filepath.Join(records, "graphql"), filepath.Join(records, "git")
			writeProgram(t, bin, "gh", tc.graphql(graphql))
			writeProgram(t, bin, "git", recordsItsCall(record)+tc.git)
			var reads int
			visibility, err := New(Options{
				Clock: clock,
				Env:   append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "XDG_STATE_HOME="+t.TempDir()),
				Visibility: func(context.Context, string) (Visibility, error) {
					reads++
					if reads == 1 {
						return "", &rateLimitError{reset: first}
					}
					return "", &rateLimitError{reset: latest}
				},
			}).Visibility(boundPastAWait(t), "invented-org/invented-repo")
			switch {
			case tc.want != "":
				if err != nil || visibility != tc.want {
					t.Errorf("read visibility = %q, %v; want %s", visibility, err, tc.want)
				}
			case err == nil:
				t.Errorf("read visibility = %q, want the call refused", visibility)
			default:
				if want := "the installation's rate limit is spent until " + latest.Format(time.RFC3339); !strings.Contains(err.Error(), want) {
					t.Errorf("the failure %q does not name the latest reset: %q", err, want)
				}
				if strings.Contains(err.Error(), first.Format(time.RFC3339)) {
					t.Errorf("the failure %q names the reset already waited out, %s", err, first.Format(time.RFC3339))
				}
			}
			if reads != 2 {
				t.Errorf("the REST read ran %d times, want the failed read and one retry", reads)
			}
			if want := []time.Duration{time.Minute}; !slices.Equal(clock.waits, want) {
				t.Errorf("the waits are %v, want %v", clock.waits, want)
			}
			if got := len(readCalls(t, graphql)); got != 1 {
				t.Errorf("gh's GraphQL read ran %d times, want once", got)
			}
			if got := len(readCalls(t, record)); got != tc.gitRuns {
				t.Errorf("git ran %d times, want %d", got, tc.gitRuns)
			}
		})
	}
}

// A core-limit reset beyond the two-minute limit is not waited for, nor is one already past, nor a
// core limit GitHub gave no reset for. The guard reads the visibility through GraphQL instead,
// once, and here GraphQL's own limit is spent too, so through git's ls-remote, once
// (TestVisibilityWithoutRESTDecidesThePush). Where that read cannot answer either, the call is
// refused at once and tells the role when the installation's limit resets, or that GitHub gave no
// reset, instead of waiting through a call it cannot clear. A secondary limit never goes to
// GraphQL (TestVisibilityReadsASecondaryRateLimitWithLsRemote).
func TestVisibilityRefusesRateLimitBeyondTheWaitBound(t *testing.T) {
	now := time.Date(2026, 11, 14, 5, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		limited *rateLimitError
		// says is what the refusal says of the reset.
		says string
	}{
		{
			name:    "a reset ten minutes away",
			limited: &rateLimitError{reset: now.Add(10 * time.Minute)},
			says:    "the installation's rate limit is spent until " + now.Add(10*time.Minute).Format(time.RFC3339),
		},
		{
			name:    "a reset already past",
			limited: &rateLimitError{reset: now.Add(-5 * time.Minute)},
			says:    "the installation's rate limit is spent until " + now.Add(-5*time.Minute).Format(time.RFC3339),
		},
		{
			name:    "no reset",
			limited: &rateLimitError{},
			says:    "the installation's rate limit is spent and GitHub gave no reset time",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &visibilityTestClock{now: now}
			bin, records := t.TempDir(), t.TempDir()
			graphql, record := filepath.Join(records, "graphql"), filepath.Join(records, "git")
			writeProgram(t, bin, "gh", graphQLRateLimited(graphql))
			writeProgram(t, bin, "git", recordsItsCall(record)+cannotConnect)
			var reads int
			_, err := New(Options{
				Clock: clock,
				Env:   append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "XDG_STATE_HOME="+t.TempDir()),
				Visibility: func(context.Context, string) (Visibility, error) {
					reads++
					return "", tc.limited
				},
			}).Visibility(bound(t), "invented-org/invented-repo")
			if err == nil {
				t.Fatal("the rate-limited visibility read passed")
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Errorf("the failure %q does not say %q", err, tc.says)
			}
			if reads != 1 {
				t.Errorf("the REST read ran %d times, want no retry", reads)
			}
			if len(clock.waits) != 0 {
				t.Errorf("the waits are %v, want none", clock.waits)
			}
			if got := len(readCalls(t, graphql)); got != 1 {
				t.Errorf("gh's GraphQL read ran %d times, want once", got)
			}
			if got := len(readCalls(t, record)); got != 1 {
				t.Errorf("git ran %d times, want the one ls-remote", got)
			}
		})
	}
}

// A guard whose environment names no XDG_STATE_HOME keeps its answers under the home's own state
// directory, `$HOME/.local/state` (StateHome), rather than keeping none: a tmux pane inherits the
// operator's environment, which need name no state home, and a guard that kept nothing there
// would read every destination's visibility from GitHub again on every write.
func TestTheVisibilityCacheFallsBackToHomeLocalState(t *testing.T) {
	const slug = "invented-org/invented-repo"
	home := t.TempDir()
	env := slices.DeleteFunc(fixtureenv.Isolated(home), func(entry string) bool {
		return strings.HasPrefix(entry, "XDG_STATE_HOME=")
	})
	var reads int
	guard := New(Options{Env: env, Visibility: func(context.Context, string) (Visibility, error) {
		reads++
		return Public, nil
	}})
	if want := filepath.Join(home, ".local", "state", "legion-gh", "visibility"); filepath.Dir(guard.visibilityCachePath(slug)) != want {
		t.Fatalf("the cache path is %s, want a file under %s", guard.visibilityCachePath(slug), want)
	}
	for _, call := range []string{"the read that keeps the answer", "the read answered from the kept copy"} {
		visibility, err := guard.Visibility(context.Background(), slug)
		if err != nil || visibility != Public {
			t.Fatalf("%s = %q, %v; want public", call, visibility, err)
		}
	}
	if reads != 1 {
		t.Errorf("GitHub was read %d times, want once, the second call answered from the kept copy", reads)
	}
}
