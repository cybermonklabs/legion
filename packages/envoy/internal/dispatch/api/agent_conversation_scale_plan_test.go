package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	agentScaleConversations       = 100
	agentScaleRowsPerConversation = 6
)

type agentScaleSelected struct {
	name    string
	root    string
	replies []string
	unread  bool
}

// A selected conversation's read is held as the comment and issue-message thread reads are
// (comment_thread_scale_plan_test.go): its content stays fixed while the session's other
// conversations grow tenfold. The session's window read is the control: it lists every
// conversation holding a reply the reader has not read, so its counts follow the session's
// history, as a root read that read the window and then filtered its answer would.
func TestAgentConversationReadScalePlan(t *testing.T) {
	t.Parallel()
	shape, selected := seedAgentScaleShape(t)
	counted := map[string][][]threadScaleCounted{}
	var window [][]threadScaleCounted
	grown := 0
	for _, history := range []struct {
		name          string
		conversations int
	}{
		{"the base", agentScaleConversations},
		{"ten times the history", threadScaleGrowth * agentScaleConversations},
	} {
		growAgentScaleSession(t, shape, grown+1, history.conversations)
		grown = history.conversations
		size := threadScaleSize{name: history.name}
		for _, conversation := range selected {
			read := conversation.read()
			counted[read.name] = append(counted[read.name], measureAgentScaleRead(t, shape, "selected-conversation read", read, size))
			checkAgentScaleTrees(t, shape.handler, read, size)
		}
		control := threadScaleRead{"the session's conversation window", "/api/v1/agents/s1/messages",
			agentScaleWindow(history.conversations + len(selected))}
		window = append(window, measureAgentScaleRead(t, shape, "ordinary unchanged-base-window read", control, size))
		checkAgentScaleOracle(t, shape.handler, selected, size)
	}

	for _, conversation := range selected {
		t.Run(conversation.name, func(t *testing.T) {
			holdThreadScaleRead(t, counted[conversation.name][0], counted[conversation.name][1])
		})
	}
	t.Run("the session's conversation window", func(t *testing.T) {
		holdThreadScaleControl(t, window[0], window[1])
	})
}

// seedAgentScaleShape writes the two conversations whose reads are held: the reader's direct
// message to s1, answered by the session, followed up by the reader, whose own reply marks the
// session's replies read (createStoredMessage), and answered again under the first answer, so its
// unread reply is below the first depth; it is moved a day back so the window lists it for that
// unread reply alone. And a role question the session was delivered, with the session's answer,
// which belongs to s1's conversations by that delivery.
func seedAgentScaleShape(t *testing.T) (*threadScaleShape, []agentScaleSelected) {
	t.Helper()
	trace := &dismissedScaleTrace{}
	handler, database, root, reply, _ := directConversationOn(t, threadScaleReader, testServerOptions{tracer: trace})
	var replies []string
	sessionAnswers := func(body string) {
		response := reply(body)
		if response.Code != http.StatusCreated {
			t.Fatalf("answer the selected conversation: status=%d body=%s", response.Code, response.Body.String())
		}
		replies = append(replies, decodeBody[model.Message](t, response).ID)
	}
	sessionAnswers("On it.")
	followUp := postAgentMessage(t, handler, "s1", map[string]any{
		"body": "Thanks. Where is its source?", "delivery": "aside", "in_reply_to": replies[0],
	}, threadScaleReader)
	if followUp.Code != http.StatusCreated {
		t.Fatalf("follow up as the reader: status=%d body=%s", followUp.Code, followUp.Body.String())
	}
	replies = append(replies, decodeBody[model.Message](t, followUp).ID)
	sessionAnswers("Done: the dashboard is at /dash.")
	backdate(t, database, root.ID, 24*time.Hour)

	var delivered, answer string
	if err := database.Pool.QueryRow(context.Background(), `
		with root as (
			insert into messages (author, body, target)
			values ('{"kind":"user","id":"alice"}'::jsonb, 'A role question delivered to this session.', 'role:planner')
			returning id
		), delivery as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state)
			select id, 1, 'aside', 's1', 'sent' from root
		), answer as (
			insert into messages (author, body, target, in_reply_to)
			select '{"kind":"session","id":"s1"}'::jsonb, 'The session answers the role question.', 'role:planner', id from root
			returning id
		)
		select (select id::text from root), (select id::text from answer)
	`).Scan(&delivered, &answer); err != nil {
		t.Fatalf("write the delivered role question: %v", err)
	}
	shape := &threadScaleShape{handler: handler, database: database, trace: trace}
	return shape, []agentScaleSelected{
		{"the selected direct conversation", root.ID, replies, true},
		{"the selected delivered-only conversation", delivered, []string{answer}, false},
	}
}

