package raw

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type rawRepoData struct {
	pulls           map[int]PullRequest
	timelines       map[int][]TimelineEvent
	mergeGroupRuns  []Run
	pullRequestRuns []Run
	rulesets        map[string]RawRuleset
	merges          []RawMerge
	gitCommits      []GitCommit
	gitPulls        map[int]*GitPull
	gitMissing      []GitMissing
	pairVerdicts    []PairVerdictLine
	pairMissing     []PairVerdictLine
}

func (r *rawRepoData) ensureMaps() {
	if r.pulls == nil {
		r.pulls = make(map[int]PullRequest)
	}
	if r.timelines == nil {
		r.timelines = make(map[int][]TimelineEvent)
	}
	if r.rulesets == nil {
		r.rulesets = make(map[string]RawRuleset)
	}
	if r.gitPulls == nil {
		r.gitPulls = make(map[int]*GitPull)
	}
}

type rawDirData struct {
	manifest      RawManifest
	logLines      []LogLine
	carriedGates  []LogLine
	carriedSlots  []carriedSlot
	carriedPhases []PhaseChanged
	history       historyCarry
	historyLines  []historyLine
	historyScope  *HistoryScopeRecord
	// carriedLines is the identity (sourcedIdentity) of each line the gate and phase carries
	// hold, which the history carry reads through them, once.
	carriedLines map[string]bool
	// observations is the first line of each observation the history carry, the slot carry and
	// the log give, read in that order, before anything reads them.
	observations Observations
	launcher     []LauncherLine
	events       map[string][]readEvent
	settings     []SettingsEvent
	provider     []ProviderMinute
	repos        map[string]*rawRepoData
}

// noteCarried records the identity of one line of the gate or phase carry.
func (d *rawDirData) noteCarried(held SourcedLine) {
	if d.carriedLines == nil {
		d.carriedLines = make(map[string]bool)
	}
	d.carriedLines[sourcedIdentity(held)] = true
}

// finishHistory binds the history carry to its scope record once every file is read: a carry
// without its record has no bounds, and a line that names no issue of the scope is outside the
// carry. A line the gate or phase carry also holds is read once, through that carry, which keeps
// its own meaning and fences.
func (d *rawDirData) finishHistory() error {
	if len(d.historyLines) == 0 {
		return nil
	}
	if d.historyScope == nil {
		return fmt.Errorf("parse %s: no %s bounds it", RawCarriedHistoryFile, RawHistoryScopeFile)
	}
	d.history.scoped = make(map[string]bool, len(d.historyScope.Issues))
	for _, issue := range d.historyScope.Issues {
		d.history.scoped[issue] = true
	}
	d.history.lines = make([]LogLine, 0, len(d.historyLines))
	for _, held := range d.historyLines {
		if !slices.ContainsFunc(held.issues, func(issue string) bool { return d.history.scoped[issue] }) {
			return fmt.Errorf("parse %s: line %d names no issue of its scope", RawCarriedHistoryFile, held.lineNo)
		}
		if !d.carriedLines[held.identity] {
			d.history.lines = append(d.history.lines, held.line)
		}
	}
	d.historyLines = nil
	return nil
}

func (d *rawDirData) repo(name string) *rawRepoData {
	r, ok := d.repos[name]
	if !ok {
		r = &rawRepoData{}
		r.ensureMaps()
		d.repos[name] = r
	}
	return r
}

// repoFold is one repository GitHub renamed that the raw directory holds under two names: the
// name the directory gives it, the canonical name its pull requests carry, and how many pull
// requests both names hold, each kept once.
type repoFold struct {
	from, to string
	shared   int
}

// canonicalRepo is the canonical name of the repository the raw directory holds under name: the
// name its pull requests give the repository their base lies in, which is the repository's own
// whichever of its names GitHub was read under. It is "" where no pull request of it was read or
// none names one, and a directory whose pull requests name two repositories is refused: neither
// name can be taken for the repository's.
func canonicalRepo(name string, r *rawRepoData) (string, error) {
	canonical := ""
	for _, num := range slices.Sorted(maps.Keys(r.pulls)) {
		switch named := r.pulls[num].BaseRepo; {
		case named == "":
		case canonical == "":
			canonical = named
		case named != canonical:
			return "", fmt.Errorf("the pull requests of %s name two repositories, %s and %s", name, canonical, named)
		}
	}
	return canonical, nil
}

