package daemon

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPauseHoldTextsDescribeTheUnusedDiskException(t *testing.T) {
	t.Parallel()
	stale := regexp.MustCompile(`(?is)until a role of (it|that pod|the pod|each) is (ready|running)|none of whose roles (runs|is live) yet|until a role of (the|that) pod (runs|is live) again[.;]`)
	for _, path := range []string{
		"packages/contracts/src/legion-api.ts",
		"packages/pi-shared/src/daemon-client.ts",
		"packages/daemon/internal/api/contract_20261125182642_agent-actions.go",
		"packages/pi-legion/.changes/unreleased/pr4065-controller-replace-pod.yaml",
		"packages/pi-legion/src/tools.ts",
		"packages/daemon/internal/daemon/podupdate_request.go",
		"packages/daemon/internal/daemon/podkeep.go",
		"docs/kubernetes.md",
	} {
		t.Run(path, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("../../../..", path))
			if err != nil {
				t.Fatal(err)
			}
			text := string(body)
			if old := stale.FindString(text); old != "" {
				t.Errorf("stale pause-hold text %q", old)
			}
			if !strings.Contains(strings.ToLower(text), "unused") {
				t.Error("the pause-hold text omits the unused-disk exception")
			}
		})
	}
	// Prove this check sees the generated and shared-client wordings too.
	for _, old := range []string{"none of whose roles is live yet", "until a role of the pod is live again;", "until a role of that pod runs again."} {
		if !stale.MatchString(old) {
			t.Fatalf("text check cannot see its stale wording %q", old)
		}
	}
}
