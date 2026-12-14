package tmux

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// A spawn whose gh bundle mint the App refuses for good stops before the pane opens
// (mintGitHubCredential) and tells the project's controller once: the refusal is the stop's to
// tell, so the one launch is one telling. The runtime's bundles are the daemon's own
// (appauth.GitHubBundles) over a real App token manager whose GitHub stand-in lists the implement
// App installed on acme alone, as installation 77, grants that installation every permission the
// role asks for, and answers its token exchange 403, so what reaches the stop is the manager's own
// answer.
func TestASpawnStoppedByARefusedBundleMintTellsTheControllerOnce(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			fmt.Fprint(w, `[{"id":77,"account":{"login":"acme"}}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations/77":
			fmt.Fprint(w, `{"id":77,"permissions":{"actions":"write","attestations":"read","checks":"write","contents":"write","issues":"write","metadata":"read","pull_requests":"write","security_events":"write","statuses":"write","workflows":"write"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
			http.Error(w, `{"message":"installation cannot mint a token"}`, http.StatusForbidden)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	privateKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	quiet := slog.New(slog.DiscardHandler)
	// The launch tells from its own goroutine, this test's, so the record needs no lock.
	var told []*fault.Error
	apps := appauth.New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: privateKey},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: privateKey},
	}, appauth.Options{BaseURL: github.URL, HTTPClient: github.Client(), Log: quiet,
		TellRefusal: func(_ context.Context, refusal *fault.Error) { told = append(told, refusal) }})
	repo := ghrepo.MustParse("acme/widgets")
	f := newFakeServerRuntimeWith(t, nil, quiet, func(o *Options) {
		o.GitHubBundles = appauth.GitHubBundles(apps, servesOneOf(repo), ghrepo.Renames{}, nil, nil, appauth.RoleApps{}, quiet)
	})
	spec := f.spec(t, claim.RoleImplementer)

	_, err = f.Spawn(context.Background(), spec)
	var refused *appauth.AnswerError
	if !errors.As(err, &refused) || refused.Answer.Status != http.StatusForbidden || !strings.Contains(err.Error(), "write the github credential") {
		t.Fatalf("Spawn = %v, want it stopped writing the github credential on the App's refused token exchange", err)
	}
	if len(told) != 1 {
		t.Fatalf("the controller was told %d refusals %v, want one for the one launch", len(told), told)
	}
	if got := told[0]; got.Boundary != fault.GitHubBoundary || got.Op != fault.GitHubExchange || got.Class != fault.Permanent || got.Code != "403" {
		t.Fatalf("the controller was told %s, want GitHub's permanent 403 to %s", got.Label(), fault.GitHubExchange)
	}
	if len(f.argvs) != 0 {
		t.Errorf("the stopped launch ran tmux: %q", f.argvs)
	}
}
