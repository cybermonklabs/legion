package daemon

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	newsRoot     = "LEGION-500"
	newsReviewed = "LEGION-501"
	newsTested   = "LEGION-502"
	newsAdmitted = "LEGION-503"
)

// newsRig is one tree on the record store of a database of its own, gated on its spec by the
// deployment and on its Verification document by its root's registration, and the daemon's answer
// to supervise's Deps.DesignNews over it (workflowRuntime.designNews).
type newsRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	runtime *workflowRuntime
}

func newNewsRig(t *testing.T) *newsRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	r := &newsRig{t: t, ctx: context.Background(), pool: pool, records: records,
		runtime: &workflowRuntime{pool: pool, records: records, gatedSteps: []record.DesignStep{record.DesignStepSpec}}}
	root := newsRoot
	for i, member := range []struct {
		key   string
		phase phase.Phase
	}{{newsRoot, phase.Implementing}, {newsReviewed, phase.Reviewing}, {newsTested, phase.Testing}, {newsAdmitted, phase.Admitted}} {
		issue := record.Issue{Key: member.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: heldTaskProject, Tree: newsRoot, Title: member.key, Phase: member.phase, Generation: 1, Status: "in_progress",
			Rank: string(rune('A' + i)), LastDispatchSeq: 1}
		if member.key != newsRoot {
			issue.Parent = &root
		}
		putOutboxIssue(t, pool, records, issue)
		r.inTx(func(tx pgx.Tx) error { return citeNewsFixture(r.ctx, tx, member.key, newsRoot) })
	}
	// The spec stands approved at version 5, the version Dispatch recorded last, and the
	// Verification document at version 4.
	r.gate(record.DesignStepSpec, "artifact-spec", 5, 5)
	r.gate(record.DesignStepCriteria, "artifact-checks", 4, 4)
	r.inTx(func(tx pgx.Tx) error {
		for _, told := range []struct {
			issue    string
			audience record.DesignAudience
			versions map[record.DesignStep]int
		}{
			{newsRoot, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 3, record.DesignStepCriteria: 2}},
			{newsRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 3, record.DesignStepCriteria: 4}},
			{newsReviewed, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 5}},
			{newsTested, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 4}},
		} {
			if err := records.RaiseTold(r.ctx, tx, told.issue, told.audience, "", raisedTo(told.versions), time.Now()); err != nil {
				return err
			}
		}
		if err := records.SettleOpening(r.ctx, tx, newsRoot, record.AudienceHolder, "", true); err != nil {
			return err
		}
		// What changed in the spec from version 3 to 5 is recorded; from 4 to 5 is not yet.
		return records.PutDesignChanges(r.ctx, tx, record.DesignChanges{
			VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 3, To: 5}, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Design", Change: "changed"}},
			Blocks:   []record.BlockChange{{ID: "r2", Type: "requirement", Change: "changed"}}, ReadAt: time.Now()})
	})
	return r
}

func (r *newsRig) inTx(write func(pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(_ context.Context, tx pgx.Tx) error { return write(tx) }); err != nil {
		r.t.Fatalf("write the record: %v", err)
	}
}

// gate writes the root's row of step: document artifact at version latest, approved at approved.
func (r *newsRig) gate(step record.DesignStep, artifact string, latest, approved int) {
	r.t.Helper()
	seq := int64(30)
	if step == record.DesignStepSpec {
		seq = 31
	}
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: newsRoot, Step: step, ArtifactID: artifact,
			LatestVersion: latest, ApprovedVersion: new(approved), ApprovedMark: record.EventMark{Seq: seq}, EverOpened: true}); err != nil {
			return err
		}
		return seedNewsApproval(r.ctx, tx, newsRoot, artifact, step, approved)
	})
}

// send is the daemon's answer for a phase task to issue's claim of role carrying news.
func (r *newsRig) send(issue string, role claim.Role, news record.DeliveryNews) (string, *record.DeliveryNews) {
	r.t.Helper()
	return r.sendAs(issue, role, news, false)
}

// sendAlone is the daemon's answer for a task queued for news alone (supervise.Delivery.NewsOnly)
// to issue's claim of role.
func (r *newsRig) sendAlone(issue string, role claim.Role, news record.DeliveryNews) (string, *record.DeliveryNews) {
	r.t.Helper()
	return r.sendAs(issue, role, news, true)
}

