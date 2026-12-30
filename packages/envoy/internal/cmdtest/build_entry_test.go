package cmdtest

import "testing"

//nolint:paralleltest // it sets environment variables and the package's directory of builds, both of the whole process.
func TestABuildIsFoundAgainUntilTheGoCommandsOwnSettingsChange(t *testing.T) {
	builds = t.TempDir()
	t.Cleanup(func() { builds = "" })
	command := Command{Name: "one", Dir: t.TempDir()}
	find := func() *builtBinary {
		t.Helper()
		_, _, binary, err := buildEntry(command)
		if err != nil {
			t.Fatal(err)
		}
		return binary
	}
	first := find()
	t.Setenv("DISPATCH_TEST_SLOT_HOLDER", "1")
	t.Setenv("ENVOY_LOG_LEVEL", "debug")
	t.Setenv("CMD_DISPATCH_TEST_RUNS_PROCESSES_AT_ONCE", "1")
	if find() != first {
		t.Error("a setting of Dispatch or Envoy, which no go command reads, made the program be built again")
	}
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "/overlay.json")
	overlaid := find()
	if overlaid == first {
		t.Error("a build with an overlay found the program built without it")
	}
	t.Setenv("GOFLAGS", "-tags=other")
	if find() == overlaid {
		t.Error("a build with other GOFLAGS found the program built before")
	}
}
