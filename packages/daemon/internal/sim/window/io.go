package window

import (
	"bufio"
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

// WriteFile writes what write puts into the file to path, through a temporary file in path's
// directory that is renamed into place, making path's directory where it is missing and
// leaving the file readable by all. what names the writer in a refusal of the directory, of
// the temporary file or of the rename ("window", "fit"); a refusal of write's own is answered
// as write gave it. No temporary file is left behind, however the write ended.
func WriteFile(what, path string, write func(file io.Writer) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("%s: mkdir %s: %w", what, dir, err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("%s: create temp for %s: %w", what, path, err)
	}
	tmpName := tmp.Name()
	if err := write(tmp); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	err = tmp.Chmod(0o644)
	if closed := tmp.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("%s: write %s: %w", what, path, err)
	}
	return nil
}

// Write encodes w as deterministic gzip-compressed JSON (Format 1) to path, writing via a
// temporary file in path's directory that is renamed into place. It returns the written file's
// lower-case hex sha256 digest and size in bytes.
//
// The compressed bytes are written, hashed and counted as they are made, so that no copy of
// the window's JSON or of the file is held.
func Write(path string, w Window) (sha256Hex string, size int64, err error) {
	w.Format = Format
	digest := sha256.New()
	written := &countingWriter{}
	err = WriteFile("window", path, func(file io.Writer) error {
		buffered := bufio.NewWriterSize(file, 1<<20)
		gz, err := gzip.NewWriterLevel(io.MultiWriter(buffered, digest, written), gzip.BestCompression)
		if err != nil {
			return fmt.Errorf("window: gzip writer for %s: %w", path, err)
		}
		// Deterministic gzip header: zero ModTime and empty Name so identical windows hash identically.
		gz.Header = gzip.Header{OS: 255}
		// Encode writes what Marshal gives and a newline after it, HTML escaped as Marshal
		// escapes it: the bytes of the file are the same.
		if err := json.NewEncoder(gz).Encode(w); err != nil {
			_ = gz.Close()
			return fmt.Errorf("window: encode %s: %w", path, err)
		}
		if err := gz.Close(); err != nil {
			return fmt.Errorf("window: finish gzip %s: %w", path, err)
		}
		if err := buffered.Flush(); err != nil {
			return fmt.Errorf("window: write %s: %w", path, err)
		}
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(digest.Sum(nil)), written.count, nil
}

// countingWriter counts the bytes written through it and keeps none of them.
type countingWriter struct{ count int64 }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.count += int64(len(p))
	return len(p), nil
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
