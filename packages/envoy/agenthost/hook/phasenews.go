package hook

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/sjawhar/envoy/agenthost/hookkit"
	"modernc.org/sqlite"
)

const phaseNewsSchema = `
      PRAGMA busy_timeout = 500;
      CREATE TABLE IF NOT EXISTS phase_input (
        sequence INTEGER PRIMARY KEY,
        claim_token TEXT NOT NULL,
        generation INTEGER NOT NULL,
        wait_id TEXT,
        waiting_on TEXT,
        wake_at TEXT,
        inbox TEXT,
        entry TEXT,
        output_digest TEXT,
        update_mark TEXT,
        take_generation INTEGER,
        message_id TEXT,
        turn_id TEXT,
        reservation TEXT,
        host_confirmed INTEGER NOT NULL DEFAULT 0,
        settled INTEGER NOT NULL DEFAULT 0,
        UNIQUE (claim_token, inbox, entry)
      );
      CREATE TABLE IF NOT EXISTS managed_handoff (
        claim_token TEXT NOT NULL,
        message_id TEXT NOT NULL,
        attempt INTEGER,
        sequence INTEGER NOT NULL UNIQUE,
        client_id TEXT NOT NULL UNIQUE,
        content TEXT NOT NULL,
        event_id TEXT,
        declaration INTEGER,
        wait_id TEXT,
        hook_declaration INTEGER,
        admission TEXT NOT NULL DEFAULT 'prepared'
          CHECK (admission IN ('prepared', 'attempted', 'accepted')),
        PRIMARY KEY (claim_token, message_id)
      );
      CREATE TABLE IF NOT EXISTS managed_acceptance (
        claim_token TEXT NOT NULL,
        generation INTEGER NOT NULL,
        message_id TEXT NOT NULL,
        attempt INTEGER NOT NULL,
        request TEXT NOT NULL,
        declaration INTEGER,
        wait_id TEXT,
        PRIMARY KEY (claim_token, message_id, attempt)
      );
      CREATE TABLE IF NOT EXISTS hook_wait_target (
        sequence INTEGER PRIMARY KEY,
        declaration INTEGER,
        observed_wait_id TEXT,
        taken INTEGER NOT NULL DEFAULT 0
      );
      CREATE TABLE IF NOT EXISTS wait_publication (
        sequence INTEGER PRIMARY KEY,
        predecessor INTEGER CHECK (predecessor < sequence)
      );
      CREATE TABLE IF NOT EXISTS retired_wait (
        claim_token TEXT NOT NULL,
        wait_id TEXT NOT NULL,
        PRIMARY KEY (claim_token, wait_id)
      );
    `

const handoffAttemptColumn = "SELECT 1 FROM pragma_table_info('managed_handoff') WHERE name = 'attempt'"

const reserveHookInput = `INSERT INTO phase_input (claim_token, generation, inbox, entry, take_generation, message_id, turn_id, reservation)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?)
         ON CONFLICT (claim_token, inbox, entry) DO UPDATE SET take_generation = excluded.take_generation,
           turn_id = excluded.turn_id, reservation = excluded.reservation,
           message_id = COALESCE(excluded.message_id, phase_input.message_id)
         WHERE phase_input.settled = 0 AND phase_input.host_confirmed = 0
           AND phase_input.reservation IS NULL AND phase_input.take_generation <= excluded.take_generation
           AND NOT EXISTS (SELECT 1 FROM managed_handoff
             WHERE sequence = phase_input.sequence AND admission <> 'prepared')`

const captureHookWaitTarget = `
        INSERT INTO hook_wait_target (sequence, declaration, observed_wait_id)
        SELECT hook.sequence, COALESCE(native.hook_declaration, native.declaration, ?),
          CASE WHEN native.hook_declaration IS NULL AND native.declaration IS NULL AND NOT EXISTS (
            SELECT 1 FROM retired_wait WHERE claim_token = hook.claim_token AND wait_id = ?
          ) THEN ? END
        FROM phase_input AS hook
        LEFT JOIN managed_handoff AS native ON native.sequence = hook.sequence
        WHERE hook.claim_token = ? AND hook.inbox = ? AND hook.entry = ?
        ON CONFLICT (sequence) DO NOTHING
      `

