package launcher

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type seedEntry struct {
	name, body string
	dir        bool
}

func seedArchive(t *testing.T, entries ...seedEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	at := time.Date(2027, time.January, 2, 4, 0, 0, 0, time.UTC)
	for _, e := range entries {
		header := &tar.Header{Name: e.name, Mode: 0o644, ModTime: at, Typeflag: tar.TypeReg, Size: int64(len(e.body))}
		if e.dir {
			header.Typeflag, header.Mode, header.Size = tar.TypeDir, 0o755, 0
		}
		if err := w.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// sendSeed writes archive as the parts of one stream, size bytes each; skip leaves out that part.
func sendSeed(t *testing.T, writer *shimwire.Writer, id string, archive []byte, size, skip int) {
	t.Helper()
	var parts [][]byte
	for len(archive) > size {
		parts, archive = append(parts, archive[:size]), archive[size:]
	}
	parts = append(parts, archive)
	for seq, data := range parts {
		if seq == skip {
			continue
		}
		if err := writer.WriteFrame(shimwire.LauncherSeed{ID: id, Seq: seq, Data: data, Last: seq == len(parts)-1}); err != nil {
			t.Fatal(err)
		}
	}
}

func seedResult(ctx context.Context, t *testing.T, r *actorRig) shimwire.LauncherSeedResult {
	t.Helper()
	for {
		frame := received(ctx, t, r.daemon.actor, r.done, "the answer to launcher_seed")
		if result, ok := frame.(shimwire.LauncherSeedResult); ok {
			if err := result.Validate(); err != nil {
				t.Fatalf("the result %+v does not validate: %v", result, err)
			}
			return result
		}
	}
}

func seedFilesLeft(t *testing.T, volume string) []string {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(volume, seedPartPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// An actor's launcher says in its hello that it takes launcher_seed, writes a stream's parts to a
// file on its volume, and at the last part unpacks the whole stream into the volume and answers the
// sha256 of every byte of it and its regular files: the daemon counts the controller's copy only
// when both equal its own. A stream that skips a part is refused and writes none of its files; a
// stream with an entry that leaves the volume is refused and writes nothing outside it; no stream
// leaves its parts' file behind. The control is a launcher that unpacks each part as it arrives: the
// skipped stream's first file, whole in its first two parts, lands in the volume and this test fails.
func TestAnActorsLauncherUnpacksAWholeSeedIntoItsVolumeAndAnswersItsDigest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	volume := t.TempDir()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
		cfg.seedRoot, cfg.volumeMounted = volume, func() (bool, error) { return true, nil }
	})
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	for hello := received(ctx, t, r.daemon.hellos, r.done, "the actor's hello"); !hello.Actor || !hello.Seeds; hello = received(ctx, t, r.daemon.hellos, r.done, "the actor's hello") {
		if hello.Actor {
			t.Fatalf("the actor link's hello %+v does not say seeds", hello)
		}
	}
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}

	archive := seedArchive(t,
		seedEntry{name: "notes", dir: true},
		seedEntry{name: "notes/controller.md", body: strings.Repeat("the controller's own file\n", 200)},
		seedEntry{name: "scratch/state/controller/agent/saved/r1.json", body: `{"key":"r1"}`},
	)
	sendSeed(t, link.writer, "seed-1", archive, 1000, -1)
	result := seedResult(ctx, t, r)
	sum := sha256.Sum256(archive)
	if result.ID != "seed-1" || !result.OK || result.SHA256 != hex.EncodeToString(sum[:]) || result.Files != 2 || result.Bytes != int64(len(archive)) {
		t.Fatalf("the result is %+v, want seed-1 OK with 2 files, %d bytes and sha256 %x", result, len(archive), sum)
	}
	if got, err := os.ReadFile(filepath.Join(volume, "notes", "controller.md")); err != nil || !strings.HasPrefix(string(got), "the controller's own file") {
		t.Fatalf("the volume holds %q, %v at notes/controller.md, want the controller's file", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(volume, "scratch/state/controller/agent/saved/r1.json")); err != nil || string(got) != `{"key":"r1"}` {
		t.Fatalf("the volume holds %q, %v for the saved report, want it", got, err)
	}

	skipped := seedArchive(t, seedEntry{name: "first.txt", body: "a"}, seedEntry{name: "second.txt", body: strings.Repeat("b", 3000)})
	sendSeed(t, link.writer, "seed-2", skipped, 1000, 2)
	if result := seedResult(ctx, t, r); result.ID != "seed-2" || result.OK || !strings.Contains(result.Error, "part 3 after part 1") {
		t.Fatalf("the result of a stream with a skipped part is %+v, want seed-2 refused for the part it skipped", result)
	}
	escape := seedArchive(t, seedEntry{name: "inside.txt", body: "in"}, seedEntry{name: "../outside.txt", body: "out"})
	sendSeed(t, link.writer, "seed-3", escape, 1000, -1)
	if result := seedResult(ctx, t, r); result.ID != "seed-3" || result.OK || !strings.Contains(result.Error, "seed-3") {
		t.Fatalf("the result of a stream with an entry outside the volume is %+v, want seed-3 refused", result)
	}
	for _, name := range []string{"first.txt", "second.txt", "../outside.txt"} {
		if _, err := os.Lstat(filepath.Join(volume, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s of a refused stream is in the volume: %v", name, err)
		}
	}
	if left := seedFilesLeft(t, volume); len(left) != 0 {
		t.Errorf("the parts' files %v are left in the volume", left)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

// Until the volume is mounted, a seed would land on the container's own disk, which the controller
// never sees after the mount: the launcher refuses the stream and writes nothing. The control is the
// mounted volume of TestAnActorsLauncherUnpacksAWholeSeedIntoItsVolumeAndAnswersItsDigest.
func TestAnActorsLauncherRefusesASeedBeforeItsVolumeIsMounted(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	volume := t.TempDir()
	r := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(cfg *Config) {
		cfg.seedRoot, cfg.volumeMounted = volume, func() (bool, error) { return false, nil }
	})
	link := received(ctx, t, r.daemon.links, r.done, "the actor link")
	if answer, ok := received(ctx, t, r.daemon.actor, r.done, "the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer is %+v, want OK", answer)
	}
	sendSeed(t, link.writer, "seed-early", seedArchive(t, seedEntry{name: "early.txt", body: "x"}), 1000, -1)
	if result := seedResult(ctx, t, r); result.OK || !strings.Contains(result.Error, "is not mounted") {
		t.Fatalf("the result is %+v, want a refusal naming the unmounted volume", result)
	}
	entries, err := os.ReadDir(volume)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the volume holds %v, %v, want nothing", entries, err)
	}
	cancel()
	if err := <-r.done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}
