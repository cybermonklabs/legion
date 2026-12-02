package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestReviewReadFileUsesTheLaunchHead(t *testing.T) {
	root := t.TempDir()
	ws, err := workspace.Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	runner := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	runner.Run(ws.Clone, init...)
	const name = "review.txt"
	if err := os.WriteFile(filepath.Join(ws.Clone, name), []byte("original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner.Run(ws.Clone, git, "add", "--", name)
	runner.Run(ws.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", "Original file")
	base := runner.Run(ws.Clone, git, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(ws.Clone, name), []byte("submitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner.Run(ws.Clone, git, "add", "--", name)
	runner.Run(ws.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", "Submit file")
	head := runner.Run(ws.Clone, git, "rev-parse", "HEAD")
	runner.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, head)
	if err := os.WriteFile(filepath.Join(ws.Dir, name), []byte("unsubmitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := buildLegion(t)
	runner.Env = append(runner.Env, "LEGION_WORKSPACE="+ws.Dir, "LEGION_REVIEW_HEAD="+head,
		"LEGION_REVIEW_BASE="+base, "LEGION_REVIEW_GIT="+git)
	if got := runner.Out(ws.Dir, binary, "review-read", "file", name); got != "submitted\n" {
		t.Fatalf("review read = %q, want the recorded bytes", got)
	}
	if _, err := runner.Try(ws.Dir, binary, "review-read", "file", "../review.txt"); err == nil {
		t.Fatal("review read accepted a path outside the commit")
	}
	got := runner.Out(ws.Dir, binary, "review-read", "diff")
	if !strings.Contains(got, "\n-original\n+submitted\n") || strings.Contains(got, "unsubmitted") {
		t.Fatalf("verified review diff has the wrong changes:\n%s", got)
	}
}
