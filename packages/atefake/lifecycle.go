package atefake

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/atefake/internal/fork/apierror"
	"github.com/sjawhar/legion/atefake/internal/fork/apivalidation"
	"github.com/sjawhar/legion/atefake/internal/fork/resources"
	"github.com/sjawhar/legion/atefake/internal/fork/store"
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

func (s *Server) checkedActor(id actorID, precondition store.Precondition) (*localActor, error) {
	a, err := s.find(id)
	if err != nil {
		return nil, err
	}
	ref := resources.ActorRef{Atespace: id.space, Name: id.name}
	if err := checkActorPreconditions(ref, precondition, a.record); err != nil {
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
	canceled <-chan struct{}
}

func (l *actorLease) held() bool {
	if l == nil {
		return false
	}
	select {
	case <-l.canceled:
		return false
	default:
		return true
	}
}

func (s *Server) acquireActorLease(ctx context.Context, id actorID) (*actorLease, error) {
	if s.actorLeases[id].held() {
		return nil, status.Error(codes.Aborted, "another operation is in progress for this actor")
	}
	lease := &actorLease{canceled: ctx.Done()}
	s.actorLeases[id] = lease
	return lease, nil
}

func (s *Server) releaseActorLease(id actorID, lease *actorLease) {
	if lease == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.actorLeases[id] == lease {
		delete(s.actorLeases, id)
	}
}

func lifecycle[T any](ctx context.Context, s *Server, method string, id actorID,
	load func() (*localActor, error), preflight func(*localActor) (T, bool, error),
	prepare func(*localActor) error, commit func(*localActor) (T, error),
) (T, error) {
	var a *localActor
	var rev int64
	var lease *actorLease
	var result T
	var done bool
	defer func() { s.releaseActorLease(id, lease) }()
	return call(ctx, s, method, func() error {
		var err error
		if preflight != nil {
			a, err = load()
			if err != nil {
				return err
			}
			result, done, err = preflight(a)
			if done || err != nil {
				return err
			}
		}
		lease, err = s.acquireActorLease(ctx, id)
		if err != nil {
			return err
		}
		a, err = load()
		if err != nil {
			return err
		}
		if err := prepare(a); err != nil {
			return err
		}
		rev = a.record.Metadata.Version
		return nil
	}, func() (T, error) {
		if done {
			return result, nil
		}
		var zero T
		if s.actors[id] != a || s.actorLeases[id] != lease || a.record.Metadata.Version != rev {
			return zero, status.Error(codes.Aborted, "actor changed during lifecycle call")
		}
		return commit(a)
	})
}

func (s *Server) ResumeActor(ctx context.Context, r *ateapi.ResumeActorRequest) (*ateapi.ResumeActorResponse, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_ResumeActor_FullMethodName, apivalidation.ValidateResumeActorRequest, r, nil); err != nil {
		return nil, err
	}
	id := refID(r.GetActor())
	ref := resources.ActorRefFromObjectRef(r.GetActor())
	precondition := toPreconditions(r.GetOptions())
	load := func() (*localActor, error) {
		a, err := s.checkedActor(id, precondition)
		return a, actorWriteError(ref, precondition.UID, err)
	}
	cannotResume := func(state ateapi.ActorState) error {
		return apierror.FailedPrecondition("Actor %s cannot be resumed from %v", ref, state)
	}
	preflight := func(a *localActor) (*ateapi.ResumeActorResponse, bool, error) {
		switch state := a.record.GetStatus().GetState(); state {
		case running:
			return &ateapi.ResumeActorResponse{Actor: proto.CloneOf(a.record)}, true, nil
		case crashed, deleting:
			return nil, false, cannotResume(state)
		default:
			return nil, false, nil
		}
	}
	var slot *worker
	return lifecycle(ctx, s, "ResumeActor", id, load, preflight, func(a *localActor) error {
		st := a.record.Status
		switch st.State {
		case running:
			return nil
		case suspended:
			recordVolumes(a.record)
			slot = s.chooseWorker(a)
			if slot == nil {
				return status.Error(codes.ResourceExhausted, "no active worker matches both selectors")
			}
			if err := s.detachFromNode(ctx, a, slot.record.NodeName); err != nil {
				return err
			}
			w := slot.record
			st.AssignedNode = w.NodeName
			st.WorkerAssignment = &ateapi.WorkerAssignment{
				Worker: &ateapi.ObjectRef{Name: w.Metadata.Name}, NodeName: w.NodeName,
				WorkerPool: w.WorkerPool, WorkerNamespace: w.WorkerNamespace, WorkerPod: w.WorkerPod,
				WorkerPodUid: w.WorkerPodUid,
			}
			a.setState(resuming)
			return nil
		case resuming:
			var err error
			slot, err = s.validateAssignedWorker(a)
			return err
		default:
			return cannotResume(st.State)
		}
	}, func(a *localActor) (*ateapi.ResumeActorResponse, error) {
		st := a.record.Status
		if st.State == running {
			return &ateapi.ResumeActorResponse{Actor: proto.CloneOf(a.record)}, nil
		}
		if err := s.nodes[slot.record.NodeName].dialError(); err != nil {
			return nil, err
		}
		activation := newUID()
		if a.proc != nil && !proto.Equal(a.processBootTemplate, a.record.ActorTemplate) {
			if err := a.stop(); err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
		}
		if a.proc == nil && s.hasOrphans(a) {
			a.paths.Metadata = metadataDir(filepath.Dir(a.paths.Share), "-"+activation)
			if err := os.MkdirAll(a.paths.Metadata, 0700); err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
		}
		if err := a.writeMetadata(activation); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		if a.proc == nil {
			tmpl, _ := s.template(a.record.ActorTemplate)
			p, err := startProcess(s.cfg.CgroupRoot, activation, tmpl.Command, a.paths, s.cfg.ProcessTimeout)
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
		st.WorkerAssignment.WorkerEpoch, st.WorkerAssignment.ActorActivationUid = 1, activation
		a.activation = activation
		a.setState(running)
		return &ateapi.ResumeActorResponse{Actor: proto.CloneOf(a.record), Resumed: true}, nil
	})
}

func recordVolumes(a *ateapi.Actor) {
	recorded := false
	for _, v := range a.Status.ExternalVolumes {
		if v.ExternalVolume == nil {
			v.ExternalVolume = &ateapi.ObjectRef{Atespace: a.Metadata.Atespace, Name: a.Metadata.Uid}
			recorded = true
		}
	}
	if recorded {
		bump(a.Metadata)
	}
}

func (s *Server) validateAssignedWorker(a *localActor) (*worker, error) {
	name := a.record.Status.GetWorkerAssignment().GetWorker().GetName()
	w := s.workers[name]
	if w == nil {
		return nil, status.Errorf(codes.Aborted, "worker %s of actor %s is gone", name, a.record.Metadata.Name)
	}
	if w.record.Status.State == ateapi.WorkerState_WORKER_STATE_DRAINING {
		a.markCrashed("resume failed: assigned worker is draining")
		return nil, status.Errorf(codes.Aborted, "actor %s crashed", a.record.Metadata.Name)
	}
	if !s.eligible(w, a) {
		a.markCrashed("resume failed: assigned worker no longer satisfies the actor's placement constraints")
		return nil, status.Errorf(codes.Aborted, "actor %s crashed", a.record.Metadata.Name)
	}
	return w, nil
}

func (s *Server) detachFromNode(ctx context.Context, a *localActor, target string) error {
	st := a.record.Status
	prior := st.AssignedNode
	if prior == "" || prior == target {
		return nil
	}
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
		return node.err
	}
	if snapshot != nil && node.answering() {
		snapshot.DurableSnapshot.State = ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED
	}
	for _, snap := range st.Snapshots {
		if snap.Locality == prior {
			snap.Locality = ""
		}
	}
	st.AssignedNode = ""
	return nil
}

