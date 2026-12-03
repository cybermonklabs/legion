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

// releaseBuild identifies the release a pass receipt applies to. Unlike processBuild, an
// unstamped binary has the same release build ID across runs.
func releaseBuild() (string, error) {
	if releaseCommitPattern.MatchString(buildCommit) {
		return buildCommit, nil
	}
	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the release executable: %w", err)
	}
	return hashReleaseExecutable(exePath)
}

func resolveReleaseBuild(commit, exePath string) (string, error) {
	if releaseCommitPattern.MatchString(commit) {
		return commit, nil
	}
	return hashReleaseExecutable(exePath)
}

func hashReleaseExecutable(exePath string) (string, error) {
	file, err := os.Open(exePath)
	if err != nil {
		return "", fmt.Errorf("open the release executable: %w", err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("hash the release executable: %w", err)
	}
	var sum [sha256.Size]byte
	return hex.EncodeToString(digest.Sum(sum[:0])), nil
}
