//go:build leancopy && cgo

package leancopy_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"
)

var secondRunProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.SecondRun", "AgentSession.noSecondRun")
var checkpointProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Checkpoint", "AgentSession.checkpointKeepsPairs")
var cancelProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Cancel", "AgentSession.cancelKillsRunning")
var turnEndProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.TurnEnd", "AgentSession.endsTurnAfterAllResults")
var limitProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Limit", "AgentSession.limitKillsRunning")
var accountingProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Accounting", "AgentSession.noLostInput")
var stopCompletionProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.StopCompletion", "AgentSession.stopAfterWork")
var stoppingProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Stopping",
	"AgentSession.noWorkWhileStopping", "AgentSession.noCompactWhileStopping")

var refusalProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Refusal", "AgentSession.refusedStopRetries")
var invariantProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Invariant", "AgentSession.stopInv")
var evidenceProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Evidence", "AgentSession.noStaleEvidence")
var inputProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Input", "AgentSession.inputStartsIdleSession")
var leaseProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Lease", "AgentSession.noEffectAfterLeaseLost")
var acknowledgementProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Acknowledgement", "AgentSession.ackAfterCommit")
var fencingProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Fencing", "AgentSession.noStaleWrite")
var continuationProof = leanlink.NewTheorems("../lean", "Cores.AgentSession.Proofs.Continuation", "AgentSession.continuesAfterStop")

func TestLean_noSecondRun(t *testing.T) { secondRunProof.Check(t, "AgentSession.noSecondRun") }
func TestLean_noEffectAfterLeaseLost(t *testing.T) {
	leaseProof.Check(t, "AgentSession.noEffectAfterLeaseLost")
}
func TestLean_checkpointKeepsPairs(t *testing.T) {
	checkpointProof.Check(t, "AgentSession.checkpointKeepsPairs")
}
func TestLean_cancelKillsRunning(t *testing.T) {
	cancelProof.Check(t, "AgentSession.cancelKillsRunning")
}
func TestLean_ackAfterCommit(t *testing.T) {
	acknowledgementProof.Check(t, "AgentSession.ackAfterCommit")
}
func TestLean_noStaleWrite(t *testing.T) { fencingProof.Check(t, "AgentSession.noStaleWrite") }
func TestLean_endsTurnAfterAllResults(t *testing.T) {
	turnEndProof.Check(t, "AgentSession.endsTurnAfterAllResults")
}
func TestLean_limitKillsRunning(t *testing.T) { limitProof.Check(t, "AgentSession.limitKillsRunning") }
func TestLean_noLostInput(t *testing.T)       { accountingProof.Check(t, "AgentSession.noLostInput") }

func TestLean_stopInv(t *testing.T)       { invariantProof.Check(t, "AgentSession.stopInv") }
func TestLean_stopAfterWork(t *testing.T) { stopCompletionProof.Check(t, "AgentSession.stopAfterWork") }
func TestLean_refusedStopRetries(t *testing.T) {
	refusalProof.Check(t, "AgentSession.refusedStopRetries")
}
func TestLean_noStaleEvidence(t *testing.T) { evidenceProof.Check(t, "AgentSession.noStaleEvidence") }
func TestLean_noWorkWhileStopping(t *testing.T) {
	stoppingProof.Check(t, "AgentSession.noWorkWhileStopping")
}
func TestLean_noCompactWhileStopping(t *testing.T) {
	stoppingProof.Check(t, "AgentSession.noCompactWhileStopping")
}
func TestLean_inputStartsIdleSession(t *testing.T) {
	inputProof.Check(t, "AgentSession.inputStartsIdleSession")
}
func TestLean_continuesAfterStop(t *testing.T) {
	continuationProof.Check(t, "AgentSession.continuesAfterStop")
}

func TestAxiomOutputRequiresEachTheorem(t *testing.T) {
	const first = "AgentSession.stopInv"
	const second = "AgentSession.stopAfterWork"
	for _, tc := range []struct {
		name    string
		output  string
		missing bool
	}{
		{"both listed", "'AgentSession.stopInv' does not depend on any axioms\n'AgentSession.stopAfterWork' does not depend on any axioms\n", false},
		{"axiom-output-dropped", "'AgentSession.stopInv' does not depend on any axioms\n'AgentSession.stopInv' does not depend on any axioms\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "lean"), []byte("#!/bin/sh\nprintf '%b' "+strconv.Quote(tc.output)+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "Fixture.lean"), []byte("-- fixture\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			lib := filepath.Join(dir, ".lake", "build", "lib", "lean")
			if err := os.MkdirAll(lib, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lib, "Fixture.olean"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("LEGION_LEAN_BUILT", dir)
			th := leanlink.NewTheorems(dir, "Fixture", first, second)
			if err := th.Verify(context.Background(), first); err != nil {
				t.Fatalf("first theorem: %v", err)
			}
			err := th.Verify(context.Background(), second)
			if tc.missing {
				if err == nil || !strings.Contains(err.Error(), second) {
					t.Fatalf("missing theorem: got %v, want a refusal naming %s", err, second)
				}
			} else if err != nil {
				t.Fatalf("second theorem: %v", err)
			}
		})
	}
}

