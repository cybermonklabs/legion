//go:build !linux

package launcher

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func sealHarness(path, digest string) (*os.File, os.FileInfo, error) {
	return nil, nil, errors.New("selected harness execution requires Linux sealed executable descriptors")
}

func sealHarnessFile(source *os.File, digest string) (*os.File, os.FileInfo, error) {
	return nil, nil, errors.New("selected harness execution requires Linux sealed executable descriptors")
}

func (*manager) prepareClient(context.Context, shimwire.HarnessIdentity, []string, io.Writer) (*os.File, os.FileInfo, error) {
	return nil, nil, errors.New("selected harness execution requires Linux sealed executable descriptors")
}

func RunClient(context.Context, []string, io.Writer, io.Writer) error {
	return errors.New("selected harness execution requires Linux sealed executable descriptors")
}
