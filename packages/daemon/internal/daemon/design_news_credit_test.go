package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The cases here are two traces, and the final credit they stand on. In each trace, a delivery's
// confirmation credited news its turn's result has not yet made final, and something then built on
// that credit: a start that computed its news from the row the credit raised, and the reconcile's
// raise past it. The credit is then given back. Since a credit is the delivery's own and a raise is
// a credit counted from the version its pair names, the give-back ends exactly that credit, and
// whatever was counted from the version it gave reaches nothing: the news of the pair before it is
// told, never lost. The third case is the credit no give-back can end, made final by the turn's
// result through the machine that writes it.

// creditRig is the reconcile rig with its child in implementing, its holder's row at version 3 of
// the spec, its implementer's claim, and the daemon's claim store on the rig's pool.
type creditRig struct {
	*newsReconcileRig
	store *store.Store
	token claim.Token
	child record.Issue
}

// newCreditRig is a creditRig on a database of its own.
func newCreditRig(t *testing.T) *creditRig {
	t.Helper()
	r := &creditRig{newsReconcileRig: newNewsReconcileRig(t)}
	r.child = r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileChild, record.AudienceHolder, 3)
	// The root stands in reviewing, and its holder took the version the gate stands at, so the
	// child's holder is the one row the tree owes anything.
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.token = r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, "", 1)
	r.store = outboxTreeStore(t, r.pool)
	return r
}

// claim is the implementer's claim as the store holds it.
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

// confirmedTask writes the implementer's task id, whose prompt carried version to of the spec
// since version from, as confirmed by its turn, its result not yet come: the delivery's credit.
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

// took is the version of the spec the child's holder took, as every reader reads it.
func (r *creditRig) took() int {
	r.t.Helper()
	took, known := r.toldOf(reconcileChild, record.AudienceHolder).Took(record.DesignStepSpec)
	if !known {
		r.t.Fatal("the child's holder row knows no version of the spec")
	}
	return took
}

// owed is what record.OwedNews owes the child's holder now.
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

