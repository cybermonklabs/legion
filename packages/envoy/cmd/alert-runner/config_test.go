package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFile writes content into a file of the test's own directory and answers its path.
func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	writeOver(t, path, content)
	return path
}

// writeOver writes content over the file at path.
func writeOver(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// settings is an environment the config reads, as a function readConfig takes.
func settings(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

// goodSettings are the settings of a runner that starts, with each of values over them.
func goodSettings(values map[string]string) func(string) string {
	all := map[string]string{
		"ALERT_RUNNER_CLICKHOUSE_URL": "http://clickhouse.events.svc:8123",
		"ALERT_RUNNER_ENVOY_URL":      "https://envoy.example/",
	}
	for name, value := range values {
		all[name] = value
	}
	return settings(all)
}

// The settings a deployment gives, read: the two URLs, the login and its password file, and each
// duration. The defaults are the ones the command's doc comment names.
func TestTheSettingsAreRead(t *testing.T) {
	t.Parallel()
	password := writeFile(t, "a-password\n")
	cfg, err := readConfig(goodSettings(map[string]string{
		"ALERT_RUNNER_CLICKHOUSE_USER":          "alert_runner",
		"ALERT_RUNNER_CLICKHOUSE_PASSWORD_FILE": password,
		"ALERT_RUNNER_ENVOY_TOKEN_FILE":         "/var/run/envoy/token",
		"ALERT_RUNNER_REPEAT":                   "5m",
		"ALERT_RUNNER_RETRY_FIRST":              "2s",
		"ALERT_RUNNER_RETRY_MAX":                "1m",
		"ALERT_RUNNER_RELOAD":                   "20s",
	}))
	if err != nil {
		t.Fatalf("read the settings: %v", err)
	}
	if cfg.clickHouseURL != "http://clickhouse.events.svc:8123" || cfg.login.User != "alert_runner" || cfg.login.Password != "a-password" {
		t.Errorf("the ClickHouse settings read as %+v", cfg)
	}
	if cfg.envoyURL != "https://envoy.example" || cfg.envoyTokenFile != "/var/run/envoy/token" {
		t.Errorf("the Envoy settings read as %q and %q; the URL keeps no trailing slash", cfg.envoyURL, cfg.envoyTokenFile)
	}
	if want := (timing{repeat: 5 * time.Minute, retryFirst: 2 * time.Second, retryMax: time.Minute, reload: 20 * time.Second}); cfg.timing != want {
		t.Errorf("the timing is %+v, want %+v", cfg.timing, want)
	}
	bare, err := readConfig(goodSettings(nil))
	if err != nil {
		t.Fatalf("read the settings a deployment can leave out: %v", err)
	}
	if bare.timing != defaultTiming || bare.login.User != "alert_runner" || bare.login.Password != "" {
		t.Errorf("the defaults read as %+v, want %+v and the login alert_runner with no password", bare.timing, defaultTiming)
	}
}

// Each setting the runner cannot use is refused by name, rather than run with another value.
func TestASettingTheRunnerCannotUseIsRefusedByName(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		env  func(string) string
		want string
	}{
		"no ClickHouse URL":    {settings(map[string]string{"ALERT_RUNNER_ENVOY_URL": "https://envoy.example"}), "ALERT_RUNNER_CLICKHOUSE_URL: is required"},
		"no Envoy URL":         {settings(map[string]string{"ALERT_RUNNER_CLICKHOUSE_URL": "http://clickhouse:8123"}), "ALERT_RUNNER_ENVOY_URL: is required"},
		"a ClickHouse host":    {goodSettings(map[string]string{"ALERT_RUNNER_CLICKHOUSE_URL": "clickhouse:8123"}), "ALERT_RUNNER_CLICKHOUSE_URL: must be an absolute http or https URL"},
		"an Envoy socket":      {goodSettings(map[string]string{"ALERT_RUNNER_ENVOY_URL": "unix:///var/run/envoy.sock"}), "ALERT_RUNNER_ENVOY_URL: must be an absolute http or https URL"},
		"a password file gone": {goodSettings(map[string]string{"ALERT_RUNNER_CLICKHOUSE_PASSWORD_FILE": "/no/such/file"}), "ALERT_RUNNER_CLICKHOUSE_PASSWORD_FILE"},
		"a repeat of no units": {goodSettings(map[string]string{"ALERT_RUNNER_REPEAT": "24"}), "ALERT_RUNNER_REPEAT must be a positive Go duration"},
		"a repeat of zero":     {goodSettings(map[string]string{"ALERT_RUNNER_REPEAT": "0s"}), "ALERT_RUNNER_REPEAT must be a positive Go duration"},
		"a negative backoff":   {goodSettings(map[string]string{"ALERT_RUNNER_RETRY_FIRST": "-30s"}), "ALERT_RUNNER_RETRY_FIRST must be a positive Go duration"},
		"a backoff above its max": {goodSettings(map[string]string{"ALERT_RUNNER_RETRY_FIRST": "10m", "ALERT_RUNNER_RETRY_MAX": "1m"}),
			"ALERT_RUNNER_RETRY_MAX (1m0s) is shorter than ALERT_RUNNER_RETRY_FIRST (10m0s)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := readConfig(row.env)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("readConfig = %v, want a refusal saying %q", err, row.want)
			}
		})
	}
	if _, err := readConfig(goodSettings(nil)); err != nil {
		t.Fatalf("control: the settings every row above starts from are refused: %v", err)
	}
}

// The backoff doubles at each try and stops at its maximum.
func TestTheBackoffDoublesAndStopsAtItsMaximum(t *testing.T) {
	t.Parallel()
	r := newRunner(nil, nil, timing{retryFirst: 30 * time.Second, retryMax: 4 * time.Minute})
	for tries, want := range map[uint32]time.Duration{0: 30 * time.Second, 1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 4: 4 * time.Minute, 5: 4 * time.Minute, 50: 4 * time.Minute} {
		if got := r.backoff(tries); got != want {
			t.Errorf("the wait after %d tries is %s, want %s", tries, got, want)
		}
	}
}

// Every build but a control's gets each rule right: breakForControl is empty, so no released
// binary carries a break. The control is each break's own row of the k-alerts check, which
// builds the runner with one.
func TestAReleasedBuildCarriesNoBreak(t *testing.T) {
	t.Parallel()
	if breakForControl != "" {
		t.Fatalf("this build is broken for a control: %q", breakForControl)
	}
	for _, name := range controlBreaks {
		if broken(name) {
			t.Errorf("the break %s is on in a build that names none", name)
		}
	}
}
