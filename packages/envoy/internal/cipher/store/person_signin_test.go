package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

const (
	signInPerson   = "ada@example.com"
	signInOther    = "grace@example.com"
	signInBoxOne   = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	signInBoxTwo   = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	signInBoxThree = "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
	signInMachine  = "example-fleet@example-project.iam.gserviceaccount.com"
	signInOtherVM  = "example-pool@example-project.iam.gserviceaccount.com"
)

const signInIssuer = "https://accounts.google.com"

func accountOf(person string) store.IssuerSubject {
	return store.IssuerSubject{Issuer: signInIssuer, Subject: "109" + person}
}

func record(t *testing.T, st *store.Store, person, thumbprint, machine string) error {
	t.Helper()
	return recordAs(t, st, person, thumbprint, machine, accountOf(person))
}

func recordAs(t *testing.T, st *store.Store, person, thumbprint, machine string, account store.IssuerSubject) error {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := store.RecordPersonSignIn(ctx, tx, store.SignInTrade{
		Person: person, Thumbprint: thumbprint, MachineAccount: machine, Account: account, EndUnrecorded: true,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return nil
}

func TestAPersonsFirstTradeRecordsTheSignInAndEachLaterOneUsesIt(t *testing.T) {
	st := storetest.Open(t)
	if err := record(t, st, signInPerson, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("the first trade of a box key: %v", err)
	}
	first := onlySignIn(t, st, signInPerson)
	if first.Person != signInPerson || first.Thumbprint != signInBoxOne || first.MachineAccount != signInMachine {
		t.Fatalf("the recorded sign-in = %+v, want %s on %s with %s", first, signInPerson, signInMachine, signInBoxOne)
	}
	if !first.LastUsedAt.Equal(first.CreatedAt) {
		t.Errorf("a sign-in just made was last used at %v and made at %v, want the two alike", first.LastUsedAt, first.CreatedAt)
	}
	if err := record(t, st, signInPerson, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("the second trade of the same box key: %v", err)
	}
	again := onlySignIn(t, st, signInPerson)
	if again.ID != first.ID || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Fatalf("the second trade made the sign-in %+v, want the one %+v it already had", again, first)
	}
	if !again.LastUsedAt.After(first.LastUsedAt) {
		t.Errorf("the second trade left last_used_at at %v, want it moved past %v", again.LastUsedAt, first.LastUsedAt)
	}
}

func TestAPersonSigningInOnASecondBoxGetsASignInOfItsOwn(t *testing.T) {
	st := storetest.Open(t)
	for _, c := range []struct{ person, thumbprint, machine string }{
		{signInPerson, signInBoxOne, signInMachine},
		{signInPerson, signInBoxTwo, signInOtherVM},
		{signInOther, signInBoxThree, signInMachine},
	} {
		if err := record(t, st, c.person, c.thumbprint, c.machine); err != nil {
			t.Fatalf("record(%s, %s): %v", c.person, c.machine, err)
		}
	}
	mine, err := st.PersonSignIns(context.Background(), signInPerson)
	if err != nil {
		t.Fatalf("PersonSignIns: %v", err)
	}
	if len(mine) != 2 {
		t.Fatalf("PersonSignIns(%s) = %+v, want the two boxes they signed in on and no one else's", signInPerson, mine)
	}
	for _, in := range mine {
		if in.Person != signInPerson {
			t.Errorf("the list carries %s's sign-in %+v", in.Person, in)
		}
	}
	if !mine[0].CreatedAt.After(mine[1].CreatedAt) && mine[0].Thumbprint != signInBoxTwo {
		t.Errorf("PersonSignIns answered %+v, want the newest sign-in first", mine)
	}
}

func TestARevokedSignInIsRefusedForeverAndLeavesTheOthersWorking(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for _, thumbprint := range []string{signInBoxOne, signInBoxTwo} {
		if err := record(t, st, signInPerson, thumbprint, signInMachine); err != nil {
			t.Fatalf("record(%s): %v", thumbprint, err)
		}
	}
	revoked := signInFor(t, st, signInPerson, signInBoxOne)
	if _, err := revokeSignIn(t, st, revoked.ID, signInPerson); err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}
	for i := range 2 {
		if err := record(t, st, signInPerson, signInBoxOne, signInMachine); !errors.Is(err, store.ErrSignInRevoked) {
			t.Fatalf("trade %d of the revoked box key = %v, want %v", i, err, store.ErrSignInRevoked)
		}
	}
	if err := record(t, st, signInPerson, signInBoxTwo, signInMachine); err != nil {
		t.Fatalf("the person's other box = %v, want it still trading: revoking one sign-in ends one", err)
	}
	live, err := st.PersonSignIns(ctx, signInPerson)
	if err != nil {
		t.Fatalf("PersonSignIns: %v", err)
	}
	if len(live) != 1 || live[0].Thumbprint != signInBoxTwo {
		t.Fatalf("PersonSignIns after the revoke = %+v, want the one box key that is left", live)
	}
}

