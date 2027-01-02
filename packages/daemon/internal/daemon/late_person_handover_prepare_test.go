package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnApprovalAppliedAfterThePersonParkedTheRootAgainQueuesNoHandover(t *testing.T) {
	t.Parallel()
	const key = "LEGION-755"
	person := dispatch.Actor{Kind: "user", ID: "sami"}
	approved := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	event := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Rank: "A", HandedOver: true,
			Labels: []string{dispatch.LegionLabel}, ResolvedRepo: "acme/widgets"}
	}
	approval := intake.DispatchArtifact{Key: key, ArtifactID: "art-1", Kind: intake.DispatchArtifactApproved, Version: 1, Actor: person,
		Mark: record.EventMark{Seq: 9, At: approved}}
	logEvent := func(seq int64, typ, payload string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":%q,"actor":{"kind":%q,"id":%q},"payload":%s}`,
			seq, key, seq, typ, person.Kind, person.ID, payload))
	}
	issueEvent := func(seq int64, typ, status, title string) json.RawMessage {
		return logEvent(seq, typ, fmt.Sprintf(`{"key":%q,"status":%q,"title":%q,"labels":[%q]}`, key, status, title, dispatch.LegionLabel))
	}
	approvalEvent := logEvent(9, "artifact.approved", `{"artifact_id":"art-1","version":1}`)
	parkedAgain := []json.RawMessage{issueEvent(1, "issue.created", "triage", key), issueEvent(5, "issue.updated", "icebox", key), approvalEvent,
		issueEvent(10, "issue.updated", "todo", key), issueEvent(11, "issue.updated", "icebox", key)}
	for _, tc := range []struct {
		name  string
		order []intake.Fact
		log   []json.RawMessage
		want  int
	}{
		{name: "no change of status after the approval queues the handover",
			order: []intake.Fact{event(5, "icebox"), approval}, want: 1,
			log: []json.RawMessage{issueEvent(1, "issue.created", "triage", key), issueEvent(5, "issue.updated", "icebox", key), approvalEvent,
				issueEvent(11, "issue.updated", "icebox", key+", renamed")}},
		{name: "the stop committed before the approval has not reached intake",
			order: []intake.Fact{approval},
			log: []json.RawMessage{issueEvent(1, "issue.created", "todo", key),
				logEvent(5, "issue.updated", `{"key":"LEGION-755","status":"icebox","title":"LEGION-755","labels":["legion"],"changed":["status"]}`), approvalEvent,
				issueEvent(11, "issue.updated", "icebox", key+", renamed")}},
		{name: "the todo applies after the second park, then the approval",
			order: []intake.Fact{event(5, "icebox"), event(11, "icebox"), event(10, "todo"), approval}, log: parkedAgain},
		{name: "the replay applies the approval, then the todo",
			order: []intake.Fact{event(5, "icebox"), event(11, "icebox"), approval, event(10, "todo")}, log: parkedAgain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			repos := newRepositories("LEGION", ghrepo.Renames{})
			repos.fill(ghrepo.MustParse("acme/widgets"))
			branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
			branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
			shown := shownUnder(key, "icebox", "", true)
			shown.PrimaryArtifactID, shown.LastSeq = "art-1", 11
			client := &eventLogDispatch{}
			client.issues = map[string]dispatch.Issue{key: shown}
			client.logs = map[string][]json.RawMessage{key: tc.log}
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: quietLogger()}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			mirror := blockers.NewMirror(records, "LEGION")

			var preparedApproval intake.DispatchArtifact
			for i, fact := range tc.order {
				var prepared intake.Fact
				var err error
				switch fact := fact.(type) {
				case intake.DispatchIssue:
					prepared, err = w.prepareRepository(ctx, fact)
				case intake.DispatchArtifact:
					preparedApproval, err = w.prepareArtifact(ctx, fact)
					prepared = preparedApproval
				}
				if err != nil {
					t.Fatalf("prepare fact %d (%T): %v", i, fact, err)
				}
				if _, err := intake.ApplyFact(ctx, pool, "dispatch", fmt.Sprintf("event-%d", i), prepared, mirror, engine, admission); err != nil {
					t.Fatalf("apply fact %d (%T): %v", i, fact, err)
				}
				settleOwedPasses(t, pool, mirror, engine, admission)
			}

			var handovers int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'dispatch_status' and issue = $1 and payload->>'kind' = 'person-handover'`,
				key).Scan(&handovers); err != nil {
				t.Fatalf("read the status writes of %s: %v", key, err)
			}
			if handovers != tc.want {
				t.Fatalf("the approval at sequence 9 queued %d person's handovers of %s, want %d (the prepared approval's StatusChangedSeq is %d)",
					handovers, key, tc.want, preparedApproval.StatusChangedSeq)
			}
		})
	}
}

func TestApprovalWithoutLocalRecordDoesNotQueueHandoverForStoppedRoot(t *testing.T) {
	t.Parallel()
	for _, wasRunnable := range []bool{false, true} {
		name := "first handover"
		if wasRunnable {
			name = "unapplied stop"
		}
		t.Run(name, func(t *testing.T) {
			r := newPersonHandoverRig(t, 1)
			root := r.create(asPerson, "Review the filing schedule", nil)
			if wasRunnable {
				r.addLabel(root.Key, asPerson, dispatch.LegionLabel)
				r.setStatus(root.Key, "todo")
			}
			r.setStatus(root.Key, "backlog")
			if !wasRunnable {
				r.addLabel(root.Key, asPerson, dispatch.LegionLabel)
			}
			r.approve(root.PrimaryArtifactID)
			approved := r.newestEvent(root.Key, "artifact.approved", nil)
			ctx := t.Context()
			client := dispatch.New(r.baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, r.cfg.Project, nil))
			raw, found, err := client.IssueEvent(ctx, root.Key, approved.ID)
			if err != nil || !found {
				t.Fatalf("read the committed approval: found=%t, err=%v", found, err)
			}
			decoded, _, err := intake.DecodeDispatchEvent(r.cfg.Project, root.Key, raw)
			approval, ok := decoded.(intake.DispatchArtifact)
			if err != nil || !ok || !approval.PersonApproval() {
				t.Fatalf("decode the person's approval: %+v, %v", decoded, err)
			}
			pool, records := isolatedOutboxPool(t), record.NewStore()
			work := &workflowRuntime{dispatch: client, dispatchProject: r.cfg.Project, pool: pool, records: records, log: quietLogger()}
			approval, err = work.prepareArtifact(ctx, approval)
			if err != nil {
				t.Fatalf("prepare the person's approval: %v", err)
			}
			engine := workflow.New(records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			applyFact(t, pool, "dispatch", approved.factID(), approval, engine)
			rows := textRows(t, pool, `select payload::text from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = 'person-handover'`, root.Key)
			want := 1
			if wasRunnable {
				want = 0
			}
			if len(rows) != want {
				t.Fatalf("approval %s queued %d status writes with no local record, want %d: %v", approved.factID(), len(rows), want, rows)
			}
		})
	}
}
