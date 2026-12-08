package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// This is the repository's pinned Ubuntu 26.04 CI mirror, not a moving tag.
const databaseRightsOfflineImage = "ghcr.io/cybermonklabs/legion/ci@sha256:d66b366dac61b575bee2aef07e9c26e8070096fbe84a3d4d3eb0da069b5d76db"

func TestDatabaseRightsCommandIsOffline(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker", Target: ".", Env: append(os.Environ(), "GOWORK=off")})
	cmd := exec.CommandContext(t.Context(), binary, databaseRightsCommand)
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	if os.Getenv("CI") != "" {
		if _, err := exec.LookPath("docker"); err != nil {
			t.Fatalf("offline CI proof requires the container runtime: %v", err)
		}
		cmd = exec.CommandContext(t.Context(), "docker", "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--cpus", "1", "--memory", "256m", "--mount", "type=bind,source="+filepath.Dir(binary)+",target=/command,readonly", "--entrypoint", "/command/"+filepath.Base(binary), databaseRightsOfflineImage, databaseRightsCommand)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("offline database-rights: %v\n%s", err, &stderr)
	}
	if stderr.Len() != 0 {
		t.Fatalf("offline command wrote stderr: %s", &stderr)
	}
	want, err := store.DatabaseRightsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatal("real executable did not emit the canonical policy bytes")
	}
	var document struct {
		Format string `json:"format"`
		Schema string `json:"source_schema"`
		Digest string `json:"migration_set_digest"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	digest, err := store.MigrationsDigest()
	if err != nil {
		t.Fatal(err)
	}
	if document.Format != "cipher-database-rights/1" || document.Schema != "public" || document.Digest != digest {
		t.Fatalf("unexpected offline contract: %+v", document)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' || bytes.HasSuffix(data, []byte("\n\n")) {
		t.Fatal("canonical JSON must end in exactly one newline")
	}
	hash := sha256.Sum256(data)
	t.Logf("inventory_sha256=%s migration_set_digest=%s", hex.EncodeToString(hash[:]), digest)
}
