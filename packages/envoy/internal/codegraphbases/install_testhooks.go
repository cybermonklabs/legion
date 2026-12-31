//go:build testhooks

package codegraphbases

import "os"

var installBoundary func(staging, base string, renamed bool)

func reachInstallBoundary(staging, base string, renamed bool) {
	if installBoundary != nil {
		installBoundary(staging, base, renamed)
	}
}

var directorySyncForTest func(*os.File) error

func syncDirectoryFile(file *os.File) error {
	if directorySyncForTest != nil {
		return directorySyncForTest(file)
	}
	return file.Sync()
}

var retirementEntryOpened func(fd int)

func reachRetirementEntryOpened(fd int) {
	if retirementEntryOpened != nil {
		retirementEntryOpened(fd)
	}
}
