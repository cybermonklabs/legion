package shimwire

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestLaunchDataRoundTripsAndRefusesDamage(t *testing.T) {
	t.Parallel()
	env := []string{"PATH=/usr/bin", "EMPTY=", "WITH=equals=inside", "UNICODE=é"}
	data, err := EncodeLaunchData(env)
	if err != nil {
		t.Fatal(err)
	}
	section := io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data)))
	got, err := DecodeLaunchData(section)
	if err != nil || !slices.Equal(got, env) {
		t.Fatalf("decoded %q, %v; want %q", got, err, env)
	}
	again, err := DecodeLaunchData(io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data))))
	if err != nil || !slices.Equal(again, env) {
		t.Fatalf("an independent read decoded %q, %v", again, err)
	}
	for name, damaged := range map[string][]byte{
		"no header":  data[4:],
		"truncated":  data[:len(data)-2],
		"extra byte": append(slices.Clone(data), 0),
		"no entry name": func() []byte {
			bad, _ := EncodeLaunchData([]string{"X=1"})
			bad[8] = '='
			return bad
		}(),
	} {
		if _, err := DecodeLaunchData(bytes.NewReader(damaged)); !errors.Is(err, ErrLaunchData) {
			t.Errorf("%s: decode returned %v, want ErrLaunchData", name, err)
		}
	}
	for _, bad := range [][]string{{"NOEQUALS"}, {"=value"}, {"NUL=a\x00b"}, {"BIG=" + strings.Repeat("x", MaxLaunchData)}} {
		if _, err := EncodeLaunchData(bad); !errors.Is(err, ErrLaunchData) {
			t.Errorf("encode %.20q returned %v, want ErrLaunchData", bad[0], err)
		}
	}
}

func TestReservedLaunchNamesAreRemoved(t *testing.T) {
	t.Parallel()
	env := []string{"A=1", LaunchReportVariable + "=3", RecordedIDVariable + "=x", "AGENT_SESSION_POD_UID=u", "B=2"}
	if name, held := HeldReserved(env); !held || name != LaunchReportVariable {
		t.Fatalf("HeldReserved = %q, %t", name, held)
	}
	if got := WithoutReserved(env); !slices.Equal(got, []string{"A=1", "B=2"}) {
		t.Fatalf("WithoutReserved = %q", got)
	}
	if _, held := HeldReserved([]string{"A=1"}); held {
		t.Fatal("an ordinary environment holds a reserved name")
	}
}

func TestLauncherStartValidatesItsRecordedExpectation(t *testing.T) {
	t.Parallel()
	valid := LauncherStart{ID: "s", Generation: 4, Argv: []string{"/bin/true"}, AgentExecutable: "/opt/omp/bin/omp",
		Recorded: &LauncherRecorded{SessionID: "01234567-89ab-cdef-0123-456789abcdef", PodUID: "uid", Role: "controller", Generation: 4}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*LauncherStart){
		"no id":           func(f *LauncherStart) { f.Recorded.SessionID = "" },
		"path id":         func(f *LauncherStart) { f.Recorded.SessionID = "a/b" },
		"spaced id":       func(f *LauncherStart) { f.Recorded.SessionID = "a b" },
		"no pod uid":      func(f *LauncherStart) { f.Recorded.PodUID = "" },
		"no role":         func(f *LauncherStart) { f.Recorded.Role = "" },
		"other gen":       func(f *LauncherStart) { f.Recorded.Generation = 5 },
		"no executable":   func(f *LauncherStart) { f.AgentExecutable = "" },
		"resume id":       func(f *LauncherStart) { f.ResumeSessionID = "x" },
		"resume file":     func(f *LauncherStart) { f.ResumeFile = "/f.jsonl" },
		"resume by agent": func(f *LauncherStart) { f.ResumeSession = "x"; f.Argv = append(f.Argv, "--resume=x") },
	} {
		start := valid
		recorded := *valid.Recorded
		start.Recorded = &recorded
		start.Argv = slices.Clone(valid.Argv)
		change(&start)
		if err := start.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("%s: Validate returned %v, want a malformed frame", name, err)
		}
	}
}
