package launcherconn

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func seedingHello(key string) shimwire.LauncherHello {
	return shimwire.LauncherHello{Actor: true, Token: "actor-token", Sandbox: key, PodUID: key, LauncherID: "launcher-1", Seeds: true}
}

type seeded struct {
	sha   string
	files int
	err   error
}

// Seed sends the archive in launcher_seed parts of one id, in order from 0, each at most a chunk,
// the last marked, and answers the launcher's digest and file count from its answer to that id. A
// launcher that refuses the copy is an error naming its reason. The control is a Seed that marks no
// part last: the launcher's answer never comes and this test times out.
func TestSeedSendsTheArchiveInOrderedPartsAndAnswersTheLaunchersDigest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 20*time.Second)
	defer cancel()
	link, end := serveHello(t, NewLinks(), "actor-uid-1", seedingHello("actor-uid-1"), true)
	archive := bytes.Repeat([]byte("0123456789abcdef"), shimwire.ChunkPayloadBytes/16*2+100)
	answered := make(chan seeded, 1)
	go func() {
		sha, files, err := link.Seed(ctx, bytes.NewReader(archive))
		answered <- seeded{sha, files, err}
	}()
	var got []byte
	var id string
	for seq := 0; ; seq++ {
		part, ok := end.next(10*time.Second, "a seed part").(shimwire.LauncherSeed)
		if !ok || part.Validate() != nil || part.Seq != seq || (id != "" && part.ID != id) {
			t.Fatalf("part %d is %+v, want a valid launcher_seed of one id in order", seq, part)
		}
		id = part.ID
		got = append(got, part.Data...)
		if part.Last {
			if seq != 2 {
				t.Fatalf("the last part is part %d, want part 2 of an archive of two chunks and 1600 bytes", seq)
			}
			break
		}
	}
	if !bytes.Equal(got, archive) {
		t.Fatalf("the parts carry %d bytes, want the archive's %d", len(got), len(archive))
	}
	digest := strings.Repeat("cd", 32)
	end.write(shimwire.LauncherSeedResult{ID: id, OK: true, SHA256: digest, Files: 7, Bytes: int64(len(archive))})
	if answer := <-answered; answer.err != nil || answer.sha != digest || answer.files != 7 {
		t.Fatalf("Seed = %+v, want the launcher's digest and 7 files", answer)
	}

	go func() {
		sha, files, err := link.Seed(ctx, bytes.NewReader(nil))
		answered <- seeded{sha, files, err}
	}()
	part, ok := end.next(10*time.Second, "the empty seed's part").(shimwire.LauncherSeed)
	if !ok || part.Seq != 0 || !part.Last || len(part.Data) != 0 {
		t.Fatalf("an empty archive is sent as %+v, want one last part with no data", part)
	}
	end.write(shimwire.LauncherSeedResult{ID: part.ID, Error: "unpack: the tar stream is empty"})
	if answer := <-answered; answer.err == nil || !strings.Contains(answer.err.Error(), "the tar stream is empty") {
		t.Fatalf("Seed of a refused copy = %+v, want an error naming the launcher's reason", answer)
	}
}

// Seed refuses, writing nothing, on a link whose launcher's hello does not say seeds (an image from
// before the move) and on one accepted without actor frames: either launcher ends the connection at
// the first part. A seed result on such a link ends it. The control is the seeding link of
// TestSeedSendsTheArchiveInOrderedPartsAndAnswersTheLaunchersDigest.
func TestSeedRefusesALinkWhoseLauncherTakesNoSeed(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	older, olderEnd := serveLink(t, NewLinks(), "actor-uid-2", "actor-uid-2", true)
	if _, _, err := older.Seed(ctx, bytes.NewReader([]byte("x"))); !errors.Is(err, ErrNoSeed) {
		t.Fatalf("Seed on a launcher whose hello does not say seeds = %v, want ErrNoSeed", err)
	}
	olderEnd.quiet(300*time.Millisecond, "Seed on a launcher that takes no seed")
	plain, plainEnd := serveHello(t, NewLinks(), "actor-uid-3", seedingHello("actor-uid-3"), false)
	if _, _, err := plain.Seed(ctx, bytes.NewReader([]byte("x"))); !errors.Is(err, ErrNoSeed) {
		t.Fatalf("Seed on a link without actor frames = %v, want ErrNoSeed", err)
	}
	plainEnd.quiet(300*time.Millisecond, "Seed on a link without actor frames")
	olderEnd.write(shimwire.LauncherSeedResult{ID: "s1", Error: "x"})
	olderEnd.ended("a seed result on a link whose launcher takes no seed")
}
