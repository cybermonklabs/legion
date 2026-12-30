package api

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const hiddenDeliveryError = "the delivery failed"

// The listener's failure texts name a session after one of these words, also where the attempt itself names none.
// Postgres reads the pattern too (hiddenCommentRecipients), so it keeps to the syntax that both share.
var sessionInFailure = regexp.MustCompile(`(?:session|holder) ([^\s;:,()]+)`)

// titleInFailure is the one failure text that quotes a session's title (resolveDeliveryTarget). A title can hold
// parentheses, so it ends at the last one before the words that follow it. Postgres reads this pattern too.
var titleInFailure = regexp.MustCompile(`(?s)session ([^\s;:,()]+) \((.+)\) does not advertise `)

func quotedTitle(failure *string) (session, title string, quotes bool) {
	if failure == nil {
		return "", "", false
	}
	match := titleInFailure.FindStringSubmatch(*failure)
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

// deliveryIdentity is what one attempt tells about the session that it went to. target is the post's own
// word for its addressee, which every reader of the post may read. title is nil where the attempt records none.
type deliveryIdentity struct {
	target   string
	session  string
	title    *string
	failures []**string
	clear    func()
}

func commentDeliveryIdentity(attempt *model.CommentDelivery) deliveryIdentity {
	return deliveryIdentity{
		target: attempt.Target, session: deref(attempt.SessionID),
		failures: []**string{&attempt.Error, &attempt.ResolveError},
		clear:    func() { attempt.SessionID, attempt.EnvelopeID = nil, nil },
	}
}

func messageDeliveryIdentity(target string, attempt *model.MessageDelivery) deliveryIdentity {
	return deliveryIdentity{
		target: target, session: attempt.SessionID,
		failures: []**string{&attempt.Error},
		clear:    func() { attempt.SessionID, attempt.EnvelopeID = "", nil },
	}
}

func (d deliveryIdentity) sessions() []string {
	var named []string
	if d.session != "" {
		named = append(named, d.session)
	}
	for _, failure := range d.failures {
		named = append(named, d.sessionsIn(*failure)...)
	}
	return named
}

// tellsOfNoSession is that failure says of the session which target names what it says of one that does not exist.
func (d deliveryIdentity) tellsOfNoSession(failure string) bool {
	rest, found := strings.CutPrefix(failure, contracts.NoLiveSession+" "+strings.TrimPrefix(d.target, "session:"))
	return found && (rest == "" || strings.HasPrefix(rest, ";"))
}

func (d deliveryIdentity) sessionsIn(failure *string) []string {
	if failure == nil || d.tellsOfNoSession(*failure) {
		return nil
	}
	var named []string
	for _, match := range sessionInFailure.FindAllStringSubmatch(*failure, -1) {
		named = append(named, match[1])
	}
	return named
}

// titled are the sessions whose title the attempt tells: its own, and one that a failure quotes.
func (d deliveryIdentity) titled() []string {
	var named []string
	if d.session != "" && d.title != nil && *d.title != "" {
		named = append(named, d.session)
	}
	for _, failure := range d.failures {
		if session, _, quotes := quotedTitle(*failure); quotes {
			named = append(named, session)
		}
	}
	return named
}

// hide takes the hidden sessions from the attempt, and reports whether it changed anything. It leaves a session that
// target itself names: without it, the attempt would tell that session from one that does not exist, whose id every
// reader gets.
func (d deliveryIdentity) hide(hidden func(sessionID string) bool) bool {
	changed, reached := false, d.session != "" && hidden(d.session)
	for _, failure := range d.failures {
		names := reached && *failure != nil && strings.Contains(**failure, d.session) && !d.tellsOfNoSession(**failure)
		for _, sessionID := range d.sessionsIn(*failure) {
			names = names || hidden(sessionID)
		}
		if names {
			*failure, changed = new(hiddenDeliveryError), true
		}
	}
	if !reached {
		return changed
	}
	changed = d.retitle(func(string, string) string { return "" }) || changed
	if d.target == "session:"+d.session {
		return changed
	}
	d.clear()
	return true
}

// retitle gives the attempt the title that titleOf answers for its session, and reports whether it changed anything.
// A title recorded without a session goes, since nothing says who may read it, and so does a failure that quotes a
// title which is not the one that the reader gets.
func (d deliveryIdentity) retitle(titleOf func(session, recorded string) string) bool {
	changed := false
	for _, failure := range d.failures {
		if session, quoted, quotes := quotedTitle(*failure); quotes && titleOf(session, quoted) != quoted {
			*failure, changed = new(hiddenDeliveryError), true
		}
	}
	if d.title == nil || *d.title == "" {
		return changed
	}
	recorded, title := *d.title, ""
	if d.session != "" {
		title = titleOf(d.session, recorded)
	}
	if title == recorded {
		return changed
	}
	for _, failure := range d.failures {
		if *failure != nil && strings.Contains(**failure, recorded) {
			*failure = new(hiddenDeliveryError)
		}
	}
	*d.title = title
	return true
}

// titleFrom is the title that a reader gets of a session that they see, where a post recorded one. titles is what
// visibleSessionTitles answers, which leaves out a session whose recorded title stands.
func titleFrom(titles map[string]string, session, recorded string) string {
	if titles == nil {
		return ""
	}
	if title, held := titles[session]; held {
		return title
	}
	return recorded
}

// hideDeliverySessions takes from each attempt what names a session that the caller may not see, or quotes a title
// that they may not read, and leaves its state: that is a fact of the post. An error leaves no attempt that names a
// session.
func (s *server) hideDeliverySessions(ctx context.Context, q store.Queryer, attempts []deliveryIdentity) error {
	viewer, err := s.currentViewer(ctx)
	if err == nil && access.SeesEveryRow(viewer) {
		return nil
	}
	var hidden map[string]bool
	if err == nil {
		var named []string
		for _, attempt := range attempts {
			named = append(named, attempt.sessions()...)
		}
		hidden, err = hiddenSessions(ctx, q, viewer, named)
	}
	var titles map[string]string
	if err == nil {
		var titled []string
		for _, attempt := range attempts {
			titled = append(titled, attempt.titled()...)
		}
		titled = slices.DeleteFunc(titled, func(sessionID string) bool { return hidden[sessionID] })
		if len(titled) > 0 {
			titles, err = s.visibleSessionTitlesOn(ctx, q, titled)
		}
	}
	hides := func(sessionID string) bool { return err != nil || hidden[sessionID] }
	for _, attempt := range attempts {
		attempt.hide(hides)
		attempt.retitle(func(sessionID, recorded string) string {
			if hides(sessionID) {
				return ""
			}
			return titleFrom(titles, sessionID, recorded)
		})
	}
	return err
}

func hiddenSessions(ctx context.Context, q store.Queryer, viewer model.Viewer, sessionIDs []string) (map[string]bool, error) {
	if len(sessionIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select distinct named.id from unnest($1::text[]) as named(id)
		where not `+access.SessionClause("named.id", "$2"), sessionIDs, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which receiving sessions the caller sees: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which receiving sessions the caller sees: %w", err)
	}
	hidden := make(map[string]bool, len(ids))
	for _, id := range ids {
		hidden[id] = true
	}
	return hidden, nil
}

func (s *server) hideCommentRecipients(ctx context.Context, q store.Queryer, lists ...[]model.Comment) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var attempts []deliveryIdentity
	for _, comments := range lists {
		for index := range comments {
			comment := &comments[index]
			for at := range comment.Deliveries {
				attempts = append(attempts, commentDeliveryIdentity(&comment.Deliveries[at]))
			}
			for at := range comment.Mentions {
				mention := &comment.Mentions[at]
				if strings.HasPrefix(mention.Target, "role:") {
					attempts = append(attempts, deliveryIdentity{
						target: mention.Target, session: deref(mention.SessionID), clear: func() { mention.SessionID = nil },
					})
				}
			}
		}
	}
	return s.hideDeliverySessions(ctx, q, attempts)
}

func (s *server) hideMessageRecipients(ctx context.Context, q store.Queryer, messages ...*model.Message) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var attempts []deliveryIdentity
	for _, message := range messages {
		for at := range message.Deliveries {
			attempts = append(attempts, messageDeliveryIdentity(messageTarget(message.Target), &message.Deliveries[at]))
		}
	}
	return s.hideDeliverySessions(ctx, q, attempts)
}

// hideCommittedRecipients is for an answer whose write has committed: a failure to judge it no longer refuses it.
func (s *server) hideCommittedRecipients(ctx context.Context, attempts ...deliveryIdentity) {
	if err := s.hideDeliverySessions(ctx, s.deps.Store.Pool, attempts); err != nil {
		s.log().Warn("dispatch: answered a write without the session it reached", "error", err)
	}
}

// hiddenCommentRecipients is what a kept comment list and its ETag add to the comments' own watermark: a session that
// becomes hidden after a delivery, or a title that its reader no longer gets, changes the answer and writes no comment
// row.
func (s *server) hiddenCommentRecipients(ctx context.Context, owner owner) (string, error) {
	viewer, err := s.currentViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return "", err
	}
	column, value, err := commentOwnerColumn(owner)
	if err != nil {
		return "", err
	}
	var hidden string
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(string_agg(distinct withheld.name, ' ' order by withheld.name), '')
		from comments c
		join comment_deliveries d on d.comment_id = c.id
		cross join lateral (select `+store.ReportedErrorSQL("d.")+` as words) told
		cross join lateral (
			select 'the words of ' || d.error_event_id as name where told.words = '`+store.WithheldReason+`'
			union all
			select 'the answer ' || d.reply_id where not exists (select from comments answer where answer.id = d.reply_id)
			union all
			select named.id
			from (
				select d.session_id
				union all
				select found[1] from regexp_matches(concat_ws(' ', told.words, d.resolve_error), $3, 'g') as found
			) as named(id)
			where named.id is not null and not `+access.SessionClause("named.id", "$2")+`
			union all
			select 'title of ' || quoted.parts[1]
			from (values (told.words), (d.resolve_error)) as failure(message)
			cross join lateral regexp_match(failure.message, $4) as quoted(parts)
			left join lateral public.session_title_readable(quoted.parts[1], $2::jsonb) stored on true
			where quoted.parts is not null and case when stored.present then coalesce(stored.title, '') <> quoted.parts[2]
				else not `+access.SessionContentClause("quoted.parts[1]", "$2")+` end
		) as withheld
		where c.`+column+` = $1`,
		value, access.VisibilityArgument(viewer), sessionInFailure.String(), titleInFailure.String()).Scan(&hidden); err != nil {
		return "", fmt.Errorf("read which sessions a comment list hides: %w", err)
	}
	return hidden, nil
}
