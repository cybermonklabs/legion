//go:build twobuild

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	mappingAbsent    = "absent"
	mappingInstalled = "installed"
	mappingActive    = "active"
)

// keysPair is two processes of this build on one database. Both start before release 1's migrations
// and serve through each case, so a case that finds the mapping has discovered it without a restart.
// The first holds the publisher hold: it sends what either process writes.
type keysPair struct {
	*copiesRig
	first, second *dispatchProcess
}

func startKeysPair(t *testing.T) *keysPair {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	executable := currentTwoBuildExecutable(t)
	rig := newCopiesServers(t)
	rig.letsACasePutOffASend(t)
	first := rig.startMeasured(t, executable)
	first.WaitForOutput(t, copiesTookHold)
	second := rig.startMeasured(t, executable)
	rig.serves(first)
	rig.requireMapping(t, mappingAbsent)
	return &keysPair{copiesRig: rig, first: first, second: second}
}

func (r *copiesRig) requireMapping(t *testing.T, want string) {
	t.Helper()
	columns := readCopiesRow[int](t, r, "the mapping's columns", `
		select count(*) from information_schema.columns
		where table_schema = 'public' and (table_name::text, column_name::text) in (
			('comments', 'send_key_form'), ('comment_deliveries', 'post_attempt'),
			('message_deliveries', 'comment_target'), ('mirror_carry_armed', 'armed'))
	`)
	got := fmt.Sprintf("%d of its 4 columns", columns)
	switch columns {
	case 0:
		got = mappingAbsent
	case 4:
		got = mappingInstalled
		if readCopiesRow[bool](t, r, "whether the mapping is active", `select armed from mirror_carry_armed`) {
			got = mappingActive
		}
	}
	if got != want {
		t.Fatalf("release 1's mapping is %s, want it %s", got, want)
	}
}

func (r *copiesRig) servedBy(process *dispatchProcess) *copiesRig {
	served := *r
	served.dispatch, served.moved = process, nil
	return &served
}

// keysCase does each act through the process that writes its posts. other is the same case seen
// through the second process.
type keysCase struct {
	*copiesCase
	reader *dispatchProcess
}

func (r *copiesRig) newKeysCase(t *testing.T, writer, reader *dispatchProcess) *keysCase {
	t.Helper()
	return &keysCase{copiesCase: r.servedBy(writer).newCase(t, true), reader: reader}
}

func (c *keysCase) other() *copiesCase {
	seen := *c.copiesCase
	seen.copiesRig = c.servedBy(c.reader)
	return &seen
}

type keysRow struct {
	name   string
	before func(c *keysCase)
	run    func(c *keysCase)
}

type keysRun struct {
	name string
	c    *keysCase
	run  func(c *keysCase)
}

type keysWay struct {
	name           string
	writer, reader *dispatchProcess
}

func (r *copiesRig) prepareKeysRows(t *testing.T, rows []keysRow, ways ...keysWay) []keysRun {
	t.Helper()
	var runs []keysRun
	for _, row := range rows {
		for _, way := range ways {
			c := r.newKeysCase(t, way.writer, way.reader)
			if row.before != nil {
				row.before(c)
			}
			r.moved = append(r.moved, c.moved...)
			runs = append(runs, keysRun{name: row.name + "/" + way.name, c: c, run: row.run})
		}
	}
	return runs
}

func runKeysCases(t *testing.T, runs []keysRun) {
	t.Helper()
	for _, one := range runs {
		t.Run(one.name, func(t *testing.T) {
			t.Parallel()
			one.c.t = t
			one.run(one.c)
		})
	}
}

func (p *keysPair) ways() []keysWay {
	return []keysWay{{"A writes", p.first, p.second}, {"B writes", p.second, p.first}}
}

func (r *copiesRig) activate(t *testing.T) {
	t.Helper()
	r.requireMapping(t, mappingAbsent)
	r.migrate(t)
	r.requireMapping(t, mappingActive)
}

func runKeysRows(t *testing.T, rows []keysRow) {
	t.Helper()
	t.Parallel()
	pair := startKeysPair(t)
	runs := pair.prepareKeysRows(t, rows, pair.ways()...)
	pair.activate(t)
	runKeysCases(t, runs)
}

