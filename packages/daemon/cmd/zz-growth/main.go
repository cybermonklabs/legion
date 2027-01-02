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
	"maps"
	"os"
	"os/exec"
	"path"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

const daemon = "packages/daemon"
const migrationFiles = ":(glob)" + daemon + "/internal/store/migrations/*.up.sql"

func main() {
	limitMemory()
	replay := flag.Bool("replay", false, "run previous daemon storage tests after applying the candidate migrations")
	apply := flag.String("apply-migrations", "", "apply candidate migrations to the isolated test template given by the replay")
	records := flag.Bool("records", false, "check only that the candidate has the file of each accepted-migration record")
	release := flag.Bool("release", false, "with --records: the candidate is a release of main, so a record whose file it lacks fails the check")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: migration-rollback-check [--replay] PREVIOUS_RELEASE CANDIDATE")
		fmt.Fprintln(os.Stderr, "       migration-rollback-check --records [--release] CANDIDATE")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *apply != "" && flag.NArg() == 0 && !*replay && !*records && !*release {
		exitOnError(applyReplayMigrations(context.Background(), os.Stdout, *apply))
		return
	}
	if *records {
		if flag.NArg() != 1 || *replay || *apply != "" {
			flag.Usage()
			os.Exit(2)
		}
		exitOnError(checkRecords(os.Stdout, flag.Arg(0), *release))
		return
	}
	if flag.NArg() != 2 || *apply != "" || *release {
		flag.Usage()
		os.Exit(2)
	}
	exitOnError(check(os.Stdout, flag.Arg(0), flag.Arg(1), *replay))
}

// limitMemory gives the Go heap a soft limit of nine tenths of the container's memory limit, when
// GOMEMLIMIT sets none. Without a limit the collector lets the heap grow to twice what is live, and
// the scan of a release's Go code holds several GiB live, so the kernel would kill the check first.
func limitMemory() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	for _, file := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if limit, ok := softMemoryLimit(string(data)); ok {
			debug.SetMemoryLimit(limit)
		}
		return
	}
}

// softMemoryLimit gives nine tenths of a cgroup's memory limit; false when it sets none ("max", or
// cgroup v1's value for no limit) or is no number.
func softMemoryLimit(text string) (int64, bool) {
	limit, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil || limit <= 0 || limit >= 1<<60 {
		return 0, false
	}
	return limit / 10 * 9, true
}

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

func check(out io.Writer, previousRef, candidateRef string, replay bool) error {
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
	var problems []error
	var accepted strings.Builder
	var lasting string
	var checked map[column]string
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
		if err != nil {
			problems = append(problems, part.refuseStatements(&accepted, err))
		}
		for i := range part.triggers {
			part.triggers[i].Record = recordReason(part.record, part.triggers[i].finding())
		}
		for i := range part.foreignKeys {
			part.foreignKeys[i].Record = recordReason(part.record, part.foreignKeys[i].finding())
		}
		loaded = append(loaded, part)
		targets = append(targets, part.changes...)
	}
	catalog := catalogOf(loaded)
	fmt.Fprintf(out, "Daemon rollback check compared %s with %s: %d new migrations, %d schema changes to check\n", previous, candidate, len(loaded), len(targets))
	fmt.Fprint(out, accepted.String())
	if len(targets) > 0 {
		problems = append(problems, checkReferences(out, previous, loaded, targets))
	}
	if replay {
		if err := errors.Join(problems...); err != nil || len(loaded) == 0 {
			return err
		}
		if len(catalog.Triggers)+len(catalog.ForeignKeys) > 0 {
			sources, err := releaseSources(previous)
			if err != nil {
				return fmt.Errorf("read previous daemon source at %s: %w", previous, err)
			}
			if err := catalog.readPrevious(sources); err != nil {
				return err
			}
			fmt.Fprintf(out, "The replay judges %d triggers and %d foreign keys of new tables against the previous schema, its functions and rules, "+
				"and %d distinct writes and %d table names in the previous release's Go SQL\n",
				len(catalog.Triggers), len(catalog.ForeignKeys), len(catalog.Writes), len(catalog.Names))
			fmt.Fprintln(out, catalog.Bounded)
		}
		release := strings.TrimPrefix(previousRef, "refs/tags/legion-")
		return runReplay(out, previous, release, candidate, len(loaded), catalog)
	}
	return errors.Join(append(problems, replayRefusals(out, catalog)...)...)
}

// runReplay is replayMigrations; a test replaces it to read the catalog check hands the replay.
var runReplay = replayMigrations

