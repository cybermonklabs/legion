//go:build linux

package executor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A pod executor names its whole placement or none of it. The log refuses a `pod:` host reference
// without the namespace and name, and needs the container to match a termination message, so a
// half-named pod executor is refused here, where the reason can be said, rather than at
// registration where it would read as a rejected registration.
func TestAPodExecutorNamesItsWholePlacement(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"only the uid":      {"LEGION_POD_UID": "uid-1"},
		"no container":      {"LEGION_POD_UID": "uid-1", "LEGION_POD_NAMESPACE": "ns", "LEGION_POD_NAME": "pod"},
		"no namespace":      {"LEGION_POD_UID": "uid-1", "LEGION_POD_NAME": "pod", "LEGION_CONTAINER_NAME": "legion"},
		"only a container":  {"LEGION_CONTAINER_NAME": "legion"},
		"no uid but a name": {"LEGION_POD_NAMESPACE": "ns", "LEGION_POD_NAME": "pod", "LEGION_CONTAINER_NAME": "legion"},
	} {
		t.Run(name, func(t *testing.T) {
			for key, value := range env {
				t.Setenv(key, value)
			}
			if _, _, err := hostReference(); err == nil {
				t.Fatalf("a pod executor with %s was accepted; its registration would be refused by the log", name)
			} else if !strings.Contains(err.Error(), "LEGION_") {
				t.Fatalf("the refusal does not name what is missing: %v", err)
			}
		})
	}
}

// With the whole placement named, the host reference is the pod's uid and the placement carries
// the three fields the log needs.
func TestAWholePodPlacementIsCarried(t *testing.T) {
	t.Setenv("LEGION_POD_UID", "uid-1")
	t.Setenv("LEGION_POD_NAMESPACE", "sessions")
	t.Setenv("LEGION_POD_NAME", "legion-worker-7")
	t.Setenv("LEGION_CONTAINER_NAME", "legion")
	ref, pod, err := hostReference()
	if err != nil {
		t.Fatal(err)
	}
	if ref != "pod:uid-1" {
		t.Fatalf("the host reference is %q; want the pod's own uid", ref)
	}
	if pod == nil || pod.Namespace != "sessions" || pod.Name != "legion-worker-7" || pod.Container != "legion" {
		t.Fatalf("the placement is %+v; want the namespace, name and container as read", pod)
	}
}

