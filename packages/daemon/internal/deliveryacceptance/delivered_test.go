package deliveryacceptance

import (
	"bytes"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// startOrderRunBound is how long one Stage 3 issue-order run may take: the five cases' waits, the
// two architect turns of architect-start on real models, the rig's setup and its closing checks.
const startOrderRunBound = 3 * time.Hour

// TestDeliveredStartOrder is dispatch://INFRA-6597's delivered test of an issue's separate start
// and merge order (checks c-start-now and c-guidance-now of its verification). With
// LEGION_DELIVERY_ACCEPTANCE=1 it runs Stage 3's STAGE3_SCENARIO=issue-order once, over the cases
// its subtest pattern selects (SelectedCases, passed as STAGE3_ORDER_CASES), on sjawhar/legion-smoke
// in the project LEGSMOKE, and each subtest reads its case's checkpoint from that run. Without it,
// it skips before any external work. It fails, never skips, when the mode is not one it knows, when
// LEGION_DELIVERY_ORDER_MODE=explicit-order asks for the activated cases, which nothing can run
// yet, when a real input is missing, when the pattern selects no case, when the go test deadline
// is shorter than a run, and when a selected case's checkpoint never ran.
//
// LEGION_DELIVERY_EVIDENCE_DIR names where the run keeps its evidence (STAGE3_EVIDENCE_DIR); a new
// directory under the system's temporary directory, named in the log, when it is unset. Neither is
// removed: the evidence is what a reviewer reads.
func TestDeliveredStartOrder(t *testing.T) {
	if os.Getenv("LEGION_DELIVERY_ACCEPTANCE") != "1" {
		t.Skip("LEGION_DELIVERY_ACCEPTANCE is not 1: the delivered start-order run is opt-in (it drives real GitHub, model and message transports)")
	}
	mode, err := OrderMode(os.Getenv("LEGION_DELIVERY_ORDER_MODE"))
	if err != nil {
		t.Fatal(err)
	}
	if mode == ExplicitOrderMode {
		t.Fatal("BLOCKED: LEGION_DELIVERY_ORDER_MODE=explicit-order runs STAGE3_SCENARIO=issue-order-queue, which needs INFRA-6534's merge window evaluator (T5) and conflict worker (T4) and an approved queue test repository (dispatch://INFRA-6597/artifact/plan-md, t-proof-testbed and t-accept-order); none exists yet")
	}
	if missing := MissingConfiguration(os.Getenv); len(missing) > 0 {
		t.Fatalf("the delivered run needs %s (scripts/e2e/stage3-devbox-workflow.sh's header says what each is)", strings.Join(missing, ", "))
	}
	cases, err := SelectedCases(flag.Lookup("test.run").Value.String())
	if err != nil {
		t.Fatal(err)
	}
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < startOrderRunBound {
		t.Fatalf("the go test deadline is %s away, under a run's %s: pass -timeout %s", time.Until(deadline).Round(time.Second), startOrderRunBound, startOrderRunBound)
	}
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(root, "scripts", "e2e", "stage3-devbox-workflow.sh")
	if _, err := os.Stat(driver); err != nil {
		t.Fatalf("the Stage 3 driver: %v", err)
	}
	evidence := os.Getenv("LEGION_DELIVERY_EVIDENCE_DIR")
	if evidence == "" {
		if evidence, err = os.MkdirTemp("", "legion-delivered-start-order-"); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("cases %s; evidence kept at %s", strings.Join(cases, ", "), evidence)

	var output bytes.Buffer
	run := exec.Command("bash", driver)
	run.Dir = root
	run.Env = append(os.Environ(), "STAGE3_SCENARIO=issue-order", "STAGE3_ORDER_CASES="+strings.Join(cases, ","), "STAGE3_EVIDENCE_DIR="+evidence)
	run.Stdout = io.MultiWriter(&output, os.Stdout)
	run.Stderr = io.MultiWriter(&output, os.Stderr)
	runErr := run.Run()

	checkpoints := Checkpoints(output.Bytes())
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			checkpoint, ran := checkpoints["order-"+name]
			switch {
			case !ran:
				t.Fatalf("the run reached no order-%s checkpoint; its evidence is at %s", name, evidence)
			case !checkpoint.Passed && checkpoint.Failure == "":
				t.Fatalf("the run stopped inside order-%s; its evidence is at %s", name, evidence)
			case !checkpoint.Passed:
				t.Fatalf("order-%s failed: %s", name, checkpoint.Failure)
			}
		})
	}
	if runErr != nil {
		t.Fatalf("the Stage 3 issue-order run failed (%v); its evidence is at %s", runErr, evidence)
	}
}

