package actors

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var ErrOldWorkerUnconfirmed = errors.New("blocked: old worker not confirmed stopped")

// Execution is the identity captured before an activation is allowed to run.
// An empty worker assignment on a later read does not replace this evidence.
type Execution struct {
	ActorUID, ActivationUID, Worker, Node string
	Pod, PodUID, Namespace, NodeInstance  string
}

type StopSource uint8

const (
	ChildrenStopped StopSource = iota + 1
	WorkerExitedAndVolumeReleased
	InstanceStopped
	InstanceDeleted
)

type StopConfirmation struct {
	Execution Execution
	Source    StopSource
}

func (p StopConfirmation) confirms(old Execution) bool {
	if old.ActorUID == "" || old.ActivationUID == "" || p.Execution != old {
		return false
	}
	switch p.Source {
	case ChildrenStopped:
		return true
	case WorkerExitedAndVolumeReleased:
		return old.Worker != ""
	case InstanceStopped, InstanceDeleted:
		return old.Node != ""
	default:
		return false
	}
}

const (
	recoveryBlocked = "recovery-blocked"
	recoveryRevert  = "recovery-revert"
	recoveryResume  = "recovery-resume"
)

// RecoveryState is saved with the actor owner's compare-and-update while its
// per-actor operation lock is held. The execution stays unchanged until a new
// activation has been read and committed.
type RecoveryState struct {
	Execution   Execution
	Generation  int64
	Phase       string
	Attempts    int
	FirstFailed time.Time
	RetryAt     time.Time
	Held        bool
}

// Recovery is bound to one owner record. Its lifecycle calls use the actor UID
// guard. Complete admits the recovered activation on the restart path and
// durably records the memory loss, idempotently by recovery generation.
type Recovery struct {
	Now                 func() time.Time
	CaptureNodeInstance func(context.Context, string) (string, error)
	Read                func(context.Context) (*ateapi.Actor, error)
	Save                func(context.Context, RecoveryState) error
	ConfirmStop         func(context.Context, Execution) (StopConfirmation, error)
	Revert              func(context.Context) error
	Resume              func(context.Context) error
	Complete            func(context.Context, int64, *ateapi.Actor) error
	Alert               func(string, error)
}

// Reconcile advances the recovery of one crashed actor. The caller holds the
// owner operation lock. After a lost RPC response, read the actor before
// deciding whether the same operation still needs to run.
func (r Recovery) Reconcile(ctx context.Context, state RecoveryState) error {
	if r.Now().Before(state.RetryAt) {
		return nil
	}
	switch state.Phase {
	case "", recoveryBlocked:
		proof, err := r.ConfirmStop(ctx, state.Execution)
		if err != nil || !proof.confirms(state.Execution) {
			if state.Phase != recoveryBlocked {
				state.Phase = recoveryBlocked
				r.Alert(ErrOldWorkerUnconfirmed.Error(), err)
				if saveErr := r.Save(ctx, state); saveErr != nil {
					return errors.Join(ErrOldWorkerUnconfirmed, err, saveErr)
				}
			}
			return errors.Join(ErrOldWorkerUnconfirmed, err)
		}
		state.Generation++
		state.Phase = recoveryRevert
		if err := r.Save(ctx, state); err != nil {
			return err
		}
	case recoveryRevert, recoveryResume:
	default:
		return fmt.Errorf("cannot recover actor in owner phase %q", state.Phase)
	}

	a, err := r.read(ctx, state.Execution.ActorUID)
	if err != nil {
		return r.retry(ctx, state, err)
	}
	if state.Phase == recoveryRevert {
		if !reverted(a) {
			activation := a.GetStatus().GetWorkerAssignment().GetActorActivationUid()
			if activation != "" && activation != state.Execution.ActivationUID {
				return fmt.Errorf("refusing to revert a different activation %q", activation)
			}
			callErr := r.Revert(ctx)
			a, err = r.read(ctx, state.Execution.ActorUID)
			if err != nil || !reverted(a) {
				return r.retry(ctx, state, errors.Join(callErr, err, errors.New("actor revert not confirmed")))
			}
		}
		state.Phase = recoveryResume
		if err := r.Save(ctx, state); err != nil {
			return err
		}
	}
	if state.Held {
		return nil
	}
	if !recovered(a, state.Execution) {
		switch a.GetStatus().GetState() {
		case ateapi.ActorState_ACTOR_STATE_SUSPENDED, ateapi.ActorState_ACTOR_STATE_RESUMING:
		default:
			// A fresh crash requires proof for that activation, not the
			// confirmation previously consumed for the old execution.
			return r.retry(ctx, state, fmt.Errorf("cannot resume recovered actor in state %s", a.GetStatus().GetState()))
		}
		callErr := r.Resume(ctx)
		a, err = r.read(ctx, state.Execution.ActorUID)
		if err != nil || !recovered(a, state.Execution) {
			return r.retry(ctx, state, errors.Join(callErr, err, errors.New("actor resume not confirmed")))
		}
	}
	assignment := a.GetStatus().GetWorkerAssignment()
	execution := Execution{ActorUID: state.Execution.ActorUID,
		ActivationUID: assignment.GetActorActivationUid(), Worker: assignment.GetWorker().GetName(), Node: assignment.GetNodeName(),
		Pod: assignment.GetWorkerPod(), PodUID: assignment.GetWorkerPodUid(), Namespace: assignment.GetWorkerNamespace(),
	}
	if r.CaptureNodeInstance != nil {
		execution.NodeInstance, err = r.CaptureNodeInstance(ctx, execution.Node)
		if err != nil {
			return r.retry(ctx, state, err)
		}
	}
	if r.Complete != nil {
		if err := r.Complete(ctx, state.Generation, a); err != nil {
			return r.retry(ctx, state, err)
		}
	} else {
		return errors.New("actor restart handshake is not configured")
	}
	return r.Save(ctx, RecoveryState{Generation: state.Generation, Execution: execution})
}

