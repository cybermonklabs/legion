//go:build linux

package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

func wantNamedNotPrinted(t *testing.T, what, text string, named []string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds %q: %s", what, secret, text)
		}
	}
	for _, name := range named {
		if !strings.Contains(text, name) {
			t.Errorf("%s does not name %q: %s", what, name, text)
		}
	}
}

func underAFile(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(file, name)
}

func captureStderr(t *testing.T, run func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	run()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestClaimMachineFileNamesTheSettingNeverThePath(t *testing.T) {
	const secret = "hunter2pw-claim-T6y2"
	path := filepath.Join(t.TempDir(), secret, "machine.json")
	first, err := claimMachineFile(path)
	if err != nil {
		t.Fatalf("the first claim: %v", err)
	}
	_, err = claimMachineFile(path)
	if err == nil {
		t.Fatal("a second claim on a held machine file = nil")
	}
	wantNamedNotPrinted(t, "the held claim's refusal", err.Error(), []string{"AGENT_SECRETS_MACHINE_FILE", "stop it first"}, secret)

	_, err = claimMachineFile(underAFile(t, filepath.Join(t.TempDir(), secret), "machine.json"))
	if err == nil {
		t.Fatal("a claim under a file = nil")
	}
	wantNamedNotPrinted(t, "the directory error", err.Error(), []string{"AGENT_SECRETS_MACHINE_FILE", "not a directory"}, secret)

	first.Close()
	again, err := claimMachineFile(path)
	if err != nil {
		t.Fatalf("a claim after the first was released: %v", err)
	}
	again.Close()
}

func TestAMachineFileLockThatCannotBeOpenedNamesTheSetting(t *testing.T) {
	const secret = "hunter2pw-lock-R4m8"
	path := filepath.Join(t.TempDir(), secret, "machine.json")
	if err := os.MkdirAll(path+".lock", 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := claimMachineFile(path)
	if err == nil {
		t.Fatal("a claim whose lock is a directory = nil")
	}
	wantNamedNotPrinted(t, "the lock's refusal", err.Error(), []string{"open the lock beside", "AGENT_SECRETS_MACHINE_FILE", "open: is a directory"}, secret)

	if err := os.Remove(path + ".lock"); err != nil {
		t.Fatal(err)
	}
	claim, err := claimMachineFile(path)
	if err != nil {
		t.Fatalf("a claim with the way clear: %v", err)
	}
	claim.Close()
}

func TestTheIdentityKeyLogLineNamesNoPath(t *testing.T) {
	const secret = "hunter2pw-home-J8d5"
	home := filepath.Join(t.TempDir(), secret)
	var out logtest.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	cfg := identityHelperConfig(t, home)
	if _, _, err := identityClient(cfg, log); err != nil {
		t.Fatal(err)
	}
	wantNamedNotPrinted(t, "the identity key line", out.String(), []string{"identity key", "thumbprint=", "made=true"}, secret)

	if err := os.Chmod(cfg.IdentityKeyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := identityClient(cfg, log)
	if err == nil {
		t.Fatal("a world-readable identity key = nil")
	}
	wantNamedNotPrinted(t, "the refusal", err.Error(), []string{"identity key", "chmod 600"}, secret)
}

func TestMigrateRecordsLogsNoPath(t *testing.T) {
	const legacySecret, stateSecret = "hunter2pw-legacy-N2b7", "hunter2pw-state-F9k3"
	legacy := filepath.Join(t.TempDir(), legacySecret, "sessions.json")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out markedLog
	log := slog.New(slog.NewTextHandler(&out, nil))
	migrateRecords(config{LegacyStatePath: legacy, StatePath: underAFile(t, filepath.Join(t.TempDir(), stateSecret), "sessions.json")}, log)
	wantNamedNotPrinted(t, "the migration's line", out.String(),
		[]string{"could not move the session records", "AGENT_SECRETS_STATE_FILE", "AGENT_SECRETS_HELPER_SOCK", "not a directory"}, legacySecret, stateSecret)

	out.Reset()
	durable := filepath.Join(t.TempDir(), stateSecret, "sessions.json")
	migrateRecords(config{LegacyStatePath: legacy, StatePath: durable}, log)
	if out.Len() != 0 {
		t.Errorf("a migration that worked logged: %s", out.String())
	}
	if data, err := os.ReadFile(durable); err != nil || string(data) != "[]" {
		t.Errorf("the durable records after the migration: %q %v", data, err)
	}
}

func TestInstallRefusesAValueWithoutPrintingIt(t *testing.T) {
	for _, c := range []struct{ name, value, secret, rule string }{
		{cipherclient.PoolAccountVar, "hunter2pw tok-acct-5Lm1", "tok-acct-5Lm1", "escaped"},
		{cipherclient.MachineTokenFileVar, "hunter2pw-rel-3Qw7", "hunter2pw-rel-3Qw7", "absolute"},
	} {
		r := newInstallRig(t)
		r.env[c.name] = c.value
		err := r.run("--url", "https://secrets.example")
		if err == nil {
			t.Fatalf("install with %s=%q = nil", c.name, c.value)
		}
		wantNamedNotPrinted(t, "the refusal of "+c.name, err.Error(), []string{c.name, c.rule}, c.secret, "hunter2pw")
		if _, err := os.Stat(r.unit); !os.IsNotExist(err) {
			t.Errorf("a refused install wrote the unit: %v", err)
		}
	}
	r := newInstallRig(t)
	clean := filepath.Join(r.dir, "machine.json")
	r.env["AGENT_SECRETS_MACHINE_FILE"] = clean
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if got := installedEnvironment(t, r)["AGENT_SECRETS_MACHINE_FILE"]; got != clean {
		t.Errorf("the unit's helper reads AGENT_SECRETS_MACHINE_FILE=%q, want %q", got, clean)
	}
}

func TestInstallFlagErrorsPrintNoArgument(t *testing.T) {
	for _, c := range []struct {
		args  []string
		named []string
	}{
		{[]string{"--restart-with-sessions=hunter2pw-flag-A1"}, []string{"--restart-with-sessions"}},
		{[]string{"--https://" + fixtureUserinfo("B2") + "@broker.invalid"}, []string{"--url", "--restart-with-sessions"}},
		{[]string{"---url=https://" + fixtureUserinfo("C3") + "@broker.invalid"}, []string{"--url", "--restart-with-sessions"}},
		{[]string{"--url"}, []string{"--url", "needs a value"}},
		{[]string{"--restart-with-sessions=hunter2pw-flag-D4\" for -url: x"}, []string{"--restart-with-sessions", "was given a value it does not take"}},
		{[]string{"--hunter2pw-flag-E5\" for -url: x"}, []string{"--url", "--restart-with-sessions", "neither"}},
		{[]string{"-url"}, []string{"--url", "needs a value"}},
		{[]string{"--hunter2pw-flag-F6", "--url"}, []string{"--url", "--restart-with-sessions", "neither"}},
	} {
		r := newInstallRig(t)
		var err error
		stderr := captureStderr(t, func() { err = r.run(c.args...) })
		if err == nil {
			t.Fatalf("install %q = nil", c.args)
		}
		wantNamedNotPrinted(t, "the error of install "+strings.Join(c.args, " "), err.Error(), c.named, "hunter2pw", "tokuser9f3")
		if stderr != "" {
			t.Errorf("install %q wrote to stderr: %q", c.args, stderr)
		}
	}
	r := newInstallRig(t)
	if err := r.run("--url", "https://secrets.example", "--restart-with-sessions=false"); err != nil {
		t.Fatalf("install with its own flags: %v", err)
	}
}

func TestInstallNamesTheURLsSetting(t *testing.T) {
	const clean, other = "https://secrets.example", "https://other.example"
	credentialed := "https://" + fixtureUserinfo("%40x") + "@broker.invalid"
	for _, c := range []struct {
		name, flag, env, setting, unset string
	}{
		{name: "a --url", flag: credentialed, setting: "--url", unset: "AGENT_SECRETS_URL"},
		{name: "an AGENT_SECRETS_URL", env: credentialed, setting: "AGENT_SECRETS_URL", unset: "--url"},
		{name: "a --url beside a clean AGENT_SECRETS_URL", flag: credentialed, env: clean, setting: "--url", unset: "AGENT_SECRETS_URL"},
	} {
		r := newInstallRig(t)
		if c.env != "" {
			r.env["AGENT_SECRETS_URL"] = c.env
		}
		var args []string
		if c.flag != "" {
			args = []string{"--url", c.flag}
		}
		err := r.run(args...)
		if err == nil {
			t.Fatalf("install of %s that needs escaping = nil", c.name)
		}
		wantNamedNotPrinted(t, "the refusal of "+c.name, err.Error(), []string{c.setting, redact.NotPrinted}, "hunter2pw", "tokuser9f3", c.unset)
	}

	for _, c := range []struct {
		name, flag, env, want string
	}{
		{name: "a --url", flag: clean, want: clean},
		{name: "an AGENT_SECRETS_URL", env: clean, want: clean},
		{name: "a --url beside another AGENT_SECRETS_URL", flag: clean, env: other, want: clean},
	} {
		r := newInstallRig(t)
		if c.env != "" {
			r.env["AGENT_SECRETS_URL"] = c.env
		}
		var args []string
		if c.flag != "" {
			args = []string{"--url", c.flag}
		}
		if err := r.run(args...); err != nil {
			t.Fatalf("install of %s: %v", c.name, err)
		}
		if got := installedEnvironment(t, r)["AGENT_SECRETS_URL"]; got != c.want {
			t.Errorf("install of %s gives the unit's helper AGENT_SECRETS_URL=%q, want %q", c.name, got, c.want)
		}
	}
}

func fixtureUserinfo(tag string) string { return "tokuser9f3" + ":" + "hunter2pw-flag-" + tag }