type keyedSend struct {
	key      string
	delivery contracts.DispatchCommentDelivery
}

// spelledID shows the members that a marked send's id encodes, since two ids that differ in one
// member look alike.
func spelledID(id string) string {
	at := strings.LastIndex(id, ":") + 1
	members, err := base64.RawURLEncoding.DecodeString(id[at:])
	if id == "" || err != nil {
		return id
	}
	return id[:at] + string(members)
}

func (s keyedSend) String() string {
	members := s.delivery
	text := fmt.Sprintf("key %s, attempt %d, %s, comment %q, target %q", s.key, members.Attempt, members.Mode, members.CommentID, members.Target)
	if members.EventKey != "" || members.EventID != "" {
		text += fmt.Sprintf(", event_key %s, event_id %s", members.EventKey, spelledID(members.EventID))
	}
	if members.Retry || members.RetryKey != "" {
		text += fmt.Sprintf(", retry %t, retry_key %s", members.Retry, spelledID(members.RetryKey))
	}
	if members.RetryNumber != nil {
		text += fmt.Sprintf(", retry_number %d", *members.RetryNumber)
	}
	return text
}

func spelledSends(sends []keyedSend) string {
	lines := make([]string, len(sends))
	for index, send := range sends {
		lines[index] = "  " + send.String()
	}
	return strings.Join(lines, "\n")
}

func (c *keysCase) sendsOf(post string) []keyedSend {
	c.t.Helper()
	var sends []keyedSend
	for _, sent := range c.front.sentOf(post) {
		var request listenerwire.MessageBody
		c.decode("a send's request", sent.body, &request)
		sends = append(sends, keyedSend{key: request.IdempotencyKey, delivery: sent.delivery})
	}
	return sends
}

func (c *keysCase) sameSend(a, b keyedSend) bool {
	return a.key == b.key && jsonBody(c.t, a.delivery) == jsonBody(c.t, b.delivery)
}

func (c *keysCase) requireSent(what string, got, want []keyedSend) {
	c.t.Helper()
	if !slices.EqualFunc(got, want, c.sameSend) {
		c.t.Errorf("%s: the listener gets\n%s\nwant\n%s", what, spelledSends(got), spelledSends(want))
	}
}

func (c *keysCase) requireSends(what, post string, want ...keyedSend) {
	c.t.Helper()
	c.requireSent(what, c.sendsOf(post), want)
}

// requireSendsAcrossTries is requireSends where a send with no answer goes out again, some number of
// times, before the act under test.
func (c *keysCase) requireSendsAcrossTries(what, post string, want ...keyedSend) {
	c.t.Helper()
	c.requireSent(what, slices.CompactFunc(c.sendsOf(post), c.sameSend), want)
}

func (c *keysCase) requireSendsInAnyOrder(what, post string, want ...keyedSend) {
	c.t.Helper()
	byText := func(a, b keyedSend) int { return strings.Compare(a.String(), b.String()) }
	c.requireSent(what, slices.SortedFunc(slices.Values(c.sendsOf(post)), byText), slices.SortedFunc(slices.Values(want), byText))
}

// keyedMention spells the sends of one mention from the check's words, not from the functions that
// Dispatch makes them with. An empty event leaves them unmarked.
type keyedMention struct {
	c                   *keysCase
	post, target, event string
	key                 func(mode string) string
}

func (c *keysCase) underMentionKey(post, target, mentionMode, event string) keyedMention {
	return keyedMention{c: c, post: post, target: target, event: event, key: func(string) string {
		return post + ":" + target + ":" + mentionMode
	}}
}

func (c *keysCase) underMessageKeys(post, target, event string) keyedMention {
	return keyedMention{c: c, post: post, target: target, event: event, key: func(mode string) string { return post + ":" + mode }}
}

func (m keyedMention) first(mode string) keyedSend {
	m.c.t.Helper()
	return m.send(1, mode, false)
}

