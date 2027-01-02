// Package records keeps one session's durable host records in envoy-host-records-<session>.ndjson:
// one JSON record per line, appended under an advisory lock, and made durable by FlushState.
package records

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/abi"
)

// Format is the record format this package writes and reads.
const Format = 1

var sessionShape = regexp.MustCompile(`^[A-Za-z0-9._~=-]{1,256}$`)

// ErrAbsent is the answer of Load when the session has no records file: a first run, not a failure.
var ErrAbsent = errors.New("the session has no records file")

// UnavailableError is the answer of Load when the records cannot be read, or hold a line that is not
// a record of this session. Its caller must not take it for an empty file.
type UnavailableError struct {
	Path    string
	Damaged bool
	Err     error
}

func (e *UnavailableError) Error() string {
	if e.Damaged {
		return fmt.Sprintf("the records in %s are damaged: %v", e.Path, e.Err)
	}
	return fmt.Sprintf("the records in %s cannot be read: %v", e.Path, e.Err)
}

func (e *UnavailableError) Unwrap() error { return e.Err }

// FileName is the name of the records file of session.
func FileName(session string) string { return "envoy-host-records-" + session + ".ndjson" }

// Store is the records file of one session in one directory. It implements abi.Store.
type Store struct {
	session string
	dir     string
	path    string

	mu      sync.Mutex
	dirty   bool
	created bool
}

var _ abi.Store = (*Store)(nil)

// Open names the records file of session in dir. It reads and writes nothing.
func Open(dir, session string) (*Store, error) {
	if !sessionShape.MatchString(session) || session == "." || session == ".." {
		return nil, fmt.Errorf("the session id %q cannot name a records file", session)
	}
	if dir == "" {
		return nil, errors.New("the records need a directory")
	}
	return &Store{session: session, dir: dir, path: filepath.Join(dir, FileName(session))}, nil
}

// Path is the records file.
func (s *Store) Path() string { return s.path }

// Append adds rec at the end of the file. It is in the file when Append returns, and durable after the
// next FlushState.
func (s *Store) Append(ctx context.Context, rec abi.Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	line, err := s.encode(rec)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.locked(func() error {
		_, statErr := os.Lstat(s.path)
		file, err := os.OpenFile(s.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			return fmt.Errorf("%s is not a regular file", s.path)
		}
		_, err = file.Write(line)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		s.dirty = true
		s.created = s.created || errors.Is(statErr, fs.ErrNotExist)
		return nil
	})
}

// FlushState makes every appended record durable: it syncs the file, and its directory when Append
// created the file.
func (s *Store) FlushState(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	if err := syncPath(s.path, os.O_RDONLY|syscall.O_NOFOLLOW); err != nil {
		return err
	}
	if s.created {
		if err := syncPath(s.dir, os.O_RDONLY|syscall.O_DIRECTORY); err != nil {
			return err
		}
	}
	s.dirty, s.created = false, false
	return nil
}

// Load reads every whole record of the file. A missing file is ErrAbsent; a file that cannot be read,
// or that holds a line that is not a record of this session, is an *UnavailableError. A last line
// with no newline is a write that did not finish, and is left out.
func (s *Store) Load(ctx context.Context) ([]abi.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := readRegular(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrAbsent
	}
	if err != nil {
		return nil, &UnavailableError{Path: s.path, Err: err}
	}
	return s.decode(data)
}

// Compact rewrites the file with the records that keep selects, in their order, and makes the new
// file durable before it takes the place of the old one.
func (s *Store) Compact(ctx context.Context, keep func(abi.Record) bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.locked(func() error {
		data, err := readRegular(s.path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return &UnavailableError{Path: s.path, Err: err}
		}
		all, err := s.decode(data)
		if err != nil {
			return err
		}
		var kept bytes.Buffer
		for _, rec := range all {
			if keep(rec) {
				line, err := s.encode(rec)
				if err != nil {
					return err
				}
				kept.Write(line)
			}
		}
		next := s.path + ".new"
		file, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return err
		}
		_, err = file.Write(kept.Bytes())
		if err == nil {
			err = file.Sync()
		}
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(next, s.path)
		}
		if err != nil {
			_ = os.Remove(next)
			return err
		}
		s.dirty = false
		return syncPath(s.dir, os.O_RDONLY|syscall.O_DIRECTORY)
	})
}

func (s *Store) encode(rec abi.Record) ([]byte, error) {
	if err := s.check(rec); err != nil {
		return nil, err
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

func (s *Store) check(rec abi.Record) error {
	switch {
	case rec.Format != Format:
		return fmt.Errorf("record %q has format %d, not %d", rec.ID, rec.Format, Format)
	case rec.SessionID != s.session:
		return fmt.Errorf("record %q belongs to session %q, not %q", rec.ID, rec.SessionID, s.session)
	case rec.ID == "" || rec.JournalID == "" || rec.Kind == "":
		return fmt.Errorf("record %q needs an id, a journal id and a kind", rec.ID)
	case rec.RecordedAt < 0:
		return fmt.Errorf("record %q has a negative time", rec.ID)
	case !json.Valid(rec.Payload):
		return fmt.Errorf("record %q has a payload that is not JSON", rec.ID)
	}
	return nil
}

func (s *Store) decode(data []byte) ([]abi.Record, error) {
	whole := data[:bytes.LastIndexByte(data, '\n')+1]
	out := []abi.Record{}
	for number, line := range bytes.Split(whole, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec abi.Record
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&rec)
		if err == nil {
			err = s.check(rec)
		}
		if err != nil {
			return nil, &UnavailableError{Path: s.path, Damaged: true, Err: fmt.Errorf("line %d: %w", number+1, err)}
		}
		out = append(out, rec)
	}
	return out, nil
}

func (s *Store) locked(operation func() error) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(s.path+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if info, err := lock.Stat(); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s.lock is not a regular file", s.path)
	}
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("lock %s.lock: %w", s.path, err)
		}
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	return operation()
}

func readRegular(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	var buffer bytes.Buffer
	if _, err := buffer.ReadFrom(file); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func syncPath(path string, flags int) error {
	file, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return err
	}
	err = file.Sync()
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}
