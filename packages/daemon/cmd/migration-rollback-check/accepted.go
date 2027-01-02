//go:build cgo

package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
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
	words      []string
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
	version:    20270102031700,
	path:       daemon + "/internal/store/migrations/20270102031700_decisions_step_gone.up.sql",
	fileSHA256: "229c91d84b3f9a242fd1b06cefb2fc76faa89edae195dce1583add91ee806cc3",
	previous:   []string{"4f379cece97a052efffb896fd667cc54f8d84016", "1d79fcb85b0988bfa0a3a69488c5960b57178dd3"},
	words: []string{"design_gates", "readmitted_approvals", "ready_pending_step", "ready_pending_version",
		"design-gate-rows", "Step.Valid()", "step.Valid()", "DesignStep) Valid()", "DesignSteps()", "removedDecisionsStep",
		"DesignGatesPublish{", "record.DesignGatesPublish", "DesignGateDocument"},
	findings: []string{
		"SET sha256:734874e4f818e96574a4721231c4f6b954ce39152d573d0ca0432133d6ad539d",
		"DO sha256:036510d4283251d0b16813ffc30d8034d9a9f02401ba5331dc23015cb1f444fe",
	},
	reason: "SET LOCAL bounds each lock wait of the migration's own transaction and ends with it. " +
		"The DO block writes rows alone, and only those of the design-gate step decisions. " +
		"It deletes them from design_gates and readmitted_approvals, takes the step out of payload in outbox rows of the kind design_gates_publish, " +
		"and sets the nullable ready_pending_step and ready_pending_version of issues to null together. " +
		"A try that meets a lock timeout rolls back to its savepoint and runs the same four statements again. " +
		"The block runs no DDL and no dynamic SQL, calls built-in functions alone, and sets no setting, search path, default or constraint. " +
		"The triggers that it fires are legion_tree_fence, which checks nothing outside a fenced transaction, issues_hold_reason_follows_hold, which clears hold_reason where the issue is not held, " +
		"and selected_claims_dirty, which marks nothing for a change of these two columns. " +
		"49.0.0 (4f379cec) and 60.0.1 (1d79fcb8) write no row of the step and name the two columns of issues in their migrations alone. " +
		"Each of their reads passes over a row of the step, but for two that lose nothing with it: " +
		"StartHandout takes the newest review among an issue's gates, which for a step that no release reviews any more is behind the issue's own last_dispatch_seq, " +
		"and GatedIssues lists an issue with any gate for a publication that leaves the step out.",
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

func recordFor(out io.Writer, path string, sql []byte, previous string) (*recordMatch, error) {
	for i := range acceptedMigrations {
		record := &acceptedMigrations[i]
		if record.path != path {
			continue
		}
		sum := sha256.Sum256(sql)
		if got := hex.EncodeToString(sum[:]); got != record.fileSHA256 {
			fmt.Fprintf(out, "record %d does not accept %s: its SHA-256 at the candidate is %s, the record's is %s\n", record.version, path, got, record.fileSHA256)
			return nil, nil
		}
		if holds, err := record.holdsFor(out, string(sql), previous); err != nil || !holds {
			return nil, err
		}
		open := map[string]bool{}
		for _, finding := range record.findings {
			open[finding] = true
		}
		return &recordMatch{acceptedMigration: record, open: open}, nil
	}
	return nil, nil
}

func (r *acceptedMigration) holdsFor(out io.Writer, sql, previous string) (bool, error) {
	audited, err := r.auditedUpTo(previous)
	if err != nil {
		return false, err
	}
	if audited == "" {
		fmt.Fprintf(out, "record %d does not accept %s against previous commit %s: its audit read only %s\n", r.version, r.path, previous, strings.Join(r.previous, " and "))
		return false, nil
	}
	if len(r.words) == 0 {
		return true, nil
	}
	read, err := r.linesWithWords(audited)
	if err != nil {
		return false, err
	}
	if unknown := r.unknownWords(sql, read); len(unknown) > 0 {
		fmt.Fprintf(out, "record %d does not accept %s: neither the migration nor the audited release %s holds its words %q\n", r.version, r.path, audited, unknown)
		return false, nil
	}
	if audited == previous {
		return true, nil
	}
	later, err := r.linesWithWords(previous)
	if err != nil {
		return false, err
	}
	gone, added := linesBeyond(read, later), linesBeyond(later, read)
	if len(gone)+len(added) == 0 {
		fmt.Fprintf(out, "record %d holds for %s against %s, a release after the audited %s: the %d lines that hold one of its words are the same in both\n", r.version, r.path, previous, audited, len(read))
		return true, nil
	}
	fmt.Fprintf(out, "record %d does not accept %s against %s, a release after the audited %s: lines that hold one of its words differ, so audit the later release\n", r.version, r.path, previous, audited)
	for _, line := range gone {
		fmt.Fprintf(out, "only in the audited release: %s: %s\n", line.path, line.text)
	}
	for _, line := range added {
		fmt.Fprintf(out, "only in the later release: %s: %s\n", line.path, line.text)
	}
	return false, nil
}

func (r *acceptedMigration) auditedUpTo(previous string) (string, error) {
	if slices.Contains(r.previous, previous) {
		return previous, nil
	}
	if len(r.words) == 0 {
		return "", nil
	}
	newest := ""
	for _, audited := range r.previous {
		if before, err := isAncestor(audited, previous); err != nil {
			return "", err
		} else if !before {
			continue
		}
		if newest != "" {
			if older, err := isAncestor(audited, newest); err != nil {
				return "", err
			} else if older {
				continue
			}
		}
		newest = audited
	}
	return newest, nil
}

func isAncestor(ancestor, descendant string) (bool, error) {
	_, err := git("merge-base", "--is-ancestor", ancestor, descendant)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

type sourceLine struct{ path, text string }

func (r *acceptedMigration) linesWithWords(ref string) ([]sourceLine, error) {
	sources, err := daemonSources(ref, ".go", ".sql")
	if err != nil {
		return nil, fmt.Errorf("read the daemon's source at %s: %w", ref, err)
	}
	var lines []sourceLine
	for path, source := range sources {
		if strings.Contains(path, "/testdata/") {
			continue
		}
		for text := range strings.SplitSeq(source, "\n") {
			if slices.ContainsFunc(r.words, func(word string) bool { return strings.Contains(text, word) }) {
				lines = append(lines, sourceLine{path, text})
			}
		}
	}
	slices.SortFunc(lines, func(a, b sourceLine) int {
		return cmp.Or(strings.Compare(a.path, b.path), strings.Compare(a.text, b.text))
	})
	return lines, nil
}

func (r *acceptedMigration) unknownWords(sql string, read []sourceLine) []string {
	return slices.DeleteFunc(slices.Clone(r.words), func(word string) bool {
		return strings.Contains(sql, word) || slices.ContainsFunc(read, func(line sourceLine) bool { return strings.Contains(line.text, word) })
	})
}

func linesBeyond(lines, others []sourceLine) []sourceLine {
	left := map[sourceLine]int{}
	for _, line := range others {
		left[line]++
	}
	var beyond []sourceLine
	for _, line := range lines {
		if left[line]--; left[line] < 0 {
			beyond = append(beyond, line)
		}
	}
	return beyond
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