// sendAs is the daemon's answer for a delivery to issue's claim of role carrying news, queued for
// that news alone where newsOnly says so.
func (r *newsRig) sendAs(issue string, role claim.Role, news record.DeliveryNews, newsOnly bool) (string, *record.DeliveryNews) {
	r.t.Helper()
	encoded, err := json.Marshal(news)
	if err != nil {
		r.t.Fatal(err)
	}
	c := supervise.Claim{Token: mustClaimToken(r.t, issue, role), Project: "legion", Tree: newsRoot, Issue: issue, Role: role}
	task, carried, err := r.runtime.designNews(r.ctx, c, supervise.Delivery{ID: "outbox:9", Task: "queued text", News: encoded, NewsOnly: newsOnly})
	if err != nil {
		r.t.Fatalf("the news the task to %s carries: %v", issue, err)
	}
	if carried == nil {
		return task, nil
	}
	var decoded record.DeliveryNews
	if err := json.Unmarshal(carried, &decoded); err != nil {
		r.t.Fatalf("decode the news the task to %s still carries: %v", issue, err)
	}
	return task, &decoded
}

// newsItem is the news of version to of step's document to issue's audience, which took from,
// rendered in the run every rig here records its issues in: generation 1 of the issue and of its
// tree's root.
func newsItem(issue string, audience record.DesignAudience, step record.DesignStep, artifact string, from, to int) record.DeliveryNewsItem {
	return record.DeliveryNewsItem{Issue: issue, Audience: audience, Step: step, Artifact: artifact, From: new(from), To: to,
		Generation: 1, TreeGeneration: 1}
}