// The mode is independent by default, takes its two names, and refuses any other value.
func TestOrderMode(t *testing.T) {
	for value, want := range map[string]string{"": IndependentMode, "independent": IndependentMode, "explicit-order": ExplicitOrderMode} {
		if got, err := OrderMode(value); err != nil || got != want {
			t.Errorf("OrderMode(%q) = %q, %v; want %q", value, got, err, want)
		}
	}
	if got, err := OrderMode("explicit"); err == nil {
		t.Errorf("OrderMode(%q) = %q, want a refusal", "explicit", got)
	}
}

// Each input a run cannot start without is named when it is unset, and nothing when all are set.
func TestMissingConfiguration(t *testing.T) {
	set := map[string]string{
		"LEGION_E2E_MODEL_ROUTE":            "gateway",
		"LEGION_E2E_MODEL_GATEWAY_URL":      "https://gateway.example/anthropic",
		"SMOKE_UPSTREAM_NATS":               "nats://hub.example.ts.net:4222",
		"LEGION_E2E_REVIEW_APP_KEY_COMMAND": "printf key",
	}
	if missing := MissingConfiguration(func(name string) string { return set[name] }); len(missing) != 0 {
		t.Fatalf("MissingConfiguration of a whole gateway setup = %v, want none", missing)
	}
	got := MissingConfiguration(func(name string) string {
		if name == "LEGION_E2E_MODEL_ROUTE" {
			return "key-file"
		}
		return ""
	})
	want := []string{"LEGION_E2E_ANTHROPIC_KEY_FILE", "SMOKE_UPSTREAM_NATS", "LEGION_E2E_REVIEW_APP_KEY_COMMAND"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MissingConfiguration under key-file with nothing else = %v, want %v", got, want)
	}
	if got := MissingConfiguration(func(string) string { return "" }); got[0] != "LEGION_E2E_MODEL_ROUTE" {
		t.Fatalf("MissingConfiguration of nothing = %v, want the route first", got)
	}
}

// The subtest element of the pattern selects cases as go test selects subtests: the check
// commands' patterns select their cases, a pattern with no subtest element selects them all, and
// one that names no case is refused rather than run as a run of nothing.
func TestSelectedCases(t *testing.T) {
	for _, row := range []struct {
		run  string
		want []string
	}{
		{"^TestDeliveredStartOrder$", StartOrderCases},
		{"", StartOrderCases},
		{"^TestDeliveredStartOrder$/^(listed-order|real-prerequisite|order-unavailable|stale-sequence)$",
			[]string{"listed-order", "real-prerequisite", "order-unavailable", "stale-sequence"}},
		{"^TestDeliveredStartOrder$/^architect-start$", []string{"architect-start"}},
		{"TestDeliveredStartOrder/order", []string{"listed-order", "order-unavailable"}},
	} {
		got, err := SelectedCases(row.run)
		if err != nil || !reflect.DeepEqual(got, row.want) {
			t.Errorf("SelectedCases(%q) = %v, %v; want %v", row.run, got, err, row.want)
		}
	}
	if got, err := SelectedCases("^TestDeliveredStartOrder$/^merge-order$"); err == nil {
		t.Errorf("SelectedCases of a pattern naming no case = %v, want a refusal", got)
	}
}

// A run's checkpoints are read from the driver's own lines: a pass, a failure with its reason, and
// one begun that the run stopped inside.
func TestCheckpoints(t *testing.T) {
	output := strings.Join([]string{
		"== setup",
		"   a note",
		"ok setup",
		"== order-listed-order",
		"ok order-listed-order",
		"== order-real-prerequisite",
		"FAIL order-real-prerequisite: LEGSMOKE-2 started while its blocker LEGSMOKE-1 is todo",
		"== order-architect-start",
	}, "\n")
	got := Checkpoints([]byte(output))
	want := map[string]Checkpoint{
		"setup":                   {Passed: true},
		"order-listed-order":      {Passed: true},
		"order-real-prerequisite": {Failure: "LEGSMOKE-2 started while its blocker LEGSMOKE-1 is todo"},
		"order-architect-start":   {},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Checkpoints = %#v, want %#v", got, want)
	}
}
