package launcher

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

func (k *claudeKeeper) captureSources(files ompsessions.KeeperFiles, transcript ompsessions.KeeperRow) ompsessions.KeeperSourceEvidence {
	list, local := k.locals[files.Sources], k.locals[files.Transcript]
	comparison := ompsessions.KeeperTranscriptDiverged
	if local.err == nil {
		comparison = k.transcript.compare(transcript.Content, local.content)
	}
	return ompsessions.KeeperSourceEvidence{KeeperRow: ompsessions.KeeperRow{Content: list.content, Written: list.written},
		Comparison: comparison, Unreadable: list.err != nil}
}

func (f *keptFile) compare(row, local []byte) ompsessions.KeeperTranscriptComparison {
	rest, agrees := f.behind(row, local)
	switch {
	case !agrees:
		return ompsessions.KeeperTranscriptDiverged
	case len(rest) > 0:
		return ompsessions.KeeperTranscriptAhead
	default:
		return ompsessions.KeeperTranscriptCovered
	}
}

func (k *claudeKeeper) compareTranscript(row []byte) (ompsessions.KeeperTranscriptComparison, error) {
	conversation, _, err := readHead(k.transcript.path, math.MaxInt64)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ompsessions.KeeperTranscriptNotCompared, err
	}
	return k.transcript.compare(row, conversation), nil
}

func (k *claudeKeeper) restoreList(f *keptFile, row ompsessions.KeeperRow) error {
	list, _, err := readList(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f.saved, f.tail, f.mtime = int64(len(row.Content)), row.Content, row.Written
	known, _ := ompsessions.KeeperSourceLines(row.Content)
	entries, whole := ompsessions.KeeperSourceLines(list)
	seen := ompsessions.KeeperSourceEvidence{KeeperRow: ompsessions.KeeperRow{Content: list}}
	if len(entries) < len(known) {
		if seen.Comparison, err = k.compareTranscript(k.claimed[k.transcript.path].Content); err != nil {
			return err
		}
	}
	want, pending := ompsessions.ReconcileKeeperSources(k.session, row.Content, k.sourcesPending, seen)
	f.seen = want
	if pending || whole && len(list) <= ompsessions.KeeperSourcesMaxBytes && bytes.Equal(want, entries) {
		return nil
	}
	return writeRestored(f.path, want, nil)
}

func (k *claudeKeeper) fillList(f *keptFile, transcriptRow []byte) error {
	words, err := k.compareTranscript(transcriptRow)
	if err != nil {
		return err
	}
	list, _, err := readList(f.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	missing, begins := bytes.CutPrefix(f.seen, list)
	if words != ompsessions.KeeperTranscriptCovered || len(list) > ompsessions.KeeperSourcesMaxBytes || !begins || len(missing) == 0 {
		return nil
	}
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, f.path, f.path, unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(missing)
	return errors.Join(err, file.Sync(), file.Close())
}

func (k *claudeKeeper) refreshSources(ctx context.Context, f *keptFile) error {
	if err := k.connect(ctx); err != nil {
		return err
	}
	row, ok, err := k.readRow(ctx, f.path)
	if err != nil {
		return err
	}
	if !ok {
		return &ompsessions.MovedError{Path: f.path, Saved: f.saved, Held: ompsessions.Absent}
	}
	f.recheck = false
	if k.adoptRow(f, row) {
		return nil
	}
	f.seen, _ = ompsessions.ReconcileKeeperSources(k.session, row, k.sourcesPending,
		ompsessions.KeeperSourceEvidence{KeeperRow: ompsessions.KeeperRow{Content: f.seen}})
	k.sourcesPending = k.sourcesPending && blank(row)
	f.saved, f.tail, f.pending = int64(len(row)), row, nil
	return nil
}

func (k *claudeKeeper) saveList(ctx context.Context, f *keptFile) error {
	if k.fence == nil {
		return nil
	}
	if f.recheck || len(f.pending) > 0 {
		if err := k.refreshSources(ctx, f); err != nil {
			return err
		}
	}
	list, written, err := readList(f.path)
	want, pending := ompsessions.ReconcileKeeperSources(k.session, f.seen, k.sourcesPending, ompsessions.KeeperSourceEvidence{
		KeeperRow: ompsessions.KeeperRow{Content: list}, Unreadable: err != nil && !errors.Is(err, os.ErrNotExist)})
	if mark := ompsessions.KeeperIncompleteSources(k.session); bytes.Contains(want, mark) && !bytes.Contains(f.seen, mark) {
		reason := "the list is shortened, divergent, malformed, or larger than the source-file limit"
		if err != nil {
			reason = err.Error()
		}
		k.logf("%s: %s; its saved list says from now on that sources may be missing", f.path, reason)
	}
	f.seen = want
	if pending {
		return nil
	}
	saved, savedWhole := ompsessions.KeeperSourceLines(f.tail)
	if savedWhole && bytes.Equal(want, saved) {
		return nil
	}
	content, from := want, int64(0)
	appended := savedWhole && !k.sourcesPending
	if appended {
		if !bytes.HasPrefix(want, saved) {
			return errors.New("the source list no longer extends its saved evidence")
		}
		content, from = want[len(saved):], f.saved
	}
	if err != nil {
		written = time.Now()
	}
	if written.Before(f.mtime) {
		written = f.mtime
	}
	return k.saveRow(ctx, f, keptState{saved: max(from+int64(len(content)), f.saved+1), tail: want, mtime: written}, appended, content)
}

func readList(path string) ([]byte, time.Time, error) {
	return readHead(path, ompsessions.KeeperSourcesMaxBytes+1)
}
