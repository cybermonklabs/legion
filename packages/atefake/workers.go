package atefake

import (
	"context"
	"errors"
	"maps"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/apierror"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/apivalidation"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func labelsMatch(labels, selector map[string]string) bool {
	for k, want := range selector {
		if got, ok := labels[k]; !ok || got != want {
			return false
		}
	}
	return true
}

type nodeState struct {
	err  error
	gone bool
}

func (n nodeState) answering() bool { return n.err == nil && !n.gone }

func (n nodeState) dialError() error {
	if n.gone {
		return ErrNoWorkerOnNode
	}
	return n.err
}

func (s *Server) eligible(w *worker, a *localActor) bool {
	tmpl, _ := s.template(a.record.ActorTemplate)
	return labelsMatch(w.record.Labels, tmpl.WorkerSelector) && labelsMatch(w.record.Labels, a.record.GetWorkerSelector().GetMatchLabels())
}

func (s *Server) chooseWorker(a *localActor) *worker {
	var chosen *worker
	for name, w := range s.workers {
		if w.record.Status.State != ateapi.WorkerState_WORKER_STATE_ACTIVE || s.nodes[w.record.NodeName].gone || !s.eligible(w, a) {
			continue
		}
		if name == a.record.Status.AssignedNode {
			return w
		}
		if chosen == nil || name < chosen.record.Metadata.Name {
			chosen = w
		}
	}
	return chosen
}

func (s *Server) getWorker(ref *ateapi.ObjectRef) (*worker, error) {
	w := s.workers[ref.GetName()]
	if w == nil {
		return nil, status.Errorf(codes.NotFound, "worker %q not found", ref.GetName())
	}
	return w, nil
}

func (s *Server) SetWorkerLabels(name string, labels map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.getWorker(&ateapi.ObjectRef{Name: name})
	if err != nil {
		return err
	}
	w.record.Labels = maps.Clone(labels)
	bump(w.record.Metadata)
	return nil
}

// SetNodeError injects the node's response error independently of its worker
// record. Nil restores the node's normal response.
func (s *Server) SetNodeError(name string, err error) error {
	return s.setNodeState(name, nodeState{err: err})
}

// SetNodeGone models deletion of the Node object, not proof that the node's
// processes have stopped.
func (s *Server) SetNodeGone(name string) error {
	return s.setNodeState(name, nodeState{gone: true})
}

func (s *Server) setNodeState(name string, node nodeState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.nodes[name]; !ok {
		return status.Errorf(codes.NotFound, "node %q not found", name)
	}
	s.nodes[name] = node
	return nil
}

func (s *Server) ListWorkers(ctx context.Context, r *ateapi.ListWorkersRequest) (*ateapi.ListWorkersResponse, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_ListWorkers_FullMethodName, apivalidation.ValidateListWorkersRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "ListWorkers", nil, func() (*ateapi.ListWorkersResponse, error) {
		workers := make([]*ateapi.Worker, 0, len(s.workers))
		for _, w := range s.workers {
			workers = append(workers, w.record)
		}
		workers, token, err := page(r.GetOptions(), listing{kindWorker, "", 1}, workers, func(w *ateapi.Worker) []string { return []string{w.GetMetadata().GetName()} })
		return &ateapi.ListWorkersResponse{Workers: workers, NextPageToken: token}, err
	})
}

func (a *localActor) assignedTo(w *worker) bool {
	return a.record.Status.GetWorkerAssignment().GetWorker().GetName() == w.record.Metadata.Name
}

func (s *Server) ListWorkerActorAssignments(ctx context.Context, r *ateapi.ListWorkerActorAssignmentsRequest) (*ateapi.ListWorkerActorAssignmentsResponse, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_ListWorkerActorAssignments_FullMethodName, apivalidation.ValidateListWorkerActorAssignmentsRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "ListWorkerActorAssignments", nil, func() (*ateapi.ListWorkerActorAssignmentsResponse, error) {
		w, err := s.getWorker(r.GetWorker())
		if err != nil {
			return nil, err
		}
		var assignments []*ateapi.ActorAssignment
		for id, a := range s.actors {
			if !a.assignedTo(w) {
				continue
			}
			u := a.record.Metadata.Uid
			assignments = append(assignments, &ateapi.ActorAssignment{Metadata: &ateapi.ResourceMetadata{Name: u}, Actor: &ateapi.ObjectRef{Atespace: id.space, Name: id.name}, ActorUid: u})
		}
		assignments, token, err := page(r.GetOptions(), listing{kindWorkerAssign, w.record.Metadata.Name, 1}, assignments, func(a *ateapi.ActorAssignment) []string { return []string{a.GetActorUid()} })
		return &ateapi.ListWorkerActorAssignmentsResponse{ActorAssignments: assignments, NextPageToken: token}, err
	})
}

