package contracts

import (
	"encoding/json"
	"strings"
)

// DispatchStatusCommentActor is the system author of generated parent and child status comments.
const DispatchStatusCommentActor = "parent-status-rule"

func IsDispatchStatusCommentActor(kind, id string) bool {
	return kind == "system" && id == DispatchStatusCommentActor
}

// RedactDispatchStatusComment leaves the visible steps of a generated status comment intact.
// Callers must verify its system author first: a person's text can contain the same words.
// The text can also be one block of the comment, without the introductory paragraph.
func RedactDispatchStatusComment(body string, sees func(project string) bool) (string, bool) {
	hidden := func(key string) bool {
		project, ok := IssueProject(key)
		return ok && !sees(project)
	}
	var result strings.Builder
	changed := false
	offset := 0
	for line := range strings.SplitSeq(body, "\n") {
		projected := line
		if rest, bullet := strings.CutPrefix(line, "- "); bullet {
			key, verb, _ := strings.Cut(rest, " ")
			if hidden(key) {
				switch {
				case strings.HasPrefix(verb, "moved from `"):
					projected = "- an issue moved (`include_children`)"
				case strings.HasPrefix(verb, "removed from "):
					projected = "- an issue was removed (`unlink_children`)"
				default:
					projected = "- an issue"
				}
			}
		} else if strings.HasPrefix(line, "Dispatch ") {
			for _, phrase := range [...]string{"'s status change of ", " with ", "Dispatch removed this issue from ", "reopened ", "because "} {
				before, after, found := strings.Cut(projected, phrase)
				if !found {
					continue
				}
				end := strings.IndexAny(after, " ,.")
				if end > 0 && hidden(after[:end]) {
					projected = before + phrase + "an issue" + after[end:]
				}
			}
		}
		if !changed && projected != line {
			result.Grow(len(body))
			result.WriteString(body[:offset])
			changed = true
		}
		if changed {
			result.WriteString(projected)
			if offset+len(line) < len(body) {
				result.WriteByte('\n')
			}
		}
		offset += len(line) + 1
	}
	if !changed {
		return body, false
	}
	return result.String(), true
}

func IsDispatchStatusCommentEvent(eventType, actorKind, actorID string) bool {
	return strings.HasPrefix(eventType, "comment.") && IsDispatchStatusCommentActor(actorKind, actorID)
}

// The body and the event's structured references can both name the same hidden child.
func RedactDispatchStatusCommentPayload(payload map[string]json.RawMessage, sees func(project string) bool) (json.RawMessage, error) {
	changed := redactEventReferences(payload, func(key string) bool {
		project, ok := IssueProject(key)
		return ok && !sees(project)
	})
	var body string
	if json.Unmarshal(payload["body"], &body) == nil {
		if projected, redacted := RedactDispatchStatusComment(body, sees); redacted {
			payload["body"], _ = json.Marshal(projected)
			changed = true
		}
	}
	if !changed {
		return nil, nil
	}
	return json.Marshal(payload)
}
