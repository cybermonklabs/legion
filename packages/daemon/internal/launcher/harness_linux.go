//go:build linux

package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func sealHarness(path, digest string) (_ *os.File, _ os.FileInfo, failed error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	source := os.NewFile(uintptr(fd), path)
	defer source.Close()
	return sealHarnessFile(source, digest)
}

func sealHarnessFile(source *os.File, digest string) (_ *os.File, _ os.FileInfo, failed error) {
	if info, err := source.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxExecutableSize {
		return nil, nil, errors.New("selected harness source is not a bounded regular executable")
	}
	name := strings.TrimPrefix(harnessMemfdPrefix, "/memfd:") + digest
	fd, err := unix.MemfdCreate(name, unix.MFD_ALLOW_SEALING|unix.MFD_CLOEXEC)
	if err != nil {
		return nil, nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer func() {
		if failed != nil {
			_ = file.Close()
		}
	}()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(source, maxExecutableSize+1))
	if err != nil {
		return nil, nil, err
	}
	if size > maxExecutableSize || hex.EncodeToString(hash.Sum(nil)) != digest {
		return nil, nil, errors.New("selected harness executable does not match the selected SHA-256")
	}
	if err := file.Chmod(0o555); err != nil {
		return nil, nil, err
	}
	seals := unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
	if _, err := unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, seals); err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	return file, info, err
}
