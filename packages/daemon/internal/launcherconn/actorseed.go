package launcherconn

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ErrNoSeed is Seed's refusal on a link whose launcher did not say in its hello that it takes
// launcher_seed, or whose acknowledgement carried no actor frames: that launcher would end the
// connection at the first part.
var ErrNoSeed = errors.New("the actor's launcher does not take launcher_seed, so the copy cannot be written into its volume")

// TakesSeed says whether Seed can send on this link.
func (k *Link) TakesSeed() bool {
	return k.seeds && k.actorFrames
}

// Seed sends the tar stream archive to the actor's launcher in launcher_seed parts and waits for
// its answer to the last one, until ctx ends or the connection does: the launcher unpacks the whole
// stream into its volume and answers the sha256 of every byte it read and the regular files it
// wrote. It answers those two, or the launcher's refusal as an error. It holds the link's adoptions
// until the answer, so that no adoption reaches the launcher while it unpacks.
func (k *Link) Seed(ctx context.Context, archive io.Reader) (sha string, files int, err error) {
	if !k.TakesSeed() {
		return "", 0, ErrNoSeed
	}
	k.sending.Lock()
	defer k.sending.Unlock()
	id := rand.Text()[:16]
	k.mu.Lock()
	write, closed := k.write, k.closed
	k.mu.Unlock()
	if closed || write == nil {
		return "", 0, errors.New("launcher_seed: the launcher's link is closed")
	}
	current, next := make([]byte, shimwire.ChunkPayloadBytes), make([]byte, shimwire.ChunkPayloadBytes)
	n, err := readPart(archive, current)
	if err != nil {
		return "", 0, fmt.Errorf("launcher_seed: read the archive: %w", err)
	}
	for seq := 0; ; seq++ {
		m, err := readPart(archive, next)
		if err != nil {
			return "", 0, fmt.Errorf("launcher_seed: read the archive: %w", err)
		}
		part := shimwire.LauncherSeed{ID: id, Seq: seq, Data: current[:n], Last: m == 0}
		if part.Last {
			return k.lastSeedPart(ctx, part)
		}
		if err := write.WriteFrameContext(ctx, part); err != nil {
			k.Close()
			return "", 0, fmt.Errorf("launcher_seed: send part %d: %w", seq, err)
		}
		current, next, n = next, current, m
	}
}

func (k *Link) lastSeedPart(ctx context.Context, part shimwire.LauncherSeed) (string, int, error) {
	answer, err := k.request(ctx, part, part.ID)
	if err != nil {
		return "", 0, fmt.Errorf("launcher_seed: %w", err)
	}
	result, ok := answer.(shimwire.LauncherSeedResult)
	switch {
	case !ok:
		return "", 0, fmt.Errorf("launcher_seed: answered by a %s frame", answer.FrameType())
	case !result.OK:
		return "", 0, fmt.Errorf("launcher_seed: the launcher refused the copy: %s", result.Error)
	}
	return result.SHA256, result.Files, nil
}

// readPart fills part from r as far as r goes, and answers how much it read; 0 is r's end.
func readPart(r io.Reader, part []byte) (int, error) {
	n, err := io.ReadFull(r, part)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return n, nil
	}
	return n, err
}
