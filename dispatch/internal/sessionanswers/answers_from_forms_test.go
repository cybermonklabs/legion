package sessionanswers

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type recordedForm struct {
	name, subject string
	read          bool
}

func recordedForms(t *testing.T, session string) []recordedForm {
	t.Helper()
	form := func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("build a per-session form of %s: %v", session, err)
		}
		return subject
	}
	dispatch := form(native.DispatchAgentSubject("AN", session))
	return []recordedForm{
		{"Dispatch's form under a project", dispatch, true},
		{"Dispatch's form under a project the table does not hold", form(native.DispatchAgentSubject("GONE", session)), true},
		{"Dispatch's form with no project", form(native.DispatchAgentSubject(contracts.NoProject, session)), true},
		{"the merge-state copy", form(native.MergeStateSubject("acme", "widgets", "7", session)), true},
		{"the broker's wake", form(native.BrokerWakeSubject(session)), true},
		{"the listener's notice", form(native.NoticeSubject("AN", session)), true},
		{"a malformed subject under Dispatch's prefix", dispatch + ".more", false},
	}
}

// Two writers read a recorded name for the answers read: the outbox's record of an unmarked event
// and the catch-up pass, whose cursor never comes back to an event it passed. This test is the
// pass's: a person's event recorded on any per-session form is in the named session's list after
// it, whether the event was published or an outbox recorded its destination and backed it off.
func TestTheAnswersReadListsAnEventRecordedOnEachPerSessionForm(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed nowhere", nil, nil)
	owner := issueOwner("AN-1")
	comment := func(body string, at time.Time, publishedAt *time.Time, topic string) answerItem {
		written := f.comment(fixtureComment{issue: "AN-1", author: alice, body: body, at: at})
		f.writeEvent(recipientsEvent{
			owner: owner, eventType: "comment.created", actor: alice, payload: f.commentPayload(written), at: at,
			publishedAt: publishedAt, destinations: []string{owner.topic("comment.created"), topic},
		})
		return answerItem{"comment", written.ID}
	}
	forms := recordedForms(t, backfillReader)
	cut := f.now.Add(-96 * time.Hour)
	names := map[answerItem]string{}
	atPresent, atCut := itemSet(), itemSet()
	for index, form := range forms {
		before := -time.Duration(index+1) * 10 * time.Minute
		at, earlier := f.now.Add(before), cut.Add(before)
		published := comment("Published now.", at, new(at.Add(time.Second)), form.subject)
		backedOff := comment("Still owed its other copies.", at.Add(time.Minute), nil, form.subject)
		old := comment("Published before the cut.", earlier, new(earlier.Add(time.Second)), form.subject)
		names[published], names[backedOff], names[old] = form.name+", published", form.name+", not published", form.name+", at the cut"
		if form.read {
			atPresent[published], atPresent[backedOff], atCut[old] = true, true, true
		}
	}
	f.send()
	catchUp(t, f)
	for item, name := range names {
		t.Logf("%s is on %s", item, name)
	}
	const window = 72 * time.Hour
	requireListedItems(t, "the list at the present", listItems(t, t.Context(), f, backfillReader, f.now.Add(-window)), atPresent)
	requireListedItems(t, "the list at the cut", listItems(t, asof.WithCut(t.Context(), asof.CutAt(cut)), f, backfillReader, cut.Add(-window)), atCut)
	requireListedItems(t, "another session's list", listItems(t, t.Context(), f, backfillOther, f.now.Add(-window)), itemSet())
}

func catchUp(t *testing.T, f *answersFixture) {
	t.Helper()
	if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
		t.Fatalf("run the catch-up pass: %v", err)
	}
}

