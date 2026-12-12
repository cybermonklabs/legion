package window

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	inflate "github.com/klauspost/compress/gzip"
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
// the slice the numbers were decoded into, so the set is held once. A set spelled as
// MarshalJSON writes it is read and summed in one walk of its text (plainSet), and any other
// spelling by encoding/json.
func (s *deltaSet) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	if len(data) > 2 && data[0] == '[' && data[len(data)-1] == ']' {
		body := data[1 : len(data)-1]
		if set, plain := plainSet(body, make([]int, 0, bytes.Count(body, []byte{','})+1)); plain {
			*s = set
			return nil
		}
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

// Write encodes w as deterministic gzip-compressed JSON (Format 3) to path, writing via a
// temporary file in path's directory that is renamed into place. It returns the written file's
// lower-case hex sha256 digest and size in bytes.
//
// The JSON goes into the compressor as it is made, and the compressed bytes are written, hashed
// and counted as they are made, so that no copy of the window's JSON or of the file is held, and
// each path set's differences are worked out as that set is written, so no copy of the indices
// is held either.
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
		// The text is what json.Encoder.Encode writes, under the options it encodes with, and the
		// newline it ends the value with: the bytes of the file are the same.
		if err := jsonv2.MarshalWrite(gz, asFile, json.DefaultOptionsV1()); err != nil {
			_ = gz.Close()
			return fmt.Errorf("window: encode %s: %w", path, err)
		}
		if _, err := gz.Write([]byte{'\n'}); err != nil {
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
// number other than Format (3), unknown JSON fields, complete reads out of time
// order or holding zero time, and invalid recorded-fact courses or intervals
// (Repository.CheckCompleteReads, Repository.CheckRecordedFacts). It returns the
// decoded Window and the file's lower-case hex sha256 digest, with path sets
// holding plain increasing indices again.
//
// The file and its JSON text are each read whole into memory, so that the text is read by the
// fast reading of decode.go, and by json/v2 where that reading leaves it (decodeJSON).
func Read(path, expectedSHA256 string) (Window, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return Window{}, "", fmt.Errorf("window: open %s: %w", path, err)
	}
	defer f.Close()
	size := 0
	if info, err := f.Stat(); err == nil && info.Size() < 1<<31 {
		size = int(info.Size())
	}
	raw, err := readAll(f, size)
	if err != nil {
		return Window{}, "", fmt.Errorf("window: read %s: %w", path, err)
	}
	sum := sha256.Sum256(raw)
	gotSHA := hex.EncodeToString(sum[:])

	// The text is inflated by klauspost's reader, which reads a window's stream in about
	// three quarters of the time compress/gzip takes; the writer stays compress/gzip's, whose
	// bytes the file's sha256 is of.
	text, inflateErr := raw, error(nil)
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gz, err := inflate.NewReader(bytes.NewReader(raw))
		if err != nil {
			return Window{}, "", fmt.Errorf("window: gunzip %s: %w", path, err)
		}
		text, inflateErr = readAll(gz, inflatedSize(raw))
	}
	if expectedSHA256 != "" && gotSHA != expectedSHA256 {
		return Window{}, "", fmt.Errorf("window: %s has sha256 %s, want %s", path, gotSHA, expectedSHA256)
	}
	if inflateErr != nil {
		return Window{}, "", fmt.Errorf("window: decode %s: %w", path, inflateErr)
	}
	w, err := decodeJSON(text)
	if err != nil {
		return Window{}, "", fmt.Errorf("window: decode %s: %w", path, err)
	}
	if w.Format != Format {
		return Window{}, "", fmt.Errorf("window: %s has format %d, want %d; build the window again", path, w.Format, Format)
	}
	for _, name := range slices.Sorted(maps.Keys(w.Repositories)) {
		if err := w.Repositories[name].CheckCompleteReads(); err != nil {
			return Window{}, "", fmt.Errorf("window: %s: the repository %s: %w", path, name, err)
		}
		if err := w.Repositories[name].CheckRecordedFacts(); err != nil {
			return Window{}, "", fmt.Errorf("window: %s: the repository %s: %w", path, name, err)
		}
	}
	return w, gotSHA, nil
}

// decodeJSON decodes the JSON text of a window file: by the fast reading where it reads the
// whole text, and by json/v2 otherwise (decodeJSONv2).
func decodeJSON(text []byte) (Window, error) {
	if w, ok := decodeWindow(text); ok {
		return w, nil
	}
	return decodeJSONv2(text)
}

// decodeJSONv2 decodes the JSON text of a window file under the options a json.Decoder that
// disallows unknown fields decodes with, but for its errors, which name the first fault the
// decoding meets.
func decodeJSONv2(text []byte) (Window, error) {
	options := jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.RejectUnknownMembers(true),
		json.ReportErrorsWithLegacySemantics(false))
	dec := jsontext.NewDecoder(bytes.NewReader(text), options)
	var file fileWindow
	if err := jsonv2.UnmarshalDecode(dec, &file, options); err != nil {
		return Window{}, err
	}
	// Ensure no trailing non-whitespace JSON token.
	if _, err := dec.ReadValue(); err != io.EOF {
		return Window{}, errors.New("trailing data after window object")
	}
	w := file.Window
	w.PathSets = plainSets(file.PathSets)
	return w, nil
}

// readAll reads r to its end into one slice, made to hold size bytes and the read that finds
// the end, and grown only where r holds more.
func readAll(r io.Reader, size int) ([]byte, error) {
	buf := make([]byte, 0, size+512)
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// inflatedSize is the length of the text a gzip stream holds, as its trailer gives it (the
// length of the last member, modulo 2³²), bounded by a gibibyte, which a trailer read wrong
// asks no more than.
func inflatedSize(raw []byte) int {
	if len(raw) < 4 {
		return 0
	}
	return int(min(binary.LittleEndian.Uint32(raw[len(raw)-4:]), 1<<30))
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