const readWaitDeclarationQuery = `
    SELECT input.sequence, input.wait_id AS id, input.settled AS refused,
      input.waiting_on AS waitingOn, input.wake_at AS wakeAt, (retired.wait_id IS NOT NULL) AS retired
    FROM phase_input AS input
    LEFT JOIN retired_wait AS retired ON retired.claim_token = input.claim_token
      AND retired.wait_id = input.wait_id
    WHERE input.claim_token = ? AND input.generation <= ? AND input.sequence = ? AND input.waiting_on IS NOT NULL
  `

const readPublishedPredecessorQuery = `
    SELECT predecessor FROM wait_publication WHERE sequence = ?
  `

const releaseHookInput = `
        UPDATE phase_input SET reservation = NULL, output_digest = NULL, update_mark = NULL
        WHERE claim_token = ? AND take_generation <= ? AND inbox = ? AND entry = ?
          AND reservation = ? AND host_confirmed = 0
        RETURNING sequence
      `

const findReservedHookInput = `
        SELECT sequence FROM phase_input
        WHERE claim_token = ? AND take_generation <= ? AND inbox = ? AND entry = ?
          AND reservation = ?
      `

const returnHookInput = `UPDATE phase_input
           SET reservation = NULL, output_digest = NULL, update_mark = NULL,
               host_confirmed = 0, settled = 0
           WHERE sequence = ?`

const completeHookInput = `
      UPDATE phase_input SET output_digest = ?, update_mark = ?
      WHERE claim_token = ? AND take_generation = ? AND inbox = ? AND entry = ? AND reservation = ?
    `

var errHookOutputReceiptMissing = errors.New("The Codex hook output receipt is missing")

func codexPhaseNewsDirectory(home, thread string) (string, error) {
	if !strings.HasPrefix(home, "/") || !roleThreadShape.MatchString(thread) {
		return "", errors.New("Codex phase news requires the native parent thread and home")
	}
	return filepath.Join(home, ".legion-phase-news", thread), nil
}

type phaseJournal struct {
	db   *sql.DB
	conn *sql.Conn
}

type sqliteError struct {
	message string
	code    int
}

func (e *sqliteError) Error() string { return e.message }

func (e *sqliteError) Name() string { return "SQLiteError" }

func sqliteFailure(err error) error {
	var failure *sqlite.Error
	if !errors.As(err, &failure) {
		return err
	}
	message := strings.TrimSuffix(failure.Error(), " (SQLITE_BUSY)")
	message = strings.TrimSuffix(message, " ("+strconv.Itoa(failure.Code())+")")
	if _, detail, found := strings.Cut(message, ": "); found {
		message = detail
	}
	return &sqliteError{message: message, code: failure.Code()}
}

