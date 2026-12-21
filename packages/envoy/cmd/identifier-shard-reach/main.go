// Command identifier-shard-reach decides, for each proof shard of the identifier-refusal harness
// (scripts/e2e/dispatch-identifier-refusals.sh), whether a later merge of main reaches the code the
// shard's run runs, so that a shard the merge does not reach can carry its result across it. Run it
// at the root of packages/envoy in a checkout that holds the four commits:
//
//	go run ./cmd/identifier-shard-reach -old-head <H> -new-head <H'> -old-main <B> -new-main <B'> \
//		[-evidence <run>=<a shard's evidence directory or artifacts.tar.gz>]... -out <reach.json> [-summary <file>]
//
// A shard's run runs the head H's Dispatch, listener and sign-in issuer, its harness test binary
// (cmd/dispatch's tests with the e2e tag) and the dispatch CLI, and the tested main B's Dispatch,
// listener and CLI. So the tool reads two diffs, H to H' and B to B', and loads each of the four
// commits: it builds SSA of the programs a shard's run builds there (cmd/internal/routegraph) and
// walks a call graph that follows static calls, calls on the module's interfaces to every module
// type that implements them, functions named as values, closures, and the methods of each module
// type a value of which becomes an interface.
//
// What every shard's run runs is every shard's: Dispatch's start (its main and init, never entering
// a route's handler that a route table only names), the route layers, the keyed layer
// (request_keys.go), the request decoder, the listener's start and handlers (the listener logs no
// request, so no shard's set of them can be known), and the issuer. A shard's routes are the routes
// its previous run's Dispatch processes served on that build, from the routes-hit records in its
// evidence, and each route of its inventory entries; a shard with no such record of the old head
// and old main takes every route. Its harness cases are the harness files that register only its
// families and R4 cases; every other harness file, the driver among them, is every shard's.
//
// A changed function reaches the shards whose closure holds it, on the side of the diff it is
// changed on; a changed variable, constant, type, init function, blank import or build directive
// reaches the shards whose closure holds a function of its package; a changed harness test
// declaration reaches the shards that run or read it. A migration or other SQL file, a build or
// configuration file, an embedded asset, the dispatch CLI, a harness script or test data file, and
// any file of the module the tool cannot place reach every shard. A shard no change reaches is
// carried; any other is reached, with the changes that reach it.
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const toolName = "identifier-shard-reach"

// toolSources are the directories, relative to the module's root, whose non-test Go files are the
// tool's source, which its version digests.
var toolSources = []string{"cmd/identifier-shard-reach", "cmd/internal/routegraph"}

type evidenceFlags []string

func (e *evidenceFlags) String() string     { return strings.Join(*e, ",") }
func (e *evidenceFlags) Set(v string) error { *e = append(*e, v); return nil }

func main() {
	started := time.Now()
	var evs evidenceFlags
	oldHead := flag.String("old-head", "", "the head whose shard results are to carry")
	newHead := flag.String("new-head", "", "the head after the merge")
	oldMain := flag.String("old-main", "", "the tested main of the old head")
	newMain := flag.String("new-main", "", "the tested main of the new head")
	out := flag.String("out", "", "the JSON report to write")
	summary := flag.String("summary", "", "the readable summary to write (default: standard output)")
	flag.Var(&evs, "evidence", "<run>=<path>: a shard run's evidence directory or artifacts.tar.gz (repeatable)")
	flag.Parse()
	if *oldHead == "" || *newHead == "" || *oldMain == "" || *newMain == "" || *out == "" {
		fail(errors.New("-old-head, -new-head, -old-main, -new-main and -out are required"))
	}
	moduleDir, err := filepath.Abs(".")
	fail(err)
	version, err := sourceDigest(moduleDir)
	fail(err)
	top, err := git(moduleDir, "rev-parse", "--show-toplevel")
	fail(err)
	repoDir := strings.TrimSpace(string(top))
	commits := map[string]string{}
	for _, rev := range []string{*oldHead, *newHead, *oldMain, *newMain} {
		sha, err := git(repoDir, "rev-parse", "--verify", rev+"^{commit}")
		fail(err)
		commits[rev] = strings.TrimSpace(string(sha))
	}
	in := reachInput{
		heads: commitPair{Old: commits[*oldHead], New: commits[*newHead]},
		mains: commitPair{Old: commits[*oldMain], New: commits[*newMain]},
	}
	for _, e := range evs {
		run, src, ok := strings.Cut(e, "=")
		if !ok {
			fail(fmt.Errorf("-evidence %q is not <run>=<path>", e))
		}
		ev, err := readEvidence(run, src)
		fail(err)
		in.evidence = append(in.evidence, ev)
	}
	work, err := os.MkdirTemp("", toolName+"-")
	fail(err)
	defer os.RemoveAll(work)
	in.trees = map[string]string{}
	in.paths = map[pairKind][]string{}
	for kind, pair := range map[pairKind]commitPair{headPair: in.heads, mainPair: in.mains} {
		raw, err := git(repoDir, "diff", "--no-renames", "--name-only", "-z", pair.Old, pair.New)
		fail(err)
		in.paths[kind] = strings.FieldsFunc(string(raw), func(r rune) bool { return r == 0 })
	}
	for _, sha := range []string{in.heads.Old, in.heads.New, in.mains.Old, in.mains.New} {
		if in.trees[sha] != "" {
			continue
		}
		dir := filepath.Join(work, sha)
		fail(extract(repoDir, sha, dir, slices.Concat(in.paths[headPair], in.paths[mainPair])))
		in.trees[sha] = dir
	}
	rep, err := reach(in)
	fail(err)
	rep.Tool = toolInfo{Name: toolName, Version: "sha256:" + version}
	raw, err := json.MarshalIndent(rep, "", " ")
	fail(err)
	fail(os.WriteFile(*out, append(raw, '\n'), 0o644))
	w := io.Writer(os.Stdout)
	if *summary != "" {
		f, err := os.Create(*summary)
		fail(err)
		defer f.Close()
		w = f
	}
	bw := bufio.NewWriter(w)
	writeSummary(bw, rep)
	fail(bw.Flush())
	carried := 0
	for _, s := range rep.Shards {
		if s.Verdict == verdictCarried {
			carried++
		}
	}
	fmt.Fprintf(os.Stderr, "%s: %d shards, %d carried, %d changes; %s elapsed, peak resident memory %s\n",
		toolName, len(rep.Shards), carried, len(rep.Changes), time.Since(started).Round(time.Second), peakRSS())
}

