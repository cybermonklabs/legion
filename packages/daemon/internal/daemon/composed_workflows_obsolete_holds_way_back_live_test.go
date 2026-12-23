//go:build e2e

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func stageObsoleteHoldsWayBack(t *testing.T, pins obsoleteHoldsPins, proof liveProof, board *scratchDispatch, f obsoleteHoldsFixture, episode int64) {
	t.Helper()
	versions, err := os.ReadFile(os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_MIGRATIONS"))
	if err != nil || len(versions) == 0 {
		t.Fatal("obsolete-holds way back requires the exact predecessor's nonempty migration set")
	}
	held := map[int]bool{}
	for _, line := range strings.Fields(string(versions)) {
		version, err := strconv.Atoi(line)
		if err != nil || version <= 0 || held[version] {
			t.Fatalf("obsolete-holds way back has an invalid predecessor migration %q", line)
		}
		held[version] = true
	}
	pool := proof.st.Pool()
	// The deploy's way-back command compares migration sets in reverse application order.
	rows, err := pool.Query(t.Context(), `select version from schema_version order by applied_at desc, version desc`)
	if err != nil {
		t.Fatal(err)
	}
	var selected []int
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if !held[version] {
			selected = append(selected, version)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(selected) != 1 || selected[0] != pins.Migration {
		t.Fatalf("obsolete-holds way back selected %v, want only migration %d", selected, pins.Migration)
	}
	block, err := migrations.WayBack(pins.Migration)
	if err != nil || strings.TrimSpace(block) == "" {
		t.Fatalf("obsolete-holds way back does not have its migration's published block: %v", err)
	}
	sql := filepath.Join(t.TempDir(), "way-back.sql")
	if err := os.WriteFile(sql, []byte(strings.ReplaceAll(block, "<PROJECT>", f.Project)), 0o600); err != nil {
		t.Fatal(err)
	}
	composedPostgresTool(t, "psql", proof.cfg.PostgresDSN, "-X", "-v", "ON_ERROR_STOP=1", "-f", sql)
	currentBinary, currentDir, currentDist := board.binary, board.dir, board.webDist
	root := os.Getenv("LEGION_E2E_COMPOSED_PREDECESSOR_ROOT")
	driver := os.Getenv("LEGION_E2E_COMPOSED_PREDECESSOR_DRIVER")
	board.binary = filepath.Join(filepath.Dir(driver), "bin", "dispatch")
	board.dir, board.webDist = filepath.Join(root, "packages", "envoy"), filepath.Join(root, "packages", "dispatch", "web", "dist")
	board.start()
	// The board reads broker tokens back at this process's broker (its env, the broker's
	// dispatchEnv), so the predecessor's daemon trades its machine identity here. A token the board
	// does not take is a 401 to the daemon's GET /api/v1/whoami, which the daemon's boot waits out
	// without end: the board's first such line ends the driver and fails the test.
	broker := sharedScratchBroker()
	runObsoleteHoldsPredecessor(t, "PREDECESSOR", "TestComposedWorkflowsObsoleteHoldsWayBackBoot", []string{
		"LEGION_E2E_COMPOSED_WAY_BACK_REVISION=" + pins.Predecessor,
		"LEGION_E2E_COMPOSED_WAY_BACK_DISPATCH=" + board.base,
		"LEGION_E2E_COMPOSED_WAY_BACK_BEARER=" + board.token,
		"LEGION_E2E_COMPOSED_WAY_BACK_BROKER=" + broker.url,
		"LEGION_E2E_COMPOSED_WAY_BACK_MACHINE_TOKEN_FILE=" + broker.machineTokenFile,
		"LEGION_E2E_COMPOSED_WAY_BACK_FIXTURE=" + filepath.Join(composedEvidence(t), f.Form+"-operations.json"),
		"LEGION_E2E_COMPOSED_TRANSFER_DAEMON=" + proof.cfg.PostgresDSN,
	}, "obsolete-holds-way-back-test.log", func() string {
		for line := range strings.Lines(board.output.String()) {
			if strings.Contains(line, " route=/api/v1/whoami ") && strings.Contains(line, " status=401 ") {
				return strings.TrimSpace(line)
			}
		}
		return ""
	})
	board.stop()
	board.binary, board.dir, board.webDist = currentBinary, currentDir, currentDist
	var receipt struct {
		Revision string `json:"revision"`
		Issue    string `json:"issue"`
		Launches int    `json:"launches"`
		Pause    int64  `json:"pause"`
		Complete bool   `json:"complete"`
	}
	readObsoleteHoldsJSON(t, filepath.Join(composedEvidence(t), f.Form+"-way-back-boot.json"), &receipt)
	if receipt.Revision != pins.Predecessor || receipt.Issue != f.Issue || receipt.Pause != f.Pause || receipt.Launches != 0 || !receipt.Complete {
		t.Fatal("obsolete-holds did not observe the exact stopped predecessor boot on the same paused fixture")
	}
	pause := f
	readObsoleteHoldsFixture(t, pool, &pause)
	if pause.Pause != f.Pause || pause.Phase == "held" {
		t.Fatal("obsolete-holds way back ended the project's pause or resurrected its hold")
	}
	assertObsoleteHoldsPausedOrQueued(t, pool, f, episode)
	count, err := proof.st.Migrate(t.Context())
	if err != nil || count != 1 {
		t.Fatalf("obsolete-holds reapplication applied %d migrations, want one: %v", count, err)
	}
	assertObsoleteHoldsPausedOrQueued(t, pool, f, episode)
	composedCapture(t, f.Form+"-way-back-migration.json", map[string]any{
		"selected": selected, "reapplied": count, "preceding_boot": receipt.Revision,
	})
}
