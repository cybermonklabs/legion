package collect

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// collectIssuesFile keeps discovery and detail answers, including links newer than the events'
// cutoff. It is the collector's record, not a window input, and stays after completion.
const collectIssuesFile = "collect-issues.jsonl"

// issueRead is the detail answer's discovery links and the outcome of its events read. Missing
// and zero kept events leave no events file, so the record also retains those summary counts.
type issueRead struct {
	Key       string   `json:"key"`
	Parent    string   `json:"parent,omitempty"`
	BlockedBy []string `json:"blocked_by,omitempty"`
	Missing   bool     `json:"missing,omitempty"`
	Events    int      `json:"events"`
}

// issueDiscovery is the first listing's and project log's seed set, with the log's issue keys.
// Saving it before reading issues keeps a later listing from changing an interrupted walk.
type issueDiscovery struct {
	Lines    []string `json:"lines"`
	Listed   []string `json:"listed"`
	Logged   []string `json:"logged"`
	Settings bool     `json:"settings"`
}

// dispatchClosure marks a completed Dispatch phase, even if GitHub or git later stops. Its
// records then enumerate the whole discovered set, so a refresh needs no discovery requests.
type dispatchClosure struct {
	MissingAncestors []string `json:"missingAncestors,omitempty"`
	Settings         bool     `json:"settings"`
}

type issueRecord struct {
	Discovery *issueDiscovery  `json:"discovery,omitempty"`
	Issue     *issueRead       `json:"issue,omitempty"`
	Complete  *dispatchClosure `json:"complete,omitempty"`
}

// readIssueReads takes whole records in order. A stop can cut only the final line, as with the
// walk's record. It returns the whole prefix for truncation only after reuse has been accepted:
// a refused legacy resume must change no existing file, including records and part files.
func (c *collection) readIssueReads() (int64, bool, error) {
	file, err := os.Open(filepath.Join(c.in(), collectIssuesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("collect: read %s: %w", collectIssuesFile, err)
	}
	defer file.Close()
	c.keptIssues = map[string]issueRead{}
	var whole int64
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64<<10), rawLineLimit)
	lines.Split(endedLines)
	for lines.Scan() {
		var record issueRecord
		if err := json.Unmarshal(lines.Bytes(), &record); err != nil {
			return 0, false, fmt.Errorf("collect: %s holds an invalid record after byte %d: %w", collectIssuesFile, whole, err)
		}
		switch {
		case record.Discovery != nil && record.Issue == nil && record.Complete == nil:
			c.discovered, c.closedDispatch = record.Discovery, nil
		case record.Issue != nil && record.Discovery == nil && record.Complete == nil &&
			record.Issue.Key != "" && record.Issue.Events >= 0:
			c.keptIssues[record.Issue.Key] = *record.Issue
			c.closedDispatch = nil
		case record.Complete != nil && record.Discovery == nil && record.Issue == nil:
			c.closedDispatch = record.Complete
		default:
			return 0, false, fmt.Errorf("collect: %s holds an invalid record after byte %d", collectIssuesFile, whole)
		}
		whole += int64(len(lines.Bytes())) + 1
	}
	if err := lines.Err(); err != nil {
		return 0, false, fmt.Errorf("collect: read %s: %w", collectIssuesFile, err)
	}
	return whole, true, nil
}

// keepIssueRead records links before the events file is renamed into place: a reusable events
// file can never outlive its discovery links. Concurrent appends share the collection's lock.
func (c *collection) keepIssueRead(read issueRead) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.keepIssueRecord(issueRecord{Issue: &read}); err != nil {
		return err
	}
	if c.keptIssues == nil {
		c.keptIssues = map[string]issueRead{}
	}
	c.keptIssues[read.Key] = read
	return nil
}

// keepIssueRecord is called under the lock when issue readers can append concurrently.
func (c *collection) keepIssueRecord(record issueRecord) error {
	if c.out == "" {
		return nil
	}
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return c.keepRecord(collectIssuesFile, append(line, '\n'))
}

