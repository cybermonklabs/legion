package collect

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The four native messages an earlier parser read nothing of, which a native-evidence migration
// (Config.NativeEvidenceManifest) restores to a saved log: a person's and a session's decision on
// a tree waiting for its slot (raw.QueuedDecision), and a root's admission handed over from
// another tree or as an orphan (raw.RootHandedOver).
const (
	nativePersonDecision  = "workflow: a person's decision on a tree waiting for its slot is kept for its architect's start"
	nativeSessionDecision = "workflow: a session's decision on a tree waiting for its slot is not kept"
	nativeHandOver        = "admission hand-over"
	nativeOrphan          = "admission orphan"
)

// nativeClasses is each message a migration restores within the reach, and admissionClasses the
// two of them whose lines before the reach it counts: those stay out of the log and in the
// carried files, where the phase carry reads them as tree exits (carryPhase).
var (
	nativeClasses    = []string{nativePersonDecision, nativeSessionDecision, nativeHandOver, nativeOrphan}
	admissionClasses = []string{nativeHandOver, nativeOrphan}
)

// NativeTotal is the key of the count of the lines of every class at once, in a manifest's
// counts and in NativeMigration's.
const NativeTotal = "total"

// The discovery modes a native-evidence manifest names: a directory that holds its collection's
// first-read records (collectIssuesFile), whose closure takes their detail links beside the saved
// events, and a finished directory of an older collector that kept none, whose closure takes the
// saved events alone.
const (
	nativeJournalMode = "first_read_journal"
	nativeLegacyMode  = "legacy_finished_event_closure"
)

// nativeClass is the native message a line is, as a migration restores it: a queued decision or
// a root admission of one of the four messages exactly, and "" for every other line.
func nativeClass(line raw.LogLine) string {
	switch line.(type) {
	case raw.QueuedDecision:
		if msg := line.Head().Msg; msg == nativePersonDecision || msg == nativeSessionDecision {
			return msg
		}
	case raw.RootHandedOver:
		if msg := line.Head().Msg; msg == nativeHandOver || msg == nativeOrphan {
			return msg
		}
	}
	return ""
}

// sourceDigest is one gathered file as a migration's manifest binds it: its cleaned absolute
// path, and the sha256 of its whole bytes.
type sourceDigest struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// sourceAudit is what a migration's preflight takes of the gathered files as the one pass over
// them reads them (readManifests, eachDaemonLine, gatherLauncherLines): each file with its
// whole-file sha256, in the order the pass reads them, and, of the daemon's lines, each line
// before the reach, which preReach is handed before the carries take it, with the sha256 of its
// file, which the pass fills once the file is read whole.
type sourceAudit struct {
	files    []sourceDigest
	preReach func(line []byte, parsed raw.LogLine, source *string) error
}

// add takes one file the pass read whole, with its sha256.
func (a *sourceAudit) add(file, sum string) error {
	path, err := filepath.Abs(file)
	if err != nil {
		return fmt.Errorf("collect: read %s: %w", file, err)
	}
	a.files = append(a.files, sourceDigest{Path: path, SHA256: sum})
	return nil
}

// nativeManifest is the manifest a caller gives a native-evidence migration. It binds the
// migration to one saved collection and to every input the refresh reads, each field held to what
// the preflight reads before the collection's first write (prepareNativeMigration):
//
//   - discoveryMode: nativeJournalMode or nativeLegacyMode, the directory's own;
//   - savedRawSHA256: the sha256 of the directory's raw.json;
//   - project, from, to, before and after: the window's;
//   - sourceManifests, daemonSources and launcherSources: every --log-manifest file, every file of
//     the daemon's lines and every file of the launcher's lines the collection is given, in the
//     order it reads them, each by its cleaned absolute path with the sha256 of its whole bytes;
//   - added: every native line within the reach that the files give and log.jsonl lacks, and
//     preReachAdmissions: every admission line before the reach, each once by its identity, its
//     first copy standing for the others, with its class and the sha256 of its payload's bytes,
//     and before the reach the sha256 of the file its first copy came from; counts gives the
//     lines of each class, every class named, and "total" those of all;
//   - discoveryClosure: named, each issue the restored lines name that the collection's first read
//     did not (in the legacy mode, each issue they name), and covered, each issue a fresh read of
//     those would read, with its saved outcome.
type nativeManifest struct {
	DiscoveryMode   string           `json:"discoveryMode"`
	SavedRawSHA256  string           `json:"savedRawSHA256"`
	Project         string           `json:"project"`
	From            time.Time        `json:"from"`
	To              time.Time        `json:"to"`
	Before          *window.Duration `json:"before"`
	After           *window.Duration `json:"after"`
	SourceManifests []sourceDigest   `json:"sourceManifests"`
	DaemonSources   []sourceDigest   `json:"daemonSources"`
	LauncherSources []sourceDigest   `json:"launcherSources"`
	Added           *nativeLines     `json:"added"`
	PreReach        *nativeLines     `json:"preReachAdmissions"`
	Closure         *nativeClosure   `json:"discoveryClosure"`
}

