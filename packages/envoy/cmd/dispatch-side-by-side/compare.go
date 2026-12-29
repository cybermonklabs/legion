package main

import (
	"encoding/json"
	"net/http"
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

func (c *comparer) answers(at int, left, right answer) ([]sidebyside.ComparisonDifference, error) {
	c.SetRequest(c.route, at)
	return c.AnswersAt(at, left.comparison(), right.comparison())
}

func (c *comparer) lists(at int, left, right served) ([]sidebyside.ComparisonDifference, error) {
	c.SetRequest(c.route, at)
	return c.Lists(at, left.answer.comparison(), right.answer.comparison(), left.list, right.list)
}
