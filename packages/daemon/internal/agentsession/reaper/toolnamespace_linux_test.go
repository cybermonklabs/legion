package reaper

import (
	"os"
	"reflect"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// A namespaced launch maps the tool user the reaper was given at its start, and nothing the
// launch asks for. The rows before MapToolUser are the control that other modes are unchanged:
// with no tool user a namespaced launch forks with exactly NamespaceAttrs, and a launch that is
// not namespaced is a session of its own either way.
func TestNamespacedLaunchMapsTheReapersToolUser(t *testing.T) {
	t.Parallel()
	session := &syscall.SysProcAttr{Setsid: true}
	s := &Supervisor{}
	plain, err := s.launchAttrs(true)
	if err != nil || !reflect.DeepEqual(plain, toolwrap.NamespaceAttrs()) {
		t.Fatalf("namespaced launch without a tool user = %+v, %v; want NamespaceAttrs() exactly", plain, err)
	}
	if got, err := s.launchAttrs(false); err != nil || !reflect.DeepEqual(got, session) {
		t.Fatalf("launch without a namespace = %+v, %v; want %+v", got, err, session)
	}

	tool := &toolwrap.Identity{UID: 64201, GID: 64201, Groups: []uint32{64201, 64202}}
	if err := s.MapToolUser(tool); err != nil {
		t.Fatal(err)
	}
	want, err := toolwrap.NamespaceAttrsFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := s.launchAttrs(true)
	if err != nil || !reflect.DeepEqual(mapped, want) || reflect.DeepEqual(mapped, plain) {
		t.Fatalf("namespaced launch with tool user %+v = %+v, %v; want %+v", tool, mapped, err, want)
	}
	if got, err := s.launchAttrs(false); err != nil || !reflect.DeepEqual(got, session) {
		t.Fatalf("launch without a namespace after MapToolUser = %+v, %v; want %+v", got, err, session)
	}

	refused := &Supervisor{}
	if err := refused.MapToolUser(&toolwrap.Identity{UID: uint32(os.Getuid()), GID: 64201}); err == nil || refused.toolUser != nil {
		t.Fatalf("MapToolUser took the reaper's own user as the tool user: %v", err)
	}
}
