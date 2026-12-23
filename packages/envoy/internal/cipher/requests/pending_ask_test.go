// packages/envoy/internal/cipher/requests/pending_ask_test.go
//
// An ask beside a request of the same enrollment and session already waiting for its person, through
// profileFixture (profile_check_test.go). Create joins such an ask to that request or refuses it
// REQUEST_PENDING, and puts no new request to a person, so it makes no check mint at GitHub for
// it and spends none of the enrollment's checks; where that request is gone by the time the ask
// holds its locks, the ask is checked before it reaches a person. And an approval of that request
// landing while an identical ask is in flight leaves the person one request.
package requests_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// signedFor is the request object of an ask for name with lifetime seconds, or with no lifetime of
// its own for nil, signed with f's session key, ready for f.Create.
func (f *profileFixture) signedFor(t *testing.T, name string, lifetime *int) string {
	t.Helper()
	compact, err := record.Sign(f.key, checkAudience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}}, "read the App key", "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("sign the request object: %v", err)
	}
	return compact
}

// holdNames takes the advisory lock of each of names, in their order, on a transaction of its own,
// as a Create of f's enrollment takes them (lockPendingNames), and answers the transaction, whose
// rollback lets them go.
func (f *profileFixture) holdNames(t *testing.T, names ...string) pgx.Tx {
	t.Helper()
	tx, err := f.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	for _, name := range names {
		key, err := json.Marshal([]string{f.enrollmentID, name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended($1, 0))`, string(key)); err != nil {
			t.Fatal(err)
		}
	}
	return tx
}

// waitingOnNames is how many backends of f's database wait for an advisory lock.
func (f *profileFixture) waitingOnNames(t *testing.T) int {
	t.Helper()
	var waiting int
	if err := f.Store.Pool.QueryRow(t.Context(), `select count(*) from pg_locks
		where locktype = 'advisory' and not granted and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting
}

// created is one Create's answer, from a goroutine.
type created struct {
	request requests.Request
	err     error
}

// TestAnAskARequestPendingRefusesMintsNothingAndSpendsNoCheck: while APP_KEY's request waits for
// its person, 21 asks for APP_KEY with another lifetime, as a session reruns one that must not
// block, are each refused REQUEST_PENDING with no check mint at GitHub, since none of them puts a
// request to a person. The enrollment's checks, five at once, are all still there: an ask for
// OTHER_APP_KEY, which nothing blocks, is checked with its one mint before its person is asked.
func TestAnAskARequestPendingRefusesMintsNothingAndSpendsNoCheck(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, nil)
	first, err := f.create(t, "APP_KEY")
	if err != nil || first.State != "pending" {
		t.Fatalf("Create(APP_KEY) = %+v, %v; want it pending on its approver", first, err)
	}
	mark := len(f.stand.tokenRequests())
	for run := 1; run <= 21; run++ {
		refused, err := f.Create(t.Context(), fixturePrincipal(t, f.Machine, f.enrollmentID), f.signedFor(t, "APP_KEY", new(1200)), "")
		if !errors.Is(err, requests.ErrRequestPending) || refused.ID != "" {
			t.Fatalf("ask %d for APP_KEY of 1200s beside request %s = %+v, %v; want ErrRequestPending", run, first.ID, refused, err)
		}
	}
	if made := len(f.stand.tokenRequests()) - mark; made != 0 {
		t.Fatalf("GitHub was asked for %d tokens over 21 refused asks; want none", made)
	}
	other, err := f.create(t, "OTHER_APP_KEY")
	if err != nil || other.State != "pending" {
		t.Fatalf("Create(OTHER_APP_KEY) = %+v, %v; want it pending on its approver", other, err)
	}
	if made := len(f.stand.tokenRequests()) - mark; made != 1 {
		t.Fatalf("GitHub was asked for %d tokens in all; want one, OTHER_APP_KEY's check, which the refused asks left the enrollment's checks for", made)
	}
}

// TestAnAskWhoseBlockerEndsBeforeItsLocksIsCheckedBeforeAPersonIsAsked: an ask for APP_KEY with
// another lifetime finds APP_KEY's request pending, so it skips the check, and then waits on the
// name's lock, which the test holds as another Create of the enrollment would. The pending request
// is cancelled meanwhile, so once the ask holds its locks it has nothing to join or refuse over
// and would go to a person: it starts again with the check, makes its one mint at GitHub, and
// writes its own request pending.
func TestAnAskWhoseBlockerEndsBeforeItsLocksIsCheckedBeforeAPersonIsAsked(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, nil)
	first, err := f.create(t, "APP_KEY")
	if err != nil || first.State != "pending" {
		t.Fatalf("Create(APP_KEY) = %+v, %v; want it pending on its approver", first, err)
	}
	mark := len(f.stand.tokenRequests())
	hold := f.holdNames(t, "APP_KEY")
	signed := f.signedFor(t, "APP_KEY", new(3600))
	principal := fixturePrincipal(t, f.Machine, f.enrollmentID)
	done := make(chan created, 1)
	go func() {
		request, err := f.Create(context.Background(), principal, signed, "")
		done <- created{request, err}
	}()
	testwait.Until(t, "the ask to wait on APP_KEY's lock", func() (int, bool) {
		waiting := f.waitingOnNames(t)
		return waiting, waiting == 1
	})
	if made := len(f.stand.tokenRequests()) - mark; made != 0 {
		t.Fatalf("GitHub was asked for %d tokens before the ask took its locks; want none, A's request blocking it", made)
	}
	if err := f.Cancel(t.Context(), first.ID, f.enrollmentID, nil); err != nil {
		t.Fatalf("cancel request %s: %v", first.ID, err)
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.request.State != "pending" || got.request.ID == first.ID || got.request.RecordID == nil {
		t.Fatalf("the ask = %+v, %v; want a request of its own pending on its approver", got.request, got.err)
	}
	if made := len(f.stand.tokenRequests()) - mark; made != 1 {
		t.Fatalf("GitHub was asked for %d tokens for the ask; want one, its check before its person is asked", made)
	}
}

// TestAnApprovalWaitsForTheNamesLockOfItsRequest: while another Create of the enrollment holds
// the lock of APP_KEY's name (the test holds it as one would), the person's approval of APP_KEY's
// request waits for that lock and commits nothing; once the lock is let go, it commits. An
// approval that took no such lock would commit at once.
func TestAnApprovalWaitsForTheNamesLockOfItsRequest(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, nil)
	first, err := f.create(t, "APP_KEY")
	if err != nil || first.State != "pending" || first.RecordID == nil {
		t.Fatalf("Create(APP_KEY) = %+v, %v; want it pending on its approver", first, err)
	}
	hold := f.holdNames(t, "APP_KEY")
	decided := make(chan error, 1)
	go func() {
		_, err := f.ApplyDecision(context.Background(), *first.RecordID, true, checkOperator)
		decided <- err
	}()
	waited := testwait.Until(t, "the approval to wait on APP_KEY's lock, or to end", func() (bool, bool) {
		if len(decided) == 1 {
			return false, true
		}
		return true, f.waitingOnNames(t) == 1
	})
	if !waited {
		t.Fatalf("the approval ended (%v) while another Create held APP_KEY's lock; want it to wait for that lock", <-decided)
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-decided; err != nil {
		t.Fatalf("the approval: %v", err)
	}
	if again, err := f.create(t, "APP_KEY"); err != nil || again.ID != first.ID || again.GrantID == nil {
		t.Fatalf("the same ask once the approval committed = %+v, %v; want request %s's grant", again, err, first.ID)
	}
}

// TestAnIdenticalAskGetsTheGrantAnApprovalMadeBeforeItsLocks: while another Create of the
// enrollment holds the lock of PLAIN_KEY's name, the person's approval of PLAIN_KEY's request
// queues for that lock, and then an identical ask, whose look for a live grant has found none,
// queues behind it. Once the lock is let go the approval commits first, so the ask takes its
// locks with PLAIN_KEY's request granted and no request left pending to join. It looks for a live
// grant again under its locks and gets that grant: the person holds one request, and the ask's
// session runs on its grant. An ask that did not look again would write a second request for the
// person. PLAIN_KEY names no GitHub profile, so no profile check runs and no start again after a
// skipped check stands in for that look.
func TestAnIdenticalAskGetsTheGrantAnApprovalMadeBeforeItsLocks(t *testing.T) {
	t.Parallel()
	f := newProfileFixture(t, map[string]int64{standInOwner: 7}, nil)
	first, err := f.create(t, "PLAIN_KEY")
	if err != nil || first.State != "pending" || first.RecordID == nil {
		t.Fatalf("Create(PLAIN_KEY) = %+v, %v; want it pending on its approver", first, err)
	}
	hold := f.holdNames(t, "PLAIN_KEY")
	decided := make(chan error, 1)
	go func() {
		_, err := f.ApplyDecision(context.Background(), *first.RecordID, true, checkOperator)
		decided <- err
	}()
	testwait.Until(t, "the approval to wait on PLAIN_KEY's lock", func() (int, bool) {
		waiting := f.waitingOnNames(t)
		return waiting, waiting == 1
	})
	signed := f.signedFor(t, "PLAIN_KEY", nil)
	principal := fixturePrincipal(t, f.Machine, f.enrollmentID)
	asked := make(chan created, 1)
	go func() {
		request, err := f.Create(context.Background(), principal, signed, "")
		asked <- created{request, err}
	}()
	testwait.Until(t, "the identical ask to wait on PLAIN_KEY's lock behind the approval", func() (int, bool) {
		waiting := f.waitingOnNames(t)
		return waiting, waiting == 2
	})
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-decided; err != nil {
		t.Fatalf("the approval: %v", err)
	}
	got := <-asked
	if got.err != nil || got.request.ID != first.ID || got.request.GrantID == nil {
		t.Fatalf("the identical ask = %+v, %v; want request %s's grant, made before the ask took its locks", got.request, got.err, first.ID)
	}
	if rows, grants, _ := heldRows(t, f.Machine); rows != 1 || grants != 1 {
		t.Fatalf("the broker holds %d requests and %d grants; want the one request and its grant", rows, grants)
	}
}