// foldRenamed folds every repository the raw directory holds under a name that is not its
// canonical one into the repository under that canonical name, which a collection that read both
// names read twice. It answers each fold, by the name folded away.
func (d *rawDirData) foldRenamed() ([]repoFold, error) {
	var folds []repoFold
	for _, name := range slices.Sorted(maps.Keys(d.repos)) {
		folded := d.repos[name]
		canonical, err := canonicalRepo(name, folded)
		if err != nil {
			return nil, err
		}
		if canonical == "" || canonical == name {
			continue
		}
		folds = append(folds, repoFold{from: name, to: canonical, shared: d.repo(canonical).absorb(folded)})
		delete(d.repos, name)
	}
	return folds, nil
}

// absorb folds into r what was read of the same repository under another of its names: each pull
// request, timeline, ruleset, run, base commit and git reading once, r's own copy where both
// names hold it, and each input the other name lacks that r does not hold. It answers how many
// pull requests both names hold, each kept once.
func (r *rawRepoData) absorb(folded *rawRepoData) int {
	shared := 0
	for num, pull := range folded.pulls {
		if _, held := r.pulls[num]; held {
			shared++
			continue
		}
		r.pulls[num] = pull
	}
	for num, timeline := range folded.timelines {
		if _, held := r.timelines[num]; !held {
			r.timelines[num] = timeline
		}
	}
	for branch, ruleset := range folded.rulesets {
		if _, held := r.rulesets[branch]; !held {
			r.rulesets[branch] = ruleset
		}
	}
	for num, pull := range folded.gitPulls {
		if _, held := r.gitPulls[num]; !held {
			r.gitPulls[num] = pull
		}
	}
	runID := func(run Run) int64 { return run.ID }
	r.mergeGroupRuns = keptOnce(r.mergeGroupRuns, folded.mergeGroupRuns, runID)
	r.pullRequestRuns = keptOnce(r.pullRequestRuns, folded.pullRequestRuns, runID)
	// The base commits of a repository stand in the order they landed, as a collection writes
	// them, so one the other name alone holds takes its place among them.
	r.merges = keptOnce(r.merges, folded.merges, func(m RawMerge) string { return m.SHA })
	slices.SortStableFunc(r.merges, func(a, b RawMerge) int { return a.At.Compare(b.At) })
	r.gitCommits = keptOnce(r.gitCommits, folded.gitCommits, func(c GitCommit) string { return c.SHA })

	// An input the other name lacks that this one read is no input the window lacks: a head git
	// read under this name, and a base commit it read, stand whatever the other name gave.
	var missing []GitMissing
	for _, line := range folded.gitMissing {
		read := r.gitPulls[line.PR] != nil
		if line.PR == 0 {
			read = slices.ContainsFunc(r.gitCommits, func(c GitCommit) bool { return c.SHA == line.Base })
		}
		if !read {
			missing = append(missing, line)
		}
	}
	r.gitMissing = keptOnce(r.gitMissing, missing, func(m GitMissing) GitMissing { return m })
	r.pairVerdicts = keptOnce(r.pairVerdicts, folded.pairVerdicts, pairOf)
	var pairMissing []PairVerdictLine
	for _, line := range folded.pairMissing {
		if !slices.ContainsFunc(r.pairVerdicts, func(v PairVerdictLine) bool { return v.PR1 == line.PR1 && v.PR2 == line.PR2 }) {
			pairMissing = append(pairMissing, line)
		}
	}
	r.pairMissing = keptOnce(r.pairMissing, pairMissing, func(l PairVerdictLine) PairVerdictLine { return l })
	return shared
}

// pairKey is the two pull requests and the heads one pair verdict is of, which holds it once.
type pairKey struct {
	pr1, pr2     int
	head1, head2 string
}

// pairOf is the pair one verdict line is of.
func pairOf(line PairVerdictLine) pairKey {
	return pairKey{pr1: line.PR1, pr2: line.PR2, head1: line.Head1, head2: line.Head2}
}

