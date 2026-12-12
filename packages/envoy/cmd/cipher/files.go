// packages/envoy/cmd/cipher/files.go
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/redact"
)

// readTrimmed reads the file at path whole and answers its text with surrounding white space
// removed, naming path in any error.
func readTrimmed(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// readProjectedToken reads and trims a projected token from the file that flag names.
// It refuses an empty value and keeps no token between calls.
// Each call reads the file again because the kubelet rotates projected tokens.
//
// Errors name flag, never path. A person can paste a credential where a file path belongs.
// redact.File removes the path from system errors too.
// A caller given a token file either sends a token or makes no request.
func readProjectedToken(path, flag string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the file %s names: %w", flag, redact.File(err))
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("the token file " + flag + " names is empty")
	}
	return token, nil
}

// writeFileAtomic writes data to path by renaming a finished temporary file into place, so no
// reader ever sees path half-written: a launcher writes key.pem and enrollment into a box's key
// directory while a call inside the box is already waiting for each to appear (awaitEnrollment),
// and that call must read a whole key or none. internal/cipherclient keeps its own copy for the
// sign-in records it writes, which is the one other place in this repository that needs it: two
// short copies cost less than a general file-writing helper exported across a package boundary
// for one caller each. The file it writes is 0600.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once the rename has taken it
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
