package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEveryBuilderRecordsExactlyTheNewsItsTextNames(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	root := r.member(reconcileRoot, "", phase.Reviewing)
	child := r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.told(reconcileRoot, record.AudienceArchitect, 3)
	r.owesOpening(reconcileChild, record.AudienceHolder)
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 3, To: 5}, "")
	childToken := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
	rootToken := mustClaimToken(t, reconcileRoot, claim.RoleArchitect)
	childClaim := supervise.Claim{Token: childToken, Project: "legion", Tree: reconcileRoot, Issue: reconcileChild, Role: claim.RoleImplementer}
	rootClaim := supervise.Claim{Token: rootToken, Project: "legion", Tree: reconcileRoot, Issue: reconcileRoot, Role: claim.RoleArchitect}
	_ = &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(),
		dispatchProject: "LEGION", log: quietLogger()}

	start := func(issue record.Issue, token claim.Token, request record.SuperviseRequest) startNews {
		t.Helper()
		started, err := r.runner.newsForStart(r.ctx, issue, request, token)
		if err != nil {
			t.Fatalf("compute the news of %s's start: %v", issue.Key, err)
		}
		return started
	}
	entry := start(child, childToken, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 1, Entry: 2, Task: "Implement the plan. Issue: LEGION-601. Phase: implementing."})
	alone := start(child, childToken, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 1, News: true})

	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	kept := record.DecisionMark{Issue: reconcileRoot, Ref: "dispatch://LEGION-600/ask/ask-0001", Decision: record.DecisionAskAnswered,
		Actor: "user:alice", At: at}
	replaced := record.DecisionMark{Issue: reconcileRoot, Ref: "dispatch://LEGION-600/ask/ask-0002", Decision: record.DecisionAskAnswered,
		Actor: "user:alice", At: at.Add(time.Minute)}
	if _, err := r.pool.Exec(r.ctx, `insert into parked_decisions (issue, ref, decision, actor, at, held_by_claim, held_by_delivery)
		values ($1, $2, $3, $4, $5, $6, 'outbox:7'), ($1, $7, $3, $4, $8, null, null)`,
		reconcileRoot, kept.Ref, string(kept.Decision), kept.Actor, kept.At, string(rootToken), replaced.Ref, at.Add(time.Hour)); err != nil {
		t.Fatalf("keep the root's decisions, the first held by the architect's task: %v", err)
	}
	_, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{kept, replaced}})
	if err != nil {
		t.Fatal(err)
	}
	architect := start(root, rootToken, record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleArchitect,
		Generation: 1, Entry: 1, Task: "A person decided on the tree while nobody could hear them: " + kept.Ref + " and " + replaced.Ref + "."})
	if !strings.Contains(architect.task, replaced.Ref) || len(architect.news) == 0 {
		t.Fatalf("the architect's entry start = %q carrying %s, want it naming both decisions and carrying news: the case's premise",
			architect.task, architect.news)
	}

	for _, built := range []struct {
		name  string
		claim supervise.Claim
		task  string
		news  []byte
	}{
		{"a phase entry's start", childClaim, entry.task, entry.news},
		{"a start queued for news alone", childClaim, alone.task, alone.news},
		{"the root architect's entry start", rootClaim, architect.task, architect.news},
		{"the send of a held task again", childClaim},
		{"the narrowing of a root architect's held task", rootClaim},
	} {
		t.Run(built.name, func(t *testing.T) {
			wantTextNamesExactly(t, built.task, built.news)
		})
	}
}

func wantTextNamesExactly(t *testing.T, text string, encoded []byte) {
	t.Helper()
	if len(encoded) == 0 {
		t.Fatalf("the task %q carries no news, want news", text)
	}
	var news record.DeliveryNews
	if err := json.Unmarshal(encoded, &news); err != nil {
		t.Fatalf("decode the news %s: %v", encoded, err)
	}
	if !strings.HasPrefix(text, news.Task) {
		t.Fatalf("the task %q does not open with the start's own text the news carries, %q", text, news.Task)
	}
	told := text[len(news.Task):]
	var pairs []string
	for _, item := range news.Items {
		if item.From == nil {
			t.Fatalf("the news %s carries an item with no earlier version, which this case never owes", encoded)
		}
		pair := fmt.Sprintf("version %d, since version %d, which", item.To, *item.From)
		if !strings.Contains(told, pair) {
			t.Fatalf("the task %q does not tell %+v, which the news it carries names", text, item)
		}
		pairs = append(pairs, pair)
	}
	if got, want := strings.Count(told, ", which you last took")+strings.Count(told, ", which your phase last took"), len(pairs); got != want {
		t.Fatalf("the task %q tells %d items by their pair, want the %d the news carries", text, got, want)
	}
	opened := false
	for _, opening := range news.Openings {
		opened = opened || !opening.Closed
	}
	if saysOpened := strings.Contains(told, "opened:"); saysOpened != opened {
		t.Fatalf("the task %q says the gate opened: %t, want %t, as the openings it carries say (%+v)",
			text, saysOpened, opened, news.Openings)
	}
}

// newsForStart reads the news of a start in a transaction of its own.
func (r *outbox) newsForStart(ctx context.Context, issue record.Issue, payload record.SuperviseRequest, token claim.Token) (news startNews, err error) {
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		news, err = r.newsOfStart(ctx, tx, issue, payload, token)
		return err
	})
	return news, err
}