// keptOnce is held with each member of folded whose key no member of held holds, in order: the
// inputs of two names of one repository, one per key, the copy read under the canonical name.
func keptOnce[T any, K comparable](held, folded []T, key func(T) K) []T {
	if len(folded) == 0 {
		return held
	}
	keys := make(map[K]bool, len(held)+len(folded))
	for _, member := range held {
		keys[key(member)] = true
	}
	for _, member := range folded {
		if k := key(member); !keys[k] {
			keys[k] = true
			held = append(held, member)
		}
	}
	return held
}

// ParsePairLine parses one JSON line from git-pairs/<owner>__<repo>.jsonl.
func ParsePairLine(line []byte) (PairVerdictLine, error) {
	var p PairVerdictLine
	if err := decodeStrict(line, &p); err != nil {
		return PairVerdictLine{}, fmt.Errorf("pair line: %w", err)
	}
	switch p.Kind {
	case GitPairKind:
		if p.PR1 < 1 || p.PR2 < 1 {
			return PairVerdictLine{}, fmt.Errorf("pair line numbers PRs %d and %d", p.PR1, p.PR2)
		}
		if err := checkCommit("head1", p.Head1, false); err != nil {
			return PairVerdictLine{}, err
		}
		if err := checkCommit("head2", p.Head2, false); err != nil {
			return PairVerdictLine{}, err
		}
		if !p.Conflict && p.PathCount != 0 {
			return PairVerdictLine{}, fmt.Errorf("clean pair verdict counts %d conflicting paths", p.PathCount)
		}
		if p.Conflict && p.PathCount < 1 {
			return PairVerdictLine{}, errors.New("conflicting pair verdict counts no conflicting path")
		}
	case GitPairMissingKind:
		if p.Reason == "" {
			return PairVerdictLine{}, errors.New("pair missing line names no reason")
		}
	default:
		return PairVerdictLine{}, fmt.Errorf("pair line of unknown kind %q", p.Kind)
	}
	return p, nil
}

// readRawDir loads and verifies every input file in dir against raw.json's sha256 manifest.
func readRawDir(dir string) (*rawDirData, error) {
	manifestBytes, err := os.ReadFile(filepath.Join(dir, RawManifestFile))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(dir, RawManifestFile), err)
	}
	var manifest RawManifest
	if err := decodeStrict(manifestBytes, &manifest); err != nil {
		return nil, fmt.Errorf("decode %s: %w", filepath.Join(dir, RawManifestFile), err)
	}
	if manifest.Format != RawFormat {
		return nil, fmt.Errorf("%s: format %d, want %d", filepath.Join(dir, RawManifestFile), manifest.Format, RawFormat)
	}
	if manifest.Project == "" {
		return nil, fmt.Errorf("%s: project is empty", filepath.Join(dir, RawManifestFile))
	}
	if !manifest.From.Before(manifest.To) {
		return nil, fmt.Errorf("%s: from %s is not before to %s", filepath.Join(dir, RawManifestFile), manifest.From, manifest.To)
	}

	// Verify no unmanifested input files exist in the known raw directory tree.
	present, err := listRawInputFiles(dir)
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	for _, name := range present {
		if _, ok := manifest.Files[name]; !ok {
			return nil, fmt.Errorf("%s: %s is present on disk but not listed in raw.json files", dir, name)
		}
	}

	data := &rawDirData{
		manifest: manifest,
		events:   make(map[string][]readEvent),
		repos:    make(map[string]*rawRepoData),
	}

	for _, name := range slices.Sorted(maps.Keys(manifest.Files)) {
		// A name the manifest gives is one file under the raw directory: a path that leads out of
		// it, names a volume or is rooted is no input of the window, and is read nowhere.
		if !filepath.IsLocal(name) || path.Clean(name) != name || strings.Contains(name, "\\") {
			return nil, fmt.Errorf("raw.json names invalid path %q", name)
		}
		if err := data.readFile(name, filepath.Join(dir, filepath.FromSlash(name)), manifest.Files[name]); err != nil {
			return nil, err
		}
	}
	if err := data.finishHistory(); err != nil {
		return nil, err
	}
	return data, nil
}

