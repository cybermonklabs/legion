package policy_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// The groups and people of the group tests: example.com names alone, since the repository is
// public.
const (
	approversGroup = "approvers@example.com"
	approversOwner = record.GroupPrefix + approversGroup
	reviewersGroup = "reviewers@example.com"
	reviewersOwner = record.GroupPrefix + reviewersGroup
	groupMember    = "member@example.com"
	groupOutsider  = "outsider@example.com"
)

// loadOnly loads store's namespace once, with the services registered.
func loadOnly(t *testing.T, store *memory.Store, services ...string) *policy.Set {
	t.Helper()
	set, err := policytest.Loader(store, services...).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return set
}

// TestTheOwnerTagTakesAGroup: an owner tag group:<address> loads, the secret is served with that
// owner, and the set answers it as group-owned; a person's secret is not.
// If this test fails because it is brittle, delete it.
func TestTheOwnerTagTakesAGroup(t *testing.T) {
	set := loadOnly(t, memory.New(
		policytest.Secret("TEAM_KEY", approversOwner, policy.TierHuman, "v"),
		policytest.Secret("DEEL_API_KEY", "ada@example.com", policy.TierHuman, "v"),
	))
	secret, served := set.Secrets["TEAM_KEY"]
	if !served || secret.Owner != approversOwner {
		t.Fatalf("TEAM_KEY = %+v, served %v, refused %v; want served with owner %s", secret, served, set.Refused, approversOwner)
	}
	if !set.GroupOwned("TEAM_KEY") || set.GroupOwned("DEEL_API_KEY") || set.GroupOwned("NO_SUCH_KEY") {
		t.Fatalf("GroupOwned: TEAM_KEY %v, DEEL_API_KEY %v, NO_SUCH_KEY %v; want true, false, false",
			set.GroupOwned("TEAM_KEY"), set.GroupOwned("DEEL_API_KEY"), set.GroupOwned("NO_SUCH_KEY"))
	}
	if !policy.ValidGroupOwner(approversOwner) || policy.ValidGroupOwner(approversGroup) {
		t.Fatalf("ValidGroupOwner: %q %v, %q %v; want true, false", approversOwner, policy.ValidGroupOwner(approversOwner), approversGroup, policy.ValidGroupOwner(approversGroup))
	}
}

// TestMalformedGroupEntriesAreRefused: a group entry with no address, an uppercase address, or no
// @ is refused as a malformed owner and as a malformed requester, never read as a person or a
// service.
func TestMalformedGroupEntriesAreRefused(t *testing.T) {
	for _, entry := range []string{"group:", "group:Upper@example.com", "group:nobody"} {
		owned := policytest.Secret("TEAM_KEY", entry, policy.TierHuman, "v")
		listed := policytest.ListedSecret("LISTED_KEY", policy.OwnerShared, policy.TierHuman, entry, "v")
		set := loadOnly(t, memory.New(owned, listed), "nobody")
		if got := set.Refused[policytest.ID("TEAM_KEY")].Reason; got != policy.ReasonOwnerTagMalformed {
			t.Errorf("owner %q: refused %q, want %s", entry, got, policy.ReasonOwnerTagMalformed)
		}
		if got := set.Refused[policytest.ID("LISTED_KEY")].Reason; got != policy.ReasonRequestersMalformed {
			t.Errorf("requesters %q: refused %q, want %s", entry, got, policy.ReasonRequestersMalformed)
		}
		if _, err := policy.ParseRequesterShapes(entry); err == nil {
			t.Errorf("ParseRequesterShapes(%q) = nil error, want it refused", entry)
		}
		if policy.ValidGroupOwner(entry) {
			t.Errorf("ValidGroupOwner(%q) = true, want false", entry)
		}
	}
}

