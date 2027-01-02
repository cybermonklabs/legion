package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func seedReleasedChild(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "child", Tree: "LEGION-208", Parent: new("LEGION-208"), Phase: phase.Admitted,
		Generation: 1, Status: "todo", Rank: "W", HandedOver: true})
}

func freeTheSlot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	done := issue(t, pool, "LEGION-300")
	done.Phase = phase.Done
	putIssue(t, pool, done)
}

func TestAResumeStartsEachReleasedChildOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 2)
	seedReleasedChild(t, pool)
	tick(t, pool, admission, "tick-1")
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.AwaitingPerson {
		t.Fatalf("phase = %s, want the root waiting", got)
	}
	freeTheSlot(t, pool)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	answerWait(t, pool, "LEGION-208", record.AnsweredByApproval, "version 3")
	tick(t, pool, admission, "tick-2")
	tick(t, pool, admission, "replay-admission")
	const child = "LEGION-209"
	if got := issue(t, pool, child); got.Status != "in_progress" || !holdsSlot(t, pool, child) {
		t.Fatalf("the released child after its root's resume = %+v, want it active in its own slot", got)
	}
	if starts := architectStartsOf(t, pool, child); len(starts) != 1 || starts[0].Tree != "LEGION-208" || starts[0].Generation != 1 {
		t.Fatalf("starts for the released child = %+v, want its own architect once in its original tree", starts)
	}
	if writes := writesOf(t, pool, child); len(writes) != 1 || writes[0].Status != "in_progress" || writes[0].ObservedStatus != "todo" {
		t.Fatalf("status writes for the released child = %+v, want one move from todo to in_progress", writes)
	}
}

func TestAnOpenGateAnswersAQuestionWaitWhateverOpenedIt(t *testing.T) {
	t.Parallel()
	approvedAt := fixedNow.Add(-time.Minute)
	for _, tc := range []struct {
		name   string
		policy config.DesignGate
		open   intake.Fact
		says   []string
	}{
		{"an approval recorded after the hand-back, which answers the wait", config.DesignGateRootIssues,
			intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 3,
				Mark: record.EventMark{Seq: 6, At: approvedAt}, Actor: alice},
			[]string{"was approved", workflow.DesignApprovedWake}},
		{"an approval recorded before the hand-back, applied after it", config.DesignGateRootIssues,
			intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 3,
				Mark: record.EventMark{Seq: 4, At: approvedAt}, Actor: alice},
			[]string{"Your wait on question ask-q of LEGION-208 ended with no answer", "call declare_wait with the legion tool",
				"Your primary document is approved", workflow.DesignApprovedWake}},
		{"a registration that reads an approval", config.DesignGateRootIssues,
			intake.GateRegistered{Issue: "LEGION-208", ArtifactID: "artifact-208", Version: 3, DispatchVersion: 3, ApprovedVersion: 3,
				ApprovedMark: record.EventMark{Seq: 4, At: approvedAt}, Since: record.EventMark{Seq: 6}},
			[]string{"Your wait on question ask-q of LEGION-208 ended with no answer", "call declare_wait with the legion tool",
				"Your primary document is approved", workflow.DesignApprovedWake}},
		{"a registration with the design gate off", config.DesignGateOff,
			intake.GateRegistered{Issue: "LEGION-208", ArtifactID: "artifact-208", Version: 3, DispatchVersion: 3, Since: record.EventMark{Seq: 6}},
			[]string{"Your wait on question ask-q of LEGION-208 ended with no answer", "call declare_wait with the legion tool",
				"The design gate is open at version 3", workflow.DesignApprovedWake}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedSlotted(t, pool, "LEGION-208", "U")
			seedWaiting(t, pool, "LEGION-300", "V")
			seedArchitectClaim(t, pool, "LEGION-208", true)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3})
			seedLegacyQuestionWait(t, pool, "LEGION-208", "ask-q", 5)
			admission := newAdmissionWithGate(t, 1, tc.policy, nil)
			freeTheSlot(t, pool)
			applyFact(t, pool, admission, "gate-opens", tc.open)

			root := issue(t, pool, "LEGION-208")
			if root.Phase != phase.Admitted || root.Awaiting != nil || root.Status != "in_progress" {
				t.Fatalf("root = %s, %s (awaiting %+v), want it active with its wait ended", root.Phase, root.Status, root.Awaiting)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow}})
			var resumes []record.SuperviseRequest
			for _, request := range superviseRequests(t, pool, "LEGION-208") {
				if request.Op == "start" && request.Role == claim.RoleArchitect {
					resumes = append(resumes, request)
				}
			}
			if len(resumes) != 1 {
				t.Fatalf("architect starts = %+v, want one resume", resumes)
			}
			task := startText(t, pool, "LEGION-208", tc.policy, resumes[0])
			for _, want := range tc.says {
				if !strings.Contains(task, want) {
					t.Errorf("resume %q does not say %q", task, want)
				}
			}
			if told := gateNotices(t, pool, "LEGION-208", "design-approved"); len(told) != 0 {
				t.Fatalf("design-approved notices = %+v, want the resume task alone to say it", told)
			}
		})
	}
}

