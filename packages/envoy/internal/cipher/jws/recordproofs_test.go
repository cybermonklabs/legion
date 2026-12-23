//go:build recordproofs

package jws_test

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/jws/jwstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

var proofFixturesOut = flag.String("out", "", "directory for explicitly recorded synthetic proof serialization fixtures")

// TestRecordProofSerializationFixtures runs only with the recordproofs build tag and an explicit
// output directory. Normal authentication and ordinary tests never acquire recording behavior.
func TestRecordProofSerializationFixtures(t *testing.T) {
	if *proofFixturesOut == "" {
		t.Fatal("set -out to a fixture directory under $TMPDIR")
	}
	provenance, err := os.ReadFile("testdata/provenance.json")
	if err != nil {
		t.Fatal(err)
	}
	var source struct {
		FixtureKind    string `json:"fixture_kind"`
		GoJoseVersion  string `json:"go_jose_version"`
		CaptureCommand string `json:"capture_command"`
	}
	if err := json.Unmarshal(provenance, &source); err != nil {
		t.Fatal(err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1794796065, 0).UTC()
	perCall, err := proof.Sign(key, "example-enrollment", "POST", "https://secrets.example/v1/requests", now)
	if err != nil {
		t.Fatal(err)
	}
	request, err := record.Sign(key, "https://secrets.example", []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "devbox.example"},
	}, "log in the example machine", "ada@example.com", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	// dpopProofAt is private to oauth_test. Reuse the real client signer with the same claims
	// and protected header instead of exporting that test helper or copying its signing code.
	dpop, err := dpopproof.SignAt(key, "POST", "https://secrets.example/v1/oauth/token", "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	issuer := oidctest.New(t)
	issuerKey := oidctest.NewKey(t, "example-issuer-key")
	idToken := issuer.Mint(t, issuerKey, map[string]any{
		"iss": "https://issuer.example", "sub": "example-person", "aud": "example-client",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "email": "Ada@Example.com",
		"email_verified": true, "hd": "example.com",
	})
	connectionSource, err := os.ReadFile("../../ciphertoken/testdata/connection-proof-go.json")
	if err != nil {
		t.Fatal(err)
	}
	var connection struct {
		Segments []string `json:"proof_segments"`
	}
	if err := json.Unmarshal(connectionSource, &connection); err != nil {
		t.Fatal(err)
	}
	if len(connection.Segments) != 3 {
		t.Fatal("the connection-proof source has no three-segment proof")
	}
	if err := os.MkdirAll(*proofFixturesOut, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(*proofFixturesOut, "provenance.json"), provenance, 0600); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		name, producer, compact string
	}{
		{"session-proof", "packages/envoy/internal/cipher/proof.Sign", perCall},
		{"request-object", "packages/envoy/internal/cipher/record.Sign", request},
		{"dpop-proof", "packages/envoy/internal/dpopproof.SignAt (oauth_test.dpopProofAt shape)", dpop},
		{"id-token", "packages/envoy/internal/oidc/oidctest.Issuer.Mint", idToken},
		{"connection-proof", "packages/envoy/internal/ciphertoken/testdata/connection-proof-go.json (cipherclient.ConnectionProof)", strings.Join(connection.Segments, ".")},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			signed, err := jose.ParseSignedCompact(fixture.compact, []jose.SignatureAlgorithm{jose.ES256, jose.RS256})
			if err != nil {
				t.Fatalf("parse the producer's compact object: %v", err)
			}
			flattened := signed.FullSerialize()
			var fields struct {
				Protected string `json:"protected"`
				Payload   string `json:"payload"`
				Signature string `json:"signature"`
			}
			if err := json.Unmarshal([]byte(flattened), &fields); err != nil {
				t.Fatal(err)
			}
			segments := strings.Split(fixture.compact, ".")
			if len(segments) != 3 || fields.Protected != segments[0] || fields.Payload != segments[1] || fields.Signature != segments[2] {
				t.Fatal("FullSerialize changed the compact object's signed segments")
			}
			forms := jwstest.JSONSerializations(t, fixture.compact)
			captured := struct {
				Producer        string          `json:"producer"`
				FixtureKind     string          `json:"fixture_kind"`
				GoJoseVersion   string          `json:"go_jose_version"`
				CaptureCommand  string          `json:"capture_command"`
				CompactSegments []string        `json:"compact_segments"`
				Flattened       json.RawMessage `json:"flattened"`
				General         json.RawMessage `json:"general"`
			}{fixture.producer, source.FixtureKind, source.GoJoseVersion, source.CaptureCommand, segments, json.RawMessage(flattened), json.RawMessage(forms["general JSON"])}
			raw, err := json.MarshalIndent(captured, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(*proofFixturesOut, fixture.name+".json"), append(raw, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
		})
	}
}
