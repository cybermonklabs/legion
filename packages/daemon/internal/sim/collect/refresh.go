package collect

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// podLine identifies starts, teardowns and UID-specific proofs of replacement or absence.
// A launch is not one: it places the work as well as the pod.
func podLine(line raw.LogLine) bool {
	switch line.(type) {
	case raw.PodStarted, raw.PodReleased, raw.PodGone:
		return true
	}
	return false
}

// loggedLine is one line of the daemon's log a refresh holds the files it is given to: its bytes,
// its moment (that of the line before it, for a line the reader reads nothing of), the line it
// reads as where it is a pod's start, teardown or absence (podLine), whether the reader reads it
// at all, and whether a file given holds it.
type loggedLine struct {
	raw   json.RawMessage
	at    time.Time
	pod   raw.LogLine
	read  bool
	given bool
}

// gatheredLine is a line the files given to a refresh hold and its log does not, which the
// refresh takes into the log: a pod's start, teardown or absence, or, under a native-evidence
// migration (Config.NativeEvidenceManifest), one of the four native messages the earlier
// parser omitted (native, nativeClass). It holds the line's moment, its bytes as the file it
// came from holds them, the line it reads as, and its identity (lineIdentity).
type gatheredLine struct {
	at       time.Time
	raw      json.RawMessage
	line     raw.LogLine
	identity [sha256.Size]byte
	native   bool
}

// refreshRead is what a refresh reads of the files it is given before it holds them to the log:
// the manifests' digests, each line of the log with whether a file given holds it, each line the
// files hold that the log does not and the refresh takes in (added), each other such line, which
// it refuses (extra), and the launcher's lines.
type refreshRead struct {
	digests  gatheredDigests
	logged   []loggedLine
	added    []gatheredLine
	extra    namedLines
	launcher []json.RawMessage
}

// refreshWrite is what a refresh writes once the files given hold: the daemon's log, how many of
// its lines are pod lines it took in (pods) and native lines a migration restored (natives), how
// many pod lines it took out, and the launcher's lines, with the manifests' digests the
// provider's record is held to.
type refreshWrite struct {
	digests                gatheredDigests
	content                []json.RawMessage
	pods, natives, removed int
	launcher               []json.RawMessage
}

// namedLinesShown is how many lines of one kind a refusal of a refresh names; it counts the
// others.
const namedLinesShown = 3

// refreshCorrects opens each refusal of the lines a refresh is given: what a refresh corrects, and
// what it leaves to the separate carried files.
const refreshCorrects = "collect: --refresh-logs corrects pod starts and ends alone within the log reach. " +
	"Pre-reach gates, slots and generation-fenced physical phases are carried separately; git wants are collected again."

// nativeRestores opens each such refusal under a native-evidence migration: what it restores
// beside a refresh's pod lines, and what it leaves to the carried files.
const nativeRestores = "collect: --native-evidence-manifest restores within the log reach only the original lines of " +
	"the four native messages an earlier parser omitted: the two queued decisions, `admission hand-over` and " +
	"`admission orphan`, beside the pod starts and ends --refresh-logs corrects. Admissions before the reach stay " +
	"in the carried files; git wants are collected again."

// refreshOpener is what opens each refusal of the lines this refresh is given.
func (c *collection) refreshOpener() string {
	if c.cfg.NativeEvidenceManifest != "" {
		return nativeRestores
	}
	return refreshCorrects
}

// namedLines is how many lines of one kind a refresh refuses, and the first of them, named.
type namedLines struct {
	count int
	first []string
}

// add counts one more line, and names it while fewer than namedLinesShown are named.
func (n *namedLines) add(line raw.LogLine) {
	n.count++
	if len(n.first) < namedLinesShown {
		head := line.Head()
		n.first = append(n.first, fmt.Sprintf("%q at %s", head.Msg, head.Time.UTC().Format(time.RFC3339Nano)))
	}
}

// String names the lines: the first of them, and how many more there are.
func (n namedLines) String() string {
	named := strings.Join(n.first, "; ")
	if more := n.count - len(n.first); more > 0 {
		named += fmt.Sprintf("; and %d more", more)
	}
	return named
}

