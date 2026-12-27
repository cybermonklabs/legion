package filetool

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const renameNoReplaceCall = "renameatx_np(RENAME_EXCL)"

func renameNoReplace(dir int, from, to string) error {
	return unix.RenameatxNp(dir, from, dir, to, unix.RENAME_EXCL)
}

func noReplaceUnsupported(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS)
}

func openRegular(t target, flags int, singleLink bool) (*os.File, fileState, error) {
	return openVerified(t, flags, singleLink)
}
