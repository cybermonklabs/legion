package access

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// EventRecordProjectSQL names the event's project, including when its owner supplies the key.
const EventRecordProjectSQL = `coalesce(e.project_key, i.project_key, ar.project_key)`

// EventRecordFromSQL joins each event to its issue and document.
const EventRecordFromSQL = `
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
`

// AskProjectScope names the project and text filters of an ask read.
type AskProjectScope struct {
	Project               []string `query:"project"`
	ExcludeProject        []string `query:"exclude_project"`
	ExcludeQuestionPrefix string   `query:"exclude_question_prefix"`
}

// AskProjectKeys returns the nonblank project values from an ask read.
func AskProjectKeys(values []string) []string {
	keys := make([]string, 0, len(values))
	for _, value := range values {
		if key := strings.TrimSpace(value); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// AskFilterKind maps the query's kind to the stored ask kind.
func AskFilterKind(kind string) (string, error) {
	switch kind {
	case "", "approval":
		return kind, nil
	case "ask":
		return "question", nil
	default:
		return "", core.Errorf(apicode.InvalidQuery, "kind must be approval or ask")
	}
}