// refreshLogs is readLogs of a refresh of the gathered logs (Config.RefreshLogs). It reads the
// daemon's and the launcher's lines again from the files given now, each file held to the
// manifests given now (gatherRefresh), and holds the daemon's lines to the log the directory
// holds (refreshedLog). Then it writes that log with the lines of a pod's start, teardown or
// absence the files give in place of its own, the launcher's lines the files give, and the
// marker, which names the files given now. It writes none of them before every file of the
// daemon's and the launcher's lines given is read whole and its lines are held to the log, so a
// refresh it refuses for those lines leaves the log and the marker as they were. A resume that
// keeps every saved answer is held to the log and the phase carry the directory holds before
// that write (keepWorkEnds). The provider's record is read after them, as any resume reads it.
//
// A native-evidence migration (Config.NativeEvidenceManifest) read and held those files in its
// preflight, before the collection's first write (prepareNativeMigration), and the log it
// writes holds the native lines it restores too: it reads no file of them a second time.
func (c *collection) refreshLogs() error {
	var write refreshWrite
	if c.native != nil {
		// Taken once: the log and the launcher's lines are held no longer than this write.
		write, c.native.refresh = c.native.refresh, refreshWrite{}
	} else {
		digests, err := readManifests(c.cfg.Manifests, nil)
		if err != nil {
			return err
		}
		read, err := c.gatherRefresh(digests, nil, nil)
		if err != nil {
			return err
		}
		if write, err = c.refreshedLog(read); err != nil {
			return err
		}
	}
	if err := c.keepWorkEnds(&write); err != nil {
		return err
	}
	c.counts.LogLines = len(write.content)
	if err := c.putLines(raw.RawLogFile, write.content, true); err != nil {
		return err
	}
	if len(c.cfg.LauncherLogs) > 0 {
		c.counts.LauncherLines = len(write.launcher)
		if err := c.putLines(raw.RawLauncherFile, write.launcher, true); err != nil {
			return err
		}
	}
	if err := c.writeMarker(); err != nil {
		return err
	}
	fmt.Fprintf(c.stderr(), "collect: the refresh took %d lines of an issue pod's start, teardown or absence into "+
		"%s and %d out of it, kept its other %d lines as they stood, and wrote %s naming the files given now\n",
		write.pods, raw.RawLogFile, write.removed, len(write.content)-write.pods-write.natives, collectMarkerFile)
	if c.native != nil {
		c.native.tellRestored(c.stderr())
	}
	return c.readProvider(write.digests)
}

// gatherRefresh reads what a refresh holds to the log the directory holds: that log, each of the
// daemon's lines the files given hold in the inputs' reach, each sorted as the log holds it, a
// line it takes in or a line it refuses (refreshRead), and the launcher's lines the files give.
// Under a native-evidence migration a line of the four native messages the earlier parser
// omitted (nativeClass) is taken in beside the pod lines; every other line the log lacks is
// refused, as by any refresh. daemon and launcher, where set, take what the migration's
// preflight binds of the files as the one pass over each reads it (sourceAudit).
func (c *collection) gatherRefresh(digests gatheredDigests, daemon, launcher *sourceAudit) (refreshRead, error) {
	c.lines = lineFacts{issues: map[string]bool{}, pulls: map[namedPull]bool{}}
	restores := c.cfg.NativeEvidenceManifest != ""
	held, _, err := c.held(raw.RawLogFile)
	if err != nil {
		return refreshRead{}, err
	}
	logged, index, err := c.readLogged(held)
	if err != nil {
		return refreshRead{}, err
	}
	read := refreshRead{digests: digests}
	err = c.eachDaemonLine(digests, func(line []byte, parsed raw.LogLine, identity [sha256.Size]byte, _ int) {
		switch at, there := index[identity]; {
		case there:
			logged[at].given = true
		case podLine(parsed):
			read.added = append(read.added, gatheredLine{at: parsed.Head().Time, raw: bytes.Clone(line), line: parsed,
				identity: identity})
		case restores && nativeClass(parsed) != "":
			read.added = append(read.added, gatheredLine{at: parsed.Head().Time, raw: bytes.Clone(line), line: parsed,
				identity: identity, native: true})
		default:
			read.extra.add(parsed)
		}
	}, daemon)
	if err != nil {
		return refreshRead{}, err
	}
	read.logged = logged
	if len(c.cfg.LauncherLogs) > 0 {
		if read.launcher, err = c.gatherLauncherLines(digests, launcher); err != nil {
			return refreshRead{}, err
		}
	}
	return read, nil
}

// readLogged is each line of the daemon's log a refresh holds the files it is given to, in the
// log's order, and the place of each line in it by the line's identity. It keeps what the lines
// that are no pod's start, teardown or absence name (lineFacts).
func (c *collection) readLogged(content []byte) ([]loggedLine, map[[sha256.Size]byte]int, error) {
	count := bytes.Count(content, newline)
	logged := make([]loggedLine, 0, count)
	index := make(map[[sha256.Size]byte]int, count)
	var last time.Time
	for line := range bytes.SplitSeq(content, newline) {
		if len(line) == 0 {
			continue
		}
		parsed, err := raw.ParseLogLine(line)
		if err != nil {
			return nil, nil, fmt.Errorf("collect: %s line %d of the collection before this one: %w", raw.RawLogFile,
				len(logged)+1, err)
		}
		identity, err := lineIdentity(line)
		if err != nil {
			return nil, nil, fmt.Errorf("collect: %s line %d of the collection before this one: %w", raw.RawLogFile,
				len(logged)+1, err)
		}
		held := loggedLine{raw: line, at: last}
		if parsed != nil {
			held.at, held.read = parsed.Head().Time, true
			if podLine(parsed) {
				held.pod = parsed
			} else {
				c.lines.keep(parsed)
			}
		}
		last = held.at
		if _, twice := index[identity]; !twice {
			index[identity] = len(logged)
		}
		logged = append(logged, held)
	}
	return logged, index, nil
}

