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

// gatheredPod is a line of a pod's start, teardown or absence that the files given to a refresh
// hold and its log does not: its moment, its bytes as the file it came from holds them, and the
// line it reads as.
type gatheredPod struct {
	at   time.Time
	raw  json.RawMessage
	line raw.LogLine
}

// namedLinesShown is how many lines of one kind a refusal of a refresh names; it counts the
// others.
const namedLinesShown = 3

// refreshCorrects opens each refusal of the lines a refresh is given: what a refresh corrects, and
// what it leaves to the separate carried files.
const refreshCorrects = "collect: --refresh-logs corrects pod starts and ends alone within the log reach. " +
	"Pre-reach gates, slots and generation-fenced physical phases are carried separately; git wants are collected again."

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
// manifests given now, and holds the daemon's lines to the log the directory holds
// (refreshedLog). Then it writes that log with the lines of a pod's start, teardown or absence the
// files give in place of its own, the launcher's lines the files give, and the marker, which names
// the files given now. It writes none of them before every file of the daemon's and the launcher's
// lines given is read whole and its lines are held to the log, so a refresh it refuses for those
// lines leaves the log and the marker as they were. The provider's record is read after them, as
// any resume reads it.
func (c *collection) refreshLogs() error {
	digests, err := readManifests(c.cfg.Manifests)
	if err != nil {
		return err
	}
	held, _, err := c.held(raw.RawLogFile)
	if err != nil {
		return err
	}
	logged, index, err := c.readLogged(held)
	if err != nil {
		return err
	}
	var added []gatheredPod
	var extra namedLines
	err = c.eachDaemonLine(digests, func(line []byte, parsed raw.LogLine, identity [sha256.Size]byte) {
		switch at, there := index[identity]; {
		case there:
			logged[at].given = true
		case podLine(parsed):
			added = append(added, gatheredPod{at: parsed.Head().Time, raw: bytes.Clone(line), line: parsed})
		default:
			extra.add(parsed)
		}
	})
	if err != nil {
		return err
	}
	var launcher []json.RawMessage
	if len(c.cfg.LauncherLogs) > 0 {
		if launcher, err = c.gatherLauncherLines(digests); err != nil {
			return err
		}
	}
	content, removed, err := c.refreshedLog(logged, added, extra)
	if err != nil {
		return err
	}
	c.counts.LogLines = len(content)
	if err := c.putLines(raw.RawLogFile, content, true); err != nil {
		return err
	}
	if len(c.cfg.LauncherLogs) > 0 {
		c.counts.LauncherLines = len(launcher)
		if err := c.putLines(raw.RawLauncherFile, launcher, true); err != nil {
			return err
		}
	}
	if err := c.writeMarker(); err != nil {
		return err
	}
	fmt.Fprintf(c.stderr(), "collect: the refresh took %d lines of an issue pod's start, teardown or absence into "+
		"%s and %d out of it, kept its other %d lines as they stood, and wrote %s naming the files given now\n",
		len(added), raw.RawLogFile, removed, len(content)-len(added), collectMarkerFile)
	return c.readProvider(digests)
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

// refreshedLog is the daemon's log a refresh writes, and how many lines of the log it took out:
// every line of the log where it stands and as its bytes stand, but a line of a pod's start,
// teardown or absence that no file given holds; and each such line the files hold that the log
// does not (added), after the log's lines of its own moment and before those after it. A line is
// one line by its identity, so a copy of it in another file, or with its members in another order,
// is that line.
//
// It refuses files whose other lines are not the log's: a line of the log they lack, but a line
// the reader reads nothing of, which no file gives, and a line they hold that the log does not
// (extra). Those lines are the window's work and what the collection read Dispatch, GitHub and
// git by. It refuses as well pod lines that name an issue no other line names, or that leave
// unnamed an issue the log names: the collection read the events of each issue its lines name,
// and a refresh reads no issue again. It keeps what the refreshed log names (lineFacts).
func (c *collection) refreshedLog(logged []loggedLine, added []gatheredPod, extra namedLines) (
	[]json.RawMessage, int, error,
) {
	var lacking namedLines
	for _, line := range logged {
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
			return nil, 0, fmt.Errorf("collect: %s of the collection before this one: %w", raw.RawLogFile, err)
		}
		lacking.add(parsed)
	}
	if lacking.count > 0 || extra.count > 0 {
		var differ []string
		if lacking.count > 0 {
			differ = append(differ, fmt.Sprintf("it holds lines no file given holds, %d in all (%s)", lacking.count, lacking))
		}
		if extra.count > 0 {
			differ = append(differ, fmt.Sprintf("the files give lines it does not hold, %d in all (%s)", extra.count, extra))
		}
		return nil, 0, fmt.Errorf("%s The other lines given differ from %s in %s: %s. Those lines determine the "+
			"window's work and its Dispatch, GitHub and git reads, %s",
			refreshCorrects, raw.RawLogFile, c.out, strings.Join(differ, "; and "), c.refreshRefused())
	}

	before, after := maps.Clone(c.lines.issues), maps.Clone(c.lines.issues)
	for _, line := range logged {
		if line.pod == nil {
			continue
		}
		nameIssues(before, line.pod)
		if line.given {
			nameIssues(after, line.pod)
		}
	}
	for _, line := range added {
		nameIssues(after, line.line)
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
		return nil, 0, fmt.Errorf("%s Pod lines may not change the issues named by the log: %s. The collection read "+
			"each named issue's events, and a refresh reads no issue again, %s",
			refreshCorrects, strings.Join(differ, "; and "), c.refreshRefused())
	}
	// The pod lines name issues alone, and the refreshed log names the issues the log named.
	c.lines.issues = after

	slices.SortStableFunc(added, func(a, b gatheredPod) int { return a.at.Compare(b.at) })
	content := make([]json.RawMessage, 0, len(logged)+len(added))
	next, removed := 0, 0
	for _, line := range logged {
		for ; next < len(added) && added[next].at.Before(line.at); next++ {
			content = append(content, added[next].raw)
		}
		if line.pod != nil && !line.given {
			removed++
			continue
		}
		content = append(content, line.raw)
	}
	for _, line := range added[next:] {
		content = append(content, line.raw)
	}
	return content, removed, nil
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
