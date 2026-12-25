package leakguard

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

var theStop = regexp.MustCompile(`^the shared public leak check ran ` + saidTime + ` and was stopped by (?:its bound of ` + saidTime + `|a cancel)$`)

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

const saidTime = `(\d+) (s|ms)`

func heard(t *testing.T, count, unit string) time.Duration {
	t.Helper()
	said, err := time.ParseDuration(count + unit)
	if err != nil {
		t.Fatal(err)
	}
	return said
}

func asSaid(t *testing.T, d time.Duration) time.Duration {
	t.Helper()
	count, unit, _ := strings.Cut(spoken(d), " ")
	return heard(t, count, unit)
}

func stoppedByItsBound(t *testing.T, failed *SetupFailure, ceiling time.Duration) {
	t.Helper()
	ran, bound, byBound := sharedStop(t, failed)
	if !byBound || bound > asSaid(t, ceiling) || ran < bound {
		t.Fatalf("the setup failure says %q, want the shared check stopped by a bound no longer than the caller's %s, after a run no shorter than its bound",
			failed.Error(), spoken(ceiling))
	}
}

func stoppedByACancel(t *testing.T, failed *SetupFailure, atLeast time.Duration) {
	t.Helper()
	ran, _, byBound := sharedStop(t, failed)
	if byBound || ran < asSaid(t, atLeast) {
		t.Fatalf("the setup failure says %q, want the shared check stopped by a cancel after a run no shorter than the %s it had run when the cancel came",
			failed.Error(), spoken(atLeast))
	}
}

func TestStandardInputPastTheBoundIsASetupFailure(t *testing.T) {
	t.Parallel()
	const size = maxGhFile + 1
	for _, tc := range []struct {
		name       string
		check      string
		visibility Visibility
		refused    bool
	}{
		{"a check that asks, to a public destination", leakguardtest.Reading(0, ""), Public, true},
		{"a check that asks, to a private destination", leakguardtest.Reading(0, ""), Private, true},
		{"a check that clears without asking, to a public destination", passes, Public, true},
		{"a check that clears without asking, to a private destination", passes, Private, false},
		{"no shared check, to a public destination", "", Public, true},
		{"no shared check, to a private destination", "", Private, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check, extra := "", []string{"PATH=" + t.TempDir()}
			if tc.check != "" {
				check, extra = leakguardtest.Write(t, t.TempDir(), tc.check), nil
			}
			stdin := bytes.NewReader(bytes.Repeat([]byte("a"), size))
			answer, err := guardWith(t, check, tc.visibility, extra...).GhCall(bound(t), GhRequest{
				Args:  []string{"pr", "create", "--body-file", "-"},
				Stdin: stdin,
			})
			if !tc.refused {
				if err != nil || answer.Stdin != nil {
					t.Fatalf("GhCall = %d bytes back, %v; want it cleared with its input unread", len(answer.Stdin), err)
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
			if answer.Stdin != nil {
				t.Errorf("the caller got %d bytes back of an input the guard never read whole", len(answer.Stdin))
			}
		})
	}
}
