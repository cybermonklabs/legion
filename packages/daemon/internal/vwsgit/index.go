package vwsgit

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	indexHeaderSize = 12
	entryPathOffset = 62
	entryModeOffset = 24
	entryOIDOffset  = 40
	gitlinkMode     = 0o160000
)

var be = binary.BigEndian

// ErrMissingIndex reports that the worktree has no index yet.
var ErrMissingIndex = errors.New("Git index is missing")

// ErrUnsupportedIndex reports a Git index format that only native Git can read.
var ErrUnsupportedIndex = errors.New("unsupported Git index")

type indexEntry struct {
	path   string
	offset int
	flags  uint16
}

type indexExtension struct {
	kind string
	body []byte
}

type gitIndex struct {
	entries []indexEntry
	prefix  []byte
	exts    []indexExtension
}

func parseIndex(data []byte) (gitIndex, error) {
	var index gitIndex
	if len(data) < indexHeaderSize+sha1.Size || string(data[:4]) != "DIRC" {
		return index, fmt.Errorf("invalid Git index header")
	}
	version, count := be.Uint32(data[4:]), int(be.Uint32(data[8:]))
	if version < 2 || version > 4 {
		return index, fmt.Errorf("unknown Git index version %d", version)
	}
	body := data[:len(data)-sha1.Size]
	checksum := sha1.Sum(body)
	if !bytes.Equal(checksum[:], data[len(body):]) {
		return index, fmt.Errorf("invalid or unsupported Git index checksum")
	}
	if count > (len(body)-indexHeaderSize)/64 || count < 0 {
		return index, fmt.Errorf("invalid Git index entry count %d", count)
	}
	if version == 4 {
		return index, fmt.Errorf("%w version %d", ErrUnsupportedIndex, version)
	}
	index.entries = make([]indexEntry, 0, count)
	pos := indexHeaderSize
	for range count {
		if len(body)-pos < entryPathOffset {
			return index, fmt.Errorf("truncated Git index entry")
		}
		entry := body[pos:]
		flags := be.Uint16(entry[60:])
		pathStart := entryPathOffset
		if flags&0x4000 != 0 {
			if version != 3 || len(entry) < pathStart+2 || be.Uint16(entry[pathStart:])&^uint16(0x6000) != 0 {
				return index, fmt.Errorf("unsupported extended Git index flags")
			}
			pathStart += 2
		}
		nameLength := bytes.IndexByte(entry[pathStart:], 0)
		if nameLength < 0 || int(flags&0x0fff) != min(nameLength, 0x0fff) {
			return index, fmt.Errorf("invalid Git index pathname length")
		}
		end := pathStart + nameLength
		width := (end + 8) &^ 7
		if width > len(entry) || !allZero(entry[end:width]) {
			return index, fmt.Errorf("invalid Git index entry padding")
		}
		path := string(entry[pathStart:end])
		if !relativePath(path) || internalPath(path) || !validMode(be.Uint32(entry[entryModeOffset:])) {
			return index, fmt.Errorf("unsupported Git index entry %q", path)
		}
		if previous := len(index.entries) - 1; previous >= 0 {
			last := index.entries[previous]
			if last.path > path || (last.path == path && last.flags&0x3000 >= flags&0x3000) {
				return index, fmt.Errorf("out-of-order Git index entry %q", path)
			}
		}
		index.entries = append(index.entries, indexEntry{path, pos, flags})
		pos += width
	}
	index.prefix = body[:pos]
	seen := make(map[string]bool)
	for pos < len(body) {
		if len(body)-pos < 8 {
			return index, fmt.Errorf("truncated Git index extension header")
		}
		name, size := string(body[pos:pos+4]), int(be.Uint32(body[pos+4:]))
		pos += 8
		if size < 0 || size > len(body)-pos || seen[name] {
			return index, fmt.Errorf("invalid Git index extension %q", name)
		}
		if name[0] < 'A' || name[0] > 'Z' {
			return index, fmt.Errorf("unsupported Git index extension %q", name)
		}
		seen[name] = true
		index.exts = append(index.exts, indexExtension{name, body[pos : pos+size]})
		pos += size
	}
	return index, nil
}

func validMode(mode uint32) bool {
	switch mode {
	case 0o100644, 0o100755, 0o120000, gitlinkMode:
		return true
	}
	return false
}

func allZero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}

func (i gitIndex) extension(name string) []byte {
	for _, ext := range i.exts {
		if ext.kind == name {
			return ext.body
		}
	}
	return nil
}

func (i gitIndex) clearStat() bool {
	changed := false
	for _, entry := range i.entries {
		beforeMode := i.prefix[entry.offset : entry.offset+entryModeOffset]
		afterMode := i.prefix[entry.offset+entryModeOffset+4 : entry.offset+entryOIDOffset]
		if !allZero(beforeMode) || !allZero(afterMode) {
			clear(beforeMode)
			clear(afterMode)
			changed = true
		}
	}
	return changed
}

