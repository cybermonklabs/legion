package wirekit

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

func ParseOptionalRFC3339(query url.Values, name string, fallback time.Time) (time.Time, error) {
	if !query.Has(name) {
		return fallback, nil
	}
	return parseRFC3339(name, query.Get(name))
}

func parseRFC3339(name, text string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(text))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC3339 timestamp", name)
	}
	return parsed, nil
}

func ParseOptionalWindow(query url.Values) (from, to *time.Time, err error) {
	return ParseWindow(WindowBound{Name: "from", Text: query.Get("from")}, WindowBound{Name: "to", Text: query.Get("to")})
}

type WindowBound struct {
	Name, Text string `json:"-" dispatch:"private"`
}

func ParseWindow(sinceBound, untilBound WindowBound) (since, until *time.Time, err error) {
	if since, err = sinceBound.parsed(); err != nil {
		return nil, nil, err
	}
	if until, err = untilBound.parsed(); err != nil {
		return nil, nil, err
	}
	if since != nil && until != nil && !since.Before(*until) {
		return nil, nil, fmt.Errorf("%s must be before %s", sinceBound.Name, untilBound.Name)
	}
	return since, until, nil
}

func (bound WindowBound) parsed() (*time.Time, error) {
	if strings.TrimSpace(bound.Text) == "" {
		return nil, nil
	}
	parsed, err := parseRFC3339(bound.Name, bound.Text)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}
