//go:build !testhooks

package codegraphbases

import "os"

func reachInstallBoundary(string, string, bool) {}

func syncDirectoryFile(file *os.File) error {
	return file.Sync()
}

func reachRetirementEntryOpened(int) {}