func TestASignInsBoxKeyPresentedFromAnotherMachineIsRefused(t *testing.T) {
	st := storetest.Open(t)
	if err := record(t, st, signInPerson, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("the first trade: %v", err)
	}
	made := onlySignIn(t, st, signInPerson)
	if err := record(t, st, signInPerson, signInBoxOne, signInOtherVM); !errors.Is(err, store.ErrSignInMachineChanged) {
		t.Fatalf("the same box key from %s = %v, want %v", signInOtherVM, err, store.ErrSignInMachineChanged)
	}
	kept := onlySignIn(t, st, signInPerson)
	if kept.ID != made.ID || kept.MachineAccount != signInMachine {
		t.Fatalf("the sign-in is now %+v, want the one row it was, still on %s", kept, signInMachine)
	}
	if err := record(t, st, signInPerson, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("the machine the sign-in was made on trades again: %v, want it still working", err)
	}
	revoked := signInFor(t, st, signInPerson, signInBoxOne)
	if _, err := revokeSignIn(t, st, revoked.ID, signInPerson); err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}
	if err := record(t, st, signInPerson, signInBoxOne, signInOtherVM); !errors.Is(err, store.ErrSignInRevoked) {
		t.Fatalf("a revoked sign-in's key from another machine = %v, want %v", err, store.ErrSignInRevoked)
	}
}

func TestRevokingASignInEndsTheTokensMintedUnderIt(t *testing.T) {
	st := storetest.Open(t)
	for _, c := range []struct{ person, thumbprint string }{
		{signInPerson, signInBoxOne},
		{signInPerson, signInBoxTwo},
		{signInOther, signInBoxOne},
	} {
		if err := record(t, st, c.person, c.thumbprint, signInMachine); err != nil {
			t.Fatalf("record(%s, %s): %v", c.person, c.thumbprint, err)
		}
	}
	for _, c := range []struct{ signature, person, thumbprint string }{
		{"token-revoked-1", signInPerson, signInBoxOne},
		{"token-revoked-2", signInPerson, signInBoxOne},
		{"token-other-box", signInPerson, signInBoxTwo},
		{"token-other-person", signInOther, signInBoxOne},
	} {
		storeAccessToken(t, st, c.signature, c.person, c.thumbprint)
	}
	target := signInFor(t, st, signInPerson, signInBoxOne)
	revoked, err := revokeSignIn(t, st, target.ID, signInPerson)
	if err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}
	if revoked.Thumbprint != signInBoxOne || !revoked.Ended {
		t.Fatalf("the revoke answered %+v, want the box key %q ended: it is what names the launcher credential the sign-in held", revoked, signInBoxOne)
	}
	if revoked.Tokens != 2 {
		t.Fatalf("the revoke ended %d tokens, want the 2 minted on that box under that person", revoked.Tokens)
	}
	for signature, want := range map[string]bool{
		"token-revoked-1":    false,
		"token-revoked-2":    false,
		"token-other-box":    true,
		"token-other-person": true,
	} {
		if got := tokenActive(t, st, signature); got != want {
			t.Errorf("%s is active=%t after the revoke, want %t", signature, got, want)
		}
	}
	if again, err := revokeSignIn(t, st, target.ID, signInPerson); err != nil || again != (store.SignInRevoked{Thumbprint: signInBoxOne}) {
		t.Fatalf("revoking it again = %+v, %v; want the box key %q, nothing ended and no error", again, err, signInBoxOne)
	}
}

