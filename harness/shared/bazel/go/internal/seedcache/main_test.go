package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestMain runs this test binary as the GOCACHEPROG when a test's go command starts it.
func TestMain(m *testing.M) {
	if os.Getenv("SEEDCACHE_TEST_AS_HELPER") == "1" {
		if err := command(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func id(b byte) []byte { return bytes.Repeat([]byte{b}, idSize) }

func outputID(body []byte) []byte {
	sum := sha256.Sum256(body)
	return sum[:]
}

func seedEntry(t *testing.T, dir store, action, output, body []byte, executable string) {
	t.Helper()
	index := fmt.Sprintf("v1 %x %x %20d %20d\n", action, output, len(body), 0)
	path := dir.file(output, "-d")
	if executable != "" {
		path = filepath.Join(path, executable)
	}
	for file, data := range map[string][]byte{dir.file(action, "-a"): []byte(index), path: body} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0o444); err != nil {
			t.Fatal(err)
		}
	}
}

func bodyLine(body []byte) string {
	return fmt.Sprintf("%q\n", base64.StdEncoding.EncodeToString(body))
}

func put(t *testing.T, s store, req request, body []byte) response {
	t.Helper()
	in := "\n"
	if req.BodySize > 0 {
		in += bodyLine(body)
	}
	r := bufio.NewReader(strings.NewReader(in + "next\n"))
	res, err := s.put(req, r, time.Now())
	if err != nil {
		t.Fatalf("put %d: %v", req.ID, err)
	}
	rest, _ := r.ReadString('\n')
	for rest == "\n" {
		rest, _ = r.ReadString('\n')
	}
	if rest != "next\n" {
		t.Fatalf("put %d left the stream at %q, not after its body", req.ID, rest)
	}
	return res
}

func TestGetPrefersOwnEntriesThenSeed(t *testing.T) {
	seed, own := store(t.TempDir()), store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("seeded"), "")
	seedEntry(t, seed, id(3), id(4), []byte("exe"), "split")
	s := server{own: own, seed: seed, now: time.Now, uses: &uses{}}

	res := s.get(request{ID: 1, Command: "get", ActionID: id(1)})
	if res.Miss || res.DiskPath != seed.file(id(2), "-d") || res.Size != 6 || !bytes.Equal(res.OutputID, id(2)) {
		t.Fatalf("seed hit: got %+v", res)
	}
	if res.Time == nil || !res.Time.Equal(time.Unix(0, 0)) {
		t.Fatalf("seed hit: Time %v, want the index entry's time, %v", res.Time, time.Unix(0, 0))
	}
	res = s.get(request{ID: 2, Command: "get", ActionID: id(3)})
	if res.Miss || res.DiskPath != filepath.Join(seed.file(id(4), "-d"), "split") {
		t.Fatalf("seeded executable: got %+v", res)
	}
	if res := s.get(request{ID: 3, Command: "get", ActionID: id(9)}); !res.Miss {
		t.Fatalf("absent action: got %+v, want a miss", res)
	}

	body := []byte("rebuilt")
	if res := put(t, own, request{ID: 4, Command: "put", ActionID: id(1), OutputID: outputID(body), BodySize: int64(len(body))}, body); res.Err != "" {
		t.Fatalf("put: %+v", res)
	}
	res = s.get(request{ID: 5, Command: "get", ActionID: id(1)})
	if res.DiskPath != own.file(outputID(body), "-d") || res.Size != 7 {
		t.Fatalf("own entry should win over the seed's: got %+v", res)
	}
}

func TestGetMissesAnIndexEntryForAnotherAction(t *testing.T) {
	seed := store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("seeded"), "")
	data, err := os.ReadFile(seed.file(id(1), "-a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(seed.file(id(8), "-a")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed.file(id(8), "-a"), data, 0o444); err != nil {
		t.Fatal(err)
	}
	s := server{own: store(t.TempDir()), seed: seed, now: time.Now, uses: &uses{}}
	if res := s.get(request{ID: 1, Command: "get", ActionID: id(8)}); !res.Miss {
		t.Fatalf("an index entry naming action %x, filed as action %x: got %+v, want a miss", id(1), id(8), res)
	}
}

