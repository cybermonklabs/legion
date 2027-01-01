package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	wiredGroup    = "approvers@example.com"
	wiredMember   = "member@example.com"
	wiredOutsider = "outsider@example.com"
	podBearer     = "pod-" + "own"
)

// tellGroupsInDatabase writes told as the group members of the broker database at databaseURL,
// as PUT /v1/groups writes them (groups.Directory.Replace), for a broker that then starts on it.
func tellGroupsInDatabase(t *testing.T, databaseURL string, told map[string][]string) {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("open the broker database: %v", err)
	}
	defer pool.Close()
	if _, err := (&groups.Directory{Pool: pool}).Replace(t.Context(), time.Now(), told, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
}

// toldMembers is the broker's group members over a test database, told groups as main's
// PUT /v1/groups tells them (groups.Directory.Replace).
func toldMembers(t *testing.T, told map[string][]string) *groups.Directory {
	t.Helper()
	members := &groups.Directory{Pool: storetest.Open(t).Pool}
	if _, err := members.Replace(t.Context(), time.Now(), told, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	return members
}

func TestEveryDecisionSiteAdmitsAMember(t *testing.T) {
	t.Parallel()
	cfg := config.Config{PolicyConfiguration: policy.Configuration{Prefix: policytest.Prefix}, Secrets: awsSecretsConfig(t, policytest.Prefix)}
	members := toldMembers(t, map[string][]string{wiredGroup: {wiredMember}})

	local := memory.New(policytest.Secret("TEAM_TOKEN", record.GroupPrefix+wiredGroup, policy.TierAgent, "team-v1"))
	current, err := loadFirstPolicy(t.Context(), policyLoader(cfg, nil, local, policy.Profiles{}, metrics.New(), members, secrets.GitHubApp{}), metrics.New())
	if err != nil {
		t.Fatalf("loadFirstPolicy: %v", err)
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
	machine := newRequestMachine(cfg, nil, current, nil, nil, nil, nil, nil, nil, members)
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

const wiredRoster = "engineering@example.com"

func TestTheRosterGroupsAdmitAsMainWiresThem(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Secrets:       awsSecretsConfig(t, policytest.Prefix),
		PersonRosters: map[string]string{"engineering": wiredRoster}, PersonPodIssuer: "central", PersonPodAPI: "https://central.cluster.example",
		PersonPodAccount: "pod-reader@example-project.iam.gserviceaccount.com", PersonDomain: "example.com",
	}
	cfg.PolicyConfiguration = policy.Configuration{Prefix: policytest.Prefix}
	own := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podBearer})
	members := toldMembers(t, map[string][]string{wiredRoster: {wiredMember}})
	persons := newPersons(cfg, "", own, members)
	if persons == nil {
		t.Fatal("newPersons with a roster = nil, want the person pods' decision")
	}
	const account = "system:serviceaccount:engineering:agent-session"
	local := memory.New(policytest.Secret("DEEL_API_KEY", "ada@example.com", policy.TierAgent, "v1"))
	current, err := loadFirstPolicy(t.Context(), policyLoader(cfg, nil, local, policy.Profiles{}, metrics.New(), members, secrets.GitHubApp{}), metrics.New())
	if err != nil {
		t.Fatalf("loadFirstPolicy: %v", err)
	}
	check := func(when string) {
		t.Helper()
		if !persons.Admits("central", account, wiredMember) {
			t.Errorf("%s: Admits(engineering, %s) = false, want true: engineering's roster group lists them", when, wiredMember)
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
	if newPersons(config.Config{}, "", own, members) != nil {
		t.Error("newPersons with no roster is not nil, want no person pods' decision")
	}
}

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
