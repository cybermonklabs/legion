package actors

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/atefake"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
)

func TestRecoveryRequiresPositiveStopAndReadsBackLostReplies(t *testing.T) {
	ctx := t.Context()
	s, err := atefake.New(atefake.Config{StateDir: t.TempDir(), Templates: map[string]atefake.Template{"test": {Command: []string{"sh", "-c", `while :; do echo write >> "writer-$$"; sleep 0.02; done`}}}, Workers: map[string]map[string]string{"old": {"pool": "serving"}, "new": {"pool": "held"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ref := &ateapi.ObjectRef{Atespace: "test", Name: "recovery"}
	a, err := s.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: ref.Name}, ActorTemplate: &ateapi.ObjectRef{Atespace: ref.Atespace, Name: "test"}, WorkerSelector: &ateapi.Selector{MatchLabels: map[string]string{"pool": "serving"}}}})
	if err != nil {
		t.Fatal(err)
	}
	uid := a.GetMetadata().GetUid()
	resume := func(ctx context.Context) error {
		_, err := s.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: ref, Options: &ateapi.ResumeActorRequest_Options{Uid: uid}})
		return err
	}
	if err := resume(ctx); err != nil {
		t.Fatal(err)
	}
	a, err = s.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
	if err != nil {
		t.Fatal(err)
	}
	old := a.GetStatus().GetWorkerAssignment()
	if err := s.SetNodeGone(old.GetWorker().GetName()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteWorker(ctx, &ateapi.DeleteWorkerRequest{Worker: old.GetWorker()}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWorkerLabels("new", map[string]string{"pool": "serving"}); err != nil {
		t.Fatal(err)
	}
	paths, err := s.Paths(ref)
	if err != nil {
		t.Fatal(err)
	}
	waitGrowingWriters(t, paths.Volume, 1)
	state := RecoveryState{Generation: 4, Execution: Execution{ActorUID: uid, ActivationUID: old.GetActorActivationUid(), Worker: old.GetWorker().GetName(), Node: old.GetNodeName()}}
	var proof StopConfirmation
	var alert string
	var reverts, resumes int
	now := time.Now()
	recovery := Recovery{
		Now: func() time.Time { return now },
		Read: func(ctx context.Context) (*ateapi.Actor, error) {
			return s.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
		},
		Save:        func(_ context.Context, next RecoveryState) error { state = next; return nil },
		ConfirmStop: func(context.Context, Execution) (StopConfirmation, error) { return proof, nil },
		Revert: func(ctx context.Context) error {
			reverts++
			_, err := s.RevertActor(ctx, &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: uid}})
			return err
		},
		Resume: func(ctx context.Context) error { resumes++; return resume(ctx) },
		Complete: func(_ context.Context, generation int64, actor *ateapi.Actor) error {
			if generation != 5 || actor.GetMetadata().GetUid() != uid {
				return errors.New("restart did not keep actor identity with higher generation")
			}
			return nil
		},
		Alert: func(cause string, _ error) { alert = cause },
	}
	if err := recovery.Reconcile(ctx, state); !errors.Is(err, ErrOldWorkerUnconfirmed) {
		if resumes > 0 {
			waitGrowingWriters(t, paths.Volume, 2)
		}
		t.Fatalf("missing worker allowed new execution before proof: reverts=%d resumes=%d error=%v", reverts, resumes, err)
	}
	if state.Generation != 4 || reverts != 0 || resumes != 0 || alert != "blocked: old worker not confirmed stopped" {
		t.Fatalf("old worker fence lost: state=%+v revert=%d resume=%d alert=%q", state, reverts, resumes, alert)
	}
	// The fake's Crash stops PID 1 even after the worker record disappeared.
	if _, err := s.Crash(ref, uid); err != nil {
		t.Fatal(err)
	}
	proof = StopConfirmation{Execution: state.Execution, Source: InstanceStopped}
	s.LoseReplyAfterCommit("RevertActor")
	s.LoseReplyAfterCommit("ResumeActor")
	if err := recovery.Reconcile(ctx, state); err != nil {
		t.Fatal(err)
	}
	if state.Generation != 5 || reverts != 1 || resumes != 1 || state.Phase != "" {
		t.Fatalf("state=%+v reverts=%d resumes=%d", state, reverts, resumes)
	}
	a, err = s.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.GetStatus().GetWorkerAssignment().GetWorker().GetName(); got != "new" {
		t.Fatalf("recovery placed on %q", got)
	}
}

func TestComputeStopRequiresExactInstance(t *testing.T) {
	old := Execution{ActorUID: "actor", ActivationUID: "old", Node: "node", NodeInstance: "project/zone/node/42"}
	for _, row := range []struct {
		name   string
		status string
		code   int
		id     uint64
		source StopSource
	}{
		{name: "powering-off", status: "STOPPING", id: 42},
		{name: "IAM refusal", code: 403},
		{name: "stopped", status: "TERMINATED", id: 42, source: InstanceStopped},
		{name: "deleted", code: 404, source: InstanceDeleted},
		{name: "name reused", status: "RUNNING", id: 43, source: InstanceDeleted},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := TerminationEvidence{Compute: func(_ context.Context, p, z, n string) (*compute.Instance, error) {
				if p != "project" || z != "zone" || n != "node" {
					t.Fatalf("wrong Compute lookup: %s/%s/%s", p, z, n)
				}
				if row.code != 0 {
					return nil, &googleapi.Error{Code: row.code}
				}
				return &compute.Instance{Name: n, Id: row.id, Status: row.status}, nil
			}}
			proof, _ := e.Confirm(t.Context(), old)
			if proof.Source != row.source || proof.confirms(old) != (row.source != 0) {
				t.Fatalf("unexpected proof %+v", proof)
			}
			other := old
			other.ActivationUID = "new"
			if proof.confirms(other) {
				t.Fatal("accepted another activation's proof")
			}
		})
	}
}

func waitGrowingWriters(t *testing.T, dir string, count int) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	prior := make(map[string]int64)
	for {
		files, err := filepath.Glob(filepath.Join(dir, "writer-*"))
		if err != nil {
			t.Fatal(err)
		}
		growing := 0
		for _, path := range files {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if size, seen := prior[path]; seen && info.Size() > size {
				growing++
			}
			prior[path] = info.Size()
		}
		if growing >= count {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("did not observe %d concurrent writers in %s", count, dir)
		case <-tick.C:
		}
	}
}
