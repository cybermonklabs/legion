package e2e

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/entitlementwire"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The roster test's group, its two people, the account the roster's creator holds it as, the
// caller that reads the list, and the channel token: example names alone.
const (
	rosterGroup   = "team@example.com"
	leaver        = "alice@example.com"
	stayer        = "bob@example.com"
	creatorOwner  = "root-ci@example-project.iam.gserviceaccount.com"
	agentAccount  = "agent@example-project.iam.gserviceaccount.com"
	rosterReader  = "system:serviceaccount:person-namespaces:namespace-admin"
	rosterChannel = "roster-channel-token-0123456789abcdef0123456789abcdef"
)

// workspaceStand is a stand-in of the three Google APIs the entitlement view reads: Cloud
// Identity's lookup and its full membership list of rosterGroup, the Reports API's watch and
// channel stop. members is who the list holds now; reads counts the membership lists.
type workspaceStand struct {
	mu      sync.Mutex
	members []string
	reads   int
}

func (s *workspaceStand) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/groups:lookup" && r.URL.Query().Get("groupKey.id") == rosterGroup:
		_ = json.NewEncoder(w).Encode(map[string]string{"name": "groups/team"})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/groups/team/memberships":
		s.mu.Lock()
		s.reads++
		var memberships []map[string]any
		for _, member := range s.members {
			memberships = append(memberships, map[string]any{
				"name": "groups/team/memberships/" + strings.Split(member, "@")[0], "preferredMemberKey": map[string]string{"id": member},
				"roles": []map[string]string{{"name": "MEMBER"}}, "type": "USER",
			})
		}
		s.mu.Unlock()
		// The roster's creator is its owner, and so a member; an agent's account is a member too.
		// Neither is a person.
		memberships = append(memberships,
			map[string]any{"name": "groups/team/memberships/root-ci", "preferredMemberKey": map[string]string{"id": creatorOwner},
				"roles": []map[string]string{{"name": "OWNER"}, {"name": "MEMBER"}}, "type": "USER"},
			map[string]any{"name": "groups/team/memberships/agent", "preferredMemberKey": map[string]string{"id": agentAccount},
				"roles": []map[string]string{{"name": "MEMBER"}}, "type": "SERVICE_ACCOUNT"})
		_ = json.NewEncoder(w).Encode(map[string]any{"memberships": memberships})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/admin/reports/v1/activity/users/all/applications/") && strings.HasSuffix(r.URL.Path, "/watch"):
		var channel struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&channel)
		_ = json.NewEncoder(w).Encode(map[string]string{"kind": "api#channel", "id": channel.ID, "resourceId": "resource-" + channel.ID,
			"expiration": strconv.FormatInt(time.Now().Add(6*time.Hour).UnixMilli(), 10)})
	case r.Method == http.MethodPost && r.URL.Path == "/admin/reports_v1/channels/stop":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, `{"error":{"code":404,"status":"NOT_FOUND"}}`, http.StatusNotFound)
	}
}

