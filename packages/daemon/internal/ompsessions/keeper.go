package ompsessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const KeeperMetadataPrefix = ".legion-keeper/"

var (
	ErrStaleKeeper = errors.New("another keeper opening owns the session")
	ErrKeeperFiles = errors.New("a keeper names files other than its session's own")
)

type KeeperFence struct {
	Claim      string `json:"claim"`
	Session    string `json:"session"`
	Generation uint64 `json:"generation"`
	Owner      string `json:"owner"`
}

type KeeperFiles struct {
	Transcript string `json:"transcript"`
	Phase      string `json:"phase"`
	Records    string `json:"records"`
	Sources    string `json:"sources,omitempty"`
}

type UnfencedWrite struct {
	ID              string `json:"id"`
	PreviousByteLen int64  `json:"previousByteLen"`
	CurrentByteLen  int64  `json:"currentByteLen"`
}

func (w *UnfencedWrite) moved() bool {
	return w != nil && w.PreviousByteLen != w.CurrentByteLen
}

// KeeperState is what the last opening of a session stored. A launcher whose plugin keeps no host records stores it without KeepsRecords.
// The next opening then reports an unfenced write, of no bytes where that launcher kept the fence, because the records miss what the session did under it.
type KeeperState struct {
	Fence           KeeperFence    `json:"fence"`
	Files           KeeperFiles    `json:"files"`
	TranscriptBytes int64          `json:"transcriptBytes"`
	Unfenced        *UnfencedWrite `json:"unfencedWrite,omitempty"`
	SourcesPending  bool           `json:"sourcesPending,omitempty"`
	KeepsRecords    bool           `json:"keepsRecords,omitempty"`
}

type KeeperRange struct {
	Path       string
	Start, End int64
}

type KeeperRow struct {
	Content []byte
	Written time.Time
}

type KeeperOpening struct {
	KeeperState
	Rows map[string]KeeperRow
}

// KeeperEmptyPhase is the row that a claim makes for a phase reminder's record that no plugin has written.
const KeeperEmptyPhase = "{}"

// KeeperUnsaved gives the bytes that a claim adds to the row of the file at path, and when the file was written, also where it adds none.
// The time is zero where the row keeps its own: there is no such file, it begins with exactly the bytes of the row and adds nothing to it, or each holds a line that the other lacks.
// It can run more than once.
type KeeperUnsaved func(path string, row []byte) (added []byte, written time.Time)

// KeeperSourcesPath names the source list beside a Claude Code transcript.
func KeeperSourcesPath(transcript string) string {
	if transcript == "" {
		return ""
	}
	return strings.TrimSuffix(transcript, ".jsonl") + ".envoy-sources.ndjson"
}

func (f KeeperFence) path() string { return KeeperMetadataPrefix + f.Claim + "/" + f.Session }

func (f KeeperFence) valid() bool {
	return f.Claim != "" && f.Session != "" && !strings.ContainsAny(f.Claim+f.Session, "/\x00") && f.Generation > 0 && f.Owner != ""
}

func (f KeeperFiles) valid() bool {
	return f.Phase != "" && f.Records != "" && !slices.ContainsFunc([]string{f.Transcript, f.Phase, f.Records, f.Sources},
		func(path string) bool { return strings.HasPrefix(path, KeeperMetadataPrefix) })
}

func (f KeeperFiles) holds(path string) bool {
	return path != "" && (path == f.Transcript || path == f.Phase || path == f.Records || path == f.Sources)
}

func lockKeeper(ctx context.Context, p pinned, fence KeeperFence) (KeeperState, error) {
	var raw string
	var state KeeperState
	err := p.queryRow(ctx, "SELECT content FROM public.omp_session_files WHERE path = $1 FOR UPDATE", fence.path()).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, ErrStaleKeeper
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return state, fmt.Errorf("decode the keeper's ownership: %w", err)
	}
	return state, nil
}

func ownKeeper(ctx context.Context, p pinned, fence KeeperFence) (KeeperState, error) {
	state, err := lockKeeper(ctx, p, fence)
	if err == nil && state.Fence != fence {
		err = ErrStaleKeeper
	}
	return state, err
}

