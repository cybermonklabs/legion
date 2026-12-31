package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// The two minted capabilities of the held-person rows, as the broker serves an approval grant
// and a results grant: each under its own airlock name, both bound to the rig's host.
const (
	heldApproveName = "TEST_APPROVE_TOKEN"
	heldResultsName = "TEST_RESULTS_TOKEN"
	heldApproveWord = "approve"
	heldMintDigest  = "4444444444444444444444444444444444444444444444444444444444444444"
)

// countedMints is the broker's minting of a minted grant's token (requests.MintedTokens), which
// counts each token it makes.
type countedMints struct{ made atomic.Int64 }

func (m *countedMints) MintGrantToken(context.Context, oauthstore.MintedGrant, string) (string, error) {
	m.made.Add(1)
	return "a-token-minted-for-the-grant", nil
}

// mintFor writes one live grant of the kind word names under digest, whose claims name person as
// the person its session acts for, and answers its placeholder.
func (g memoryMinted) mintFor(t *testing.T, word, digest, person string) string {
	t.Helper()
	held, err := placeholder.Mint(placeholder.MintedPrefix(word))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(held))
	g[hex.EncodeToString(sum[:])] = oauthstore.MintedGrant{
		ID: uuid.NewString(), PlaceholderSHA256: hex.EncodeToString(sum[:]), Session: mintedSession,
		Claims: oauthwire.Claims{Person: person}, ExpiresAt: time.Now().Add(time.Hour), EntryDigest: digest,
	}
	return held
}

// TestAMintedGrantOfAHeldPersonIsRefusedBeforeAnyMint: an approval grant and a results grant,
// read by the real broker (requests.Machine, the kinds' grants in memory), whose claims name a
// person Dispatch holds, are refused 403 MEMBERSHIP_HELD at the airlock's CONNECT. The broker
// mints no token for either and sends nothing on. R2 refuses each use at the broker of a
// credential that names a held person, through the airlock proxy among them. The control is the
// same two kinds of grant for a person Dispatch serves, which each mint one token and reach the
// service.
func TestAMintedGrantOfAHeldPersonIsRefusedBeforeAnyMint(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
	db := storetest.Open(t)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{heldPerson: projectaccess.MemberFull, servedPerson: projectaccess.MemberFull})
	client := projectaccess.New(dispatch.URL, &standInAccount{bearer: dispatch.Token}, nil)
	client.UseClock(clock.read)
	client.Keep(db, slog.New(slog.DiscardHandler), nil)
	gate := hold.New(hold.Config{Access: client, Log: slog.New(slog.DiscardHandler), Now: clock.read})
	dispatch.SetHeld(heldPerson, true)

	approvals, results := memoryMinted{}, memoryMinted{}
	mints := &countedMints{}
	rules := proxyrules.Rules{Names: []proxyrules.Binding{dpopBinding(heldApproveName, boundHost), dpopBinding(heldResultsName, boundHost)}}
	source := &dpopGrants{rolledGrants: &rolledGrants{}, rules: rules}
	source.machine.Store(&requests.Machine{
		Store:        db,
		Policy:       policytest.Current(t, memory.New()),
		MintedTokens: mints,
		MintedKey:    "the-pod-key-thumbprint",
		Minted: []requests.MintedKind{
			{Name: heldApproveName, Word: heldApproveWord, Grants: approvals, EntryDigest: heldMintDigest},
			{Name: heldResultsName, Word: oauthwire.AirlockResultsWord, Grants: results, EntryDigest: heldMintDigest},
		},
	})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r := newRuledRig(t, rules, Options{DPoPKey: key, Grants: source, Hold: gate})
	kinds := []struct {
		name   string
		word   string
		grants memoryMinted
	}{
		{"an approval grant", heldApproveWord, approvals},
		{"a results grant", oauthwire.AirlockResultsWord, results},
	}
	for _, kind := range kinds {
		held := kind.grants.mintFor(t, kind.word, heldMintDigest, heldPerson)
		got := connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(held))
		if got.status != http.StatusForbidden || got.header.Get(codeHeader) != "MEMBERSHIP_HELD" {
			t.Errorf("the CONNECT of %s of a held person = %d, %s %q (%q); want 403 MEMBERSHIP_HELD",
				kind.name, got.status, codeHeader, got.header.Get(codeHeader), got.body)
		}
	}
	if minted := mints.made.Load(); minted != 0 {
		t.Errorf("the broker minted %d token(s) for a held person's grants; want none", minted)
	}
	if seen := r.requests(); len(seen) != 0 {
		t.Fatalf("the service received %d request(s) for a held person's grants; want none", len(seen))
	}
	for _, kind := range kinds {
		served := kind.grants.mintFor(t, kind.word, heldMintDigest, servedPerson)
		answer, body := r.do(r.client(served), http.MethodPost, "https://"+boundHost+mintedPath, `{"verdict":"pass"}`, "Authorization", "DPoP "+served)
		if answer.StatusCode != http.StatusOK {
			t.Errorf("%s of a served person = %d %s (%s %q); want 200", kind.name, answer.StatusCode, body, codeHeader, answer.Header.Get(codeHeader))
		}
	}
	if minted := mints.made.Load(); minted != 2 {
		t.Errorf("the broker minted %d token(s) for a served person's two grants; want 2", minted)
	}
	if seen := r.requests(); len(seen) != 2 {
		t.Errorf("the service received %d request(s) for a served person's two grants; want 2", len(seen))
	}
}