func (m keyedMention) retry(attempt int, mode string) keyedSend {
	m.c.t.Helper()
	return m.send(attempt, mode, true)
}

func (m keyedMention) send(attempt int, mode string, retry bool) keyedSend {
	m.c.t.Helper()
	send := keyedSend{key: m.key(mode), delivery: contracts.DispatchCommentDelivery{
		Attempt: attempt, Mode: mode, CommentID: m.post, Target: m.target,
	}}
	if m.event == "" {
		return send
	}
	texts := m.c.versions[m.post]
	text := texts[len(texts)-1]
	send.delivery.EventKey = m.event
	send.delivery.EventID = copiesTuple(m.c.t, "dispatch-comment:v1:", m.post, m.target, attempt, mode, text)
	if retry {
		send.delivery.Retry = true
		send.delivery.RetryKey = copiesTuple(m.c.t, "dispatch-retry:v1:", m.event, m.target, mode, text, nil)
	}
	return send
}

// messageSend is a send as it was before the marks: a message's delivery part names neither the post
// nor the target.
func messageSend(post string, attempt int, mode string) keyedSend {
	return keyedSend{key: post + ":" + mode, delivery: contracts.DispatchCommentDelivery{Attempt: attempt, Mode: mode}}
}

func (c *keysCase) eventKey(post, kind string) string {
	c.t.Helper()
	return "dispatch-" + readCopiesRow[string](c.t, c.copiesRig, "the one "+kind+" of a post", `
		select case count(*) when 1 then min(id)::text else format('%s events', count(*)) end
		from events where type = $2 and payload ->> 'id' = $1
	`, post, kind)
}

func (c *keysCase) sessionNamed(id *string) string {
	if id == nil {
		return "nobody"
	}
	return c.names["session:"+*id]
}

func (c *keysCase) requireForm(what, post, want string) {
	c.t.Helper()
	if got := readCopiesRow[string](c.t, c.copiesRig, "a post's key form", `
		select coalesce(send_key_form, 'none') from comments where id = $1
	`, post); got != want {
		c.t.Errorf("%s: the post records the key form %q, want %q", what, got, want)
	}
}

func (c *keysCase) requireMessageTarget(post, want string) {
	c.t.Helper()
	if got := readCopiesRow[string](c.t, c.copiesRig, "the target on the post's message side", `
		select coalesce(target, 'none') from messages where id = $1
	`, post); got != want {
		c.t.Fatalf("the post's message side has the target %q, want %q", got, want)
	}
}

// settles waits for an attempt's outcome and then compares it, so that a wrong outcome fails at once
// and not when the wait for the right one gives up.
func settles(c *copiesCase, what, want string, read func() (copiesAttempt, bool)) copiesAttempt {
	c.t.Helper()
	attempt := testwait.Until(c.t, what+" to have its outcome", func() (copiesAttempt, bool) {
		seen, found := read()
		return seen, found && seen.State != "pending"
	})
	if got := strings.TrimSuffix(attempt.String(), withTheLine); got != want {
		c.t.Errorf("%s ends as %q, want %q", what, got, want)
	}
	return attempt
}

func attemptSettles(c *copiesCase, post, target string, number int, want string) copiesAttempt {
	c.t.Helper()
	return settles(c, fmt.Sprintf("attempt %d at %s", number, c.names[target]), want, func() (copiesAttempt, bool) {
		return c.attempt(post, target, number)
	})
}

func messageAttemptSettles(c *copiesCase, post string, number int, want string) copiesAttempt {
	c.t.Helper()
	return settles(c, fmt.Sprintf("attempt %d of the message", number), want, func() (copiesAttempt, bool) {
		var read struct {
			Message struct {
				Deliveries []copiesAttempt `json:"deliveries"`
			} `json:"message"`
		}
		c.decode("a message", c.dispatch.call(c.t, http.MethodGet, "/api/v1/messages/"+post, "", http.StatusOK), &read)
		at := slices.IndexFunc(read.Message.Deliveries, func(a copiesAttempt) bool { return a.Attempt == number })
		if at < 0 {
			return copiesAttempt{}, false
		}
		return read.Message.Deliveries[at], true
	})
}

