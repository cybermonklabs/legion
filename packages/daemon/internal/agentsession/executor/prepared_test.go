package executor

import (
	"strings"
	"testing"

	"github.com/google/uuid"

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
