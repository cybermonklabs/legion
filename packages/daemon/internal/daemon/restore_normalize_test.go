package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestABootWritesBackTheDeathChargeItsNormalizationClears(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := projectTokens(t, project)("LEGION-951", claim.RoleImplementer)

	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	suspended := earlierBootClaim(project, token, "LEGION-951", "ses_951", supervise.StateQueued, 1)
	suspended.Locator, suspended.CapabilityHash = nil, nil
	suspended.DeathCharged = true
	if _, err := st.PutClaim(ctx, suspended); err != nil {
		t.Fatalf("record %s: %v", token, err)
	}

	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	if got := d.claim(token); !claimHeldIn(got, supervise.StateQueued, nil) {
		t.Fatalf("%s is %s after the boot, want suspended as it was stored", token, got.State)
	}
	var charged bool
	if err := st.Pool().QueryRow(ctx, `select death_charged from claims where token = $1`, string(token)).Scan(&charged); err != nil {
		t.Fatalf("read %s's stored death charge: %v", token, err)
	}
	if charged {
		t.Errorf("%s, which records no process, is still stored with a death charged after the boot; want the boot to write back the charge its normalization cleared", token)
	}
}
