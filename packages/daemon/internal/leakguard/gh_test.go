package leakguard

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// GhCall tells OnStep the shared check as it starts it, before the check runs.
func TestGhCallReportsTheCheckAsItStartsIt(t *testing.T) {
	record := filepath.Join(t.TempDir(), "checked")
	var events []string
	guard := New(Options{
		Check: leakguardtest.Write(t, t.TempDir(), leakguardtest.Recording(passes)),
		OnStep: func(step Step) {
			event := string(step)
			if _, err := os.Stat(record); err == nil {
				event += ", the check has run"
			}
			events = append(events, event)
		},
		Env: append(fixtureenv.Isolated(t.TempDir()), "LEAK_CHECK_RECORD="+record),
	})
	_, err := guard.GhCall(bound(t), GhRequest{Args: []string{"pr", "comment", "1", "--body", "a body"}})
	if want := []string{"check"}; err != nil || !slices.Equal(events, want) {
		t.Fatalf("GhCall = %v and told the steps %q, want no refusal and %q", err, events, want)
	}
	if _, err := os.Stat(record); err != nil {
		t.Errorf("the shared check did not run: %v", err)
	}
}

// theStop is the sentence a setup failure says of a shared check its context stopped
// (stoppedError.said): how long the check ran, then the bound it was given or the cancel, each
// time in whole seconds or milliseconds (spoken).
var theStop = regexp.MustCompile(`^the shared public leak check ran ` + saidTime + ` and was stopped by (?:its bound of ` + saidTime + `|a cancel)$`)

// sharedStop is the shared check's stop as failed says it, failing t where failed says something
// else: how long the check ran, and the bound it was given, or a cancel where byBound is false.
func sharedStop(t *testing.T, failed *SetupFailure) (ran, bound time.Duration, byBound bool) {
	t.Helper()
	said := theStop.FindStringSubmatch(failed.Why)
	if said == nil {
		t.Fatalf("the setup failure says %q, want the shared check stopped by its bound or a cancel", failed.Error())
	}
	ran = heard(t, said[1], said[2])
	if said[3] == "" {
		return ran, 0, false
	}
	return ran, heard(t, said[3], said[4]), true
}

// saidTime is a time as a stop's sentence says it (spoken), as a pattern: its count and its unit,
// each a group of its own, which heard reads back.
const saidTime = `(\d+) (s|ms)`

// heard is a time a stop's sentence says (spoken), read back: count whole seconds, or whole
// milliseconds where unit is ms.
func heard(t *testing.T, count, unit string) time.Duration {
	t.Helper()
	said, err := time.ParseDuration(count + unit)
	if err != nil {
		t.Fatal(err)
	}
	return said
}

// asSaid is d as a stop's sentence would say it (spoken), read back (heard): what a time the
// sentence says is compared with. spoken rounds a longer time to no less than a shorter one, so
// two times keep their order in what the sentence says.
func asSaid(t *testing.T, d time.Duration) time.Duration {
	t.Helper()
	count, unit, _ := strings.Cut(spoken(d), " ")
	return heard(t, count, unit)
}

// stoppedByItsBound fails t unless failed is the shared check stopped by its bound, said with the
// times the guard counted: a bound no longer than ceiling, the caller's own, and a run no shorter
// than that bound, since the check is stopped at its deadline and never before. The bound is what
// was left of the caller's deadline when the check started (Guard.run), so on a loaded machine,
// where the guard's own work before the check takes longer, it is less than the caller's whole
// bound: it is read against the ceiling, as stopBound reads a child's, and never for its exact
// value. Each time is compared as the sentence says it (asSaid).
func stoppedByItsBound(t *testing.T, failed *SetupFailure, ceiling time.Duration) {
	t.Helper()
	ran, bound, byBound := sharedStop(t, failed)
	if !byBound || bound > asSaid(t, ceiling) || ran < bound {
		t.Fatalf("the setup failure says %q, want the shared check stopped by a bound no longer than the caller's %s, after a run no shorter than its bound",
			failed.Error(), spoken(ceiling))
	}
}

// stoppedByACancel fails t unless failed is the shared check stopped by a cancel, said with a run
// no shorter than atLeast, the time the check had run when the cancel came. The run is measured
// from the check's start to the end of its stop, and on a loaded machine the stop takes longer
// after the cancel, so it is read against that floor, as the sentence says it (asSaid), and never
// for its exact value.
func stoppedByACancel(t *testing.T, failed *SetupFailure, atLeast time.Duration) {
	t.Helper()
	ran, _, byBound := sharedStop(t, failed)
	if byBound || ran < asSaid(t, atLeast) {
		t.Fatalf("the setup failure says %q, want the shared check stopped by a cancel after a run no shorter than the %s it had run when the cancel came",
			failed.Error(), spoken(atLeast))
	}
}

// The standard input the guard buffers for a check that asks for it is bounded: the bytes are held
// in memory. Input past the bound is a setup failure, which refuses the call, never a truncated
// buffer handed to gh as though the check had read the whole. Under a check that clears the call
// without asking, and under no shared check, the guard reads no input, the call is cleared,
// nothing comes back, and the caller's input is still whole for gh.
func TestStandardInputPastTheBoundIsASetupFailure(t *testing.T) {
	const size = maxGhStdin + 1
	for _, tc := range []struct {
		name string
		// check is the stand-in shared check, "" for a deployment that runs none.
		check string
		// refused is whether the call is refused for its input; one that is not is cleared with
		// that input unread.
		refused bool
	}{
		{"a check that asks", leakguardtest.Reading(0, ""), true},
		{"a check that clears without asking", passes, false},
		{"no shared check", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No check named and none on PATH is a deployment that runs no shared check.
			check, extra := "", []string{"PATH=" + t.TempDir()}
			if tc.check != "" {
				check, extra = leakguardtest.Write(t, t.TempDir(), tc.check), nil
			}
			stdin := bytes.NewReader(bytes.Repeat([]byte("a"), size))
			buffered, err := guardWith(t, check, extra...).GhCall(bound(t), GhRequest{
				Args:  []string{"pr", "create", "--body-file", "-"},
				Stdin: stdin,
			})
			if !tc.refused {
				if err != nil || buffered != nil {
					t.Fatalf("GhCall = %d bytes back, %v; want it cleared with its input unread", len(buffered), err)
				}
				if stdin.Len() != size {
					t.Errorf("the guard took %d bytes of the caller's input, want it whole for gh", size-stdin.Len())
				}
				return
			}
			failed := setupFailure(t, err)
			if !strings.Contains(failed.Error(), "standard input is longer than") {
				t.Fatalf("the failure is %q, want it to name the bound", failed)
			}
			if buffered != nil {
				t.Errorf("the caller got %d bytes back of an input the guard never read whole", len(buffered))
			}
		})
	}
}
