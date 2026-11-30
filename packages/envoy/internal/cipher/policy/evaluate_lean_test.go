package policy

// FuzzEvaluate drives Set.Evaluate, ProjectRule and every function they call in policy and record
// against their Lean copy (lean/Policy/Model.lean): on each generated set and requester, Evaluate
// of every name the case holds, the project rule of every project, and the helpers Evaluate reads
// on their own (ListsPrivate, Withholds, unservedError, Secret.lists and approver,
// record.CanonicalLogin, GroupOf, GroupStanding and GroupAdmits, strings.Fields and TrimSpace).
// Each call goes to both sides and the two answers must be the same value. This file is in package
// policy, not policy_test, because a set's profiles, refusals, group reader and each secret's owner
// kind are unexported, and the comparison builds sets with any of them.
//
// The copy answers through one function of it (Policy.Link.serveLine) and one line protocol
// (internal/leanwire), in one of two ways: linked into this test binary by cgo in the leanlink
// build (evaluate_lean_link_test.go), and otherwise as the policy-model program POLICY_MODEL
// names, over a pipe.

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/leanwire"
)

// policyModelBuildPath is where lake build writes the model program, relative to this package's
// directory, the working directory of its tests.
const policyModelBuildPath = "lean/.lake/build/bin/policy-model"

// skipNoPolicyModel is why a comparison skips: a default build that names no model program.
const skipNoPolicyModel = "POLICY_MODEL names no built policy-model, and this build links no copy (build tag leanlink); lake build in lean/ writes the program to " + policyModelBuildPath

// policyCopy is the Lean copy every comparison of this file talks to: the program POLICY_MODEL
// names, or, in the leanlink build, the copy evaluate_lean_link_test.go links.
var policyCopy = leanwire.NewCopy("POLICY_MODEL")

// tableGroups is a group reader that answers from a table: each group's last read, fresh or
// not, and the logins it listed. Its wire form is the one the copy builds its own reader from, so
// the two sides read one reader.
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

// Want reads nothing: the table is every read there is.
func (g tableGroups) Want([]string) {}

// evaluateCase is one generated case: a set, the table of its group reader (nil for none), a
// requester, and the names, projects and strings the case asks about.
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
		"project": s.Project, "projectChannels": s.ProjectChannels, "proxy": s.Proxy, "ownership": int(s.ownership)}
}

// wireSet is the set as the copy reads it: its secrets, the profiles file's refusals, the source
// each profile names (Profiles.SourceOf's answer for each name the file holds) and each source's
// profiles of other names (Profiles.Of), and the group reader's table.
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
	return map[string]any{"operator": r.Operator, "service": r.Service, "withheld": r.Withheld, "restricted": r.Restricted,
		"projects": r.Projects, "named": r.Named, "projectStates": states}
}

// sentinelNames is every sentinel errors.Is is asked of, in the copy's order.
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
	return map[string]any{"outcome": d.Outcome, "approver": d.Approver, "source": d.Source, "reason": d.Reason}
}

