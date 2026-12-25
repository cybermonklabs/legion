package leakguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAWriteThatWentOutUncheckedPrintsOneLineAndRecordsOneMiss(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 3, 4, 5, 0, time.FixedZone("east", 3600))
	for _, tc := range []struct {
		name        string
		miss        Miss
		err         error
		line        string
		record      missRecord
		noRecordNow bool
	}{
		{
			name:   "a push whose shared check could not be found",
			miss:   PushMiss("origin", "https://github.com/acme/widgets.git"),
			err:    &SetupFailure{What: "the push to origin", Why: WhyNoCheck, Err: errors.New("PUBLIC_LEAK_CHECK names none")},
			line:   "LEAK CHECK DID NOT FINISH: the shared public leak check could not be found. This push to origin went out unchecked.\n",
			record: missRecord{Time: "2026-12-25T02:04:05Z", Mode: ModePrePush, Destination: "acme/widgets", Why: WhyNoCheck},
		},
		{
			name:   "a gh call whose destination answers 404",
			miss:   GhMiss("acme/widgets"),
			err:    &NotFound{What: WhatGhCall, Repo: "acme/widgets"},
			line:   "LEAK CHECK DID NOT FINISH: " + notFoundText("acme/widgets") + ". This gh call went out unchecked.\n",
			record: missRecord{Time: "2026-12-25T02:04:05Z", Mode: ModeGhGuard, Destination: "acme/widgets", Why: notFoundText("acme/widgets")},
		},
		{
			name:   "a text whose guard answered with an error of no known kind",
			miss:   TextMiss(),
			err:    errors.New("an answer that holds the text: ghp_not-a-real-token"),
			line:   "LEAK CHECK DID NOT FINISH: " + whyUnknownAnswer + ". This text went out unchecked.\n",
			record: missRecord{Time: "2026-12-25T02:04:05Z", Mode: ModeText, Why: whyUnknownAnswer},
		},
		{
			name:        "a push whose shared check said it did not finish and recorded the miss itself",
			miss:        PushMiss("origin", "https://github.com/acme/widgets.git"),
			err:         &Unchecked{What: "the push to origin", Why: "gitleaks is not installed"},
			line:        "LEAK CHECK DID NOT FINISH: gitleaks is not installed. This push to origin went out unchecked.\n",
			noRecordNow: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			env := func(name string) string {
				if name == "XDG_STATE_HOME" {
					return state
				}
				return ""
			}
			var stderr bytes.Buffer
			why := tc.miss.Report(&stderr, env, at, tc.err)
			if stderr.String() != tc.line {
				t.Errorf("printed %q, want %q", stderr.String(), tc.line)
			}
			if strings.Contains(stderr.String(), "ghp_") {
				t.Errorf("printed the guard's error text, which can hold the write's bytes: %q", stderr.String())
			}
			recorded, err := os.ReadFile(filepath.Join(state, MissesFile))
			if tc.noRecordNow {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("recorded %q (%v), want no record: the shared check recorded its own", recorded, err)
				}
				if why != "gitleaks is not installed" {
					t.Errorf("why = %q, want the shared check's own", why)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if why != tc.record.Why {
				t.Errorf("why = %q, want %q", why, tc.record.Why)
			}
			lines := strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
			if len(lines) != 1 || !strings.HasSuffix(string(recorded), "\n") {
				t.Fatalf("recorded %q, want one JSON line", recorded)
			}
			var got missRecord
			decoder := json.NewDecoder(strings.NewReader(lines[0]))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&got); err != nil {
				t.Fatalf("the record %q does not decode with exactly time, mode, destination and why: %v", lines[0], err)
			}
			if got != tc.record {
				t.Errorf("recorded %+v, want %+v", got, tc.record)
			}
			if want := `{"time":`; !strings.HasPrefix(lines[0], want) {
				t.Errorf("the record %q does not start with %q", lines[0], want)
			}
		})
	}
}

