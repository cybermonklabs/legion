package atefake

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	resuming   = ateapi.ActorState_ACTOR_STATE_RESUMING
	running    = ateapi.ActorState_ACTOR_STATE_RUNNING
	suspending = ateapi.ActorState_ACTOR_STATE_SUSPENDING
	suspended  = ateapi.ActorState_ACTOR_STATE_SUSPENDED
	crashed    = ateapi.ActorState_ACTOR_STATE_CRASHED
	deleting   = ateapi.ActorState_ACTOR_STATE_DELETING
	reverting  = ateapi.ActorState_ACTOR_STATE_REVERTING
)

func (a *localActor) setState(state ateapi.ActorState) {
	if a.record.Status.State != state {
		a.record.Status.State = state
		bump(a.record.Metadata)
	}
}

func (s *Server) checkedActor(id actorID, uid string, version int64) (*localActor, error) {
	a, err := s.find(id)
	if err != nil {
		return nil, err
	}
	if err := guard(a.record.Metadata, uid, version); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *localActor) begin(from, interim, to ateapi.ActorState) error {
	switch a.record.Status.State {
	case from:
		a.setState(interim)
	case interim, to:
	default:
		return status.Errorf(codes.FailedPrecondition, "cannot enter %s from %s", interim, a.record.Status.State)
	}
	return nil
}

type actorLease struct {
	generation uint64
	canceled   <-chan struct{}
	active     bool
}

func (l *actorLease) acquire(ctx context.Context) (uint64, error) {
	if l.active {
		select {
		case <-l.canceled:
		default:
			return 0, status.Error(codes.Aborted, "another operation is in progress for this actor")
		}
	}
	l.generation++
	l.canceled, l.active = ctx.Done(), true
	return l.generation, nil
}

func lifecycle[T any](ctx context.Context, s *Server, method string, id actorID, uid string, version int64, prepare func(*localActor) error, commit func(*localActor) (T, error)) (T, error) {
	var a *localActor
	var rev int64
	var lease uint64
	defer func() {
		if lease != 0 {
			s.mu.Lock()
			defer s.mu.Unlock()
			if a.lease.generation == lease {
				a.lease.canceled, a.lease.active = nil, false
			}
		}
	}()
	return call(ctx, s, method, func() error {
		var err error
		a, err = s.checkedActor(id, uid, version)
		if err != nil {
			return err
		}
		lease, err = a.lease.acquire(ctx)
		if err != nil {
			return err
		}
		if err := prepare(a); err != nil {
			return err
		}
		rev = a.record.Metadata.Version
		return nil
	}, func() (T, error) {
		var zero T
		if s.actors[id] != a || a.lease.generation != lease || a.record.Metadata.Version != rev {
			return zero, status.Error(codes.Aborted, "actor changed during lifecycle call")
		}
		return commit(a)
	})
}

func (s *Server) ResumeActor(ctx context.Context, r *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	return lifecycle(ctx, s, "ResumeActor", refID(r.GetActor()), r.GetOptions().GetUid(), r.GetOptions().GetVersion(), func(a *localActor) error {
		if (a.record.Status.State == suspended || a.record.Status.State == resuming) && s.chooseWorker(a) == nil {
			return status.Error(codes.ResourceExhausted, "no active worker matches both selectors")
		}
		return a.begin(suspended, resuming, running)
	}, func(a *localActor) (*ateapi.ResumeActorResponse, error) {
		st := a.record.Status
		if st.State == running {
			return &ateapi.ResumeActorResponse{Actor: proto.CloneOf(a.record)}, nil
		}
		// A worker may be relabeled, drained or deleted while a fault holds Resume.
		slot := s.chooseWorker(a)
		if slot == nil {
			a.setState(suspended)
			return nil, status.Error(codes.ResourceExhausted, "no active worker matches both selectors")
		}
		if err := s.prepareResumeOnNode(ctx, a, slot.record.NodeName); err != nil {
			return nil, err
		}
		activation := newUID()
		if err := a.writeMetadata(activation); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		if a.proc != nil && !proto.Equal(a.processBootTemplate, a.record.ActorTemplate) {
			if err := a.stop(); err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
		}
		if a.proc == nil {
			tmpl, _ := s.template(a.record.ActorTemplate)
			p, err := startProcess(s.cfg.CgroupRoot, activation, tmpl.Command, a.paths)
			if err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
			a.proc = p
			a.processBootTemplate = a.record.ActorTemplate
			s.observeExit(a, p)
			for _, snap := range st.Snapshots {
				snap.Fidelity = ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES
			}
		} else if err := a.proc.freeze(ctx, false); err != nil {
			return nil, processError(ctx, err)
		}
		w := slot.record
		st.AssignedNode = w.NodeName
		st.WorkerAssignment = &ateapi.WorkerAssignment{
			Worker: &ateapi.ObjectRef{Name: w.Metadata.Name}, NodeName: w.NodeName,
			WorkerPool: w.WorkerPool, WorkerNamespace: w.WorkerNamespace, WorkerPod: w.WorkerPod,
			WorkerPodUid: w.WorkerPodUid, WorkerEpoch: 1, ActorActivationUid: activation,
		}
		if len(st.ExternalVolumes) == 0 {
			st.ExternalVolumes = []*ateapi.ActorExternalVolume{{Name: "volume", ExternalVolume: &ateapi.ObjectRef{Atespace: a.record.Metadata.Atespace, Name: a.record.Metadata.Uid}}}
		}
		a.setState(running)
		return &ateapi.ResumeActorResponse{Actor: proto.CloneOf(a.record), Resumed: true}, nil
	})
}

