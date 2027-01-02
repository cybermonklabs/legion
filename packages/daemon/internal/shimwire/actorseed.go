package shimwire

import (
	"encoding/hex"
	"fmt"
)

const (
	TypeLauncherSeed       = "launcher_seed"
	TypeLauncherSeedResult = "launcher_seed_result"
)

// LauncherSeed carries one part of a tar stream of a Legion volume to an actor's launcher, on its
// actor link: the controller's old Sandbox disk, which the move onto actors copies into the
// controller's actor before its first start there. The daemon sends the parts of one ID in order,
// Seq from 0, each Data at most ChunkPayloadBytes, and marks the last with Last; a stream may be
// empty, one part with no Data and Last. The launcher writes the parts to a file on the volume, and
// after the last unpacks the stream into /legion, refusing an entry that would leave it, a device,
// and a file in a directory's place, syncs what it wrote, and answers launcher_seed_result of the
// same ID. The daemon sends it only to a launcher whose hello says Seeds; any other launcher ends
// the connection at it.
type LauncherSeed struct {
	ID   string `json:"id"`
	Seq  int    `json:"seq"`
	Data []byte `json:"data,omitempty"`
	Last bool   `json:"last,omitempty"`
}

// LauncherSeedResult answers the last LauncherSeed of the same ID: the sha256 of every byte of the
// stream the launcher read and the number of regular files it wrote, or Error for a stream it did
// not unpack whole. The daemon counts the copy only when both equal its own.
type LauncherSeedResult struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Files  int    `json:"files,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (LauncherSeed) FrameType() string       { return TypeLauncherSeed }
func (LauncherSeedResult) FrameType() string { return TypeLauncherSeedResult }

func (f LauncherSeed) MarshalJSON() ([]byte, error) {
	type plain LauncherSeed
	return marshalFrame(TypeLauncherSeed, plain(f))
}

func (f LauncherSeedResult) MarshalJSON() ([]byte, error) {
	type plain LauncherSeedResult
	return marshalFrame(TypeLauncherSeedResult, plain(f))
}

// Validate refuses a part with no id, a negative sequence number, or data over ChunkPayloadBytes.
func (f LauncherSeed) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_seed carries no id", ErrMalformedFrame)
	case f.Seq < 0:
		return fmt.Errorf("%w: launcher_seed has the sequence number %d", ErrMalformedFrame, f.Seq)
	case len(f.Data) > ChunkPayloadBytes:
		return fmt.Errorf("%w: launcher_seed carries %d bytes, limit %d", ErrMalformedFrame, len(f.Data), ChunkPayloadBytes)
	}
	return nil
}

// Validate refuses a result with no id, an OK result with no sha256 digest or a negative count, and
// a refusal with no error.
func (f LauncherSeedResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_seed_result carries no id", ErrMalformedFrame)
	case f.OK && (len(f.SHA256) != 64 || !isHex(f.SHA256) || f.Files < 0 || f.Bytes < 0):
		return fmt.Errorf("%w: launcher_seed_result is OK with no sha256 digest and counts", ErrMalformedFrame)
	case f.OK && f.Error != "", !f.OK && f.Error == "":
		return fmt.Errorf("%w: launcher_seed_result has an error exactly when it is not OK", ErrMalformedFrame)
	}
	return nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}