func sqliteFileURI(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

func privatePhaseDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !hookkit.HasErrnoCode(err, "EEXIST") {
		return hookkit.NodeError(err, "mkdir", path, "")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return hookkit.NodeError(err, "lstat", path, "")
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 || !ownedByWorker(info) {
		return errors.New("The Codex phase news directory must be private and owned by the worker")
	}
	return nil
}

func openPhaseNews(home, thread string) (*phaseJournal, error) {
	directory, err := codexPhaseNewsDirectory(home, thread)
	if err != nil {
		return nil, err
	}
	if err := privatePhaseDirectory(filepath.Dir(directory)); err != nil {
		return nil, err
	}
	if err := privatePhaseDirectory(directory); err != nil {
		return nil, err
	}
	path := filepath.Join(directory, "phase-inputs.sqlite")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case err == nil:
		file.Close()
	case !hookkit.HasErrnoCode(err, "EEXIST"):
		return nil, hookkit.NodeError(err, "open", path, "")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, hookkit.NodeError(err, "lstat", path, "")
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !ownedByWorker(info) {
		return nil, errors.New("The Codex phase inputs must be a private file owned by the worker")
	}
	db, err := sql.Open("sqlite", sqliteFileURI(path))
	if err != nil {
		return nil, sqliteFailure(err)
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		return nil, sqliteFailure(err)
	}
	journal := &phaseJournal{db: db, conn: conn}
	if _, err := journal.run(phaseNewsSchema); err != nil {
		journal.close()
		return nil, err
	}
	if err := journal.addHandoffAttempt(); err != nil {
		journal.close()
		return nil, err
	}
	return journal, nil
}

func (j *phaseJournal) close() {
	j.conn.Close()
	j.db.Close()
}

func (j *phaseJournal) run(query string, args ...any) (int64, error) {
	result, err := j.conn.ExecContext(context.Background(), query, args...)
	if err != nil {
		return 0, sqliteFailure(err)
	}
	changes, err := result.RowsAffected()
	if err != nil {
		return 0, sqliteFailure(err)
	}
	return changes, nil
}

func (j *phaseJournal) get(query string, args []any, into ...any) (bool, error) {
	err := j.conn.QueryRowContext(context.Background(), query, args...).Scan(into...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, sqliteFailure(err)
	}
	return true, nil
}

func (j *phaseJournal) transaction(begin string, body func() error) error {
	if _, err := j.run(begin); err != nil {
		return err
	}
	if err := body(); err != nil {
		_, _ = j.run("ROLLBACK")
		return err
	}
	if _, err := j.run("COMMIT"); err != nil {
		_, _ = j.run("ROLLBACK")
		return err
	}
	return nil
}

func (j *phaseJournal) addHandoffAttempt() error {
	var one any
	found, err := j.get(handoffAttemptColumn, nil, &one)
	if err != nil || found {
		return err
	}
	return j.transaction("BEGIN IMMEDIATE", func() error {
		found, err := j.get(handoffAttemptColumn, nil, &one)
		if err != nil || found {
			return err
		}
		_, err = j.run("ALTER TABLE managed_handoff ADD COLUMN attempt INTEGER")
		return err
	})
}

func withPhaseNews(parent *managedParent, body func(*phaseJournal) error) error {
	journal, err := openPhaseNews(parent.Home, parent.SessionID)
	if err != nil {
		return err
	}
	defer journal.close()
	return body(journal)
}

func readPrivateWaitMark(path string, limit int64) (string, bool, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return "", false, nil
		}
		return "", false, hookkit.NodeError(err, "open", path, "")
	}
	defer syscall.Close(fd)
	var info syscall.Stat_t
	if err := syscall.Fstat(fd, &info); err != nil {
		return "", false, hookkit.NodeError(err, "fstat", "", "")
	}
	if info.Mode&syscall.S_IFMT != syscall.S_IFREG || info.Mode&0o777 != 0o600 || int(info.Uid) != os.Getuid() || info.Size > limit {
		return "", false, errors.New("The Codex wait mark must be a small private worker file")
	}
	buffer := make([]byte, limit+1)
	size, err := syscall.Pread(fd, buffer, 0)
	if err != nil {
		return "", false, hookkit.NodeError(err, "read", "", "")
	}
	if int64(size) != info.Size {
		return "", false, errors.New("The Codex wait mark was not read in full")
	}
	return hookkit.DecodeUTF8(buffer[:size]), true, nil
}

func readPublishedWaitSequence(fence string) (any, error) {
	text, present, err := readPrivateWaitMark(fence, 16)
	if err != nil || !present {
		return nil, err
	}
	sequence := hookkit.StringToNumber(text)
	if !isSafeInteger(sequence) || sequence < 1 || hookkit.FormatJSNumber(sequence) != text {
		return nil, errors.New("The Codex wait declaration fence is not a positive sequence")
	}
	return int64(sequence), nil
}

type codexWaitDeclaration struct {
	sequence any
	refused  any
	retired  any
}

func (j *phaseJournal) readWaitDeclaration(parent *managedParent, sequence any) (*codexWaitDeclaration, error) {
	var wait codexWaitDeclaration
	var id, waitingOn, wakeAt any
	found, err := j.get(readWaitDeclarationQuery, []any{parent.ClaimToken, parent.Generation, sequence},
		&wait.sequence, &id, &wait.refused, &waitingOn, &wakeAt, &wait.retired)
	if err != nil || !found {
		return nil, err
	}
	return &wait, nil
}

func (j *phaseJournal) readPublishedPredecessor(parent *managedParent, sequence any) (*codexWaitDeclaration, bool, error) {
	var predecessor any
	found, err := j.get(readPublishedPredecessorQuery, []any{sequence}, &predecessor)
	if err != nil || !found {
		return nil, false, err
	}
	if predecessor == nil {
		return nil, true, nil
	}
	wait, err := j.readWaitDeclaration(parent, predecessor)
	if err != nil || wait == nil {
		return nil, false, err
	}
	return wait, true, nil
}