func (r Recovery) read(ctx context.Context, uid string) (*ateapi.Actor, error) {
	a, err := r.Read(ctx)
	if err != nil {
		return nil, err
	}
	if uid == "" || a.GetMetadata().GetUid() != uid || a.GetStatus() == nil {
		return nil, errors.New("actor status does not match the recorded UID")
	}
	return a, nil
}

func reverted(a *ateapi.Actor) bool {
	s := a.GetStatus()
	return s.GetState() == ateapi.ActorState_ACTOR_STATE_SUSPENDED && s.GetWorkerAssignment() == nil && s.GetCrash() == nil
}

func recovered(a *ateapi.Actor, old Execution) bool {
	s := a.GetStatus()
	uid := s.GetWorkerAssignment().GetActorActivationUid()
	return s.GetState() == ateapi.ActorState_ACTOR_STATE_RUNNING && uid != "" && uid != old.ActivationUID
}

func (r Recovery) retry(ctx context.Context, state RecoveryState, cause error) error {
	now := r.Now()
	if state.FirstFailed.IsZero() {
		state.FirstFailed = now
	}
	state.Attempts++
	state.RetryAt = now.Add(startRetryDelay(state.Attempts))
	if !now.Before(state.FirstFailed.Add(15 * time.Minute)) {
		r.Alert("actor start failing for 15 minutes", cause)
	}
	return errors.Join(cause, r.Save(ctx, state))
}

func startRetryDelay(attempt int) time.Duration {
	cap := min(time.Second<<min(max(attempt-1, 0), 7), time.Minute)
	return cap/2 + rand.N(cap/2)
}

// RecoveryOptions supplies the owner's authoritative stop confirmation and
// launcher handshake. The handshake must refuse older role generations until
// PID 1 has ended the restored children.
type RecoveryOptions struct {
	ConfirmStop         func(context.Context, Execution) (StopConfirmation, error)
	Restart             func(context.Context, store.ActorOwnerRecord, *ateapi.Actor) error
	BeforeResume        func(context.Context, *Runtime, store.ActorOwnerRecord) error
	CaptureNodeInstance func(context.Context, string) (string, error)
}

// Reconcile is the runtime's recovery hook. A hold blocks activation, even
// where the old process has already stopped.
func (o RecoveryOptions) Reconcile(ctx context.Context, rt *Runtime, rec store.ActorOwnerRecord, actor *ateapi.Actor) (bool, error) {
	switch rec.Phase {
	case recoveryBlocked, recoveryRevert, recoveryResume:
	case "":
		if actor.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_CRASHED {
			return false, nil
		}
	default:
		return false, nil
	}
	return true, o.recover(ctx, rt, rec, false)
}

