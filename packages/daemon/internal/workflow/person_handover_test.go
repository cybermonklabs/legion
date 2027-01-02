package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func parkedRootView(status string) *dispatch.Issue {
	return &dispatch.Issue{Key: "LEGION-208", Project: "LEGION", Title: "root", Status: status, Labels: []string{dispatch.LegionLabel},
		HandedOver: true, PrimaryArtifactID: "artifact-208"}
}

func approvalOf(actor dispatch.Actor, view *dispatch.Issue) intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved, Version: 2, Mark: askSeq(9), Actor: actor, Issue: view}
}

func personHandoverWrite(status string) record.StatusWrite {
	return record.PersonHandoverStatusWrite("todo", status)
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

func personHandoverLines(t *testing.T, logged *bytes.Buffer, issue, source string) int {
	t.Helper()
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "admission: queued a person's handover" &&
			entry["issue"] == issue && entry["source"] == source {
			lines++
		}
	}
	return lines
}

func TestAPersonsApprovalOfAnUnrecordedParkedRootsSpecIsQueuedByTheDaemon(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(&logged, nil))))

			apply("approval", approvalOf(askPerson, parkedRootView(status)))

			assertOutboxKinds(t, pool, []string{"dispatch_status"})
			if got, want := statusWrites(t, pool, "LEGION-208"), []record.StatusWrite{personHandoverWrite(status)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("status writes = %#v, want %#v", got, want)
			}
			if lines := personHandoverLines(t, &logged, "LEGION-208", "approval"); lines != 1 {
				t.Fatalf("queued-a-person's-handover lines with source approval = %d, want one; the engine logged:\n%s", lines, logged.String())
			}
		})
	}
}

func TestOnlyAPersonsApprovalOfAParkedLabelledRootsPrimaryDocumentQueuesIt(t *testing.T) {
	t.Parallel()
	carried := approvalOf(askPerson, parkedRootView("backlog"))
	carried.Reason = "Carried forward from the approval of version 1: this version's text is that version's, unchanged."
	carried.ReviewKind, carried.CarriesVersion, carried.CarryKnown = new("person"), new(1), true
	planReview := approvalOf(askPerson, parkedRootView("backlog"))
	planReview.ReviewKind, planReview.CarryKnown = new("plan_review"), true
	changes := approvalOf(askPerson, parkedRootView("backlog"))
	changes.Kind, changes.Reason = intake.DispatchArtifactChangesRequested, "tighten it"
	child := parkedRootView("backlog")
	child.Parent = new("LEGION-200")
	unlabelled := parkedRootView("backlog")
	unlabelled.Labels, unlabelled.HandedOver = nil, false
	otherDocument := parkedRootView("backlog")
	otherDocument.PrimaryArtifactID = "artifact-plan"
	for _, tc := range []struct {
		name string
		fact intake.DispatchArtifact
	}{
		{name: "a session's approval", fact: approvalOf(askArchitect, parkedRootView("backlog"))},
		{name: "a github_app's approval", fact: approvalOf(dispatch.Actor{Kind: "github_app", ID: "acme-checks"}, parkedRootView("backlog"))},
		{name: "a person's plan review", fact: planReview},
		{name: "an approval naming nobody", fact: approvalOf(dispatch.Actor{}, parkedRootView("backlog"))},
		{name: "a carried approval", fact: carried},
		{name: "a person's changes request", fact: changes},
		{name: "a fact with no view of the issue", fact: approvalOf(askPerson, nil)},
		{name: "a child's document", fact: approvalOf(askPerson, child)},
		{name: "an unlabelled root", fact: approvalOf(askPerson, unlabelled)},
		{name: "a document that is not the primary one", fact: approvalOf(askPerson, otherDocument)},
		{name: "a root in todo", fact: approvalOf(askPerson, parkedRootView("todo"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

			apply("approval", tc.fact)

			assertOutboxKinds(t, pool, []string{})
		})
	}
}

func TestAPersonsApprovalQueuesAParkedRootUnderAParentOfAnotherProject(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		for _, tc := range []struct {
			name   string
			parent string
			kinds  []string
			writes []record.StatusWrite
		}{
			{"a parent of another project", "OTHR-17", []string{"dispatch_status"}, []record.StatusWrite{personHandoverWrite(status)}},
			{"a parent of the same project", "LEGION-200", []string{}, nil},
		} {
			t.Run(tc.name+" at "+status, func(t *testing.T) {
				pool := migratedPool(t)
				apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
				view := parkedRootView(status)
				view.Parent = new(tc.parent)

				apply("approval", approvalOf(askPerson, view))

				assertOutboxKinds(t, pool, tc.kinds)
				if got := statusWrites(t, pool, "LEGION-208"); !reflect.DeepEqual(got, tc.writes) {
					t.Fatalf("status writes = %#v, want %#v", got, tc.writes)
				}
			})
		}
	}
}

