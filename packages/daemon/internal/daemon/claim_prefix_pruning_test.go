package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Ending reviewer must not remove the live reviewer-security claim's files. Both claims belong
// to the same issue, so their tokens differ only in their role names, one extending the other.
func TestPruningAClaimPreservesFilesOfARoleWhoseNameExtendsItsOwn(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ended, err := claim.NewToken("s1", "LEGION-43", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	live, err := claim.NewToken("s1", "LEGION-43", "reviewer-security")
	if err != nil {
		t.Fatal(err)
	}
	claimSecrets(t, stateDir, ended)
	claimSecrets(t, stateDir, live)
	livePrompt := runtime.SecretFilePath(stateDir, planRolePromptName(live))
	writeFile(t, livePrompt)
	files := []string{
		runtime.SecretFilePath(stateDir, string(live)),
		runtime.SecretFilePath(stateDir, string(live)+"-grant"),
		filepath.Join(runtime.GHConfigDir(stateDir, live), ghconfig.HostsFile),
		filepath.Join(runtime.GHConfigDir(stateDir, live), ghconfig.ConfigFile),
		livePrompt,
	}
	before := make(map[string][]byte, len(files))
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before[path] = body
	}
	store := pruningStore{dir: runtime.SecretsDir(stateDir), log: quietLogger()}
	store.written(supervise.Claim{Token: live, Locator: pluginTestLocator(live)})
	store.written(supervise.Claim{Token: ended})
	if _, err := os.Stat(runtime.SecretFilePath(stateDir, string(ended))); !os.IsNotExist(err) {
		t.Errorf("the ended claim's boot token remains: %v", err)
	}
	for path, want := range before {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("ending %s changed the live claim %s file %s: contents %q, error %v, want %q", ended, live, path, got, err, want)
		}
	}
}
