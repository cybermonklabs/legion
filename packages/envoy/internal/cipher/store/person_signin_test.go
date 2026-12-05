package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people, box keys and machines these tests use. Every thumbprint is the 43 base64url
// characters an RFC 7638 SHA-256 thumbprint is, which the table's own check holds them to.
const (
	signInPerson   = "ada@example.com"
	signInOther    = "grace@example.com"
	signInBoxOne   = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	signInBoxTwo   = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	signInBoxThree = "CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
	signInMachine  = "example-fleet@example-project.iam.gserviceaccount.com"
	signInOtherVM  = "example-pool@example-project.iam.gserviceaccount.com"
)

// signInIssuer is the identity provider every person token in these tests is Google's own.
const signInIssuer = "https://accounts.google.com"

// accountOf is the account person's own Google identity token names in these tests, unless a
// test says otherwise.
func accountOf(person string) store.IssuerSubject {
	return store.IssuerSubject{Issuer: signInIssuer, Subject: "109" + person}
}

// record writes one sign-in through a transaction of its own, which is how the exchange writes
// it: the broker's own transaction carries the token the sign-in is recorded beside. The trade is
// person's own account's (accountOf).
func record(t *testing.T, st *store.Store, person, thumbprint, machine string) error {
	t.Helper()
	return recordAs(t, st, person, thumbprint, machine, accountOf(person))
}

// recordAs is record as the account account.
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

// TestAPersonsFirstTradeRecordsTheSignInAndEachLaterOneUsesIt: the first trade of a person and a
// box key writes the row, and every later trade of that pair moves its last use and nothing
// else, so a person holds one sign-in per box however often that box trades.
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

// TestAPersonSigningInOnASecondBoxGetsASignInOfItsOwn: a thumbprint that is simply new is a
// second sign-in, not a refusal, so a person works on as many boxes as they sign in on; and one
// person's sign-ins are never another's, even on the same machine.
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
	// Newest first, which is the order the person's own page reads.
	if !mine[0].CreatedAt.After(mine[1].CreatedAt) && mine[0].Thumbprint != signInBoxTwo {
		t.Errorf("PersonSignIns answered %+v, want the newest sign-in first", mine)
	}
}

// TestARevokedSignInIsRefusedForeverAndLeavesTheOthersWorking: the revoke refuses that one box
// key from then on, whoever presents it and however often, while the person's other boxes go on
// trading. A key revoked once is refused even when it is presented again, since the revoked row
// keeps that pair's slot and the trade's own conflict lands on it.
func TestARevokedSignInIsRefusedForeverAndLeavesTheOthersWorking(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	for _, thumbprint := range []string{signInBoxOne, signInBoxTwo} {
		if err := record(t, st, signInPerson, thumbprint, signInMachine); err != nil {
			t.Fatalf("record(%s): %v", thumbprint, err)
		}
	}
	revoked := signInFor(t, st, signInPerson, signInBoxOne)
	if _, _, err := revokeSignIn(t, st, revoked.ID, signInPerson); err != nil {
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

// TestASignInsBoxKeyPresentedFromAnotherMachineIsRefused: a sign-in is the person, the key and
// the machine together, and the launcher credential it holds is keyed by all three
// (google.PersonSubject). A row that followed its key to a new machine would ask for a
// subject no live credential has, and every trade of it from then on would collide on
// launcher_credentials_live_key and be refused invalid_grant with nothing naming the cure. So
// the machine is held, the row keeps the account it was made with, and the box signs in again.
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
	// A revoke outranks the machine in the wording, since it is the refusal that is final for
	// the person rather than for the box.
	revoked := signInFor(t, st, signInPerson, signInBoxOne)
	if _, _, err := revokeSignIn(t, st, revoked.ID, signInPerson); err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}
	if err := record(t, st, signInPerson, signInBoxOne, signInOtherVM); !errors.Is(err, store.ErrSignInRevoked) {
		t.Fatalf("a revoked sign-in's key from another machine = %v, want %v", err, store.ErrSignInRevoked)
	}
}

