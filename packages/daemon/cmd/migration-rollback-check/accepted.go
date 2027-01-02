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
// function returns, that adds an inheritance child or a partition, or that creates or renames a
// schema, or makes a role the owner of a schema other than public or grants it a privilege on one.
// Nor may it accept one that changes pg_catalog's operators, casts or types or the functions that
// implement them, or one after which a row whose insert leaves a column out fails a constraint of
// that column, its type, a domain's constraints, NOT NULL or a CHECK, as a change of the column's
// default, type, identity or generated expression, or of a domain, can do, or a column of a domain
// type with a default the domain refuses. Where a finding names a statement whose effect the check
// cannot read, such as a DO block, a function body, CREATE EXTENSION, a write through a view, rule or
// trigger, what an event trigger does, the constraints of a domain, such a change of a column that an
// earlier release has, a CHECK on an identity or generated column, or a column whose type can be a
// domain, reason states what the reviewer checked of this: the check of each later release assumes
// it, and reads a migration that its previous release has only for the functions that it creates,
// changes or drops. Such a statement can also create a schema or give a role a privilege on one, as
// a GRANT of a role or ALTER DEFAULT PRIVILEGES ... ON SCHEMAS does; reason states that it does
// neither.
type acceptedMigration struct {
	version    int
	path       string
	fileSHA256 string
	previous   []string
	findings   []string
	reason     string
}

