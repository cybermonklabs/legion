//go:build cgo

package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

const daemon = "packages/daemon"
const migrationFiles = ":(glob)" + daemon + "/internal/store/migrations/*.up.sql"

func main() {
	replay := flag.Bool("replay", false, "run previous daemon storage tests after applying the candidate migrations")
	static := flag.Bool("static", false, "check without PostgreSQL, and leave to --replay each index check that only the replay can make")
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
	var problems []error
	var accepted strings.Builder
	for filename := range strings.SplitSeq(string(bytes.TrimSuffix(paths, []byte{0})), "\x00") {
		if filename == "" {
			continue
		}
		sql, err := git("show", candidate+":"+filename)
		if err != nil {
			return err
		}
		part, err := classifyMigration(string(sql))
		part.path = filename
		part.record = recordFor(&accepted, filename, sql, previous)
		if err != nil {
			problems = append(problems, part.refuseStatements(&accepted, err))
		}
		loaded = append(loaded, part)
		targets = append(targets, part.changes...)
		for _, index := range part.indexes {
			index.Migration = filename
			indexes = append(indexes, index)
		}
	}
	fmt.Fprintf(out, "Daemon rollback check compared %s with %s: %d new migrations, %d schema changes to check\n", previous, candidate, len(loaded), len(targets))
	fmt.Fprint(out, accepted.String())
	if len(targets) > 0 {
		problems = append(problems, checkReferences(out, previous, loaded, targets))
	}
	if run == runWithReplay {
		if err := errors.Join(problems...); err != nil || len(loaded) == 0 {
			return err
		}
		release := strings.TrimPrefix(previousRef, "refs/tags/legion-")
		return replayMigrations(out, previous, release, candidate, len(loaded), indexes)
	}
	return finishWithoutReplay(out, problems, indexes, run)
}

// finishWithoutReplay ends a run without the replay. Each new index needs the replay to read the
// previous release's catalog. A standalone run refuses it; a static run lists it as left to the
// replay and refuses only what it found itself.
func finishWithoutReplay(out io.Writer, problems []error, indexes []indexCheck, run runKind) error {
	var needReplay []error
	for _, index := range indexes {
		if index.Method != "btree" {
			needReplay = append(needReplay, index.refusal("requires PostgreSQL replay to check the previous schema"))
			continue
		}
		needReplay = append(needReplay, index.refusal("requires PostgreSQL replay to prove column bounds in the previous release"))
	}
	if run != runStatic {
		return errors.Join(append(problems, needReplay...)...)
	}
	if len(needReplay) > 0 {
		fmt.Fprintf(out, "Left to the replay, which must pass: %d index checks\n", len(needReplay))
		for _, index := range needReplay {
			fmt.Fprintf(out, "needs the replay: %v\n", index)
		}
	}
	return errors.Join(problems...)
}

type migration struct {
	path     string
	record   *recordMatch
	changes  []columnChange
	indexes  []indexCheck
	refusals []statementRefusal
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
			source := reads[change.column]
			if source != "" {
				problems = append(problems, m.refuse(out, change.finding, fmt.Errorf("%s: %s (previous release uses it at %s)", m.path, change.description(), source)))
			} else if change.risk != "" {
				problems = append(problems, m.refuse(out, change.finding, fmt.Errorf("%s: %s", m.path, change.description())))
			}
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
