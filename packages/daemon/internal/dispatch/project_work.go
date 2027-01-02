package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/legion"
)

// ProjectWork reads the order in which the issues of the project start. Where Dispatch can read none, the answer says why
// and can give the order of the issues' ranks.
func (c *HTTPClient) ProjectWork(ctx context.Context, project string) (issues.ProjectWork, error) {
	var work struct {
		issues.ProjectWork
		Revision *int64 `json:"revision"`
	}
	if err := c.request(ctx, http.MethodGet, internalProjectPath(project)+"/work", nil, &work); err != nil {
		return issues.ProjectWork{}, err
	}
	noList := work.Unread == nil && work.Keys == nil || work.Ranks != nil && (work.Ranks.Order == nil || work.Ranks.Unread == nil)
	if work.Project != project || work.Revision == nil || *work.Revision < 0 || noList {
		return issues.ProjectWork{}, fmt.Errorf("Dispatch returned an invalid order of %s", project)
	}
	work.ProjectWork.Revision = *work.Revision
	return work.ProjectWork, nil
}

// ProjectKeys lists the projects that Dispatch shows the caller. A redirect is an error.
func (c *HTTPClient) ProjectKeys(ctx context.Context) ([]string, error) {
	projects, err := wholeList(ctx, c, c.readBack, "/api/v2/projects", func(listed projectResponse) string { return listed.Key })
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(projects))
	for _, listed := range projects {
		keys = append(keys, listed.Key)
	}
	return keys, nil
}

const admissionBlockNotFound = "ADMISSION_BLOCK_NOT_FOUND"

// AdmissionBlock reads the newest admission block that Dispatch stored of the project's daemon, nil where it stored none.
// A redirect is an error.
func (c *HTTPClient) AdmissionBlock(ctx context.Context, project string) (*legion.ProjectAdmissionBlock, error) {
	var block legion.ProjectAdmissionBlock
	_, err := c.exchange(ctx, c.readBack, http.MethodGet, internalProjectPath(project)+"/admission-block", "", nil, &block)
	var refusal *Error
	switch {
	case errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == admissionBlockNotFound:
		return nil, nil
	case err != nil:
		return nil, err
	case block.Project != project:
		return nil, fmt.Errorf("Dispatch returned an admission block of a project other than %s", project)
	}
	return &block, nil
}
