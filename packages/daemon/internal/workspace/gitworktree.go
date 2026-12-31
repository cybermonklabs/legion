package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const gitWorktreeLockReason = "legion workspace: its directory may be invisible to other processes sharing this clone"

const rootHeadRef = "ref: refs/jj/root"

func gitWorktreeEntries(cloneDir, dir string) (own []string, unread error, err error) {
	gitDir := filepath.Join(cloneDir, ".git")
	admin := filepath.Join(gitDir, "worktrees")
	for _, path := range []string{gitDir, admin} {
		info, err := os.Lstat(path)
		switch {
		case err == nil && info.Mode()&fs.ModeSymlink != 0:
			return nil, nil, fmt.Errorf("refusing the git worktrees of %s: %s is a symlink, which git never creates", gitDir, path)
		case errors.Is(err, fs.ErrNotExist) && path == gitDir:
			return nil, nil, nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return nil, nil, fmt.Errorf("read git worktrees: %w", err)
		}
	}
	entries, err := os.ReadDir(admin)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, nil, fmt.Errorf("read git worktrees: %w", err)
	default:
		if admin, err = filepath.EvalSymlinks(admin); err != nil {
			return nil, nil, fmt.Errorf("resolve git worktrees: %w", err)
		}
	}
	resolved, err := resolvedPath(dir)
	if err != nil {
		return nil, nil, err
	}
	want := []string{filepath.Join(filepath.Clean(dir), ".git"), filepath.Join(resolved, ".git")}
	var unreadable map[string]error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		entryDir := filepath.Join(admin, entry.Name())
		gitdir, err := readGitdir(filepath.Join(entryDir, "gitdir"))
		if err != nil {
			if unreadable == nil {
				unreadable = make(map[string]error)
			}
			unreadable[entryDir] = err
			continue
		}
		target := strings.TrimSuffix(gitdir, "\n")
		if !filepath.IsAbs(target) {
			target = filepath.Join(entryDir, target)
		}
		if slices.Contains(want, filepath.Clean(target)) {
			own = append(own, entryDir)
		}
	}
	if len(own) > 0 {
		return own, nil, nil
	}
	return nil, whyNoOwnEntry(dir, admin, entries, unreadable), nil
}

type entryUnreadable struct{ err error }

func (e *entryUnreadable) Error() string { return e.err.Error() }
func (e *entryUnreadable) Unwrap() error { return e.err }

func whyNoOwnEntry(dir, admin string, entries []fs.DirEntry, unreadable map[string]error) error {
	pointerPath := filepath.Join(dir, ".git")
	none := "no git worktree entry's gitdir names the workspace " + filepath.Clean(dir)
	pointer, err := readGitdir(pointerPath)
	if err != nil {
		return fmt.Errorf("%s, and its .git, which would name its entry, cannot be read: %w", none, err)
	}
	named, _, err := gitPointerTarget(dir, []byte(pointer))
	if err != nil {
		return fmt.Errorf("%s, and its .git, which would name its entry, names none: %w", none, err)
	}
	if cause, ok := unreadable[named]; ok {
		return &entryUnreadable{fmt.Errorf("the git worktree entry %s, which %s names, cannot be read: %w", named, pointerPath, cause)}
	}
	listed := filepath.Dir(named) == admin && slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
		return entry.IsDir() && entry.Name() == filepath.Base(named)
	})
	if listed {
		return fmt.Errorf("%s, not even that of the entry %s, which its .git names", none, named)
	}
	return fmt.Errorf("%s, and its .git, which would name its entry, names %s, which is no entry under %s", none, named, admin)
}

func gitPointerTarget(dir string, pointer []byte) (target, realDir string, err error) {
	target, ok := strings.CutPrefix(strings.TrimSpace(string(pointer)), "gitdir: ")
	if !ok {
		return "", "", fmt.Errorf("%s/.git names no git worktree: %q", dir, pointer)
	}
	if realDir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", "", fmt.Errorf("resolve the workspace: %w", err)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(realDir, target)
	}
	if target, err = resolvedPath(target); err != nil {
		return "", "", err
	}
	return target, realDir, nil
}

const gitdirLimit = 4096 + 1

func readGitdir(path string) (string, error) {
	body, err := rolefile.Read(path, gitdirLimit-1)
	return string(body), err
}

