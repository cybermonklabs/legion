package main

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// ghCallerDeadline takes LEGION_GH_DEADLINE where it is a base-10 count of Unix milliseconds with
// no sign and no space, later than now, and nothing else: an unset or empty variable, a word, a
// negative number, a sign, a space, a count past int64 and a time not later than now are all no
// deadline, as an unset one is.
func TestGhCallerDeadlineIsALaterTimeInUnixMilliseconds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	ahead := now.Add(8 * time.Second)
	at := func(when time.Time) string { return strconv.FormatInt(when.UnixMilli(), 10) }
	for _, tc := range []struct {
		name string
		env  map[string]string
		want time.Time
	}{
		{name: "unset", env: map[string]string{}},
		{name: "empty", env: map[string]string{ghDeadlineVar: ""}},
		{name: "a word", env: map[string]string{ghDeadlineVar: "abc"}},
		{name: "a negative number", env: map[string]string{ghDeadlineVar: "-1"}},
		{name: "a time a second past", env: map[string]string{ghDeadlineVar: at(now.Add(-time.Second))}},
		{name: "now itself", env: map[string]string{ghDeadlineVar: at(now)}},
		{name: "8 s ahead", env: map[string]string{ghDeadlineVar: at(ahead)}, want: ahead},
		{name: "8 s ahead after a space", env: map[string]string{ghDeadlineVar: " " + at(ahead)}},
		{name: "8 s ahead before a space", env: map[string]string{ghDeadlineVar: at(ahead) + " "}},
		{name: "8 s ahead with a plus sign", env: map[string]string{ghDeadlineVar: "+" + at(ahead)}},
		{name: "a count past int64", env: map[string]string{ghDeadlineVar: "99999999999999999999"}},
	} {
		got, ok := ghCallerDeadline(tc.env, now)
		if ok != !tc.want.IsZero() || !got.Equal(tc.want) {
			t.Errorf("ghCallerDeadline(%s) = %s, %t; want %s, %t", tc.name, got, ok, tc.want, !tc.want.IsZero())
		}
	}
}

// `legion gh` runs its guard under the deadline its caller gives in LEGION_GH_DEADLINE, so the
// shared check is stopped at that deadline, as the caller's own kill at that moment would stop
// it. The stand-in check takes 3 s and then clears the call. Under a deadline 1 s ahead the guard
// stops it at the deadline: the call is refused as a setup failure, exit 2, and gh never runs.
// With no variable, or one already past, or one that does not parse, the check runs its 3 s and
// clears the call, and gh runs it; the parse itself is
// TestGhCallerDeadlineIsALaterTimeInUnixMilliseconds's.
func TestLegionGhRunsItsGuardUnderTheCallersDeadline(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	later := func(lead time.Duration) func() string {
		return func() string { return strconv.FormatInt(time.Now().Add(lead).UnixMilli(), 10) }
	}
	const takes = 3 * time.Second
	for _, tc := range []struct {
		name string
		// deadline is LEGION_GH_DEADLINE when the call starts, unset where it is nil.
		deadline func() string
		// stopped is whether the guard stops the check at the deadline.
		stopped bool
	}{
		{name: "a deadline 1 s ahead", deadline: later(time.Second), stopped: true},
		{name: "no deadline"},
		{name: "a deadline a second past", deadline: later(-time.Second)},
		{name: "a deadline that does not parse", deadline: func() string { return "abc" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			record := filepath.Join(t.TempDir(), "reads")
			stub := filepath.Join(t.TempDir(), "real-gh")
			if err := execfile.Write(stub, []byte(ghStandInHelp(help)+"echo gh >>"+shellWord(record)+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{
				"GH_CONFIG_DIR":        defaultDir,
				"LEGION_GH_OWNERS_DIR": root,
				"LEGION_GH_PATH":       stub,
				"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), "sleep 3\n"+ghCheckPasses),
			}
			if tc.deadline != nil {
				env[ghDeadlineVar] = tc.deadline()
			}
			args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title the check clears"}
			started := time.Now()
			code, stdout, stderr := legionGh(t, env, args...)
			took := time.Since(started)
			if tc.stopped {
				if code != 2 || !strings.Contains(stderr, "LEAK CHECK SETUP ERROR") || readRecord(t, record) != "" {
					t.Fatalf("legion gh %q = exit %d, stderr %q, gh %q; want exit 2, the guard's setup error and no gh run", args, code, stderr, readRecord(t, record))
				}
				if took >= takes {
					t.Errorf("the call took %s, want the check stopped at the deadline, before its %s", took.Round(time.Millisecond), takes)
				}
				return
			}
			if code != 0 || stdout != "" || readRecord(t, record) != "gh\n" {
				t.Fatalf("legion gh %q = exit %d, stdout %q, stderr %q, gh %q; want exit 0 after the check cleared it", args, code, stdout, stderr, readRecord(t, record))
			}
		})
	}
}
