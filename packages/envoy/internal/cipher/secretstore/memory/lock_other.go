//go:build !unix

package memory

import (
	"context"
	"errors"
)

var errNoFileLock = errors.New("the memory store's writer needs a file lock between processes (flock), which this system does not have")

func fileLockMissing() error { return errNoFileLock }

func lockFile(context.Context, string) (unlock func(), err error) { return nil, errNoFileLock }
