package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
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

func TestAPreparedTriageViewQueuesThePersonsHandoverItsOutdatedEventDoesNot(t *testing.T) {
	t.Parallel()
	const key = "LEGION-757"
	ctx := context.Background()
	person := dispatch.Actor{Kind: "user", ID: "sami"}
	event := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Rank: "A", HandedOver: true,
			Labels: []string{dispatch.LegionLabel}, ResolvedRepo: "acme/widgets"}
	}
	issueEvent := func(seq int64, typ, status string, labelled bool) json.RawMessage {
		labels := "[]"
		if labelled {
			labels = fmt.Sprintf("[%q]", dispatch.LegionLabel)
		}
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":%q,"actor":{"kind":%q,"id":%q},"payload":{"key":%q,"status":%q,"title":%q,"labels":%s}}`,
			seq, key, seq, typ, person.Kind, person.ID, key, status, key, labels))
	}

	for _, tc := range []struct {
		name                string
		log                 []json.RawMessage
		statusSeq, labelSeq int64
		handovers           int
		why                 string
	}{
		{name: "a person's label after their move back to triage",
			log: []json.RawMessage{issueEvent(1, "issue.created", "triage", true), issueEvent(3, "issue.updated", "todo", true),
				issueEvent(4, "issue.updated", "triage", false), issueEvent(5, "issue.updated", "triage", true)},
			statusSeq: 4, labelSeq: 5, handovers: 1, why: "the person set the label at 5, after moving it back to triage at 4"},
		{name: "a person's move back to triage after their label",
			log: []json.RawMessage{issueEvent(1, "issue.created", "triage", true), issueEvent(3, "issue.updated", "todo", true),
				issueEvent(4, "issue.updated", "triage", true)},
			statusSeq: 4, labelSeq: 1, handovers: 0, why: "the person moved it back to triage at 4, after their label at 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := max(tc.statusSeq, tc.labelSeq)
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			repos := newRepositories("LEGION", ghrepo.Renames{})
			repos.fill(ghrepo.MustParse("acme/widgets"))
			branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
			branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
			shown := shownUnder(key, "triage", "", true)
			shown.LastSeq = last
			shown.Labels = []string{dispatch.LegionLabel}
			shown.StatusSeq, shown.LegionLabelSeq, shown.LegionLabelBy = tc.statusSeq, tc.labelSeq, person.Kind
			client := &eventLogDispatch{}
			client.issues = map[string]dispatch.Issue{key: shown}
			client.logs = map[string][]json.RawMessage{key: tc.log}
			w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: quietLogger()}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, "LEGION", quietLogger())
			mirror := blockers.NewMirror(records, "LEGION")

			var outdated []int64
			for i, fact := range []intake.DispatchIssue{event(3, "todo"), event(last, "triage")} {
				prepared, err := w.prepareRepository(ctx, fact)
				if err != nil {
					t.Fatalf("prepare the event at %d: %v", fact.Seq, err)
				}
				result, err := intake.ApplyFact(ctx, pool, "dispatch", fmt.Sprintf("event-%d", i), prepared, mirror, engine, admission)
				if err != nil {
					t.Fatalf("apply the event at %d: %v", fact.Seq, err)
				}
				outdated = append(outdated, result.OutdatedBy)
				settleOwedPasses(t, pool, mirror, engine, admission)
			}

			var handovers, notices int
			if err := pool.QueryRow(ctx, `select count(*) filter (where kind = 'dispatch_status' and payload->>'kind' = 'person-handover'),
				count(*) filter (where kind = 'controller_notice' and payload->>'kind' = 'triage') from outbox where issue = $1`, key).Scan(&handovers, &notices); err != nil {
				t.Fatalf("read the outbox of %s: %v", key, err)
			}
			if handovers != tc.handovers || notices != 0 {
				t.Errorf("the outbox holds %d person's handovers and %d triage notices of %s, want %d and 0: %s",
					handovers, notices, key, tc.handovers, tc.why)
			}
			if want := []int64{0, last}; outdated[0] != want[0] || outdated[1] != want[1] {
				t.Errorf("ApplyFact answered OutdatedBy %v for the view at %d and the event at %d, want %v", outdated, last, last, want)
			}
		})
	}
}