// TestSplitRequestersNeverAnswersAGroupAsAPerson: a group entry holds an @, and SplitRequesters
// answers it as a group, never as a person.
// If this test fails because it is brittle, delete it.
func TestSplitRequestersNeverAnswersAGroupAsAPerson(t *testing.T) {
	people, services, groups := policy.SplitRequesters("ada@example.com " + approversOwner + " legion-daemon " + reviewersOwner)
	if !slices.Equal(people, []string{"ada@example.com"}) || !slices.Equal(services, []string{"legion-daemon"}) || !slices.Equal(groups, []string{approversOwner, reviewersOwner}) {
		t.Fatalf("SplitRequesters = people %v, services %v, groups %v; want [ada@example.com], [legion-daemon], [%s %s]", people, services, groups, approversOwner, reviewersOwner)
	}
	if canonical, err := policy.ParseRequesterShapes(approversOwner + " ada@example.com"); err != nil || canonical != "ada@example.com "+approversOwner {
		t.Fatalf("ParseRequesterShapes = %q, %v; want the two entries, sorted", canonical, err)
	}
}

// TestRequesterRuleHoldsAGroupOwnedServiceAccountSecretToItsGroup: a google-service-account secret
// a group owns is valid when its requesters name that group once and no person, beside services at
// human tier; another group, a person, a second group or a service at agent tier is refused, and a
// person owner's list names no group.
// If this test fails because it is brittle, delete it.
func TestRequesterRuleHoldsAGroupOwnedServiceAccountSecretToItsGroup(t *testing.T) {
	owned := func(tier, requesters string) policy.TagSet {
		return policy.TagSet{Type: policy.TypeGoogleServiceAccount, Owner: approversOwner, Tier: tier, Requesters: requesters, MaxGrant: time.Hour}
	}
	for _, c := range []struct {
		name string
		set  policy.TagSet
		want policy.RequesterFault
	}{
		{"its group once", owned(policy.TierHuman, approversOwner), policy.RequesterFaultNone},
		{"its group once, at agent tier", owned(policy.TierAgent, approversOwner), policy.RequesterFaultNone},
		{"its group and a service, at human tier", owned(policy.TierHuman, approversOwner+" legion-daemon"), policy.RequesterFaultNone},
		{"another group", owned(policy.TierHuman, reviewersOwner), policy.RequesterFaultNotTheOwnerGroupOnce},
		{"its group and another", owned(policy.TierHuman, approversOwner+" "+reviewersOwner), policy.RequesterFaultNotTheOwnerGroupOnce},
		{"a person", owned(policy.TierHuman, "ada@example.com"), policy.RequesterFaultNotTheOwnerGroupOnce},
		{"its group and a person", owned(policy.TierHuman, "ada@example.com "+approversOwner), policy.RequesterFaultNotTheOwnerGroupOnce},
		{"no list", owned(policy.TierHuman, ""), policy.RequesterFaultNotTheOwnerGroupOnce},
		{"its group and a service, at agent tier", owned(policy.TierAgent, approversOwner+" legion-daemon"), policy.RequesterFaultNone},
		{"a person owner whose list names a group", policy.TagSet{Type: policy.TypeGoogleServiceAccount, Owner: "ada@example.com", Tier: policy.TierHuman, Requesters: "ada@example.com " + approversOwner, MaxGrant: time.Hour}, policy.RequesterFaultNotTheOwnerOnce},
		{"a person owner's service at agent tier", policy.TagSet{Type: policy.TypeGoogleServiceAccount, Owner: "ada@example.com", Tier: policy.TierAgent, Requesters: "ada@example.com legion-daemon", MaxGrant: time.Hour}, policy.RequesterFaultServiceBelowHumanTier},
		{"a federation service at agent tier", policy.TagSet{Type: policy.TypeAnthropicFederation, Owner: approversOwner, Tier: policy.TierAgent, Requesters: approversOwner + " legion-daemon", MaxGrant: time.Hour}, policy.RequesterFaultServiceBelowHumanTier},
		{"a personal dev account with a service", policy.TagSet{Type: policy.TypeGoogleServiceAccount, Owner: approversOwner, Tier: policy.TierAgent, Requesters: approversOwner + " legion-daemon", BoundAccount: "dev-ada@example-project.iam.gserviceaccount.com", MaxGrant: time.Hour}, policy.RequesterFaultServiceOnDevAccount},
	} {
		if got := policy.RequesterRule(c.set); got != c.want {
			t.Errorf("%s: RequesterRule = %v, want %v", c.name, got, c.want)
		}
	}
	if reason := policy.TagRules(owned(policy.TierHuman, reviewersOwner)); reason != policy.ReasonRequestersNotOwner {
		t.Fatalf("TagRules(another group) = %q, want %s", reason, policy.ReasonRequestersNotOwner)
	}
	set := loadOnly(t, memory.New(policytest.TypeSecret("ROBOT_TOKEN", approversOwner, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))))
	if _, served := set.Secrets["ROBOT_TOKEN"]; !served {
		t.Fatalf("a google-service-account secret owned by %s listing its group is refused: %v", approversOwner, set.Refused)
	}
}