func lingeringRoot(status string) record.Issue {
	until := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: status, Rank: "U", HandedOver: true, LingerUntil: &until}
}

func TestAPersonsApprovalOfARecordedParkedRootsSpecQueuesItAndRecordsItQuietly(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, lingeringRoot("backlog"), phase.Done)
	gate := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2}
	seedGate(t, pool, gate)
	var logged bytes.Buffer
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil))))

	apply("approval", approvalOf(askPerson, parkedRootView("backlog")))

	assertOutboxKinds(t, pool, []string{"design_gates_publish", "dispatch_status"})
	if got, want := statusWrites(t, pool, "LEGION-208"), []record.StatusWrite{personHandoverWrite("backlog")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("status writes = %#v, want %#v", got, want)
	}
	if got := gateState(t, pool, "LEGION-208"); got.ApprovedVersion == nil || *got.ApprovedVersion != 2 || got.LatestVersion != 2 {
		t.Fatalf("the parked root's gate = %#v, want the person's approval of version 2 recorded", got)
	}
	if kinds := noticeKinds(t, pool, "LEGION-208"); len(kinds) != 0 {
		t.Fatalf("notices for a parked root with no architect = %v, want none", kinds)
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
}

func TestAHandoverApprovalTheGateWouldNotTakeLeavesItAsItWas(t *testing.T) {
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
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, lingeringRoot("backlog"), phase.Done)
			seedGate(t, pool, tc.gate)
			apply := applyFacts(t, pool, testEngine(tc.policy, nil))

			apply("approval", approvalOf(askPerson, parkedRootView("backlog")))

			if got, want := statusWrites(t, pool, "LEGION-208"), []record.StatusWrite{personHandoverWrite("backlog")}; !reflect.DeepEqual(got, want) {
				t.Fatalf("status writes = %#v, want %#v", got, want)
			}
			if got := gateState(t, pool, "LEGION-208"); !reflect.DeepEqual(got, tc.gate) {
				t.Fatalf("the parked root's gate = %#v, want it left as %#v", got, tc.gate)
			}
		})
	}
}

func TestAnApprovalOfALiveOrClosedRootsSpecIsAppliedToItsGateAsToday(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, pool *pgxpool.Pool)
		view *dispatch.Issue
	}{
		{"a slotted root Dispatch shows parked", func(t *testing.T, pool *pgxpool.Pool) {
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
		}, parkedRootView("backlog")},
		{"a lingering root closed as done", func(t *testing.T, pool *pgxpool.Pool) {
			seedAt(t, pool, lingeringRoot("done"), phase.Done)
		}, parkedRootView("done")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			tc.seed(t, pool)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

			apply("approval", approvalOf(askPerson, tc.view))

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

func TestACarriedCopyOfAParkedRootsGateTakesTheApprovalWhileTheOwnerIsQueued(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, lingeringRoot("backlog"), phase.Done)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-209", Project: "LEGION",
		Title: "carried child", Parent: &parent, Phase: phase.Merging, Generation: 2, Status: "retro", Rank: "V", HandedOver: true}, phase.Merging)
	owner := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: new(1)}
	seedGate(t, pool, owner)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-209", ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: new(1)})
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

	apply("approval", approvalOf(askPerson, parkedRootView("backlog")))

	if got, want := statusWrites(t, pool, "LEGION-208"), []record.StatusWrite{personHandoverWrite("backlog")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the owner's status writes = %#v, want %#v", got, want)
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
}

func TestAPendingPersonsHandoverSuppressesASecondAndAHandOverRowDoesNot(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run("a pending marked row at "+status, func(t *testing.T) {
			pool := migratedPool(t)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

			apply("approval", approvalOf(askPerson, parkedRootView(status)))
			apply("approval-redelivered", approvalOf(askPerson, parkedRootView(status)))

			if got, want := statusWrites(t, pool, "LEGION-208"), []record.StatusWrite{personHandoverWrite(status)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("status writes = %#v, want the one row %#v", got, want)
			}
		})
	}
	t.Run("a pending hand-over row", func(t *testing.T) {
		pool := migratedPool(t)
		handOver := record.HandOverStatusWrite("todo", "backlog", "LEGION-200", 3)
		row, err := record.NewOutboxRow("LEGION-208", handOver, time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
			return record.NewStore().Enqueue(context.Background(), tx, row)
		}); err != nil {
			t.Fatalf("queue the hand-over row: %v", err)
		}
		apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

		apply("approval", approvalOf(askPerson, parkedRootView("backlog")))

		if got, want := statusWrites(t, pool, "LEGION-208"), []record.StatusWrite{handOver, personHandoverWrite("backlog")}; !reflect.DeepEqual(got, want) {
			t.Fatalf("status writes = %#v, want the hand-over row and the person's handover, %#v", got, want)
		}
	})
}

