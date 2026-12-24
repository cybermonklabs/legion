package githubrest

import (
	"context"
	"net/url"
	"strings"
)

type Comparison struct {
	Status  string `json:"status"`
	AheadBy int    `json:"ahead_by"`
}

func (c Client) Compare(ctx context.Context, base, head string) (Comparison, error) {
	var comparison Comparison
	err := c.Get(ctx, "/compare/"+RefPath(base)+"..."+RefPath(head)+"?per_page=1", &comparison)
	return comparison, err
}

func RefPath(branch string) string {
	return strings.ReplaceAll(url.PathEscape(branch), "%2F", "/")
}
