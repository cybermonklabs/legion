package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/documents"
)

type creditRig struct {
	*newsReconcileRig
	store *store.Store
	token claim.Token
	child record.Issue
}

func newCreditRig(t *testing.T) *creditRig {
	t.Helper()
	r := &creditRig{newsReconcileRig: newNewsReconcileRig(t)}
	r.child = r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileChild, record.AudienceHolder, 3)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.token = r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
	r.store = outboxTreeStore(t, r.pool)
	return r
}

func (r *creditRig) claim() supervise.Claim {
	r.t.Helper()
	c, found, err := r.store.ReadClaim(r.ctx, r.token)
	if err != nil {
		r.t.Fatalf("read the claims: %v", err)
	}
	if !found {
		r.t.Fatalf("the store holds no claim %s", r.token)
	}
	return c
}

func (r *creditRig) confirmedTask(id string, from, to int) supervise.Delivery {
	r.t.Helper()
	news, err := json.Marshal(record.DeliveryNews{Task: "Implement the plan.", Items: []record.DeliveryNewsItem{
		newsItem(reconcileChild, record.AudienceHolder, record.DesignStepSpec, reconcileDoc, from, to)}})
	if err != nil {
		r.t.Fatal(err)
	}
	at := time.Now().UTC()
	d := supervise.Delivery{ID: id, Task: "Implement the plan.\n\nThe approved design changed.", Phase: phase.Implementing,
		Generation: 1, QueuedAt: at, News: news, Carried: news, ConfirmedAt: at}
	if err := r.store.PutDelivery(r.ctx, r.token, d); err != nil {
		r.t.Fatalf("confirm the task %s: %v", id, err)
	}
	return d
}

func (r *creditRig) took() int {
	r.t.Helper()
	took, known := r.toldOf(reconcileChild, record.AudienceHolder).Took(record.DesignStepSpec)
	if !known {
		r.t.Fatal("the child's holder row knows no version of the spec")
	}
	return took
}

func (r *creditRig) owed() []record.NewsItem {
	r.t.Helper()
	var items []record.NewsItem
	r.inTx(func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(r.ctx, r.records, tx, config.DesignGateRootIssues.Steps(), reconcileRoot)
		if err != nil {
			return err
		}
		member, _ := record.OwedNews(facts).Member(reconcileChild)
		items = member.Items
		return nil
	})
	return items
}

func TestAStartComputedFromAnUnfinalCreditTellsThePairBeforeItOnceThatCreditIsGivenBack(t *testing.T) {
	t.Parallel()
	r := newCreditRig(t)
	for _, pair := range []record.VersionPair{{ArtifactID: reconcileDoc, From: 3, To: 4}, {ArtifactID: reconcileDoc, From: 4, To: 5},
		{ArtifactID: reconcileDoc, From: 3, To: 5}} {
		r.record(pair, "")
	}
	first := r.confirmedTask("outbox:1", 3, 4)
	if took := r.took(); took != 4 {
		t.Fatalf("the child's holder took version %d after D1's confirmation, want 4: the case's premise", took)
	}

	started, err := r.runner.newsForStart(r.ctx, r.child, record.SuperviseRequest{Op: "start", Tree: reconcileRoot,
		Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 1, News: true}, r.token)
	if err != nil {
		t.Fatalf("compute the start's news: %v", err)
	}
	var computed record.DeliveryNews
	if err := json.Unmarshal(started.news, &computed); err != nil {
		t.Fatalf("decode the start's news %s: %v", started.news, err)
	}
	if len(computed.Items) != 1 || computed.Items[0].From == nil || *computed.Items[0].From != 4 || computed.Items[0].To != 5 {
		t.Fatalf("the start carries %+v, want version 5 since version 4: the case's premise", computed.Items)
	}

	if _, err := r.store.RetireDelivery(r.ctx, r.claim(), first.ID); err != nil {
		t.Fatalf("retire D1 before its turn's result: %v", err)
	}
	if took := r.took(); took != 3 {
		t.Fatalf("the child's holder took version %d after D1 gave its credit back, want 3", took)
	}

	sender := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: config.DesignGateRootIssues.Steps(),
		dispatchProject: "LEGION", log: quietLogger()}
	task, news, err := sender.designNews(r.ctx, r.claim(), supervise.Delivery{ID: "outbox:2", Task: started.task, Phase: phase.Implementing,
		Generation: 1, News: started.news, NewsOnly: true})
	if err != nil {
		t.Fatalf("render the start's task at its send: %v", err)
	}
	var sent record.DeliveryNews
	if err := json.Unmarshal(news, &sent); err != nil {
		t.Fatalf("decode the news the sent task carries %s: %v", news, err)
	}
	if len(sent.Items) != 1 || sent.Items[0].From == nil || *sent.Items[0].From != 3 || sent.Items[0].To != 5 {
		t.Fatalf("the sent task carries %+v, want version 5 since version 3, the version its holder took now", sent.Items)
	}
	if !strings.Contains(task, "version 5, since version 3") || strings.Contains(task, "since version 4") {
		t.Fatalf("the sent task = %q, want version 5 told since version 3 and no word of version 4 as taken", task)
	}
}

