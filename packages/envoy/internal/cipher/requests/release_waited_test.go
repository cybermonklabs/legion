package requests

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAReleaseThatWaitedIsCheckedAgain: the airlock's read of a grant's values waits eleven seconds for
// the lock of the grant's row. It answers no value to a person who has lost the secret's project since,
// and writes no grant.used row; for another person's loss it goes through.
func TestAReleaseThatWaitedIsCheckedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, loses string
		want        error
		used        int
	}{
		{"the person loses the project", fixtureOperator, ErrGrantNotLive, 0},
		{"another person loses the project", insider, nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, session, key, dispatch := newProjectFixture(t, bound(rule("PRIV_KEY", "example")), privateTeam(fixtureOperator))
			listed := []string{fixtureOperator, insider}
			dispatch.SetRow(privProject, privateTeam(listed...))
			nameProjects(t, m, session, privProject)
			m.Projects = newKeptProcess(dispatch, m.Store).client
			fake := clocktest.New(time.Now())
			m.Clock = fake
			_, grant := grantOf(t, m, session, key, "read it", "PRIV_KEY")
			holder, err := m.Store.Pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(testwait.Context(t), `select 1 from grants where id = $1 for no key update`, grant); err != nil {
				t.Fatal(err)
			}
			answered := onItsOwn(func() (map[string]AirlockSecret, error) {
				values, _, err := m.AirlockValues(t.Context(), grant)
				return values, err
			})
			storetest.AwaitLockWaiters(t, m.Store.Pool, holder, 1)

			dispatch.SetRow(privProject, privateTeam(slices.DeleteFunc(listed, func(person string) bool { return person == row.loses })...))
			loss := wire.AccessLoss{ID: uuid.NewString(), Person: row.loses, Project: privProject, RecordedAt: time.Now()}
			if err := oauthstore.New(m.Store.Pool).EndLost(testwait.Context(t), []wire.AccessLoss{loss}); err != nil {
				t.Fatal(err)
			}
			fake.Advance(11 * time.Second)
			if err := holder.Rollback(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the airlock's read to answer", answered)
			if used := len(grantUsedDetails(t, m, grant)); !errors.Is(got.err, row.want) || len(got.value) != row.used || used != row.used {
				t.Fatalf("the read = %d values, %v, with %d grant.used rows; want %v, and %d of each", len(got.value), got.err, used, row.want, row.used)
			}
		})
	}
}
