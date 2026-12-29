package barrierread

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	capturedIndex    = "ghcr.io/cybermonklabs/legion/envoy@sha256:ac00a0034882625f315cd1339aa8a5cda6fec901fd9fc1b11a3009dbd60402e4"
	capturedImage    = "ghcr.io/cybermonklabs/legion/envoy@sha256:bb8a13a0f323ccec7519b68cbcc1961f45d69b5d7c50777cd7df507ed25db21b"
	capturedMissing  = "ghcr.io/cybermonklabs/legion/envoy@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	capturedRevision = "6cece6d2631cdcae657df24b08c873a9acc6e08d"
)

func captured(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return body
}

type capturedFailure struct {
	file, stderr string
}

func (f capturedFailure) Error() string {
	return "exit status 1: " + f.stderr
}

func requireCapturedFailure(t *testing.T, err error, file string) {
	t.Helper()
	var failure capturedFailure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, file, failure.file)
}

func capturedTools(t *testing.T) func(ctx context.Context, name string, args ...string) ([]byte, error) {
	answers := map[string]string{
		"docker buildx imagetools inspect " + capturedIndex + " --format {{json .Manifest.MediaType}}": "registry/index-mediatype.out",
		"docker buildx imagetools inspect " + capturedIndex +
			" --format {{range .Manifest.Manifests}}{{.Platform.OS}}/{{.Platform.Architecture}}{{if .Platform.Variant}}/{{.Platform.Variant}}{{end}} {{end}}": "registry/index-platforms.out",
		"docker buildx imagetools inspect " + capturedIndex + ` --format {{json (index .Image "linux/amd64").Config.Labels}}`:                                   "registry/index-labels-linux-amd64.out",
		"docker buildx imagetools inspect " + capturedIndex + ` --format {{json (index .Image "linux/arm64").Config.Labels}}`:                                   "registry/index-labels-linux-arm64.out",
		"docker buildx imagetools inspect " + capturedImage + " --format {{json .Manifest.MediaType}}":                                                          "registry/image-mediatype.out",
		"docker buildx imagetools inspect " + capturedImage + " --format {{json .Image.Config.Labels}}":                                                         "registry/image-labels.out",
		"gh api repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...6cece6d2631cdcae657df24b08c873a9acc6e08d --jq {status,behind_by}": "github/compare-identical.out",
		"gh api repos/cybermonklabs/legion/compare/17827e45a324d2f1911d2a1dd51b59892bb0456b...6cece6d2631cdcae657df24b08c873a9acc6e08d --jq {status,behind_by}": "github/compare-ahead.out",
		"gh api repos/cybermonklabs/legion/compare/b13e819d57758044a6879fb02979b07cb6a8e333...6cece6d2631cdcae657df24b08c873a9acc6e08d --jq {status,behind_by}": "github/compare-behind.out",
		"gh api repos/cybermonklabs/legion/compare/e8e1d26bdf25f82542a018411663ff985f7d6c7d...ec937c83ef1995440ed031ea9538f3d471f21106 --jq {status,behind_by}": "github/compare-diverged.out",
		"gh api repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...main --jq {status,behind_by}":                                     "github/compare-main.out",
		"gh api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v9.3.0 --jq .sha":                                                                      "github/tag-commit.out",
	}
	failures := map[string]string{
		"docker buildx imagetools inspect " + capturedMissing + " --format {{json .Manifest.MediaType}}":                                                        "registry/missing-mediatype.err",
		"gh api repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...0000000000000000000000000000000000000000 --jq {status,behind_by}": "github/compare-unknown.err",
		"gh api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v0.0.0-missing --jq .sha":                                                              "github/tag-missing.err",
	}
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		call := strings.Join(append([]string{name}, args...), " ")
		if file, ok := answers[call]; ok {
			return captured(t, file), nil
		}
		if file, ok := failures[call]; ok {
			return nil, capturedFailure{file: file, stderr: strings.TrimSpace(string(captured(t, file)))}
		}
		return nil, errors.New("no captured answer for " + call)
	}
}

// The production Release reads, from the registry's own answers, the revision each platform of an
// image index names, the unknown/unknown attestations left out, and a single image's revision; a
// reference the registry does not hold is an error. An index that names a platform that is no
// os/architecture is refused before any call that would carry the platform.
func TestTheRegistryParserReadsEachPlatformsRevision(t *testing.T) {
	rel := toolRelease{run: capturedTools(t)}
	ctx := context.Background()
	revisions, err := rel.Revisions(ctx, capturedIndex)
	require.NoError(t, err)
	require.Equal(t, []string{capturedRevision, capturedRevision}, revisions)

	revisions, err = rel.Revisions(ctx, capturedImage)
	require.NoError(t, err)
	require.Equal(t, []string{capturedRevision}, revisions)

	_, err = rel.Revisions(ctx, capturedMissing)
	requireCapturedFailure(t, err, "registry/missing-mediatype.err")

	for _, row := range []struct {
		platform string
		read     bool
	}{
		{"linux/amd64", true},
		{"linux/arm/v7", true},
		{"linux", false},
		{"Linux/amd64", false},
		{"linux/arm/v7/x", false},
		{`linux/amd64").Config}}`, false},
	} {
		calls := 0
		rel := toolRelease{run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			calls++
			switch args[len(args)-1] {
			case mediaTypeFormat:
				return []byte(`"application/vnd.oci.image.index.v1+json"`), nil
			case platformsFormat:
				return []byte(row.platform + " "), nil
			}
			return []byte(`{"` + imageRevisionLabel + `":"` + capturedRevision + `"}`), nil
		}}
		revisions, err := rel.Revisions(ctx, capturedIndex)
		if row.read {
			require.NoError(t, err, row.platform)
			require.Equal(t, []string{capturedRevision}, revisions, row.platform)
			continue
		}
		require.ErrorContains(t, err, strconv.Quote(row.platform))
		require.Equal(t, 2, calls, "%s: the tool calls before the refusal", row.platform)
	}
}

// The production Release reads GitHub's comparison of two commits, as gh api's jq prints it, as
// its status, and a release tag's commit; a comparison or a tag GitHub does not hold is an error.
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
		require.Equal(t, row.want, status, "%s...%s", row.base, row.head)
	}
	_, err := rel.Compare(ctx, capturedRevision, strings.Repeat("0", 40))
	requireCapturedFailure(t, err, "github/compare-unknown.err")

	commit, err := rel.TagCommit(ctx, "envoy-infra-v9.3.0")
	require.NoError(t, err)
	require.Equal(t, "8bfdf258a874a3b75cebde096cb7ef176c38bbb1", commit)
	_, err = rel.TagCommit(ctx, "envoy-infra-v0.0.0-missing")
	requireCapturedFailure(t, err, "github/tag-missing.err")

	odd := toolRelease{run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"behind_by":2,"status":"ahead"}`), nil
	}}
	_, err = odd.Compare(ctx, capturedRevision, capturedRevision)
	require.Error(t, err)
	odd = toolRelease{run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"behind_by":0,"status":"unknown"}`), nil
	}}
	_, err = odd.Compare(ctx, capturedRevision, capturedRevision)
	require.Error(t, err)
}
