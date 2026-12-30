package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func runLatticePublish(ctx context.Context, stdout, stderr io.Writer, next string, env []string, push jjPush) int {
	const what = "the Lattice publish"
	fail := func(why string, err error) int {
		return leakCheckReport(ctx, stderr, what, &leakguard.SetupFailure{Why: why, Err: err})
	}
	if push.unreadable || push.atOperation || push.branch == "" || strings.HasPrefix(push.branch, "-") ||
		push.lease != "absent" && (len(push.lease) != 40 || !commitid.Valid(strings.ToLower(push.lease)) || strings.Trim(push.lease, "0") == "") {
		return fail("expected --branch <branch>, --expect-git-head <40-hex GitHub head or absent> and at most one --revision", nil)
	}
	push.lease = strings.ToLower(push.lease)
	table, _ := runtime.ReadRoleIdentities(os.Getenv(runtime.RoleIdentitiesVariable))
	step := &jjStep{next: next, env: env, push: push, table: table, stderr: stderr}
	root, err := step.jj(env, "--color=never", "workspace", "root")
	if err != nil || !filepath.IsAbs(strings.TrimSpace(root)) {
		return fail("the Lattice working copy could not be located", err)
	}
	root = strings.TrimSuffix(root, "\n")
	store, err := workspace.LatticeRepositoryDir(root)
	if err != nil {
		return fail("the Lattice repository could not be opened", err)
	}
	repo, err := step.jj(env, "--color=never", "config", "get", "lattice.repo")
	if err != nil {
		return fail("the destination repository could not be read", err)
	}
	repo = strings.TrimSpace(repo)
	destination, err := ghrepo.Parse("Lattice publish repository", repo)
	if err != nil {
		return fail("the Lattice repository is not a GitHub destination", err)
	}
	step.push.options = append(step.push.options, "--config", "lattice.repo="+workspace.TOMLString(repo))
	if step.snapshotDue() {
		if err := step.snapshot(); err != nil {
			return fail("the working copy could not be snapshotted", err)
		}
	}
	rev := push.revisionArg
	if rev == "" {
		rev = "@"
	}
	head, err := step.nativePublishID(rev)
	if err != nil {
		return fail("the revision to publish could not be read", err)
	}
	bases, err := step.nativePublishBases(store, push.lease)
	if err != nil || len(bases) == 0 {
		return fail("could not resolve the Lattice commit for lease "+push.lease, err)
	}
	base := "(" + strings.Join(jjCommitIDs(bases), " | ") + ")"
	if len(table) != 0 {
		rows, err := step.read(jjCommitIDs([]string{head})[0])
		if err != nil || len(rows) != 1 || rows[0].commit != head {
			return fail("the authors of the commits to publish could not be read", err)
		}
		followed := step.follow(rows[0], false)
		if err := step.setAuthorsOutside([]string{head}, "(::"+base+" | ::remote_bookmarks())"); err != nil {
			return fail("the authors of the commits to publish could not be set", err)
		}
		step.report()
		if followed.hidden && !rows[0].hidden {
			return fail("the selected revision became ambiguous during the author step", nil)
		}
		head = followed.commit
	}
	var guardTLS guardTLSTimeout
	environ := ghRoutedEnviron(env)
	values := clicmd.EnvironmentOf(environ)
	call := newGhCall(values, stderr)
	call.kind, call.command, call.repository = ghKindPrePush, "jj lattice publish", destination.String()
	guard := leakguard.New(leakguardOptions(leakguard.Options{
		OnCurl: call.curlRead(ghKindPrePush), RoleState: ghRoleStateBase,
		GhRead: ghGuardRead(values, call.relays, call.guardRepository), Env: environ,
		OnVisibility: call.guardAnswered, OnTLSTimeout: guardTLS.told, Stderr: stderr,
	}))
	status := leakCheckReport(ctx, stderr, "", guard.NativePush(ctx, workspace.GitHubURL(destination), "refs/heads/"+push.branch, func(emit func(leakguard.Record) error) error {
		return step.nativePublishRecords(base+".."+jjCommitIDs([]string{head})[0], emit)
	}))
	call.end(status)
	if signal, ok := recordGuardTLSTimeout(ctx, guardTLS, stderr); ok {
		return signal
	}
	if status != 0 {
		return status
	}
	words := append([]string{"lattice", "publish"}, step.push.options...)
	words = append(words, "--ignore-working-copy", "--branch", push.branch, "--expect-git-head", push.lease, "-r", jjCommitIDs([]string{head})[0])
	out, diagnostics, code, err := step.command(env, words)
	fmt.Fprint(stderr, diagnostics)
	if err != nil {
		return fail("jj lattice publish could not start", err)
	}
	gitHead := strings.TrimSpace(out)
	if len(gitHead) == 40 && commitid.Valid(gitHead) {
		if err := workspace.RecordLatticePublish(store, gitHead, head); err != nil {
			fmt.Fprint(stdout, out)
			return fail("GitHub returned a head but its Lattice mapping could not be saved", err)
		}
	} else if code == 0 {
		return fail("jj lattice publish returned no full GitHub head", nil)
	}
	fmt.Fprint(stdout, out)
	return code
}

func (s *jjStep) nativePublishID(revision string) (string, error) {
	ids, _, err := s.ids(revision)
	if err != nil {
		return "", err
	}
	if len(ids) != 1 || len(ids[0]) != 64 || !commitid.Valid(ids[0]) {
		return "", fmt.Errorf("jj did not resolve %q to one full Lattice commit id", revision)
	}
	return ids[0], nil
}

