package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The group, its member, an outsider and the reader account of the wiring test: example names
// alone, since the repository is public. readerBearer is the reader account's token the IAM
// stand-in mints, and podBearer the pod's own credential; neither is a credential.
const (
	wiredGroup    = "approvers@example.com"
	wiredMember   = "member@example.com"
	wiredOutsider = "outsider@example.com"
	wiredReader   = "group-reader@example-project.iam.gserviceaccount.com"
	readerBearer  = "reader-" + "minted"
	podBearer     = "pod-" + "own"
)

// groupStands are stand-ins of IAM's generateAccessToken, answering the reader account's token,
// and of the Directory's members.list, answering wiredMember as the one member of wiredGroup when
// it is asked with that token, a fifth of a second after it is asked: slow enough that a boot that
// did not wait for its first reads would serve before them.
func groupStands(t *testing.T) (iam, directory *httptest.Server) {
	t.Helper()
	iam = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects/-/serviceAccounts/"+wiredReader+":generateAccessToken" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": readerBearer, "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	t.Cleanup(iam.Close)
	directory = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+readerBearer || r.URL.Path != "/admin/directory/v1/groups/"+wiredGroup+"/members" {
			http.Error(w, `{"error":{"code":403,"errors":[{"reason":"forbidden"}]}}`, http.StatusForbidden)
			return
		}
		time.Sleep(200 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]string{{"email": wiredMember, "type": "USER", "role": "MEMBER"}}})
	}))
	t.Cleanup(directory.Close)
	return iam, directory
}

// TestEveryDecisionSiteAdmitsAMember boots the broker's decision sites as main wires them — the
// group reader (newGroupReader), the policy's loader (policyLoader), the first load
// (loadFirstPolicy) and the request machine with its chain check (newRequestMachine), which the
// approval page reads its group reader from — with the reader at stand-ins that list one member,
// and asks each site about that member and an outsider: the group is read when the first load
// returns, since the boot waits for its first reads; the policy gives the member the group's
// agent-tier secret at once and asks the group for the outsider's; record.MayDecide on the
// policy's groups admits the member alone; the machine lists the group for the member alone; its
// chain check admits the member alone.
func TestEveryDecisionSiteAdmitsAMember(t *testing.T) {
	t.Parallel()
	iam, directory := groupStands(t)
	cfg := config.Config{PolicyConfiguration: policy.Configuration{Prefix: policytest.Prefix}, Secrets: awsSecretsConfig(t, policytest.Prefix), DirectoryURL: directory.URL, DirectoryAccount: wiredReader}
	reader := newGroupReader(cfg, iam.URL, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer}))

	local := memory.New(policytest.Secret("TEAM_TOKEN", record.GroupPrefix+wiredGroup, policy.TierAgent, "team-v1"))
	current, err := loadFirstPolicy(t.Context(), policyLoader(cfg, nil, local, policy.Profiles{}, metrics.New(), reader, secrets.GitHubApp{}), reader, metrics.New(), firstGroupReadsWait)
	if err != nil {
		t.Fatalf("loadFirstPolicy: %v", err)
	}
	if _, fresh := reader.Membership(wiredGroup, ""); !fresh {
		t.Fatal("the first load returned before the group read it started had ended")
	}

	set := current.Get()
	for _, c := range []struct {
		login string
		want  string
	}{{wiredMember, policy.Automatic}, {wiredOutsider, policy.Approval}} {
		if d, err := set.Evaluate("TEAM_TOKEN", policy.Requester{Operator: c.login}); err != nil || d.Outcome != c.want {
			t.Errorf("the policy's Evaluate(TEAM_TOKEN, %s) = %+v, %v; want %s", c.login, d, err, c.want)
		}
	}
	approver := record.GroupPrefix + wiredGroup
	machine := newRequestMachine(cfg, nil, current, nil, nil, nil, nil, nil, nil, reader)
	for _, c := range []struct {
		login string
		want  bool
	}{{wiredMember, true}, {strings.ToUpper(wiredMember), true}, {wiredOutsider, false}} {
		sites := map[string]bool{
			"the policy's groups (record.MayDecide)": record.MayDecide(record.KindAgentSecret, approver, "", c.login, set.Groups()),
			"the request machine (GroupsOf)":         machine.Groups != nil && slices.Equal(machine.Groups.GroupsOf(c.login), []string{wiredGroup}),
			"the machine's chain check":              record.MayDecide(record.KindAgentSecret, approver, "", c.login, machine.Chain.Groups),
		}
		for site, got := range sites {
			if got != c.want {
				t.Errorf("%s admits %s: %v, want %v", site, c.login, got, c.want)
			}
		}
	}
}

// The roster group, the group it holds and that group's member, of the roster wiring test.
const (
	wiredRoster       = "engineering@example.com"
	wiredTeam         = "team@example.com"
	wiredNestedMember = "nested@example.com"
)

