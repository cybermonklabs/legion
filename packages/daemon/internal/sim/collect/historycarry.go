package collect

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// historyObservation is one line the history carry keeps, with its place in the gathered order,
// which orders the lines of one moment.
type historyObservation struct {
	source raw.SourcedLine
	digest *string
	at     time.Time
	seq    int
}

// historyCarry is an explicitly bounded read of the already-gathered files. A listed source
// contributes only its own scoped subjects; it changes neither discovery nor the other carries.
type historyCarry struct {
	root   string
	files  map[string]bool // listed relative paths, true only after a complete successful read
	issues map[string]bool
	record raw.HistoryScopeRecord
	lines  []historyObservation
	seen   map[[sha256.Size]byte]bool
}

// readHistoryScope runs before openOut: a wrong digest or incomplete scope writes nothing and
// sends no request. Extra sizing fields are not collection instructions and are ignored.
func readHistoryScope(file, want string) (*historyCarry, error) {
	if file == "" {
		return nil, nil
	}
	if digest, err := hex.DecodeString(want); err != nil || len(digest) != sha256.Size {
		return nil, fmt.Errorf("collect: history scope has invalid sha256 %q", want)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("collect: read history scope %s: %w", file, err)
	}
	sum := sha256.Sum256(content)
	got := hex.EncodeToString(sum[:])
	if !strings.EqualFold(got, want) {
		return nil, fmt.Errorf("collect: history scope %s has sha256 %s, want %s", file, got, want)
	}
	var scope struct {
		RetainedRoot string   `json:"retained_root"`
		Issues       []string `json:"issues"`
		Union        struct {
			FileList []string `json:"file_list"`
		} `json:"union"`
	}
	if err := json.Unmarshal(content, &scope); err != nil {
		return nil, fmt.Errorf("collect: parse history scope %s: %w", file, err)
	}
	if !filepath.IsAbs(scope.RetainedRoot) || len(scope.Issues) == 0 || len(scope.Union.FileList) == 0 {
		return nil, fmt.Errorf("collect: history scope %s needs retained_root (an absolute path), issues and union.file_list", file)
	}
	history := &historyCarry{
		root: filepath.Clean(scope.RetainedRoot), files: map[string]bool{}, issues: map[string]bool{},
		seen: map[[sha256.Size]byte]bool{},
		record: raw.HistoryScopeRecord{
			ScopeSHA256: got, Issues: scope.Issues, MissingFiles: []string{},
			Coverage: map[string]map[string]raw.HistoryCoverage{}, CoverageLimit: raw.HistoryCoverageLimit,
		},
	}
	for _, issue := range scope.Issues {
		if _, _, ok := strings.Cut(issue, "-"); !ok || history.issues[issue] || issue == "" {
			return nil, fmt.Errorf("collect: history scope %s has invalid or repeated issue %q", file, issue)
		}
		history.issues[issue] = true
	}
	for _, file := range scope.Union.FileList {
		if !filepath.IsLocal(file) || path.Clean(file) != file || strings.Contains(file, "\\") {
			return nil, fmt.Errorf("collect: history scope names invalid retained path %q", file)
		}
		if _, found := history.files[file]; found {
			return nil, fmt.Errorf("collect: history scope repeats retained path %q", file)
		}
		history.files[file] = false
	}
	for _, kind := range raw.HistoryKinds {
		history.record.Coverage[kind] = map[string]raw.HistoryCoverage{}
		for _, issue := range scope.Issues {
			history.record.Coverage[kind][issue] = raw.HistoryCoverage{}
		}
	}
	return history, nil
}

// source accepts only a listed path under the retained root. A symlink out of that root
// contributes nothing, just as a gathered file elsewhere contributes nothing.
func (h *historyCarry) source(file string) (string, bool, error) {
	if h == nil {
		return "", false, nil
	}
	absolute, err := filepath.Abs(file)
	if err != nil {
		return "", false, err
	}
	relative, err := filepath.Rel(h.root, absolute)
	if err != nil || !filepath.IsLocal(relative) {
		return "", false, err
	}
	relative = filepath.ToSlash(relative)
	if _, listed := h.files[relative]; !listed {
		return "", false, nil
	}
	root, err := filepath.EvalSymlinks(h.root)
	if err != nil {
		return "", false, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false, err
	}
	realRelative, err := filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(realRelative) {
		return "", false, err
	}
	return relative, true, nil
}

func (h *historyCarry) keep(line []byte, parsed raw.LogLine, digest *string, reach time.Time, seq int) error {
	kind, head, subjects, err := raw.HistoryFact(line, parsed)
	if err != nil || kind == "" || !head.Time.Before(reach) {
		return err
	}
	subjects = slices.DeleteFunc(subjects, func(issue string) bool { return !h.issues[issue] })
	if len(subjects) == 0 {
		return nil
	}
	identity, err := lineIdentity(line)
	if err != nil || h.seen[identity] {
		return err
	}
	h.seen[identity] = true
	h.lines = append(h.lines, historyObservation{source: raw.SourcedLine{Line: bytes.Clone(line)}, digest: digest, at: head.Time, seq: seq})
	for _, issue := range subjects {
		coverage := h.record.Coverage[kind][issue]
		if coverage.Lines == 0 || head.Time.Before(coverage.First) {
			coverage.First = head.Time
		}
		if coverage.Lines == 0 || head.Time.After(coverage.Last) {
			coverage.Last = head.Time
		}
		coverage.Lines++
		h.record.Coverage[kind][issue] = coverage
	}
	return nil
}

// writeCarriedHistory leaves an existing history and scope byte-for-byte intact without the
// option, on resumes and refreshes alike. With the option it writes only the supplied scope's
// observations, in recorded-time order with the gathered order breaking a tie, under the raw
// directory's ordinary digests.
func (c *collection) writeCarriedHistory() error {
	history := c.history
	if history == nil {
		for _, name := range []string{raw.RawCarriedHistoryFile, raw.RawHistoryScopeFile} {
			if _, _, err := c.reuse(name); err != nil {
				return err
			}
		}
		return nil
	}
	slices.SortFunc(history.lines, func(a, b historyObservation) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.seq, b.seq)) })
	lines := make([]json.RawMessage, 0, len(history.lines))
	for _, line := range history.lines {
		line.source.SourceSHA256 = *line.digest
		lines = append(lines, line.source.Encode())
	}
	for _, file := range sortedKeys(history.files) {
		if history.files[file] {
			history.record.FilesRead++
		} else {
			history.record.MissingFiles = append(history.record.MissingFiles, file)
		}
	}
	content, err := json.MarshalIndent(history.record, "", "  ")
	if err != nil {
		return fmt.Errorf("collect: encode history scope record: %w", err)
	}
	if err := c.putCarried(raw.RawHistoryScopeFile, []json.RawMessage{content}); err != nil {
		return err
	}
	return c.putCarried(raw.RawCarriedHistoryFile, lines)
}
