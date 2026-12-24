package actors

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"
)

const (
	maintenanceBound        = 20 * time.Minute
	maintenanceStatusBudget = 10 * time.Second
	MaintenanceSaved        = "saved"
	MaintenanceRestart      = "restart-from-saved-state"
	MaintenanceBlocked      = "recovery-prerequisites-not-met"
)

var maintenanceOperations = schema.GroupVersionResource{Group: "ops.substrate.theorem.dev", Version: "v1", Resource: "maintenanceoperations"}
var maintenanceHolds = schema.GroupVersionResource{Group: maintenanceOperations.Group, Version: maintenanceOperations.Version, Resource: "maintenanceholds"}

type MaintenanceResult struct {
	Result, Phase, LastDurablePoint string
	Cause                           error
}

// saveForMaintenance also serves launcher SIGTERM. A transport response does
// not decide whether a snapshot committed; read the actor before classifying.
func saveForMaintenance(ctx context.Context, heldAt time.Time, suspend func(context.Context) error, read func(context.Context) (*ateapi.Actor, error)) MaintenanceResult {
	deadline := heldAt.Add(maintenanceBound)
	saveCtx, cancel := context.WithDeadline(ctx, deadline)
	suspendErr := suspend(saveCtx)
	cancel()
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	a, readErr := read(readCtx)
	s := a.GetStatus()
	result := MaintenanceResult{Result: MaintenanceBlocked, Phase: "save-failed", Cause: errors.Join(suspendErr, readErr)}
	if readErr != nil || s == nil {
		return result
	}
	var latest, durable *ateapi.Snapshot
	for _, snap := range s.GetSnapshots() {
		if latest == nil || snap.GetGeneration() > latest.GetGeneration() {
			latest = snap
		}
		if snap.GetDurableSnapshot().GetState() == ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED && (durable == nil || snap.GetGeneration() > durable.GetGeneration()) {
			durable = snap
		}
	}
	if durable != nil {
		result.Result = MaintenanceRestart
		result.LastDurablePoint = durable.GetUuid()
	}
	if s.GetState() == ateapi.ActorState_ACTOR_STATE_SUSPENDED && durable != nil && durable == latest && durable.GetFidelity() == ateapi.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY {
		result.Result, result.Phase, result.Cause = MaintenanceSaved, "suspended", nil
	}
	return result
}

// MaintenanceRound identifies one worker batch, not just the overall upgrade:
// one operation can ask for a new hold during the step 4b pool switch.
type MaintenanceRound struct {
	Operation, RequestEpoch string
	RequestedAt, ReleasedAt time.Time
	Workers                 map[string]MaintenanceWorker
}

type MaintenanceWorker struct{ Name, Pod, Namespace, Node string }

func (r MaintenanceRound) HoldID() string { return r.Operation + "@" + r.RequestEpoch }

// MaintenanceAPI uses the daemon's Kubernetes client and writes only the
// principal's own hold and its status, never the operation resource.
type MaintenanceAPI struct {
	Client dynamic.Interface
	Owner  string // legion-<project token>
}

func (m MaintenanceAPI) Rounds(ctx context.Context) ([]MaintenanceRound, error) {
	list, err := m.Client.Resource(maintenanceOperations).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]MaintenanceRound, 0, len(list.Items))
	for _, item := range list.Items {
		round, err := readMaintenanceRound(&item)
		if err != nil {
			return nil, fmt.Errorf("operation %s: %w", item.GetName(), err)
		}
		if round.RequestEpoch != "" {
			out = append(out, round)
		}
	}
	return out, nil
}

