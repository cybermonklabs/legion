package api_test

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

type staleServer struct {
	*gitHubAppFieldServer
	view  *policytest.StaleStore
	ahead *policy.Current
}

var staleProfiles = policytest.KindsFile(`{"name": "GITHUB_APP_ADA", "requesters": ["ada@example.com"], "github": {"accounts": ["acme", "ada"], "permissions": ` + adaPermissions + `, "value": "installations"}}`)

func newStaleServer(t *testing.T) *staleServer {
	t.Helper()
	s := &staleServer{gitHubAppFieldServer: &gitHubAppFieldServer{rows: &policyrev.Rows{}}}
	var loader policy.Loader
	s.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(policytest.TypeSecret("GITHUB_APP_ADA", boxPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		s.view = &policytest.StaleStore{Store: local}
		loader = policytest.Loader(s.view)
		loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, staleProfiles))
		*s.rows = convertedRows(t, loader, []string{boxPerson}, []string{"GITHUB_APP_ADA"})
		loader.Policies = convertedSource{rows: s.rows}
		s.loader = loader
		cur := policytest.Bound(t, loader, d.Machine.Store, nil)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
		d.Machine.Chain = requests.NewChainVerifier(d.Machine.Store, d.PublicURL, d.Machine.Skew, cur)
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
	loader.Store = s.Secrets
	s.ahead = policytest.Bound(t, loader, s.Store, nil)
	return s
}

// newUnconvertedStaleServer is newStaleServer's deployment before its conversion, as the release
// before this one served it: no policy store, so the server and the other replica both serve an
// unconverted set, and the github_app field is answered from BROKER_GITHUB_APP_FIELD_REQUESTERS and
// BROKER_GITHUB_APP_FIELD_SECRETS. It fails t unless both sets are unconverted.
func newUnconvertedStaleServer(t *testing.T) *staleServer {
	t.Helper()
	s := &staleServer{gitHubAppFieldServer: &gitHubAppFieldServer{}}
	var loader policy.Loader
	s.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(policytest.TypeSecret("GITHUB_APP_ADA", boxPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		s.view = &policytest.StaleStore{Store: local}
		loader = policytest.Loader(s.view)
		loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, staleProfiles))
		loader.Configuration.GitHubAppFieldRequesters = []string{boxPerson}
		loader.Configuration.GitHubAppFieldSecrets = []string{"GITHUB_APP_ADA"}
		cur := policytest.Bound(t, loader, d.Machine.Store, nil)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
		d.Machine.Chain = requests.NewChainVerifier(d.Machine.Store, d.PublicURL, d.Machine.Skew, cur)
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
	loader.Store = s.Secrets
	s.ahead = policytest.Bound(t, loader, s.Store, nil)
	if !s.testServer.machine.Policy.Get().Unconverted() || !s.ahead.Get().Unconverted() {
		t.Fatal("a replica serves a converted set; want both unconverted, whose field the two settings answer")
	}
	return s
}

func (s *staleServer) behind(t *testing.T, change func()) <-chan error {
	t.Helper()
	change()
	if err := s.ahead.Refresh(t.Context()); err != nil {
		t.Fatalf("the other replica's load: %v", err)
	}
	if s.ahead.Get().Head.Revision == s.testServer.machine.Policy.Get().Head.Revision {
		t.Fatal("the server already publishes the other replica's revision; want it behind")
	}
	moved := make(chan error, 1)
	s.view.FirstList = func() {
		s.Secrets.Put(policytest.Secret("MOVED_AGAIN", testApprover, policy.TierAgent, "moved-again-v1"))
		moved <- s.ahead.Refresh(context.WithoutCancel(t.Context()))
	}
	return moved
}

// If this test fails because it is brittle, delete it.
func TestAStalePolicyAnswers503PolicyStale(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"create", "values", "values_narrowed", "values_narrowed_unconverted", "reread"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			newServer := newStaleServer
			if row == "values_narrowed_unconverted" {
				newServer = newUnconvertedStaleServer
			}
			s := newServer(t)
			session := s.box(t, boxPerson)
			var grantID, releaseBody string
			switch row {
			case "values":
				status, raw := s.session(t, session.key, session.id, http.MethodPost, "/v1/requests", map[string]any{"request": signAgentSecretRequest(t, session.key, s.URL, "read the token", "WORKER_TOKEN")})
				created := decode[wireCreateRequestResponse](t, raw)
				if status != http.StatusOK || created.GrantID == nil {
					t.Fatalf("POST /v1/requests for WORKER_TOKEN = %d %s; want a grant at once", status, raw)
				}
				grantID, releaseBody = *created.GrantID, `{}`
			case "values_narrowed", "values_narrowed_unconverted":
				body := bodyOf(t, "box read-only")
				status, raw := s.create(t, session, body.name, body.request)
				created := decode[wireCreateRequestResponse](t, raw)
				if status != http.StatusOK || created.GrantID == nil {
					t.Fatalf("POST /v1/requests for %s with its github_app field = %d %s; want a narrowed grant at once", body.name, status, raw)
				}
				grantID, releaseBody = *created.GrantID, body.release
				s.take()
			}
			asked, used := len(s.column(t, `select id::text from requests`)), len(s.column(t, `select id::text from audit where kind='grant.used'`))
			moved := s.behind(t, func() {
				worker, _ := s.Secrets.Get(policytest.ID("WORKER_TOKEN"))
				worker.Tags = maps.Clone(worker.Tags)
				worker.Tags[policy.TagGuidance] = "read it once"
				s.Secrets.Put(worker)
			})
			lists := s.view.ListCount.Load()
			var status int
			var raw []byte
			switch row {
			case "create":
				status, raw = s.session(t, session.key, session.id, http.MethodPost, "/v1/requests", map[string]any{"request": signAgentSecretRequest(t, session.key, s.URL, "read the token", "WORKER_TOKEN")})
			case "values", "values_narrowed", "values_narrowed_unconverted":
				status, raw = s.release(t, session, grantID, releaseBody)
			case "reread":
				status, raw = s.sessionReread(t, "DEEL_API_KEY")
			}
			select {
			case err := <-moved:
				if err != nil {
					t.Fatalf("the other replica's commit during the catch-up listing: %v", err)
				}
			default:
				t.Fatalf("the %s answered %d %s without the server's catch-up listing; want one, during which the head moved again", row, status, raw)
			}
			if reply := decode[wireError](t, raw); status != http.StatusServiceUnavailable || reply.Code != "POLICY_STALE" {
				t.Fatalf("the %s on a process still behind after its catch-up = %d %s; want 503 POLICY_STALE", row, status, raw)
			}
			for _, value := range []string{"worker-v1", "ghs_fixture", `"values"`, `"served"`, `"grant_id"`} {
				if strings.Contains(string(raw), value) {
					t.Fatalf("the %s's 503 POLICY_STALE holds %s: %s; want no value", row, value, raw)
				}
			}
			if got := s.view.ListCount.Load() - lists; got != 1 {
				t.Fatalf("the %s listed the store %d times; want its one catch-up load", row, got)
			}
			if got := len(s.column(t, `select id::text from requests`)); got != asked {
				t.Fatalf("the %s wrote %d requests; want none", row, got-asked)
			}
			if got := len(s.column(t, `select id::text from audit where kind='grant.used'`)); got != used {
				t.Fatalf("the %s wrote %d grant.used rows; want none", row, got-used)
			}
			if minted := s.take(); len(minted) != 0 {
				t.Fatalf("the %s minted %d values; want none", row, len(minted))
			}
		})
	}
}
