package collect

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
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
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// kubectlPrefix is what `kubectl logs` writes before a container's own line: the pod and
// container --prefix names, then the time --timestamps writes, either or both.
var kubectlPrefix = regexp.MustCompile(`^(?:\[[^\]]*\]\s+)?(?:\d{4}-\d{2}-\d{2}T[0-9:.]+(?:Z|[+-]\d{2}:\d{2})\s+)?`)

// namedPull is a pull request a line of the window's log names, with the issue it names.
type namedPull struct {
	issue  string
	number int
}

// mergeStateRead is a read of a pull request's merge state the window's log holds: the issue and
// the repository, the pull request, the heads GitHub answered for and the record stood at, and
// when the read was made.
type mergeStateRead struct {
	issue, repo           string
	number                int
	headSHA, recordedHead string
	base                  string
	at                    time.Time
}

// lineFacts is what the window's daemon lines name beside the lines themselves: every issue they
// name, every pull request with the issue it is named for, and every read of a merge state.
type lineFacts struct {
	issues map[string]bool
	pulls  map[namedPull]bool
	reads  []mergeStateRead
}

// readLogs reads the daemon's lines, the launcher's lines and the provider's minutes of the
// inputs' reach from the files an operator gathered, writes each as an input of the raw
// directory and keeps what the daemon's lines name (lineFacts). A resume whose directory holds
// one of the three files reads it rather than the gathered files it was made from: the file
// holds the lines the collection kept, which name what they named when they were gathered. A
// missing carried file is recovered from the gathered files' pre-reach facts (readDaemonLogs).
// A refresh of the gathered logs (Config.RefreshLogs) reads the daemon's and the launcher's
// lines again from the files it is given (refreshLogs). A resume that keeps every saved answer
// is held to the phase carry the directory holds before its first write (keepWorkEnds).
func (c *collection) readLogs() error {
	if c.cfg.RefreshLogs {
		return c.refreshLogs()
	}
	c.lines = lineFacts{issues: map[string]bool{}, pulls: map[namedPull]bool{}}
	// Phase carry is recomputed on every resume as well as refresh: an older carry is no
	// substitute for native lifecycle fences in the gathered files.
	digests, err := readManifests(c.cfg.Manifests, nil)
	if err != nil {
		return err
	}
	if err := c.readDaemonLogs(digests); err != nil {
		return err
	}
	if err := c.keepWorkEnds(nil); err != nil {
		return err
	}
	if err := c.readLauncherLogs(digests); err != nil {
		return err
	}
	return c.readProvider(digests)
}

// readDaemonLogs writes the daemon's lines of the inputs' reach, in time order, each once, and
// keeps what they name. A resume reuses gate and slot carries where present, recovers missing
// carries, and always recomputes physical phase state and its lifecycle fences from gathered files.
func (c *collection) readDaemonLogs(digests gatheredDigests) error {
	for _, name := range []string{raw.RawCarriedGatesFile, raw.RawCarriedSlotsFile} {
		_, _, err := c.reuse(name)
		if err != nil {
			return err
		}
	}
	if lines, reused, err := c.reuseLines(raw.RawLogFile); err != nil {
		return err
	} else if reused {
		c.counts.LogLines = len(lines)
		for at, line := range lines {
			parsed, err := raw.ParseLogLine(line)
			if err != nil {
				return fmt.Errorf("collect: %s line %d of the collection before this one: %w", raw.RawLogFile, at+1, err)
			}
			if parsed != nil {
				c.lines.keep(parsed)
			}
		}
		return c.eachDaemonLine(digests, nil, nil)
	}
	type kept struct {
		at  time.Time
		seq int
		raw json.RawMessage
	}
	var lines []kept
	err := c.eachDaemonLine(digests, func(line []byte, parsed raw.LogLine, _ [sha256.Size]byte, seq int) {
		lines = append(lines, kept{at: parsed.Head().Time, seq: seq, raw: bytes.Clone(line)})
		c.lines.keep(parsed)
	}, nil)
	if err != nil {
		return err
	}
	slices.SortFunc(lines, func(a, b kept) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.seq, b.seq)) })
	content := make([]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		content = append(content, line.raw)
	}
	c.counts.LogLines = len(content)
	return c.putLines(raw.RawLogFile, content, true)
}