// nativeLines is lines a migration's manifest binds: the count of each class, and each line.
type nativeLines struct {
	Counts map[string]int `json:"counts"`
	Lines  []nativeLine   `json:"lines"`
}

// nativeLine is one line a migration's manifest binds: its message, its identity (lineIdentity),
// the sha256 of its payload's bytes as the log would hold them, and, before the reach, the sha256
// of the file its first copy came from.
type nativeLine struct {
	Class         string `json:"class"`
	Identity      string `json:"identity"`
	PayloadSHA256 string `json:"payloadSHA256"`
	SourceSHA256  string `json:"sourceSHA256,omitempty"`
}

// nativeClosure is the discovery closure a migration proves: the issues its restored lines newly
// name (named), and the saved outcome of each issue a fresh read of those would read (covered).
type nativeClosure struct {
	Named   []string         `json:"named"`
	Covered []closureOutcome `json:"covered"`
}

// closureOutcome is the saved outcome of one issue of a closure: missing, an issue Dispatch
// answered it does not have, or in the legacy mode an ancestor raw.json lists as missing; no
// events, a first read that kept none; or the count of its saved events with the sha256 of their
// file.
type closureOutcome struct {
	Key          string `json:"key"`
	Missing      bool   `json:"missing,omitempty"`
	Events       int    `json:"events"`
	EventsSHA256 string `json:"eventsSHA256,omitempty"`
}

// String names the outcome.
func (o closureOutcome) String() string {
	switch {
	case o.Missing:
		return o.Key + " missing"
	case o.Events == 0:
		return o.Key + " with no events kept"
	}
	return fmt.Sprintf("%s with %d events of sha256 %s", o.Key, o.Events, o.EventsSHA256)
}