// TestRevokingASignInEndsTheTokensMintedUnderIt: the revoke ends, in its own transaction, every
// live access token of that person bound to that box key, and leaves every other token alone —
// the same person's token on another box, and another person's on this one. Without it a token
// already minted would go on writing for up to BROKER_ACCESS_TOKEN_SECONDS past the revoke.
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
	// Two tokens on the revoked box and one on each of the others, written as the exchange
	// writes them: the person and the bound key live in the stored session's JSON.
	for _, c := range []struct{ signature, person, thumbprint string }{
		{"token-revoked-1", signInPerson, signInBoxOne},
		{"token-revoked-2", signInPerson, signInBoxOne},
		{"token-other-box", signInPerson, signInBoxTwo},
		{"token-other-person", signInOther, signInBoxOne},
	} {
		storeAccessToken(t, st, c.signature, c.person, c.thumbprint)
	}
	target := signInFor(t, st, signInPerson, signInBoxOne)
	thumbprint, ended, err := revokeSignIn(t, st, target.ID, signInPerson)
	if err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}
	if thumbprint != signInBoxOne {
		t.Fatalf("the revoke answered the box key %q, want %q: it is what names the launcher credential the sign-in held", thumbprint, signInBoxOne)
	}
	if ended != 2 {
		t.Fatalf("the revoke ended %d tokens, want the 2 minted on that box under that person", ended)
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
	// A second revoke of the same sign-in ends nothing and refuses nothing, as revoking a
	// machine login twice answers the same.
	if thumbprint, ended, err := revokeSignIn(t, st, target.ID, signInPerson); err != nil || ended != 0 || thumbprint != "" {
		t.Fatalf("revoking it again = %q, %d, %v; want no box key, no token ended and no error", thumbprint, ended, err)
	}
}

// A sign-in row from before migration 0047 records no account, and might be any account's. A trade
// under its key with SignInTrade.EndUnrecorded, as where the broker asks Dispatch, never gives it
// one: it ends the row, deleting it, ends every live token already traded on that person's key,
// and inserts a row of its own recording the trade's account, all in its transaction, and says so
// (the answer the caller ends the row's credential by). The person's
// token on another box and another person's token on this key are left alone; a later trade of
// the same account is the same sign-in, so it ends nothing and answers so.
//
// Control: adopt the row in place, as the previous head did (the row keeps its id and the
// earlier token stays live).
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

// TestASignInRevokeCountsTheReadTokensItEnds: a person's read trade on a box mints a token
// narrowed to reading, bound to a key made for its holder and naming the launcher credential the
// sign-in holds, so it ends with that credential, which the revoke's caller ends in the same
// transaction (enroll.Service.RevokePersonSignIn). So the revoke of a sign-in whose credential has
// one access token and two narrowed read tokens answers tokens_ended 3. A narrowed token of the
// person's sign-in on another box, and one of this credential that has already expired, are not
// counted: the revoke ends neither.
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
		storeNarrowedToken(t, st.Pool, c.signature, signInPerson, c.credential, c.expires)
	}
	target := signInFor(t, st, signInPerson, signInBoxOne)
	thumbprint, ended, err := revokeSignIn(t, st, target.ID, signInPerson)
	if err != nil {
		t.Fatalf("RevokePersonSignInTx: %v", err)
	}
	if thumbprint != signInBoxOne {
		t.Fatalf("the revoke answered the box key %q, want %q", thumbprint, signInBoxOne)
	}
	if ended != 3 {
		t.Fatalf("the revoke answered tokens_ended %d, want 3: the access token minted on that box and the two live read tokens that end with its credential", ended)
	}
}

// TestRevokingASignInThatIsNotThePersonsIsAnUnknownId: a sign-in of anyone else, and an id
// nothing has, answer alike, so nobody learns another person's sign-ins by trying ids.
func TestRevokingASignInThatIsNotThePersonsIsAnUnknownId(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	if err := record(t, st, signInOther, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("record: %v", err)
	}
	theirs := signInFor(t, st, signInOther, signInBoxOne)
	for _, id := range []string{theirs.ID, "00000000-0000-4000-8000-000000000000"} {
		if _, _, err := revokeSignIn(t, st, id, signInPerson); !errors.Is(err, store.ErrNoSignIn) {
			t.Errorf("RevokePersonSignInTx(%s as %s) = %v, want %v", id, signInPerson, err, store.ErrNoSignIn)
		}
	}
	if live, err := st.PersonSignIns(ctx, signInOther); err != nil || len(live) != 1 {
		t.Fatalf("the other person's sign-in = %+v, %v; want it untouched", live, err)
	}
}

