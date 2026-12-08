package collect

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// limitedRunEnv marks the run of this test binary that collects under a limit on the size of
// each file it writes (RLIMIT_FSIZE); the run reads what it collects (limitedRun) from its
// standard input. A limit is the whole process's, so the run that sets one is a process of its
// own, and no other test writes under it.
const limitedRunEnv = "LEGION_TEST_COLLECT_LIMITED_RUN"

// The lines the limited run writes on its standard output, which the run that started it reads:
// the error its collection ended with, and whether a write past the limit (EFBIG) ended it.
const (
	limitedAnswer   = "the limited collection ended: "
	limitedTooLarge = "the limited collection ended at a write past the limit"
)

// limitedRun is what the limited run collects: the configuration, less the functions gob does
// not carry, the moment the fixture's clock stands at, and the most bytes a file may hold.
type limitedRun struct {
	Config Config
	Now    time.Time
	Limit  uint64
}

// A failure or a stop in the write of collect.json or raw.json, the collector's records of the
// directory, leaves the record the directory held: each is written under a part name and renamed
// over that record only once it is whole. A limit on the size of each file the collecting
// process writes (RLIMIT_FSIZE) cuts the write: the kernel writes the bytes up to the limit and
// fails the write past it (EFBIG). It cuts first the marker, the first file a resume writes, and
// then the manifest, the last. A retry with no limit leaves the records an uninterrupted resume
// leaves, each readable by anyone the directory is, and names neither among the files of the
// directory.
func TestACollectorMetadataWriteFailureKeepsThePreviousCheckpoint(t *testing.T) {
	t.Parallel()
	if os.Getenv(limitedRunEnv) != "" {
		collectLimited(t)
		return
	}
	dirs := t.TempDir()
	out, uninterrupted := filepath.Join(dirs, "raw"), filepath.Join(dirs, "uninterrupted")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	first := fixture.cfg.Collector
	formerMarker, formerManifest := readRaw(t, out, collectMarkerFile), readRaw(t, out, raw.RawManifestFile)

	// The resume by the next collector, uninterrupted, of a copy of the directory: the records
	// the retry must leave.
	newer := strings.Repeat("c", 40)
	cfg := fixture.cfg
	cfg.Resume = true
	cfg.Collector = newer
	copyRawDirectory(t, out, uninterrupted)
	whole := cfg
	whole.Out = uninterrupted
	if _, err := Collect(context.Background(), whole); err != nil {
		t.Fatalf("the uninterrupted resume: %v", err)
	}

	// Half the length of the marker before it: the resume's first write, of its own longer
	// marker, is cut there.
	collectLimitedRun(t, cfg, uint64(len(formerMarker)/2), collectMarkerFile)
	requireRecord(t, out, collectMarkerFile, formerMarker)
	requireRecord(t, out, raw.RawManifestFile, formerManifest)
	requireMarkerCollectors(t, out, first, nil)
	requireManifestCollectors(t, out, first, nil)

	// The length of the manifest before it: every other file the resume writes is shorter, and
	// its own manifest, which names both collectors, is longer and is cut there.
	collectLimitedRun(t, cfg, uint64(len(formerManifest)), raw.RawManifestFile)
	requireRecord(t, out, raw.RawManifestFile, formerManifest)
	requireManifestCollectors(t, out, first, nil)
	wrote := []string{first, newer}
	requireRecord(t, out, collectMarkerFile, readRaw(t, uninterrupted, collectMarkerFile))
	requireMarkerCollectors(t, out, newer, wrote)

	collected, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	sameRawDirectories(t, uninterrupted, out)
	requireMarkerCollectors(t, out, newer, wrote)
	requireManifestCollectors(t, out, newer, wrote)
	for _, name := range []string{collectMarkerFile, raw.RawManifestFile} {
		info, err := os.Stat(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o644 {
			t.Errorf("the retry left %s readable as %v, want %v", name, info.Mode().Perm(), os.FileMode(0o644))
		}
	}
	for _, listed := range []struct {
		record string
		files  map[string]string
	}{
		{record: "the retry's " + raw.RawManifestFile, files: rawManifest(t, out).Files},
		{record: "the retry's Collected.Files", files: collected.Files},
	} {
		for name := range listed.files {
			if strings.HasPrefix(name, collectMarkerFile) || strings.HasPrefix(name, raw.RawManifestFile) ||
				strings.HasSuffix(name, partSuffix) {
				t.Errorf("%s names %s among the input files, a write of a record of the collector's own",
					listed.record, name)
			}
		}
	}
}

// requireRecord fails unless the directory holds the record name as want, byte for byte, and no
// part of a write the limit cut.
func requireRecord(t *testing.T, dir, name string, want []byte) {
	t.Helper()
	if got := readRaw(t, dir, name); !bytes.Equal(got, want) {
		t.Errorf("%s is\n%s\nwant\n%s", name, excerpt(got), excerpt(want))
	}
	if parts := partsIn(t, dir); len(parts) > 0 {
		t.Errorf("the cut write left the parts %v", parts)
	}
}

// collectLimitedRun runs the collection cfg in a run of this test binary of its own (collectLimited),
// at the moment cfg's clock stands at, under a limit of limit bytes on each file that run
// writes, and fails unless the collection ends with the write of the record name cut at the
// limit.
func collectLimitedRun(t *testing.T, cfg Config, limit uint64, name string) {
	t.Helper()
	var run bytes.Buffer
	if err := gob.NewEncoder(&run).Encode(limitedRun{Config: cfg, Now: cfg.Now(), Limit: limit}); err != nil {
		t.Fatalf("encode the limited run: %v", err)
	}
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	child.Env = append(os.Environ(), limitedRunEnv+"=1")
	child.Stdin = &run
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("the limited run of %d bytes a file: %v\n%s", limit, err, output)
	}
	if !strings.Contains(string(output), limitedAnswer+"collect: write "+name+": ") ||
		!strings.Contains(string(output), limitedTooLarge) {
		t.Fatalf("the limited run of %d bytes a file said\n%s\nwant its collection ended by the write of %s past "+
			"the limit", limit, output, name)
	}
}

