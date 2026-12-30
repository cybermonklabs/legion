package cedarpolicy

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// Answer reports the first allowed kind and its permits, or the deciding forbids if denied.
// Errors and Err always leave Kind empty. Forbids includes every deciding forbid across the kinds examined.
type Answer struct {
	Kind                                   string
	Policies, Forbids, Errors, StaleGroups []string
	// ErrorTexts is what Cedar said of each policy in Errors, as "id: message". It is for an
	// error alone: a decision names the policy's ID and none of these words.
	ErrorTexts      []string
	StaleWouldAllow bool
	Err             error
}

// fail records each policy whose evaluation failed.
func (a *Answer) fail(faults []types.DiagnosticError) {
	for _, fault := range faults {
		a.Errors = append(a.Errors, string(fault.PolicyID))
		a.ErrorTexts = append(a.ErrorTexts, fmt.Sprintf("%s: %s", fault.PolicyID, fault.Message))
	}
}

type groupID struct {
	uid     types.EntityUID
	address string
}

type Compiled struct {
	credentials         map[string]policyrev.CredentialRow
	profiles            map[string]policyrev.ProfileRow
	groupIDs            []groupID
	policies            cedar.PolicyMap
	resourceViews       map[resourceKey]cedar.PolicyMap
	principalIdentities map[types.EntityUID]bool
	// policyGroups is the Group entities each policy can read (groupsNamed), by policy ID, leaving
	// out every policy that reads none.
	policyGroups map[types.PolicyID][]types.EntityUID
	// reach is where the decisions that hand a profile's token to a session are made, by profile name.
	// A profile with no entry has none that is made at more than one place.
	reach map[string]tokenReach
}

// tokenReach is the repositories GitHub holds a profile's token to (policy.TokenRepositories), for each
// action that is decided at every one of them because some policy on it reads the repository. Any other
// action is one question with an empty target, whose answer each of these questions would repeat.
type tokenReach struct {
	use, field []string
	// released is whether the profile's own release hands its token to the session. Where it does not,
	// only a github_app field does (policy.Token.Handed).
	released bool
}

// unreadGroupLimit and unreadAlternativeLimit bound the memberships a decision weighs where some
// policy reads a group this broker has not read freshly. Nothing in this package
// or in policyrev bounds a revision's policies — not their number, their size, nor the groups one
// may read — and the only limit written near them is cedarconvert's policyIDLimit, on an ID's
// length; so these are bounds of their own.
//
// Each unread group a policy reads doubles the memberships that policy is weighed under. Both are
// checked before anything is evaluated, so a decision's work is at most kinds ×
// unreadAlternativeLimit one-policy evaluations, 3 × 256 = 768, plus one evaluation for every
// policy that reads no unread group, per kind — the work it did before. Past either bound nothing
// is authorized and StaleWouldAllow is set, so the caller refuses for the unread group and a live
// grant pauses: a forbid that cannot be ruled out refuses, and a permit that cannot be proved
// allows nothing.
//
// A policy past the bound is refused even where the principal's own identity would satisfy it —
// a permit naming the person beside nine groups, during a directory outage — and that is left as
// it is on purpose. One evaluation proves a permit satisfied under one membership; concluding it
// is satisfied under every membership needs the condition to be monotone in membership, and a
// negation or an unless clause breaks that: `in A && !(in B)` is satisfied in one membership and
// not in another that differs only by a group. Deciding monotonicity for an arbitrary condition
// is a static analysis of the policy's whole tree, and a wrong answer here allows what a forbid
// would refuse, so the easy case is not separated out by guesswork. A policy that reads no
// unread group never reaches this at all (unreadPerPolicy), which is where a name a person is
// given directly already lands.
const (
	unreadGroupLimit       = 4
	unreadAlternativeLimit = 256
)

type resourceKey struct {
	action, resource types.EntityUID
}

