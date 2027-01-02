//go:build cgo

package main

import (
	"crypto/sha256"
	_ "embed"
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
type acceptedMigration struct {
	version    int
	path       string
	fileSHA256 string
	previous   []string
	findings   []string
	reason     string
}

//go:embed execution_scopes_previous.txt
var executionScopesPrevious string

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
	version:    20270102022006,
	path:       daemon + "/internal/store/migrations/20270102022006_pod_update_room.up.sql",
	fileSHA256: "11062588ef68cb4e0da3aecb79e4298891892b8fab923f0d41dc333490b4f920",
	previous: []string{
		"3edb37077e595d5da284f8fb5f11a424e41bb80b", "4387d391b34da667e8043167521bb1b10d9b7fab", "05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc",
		"0ac561cff8aa31918c8ae65d0e8c7f904b31683f", "1fa43df4aac76f2b7f6b3053e8e7335e5fea6238",
		"ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424", "399f783af661eb4ec9d5489793411b889cd3bcde", "856ecea9a76bc10b38b7d02483672c22f0bb335d",
		"ec8be675345123d635aa355dff5c707293223d75", "eeefd052746c32c9687397d1ceb36dc48f53b2e0",
		"8cb167e785c52954d9a8638c13e8686293668d9c", "c6949d6b015932c3c6a7d9e18ba8b613a96d874f", "a8446718f29aca8c88675b47cda82103f4bad78b",
		"92a549c0021ce526f36df2d8d13949eaa24618f4", "3dcf7b911259ab95b87217c097ade9f32ad3ad36",
		"8fc2950b6ac6f1d1c6c47404d0f3ef057d7fedd6",
		"598e68948cfce764f7852d772a52edd2a9b8fac9",
	},
	findings: []string{
		"CREATE TRIGGER pod_update_room_tree_fence ON public.pod_update_room",
		"CREATE TRIGGER pod_update_room_truncate_fence ON public.pod_update_room",
	},
	reason: "both triggers run the existing legion_tree_fence on the newly created pod_update_room table only. " +
		"The row trigger reads the issue tree and existing transaction fence. The truncate trigger rejects a truncate under that fence. " +
		"The function writes no rows, sets no configuration, and changes no catalog objects. " +
		"The table has no foreign keys or inheritance. Legion 61.0.0 through 62.0.1 do not reference the new table or either new claim column. " +
		"Their claim inserts name the columns they write, so the new columns take their defaults of zero and NULL. " +
		"These releases compare the stored update round to pod:<uid> when reading the existing pod. The daemon still stores that value for every opening of that pod's round.",
}, {
	version:    20270102050739,
	path:       daemon + "/internal/store/migrations/20270102050739_execution_scopes.up.sql",
	fileSHA256: "71539e8f9422f452e66adc267e07ed2a8e3ccb46d8d040e3c7ac898a29d21dee",
	previous:   strings.Fields(executionScopesPrevious),
	findings:   []string{"INDEX sha256:6d49615528aa3280ab5f993456460b3a77198e9cc7b6ccc0faf5c71e4e22063d"},
	reason: "The partial B-tree index is on the table that this migration creates. " +
		"It indexes only non-null values of a built-in bytea column constrained to 32 bytes. The predicate reads only that column. " +
		"The daemon store source at every listed Legion release commit was checked through 62.0.1 and contains no reference to execution_scopes. " +
		"The index changes no pre-existing table, setting, default, constraint or inheritance.",
}, {
	version:    20270102055553,
	path:       daemon + "/internal/store/migrations/20270102055553_historical_task_scope.up.sql",
	fileSHA256: "1d296057e80e47f8a2815543e25d222d4fcb4de3e33303a1cb631844755c3011",
	previous: []string{
		"ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424",
		"7619cffb7ccfd258874ec5cdca616029a103a19e", "3edb37077e595d5da284f8fb5f11a424e41bb80b", "4387d391b34da667e8043167521bb1b10d9b7fab",
		"05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc", "0ac561cff8aa31918c8ae65d0e8c7f904b31683f", "1fa43df4aac76f2b7f6b3053e8e7335e5fea6238",
		"399f783af661eb4ec9d5489793411b889cd3bcde", "856ecea9a76bc10b38b7d02483672c22f0bb335d", "ec8be675345123d635aa355dff5c707293223d75",
		"eeefd052746c32c9687397d1ceb36dc48f53b2e0", "8cb167e785c52954d9a8638c13e8686293668d9c",
		"c6949d6b015932c3c6a7d9e18ba8b613a96d874f", "a8446718f29aca8c88675b47cda82103f4bad78b", "92a549c0021ce526f36df2d8d13949eaa24618f4",
		"3dcf7b911259ab95b87217c097ade9f32ad3ad36", "8fc2950b6ac6f1d1c6c47404d0f3ef057d7fedd6", "598e68948cfce764f7852d772a52edd2a9b8fac9",
	},
	findings: []string{
		"CREATE FUNCTION sha256:cb1e5c8fbf32da09b993de81c455a4d6e2568e9f48c4effea2d790b367234870",
		"CREATE TRIGGER historical_task_scope_holds_generation ON public.task_agent_launches",
	},
	reason: "The installed Legion 59.4.0 daemon can reset a bound generation to zero after a tmux finder miss while that generation's detached writer keeps running. " +
		"Legion 61.0.0 through 62.0.1 use the same settlement statement. " +
		"The trigger refuses that write only for a matching open historical scope with no locator, start binding, exact refusal or recorded end. " +
		"A different generation, a matching scope end or pre-start refusal, and the release's separate checkout mismatch update can proceed. " +
		"The function reads only the daemon's application tables, changes no setting or data, and adds no defaults, constraints or new insert requirements.",
}, {
	version:    20270102060557,
	path:       daemon + "/internal/store/migrations/20270102060557_execution_scope_fences.up.sql",
	fileSHA256: "160458d454270c96113596fd975f24f3d9f9f14b96ef7a4406764d7bf61efde7",
	previous: []string{
		"ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424",
		"3edb37077e595d5da284f8fb5f11a424e41bb80b", "4387d391b34da667e8043167521bb1b10d9b7fab", "05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc",
		"0ac561cff8aa31918c8ae65d0e8c7f904b31683f", "1fa43df4aac76f2b7f6b3053e8e7335e5fea6238",
		"399f783af661eb4ec9d5489793411b889cd3bcde", "856ecea9a76bc10b38b7d02483672c22f0bb335d", "ec8be675345123d635aa355dff5c707293223d75",
		"eeefd052746c32c9687397d1ceb36dc48f53b2e0", "8cb167e785c52954d9a8638c13e8686293668d9c",
		"c6949d6b015932c3c6a7d9e18ba8b613a96d874f", "a8446718f29aca8c88675b47cda82103f4bad78b", "92a549c0021ce526f36df2d8d13949eaa24618f4",
		"3dcf7b911259ab95b87217c097ade9f32ad3ad36", "8fc2950b6ac6f1d1c6c47404d0f3ef057d7fedd6", "598e68948cfce764f7852d772a52edd2a9b8fac9",
	},
	findings: []string{
		"CREATE TRIGGER execution_scopes_tree_fence ON public.execution_scopes",
		"CREATE TRIGGER execution_scopes_truncate_fence ON public.execution_scopes",
	},
	reason: "Legion 61.0.0 through 62.0.1 never name execution_scopes, which the candidate creates. Their table census requires both triggers. " +
		"The row trigger checks the stored tree and the truncate trigger checks exclusive access through the existing legion_tree_fence function. " +
		"Neither trigger changes data, settings, defaults or constraints, and neither can intercept an earlier release's statement.",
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
