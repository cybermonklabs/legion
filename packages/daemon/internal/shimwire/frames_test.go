package shimwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const agentBusyMessage = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."

func TestEveryExchangedFrameRoundTripsItsWireLine(t *testing.T) {
	for _, tc := range []struct {
		name  string
		line  string
		frame Frame
	}{
		{"launcher_hello_ack", `{"type":"launcher_hello_ack"}`, LauncherHelloAck{}},
		{
			"launcher_hello_ack with trimmer settings",
			`{"type":"launcher_hello_ack","volumeTrim":{"highPercent":85,"lowPercent":70,"minAgeMinutes":120,"intervalSeconds":60}}`,
			LauncherHelloAck{VolumeTrim: &LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60}},
		},
		{
			"launcher_volume_report",
			`{"type":"launcher_volume_report","trimmer":"trim-9f3c","episode":2,"raisedBy":"rise","usedBytes":48318382080,"freeBytes":5368709120,"freedBytes":10737418240,` +
				`"stopReason":"the reading fell below the low mark","refusedReads":["1842 role-init"],` +
				`"sizes":[{"path":"/legion/go/build","bytes":32212254720,"bytesOverHour":21474836480,"bytesOverDay":10737418240},` +
				`{"path":"/legion/scratch/tmp","bytes":16106127360,"bytesOverHour":8589934592,"bytesOverDay":0,"refused":"/legion/scratch/tmp/.../locked (depth 3)","refusals":2,"hardLinkLimitReached":true}],` +
				`"sizesAt":"2026-11-10T04:05:06Z","sizesPartial":true,"sizesMissing":[{"path":"/legion/uv","reason":"openat: permission denied"}],` +
				`"faults":["panic: the size walk read a path that went away (goroutine 42)"],"switchedOff":true}`,
			LauncherVolumeReport{
				Trimmer: "trim-9f3c", Episode: 2, RaisedBy: VolumeEpisodeRise,
				UsedBytes: 48_318_382_080, FreeBytes: 5_368_709_120, FreedBytes: 10_737_418_240,
				StopReason:   "the reading fell below the low mark",
				RefusedReads: []string{"1842 role-init"},
				Sizes: []LauncherVolumeSize{
					{Path: "/legion/go/build", Bytes: 32_212_254_720, BytesOverHour: 21_474_836_480, BytesOverDay: 10_737_418_240},
					{Path: "/legion/scratch/tmp", Bytes: 16_106_127_360, BytesOverHour: 8_589_934_592,
						Refused: "/legion/scratch/tmp/.../locked (depth 3)", Refusals: 2, HardLinkLimitReached: true},
				},
				SizesAt:      time.Date(2026, 11, 10, 4, 5, 6, 0, time.UTC),
				SizesPartial: true,
				SizesMissing: []LauncherVolumeMissing{{Path: "/legion/uv", Reason: "openat: permission denied"}},
				Faults:       []string{"panic: the size walk read a path that went away (goroutine 42)"},
				SwitchedOff:  true,
			},
		},
		{
			"launcher_state",
			`{"type":"launcher_state","child":{"generation":7,"pid":42},"lastExit":{"generation":6,"code":143,"signal":"terminated"}}`,
			LauncherState{Child: &LauncherChild{Generation: 7, PID: 42}, LastExit: &LauncherExit{Generation: 6, Code: 143, Signal: "terminated"}},
		},
		{
			"launcher_start",
			`{"type":"launcher_start","id":"start-1","generation":7,"argv":["omp","acp"],"env":["A=B"],"files":{"LEGION_BOOT_TOKEN":"boot-7"},"agent":{"program":"claude-code","issue":"ACME-945","role":"implementer-2","roleType":"implementer","directory":"/legion/work/ACME-945","conversation":"7f1d2c3b-1111-4222-8333-444455556666","executable":"/state/g9/claude","model":"claude-opus-5-6","roleTextFile":"/state/g9/role.md","pluginDirs":["/plugins/legion"],"toolServers":[{"name":"legion","command":"/opt/bun","args":["channel.js"],"env":{"DATA":"/state/data"}}],"skillInstaller":"/opt/legion/bin/activate-role","providerEnvDir":"/var/run/legion/providers","newTries":5,"beside":[["/opt/envoy","agent"]],"callLimits":{"toolSeconds":3600,"waitSeconds":14400,"modelSeconds":7200}}}`,
			LauncherStart{ID: "start-1", Generation: 7, Argv: []string{"omp", "acp"}, Agent: agentOrder().Agent, Env: []string{"A=B"}, Files: map[string]string{"LEGION_BOOT_TOKEN": "boot-7"}},
		},
		{
			"launcher_start_result",
			`{"type":"launcher_start_result","id":"start-1","ok":true,"runningGeneration":7}`,
			LauncherStartResult{ID: "start-1", OK: true, RunningGeneration: 7},
		},
		{
			"launcher_stop",
			`{"type":"launcher_stop","id":"stop-1","generation":7,"graceMs":10000}`,
			LauncherStop{ID: "stop-1", Generation: 7, GraceMs: 10_000},
		},
		{"launcher_stop_result", `{"type":"launcher_stop_result","id":"stop-1","ok":true}`, LauncherStopResult{ID: "stop-1", OK: true}},
		{
			"launcher_leak_check",
			`{"type":"launcher_leak_check","id":"leak-check-leak-check-v15-2c26b46b68ff","index":0,"count":1,"tag":"leak-check-v15","sha256":"2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae","payload":"Zm9v"}`,
			LauncherLeakCheck{ID: "leak-check-leak-check-v15-2c26b46b68ff", Index: 0, Count: 1, Tag: "leak-check-v15",
				SHA256: "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae", Payload: []byte("foo")},
		},
		{
			"launcher_leak_check_result of an install",
			`{"type":"launcher_leak_check_result","id":"leak-check-leak-check-v15-2c26b46b68ff","index":0,"ok":true,"installed":true}`,
			LauncherLeakCheckResult{ID: "leak-check-leak-check-v15-2c26b46b68ff", Index: 0, OK: true, Installed: true},
		},
		{
			"refused launcher_leak_check_result",
			`{"type":"launcher_leak_check_result","id":"leak-check-leak-check-v15-2c26b46b68ff","index":0,"ok":false,"error":"the shared public leak check could not be installed: the pod's launcher was served leak-check-v15, not its own pin leak-check-v16"}`,
			LauncherLeakCheckResult{ID: "leak-check-leak-check-v15-2c26b46b68ff", Index: 0,
				Error: "the shared public leak check could not be installed: the pod's launcher was served leak-check-v15, not its own pin leak-check-v16"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := Decode([]byte(tc.line))
			if err != nil {
				t.Fatalf("Decode(%s): %v", tc.line, err)
			}
			if !reflect.DeepEqual(decoded, tc.frame) {
				t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.frame)
			}
			encoded, err := json.Marshal(tc.frame)
			if err != nil {
				t.Fatalf("Marshal(%#v): %v", tc.frame, err)
			}
			if string(encoded) != tc.line {
				t.Fatalf("Marshal(%#v) = %s, want %s", tc.frame, encoded, tc.line)
			}
		})
	}
}

