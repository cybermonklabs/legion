package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

type OutageJoin struct {
	Project   string
	Item      int64
	Effect    int64
	Kind      string
	Subject   string
	Episode   int64
	LastError string
}

type outageBody struct {
	Action    string `json:"action"`
	Item      int64  `json:"item"`
	Effect    int64  `json:"effect"`
	Kind      string `json:"kind,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Episode   int64  `json:"episode,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

type outageAnswer struct {
	Issue string `json:"issue"`
}

func OutageKey(project string, item, effect int64) string {
	return fmt.Sprintf("core-outage:%s:%d:%d", project, item, effect)
}

func outagePath(project string) string {
	return "/api/v2/projects/" + url.PathEscape(project) + "/legion-outages"
}

func (c *HTTPClient) OutageJoin(ctx context.Context, join OutageJoin) (string, error) {
	var answer outageAnswer
	err := c.requestKeyed(ctx, http.MethodPost, outagePath(join.Project), OutageKey(join.Project, join.Item, join.Effect), outageBody{
		Action: "join", Item: join.Item, Effect: join.Effect, Kind: join.Kind, Subject: join.Subject,
		Episode: join.Episode, LastError: join.LastError,
	}, &answer)
	if err != nil {
		return "", fmt.Errorf("join outage item %d of %s: %w", join.Item, join.Project, err)
	}
	return answer.Issue, nil
}

func (c *HTTPClient) OutageEnd(ctx context.Context, project string, item, effect int64) error {
	if err := c.requestKeyed(ctx, http.MethodPost, outagePath(project), OutageKey(project, item, effect),
		outageBody{Action: "end", Item: item, Effect: effect}, nil); err != nil {
		return fmt.Errorf("end outage item %d of %s: %w", item, project, err)
	}
	return nil
}
