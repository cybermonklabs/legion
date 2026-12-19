package workspace

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

const reviewRefLimit = 4096 // Linux's path limit, including the symbolic target.

// reviewPackedRefsLimit is the most bytes of the clone's packed-refs the negotiation tip scans: a
// few megabytes for a repository of hundreds of thousands of refs.
const reviewPackedRefsLimit = 64 << 20

// reviewNegotiationTip reads only the clone's HEAD and the branch it names.
// Its result can reduce a fetch and bound the walks of history the clone holds whole, but cannot
// select or verify review evidence.
func reviewNegotiationTip(gitDir string) string {
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, gitDir, gitDir)
	if err != nil {
		return ""
	}
	defer unix.Close(fd)
	data, err := readReviewRef(fd, "HEAD")
	if err != nil {
		return ""
	}
	value := strings.TrimSpace(string(data))
	if reviewround.IsHead(value) {
		return value
	}
	ref, ok := strings.CutPrefix(value, "ref: ")
	if !ok || !strings.HasPrefix(ref, "refs/heads/") || !fs.ValidPath(ref) {
		return ""
	}
	data, err = readReviewRef(fd, ref)
	if err == nil {
		value = strings.TrimSpace(string(data))
		if reviewround.IsHead(value) {
			return value
		}
		return ""
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	file, err := rolefile.OpenRegular(fd, "packed-refs", "packed-refs", unix.O_RDONLY, 0)
	if err != nil {
		return ""
	}
	defer file.Close()
	scan := bufio.NewScanner(io.LimitReader(file, reviewPackedRefsLimit))
	for scan.Scan() {
		oid, name, ok := bytes.Cut(scan.Bytes(), []byte{' '})
		if ok && string(name) == ref && reviewround.IsHead(string(oid)) {
			return string(oid)
		}
	}
	return ""
}

func readReviewRef(fd int, ref string) ([]byte, error) {
	dir := fd
	defer func() {
		if dir != fd {
			_ = unix.Close(dir)
		}
	}()
	name := ref
	for part, rest, more := strings.Cut(name, "/"); more; part, rest, more = strings.Cut(name, "/") {
		next, err := rolefile.OpenDirectory(dir, part, ref)
		if err != nil {
			return nil, err
		}
		if dir != fd {
			_ = unix.Close(dir)
		}
		dir, name = next, rest
	}
	file, err := rolefile.OpenRegular(dir, name, ref, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return rolefile.ReadBounded(file, ref, reviewRefLimit)
}
