package daemon

import (
	"encoding/json"
	"time"
)

// listed is the maker's review of version in state, made at at, as Dispatch's review list answers
// it.
func (m whoMaker) listed(state string, version int, at time.Time) map[string]any {
	review := map[string]any{"version": version, "state": state, "actor": map[string]any{"kind": m.actor.Kind, "id": m.actor.ID},
		"created_at": at.Format(time.RFC3339Nano), "reason": nil, "carries_version": nil}
	if m.kind != nil {
		review["kind"] = *m.kind
	}
	if m.carries != nil {
		review["carries_version"] = *m.carries
	}
	if state == "changes_requested" {
		review["reason"] = "name the rollback path"
	}
	return review
}

// reviewList is reviews, newest first, as GET /api/v1/artifacts/{id}/reviews answers them.
func reviewList(reviews ...map[string]any) string {
	raw, err := json.Marshal(append([]map[string]any{}, reviews...))
	if err != nil {
		panic(err)
	}
	return string(raw)
}
