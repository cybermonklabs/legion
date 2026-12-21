package notice_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

func TestNoticeSeedEnvironment(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, seed, duration, expected string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), bin, "-test.run=^TestStepAgreesWithLean$", "-test.v")
		cmd.Env = append(os.Environ(), "LEANCOPY_SEED="+seed, "LEANCOPY_DURATION="+duration,
			"LEANCOPY_FAILURES=", "LEGION_LEAN_EXPECTED="+expected)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	failsWith := func(t *testing.T, out string, err error, want string) {
		t.Helper()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(out, want) {
			t.Fatalf("comparison must fail with %q, got %v:\n%s", want, err, out)
		}
	}
	t.Run("malformed seed", func(t *testing.T) {
		out, err := run(t, "not-a-seed", "", "")
		failsWith(t, out, err, "LEANCOPY_SEED")
	})
	t.Run("malformed duration", func(t *testing.T) {
		out, err := run(t, "42", "not-a-duration", "")
		failsWith(t, out, err, "LEANCOPY_DURATION")
	})
	if !leanlink.Available {
		t.Run("required Lean link is missing", func(t *testing.T) {
			out, err := run(t, "42", "", "1")
			failsWith(t, out, err, "requires the linked Lean copy")
		})
		t.Run("ordinary build can skip", func(t *testing.T) {
			out, err := run(t, "", "", "")
			if err != nil || !strings.Contains(out, "--- SKIP: TestStepAgreesWithLean") {
				t.Fatalf("unlinked ordinary comparison must skip, got %v:\n%s", err, out)
			}
		})
	}
}

type noticeSeedSettings struct {
	base     uint64
	duration time.Duration
	failures string
	extra    bool
}

func noticeSeeds() (noticeSeedSettings, error) {
	p := noticeSeedSettings{base: comparisonSeeds[0], failures: os.Getenv("LEANCOPY_FAILURES")}
	if v := os.Getenv("LEANCOPY_SEED"); v != "" {
		base, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return p, fmt.Errorf("LEANCOPY_SEED: %w", err)
		}
		p.base, p.extra = base, true
	}
	if v := os.Getenv("LEANCOPY_DURATION"); v != "" {
		duration, err := time.ParseDuration(v)
		if err != nil {
			return p, fmt.Errorf("LEANCOPY_DURATION: %w", err)
		}
		if duration < 0 {
			return p, fmt.Errorf("LEANCOPY_DURATION: duration must not be negative")
		}
		p.duration, p.extra = duration, true
	}
	return p, nil
}

func recordNoticeSeedFailure(path string, seed uint64) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, seed)
	return errors.Join(err, f.Close())
}

func compareNoticeSeed(t *testing.T, seed uint64, failures string) int {
	t.Helper()
	agreed := false
	defer func() {
		// A linker or codec error can stop the test before a difference is returned.
		if !agreed {
			if err := recordNoticeSeedFailure(failures, seed); err != nil {
				t.Errorf("LEANCOPY_FAILURES: %v", err)
			}
		}
	}()
	r := sequence(seed)
	if i, diff := firstDifference(t, r, notice.Step); i >= 0 {
		t.Fatalf("%s: the Go step and the model differ first at %s", r.name, diff)
	}
	agreed = true
	return len(r.events)
}

func compareExtraNoticeSeeds(t *testing.T, p noticeSeedSettings) {
	t.Helper()
	mode := "replay"
	if p.duration > 0 {
		mode = "timed"
	}
	began := time.Now()
	seeds, events := 0, 0
	for seed := p.base; ; seed++ {
		events += compareNoticeSeed(t, seed, p.failures)
		seeds++
		if time.Since(began) >= p.duration {
			break
		}
	}
	t.Logf("notice seed %s: %d seeds from %d, %d events agreed, elapsed %s, requested %s",
		mode, seeds, p.base, events, time.Since(began), p.duration)
}

func TestNoticeSeedSelection(t *testing.T) {
	t.Setenv("LEANCOPY_SEED", "0")
	t.Setenv("LEANCOPY_DURATION", "3ms")
	t.Setenv("LEANCOPY_FAILURES", "failures.txt")
	got, err := noticeSeeds()
	if err != nil {
		t.Fatal(err)
	}
	want := noticeSeedSettings{base: 0, duration: 3 * time.Millisecond, failures: "failures.txt", extra: true}
	if got != want {
		t.Errorf("seed settings: got %+v, want %+v", got, want)
	}
}

func TestNoticeSeedFailuresAppendDecimalSeeds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "failures.txt")
	for _, seed := range []uint64{42, 1<<64 - 1} {
		if err := recordNoticeSeedFailure(path, seed); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "42\n18446744073709551615\n"; string(got) != want {
		t.Errorf("failure file: got %q, want %q", got, want)
	}
}
