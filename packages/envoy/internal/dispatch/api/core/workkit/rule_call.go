package workkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type RuleCaller struct {
	Actor      model.Actor         `json:"-" dispatch:"private"`
	Human      bool                `json:"-" dispatch:"private"`
	Credential *model.Credential   `json:"-" dispatch:"private"`
	Broker     bool                `json:"-" dispatch:"private"`
	Project    sightkit.ProjectTie `json:"-" dispatch:"private"`
	Session    string              `json:"-" dispatch:"private"`
	Viewer     model.Viewer        `json:"-" dispatch:"private"`
}

func (caller RuleCaller) PersonPod() bool {
	return caller.Credential != nil && caller.Credential.PersonPod
}

func (caller RuleCaller) Delegated() bool {
	return caller.Credential != nil && caller.Credential.Delegated
}

func (caller RuleCaller) Writing(actor model.Actor) IssueWriter {
	return IssueWriter{Actor: actor, Credential: caller.Credential, Caller: caller.Actor, CallerProject: caller.Project}
}

func (caller RuleCaller) WithViewer(ctx context.Context, q wirekit.Queryer) (RuleCaller, error) {
	viewer, err := access.Resolve(asof.WithoutCut(ctx), q, caller.Actor)
	if err != nil {
		return RuleCaller{}, err
	}
	caller.Viewer = viewer
	return caller, nil
}

// Reader is the caller as the reader of rows, with the sight that the context holds for it, or its
// own where the context holds none.
func (caller RuleCaller) Reader(ctx context.Context) model.Actor {
	viewer := caller.Viewer
	if held, carried := sightkit.ViewerFrom(ctx); carried {
		viewer = held
	}
	reader := caller.Actor.Reader()
	reader.Viewer = &viewer
	return reader
}

func (caller RuleCaller) ReadsProjects(context.Context) (model.Viewer, error) {
	return caller.Viewer, nil
}
