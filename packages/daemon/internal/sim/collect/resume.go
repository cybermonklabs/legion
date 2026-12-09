package collect

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// collectMarkerFile is the file a collection writes at the start of its output directory: the
// configuration it reads the window under, which a resume of that directory is held to. It
// carries no token and no secret, and the window's reader does not read it: it is the
// collector's own record of what the directory is a collection of.
const collectMarkerFile = "collect.json"

// collectWalkFile is the file a collection writes each answer of its walk of a base branch into,
// as it reads it, and which a resume takes those answers from: the walk of a busy repository is
// one request a commit over thousands of commits, and a collection that stopped in one would
// otherwise send every one of them again. It is no input of the window — the manifest names it
// nowhere and the window's reader does not read it — and a collection that finishes removes it.
const collectWalkFile = "collect-walk.jsonl"

// collectGitDir holds the file a collection writes each finished block of a repository's git file
// into, as it finishes it (collectGitDir/<owner>__<repo>.jsonl), and which a resume writes into
// the git file before it carries on from the pull request after those blocks: the git phase of a
// busy repository is a merge for each head against the base commits it meets, hours of them, and
// a collection that stopped in one would otherwise make every one of those merges again.
// collectGitPairsDir holds the same of a repository's pair verdicts, the lines of each batch of
// pairs it merged. Neither is an input of the window — the manifest names them nowhere and the
// window's reader does not read them — and a collection that finishes removes both.
const (
	collectGitDir      = "collect-git"
	collectGitPairsDir = "collect-git-pairs"
)

// collectRecordDirs is each directory of the collector's own records of a collection beside the
// walk's file: the blocks of each repository's git file, the lines of its pair verdicts and the
// verdicts the collection merged (collectVerdictsDir).
var collectRecordDirs = []string{collectGitDir, collectGitPairsDir, collectVerdictsDir}

// partSuffix ends the name a file of the raw directory is written under until it is whole, in
// the directory it belongs to; it is renamed to its own name as it is closed. So a file under
// its own name is a whole file, and a resumed collection reuses it; a file under a part name is
// one a stop cut, and the resume removes it. The marker (collectMarkerFile) and the manifest
// (raw.RawManifestFile) are written the same way (writeWhole), so a stop in the write of either
// leaves the one the directory held before it.
const partSuffix = ".part"

// resumeCutWindow is how far back from the newest file of a raw directory an older collector
// left, one with no marker of its own, a file is read again rather than taken as whole. Such a
// collector wrote each file under its own name as it read it, so a stop could leave the file it
// was writing short, and short at a line boundary, which parses whole. The bound holds because
// one file's write is a loop over bytes the collection already holds, with no request and no
// wait in it: a write still open at the moment the collection stopped — the moment of the newest
// file's last write — began well inside the minute before it, and a file whose last write is
// older than that was closed before the stop.
const resumeCutWindow = time.Minute

// marker is what a collection records of its configuration at its start (collectMarkerFile), and
// what a resume holds the directory to: what decides which inputs the collection reads and what
// the window is of, and no token.
type marker struct {
	Project string          `json:"project"`
	From    time.Time       `json:"from"`
	To      time.Time       `json:"to"`
	Before  window.Duration `json:"before"`
	After   window.Duration `json:"after"`
	Parts   []raw.RawPart   `json:"parts"`
	// Collector is the commit the collection that last wrote the directory ran from, and
	// Collectors every commit that wrote part of it, in order, where more than one did: the
	// collector is the one field of the marker a resume may differ in, since a collection of
	// several days outlives the collector that started it.
	Collector             string   `json:"collector"`
	Collectors            []string `json:"collectors,omitempty"`
	SkipRepositories      []string `json:"skipRepositories"`
	OccupancyRepositories []string `json:"occupancyRepositories,omitempty"`
	// CensusRepository is the canonical name GitHub gives the census repository the
	// configuration names (resolveCensus), not the name given: a resume that names the same
	// repository by any of its names carries the directory on, and one that adds, drops or
	// changes it is refused.
	CensusRepository string `json:"censusRepository,omitempty"`
	// Clones is each repository a clone was given for, by name alone: the paths are the
	// operator's to move, and a collection reads the same window under either.
	Clones       []string `json:"clones"`
	Logs         []string `json:"logs"`
	LauncherLogs []string `json:"launcherLogs"`
	Provider     string   `json:"provider"`
	Manifests    []string `json:"manifests"`
	CarriedGates string   `json:"carriedGates,omitempty"`
	CarriedSlots string   `json:"carriedSlots,omitempty"`
	// TraceManifests is the SHA-256 of each trace manifest the collection read the source runs of
	// (Config.TraceManifests), in the order given: by content, since the paths are the operator's.
	TraceManifests []string `json:"traceManifests,omitempty"`
}

// markerOf is the marker of the configuration cfg, all but the census repository, which is the
// canonical name GitHub gives the one cfg names (collection.marker).
func markerOf(cfg Config) marker {
	return marker{
		Project:               cfg.Project,
		From:                  cfg.From.UTC(),
		To:                    cfg.To.UTC(),
		Before:                window.Duration(cfg.Before),
		After:                 window.Duration(cfg.After),
		Parts:                 slices.Clone(cfg.Parts),
		Collector:             cfg.Collector,
		SkipRepositories:      slices.Sorted(slices.Values(cfg.SkipRepositories)),
		OccupancyRepositories: slices.Sorted(slices.Values(cfg.OccupancyRepositories)),
		Clones:                sortedKeys(cfg.GitDirs),
		Logs:                  slices.Clone(cfg.Logs),
		LauncherLogs:          slices.Clone(cfg.LauncherLogs),
		Provider:              cfg.Provider,
		Manifests:             slices.Clone(cfg.Manifests),
	}
}

