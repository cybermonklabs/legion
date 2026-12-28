package policy_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// errReadAway is what a read answers that the database did not answer.
var errReadAway = errors.New("fixture: the database is away")

// The reads of the committed head that headReads tells apart.
const (
	readIdentity = "identity"
	readHead     = "head"
	readRows     = "rows"
	readRecord   = "record"
)

// headReads is the rig's real database as one process reads the committed head from it. Once a test
// arms it, the reads of the kind armed fail, from the one after the first `after` of them on.
type headReads struct {
	policy.Revisions
	db    store.PolicyQueryer
	kind  string
	after int
	// unusable puts a policy that does not compile among the rows that are read.
	unusable bool
	// leave, where it is set, ends the caller's context as the read armed fails.
	leave context.CancelFunc
}

func (h *headReads) arm(kind string, after int) { h.kind, h.after = kind, after }

func (h *headReads) away(kind string) bool {
	if kind != h.kind {
		return false
	}
	h.after--
	if h.after >= 0 {
		return false
	}
	if h.leave != nil {
		h.leave()
	}
	return true
}

func (h *headReads) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	if h.away(readIdentity) {
		return policyrev.Head{}, errReadAway
	}
	return h.Revisions.PolicyIdentity(ctx)
}

func (h *headReads) PolicyHead(ctx context.Context) (policyrev.Head, error) {
	if h.away(readHead) {
		return policyrev.Head{}, errReadAway
	}
	return h.Revisions.PolicyHead(ctx)
}

func (h *headReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows := strings.Contains(sql, "from cedar_policies")
	switch {
	case rows && h.away(readRows), strings.Contains(sql, "policy_conversions") && h.away(readRecord):
		return awayRow{}
	case rows && h.unusable:
		return unusableRows{h.db.QueryRow(ctx, sql, args...)}
	}
	return h.db.QueryRow(ctx, sql, args...)
}

type awayRow struct{}

func (awayRow) Scan(...any) error { return errReadAway }

type unusableRows struct{ pgx.Row }

func (r unusableRows) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return err
	}
	policies, ok := dest[2].(*[]policyrev.PolicyRow)
	if !ok {
		return errors.New("fixture: the third column of the policy rows is not the policies")
	}
	*policies = append(*policies, policyrev.PolicyRow{ID: "fixture/unusable", Effect: "permit", Text: "permit ("})
	return nil
}

// countedOtherwise gives the head a snapshot digest that this image does not make of what the head records,
// as one that an image counting a source otherwise wrote is. No adoption of the record then reaches the
// head, and a catch-up load does.
func countedOtherwise(t *testing.T, r *revisionRig) {
	t.Helper()
	if _, err := r.st.Pool.Exec(t.Context(), `update policy_revisions set snapshot_digest = 'sha256:counted-by-another-image' where revision = $1`, r.head().Revision); err != nil {
		t.Fatal(err)
	}
}

// behindTheHead is a process whose peer has just committed a revision that this process can reach by a
// catch-up load alone (countedOtherwise). It answers the process, the reads it makes of the head, and the
// rig.
func behindTheHead(t *testing.T) (*policy.Current, *headReads, *revisionRig) {
	t.Helper()
	r := newRevisionRig(t)
	file := generation(t, 1, "")
	loader := storeBrokerLoader(t, r, file)
	source, ok := loader.Policies.(*cedarsource.Source)
	if !ok {
		t.Fatalf("the rig's policy source is a %T; want the real one, whose own reads these tests fail", loader.Policies)
	}
	reads := &headReads{Revisions: loader.Revisions, db: r.st.Pool}
	loader.Revisions, source.DB = reads, reads
	behind, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the first load: %v", err)
	}
	peer := storeBroker(t, r, file)
	r.retag("KEY", policy.TagOwner, "bob@example.com")
	mustReread(t, peer, "KEY")
	if head := r.head().Revision; behind.Get().Head.Revision == head {
		t.Fatalf("the process publishes revision %d and so does the head; these tests rest on it being behind", head)
	}
	countedOtherwise(t, r)
	return behind, reads, r
}

