//go:build cgo

package main

import (
	"archive/tar"
	"bytes"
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
	candidateTag := flag.String("candidate-release", "", "reserved Legion release tag at the candidate commit")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: migration-rollback-check [--candidate-release TAG] PREVIOUS_RELEASE CANDIDATE")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 2 {
		flag.Usage()
		os.Exit(2)
	}
	if err := check(os.Stdout, flag.Arg(0), flag.Arg(1), *candidateTag); err != nil {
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

func check(out io.Writer, previousRef, candidateRef, candidateTag string) error {
	previous, err := commit(previousRef)
	if err != nil {
		return fmt.Errorf("resolve previous daemon release %q: %w", previousRef, err)
	}
	candidate, err := commit(candidateRef)
	if err != nil {
		return fmt.Errorf("resolve daemon release candidate %q: %w", candidateRef, err)
	}
	if candidateTag != "" {
		if !releaseTag.MatchString(candidateTag) {
			return fmt.Errorf("invalid candidate release tag %q", candidateTag)
		}
		tagged, err := commit("refs/tags/" + candidateTag)
		if err != nil {
			return fmt.Errorf("resolve reserved candidate release %q: %w", candidateTag, err)
		}
		if tagged != candidate {
			return fmt.Errorf("candidate release tag %s points to %s, not candidate %s", candidateTag, tagged, candidate)
		}
	}
	accepted, err := candidateAllowances(candidate)
	if err != nil {
		return fmt.Errorf("read %s from %s: %w", allowancesFile, candidate, err)
	}
	if _, err := git("merge-base", "--is-ancestor", previous, candidate); err != nil {
		return fmt.Errorf("previous release %s must be an ancestor of candidate %s: %w", previous, candidate, err)
	}
	paths, err := git("diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", previous, candidate, "--", migrationFiles)
	if err != nil {
		return err
	}
	type migration struct {
		path    string
		changes []columnChange
	}
	var migrations []migration
	var targets []columnChange
	for filename := range strings.SplitSeq(string(bytes.TrimSuffix(paths, []byte{0})), "\x00") {
		if filename == "" {
			continue
		}
		sql, err := git("show", candidate+":"+filename)
		if err != nil {
			return err
		}
		changes, err := changesInMigration(string(sql))
		if err != nil {
			return fmt.Errorf("parse migration %s: %w", filename, err)
		}
		migrations = append(migrations, migration{filename, changes})
		targets = append(targets, changes...)
	}
	fmt.Fprintf(out, "Daemon rollback check compared %s with %s: %d new migrations, %d column drops or renames\n", previous, candidate, len(migrations), len(targets))
	if len(targets) == 0 {
		return nil
	}
	sources, err := daemonSources(previous)
	if err != nil {
		return fmt.Errorf("read previous daemon source at %s: %w", previous, err)
	}
	reads, err := previousReads(sources, targets)
	if err != nil {
		return err
	}
	var problems []error
	for _, m := range migrations {
		decision := accepted.decisionFor(m.path, previousRef, candidateTag)
		for _, change := range m.changes {
			source := reads[change.column]
			if source == "" {
				continue
			}
			if decision != "" {
				fmt.Fprintf(out, "%s: %s (previous release reads it at %s; accepted by %s)\n", m.path, change.description(), source, decision)
				continue
			}
			problems = append(problems, fmt.Errorf("%s: %s (previous release reads it at %s)", m.path, change.description(), source))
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