func createFile(path, content string) error {
	dir := filepath.Dir(path)
	parent, err := rolefile.OpenDirectory(unix.AT_FDCWD, dir, dir)
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	fd, err := rolefile.Openat(parent, filepath.Base(path), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return &fs.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	_, err = file.WriteString(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func chmodDirectory(path string, mode uint32) error {
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, path, path)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Fchmod(fd, mode); err != nil {
		return &fs.PathError{Op: "chmod", Path: path, Err: err}
	}
	return nil
}

func WorkspaceOf(dir string) (Workspace, error) {
	workspace, err := layoutWorkspace(dir)
	if err != nil {
		return Workspace{}, err
	}
	workspace, err = withLatticeLayout(workspace)
	if err != nil {
		return Workspace{}, err
	}
	if workspace.Lattice {
		_, err := guardWorkspace(workspace.Dir, workspace.Clone, true)
		return workspace, err
	}
	dir = workspace.Dir
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return Workspace{}, err
	}
	own, unread, err := gitWorktreeEntries(workspace.Clone, dir)
	if err != nil {
		return Workspace{}, err
	}
	var unreadable *entryUnreadable
	if len(own) > 0 || errors.As(unread, &unreadable) {
		return workspace, nil
	}
	if rel, err := filepath.Rel(virtualRoot, dir); err == nil && filepath.IsLocal(rel) {
		if err := verifyVirtualGitBackend(workspace); err != nil {
			return Workspace{}, err
		}
		return workspace, nil
	}
	gitDir := filepath.Join(workspace.Clone, ".git")
	if _, err := os.Stat(gitDir); err != nil {
		return Workspace{}, fmt.Errorf("the clone of %s has no git directory at %s: %w", dir, gitDir, err)
	}
	if unread != nil {
		return Workspace{}, fmt.Errorf("the clone of %s: %w", dir, unread)
	}
	return Workspace{}, fmt.Errorf("the git directory %s of the clone of %s serves no git worktree of it", gitDir, dir)
}

func verifyVirtualGitBackend(workspace Workspace) error {
	guard, err := guardWorkspace(workspace.Dir, workspace.Clone, true)
	if err != nil {
		return err
	}
	store := filepath.Join(guard.repo, "store")
	target, err := readGitdir(filepath.Join(store, "git_target"))
	if err != nil {
		return fmt.Errorf("read the virtual workspace's git backend: %w", err)
	}
	if !filepath.IsAbs(target) {
		target = store + string(filepath.Separator) + target
	}
	actual, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("inspect the virtual workspace's git backend %q: %w", target, err)
	}
	expected := filepath.Join(workspace.Clone, ".git")
	own, err := os.Stat(expected)
	if err != nil {
		return fmt.Errorf("inspect the shared clone's git directory %s: %w", expected, err)
	}
	if !os.SameFile(actual, own) {
		return fmt.Errorf("the virtual workspace's git backend %q is not the shared clone's %s", target, expected)
	}
	return nil
}

func resolvedPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	missing := ""
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(resolved, missing), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("resolve %s: %w", path, err)
		}
		missing = filepath.Join(filepath.Base(path), missing)
		path = filepath.Dir(path)
	}
}

func removeGitWorktree(cloneDir, dir string) error {
	own, unread, err := gitWorktreeEntries(cloneDir, dir)
	if err != nil {
		return err
	}
	var unreadable *entryUnreadable
	if errors.As(unread, &unreadable) {
		return unread
	}
	for _, entry := range own {
		if err := rolefile.RemoveTree(entry); err != nil {
			return fmt.Errorf("remove git worktree %s: %w", entry, err)
		}
	}
	return nil
}

func lockGitWorktree(cloneDir, dir string) error {
	own, unread, err := gitWorktreeEntries(cloneDir, dir)
	if err != nil {
		return err
	}
	var unreadable *entryUnreadable
	if errors.As(unread, &unreadable) {
		return fmt.Errorf("%w; provisioning cannot lock it. Remove the workspace so the next provisioning adds it again", unread)
	}
	for _, entry := range own {
		err := createFile(filepath.Join(entry, "locked"), gitWorktreeLockReason)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("lock git worktree %s: %w", entry, err)
		}
	}
	return nil
}

// CheckTaskWorktree verifies an already open task workspace without repairing it.
func CheckTaskWorktree(workspace Workspace) error {
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, true); err != nil {
		return err
	}
	target, _, present, err := taskGitWorktreeTarget(workspace)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("task workspace %s has no live git worktree entry %q", workspace.Dir, target)
	}
	return nil
}

var readTaskGitWorktreeMetadata = readGitdir

