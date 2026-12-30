//go:build cgo

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
)

const allowancesFile = ".github/daemon-rollback-allowances.json"

var (
	releaseTag    = regexp.MustCompile(`^legion-v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	migrationName = regexp.MustCompile(`^[0-9]+_[a-z0-9_]+\.up\.sql$`)
	decisionURL   = regexp.MustCompile(`^dispatch://[A-Z][A-Z0-9]*-[0-9]+/(ask|comment)/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type releaseMigration struct {
	Migration string
	Previous  string
	Candidate string
}

type allowanceEntry struct {
	releaseMigration
	Decision string
}

func (entry *allowanceEntry) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return fmt.Errorf("expected a rollback allowance object")
	}
	fields := map[string]*string{
		"migration": &entry.Migration,
		"previous":  &entry.Previous,
		"candidate": &entry.Candidate,
		"decision":  &entry.Decision,
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		name, _ := token.(string)
		field, allowed := fields[name]
		if !allowed {
			return fmt.Errorf("unknown or repeated allowance field %q", name)
		}
		if err := decoder.Decode(field); err != nil {
			return fmt.Errorf("read allowance field %q: %w", name, err)
		}
		delete(fields, name)
	}
	_, err = decoder.Token()
	return err
}

type allowances map[releaseMigration]string

func parseAllowances(data []byte) (allowances, error) {
	var entries []allowanceEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, fmt.Errorf("expected a JSON array of rollback decisions")
	}
	accepted := allowances{}
	for i, entry := range entries {
		if !migrationName.MatchString(entry.Migration) || !releaseTag.MatchString(entry.Previous) ||
			!releaseTag.MatchString(entry.Candidate) || entry.Previous == entry.Candidate {
			return nil, fmt.Errorf("entry %d needs a migration filename and two distinct Legion release tags", i+1)
		}
		if !decisionURL.MatchString(entry.Decision) {
			return nil, fmt.Errorf("entry %d for %s needs a Dispatch decision URL", i+1, entry.Migration)
		}
		if _, duplicate := accepted[entry.releaseMigration]; duplicate {
			return nil, fmt.Errorf("entry %d repeats %s for %s to %s", i+1, entry.Migration, entry.Previous, entry.Candidate)
		}
		accepted[entry.releaseMigration] = entry.Decision
	}
	return accepted, nil
}

func (a allowances) decisionFor(migration, previousRef, candidateTag string) string {
	previousTag, tagged := strings.CutPrefix(previousRef, "refs/tags/")
	if !tagged {
		return ""
	}
	return a[releaseMigration{Migration: path.Base(migration), Previous: previousTag, Candidate: candidateTag}]
}

func candidateAllowances(candidate string) (allowances, error) {
	listed, err := git("ls-tree", "--full-tree", "--name-only", candidate, "--", allowancesFile)
	if err != nil || len(listed) == 0 {
		return nil, err
	}
	data, err := git("show", candidate+":"+allowancesFile)
	if err != nil {
		return nil, err
	}
	return parseAllowances(data)
}
