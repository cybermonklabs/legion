package cipherclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const heldDescription = "ada@example.com's credentials are held by Dispatch; they work again when ada@example.com signs in to Dispatch, or when Dispatch can confirm ada@example.com with Google again"

const directoryHeldDescription = "Google's Workspace Directory no longer confirms ada@example.com; their credentials work again once it does"

func TestMembershipHeldIsNotPermanent(t *testing.T) {
	t.Parallel()
	for _, description := range []string{heldDescription, directoryHeldDescription} {
		refused := &RefusedError{Status: 400, Code: "membership_held", Description: description}
		if refused.Permanent() {
			t.Errorf("the client reads membership_held (%q) as permanent; want a refusal it trades again on: Dispatch releases the hold, and the credential in hand is served again then", description)
		}
	}
}

func TestMembershipHeldKeepsTheSignInAuthority(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	var held atomic.Bool
	held.Store(true)
	rig := newSignInRig(t, func(n int, _ url.Values) (int, map[string]any) {
		if held.Load() {
			return 400, map[string]any{"error": "membership_held", "error_description": heldDescription}
		}
		return 200, mintedToken(n + 1)
	})
	rig.signIn(t, person)

	for i := range 2 {
		authority, err := rig.authority.Current(context.Background())
		var refused *RefusedError
		if authority != nil || !errors.As(err, &refused) || refused.Code != "membership_held" {
			t.Fatalf("enrolment %d while %s is held answered %+v, %v; want no authority and the broker's membership_held refusal, so the session neither enrols under this machine nor loses the sign-in", i, person, authority, err)
		}
		if !strings.Contains(refused.Identity, person) || !strings.Contains(err.Error(), refused.Identity) || !strings.Contains(err.Error(), "400") || refused.Identity == refusedIdentity(nil) {
			t.Fatalf("enrolment %d while %s is held answered %q, refusing %q; want it to name %s's sign-in, the identity refused, and the status", i, person, err, refused.Identity, person)
		}
		if n := len(rig.broker.Requests()); n != i+1 {
			t.Fatalf("enrolment %d while %s is held: %d trades; want %d, each enrolment trading again rather than remembering the sign-in as refused", i, person, n, i+1)
		}
	}

	held.Store(false)
	authority, err := rig.authority.Current(context.Background())
	if err != nil {
		t.Fatalf("the first enrolment after the release: %v", err)
	}
	if authority == nil || authority.Operator != person {
		t.Fatalf("the first enrolment after the release answered %+v; want %s's credential, traded under the same sign-in", authority, person)
	}
	if n := len(rig.broker.Requests()); n != 3 {
		t.Fatalf("%d trades; want three: the two refused while held and the one after the release", n)
	}
}

func TestARefusalNamesTheIdentityItRefused(t *testing.T) {
	t.Parallel()
	const tokenFile = "/var/run/secrets/tokens/not-a-secret-path"
	brokerNoEntry := brokerCorpusDescription(t, "no entry lists the service account ")
	for _, tc := range []struct {
		name   string
		source Source
	}{
		{"a pod's projected token", &scriptedSource{token: "projected.service.account.token", tokenType: oauthwire.SubjectTokenTypeKubernetes,
			describe: NewProjectedToken(tokenFile).Describe()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
				return 400, map[string]any{"error": "invalid_request", "error_description": brokerNoEntry}
			})
			client, err := New(Config{BrokerURL: cipheraddr.New(broker.URL()), Key: testKey(t), Subject: tc.source, HTTP: &http.Client{Transport: ownTransport(t)}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Token(context.Background())
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.Status != 400 || refused.Code != "invalid_request" || refused.Description != brokerNoEntry {
				t.Fatalf("the refusal reads %v; want the broker's status, code and description", err)
			}
			if refused.Identity != refusedIdentity(tc.source) || !strings.Contains(err.Error(), refused.Identity) || !strings.Contains(err.Error(), brokerNoEntry) {
				t.Fatalf("the refusal reads %q, refusing %q; want it to name the machine's identity, %q, and carry the broker's words", err, refused.Identity, refusedIdentity(tc.source))
			}
			if strings.Contains(err.Error(), tokenFile) {
				t.Fatalf("the refusal reads %q: it prints the token file's path, a configured value", err)
			}
		})
	}
}
