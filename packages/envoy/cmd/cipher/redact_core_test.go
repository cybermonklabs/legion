package main

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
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

func TestMachineLoginPrintsTheApproveURLOnlyAsRedactPrintsIt(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock := fakeLoginHelper(t, "KQ7M-X4PZ", []string{"issued"})
	for _, row := range []struct {
		name, approve, want string
		secrets             []string
	}{
		{"a credential in the URL", "https://" + "tokuser9f3" + ":" + "hunter2pw-approve-4c8a" + "@dispatch.example", redact.NotPrinted, []string{"tokuser9f3", "hunter2pw-approve-4c8a"}},
		{"a token pasted in place of the URL", "hunter2pw-approve-token-71bd", redact.NotPrinted, []string{"hunter2pw-approve-token-71bd"}},
		{"a query in the URL", "https://dispatch.example/?token=hunter2pw-approve-q-0e3f", redact.NotPrinted, []string{"hunter2pw-approve-q-0e3f"}},
		{"control: a plain URL", "https://dispatch.example/", "enter it at https://dispatch.example/credentials/machine", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, exit := runAgentSecrets(t, binary, "http://unused", t.TempDir(),
				[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock, "AGENT_SECRETS_APPROVE_URL=" + row.approve}, "machine", "login")
			if exit != 0 {
				t.Fatalf("exit %d, want 0 (stdout %q, stderr %q)", exit, stdout, stderr)
			}
			wantNamedNotPrinted(t, "stdout and stderr", stdout+stderr, nil, row.secrets...)
			wantNamedNotPrinted(t, "stdout", stdout, []string{row.want, "AGENT_SECRETS_APPROVE_URL"})
		})
	}
}

func TestMachineLoginPrintsTheBrokersPageOnlyAsRedactPrintsIt(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at redact_core_test.go:74).
	t.Setenv("AGENT_SECRETS_APPROVE_URL", "")
	password := "hunter2pw-" + "verifypage-" + "6d1e"
	withUser := (&url.URL{Scheme: "https", User: url.UserPassword("tokuser5b8c", password), Host: "dispatch.example", Path: "/credentials/machine"}).String()
	for _, row := range []struct{ name, page, want string }{
		{"a user and a password in the page", withUser, "enter it at " + redact.NotPrinted},
		{"a token in the page's query", "https://dispatch.example/credentials/machine?token=" + password, "enter it at " + redact.NotPrinted},
		{"control: a plain https page", "https://dispatch.example/credentials/machine", "enter it at https://dispatch.example/credentials/machine — approve"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("AGENT_SECRETS_HELPER_SOCK", fakeLoginHelperAt(t, "KQ7M-X4PZ", row.page, []string{"issued"}))
			var stdout, stderr bytes.Buffer
			if exit := cmdMachineLogin(clock.Real(), nil, &stdout, &stderr); exit != 0 {
				t.Fatalf("machine login = %d (stderr %q), want 0", exit, stderr.String())
			}
			wantNamedNotPrinted(t, "stdout and stderr", stdout.String()+stderr.String(), []string{row.want}, password, "tokuser5b8c")
		})
	}
}

func TestEnrollHelpPrintsNoKeyDirectory(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at redact_core_test.go:101).
	const secret = "hunter2pw-keydir-6e2f18"
	t.Setenv("AGENT_SECRETS_KEY_DIR", filepath.Join(t.TempDir(), secret))
	for _, row := range []struct {
		args []string
		exit int
	}{
		{[]string{"-h"}, 0},
		{[]string{"--no-such-flag"}, exitUsageError},
	} {
		var stdout, stderr bytes.Buffer
		if code := cmdEnroll(row.args, &stdout, &stderr); code != row.exit {
			t.Fatalf("enroll %v: exit %d, want %d (stderr %q)", row.args, code, row.exit, stderr.String())
		}
		enroll := "enroll " + strings.Join(row.args, " ")
		wantNamedNotPrinted(t, enroll+"'s stdout and stderr", stdout.String()+stderr.String(), nil, secret)
		wantNamedNotPrinted(t, enroll+"'s stderr", stderr.String(), []string{"AGENT_SECRETS_KEY_DIR when not given", `(default "` + defaultPodTokenFile + `")`})
	}
}

func TestAnAirlockProxyURLThatCannotBeUsedIsNotPrinted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, proxy, secret string
	}{
		{"a URL that does not parse", "http://" + "agent-secrets" + ":" + "hunter2pw-proxy-9d0b33" + "@[::1", "hunter2pw-proxy-9d0b33"},
		{"a URL that names no host", "hunter2pw-proxy-nohost-1a7c", "hunter2pw-proxy-nohost-1a7c"},
	} {
		t.Run(row.name, func(t *testing.T) {
			release := testRelease("AIRLOCK_ME", nil, nil)
			release.ProxyURL = row.proxy
			_, err := airlockProxyURL(release)
			if err == nil {
				t.Fatalf("airlockProxyURL accepted %q", row.proxy)
			}
			wantNamedNotPrinted(t, "the refusal", err.Error(), []string{"airlock proxy URL"}, row.secret)
		})
	}
	t.Run("control: a URL that names a host", func(t *testing.T) {
		if _, err := airlockProxyURL(testRelease("AIRLOCK_ME", nil, nil)); err != nil {
			t.Fatalf("airlockProxyURL: %v", err)
		}
	})
}

func inheritedWgetrc(t *testing.T) (string, []string) {
	t.Helper()
	const dirSecret, httpPass = "hunter2pw-wgetrc-dir-1c5e", "hunter2pw-wgetrc-pass-9a07"
	dir := filepath.Join(t.TempDir(), dirSecret)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "wgetrc")
	key := "http_" + "pass" + "word"
	content := "http_user = agent\n" + key + " = " + httpPass + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return "WGETRC=" + path, []string{dirSecret, httpPass}
}

func TestAnAirlockDirectoryThatCannotBePutInPlaceNamesItsPathButNotWGETRCs(t *testing.T) {
	t.Parallel()
	wgetrc, secrets := inheritedWgetrc(t)
	base := filepath.Join(t.TempDir(), "runtime")
	root := filepath.Join(base, "agent-secrets", "airlock")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	environ := []string{"XDG_RUNTIME_DIR=" + base, wgetrc}
	learned, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
	if err != nil {
		t.Fatalf("prepareAirlock to learn the name: %v", err)
	}
	name := filepath.Base(filepath.Dir(learned.bundle))
	if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
	if err == nil {
		t.Fatal("prepareAirlock put its directory in place over a file")
	}
	plain := unkeyedTrustDigest(environ, testAirlockCertificate)
	wantNamedNotPrinted(t, "the refusal", err.Error(), []string{"put the airlock directory in place", filepath.Join(root, name) + ": not a directory"}, append(slices.Clone(secrets), plain)...)

	t.Run("control: nothing in the way", func(t *testing.T) {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
		files, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
		if err != nil {
			t.Fatalf("prepareAirlock: %v", err)
		}
		if filepath.Dir(files.bundle) != filepath.Join(root, name) {
			t.Fatalf("the grant's files are at %s, want them under %s", files.bundle, filepath.Join(root, name))
		}
		if data, err := os.ReadFile(files.wgetrc); err != nil || !strings.Contains(string(data), "http_password") {
			t.Fatalf("the grant's wgetrc: %v; want it to carry the inherited lines", err)
		}
	})
}
