package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	legionclaim "github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/lookpath"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

const jjCommitTemplate = `change_id ++ "\0" ++ commit_id ++ "\0" ++ hidden ++ "\0" ++ current_working_copy ++ "\0" ++ author.email() ++ "\0" ++ trailers.filter(|t| t.key() == "Legion-Role").map(|t| t.value()).join("\n") ++ "\0"`

type jjCommitRead struct {
	change, commit  string
	hidden, working bool
	email           string
	role            legionclaim.Role
}

func (s *jjStep) readEach(words []string) ([]jjCommitRead, error) {
	return jjEachOnce(words, s.read, func(c jjCommitRead) string { return c.commit })
}

func (s *jjStep) read(revset string) ([]jjCommitRead, error) {
	out, err := s.jj(s.env, "--color=never", "log", "--no-graph", "-r", revset, "-T", jjCommitTemplate)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(out, "\x00")
	if len(fields)%6 != 1 || fields[len(fields)-1] != "" {
		return nil, fmt.Errorf("jj log -r %s printed %q, which is not one record of six fields for each commit", revset, out)
	}
	commits := make([]jjCommitRead, 0, len(fields)/6)
	for i := 0; i+6 < len(fields); i += 6 {
		role, _, _ := strings.Cut(fields[i+5], "\n")
		commits = append(commits, jjCommitRead{
			change: fields[i], commit: fields[i+1], hidden: fields[i+2] == "true", working: fields[i+3] == "true",
			email: fields[i+4], role: legionclaim.Role(role),
		})
	}
	return commits, nil
}

func (s *jjStep) ids(revset string) (ids []string, working string, err error) {
	out, err := s.jj(s.env, "--color=never", "log", "--no-graph", "-r", revset, "-T", `commit_id ++ if(current_working_copy, " @") ++ "\n"`)
	if err != nil {
		return nil, "", err
	}
	for line := range strings.Lines(out) {
		id, mark, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if id == "" {
			continue
		}
		ids = append(ids, id)
		if mark == "@" {
			working = id
		}
	}
	return ids, working, nil
}

func (s *jjStep) eachID(revsets []string) ([]string, error) {
	return jjEachOnce(revsets, func(revset string) ([]string, error) {
		ids, _, err := s.ids(revset)
		return ids, err
	}, func(id string) string { return id })
}

const jjGitBookmarkTemplate = `if(remote == "git", json(name) ++ " " ++ if(normal_target, normal_target.commit_id()) ++ "\n")`

func (s *jjStep) gitMoved() (bool, error) {
	root, err := s.jj(s.env, "--color=never", "workspace", "root")
	if err != nil {
		return false, err
	}
	root = strings.TrimSuffix(root, "\n")
	if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
		return !errors.Is(err, os.ErrNotExist), nil
	}
	parent, err := s.jj(s.env, "--color=never", "log", "--no-graph", "-r", "first_parent(@)", "-T", `if(root, "", commit_id) ++ "\n"`)
	if err != nil {
		return false, err
	}
	git, found := lookpath.On(envValue(s.env, "PATH"), "git")
	if !found {
		return true, nil
	}
	reader := gitReader{path: git, globals: []string{"-C", root}, env: s.env}
	head, err := reader.output("", "rev-parse", "--verify", "--quiet", "HEAD")
	unborn := procgroup.Ended(err).ExitedWith(1) && head == ""
	if (err != nil && !unborn) || strings.TrimSuffix(head, "\n") != strings.TrimSuffix(parent, "\n") {
		return true, nil
	}
	branches, err := reader.output("", "for-each-ref", "--format=%(refname:strip=2) %(objectname)", "refs/heads")
	if err != nil {
		return true, nil
	}
	bookmarks, err := s.jj(s.env, "--color=never", "bookmark", "list", "--all-remotes", "-T", jjGitBookmarkTemplate)
	if err != nil {
		return false, err
	}
	imported := slices.Collect(strings.Lines(bookmarks))
	for i, line := range imported {
		var name string
		end := strings.LastIndex(line, `" `)
		if end < 0 || json.Unmarshal([]byte(line[:end+1]), &name) != nil {
			return true, nil
		}
		imported[i] = name + line[end+1:]
	}
	slices.Sort(imported)
	return !slices.Equal(imported, slices.Sorted(strings.Lines(branches))), nil
}

func jjEachOnce[T any](revsets []string, read func(string) ([]T, error), id func(T) string) ([]T, error) {
	var items []T
	seen := map[string]bool{}
	for _, revset := range revsets {
		got, err := read(revset)
		if err != nil {
			return nil, err
		}
		for _, item := range got {
			if key := id(item); !seen[key] {
				seen[key] = true
				items = append(items, item)
			}
		}
	}
	return items, nil
}