// TestAHeadThatCannotBeReadIsNeverCalledStale: the policy for an operation that no fence holds is
// ErrHeadUnread alone where the database does not answer one of the reads that lead to it, whichever
// read that is: the first ones, or one that the catch-up load makes after they succeeded. ErrPolicyStale
// says that this process is behind, which such a read has not shown, and it sends an operator to the
// rollout and away from the database.
//
// Where the caller left meanwhile, the read that failed says nothing of the database either, and the answer
// is that end alone.
//
// Each row reads on once the database answers again, and must then be at the head: so the process was
// behind, and the read that failed was the one thing in its way.
//
// Control: testdata/mutants/policy-ended-caller-is-told-of-the-head.patch.
func TestAHeadThatCannotBeReadIsNeverCalledStale(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind string
		after      int
		leaves     bool
	}{
		{"the head's identity", readIdentity, 0, false},
		{"the head", readHead, 0, false},
		{"the rows to adopt", readRows, 0, false},
		{"the head again, by the catch-up load", readHead, 1, false},
		{"the rows, by the catch-up load", readRows, 1, false},
		{"the conversion's record, before the rows to adopt", readRecord, 0, false},
		// One reading of the record asks for its table and then for its names.
		{"the conversion's record, by the catch-up load", readRecord, 2, false},
		{"the head, as the caller leaves", readHead, 0, true},
		{"the conversion's record, as the caller leaves", readRecord, 0, true},
		{"the rows to adopt, as the caller leaves", readRows, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			behind, reads, r := behindTheHead(t)
			published := behind.Get()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			if row.leaves {
				reads.leave = leave
			}
			reads.arm(row.kind, row.after)
			set, err := behind.AtHeadRevision(ctx)
			switch {
			case row.leaves && (set != nil || !errors.Is(err, context.Canceled) || errors.Is(err, policy.ErrHeadUnread)):
				t.Fatalf("AtHeadRevision = a set: %t, %v; want no set, and the caller's own end alone", set != nil, err)
			case !row.leaves && (set != nil || !errors.Is(err, policy.ErrHeadUnread) || !errors.Is(err, errReadAway)):
				t.Fatalf("AtHeadRevision = a set: %t, %v; want no set, and ErrHeadUnread with the read's own error", set != nil, err)
			}
			if errors.Is(err, policy.ErrPolicyStale) {
				t.Errorf("AtHeadRevision = %v; it says that this process is behind, and no read showed that", err)
			}
			if behind.Get() != published {
				t.Error("the read that failed changed what this process publishes")
			}
			reads.arm("", 0)
			set, err = behind.AtHeadRevision(t.Context())
			if err != nil {
				t.Fatalf("AtHeadRevision once the database answers: %v", err)
			}
			if head := r.head().Revision; set.Head.Revision != head {
				t.Fatalf("AtHeadRevision once the database answers is at revision %d; want the head's, %d", set.Head.Revision, head)
			}
		})
	}
}

// TestRowsThisBuildCannotUseAreStale: the database answered, so what stops this process is the rows,
// and no wait for the database helps it.
func TestRowsThisBuildCannotUseAreStale(t *testing.T) {
	t.Parallel()
	behind, reads, _ := behindTheHead(t)
	reads.unusable = true
	set, err := behind.AtHeadRevision(t.Context())
	if set != nil || !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, policy.ErrHeadUnread) {
		t.Fatalf("AtHeadRevision over a row that does not compile = a set: %t, %v; want ErrPolicyStale and not ErrHeadUnread", set != nil, err)
	}
}

// pairedReads is the rig's real database as two callers read one head from it. Once armed, it gives
// the first of them no policy rows before both have read the head's identity. The first reads its rows
// under the writer lock, so the second then needs the very head the first adopts and has to wait for it.
type pairedReads struct {
	policy.Revisions
	db         store.PolicyQueryer
	armed      atomic.Bool
	identities atomic.Int32
	both       chan struct{}
}

func (p *pairedReads) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	head, err := p.Revisions.PolicyIdentity(ctx)
	if p.armed.Load() && p.identities.Add(1) == 2 {
		close(p.both)
	}
	return head, err
}

func (p *pairedReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if p.armed.Load() && strings.Contains(sql, "from cedar_policies") {
		select {
		case <-p.both:
		case <-ctx.Done():
		}
	}
	return p.db.QueryRow(ctx, sql, args...)
}

