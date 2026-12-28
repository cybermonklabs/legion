package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"time"
)

var releaseCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func releaseBuild() (string, error) {
	started := time.Now()
	id, err := resolveReleaseBuild(buildCommit, os.Executable)
	slog.Info("mp_phase_child", "stage", "release-identity", "stamped", releaseCommitPattern.MatchString(buildCommit),
		"duration_ns", time.Since(started).Nanoseconds(), "error", err)
	return id, err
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