func TestAnApprovalReadBeforeTheDaemonsHandoverLandedQueuesNoSecondHandover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		landed bool
	}{
		{name: "the first handover landed at 10", landed: true},
		{name: "Dispatch refused the first handover"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			readAt := func(seq int64) *dispatch.Issue {
				view := parkedRootView("backlog")
				view.LastSeq = seq
				return view
			}
			queued := []record.StatusWrite{personHandoverWrite("backlog")}

			apply("approval", approvalOf(askPerson, readAt(9)))
			if got := statusWrites(t, pool, "LEGION-208"); !reflect.DeepEqual(got, queued) {
				t.Fatalf("status writes = %#v, want %#v", got, queued)
			}
			ctx := context.Background()
			var row int64
			if err := pool.QueryRow(ctx, "select id from outbox where kind = 'dispatch_status' and issue = 'LEGION-208'").Scan(&row); err != nil {
				t.Fatalf("read the handover row: %v", err)
			}
			asker := record.OwnWriteAsker{Issue: "LEGION-208", ReadingSeq: 9, Status: "todo", Operation: fmt.Sprintf("legion:outbox:%d", row)}
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, _, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, asker)
				return err
			}); err != nil {
				t.Fatalf("record the outbox's write at 9: %v", err)
			}
			if tc.landed {
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					return record.NewStore().LandOwnWriteAsker(ctx, tx, asker, 10)
				}); err != nil {
					t.Fatalf("land the outbox's write at 10: %v", err)
				}
			}
			if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row); err != nil {
				t.Fatalf("finish the handover row: %v", err)
			}

			apply("approval-redelivered", approvalOf(askPerson, readAt(9)))

			want := queued
			if tc.landed {
				want = nil
			}
			if got := statusWrites(t, pool, "LEGION-208"); !reflect.DeepEqual(got, want) {
				t.Fatalf("after the first handover's row finished, the approval read at 9 left status writes %#v, want %#v", got, want)
			}
			if tc.landed {
				apply("approval-read-at-12", approvalOf(askPerson, readAt(12)))
				if got := statusWrites(t, pool, "LEGION-208"); !reflect.DeepEqual(got, queued) {
					t.Fatalf("the approval read at 12, past the landed write, left status writes %#v, want %#v", got, queued)
				}
			}
		})
	}
}

func rootLogEvent(seq int64, typ, payload string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":"LEGION-208","seq":%d,"type":%q,"actor":{"kind":%q,"id":%q},"payload":%s}`,
		seq, seq, typ, askPerson.Kind, askPerson.ID, payload))
}

func rootIssueEvent(seq int64, typ, status, title string) json.RawMessage {
	return rootLogEvent(seq, typ, fmt.Sprintf(`{"key":"LEGION-208","status":%q,"title":%q,"labels":[%q]}`, status, title, dispatch.LegionLabel))
}

func rootApprovalEvent() json.RawMessage {
	return rootLogEvent(9, "artifact.approved", `{"artifact_id":"artifact-208","version":2}`)
}

func preparedApprovalOf(t *testing.T, view *dispatch.Issue, log []json.RawMessage) intake.DispatchArtifact {
	t.Helper()
	fact := approvalOf(askPerson, view)
	if fact.NeedsEventLog() {
		prepared, err := fact.WithStatusChange(log)
		if err != nil {
			t.Fatalf("read the status changes of LEGION-208's log: %v", err)
		}
		fact = prepared
	}
	return fact
}

var (
	parkedAfterTheApproval = []json.RawMessage{rootIssueEvent(1, "issue.created", "todo", "root"), rootApprovalEvent(),
		rootIssueEvent(10, "issue.updated", "icebox", "root")}
	renamedAfterTheApproval = []json.RawMessage{rootIssueEvent(1, "issue.created", "todo", "root"), rootIssueEvent(8, "issue.updated", "icebox", "root"),
		rootApprovalEvent(), rootIssueEvent(11, "issue.updated", "icebox", "the root, renamed")}
)