// TestALeaverIsRefusedOnceTheRosterPushNamesTheirGroup drives the entitlement view through the
// broker's HTTP surface, wired as cmd/cipherd wires it: the view at the hold gate and its two
// routes. Two people of the roster group each log a machine in and enroll a session; the roster's
// creator and an agent's account are members too and are listed as no person. The group then drops
// the leaver, and a push naming the group reaches the receiver: the view reads the group again,
// and the leaver's next request is refused 403 NOT_ENTITLED by the gate while everything they hold
// is still live (the end is held back until then); then everything the leaver held is ended once
// (their machine login revoked), the list no longer names them, and the stayer is served
// throughout. A push with another token reads nothing.
//
// Control: a gate that skips the view serves the leaver's request while the end is held back, and
// the test fails naming the answer.
func TestALeaverIsRefusedOnceTheRosterPushNamesTheirGroup(t *testing.T) {
	stand := &workspaceStand{members: []string{leaver, stayer}}
	google := httptest.NewServer(http.HandlerFunc(stand.serve))
	t.Cleanup(google.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	// endAllowed holds the view's end of a leaver until the test has seen the gate refuse them.
	endAllowed, ending := make(chan struct{}), make(chan string, 4)

	ts := newE2EServerWith(t, e2eOptions{
		secrets: []memory.Secret{
			policytest.Secret("LEAVER_TOKEN", leaver, policy.TierAgent, "leaver-v1"),
			policytest.Secret("STAYER_TOKEN", stayer, policy.TierAgent, "stayer-v1"),
		},
		entitlement: func(enr *enroll.Service, publicURL string) *entitlement.View {
			view, err := entitlement.New(entitlement.Config{
				Groups:  []entitlement.GroupSpec{{Address: rosterGroup}},
				Holders: enr.PeopleHolding,
				Source:  oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "reader-token"}),
				HTTP:    google.Client(), CloudIdentityURL: google.URL, DirectoryURL: google.URL,
				ReceiverURL: publicURL + "/v1/entitlement/notifications", ChannelToken: rosterChannel,
				OnEnded: func(ctx context.Context, person string) {
					ending <- person
					select {
					case <-endAllowed:
					case <-ctx.Done():
						return
					}
					if _, err := enr.EndPerson(ctx, person, "broker:entitlement-ended", "their roster membership ended"); err != nil {
						t.Errorf("EndPerson(%s): %v", person, err)
					}
				},
			})
			if err != nil {
				t.Fatalf("entitlement.New: %v", err)
			}
			view.Start(ctx)
			view.WaitFirstRead(ctx)
			return view
		},
		entitlementCallers: map[identity.Account]api.EntitlementCaller{
			ciphertest.ClusterAccount(t, rosterReader): {Name: "namespace-admin", Roster: true},
		},
	})
	reader := ts.accountToken(t, rosterReader)
	list := func() entitlementwire.List {
		status, body := ts.req(t, http.MethodGet, entitlementwire.ListPath, map[string]string{"Authorization": "Bearer " + reader}, nil)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d %s; want 200", entitlementwire.ListPath, status, body)
		}
		return decode[entitlementwire.List](t, body)
	}
	people := func(l entitlementwire.List) []string {
		var named []string
		for _, p := range l.People {
			named = append(named, p.Person)
		}
		return named
	}
	if got := people(list()); !slices.Equal(got, []string{leaver, stayer}) {
		t.Fatalf("the list names %v; want the two people alone, and neither the roster's creator nor the agent's account", got)
	}

	leaverSession, leaverKey := ts.loginAndEnroll(t, leaver, "leaver-box")
	stayerSession, stayerKey := ts.loginAndEnroll(t, stayer, "stayer-box")
	request := func(session string, key *ecdsa.PrivateKey, name string) (int, []byte) {
		return ts.session(t, key, session, http.MethodPost, "/v1/requests",
			map[string]any{"request": signAgentSecretRequest(t, key, ts.URL, "roster test", name), "session_id": nil})
	}
	for _, c := range []struct {
		person, session, name string
		key                   *ecdsa.PrivateKey
	}{{leaver, leaverSession, "LEAVER_TOKEN", leaverKey}, {stayer, stayerSession, "STAYER_TOKEN", stayerKey}} {
		if status, body := request(c.session, c.key, c.name); status != http.StatusOK && status != http.StatusCreated {
			t.Fatalf("%s's request while entitled = %d %s; want it granted", c.person, status, body)
		}
	}
	digest := list().Digest

	stand.mu.Lock()
	stand.members = []string{stayer}
	readsBefore := stand.reads
	stand.mu.Unlock()
	push := func(token string) int {
		activity := `{"kind":"admin#reports#activity","id":{"time":"2026-12-17T09:00:00.000Z","uniqueQualifier":"1","applicationName":"admin","customerId":"C0example"},` +
			`"actor":{"email":"admin@example.com"},"events":[{"type":"GROUP_SETTINGS","name":"REMOVE_GROUP_MEMBER","parameters":[` +
			`{"name":"USER_EMAIL","value":"` + leaver + `"},{"name":"GROUP_EMAIL","value":"` + rosterGroup + `"}]}]}`
		request, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/entitlement/notifications", strings.NewReader(activity))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Goog-Channel-ID", "roster-channel")
		request.Header.Set("X-Goog-Channel-Token", token)
		request.Header.Set("X-Goog-Resource-State", "REMOVE_GROUP_MEMBER")
		request.Header.Set("X-Goog-Message-Number", "2")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}
	if status := push("not-the-channel-token-0123456789abcdef0123456789ab"); status != http.StatusForbidden {
		t.Fatalf("a push with another token = %d; want 403", status)
	}
	stand.mu.Lock()
	readsAfterForged := stand.reads
	stand.mu.Unlock()
	if readsAfterForged != readsBefore {
		t.Fatalf("a push with another token read the group %d times; want no read", readsAfterForged-readsBefore)
	}
	if status := push(rosterChannel); status != http.StatusOK {
		t.Fatalf("the push = %d; want 200", status)
	}

	if person := testwait.Receive(t, "the view's end of the leaver once the push made it read the group", ending); person != leaver {
		t.Fatalf("the view ended %s; want the leaver %s", person, leaver)
	}
	status, body := request(leaverSession, leaverKey, "LEAVER_TOKEN")
	if code := decode[struct {
		Code string `json:"code"`
	}](t, body).Code; status != http.StatusForbidden || code != "NOT_ENTITLED" {
		t.Fatalf("the leaver's request after the push, with their logins still live = %d %s; want 403 NOT_ENTITLED from the gate", status, body)
	}
	close(endAllowed)
	testwait.Until(t, "the leaver's machine login revoked once the view ended them", func() (bool, bool) {
		var live int
		if err := ts.Store.Pool.QueryRow(context.Background(), `select count(*) from launcher_credentials where operator = $1 and revoked_at is null`, leaver).Scan(&live); err != nil {
			t.Fatal(err)
		}
		return live == 0, live == 0
	})
	if status, body := request(leaverSession, leaverKey, "LEAVER_TOKEN"); status < 400 {
		t.Fatalf("the leaver's request once their logins ended = %d %s; want a refusal", status, body)
	}
	if status, body := request(stayerSession, stayerKey, "STAYER_TOKEN"); status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("the stayer's request after the push = %d %s; want it granted", status, body)
	}
	after := list()
	if got := people(after); !slices.Equal(got, []string{stayer}) || after.Digest == digest {
		t.Fatalf("the list after the push names %v with digest %s (before %s); want the stayer alone, under a new digest", got, after.Digest, digest)
	}
}
