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
}

type UnfencedWrite struct {
	ID              string `json:"id"`
	PreviousByteLen int64  `json:"previousByteLen"`
	CurrentByteLen  int64  `json:"currentByteLen"`
}

type KeeperState struct {
	Fence           KeeperFence    `json:"fence"`
	Files           KeeperFiles    `json:"files"`
	TranscriptBytes int64          `json:"transcriptBytes"`
	Unfenced        *UnfencedWrite `json:"unfencedWrite,omitempty"`
}

type KeeperRange struct {
	Path       string
	Start, End int64
}

func (f KeeperFence) path() string { return KeeperMetadataPrefix + f.Claim + "/" + f.Session }

func (f KeeperFence) valid() bool {
	return f.Claim != "" && f.Session != "" && !strings.ContainsAny(f.Claim+f.Session, "/\x00") && f.Generation > 0 && f.Owner != ""
}

func (f KeeperFiles) valid() bool {
	return f.Phase != "" && f.Records != "" && !slices.ContainsFunc([]string{f.Transcript, f.Phase, f.Records},
		func(path string) bool { return strings.HasPrefix(path, KeeperMetadataPrefix) })
}

func (f KeeperFiles) holds(path string) bool {
	return path != "" && (path == f.Transcript || path == f.Phase || path == f.Records)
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

func reserve(ctx context.Context, p pinned, path, blank string) (int64, error) {
	length, err := storedLength(ctx, p, path)
	if err != nil {
		return 0, err
	}
	if length == Absent {
		_, err := p.exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, $2, 0, $3)",
			path, blank, len(blank))
		return int64(len(blank)), err
	}
	if err := insertPart(ctx, p, path, length, []byte{'\n'}); err != nil {
		return 0, err
	}
	_, err = p.exec(ctx, "UPDATE public.omp_session_files SET byte_len = $2 WHERE path = $1", path, length+1)
	return length + 1, err
}

func AcquireKeeper(ctx context.Context, conn *Conn, fence KeeperFence, files KeeperFiles) (KeeperState, error) {
	if !fence.valid() {
		return KeeperState{}, errors.New("own a session as its keeper: the fence names no claim, session, generation or owner")
	}
	if !files.valid() {
		return KeeperState{}, fmt.Errorf("own session %s as its keeper: %w", fence.Session, ErrKeeperFiles)
	}
	var state KeeperState
	err := inTransaction(ctx, conn, false, func(p pinned) error {
		if _, err := p.exec(ctx, "INSERT INTO public.omp_session_files (path, content, mtime_ms, byte_len) VALUES ($1, '{}', 0, 2) "+
			"ON CONFLICT (path) DO NOTHING", fence.path()); err != nil {
			return err
		}
		held, err := lockKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		owned := held.Fence.Owner != ""
		if owned && held.Fence != fence && fence.Generation <= held.Fence.Generation {
			return ErrStaleKeeper
		}
		bound := files
		if bound.Transcript == "" {
			bound.Transcript = held.Files.Transcript
		}
		if owned && (bound.Phase != held.Files.Phase || bound.Records != held.Files.Records ||
			held.Files.Transcript != "" && bound.Transcript != held.Files.Transcript) {
			return ErrKeeperFiles
		}
		if held.Fence == fence {
			state = held
			return nil
		}
		state = KeeperState{Fence: fence, Files: bound, TranscriptBytes: Absent, Unfenced: held.Unfenced}
		if bound.Transcript != "" {
			before, err := storedLength(ctx, p, bound.Transcript)
			if err != nil {
				return err
			}
			if owned && before != held.TranscriptBytes {
				previous := max(held.TranscriptBytes, 0)
				if held.Unfenced != nil {
					previous = held.Unfenced.PreviousByteLen
				}
				state.Unfenced = &UnfencedWrite{ID: fence.Owner, PreviousByteLen: previous, CurrentByteLen: max(before, 0)}
			}
			if state.TranscriptBytes, err = reserve(ctx, p, bound.Transcript, "\n"); err != nil {
				return err
			}
		}
		if _, err := reserve(ctx, p, bound.Phase, "{}"); err != nil {
			return err
		}
		if _, err := reserve(ctx, p, bound.Records, "\n"); err != nil {
			return err
		}
		return storeKeeper(ctx, p, state)
	})
	if err != nil {
		return KeeperState{}, fmt.Errorf("own session %s as its keeper: %w", fence.Session, err)
	}
	return state, nil
}

func BindKeeperTranscript(ctx context.Context, conn *Conn, fence KeeperFence, path string) error {
	err := inTransaction(ctx, conn, false, func(p pinned) error {
		state, err := ownKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		if state.Files.Transcript == path {
			return nil
		}
		if state.Files.Transcript != "" {
			return ErrKeeperFiles
		}
		state.Files.Transcript = path
		if !state.Files.valid() || path == "" {
			return ErrKeeperFiles
		}
		if state.TranscriptBytes, err = reserve(ctx, p, path, "\n"); err != nil {
			return err
		}
		return storeKeeper(ctx, p, state)
	})
	if err != nil {
		return fmt.Errorf("bind session %s to its keeper: %w", path, err)
	}
	return nil
}

func WriteKeeper(ctx context.Context, conn *Conn, fence KeeperFence, path string, saved int64, content []byte, mtime time.Time, appended bool) (int64, error) {
	var length int64
	var moved *MovedError
	err := inTransaction(ctx, conn, false, func(p pinned) error {
		moved = nil
		state, err := ownKeeper(ctx, p, fence)
		if err != nil {
			return err
		}
		if !state.Files.holds(path) {
			return ErrKeeperFiles
		}
		held, err := storedLength(ctx, p, path)
		if err != nil {
			return err
		}
		if held != saved || held == Absent {
			moved = &MovedError{Path: path, Saved: saved, Held: held}
			return moved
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
		if err != nil || path != state.Files.Transcript {
			return err
		}
		state.TranscriptBytes = length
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
	err = inTransaction(ctx, conn, false, func(p pinned) error {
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

func ReadKeeperRanges(ctx context.Context, conn *Conn, fence KeeperFence, ranges []KeeperRange) ([][]byte, error) {
	var content [][]byte
	err := inTransaction(ctx, conn, false, func(p pinned) error {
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
		content[i] = make([]byte, 0, r.End-r.Start)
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

func AcknowledgeKeeperTakeover(ctx context.Context, conn *Conn, fence KeeperFence, id string) error {
	err := inTransaction(ctx, conn, false, func(p pinned) error {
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
