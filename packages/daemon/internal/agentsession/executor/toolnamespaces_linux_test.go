//go:build linux

package executor

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// A separate tool user keeps its tools out of namespaces unless the executor maps that user into
// them. The first two rows are the control that other modes are unchanged: no tool user probes as
// before, and a tool user without ToolUserNamespaces is refused before any probe. Only with
// ToolUserNamespaces does the probe run, and then as the tool user.
func TestToolNamespacesWithAToolUser(t *testing.T) {
	t.Parallel()
	tool := &toolwrap.Identity{UID: 64201, GID: 64201, Groups: []uint32{64201}}
	failed := errors.New("the probe failed")
	for _, tc := range []struct {
		name      string
		cfg       Config
		probe     error
		probed    bool
		probedFor *toolwrap.Identity
		want      string
	}{
		{name: "no tool user", cfg: Config{Toolwrap: "/tw"}, probed: true},
		{name: "a tool user the namespaces do not map", cfg: Config{Toolwrap: "/tw", User: tool}, want: "a separate Unix tool user is configured"},
		{name: "a tool user the namespaces map", cfg: Config{Toolwrap: "/tw", User: tool, ToolUserNamespaces: true}, probed: true, probedFor: tool},
		{name: "a failed probe as the tool user", cfg: Config{Toolwrap: "/tw", User: tool, ToolUserNamespaces: true}, probe: failed, probed: true, probedFor: tool, want: failed.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var probed bool
			var probedFor *toolwrap.Identity
			err := checkToolNamespaces(context.Background(), &tc.cfg, func(_ context.Context, binary string, user *toolwrap.Identity) error {
				if binary != "/tw" {
					t.Errorf("probe of %q, want the configured toolwrap", binary)
				}
				probed, probedFor = true, user
				return tc.probe
			})
			if probed != tc.probed || probedFor != tc.probedFor {
				t.Errorf("probed %v as %+v, want %v as %+v", probed, probedFor, tc.probed, tc.probedFor)
			}
			if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("checkToolNamespaces = %v, want %q", err, tc.want)
			}
		})
	}
}

// The reaper learns the tool user only from its command line, and only a namespaced executor
// with a tool user passes it. The row without one is the control: the command line is as before.
func TestReaperArgsNameTheToolUserOnlyWhenMapped(t *testing.T) {
	t.Parallel()
	if got, want := reaperArgs("/s", 7, nil), []string{"--socket", "/s", "--generation", "7"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reaperArgs without a tool user = %q, want %q", got, want)
	}
	tool := &toolwrap.Identity{UID: 64201, GID: 64201, Groups: []uint32{64201, 64202}}
	want := []string{"--socket", "/s", "--generation", "7", "--tool-identity", "64201:64201:64201,64202"}
	if got := reaperArgs("/s", 7, tool); !reflect.DeepEqual(got, want) {
		t.Fatalf("reaperArgs with a tool user = %q, want %q", got, want)
	}
}