// refreshedLog is what a refresh writes of what it read (refreshWrite): every line of the log where
// it stands and as its bytes stand, but a line of a pod's start, teardown or absence that no file
// given holds; and each line the files hold that the log does not and the refresh takes in
// (added), after the log's lines of its own moment and before those after it, those of one
// moment in the order the files give them. A line is one line by its identity, so a copy of it in
// another file, or with its members in another order, is that line, and its first copy is the one
// the log holds.
//
// It refuses files whose other lines are not the log's: a line of the log they lack, but a line
// the reader reads nothing of, which no file gives, and a line they hold that the log does not
// (extra). Those lines are the window's work and what the collection read Dispatch, GitHub and
// git by. It refuses as well pod lines that name an issue no other line names, or that leave
// unnamed an issue the log names: the collection read the events of each issue its lines name,
// and a refresh reads no issue again. The issues the native lines a migration restores name are
// other lines' issues here; its preflight proves the saved closure of each of them that the
// collection's first read did not name (proveClosure). It keeps what the refreshed log names
// (lineFacts).
func (c *collection) refreshedLog(read refreshRead) (refreshWrite, error) {
	var lacking namedLines
	for _, line := range read.logged {
		if !line.read || line.pod != nil || line.given {
			continue
		}
		if len(lacking.first) == namedLinesShown {
			lacking.count++
			continue
		}
		// The line parsed as it was read (readLogged), so it parses as the same line again.
		parsed, err := raw.ParseLogLine(line.raw)
		if err != nil {
			return refreshWrite{}, fmt.Errorf("collect: %s of the collection before this one: %w", raw.RawLogFile, err)
		}
		lacking.add(parsed)
	}
	if lacking.count > 0 || read.extra.count > 0 {
		var differ []string
		if lacking.count > 0 {
			differ = append(differ, fmt.Sprintf("it holds lines no file given holds, %d in all (%s)", lacking.count, lacking))
		}
		if read.extra.count > 0 {
			differ = append(differ, fmt.Sprintf("the files give lines it does not hold, %d in all (%s)", read.extra.count,
				read.extra))
		}
		return refreshWrite{}, fmt.Errorf("%s The other lines given differ from %s in %s: %s. Those lines determine the "+
			"window's work and its Dispatch, GitHub and git reads, %s",
			c.refreshOpener(), raw.RawLogFile, c.out, strings.Join(differ, "; and "), c.refreshRefused())
	}

	write := refreshWrite{digests: read.digests, launcher: read.launcher}
	for _, line := range read.added {
		if line.native {
			write.natives++
			c.lines.keep(line.line)
		} else {
			write.pods++
		}
	}
	before, after := maps.Clone(c.lines.issues), maps.Clone(c.lines.issues)
	for _, line := range read.logged {
		if line.pod == nil {
			continue
		}
		nameIssues(before, line.pod)
		if line.given {
			nameIssues(after, line.pod)
		}
	}
	for _, line := range read.added {
		if !line.native {
			nameIssues(after, line.line)
		}
	}
	if gained, lost := keysOutside(after, before), keysOutside(before, after); len(gained)+len(lost) > 0 {
		var differ []string
		if len(gained) > 0 {
			differ = append(differ, fmt.Sprintf("the files given name %s, which no line of %s names",
				strings.Join(gained, ", "), raw.RawLogFile))
		}
		if len(lost) > 0 {
			differ = append(differ, fmt.Sprintf("they name no more %s, which a line of %s names",
				strings.Join(lost, ", "), raw.RawLogFile))
		}
		return refreshWrite{}, fmt.Errorf("%s Pod lines may not change the issues named by the log: %s. The collection read "+
			"each named issue's events, and a refresh reads no issue again, %s",
			c.refreshOpener(), strings.Join(differ, "; and "), c.refreshRefused())
	}
	// The pod lines name issues alone, and the refreshed log names the issues the log and the
	// native lines a migration restores named.
	c.lines.issues = after

	added := read.added
	slices.SortStableFunc(added, func(a, b gatheredLine) int { return a.at.Compare(b.at) })
	write.content = make([]json.RawMessage, 0, len(read.logged)+len(added))
	next := 0
	for _, line := range read.logged {
		for ; next < len(added) && added[next].at.Before(line.at); next++ {
			write.content = append(write.content, added[next].raw)
		}
		if line.pod != nil && !line.given {
			write.removed++
			continue
		}
		write.content = append(write.content, line.raw)
	}
	for _, line := range added[next:] {
		write.content = append(write.content, line.raw)
	}
	return write, nil
}

// refreshRefused ends each refusal of the lines a refresh is given: the directory stands as it
// was, and the window of those lines is a new collection's, which can take the git verdicts this
// one merged rather than merge them again.
func (c *collection) refreshRefused() string {
	return fmt.Sprintf("so %s and %s stand as they were. The window of these files is a new collection: collect it "+
		"into a new directory, with --verdicts-from %s to take the git verdicts this one merged",
		raw.RawLogFile, collectMarkerFile, c.out)
}

// keysOutside is each key of a that b does not hold, sorted.
func keysOutside(a, b map[string]bool) []string {
	var outside []string
	for key := range a {
		if !b[key] {
			outside = append(outside, key)
		}
	}
	slices.Sort(outside)
	return outside
}
