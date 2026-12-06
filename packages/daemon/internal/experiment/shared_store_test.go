package experiment

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func sharedStoreExperiment() config.Experiment {
	return config.Experiment{Name: "stores", Mode: config.ExperimentRandom, Unit: config.ExperimentIssue, OnVariant: "shared", Variants: []config.Variant{
		{Name: "shared", Weight: 2, ConfigFiles: []string{"/shared"}, InstructionsPath: "/shared.md", SharedStore: config.SharedStorePresent, Plan: config.PlanGroupDefault},
		{Name: "safe", Weight: 3, ConfigFiles: []string{"/safe"}, SharedStore: config.SharedStoreSafe},
		{Name: "instructions", Weight: 5, InstructionsPath: "/instructions.md"},
	}}
}

func TestPrivateDrawKeepsOriginalBucketsWithoutRerandomizing(t *testing.T) {
	declared := sharedStoreExperiment()
	private := config.PrivateExperiments([]config.Experiment{declared})[0]
	for bucket := uint64(0); bucket < 10; bucket++ {
		reads := 0
		got, err := Draw(private, func(bound uint64) (uint64, error) {
			reads++
			if bound != 10 {
				t.Fatalf("bound = %d, want original total 10", bound)
			}
			return bucket, nil
		})
		want := "instructions"
		if bucket < 2 {
			want = ""
		} else if bucket < 5 {
			want = "safe"
		}
		if err != nil || got != want || reads != 1 {
			t.Fatalf("bucket %d = %q, %v (%d reads), want %q", bucket, got, err, reads, want)
		}
	}
	if declared.Variants[0].Excluded() {
		t.Fatal("private snapshot mutated public declaration")
	}
}

func TestPrivateSettledAndEntirelyExcludedDrawsReadNoRandomness(t *testing.T) {
	for _, mode := range []config.ExperimentMode{config.ExperimentOn, config.ExperimentRandom, config.ExperimentOff} {
		t.Run(string(mode), func(t *testing.T) {
			e := sharedStoreExperiment()
			e.Mode, e.Variants = mode, e.Variants[:1]
			e = config.PrivateExperiments([]config.Experiment{e})[0]
			got, err := Draw(e, func(uint64) (uint64, error) { t.Fatal("excluded draw read randomness"); return 0, nil })
			if got != "" || err != nil {
				t.Fatalf("Draw = %q, %v, want blank", got, err)
			}
		})
	}
}

type sharedStoreRows struct{ rows []record.Assignment }

func (s *sharedStoreRows) PutAssignments(_ context.Context, _ pgx.Tx, _ string, rows []record.Assignment) (int, error) {
	s.rows = rows
	return len(rows), nil
}

func TestExcludedDrawRecordsNoArmOrPlan(t *testing.T) {
	declared := sharedStoreExperiment()
	declared.Mode = config.ExperimentOn
	rows := &sharedStoreRows{}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := DrawAndRecord(t.Context(), nil, rows, "TEST-1", config.PrivateExperiments([]config.Experiment{declared}), config.ExperimentIssue, nil, at); err != nil {
		t.Fatal(err)
	}
	if len(rows.rows) != 1 || rows.rows[0].Variant != "" || rows.rows[0].Plan != "" || rows.rows[0].Mode != "on" || !rows.rows[0].DrawnAt.Equal(at) {
		t.Fatalf("excluded draw = %+v, want durable blank/no-plan at original mode/time", rows.rows)
	}
}

