package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire/legion"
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

func OutageKey(project string, item, effect int64) string {
	return fmt.Sprintf("core-outage:%s:%d:%d", project, item, effect)
}

func outagePath(project string) string {
	return "/api/v2/projects/" + url.PathEscape(project) + "/legion-outages"
}

func (c *HTTPClient) OutageJoin(ctx context.Context, join OutageJoin) (string, error) {
	var answer legion.OutageRecord
	err := c.requestKeyed(ctx, http.MethodPost, outagePath(join.Project), OutageKey(join.Project, join.Item, join.Effect), legion.OutageInput{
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
		legion.OutageInput{Action: "end", Item: item, Effect: effect}, nil); err != nil {
		return fmt.Errorf("end outage item %d of %s: %w", item, project, err)
	}
	return nil
}
