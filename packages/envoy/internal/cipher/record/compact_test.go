package record

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
)

func TestAJSONSerializedRequestObjectIsRefused(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const audience = "https://secrets.test"
	now := time.Now()
	compact, err := Sign(key, audience, secretDetail(), "read the example secret", "", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	control, err := VerifyRequestObject(compact, audience, time.Minute, now)
	if err != nil {
		t.Fatalf("compact request object: %v", err)
	}
	for name, verify := range map[string]func(string) (RequestObject, error){
		"new request": func(text string) (RequestObject, error) {
			return VerifyRequestObject(text, audience, time.Minute, now)
		},
		"stored request": func(text string) (RequestObject, error) {
			return VerifyStoredRequestObject(text, audience, "", time.Minute, now)
		},
	} {
		t.Run(name, func(t *testing.T) {
			for name, text := range jwstest.CompactControls(t, compact) {
				t.Run(name, func(t *testing.T) {
					got, err := verify(text)
					if err != nil {
						t.Fatalf("compact request object: %v", err)
					}
					want := control
					want.Compact = text
					if !reflect.DeepEqual(got, want) {
						t.Error("the compact request's bytes or claims changed during verification")
					}
				})
			}
			for name, text := range jwstest.JSONSerializations(t, compact) {
				t.Run(name, func(t *testing.T) {
					_, err := verify(text)
					if err == nil {
						t.Fatal("accepted a JSON-serialized request object with the compact control's signed bytes")
					}
					if !errors.Is(err, ErrRequestInvalid) {
						t.Errorf("JSON request refusal = %v, want ErrRequestInvalid", err)
					}
				})
			}
		})
	}
}

func TestAJSONSerializedSignedLocationsIsRefused(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	locations := []string{"https://github.com/example-org/repository"}
	compact, err := Sign(key, "https://secrets.test", []AuthorizationDetail{targetDetail(locations...)}, "read the repository", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range jwstest.CompactControls(t, compact) {
		t.Run(name, func(t *testing.T) {
			got, err := SignedLocations(text)
			if err != nil || !slices.Equal(got, locations) {
				t.Fatalf("compact signed locations = %v, %v; want %v", got, err, locations)
			}
		})
	}
	for name, text := range jwstest.JSONSerializations(t, compact) {
		t.Run(name, func(t *testing.T) {
			if _, err := SignedLocations(text); err == nil {
				t.Fatal("accepted JSON-serialized signed locations with the compact control's signed bytes")
			}
		})
	}
	// The shared table's "bad signature" row: the locations pre-read verifies the signature in
	// full, so an object whose header and claims are as signed is still refused.
	t.Run("bad signature", func(t *testing.T) {
		if got, err := SignedLocations(jwstest.BadSignature(t, compact)); !errors.Is(err, ErrRequestInvalid) || got != nil {
			t.Fatalf("signed locations of a request whose signature does not verify = %v, %v; want ErrRequestInvalid", got, err)
		}
	})
}

func TestAJSONSerializedClaimedLoginHintIsRefused(t *testing.T) {
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const audience = "https://secrets.test"
	now := time.Now()
	for _, row := range []struct {
		name, members, want string
	}{
		{"uppercase", `"LOGIN_HINT":"ada@example.com"`, "ada@example.com"},
		{"last uppercase", `"login_hint":"other@example.com","LOGIN_HINT":"ada@example.com"`, "ada@example.com"},
		{"last mixed case", `"login_hint":"ada@example.com","Login_Hint":"other@example.com"`, "other@example.com"},
		{"last duplicate", `"login_hint":"ada@example.com","login_hint":"other@example.com"`, "other@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Reuse the raw signer from the gate/verifier agreement test, so capitalization
			// and duplicate keys retain encoding/json's existing struct-decoding behavior.
			compact := signRawRequest(t, key, audience, row.members, now)
			for name, text := range jwstest.CompactControls(t, compact) {
				t.Run(name, func(t *testing.T) {
					verified, err := VerifyRequestObject(text, audience, time.Minute, now)
					if err != nil || verified.LoginHint != row.want {
						t.Fatalf("compact verifier's login hint = %q, %v; want %q", verified.LoginHint, err, row.want)
					}
					if got := ClaimedLoginHint(text); got != row.want {
						t.Fatalf("compact pre-read's login hint = %q; want %q", got, row.want)
					}
				})
			}
			for name, text := range jwstest.JSONSerializations(t, compact) {
				t.Run(name, func(t *testing.T) {
					if got := ClaimedLoginHint(text); got != "" {
						t.Fatal("accepted a JSON-serialized login hint with the compact control's signed bytes")
					}
				})
			}
		})
	}
}