func TestPrivateLaunchExcludesPreClosingSharedAndUnknownArms(t *testing.T) {
	for _, state := range []config.SharedStoreState{config.SharedStorePresent, config.SharedStoreUnknown} {
		declared := []config.Experiment{sharedStoreExperiment()}
		declared[0].Variants[0].SharedStore = state
		recorded := map[string][]record.Assignment{"TEST-1": {{Experiment: "stores", Variant: "shared"}}}
		public := ForLaunch(declared, "/state")
		if got := public.Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer); len(got.Variants) != 1 || len(got.Instructions) != 1 {
			t.Fatalf("public arms = %+v", got)
		}
		private := public.WithDeclarations(config.PrivateExperiments(declared))
		if !reflect.DeepEqual(private.Keys("TEST-1", "TEST-2"), public.Keys("TEST-1", "TEST-2")) {
			t.Fatal("a classification snapshot changed the boot declaration's record keys")
		}
		if got := private.Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer); len(got.Variants) != 0 || len(got.Instructions) != 0 {
			t.Fatalf("private arms = %+v", got)
		}
		for _, name := range []string{"safe", "instructions"} {
			recorded["TEST-1"][0].Variant = name
			got := private.Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer)
			if len(got.Variants) != 1 || got.Variants[0].Name != name {
				t.Fatalf("private %s = %+v", name, got)
			}
			if name == "instructions" && !reflect.DeepEqual(got.Instructions, []string{"/state/experiments/stores/instructions.md"}) {
				t.Fatalf("instructions-only = %+v", got)
			}
		}
		// The recorded pre-closing assignment, not a new draw, returns on public.
		recorded["TEST-1"][0].Variant = "shared"
		if got := public.Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer); len(got.Variants) != 1 {
			t.Fatalf("restored public = %+v", got)
		}
	}
}

func TestPrivateLaunchExcludesMemoryBlockArmAsAWhole(t *testing.T) {
	cfg := config.Config{Project: "TEST", Projects: map[string]config.Project{"TEST": {Memory: config.Memory{ConfigFiles: []string{"/memory"}, InstructionsPath: "/memory.md"}}}}
	cfg.InitExperimentPolicy()
	cfg.RecordOverlaySharedStore(map[string]bool{"/memory": true})
	declared := cfg.ExperimentsDeclared()
	recorded := map[string][]record.Assignment{"TEST-1": {{Experiment: "memory", Variant: "memory"}}}
	if got := ForLaunch(config.PrivateExperiments(declared), "/state").Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer); len(got.Variants) != 0 || len(got.Instructions) != 0 {
		t.Fatalf("private memory = %+v", got)
	}
	if got := ForLaunch(declared, "/state").Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer); len(got.Variants) != 1 || !reflect.DeepEqual(got.Instructions, []string{"/state/memory-instructions.md"}) {
		t.Fatalf("public memory = %+v", got)
	}
}

func TestLaunchCarriesPrivacyMetadataForFinalPlacementEnforcement(t *testing.T) {
	declared := []config.Experiment{sharedStoreExperiment()}
	for _, tc := range []struct {
		variant string
		want    []runtime.VariantPrivacy
	}{
		{"shared", []runtime.VariantPrivacy{{Experiment: "stores", Name: "shared", InstructionsPath: "/state/experiments/stores/shared.md", Safe: false}}},
		{"safe", []runtime.VariantPrivacy{{Experiment: "stores", Name: "safe", Safe: true}}},
		{"instructions", nil},
	} {
		recorded := map[string][]record.Assignment{"TEST-1": {{Experiment: "stores", Variant: tc.variant}}}
		arms := ForLaunch(declared, "/state").Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer)
		if !reflect.DeepEqual(arms.Privacy, tc.want) {
			t.Fatalf("%s privacy = %+v, want %+v", tc.variant, arms.Privacy, tc.want)
		}
	}
	declared[0].Variants[0].SharedStore = config.SharedStoreUnknown
	recorded := map[string][]record.Assignment{"TEST-1": {{Experiment: "stores", Variant: "shared"}}}
	arms := ForLaunch(declared, "/state").Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer)
	if len(arms.Privacy) != 1 || arms.Privacy[0].Safe {
		t.Fatalf("unknown file-bearing arm advertised as safe: %+v", arms.Privacy)
	}
	arms = ForLaunch(config.PrivateExperiments(declared), "/state").Arms(recorded, "TEST-1", "TEST-1", claim.RoleImplementer)
	if len(arms.Privacy) != 0 {
		t.Fatalf("excluded arm retained privacy metadata: %+v", arms.Privacy)
	}
}