var wire = leanlink.NewTheorems("../lean", "Cores.AgentSession.Wire",
	"AgentSession.state_get_put", "AgentSession.event_get_put", "AgentSession.effect_get_put")

func TestLean_state_get_put(t *testing.T)  { wire.Check(t, "AgentSession.state_get_put") }
func TestLean_event_get_put(t *testing.T)  { wire.Check(t, "AgentSession.event_get_put") }
func TestLean_effect_get_put(t *testing.T) { wire.Check(t, "AgentSession.effect_get_put") }

var codec = leanlink.NewTheorems("../lean", "Cores.AgentSessionCodec",
	"Codec.decode_encode", "Codec.getCount_putCount", "Codec.getU64_putU64", "Codec.getList_put",
	"Codec.int64_get_put", "Codec.bool_get_put", "Codec.string_get_put", "Codec.list_get_put")

func TestLean_decode_encode(t *testing.T)     { codec.Check(t, "Codec.decode_encode") }
func TestLean_getCount_putCount(t *testing.T) { codec.Check(t, "Codec.getCount_putCount") }
func TestLean_getU64_putU64(t *testing.T)     { codec.Check(t, "Codec.getU64_putU64") }
func TestLean_getList_put(t *testing.T)       { codec.Check(t, "Codec.getList_put") }
func TestLean_int64_get_put(t *testing.T)     { codec.Check(t, "Codec.int64_get_put") }
func TestLean_bool_get_put(t *testing.T)      { codec.Check(t, "Codec.bool_get_put") }
func TestLean_string_get_put(t *testing.T)    { codec.Check(t, "Codec.string_get_put") }
func TestLean_list_get_put(t *testing.T)      { codec.Check(t, "Codec.list_get_put") }

func fault(module, broken string) *leanlink.Theorems {
	prefix := "AgentSession.Faults." + module + "."
	return leanlink.NewTheorems("../lean", "Cores.AgentSession.Faults."+module, prefix+broken, prefix+"valid")
}

var (
	noLeaseCheck        = fault("NoLeaseCheck", "breaks_noEffectAfterLeaseLost")
	acceptIgnoresExpiry = fault("AcceptIgnoresExpiry", "breaks_noStaleWrite")
	runInDoubt          = fault("RunInDoubt", "breaks_noSecondRun")
	compactSplits       = fault("CompactSplits", "breaks_checkpointKeepsPairs")
	cancelKillsNothing  = fault("CancelKillsNothing", "breaks_cancelKillsRunning")
	ackNextSeq          = fault("AckNextSeq", "breaks_ackAfterCommit")
	openedAtPlanned     = fault("OpenedAtPlanned", "breaks_checkpointKeepsPairs")
	endsTurnIgnored     = fault("EndsTurnIgnored", "breaks_endsTurnAfterAllResults")
	endsTurnEarly       = fault("EndsTurnEarly", "breaks_endsTurnAfterAllResults")
	modelCallAfterEnd   = fault("ModelCallAfterEnd", "breaks_endsTurnAfterAllResults")
	limitKillsNothing   = fault("LimitKillsNothing", "breaks_limitKillsRunning")
	compactFailedAtOnce = fault("CompactFailedEndsAtOnce", "breaks_limitKillsRunning")
	listsUnseenInput    = fault("ListsUnseenInput", "breaks_noLostInput")
	cancelNeedsCancel   = fault("CancelAppliedNeedsCancel", "breaks_limitKillsRunning")
)