func (c *collection) keptIssue(key string) (issueRead, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	read, held := c.keptIssues[key]
	return read, held
}

// finishIssueReads leaves one record per issue, in key order, then a completion record. The
// part-and-rename rule preserves the append log if this replacement stops and makes completed
// records identical for uninterrupted and resumed collections despite concurrent issue reads.
// A refresh, and a resume that keeps every saved answer (keepsAnswers), read no issue and leave
// the records as they stand.
func (c *collection) finishIssueReads() error {
	if c.out == "" || c.discovered == nil || c.cfg.RefreshLogs || c.keepsAnswers() {
		return nil
	}
	file, err := os.CreateTemp(c.out, collectIssuesFile+".*"+partSuffix)
	if err != nil {
		return err
	}
	gone := c.goneKeys()
	out := bufio.NewWriter(file)
	encode := json.NewEncoder(out)
	err = encode.Encode(issueRecord{Discovery: c.discovered})
	for _, key := range sortedKeys(c.keptIssues) {
		if err != nil {
			break
		}
		if _, held := c.issues[key]; !held && !gone[key] {
			continue
		}
		read := c.keptIssues[key]
		err = encode.Encode(issueRecord{Issue: &read})
	}
	if err == nil {
		err = encode.Encode(issueRecord{Complete: &dispatchClosure{
			MissingAncestors: c.ancestors, Settings: c.discovered.Settings,
		}})
	}
	if err == nil {
		err = out.Flush()
	}
	if err == nil {
		err = file.Chmod(0o644)
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(file.Name(), filepath.Join(c.out, collectIssuesFile))
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return fmt.Errorf("collect: write %s: %w", collectIssuesFile, err)
	}
	return nil
}

// checkDispatchReuse runs before logs, records, parts or remote requests can change. A valid
// completion manifest proves the input set even when original detail links were never saved.
func (c *collection) checkDispatchReuse() error {
	if c.finished != nil {
		if c.finished.Project != c.cfg.Project || !c.finished.From.Equal(c.cfg.From) || !c.finished.To.Equal(c.cfg.To) ||
			int64(c.finished.Before) != int64(c.cfg.Before) || int64(c.finished.After) != int64(c.cfg.After) {
			return fmt.Errorf("collect: %s is the completion manifest of another window", raw.RawManifestFile)
		}
		for _, name := range sortedKeys(c.earlier.present) {
			if _, events := eventFileKey(name); events {
				if _, named := c.finished.Files[name]; !named {
					return fmt.Errorf("collect: %s is not in the finished directory's %s.Files", name, raw.RawManifestFile)
				}
			}
		}
		if c.cfg.RefreshLogs {
			for name := range c.finished.Files {
				if (strings.HasPrefix(name, raw.RawEventsDir+"/") || name == raw.RawSettingsFile) && !c.takes(name) {
					return fmt.Errorf("collect: --refresh-logs needs the finished directory's whole %s; resume without "+
						"--refresh-logs first", name)
				}
			}
		}
		return nil
	}
	for _, name := range sortedKeys(c.earlier.takes) {
		if key, events := eventFileKey(name); events {
			if _, held := c.keptIssues[key]; c.discovered == nil || !held {
				return fmt.Errorf("collect: cannot resume %s exactly: %s holds no first-read discovery and parent/blocked_by "+
					"links for %s, and no valid %s records the completed input set. Its events omit links changed after "+
					"the window cutoff. Keep this directory for build, or collect into a separate new directory",
					c.in(), collectIssuesFile, key, raw.RawManifestFile)
			}
		}
	}
	if c.cfg.RefreshLogs {
		if c.closedDispatch == nil {
			return fmt.Errorf("collect: --refresh-logs needs a completed Dispatch input set in %s; %s has no completion "+
				"record and no valid %s is present. Resume without --refresh-logs first", c.in(), collectIssuesFile, raw.RawManifestFile)
		}
		for _, key := range sortedKeys(c.keptIssues) {
			if c.keptIssues[key].Events > 0 && !c.takes(rawPath(raw.RawEventsDir, key+".jsonl")) {
				return fmt.Errorf("collect: --refresh-logs needs the whole events of %s; resume without --refresh-logs first", key)
			}
		}
		if c.closedDispatch.Settings && !c.takes(raw.RawSettingsFile) {
			return fmt.Errorf("collect: --refresh-logs needs whole %s; resume without --refresh-logs first", raw.RawSettingsFile)
		}
	}
	return nil
}

