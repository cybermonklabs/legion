package imageprobe

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

func actorProbe() Probe {
	return Probe{
		Subject: "the probe in actor acme-7", Named: "the probe in actor acme-7", Image: "of actor template legion-worker",
		Contract: 7, RequireResumeInCWD: true,
		OverlaysSeen: "the probe runs with runtime.actors.env as every role of an actor does",
		OverlaysFix:  "add the file to the actor template's image",
	}
}

func okLine(contract int, capabilities, resumeInCWD string) string {
	return bootprobe.OKLine("/opt/omp/bin/omp", contract, bootprobe.SessionStorageSkipped, bootprobe.AgentModelsResolved, capabilities,
		bootprobe.ModelFallbackOn, "omp/x", bootprobe.OmpFlagTaken, resumeInCWD) + "\n"
}

func TestTheJudgePassesAnActorsCompatibleOutputAndReportsItsModelFallback(t *testing.T) {
	outcome, result := Judge(actorProbe(), Exit{}, Transcribe([]byte(okLine(7, bootprobe.CapabilitiesAll, bootprobe.OmpFlagTaken)), false, nil, 1<<20, "probe output"), nil)
	if !outcome.Passed || outcome.Refusal != nil || outcome.Detail != "" {
		t.Fatalf("Judge = %+v, want a pass", outcome)
	}
	if outcome.Report.ModelFallback != bootprobe.ModelFallbackOn || result.Contract != 7 {
		t.Fatalf("Judge reported %+v from %+v, want model-fallback on and contract 7", outcome.Report, result)
	}
}

func TestTheJudgeRefusesAnActorsIncompatibleOutputNamingTheRunAndTheReason(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output string
		want   string
	}{
		{"another contract", okLine(6, bootprobe.CapabilitiesAll, bootprobe.OmpFlagTaken), "worker image of actor template legion-worker failed its probe: the probe in actor acme-7 Succeeded but confirmed daemon API contract 6, this daemon requires 7"},
		{"a partial capability list", okLine(7, bootprobe.CapabilitiesBrowserSkipped, bootprobe.OmpFlagTaken), "the probe in actor acme-7 Succeeded without checking the whole capability list (its OK line's capabilities mark: browser-skipped"},
		{"no --resume-in-cwd", okLine(7, bootprobe.CapabilitiesAll, bootprobe.OmpFlagAbsent), "does not take --resume-in-cwd (omp-resume-in-cwd=absent"},
		{"no OK line", "probe-image: checking\n", "the probe in actor acme-7 Succeeded without printing " + bootprobe.OKPrefix},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, _ := Judge(actorProbe(), Exit{}, Transcribe([]byte(tc.output), false, nil, 1<<20, "probe output"), nil)
			if outcome.Passed || outcome.Refusal == nil {
				t.Fatalf("Judge = %+v, want a refusal", outcome)
			}
			if !strings.Contains(outcome.Refusal.Error(), tc.want) {
				t.Fatalf("Judge refused with %q, want it to hold %q", outcome.Refusal, tc.want)
			}
		})
	}
}

func TestAnOutputTheJudgeDidNotReadWholeHasNoVerdict(t *testing.T) {
	line := okLine(7, bootprobe.CapabilitiesAll, bootprobe.OmpFlagTaken)
	for _, tc := range []struct {
		name       string
		transcript Transcript
		want       string
	}{
		{"cut", Transcribe([]byte(line), true, nil, 512, "probe output"), "the probe in actor acme-7 has no verdict: probe output exceeds 512 bytes"},
		{"interrupted", Transcribe([]byte(line), false, errors.New("connection reset"), 512, "probe output"), "the probe in actor acme-7 has no verdict: probe output read interrupted: connection reset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, _ := Judge(actorProbe(), Exit{}, tc.transcript, nil)
			if outcome.Passed || outcome.Refusal != nil || !strings.HasPrefix(outcome.Detail, tc.want) {
				t.Fatalf("Judge = %+v, want no verdict with detail %q", outcome, tc.want)
			}
		})
	}
	failed, _ := Judge(actorProbe(), Exit{Failed: true, Code: bootprobe.NoVerdictExit, Ended: " (exit code 75)"}, Transcribe([]byte(bootprobe.NoVerdictLine([]string{"agent-models"})+"\n"), false, nil, 512, "probe output"), nil)
	if failed.Passed || failed.Refusal != nil || !strings.HasPrefix(failed.Detail, "the probe in actor acme-7 exited 75 with no verdict") {
		t.Fatalf("Judge of a no-verdict exit = %+v, want no verdict", failed)
	}
}