func requireNumber(c *copiesCase, what string, got, want int) {
	c.t.Helper()
	if got != want {
		c.t.Fatalf("%s answers attempt %d, want %d", what, got, want)
	}
}

func (c *keysCase) addressRows(query, post string) []string {
	c.t.Helper()
	rows, err := c.database.Pool.Query(testwait.Context(c.t), query, post)
	if err != nil {
		c.t.Fatalf("read a post's attempt addresses: %v", err)
	}
	addresses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var number, target string
		var local int
		err := row.Scan(&number, &target, &local)
		return fmt.Sprintf("%s=%s/%d", number, c.names[target], local), err
	})
	if err != nil {
		c.t.Fatalf("read a post's attempt addresses: %v", err)
	}
	return addresses
}

// addressesOf are a post's attempts as <number on the post>=<target>/<number at the target>. A post
// with both sides has to hold the same ones on each.
func (c *keysCase) addressesOf(post string) []string {
	c.t.Helper()
	comment := c.addressRows(`
		select coalesce(post_attempt::text, 'none'), target, attempt from comment_deliveries
		where comment_id = $1 order by post_attempt, target, attempt
	`, post)
	message := c.addressRows(`
		select attempt::text, coalesce(comment_target, 'none'), coalesce(comment_attempt, 0) from message_deliveries
		where message_id = $1 order by attempt
	`, post)
	if len(message) > 0 && !slices.Equal(comment, message) {
		c.t.Errorf("the post's comment side holds the attempts %q and its message side %q, want the same", comment, message)
	}
	return comment
}

func (c *keysCase) requireAddresses(what, post string, want ...string) {
	c.t.Helper()
	if got := c.addressesOf(post); !slices.Equal(got, want) {
		c.t.Fatalf("%s the post has the attempts %q, want %q", what, got, want)
	}
}

// attemptRows are the rows of one attempt on both sides and of each intent that names it, without
// the columns left out.
func (c *keysCase) attemptRows(post, target string, number int, leftOut ...string) string {
	c.t.Helper()
	return readCopiesRow[string](c.t, c.copiesRig, "an attempt's rows", `
		with sides as (
			select (select to_jsonb(d) from comment_deliveries d
			        where d.comment_id = $1 and d.target = $2 and d.attempt = $3) as comment,
			       (select to_jsonb(m) from message_deliveries m
			        where m.message_id = $1 and m.comment_target = $2 and m.comment_attempt = $3) as message
		)
		select concat_ws(E'\n', 'comment side: ' || (comment - $4::text[])::text, 'message side: ' || (message - $4::text[])::text, (
			select string_agg('intent: ' || (to_jsonb(i) - $4::text[])::text, E'\n' order by i.post_kind)
			from delivery_intents i
			where i.post_id = $1 and i.target = $2
			  and i.attempt = case when i.post_kind = 'comment' then $3 else (message ->> 'attempt')::int end
		)) from sides
	`, post, target, number, append([]string{}, leftOut...))
}

func (c *keysCase) requireSameRows(what, before, after string) {
	c.t.Helper()
	if after != before {
		c.t.Errorf("%s changes the attempt from\n%s\nto\n%s", what, before, after)
	}
}

func (c *keysCase) moment() asof.Cut {
	c.t.Helper()
	at := readCopiesRow[time.Time](c.t, c.copiesRig, "the database's clock", `select clock_timestamp()`)
	testwait.Until(c.t, "the database's clock to pass the moment of a later read", func() (bool, bool) {
		past := readCopiesRow[bool](c.t, c.copiesRig, "the database's clock", `select clock_timestamp() > $1`, at)
		return past, past
	})
	return asof.CutAt(at)
}