func (s *Server) prepareResumeOnNode(ctx context.Context, a *localActor, target string) error {
	st := a.record.Status
	if prior := st.AssignedNode; prior != "" && prior != target {
		node := s.nodes[prior]
		snapshot := latestLocal(st)
		switch {
		case node.gone && snapshot != nil && !isDurable(snapshot):
			if err := a.stop(); err != nil {
				return status.Error(codes.Internal, err.Error())
			}
			st.AssignedNode = ""
			a.markCrashed("local snapshot node gone")
			return status.Error(codes.FailedPrecondition, "local snapshot unavailable after node loss")
		case node.err != nil && !canDetachWithoutWorker(ctx, st, node.err):
			a.setState(suspended)
			return node.err
		}
	}
	return s.nodes[target].dialError()
}

func (s *Server) SuspendActor(ctx context.Context, r *ateapi.SuspendActorRequest) (*ateapi.SuspendActorResponse, error) {
	return lifecycle(ctx, s, "SuspendActor", refID(r.GetActor()), r.GetOptions().GetUid(), r.GetOptions().GetVersion(), func(a *localActor) error {
		return a.begin(running, suspending, suspended)
	}, func(a *localActor) (*ateapi.SuspendActorResponse, error) {
		st := a.record.Status
		if st.State != suspended {
			if err := s.nodes[st.AssignedNode].dialError(); err != nil {
				return nil, err
			}
			if a.proc == nil {
				return nil, status.Error(codes.FailedPrecondition, "actor has no live process")
			}
			if err := a.proc.freeze(ctx, true); err != nil {
				return nil, processError(ctx, err)
			}
			storage := ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_PENDING
			if r.GetOptions().GetMode() == ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS {
				storage = ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED
			}
			st.LastAssignedGeneration++
			st.Snapshots = []*ateapi.Snapshot{{Uuid: newUID(), Generation: st.LastAssignedGeneration,
				Owner: ateapi.SnapshotOwner_SNAPSHOT_OWNER_ACTOR, Fidelity: ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
				Locality: st.AssignedNode, DurableSnapshot: &ateapi.SnapshotStorage{State: storage},
			}}
			st.WorkerAssignment = nil
			a.setState(suspended)
		}
		return &ateapi.SuspendActorResponse{Actor: proto.CloneOf(a.record)}, nil
	})
}

// CompleteSnapshot is the upload-completion barrier for asynchronous suspends.
func (s *Server) CompleteSnapshot(ref *ateapi.ObjectRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(refID(ref))
	if err != nil {
		return err
	}
	snap := latestLocal(a.record.Status)
	if snap == nil {
		return status.Error(codes.FailedPrecondition, "actor has no local snapshot")
	}
	snap.DurableSnapshot.State = ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED
	bump(a.record.Metadata)
	return nil
}