// evaluateProbes is every call a case makes. Evaluate reads the whole set; each helper is sent the
// set with only what it reads (withSet), which keeps a line short enough that the fixed seeds
// compare thousands of cases in seconds.
func evaluateProbes(c evaluateCase) []leanwire.Probe {
	set, r := c.wireSet(), wireRequester(c.requester)
	readsGroups := withSet(set, "groups")
	readsProfiles := withSet(set, "sources")
	readsUnserved := withSet(set, "secrets", "profileRefused", "of")
	groups := c.set.Groups()
	probes := []leanwire.Probe{
		{Call: map[string]any{"fn": "ListsPrivate", "requester": r}, Answer: c.requester.ListsPrivate()},
		{Call: map[string]any{"fn": "CanonicalLogin", "s": c.requester.Operator}, Answer: record.CanonicalLogin(c.requester.Operator)},
		{Call: map[string]any{"fn": "TrimSpace", "s": c.requester.Operator}, Answer: strings.TrimSpace(c.requester.Operator)},
	}
	for _, name := range c.names {
		d, err := c.set.Evaluate(name, c.requester)
		probes = append(probes,
			leanwire.Probe{Call: map[string]any{"fn": "Evaluate", "set": set, "name": name, "requester": r},
				Answer: map[string]any{"decision": decisionAnswer(d), "error": errorAnswer(err)}},
			leanwire.Probe{Call: map[string]any{"fn": "Withholds", "set": readsProfiles, "requester": r, "name": name}, Answer: c.set.Withholds(c.requester, name)},
			leanwire.Probe{Call: map[string]any{"fn": "UnservedError", "set": readsUnserved, "name": name}, Answer: errorAnswer(c.set.unservedError(name))})
	}
	for _, project := range c.projects {
		reason, err := ProjectRule(project, c.requester)
		probes = append(probes, leanwire.Probe{Call: map[string]any{"fn": "ProjectRule", "project": project, "requester": r},
			Answer: map[string]any{"reason": reason, "error": errorAnswer(err)}})
	}
	for _, s := range c.set.Secrets {
		listed, unread := s.lists(c.requester, groups)
		probes = append(probes,
			leanwire.Probe{Call: map[string]any{"fn": "Lists", "set": readsGroups, "secret": wireSecret(s), "requester": r},
				Answer: map[string]any{"listed": listed, "unread": unread}},
			leanwire.Probe{Call: map[string]any{"fn": "Approver", "secret": wireSecret(s)}, Answer: s.approver()},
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

// withSet is the wire set with only the named fields kept and every other one empty: the copy
// reads an absent map as an empty one and an absent group reader as none.
func withSet(set map[string]any, keep ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keep {
		out[k] = set[k]
	}
	return out
}

// gen is a byte string read as draws, as proxyrules' comparison reads one: a byte string that has
// run out draws zero, the head of every pool.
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
	x := strings.ToValidUTF8(string(g.b[:n]), "")
	g.b = g.b[n:]
	return x
}

// pick draws an entry of pool, or (1 in 8) a short random text, so the comparison reaches beyond
// the strings named here.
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
	// evalNamePool is the names a set serves, refuses or makes profiles of, and one nobody holds.
	evalNamePool = []string{"DEEL_API_KEY", "GH_READ", "GH_WRITE", "GH_SRC", "SVC_KEY", "", "UNKNOWN"}
	// ownerPool is each sort of owner tag and the spellings the folds have to work on: shared, a
	// person, a group, a service, the group prefix with no address, a capital group prefix, and
	// the empty owner.
	ownerPool = []string{"shared", "alice@example.com", "group:eng@example.com", "billing", "legion-daemon", "group:",
		"GROUP:eng@example.com", "Alice@Example.com", "", "bob@example.com", "group:ops@example.com"}
	tierPool = []string{"agent", "human", "Agent", ""}
	// entryPool is a requesters tag's entries: people, groups, services, and the near misses the
	// folds and the @ rule decide.
	entryPool = []string{"alice@example.com", "bob@example.com", "group:eng@example.com", "group:ops@example.com", "billing",
		"legion-daemon", "GROUP:eng@example.com", "group:", "Alice@Example.com", "alice@example.com\u212a"}
	// separatorPool is what stands between two entries: each sort of white space strings.Fields
	// splits on, and two it does not.
	separatorPool = []string{" ", "  ", "\t", "\n", "\u00a0", "\u3000", "\u2029", ",", "\u200b"}
	projectPool   = []string{"PRIV", "PUB", "GONE", "NEW", ""}
	channelsPool  = []string{"", "slack"}
	proxyPool     = []string{"", "github"}
	sourcePool    = []string{"arn:src1", "arn:src2", "projects/p/secrets/s"}
	// operatorPool is the logins a requester's operator may be: canonical, padded by white space
	// TrimSpace takes and by one it does not, in capitals, the KELVIN SIGN, a service's name, and
	// none.
	operatorPool = []string{"alice@example.com", " alice@example.com ", "ALICE@example.com", "Alice@Example.com\t", "bob@example.com",
		"", "legion-daemon", "alice@example.com\u3000", "\u00a0alice@example.com", "alic\u212a@example.com", "\u200balice@example.com"}
	servicePool = []string{"billing", "legion-daemon", "", "alice@example.com"}
	loginPool   = []string{"alice@example.com", "bob@example.com", "", "legion-daemon"}
	groupPool   = []string{"eng@example.com", "ops@example.com"}
	reasonPool  = []string{"github-app-no-profile", "source-refused", ""}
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
		return 0, false // no state at all
	case 6:
		return ProjectState(-1), true
	default:
		return ProjectState(v), true // unknown, public, private, missing, and one past them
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
	c := evaluateCase{set: set, groups: groups, requester: r, names: evalNamePool, projects: projectPool}
	// The approvers the group rules are asked of: each secret's owner and each entry its
	// requesters tag holds, as Evaluate and lists ask, and the bare group prefix.
	c.logins = []string{"group:"}
	for _, s := range secrets {
		c.logins = append(c.logins, s.Owner)
		c.logins = append(c.logins, strings.Fields(s.Requesters)...)
	}
	return c
}

// evaluateCaseValid holds a case to what the wire carries: valid UTF-8 alone.
func evaluateCaseValid(c evaluateCase) bool {
	return leanwire.ValidUTF8(c.wireSet()) && leanwire.ValidUTF8(wireRequester(c.requester))
}

func FuzzEvaluate(f *testing.F) {
	if !policyCopy.Available() {
		f.Skip(skipNoPolicyModel)
	}
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		c := genEvaluateCase(data)
		if !evaluateCaseValid(c) {
			t.Skip()
		}
		policyCopy.Compare(t, evaluateProbes(c))
	})
}

// evaluateFixedSeeds and evaluateFixedCases are the comparison's fixed seeds and how many byte
// strings each draws; the manifest's ci depth names the same, and leanwire.FixedSeeds reads the
// pipeline's overrides.
var (
	evaluateFixedSeeds = []uint64{0x6751, 0xa1e0c4, 0x5eed}
	evaluateFixedCases = 4000
)

// TestEvaluateAgreesOnFixedSeeds compares the two sides on every case FuzzEvaluate's generator
// makes of the fixed seeds' byte strings.
func TestEvaluateAgreesOnFixedSeeds(t *testing.T) {
	if !policyCopy.Available() {
		t.Skip(skipNoPolicyModel)
	}
	seeds, cases := leanwire.FixedSeeds(t, evaluateFixedSeeds, evaluateFixedCases)
	compared := 0
	for _, seed := range seeds {
		for _, data := range leanwire.FixedInputs(seed, cases) {
			if c := genEvaluateCase(data); evaluateCaseValid(c) {
				policyCopy.Compare(t, evaluateProbes(c))
				compared++
			}
		}
	}
	if total := cases * len(seeds); compared < total/2 {
		t.Fatalf("compared %d of %d generated cases; the rest were not valid UTF-8, which leaves the fixed seeds comparing too little", compared, total)
	}
	t.Logf("compared %d cases from %d seeds", compared, len(seeds))
}

// TestTheCopysSpacesAreUnicodeIsSpace holds the copy's unicode.IsSpace, which its TrimSpace and
// Fields read, to the Go's over every code point a Lean Char holds.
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
}