func (s *jjStep) nativePublishBases(store, lease string) ([]string, error) {
	if lease == "absent" {
		trunk, err := s.jj(s.env, "--color=never", "config", "get", "revset-aliases.trunk()")
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(strings.TrimSpace(trunk), "@lattice") {
			return nil, fmt.Errorf("the configured default revision is not a Lattice line")
		}
		id, err := s.nativePublishID("trunk()")
		return []string{id}, err
	}
	local, err := workspace.LatticePublishedCommits(store, lease)
	if err != nil {
		return local, err
	}
	args := slices.Concat(s.push.options, []string{"--ignore-working-copy", "--color=never", "lattice", "map-ids", "--from", "git", lease})
	out, diagnostics, status, err := s.command(s.env, args)
	if err != nil {
		return nil, err
	}
	native := strings.Fields(out)
	if status == 4 && len(native) == 2 && native[0] == lease && native[1] == "-" {
		return local, nil
	}
	if status != 0 || len(native) != 2 || native[0] != lease || len(native[1]) != 64 || !commitid.Valid(native[1]) {
		return nil, fmt.Errorf("jj lattice map-ids did not return a native commit for %s: %s", lease, jjErrorLine(diagnostics, "the mapping read", status))
	}
	return append(local, native[1]), nil
}

const nativeCommitFields = `json(commit_id) ++ "\t" ++ json(author.name() ++ " <" ++ author.email() ++ ">") ++ "\t" ++ json(committer.name() ++ " <" ++ committer.email() ++ ">") ++ "\t" ++ json(description) ++ "\n"`

func (s *jjStep) nativePublishRecords(revisions string, emit func(leakguard.Record) error) error {
	out, err := s.jj(s.env, "--color=never", "--no-pager", "log", "--no-graph", "-r", revisions, "-T", nativeCommitFields)
	if err != nil {
		return err
	}
	for line := range strings.Lines(out) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 4 {
			return fmt.Errorf("jj did not print four fields for a Lattice commit")
		}
		var values [4]string
		for i, field := range fields {
			if err := json.Unmarshal([]byte(field), &values[i]); err != nil {
				return fmt.Errorf("jj did not print a Lattice commit field as a JSON string: %w", err)
			}
		}
		id := values[0]
		if len(id) != 64 || !commitid.Valid(id) {
			return fmt.Errorf("jj did not print a full Lattice commit id")
		}
		for i, kind := range []string{"author", "committer", "message"} {
			if err := emit(leakguard.Record{Label: "commit " + id[:7] + " " + kind, Text: values[i+1]}); err != nil {
				return err
			}
		}
		if err := s.nativePublishDiff(id, emit); err != nil {
			return err
		}
	}
	return nil
}

const nativeDiffFields = `if(status != "removed", json(status) ++ "\t" ++ json(path) ++ "\t" ++ json(target.file_type()) ++ "\n")`

var nativePatchHunk = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)

func (s *jjStep) nativePublishDiff(id string, emit func(leakguard.Record) error) error {
	rev := jjCommitIDs([]string{id})[0]
	from := "first_parent(" + rev + ")"
	args := []string{"--color=never", "--no-pager", "diff", "--from", from, "--to", rev}
	paths, err := s.jj(s.env, append(slices.Clone(args), "-T", nativeDiffFields)...)
	if err != nil {
		return err
	}
	for line := range strings.Lines(paths) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			return fmt.Errorf("jj did not report the status, path and type of a changed Lattice file")
		}
		var values [3]string
		for i, field := range fields {
			if err := json.Unmarshal([]byte(field), &values[i]); err != nil {
				return fmt.Errorf("jj did not report a changed Lattice file field as a JSON string: %w", err)
			}
		}
		status, path, kind := values[0], values[1], values[2]
		switch status {
		case "removed":
			continue
		case "added", "renamed", "copied":
			if err := emit(leakguard.Record{Label: path, Path: path, Text: path}); err != nil {
				return err
			}
		case "modified":
		default:
			return fmt.Errorf("unknown Lattice change status %q", status)
		}
		if path == "" || strings.ContainsAny(path, "\x00\r\n") {
			return fmt.Errorf("cannot check the diff of a path that cannot be read in a Git patch: %q", path)
		}
		if kind != "file" && kind != "symlink" && kind != "git-submodule" {
			return fmt.Errorf("cannot check Lattice path %q of type %q", path, kind)
		}
		patch, err := s.jj(s.env, append(slices.Clone(args), "--git", "--context", "0", "--", "root-file:"+workspace.TOMLString(path))...)
		if err != nil {
			return err
		}
		if err := emitNativePatch(path, patch, emit); err != nil {
			return err
		}
	}
	return nil
}

func emitNativePatch(path, patch string, emit func(leakguard.Record) error) error {
	if !strings.HasPrefix(patch, "diff --git ") {
		return fmt.Errorf("jj did not report the Git diff of changed Lattice path %q", path)
	}
	line := 0
	for part := range strings.Lines(patch) {
		part = strings.TrimSuffix(part, "\n")
		switch {
		case strings.HasPrefix(part, "diff --git "):
			line = 0
		case strings.HasPrefix(part, "Binary files "):
			return fmt.Errorf("cannot check the binary diff of %q", path)
		case strings.HasPrefix(part, "@@ "):
			match := nativePatchHunk.FindStringSubmatch(part)
			if len(match) == 0 {
				return fmt.Errorf("invalid Git diff hunk for %q", path)
			}
			var err error
			if line, err = strconv.Atoi(match[1]); err != nil {
				return fmt.Errorf("invalid Git diff line for %q: %w", path, err)
			}
		case line > 0 && strings.HasPrefix(part, "+"):
			if err := emit(leakguard.Record{Label: path, Path: path, Text: part[1:], FirstLine: line}); err != nil {
				return err
			}
			line++
		case line > 0 && strings.HasPrefix(part, " "):
			line++
		}
	}
	return nil
}
