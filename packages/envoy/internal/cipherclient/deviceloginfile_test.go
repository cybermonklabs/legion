package cipherclient

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type deviceLoginCorpusFields struct {
	Key               string    `json:"key"`
	CredentialID      string    `json:"credential_id"`
	RefreshToken      string    `json:"refresh_token"`
	ExpiresAt         time.Time `json:"expires_at"`
	Broker            string    `json:"broker"`
	DispatchScopes    []string  `json:"dispatch_scopes"`
	AccessToken       string    `json:"access_token"`
	AccessExpiresAt   time.Time `json:"access_expires_at"`
	AccessLifeSeconds float64   `json:"access_life_seconds"`
}

type deviceLoginCorpusCase struct {
	Name  string                   `json:"name"`
	Text  string                   `json:"text"`
	Saved string                   `json:"saved"`
	Want  *deviceLoginCorpusFields `json:"want"`
	Error string                   `json:"error"`
}

func deviceLoginFileCases(t *testing.T) []deviceLoginCorpusCase {
	t.Helper()
	data, err := os.ReadFile("testdata/device-login-files.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []deviceLoginCorpusCase
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatal("the device login corpus contains no readable cases")
	}
	return cases
}

func TestDeviceLoginCorpusReader(t *testing.T) {
	t.Parallel()
	for _, row := range deviceLoginFileCases(t) {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "device-login.json")
			writeDeviceLoginTestFile(t, path, row.Text)
			login, err := readDeviceLogin(path)
			if row.Error != "" {
				if err == nil || !strings.HasPrefix(err.Error(), row.Error) {
					t.Fatalf("reader refusal = %v, want prefix %q", err, row.Error)
				}
				return
			}
			if err != nil || row.Want == nil {
				t.Fatalf("read valid login: %v", err)
			}
			want := row.Want
			if login.key == nil || login.credentialID != want.CredentialID || login.refreshToken != want.RefreshToken ||
				!login.expiresAt.Equal(want.ExpiresAt) || login.broker != want.Broker ||
				!slices.Equal(login.dispatchScopes, want.DispatchScopes) || (login.dispatchScopes == nil) != (want.DispatchScopes == nil) ||
				login.accessToken != want.AccessToken || !login.accessExpiresAt.Equal(want.AccessExpiresAt) ||
				login.accessLifeSeconds != want.AccessLifeSeconds {
				t.Fatal("reader fields differ from corpus")
			}
		})
	}
}

func TestDeviceLoginCorpusWriter(t *testing.T) {
	t.Parallel()
	for _, row := range deviceLoginFileCases(t) {
		if row.Want == nil {
			continue
		}
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "device-login.json")
			login := deviceLoginRecordFromCorpus(t, row.Saved)
			if err := saveDeviceLogin(path, login, func() (bool, error) { return true, nil }); err != nil {
				t.Fatalf("write valid login: %v", err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != row.Saved {
				t.Fatalf("writer did not emit the corpus bytes: %v", err)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("writer did not emit a 0600 file: %v", err)
			}
		})
	}
}

func deviceLoginRecordFromCorpus(t *testing.T, text string) deviceLoginRecord {
	t.Helper()
	var fields deviceLoginCorpusFields
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatal("invalid saved corpus case")
	}
	der, err := base64.StdEncoding.DecodeString(fields.Key)
	if err != nil {
		t.Fatal("invalid corpus key encoding")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		t.Fatal("invalid corpus private key")
	}
	return deviceLoginRecord{
		key: parsed.(*ecdsa.PrivateKey), credentialID: fields.CredentialID, refreshToken: fields.RefreshToken,
		expiresAt: fields.ExpiresAt, broker: fields.Broker, dispatchScopes: fields.DispatchScopes,
		accessToken: fields.AccessToken, accessExpiresAt: fields.AccessExpiresAt, accessLifeSeconds: fields.AccessLifeSeconds,
	}
}

func TestDeviceLoginFileSafety(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, refusal string
		change        func(t *testing.T, parent, dir, path string)
	}{
		{"missing", "this machine has no device login", func(t *testing.T, _, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{"size bound", "is over 64 KiB", func(t *testing.T, _, _, path string) {
			writeDeviceLoginTestFile(t, path, strings.Repeat(" ", 65*1024))
		}},
		{"readable by group", "is mode 0640, which lets others read", func(t *testing.T, _, _, path string) {
			if err := os.Chmod(path, 0o640); err != nil {
				t.Fatal(err)
			}
		}},
		{"writable directory", "is mode 0777, which lets others replace the login", func(t *testing.T, _, dir, _ string) {
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"writable ancestor", "is mode 0777, which lets others replace what is in it", func(t *testing.T, parent, _, _ string) {
			if err := os.Chmod(parent, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"link to writable directory", "the directory of a file the device login", func(t *testing.T, parent, _, path string) {
			other := filepath.Join(parent, "other")
			if err := os.Mkdir(other, 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(other, "linked.json")
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(other, 0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory instead of file", "is a directory, not a regular file", func(t *testing.T, _, dir, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir, path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := t.TempDir()
			dir := filepath.Join(parent, "login")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "device-login.json")
			writeDeviceLoginTestFile(t, path, deviceLoginFileCases(t)[0].Text)
			row.change(t, parent, dir, path)
			if _, err := readDeviceLogin(path); err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("reader refusal = %v, want %q", err, row.refusal)
			}
		})
	}
}

func writeDeviceLoginTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
