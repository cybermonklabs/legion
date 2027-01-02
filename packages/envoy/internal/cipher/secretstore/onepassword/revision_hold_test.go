package onepassword_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

func TestHeldReadsDoNotTakeTurnsCommittingTwoViews(t *testing.T) {
	t.Run("a broker at revision 0 reads the vault fresh", func(t *testing.T) {
		r := newBudgetRig(t, 900)
		r.setCounts(t, r.limit-r.limit/5+r.limit/10, r.limit/10)
		requests := r.fake.Requests()
		a, err := policy.NewCurrentOn(t.Context(), r.loader(r.replica()), time.Hour, r.clock)
		if err != nil {
			t.Fatalf("the first load during both holds: %v", err)
		}
		if n, _ := r.revisionCounts(t); n != 1 || a.Get().Head.Revision != 1 {
			t.Fatalf("the first load wrote %d revisions and publishes revision %d; want revision 1", n, a.Get().Head.Revision)
		}
		if r.fake.Requests() == requests {
			t.Fatal("the first load called 1Password for nothing: it answered from no read")
		}
	})
	for _, hold := range []string{"list", "list_and_describe"} {
		t.Run(hold, func(t *testing.T) {
			r := newBudgetRig(t, 900)
			ctx := t.Context()
			a, err := policy.NewCurrentOn(ctx, r.loader(r.replica()), time.Hour, r.clock)
			if err != nil {
				t.Fatalf("A's first load: %v", err)
			}
			name := policy.SlugToName(r.titles[0][len(testPrefix):])
			r.retag(t, map[string]string{"tier": policy.TierHuman})
			b, err := policy.NewCurrentOn(ctx, r.loader(r.replica()), time.Hour, r.clock)
			if err != nil {
				t.Fatalf("B's first load: %v", err)
			}
			if got := b.Get().Secrets[name]; got.Tier != policy.TierHuman || b.Get().Head.Revision != 2 {
				t.Fatalf("B serves %s at tier %q at revision %d, want tier human at revision 2", name, got.Tier, b.Get().Head.Revision)
			}
			switch hold {
			case "list":
				r.setCount(t, r.limit-r.limit/5)
			case "list_and_describe":
				r.setCounts(t, r.limit-r.limit/5+r.limit/10, r.limit/10)
			}
			r.retag(t, map[string]string{"owner": "bob@example.com"})
			brokers := []broker{{"A", a}, {"B", b}}
			revisions, rows := r.revisionCounts(t)
			_, validatedRevision, validatedAt := r.validation(t)
			r.rounds(t, brokers, name, 4)
			n, m := r.revisionCounts(t)
			if _, revision, at := r.validation(t); revision != validatedRevision || !at.Equal(validatedAt) {
				t.Errorf("held Lists moved the full-validation observation from revision %d at %s to revision %d at %s; want it where B's first load left it", validatedRevision, validatedAt, revision, at)
			}
			switch hold {
			case "list":
				if n-revisions != 1 {
					t.Errorf("held Lists with fresh Describes committed %d revisions and %d policy.changed rows; want the owner's change once", n-revisions, m-rows)
				}
				r.serving(t, brokers, name, policy.TierHuman, "bob@example.com")
			case "list_and_describe":
				if n != revisions || m != rows {
					t.Errorf("held reads committed %d revisions and %d policy.changed rows; want none", n-revisions, m-rows)
				}
				r.serving(t, brokers, name, policy.TierHuman, "ada@example.com")
				for _, reread := range []func(context.Context, string) (policy.Lookup, error){a.RefreshOne, a.RefreshUnserved} {
					if _, err := reread(ctx, name); err != nil {
						t.Fatalf("A's held reread of %s: %v", name, err)
					}
				}
				if after, changes := r.revisionCounts(t); after != revisions || changes != rows {
					t.Errorf("held rereads committed %d revisions and %d policy.changed rows; want none", after-revisions, changes-rows)
				}
				r.serving(t, brokers, name, policy.TierHuman, "ada@example.com")
				r.setCounts(t, 0, 0)
				r.rounds(t, brokers, name, 2)
				if after, _ := r.revisionCounts(t); after-n != 1 {
					t.Errorf("once the hold ended, the fresh view committed %d revisions; want the owner's change once", after-n)
				}
				if head, revision, at := r.validation(t); revision != head || !at.After(validatedAt) {
					t.Errorf("once the hold ended, the observation is of revision %d at %s; want the head, revision %d, validated after %s", revision, at, head, validatedAt)
				}
				r.serving(t, brokers, name, policy.TierHuman, "bob@example.com")
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAListThatReadTheVaultStandsOverAHeldDescribe(t *testing.T) {
	for _, row := range []string{"every_item_archived", "owner_changed"} {
		t.Run(row, func(t *testing.T) {
			r := newBudgetRig(t, 900)
			ctx := t.Context()
			a, err := policy.NewCurrentOn(ctx, r.loader(r.replica()), time.Hour, r.clock)
			if err != nil {
				t.Fatalf("the first load: %v", err)
			}
			names := make([]string, len(r.titles))
			for i, title := range r.titles {
				names[i] = policy.SlugToName(title[len(testPrefix):])
			}
			revisions, rows := r.revisionCounts(t)
			switch row {
			case "every_item_archived":
				for _, id := range r.ids {
					if err := r.fake.Archive(ctx, id); err != nil {
						t.Fatal(err)
					}
				}
			case "owner_changed":
				r.retag(t, map[string]string{"owner": "bob@example.com"})
			}
			r.setCounts(t, r.limit/10, r.limit/10)
			r.clock.Advance(5 * time.Minute)
			if err := a.Refresh(context.Background()); err != nil {
				t.Fatalf("the reload: %v", err)
			}
			if held := r.log.Lines(heldLine); !strings.Contains(held, "call=describe ") || strings.Contains(held, "call=list ") {
				t.Fatalf("the reload's holds were %q; want Describe held and List not", held)
			}
			n, m := r.revisionCounts(t)
			head, validated, _ := r.validation(t)
			if n-revisions != 1 || validated != head || a.Get().Head.Revision != head {
				t.Fatalf("the reload committed %d revisions, validated revision %d and publishes revision %d; want one revision, the head %d, validated and published", n-revisions, validated, a.Get().Head.Revision, head)
			}
			switch row {
			case "every_item_archived":
				if m-rows != len(names) {
					t.Errorf("the revocation wrote %d policy.changed rows; want one for each of the %d names", m-rows, len(names))
				}
				for _, name := range names {
					if _, served := a.Get().Secrets[name]; served {
						t.Errorf("after every item was archived the broker still serves %s", name)
					}
				}
			case "owner_changed":
				if got := a.Get().Secrets[names[0]]; got.Owner != "bob@example.com" {
					t.Errorf("after the owner change the broker serves %s under %q; want bob@example.com", names[0], got.Owner)
				}
			}
		})
	}
}

type broker struct {
	name    string
	current *policy.Current
}

func (r *budgetRig) loader(s *onepassword.Store) policy.Loader {
	return policy.Loader{Revisions: r.st, Store: s, Configuration: policy.Configuration{StoreProvider: onepassword.Name, Prefix: testPrefix, KeySelection: testVault}}
}

func (r *budgetRig) retag(t *testing.T, set map[string]string) {
	t.Helper()
	item, ok := r.fake.Item(r.ids[0])
	if !ok {
		t.Fatalf("the vault holds no item %s", r.ids[0])
	}
	r.clock.Advance(time.Minute)
	if _, err := r.fake.PutTags(context.Background(), item, set, nil); err != nil {
		t.Fatalf("retag %s: %v", r.ids[0], err)
	}
}

func (r *budgetRig) rounds(t *testing.T, brokers []broker, name string, n int) {
	t.Helper()
	for round := range n {
		r.clock.Advance(5 * time.Minute)
		for _, b := range brokers {
			if err := b.current.Refresh(context.Background()); err != nil {
				t.Fatalf("round %d, %s's reload: %v", round, b.name, err)
			}
			revisions, rows := r.revisionCounts(t)
			served := b.current.Get().Secrets[name]
			t.Logf("round %d, after %s's reload: %s serves %s at tier %q under %s at revision %d; the database holds %d revisions and %d policy.changed rows",
				round, b.name, b.name, name, served.Tier, served.Owner, b.current.Get().Head.Revision, revisions, rows)
		}
	}
}

func (r *budgetRig) serving(t *testing.T, brokers []broker, name, tier, owner string) {
	t.Helper()
	head, err := store.ReadPolicyHead(context.Background(), r.pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range brokers {
		served := b.current.Get().Secrets[name]
		if served.Tier != tier || served.Owner != owner || b.current.Get().Head.Revision != head.Revision {
			t.Errorf("%s serves %s at tier %q under %s at revision %d; want tier %s under %s at the head, revision %d", b.name, name, served.Tier, served.Owner, b.current.Get().Head.Revision, tier, owner, head.Revision)
		}
	}
}

func (r *budgetRig) setCounts(t *testing.T, n, describes int) {
	t.Helper()
	ctx := context.Background()
	if _, err := r.pool.Exec(ctx, `delete from onepassword_requests`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into onepassword_requests (hour, requests, describe_requests) values ($1, $2, $3)`, r.clock.Now().Truncate(time.Hour), n, describes); err != nil {
		t.Fatal(err)
	}
}

func (r *budgetRig) revisionCounts(t *testing.T) (revisions, rows int) {
	t.Helper()
	if err := r.pool.QueryRow(context.Background(), `select (select count(*) from policy_revisions), (select count(*) from audit where kind='policy.changed')`).Scan(&revisions, &rows); err != nil {
		t.Fatal(err)
	}
	return revisions, rows
}

func (r *budgetRig) validation(t *testing.T) (revision, validated int64, at time.Time) {
	t.Helper()
	head, err := store.ReadPolicyHead(context.Background(), r.pool)
	if err != nil {
		t.Fatal(err)
	}
	return head.Revision, head.ValidatedRevision, head.ValidatedAt
}