func jjChanges(changes []string) []string {
	named := make([]string, len(changes))
	for i, change := range changes {
		named[i] = "change_id(" + change + ")"
	}
	return jjWords("", named, "")
}

func jjCommitIDs(ids []string) []string {
	named := make([]string, len(ids))
	for i, id := range ids {
		named[i] = "commit_id(" + id + ")"
	}
	return named
}

var jjWordBound = 100_000

var jjArgMax = 2_097_152

func jjSize(words ...string) int {
	size := 0
	for _, word := range words {
		size += len(word) + 1 + int(unsafe.Sizeof(uintptr(0)))
	}
	return size
}

func jjWords(prefix string, terms []string, suffix string) []string {
	var words []string
	var word strings.Builder
	for _, term := range terms {
		if word.Len() > 0 && word.Len()+len(" | ")+len(term)+len(suffix) >= jjWordBound {
			words = append(words, word.String()+suffix)
			word.Reset()
		}
		if word.Len() == 0 {
			word.WriteString(prefix)
		} else {
			word.WriteString(" | ")
		}
		word.WriteString(term)
	}
	if word.Len() > 0 {
		words = append(words, word.String()+suffix)
	}
	return words
}

func (s *jjStep) jj(env []string, args ...string) (string, error) {
	stdout, _, err := s.output(env, slices.Concat(s.push.options, []string{"--ignore-working-copy"}, args))
	return stdout, err
}

func (s *jjStep) output(env, args []string) (stdout, stderr string, err error) {
	stdout, stderr, code, err := s.command(env, args)
	if err != nil {
		return "", "", err
	}
	if code != 0 {
		return "", "", jjStepFailure{code: code, output: stderr}
	}
	return stdout, stderr, nil
}

func (s *jjStep) command(env, args []string) (stdout, stderr string, code int, err error) {
	stdout, stderr, code, err = runChild(s.next, env, args)
	if err == nil {
		return stdout, stderr, code, nil
	}
	line, status := wrapperStartFailure("legion jj", s.next, err)
	return "", "", 0, jjStepFailure{code: status, output: line}
}

func runChild(next string, env, args []string) (stdout, stderr string, code int, err error) {
	var out, errOut bytes.Buffer
	run := func(path string, argv []string) error {
		out.Reset()
		errOut.Reset()
		cmd := &exec.Cmd{Path: path, Args: argv, Env: env, Stdout: &out, Stderr: &errOut}
		return cmd.Run()
	}
	err = run(next, append([]string{next}, args...))
	if errors.Is(err, syscall.ENOEXEC) {
		err = run("/bin/sh", append([]string{"/bin/sh", next}, args...))
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
		}
		return out.String(), errOut.String(), code, nil
	case err != nil:
		return "", "", 0, err
	}
	return out.String(), errOut.String(), 0, nil
}

func jjErrorLine(output, command string, code int) string {
	first := ""
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, "Error: ") {
			return strings.TrimSpace(line)
		}
		if first == "" {
			first = strings.TrimSpace(line)
		}
	}
	if first != "" {
		return first
	}
	return fmt.Sprintf("%s exited %d and printed nothing", command, code)
}

var jjEveryCommand = regexp.MustCompile("^(?:Warning: (?:" +
	"Cannot define an alias that overrides the built-in command '" +
	"|Failed to load `(?:[a-z]+-)?aliases\\." +
	"|Deprecated [A-Za-z-]+ config: " +
	"|Command aliases cannot be loaded from -R/--repository path or --config/--config-file arguments" +
	"|Failed to resolve `revset-aliases\\.trunk\\(\\)`: )" +
	"|Hint: Use `jj config edit --repo` to adjust the `trunk\\(\\)` alias)")

var jjEveryCommandMore = regexp.MustCompile("^(?:$|[ 0-9]|Caused by:|The `trunk\\(\\)` alias is temporarily set to |Example: jj config set |For details, see: )")

var jjErrorHeading = regexp.MustCompile(`^(?:Error|Config error|Internal error): `)

var jjUnsetKey = regexp.MustCompile("^Warning: No matching config key for[: ]")

var jjSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

func jjOnceOnly(stderr string) string {
	var kept strings.Builder
	part := false
	for line := range strings.SplitAfterSeq(stderr, "\n") {
		plain := jjSGR.ReplaceAllString(strings.TrimSuffix(line, "\n"), "")
		switch {
		case jjErrorHeading.MatchString(plain):
			return kept.String()
		case jjEveryCommand.MatchString(plain):
			part = true
		case part && jjEveryCommandMore.MatchString(plain):
		case jjUnsetKey.MatchString(plain):
			part = false
		default:
			part = false
			kept.WriteString(line)
		}
	}
	return kept.String()
}