// TestPersonSignInsRefusesAValueOutsideItsVocabulary: the migration's own checks close every
// word this table holds, so a login in capitals, a thumbprint that is not an RFC 7638 one, and a
// blank machine account are refused by Postgres and never reach a person's own list. A machine
// account the caller spells in capitals is lowercased by the writer, Google writing a service
// account's address in lower case. A login is not: every caller passes the one folded form
// (fold.ASCII, through oidc.WorkspaceLogin or record.CanonicalLogin), and Postgres's lower() would
// fold more than that form does (TestAKelvinLoginIsRefusedNotFoldedOntoAnother).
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

// revokeSignIn revokes one sign-in through a transaction of its own, which is how
// enroll.Service.RevokePersonSignIn calls it: the credential that sign-in held is ended in that
// same transaction, which is the enrollment service's half and not this one's.
func revokeSignIn(t *testing.T, st *store.Store, id, person string) (string, int, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	thumbprint, ended, err := store.RevokePersonSignInTx(ctx, tx, id, person)
	if err != nil {
		return "", 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return thumbprint, ended, nil
}

// onlySignIn is the one live sign-in person holds, failing the test when they hold any other
// number of them.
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

// signInFor is person's live sign-in on the box key thumbprint names.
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

// storeAccessToken writes one live oauth_access_tokens row shaped as the exchange's own: the
// stored request's session carries the person among its extra claims and the thumbprint of the
// key the token is DPoP-bound to, which together are what the revoke selects on.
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

// tokenActive reports whether the access token signature names is still live.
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

// storeCredential writes one live launcher_credentials row bound to the key thumbprint names, as
// a sign-in's trade mints one on its box key, and answers its id.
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

// execer is what a fixture writes through: the pool, or a transaction of the test's that the row
// must land in.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// storeNarrowedToken writes, through db, one active oauth_narrowed_access_tokens row shaped as a
// person's read trade writes one: bound to a holder's key (signInBoxThree) rather than the box key,
// naming the launcher credential credential, and expiring expires (a Postgres interval) from now.
func storeNarrowedToken(t *testing.T, db execer, signature, person, credential, expires string) {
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
	_, err = db.Exec(context.Background(), `insert into oauth_narrowed_access_tokens (signature, request_id, credential_id, request, expires_at, jwk_thumbprint)
		values ($1, $1, $2, $3, now() + $4::interval, $5)`, signature, credential, request, expires, signInBoxThree)
	if err != nil {
		t.Fatalf("store the narrowed token %s: %v", signature, err)
	}
}

// TestMigrationTwentyFiveHoldsOneSignInPerPersonAndBoxKey: the unique index is what makes a
// person's second trade of a box key move the row it already has rather than add another, and a
// revoked row is inside it, so the pair's slot is kept for good and a trade of a revoked key
// has the index's own conflict to land on rather than a read that a concurrent revoke can slip
// past.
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
	// A revoked time before the row was made is refused: a revoke that could predate its own
	// sign-in would read as a sign-in that never worked.
	if _, err := st.Pool.Exec(ctx, `update person_signins set revoked_at = created_at - interval '1 hour' where revoked_at is not null`); err == nil {
		t.Error("a revoke dated before its sign-in was accepted, want Postgres to refuse it")
	}
}

