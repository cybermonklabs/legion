package policy

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/modelbytes"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/leanwire"
)

const policyModelBuildPath = "lean/.lake/build/bin/policy-model"

const skipNoPolicyModel = "POLICY_MODEL names no built policy-model, and this build links no copy (build tag leanlink); lake build in lean/ writes the program to " + policyModelBuildPath

var policyCopy = modelbytes.NewCopy("POLICY_MODEL")

type tableGroups map[string]tableGroup

type tableGroup struct {
	Fresh   bool     `json:"fresh"`
	Members []string `json:"members"`
}

func (g tableGroups) Membership(group, login string) (listed, fresh bool) {
	e, ok := g[group]
	if !ok {
		return false, false
	}
	return slices.Contains(e.Members, login), e.Fresh
}

func (g tableGroups) GroupsOf(login string) []string {
	var groups []string
	for name, e := range g {
		if e.Fresh && slices.Contains(e.Members, login) {
			groups = append(groups, name)
		}
	}
	slices.Sort(groups)
	return groups
}

func (g tableGroups) GroupsListing(login string) []string {
	var groups []string
	for name, e := range g {
		if slices.Contains(e.Members, login) {
			groups = append(groups, name)
		}
	}
	slices.Sort(groups)
	return groups
}

func (g tableGroups) Want([]string) {}

type evaluateCase struct {
	set       *Set
	groups    tableGroups
	requester Requester
	names     []string
	projects  []string
	logins    []string
}

func wireSecret(s Secret) map[string]any {
	return map[string]any{"source": s.Source, "owner": s.Owner, "tier": s.Tier, "requesters": s.Requesters,
		"project": s.Project, "projectChannels": s.ProjectChannels, "proxy": s.Proxy, "requesterRole": s.RequesterRole,
		"oneLiveToken": s.OneLiveToken, "ownership": int(s.ownership)}
}

func (c evaluateCase) wireSet() map[string]any {
	secrets := map[string]any{}
	for name, s := range c.set.Secrets {
		secrets[name] = wireSecret(s)
	}
	refused := map[string]any{}
	for name, r := range c.set.profileRefused {
		refused[name] = map[string]any{"reason": r.Reason, "detail": r.Detail}
	}
	sources := map[string]string{}
	for name, i := range c.set.profiles.index {
		sources[name] = c.set.profiles.list[i].Source
	}
	var groups any
	if c.groups != nil {
		groups = map[string]any{"groups": c.groups}
	}
	return map[string]any{"secrets": secrets, "profileRefused": refused, "sources": sources, "of": c.set.profiles.of, "groups": groups}
}

func wireRequester(r Requester) map[string]any {
	states := map[string]int{}
	for k, v := range r.ProjectStates {
		states[k] = int(v)
	}
	return map[string]any{"operator": r.Operator, "service": r.Service, "googleSessionService": r.GoogleSessionService,
		"withheld": r.Withheld, "restricted": r.Restricted, "projects": r.Projects, "named": r.Named, "projectStates": states,
		"placementRole": r.PlacementRole}
}

var sentinelNames = []struct {
	name string
	err  error
}{
	{"ErrUnknownSecret", ErrUnknownSecret},
	{"ErrServedOnlyAsProfiles", ErrServedOnlyAsProfiles},
	{"ErrProfileRefused", ErrProfileRefused},
	{"ErrNoProjectState", ErrNoProjectState},
}

func errorAnswer(err error) any {
	if err == nil {
		return nil
	}
	is := []string{}
	for _, s := range sentinelNames {
		if errors.Is(err, s.err) {
			is = append(is, s.name)
		}
	}
	return map[string]any{"text": err.Error(), "is": is}
}

func decisionAnswer(d Decision) map[string]any {
	return map[string]any{"outcome": d.Outcome, "approver": d.Approver, "source": d.Source, "reason": d.Reason, "unreadGroups": d.UnreadGroups}
}

func typeSourceProbe(source string) leanwire.Probe {
	secretType, store, minted, err := ParseTypeSource(source)
	return leanwire.Probe{Call: map[string]any{"fn": "ParseTypeSource", "source": source},
		Answer: map[string]any{"type": secretType, "source": store, "minted": minted, "error": errorAnswer(err)}}
}

