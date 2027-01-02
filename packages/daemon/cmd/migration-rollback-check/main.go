//go:build cgo

package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
)

const daemon = "packages/daemon"
const migrationFiles = ":(glob)" + daemon + "/internal/store/migrations/*.up.sql"

func main() {
	replay := flag.Bool("replay", false, "run previous daemon storage tests after applying the candidate migrations")
	static := flag.Bool("static", false, "check without PostgreSQL, and leave to --replay each index check and record proof that only the replay can make")
	apply := flag.String("apply-migrations", "", "apply candidate migrations to the isolated test template given by the replay")
	records := flag.Bool("records", false, "check only that the candidate has the file of each accepted-migration record")
	release := flag.Bool("release", false, "with --records: the candidate is a release of main, so a record whose file it lacks fails the check")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: migration-rollback-check [--replay | --static] PREVIOUS_RELEASE CANDIDATE")
		fmt.Fprintln(os.Stderr, "       migration-rollback-check --records [--release] CANDIDATE")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *apply != "" && flag.NArg() == 0 && !*replay && !*static && !*records && !*release {
		exitOnError(applyReplayMigrations(context.Background(), os.Stdout, *apply))
		return
	}
	if *records {
		if flag.NArg() != 1 || *replay || *static || *apply != "" {
			flag.Usage()
			os.Exit(2)
		}
		exitOnError(checkRecords(os.Stdout, flag.Arg(0), *release))
		return
	}
	if flag.NArg() != 2 || *apply != "" || *release || *replay && *static {
		flag.Usage()
		os.Exit(2)
	}
	run := runStandalone
	if *replay {
		run = runWithReplay
	} else if *static {
		run = runStatic
	}
	exitOnError(check(os.Stdout, flag.Arg(0), flag.Arg(1), run))
}

// runKind says what a run does with a check that only the replay can make.
type runKind int

const (
	// runStandalone refuses it: nothing else will make the check.
	runStandalone runKind = iota
	// runStatic lists it as left to the replay, which a separate run with the replay must pass.
	runStatic
	// runWithReplay makes it.
	runWithReplay
)

func exitOnError(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func git(args ...string) ([]byte, error) {
	output, err := exec.Command("git", args...).Output()
	if err == nil {
		return output, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(exit.Stderr))
	}
	return nil, fmt.Errorf("git %s: %w", args[0], err)
}

