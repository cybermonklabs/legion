package dispatch

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// RoleFailure is one failed start or one lost process of a launch of an issue's role. Dispatch keeps it as
// the issue's issue.role_failed event, one for each role, task, launch and kind.
type RoleFailure struct {
	Kind      string    `json:"kind"`
	Role      string    `json:"role"`
	Task      string    `json:"task,omitempty"`
	TaskIssue string    `json:"task_issue,omitempty"`
	Session   string    `json:"session,omitempty"`
	Cause     string    `json:"cause"`
	Detail    string    `json:"detail,omitempty"`
	Launch    uint64    `json:"launch"`
	At        time.Time `json:"at"`
}

// RoleFailureClient writes an issue's agent failures. A Dispatch that does not serve the route answers it
// with no route, and the outbox row waits for one that does.
type RoleFailureClient interface {
	PostRoleFailure(ctx context.Context, issue string, failure RoleFailure) error
}

type roleFailureWrite struct {
	RoleFailure
	Actor actor `json:"actor"`
}

func (c *HTTPClient) PostRoleFailure(ctx context.Context, issue string, failure RoleFailure) error {
	return c.request(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(issue)+"/role-failures",
		roleFailureWrite{RoleFailure: failure, Actor: c.actor(issue)}, nil)
}