func taskGitWorktreeTarget(workspace Workspace) (target, dir string, present bool, err error) {
	pointer, err := readTaskGitWorktreeMetadata(filepath.Join(workspace.Dir, ".git"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, workspaceLayoutError{fmt.Errorf("read the workspace's git pointer, which a tree agent can write: %w", err)}
	}
	target, dir, err = gitPointerTarget(workspace.Dir, []byte(pointer))
	if err != nil {
		return "", "", false, workspaceLayoutError{err}
	}
	cloneGit := filepath.Join(workspace.Clone, ".git")
	gitDir, err := filepath.EvalSymlinks(cloneGit)
	if err != nil {
		return "", "", false, fmt.Errorf("resolve the shared clone's git directory: %w", err)
	}
	worktrees := filepath.Join(gitDir, "worktrees")
	if filepath.Dir(target) != worktrees {
		return "", "", false, workspaceLayoutError{fmt.Errorf("workspace %s's .git names %s outside the shared clone's %s", workspace.Dir, target, worktrees)}
	}
	present, err = pathExists(target)
	if err != nil || !present {
		return target, dir, present, err
	}
	backlink, err := readTaskGitWorktreeMetadata(filepath.Join(target, "gitdir"))
	if err != nil {
		return "", "", false, workspaceLayoutError{fmt.Errorf("read the git worktree's backlink in %s: %w", target, err)}
	}
	backlink = strings.TrimSpace(backlink)
	if !filepath.IsAbs(backlink) {
		backlink = filepath.Join(target, backlink)
	}
	pointerPath := filepath.Join(dir, ".git")
	backlinkDir, backlinkName := filepath.Split(filepath.Clean(backlink))
	backlinkDir, err = resolvedPath(backlinkDir)
	if err != nil {
		return "", "", false, workspaceLayoutError{err}
	}
	backlink = filepath.Join(backlinkDir, backlinkName)
	if backlink != pointerPath {
		return "", "", false, workspaceLayoutError{fmt.Errorf("git worktree %s belongs to %s, but %s names it", target, backlink, pointerPath)}
	}
	common, err := readTaskGitWorktreeMetadata(filepath.Join(target, "commondir"))
	if err != nil {
		return "", "", false, workspaceLayoutError{fmt.Errorf("read the git worktree's common directory in %s: %w", target, err)}
	}
	common = strings.TrimSpace(common)
	if !filepath.IsAbs(common) {
		common = filepath.Join(target, common)
	}
	common, err = resolvedPath(common)
	if err != nil {
		return "", "", false, workspaceLayoutError{err}
	}
	if common != gitDir {
		return "", "", false, workspaceLayoutError{fmt.Errorf("git worktree %s uses common directory %s, want %s", target, common, gitDir)}
	}
	return target, dir, true, nil
}

func restoreGitWorktree(ctx context.Context, run Runner, workspace Workspace, log func(string)) error {
	target, dir, present, err := taskGitWorktreeTarget(workspace)
	if err != nil || present || target == "" {
		return err
	}
	cloneGit := filepath.Join(workspace.Clone, ".git")
	worktrees := filepath.Dir(target)
	head, err := restoredHead(ctx, run, workspace)
	if err != nil {
		return err
	}
	for _, path := range []string{cloneGit, worktrees} {
		if info, err := os.Lstat(path); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("refusing to restore git worktree %s: %s is a symlink, which git never creates", target, path)
		}
	}
	if err := os.MkdirAll(worktrees, 0o755); err != nil {
		return fmt.Errorf("restore git worktree %s: %w", target, err)
	}
	tmp, err := os.MkdirTemp(worktrees, "."+filepath.Base(target)+".restore-")
	if err != nil {
		return fmt.Errorf("restore git worktree %s: %w", target, err)
	}
	defer func() { _ = rolefile.RemoveTree(tmp) }()
	if err := chmodDirectory(tmp, 0o755); err != nil {
		return fmt.Errorf("restore git worktree %s: %w", target, err)
	}
	headContent, readTreeArg, where := head, "HEAD", "at "+head
	if commitid.Zero(head) {
		headContent, readTreeArg, where = rootHeadRef, "--empty", "fresh, with no real commit yet"
	}
	readTree := []string{"git", "--git-dir=" + tmp, "--work-tree=" + dir, "read-tree", readTreeArg}
	write := func(name, content string) error {
		return createFile(filepath.Join(tmp, name), content+"\n")
	}
	if err := write("gitdir", filepath.Join(dir, ".git")); err != nil {
		return fmt.Errorf("restore git worktree %s: %w", target, err)
	}
	if err := write("commondir", filepath.Join("..", "..")); err != nil {
		return fmt.Errorf("restore git worktree %s: %w", target, err)
	}
	if err := write("HEAD", headContent); err != nil {
		return fmt.Errorf("restore git worktree %s: %w", target, err)
	}
	if _, err := RunChecked(ctx, run, readTree, nil, workspace.Clone); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("restore git worktree %s: %w", target, err)
	}
	if listed, listErr := os.ReadDir(worktrees); listErr != nil {
		log(fmt.Sprintf("Workspace %s: could not list stale restore entries under %s: %v", workspace.Dir, worktrees, listErr))
	} else {
		prefix := "." + filepath.Base(target) + ".restore-"
		for _, listedEntry := range listed {
			if !strings.HasPrefix(listedEntry.Name(), prefix) {
				continue
			}
			entry := filepath.Join(worktrees, listedEntry.Name())
			if err := rolefile.RemoveTree(entry); err != nil {
				log(fmt.Sprintf("Workspace %s: could not remove the stale restore entry %s: %v", workspace.Dir, entry, err))
			}
		}
	}
	log(fmt.Sprintf("Workspace %s had lost its git worktree entry %s (a git worktree prune that could not see the workspace deletes it): restored it %s, the working copy untouched", workspace.Dir, target, where))
	return nil
}