// Trace (a), a stale From. Task D1 told the implementer version 4 of the spec since version 3, its
// turn confirmed it, and the turn's result has not come. The gate stands approved at version 5, so
// a start for the same claim computes its news from the row D1's credit raised: version 5 since
// version 4. A newer task then takes D1's place, which gives D1's credit back. The start's task is
// sent after that, and its send renders it again from the record: it tells version 5 since version
// 3, the version the holder took now, and the news it carries names that pair, so its credit
// reaches the row as it stands. Carried as the start computed it, the task would tell the change
// list of 4 to 5 alone, and nobody would be told what changed from 3 to 4.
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

	if err := r.store.RetireDelivery(r.ctx, r.claim(), first.ID); err != nil {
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

func TestTakenOverWorkerNewsIsRenderedAndCreditedInItsGoverningTree(t *testing.T) {
	t.Parallel()
	const former, oldDoc = "LEGION-603", "old-spec"
	for _, tc := range []struct {
		name       string
		generation uint64
	}{{"same tree generation", 1}, {"different tree generations", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsReconcileRig(t)
			receiving := *readIssue(t, r.pool, reconcileRoot)
			receiving.Generation, receiving.TreeGeneration = tc.generation, tc.generation
			putOutboxIssue(t, r.pool, r.records, receiving)
			moved := record.Issue{Key: former, Tree: former, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Title: "former root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, r.pool, r.records, moved)
			openTree(t, r.pool, "LEGION", former)
			putOutboxGate(t, r.pool, r.records, record.DesignGate{Issue: former, ArtifactID: oldDoc, LatestVersion: 4, ApprovedVersion: new(4)})
			r.told(former, record.AudienceHolder, 3)
			r.record(record.VersionPair{ArtifactID: oldDoc, From: 3, To: 4}, "")
			r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 3, To: 5}, "")
			token := r.holder(former, claim.RoleImplementer, supervise.StateIdle, "", 1)
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `update claims set tree = $1 where token = $2`, former, string(token))
				return err
			})
			claims := outboxTreeStore(t, r.pool)
			held, found, err := claims.ReadClaim(r.ctx, token)
			if err != nil || !found || held.Tree != former {
				t.Fatalf("read the worker's old-environment claim: %+v, found %v, %v", held, found, err)
			}
			oldNews, err := json.Marshal(record.DeliveryNews{Task: "Implement the plan.", Items: []record.DeliveryNewsItem{
				newsItem(former, record.AudienceHolder, record.DesignStepSpec, oldDoc, 3, 4),
			}})
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			old := supervise.Delivery{ID: "outbox:1", Task: "Implement the plan.", Phase: phase.Implementing, Generation: 1,
				QueuedAt: at, News: oldNews, Carried: oldNews, ConfirmedAt: at}
			if err := claims.PutDelivery(r.ctx, token, old); err != nil {
				t.Fatalf("confirm news of the old gate before takeover: %v", err)
			}
			took := func(tree string) int {
				t.Helper()
				var rows []record.DesignTold
				r.inTx(func(tx pgx.Tx) error {
					var err error
					rows, err = r.records.TreeTold(r.ctx, tx, tree)
					return err
				})
				version, _ := record.ToldRow(rows, former, record.AudienceHolder, "").Took(record.DesignStepSpec)
				return version
			}
			if version := took(former); version != 4 {
				t.Fatalf("old news credited version %d before takeover; want 4", version)
			}
			r.inTx(func(tx pgx.Tx) error {
				_, err := tx.Exec(r.ctx, `update issues set parent = $1 where key = $2`, reconcileRoot, former)
				return err
			})
			putTakeoverTestManager(t, r.pool, r.records, former, record.Manager{
				Tree: reconcileRoot, ManagedAway: true, Operation: "132be10e-8cdb-4d76-9799-06eb97939035",
			})
			if version := took(reconcileRoot); version != 0 {
				t.Errorf("the receiving tree credits version %d immediately after takeover; want no credit from the old gate", version)
			}
			r.told(former, record.AudienceHolder, 3)
			started, err := r.runner.newsForStart(r.ctx, *readIssue(t, r.pool, former), record.SuperviseRequest{
				Op: "start", Tree: former, Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 1, News: true,
			}, token)
			if err != nil || !started.says || !strings.Contains(started.task, reconcileDoc) || strings.Contains(started.task, oldDoc) {
				t.Fatalf("worker's start = %q, %v; want only news of %s", started.task, err, reconcileDoc)
			}
			sender := &workflowRuntime{pool: r.pool, records: r.records, gatedSteps: r.runner.gatedSteps,
				dispatchProject: "LEGION", log: quietLogger()}
			current := supervise.Delivery{ID: "outbox:2", Task: started.task, Phase: phase.Implementing, Generation: 1, News: started.news, NewsOnly: true}
			current.Task, current.News, err = sender.designNews(r.ctx, held, current)
			if err != nil || !strings.Contains(current.Task, reconcileDoc) || strings.Contains(current.Task, oldDoc) {
				t.Fatalf("worker's send = %q, %v; want only news of %s", current.Task, err, reconcileDoc)
			}
			if err := claims.RetireDelivery(r.ctx, held, old.ID); err != nil {
				t.Fatalf("retire the old task: %v", err)
			}
			current.QueuedAt, current.ConfirmedAt, current.Carried = at.Add(time.Second), at.Add(time.Second), current.News
			if err := claims.PutDelivery(r.ctx, token, current); err != nil {
				t.Fatalf("confirm news of the governing gate: %v", err)
			}
			if version := took(reconcileRoot); version != 5 {
				t.Fatalf("confirmed receiving-tree news credits version %d; want 5", version)
			}
		})
	}
}

