package textcheck

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/testcheckout"
)

// TestCoreAndTheListenerAgreeOnAnAllowedHost (infra/core/allowed_hosts_agreement_test.go) imports
// the listener's config package, which go list does not count: a non-test import would put it in
// `go list -deps ./cmd/...`, the path list a plugin release is cut from (README.md, "Changing the
// module"), so an edit to Envoy's config would cut a plugin release.
func TestCoreCompilesNoListenerConfigPackage(t *testing.T) {
	t.Parallel()
	for _, dep := range moduleDeps(t, "./core") {
		require.NotEqual(t, "github.com/sjawhar/envoy/internal/config", dep,
			"the core package imports the listener's config package")
	}
}

func moduleDeps(t *testing.T, pattern string) []string {
	t.Helper()
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", pattern)
	list.Dir = testcheckout.In(t, filepath.Join("..", ".."))
	out, err := list.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.Fields(string(out))
}