func readMaintenanceRound(o *unstructured.Unstructured) (MaintenanceRound, error) {
	r := MaintenanceRound{Operation: o.GetName()}
	epoch, _, err := unstructured.NestedString(o.Object, "status", "holdRequestedAt")
	if err != nil || epoch == "" {
		return r, err
	}
	r.RequestEpoch = epoch
	r.RequestedAt, err = time.Parse(time.RFC3339Nano, epoch)
	if err != nil {
		return r, err
	}
	release, _, err := unstructured.NestedString(o.Object, "status", "releasedAt")
	if err != nil {
		return r, err
	}
	if release != "" {
		r.ReleasedAt, err = time.Parse(time.RFC3339Nano, release)
		if err != nil {
			return r, err
		}
		if r.ReleasedAt.Before(r.RequestedAt) {
			r.ReleasedAt = time.Time{}
		}
	}
	workers, _, err := unstructured.NestedSlice(o.Object, "status", "workers")
	if err != nil {
		return r, err
	}
	r.Workers = make(map[string]MaintenanceWorker, len(workers))
	for _, raw := range workers {
		w, ok := raw.(map[string]any)
		if !ok {
			return r, errors.New("invalid worker object")
		}
		name, _ := w["name"].(string)
		pod, _ := w["pod"].(string)
		ns, _ := w["namespace"].(string)
		node, _ := w["node"].(string)
		if name == "" || pod == "" || ns == "" || node == "" {
			return r, errors.New("incomplete maintenance worker identity")
		}
		if _, dup := r.Workers[name]; dup {
			return r, fmt.Errorf("duplicate maintenance worker %q", name)
		}
		r.Workers[name] = MaintenanceWorker{Name: name, Pod: pod, Namespace: ns, Node: node}
	}
	return r, nil
}

// Hold persists heldAt before any actor closes admission. Retrying the same
// epoch reads the original deadline instead of granting another 20 minutes.
func (m MaintenanceAPI) Hold(ctx context.Context, r MaintenanceRound, now time.Time) (time.Time, error) {
	client := m.Client.Resource(maintenanceHolds)
	name := r.Operation + "." + m.Owner
	_, err := client.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = client.Create(ctx, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": maintenanceHolds.Group + "/" + maintenanceHolds.Version, "kind": "MaintenanceHold",
			"metadata": map[string]any{"name": name}, "spec": map[string]any{"owner": m.Owner},
		}}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			err = nil
		}
	}
	if err != nil {
		return time.Time{}, err
	}
	var held time.Time
	err = m.updateHold(ctx, r, func(status map[string]any) error {
		if status["holdRequestedAt"] == r.RequestEpoch {
			raw, _ := status["heldAt"].(string)
			var parseErr error
			held, parseErr = time.Parse(time.RFC3339Nano, raw)
			return parseErr
		}
		if prior, ok := status["holdRequestedAt"].(string); ok {
			previous, e := time.Parse(time.RFC3339Nano, prior)
			if e != nil || !previous.Before(r.RequestedAt) {
				return errors.New("maintenance hold epoch is not newer")
			}
		}
		if now.After(r.RequestedAt.Add(5 * time.Minute)) {
			return errors.New("maintenance hold request expired")
		}
		held = now.UTC()
		status["holdRequestedAt"], status["heldAt"] = r.RequestEpoch, held.Format(time.RFC3339Nano)
		delete(status, "results")
		return nil
	})
	return held, err
}

func (m MaintenanceAPI) Report(ctx context.Context, r MaintenanceRound, uid string, result MaintenanceResult) error {
	return m.updateHold(ctx, r, func(status map[string]any) error {
		if status["holdRequestedAt"] != r.RequestEpoch {
			return errors.New("maintenance result belongs to a different round")
		}
		results, _ := status["results"].(map[string]any)
		if results == nil {
			results = make(map[string]any)
			status["results"] = results
		}
		if _, exists := results[uid]; exists {
			return nil
		}
		row := map[string]any{"result": result.Result, "phase": result.Phase}
		if result.LastDurablePoint != "" {
			row["lastDurablePoint"] = result.LastDurablePoint
		}
		results[uid] = row
		return nil
	})
}

func (m MaintenanceAPI) updateHold(ctx context.Context, r MaintenanceRound, change func(map[string]any) error) error {
	client := m.Client.Resource(maintenanceHolds)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		obj, err := client.Get(ctx, r.Operation+"."+m.Owner, metav1.GetOptions{})
		if err != nil {
			return err
		}
		owner, _, err := unstructured.NestedString(obj.Object, "spec", "owner")
		if err != nil || owner != m.Owner {
			return errors.New("maintenance hold belongs to another owner")
		}
		status, _, err := unstructured.NestedMap(obj.Object, "status")
		if err != nil {
			return err
		}
		if status == nil {
			status = make(map[string]any)
		}
		if err := change(status); err != nil {
			return err
		}
		if reflect.DeepEqual(obj.Object["status"], status) {
			return nil
		}
		obj.Object["status"] = status
		_, err = client.UpdateStatus(ctx, obj, metav1.UpdateOptions{})
		return err
	})
}