// readFile reads one input file of the raw directory into the data and checks its sha256
// against the one the manifest gives it, reading the file once: its bytes pass through the
// hasher as they are parsed, so no file is held twice. A file whose digest is not the
// manifest's is refused before whatever the parsing of it found, since a file that did not
// arrive whole is no file to read.
func (d *rawDirData) readFile(name, file, want string) error {
	handle, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	defer handle.Close()
	source, err := newRawSource(handle, true)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	parsed := d.loadFile(name, source)
	got := source.sum()
	switch {
	case source.err != nil:
		return fmt.Errorf("read %s: %w", name, source.err)
	case got != want:
		return fmt.Errorf("%s: sha256 %s, manifest records %s", name, got, want)
	case parsed != nil:
		return fmt.Errorf("parse %s: %w", name, parsed)
	}
	return nil
}

// rawSource is one input file of the raw directory as loadFile reads it: where it is digested,
// every byte it gives passes through the file's own hasher once, so that the digest the manifest
// is checked against is read from the one reading the parsing takes. It keeps the file's size,
// which a kind that parses the file whole reads it into at once, and the first error a read of
// the file gave, which the caller reports as a read of the file rather than a parse of it.
type rawSource struct {
	read   io.Reader
	size   int64
	digest hash.Hash
	err    error
}

// newRawSource is the file as loadFile reads it, through a hasher where digested: a reader that
// checks the file against the manifest's digest (readFile), and one that reads a directory whose
// manifest is not written yet takes it as it stands (readWorkFile).
func newRawSource(file *os.File, digested bool) (*rawSource, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	source := &rawSource{read: file, size: info.Size()}
	if digested {
		source.digest = sha256.New()
		source.read = io.TeeReader(file, source.digest)
	}
	return source, nil
}

func (s *rawSource) Read(p []byte) (int, error) {
	n, err := s.read.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && s.err == nil {
		s.err = err
	}
	return n, err
}

// whole is the rest of the file, which the kinds that parse one JSON value of their own read,
// into a buffer the file's size and the read that finds its end fit in.
func (s *rawSource) whole() ([]byte, error) {
	content := bytes.NewBuffer(make([]byte, 0, s.size+bytes.MinRead))
	_, err := content.ReadFrom(s)
	return content.Bytes(), err
}

// sum is the sha256 of the whole file, in lower-case hex: what is left of the file is read
// through the hasher first, so that a parsing that stopped early still weighs every byte. Only a
// digested source has one.
func (s *rawSource) sum() string {
	_, _ = io.Copy(io.Discard, s)
	return hex.EncodeToString(s.digest.Sum(nil))
}

// KeptStrings is what one file of git lines repeats, held once: the paths of a repository's
// commits and of its heads, the commit ids the verdicts of its heads name, and the branches of
// its pull requests, which the file of a window of any size names the same tens of thousands of
// times each. A reader keeps the first copy it read of each string and gives that one to every
// later line of the file, so that the file weighs what its distinct strings weigh rather than
// what its lines repeat: the reader of the raw directory, and the collector's resume, which
// reads a repository's git file and its git record a line at a time.
type KeptStrings map[string]string

// keep is s read as the copy of it the file first gave.
func (k KeptStrings) keep(s string) string {
	kept, ok := k[s]
	if !ok {
		k[s] = s
		return s
	}
	return kept
}

// keepAll is paths, each path the copy kept, in a list of its own length: one the parser grew
// holds more places than it fills. An empty list is answered as it stands.
func (k KeptStrings) keepAll(paths []string) []string {
	if len(paths) == 0 {
		return paths
	}
	kept := make([]string, len(paths))
	for i, path := range paths {
		kept[i] = k.keep(path)
	}
	return kept
}