func TestARaisePastAnUnfinalCreditGoesWithThatCredit(t *testing.T) {
	t.Parallel()
	r := newCreditRig(t)
	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		if pair.From == 4 && pair.To == 5 {
			return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
		}
		return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []documents.ArtifactSectionChange{{Heading: "Design", Change: documents.ChangeChanged}}}, nil
	}
	first := r.confirmedTask("outbox:1", 3, 4)
	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	if took := r.took(); took != 5 {
		t.Fatalf("the child's holder took version %d after the reconcile, want 5: the raise past an ask-only pair, the case's premise", took)
	}

	if _, err := r.store.RetireDelivery(r.ctx, r.claim(), first.ID); err != nil {
		t.Fatalf("retire D1 before its turn's result: %v", err)
	}
	if took := r.took(); took != 3 {
		t.Fatalf("the child's holder took version %d after D1 gave its credit back, want 3: the raise counted from D1's version goes with it", took)
	}
	if owed := r.owed(); len(owed) != 1 || owed[0].From == nil || *owed[0].From != 3 || owed[0].To != 5 {
		t.Fatalf("the child's holder is owed %+v, want version 5 since version 3", owed)
	}
}

func TestATestersTurnThatRanMakesItsCreditFinalAndItIsNotToldAgain(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 5)
	token := mustClaimToken(t, pathRoot, claim.RoleTester)

	r.complete(pathRoot)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move into testing = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleTester, false)); len(got) != 1 {
		t.Fatalf("the tester's start rows = %d, want the one the implementer's completion wrote", len(got))
	}
	tester, conn := r.connect(pathRoot, claim.RoleTester)
	task := r.delivered(tester)
	if sent := conn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != task.ID || !strings.Contains(sent[0].Message, "version 5, since version 4") {
		t.Fatalf("the tester's prompts = %+v, want its phase task, telling version 5 since version 4: the case's premise", sent)
	}
	r.wantTold("after the tester's task was sent, before its turn took it", pathRoot, record.AudienceHolder, 4, false)
	r.startTurn(tester)
	r.wantTold("after the tester's turn confirmed its task", pathRoot, record.AudienceHolder, 5, false)
	// The write that confirmed the task also queued a look at the news, which finds that the task told all of it.
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the tester took its task = %d, want the one look that the take queued", len(got))
	}
	r.wantTold("after the look that the take queued", pathRoot, record.AudienceHolder, 5, false)

	endTurn(r.ctx, t, tester, token)
	if pending := tester.Claim().Pending; pending != nil {
		t.Fatalf("the tester holds %+v after its turn's result, want its task retired", pending)
	}
	r.wantTold("after the turn's result made the credit final and the task was retired", pathRoot, record.AudienceHolder, 5, false)
	var owed record.TreeNews
	r.inTx(func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(r.ctx, r.records, tx, config.DesignGateRootIssues.Steps(), pathRoot)
		owed = record.OwedNews(facts)
		return err
	})
	if member, owes := owed.Member(pathRoot); owes {
		t.Fatalf("the record owes %s %+v after the tester's turn ran, want nothing: its credit is final", pathRoot, member)
	}
	r.sweepNews()
	if got := r.held(ofKind(record.OutboxKindDesignChanges)); len(got) != 0 {
		t.Fatalf("the sweep queued %d design_changes rows after the tester's turn ran, want none: nothing is news again", len(got))
	}
	if starts := r.held(startOf(pathRoot, claim.RoleTester, true)); len(starts) != 0 || len(conn.Prompts()) != 1 {
		t.Fatalf("after its turn the tester has %d starts of news and %d prompts, want no start and the one prompt of its task", len(starts), len(conn.Prompts()))
	}
}
