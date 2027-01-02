// Package atefake runs local processes behind the Agent Substrate Control API.
//
// The fake matches the pinned fork in three areas only: request validation, where every Control
// RPC that it serves first refuses unknown fields and runs the fork's own validators with every
// preview gate off but ExternalVolumes and EgressTCPHostnameRules, and those two on only for a
// request with the Ate-Preview-Allowed header; store outcomes, where it follows the fork's store
// checks for the resources it models; and the calls and states that Legion's actor runtime,
// session owners and recovery tests use. ARCHITECTURE.md lists all three.
package atefake

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/atefake/internal/fork/apierror"
	"github.com/sjawhar/legion/atefake/internal/fork/apivalidation"
	"github.com/sjawhar/legion/atefake/internal/fork/defaults"
	"github.com/sjawhar/legion/atefake/internal/fork/preview"
	"github.com/sjawhar/legion/atefake/internal/fork/resources"
	"github.com/sjawhar/legion/atefake/internal/fork/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

type Config struct {
	StateDir          string                       `json:"-"`
	CgroupRoot        string                       `json:"cgroup_root"`
	Templates         map[string]Template          `json:"templates"`
	Workers           map[string]map[string]string `json:"workers"`
	TerminationBudget time.Duration                `json:"-"`
	ProcessTimeout    time.Duration                `json:"-"`
}

type Template struct {
	Command        []string          `json:"command"`
	WorkerSelector map[string]string `json:"worker_selector"`
	ExternalVolume bool              `json:"external_volume"`
}

const externalVolume = "volume"

type Paths struct {
	Share, Volume, Metadata string
}

type actorID struct{ space, name string }

type localActor struct {
	record              *ateapi.Actor
	policy              *ateapi.EgressPolicy
	paths               Paths
	proc                *process
	processBootTemplate *ateapi.ObjectRef
	activation          string
	// requestID is the CreateOptions.request_id of the create that made the actor, or empty.
	requestID string
}

type worker struct {
	record      *ateapi.Worker
	terminating bool
	signaled    map[*process]signaled
}

type signaled struct {
	actor      *localActor
	activation string
}

type Server struct {
	ateapi.UnimplementedControlServer

	mu          sync.Mutex
	cfg         Config
	gates       *preview.Gates
	actors      map[actorID]*localActor
	actorLeases map[actorID]*actorLease
	workers     map[string]*worker
	nodes       map[string]nodeState
	orphans     map[*process]signaled
	faults      map[string]fault
	closed      chan struct{}
	drains      sync.WaitGroup
	budgetTimer func(time.Duration) <-chan time.Time
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func New(cfg Config) (*Server, error) {
	if cfg.StateDir == "" {
		return nil, errors.New("state directory is required")
	}
	if cfg.TerminationBudget < 0 {
		return nil, errors.New("termination budget cannot be negative")
	}
	if cfg.ProcessTimeout < 0 {
		return nil, errors.New("process timeout cannot be negative")
	}
	if cfg.TerminationBudget == 0 {
		cfg.TerminationBudget = 30 * time.Minute
	}
	if cfg.ProcessTimeout == 0 {
		cfg.ProcessTimeout = time.Minute
	}
	root, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	cfg.StateDir = root
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	templates := make(map[string]Template, len(cfg.Templates))
	for name, tmpl := range cfg.Templates {
		if len(tmpl.Command) == 0 || tmpl.Command[0] == "" {
			return nil, fmt.Errorf("template %q has no command", name)
		}
		templates[name] = Template{Command: slices.Clone(tmpl.Command), WorkerSelector: maps.Clone(tmpl.WorkerSelector), ExternalVolume: tmpl.ExternalVolume}
	}
	cfg.Templates = templates
	workers := cfg.Workers
	cfg.Workers = nil
	if workers == nil {
		workers = map[string]map[string]string{"local": nil}
	}
	gates, err := preview.New(string(preview.GateExternalVolumes), string(preview.GateEgressTCPHostnameRules))
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, gates: gates, actors: make(map[actorID]*localActor), workers: make(map[string]*worker, len(workers)), faults: make(map[string]fault), closed: make(chan struct{}), budgetTimer: time.After}
	s.actorLeases = make(map[actorID]*actorLease)
	s.nodes = make(map[string]nodeState, len(workers))
	s.orphans = make(map[*process]signaled)
	for name, labels := range workers {
		if !label.MatchString(name) {
			return nil, fmt.Errorf("invalid worker name %q", name)
		}
		s.workers[name] = &worker{record: &ateapi.Worker{
			Metadata: newMetadata("", name), WorkerNamespace: "local", WorkerPool: name,
			WorkerPod: name, WorkerPodUid: newUID(), NodeName: name, Labels: maps.Clone(labels),
			Status: &ateapi.WorkerStatus{State: ateapi.WorkerState_WORKER_STATE_ACTIVE},
		}}
		s.nodes[name] = nodeState{}
	}
	return s, nil
}

