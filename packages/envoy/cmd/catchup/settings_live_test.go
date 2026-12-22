//go:build natslive

package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// startBound is how long a start that its settings do not refuse runs before the test stops it.
// A refusal comes before the program listens or dials, far within it; a start its settings let
// through stops sooner, at the health port validSettings holds.
const startBound = 30 * time.Second

// unset is a malformed case that leaves its setting out of the environment.
const unset = "\x00unset"

// pastEveryWindow is the longest Go duration in whole seconds: Q + 2S + D + 1 minute with Q or D
// at it, or a context operation's wait beside two landing waits at it, passes time.Duration's range.
const pastEveryWindow = "2562047h47m16s"

// malformed is each row's cases that stop the start naming the row: values its rule refuses, and
// for a required row its absence.
var malformed = map[string][]string{
	catchup.NATSURLsSetting:               {unset, "", " , ", "nats://127.0.0.1:99999", "http://127.0.0.1:4222", "nats://user@127.0.0.1:4222/@path"},
	catchup.AnswerCredentialsFileSetting:  {unset, "", "/nonexistent/answer.seed", "<not a seed>"},
	catchup.StoreCredentialsFileSetting:   {unset, "", "/nonexistent/store.seed", "<an account seed>"},
	catchup.HealthPortSetting:             {"", "0", "65536", "99999", "-1", "http"},
	catchup.ContextCapSetting:             {unset, "", "0", "1", "-2", "two", "+3", " 4", strconv.Itoa(native.SessionContextsMaxIDs + 1)},
	catchup.ClockSkewSetting:              {"", "5", "fast", "-1s", "1h"},
	catchup.ReadBoundSetting:              {"", "5", "slow", "999ms", pastEveryWindow},
	catchup.MaxQueueAgeSetting:            {"", "300", "long", "999ms", pastEveryWindow},
	catchup.ResponseThresholdSetting:      {"", "1800", "never", "999ms", "21m"},
	catchup.PageBytesSetting:              {"", "0", "-1", "lots", "1e6"},
	catchup.DrainLimitSetting:             {"", "30", "forever", "999ms"},
	bus.SenderMessagesPerMinuteEnvVar:     {"-1", "60001", "many", "1.5"},
	bus.SenderMessageBurstEnvVar:          {"0", "-3", "burst"},
	catchup.NotificationsSoftLimitSetting: {unset, "", "0", "-1", "+1", "1.5", "18446744073709551616"},
	catchup.ReadingAgeSetting:             {unset, "", "0s", "-1s", "2"},
	catchup.WriterBytesSetting:            {unset, "", "0", "-1", "+1", "1.5", "18446744073709551616"},
	catchup.LandingWaitSetting:            {"", "0s", "-1s", "soon", pastEveryWindow},
}

