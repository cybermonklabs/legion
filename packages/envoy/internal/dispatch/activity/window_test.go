package activity

import (
	"errors"
	"testing"
	"time"
)

func TestAWindowIsHalfOpenAndAtMostSevenDays(t *testing.T) {
	at := func(text string) *time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			t.Fatal(err)
		}
		return &parsed
	}
	for _, c := range []struct {
		name     string
		from, to *time.Time
		member   string
	}{
		{"no from", nil, at("2027-01-02T00:00:00Z"), "from"},
		{"no to", at("2027-01-02T00:00:00Z"), nil, "to"},
		{"to at from", at("2027-01-02T00:00:00Z"), at("2027-01-02T00:00:00Z"), "to"},
		{"to before from", at("2027-01-02T00:00:00Z"), at("2027-01-01T23:59:59.999999999Z"), "to"},
		{"a nanosecond past seven days", at("2027-01-02T00:00:00Z"), at("2027-01-09T00:00:00.000000001Z"), "to"},
	} {
		_, err := NewWindow(c.from, c.to)
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Member != c.member {
			t.Errorf("%s: got %v, want a refusal of %s", c.name, err, c.member)
		}
	}
	window, err := NewWindow(at("2027-01-02T01:00:00+01:00"), at("2027-01-09T00:00:00Z"))
	if err != nil {
		t.Fatalf("seven days: %v", err)
	}
	if window.From.Location() != time.UTC || !window.From.Equal(*at("2027-01-02T00:00:00Z")) {
		t.Errorf("from is %v, want 2027-01-02T00:00:00Z in UTC", window.From)
	}
	if !window.Holds(window.From) || window.Holds(window.To) || !window.Holds(window.To.Add(-time.Nanosecond)) {
		t.Errorf("the window must hold from and not to")
	}
	before := window.From.Add(-time.Hour)
	if window.Touches(before, &window.From) || !window.Touches(before, nil) || window.Touches(window.To, nil) {
		t.Errorf("a span ending at from, or starting at to, must not touch the window; an open span from before must")
	}
}

func TestAFigureThatIsNotKnownIsNullBesideItsReason(t *testing.T) {
	zero, unknown := Known(0)
	if zero == nil || *zero != 0 || unknown != nil {
		t.Errorf("a proved zero must be a known 0 with no Unknown: got %v, %v", zero, unknown)
	}
	count, unknown := NotKnown[int](ReasonStoreRefused, "the store refused the read")
	if count != nil || unknown == nil || unknown.Reason != ReasonStoreRefused {
		t.Errorf("a figure that is not known must be null beside its reason: got %v, %v", count, unknown)
	}
	if key := KeyOf(Request{By: ByIssue, State: StateStuck}); key != (Key{By: ByIssue, State: StateStuck}) {
		t.Errorf("KeyOf gives %v", key)
	}
}