// sourceDigest is the SHA-256 of the tool's source: each non-test Go file of toolSources, by its
// path and its bytes, in path order.
func sourceDigest(moduleDir string) (string, error) {
	var files []string
	for _, dir := range toolSources {
		matches, err := filepath.Glob(filepath.Join(moduleDir, dir, "*.go"))
		if err != nil {
			return "", err
		}
		for _, m := range matches {
			if !strings.HasSuffix(m, "_test.go") {
				files = append(files, m)
			}
		}
	}
	if len(files) == 0 {
		return "", fmt.Errorf("no source of %s under %s: run the tool at the root of packages/envoy", toolName, moduleDir)
	}
	slices.Sort(files)
	sum := sha256.New()
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		rel, _ := filepath.Rel(moduleDir, f)
		fmt.Fprintf(sum, "%s\x00%d\x00", filepath.ToSlash(rel), len(raw))
		sum.Write(raw)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func git(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// extract writes the tree of sha into dir: packages/envoy, the harness's script and libraries, and
// each of paths the commit holds.
func extract(repoDir, sha, dir string, paths []string) error {
	listed, err := git(repoDir, append([]string{"ls-tree", "-r", "-z", "--name-only", sha, "--"}, paths...)...)
	if err != nil {
		return err
	}
	want := []string{"packages/envoy", "scripts/e2e"}
	for _, p := range strings.FieldsFunc(string(listed), func(r rune) bool { return r == 0 }) {
		if !strings.HasPrefix(p, "packages/envoy/") && !strings.HasPrefix(p, "scripts/e2e/") {
			want = append(want, p)
		}
	}
	cmd := exec.Command("git", append([]string{"archive", "--format=tar", sha, "--"}, want...)...)
	cmd.Dir = repoDir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	tr := tar.NewReader(stdout)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				var f *os.File
				if f, err = os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, os.FileMode(h.Mode)&0o777|0o600); err == nil {
					if _, err = io.Copy(f, tr); err == nil {
						err = f.Close()
					} else {
						f.Close()
					}
				}
			}
		case tar.TypeSymlink:
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				err = os.Symlink(h.Linkname, target)
			}
		}
		if err != nil {
			return err
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git archive %s: %w: %s", sha, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// peakSys is the most memory the Go runtime had obtained from the system at any sample
// (notePeakMemory), taken while each loaded program is still held.
var peakSys uint64

func notePeakMemory() {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	peakSys = max(peakSys, m.Sys)
}

// peakRSS is the process's peak resident memory, as Linux reports it (VmHWM), and the most memory
// the Go runtime held at a sample, which a sandbox that reports no VmHWM still gives.
func peakRSS() string {
	notePeakMemory()
	hwm := "unknown"
	if raw, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if v, ok := strings.CutPrefix(line, "VmHWM:"); ok {
				hwm = strings.TrimSpace(v)
			}
		}
	}
	return fmt.Sprintf("%s (VmHWM), %d MiB obtained by the Go runtime", hwm, peakSys>>20)
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, toolName+":", err)
		os.Exit(1)
	}
}
