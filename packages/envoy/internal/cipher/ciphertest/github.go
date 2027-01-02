package ciphertest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// GitHubRig uses a Cipher session to request targeted grants from the real GitHub App minter.
type GitHubRig struct {
	rig     *Rig
	session string
	key     *ecdsa.PrivateKey
}

const githubFixtureSource = "FIXTURE_GITHUB_APP"

// NewGitHubRig starts Cipher with test-only GitHub App material and two profiles of that App.
func NewGitHubRig(t *testing.T, base, appID, owner string, repositories []string) *GitHubRig {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(map[string]string{"app_id": appID, "private_key": string(pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))})
	if err != nil {
		t.Fatal(err)
	}
	profile := func(name, access string) string {
		body, err := json.Marshal(map[string]any{
			"name": name, "source": githubFixtureSource,
			"github": map[string]any{"accounts": []string{owner}, "repositories": repositories,
				"permissions": map[string]string{"contents": access, "issues": access, "pull_requests": access, "metadata": "read"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	app := secrets.GitHubApp{Base: base}
	rig := NewRig(t, WithProfiles(policytest.ProfilesFile(profile("GITHUB_READ", "read"), profile("GITHUB_WRITE", "write"))), func(c *rigConfig) {
		secret := policytest.TypeSecret(githubFixtureSource, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, string(value))
		secret.Tags[policy.TagGitHubOwners] = owner
		c.extraSecrets = append(c.extraSecrets, secret)
		c.minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: app.Mint, Metadata: app.Metadata}}
	})
	session, signing := rig.NewSession(t, rig.Operator)
	return &GitHubRig{rig: rig, session: session, key: signing}
}

// RuntimeID is the runtime session enrolled with this rig's broker.
func (g *GitHubRig) RuntimeID() string { return "session-" + g.session }

// GitHubInstallation is Cipher's released credential for one GitHub account.
type GitHubInstallation = secrets.GitHubInstallationRelease

// Mint signs repository targets and verifies that the release echoes them before using its token.
func (g *GitHubRig) Mint(ctx context.Context, name, owner string, repositories ...string) (GitHubInstallation, error) {
	locations := make([]string, len(repositories))
	for i, repo := range repositories {
		locations[i] = "https://github.com/" + owner + "/" + repo
	}
	slices.Sort(locations)
	signed, err := record.Sign(g.key, g.rig.URL, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations},
	}, "fixture GitHub operation", "", nil, time.Now())
	if err != nil {
		return GitHubInstallation{}, err
	}
	var created struct {
		Grant string `json:"grant_id"`
	}
	if err := g.post(ctx, "/v1/requests", map[string]string{"request": signed}, &created); err != nil {
		return GitHubInstallation{}, err
	}
	if created.Grant == "" {
		return GitHubInstallation{}, fmt.Errorf("Cipher did not grant the %s fixture profile", name)
	}
	var released struct {
		Values    map[string]string `json:"values"`
		Locations []string          `json:"locations"`
	}
	if err := g.post(ctx, "/v1/grants/"+created.Grant+"/values", nil, &released); err != nil {
		return GitHubInstallation{}, err
	}
	if !slices.Equal(released.Locations, locations) {
		return GitHubInstallation{}, fmt.Errorf("Cipher did not confirm the fixture's signed repository targets")
	}
	var installs secrets.GitHubInstallationsRelease
	if err := json.Unmarshal([]byte(released.Values[name]), &installs); err != nil {
		return GitHubInstallation{}, fmt.Errorf("Cipher's %s fixture release is not an installations document", name)
	}
	credential := installs.Installations[owner]
	if len(installs.Installations) != 1 || credential.Token == "" || credential.InstallationID == 0 {
		return GitHubInstallation{}, fmt.Errorf("Cipher's %s fixture release did not contain exactly the named installation", name)
	}
	return credential, nil
}

func (g *GitHubRig) post(ctx context.Context, path string, body, out any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	target := g.rig.URL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	p, err := proof.Sign(g.key, g.session, req.Method, target, time.Now())
	if err != nil {
		return err
	}
	req.Header.Set("Proof", p)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var refused struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&refused)
		return fmt.Errorf("Cipher fixture POST %s: %s (%s)", path, resp.Status, refused.Code)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
