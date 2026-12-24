//go:build !unix

package main

import (
	"errors"
	"io/fs"
	"os"
)

func inode(fs.FileInfo) uint64 { return 0 }

func writable(string) error { return nil }

func sameOwner(fileSystem, string, string, string, fs.FileInfo) error { return nil }

func tryLock(*os.File) error {
	return errors.New(noFlock)
}

func unlock(*os.File) {}

func renameReplacing(from, to string) error { return os.Rename(from, to) }
