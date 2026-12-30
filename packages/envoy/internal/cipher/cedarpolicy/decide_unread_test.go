package cedarpolicy

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// standing is what a test directory knows of one person's membership of one group.
type standing int

const (
	notMember standing = iota
	member
	unread
)

func (s standing) String() string {
	switch s {
	case member:
		return "member"
	case unread:
		return "unread"
	}
	return "not-member"
}

// testGroups answers each group's standing for the one person these tests ask as. Three answers
// are kept apart, which is the whole point: known not to be a member, unknown, and known to be a
// member. record.GroupStanding reads the second return as freshness, so an unread group is one
// this broker has not read, not one the person is absent from.
type testGroups map[string]standing

func (g testGroups) Membership(group, _ string) (listed, fresh bool) {
	switch g[group] {
	case member:
		return true, true
	case unread:
		return false, false
	}
	return false, true
}

const (
	groupA = "a@example.com"
	groupB = "b@example.com"
	asker  = "bob@example.com"
)

// mixedRows is an unconditional permit, and a forbid that refuses only someone in A and not in B.
// Neither "in every unread group" nor "in none" reaches the membership the forbid wants, so a
// build that tried only those two allows what this must refuse.
func mixedRows() []policyrev.PolicyRow {
	return []policyrev.PolicyRow{
		permit("open", `permit(principal,action == Action::"use",resource) when {context.decision == "automatic"};`),
		forbid("a-not-b", `forbid(principal,action == Action::"use",resource) when {principal in Group::"`+groupA+
			`" && !(principal in Group::"`+groupB+`")};`),
	}
}

func askUse(c *Compiled, groups testGroups) Answer {
	return c.Authorize(Request{
		Action: policy.ActionUse, ResourceType: "Credential", Name: "github.a",
		Requester: policy.Requester{Person: true, Operator: asker}, Groups: groups,
	})
}

// TestAForbidOnAnUnreadGroupNeverSilentlyAllows: a forbid that reads a group this broker has not
// read must not fall away. Taking an unread group as "not a member" satisfies the permit, leaves
// the forbid unmatched and allows the request, which is the defect: the person may well be in the
// group the forbid names.
//
// The answer is a refusal whose doubt is the unread group (StaleWouldAllow), so a live grant
// pauses rather than ends. Its control is the same request with the group read: in it the person
// is not a member, the forbid cannot match, and the request is allowed — so this fails on a build
// that refused whatever the group said.
func TestAForbidOnAnUnreadGroupNeverSilentlyAllows(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("open", `permit(principal,action == Action::"use",resource) when {context.decision == "automatic"};`),
		forbid("in-a", `forbid(principal,action == Action::"use",resource) when {principal in Group::"`+groupA+`"};`),
	))
	if a := askUse(c, testGroups{groupA: unread}); a.Kind != "" || !a.StaleWouldAllow {
		t.Fatalf("with %s unread the answer is %+v; want no kind and the unread group as its doubt", groupA, a)
	}
	if a := askUse(c, testGroups{groupA: notMember}); a.Kind != policy.Automatic {
		t.Fatalf("the control, the same request with %s read and the person not in it, = %+v; want it allowed", groupA, a)
	}
	if a := askUse(c, testGroups{groupA: member}); a.Kind != "" || a.StaleWouldAllow {
		t.Fatalf("with %s read and the person in it, = %+v; want a plain refusal, with no unread doubt", groupA, a)
	}
}

// TestAMixedForbidIsWeighedOverEveryMembership: the case that distinguishes weighing every
// membership from trying only "in every unread group" and "in none". The forbid refuses someone
// in A and not in B, so it can match only in a mixture. Every combination of the three standings
// is read, and each answer must be the one a broker that knew the memberships would give.
func TestAMixedForbidIsWeighedOverEveryMembership(t *testing.T) {
	c := compiledFor(t, appRows(mixedRows()...))
	for _, row := range []struct {
		a, b          standing
		kind          string
		staleMayAllow bool
	}{
		// Known facts alone: the forbid matches in A and not in B, and nowhere else.
		{member, notMember, "", false},
		{member, member, policy.Automatic, false},
		{notMember, notMember, policy.Automatic, false},
		{notMember, member, policy.Automatic, false},
		// A unread: the person may be in A, and with B known absent the forbid may match.
		{unread, notMember, "", true},
		// A unread but B known present: the forbid cannot match whatever A says, so no doubt.
		{unread, member, policy.Automatic, false},
		// B unread: the forbid can match only where the person is in A.
		{member, unread, "", true},
		{notMember, unread, policy.Automatic, false},
		// Both unread: the mixture in A and not in B is reachable, so the request is refused.
		{unread, unread, "", true},
	} {
		t.Run(fmt.Sprintf("a=%s/b=%s", row.a, row.b), func(t *testing.T) {
			a := askUse(c, testGroups{groupA: row.a, groupB: row.b})
			if a.Kind != row.kind || a.StaleWouldAllow != row.staleMayAllow {
				t.Fatalf("answer %+v; want kind %q and StaleWouldAllow %t", a, row.kind, row.staleMayAllow)
			}
		})
	}
}

