//go:build !linux

package launcher

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func serveAgentClient(string, *os.File) (func(), error) {
	return nil, errors.New("selected adapter clients need Linux")
}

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

func OpenProbeClient(context.Context, shimwire.HarnessIdentity, []string, io.Writer) (*os.File, error) {
	return nil, errors.New("selected harness execution requires Linux sealed executable descriptors")
}
