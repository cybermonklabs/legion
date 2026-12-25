package workspace

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/vwsclient"
)

func AttachVirtualGitWorktree(ctx context.Context, run Runner, row GitWorktreeRecord, revision, stagedGitDir string, log func(string)) error {
	ws, err := layoutWorkspace(row.Mount)
	if err != nil || !underDirectory(VirtualRoot, row.Mount) {
		return fmt.Errorf("%q is not a virtual worktree mount", row.Mount)
	}
	pointer := "gitdir: " + stagedGitDir + "\n"
	if _, err := ownVirtualGitDir(ws, pointer); err != nil {
		return err
	}
	vws := vwsclient.New(vwsclient.RunDir)
	if _, err := RunChecked(ctx, run, []string{"jj", "workspace", "add", "--working-copy", "vws",
		"--vws-base", row.Commit, "--vws-record", vws.RecordSocket(), "--revision", byCommitID(revision),
		"--name", filepath.Base(ws.Dir), "--no-colocate", ws.Dir, "-R", ws.Clone}, nil, ws.Clone); err != nil {
		return err
	}
	if err := createFile(filepath.Join(ws.Dir, ".git"), pointer); err != nil {
		return err
	}
	if _, err := RunChecked(ctx, run, []string{"git", "worktree", "repair", ws.Dir}, nil, ws.Clone); err != nil {
		return err
	}
	if _, err := RunChecked(ctx, run, []string{"git", "read-tree", "HEAD"}, nil, ws.Dir); err != nil {
		return err
	}
	return provisionVirtualGit(ctx, run, ws, vws, row.Commit, true, log)
}

func ForgetVirtualGitWorktree(ctx context.Context, run Runner, dir string) error {
	ws, err := layoutWorkspace(dir)
	if err != nil || !underDirectory(VirtualRoot, dir) {
		return fmt.Errorf("%q is not a virtual worktree mount", dir)
	}
	if _, err := RunChecked(ctx, run, []string{"jj", "workspace", "forget", filepath.Base(ws.Dir), "-R", ws.Clone}, nil, ws.Clone); err != nil {
		return err
	}
	return removeGitWorktree(ws.Clone, ws.Dir)
}
