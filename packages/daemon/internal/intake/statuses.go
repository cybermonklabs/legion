package intake

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func rawStatuses(value json.RawMessage) ([]record.CommitStatus, string) {
	if value == nil || string(value) == "null" {
		return nil, ""
	}
	var incoming []struct {
		Context   string                   `json:"context"`
		State     record.CommitStatusState `json:"state"`
		CreatedAt *string                  `json:"created_at"`
	}
	if err := json.Unmarshal(value, &incoming); err != nil {
		return nil, "is not a list of commit statuses"
	}
	seen := make(map[string]struct{}, len(incoming))
	statuses := make([]record.CommitStatus, 0, len(incoming))
	for i, item := range incoming {
		if item.Context == "" {
			return nil, fmt.Sprintf("names no context at entry %d", i)
		}
		switch item.State {
		case record.CommitStatusSuccess, record.CommitStatusFailure, record.CommitStatusError:
		default:
			return nil, fmt.Sprintf("names %q in the state %q, which is not success, failure or error", item.Context, item.State)
		}
		if item.CreatedAt == nil {
			return nil, fmt.Sprintf("names %q with no created_at", item.Context)
		}
		createdAt, err := time.Parse(time.RFC3339, *item.CreatedAt)
		if err != nil {
			return nil, fmt.Sprintf("names %q with the created_at %q, which is no RFC 3339 time", item.Context, *item.CreatedAt)
		}
		if _, duplicate := seen[item.Context]; duplicate {
			return nil, fmt.Sprintf("names the context %q twice", item.Context)
		}
		seen[item.Context] = struct{}{}
		statuses = append(statuses, record.CommitStatus{Context: item.Context, State: item.State, CreatedAt: createdAt.UTC()})
	}
	slices.SortFunc(statuses, func(a, b record.CommitStatus) int { return strings.Compare(a.Context, b.Context) })
	return statuses, ""
}
