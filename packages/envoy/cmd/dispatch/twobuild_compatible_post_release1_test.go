//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const release1Refusal = "not sent: the listener refused it"

var release1Author = model.Actor{Kind: "user", ID: dispatchTestLogin}

type release1Post struct {
	body, parent, mode string
	targets            []string
	asked, failed      bool
}

func (c *copiesCase) asRelease1(what, post string, write func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error) {
	c.t.Helper()
	ctx, broker := testwait.Context(c.t), events.NewBroker()
	if err := pgx.BeginFunc(ctx, c.database.Pool, func(tx pgx.Tx) error {
		if err := broker.LockOwners(ctx, tx, model.Event{IssueKey: &c.issue}); err != nil {
			return err
		}
		active, err := store.EnterPostAttemptWrite(ctx, tx, []string{post})
		if err != nil {
			return err
		}
		if !active {
			return errors.New("release 1's mapping is not armed")
		}
		return write(ctx, tx, broker)
	}); err != nil {
		c.t.Fatalf("write %s as release 1 does: %v", what, err)
	}
	c.wakeIntents()
}

func (c *copiesCase) release1Reply(mode string, targets ...string) string {
	c.t.Helper()
	return c.release1Writes(release1Post{parent: c.post, mode: mode, targets: targets})
}

func (c *copiesCase) failedRelease1Reply(mode string, targets ...string) string {
	c.t.Helper()
	return c.release1Writes(release1Post{parent: c.post, mode: mode, targets: targets, failed: true})
}

func (c *copiesCase) release1Writes(post release1Post) string {
	c.t.Helper()
	comment := model.Comment{
		ID: uuid.NewString(), IssueKey: &c.issue, Author: release1Author, Body: post.body, Deliveries: []model.CommentDelivery{},
	}
	if comment.Body == "" {
		comment.Body = c.newText()
	}
	if post.parent != "" {
		comment.ReplyTo = &post.parent
	}
	c.asRelease1("a comment", comment.ID, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
		if err := tx.QueryRow(ctx, `
			insert into comments (id, issue_key, author, body, reply_to, moved, send_key_form)
			values ($1, $2, $3, $4, $5, true, 'message') returning created_at
		`, comment.ID, c.issue, []byte(jsonBody(c.t, release1Author)), comment.Body, comment.ReplyTo).Scan(&comment.CreatedAt); err != nil {
			return err
		}
		if err := c.release1Mentions(ctx, tx, &comment, post.mode, post.asked, post.targets); err != nil {
			return err
		}
		created, err := broker.Append(ctx, tx, model.Event{
			IssueKey: &c.issue, Type: "comment.created", Actor: release1Author,
			Payload: model.CommentEventPayload{
				Comment: comment, ThreadRootID: post.parent, MentionsDecideRoutes: post.parent != "" && len(post.targets) > 0,
			},
		})
		if err != nil {
			return err
		}
		if err := release1Intents(ctx, tx, comment.ID, created, post.targets); err != nil || !post.failed {
			return err
		}
		return failRelease1Attempts(ctx, tx, comment.ID)
	})
	c.versions[comment.ID] = []string{""}
	return comment.ID
}

func (c *copiesCase) release1Mentions(ctx context.Context, tx pgx.Tx, comment *model.Comment, mode string, asked bool, targets []string) error {
	var requester []byte
	if asked {
		requester = []byte(jsonBody(c.t, release1Author))
	}
	for _, target := range targets {
		session, _ := model.MentionSession("", target)
		mention := model.Mention{Target: target, Delivery: mode}
		if session != "" {
			mention.SessionID = &session
		}
		comment.Mentions = append(comment.Mentions, mention)
		if _, err := tx.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at) values ($1, $2, $3, $4, $5)
		`, comment.ID, target, mode, mention.SessionID, comment.EditedAt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at, requested_by)
			select $1, $2, p.comment_attempt, p.post_attempt, $3, 'pending', now(), $4::jsonb
			from public.reserve_post_attempt($1, $2) p
		`, comment.ID, target, mode, requester); err != nil {
			return err
		}
	}
	slices.SortFunc(comment.Mentions, func(a, b model.Mention) int { return strings.Compare(a.Target, b.Target) })
	return nil
}