// Authorize normally stops at the first allowed kind. A specific Decision asks only that kind, and Held
// asks automatic and that kind.
func (c *Compiled) Authorize(req Request) Answer {
	if req.Requester.Restricted {
		return Answer{}
	}
	e, err := c.entities(req)
	if err != nil {
		return Answer{Err: err}
	}
	v, err := loadValidator()
	if err != nil {
		return Answer{Err: err}
	}
	action := uid("Action", string(req.Action))
	request := types.Request{Principal: e.principal, Resource: e.resource, Action: action, Context: types.NewRecord(e.context)}
	if err := v.Request(request); err != nil {
		return Answer{Err: err}
	}
	kinds := []string{policy.Automatic, "judge", "person"}
	switch asked := cmp.Or(req.Decision, req.Held); {
	case asked != "" && !slices.Contains(kinds, asked):
		return Answer{Err: fmt.Errorf("unknown Cedar decision kind %q", asked)}
	case req.Decision != "":
		kinds = []string{req.Decision}
	case req.Held != "":
		kinds = []string{policy.Automatic, req.Held}
	case !req.JudgeAsked:
		kinds = []string{policy.Automatic, "person"}
	}
	policies := c.view(request)
	unread := c.unreadPerPolicy(policies, e)
	var a Answer
	if len(unread) == 0 {
		a = c.ask(e, request, kinds)
	} else {
		a = c.askUnread(e, request, kinds, policies, unread)
	}
	for _, g := range e.stale {
		a.StaleGroups = append(a.StaleGroups, groupAddress(g.ID))
	}
	a.StaleGroups = orderedUnique(a.StaleGroups)
	return a
}

// askUnread decides where some policy of the resource view reads a group this broker has not read
// freshly, weighing each policy over every membership of the unread groups that policy itself
// reads.
//
// A kind allows only where no forbid can be satisfied under any of those memberships and some one
// permit is satisfied under all of them. Taking an unread group as "not a member", as a single
// pass does, lets a forbid that reads it fall away and allows what it would have refused; trying
// only "in every unread group" and "in none" misses a policy that mixes them, such as one that
// reads in A and not in B. Each policy is weighed over its own groups alone, so the cost is per
// policy rather than over the revision's groups, and a policy that reads no unread group is
// weighed once, exactly as it was.
//
// A kind that is neither a certain allow nor a certain deny goes on to the next, stricter kind,
// as a denial does, so an unread group can move the answer from automatic to a person's approval.
// StaleWouldAllow is set whenever some membership would have allowed a kind that was not taken,
// whether the answer ended in a denial or in a stricter kind: it grants nothing, and tells the
// caller that the doubt is an unread group, so a live grant pauses rather than ends.
func (c *Compiled) askUnread(e requestEntities, request types.Request, kinds []string, policies cedar.PolicyMap, unread map[types.PolicyID][]types.EntityUID) Answer {
	// The alternatives are bounded before any is evaluated: past the bound nothing is authorized,
	// and the unread group is what the caller is told, so no grant ends on a count.
	alternatives := 0
	for _, mine := range unread {
		if len(mine) > unreadGroupLimit {
			return Answer{StaleWouldAllow: true}
		}
		alternatives += 1 << len(mine)
	}
	if alternatives > unreadAlternativeLimit {
		return Answer{StaleWouldAllow: true}
	}
	var a Answer
	person := e.entities[e.person]
	fresh := slices.Collect(person.Parents.All())
	defer func() {
		person.Parents = types.NewEntityUIDSet(fresh...)
		e.entities[e.person] = person
	}()
	for _, kind := range kinds {
		e.context["decision"] = types.String(kind)
		request.Context = types.NewRecord(e.context)
		var permitAlways, permitEver, forbidAlways, forbidEver bool
		var allowing []string
		for _, id := range slices.Sorted(maps.Keys(policies)) {
			p := policies[id]
			always, ever, faults := weigh(e, request, person, fresh, id, p, unread[id])
			if len(faults) != 0 {
				a.fail(faults)
				continue
			}
			if (*xast.Policy)(p.AST()).Effect == xast.EffectPermit {
				permitAlways, permitEver = permitAlways || always, permitEver || ever
				if always {
					allowing = append(allowing, string(id))
				}
				continue
			}
			forbidAlways, forbidEver = forbidAlways || always, forbidEver || ever
			if ever {
				a.Forbids = append(a.Forbids, string(id))
			}
		}
		if len(a.Errors) != 0 {
			break
		}
		if permitEver && !forbidAlways && !(permitAlways && !forbidEver) {
			// Some membership allows this kind and some does not.
			a.StaleWouldAllow = true
		}
		if permitAlways && !forbidEver {
			a.Kind, a.Policies = kind, orderedUnique(allowing)
			a.Forbids = orderedUnique(a.Forbids)
			return a
		}
	}
	a.Forbids = orderedUnique(a.Forbids)
	a.Errors, a.ErrorTexts = orderedUnique(a.Errors), orderedUnique(a.ErrorTexts)
	if len(a.Errors) == 0 {
		a.Policies = a.Forbids
	}
	return a
}

