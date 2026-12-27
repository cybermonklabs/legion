package executor

import (
	"strings"
	"testing"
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