// A held delivery keeps only the exact approved items its worker still needs. A later draft
// cannot replace one of those items or change the meaning of a pending historical opening.
func TestTheNewsATaskCarriesIsWhatTheRecordSaysAtItsSend(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	const ownText = "Implement the plan. Issue: LEGION-500. Phase: implementing."
	standing := newsItem(newsRoot, record.AudienceHolder, record.DesignStepSpec, "artifact-spec", 3, 5)
	approvedPast := newsItem(newsRoot, record.AudienceHolder, record.DesignStepCriteria, "artifact-checks", 2, 3)
	implementer := record.DeliveryNews{Task: ownText, Items: []record.DeliveryNewsItem{standing, approvedPast},
		Openings: []record.DeliveryOpening{{Issue: newsRoot, Audience: record.AudienceHolder}}}

	task, carried := r.send(newsRoot, claim.RoleImplementer, implementer)

	if !strings.HasPrefix(task, ownText+"\n\nDesign approval opened work on LEGION-500.") {
		t.Fatalf("task = %q, want its own text followed by the pending opening", task)
	}
	for _, want := range []string{"version 5, since version 3, which your phase last took", `"Design" changed`, `"r2" changed`} {
		if !strings.Contains(task, want) {
			t.Fatalf("task = %q, want the standing spec item rendered with its recorded change set (%q)", task, want)
		}
	}
	if strings.Contains(task, "artifact-checks") {
		t.Fatalf("task = %q, want no word of the Verification document item the gate has approved past", task)
	}
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{standing}) || len(carried.Openings) != 1 {
		t.Fatalf("the task still carries %+v, want the standing spec item and the opening alone", carried)
	}
	var queued int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = 'design_changes' and issue = $1`, newsRoot).Scan(&queued); err != nil {
		t.Fatalf("count the design_changes rows: %v", err)
	}
	if queued != 1 {
		t.Fatalf("design_changes rows after a send that dropped an item = %d, want one for the tree", queued)
	}

	// The reviewer's holder already took version 5, so a task queued for that news alone is left
	// with nothing to say.
	reviewer := record.DeliveryNews{
		Items: []record.DeliveryNewsItem{newsItem(newsReviewed, record.AudienceHolder, record.DesignStepSpec, "artifact-spec", 3, 5)}}
	if task, carried := r.sendAlone(newsReviewed, claim.RoleReviewer, reviewer); task != "" || carried != nil {
		t.Fatalf("the reviewer's news-only task = %q carrying %+v, want nothing left to say", task, carried)
	}

	// The tester's pair, from version 4 to 5, has no change set recorded yet: its phase start is
	// sent as its own text, carrying no news, and the item stays owed for a later start.
	const testerText = "Test the change. Issue: LEGION-502. Phase: testing."
	tester := record.DeliveryNews{Task: testerText,
		Items: []record.DeliveryNewsItem{newsItem(newsTested, record.AudienceHolder, record.DesignStepSpec, "artifact-spec", 4, 5)}}
	if task, carried := r.send(newsTested, claim.RoleTester, tester); task != testerText || carried != nil {
		t.Fatalf("the tester's task = %q carrying %+v, want its own text alone and no news", task, carried)
	}

	// The draft is not a new approval and does not change the held opening credit.
	r.gate(record.DesignStepSpec, "artifact-spec", 6, 5)

	task, carried = r.send(newsRoot, claim.RoleImplementer, implementer)

	if !strings.HasPrefix(task, ownText+"\n\nDesign approval opened work on LEGION-500.") ||
		!strings.Contains(task, "version 5, since version 3") || strings.Contains(task, "version 6") {
		t.Fatalf("task = %q, want the same opening and approved change, no draft", task)
	}
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{standing}) || len(carried.Openings) != 1 {
		t.Fatalf("the task still carries %+v, want the standing spec item and opening", carried)
	}
	// Every later send dropped an item too, and none queued a second reconcile beside the one still
	// to run.
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = 'design_changes'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("design_changes rows after every send = %d (%v), want the one still to run", queued, err)
	}
}

// An item whose told row knows no version of its step carries no earlier version. At its send, an
// item that carries no unread review history either (record.DeliveryNewsItem.HistoryUnread) is read
// as a start reads the record: it is dropped, as one whose change set is not recorded is, until the
// reconcile has recorded its review history unread (record.DesignHistoryUnread), and the send
// queues its tree's reconcile, which asks the history again. An unread row recorded while that
// reconcile is still to run tells nothing either, since the reconcile replaces it. Once the
// reconcile has run and the history stands unread, the item stands: the text says the version the
// holder last took could not be read, and why, never that the version is a first approval, and the
// delivery goes on carrying the item with no earlier version and that unread history.
func TestAnItemWhoseReviewHistoryIsRecordedUnreadIsSentSoAndOneNotYetReadIsDropped(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update design_news_told set versions = '{}'::jsonb where issue = $1 and audience = 'architect'`, newsRoot)
		return err
	})
	const ownerText = "Review the changed design."
	unknown := record.DeliveryNewsItem{Issue: newsRoot, Audience: record.AudienceArchitect, Step: record.DesignStepSpec, Artifact: "artifact-spec", To: 5}
	owner := record.DeliveryNews{Task: ownerText, Items: []record.DeliveryNewsItem{unknown}}

	if task, carried := r.send(newsRoot, claim.RoleArchitect, owner); task != ownerText || carried != nil {
		t.Fatalf("owner's task before the history read = %q carrying %+v, want its own text only", task, carried)
	}
	var queued int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = 'design_changes' and issue = $1`, newsRoot).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("design_changes rows after the send dropped the item = %d (%v), want one for the tree", queued, err)
	}

	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutDesignHistoryUnread(r.ctx, tx, record.DesignHistoryUnread{
			DesignHistoryQuestion: record.DesignHistoryQuestion{ArtifactID: "artifact-spec", To: 5}, ReadAt: time.Now(),
			Reason: "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 BAD_GATEWAY"})
	})
	if task, carried := r.send(newsRoot, claim.RoleArchitect, owner); task != ownerText || carried != nil {
		t.Fatalf("owner's task with another read queued = %q carrying %+v, want its own text only", task, carried)
	}

	// The reconcile runs and finishes, its last attempt leaving the history unread.
	if _, err := r.pool.Exec(r.ctx, `delete from outbox where kind = 'design_changes' and issue = $1`, newsRoot); err != nil {
		t.Fatalf("finish the tree's reconcile: %v", err)
	}
	task, carried := r.send(newsRoot, claim.RoleArchitect, owner)
	for _, want := range []string{ownerText + "\n\n", "version 5, since a version the daemon could not read", "502 BAD_GATEWAY"} {
		if !strings.Contains(task, want) {
			t.Fatalf("the tester's task with its history recorded unread = %q, want it to say %q", task, want)
		}
	}
	if strings.Contains(task, "first approved version") {
		t.Fatalf("the tester's task = %q, want no first approval: the history was not read", task)
	}
	if carried == nil || len(carried.Items) != 1 || carried.Items[0].From != nil || carried.Items[0].HistoryUnread == nil ||
		!strings.Contains(carried.Items[0].HistoryUnread.Reason, "502 BAD_GATEWAY") {
		t.Fatalf("the tester's task still carries %+v, want the item with no earlier version and the unread history it takes on", carried)
	}
}

// An item a delivery carries with its review history unread is told by what it carries at every
// send, never by whether the record still holds that history unread: a reconcile pending to read
// it again holds back what a start attaches, not what a delivery already carries, so a re-send
// tells the reason it was attached with. Once the told row has come to know a version of the step,
// the item is re-keyed to it; while that pair's change set is not recorded, the item is still told
// as unread, and once it is, as that pair, and the delivery goes on carrying the item from that
// version with no unread history.
func TestAResendTellsAnItemByTheUnreadHistoryItCarriesUntilItsPairIsRecorded(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update design_news_told set versions = '{}'::jsonb where issue = $1 and audience = 'architect'`, newsRoot)
		return err
	})
	const ownerText = "Review the changed design."
	const reason = "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 BAD_GATEWAY"
	attached := record.DeliveryNewsItem{Issue: newsRoot, Audience: record.AudienceArchitect, Step: record.DesignStepSpec, Artifact: "artifact-spec", To: 5,
		Generation: 1, TreeGeneration: 1,
		HistoryUnread: &record.DeliveryHistoryUnread{Reason: reason, ReadAt: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)}}
	owner := record.DeliveryNews{Task: ownerText, Items: []record.DeliveryNewsItem{attached}}
	unreadWords := strconv.Quote(reason)

	// A reconcile of the tree is queued, and the record holds no unread row: a start would attach
	// nothing, but the delivery carries the item as it was attached.
	r.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(r.ctx, r.records, tx, newsRoot, time.Now()) })
	task, carried := r.send(newsRoot, claim.RoleArchitect, owner)
	if !strings.HasPrefix(task, ownerText+"\n\n") || !strings.Contains(task, "version 5, since a version the daemon could not read") ||
		!strings.Contains(task, unreadWords) {
		t.Fatalf("the re-sent task with a reconcile pending = %q, want the unread history it carries, with its reason", task)
	}
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{attached}) {
		t.Fatalf("the re-sent task carries %+v, want the item as attached", carried)
	}

	// The reconcile reads the history: the told row takes version 4, whose pair is not recorded yet.
	r.inTx(func(tx pgx.Tx) error {
		return r.records.FillTold(r.ctx, tx, newsRoot, record.AudienceArchitect, "", map[record.DesignStep]int{record.DesignStepSpec: 4}, time.Now())
	})
	task, carried = r.send(newsRoot, claim.RoleArchitect, owner)
	if !strings.Contains(task, unreadWords) || strings.Contains(task, "since version 4") {
		t.Fatalf("the re-sent task with the pair from version 4 not recorded = %q, want the unread history it carries", task)
	}
	rekeyed := attached
	rekeyed.From = new(4)
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{rekeyed}) {
		t.Fatalf("the re-sent task carries %+v, want the item re-keyed to version 4, its unread history kept", carried)
	}

	// The pair from version 4 is recorded: the re-send tells it, and lets the unread history go.
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutDesignChanges(r.ctx, tx, record.DesignChanges{
			VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Rollout", Change: "added"}}, ReadAt: time.Now()})
	})
	task, carried = r.send(newsRoot, claim.RoleArchitect, *carried)
	if !strings.Contains(task, "version 5, since version 4, which you last took") || !strings.Contains(task, `"Rollout" added`) ||
		strings.Contains(task, "could not be read") {
		t.Fatalf("the re-sent task with the pair from version 4 recorded = %q, want that pair told and no word of the unread history", task)
	}
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{newsItem(newsRoot, record.AudienceArchitect, record.DesignStepSpec, "artifact-spec", 4, 5)}) {
		t.Fatalf("the re-sent task carries %+v, want the item from version 4 with no unread history", carried)
	}
}