func storeKeeper(ctx context.Context, p pinned, state KeeperState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = p.exec(ctx, "UPDATE public.omp_session_files SET content = $2, byte_len = $3 WHERE path = $1",
		state.Fence.path(), string(raw), len(raw))
	return err
}

func storedLength(ctx context.Context, p pinned, path string) (int64, error) {
	var length int64
	err := p.queryRow(ctx, "SELECT COALESCE(byte_len, octet_length(content) + COALESCE((SELECT sum(octet_length(content)) "+
		"FROM public.omp_session_files_parts WHERE path = $1), 0))::bigint FROM public.omp_session_files WHERE path = $1 FOR UPDATE", path).Scan(&length)
	if errors.Is(err, pgx.ErrNoRows) {
		return Absent, nil
	}
	return length, err
}

func keeperTransaction(ctx context.Context, conn *Conn, fn func(pinned) error) error {
	return inTransaction(ctx, conn, false, func(p pinned) error {
		if _, err := p.exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '10s'"); err != nil {
			return err
		}
		return fn(p)
	})
}

func claimRow(ctx context.Context, p pinned, path, blank string, opens bool, unsaved KeeperUnsaved) (before int64, claimed KeeperRow, err error) {
	var row []byte
	var length, mtime int64
	err = p.queryRow(ctx, "SELECT content, COALESCE(byte_len, -1), mtime_ms FROM public.omp_session_files WHERE path = $1 FOR UPDATE", path).
		Scan(&row, &length, &mtime)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := p.exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, 0, $3)",
			path, blank, len(blank)); err != nil {
			return 0, KeeperRow{}, err
		}
		before, row, length, opens, err = Absent, []byte(blank), int64(len(blank)), false, nil
	case err != nil:
		return 0, KeeperRow{}, err
	default:
		if row, err = appendParts(ctx, p, path, row); err != nil {
			return 0, KeeperRow{}, err
		}
		before = int64(len(row))
	}
	var added []byte
	written := time.UnixMilli(mtime)
	if unsaved != nil {
		lines, at := unsaved(path, row)
		added = lines
		if at.After(written) {
			written = at
		}
	}
	if opens {
		added = append([]byte{'\n'}, added...)
	}
	held := int64(len(row))
	row = append(row, added...)
	switch {
	case length != held:
		err = replaceContent(ctx, p, path, row, written)
	case len(added) > 0:
		err = appendContent(ctx, p, path, held, added, written)
	}
	return before, KeeperRow{Content: row, Written: written}, err
}

func originalKeeperRow(ctx context.Context, p pinned, path string) (KeeperRow, bool, error) {
	var row KeeperRow
	if path == "" {
		return row, false, nil
	}
	var mtime int64
	err := p.queryRow(ctx, "SELECT content, mtime_ms FROM public.omp_session_files WHERE path = $1 FOR UPDATE", path).Scan(&row.Content, &mtime)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeeperRow{}, false, nil
	}
	if err != nil {
		return row, false, err
	}
	row.Content, err = appendParts(ctx, p, path, row.Content)
	row.Written = time.UnixMilli(mtime)
	return row, true, err
}

// PreviewKeeperSources computes the source row a new owner would claim.
// Acquisition repeats the decision under the keeper lock with fresh evidence.
func PreviewKeeperSources(ctx context.Context, conn *Conn, fence KeeperFence, files KeeperFiles, capture KeeperSources) (KeeperRow, bool, []byte, error) {
	var held KeeperState
	metadata, found, err := Read(ctx, conn, fence.path())
	if err != nil {
		return KeeperRow{}, false, nil, err
	}
	if found {
		if err := json.Unmarshal(metadata, &held); err != nil {
			return KeeperRow{}, false, nil, err
		}
	}
	list, exists, err := Read(ctx, conn, files.Sources)
	if err != nil {
		return KeeperRow{}, false, nil, err
	}
	transcript, present, err := Read(ctx, conn, files.Transcript)
	if err != nil {
		return KeeperRow{}, false, nil, err
	}
	row, pending := plannedKeeperSources(fence, files, held, held.Fence != fence, capture,
		KeeperRow{Content: list}, exists, KeeperRow{Content: transcript}, present)
	return row, pending, transcript, nil
}

