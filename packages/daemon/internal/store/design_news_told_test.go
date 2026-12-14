package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// toldRig is a store holding one tree, its root and a child the root's reviewer works, the told
// rows of both, and the reviewer's claim, whose deliveries carry news of the approved design.
type toldRig struct {
	*keptRig
	reviewer supervise.Claim
}

const (
	toldRoot  = "LEGION-400"
	toldChild = "LEGION-401"
)

func newToldRig(t *testing.T) *toldRig {
	t.Helper()
	r := &toldRig{keptRig: newKeptRig(t)}
	r.issue(toldRoot, toldRoot)
	r.issue(toldChild, toldRoot)
	token, err := claim.NewToken("legion", toldChild, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	r.reviewer = supervise.Claim{Token: token, Project: "legion", Tree: toldRoot, Issue: toldChild, Role: claim.RoleReviewer,
		Generation: 1, State: supervise.StateReady}
	if err := r.store.PutClaim(r.ctx, r.reviewer); err != nil {
		t.Fatalf("put the reviewer's claim: %v", err)
	}
	return r
}

// tell writes issue's audience row as holding versions.
func (r *toldRig) tell(issue string, audience record.DesignAudience, versions map[record.DesignStep]int) {
	r.t.Helper()
	encoded, err := json.Marshal(versions)
	if err != nil {
		r.t.Fatal(err)
	}
	r.exec(`insert into design_news_told (issue, audience, versions, told_at) values ($1, $2, $3, $4)
		on conflict (issue, audience, agent) do update set versions = excluded.versions`,
		issue, string(audience), encoded, r.at)
}

// told reads issue's audience row as every reader reads it (the SQL function design_news_told_in,
// record.Postgres.TreeTold): the version of each step it holds with every standing credit counted
// in, and when a write of its versions last touched it.
func (r *toldRig) told(issue string, audience record.DesignAudience) (map[record.DesignStep]int, time.Time) {
	r.t.Helper()
	var encoded []byte
	var at *time.Time
	if err := r.store.Pool().QueryRow(r.ctx, `select versions, told_at from design_news_told_in($3)
		where issue = $1 and audience = $2`, issue, string(audience), toldRoot).Scan(&encoded, &at); err != nil {
		r.t.Fatalf("read the %s row of %s: %v", audience, issue, err)
	}
	var versions map[record.DesignStep]int
	if err := json.Unmarshal(encoded, &versions); err != nil {
		r.t.Fatal(err)
	}
	if at == nil {
		return versions, time.Time{}
	}
	return versions, at.UTC()
}

// wantTold fails the test unless issue's audience row holds versions.
func (r *toldRig) wantTold(why string, issue string, audience record.DesignAudience, versions map[record.DesignStep]int) {
	r.t.Helper()
	if got, _ := r.told(issue, audience); !maps.Equal(got, versions) {
		r.t.Fatalf("%s: the %s row of %s holds %v, want %v", why, audience, issue, got, versions)
	}
}

// newsTask is the reviewer's task carrying news: version 5 of the spec to the child's holder, which
// took version 3, and version 2 of the Verification document to the root's architect, whose row
// knows no version of it and whose review history could not say which
// (record.DeliveryHistoryUnread). Each is rendered in the run the rig records its issues in,
// generation 1 of the issue and of its tree's root (keptRig.issue). Its prompt was acknowledged
// carrying exactly that news, so the delivery holds it as the copy its confirmation credits
// (supervise.Delivery.Carried).
func (r *toldRig) newsTask(id string) supervise.Delivery {
	r.t.Helper()
	news, err := json.Marshal(record.DeliveryNews{Task: "Review the change.", Items: []record.DeliveryNewsItem{
		{Issue: toldChild, Audience: record.AudienceHolder, Step: record.DesignStepSpec, Artifact: "artifact-spec", From: new(3), To: 5,
			Generation: 1, TreeGeneration: 1},
		{Issue: toldRoot, Audience: record.AudienceArchitect, Step: record.DesignStepCriteria, Artifact: "artifact-checks", To: 2,
			Generation: 1, TreeGeneration: 1,
			HistoryUnread: &record.DeliveryHistoryUnread{Reason: "Dispatch failed 3 reads of the document's review history, the last with: 502 BAD_GATEWAY",
				ReadAt: r.at}},
	}})
	if err != nil {
		r.t.Fatal(err)
	}
	return supervise.Delivery{ID: id, Task: "Review the change.\n\nThe approved design changed.", Phase: phase.Reviewing,
		Generation: 1, QueuedAt: r.at, News: news, Carried: news}
}

// seedTold is what the two audiences took before the news: the child's holder spec version 3, and
// the root's architect spec version 5 and no version of the Verification document.
func (r *toldRig) seedTold() {
	r.t.Helper()
	r.tell(toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3})
	r.tell(toldRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 5})
}