// The root architect's summary names every member of its tree with its phase and what it is told
// as the record stands at the send: the root's implementer owed the spec and told by the next start
// of its phase, since no claim holds it; a reviewer told nothing because only the root's checks
// changed for it; a member not started yet; and a tester owed news whose change set is not recorded.
func TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	const ownText = "A person approved a new version of the design of LEGION-500."
	summary := record.DeliveryNews{Task: ownText,
		Items: []record.DeliveryNewsItem{newsItem(newsRoot, record.AudienceArchitect, record.DesignStepSpec, "artifact-spec", 3, 5)}}

	task, carried := r.sendAlone(newsRoot, claim.RoleArchitect, summary)

	for _, want := range []string{
		ownText + "\n\nThe approved design of LEGION-500 has a new version. What changed",
		"version 5, since version 3, which you last took",
		"- LEGION-500, in implementing: owed version 5 of the spec document, since version 3, which its phase last took; " +
			"the next start of its implementer carries it.",
		"- LEGION-501, in reviewing: told nothing: no recorded change",
		"- LEGION-502, in testing: told nothing: no recorded change",
		"- LEGION-503, in admitted: told nothing: it has not started",
	} {
		if !strings.Contains(task, want) {
			t.Fatalf("summary = %q, want it to say %q", task, want)
		}
	}
	if carried == nil || len(carried.Items) != 1 {
		t.Fatalf("the summary still carries %+v, want its one standing item", carried)
	}
}

