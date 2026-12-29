package policygate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

const (
	heldGrantsRoute = "held-grants"

	// The variants of a held grant: made in the ordinary way, and with the github_app field of an earlier
	// agent-secrets.
	heldGrant         = "held grant"
	heldNarrowedGrant = "held narrowed grant"
)

// errHeldGroupUnread is the answer for a held grant that a group which was not read freshly can change. A
// release refuses such a grant and leaves it live until the group is read, so it is no refusal.
var errHeldGroupUnread = errors.New("a group that the policy names was not read")

// HeldGrant is one live grant: who holds it, and its GitHub App names in the order a release reads them.
type HeldGrant struct {
	Requester policy.Requester
	Names     []requests.HeldName
}

// compareHeldGrants compares the releases of the held grants alone.
func compareHeldGrants(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, _ []policy.Requester, report *Report) error {
	_, err := newRequestComparison(in, snapshot).heldGrants(ctx, report)
	return err
}

// heldGrants compares what a release of each held name comes to on each side. A new grant is no measure of
// a held one: who approved it, its kind and its lifetime are settled, and the broker holds a narrowed
// release to other rules than a narrowed request. It answers, by profile, the grants that both sides
// release, whose requests are then compared too (compareHeldRequests).
//
// The report gets a line only for a difference or for an answer that cannot be had, with no holder. So it
// does not say that a grant which stays as it is exists, nor how many stop.
func (q *requestComparison) heldGrants(ctx context.Context, report *Report) (map[string][]requestGrant, error) {
	released := map[string][]requestGrant{}
	if len(q.in.HeldGrants) == 0 {
		return released, nil
	}
	// The conversion writes the permits of the github_app field also where the deployment has it off, and
	// so both sides are asked as if it were on.
	broker := &requests.Machine{SourcePrefix: q.in.SourcePrefix, SecondSourcePrefix: q.in.SecondSourcePrefix,
		GitHubAppFieldRequesters: q.in.Legacy.FieldRequesters, GitHubAppFieldSecrets: q.in.Legacy.FieldSecrets}
	projects := slices.Sorted(maps.Keys(appProjects(q.in, q.snapshot.Rows().Credentials)))
	for _, grant := range q.in.HeldGrants {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		holder, ok := projectFacts(ctx, q.in, grant.Requester, projects, report)
		if !ok {
			continue
		}
		for _, held := range grant.Names {
			app := q.appOf(held.Name)
			if q.in.controlCredential != "" && app != q.in.controlCredential {
				continue
			}
			if _, today := q.in.Set.Secrets[held.Name]; today && !q.in.Served(app) {
				continue // The report names such an App with its own reason.
			}
			variant := heldGrant
			if held.GitHubAppField {
				variant = heldNarrowedGrant
				if q.in.GitHubAppFieldOff {
					variant += " " + fieldAsIfOn
				}
			}
			c := Case{Credential: app, Profile: held.Name, Operation: string(policy.ActionUse), Variant: variant}
			r, given := q.withAppProject(holder, held.Name)
			if given {
				c.Variant, c.shown = variant+" in its App's project", &variant
			}
			kind := held.DecisionKind()
			today, err := broker.AnswersHeldName(q.in.Set, held, r)
			after := false
			if err == nil && !today.Ended {
				after, err = q.releasesHeldName(held, r)
			}
			// A failed check is an unknown and never a refusal. A grant that ends whatever the policy answers is a
			// difference beside it.
			lost := err != nil && today.Released && q.endsHeldName(held)
			if err != nil {
				// The error can quote a login.
				report.missingPopulation(fmt.Sprintf("the release of a %s of %s, decided by %s", variant, held.Name, kindWord(kind)))
			}
			if lost || err == nil && !today.Ended && today.Released != after {
				report.Differences = append(report.Differences, Difference{Gate: heldGrantsRoute, Case: c,
					Before: releaseWord(kind, today.Released), After: releaseWord(kind, after)})
			}
			if err != nil || !today.Released {
				break // A release stops at the first name that it refuses, whatever the others say.
			}
			if after && !held.GitHubAppField {
				released[held.Name] = append(released[held.Name], requestGrant{r, ghrequest.Grant{Name: held.Name, Kind: kind, Lifetime: heldLifetime(held)}})
			}
		}
	}
	return released, nil
}

// appOf is the App that name is a profile of: today's, or for a name that today's broker does not serve,
// the converted one. A name with no profile is the App's own.
func (q *requestComparison) appOf(name string) string {
	if served, today := q.in.Set.Secrets[name]; today {
		if served.Profile != nil {
			return served.Profile.Source
		}
		return name
	}
	if row, ok := q.rows[name]; ok {
		return row.Credential
	}
	return name
}