func evaluateProbes(c evaluateCase) []leanwire.Probe {
	set, r := c.wireSet(), wireRequester(c.requester)
	readsGroups := withSet(set, "groups")
	readsProfiles := withSet(set, "sources")
	readsProfileNames := withSet(set, "of")
	readsUnserved := withSet(set, "secrets", "profileRefused", "of")
	readsRequesters := withSet(set, "secrets", "groups")
	groups := c.set.Groups()
	probes := []leanwire.Probe{
		{Call: map[string]any{"fn": "Groups", "set": readsGroups}, Answer: groups != nil},
		{Call: map[string]any{"fn": "ListsPrivate", "requester": r}, Answer: c.requester.ListsPrivate()},
		{Call: map[string]any{"fn": "CanonicalLogin", "s": c.requester.Operator}, Answer: record.CanonicalLogin(c.requester.Operator)},
		{Call: map[string]any{"fn": "TrimSpace", "s": c.requester.Operator}, Answer: strings.TrimSpace(c.requester.Operator)},
	}
	for _, name := range c.names {
		d, err := c.set.Evaluate(name, c.requester)
		source, isProfile := c.set.profiles.SourceOf(name)
		reason, unread := c.set.RequesterRestriction(name, c.requester)
		probes = append(probes,
			leanwire.Probe{Call: map[string]any{"fn": "Evaluate", "set": set, "name": name, "requester": r},
				Answer: map[string]any{"decision": decisionAnswer(d), "error": errorAnswer(err)}},
			leanwire.Probe{Call: map[string]any{"fn": "RequesterRestriction", "set": readsRequesters, "name": name, "requester": r},
				Answer: map[string]any{"reason": reason, "unreadGroups": unread}},
			leanwire.Probe{Call: map[string]any{"fn": "Withholds", "set": readsProfiles, "requester": r, "name": name}, Answer: c.set.Withholds(c.requester, name)},
			leanwire.Probe{Call: map[string]any{"fn": "UnservedError", "set": readsUnserved, "name": name}, Answer: errorAnswer(c.set.unservedError(name))},
			leanwire.Probe{Call: map[string]any{"fn": "SourceOf", "set": readsProfiles, "name": name},
				Answer: map[string]any{"source": source, "ok": isProfile}},
			leanwire.Probe{Call: map[string]any{"fn": "ProfilesOf", "set": readsProfileNames, "name": name}, Answer: c.set.ProfilesOf(name)})
	}
	for _, project := range c.projects {
		reason, err := ProjectRule(project, c.requester)
		probes = append(probes, leanwire.Probe{Call: map[string]any{"fn": "ProjectRule", "project": project, "requester": r},
			Answer: map[string]any{"reason": reason, "error": errorAnswer(err)}})
	}
	for _, name := range c.names {
		s, ok := c.set.Secrets[name]
		if !ok {
			continue
		}
		listed, unread := s.lists(c.requester, groups)
		probes = append(probes,
			leanwire.Probe{Call: map[string]any{"fn": "Lists", "set": readsGroups, "secret": wireSecret(s), "requester": r},
				Answer: map[string]any{"listed": listed, "unread": unread}},
			leanwire.Probe{Call: map[string]any{"fn": "Approver", "secret": wireSecret(s)}, Answer: s.approver()},
			leanwire.Probe{Call: map[string]any{"fn": "RequesterNames", "secret": wireSecret(s)}, Answer: s.requesterNames()},
			leanwire.Probe{Call: map[string]any{"fn": "Type", "secret": wireSecret(s)}, Answer: s.Type()},
			typeSourceProbe(s.Source),
			leanwire.Probe{Call: map[string]any{"fn": "Fields", "s": s.Requesters}, Answer: strings.Fields(s.Requesters)})
	}
	for _, approver := range c.logins {
		address, ok := record.GroupOf(approver)
		group, listed, fresh, isGroup := record.GroupStanding(groups, approver, c.requester.Operator)
		probes = append(probes,
			leanwire.Probe{Call: map[string]any{"fn": "GroupOf", "approver": approver}, Answer: map[string]any{"address": address, "ok": ok}},
			leanwire.Probe{Call: map[string]any{"fn": "GroupStanding", "set": readsGroups, "approver": approver, "login": c.requester.Operator},
				Answer: map[string]any{"group": group, "listed": listed, "fresh": fresh, "ok": isGroup}},
			leanwire.Probe{Call: map[string]any{"fn": "GroupAdmits", "set": readsGroups, "approver": approver, "login": c.requester.Operator},
				Answer: record.GroupAdmits(groups, approver, c.requester.Operator)},
			leanwire.Probe{Call: map[string]any{"fn": "CanonicalLogin", "s": approver}, Answer: record.CanonicalLogin(approver)})
	}
	return probes
}