func eventFileKey(name string) (string, bool) {
	key, events := strings.CutPrefix(name, raw.RawEventsDir+"/")
	if !events {
		return "", false
	}
	return strings.CutSuffix(key, ".jsonl")
}

// reuseDispatch checks completed inputs against their manifest before claiming them, hashing
// once as reuse does. Discovery records are deliberately not substituted for this inventory.
func (c *collection) reuseDispatch(name string) ([]byte, bool, error) {
	content, sum, held, err := c.heldDispatch(name)
	if err != nil || !held {
		return nil, held, err
	}
	return content, true, c.took(name, sum[:])
}

// heldDispatch is reuseDispatch without the claim: the content of a completed Dispatch input and
// its sha256, checked against the finished directory's manifest where it holds one. A
// native-evidence migration's preflight verifies saved events this way, before the restore
// that follows it claims them (took claims a file once).
func (c *collection) heldDispatch(name string) ([]byte, [sha256.Size]byte, bool, error) {
	content, held, err := c.held(name)
	if err != nil || !held {
		return nil, [sha256.Size]byte{}, held, err
	}
	sum := sha256.Sum256(content)
	if c.finished != nil && hex.EncodeToString(sum[:]) != c.finished.Files[name] {
		return nil, sum, false, fmt.Errorf("collect: %s does not match the sha256 in %s", name, raw.RawManifestFile)
	}
	return content, sum, true, nil
}

// reuseIssue derives all event facts again and seeds them with the original detail links. A
// finished legacy directory needs no lost links: restoreDispatch takes its already-known set.
func (c *collection) reuseIssue(key string, read issueRead) error {
	content, _, err := c.reuseDispatch(rawPath(raw.RawEventsDir, key+".jsonl"))
	if err != nil {
		return err
	}
	facts, err := savedIssueFacts(key, read, content, nil)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.issues[key] = facts
	c.mu.Unlock()
	return nil
}

// savedIssueFacts is what readIssue derives of one issue from its detail and its events, taken
// from what a collection saved of them: the first-read record's parent and blockers, then the
// facts of each saved event (issueFacts.keep), the children its payloads name among them. A
// record of a directory that kept none (a finished legacy one) seeds nothing, and the events
// alone give the links. each, where set, is handed each event before its facts are kept, and
// its error ends the reading.
func savedIssueFacts(key string, read issueRead, content []byte, each func(raw.DispatchEvent) error) (*issueFacts, error) {
	facts := &issueFacts{related: slices.Clone(read.BlockedBy)}
	if read.Parent != "" {
		facts.parents = append(facts.parents, read.Parent)
	}
	for _, element := range linesOf(content) {
		event, err := raw.ParseDispatchEvent(element)
		if err != nil {
			return nil, fmt.Errorf("collect: an event of %s: %w", key, err)
		}
		if each != nil {
			if err := each(event); err != nil {
				return nil, err
			}
		}
		facts.keep(event, element)
	}
	return facts, nil
}

