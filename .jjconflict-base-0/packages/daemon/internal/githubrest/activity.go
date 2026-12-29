package githubrest

import (
	"context"
	"net/url"
	"time"
)

type Activity struct {
	Type      string    `json:"activity_type"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Ref       string    `json:"ref"`
	Timestamp time.Time `json:"timestamp"`
	Actor     struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"actor"`
}

func (c Client) BranchActivity(ctx context.Context, branch string) ([]Activity, error) {
	var activity []Activity
	query := url.Values{"ref": {"refs/heads/" + branch}, "per_page": {"100"}}
	if err := c.Get(ctx, "/activity?"+query.Encode(), &activity); err != nil {
		return nil, err
	}
	return activity, nil
}