func (s *Server) RevertActor(ctx context.Context, r *ateapi.RevertActorRequest) (*ateapi.RevertActorResponse, error) {
	return lifecycle(ctx, s, "RevertActor", refID(r.GetActor()), r.GetOptions().GetUid(), r.GetOptions().GetVersion(), func(a *localActor) error {
		st := a.record.Status
		switch st.State {
		case running, crashed, reverting:
			a.setState(reverting)
			return nil
		case suspended:
			if latestLocal(st) != nil {
				a.setState(reverting)
				return nil
			}
		}
		return status.Errorf(codes.FailedPrecondition, "cannot revert actor in %s without a local snapshot", st.State)
	}, func(a *localActor) (*ateapi.RevertActorResponse, error) {
		st := a.record.Status
		node := s.nodes[st.AssignedNode]
		if node.err != nil && !canDetachWithoutWorker(ctx, st, node.err) {
			return nil, node.err
		}
		keepMemory := a.proc != nil && a.proc.frozen && st.WorkerAssignment == nil && st.Crash == nil && isDurable(latestLocal(st))
		switch {
		case keepMemory:
			// The frozen process represents the completed memory snapshot.
		case node.gone && a.hasLiveExecution():
			s.orphanActor(a)
		default:
			if err := a.stop(); err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
		}
		st.Snapshots = durableSnapshots(st.Snapshots, keepMemory)
		st.AssignedNode, st.WorkerAssignment, st.Crash = "", nil, nil
		a.setState(suspended)
		return &ateapi.RevertActorResponse{Actor: proto.CloneOf(a.record)}, nil
	})
}

func durableSnapshots(snaps []*ateapi.Snapshot, keepMemory bool) []*ateapi.Snapshot {
	kept := snaps[:0]
	for _, snap := range snaps {
		if !isDurable(snap) {
			continue
		}
		snap.Locality = ""
		if !keepMemory {
			snap.Fidelity = ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES
		}
		kept = append(kept, snap)
	}
	clear(snaps[len(kept):])
	return kept
}

func latestLocal(st *ateapi.ActorStatus) *ateapi.Snapshot {
	var latest *ateapi.Snapshot
	for _, snap := range st.GetSnapshots() {
		if snap.GetLocality() != "" && snap.GetGeneration() > latest.GetGeneration() {
			latest = snap
		}
	}
	return latest
}

func isDurable(snap *ateapi.Snapshot) bool {
	return snap.GetDurableSnapshot().GetState() == ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED
}

// ErrNoWorkerOnNode models atelet's missing worker connection, not a missing
// snapshot response from a live worker.
var ErrNoWorkerOnNode = status.Error(codes.Unavailable, "no atelet on node")

func canDetachWithoutWorker(ctx context.Context, st *ateapi.ActorStatus, err error) bool {
	if ctx.Err() != nil || st.GetWorkerAssignment() != nil || st.GetCrash() != nil {
		return false
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return isDurable(latestLocal(st))
	default:
		return false
	}
}

func (s *Server) DeleteActor(ctx context.Context, r *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	id := refID(r.GetActor())
	return lifecycle(ctx, s, "DeleteActor", id, r.GetOptions().GetUid(), r.GetOptions().GetVersion(), func(a *localActor) error {
		a.setState(deleting)
		return nil
	}, func(a *localActor) (*ateapi.Actor, error) {
		node := s.nodes[a.record.Status.AssignedNode]
		if node.err != nil {
			return nil, node.err
		}
		if node.gone && a.hasLiveExecution() {
			s.orphanActor(a)
		} else if err := a.stop(); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		if !s.hasOrphans(a) {
			if err := os.RemoveAll(filepath.Dir(a.paths.Share)); err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
		}
		a.record.Status.WorkerAssignment = nil
		a.record.Status.AssignedNode = ""
		delete(s.actors, id)
		return proto.CloneOf(a.record), nil
	})
}

func (s *Server) Crash(ref *ateapi.ObjectRef, uid string) (*ateapi.Actor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.checkedActor(refID(ref), uid, 0)
	if err != nil {
		return nil, err
	}
	if err := a.crash("injected crash"); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return proto.CloneOf(a.record), nil
}

func (a *localActor) crash(reason string) error {
	if err := a.stop(); err != nil {
		return err
	}
	a.markCrashed(reason)
	return nil
}

func (a *localActor) markCrashed(reason string) {
	st := a.record.Status
	st.WorkerAssignment = nil
	for _, snap := range st.Snapshots {
		snap.Fidelity = ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES
	}
	st.Crash = &ateapi.ActorCrash{Message: reason, CrashTime: timestamppb.Now()}
	a.setState(crashed)
}

func processError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	return status.Error(codes.Internal, err.Error())
}
