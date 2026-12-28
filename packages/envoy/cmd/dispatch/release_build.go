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
	section := file.Section(elfGoBuildIDSection)
	if section == nil || section.Type != elf.SHT_NOTE || section.Size > 4096 {
		return "", false
	}
	note, err := section.Data()
	if err != nil || len(note) < 12+len(elfGoNoteName) {
		return "", false
	}
	order := binary.ByteOrder(binary.LittleEndian)
	nameSize, descSize, tag := order.Uint32(note[0:4]), order.Uint32(note[4:8]), order.Uint32(note[8:12])
	if nameSize != uint32(len(elfGoNoteName)) || tag != elfGoBuildIDTag || !bytes.Equal(note[12:16], elfGoNoteName) {
		return "", false
	}
	desc := note[16:]
	if (uint64(descSize)+3)&^3 > uint64(len(desc)) {
		return "", false
	}
	id := string(desc[:descSize])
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
