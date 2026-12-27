package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTheCompatibilityImageRefusesAStoreTheReleaseBeforeLeftWithoutWritingIt(t *testing.T) {
	t.Parallel()
	st, dsn := storeWithholding(t, "legion_lossy_boot")
	pool := st.Pool()
	read := func() [3][]string {
		return [3][]string{
			textRows(t, pool, `select version::text from schema_version order by version`),
			textRows(t, pool, `select l::text from leader l order by l::text`),
			textRows(t, pool, `select b::text from daemon_boot b order by b::text`),
		}
	}
	before := read()
	cfg := testConfig(t)
	cfg.PostgresDSN = dsn
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	err := run(ctx, cfg, quietLogger(), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{})))
	var refused *store.LossyUpgradeError
	pending := []int{20261223231252, 20261224031636, 20261224031758, 20261225235258, 20261225235259, 20261225235300, 20261225235301,
		20261225235302, 20261225235303, 20261225235304, 20261225235305, 20261225235306, 20261225235355, 20261225235356}
	if !errors.As(err, &refused) || !slices.Equal(refused.Pending, pending) {
		t.Fatalf("the boot on a store the release before left = %v, want the refusal naming the 14 lossy versions pending %v", err, pending)
	}
	if after := read(); !slices.Equal(after[0], before[0]) || !slices.Equal(after[1], before[1]) || !slices.Equal(after[2], before[2]) {
		t.Fatalf("schema_version, leader and daemon_boot after the refused boot = %q, want them as before it, %q", after, before)
	}

	migrated := testConfig(t)
	d := startDaemon(t, migrated, fakeRuntime(fake.NewRuntime(), &built{}))
	d.stop()
}
