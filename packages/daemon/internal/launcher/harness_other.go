//go:build !linux

package launcher

import (
	"errors"
	"os"
)

func sealHarness(path, digest string) (*os.File, os.FileInfo, error) {
	return nil, nil, errors.New("selected harness execution requires Linux sealed executable descriptors")
}

func sealHarnessFile(source *os.File, digest string) (*os.File, os.FileInfo, error) {
	return nil, nil, errors.New("selected harness execution requires Linux sealed executable descriptors")
}