func (s *Server) DrainWorker(ctx context.Context, r *ateapi.DrainWorkerRequest) (*ateapi.DrainWorkerResponse, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_DrainWorker_FullMethodName, apivalidation.ValidateDrainWorkerRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "DrainWorker", nil, func() (*ateapi.DrainWorkerResponse, error) {
		w, err := s.getWorker(r.GetWorker())
		if err != nil {
			return nil, err
		}
		markDraining(w)
		return &ateapi.DrainWorkerResponse{Worker: proto.CloneOf(w.record)}, nil
	})
}

func markDraining(w *worker) {
	if w.record.Status.State != ateapi.WorkerState_WORKER_STATE_DRAINING {
		w.record.Status.State = ateapi.WorkerState_WORKER_STATE_DRAINING
		bump(w.record.Metadata)
	}
}

// TerminateWorker simulates shutting down the worker pod. DrainWorker only
// blocks placement; shutdown signals the programs that are already assigned.
func (s *Server) TerminateWorker(name string) (*ateapi.Worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkContext(context.Background()); err != nil {
		return nil, err
	}
	w, err := s.getWorker(&ateapi.ObjectRef{Name: name})
	if err != nil {
		return nil, err
	}
	if !w.terminating {
		w.signaled = make(map[*process]signaled)
		for _, a := range s.actors {
			if !a.assignedTo(w) || a.proc == nil {
				continue
			}
			if err := a.proc.signalLeader(syscall.SIGTERM); err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
			w.signaled[a.proc] = signaled{actor: a, activation: a.activation}
		}
		markDraining(w)
		w.terminating = true
		expired := s.budgetTimer(s.cfg.TerminationBudget)
		s.drains.Go(func() { s.finishTermination(w, expired) })
	}
	return proto.CloneOf(w.record), nil
}

func (s *Server) finishTermination(w *worker, expired <-chan time.Time) {
	select {
	case <-s.closed:
		return
	case <-expired:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.workers[w.record.Metadata.Name] == w {
		for _, a := range s.actors {
			if a.assignedTo(w) {
				_ = a.release(true)
			}
		}
	}
	for p, run := range w.signaled {
		a := run.actor
		if a.proc == p && a.activation == run.activation && !p.frozen {
			_ = a.stop()
		} else if owner, ok := s.orphans[p]; ok && owner == run {
			_ = s.stopOrphan(p)
		}
	}
}

func (a *localActor) release(terminate bool) error {
	if terminate {
		if err := a.stop(); err != nil {
			return status.Error(codes.Internal, err.Error())
		}
	}
	if a.record.Status.State == deleting {
		a.record.Status.WorkerAssignment = nil
		bump(a.record.Metadata)
	} else {
		a.markCrashed("worker stopped")
	}
	return nil
}

// DeleteWorker matches the fork's release of each actor under its lease:
// https://github.com/sjawhar/substrate/blob/ef10c1dfc027/cmd/ateapi/internal/controlapi/workflow_worker_delete.go#L93-L226
func (s *Server) DeleteWorker(ctx context.Context, r *ateapi.DeleteWorkerRequest) (*ateapi.Worker, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_DeleteWorker_FullMethodName, apivalidation.ValidateDeleteWorkerRequest, r, nil); err != nil {
		return nil, err
	}
	return call(ctx, s, "DeleteWorker", nil, func() (*ateapi.Worker, error) {
		w, err := s.getWorker(r.GetWorker())
		if err != nil {
			return nil, err
		}
		precondition := toPreconditions(r.GetOptions())
		switch err := precondition.Check(w.record.Metadata); {
		case errors.Is(err, store.ErrUIDConflict):
			return nil, apierror.Aborted("Worker %s does not have uid %s", w.record.Metadata.Name, precondition.UID).WithCause(err)
		case errors.Is(err, store.ErrVersionConflict):
			return nil, apierror.Aborted("concurrent update conflict, please retry").WithCause(err)
		case err != nil:
			return nil, err
		}
		if meta := w.record.Metadata; meta.DeleteTime == nil {
			w.record.Status.State = ateapi.WorkerState_WORKER_STATE_DRAINING
			bump(meta)
			meta.DeleteTime = proto.CloneOf(meta.UpdateTime)
		}
		terminate := s.nodes[w.record.NodeName].answering()
		busy := 0
		for id, a := range s.actors {
			if !a.assignedTo(w) {
				continue
			}
			if s.actorLeases[id].held() {
				busy++
				continue
			}
			if err := a.release(terminate); err != nil {
				return nil, err
			}
		}
		if busy > 0 {
			return nil, status.Errorf(codes.Aborted, "%d actors on worker %s have an operation in progress; left for a retry", busy, w.record.Metadata.Name)
		}
		delete(s.workers, w.record.Metadata.Name)
		return proto.CloneOf(w.record), nil
	})
}
