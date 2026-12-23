package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func stillPending(t *testing.T, pool *pgxpool.Pool, what string) {
	t.Helper()
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.PendingOnBasis() || gate.Basis.Pending.Ask != "ask-100" ||
		gate.Basis.Version != 4 || record.GateOpen(gate) {
		t.Errorf("the spec step after %s = %#v, want it still closed and pending on ask-100 at version 4", what, gate)
	}
	for _, kind := range []record.NoticeKind{"basis-ended", "design-approved", "basis-changes-requested"} {
		if got := noticesOfKind(t, pool, gatedRoot, kind); len(got) != 0 {
			t.Errorf("%s notices after %s = %#v, want none: the late event moved nothing", kind, what, got)
		}
	}
	if got := noticesOfKind(t, pool, basisAncestor, "resting-root"); len(got) != 1 {
		t.Errorf("resting-root notices after %s = %#v, want the pending registration's alone", what, got)
	}
	if seeds := pendingSeeds(t, pool, gatedRoot); len(seeds) != 2 || seeds[1] != theSeed {
		t.Errorf("pending-basis seeds after %s = %#v, want the registration's and the late event's", what, seeds)
	}
}

func ended(t *testing.T, pool *pgxpool.Pool, act string) {
	t.Helper()
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; gate.Basis != nil || record.GateOpen(gate) || gate.ArtifactID != gateDoc {
		t.Errorf("the spec step = %#v, want it closed on the root's own document with no basis", gate)
	}
	if got := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(got) != 1 || !strings.Contains(got[0].Reason, act) {
		t.Errorf("basis-ended notices = %#v, want one naming %q", got, act)
	}
	if got := noticesOfKind(t, pool, gatedRoot, "design-approved"); len(got) != 0 {
		t.Errorf("design-approved notices = %#v, want none: the step did not open", got)
	}
}

func TestALateEventOnAPendingBasisChangesNothingDispatchNoLongerShows(t *testing.T) {
	t.Parallel()
	reason := "name the rollback path"
	latestThree := requestOpen()
	latestThree.Version, latestThree.Reason, latestThree.By = new(4), &reason, basisPerson
	latestThree.Seq, latestThree.At = 3, ancestorReview(intake.DispatchArtifactChangesRequested, 4, 3, reason).Mark.At
	withdrawal := intake.DispatchAskClosed{Key: basisAncestor, Ask: "ask-100", Kind: record.AskApproval, Artifact: basisDoc, State: "resolved",
		Actor: basisPerson, Mark: askSeq(61)}

	t.Run("an approval of the version older than the person's changes request on it", func(t *testing.T) {
		pool, _, apply := registeredPending(t)

		cueThenRead(t, pool, apply, "late", ancestorReview(intake.DispatchArtifactApproved, 4, 2, ""), seedRead(latestThree, ancestorAtWork))

		stillPending(t, pool, "the late approval")
	})

	t.Run("a changes request on the version older than the request the step waits on", func(t *testing.T) {
		pool, _, apply := registeredPending(t)

		cueThenRead(t, pool, apply, "late", ancestorReview(intake.DispatchArtifactChangesRequested, 4, 3, reason), seedRead(latestThree, ancestorAtWork))

		stillPending(t, pool, "the late changes request")
	})

	t.Run("a withdrawal of the request the ancestor's reopen opened again", func(t *testing.T) {
		pool, _, apply := registeredPending(t)
		apply("reopened", intake.DispatchIssue{Key: basisAncestor, Seq: 63, Type: "issue.updated", Status: "in_progress", Title: "ancestor", Rank: "T",
			HandedOver: true})
		apply("request-opened-again", intake.DispatchAskOpened{Key: basisAncestor, Ask: "ask-100", Kind: record.AskApproval, Artifact: basisDoc, Mark: askSeq(64)})

		cueThenRead(t, pool, apply, "late", withdrawal, seedRead(requestOpen(), ancestorAtWork))

		stillPending(t, pool, "the late withdrawal")
	})

	t.Run("an approval a later changes request superseded", func(t *testing.T) {
		pool, _, apply := registeredPending(t)
		superseding := ancestorReview(intake.DispatchArtifactChangesRequested, 4, 62, reason)
		changes := `user:alice requested changes on version 4 of the primary document of LEGION-100 (dispatch://LEGION-100/spec): "name the rollback path".`

		cueThenRead(t, pool, apply, "late", ancestorReview(intake.DispatchArtifactApproved, 4, 60, ""), currentRead(superseding))

		ended(t, pool, changes)
		if got := noticesOfKind(t, pool, basisAncestor, "resting-root"); len(got) != 2 || !strings.Contains(got[1].Reason, changes) {
			t.Errorf("resting-root notices = %#v, want the registration's and the end naming the changes request", got)
		}

		apply("superseding", superseding)

		ended(t, pool, changes)
		for _, kind := range []record.NoticeKind{"basis-changes-requested", "design-changes-requested"} {
			if got := noticesOfKind(t, pool, gatedRoot, kind); len(got) != 0 {
				t.Errorf("%s notices after the changes request = %#v, want none: the wait it ended had ended", kind, got)
			}
		}
		if seeds := pendingSeeds(t, pool, gatedRoot); len(seeds) != 2 {
			t.Errorf("pending-basis seeds = %#v, want the registration's and the late approval's: the changes request is no cue for a wait that ended", seeds)
		}
	})
}

