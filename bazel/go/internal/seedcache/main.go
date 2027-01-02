// Command seedcache is a GOCACHEPROG (cmd/go/internal/cacheprog) that serves a test's go builds
// from a read-only seed build cache without copying it.
//
// with-tools.sh sets GOCACHEPROG to "seedcache <seed>" for a test that names the go_stdlib or
// go_stdlib_cgo tool, where <seed> is a GOCACHE that bazel/go/stdlib_cache.bzl built. The seed is
// an argument, not a variable, because some tests run go with the LEGION_ variables removed.
//
// "seedcache exec <seed> <command> [argument]..." runs a build action's command with that
// GOCACHEPROG set, says on standard error how many cache entries its go commands took from the seed
// and how many the seed did not hold, and fails a command that took none: the seed was then built
// with other flags, another toolchain or other module versions, and the action compiled everything.
//
// "seedcache keep <seed> <built in> <command> [argument]..." does the same for the action that makes a
// seed, and then leaves in the seed only the entries the command took. go keys some entries by the
// paths of the build that wrote them, so a second build at other paths takes just what a later action
// can take. An entry whose content names <built in>, the directory the seed was built in, is left out
// too: go writes that path into the source it generates for a package with cgo. So the seed's bytes do
// not depend on where it was built. The index entries, a small file each in a GOCACHE, become the
// lines of one file, index, without their times: a seed is fetched file by file.
//
// The paths seedcache returns are joined, not cleaned, and the seed is reached through a symbolic
// link under GOCACHE: go copies, rather than renames after a chmod, a cached file it exports with
// go build -o only when the file's path starts with GOCACHE as written (moveOrCopyFile in
// cmd/go/internal/work/shell.go).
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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	return s.read(string(data), action)
}

func (s store) read(index string, action []byte) (e entry, ok bool) {
	fields := strings.Fields(index)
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
		var files []os.DirEntry
		files, err = os.ReadDir(path)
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

const indexFile = "index"

type indexed struct {
	store
	lines map[string]string
}

func (s indexed) get(action []byte) (e entry, ok bool) {
	line, ok := s.lines[hex.EncodeToString(action)]
	if !ok {
		return entry{}, false
	}
	return s.read(line, action)
}

func openSeed(dir string) (interface{ get([]byte) (entry, bool) }, error) {
	data, err := os.ReadFile(filepath.Join(dir, indexFile))
	if errors.Is(err, os.ErrNotExist) {
		return store(dir), nil
	}
	if err != nil {
		return nil, err
	}
	seed := indexed{store: store(dir), lines: map[string]string{}}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) != 5 {
			return nil, fmt.Errorf("seedcache: %s of %s holds %q", indexFile, dir, line)
		}
		seed.lines[fields[1]] = line
	}
	return seed, nil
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
		if _, err := q.r.Peek(1); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return n, err
		}
		window, _ := q.r.Peek(min(len(p)-n, q.r.Buffered()))
		if i := bytes.IndexByte(window, '"'); i >= 0 {
			n += copy(p[n:], window[:i])
			q.r.Discard(i + 1)
			q.done = true
			break
		}
		n += copy(p[n:], window)
		q.r.Discard(len(window))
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
	var buf *bufio.Writer
	var path string
	body := io.Discard
	if valid {
		path = s.file(req.OutputID, "-d")
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o777); err != nil {
			res.Err = err.Error()
		} else if tmp, err = os.CreateTemp(dir, ".tmp-"); err != nil {
			res.Err = err.Error()
		} else {
			buf = bufio.NewWriterSize(tmp, 64<<10)
			body = buf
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
		if writeErr == nil && buf != nil {
			writeErr = buf.Flush()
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
	own  store
	seed interface{ get([]byte) (entry, bool) }
	now  func() time.Time
	uses *uses
}

type uses struct{ seeded, missed [][]byte }

func (s server) get(req request) response {
	res := response{ID: req.ID}
	e, ok := s.own.get(req.ActionID)
	if !ok {
		if e, ok = s.seed.get(req.ActionID); ok {
			s.uses.seeded = append(s.uses.seeded, req.ActionID)
		}
	}
	if !ok {
		s.uses.missed = append(s.uses.missed, req.ActionID)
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
			return send(response{ID: req.ID})
		default:
			res = response{ID: req.ID, Err: fmt.Sprintf("seedcache: unknown command %q", req.Command)}
		}
		if err := send(res); err != nil {
			return err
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
	held, err := openSeed(seed)
	if err != nil {
		return err
	}
	s := server{own: store(cache + string(filepath.Separator) + "seedcache"), seed: held, now: time.Now, uses: &uses{}}
	if err := s.serve(os.Stdin, os.Stdout); err != nil {
		return err
	}
	return s.uses.record(os.Getenv(usesEnv))
}

const usesEnv = "SEEDCACHE_USES"

func (u uses) record(dir string) error {
	if dir == "" {
		return nil
	}
	var lines []byte
	for _, action := range u.seeded {
		lines = fmt.Appendf(lines, "seeded %x\n", action)
	}
	for _, action := range u.missed {
		lines = fmt.Appendf(lines, "missed %x\n", action)
	}
	return writeAtomic(filepath.Join(dir, strconv.Itoa(os.Getpid())), lines)
}

func readUses(dir string) (seeded, missed map[string]bool, err error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	actions := map[string]map[string]bool{"seeded": {}, "missed": {}}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return nil, nil, err
		}
		for line := range strings.Lines(string(data)) {
			use, action, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			if !ok || actions[use] == nil {
				return nil, nil, fmt.Errorf("%s holds %q", file.Name(), line)
			}
			actions[use][action] = true
		}
	}
	return actions["seeded"], actions["missed"], nil
}