func TestLean_Faults_NoLeaseCheck_breaks(t *testing.T) {
	noLeaseCheck.Check(t, "AgentSession.Faults.NoLeaseCheck.breaks_noEffectAfterLeaseLost")
}
func TestLean_Faults_NoLeaseCheck_valid(t *testing.T) {
	noLeaseCheck.Check(t, "AgentSession.Faults.NoLeaseCheck.valid")
}
func TestLean_Faults_AcceptIgnoresExpiry_breaks(t *testing.T) {
	acceptIgnoresExpiry.Check(t, "AgentSession.Faults.AcceptIgnoresExpiry.breaks_noStaleWrite")
}
func TestLean_Faults_AcceptIgnoresExpiry_valid(t *testing.T) {
	acceptIgnoresExpiry.Check(t, "AgentSession.Faults.AcceptIgnoresExpiry.valid")
}
func TestLean_Faults_RunInDoubt_breaks(t *testing.T) {
	runInDoubt.Check(t, "AgentSession.Faults.RunInDoubt.breaks_noSecondRun")
}
func TestLean_Faults_RunInDoubt_valid(t *testing.T) {
	runInDoubt.Check(t, "AgentSession.Faults.RunInDoubt.valid")
}
func TestLean_Faults_CompactSplits_breaks(t *testing.T) {
	compactSplits.Check(t, "AgentSession.Faults.CompactSplits.breaks_checkpointKeepsPairs")
}
func TestLean_Faults_CompactSplits_valid(t *testing.T) {
	compactSplits.Check(t, "AgentSession.Faults.CompactSplits.valid")
}
func TestLean_Faults_CancelKillsNothing_breaks(t *testing.T) {
	cancelKillsNothing.Check(t, "AgentSession.Faults.CancelKillsNothing.breaks_cancelKillsRunning")
}
func TestLean_Faults_CancelKillsNothing_valid(t *testing.T) {
	cancelKillsNothing.Check(t, "AgentSession.Faults.CancelKillsNothing.valid")
}
func TestLean_Faults_AckNextSeq_breaks(t *testing.T) {
	ackNextSeq.Check(t, "AgentSession.Faults.AckNextSeq.breaks_ackAfterCommit")
}
func TestLean_Faults_AckNextSeq_valid(t *testing.T) {
	ackNextSeq.Check(t, "AgentSession.Faults.AckNextSeq.valid")
}
func TestLean_Faults_OpenedAtPlanned_breaks(t *testing.T) {
	openedAtPlanned.Check(t, "AgentSession.Faults.OpenedAtPlanned.breaks_checkpointKeepsPairs")
}
func TestLean_Faults_OpenedAtPlanned_valid(t *testing.T) {
	openedAtPlanned.Check(t, "AgentSession.Faults.OpenedAtPlanned.valid")
}
func TestLean_Faults_EndsTurnIgnored_breaks(t *testing.T) {
	endsTurnIgnored.Check(t, "AgentSession.Faults.EndsTurnIgnored.breaks_endsTurnAfterAllResults")
}
func TestLean_Faults_EndsTurnIgnored_valid(t *testing.T) {
	endsTurnIgnored.Check(t, "AgentSession.Faults.EndsTurnIgnored.valid")
}
func TestLean_Faults_EndsTurnEarly_breaks(t *testing.T) {
	endsTurnEarly.Check(t, "AgentSession.Faults.EndsTurnEarly.breaks_endsTurnAfterAllResults")
}
func TestLean_Faults_EndsTurnEarly_valid(t *testing.T) {
	endsTurnEarly.Check(t, "AgentSession.Faults.EndsTurnEarly.valid")
}
func TestLean_Faults_ModelCallAfterEnd_breaks(t *testing.T) {
	modelCallAfterEnd.Check(t, "AgentSession.Faults.ModelCallAfterEnd.breaks_endsTurnAfterAllResults")
}
func TestLean_Faults_ModelCallAfterEnd_valid(t *testing.T) {
	modelCallAfterEnd.Check(t, "AgentSession.Faults.ModelCallAfterEnd.valid")
}
func TestLean_Faults_LimitKillsNothing_breaks(t *testing.T) {
	limitKillsNothing.Check(t, "AgentSession.Faults.LimitKillsNothing.breaks_limitKillsRunning")
}
func TestLean_Faults_LimitKillsNothing_valid(t *testing.T) {
	limitKillsNothing.Check(t, "AgentSession.Faults.LimitKillsNothing.valid")
}
func TestLean_Faults_CompactFailedEndsAtOnce_breaks(t *testing.T) {
	compactFailedAtOnce.Check(t, "AgentSession.Faults.CompactFailedEndsAtOnce.breaks_limitKillsRunning")
}
func TestLean_Faults_CompactFailedEndsAtOnce_valid(t *testing.T) {
	compactFailedAtOnce.Check(t, "AgentSession.Faults.CompactFailedEndsAtOnce.valid")
}
func TestLean_Faults_ListsUnseenInput_breaks(t *testing.T) {
	listsUnseenInput.Check(t, "AgentSession.Faults.ListsUnseenInput.breaks_noLostInput")
}
func TestLean_Faults_ListsUnseenInput_valid(t *testing.T) {
	listsUnseenInput.Check(t, "AgentSession.Faults.ListsUnseenInput.valid")
}
func TestLean_Faults_CancelAppliedNeedsCancel_breaks(t *testing.T) {
	cancelNeedsCancel.Check(t, "AgentSession.Faults.CancelAppliedNeedsCancel.breaks_limitKillsRunning")
}
func TestLean_Faults_CancelAppliedNeedsCancel_valid(t *testing.T) {
	cancelNeedsCancel.Check(t, "AgentSession.Faults.CancelAppliedNeedsCancel.valid")
}