// differences is each field of the marker the directory holds that is not this collection's,
// with both values, so a resume of a directory of another window names what it refuses it by.
// The collector is no such field: a collection of several days outlives the collector that
// started it, and a resume by another commit of it carries the directory on and records both
// (collectorsOf). Neither is a clone this collection was given and the directory holds no
// reading of: the clones are the operator's to give, and a resume given one reads the
// repository it names again rather than leaving every head of it an input the window lacks
// (gitread.go's gitHadClone). A clone the directory was collected with and this collection was
// given none of is refused all the same: the readings it gave are ones this collection cannot
// make again. The census repository is compared once its name is resolved (resolveCensus).
//
// A refresh of the gathered logs (refresh, Config.RefreshLogs) reads the daemon's and the
// launcher's lines again from the files it is given, each held to the manifests it is given, so
// the paths of those files and of the manifests are no such fields of it. A refresh given no
// launcher's lines of a directory collected with them is refused: it would leave the directory
// a file of them that no read of it wrote.
func (m marker) differences(held marker, refresh bool) []string {
	var differ []string
	named := func(field string, a, b any) {
		if fmt.Sprint(a) != fmt.Sprint(b) {
			differ = append(differ, fmt.Sprintf("%s (%v in the directory, %v now)", field, a, b))
		}
	}
	named("project", held.Project, m.Project)
	named("from", stamp(held.From), stamp(m.From))
	named("to", stamp(held.To), stamp(m.To))
	named("before", time.Duration(held.Before), time.Duration(m.Before))
	named("after", time.Duration(held.After), time.Duration(m.After))
	named("parts", held.Parts, m.Parts)
	named("skipRepositories", held.SkipRepositories, m.SkipRepositories)
	named("occupancyRepositories", held.OccupancyRepositories, m.OccupancyRepositories)
	named("traceManifests", held.TraceManifests, m.TraceManifests)
	var lacking []string
	for _, clone := range held.Clones {
		if !slices.Contains(m.Clones, clone) {
			lacking = append(lacking, clone)
		}
	}
	if len(lacking) > 0 {
		differ = append(differ, fmt.Sprintf("clones (the directory was collected with a clone of %s, and this "+
			"collection was given none of it; it holds %v, and this collection %v)",
			strings.Join(lacking, ", "), held.Clones, m.Clones))
	}
	if !refresh {
		named("logs", held.Logs, m.Logs)
		named("launcherLogs", held.LauncherLogs, m.LauncherLogs)
	} else if len(held.LauncherLogs) > 0 && len(m.LauncherLogs) == 0 {
		differ = append(differ, fmt.Sprintf("launcherLogs (%v in the directory, and none now: a refresh writes the "+
			"launcher's lines again from the files it is given)", held.LauncherLogs))
	}
	named("provider", held.Provider, m.Provider)
	if !refresh {
		named("manifests", held.Manifests, m.Manifests)
	}
	return differ
}

// heldCensus is the census repository one record of the directory a resume reads names, by its
// canonical name, "" where it names none: the marker's (collectMarkerFile), and the manifest's
// (raw.RawManifestFile) where the collection before this one finished. A resume is held to each
// (resolveCensus).
type heldCensus struct {
	record, repository string
}

// earlier is what a collection before this one left in the output directory: every input file it
// holds, those of them this collection reuses rather than reads again, each part a stop left
// there, and the length of the whole answers of the walk's file and of the whole records of its
// issue reads (collectIssuesFile), each -1 where there is nothing to cut, which a collection that
// carries the directory on cuts those files back to (tidyEarlier).
type earlier struct {
	present   map[string]bool
	takes     map[string]bool
	parts     []string
	walkCut   int64
	issuesCut int64
}

// openOut makes the output directory ready to be written into: a collection that takes what a
// collection of this window left reads that first (readEarlier), every collection resolves the
// name of its census repository and holds a resume to the one the directory names
// (resolveCensus), and every collection that writes a directory then tidies what the collection
// before it left (tidyEarlier) and writes the marker of its own configuration, the canonical name
// of its census repository among it. Nothing writes the directory before the resume is
// accepted, so a resume refused for another window, or for another census repository, leaves it
// as it was. A refresh of the gathered logs (Config.RefreshLogs) writes the marker once the files
// it is given hold (refreshLogs), so the marker of a refresh it refuses is the one the directory
// held.
func (c *collection) openOut(ctx context.Context) error {
	if c.out != "" {
		if err := os.MkdirAll(c.out, 0o755); err != nil {
			return fmt.Errorf("collect: make %s: %w", c.out, err)
		}
	}
	if c.resumes() {
		if err := c.readEarlier(); err != nil {
			return err
		}
	}
	if err := c.resolveCensus(ctx); err != nil {
		return err
	}
	if c.out == "" {
		return nil
	}
	if err := c.tidyEarlier(); err != nil {
		return err
	}
	if c.cfg.RefreshLogs {
		return nil
	}
	return c.writeMarker()
}

// writeMarker writes the marker of this collection's configuration into the output directory,
// whole (writeWhole): a write that fails or is stopped leaves the marker the directory held.
func (c *collection) writeMarker() error {
	content, err := json.MarshalIndent(c.marker(), "", "  ")
	if err != nil {
		return fmt.Errorf("collect: encode %s: %w", collectMarkerFile, err)
	}
	return writeWhole(c.out, collectMarkerFile, bytes.NewReader(append(content, '\n')))
}

// tidyEarlier makes the directory this collection carries on ready for its writes, once its
// records hold it to this collection's configuration (readEarlier, resolveCensus): each part a
// stop left is removed, its whole blocks kept first where it is a part of a repository's git
// file or of its pair verdicts (keepPartBlocks), and the records of the issue reads and the
// walk's file are cut back to their whole records and answers, as cutRecord cuts a record, so
// what this collection appends follows them. A collection that carries no directory on tidies
// nothing.
func (c *collection) tidyEarlier() error {
	if c.earlier == nil {
		return nil
	}
	for _, name := range c.earlier.parts {
		if err := keepPartBlocks(c.out, name); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(c.out, filepath.FromSlash(name))); err != nil {
			return fmt.Errorf("collect: remove %s, which a stop cut: %w", name, err)
		}
	}
	if c.earlier.issuesCut >= 0 {
		if err := os.Truncate(filepath.Join(c.out, collectIssuesFile), c.earlier.issuesCut); err != nil {
			return fmt.Errorf("collect: cut %s back to its whole records: %w", collectIssuesFile, err)
		}
	}
	if c.earlier.walkCut >= 0 {
		if err := os.Truncate(filepath.Join(c.out, collectWalkFile), c.earlier.walkCut); err != nil {
			return fmt.Errorf("collect: cut %s back to its whole answers: %w", collectWalkFile, err)
		}
	}
	return nil
}

// marker is what this collection records of its configuration at its start: the configuration
// itself with the canonical name of its census repository, and each collector commit that wrote
// part of the directory where more than one did, so a resume of it after this one names them
// all.
func (c *collection) marker() marker {
	held := markerOf(c.cfg)
	held.CensusRepository = c.census
	held.TraceManifests = slices.Clone(c.traced.digests)
	if len(c.collectors) > 1 {
		held.Collectors = slices.Clone(c.collectors)
	}
	if c.files[raw.RawCarriedGatesFile] != "" || c.takes(raw.RawCarriedGatesFile) {
		held.CarriedGates = raw.RawCarriedGatesFile
	}
	if c.files[raw.RawCarriedSlotsFile] != "" || c.takes(raw.RawCarriedSlotsFile) {
		held.CarriedSlots = raw.RawCarriedSlotsFile
	}
	return held
}