func plannedKeeperSources(fence KeeperFence, files KeeperFiles, held KeeperState, opens bool, capture KeeperSources,
	row KeeperRow, exists bool, transcript KeeperRow, transcriptExists bool) (KeeperRow, bool) {
	local := KeeperSourceEvidence{KeeperRow: row}
	if capture != nil {
		local = capture(files, transcript)
	}
	transcriptBytes := int64(Absent)
	if transcriptExists {
		transcriptBytes = int64(len(transcript.Content))
	}
	known, _ := KeeperSourceLines(row.Content)
	owned, spoken := held.Fence.Owner != "", len(bytes.Trim(transcript.Content, "\n")) > 0
	local.Unlisted = held.Unfenced.moved() || owned && transcriptBytes != held.TranscriptBytes ||
		owned && spoken && held.Files.Sources == ""
	content, pending := ReconcileKeeperSources(fence.Session, row.Content,
		held.SourcesPending || !exists && !spoken && held.Files.Sources == "", local)
	if bytes.Equal(content, known) {
		content = row.Content
	}
	if opens || len(content) <= len(row.Content) && !bytes.Equal(content, row.Content) {
		content = slices.Concat(content, bytes.Repeat([]byte{'\n'}, max(1, len(row.Content)+1-len(content))))
	}
	written := local.Written
	if written.IsZero() {
		written = time.UnixMilli(0)
	}
	if written.Before(row.Written) {
		written = row.Written
	}
	return KeeperRow{Content: content, Written: written}, pending
}

func claimSources(ctx context.Context, p pinned, fence KeeperFence, files KeeperFiles, held KeeperState, opens bool, capture KeeperSources) (KeeperRow, bool, error) {
	row, exists, err := originalKeeperRow(ctx, p, files.Sources)
	if err != nil {
		return KeeperRow{}, false, err
	}
	transcript, transcriptExists, err := originalKeeperRow(ctx, p, files.Transcript)
	if err != nil {
		return KeeperRow{}, false, err
	}
	planned, pending := plannedKeeperSources(fence, files, held, opens, capture, row, exists, transcript, transcriptExists)
	if !exists {
		if _, err := p.exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, '', 0, 0)", files.Sources); err != nil {
			return KeeperRow{}, false, err
		}
	}
	if err := replaceContent(ctx, p, files.Sources, planned.Content, planned.Written); err != nil {
		return KeeperRow{}, false, err
	}
	return planned, pending, nil
}

func appendParts(ctx context.Context, p pinned, path string, row []byte) ([]byte, error) {
	rows, err := p.query(ctx, "SELECT content FROM public.omp_session_files_parts WHERE path = $1 ORDER BY start_offset", path)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var part []byte
		if err := rows.Scan(&part); err != nil {
			return nil, err
		}
		row = append(row, part...)
	}
	return row, rows.Err()
}