// A turn that starts carrying news is what makes its audience have taken it, so the write that
// records the delivery's confirmation is the write that makes its credit: each item's told version
// reads as taken, in that write's own transaction, so a confirmation rolled back credits nothing,
// and one that commits cannot have left the told rows behind. Writing the task before then — the
// queue, and every write while it waits — credits nothing. The delivery is read back carrying the
// news it was written with. The write that records that the turn ran makes the credit final, and
// folds it into the told rows at the confirmation's moment.
func TestAConfirmationRaisesWhatItsNewsToldInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	task := r.newsTask("outbox:7")
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, task); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	r.wantTold("after the queue", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3})

	claims, err := everyStoredClaim(r.ctx, r.store)
	if err != nil {
		t.Fatalf("read the claims back: %v", err)
	}
	var stored record.DeliveryNews
	for _, c := range claims {
		if c.Token == r.reviewer.Token && c.Pending != nil {
			if err := json.Unmarshal(c.Pending.News, &stored); err != nil {
				t.Fatalf("decode the news the stored delivery carries: %v", err)
			}
		}
	}
	if len(stored.Items) != 2 || stored.Task != "Review the change." {
		t.Fatalf("the delivery read back carries %+v, want the news it was written with", stored)
	}
	if stored.Items[0].HistoryUnread != nil || stored.Items[1].HistoryUnread == nil || !stored.Items[1].HistoryUnread.ReadAt.Equal(r.at) ||
		!strings.Contains(stored.Items[1].HistoryUnread.Reason, "502 BAD_GATEWAY") {
		t.Fatalf("the delivery read back carries the items %+v, want the unread history on the architect's item alone, as written", stored.Items)
	}

	confirmed := task
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	refused := errors.New("the transaction that confirms fails after the delivery's write")
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := putDelivery(ctx, tx, r.reviewer.Token, confirmed); err != nil {
			return err
		}
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("the failed confirmation answered %v, want %v", err, refused)
	}
	r.wantTold("after a confirmation its transaction rolled back", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 3})

	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	r.wantTold("after the confirmation", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})
	r.wantTold("after the confirmation", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2})
	if _, at := r.told(toldChild, record.AudienceHolder); !at.Equal(r.at) {
		t.Fatalf("the child's holder row was written at %s before its credit was final, want the seed's moment %s", at, r.at)
	}
	final := confirmed
	final.Ran = true
	if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, final); err != nil {
		t.Fatalf("make the confirmation's credit final: %v", err)
	}
	r.wantTold("after the credit was made final", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})
	if _, at := r.told(toldChild, record.AudienceHolder); !at.Equal(confirmed.ConfirmedAt) {
		t.Fatalf("the child's holder row rose at %s, want the confirmation's moment %s", at, confirmed.ConfirmedAt)
	}
}

// A raise never lowers: a confirmation whose item tells a version below the one the row holds —
// a later delivery's confirmation raised it first — leaves the row where it stands.
func TestAConfirmationNeverLowersAToldVersion(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	r.tell(toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 6})
	confirmed := r.newsTask("outbox:7")
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	r.wantTold("after a confirmation of version 5 over a row at 6", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 6})
}

