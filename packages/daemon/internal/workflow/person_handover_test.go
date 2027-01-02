package workflow

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func approvalOf(actor dispatch.Actor) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Mark: askSeq(9), Actor: actor}
}

func statusWrites(t *testing.T, pool *pgxpool.Pool, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload from outbox where kind = 'dispatch_status' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read status writes: %v", err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan status write: %v", err)
		}
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("decode status write %s: %v", payload, err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate status writes: %v", err)
	}
	return writes
}

func lingeringRoot(status string) record.Issue {
	until := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: status, Rank: "U", HandedOver: true, LingerUntil: &until}
}

func TestAPersonsApprovalOfTheSpecOfARecordedRootInBacklogOrIceboxOpensItsGateWithoutQueuingIt(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, lingeringRoot(status), phase.Done)
			gate := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2}
			seedGate(t, pool, gate)
			var logged bytes.Buffer
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil))))

			apply("approval", approvalOf(askPerson))

			assertOutboxKinds(t, pool, []string{"design_gates_publish"})
			if got := gateState(t, pool, "LEGION-208"); got.ApprovedVersion == nil || *got.ApprovedVersion != 2 || got.LatestVersion != 2 {
				t.Fatalf("the gate of the root in backlog or icebox = %#v, want the person's approval of version 2 recorded", got)
			}
			if kinds := noticeKinds(t, pool, "LEGION-208"); len(kinds) != 0 {
				t.Fatalf("notices for a root in backlog or icebox with no architect = %v, want none", kinds)
			}
			var opened []string
			for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
				if strings.Contains(line, `msg="workflow: design gate opened"`) {
					opened = append(opened, line[strings.Index(line, "msg="):])
				}
			}
			if want := []string{`msg="workflow: design gate opened" issue=LEGION-208 artifact=artifact-208 event=approved version=2 seq=9`}; !slices.Equal(opened, want) {
				t.Fatalf("design gate opened lines = %q, want %q; the engine logged:\n%s", opened, want, logged.String())
			}
		})
	}
}

func TestAnApprovalOfARootInBacklogOrIceboxThatTheGateWouldNotTakeLeavesItAsItWas(t *testing.T) {
	t.Parallel()
	two := 2
	for _, tc := range []struct {
		name   string
		policy config.DesignGate
		gate   record.DesignGate
	}{
		{name: "an approval of a version older than the gate's latest", policy: config.DesignGateRootIssues,
			gate: record.DesignGate{Issue: "LEGION-208", Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 3}},
		{name: "an approval a later changes request of its version superseded", policy: config.DesignGateRootIssues,
			gate: record.DesignGate{Issue: "LEGION-208", Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 2,
				ToldChangesVersion: &two, ToldChangesReason: "split the migration", ToldChangesMark: askSeq(12)}},
		{name: "an approval under gates.design off", policy: config.DesignGateOff,
			gate: record.DesignGate{Issue: "LEGION-208", Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 2}},
	} {
		for _, status := range []string{"backlog", "icebox"} {
			t.Run(tc.name+"/"+status, func(t *testing.T) {
				pool := migratedPool(t)
				seedAt(t, pool, lingeringRoot(status), phase.Done)
				seedGate(t, pool, tc.gate)
				apply := applyFacts(t, pool, testEngine(tc.policy, nil))

				apply("approval", approvalOf(askPerson))

				if got := statusWrites(t, pool, "LEGION-208"); len(got) != 0 {
					t.Fatalf("status writes = %#v, want none", got)
				}
				if got := gateState(t, pool, "LEGION-208"); !reflect.DeepEqual(got, tc.gate) {
					t.Fatalf("the gate of the root in backlog or icebox = %#v, want it left as %#v", got, tc.gate)
				}
			})
		}
	}
}

func TestAnApprovalOfALiveOrClosedRootsSpecIsAppliedToItsGateAsToday(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, pool *pgxpool.Pool)
	}{
		{"an active slotted root", func(t *testing.T, pool *pgxpool.Pool) {
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
		}},
		{"a lingering root closed as done", func(t *testing.T, pool *pgxpool.Pool) {
			seedAt(t, pool, lingeringRoot("done"), phase.Done)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			tc.seed(t, pool)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

			apply("approval", approvalOf(askPerson))

			if writes := statusWrites(t, pool, "LEGION-208"); slices.ContainsFunc(writes, func(write record.StatusWrite) bool { return write.Kind == record.PersonHandoverStatusRow }) {
				t.Fatalf("status writes = %#v, want no person's handover for a root the approval does not queue", writes)
			}
			if gate := gateState(t, pool, "LEGION-208"); gate.ApprovedVersion == nil || *gate.ApprovedVersion != 2 {
				t.Fatalf("the root's gate = %#v, want it opened at version 2 as today", gate)
			}
			if kinds := noticeKinds(t, pool, "LEGION-208"); !containsNotice(kinds, "design-approved") {
				t.Fatalf("notices = %v, want design-approved as today", kinds)
			}
		})
	}
}

func TestACarriedCopyOfTheGateOfARootInBacklogOrIceboxTakesTheApprovalWithoutQueuingTheOwner(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, lingeringRoot(status), phase.Done)
			parent := "LEGION-208"
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-209", Project: "LEGION",
				Title: "carried child", Parent: &parent, Phase: phase.Merging, Generation: 2, Status: "retro", Rank: "V", HandedOver: true}, phase.Merging)
			owner := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: new(1)}
			seedGate(t, pool, owner)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-209", ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: new(1)})
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

			apply("approval", approvalOf(askPerson))

			if got := statusWrites(t, pool, "LEGION-208"); len(got) != 0 {
				t.Fatalf("the owner's status writes = %#v, want none", got)
			}
			if writes := statusWrites(t, pool, "LEGION-209"); len(writes) != 0 {
				t.Fatalf("the carried root's status writes = %#v, want none", writes)
			}
			if got := gateState(t, pool, "LEGION-208"); got.ApprovedVersion == nil || *got.ApprovedVersion != 2 || got.LatestVersion != 2 {
				t.Fatalf("the owner's gate = %#v, want the person's approval of version 2 recorded", got)
			}
			if copied := gateState(t, pool, "LEGION-209"); copied.ApprovedVersion == nil || *copied.ApprovedVersion != 2 {
				t.Fatalf("the carried copy = %#v, want it opened at version 2", copied)
			}
			if kinds := noticeKinds(t, pool, "LEGION-208"); len(kinds) != 0 {
				t.Fatalf("the owner's notices = %v, want none", kinds)
			}
			if kinds := noticeKinds(t, pool, "LEGION-209"); !slices.Equal(kinds, []record.NoticeKind{"carried-gate-opened"}) {
				t.Fatalf("the carried root's notices = %v, want carried-gate-opened once", kinds)
			}
		})
	}
}
