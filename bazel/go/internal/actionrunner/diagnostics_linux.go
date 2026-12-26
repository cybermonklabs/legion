package main

import (
	"os"
	"syscall"
)

const diagnosticPathOnly = 0x200000

func openDiagnosticRoot(path string) (*os.File, error) {
	fd, err := syscall.Open(path, diagnosticPathOnly|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	entry := os.NewFile(uintptr(fd), "coverage-root-entry")
	defer entry.Close()
	metadata, err := readDiagnosticMetadata(entry)
	if err != nil {
		return nil, err
	}
	if !metadata.mode.IsDir() {
		return nil, syscall.ENOTDIR
	}
	return openDiagnosticDirectory(entry)
}

func openDiagnosticEntry(parent *os.File, name string) (*os.File, error) {
	fd, err := syscall.Openat(int(parent.Fd()), name, diagnosticPathOnly|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "coverage-entry"), nil
}

func openDiagnosticDirectory(entry *os.File) (*os.File, error) {
	fd, err := syscall.Openat(int(entry.Fd()), ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "coverage-directory"), nil
}

func readDiagnosticMetadata(file *os.File) (diagnosticMetadata, error) {
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(file.Fd()), &stat); err != nil {
		return diagnosticMetadata{}, err
	}
	var mode os.FileMode
	switch stat.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
	case syscall.S_IFDIR:
		mode = os.ModeDir
	case syscall.S_IFLNK:
		mode = os.ModeSymlink
	default:
		mode = os.ModeIrregular
	}
	metadata := diagnosticMetadata{mode: mode, device: uint64(stat.Dev)}
	if stat.Size > 0 {
		metadata.logicalBytes = uint64(stat.Size)
	}
	if stat.Blocks > 0 {
		metadata.allocatedBytes = uint64(stat.Blocks) * 512
	}
	return metadata, nil
}

func readFilesystem(root *os.File) (filesystemReading, error) {
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(root.Fd()), &stat); err != nil {
		return filesystemReading{}, err
	}
	var filesystem syscall.Statfs_t
	if err := syscall.Fstatfs(int(root.Fd()), &filesystem); err != nil {
		return filesystemReading{}, err
	}
	return filesystemReading{
		device:          uint64(stat.Dev),
		filesystemType:  uint64(filesystem.Type),
		blockSize:       uint64(filesystem.Bsize),
		freeBlocks:      uint64(filesystem.Bfree),
		availableBlocks: uint64(filesystem.Bavail),
		freeInodes:      uint64(filesystem.Ffree),
	}, nil
}