// GitLine holds once the strings of one git line its kind gives (ParseGitLine).
func (k KeptStrings) GitLine(gl *GitLine) {
	switch gl.Kind {
	case GitCommitLine:
		gl.Commit.SHA = k.keep(gl.Commit.SHA)
		gl.Commit.Paths = k.keepAll(gl.Commit.Paths)
	case GitPullLine:
		gl.Pull.Merge = k.keep(gl.Pull.Merge)
		gl.Pull.Base = k.keep(gl.Pull.Base)
	case GitHeadLine, GitReadingLine:
		gl.Head.SHA = k.keep(gl.Head.SHA)
		gl.Head.From = k.keep(gl.Head.From)
		gl.Head.Tip = k.keep(gl.Head.Tip)
		gl.Head.MergeBase = k.keep(gl.Head.MergeBase)
		gl.Head.Paths = k.keepAll(gl.Head.Paths)
		for i := range gl.Head.Verdicts {
			gl.Head.Verdicts[i].Base = k.keep(gl.Head.Verdicts[i].Base)
		}
	case GitMissingLine:
		gl.Missing.Head = k.keep(gl.Missing.Head)
		gl.Missing.Base = k.keep(gl.Missing.Base)
		gl.Missing.Reason = k.keep(gl.Missing.Reason)
	}
}