func (i gitIndex) encode(rebuild bool, extensions ...indexExtension) []byte {
	out := make([]byte, 0, len(i.prefix)+sha1.Size)
	out = append(out, i.prefix...)
	for _, ext := range i.exts {
		if rebuild {
			switch ext.kind {
			case "FSMN", "UNTR", "EOIE", "IEOT":
				continue
			}
		}
		out = appendExtension(out, ext)
	}
	for _, ext := range extensions {
		out = appendExtension(out, ext)
	}
	checksum := sha1.Sum(out)
	return append(out, checksum[:]...)
}

func appendExtension(out []byte, ext indexExtension) []byte {
	out = append(out, ext.kind...)
	out = be.AppendUint32(out, uint32(len(ext.body)))
	return append(out, ext.body...)
}

func monitorToken(body []byte, entries int) string {
	if len(body) < 5 || be.Uint32(body) != 2 {
		return ""
	}
	token, bitmap, ok := bytes.Cut(body[4:], []byte{0})
	if !ok || len(bitmap) < 4 || int(be.Uint32(bitmap)) != len(bitmap)-4 || !validBitmap(bitmap[4:], entries) {
		return ""
	}
	return string(token)
}

func monitorExtension(token string, dirty []int) indexExtension {
	bitmap := encodeBitmap(dirty)
	body := be.AppendUint32(nil, 2)
	body = append(body, token...)
	body = append(body, 0)
	body = be.AppendUint32(body, uint32(len(bitmap)))
	return indexExtension{"FSMN", append(body, bitmap...)}
}

func encodeBitmap(positions []int) []byte {
	bits := 0
	if len(positions) != 0 {
		bits = positions[len(positions)-1] + 1
	}
	words := (bits + 63) / 64
	out := make([]byte, 8*(words+1)+12)
	be.PutUint32(out, uint32(bits))
	be.PutUint32(out[4:], uint32(words+1))
	be.PutUint64(out[8:], uint64(words)<<33)
	for _, pos := range positions {
		offset := 16 + 8*(pos/64) + 7 - (pos%64)/8
		out[offset] |= 1 << (pos % 8)
	}
	return out
}

func validBitmap(body []byte, maxBits int) bool {
	if len(body) < 20 || uint64(be.Uint32(body)) > uint64(maxBits) {
		return false
	}
	bits, words := uint64(be.Uint32(body)), uint64(be.Uint32(body[4:]))
	if words == 0 || words*8+12 != uint64(len(body)) {
		return false
	}
	last, expanded := uint64(0), uint64(0)
	for pos := uint64(0); pos < words; {
		last = pos
		rlw := be.Uint64(body[8+8*pos:])
		run, literals := (rlw>>1)&0xffffffff, rlw>>33
		if literals > words-pos-1 {
			return false
		}
		expanded += run + literals
		if expanded > (bits+63)/64 {
			return false
		}
		if tail := bits % 64; tail != 0 && expanded == (bits+63)/64 {
			if literals == 0 {
				if run != 0 && rlw&1 != 0 {
					return false
				}
			} else if be.Uint64(body[8+8*(pos+literals):])>>tail != 0 {
				return false
			}
		}
		pos += 1 + literals
	}
	return expanded == (bits+63)/64 && uint64(be.Uint32(body[len(body)-4:])) == last
}

type lockedIndex struct {
	file *os.File
	path string
	done bool
}

func lockIndex(gitDir string) (*lockedIndex, error) {
	path := filepath.Join(gitDir, "index")
	f, err := os.OpenFile(path+".lock", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return nil, fmt.Errorf("lock Git index: %w", err)
	}
	return &lockedIndex{file: f, path: path}, nil
}

func (l *lockedIndex) close() {
	if !l.done {
		_ = l.file.Close()
		_ = os.Remove(l.file.Name())
	}
}

// CheckIndex checks the worktree index without taking an index lock or changing it.
func CheckIndex(gitDir string) error {
	_, _, err := readIndex(filepath.Join(gitDir, "index"))
	if err != nil {
		return fmt.Errorf("read virtual Git index: %w", err)
	}
	return nil
}

func readIndex(path string) (gitIndex, os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return gitIndex{}, 0, indexFileError(err)
	}
	if !info.Mode().IsRegular() {
		return gitIndex{}, 0, fmt.Errorf("Git index %q is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return gitIndex{}, 0, indexFileError(err)
	}
	index, err := parseIndex(data)
	return index, info.Mode().Perm(), err
}

func indexFileError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %v", ErrMissingIndex, err)
	}
	return err
}

func (l *lockedIndex) read() (gitIndex, error) {
	index, mode, err := readIndex(l.path)
	if err != nil {
		return index, err
	}
	return index, l.file.Chmod(mode)
}

func (l *lockedIndex) commit(data []byte) error {
	if _, err := l.file.Write(data); err != nil {
		return err
	}
	if err := l.file.Sync(); err != nil {
		return err
	}
	if err := l.file.Close(); err != nil {
		return err
	}
	if err := os.Rename(l.file.Name(), l.path); err != nil {
		return err
	}
	l.done = true
	return nil
}
