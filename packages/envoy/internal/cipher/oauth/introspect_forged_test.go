package oauth_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestAnUnsignedTokenIsAnsweredWithNoStoreRead(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	ctx := context.Background()
	key := newKey(t)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	token := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key)
	random, _, found := strings.Cut(token, ".")
	if !found {
		t.Fatalf("the broker's token %q has no '.', so the forged tokens below do not have its shape", "<redacted>")
	}
	wrongMAC := random + ".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

	f.pool.Close()
	for name, forged := range map[string]string{
		"the broker's key half with another signature": wrongMAC,
		"no signature at all":                          random,
		"two random halves":                            "forged-key-half.forged-signature-half",
		"empty":                                        "",
	} {
		answer, err := f.provider.IntrospectReading(ctx, forged, testReader, func(err error) {
			t.Errorf("%s: a read of the token's record is said to have ended with %v, want none said", name, err)
		})
		if err != nil {
			t.Fatalf("%s: Introspect answered %v with the store closed: the forged token reached the store", name, err)
		}
		if answer.Active {
			t.Fatalf("%s: a forged token was answered live", name)
		}
	}
	var reads []error
	_, err := f.provider.IntrospectReading(ctx, token, testReader, func(err error) { reads = append(reads, err) })
	if err == nil {
		t.Fatal("the real token was answered with no error on a closed store: the store was never read, so the forged rows prove nothing")
	}
	if len(reads) != 1 || reads[0] != err {
		t.Errorf("the reads of the real token's record are said to have ended with %v, want once with %v", reads, err)
	}
}
