package reaper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// The generation record names the cgroup instance this generation's children are placed in. It is
// written before any fork, so a reaper that crashes between the record and its first start still
// names the instance its children belong to. A generation with no record is unknown, never empty:
// a caller is refused rather than told the generation owns nothing.
const generationName = "generation.json"

// ErrNoInstance means this generation has not named its cgroup instance. It is not a statement
// that the generation has none.
var ErrNoInstance = errors.New("reaper: this generation names no cgroup instance")

type generationRecord struct {
	Generation int64  `json:"generation"`
	InstanceID uint64 `json:"instance_id"`
	// Path is where that instance was pinned, so a restarted reaper can pin it again and keep
	// answering for the same cgroup rather than losing it.
	Path string `json:"path,omitempty"`
	// Started says this generation has forked at least once, written before the fork.
	Started bool `json:"started,omitempty"`
}

func generationPath(socket string) string {
	return filepath.Join(filepath.Dir(socket), generationName)
}

// Bind records the cgroup instance this generation's children belong to, and pins it, so the
// reaper itself holds the descriptor every later reading and kill goes through. It must be
// called before any fork. Binding the same instance again is accepted; a different one is
// refused, so a record can never be moved to a cgroup the generation's children were never in.
//
// The path is pinned and its kernel identity must equal the instance named, so a path that no
// longer names that instance is refused here rather than read later as if it did.
func (s *Supervisor) Bind(instance uint64, path string) error {
	if instance == 0 {
		return fmt.Errorf("%w: an instance identity cannot be zero", ErrNoInstance)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generationRecord != nil {
		if s.generationRecord.InstanceID != instance {
			return fmt.Errorf("%w: this generation is bound to instance %d, not %d", ErrInstanceChanged, s.generationRecord.InstanceID, instance)
		}
		return nil
	}
	if path != "" {
		pinned, err := Pin(path)
		if err != nil {
			return err
		}
		if pinned.KernelID != instance {
			return errors.Join(fmt.Errorf("%w: %s is instance %d, not the %d named", ErrInstanceChanged, path, pinned.KernelID, instance), pinned.Close())
		}
		s.instance = pinned
	}
	record := generationRecord{Generation: s.generation, InstanceID: instance, Path: path}
	if err := writeGeneration(s.generationPath, record); err != nil {
		return err
	}
	s.generationRecord = &record
	return nil
}

// Instance is the cgroup instance this generation is bound to, or ErrNoInstance when it has not
// been recorded.
func (s *Supervisor) Instance() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generationRecord == nil {
		return 0, ErrNoInstance
	}
	return s.generationRecord.InstanceID, nil
}

// markStarted records that this generation has forked at least once. The caller holds s.mu.
func (s *Supervisor) markStarted() error {
	if s.generationRecord == nil {
		return ErrNoInstance
	}
	if s.generationRecord.Started {
		return nil
	}
	record := *s.generationRecord
	record.Started = true
	if err := writeGeneration(s.generationPath, record); err != nil {
		return err
	}
	s.generationRecord = &record
	return nil
}

// writeGeneration replaces the record atomically and fsyncs both the file and its directory, so a
// crash leaves either the old record or the new one, never a torn file and never nothing.
func writeGeneration(path string, record generationRecord) error {
	body, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("reaper: generation record: %w", err)
	}
	return replaceDurably(path, body, "generation record")
}

// replaceDurably writes body as the whole of path: a temporary file beside it is written and
// fsynced, renamed over path, and the directory is fsynced, so a crash leaves either the old file
// or the new one, never a torn file and never nothing. what names the record in its errors. The
// generation record and the seal share it.
func replaceDurably(path string, body []byte, what string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("reaper: %s: %w", what, err)
	}
	written := func() error {
		if _, err := tmp.Write(append(body, '\n')); err != nil {
			return err
		}
		if err := tmp.Chmod(0o600); err != nil {
			return err
		}
		return tmp.Sync()
	}()
	if err := errors.Join(written, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("reaper: %s: %w", what, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("reaper: %s: %w", what, err)
	}
	return syncDir(dir)
}

// syncDir makes the directory's entries durable, so a file created or renamed in it survives a
// crash by name as well as by content. The generation record, the seal and the attempts journal
// share it.
func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("reaper: sync %s: %w", path, err)
	}
	return errors.Join(d.Sync(), d.Close())
}

// readGeneration reads a generation's record back. A missing record is ErrNoInstance: this
// generation's instance is unknown, which is not the same as having none.
func readGeneration(path string) (generationRecord, error) {
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return generationRecord{}, ErrNoInstance
	}
	if err != nil {
		return generationRecord{}, fmt.Errorf("reaper: generation record: %w", err)
	}
	var record generationRecord
	if err := json.Unmarshal(body, &record); err != nil {
		return generationRecord{}, fmt.Errorf("reaper: generation record: %w", err)
	}
	if record.InstanceID == 0 {
		return generationRecord{}, fmt.Errorf("%w: the record names no instance", ErrNoInstance)
	}
	return record, nil
}
