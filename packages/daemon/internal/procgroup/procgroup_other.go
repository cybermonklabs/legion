//go:build !linux

package procgroup

func leaderExited(int) bool { return false }