// TestAnUnlessOnAnUnreadGroupIsWeighed: a permit whose unless clause reads an unread group is not
// proved, because the membership that would disable it is reachable. With the group read the same
// permit allows, so this is not a build that refuses whenever a group appears.
func TestAnUnlessOnAnUnreadGroupIsWeighed(t *testing.T) {
	c := compiledFor(t, appRows(permit("unless-a",
		`permit(principal,action == Action::"use",resource) when {context.decision == "automatic"} unless {principal in Group::"`+groupA+`"};`)))
	if a := askUse(c, testGroups{groupA: unread}); a.Kind != "" || !a.StaleWouldAllow {
		t.Fatalf("with %s unread the answer is %+v; want no kind, since the membership that disables the permit is reachable", groupA, a)
	}
	if a := askUse(c, testGroups{groupA: notMember}); a.Kind != policy.Automatic {
		t.Fatalf("the control, with %s read, = %+v; want it allowed", groupA, a)
	}
}

// TestAnUnreadGroupNoPolicyReadsBlocksNothing: a group left unread that no policy of this
// resource reads changes no answer and costs no extra evaluation, since it is the common state of
// a deployment whose directory is behind on some group it no longer uses.
func TestAnUnreadGroupNoPolicyReadsBlocksNothing(t *testing.T) {
	c := compiledFor(t, appRows(permit("open",
		`permit(principal,action == Action::"use",resource) when {context.decision == "automatic"};`)))
	a := askUse(c, testGroups{"unrelated@example.com": unread})
	if a.Kind != policy.Automatic || a.StaleWouldAllow {
		t.Fatalf("an unread group no policy reads gave %+v; want the answer the read facts give", a)
	}
}

// TestAnUnreadGroupMovesTheAnswerToTheStricterKind: an unread group can leave the automatic kind
// uncertain while a person's approval is certain, and the answer is then the approval — the
// stricter of the two, and the one a request in that state should get. StaleWouldAllow is set all
// the same, because a membership would have allowed the kind that was not taken; it grants
// nothing, and Label reads it only where nothing was allowed.
func TestAnUnreadGroupMovesTheAnswerToTheStricterKind(t *testing.T) {
	c := compiledFor(t, appRows(
		permit("auto-in-a", `permit(principal in Group::"`+groupA+`",action == Action::"use",resource) when {context.decision == "automatic"};`),
		permit("person", `permit(principal,action == Action::"use",resource) when {context.decision == "person"};`),
	))
	if a := askUse(c, testGroups{groupA: member}); a.Kind != policy.Automatic {
		t.Fatalf("with %s read and the person in it, = %+v; want the automatic kind", groupA, a)
	}
	a := askUse(c, testGroups{groupA: unread})
	if a.Kind != "person" {
		t.Fatalf("with %s unread the answer is %+v; want the stricter person kind, which is certain", groupA, a)
	}
	if !a.StaleWouldAllow {
		t.Error("StaleWouldAllow is false though a membership would have allowed the automatic kind")
	}
	if got := Label(a, LabelFacts{}); got == policy.ReasonRequesterGroupUnread {
		t.Errorf("Label read StaleWouldAllow for an answer that allowed a kind, giving %q", got)
	}
}