func TestAnUnknownFrameTypeDecodesToItsRawJSON(t *testing.T) {
	line := `{"type":"error","message":"the provider closed the stream","retryable":true}`
	decoded, err := Decode([]byte(line))
	if err != nil {
		t.Fatalf("Decode(%s): %v", line, err)
	}
	raw, ok := decoded.(Raw)
	if !ok {
		t.Fatalf("Decode(%s) = %#v, want a Raw frame", line, decoded)
	}
	if raw.FrameType() != "error" {
		t.Fatalf("FrameType() = %q, want %q", raw.FrameType(), "error")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("Marshal(%#v): %v", raw, err)
	}
	if string(encoded) != line {
		t.Fatalf("Marshal(raw) = %s, want the line unchanged %s", encoded, line)
	}
	decoded, err = Decode([]byte(`{"messages":[]}`))
	if err != nil {
		t.Fatalf("Decode of a frame without a type: %v", err)
	}
	if got := decoded.FrameType(); got != "" {
		t.Fatalf("FrameType() = %q, want the empty string", got)
	}
}

func TestALineThatIsNotAJSONObjectIsRefused(t *testing.T) {
	for _, line := range []string{"", "   ", "not json", "null", "[1,2]", `"a string"`, "42", "{"} {
		if _, err := Decode([]byte(line)); !errors.Is(err, ErrNotAFrame) {
			t.Fatalf("Decode(%q) error = %v, want ErrNotAFrame", line, err)
		}
	}
}

func TestTheFramesTheShippedCodeValidatesRefuseTheirMalformedForms(t *testing.T) {
	report := LauncherVolumeReport{Trimmer: "trim-9f3c", Episode: 1, RaisedBy: VolumeEpisodeFirst}
	if err := report.Validate(); err != nil {
		t.Fatalf("LauncherVolumeReport.Validate: %v", err)
	}
	for _, tc := range []struct {
		name  string
		frame LauncherVolumeReport
	}{
		{"no trimmer", LauncherVolumeReport{Episode: 1, RaisedBy: VolumeEpisodeFirst}},
		{"an episode below the first", LauncherVolumeReport{Trimmer: report.Trimmer, RaisedBy: VolumeEpisodeFirst}},
	} {
		if err := tc.frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Fatalf("%s: Validate = %v, want ErrMalformedFrame", tc.name, err)
		}
	}
}

func TestAnOlderDaemonsAdoptionAndStartFramesDecodeAsUnknownFrames(t *testing.T) {
	for _, line := range []string{
		`{"type":"adopt-working-copy","id":"r4","jjUser":"legion","jjEmail":"legion@example.com","timeoutMs":30000,"branch":"legion/ACME-1.d"}`,
		`{"type":"start-at-branch","id":"s1","bookmark":"legion/ACME-1","base":"main","mergedHead":"` + strings.Repeat("c", 40) + `","timeoutMs":120000}`,
	} {
		frame, err := Decode([]byte(line))
		if err != nil {
			t.Fatalf("Decode(%s): %v", line, err)
		}
		raw, ok := frame.(Raw)
		if !ok || string(raw.JSON) != line {
			t.Errorf("Decode(%s) = %#v, want the line kept verbatim as a frame this package does not model", line, frame)
		}
	}
}

func TestAVolumeReportOverAListCapIsRefused(t *testing.T) {
	at := LauncherVolumeReport{
		Trimmer: "trim-9f3c", Episode: 1, RaisedBy: VolumeEpisodeFirst,
		Sizes:        make([]LauncherVolumeSize, VolumeReportSizes),
		SizesMissing: make([]LauncherVolumeMissing, VolumeReportSizesMissing),
		RefusedReads: make([]string, VolumeReportRefusedReads),
		Faults:       make([]string, VolumeReportFaults),
	}
	if err := at.Validate(); err != nil {
		t.Fatalf("a report holding every list at its cap was refused: %v", err)
	}
	for _, tc := range []struct {
		list string
		over func(*LauncherVolumeReport)
	}{
		{"sizes", func(r *LauncherVolumeReport) { r.Sizes = append(r.Sizes, LauncherVolumeSize{}) }},
		{"sizesMissing", func(r *LauncherVolumeReport) { r.SizesMissing = append(r.SizesMissing, LauncherVolumeMissing{}) }},
		{"refusedReads", func(r *LauncherVolumeReport) { r.RefusedReads = append(r.RefusedReads, "") }},
		{"faults", func(r *LauncherVolumeReport) { r.Faults = append(r.Faults, "") }},
	} {
		t.Run(tc.list, func(t *testing.T) {
			report := at
			tc.over(&report)
			err := report.Validate()
			if !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.list+" holds") {
				t.Fatalf("a report holding one entry past the cap of %s validated as %v, want ErrMalformedFrame naming the list", tc.list, err)
			}
		})
	}
}