func seedGateWait(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedSlotted(t, pool, "LEGION-208", "U")
	seedWaiting(t, pool, "LEGION-300", "V")
	seedArchitectClaim(t, pool, "LEGION-208", true)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3})
	root := issue(t, pool, "LEGION-208")
	root.Phase, root.Awaiting = phase.AwaitingPerson, &record.Awaiting{GateVersion: 3, Artifact: "artifact-208", Since: record.EventMark{Seq: 5}}
	putIssue(t, pool, root)
}

func architectResumes(t *testing.T, pool *pgxpool.Pool, policy config.DesignGate) []string {
	t.Helper()
	var tasks []string
	for _, request := range superviseRequests(t, pool, "LEGION-208") {
		if request.Op == "start" && request.Role == claim.RoleArchitect {
			tasks = append(tasks, startText(t, pool, "LEGION-208", policy, request))
		}
	}
	return tasks
}

func startText(t *testing.T, pool *pgxpool.Pool, key string, policy config.DesignGate, request record.SuperviseRequest) string {
	t.Helper()
	if request.Awaiting == nil {
		return request.Task
	}
	var task string
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		task, err = workflow.ResumeAwaitedRootTask(ctx, tx, record.NewStore(), key, *request.Awaiting, policy.Steps())
		return err
	}); err != nil {
		t.Fatalf("write the resume of %s from the record: %v", key, err)
	}
	return task
}

func TestARegistrationsChangesReadOnAWaitingRootIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, seq := range []int64{7, 0} {
		t.Run(map[int64]string{7: "sequenced read", 0: "unsequenced read"}[seq], func(t *testing.T) {
			pool, admission, _ := requestWaitingRoot(t)
			admission.HoldForCatchUp("LEGION-208")
			at := fixedNow.Add(-30 * time.Second)
			applyFact(t, pool, admission, "register", intake.GateRegistered{Issue: "LEGION-208", ArtifactID: "artifact-208", Version: 3, DispatchVersion: 3,
				ChangesRequestedVersion: 3, ChangesRequestedMark: record.EventMark{Seq: seq, At: at}, ChangesReason: "split it", Since: record.EventMark{Seq: 6}})
			root := issue(t, pool, "LEGION-208")
			if answered := root.Awaiting != nil && root.Awaiting.AnsweredAt != nil; answered != (seq > 0) {
				t.Fatalf("after the registration, awaiting = %+v; want it answered only by a sequenced read", root.Awaiting)
			}
			if told := gateNotices(t, pool, "LEGION-208", "design-changes-requested"); len(told) != 0 {
				t.Fatalf("after the registration, changes notices = %+v, want none for a waiting root", told)
			}
			applyFact(t, pool, admission, "live", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208",
				Kind: intake.DispatchArtifactChangesRequested, Version: 3, Reason: "split it", Mark: record.EventMark{Seq: 7, At: at}})
			admission.ReleaseCatchUp("LEGION-208")
			tick(t, pool, admission, "tick-2")
			named := 0
			resumes := architectResumes(t, pool, config.DesignGateRootIssues)
			for _, task := range resumes {
				named += strings.Count(task, "split it")
			}
			notices := gateNotices(t, pool, "LEGION-208", "design-changes-requested")
			if len(resumes) != 1 || named+len(notices) != 1 {
				t.Fatalf("resumes = %q, changes notices = %+v; want one resume and the request told once", resumes, notices)
			}
		})
	}
}