// MaintenanceOptions runs outside the runtime's reconcile pass. Separate
// actors can save concurrently without delaying the owner's wake loop.
type MaintenanceOptions struct {
	API        MaintenanceAPI
	FenceBound time.Duration
	StopFenced func(context.Context, *Runtime, store.ActorOwnerKey) error
}

func (o MaintenanceOptions) Run(ctx context.Context, rt *Runtime) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var jobs sync.WaitGroup
	defer jobs.Wait()
	var active sync.Map
	for {
		o.scan(ctx, rt, &jobs, &active)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (o MaintenanceOptions) scan(ctx context.Context, rt *Runtime, jobs *sync.WaitGroup, active *sync.Map) {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rounds, err := o.API.Rounds(readCtx)
	if err != nil {
		rt.log.Error("read actor maintenance operations", "error", err)
		return
	}
	rows, err := rt.store.ActorOwners(readCtx, rt.project)
	if err != nil {
		rt.log.Error("read actors for maintenance", "error", err)
		return
	}
	for _, round := range rounds {
		for _, row := range rows {
			old := oldExecution(row)
			worker, listed := round.Workers[old.Worker]
			heldByRound := row.MaintenanceOperation != nil &&
				(*row.MaintenanceOperation == round.HoldID() || round.releases(*row.MaintenanceOperation))
			match := listed && old.Node == worker.Node && old.Pod == worker.Pod && old.Namespace == worker.Namespace
			if !heldByRound && (!round.ReleasedAt.IsZero() || !match || row.MaintenanceOperation != nil) {
				continue
			}
			if _, exists := active.LoadOrStore(row.Key, struct{}{}); exists {
				continue
			}
			jobs.Go(func() {
				defer active.Delete(row.Key)
				if err := o.process(ctx, rt, round, row); err != nil {
					rt.log.Error("actor maintenance", "operation", round.Operation, "actor_uid", row.ActorUID, "error", err)
				}
			})
		}
	}
}

func (o MaintenanceOptions) process(ctx context.Context, rt *Runtime, round MaintenanceRound, row store.ActorOwnerRecord) error {
	obj, err := o.API.Client.Resource(maintenanceOperations).Get(ctx, round.Operation, metav1.GetOptions{})
	if err != nil {
		return err
	}
	current, err := readMaintenanceRound(obj)
	if err != nil {
		return err
	}
	if current.RequestEpoch != round.RequestEpoch {
		return nil
	} // A later pass reads the new batch.
	round = current
	if !round.ReleasedAt.IsZero() {
		if row.MaintenanceOperation == nil || !round.releases(*row.MaintenanceOperation) {
			return errors.New("maintenance release does not cover actor hold")
		}
		if err := setMaintenanceHold(ctx, rt, row, *row.MaintenanceOperation, true); err != nil {
			return err
		}
		return rt.ResumePlace(ctx, row.Key)
	}
	heldAt, err := o.API.Hold(ctx, round, time.Now())
	if err != nil {
		return err
	}
	if err := setMaintenanceHold(ctx, rt, row, round.HoldID(), false); err != nil {
		return err
	}
	outcome, found, err := o.API.reported(ctx, round, row.ActorUID)
	if err != nil {
		return err
	}
	if !found {
		// Keep time for the read-back and status write inside the bound.
		outcome = saveForMaintenance(ctx, heldAt.Add(-maintenanceStatusBudget), func(ctx context.Context) error {
			return rt.SuspendPlace(ctx, row.Key, SuspendOptions{Maintenance: true})
		}, func(ctx context.Context) (*ateapi.Actor, error) { return rt.GetActor(ctx, row) })
		reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := o.API.Report(reportCtx, round, row.ActorUID, outcome); err != nil {
			return err
		}
	}
	if outcome.Result == MaintenanceSaved {
		return nil
	}
	rt.log.Error("actor maintenance save did not complete", "actor_uid", row.ActorUID, "operation", round.Operation, "result", outcome.Result, "error", outcome.Cause)
	if o.StopFenced == nil || o.FenceBound <= 0 {
		return errors.New("bounded actor stop is not configured")
	}
	stopCtx, cancel := context.WithDeadline(ctx, heldAt.Add(maintenanceBound+o.FenceBound))
	defer cancel()
	return o.StopFenced(stopCtx, rt, row.Key)
}

func (m MaintenanceAPI) reported(ctx context.Context, r MaintenanceRound, uid string) (MaintenanceResult, bool, error) {
	obj, err := m.Client.Resource(maintenanceHolds).Get(ctx, r.Operation+"."+m.Owner, metav1.GetOptions{})
	if err != nil {
		return MaintenanceResult{}, false, err
	}
	epoch, _, err := unstructured.NestedString(obj.Object, "status", "holdRequestedAt")
	if err != nil || epoch != r.RequestEpoch {
		return MaintenanceResult{}, false, errors.New("maintenance hold status changed rounds")
	}
	result, found, err := unstructured.NestedString(obj.Object, "status", "results", uid, "result")
	return MaintenanceResult{Result: result}, found, err
}

func setMaintenanceHold(ctx context.Context, rt *Runtime, row store.ActorOwnerRecord, id string, releasing bool) error {
	return rt.WithActor(ctx, row.Key, func(ctx context.Context) error {
		return store.Transact(ctx, rt.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			prior, err := store.LockActorOwner(ctx, tx, row.Key)
			if err != nil {
				return err
			}
			if prior.ActorUID != row.ActorUID {
				return errors.New("maintenance actor UID changed")
			}
			next := prior
			if releasing {
				if prior.MaintenanceOperation == nil || *prior.MaintenanceOperation != id {
					return errors.New("maintenance hold changed before release")
				}
				next.MaintenanceOperation = nil
				next.OwedWake = true // The durable wake survives a daemon restart before Resume.
			} else {
				if prior.OldExecution != row.OldExecution {
					return errors.New("maintenance actor activation changed")
				}
				if prior.MaintenanceOperation != nil {
					if *prior.MaintenanceOperation == id {
						return nil
					}
					return errors.New("actor already held by another maintenance round")
				}
				if prior.Phase != "" && prior.Phase != "suspended" && !strings.HasPrefix(prior.Phase, "recovery-") {
					return fmt.Errorf("actor has unresolved transition %q", prior.Phase)
				}
				next.MaintenanceOperation = &id
			}
			return store.UpdateActorOwner(ctx, tx, prior, next)
		})
	})
}

