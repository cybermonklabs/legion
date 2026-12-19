//go:build e2e

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cipherServingDatabase readies admin's database for a broker that serves no migration and signs in
// only as the restricted cipher_serving role, as packages/dispatch/e2e/run-broker.sh does: the
// broker's own rights inventory (database-rights), the head checkout's
// bootstrap-cipher-roles-fixture.sh for a migration LOGIN and a serving LOGIN, then the broker's
// explicit migrate under the migration LOGIN. It answers the serving LOGIN's URL; a cleanup removes
// the two LOGINs. The broker reads that URL with BROKER_DATABASE_SERVING_ROLE=cipher_serving.
// LEGION_E2E_CIPHER_SOURCE names the checkout whose scripts do it: the head's, whichever tree the
// driver was built from, since every arm serves the head-built broker. broker-boot-recovery.sh and
// controller-exchange.sh copy this file into the base's tree beside their drivers.
func cipherServingDatabase(t *testing.T, broker, admin string) string {
	t.Helper()
	root := os.Getenv("LEGION_E2E_CIPHER_SOURCE")
	if root == "" {
		t.Fatal("setup: LEGION_E2E_CIPHER_SOURCE is unset; the broker's database roles come from the head checkout's bootstrap-cipher-roles-fixture.sh")
	}
	scripts := filepath.Join(root, "packages", "envoy", "scripts")
	dir := t.TempDir()
	capabilities := filepath.Join(dir, "capabilities")
	if err := os.Mkdir(capabilities, 0o700); err != nil {
		t.Fatal(err)
	}
	rights, err := exec.Command(broker, "database-rights").Output()
	if err != nil {
		t.Fatalf("setup: the broker's database-rights: %v", err)
	}
	inventory := filepath.Join(dir, "rights.json")
	if err := os.WriteFile(inventory, rights, 0o600); err != nil {
		t.Fatal(err)
	}
	adminEnv := append(os.Environ(), "CIPHER_FIXTURE_ADMIN_URL="+admin)
	bootstrap := exec.Command("bash", filepath.Join(scripts, "bootstrap-cipher-roles-fixture.sh"),
		"--admin-dsn-env", "CIPHER_FIXTURE_ADMIN_URL", "--inventory", inventory, "--out", capabilities)
	bootstrap.Env = adminEnv
	if output, err := bootstrap.CombinedOutput(); err != nil {
		t.Fatalf("setup: bootstrap the broker's database roles: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		cleanup := exec.Command("bash", "-c", `. "$1/lib/pg-url.sh" && pg_url_run "$CIPHER_FIXTURE_ADMIN_URL" psql -X -q -v ON_ERROR_STOP=1 -f "$2"`,
			"cipher-roles-cleanup", scripts, filepath.Join(capabilities, "cleanup.sql"))
		cleanup.Env = adminEnv
		if output, err := cleanup.CombinedOutput(); err != nil {
			t.Errorf("remove the broker's database LOGINs: %v\n%s", err, output)
		}
	})
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(capabilities, name))
		if err != nil {
			t.Fatalf("setup: read the bootstrap's %s: %v", name, err)
		}
		return strings.TrimSpace(string(data))
	}
	migrate := exec.Command(broker, "migrate")
	migrate.Env = append(os.Environ(), "BROKER_DATABASE_URL="+read("migration-url"))
	if output, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("setup: the broker's explicit migrate: %v\n%s", err, output)
	}
	return read("serving-url")
}