func (d *rawDirData) loadFile(name string, source *rawSource) error {
	switch name {
	case RawLogFile:
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			parsed, err := parseTraceLogLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if parsed == nil {
				return nil
			}
			if first, err := d.observations.Repeats(name, lineNo, parsed); err != nil || first != "" {
				return err
			}
			d.logLines = append(d.logLines, parsed)
			return nil
		})
	case RawCarriedGatesFile:
		reach := d.manifest.From.Add(-time.Duration(d.manifest.Before))
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			held, parsed, err := ParseCarriedGateLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if !d.manifest.From.IsZero() && !parsed.Head().Time.Before(reach) {
				return fmt.Errorf("line %d: carried gate is not before log reach %s", lineNo, reach)
			}
			d.carriedGates = append(d.carriedGates, parsed)
			d.noteCarried(held)
			return nil
		})
	case RawCarriedSlotsFile:
		reach := d.manifest.From.Add(-time.Duration(d.manifest.Before))
		seen := map[string]bool{}
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			held, parsed, err := ParseCarriedSlotLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if !parsed.Head().Time.Before(reach) {
				return fmt.Errorf("line %d: carried slot is not before log reach %s", lineNo, reach)
			}
			if first, err := d.observations.Repeats(name, lineNo, parsed); err != nil {
				return err
			} else if first != "" {
				return fmt.Errorf("line %d: the carried slot line is a later line of the observation %s, whose first line is %s: the "+
					"slot carry holds the first line of each observation", lineNo, parsed.Head().Observation, first)
			}
			grants := slotGrants(parsed)
			for _, issue := range held.Issues {
				if seen[issue] {
					return fmt.Errorf("line %d: carried slot repeats issue %s", lineNo, issue)
				}
				seen[issue] = true
				kind := grants[issue]
				d.carriedSlots = append(d.carriedSlots, carriedSlot{
					issue: issue, kind: kind, at: parsed.Head().Time, sourceSHA256: held.SourceSHA256,
				})
			}
			return nil
		})
	case RawCarriedPhasesFile:
		reach := d.manifest.From.Add(-time.Duration(d.manifest.Before))
		seen := map[string]bool{}
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			held, phase, err := ParseCarriedPhaseLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if !phase.Time.Before(reach) {
				return fmt.Errorf("line %d: carried phase is not before log reach %s", lineNo, reach)
			}
			if seen[phase.Issue] {
				return fmt.Errorf("line %d: carried phase repeats issue %s", lineNo, phase.Issue)
			}
			seen[phase.Issue] = true
			d.carriedPhases = append(d.carriedPhases, phase)
			d.noteCarried(held)
			return nil
		})
	case RawCarriedHistoryFile:
		reach := d.manifest.From.Add(-time.Duration(d.manifest.Before))
		var previous time.Time
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			held, parsed, issues, err := parseCarriedHistory(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			at := parsed.Head().Time
			if !at.Before(reach) {
				return fmt.Errorf("line %d: carried history is not before log reach %s", lineNo, reach)
			}
			if at.Before(previous) {
				return fmt.Errorf("line %d: carried history is not in time order", lineNo)
			}
			previous = at
			// The trace's reading keeps the run number of a line the collector's reading drops.
			traced, err := parseTraceLogLine(held.Line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if traced == nil {
				traced = parsed
			}
			if first, err := d.observations.Repeats(name, lineNo, traced); err != nil || first != "" {
				return err
			}
			d.historyLines = append(d.historyLines, historyLine{line: traced, issues: issues, identity: sourcedIdentity(held), lineNo: lineNo})
			return nil
		})
	case RawHistoryScopeFile:
		content, err := source.whole()
		if err != nil {
			return err
		}
		record, err := ParseHistoryScopeRecord(content)
		if err != nil {
			return err
		}
		d.historyScope = &record
		return nil
	case RawLauncherFile:
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			parsed, err := ParseLauncherEntry(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			d.launcher = append(d.launcher, parsed)
			return nil
		})
	case RawSettingsFile:
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			parsed, err := ParseSettingsEvent(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			d.settings = append(d.settings, parsed)
			return nil
		})
	case RawProviderFile:
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			parsed, err := ParseProviderMinute(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			d.provider = append(d.provider, parsed)
			return nil
		})
	}

	parts := strings.Split(name, "/")
	switch {
	case len(parts) == 2 && parts[0] == RawEventsDir && strings.HasSuffix(parts[1], ".jsonl"):
		key := strings.TrimSuffix(parts[1], ".jsonl")
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			ev, err := ParseDispatchEvent(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			// What the trace reads of the line beside the event itself is read here, so
			// that no line of an event is kept until the window is built (readEvent).
			read := readEvent{event: ev}
			switch {
			case ev.Issue != nil:
				read.repo, read.linked = readIssueExtra(line)
			case ev.Attribution == nil && ev.Type == messageCreatedType && daemonWrote(ev.Actor, ev.Key):
				read.conflictPost = mergerConflictPost(line)
			}
			d.events[key] = append(d.events[key], read)
			return nil
		})
	case len(parts) == 3 && parts[0] == RawPullsDir && strings.HasSuffix(parts[2], ".json"):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		content, err := source.whole()
		if err != nil {
			return err
		}
		pr, err := ParsePullRequest(content)
		if err != nil {
			return err
		}
		d.repo(repo).pulls[pr.Number] = pr
		return nil
	case len(parts) == 3 && parts[0] == RawTimelinesDir && strings.HasSuffix(parts[2], ".jsonl"):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		num, err := strconv.Atoi(strings.TrimSuffix(parts[2], ".jsonl"))
		if err != nil || num < 1 {
			return fmt.Errorf("invalid PR number in %q", parts[2])
		}
		var pages [][]byte
		if err := scanJSONLines(source, func(_ int, line []byte) error {
			pages = append(pages, bytes.Clone(line))
			return nil
		}); err != nil {
			return err
		}
		events, err := ParseTimeline(pages...)
		if err != nil {
			return err
		}
		d.repo(repo).timelines[num] = events
		return nil
	case len(parts) == 3 && parts[0] == RawRunsDir && strings.HasSuffix(parts[2], ".jsonl"):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		r := d.repo(repo)
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			_, runs, err := ParseRuns(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			switch parts[2] {
			case "merge_group.jsonl":
				r.mergeGroupRuns = append(r.mergeGroupRuns, runs...)
			case "pull_request.jsonl":
				r.pullRequestRuns = append(r.pullRequestRuns, runs...)
			default:
				return fmt.Errorf("unknown runs file %q", parts[2])
			}
			return nil
		})
	case len(parts) >= 3 && parts[0] == RawRulesetsDir && strings.HasSuffix(name, ".json"):
		repo, ok := unsplitRepo(parts[1])
		if !ok {
			return fmt.Errorf("invalid repo dir %q", parts[1])
		}
		branch := strings.TrimSuffix(strings.Join(parts[2:], "/"), ".json")
		content, err := source.whole()
		if err != nil {
			return err
		}
		var rs RawRuleset
		if err := decodeStrict(content, &rs); err != nil {
			return err
		}
		d.repo(repo).rulesets[branch] = rs
		return nil
	case len(parts) == 2 && parts[0] == RawMergesDir && strings.HasSuffix(parts[1], ".jsonl"):
		repo, ok := unsplitRepo(strings.TrimSuffix(parts[1], ".jsonl"))
		if !ok {
			return fmt.Errorf("invalid repo name %q", parts[1])
		}
		r := d.repo(repo)
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			var m RawMerge
			if err := decodeStrict(line, &m); err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if err := checkCommit("merge commit", m.SHA, false); err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			r.merges = append(r.merges, m)
			return nil
		})
	case len(parts) == 2 && parts[0] == RawGitDir && strings.HasSuffix(parts[1], ".jsonl"):
		repo, ok := unsplitRepo(strings.TrimSuffix(parts[1], ".jsonl"))
		if !ok {
			return fmt.Errorf("invalid repo name %q", parts[1])
		}
		r := d.repo(repo)
		kept := KeptStrings{}
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			gl, err := ParseGitLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			kept.GitLine(&gl)
			switch gl.Kind {
			case GitCommitLine:
				r.gitCommits = append(r.gitCommits, gl.Commit)
			case GitPullLine:
				p := gl.Pull
				r.gitPulls[p.Number] = &p
			case GitHeadLine:
				p := r.gitPulls[gl.PR]
				if p == nil {
					p = &GitPull{Number: gl.PR}
					r.gitPulls[gl.PR] = p
				}
				p.Heads = append(p.Heads, gl.Head)
			case GitReadingLine:
				p := r.gitPulls[gl.PR]
				if p == nil {
					return fmt.Errorf("line %d: reading for unknown PR #%d", lineNo, gl.PR)
				}
				idx := slices.IndexFunc(p.Heads, func(h GitHead) bool { return h.SHA == gl.Head.SHA })
				if idx >= 0 {
					p.Heads[idx].Tip = gl.Head.Tip
					p.Heads[idx].MergeBase = gl.Head.MergeBase
					p.Heads[idx].Paths = gl.Head.Paths
					p.Heads[idx].Verdicts = gl.Head.Verdicts
				} else {
					p.Heads = append(p.Heads, gl.Head)
				}
			case GitMissingLine:
				r.gitMissing = append(r.gitMissing, gl.Missing)
			case GitDoneLine:
			}
			return nil
		})
	case len(parts) == 2 && parts[0] == RawGitPairsDir && strings.HasSuffix(parts[1], ".jsonl"):
		repo, ok := unsplitRepo(strings.TrimSuffix(parts[1], ".jsonl"))
		if !ok {
			return fmt.Errorf("invalid repo name %q", parts[1])
		}
		r := d.repo(repo)
		return scanJSONLines(source, func(lineNo int, line []byte) error {
			pl, err := ParsePairLine(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			if pl.Kind == GitPairKind {
				r.pairVerdicts = append(r.pairVerdicts, pl)
			} else {
				r.pairMissing = append(r.pairMissing, pl)
			}
			return nil
		})
	default:
		return fmt.Errorf("unrecognized raw input file %q", name)
	}
}