// HandleDrain is called only by the authenticated launcher stream. A
// connection left over from an old activation cannot suspend its replacement.
func (o MaintenanceOptions) HandleDrain(ctx context.Context, rt *Runtime, key store.ActorOwnerKey, activationUID string) error {
	rec, err := rt.store.ActorOwner(ctx, key)
	if err != nil {
		return err
	}
	if activationUID == "" || activationUID != rec.OldExecution {
		return errors.New("drain signal does not match current activation")
	}
	if rec.MaintenanceOperation != nil {
		return nil
	}
	result := saveForMaintenance(ctx, time.Now(), func(ctx context.Context) error {
		return rt.SuspendPlace(ctx, key, SuspendOptions{Maintenance: true, ActivationUID: activationUID})
	}, func(ctx context.Context) (*ateapi.Actor, error) { return rt.GetActor(ctx, rec) })
	if result.Result != MaintenanceSaved {
		return errors.Join(result.Cause, errors.New(result.Result))
	}
	return nil
}

func (r MaintenanceRound) releases(holdID string) bool {
	op, epoch, ok := strings.Cut(holdID, "@")
	if !ok || op != r.Operation || r.ReleasedAt.IsZero() {
		return false
	}
	requested, err := time.Parse(time.RFC3339Nano, epoch)
	return err == nil && !r.ReleasedAt.Before(requested)
}
