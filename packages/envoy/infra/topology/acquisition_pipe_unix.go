//go:build unix && !darwin && !ios

package topology

import (
	"io"
	"os"
	"syscall"
)

func openAcquisitionFile(path string) (*os.File, bool, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, false, err
	}
	return file, info.Mode()&os.ModeNamedPipe != 0, nil
}

func readAcquisitionContents(file *os.File, namedPipe bool) ([]byte, error) {
	if !namedPipe {
		return io.ReadAll(file)
	}
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(&acquisitionPipe{raw: raw, path: file.Name()})
}

type acquisitionPipe struct {
	raw     syscall.RawConn
	path    string
	started bool
}

func (p *acquisitionPipe) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	var n int
	var readErr error
	waited := false
	err := p.raw.Read(func(fd uintptr) bool {
		for {
			n, readErr = syscall.Read(int(fd), buffer)
			if readErr != syscall.EINTR {
				break
			}
		}
		if readErr == syscall.EAGAIN || readErr == syscall.EWOULDBLOCK ||
			(n == 0 && readErr == nil && !p.started && !waited) {
			waited = true
			return false
		}
		return true
	})
	if err != nil {
		return 0, &os.PathError{Op: "read", Path: p.path, Err: err}
	}
	if readErr != nil {
		return 0, &os.PathError{Op: "read", Path: p.path, Err: readErr}
	}
	if n == 0 {
		return 0, io.EOF
	}
	p.started = true
	return n, nil
}
