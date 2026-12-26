package googlesessionkeys_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/googlesessionkeys"
)

const (
	versionOne = "projects/example/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/1"
	versionTwo = "projects/example/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/2"
	otherKey   = "projects/example/locations/us-central1/keyRings/sessions/cryptoKeys/other/cryptoKeyVersions/1"
)

// TestTheDigestNamesTheKeySetAndNotItsOrder: the digest is over the pairs, so the order they are
// configured in changes nothing, and two different key sets are two different names. Each
// expectation is hashed here from the token bytes the contract spells out, never from Digest.
func TestTheDigestNamesTheKeySetAndNotItsOrder(t *testing.T) {
	t.Parallel()
	token := func(kid, version string) string { return kid + "\x00" + version + "\x00" }
	want := func(tokens ...string) string {
		sum := sha256.Sum256([]byte(strings.Join(tokens, "")))
		return hex.EncodeToString(sum[:])[:16]
	}
	a := googlesessionkeys.Pair{Kid: "session-a", KeyVersion: versionOne}
	b := googlesessionkeys.Pair{Kid: "session-b", KeyVersion: versionTwo}

	one := want(token("session-a", versionOne))
	both := want(token("session-a", versionOne), token("session-b", versionTwo))
	for _, c := range []struct {
		name  string
		pairs []googlesessionkeys.Pair
		want  string
	}{
		{"the signing key alone", []googlesessionkeys.Pair{a}, one},
		{"both keys of a rotation", []googlesessionkeys.Pair{a, b}, both},
		{"both keys in the other order", []googlesessionkeys.Pair{b, a}, both},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := googlesessionkeys.Digest(c.pairs); got != c.want {
				t.Errorf("Digest = %s, want %s", got, c.want)
			}
		})
	}
	if one == both {
		t.Error("one key and two digest alike, so an alert for a rotation would be answered by the set before it")
	}
}

// TestTheDigestOrdersPairsRatherThanTokens: a kid that ends where another kid's NUL begins orders
// one way as a pair and another as a joined token.
func TestTheDigestOrdersPairsRatherThanTokens(t *testing.T) {
	t.Parallel()
	pairs := []googlesessionkeys.Pair{
		{Kid: "a\x00b", KeyVersion: versionOne},
		{Kid: "a", KeyVersion: versionTwo},
	}
	byPairs := sha256.Sum256([]byte("a\x00" + versionTwo + "\x00" + "a\x00b\x00" + versionOne + "\x00"))
	want := hex.EncodeToString(byPairs[:])[:16]
	if got := googlesessionkeys.Digest(pairs); got != want {
		t.Errorf("Digest = %s, want %s: the pairs decide the order, not the joined tokens", got, want)
	}
	if !googlesessionkeys.ValidKid("a") || googlesessionkeys.ValidKid("a\x00b") {
		t.Error("ValidKid must admit a plain kid and refuse one holding a control character")
	}
}

func TestADeploymentFileRoundTripsAndRefusesAMemberItCannotRead(t *testing.T) {
	t.Parallel()
	const (
		commit = "6ff6f1c8f8d9af90a3a0f2e4b1c70d9a52e8b3c7"
		file   = `{"commit":"` + commit + `","publications":{"google.session":{"destination":"projects/1/secrets/keys","pairs":"b88d38a0a602fb98"}}}`
	)
	intended := googlesessionkeys.KeySet{Destination: "projects/1/secrets/keys", Pairs: "b88d38a0a602fb98"}
	raw, err := googlesessionkeys.Deployment{Commit: commit, Publications: map[string]googlesessionkeys.KeySet{"google.session": intended}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != file {
		t.Errorf("the file reads %s, which is not the document the other program writes", raw)
	}
	for name, text := range map[string]string{"as written": file, "between blanks": "\n\t " + file + " \r\n\n"} {
		got, err := googlesessionkeys.ParseDeployment([]byte(text))
		if err != nil || got.Commit != commit || got.Publications["google.session"] != intended {
			t.Errorf("ParseDeployment %s = %+v, %v; want the document it was given", name, got, err)
		}
	}
	for name, text := range map[string]string{
		"a member this program cannot read":        `{"commit":"` + commit + `","pin":"7"}`,
		"a key set with a member it cannot read":   `{"commit":"` + commit + `","publications":{"google.session":{"pairs":"b88d38a0a602fb98","pin":"7"}}}`,
		"a key set that names no destination":      `{"commit":"` + commit + `","publications":{"google.session":"b88d38a0a602fb98"}}`,
		"a second document":                        file + "\n" + file,
		"another value after the document":         file + " null",
		"a stray bracket after the document":       file + "}",
		"text that is not JSON after the document": file + " trailing",
		"a document cut short":                     file[:len(file)-1],
	} {
		if got, err := googlesessionkeys.ParseDeployment([]byte(text)); err == nil {
			t.Errorf("ParseDeployment took %s as %+v; want a refusal, or the two sides could disagree on what the file says in silence", name, got)
		}
	}
}

func TestACommitIsTheOneSpellingGitPrints(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		commit string
		want   bool
	}{
		{"6ff6f1c8f8d9af90a3a0f2e4b1c70d9a52e8b3c7", true},
		{"6FF6F1C8F8D9AF90A3A0F2E4B1C70D9A52E8B3C7", false},
		{"6ff6f1c", false},
		{"", false},
	} {
		if got := googlesessionkeys.ValidCommit(c.commit); got != c.want {
			t.Errorf("ValidCommit(%q) = %t, want %t", c.commit, got, c.want)
		}
	}
}

func TestEveryVersionOfOneKeyNamesThatKey(t *testing.T) {
	t.Parallel()
	if googlesessionkeys.CryptoKeyOf(versionOne) != googlesessionkeys.CryptoKeyOf(versionTwo) {
		t.Error("two versions of one key name two keys, so a rotation between them would read as a key change")
	}
	if googlesessionkeys.CryptoKeyOf(versionOne) == googlesessionkeys.CryptoKeyOf(otherKey) {
		t.Error("versions of two keys name one key, so a key set spanning two keys would pass")
	}
}
