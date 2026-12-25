//go:build e2e

package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	dsn := proof.cfg.PostgresDSN
	before := v87RecordedVersions(t, dsn)
	var selected []int
	for _, version := range before {
		if !held[version] {
			selected = append(selected, version)
		}
	}
	if !slices.Contains(selected, pins.Migration) {
		t.Fatalf("obsolete-holds way back selected %v without migration %d", selected, pins.Migration)
	}
	var reversed, retained []int
	for _, version := range selected {
		block, err := migrations.WayBack(version)
		if errors.Is(err, migrations.ErrNoWayBack) && version != pins.Migration {
			retained = append(retained, version)
			continue
		}
		if err != nil || strings.TrimSpace(block) == "" {
			t.Fatalf("obsolete-holds way back cannot read migration %d's published block: %v", version, err)
		}
		v87PSQL(t, dsn, strconv.Itoa(version)+".way-back.sql", strings.ReplaceAll(block, "<PROJECT>", f.Project))
		reversed = append(reversed, version)
	}
	wantEarlier := slices.DeleteFunc(slices.Clone(before), func(version int) bool {
		return slices.Contains(reversed, version)
	})
	if actual := v87RecordedVersions(t, dsn); !slices.Equal(actual, wantEarlier) {
		t.Fatalf("obsolete-holds way back recorded %v after reversing %v, want %v", actual, reversed, wantEarlier)
	}
	currentBinary, currentDir, currentDist := board.binary, board.dir, board.webDist
	root := os.Getenv("LEGION_E2E_COMPOSED_PREDECESSOR_ROOT")
	driver := os.Getenv("LEGION_E2E_COMPOSED_PREDECESSOR_DRIVER")
	board.binary = filepath.Join(filepath.Dir(driver), "bin", "dispatch")
	board.dir, board.webDist = filepath.Join(root, "packages", "envoy"), filepath.Join(root, "packages", "dispatch", "web", "dist")
	board.start()
	broker := sharedScratchBroker()
	runObsoleteHoldsPredecessor(t, "PREDECESSOR", "TestComposedWorkflowsObsoleteHoldsWayBackBoot", []string{
		"LEGION_E2E_COMPOSED_WAY_BACK_REVISION=" + pins.Predecessor,
		"LEGION_E2E_COMPOSED_WAY_BACK_DISPATCH=" + board.base,
		"LEGION_E2E_COMPOSED_WAY_BACK_BEARER=" + board.token,
		"LEGION_E2E_COMPOSED_WAY_BACK_BROKER=" + broker.url,
		"LEGION_E2E_COMPOSED_WAY_BACK_MACHINE_TOKEN_FILE=" + broker.machineTokenFile,
		"LEGION_E2E_COMPOSED_WAY_BACK_FIXTURE=" + filepath.Join(composedEvidence(t), f.Form+"-operations.json"),
		"LEGION_E2E_COMPOSED_TRANSFER_DAEMON=" + proof.cfg.PostgresDSN,
	}, f.Form+"-way-back-test.log", func() string {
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
	if actual := v87RecordedVersions(t, dsn); !slices.Equal(actual, wantEarlier) {
		t.Fatalf("obsolete-holds earlier boot recorded %v, want the unchanged rollback versions %v", actual, wantEarlier)
	}
	pause := f
	readObsoleteHoldsFixture(t, pool, &pause)
	if pause.Pause != f.Pause || pause.Phase == "held" {
		t.Fatal("obsolete-holds way back ended the project's pause or resurrected its hold")
	}
	assertObsoleteHoldsPausedOrQueued(t, pool, f, episode)
	count, err := proof.st.Migrate(t.Context())
	if err != nil || count != len(reversed) {
		t.Fatalf("obsolete-holds reapplication applied %d migrations, want %d: %v", count, len(reversed), err)
	}
	if actual, want := slices.Sorted(slices.Values(v87RecordedVersions(t, dsn))), slices.Sorted(slices.Values(before)); !slices.Equal(actual, want) {
		t.Fatalf("obsolete-holds reapplication recorded %v, want %v", actual, want)
	}
	assertObsoleteHoldsPausedOrQueued(t, pool, f, episode)
	composedCapture(t, f.Form+"-way-back-migration.json", map[string]any{
		"selected": selected, "reversed": reversed, "retained": retained, "reapplied": count, "preceding_boot": receipt.Revision,
	})
}