func (selected agentScaleSelected) read() threadScaleRead {
	want := slices.Clone(selected.replies)
	slices.Sort(want)
	return threadScaleRead{selected.name, "/api/v1/agents/s1/messages?root=" + selected.root,
		func(t *testing.T, name string, response *httptest.ResponseRecorder, size threadScaleSize) {
			t.Helper()
			answer := decodeBody[[]agentConversationRead](t, response)
			if len(answer) != 1 {
				t.Fatalf("%s at %s answered %d conversations, want the selected one alone", name, size.name, len(answer))
			}
			got := make([]string, 0, len(answer[0].Replies))
			for _, reply := range answer[0].Replies {
				got = append(got, reply.ID)
			}
			slices.Sort(got)
			if answer[0].Message.ID != selected.root || !slices.Equal(got, want) || answer[0].Unread != selected.unread {
				t.Errorf("%s at %s answered %q with replies %v and unread=%t, want %q with exactly %v and unread=%t",
					name, size.name, answer[0].Message.ID, got, answer[0].Unread, selected.root, want, selected.unread)
			}
		}}
}

// Every conversation the growth writes holds the session's replies to the reader, none read, so
// the window lists each of them beside the selected direct conversation, which is unread too,
// and the delivered role question, the conversation that moved last.
func agentScaleWindow(conversations int) func(*testing.T, string, *httptest.ResponseRecorder, threadScaleSize) {
	return func(t *testing.T, name string, response *httptest.ResponseRecorder, size threadScaleSize) {
		t.Helper()
		if listed := decodeBody[[]agentConversationRead](t, response); len(listed) != conversations {
			t.Errorf("%s at %s answered %d conversations, want %d", name, size.name, len(listed), conversations)
		}
	}
}

func growAgentScaleSession(t *testing.T, shape *threadScaleShape, from, to int) {
	t.Helper()
	ctx := context.Background()
	var written int64
	if err := shape.database.Pool.QueryRow(ctx, agentScaleHistory, from, to).Scan(&written); err != nil {
		t.Fatalf("write the session's other conversations %d to %d: %v", from, to, err)
	}
	if want := int64(agentScaleRowsPerConversation * (to - from + 1)); written != want {
		t.Fatalf("wrote %d rows of the session's other conversations %d to %d, want %d", written, from, to, want)
	}
	if _, err := shape.database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("analyze at %d conversations: %v", to, err)
	}
}