func (o RecoveryOptions) recover(ctx context.Context, rt *Runtime, rec store.ActorOwnerRecord, stopOnly bool) error {
	state := RecoveryState{
		Execution:  oldExecution(rec),
		Generation: rec.RecoveryGeneration, Phase: rec.Phase,
		Attempts: rec.RecoveryAttempts, Held: stopOnly || rec.MaintenanceOperation != nil,
	}
	if rec.RecoveryFirstFailureAt != nil {
		state.FirstFailed = *rec.RecoveryFirstFailureAt
	}
	if rec.RecoveryNextAttemptAt != nil {
		state.RetryAt = *rec.RecoveryNextAttemptAt
	}
	r := Recovery{
		Now:                 time.Now,
		Read:                func(ctx context.Context) (*ateapi.Actor, error) { return rt.GetActor(ctx, rec) },
		CaptureNodeInstance: o.CaptureNodeInstance,
		Save: func(ctx context.Context, s RecoveryState) error {
			next := rec
			next.RecoveryGeneration, next.Phase, next.RecoveryAttempts = s.Generation, s.Phase, s.Attempts
			if s.Phase == "" {
				next.RecoveryCause = ""
			}
			next.OldExecution, next.OldWorker, next.OldNode = s.Execution.ActivationUID, s.Execution.Worker, s.Execution.Node
			next.OldWorkerPod, next.OldWorkerPodUID, next.OldWorkerNamespace, next.OldNodeInstance = s.Execution.Pod, s.Execution.PodUID, s.Execution.Namespace, s.Execution.NodeInstance
			next.RecoveryFirstFailureAt, next.RecoveryNextAttemptAt = optionalTime(s.FirstFailed), optionalTime(s.RetryAt)
			err := store.Transact(ctx, rt.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return store.UpdateActorOwner(ctx, tx, rec, next)
			})
			if err != nil {
				return err
			}
			rec, err = rt.store.ActorOwner(ctx, rec.Key)
			return err
		},
		ConfirmStop: func(ctx context.Context, old Execution) (StopConfirmation, error) {
			if o.ConfirmStop == nil {
				return StopConfirmation{}, errors.New("old execution confirmation unavailable")
			}
			return o.ConfirmStop(ctx, old)
		},
		Revert: func(ctx context.Context) error { return rt.RevertActor(ctx, rec) },
		Resume: func(ctx context.Context) error {
			if o.BeforeResume != nil {
				if err := o.BeforeResume(ctx, rt, rec); err != nil {
					return err
				}
			}
			return rt.ResumeActor(ctx, rec)
		},
		Complete: func(ctx context.Context, _ int64, a *ateapi.Actor) error {
			if o.Restart == nil {
				return errors.New("actor restart handshake is not configured")
			}
			if err := o.Restart(ctx, rec, a); err != nil {
				return err
			}
			cause := rec.RecoveryCause
			if cause == "" {
				cause = "crash recovery"
			}
			return rt.RecordActorWake(ctx, rec.ActorUID, a.GetStatus().GetWorkerAssignment().GetActorActivationUid(), cause)
		},
		Alert: func(message string, err error) {
			rt.log.Error(message, "actor_uid", rec.ActorUID, "worker", rec.OldWorker, "node", rec.OldNode, "error", err)
		},
	}
	return r.Reconcile(ctx, state)
}

// StopFenced ends a failed maintenance save, reverts after confirmation and
// keeps the recovered actor stopped until its maintenance hold is released.
func (o RecoveryOptions) StopFenced(ctx context.Context, rt *Runtime, key store.ActorOwnerKey) error {
	return o.forceRecovery(ctx, rt, key, "maintenance save failed", true)
}

func (o RecoveryOptions) forceRecovery(ctx context.Context, rt *Runtime, key store.ActorOwnerKey, cause string, stopOnly bool) error {
	return rt.WithActor(ctx, key, func(ctx context.Context) error {
		rec, err := rt.store.ActorOwner(ctx, key)
		if err != nil {
			return err
		}
		if (rec.MaintenanceOperation != nil) != stopOnly {
			return errors.New("actor maintenance hold changed before fenced stop")
		}
		switch rec.Phase {
		case recoveryBlocked, recoveryRevert, recoveryResume:
		default:
			next := rec
			next.Phase, next.RecoveryCause = recoveryBlocked, cause
			if err := store.Transact(ctx, rt.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return store.UpdateActorOwner(ctx, tx, rec, next)
			}); err != nil {
				return err
			}
			rec, err = rt.store.ActorOwner(ctx, key)
			if err != nil {
				return err
			}
		}
		return o.recover(ctx, rt, rec, stopOnly)
	})
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// RecordActorWake records one observation per activation, including warm
// wakes. Count the rolling 24-hour window from the database's clock.
func (rt *Runtime) RecordActorWake(ctx context.Context, uid, activation, cause string) error {
	if uid == "" || activation == "" {
		return errors.New("wake outcome requires actor and activation UIDs")
	}
	tag, err := rt.store.Pool().Exec(ctx, `INSERT INTO actor_wake_outcomes(actor_uid, activation_uid, restart_cause)
		VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, uid, activation, cause)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if cause != "" {
		rt.log.Warn("actor restarted without memory", "actor_uid", uid, "activation_uid", activation, "cause", cause)
	}
	var total, lost int64
	err = rt.store.Pool().QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE restart_cause <> '')
		FROM actor_wake_outcomes WHERE woke_at >= now() - interval '24 hours'`).Scan(&total, &lost)
	if err == nil && lost > total/20 {
		rt.log.Error("more than five percent of actor wakes lost memory in the past day", "wakes", total, "memory_lost", lost)
	}
	return err
}