// TestATradeRacingTheRevokeThatCommitsFirstIsRefused: the revoke holds its transaction open
// while the trade's statement waits on the row it locked, so the trade's snapshot is older than
// the revoke. A statement that read the revoked rows first would find none, insert, and leave a
// second live row for one person and box key behind the revoke's back — the whole reason the
// index is not partial and the conflict decides.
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
	if _, _, err := store.RevokePersonSignInTx(ctx, revoking, signIn.ID, signInPerson); err != nil {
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

	// The trade is waiting on the row the revoke locked, which is the race: its snapshot was
	// taken before the revoke committed.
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

// TestARevokeEndsATokenATradeCommitsWhileItWaits: a trade holds the sign-in's row from its write
// of it (RecordPersonSignIn) to its commit and mints a token in that time; a revoke of the sign-in
// waits on the row, the trade commits, and the revoke still counts that token and, for a token it
// ends itself, ends it. The revoke reads the tokens in a statement after the one that waited for
// the row's lock, so its snapshot holds what the trade committed (RevokePersonSignInTx). One row's
// token is an approve token, which the revoke ends; the other's is a read token, which ends with
// the launcher credential it names (enroll.Service.RevokePersonSignIn's half) and which the revoke
// counts. The order is fixed here, where TestADecisionRacingARevokeLeavesNoLiveApproveToken
// (internal/cipher/machine) leaves it to the scheduler.
//
// Control: the revoke that locks the row and ends the tokens in one statement leaves the approve
// token live and counts neither token, on every run.
func TestARevokeEndsATokenATradeCommitsWhileItWaits(t *testing.T) {
	for _, read := range []bool{false, true} {
		name := "an approve token"
		if read {
			name = "a read token"
		}
		t.Run(name, func(t *testing.T) {
			st := storetest.Open(t, "pool_max_conns=6")
			ctx := context.Background()
			if err := record(t, st, signInPerson, signInBoxOne, signInMachine); err != nil {
				t.Fatalf("the first trade: %v", err)
			}
			signIn := signInFor(t, st, signInPerson, signInBoxOne)
			var credential string
			if read {
				credential = storeCredential(t, st, signInBoxOne)
			}

			// The trade, held open: its write of the row holds the row's lock until it commits. An
			// approve token is written as TestADecisionRacingARevokeLeavesNoLiveApproveToken's trade
			// writes it: the person and the box key in its stored session and no credential_id, so
			// this function is the only part of the revoke that can end it. A read token is written
			// as a person's read trade writes it (storeNarrowedToken), naming the sign-in's credential.
			trading, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the trade: %v", err)
			}
			defer trading.Rollback(ctx)
			if _, err := store.RecordPersonSignIn(ctx, trading, store.SignInTrade{
				Person: signInPerson, Thumbprint: signInBoxOne, MachineAccount: signInMachine, Account: accountOf(signInPerson), EndUnrecorded: true,
			}); err != nil {
				t.Fatalf("the trade's RecordPersonSignIn: %v", err)
			}
			const token = "token-of-the-trade"
			if read {
				storeNarrowedToken(t, trading, token, signInPerson, credential, "15 minutes")
			} else if _, err := trading.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, expires_at)
				values ($1, $1, jsonb_build_object('granted_scopes', array['person','approve'], 'session',
				jsonb_build_object('jwk_thumbprint', $2::text, 'extra', jsonb_build_object('person', $3::text))),
				now() + interval '15 minutes')`, token, signInBoxOne, signInPerson); err != nil {
				t.Fatalf("the trade's approve token: %v", err)
			}

			// The revoke, on a connection of its own. Its goroutine owns its transaction once it
			// starts, so a test that fails before the trade commits uses no connection from two
			// goroutines: the trade's rollback releases the row, and the revoke ends by itself.
			revoking, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the revoke: %v", err)
			}
			revoker := revoking.Conn().PgConn().PID()
			type revoke struct {
				thumbprint string
				ended      int
				err        error
			}
			revoked := make(chan revoke, 1)
			go func() {
				defer revoking.Rollback(ctx)
				var r revoke
				r.thumbprint, r.ended, r.err = store.RevokePersonSignInTx(ctx, revoking, signIn.ID, signInPerson)
				if r.err == nil {
					if err := revoking.Commit(ctx); err != nil {
						r.err = fmt.Errorf("commit the revoke: %w", err)
					}
				}
				revoked <- r
			}()

			// The revoke's backend waits on a lock the trade's backend holds: the sign-in's row.
			if waiting := storetest.AwaitLockWaiters(t, st.Pool, trading, 1); !slices.Contains(waiting, revoker) {
				t.Fatalf("the backends waiting behind the trade are %v, and the revoke's (%d) is not among them", waiting, revoker)
			}
			if err := trading.Commit(ctx); err != nil {
				t.Fatalf("commit the trade: %v", err)
			}
			got := testwait.Receive(t, "the revoke to commit once the trade has", revoked)
			if got.err != nil {
				t.Fatalf("the revoke: %v", got.err)
			}

			if !read {
				var live int
				if err := st.Pool.QueryRow(ctx, `select count(*) from oauth_access_tokens
					where active and (request #>> '{session,extra,person}', request #>> '{session,jwk_thumbprint}') = ($1, $2)`,
					signInPerson, signInBoxOne).Scan(&live); err != nil {
					t.Fatalf("count the sign-in's live access tokens: %v", err)
				}
				if active := tokenActive(t, st, token); live != 0 || active {
					t.Fatalf("after the revoke the sign-in holds %d live access token(s), and %s, which the trade committed while the revoke waited on the sign-in's row, has active=%t; want no live token",
						live, token, active)
				}
			}
			if got.thumbprint != signInBoxOne || got.ended != 1 {
				t.Fatalf("the revoke answered box key %q and %d token(s) ended, want %q and 1: %s (%s), which the trade committed while it waited",
					got.thumbprint, got.ended, signInBoxOne, token, name)
			}
		})
	}
}

