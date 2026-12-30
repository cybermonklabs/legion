//go:build !linux

package main

import (
	"errors"
	"os"
)

// processStart, pidNamespace and procShowsOwnPIDs have no /proc to read here, so no record is
// written: the readers that stop a session's processes read /proc too.
func processStart(int) (string, error) { return "", errors.ErrUnsupported }

func pidNamespace() (string, error) { return "", errors.ErrUnsupported }

func procShowsOwnPIDs(int) error { return errors.ErrUnsupported }

func lockReleaseRecords(*os.Root) (func(), error) { return nil, errors.ErrUnsupported }
