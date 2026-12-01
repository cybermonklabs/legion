package window

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Write encodes w as deterministic gzip-compressed JSON (Format 1) to path, writing via a
// temporary file in path's directory that is renamed into place. It returns the written file's
// lower-case hex sha256 digest and size in bytes.
func Write(path string, w Window) (sha256Hex string, size int64, err error) {
	w.Format = Format
	data, err := json.Marshal(w)
	if err != nil {
		return "", 0, fmt.Errorf("window: encode %s: %w", path, err)
	}
	data = append(data, '\n')

	var compressed bytes.Buffer
	gz, err := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if err != nil {
		return "", 0, fmt.Errorf("window: gzip writer for %s: %w", path, err)
	}
	// Deterministic gzip header: zero ModTime and empty Name so identical windows hash identically.
	gz.Header = gzip.Header{OS: 255}
	if _, err := gz.Write(data); err != nil {
		_ = gz.Close()
		return "", 0, fmt.Errorf("window: compress %s: %w", path, err)
	}
	if err := gz.Close(); err != nil {
		return "", 0, fmt.Errorf("window: finish gzip %s: %w", path, err)
	}

	out := compressed.Bytes()
	sum := sha256.Sum256(out)
	digest := hex.EncodeToString(sum[:])

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, fmt.Errorf("window: mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return "", 0, fmt.Errorf("window: create temp for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	_, err = tmp.Write(out)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if closed := tmp.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return "", 0, fmt.Errorf("window: write %s: %w", path, err)
	}
	return digest, int64(len(out)), nil
}

// Read reads a window file from path (either gzip-compressed JSON or uncompressed JSON), checks
// its sha256 against expectedSHA256 when expectedSHA256 is non-empty, and refuses any format
// number other than Format (1) or any unknown JSON field. It returns the decoded Window and the
// file's lower-case hex sha256 digest.
func Read(path, expectedSHA256 string) (Window, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return Window{}, "", fmt.Errorf("window: open %s: %w", path, err)
	}
	defer f.Close()

	hasher := sha256.New()
	tee := io.TeeReader(f, hasher)
	br := bufio.NewReader(tee)

	magic, err := br.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return Window{}, "", fmt.Errorf("window: read %s: %w", path, err)
	}

	var reader io.Reader = br
	var gz *gzip.Reader
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err = gzip.NewReader(br)
		if err != nil {
			return Window{}, "", fmt.Errorf("window: gunzip %s: %w", path, err)
		}
		defer gz.Close()
		reader = gz
	}

	var w Window
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	decodeErr := dec.Decode(&w)
	if decodeErr == nil {
		// Ensure no trailing non-whitespace JSON token.
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			decodeErr = errors.New("trailing data after window object")
		}
	}
	if gz != nil {
		// Drain gzip trailer and any remaining bytes so hasher hashes the entire file.
		_, _ = io.Copy(io.Discard, gz)
	}
	if _, err := io.Copy(io.Discard, br); err != nil {
		return Window{}, "", fmt.Errorf("window: hash %s: %w", path, err)
	}

	gotSHA := hex.EncodeToString(hasher.Sum(nil))
	if expectedSHA256 != "" && gotSHA != expectedSHA256 {
		return Window{}, "", fmt.Errorf("window: %s has sha256 %s, want %s", path, gotSHA, expectedSHA256)
	}
	if decodeErr != nil {
		return Window{}, "", fmt.Errorf("window: decode %s: %w", path, decodeErr)
	}
	if w.Format != Format {
		return Window{}, "", fmt.Errorf("window: %s has format %d, want %d", path, w.Format, Format)
	}
	return w, gotSHA, nil
}

// SHA256 computes the lower-case hex sha256 digest and byte size of the file at path.
func SHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("window: open %s: %w", path, err)
	}
	defer f.Close()

	hasher := sha256.New()
	n, err := io.Copy(hasher, f)
	if err != nil {
		return "", 0, fmt.Errorf("window: hash %s: %w", path, err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), n, nil
}