// Every row of the table has a malformed case, and each case stops the start before it listens or
// dials, exiting 2 with a log line that names the row's setting. The table's own rows decide what
// the test walks, so a row added with no case fails here by name.
func TestEverySettingRefusesAMalformedValueByName(t *testing.T) {
	rows := map[string]bool{}
	for _, row := range catchup.Settings() {
		rows[row.Name] = true
		cases, ok := malformed[row.Name]
		if !ok || len(cases) == 0 {
			t.Errorf("the setting %s has no malformed case that stops the start", row.Name)
			continue
		}
		for _, value := range cases {
			label := value
			if value == unset {
				label = "unset"
			}
			t.Run(row.Name+"="+label, func(t *testing.T) {
				environ := validSettings(t)
				switch {
				case value == unset:
					delete(environ, row.Name)
				case value == "<not a seed>":
					environ[row.Name] = writeFile(t, "not-a-seed", "SUAnotaseed")
				case value == "<an account seed>":
					account, err := nkeys.CreateAccount()
					if err != nil {
						t.Fatalf("make an account nkey: %v", err)
					}
					seed, err := account.Seed()
					if err != nil {
						t.Fatalf("read the account nkey's seed: %v", err)
					}
					environ[row.Name] = writeFile(t, "account-seed", string(seed))
				case row.Name == bus.SenderMessageBurstEnvVar:
					environ[bus.SenderMessagesPerMinuteEnvVar] = "60"
					environ[row.Name] = value
				default:
					environ[row.Name] = value
				}
				code, logged := start(t, environ)
				if code != 2 || !strings.Contains(logged, row.Name) {
					t.Errorf("the start with %s %s exited %d, logging %q; want 2 and a line naming %s", row.Name, label, code, logged, row.Name)
				}
			})
		}
	}
	for name := range malformed {
		if !rows[name] {
			t.Errorf("malformed names %s, which is no row of the table", name)
		}
	}
	t.Run("a burst beside no rate", func(t *testing.T) {
		environ := validSettings(t)
		environ[bus.SenderMessageBurstEnvVar] = "5"
		if code, logged := start(t, environ); code != 2 || !strings.Contains(logged, bus.SenderMessageBurstEnvVar) {
			t.Errorf("the start with a burst and no rate exited %d, logging %q; want 2 and a line naming %s", code, logged, bus.SenderMessageBurstEnvVar)
		}
	})
}

// The start refuses a response threshold R at Q + 2S + D + 1 minute, naming the four settings, and
// takes one a second above it, and an R as long as a Go duration holds, since R has no bound above.
// The defaults pass: 5m + 2 × 5m + 5m + 1m is 21m, below R's 30m.
func TestTheQueueBoundsRefuseAResponseThresholdAtTheirSum(t *testing.T) {
	environ := validSettings(t)
	environ[catchup.MaxQueueAgeSetting] = "2m"
	environ[catchup.ClockSkewSetting] = "3m"
	environ[catchup.ReadBoundSetting] = "4m"
	environ[catchup.ResponseThresholdSetting] = "13m"
	code, logged := start(t, environ)
	if code != 2 {
		t.Errorf("the start with R at Q + 2S + D + 1m exited %d, logging %q; want 2", code, logged)
	}
	for _, name := range []string{catchup.MaxQueueAgeSetting, catchup.ClockSkewSetting, catchup.ReadBoundSetting, catchup.ResponseThresholdSetting} {
		if !strings.Contains(logged, name) {
			t.Errorf("the refusal of R at Q + 2S + D + 1m logged %q, which does not name %s", logged, name)
		}
	}

	environ[catchup.ResponseThresholdSetting] = "13m1s"
	if values, err := catchup.ReadSettings(environList(environ)); err != nil || values.ResponseThreshold != 13*time.Minute+time.Second {
		t.Errorf("the settings with R a second above Q + 2S + D + 1m read as %+v (%v), want R 13m1s", values, err)
	}

	environ[catchup.ResponseThresholdSetting] = pastEveryWindow
	if values, err := catchup.ReadSettings(environList(environ)); err != nil || values.ResponseThreshold.String() != pastEveryWindow {
		t.Errorf("the settings with R %s read as %+v (%v), want that R", pastEveryWindow, values, err)
	}

	values, err := catchup.ReadSettings(environList(validSettings(t)))
	if err != nil {
		t.Fatalf("the settings with every default: %v", err)
	}
	if values.MaxQueueAge != 5*time.Minute || values.ClockSkew != 5*time.Minute || values.ReadBound != 5*time.Minute || values.ResponseThreshold != 30*time.Minute {
		t.Errorf("the defaults read as Q %s, S %s, D %s, R %s; want 5m, 5m, 5m and 30m", values.MaxQueueAge, values.ClockSkew, values.ReadBound, values.ResponseThreshold)
	}
}