// restoreDispatch takes a completed Dispatch input set without today's listing or detail reads.
// A legacy manifest proves the completed file set, not the original edges or no-file outcomes.
// Held events are reused in place; the issues that still need a read go to one readIssues call
// after both loops, so no reader writes keptIssues while the second loop reads it. A plain
// resume asks Dispatch again for each issue its records hold no events of, a missing one among
// them, and follows the links of what it reads; a refresh, and a resume that keeps every saved
// answer (keepsAnswers), restore those outcomes and the missing ancestors as the records hold
// them and send no request.
func (c *collection) restoreDispatch(ctx context.Context) error {
	retries := !c.cfg.RefreshLogs && !c.keepsAnswers()
	keys := map[string]bool{}
	var settings bool
	if c.finished != nil {
		_, settings = c.finished.Files[raw.RawSettingsFile]
		for name := range c.finished.Files {
			if key, events := eventFileKey(name); events {
				keys[key] = true
			}
		}
		c.ancestors = slices.Clone(c.finished.MissingAncestors)
	} else {
		settings = c.closedDispatch.Settings
		c.ancestors = slices.Clone(c.closedDispatch.MissingAncestors)
		for key, read := range c.keptIssues {
			if read.Events > 0 {
				keys[key] = true
			}
		}
	}
	if settings {
		if _, reused, err := c.reuseDispatch(raw.RawSettingsFile); err != nil {
			return err
		} else if !reused {
			settings, _, err := c.readProjectLog(ctx)
			if err != nil {
				return err
			}
			if err := c.putLines(raw.RawSettingsFile, settings, true); err != nil {
				return err
			}
		}
	}
	var reads []string
	for _, key := range sortedKeys(keys) {
		read, _ := c.keptIssue(key)
		if c.takes(rawPath(raw.RawEventsDir, key+".jsonl")) {
			if err := c.reuseIssue(key, read); err != nil {
				return err
			}
		} else {
			reads = append(reads, key)
		}
	}
	for _, key := range sortedKeys(c.keptIssues) {
		read := c.keptIssues[key]
		if keys[key] || read.Events > 0 {
			continue
		}
		if retries {
			reads = append(reads, key)
		} else if read.Missing {
			c.gone(key)
		} else {
			facts, err := savedIssueFacts(key, read, nil, nil)
			if err != nil {
				return err
			}
			c.issues[key] = facts
		}
	}
	if err := c.readIssues(ctx, reads); err != nil {
		return err
	}
	if retries && c.discovered != nil {
		// Reuse the first discovery and held links, but follow the links of issues whose
		// no-file outcomes were read again. A newly found ancestor is no longer missing.
		related, err := c.readRelated(ctx, slices.Concat(c.discovered.Lines, reads))
		if err != nil {
			return err
		}
		seeds := slices.Concat(c.discovered.Lines, c.discovered.Listed, c.discovered.Logged, related)
		if err := c.readAncestors(ctx, seeds); err != nil {
			return err
		}
	} else {
		for _, key := range c.ancestors {
			c.gone(key)
		}
	}
	if c.discovered == nil {
		c.counts.IssueTotalsUnavailable = true
		fmt.Fprintln(c.stderr(), "collect: this finished directory has no first-read issue records; the manifest "+
			"restores its complete events-file set and missing ancestors, but does not record other missing issues "+
			"or issues with zero kept events. The issue and missing-issue totals are unavailable")
	}
	return c.finishIssueReads()
}

// discoverIssues keeps the first project-level answers before any dependent issue events are
// reusable. A resume replays those keys, including an issue the live listing has since dropped.
func (c *collection) discoverIssues(ctx context.Context) error {
	if c.discovered != nil {
		if !c.discovered.Settings {
			return nil
		}
		if _, reused, err := c.reuseDispatch(raw.RawSettingsFile); err != nil || reused {
			return err
		}
		settings, _, err := c.readProjectLog(ctx)
		if err != nil {
			return err
		}
		return c.putLines(raw.RawSettingsFile, settings, true)
	}
	settings, logged, err := c.readProjectLog(ctx)
	if err != nil {
		return err
	}
	if len(settings) > 0 {
		if err := c.putLines(raw.RawSettingsFile, settings, true); err != nil {
			return err
		}
	}
	listed, err := c.listIssues(ctx)
	if err != nil {
		return err
	}
	discovery := &issueDiscovery{
		Lines: sortedKeys(c.lines.issues), Listed: listed, Logged: logged, Settings: len(settings) > 0,
	}
	if err := c.keepIssueRecord(issueRecord{Discovery: discovery}); err != nil {
		return err
	}
	c.discovered = discovery
	return nil
}
