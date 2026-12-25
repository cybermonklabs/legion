//go:build !linux

package main

import "io"

// runWatchedGit runs git unwatched: a role's receipts input exists only in a Linux pod.
func runWatchedGit(path string, args, env []string, stderr io.Writer) int {
	return execWrapped("legion git", path, args, env, nil, stderr)
}
