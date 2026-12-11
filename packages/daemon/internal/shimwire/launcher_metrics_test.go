package shimwire

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestLauncherStateMetricsOptionalAcrossVersions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		line string
		want *LauncherSessions
	}{
		{`{"type":"launcher_state"}`, nil},
		{`{"type":"launcher_state","sessions":{"agent":0,"launcher":0}}`, &LauncherSessions{}},
		{`{"type":"launcher_state","sessions":{"agent":3,"launcher":2}}`, &LauncherSessions{Agent: 3, Launcher: 2}},
	} {
		frame, err := Decode([]byte(tc.line))
		if err != nil { t.Fatal(err) }
		got := frame.(LauncherState).Sessions
		if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) { t.Fatalf("%s: sessions = %#v, want %#v", tc.line, got, tc.want) }
	}
	var old struct { Child *LauncherChild `json:"child,omitempty"`; LastExit *LauncherExit `json:"lastExit,omitempty"` }
	encoded, err := json.Marshal(LauncherState{Child: &LauncherChild{Generation: 7, PID: 42}, Sessions: &LauncherSessions{Agent: 3, Launcher: 2}})
	if err != nil { t.Fatal(err) }
	if err := json.Unmarshal(encoded, &old); err != nil { t.Fatalf("old decoder: %v", err) }
	if old.Child == nil || old.Child.Generation != 7 || old.Child.PID != 42 { t.Fatalf("old decoder lost child: %#v", old.Child) }
	encoded, err = json.Marshal(LauncherState{})
	if err != nil { t.Fatal(err) }
	if bytes.Contains(encoded, []byte(`"sessions"`)) { t.Fatalf("nil sessions encoded: %s", encoded) }
}
