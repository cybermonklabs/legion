//go:build testhooks

package apitest

import (
	"github.com/google/uuid"
)

func OutsideTaskTakeBody(issue, team string, revision int64, repo, role string) map[string]any {
	return WithFields(TakeTaskBody(team, uuid.NewString(), revision), map[string]any{
		"team_issue": issue, "architect_session": "session-architect", "capability": map[string]string{"repository": repo, "role": role},
	})
}