func TestAReplacementDesignDoesNotBorrowItsPredecessorsBaselineOrUnreachedCredit(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	const replacement, criteria = "replacement-spec", "unchanged-criteria"
	r.inTx(func(tx pgx.Tx) error {
		for _, gate := range []record.DesignGate{
			{Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: reconcileDoc, LatestVersion: 8, ApprovedVersion: new(8), EverOpened: true},
			{Issue: reconcileRoot, Step: record.DesignStepCriteria, ArtifactID: criteria, LatestVersion: 5, ApprovedVersion: new(5), EverOpened: true},
		} {
			if err := r.records.PutGate(r.ctx, tx, gate); err != nil {
				return err
			}
		}
		at := time.Now().UTC()
		if err := r.records.BaselineAgentTold(r.ctx, tx, reconcileChild, record.ToldAgent{}, reconcileRoot, at); err != nil {
			return err
		}
		return r.records.RaiseTold(r.ctx, tx, reconcileChild, record.AudienceHolder, "", []record.NewsItem{
			{Step: record.DesignStepSpec, ArtifactID: reconcileDoc, From: new(10), To: 12},
		}, at)
	})
	if got, known := r.toldOf(reconcileChild, record.AudienceHolder).Took(record.DesignStepSpec); !known || got != 8 {
		t.Fatalf("before replacement the holder took spec version %d (known %v); want the baseline 8", got, known)
	}

	putOutboxGate(t, r.pool, r.records, record.DesignGate{
		Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: replacement, LatestVersion: 2, ApprovedVersion: new(2), EverOpened: true,
	})
	r.inTx(func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(r.ctx, r.records, tx, r.runner.gatedSteps, reconcileRoot)
		if err != nil {
			return err
		}
		member, owed := record.OwedNews(facts).Member(reconcileChild)
		if !owed || len(member.Items) != 1 || member.Items[0].ArtifactID != replacement ||
			member.Items[0].From != nil || member.Items[0].To != 2 {
			t.Errorf("after replacement, child news = %+v (owed %v); want version 2 of %s with no earlier version", member, owed, replacement)
		}
		return nil
	})
	if got, known := r.toldOf(reconcileChild, record.AudienceHolder).Took(record.DesignStepCriteria); !known || got != 5 {
		t.Errorf("after replacing the spec, holder took criteria version %d (known %v); want the unchanged baseline 5", got, known)
	}

	putOutboxGate(t, r.pool, r.records, record.DesignGate{
		Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: replacement, LatestVersion: 10, ApprovedVersion: new(10), EverOpened: true,
	})
	r.inTx(func(tx pgx.Tx) error {
		return r.records.RaiseTold(r.ctx, tx, reconcileChild, record.AudienceHolder, "", []record.NewsItem{
			{Step: record.DesignStepSpec, ArtifactID: replacement, To: 10},
		}, time.Now().UTC())
	})
	if got, known := r.toldOf(reconcileChild, record.AudienceHolder).Took(record.DesignStepSpec); !known || got != 10 {
		t.Errorf("after telling replacement version 10, holder took spec version %d (known %v); want 10, not the predecessor's pending 12", got, known)
	}
}

func TestALateDesignDeliveryCannotTellTheReplacementOnItsOwnOrAnInheritedRow(t *testing.T) {
	t.Parallel()
	r := &creditRig{newsReconcileRig: newNewsReconcileRig(t)}
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.token = r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, "", 1)
	r.store = outboxTreeStore(t, r.pool)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.BaselineAgentTold(r.ctx, tx, reconcileChild, record.ToldAgent{}, reconcileRoot, time.Now().UTC())
	})
	putOutboxGate(t, r.pool, r.records, record.DesignGate{
		Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: reconcileDoc, LatestVersion: 8, ApprovedVersion: new(8), EverOpened: true,
	})
	old := r.confirmedTask("outbox:1", 5, 8)
	const next claim.Agent = "reviewer"
	r.inTx(func(tx pgx.Tx) error {
		return r.records.BaselineAgentTold(r.ctx, tx, reconcileChild, record.ToldAgent{Name: next}, reconcileRoot, time.Now().UTC())
	})
	for _, agent := range []claim.Agent{"", next} {
		row := r.recordOf(reconcileChild, record.AudienceHolder, agent)
		if got, known := row.Took(record.DesignStepSpec); row.Agent != agent || !known || got != 8 {
			t.Fatalf("confirmed original delivery: requested row %q, got row %q at %d (known %v); want its own row at 8", agent, row.Agent, got, known)
		}
	}

	const replacement = "replacement-spec"
	putOutboxGate(t, r.pool, r.records, record.DesignGate{
		Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: replacement, LatestVersion: 2, ApprovedVersion: new(2), EverOpened: true,
	})
	wantOwed := func(when string) {
		t.Helper()
		for _, agent := range []claim.Agent{"", next} {
			row := r.recordOf(reconcileChild, record.AudienceHolder, agent)
			if got, known := row.Took(record.DesignStepSpec); row.Agent != agent || known {
				t.Errorf("%s: requested row %q, got row %q at %d (known %v); want its own row with no replacement version", when, agent, row.Agent, got, known)
			}
		}
		if got := r.owed(); len(got) != 1 || got[0].ArtifactID != replacement || got[0].From != nil || got[0].To != 2 {
			t.Errorf("%s: child news = %+v; want version 2 of %s with no earlier version", when, got, replacement)
		}
	}
	wantOwed("while the original delivery is still confirmed")
	if err := r.store.MarkDeliveryRan(r.ctx, r.token, old.ID); err != nil {
		t.Fatalf("fold the late result of the original delivery: %v", err)
	}
	wantOwed("after the original delivery is final")

	// The late fold is still credit for the original document, including the agent's copy.
	putOutboxGate(t, r.pool, r.records, record.DesignGate{
		Issue: reconcileRoot, Step: record.DesignStepSpec, ArtifactID: reconcileDoc, LatestVersion: 8, ApprovedVersion: new(8), EverOpened: true,
	})
	for _, agent := range []claim.Agent{"", next} {
		row := r.recordOf(reconcileChild, record.AudienceHolder, agent)
		if got, known := row.Took(record.DesignStepSpec); row.Agent != agent || !known || got != 8 {
			t.Errorf("original document restored: requested row %q, got row %q at %d (known %v); want its own final version 8", agent, row.Agent, got, known)
		}
	}
}