// unreadPerPolicy is the unread groups each policy of policies reads, by policy ID, leaving out
// every policy that reads none. An empty answer is a decision no unread group can change, which
// takes the one pass it always took.
func (c *Compiled) unreadPerPolicy(policies cedar.PolicyMap, e requestEntities) map[types.PolicyID][]types.EntityUID {
	if len(e.stale) == 0 || e.person.Type == "" {
		return nil
	}
	var unread map[types.PolicyID][]types.EntityUID
	for id := range policies {
		var mine []types.EntityUID
		for _, g := range c.policyGroups[id] {
			if slices.Contains(e.stale, g) {
				mine = append(mine, g)
			}
		}
		if len(mine) == 0 {
			continue
		}
		if unread == nil {
			unread = make(map[types.PolicyID][]types.EntityUID, len(policies))
		}
		unread[id] = mine
	}
	return unread
}

// weigh reports whether one policy is satisfied under every membership of the unread groups it
// reads, and whether under any. A policy that reads none is weighed once, on the facts as read.
func weigh(e requestEntities, request types.Request, person types.Entity, fresh []types.EntityUID,
	id types.PolicyID, p *cedar.Policy, mine []types.EntityUID,
) (always, ever bool, faults []types.DiagnosticError) {
	one := cedar.PolicyMap{id: p}
	always = true
	for member := range 1 << len(mine) {
		parents := slices.Clone(fresh)
		for i, g := range mine {
			if member&(1<<i) != 0 {
				parents = append(parents, g)
			}
		}
		person.Parents = types.NewEntityUIDSet(parents...)
		e.entities[e.person] = person
		_, diag := cedar.Authorize(one, e.entities, request)
		if len(diag.Errors) != 0 {
			return false, false, diag.Errors
		}
		// A one-policy view answers Allow with its permit among the reasons, or Deny with its
		// forbid among them; a policy that matched nothing leaves the reasons empty either way.
		if len(diag.Reasons) != 0 {
			ever = true
		} else {
			always = false
		}
	}
	return always, ever, nil
}

// groupsNamed is the Group entities one policy can read, in the order of their IDs. A Cedar
// condition cannot compute an entity and the schema gives the context no Group-typed field, so a
// group is named only as a literal: in the principal scope, which Cedar lets name one entity and
// never a set, or in a condition.
func groupsNamed(tree *xast.Policy) []types.EntityUID {
	var named []types.EntityUID
	remember := func(entity types.EntityUID) {
		if entity.Type == "Group" && !slices.Contains(named, entity) {
			named = append(named, entity)
		}
	}
	remember(scopedEntity(tree.Principal))
	for _, condition := range tree.Conditions {
		xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
			if entity, ok := literal[types.EntityUID](n); ok {
				remember(entity)
			}
			return true
		})
	}
	slices.SortFunc(named, func(a, b types.EntityUID) int { return cmp.Compare(a.ID, b.ID) })
	return named
}

// view is the policies of request's resource, or every policy where that resource has no view.
func (c *Compiled) view(request types.Request) cedar.PolicyMap {
	if policies, ok := c.resourceViews[resourceKey{request.Action, request.Resource}]; ok {
		return policies
	}
	return c.policies
}

func (c *Compiled) ask(e requestEntities, request types.Request, kinds []string) Answer {
	var a Answer
	policies := c.view(request)
	for _, kind := range kinds {
		e.context["decision"] = types.String(kind)
		request.Context = types.NewRecord(e.context)
		decision, diag := cedar.Authorize(policies, e.entities, request)
		a.fail(diag.Errors)
		if decision == cedar.Deny {
			a.Forbids = append(a.Forbids, reasonIDs(diag.Reasons)...)
		}
		if len(a.Errors) != 0 {
			break
		}
		if decision == cedar.Allow {
			a.Kind = kind
			a.Policies = reasonIDs(diag.Reasons)
			break
		}
	}
	a.Forbids = orderedUnique(a.Forbids)
	a.Errors, a.ErrorTexts = orderedUnique(a.Errors), orderedUnique(a.ErrorTexts)
	if a.Kind == "" && len(a.Errors) == 0 {
		a.Policies = a.Forbids
	}
	return a
}

func reasonIDs(reasons []types.DiagnosticReason) []string {
	var ids []string
	if len(reasons) != 0 {
		ids = make([]string, 0, len(reasons))
	}
	for _, r := range reasons {
		ids = append(ids, string(r.PolicyID))
	}
	return orderedUnique(ids)
}

func orderedUnique(s []string) []string { slices.Sort(s); return slices.Compact(s) }
