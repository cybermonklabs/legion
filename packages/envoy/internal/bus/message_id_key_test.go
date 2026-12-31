package bus

import (
	"bytes"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

const messageIDKeyTestHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func messageIDKeyTestLookup(path string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name == MessageIDKeyFileEnvVar {
			return path, true
		}
		return "", false
	}
}

func messageIDKeyTestFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "public-test-key")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMessageIDKeyUnset(t *testing.T) {
	t.Parallel()
	key, err := LoadMessageIDKey(func(name string) (string, bool) {
		if name != "ENVOY_MESSAGE_ID_KEY_FILE" {
			t.Fatalf("looked up %q, want the message ID key file setting", name)
		}
		return "ignored-when-unset", false
	})
	if err != nil || key != nil {
		t.Fatalf("unset: key present = %t, err = %v; want no key and no error", key != nil, err)
	}
	if got := key.Fingerprint(); got != "" {
		t.Errorf("unset fingerprint = %q, want empty", got)
	}
}

func TestMessageIDKeyRefusesEmptyPath(t *testing.T) {
	t.Parallel()
	key, err := LoadMessageIDKey(messageIDKeyTestLookup(""))
	if err == nil || key != nil || !strings.Contains(err.Error(), "ENVOY_MESSAGE_ID_KEY_FILE") {
		t.Fatalf("empty path: key present = %t, err = %v; want a refusal naming the setting", key != nil, err)
	}
}

func TestMessageIDKeyRefusesUnreadableFiles(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		path string
	}{
		{"missing", filepath.Join(t.TempDir(), "never-print-this-missing-key-path")},
		{"directory", t.TempDir()},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key, err := LoadMessageIDKey(messageIDKeyTestLookup(row.path))
			if err == nil || key != nil || !strings.Contains(err.Error(), "ENVOY_MESSAGE_ID_KEY_FILE") {
				t.Fatalf("key present = %t, err = %v; want a refusal naming the setting", key != nil, err)
			}
			if strings.Contains(err.Error(), row.path) || strings.Contains(err.Error(), filepath.Base(row.path)) {
				t.Error("read refusal exposed the key file path")
			}
			if row.name == "missing" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("missing file: err = %v, want the redacted error to retain its cause", err)
			}
		})
	}
}

func TestMessageIDKeyRefusesMalformedFiles(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		contents string
	}{
		{"empty", ""},
		{"short", messageIDKeyTestHex[:63]},
		{"long", messageIDKeyTestHex + "0"},
		{"nonhex", "!" + messageIDKeyTestHex[1:]},
		{"uppercase", strings.ToUpper(messageIDKeyTestHex)},
		{"trailing newline", messageIDKeyTestHex + "\n"},
		{"newline within length", messageIDKeyTestHex[:63] + "\n"},
		{"leading space", " " + messageIDKeyTestHex},
		{"non ASCII", messageIDKeyTestHex[:62] + "é"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := messageIDKeyTestFile(t, row.contents)
			key, err := LoadMessageIDKey(messageIDKeyTestLookup(path))
			if err == nil || key != nil || !strings.Contains(err.Error(), "ENVOY_MESSAGE_ID_KEY_FILE") {
				t.Fatalf("key present = %t, err = %v; want a refusal naming the setting", key != nil, err)
			}
			if strings.Contains(err.Error(), path) || row.contents != "" && strings.Contains(err.Error(), row.contents) {
				t.Error("parse refusal exposed the key file path or contents")
			}
			var invalidByte hex.InvalidByteError
			if errors.As(err, &invalidByte) {
				t.Error("parse refusal retained a content-derived decoding error")
			}
		})
	}
}

func TestMessageIDKeyLoadsExactBytesAndRawFileFingerprint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		contents    string
		want        [32]byte
		fingerprint string
	}{
		{
			name: "mixed digits", contents: messageIDKeyTestHex,
			want: [32]byte{
				0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
				0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
				0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17,
				0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f,
			},
			fingerprint: "6c86c6aac5fb",
		},
		{
			name: "lowercase letters", contents: strings.Repeat("a", 64),
			want: [32]byte{
				0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa,
				0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa,
				0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa,
				0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa,
			},
			fingerprint: "ffe054fe7ae0",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := messageIDKeyTestFile(t, row.contents)
			key, err := LoadMessageIDKey(messageIDKeyTestLookup(path))
			if err != nil || key == nil {
				t.Fatalf("valid key: key present = %t, err = %v", key != nil, err)
			}
			if key.key != row.want {
				t.Error("loaded key does not contain the fixture's 32 decoded bytes")
			}
			if got := key.Fingerprint(); got != row.fingerprint {
				t.Errorf("fingerprint = %q, want the first 12 hex digits of the raw file's SHA-256, %q", got, row.fingerprint)
			}
		})
	}
}

func TestMessageIDKeyRetainsLoadedBytesWithoutCachingTheFile(t *testing.T) {
	t.Parallel()
	path := messageIDKeyTestFile(t, messageIDKeyTestHex)
	first, err := LoadMessageIDKey(messageIDKeyTestLookup(path))
	if err != nil || first == nil {
		t.Fatalf("load the first key: key present = %t, err = %v", first != nil, err)
	}
	before := first.key
	if err := os.WriteFile(path, []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := LoadMessageIDKey(messageIDKeyTestLookup(path))
	if err != nil || second == nil {
		t.Fatalf("load the replacement key: key present = %t, err = %v", second != nil, err)
	}
	if first.key != before || first.Fingerprint() != "6c86c6aac5fb" {
		t.Error("replacing the file changed a previously loaded key")
	}
	if second == first || second.key == before || second.Fingerprint() != "ffe054fe7ae0" {
		t.Error("loading the file again reused a previously loaded key")
	}
}

func TestMessageIDKeyReportDisclosesOnlyAvailabilityAndFingerprint(t *testing.T) {
	t.Parallel()
	path := messageIDKeyTestFile(t, messageIDKeyTestHex)
	key, err := LoadMessageIDKey(messageIDKeyTestLookup(path))
	if err != nil || key == nil {
		t.Fatalf("load the public fixture: key present = %t, err = %v", key != nil, err)
	}
	for _, row := range []struct {
		name string
		key  *MessageIDKey
	}{
		{"unset", nil},
		{"configured", key},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			reportMessageIDKey(slog.New(slog.NewJSONHandler(&output, nil)), row.key)
			lines := logtest.JSONLines(t, output.String())
			if len(lines) != 1 {
				t.Fatalf("logged %d lines, want one", len(lines))
			}
			line := lines[0]
			if line["level"] != "INFO" || line["available"] != (row.key != nil) {
				t.Errorf("startup report = %v, want INFO and key availability", line)
			}
			fingerprint, present := line["fingerprint"]
			if row.key == nil {
				if present {
					t.Error("unset key report included a fingerprint")
				}
			} else if fingerprint != "6c86c6aac5fb" {
				t.Errorf("reported fingerprint = %v, want the raw file fingerprint", fingerprint)
			}
			for name := range line {
				switch name {
				case "time", "level", "msg", "available", "fingerprint":
				default:
					t.Errorf("startup report included unexpected field %q", name)
				}
			}
			if strings.Contains(output.String(), messageIDKeyTestHex) || strings.Contains(output.String(), path) || strings.Contains(output.String(), string(key.key[:])) {
				t.Error("startup report exposed the key or its path")
			}
		})
	}
}
