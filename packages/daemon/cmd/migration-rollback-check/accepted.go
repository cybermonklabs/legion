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

// acceptedMigration is a compiled-in record of one migration whose refusals an audit accepted.
type acceptedMigration struct {
	version int
	// path is the migration file, from the repository root.
	path string
	// fileSHA256 is the hex SHA-256 of the file's bytes at the candidate.
	fileSHA256 string
	// previous are the previous release commits whose code the audit read.
	previous []string
	findings []string
	reason   string
}

// acceptedMigrations are the compiled-in records. A record accepts the classification refusals and
// the earlier-use refusals of the new migration at its path, and only when the candidate's file has
// its SHA-256 and the previous commit is one its audit read. Every other refusal stands, and the
// replay still runs. A record whose file the candidate does not have fails the check.
//
// The taskway record is an interim step for INFRA-10310: PR #17642 deletes it once that check accepts
// the migration on its own. Its audit read 41.29.0 and 41.30.0 by pattern searches of packages/**
// for deletes, truncates and updates of claims. Those searches cannot see SQL that the daemon builds
// at runtime from separate pieces, SQL outside packages/, or writes by other database clients.
var acceptedMigrations = []acceptedMigration{{
	version:    20261230032324,
	path:       daemon + "/internal/store/migrations/20261230032324_taskway_runs_and_turn_ends.up.sql",
	fileSHA256: "ce29ea3004f7dfaea10dc98b7f820d91668845ebdfa24051a46cdede2fcdf990",
	previous: []string{
		"0a39c0d34c89ef3c44ac4750ea7d43a40da0a1d0", // legion-v41.29.0
		"30d662ce0507061b4e1e66ac2b0907293d6195b9", // legion-v41.30.0
	},
	reason: "the two foreign keys to claims (token) cascade on delete and are NO ACTION on update. " +
		"The four triggers run legion_tree_fence, which writes no row, and legion_fence_cascades lets the fence pass a cascade from a delete of claims. " +
		"Neither 41.29.0 nor 41.30.0 deletes from claims, truncates it or updates its token. " +
		"INFRA-10310: PR #17642 deletes this record once its check accepts this migration on its own.",
}}

func checkRecords(out io.Writer, candidateRef string) error {
	return nil
}

// recordFor returns the record that accepts the refusals of the new migration at path, whose bytes
// at the candidate are sql, against the previous commit. When a record names path but does not
// accept it, recordFor writes why to out and returns nil.
func recordFor(out io.Writer, path string, sql []byte, previous string) *acceptedMigration {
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
		return record
	}
	return nil
}

// refuse returns the refusal err of m. When a record accepts m, it writes err and the record's reason
// to out instead, and returns nil.
func (m migration) refuse(out io.Writer, err error) error {
	if m.record == nil {
		return err
	}
	fmt.Fprintf(out, "%v\naccepted by record: %s\n", err, m.record.reason)
	return nil
}

// staleRecords refuses each record whose file the candidate does not have as a regular file.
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

// listsRegularFile reports whether the output of git ls-tree -z lists path itself as a regular file:
// a blob of mode 100644 or 100755, not a directory, a symbolic link or a submodule.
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