func TestALauncherStartFileIsAPathUnderTheGenerationsDirectory(t *testing.T) {
	for _, name := range []string{"LEGION_BOOT_TOKEN", "omp-rules/rules/github-api-budget.md"} {
		start := LauncherStart{ID: "start-1", Generation: 7, Argv: []string{"omp", "acp"}, Agent: agentOrder().Agent, Files: map[string]string{name: "text"}}
		if err := start.Validate(); err != nil {
			t.Errorf("a start writing the file %q was refused: %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "../out", "/abs", "omp-rules//rules", "omp-rules/../out", "omp-rules/./rules", "omp-rules/", "omp\x00rules"} {
		start := LauncherStart{ID: "start-1", Generation: 7, Argv: []string{"omp", "acp"}, Agent: agentOrder().Agent, Files: map[string]string{name: "text"}}
		if err := start.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("a start writing the file %q validated as %v, want ErrMalformedFrame", name, err)
		}
	}
}

func TestALauncherStartNamingACredentialMustBoundItsWait(t *testing.T) {
	start := LauncherStart{ID: "start-1", Generation: 7, Argv: []string{"omp", "acp"}, Agent: agentOrder().Agent}
	if err := start.Validate(); err != nil {
		t.Fatalf("a start naming no credential was refused: %v", err)
	}
	bounded := LauncherGitHubCredential{HostsFile: "acme/hosts.yml", TokenDigest: strings.Repeat("ab", 32), WaitMs: 110_000}
	start.GitHubCredential = &bounded
	if err := start.Validate(); err != nil {
		t.Fatalf("a start naming a credential with a bound of %d ms was refused: %v", bounded.WaitMs, err)
	}
	for _, wait := range []int{0, -1} {
		unbounded := bounded
		unbounded.WaitMs = wait
		start.GitHubCredential = &unbounded
		if err := start.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "waitMs") {
			t.Errorf("a start naming a credential with waitMs %d validated as %v, want ErrMalformedFrame naming waitMs", wait, err)
		}
	}
}

func TestALauncherStartNamingACredentialNamesAHostsFileUnderTheRolesGhDirectory(t *testing.T) {
	start := LauncherStart{ID: "start-1", Generation: 7, Argv: []string{"omp", "acp"}, Agent: agentOrder().Agent}
	named := LauncherGitHubCredential{HostsFile: "acme/hosts.yml", TokenDigest: strings.Repeat("ab", 32), WaitMs: 110_000}
	start.GitHubCredential = &named
	if err := start.Validate(); err != nil {
		t.Fatalf("a start naming the owner's hosts.yml %q was refused: %v", named.HostsFile, err)
	}
	for _, hostsFile := range []string{"", "/etc/gh/acme/hosts.yml", "../hosts.yml", "acme/../../hosts.yml", "acme/config.yml", "acme/hosts.yml/", "./acme/hosts.yml", "acme//hosts.yml"} {
		misplaced := named
		misplaced.HostsFile = hostsFile
		start.GitHubCredential = &misplaced
		if err := start.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "hostsFile") {
			t.Errorf("a start naming the hostsFile %q validated as %v, want ErrMalformedFrame naming hostsFile", hostsFile, err)
		}
	}
}

func TestEnrollmentFramesRoundTrip(t *testing.T) {
	request := AgentSecretsEnrollment{ID: "req-1", EnrollmentID: "enr-1"}
	if err := request.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (AgentSecretsEnrollment{ID: "req-1"}).Validate(); err == nil || !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("an enrollment frame with no enrollment id validated: %v", err)
	}
	for _, frame := range []Frame{request, AgentSecretsEnrollmentResult{ID: "req-1", OK: false, Error: "key dir is read-only"}} {
		line, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.FrameType() != frame.FrameType() || !reflect.DeepEqual(decoded, frame) {
			t.Fatalf("decoded %#v from %s, want %#v", decoded, line, frame)
		}
	}
}

func TestTokenFramesRoundTrip(t *testing.T) {
	request := AgentSecretsToken{ID: "req-1"}
	if err := request.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (AgentSecretsToken{}).Validate(); err == nil || !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("a token request with no id validated: %v", err)
	}
	for _, frame := range []Frame{
		request,
		AgentSecretsTokenResult{ID: "req-1", OK: true, PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.sig"},
		AgentSecretsTokenResult{ID: "req-1", OK: false, Error: "read the projected token /var/run/token: no such file"},
	} {
		line, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.FrameType() != frame.FrameType() || !reflect.DeepEqual(decoded, frame) {
			t.Fatalf("decoded %#v from %s, want %#v", decoded, line, frame)
		}
	}
}

const memoryGuardAckLine = `{"type":"launcher_hello_ack","memoryGuard":{"actPercent":85,"floorPercent":10,"waitSeconds":5,"intervalMilliseconds":100}}`

const memoryKillLine = `{"type":"launcher_memory_kill","guard":"3f2a9c1d5e7b8a60","sequence":1,"pid":4242,"executable":"python3",` +
	`"sizeBytes":1048576000,"readingBytes":3774873600,"counterBytes":4089446400,"limitBytes":4294967296,"at":"2026-11-14T03:00:00Z"}`

func memoryKill() LauncherMemoryKill {
	return LauncherMemoryKill{
		Guard: "3f2a9c1d5e7b8a60", Sequence: 1, PID: 4242, Executable: "python3",
		SizeBytes: 1000 << 20, ReadingBytes: 3600 << 20, CounterBytes: 3900 << 20, LimitBytes: 4 << 30,
		At: time.Date(2026, 11, 14, 3, 0, 0, 0, time.UTC),
	}
}

