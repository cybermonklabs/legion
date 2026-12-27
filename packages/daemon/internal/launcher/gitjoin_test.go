//go:build linux

package launcher

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func (c *packClone) git(stdin string, args ...string) string {
	c.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env, cmd.Stdin = c.clone, c.run.Env, strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		c.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// packBlob leaves one blob no ref reaches in a pack of its own, and returns the blob's id and the
// pack's path without its suffix.
func (c *packClone) packBlob(body string) (id, pack string) {
	c.t.Helper()
	id = c.git(body, "hash-object", "-w", "--stdin")
	base := filepath.Join(c.gitDir, "objects", "pack", "pack")
	pack = base + "-" + c.git(id+"\n", "pack-objects", "-q", base)
	c.git("", "prune-packed", "-q")
	return id, pack
}

func (c *packClone) packs() workspace.PackDir {
	c.t.Helper()
	ws, err := workspace.WorkspaceOf(c.dir)
	if err != nil {
		c.t.Fatal(err)
	}
	packs, err := workspace.ReadPackDir(ws)
	if err != nil {
		c.t.Fatal(err)
	}
	return packs
}

func (c *packClone) objectIDs() []string {
	c.t.Helper()
	ids := strings.Split(c.git("", "cat-file", "--batch-all-objects", "--batch-check=%(objectname)"), "\n")
	slices.Sort(ids)
	return ids
}

func TestPackJoinKeepsEveryObject(t *testing.T) {
	for name, clone := range map[string]struct{ promisor, marked bool }{
		"a full clone":                                  {},
		"a clone with a promisor remote":                {promisor: true, marked: true},
		"a promisor remote and no pack marked promisor": {promisor: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newPackClone(t)
			if clone.promisor {
				c.git("", "config", "remote.origin.promisor", "true")
				c.git("", "config", "remote.origin.partialclonefilter", "blob:none")
			}
			if clone.marked {
				_, pack := c.packBlob("promised")
				if err := os.WriteFile(pack+".promisor", nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			log := &lockedBuffer{}
			s := c.sweep(log, procRoot(t, os.Getpid()))

			var blobs []string
			for i := 0; c.packs().Packs < gitJoinThreshold-1; i++ {
				id, _ := c.packBlob("blob " + strconv.Itoa(i))
				blobs = append(blobs, id)
			}
			s.pass(context.Background(), false)
			if packs := c.packs().Packs; packs != gitJoinThreshold-1 {
				t.Fatalf("a pass under the threshold left %d packs of %d; its log:\n%s", packs, gitJoinThreshold-1, log.String())
			}
			last, _ := c.packBlob("the last")
			loose := c.git("loose", "hash-object", "-w", "--stdin")

			stale := filepath.Join(c.gitDir, "objects", "pack", "tmp_pack_stale")
			fresh := filepath.Join(c.gitDir, "objects", "pack", "tmp_pack_fresh")
			for _, path := range []string{stale, fresh} {
				if err := os.WriteFile(path, []byte("partial"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			old := time.Now().Add(-2 * gitLockGuard)
			if err := os.Chtimes(stale, old, old); err != nil {
				t.Fatal(err)
			}

			// A git that opened the clone before the join reads on after it.
			reader := exec.Command("git", "-c", "core.multiPackIndex=false", "cat-file", "--batch")
			reader.Dir, reader.Env = c.clone, c.run.Env
			ask, err := reader.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			answered, err := reader.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := reader.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ask.Close(); _ = reader.Wait() })
			answers := bufio.NewReader(answered)
			read := func(id, body string) {
				t.Helper()
				if _, err := io.WriteString(ask, id+"\n"); err != nil {
					t.Fatal(err)
				}
				header, err := answers.ReadString('\n')
				if want := id + " blob " + strconv.Itoa(len(body)) + "\n"; err != nil || header != want {
					t.Fatalf("the reader read %q (%v), want %q", header, err, want)
				}
				if _, err := answers.Discard(len(body) + 1); err != nil {
					t.Fatal(err)
				}
			}
			read(blobs[0], "blob 0")
			before := c.objectIDs()

			s.pass(context.Background(), false)

			if packs := c.packs().Packs; packs > 2 {
				t.Fatalf("the pass left %d packs; its log:\n%s", packs, log.String())
			}
			if clone.marked != c.packs().Promisor {
				t.Fatalf("the clone's packs name a promisor: %t, want %t; the sweep's log:\n%s", !clone.marked, clone.marked, log.String())
			}
			if after := c.objectIDs(); !slices.Equal(before, after) || !slices.Contains(after, loose) {
				t.Fatalf("the join changed the clone's objects: %d before, %d after", len(before), len(after))
			}
			read(last, "the last")
			if _, err := os.Lstat(stale); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the stale partial pack is still there (%v); the sweep's log:\n%s", err, log.String())
			}
			if _, err := os.Lstat(fresh); err != nil {
				t.Errorf("the partial pack under the guard is gone: %v; the sweep's log:\n%s", err, log.String())
			}
			requireLineStarting(t, log, "launcher: joined the packs of the clone ")
		})
	}
}

// git reads the pack a repack has written and not yet renamed as any other pack. The repack that
// wrote it can be a role's that still runs, and that repack deletes the pack when it fails, as it
// does once a join has removed a pack it reads.
func TestPackJoinKeepsTheObjectsOfARepacksTemporaryPack(t *testing.T) {
	c := newPackClone(t)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	var held []string
	for i := 0; c.packs().Packs < gitJoinThreshold-1; i++ {
		id, _ := c.packBlob("blob " + strconv.Itoa(i))
		held = append(held, id)
	}
	// More than twice what the small packs hold, so a geometric join leaves the pack as it is.
	for i := range 3 * gitJoinThreshold {
		held = append(held, c.git("held "+strconv.Itoa(i), "hash-object", "-w", "--stdin"))
	}
	base := filepath.Join(c.gitDir, "objects", "pack", ".tmp-7-pack")
	base += "-" + c.git(strings.Join(held, "\n")+"\n", "pack-objects", "-q", base)
	c.git("", "prune-packed", "-q")
	if packs := c.packs().Packs; packs != gitJoinThreshold-1 {
		t.Fatalf("the clone counts %d packs with a repack's temporary one beside %d", packs, gitJoinThreshold-1)
	}
	old := time.Now().Add(-2 * gitLockGuard)
	for _, suffix := range []string{".pack", ".idx"} {
		if err := os.Chtimes(base+suffix, old, old); err != nil {
			t.Fatal(err)
		}
	}
	before := c.objectIDs()
	ctx, cancel := context.WithCancel(context.Background())
	done := s.serve(ctx)
	cancel()
	<-done
	s.pass(context.Background(), true)
	s.pass(context.Background(), false)
	if after := c.objectIDs(); !slices.Equal(before, after) {
		t.Fatalf("the passes with no join changed the clone's objects: %d before, %d after; the sweep's log:\n%s", len(before), len(after), log.String())
	}

	c.packBlob("the last")
	before = c.objectIDs()
	s.pass(context.Background(), false)
	requireLineStarting(t, log, "launcher: joined the packs of the clone ")
	left, err := filepath.Glob(base + ".*")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range left {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if after := c.objectIDs(); !slices.Equal(before, after) {
		t.Fatalf("the join left objects to the repack's temporary pack alone: %d before, %d after that pack went; the sweep's log:\n%s", len(before), len(after), log.String())
	}
	if !lineHolding(log, "launcher: the join of the packs of the clone ", " rewrites every pack") {
		t.Errorf("no line says the join rewrites every pack; the sweep's log:\n%s", log.String())
	}
}

// Role starts wait for the launcher's first pass and for the pass at the first role start.
func TestPackJoinNotBeforeARoleStarts(t *testing.T) {
	c := newPackClone(t)
	for i := 0; c.packs().Packs < gitJoinThreshold; i++ {
		c.packBlob(strconv.Itoa(i))
	}
	git, started := recordingGit(t)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = git
	ctx, cancel := context.WithCancel(context.Background())
	done := s.serve(ctx)
	cancel()
	<-done
	s.pass(context.Background(), true)
	requireNoStart(t, started, log)
}

func TestPackJoinWaitsAfterAFailure(t *testing.T) {
	c := newPackClone(t)
	for i := 0; c.packs().Packs < gitJoinThreshold; i++ {
		c.packBlob(strconv.Itoa(i))
	}
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.git = standInGit(t, "exit 1\n")
	now := time.Now()
	s.now = func() time.Time { return now }
	const failed = "launcher: the join of the packs of the clone "
	for _, step := range []struct {
		after time.Duration
		lines int
	}{{0, 1}, {gitJoinRetry - time.Second, 1}, {time.Second, 2}} {
		now = now.Add(step.after)
		s.pass(context.Background(), false)
		if lines := countLinesStarting(log, failed); lines != step.lines {
			t.Fatalf("%d lines of a failed join, want %d; the sweep's log:\n%s", lines, step.lines, log.String())
		}
	}
}
