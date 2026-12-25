// Command seedcache is a GOCACHEPROG (cmd/go/internal/cacheprog) that serves a test's go builds
// from a read-only seed build cache without copying it.
//
// with-tools.sh sets GOCACHEPROG to "seedcache <seed>" for a test that names the go_stdlib or
// go_stdlib_cgo tool, where <seed> is a GOCACHE that bazel/go/stdlib_cache.bzl built. The seed is
// an argument, not a variable, because some tests run go with the LEGION_ variables removed.
//
// Both stores use go's disk cache layout: <aa>/<action>-a holds an index entry, "v1 <action hex>
// <output hex> <size> <unix nanoseconds>", and <oo>/<output>-d the output, or, for an executable
// go run cached, a directory holding that one file. Action and output IDs are 32 bytes.
//
// A "get" looks in the test's own store, $GOCACHE/seedcache, then in the seed, and misses on an
// index entry for another action, a damaged entry, or an output it cannot read. Its paths are
// joined, not cleaned, and the seed is reached through a symbolic link under GOCACHE: go copies,
// rather than renames after a chmod, a cached file it exports with go build -o only when the
// file's path starts with GOCACHE as written (moveOrCopyFile in cmd/go/internal/work/shell.go).
//
// A "put" streams its body, a base64 JSON string after the request and the blank line go writes
// after every request (cmd/go/internal/cache/prog.go, writeToChild), into a temporary
// file beside its output, and fails unless the body has BodySize bytes and its SHA-256 is the
// OutputID. A disk write error is answered as the request's error after the whole body is read,
// so go keeps its helper. The put then renames the file over the output, replacing whatever was
// there, and only then writes the index entry, so an index entry never names a missing output.
//
// Nothing writes to the seed: go sets the mtime of a cache entry it reuses only in its own disk
// cache, never for a path a GOCACHEPROG returns.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const idSize = sha256.Size

type request struct {
	ID       int64
	Command  string
	ActionID []byte `json:",omitempty"`
	OutputID []byte `json:",omitempty"`
	BodySize int64  `json:",omitempty"`
}

type response struct {
	ID            int64
	Err           string     `json:",omitempty"`
	KnownCommands []string   `json:",omitempty"`
	Miss          bool       `json:",omitempty"`
	OutputID      []byte     `json:",omitempty"`
	Size          int64      `json:",omitempty"`
	Time          *time.Time `json:",omitempty"`
	DiskPath      string     `json:",omitempty"`
}

type store string

type entry struct {
	output []byte
	size   int64
	time   time.Time
	path   string
}

func (s store) file(id []byte, suffix string) string {
	name := hex.EncodeToString(id)
	return string(s) + string(filepath.Separator) + name[:2] + string(filepath.Separator) + name + suffix
}

func (s store) get(action []byte) (e entry, ok bool) {
	if len(action) != idSize {
		return entry{}, false
	}
	data, err := os.ReadFile(s.file(action, "-a"))
	if err != nil {
		return entry{}, false
	}
	fields := strings.Fields(string(data))
	if len(fields) != 5 || fields[0] != "v1" || fields[1] != hex.EncodeToString(action) {
		return entry{}, false
	}
	output, err := hex.DecodeString(fields[2])
	if err != nil || len(output) != idSize {
		return entry{}, false
	}
	size, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || size < 0 {
		return entry{}, false
	}
	nanos, err := strconv.ParseInt(fields[4], 10, 64)
	if err != nil {
		return entry{}, false
	}
	path := s.file(output, "-d")
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		files, err := os.ReadDir(path)
		if err != nil || len(files) != 1 {
			return entry{}, false
		}
		path = path + string(filepath.Separator) + files[0].Name()
		info, err = os.Stat(path)
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return entry{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return entry{}, false
	}
	f.Close()
	return entry{output: output, size: size, time: time.Unix(0, nanos), path: path}, true
}

type quoted struct {
	r    *bufio.Reader
	done bool
}

