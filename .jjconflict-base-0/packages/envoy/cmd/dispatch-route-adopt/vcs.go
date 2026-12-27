package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

func jjOutput(dir string, args ...string) (string, error) {
	command := exec.Command("jj", args...)
	command.Dir = dir
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("jj %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func jjLine(dir string, args ...string) (string, error) {
	output, err := jjOutput(dir, args...)
	return strings.TrimSpace(output), err
}

func (g gitRepo) sidesOf(into string) (here, there string, err error) {
	if g.jj {
		if here, err = jjLine(g.root, "log", "--no-graph", "-r", "@", "-T", "commit_id"); err != nil {
			return "", "", err
		}
		if there, err = jjLine(g.root, "log", "--no-graph", "-r", into, "-T", "commit_id"); err != nil {
			return "", "", fmt.Errorf("%s names no commit jj knows: %w", into, err)
		}
		return here, there, nil
	}
	if here, err = g.line("rev-parse", "HEAD"); err != nil {
		return "", "", err
	}
	if there, err = g.line("rev-parse", "--verify", into+"^{commit}"); err != nil {
		return "", "", fmt.Errorf("%s names no commit: %w", into, err)
	}
	return here, there, nil
}

func (g gitRepo) defaultRevision() string {
	if g.jj {
		return `exactly(remote_bookmarks(exact:"main", exact:"origin"), 1)`
	}
	return "origin/main"
}

func (g gitRepo) startMerge(into, here, there string) error {
	if g.jj {
		ancestor := g.command("merge-base", "--is-ancestor", there, here).Run()
		var exit *exec.ExitError
		switch {
		case ancestor == nil:
			return fmt.Errorf("%s is an ancestor of the branch (the branch holds %s already), so there is no merge to make: nothing is merged and nothing is written", into, into)
		case !errors.As(ancestor, &exit) || exit.ExitCode() != 1:
			return fmt.Errorf("git merge-base --is-ancestor %s %s: %w, so nothing is merged", there, here, ancestor)
		}
		if _, err := jjOutput(g.root, "new", here, there, "-m", "merge "+into); err != nil {
			return fmt.Errorf("jj new %s %s failed, so nothing is merged: %w", here, there, err)
		}
		return nil
	}
	_, mergeErr := g.run("merge", "--no-commit", "--no-ff", there)
	mergeHead, err := g.mergeHead()
	if err != nil {
		return fmt.Errorf("%w\ngit merge %s ran, and whether it left a merge is unread: if `git -C %s status` says a merge is in progress, end it with %s", err, into, shellQuoted(g.root), g.gitAbort())
	}
	if mergeHead == "" {
		if mergeErr != nil {
			return fmt.Errorf("git merge %s failed and left no merge in progress, so nothing is merged and nothing is written: %w", into, mergeErr)
		}
		return fmt.Errorf("git merge %s left no MERGE_HEAD (the branch holds %s already, or git made no merge of it), so nothing is merged and nothing is written", into, into)
	}
	if mergeHead != there {
		return fmt.Errorf("git merge %s left MERGE_HEAD at %s, and this step read %s: nothing is adopted into a merge it did not make; end it with %s", into, mergeHead, there, g.gitAbort())
	}
	return nil
}

func (g gitRepo) mergeHead() (string, error) {
	output, err := g.command("rev-parse", "-q", "--verify", "MERGE_HEAD").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(output) == 0 {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("git rev-parse -q --verify MERGE_HEAD: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

func shellQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (g gitRepo) gitAbort() string {
	return fmt.Sprintf("`git -C %s merge --abort`", shellQuoted(g.root))
}

func (g gitRepo) jjLeave(branchSide string, branchSideEmpty bool) string {
	back := "new"
	if branchSideEmpty {
		back = "edit"
	}
	return fmt.Sprintf("`jj -R %s abandon @`, then `jj -R %s %s %s`", shellQuoted(g.root), shellQuoted(g.root), back, branchSide)
}

func (g gitRepo) leaveTheMerge(here string, written []string) string {
	if g.jj {
		return g.jjLeave(here, true)
	}
	text := fmt.Sprintf("`git -C %s reset -q --hard HEAD`", shellQuoted(g.root))
	if len(written) == 0 {
		return text
	}
	paths := make([]string, len(written))
	for index, name := range written {
		paths[index] = shellQuoted(path.Join(apiDir, name))
	}
	return text + fmt.Sprintf(", then `git -C %s clean -q -f -x -- %s`", shellQuoted(g.root), strings.Join(paths, " "))
}

func (g gitRepo) refuseATreeThisDidNotStart() error {
	const lost = "any resolution you have already made in that merge is lost, this step's route files included"
	if g.jj {
		parents, err := jjOutput(g.root, "log", "--no-graph", "-r", "@", "-T",
			`parents.map(|c| c.commit_id() ++ " " ++ if(c.empty(), "empty", "changed")).join("\n") ++ "\n"`)
		if err != nil {
			return err
		}
		if lines := strings.Split(strings.TrimSpace(parents), "\n"); len(lines) > 1 {
			first, emptiness, _ := strings.Cut(lines[0], " ")
			return fmt.Errorf("@ is a merge already, and this step makes the merge itself: return to its first parent, the branch side, with %s, and run this again (%s; every other commit is untouched)", g.jjLeave(first, emptiness == "empty"), lost)
		}
		empty, err := jjLine(g.root, "log", "--no-graph", "-r", "@", "-T", "empty")
		if err != nil {
			return err
		}
		if empty != "true" {
			changed, err := jjOutput(g.root, "diff", "--summary", "-r", "@")
			if err != nil {
				return err
			}
			return fmt.Errorf("@ holds changes of its own, and this step begins from a commit nobody has touched: describe them and run `jj -R %s new` to sit on a fresh commit, then run this again:\n%s", shellQuoted(g.root), strings.TrimRight(changed, "\n"))
		}
		return nil
	}
	if mergeHead, err := g.mergeHead(); err != nil {
		return err
	} else if mergeHead != "" {
		return fmt.Errorf("a merge is in progress, and this step makes the merge itself: end it with %s and run this again (%s; everything committed is untouched)", g.gitAbort(), lost)
	}
	changed, err := g.run("status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(changed)) != "" {
		return fmt.Errorf("the tree holds changes, and this step begins from a tree nobody has touched: commit them, or stash them with `git -C %s stash -u`, then run this again:\n%s", shellQuoted(g.root), strings.TrimRight(string(changed), "\n"))
	}
	return nil
}

func (g gitRepo) stage(names, removed []string) error {
	if g.jj {
		for _, name := range removed {
			if err := os.Remove(filepath.Join(g.root, apiDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	if len(names) > 0 {
		if _, err := g.run(append([]string{"add", "--"}, prefixed(names)...)...); err != nil {
			return err
		}
	}
	if len(removed) > 0 {
		if _, err := g.run(append([]string{"rm", "-q", "-f", "--ignore-unmatch", "--"}, prefixed(removed)...)...); err != nil {
			return err
		}
	}
	return nil
}

func prefixed(names []string) []string {
	paths := make([]string, len(names))
	for index, name := range names {
		paths[index] = path.Join(apiDir, name)
	}
	return paths
}

func readIfPresent(src tree, name string) ([]byte, bool, error) {
	content, err := src.read(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return content, true, nil
}

type conflictSides struct {
	base, ours, theirs []byte
}

func (g gitRepo) recordConflict(name string, sides conflictSides) error {
	if g.jj {
		return nil
	}
	stages := []struct {
		stage   int
		content []byte
	}{{1, sides.base}, {2, sides.ours}, {3, sides.theirs}}
	var index strings.Builder
	for _, entry := range stages {
		if entry.content == nil {
			continue
		}
		blob, err := g.hashObject(entry.content)
		if err != nil {
			return err
		}
		fmt.Fprintf(&index, "100644 %s %d\t%s\n", blob, entry.stage, path.Join(apiDir, name))
	}
	if _, err := g.run("rm", "-q", "-f", "--cached", "--ignore-unmatch", "--", path.Join(apiDir, name)); err != nil {
		return err
	}
	command := g.command("update-index", "--index-info")
	command.Stdin = strings.NewReader(index.String())
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("git update-index --index-info for %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (g gitRepo) hashObject(content []byte) (string, error) {
	command := g.command("hash-object", "-w", "--stdin")
	command.Stdin = bytes.NewReader(content)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("git hash-object: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
