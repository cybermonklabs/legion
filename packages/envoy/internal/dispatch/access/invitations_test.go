package access

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/privatebucket"
)

// invitationsSigningKey is the key the invitations' tests seal each refresh token under.
var invitationsSigningKey = auth.SingleSigningKey("signing-key")

// errInvitationsRead is the failure of an invitation read a row makes fail.
var errInvitationsRead = errors.New("the invitation read failed")

// invitations is the invited sign-in over the rig's database and bucket.
func (r *bucketRig) invitations() *Invitations {
	return NewInvitations(r.database.Pool, r.bucket, store.NewPgPeopleStore(r.database.Pool, invitationsSigningKey, nil))
}

// signInRow is the people row of email as one text, nothing when there is none, and the generation
// of email's sessions.
func signInRow(t *testing.T, q Querier, email string) string {
	t.Helper()
	var row string
	if err := q.QueryRow(context.Background(), `select coalesce((select concat_ws(' | ', member_kind, coalesce(sub, ''),
			coalesce(refresh_token, ''), coalesce(confirmed_at::text, ''), coalesce(signed_in_at::text, ''),
			invited_sign_in::text, coalesce(registered_at::text, '')) from people where email = $1), 'no row')
		|| ' | generation ' || coalesce((select generation::text from user_sessions where login = $1), 'none')`, email).Scan(&row); err != nil {
		t.Fatalf("read %s's row: %v", email, err)
	}
	return row
}

