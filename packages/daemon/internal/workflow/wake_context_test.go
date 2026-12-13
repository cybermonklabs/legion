package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

func TestOnlyOrdinaryReleaseExplanationsBecomeWakeContext(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic} {
		for _, legacy := range []bool{false, true} {
			for _, suffix := range []string{"", reviewround.Sentences("reviewed-head", 17)} {
				row := record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer,
					WakeKind: kind, WakeDetail: "target", Task: WakeTask(kind, "target", StoppedByRelease) + suffix}
				if legacy {
					row.WakeDetail = ""
				}
				if MessageWakeContext(row) == nil {
					t.Fatalf("ordinary %s release, legacy=%t, suffix=%q was not context", kind, legacy, suffix)
				}
				for _, change := range []func(*record.SuperviseRequest){
					func(s *record.SuperviseRequest) { s.Task = WakeTask(kind, "target", StoppedByPause) + suffix },
					func(s *record.SuperviseRequest) { s.Task = TakenOverWakeTask(kind, "target", s.Task) },
					func(s *record.SuperviseRequest) { s.RetroWake = true },
					func(s *record.SuperviseRequest) { s.RetroRun = 1 },
					func(s *record.SuperviseRequest) { s.Phase = phase.Reviewing; s.Entry = 17 },
					func(s *record.SuperviseRequest) { s.Task = "ordinary work" },
				} {
					protected := row
					protected.WakeContext = &record.WakeContext{EventID: "old-provenance"}
					change(&protected)
					if MessageWakeContext(protected) != nil {
						t.Fatalf("converted protected start: %+v", protected)
					}
				}
			}
		}
	}
}
