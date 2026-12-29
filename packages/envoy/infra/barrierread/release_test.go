package barrierread

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const capturedRevision = "6cece6d2631cdcae657df24b08c873a9acc6e08d"

func captured(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return body
}

type capturedFailure struct{ file, stderr string }

func (f capturedFailure) Error() string { return "exit status 1: " + f.stderr }
func requireCapturedFailure(t *testing.T, err error, file string) {
	t.Helper()
	var failure capturedFailure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, file, failure.file)
}

func capturedTools(t *testing.T) func(context.Context, string, ...string) ([]byte, error) {
	answers := map[string]string{
		"gh api repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...6cece6d2631cdcae657df24b08c873a9acc6e08d --jq {status,behind_by}": "github/compare-identical.out",
		"gh api repos/cybermonklabs/legion/compare/17827e45a324d2f1911d2a1dd51b59892bb0456b...6cece6d2631cdcae657df24b08c873a9acc6e08d --jq {status,behind_by}": "github/compare-ahead.out",
		"gh api repos/cybermonklabs/legion/compare/b13e819d57758044a6879fb02979b07cb6a8e333...6cece6d2631cdcae657df24b08c873a9acc6e08d --jq {status,behind_by}": "github/compare-behind.out",
		"gh api repos/cybermonklabs/legion/compare/e8e1d26bdf25f82542a018411663ff985f7d6c7d...ec937c83ef1995440ed031ea9538f3d471f21106 --jq {status,behind_by}": "github/compare-diverged.out",
		"gh api repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...main --jq {status,behind_by}":                                     "github/compare-main.out",
		"gh api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v9.3.0 --jq .sha":                                                                      "github/tag-commit.out",
	}
	failures := map[string]string{
		"gh api repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...0000000000000000000000000000000000000000 --jq {status,behind_by}": "github/compare-unknown.err",
		"gh api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v0.0.0-missing --jq .sha":                                                              "github/tag-missing.err",
	}
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		call := strings.Join(append([]string{name}, args...), " ")
		if file, ok := answers[call]; ok {
			return captured(t, file), nil
		}
		if file, ok := failures[call]; ok {
			return nil, capturedFailure{file, strings.TrimSpace(string(captured(t, file)))}
		}
		return nil, errors.New("no captured answer for " + call)
	}
}

func TestTheReadsParseGitHubsCompareAndTagAnswers(t *testing.T) {
	rel := toolRelease{run: capturedTools(t)}
	ctx := context.Background()
	for _, row := range []struct {
		base, head string
		want       CompareStatus
	}{
		{capturedRevision, capturedRevision, Identical},
		{"17827e45a324d2f1911d2a1dd51b59892bb0456b", capturedRevision, Ahead},
		{"b13e819d57758044a6879fb02979b07cb6a8e333", capturedRevision, Behind},
		{"e8e1d26bdf25f82542a018411663ff985f7d6c7d", "ec937c83ef1995440ed031ea9538f3d471f21106", Diverged},
		{capturedRevision, "main", Ahead},
	} {
		status, err := rel.Compare(ctx, row.base, row.head)
		require.NoError(t, err)
		require.Equal(t, row.want, status)
	}
	_, err := rel.Compare(ctx, capturedRevision, strings.Repeat("0", 40))
	requireCapturedFailure(t, err, "github/compare-unknown.err")
	commit, err := rel.TagCommit(ctx, "envoy-infra-v9.3.0")
	require.NoError(t, err)
	require.Equal(t, "8bfdf258a874a3b75cebde096cb7ef176c38bbb1", commit)
	_, err = rel.TagCommit(ctx, "envoy-infra-v0.0.0-missing")
	requireCapturedFailure(t, err, "github/tag-missing.err")
	for _, answer := range []string{`{"behind_by":2,"status":"ahead"}`, `{"behind_by":0,"status":"unknown"}`} {
		odd := toolRelease{run: func(context.Context, string, ...string) ([]byte, error) { return []byte(answer), nil }}
		_, err := odd.Compare(ctx, capturedRevision, capturedRevision)
		require.Error(t, err)
	}
}
