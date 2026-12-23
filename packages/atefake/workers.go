package atefake

import (
	"context"
	"maps"
	"slices"
	"syscall"
	"time"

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

func (s *Server) chooseWorker(a *localActor) *worker {
	tmpl, _ := s.template(a.record.ActorTemplate)
	var chosen *worker
	for name, w := range s.workers {
		if w.record.Status.State != ateapi.WorkerState_WORKER_STATE_ACTIVE || w.err != nil ||
			!labelsMatch(w.record.Labels, tmpl.WorkerSelector) || !labelsMatch(w.record.Labels, a.record.GetWorkerSelector().GetMatchLabels()) {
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
	if ref.GetAtespace() != "" || !label.MatchString(ref.GetName()) {
		return nil, status.Error(codes.InvalidArgument, "worker requires a name and no atespace")
	}
	w := s.workers[ref.GetName()]
	if w == nil {
		return nil, status.Errorf(codes.NotFound, "worker %q not found", ref.GetName())
	}
	return w, nil
}

func (s *Server) workerError(node string) error {
	if w := s.workers[node]; w != nil {
		return w.err
	}
	// DeleteWorker stops its local executions before removing the slot. An
	// unreachable worker that has not stopped is modeled by SetWorkerError.
	return nil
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

// SetWorkerError changes the error a lifecycle call encounters on the node.
// It does not end a process or remove an assignment. Nil restores responses.
func (s *Server) SetWorkerError(name string, err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, lookupErr := s.getWorker(&ateapi.ObjectRef{Name: name})
	if lookupErr != nil {
		return lookupErr
	}
	w.err = err
	return nil
}

func (s *Server) ListWorkers(ctx context.Context, r *ateapi.ListWorkersRequest) (*ateapi.ListWorkersResponse, error) {
	return call(ctx, s, "ListWorkers", nil, func() (*ateapi.ListWorkersResponse, error) {
		workers := make([]*ateapi.Worker, 0, len(s.workers))
		for _, w := range s.workers {
			workers = append(workers, w.record)
		}
		slices.SortFunc(workers, func(a, b *ateapi.Worker) int { return compareMetadata(a.Metadata, b.Metadata) })
		workers, token, err := page(r.GetOptions(), workers)
		return &ateapi.ListWorkersResponse{Workers: workers, NextPageToken: token}, err
	})
}

func (s *Server) ListWorkerActorAssignments(ctx context.Context, r *ateapi.ListWorkerActorAssignmentsRequest) (*ateapi.ListWorkerActorAssignmentsResponse, error) {
	return call(ctx, s, "ListWorkerActorAssignments", nil, func() (*ateapi.ListWorkerActorAssignmentsResponse, error) {
		w, err := s.getWorker(r.GetWorker())
		if err != nil {
			return nil, err
		}
		var assignments []*ateapi.ActorAssignment
		for id, a := range s.actors {
			if a.record.Status.GetWorkerAssignment().GetWorker().GetName() != w.record.Metadata.Name {
				continue
			}
			u := a.record.Metadata.Uid
			assignments = append(assignments, &ateapi.ActorAssignment{Metadata: &ateapi.ResourceMetadata{Name: u}, Actor: &ateapi.ObjectRef{Atespace: id.space, Name: id.name}, ActorUid: u})
		}
		slices.SortFunc(assignments, func(a, b *ateapi.ActorAssignment) int { return compareMetadata(a.Metadata, b.Metadata) })
		assignments, token, err := page(r.GetOptions(), assignments)
		return &ateapi.ListWorkerActorAssignmentsResponse{ActorAssignments: assignments, NextPageToken: token}, err
	})
}

func (s *Server) DrainWorker(ctx context.Context, r *ateapi.DrainWorkerRequest) (*ateapi.DrainWorkerResponse, error) {
	return call(ctx, s, "DrainWorker", nil, func() (*ateapi.DrainWorkerResponse, error) {
		w, err := s.getWorker(r.GetWorker())
		if err != nil {
			return nil, err
		}
		if w.record.Status.State != ateapi.WorkerState_WORKER_STATE_DRAINING {
			for _, a := range s.actors {
				if a.record.Status.GetWorkerAssignment().GetWorker().GetName() != w.record.Metadata.Name || a.proc == nil {
					continue
				}
				if err := a.proc.signalLeader(syscall.SIGTERM); err != nil {
					return nil, status.Error(codes.Internal, err.Error())
				}
			}
			w.record.Status.State = ateapi.WorkerState_WORKER_STATE_DRAINING
			bump(w.record.Metadata)
			s.drains.Go(func() { s.finishDrain(w) })
		}
		return &ateapi.DrainWorkerResponse{Worker: proto.CloneOf(w.record)}, nil
	})
}

func (s *Server) finishDrain(w *worker) {
	timer := time.NewTimer(s.cfg.DrainBudget)
	defer timer.Stop()
	select {
	case <-s.closed:
		return
	case <-timer.C:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.workers[w.record.Metadata.Name] == w {
		_ = s.releaseWorker(w)
	}
}

func (s *Server) releaseWorker(w *worker) error {
	for _, a := range s.actors {
		if a.record.Status.GetWorkerAssignment().GetWorker().GetName() != w.record.Metadata.Name {
			continue
		}
		if err := a.crash("worker stopped"); err != nil {
			return status.Error(codes.Internal, err.Error())
		}
	}
	return nil
}

func (s *Server) DeleteWorker(ctx context.Context, r *ateapi.DeleteWorkerRequest) (*ateapi.Worker, error) {
	return call(ctx, s, "DeleteWorker", nil, func() (*ateapi.Worker, error) {
		w, err := s.getWorker(r.GetWorker())
		if err != nil {
			return nil, err
		}
		if err := guard(w.record.Metadata, r.GetOptions().GetUid(), r.GetOptions().GetVersion()); err != nil {
			return nil, err
		}
		if err := s.releaseWorker(w); err != nil {
			return nil, err
		}
		delete(s.workers, w.record.Metadata.Name)
		return proto.CloneOf(w.record), nil
	})
}