func TestGetMissesAnExecutableThatIsADanglingLink(t *testing.T) {
	seed := store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("exe"), "split")
	executable := filepath.Join(seed.file(id(2), "-d"), "split")
	if err := os.Remove(executable); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(string(seed), "gone"), executable); err != nil {
		t.Fatal(err)
	}
	s := server{own: store(t.TempDir()), seed: seed, now: time.Now, uses: &uses{}}
	if res := s.get(request{ID: 1, Command: "get", ActionID: id(1)}); !res.Miss {
		t.Fatalf("an executable directory whose one entry is a dangling link: got %+v, want a miss", res)
	}
}

func TestGetMissesDamagedOrUnreadableEntries(t *testing.T) {
	seed := store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("seeded"), "")
	seedEntry(t, seed, id(3), id(4), []byte("exe"), "split")
	seedEntry(t, seed, id(5), id(6), []byte("locked"), "")
	s := server{own: store(t.TempDir()), seed: seed, now: time.Now, uses: &uses{}}
	if err := os.Chmod(seed.file(id(2), "-d"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed.file(id(2), "-d"), []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := s.get(request{ID: 1, Command: "get", ActionID: id(1)}); !res.Miss {
		t.Fatalf("an output whose size differs from its entry's: got %+v, want a miss", res)
	}
	if err := os.WriteFile(filepath.Join(seed.file(id(4), "-d"), "other"), []byte("exe"), 0o444); err != nil {
		t.Fatal(err)
	}
	if res := s.get(request{ID: 2, Command: "get", ActionID: id(3)}); !res.Miss {
		t.Fatalf("an executable directory holding two files: got %+v, want a miss", res)
	}
	if err := os.MkdirAll(filepath.Dir(seed.file(id(7), "-a")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed.file(id(7), "-a"), []byte("v1 garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := s.get(request{ID: 3, Command: "get", ActionID: id(7)}); !res.Miss {
		t.Fatalf("a damaged index entry: got %+v, want a miss", res)
	}
	if err := os.Chmod(seed.file(id(6), "-d"), 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(seed.file(id(6), "-d")); err == nil {
		f.Close()
		t.Skip("this user reads a mode-000 file (root), so the unreadable case cannot be made")
	}
	if res := s.get(request{ID: 4, Command: "get", ActionID: id(5)}); !res.Miss {
		t.Fatalf("an output this process cannot read: got %+v, want a miss", res)
	}
}

func TestPutPublishesOnlyTheOutputItNames(t *testing.T) {
	own := store(t.TempDir())
	good, bad := []byte("valid"), []byte("wrong")

	res := put(t, own, request{ID: 1, Command: "put", ActionID: id(1), OutputID: outputID(good), BodySize: int64(len(bad))}, bad)
	if res.Err == "" || res.DiskPath != "" {
		t.Fatalf("a body that is not its OutputID: got %+v, want an error", res)
	}
	if _, ok := own.get(id(1)); ok {
		t.Fatal("the mismatched put published an entry")
	}

	if res := put(t, own, request{ID: 2, Command: "put", ActionID: id(1), OutputID: outputID(good), BodySize: int64(len(good))}, good); res.Err != "" {
		t.Fatalf("put: %+v", res)
	}
	path := own.file(outputID(good), "-d")
	if err := os.WriteFile(path, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if res := put(t, own, request{ID: 3, Command: "put", ActionID: id(1), OutputID: outputID(good), BodySize: int64(len(good))}, good); res.Err != "" {
		t.Fatalf("put over a damaged object of the same size: %+v", res)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, good) {
		t.Fatalf("after the put: %q, %v; want %q", data, err, good)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("files beside the object: %v", entries)
	}
}

func TestPutWritesTheIndexOnlyAfterTheOutput(t *testing.T) {
	own := store(t.TempDir())
	body := []byte("cannot land")
	if err := os.MkdirAll(own.file(outputID(body), "-d"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := put(t, own, request{ID: 1, Command: "put", ActionID: id(1), OutputID: outputID(body), BodySize: int64(len(body))}, body)
	if res.Err == "" {
		t.Fatalf("a put whose output cannot be renamed into place: got %+v, want an error", res)
	}
	if _, err := os.Lstat(own.file(id(1), "-a")); !os.IsNotExist(err) {
		t.Fatalf("the failed put left an index entry (%v): it must be written only after its output", err)
	}
}

func TestPutRefusesMalformedRequestsAndKeepsTheStream(t *testing.T) {
	own := store(t.TempDir())
	body := []byte("data")
	for _, req := range []request{
		{ID: 1, Command: "put", ActionID: id(1), OutputID: outputID(body), BodySize: -1},
		{ID: 2, Command: "put", ActionID: []byte{1}, OutputID: outputID(body), BodySize: int64(len(body))},
		{ID: 3, Command: "put", ActionID: id(1), OutputID: []byte{2}, BodySize: int64(len(body))},
	} {
		if res := put(t, own, req, body); res.Err == "" || res.DiskPath != "" {
			t.Fatalf("request %d: got %+v, want an error", req.ID, res)
		}
	}
	entries, _ := os.ReadDir(string(own))
	if len(entries) != 0 {
		t.Fatalf("malformed puts wrote %v", entries)
	}
	r := bufio.NewReader(strings.NewReader("\n" + bodyLine([]byte("longer than said"))))
	if _, err := own.put(request{ID: 4, Command: "put", ActionID: id(1), OutputID: outputID(body), BodySize: 4}, r, time.Now()); err == nil {
		t.Fatal("a body longer than its BodySize: want a protocol error")
	}
}

type failingWriter struct{ writes int }

func (f *failingWriter) Write(p []byte) (int, error) {
	f.writes++
	return 0, fmt.Errorf("no space left on device")
}

func TestReadBodyDrainsTheFrameAfterAWriteError(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 1<<20)
	r := bufio.NewReader(strings.NewReader("\n" + bodyLine(body) + "next\n"))
	w := &failingWriter{}
	sum, writeErr, err := readBody(r, int64(len(body)), w)
	if err != nil {
		t.Fatalf("a disk write error became a protocol error, which ends the helper: %v", err)
	}
	if writeErr == nil || w.writes != 1 {
		t.Fatalf("write error %v after %d writes: want the first error, and no write after it", writeErr, w.writes)
	}
	if !bytes.Equal(sum, outputID(body)) {
		t.Fatal("the body's SHA-256 was not taken over the whole body")
	}
	if rest, _ := r.ReadString('\n'); rest != "next\n" {
		t.Fatalf("the stream is at %q, not after the body", rest)
	}
}

func TestPutStreamsTheBody(t *testing.T) {
	const size = 32 << 20
	body := bytes.Repeat([]byte("seedcache streams its puts\n"), size/27+1)[:size]
	in := "\n" + bodyLine(body) + "next\n"
	own := store(t.TempDir())
	req := request{ID: 1, Command: "put", ActionID: id(1), OutputID: outputID(body), BodySize: size}
	r := bufio.NewReaderSize(strings.NewReader(in), 64<<10)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	res, err := own.put(req, r, time.Now())
	runtime.ReadMemStats(&after)
	if err != nil || res.Err != "" {
		t.Fatalf("put: %+v, %v", res, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8<<20 {
		t.Fatalf("a %d-byte put allocated %d bytes: it holds the body in memory instead of streaming it", size, allocated)
	}
	if info, err := os.Stat(res.DiskPath); err != nil || info.Size() != size {
		t.Fatalf("the published output: %v, %v", info, err)
	}
}

func TestServeSpeaksTheProtocolAndLeavesTheSeedAlone(t *testing.T) {
	seed, own := store(t.TempDir()), store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("seeded"), "")
	old := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	var before []string
	filepath.Walk(string(seed), func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			os.Chtimes(path, old, old)
			before = append(before, path)
		}
		return nil
	})
	body := []byte("new output")
	var in bytes.Buffer
	for _, req := range []request{
		{ID: 1, Command: "get", ActionID: id(1)},
		{ID: 2, Command: "put", ActionID: id(3), OutputID: outputID(body), BodySize: int64(len(body))},
		{ID: 3, Command: "get", ActionID: id(3)},
		{ID: 4, Command: "close"},
	} {
		if err := json.NewEncoder(&in).Encode(req); err != nil {
			t.Fatal(err)
		}
		in.WriteByte('\n')
		if req.BodySize > 0 {
			in.WriteString(bodyLine(body))
		}
	}
	var out bytes.Buffer
	if err := (server{own: own, seed: seed, now: time.Now, uses: &uses{}}).serve(&in, &out); err != nil {
		t.Fatal(err)
	}
	var got []response
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var res response
		if err := json.Unmarshal(sc.Bytes(), &res); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		got = append(got, res)
	}
	if len(got) != 5 || strings.Join(got[0].KnownCommands, ",") != "get,put,close" {
		t.Fatalf("responses: %+v", got)
	}
	if got[1].ID != 1 || got[1].DiskPath != seed.file(id(2), "-d") {
		t.Fatalf("get from the seed: %+v", got[1])
	}
	if got[2].ID != 2 || got[2].DiskPath != own.file(outputID(body), "-d") || got[3].DiskPath != got[2].DiskPath {
		t.Fatalf("put then get: %+v %+v", got[2], got[3])
	}
	if data, err := os.ReadFile(got[2].DiskPath); err != nil || string(data) != string(body) {
		t.Fatalf("put body on disk: %q, %v", data, err)
	}
	for _, path := range before {
		info, err := os.Stat(path)
		if err != nil || !info.ModTime().Equal(old) {
			t.Fatalf("%s changed: %v %v", path, info.ModTime(), err)
		}
	}
}

type fileState struct {
	mode  fs.FileMode
	mtime time.Time
	sum   [sha256.Size]byte
}

func snapshot(t *testing.T, root string) map[string]fileState {
	t.Helper()
	files := map[string]fileState{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = fileState{info.Mode(), info.ModTime(), sha256.Sum256(data)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func goFixture(t *testing.T, cache func(dir string) string) (dir, seed, outDir string, gocmd func(extra []string, args ...string) string) {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go on PATH (seedcache_test names the go tool, which with-tools.sh puts on PATH): %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	seed, outDir = filepath.Join(dir, "seed"), filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(outDir); err != nil || info.Mode()&fs.ModeSetgid != 0 {
		t.Fatalf("the output directory keeps the setgid bit (%v, %v), so go would copy and the test could not see a move", info, err)
	}
	t.Cleanup(func() {
		filepath.WalkDir(seed, func(path string, d fs.DirEntry, err error) error {
			if err == nil {
				os.Chmod(path, 0o755)
			}
			return nil
		})
	})
	env := []string{"GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0", "GO111MODULE=off", "HOME=" + dir}
	for _, setting := range os.Environ() {
		name, _, _ := strings.Cut(setting, "=")
		switch name {
		case "GOCACHE", "GOCACHEPROG", "GOENV", "GOTOOLCHAIN", "GOWORK", "GOFLAGS", "CGO_ENABLED", "GO111MODULE", "HOME":
		default:
			env = append(env, setting)
		}
	}
	run := func(extra []string, args ...string) string {
		cmd := exec.Command(gobin, args...)
		cmd.Dir, cmd.Env = dir, append(append([]string{}, env...), extra...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		return string(output)
	}
	run([]string{"GOCACHE=" + seed}, "build", "-trimpath", "math/bits")
	old := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	filepath.WalkDir(seed, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			os.Chtimes(path, old, old)
			os.Chmod(path, 0o444)
		}
		return nil
	})
	helper := []string{"GOCACHE=" + cache(dir), "GOCACHEPROG=" + self + " " + seed, "SEEDCACHE_TEST_AS_HELPER=1"}
	return dir, seed, outDir, func(extra []string, args ...string) string {
		return run(append(append([]string{}, helper...), extra...), args...)
	}
}

// TestGoExportsASeededArchiveWithoutTouchingTheSeed runs the declared go with this binary as its
// GOCACHEPROG. go build -o of a package whose archive the seed holds exports that archive: go
// renames a cached file it was given outside GOCACHE, after a chmod, and copies one inside it. The
// two GOCACHE spellings cover that: with a cleaned path seedcache's own link is inside GOCACHE,
// and with "/./" in it only paths built on the spelling go was given still are.
func TestGoExportsASeededArchiveWithoutTouchingTheSeed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cache func(dir string) string
	}{
		{"a plain GOCACHE", func(dir string) string { return filepath.Join(dir, "cache") }},
		{"a GOCACHE holding ./", func(dir string) string { return dir + "/./cache" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, seed, outDir, gocmd := goFixture(t, tc.cache)
			before := snapshot(t, seed)
			log := gocmd(nil, "build", "-x", "-trimpath", "-o", filepath.Join(outDir, "bits.a"), "math/bits")
			if strings.Contains(log, "/compile ") || strings.Contains(log, "compile -o") {
				t.Fatalf("go compiled math/bits instead of reusing the seed's archive:\n%s", log)
			}
			if info, err := os.Stat(filepath.Join(outDir, "bits.a")); err != nil || info.Size() == 0 {
				t.Fatalf("the exported archive: %v %v", info, err)
			}
			if tc.name == "a plain GOCACHE" {
				pkg := filepath.Join(dir, "p")
				if err := os.Mkdir(pkg, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pkg, "p.go"), []byte("package p\n\nfunc F() int { return 42 }\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				put := gocmd(nil, "build", "-x", "-trimpath", "-o", filepath.Join(outDir, "p.a"), "./p")
				if !strings.Contains(put, "compile") {
					t.Fatalf("go did not compile ./p, so it sent no put with a body:\n%s", put)
				}
				if entries, _ := filepath.Glob(filepath.Join(dir, "cache", "seedcache", "*", "*-d")); len(entries) == 0 {
					t.Fatalf("seedcache stored no output for ./p:\n%s", put)
				}
			}
			after := snapshot(t, seed)
			if len(after) != len(before) {
				t.Fatalf("the seed held %d files and now holds %d: go moved a seed file it took for one outside GOCACHE\n%s", len(before), len(after), log)
			}
			for path, was := range before {
				if now, ok := after[path]; !ok || now != was {
					t.Fatalf("%s changed: %+v, was %+v\n%s", path, now, was, log)
				}
			}
		})
	}
}

// TestExecCountsWhatTheSeedGaveAndRefusesASeedThatGaveNothing runs the declared go under "seedcache
// exec", as a build action does: with the seed's own flags its package comes from the seed, and with
// other compiler flags no entry matches, so the command fails though go itself passed.
func TestExecCountsWhatTheSeedGaveAndRefusesASeedThatGaveNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		flags   []string
		passes  bool
		message *regexp.Regexp
	}{
		{"the seed's flags", nil, true, regexp.MustCompile(`seedcache: [1-9][0-9]* cache entries came from the seed `)},
		{"other flags", []string{"-gcflags=all=-N"}, false, regexp.MustCompile(`seedcache: 0 cache entries came from the seed (?s:.*) held no entry this build asked for`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, seed, outDir, _ := goFixture(t, func(dir string) string { return filepath.Join(dir, "cache") })
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(outDir, "bits.a")
			args := append([]string{"exec", seed, "go", "build", "-trimpath", "-o", out}, tc.flags...)
			cmd := exec.Command(self, append(args, "math/bits")...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "SEEDCACHE_TEST_AS_HELPER=1", "GOCACHE="+filepath.Join(dir, "cache"), "GOCACHEPROG=", "GOENV=off",
				"GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0", "GO111MODULE=off", "HOME="+dir)
			log, err := cmd.CombinedOutput()
			if (err == nil) != tc.passes || !tc.message.Match(log) {
				t.Fatalf("seedcache exec ended with %v, want it to pass: %t, and to say %s\n%s", err, tc.passes, tc.message, log)
			}
			if _, err := os.Stat(out); err != nil {
				t.Fatalf("the command under seedcache exec left no archive: %v\n%s", err, log)
			}
		})
	}
}

// TestKeepLeavesWhatTheCommandTook makes a seed of six packages and keeps what a build of one of them
// takes: the entries left are those alone, without their times, and still serve that build.
func TestKeepLeavesWhatTheCommandTook(t *testing.T) {
	dir, seed, _, _ := goFixture(t, func(dir string) string { return filepath.Join(dir, "cache") })
	filepath.WalkDir(seed, func(path string, _ fs.DirEntry, _ error) error { return os.Chmod(path, 0o755) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "SEEDCACHE_TEST_AS_HELPER=1", "GOCACHEPROG=", "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=",
		"CGO_ENABLED=0", "GO111MODULE=off", "HOME="+dir)
	run := func(cache string, args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir, cmd.Env = dir, append(env, "GOCACHE="+cache)
		log, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v\n%s", args, err, log)
		}
		return string(log)
	}
	run(seed, "go", "build", "-trimpath", "container/list", "container/ring", "unicode", "unicode/utf8", "unicode/utf16")
	before := len(snapshot(t, seed))
	kept := run(filepath.Join(dir, "kept"), self, "keep", seed, "a directory no entry names", "go", "build", "-trimpath", "math/bits")
	after := snapshot(t, seed)
	if len(after) == 0 || len(after) >= before/2 {
		t.Fatalf("a seed of %d files holds %d once it keeps what math/bits takes\n%s", before, len(after), kept)
	}
	index, err := os.ReadFile(filepath.Join(seed, indexFile))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(index)) {
		if fields := strings.Fields(line); len(fields) != 5 || fields[4] != "0" {
			t.Errorf("a line of the index keeps a time: %q", line)
		}
	}
	for path := range after {
		if strings.HasSuffix(path, "-a") {
			t.Errorf("the kept seed still holds the index entry %s", path)
		}
	}
	served := func(log string) string {
		line, _, _ := strings.Cut(log, " cache entries")
		return line
	}
	if again := run(filepath.Join(dir, "again"), self, "exec", seed, "go", "build", "-trimpath", "math/bits"); served(again) != served(kept) {
		t.Fatalf("the kept seed serves another count:\n%s\nbefore it kept only that:\n%s", again, kept)
	}
}

// TestKeepLeavesOutAnEntryThatNamesTheBuild keeps two taken entries, one of which holds a path of the
// build that made it: that one would give each build of the seed other bytes.
func TestKeepLeavesOutAnEntryThatNamesTheBuild(t *testing.T) {
	seed := store(t.TempDir())
	seedEntry(t, seed, id(1), id(2), []byte("an archive"), "")
	seedEntry(t, seed, id(3), id(4), []byte("//line /sandbox/9/module-seed.kzCeBo/modcache/a.go:1:1"), "")
	filepath.WalkDir(string(seed), func(path string, _ fs.DirEntry, _ error) error { return os.Chmod(path, 0o755) })
	if err := seed.keep(map[string]bool{fmt.Sprintf("%x", id(1)): true, fmt.Sprintf("%x", id(3)): true}, "module-seed.kzCeBo"); err != nil {
		t.Fatal(err)
	}
	held, err := openSeed(string(seed))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := held.get(id(1)); !ok {
		t.Error("the seed lost the entry that names no path of its build")
	}
	if e, ok := held.get(id(3)); ok {
		t.Errorf("the seed kept the entry that names its build's directory: %+v", e)
	}
	if _, err := os.Stat(seed.file(id(4), "-d")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file of the entry left out: %v, want none", err)
	}
}