func (q *quoted) Read(p []byte) (int, error) {
	if q.done {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) {
		b, err := q.r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return n, err
		}
		if b == '"' {
			q.done = true
			break
		}
		p[n] = b
		n++
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

type sticky struct {
	w   io.Writer
	err error
}

func (s *sticky) Write(p []byte) (int, error) {
	if s.err == nil {
		_, s.err = s.w.Write(p)
	}
	return len(p), nil
}

func readBody(r *bufio.Reader, size int64, w io.Writer) (sum []byte, writeErr, err error) {
	b, err := r.ReadByte()
	for err == nil && (b == '\n' || b == '\r' || b == ' ' || b == '\t') {
		b, err = r.ReadByte()
	}
	if err != nil || b != '"' {
		return nil, nil, fmt.Errorf("the body does not start with a JSON string (%q, %v)", b, err)
	}
	h := sha256.New()
	sink := &sticky{w: w}
	n, err := io.Copy(io.MultiWriter(sink, h), io.LimitReader(base64.NewDecoder(base64.StdEncoding, &quoted{r: r}), size+1))
	if err != nil {
		return nil, nil, err
	}
	if n != size {
		return nil, nil, fmt.Errorf("the body has %d or more bytes, not %d", n, size)
	}
	if b, err := r.ReadByte(); err != nil || b != '\n' {
		return nil, nil, fmt.Errorf("the body's line does not end after its string (%q, %v)", b, err)
	}
	return h.Sum(nil), sink.err, nil
}

func (s store) put(req request, r *bufio.Reader, now time.Time) (res response, err error) {
	res = response{ID: req.ID}
	if req.BodySize < 0 {
		res.Err = fmt.Sprintf("seedcache: put %d has a negative body size", req.ID)
		return res, nil
	}
	valid := len(req.ActionID) == idSize && len(req.OutputID) == idSize
	var tmp *os.File
	body := io.Discard
	if valid {
		dir := filepath.Dir(s.file(req.OutputID, "-d"))
		if err := os.MkdirAll(dir, 0o777); err != nil {
			res.Err = err.Error()
			valid = false
		} else if tmp, err = os.CreateTemp(dir, ".tmp-"); err != nil {
			res.Err = err.Error()
			valid = false
		} else {
			body = tmp
		}
	}
	defer func() {
		if tmp != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	sum := sha256.New().Sum(nil)
	if req.BodySize > 0 {
		var writeErr error
		if sum, writeErr, err = readBody(r, req.BodySize, body); err != nil {
			return res, fmt.Errorf("seedcache: body of put %d: %w", req.ID, err)
		}
		if writeErr != nil && res.Err == "" {
			res.Err = fmt.Sprintf("seedcache: put %d: writing its body: %v", req.ID, writeErr)
		}
	}
	switch {
	case res.Err != "":
		return res, nil
	case !valid:
		res.Err = fmt.Sprintf("seedcache: put %d needs %d-byte action and output IDs", req.ID, idSize)
		return res, nil
	case !bytes.Equal(sum, req.OutputID):
		res.Err = fmt.Sprintf("seedcache: put %d: the body's SHA-256 is %x, not its OutputID %x", req.ID, sum, req.OutputID)
		return res, nil
	}
	path := s.file(req.OutputID, "-d")
	if err := tmp.Close(); err != nil {
		res.Err = err.Error()
		return res, nil
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		res.Err = err.Error()
		return res, nil
	}
	tmp = nil
	index := fmt.Sprintf("v1 %x %x %20d %20d\n", req.ActionID, req.OutputID, req.BodySize, now.UnixNano())
	if err := writeAtomic(s.file(req.ActionID, "-a"), []byte(index)); err != nil {
		res.Err = err.Error()
		return res, nil
	}
	res.DiskPath = path
	return res, nil
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

type server struct {
	own, seed store
	now       func() time.Time
}

func (s server) get(req request) response {
	res := response{ID: req.ID}
	e, ok := s.own.get(req.ActionID)
	if !ok {
		e, ok = s.seed.get(req.ActionID)
	}
	if !ok {
		res.Miss = true
		return res
	}
	res.OutputID, res.Size, res.DiskPath = e.output, e.size, e.path
	res.Time = &e.time
	return res
}

func (s server) serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, 64<<10)
	w := bufio.NewWriter(out)
	enc := json.NewEncoder(w)
	send := func(res response) error {
		if err := enc.Encode(res); err != nil {
			return err
		}
		return w.Flush()
	}
	if err := send(response{KnownCommands: []string{"get", "put", "close"}}); err != nil {
		return err
	}
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) == 0 {
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			return fmt.Errorf("seedcache: request %q: %w", line, err)
		}
		var res response
		switch req.Command {
		case "get":
			res = s.get(req)
		case "put":
			if res, err = s.own.put(req, r, s.now()); err != nil {
				return err
			}
		case "close":
			res = response{ID: req.ID}
		default:
			res = response{ID: req.ID, Err: fmt.Sprintf("seedcache: unknown command %q", req.Command)}
		}
		if err := send(res); err != nil {
			return err
		}
		if req.Command == "close" {
			return nil
		}
	}
}

func seedLink(cache, seed string) (string, error) {
	sum := sha256.Sum256([]byte(seed))
	link := cache + string(filepath.Separator) + "seedcache-seed-" + hex.EncodeToString(sum[:8])
	if target, err := os.Readlink(link); err == nil && target == seed {
		return link, nil
	}
	if err := os.MkdirAll(cache, 0o777); err != nil {
		return "", err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", link, os.Getpid())
	os.Remove(tmp)
	if err := os.Symlink(seed, tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, link); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return link, nil
}

func run(args []string) error {
	cache := os.Getenv("GOCACHE")
	if len(args) != 1 || !filepath.IsAbs(args[0]) || !filepath.IsAbs(cache) {
		return fmt.Errorf("seedcache: want one absolute seed directory argument and an absolute GOCACHE; got %q and GOCACHE=%q", args, cache)
	}
	if info, err := os.Stat(args[0]); err != nil || !info.IsDir() {
		return fmt.Errorf("seedcache: no seed directory at %s", args[0])
	}
	seed, err := seedLink(cache, args[0])
	if err != nil {
		return fmt.Errorf("seedcache: linking the seed into GOCACHE: %w", err)
	}
	s := server{own: store(cache + string(filepath.Separator) + "seedcache"), seed: store(seed), now: time.Now}
	return s.serve(os.Stdin, os.Stdout)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
