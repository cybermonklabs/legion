package main

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

type answer struct {
	Status int
	Header http.Header
	Body   []byte
	asked  window

	questionMap json.RawMessage
}

type window struct {
	start, end time.Time
}

type comparer struct {
	*sidebyside.ComparisonContext
	accepted      []acceptance
	here, counted []int
	route         string
}

func newComparer() *comparer {
	c := &comparer{ComparisonContext: sidebyside.NewComparisonContext()}
	c.SetRowAcceptance(c.acceptsRow)
	return c
}

func (c *comparer) setRequest(route string, at int) {
	c.route = route
	c.SetRequest(route, at)
}

func (got answer) comparison() sidebyside.ComparisonAnswer {
	return sidebyside.ComparisonAnswer{Status: got.Status, Header: got.Header, Body: got.Body,
		Started: got.asked.start, Finished: got.asked.end, QuestionMapState: got.questionMap}
}

func (c *comparer) answers(at int, left, right served) ([]sidebyside.ComparisonDifference, error) {
	c.SetRequest(c.route, at)
	found, err := c.AnswersAt(at, left.answer.comparison(), right.answer.comparison())
	return slices.DeleteFunc(found, func(d sidebyside.ComparisonDifference) bool {
		return d.Where == "body /error" && sameRefusal(d.Base, d.Head, left.sent.Body, right.sent.Body)
	}), err
}

// refusedMember finds the member that the refusal of a delegation-only token names, in the refusal as JSON.
var refusedMember = regexp.MustCompile(`member \\"([^"\\]+)\\" is not a text or placement field`)

const refusedMemberMatch = "the server walks the body's members in a random order and names the first that the token may not set: the refusals match where each " +
	"names a member of the body it was sent and they say the same but for it"

// sameRefusal holds two refusals to name each a member of the body its side was sent (refusedMember).
func sameRefusal(left, right string, leftBody, rightBody []byte) bool {
	named := func(refusal string, body []byte) bool {
		found := refusedMember.FindStringSubmatch(refusal)
		var members map[string]json.RawMessage
		return found != nil && json.Unmarshal(body, &members) == nil && members[found[1]] != nil
	}
	return named(left, leftBody) && named(right, rightBody) &&
		refusedMember.ReplaceAllString(left, "") == refusedMember.ReplaceAllString(right, "")
}

func (c *comparer) lists(at int, left, right served) ([]sidebyside.ComparisonDifference, error) {
	c.SetRequest(c.route, at)
	return c.Lists(at, left.answer.comparison(), right.answer.comparison(), left.list, right.list)
}
