package barrierread

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// NewRelease is the Release the commands read: GitHub through `gh api`, with the call and format of
// daemon-release-gate.sh's compare_revision. It needs a GitHub token that reads cybermonklabs/legion.
func NewRelease() Release {
	return toolRelease{run: runTool}
}

type toolRelease struct {
	run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func runTool(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, line)
	}
	return stdout.Bytes(), nil
}

// Compare is GitHub's comparison of base...head: ahead and identical only with nothing of base
// missing from head.
func (r toolRelease) Compare(ctx context.Context, base, head string) (CompareStatus, error) {
	answer, err := r.run(ctx, "gh", "api", "repos/cybermonklabs/legion/compare/"+base+"..."+head, "--jq", "{status,behind_by}")
	if err != nil {
		return "", err
	}
	var compared struct {
		Status   string `json:"status"`
		BehindBy *int   `json:"behind_by"`
	}
	if err := json.Unmarshal(answer, &compared); err != nil || compared.BehindBy == nil {
		return "", fmt.Errorf("GitHub's comparison of %s...%s reads %q, which holds no status and behind_by", base, head, answer)
	}
	switch status := CompareStatus(compared.Status); status {
	case Ahead, Identical:
		if *compared.BehindBy != 0 {
			return "", fmt.Errorf("GitHub compared %s...%s as %s, behind by %d", base, head, status, *compared.BehindBy)
		}
		return status, nil
	case Behind, Diverged:
		return status, nil
	}
	return "", fmt.Errorf("GitHub compared %s...%s as %q", base, head, compared.Status)
}

// TagCommit is the commit GitHub resolves the tag to.
func (r toolRelease) TagCommit(ctx context.Context, tag string) (string, error) {
	answer, err := r.run(ctx, "gh", "api", "repos/cybermonklabs/legion/commits/refs/tags/"+tag, "--jq", ".sha")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(answer)), nil
}