func TestListedServiceCanRequestGroupGoogleToken(t *testing.T) {
	const service = "build-service"
	const unlisted = "other-service"
	const account = "team-build@example-project.iam.gserviceaccount.com"
	secret := func(name, tier string) memory.Secret {
		s := policytest.TypeSecret(name, approversOwner, tier, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
		s.Tags[policy.TagRequesters] = approversOwner + " " + service
		s.Tags[policy.TagOneLiveToken] = "true"
		return s
	}
	loader := policytest.Loader(memory.New(secret("AUTOMATIC_TOKEN", policy.TierAgent), secret("APPROVED_TOKEN", policy.TierHuman)), service, unlisted)
	loader.Configuration.ServiceAccounts = map[string]string{"AUTOMATIC_TOKEN": account, "APPROVED_TOKEN": account}
	loaded, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	groups := groupstest.New()
	groups.Set(approversGroup, groupMember)
	set := policy.NewSetWithGroups(loaded.Secrets, groups)
	for _, c := range []struct {
		name, secret string
		requester    policy.Requester
		outcome      string
		reason       string
		approver     string
	}{
		{"listed service", "AUTOMATIC_TOKEN", policy.Requester{Service: service}, policy.Automatic, "", ""},
		{"listed member", "AUTOMATIC_TOKEN", policy.Requester{Operator: groupMember}, policy.Automatic, "", ""},
		{"unlisted service", "AUTOMATIC_TOKEN", policy.Requester{Service: unlisted}, policy.Deny, policy.ReasonRequesterNotListed, ""},
		{"outsider", "AUTOMATIC_TOKEN", policy.Requester{Operator: groupOutsider}, policy.Deny, policy.ReasonRequesterNotListed, ""},
		{"restricted", "AUTOMATIC_TOKEN", policy.Requester{Service: service, Restricted: true}, policy.Deny, policy.ReasonRestrictedMember, ""},
		{"withheld", "AUTOMATIC_TOKEN", policy.Requester{Service: service, Withheld: []string{"AUTOMATIC_TOKEN"}}, policy.Approval, "", approversOwner},
		{"human tier", "APPROVED_TOKEN", policy.Requester{Service: service}, policy.Approval, "", approversOwner},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := set.Evaluate(c.secret, c.requester)
			if err != nil || got.Outcome != c.outcome || got.Reason != c.reason || got.Approver != c.approver {
				t.Fatalf("Evaluate(%s) = %+v, %v; want outcome %v, reason %q, approver %q; loader refused %v",
					c.secret, got, err, c.outcome, c.reason, c.approver, loaded.Refused)
			}
		})
	}
	groups.MarkStale(approversGroup)
	for _, name := range []string{"AUTOMATIC_TOKEN", "APPROVED_TOKEN"} {
		got, err := set.Evaluate(name, policy.Requester{Service: service})
		if err != nil || got.Outcome != policy.Deny || got.Reason != policy.ReasonRequesterGroupUnread || got.UnreadGroups != approversGroup {
			t.Errorf("Evaluate(%s) with stale group = %+v, %v; want refusal naming %s", name, got, err, approversGroup)
		}
	}
}