func withSet(set map[string]any, keep ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keep {
		out[k] = set[k]
	}
	return out
}

type gen struct{ b []byte }

func (g *gen) u8() byte {
	if len(g.b) == 0 {
		return 0
	}
	c := g.b[0]
	g.b = g.b[1:]
	return c
}

func (g *gen) text() string {
	n := int(g.u8() % 12)
	if n > len(g.b) {
		n = len(g.b)
	}
	x := string(g.b[:n])
	g.b = g.b[n:]
	return x
}

func (g *gen) pick(pool []string) string {
	i := int(g.u8())
	if i%8 == 7 {
		return g.text()
	}
	return pool[(i/8)%len(pool)]
}

func (g *gen) list(n int, f func() string) []string {
	var out []string
	for range n {
		out = append(out, f())
	}
	return out
}

var (
	evalNamePool = []string{"SHARED_KEY", "GH_READ", "GH_WRITE", "GH_SRC", "SVC_KEY", "", "UNKNOWN"}
	ownerPool    = []string{"shared", "alice@example.com", "group:eng@example.com", "billing", "legion-daemon", "group:",
		"GROUP:eng@example.com", "Alice@Example.com", "", "bob@example.com", "group:ops@example.com"}
	tierPool  = []string{"agent", "human", "Agent", ""}
	entryPool = []string{"alice@example.com", "bob@example.com", "group:eng@example.com", "group:ops@example.com", "billing",
		"legion-daemon", "GROUP:eng@example.com", "group:", "Alice@Example.com", "alice@example.com\u212a"}
	separatorPool = []string{" ", "  ", "\t", "\n", "\u00a0", "\u3000", "\u2029", ",", "\u200b"}
	projectPool   = []string{"PRIV", "PUB", "GONE", "NEW", ""}
	channelsPool  = []string{"", "slack"}
	proxyPool     = []string{"", "github"}
	sourcePool    = []string{"arn:src1", "arn:src2", "projects/p/secrets/s"}
	operatorPool  = []string{"alice@example.com", " alice@example.com ", "ALICE@example.com", "Alice@Example.com\t", "bob@example.com",
		"", "legion-daemon", "alice@example.com\u3000", "\u00a0alice@example.com", "alic\u212a@example.com", "\u200balice@example.com"}
	servicePool = []string{"billing", "legion-daemon", "", "alice@example.com"}
	loginPool   = []string{"alice@example.com", "bob@example.com", "", "legion-daemon"}
	groupPool   = []string{"eng@example.com", "ops@example.com"}
	reasonPool  = []string{"github-app-no-profile", "source-refused", ""}
	// typePool, mintPool and rolePool feed withRequesterRules alone, so a pool entry added
	// here leaves what genEvaluateCase makes of a committed seed unchanged.
	typePool = []string{TypeGoogleServiceAccount, TypeGoogleSession, "github-app", ""}
	mintPool = []string{"mint:", "mint:" + TypeGoogleSession, "mint::arn:src1", "mint:" + TypeGoogleServiceAccount + ":"}
	rolePool = []string{"", "ci", "release"}
)

func (g *gen) requesters() string {
	if g.u8()%3 == 0 {
		return ""
	}
	var b strings.Builder
	for i, n := 0, 1+int(g.u8()%3); i < n; i++ {
		if i > 0 || g.u8()%5 == 0 {
			b.WriteString(g.pick(separatorPool))
		}
		b.WriteString(g.pick(entryPool))
	}
	if g.u8()%5 == 0 {
		b.WriteString(g.pick(separatorPool))
	}
	return b.String()
}

func (g *gen) state() (ProjectState, bool) {
	switch v := g.u8() % 7; v {
	case 5:
		return 0, false
	case 6:
		return ProjectState(-1), true
	default:
		return ProjectState(v), true
	}
}