// eachDaemonLine hands keep each of the daemon's lines of the inputs' reach in the files an
// operator gathered, each file held to its manifest, each once, the first copy of a line standing
// for every other: its bytes, which keep copies to hold them past the call, the line it reads as,
// its identity (lineIdentity) and its place in the gathered order. Pre-reach gate facts and slot
// and physical-phase state go to their separate carried files, and so do pre-reach history facts.
// A line that names an observation (raw.Observations) goes to them, or to keep, only once every
// file is read and only where it is the earliest-written line of its observation, the gathered
// order breaking a tie, so a repeat written after a stop reaches neither, before the reach or
// after it, whatever the order of the files. Such a line keeps its gathered place among the
// lines of its moment: the slot and history carries and readDaemonLogs order a moment's lines by
// it. A nil keep gathers the carried files alone.
// audit, where set, takes each file's whole-file sha256 as the one pass over it reads it, and
// each pre-reach line before the carries take it (a native-evidence migration's preflight).
func (c *collection) eachDaemonLine(digests gatheredDigests,
	keep func(line []byte, parsed raw.LogLine, identity [sha256.Size]byte, seq int), audit *sourceAudit,
) error {
	files, err := filesOf(c.cfg.Logs, nil)
	if err != nil {
		return err
	}
	seen := map[[sha256.Size]byte]bool{}
	var observing []heldObservation
	seq := 0
	c.gatheredGates = c.cfg.RefreshLogs || !c.takes(raw.RawCarriedGatesFile)
	c.gatheredSlots = c.cfg.RefreshLogs || !c.takes(raw.RawCarriedSlotsFile)
	carry := func(line []byte, parsed raw.LogLine, sum *string, historyListed bool, seq int) error {
		if historyListed {
			if err := c.history.keep(line, parsed, sum, c.reach, seq); err != nil {
				return err
			}
		}
		if c.gatheredGates {
			c.carryGate(raw.SourcedLine{Line: line}, parsed)
		}
		if c.gatheredSlots {
			if err := c.carrySlots(line, parsed, sum, seq); err != nil {
				return err
			}
		}
		return c.carryPhase(line, parsed, sum)
	}
	hand := func(line []byte, parsed raw.LogLine, seq int) error {
		identity, err := lineIdentity(line)
		if err != nil || seen[identity] {
			return err
		}
		seen[identity] = true
		keep(line, parsed, identity, seq)
		return nil
	}
	for _, file := range files {
		want, err := wantedDigest(file, digests)
		if err != nil {
			return err
		}
		firstGate := len(c.gates)
		historyFile, historyListed, err := c.history.source(file)
		if err != nil {
			return err
		}
		var sum string
		sum, err = readElementsSource(file, want, true, func(file string, at int, element []byte) error {
			line, ok := daemonLine(element)
			if !ok {
				return nil
			}
			parsed, err := raw.ParseLogLine(line)
			if err != nil {
				return fmt.Errorf("collect: %s line %d: %w", file, at, err)
			}
			if parsed == nil {
				if historyListed {
					seq++
					return c.history.keep(line, nil, &sum, c.reach, seq)
				}
				return nil
			}
			when := parsed.Head().Time
			if !when.Before(c.end) {
				return nil
			}
			preReach := when.Before(c.reach)
			if preReach && audit != nil && audit.preReach != nil {
				if err := audit.preReach(line, parsed, &sum); err != nil {
					return fmt.Errorf("collect: %s line %d: %w", file, at, err)
				}
			}
			if !preReach && keep == nil {
				return nil
			}
			seq++
			if parsed.Head().Observation != "" {
				observing = append(observing, heldObservation{file: file, at: at, seq: seq, line: bytes.Clone(line),
					parsed: parsed, sum: &sum, historyListed: historyListed})
				return nil
			}
			if preReach {
				err = carry(line, parsed, &sum, historyListed, seq)
			} else {
				err = hand(line, parsed, seq)
			}
			if err != nil {
				return fmt.Errorf("collect: %s line %d: %w", file, at, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		for i := firstGate; i < len(c.gates); i++ {
			c.gates[i].source.SourceSHA256 = sum
		}
		if historyListed {
			c.history.files[historyFile] = true
		}
		if audit != nil {
			if err := audit.add(file, sum); err != nil {
				return err
			}
		}
	}
	slices.SortStableFunc(observing, func(a, b heldObservation) int { return a.parsed.Head().Time.Compare(b.parsed.Head().Time) })
	var observations raw.Observations
	for _, held := range observing {
		first, err := observations.Repeats(held.file, held.at, held.parsed)
		if err != nil {
			return fmt.Errorf("collect: %w", err)
		}
		if first != "" {
			continue
		}
		if held.parsed.Head().Time.Before(c.reach) {
			err = carry(held.line, held.parsed, held.sum, held.historyListed, held.seq)
		} else {
			err = hand(held.line, held.parsed, held.seq)
		}
		if err != nil {
			return fmt.Errorf("collect: %s line %d: %w", held.file, held.at, err)
		}
	}
	return nil
}

// heldObservation is a line that names an observation, held until every gathered file is read:
// where it stands, its place in the gathered order, its bytes, the line it reads as, its file's
// sha256 once that file is read, and whether the history carry reads that file.
type heldObservation struct {
	file          string
	at, seq       int
	line          []byte
	parsed        raw.LogLine
	sum           *string
	historyListed bool
}

// keep adds what one daemon line names to the facts the lines give.
func (f *lineFacts) keep(line raw.LogLine) {
	nameIssues(f.issues, line)
	switch l := line.(type) {
	case raw.QueueLeftNothingRead:
		f.pulls[namedPull{issue: l.Issue, number: l.PullRequest}] = true
	case raw.QueueLeftReadOnce:
		f.pulls[namedPull{issue: l.Issue, number: l.PullRequest}] = true
	case raw.MergedCloseWaits:
		f.pulls[namedPull{issue: l.Issue, number: l.PullRequest}] = true
	case raw.MergeStateRead:
		f.pulls[namedPull{issue: l.Issue, number: l.PullRequest}] = true
		at := l.ReadAt
		if at.IsZero() {
			at = l.Head().Time
		}
		f.reads = append(f.reads, mergeStateRead{issue: l.Issue, repo: l.Repo, number: l.PullRequest, headSHA: l.HeadSHA,
			recordedHead: l.RecordedHead, base: l.Base, at: at.UTC()})
	}
}

// nameIssues adds each issue the line names (issuesOfLine) to issues.
func nameIssues(issues map[string]bool, line raw.LogLine) {
	for _, key := range issuesOfLine(line) {
		if key != "" {
			issues[key] = true
		}
	}
}

// issuesOfLine is every issue key a line names: its issue, its tree, the blockers it waits on,
// the issue its claim token names, the issues a pass's slots and candidates name, and the issues
// a merged issue's close waits for.
func issuesOfLine(line raw.LogLine) []string {
	switch l := line.(type) {
	case raw.PhaseChanged:
		return []string{l.Issue, l.Tree}
	case raw.SlotTaken:
		return []string{l.Issue}
	case raw.SlotReleased:
		return []string{l.Issue}
	case raw.WaitsOnIssues:
		return append([]string{l.Issue}, l.Blockers...)
	case raw.SlotBackWorkReturned:
		return []string{l.Issue}
	case raw.SlotBackWaitEnded:
		return []string{l.Issue}
	case raw.WaitsForChildren:
		return []string{l.Issue, l.Tree}
	case raw.WaitsOnPerson:
		return []string{l.Issue, l.Tree}
	case raw.RootHandedOver:
		return []string{l.Issue, l.From}
	case raw.QueuedDecision:
		return []string{l.Issue, l.Root}
	case raw.GateOpened:
		return []string{l.Issue}
	case raw.GateClosed:
		return []string{l.Issue}
	case raw.GateRegistered:
		return []string{l.Issue}
	case raw.HoldReleased:
		return []string{l.Issue}
	case raw.LeftWorkflow:
		return []string{l.Issue, l.Tree}
	case raw.TreeLingers:
		return []string{l.Tree}
	case raw.LingerClosed:
		return []string{l.Tree}
	case raw.TurnStarted:
		return []string{l.Claim.Issue}
	case raw.TurnEnded:
		return []string{l.Claim.Issue}
	case raw.Launched:
		return []string{l.Claim.Issue}
	case raw.Suspended:
		return []string{l.Claim.Issue}
	case raw.ClaimFailed:
		return []string{l.Claim.Issue}
	case raw.ProcessEnded:
		return []string{l.Claim.Issue}
	case raw.StartFailure:
		return []string{l.Claim.Issue}
	case raw.GuardKill:
		return []string{l.Issue, l.Claim.Issue}
	case raw.PodStarted:
		return []string{l.Claim.Issue}
	case raw.PodReleased:
		return []string{l.Issue, l.Tree}
	case raw.PodGone:
		return []string{l.Issue}
	case raw.QueueLeftNothingRead:
		return []string{l.Issue}
	case raw.QueueLeftReadOnce:
		return []string{l.Issue}
	case raw.PassMovedSlots:
		keys := make([]string, 0, len(l.Given)+len(l.Taken)+len(l.Passed))
		for _, given := range l.Given {
			keys = append(keys, given.Issue)
		}
		for _, taken := range l.Taken {
			keys = append(keys, taken.Issue)
		}
		for _, passed := range l.Passed {
			keys = append(keys, passed.Issue)
		}
		return keys
	case raw.RootJoined:
		return []string{l.Issue, l.Tree}
	case raw.CheckClosed:
		return []string{l.Issue}
	case raw.MergeForwardAsked:
		return []string{l.Issue}
	case raw.MergeForwardLanded:
		return []string{l.Issue}
	case raw.MergeStateRead:
		return []string{l.Issue}
	case raw.MergedCloseWaits:
		return append([]string{l.Issue, l.Tree}, l.WaitingFor...)
	}
	return nil
}

// readLauncherLogs writes the launcher's lines of the project's issue pods in the inputs' reach,
// in time order, each once; a resume whose directory holds the file keeps it as it stands.
func (c *collection) readLauncherLogs(digests gatheredDigests) error {
	if len(c.cfg.LauncherLogs) == 0 {
		return nil
	}
	if count, reused, err := c.reuseCount(raw.RawLauncherFile); err != nil {
		return err
	} else if reused {
		c.counts.LauncherLines = count
		return nil
	}
	content, err := c.gatherLauncherLines(digests, nil)
	if err != nil {
		return err
	}
	c.counts.LauncherLines = len(content)
	return c.putLines(raw.RawLauncherFile, content, true)
}

// gatherLauncherLines is the launcher's lines of the project's issue pods in the inputs' reach in
// the files an operator gathered, each file held to its manifest, in time order and each once, as
// the raw directory holds them. audit, where set, takes each file's whole-file sha256 as the pass
// reads it.
func (c *collection) gatherLauncherLines(digests gatheredDigests, audit *sourceAudit) ([]json.RawMessage, error) {
	files, err := filesOf(c.cfg.LauncherLogs, signalInputFile)
	if err != nil {
		return nil, err
	}
	var lines []raw.LauncherLine
	seen := map[raw.LauncherLine]bool{}
	for _, file := range files {
		want, err := wantedDigest(file, digests)
		if err != nil {
			return nil, err
		}
		sum, err := readElementsSource(file, want, audit != nil, func(file string, at int, element []byte) error {
			line, err := raw.ParseLauncherEntry(element)
			if err != nil {
				return fmt.Errorf("collect: %s line %d: %w", file, at, err)
			}
			if line.Time.Before(c.reach) || !line.Time.Before(c.end) || seen[line] {
				return nil
			}
			seen[line] = true
			lines = append(lines, line)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if audit != nil {
			if err := audit.add(file, sum); err != nil {
				return nil, err
			}
		}
	}
	slices.SortStableFunc(lines, func(a, b raw.LauncherLine) int { return a.Time.Compare(b.Time) })
	content := make([]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		element, err := json.Marshal(raw.LauncherLine{Time: line.Time.UTC(), Pod: line.Pod, Text: line.Text})
		if err != nil {
			return nil, fmt.Errorf("collect: encode a launcher line: %w", err)
		}
		content = append(content, element)
	}
	return content, nil
}

// readProvider writes the deployment's record of the model provider over the inputs' reach, in
// time order. It refuses a minute the record holds twice, which no reading could tell apart. A
// resume whose directory holds the file keeps it as it stands.
func (c *collection) readProvider(digests gatheredDigests) error {
	if c.cfg.Provider == "" {
		return nil
	}
	if count, reused, err := c.reuseCount(raw.RawProviderFile); err != nil {
		return err
	} else if reused {
		c.counts.ProviderMinutes = count
		return nil
	}
	want, err := wantedDigest(c.cfg.Provider, digests)
	if err != nil {
		return err
	}
	type kept struct {
		at  time.Time
		raw json.RawMessage
	}
	var minutes []kept
	seen := map[time.Time]bool{}
	err = readElements(c.cfg.Provider, want, func(file string, at int, element []byte) error {
		minute, err := raw.ParseProviderMinute(element)
		if err != nil {
			return fmt.Errorf("collect: %s line %d: %w", file, at, err)
		}
		if minute.Minute.Before(c.reach) || !minute.Minute.Before(c.end) {
			return nil
		}
		if seen[minute.Minute] {
			return fmt.Errorf("collect: %s holds the minute %s twice", file, stamp(minute.Minute))
		}
		seen[minute.Minute] = true
		minutes = append(minutes, kept{at: minute.Minute, raw: bytes.Clone(element)})
		return nil
	})
	if err != nil {
		return err
	}
	slices.SortStableFunc(minutes, func(a, b kept) int { return a.at.Compare(b.at) })
	content := make([]json.RawMessage, 0, len(minutes))
	for _, minute := range minutes {
		content = append(content, minute.raw)
	}
	c.counts.ProviderMinutes = len(content)
	return c.putLines(raw.RawProviderFile, content, true)
}

// signalInputSuffixes is the ends of the names of the files a directory of a signal's record
// holds that a collection reads: JSON lines or one JSON array, gzipped or not. An export's other
// files beside them, its manifest of their digests among them, are no record.
var signalInputSuffixes = []string{".jsonl", ".jsonl.gz", ".json", ".json.gz"}

// signalInputFile says whether name is the name of a file a collection reads under a directory of
// a signal's record.
func signalInputFile(name string) bool {
	return slices.ContainsFunc(signalInputSuffixes, func(suffix string) bool { return strings.HasSuffix(name, suffix) })
}

// gatheredDigests is what the manifests say of the files an operator gathered: the sha256 of
// each file they name, by the file's cleaned absolute path, the directories those files lie in,
// and the manifests' own paths.
type gatheredDigests struct {
	// digests is the sha256 a manifest gives a file, by the file's path.
	digests map[string]string
	// dirs is each directory a file some manifest names lies in. An export lists every file of
	// such a directory, so a file read under one that no manifest names did not arrive with it.
	dirs map[string]bool
	// manifests is each manifest's own path: a manifest is no gathered file of its own, and an
	// export that holds one beside its files does not name it.
	manifests map[string]bool
}

// readManifests is what the manifests say of the files they name: a line is the digest, as
// sha256sum writes it, then the name, which may carry sha256sum's star for a file read as bytes,
// and then the fields an export writes beside it (`rows=<n>`), which are no part of the name.
// The name is a path relative to the manifest's own directory. It refuses a manifest line of
// another shape, and two manifests that give one file two digests. audit, where set, takes each
// manifest's own path and sha256, in the order given.
func readManifests(manifests []string, audit *sourceAudit) (gatheredDigests, error) {
	gathered := gatheredDigests{digests: map[string]string{}, dirs: map[string]bool{}, manifests: map[string]bool{}}
	for _, manifest := range manifests {
		content, err := os.ReadFile(manifest)
		if err != nil {
			return gatheredDigests{}, fmt.Errorf("collect: read the manifest %s: %w", manifest, err)
		}
		dir, err := filepath.Abs(filepath.Dir(manifest))
		if err != nil {
			return gatheredDigests{}, fmt.Errorf("collect: read the manifest %s: %w", manifest, err)
		}
		path := filepath.Join(dir, filepath.Base(manifest))
		gathered.manifests[path] = true
		if audit != nil {
			sum := sha256.Sum256(content)
			audit.files = append(audit.files, sourceDigest{Path: path, SHA256: hex.EncodeToString(sum[:])})
		}
		for number, line := range strings.Split(string(content), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			digest, name := fields[0], ""
			if len(fields) > 1 {
				name = strings.TrimPrefix(fields[1], "*")
			}
			if _, err := hex.DecodeString(digest); len(digest) != 64 || err != nil || name == "" {
				return gatheredDigests{}, fmt.Errorf("collect: the manifest %s line %d is %q, no sha256 and file name",
					manifest, number+1, strings.TrimSpace(line))
			}
			file := filepath.FromSlash(name)
			if !filepath.IsAbs(file) {
				file = filepath.Join(dir, file)
			}
			if held, ok := gathered.digests[file]; ok && held != digest {
				return gatheredDigests{}, fmt.Errorf("collect: the manifests give %s the digests %s and %s", file, held, digest)
			}
			gathered.digests[file] = digest
			gathered.dirs[filepath.Dir(file)] = true
		}
	}
	return gathered, nil
}

// wantedDigest is the sha256 a manifest gives the file, "" where none names it. It refuses a
// file read under a directory the manifests cover that no manifest names: an export lists
// every file of a directory it holds, so a file of such a directory that no manifest names did
// not arrive with it. A file under no such directory that no manifest names is read as it is,
// and so is a manifest of the collection itself.
func wantedDigest(file string, gathered gatheredDigests) (string, error) {
	path, err := filepath.Abs(file)
	if err != nil {
		return "", fmt.Errorf("collect: read %s: %w", file, err)
	}
	want, named := gathered.digests[path]
	if !named {
		if gathered.dirs[filepath.Dir(path)] && !gathered.manifests[path] {
			return "", fmt.Errorf("collect: no manifest names %s, and the manifests name the other files of its directory: "+
				"the export did not arrive whole", file)
		}
		return "", nil
	}
	return want, nil
}

// filesOf is every file paths names, in the order paths gives and, under a directory, every
// regular file beneath it by file name whose name keep keeps, or every one where keep is nil. A
// file paths names itself is read whatever its name.
func filesOf(paths []string, keep func(name string) bool) ([]string, error) {
	var files []string
	for _, each := range paths {
		info, err := os.Stat(each)
		if err != nil {
			return nil, fmt.Errorf("collect: %w", err)
		}
		if !info.IsDir() {
			files = append(files, each)
			continue
		}
		err = filepath.WalkDir(each, func(file string, entry fs.DirEntry, err error) error {
			if err == nil && entry.Type().IsRegular() && (keep == nil || keep(entry.Name())) {
				files = append(files, file)
			}
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("collect: %w", err)
		}
	}
	return files, nil
}

// readElements hands keep each JSON element of file with its place in the file: the entries of a
// file that holds one JSON array, and otherwise each line, its `kubectl logs` prefix cut off. A
// gzipped file is read through its compression, whatever its name.
//
// Where want names a sha256, the file's own is read as the file passes and the file is refused
// where the two differ, before whatever the reading of its elements found: a file that did not
// arrive whole is no file to read.
func readElements(file, want string, keep func(file string, at int, element []byte) error) error {
	_, err := readElementsSource(file, want, false, keep)
	return err
}

// readElementsSource also returns the source file's digest where a carried fact needs it.
func readElementsSource(file, want string, hashSource bool, keep func(file string, at int, element []byte) error) (string, error) {
	handle, err := os.Open(file)
	if err != nil {
		return "", fmt.Errorf("collect: %w", err)
	}
	defer handle.Close()
	var source io.Reader = handle
	digest := sha256.New()
	if want != "" || hashSource {
		source = io.TeeReader(handle, digest)
	}
	read := readElementsFrom(source, file, keep)
	if want == "" && !hashSource {
		return "", read
	}
	if _, err := io.Copy(io.Discard, source); err != nil {
		return "", fmt.Errorf("collect: read %s: %w", file, err)
	}
	got := hex.EncodeToString(digest.Sum(nil))
	if want != "" && got != want {
		return "", fmt.Errorf("collect: %s has the sha256 %s, and its manifest gives %s: the file did not arrive whole", file, got, want)
	}
	return got, read
}

// readElementsFrom hands keep each JSON element the source holds, which is the elements of the
// file of that name.
func readElementsFrom(source io.Reader, file string, keep func(file string, at int, element []byte) error) error {
	buffered := bufio.NewReaderSize(source, 1<<20)
	if magic, _ := buffered.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		unzipped, err := gzip.NewReader(buffered)
		if err != nil {
			return fmt.Errorf("collect: %s: %w", file, err)
		}
		defer unzipped.Close()
		buffered = bufio.NewReaderSize(unzipped, 1<<20)
	}
	first, err := firstByte(buffered)
	if err != nil {
		return fmt.Errorf("collect: %s: %w", file, err)
	}
	if first == '[' {
		decoder := json.NewDecoder(buffered)
		if _, err := decoder.Token(); err != nil {
			return fmt.Errorf("collect: %s: %w", file, err)
		}
		for at := 1; decoder.More(); at++ {
			var element json.RawMessage
			if err := decoder.Decode(&element); err != nil {
				return fmt.Errorf("collect: %s entry %d: %w", file, at, err)
			}
			if err := keep(file, at, element); err != nil {
				return err
			}
		}
		return nil
	}
	scanner := bufio.NewScanner(buffered)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for at := 1; scanner.Scan(); at++ {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		// The prefix is optional, so it matches every line, the empty prefix included.
		line = line[kubectlPrefix.FindIndex(line)[1]:]
		if err := keep(file, at, line); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("collect: %s: %w", file, err)
	}
	return nil
}

// firstByte is the first byte of r that is not white space, left unread; 0 for an empty r.
func firstByte(r *bufio.Reader) (byte, error) {
	for {
		b, err := r.Peek(1)
		if errors.Is(err, io.EOF) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		if !strings.ContainsRune(" \t\r\n", rune(b[0])) {
			return b[0], nil
		}
		if _, err := r.ReadByte(); err != nil {
			return 0, err
		}
	}
}

// daemonLine is the daemon's own line in element: element itself where it is a line of the
// daemon's stderr, or the jsonPayload of a Cloud Logging row. ok is false for an element that is
// no JSON object with a string msg.
func daemonLine(element []byte) (line []byte, ok bool) {
	var probe struct {
		Payload json.RawMessage `json:"jsonPayload"`
		Msg     *string         `json:"msg"`
	}
	if !bytes.HasPrefix(element, []byte("{")) || json.Unmarshal(element, &probe) != nil {
		return nil, false
	}
	if len(probe.Payload) > 0 {
		return daemonLine(bytes.TrimSpace(probe.Payload))
	}
	if probe.Msg == nil {
		return nil, false
	}
	return element, true
}

// lineIdentity is what tells two copies of one line apart from two lines: the hash of the line's
// attributes in one order, so a line read from the daemon's stderr and the same line from a log
// export, whose attributes come sorted, are one line.
func lineIdentity(line []byte) ([sha256.Size]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return [sha256.Size]byte{}, err
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(canonical), nil
}

// sortedKeys is the keys of m, sorted, which a collection reads its maps in.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