// TestEvaluateAdmitsAGroupMember: an agent-tier secret a group owns goes to a member's session at
// once and is an approval request to the group for anyone else, a member it was withheld from
// included, and for anyone once the group is stale; a human-tier one is an approval request to the
// group; a requesters entry naming a group admits a member and refuses a non-member.
// If this test fails because it is brittle, delete it.
func TestEvaluateAdmitsAGroupMember(t *testing.T) {
	loaded := loadOnly(t, memory.New(
		policytest.Secret("TEAM_KEY", approversOwner, policy.TierAgent, "v"),
		policytest.Secret("TEAM_ADMIN_KEY", approversOwner, policy.TierHuman, "v"),
		policytest.ListedSecret("LISTED_KEY", policy.OwnerShared, policy.TierAgent, approversOwner, "v"),
	))
	fake := groupstest.New()
	fake.Set(approversGroup, groupMember)
	set := policy.NewSetWithGroups(loaded.Secrets, fake)
	member, outsider := policy.Requester{Operator: groupMember}, policy.Requester{Operator: groupOutsider}
	evaluate := func(name string, r policy.Requester) policy.Decision {
		t.Helper()
		d, err := set.Evaluate(name, r)
		if err != nil {
			t.Fatalf("Evaluate(%s, %+v): %v", name, r, err)
		}
		return d
	}
	approval := policy.Decision{Outcome: policy.Approval, Approver: approversOwner}
	for _, c := range []struct {
		name, secret string
		r            policy.Requester
		want         policy.Decision
	}{
		{"a member, agent tier", "TEAM_KEY", member, policy.Decision{Outcome: policy.Automatic}},
		{"a member in another casing, agent tier", "TEAM_KEY", policy.Requester{Operator: " Member@Example.com "}, policy.Decision{Outcome: policy.Automatic}},
		{"a non-member, agent tier", "TEAM_KEY", outsider, approval},
		{"a member it was withheld from", "TEAM_KEY", policy.Requester{Operator: groupMember, Withheld: []string{"TEAM_KEY"}}, approval},
		{"a pod of no person", "TEAM_KEY", policy.Requester{Service: "legion-daemon"}, approval},
		{"a member, human tier", "TEAM_ADMIN_KEY", member, approval},
		{"a member, listed by group", "LISTED_KEY", member, policy.Decision{Outcome: policy.Automatic}},
		{"a non-member, listed by group", "LISTED_KEY", outsider, policy.Decision{Outcome: policy.Deny, Reason: policy.ReasonRequesterNotListed}},
	} {
		got := evaluate(c.secret, c.r)
		got.Source = ""
		if got != c.want {
			t.Errorf("%s: Evaluate(%s) = %+v, want %+v", c.name, c.secret, got, c.want)
		}
	}
	fake.MarkStale(approversGroup)
	if got := evaluate("TEAM_KEY", member); got.Outcome != policy.Approval || got.Approver != approversOwner {
		t.Errorf("a member of a stale group, agent tier: Evaluate = %+v, want an approval request to %s", got, approversOwner)
	}
	for _, r := range []policy.Requester{member, outsider} {
		if got := evaluate("LISTED_KEY", r); got.Outcome != policy.Deny || got.Reason != policy.ReasonRequesterGroupUnread || got.UnreadGroups != approversGroup {
			t.Errorf("%s, listed by a stale group: Evaluate = %+v, want %s naming %s", r.Operator, got, policy.ReasonRequesterGroupUnread, approversGroup)
		}
	}
	if got := evaluate("LISTED_KEY", policy.Requester{Service: "legion-daemon"}); got.Reason != policy.ReasonRequesterNotListed {
		t.Errorf("a pod of no person, listed by a stale group: Evaluate = %+v, want %s", got, policy.ReasonRequesterNotListed)
	}
	if got, err := policy.NewSet(loaded.Secrets).Evaluate("LISTED_KEY", member); err != nil || got.Reason != policy.ReasonRequesterGroupUnread {
		t.Errorf("a set with no group reader: Evaluate(LISTED_KEY, member) = %+v, %v; want %s", got, err, policy.ReasonRequesterGroupUnread)
	}
	if got, err := policy.NewSet(loaded.Secrets).Evaluate("TEAM_KEY", member); err != nil || got.Outcome != policy.Approval {
		t.Errorf("a set with no group reader: Evaluate(TEAM_KEY, member) = %+v, %v; want an approval request", got, err)
	}
}

