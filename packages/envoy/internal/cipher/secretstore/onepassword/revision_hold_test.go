package onepassword_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// TestHeldReadsDoNotTakeTurnsCommittingTwoViews: two brokers share one database, so one request
// budget and one policy head, and each holds a last read of the vault of its own: A listed it
// before the first item's tier changed to human, and B after, and B's first load committed
// revision 2 with B's view. The vault then changes again, its owner to bob, while the budget holds,
// and each broker reloads four times:
//
//   - With List's hold alone (the count at List's threshold), each broker's List answers its last
//     result, held, and its re-describe of a source that differs from the head still reads
//     1Password: the fresh Describe commits the owner's change once, and nothing after it.
//   - With List's and Describe's holds (Describe's cap spent as well), every answer is held, so each
//     source keeps the head's entry: no revision is written, and both brokers serve the head, tier
//     human under ada. Once the hold ends, the fresh view, owner bob, commits once.
//   - Under either hold no load listed the vault, so the full-validation observation stays where
//     B's first load left it. Once the hold ends, a fresh List validates the head again.
//   - A broker that starts on a database with no revision, during both holds, reads the vault
//     fresh (a store holds no last result before its first read) and commits revision 1.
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
				// A's rereads of the name, a peer's notification's and the miss path's, are held as
				// well, and change nothing either.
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

// TestAListThatReadTheVaultStandsOverAHeldDescribe: a broker serves the vault's ten items at
// revision 1, and then Describe's own cap is spent while List's allowance has room, so the reload's
// List reads the vault and every re-describe it makes is held. A held Describe is no evidence
// against the List that read the vault, so the List's entry stands:
//
//   - every_item_archived: every item under the prefix is archived, as in a mass revocation, so
//     the List finds none, and the load commits revision 2 serving none of the ten, with a
//     policy.changed row for each, and validates it.
//   - owner_changed: the first item's owner changes beside the nine others, and the load commits
//     the List's entry for it, owner bob.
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

// broker is one broker's policy, by the name its log lines give it.
type broker struct {
	name    string
	current *policy.Current
}

// loader is a policy bound to the rig's policy head over s, one replica's store, as cipherd binds
// its own: the 1Password store under testPrefix, its vault the key selection.
func (r *budgetRig) loader(s *onepassword.Store) policy.Loader {
	return policy.Loader{Revisions: r.st, Store: s, Configuration: policy.Configuration{StoreProvider: onepassword.Name, Prefix: testPrefix, KeySelection: testVault}}
}

// retag writes set into the first item's tags, a minute on.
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

// rounds runs n rounds, five minutes apart, of one reload of each broker in turn, logging what each
// then serves for name and what the database holds.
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

// serving requires each broker to serve name at tier under owner, at the committed head's revision.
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

// setCounts puts n requests in the window, describes of them Describe's, as one row of the
// current hour.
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

// revisionCounts is the policy revisions and the policy.changed rows the database holds.
func (r *budgetRig) revisionCounts(t *testing.T) (revisions, rows int) {
	t.Helper()
	if err := r.pool.QueryRow(context.Background(), `select (select count(*) from policy_revisions), (select count(*) from audit where kind='policy.changed')`).Scan(&revisions, &rows); err != nil {
		t.Fatal(err)
	}
	return revisions, rows
}

// validation is the committed head's revision, and the revision and time of its full-validation
// observation (policyrev.Head.ValidatedRevision and ValidatedAt).
func (r *budgetRig) validation(t *testing.T) (revision, validated int64, at time.Time) {
	t.Helper()
	head, err := store.ReadPolicyHead(context.Background(), r.pool)
	if err != nil {
		t.Fatal(err)
	}
	return head.Revision, head.ValidatedRevision, head.ValidatedAt
}