// TestInvitationsConfirmReadsAndWritesInOneTransaction: the check of an invited sign-in reads the
// invitation and writes what it found in one transaction, once the row still records the sign-in
// the check read. With an invitation standing it writes the new refresh token, confirmed at the
// transaction's own now(), which comes before the read, and confirms. With none it ends the sign-in
// there: the generation rises by one, the refresh token and the confirmation go, and it answers
// identity.ErrNotInvited. A read that fails changes nothing and answers an error that wraps
// identity.ErrInvitationsUnreadable and the read's own. A row whose signed_in_at, sub or
// invited_sign_in changed since the check read it is a miss: nothing is read or changed.
func TestInvitationsConfirmReadsAndWritesInOneTransaction(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'olga@example.com', 'private');
	`); err != nil {
		t.Fatalf("seed PRIV: %v", err)
	}
	people := store.NewPgPeopleStore(database.Pool, invitationsSigningKey, nil)
	sessions := store.NewPgSessionStore(database.Pool)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// signedIn is email listed on PRIV and signed in by that invitation under subject-1, with a
	// session, its confirmation two hours old: the membership the check reads.
	signedIn := func(t *testing.T, email string) auth.PersonMembership {
		t.Helper()
		exec(t, `insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', $1, '{"kind":"user","id":"olga@example.com"}')`, email)
		if err := NewInvitations(database.Pool, NoBucket(), people).SignIn(ctx, email, "subject-1", "refresh-1"); err != nil {
			t.Fatalf("sign %s in: %v", email, err)
		}
		if _, err := sessions.EnsureSession(ctx, email); err != nil {
			t.Fatal(err)
		}
		exec(t, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, email)
		membership, found, err := people.Membership(ctx, email)
		if err != nil || !found || !membership.InvitedSignIn {
			t.Fatalf("membership of %s: %#v found=%t err=%v, want an invited sign-in", email, membership, found, err)
		}
		return membership
	}
	// reading is invitations whose read of the invitation records the transaction it ran in (its
	// now()) and how often it ran, then reads as Invited reads, or fails with fail.
	type reading struct {
		*Invitations
		now   time.Time
		reads int
	}
	newReading := func(fail error) *reading {
		r := &reading{Invitations: NewInvitations(database.Pool, NoBucket(), people)}
		r.Invitations.invited = func(ctx context.Context, q Querier, email string) (bool, error) {
			r.reads++
			if err := q.QueryRow(ctx, `select now()`).Scan(&r.now); err != nil {
				return false, err
			}
			if fail != nil {
				return false, fail
			}
			return Invited(ctx, q, email)
		}
		return r
	}

	t.Run("an_invitation_stands", func(t *testing.T) {
		const email = "stands@outside.example"
		checked := signedIn(t, email)
		invitations := newReading(nil)
		confirmed, err := invitations.Confirm(ctx, email, checked, checked.Subject, "refresh-2")
		if err != nil || !confirmed {
			t.Fatalf("Confirm with an invitation standing = %t, %v; want true", confirmed, err)
		}
		if got, _, err := people.Membership(ctx, email); err != nil || got.RefreshToken != "refresh-2" || !got.Confirmed {
			t.Fatalf("after the confirmation: %#v (%v), want refresh-2 confirmed", got, err)
		}
		var confirmedAt time.Time
		if err := database.Pool.QueryRow(ctx, `select confirmed_at from people where email = $1`, email).Scan(&confirmedAt); err != nil {
			t.Fatal(err)
		}
		if invitations.reads != 1 || !confirmedAt.Equal(invitations.now) {
			t.Fatalf("confirmed at %v after %d reads, want the now() of the transaction that read the invitation once, %v", confirmedAt, invitations.reads, invitations.now)
		}
	})
	t.Run("none_stands", func(t *testing.T) {
		const email = "withdrawn@outside.example"
		checked := signedIn(t, email)
		generation, _, err := sessions.CurrentSessionGeneration(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, `delete from project_access where principal = $1`, email)
		confirmed, err := newReading(nil).Confirm(ctx, email, checked, checked.Subject, "refresh-2")
		if confirmed || !errors.Is(err, identity.ErrNotInvited) {
			t.Fatalf("Confirm with no invitation = %t, %v; want false and ErrNotInvited", confirmed, err)
		}
		if got, _, err := sessions.CurrentSessionGeneration(ctx, email); err != nil || got != generation+1 {
			t.Fatalf("after the end the generation is %d (%v), want %d", got, err, generation+1)
		}
		var token, confirmedAt *string
		if err := database.Pool.QueryRow(ctx, `select refresh_token, confirmed_at::text from people where email = $1`, email).Scan(&token, &confirmedAt); err != nil {
			t.Fatal(err)
		}
		if token != nil || confirmedAt != nil {
			t.Fatalf("after the end the row holds a refresh token (%t) or a confirmation (%t), want neither", token != nil, confirmedAt != nil)
		}
	})
	t.Run("the_read_fails", func(t *testing.T) {
		const email = "unread@outside.example"
		checked := signedIn(t, email)
		before := signInRow(t, database.Pool, email)
		confirmed, err := newReading(errInvitationsRead).Confirm(ctx, email, checked, checked.Subject, "refresh-2")
		if confirmed || !errors.Is(err, identity.ErrInvitationsUnreadable) || !errors.Is(err, errInvitationsRead) {
			t.Fatalf("Confirm with a failing read = %t, %v; want false and an error wrapping ErrInvitationsUnreadable and the read's", confirmed, err)
		}
		if after := signInRow(t, database.Pool, email); after != before {
			t.Fatalf("a failed read changed the row:\nbefore %s\nafter  %s", before, after)
		}
	})
	for _, row := range []struct{ name, change string }{
		{"a_changed_signed_in_at", `update people set signed_in_at = signed_in_at - interval '1 second' where email = $1`},
		{"a_changed_sub", `update people set sub = 'subject-2' where email = $1`},
		{"a_changed_invited_sign_in", `update people set invited_sign_in = false where email = $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			email := "stale-" + row.name[len("a_changed_"):] + "@outside.example"
			checked := signedIn(t, email)
			exec(t, row.change, email)
			before := signInRow(t, database.Pool, email)
			invitations := newReading(nil)
			confirmed, err := invitations.Confirm(ctx, email, checked, checked.Subject, "refresh-2")
			if err != nil || confirmed {
				t.Fatalf("Confirm of a sign-in the row no longer records = %t, %v; want false", confirmed, err)
			}
			if invitations.reads != 0 {
				t.Fatalf("Confirm of a sign-in the row no longer records read the invitation %d times, want none", invitations.reads)
			}
			if after := signInRow(t, database.Pool, email); after != before {
				t.Fatalf("a miss changed the row:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// TestInvitationsSignInReadsTheInvitationUnderTheRowLock: the callback's read admits an email an
// access list names, and the list drops it before the sign-in writes. The sign-in reads the
// invitation again under the email's row lock and refuses with identity.ErrNotInvited, changing
// nothing: no row for a new address, the kind, subject and sign-in of an existing one as they were,
// and nothing asked of the bucket.
func TestInvitationsSignInReadsTheInvitationUnderTheRowLock(t *testing.T) {
	r := startBucketHub(t).rig(t)
	r.reconcile()
	limited := r.hub.value(t, privatebucket.LimitedMembersKey)
	asked := r.connects.Load()
	invitations := r.invitations()
	for _, row := range []struct{ name, email string }{
		{"a_new_address", "nora@outside.example"},
		{"a_full_row", erin},
	} {
		t.Run(row.name, func(t *testing.T) {
			r.exec(`insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', '` + row.email + `', '{"kind":"user","id":"olga@example.com"}')`)
			invited, err := invitations.Invited(r.ctx, row.email)
			if err != nil || !invited {
				t.Fatalf("the callback's read of %s = %t, %v; want true", row.email, invited, err)
			}
			r.exec(`delete from project_access where principal = '` + row.email + `'`)
			tables, person := r.tables(), signInRow(t, r.database.Pool, row.email)
			if err := invitations.SignIn(r.ctx, row.email, "subject-nora", "refresh-nora"); !errors.Is(err, identity.ErrNotInvited) {
				t.Fatalf("SignIn of %s after the withdrawal = %v, want ErrNotInvited", row.email, err)
			}
			if got := r.tables(); got != tables {
				t.Fatalf("the refused sign-in changed the tables:\nbefore %s\nafter  %s", tables, got)
			}
			if got := signInRow(t, r.database.Pool, row.email); got != person {
				t.Fatalf("the refused sign-in changed %s's row:\nbefore %s\nafter  %s", row.email, person, got)
			}
			if got := r.connects.Load(); got != asked {
				t.Fatalf("the refused sign-in asked for the bus %d times, want none", got-asked)
			}
			if got := r.hub.value(t, privatebucket.LimitedMembersKey); !bytes.Equal(got, limited) {
				t.Fatalf("the refused sign-in changed limited-members from %s to %s", limited, got)
			}
		})
	}
	// The same sign-in with the invitation standing signs in, so the refusal above is the read's.
	r.exec(`insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'nora@outside.example', '{"kind":"user","id":"olga@example.com"}')`)
	if err := invitations.SignIn(r.ctx, "nora@outside.example", "subject-nora", "refresh-nora"); err != nil {
		t.Fatalf("SignIn with the invitation standing: %v", err)
	}
	var kind, sub string
	var invited bool
	if err := r.database.Pool.QueryRow(r.ctx, `select member_kind, coalesce(sub, ''), invited_sign_in from people where email = 'nora@outside.example'`).Scan(&kind, &sub, &invited); err != nil {
		t.Fatalf("read the invited sign-in's row: %v", err)
	}
	if kind != "restricted" || sub != "subject-nora" || !invited {
		t.Fatalf("the invited sign-in wrote kind %q, subject %q, invited %t; want restricted, subject-nora, true", kind, sub, invited)
	}
}
