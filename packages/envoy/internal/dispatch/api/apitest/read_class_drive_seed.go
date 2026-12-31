//go:build testhooks

package apitest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	DrivePerson         = "ada@example.com"
	DriveSession        = "ses_d71e0a5b3c9f"
	DriveUntiedSession  = "ses_4a8c2e6f0b1d"
	DriveProject        = "DRV"
	DriveRelatedProject = "RELB"
	DriveRepo           = "acme/widgets"
	DriveSpecRepo       = "legion/arch"
	DriveWindowRepo     = "acme/gadgets"
	DriveWindowCap      = 2
	DriveSessionsJSON   = `[{"session_id":"` + DriveSession + `","title":"The drive's session","roles":["implementer"],` +
		`"capabilities":["aside","btw","steer"],"state":"live","last_seen":1763600000000}]`
)

const V1SampleSize = 30

func DriveRepository(i int) (owner, repo string) {
	if i == 0 {
		owner, repo, _ := strings.Cut(DriveRepo, "/")
		return owner, repo
	}
	return fmt.Sprintf("org-%02d", i), fmt.Sprintf("repo-%02d", i)
}

func DriveWindowRepository(i int) (owner, repo string) {
	if i == 0 {
		owner, repo, _ := strings.Cut(DriveWindowRepo, "/")
		return owner, repo
	}
	return fmt.Sprintf("org-%02d", i), fmt.Sprintf("gadgets-%02d", i)
}

type DriveKeys struct {
	AppPEM string
	Caller []byte
}

func NewDriveKeys(t *testing.T) DriveKeys {
	t.Helper()
	caller, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the caller's key: %v", err)
	}
	encoded, err := x509.MarshalECPrivateKey(caller)
	if err != nil {
		t.Fatalf("marshal the caller's key: %v", err)
	}
	return DriveKeys{
		AppPEM: FixtureAppPEM(t),
		Caller: encoded,
	}
}

const DriveSourceMap = "index-drive.js.map"

type DriveMachineTokens struct {
	ReadOnly, Writer             string
	ReadOnlyAnswer, WriterAnswer ciphertoken.Introspection
}

func LinkGitHubAccount(t *testing.T, database *store.Store, person string, principal auth.Principal, access, refresh string) {
	t.Helper()
	ctx := context.Background()
	connections := store.NewGitHubConnections(database.Pool, TestSigningKey)
	nonce := uuid.NewString()
	if err := connections.StartLink(ctx, nonce, person, principal, time.Hour); err != nil {
		t.Fatalf("start the link of %s's GitHub account: %v", person, err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, person, principal, time.Hour)
	if err != nil {
		t.Fatalf("claim the link of %s's GitHub account: %v", person, err)
	}
	tokens := githuboauth.Tokens{AccessToken: access, RefreshToken: refresh, AccessExpiresIn: time.Hour, RefreshExpiresIn: PastTheRun}
	if err := connections.CompleteLink(ctx, claim, githuboauth.User{ID: 7001, Login: person + "-on-github"}, tokens, nil); err != nil {
		t.Fatalf("complete the link of %s's GitHub account: %v", person, err)
	}
}

const ReadProbeTask = "read-probe"

const DriveSpec = "# The drive\n\n" +
	":::requirement{#r1}\nThe issue page lists every open ask.\n:::\n\n" +
	"A paragraph the anchors quote: before the cut, and after it.\n\n" +
	"- [ ] A task of the spec\n"

func DriveSampleIdentity(i int) (project, session, person string) {
	if i == 0 {
		return DriveProject, DriveSession, DrivePerson
	}
	return fmt.Sprintf("DRV%02d", i), fmt.Sprintf("ses_%012x", i), fmt.Sprintf("drive%02d@example.com", i)
}
