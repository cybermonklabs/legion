package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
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
	Body     []byte     `json:"-" dispatch:"private"`
	Decoded  *V2Request `json:"-" dispatch:"private"`
	// file says the call sends a file of the caller's, which the check never sees.
	File      bool                                           `json:"-" dispatch:"private"`
	StandIns  []StandIn                                      `json:"-" dispatch:"private"`
	Linked    refs.Scope                                     `json:"-" dispatch:"private"`
	RefusalOf func(error) (status int, code, message string) `json:"-" dispatch:"private"`
}

func (step *RuleStep) Send(standIn, value string) {
	filled := StepPath{}
	for _, name := range routing.PatternWildcards(step.Route.Pattern) {
		filled[name] = strings.ReplaceAll(step.Path.PathValue(name), standIn, value)
	}
	step.Path, step.SentPath = filled, strings.ReplaceAll(step.SentPath, standIn, value)
	step.Body = bytes.ReplaceAll(step.Body, []byte(standIn), []byte(value))
}

func (step *RuleStep) LeavePath(answer CapabilityStepAnswer) {
	held := NewStandIn(StandIn{Pending: answer})
	step.StandIns, step.SentPath = append(slices.Clip(step.StandIns), held), held.Id
}

// pending is the answer of the first stand-in that the step still sends, nil where it sends none.
func (step *RuleStep) Pending() *CapabilityStepAnswer {
	for index := range step.StandIns {
		if id := step.StandIns[index].Id; strings.Contains(step.SentPath, id) || bytes.Contains(step.Body, []byte(id)) {
			return &step.StandIns[index].Pending
		}
	}
	return nil
}

func (step *RuleStep) LongValue(human bool) *longValue {
	var body any
	if step.Decoded != nil {
		body = step.Decoded.Body
	}
	return longValueOf(step.Route.Method+" "+step.Route.Pattern, step.Path, body, human)
}

// knownPath is the path of the step's call, "" while it holds a stand-in for anything but an id
// that the request itself gives.
func (step *RuleStep) KnownPath() string {
	path := step.SentPath
	for _, held := range step.StandIns {
		if held.Names != nil && IsDocumentID(held.Names.Document) {
			path = strings.ReplaceAll(path, held.Id, held.Names.Document)
		}
		if strings.Contains(path, held.Id) {
			return ""
		}
	}
	return path
}

func (step RuleStep) MemberSent(member string) bool {
	parent, child, nested := strings.Cut(member, ".")
	value, sent := step.Decoded.Members[parent]
	if !sent || !nested {
		return sent
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(value, &members) != nil {
		return false
	}
	_, sent = members[child]
	return sent
}

func (step RuleStep) LeftOutRefusal(err error) *apicode.Refused {
	var refusal *apicode.Refused
	if !errors.As(err, &refusal) || refusal.Input == "" || step.Decoded == nil || step.Decoded.Body == nil || step.MemberSent(refusal.Input) {
		return nil
	}
	if member, _, _ := strings.Cut(refusal.Input, "."); !DeclaresMember(MembersDeclaredBy(reflect.TypeOf(step.Decoded.Body)), member) {
		return nil
	}
	return refusal
}
