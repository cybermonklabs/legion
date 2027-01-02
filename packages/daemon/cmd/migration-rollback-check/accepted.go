//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

const recordsFile = daemon + "/cmd/migration-rollback-check/accepted.go"

// acceptedMigration is a record of an audit that accepts the listed refusals of one migration file.
// A record must not accept a statement that changes the search path or any role, database or system
// setting, also through dynamic SQL or a function body, where an ordinary SET lasts after the
// function returns, or that adds an inheritance child or a partition. Nor may it accept one that
// changes pg_catalog's operators, casts or types or the functions that implement them, or one after
// which a row whose insert leaves a column out fails a constraint of that column, its type, a
// domain's constraints, NOT NULL or a CHECK, as a change of the column's default, type, identity or
// generated expression, or of a domain, can do, or a column of a domain type with a default the
// domain refuses. Where a finding names a statement whose effect the check cannot read, such as a DO
// block, a function body, CREATE EXTENSION, a write through a view, rule or trigger, what an event
// trigger does, the constraints of a domain, such a change of a column that an earlier release has, a
// CHECK on an identity or generated column, or a column whose type can be a domain, reason states
// what the reviewer checked of this: the check of each later release assumes it, and reads a
// migration that its previous release has only for the functions that it creates, changes or drops.
type acceptedMigration struct {
	version    int
	path       string
	fileSHA256 string
	previous   []string
	findings   []string
	reason     string
}

var acceptedMigrations = []acceptedMigration{{
	version:    20270101200110,
	path:       daemon + "/internal/store/migrations/20270101200110_pause_task_starts.up.sql",
	fileSHA256: "8221409906d23625e0ffadf5ece511db4c44ba2cc31ff10ce05cf4e811556fa9",
	previous: []string{"8325873f9578cd724c4afdf7feb85467ca7fabe2", "003ec7da509f0bca792a205ddff78df129ed8d1b", "65532ff19fe49e5c794f238bd8c5996eea9bdd86", "d32d78ca9f3f664c7cd670bc11b1073ee9bd46f7",
		"c484c76059722b8d65d657d8e97d7cbfb7a779c3", "8bf5efed8e1919009ca3bda2808a1964f1dc4bb7", "b9da5401e8382ad02b64c423ffa7b825fe1b7d23", "13c555a106b192fde83bfe443486014220725edc",
		"89c1dd2d00ca04c3a3efbfb38624b4885f5df174", "aa881450abce7e482aaa936ea63b1462a85ec31d"},
	findings: []string{
		"CREATE TRIGGER project_pause_task_starts_tree_fence ON public.project_pause_task_starts",
		"CREATE TRIGGER project_pause_task_starts_truncate_fence ON public.project_pause_task_starts",
	},
	reason: "the two triggers are on project_pause_task_starts, a table that this migration makes, and run legion_tree_fence, which writes no row. " +
		"The check's classifier reads no CREATE TRIGGER, so each trigger is a finding that only an audit can accept; the replay then runs the previous release's TestEveryTableCarriesTheWriteFenceOrIsOpenWithAReason, which needs both triggers on the table. " +
		"No earlier release knows the table: none of 55.2.0 (8325873f), 55.3.0 (003ec7da), 55.4.0 (65532ff1), 56.0.0 (d32d78ca), 57.0.0 (c484c760), 58.0.0 (8bf5efed), 58.1.0 (b9da5401), 58.2.0 (13c555a1), 58.3.0 (89c1dd2d) and 59.0.0 (aa881450) names project_pause_task_starts, so no write of theirs reaches the triggers. " +
		"INFRA-10310: PR #17642 deletes this record once its check accepts this migration on its own.",
}}

type recordMatch struct {
	*acceptedMigration
	open map[string]bool
}

// take accepts finding once if the record lists it. A change with no finding has nothing a record can
// name, so an empty finding is never accepted, even from a record that lists one.
func (r *recordMatch) take(finding string) bool {
	if r == nil || finding == "" || !r.open[finding] {
		return false
	}
	delete(r.open, finding)
	return true
}

func recordFor(out io.Writer, path string, sql []byte, previous string) *recordMatch {
	for i := range acceptedMigrations {
		record := &acceptedMigrations[i]
		if record.path != path {
			continue
		}
		if got := sha256Hex(sql); got != record.fileSHA256 {
			fmt.Fprintf(out, "record %d does not accept %s: its SHA-256 at the candidate is %s, the record's is %s\n", record.version, path, got, record.fileSHA256)
			return nil
		}
		if !slices.Contains(record.previous, previous) {
			fmt.Fprintf(out, "record %d does not accept %s against previous commit %s: its audit read only %s\n", record.version, path, previous, strings.Join(record.previous, " and "))
			return nil
		}
		open := map[string]bool{}
		for _, finding := range record.findings {
			open[finding] = true
		}
		return &recordMatch{acceptedMigration: record, open: open}
	}
	return nil
}

