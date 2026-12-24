package ompsessions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type JournalStore struct {
	path    string
	dsnFile string

	mu   sync.Mutex
	conn *Conn
	held *journalHeld
}

type journalHeld struct {
	size int64
	last uint64
	sums map[uint64][sha256.Size]byte
}

type journalLine struct {
	seq  uint64
	line []byte
}

func OpenJournalStore(env []string, path string) (*JournalStore, error) {
	file := strings.TrimSpace(shimwire.EnvValue(env, DSNFileVariable))
	if shimwire.EnvValue(env, StorageVariable) != SQLStorage || file == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("keep the journal %q: the session table keys it by an absolute path", path)
	}
	return &JournalStore{path: filepath.Clean(path), dsnFile: file}, nil
}

var journalCallTimeout = 10 * time.Second

func (s *JournalStore) Load(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, journalCallTimeout)
	defer cancel()
	return s.read(ctx)
}

func (s *JournalStore) Append(ctx context.Context, batch []byte) error {
	lines, err := journalLines(batch)
	if err != nil {
		return fmt.Errorf("append to the journal %s: %w", s.path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, journalCallTimeout)
	defer cancel()
	held, err := s.current(ctx)
	if err != nil {
		return err
	}
	from := len(lines)
	for i, line := range lines {
		sum, ok := held.sums[line.seq]
		switch {
		case ok && sum == sha256.Sum256(line.line):
			continue
		case ok:
			return fmt.Errorf("append to the journal %s: it holds seq %d with other bytes", s.path, line.seq)
		case line.seq <= held.last:
			return fmt.Errorf("append to the journal %s: seq %d is not above seq %d, the greatest it holds", s.path, line.seq, held.last)
		}
		from = i
		break
	}
	if from == len(lines) {
		return nil
	}
	added := lines[from:]
	content := batch[len(batch)-journalSize(added):]
	if held.size == Absent {
		err = Replace(ctx, s.conn, s.path, Absent, content, time.Now())
	} else {
		err = Append(ctx, s.conn, s.path, held.size, content, time.Now())
	}
	if err != nil {
		s.held = nil
		return err
	}
	held.size = max(held.size, 0) + int64(len(content))
	held.add(added)
	return nil
}

func (s *JournalStore) Replace(ctx context.Context, lines []byte) error {
	kept, err := journalLines(lines)
	if err != nil {
		return fmt.Errorf("replace the journal %s: %w", s.path, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, journalCallTimeout)
	defer cancel()
	held, err := s.current(ctx)
	if err != nil {
		return err
	}
	for _, line := range kept {
		if sum, ok := held.sums[line.seq]; ok && sum != sha256.Sum256(line.line) {
			return fmt.Errorf("replace the journal %s: it holds seq %d with other bytes", s.path, line.seq)
		}
	}
	if err := Replace(ctx, s.conn, s.path, held.size, lines, time.Now()); err != nil {
		s.held = nil
		return err
	}
	s.held = &journalHeld{size: int64(len(lines)), sums: make(map[uint64][sha256.Size]byte, len(kept))}
	s.held.add(kept)
	return nil
}

func (s *JournalStore) current(ctx context.Context) (*journalHeld, error) {
	if s.held != nil && s.conn != nil && !s.conn.IsClosed() {
		return s.held, nil
	}
	if _, err := s.read(ctx); err != nil {
		return nil, err
	}
	return s.held, nil
}

func (s *JournalStore) read(ctx context.Context) ([]byte, error) {
	s.held = nil
	if err := s.connect(ctx); err != nil {
		return nil, fmt.Errorf("keep the journal %s: %w", s.path, err)
	}
	content, ok, err := Read(ctx, s.conn, s.path)
	if err != nil {
		return nil, err
	}
	held := &journalHeld{size: Absent, sums: map[uint64][sha256.Size]byte{}}
	if ok {
		lines, err := journalLines(content)
		if err != nil {
			return nil, fmt.Errorf("the journal %s the session table holds: %w", s.path, err)
		}
		held.size = int64(len(content))
		held.add(lines)
	}
	s.held = held
	return content, nil
}

func (s *JournalStore) connect(ctx context.Context) error {
	if s.conn != nil && !s.conn.IsClosed() {
		return nil
	}
	dsn, err := ReadDSN(s.dsnFile)
	if err != nil {
		return err
	}
	if dsn, err = journalClientURL(dsn); err != nil {
		return err
	}
	conn, err := ConnectURL(ctx, dsn)
	if err != nil {
		return err
	}
	if err := CreateTables(ctx, conn); err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeBound)
		_ = conn.Close(closeCtx)
		cancel()
		return err
	}
	s.conn = conn
	return nil
}

func (h *journalHeld) add(lines []journalLine) {
	for _, line := range lines {
		h.sums[line.seq] = sha256.Sum256(line.line)
		h.last = max(h.last, line.seq)
	}
}

func journalLines(data []byte) ([]journalLine, error) {
	if len(data) > 0 && data[len(data)-1] != '\n' {
		return nil, errors.New("its last line is not whole")
	}
	var lines []journalLine
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n') + 1
		line := data[:end]
		data = data[end:]
		var record struct {
			Seq *uint64 `json:"seq"`
		}
		if err := json.Unmarshal(line, &record); err != nil {
			return nil, fmt.Errorf("line %d is no journal record: %w", len(lines)+1, err)
		}
		if record.Seq == nil || *record.Seq == 0 {
			return nil, fmt.Errorf("line %d has no positive seq", len(lines)+1)
		}
		if n := len(lines); n > 0 && *record.Seq <= lines[n-1].seq {
			return nil, fmt.Errorf("seq %d follows seq %d", *record.Seq, lines[n-1].seq)
		}
		lines = append(lines, journalLine{seq: *record.Seq, line: line})
	}
	return lines, nil
}

func journalSize(lines []journalLine) int {
	size := 0
	for _, line := range lines {
		size += len(line.line)
	}
	return size
}

func journalClientURL(dsn string) (string, error) {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return dsn, nil
	}
	socket := parsed.Query().Get("path")
	if socket == "" {
		return dsn, nil
	}
	if !filepath.IsAbs(socket) || filepath.Base(socket) != SocketName {
		return "", fmt.Errorf("%s names no absolute path to a %s socket", dsnFileSetting, SocketName)
	}
	return Endpoint{SocketDir: filepath.Dir(socket), Database: strings.TrimPrefix(parsed.Path, "/"), User: parsed.User.Username()}.ClientURL(), nil
}