func TestMemoryGuardFramesRoundTripThroughTheWire(t *testing.T) {
	for _, tc := range []struct {
		frame Frame
		line  string
	}{
		{LauncherHelloAck{MemoryGuard: &LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}}, memoryGuardAckLine},
		{memoryKill(), memoryKillLine},
	} {
		t.Run(tc.frame.FrameType(), func(t *testing.T) {
			var wire bytes.Buffer
			if err := NewWriter(&wire).WriteFrame(tc.frame); err != nil {
				t.Fatal(err)
			}
			if wire.String() != tc.line+"\n" {
				t.Fatalf("the writer wrote %s, want %s", wire.String(), tc.line)
			}
			line, err := NewReader(&wire).ReadLine()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := Decode(line)
			if err != nil {
				t.Fatalf("Decode(%s): %v", line, err)
			}
			if !reflect.DeepEqual(decoded, tc.frame) {
				t.Fatalf("Decode(%s) = %#v, want %#v", line, decoded, tc.frame)
			}
			err = nil
			switch frame := decoded.(type) {
			case LauncherHelloAck:
				err = frame.MemoryGuard.Validate()
			case LauncherMemoryKill:
				err = frame.Validate()
			}
			if err != nil {
				t.Fatalf("the decoded frame does not validate: %v", err)
			}
		})
	}
}

func TestMemoryGuardSettingsValidateRefusesEachSideOfEachBound(t *testing.T) {
	defaults := LauncherMemoryGuard{
		ActPercent: MemoryGuardIssueActDefault, FloorPercent: MemoryGuardFloorDefault,
		WaitSeconds: MemoryGuardWaitDefault, IntervalMilliseconds: MemoryGuardIntervalDefault,
	}
	if err := defaults.Validate(); err != nil {
		t.Fatalf("the defaults are refused: %v", err)
	}
	controller := defaults
	controller.ActPercent, controller.WaitSeconds = MemoryGuardControllerActDefault, MemoryGuardControllerWaitDefault
	if err := controller.Validate(); err != nil {
		t.Fatalf("the controller pod's defaults are refused: %v", err)
	}
	for _, tc := range []struct {
		member string
		lo, hi int
		set    func(*LauncherMemoryGuard, int)
	}{
		{"actPercent", MemoryGuardActMin, MemoryGuardActMax, func(g *LauncherMemoryGuard, v int) { g.ActPercent = v }},
		{"floorPercent", MemoryGuardFloorMin, MemoryGuardFloorMax, func(g *LauncherMemoryGuard, v int) { g.FloorPercent = v }},
		{"waitSeconds", MemoryGuardWaitMin, MemoryGuardWaitMax, func(g *LauncherMemoryGuard, v int) { g.WaitSeconds = v }},
		{"intervalMilliseconds", MemoryGuardIntervalMin, MemoryGuardIntervalMax, func(g *LauncherMemoryGuard, v int) { g.IntervalMilliseconds = v }},
	} {
		t.Run(tc.member, func(t *testing.T) {
			for _, v := range []int{tc.lo, tc.hi} {
				g := defaults
				tc.set(&g, v)
				if err := g.Validate(); err != nil {
					t.Fatalf("%s %d is refused: %v", tc.member, v, err)
				}
			}
			for _, v := range []int{tc.lo - 1, tc.hi + 1} {
				g := defaults
				tc.set(&g, v)
				err := g.Validate()
				want := fmt.Sprintf("memoryGuard.%s is %d, not between %d and %d", tc.member, v, tc.lo, tc.hi)
				if !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), want) {
					t.Fatalf("%s %d: Validate = %v, want ErrMalformedFrame naming %q", tc.member, v, err, want)
				}
			}
		})
	}
}

func TestMemoryGuardKillValidateRefusesWhatTheDaemonCannotApply(t *testing.T) {
	atBound := memoryKill()
	atBound.Executable = strings.Repeat("c", MemoryKillExecutableBytes)
	if err := atBound.Validate(); err != nil {
		t.Fatalf("an executable of %d bytes is refused: %v", MemoryKillExecutableBytes, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*LauncherMemoryKill)
		want   string
	}{
		{"no guard", func(k *LauncherMemoryKill) { k.Guard = "" }, "carries no guard"},
		{"sequence 0", func(k *LauncherMemoryKill) { k.Sequence = 0 }, "sequence is 0"},
		{"pid 0", func(k *LauncherMemoryKill) { k.PID = 0 }, "pid is 0"},
		{"a negative pid", func(k *LauncherMemoryKill) { k.PID = -1 }, "pid is -1"},
		{"no limit", func(k *LauncherMemoryKill) { k.LimitBytes = 0 }, "carries no limitBytes"},
		{"an executable over its bound", func(k *LauncherMemoryKill) { k.Executable = strings.Repeat("c", MemoryKillExecutableBytes+1) }, "executable is 257 bytes, limit 256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memoryKill()
			tc.change(&k)
			err := k.Validate()
			if !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want ErrMalformedFrame naming %q", err, tc.want)
			}
		})
	}
}

func TestALauncherHelloAckWithoutSettingsIsTheOnlyAbsenceOfThem(t *testing.T) {
	decoded, err := Decode([]byte(`{"type":"launcher_hello_ack"}`))
	if err != nil {
		t.Fatalf("Decode the old empty ack: %v", err)
	}
	ack, ok := decoded.(LauncherHelloAck)
	if !ok {
		t.Fatalf("Decode the old empty ack = %#v, want a LauncherHelloAck", decoded)
	}
	if ack.VolumeTrim != nil {
		t.Fatalf("the old empty ack decoded VolumeTrim = %#v, want nil", ack.VolumeTrim)
	}
	decoded, err = Decode([]byte(`{"type":"launcher_hello_ack","volumeTrim":{}}`))
	if err != nil {
		t.Fatalf("Decode an ack carrying zeroed settings: %v", err)
	}
	ack, ok = decoded.(LauncherHelloAck)
	if !ok {
		t.Fatalf("Decode an ack carrying zeroed settings = %#v, want a LauncherHelloAck", decoded)
	}
	if ack.VolumeTrim == nil {
		t.Fatal("an ack carrying zeroed settings decoded VolumeTrim = nil, want settings a launcher can read")
	}
	if *ack.VolumeTrim != (LauncherVolumeTrim{}) {
		t.Fatalf("an ack carrying zeroed settings decoded VolumeTrim = %#v, want the zero settings it carried", *ack.VolumeTrim)
	}
}