func (m migration) refuse(out io.Writer, finding string, err error) error {
	if !m.record.take(finding) {
		return err
	}
	fmt.Fprintf(out, "%v\naccepted by record: %s\n", err, m.record.reason)
	return nil
}

func (m migration) refuseStatements(out io.Writer, err error) error {
	if m.record == nil || len(m.refusals) == 0 {
		return fmt.Errorf("migration %s: %w", m.path, err)
	}
	var rest []error
	for _, refusal := range m.refusals {
		if m.record.take(refusal.finding) {
			fmt.Fprintf(out, "migration %s: %v\naccepted by record: %s\n", m.path, refusal.err, m.record.reason)
			continue
		}
		rest = append(rest, refusal.err)
	}
	if len(rest) == 0 {
		return nil
	}
	return fmt.Errorf("migration %s: %w", m.path, errors.Join(rest...))
}

type recordsRun int

const (
	recordsUnchecked recordsRun = iota
	recordsOfARelease
	recordsOfAStaticCheck
)

func checkRecords(out io.Writer, previousRef, candidateRef string, run recordsRun) error {
	candidate, err := commit(candidateRef)
	if err != nil {
		return fmt.Errorf("resolve daemon release candidate %q: %w", candidateRef, err)
	}
	if run == recordsUnchecked {
		fmt.Fprintf(out, "Daemon rollback check records: candidate %s is not a release of main, so its records are not checked; a record applies only to a new file at its path with its SHA-256\n", candidate)
		return nil
	}
	previousCommit, err := commit(previousRef)
	if err != nil {
		return fmt.Errorf("resolve previous daemon release %q: %w", previousRef, err)
	}
	previousLabel := previousRef + " (" + previousCommit + ")"
	refusals, stale, err := staleRecords(previousLabel, previousCommit, candidate)
	if err != nil {
		return err
	}
	if run == recordsOfAStaticCheck {
		refusals = append(refusals, stale...)
	} else {
		for _, warning := range stale {
			fmt.Fprintf(out, "::warning::%s\n", strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(warning.Error()))
		}
	}
	if err := errors.Join(refusals...); err != nil {
		return err
	}
	switch {
	case len(acceptedMigrations) == 0:
		fmt.Fprintf(out, "Daemon rollback check records: release candidate %s against previous release %s: no accepted-migration records\n", candidate, previousLabel)
	case len(stale) > 0:
		fmt.Fprintf(out, "Daemon rollback check records: release candidate %s passes against previous release %s, where %d of its %d accepted-migration records name a file that release already has, as the warnings above say\n",
			candidate, previousLabel, len(stale), len(acceptedMigrations))
	default:
		fmt.Fprintf(out, "Daemon rollback check records: release candidate %s has the recorded bytes of each of %d accepted-migration records, and previous release %s has none of them\n",
			candidate, len(acceptedMigrations), previousLabel)
	}
	return nil
}

func staleRecords(previousLabel, previousCommit, candidate string) (refusals, stale []error, err error) {
	for _, record := range acceptedMigrations {
		held, err := regularFileAt(candidate, record.path)
		if err != nil {
			return nil, nil, err
		}
		released, err := regularFileAt(previousCommit, record.path)
		if err != nil {
			return nil, nil, err
		}
		switch {
		case !held:
			refusals = append(refusals, fmt.Errorf("record %d names %s, which candidate %s does not have as a regular file: delete the record from %s", record.version, record.path, candidate, recordsFile))
		case !released:
			sql, err := git("cat-file", "blob", candidate+":"+record.path)
			if err != nil {
				return nil, nil, err
			}
			if got := sha256Hex(sql); got != record.fileSHA256 {
				refusals = append(refusals, fmt.Errorf("record %d names %s, whose SHA-256 at candidate %s is %s, not the record's %s, and previous release %s lacks it: audit the migration at these bytes against that release and, if the audit accepts them, set the record's fileSHA256 to %s, list %s in its previous and, where the edit changes a statement the record accepts, set its findings to the record finding: lines that the migration check then prints, in %s",
					record.version, record.path, candidate, got, record.fileSHA256, previousLabel, got, previousCommit, recordsFile))
			}
		}
		if released {
			stale = append(stale, fmt.Errorf("record %d names %s, which previous release %s already has: delete the record from %s", record.version, record.path, previousLabel, recordsFile))
		}
	}
	return refusals, stale, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func regularFileAt(commit, path string) (bool, error) {
	listed, err := git("ls-tree", "--full-tree", "-z", commit, "--", path)
	if err != nil {
		return false, err
	}
	return listsRegularFile(string(listed), path), nil
}

func listsRegularFile(listed, path string) bool {
	for entry := range strings.SplitSeq(strings.TrimSuffix(listed, "\x00"), "\x00") {
		info, name, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(info)
		if name == path && len(fields) == 3 && fields[1] == "blob" && (fields[0] == "100644" || fields[0] == "100755") {
			return true
		}
	}
	return false
}