var acceptedMigrations = []acceptedMigration{{
	version:    20270102021500,
	path:       daemon + "/internal/store/migrations/20270102021500_kept_approvals.up.sql",
	fileSHA256: "e9e3eac6182094bb1a6008712ad2e2e6560ce0b34f83c2126295a7fedbc55d17",
	previous: []string{"9e71d3661b588ca3ecb78eed556d68948f3106b9", "750766b914174612a2bb9614979a54d2dca9f76d", "7851704c5c791288552cd035d806041a24f0e6a2", "675c7b75e01d05903536ece0a3b0ff1798a47974",
		"1d79fcb85b0988bfa0a3a69488c5960b57178dd3", "3edb37077e595d5da284f8fb5f11a424e41bb80b", "4387d391b34da667e8043167521bb1b10d9b7fab", "05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc",
		"0ac561cff8aa31918c8ae65d0e8c7f904b31683f", "1fa43df4aac76f2b7f6b3053e8e7335e5fea6238", "ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424",
		"399f783af661eb4ec9d5489793411b889cd3bcde", "856ecea9a76bc10b38b7d02483672c22f0bb335d", "ec8be675345123d635aa355dff5c707293223d75",
		"eeefd052746c32c9687397d1ceb36dc48f53b2e0", "8cb167e785c52954d9a8638c13e8686293668d9c", "c6949d6b015932c3c6a7d9e18ba8b613a96d874f", "a8446718f29aca8c88675b47cda82103f4bad78b"},
	findings: []string{
		"DO sha256:7a7b59e0807cbe72c1363fe29ca91426799b2b1b46656840cb4e96edf478aa8c",
		"FOREIGN KEY public.kept_approvals REFERENCES public.issues (key)",
		"FOREIGN KEY public.kept_approvals REFERENCES public.outbox (id)",
		"CREATE TRIGGER kept_approvals_tree_fence ON public.kept_approvals",
		"CREATE TRIGGER kept_approvals_truncate_fence ON public.kept_approvals",
		"CREATE FUNCTION sha256:52b0ddaa3d206eda7b65b7066dc217af6b0c4cbef86642b963dcb5594f568c52",
		"CREATE TRIGGER kept_approvals_old_table ON public.kept_approvals",
	},
	reason: "the foreign keys and the triggers are on kept_approvals, a table that this migration makes and that none of 59.2.0 (9e71d366), 59.3.0 (750766b9), 59.4.1 (7851704c), 60.0.0 (675c7b75), 60.0.1 (1d79fcb8), 61.0.0 (3edb3707), 61.0.1 (4387d391), 61.1.0 (05d81a8b), 61.2.0 (0ac561cf), 61.2.1 (1fa43df4), 61.2.2 (ed1e51c4), 61.3.0 (399f783a), 61.3.1 (856ecea9), 61.3.2 (ec8be675), 61.4.0 (eeefd052), 61.4.1 (8cb167e7), 61.5.0 (c6949d6b) and 61.5.1 (a8446718) names, nor the function, so a statement of theirs reaches it through the two foreign keys alone. " +
		"They refuse no delete, since a delete from issues cascades and a delete from outbox sets claimed_by to null. They refuse a change of issues.key or outbox.id that a kept row names and a truncate of issues or outbox, and no release changes either column or truncates either table. " +
		"legion_tree_fence then runs for the root's row, as it does for readmitted_approvals, which has the same two foreign keys and the same fence: the deleted row is the root's own or a message to it, so a scope that may delete it may write the approval too. " +
		"No statement of these releases runs legion_keep_old_approval, because the trigger's condition pg_trigger_depth() = 0 is false for what a foreign key writes. Their reads and writes of readmitted_approvals stay as they are. " +
		"The function writes rows of readmitted_approvals alone, each a copy of a row of kept_approvals, whose checks are as strict as those of readmitted_approvals. " +
		"It sets no search path, role or setting, runs no dynamic SQL and defines nothing, and no column of an earlier release changes. " +
		"The DO block runs before any definition and makes none. It takes, in tries of at most half a second, the locks on outbox and issues that the two foreign keys take anyway, so a write of these releases waits for the migration as it would without the block, and no longer deadlocks with it. It puts lock_timeout back, and where it gets no locks within 15 seconds it fails the migration, which then has changed nothing. " +
		"This rests on three assumptions. The two releases never write one root at the same time, since each write takes the project's leader lock and checks the epoch. This release writes kept_approvals from statements alone, never from a trigger. And the function takes a transaction lock for the root before it reads kept_approvals, so the second of two writers sees what the first one wrote.",
}, {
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
	version:    20270101220351,
	path:       daemon + "/internal/store/migrations/20270101220351_claim_boot_tokens.up.sql",
	fileSHA256: "2ea718585de79217a2b1ace24c659105e66da2dcce67a04fb278373152e30c1a",
	previous: []string{"cb63b8edc4037a45c270577834f0541ec3c795d9", "9e71d3661b588ca3ecb78eed556d68948f3106b9", "750766b914174612a2bb9614979a54d2dca9f76d", "7619cffb7ccfd258874ec5cdca616029a103a19e",
		"7851704c5c791288552cd035d806041a24f0e6a2", "675c7b75e01d05903536ece0a3b0ff1798a47974", "1d79fcb85b0988bfa0a3a69488c5960b57178dd3", "3edb37077e595d5da284f8fb5f11a424e41bb80b", "4387d391b34da667e8043167521bb1b10d9b7fab", "05d81a8b1ce1220d7fdedc67efd3f5ff7c5bbedc", "0ac561cff8aa31918c8ae65d0e8c7f904b31683f", "1fa43df4aac76f2b7f6b3053e8e7335e5fea6238"},
	findings: []string{
		"CREATE TRIGGER claim_boot_tokens_tree_fence ON public.claim_boot_tokens",
		"CREATE TRIGGER claim_boot_tokens_truncate_fence ON public.claim_boot_tokens",
		"CREATE FUNCTION sha256:aaa79ed43805b91caad23bf3542abe214517ef27b9457a3ff8dbe7af3bd3d7a1",
		"CREATE TRIGGER claims_archive_boot_token ON public.claims",
		"FOREIGN KEY public.claim_boot_tokens REFERENCES public.claims (token)",
	},
	reason: "the migration makes the table claim_boot_tokens, and the trigger claims_archive_boot_token puts the old boot token hash of a claim into it when a write replaces the hash. " +
		"The audit read 59.1.4 (cb63b8ed), 59.2.0 (9e71d366), 59.3.0 (750766b9), 59.4.0 (7619cffb), 59.4.1 (7851704c), 60.0.0 (675c7b75), 60.0.1 (1d79fcb8), 61.0.0 (3edb3707), 61.0.1 (4387d391), 61.1.0 (05d81a8b), 61.2.0 (0ac561cf) and 61.2.1 (1fa43df4). None names the table, so after a rollback only that trigger writes to it, on the older daemon's writes of claims. " +
		"The older daemon's write still succeeds. In each release one statement changes boot_token_hash, the upsert at internal/store/claims.go:469 (line 482 in 61.2.0), and no code outside the tests changes the token of a claim, deletes a claim or truncates claims. " +
		"61.2.0 refuses a write that is older than the claim's row, with this migration and without it: such a write changes no row, so the trigger does not fire. " +
		"The trigger fires only for an old hash that is not null, and claims.token and claims.generation are NOT NULL, so each column of the new row has a value; a hash that the table already holds is left as it is. " +
		"The foreign key names the claim that the same statement writes. The table's fence reads the tree of that claim, which the fence of claims already requires of the same write. The index holds the pair of claim token and generation that the primary key of claim_launches holds. " +
		"The row does not mislead a later roll forward. In each release writeTry (internal/supervise/machine.go) raises the generation and makes the token, then stores both in one write, so the row holds the generation that its hash was made for, as a row does that this release writes. " +
		"Nothing ever removes the rows. No release deletes a claim, so the foreign key's cascade never runs, and the table gains one row for each launch that another replaces. claim_launches already grows the same way, by one row for each launch, and the rate is the same before and after a rollback. " +
		"The two fence triggers run legion_tree_fence, which writes no row, and the previous release's TestEveryTableCarriesTheWriteFenceOrIsOpenWithAReason needs both on the table. " +
		"No statement of the migration sets a search path or another setting, adds a child or a partition, changes pg_catalog, or changes a column that an earlier release has.",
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
	},
	findings: []string{
		"CREATE TRIGGER pod_update_room_tree_fence ON public.pod_update_room",
		"CREATE TRIGGER pod_update_room_truncate_fence ON public.pod_update_room",
	},
	reason: "both triggers run the existing legion_tree_fence on the newly created pod_update_room table only. " +
		"The row trigger reads the issue tree and existing transaction fence. The truncate trigger rejects a truncate under that fence. " +
		"The function writes no rows, sets no configuration, and changes no catalog objects. " +
		"The table has no foreign keys or inheritance. Legion 61.0.0, 61.0.1, 61.1.0, 61.2.0, 61.2.1, 61.2.2, 61.3.0, 61.3.1, 61.3.2, 61.4.0, 61.4.1, 61.5.0, 61.5.1, 61.6.0, and 61.6.1 " +
		"do not reference the new table or either new claim column. Their claim inserts name the columns they write, so the new columns take their defaults of zero and NULL. " +
		"These releases compare the stored update round to pod:<uid> when reading the existing pod. The daemon still stores that value for every opening of that pod's round.",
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
