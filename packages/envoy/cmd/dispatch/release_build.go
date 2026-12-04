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
	exePath, err := os.Executable()
	build, buildErr := resolveReleaseBuild(buildCommit, exePath)
	// A stamped build can be identified even when the executable cannot be located.
	if buildErr != nil && err != nil {
		return "", fmt.Errorf("locate the release executable: %w", err)
	}
	return build, buildErr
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