// AcquireKeeper gives the session to fence. In the same transaction each row gets an empty line, so that a launcher that compares only its length
// finds that it moved, and then what unsaved gives for it. The opening holds each row as the claim left it, and when its file was written.
// check gets the files that the opening keeps, also those that the held row names, before any row is changed; its error ends the opening, and
// nothing is written.
func AcquireKeeper(ctx context.Context, conn *Conn, fence KeeperFence, files KeeperFiles, unsaved KeeperUnsaved, sources KeeperSources,
	check func(KeeperFiles) error) (KeeperOpening, error) {
	if !fence.valid() {
		return KeeperOpening{}, errors.New("own a session as its keeper: the fence names no claim, session, generation or owner")
	}
	if !files.valid() {
		return KeeperOpening{}, fmt.Errorf("own session %s as its keeper: %w", fence.Session, ErrKeeperFiles)
	}
	var opening KeeperOpening
	err := keeperTransaction(ctx, conn, func(p pinned) error {
		if _, err := p.exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, '{}', 0, 2) "+
			"ON CONFLICT (path) DO NOTHING", fence.path()); err != nil {
			return err
		}
		held, err := lockKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		owned, opens := held.Fence.Owner != "", held.Fence != fence
		if owned && opens && fence.Generation <= held.Fence.Generation {
			return ErrStaleKeeper
		}
		bound := files
		if bound.Transcript == "" {
			bound.Transcript = held.Files.Transcript
		}
		if bound.Sources == "" {
			bound.Sources = held.Files.Sources
		}
		if bound.Sources == "" && bound.Transcript != "" && sources != nil {
			bound.Sources = KeeperSourcesPath(bound.Transcript)
		}
		if err := check(bound); err != nil {
			return err
		}
		if owned && (bound.Phase != held.Files.Phase || bound.Records != held.Files.Records ||
			held.Files.Transcript != "" && bound.Transcript != held.Files.Transcript ||
			held.Files.Sources != "" && bound.Sources != held.Files.Sources) {
			return ErrKeeperFiles
		}
		opening = KeeperOpening{Rows: make(map[string]KeeperRow),
			KeeperState: KeeperState{Fence: fence, Files: bound, TranscriptBytes: Absent, Unfenced: held.Unfenced, KeepsRecords: true}}
		if bound.Sources != "" {
			row, pending, err := claimSources(ctx, p, fence, bound, held, opens, sources)
			if err != nil {
				return err
			}
			opening.Rows[bound.Sources], opening.SourcesPending = row, pending
		}
		for _, file := range []struct{ path, blank string }{{bound.Transcript, "\n"}, {bound.Phase, KeeperEmptyPhase}, {bound.Records, "\n"}} {
			if file.path == "" {
				continue
			}
			before, row, err := claimRow(ctx, p, file.path, file.blank, opens, unsaved)
			if err != nil {
				return err
			}
			opening.Rows[file.path] = row
			if file.path != bound.Transcript {
				continue
			}
			opening.TranscriptBytes = int64(len(row.Content))
			if owned && opens && (before != held.TranscriptBytes || !held.KeepsRecords) {
				previous := max(held.TranscriptBytes, 0)
				if held.Unfenced != nil {
					previous = held.Unfenced.PreviousByteLen
				}
				opening.Unfenced = &UnfencedWrite{ID: fence.Owner, PreviousByteLen: previous, CurrentByteLen: max(before, 0)}
			}
		}
		return storeKeeper(ctx, p, opening.KeeperState)
	})
	if err != nil {
		return KeeperOpening{}, fmt.Errorf("own session %s as its keeper: %w", fence.Session, err)
	}
	return opening, nil
}

// BindKeeperTranscript derives and reserves the source-list path before reserving the transcript.
func BindKeeperTranscript(ctx context.Context, conn *Conn, fence KeeperFence, path string) error {
	err := keeperTransaction(ctx, conn, func(p pinned) error {
		state, err := ownKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		source := KeeperSourcesPath(path)
		if state.Files.Sources != "" && source != state.Files.Sources {
			return ErrKeeperFiles
		}
		if state.Files.Transcript == path {
			return nil
		}
		if state.Files.Transcript != "" {
			return ErrKeeperFiles
		}
		held := state
		state.Files.Transcript = path
		state.Files.Sources = source
		if !state.Files.valid() || path == "" {
			return ErrKeeperFiles
		}
		if source != "" {
			_, pending, err := claimSources(ctx, p, fence, state.Files, held, true, nil)
			if err != nil {
				return err
			}
			state.SourcesPending = pending
		}
		_, row, err := claimRow(ctx, p, path, "\n", true, nil)
		if err != nil {
			return err
		}
		state.TranscriptBytes = int64(len(row.Content))
		return storeKeeper(ctx, p, state)
	})
	if err != nil {
		return fmt.Errorf("bind session %s to its keeper: %w", path, err)
	}
	return nil
}

