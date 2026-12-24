package filetool

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// The supervisor supplies the session's state descriptor, the call's receipt
// key and its model_reply sequence. None come from the model's arguments.
type revisions struct {
	root    *os.Root
	cache   *os.Root
	receipt [sha256.Size]byte
	reply   int64
}

const (
	observedFile    byte = 'r'
	observedMissing byte = 'n'
	changedDelta    byte = 'e'
	changedWhole    byte = 'w'
	changedDeleted  byte = 'd'
	recordSize           = 2*sha256.Size + 8 + 1
)

type fileRevision struct {
	sum     [sha256.Size]byte
	receipt [sha256.Size]byte
	reply   int64
	kind    byte
}

func newRevisions(root *os.Root, receipt string, reply int64) (revisions, error) {
	var rev revisions
	if len(receipt) != hex.EncodedLen(len(rev.receipt)) {
		return rev, errors.New("invalid file tool receipt key")
	}
	if _, err := hex.Decode(rev.receipt[:], []byte(receipt)); err != nil {
		return rev, err
	}
	var err error
	rev.root, rev.reply = root, reply
	rev.cache, err = root.OpenRoot("cache")
	return rev, err
}

func digestName(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (r revisions) load(path string) (fileRevision, error) {
	var rev fileRevision
	f, err := r.cache.OpenFile(digestName(path), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return rev, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() != recordSize {
		return rev, errors.New("invalid read record")
	}
	var stored [recordSize]byte
	if _, err := io.ReadFull(f, stored[:]); err != nil {
		return rev, err
	}
	copy(rev.sum[:], stored[:sha256.Size])
	copy(rev.receipt[:], stored[sha256.Size:2*sha256.Size])
	rev.reply, rev.kind = int64(binary.LittleEndian.Uint64(stored[2*sha256.Size:])), stored[recordSize-1]
	switch rev.kind {
	case observedFile, observedMissing, changedDelta, changedWhole, changedDeleted:
	default:
		return fileRevision{}, errors.New("invalid read record")
	}
	if rev.reply < 0 {
		return fileRevision{}, errors.New("invalid read record")
	}
	return rev, nil
}

func (r revisions) save(path string, sum [sha256.Size]byte, kind byte) error {
	record := digestName(path)
	temp := record + "." + stageToken()
	f, err := r.cache.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer r.cache.Remove(temp)
	var stored [recordSize]byte
	copy(stored[:], sum[:])
	copy(stored[sha256.Size:], r.receipt[:])
	binary.LittleEndian.PutUint64(stored[2*sha256.Size:], uint64(r.reply))
	stored[recordSize-1] = kind
	_, err = f.Write(stored[:])
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return r.cache.Rename(temp, record)
}

func (r revisions) succeeded(rev fileRevision) bool {
	data, err := r.root.ReadFile("receipts/" + hex.EncodeToString(rev.receipt[:]))
	if err != nil {
		return false
	}
	seq, err := strconv.ParseInt(string(data), 10, 64)
	return err == nil && seq > rev.reply && (r.reply == 0 || seq < r.reply)
}

func (r revisions) observe(path string, sum [sha256.Size]byte, kind byte) error {
	if prior, err := r.load(path); err == nil {
		if prior.reply > r.reply || (prior.reply == r.reply && prior.matches(sum, kind == observedFile)) {
			return nil
		}
		if prior.reply < r.reply && prior.matches(sum, kind == observedFile) && r.succeeded(prior) {
			return nil // Do not hide an already visible observation behind an identical reread.
		}
	}
	return r.save(path, sum, kind)
}

func (rev fileRevision) matches(sum [sha256.Size]byte, exists bool) bool {
	present := rev.kind != observedMissing && rev.kind != changedDeleted
	return present == exists && (!exists || rev.sum == sum)
}

func (r revisions) check(target target, state fileState, whole bool) error {
	prior, err := r.load(target.name)
	exists := state.info != nil
	if errors.Is(err, os.ErrNotExist) {
		if !exists {
			return nil // Creating a new file doesn't require a prior read.
		}
		return fmt.Errorf("read %q before changing it; this session has no read record", target.name)
	}
	if err != nil {
		return fmt.Errorf("read %q again before changing it; its read record is unavailable", target.name)
	}
	if !prior.matches(state.sum, exists) {
		return fmt.Errorf("%q changed since this session last saw it; read it again before changing it", target.name)
	}
	if r.reply == 0 || prior.reply == 0 {
		if whole {
			return fmt.Errorf("cannot replace or remove %q without model reply information; upgrade the driver and read the path again", target.name)
		}
	} else if prior.reply > r.reply || prior.reply == r.reply {
		if prior.reply == r.reply && !whole && prior.kind == changedDelta {
			return nil // Deltas still need to match the bytes under the workspace lock.
		}
		return fmt.Errorf("%q was read or changed in this reply; issue the operation in a later reply after seeing its result", target.name)
	}
	if !r.succeeded(prior) {
		return fmt.Errorf("the previous file operation on %q did not report success; read it again before changing it", target.name)
	}
	return nil
}
