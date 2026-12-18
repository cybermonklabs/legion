package collect

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// collectVerdictsDir holds the file a collection appends git's verdict of each pair of commits it
// merges to (collectVerdictsDir/<owner>__<repo>.jsonl), the lines of one batch of merges at a
// time, so that a collection of a window overlapping this one takes those verdicts while this one
// still runs (Config.VerdictsFrom). It is no input of the window — the manifest names it nowhere
// and the window's reader does not read it — and a collection that finishes removes it, as it
// removes its other records.
const collectVerdictsDir = "collect-verdicts"

// verdictLine is one verdict as a line of that file: the two commits in the order they were
// merged, git's verdict of merging them, and in how many paths it conflicts.
type verdictLine struct {
	One       string `json:"one"`
	Two       string `json:"two"`
	Conflict  bool   `json:"conflict"`
	PathCount int    `json:"pathCount"`
}

// verdictShare is how the git phase of one repository shares its merges with the collections of
// overlapping windows: the files of the directories Config.VerdictsFrom names that hold verdicts
// of that repository, each with how much of it this collection has read, and the record this
// collection appends the verdicts it merges to.
type verdictShare struct {
	record string
	files  []*sharedVerdicts
}

// sharedVerdicts is one file of another collection's directory this one takes verdicts of a
// repository from: where it is, how many bytes of it this collection has read and the file they
// were read of, how a line of it holds its verdicts, and whether a failure to read it has been
// told, after which it is left.
type sharedVerdicts struct {
	path string
	at   int64
	of   os.FileInfo
	kind sharedKind
	left bool
}

// The kinds of file a collection takes verdicts from: the readings of a repository's git file,
// which hold git's verdict of a head with each base commit it meets; its pair verdicts, each of
// two heads; and the record of merged verdicts above. The first two are of the files a finished
// collection leaves and of the records a running one keeps the same lines in.
type sharedKind int

const (
	sharedGitFile sharedKind = iota
	sharedPairsFile
	sharedVerdictsFile
)

// sharedReadBuffer is how much of a shared file one read holds at a time; a line longer than it
// grows the buffer as it is read.
const sharedReadBuffer = 1 << 16

// shareVerdicts opens the verdict exchange of the repository the git phase is about to read: the
// files of each directory the caller named that hold verdicts of it, with what they hold now
// taken, and the record this collection appends its own merges to, whose verdicts a resume takes
// from the run it carries on. The directories named are read and never written.
func (c *collection) shareVerdicts(name string) {
	file := raw.RepoDir(name) + ".jsonl"
	share := verdictShare{}
	if c.out != "" {
		share.record = rawPath(collectVerdictsDir, file)
	}
	for _, dir := range c.cfg.VerdictsFrom {
		for _, from := range []struct {
			name string
			kind sharedKind
		}{
			// The files a collection that finished leaves, and the records one still running
			// writes the same lines into as it makes them.
			{name: rawPath(raw.RawGitDir, file), kind: sharedGitFile},
			{name: rawPath(collectGitDir, file), kind: sharedGitFile},
			{name: rawPath(raw.RawGitPairsDir, file), kind: sharedPairsFile},
			{name: rawPath(collectGitPairsDir, file), kind: sharedPairsFile},
			{name: rawPath(collectVerdictsDir, file), kind: sharedVerdictsFile},
		} {
			share.files = append(share.files, &sharedVerdicts{
				path: filepath.Join(dir, filepath.FromSlash(from.name)), kind: from.kind,
			})
		}
	}
	c.shared = share
	c.takeRecorded(rawPath(collectVerdictsDir, file))
	c.takeVerdicts()
}

// takeRecorded takes the verdicts of the record name of the directory this collection reads,
// which the run it carries on merged and recorded as it made them (collectVerdictsDir): the
// blocks of a repository's git file hold the verdicts of the pull requests that run reached,
// and this record holds those of every batch after them as well, which the stop cut off from
// the block they belong to. A collection that is no resume writes into a directory that holds
// no such record.
func (c *collection) takeRecorded(name string) {
	if !c.resumes() {
		return
	}
	own := &sharedVerdicts{path: filepath.Join(c.in(), filepath.FromSlash(name)), kind: sharedVerdictsFile}
	if err := own.read(c.verdicts); err != nil {
		fmt.Fprintf(c.stderr(), "collect: %s of the collection this one carries on cannot be read (%v), and this "+
			"collection merges again every verdict it holds\n", own.path, err)
	}
}