func restoredHead(ctx context.Context, run Runner, workspace Workspace) (string, error) {
	if recorded, ok, err := recordedGitHead(ctx, run, workspace); err != nil || ok {
		return recorded, err
	}
	parents, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "log", "-r", "@", "--no-graph", "--ignore-working-copy", "-T", `parents.map(|c| c.commit_id()).join("\n")`})
	if err != nil {
		return "", err
	}
	head, _, _ := strings.Cut(strings.TrimSpace(parents.Stdout), "\n")
	if !commitid.Valid(head) {
		return "", fmt.Errorf("workspace %s: jj printed no parent commit for its working copy: %q", workspace.Dir, parents.Stdout)
	}
	return head, nil
}

func recordedGitHead(ctx context.Context, run Runner, workspace Workspace) (head string, ok bool, err error) {
	op, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "op", "log", "-n1", "--no-graph", "-T", "id", "--ignore-working-copy"})
	if err != nil {
		return "", false, err
	}
	operation, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "debug", "object", "operation", strings.TrimSpace(op.Stdout), "--ignore-working-copy"})
	if err != nil {
		return "", false, err
	}
	viewID, found := quotedAfter(operation.Stdout, "view_id: ViewId(")
	if !found {
		return "", false, fmt.Errorf("workspace %s: jj's head operation names no view: %q", workspace.Dir, operation.Stdout)
	}
	view, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "debug", "object", "view", viewID, "--ignore-working-copy"})
	if err != nil {
		return "", false, err
	}
	head, ok, err = gitHeadInView(view.Stdout, filepath.Base(workspace.Dir))
	if err != nil {
		return "", false, fmt.Errorf("workspace %s: %w", workspace.Dir, err)
	}
	return head, ok, nil
}

func quotedAfter(out, marker string) (string, bool) {
	_, rest, found := strings.Cut(out, marker)
	if !found {
		return "", false
	}
	_, rest, found = strings.Cut(rest, `"`)
	if !found {
		return "", false
	}
	quoted, _, found := strings.Cut(rest, `"`)
	return quoted, found
}

func gitHeadInView(view, name string) (string, bool, error) {
	lines := strings.Split(view, "\n")
	start := -1
	var indent string
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		switch trimmed {
		case "git_heads: {},", "git_heads: {}":
			return "", false, nil
		case "git_heads: {":
			start = i + 1
			indent = line[:len(line)-len(trimmed)]
		}
		if start >= 0 {
			break
		}
	}
	if start < 0 {
		return "", false, fmt.Errorf("jj's view holds no git_heads field: %q", view)
	}
	closing1, closing2 := indent+"},", indent+"}"
	for i := start; i < len(lines); i++ {
		if lines[i] == closing1 || lines[i] == closing2 {
			return "", false, nil
		}
		if strings.TrimSpace(lines[i]) != "WorkspaceNameBuf(" || i+1 >= len(lines) || strings.TrimSpace(lines[i+1]) != `"`+name+`",` {
			continue
		}
		entry := lines[i+2:]
		want := []string{"): Resolved(", "Some(", "CommitId("}
		if len(entry) <= len(want) {
			return "", false, fmt.Errorf("jj's view entry for %q is truncated", name)
		}
		for j, prefix := range want {
			if strings.TrimSpace(entry[j]) != prefix {
				return "", false, fmt.Errorf("jj's view entry for %q has unexpected line %q, want %q", name, strings.TrimSpace(entry[j]), prefix)
			}
		}
		raw := strings.TrimSpace(entry[len(want)])
		commit, hasPrefix := strings.CutPrefix(raw, `"`)
		commit, hasSuffix := strings.CutSuffix(commit, `",`)
		if !hasPrefix || !hasSuffix || !commitid.Valid(commit) {
			return "", false, fmt.Errorf("jj's view records git's HEAD of %q at %q, which is no commit id", name, raw)
		}
		return commit, true, nil
	}
	return "", false, fmt.Errorf("jj's view has an unclosed git_heads field: %q", view)
}