// TestTheRosterGroupsAreReadAsMainWiresThem boots the reader, the person pods' decision, the
// policy's loader and the first load as main wires them (newGroupReader, newPersons, policyLoader,
// loadFirstPolicy), with BROKER_PERSON_ROSTER_GROUPS naming engineering's roster group and no
// secret naming any group. The Directory stand-in lists wiredNestedMember in the roster group only
// among its derived members, through the group it holds. The first load reads the roster group,
// though no secret names it, so the decision admits the nested member as a person's pod of
// engineering and nobody else; a full reload names it again, so it is still read and still admits
// the member.
func TestTheRosterGroupsAreReadAsMainWiresThem(t *testing.T) {
	t.Parallel()
	iam, _ := groupStands(t)
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+readerBearer || r.URL.Path != "/admin/directory/v1/groups/"+wiredRoster+"/members" {
			http.Error(w, `{"error":{"code":403,"errors":[{"reason":"forbidden"}]}}`, http.StatusForbidden)
			return
		}
		members := []map[string]string{{"email": wiredTeam, "type": "GROUP", "role": "MEMBER"}}
		if r.URL.Query().Get("includeDerivedMembership") == "true" {
			members = append(members, map[string]string{"email": wiredNestedMember, "type": "USER", "role": "MEMBER"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"members": members})
	}))
	t.Cleanup(directory.Close)
	cfg := config.Config{
		Secrets: awsSecretsConfig(t, policytest.Prefix), DirectoryURL: directory.URL, DirectoryAccount: wiredReader,
		PersonRosters: map[string]string{"engineering": wiredRoster}, PersonPodIssuer: "central", PersonPodAPI: "https://central.cluster.example",
		PersonPodAccount: "pod-reader@example-project.iam.gserviceaccount.com", PersonDomain: "example.com",
	}
	cfg.PolicyConfiguration = policy.Configuration{Prefix: policytest.Prefix}
	own := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer})
	reader := newGroupReader(cfg, iam.URL, own)
	persons := newPersons(cfg, iam.URL, own, reader)
	if persons == nil {
		t.Fatal("newPersons with a roster = nil, want the person pods' decision")
	}
	const account = "system:serviceaccount:engineering:agent-session"
	local := memory.New(policytest.Secret("DEEL_API_KEY", "ada@example.com", policy.TierAgent, "v1"))
	current, err := loadFirstPolicy(t.Context(), policyLoader(cfg, nil, local, policy.Profiles{}, metrics.New(), reader, secrets.GitHubApp{}), reader, metrics.New(), firstGroupReadsWait)
	if err != nil {
		t.Fatalf("loadFirstPolicy: %v", err)
	}
	check := func(when string) {
		t.Helper()
		if !persons.Admits("central", account, wiredNestedMember) {
			t.Errorf("%s: Admits(engineering, %s) = false, want true: engineering's roster group holds them through %s", when, wiredNestedMember, wiredTeam)
		}
		if persons.Admits("central", account, wiredOutsider) {
			t.Errorf("%s: Admits(engineering, %s) = true, want false: the roster group does not list them", when, wiredOutsider)
		}
	}
	check("after the first load")
	if err := current.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	check("after a full reload")
	if newPersons(config.Config{}, iam.URL, own, reader) != nil {
		t.Error("newPersons with no roster is not nil, want no person pods' decision")
	}
}

// TestAnAccountASettingNamesIsNoPersonsPodAsMainWiresIt: newPersons, as main builds it, holds each
// account BROKER_SERVICES, BROKER_SERVICE_LOGINS or BROKER_POD_OPERATORS names apart: a role
// namespace's agent-session that one of them names is no person's pod's, and the reason names the
// setting. The control: with no setting naming it, the same account is a person's pod's.
func TestAnAccountASettingNamesIsNoPersonsPodAsMainWiresIt(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:engineering:agent-session"
	base := config.Config{
		PersonRosters: map[string]string{"engineering": wiredRoster}, PersonPodIssuer: "central", PersonPodAPI: "https://central.cluster.example",
		PersonPodAccount: "pod-reader@example-project.iam.gserviceaccount.com", PersonDomain: "example.com",
	}
	own := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer})
	if persons := newPersons(base, "", own, nil); !persons.Rostered("central", account) {
		t.Fatalf("Rostered(%s) with no setting naming it = false, want true: %s", account, persons.NotRostered("central", account))
	}
	for _, row := range []struct {
		setting string
		set     func(c *config.Config)
	}{
		{"BROKER_SERVICES", func(c *config.Config) { c.ServicesByAccount = map[string]string{account: "legion-daemon"} }},
		{"BROKER_SERVICE_LOGINS", func(c *config.Config) {
			c.ServiceLogins = map[string]enroll.ServiceLogin{account: {Service: "legion-daemon", Issuers: []string{"central"}}}
		}},
		{"BROKER_POD_OPERATORS", func(c *config.Config) { c.PodOperators = map[string]string{account: "ada@example.com"} }},
	} {
		cfg := base
		row.set(&cfg)
		persons := newPersons(cfg, "", own, nil)
		if persons.Rostered("central", account) {
			t.Errorf("Rostered(%s) with %s naming it = true, want false", account, row.setting)
		}
		if reason := persons.NotRostered("central", account); !strings.Contains(reason, row.setting) {
			t.Errorf("NotRostered(%s) with %s naming it = %q, want it to name %s", account, row.setting, reason, row.setting)
		}
	}
}
