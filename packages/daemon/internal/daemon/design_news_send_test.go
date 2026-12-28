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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	newsRoot     = "LEGION-500"
	newsReviewed = "LEGION-501"
	newsTested   = "LEGION-502"
	newsAdmitted = "LEGION-503"
)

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
	}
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
			{newsTested, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 4}},
		} {
			if err := records.RaiseTold(r.ctx, tx, told.issue, told.audience, "", raisedTo(told.versions), time.Now()); err != nil {
				return err
			}
		}
		if err := records.SettleOpening(r.ctx, tx, newsRoot, record.AudienceHolder, "", true); err != nil {
			return err
		}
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

func (r *newsRig) gate(step record.DesignStep, artifact string, latest, approved int) {
	r.t.Helper()
	seq := int64(30)
	if step == record.DesignStepSpec {
		seq = 31
	}
	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutGate(r.ctx, tx, record.DesignGate{Issue: newsRoot, Step: step, ArtifactID: artifact,
			LatestVersion: latest, ApprovedVersion: new(approved), ApprovedMark: record.EventMark{Seq: seq}, EverOpened: true})
	})
}

func (r *newsRig) send(issue string, role claim.Role, news record.DeliveryNews) (string, *record.DeliveryNews) {
	r.t.Helper()
	return r.sendAs(issue, role, news, false)
}

func (r *newsRig) sendAlone(issue string, role claim.Role, news record.DeliveryNews) (string, *record.DeliveryNews) {
	r.t.Helper()
	return r.sendAs(issue, role, news, true)
}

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

func newsItem(issue string, audience record.DesignAudience, step record.DesignStep, artifact string, from, to int) record.DeliveryNewsItem {
	return record.DeliveryNewsItem{Issue: issue, Audience: audience, Step: step, Artifact: artifact, From: new(from), To: to,
		Generation: 1, TreeGeneration: 1}
}

func TestTheNewsATaskCarriesIsWhatTheRecordSaysAtItsSend(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	const ownText = "Implement the plan. Issue: LEGION-500. Phase: implementing."
	standing := newsItem(newsRoot, record.AudienceHolder, record.DesignStepSpec, "artifact-spec", 3, 5)
	approvedPast := newsItem(newsRoot, record.AudienceHolder, record.DesignStepCriteria, "artifact-checks", 2, 3)
	implementer := record.DeliveryNews{Task: ownText, Items: []record.DeliveryNewsItem{standing, approvedPast},
		Openings: []record.DeliveryOpening{{Issue: newsRoot, Audience: record.AudienceHolder}}}

	task, carried := r.send(newsRoot, claim.RoleImplementer, implementer)

	if !strings.HasPrefix(task, ownText+"\n\nThe design gate of LEGION-500 opened: a person approved version 5 of its spec document (artifact-spec)") {
		t.Fatalf("task = %q, want the start's own text, a blank line, then the opened gate sentence", task)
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

	reviewer := record.DeliveryNews{
		Items: []record.DeliveryNewsItem{newsItem(newsReviewed, record.AudienceHolder, record.DesignStepSpec, "artifact-spec", 3, 5)}}
	if task, carried := r.sendAlone(newsReviewed, claim.RoleReviewer, reviewer); task != "" || carried != nil {
		t.Fatalf("the reviewer's news-only task = %q carrying %+v, want nothing left to say", task, carried)
	}

	const testerText = "Test the change. Issue: LEGION-502. Phase: testing."
	tester := record.DeliveryNews{Task: testerText,
		Items: []record.DeliveryNewsItem{newsItem(newsTested, record.AudienceHolder, record.DesignStepSpec, "artifact-spec", 4, 5)}}
	if task, carried := r.send(newsTested, claim.RoleTester, tester); task != testerText || carried != nil {
		t.Fatalf("the tester's task = %q carrying %+v, want its own text alone and no news", task, carried)
	}

	r.gate(record.DesignStepSpec, "artifact-spec", 6, 5)

	task, carried = r.send(newsRoot, claim.RoleImplementer, implementer)

	if !strings.HasPrefix(task, ownText+"\n\nThe design gate of LEGION-500 closed: version 6 of its spec document (artifact-spec) is with its reviewer") {
		t.Fatalf("task = %q, want the closed gate sentence, said of the gate at the send", task)
	}
	if strings.Contains(task, "opened") || !strings.Contains(task, "version 5, since version 3") {
		t.Fatalf("task = %q, want no opened sentence and the standing spec item still told", task)
	}
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{standing}) {
		t.Fatalf("the task still carries %+v, want the standing spec item", carried)
	}
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = 'design_changes'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("design_changes rows after every send = %d (%v), want the one still to run", queued, err)
	}
}

