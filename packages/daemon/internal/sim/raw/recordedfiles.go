package raw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim/recon"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// loadRecordedFile handles only the optional recorded-fact directories. Each
// page is parsed as it is read, preserving the raw reader's line bound and digest.
func (d *rawDirData) loadRecordedFile(name string, source *rawSource) (bool, error) {
	parts := strings.Split(name, "/")
	if len(parts) < 2 {
		return false, nil
	}
	switch parts[0] {
	case RawPullFactsDir, RawChecksDir, RawStatusesDir, RawRulesDir, RawGrantsDir, RawAuditDir:
	default:
		return false, nil
	}
	if parts[0] == RawAuditDir {
		if len(parts) != 2 || !strings.HasSuffix(parts[1], ".jsonl") {
			return true, fmt.Errorf("invalid audit path %q", name)
		}
		owner := strings.TrimSuffix(parts[1], ".jsonl")
		if owner == "" {
			return true, errors.New("audit path has no owner")
		}
		if d.audit == nil {
			d.audit = make(map[string][]recon.AuditEntry)
		}
		d.audit[owner] = nil // an empty completed file is still a read
		return true, scanJSONLines(source, func(lineNo int, line []byte) error {
			entry, err := recon.ParseAuditEntry(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			entries := d.audit[owner]
			if len(entries) > 0 && entry.At.Before(entries[len(entries)-1].At) {
				return fmt.Errorf("line %d: audit entries stand out of time order", lineNo)
			}
			d.audit[owner] = append(entries, entry)
			return nil
		})
	}
	if parts[0] == RawRulesDir || parts[0] == RawGrantsDir {
		if len(parts) != 2 || !strings.HasSuffix(parts[1], ".json") {
			return true, fmt.Errorf("invalid snapshot path %q", name)
		}
		repo, ok := unsplitRepo(strings.TrimSuffix(parts[1], ".json"))
		if !ok {
			return true, fmt.Errorf("invalid repository in %q", name)
		}
		content, err := source.whole()
		if err != nil {
			return true, err
		}
		if parts[0] == RawRulesDir {
			facts, err := ParseRules(content)
			if err != nil {
				return true, recordedLineError(content, err)
			}
			d.repo(repo).rules = &facts
		} else {
			facts, err := ParseGrants(content)
			if err != nil {
				return true, recordedLineError(content, err)
			}
			d.repo(repo).grants = &facts
		}
		return true, nil
	}
	if len(parts) != 3 {
		return true, fmt.Errorf("invalid recorded-fact path %q", name)
	}
	repo, ok := unsplitRepo(parts[1])
	if !ok {
		return true, fmt.Errorf("invalid repository in %q", name)
	}
	r := d.repo(repo)
	if parts[0] == RawPullFactsDir {
		number, err := strconv.Atoi(strings.TrimSuffix(parts[2], ".json"))
		if err != nil || number < 1 || !strings.HasSuffix(parts[2], ".json") {
			return true, fmt.Errorf("invalid pull-facts number in %q", name)
		}
		content, err := source.whole()
		if err != nil {
			return true, err
		}
		facts, err := ParsePullFacts(content)
		if err != nil {
			return true, recordedLineError(content, err)
		}
		if r.pullFacts == nil {
			r.pullFacts = make(map[int]RawPullFacts)
		}
		r.pullFacts[number] = facts
		return true, nil
	}
	head := strings.TrimSuffix(parts[2], ".jsonl")
	if !strings.HasSuffix(parts[2], ".jsonl") || !IsCommitSHA(head) {
		return true, fmt.Errorf("recorded-fact file %q names no whole head", name)
	}
	if parts[0] == RawChecksDir {
		if r.checkRuns == nil {
			r.checkRuns = make(map[string][]window.HeadCheckRun)
		}
		r.checkRuns[head] = nil
	} else {
		if r.statuses == nil {
			r.statuses = make(map[string][]window.HeadStatus)
		}
		r.statuses[head] = nil
	}
	pageRead := false
	err := scanJSONLines(source, func(lineNo int, line []byte) error {
		pageRead = true
		if parts[0] == RawChecksDir {
			runs, err := ParseCheckRuns(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			for i := range runs {
				if runs[i].Head != "" && runs[i].Head != head {
					return fmt.Errorf("line %d: check run names head %s instead of file head %s", lineNo, runs[i].Head, head)
				}
				runs[i].Head = head
			}
			r.checkRuns[head] = append(r.checkRuns[head], runs...)
		} else {
			statuses, err := ParseStatuses(line)
			if err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			for i := range statuses {
				if statuses[i].Head != "" && statuses[i].Head != head {
					return fmt.Errorf("line %d: status names head %s instead of file head %s", lineNo, statuses[i].Head, head)
				}
				statuses[i].Head = head
			}
			r.statuses[head] = append(r.statuses[head], statuses...)
		}
		return nil
	})
	if err == nil && !pageRead {
		err = errors.New("line 1: head results contain no REST page")
	}
	return true, err
}

// recordedLineError adds the line of a malformed whole JSON file. Semantic
// refusals name line 1 because they describe the object rather than a token.
func recordedLineError(content []byte, err error) error {
	var syntax *json.SyntaxError
	var value *json.UnmarshalTypeError
	var offset int64
	switch {
	case errors.As(err, &syntax):
		offset = syntax.Offset
	case errors.As(err, &value):
		offset = value.Offset
	}
	line := 1
	if offset > 0 && offset <= int64(len(content)) {
		line += bytes.Count(content[:offset-1], []byte{'\n'})
	}
	return fmt.Errorf("line %d: %w", line, err)
}