// A member whose Dispatch status a person moved out of the workflow is owed nothing
// (record.UntoldOutOfWorkflow), whatever version its holder took, and the root architect's summary
// names it told nothing for that reason.
func TestTheRootArchitectsSummaryNamesAMemberOutOfTheWorkflowAsToldNothing(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.inTx(func(tx pgx.Tx) error {
		tested, err := r.records.Issue(r.ctx, tx, newsTested)
		if err != nil {
			return err
		}
		tested.Status = "backlog"
		return recordtest.WriteIssue(r.ctx, tx, r.records, *tested)
	})

	task, _ := r.sendAlone(newsRoot, claim.RoleArchitect, rootSummary())
	if want := "- LEGION-502, in testing: told nothing: its status takes it out of the workflow."; !strings.Contains(task, want) {
		t.Fatalf("summary = %q, want it to say %q", task, want)
	}
}

// A parent in awaiting_children is owed nothing while a Dispatch child of it is open
// (record.UntoldAwaitingChildren), and the root architect's summary names it told nothing for that
// reason: the admission pass's return brings it back, not a restart, as it does a member in held.
func TestTheRootArchitectsSummaryNamesAParentAwaitingChildrenAsToldNothing(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.inTx(func(tx pgx.Tx) error {
		tested, err := r.records.Issue(r.ctx, tx, newsTested)
		if err != nil {
			return err
		}
		waited := time.Now().UTC().Add(-time.Minute)
		tested.ChildrenWaitedAt = &waited
		tested.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "Continue Workflow. Issue: LEGION-502. Phase: testing.",
			Reason: "LEGION-504 is open under LEGION-502.", Since: waited}
		_, err = seedIssueAt(r.ctx, tx, r.records, *tested, phase.AwaitingChildren)
		return err
	})

	task, _ := r.sendAlone(newsRoot, claim.RoleArchitect, rootSummary())
	want := "- LEGION-502, in awaiting_children: told nothing while it waits on its open children: the return that moves it back into " +
		"its phase once no child of it is open carries what it is owed then."
	if !strings.Contains(task, want) {
		t.Fatalf("summary = %q, want it to say %q", task, want)
	}
}

