package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// verifyReviewObject hashes the exact bytes returned to a reviewer, independent of workspace configuration.
func verifyReviewObject(ctx context.Context, git, scratch, id, kind string, body []byte) error {
	if !filepath.IsAbs(git) || !filepath.IsAbs(scratch) || !reviewround.IsHead(id) {
		return fmt.Errorf("invalid Git executable, scratch directory or review object ID %q", id)
	}
	switch kind {
	case "blob", "tree", "commit":
	default:
		return fmt.Errorf("unsupported Git object type %q for review object %s", kind, id)
	}
	cmd := reviewGitCommand(ctx, git, scratch, "hash-object", "--no-filters", "-t", kind, "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("verify review %s %s: %w", kind, id, err)
	}
	if string(bytes.TrimSpace(out)) != id {
		return fmt.Errorf("review %s %s does not match its requested object ID", kind, id)
	}
	return nil
}

func reviewGitCommand(ctx context.Context, git, scratch string, args ...string) *exec.Cmd {
	argv := make([]string, 0, len(isolatedGit)-1+len(args))
	argv = append(argv, isolatedGit[1:]...)
	cmd := exec.CommandContext(ctx, git, append(argv, args...)...)
	cmd.Dir = scratch
	cmd.Env = []string{
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CEILING_DIRECTORIES=" + scratch,
		"GIT_DEFAULT_HASH=sha1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_NO_LAZY_FETCH=1",
	}
	return cmd
}
