package projectaccess

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

const (
	publicVisibilityPrefix = "/api/v2/projects/"
	publicVisibilitySuffix = "/public-visibility"
)

// Public reads current public usability without using cached or kept project answers.
func (c *Client) Public(ctx context.Context, project string) (bool, error) {
	path := publicVisibilityPrefix + url.PathEscape(project) + publicVisibilitySuffix
	reply, err := c.read.Get(ctx, c.Commit, path, nil)
	if err != nil {
		return false, err
	}
	if reply.Status != http.StatusOK {
		return false, fmt.Errorf("projectaccess: dispatch answered %s %d, which is no public classification", path, reply.Status)
	}
	var answer struct {
		Project    string `json:"project"`
		Visibility string `json:"visibility"`
	}
	decoder := json.NewDecoder(bytes.NewReader(reply.Body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil {
		return false, fmt.Errorf("projectaccess: decode dispatch's answer to %s: %w", path, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return false, fmt.Errorf("projectaccess: dispatch's public classification has trailing data")
	}
	if answer.Project != project {
		return false, fmt.Errorf("projectaccess: dispatch answered %s for the project %q", path, answer.Project)
	}
	switch answer.Visibility {
	case VisibilityPublic:
		return true, nil
	case VisibilityPrivate:
		return false, nil
	}
	return false, fmt.Errorf("%w: %q for %s", ErrUnknownVisibility, answer.Visibility, project)
}