func TestAVolumeReportWithNoSizesEncodesAnEmptyArray(t *testing.T) {
	line, err := json.Marshal(LauncherVolumeReport{Trimmer: "trim-9f3c", Episode: 1, RaisedBy: VolumeEpisodeFirst})
	if err != nil {
		t.Fatalf("Marshal a report with no sizes: %v", err)
	}
	if !bytes.Contains(line, []byte(`"sizes":[]`)) || bytes.Contains(line, []byte(`"sizes":null`)) {
		t.Fatalf("Marshal a report with no sizes = %s, want its sizes as an empty array", line)
	}
}

const (
	kernelKillLine = `{"type":"launcher_memory_kill","guard":"3f2a9c1d5e7b8a60","sequence":1,"pid":4242,"executable":"python3",` +
		`"sizeBytes":1048576000,"readingBytes":3774873600,"counterBytes":4089446400,"limitBytes":4294967296,"at":"2026-11-14T03:00:00Z","cause":"kernel"}`
	kernelProtectedKillLine = `{"type":"launcher_memory_kill","guard":"3f2a9c1d5e7b8a60","sequence":1,"pid":4242,"executable":"python3",` +
		`"sizeBytes":1048576000,"readingBytes":3774873600,"counterBytes":4089446400,"limitBytes":4294967296,"at":"2026-11-14T03:00:00Z","cause":"kernel-protected"}`
)

func TestMemoryKillAKernelKillRoundTripsThroughTheWireWithItsCause(t *testing.T) {
	for _, tc := range []struct {
		cause MemoryKillCause
		line  string
	}{
		{MemoryKillCauseKernel, kernelKillLine},
		{MemoryKillCauseKernelProtected, kernelProtectedKillLine},
	} {
		t.Run(string(tc.cause), func(t *testing.T) {
			kill := memoryKill()
			kill.Cause = tc.cause
			var wire bytes.Buffer
			if err := NewWriter(&wire).WriteFrame(kill); err != nil {
				t.Fatal(err)
			}
			if wire.String() != tc.line+"\n" {
				t.Fatalf("the writer wrote %s, want %s", wire.String(), tc.line)
			}
			line, err := NewReader(&wire).ReadLine()
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := Decode(line)
			if err != nil {
				t.Fatalf("Decode(%s): %v", line, err)
			}
			if !reflect.DeepEqual(decoded, kill) {
				t.Fatalf("Decode(%s) = %#v, want %#v", line, decoded, kill)
			}
			if err := decoded.(LauncherMemoryKill).Validate(); err != nil {
				t.Fatalf("the decoded kernel kill does not validate: %v", err)
			}
		})
	}
}

func TestMemoryKillAReportWithNoCauseIsTheGuardsOwn(t *testing.T) {
	decoded, err := Decode([]byte(memoryKillLine))
	if err != nil {
		t.Fatal(err)
	}
	kill, ok := decoded.(LauncherMemoryKill)
	if !ok || kill.Cause != MemoryKillCauseGuard {
		t.Fatalf("decoded %#v, want a launcher_memory_kill with no cause", decoded)
	}
	if err := kill.Validate(); err != nil {
		t.Fatalf("a report with no cause does not validate: %v", err)
	}
	line, err := json.Marshal(memoryKill())
	if err != nil {
		t.Fatal(err)
	}
	if string(line) != memoryKillLine {
		t.Fatalf("the guard's report encodes as %s, want %s", line, memoryKillLine)
	}
}

func TestMemoryKillValidateRefusesACauseItDoesNotKnow(t *testing.T) {
	for _, cause := range []MemoryKillCause{MemoryKillCauseGuard, MemoryKillCauseGuardAgent, MemoryKillCauseKernel, MemoryKillCauseKernelProtected} {
		k := memoryKill()
		k.Cause = cause
		if err := k.Validate(); err != nil {
			t.Fatalf("cause %q is refused: %v", cause, err)
		}
	}
	for _, cause := range []MemoryKillCause{"guard", "Kernel", " kernel", "oom", "protected", "kernel-Protected", "kernel-protected ",
		"agent", "Guard-agent", "guard-agent ", "guard_agent"} {
		t.Run(string(cause), func(t *testing.T) {
			k := memoryKill()
			k.Cause = cause
			err := k.Validate()
			want := fmt.Sprintf("launcher_memory_kill cause is %q, not \"guard-agent\", \"kernel\", \"kernel-protected\" or none", cause)
			if !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), want) {
				t.Fatalf("Validate = %v, want ErrMalformedFrame naming %q", err, want)
			}
		})
	}
}

const guardAgentKillLine = `{"type":"launcher_memory_kill","guard":"3f2a9c1d5e7b8a60","sequence":1,"pid":4242,"executable":"python3",` +
	`"sizeBytes":1048576000,"readingBytes":3774873600,"counterBytes":4089446400,"limitBytes":4294967296,"at":"2026-11-14T03:00:00Z","cause":"guard-agent"}`

func TestMemoryKillValidateTakesTheGuardAgentCause(t *testing.T) {
	kill := memoryKill()
	kill.Cause = MemoryKillCauseGuardAgent
	if err := kill.Validate(); err != nil {
		t.Fatalf("Validate of a guard-agent report = %v, want nil", err)
	}
	var wire bytes.Buffer
	if err := NewWriter(&wire).WriteFrame(kill); err != nil {
		t.Fatal(err)
	}
	if wire.String() != guardAgentKillLine+"\n" {
		t.Fatalf("the writer wrote %s, want %s", wire.String(), guardAgentKillLine)
	}
	line, err := NewReader(&wire).ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(line)
	if err != nil {
		t.Fatalf("Decode(%s): %v", line, err)
	}
	if !reflect.DeepEqual(decoded, kill) {
		t.Fatalf("Decode(%s) = %#v, want %#v", line, decoded, kill)
	}
	if err := decoded.(LauncherMemoryKill).Validate(); err != nil {
		t.Fatalf("the decoded guard-agent report does not validate: %v", err)
	}
}

