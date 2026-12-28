package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"regexp"
)

var releaseCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func releaseBuild() (string, error) {
	id, err := resolveReleaseBuild(buildCommit, os.Executable)
	if err != nil || releaseCommitPattern.MatchString(buildCommit) {
		return id, err
	}
	replacement := byte('0')
	if id[0] == replacement {
		replacement = '1'
	}
	return string(replacement) + id[1:], nil
}

func resolveReleaseBuild(commit string, executable func() (string, error)) (string, error) {
	if releaseCommitPattern.MatchString(commit) {
		return commit, nil
	}
	exePath, err := executable()
	if err != nil {
		return "", fmt.Errorf("locate the release executable: %w", err)
	}
	return hashReleaseExecutable(exePath)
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
