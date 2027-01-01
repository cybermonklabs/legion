package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type PathValues interface {
	PathValue(name string) string
}

type StepPath map[string]string

// PathValue is the value of the wildcard name, "" for one the path does not fill.
func (path StepPath) PathValue(name string) string {
	return path[name]
}

type RuleCaller struct {
	Actor      model.Actor       `json:"-" dispatch:"private"`
	Human      bool              `json:"-" dispatch:"private"`
	Credential *model.Credential `json:"-" dispatch:"private"`
	Broker     bool              `json:"-" dispatch:"private"`
	Project    ProjectTie        `json:"-" dispatch:"private"`
	Session    string            `json:"-" dispatch:"private"`
	Viewer     model.Viewer      `json:"-" dispatch:"private"`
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

func (caller RuleCaller) WithViewer(ctx context.Context, q Queryer) (RuleCaller, error) {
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
	if held, carried := ViewerFrom(ctx); carried {
		viewer = held
	}
	reader := caller.Actor.Reader()
	reader.Viewer = &viewer
	return reader
}

func (caller RuleCaller) ReadsProjects(context.Context) (model.Viewer, error) {
	return caller.Viewer, nil
}

type RuleStep struct {
	Route    *ApiRoute  `json:"-" dispatch:"private"`
	Path     PathValues `json:"-" dispatch:"private"`
	SentPath string     `json:"-" dispatch:"private"`
	Decoded  *V2Request `json:"-" dispatch:"private"`
}