func (s *Server) Register(g *grpc.Server) {
	ateapi.RegisterControlServer(g, s)
	registerAdmin(g, s)
}

func (s *Server) Close() error {
	s.mu.Lock()
	select {
	case <-s.closed:
	default:
		close(s.closed)
	}
	var err error
	for _, a := range s.actors {
		err = errors.Join(err, a.stop())
	}
	for p := range s.orphans {
		err = errors.Join(err, s.stopOrphan(p))
	}
	s.mu.Unlock()
	s.drains.Wait()
	return err
}

func (s *Server) Paths(ref *ateapi.ObjectRef) (Paths, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(refID(ref))
	if err != nil {
		return Paths{}, grpcError(actorReadError(refID(ref), err))
	}
	return a.paths, nil
}

func refID(ref *ateapi.ObjectRef) actorID       { return actorID{ref.GetAtespace(), ref.GetName()} }
func metaID(m *ateapi.ResourceMetadata) actorID { return actorID{m.GetAtespace(), m.GetName()} }

func newUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func newMetadata(space, name string) *ateapi.ResourceMetadata {
	now := timestamppb.Now()
	return &ateapi.ResourceMetadata{Atespace: space, Name: name, Uid: newUID(), Version: 1, CreateTime: now, UpdateTime: now}
}

func bump(m *ateapi.ResourceMetadata) {
	m.Version++
	m.UpdateTime = timestamppb.Now()
}

func (s *Server) find(id actorID) (*localActor, error) {
	a := s.actors[id]
	if a == nil {
		return nil, store.ErrNotFound
	}
	return a, nil
}

func actorReadError(id actorID, err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return apierror.NotFound("Actor %s not found", resources.ActorRef{Atespace: id.space, Name: id.name}).WithCause(err)
	}
	return err
}

func (s *Server) template(ref *ateapi.ObjectRef) (Template, error) {
	if t, ok := s.cfg.Templates[ref.GetAtespace()+"/"+ref.GetName()]; ok {
		return t, nil
	}
	if t, ok := s.cfg.Templates[ref.GetName()]; ok {
		return t, nil
	}
	return Template{}, errActorTemplateNotFound
}

func (s *Server) CreateActor(ctx context.Context, r *ateapi.CreateActorRequest) (*ateapi.Actor, error) {
	in := r.GetActor()
	if err := checkRequest(ctx, s.gates, ateapi.Control_CreateActor_FullMethodName, apivalidation.ValidateCreateActorRequest, r, func() {
		if in != nil {
			scrubResourceMetadataForCreate(in.Metadata)
			in.Status = nil
			defaults.Apply(in)
		}
	}); err != nil {
		return nil, err
	}
	ctx = previewContext(ctx, s.gates)
	requestID := r.GetOptions().GetRequestId()
	return call(ctx, s, "CreateActor", nil, func() (*ateapi.Actor, error) {
		id := metaID(in.GetMetadata())
		// As the fork's ServiceImpl.CreateActor (cmd/ateapi/internal/controlapi/actor.go:81-85 and 165-172 at
		// cybermonklabs/substrate release-2027-01-01.5): a create whose request ID is the one the actor of its name was
		// created with returns that actor as it is now, before any check of the template, and never AlreadyExists. A create
		// with another request ID, or none, of a name that holds an actor is AlreadyExists.
		if a := s.actors[id]; a != nil && requestID != "" && a.requestID == requestID {
			return proto.CloneOf(a.record), nil
		}
		tmpl, err := s.template(in.GetActorTemplate())
		if err != nil {
			return nil, err
		}
		if tmpl.ExternalVolume && in.GetSourceTag() != nil {
			return nil, apierror.FailedPrecondition("Tag cloning does not support ActorTemplates with external volumes")
		}
		if tmpl.ExternalVolume && !s.gates.IsEnabledFor(ctx, preview.GateExternalVolumes) {
			return nil, resources.ToAPIError(field.ErrorList{field.Forbidden(field.NewPath("actor", "actor_template"),
				"ActorTemplates with external volumes require the ExternalVolumes preview gate to be enabled on the server and the client to opt in to preview features (kubectl ate --preview, or the "+preview.Header+" header)")})
		}
		if s.actors[id] != nil {
			return nil, grpcError(apierror.AlreadyExists("Actor %s already exists", id.name))
		}
		if in.GetSourceTag() != nil {
			return nil, status.Error(codes.Unimplemented, "source tags are not supported by the local fake")
		}
		a := proto.CloneOf(in)
		a.Metadata = newMetadata(id.space, id.name)
		a.Status = &ateapi.ActorStatus{State: ateapi.ActorState_ACTOR_STATE_SUSPENDED}
		if tmpl.ExternalVolume {
			a.Status.ExternalVolumes = []*ateapi.ActorExternalVolume{{Name: externalVolume}}
		}
		root := filepath.Join(s.cfg.StateDir, "actors", a.Metadata.Uid)
		p := Paths{Share: filepath.Join(root, "share"), Volume: filepath.Join(root, "volume"), Metadata: metadataDir(root, "")}
		for _, dir := range []string{p.Share, p.Volume, p.Metadata} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, status.Error(codes.Internal, errors.Join(err, os.RemoveAll(root)).Error())
			}
		}
		entry := &localActor{record: a, paths: p, requestID: requestID}
		if err := entry.writeMetadata(""); err != nil {
			return nil, status.Error(codes.Internal, errors.Join(err, os.RemoveAll(root)).Error())
		}
		s.actors[id] = entry
		return proto.CloneOf(a), nil
	})
}