// WriteKeeper checks ownership and the expected row length in the write transaction.
// A transcript write also requires the last confirmed source-row length and locks sources before the transcript.
func WriteKeeper(ctx context.Context, conn *Conn, fence KeeperFence, path string, saved, sources int64, content []byte, mtime time.Time, appended bool) (int64, error) {
	var length int64
	var moved *MovedError
	err := keeperTransaction(ctx, conn, func(p pinned) error {
		moved = nil
		state, err := ownKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		if !state.Files.holds(path) {
			return ErrKeeperFiles
		}
		if path == state.Files.Transcript && state.Files.Sources != "" {
			if err := checkKeeperSources(ctx, p, state.Files.Sources, sources); err != nil {
				return err
			}
		}
		held, err := storedLength(ctx, p, path)
		if err != nil {
			return err
		}
		if held != saved || held == Absent {
			moved = &MovedError{Path: path, Saved: saved, Held: held}
			return moved
		}
		if path == state.Files.Sources {
			if !appended && !state.SourcesPending {
				row, _, err := originalKeeperRow(ctx, p, path)
				if err != nil {
					return err
				}
				known, valid := KeeperSourceLines(row.Content)
				if valid || !bytes.HasPrefix(content, known) || !bytes.Contains(content, KeeperIncompleteSources(fence.Session)) {
					return errors.New("the source-list rewrite would erase saved source evidence")
				}
			}
			if len(bytes.Trim(content, "\n")) > 0 {
				if _, valid := KeeperSourceLines(content); !valid {
					return errors.New("the source list must contain only complete JSON lines")
				}
				state.SourcesPending = false
			}
		}
		base := int64(0)
		if appended {
			base = held
		}
		written := base + int64(len(content))
		length = max(written, held+1)
		payload := content
		if length > written {
			payload = slices.Concat(content, bytes.Repeat([]byte{'\n'}, int(length-written)))
		}
		if appended {
			err = appendContent(ctx, p, path, held, payload, mtime)
		} else {
			err = replaceContent(ctx, p, path, payload, mtime)
		}
		if err != nil {
			return err
		}
		if path == state.Files.Transcript {
			state.TranscriptBytes = length
		} else if path != state.Files.Sources {
			return nil
		}
		return storeKeeper(ctx, p, state)
	})
	if moved != nil {
		return 0, moved
	}
	if err != nil {
		return 0, fmt.Errorf("write session %s: %w", path, err)
	}
	return length, nil
}