// TestASecondCallerTakesTheHeadTheFirstAdopted: two operations find the same policy change of another
// process at once. One adopts it from the policy store. The other has waited for it, and answers that
// same set: it does not go on to a catch-up load, which would list the secret store. The store is away
// here and nobody has validated the new head, so such a load could only refuse the second operation.
//
// Its control is the source mutant policy-second-caller-lists-the-store.
func TestASecondCallerTakesTheHeadTheFirstAdopted(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	loader := storeBrokerLoader(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
	source, ok := loader.Policies.(*cedarsource.Source)
	if !ok {
		t.Fatalf("the rig's policy source is a %T; want the real one, whose own reads this test holds", loader.Policies)
	}
	reads := &pairedReads{Revisions: loader.Revisions, db: r.st.Pool, both: make(chan struct{})}
	loader.Revisions, source.DB = reads, reads
	c, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the converting load: %v", err)
	}
	next := applyPut(t, r, policyrev.Rows{Policies: []policyrev.PolicyRow{{
		ID: "owner/" + convertedApp + "/use/" + convertedApp + "/2", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal in Person::"bob@example.com", action == Action::"use", resource == Profile::"` + convertedApp + `") when { context.decision == "automatic" };`,
	}}})
	if _, err := r.st.Pool.Exec(t.Context(), `update policy_head set validated_revision = null, validated_at = null where singleton`); err != nil {
		t.Fatal(err)
	}
	r.secrets.Fail("list", errReadAway)
	reads.armed.Store(true)
	type answer struct {
		set *policy.Set
		err error
	}
	answers := make(chan answer, 2)
	for range 2 {
		go func() {
			set, err := c.AtHeadRevision(t.Context())
			answers <- answer{set, err}
		}()
	}
	for range 2 {
		if got := <-answers; got.err != nil || got.set.Head.Revision != next.Revision {
			t.Errorf("one of the two answers a set: %t, %v; want both at revision %d", got.set != nil, got.err, next.Revision)
		}
	}
}

// TestAFencedCatchUpThatCannotReadTheHeadIsStale: an operation behind the fence goes on answering
// ErrPolicyStale for each load that failed, as the release before this one does, with the cause inside.
func TestAFencedCatchUpThatCannotReadTheHeadIsStale(t *testing.T) {
	t.Parallel()
	behind, reads, _ := behindTheHead(t)
	reads.arm(readHead, 0)
	err := behind.CatchUp(policy.OneCatchUp(t.Context()))
	if !errors.Is(err, policy.ErrPolicyStale) || !errors.Is(err, policy.ErrHeadUnread) || !errors.Is(err, errReadAway) {
		t.Fatalf("CatchUp with the database away = %v; want ErrPolicyStale with ErrHeadUnread and the read's own error inside", err)
	}
}

// TestALoadWhoseReadOfTheHeadFailedHoldsNoOperation: an owner's change moves the head past this process. The
// process's own load begins at that head, and the database does not answer the one read by which the load
// would take it. The secret store does not answer either. A call that needs the head, made once the database
// answers again, is at the head all the same: the load did not go on to the store with the revision before
// published, where nothing would have ended it.
//
// Control: testdata/mutants/policy-load-drops-a-failed-adoption.patch, under which each call waits until the
// test gives up.
func TestALoadWhoseReadOfTheHeadFailedHoldsNoOperation(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{readRows, readRecord} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
			loader := storeBrokerLoader(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
			source, ok := loader.Policies.(*cedarsource.Source)
			if !ok {
				t.Fatalf("the rig's policy source is a %T; want the real one, whose own reads this test fails", loader.Policies)
			}
			reads := &headReads{Revisions: loader.Revisions, db: r.st.Pool}
			held := &heldStore{Store: loader.Store, entered: make(chan struct{}, 1), release: make(chan struct{})}
			loader.Revisions, source.DB, loader.Store = reads, reads, held
			p, err := r.start(loader)
			if err != nil {
				t.Fatalf("the first load: %v", err)
			}
			removeUsePermits(t, r)
			held.hold.Store(true)
			reads.arm(kind, 0)
			ctx := testwait.Context(t)
			loaded := make(chan error, 1)
			go func() { loaded <- p.Refresh(ctx) }()
			select {
			case err := <-loaded:
				if !errors.Is(err, policy.ErrHeadUnread) || !errors.Is(err, errReadAway) {
					t.Errorf("the load = %v; want ErrHeadUnread with the read's own error", err)
				}
			case <-held.entered:
				t.Error("the load went on to list the store with the revision before the head published")
			case <-ctx.Done():
				t.Fatal("the load neither answered nor listed the store")
			}
			reads.arm("", 0)
			if _, err := p.AtHeadRevision(ctx); err != nil {
				t.Fatalf("a call once the database answers = %v; want it at the head", err)
			}
			requireAtHead(t, r, p)
		})
	}
}
