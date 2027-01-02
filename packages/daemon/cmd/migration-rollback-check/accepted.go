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
//
// A record takes exactly one of two forms. In the first, previous lists the commits of the previous
// releases its audit read, and the record accepts its findings against those alone. In the second,
// previous is empty and replayProvesNoSchemaChange is set: the record accepts its findings against
// any previous release, but only the PostgreSQL replay can pass the check. The replay applies the
// recorded migration alone to the previous release's migrated test template, in a transaction that
// rolls back, and requires the schema it reads after to equal the one it read before, in every
// namespace, with the roles, settings and privileges of the database, a count of the rows of each
// catalog it reads, and, for each cell of the references that the shared catalogs' rows hold, a count
// of the rows whose reference names no object; catalogSchema in proof.go says which rows it reads
// and counts, what it takes of each row it reads, which rows it leaves out and why, and which two
// in-place edits of a catalog it cannot see. Without -replay, a standalone check refuses, and a
// --static check lists the proof as left to the replay. Such a record suits a migration that changes
// nothing in the schema of each previous release that it can meet, such as one that makes an object
// only where it is missing.
// A record with both forms or neither accepts nothing and fails every check.
type acceptedMigration struct {
	version                    int
	path                       string
	fileSHA256                 string
	previous                   []string
	replayProvesNoSchemaChange bool
	findings                   []string
	reason                     string
}

// malformed says why the record does not take exactly one of the two forms, or returns nil.
func (record acceptedMigration) malformed() error {
	switch {
	case len(record.previous) > 0 && record.replayProvesNoSchemaChange:
		return fmt.Errorf("record %d of %s lists previous commits and also sets replayProvesNoSchemaChange: a record takes exactly one of the two forms", record.version, record.path)
	case len(record.previous) == 0 && !record.replayProvesNoSchemaChange:
		return fmt.Errorf("record %d of %s lists no previous commit and does not set replayProvesNoSchemaChange: a record takes exactly one of the two forms", record.version, record.path)
	}
	return nil
}

func malformedRecords() error {
	var problems []error
	for _, record := range acceptedMigrations {
		problems = append(problems, record.malformed())
	}
	return errors.Join(problems...)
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
}, {
	version:                    20270102020259,
	path:                       daemon + "/internal/store/migrations/20270102020259_task_fence_triggers.up.sql",
	fileSHA256:                 "b8189b608e9ede7d94569e5b3b16371e9b5d17dc7cca183c3bec45dab1300602",
	replayProvesNoSchemaChange: true,
	findings: []string{
		"SET sha256:999f6cb5dc218e462c2d512f465d13c20ba8dba0623238a0786fe35cc98bc4b8",
		"DO sha256:77064bd18b5c5fac6ab77152a1fdfca5d01542981ffca0aefc25affb5c1eb47d",
	},
	reason: "SET LOCAL lock_timeout sets lock_timeout until the migration's transaction ends. " +
		"The DO block reads pg_trigger and makes, where it is missing, only each of the 12 fence triggers that 20261228153458_task_workflow_imports and 20261228153502_task_launch_custody make on their six tables, by their definition; it writes no row. " +
		"The triggers run legion_tree_fence, which writes no row. " +
		"Neither statement changes the search path or a role, database or system setting, and neither changes a column, a domain, an inheritance child or a partition. " +
		"So on a previous release that has the 12 triggers the migration changes nothing in the schema, and for each previous release the PostgreSQL replay applies it alone to that release's migrated test template and requires the schema unchanged (INFRA-9179).",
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

// recordFor returns the record of the migration file at path, where its SHA-256 is the record's and
// the record's audit read previous or the record leaves the proof to the replay. A record that does
// not take exactly one of the two forms accepts nothing; check and checkRecords refuse it.
func recordFor(out io.Writer, path string, sql []byte, previous string) *recordMatch {
	for i := range acceptedMigrations {
		record := &acceptedMigrations[i]
		if record.path != path || record.malformed() != nil {
			continue
		}
		sum := sha256.Sum256(sql)
		if got := hex.EncodeToString(sum[:]); got != record.fileSHA256 {
			fmt.Fprintf(out, "record %d does not accept %s: its SHA-256 at the candidate is %s, the record's is %s\n", record.version, path, got, record.fileSHA256)
			return nil
		}
		if !record.replayProvesNoSchemaChange && !slices.Contains(record.previous, previous) {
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

func checkRecords(out io.Writer, candidateRef string, release bool) error {
	candidate, err := commit(candidateRef)
	if err != nil {
		return fmt.Errorf("resolve daemon release candidate %q: %w", candidateRef, err)
	}
	if err := malformedRecords(); err != nil {
		return err
	}
	if !release {
		fmt.Fprintf(out, "Daemon rollback check records: candidate %s is not a release of main, so a record whose file it lacks is ignored; a record applies only to its exact file and SHA-256\n", candidate)
		return nil
	}
	if err := staleRecords(candidate); err != nil {
		return err
	}
	fmt.Fprintf(out, "Daemon rollback check records: release candidate %s has the file of each of %d accepted-migration records\n", candidate, len(acceptedMigrations))
	return nil
}

func staleRecords(candidate string) error {
	var problems []error
	for _, record := range acceptedMigrations {
		listed, err := git("ls-tree", "--full-tree", "-z", candidate, "--", record.path)
		if err != nil {
			return err
		}
		if !listsRegularFile(string(listed), record.path) {
			problems = append(problems, fmt.Errorf("record %d names %s, which candidate %s does not have as a regular file: delete the record", record.version, record.path, candidate))
		}
	}
	return errors.Join(problems...)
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
