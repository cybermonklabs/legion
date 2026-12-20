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

// A person labels an unrecorded root at 1, moves it to todo at 3 and back to triage at 4. The todo
// event is admission-bound, so the daemon's preparation (prepareRepository) applies Dispatch's
// current view in its place: the labelled triage root at 4. That view queues the person's handover,
// as the person's label is a handover: the preparation reads who set the label from the root's
// Dispatch log, as it does for the triage event itself. The triage event at 4 then applies at the
// sequence the view already applied, so intake marks it outdated and admission changes nothing for
// it (intake.DispatchIssue.OutdatedBy); the handover the view queued is the only one. Without the
// read in the view's preparation, the view wakes the controller with a triage notice instead, the
// event at 4 queues nothing, and the person's handover is lost until the next boot's listing.
// dispatch://INFRA-9098, the reviewer's finding 2.
func TestAPreparedTriageViewQueuesThePersonsHandoverItsOutdatedEventDoesNot(t *testing.T) {
	t.Parallel()
	const key = "LEGION-757"
	ctx := context.Background()
	person := dispatch.Actor{Kind: "user", ID: "sami"}
	event := func(seq int64, status string) intake.DispatchIssue {
		return intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: status, Title: key, Rank: "A", HandedOver: true,
			Labels: []string{dispatch.LegionLabel}, ResolvedRepo: "acme/widgets"}
	}
	issueEvent := func(seq int64, typ, status string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":%q,"actor":{"kind":%q,"id":%q},"payload":{"key":%q,"status":%q,"title":%q,"labels":[%q]}}`,
			seq, key, seq, typ, person.Kind, person.ID, key, status, key, dispatch.LegionLabel))
	}

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	shown := shownUnder(key, "triage", "", true)
	shown.LastSeq = 4
	client := &eventLogDispatch{}
	client.issues = map[string]dispatch.Issue{key: shown}
	client.logs = map[string][]json.RawMessage{key: {issueEvent(1, "issue.created", "triage"), issueEvent(3, "issue.updated", "todo"),
		issueEvent(4, "issue.updated", "triage")}}
	w := &workflowRuntime{pool: pool, records: records, dispatch: client, repositories: repos, defaultBranches: branches, log: quietLogger()}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	mirror := blockers.NewMirror(records, "LEGION")

	var outdated []int64
	for i, fact := range []intake.DispatchIssue{event(3, "todo"), event(4, "triage")} {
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
	if handovers != 1 || notices != 0 {
		t.Errorf("the outbox holds %d person's handovers and %d triage notices of %s, want 1 and 0: the view at 4 is the person's labelled triage root",
			handovers, notices, key)
	}
	if want := []int64{0, 4}; outdated[0] != want[0] || outdated[1] != want[1] {
		t.Errorf("ApplyFact answered OutdatedBy %v for the view at 4 and the event at 4, want %v", outdated, want)
	}
}
