package policygate

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// What a run says when one part of one converted policy is gone.
const (
	shown   = "a difference"
	silent  = "no answer changes"
	refused = "does not compile"
	stopped = "a difference, or does not compile" // The validator can refuse a policy of every action or resource.
)

// otherApp is a second App of owner, agent tier.
func otherApp(owner string) memory.Secret {
	other := policytest.TypeSecret("OTHER_APP", owner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	other.Tags[policy.TagGitHubOwners] = "acme"
	return other
}

type part struct{ name, without string }

// parts is each part that text can be written without: each annotation, each limit of its head, each
// clause, each term at any depth, and each entry of a list.
func parts(text string) []part {
	var out []part
	cut := func(name string, from, to int, instead string) {
		out = append(out, part{name, text[:from] + instead + text[to:]})
	}
	at := 0
	for strings.HasPrefix(text[at:], "@") {
		end := at + strings.IndexByte(text[at:], '\n') + 1
		cut(text[at:end-1], at, end, "")
		at = end
	}
	at += strings.IndexByte(text[at:], '(') + 1
	end := at + strings.IndexByte(text[at:], ')')
	for _, field := range strings.Split(text[at:end], ", ") {
		if scope, _, limited := strings.Cut(field, " "); limited {
			cut(field, at, at+len(field), scope)
		}
		at += len(field) + len(", ")
	}
	at = end + 1
	clauses := map[string]int{}
	for {
		open := strings.Index(text[at:], " { ")
		if open < 0 {
			return out
		}
		name := strings.TrimSpace(text[at : at+open])
		if clauses[name]++; clauses[name] > 1 {
			name += " " + strconv.Itoa(clauses[name])
		}
		from := at + open + len(" { ")
		to := from + strings.Index(text[from:], " }")
		cut(name, at, to+len(" }"), "")
		termParts(text, from, to, cut)
		at = to + len(" }")
	}
}

func termParts(text string, from, to int, cut func(name string, from, to int, instead string)) {
	const guard, otherwise, list = "if context.target has repository then (", ") else true", "principal in ["
	if strings.HasPrefix(text[from:to], guard) {
		inner, last := from+len(guard), to-len(otherwise)
		cut("if context.target has repository then", from, to, text[inner:last])
		termParts(text, inner, last, cut)
		return
	}
	terms := splitTerms(text, from, to)
	for i, term := range terms {
		start, end := term[0], term[1]
		switch {
		case i > 0:
			cut(text[start:end], terms[i-1][1], end, "")
		case len(terms) > 1:
			cut(text[start:end], start, terms[1][0], "")
		}
		switch whole := text[start:end]; {
		case strings.HasPrefix(whole, "!("):
			termParts(text, start+len("!("), end-1, cut)
		case strings.HasPrefix(whole, "("):
			termParts(text, start+1, end-1, cut)
		case strings.HasPrefix(whole, list):
			entries := strings.Split(text[start+len(list):end-1], ", ")
			for j := range entries {
				if rest := slices.Delete(slices.Clone(entries), j, j+1); len(rest) != 0 {
					cut(entries[j], start+len(list), end-1, strings.Join(rest, ", "))
				}
			}
		}
	}
}

// splitTerms is where each term of text[from:to] starts and ends that no bracket holds.
func splitTerms(text string, from, to int) [][2]int {
	var terms [][2]int
	depth, start := 0, from
	for i := from; i < to; i++ {
		switch text[i] {
		case '(', '[':
			depth++
		case ')', ']':
			depth--
		case ' ':
			if rest := text[i:to]; depth == 0 && (strings.HasPrefix(rest, " && ") || strings.HasPrefix(rest, " || ")) {
				terms = append(terms, [2]int{start, i})
				start = i + len(" && ")
				i = start - 1
			}
		}
	}
	return append(terms, [2]int{start, to})
}

func TestPartsOfAPolicy(t *testing.T) {
	const text = "@note(\"1\")\npermit (principal, action == A, resource == B) when { a && (b || !(c && d)) && (principal in [e, f]) } when { (if context.target has repository then ((g || h)) else true) } unless { i };"
	want := map[string]string{
		`@note("1")`:                            strings.Replace(text, "@note(\"1\")\n", "", 1),
		"action == A":                           strings.Replace(text, "action == A", "action", 1),
		"resource == B":                         strings.Replace(text, "resource == B", "resource", 1),
		"when":                                  strings.Replace(text, " when { a && (b || !(c && d)) && (principal in [e, f]) }", "", 1),
		"a":                                     strings.Replace(text, "a && (b", "(b", 1),
		"(b || !(c && d))":                      strings.Replace(text, " && (b || !(c && d))", "", 1),
		"b":                                     strings.Replace(text, "b || !(c", "!(c", 1),
		"!(c && d)":                             strings.Replace(text, " || !(c && d)", "", 1),
		"c":                                     strings.Replace(text, "c && d", "d", 1),
		"d":                                     strings.Replace(text, "c && d", "c", 1),
		"(principal in [e, f])":                 strings.Replace(text, " && (principal in [e, f])", "", 1),
		"e":                                     strings.Replace(text, "[e, f]", "[f]", 1),
		"f":                                     strings.Replace(text, "[e, f]", "[e]", 1),
		"when 2":                                strings.Replace(text, " when { (if context.target has repository then ((g || h)) else true) }", "", 1),
		"if context.target has repository then": strings.Replace(text, "(if context.target has repository then ((g || h)) else true)", "((g || h))", 1),
		"g":                                     strings.Replace(text, "g || h", "h", 1),
		"h":                                     strings.Replace(text, "g || h", "g", 1),
		"unless":                                strings.Replace(text, " unless { i }", "", 1),
	}
	got := map[string]string{}
	for _, p := range parts(text) {
		got[p.name] = p.without
	}
	if !maps.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// outcomes is what a run says without each part, by the part's text.
type outcomes map[string]string

func together(sets ...outcomes) outcomes {
	all := outcomes{}
	for _, set := range sets {
		maps.Copy(all, set)
	}
	return all
}

// TestGateFindsEachLostPartOfAConvertedPolicy takes each part of each converted policy away by itself. A
// part that the table does not name fails, and so does a line of the table that names no part: a term that
// the converter starts to write must say here how its loss would show.
func TestGateFindsEachLostPartOfAConvertedPolicy(t *testing.T) {
	const (
		profile  = `{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",` + scopedGitHub + `}`
		review   = `{"name":"EXAMPLE_REVIEW","source":"EXAMPLE_APP","tier":"human",` + scopedGitHub + `}`
		mistaken = `{"name":"EXAMPLE_REFUSED","source":"EXAMPLE_APP","tier":"human","github":{"accounts":["elsewhere"],"permissions":{"metadata":"read"}}}`
		others   = `{"name":"OTHER_READ","source":"OTHER_APP",` + scopedGitHub + `}`

		ada, svc                 = `principal in Person::"ada@example.com"`, `principal in Service::"example-service"`
		automatic, judged, given = `context.decision == "automatic"`, `context.decision == "judge"`, `context.decision == "person"`

		branch   = `(resource.projectState == "private" && principal.projects.contains(resource.project))`
		project  = `(resource.projectState == "none" || resource.projectState == "public" || ` + branch + `)`
		channels = `!(resource.projectChannels != "" && !resource.proxied && principal.listsPrivate)`

		first, second, third = "use/EXAMPLE_READ/1", "use/EXAMPLE_READ/2", "use/EXAMPLE_READ/3"
		withheld             = "converted/withheld-floor"
		peer                 = "google:peer@example.iam.gserviceaccount.com"
	)
	var (
		head = outcomes{`action == Action::"use"`: stopped, `resource == Profile::"EXAMPLE_READ"`: stopped}
		// Nobody asks about an App in no project as if it were in one.
		noProject = outcomes{project: silent, `resource.projectState == "none"`: shown, `resource.projectState == "public"`: silent,
			branch: silent, `resource.projectState == "private"`: silent, `principal.projects.contains(resource.project)`: silent}
		// The projects of a session are private ones alone, so the state beside them says nothing more.
		inProject = outcomes{project: shown, `resource.projectState == "none"`: silent, `resource.projectState == "public"`: shown,
			branch: shown, `resource.projectState == "private"`: silent, `principal.projects.contains(resource.project)`: shown}
		noChannels      = outcomes{channels: silent, `resource.projectChannels != ""`: shown, `!resource.proxied`: silent, `principal.listsPrivate`: silent}
		withChannels    = outcomes{channels: shown, `resource.projectChannels != ""`: silent, `!resource.proxied`: silent, `principal.listsPrivate`: shown}
		proxiedChannels = outcomes{channels: silent, `resource.projectChannels != ""`: silent, `!resource.proxied`: shown, `principal.listsPrivate`: silent}

		// The person's permit serves the same people as the automatic one without its decision, and the
		// floor of a withheld use stops the rest.
		owners = outcomes{"when": shown, automatic: silent, ada: shown}
		anyone = outcomes{"when": shown, given: shown}
		// Each of these actions is asked as automatic alone.
		administer = outcomes{ada: shown, `action == Action::"administer"`: stopped, `resource == Credential::"EXAMPLE_APP"`: stopped, "when": silent}
		field      = outcomes{`action == Action::"app-field"`: stopped, `resource == Credential::"EXAMPLE_APP"`: stopped, "when": silent}
		// No action but use is asked on a use profile, or as withheld.
		profileFloor = outcomes{`action == Action::"use"`: silent, "unless": shown, judged: shown, given: shown}

		agent = map[string]outcomes{first: together(head, owners, noProject, noChannels), third: together(head, anyone, noProject, noChannels), "administer": administer}
		with  = func(more map[string]outcomes) map[string]outcomes {
			all := maps.Clone(agent)
			maps.Copy(all, more)
			return all
		}
		listed = func(people ...string) map[string]string { return map[string]string{policy.TagRequesters: strings.Join(people, " ")} }
	)
	for _, tc := range []struct {
		name, owner, tier string
		tags              map[string]string
		state             policy.ProjectState
		judge             bool
		file              string
		change            func(*Inputs)
		some              bool // Whether the table leaves out policies and parts that another fixture has.
		policies          map[string]outcomes
	}{
		{name: "agent tier", policies: with(map[string]outcomes{
			withheld: {`action == Action::"use"`: silent, "when": shown, "unless": shown, judged: shown, given: shown},
		})},
		{name: "a public project", tags: map[string]string{policy.TagProject: "PRIV"}, state: policy.ProjectPublic, some: true, policies: map[string]outcomes{
			first: together(head, owners, inProject, noChannels), third: together(head, anyone, inProject, noChannels),
		}},
		{name: "a private project", tags: map[string]string{policy.TagProject: "PRIV"}, state: policy.ProjectPrivate, some: true, policies: map[string]outcomes{
			first: together(head, owners, inProject, noChannels), third: together(head, anyone, inProject, noChannels),
		}},
		{name: "channels", tags: map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack}, some: true, policies: map[string]outcomes{
			first: together(head, owners, noProject, withChannels), third: together(head, anyone, noProject, withChannels),
		}},
		{name: "channels behind a proxy", tags: map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack, policy.TagProxy: "github"},
			file: policytest.KindsFileOf(declaredKinds, profile, others), some: true, policies: map[string]outcomes{
				first: together(head, owners, noProject, proxiedChannels), third: together(head, anyone, noProject, proxiedChannels),
			}},
		// A service approves for nobody, so its App has no person's permit.
		{name: "a service's App", owner: decisionService, policies: map[string]outcomes{
			first: together(head, noProject, noChannels, outcomes{svc: shown, "when": shown, automatic: shown}), "administer": administer,
		}},
		// The floor stops an automatic use, whatever the first permit says, and the judge's permit already
		// serves whom the person's one would without its decision.
		{name: "human tier with a judge", tier: policy.TierHuman, tags: map[string]string{policy.TagJudge: "600"}, judge: true, policies: map[string]outcomes{
			first: together(head, noProject, noChannels, outcomes{"when": silent, automatic: silent, ada: silent, `resource.projectState == "none"`: silent, `resource.projectChannels != ""`: silent}),
			second: together(head, noProject, noChannels, outcomes{"when": refused, judged: refused, `context.lifetime <= duration("600s")`: refused, `@judgeSeconds("600")`: refused}),
			third:  together(head, noProject, noChannels, outcomes{"when": silent, given: silent}),
			"floor": {`action == Action::"use"`: stopped, `resource in Credential::"EXAMPLE_APP"`: shown, "unless": shown, judged: shown, given: shown},
			"administer": administer,
		}},
		{name: "a longest grant", tags: map[string]string{policy.TagMaxGrant: "1h"}, some: true, policies: map[string]outcomes{
			first: {`@maxGrant("3600s")`: refused, `(!context.session && context.lifetime <= duration("3600s"))`: refused, `!context.session`: refused, `context.lifetime <= duration("3600s")`: refused},
			third: {`@maxGrant("3600s")`: refused, `(!context.session && context.lifetime <= duration("3600s"))`: refused, `!context.session`: refused, `context.lifetime <= duration("3600s")`: refused},
		}},
		// Only the owner passes the rest of the first permit, so there the list and Bob in it say nothing.
		{name: "a list with the owner", tags: listed(decisionOwner, bob, decisionService), some: true, policies: map[string]outcomes{first: {
			`(principal in [Person::"ada@example.com", Person::"bob@example.com"] || principal in [Service::"example-service"])`: silent,
			`Person::"ada@example.com"`: shown, `Person::"bob@example.com"`: silent, `principal in [Service::"example-service"]`: silent,
		}}},
		{name: "a list without the owner", tags: listed(bob), some: true, policies: map[string]outcomes{first: {`(principal in [Person::"bob@example.com"])`: shown}}},
		// The fixture's own directory cannot list a group's members, so with it the gate would say that the group was not read.
		{name: "a shared App with a list", owner: policy.OwnerShared, tags: listed(bob, "group:"+decisionGroup, decisionService), change: func(in *Inputs) {
			in.Groups = fixtureDirectory{groups: map[string][]string{decisionGroup: {decisionOwner}}}
		}, some: true, policies: map[string]outcomes{first: {
			`(principal in [Person::"bob@example.com"] || principal in [Group::"eng@example.com"] || principal in [Service::"example-service"])`: shown,
			`principal in [Person::"bob@example.com"]`: shown, `principal in [Group::"eng@example.com"]`: shown, `principal in [Service::"example-service"]`: shown,
			automatic: silent,
		}}},
		{name: "human tier with a judge and a list", tier: policy.TierHuman, judge: true, some: true,
			tags: map[string]string{policy.TagJudge: "600", policy.TagRequesters: decisionOwner + " " + bob + " " + decisionService},
			policies: func() map[string]outcomes {
				list := outcomes{
					`(principal in [Person::"ada@example.com", Person::"bob@example.com"] || principal in [Service::"example-service"])`: shown,
					`Person::"ada@example.com"`: shown, `Person::"bob@example.com"`: shown, `principal in [Service::"example-service"]`: shown,
				}
				return map[string]outcomes{second: list, third: list}
			}()},
		{name: "profiles above their App", tags: map[string]string{policy.TagJudge: "600"}, judge: true, file: policytest.ProfilesFile(profile, review, mistaken, others), some: true, policies: map[string]outcomes{
			"floor/EXAMPLE_REVIEW":  together(profileFloor, outcomes{`resource == Profile::"EXAMPLE_REVIEW"`: shown}),
			"floor/EXAMPLE_REFUSED": together(profileFloor, outcomes{`resource == Profile::"EXAMPLE_REFUSED"`: shown}),
		}},
		{name: "the github_app field", change: func(in *Inputs) {
			in.Legacy.FieldSecrets, in.Legacy.FieldRequesters = []string{decisionApp}, []string{"cy@example.com", decisionService}
		}, policies: with(map[string]outcomes{
			"app-field/requester/1": together(field, outcomes{`principal in Person::"cy@example.com"`: shown}),
			"app-field/requester/2": together(field, outcomes{svc: shown}),
			"app-field/owner":       together(field, outcomes{ada: shown}),
		})},
		{name: "two callers of App operations", tags: map[string]string{policy.TagGitHubOwners: "acme other"}, change: func(in *Inputs) {
			in.Legacy.AppOperations = map[string]config.AppOperationBinding{"dispatch": {Source: decisionApp, AppID: "123456"}, "peer": {Source: decisionApp, AppID: "123456"}}
			in.APIAccounts = map[string][]string{"dispatch": {decisionAccount}, "peer": {peer}}
			in.Legacy.Repositories = map[string][]string{decisionAccount: {"acme/widgets", "other/*"}, peer: {"acme/gadgets"}}
		}, some: true, policies: map[string]outcomes{"app-operation/dispatch/1": {
			`principal == Workload::"` + decisionAccount + `"`: shown, `action == Action::"app-operation"`: stopped, `resource == Profile::"EXAMPLE_APP.app-operations.dispatch"`: stopped,
			"when": silent, "when 2": shown, "if context.target has repository then": refused,
			`context.target.repository == GitHubRepository::"acme/widgets"`: shown, `context.target.repository in GitHubAccount::"other"`: shown,
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in, rows := termFixture(t, tc.owner, tc.tier, tc.file, tc.tags, tc.state, tc.judge, tc.change, policytest.ProfilesFile(profile, others))
			if got, report := lostPart(t, in, rows); got != silent || len(report.Unknown) != 0 {
				t.Fatalf("the conversion as it is: %s, %+v, unknown %q", got, report.Differences, report.Unknown)
			}
			named := map[string]bool{}
			for i, row := range rows.Policies {
				id := strings.TrimPrefix(row.ID, "converted/"+decisionApp+"/")
				want, listed := tc.policies[id]
				if !listed {
					if !tc.some && slices.Contains(row.Credentials, decisionApp) {
						t.Errorf("the table does not name the policy %s", id)
					}
					continue
				}
				for _, p := range parts(row.Text) {
					expected, known := want[p.name]
					if !known {
						if !tc.some {
							t.Errorf("the table does not name this part of %s: %s", id, p.name)
						}
						continue
					}
					named[id+"\n"+p.name] = true
					without := rows
					without.Policies = slices.Clone(rows.Policies)
					without.Policies[i].Text = p.without
					got, report := lostPart(t, in, without)
					if got != expected && !(expected == stopped && got != silent) {
						t.Errorf("%s without %s: %s, want %s: %+v", id, p.name, got, expected, report.Differences)
					}
					// An answer that nobody could read is not a loss that shows, and not one that stays silent.
					if len(report.Unknown) != 0 {
						t.Errorf("%s without %s: %s, and unknown %q", id, p.name, got, report.Unknown)
					}
				}
			}
			for id, want := range tc.policies {
				for name := range want {
					if !named[id+"\n"+name] {
						t.Errorf("the converter wrote no %s with the part %s", id, name)
					}
				}
			}
		})
	}
}

// The longest grant of a permit is in its annotation and in its condition, and neither goes alone.
func TestGateFindsALostLongestGrant(t *testing.T) {
	in, rows := termFixture(t, "", "", "", map[string]string{policy.TagMaxGrant: "1h"}, policy.ProjectStateUnknown, false, nil, policytest.ProfilesFile(`{"name":"EXAMPLE_READ","source":"EXAMPLE_APP",`+scopedGitHub+`}`))
	if got, report := lostPart(t, in, rows); got != silent || len(report.Unknown) != 0 {
		t.Fatalf("the conversion as it is: %s, %+v, unknown %q", got, report.Differences, report.Unknown)
	}
	for _, id := range []string{usePermit + "1", usePermit + "3"} {
		without := rows
		without.Policies = slices.Clone(rows.Policies)
		changePolicy(t, &without, id, "@maxGrant(\"3600s\")\n", "")
		changePolicy(t, &without, id, ` && (!context.session && context.lifetime <= duration("3600s"))`, "")
		if got, report := lostPart(t, in, without); got != shown || len(report.Unknown) != 0 {
			t.Errorf("%s without its longest grant: %s, unknown %q", id, got, report.Unknown)
		}
	}
}

func termFixture(t *testing.T, owner, tier, file string, tags map[string]string, state policy.ProjectState, judge bool, change func(*Inputs), usual string) (Inputs, policyrev.Rows) {
	t.Helper()
	if owner == "" {
		owner = decisionOwner
	}
	if tier == "" {
		tier = policy.TierAgent
	}
	if file == "" {
		file = usual
	}
	in := decisionFixture(t, owner, tier, tags, file, otherApp(bob))
	in.JudgeEnabled, in.RegisteredServices = judge, []string{decisionService}
	in.Principals = []policy.Requester{{Person: true, Operator: decisionOwner, Named: []string{"PRIV"}}, {Person: true, Operator: bob}}
	in.Projects = func(_ context.Context, r policy.Requester, projects []string) (policy.Requester, error) {
		r.ProjectStates, r.Projects = map[string]policy.ProjectState{}, nil
		for _, name := range projects {
			r.ProjectStates[name] = state
			if state == policy.ProjectPrivate && slices.Contains(r.Named, name) {
				r.Projects = append(r.Projects, name)
			}
		}
		return r, nil
	}
	if change != nil {
		change(&in)
	}
	return in, decisionRows(t, in)
}

// lostPart is what a whole run says of rows.
func lostPart(t *testing.T, in Inputs, rows policyrev.Rows) (string, Report) {
	t.Helper()
	if _, err := cedarpolicy.NewSnapshot(1, rows); err != nil {
		return refused, Report{}
	}
	in.Convert = func(cedarconvert.Inputs) (policyrev.PolicyChange, error) { return policyrev.PolicyChange{Put: rows}, nil }
	report, err := Run(t.Context(), in, false)
	switch {
	case err != nil:
		return refused, report
	case len(report.Differences) != 0:
		return shown, report
	}
	return silent, report
}