// The evidence an executor registers must be a value the log accepts. Checking the string alone
// would not catch a value its table refuses, which stops the executor before it serves, so this
// registers a prepared executor against the real log.
func TestAPreparedExecutorRegistersWhatItRead(t *testing.T) {
	t.Parallel()
	log := newTestLog(t)
	ctx := testwait.Context(t)
	prepared, err := PrepareRegistration(ctx, Config{
		ID: "prepared-test", URL: "http://127.0.0.1:1", Token: "test",
		Dir: t.TempDir(), Toolwrap: toolwrapBin, Resolve: shell, Log: log,
		Start: procgroup.NoReaper, Logf: t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Close() })

	registration := prepared.Registration()
	// This executor has no delegated cgroup subtree, so it can give no group evidence and must
	// say so rather than claim the kind it cannot produce.
	if registration.Evidence != EvidenceFenceOnly {
		t.Fatalf("the registration offers evidence %q; want %q without a delegated subtree", registration.Evidence, EvidenceFenceOnly)
	}
	if len(registration.EvidenceReasons) == 0 {
		t.Fatal("the registration gives no reason for the weaker evidence")
	}
	if registration.RecordDirID == uuid.Nil || registration.HostRef == "" || registration.Incarnation == uuid.Nil {
		t.Fatalf("the registration is incomplete: %+v", registration)
	}

	incarnation, err := log.RegisterExecutor(ctx, registration)
	if err != nil {
		t.Fatalf("the log refused what this executor read about itself: %v", err)
	}
	e, err := prepared.New(sessionlog.ExecutorCredential{
		ExecutorID: registration.ID, Incarnation: incarnation, Token: registration.Token,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	if e.incarnation != incarnation.String() {
		t.Fatalf("the executor serves as incarnation %q; the log issued %s", e.incarnation, incarnation)
	}
}

// An executor built through Prepared must behave as one built through New. The two constructors
// shared no settling before, so a prepared executor started with a zero poll interval and
// panicked the first time it followed a call. This runs a call to its result through a prepared
// executor, which is the behaviour a defaulted field exists for.
func TestAPreparedExecutorFollowsACallToItsResult(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	_ = r.e.Close()
	prepared, err := PrepareRegistration(ctx, Config{
		ID: "executor-test", URL: "http://127.0.0.1:1", Token: "test",
		Dir: r.dir, Toolwrap: toolwrapBin, Reaper: reaperBin, TrustReadOnlyUnmapped: true,
		Resolve: shell, Log: r.log, Start: procgroup.NoReaper, Logf: t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Close() })
	registration := prepared.Registration()
	incarnation, err := r.log.RegisterExecutor(ctx, registration)
	if err != nil {
		t.Fatal(err)
	}
	e, err := prepared.New(sessionlog.ExecutorCredential{
		ExecutorID: registration.ID, Incarnation: incarnation, Token: registration.Token,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	// Every field a constructor may default must be filled, or the first followed call panics.
	if e.cfg.Poll == 0 || e.cfg.Grace == 0 || e.cfg.FollowGiveUp == 0 || e.cfg.Logf == nil {
		t.Fatalf("a prepared executor was built with unset defaults: poll=%v grace=%v giveUp=%v", e.cfg.Poll, e.cfg.Grace, e.cfg.FollowGiveUp)
	}
	r.e = e
	r.run("prepared", `true`)
	if res := r.result("prepared"); res.Status != event.StatusOK {
		t.Fatalf("a call through a prepared executor ended %+v; want ok", res)
	}
}

// Preparation checks what an executor cannot run without, before anything is locked or
// registered. A config missing a required field is refused by both constructors alike, so the
// CLI cannot register an executor that could never serve.
func TestPreparationRefusesAConfigThatCannotServe(t *testing.T) {
	t.Parallel()
	log := newTestLog(t)
	for name, cfg := range map[string]Config{
		"no id":      {Dir: t.TempDir(), Toolwrap: toolwrapBin, Resolve: shell, Log: log, Start: procgroup.NoReaper},
		"no dir":     {ID: "x", Toolwrap: toolwrapBin, Resolve: shell, Log: log, Start: procgroup.NoReaper},
		"no resolve": {ID: "x", Dir: t.TempDir(), Toolwrap: toolwrapBin, Log: log, Start: procgroup.NoReaper},
		"no log":     {ID: "x", Dir: t.TempDir(), Toolwrap: toolwrapBin, Resolve: shell, Start: procgroup.NoReaper},
		"no start":   {ID: "x", Dir: t.TempDir(), Toolwrap: toolwrapBin, Resolve: shell, Log: log},
	} {
		t.Run(name, func(t *testing.T) {
			prepared, err := PrepareRegistration(testwait.Context(t), cfg)
			if err == nil {
				_ = prepared.Close()
				t.Fatalf("a config with %s prepared successfully", name)
			}
			if _, newErr := New(cfg); newErr == nil {
				t.Fatalf("New accepted a config with %s that PrepareRegistration refused", name)
			}
		})
	}
}

// A preparation that fails must leave its directories free. It takes their locks to hold them
// from registration until New, so a failure that kept them would stop the next executor from
// ever starting, with nothing holding them but a dead attempt.
func TestAFailedPreparationLeavesItsDirectoriesFree(t *testing.T) {
	t.Parallel()
	log := newTestLog(t)
	dir := t.TempDir()
	ctx := testwait.Context(t)
	// A missing helper binary fails preparation after the directories are settled.
	if _, err := PrepareRegistration(ctx, Config{
		ID: "x", Dir: dir, Toolwrap: filepath.Join(t.TempDir(), "no-such-toolwrap"),
		Resolve: shell, Log: log, Start: procgroup.NoReaper, Logf: t.Logf,
	}); err == nil {
		t.Fatal("preparation succeeded with no helper binary")
	}
	// The same directories must now be free for a preparation that can serve.
	prepared, err := PrepareRegistration(ctx, Config{
		ID: "x", URL: "http://127.0.0.1:1", Token: "test", Dir: dir,
		Toolwrap: toolwrapBin, Resolve: shell, Log: log, Start: procgroup.NoReaper, Logf: t.Logf,
	})
	if err != nil {
		t.Fatalf("the failed preparation kept its directories: %v", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	// And Close releases them too, so a preparation that is never used blocks nothing.
	again, err := PrepareRegistration(ctx, Config{
		ID: "x", URL: "http://127.0.0.1:1", Token: "test", Dir: dir,
		Toolwrap: toolwrapBin, Resolve: shell, Log: log, Start: procgroup.NoReaper, Logf: t.Logf,
	})
	if err != nil {
		t.Fatalf("a closed preparation kept its directories: %v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatal(err)
	}
}
