package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestTheRepairImageConvertsAStoreTheReleaseBeforeLeftAtBoot(t *testing.T) {
	t.Parallel()
	st, dsn := storeWithholding(t, "legion_lossy_boot")
	pool := st.Pool()
	if got := textRows(t, pool, `select count(*)::text from schema_version where version = 20261225235301`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the store the release before left records 20261225235301 %q times, want a store with the lossy versions pending", got)
	}
	cfg := testConfig(t)
	cfg.PostgresDSN = dsn
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	d.stop()
	if got := textRows(t, pool, `select state from upgrade_cutover where state <> 'reversed'`); !slices.Equal(got, []string{"converted"}) {
		t.Fatalf("the standing cutover after the boot = %q, want the one conversion the boot made", got)
	}
	lossy := []string{"20261223231252", "20261224031636", "20261224031758", "20261225235258", "20261225235259", "20261225235300",
		"20261225235301", "20261225235302", "20261225235303", "20261225235304", "20261225235305", "20261225235306", "20261225235355",
		"20261225235356"}
	for _, version := range lossy {
		if got := textRows(t, pool, `select capture->>$1 from upgrade_cutover where state = 'converted'`, version); !slices.Equal(got, []string{"captured"}) {
			t.Errorf("the conversion records %s as %q, want it captured", version, got)
		}
		if got := textRows(t, pool, `select count(*)::text from schema_version where version = $1::bigint`, version); !slices.Equal(got, []string{"1"}) {
			t.Errorf("after the boot schema_version records %s %q times, want once", version, got)
		}
	}
}