func TestAMissIsRecordedUnderHomeWithNoStateHomeAndAppended(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := func(name string) string {
		if name == "HOME" {
			return home
		}
		return ""
	}
	at := time.Date(2026, 12, 25, 3, 4, 5, 0, time.UTC)
	for range 2 {
		TextMiss().Report(&bytes.Buffer{}, env, at, &SetupFailure{What: "the text", Why: "the text could not be read"})
	}
	recorded, err := os.ReadFile(filepath.Join(home, ".local", "state", MissesFile))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(recorded), "\n"); n != 2 {
		t.Errorf("recorded %q, want two lines", recorded)
	}
}

func TestAMissThatCannotBeRecordedIsStillPrinted(t *testing.T) {
	t.Parallel()
	blocked := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(name string) string {
		if name == "XDG_STATE_HOME" {
			return blocked
		}
		return ""
	}
	var stderr bytes.Buffer
	GhMiss("").Report(&stderr, env, time.Now(), &SetupFailure{What: WhatGhCall, Why: "the shared public leak check could not finish (exit 2)"})
	if want := "LEAK CHECK DID NOT FINISH: the shared public leak check could not finish (exit 2). This gh call went out unchecked.\n"; stderr.String() != want {
		t.Errorf("printed %q, want %q", stderr.String(), want)
	}
}

func TestAPushToAURLNamesNoCredentialInItsLine(t *testing.T) {
	t.Parallel()
	const token = "FAKEtok3nZQ9x"
	var stderr bytes.Buffer
	env := func(string) string { return "" }
	PushMiss("https://x-access-token:"+token+"@github.com/acme/widgets.git", "https://x-access-token:"+token+"@github.com/acme/widgets.git").
		Report(&stderr, env, time.Now(), &SetupFailure{Why: WhyNoCheck})
	if strings.Contains(stderr.String(), token) || !strings.Contains(stderr.String(), "This push to https://") {
		t.Errorf("printed %q, want the push's URL with no credential", stderr.String())
	}
}

func TestTheSharedChecksOwnLineOnACleanExitIsAWriteThatWentOutUnchecked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, printed, why string
	}{
		{
			name:    "a push",
			printed: "public leak check: reading 3 commits\nLEAK CHECK DID NOT FINISH: the held fuzz-target list could not be read. This push to origin went out unchecked.\n",
			why:     "the held fuzz-target list could not be read",
		},
		{
			name:    "a gh call",
			printed: "LEAK CHECK DID NOT FINISH: gitleaks 8.30.1 is not installed. This gh call went out unchecked.\n",
			why:     "gitleaks 8.30.1 is not installed",
		},
		{
			name:    "a line of no known ending",
			printed: "LEAK CHECK DID NOT FINISH: the self-test missed a canary\n",
			why:     "the self-test missed a canary",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := readStatus("the push to origin", StatusClean, tc.printed)
			var unchecked *Unchecked
			if !errors.As(err, &unchecked) {
				t.Fatalf("readStatus = %v, want a write that went out unchecked", err)
			}
			if why, told := Unfinished(err); why != tc.why || !told {
				t.Errorf("Unfinished = %q, %v; want %q, told", why, told, tc.why)
			}
		})
	}
	if err := readStatus("the push to origin", StatusClean, "public leak check: clean\n"); err != nil {
		t.Errorf("readStatus of a clean run = %v, want nil", err)
	}
}

func TestTheDeadlineIsItsSettingInSecondsOrSixty(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]time.Duration{
		"":     60 * time.Second,
		"5":    5 * time.Second,
		"0.25": 250 * time.Millisecond,
		"0":    60 * time.Second,
		"-3":   60 * time.Second,
		"soon": 60 * time.Second,
		"NaN":  60 * time.Second,
		"+Inf": 60 * time.Second,
	} {
		env := func(name string) string {
			if name == DeadlineVar {
				return value
			}
			return ""
		}
		if got := Deadline(env); got != want {
			t.Errorf("Deadline with %s=%q = %s, want %s", DeadlineVar, value, got, want)
		}
	}
}
