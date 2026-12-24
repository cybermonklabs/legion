package fileerr

import (
	"errors"
	"io/fs"
	"syscall"
)

func Class(err error) string {
	var pathErr *fs.PathError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "it does not exist"
	case errors.Is(err, fs.ErrPermission):
		return "permission is denied"
	case errors.As(err, &pathErr) && errors.Is(pathErr.Err, syscall.EISDIR):
		return "it is a directory"
	}
	return "it could not be read"
}

func Err(err error) error { return classed{err} }

type classed struct{ err error }

func (c classed) Error() string { return Class(c.err) }
func (c classed) Unwrap() error { return c.err }
