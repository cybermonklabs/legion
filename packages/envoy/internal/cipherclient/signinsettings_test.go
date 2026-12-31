package cipherclient

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSignInFlowReadsTheClientSecretFileBounded(t *testing.T) {
	t.Parallel()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = writer.Close()
		_ = reader.Close()
	})
	pipe := fmt.Sprintf("/proc/self/fd/%d", reader.Fd())
	if info, err := os.Stat(pipe); err != nil || info.Mode().Type() != os.ModeNamedPipe {
		t.Skip("opening a pipe by name uses /proc/self/fd")
	}
	dir := t.TempDir()
	large := filepath.Join(dir, "secret.large")
	if err := os.WriteFile(large, []byte(strings.Repeat("s", 64<<10+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "secret")
	if err := os.WriteFile(plain, []byte("fixture-client-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, path string
		want       error
	}{
		{"a pipe", pipe, errDispatchFileNotRegular},
		{"a file over 64 KiB", large, errDispatchFileTooLarge},
		{"a secret file", plain, nil},
	} {
		type result struct {
			flow *DeviceFlow
			err  error
		}
		done := make(chan result, 1)
		go func() {
			flow, err := SignInFlow(getenvOf(map[string]string{SignInClientIDVar: "example-person-client", SignInClientSecretFileVar: row.path}))
			done <- result{flow, err}
		}()
		select {
		case got := <-done:
			if !errors.Is(got.err, row.want) {
				t.Errorf("reading the client secret from %s returned error %t, want the bounded reader's answer", row.name, got.err != nil)
			}
			if row.want == nil && (got.flow == nil || got.flow.ClientSecret != "fixture-client-secret") {
				t.Errorf("reading the client secret from %s did not return the secret", row.name)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("reading the client secret from %s did not return within 5s", row.name)
		}
	}
}

func TestSignInSettingsReportsCloseFailure(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte("AGENT_SECRETS_SIGNIN_CLIENT_ID=example-person-client\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := func(os.FileInfo) (int, bool) { return os.Getuid(), true }
	settings, err := readSettingsFile(path, settingsFileShown, owner, (*os.File).Close)
	if err != nil || settings[SignInClientIDVar] != "example-person-client" {
		t.Fatalf("the settings fixture must read successfully when close succeeds: %v", err)
	}

	settings, err = readSettingsFile(path, settingsFileShown, owner, func(file *os.File) error {
		if err := file.Close(); err != nil {
			return err
		}
		return &os.PathError{Op: "close", Path: path, Err: syscall.EIO}
	})
	if settings != nil || !errors.Is(err, syscall.EIO) {
		t.Fatal("a failed close must return its cause and discard the settings")
	}
	if strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), settingsFileShown) {
		t.Fatal("the close failure must name the display path and withhold the underlying path")
	}
}

func TestSignInFlowIgnoresIssuerFragmentAndEmptyQuery(t *testing.T) {
	t.Parallel()
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte("fixture-client-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const want = "https://accounts.example/providers/one"
	for _, tc := range []struct{ name, suffix string }{
		{"fragment", "/#reference"},
		{"empty query", "/?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow, err := SignInFlow(getenvOf(map[string]string{
				SignInClientIDVar: "example-person-client", SignInClientSecretFileVar: secretFile, SignInIssuerVar: want + tc.suffix,
			}))
			if err != nil {
				t.Fatalf("read the issuer setting: %v", err)
			}
			if flow == nil || flow.Issuer != want {
				t.Fatal("discovery must use the issuer's scheme, host and path")
			}
		})
	}
}

func TestSignInFlowRefusesIssuerCredentials(t *testing.T) {
	t.Parallel()
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte("fixture-client-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const credential = "fixture-url-credential"
	for _, tc := range []struct{ name, issuer string }{
		{"userinfo", "https://user:" + credential + "@accounts.example/provider"},
		{"userinfo after the host", "https://accounts.example/user:" + credential + "@accounts.example/provider"},
		{"query", "https://accounts.example/provider?credential=" + credential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow, err := SignInFlow(getenvOf(map[string]string{
				SignInClientIDVar: "example-person-client", SignInClientSecretFileVar: secretFile, SignInIssuerVar: tc.issuer,
			}))
			if flow != nil || err == nil {
				t.Fatal("an issuer URL that could send embedded credentials must be refused")
			}
			if strings.Contains(err.Error(), credential) {
				t.Fatal("the issuer error disclosed the credential")
			}
		})
	}
}