// takeVerdicts reads the bytes each shared file has gained since this collection last read it
// into the collection's memo: the verdicts the collections beside this one have merged, which it
// merges no more. A file one of them cannot be read at all is told on standard error once and
// left: what those directories hold is work this collection need not do, never work it rests on.
func (c *collection) takeVerdicts() {
	for _, file := range c.shared.files {
		if file.left {
			continue
		}
		if err := file.read(c.verdicts); err != nil {
			file.left = true
			fmt.Fprintf(c.stderr(), "collect: %s of another collection cannot be read (%v), and this collection "+
				"merges what it would have taken from it\n", file.path, err)
		}
	}
}

// read puts the verdicts of the whole lines the file has gained since the last read into memo.
// The line a writer is in the middle of is left for the read that follows, which begins at it,
// and a file the collection that writes it has not reached, or has removed as it finished, holds
// nothing for this one. A file that is not the one read last — written anew under its name — or
// that is shorter than what was read of it — cut back as a resume cuts its records — is read
// from its start again: the place read to is no place of it.
func (f *sharedVerdicts) read(memo map[commitPair]mergeVerdict) error {
	handle, err := os.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return err
	}
	if (f.of != nil && !os.SameFile(f.of, info)) || info.Size() < f.at {
		f.at = 0
	}
	f.of = info
	if _, err := handle.Seek(f.at, io.SeekStart); err != nil {
		return err
	}
	read := bufio.NewReaderSize(handle, sharedReadBuffer)
	for {
		line, err := read.ReadBytes('\n')
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
		f.at += int64(len(line))
		f.take(line[:len(line)-1], memo)
	}
}

// take puts each verdict the line holds into memo, by the kind of file it is a line of: a reading
// of a git file holds git's verdict of the head with each base commit, as the pair {base, head} a
// collection merges them; a pair verdict holds one of the two heads, {head1, head2}; and a line
// of a record of merged verdicts holds the pair itself. Only a verdict git gave is taken: a
// refusal, a kill, a pair past the bound a collection merges and a line this collection cannot
// read are the run's own and no reading of the two commits, and the pair is merged here. A
// verdict the memo holds already stands: this collection merged it, or took it before.
func (f *sharedVerdicts) take(line []byte, memo map[commitPair]mergeVerdict) {
	keep := func(pair commitPair, verdict mergeVerdict) {
		if _, held := memo[pair]; !held {
			memo[pair] = verdict
		}
	}
	switch f.kind {
	case sharedGitFile:
		read, err := raw.ParseGitLine(line)
		if err != nil || read.Kind != raw.GitReadingLine {
			return
		}
		for _, verdict := range read.Head.Verdicts {
			keep(commitPair{one: verdict.Base, two: read.Head.SHA},
				mergeVerdict{conflict: verdict.Conflict, paths: verdict.PathCount})
		}
	case sharedPairsFile:
		pair, err := raw.ParsePairLine(line)
		if err != nil || pair.Kind != raw.GitPairKind {
			return
		}
		keep(commitPair{one: pair.Head1, two: pair.Head2},
			mergeVerdict{conflict: pair.Conflict, paths: pair.PathCount})
	case sharedVerdictsFile:
		var held verdictLine
		if err := json.Unmarshal(line, &held); err != nil || !raw.IsCommitSHA(held.One) ||
			!raw.IsCommitSHA(held.Two) || held.Conflict != (held.PathCount > 0) {
			return
		}
		keep(commitPair{one: held.One, two: held.Two},
			mergeVerdict{conflict: held.Conflict, paths: held.PathCount})
	}
}

// keepVerdicts appends git's verdict of each pair of the batch this collection merged to its own
// record, in one open-append-close, so that a collection reading it beside this one takes the
// batch whole. A pair git gave no verdict of is no line of it, and a collection with no output
// directory (GitWants) keeps nothing.
func (c *collection) keepVerdicts(batch []commitPair) error {
	if c.shared.record == "" {
		return nil
	}
	var block []byte
	for _, pair := range batch {
		verdict, held := c.verdicts[pair]
		if !held {
			continue
		}
		line, err := json.Marshal(verdictLine{One: pair.one, Two: pair.two,
			Conflict: verdict.conflict, PathCount: verdict.paths})
		if err != nil {
			return fmt.Errorf("collect: encode a verdict of %s: %w", c.shared.record, err)
		}
		block = append(append(block, line...), '\n')
	}
	return c.keepRecord(c.shared.record, block)
}