// collectorsOf is each collector commit that wrote part of a directory, in order, as its marker or
// its manifest names them: the commits listed where it lists them, else the one commit named.
func collectorsOf(listed []string, named string) []string {
	if len(listed) > 0 {
		return slices.Clone(listed)
	}
	if named != "" {
		return []string{named}
	}
	return nil
}

// readEarlier is what a collection of this window left in the directory this one reads (in):
// its own output directory, which a resume carries on, or the raw directory GitWants is given.
// It refuses a directory whose marker is another collection's, naming each field that differs,
// and keeps the census repository the marker and the manifest name (heldCensus), which
// resolveCensus holds this collection to. A directory with neither a marker nor a manifest is the
// unfinished collection of an older collector, which is said on standard error, and its files are
// judged whole by their lines and their times (scanEarlier). A directory whose collection
// finished, which holds the manifest, is carried on too: every file of it is whole, so this
// collection sends no request for one of them, and it reads again what git failed to give, the
// repositories a clone is given for now and the commits a clone holds now that no clone held then
// (gitread.go). The answers of its walk of the base branches, which are no files of the
// directory, are read with them (readWalk), and the collector commits that wrote it are carried
// on with this collection's own: those its marker names, or, of a directory a collector finished
// before collections marked theirs, those its manifest names. A refresh of the gathered logs
// (Config.RefreshLogs) holds the files it is given to the daemon's log of the directory, so it
// refuses a directory with no marker, whose log no collection of this collector marked as the
// window's, and one with no whole log. It writes nothing: tidyEarlier writes once the directory
// is accepted.
func (c *collection) readEarlier() error {
	wrote, finished, err := c.readFinished()
	if err != nil {
		return err
	}
	held, marked, err := readMarker(c.in())
	if err != nil {
		return err
	}
	if c.cfg.RefreshLogs && !marked {
		return fmt.Errorf("collect: --refresh-logs holds the files given now to the daemon's log of the collection in "+
			"%s, and the directory holds no %s, which names the window that log is of. Collect the window into a new "+
			"directory from the files given", c.in(), collectMarkerFile)
	}
	if marked {
		now := markerOf(c.cfg)
		now.TraceManifests = c.traced.digests
		if differ := now.differences(held, c.cfg.RefreshLogs); len(differ) > 0 {
			return c.anotherWindow(collectMarkerFile, differ)
		}
		c.scopes = slices.Insert(c.scopes, 0, heldCensus{record: collectMarkerFile, repository: held.CensusRepository})
		wrote = collectorsOf(held.Collectors, held.Collector)
	}
	if len(wrote) > 0 {
		c.collectors = wrote
		if wrote[len(wrote)-1] != c.cfg.Collector {
			c.collectors = append(c.collectors, c.cfg.Collector)
		}
	}
	// A collection that finished wrote every file of the directory whole, whatever its collector
	// marked it with.
	left, err := scanEarlier(c.in(), marked || finished)
	if err != nil {
		return err
	}
	if c.cfg.RefreshLogs && !left.takes[raw.RawLogFile] {
		return fmt.Errorf("collect: --refresh-logs holds the files given now to the daemon's log of the collection in "+
			"%s, and the directory holds no whole %s. Resume it without --refresh-logs, from the files it was collected "+
			"from, or collect the window into a new directory from the files given", c.in(), raw.RawLogFile)
	}
	c.earlier = left
	whole, records, err := c.readIssueReads()
	if err != nil {
		return err
	}
	if err := c.checkDispatchReuse(); err != nil {
		return err
	}
	// Every refusal is read-only: an accepted resume cleans cut files and records once
	// resolveCensus holds it too (tidyEarlier).
	left.issuesCut = -1
	if records {
		left.issuesCut = whole
	}
	walked, cut, err := readWalk(c.in())
	if err != nil {
		return err
	}
	left.walkCut = cut
	c.walked = walked
	// A command that writes no directory reads this one for what it holds and carries nothing
	// on (GitWants).
	doing := "resuming"
	if c.out == "" {
		doing = "reading"
	}
	switch {
	case finished && c.out == "":
		fmt.Fprintf(c.stderr(), "collect: the collection in %s finished, and this command reads it: each of its %d "+
			"files is whole, and it sends no request for one of them\n", c.in(), len(left.takes))
	case finished:
		fmt.Fprintf(c.stderr(), "collect: the collection in %s finished, and this one carries it on: each of its %d "+
			"files is whole, and this collection sends no request for one of them; it reads again what git failed to "+
			"give, each repository a clone is given for now and each commit a clone holds now that none held then, "+
			"and writes %s again\n", c.in(), len(left.takes), raw.RawManifestFile)
	case marked:
		fmt.Fprintf(c.stderr(), "collect: %s the collection in %s: %d of its files are whole, and this command "+
			"sends no request for one of them\n", doing, c.in(), len(left.takes))
	default:
		fmt.Fprintf(c.stderr(), "collect: %s the collection in %s, which holds no %s and so is the unfinished "+
			"collection of an older collector: %d of its %d files are taken as whole, each line of them parsing as what its "+
			"kind holds and each written %s or more before its newest file; the other %d are read again, each written "+
			"after that, which a stop can have cut at a line boundary, or not whole\n",
			doing, c.in(), collectMarkerFile, len(left.takes), len(left.present), resumeCutWindow,
			len(left.present)-len(left.takes))
	}
	if len(c.collectors) > 1 {
		fmt.Fprintf(c.stderr(), "collect: the collectors %s wrote the directory, in that order, and this collection "+
			"carries it on; the manifest it writes names them all\n", strings.Join(c.collectors, ", "))
	}
	if answers := keptAnswers(walked); answers > 0 {
		fmt.Fprintf(c.stderr(), "collect: it holds %d answers of its walk of the base branches too, which are no files "+
			"of the directory and which this collection takes for the answers they are\n", answers)
	}
	return nil
}