func TestAChangesRequestOnAnAnsweredWaitIsNamedByTheResume(t *testing.T) {
	t.Parallel()
	at := fixedNow.Add(-30 * time.Second)
	review := func(kind intake.DispatchArtifactKind, seq int64, reason string) intake.DispatchArtifact {
		fact := intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: kind, Version: 3, Reason: reason,
			Mark: record.EventMark{Seq: seq, At: at.Add(time.Duration(seq) * time.Second)}}
		if kind == intake.DispatchArtifactApproved {
			fact.Actor = alice
		}
		return fact
	}
	for _, tc := range []struct {
		name     string
		reviews  []intake.DispatchArtifact
		contains []string
		absent   []string
	}{
		{"a later approval superseded it",
			[]intake.DispatchArtifact{review(intake.DispatchArtifactChangesRequested, 8, "wait no"), review(intake.DispatchArtifactApproved, 9, "")},
			[]string{workflow.DesignApprovedWake}, []string{"revise"}},
		{"no approval followed it",
			[]intake.DispatchArtifact{review(intake.DispatchArtifactChangesRequested, 8, "wait no")},
			[]string{"wait no", "revise the primary document"}, []string{workflow.DesignApprovedWake}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, admission, _ := requestWaitingRoot(t)
			admission.HoldForCatchUp("LEGION-208")
			answerWait(t, pool, "LEGION-208", record.AnsweredByReply, "ask-approval")
			for i, fact := range tc.reviews {
				applyFact(t, pool, admission, fmt.Sprintf("review-%d", i), fact)
			}
			admission.ReleaseCatchUp("LEGION-208")
			tick(t, pool, admission, "tick-2")
			if told := gateNotices(t, pool, "LEGION-208", "design-changes-requested"); len(told) != 0 {
				t.Fatalf("changes notices = %+v, want the resume alone to name the request", told)
			}
			resumes := architectResumes(t, pool, config.DesignGateRootIssues)
			if len(resumes) != 1 {
				t.Fatalf("architect starts = %q, want one resume", resumes)
			}
			for _, want := range tc.contains {
				if !strings.Contains(resumes[0], want) {
					t.Errorf("resume %q does not say %q", resumes[0], want)
				}
			}
			for _, unwanted := range tc.absent {
				if strings.Contains(resumes[0], unwanted) {
					t.Errorf("resume %q says %q", resumes[0], unwanted)
				}
			}
		})
	}
}

func TestTheResumeUnderGateOffSaysNoPersonApproved(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedGateWait(t, pool)
	admission := newAdmissionWithGate(t, 1, config.DesignGateOff, nil)
	admission.HoldForCatchUp("LEGION-208")
	applyFact(t, pool, admission, "changes", intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208",
		Kind: intake.DispatchArtifactChangesRequested, Version: 3, Reason: "split it", Mark: record.EventMark{Seq: 7, At: fixedNow.Add(-time.Minute)}})
	applyFact(t, pool, admission, "register", intake.GateRegistered{Issue: "LEGION-208", ArtifactID: "artifact-208", Version: 3, DispatchVersion: 3, Since: record.EventMark{Seq: 8}})
	admission.ReleaseCatchUp("LEGION-208")
	tick(t, pool, admission, "tick-2")
	resumes := architectResumes(t, pool, config.DesignGateOff)
	if len(resumes) != 1 {
		t.Fatalf("architect starts = %q, want one resume", resumes)
	}
	for _, want := range []string{"revise the primary document", workflow.DesignApprovedWake} {
		if !strings.Contains(resumes[0], want) {
			t.Errorf("resume %q does not say %q", resumes[0], want)
		}
	}
	for _, unwanted := range []string{"approved the primary document", "is approved"} {
		if strings.Contains(resumes[0], unwanted) {
			t.Errorf("resume %q says %q under gates.design: off", resumes[0], unwanted)
		}
	}
}

func TestAGateWaitAnsweredByTheGateSwitchedOffResumesInThatPass(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 1, config.DesignGateOff, nil)
	putIssue(t, pool, record.Issue{
		Key: "LEGION-100", Tree: "LEGION-100", Project: testProject, Title: "root", Phase: phase.AwaitingPerson,
		Generation: 1, Status: "in_progress", Rank: "Z", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Awaiting: &record.Awaiting{GateVersion: 3, Artifact: "artifact-root", Since: record.EventMark{Seq: 5}},
	})
	seedLifecycle(t, pool, "LEGION-100")
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", ArtifactID: "artifact-root", LatestVersion: 3})
	seedWaiting(t, pool, "LEGION-NEXT", "A")
	tick(t, pool, admission, "tick-1")
	if got := issue(t, pool, "LEGION-100"); got.Phase != phase.Admitted || got.Awaiting != nil {
		t.Fatalf("root after one pass = %s (awaiting %+v), want it answered and resumed at admitted, its gate closed", got.Phase, got.Awaiting)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
	var resumes []string
	for _, request := range superviseRequests(t, pool, "LEGION-100") {
		if request.Op == "start" && request.Role == claim.RoleArchitect {
			resumes = append(resumes, startText(t, pool, "LEGION-100", config.DesignGateOff, request))
		}
	}
	if len(resumes) != 1 || !strings.Contains(resumes[0], "holds nothing at version 3") {
		t.Fatalf("architect starts = %q, want one resume saying the switched-off gate holds nothing at version 3", resumes)
	}
}

func TestAnAnsweredRootIsNotReportedAsBlocked(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 1)
	tick(t, pool, admission, "tick-1")
	answerWait(t, pool, "LEGION-208", record.AnsweredByReply, "ask-approval")
	seedMirror(t, pool, "LEGION-208", "in_progress", "LEGION-777")
	seedMirror(t, pool, "LEGION-777", "in_progress")
	inTx(t, pool, func(tx pgx.Tx) {
		read, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read what is blocked: %v", err)
		}
		if len(read.blocked) != 0 {
			t.Fatalf("blocked = %+v, want the answered root left out", read.blocked)
		}
	})
}