// readNativeManifest reads the manifest strictly: one JSON object of its fields and no other, with
// nothing after it, every field it requires present and of its form.
func readNativeManifest(path string) (nativeManifest, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nativeManifest{}, fmt.Errorf("collect: read the native-evidence manifest %s: %w", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	var m nativeManifest
	if err := decoder.Decode(&m); err != nil {
		return nativeManifest{}, fmt.Errorf("collect: the native-evidence manifest %s: %w", path, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nativeManifest{}, fmt.Errorf("collect: the native-evidence manifest %s holds more than one JSON value", path)
	}
	if err := m.check(); err != nil {
		return nativeManifest{}, fmt.Errorf("collect: the native-evidence manifest %s: %w", path, err)
	}
	return m, nil
}

// check refuses a manifest that lacks a field the migration binds or gives one in another form.
func (m nativeManifest) check() error {
	switch {
	case m.DiscoveryMode != nativeJournalMode && m.DiscoveryMode != nativeLegacyMode:
		return fmt.Errorf("its discoveryMode is %q; name %q for a directory that holds %s, or %q for a finished "+
			"directory of an older collector that holds none", m.DiscoveryMode, nativeJournalMode, collectIssuesFile,
			nativeLegacyMode)
	case !isSHA256(m.SavedRawSHA256):
		return fmt.Errorf("its savedRawSHA256 %q is no lower-case hex sha256", m.SavedRawSHA256)
	case m.Project == "" || m.From.IsZero() || m.To.IsZero() || m.Before == nil || m.After == nil:
		return errors.New("it lacks the project, from, to, before or after of the window")
	case m.SourceManifests == nil || m.DaemonSources == nil || m.LauncherSources == nil:
		return errors.New("it lacks sourceManifests, daemonSources or launcherSources, each the ordered inventory " +
			"of the files the collection is given, [] for none")
	case m.Added == nil || m.Added.Counts == nil || m.Added.Lines == nil ||
		m.PreReach == nil || m.PreReach.Counts == nil || m.PreReach.Lines == nil:
		return errors.New("it lacks added or preReachAdmissions, each with its counts and its lines")
	case m.Closure == nil || m.Closure.Named == nil || m.Closure.Covered == nil:
		return errors.New("it lacks discoveryClosure, with its named and its covered issues, [] for none")
	}
	for _, inventory := range [][]sourceDigest{m.SourceManifests, m.DaemonSources, m.LauncherSources} {
		for _, source := range inventory {
			if !filepath.IsAbs(source.Path) || filepath.Clean(source.Path) != source.Path || !isSHA256(source.SHA256) {
				return fmt.Errorf("the source %+v is no cleaned absolute path with a lower-case hex sha256", source)
			}
		}
	}
	for _, line := range m.Added.Lines {
		if !slices.Contains(nativeClasses, line.Class) || !isSHA256(line.Identity) || !isSHA256(line.PayloadSHA256) ||
			line.SourceSHA256 != "" {
			return fmt.Errorf("the added line %+v is no line of %q with its identity and payload sha256 alone",
				line, nativeClasses)
		}
	}
	for _, line := range m.PreReach.Lines {
		if !slices.Contains(admissionClasses, line.Class) || !isSHA256(line.Identity) || !isSHA256(line.PayloadSHA256) ||
			!isSHA256(line.SourceSHA256) {
			return fmt.Errorf("the admission before the reach %+v is no line of %q with its identity, payload sha256 "+
				"and source sha256", line, admissionClasses)
		}
	}
	for _, outcome := range m.Closure.Covered {
		if outcome.Key == "" || outcome.Events < 0 ||
			outcome.Missing && (outcome.Events != 0 || outcome.EventsSHA256 != "") ||
			!outcome.Missing && (outcome.Events == 0) != (outcome.EventsSHA256 == "") ||
			outcome.EventsSHA256 != "" && !isSHA256(outcome.EventsSHA256) {
			return fmt.Errorf("the covered outcome %+v is none of missing, no events, and a count of events with "+
				"their file's sha256", outcome)
		}
	}
	return nil
}

// isSHA256 says whether s is a sha256 as lower-case hex.
func isSHA256(s string) bool {
	return len(s) == 2*sha256.Size && strings.Trim(s, "0123456789abcdef") == ""
}

// NativeMigration is what a native-evidence migration (Config.NativeEvidenceManifest) restored,
// proved and changed.
type NativeMigration struct {
	// Mode is the discovery mode the manifest named.
	Mode string
	// Added counts the native lines within the reach the migration restored to log.jsonl, and
	// PreReach the admission lines before the reach, which stay in the carried files, each by
	// message and under NativeTotal all of them.
	Added, PreReach map[string]int
	// Named is each issue the restored lines newly name, whose saved closure the migration
	// proved, and Covered each issue of that closure.
	Named, Covered []string
	// Phases is each change the migration made of carried/phases.jsonl, by issue.
	Phases []CarriedPhaseChange
	// RejectedPhases is every recomputed candidate the carry rejected, even where no previous
	// carry file held it. These are evidence records, not additional changes to that file.
	RejectedPhases []CarriedPhaseRejection
}

// CarriedPhaseChange is one issue whose carried physical phase a migration changed: the line
// carried/phases.jsonl held before it and the one it holds after, nil where it holds none, and
// why it holds none after where it held one before.
type CarriedPhaseChange struct {
	Issue         string
	Before, After json.RawMessage
	Why           string
}

// CarriedPhaseRejection records why gathered inputs supply no carried phase of an issue.
// Candidate is the sourced physical phase the carry rejected, nil when the latest move carried
// none. It is never substituted for an absent Before in CarriedPhaseChange.
type CarriedPhaseRejection struct {
	Issue     string
	Candidate json.RawMessage
	Why       string
}

// nativeMigration is a migration whose preflight held: the refresh it writes, read once before
// the collection's first write, the phases carried/phases.jsonl held then, by issue, and what it
// tells of itself.
type nativeMigration struct {
	refresh refreshWrite
	phases  map[string]json.RawMessage
	report  NativeMigration
}

// prepareNativeMigration is the preflight of a native-evidence migration, which readEarlier runs
// before the collection's first write and before any request: it reads the manifest, the saved
// directory and every file given, and refuses the migration, writing nothing and sending nothing,
// unless the manifest binds each of them. journal says whether the directory holds
// collectIssuesFile.
//
// It holds the manifest's mode to the directory (a finished one, with first-read records or, in
// the legacy mode, with neither those nor a part of them), its savedRawSHA256 to the raw.json read
// (readFinished), its window to the collection's, the directory to every file that raw.json names
// (lackedFiles), and each inventory to the files given, first by path and then, from the one pass
// that reads them, by sha256. Then it holds the lines given to the log as a refresh does
// (refreshedLog), the native lines within the reach it restores and the admissions before the
// reach to the manifest's, and the issues those lines newly name to their saved discovery closure
// (proveClosure). The refresh that follows writes what this read (refreshLogs) and reads no
// gathered file of the daemon's or the launcher's lines again.
func (c *collection) prepareNativeMigration(journal bool) error {
	m, err := readNativeManifest(c.cfg.NativeEvidenceManifest)
	if err != nil {
		return err
	}
	legacy := m.DiscoveryMode == nativeLegacyMode
	journalPart := slices.ContainsFunc(c.earlier.parts, func(name string) bool {
		return strings.HasPrefix(name, collectIssuesFile+".")
	})
	switch {
	case c.finished == nil:
		return c.nativeRefused("the directory holds no %s of a collection that finished, whose sha256 the manifest binds",
			raw.RawManifestFile)
	case legacy && journal:
		return c.nativeRefused("it names the mode %s, and the directory holds %s, whose first-read records the mode %s "+
			"binds", nativeLegacyMode, collectIssuesFile, nativeJournalMode)
	case legacy && journalPart:
		return c.nativeRefused("it names the mode %s, and the directory holds a part of %s that a stop cut, which is "+
			"neither a whole record nor its absence", nativeLegacyMode, collectIssuesFile)
	case !legacy && !journal:
		return c.nativeRefused("it names the mode %s, and the directory holds no %s: the closure of a finished directory "+
			"of an older collector rests on its saved events alone, which the mode %s names", nativeJournalMode,
			collectIssuesFile, nativeLegacyMode)
	case !legacy && (c.discovered == nil || c.closedDispatch == nil):
		return c.nativeRefused("%s holds no first-read discovery record or no completion record of its Dispatch inputs",
			collectIssuesFile)
	case m.SavedRawSHA256 != c.finishedSHA256:
		return c.nativeRefused("it binds the %s of sha256 %s, and the directory holds one of sha256 %s",
			raw.RawManifestFile, m.SavedRawSHA256, c.finishedSHA256)
	case m.Project != c.cfg.Project || !m.From.Equal(c.cfg.From) || !m.To.Equal(c.cfg.To) ||
		time.Duration(*m.Before) != c.cfg.Before || time.Duration(*m.After) != c.cfg.After:
		return c.nativeRefused("it binds %s over [%s, %s) reaching %s before and %s after, and this collection is of %s "+
			"over [%s, %s) reaching %s before and %s after", m.Project, stamp(m.From), stamp(m.To),
			time.Duration(*m.Before), time.Duration(*m.After), c.cfg.Project, stamp(c.cfg.From), stamp(c.cfg.To),
			c.cfg.Before, c.cfg.After)
	}
	if lacked := c.lackedFiles(); len(lacked) > 0 {
		return c.nativeRefused("the directory does not hold %d of the files its %s names, each an answer the collection "+
			"saved, which the migration keeps as it stands and reads no more: %s", len(lacked), raw.RawManifestFile,
			someNames(lacked))
	}

	manifests := &sourceAudit{}
	digests, err := readManifests(c.cfg.Manifests, manifests)
	if err != nil {
		return err
	}
	if differ := inventoryDiffers(m.SourceManifests, manifests.files, true); differ != "" {
		return c.nativeRefused("its sourceManifests are not the --log-manifest files given: %s", differ)
	}
	// The paths first, which the walk of the files given lists before the hours of reading them.
	for _, given := range []struct {
		field string
		paths []string
		keep  func(string) bool
		want  []sourceDigest
	}{
		{field: "daemonSources", paths: c.cfg.Logs, want: m.DaemonSources},
		{field: "launcherSources", paths: c.cfg.LauncherLogs, keep: signalInputFile, want: m.LauncherSources},
	} {
		files, err := filesOf(given.paths, given.keep)
		if err != nil {
			return c.nativeRefused("a file the collection is given cannot be listed (%v)", err)
		}
		listed := &sourceAudit{files: make([]sourceDigest, 0, len(files))}
		for _, file := range files {
			if err := listed.add(file, ""); err != nil {
				return err
			}
		}
		if differ := inventoryDiffers(given.want, listed.files, false); differ != "" {
			return c.nativeRefused("its %s are not the files the collection is given: %s", given.field, differ)
		}
	}

	census := &admissionCensus{seen: map[[sha256.Size]byte]bool{}}
	daemon, launcher := &sourceAudit{preReach: census.keep}, &sourceAudit{}
	read, err := c.gatherRefresh(digests, daemon, launcher)
	if err != nil {
		return err
	}
	if differ := inventoryDiffers(m.DaemonSources, daemon.files, true); differ != "" {
		return c.nativeRefused("its daemonSources are not the files read: %s", differ)
	}
	if differ := inventoryDiffers(m.LauncherSources, launcher.files, true); differ != "" {
		return c.nativeRefused("its launcherSources are not the files read: %s", differ)
	}
	write, err := c.refreshedLog(read)
	if err != nil {
		return err
	}

	var added []nativeLine
	named := map[string]bool{}
	for _, line := range read.added {
		if !line.native {
			continue
		}
		added = append(added, nativeLineOf(nativeClass(line.line), line.identity, line.raw))
		nameIssues(named, line.line)
	}
	addedCounts := classCounts(added, nativeClasses)
	if differ := linesDiffer(m.Added, added, addedCounts); differ != "" {
		return c.nativeRefused("its added lines are not the native lines within the reach that the files give and %s "+
			"lacks: %s", raw.RawLogFile, differ)
	}
	preReach := census.resolved()
	preReachCounts := classCounts(preReach, admissionClasses)
	if differ := linesDiffer(m.PreReach, preReach, preReachCounts); differ != "" {
		return c.nativeRefused("its preReachAdmissions are not the admission lines before the reach that the files "+
			"give: %s", differ)
	}
	closure, err := c.proveClosure(legacy, named)
	if err != nil {
		return c.nativeRefused("the saved directory does not prove the discovery closure of the issues the restored "+
			"lines name: %v", err)
	}
	if differ := closureDiffers(m.Closure, closure); differ != "" {
		return c.nativeRefused("its discoveryClosure is not the saved closure: %s", differ)
	}

	phases := map[string]json.RawMessage{}
	content, _, err := c.held(raw.RawCarriedPhasesFile)
	if err != nil {
		return err
	}
	for _, line := range linesOf(content) {
		_, phase, err := raw.ParseCarriedPhaseLine(line)
		if err != nil {
			return fmt.Errorf("collect: %s of the collection before this one: %w", raw.RawCarriedPhasesFile, err)
		}
		phases[phase.Issue] = line
	}
	covered := make([]string, 0, len(closure.Covered))
	for _, outcome := range closure.Covered {
		covered = append(covered, outcome.Key)
	}
	c.native = &nativeMigration{
		refresh: write,
		phases:  phases,
		report: NativeMigration{Mode: m.DiscoveryMode, Added: addedCounts, PreReach: preReachCounts,
			Named: closure.Named, Covered: covered},
	}
	return nil
}

// nativeRefused is the refusal of a migration whose manifest does not bind what its preflight
// read, which comes before the collection's first write and before any request.
func (c *collection) nativeRefused(format string, args ...any) error {
	return fmt.Errorf("collect: the native-evidence manifest %s does not bind the collection in %s: %s. The migration "+
		"wrote nothing and sent no request, so the directory stands as it was", c.cfg.NativeEvidenceManifest, c.in(),
		fmt.Sprintf(format, args...))
}

// lackedFiles is each file the finished directory's raw.json names that the directory does not
// hold, sorted. A migration, and a resume that keeps every saved answer (keepsAnswers), keep every
// answer the collection saved as it stands, so either would otherwise read such an answer again or
// leave the window without it.
func (c *collection) lackedFiles() []string {
	var lacked []string
	for _, name := range sortedKeys(c.finished.Files) {
		if !c.takes(name) {
			lacked = append(lacked, name)
		}
	}
	return lacked
}

// someNames names the first few of names, which name the case, and how many more there are,
// which says how far it reaches.
func someNames(names []string) string {
	const shown = 5
	listed := strings.Join(names[:min(len(names), shown)], ", ")
	if len(names) > shown {
		listed += fmt.Sprintf(", and %d more", len(names)-shown)
	}
	return listed
}

// inventoryDiffers is the first difference of an inventory the manifest gives from the files the
// collection is given or read (got), by path in order and, where digests says so, by sha256; ""
// where they are one.
func inventoryDiffers(want, got []sourceDigest, digests bool) string {
	for i := range max(len(want), len(got)) {
		switch {
		case i >= len(got):
			return fmt.Sprintf("it lists %s at %d, past the %d files given", want[i].Path, i+1, len(got))
		case i >= len(want):
			return fmt.Sprintf("the collection is given %s at %d, past the %d files it lists", got[i].Path, i+1, len(want))
		case want[i].Path != got[i].Path:
			return fmt.Sprintf("it lists %s at %d, where the collection is given %s", want[i].Path, i+1, got[i].Path)
		case digests && want[i].SHA256 != got[i].SHA256:
			return fmt.Sprintf("it gives %s the sha256 %s, and the file read has %s", want[i].Path, want[i].SHA256,
				got[i].SHA256)
		}
	}
	return ""
}

// admissionCensus is each admission line before the reach in the files given (admissionClasses),
// once by its identity, the first copy standing for every other, as the phase carry reads them
// (carryPhase): those lines stay out of the log, and the migration binds them to its manifest
// with the file of each first copy.
type admissionCensus struct {
	seen    map[[sha256.Size]byte]bool
	lines   []nativeLine
	sources []*string
}

// keep takes one line before the reach where it is an admission line (sourceAudit.preReach).
func (a *admissionCensus) keep(line []byte, parsed raw.LogLine, source *string) error {
	class := nativeClass(parsed)
	if !slices.Contains(admissionClasses, class) {
		return nil
	}
	identity, err := lineIdentity(line)
	if err != nil {
		return err
	}
	if a.seen[identity] {
		return nil
	}
	a.seen[identity] = true
	a.lines = append(a.lines, nativeLineOf(class, identity, line))
	a.sources = append(a.sources, source)
	return nil
}

// nativeLineOf is the line of class with identity whose payload's bytes are payload, as a
// migration's manifest binds it, with no source yet.
func nativeLineOf(class string, identity [sha256.Size]byte, payload []byte) nativeLine {
	sum := sha256.Sum256(payload)
	return nativeLine{Class: class, Identity: hex.EncodeToString(identity[:]), PayloadSHA256: hex.EncodeToString(sum[:])}
}

// resolved is the census once every file is read whole, each line with its source's sha256.
func (a *admissionCensus) resolved() []nativeLine {
	for i, source := range a.sources {
		a.lines[i].SourceSHA256 = *source
	}
	return a.lines
}

// classCounts is how many of lines are of each class, every class named, and "total" all of them.
func classCounts(lines []nativeLine, classes []string) map[string]int {
	counts := make(map[string]int, len(classes)+1)
	for _, class := range classes {
		counts[class] = 0
	}
	for _, line := range lines {
		counts[line.Class]++
	}
	counts[NativeTotal] = len(lines)
	return counts
}

// linesDiffer is the first difference of the lines a manifest gives from those the files give
// (got, counted as counts): their counts, then each line by its identity; "" where they are one.
func linesDiffer(want *nativeLines, got []nativeLine, counts map[string]int) string {
	if !maps.Equal(want.Counts, counts) {
		return fmt.Sprintf("it counts %v, and the files give %v", want.Counts, counts)
	}
	listed := make(map[string]nativeLine, len(want.Lines))
	for _, line := range want.Lines {
		if _, twice := listed[line.Identity]; twice {
			return fmt.Sprintf("it lists the identity %s twice", line.Identity)
		}
		listed[line.Identity] = line
	}
	for _, line := range got {
		held, ok := listed[line.Identity]
		switch {
		case !ok:
			return fmt.Sprintf("the files give %q of the identity %s, which it does not list", line.Class, line.Identity)
		case held != line:
			return fmt.Sprintf("it lists %+v, and the files give %+v", held, line)
		}
		delete(listed, line.Identity)
	}
	if len(listed) > 0 {
		return fmt.Sprintf("it lists %+v, which the files do not give", listed[sortedKeys(listed)[0]])
	}
	return ""
}

// savedClosure resolves the issues of a migration's closure from what the finished directory
// saved alone, and sends no request. In the journal mode an issue resolves by its first-read
// record (keptIssues): its detail links seed its facts, beside its saved events where it kept
// any, as reuseIssue derives them, and a recorded Missing or no-events outcome stands as it was
// read. In the legacy mode it resolves by its saved events alone, and an ancestor, and nothing
// else, may resolve by raw.json's missingAncestors instead. Each issue it cannot resolve is kept
// as unresolved, which refuses the migration.
type savedClosure struct {
	c          *collection
	legacy     bool
	facts      map[string]*issueFacts
	gone       map[string]bool
	outcomes   map[string]closureOutcome
	unresolved map[string]bool
}

// walk is the saved closure as a walk of Dispatch's links (issueWalk). ancestor says whether the
// issues it reads are ancestors, the one role a legacy directory's missing ancestors resolve.
func (s *savedClosure) walk(ancestor bool) issueWalk {
	return issueWalk{
		held: func(key string) (*issueFacts, bool) {
			facts, held := s.facts[key]
			return facts, held
		},
		missing: func() []string { return sortedKeys(s.gone) },
		read:    func(keys []string) error { return s.resolve(keys, ancestor) },
	}
}

// resolve resolves each of keys from what the directory saved (savedClosure).
func (s *savedClosure) resolve(keys []string, ancestor bool) error {
	for _, key := range keys {
		if _, done := s.outcomes[key]; done || s.unresolved[key] {
			continue
		}
		name := rawPath(raw.RawEventsDir, key+".jsonl")
		_, saved := s.c.finished.Files[name]
		// A legacy directory holds no first-read record, so its read is the empty one, which
		// seeds no link.
		read, recorded := s.c.keptIssues[key]
		switch {
		case s.legacy && !saved && ancestor && slices.Contains(s.c.finished.MissingAncestors, key):
			s.gone[key] = true
			s.outcomes[key] = closureOutcome{Key: key, Missing: true}
			continue
		case s.legacy && !saved, !s.legacy && !recorded:
			s.unresolved[key] = true
			continue
		case s.legacy:
			// Its saved events alone link it.
		case (read.Missing || read.Events == 0) && saved:
			return fmt.Errorf("%s records %s with no events kept, and %s names its events file %s", collectIssuesFile,
				key, raw.RawManifestFile, name)
		case read.Missing:
			s.gone[key] = true
			s.outcomes[key] = closureOutcome{Key: key, Missing: true}
			continue
		case read.Events == 0:
			// A first read that kept no events is held by its detail links alone, as readIssue
			// holds it: those links are the closure's too.
			facts, err := savedIssueFacts(key, read, nil, nil)
			if err != nil {
				return err
			}
			s.facts[key] = facts
			s.outcomes[key] = closureOutcome{Key: key}
			continue
		case !saved:
			return fmt.Errorf("%s records %d events of %s, and %s names no events file of it", collectIssuesFile,
				read.Events, key, raw.RawManifestFile)
		}
		outcome, facts, err := s.savedEvents(key, name, read)
		if err != nil {
			return err
		}
		s.facts[key], s.outcomes[key] = facts, outcome
	}
	return nil
}

// savedEvents verifies the saved events of one issue as a fresh read keeps them, and derives its
// facts from them (savedIssueFacts): a whole file raw.json names, whose bytes match the sha256
// it gives (heldDispatch) and end at a line's end, each line an event of the issue in rising seq
// before the inputs' end, and, in the journal mode, as many as its first-read record counts. The
// file's being there alone proves nothing.
func (s *savedClosure) savedEvents(key, name string, read issueRead) (closureOutcome, *issueFacts, error) {
	content, sum, held, err := s.c.heldDispatch(name)
	if err != nil {
		return closureOutcome{}, nil, err
	}
	if !held {
		return closureOutcome{}, nil, fmt.Errorf("the directory holds no whole %s, which %s names", name,
			raw.RawManifestFile)
	}
	if !bytes.HasSuffix(content, newline) {
		return closureOutcome{}, nil, fmt.Errorf("%s does not end at a line's end", name)
	}
	count, seq := 0, int64(0)
	facts, err := savedIssueFacts(key, read, content, func(event raw.DispatchEvent) error {
		switch {
		case event.Key != key:
			return fmt.Errorf("%s holds an event of %s", name, event.Key)
		case event.Seq <= seq:
			return fmt.Errorf("%s holds the event %d after the event %d", name, event.Seq, seq)
		case !event.At.Before(s.c.end):
			return fmt.Errorf("%s holds an event at %s, at or past the inputs' end %s", name, stamp(event.At),
				stamp(s.c.end))
		}
		count, seq = count+1, event.Seq
		return nil
	})
	if err != nil {
		return closureOutcome{}, nil, err
	}
	if !s.legacy && count != read.Events {
		return closureOutcome{}, nil, fmt.Errorf("%s holds %d events of %s, and %s records %d", name, count, key,
			collectIssuesFile, read.Events)
	}
	return closureOutcome{Key: key, Events: count, EventsSHA256: hex.EncodeToString(sum[:])}, facts, nil
}

// proveClosure proves from the saved directory alone the discovery closure a fresh read would
// make of the issues the restored lines name (named): the walk readDispatch makes (issueWalk) of
// each such issue the collection's first read did not name (discovered.Lines), or in the legacy
// mode, whose first read named none, of each such issue; of its one hop of blockers and
// children; and of the parent chain of each of those up to raw.AncestorLevels. Every issue of the
// closure needs its saved outcome (savedClosure): the error names each that has none, or the
// first whose saved events do not hold.
func (c *collection) proveClosure(legacy bool, named map[string]bool) (nativeClosure, error) {
	lines := map[string]bool{}
	if !legacy {
		lines = keySet(c.discovered.Lines)
	}
	seeds := []string{}
	for _, key := range sortedKeys(named) {
		if !lines[key] {
			seeds = append(seeds, key)
		}
	}
	s := &savedClosure{c: c, legacy: legacy, facts: map[string]*issueFacts{}, gone: map[string]bool{},
		outcomes: map[string]closureOutcome{}, unresolved: map[string]bool{}}
	if err := s.resolve(seeds, false); err != nil {
		return nativeClosure{}, err
	}
	related, err := s.walk(false).related(seeds)
	if err != nil {
		return nativeClosure{}, err
	}
	if _, err := s.walk(true).ancestors(slices.Concat(seeds, related)); err != nil {
		return nativeClosure{}, err
	}
	if len(s.unresolved) > 0 {
		saved := "first-read record and no recorded Missing outcome"
		if legacy {
			saved = "events file that raw.json names and, for an ancestor, no entry of its missingAncestors"
		}
		return nativeClosure{}, fmt.Errorf("the directory holds no %s of %s", saved,
			strings.Join(sortedKeys(s.unresolved), ", "))
	}
	closure := nativeClosure{Named: seeds, Covered: []closureOutcome{}}
	for _, key := range sortedKeys(s.outcomes) {
		closure.Covered = append(closure.Covered, s.outcomes[key])
	}
	return closure, nil
}

// closureDiffers is the first difference of the closure a manifest gives from the one the saved
// directory proves; "" where they are one.
func closureDiffers(want *nativeClosure, got nativeClosure) string {
	if named := slices.Sorted(slices.Values(want.Named)); !slices.Equal(named, got.Named) {
		return fmt.Sprintf("it names %v as newly named, and the restored lines newly name %v", want.Named, got.Named)
	}
	listed := make(map[string]closureOutcome, len(want.Covered))
	for _, outcome := range want.Covered {
		if _, twice := listed[outcome.Key]; twice {
			return fmt.Sprintf("it covers %s twice", outcome.Key)
		}
		listed[outcome.Key] = outcome
	}
	for _, outcome := range got.Covered {
		held, ok := listed[outcome.Key]
		switch {
		case !ok:
			return fmt.Sprintf("the saved closure covers %s, which it does not", outcome)
		case held != outcome:
			return fmt.Sprintf("it covers %s, and the directory saved %s", held, outcome)
		}
		delete(listed, outcome.Key)
	}
	if len(listed) > 0 {
		return fmt.Sprintf("it covers %s, which the saved closure does not", listed[sortedKeys(listed)[0]])
	}
	return ""
}

// tellRestored tells on w what the migration restored and proved, once the log is written.
func (n *nativeMigration) tellRestored(w io.Writer) {
	r := n.report
	fmt.Fprintf(w, "collect: the native-evidence migration (%s) restored %d native lines to %s (%s), proved from the "+
		"saved directory the discovery closure of %d newly named issues over %d issues, and counted %d admission lines "+
		"before the reach (%s), which stay in the carried files\n",
		r.Mode, r.Added[NativeTotal], raw.RawLogFile, countsText(r.Added, nativeClasses), len(r.Named), len(r.Covered),
		r.PreReach[NativeTotal], countsText(r.PreReach, admissionClasses))
	if r.Mode == nativeLegacyMode {
		fmt.Fprintln(w, "collect: this finished directory of an older collector holds no first-read records, so its "+
			"closure rests on its saved events alone: detail links newer than the events' cutoff, and the issues "+
			"beside its missing ancestors that Dispatch did not have or that kept no events, were never recorded and "+
			"are not claimed")
	}
}

// countsText names counts by class, in the order classes gives.
func countsText(counts map[string]int, classes []string) string {
	named := make([]string, 0, len(classes))
	for _, class := range classes {
		named = append(named, fmt.Sprintf("%d %q", counts[class], class))
	}
	return strings.Join(named, ", ")
}

// tellPhases reports every rejected candidate, including those no previous carry held, separately
// from the changes to carried/phases.jsonl. Only actual before/after differences count as changes.
func (n *nativeMigration) tellPhases(w io.Writer, carried map[string]json.RawMessage, dropped map[string]CarriedPhaseRejection) {
	for _, issue := range sortedKeys(dropped) {
		rejected := dropped[issue]
		n.report.RejectedPhases = append(n.report.RejectedPhases, rejected)
		if rejected.Candidate == nil {
			fmt.Fprintf(w, "collect: the gathered inputs carry no physical phase of %s, %s\n", issue, rejected.Why)
		} else {
			fmt.Fprintf(w, "collect: the gathered phase candidate %s of %s was not carried, %s\n",
				rejected.Candidate, issue, rejected.Why)
		}
	}
	issues := map[string]bool{}
	for issue := range n.phases {
		issues[issue] = true
	}
	for issue := range carried {
		issues[issue] = true
	}
	unchanged := 0
	for _, issue := range sortedKeys(issues) {
		before, after := n.phases[issue], carried[issue]
		switch {
		case bytes.Equal(before, after):
			unchanged++
			continue
		case after == nil:
			why := dropped[issue].Why
			if why == "" {
				why = "the files given hold no physical phase of it before the reach"
			}
			n.report.Phases = append(n.report.Phases, CarriedPhaseChange{Issue: issue, Before: before, Why: why})
			fmt.Fprintf(w, "collect: %s no longer carries the phase %s of %s, %s\n", raw.RawCarriedPhasesFile, before,
				issue, why)
		case before == nil:
			n.report.Phases = append(n.report.Phases, CarriedPhaseChange{Issue: issue, After: after})
			fmt.Fprintf(w, "collect: %s carries the phase %s of %s, which it did not hold\n", raw.RawCarriedPhasesFile,
				after, issue)
		default:
			n.report.Phases = append(n.report.Phases, CarriedPhaseChange{Issue: issue, Before: before, After: after})
			fmt.Fprintf(w, "collect: %s carries the phase %s of %s in place of %s\n", raw.RawCarriedPhasesFile, after,
				issue, before)
		}
	}
	fmt.Fprintf(w, "collect: the migration changed %d carried phases of %s and left %d as they stood\n",
		len(n.report.Phases), raw.RawCarriedPhasesFile, unchanged)
}
