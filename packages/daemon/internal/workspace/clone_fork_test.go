package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheProvisioningHelperRunsWhileTheProcessForks(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	testexec.RunsBeside(t, 400, func(int) error {
		credential, err := newProvisioningCredential(parent, testInstallationToken)
		if err != nil {
			return fmt.Errorf("make the provisioning credential: %w", err)
		}
		helper := exec.CommandContext(testwait.Context(t), filepath.Join(credential.dir, "helper"), "get")
		helper.Env = append([]string{"PATH=" + os.Getenv("PATH")}, credential.env...)
		answer, run := helper.Output()
		if err := credential.remove(); err != nil {
			return fmt.Errorf("remove the provisioning credential: %w", err)
		}
		switch {
		case run != nil:
			return fmt.Errorf("run the provisioning helper: %w", run)
		case !strings.Contains(string(answer), testInstallationToken):
			return fmt.Errorf("the provisioning helper answered %q, want the token it was made with", answer)
		}
		return nil
	})
}