func TestAnApprovalTheReadShowsOpensTheStepAndAnOlderChangesRequestPassesNothing(t *testing.T) {
	t.Parallel()
	pool, _, apply := registeredPending(t)
	latest := ancestorReview(intake.DispatchArtifactApproved, 4, 63, "")

	cueThenRead(t, pool, apply, "late-approval", ancestorReview(intake.DispatchArtifactApproved, 4, 60, ""), currentRead(latest))

	gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]
	if !gate.OnBasis() || !record.GateOpen(gate) || gate.Basis.Approval != latest.Mark || gate.Basis.Approver != "user:alice" {
		t.Fatalf("the spec step = %#v, want it open on the approval the read shows, at %#v by user:alice", gate, latest.Mark)
	}
	if got := noticesOfKind(t, pool, gatedRoot, "design-approved"); len(got) != 1 {
		t.Fatalf("design-approved notices = %#v, want one", got)
	}

	apply("older-changes", ancestorReview(intake.DispatchArtifactChangesRequested, 4, 61, "an earlier objection"))

	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.OnBasis() || !record.GateOpen(gate) || gate.Basis.Approval != latest.Mark {
		t.Fatalf("the spec step after the older changes request = %#v, want it still open on the approval at 63", gate)
	}
	for _, kind := range []record.NoticeKind{"basis-changes-requested", "basis-ended"} {
		if got := noticesOfKind(t, pool, gatedRoot, kind); len(got) != 0 {
			t.Fatalf("%s notices after the older changes request = %#v, want none: it came before the approval the step opened on", kind, got)
		}
	}

	apply("newer-changes", ancestorReview(intake.DispatchArtifactChangesRequested, 4, 64, "name the rollback path"))

	if got := noticesOfKind(t, pool, gatedRoot, "basis-changes-requested"); len(got) != 1 || !strings.Contains(got[0].Reason, `"name the rollback path"`) {
		t.Fatalf("basis-changes-requested notices after the newer changes request = %#v, want one naming its reason", got)
	}
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.OnBasis() || !record.GateOpen(gate) {
		t.Fatalf("the spec step after the newer changes request = %#v, want it still open (R3)", gate)
	}
}

func TestACueQueuesThePendingBasisSeedAndChangesNothing(t *testing.T) {
	t.Parallel()
	ancestorAt := func(status string, seq int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: basisAncestor, Seq: seq, Type: "issue.updated", Status: status, Title: "ancestor", Rank: "T", HandedOver: true}
	}
	for _, tc := range []struct {
		name  string
		fact  intake.Fact
		newer int64
		ends  string
	}{
		{name: "the person's approval", fact: ancestorReview(intake.DispatchArtifactApproved, 4, 60, "")},
		{name: "a session's close of the request", fact: intake.DispatchAskClosed{Key: basisAncestor, Ask: "ask-100", Kind: record.AskApproval, Artifact: basisDoc,
			State: "resolved", Actor: basisPerson, Mark: askSeq(61)}},
		{name: "the ancestor done", fact: ancestorAt(record.DoneStatus, 70)},
		{name: "the ancestor in Dispatch's retro, delivered after the copy took a newer reading at work", fact: ancestorAt("retro", 70), newer: 71},
		{name: "the ancestor in Dispatch's retro", fact: ancestorAt("retro", 70), ends: "Dispatch shows LEGION-100 retro, so LEGION-100 is accepted."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, _ := registeredPending(t)
			if tc.newer != 0 {
				copyReading(t, pool, basisAncestor, "in_progress", tc.newer)
			}

			applyMirrored(t, pool, engine, "cue", tc.fact)

			if tc.ends != "" {
				ended(t, pool, tc.ends)
				if seeds := pendingSeeds(t, pool, gatedRoot); len(seeds) != 1 {
					t.Errorf("pending-basis seeds = %#v, want the registration's alone: the event ended the wait itself", seeds)
				}
				return
			}
			if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.PendingOnBasis() || record.GateOpen(gate) {
				t.Fatalf("the spec step = %#v, want it still pending on ask-100", gate)
			}
			for _, kind := range []record.NoticeKind{"basis-ended", "design-approved"} {
				if got := noticesOfKind(t, pool, gatedRoot, kind); len(got) != 0 {
					t.Fatalf("%s notices = %#v, want none: an event moves nothing", kind, got)
				}
			}
			if seeds := pendingSeeds(t, pool, gatedRoot); len(seeds) != 2 || seeds[1] != theSeed {
				t.Fatalf("pending-basis seeds = %#v, want the registration's and the cue's %#v", seeds, theSeed)
			}
		})
	}
}

