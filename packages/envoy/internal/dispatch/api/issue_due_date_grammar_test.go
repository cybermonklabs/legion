package api

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// TestAnIssueDueDateIsADayOrNothing holds parseIssueDueDate's grammar: absent leaves the field alone;
// JSON null clears it; a JSON string in YYYY-MM-DD from 0001-01-01 to 9999-12-31 that formats back
// to itself with no trimming is taken; and any other string or JSON type is refused with
// DUE_DATE_INPUT.
func TestAnIssueDueDateIsADayOrNothing(t *testing.T) {
	t.Parallel()

	t.Run("absent", func(t *testing.T) {
		day, provided, err := parseIssueDueDate(nil)
		if err != nil || provided || day != nil {
			t.Fatalf("parseIssueDueDate(nil) = (%v, %v, %v), want (nil, false, nil)", day, provided, err)
		}
	})

	t.Run("null", func(t *testing.T) {
		day, provided, err := parseIssueDueDate(json.RawMessage("null"))
		if err != nil || !provided || day != nil {
			t.Fatalf("parseIssueDueDate(null) = (%v, %v, %v), want (nil, true, nil)", day, provided, err)
		}
	})

	for _, want := range []string{
		"2026-12-03",
		"2026-11-01",
		"2024-02-29",
		"0001-01-01",
		"9999-12-31",
	} {
		t.Run("accepted/"+want, func(t *testing.T) {
			raw, _ := json.Marshal(want)
			day, provided, err := parseIssueDueDate(raw)
			if err != nil || !provided || day == nil || *day != want {
				t.Fatalf("parseIssueDueDate(%s) = (%v, %v, %v), want (%q, true, nil)", raw, day, provided, err, want)
			}
		})
	}

	refused := []struct {
		name string
		raw  string
	}{
		{name: "non-leap feb 29", raw: `"2026-02-29"`},
		{name: "month 13", raw: `"2026-13-01"`},
		{name: "single-digit month", raw: `"2026-2-01"`},
		{name: "us slash date", raw: `"12/03/2026"`},
		{name: "empty string", raw: `""`},
		{name: "leading space", raw: `" 2026-12-03"`},
		{name: "trailing space", raw: `"2026-12-03 "`},
		{name: "timestamp", raw: `"2026-12-03T00:00:00Z"`},
		{name: "year zero", raw: `"0000-01-01"`},
		{name: "number", raw: `20261203`},
		{name: "bool", raw: `true`},
		{name: "object", raw: `{}`},
		{name: "array", raw: `[]`},
	}
	for _, tc := range refused {
		t.Run("refused/"+tc.name, func(t *testing.T) {
			day, _, err := parseIssueDueDate(json.RawMessage(tc.raw))
			if err == nil {
				t.Fatalf("parseIssueDueDate(%s) = %v, want DUE_DATE_INPUT refusal", tc.raw, day)
			}
			var apiErr *apiError
			if !errors.As(err, &apiErr) || apiErr.code != apicode.DueDateInput {
				t.Fatalf("parseIssueDueDate(%s) error = %v, want apicode.DueDateInput", tc.raw, err)
			}
		})
	}
}