// turningDirectory is a group reader whose read of every group lands between two looks: the first
// Membership answers the group stale and its member unlisted, every later one a fresh read listing
// the member.
type turningDirectory struct{ looks int }

func (d *turningDirectory) Membership(string, string) (listed, fresh bool) {
	d.looks++
	return d.looks > 1, d.looks > 1
}
func (d *turningDirectory) GroupsOf(string) []string      { return nil }
func (d *turningDirectory) GroupsListing(string) []string { return nil }
func (d *turningDirectory) Want([]string)                 {}

// TestARequestersGroupIsReadInOneLook: Evaluate reads a requesters group once, so a read landing
// between two looks cannot pair the first look's stale group with the second's fresh one and deny a
// member as not on the list, which ends a grant for good: the one look finds the group stale, and
// the member is denied as the group unread, which pauses a grant. The decision names the group that
// look found unread (Decision.UnreadGroups), which a second look would find fresh and leave out.
func TestARequestersGroupIsReadInOneLook(t *testing.T) {
	loaded := loadOnly(t, memory.New(
		policytest.ListedSecret("LISTED_KEY", policy.OwnerShared, policy.TierAgent, approversOwner, "v"),
	))
	turning := &turningDirectory{}
	got, err := policy.NewSetWithGroups(loaded.Secrets, turning).Evaluate("LISTED_KEY", policy.Requester{Operator: groupMember})
	if err != nil || got.Outcome != policy.Deny || got.Reason != policy.ReasonRequesterGroupUnread {
		t.Fatalf("Evaluate as the group turns fresh between looks = %+v, %v; want %s", got, err, policy.ReasonRequesterGroupUnread)
	}
	if turning.looks != 1 {
		t.Fatalf("Evaluate looked at the group %d times, want once", turning.looks)
	}
	if got.UnreadGroups != approversGroup {
		t.Fatalf("Evaluate as the group turns fresh between looks named the unread groups %q; want %q, from the one look that decided it", got.UnreadGroups, approversGroup)
	}
}

