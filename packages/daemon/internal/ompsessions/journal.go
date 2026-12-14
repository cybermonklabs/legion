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

// JournalStore keeps a Claude Code bridge's journal in Oh My Pi's session table, beside the
// bridge's own file, so the pod's disk dying loses no line the store confirmed. The row at the
// journal's absolute path holds the journal's lines, one JSON object each with its seq, read as
// any session is (Read) and written with Append and Replace. It is the bridge's JournalSink
// (claudebridge.JournalSink), which the bridge's process opens from its environment
// (OpenJournalStore).
type JournalStore struct {
	path    string
	dsnFile string

	// mu holds the calls to one at a time: a Conn runs one transaction at a time.
	mu   sync.Mutex
	conn *Conn
	// held is the row as this store last read or wrote it, nil while that is not known: before
	// the first call, and after any call that failed, whose write may or may not have landed.
	held *journalHeld
}

// journalHeld is what the row holds: its byte_len (Absent for no row), its greatest seq, and the
// sha256 of each of its lines by seq.
type journalHeld struct {
	size int64
	last uint64
	sums map[uint64][sha256.Size]byte
}

// journalLine is one whole line of a journal and its seq.
type journalLine struct {
	seq  uint64
	line []byte
}

// OpenJournalStore is the store of the journal at path for a process whose environment is env:
// nil where env keeps no session in a database (StorageVariable is not SQLStorage, or
// DSNFileVariable names no file), so the journal is its local file alone. It connects nothing. A
// call opens a connection when the store holds none open, reading the URL file afresh, in either
// spelling the file holds (journalClientURL); a database it cannot reach is that call's error.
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

// journalCallTimeout bounds each call of a journal store, its connection's opening and its
// statements alike: a database that answers nothing, or stalls once connected, fails the call
// rather than hold the bridge's answer, which then takes its journal as unwritable. A call cut
// short closes its connection (inTransaction), and the next opens another. A test shortens it.
var journalCallTimeout = 10 * time.Second

// Load is every line the row holds, in seq order, and none where the table holds no row.
func (s *JournalStore) Load(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, journalCallTimeout)
	defer cancel()
	return s.read(ctx)
}

// Append adds batch, whole lines in rising seq order, to the row. A line whose seq the row holds
// must be the line it holds, byte for byte, and is not stored again, so a batch given again after
// an answer that was lost is taken once. Every other line must have a seq above each seq the row
// holds. Seqs may skip: a rewrite keeps each record's seq.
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

// Replace makes the row hold exactly lines, whole lines in rising seq order, in one transaction,
// so one that fails leaves the row as it was. A line whose seq the row holds must be the line it
// holds, byte for byte: a rewrite keeps each record whole.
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

// current is what the row holds: as this store last left it on the connection it holds, or read
// now.
func (s *JournalStore) current(ctx context.Context) (*journalHeld, error) {
	if s.held != nil && s.conn != nil && !s.conn.IsClosed() {
		return s.held, nil
	}
	if _, err := s.read(ctx); err != nil {
		return nil, err
	}
	return s.held, nil
}

// read reads the row and takes what it holds as held. A row that is not whole journal lines in
// rising seq order is refused: the store writes no other.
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

// connect opens the store's connection when it holds none open, and makes Oh My Pi's tables, as
// the launcher's keeper does before its first write.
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

// journalLines reads data as whole journal lines, each a JSON object with a positive seq, the
// seqs rising.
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

// journalClientURL is dsn as pgx dials it. The URL file of a generation with a session database
// of its own holds the agent's spelling (Endpoint.AgentURL), which names the socket whole in a
// `path` parameter that pgx would send the server as a setting it refuses; that becomes the
// client's spelling of the same socket, database and login (Endpoint.ClientURL). Any other URL is
// pgx's already, and one that does not parse is left to ConnectURL to refuse without its password.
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