func TestALateAncestorDoneEndsNoWaitWhileDispatchShowsItOpen(t *testing.T) {
	t.Parallel()
	done := intake.DispatchIssue{Key: basisAncestor, Seq: 70, Type: "issue.updated", Status: record.DoneStatus, Title: "ancestor", Rank: "T", HandedOver: true}

	t.Run("the read shows the ancestor reopened", func(t *testing.T) {
		pool, _, apply := registeredPending(t)

		cueThenRead(t, pool, apply, "late-done", done, seedRead(requestOpen(), ancestorAtWork))

		stillPending(t, pool, "the late done")
	})

	t.Run("the read shows the ancestor done", func(t *testing.T) {
		pool, _, apply := registeredPending(t)

		cueThenRead(t, pool, apply, "done", done, seedRead(requestOpen(), intake.AncestorRead{Status: record.DoneStatus, HandedOver: true}))

		ended(t, pool, "Dispatch shows LEGION-100 done, so LEGION-100 is accepted.")
	})
}

func TestEachSeedsReadDecidesOnlyItsOwnStepsWait(t *testing.T) {
	t.Parallel()
	const later, laterDoc = "LEGION-209", "artifact-209"
	reason := "name the rollback path"
	changes := ancestorReview(intake.DispatchArtifactChangesRequested, 4, 62, reason)
	for _, tc := range []struct {
		name string
		ask  string
		fact intake.Fact
		read intake.PendingBasisRead
		act  string
	}{
		{name: "the person's changes request", ask: "ask-200", fact: changes, read: currentRead(changes),
			act: `user:alice requested changes on version 4 of the primary document of LEGION-100 (dispatch://LEGION-100/spec): "name the rollback path".`},
		{name: "a session's close of the request", ask: "ask-100", fact: intake.DispatchAskClosed{Key: basisAncestor, Ask: "ask-100", Kind: record.AskApproval,
			Artifact: basisDoc, State: "resolved", Actor: basisPerson, Mark: askSeq(61)}, read: closedBy(basisPerson, ancestorAtWork),
			act: closedSentence("user:alice")},
		{name: "the ancestor done", ask: "ask-200", fact: intake.DispatchIssue{Key: basisAncestor, Seq: 70, Type: "issue.updated", Status: record.DoneStatus,
			Title: "ancestor", Rank: "T", HandedOver: true}, read: seedRead(requestOpen(), intake.AncestorRead{Status: record.DoneStatus, HandedOver: true}),
			act: "Dispatch shows LEGION-100 done, so LEGION-100 is accepted."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, _, apply := registeredPending(t)
			seedIssue(t, pool, record.Issue{Key: later, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: later, Project: "LEGION", Title: "later", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "V",
				HandedOver: true, LastDispatchSeq: 1})
			waiting := pendingBasis()
			waiting.RegisteredAt = basisEngineNow.Add(time.Hour)
			seedGate(t, pool, record.PendOnBasis(record.DesignGate{Issue: later, ArtifactID: laterDoc, LatestVersion: 4}, *waiting, tc.ask))

			cueThenRead(t, pool, apply, "cue", tc.fact, tc.read)

			ended(t, pool, tc.act)
			if gate := gatesOf(t, pool, later)[record.DesignStepSpec]; !gate.PendingOnBasis() || gate.Basis.Pending.Ask != tc.ask || record.GateOpen(gate) {
				t.Errorf("the spec step of %s = %#v, want it still pending on %s: the read was not its seed's", later, gate, tc.ask)
			}
			if got := noticesOfKind(t, pool, later, "basis-ended"); len(got) != 0 {
				t.Errorf("basis-ended notices of %s = %#v, want none", later, got)
			}
			want := record.PendingBasisSeed{Step: record.DesignStepSpec, ArtifactID: laterDoc, BasisArtifactID: basisDoc, BasisVersion: 4, Ask: tc.ask,
				Generation: 1, RegisteredAt: waiting.RegisteredAt}
			if seeds := pendingSeeds(t, pool, later); len(seeds) != 1 || seeds[0] != want {
				t.Errorf("pending-basis seeds of %s = %#v, want its own, %#v", later, seeds, want)
			}
		})
	}

	t.Run("the step registered again on another request", func(t *testing.T) {
		pool, _, apply := registeredPending(t)
		again := pendingBasis()
		again.Pending = &record.PendingBasis{Ask: "ask-200"}
		apply("register-on-ask-200", onBasis(again, 7))

		apply("cue", changes)
		apply("read-for-ask-100", currentRead(changes))

		if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !gate.PendingOnBasis() || gate.Basis.Pending.Ask != "ask-200" || record.GateOpen(gate) {
			t.Fatalf("the spec step = %#v, want it still pending on ask-200: the read was its seed's for ask-100", gate)
		}
		if got := noticesOfKind(t, pool, gatedRoot, "basis-ended"); len(got) != 0 {
			t.Fatalf("basis-ended notices = %#v, want none", got)
		}
		if seeds := pendingSeeds(t, pool, gatedRoot); len(seeds) != 3 || seeds[2].Ask != "ask-200" {
			t.Fatalf("pending-basis seeds = %#v, want the two registrations' and the cue's on ask-200", seeds)
		}
	})
}