// TestEvaluateReadsTheRequestersGroupBeforeTheProject: a shared agent-tier secret tagged with a
// private project whose requesters name a group: a member whose credential names the project gets
// it at once; a member whose credential does not is denied by the project rule; a person outside
// the group is denied as not listed, even with no project state, since the list is read first;
// and while the group is stale every member is denied as the group unread, before the project
// rule is read.
// If this test fails because it is brittle, delete it.
func TestEvaluateReadsTheRequestersGroupBeforeTheProject(t *testing.T) {
	tagged := policytest.ListedSecret("PRIV_LISTED", policy.OwnerShared, policy.TierAgent, approversOwner, "v")
	tagged.Tags[policy.TagProject] = "PRIV"
	loader := policytest.Loader(memory.New(tagged))
	loader.Configuration.ProjectChecks = true
	loaded, err := loader.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	fake := groupstest.New()
	fake.Set(approversGroup, groupMember)
	set := policy.NewSetWithGroups(loaded.Secrets, fake)
	private := map[string]policy.ProjectState{"PRIV": policy.ProjectPrivate}
	naming := func(operator string) policy.Requester {
		return policy.Requester{Operator: operator, Named: []string{"PRIV"}, Projects: []string{"PRIV"}, ProjectStates: private}
	}
	check := func(what string, r policy.Requester, outcome, reason string) {
		t.Helper()
		d, err := set.Evaluate("PRIV_LISTED", r)
		if err != nil || d.Outcome != outcome || d.Reason != reason {
			t.Errorf("%s: Evaluate = %+v, %v; want %s %q", what, d, err, outcome, reason)
		}
	}
	check("a member naming PRIV", naming(groupMember), policy.Automatic, "")
	check("a member naming no project", policy.Requester{Operator: groupMember, ProjectStates: private}, policy.Deny, policy.ReasonProjectNotNamed)
	check("an outsider naming PRIV", naming(groupOutsider), policy.Deny, policy.ReasonRequesterNotListed)
	if _, err := set.Evaluate("PRIV_LISTED", policy.Requester{Operator: groupOutsider}); err != nil {
		t.Errorf("an outsider with no project state: Evaluate = %v; want the list's denial, read before the project's state", err)
	}
	fake.MarkStale(approversGroup)
	check("a member naming PRIV, group stale", naming(groupMember), policy.Deny, policy.ReasonRequesterGroupUnread)
	check("a member naming no project, group stale", policy.Requester{Operator: groupMember}, policy.Deny, policy.ReasonRequesterGroupUnread)
}

// TestALoadNamesItsGroupsAndARereadDoesNot: a full load names every group the served secrets name
// to the reader; a reread that retags a secret to a new group publishes the new owner at once and
// names nothing, so the reader, never told of the new group, admits nobody to it; and the next
// load names it.
func TestALoadNamesItsGroupsAndARereadDoesNot(t *testing.T) {
	const a, b = "a@example.com", "b@example.com"
	store := memory.New(policytest.Secret("A_KEY", record.GroupPrefix+a, policy.TierHuman, "v"))
	fake := groupstest.New()
	cur := groupCurrent(t, store, fake)
	if got := fake.Wants(); !slices.EqualFunc(got, [][]string{{a}}, slices.Equal) {
		t.Fatalf("NewCurrent's load named %v to the reader, want [[%s]]", got, a)
	}
	store.Put(policytest.Secret("A_KEY", record.GroupPrefix+b, policy.TierHuman, "v"))
	if _, err := cur.RefreshOne(context.Background(), "A_KEY"); err != nil {
		t.Fatalf("RefreshOne(A_KEY): %v", err)
	}
	if got := cur.Get().Secrets["A_KEY"].Owner; got != record.GroupPrefix+b {
		t.Fatalf("after the reread A_KEY's owner is %q, want %s", got, record.GroupPrefix+b)
	}
	if got := fake.Wants(); len(got) != 1 {
		t.Fatalf("the reread named groups to the reader: %v", got)
	}
	if listed, fresh := cur.Get().Groups().Membership(b, groupMember); listed || fresh {
		t.Fatal("the reader admits a member of a group no load named")
	}
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := fake.Wants(); !slices.EqualFunc(got, [][]string{{a}, {b}}, slices.Equal) {
		t.Fatalf("the next load named %v to the reader, want [[%s] [%s]]", got, a, b)
	}
}