func TestATradeUnderARowRecordingNoAccountEndsItAndRecordsItsOwn(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	var before string
	if err := st.Pool.QueryRow(ctx, `insert into person_signins (person, thumbprint, machine_account) values ($1, $2, $3) returning id::text`,
		signInPerson, signInBoxOne, signInMachine).Scan(&before); err != nil {
		t.Fatalf("a sign-in from before migration 0047: %v", err)
	}
	if err := record(t, st, signInPerson, signInBoxTwo, signInMachine); err != nil {
		t.Fatalf("record(%s, %s): %v", signInPerson, signInBoxTwo, err)
	}
	if err := record(t, st, signInOther, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("record(%s, %s): %v", signInOther, signInBoxOne, err)
	}
	for _, c := range []struct{ signature, person, thumbprint string }{
		{"token-before-the-account", signInPerson, signInBoxOne},
		{"token-other-box", signInPerson, signInBoxTwo},
		{"token-other-person", signInOther, signInBoxOne},
	} {
		storeAccessToken(t, st, c.signature, c.person, c.thumbprint)
	}
	newcomer := store.IssuerSubject{Issuer: signInIssuer, Subject: "109another-account"}
	trade := func() bool {
		t.Helper()
		tx, err := st.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		state, err := store.RecordPersonSignIn(ctx, tx, store.SignInTrade{
			Person: signInPerson, Thumbprint: signInBoxOne, MachineAccount: signInMachine, Account: newcomer, EndUnrecorded: true,
		})
		if err != nil {
			t.Fatalf("the trade under the row: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return state.Ended
	}
	if !trade() {
		t.Error("the trade under a row recording no account answered that it ended none")
	}
	var rows int
	var id, subject string
	if err := st.Pool.QueryRow(ctx, `select count(*) over (), id::text, coalesce(subject, '') from person_signins
		where person = $1 and thumbprint = $2`, signInPerson, signInBoxOne).Scan(&rows, &id, &subject); err != nil {
		t.Fatalf("read the key's rows: %v", err)
	}
	if rows != 1 || id == before || subject != newcomer.Subject {
		t.Errorf("after the trade the key holds %d row(s), id %s (the old row's was %s), recording %q; want one new row recording %s",
			rows, id, before, subject, newcomer.Subject)
	}
	for signature, want := range map[string]bool{
		"token-before-the-account": false,
		"token-other-box":          true,
		"token-other-person":       true,
	} {
		if got := tokenActive(t, st, signature); got != want {
			t.Errorf("%s is active=%t after a trade ended %s's row on %s, which recorded no account; want %t", signature, got, signInPerson, signInBoxOne, want)
		}
	}
	storeAccessToken(t, st, "token-after-the-account", signInPerson, signInBoxOne)
	if trade() {
		t.Error("a later trade of the account the row records answered that it ended a sign-in")
	}
	if !tokenActive(t, st, "token-after-the-account") {
		t.Error("a later trade of the account the row records ended a token minted under it, want it left alone")
	}
}

func TestASignInRevokeCountsTheReadTokensItEnds(t *testing.T) {
	st := storetest.Open(t)
	for _, box := range []string{signInBoxOne, signInBoxTwo} {
		if err := record(t, st, signInPerson, box, signInMachine); err != nil {
			t.Fatalf("record(%s, %s): %v", signInPerson, box, err)
		}
	}
	held, other := storeCredential(t, st, signInBoxOne), storeCredential(t, st, signInBoxTwo)
	storeAccessToken(t, st, "token-on-the-box", signInPerson, signInBoxOne)
	for _, c := range []struct{ signature, credential, expires string }{
		{"narrowed-1", held, "15 minutes"},
		{"narrowed-2", held, "15 minutes"},
		{"narrowed-other-box", other, "15 minutes"},
		{"narrowed-expired", held, "-1 second"},
	} {
		storeNarrowedToken(t, st, c.signature, signInPerson, c.credential, c.expires)
	}
	target := signInFor(t, st, signInPerson, signInBoxOne)
	revoked, err := revokeSignIn(t, st, target.ID, signInPerson)
	if err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}
	if revoked.Thumbprint != signInBoxOne {
		t.Fatalf("the revoke answered the box key %q, want %q", revoked.Thumbprint, signInBoxOne)
	}
	if revoked.Tokens != 3 {
		t.Fatalf("the revoke answered tokens_ended %d, want 3: the access token minted on that box and the two live read tokens that end with its credential", revoked.Tokens)
	}
}

func TestRevokingASignInThatIsNotThePersonsIsAnUnknownId(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	if err := record(t, st, signInOther, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("record: %v", err)
	}
	theirs := signInFor(t, st, signInOther, signInBoxOne)
	for _, id := range []string{theirs.ID, "00000000-0000-4000-8000-000000000000"} {
		if revoked, err := revokeSignIn(t, st, id, signInPerson); !errors.Is(err, store.ErrNoSignIn) || revoked != (store.SignInRevoked{}) {
			t.Errorf("RevokePersonSignInTx(%s as %s) = %+v, %v; want nothing and %v", id, signInPerson, revoked, err, store.ErrNoSignIn)
		}
	}
	if live, err := st.PersonSignIns(ctx, signInOther); err != nil || len(live) != 1 {
		t.Fatalf("the other person's sign-in = %+v, %v; want it untouched", live, err)
	}
}

func TestPersonSignInsRefusesAValueOutsideItsVocabulary(t *testing.T) {
	st := storetest.Open(t)
	if err := record(t, st, signInPerson, signInBoxOne, "Example-Fleet@example-project.iam.gserviceaccount.com"); err != nil {
		t.Fatalf("an account in capitals: %v, want it written in lowercase", err)
	}
	in := onlySignIn(t, st, signInPerson)
	if in.Person != signInPerson || in.MachineAccount != signInMachine {
		t.Fatalf("the recorded sign-in = %+v, want the login as written and the lowercase account", in)
	}
	for _, c := range []struct{ name, person, thumbprint, machine string }{
		{name: "a login in capitals", person: "Grace@Example.com", thumbprint: signInBoxTwo, machine: signInMachine},
		{name: "a blank person", person: "", thumbprint: signInBoxTwo, machine: signInMachine},
		{name: "a thumbprint that is too short", person: signInOther, thumbprint: "AAAA", machine: signInMachine},
		{name: "a thumbprint carrying a character base64url has not", person: signInOther, thumbprint: signInBoxTwo[:42] + "=", machine: signInMachine},
		{name: "a thumbprint that is a provider's own sentence", person: signInOther, thumbprint: "the key ada@example.com signed with", machine: signInMachine},
		{name: "a blank machine account", person: signInOther, thumbprint: signInBoxTwo, machine: ""},
	} {
		if err := record(t, st, c.person, c.thumbprint, c.machine); err == nil {
			t.Errorf("record(%s) was accepted, want Postgres to refuse it", c.name)
		}
	}
}

func revokeSignIn(t *testing.T, st *store.Store, id, person string) (store.SignInRevoked, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	revoked, err := store.RevokePersonSignInTx(ctx, tx, id, person)
	if err != nil {
		return revoked, err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return revoked, nil
}

func onlySignIn(t *testing.T, st *store.Store, person string) store.PersonSignIn {
	t.Helper()
	live, err := st.PersonSignIns(context.Background(), person)
	if err != nil {
		t.Fatalf("PersonSignIns: %v", err)
	}
	if len(live) != 1 {
		t.Fatalf("PersonSignIns(%s) = %+v, want exactly one", person, live)
	}
	return live[0]
}

func signInFor(t *testing.T, st *store.Store, person, thumbprint string) store.PersonSignIn {
	t.Helper()
	live, err := st.PersonSignIns(context.Background(), person)
	if err != nil {
		t.Fatalf("PersonSignIns: %v", err)
	}
	for _, in := range live {
		if in.Thumbprint == thumbprint {
			return in
		}
	}
	t.Fatalf("PersonSignIns(%s) = %+v, which holds no sign-in on %s", person, live, thumbprint)
	return store.PersonSignIn{}
}

func storeAccessToken(t *testing.T, st *store.Store, signature, person, thumbprint string) {
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"client_id": "dispatch-token-exchange",
		"session": map[string]any{
			"extra":          map[string]any{"person": person, "session": "example-session"},
			"jwk_thumbprint": thumbprint,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Pool.Exec(context.Background(), `insert into oauth_access_tokens (signature, request_id, request, expires_at)
		values ($1, $2, $3, now() + interval '15 minutes')`, signature, signature, request)
	if err != nil {
		t.Fatalf("store the access token %s: %v", signature, err)
	}
}

func tokenActive(t *testing.T, st *store.Store, signature string) bool {
	t.Helper()
	var active bool
	err := st.Pool.QueryRow(context.Background(), `select active from oauth_access_tokens where signature = $1`, signature).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the access token %s is gone, want it still stored and only deactivated", signature)
	}
	if err != nil {
		t.Fatalf("read the access token %s: %v", signature, err)
	}
	return active
}

func storeCredential(t *testing.T, st *store.Store, thumbprint string) string {
	t.Helper()
	var id string
	err := st.Pool.QueryRow(context.Background(), `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(), $1, 'example-host', $2, '{}', now() + interval '30 days') returning id::text`, signInPerson, thumbprint).Scan(&id)
	if err != nil {
		t.Fatalf("store the launcher credential on %s: %v", thumbprint, err)
	}
	return id
}

func storeNarrowedToken(t *testing.T, st *store.Store, signature, person, credential, expires string) {
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"client_id": "dispatch-token-exchange",
		"session": map[string]any{
			"extra":          map[string]any{"person": person, "session": "example-session", "project_scope": "read-person"},
			"jwk_thumbprint": signInBoxThree,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Pool.Exec(context.Background(), `insert into oauth_narrowed_access_tokens (signature, request_id, credential_id, request, expires_at, jwk_thumbprint)
		values ($1, $1, $2, $3, now() + $4::interval, $5)`, signature, credential, request, expires, signInBoxThree)
	if err != nil {
		t.Fatalf("store the narrowed token %s: %v", signature, err)
	}
}

func TestMigrationTwentyFiveHoldsOneSignInPerPersonAndBoxKey(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	insert := func() error {
		_, err := st.Pool.Exec(ctx, `insert into person_signins (person, thumbprint, machine_account)
			values ($1, $2, $3)`, signInPerson, signInBoxOne, signInMachine)
		return err
	}
	if err := insert(); err != nil {
		t.Fatalf("the first sign-in: %v", err)
	}
	if err := insert(); err == nil {
		t.Fatal("a second sign-in of one person and one box key was accepted, want the unique index to refuse it")
	}
	if _, err := st.Pool.Exec(ctx, `update person_signins set revoked_at = now() where person = $1`, signInPerson); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := insert(); err == nil {
		t.Fatal("a sign-in beside a revoked one of the same pair was accepted, want the revoked row to keep the pair's slot")
	}
	var rows int
	if err := st.Pool.QueryRow(ctx, `select count(*) from person_signins`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("the table holds %d rows, want the one revoked row and no other", rows)
	}
	if _, err := st.Pool.Exec(ctx, `update person_signins set revoked_at = created_at - interval '1 hour' where revoked_at is not null`); err == nil {
		t.Error("a revoke dated before its sign-in was accepted, want Postgres to refuse it")
	}
}

func TestATradeRacingTheRevokeThatCommitsFirstIsRefused(t *testing.T) {
	st := storetest.Open(t, "pool_max_conns=6")
	ctx := context.Background()
	if err := record(t, st, signInPerson, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("the first trade: %v", err)
	}
	signIn := signInFor(t, st, signInPerson, signInBoxOne)

	revoking, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the revoke: %v", err)
	}
	defer revoking.Rollback(ctx)
	if _, err := store.RevokePersonSignInTx(ctx, revoking, signIn.ID, signInPerson); err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}

	traded := make(chan error, 1)
	go func() {
		trading, err := st.Pool.Begin(ctx)
		if err != nil {
			traded <- err
			return
		}
		defer trading.Rollback(ctx)
		if _, err := store.RecordPersonSignIn(ctx, trading, store.SignInTrade{
			Person: signInPerson, Thumbprint: signInBoxOne, MachineAccount: signInMachine, Account: accountOf(signInPerson), EndUnrecorded: true,
		}); err != nil {
			traded <- err
			return
		}
		traded <- trading.Commit(ctx)
	}()

	storetest.AwaitLockWaiters(t, st.Pool, revoking, 1)
	if err := revoking.Commit(ctx); err != nil {
		t.Fatalf("commit the revoke: %v", err)
	}
	if err := <-traded; !errors.Is(err, store.ErrSignInRevoked) {
		t.Fatalf("the trade racing the revoke = %v, want %v", err, store.ErrSignInRevoked)
	}

	var live, all int
	if err := st.Pool.QueryRow(ctx, `select count(*) filter (where revoked_at is null), count(*)
		from person_signins where person = $1 and thumbprint = $2`, signInPerson, signInBoxOne).Scan(&live, &all); err != nil {
		t.Fatal(err)
	}
	if live != 0 || all != 1 {
		t.Fatalf("the pair holds %d live of %d rows, want the one revoked row and nothing live", live, all)
	}
}

func TestTheDatabaseHoldsASignInsApproveToItsOwnDecision(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const boxOne = ` where thumbprint = repeat('A', 43)`
	const boxTwo = ` where thumbprint = repeat('B', 43)`
	const insertSignIn = `insert into person_signins (person, thumbprint, machine_account)
		values ('person@example.com', repeat('A', 43), 'machine@example.com')`
	const insertRequest = `insert into person_signin_approve_requests (id, person, thumbprint, code, expires_at)
		values (repeat('a', 64), 'person@example.com', repeat('A', 43), 'ABCD-EFGH', now() + interval '1 hour')`
	const decide = `update person_signin_approve_requests set decided_at = now(),
		decided_by = 'person@example.com', decided_xact = pg_current_xact_id(), state = `
	const grant = `update person_signins set approve = true` + boxOne
	const revoke = `update person_signins set revoked_at = clock_timestamp()` + boxOne

	rows := []struct {
		name    string
		fixture []string
		setup   []string
		write   string
		approve bool
	}{
		{name: "insert approved sign-in", write: `insert into person_signins (person, thumbprint, machine_account, approve)
			values ('person@example.com', repeat('B', 43), 'machine@example.com', true)`},
		{name: "true to false", fixture: []string{insertRequest, decide + `'approved'` + boxOne + `; ` + grant},
			write: `update person_signins set approve = false` + boxOne, approve: true},
		{name: "no decision", write: grant},
		{name: "decision for another key",
			fixture: []string{
				`insert into person_signins (person, thumbprint, machine_account)
					values ('person@example.com', repeat('B', 43), 'machine@example.com')`,
				`insert into person_signin_approve_requests (id, person, thumbprint, code, expires_at)
					values (repeat('b', 64), 'person@example.com', repeat('B', 43), 'JKLM-NPQR', now() + interval '1 hour')`,
			},
			setup: []string{decide + `'approved'` + boxTwo}, write: grant},
		{name: "decision in a past transaction", fixture: []string{insertRequest, decide + `'approved'` + boxOne}, write: grant},
		{name: "revoked sign-in", fixture: []string{insertRequest, revoke},
			setup: []string{decide + `'approved'` + boxOne}, write: grant},
		{name: "approval and revoke in one write", fixture: []string{insertRequest},
			setup: []string{decide + `'approved'` + boxOne},
			write: `update person_signins set approve = true, revoked_at = clock_timestamp()` + boxOne},
		{name: "approved to refused", fixture: []string{insertRequest, decide + `'approved'` + boxOne}, write: decide + `'refused'` + boxOne},
		{name: "refused to approved", fixture: []string{insertRequest, decide + `'refused'` + boxOne}, write: decide + `'approved'` + boxOne},
		{name: "approved to pending", fixture: []string{insertRequest, decide + `'approved'` + boxOne}, write: decide + `'pending'` + boxOne},
		{name: "insert approved request", write: `insert into person_signin_approve_requests (id, person, thumbprint, code, expires_at, state)
			values (repeat('a', 64), 'person@example.com', repeat('A', 43), 'ABCD-EFGH', now() + interval '1 hour', 'approved')`},
		{name: "change decision transaction", fixture: []string{insertRequest, decide + `'approved'` + boxOne},
			write: `update person_signin_approve_requests set decided_xact = pg_current_xact_id()` + boxOne},
		{name: "insert and decide in one transaction", setup: []string{insertRequest},
			write: decide + `'approved'` + boxOne + `; ` + grant},
		{name: "insert with a forged creation transaction", write: `insert into person_signin_approve_requests
			(id, person, thumbprint, code, expires_at, created_xact)
			values (repeat('a', 64), 'person@example.com', repeat('A', 43), 'ABCD-EFGH', now() + interval '1 hour', '1')`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			st := storetest.Open(t)
			mustExec := func(t *testing.T, db interface {
				Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
			}, sql string) {
				t.Helper()
				if _, err := db.Exec(ctx, sql); err != nil {
					t.Fatalf("exec %s: %v", sql, err)
				}
			}
			mustExec(t, st.Pool, insertSignIn)
			for _, sql := range row.fixture {
				mustExec(t, st.Pool, sql)
			}
			for _, guarded := range []bool{true, false} {
				name := "refused"
				if !guarded {
					name = "control without guards"
				}
				t.Run(name, func(t *testing.T) {
					tx, err := st.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					if !guarded {
						mustExec(t, tx, `drop trigger if exists person_signins_approve_insert_guard on person_signins;
							drop trigger if exists person_signins_approve_update_guard on person_signins;
							drop trigger if exists person_signin_approve_requests_guard on person_signin_approve_requests`)
					}
					for _, sql := range row.setup {
						mustExec(t, tx, sql)
					}
					attempt, err := tx.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					_, err = attempt.Exec(ctx, row.write)
					if !guarded {
						if err != nil {
							t.Fatalf("with guards dropped, write returned %v; want success", err)
						}
						return
					}
					if !isCheckViolation(err) {
						t.Errorf("write returned %v; want SQLSTATE 23514", err)
					}
					if err := attempt.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					var approve bool
					if err := tx.QueryRow(ctx, `select approve from person_signins`+boxOne).Scan(&approve); err != nil {
						t.Fatal(err)
					}
					if approve != row.approve {
						t.Errorf("approve = %t; want %t", approve, row.approve)
					}
				})
			}
		})
	}
	t.Run("allowed writes", func(t *testing.T) {
		for _, sql := range []string{insertSignIn, insertRequest, decide + `'approved'` + boxOne + `; ` + grant,
			`update person_signins set last_used_at = clock_timestamp()` + boxOne, revoke} {
			if _, err := st.Pool.Exec(ctx, sql); err != nil {
				t.Fatalf("allowed write %s: %v", sql, err)
			}
		}
		var approved, used, revoked bool
		if err := st.Pool.QueryRow(ctx, `select approve, last_used_at > created_at, revoked_at is not null from person_signins`+boxOne).
			Scan(&approved, &used, &revoked); err != nil || !approved || !used || !revoked {
			t.Fatalf("after allowed writes: approve=%t later use=%t revoked=%t, err=%v; want all true", approved, used, revoked, err)
		}
	})
}

