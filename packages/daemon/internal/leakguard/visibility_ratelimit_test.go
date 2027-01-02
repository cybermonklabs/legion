package leakguard

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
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

func boundPastAWait(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), rateLimitWaitBound+lsRemoteBound+time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func TestVisibilityRetriesRateLimitAtNearReset(t *testing.T) {
	t.Parallel()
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
	}).FreshVisibility(boundPastAWait(t), "invented-org/invented-repo")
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

func TestVisibilityReadsWithoutRESTWhenTheRetryIsStillLimited(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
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
			}).FreshVisibility(boundPastAWait(t), "invented-org/invented-repo")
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

func TestVisibilityRefusesRateLimitBeyondTheWaitBound(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 14, 5, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		limited *rateLimitError
		says    string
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
			}).FreshVisibility(bound(t), "invented-org/invented-repo")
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
