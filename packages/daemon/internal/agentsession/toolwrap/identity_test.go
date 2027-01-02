package toolwrap

import (
	"reflect"
	"strings"
	"testing"
)

// A tool account gives its tools its UID, primary GID and groups, and never root's user or group.
// The accepted row is the control: an account the refusals do not name passes unchanged.
func TestNewIdentityRefusesRootUserAndGroup(t *testing.T) {
	t.Parallel()
	got, err := NewIdentity("21003", "21003", []string{"21003", "21004"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (&Identity{UID: 21003, GID: 21003, Groups: []uint32{21003, 21004}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
	for _, tc := range []struct {
		name, uid, gid string
		groups         []string
		want           string
	}{
		{"root user", "0", "21003", []string{"21003"}, "uid 0 is not allowed"},
		{"root primary group", "21003", "0", []string{"0"}, "gid 0 is not allowed"},
		{"root supplementary group", "21003", "21003", []string{"21003", "0"}, "group 0 is not allowed"},
		{"unreadable UID", "x", "21003", nil, "read UID"},
		{"unreadable GID", "21003", "x", nil, "read GID"},
		{"unreadable group", "21003", "21003", []string{"x"}, "read supplementary GID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, err := NewIdentity(tc.uid, tc.gid, tc.groups)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewIdentity(%q, %q, %q) = %+v, %v; want an error naming %q", tc.uid, tc.gid, tc.groups, id, err, tc.want)
			}
		})
	}
}