// TestASignInRevokeRefusesATransactionThatIsNotReadCommitted: the revoke reads the sign-in's
// tokens in a statement after the one that waits for its row, which ends a token a trade committed
// during the wait only under READ COMMITTED (RevokePersonSignInTx). In a transaction at REPEATABLE
// READ or SERIALIZABLE it answers ErrSignInRevokeNeedsReadCommitted before it locks anything:
// another transaction takes the row's lock at once, and the sign-in stays live.
func TestASignInRevokeRefusesATransactionThatIsNotReadCommitted(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	if err := record(t, st, signInPerson, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("the first trade: %v", err)
	}
	signIn := signInFor(t, st, signInPerson, signInBoxOne)
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			tx, err := st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
			if err != nil {
				t.Fatalf("begin a %s transaction: %v", level, err)
			}
			defer tx.Rollback(ctx)
			if _, _, err := store.RevokePersonSignInTx(ctx, tx, signIn.ID, signInPerson); !errors.Is(err, store.ErrSignInRevokeNeedsReadCommitted) {
				t.Fatalf("RevokePersonSignInTx in a %s transaction = %v, want %v", level, err, store.ErrSignInRevokeNeedsReadCommitted)
			}
			if _, err := st.Pool.Exec(ctx, `select 1 from person_signins where id = $1 for no key update nowait`, signIn.ID); err != nil {
				t.Fatalf("lock the sign-in's row while the refused revoke's %s transaction is open = %v, want the row free: the refusal locks nothing", level, err)
			}
		})
	}
	if live := onlySignIn(t, st, signInPerson); live.ID != signIn.ID {
		t.Fatalf("the live sign-in is %s after the refused revokes, want %s", live.ID, signIn.ID)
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

	// Each row has a committed fixture. Run the write once with guards and once without.
	// The savepoint lets the test inspect the sign-in after a PostgreSQL error.
	rows := []struct {
		name    string
		fixture []string
		setup   []string
		write   string
		approve bool // before and after a refused write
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
			// A separate schema lets setup commit for rows that need to distinguish transactions.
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

func TestExistingSignInsReadApproveFalseAfterTheMigration(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	migrations, err := pgmigrate.Load(os.DirFS("."), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	// Use a dedicated connection so changing its search_path never affects the pool.
	conn, err := pgx.ConnectConfig(ctx, st.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, `create schema approve_upgrade; set search_path = approve_upgrade`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := st.Pool.Exec(context.Background(), `drop schema approve_upgrade cascade`); err != nil {
			t.Error(err)
		}
	})
	applyThrough := func(version int) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			for len(migrations) > 0 && migrations[0].Version <= version {
				m := migrations[0]
				if _, err := tx.Exec(ctx, m.SQL); err != nil {
					return fmt.Errorf("apply %s: %w", m.Name, err)
				}
				migrations = migrations[1:]
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	applyThrough(54)
	if _, err := conn.Exec(ctx, `insert into person_signins (person, thumbprint, machine_account)
		values ($1, $2, $3)`, signInPerson, signInBoxOne, signInMachine); err != nil {
		t.Fatalf("insert using the old schema: %v", err)
	}
	applyThrough(55)
	var approve bool
	if err := conn.QueryRow(ctx, `select approve from person_signins where person = $1`, signInPerson).Scan(&approve); err != nil || approve {
		t.Fatalf("existing sign-in approve = %t, err = %v; want false after migration", approve, err)
	}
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