func TestALatePersonsApprovalQueuesNoRootAPersonParkedSince(t *testing.T) {
	t.Parallel()
	event := func(seq int64, title string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated", Status: "icebox",
			Title: title, Rank: "U", HandedOver: true}
	}
	for _, tc := range []struct {
		name     string
		recorded *record.Issue
		events   []intake.DispatchIssue
		log      []json.RawMessage
		queued   bool
	}{
		{name: "a recorded lingering root parked after the approval", recorded: new(lingeringRoot("backlog")), events: []intake.DispatchIssue{event(10, "root")},
			log: parkedAfterTheApproval},
		{name: "a root parked before the approval and renamed after it", events: []intake.DispatchIssue{event(8, "root"), event(11, "the root, renamed")},
			log: renamedAfterTheApproval, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.recorded != nil {
				seedAt(t, pool, *tc.recorded, tc.recorded.Phase)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			for _, fact := range tc.events {
				applyMirrored(t, pool, engine, fmt.Sprintf("event-%d", fact.Seq), fact)
			}

			applyMirrored(t, pool, engine, "late-approval", preparedApprovalOf(t, parkedRootView("icebox"), tc.log))

			queued := slices.Contains(statusWrites(t, pool, "LEGION-208"), personHandoverWrite("icebox"))
			if queued != tc.queued {
				t.Fatalf("the approval at sequence 9 queued the person's handover = %v, want %v; status writes %#v",
					queued, tc.queued, statusWrites(t, pool, "LEGION-208"))
			}
		})
	}
}

