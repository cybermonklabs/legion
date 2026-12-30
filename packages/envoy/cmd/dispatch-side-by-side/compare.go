package main

import (
	"encoding/json"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

// comparer is the comparison of one world, and the differences its subject accepts: here are those that
// the request under comparison can still meet, and counted is how often each was met.
type comparer struct {
	*comparison.Context
	accepted      []acceptance
	here, counted []int
}

func newComparer() *comparer {
	c := &comparer{Context: comparison.New()}
	c.SetRowAcceptance(c.acceptsRow)
	return c
}

func (c *comparer) answers(caller string, left, right served) ([]comparison.Difference, error) {
	found, err := c.Answers(left.answer, right.answer)
	return slices.DeleteFunc(found, func(d comparison.Difference) bool {
		if d.Where != "body /error" || caller != delegationOnly || !sameRefusal(left, right) {
			return false
		}
		c.Note(aRefusedMember, d.Where)
		return true
	}), err
}

const (
	delegationOnly     = "delegation-only"
	delegationOnlyCode = "DELEGATION_ONLY_TOKEN"
)

var refusedMember = regexp.MustCompile(`member "([^"\\]+)" is not a text or placement field`)

var aRefusedMember = comparison.Rule{Name: "the member that the refusal of a delegation-only token names", Why: "the server walks the body's members in a random order and names the first " +
	"that the token may not set: the refusals match where each names a member of the body it was sent and they say the same but for it"}

func sameRefusal(left, right served) bool {
	but := func(side served) (string, bool) {
		var refusal struct{ Code, Error string }
		var members map[string]json.RawMessage
		if json.Unmarshal(side.answer.Body, &refusal) != nil || refusal.Code != delegationOnlyCode || json.Unmarshal(side.sent.Body, &members) != nil {
			return "", false
		}
		named := refusedMember.FindStringSubmatch(refusal.Error)
		return refusedMember.ReplaceAllString(refusal.Error, ""), named != nil && members[named[1]] != nil
	}
	l, lok := but(left)
	r, rok := but(right)
	return lok && rok && l == r
}