func TestLauncherHelloAckCarriesAgentKillsAndAnAckWithoutItDecodes(t *testing.T) {
	settings := &LauncherMemoryGuard{ActPercent: 75, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}
	const withAgentKills = `{"type":"launcher_hello_ack","memoryGuard":{"actPercent":75,"floorPercent":10,"waitSeconds":5,"intervalMilliseconds":100},"kernelKills":true,"agentKills":true}`
	const without = `{"type":"launcher_hello_ack","memoryGuard":{"actPercent":75,"floorPercent":10,"waitSeconds":5,"intervalMilliseconds":100},"kernelKills":true}`
	for _, tc := range []struct {
		ack  LauncherHelloAck
		line string
	}{
		{LauncherHelloAck{MemoryGuard: settings, KernelKills: true, AgentKills: true}, withAgentKills},
		{LauncherHelloAck{MemoryGuard: settings, KernelKills: true}, without},
		{LauncherHelloAck{AgentKills: true}, `{"type":"launcher_hello_ack","agentKills":true}`},
		{LauncherHelloAck{}, `{"type":"launcher_hello_ack"}`},
	} {
		line, err := json.Marshal(tc.ack)
		if err != nil {
			t.Fatal(err)
		}
		if string(line) != tc.line {
			t.Fatalf("%+v encodes as %s, want %s", tc.ack, line, tc.line)
		}
		decoded, err := Decode([]byte(tc.line))
		if err != nil {
			t.Fatalf("Decode(%s): %v", tc.line, err)
		}
		if !reflect.DeepEqual(decoded, tc.ack) {
			t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.ack)
		}
	}
}

func TestLauncherHelloCarriesActsAfterGiveUpAndAHelloWithoutItDecodes(t *testing.T) {
	const opening = `{"type":"launcher_hello","token":"launcher-token","sandbox":"legion-legion-legion-208","role":"tester","podUid":"pod-1","launcherId":"launcher-1"`
	bare := LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "launcher-1"}
	earlier := bare
	earlier.ResumesBySession, earlier.ReadsWorkspace, earlier.CredentialWait = true, true, true
	this := earlier
	this.ActsAfterGiveUp = true
	for _, tc := range []struct {
		hello LauncherHello
		line  string
	}{
		{this, opening + `,"resumesBySession":true,"readsWorkspace":true,"credentialWait":true,"actsAfterGiveUp":true}`},
		{earlier, opening + `,"resumesBySession":true,"readsWorkspace":true,"credentialWait":true}`},
		{bare, opening + `}`},
	} {
		line, err := json.Marshal(tc.hello)
		if err != nil {
			t.Fatal(err)
		}
		if string(line) != tc.line {
			t.Fatalf("%+v encodes as %s, want %s", tc.hello, line, tc.line)
		}
		decoded, err := Decode([]byte(tc.line))
		if err != nil {
			t.Fatalf("Decode(%s): %v", tc.line, err)
		}
		if !reflect.DeepEqual(decoded, tc.hello) {
			t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.hello)
		}
	}
}

type olderLauncherHelloAck struct {
	MemoryGuard *LauncherMemoryGuard `json:"memoryGuard,omitempty"`
	VolumeTrim  *LauncherVolumeTrim  `json:"volumeTrim,omitempty"`
	KernelKills bool                 `json:"kernelKills,omitempty"`
}

func (olderLauncherHelloAck) FrameType() string { return TypeLauncherHelloAck }

func TestAnOlderLaunchersAckDecodesAnAckWithAgentKills(t *testing.T) {
	settings := &LauncherMemoryGuard{ActPercent: 75, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}
	trim := &LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60}
	line, err := json.Marshal(LauncherHelloAck{MemoryGuard: settings, VolumeTrim: trim, KernelKills: true, AgentKills: true})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(line, []byte(`"agentKills":true`)) {
		t.Fatalf("the acknowledgement encodes as %s, want it to carry agentKills", line)
	}
	decoded, err := decodeInto[olderLauncherHelloAck](line)
	if err != nil {
		t.Fatalf("an older launcher's decode of %s: %v", line, err)
	}
	if want := (olderLauncherHelloAck{MemoryGuard: settings, VolumeTrim: trim, KernelKills: true}); !reflect.DeepEqual(decoded, want) {
		t.Fatalf("an older launcher decodes %s as %#v, want %#v", line, decoded, want)
	}
}

func TestHelloAckKernelKillsDecodesFalseWithoutTheMemberAndTrueWithIt(t *testing.T) {
	settings := &LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}
	for _, tc := range []struct {
		line string
		want LauncherHelloAck
	}{
		{`{"type":"launcher_hello_ack"}`, LauncherHelloAck{}},
		{memoryGuardAckLine, LauncherHelloAck{MemoryGuard: settings}},
		{`{"type":"launcher_hello_ack","kernelKills":true}`, LauncherHelloAck{KernelKills: true}},
		{`{"type":"launcher_hello_ack","memoryGuard":{"actPercent":85,"floorPercent":10,"waitSeconds":5,"intervalMilliseconds":100},"kernelKills":true}`,
			LauncherHelloAck{MemoryGuard: settings, KernelKills: true}},
	} {
		decoded, err := Decode([]byte(tc.line))
		if err != nil {
			t.Fatalf("Decode(%s): %v", tc.line, err)
		}
		if !reflect.DeepEqual(decoded, tc.want) {
			t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.want)
		}
	}
}

func TestHelloAckEncodesKernelKillsOnlyWhenTrue(t *testing.T) {
	settings := &LauncherMemoryGuard{ActPercent: 85, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}
	for _, tc := range []struct {
		ack  LauncherHelloAck
		line string
	}{
		{LauncherHelloAck{}, `{"type":"launcher_hello_ack"}`},
		{LauncherHelloAck{MemoryGuard: settings}, memoryGuardAckLine},
		{LauncherHelloAck{KernelKills: true}, `{"type":"launcher_hello_ack","kernelKills":true}`},
		{LauncherHelloAck{MemoryGuard: settings, KernelKills: true},
			`{"type":"launcher_hello_ack","memoryGuard":{"actPercent":85,"floorPercent":10,"waitSeconds":5,"intervalMilliseconds":100},"kernelKills":true}`},
	} {
		line, err := json.Marshal(tc.ack)
		if err != nil {
			t.Fatal(err)
		}
		if string(line) != tc.line {
			t.Fatalf("%+v encodes as %s, want %s", tc.ack, line, tc.line)
		}
	}
}