func genEvaluateCase(data []byte) evaluateCase {
	g := &gen{b: data}
	secrets := map[string]Secret{}
	for n := int(g.u8() % 5); n > 0; n-- {
		name := g.pick(evalNamePool)
		secrets[name] = Secret{Name: name, Source: g.pick(sourcePool), Owner: g.pick(ownerPool), Tier: g.pick(tierPool),
			Requesters: g.requesters(), Project: g.pick(projectPool), ProjectChannels: g.pick(channelsPool), Proxy: g.pick(proxyPool),
			ownership: ownerKind(int(g.u8()%6) - 1)}
	}
	refused := map[string]Refusal{}
	for n := int(g.u8() % 3); n > 0; n-- {
		refused[g.pick(evalNamePool)] = Refusal{Reason: g.pick(reasonPool), Detail: g.pick(reasonPool)}
	}
	var profiles Profiles
	profiles.index, profiles.of = map[string]int{}, map[string][]string{}
	for n := int(g.u8() % 4); n > 0; n-- {
		name, source := g.pick(evalNamePool), g.pick(evalNamePool)
		if _, held := profiles.index[name]; !held {
			profiles.index[name] = len(profiles.list)
		}
		profiles.list = append(profiles.list, Profile{Name: name, Source: source})
		if name != source {
			profiles.of[source] = append(profiles.of[source], name)
		}
	}
	set := &Set{Secrets: secrets, profileRefused: refused, profiles: profiles}
	var groups tableGroups
	if g.u8()%4 != 0 {
		groups = tableGroups{}
		for _, name := range groupPool {
			if g.u8()%3 != 0 {
				groups[name] = tableGroup{Fresh: g.u8()%3 != 0, Members: g.list(int(g.u8()%3), func() string { return g.pick(loginPool) })}
			}
		}
		set.groups = groups
	}
	r := Requester{Operator: g.pick(operatorPool), Service: g.pick(servicePool), Restricted: g.u8()%5 == 0}
	r.Withheld = g.list(int(g.u8()%3), func() string { return g.pick(evalNamePool) })
	r.Projects = g.list(int(g.u8()%3), func() string { return g.pick(projectPool) })
	r.Named = g.list(int(g.u8()%3), func() string { return g.pick(projectPool) })
	r.ProjectStates = map[string]ProjectState{}
	for _, project := range projectPool {
		if state, held := g.state(); held {
			r.ProjectStates[project] = state
		}
	}
	names := slices.Clone(evalNamePool)
	names = slices.AppendSeq(names, maps.Keys(secrets))
	names = slices.AppendSeq(names, maps.Keys(refused))
	names = slices.AppendSeq(names, maps.Keys(profiles.index))
	names = slices.AppendSeq(names, maps.Keys(profiles.of))
	slices.Sort(names)
	names = slices.Compact(names)
	projects := append(slices.Clone(projectPool), r.Projects...)
	projects = append(projects, r.Named...)
	logins := []string{"group:", "group:eng@example.com", " GROUP:eng@example.com\t"}
	for _, name := range names {
		s, ok := secrets[name]
		if !ok {
			continue
		}
		projects = append(projects, s.Project)
		logins = append(logins, s.Owner)
		logins = append(logins, strings.Fields(s.Requesters)...)
	}
	slices.Sort(projects)
	slices.Sort(logins)
	return evaluateCase{set: set, groups: groups, requester: r, names: names,
		projects: slices.Compact(projects), logins: slices.Compact(logins)}
}

// withRequesterRules is c with each secret's source kept, minted as a type's or malformed, its
// requester role and one-live-token flag drawn, and the requester's placement role and
// google-session service drawn. It reads data again after its first byte, so a committed seed
// keeps what it means for genEvaluateCase.
func withRequesterRules(c evaluateCase, data []byte) evaluateCase {
	g := &gen{b: data}
	g.u8()
	set := *c.set
	set.Secrets = make(map[string]Secret, len(c.set.Secrets))
	for _, name := range slices.Sorted(maps.Keys(c.set.Secrets)) {
		s := c.set.Secrets[name]
		switch g.u8() % 8 {
		case 0, 1, 2:
		case 7:
			s.Source = g.pick(mintPool)
		default:
			s.Source = "mint:" + g.pick(typePool) + ":" + s.Source
		}
		s.RequesterRole, s.OneLiveToken = g.pick(rolePool), g.u8()%2 == 1
		set.Secrets[name] = s
	}
	c.set = &set
	c.requester.PlacementRole, c.requester.GoogleSessionService = g.pick(rolePool), g.pick(servicePool)
	return c
}

