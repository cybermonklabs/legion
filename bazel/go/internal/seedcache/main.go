// Command seedcache is a GOCACHEPROG (cmd/go/internal/cacheprog) that serves a test's go builds
// from a read-only seed build cache without copying it.
//
// with-tools.sh sets GOCACHEPROG to "seedcache <seed>" for a test that names the go_stdlib or
// go_stdlib_cgo tool, where <seed> is a GOCACHE that bazel/go/stdlib_cache.bzl built. A "get"
// looks in the test's own entries, then in the seed, and answers with the path of the seed's
// output file. A "put" writes under $GOCACHE/seedcache, the test's own directory. Nothing writes
// to the seed: go sets the mtime of a cache entry it reuses only in its own disk cache, never for
// a path a GOCACHEPROG returns, so Bazel's output files keep their bytes and times. The seed is an
// argument, not a variable, because some tests run go with the LEGION_ variables removed.
package main

import (
	"bufio"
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

// request and response follow cmd/go/internal/cacheprog's Request and Response.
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

// store is a directory in go's disk cache layout: <aa>/<action>-a holds an index entry,
// "v1 <action hex> <output hex> <size> <unix nanoseconds>", and <oo>/<output>-d the output, or
// for an executable go run cached, a directory holding that one file.
type store string

type entry struct {
	output []byte
	size   int64
	time   time.Time
	path   string
}

func (s store) file(id []byte, suffix string) string {
	name := hex.EncodeToString(id)
	return filepath.Join(string(s), name[:2], name+suffix)
}

// get returns the entry for action, or ok false where the store has none or a damaged one.
func (s store) get(action []byte) (e entry, ok bool) {
	if len(action) == 0 {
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
	if err != nil || len(output) != len(action) {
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
		path = filepath.Join(path, files[0].Name())
		info, err = os.Stat(path)
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return entry{}, false
	}
	return entry{output: output, size: size, time: time.Unix(0, nanos), path: path}, true
}

// put writes body under output and the index entry for action, each to a temporary file renamed
// into place, so a concurrent go command sees either no entry or a whole one.
func (s store) put(action, output, body []byte, now time.Time) (string, error) {
	if len(action) == 0 || len(output) == 0 {
		return "", errors.New("seedcache: put without an action ID or an output ID")
	}
	path := s.file(output, "-d")
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(body)) {
		if err := writeAtomic(path, body); err != nil {
			return "", err
		}
	}
	index := fmt.Sprintf("v1 %x %x %20d %20d\n", action, output, len(body), now.UnixNano())
	if err := writeAtomic(s.file(action, "-a"), []byte(index)); err != nil {
		return "", err
	}
	return path, nil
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

func (s server) handle(req request, body []byte) response {
	res := response{ID: req.ID}
	switch req.Command {
	case "get":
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
	case "put":
		path, err := s.own.put(req.ActionID, req.OutputID, body, s.now())
		if err != nil {
			res.Err = err.Error()
			return res
		}
		res.DiskPath = path
	case "close":
	default:
		res.Err = fmt.Sprintf("seedcache: unknown command %q", req.Command)
	}
	return res
}

// serve answers requests from in on out until a "close" request or the end of in.
func (s server) serve(in io.Reader, out io.Writer) error {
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
	dec := json.NewDecoder(bufio.NewReader(in))
	for {
		var req request
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var body []byte
		if req.Command == "put" && req.BodySize > 0 {
			// The body follows on its own line as a base64 JSON string, which []byte decodes.
			if err := dec.Decode(&body); err != nil {
				return fmt.Errorf("seedcache: body of put %d: %w", req.ID, err)
			}
			if int64(len(body)) != req.BodySize {
				return fmt.Errorf("seedcache: put %d has %d body bytes, not %d", req.ID, len(body), req.BodySize)
			}
		}
		if err := send(s.handle(req, body)); err != nil {
			return err
		}
		if req.Command == "close" {
			return nil
		}
	}
}

func run(args []string) error {
	cache := os.Getenv("GOCACHE")
	if len(args) != 1 || !filepath.IsAbs(args[0]) || !filepath.IsAbs(cache) {
		return fmt.Errorf("seedcache: want one absolute seed directory argument and an absolute GOCACHE; got %q and GOCACHE=%q", args, cache)
	}
	if info, err := os.Stat(args[0]); err != nil || !info.IsDir() {
		return fmt.Errorf("seedcache: no seed directory at %s", args[0])
	}
	s := server{own: store(filepath.Join(cache, "seedcache")), seed: store(args[0]), now: time.Now}
	return s.serve(os.Stdin, os.Stdout)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
