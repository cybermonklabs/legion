package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestAdmissionReadsCurrentExperimentPolicyForEachNewUnit(t *testing.T) {
	pool := migratedPool(t)
	admission, _ := quietDrawing(t, 3)
	cfg := config.Config{Project: testProject, Projects: map[string]config.Project{testProject: {
		Memory: config.Memory{Mode: config.ExperimentOn, ConfigFiles: []string{"/memory"}, InstructionsPath: "/memory.md"},
		Experiments: []config.Experiment{
			{Name: "unknown", Mode: config.ExperimentOn, Unit: config.ExperimentTree, OnVariant: "on", Variants: []config.Variant{{Name: "on", Weight: 1, ConfigFiles: []string{"/unknown"}}, {Name: "off", Weight: 1}}},
			{Name: "instructions", Mode: config.ExperimentOn, Unit: config.ExperimentTree, OnVariant: "on", Variants: []config.Variant{{Name: "on", Weight: 1, InstructionsPath: "/instructions.md"}, {Name: "off", Weight: 1}}},
		},
	}}}
	cfg.InitExperimentPolicy()
	cfg.RecordOverlaySharedStore(map[string]bool{"/memory": true})
	admission.UseExperiments(cfg.ExperimentsDeclared())
	private := true
	reads := 0
	admission.UseExperimentPolicy(func() []config.Experiment {
		reads++
		declared := cfg.ExperimentsDeclared()
		if private {
			return config.PrivateExperiments(declared)
		}
		return declared
	})
	seedWaiting(t, pool, "LEGION-1", "A")
	tick(t, pool, admission, "private")
	if got := memoryOf(t, pool, "LEGION-1"); got != drawnAs("", "on", &fixedNow) {
		t.Fatalf("private memory = %s", got)
	}
	if got := answerFor(t, pool, "LEGION-1", "unknown"); got != drawnAs("", "on", &fixedNow) {
		t.Fatalf("unknown overlay = %s", got)
	}
	if got := answerFor(t, pool, "LEGION-1", "instructions"); got != drawnAs("on", "on", &fixedNow) {
		t.Fatalf("instructions-only = %s", got)
	}
	before := reads
	private = false
	seedWaiting(t, pool, "LEGION-2", "B")
	tick(t, pool, admission, "public")
	if reads <= before {
		t.Fatal("admission retained the earlier policy snapshot")
	}
	if got := memoryOf(t, pool, "LEGION-2"); got != drawnAs("memory", "on", &fixedNow) {
		t.Fatalf("public memory = %s", got)
	}
	private = true
	cfg.RecordOverlaySharedStore(map[string]bool{"/unknown": false})
	seedWaiting(t, pool, "LEGION-3", "C")
	tick(t, pool, admission, "classified-private")
	if got := answerFor(t, pool, "LEGION-3", "unknown"); got != drawnAs("on", "on", &fixedNow) {
		t.Fatalf("new safe report = %s", got)
	}
	if got := memoryOf(t, pool, "LEGION-1"); got != drawnAs("", "on", &fixedNow) {
		t.Fatalf("later policy changed existing draw: %s", got)
	}
}