// A confirmation the machine takes back — a prompt refused busy after a turn of the agent's own
// confirmed it, a late refusal, a turn its process died in — writes the delivery back unconfirmed,
// and the agent never read it, so its credit goes: each item's step reads as the version the row
// held before, unknown where the row knew none. The resend's own confirmation credits it then.
func TestATakenBackConfirmationPutsBackWhatItRaised(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	task := r.newsTask("outbox:7")
	confirmed := task
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	for _, write := range []supervise.Delivery{task, confirmed} {
		if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, write); err != nil {
			t.Fatalf("write the task: %v", err)
		}
	}

	retaken := task
	retaken.ID = "outbox:7-1"
	if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, retaken); err != nil {
		t.Fatalf("take the confirmation back: %v", err)
	}
	r.wantTold("after the confirmation was taken back", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 3})
	r.wantTold("after the confirmation was taken back", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5})

	// The task written again unconfirmed, as every write while it waits is, puts nothing back a
	// second time: the row it replaces holds no confirmation.
	r.tell(toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})
	if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, retaken); err != nil {
		t.Fatalf("write the task again: %v", err)
	}
	r.wantTold("after an unconfirmed write over no confirmation", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5})
}

// What a taken-back confirmation ends is only its own credit: a step that rose past the item's
// version since — a raise or another credit folded in — keeps what it holds, since the session
// holding the issue took that version from somebody else.
func TestATakenBackConfirmationKeepsAVersionRaisedPastWhatItTold(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	task := r.newsTask("outbox:7")
	confirmed := task
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	for _, write := range []supervise.Delivery{task, confirmed} {
		if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, write); err != nil {
			t.Fatalf("write the task: %v", err)
		}
	}
	r.tell(toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 6})

	if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, task); err != nil {
		t.Fatalf("take the confirmation back: %v", err)
	}
	r.wantTold("after the confirmation was taken back over a later raise", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 6})
}