func TestARefusedPersonsHandoverIsWarnedAndKeptForTheTree(t *testing.T) {
	t.Parallel()
	event := func(seq int64, title string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: seq, Type: "issue.updated", Status: "icebox",
			Title: title, Rank: "U", HandedOver: true}
	}
	const warning = "workflow: a person's approval of a parked root is older than a change of the root's status; the root is not queued as their handover"
	for _, tc := range []struct {
		name     string
		recorded bool
		events   []intake.DispatchIssue
		log      []json.RawMessage
		queued   bool
		warned   float64
		kept     bool
	}{
		{name: "a recorded root parked after the approval", recorded: true, events: []intake.DispatchIssue{event(10, "root")}, log: parkedAfterTheApproval,
			warned: 10, kept: true},
		{name: "an unrecorded root parked after the approval", events: []intake.DispatchIssue{event(10, "root")}, log: parkedAfterTheApproval, warned: 10},
		{name: "a recorded root parked before the approval and renamed after it", recorded: true,
			events: []intake.DispatchIssue{event(8, "root"), event(11, "the root, renamed")}, log: renamedAfterTheApproval, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.recorded {
				seedAt(t, pool, lingeringRoot("icebox"), phase.Done)
				seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
			}
			var logged bytes.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(&logged, nil)))
			for _, fact := range tc.events {
				applyMirrored(t, pool, engine, fmt.Sprintf("event-%d", fact.Seq), fact)
			}

			applyMirrored(t, pool, engine, "late-approval", preparedApprovalOf(t, parkedRootView("icebox"), tc.log))

			if queued := slices.Contains(statusWrites(t, pool, "LEGION-208"), personHandoverWrite("icebox")); queued != tc.queued {
				t.Fatalf("the approval at sequence 9 queued the person's handover = %v, want %v", queued, tc.queued)
			}
			var warnings []map[string]any
			for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
				var entry map[string]any
				if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == warning {
					warnings = append(warnings, entry)
				}
			}
			switch {
			case tc.warned == 0 && len(warnings) != 0:
				t.Fatalf("the approval logged the refusal %v, want no warning", warnings)
			case tc.warned != 0 && (len(warnings) != 1 || warnings[0]["level"] != "WARN" || warnings[0]["issue"] != "LEGION-208" ||
				warnings[0]["approval_seq"] != float64(9) || warnings[0]["status_change_seq"] != tc.warned || warnings[0]["kept"] != tc.kept):
				t.Fatalf("the refusal's warnings = %v, want one at WARN naming LEGION-208, the approval at 9 and the status change at %v; the engine logged:\n%s",
					warnings, tc.warned, logged.String())
			}
			if got := keptDecision(t, pool, "dispatch://LEGION-208/spec") != nil; got != tc.kept {
				t.Fatalf("the approval left the decision kept = %v, want %v", got, tc.kept)
			}
			for _, payload := range noticeRows(t, pool) {
				if notice, ok := payload.(record.ControllerNotice); ok {
					t.Fatalf("the approval queued the controller notice %#v, want none", notice)
				}
			}
		})
	}

	t.Run("a later start leaves out the parked approval taken back", func(t *testing.T) {
		const ask, ref = "ask-spec", "dispatch://LEGION-208/spec"
		pool := migratedPool(t)
		root := lingeringRoot("icebox")
		seedAt(t, pool, root, phase.Done)
		seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-208", LatestVersion: 2})
		engine := testEngine(config.DesignGateRootIssues, nil)
		applyMirrored(t, pool, engine, "park-after-approval",
			intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 10, Type: "issue.updated",
				Status: "icebox", Title: "root", Rank: "U", HandedOver: true})
		approval := preparedApprovalOf(t, parkedRootView("icebox"), parkedAfterTheApproval)
		approval.Ask, approval.Mark.At = ask, takenBackAt
		applyMirrored(t, pool, engine, "late-approval", approval)
		var parked record.DecisionMark
		seedRecord(t, pool, func(tx pgx.Tx) error {
			task, kept, err := engine.ParkedDecisionTask(t.Context(), tx, root)
			if err != nil {
				return err
			}
			if kept == nil || len(kept.Decisions) != 1 || kept.Decisions[0].Decision != record.DecisionDesignApproved ||
				kept.Decisions[0].Ref != ref || !strings.Contains(task, "design-approved") {
				t.Fatalf("the start before take-back names %q with %+v, want the parked design approval on %s", task, kept, ref)
			}
			parked = kept.Decisions[0]
			_, err = record.TellTakenBackOfCatchUp(t.Context(), tx, record.NewStore(), root.Key, "sent-catch-up",
				"legion-legion-208-architect", "session-that-read-it", *kept, takenBackAt)
			return err
		})

		takeBack := func(id, request string, at time.Time, seq int64) {
			applyFacts(t, pool, engine)(id, intake.DispatchAskOpened{Key: root.Key, Ask: request, Kind: record.AskApproval,
				Artifact: approval.ArtifactID, Mark: record.EventMark{Seq: seq, At: takenBackAt.Add(time.Hour)}, WithdrawnAnswerAt: &at})
		}
		takeBack("take back a different answer", ask, takenBackAt.Add(time.Microsecond), 20)
		if keptDecision(t, pool, ref) == nil {
			t.Fatal("the take-back of another answer removed the parked approval")
		}
		takeBack("take back an answer on another request", "ask-other", takenBackAt, 21)
		if keptDecision(t, pool, ref) == nil || outboxKindCount(t, pool, root.Key, record.OutboxKindRoleMessage) != 0 {
			t.Fatal("the take-back on another request invalidated the parked approval")
		}
		takeBack("take back the parked approval", ask, takenBackAt, 22)
		if got := outboxKindCount(t, pool, root.Key, record.OutboxKindRoleMessage); got != 1 {
			t.Errorf("the take-back queued %d corrections, want one for the session that read the approval", got)
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().OweDecisionAgain(t.Context(), tx, parked.Parked())
		})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			task, kept, err := engine.ParkedDecisionTask(t.Context(), tx, root)
			if err != nil {
				return err
			}
			if kept != nil || strings.Contains(task, "design-approved") {
				t.Errorf("the start after take-back names %q with %+v, want no parked approval", task, kept)
			}
			return nil
		})
		if keptDecision(t, pool, ref) != nil {
			t.Error("the parked approval is still owed after its answer was taken back")
		}
	})

	t.Run("a legacy parked approval stays owed and logs the unmatched take-back", func(t *testing.T) {
		const ref = "dispatch://LEGION-208/spec"
		pool := migratedPool(t)
		root := lingeringRoot("icebox")
		seedAt(t, pool, root, phase.Done)
		seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-208", LatestVersion: 2,
			ApprovedVersion: new(2), ApprovedMark: record.EventMark{Seq: 9, At: takenBackAt}})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().AddParkedDecision(t.Context(), tx, record.ParkedDecision{Issue: root.Key,
				Ref: ref, Decision: record.DecisionDesignApproved, Actor: "user:alice", At: takenBackAt.Add(time.Minute)})
		})
		var logged bytes.Buffer
		engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(&logged, nil)))
		at := takenBackAt
		applyFacts(t, pool, engine)("take back with legacy parked approval", intake.DispatchAskOpened{Key: root.Key, Ask: "ask-spec",
			Kind: record.AskApproval, Artifact: "artifact-208", Mark: record.EventMark{Seq: 20, At: at.Add(time.Hour)}, WithdrawnAnswerAt: &at})
		if keptDecision(t, pool, ref) == nil {
			t.Fatal("the take-back removed a legacy parked approval with no exact answer identity")
		}
		if !strings.Contains(logged.String(), "a take-back could not be matched to a parked approval") || !strings.Contains(logged.String(), ref) {
			t.Fatalf("take-back logs = %s, want an unmatched warning naming %s", logged.String(), ref)
		}
	})
}