func (s *Server) SuspendActor(ctx context.Context, r *ateapi.SuspendActorRequest) (*ateapi.SuspendActorResponse, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_SuspendActor_FullMethodName, apivalidation.ValidateSuspendActorRequest, r, nil); err != nil {
		return nil, err
	}
	id := refID(r.GetActor())
	ref := resources.ActorRefFromObjectRef(r.GetActor())
	precondition := toPreconditions(r.GetOptions())
	load := func() (*localActor, error) {
		a, err := s.checkedActor(id, precondition)
		return a, actorWriteError(ref, precondition.UID, err)
	}
	return lifecycle(ctx, s, "SuspendActor", id, load, nil, func(a *localActor) error {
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
			booted, _ := s.template(a.processBootTemplate)
			snap := &ateapi.Snapshot{Uuid: newUID(), Generation: st.LastAssignedGeneration,
				Owner: ateapi.SnapshotOwner_SNAPSHOT_OWNER_ACTOR, Fidelity: ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY,
				ActorTemplateUid: booted.uid, Locality: st.AssignedNode, DurableSnapshot: &ateapi.SnapshotStorage{State: storage},
			}
			st.Snapshots = append(st.Snapshots, snap)
			pruneSnapshots(st, snap)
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
		return grpcError(actorReadError(refID(ref), err))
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
	if err := checkRequest(ctx, s.gates, ateapi.Control_RevertActor_FullMethodName, apivalidation.ValidateRevertActorRequest, r, nil); err != nil {
		return nil, err
	}
	id := refID(r.GetActor())
	precondition := toPreconditions(r.GetOptions())
	load := func() (*localActor, error) {
		a, err := s.checkedActor(id, precondition)
		return a, actorReadError(id, err)
	}
	return lifecycle(ctx, s, "RevertActor", id, load, func(a *localActor) (*ateapi.RevertActorResponse, bool, error) {
		st := a.record.Status
		if precondition.UID == "" || st.State != suspended || latestLocal(st) != nil {
			return nil, false, nil
		}
		return &ateapi.RevertActorResponse{Actor: proto.CloneOf(a.record)}, true, nil
	}, func(a *localActor) error {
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
		case node.gone && a.hasLiveExecution():
			s.orphanActor(a)
		default:
			if err := a.stop(); err != nil {
				return nil, status.Error(codes.Internal, err.Error())
			}
		}
		pruneSnapshots(st, nil)
		if !keepMemory {
			for _, snap := range st.Snapshots {
				snap.Fidelity = ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES
			}
		}
		st.AssignedNode, st.WorkerAssignment, st.Crash = "", nil, nil
		a.setState(suspended)
		return &ateapi.RevertActorResponse{Actor: proto.CloneOf(a.record)}, nil
	})
}

