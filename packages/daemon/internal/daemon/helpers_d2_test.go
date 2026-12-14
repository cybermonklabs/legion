package daemon

import (
	"encoding/json"
	"time"
)

// artifactShown is Dispatch's answer of GET /api/v1/artifacts/{id} for a primary document of
// issue whose approval is approval.
func artifactShown(issue string, approval map[string]any) string {
	raw, err := json.Marshal(map[string]any{"issue_key": issue, "primary": true, "slug": "spec", "approval": approval})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// reviewShown is the approval of an artifact read that shows the review in state of version, at
// latest version latest, by by, of kind, carrying carries (nil for none), at seq.
func reviewShown(state string, version, latest int, by map[string]any, kind any, carries any, seq int64, at time.Time) map[string]any {
	shown := map[string]any{"state": state, "version": version, "latest_version": latest, "seq": seq, "at": at.Format(time.RFC3339Nano),
		"kind": kind, "carries_version": carries}
	if len(by) > 0 {
		shown["by"] = map[string]any{"kind": by["kind"], "id": by["id"]}
	}
	return shown
}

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