// A member whose owed news is ask blocks alone is told nothing, and the summary says so: the
// reconcile raises what its holder took and sends nothing. A member whose holder row also owes the
// opening is sent a task with it, which says nothing its issue holds changed, so the summary names
// that member as owed and how its holder is told, never as told nothing.
func TestTheRootArchitectsSummaryNamesADecisionOnlyMemberOwedTheOpeningAsTold(t *testing.T) {
	t.Parallel()
	summaryOfAMemberOwedNoWork(t, record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead,
		DecisionOnly: true, ReadAt: time.Now()})
}

// A member whose owed version holds the same text as the one it took is told nothing, as an
// ask-only one is, and the summary says so in words true of it: the approved version holds
// the same text, and no ask block is said to have changed. A member whose holder row also owes
// the opening is named as owed and how its holder is told, as an ask-only one is.
func TestTheRootArchitectsSummaryNamesAnUnchangedMemberAsToldNothingAndOneOwedTheOpeningAsTold(t *testing.T) {
	t.Parallel()
	summaryOfAMemberOwedNoWork(t, record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead,
		Unchanged: true, ReadAt: time.Now()})
}

// A pending historical opening changes the holder's delivery, not which work was affected.
func summaryOfAMemberOwedNoWork(t *testing.T, changes record.DesignChanges) {
	t.Helper()
	r := newNewsRig(t)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutDesignChanges(r.ctx, tx, changes)
	})
	const tested = "- LEGION-502, in testing: "
	line := func(task string) string {
		t.Helper()
		for _, line := range strings.Split(task, "\n") {
			if strings.HasPrefix(line, tested) {
				return line
			}
		}
		t.Fatalf("summary = %q, want a line for LEGION-502", task)
		return ""
	}

	task, _ := r.sendAlone(newsRoot, claim.RoleArchitect, rootSummary())
	if got, want := line(task), tested+"told nothing: the approved version holds the same text as the one it took, apart from ask blocks."; got != want {
		t.Fatalf("the tester's line, owed no opening = %q, want %q", got, want)
	}

	r.inTx(func(tx pgx.Tx) error {
		return r.records.SettleOpening(r.ctx, tx, newsTested, record.AudienceHolder, "", true)
	})
	task, _ = r.sendAlone(newsRoot, claim.RoleArchitect, rootSummary())
	if got := line(task); !strings.Contains(got, "the next start of its tester carries it") || strings.Contains(got, "owed version") {
		t.Fatalf("the tester's line = %q, want the pending opening carried by its next start, with no changed requirement", got)
	}
}

// rootSummary is the root architect's news-only summary of spec version 5, since version 3.
func rootSummary() record.DeliveryNews {
	return record.DeliveryNews{Task: "A person approved a new version of the design of LEGION-500.",
		Items: []record.DeliveryNewsItem{newsItem(newsRoot, record.AudienceArchitect, record.DesignStepSpec, "artifact-spec", 3, 5)}}
}

func TestTheRootArchitectsSummaryDoesNotTellWorkersAboutADraft(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.gate(record.DesignStepSpec, "artifact-spec", 6, 5)

	task, carried := r.sendAlone(newsRoot, claim.RoleArchitect, rootSummary())

	if !strings.Contains(task, "version 5, since version 3, which you last took") ||
		strings.Contains(task, "version 6") || strings.Contains(task, "gate closed") {
		t.Fatalf("summary = %q, want the last approval and no word of the draft", task)
	}
	if carried == nil || len(carried.Items) != 1 {
		t.Fatalf("the summary still carries %+v, want its one standing item", carried)
	}
}

// Linger holds every member of a tree where it stood, and nothing goes to a lingering tree: a
// summary queued for its news alone and sent once the root lingers has nothing to say, and the
// machine retires it rather than sends it.
func TestALingeringTreesSummaryIsLeftWithNothingToSay(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	var root *record.Issue
	r.inTx(func(tx pgx.Tx) error {
		var err error
		root, err = r.records.Issue(r.ctx, tx, newsRoot)
		return err
	})
	lingers := time.Now().Add(time.Hour)
	root.LingerUntil = &lingers
	putOutboxIssue(t, r.pool, r.records, *root)

	if task, carried := r.sendAlone(newsRoot, claim.RoleArchitect, rootSummary()); task != "" || carried != nil {
		t.Fatalf("the lingering tree's summary = %q carrying %+v, want nothing left to say", task, carried)
	}
}