func actorHello() LauncherHello {
	return LauncherHello{Token: "e30.e30.sig", Sandbox: "acme-7-kq2xv7ab", PodUID: "uid-7", LauncherID: "l7", Actor: true}
}

func actorAdopt() LauncherAdopt {
	return LauncherAdopt{
		ID: "a7", Issue: "ACME-7", Repo: "acme/widgets", DefaultBranch: "main", Workspace: "/legion/workspace",
		InitArgv: []string{"/opt/legion/bin/legion", "workspace-init", "provision"}, InitEnv: []string{"TMPDIR=/tmp"},
		Roles: map[string]LauncherAdoptRole{
			"architect":   {GH: map[string]string{"acme/hosts.yml": "h"}},
			"implementer": {GH: map[string]string{"acme/hosts.yml": "h"}},
		},
		Actor: true,
	}
}

func controllerActorAdopt() LauncherAdopt {
	return LauncherAdopt{
		ID: "c1", Issue: "ACME", Workspace: "/legion/controller",
		Roles: map[string]LauncherAdoptRole{"controller": {GH: map[string]string{"acme/hosts.yml": "h"}}},
		Actor: true,
	}
}

// The actor frames cross the wire as these exact lines, and each line decodes to its frame.
func TestTheActorFramesRoundTripTheirWireLines(t *testing.T) {
	t.Parallel()
	savedAt := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		line  string
		frame Frame
	}{
		{"actor hello", `{"type":"launcher_hello","token":"e30.e30.sig","sandbox":"acme-7-kq2xv7ab","role":"","podUid":"uid-7","launcherId":"l7","actor":true}`, actorHello()},
		{"hello ack of a daemon that takes actor frames", `{"type":"launcher_hello_ack","agentRuns":true,"actorFrames":true}`, LauncherHelloAck{AgentRuns: true, ActorFrames: true}},
		{"saved list", `{"type":"launcher_saved_list","id":"s1"}`, LauncherSavedList{ID: "s1"}},
		{
			"saved list result",
			`{"type":"launcher_saved_list_result","id":"s1","holds":[{"slot":"implementer","key":"0f4b","savedAt":"2026-12-31T03:00:00Z"}],"unread":["/legion/scratch/state/tester/agent/saved/x.json"],"error":"read slot reviewer: permission denied"}`,
			LauncherSavedListResult{
				ID: "s1", Holds: []LauncherSavedHold{{Slot: "implementer", Key: "0f4b", SavedAt: savedAt}},
				Unread: []string{"/legion/scratch/state/tester/agent/saved/x.json"}, Error: "read slot reviewer: permission denied",
			},
		},
		{"empty saved list result", `{"type":"launcher_saved_list_result","id":"s2"}`, LauncherSavedListResult{ID: "s2"}},
		{"drain", `{"type":"launcher_drain","reason":"sigterm","activeTurns":2}`, LauncherDrain{Reason: LauncherDrainSIGTERM, ActiveTurns: 2}},
		{"drain with no active turn", `{"type":"launcher_drain","reason":"sigterm","activeTurns":0}`, LauncherDrain{Reason: LauncherDrainSIGTERM}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := Decode([]byte(tc.line))
			if err != nil {
				t.Fatalf("Decode(%s): %v", tc.line, err)
			}
			if !reflect.DeepEqual(decoded, tc.frame) {
				t.Fatalf("Decode(%s) = %#v, want %#v", tc.line, decoded, tc.frame)
			}
			encoded, err := json.Marshal(tc.frame)
			if err != nil {
				t.Fatalf("Marshal(%#v): %v", tc.frame, err)
			}
			if string(encoded) != tc.line {
				t.Fatalf("Marshal(%#v) = %s, want %s", tc.frame, encoded, tc.line)
			}
		})
	}
	for _, frame := range []LauncherAdopt{actorAdopt(), controllerActorAdopt()} {
		line, err := json.Marshal(frame)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(line, []byte(`"actor":true`)) {
			t.Errorf("an actor's adoption encodes as %s, with no actor member", line)
		}
		decoded, err := Decode(line)
		if err != nil {
			t.Fatalf("Decode(%s): %v", line, err)
		}
		if !reflect.DeepEqual(decoded, frame) {
			t.Errorf("Decode(%s) = %#v, want %#v", line, decoded, frame)
		}
	}
	if line, err := json.Marshal(LauncherHelloAck{AgentRuns: true}); err != nil || bytes.Contains(line, []byte("actorFrames")) {
		t.Errorf("an ack with no actor frames encodes as %s (%v), want no actorFrames member", line, err)
	}
}

// An actor hello names no role and is not also a warm pod's; the controls are a valid actor hello
// and a role's hello that carries the actor token, each of which Validate takes.
func TestAnActorHelloNamingARoleOrAlsoPoolIsRefused(t *testing.T) {
	t.Parallel()
	roleWithActorToken := LauncherHello{Token: "e30.e30.sig", Sandbox: "acme-7-kq2xv7ab", Role: "architect", PodUID: "uid-7", LauncherID: "l8"}
	for _, hello := range []LauncherHello{actorHello(), roleWithActorToken} {
		if err := hello.Validate(); err != nil {
			t.Fatalf("control: %+v = %v", hello, err)
		}
	}
	for name, tc := range map[string]struct {
		edit func(*LauncherHello)
		want string
	}{
		"an actor hello naming a role": {func(h *LauncherHello) { h.Role = "architect" }, "names role"},
		"an actor hello also pool":     {func(h *LauncherHello) { h.Pool = true }, "both an actor's and a warm pod's"},
		"an actor hello with no token": {func(h *LauncherHello) { h.Token = "" }, "no token"},
		"an actor hello with no uid":   {func(h *LauncherHello) { h.PodUID = "" }, "no podUid"},
		"an actor hello with no name":  {func(h *LauncherHello) { h.Sandbox = "" }, "no sandbox"},
	} {
		hello := actorHello()
		tc.edit(&hello)
		if err := hello.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want a malformed frame naming %q", name, err, tc.want)
		}
	}
}

