package approval

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestThePageSignsNoRecordWithoutItsScopeDigest: a page's decision form is built from one map of
// each record it prints with buttons to the digest of the scope it shows (pageForm). The token
// signs each record=digest line, and the hidden fields carry the same lines, in page order, which a
// decision reads back and checks against the token as ServeDecide does (scopeDigests, pageMAC). A
// printed record whose digest is empty, or is no digest at all, is an error naming that record and
// no form, never a token that signs "id=" and that every post of the page would fail.
func TestThePageSignsNoRecordWithoutItsScopeDigest(t *testing.T) {
	word := []byte("the page session's cookie")
	expires := time.Now().Add(tokenLifetime).Unix()
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	shown := map[string]string{first: strings.Repeat("c", 64), second: strings.Repeat("d", 64)}
	form, err := pageForm(word, expires, []string{first, second}, shown, nil)
	if err != nil {
		t.Fatalf("pageForm of two records with their digests: %v", err)
	}
	if want := []string{first + "=" + shown[first], second + "=" + shown[second]}; !slices.Equal(form.Scopes, want) || !slices.Equal(form.Printed, []string{first, second}) {
		t.Fatalf("the form prints %v with scope fields %v; want %v, in page order", form.Printed, form.Scopes, want)
	}
	read, ok := scopeDigests(form.Scopes)
	token, tokenErr := hex.DecodeString(form.Token)
	if !ok || tokenErr != nil || !hmac.Equal(token, pageMAC(word, expires, form.Printed, read, nil)) {
		t.Fatalf("the form's fields read back as %v (%v), and its token %q does not sign them", read, ok, form.Token)
	}
	for name, digest := range map[string]string{"empty": "", "not_a_digest": "not-a-digest"} {
		t.Run(name, func(t *testing.T) {
			withBad := map[string]string{first: shown[first], second: digest}
			form, err := pageForm(word, expires, []string{first, second}, withBad, nil)
			if err == nil || !strings.Contains(err.Error(), second) || form.Token != "" || form.Scopes != nil {
				t.Fatalf("pageForm with record %s's digest %q = %+v, %v; want an error naming that record and no form", second, digest, form, err)
			}
		})
	}
}

func TestLegacyPageFormsKeepV2SigningBytes(t *testing.T) {
	t.Parallel()
	word := []byte("the page session's cookie")
	const expires = int64(1700000000)
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	shown := map[string]string{first: strings.Repeat("c", 64), second: strings.Repeat("d", 64)}
	legacy := hmac.New(sha256.New, word)
	legacy.Write([]byte("approve-page/v2\n1700000000\n" + first + "=" + shown[first] + "\n" + second + "=" + shown[second]))
	want := legacy.Sum(nil)
	for _, actions := range []map[string][]requests.PersonKeyScope{nil, {}} {
		if got := pageMAC(word, expires, []string{first, second}, shown, actions); !hmac.Equal(got, want) {
			t.Fatalf("legacy page MAC = %x; want %x", got, want)
		}
		if got := pageToken(word, expires, []string{first, second}, shown, actions); got != hex.EncodeToString(want) {
			t.Fatalf("legacy page token = %s; want %x", got, want)
		}
		form, err := pageForm(word, expires, []string{first, second}, shown, actions)
		if err != nil || form.Token != hex.EncodeToString(want) || len(form.KeyScopes) != 0 {
			t.Fatalf("legacy form = %+v,%v; want the unchanged v2 token and no key scopes", form, err)
		}
	}
}
