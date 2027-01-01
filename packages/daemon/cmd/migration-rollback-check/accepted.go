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
	fileSHA256: "21da329194fda9fb105f896f6c7ae3f117a5ab0db3d6d4a489bc3a9ef83bf70a",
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
		"INFRA-8609 no longer changes this migration's SQL; #19038 (INFRA-6759) changed only the comment on line 10. " +
		"No release and no staging database has this migration: STAGE checked both staging databases on 2026-12-30. " +
		"INFRA-10310: PR #17642 deletes this record once its check accepts this migration on its own.",
}, {
	version:    20270101001601,
	path:       daemon + "/internal/store/migrations/20270101001601_pull_request_link_versions.up.sql",
	fileSHA256: "8d4d9506973c6442f14b73feeeeca65d718a5a7fb4426fb1e059b9af3b941cdc",
	previous:   []string{"455f47731aee9c9fc04869f7570f4304b194dfd0", "2f7abf5fe083924b508b13a51b4e4392a1405da6"},
	findings: []string{
		"CREATE TRIGGER pull_request_link_versions_tree_fence ON public.pull_request_link_versions",
		"CREATE TRIGGER pull_request_link_versions_truncate_fence ON public.pull_request_link_versions",
		"CREATE FUNCTION sha256:bba157ad4698058d44a7d923585aa48a4e5f11b644cc8b4117d277cd7e31a231",
		"CREATE TRIGGER pull_request_link_version ON public.pull_request_links",
		"INSERT sha256:b2bffe1f1acd5873507ae47284575a532d450b679a40a49592f9d12c14605791",
	},
	reason: "Legion v46.0.0 and v47.0.0 both enforce uniqueness on the normalized repository and pull request number. " +
		"The backfill reads those unique keys and writes only the new table. The after-write trigger also writes only that table. " +
		"It advances the changed keys on insert, transfer, rename or removal, including removal through the existing issue foreign key. " +
		"A version can outlive its link and has no stable owning tree. The existing row fence requires the exclusive barrier, and the statement fence refuses TRUNCATE under a tree scope. " +
		"Both releases take the exclusive barrier for link facts and repository renames. The released store retried inserts, transfers, unlinks, reinserts and cascading issue deletions under the exclusive barrier after the version table returned LGT01. " +
		"The migration preserves the existing link rows, constraints, settings and catalog types. Its way back removes only the version machinery.",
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
		sum := sha256.Sum256(sql)
		if got := hex.EncodeToString(sum[:]); got != record.fileSHA256 {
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

func checkRecords(out io.Writer, candidateRef string, release bool) error {
	candidate, err := commit(candidateRef)
	if err != nil {
		return fmt.Errorf("resolve daemon release candidate %q: %w", candidateRef, err)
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