// agentScaleHistory writes the session's other conversations $1 to $2 as a session's history
// holds them: the reader's direct message, delivered to s1, the session's answer and its
// follow-up under it, and the reader's reply to the answer, delivered to s1 too.
const agentScaleHistory = `
	with roots as (
		insert into messages (author, body, target, created_at)
		select '{"kind":"user","id":"alice"}'::jsonb, 'Another question for the session, ' || g || '.',
		       'session:s1', now() - (g + 60) * interval '1 minute'
		from generate_series($1::int, $2::int) g
		returning id, target, created_at
	), answered as (
		insert into messages (author, body, target, in_reply_to, created_at)
		select '{"kind":"session","id":"s1"}'::jsonb, 'An answer.', target, id, created_at + interval '1 second'
		from roots
		returning id, target, in_reply_to, created_at
	), followed as (
		insert into messages (author, body, target, in_reply_to, created_at)
		select '{"kind":"session","id":"s1"}'::jsonb, 'A follow-up to the answer.', target, id, created_at + interval '1 second'
		from answered
		returning id
	), answered_back as (
		insert into messages (author, body, target, in_reply_to, created_at)
		select '{"kind":"user","id":"alice"}'::jsonb, 'The reader answers back.', target, id, created_at + interval '2 seconds'
		from answered
		returning id, created_at
	), root_deliveries as (
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, reply_id, created_at)
		select in_reply_to, 1, 'aside', 's1', 'sent', id, created_at - interval '1 second'
		from answered
		returning message_id
	), reply_deliveries as (
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		select id, 1, 'aside', 's1', 'sent', created_at
		from answered_back
		returning message_id
	)
	select (select count(*) from roots) + (select count(*) from answered) + (select count(*) from followed)
	     + (select count(*) from answered_back) + (select count(*) from root_deliveries) + (select count(*) from reply_deliveries)`

// measureAgentScaleRead counts one read (measureThreadScaleRead) and logs each statement it
// sent, with its plan where it selects or hydrates a conversation, and the totals of those
// statements apart from the totals of its metadata and authorization reads.
func measureAgentScaleRead(t *testing.T, shape *threadScaleShape, purpose string, read threadScaleRead, size threadScaleSize) []threadScaleCounted {
	t.Helper()
	counted := measureThreadScaleRead(t, shape, read, size)
	for index, statement := range counted {
		if statement.held {
			t.Logf("%s, %s at %s / statement %d selects or hydrates a conversation from %v:\n%s\n%s",
				purpose, read.name, size.name, index+1, statement.tables, statement.sql, statement.plan)
		} else {
			t.Logf("%s, %s at %s / statement %d reads metadata or authorization from %v:\n%s",
				purpose, read.name, size.name, index+1, statement.tables, statement.sql)
		}
	}
	for _, generic := range []bool{false, true} {
		var selection, metadata dismissedScaleCount
		for _, statement := range counted {
			work := statement.custom
			if generic {
				work = statement.generic
			}
			if statement.held {
				selection.add(work)
			} else {
				metadata.add(work)
			}
		}
		t.Logf("%s, %s at %s under %s: conversation selection and hydration %s; metadata and authorization %s",
			purpose, read.name, size.name, threadScalePlanName(generic), selection, metadata)
	}
	return counted
}

func checkAgentScaleTrees(t *testing.T, handler http.Handler, read threadScaleRead, size threadScaleSize) {
	t.Helper()
	response := treesRequest(t, handler, read.target, true)
	read.answer(t, read.name+" with display trees", response, size)
	for _, conversation := range decodeBody[[]threadScaleThread](t, response) {
		requireThreadScaleTrees(t, read.name, size, conversation)
	}
}

// checkAgentScaleOracle holds each selected read to the window's own row for its conversation:
// the window's reader state is the list's, which the root read must answer unchanged. Both
// reads run untraced, so the oracle's statements are in no count.
func checkAgentScaleOracle(t *testing.T, handler http.Handler, selected []agentScaleSelected, size threadScaleSize) {
	t.Helper()
	listed := decodeBody[[]agentConversationRead](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, threadScaleReader))
	for _, conversation := range selected {
		var want []agentConversationRead
		for _, row := range listed {
			if row.Message.ID == conversation.root {
				want = append(want, row)
			}
		}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages?root="+conversation.root, nil, threadScaleReader)
		if got := decodeBody[[]agentConversationRead](t, response); len(want) != 1 || !reflect.DeepEqual(got, want) {
			t.Errorf("%s at %s answered %#v, want the window's own row %#v", conversation.name, size.name, got, want)
		}
	}
}
