package reaper

import (
	"os"
	"strings"
	"testing"
)

// A uid_map maps the parent's root only when a line's outside range starts at 0. Bazel's
// linux-sandbox maps just the user's own uid, so root is hidden there, and every file root owns
// shows the overflow uid; the initial namespace maps everything, root included.
func TestAUidMapSaysWhetherTheParentsRootHasAnID(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, uidMap string
		mapped, bad  bool
	}{
		{name: "the initial namespace", uidMap: "         0          0 4294967295\n", mapped: true},
		{name: "a sandbox that maps only the user", uidMap: "      1001       1001          1\n"},
		{name: "a fake root over the user", uidMap: "         0       1001          1\n"},
		{name: "root among several ranges", uidMap: "1001 1001 1\n0 0 1\n", mapped: true},
		{name: "an empty range at root", uidMap: "0 0 0\n"},
		{name: "a line that is not three ids", uidMap: "0 0\n", bad: true},
		{name: "a line whose id is not a number", uidMap: "0 root 1\n", bad: true},
	} {
		mapped, err := mapsParentRoot(c.uidMap)
		if (err != nil) != c.bad || mapped != c.mapped {
			t.Errorf("%s: mapsParentRoot(%q) = %v, %v; want mapped %v, an error %v", c.name, c.uidMap, mapped, err, c.mapped, c.bad)
		}
	}
}

// The overflow uid is trusted as a hidden root only by a supervisor that opted in, only where
// root is hidden, and only on a read-only mount that no group or other may write. Everywhere else
// it is the stranger it looks like. Two owners show that uid inside such a namespace and could
// write the component: an owner the namespace does not map, which writes from outside it, and a
// user the namespace maps to that number, which writes from inside it. Neither is trusted on a
// writable mount, and neither is trusted without the opt-in, which no production executor gives.
func TestAComponentOwnedByAHiddenRootIsTrustedOnlyWhereRootIsHidden(t *testing.T) {
	t.Parallel()
	const me, overflow = 1001, 65534
	hidden := userNamespace{rootMapped: false, overflowUID: overflow}
	initial := userNamespace{rootMapped: true, overflowUID: overflow}
	for _, c := range []struct {
		name     string
		uid      uint32
		mode     os.FileMode
		readOnly bool
		ns       userNamespace
		optedIn  bool
		refuse   string
	}{
		{name: "root's directory", uid: 0, mode: 0o755, ns: initial},
		{name: "this process's directory", uid: me, mode: 0o755, ns: initial},
		{name: "root's group-writable directory", uid: 0, mode: 0o775, ns: initial},
		{name: "root's sticky world-writable directory", uid: 0, mode: 0o777 | os.ModeSticky, ns: initial},
		{name: "root's world-writable directory", uid: 0, mode: 0o777, ns: initial, refuse: "world-writable"},
		{name: "a stranger's directory", uid: 2002, mode: 0o755, ns: hidden, readOnly: true, optedIn: true, refuse: "neither root nor this process"},
		{name: "a real overflow uid where root is mapped", uid: overflow, mode: 0o755, ns: initial, readOnly: true, optedIn: true, refuse: "neither root nor this process"},
		{name: "a hidden owner's read-only directory without the opt-in", uid: overflow, mode: 0o755, ns: hidden, readOnly: true, refuse: "neither root nor this process"},
		{name: "a hidden owner's read-only directory", uid: overflow, mode: 0o755, ns: hidden, readOnly: true, optedIn: true},
		{name: "a hidden owner's read-only program", uid: overflow, mode: 0o555, ns: hidden, readOnly: true, optedIn: true},
		{name: "an unmapped owner's directory on a writable mount", uid: overflow, mode: 0o755, ns: hidden, optedIn: true, refuse: "on a writable mount"},
		{name: "a user mapped to the overflow uid, on a writable mount", uid: overflow, mode: 0o700, ns: hidden, optedIn: true, refuse: "on a writable mount"},
		{name: "a hidden owner's group-writable directory", uid: overflow, mode: 0o775, ns: hidden, readOnly: true, optedIn: true, refuse: "writable by its group or others"},
		{name: "a hidden owner's sticky world-writable directory", uid: overflow, mode: 0o777 | os.ModeSticky, ns: hidden, readOnly: true, optedIn: true, refuse: "writable by its group or others"},
	} {
		err := trustedComponent(component{path: "/x", uid: c.uid, mode: c.mode, readOnly: c.readOnly}, me, c.ns, c.optedIn)
		switch {
		case c.refuse == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.refuse != "" && (err == nil || !strings.Contains(err.Error(), c.refuse)):
			t.Errorf("%s: answered %v; want a refusal naming %q", c.name, err, c.refuse)
		}
	}
}
