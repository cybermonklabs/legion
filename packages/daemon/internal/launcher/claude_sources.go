package launcher

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

func (k *claudeKeeper) captureSources(files ompsessions.KeeperFiles, transcript ompsessions.KeeperRow) ompsessions.KeeperSourceEvidence {
	local, present := k.locals[files.Sources]
	conversation, onDisk := k.locals[files.Transcript]
	rest, agrees := k.transcript.behind(transcript.Content, conversation.content)
	return ompsessions.KeeperSourceEvidence{KeeperRow: ompsessions.KeeperRow{Content: local.content, Written: local.written},
		Diverged: !agrees, Present: present, Covered: !onDisk || agrees && len(rest) == 0, Unreadable: local.err != nil}
}

func (k *claudeKeeper) restoreList(ctx context.Context, f *keptFile, row []byte) error {
	list, _, err := readList(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	known, _ := ompsessions.KeeperSourceLines(row)
	local, valid := ompsessions.KeeperSourceLines(list)
	f.saved, f.tail, f.seen, f.mtime = int64(len(row)), row, known, k.claimed[f.path].Written
	if valid && len(list) <= ompsessions.KeeperSourcesMaxBytes && len(local) > 0 && bytes.HasPrefix(local, known) {
		return nil
	}
	if k.sourcesPending {
		return nil
	}
	conversation, _, readErr := readHead(k.transcript.path, math.MaxInt64)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	rest, agrees := k.transcript.behind(k.claimed[k.transcript.path].Content, conversation)
	loss := !agrees || len(rest) > 0
	want, _ := ompsessions.ReconcileKeeperSources(k.session, row, false,
		ompsessions.KeeperSourceEvidence{KeeperRow: ompsessions.KeeperRow{Content: list}, Present: !errors.Is(err, os.ErrNotExist), Covered: !loss}, loss)
	if !bytes.Equal(want, known) {
		f.seen = want
		if err := k.saveList(ctx, f); err != nil {
			return err
		}
		row = f.tail
	}
	return writeRestored(f.path, row, nil)
}

func (k *claudeKeeper) refreshSources(ctx context.Context, f *keptFile) error {
	row, ok, err := k.readRow(ctx, f.path)
	if err != nil {
		return err
	}
	if !ok {
		return &ompsessions.MovedError{Path: f.path, Saved: f.saved, Held: ompsessions.Absent}
	}
	if k.adoptRow(f, row) {
		f.recheck = false
		return nil
	}
	if int64(len(row)) != f.saved || !bytes.Equal(row, f.tail) {
		seen, _ := ompsessions.KeeperSourceLines(f.seen)
		held, _ := ompsessions.KeeperSourceLines(row)
		loss := !bytes.HasPrefix(held, seen) && !bytes.HasPrefix(seen, held)
		f.seen, _ = ompsessions.ReconcileKeeperSources(k.session, row, blank(row),
			ompsessions.KeeperSourceEvidence{KeeperRow: ompsessions.KeeperRow{Content: seen}, Present: true, Covered: true}, loss)
		f.saved, f.tail, f.pending = int64(len(row)), row, nil
		k.sourcesPending = blank(row)
	}
	f.recheck = false
	return nil
}

func (k *claudeKeeper) saveList(ctx context.Context, f *keptFile) error {
	if k.fence == nil || f.path == "" {
		return nil
	}
	if err := k.connect(ctx); err != nil {
		return err
	}
	if f.recheck || len(f.pending) > 0 {
		if err := k.refreshSources(ctx, f); err != nil {
			return err
		}
	}
	list, written, err := readList(f.path)
	local := ompsessions.KeeperSourceEvidence{KeeperRow: ompsessions.KeeperRow{Content: list, Written: written},
		Present: !errors.Is(err, os.ErrNotExist), Unreadable: err != nil && !errors.Is(err, os.ErrNotExist)}
	known := f.seen
	if len(known) == 0 {
		known = f.tail
	}
	want, pending := ompsessions.ReconcileKeeperSources(k.session, known, k.sourcesPending, local, false)
	f.seen = want
	mark := ompsessions.KeeperIncompleteSources(k.session)
	if bytes.Contains(want, mark) && !bytes.Contains(known, mark) {
		k.logf("%s no longer extends its source evidence or cannot be read within its bound; the saved list stays incomplete", f.path)
	}
	if pending {
		return nil
	}
	saved, savedValid := ompsessions.KeeperSourceLines(f.tail)
	if bytes.Equal(want, saved) && len(f.pending) == 0 {
		return nil
	}
	appended := !k.sourcesPending && savedValid
	content := want
	if appended {
		if !bytes.HasPrefix(want, saved) {
			return errors.New("the source list no longer extends its saved evidence")
		}
		content = want[len(saved):]
	}
	written = maxSourceTime(written, f.mtime)
	state := keptState{saved: max(int64(len(content)), f.saved+1), tail: want, mtime: written}
	if appended {
		state.saved = max(f.saved+int64(len(content)), f.saved+1)
	}
	if err := k.saveRow(ctx, f, state, appended, content); err != nil {
		var moved *ompsessions.MovedError
		if errors.As(err, &moved) {
			f.recheck = true
		}
		return err
	}
	return nil
}

func readList(path string) ([]byte, time.Time, error) {
	return readHead(path, ompsessions.KeeperSourcesMaxBytes+1)
}

func maxSourceTime(local, saved time.Time) time.Time {
	if local.IsZero() {
		local = time.Now()
	}
	if local.Before(saved) {
		return saved
	}
	return local
}
