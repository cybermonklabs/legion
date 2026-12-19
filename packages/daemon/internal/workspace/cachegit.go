package workspace

import (
	"context"
	"errors"
	"slices"
)

// CacheGitStdin runs git on bare repository gitDir as CacheGit does, writing stdin to its standard
// input. It is for git commands such as update-ref whose one operation takes a batch of refs.
func CacheGitStdin(ctx context.Context, run Runner, gitDir, stdin string, args ...string) (Result, error) {
	if run == nil {
		return Result{}, errors.New("workspace runner is required")
	}
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir}, args)
	result, err := run.Run(ctx, Command{Argv: argv, Env: isolatedGitConfig, Dir: gitDir, Stdin: stdin, Timeout: run.Timeout()})
	return checkedResult(argv, result, err)
}

// CacheGitCommand is the argv and environment CacheGit runs git on gitDir with, for a caller that
// starts the process itself to read it as a stream: the repository cache's object reads, which
// keep a `git cat-file` running across requests and stream `git ls-tree` output larger than a
// Result holds.
func CacheGitCommand(gitDir string, args ...string) (argv, env []string) {
	return slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir}, args), slices.Clone(isolatedGitConfig)
}
