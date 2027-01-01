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
//
// The record applies against the commits in previous alone, unless later says why the audit holds for
// each later release that lacks the migration. It then applies against a descendant of one of them too.
type acceptedMigration struct {
	version    int
	path       string
	fileSHA256 string
	previous   []string
	later      string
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
	version:    20270101051500,
	path:       daemon + "/internal/store/migrations/20270101051500_decisions_step_gone.up.sql",
	fileSHA256: "94648aa2f99fd94d478c0bf9fbe6f1d7e2d24fb3393a45557c5a4a2c390c31c8",
	previous:   []string{"4f379cece97a052efffb896fd667cc54f8d84016"},
	later: "the reads that pass over a row of the step leave the daemon in the change that adds this migration, so each release without it has them, " +
		"and no release since the contract entry 20261202213731 writes such a row.",
	findings: []string{"DO sha256:c6dda234214e2aa10e307733373a0e0dd5419d43f5e38107f363032d6e972c01"},
	reason: "the DO block writes rows alone, and only those of the design-gate step decisions. " +
		"It deletes them from design_gates and readmitted_approvals, takes the step out of payload in outbox rows of the kind design_gates_publish, " +
		"and sets the nullable ready_pending_step and ready_pending_version of issues to null together. " +
		"It runs no DDL and no dynamic SQL, calls built-in functions alone, and sets no setting, search path, default or constraint. " +
		"The triggers of these tables that it fires are legion_tree_fence, which checks nothing outside a fenced transaction, " +
		"issues_hold_reason_follows_hold, which clears hold_reason where the issue is not held, and the marks of the selected claim states. " +
		"49.0.0 (4f379cec) writes no row of the step, passes over one that it reads, and names the two columns of issues in its migrations alone.",
}, {
	version:    20270101090740,
	path:       daemon + "/internal/store/migrations/20270101090740_actor_owners.up.sql",
	fileSHA256: "077fded30b490706a10f4dacaa684a96a046e3b1b556e8a6c15907473c5f1959",
	previous: []string{"a4c3b9e628300a1794e1cf9e77d8766c781050b2", "0e0422dc4ed3b80670c5fdd4ed6e8e78ec32b370", "bb164fe089367e6ca7c188526caecd7e3d9907af", "73a2d3cac01f197d0b068a5dd17f817c20b49628", "fa79dfd4a4ebb066d4d73f4550288e935d950b5a",
		"7bc5c6d528985d376b1b0535a88af174beedda98", "95f8f398165e3f6d269a1c041680f5a8faa83c88", "c17e150292ed69ec65047984001a967a535c8553",
		"455f47731aee9c9fc04869f7570f4304b194dfd0", "2f7abf5fe083924b508b13a51b4e4392a1405da6", "6b009096ed4b6ceae2502091229418c93ac04b50", "8651a9fd6b8ba39c8c5bde552dbc90fc5be9337a",
		"449952897e16e199f5dc5ea06790f256d186247c", "64bb9e74b18d6e52b5e54c3374b09b44f3a76cf4", "d140d9d61d699fd7f801128eda33e4a1bdd046e8", "37919afe5d8bc2f142ae78a543e264f6226e3494",
		"ef966fb4f49c6481cbb8c228252e28d68a1d8bd6", "fba5237a987ba2ac8db29c7d1d4f5bd16c2907ff", "4f379cece97a052efffb896fd667cc54f8d84016", "a2ce8e9a73cfafd1d0c033bc0190cd841fd06939",
		"c9cbaba8667c190af0f686ff1338d479b91ae654", "712f0b70d2f5163b016e99a09138731380f24da5", "9ecc572bde9258c9fee60d950b83428654b2832a", "b19cafb0efc1408ad8b55dd855766b1476be6487",
		"ed34e573a04cd4d054c51a5ad5283a12a921811c", "fd8c21f7ec494d3e95d784ea8d138657f97b9641", "d490047bd509af1c1ba9a036add27aef3b77eb49", "77cf3658d222a6a944a965239ebac14d02eff711",
		"466738af8418ef7d1be0e881b60fdba6ba3a5255", "2f1a6c395d2bca0947b7140fa8536d0899f9278d"},
	findings: []string{
		"CREATE TRIGGER actor_owners_tree_fence ON public.actor_owners",
		"CREATE TRIGGER actor_owners_truncate_fence ON public.actor_owners",
	},
	reason: "the two triggers are on actor_owners, a table that this migration makes, and run legion_tree_fence, which writes no row. " +
		"No earlier release knows the table: none of 43.3.0 (a4c3b9e6), 44.0.0 (0e0422dc), 45.0.0 (bb164fe0), 45.1.0 (73a2d3ca), 45.2.0 (fa79dfd4), 45.3.0 (7bc5c6d5), 45.4.0 (95f8f398), 45.5.0 (c17e1502), 46.0.0 (455f4773), 47.0.0 (2f7abf5f), 47.1.0 (6b009096), 47.2.0 (8651a9fd), 47.3.0 (44995289), 47.4.0 (64bb9e74), 47.5.0 (d140d9d6), 48.0.0 (37919afe), 48.1.0 (ef966fb4), 48.2.0 (fba5237a), 49.0.0 (4f379cec), 49.1.0 (a2ce8e9a), 49.1.1 (c9cbaba8), 49.1.2 (712f0b70), 49.1.3 (9ecc572b), 49.2.0 (b19cafb0), 50.0.0 (ed34e573), 50.0.1 (fd8c21f7), 50.0.2 (d490047b), 50.0.3 (77cf3658), 50.0.4 (466738af) and 51.0.0 (2f1a6c39) names actor_owners, so no write of theirs reaches the triggers. " +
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
		sum := sha256.Sum256(sql)
		if got := hex.EncodeToString(sum[:]); got != record.fileSHA256 {
			fmt.Fprintf(out, "record %d does not accept %s: its SHA-256 at the candidate is %s, the record's is %s\n", record.version, path, got, record.fileSHA256)
			return nil
		}
		switch {
		case slices.Contains(record.previous, previous):
		case record.coversLater(previous):
			fmt.Fprintf(out, "record %d holds for %s against previous commit %s, a release after its audit: %s\n", record.version, path, previous, record.later)
		default:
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

func (r *acceptedMigration) coversLater(previous string) bool {
	return r.later != "" && slices.ContainsFunc(r.previous, func(audited string) bool {
		_, err := git("merge-base", "--is-ancestor", audited, previous)
		return err == nil
	})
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
