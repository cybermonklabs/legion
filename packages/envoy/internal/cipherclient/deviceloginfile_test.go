package cipherclient

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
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
			if !deviceLoginMatches(login, row.Want) {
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
			saved, err := readDeviceLogin(path)
			if err != nil {
				t.Fatalf("read back the written login: %v", err)
			}
			if !deviceLoginMatches(saved, row.Want) || !saved.key.Equal(login.key) {
				t.Fatal("the written login reads back with other fields than the corpus names")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := jsonMemberNames(t, data), jsonMemberNames(t, []byte(row.Saved)); !slices.Equal(got, want) {
				t.Fatalf("the written login has the members %v, want %v", got, want)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("writer did not emit a 0600 file: %v", err)
			}
		})
	}
}

func deviceLoginMatches(login deviceLoginRecord, want *deviceLoginCorpusFields) bool {
	return login.key != nil && login.credentialID == want.CredentialID && login.refreshToken == want.RefreshToken &&
		login.expiresAt.Equal(want.ExpiresAt) && login.broker == want.Broker &&
		slices.Equal(login.dispatchScopes, want.DispatchScopes) && (login.dispatchScopes == nil) == (want.DispatchScopes == nil) &&
		login.accessToken == want.AccessToken && login.accessExpiresAt.Equal(want.AccessExpiresAt) &&
		login.accessLifeSeconds == want.AccessLifeSeconds
}

func jsonMemberNames(t *testing.T, data []byte) []string {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal("the login file is not one JSON object")
	}
	return slices.Sorted(maps.Keys(members))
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
	linkTo := func(t *testing.T, parent, path string, mode os.FileMode) {
		t.Helper()
		other := filepath.Join(parent, "other")
		if err := os.Mkdir(other, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(other, "linked.json")
		if err := os.Rename(path, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(other, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name          string
		is            error
		names, absent []string
		change        func(t *testing.T, parent, dir, path string)
	}{
		{"control: unchanged", nil, nil, nil, func(*testing.T, string, string, string) {}},
		{"control: a link to the login in a private directory", nil, nil, nil, func(t *testing.T, parent, _, path string) {
			linkTo(t, parent, path, 0o700)
		}},
		{"missing", errDeviceLoginAbsent, []string{DeviceLoginFileVar}, nil, func(t *testing.T, _, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
		{"size bound", nil, []string{DeviceLoginFileVar, "64 KiB"}, nil, func(t *testing.T, _, _, path string) {
			writeDeviceLoginTestFile(t, path, strings.Repeat(" ", 65*1024))
		}},
		{"readable by group", nil, []string{DeviceLoginFileVar, "0640", "600"}, nil, func(t *testing.T, _, _, path string) {
			if err := os.Chmod(path, 0o640); err != nil {
				t.Fatal(err)
			}
		}},
		{"writable directory", nil, []string{DeviceLoginFileVar, "0777", "700"}, []string{"go-w"}, func(t *testing.T, _, dir, _ string) {
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"writable ancestor", nil, []string{DeviceLoginFileVar, "0777", "go-w", "+t"}, nil, func(t *testing.T, parent, _, _ string) {
			if err := os.Chmod(parent, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"link to writable directory", nil, []string{DeviceLoginFileVar, "0777", "700"}, []string{"go-w"}, func(t *testing.T, parent, _, path string) {
			linkTo(t, parent, path, 0o777)
		}},
		{"directory instead of file", nil, []string{DeviceLoginFileVar}, []string{"0777", "0700", "KiB"}, func(t *testing.T, _, dir, path string) {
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
			_, err := readDeviceLogin(path)
			if row.is == nil && row.names == nil {
				if err != nil {
					t.Fatalf("read of the unchanged tree's login: %v", err)
				}
				return
			}
			if err == nil || strings.ContainsAny(err.Error(), "\r\n") {
				t.Fatalf("reader refusal = %v, want a one-line refusal", err)
			}
			if row.is != nil && !errors.Is(err, row.is) {
				t.Errorf("reader refusal = %v, want errors.Is %v", err, row.is)
			}
			for _, name := range row.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("reader refusal = %q, which does not name %q", err, name)
				}
			}
			for _, name := range row.absent {
				if strings.Contains(err.Error(), name) {
					t.Errorf("reader refusal = %q, which names %q, a remedy of another refusal", err, name)
				}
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