// An actor's adoption carries no launcher token and may carry no provision file, and only a
// controller actor's may name no repository; a pod's adoption keeps every rule it had. The controls
// are the issue actor's and the controller actor's adoptions, which Validate takes.
func TestAnActorsAdoptionValidatesByTheActorRules(t *testing.T) {
	t.Parallel()
	for _, adopt := range []LauncherAdopt{actorAdopt(), controllerActorAdopt()} {
		if err := adopt.Validate(); err != nil {
			t.Fatalf("control: %+v = %v", adopt, err)
		}
	}
	for name, tc := range map[string]struct {
		base func() LauncherAdopt
		edit func(*LauncherAdopt)
		want string
	}{
		"an actor role carrying a launcher token": {actorAdopt, func(f *LauncherAdopt) { f.Roles["tester"] = LauncherAdoptRole{LauncherToken: "l"} }, "carries a launcherToken"},
		"an issue actor with no repo":             {actorAdopt, func(f *LauncherAdopt) { f.Repo = "" }, "only a controller actor's adoption"},
		"an issue actor with no provision argv":   {actorAdopt, func(f *LauncherAdopt) { f.InitArgv = nil }, "initArgv"},
		"an issue actor with no default branch":   {actorAdopt, func(f *LauncherAdopt) { f.DefaultBranch = "" }, "defaultBranch"},
		"a controller actor with a second role":   {controllerActorAdopt, func(f *LauncherAdopt) { f.Roles["architect"] = LauncherAdoptRole{} }, "only a controller actor's adoption"},
		"a bare controller with a default branch": {controllerActorAdopt, func(f *LauncherAdopt) { f.DefaultBranch = "main" }, "still names a defaultBranch"},
		"a bare controller with a provision argv": {controllerActorAdopt, func(f *LauncherAdopt) { f.InitArgv = []string{"legion"} }, "still names a defaultBranch or an initArgv"},
		"an actor with a relative workspace":      {controllerActorAdopt, func(f *LauncherAdopt) { f.Workspace = "legion" }, "workspace"},
		"a pod's adoption with no provision file": {validAdopt, func(f *LauncherAdopt) { f.Provision = nil }, "no provision file"},
		"a pod's role with no launcher token":     {validAdopt, func(f *LauncherAdopt) { f.Roles["tester"] = LauncherAdoptRole{} }, "carries no launcherToken"},
		"a pod's controller with no repo": {validAdopt, func(f *LauncherAdopt) {
			f.Repo, f.Roles = "", map[string]LauncherAdoptRole{"controller": {LauncherToken: "l"}}
		}, "carries no repo"},
	} {
		f := tc.base()
		tc.edit(&f)
		if err := f.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want a malformed frame naming %q", name, err, tc.want)
		}
	}
}

// The saved list, its result and the drain refuse their malformed forms, each naming the member;
// the controls are the valid frames, which Validate takes.
func TestTheSavedListAndDrainFramesRefuseTheirMalformedForms(t *testing.T) {
	t.Parallel()
	savedAt := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	result := func() LauncherSavedListResult {
		return LauncherSavedListResult{ID: "s1", Holds: []LauncherSavedHold{{Slot: "implementer", Key: "0f4b", SavedAt: savedAt}}, Unread: []string{"/x.json"}}
	}
	for _, frame := range []interface{ Validate() error }{
		LauncherSavedList{ID: "s1"}, result(), LauncherSavedListResult{ID: "s2", Error: "read failed"},
		LauncherDrain{Reason: LauncherDrainSIGTERM}, LauncherDrain{Reason: "node-drain", ActiveTurns: 3},
	} {
		if err := frame.Validate(); err != nil {
			t.Fatalf("control: %+v = %v", frame, err)
		}
	}
	tooMany := result()
	tooMany.Holds = make([]LauncherSavedHold, MaxSavedListEntries+1)
	for i := range tooMany.Holds {
		tooMany.Holds[i] = LauncherSavedHold{Slot: "implementer", Key: fmt.Sprintf("k%d", i), SavedAt: savedAt}
	}
	tooManyUnread := result()
	tooManyUnread.Unread = make([]string, MaxSavedListEntries+1)
	for i := range tooManyUnread.Unread {
		tooManyUnread.Unread[i] = "/x.json"
	}
	edited := func(edit func(*LauncherSavedListResult)) LauncherSavedListResult {
		f := result()
		edit(&f)
		return f
	}
	for name, tc := range map[string]struct {
		frame interface{ Validate() error }
		want  string
	}{
		"a saved list with no id":         {LauncherSavedList{}, "no id"},
		"a result with no id":             {edited(func(f *LauncherSavedListResult) { f.ID = "" }), "no id"},
		"a hold of a hidden slot":         {edited(func(f *LauncherSavedListResult) { f.Holds[0].Slot = ".pool" }), "slot"},
		"a hold with no slot":             {edited(func(f *LauncherSavedListResult) { f.Holds[0].Slot = "" }), "slot"},
		"a hold whose key is a path":      {edited(func(f *LauncherSavedListResult) { f.Holds[0].Key = "../x" }), "key"},
		"a hold with no save time":        {edited(func(f *LauncherSavedListResult) { f.Holds[0].SavedAt = time.Time{} }), "savedAt"},
		"an unread entry naming nothing":  {edited(func(f *LauncherSavedListResult) { f.Unread = []string{""} }), "names no file"},
		"more holds than a result takes":  {tooMany, "limit"},
		"more unread than a result takes": {tooManyUnread, "limit"},
		"a drain with no reason":          {LauncherDrain{}, "reason"},
		"a drain reason in capitals":      {LauncherDrain{Reason: "SIGTERM"}, "reason"},
		"a drain reason of two words":     {LauncherDrain{Reason: "sig term"}, "reason"},
		"a drain with negative turns":     {LauncherDrain{Reason: LauncherDrainSIGTERM, ActiveTurns: -1}, "active turns"},
	} {
		if err := tc.frame.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want a malformed frame naming %q", name, err, tc.want)
		}
	}
}
