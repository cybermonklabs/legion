package main

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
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
	elfNotesLimit       = 4096
)

var elfGoNoteName = []byte("Go\x00\x00")

func contentBuildID(exePath string) (string, bool, error) {
	file, err := elf.Open(exePath)
	if err != nil {
		return "", false, nil
	}
	id, ok := goBuildIDNote(file)
	if err := file.Close(); err != nil {
		return "", false, fmt.Errorf("close the release executable: %w", err)
	}
	return id, ok, nil
}

func goBuildIDNote(file *elf.File) (string, bool) {
	id, ok := sectionGoBuildID(file)
	if !ok {
		return "", false
	}
	if segmentID, ok := segmentGoBuildID(file); !ok || segmentID != id {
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

func segmentGoBuildID(file *elf.File) (string, bool) {
	order := file.ByteOrder
	for _, prog := range file.Progs {
		if prog.Type != elf.PT_NOTE || prog.Filesz < 16 {
			continue
		}
		if prog.Filesz > elfNotesLimit {
			return "", false
		}
		notes := make([]byte, prog.Filesz)
		if _, err := io.ReadFull(prog.Open(), notes); err != nil {
			return "", false
		}
		for at := prog.Off; len(notes) >= 16; {
			if isGoBuildIDNote(order, notes) {
				return wellFormedGoBuildID(order, notes)
			}
			next := at + 12 + (uint64(order.Uint32(notes[0:4]))+3)&^3 + (uint64(order.Uint32(notes[4:8]))+3)&^3
			if prog.Align != 0 {
				next = (next + prog.Align - 1) &^ (prog.Align - 1)
			}
			if next <= at || next-at >= uint64(len(notes)) {
				break
			}
			notes, at = notes[next-at:], next
		}
	}
	return "", false
}

func isGoBuildIDNote(order binary.ByteOrder, note []byte) bool {
	return len(note) >= 16 &&
		order.Uint32(note[0:4]) == uint32(len(elfGoNoteName)) &&
		16+uint64(order.Uint32(note[4:8])) <= uint64(len(note)) &&
		order.Uint32(note[8:12]) == elfGoBuildIDTag &&
		bytes.Equal(note[12:16], elfGoNoteName)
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
