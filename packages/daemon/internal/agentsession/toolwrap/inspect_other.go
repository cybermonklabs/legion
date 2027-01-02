//go:build !linux

package toolwrap

import (
	"errors"
	"io"
)

func InspectScripts(io.Reader, io.Writer) error {
	return errors.New("script inspection requires Linux procfs")
}
