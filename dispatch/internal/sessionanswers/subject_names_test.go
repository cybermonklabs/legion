package sessionanswers

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/answerswindow"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/subjectnames"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestEachReaderOfARecordedNameReadsBothForms records a person's comments as an older build's outbox
// published them, with no row of event_recipients: one copy of the session's under its old-form
// agent subject and one under the row's form. The catch-up pass (store.CatchUpRecipients) writes the
// rows that the answers read (List) and the after read (Changes) list, so each lists both copies,
// read the same way, and no copy is in the answers of the project and the session joined. The after
// read's copies are two that were published after the cursor of an event below it, and two written
// after it. The answers window's sessions (answerswindow.SessionsQuery) name the session once, with
// both deliveries counted.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	const session = answersReader
	for name, form := range map[string]string{
		"under its project":                      contracts.AgentSubject("TEST", session),
		"under no project":                       contracts.AgentSubject(contracts.NoProject, session),
		"under a project projects does not hold": contracts.AgentSubject("ZZ", session),
		"under a wildcard project":               contracts.AgentTopicPrefix + "*." + session,
		"on Dispatch's form":                     native.DispatchAgentPrefix + "TEST." + session,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCommandAnswersFixture(t)
			at := f.now.Add(-time.Hour)
			f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice'), ('TEST', 'Test', 'alice')`)
			f.issue("AN-1", 1, "Both forms", nil, nil)
			forms := []string{contracts.LegacyAgentSubject(session), form}
			f.rowless = true
			written := make([]*writtenComment, len(forms))
			for index, form := range forms {
				written[index] = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Take the flaky test next.", at: at})
				f.commentCreated(written[index], form)
			}
			f.send()
			catchUp(t, f)

			items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, session, f.now.Add(-72*time.Hour), false)
			if err != nil {
				t.Fatal(err)
			}
			byID := map[string]model.SessionAnswer{}
			for _, item := range items {
				byID[item.ID] = item
			}
			var readings []model.SessionAnswer
			for index, form := range forms {
				item, listed := byID[written[index].ID]
				if !listed {
					t.Errorf("the answers read of %s lists %d items and not the comment recorded under %s: %+v", session, len(items), form, items)
					continue
				}
				item.ID, item.Ref, item.Href = "", nil, ""
				readings = append(readings, item)
			}
			if len(readings) == len(forms) && !equalAnswers(readings[0], readings[1]) {
				t.Errorf("the answers read reads the copy recorded under %s as %+v and the one under %s as %+v, want the same",
					forms[0], readings[0], forms[1], readings[1])
			}
			joined := strings.TrimPrefix(strings.TrimPrefix(form, contracts.AgentTopicPrefix), native.DispatchAgentPrefix)
			if others, err := List(t.Context(), f.database.Pool, *model.ServerViewer, joined, f.now.Add(-72*time.Hour), false); err != nil || len(others) != 0 {
				t.Errorf("the answers read of %s lists %+v (%v), want none: the copy under %s is %s's", joined, others, err, form, session)
			}

			rows, err := f.database.Pool.Query(t.Context(), answerswindow.SessionsQuery("event_delivery"), f.now.Add(-answerswindow.Length))
			if err != nil {
				t.Fatalf("read the answers window's sessions: %v", err)
			}
			var subjects []answerswindow.Subject
			for rows.Next() {
				var subject answerswindow.Subject
				if err := rows.Scan(&subject.Session, &subject.InWindow, &subject.BeforeWindow); err != nil {
					t.Fatalf("read the answers window's sessions: %v", err)
				}
				subjects = append(subjects, subject)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the answers window's sessions: %v", err)
			}
			if want := []answerswindow.Subject{{Session: session, InWindow: len(forms)}}; !slices.Equal(subjects, want) {
				t.Errorf("the answers window's sessions are %+v, want %+v: one session, every delivery counted", subjects, want)
			}
			chosen, err := answerswindow.Read(t.Context(), f.database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if chosen.Most.Session != session || chosen.Most.InWindow != len(forms) {
				t.Errorf("the answers window chooses %+v as the session with the most deliveries, want %s with %d", chosen.Most, session, len(forms))
			}

			late := make([]*writtenComment, len(forms))
			for index := range forms {
				late[index] = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The flaky test is fixed.", at: f.now.Add(-30 * time.Minute)})
				f.commentCreated(late[index])
				f.exec(`update event_delivery_state set published_at = null, published_destinations = '{}' where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)`, late[index].ID)
			}
			f.send()
			cursor := f.position(t)
			wanted := make([]model.SessionAnswerRef, 0, 2*len(forms))
			for index, form := range forms {
				f.exec(`update event_delivery_state set published_at = clock_timestamp() - interval '2 seconds', published_destinations = array[$2, $3] where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)`,
					late[index].ID, late[index].owner.topicStem+"comment.created", form)
				next := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Take the next flaky test.", at: f.now.Add(-20 * time.Minute)})
				f.commentCreated(next, form)
				wanted = append(wanted, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: late[index].ID},
					model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: next.ID})
			}
			f.send()
			catchUp(t, f)
			change := f.changesSince(t, session, cursor)
			f.requireChanged(t, session, change.Changed, wanted...)
			if len(change.Removed) > 0 {
				t.Errorf("the after read names %v removed, want none", change.Removed)
			}
		})
	}
}

// TestTheAnswersReadListsACopyOnDispatchsFormForTheSessionTheSQLReadersName records one comment on
// Dispatch's form for each of five sessions, with no row of event_recipients: project keys of ten
// letters and with a digit, a session id with an equals sign, and a project that Dispatch does not
// hold. The catch-up pass's rows and subjectnames.AgentSessionSQL name the same session for each,
// and each list holds its own comment alone.
func TestTheAnswersReadListsACopyOnDispatchsFormForTheSessionTheSQLReadersName(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	for _, project := range []string{"AN", "INFRA", "ABCDEFGHIJ", "A1"} {
		f.exec(`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	f.issue("AN-1", 1, "The queue's database", nil, nil)
	at := f.now.Add(-time.Hour)
	copies := []struct{ project, session string }{
		{"INFRA", "session-five"},
		{"ABCDEFGHIJ", "session-ten"},
		{"A1", "session-digit"},
		{"AN", "session=equals"},
		{"TT", "session-unregistered"},
	}
	f.rowless = true
	subjects, comments := make([]string, len(copies)), make([]string, len(copies))
	for i, c := range copies {
		subject, err := native.DispatchAgentSubject(c.project, c.session)
		if err != nil {
			t.Fatalf("build Dispatch's form of %s under %s: %v", c.session, c.project, err)
		}
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: fmt.Sprintf("Copy %d.", i), at: at.Add(time.Duration(i) * time.Second)})
		f.commentCreated(comment, subject)
		subjects[i], comments[i] = subject, comment.ID
	}
	f.send()
	catchUp(t, f)
	for i, c := range copies {
		var named *string
		if err := f.database.Pool.QueryRow(t.Context(), `select `+subjectnames.AgentSessionSQL("$1::text"), subjects[i]).Scan(&named); err != nil {
			t.Fatalf("read the session %s names: %v", subjects[i], err)
		}
		if named == nil || *named != c.session {
			t.Errorf("subjectnames.AgentSessionSQL reads %s as session %v, want %q", subjects[i], named, c.session)
		}
		want := itemSet(answerItem{model.SessionAnswerKindComment, comments[i]})
		requireListedItems(t, c.session+"'s list, of a comment recorded on "+subjects[i], listItems(t, t.Context(), f, c.session, at.Add(-time.Minute)), want)
	}
}

func equalAnswers(a, b model.SessionAnswer) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}
