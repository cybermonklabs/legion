package cipherclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheDispatchTokenFilesPrintTheirSettingAndNeverTheirPath(t *testing.T) {
	t.Parallel()
	const marker = "printed-path-marker-5be1"
	dir := filepath.Join(t.TempDir(), marker)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, tc := range []struct {
		name, setting string
		read          func() error
	}{
		{"a missing token file", dispatchTokenFileVar, func() error { _, err := dispatchFileToken(filepath.Join(dir, "missing")); return err }},
		{"a blank token file", dispatchTokenFileVar, func() error { _, err := dispatchFileToken(write("blank", []byte(" \n"))); return err }},
		{"a token with a space", dispatchTokenFileVar, func() error { _, err := dispatchFileToken(write("spaced", []byte("a b"))); return err }},
		{"a missing key file", dispatchDPoPKeyFileVar, func() error { _, err := dispatchFileKey(filepath.Join(dir, "missing.pem")); return err }},
		{"a key file that is not PEM", dispatchDPoPKeyFileVar, func() error { _, err := dispatchFileKey(write("junk.pem", []byte("junk"))); return err }},
		{"a key on another curve", dispatchDPoPKeyFileVar, func() error { _, err := dispatchFileKey(write("p384.pem", credentialPEM(t, p384))); return err }},
	} {
		err := tc.read()
		if err == nil {
			t.Errorf("%s was read", tc.name)
			continue
		}
		if strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), tc.setting) {
			t.Errorf("the refusal of %s prints its path or does not name %s", tc.name, tc.setting)
		}
	}
}