func signInApproveTrade(t *testing.T, st *store.Store, thumbprint string, newCode func() (string, error)) (store.SignInState, error) {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	state, err := store.RecordPersonSignIn(ctx, tx, store.SignInTrade{
		Person: signInPerson, Thumbprint: thumbprint, MachineAccount: signInMachine, Account: accountOf(signInPerson),
		AskApprove: newCode != nil, NewCode: newCode,
	})
	if err != nil {
		return state, err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return state, nil
}

func TestASignInOpensOneApproveRequestAtMost(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	const code = "ABCD-EFGH"
	first, err := signInApproveTrade(t, st, signInBoxOne, func() (string, error) { return code, nil })
	if err != nil || first.Ended || first.Approve || first.Request == nil || first.Request.Code == "" {
		t.Fatalf("first trade = %+v, %v; want a new approve request and approve false", first, err)
	}
	req := first.Request
	if req.State != oauthwire.ApproveRequestPending || req.Code != code || req.ExpiresAt.Sub(req.CreatedAt) != time.Hour {
		t.Fatalf("first request = %+v; want pending, the opening code and one hour to decide", req)
	}
	noCode := func() (string, error) {
		t.Fatal("a later trade must not draw a code")
		return "", nil
	}
	again, err := signInApproveTrade(t, st, signInBoxOne, noCode)
	if err != nil || again.Approve || again.Request == nil ||
		again.Request.ID != req.ID || again.Request.State != oauthwire.ApproveRequestPending || again.Request.Code != "" {
		t.Fatalf("later trade = %+v (request %+v), %v; want the same pending request without its code", again, again.Request, err)
	}
	if plain, err := signInApproveTrade(t, st, signInBoxTwo, nil); err != nil || plain.Request != nil {
		t.Fatalf("first trade without the flag = %+v, %v; want no request", plain, err)
	}
	if _, err := signInApproveTrade(t, st, signInBoxTwo, noCode); !errors.Is(err, store.ErrApproveNeedsNewSignIn) {
		t.Fatalf("first flagged trade of an existing sign-in: %v; want ErrApproveNeedsNewSignIn", err)
	}
	var count int
	if err := st.Pool.QueryRow(ctx, `select count(*) from person_signin_approve_requests`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("requests after both keys traded = %d, %v; want one", count, err)
	}

	lookup, err := st.LookupSignInApprove(ctx, code)
	if err != nil || lookup == nil || lookup.ID != req.ID || lookup.Person != signInPerson ||
		lookup.Thumbprint != signInBoxOne || lookup.MachineAccount != signInMachine || lookup.RevokedAt != nil {
		t.Fatalf("lookup = %+v, %v; want the pending request with its sign-in binding", lookup, err)
	}
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if state, err := store.DecideSignInApproveTx(ctx, tx, req.ID, signInPerson, code, true, nil); err != nil || state != oauthwire.ApproveRequestApproved {
		t.Fatalf("decision = %q, %v; want approved", state, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	confirmed, err := signInApproveTrade(t, st, signInBoxOne, nil)
	if err != nil || !confirmed.Approve || confirmed.Request == nil ||
		confirmed.Request.State != oauthwire.ApproveRequestApproved || confirmed.Request.Code != "" {
		t.Fatalf("trade after approval = %+v (request %+v), %v; want approve and approved", confirmed, confirmed.Request, err)
	}
	signIns, err := st.PersonSignIns(ctx, signInPerson)
	if err != nil || len(signIns) != 2 {
		t.Fatalf("sign-ins = %+v, %v; want two", signIns, err)
	}
	for _, signIn := range signIns {
		if signIn.Approve != (signIn.Thumbprint == signInBoxOne) {
			t.Errorf("sign-in = %+v; only the first key should hold approve", signIn)
		}
	}
}

func TestAnApproveCodeIsNoCodeAMachineLoginHolds(t *testing.T) {
	st := storetest.Open(t)
	const machineCode, firstApproveCode, secondApproveCode = "ABCD-EFGH", "JKLM-NPQR", "STUV-WXYZ"
	if _, err := st.Pool.Exec(t.Context(), `insert into credential_requests (id, body, kind, approver, code, expires_at)
		values ('machine-record', 'body', 'launcher_credential', $1, $2, now() + interval '1 hour')`, signInPerson, machineCode); err != nil {
		t.Fatal(err)
	}
	open := func(thumbprint string, codes ...string) {
		t.Helper()
		var draws int
		state, err := signInApproveTrade(t, st, thumbprint, func() (string, error) {
			if draws == len(codes) {
				t.Fatalf("drew another code after %d draws", draws)
			}
			code := codes[draws]
			draws++
			return code, nil
		})
		if err != nil || state.Request == nil || state.Request.Code != codes[len(codes)-1] || draws != len(codes) {
			t.Fatalf("trade = %+v (request %+v), %v after %d draws; want code %s after %d draws",
				state, state.Request, err, draws, codes[len(codes)-1], len(codes))
		}
	}
	open(signInBoxOne, machineCode, firstApproveCode)
	open(signInBoxTwo, firstApproveCode, secondApproveCode)
	var draws int
	_, err := signInApproveTrade(t, st, signInBoxThree, func() (string, error) {
		draws++
		return machineCode, nil
	})
	if err == nil || draws != 5 {
		t.Fatalf("trade using only taken codes: %v after %d draws; want an error after five draws", err, draws)
	}
	signIns, err := st.PersonSignIns(t.Context(), signInPerson)
	if err != nil || len(signIns) != 2 {
		t.Fatalf("sign-ins after failed opening = %+v, %v; want the two successful sign-ins only", signIns, err)
	}
}
