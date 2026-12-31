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
// what the reviewer checked of this: the check of each later release assumes it, and reads no
// migration that its previous release has.
type acceptedMigration struct {
	version    int
	path       string
	fileSHA256 string
	previous   []string
	findings   []string
	reason     string
}

var acceptedMigrations = []acceptedMigration{{
	version:    20261230032324,
	path:       daemon + "/internal/store/migrations/20261230032324_taskway_runs_and_turn_ends.up.sql",
	fileSHA256: "ce29ea3004f7dfaea10dc98b7f820d91668845ebdfa24051a46cdede2fcdf990",
	previous:   []string{"0a39c0d34c89ef3c44ac4750ea7d43a40da0a1d0", "30d662ce0507061b4e1e66ac2b0907293d6195b9"},
	findings: []string{
		"CREATE TRIGGER taskway_runs_tree_fence ON public.taskway_runs",
		"CREATE TRIGGER taskway_runs_truncate_fence ON public.taskway_runs",
		"CREATE TRIGGER taskway_turn_ends_tree_fence ON public.taskway_turn_ends",
		"CREATE TRIGGER taskway_turn_ends_truncate_fence ON public.taskway_turn_ends",
		"FOREIGN KEY public.taskway_runs REFERENCES public.claims (token)",
		"FOREIGN KEY public.taskway_turn_ends REFERENCES public.claims (token)",
	},
	reason: "the two foreign keys to claims (token) cascade on delete and are NO ACTION on update. " +
		"The four triggers run legion_tree_fence, which writes no row, and legion_fence_cascades lets the fence pass a cascade from a delete of claims. " +
		"Neither 41.29.0 (0a39c0d3) nor 41.30.0 (30d662ce) deletes from claims, truncates it or updates its token. " +
		"INFRA-8609 no longer changes this migration's file. " +
		"No release and no staging database has this migration: STAGE checked both staging databases on 2026-12-30. " +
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

func checkRecords(out io.Writer, previousRef, candidateRef string, release bool) error {
	candidate, err := commit(candidateRef)
	if err != nil {
		return fmt.Errorf("resolve daemon release candidate %q: %w", candidateRef, err)
	}
	if !release {
		fmt.Fprintf(out, "Daemon rollback check records: candidate %s is not a release of main, so its records are not checked; a record applies only to a new file at its path with its SHA-256\n", candidate)
		return nil
	}
	previous, err := commit(previousRef)
	if err != nil {
		return fmt.Errorf("resolve previous daemon release %q: %w", previousRef, err)
	}
	previousRelease := previousRef + " (" + previous + ")"
	if err := staleRecords(previousRelease, previous, candidate); err != nil {
		return err
	}
	if len(acceptedMigrations) == 0 {
		fmt.Fprintf(out, "Daemon rollback check records: release candidate %s against previous release %s: no accepted-migration records\n", candidate, previousRelease)
		return nil
	}
	fmt.Fprintf(out, "Daemon rollback check records: release candidate %s has the recorded bytes of each of %d accepted-migration records, and previous release %s has none of them\n",
		candidate, len(acceptedMigrations), previousRelease)
	return nil
}

// staleRecords lists each record that a release of main cannot keep: one whose file the candidate
// lacks or holds with other bytes, and one whose file the previous release, previousRelease, already
// has. Each refusal says to delete the record.
func staleRecords(previousRelease, previous, candidate string) error {
	var problems []error
	for _, record := range acceptedMigrations {
		held, err := regularFileAt(candidate, record.path)
		if err != nil {
			return err
		}
		if !held {
			problems = append(problems, fmt.Errorf("record %d names %s, which candidate %s does not have as a regular file: delete the record", record.version, record.path, candidate))
		} else {
			sql, err := git("cat-file", "blob", candidate+":"+record.path)
			if err != nil {
				return err
			}
			if got := sha256Hex(sql); got != record.fileSHA256 {
				problems = append(problems, fmt.Errorf("record %d names %s, whose SHA-256 at candidate %s is %s, not the record's %s: delete the record",
					record.version, record.path, candidate, got, record.fileSHA256))
			}
		}
		released, err := regularFileAt(previous, record.path)
		if err != nil {
			return err
		}
		if released {
			problems = append(problems, fmt.Errorf("record %d names %s, which previous release %s already has: delete the record", record.version, record.path, previousRelease))
		}
	}
	return errors.Join(problems...)
}

// sha256Hex is the SHA-256 of a file's bytes as a record holds it.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// regularFileAt reports whether commit holds path as a regular file.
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