func (j *phaseJournal) readPublishedWait(parent *managedParent, published any) (*codexWaitDeclaration, error) {
	if published == nil {
		return nil, nil
	}
	wait, err := j.readWaitDeclaration(parent, published)
	if err != nil {
		return nil, err
	}
	if wait == nil {
		return nil, errors.New("The published Codex wait has no matching declaration")
	}
	for wait != nil && sqlTruthy(wait.refused) {
		prior, known, err := j.readPublishedPredecessor(parent, wait.sequence)
		if err != nil {
			return nil, err
		}
		if !known {
			break
		}
		wait = prior
	}
	if wait == nil || sqlTruthy(wait.retired) {
		return nil, nil
	}
	return wait, nil
}

func sqlTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case int64:
		return v != 0
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	case bool:
		return v
	default:
		return true
	}
}

func (r *Run) prepareCodexHookNews(parent *managedParent, inbox, entry, messageID, turnID, reservation string) (bool, error) {
	reserved := false
	err := withPhaseNews(parent, func(journal *phaseJournal) error {
		return journal.transaction("BEGIN IMMEDIATE", func() error {
			changes, err := journal.run(reserveHookInput, parent.ClaimToken, parent.Generation, inbox, entry,
				parent.Generation, messageID, turnID, reservation)
			if err != nil || changes != 1 {
				return err
			}
			directory, err := codexPhaseNewsDirectory(parent.Home, parent.SessionID)
			if err != nil {
				return err
			}
			publication, err := readPublishedWaitSequence(filepath.Join(directory, "wait-declaration-sequence"))
			if err != nil {
				return err
			}
			wait, err := journal.readPublishedWait(parent, publication)
			if err != nil {
				return err
			}
			var observed any
			if publication == nil {
				text, _, err := readPrivateWaitMark(filepath.Join(directory, "observed-wait-"+strconv.FormatInt(parent.Generation, 10)), 128)
				if err != nil {
					return err
				}
				if text != "" {
					observed = text
				}
			}
			var declaration any
			if wait != nil {
				declaration = wait.sequence
			}
			if _, err := journal.run(captureHookWaitTarget, declaration, observed, observed, parent.ClaimToken, inbox, entry); err != nil {
				return err
			}
			reserved = true
			return nil
		})
	})
	if err != nil {
		return false, err
	}
	return reserved, nil
}

func (r *Run) releaseCodexHookTake(parent *managedParent, inbox, entry, reservation string) error {
	return withPhaseNews(parent, func(journal *phaseJournal) error {
		return journal.transaction("BEGIN IMMEDIATE", func() error {
			var sequence any
			found, err := journal.get(releaseHookInput, []any{parent.ClaimToken, parent.Generation, inbox, entry, reservation}, &sequence)
			if err != nil || !found {
				return err
			}
			_, err = journal.run("DELETE FROM hook_wait_target WHERE sequence = ? AND taken = 0", sequence)
			return err
		})
	})
}

func (r *Run) returnCodexHookTake(parent *managedParent, inbox, entry, reservation string) error {
	return withPhaseNews(parent, func(journal *phaseJournal) error {
		return journal.transaction("BEGIN IMMEDIATE", func() error {
			var sequence any
			found, err := journal.get(findReservedHookInput, []any{parent.ClaimToken, parent.Generation, inbox, entry, reservation}, &sequence)
			if err != nil || !found {
				return err
			}
			if _, err := journal.run("UPDATE hook_wait_target SET taken = 1 WHERE sequence = ?", sequence); err != nil {
				return err
			}
			if err := retryHookTake(inbox, entry); err != nil && !hookkit.HasErrnoCode(err, "ENOENT") {
				return err
			}
			_, err = journal.run(returnHookInput, sequence)
			return err
		})
	})
}

func (r *Run) completeCodexHookOutput(parent *managedParent, inbox string, entries []string, digest, reservation string, updateMark *string) error {
	if len(entries) == 0 {
		return nil
	}
	var mark any
	if updateMark != nil {
		mark = *updateMark
	}
	return withPhaseNews(parent, func(journal *phaseJournal) error {
		return journal.transaction("BEGIN", func() error {
			for _, entry := range entries {
				changes, err := journal.run(completeHookInput, digest, mark, parent.ClaimToken, parent.Generation, inbox, entry, reservation)
				if err != nil {
					return err
				}
				if changes != 1 {
					return errHookOutputReceiptMissing
				}
			}
			return nil
		})
	})
}

func codexHookContextDigest(context string) string {
	sum := sha256.Sum256([]byte(strings.TrimFunc(context, func(r rune) bool {
		return unicode.Is(unicode.White_Space, r)
	})))
	return hex.EncodeToString(sum[:])
}