// withAppProject is r with the project of name's App given to its session, and whether that changed r. The
// release takes the projects of a session that acts for no person from a setting which the gate does not
// read, so both sides are asked as if that setting named the App's.
func (q *requestComparison) withAppProject(r policy.Requester, name string) (policy.Requester, bool) {
	if r.Operator != "" {
		return r, false
	}
	projects := secretProjects(q.in.Set.Secrets[name].Project, q.credentials[q.rows[name].Credential].Project)
	for _, project := range projects {
		r = inProjects(r, []string{project}, r.ProjectStates[project], true)
	}
	return r, len(projects) != 0
}

// releasesHeldName is whether the converted policy lets a held name be released to r, as the broker that
// serves the converted rows asks it: once with no repository, or, where the session gets the token and a
// policy that applies reads the repository, once for each repository that the profile lists and the token
// reaches (cedarpolicy.Snapshot.Decide), and at once or by a permit of the kind that
// decided the grant. No permit of another kind carries it on, and the kind is asked for also where the broker
// runs no judge now. Where the name still needs an approval, a person's counts only while the App's converted
// owner admits that person, and a judge's only while the judge decides the name for as long. The policy is
// asked before endsHeldName, as a release asks it, so an answer that cannot be had is an error. The chain of
// the grant's record is not asked: a person's approval is held to the approver that was signed, which no
// conversion changes, so a release can still refuse a grant that this answers true for.
func (q *requestComparison) releasesHeldName(held requests.HeldName, r policy.Requester) (bool, error) {
	row, ok := q.rows[held.Name]
	if !ok || row.BindingAppID != "" || r.Restricted || !q.in.Served(row.Credential) {
		return false, nil
	}
	kind := held.DecisionKind()
	if kind == "judge" && (held.Lifetime == nil || !record.JudgeAllowsLifetime(policy.MaxJudgeSeconds, *held.Lifetime)) {
		return false, nil // No judge ever grants this, whatever a policy says (record.MayJudge).
	}
	attributes := q.credentials[row.Credential]
	judgeSeconds, judged := q.snapshot.JudgeSeconds(held.Name)
	target := policy.Target{Token: policy.Token{Narrowed: held.Target, Handed: held.GitHubAppField}}
	if kind != policy.Automatic {
		target.Held = kind
	}
	ask := func(groups record.Groups) (policy.Decision, error) {
		return q.snapshot.Decide(policy.ActionUse, held.Name, r, heldLifetime(held), target, q.in.JudgeEnabled, groups)
	}
	d, err := ask(q.groups)
	if err != nil {
		return false, cedarDecisionError(d, err)
	}
	if q.groupLeavesOpen(d, kind == policy.Automatic, ask) {
		return false, errHeldGroupUnread
	}
	approval := d.Outcome == policy.Approval
	switch {
	case d.Outcome == policy.Deny, approval && kind == policy.Automatic:
		return false, nil
	case kind == "judge" && approval && (attributes.Admin || !judged || !record.JudgeAllowsLifetime(judgeSeconds, *held.Lifetime)):
		return false, nil // Also while a group is unread: a release ends the grant of an administrator's App at once.
	case kind == "person" && approval && !record.MayDecide(record.KindAgentSecret, d.Approver, "", held.DecidedBy, q.groups):
		if _, _, fresh, group := record.GroupStanding(q.groups, d.Approver, held.DecidedBy); group && !fresh || q.groupLeavesOpen(d, true, ask) {
			return false, errHeldGroupUnread
		}
		return false, nil
	case q.endsHeldName(held):
		return false, nil
	case held.GitHubAppField:
		return q.releasesNarrowed(row, target.Token, r)
	}
	return true, nil
}

// groupLeavesOpen is whether a group that was not read freshly can change d, the answer of ask: the answer
// says so itself, or it is an approval where only an automatic answer counts. Such an approval does not say
// whether a group moved it (cedarpolicy.Compiled), so ask is put again as if each such group had been read,
// with the requester in all of them and then in none. An answer that only a requester in one of them and not
// in another gets is not found. The converter writes no policies that give one.
func (q *requestComparison) groupLeavesOpen(d policy.Decision, automaticOnly bool, ask func(record.Groups) (policy.Decision, error)) bool {
	if d.Outcome == policy.Deny {
		return d.Reason == policy.ReasonRequesterGroupUnread
	}
	return automaticOnly && d.Outcome == policy.Approval && slices.ContainsFunc([]bool{true, false}, func(listed bool) bool {
		read, err := ask(unreadAs{q.groups, listed})
		return err != nil || read.Outcome == policy.Automatic
	})
}

// unreadAs answers for a group that was not read freshly as if it had been, with the login listed or not.
type unreadAs struct {
	groups record.Groups
	listed bool
}

func (g unreadAs) Membership(group, login string) (listed, fresh bool) {
	if g.groups != nil {
		if listed, fresh = g.groups.Membership(group, login); fresh {
			return listed, true
		}
	}
	return g.listed, true
}