// collectLimited is the limited run: it collects what its standard input holds under its limit,
// and writes on its standard output the error the collection ended with. The kernel fails each
// write past the limit with EFBIG, and sends SIGXFSZ, whose default action ends the process. The
// run ignores SIGXFSZ on purpose, whatever the Go runtime does with it, so that it lives on to
// report the failed write, which the collection answers as it answers any other. The run lifts
// the limit again before it reports.
func collectLimited(t *testing.T) {
	var run limitedRun
	if err := gob.NewDecoder(os.Stdin).Decode(&run); err != nil {
		t.Fatalf("decode the limited run: %v", err)
	}
	cfg := run.Config
	cfg.Now = func() time.Time { return run.Now }
	cfg.Wait = func(context.Context, time.Duration) error { return nil }
	signal.Ignore(syscall.SIGXFSZ)
	var held syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &held); err != nil {
		t.Fatalf("read the file size limit: %v", err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: run.Limit, Max: held.Max}); err != nil {
		t.Fatalf("limit each file to %d bytes: %v", run.Limit, err)
	}
	_, err := Collect(context.Background(), cfg)
	if lifted := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &held); lifted != nil {
		t.Fatalf("lift the file size limit: %v", lifted)
	}
	if err == nil {
		t.Fatalf("the collection under a limit of %d bytes a file finished", run.Limit)
	}
	fmt.Printf("%s%v\n", limitedAnswer, err)
	if errors.Is(err, syscall.EFBIG) {
		fmt.Println(limitedTooLarge)
	}
}

// copyRawDirectory copies every file of one raw directory into another, which must not exist: a
// test that reads a directory as the collection that stopped left it, and the directory an
// uninterrupted collection leaves, needs the two, and the two collections of one window write
// one directory, byte for byte.
func copyRawDirectory(t *testing.T, from, to string) {
	t.Helper()
	for name, content := range rawFiles(t, from) {
		file := filepath.Join(to, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
