package issuekit

import (
	"encoding/json"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/apiform"
)

// ParseIssueDueDate reads an omitted date, a date to clear, or a calendar day.
func ParseIssueDueDate(raw json.RawMessage) (day *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, core.Errorf(apicode.DueDateInput, `due_date must be a calendar day "YYYY-MM-DD" or null`)
		}
		parsed, err := time.Parse(time.DateOnly, value)
		if err != nil || parsed.Year() < 1 || parsed.Format(time.DateOnly) != value {
			return nil, core.Errorf(apicode.DueDateInput, `due_date must be a calendar day "YYYY-MM-DD" from 0001-01-01 to 9999-12-31 (got %q)`, value)
		}
		return &value, nil
	})
}
