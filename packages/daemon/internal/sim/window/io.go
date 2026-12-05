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
	"strconv"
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

// fileWindow is a Window as the file holds it: every field of the window, with the path sets
// written as differences. The window's own pathSets field is the deeper of the two of that name,
// so encoding/json writes and reads this one alone and a field added to Window needs nothing
// here.
type fileWindow struct {
	Window
	PathSets []deltaSet `json:"pathSets,omitempty"`
}

// deltaSet is one set of path indices as the file holds it: the set's first index, then the
// difference between each later index and the one before it. A window holds the plain increasing
// indices (Window.PathSets, PathInterner.Intern), so only this encoding and decoding sees the
// differences; the sets of one recorded window are runs of near indices, whose differences are
// small numbers that compress to a fraction of the indices themselves.
type deltaSet []int

// MarshalJSON writes the set's differences. It reads the indices and changes none of them, so the
// window the writer was given keeps its own sets.
func (s deltaSet) MarshalJSON() ([]byte, error) {
	if s == nil {
		return []byte("null"), nil
	}
	// Three bytes an index: a small difference and its comma.
	buf := make([]byte, 0, 3*len(s)+2)
	buf = append(buf, '[')
	previous := 0
	for i, index := range s {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = strconv.AppendInt(buf, int64(index-previous), 10)
		previous = index
	}
	return append(buf, ']'), nil
}

// UnmarshalJSON reads the file's differences and sums them into the plain increasing indices in
// the slice the numbers were decoded into, so the set is held once.
func (s *deltaSet) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	if err := json.Unmarshal(data, (*[]int)(s)); err != nil {
		return err
	}
	indices := *s
	for i := 1; i < len(indices); i++ {
		indices[i] += indices[i-1]
	}
	return nil
}

// deltaSets is a window's path sets for the file to write: each set's own array under the type
// that writes it as differences, so no copy of the indices is made.
func deltaSets(sets [][]int) []deltaSet {
	if len(sets) == 0 {
		return nil
	}
	written := make([]deltaSet, len(sets))
	for i, set := range sets {
		written[i] = set
	}
	return written
}

// plainSets is the path sets a file held as a window holds them: the increasing indices
// UnmarshalJSON summed, each set's own array again.
func plainSets(sets []deltaSet) [][]int {
	if len(sets) == 0 {
		return nil
	}
	plain := make([][]int, len(sets))
	for i, set := range sets {
		plain[i] = set
	}
	return plain
}

// Write encodes w as deterministic gzip-compressed JSON (Format 2) to path, writing via a
// temporary file in path's directory that is renamed into place. It returns the written file's
// lower-case hex sha256 digest and size in bytes.
//
// The compressed bytes are written, hashed and counted as they are made, so that no copy of
// the window's JSON or of the file is held, and each path set's differences are worked out as
// that set is written, so no copy of the indices is held either.
func Write(path string, w Window) (sha256Hex string, size int64, err error) {
	w.Format = Format
	asFile := fileWindow{Window: w, PathSets: deltaSets(w.PathSets)}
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
		if err := json.NewEncoder(gz).Encode(asFile); err != nil {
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
// number other than Format (2) or any unknown JSON field. It returns the decoded Window, whose
// path sets hold the plain increasing indices again, and the file's lower-case hex sha256 digest.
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

	var file fileWindow
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	decodeErr := dec.Decode(&file)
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
	if file.Format != Format {
		return Window{}, "", fmt.Errorf("window: %s has format %d, want %d; build the window again", path, file.Format, Format)
	}
	w := file.Window
	w.PathSets = plainSets(file.PathSets)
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
