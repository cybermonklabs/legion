package hooks

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

func nodeReadFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, kit.NodeError(err, "open", path, "")
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		return nil, kit.NodeError(err, "read", "", "")
	}
	return content, nil
}

func nodeReadDir(dir string) ([]string, error) {
	file, err := os.Open(dir)
	if err != nil {
		return nil, kit.NodeError(err, "scandir", dir, "")
	}
	defer file.Close()
	names, err := file.Readdirnames(-1)
	if err != nil {
		return nil, kit.NodeError(err, "scandir", dir, "")
	}
	return names, nil
}

func nodeWriteFile(path string, content []byte, flag int, mode fs.FileMode) error {
	file, err := os.OpenFile(path, flag, mode)
	if err != nil {
		return kit.NodeError(err, "open", path, "")
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return kit.NodeError(err, "write", "", "")
	}
	if err := file.Close(); err != nil {
		return kit.NodeError(err, "close", "", "")
	}
	return nil
}

func nodeRename(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return kit.NodeError(err, "rename", from, to)
	}
	return nil
}

func nodeAccess(path string) error {
	if err := syscall.Access(path, 0); err != nil {
		return kit.NodeError(err, "access", path, "")
	}
	return nil
}

func isNotExist(err error) bool {
	return kit.HasErrnoCode(err, "ENOENT") || errors.Is(err, fs.ErrNotExist)
}
