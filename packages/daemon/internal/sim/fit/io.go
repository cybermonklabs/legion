package fit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// WriteModels writes the models as JSON to path, through a temporary file in path's directory
// that is renamed into place, and answers the written file's lower-case hex sha256 and its
// size in bytes.
func WriteModels(path string, m Models) (sha256Hex string, size int64, err error) {
	m.Format = Format
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", 0, fmt.Errorf("fit: encode %s: %w", path, err)
	}
	data = append(data, '\n')
	sum := sha256.Sum256(data)

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, fmt.Errorf("fit: mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return "", 0, fmt.Errorf("fit: create temp for %s: %w", path, err)
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if closed := tmp.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		os.Remove(name)
		return "", 0, fmt.Errorf("fit: write %s: %w", path, err)
	}
	return hex.EncodeToString(sum[:]), int64(len(data)), nil
}

// ReadModels reads a models file, refusing any format number other than Format, any field it
// does not know, and anything after the one object the file holds, as a window file's reader
// does (window.Read).
func ReadModels(path string) (Models, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Models{}, fmt.Errorf("fit: read %s: %w", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var m Models
	if err := decoder.Decode(&m); err != nil {
		return Models{}, fmt.Errorf("fit: read %s: %w", path, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Models{}, fmt.Errorf("fit: read %s: trailing data after the models object", path)
	}
	if m.Format != Format {
		return Models{}, fmt.Errorf("fit: %s is of format %d, and this build reads format %d", path, m.Format, Format)
	}
	return m, nil
}