func TestAnItemWhoseReviewHistoryIsRecordedUnreadIsSentSoAndOneNotYetReadIsDropped(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update design_news_told set versions = '{}'::jsonb where issue = $1 and audience = 'holder'`, newsTested)
		return err
	})
	const testerText = "Test the change. Issue: LEGION-502. Phase: testing."
	unknown := record.DeliveryNewsItem{Issue: newsTested, Audience: record.AudienceHolder, Step: record.DesignStepSpec, Artifact: "artifact-spec", To: 5}
	tester := record.DeliveryNews{Task: testerText, Items: []record.DeliveryNewsItem{unknown}}

	if task, carried := r.send(newsTested, claim.RoleTester, tester); task != testerText || carried != nil {
		t.Fatalf("the tester's task with its history neither read nor recorded unread = %q carrying %+v, want its own text alone and no news", task, carried)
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
	if task, carried := r.send(newsTested, claim.RoleTester, tester); task != testerText || carried != nil {
		t.Fatalf("the tester's task with its history recorded unread and the tree's reconcile still to run = %q carrying %+v, want its own text alone and no news", task, carried)
	}

	if _, err := r.pool.Exec(r.ctx, `delete from outbox where kind = 'design_changes' and issue = $1`, newsRoot); err != nil {
		t.Fatalf("finish the tree's reconcile: %v", err)
	}
	task, carried := r.send(newsTested, claim.RoleTester, tester)
	for _, want := range []string{testerText + "\n\n", "version 5, since a version the daemon could not read",
		`The version your phase last took could not be read: "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 BAD_GATEWAY".`} {
		if !strings.Contains(task, want) {
			t.Fatalf("the tester's task with its history recorded unread = %q, want it to say %q", task, want)
		}
	}
	if strings.Contains(task, "first version a person approved") {
		t.Fatalf("the tester's task = %q, want no first approval: the history was not read", task)
	}
	if carried == nil || len(carried.Items) != 1 || carried.Items[0].From != nil || carried.Items[0].HistoryUnread == nil ||
		!strings.Contains(carried.Items[0].HistoryUnread.Reason, "502 BAD_GATEWAY") {
		t.Fatalf("the tester's task still carries %+v, want the item with no earlier version and the unread history it takes on", carried)
	}
}

func TestAResendTellsAnItemByTheUnreadHistoryItCarriesUntilItsPairIsRecorded(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update design_news_told set versions = '{}'::jsonb where issue = $1 and audience = 'holder'`, newsTested)
		return err
	})
	const testerText = "Test the change. Issue: LEGION-502. Phase: testing."
	const reason = "Dispatch failed 3 reads of the document's review history, the last with: dispatch: 502 BAD_GATEWAY"
	attached := record.DeliveryNewsItem{Issue: newsTested, Audience: record.AudienceHolder, Step: record.DesignStepSpec, Artifact: "artifact-spec", To: 5,
		Generation: 1, TreeGeneration: 1,
		HistoryUnread: &record.DeliveryHistoryUnread{Reason: reason, ReadAt: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)}}
	tester := record.DeliveryNews{Task: testerText, Items: []record.DeliveryNewsItem{attached}}
	unreadWords := "The version your phase last took could not be read: " + strconv.Quote(reason) + "."

	r.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(r.ctx, r.records, tx, newsRoot, time.Now()) })
	task, carried := r.send(newsTested, claim.RoleTester, tester)
	if !strings.HasPrefix(task, testerText+"\n\n") || !strings.Contains(task, "version 5, since a version the daemon could not read") ||
		!strings.Contains(task, unreadWords) {
		t.Fatalf("the re-sent task with a reconcile pending = %q, want the unread history it carries, with its reason", task)
	}
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{attached}) {
		t.Fatalf("the re-sent task carries %+v, want the item as attached", carried)
	}

	r.inTx(func(tx pgx.Tx) error {
		return r.records.FillTold(r.ctx, tx, newsTested, record.AudienceHolder, "", map[record.DesignStep]int{record.DesignStepSpec: 4}, time.Now())
	})
	task, carried = r.send(newsTested, claim.RoleTester, tester)
	if !strings.Contains(task, unreadWords) || strings.Contains(task, "since version 4") {
		t.Fatalf("the re-sent task with the pair from version 4 not recorded = %q, want the unread history it carries", task)
	}
	rekeyed := attached
	rekeyed.From = new(4)
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{rekeyed}) {
		t.Fatalf("the re-sent task carries %+v, want the item re-keyed to version 4, its unread history kept", carried)
	}

	r.inTx(func(tx pgx.Tx) error {
		return r.records.PutDesignChanges(r.ctx, tx, record.DesignChanges{
			VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Rollout", Change: "added"}}, ReadAt: time.Now()})
	})
	task, carried = r.send(newsTested, claim.RoleTester, *carried)
	if !strings.Contains(task, "version 5, since version 4, which your phase last took") || !strings.Contains(task, `"Rollout" added`) ||
		strings.Contains(task, "could not be read") {
		t.Fatalf("the re-sent task with the pair from version 4 recorded = %q, want that pair told and no word of the unread history", task)
	}
	if carried == nil || !reflect.DeepEqual(carried.Items, []record.DeliveryNewsItem{newsItem(newsTested, record.AudienceHolder, record.DesignStepSpec, "artifact-spec", 4, 5)}) {
		t.Fatalf("the re-sent task carries %+v, want the item from version 4 with no unread history", carried)
	}
}

func TestTheRootArchitectsSummaryNamesEachMemberAsTheRecordStandsAtItsSend(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	const ownText = "A person approved a new version of the design of LEGION-500."
	summary := record.DeliveryNews{Task: ownText,
		Items: []record.DeliveryNewsItem{newsItem(newsRoot, record.AudienceArchitect, record.DesignStepSpec, "artifact-spec", 3, 5)}}

	task, carried := r.sendAlone(newsRoot, claim.RoleArchitect, summary)

	for _, want := range []string{
		ownText + "\n\nA person approved a new version of the design of LEGION-500. What changed",
		"version 5, since version 3, which you last took",
		"- LEGION-500, in implementing: owed version 5 of the spec document, since version 3, which its phase last took; " +
			"the next start of its implementer carries it.",
		"- LEGION-501, in reviewing: told nothing: only the root's checks changed",
		"- LEGION-502, in testing: owed news of the approved design; the next start of its tester carries it.",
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

func TestTheRootArchitectsSummaryNamesADecisionOnlyMemberOwedTheOpeningAsTold(t *testing.T) {
	t.Parallel()
	summaryOfAMemberOwedNoWork(t, record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead,
		DecisionOnly: true, ReadAt: time.Now()})
}

func TestTheRootArchitectsSummaryNamesAnUnchangedMemberAsToldNothingAndOneOwedTheOpeningAsTold(t *testing.T) {
	t.Parallel()
	summaryOfAMemberOwedNoWork(t, record.DesignChanges{
		VersionPair: record.VersionPair{ArtifactID: "artifact-spec", From: 4, To: 5}, State: record.DesignChangesRead,
		Unchanged: true, ReadAt: time.Now()})
}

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
	if got, want := line(task), tested+"owed version 5 of the spec document, since version 4, which its phase last took; "+
		"the next start of its tester carries it."; got != want {
		t.Fatalf("the tester's line, owed the opening = %q, want %q", got, want)
	}
	if pair := "- The spec document (artifact-spec): version 5, since version 4. "; !strings.Contains(task, pair) || strings.Contains(task, "Dispatch named no") {
		t.Fatalf("summary = %q, want the pair from version 4 named as %q with no change list", task, pair)
	}
}

func rootSummary() record.DeliveryNews {
	return record.DeliveryNews{Task: "A person approved a new version of the design of LEGION-500.",
		Items: []record.DeliveryNewsItem{newsItem(newsRoot, record.AudienceArchitect, record.DesignStepSpec, "artifact-spec", 3, 5)}}
}

func TestTheRootArchitectsSummarySentAfterTheGateClosedAgainTellsOwedMembersNothingYet(t *testing.T) {
	t.Parallel()
	r := newNewsRig(t)
	r.gate(record.DesignStepSpec, "artifact-spec", 6, 5)

	task, carried := r.sendAlone(newsRoot, claim.RoleArchitect, rootSummary())

	const nothingYet = "told nothing yet: the gate closed again before this was sent; what it is owed goes once a person approves " +
		"the version now with its reviewer."
	for _, want := range []string{
		"version 5, since version 3, which you last took",
		"- LEGION-500, in implementing: " + nothingYet,
		"- LEGION-502, in testing: " + nothingYet,
		"- LEGION-501, in reviewing: told nothing: only the root's checks changed",
		"- LEGION-503, in admitted: told nothing: it has not started",
	} {
		if !strings.Contains(task, want) {
			t.Fatalf("summary = %q, want it to say %q", task, want)
		}
	}
	for _, never := range []string{"the next start of", "a task tells"} {
		if strings.Contains(task, never) {
			t.Fatalf("summary = %q, want no member said to be told by %q while the gate is closed", task, never)
		}
	}
	if carried == nil || len(carried.Items) != 1 {
		t.Fatalf("the summary still carries %+v, want its one standing item", carried)
	}
}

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
