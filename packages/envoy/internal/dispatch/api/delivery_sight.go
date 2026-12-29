package api

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
