//go:build privacyharness

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadyPublicationIsCompletePrivateAndDoesNotReplace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ready.json")
	body := []byte("{\"kind\":\"ready\"}\n")
	if err := publishReady(path, body); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatal("published ready file was incomplete")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatal("ready file is not owner-only")
	}
	if err = publishReady(path, []byte("replacement")); !errors.Is(err, os.ErrExist) {
		t.Fatal("a second process replaced the ready file")
	}
	got, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatal("failed publication changed the first ready record")
	}
}