func pruneSnapshots(st *ateapi.ActorStatus, local *ateapi.Snapshot) {
	var durable *ateapi.Snapshot
	for _, snap := range st.Snapshots {
		if isDurable(snap) && snap.GetGeneration() > durable.GetGeneration() {
			durable = snap
		}
	}
	kept := st.Snapshots[:0]
	for _, snap := range st.Snapshots {
		if snap != local {
			snap.Locality = ""
		}
		if snap == local || snap == durable {
			kept = append(kept, snap)
		}
	}
	clear(st.Snapshots[len(kept):])
	st.Snapshots = kept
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
	code := status.Code(err)
	if code == codes.Unknown {
		code = apierror.Code(err)
	}
	switch code {
	case codes.Unavailable, codes.DeadlineExceeded:
		return isDurable(latestLocal(st))
	default:
		return false
	}
}

func (s *Server) DeleteActor(ctx context.Context, r *ateapi.DeleteActorRequest) (*ateapi.Actor, error) {
	if err := checkRequest(ctx, s.gates, ateapi.Control_DeleteActor_FullMethodName, apivalidation.ValidateDeleteActorRequest, r, nil); err != nil {
		return nil, err
	}
	id := refID(r.GetActor())
	ref := resources.ActorRefFromObjectRef(r.GetActor())
	precondition := toPreconditions(r.GetOptions())
	load := func() (*localActor, error) {
		a, err := s.find(id)
		if err != nil {
			return nil, actorReadError(id, err)
		}
		if err := precondition.Check(a.record.GetMetadata()); err != nil {
			return nil, actorWriteError(ref, precondition.UID, err)
		}
		return a, nil
	}
	return lifecycle(ctx, s, "DeleteActor", id, load, nil, func(a *localActor) error {
		a.setState(deleting)
		if a.record.Metadata.DeleteTime == nil {
			a.record.Metadata.DeleteTime = proto.CloneOf(a.record.Metadata.UpdateTime)
		}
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
	id := refID(ref)
	a, err := s.checkedActor(id, store.Precondition{UID: uid})
	if err != nil {
		return nil, grpcError(actorReadError(id, err))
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
	if errors.Is(err, ErrFreezeTimeout) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	return status.Error(codes.Internal, err.Error())
}
