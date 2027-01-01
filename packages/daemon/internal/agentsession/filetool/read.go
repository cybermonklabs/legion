package filetool

import (
	"bufio"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const (
	readLimit     = 2000
	readLineLimit = 2000
)

func (rev revisions) read(a readArgs, out io.Writer) error {
	path, err := filepath.EvalSymlinks(a.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if targets, unlock, lockErr := lockTargets(map[string]bool{a.Path: false}); lockErr == nil {
				defer unlock()
				t := targets[a.Path]
				var st unix.Stat_t
				if statErr := t.dir.lstat(t.base, &st); errors.Is(statErr, os.ErrNotExist) {
					if err := rev.observe(t.name, [sha256.Size]byte{}, observedMissing); err != nil {
						return err
					}
					_, err := fmt.Fprintf(out, "%q does not exist\n", t.name)
					return err
				}
			}
		}
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	if info.IsDir() {
		return readDirectory(path, w)
	}
	targets, unlock, err := lockTargets(map[string]bool{path: false})
	if err != nil {
		return err
	}
	defer unlock()
	t := targets[path]
	f, _, err := openRegular(t, os.O_RDONLY, false)
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	first, limit := max(a.Offset, 1), a.Limit
	if limit <= 0 {
		limit = readLimit
	}
	if err := readPage(io.TeeReader(f, hash), w, first, limit); err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	var sum [sha256.Size]byte
	hash.Sum(sum[:0])
	return rev.observe(t.name, sum, observedFile)
}

func readDirectory(path string, w *bufio.Writer) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		fmt.Fprintln(w, name)
	}
	return w.Flush()
}

func readPage(stream io.Reader, w io.Writer, first, limit int) error {
	r := bufio.NewReader(stream)
	var prefix [readLineLimit]byte
	for n := 1; ; n++ {
		visible := n >= first && n-first < limit
		var dst []byte
		if visible {
			dst = prefix[:]
		}
		size, err := readLinePrefix(r, dst)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if size == 0 && err == io.EOF {
			return nil
		}
		if n-first >= limit {
			fmt.Fprintf(w, "[more lines follow line %d; read on with offset %d]\n", n-1, n)
			_, err := io.Copy(io.Discard, stream)
			return err
		}
		if visible {
			line := prefix[:min(size, len(prefix))]
			if size > len(prefix) {
				fmt.Fprintf(w, "%6d\t%s [line cut at %d of %d bytes]\n", n, line, len(prefix), size)
			} else {
				fmt.Fprintf(w, "%6d\t%s\n", n, line)
			}
		}
		if err == io.EOF {
			return nil
		}
	}
}

func readLinePrefix(r *bufio.Reader, prefix []byte) (int, error) {
	var size int
	for {
		fragment, err := r.ReadSlice('\n')
		if err == nil {
			fragment = fragment[:len(fragment)-1]
		}
		if size < len(prefix) {
			copy(prefix[size:], fragment)
		}
		size += len(fragment)
		if err != bufio.ErrBufferFull {
			return size, err
		}
	}
}
