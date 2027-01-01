package oauth_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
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

func TestARecordThatDoesNotReadIsNoAnswerThatIsMissing(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		request string
		refused bool
	}{
		"as-stored":                      {request: `request`, refused: false},
		"a-null-session":                 {request: `jsonb_set(request, '{session}', 'null')`, refused: true},
		"a-request-of-no-shape":          {request: `'"example"'`, refused: true},
		"a-client-not-known":             {request: `jsonb_set(request, '{client_id}', '"example-client"')`, refused: true},
		"a-claim-of-another-type":        {request: `jsonb_set(request, '{session,extra,projects}', '["ACME"]')`, refused: true},
		"introspectors-that-do-not-read": {request: `jsonb_set(request, '{session,extra,` + oauthwire.ClaimIntrospectors + `}', '7')`},
		"bound-to-another-reader-with-a-claim-of-another-type": {request: `jsonb_set(jsonb_set(request, '{session,extra,` + oauthwire.ClaimIntrospectors +
			`}', '"example-reader@example-project.iam.gserviceaccount.com"'), '{session,extra,projects}', '["ACME"]')`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newExchangeFixture(t, func(*oauth.Config) {})
			f.registers(t, account, "pod-uid-1", "implementer-g1")
			token := f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t))
			if _, err := f.pool.Exec(t.Context(), `update oauth_access_tokens set request = `+row.request); err != nil {
				t.Fatal(err)
			}
			var reads []error
			answer, err := f.provider.IntrospectReading(t.Context(), token, testReader, func(err error) { reads = append(reads, err) })
			if (err != nil) != row.refused || answer.Active != (name == "as-stored") {
				t.Errorf("the token is answered active=%v, %v", answer.Active, err)
			}
			if name == "as-stored" {
				if len(reads) != 1 || reads[0] != nil {
					t.Errorf("the reads of a record that reads are said to have ended with %v, want once with none", reads)
				}
				return
			}
			if len(reads) != 1 || !errors.Is(reads[0], oauth.ErrStoredClaimMalformed) {
				t.Errorf("the reads are said to have ended with %v, want once with %v", reads, oauth.ErrStoredClaimMalformed)
			}
		})
	}
}