func commit(ref string) (string, error) {
	if strings.HasPrefix(ref, "refs/tags/") {
		tag, err := git("show-ref", "--verify", "--hash", "--", ref)
		if err != nil {
			return "", err
		}
		ref = string(bytes.TrimSpace(tag))
	}
	output, err := git("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return string(bytes.TrimSpace(output)), err
}

func check(out io.Writer, previousRef, candidateRef string, run runKind) error {
	previous, err := commit(previousRef)
	if err != nil {
		return fmt.Errorf("resolve previous daemon release %q: %w", previousRef, err)
	}
	candidate, err := commit(candidateRef)
	if err != nil {
		return fmt.Errorf("resolve daemon release candidate %q: %w", candidateRef, err)
	}
	if _, err := git("merge-base", "--is-ancestor", previous, candidate); err != nil {
		return fmt.Errorf("previous release %s must be an ancestor of candidate %s: %w", previous, candidate, err)
	}
	paths, err := git("diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", previous, candidate, "--", migrationFiles)
	if err != nil {
		return err
	}
	var loaded []migration
	var targets []columnChange
	var indexes []indexCheck
	var added []string
	problems := []error{malformedRecords()}
	var accepted strings.Builder
	var lasting string
	var checked map[column]string
	var proofs []recordProof
	var filenames, sqls []string
	for _, filename := range migrationOrder(strings.Split(string(bytes.TrimSuffix(paths, []byte{0})), "\x00")) {
		sql, err := git("show", candidate+":"+filename)
		if err != nil {
			return err
		}
		part, err := classifyMigrationAfter(string(sql), lasting, checked)
		if lasting == "" && part.lasting != "" {
			lasting = part.lasting + " in " + filename
		}
		if part.checked != nil {
			checked = make(map[column]string, len(part.checked))
			for c, origin := range part.checked {
				if origin == "" {
					origin = filename
				}
				checked[c] = origin
			}
		}
		part.path = filename
		part.record = recordFor(&accepted, filename, sql, previous)
		if part.record != nil && part.record.replayProvesNoSchemaChange {
			proofs = append(proofs, recordProof{Version: part.record.version, Migration: path.Base(filename), FileSHA256: part.record.fileSHA256, Previous: previous, path: filename})
		}
		if err != nil {
			problems = append(problems, part.refuseStatements(&accepted, err))
		}
		loaded = append(loaded, part)
		filenames = append(filenames, filename)
		sqls = append(sqls, string(sql))
		added = append(added, addedColumns(string(sql))...)
		targets = append(targets, part.changes...)
		for _, index := range part.indexes {
			index.Migration = filename
			indexes = append(indexes, index)
		}
	}
	// A previous release's function can write a new column's name without a table name, after any
	// migration, each of which PostgreSQL commits on its own. An error reading the previous release's
	// functions joins the candidate's other problems.
	scan := len(targets) > 0
	named, err := functionNameChanges(previous, filenames, sqls)
	if err != nil {
		problems = append(problems, err)
	}
	for i, changes := range named {
		loaded[i].changes = append(loaded[i].changes, changes...)
		targets = append(targets, changes...)
	}
	fmt.Fprintf(out, "Daemon rollback check compared %s with %s: %d new migrations, %d schema changes to check\n", previous, candidate, len(loaded), len(targets))
	fmt.Fprint(out, accepted.String())
	if len(targets) > 0 {
		problems = append(problems, checkReferences(out, previous, loaded, targets, scan))
	}
	if run == runWithReplay {
		if err := errors.Join(problems...); err != nil || len(loaded) == 0 {
			return err
		}
		release := strings.TrimPrefix(previousRef, "refs/tags/legion-")
		return replayMigrations(out, previous, release, candidate, len(loaded), indexes, added, proofs)
	}
	return finishWithoutReplay(out, problems, indexes, proofs, run)
}

// finishWithoutReplay ends a run without the replay. Each new index needs the replay to read the
// previous release's catalog, and each record proof needs the replay to read the previous release's
// schema. A standalone run refuses each of them; a static run lists each as left to the replay and
// refuses only what it found itself.
func finishWithoutReplay(out io.Writer, problems []error, indexes []indexCheck, proofs []recordProof, run runKind) error {
	var needReplay []error
	for _, index := range indexes {
		reason := "requires PostgreSQL replay to prove column bounds in the previous release"
		if index.Method != "btree" {
			reason = "requires PostgreSQL replay to check the previous schema"
		}
		needReplay = append(needReplay, index.refusal(reason))
	}
	var unproved []error
	for _, proof := range proofs {
		unproved = append(unproved, fmt.Errorf("record %d requires PostgreSQL replay to prove that migration %s changes nothing in the schema of previous release %s", proof.Version, proof.path, proof.Previous))
	}
	if run != runStatic {
		return errors.Join(slices.Concat(problems, needReplay, unproved)...)
	}
	if len(needReplay) > 0 {
		fmt.Fprintf(out, "Left to the replay, which must pass: %d index checks\n", len(needReplay))
		for _, need := range needReplay {
			fmt.Fprintf(out, "needs the replay: %v\n", need)
		}
	}
	if len(unproved) > 0 {
		fmt.Fprintf(out, "Left to the replay, which must pass: %d record proofs\n", len(unproved))
		for _, need := range unproved {
			fmt.Fprintf(out, "needs the replay: %v\n", need)
		}
	}
	return errors.Join(problems...)
}

// migrationOrder sorts migration paths by the number their file name starts with, the version in
// whose order Migrate applies them, whatever order git listed them in.
func migrationOrder(paths []string) []string {
	paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return p == "" })
	version := func(p string) int {
		digits, _, _ := strings.Cut(path.Base(p), "_")
		number, _ := strconv.Atoi(digits)
		return number
	}
	slices.SortStableFunc(paths, func(a, b string) int { return cmp.Or(cmp.Compare(version(a), version(b)), strings.Compare(a, b)) })
	return paths
}

type migration struct {
	path     string
	record   *recordMatch
	changes  []columnChange
	indexes  []indexCheck
	refusals []statementRefusal
	// lasting names the first refused statement, other than a CREATE TRIGGER or a SET, whose effect
	// can last into later migrations.
	lasting string
	// checked maps each column that the candidate's new migrations through this one add with a
	// CHECK, under its name after this one, to the path of the migration that adds it, or to "" for
	// this one.
	checked map[column]string
}

// checkReferences refuses each change of the candidate's migrations whose risk is stated, or whose
// column the previous daemon's Go source reads. scan says that a change needs that read: a function's
// refusal states its risk, so it needs none, and an error reading the source refuses beside the
// refusals that state their risk.
func checkReferences(out io.Writer, previous string, loaded []migration, targets []columnChange, scan bool) error {
	var problems []error
	var reads map[column]string
	if scan {
		sources, err := daemonSources(previous)
		if err != nil {
			err = fmt.Errorf("read previous daemon source at %s: %w", previous, err)
		} else {
			reads, err = previousReads(sources, targets)
		}
		if err != nil {
			problems = append(problems, err)
		}
	}
	for _, m := range loaded {
		for _, change := range m.changes {
			problem := change.description()
			if source := reads[change.column]; source != "" {
				problem += fmt.Sprintf(" (previous release uses it at %s)", source)
			} else if change.risk == "" {
				continue
			}
			if change.finding != "" {
				problem += "\nrecord finding: " + change.finding
			}
			problems = append(problems, m.refuse(out, change.finding, fmt.Errorf("%s: %s", m.path, problem)))
		}
	}
	return errors.Join(problems...)
}

func daemonSources(ref string) (map[string]string, error) {
	archive, err := git("archive", "--format=tar", ref, daemon)
	if err != nil {
		return nil, err
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	sources := map[string]string{}
	for {
		file, err := reader.Next()
		if err == io.EOF {
			return sources, nil
		}
		if err != nil {
			return nil, err
		}
		if file.Typeflag != tar.TypeReg || !strings.HasSuffix(file.Name, ".go") || strings.HasSuffix(file.Name, "_test.go") {
			continue
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		sources[file.Name] = string(content)
	}
}