func oldExecution(rec store.ActorOwnerRecord) Execution {
	return Execution{ActorUID: rec.ActorUID, ActivationUID: rec.OldExecution, Worker: rec.OldWorker, Node: rec.OldNode,
		Pod: rec.OldWorkerPod, PodUID: rec.OldWorkerPodUID, Namespace: rec.OldWorkerNamespace, NodeInstance: rec.OldNodeInstance}
}

type computeInstanceReader func(context.Context, string, string, string) (*compute.Instance, error)

func GoogleComputeInstances(service *compute.Service) computeInstanceReader {
	return func(ctx context.Context, project, zone, name string) (*compute.Instance, error) {
		return service.Instances.Get(project, zone, name).Context(ctx).Do()
	}
}

// TerminationEvidence accepts positive reports only from the supplied
// authenticated launcher and worker interfaces, or a Compute instance read.
// A Kubernetes worker pod's absence or status alone proves neither process
// termination nor release of the external volume.
type TerminationEvidence struct {
	Kube                 kubernetes.Interface
	Compute              computeInstanceReader
	ChildrenStopped      func(context.Context, Execution) (bool, error)
	WorkerVolumeReleased func(context.Context, Execution) (bool, error)
}

func (e TerminationEvidence) CaptureNodeInstance(ctx context.Context, node string) (string, error) {
	if node == "" || e.Kube == nil || e.Compute == nil {
		return "", errors.New("compute instance identity unavailable")
	}
	obj, err := e.Kube.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	provider, ok := strings.CutPrefix(obj.Spec.ProviderID, "gce://")
	parts := strings.Split(provider, "/")
	if !ok || len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", errors.New("node has no exact GCE instance reference")
	}
	inst, err := e.Compute(ctx, parts[0], parts[1], parts[2])
	if err != nil {
		return "", err
	}
	if inst == nil || inst.Id == 0 || inst.Name != parts[2] {
		return "", errors.New("compute returned no matching instance ID")
	}
	return provider + "/" + strconv.FormatUint(inst.Id, 10), nil
}

func (e TerminationEvidence) Confirm(ctx context.Context, old Execution) (StopConfirmation, error) {
	var evidenceErr error
	for _, source := range []struct {
		check func(context.Context, Execution) (bool, error)
		kind  StopSource
	}{{e.ChildrenStopped, ChildrenStopped}, {e.WorkerVolumeReleased, WorkerExitedAndVolumeReleased}} {
		if source.check == nil {
			continue
		}
		confirmed, err := source.check(ctx, old)
		if err == nil && confirmed {
			return StopConfirmation{Execution: old, Source: source.kind}, nil
		}
		evidenceErr = errors.Join(evidenceErr, err)
	}
	parts := strings.Split(old.NodeInstance, "/")
	if e.Compute == nil || len(parts) != 4 || old.Node == "" || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return StopConfirmation{}, evidenceErr
	}
	id, err := strconv.ParseUint(parts[3], 10, 64)
	if err != nil || id == 0 {
		return StopConfirmation{}, errors.Join(evidenceErr, errors.New("invalid saved compute instance ID"))
	}
	inst, err := e.Compute(ctx, parts[0], parts[1], parts[2])
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == 404 {
		return StopConfirmation{Execution: old, Source: InstanceDeleted}, nil
	}
	if err != nil {
		return StopConfirmation{}, errors.Join(evidenceErr, err)
	}
	if inst == nil || inst.Id == 0 || inst.Name != parts[2] {
		return StopConfirmation{}, errors.Join(evidenceErr, errors.New("ambiguous Compute instance read"))
	}
	if inst.Id != id {
		return StopConfirmation{Execution: old, Source: InstanceDeleted}, nil
	}
	if inst.Status == "TERMINATED" || inst.Status == "SUSPENDED" {
		return StopConfirmation{Execution: old, Source: InstanceStopped}, nil
	}
	return StopConfirmation{}, evidenceErr
}