// TestAnEventOnDispatchsFormThatNamesNoItemLeavesTheOthers holds each read to a person's event on
// Dispatch's form of the session's copy whose payload names no id, a comment.created of payload
// {}, whose row the catch-up pass writes: the full read, at the present and at a cut, and the after
// read each list the comment beside it.
func TestAnEventOnDispatchsFormThatNamesNoItemLeavesTheOthers(t *testing.T) {
	t.Parallel()
	form, err := native.DispatchAgentSubject(contracts.NoProject, answersReader)
	if err != nil {
		t.Fatal(err)
	}
	const namesNoItem = `
		with written as (
			insert into events (seq, type, actor, payload, notify, created_at)
			values (0, 'comment.created', '{"kind": "user", "id": "alice"}', '{}', false, $1)
			returning id, created_at
		)
		insert into event_delivery_state (id, published_at, published_destinations) select id, created_at, $2::text[] from written`
	t.Run("the full read", func(t *testing.T) {
		t.Parallel()
		f := newCommandAnswersFixture(t)
		at := f.now.Add(-time.Hour)
		f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
		f.issue("AN-1", 1, "The queue's database", nil, nil)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment, form)
		f.exec(namesNoItem, at.Add(time.Second), []string{form})
		f.send()
		catchUp(t, f)
		requireOneRowOfTheEventThatNamesNoItem(t, f)
		for _, read := range []struct {
			name string
			ctx  context.Context
		}{
			{"at the present", t.Context()},
			{"at a cut", asof.WithCut(t.Context(), asof.CutAt(at.Add(time.Minute)))},
		} {
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, answersReader, at.Add(-time.Minute), false)
			if err != nil {
				t.Fatalf("list the reader's answers %s: %v", read.name, err)
			}
			if len(items) != 1 || items[0].Kind != model.SessionAnswerKindComment || items[0].ID != comment.ID {
				t.Errorf("the reader's list %s holds %+v, want the comment %s alone", read.name, items, comment.ID)
			}
		}
	})
	t.Run("the after read", func(t *testing.T) {
		t.Parallel()
		f := afterReadFixture(t)
		at := time.Now().Add(-time.Minute)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The index is in.", at: at})
		f.commentCreated(comment)
		f.exec(`
			update event_delivery_state set published_at = null, published_destinations = '{}'
			where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)
		`, comment.ID)
		f.exec(namesNoItem, at, []string{form})
		f.send()
		cursor := f.position(t)
		if cursor.Unsettled.IsZero() {
			t.Fatalf("the position %+v names no unsettled publication, want the comment's", cursor)
		}
		f.exec(`
			update event_delivery_state set published_at = clock_timestamp() - interval '2 seconds', published_destinations = array[$2, $3]
			where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)
		`, comment.ID, comment.owner.topicStem+"comment.created", form)
		f.send()
		catchUp(t, f)
		requireOneRowOfTheEventThatNamesNoItem(t, f)

		change := f.changesSince(t, answersReader, cursor)
		f.requireChanged(t, answersReader, change.Changed, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID})
	})
}

func requireOneRowOfTheEventThatNamesNoItem(t *testing.T, f *answersFixture) {
	t.Helper()
	var rows int
	if err := f.database.Pool.QueryRow(t.Context(), `
		select count(*) from event_recipients r join events e on e.id = r.event_id
		where e.type = 'comment.created' and e.payload = '{}' and r.addressee_kind = 'session' and r.addressee = $1
	`, answersReader).Scan(&rows); err != nil {
		t.Fatalf("read the reader's rows of the event that names no item: %v", err)
	}
	if rows != 1 {
		t.Fatalf("the event that names no item has %d rows of the reader, want one: without it no read meets the event", rows)
	}
}

func TestACommentOnDispatchsFormThatMentionsItsSessionKeepsThatRelation(t *testing.T) {
	t.Parallel()
	f := newAnswersFixture(t)
	form, err := native.DispatchAgentSubject("AN", answersReader)
	if err != nil {
		t.Fatal(err)
	}
	at := f.now.Add(-10 * time.Minute)
	mentioned := f.comment(fixtureComment{issue: "AN-2", author: alice, body: "@session-reader, the pool again.", at: at})
	f.commentCreated(mentioned, form)
	f.commentDelivery(mentioned, answersReader, "sent", at)
	onForm := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Only on Dispatch's form.", at: at.Add(time.Minute)})
	f.commentCreated(onForm, form)
	f.send()

	items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, f.now.Add(-72*time.Hour), false)
	if err != nil {
		t.Fatal(err)
	}
	relations := map[string]string{}
	for _, item := range items {
		if item.Kind == model.SessionAnswerKindComment && (item.ID == mentioned.ID || item.ID == onForm.ID) {
			relations[item.ID] = item.Relation
		}
	}
	want := map[string]string{
		mentioned.ID: model.SessionAnswerRelationMentionedYou,
		onForm.ID:    model.SessionAnswerRelationCommentedOnIssue,
	}
	if !maps.Equal(relations, want) {
		t.Errorf("the list holds the two comments on Dispatch's form with relations %v, want %v: the mention keeps its relation", relations, want)
	}
}
