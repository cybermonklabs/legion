// packages/envoy/internal/cipher/api/policy_stale_test.go
// A broker process that cannot use the committed policy revision after its one catch-up load
// decides, releases and rereads nothing, and each session route says so: 503 POLICY_STALE, with
// no value.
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
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// staleServer is a broker whose policy reads its store through view, so a test holds its one
// catch-up listing, beside ahead, the policy of another replica over the same database and store,
// whose loads commit each change a test makes to the store. It serves GITHUB_APP_ADA, boxPerson's
// own App, through its own profile, and answers the github_app field of an earlier client for it,
// as gitHubAppFieldServer does, so a narrowed grant of it is released through ValuesNarrowed.
type staleServer struct {
	*gitHubAppFieldServer
	view  *policytest.StaleStore
	ahead *policy.Current
}

// staleProfiles serves GITHUB_APP_ADA to boxPerson, as oldClientProfiles does.
var staleProfiles = policytest.KindsFile(`{"name": "GITHUB_APP_ADA", "requesters": ["ada@example.com"], "github": {"accounts": ["acme", "ada"], "permissions": ` + adaPermissions + `, "value": "installations"}}`)

func newStaleServer(t *testing.T) *staleServer {
	t.Helper()
	s := &staleServer{gitHubAppFieldServer: &gitHubAppFieldServer{}}
	var loader policy.Loader
	s.testServer = newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(policytest.TypeSecret("GITHUB_APP_ADA", boxPerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		s.view = &policytest.StaleStore{Store: local}
		loader = policytest.Loader(s.view)
		loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, staleProfiles))
		cur := policytest.Bound(t, loader, d.Machine.Store, nil)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
		d.Machine.Chain = requests.NewChainVerifier(d.Machine.Store, d.PublicURL, d.Machine.Skew, cur)
		d.Machine.GitHubAppFieldRequesters = []string{boxPerson}
		d.Machine.GitHubAppFieldSecrets = []string{"GITHUB_APP_ADA"}
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubApp: {Mint: s.mint, Metadata: s.metadata}}
	})
	loader.Store = s.Secrets
	s.ahead = policytest.Bound(t, loader, s.Store, nil)
	return s
}

// behind has the other replica commit change, so the server's policy falls behind the head, and
// commit once more during the server's one catch-up listing, so that load's commit finds its start
// head moved and the server is still behind after it. The answer holds the error of that second
// commit once the listing ran it.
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

// TestAStalePolicyAnswers503PolicyStale: on each session route that decides, releases or
// rereads, a broker process behind the committed head takes its one catch-up load, during whose
// listing the other replica commits once more, so the process is still behind after it. Create
// (POST /v1/requests), Values and ValuesNarrowed (POST /v1/grants/{id}/values, with and without a
// github_app field) and the session's reread (POST /v1/secrets/{name}/reread) each answer 503
// POLICY_STALE having listed the store once: no request, no value, no mint and no grant.used row.
func TestAStalePolicyAnswers503PolicyStale(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"create", "values", "values_narrowed", "reread"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			s := newStaleServer(t)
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
			case "values_narrowed":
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
			// The reread's candidate is the server's set with the name merged, which differs from the
			// head on WORKER_TOKEN's guidance, so the reread takes the catch-up load too.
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
			case "values", "values_narrowed":
				status, raw = s.release(t, session, grantID, releaseBody)
			case "reread":
				status, raw = s.sessionReread(t, "DEEL_API_KEY")
			}
			// The catch-up listing ran the second commit before the route could answer.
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