func ReadKeeper(ctx context.Context, conn *Conn, fence KeeperFence, path string) (content []byte, ok bool, err error) {
	err = keeperTransaction(ctx, conn, func(p pinned) error {
		content, ok = nil, false
		state, err := ownKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		if !state.Files.holds(path) {
			return ErrKeeperFiles
		}
		length, err := storedLength(ctx, p, path)
		if err != nil || length == Absent {
			return err
		}
		ok = true
		read, err := readRanges(ctx, p, path, []KeeperRange{{Path: path, End: length}})
		if err != nil {
			return err
		}
		content = read[0]
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("read session %s: %w", path, err)
	}
	return content, ok, nil
}

// ReadKeeperRanges confirms owned bytes, requiring the confirmed source-row length for transcript ranges.
func ReadKeeperRanges(ctx context.Context, conn *Conn, fence KeeperFence, sources int64, ranges []KeeperRange) ([][]byte, error) {
	var content [][]byte
	err := keeperTransaction(ctx, conn, func(p pinned) error {
		content = make([][]byte, len(ranges))
		state, err := ownKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		places := make(map[string][]int)
		for i, r := range ranges {
			if !state.Files.holds(r.Path) {
				return ErrKeeperFiles
			}
			places[r.Path] = append(places[r.Path], i)
		}
		if _, transcript := places[state.Files.Transcript]; transcript && state.Files.Sources != "" {
			if err := checkKeeperSources(ctx, p, state.Files.Sources, sources); err != nil {
				return err
			}
		}
		for path, at := range places {
			length, err := storedLength(ctx, p, path)
			if err != nil {
				return err
			}
			own := make([]KeeperRange, len(at))
			for n, i := range at {
				if r := ranges[i]; r.Start < 0 || r.End <= r.Start || r.End > length {
					return fmt.Errorf("session %s holds %s, not the bytes from %d to %d", path, describeLength(length), r.Start, r.End)
				}
				own[n] = ranges[i]
			}
			read, err := readRanges(ctx, p, path, own)
			if err != nil {
				return err
			}
			for n, i := range at {
				content[i] = read[n]
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the keeper's saved bytes: %w", err)
	}
	return content, nil
}

func readRanges(ctx context.Context, p pinned, path string, ranges []KeeperRange) ([][]byte, error) {
	content := make([][]byte, len(ranges))
	starts, ends := make([]int64, len(ranges)), make([]int64, len(ranges))
	for i, r := range ranges {
		content[i] = make([]byte, 0, min(r.End-r.Start, partBytes))
		starts[i], ends[i] = r.Start, r.End
	}
	rows, err := p.query(ctx,
		"SELECT stored.start_offset, octet_length(stored.content)::bigint, needed.first, "+
			"substring(convert_to(stored.content, 'UTF8') FROM (needed.first - stored.start_offset + 1)::int FOR (needed.past - needed.first)::int) "+
			"FROM (SELECT 0::bigint AS start_offset, content FROM public.omp_session_files WHERE path = $1 "+
			"UNION ALL SELECT start_offset, content FROM public.omp_session_files_parts WHERE path = $1 AND start_offset < $5::bigint) AS stored "+
			"CROSS JOIN LATERAL (SELECT GREATEST(min(wanted.first), stored.start_offset) AS first, "+
			"LEAST(max(wanted.past), stored.start_offset + octet_length(stored.content)) AS past "+
			"FROM unnest($2::bigint[], $3::bigint[]) AS wanted (first, past) "+
			"WHERE wanted.first < stored.start_offset + octet_length(stored.content) AND wanted.past > stored.start_offset "+
			"HAVING count(*) > 0) AS needed "+
			"WHERE stored.start_offset + octet_length(stored.content) > $4::bigint ORDER BY stored.start_offset",
		path, starts, ends, slices.Min(starts), slices.Max(ends))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var start, length, first int64
		var piece []byte
		if err := rows.Scan(&start, &length, &first, &piece); err != nil {
			return nil, err
		}
		for i, r := range ranges {
			from, through := max(start, r.Start), min(start+length, r.End)
			if from >= through {
				continue
			}
			if covered := r.Start + int64(len(content[i])); from != covered || from < first || through > first+int64(len(piece)) {
				return nil, fmt.Errorf("session %s holds parts that leave a gap or overlap at byte %d", path, covered)
			}
			content[i] = append(content[i], piece[from-first:through-first]...)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, r := range ranges {
		if covered := r.Start + int64(len(content[i])); covered != r.End {
			return nil, fmt.Errorf("session %s holds no part at byte %d", path, covered)
		}
	}
	return content, nil
}

func checkKeeperSources(ctx context.Context, p pinned, path string, saved int64) error {
	held, err := storedLength(ctx, p, path)
	if err != nil {
		return err
	}
	if held == Absent || held != saved {
		return &MovedError{Path: path, Saved: saved, Held: held}
	}
	return nil
}

func AcknowledgeKeeperTakeover(ctx context.Context, conn *Conn, fence KeeperFence, id string) error {
	err := keeperTransaction(ctx, conn, func(p pinned) error {
		state, err := ownKeeper(ctx, p, fence)
		if err != nil || state.Unfenced == nil {
			return err
		}
		if state.Unfenced.ID != id {
			return fmt.Errorf("the pending unfenced write is %s, not %s", state.Unfenced.ID, id)
		}
		state.Unfenced = nil
		return storeKeeper(ctx, p, state)
	})
	if err != nil {
		return fmt.Errorf("acknowledge the takeover of session %s: %w", fence.Session, err)
	}
	return nil
}
