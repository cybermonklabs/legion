package requests

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestGitHubBudgetSweepDropsOnlyExpiredHours(t *testing.T) {
	t.Parallel()
	m, _, grant, _ := twoNameGrant(t, "read the service")
	now := time.Now().UTC().Truncate(time.Hour)
	if ok, err := m.ReserveGitHubBudget(t.Context(), grant, now, 3); err != nil || !ok {
		t.Fatalf("reserve current hour = %v, %v", ok, err)
	}
	if _, err := m.Store.Pool.Exec(t.Context(), `insert into github_grant_budget(grant_id,hour,calls) values ($1,$2,1)`, grant, now.Add(-4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sweeper := &Sweeper{Enrollments: &enroll.Service{Store: m.Store}, Machine: m, MachineLogins: &machine.Service{Store: m.Store}, OAuth: oauthstore.New(m.Store.Pool)}
	sweeper.Tick(t.Context())
	var old int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from github_grant_budget where grant_id=$1 and hour=$2`, grant, now.Add(-4*time.Hour)).Scan(&old); err != nil || old != 0 {
		t.Fatalf("old hour rows = %d, %v; want none", old, err)
	}
	var count int
	if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from github_grant_budget where grant_id=$1 and hour=$2`, grant, now).Scan(&count); err != nil || count != 1 {
		t.Fatalf("current hour rows = %d, %v; want one", count, err)
	}
}
