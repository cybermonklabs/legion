//go:build cgo

package main

import (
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
	static := flag.Bool("static", false, "check without PostgreSQL, and leave to --replay each index check that only the replay can make; with --records: check the records as a pull request's static check, which also refuses a record whose file the previous release already has")
	apply := flag.String("apply-migrations", "", "apply candidate migrations to the isolated test template given by the replay")
	records := flag.Bool("records", false, "check only the accepted-migration records; with --release or --static, against the previous release and the candidate")
	release := flag.Bool("release", false, "with --records: check the records as a release of main, which refuses a record when the candidate lacks its file, or lacks its exact bytes where the previous release lacks the file, and names in a warning a record whose file the previous release already has")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: migration-rollback-check [--replay | --static] PREVIOUS_RELEASE CANDIDATE")
		fmt.Fprintln(os.Stderr, "       migration-rollback-check --records [--release | --static] PREVIOUS_RELEASE CANDIDATE")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *apply != "" && flag.NArg() == 0 && !*replay && !*static && !*records && !*release {
		exitOnError(applyReplayMigrations(context.Background(), os.Stdout, *apply))
		return
	}
	if *records {
		if flag.NArg() != 2 || *replay || *release && *static || *apply != "" {
			flag.Usage()
			os.Exit(2)
		}
		run := recordsUnchecked
		if *release {
			run = recordsOfARelease
		} else if *static {
			run = recordsOfAStaticCheck
		}
		exitOnError(checkRecords(os.Stdout, flag.Arg(0), flag.Arg(1), run))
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
	return gitOutput(exec.Command("git", args...), args[0])
}

func gitOutput(cmd *exec.Cmd, command string) ([]byte, error) {
	output, err := cmd.Output()
	if err == nil {
		return output, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, fmt.Errorf("git %s: %w: %s", command, err, bytes.TrimSpace(exit.Stderr))
	}
	return nil, fmt.Errorf("git %s: %w", command, err)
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
	var problems []error
	var accepted strings.Builder
	var lasting string
	var checked map[column]string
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
		return replayMigrations(out, previous, release, candidate, len(loaded), indexes, added)
	}
	return finishWithoutReplay(out, problems, indexes, run)
}

// finishWithoutReplay ends a run without the replay. Each new index needs the replay to read the
// previous release's catalog. A standalone run refuses it; a static run lists it as left to the
// replay and refuses only what it found itself.
func finishWithoutReplay(out io.Writer, problems []error, indexes []indexCheck, run runKind) error {
	var needReplay []error
	for _, index := range indexes {
		reason := "requires PostgreSQL replay to prove column bounds in the previous release"
		if index.Method != "btree" {
			reason = "requires PostgreSQL replay to check the previous schema"
		}
		needReplay = append(needReplay, index.refusal(reason))
	}
	if run != runStatic {
		return errors.Join(append(problems, needReplay...)...)
	}
	if len(needReplay) > 0 {
		fmt.Fprintf(out, "Left to the replay, which must pass: %d index checks\n", len(needReplay))
		for _, need := range needReplay {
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
	return treeFiles(ref, daemon, func(name string) bool {
		return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
	})
}

func treeFiles(ref, dir string, keep func(name string) bool) (map[string]string, error) {
	tree, err := git("ls-tree", "-r", "-z", "--full-tree", ref, "--", dir)
	if err != nil {
		return nil, err
	}
	var paths, ids []string
	for entry := range strings.SplitSeq(string(tree), "\x00") {
		if entry == "" {
			continue
		}
		info, name, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(info)
		if len(fields) != 3 {
			return nil, fmt.Errorf("git ls-tree: cannot read entry %q", entry)
		}
		if fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") || !strings.HasPrefix(name, dir+"/") || !keep(name) {
			continue
		}
		paths = append(paths, name)
		ids = append(ids, fields[2])
	}
	sources := make(map[string]string, len(paths))
	if len(ids) == 0 {
		return sources, nil
	}
	if err := fetchMissingBlobs(ids); err != nil {
		return nil, err
	}
	read := exec.Command("git", "cat-file", "--batch")
	read.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	output, err := gitOutput(read, "cat-file")
	if err != nil {
		return nil, err
	}
	for i, name := range paths {
		header, rest, _ := bytes.Cut(output, []byte{'\n'})
		fields := strings.Fields(string(header))
		if len(fields) != 3 || fields[0] != ids[i] || fields[1] != "blob" {
			return nil, fmt.Errorf("git cat-file --batch: read %q for %s, want the header of blob %s", header, name, ids[i])
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("git cat-file --batch: cannot read the %s bytes of %s", fields[2], name)
		}
		sources[name] = string(rest[:size])
		output = rest[size+1:]
	}
	return sources, nil
}

func fetchMissingBlobs(ids []string) error {
	promisors, err := git("config", "--type=bool", "--get-regexp", `^remote\..+\.promisor$`)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	if err != nil {
		return err
	}
	var remotes []string
	for line := range strings.Lines(string(promisors)) {
		key, ok := strings.CutSuffix(strings.TrimSpace(line), " true")
		if remote := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".promisor"); ok && !slices.Contains(remotes, remote) {
			remotes = append(remotes, remote)
		}
	}
	if len(remotes) == 0 {
		return nil
	}
	present := exec.Command("git", "cat-file", "--batch-check=%(objectname)")
	present.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	present.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	listed, err := gitOutput(present, "cat-file")
	if err != nil {
		return err
	}
	var missing []string
	for line := range strings.Lines(string(listed)) {
		if id, ok := strings.CutSuffix(strings.TrimSpace(line), " missing"); ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	for _, remote := range remotes {
		var stderr lastBytes
		fetch := exec.Command("git", "-c", "fetch.negotiationAlgorithm=noop", "fetch", "--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--no-auto-maintenance", "--filter=blob:none", "--stdin", "--end-of-options", remote)
		fetch.Stdin, fetch.Stderr = strings.NewReader(strings.Join(missing, "\n")+"\n"), &stderr
		err := fetch.Run()
		if err == nil {
			break
		}
		fmt.Fprintf(os.Stderr, "git fetch of the missing previous blobs from promisor remote %q failed (%v):\n%s", remote, err, stderr)
	}
	return nil
}

type lastBytes []byte

func (b *lastBytes) Write(p []byte) (int, error) {
	*b = append(*b, p...)
	if extra := len(*b) - 64<<10; extra > 0 {
		*b = (*b)[extra:]
	}
	return len(p), nil
}