func (c *keysCase) release1Comment(mode string, targets ...string) string {
	c.t.Helper()
	comment := model.Comment{
		ID: uuid.NewString(), IssueKey: &c.issue, Author: release1Author, Body: c.newText(), Deliveries: []model.CommentDelivery{},
	}
	c.asRelease1("a comment", comment.ID, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
		if err := tx.QueryRow(ctx, `
			insert into comments (id, issue_key, author, body) values ($1, $2, $3, $4) returning created_at
		`, comment.ID, c.issue, []byte(jsonBody(c.t, release1Author)), comment.Body).Scan(&comment.CreatedAt); err != nil {
			return err
		}
		if err := c.release1Mentions(ctx, tx, &comment, mode, false, targets); err != nil {
			return err
		}
		created, err := broker.Append(ctx, tx, model.Event{
			IssueKey: &c.issue, Type: "comment.created", Actor: release1Author, Payload: model.CommentEventPayload{Comment: comment},
		})
		if err != nil {
			return err
		}
		if err := release1Intents(ctx, tx, comment.ID, created, targets); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			update delivery_intents set dedupe_id = post_id::text || ':' || target || ':' || delivery where post_id = $1
		`, comment.ID)
		return err
	})
	c.versions[comment.ID] = []string{""}
	return comment.ID
}

// release1DirectPost writes a direct post whose first attempt has failed. Its event is published
// already, as where release 1 holds the publisher hold: no case here is about that event's copies.
func (c *keysCase) release1DirectPost(s *copiesSession) string {
	c.t.Helper()
	comment := model.Comment{ID: uuid.NewString(), Author: release1Author, Body: c.newText(), Deliveries: []model.CommentDelivery{}}
	c.asRelease1("a direct post", comment.ID, func(ctx context.Context, tx pgx.Tx, broker *events.Broker) error {
		if err := tx.QueryRow(ctx, `
			insert into comments (id, author, body, direct_session_id, moved, send_key_form)
			values ($1, $2, $3, $4, true, 'message') returning created_at
		`, comment.ID, []byte(jsonBody(c.t, release1Author)), comment.Body, s.id).Scan(&comment.CreatedAt); err != nil {
			return err
		}
		if err := c.release1Mentions(ctx, tx, &comment, "steer", true, []string{s.target()}); err != nil {
			return err
		}
		created, err := broker.Append(ctx, tx, model.Event{
			Type: "comment.created", Actor: release1Author, Payload: model.CommentEventPayload{Comment: comment},
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update events set published_at = now() where id = $1`, created.ID); err != nil {
			return err
		}
		if err := release1Intents(ctx, tx, comment.ID, created, []string{s.target()}); err != nil {
			return err
		}
		return failRelease1Attempts(ctx, tx, comment.ID)
	})
	c.versions[comment.ID] = []string{""}
	return comment.ID
}

// release1RetryOf writes release 1's own Retry of a message that it moved: an attempt that a comment
// intent alone names, which release 1 alone sends.
func (c *keysCase) release1RetryOf(message, target, mode string) (attempt int) {
	c.t.Helper()
	c.asRelease1("a Retry of a moved message", message, func(ctx context.Context, tx pgx.Tx, _ *events.Broker) error {
		if err := tx.QueryRow(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at, requested_by, person_retry)
			select $1, $2, p.comment_attempt, p.post_attempt, $3, 'pending', now(), $4::jsonb, true
			from public.reserve_post_attempt($1, $2) p
			returning attempt
		`, message, target, mode, []byte(jsonBody(c.t, release1Author))).Scan(&attempt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason,
			                              delivery, connected_only, dedupe_id, claimed_at)
			select 'comment', d.comment_id, d.target, d.attempt, e.id, 'issue:' || e.issue_key, e.seq, split_part(d.target, ':', 2), 'mention',
			       d.delivery, false, d.comment_id::text || ':' || d.delivery, d.claimed_at
			from comment_deliveries d
			join events e on e.type = 'message.created' and e.payload ->> 'id' = d.comment_id::text
			where d.comment_id = $1 and d.target = $2 and d.attempt = $3
		`, message, target, attempt)
		return err
	})
	return attempt
}

func (c *keysCase) projectDocument() string {
	c.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	answer := c.person(http.MethodPost, "/api/v1/projects/"+c.project+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n\nA document that no issue holds.\n"}, http.StatusCreated)
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		c.t.Fatalf("read a project document back: %v: %s", err, answer)
	}
	return uploaded.Artifact.ID
}