// TestTheRosterGroupsStayWantedAcrossAReload: the loader's roster groups (Loader.Rosters), which
// no secret names, are named to the reader beside the policy's own at the first load and at every
// full load after it, since a group a load leaves out is no longer read and admits nobody.
func TestTheRosterGroupsStayWantedAcrossAReload(t *testing.T) {
	const engineering, research = "engineering@example.com", "research@example.com"
	store := memory.New(policytest.Secret("TEAM_KEY", approversOwner, policy.TierHuman, "v"))
	fake := groupstest.New()
	loader := policytest.Loader(store)
	loader.Groups = fake
	loader.Rosters = []string{engineering, research}
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	if err := cur.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	want := []string{approversGroup, engineering, research}
	wants := fake.Wants()
	if len(wants) != 2 {
		t.Fatalf("two loads named groups %d times, %v; want twice", len(wants), wants)
	}
	for i, named := range wants {
		if got := slices.Sorted(slices.Values(named)); !slices.Equal(got, want) {
			t.Errorf("load %d named %v to the reader, want %v: the roster groups beside the policy's", i+1, got, want)
		}
	}
}

// TestGroupNamesIsEveryGroupAServedSecretNames: the owner groups and the requesters group entries
// of the served secrets, each once, sorted, as bare addresses; a refused secret's group is not
// named.
// If this test fails because it is brittle, delete it.
func TestGroupNamesIsEveryGroupAServedSecretNames(t *testing.T) {
	refused := policytest.Secret("REFUSED_KEY", record.GroupPrefix+"refused@example.com", policy.TierHuman, "v")
	delete(refused.Tags, policy.TagTier)
	set := loadOnly(t, memory.New(
		policytest.Secret("TEAM_KEY", reviewersOwner, policy.TierHuman, "v"),
		policytest.ListedSecret("LISTED_KEY", approversOwner, policy.TierHuman, approversOwner+" "+reviewersOwner+" ada@example.com", "v"),
		policytest.Secret("DEEL_API_KEY", "ada@example.com", policy.TierHuman, "v"),
		refused,
	))
	if got := set.GroupNames(); !slices.Equal(got, []string{approversGroup, reviewersGroup}) {
		t.Fatalf("GroupNames = %v, want [%s %s]", got, approversGroup, reviewersGroup)
	}
}

// groupCurrent is the live policy over store with fake as its loader's group directory.
func groupCurrent(t *testing.T, store *memory.Store, fake *groupstest.Directory) *policy.Current {
	t.Helper()
	loader := policytest.Loader(store)
	loader.Groups = fake
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	return cur
}

// TestEachPublishedSetCarriesTheLoadersDirectory: the set the first load makes live, and the set
// a reread that changes a secret makes live, each carry the loader's group directory, so every
// decision on a set Get answers asks the same reader; a set no Current published carries none.
// If this test fails because it is brittle, delete it.
func TestEachPublishedSetCarriesTheLoadersDirectory(t *testing.T) {
	store := memory.New(policytest.Secret("DEEL_API_KEY", "ada@example.com", policy.TierAgent, "v1"))
	fake := groupstest.New()
	cur := groupCurrent(t, store, fake)
	if got := cur.Get().Groups(); got != record.Groups(fake) {
		t.Fatalf("the first load's set carries groups %v, want the loader's directory", got)
	}
	store.Put(policytest.Secret("DEEL_API_KEY", "ada@example.com", policy.TierHuman, "v1"))
	if lk, err := cur.RefreshOne(t.Context(), "DEEL_API_KEY"); err != nil || lk.Secret.Tier != policy.TierHuman {
		t.Fatalf("RefreshOne(DEEL_API_KEY) = %+v, %v; want it served at human tier", lk, err)
	}
	if got := cur.Get().Groups(); got != record.Groups(fake) {
		t.Fatalf("the reread's set carries groups %v, want the loader's directory", got)
	}
	if got := policy.NewSet(map[string]policy.Secret{}).Groups(); got != nil {
		t.Fatalf("NewSet(...).Groups() = %v, want nil", got)
	}
	if got := policy.NewSetWithGroups(map[string]policy.Secret{}, fake).Groups(); got != record.Groups(fake) {
		t.Fatalf("NewSetWithGroups(..., fake).Groups() = %v, want fake", got)
	}
}
