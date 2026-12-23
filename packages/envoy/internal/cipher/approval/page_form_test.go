package approval

import (
	"crypto/hmac"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestThePageSignsNoRecordWithoutItsScopeDigest: a page's decision form is built from one map of
// each record it prints with buttons to the digest of the scope it shows (pageForm). The token
// signs each record=digest line, and the hidden fields carry the same lines, in page order, which a
// decision reads back and checks against the token as ServeDecide does (scopeDigests, pageMAC). A
// printed record whose digest is empty, or is no digest at all, is an error naming that record and
// no form, never a token that signs "id=" and that every post of the page would fail.
// If this test fails because it is brittle, delete it.
func TestThePageSignsNoRecordWithoutItsScopeDigest(t *testing.T) {
	word := []byte("the page session's cookie")
	expires := time.Now().Add(tokenLifetime).Unix()
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	shown := map[string]string{first: strings.Repeat("c", 64), second: strings.Repeat("d", 64)}
	form, err := pageForm(word, expires, []string{first, second}, shown)
	if err != nil {
		t.Fatalf("pageForm of two records with their digests: %v", err)
	}
	if want := []string{first + "=" + shown[first], second + "=" + shown[second]}; !slices.Equal(form.Scopes, want) || !slices.Equal(form.Printed, []string{first, second}) {
		t.Fatalf("the form prints %v with scope fields %v; want %v, in page order", form.Printed, form.Scopes, want)
	}
	read, ok := scopeDigests(form.Scopes)
	token, tokenErr := hex.DecodeString(form.Token)
	if !ok || tokenErr != nil || !hmac.Equal(token, pageMAC(word, expires, form.Printed, read)) {
		t.Fatalf("the form's fields read back as %v (%v), and its token %q does not sign them", read, ok, form.Token)
	}
	for name, digest := range map[string]string{"empty": "", "not_a_digest": "not-a-digest"} {
		t.Run(name, func(t *testing.T) {
			withBad := map[string]string{first: shown[first], second: digest}
			form, err := pageForm(word, expires, []string{first, second}, withBad)
			if err == nil || !strings.Contains(err.Error(), second) || form.Token != "" || form.Scopes != nil {
				t.Fatalf("pageForm with record %s's digest %q = %+v, %v; want an error naming that record and no form", second, digest, form, err)
			}
		})
	}
}