// endsHeldName is whether the converted row ends or refuses the grant of a held name whatever its policies
// answer: the fingerprint of its profile is another one, the grant lasts longer than the longest one now, or
// it has the github_app field and the broker's rule refuses the field for the profile. A row that does not
// read serves no profile at all.
func (q *requestComparison) endsHeldName(held requests.HeldName) bool {
	row := q.rows[held.Name]
	judgeSeconds, _ := q.snapshot.JudgeSeconds(held.Name)
	fingerprint, err := policy.ProfileFingerprint(row, q.credentials[row.Credential], q.in.Profiles, judgeSeconds)
	if err != nil || fingerprint != held.ProfileDigest || held.GitHubAppField && !fieldNarrows(q.in, q.snapshot, row, q.credentials[row.Credential]) {
		return true
	}
	longest := q.snapshot.MaxGrant(held.Name)
	return longest != 0 && (held.Lifetime == nil || time.Duration(*held.Lifetime)*time.Second > longest) // As requests.OverMaxGrant.
}

// releasesNarrowed is what a release with the github_app field asks beside the grant itself: a permit of the
// field for this token, and that a new use of the profile is served at once.
func (q *requestComparison) releasesNarrowed(row policyrev.ProfileRow, token policy.Token, r policy.Requester) (bool, error) {
	once := policy.Lifetime{Seconds: 1}
	field := func(groups record.Groups) (policy.Decision, error) {
		return q.snapshot.Decide(policy.ActionAppField, row.Credential, r, once, policy.Target{Profile: row.Name, Token: token}, false, groups)
	}
	use := func(groups record.Groups) (policy.Decision, error) {
		return q.snapshot.Decide(policy.ActionUse, row.Name, r, once, policy.Target{Token: token}, q.in.JudgeEnabled, groups)
	}
	for _, ask := range []func(record.Groups) (policy.Decision, error){field, use} {
		d, err := ask(q.groups)
		switch {
		case err != nil:
			return false, cedarDecisionError(d, err)
		case q.groupLeavesOpen(d, true, ask):
			return false, errHeldGroupUnread
		case d.Outcome != policy.Automatic:
			return false, nil
		}
	}
	return true, nil
}

// fieldNarrows is whether the github_app field may be served as row's profile, whatever a policy says: the
// broker's own rule (requests.GitHubAppFieldNarrows), of the secret that the converted rows serve. A profile
// with an allow of its own is refused too, since the token goes past the proxy that enforces the allow. In
// the profiles file only the profile of a proxy-narrowed App has one, which that rule refuses.
func fieldNarrows(in Inputs, snapshot *cedarpolicy.Snapshot, row policyrev.ProfileRow, credential policyrev.CredentialAttributes) bool {
	judgeSeconds, _ := snapshot.JudgeSeconds(row.Name)
	profile, _, err := policy.ProfileServedAs(row, credential, in.Profiles, judgeSeconds)
	return err == nil && row.BindingAppID == "" && profile.Allow == nil && requests.GitHubAppFieldNarrows(policy.Secret{
		Name: row.Name, Source: policy.TypeSource(credential.Kind, row.Credential), Profile: &profile,
		ProjectChannels: credential.ProjectChannels, ProxyNarrowed: credential.Legacy[policy.TagProxyNarrowed] == policy.ProxyNarrowedTrue,
	}, row.Credential)
}

func heldLifetime(held requests.HeldName) policy.Lifetime {
	if held.Lifetime == nil {
		return policy.Lifetime{Session: true}
	}
	return policy.Lifetime{Seconds: *held.Lifetime}
}

func kindWord(kind string) string {
	switch kind {
	case "judge":
		return "the judge"
	case "person":
		return "a person"
	}
	return "nobody"
}

func releaseWord(kind string, released bool) string {
	if released {
		return "released, decided by " + kindWord(kind)
	}
	return "not released, decided by " + kindWord(kind)
}

// compareHeldRequests asks each request of a profile as each of its held grants too, which can have a kind
// and a lifetime that no new grant gets. The cases enter no total. The case that both sides are expected
// to answer differently is left out, since it would say of every grant that it is held.
func (q *requestComparison) compareHeldRequests(ctx context.Context, sides requestSides, held []requestGrant, report *Report) error {
	if len(held) == 0 {
		return nil
	}
	answers := make([]routeAnswer, len(held))
	run, closeWorkers := requestWorkers(held, answers, min(runtime.GOMAXPROCS(0), len(held)), func(c requestCase, g requestGrant) routeAnswer {
		return q.converted(sides, c, g, ghrequest.Decider{})
	})
	defer closeWorkers()
	for _, c := range sides.cases {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.variant == invalidPath {
			continue
		}
		today := q.today(sides, c)
		run(c)
		for i, g := range held {
			test := Case{Credential: sides.before.source, Profile: sides.before.name, Request: c.req, Variant: "held-grant/" + g.grant.Kind + "/" + c.variant, shown: &c.variant}
			report.compare(requestsRoute, test, today, answers[i], false)
		}
	}
	return nil
}