// A take-back writes no told row, so a write of the same row by another transaction — here the
// fill of the Verification document's version, as the reconcile writes one
// (record.Postgres.FillTold) — neither holds it up nor is lost to it. The fold of a final credit
// does write the row, and computes it from the row it locks, never from a read before that lock
// (design_news_folded): the fill that commits while the fold waits for the row's lock is kept, and
// the fold still takes the spec from the version the row held to the version the credit told. The
// fold is started while the other transaction holds the row, and that transaction commits only
// once Postgres shows the fold waiting on it, so the two always meet in this order.
func TestAFoldKeepsAWriteOfTheSameRowThatCommitsWhileItWaits(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	task := r.newsTask("outbox:7")
	confirmed := task
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	for _, write := range []supervise.Delivery{task, confirmed} {
		if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, write); err != nil {
			t.Fatalf("write the task: %v", err)
		}
	}
	r.wantTold("after the confirmation", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})

	fill, err := r.store.Pool().BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the fill: %v", err)
	}
	defer func() { _ = fill.Rollback(r.ctx) }()
	var fillPID int
	if err := fill.QueryRow(r.ctx, `select pg_backend_pid()`).Scan(&fillPID); err != nil {
		t.Fatalf("read the fill's backend: %v", err)
	}
	if _, err := fill.Exec(r.ctx, `insert into design_news_told (issue, audience, versions, told_at)
		values ($1, 'holder', '{"criteria": 2}', $2)
		on conflict (issue, audience, agent) do update set versions = excluded.versions || design_news_told.versions`, toldChild, r.at); err != nil {
		t.Fatalf("fill the child's holder row: %v", err)
	}

	// The take-back and the second confirmation land while the fill still holds the row.
	if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, task); err != nil {
		t.Fatalf("take the confirmation back while the fill holds the row: %v", err)
	}
	if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, confirmed); err != nil {
		t.Fatalf("confirm the task again while the fill holds the row: %v", err)
	}

	final := confirmed
	final.Ran = true
	folded := make(chan error, 1)
	go func() { folded <- r.store.PutDelivery(r.ctx, r.reviewer.Token, final) }()
	waitedOn := false
	for deadline := time.Now().Add(30 * time.Second); !waitedOn && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := r.store.Pool().QueryRow(r.ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`,
			fillPID).Scan(&waitedOn); err != nil {
			t.Fatalf("read whether the fold waits on the fill: %v", err)
		}
	}
	if !waitedOn {
		t.Fatal("the fold never waited on the fill's lock of the child's holder row, so the two did not meet")
	}
	if err := fill.Commit(r.ctx); err != nil {
		t.Fatalf("commit the fill: %v", err)
	}
	if err := <-folded; err != nil {
		t.Fatalf("make the credit final: %v", err)
	}
	if err := r.store.RetireDelivery(r.ctx, r.reviewer, final.ID); err != nil {
		t.Fatalf("retire the task: %v", err)
	}
	r.wantTold("after a fold that waited on a fill of the same row", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2})
}

// A delivery retired without a confirmation — its phase moved on, it was replaced, or it was left
// with nothing to say — was never read, so it raises nothing: the news stays owed, and the next
// start or the reconcile tells it.
func TestARetirementRaisesNothing(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	task := r.newsTask("outbox:7")
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, task); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	if err := r.store.RetireDelivery(r.ctx, r.reviewer, task.ID); err != nil {
		t.Fatalf("retire the task: %v", err)
	}
	r.wantTold("after the retirement", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3})
	r.wantTold("after the retirement", toldRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 5})
}

// A confirmed delivery is written again whenever the machine owed a write and makes it at its next
// decision. That write carries the same credit, so it changes nothing the first write did not.
func TestASecondConfirmedWriteRaisesNothingAgain(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	confirmed := r.newsTask("outbox:7")
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	r.wantTold("after the confirmation", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})

	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
		t.Fatalf("write the confirmed task again: %v", err)
	}
	r.wantTold("after the confirmed task was written again", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5})
	r.wantTold("after the confirmed task was written again", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2})
}

// The confirmation raises the copy of the news the prompt its turn answers carried
// (supervise.Delivery.Carried), never the news the delivery holds now: a send since that prompt —
// a restart's, or a resend Oh My Pi answered busy — rendered the news again at a version a person
// approved since, and the turn that starts is the earlier prompt's, which said nothing of it. So
// the version the prompt carried is taken, and the later one stays owed. A delivery whose copy is
// empty — no prompt of it was ever acknowledged — raises nothing at all.
func TestAConfirmationRaisesWhatItsPromptCarriedAndNotWhatTheTaskSaysNow(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	task := r.newsTask("outbox:7")
	var earlier record.DeliveryNews
	if err := json.Unmarshal(task.News, &earlier); err != nil {
		t.Fatal(err)
	}
	earlier.Items[0].To = 4
	carried, err := json.Marshal(earlier)
	if err != nil {
		t.Fatal(err)
	}
	task.Carried = carried
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, task); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	confirmed := task
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	r.wantTold("after a confirmation whose prompt carried version 4", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 4})

	r.seedTold()
	unacknowledged := r.newsTask("outbox:8")
	unacknowledged.Carried = nil
	if err := r.store.RetireDelivery(r.ctx, r.reviewer, confirmed.ID); err != nil {
		t.Fatalf("retire the first task: %v", err)
	}
	r.seedTold()
	unacknowledged.ConfirmedAt = r.at.Add(2 * time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, unacknowledged); err != nil {
		t.Fatalf("confirm a task no acknowledged prompt carried: %v", err)
	}
	r.wantTold("after a confirmation of a task no acknowledged prompt carried", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 3})
}

// A confirmed delivery retired while its credit is not final — a newer task took its place while
// its turn ran, or its turn ended with no result the daemon was waiting on — ends that credit with
// its row, in the retirement's own transaction: the result of that turn, a provider error among
// them, now answers a task the claim no longer holds. A confirmed delivery whose turn's result said
// the turn ran (supervise.Delivery.Ran) folded its credit into the told rows when that was written,
// and its retirement takes nothing back.
func TestARetirementOfAConfirmedTaskGivesBackWhatItsTurnHasNotMadeFinal(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	confirmed := r.newsTask("outbox:7")
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	r.wantTold("after the confirmation", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})
	if err := r.store.RetireDelivery(r.ctx, r.reviewer, confirmed.ID); err != nil {
		t.Fatalf("retire the task: %v", err)
	}
	r.wantTold("after the retirement of a confirmed task still holding its copy", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 3})
	r.wantTold("after the retirement of a confirmed task still holding its copy", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5})

	final := r.newsTask("outbox:8")
	final.ConfirmedAt = r.at.Add(2 * time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, final); err != nil {
		t.Fatalf("confirm the second task: %v", err)
	}
	final.Ran = true
	if err := r.store.PutDelivery(r.ctx, r.reviewer.Token, final); err != nil {
		t.Fatalf("make the second task's credit final: %v", err)
	}
	if err := r.store.RetireDelivery(r.ctx, r.reviewer, final.ID); err != nil {
		t.Fatalf("retire the second task: %v", err)
	}
	r.wantTold("after the retirement of a confirmed task whose turn's result came", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5})
}

// agentRecord is the holder record of agent on the rig's child as every reader reads it (the SQL
// function design_news_told_in), with the credits that stand counted in, and as its row holds it,
// with only what was folded: the version of the spec each says the agent took.
func (r *toldRig) agentRecord(agent claim.Agent) (read, stored int) {
	r.t.Helper()
	if err := r.store.Pool().QueryRow(r.ctx, `select coalesce((told.versions ->> 'spec')::int, -1),
			coalesce((select (stored.versions ->> 'spec')::int from design_news_told stored
				where stored.issue = told.issue and stored.audience = told.audience and stored.agent = told.agent), -1)
		from design_news_told_in($1) told where told.issue = $2 and told.audience = 'holder' and told.agent = $3`,
		toldRoot, toldChild, string(agent)).Scan(&read, &stored); err != nil {
		r.t.Fatalf("read the record of %s: %v", agent, err)
	}
	return read, stored
}

// Each agent owns its own record. Agents p and q hold steps of the rig's child, each with a record
// at version 3 of the spec. A task on p's claim tells p version 5 and a task on q's claim tells q
// version 4, each item naming its own agent (record.DeliveryNewsItem.Agent). Each confirmation's
// standing credit raises its own agent's record, a take-back of q's puts q's record back and leaves
// p's, and each turn's result folds its credit into its own agent's row. The fold grouped by issue
// and audience lands both credits on one row and raises neither agent's own.
func TestAConfirmationRaisesOnlyTheRecordOfItsOwnAgent(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	claims := map[claim.Agent]supervise.Claim{}
	for _, agent := range []claim.Agent{"p", "q"} {
		token, err := claim.AgentToken("legion", toldChild, agent)
		if err != nil {
			t.Fatal(err)
		}
		claims[agent] = supervise.Claim{Token: token, Project: "legion", Tree: toldRoot, Issue: toldChild, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateReady, Session: "ses-" + string(agent)}
		if err := r.store.PutClaim(r.ctx, claims[agent]); err != nil {
			t.Fatalf("put the claim of %s: %v", agent, err)
		}
		r.exec(`insert into design_news_told (issue, audience, agent, session, versions, told_at) values ($1, 'holder', $2, $3, '{"spec": 3}', $4)`,
			toldChild, string(agent), "ses-"+string(agent), r.at)
	}
	task := func(agent claim.Agent, to int) supervise.Delivery {
		news, err := json.Marshal(record.DeliveryNews{Task: "Work the step.", Items: []record.DeliveryNewsItem{
			{Issue: toldChild, Audience: record.AudienceHolder, Agent: agent, Step: record.DesignStepSpec, Artifact: "artifact-spec",
				From: new(3), To: to, Generation: 1, TreeGeneration: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		return supervise.Delivery{ID: "outbox:" + string(agent), Task: "Work the step.\n\nThe approved design changed.", Phase: phase.Step,
			Generation: 1, QueuedAt: r.at, News: news, Carried: news, ConfirmedAt: r.at.Add(time.Minute)}
	}
	want := func(when string, agent claim.Agent, read, stored int) {
		t.Helper()
		if gotRead, gotStored := r.agentRecord(agent); gotRead != read || gotStored != stored {
			t.Fatalf("%s: the record of %s reads version %d and holds %d, want %d and %d", when, agent, gotRead, gotStored, read, stored)
		}
	}
	toP, toQ := task("p", 5), task("q", 4)
	for agent, d := range map[claim.Agent]supervise.Delivery{"p": toP, "q": toQ} {
		if err := r.store.PutClaimAndDelivery(r.ctx, claims[agent], d); err != nil {
			t.Fatalf("confirm the task of %s: %v", agent, err)
		}
	}
	want("after both confirmations", "p", 5, 3)
	want("after both confirmations", "q", 4, 3)

	takenBack := toQ
	takenBack.ConfirmedAt = time.Time{}
	if err := r.store.PutDelivery(r.ctx, claims["q"].Token, takenBack); err != nil {
		t.Fatalf("take q's confirmation back: %v", err)
	}
	want("after q's take-back", "p", 5, 3)
	want("after q's take-back", "q", 3, 3)

	for agent, d := range map[claim.Agent]supervise.Delivery{"p": toP, "q": toQ} {
		d.Ran = true
		if err := r.store.PutDelivery(r.ctx, claims[agent].Token, d); err != nil {
			t.Fatalf("make the credit of %s final: %v", agent, err)
		}
	}
	want("after both turns' results", "p", 5, 5)
	want("after both turns' results", "q", 4, 4)
}

// A delivery's mark that its turn ran (supervise.Delivery.Ran, the carried_ran column) is written at
// every clean result of a task, news of the approved design or none, so a confirmed delivery that
// holds no copy (supervise.Delivery.Carried empty) holds it too: a task that carried no news, and
// one whose news no acknowledged prompt carried. The mark round-trips through the result's own
// write of it (MarkDeliveryRan), both writes of a delivery, alone and with its claim, and both
// reads of a claim, the read after a refused claim write (ReadClaim) and a daemon start's
// (Claims). It changes no design-news credit: no told row (design_news_told) and no standing
// credit (design_news_standing), here the reviewer's confirmed news task's, differs from before
// the delivery's confirmation, after the confirmation, each write of the mark and the retirement
// of the delivery, since a standing credit needs a copy and a write of the mark folds only a copy
// (settleDesignNews).
func TestARanMarkOnADeliveryWithNoCopy(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	standing := r.newsTask("outbox:7")
	standing.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, standing); err != nil {
		t.Fatalf("confirm the reviewer's news task: %v", err)
	}
	token, err := claim.NewToken("legion", toldChild, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	implementer := supervise.Claim{Token: token, Project: "legion", Tree: toldRoot, Issue: toldChild, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking}
	if err := r.store.PutClaim(r.ctx, implementer); err != nil {
		t.Fatalf("put the implementer's claim: %v", err)
	}
	// credits is every told row as the table holds it and every standing credit, each as one text.
	credits := func() (told, standing string) {
		t.Helper()
		if err := r.store.Pool().QueryRow(r.ctx, `select
			(select coalesce(jsonb_agg(to_jsonb(row) order by row.issue, row.audience, row.agent), '[]'::jsonb)::text from design_news_told row),
			(select coalesce(jsonb_agg(to_jsonb(credit) order by credit.claim_token, credit.confirmed_at), '[]'::jsonb)::text from design_news_standing() credit)`).
			Scan(&told, &standing); err != nil {
			t.Fatalf("read the told rows and the standing credits: %v", err)
		}
		return told, standing
	}
	toldBefore, standingBefore := credits()
	if standingBefore == "[]" {
		t.Fatal("fixture: no credit stands, want the reviewer's confirmed news task's")
	}
	wantNoCreditChanged := func(after string) {
		t.Helper()
		if told, standing := credits(); told != toldBefore || standing != standingBefore {
			t.Fatalf("after %s the told rows are %s and the standing credits %s, want them as they were: %s and %s",
				after, told, standing, toldBefore, standingBefore)
		}
	}
	// wantReadBack is the implementer's pending delivery as both reads of the claim read it: d's,
	// confirmed when d is, marked as its turn ran, and holding no copy.
	wantReadBack := func(after string, d supervise.Delivery) {
		t.Helper()
		read, found, err := r.store.ReadClaim(r.ctx, token)
		if err != nil || !found {
			t.Fatalf("after %s the read of the claim answered found=%t, %v", after, found, err)
		}
		claims, err := r.store.EveryClaimOfProject(r.ctx, "legion")
		if err != nil {
			t.Fatalf("after %s the daemon start's read of the claims: %v", after, err)
		}
		booted := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Token == token })
		if booted < 0 {
			t.Fatalf("after %s the daemon start's read holds no claim %s", after, token)
		}
		for where, p := range map[string]*supervise.Delivery{"the read of the claim": read.Pending, "the daemon start's read": claims[booted].Pending} {
			if p == nil || p.ID != d.ID || !p.ConfirmedAt.Equal(d.ConfirmedAt) || p.Ran != d.Ran || len(p.Carried) != 0 {
				t.Fatalf("after %s %s holds the delivery %+v, want %s confirmed at %s with Ran %t and no copy", after, where, p, d.ID, d.ConfirmedAt, d.Ran)
			}
		}
	}

	for _, task := range []struct {
		name string
		news []byte
	}{
		{"a task with no news", nil},
		{"a task whose news no acknowledged prompt carried", r.newsTask("outbox:8").News},
	} {
		d := supervise.Delivery{ID: "outbox:20-" + strings.ReplaceAll(task.name, " ", "-"), Task: "Implement the plan.", Phase: phase.Implementing,
			Generation: 1, QueuedAt: r.at, News: task.news, ConfirmedAt: r.at.Add(2 * time.Minute)}
		if err := r.store.PutClaimAndDelivery(r.ctx, implementer, d); err != nil {
			t.Fatalf("%s: confirm it: %v", task.name, err)
		}
		wantReadBack(task.name+"'s confirmation", d)
		wantNoCreditChanged(task.name + "'s confirmation")

		d.Ran = true
		if err := r.store.MarkDeliveryRan(r.ctx, token, d.ID); err != nil {
			t.Fatalf("%s: mark its turn's clean result: %v", task.name, err)
		}
		wantReadBack(task.name+"'s mark, written by its result", d)
		wantNoCreditChanged(task.name + "'s mark, written by its result")
		if err := r.store.PutDelivery(r.ctx, token, d); err != nil {
			t.Fatalf("%s: write its turn's clean result: %v", task.name, err)
		}
		wantReadBack(task.name+"'s mark, written alone", d)
		wantNoCreditChanged(task.name + "'s mark, written alone")
		if err := r.store.PutClaimAndDelivery(r.ctx, implementer, d); err != nil {
			t.Fatalf("%s: write it with its claim: %v", task.name, err)
		}
		wantReadBack(task.name+"'s mark, written with its claim", d)
		wantNoCreditChanged(task.name + "'s mark, written with its claim")

		if err := r.store.RetireDelivery(r.ctx, implementer, d.ID); err != nil {
			t.Fatalf("%s: retire it: %v", task.name, err)
		}
		if read, found, err := r.store.ReadClaim(r.ctx, token); err != nil || !found || read.Pending != nil {
			t.Fatalf("%s: after its retirement the claim reads %+v (found %t, %v), want it holding no delivery", task.name, read.Pending, found, err)
		}
		wantNoCreditChanged(task.name + "'s retirement")
	}
	r.wantTold("after the marks and the retirements", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})
	r.wantTold("after the marks and the retirements", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2})
}

// The result's own write of the mark (MarkDeliveryRan) makes a confirmed delivery's credit final,
// as a write of the whole delivery holding Ran does: it sets the mark, keeps the row otherwise as
// it was, its copy with it, and folds that copy into the told rows at the confirmation's moment, so
// no credit stands on the row any more and the retirement after it takes nothing back. Made a
// second time, as Machine.write makes a write the claim-write bound cut short again, it changes
// nothing more.
func TestMarkDeliveryRanMakesTheCreditOfTheCopyFinal(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	confirmed := r.newsTask("outbox:7")
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	r.wantTold("after the confirmation", toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})
	if _, at := r.told(toldChild, record.AudienceHolder); !at.Equal(r.at) {
		t.Fatalf("fixture: the child's holder row was written at %s before its credit was final, want the seed's moment %s", at, r.at)
	}
	standing := func() int {
		t.Helper()
		var n int
		if err := r.store.Pool().QueryRow(r.ctx, `select count(*) from design_news_standing() where claim_token = $1`,
			string(r.reviewer.Token)).Scan(&n); err != nil {
			t.Fatalf("read the reviewer's standing credits: %v", err)
		}
		return n
	}
	if n := standing(); n != 1 {
		t.Fatalf("fixture: %d credits stand on the reviewer's row, want its confirmation's", n)
	}

	for _, write := range []string{"the mark", "the mark made again"} {
		if err := r.store.MarkDeliveryRan(r.ctx, r.reviewer.Token, confirmed.ID); err != nil {
			t.Fatalf("%s: %v", write, err)
		}
		read, found, err := r.store.ReadClaim(r.ctx, r.reviewer.Token)
		if err != nil || !found {
			t.Fatalf("after %s the read of the claim answered found=%t, %v", write, found, err)
		}
		if p := read.Pending; p == nil || p.ID != confirmed.ID || p.Task != confirmed.Task || !p.ConfirmedAt.Equal(confirmed.ConfirmedAt) ||
			!p.Ran || len(p.Carried) == 0 || len(p.News) == 0 {
			t.Fatalf("after %s the row holds %+v, want %s as it was confirmed, its copy kept, and Ran", write, p, confirmed.ID)
		}
		if n := standing(); n != 0 {
			t.Fatalf("after %s %d credits stand on the reviewer's row, want none: the credit is final", write, n)
		}
		r.wantTold("after "+write, toldChild, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5})
		r.wantTold("after "+write, toldRoot, record.AudienceArchitect,
			map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2})
		if _, at := r.told(toldChild, record.AudienceHolder); !at.Equal(confirmed.ConfirmedAt) {
			t.Fatalf("after %s the child's holder row rose at %s, want the confirmation's moment %s", write, at, confirmed.ConfirmedAt)
		}
	}

	if err := r.store.RetireDelivery(r.ctx, r.reviewer, confirmed.ID); err != nil {
		t.Fatalf("retire the task: %v", err)
	}
	r.wantTold("after the retirement of a task its result marked", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 5})
	r.wantTold("after the retirement of a task its result marked", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5, record.DesignStepCriteria: 2})
}

// The mark is fenced on the delivery's id, as the retirement is (fencedRefusal). A row that holds
// no delivery — the store retired it before the result came — answers supervise.ErrNoSuchDelivery
// and still holds none: the task is never written back. A row that holds another delivery — a
// rotation of the id committed after its answer was lost — answers supervise.ErrOtherDelivery,
// naming both ids, which is not ErrNoSuchDelivery, and is left as it was: the other delivery
// unmarked and its credit standing, so its retirement gives that credit back.
func TestMarkDeliveryRanIsFencedOnTheDeliveryID(t *testing.T) {
	t.Parallel()
	r := newToldRig(t)
	r.seedTold()
	pending := func(after string) *supervise.Delivery {
		t.Helper()
		read, found, err := r.store.ReadClaim(r.ctx, r.reviewer.Token)
		if err != nil || !found {
			t.Fatalf("after %s the read of the claim answered found=%t, %v", after, found, err)
		}
		return read.Pending
	}

	err := r.store.MarkDeliveryRan(r.ctx, r.reviewer.Token, "outbox:7")
	if !errors.Is(err, supervise.ErrNoSuchDelivery) || errors.Is(err, supervise.ErrOtherDelivery) {
		t.Fatalf("the mark over a row with no delivery = %v, want supervise.ErrNoSuchDelivery alone", err)
	}
	if p := pending("the mark over a row with no delivery"); p != nil {
		t.Fatalf("the mark over a row with no delivery left it holding %+v, want none: the retired task is not written back", p)
	}
	r.wantTold("after the mark over a row with no delivery", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 3})

	rotated := r.newsTask("outbox:7-1")
	rotated.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, r.reviewer, rotated); err != nil {
		t.Fatalf("confirm the rotated delivery: %v", err)
	}
	err = r.store.MarkDeliveryRan(r.ctx, r.reviewer.Token, "outbox:7")
	if !errors.Is(err, supervise.ErrOtherDelivery) || errors.Is(err, supervise.ErrNoSuchDelivery) {
		t.Fatalf("the mark over a row holding another delivery = %v, want supervise.ErrOtherDelivery alone", err)
	}
	for _, id := range []string{"outbox:7", rotated.ID} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("the refusal does not name %s: %v", id, err)
		}
	}
	if p := pending("the mark over a row holding another delivery"); p == nil || p.ID != rotated.ID || p.Ran ||
		!p.ConfirmedAt.Equal(rotated.ConfirmedAt) || len(p.Carried) == 0 {
		t.Fatalf("the mark over a row holding another delivery left it holding %+v, want %s as it was confirmed and unmarked", p, rotated.ID)
	}
	if err := r.store.RetireDelivery(r.ctx, r.reviewer, rotated.ID); err != nil {
		t.Fatalf("retire the rotated delivery: %v", err)
	}
	r.wantTold("after the retirement of the delivery the refused mark left unmarked", toldChild, record.AudienceHolder,
		map[record.DesignStep]int{record.DesignStepSpec: 3})
	r.wantTold("after the retirement of the delivery the refused mark left unmarked", toldRoot, record.AudienceArchitect,
		map[record.DesignStep]int{record.DesignStepSpec: 5})
}
