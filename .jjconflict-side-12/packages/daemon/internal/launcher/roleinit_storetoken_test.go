//go:build linux

package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// storeTokenSecret is what the store-token case's files hold, as a warm pod's launcher writes the
// git cache's token there at adoption.
const storeTokenSecret = "store-token-secret"

// A role of a warm pod cannot read the git cache's token its launcher wrote at adoption into the
// store-token volume, which the pod's roles container mounts under the roles directory
// (StoreTokenDirName) and role-init covers with the rest of that directory in every role's
// namespace. The case runs in a microVM stage (microVMStageReport), which stands for the pod's
// container and its launcher: it writes the token into <roles-dir>/.store-token, as the launcher
// does, and into a provision directory beside the roles directory, which is the same volume
// mounted without role-init's mask, where the vws sidecar mounts it in its own container. Role A's
// agent reads neither from under the cover. The controls: the stage, as the launcher, reads the
// token where it wrote it; and the agent reads the copy outside the cover, so the agent's read
// does reach a file that is there.
func TestRoleCannotReadTheStoreToken(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	report, output := microVMStageReport(t, microVMPlan{Case: "store-token"})
	for _, want := range []struct{ key, value, why string }{
		{"stage masked", "read", "control: the launcher reads the token it wrote into the store-token volume"},
		{"agent-a masked", "ENOENT", "a role finds no store token: the cover over the roles directory hides the volume"},
		{"agent-a unmasked", "read", "control: the same volume mounted without role-init's mask is read by the role"},
		{"stage-a status", "0", "role A's role-init reports its agent's exit"},
	} {
		if got, ok := report[want.key]; !ok || got != want.value {
			t.Errorf("%s = %q, want %q: %s\n%s", want.key, got, want.value, want.why, output)
		}
	}
}

// storeToken is the store-token case's stage (TestRoleCannotReadTheStoreToken).
func (s *microVMStage) storeToken() error {
	masked := filepath.Join(s.cover.RolesDir, StoreTokenDirName, "LEGION_PROVISION_TOKEN")
	unmasked := filepath.Join(s.plan.Mount, "provision", "LEGION_PROVISION_TOKEN")
	for _, file := range []string{masked, unmasked} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(storeTokenSecret), adoptedFileMode); err != nil {
			return err
		}
	}
	fmt.Printf("stage masked=%s\n", readStoreTokenFile(masked))
	body, err := json.Marshal(microVMAgentPlan{
		Case: "store-token", Label: "agent-a", Role: "a", Cover: s.cover, Files: []string{masked, unmasked}, Deadline: s.plan.Deadline,
	})
	if err != nil {
		return err
	}
	process, err := s.startShimInPod("a", 1, append([]string{stageSelf}, reentry(s.t, "TestMicroVMRoleAgentHelper")...),
		[]string{microVMAgentEnv + "=" + string(body)}, "")
	if err != nil {
		return err
	}
	running(s.t, "stage-a", process).finish()
	return nil
}

// readStoreToken is the store-token case's agent: it reads the plan's two files, the store token
// under the cover and the same file outside it.
func readStoreToken(plan microVMAgentPlan, say func(key, value string)) {
	say("masked", readStoreTokenFile(plan.Files[0]))
	say("unmasked", readStoreTokenFile(plan.Files[1]))
}

// readStoreTokenFile is `read` where path holds storeTokenSecret, and else the name of the errno
// the read failed with, or `other` for a file that holds something else.
func readStoreTokenFile(path string) string {
	body, err := os.ReadFile(path)
	switch {
	case err != nil:
		return errnoName(err)
	case string(body) != storeTokenSecret:
		return "other"
	}
	return "read"
}
