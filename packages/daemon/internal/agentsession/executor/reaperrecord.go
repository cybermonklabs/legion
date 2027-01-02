//go:build linux

package executor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

type reaperRecordKind string

const (
	reaperStart    reaperRecordKind = "start"
	reaperEmpty    reaperRecordKind = "empty"
	reaperReported reaperRecordKind = "reported"
	reaperLost     reaperRecordKind = "lost"
)

type reaperRecordEntry struct {
	Kind       reaperRecordKind `json:"kind"`
	Generation int64            `json:"generation"`
	PID        int              `json:"pid,omitempty"`
	StartTime  uint64           `json:"start_time,omitempty"`
	Socket     string           `json:"socket,omitempty"`
	Reason     string           `json:"reason,omitempty"`
}

func appendReaperRecord(path string, entry reaperRecordEntry) error {
	if err := validReaperEntry(entry); err != nil {
		return err
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	f, err := openReaperRecord(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE)
	if err != nil {
		return fmt.Errorf("open reaper record: %w", err)
	}
	n, err := f.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return fmt.Errorf("append reaper record: %w", err)
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open reaper record directory: %w", err)
	}
	err = errors.Join(dir.Sync(), dir.Close())
	if err != nil {
		return fmt.Errorf("sync reaper record directory: %w", err)
	}
	return nil
}

func readReaperRecord(path string) ([]reaperRecordEntry, error) {
	f, err := openReaperRecord(path, os.O_RDONLY)
	if err != nil {
		return nil, fmt.Errorf("open reaper record: %w", err)
	}
	defer f.Close()
	var entries []reaperRecordEntry
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return entries, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read reaper record: %w", err)
		}
		var entry reaperRecordEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("decode reaper record: %w", err)
		}
		if err := validReaperEntry(entry); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
}

func openReaperRecord(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || stat.Uid != uint32(os.Geteuid()) {
			err = fmt.Errorf("unsafe reaper record %s: require a regular file owned by the executor with mode 0600", path)
		}
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func validReaperEntry(entry reaperRecordEntry) error {
	if entry.Generation <= 0 {
		return errors.New("reaper record: generation must be positive")
	}
	switch entry.Kind {
	case reaperStart:
		if entry.PID <= 0 || entry.StartTime == 0 || entry.Socket == "" {
			return errors.New("reaper record: start requires a pid, start time and socket")
		}
	case reaperEmpty, reaperReported:
	case reaperLost:
		if entry.Reason == "" {
			return errors.New("reaper record: lost requires a reason")
		}
	default:
		return fmt.Errorf("reaper record: unknown kind %q", entry.Kind)
	}
	return nil
}