func FuzzEvaluate(f *testing.F) {
	if !policyCopy.Available() {
		f.Skip(skipNoPolicyModel)
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		c := genEvaluateCase(data)
		policyCopy.Compare(t, evaluateProbes(c))
		policyCopy.Compare(t, evaluateProbes(withRequesterRules(c, data)))
	})
}

var (
	evaluateFixedSeeds = []uint64{0x6751, 0xa1e0c4, 0x5eed}
	evaluateFixedCases = 4000
)

// TestEvaluateAgreesOnFixedSeeds compares the two sides on every case genEvaluateCase makes of
// the fixed seeds' byte strings, as it makes it and with withRequesterRules, and counts the
// completed comparisons of each seed and form.
func TestEvaluateAgreesOnFixedSeeds(t *testing.T) {
	if !policyCopy.Available() {
		t.Skip(skipNoPolicyModel)
	}
	seeds, cases := leanwire.FixedSeeds(t, evaluateFixedSeeds, evaluateFixedCases)
	evaluated, restricted := map[uint64]int{}, map[uint64]int{}
	for _, seed := range seeds {
		for _, data := range leanwire.FixedInputs(seed, cases) {
			c := genEvaluateCase(data)
			policyCopy.Compare(t, evaluateProbes(c))
			evaluated[seed]++
			policyCopy.Compare(t, evaluateProbes(withRequesterRules(c, data)))
			restricted[seed]++
		}
	}
	for _, seed := range seeds {
		if cases == 0 || evaluated[seed] != cases || restricted[seed] != cases {
			t.Fatalf("seed %d: compared %d Evaluate cases and %d with requester rules, want %d of each", seed, evaluated[seed], restricted[seed], cases)
		}
		t.Logf("seed %d: %d Evaluate cases and %d with requester rules", seed, evaluated[seed], restricted[seed])
	}
	t.Logf("compared %d Evaluate cases and %d with requester rules from %d seeds", cases*len(seeds), cases*len(seeds), len(seeds))
}

func TestTheCopysSpacesAreUnicodeIsSpace(t *testing.T) {
	if !policyCopy.Available() {
		t.Skip(skipNoPolicyModel)
	}
	spaces := []int{}
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if utf8.ValidRune(r) && unicode.IsSpace(r) {
			spaces = append(spaces, int(r))
		}
	}
	policyCopy.Compare(t, []leanwire.Probe{{Call: map[string]any{"fn": "Spaces"}, Answer: spaces}})
	t.Run("ByteStrings", func(t *testing.T) {
		for _, s := range []string{
			"\xa0A\u00a0B\x85",
			"\u3000A\xffB\xea\u2003",
			"\xc0\xa0A\xed\xa0\x80B\xf4\x90\x80\x80",
			"\u0085A\ufffdB\u00a0",
			"\u2003\x00A\u3000",
		} {
			policyCopy.Compare(t, []leanwire.Probe{
				{Call: map[string]any{"fn": "Fields", "s": s}, Answer: strings.Fields(s)},
				{Call: map[string]any{"fn": "TrimSpace", "s": s}, Answer: strings.TrimSpace(s)},
				{Call: map[string]any{"fn": "CanonicalLogin", "s": s}, Answer: record.CanonicalLogin(s)},
			})
		}
		const (
			name    = "SECRET\xff"
			refused = "REFUSED\xc0"
			project = "PROJECT\x85"
			tagged  = "TAGGED\xfe"
			group   = "eng\x85@example.com"
			member  = "alice\xa0@example.com"
		)
		groups := tableGroups{group: {Fresh: true, Members: []string{member}}}
		set := &Set{
			Secrets: map[string]Secret{
				name: {Source: "source\xfe", Owner: "group:" + group, Tier: TierAgent, ownership: ownerGroup,
					Requesters: "\u00a0GROUP:ENG\x85@EXAMPLE.COM\u2003bob@example.com"},
				tagged: {Project: project},
			},
			profileRefused: map[string]Refusal{refused: {Reason: "reason\xa0", Detail: "detail\xff"}},
			groups:         groups,
		}
		policyCopy.Compare(t, evaluateProbes(evaluateCase{
			set: set, groups: groups, requester: Requester{Operator: "\u3000ALICE\xa0@EXAMPLE.COM\u0085"},
			names: []string{name, refused, tagged}, projects: []string{project}, logins: []string{"GROUP:ENG\x85@EXAMPLE.COM"},
		}))
	})
}
