package enroll

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// endPersonActor and endPersonReason are what the tests' EndPerson writes on every row it ends.
const (
	endPersonActor  = "broker:entitlement-ended"
	endPersonReason = "no roster group lists the person any longer"
)

// mintDispatchSignIn mints person's Dispatch sign-in, a launcher credential that names person as
// its operator and carries the Dispatch scopes the person approved, as the device grant's approval
// commits it, and answers its id.
func mintDispatchSignIn(t *testing.T, svc *Service, person string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	key := newLoginKey(t)
	tx, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	id, err := svc.MintLauncherCredentialTx(ctx, tx, person, "dispatch", key.thumbprint, key.jwk, "", time.Now().Add(time.Hour), store.IssuerSubject{}, &[]string{})
	if err != nil {
		t.Fatalf("mint %s's Dispatch sign-in: %v", person, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

// liveRow answers whether the row id is live, as query reads it: one of the queries below.
func liveRow(t *testing.T, svc *Service, query string, id any) bool {
	t.Helper()
	var live bool
	if err := svc.Store.Pool.QueryRow(context.Background(), query, id).Scan(&live); err != nil {
		t.Fatalf("%s (%v): %v", query, id, err)
	}
	return live
}

const (
	credentialIsLive = `select revoked_at is null from launcher_credentials where id=$1`
	enrollmentIsLive = `select revoked_at is null or dormant_since is not null from enrollments where id=$1`
	grantIsLive      = `select revoked_at is null from grants where id=$1`
	signInIsLive     = `select revoked_at is null from person_signins where id=$1`
)

// TestEndPersonEndsEverythingThePersonHolds: once a person stops being entitled, EndPerson ends,
// each through the revoke that already ends it, every sign-in of theirs on a machine (the row and
// the launcher credential it holds), every live launcher credential whose operator is the person
// (a machine login, with the session it enrolled, that session's grant revoked and its pending
// request cancelled; and a Dispatch sign-in), and a pod enrollment whose operator is the person
// whose credential no longer names them, with its grant. Each row it writes names the actor.
// Another person's machine login, session and grant go on. A second call ends nothing, and so
// does a call for a person who holds nothing.
//
// The faults: EndPerson leaving out any of its three reads (the row of that kind stays live and
// the test names it); ending the person's enrollments by their credentials alone (the pod
// enrollment, whose credential names no operator, stays live).
func TestEndPersonEndsEverythingThePersonHolds(t *testing.T) {
	ctx := context.Background()
	r := newPersonPodRig(t, shippedPersonPodSchema)
	svc := r.svc

	if _, err := tradeSignIn(ctx, svc, adaPerson, store.IssuerSubject{Issuer: raceIssuer, Subject: "109-ada"}); err != nil {
		t.Fatalf("ada's sign-in trade: %v", err)
	}
	var signIn, signInCredential string
	if err := svc.Store.Pool.QueryRow(ctx, `select s.id::text, c.id::text from person_signins s
		join launcher_credentials c on c.key_thumbprint = s.thumbprint and c.revoked_at is null
		where s.person = $1`, adaPerson).Scan(&signIn, &signInCredential); err != nil {
		t.Fatalf("read ada's sign-in and its credential: %v", err)
	}
	box, boxGrant := adaBoxSessionWithGrant(t, r)
	boxRequest := insertPendingRequest(t, svc, box.ID)
	var boxCredential uuid.UUID
	if err := svc.Store.Pool.QueryRow(ctx, `select launcher_credential_id from enrollments where id=$1`, box.ID).Scan(&boxCredential); err != nil {
		t.Fatal(err)
	}
	dispatchSignIn := mintDispatchSignIn(t, svc, adaPerson)

	podLogin := personLogin(t, r, adaPodAccount, "pod-uid-ada", adaPerson)
	pod, err := r.enroll(t, podLogin, adaPodAccount, "pod-uid-ada")
	if err != nil || textOf(pod.Operator) != adaPerson {
		t.Fatalf("Create(ada's pod) = %+v, %v; want an enrollment whose operator is %s", pod, err, adaPerson)
	}
	podGrant := insertLiveGrant(t, svc, pod.ID)
	if podless := r.login(t, adaPodAccount, ""); podless.ID != podLogin.ID || podless.Operator != nil {
		t.Fatalf("the account's login from a token bound to no pod = credential %s, operator %s; want the pod login's row %s moved to no operator", podless.ID, textOf(podless.Operator), podLogin.ID)
	}

	graceBox := mintApprovedCredential(t, svc, gracePerson, nil, "grace-devbox")
	grace, err := svc.Create(ctx, graceBox, Enrollment{Kind: "session", RuntimeID: "grace-devbox", Thumbprint: "tp-grace-devbox"})
	if err != nil {
		t.Fatalf("Create(grace's session) = %v", err)
	}
	graceGrant := insertLiveGrant(t, svc, grace.ID)

	ended, err := svc.EndPerson(ctx, adaPerson, endPersonActor, endPersonReason)
	if err != nil {
		t.Fatalf("EndPerson(%s) = %v", adaPerson, err)
	}
	if want := (PersonEnded{SignIns: 1, Credentials: 2, Enrollments: 1}); ended != want {
		t.Errorf("EndPerson(%s) = %+v; want %+v: her sign-in, her machine login and Dispatch sign-in, and her pod's enrollment", adaPerson, ended, want)
	}
	for _, row := range []struct {
		what, query string
		id          any
	}{
		{"ada's sign-in", signInIsLive, signIn},
		{"the credential ada's sign-in holds", credentialIsLive, signInCredential},
		{"ada's machine login", credentialIsLive, boxCredential},
		{"the session ada's machine login enrolled", enrollmentIsLive, box.ID},
		{"that session's grant", grantIsLive, boxGrant},
		{"ada's Dispatch sign-in", credentialIsLive, dispatchSignIn},
		{"ada's pod enrollment", enrollmentIsLive, pod.ID},
		{"ada's pod's grant", grantIsLive, podGrant},
	} {
		if liveRow(t, svc, row.query, row.id) {
			t.Errorf("%s (%v) is live after EndPerson(%s); want it ended", row.what, row.id, adaPerson)
		}
	}
	if state, decidedBy, _, _ := requestState(t, svc, boxRequest); state != "cancelled" || decidedBy != endPersonActor {
		t.Errorf("the pending request of ada's session is %s, decided by %q; want cancelled by %s", state, decidedBy, endPersonActor)
	}
	for _, grant := range []uuid.UUID{boxGrant, podGrant} {
		var by string
		if err := svc.Store.Pool.QueryRow(ctx, `select coalesce(revoked_by,'') from grants where id=$1`, grant).Scan(&by); err != nil || by != endPersonActor {
			t.Errorf("grant %s was revoked by %q (%v); want %s", grant, by, err, endPersonActor)
		}
	}
	for _, row := range []struct {
		what, query string
		id          any
	}{
		{"grace's machine login", credentialIsLive, graceBox.ID},
		{"grace's session", enrollmentIsLive, grace.ID},
		{"grace's grant", grantIsLive, graceGrant},
	} {
		if !liveRow(t, svc, row.query, row.id) {
			t.Errorf("%s (%v) ended with EndPerson(%s); want it live", row.what, row.id, adaPerson)
		}
	}

	if again, err := svc.EndPerson(ctx, adaPerson, endPersonActor, endPersonReason); err != nil || again != (PersonEnded{}) {
		t.Errorf("a second EndPerson(%s) = %+v, %v; want nothing ended and no error", adaPerson, again, err)
	}
	if none, err := svc.EndPerson(ctx, "nobody@example.com", endPersonActor, endPersonReason); err != nil || none != (PersonEnded{}) {
		t.Errorf("EndPerson of a person who holds nothing = %+v, %v; want nothing ended and no error", none, err)
	}
}

// TestEndPersonEndsATradeThatCommitsWhileItWaits races EndPerson against a sign-in trade of the
// same person: the trade has written its sign-in and the launcher credential it holds in its own
// transaction, under the person's lock, and not yet committed when EndPerson starts. EndPerson
// waits for that lock, the trade commits, and EndPerson then ends what the trade wrote: no sign-in
// and no credential of the person is live once both have finished.
//
// Control: EndPerson taking no person lock reads before the trade commits, ends nothing, and the
// trade's sign-in and credential stay live; the test fails naming them.
func TestEndPersonEndsATradeThatCommitsWhileItWaits(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	const person = "racer@example.com"
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	jwk, err := (jose.JSONWebKey{Key: &key.PublicKey}).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	trade, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer trade.Rollback(ctx)
	subject := google.PersonSubject(person, raceMachine, thumbprint)
	if _, err := RecordPersonSignIn(ctx, trade, store.SignInTrade{
		Person: person, Thumbprint: thumbprint, MachineAccount: raceMachine, EndUnrecorded: true,
		Account: store.IssuerSubject{Issuer: raceIssuer, Subject: "109-racer"},
	}, subject); err != nil {
		t.Fatalf("the trade's sign-in: %v", err)
	}
	if _, err := svc.IssueTokenLoginTx(ctx, trade, TokenLogin{
		Subject: subject, Service: "example-fleet", Host: "example-project/example-zone-a/example-vm-7", Operator: person,
		TokenExpires: time.Now().Add(time.Hour), Thumbprint: thumbprint, JWK: jwk, Expires: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("the trade's credential: %v", err)
	}

	type result struct {
		ended PersonEnded
		err   error
	}
	done := make(chan result, 1)
	go func() {
		ended, err := svc.EndPerson(ctx, person, endPersonActor, endPersonReason)
		done <- result{ended, err}
	}()
	testwait.Until(t, "EndPerson waiting on the person's lock the open trade holds", func() (bool, bool) {
		var waiting int
		if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-done:
			t.Fatalf("EndPerson returned %+v, %v while the trade held the person's lock; want it to wait for the trade", r.ended, r.err)
		default:
		}
		return waiting > 0, waiting > 0
	})
	if err := trade.Commit(ctx); err != nil {
		t.Fatalf("commit the trade: %v", err)
	}
	r := <-done
	if r.err != nil || r.ended != (PersonEnded{SignIns: 1}) {
		t.Fatalf("EndPerson after the trade committed = %+v, %v; want the trade's sign-in ended, with the credential it holds", r.ended, r.err)
	}
	var signIns, credentials int
	if err := svc.Store.Pool.QueryRow(ctx, `select
		(select count(*) from person_signins where person = $1 and revoked_at is null),
		(select count(*) from launcher_credentials where operator = $1 and revoked_at is null)`, person).Scan(&signIns, &credentials); err != nil {
		t.Fatal(err)
	}
	if signIns != 0 || credentials != 0 {
		t.Fatalf("after both, %s holds %d live sign-ins and %d live credentials; want none", person, signIns, credentials)
	}
}

// TestPeopleHoldingListsEveryoneEndPersonWouldEnd: a person whose sign-in has minted no credential
// yet, one with a machine login and one with a Dispatch sign-in are each listed once, sorted, and
// none is listed once EndPerson has ended what they held.
//
// Control: PeopleHolding reading launcher credentials alone leaves out dave, whose recorded
// sign-in holds no credential, and the test fails naming the list.
func TestPeopleHoldingListsEveryoneEndPersonWouldEnd(t *testing.T) {
	ctx := context.Background()
	svc := newService(t)
	const dave = "dave@example.com"
	tx, err := svc.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := RecordPersonSignIn(ctx, tx, store.SignInTrade{
		Person: dave, Thumbprint: "dave-box-key-thumbprint-aaaaaaaaaaaaaaaaaaa", MachineAccount: raceMachine, EndUnrecorded: true,
		Account: store.IssuerSubject{Issuer: raceIssuer, Subject: "109-dave"},
	}, google.PersonSubject(dave, raceMachine, "dave-box-key-thumbprint-aaaaaaaaaaaaaaaaaaa")); err != nil {
		t.Fatalf("dave's sign-in: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	mintApprovedCredential(t, svc, gracePerson, nil, "grace-devbox")
	mintDispatchSignIn(t, svc, "carol@example.com")
	want := []string{"carol@example.com", dave, gracePerson}
	if got, err := svc.PeopleHolding(ctx); err != nil || !slices.Equal(got, want) {
		t.Fatalf("PeopleHolding = %v, %v; want %v, once each", got, err, want)
	}
	for _, person := range want {
		if _, err := svc.EndPerson(ctx, person, endPersonActor, endPersonReason); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := svc.PeopleHolding(ctx); err != nil || len(got) != 0 {
		t.Fatalf("PeopleHolding after every EndPerson = %v, %v; want nobody", got, err)
	}
}
