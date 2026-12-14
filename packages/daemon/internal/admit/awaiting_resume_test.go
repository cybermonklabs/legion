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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// waitingRoot seeds LEGION-208 waiting on its question ask-q from hand-back seq 5, artifact-208
// its primary document with no version a person approved, holding the row it keeps through that
// wait, with LEGION-300 waiting in line behind it.
func waitingRoot(t *testing.T) (*pgxpool.Pool, *Admission) {
	t.Helper()
	pool := migratedPool(t)
	seedSlotted(t, pool, "LEGION-208", "U")
	seedWaiting(t, pool, "LEGION-300", "V")
	seedArchitectClaim(t, pool, "LEGION-208", true)
	seedHandBack(t, pool, "LEGION-208", "ask-q", 5)
	seedApproval(t, pool, record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208"})
	admission := newAdmission(t, 1, nil)
	tick(t, pool, admission, "tick-1")
	if got := issue(t, pool, "LEGION-208").Phase; got != phase.AwaitingPerson {
		t.Fatalf("phase = %s, want the root waiting on its question", got)
	}
	return pool, admission
}

// architectResumes returns the tasks of every architect start queued for LEGION-208, each as it
// reads now (startText).
func architectResumes(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var tasks []string
	for _, request := range superviseRequests(t, pool, "LEGION-208") {
		if request.Op == "start" && request.Role == claim.RoleArchitect {
			tasks = append(tasks, startText(t, pool, "LEGION-208", request))
		}
	}
	return tasks
}

// startText is the text an architect start of key delivers: a resume carries the wait it answers
// and no text (record.SuperviseRequest.Awaiting), and is written from the record at its send, as
// the daemon's rootTask writes it (workflow.ResumeAwaitedRootTask), so it is written here from the
// record as it stands when the test reads it; any other start carries its own text.
func startText(t *testing.T, pool *pgxpool.Pool, key string, request record.SuperviseRequest) string {
	t.Helper()
	if request.Awaiting == nil {
		return request.Task
	}
	var task string
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		task, err = workflow.ResumeAwaitedRootTask(ctx, tx, record.NewStore(), key, *request.Awaiting)
		return err
	}); err != nil {
		t.Fatalf("write the resume of %s from the record: %v", key, err)
	}
	return task
}

// A changes request a person makes on a waiting root after something else answered its wait is
// named by the resume, never by a notice held beside it: when a later approval superseded it, the
// resume's design-approved wake is the newest word and nothing asks for a revision; when none did,
// the resume asks for the revision. (Round 3, adversarial P3-1.)
//
// The wait is answered by a person's answer to the architect's question ask-q, not by an
// approval of the spec. A root the daemon started keeps its row through its wait, so the pass
// that reads an answer resumes it there and then and every later review would land on a
// running root. The window this case needs — answered, not yet resumed — is held open by the
// boot catch-up's hold, which is the one thing that stops a pass promoting a root it could.
func TestAChangesRequestOnAnAnsweredWaitIsNamedByTheResume(t *testing.T) {
	t.Parallel()
	at := fixedNow.Add(-30 * time.Second)
	review := func(kind intake.DispatchArtifactKind, seq int64, reason string) intake.DispatchArtifact {
		fact := intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: kind, Version: 3, Reason: reason,
			Mark: record.EventMark{Seq: seq, At: at.Add(time.Duration(seq) * time.Second)}}
		if kind == intake.DispatchArtifactApproved {
			// Only a person's approval answers.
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
			pool, admission := waitingRoot(t)
			admission.HoldForCatchUp("LEGION-208")
			answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
			for i, fact := range tc.reviews {
				applyFact(t, pool, admission, fmt.Sprintf("review-%d", i), fact)
			}
			admission.ReleaseCatchUp("LEGION-208")
			tick(t, pool, admission, "tick-2")
			if told := issueNotices(t, pool, "LEGION-208", "design-changes-requested"); len(told) != 0 {
				t.Fatalf("changes notices = %+v, want the resume alone to name the request", told)
			}
			resumes := architectResumes(t, pool)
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

// An answered root is no root blocked on Dispatch links: its tree already runs (a root in
// awaiting_person carries its run, record.Issue.CarriesRun), so promotion resumes it whatever its
// links say, and the state's blocked list and the free-slot count agree with promotion. Round 1's
// standard P3-2 read this as missing; the run it carries already exempts it, and this pins that.
func TestAnAnsweredRootIsNotReportedAsBlocked(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := awaitingRig(t, pool, 1)
	tick(t, pool, admission, "tick-1")
	answerWait(t, pool, "LEGION-208", record.AnsweredByAsk, "ask-q")
	// A link added while it waited, on an issue Dispatch shows unfinished; LEGION-300 holds the one
	// slot, so the answered root waits in line.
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
