package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/volumetar"
)

// seedPartPrefix begins the name of the file on the volume that holds the parts of a launcher_seed
// stream until its last part arrives.
const seedPartPrefix = ".legion-seed-"

// seedStream is the launcher_seed stream that an actor link takes: the parts go in order to a file
// on the volume, and the last part unpacks that file into the volume. err is why the stream fails;
// the launcher reads its parts to the last all the same, and answers err there.
type seedStream struct {
	id   string
	next int
	file *os.File
	err  error
}

// seedRoot is the directory a seed unpacks into: the actor's volume.
func (p *poolLink) seedRoot() string {
	if p.cfg.seedRoot != "" {
		return p.cfg.seedRoot
	}
	return VolumeRoot
}

// seedPart takes one launcher_seed part into *stream and answers launcher_seed_result at a last
// part, nil before it. A part of another ID begins a new stream, which drops the one before it: a
// daemon that lost its connection sends the whole stream again. A stream that does not begin at
// part 0, skips a part or finds the volume not mounted fails. Nothing from a stream is unpacked
// before its last part arrives, so a broken stream leaves the volume as it was.
func (p *poolLink) seedPart(stream **seedStream, f shimwire.LauncherSeed) *shimwire.LauncherSeedResult {
	s := *stream
	if s == nil || s.id != f.ID {
		p.dropSeed(stream)
		s = &seedStream{id: f.ID}
		*stream = s
		if f.Seq != 0 {
			s.err = fmt.Errorf("launcher: the seed %s began at part %d, not part 0", f.ID, f.Seq)
		} else {
			s.file, s.err = p.openSeed()
		}
	}
	if s.err == nil {
		switch err := f.Validate(); {
		case err != nil:
			s.err = err
		case f.Seq != s.next:
			s.err = fmt.Errorf("launcher: the seed %s sent part %d after part %d", f.ID, f.Seq, s.next-1)
		default:
			if _, err := s.file.Write(f.Data); err != nil {
				s.err = fmt.Errorf("launcher: write part %d of the seed %s to the volume: %w", f.Seq, f.ID, err)
			}
			s.next++
		}
	}
	if !f.Last {
		return nil
	}
	result := p.unpackSeed(s)
	p.dropSeed(stream)
	return &result
}

// openSeed makes the file that holds a stream's parts, on the volume, once the volume is mounted: an
// unmounted /legion is the container's own disk, which a role never sees after the mount.
func (p *poolLink) openSeed() (*os.File, error) {
	mounted := p.cfg.volumeMounted
	if mounted == nil {
		mounted = func() (bool, error) { return volumeMountedAt(VolumeRoot) }
	}
	switch ok, err := mounted(); {
	case err != nil:
		return nil, fmt.Errorf("launcher: cannot tell whether the volume %s is mounted, so the seed is not written: %w", VolumeRoot, err)
	case !ok:
		return nil, fmt.Errorf("launcher: the volume %s is not mounted, so the seed is not written", VolumeRoot)
	}
	file, err := os.OpenFile(filepath.Join(p.seedRoot(), seedPartPrefix+randomID()+".tar"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("launcher: make the seed's file on the volume: %w", err)
	}
	return file, nil
}

// unpackSeed unpacks a whole stream into the volume and answers its digest and counts, or why not.
func (p *poolLink) unpackSeed(s *seedStream) shimwire.LauncherSeedResult {
	refuse := func(err error) shimwire.LauncherSeedResult {
		p.logf("launcher: launcher_seed %s refused: %v", s.id, err)
		return shimwire.LauncherSeedResult{ID: s.id, Error: err.Error()}
	}
	if s.err != nil {
		return refuse(s.err)
	}
	if _, err := s.file.Seek(0, 0); err != nil {
		return refuse(fmt.Errorf("launcher: read the seed %s back: %w", s.id, err))
	}
	summary, err := volumetar.Extract(s.file, p.seedRoot())
	if err != nil {
		return refuse(fmt.Errorf("launcher: unpack the seed %s into %s: %w", s.id, p.seedRoot(), err))
	}
	p.logf("launcher: launcher_seed %s unpacked into %s: %d files, %d bytes, sha256 %s, %d special files skipped",
		s.id, p.seedRoot(), summary.Files, summary.Bytes, summary.SHA256, len(summary.Skipped))
	return shimwire.LauncherSeedResult{ID: s.id, OK: true, SHA256: summary.SHA256, Files: summary.Files, Bytes: summary.Bytes}
}

// dropSeed removes a stream's file from the volume and forgets the stream.
func (p *poolLink) dropSeed(stream **seedStream) {
	s := *stream
	*stream = nil
	if s == nil || s.file == nil {
		return
	}
	name := s.file.Name()
	if err := errors.Join(s.file.Close(), os.Remove(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		p.logf("launcher: the seed's file %s was not removed: %v", name, err)
	}
}
