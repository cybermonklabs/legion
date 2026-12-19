package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// OutageWriter is the daemon's write of its project's one outage issue through Dispatch's dedicated
// route, POST /api/v2/projects/{key}/legion-outages. It is apart from Client because only the
// production client writes it; a Client that is not an OutageWriter has no outage route, and a
// core_outage row it is asked to carry waits rather than being spent.
type OutageWriter interface {
	// OutageJoin adds one undelivered obligation, with the last start error it knows or the text
	// that says none is recorded, to the project's outage item, opening the item's issue first if
	// it has none. It answers the issue's key.
	OutageJoin(ctx context.Context, join OutageJoin) (string, error)
	// OutageEnd closes the item's issue through Dispatch's ordinary close; a repeat closes nothing.
	// An end that arrives before its item's join opened the issue is refused to be retried.
	OutageEnd(ctx context.Context, project string, item, effect int64) error
}

// OutageJoin is one obligation an outage item gathers, keyed by the core effect that raised it.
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

// OutageKey is the idempotency key of one outage write: the effect it carries, so a retry of the
// same effect replays Dispatch's first answer (or recovers it after a lost answer) and a different
// body under it is refused (422 KEY_REUSED).
func OutageKey(project string, item, effect int64) string {
	return fmt.Sprintf("core-outage:%s:%d:%d", project, item, effect)
}

func outagePath(project string) string {
	return "/api/v2/projects/" + url.PathEscape(project) + "/legion-outages"
}

// OutageJoin implements OutageWriter.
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

// OutageEnd implements OutageWriter.
func (c *HTTPClient) OutageEnd(ctx context.Context, project string, item, effect int64) error {
	if err := c.requestKeyed(ctx, http.MethodPost, outagePath(project), OutageKey(project, item, effect),
		outageBody{Action: "end", Item: item, Effect: effect}, nil); err != nil {
		return fmt.Errorf("end outage item %d of %s: %w", item, project, err)
	}
	return nil
}