func (s *Server) GetActor(ctx context.Context, r *ateapi.GetActorRequest) (*ateapi.Actor, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_GetActor_FullMethodName, apivalidation.ValidateGetActorRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "GetActor", nil, func() (*ateapi.Actor, error) {
		id := refID(r.GetActor())
		a, err := s.find(id)
		if err != nil {
			return nil, actorReadError(id, err)
		}
		return proto.CloneOf(a.record), nil
	})
}

func (s *Server) ListActors(ctx context.Context, r *ateapi.ListActorsRequest) (*ateapi.ListActorsResponse, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_ListActors_FullMethodName, apivalidation.ValidateListActorsRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "ListActors", nil, func() (*ateapi.ListActorsResponse, error) {
		space := r.GetAtespace()
		var actors []*ateapi.Actor
		for id, a := range s.actors {
			if space == "" || id.space == space {
				actors = append(actors, a.record)
			}
		}
		l, key := listing{kindActor, space, 1}, func(a *ateapi.Actor) []string { return []string{a.GetMetadata().GetName()} }
		if space == "" {
			l.keyParts = 2
			key = func(a *ateapi.Actor) []string {
				return []string{a.GetMetadata().GetAtespace(), a.GetMetadata().GetName()}
			}
		}
		actors, token, err := page(r.GetOptions(), l, actors, key)
		return &ateapi.ListActorsResponse{Actors: actors, NextPageToken: token}, err
	})
}

func (s *Server) UpdateActor(ctx context.Context, r *ateapi.UpdateActorRequest) (*ateapi.Actor, error) {
	in := r.GetActor()
	if err := checkRequest(ctx, s.gates, ateapi.Control_UpdateActor_FullMethodName, apivalidation.ValidateUpdateActorRequest, r, func() {
		if in != nil {
			scrubResourceMetadataForUpdate(in.Metadata)
			in.Status = nil
		}
	}); err != nil {
		return nil, err
	}
	ref := resources.ActorRefFromActor(in)
	precondition := store.PreconditionFrom(in)
	id := metaID(in.GetMetadata())
	var lease *actorLease
	defer func() { s.releaseActorLease(id, lease) }()
	return call(ctx, s, "UpdateActor", func() error {
		var err error
		lease, err = s.acquireActorLease(ctx, id)
		return err
	}, func() (*ateapi.Actor, error) {
		if err := precondition.ValidateRequired(); err != nil {
			return nil, actorWriteError(ref, precondition.UID, err)
		}
		a, err := s.find(id)
		if err != nil {
			return nil, actorWriteError(ref, precondition.UID, err)
		}
		if err := precondition.Check(a.record.Metadata); err != nil {
			return nil, actorWriteError(ref, precondition.UID, err)
		}
		if a.record.Metadata.GetDeleteTime() != nil {
			return nil, apierror.FailedPrecondition("Actor %s is being deleted", ref)
		}
		updated := proto.CloneOf(in)
		updated.Status, updated.Metadata = a.record.Status, a.record.Metadata
		defaults.Apply(updated)
		if errs := apivalidation.ValidateActorUpdate(previewContext(ctx, s.gates), s.gates, field.NewPath("actor"), updated, a.record, false); len(errs) > 0 {
			return nil, resources.ToAPIError(errs)
		}
		if !proto.Equal(a.record.ActorTemplate, updated.ActorTemplate) {
			if state := a.record.Status.GetState(); state != suspended {
				return nil, apierror.FailedPrecondition("actor must be %s to change its actor template (got: %s)", suspended, state)
			}
			tmpl, err := s.template(updated.GetActorTemplate())
			if err != nil {
				return nil, err
			}
			if old, err := s.template(a.record.ActorTemplate); err == nil && old.ExternalVolume != tmpl.ExternalVolume {
				return nil, apierror.FailedPrecondition(
					"volumes differ between the current and the new actor template; volumes must be identical to repoint an actor")
			}
		}
		a.record = updated
		bump(a.record.Metadata)
		return proto.CloneOf(a.record), nil
	})
}
