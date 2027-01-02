package actors

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) SuspendIssue(context.Context, string, string, func(context.Context) (bool, error), ...func(context.Context, runtime.ActRead) error) error {
	return nil
}
func (r *Runtime) ProjectSandboxes(context.Context) ([]runtime.ProjectSandbox, error)        { return nil, nil }
func (r *Runtime) ProjectSandboxesFromAPI(context.Context) ([]runtime.ProjectSandbox, error) { return nil, nil }
func (r *Runtime) DeleteProjectSandbox(context.Context, string) error                      { return nil }
func (r *Runtime) ReleaseProjectController(context.Context, claim.Token) error               { return nil }