func release1Intents(ctx context.Context, tx pgx.Tx, post string, event model.Event, targets []string) error {
	_, err := tx.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason,
		                              delivery, connected_only, dedupe_id, claimed_at)
		select 'comment', d.comment_id, d.target, d.attempt, $2, 'issue:' || c.issue_key, $3, split_part(d.target, ':', 2), 'mention',
		       d.delivery, false, d.comment_id::text || ':' || d.delivery, d.claimed_at
		from comment_deliveries d join comments c on c.id = d.comment_id
		where d.comment_id = $1 and d.target = any($4) and d.attempt = 1
	`, post, event.ID, event.Seq, targets)
	return err
}

func failRelease1Attempts(ctx context.Context, tx pgx.Tx, post string) error {
	if _, err := tx.Exec(ctx, `
		update comment_deliveries set state = 'failed', error = $2, claimed_at = null where comment_id = $1
	`, post, release1Refusal); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		update delivery_intents set state = 'failed', last_error = $2, settled_at = now(), next_attempt_at = null where post_id = $1
	`, post, release1Refusal)
	return err
}

func (c *copiesCase) release1Edit(post string, targets ...string) {
	c.t.Helper()
	c.asRelease1("an edit", post, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
		comment := model.Comment{ID: post, IssueKey: &c.issue, Author: release1Author, Body: c.newText(), Deliveries: []model.CommentDelivery{}}
		var editedAt time.Time
		if err := tx.QueryRow(ctx, `
			update comments set body = $2, edited_at = now() where id = $1 returning edited_at, created_at, reply_to::text
		`, post, comment.Body).Scan(&editedAt, &comment.CreatedAt, &comment.ReplyTo); err != nil {
			return err
		}
		edited := editedAt.UTC().Format(time.RFC3339Nano)
		comment.EditedAt = &edited
		rows, err := tx.Query(ctx, `select target, delivery, resolved_session_id from comment_mentions where comment_id = $1`, post)
		if err != nil {
			return err
		}
		if comment.Mentions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Mention, error) {
			var mention model.Mention
			err := row.Scan(&mention.Target, &mention.Delivery, &mention.SessionID)
			return mention, err
		}); err != nil {
			return err
		}
		if err := c.release1Mentions(ctx, tx, &comment, "steer", false, targets); err != nil {
			return err
		}
		written, err := broker.Append(ctx, tx, model.Event{
			IssueKey: &c.issue, Type: "comment.edited", Actor: release1Author, Payload: model.CommentEventPayload{Comment: comment},
		})
		if err != nil || len(targets) == 0 {
			return err
		}
		return release1Intents(ctx, tx, post, written, targets)
	})
	c.recordVersion(post)
}

func (c *copiesCase) unmentions(post, target string) {
	c.t.Helper()
	if removed := c.exec(c.t, "take a mention from a post", `
		delete from comment_mentions where comment_id = $1 and target = $2
	`, post, target); removed != 1 {
		c.t.Fatalf("%s left %d of the post's mentions, want one", c.names[target], removed)
	}
}

func (c *copiesCase) storedMembers(post, target string, attempt int) contracts.DispatchCommentDelivery {
	c.t.Helper()
	var facts model.CommentSendFacts
	if err := c.database.Pool.QueryRow(testwait.Context(c.t), `
		select `+model.CommentSendFactsSQL(true, true, "d")+`
		from comment_deliveries d where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, post, target, attempt).Scan(facts.Fields()...); err != nil {
		c.t.Fatalf("read the stored facts of attempt %d at %s: %v", attempt, c.names[target], err)
	}
	members, err := facts.Members()
	if err != nil {
		c.t.Fatalf("make the delivery part of attempt %d at %s: %v", attempt, c.names[target], err)
	}
	return members
}

func (c *copiesCase) release1NextTry(post, target string, attempt int) (duplicate bool) {
	c.t.Helper()
	sends := c.front.sentOf(post)
	last := sends[len(sends)-1]
	members := c.storedMembers(post, target, attempt)
	if got, want := jsonBody(c.t, last.delivery), jsonBody(c.t, members); got != want {
		c.t.Errorf("the base sent the delivery part %s, want the shared function's %s", got, want)
	}
	var body map[string]any
	c.decode("the base's last try", last.body, &body)
	payload, _ := body["payload"].(string)
	var frame map[string]json.RawMessage
	c.decode("the base's last frame", []byte(payload), &frame)
	frame["delivery"] = json.RawMessage(jsonBody(c.t, members))
	body["payload"] = jsonBody(c.t, frame)
	request, err := http.NewRequestWithContext(testwait.Context(c.t), http.MethodPost, c.listener.URL+last.path, strings.NewReader(jsonBody(c.t, body)))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.identity(c.t, copiesDispatchSubject, copiesAtListener))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		c.t.Fatalf("release 1's next try: %v", err)
	}
	defer response.Body.Close()
	var answer struct {
		Duplicate bool   `json:"duplicate"`
		Error     string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		c.t.Fatalf("release 1's next try answered %d %q (%v), want 200", response.StatusCode, answer.Error, err)
	}
	return answer.Duplicate
}
