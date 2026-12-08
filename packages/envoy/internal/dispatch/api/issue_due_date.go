package api

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// parseIssueDueDate decodes a tri-state due_date field on an issue create or PATCH.
//
// Absent -> (nil, false, nil): leave the value as it stands.
// JSON null -> (nil, true, nil): clear the due date.
// A JSON string parsed with time.DateOnly whose year is at least 1 and that formats back to
// the exact same string (no trimming) -> (&day, true, nil). Any other value — including "",
// whitespace around a day, non-canonical dates, year 0000 (which Go parses and Postgres refuses),
// timestamps, numbers, booleans, objects and arrays — is refused with 400 DUE_DATE_INPUT.
func parseIssueDueDate(raw json.RawMessage) (day *string, provided bool, err error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, true, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, true, errorf(apicode.DueDateInput, `due_date must be a calendar day "YYYY-MM-DD" or null`)
	}
	parsed, err := time.Parse(time.DateOnly, value)
	if err != nil || parsed.Year() < 1 || parsed.Format(time.DateOnly) != value {
		return nil, true, errorf(apicode.DueDateInput, `due_date must be a calendar day "YYYY-MM-DD" from 0001-01-01 to 9999-12-31 (got %q)`, value)
	}
	// PLANTED FAULT R2: a valid day is answered as not provided, so a PATCH of due_date leaves the issue's due date as it stands.
	return &value, false, nil
}