// catalogOf is what the replay checks for the loaded migrations, each check naming its migration.
func catalogOf(loaded []migration) replayCatalog {
	var catalog replayCatalog
	for _, part := range loaded {
		for _, index := range part.indexes {
			index.Migration = part.path
			catalog.Indexes = append(catalog.Indexes, index)
		}
		for _, trigger := range part.triggers {
			trigger.Migration = part.path
			catalog.Triggers = append(catalog.Triggers, trigger)
		}
		for _, fk := range part.foreignKeys {
			fk.Migration = part.path
			catalog.ForeignKeys = append(catalog.ForeignKeys, fk)
		}
	}
	return catalog
}

// readPrevious reads what the previous release's shipped code writes and which tables it names,
// for the replay to judge: the Go SQL and embedded files of the packages its main packages import.
func (catalog *replayCatalog) readPrevious(sources map[string]string) error {
	code, err := shippedSources(sources)
	if err != nil {
		return err
	}
	use, err := code.use()
	if err != nil {
		return err
	}
	catalog.Writes, catalog.Names, catalog.Bounded, catalog.Outside = use.Writes, use.Names, use.Bounded, use.Outside
	catalog.Shipped, catalog.Migrations = code.summary, code.migrations()
	return nil
}

// recordReason is the reason of the accepted-migration record that takes finding, or "" when no
// record does. The check still judges what a record takes, and a refusal of it prints the reason
// in place of failing.
func recordReason(record *recordMatch, finding string) string {
	if !record.take(finding) {
		return ""
	}
	return record.reason
}

// acceptedByRecord prints a refusal that an accepted-migration record takes, with the record's
// reason, as the record's own refusals do.
func acceptedByRecord(err error, reason string) string {
	return fmt.Sprintf("%v\naccepted by record: %s", err, reason)
}

// replayRefusals refuses each check that only the replay can make, for a run without it.
func replayRefusals(out io.Writer, catalog replayCatalog) []error {
	var problems []error
	for _, index := range catalog.Indexes {
		if index.Method != "btree" {
			problems = append(problems, index.refusal("requires PostgreSQL replay to check the previous schema"))
			continue
		}
		problems = append(problems, index.refusal("requires PostgreSQL replay to prove column bounds in the previous release"))
	}
	refuse := func(err error, record string) {
		if record == "" {
			problems = append(problems, err)
			return
		}
		fmt.Fprintln(out, acceptedByRecord(err, record))
	}
	for _, trigger := range catalog.Triggers {
		refuse(trigger.refusal("requires PostgreSQL replay to check the previous schema"), trigger.Record)
	}
	for _, fk := range catalog.ForeignKeys {
		refuse(fk.refusal("requires PostgreSQL replay to check the previous schema and the previous release's writes"), fk.Record)
	}
	return problems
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
	path        string
	record      *recordMatch
	changes     []columnChange
	indexes     []indexCheck
	triggers    []triggerCheck
	foreignKeys []foreignKeyCheck
	refusals    []statementRefusal
	// lasting names the first refused statement, other than a CREATE TRIGGER or a SET, whose effect
	// can last into later migrations.
	lasting string
	// checked maps each column that the candidate's new migrations through this one add with a
	// CHECK, under its name after this one, to the path of the migration that adds it, or to "" for
	// this one.
	checked map[column]string
}

func checkReferences(out io.Writer, previous string, loaded []migration, targets []columnChange) error {
	sources, err := daemonSources(previous)
	if err != nil {
		return fmt.Errorf("read previous daemon source at %s: %w", previous, err)
	}
	reads, err := previousReads(sources, targets)
	if err != nil {
		return err
	}
	var problems []error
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
	return treeSources(ref, daemon)
}

// releaseSources is the previous release's daemon source with the directory of each module its
// go.mod maps to a local directory outside it, which the daemon's programs build too. A directory
// the release does not hold is left out, and the shipped closure refuses an import that needs it.
func releaseSources(ref string) (map[string]string, error) {
	sources, err := daemonSources(ref)
	if err != nil {
		return nil, err
	}
	modules, ok := readGoModules(sources)
	if !ok {
		return sources, nil
	}
	for _, dir := range slices.Sorted(maps.Values(modules.dirs)) {
		if dir == daemon || strings.HasPrefix(dir, daemon+"/") || strings.HasPrefix(dir, "/") || dir == ".." || strings.HasPrefix(dir, "../") {
			continue
		}
		if _, err := git("cat-file", "-e", ref+":"+dir); err != nil {
			continue
		}
		more, err := treeSources(ref, dir)
		if err != nil {
			return nil, fmt.Errorf("read %s, which a replace directive of %s/go.mod names: %w", dir, daemon, err)
		}
		maps.Copy(sources, more)
	}
	return sources, nil
}

// treeSources reads the files below dir at ref, except Go test files.
func treeSources(ref, dir string) (map[string]string, error) {
	archive, err := git("archive", "--format=tar", ref, dir)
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
		if file.Typeflag != tar.TypeReg || strings.HasSuffix(file.Name, "_test.go") {
			continue
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		sources[file.Name] = string(content)
	}
}