// The start refuses an S of one hour by S's own rule, naming S and not R: beside an R of three
// hours and Q and D at their 5-minute defaults, Q + 2S + D + 1 minute is 2h11m, below R, so no
// other rule refuses it. An S a second below the hour is taken.
func TestTheTableRefusesAClockSkewOfOneHourByName(t *testing.T) {
	environ := validSettings(t)
	environ[catchup.ClockSkewSetting] = "1h"
	environ[catchup.ResponseThresholdSetting] = "3h"
	code, logged := start(t, environ)
	if code != 2 || !strings.Contains(logged, catchup.ClockSkewSetting) || strings.Contains(logged, catchup.ResponseThresholdSetting) {
		t.Errorf("the start with S 1h and R 3h exited %d, logging %q; want 2 and a line naming %s and not %s", code, logged, catchup.ClockSkewSetting, catchup.ResponseThresholdSetting)
	}

	environ[catchup.ClockSkewSetting] = "59m59s"
	if values, err := catchup.ReadSettings(environList(environ)); err != nil || values.ClockSkew != time.Hour-time.Second {
		t.Errorf("the settings with S 59m59s and R 3h read as %+v (%v), want S 59m59s", values, err)
	}
}

func TestTheContextCapFitsTheSharedMailboxHeaderBound(t *testing.T) {
	environ := validSettings(t)
	environ[catchup.ContextCapSetting] = strconv.Itoa(native.SessionContextsMaxIDs)
	values, err := catchup.ReadSettings(environList(environ))
	if err != nil || values.ContextCap != native.SessionContextsMaxIDs {
		t.Fatalf("the maximum context cap read as %d (%v), want %d", values.ContextCap, err, native.SessionContextsMaxIDs)
	}
	if _, err := catchup.New(serviceConfig(values, nil)); err != nil {
		t.Fatalf("the service refused the maximum context cap: %v", err)
	}
	values.ContextCap++
	if _, err := catchup.New(serviceConfig(values, nil)); err == nil || !strings.Contains(err.Error(), catchup.ContextCapSetting) {
		t.Fatalf("the service's settings above the maximum returned %v, want a refusal naming %s", err, catchup.ContextCapSetting)
	}
}

// validSettings is the program's environment with every required setting valid and every other
// left at its default but the health port: the NATS servers' address and the health port are each
// a loopback port the test holds bound (testport.Refused), so a start its settings let through
// fails at its health listener at once, rather than serving or dialling anything.
func validSettings(t *testing.T) map[string]string {
	t.Helper()
	seedFile := func(name string) string {
		user, err := nkeys.CreateUser()
		if err != nil {
			t.Fatalf("make a user nkey: %v", err)
		}
		seed, err := user.Seed()
		if err != nil {
			t.Fatalf("read the user nkey's seed: %v", err)
		}
		return writeFile(t, name, string(seed))
	}
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatalf("read the held health port: %v", err)
	}
	return map[string]string{
		catchup.NATSURLsSetting:               "nats://" + testport.Refused(t),
		catchup.AnswerCredentialsFileSetting:  seedFile("answer.seed"),
		catchup.StoreCredentialsFileSetting:   seedFile("store.seed"),
		catchup.HealthPortSetting:             port,
		catchup.ContextCapSetting:             "2",
		catchup.NotificationsSoftLimitSetting: "1125899906842624",
		catchup.ReadingAgeSetting:             "1h",
		catchup.WriterBytesSetting:            "1125899906842624",
	}
}

// writeFile writes contents to a file of the test's own and answers its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

// environList is environ as os.Environ writes the environment.
func environList(environ map[string]string) []string {
	list := make([]string, 0, len(environ))
	for name, value := range environ {
		list = append(list, name+"="+value)
	}
	return list
}

// start runs the program with environ and no argument, stopping it after startBound, and answers
// its exit code and what it logged.
func start(t *testing.T, environ map[string]string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), startBound)
	defer cancel()
	var stdout, stderr strings.Builder
	code := run(ctx, nil, environList(environ), &stdout, &stderr)
	return code, stderr.String()
}
