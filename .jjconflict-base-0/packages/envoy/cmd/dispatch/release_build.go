package main

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
)

var releaseCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func releaseBuild() (string, error) {
	return resolveReleaseBuild(buildCommit, os.Executable)
}

func resolveReleaseBuild(commit string, executable func() (string, error)) (string, error) {
	if releaseCommitPattern.MatchString(commit) {
		return commit, nil
	}
	exePath, err := executable()
	if err != nil {
		return "", fmt.Errorf("locate the release executable: %w", err)
	}
	return identifyReleaseExecutable(exePath)
}

func identifyReleaseExecutable(exePath string) (string, error) {
	id, ok, err := contentBuildID(exePath)
	if err != nil {
		return "", err
	}
	if ok {
		return id, nil
	}
	return hashReleaseExecutable(exePath)
}

var contentBuildIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{20}(/[A-Za-z0-9_-]{20}){3}$`)

const rulesGoPlaceholderBuildID = "00000000000000000000/00000000000000000000/00000000000000000000/00000000000000000000"

const (
	elfGoBuildIDSection = ".note.go.buildid"
	elfGoBuildIDTag     = 4
	elfGNUBuildIDTag    = 3
	elfNotesLimit       = 4096
	elfHeadersWindow    = 32 * 1024
)

var (
	elfGoNoteName  = []byte("Go\x00\x00")
	elfGNUNoteName = []byte("GNU\x00")
)

func contentBuildID(exePath string) (string, bool, error) {
	exe, err := os.Open(exePath)
	if err != nil {
		return "", false, nil
	}
	id, ok := goBuildIDNote(exe)
	if err := exe.Close(); err != nil {
		return "", false, fmt.Errorf("close the release executable: %w", err)
	}
	return id, ok, nil
}

func goBuildIDNote(exe *os.File) (string, bool) {
	file, err := elf.NewFile(exe)
	if err != nil {
		return "", false
	}
	id, ok := sectionGoBuildID(file)
	if !ok {
		return "", false
	}
	if segmentID, ok := segmentGoBuildID(exe); !ok || segmentID != id {
		return "", false
	}
	return id, true
}

func sectionGoBuildID(file *elf.File) (string, bool) {
	section := file.Section(elfGoBuildIDSection)
	if section == nil || section.Type != elf.SHT_NOTE || section.Size > elfNotesLimit {
		return "", false
	}
	note, err := section.Data()
	if err != nil {
		return "", false
	}
	return wellFormedGoBuildID(file.ByteOrder, note)
}

func segmentGoBuildID(exe *os.File) (string, bool) {
	headers := make([]byte, elfHeadersWindow)
	if _, err := exe.ReadAt(headers, 0); err != nil && !errors.Is(err, io.EOF) {
		return "", false
	}
	switch elf.Class(headers[elf.EI_CLASS]) {
	case elf.ELFCLASS32:
		clear(headers[32:36])
		clear(headers[48:50])
	case elf.ELFCLASS64:
		clear(headers[40:48])
		clear(headers[60:62])
	}
	file, err := elf.NewFile(bytes.NewReader(headers))
	if err != nil {
		return "", false
	}
	order := file.ByteOrder
	for _, prog := range file.Progs {
		if prog.Type != elf.PT_NOTE || prog.Filesz < 16 {
			continue
		}
		if prog.Filesz > elfNotesLimit {
			return "", false
		}
		notes, ok := progNotes(exe, headers, prog)
		if !ok {
			return "", false
		}
		for filesz, at := prog.Filesz, prog.Off; filesz >= 16; {
			if isGoBuildIDNote(order, notes) {
				return wellFormedGoBuildID(order, notes)
			}
			if gnuNoteDescriptorWraps(order, notes) {
				return "", false
			}
			size := uint64(12 + (order.Uint32(notes[0:4])+3)&^3 + (order.Uint32(notes[4:8])+3)&^3)
			if filesz <= size {
				break
			}
			at += size
			if prog.Align != 0 {
				aligned := (at + prog.Align - 1) &^ (prog.Align - 1)
				if aligned < at {
					return "", false
				}
				size, at = size+aligned-at, aligned
			}
			if size == 0 || size > filesz {
				return "", false
			}
			filesz, notes = filesz-size, notes[size:]
		}
	}
	return "", false
}

func progNotes(exe *os.File, headers []byte, prog *elf.Prog) ([]byte, bool) {
	end := prog.Off + prog.Filesz
	if end < prog.Off {
		return nil, false
	}
	if end < uint64(len(headers)) {
		return headers[prog.Off:end], true
	}
	if prog.Off > math.MaxInt64 {
		return nil, false
	}
	notes := make([]byte, prog.Filesz)
	if _, err := exe.ReadAt(notes, int64(prog.Off)); err != nil {
		return nil, false
	}
	return notes, true
}

func isGoBuildIDNote(order binary.ByteOrder, note []byte) bool {
	return len(note) >= 16 &&
		order.Uint32(note[0:4]) == uint32(len(elfGoNoteName)) &&
		16+order.Uint32(note[4:8]) <= uint32(len(note)) &&
		order.Uint32(note[8:12]) == elfGoBuildIDTag &&
		bytes.Equal(note[12:16], elfGoNoteName)
}

func gnuNoteDescriptorWraps(order binary.ByteOrder, note []byte) bool {
	return order.Uint32(note[0:4]) == uint32(len(elfGNUNoteName)) &&
		16+order.Uint32(note[4:8]) < 16 &&
		order.Uint32(note[8:12]) == elfGNUBuildIDTag &&
		bytes.Equal(note[12:16], elfGNUNoteName)
}

func wellFormedGoBuildID(order binary.ByteOrder, note []byte) (string, bool) {
	if !isGoBuildIDNote(order, note) {
		return "", false
	}
	descSize := uint64(order.Uint32(note[4:8]))
	if (descSize+3)&^3 > uint64(len(note)-16) {
		return "", false
	}
	id := string(note[16 : 16+descSize])
	if !contentBuildIDPattern.MatchString(id) || id == rulesGoPlaceholderBuildID {
		return "", false
	}
	return id, true
}

func hashReleaseExecutable(exePath string) (string, error) {
	file, err := os.Open(exePath)
	if err != nil {
		return "", fmt.Errorf("open the release executable: %w", err)
	}
	digest := sha256.New()
	_, err = io.Copy(digest, file)
	closeErr := file.Close()
	if err != nil {
		return "", fmt.Errorf("hash the release executable: %w", err)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close the release executable: %w", closeErr)
	}
	var sum [sha256.Size]byte
	return hex.EncodeToString(digest.Sum(sum[:0])), nil
}