func scanJSONLines(source io.Reader, fn func(lineNo int, line []byte) error) error {
	scanner := bufio.NewScanner(source)
	// Allow lines up to 32 MiB (e.g., large GitHub Actions runs pages).
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := fn(lineNo, line); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// RepoDir is the directory name a repository's pulls, timelines, runs and rulesets stand under
// in a raw directory: owner__name, as the layout gives it. The collector writes the files
// under it and unsplitRepo reads the name back.
func RepoDir(name string) string {
	owner, repo, _ := strings.Cut(name, "/")
	return owner + "__" + repo
}

func unsplitRepo(s string) (string, bool) {
	owner, name, ok := strings.Cut(s, "__")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return owner + "/" + name, true
}

func listRawInputFiles(dir string) ([]string, error) {
	var files []string
	knownDirs := map[string]bool{
		RawEventsDir:    true,
		RawPullsDir:     true,
		RawTimelinesDir: true,
		RawRunsDir:      true,
		RawRulesetsDir:  true,
		RawMergesDir:    true,
		RawGitDir:       true,
		RawGitPairsDir:  true,
		"launcher":      true,
		"settings":      true,
		"signals":       true,
		"carried":       true,
	}
	if _, err := os.Stat(filepath.Join(dir, RawLogFile)); err == nil {
		files = append(files, RawLogFile)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for sub := range knownDirs {
		root := filepath.Join(dir, sub)
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(files)
	return files, nil
}