func execute(args []string) (seeded map[string]bool, err error) {
	if len(args) < 2 {
		return nil, errors.New("usage: seedcache exec <seed> <command> [argument]..., or seedcache keep <seed> <built in> <command> [argument]...")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	seed, err := filepath.Abs(args[0])
	if err != nil {
		return nil, err
	}
	if strings.Contains(self+seed, "'") {
		return nil, fmt.Errorf("seedcache: GOCACHEPROG cannot name %s and %s: a path holds a quote", self, seed)
	}
	dir, err := os.MkdirTemp("", "seedcache-uses-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	cmd := exec.Command(args[1], args[2:]...)
	cmd.Env = append(os.Environ(), fmt.Sprintf("GOCACHEPROG='%s' '%s'", self, seed), usesEnv+"="+dir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("seedcache: %s: %w", args[1], err)
	}
	seeded, missed, err := readUses(dir)
	if err != nil {
		return nil, fmt.Errorf("seedcache: reading how the seed was used: %w", err)
	}
	fmt.Fprintf(os.Stderr, "seedcache: %d cache entries came from the seed %s, and it did not hold %d\n", len(seeded), filepath.Base(seed), len(missed))
	if len(seeded) == 0 {
		return nil, fmt.Errorf("seedcache: the seed %s held no entry this build asked for: it was built with other flags, another toolchain or other modules", args[0])
	}
	return seeded, nil
}

func (s store) keep(actions map[string]bool, builtIn string) error {
	kept := map[string]bool{}
	var index []byte
	for _, name := range slices.Sorted(maps.Keys(actions)) {
		action, err := hex.DecodeString(name)
		if err != nil {
			return err
		}
		e, ok := s.get(action)
		if !ok {
			return fmt.Errorf("seedcache: the seed no longer holds %s", name)
		}
		content, err := os.ReadFile(e.path)
		if err != nil {
			return err
		}
		if bytes.Contains(content, []byte(builtIn)) {
			continue
		}
		index = fmt.Appendf(index, "v1 %x %x %d 0\n", action, e.output, e.size)
		kept[s.file(e.output, "-d")] = true
	}
	err := filepath.WalkDir(string(s), func(path string, d os.DirEntry, err error) error {
		fanOut := d != nil && d.IsDir() && len(d.Name()) == 2
		switch {
		case err != nil || path == string(s) || fanOut:
			return err
		case !kept[path]:
			err = os.RemoveAll(path)
		}
		if err == nil && d.IsDir() {
			return filepath.SkipDir
		}
		return err
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(string(s), indexFile), index, 0o666)
}

func command(args []string) error {
	switch {
	case len(args) > 0 && args[0] == "exec":
		_, err := execute(args[1:])
		return err
	case len(args) > 2 && args[0] == "keep":
		seed, builtIn := args[1], args[2]
		seeded, err := execute(append([]string{seed}, args[3:]...))
		if err != nil {
			return err
		}
		return store(seed).keep(seeded, builtIn)
	}
	return run(args)
}

func main() {
	if err := command(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