// TestTheUnreadBoundAuthorizesNothing: past the bound on the memberships one decision weighs,
// nothing is authorized and the unread group is the doubt, so a live grant pauses rather than
// ends. The bound is read before any membership is evaluated, so a revision built to be the worst
// case answers promptly rather than working through 2^n of them.
//
// The forbid can never hold, so only the bound refuses. The control is the same policy at the bound,
// which is weighed and allowed.
func TestTheUnreadBoundAuthorizesNothing(t *testing.T) {
	groupsOf := func(n int) ([]policyrev.PolicyRow, testGroups) {
		condition, groups := "", testGroups{}
		for i := range n {
			name := fmt.Sprintf("g%02d@example.com", i)
			groups[name] = unread
			if i > 0 {
				condition += " && "
			}
			condition += `principal in Group::"` + name + `"`
		}
		condition += ` && !(principal in Group::"g00@example.com")`
		return []policyrev.PolicyRow{
			permit("open", `permit(principal,action == Action::"use",resource) when {context.decision == "automatic"};`),
			forbid("many", `forbid(principal,action == Action::"use",resource) when {`+condition+`};`),
		}, groups
	}
	rows, groups := groupsOf(unreadGroupLimit)
	c := compiledFor(t, appRows(rows...))
	if a := askUse(c, groups); a.Kind != policy.Automatic {
		t.Fatalf("the control, %d unread groups, gave %+v; want it weighed and allowed", unreadGroupLimit, a)
	}
	rows, groups = groupsOf(unreadGroupLimit + 1)
	over := compiledFor(t, appRows(rows...))
	done := make(chan Answer, 1)
	go func() { done <- askUse(over, groups) }()
	select {
	case a := <-done:
		if a.Kind != "" || !a.StaleWouldAllow {
			t.Fatalf("past the bound the answer is %+v; want nothing authorized and the unread group as its doubt", a)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a decision past the bound did not answer; the bound must be read before any membership is evaluated")
	}
}

// TestEveryAnswerMatchesKnowingTheMemberships: over many small generated policy sets, the answer
// under unread groups is allowed where every membership allows, refused where none does, and records
// the doubt wherever the memberships disagree.
//
// This is the whole rule read a second way: the implementation weighs each policy over its own
// groups, and this weighs the decision over every membership of both. They part where permits allow
// every membership only together: the implementation refuses that, the safe side, and this seed
// draws no such set.
func TestEveryAnswerMatchesKnowingTheMemberships(t *testing.T) {
	conditions := []string{
		`principal in Group::"` + groupA + `"`,
		`!(principal in Group::"` + groupA + `")`,
		`principal in Group::"` + groupB + `"`,
		`principal in Group::"` + groupA + `" && !(principal in Group::"` + groupB + `")`,
		`principal in Group::"` + groupA + `" || principal in Group::"` + groupB + `"`,
		`context.decision == "automatic"`,
	}
	random := rand.New(rand.NewPCG(1, 2))
	for run := range 200 {
		var rows []policyrev.PolicyRow
		rows = append(rows, permit("open", `permit(principal,action == Action::"use",resource) when {context.decision == "automatic"};`))
		for i := range 1 + random.IntN(3) {
			text := `(principal,action == Action::"use",resource) when {` + conditions[random.IntN(len(conditions))] + `};`
			if random.IntN(2) == 0 {
				rows = append(rows, permit(fmt.Sprintf("p%d", i), "permit"+text))
			} else {
				rows = append(rows, forbid(fmt.Sprintf("f%d", i), "forbid"+text))
			}
		}
		c := compiledFor(t, appRows(rows...))
		got := askUse(c, testGroups{groupA: unread, groupB: unread})
		allowed, refused := 0, 0
		for _, a := range []standing{notMember, member} {
			for _, b := range []standing{notMember, member} {
				if askUse(c, testGroups{groupA: a, groupB: b}).Kind != "" {
					allowed++
				} else {
					refused++
				}
			}
		}
		switch {
		case refused == 0 && got.Kind == "":
			t.Fatalf("run %d: every membership allows, yet the unread answer is %+v, over %v", run, got, rows)
		case allowed == 0 && got.Kind != "":
			t.Fatalf("run %d: no membership allows, yet the unread answer is %+v, over %v", run, got, rows)
		case allowed != 0 && refused != 0 && got.Kind != "" && !got.StaleWouldAllow:
			t.Fatalf("run %d: the memberships disagree, yet the unread answer %+v records no doubt, over %v", run, got, rows)
		case allowed != 0 && refused != 0 && got.Kind == "" && !got.StaleWouldAllow:
			t.Fatalf("run %d: the memberships disagree, yet the refusal %+v records no doubt, over %v", run, got, rows)
		}
	}
}

// TestAdministerTakesTheCredential: administer is the credential's own action, and the converted
// permit names the credential, so a name an App and a profile of it share resolves to the
// credential. Resolving it to the profile refuses every administrator who is not the owner.
func TestAdministerTakesTheCredential(t *testing.T) {
	rows := appRows(permit("administer",
		`permit(principal,action == Action::"administer",resource == Credential::"github.a.read") when {true};`))
	rows.Credentials = append(rows.Credentials, policyrev.CredentialRow{
		Name: "github.a.read", StoreID: "secret/shared",
		Attributes: policyrev.CredentialAttributes{Kind: "github-app", Owner: "shared", Tier: "human", AppID: "789"},
	})
	c := compiledFor(t, rows)
	a := c.Authorize(Request{Action: "administer", Name: "github.a.read",
		Requester: policy.Requester{Person: true, Operator: asker}})
	if a.Err != nil || a.Kind == "" || !slices.Contains(a.Policies, "administer") {
		t.Fatalf("administer on a name an App and a profile share = %+v; want the credential's permit to decide it", a)
	}
}
