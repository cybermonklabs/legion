package main

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
)

type gitConfigCall struct {
	starter, count string
	pairs          []string
	argv           string
}

func gitConfigCalls(t *testing.T, log string) []gitConfigCall {
	t.Helper()
	var calls []gitConfigCall
	for _, line := range logLines(t, log) {
		fields := strings.Split(line, "\t")
		if len(fields) < 3 {
			t.Fatalf("fakeGit's line %q holds no starter, GIT_CONFIG_COUNT and argv", line)
		}
		call := gitConfigCall{starter: fields[0], count: fields[1], argv: fields[len(fields)-1]}
		if count, err := strconv.Atoi(call.count); err == nil && count >= 0 && count <= len(fields)-3 {
			call.pairs = fields[2 : 2+count]
			call.argv = strings.Join(fields[2+count:], "\t")
		}
		calls = append(calls, call)
	}
	return calls
}

func TestWorkspaceInitPinsEveryGitItStarts(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	cache, _ := v.narrowedCacheTarServer(t)
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/legion/LEGION-42", "issue.txt", "issue\n")
	log := filepath.Join(t.TempDir(), "git-config.log")
	v.env["WINIT_GIT_CONFIG_LOG"] = log
	v.provisionEnv()
	v.env[cacheURLEnv] = cache
	v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken)

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d:\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	calls := gitConfigCalls(t, log)
	const fewest = 5
	if len(calls) < fewest {
		t.Fatalf("provision started %d gits, want at least %d (the clone's init, its history check, the GitHub delta, its configuration):\n%+v", len(calls), fewest, calls)
	}
	if !slices.ContainsFunc(calls, func(call gitConfigCall) bool { return call.starter == "jj" }) {
		t.Fatalf("no git jj started reached the volume's git, so jj's gits went unchecked:\n%+v", calls)
	}
	pins := []string{"core.hooksPath=/dev/null", "gc.auto=0", "maintenance.auto=false"}
	if !slices.ContainsFunc(calls, func(call gitConfigCall) bool { return len(call.pairs) > len(pins) }) {
		t.Fatalf("no git carried a GIT_CONFIG_* pair of its own for the pins to follow:\n%+v", calls)
	}
	for _, call := range calls {
		if len(call.pairs) < len(pins) || !slices.Equal(call.pairs[len(call.pairs)-len(pins):], pins) {
			t.Errorf("git %s, started by %s, ran with GIT_CONFIG_COUNT=%s and pairs %q, want them to end with %q", call.argv, call.starter, call.count, call.pairs, pins)
		}
	}
}