// readFinished says whether the directory this collection reads holds the manifest of a
// collection that finished, with the collector commits that manifest names as having written the
// directory, and takes from it the inputs that collection could not read and the census
// repository it names (heldCensus): the inputs are the manifest's alone, since the answers of its
// walk of the base branches, which name some of them, went with the collection that finished
// (dropRecords), and this collection reads no file it holds whole again.
func (c *collection) readFinished() ([]string, bool, error) {
	content, err := os.ReadFile(filepath.Join(c.in(), raw.RawManifestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("collect: read %s of the collection before this one: %w", raw.RawManifestFile, err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		return nil, false, fmt.Errorf("collect: read %s of the collection before this one: %w", raw.RawManifestFile, err)
	}
	if manifest.Format != raw.RawFormat || manifest.Project == "" || !manifest.From.Before(manifest.To) ||
		manifest.Files[raw.RawLogFile] == "" {
		return nil, false, fmt.Errorf("collect: %s is not a valid completion manifest of this window", raw.RawManifestFile)
	}
	for name, digest := range manifest.Files {
		sum, err := hex.DecodeString(digest)
		_, known := kindOf(name)
		if !known || !filepath.IsLocal(name) || filepath.ToSlash(filepath.Clean(name)) != name ||
			strings.Contains(name, "\\") || err != nil || len(sum) != sha256.Size {
			return nil, false, fmt.Errorf("collect: %s names an invalid input or sha256 for %q", raw.RawManifestFile, name)
		}
	}
	c.unreadBefore = manifest.Unread
	c.scopes = append(c.scopes, heldCensus{record: raw.RawManifestFile, repository: manifest.CensusRepository})
	c.finished = &manifest
	return collectorsOf(manifest.Collectors, manifest.Collector), true, nil
}

// anotherWindow is the refusal of the directory this collection reads where its record, the
// marker or the manifest, is another collection's, naming each field that differs.
func (c *collection) anotherWindow(record string, differ []string) error {
	return fmt.Errorf("collect: the directory %s holds the collection of another window, by its %s: %s. "+
		"Read the directory of this window, or collect it into an empty one", c.in(), record, strings.Join(differ, "; "))
}

// readMarker is the marker the directory holds, and whether it holds one at all.
func readMarker(dir string) (marker, bool, error) {
	content, err := os.ReadFile(filepath.Join(dir, collectMarkerFile))
	if errors.Is(err, fs.ErrNotExist) {
		return marker{}, false, nil
	}
	if err != nil {
		return marker{}, false, fmt.Errorf("collect: read %s: %w", collectMarkerFile, err)
	}
	var held marker
	if err := json.Unmarshal(content, &held); err != nil {
		return marker{}, false, fmt.Errorf("collect: read %s: %w", collectMarkerFile, err)
	}
	return held, true, nil
}

// scanEarlier is every input file the directory holds and those of them a resume takes as whole.
// A collection of this collector wrote each file under a name of its own and renamed it once it
// was whole (putLines), so under a marker every file present is whole, and a part name a stop
// left is no input of the directory: the scan names each such part, which a collection that
// carries the directory on removes once it accepts the directory (tidyEarlier), and which a
// command that only reads it (GitWants) leaves where it stands, since a collection running
// beside that command may be writing that very file. A directory of an older collector, which
// has no marker, has each file read: one is whole where every line of it parses as the JSON its
// kind holds and it was written more than resumeCutWindow before the directory's newest file. A
// file the layout names nowhere is refused: the collection would leave a directory holding a
// file its manifest does not name. The scan writes nothing.
func scanEarlier(dir string, marked bool) (*earlier, error) {
	left := &earlier{present: map[string]bool{}, takes: map[string]bool{}}
	times := map[string]time.Time{}
	var newest time.Time
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		// The walk joins each name to dir cleaned, so the name is read from it as the walk gives
		// it, whatever slash dir ends in or ./ it begins with.
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == collectMarkerFile || name == collectWalkFile || name == collectIssuesFile ||
			slices.ContainsFunc(collectRecordDirs, func(dir string) bool { return strings.HasPrefix(name, dir+"/") }) {
			// The collector's own records of the collection, which are no inputs of the window.
			return nil
		}
		if name == raw.RawManifestFile {
			// The manifest of a collection that finished, which names the files rather than
			// being one of them, and which this collection writes again as it finishes.
			return nil
		}
		if strings.HasSuffix(name, partSuffix) {
			// A cut write is no input; an accepted writer cleans it after reuse preflight
			// (tidyEarlier).
			left.parts = append(left.parts, name)
			return nil
		}
		if _, known := kindOf(name); !known {
			return fmt.Errorf("collect: the output directory holds %s, which no input of a raw directory is; "+
				"resume a directory a collection wrote, or collect into an empty one", name)
		}
		left.present[name] = true
		if marked {
			// Every file under a marker is whole, whatever its time.
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		times[name] = info.ModTime()
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if marked {
		left.takes = maps.Clone(left.present)
		return left, nil
	}
	cut := newest.Add(-resumeCutWindow)
	for _, name := range sortedKeys(left.present) {
		if times[name].After(cut) {
			continue
		}
		whole, err := wholeFile(filepath.Join(dir, filepath.FromSlash(name)), name)
		if err != nil {
			return nil, err
		}
		if whole {
			left.takes[name] = true
		}
	}
	return left, nil
}

// wholeFile says whether the file is one a collection wrote whole: every line of a file of one
// JSON value a line parses as what its kind holds and the file ends at a line's end, and the
// whole content of any other file parses as what its kind holds.
func wholeFile(path, name string) (bool, error) {
	kind, known := kindOf(name)
	if !known {
		return false, nil
	}
	handle, err := os.Open(path)
	if err != nil {
		return false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	if !kind.lines {
		content, err := io.ReadAll(handle)
		if err != nil {
			return false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
		}
		return kind.parse(content) == nil, nil
	}
	if info.Size() == 0 {
		return true, nil
	}
	// A file of lines ends at a line's end: one that does not was cut in the middle of its last
	// line, however that line parses.
	tail := make([]byte, 1)
	if _, err := handle.ReadAt(tail, info.Size()-1); err != nil {
		return false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	if tail[0] != '\n' {
		return false, nil
	}
	lines := bufio.NewScanner(handle)
	lines.Buffer(make([]byte, 0, 64<<10), rawLineLimit)
	for lines.Scan() {
		if line := lines.Bytes(); len(line) > 0 && kind.parse(line) != nil {
			return false, nil
		}
	}
	return lines.Err() == nil, nil
}

// rawLineLimit bounds one line of a file of the raw directory as a resume reads it: a page of a
// GitHub listing of a hundred items, the largest line any input holds, is far below it.
const rawLineLimit = 64 << 20

// rawKind is how one input file of the raw directory is read: whether it holds one JSON value a
// line, and what each of those values, or the file whole, must parse as.
type rawKind struct {
	lines bool
	parse func(content []byte) error
}

// kindOf is how the file of the raw directory named name is read, and whether the layout names
// such a file at all.
func kindOf(name string) (rawKind, bool) {
	if lines, known := raw.CapacityFileKind(name); known {
		return rawKind{lines: lines, parse: func(body []byte) error { return raw.ParseCapacityFileValue(name, body) }}, true
	}
	ofLines := func(parse func([]byte) error) (rawKind, bool) { return rawKind{lines: true, parse: parse}, true }
	switch name {
	case raw.RawLogFile:
		return ofLines(func(line []byte) error { _, err := raw.ParseLogLine(line); return err })
	case raw.RawCarriedGatesFile:
		return ofLines(func(line []byte) error { _, _, err := raw.ParseCarriedGateLine(line); return err })
	case raw.RawCarriedSlotsFile:
		return ofLines(func(line []byte) error { _, _, err := raw.ParseCarriedSlotLine(line); return err })
	case raw.RawLauncherFile:
		return ofLines(func(line []byte) error { _, err := raw.ParseLauncherEntry(line); return err })
	case raw.RawProviderFile:
		return ofLines(func(line []byte) error { _, err := raw.ParseProviderMinute(line); return err })
	case raw.RawSettingsFile:
		return ofLines(func(line []byte) error { _, err := raw.ParseSettingsEvent(line); return err })
	}
	switch dir, _, found := strings.Cut(name, "/"); {
	case !found:
		return rawKind{}, false
	case dir == raw.RawEventsDir:
		return ofLines(func(line []byte) error { _, err := raw.ParseDispatchEvent(line); return err })
	case dir == raw.RawTimelinesDir:
		return ofLines(func(page []byte) error { _, err := raw.ParseTimeline(page); return err })
	case dir == raw.RawRunsDir:
		return ofLines(func(page []byte) error { _, _, err := raw.ParseRuns(page); return err })
	case dir == raw.RawMergesDir:
		return ofLines(func(line []byte) error { return json.Unmarshal(line, &raw.RawMerge{}) })
	case dir == raw.RawGitDir:
		return ofLines(func(line []byte) error { _, err := raw.ParseGitLine(line); return err })
	case dir == raw.RawGitPairsDir:
		return ofLines(func(line []byte) error { _, err := raw.ParsePairLine(line); return err })
	case dir == raw.RawPullsDir:
		return rawKind{parse: func(body []byte) error { _, err := raw.ParsePullRequest(body); return err }}, true
	case dir == raw.RawRulesetsDir:
		return rawKind{parse: func(body []byte) error { return json.Unmarshal(body, &raw.RawRuleset{}) }}, true
	}
	return rawKind{}, false
}

// takes says whether this collection reuses the file the collection before it wrote, rather than
// reading what it holds again.
func (c *collection) takes(name string) bool {
	return c.earlier != nil && c.earlier.takes[name]
}

// held is the content of the file the collection before this one wrote whole, where it holds
// one, read and not yet taken: the caller takes it with took, or reads the input it holds
// again. The file stays as it is either way.
func (c *collection) held(name string) ([]byte, bool, error) {
	if !c.takes(name) {
		return nil, false, nil
	}
	content, err := os.ReadFile(filepath.Join(c.in(), filepath.FromSlash(name)))
	if err != nil {
		return nil, false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	return content, true, nil
}

// heldGit is held of a repository's git file, read a line at a time (readGitBlocks) rather than
// whole, with the sha256 of its bytes, which took records: the git file of a busy repository is
// gigabytes. The file is hashed as it is read, so the sha256 is the file's own where its blocks
// are whole to its end; a read that meets bytes holding no whole block reads no further.
func (c *collection) heldGit(name string) (gitBlocks, []byte, bool, error) {
	if !c.takes(name) {
		return gitBlocks{}, nil, false, nil
	}
	file, err := os.Open(filepath.Join(c.in(), filepath.FromSlash(name)))
	if err != nil {
		return gitBlocks{}, nil, false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	defer file.Close()
	digest := sha256.New()
	read, err := readGitBlocks(io.TeeReader(file, digest))
	if err != nil {
		return gitBlocks{}, nil, false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	return read, digest.Sum(nil), true, nil
}

// took records the file the caller read with held as one this collection reuses: the answer
// this collection would otherwise read, which it derives everything from exactly as from the
// answer, and whose sha256, digest, it records as the file's own. The file stays as it is:
// writing it again would write the same bytes.
func (c *collection) took(name string, digest []byte) error {
	// A command that writes no directory (GitWants) records no file of it.
	if err := c.claim(name); err != nil || c.out == "" {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files[name] = hex.EncodeToString(digest)
	c.counts.Reused++
	return nil
}

// reuse is the content of the file the collection before this one wrote whole, where it holds
// one, taken as this collection's own.
func (c *collection) reuse(name string) ([]byte, bool, error) {
	content, held, err := c.held(name)
	if err != nil || !held {
		return nil, held, err
	}
	digest := sha256.Sum256(content)
	return content, true, c.took(name, digest[:])
}

// reuseLines is reuse of a file of one JSON value a line: its values, as putLines wrote them.
func (c *collection) reuseLines(name string) ([]json.RawMessage, bool, error) {
	content, held, err := c.reuse(name)
	if err != nil || !held {
		return nil, held, err
	}
	return linesOf(content), true, nil
}

// reuseUnder is reuse of each file under dir that the collection before this one left whole: a
// kind this collector writes no more, which stays as it is and named in the manifest, and which
// no reader takes for the kind written in its place (raw.LatestCheckRunsDir).
func (c *collection) reuseUnder(dir string) error {
	if c.earlier == nil {
		return nil
	}
	for _, name := range sortedKeys(c.earlier.takes) {
		if strings.HasPrefix(name, dir+"/") {
			if _, _, err := c.reuse(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// reuseCount is reuse of a file of one JSON value a line whose values the caller counts and
// reads nothing of: how many it holds.
func (c *collection) reuseCount(name string) (int, bool, error) {
	content, held, err := c.reuse(name)
	if err != nil || !held {
		return 0, held, err
	}
	count := 0
	for line := range bytes.SplitSeq(content, newline) {
		if len(line) > 0 {
			count++
		}
	}
	return count, true, nil
}

// linesOf is the JSON values of a file of one a line: no value holds a line break of its own, so
// the file's lines are its values.
func linesOf(content []byte) []json.RawMessage {
	values := make([]json.RawMessage, 0, bytes.Count(content, newline)+1)
	for line := range bytes.SplitSeq(content, newline) {
		if len(line) > 0 {
			values = append(values, json.RawMessage(line))
		}
	}
	return values
}

// leftBehind is each file of the names of says the collection before this one left that this
// one neither wrote nor reused: an input of no read this collection made, which an
// uninterrupted collection would not have written and whose name its manifest would not hold.
func (c *collection) leftBehind(of func(name string) bool) []string {
	if c.earlier == nil {
		return nil
	}
	var stale []string
	for _, name := range sortedKeys(c.earlier.present) {
		if _, held := c.files[name]; !held && of(name) {
			stale = append(stale, name)
		}
	}
	return stale
}

// refuseLeftBehind refuses a resume that left a file of the names of says unread (leftBehind):
// the directory would hold an input the manifest does not name, which no window reads. A
// collection with no output directory (GitWants) writes no manifest and refuses none.
func (c *collection) refuseLeftBehind(of func(name string) bool) error {
	if c.out == "" {
		return nil
	}
	stale := c.leftBehind(of)
	if len(stale) == 0 {
		return nil
	}
	return fmt.Errorf("collect: the collection resumed in %s wrote %d of its files and read none of %s, which it "+
		"holds: the window's inputs name them no more. Remove them and resume again, or collect the window into an "+
		"empty directory", c.out, len(c.files), strings.Join(stale, ", "))
}

// gitFile says whether the file of the raw directory named name is one the git phase writes: a
// repository's git file or its pair verdicts.
func gitFile(name string) bool {
	dir, _, _ := strings.Cut(name, "/")
	return dir == raw.RawGitDir || dir == raw.RawGitPairsDir
}

// walkAnswer is one answer of a walk of a base branch as collectWalkFile holds it: the read it
// answers, what GitHub gave of it in the fields the walk reads, and each input the read could
// not read. The subject is the branch whose first-parent commits GitHub listed, the commit
// whose pull requests it listed, or the pull request read whole.
//
// A resume replays each answer the file holds before it walks that repository's branches
// (replayWalk), so it sends no request a collection before it answered and names the inputs it
// lacked where that collection named them. The window's reader never sees this file: it holds
// GitHub's answers as the walk read them, not as GitHub served them.
type walkAnswer struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
	Pull   int    `json:"pull,omitempty"`
	// Held is whether GitHub has the subject at all: a branch, a commit or a pull request it
	// has none of is read once and no more.
	Held bool `json:"held,omitempty"`
	// Commits is the branch's first-parent commits the walk reads, oldest first (walkOf).
	Commits []walkCommit `json:"commits,omitempty"`
	// Pulls is each pull request GitHub lists of the commit, or the one pull request read
	// whole, in the fields the walk places a commit by.
	Pulls []raw.PullRequest `json:"pulls,omitempty"`
	// Unread is each input the read could not read, which the manifest holds.
	Unread []window.UnreadableInput `json:"unread,omitempty"`
}

// walkCommit is one first-parent commit of a base branch as the walk's file holds it: its sha,
// its committer's time and the pull request its squash suffix names (raw.Merge, whose branch is
// the answer's own).
type walkCommit struct {
	SHA string    `json:"sha"`
	At  time.Time `json:"at"`
	PR  int       `json:"pr,omitempty"`
}

// walkedCommits is the walk as the file holds it.
func walkedCommits(walk []raw.Merge) []walkCommit {
	commits := make([]walkCommit, 0, len(walk))
	for _, commit := range walk {
		commits = append(commits, walkCommit{SHA: commit.SHA, At: commit.At, PR: commit.PR})
	}
	return commits
}

// keepWalk writes one answer of a walk into collectWalkFile, where a resume of the directory
// reads it, as one record of its own (appendRecord), so the line a stop can cut is the last
// one. A collection with no output directory (GitWants) keeps nothing.
func (c *collection) keepWalk(answer walkAnswer) error {
	if c.out == "" {
		return nil
	}
	line, err := json.Marshal(answer)
	if err != nil {
		return fmt.Errorf("collect: encode an answer of the walk of %s: %w", answer.Repo, err)
	}
	return appendRecord(c.out, collectWalkFile, bytes.NewReader(append(line, '\n')))
}

// readWalk is each answer of the walk the collection before this one kept, by repository, and
// the length of the whole lines holding them where the file runs past them, -1 where it does
// not. A line a stop cut, and every line after it, is left out: the answer it holds is not
// whole, and the resumed walk reads its subject again. It writes nothing: a collection that
// writes the directory cuts the file back to those lines once it accepts the directory
// (tidyEarlier), and a command that only reads it (GitWants) leaves the file as it stands.
func readWalk(dir string) (map[string][]walkAnswer, int64, error) {
	path := filepath.Join(dir, collectWalkFile)
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, -1, nil
	}
	if err != nil {
		return nil, -1, fmt.Errorf("collect: read %s of the collection before this one: %w", collectWalkFile, err)
	}
	defer file.Close()
	kept := map[string][]walkAnswer{}
	var whole int64
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64<<10), rawLineLimit)
	lines.Split(endedLines)
	for lines.Scan() {
		var answer walkAnswer
		if json.Unmarshal(lines.Bytes(), &answer) != nil || answer.Repo == "" {
			break
		}
		kept[answer.Repo] = append(kept[answer.Repo], answer)
		whole += int64(len(lines.Bytes())) + 1
	}
	if err := lines.Err(); err != nil {
		return nil, -1, fmt.Errorf("collect: read %s of the collection before this one: %w", collectWalkFile, err)
	}
	info, err := file.Stat()
	if err != nil {
		return nil, -1, fmt.Errorf("collect: read %s of the collection before this one: %w", collectWalkFile, err)
	}
	if info.Size() > whole {
		return kept, whole, nil
	}
	return kept, -1, nil
}

// endedLines splits a file into the lines a line break ends, and gives none of what follows the
// last of them: a stop can cut a line anywhere, its line break among it.
func endedLines(data []byte, _ bool) (int, []byte, error) {
	if end := bytes.IndexByte(data, '\n'); end >= 0 {
		return end + 1, data[:end], nil
	}
	return 0, nil, nil
}

// keptAnswers is how many answers of a walk the collection before this one kept.
func keptAnswers(kept map[string][]walkAnswer) int {
	answers := 0
	for _, repo := range kept {
		answers += len(repo)
	}
	return answers
}

// replayWalk gives the repository's reads every answer the walk of the collection before this
// one kept: the commits of each branch it listed, the pull requests of each commit, and each
// pull request it read whole, with the inputs each read could not read. A walk that follows
// sends no request for one of them.
func (c *collection) replayWalk(r *repoReads) {
	answers := c.walked[r.name]
	delete(c.walked, r.name)
	for _, answer := range answers {
		switch {
		case answer.Branch != "":
			walk := make([]raw.Merge, 0, len(answer.Commits))
			for _, commit := range answer.Commits {
				walk = append(walk, raw.Merge{SHA: commit.SHA, At: commit.At, Branch: answer.Branch, PR: commit.PR})
			}
			r.walks[answer.Branch] = walk
		case answer.Commit != "":
			r.commitPulls[answer.Commit] = commitPullsRead{pulls: answer.Pulls, notFound: !answer.Held}
		case answer.Pull > 0 && answer.Held:
			if _, held := r.pulls[answer.Pull]; !held && len(answer.Pulls) == 1 {
				r.pulls[answer.Pull] = answer.Pulls[0]
			}
		case answer.Pull > 0:
			r.unread[answer.Pull] = true
		}
		c.mu.Lock()
		c.unread = append(c.unread, answer.Unread...)
		c.mu.Unlock()
	}
}

// dropRecords removes the collector's own records of the collection: the walk's file, the blocks
// of each repository's git file, the lines of its pair verdicts and the verdicts this collection
// merged. The collection has finished, its own files hold what those records carry, and no
// resume of the directory and no collection beside it follows.
func (c *collection) dropRecords() error {
	if c.out == "" {
		return nil
	}
	if err := os.Remove(filepath.Join(c.out, collectWalkFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("collect: remove %s: %w", collectWalkFile, err)
	}
	for _, dir := range collectRecordDirs {
		if err := os.RemoveAll(filepath.Join(c.out, dir)); err != nil {
			return fmt.Errorf("collect: remove %s: %w", dir, err)
		}
	}
	return nil
}

// keepRecord appends the bytes of one finished block to the record name, which a resume of the
// directory carries the repository on from, as one record of its own (appendRecord), so the
// block a stop can cut is the last one. A collection with no output directory (GitWants) keeps
// nothing.
func (c *collection) keepRecord(name string, block []byte) error {
	if c.out == "" || len(block) == 0 {
		return nil
	}
	return appendRecord(c.out, name, bytes.NewReader(block))
}

// appendRecord appends data to the record name of the directory dir, making the directories
// above it where they are missing. Each record is copied through a file opened and closed
// around it, so a collection a stop kills loses no record it finished, and the record such a
// stop can cut is the last one.
func appendRecord(dir, name string, data io.Reader) error {
	file := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return fmt.Errorf("collect: make %s: %w", filepath.Dir(file), err)
	}
	handle, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("collect: write %s: %w", name, err)
	}
	_, err = io.Copy(handle, data)
	if closed := handle.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return fmt.Errorf("collect: write %s: %w", name, err)
	}
	return nil
}

// readRecord is what the record name holds, where this collection carries on a directory that
// holds one: a collection that is no resume writes into an empty directory, which holds no
// record of a collection before it, and GitWants reads the records of the directory it is
// given, whose blocks the collection that carries it on makes no merge of again.
func (c *collection) readRecord(name string) ([]byte, bool, error) {
	if !c.resumes() {
		return nil, false, nil
	}
	content, err := os.ReadFile(filepath.Join(c.in(), filepath.FromSlash(name)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	return content, true, nil
}

// readGitRecord is readRecord of a repository's git record, read a line at a time
// (readGitBlocks) rather than whole: the record of a busy repository is gigabytes.
func (c *collection) readGitRecord(name string) (gitBlocks, bool, error) {
	if !c.resumes() {
		return gitBlocks{}, false, nil
	}
	file, err := os.Open(filepath.Join(c.in(), filepath.FromSlash(name)))
	if errors.Is(err, fs.ErrNotExist) {
		return gitBlocks{}, false, nil
	}
	if err != nil {
		return gitBlocks{}, false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	defer file.Close()
	read, err := readGitBlocks(file)
	if err != nil {
		return gitBlocks{}, false, fmt.Errorf("collect: read %s of the collection before this one: %w", name, err)
	}
	return read, true, nil
}

// cutRecord leaves the record name holding keep alone, and makes it where the directory holds
// no such record: the lines of a repository's pair verdicts this collection took from it, which
// the lines it appends follow. What it cuts away is a line a stop cut, a record of lines that
// are no prefix of the file this collection writes, or the lines from the first a resume reads
// again (takePairs, reusePairs); a repository's git record is cut by writeKept. A collection
// with no output directory (GitWants) cuts nothing: it reads the records of the raw directory
// it is given, so that a merge they hold is no merge it names, and leaves that directory as it
// stands.
func (c *collection) cutRecord(name string, keep []byte) error {
	if c.out == "" {
		return nil
	}
	return replaceRecord(c.out, name, keep)
}

// writeWhole writes the file name of the directory dir from content, in one pass, under a part
// name in the same directory (partSuffix), and renames the part to its own name once it is
// written and closed. So the file under its own name is always whole: a write that fails leaves
// the file it would replace as it was and tries to remove its part. The marker (writeMarker),
// the manifest (writeManifest) and the cut of a repository's git record (writeKept) are written
// this way, and content is copied as it is read, so no git record, gigabytes for a busy
// repository, is held in memory. A part of the marker or the manifest that a stop, or a removal
// that failed, left is removed by the next resume of the directory (tidyEarlier); a part of a
// git record's cut lies among the collector's records (collectRecordDirs), which the resume's
// scan passes over, and goes when the collection finishes and removes those records
// (dropRecords). Its error is `collect: write <name>: ` and the error of the step that failed,
// which can name the part's path. It syncs nothing: it holds against a stop of the collection's
// process, not against a loss of the machine's power. The directory must exist.
func writeWhole(dir, name string, content io.Reader) error {
	file := filepath.Join(dir, filepath.FromSlash(name))
	part, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*"+partSuffix)
	if err != nil {
		return fmt.Errorf("collect: write %s: %w", name, err)
	}
	_, err = io.Copy(part, content)
	if err == nil {
		// The file is read by its owner and by anyone the directory is read by, as every file
		// of the directory is; os.CreateTemp makes the file readable by its owner alone.
		err = part.Chmod(0o644)
	}
	if closed := part.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(part.Name(), file)
	}
	if err != nil {
		_ = os.Remove(part.Name())
		return fmt.Errorf("collect: write %s: %w", name, err)
	}
	return nil
}

// replaceRecord leaves the record name of the directory dir holding content alone, making it
// and the directories above it where they are missing.
func replaceRecord(dir, name string, content []byte) error {
	file := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return fmt.Errorf("collect: make %s: %w", filepath.Dir(file), err)
	}
	if err := os.WriteFile(file, content, 0o644); err != nil {
		return fmt.Errorf("collect: write %s: %w", name, err)
	}
	return nil
}

// keepPartBlocks writes the blocks of a part of a repository's git file, or the lines of a part
// of its pair verdicts, that are whole into the record a resume carries that repository on from,
// where the directory holds no record of it already: a collector wrote each of those files
// through a buffer of up to a megabyte, so a stop cut one wherever that buffer stood, and what
// stands before the cut is reading and merging this collection need not do again. A part of any
// other file carries nothing a record holds.
func keepPartBlocks(dir, part string) error {
	name, held := wholeName(part)
	if !held {
		return nil
	}
	record, lines, held := recordOf(name)
	if !held {
		return nil
	}
	file := filepath.Join(dir, filepath.FromSlash(record))
	switch _, err := os.Stat(file); {
	case err == nil:
		// The collection that wrote the part kept each block it finished in the record itself,
		// which is the one this collection carries on from.
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("collect: read %s of the collection before this one: %w", record, err)
	}
	content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(part)))
	if err != nil {
		return fmt.Errorf("collect: read %s of the collection before this one: %w", part, err)
	}
	blocks := content[:lines(content)]
	if len(blocks) == 0 {
		return nil
	}
	return replaceRecord(dir, record, blocks)
}

// wholeName is the name of the file a part name is a write of (open), and whether it is one.
func wholeName(part string) (string, bool) {
	name, held := strings.CutSuffix(part, partSuffix)
	if !held {
		return "", false
	}
	at := strings.LastIndexByte(name, '.')
	if at < 0 {
		return "", false
	}
	return name[:at], true
}

// recordOf is the record a resume carries the file name on from, where the file is a
// repository's git file or its pair verdicts, and how much of such a file is whole.
func recordOf(name string) (string, func([]byte) int, bool) {
	dir, repo, found := strings.Cut(name, "/")
	switch {
	case !found:
		return "", nil, false
	case dir == raw.RawGitDir:
		return rawPath(collectGitDir, repo), wholeGitBlocks, true
	case dir == raw.RawGitPairsDir:
		return rawPath(collectGitPairsDir, repo), wholePairLines, true
	}
	return "", nil, false
}

// gitBlock is one whole block of a repository's git file, as a record or the file itself holds
// it: where its bytes lie in the file, the lines they hold, and the pull request its `done` line
// names (0 for the commits' block).
type gitBlock struct {
	span  fileSpan
	lines []raw.GitLine
	pr    int
}

// fileSpan is where bytes lie in a file: the offset of the first of them, and how many they are.
type fileSpan struct{ at, size int64 }

// gitBlocks is the blocks of a repository's git file that are whole, as readGitBlocks reads them
// from a record, a part of the file or the file itself: the blocks, how many bytes they take,
// and, where bytes follow them, why those hold no whole block, "" where none follow. That is
// what the line the bytes after the whole blocks begin with is refused for, or that the file
// ends in the middle of a block.
type gitBlocks struct {
	blocks  []gitBlock
	whole   int64
	refusal string
}

// readGitBlocks reads the blocks of a repository's git file that are whole, a line at a time:
// the lines up to the end of the last `done` line, which ends a block. A line that does not end,
// or that parses as no git line, ends them: a stop cuts a part wherever the buffer it was
// written through stood, and a record after the last block it kept whole. It holds the lines it
// parses, each string they repeat held once (raw.KeptStrings), and none of the bytes it read:
// the git file of a busy repository is gigabytes. No line is too long for it, since a commit
// line of such a repository names thousands of paths.
func readGitBlocks(from io.Reader) (gitBlocks, error) {
	var read gitBlocks
	var block []raw.GitLine
	// refuse ends the read at a line that breaks the blocks, refused for why: the bytes after the
	// whole blocks begin with the lines read of the block they cut, where it holds any, and else
	// with that line.
	refuse := func(why string) (gitBlocks, error) {
		read.refusal = why
		if len(block) > 0 {
			read.refusal = "it ends in the middle of a block, at no done line"
		}
		return read, nil
	}
	kept := raw.KeptStrings{}
	lines := bufio.NewReaderSize(from, rawFileBuffer)
	var long []byte
	for at := int64(0); ; {
		line, err := lines.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long[:0], line...)
			line, err = readLine(lines, long)
			long = line
		}
		switch {
		case errors.Is(err, io.EOF) && len(line) == 0 && len(block) == 0:
			return read, nil
		case errors.Is(err, io.EOF):
			return refuse("its last line does not end")
		case err != nil:
			return gitBlocks{}, err
		}
		parsed, err := raw.ParseGitLine(line[:len(line)-1])
		if err != nil {
			return refuse(err.Error())
		}
		kept.GitLine(&parsed)
		at += int64(len(line))
		block = append(block, parsed)
		if parsed.Kind != raw.GitDoneLine {
			continue
		}
		read.blocks = append(read.blocks, gitBlock{span: fileSpan{at: read.whole, size: at - read.whole},
			lines: block, pr: parsed.PR})
		read.whole, block = at, nil
	}
}

// readLine appends the next line of the reader to line, its line break with it, in as many
// reads of the reader's buffer as the line takes; at the end of the file it answers io.EOF with
// what follows the last line break.
func readLine(from *bufio.Reader, line []byte) ([]byte, error) {
	for {
		part, err := from.ReadSlice('\n')
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// wholeGitBlocks is how many bytes of a repository's git file hold blocks that are whole.
func wholeGitBlocks(content []byte) int {
	// A read of bytes in memory fails at none of them.
	read, _ := readGitBlocks(bytes.NewReader(content))
	return int(read.whole)
}

// pairLines is the pair verdicts of a repository that are whole, as a record or a part of its
// pairs file holds them: each line up to the first that does not end or parses as no pair
// verdict, and the bytes they take.
func pairLines(content []byte) ([]byte, []raw.PairVerdictLine) {
	var lines []raw.PairVerdictLine
	end := 0
	for at := 0; at < len(content); {
		stop := bytes.IndexByte(content[at:], '\n')
		if stop < 0 {
			break
		}
		read, err := raw.ParsePairLine(content[at : at+stop])
		if err != nil {
			break
		}
		at += stop + 1
		lines = append(lines, read)
		end = at
	}
	return content[:end], lines
}

// wholePairLines is how many bytes of a repository's pair verdicts are whole lines.
func wholePairLines(content []byte) int {
	whole, _ := pairLines(content)
	return len(whole)
}

// unreadCount is how many inputs the collection has named that it could not read, which a read
// of the walk marks before it so that it keeps the ones it names itself (unreadSince). GitHub is
// read one repository at a time, so no other read names one meanwhile.
func (c *collection) unreadCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.unread)
}

// unreadSince is each input the collection could not read that it named after the mark.
func (c *collection) unreadSince(mark int) []window.UnreadableInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.unread[mark:])
}

// stderr is where the collection tells what it does beside reading (stderrOf).
func (c *collection) stderr() io.Writer { return stderrOf(c.cfg) }