// Trace (b), a raise past an unfinal credit. Task D1's confirmation credited version 4 of the spec
// since version 3, and its turn's result has not come. Version 5 changed ask blocks alone
// since version 4, so the reconcile raises the holder's row past that pair and sends nothing. D1 is
// then retired before its result: its credit goes, and the raise, counted from the version D1 gave
// the row, reaches nothing. The holder reads as having taken version 3 again, and is owed version 5
// since version 3, whose change list says what changed from 3 to 4.
func TestARaisePastAnUnfinalCreditGoesWithThatCredit(t *testing.T) {
	t.Parallel()
	r := newCreditRig(t)
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		if pair.From == 4 && pair.To == 5 {
			return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
		}
		return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []dispatch.SectionChange{{Heading: "Design", Change: dispatch.ChangeChanged}}}, nil
	}
	first := r.confirmedTask("outbox:1", 3, 4)
	if err := r.reconcile(0); err != nil {
		t.Fatalf("reconcile the tree's news: %v", err)
	}
	if took := r.took(); took != 5 {
		t.Fatalf("the child's holder took version %d after the reconcile, want 5: the raise past an ask-only pair, the case's premise", took)
	}

	if err := r.store.RetireDelivery(r.ctx, r.claim(), first.ID); err != nil {
		t.Fatalf("retire D1 before its turn's result: %v", err)
	}
	if took := r.took(); took != 3 {
		t.Fatalf("the child's holder took version %d after D1 gave its credit back, want 3: the raise counted from D1's version goes with it", took)
	}
	if owed := r.owed(); len(owed) != 1 || owed[0].From == nil || *owed[0].From != 3 || owed[0].To != 5 {
		t.Fatalf("the child's holder is owed %+v, want version 5 since version 3", owed)
	}
}

// A tester's credit made final. The implementer's completion moves the issue into testing while its
// holder's row stands at version 4 of the spec and the gate at 5. The reconcile the move queued
// records what changed, and the tester's phase start carries version 5 since version 4. The
// tester's turn confirms the task, a credit that stands; the turn's result says the turn ran, and
// the write that records it folds the credit into the told row (supervise's promptResulted, the
// claim store's settleDesignNews) before the task is retired. So the retirement ends no credit: the
// row still says version 5, the record owes the issue nothing, and the sweep queues no reconcile
// that would tell the tester that news again. A result that never made the credit final would leave
// the retirement to end it, and version 5 would be news again. The model test cannot pin this
// (TestTheNewsRecordHoldsToWhatTheHolderWasReallyTold): no tester's turn there ends with its result
// while its run stands.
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
}
