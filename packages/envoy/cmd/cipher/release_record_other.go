//go:build !linux

package main

import (
	"errors"
	"os"
)

// processStart has no /proc to read here, so no record is written: the readers that stop a
// session's processes read /proc too.
func processStart(int) (string, error) { return "", errors.ErrUnsupported }

func lockReleaseRecords(*os.Root) (func(), error) { return nil, errors.ErrUnsupported }
