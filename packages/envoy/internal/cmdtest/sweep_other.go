//go:build !unix

package cmdtest

import (
	"os"
	"strconv"
)

func makeProcessDir() (dir string, release func(), err error) {
	dir, err = os.MkdirTemp("", processDirPrefix+strconv.Itoa(os.Getpid())+"-")
	return dir, func() {}, err
}

func removeBuildsOfEndedProcesses() {}
