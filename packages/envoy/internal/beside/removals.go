package beside

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	removalsPage         = 200
	removalsStartupWait  = 3 * time.Second
	removalsLongestWait  = time.Hour
	followClockAllowance = 2 * time.Second
	removalNotFound      = "UNSUBSCRIBE_REQUEST_NOT_FOUND"
)

var removalsWait = time.Minute

var removableKinds = []string{"issue", "document", "project"}

type removalRequest struct {
	EventID string
	Topics  []string
	At      time.Time
}

type removal struct {
	EventID string `json:"event_id"`
	Left    bool   `json:"left,omitempty"`
}

type openRemovals struct {
	Items []struct {
		EventID     string    `json:"event_id"`
		Topics      []string  `json:"topics"`
		RequestedAt time.Time `json:"requested_at"`
	} `json:"items"`
}

func removalOf(e listenerwire.Envelope, event dispatchEvent) removalRequest {
	r := removalRequest{EventID: e.EventID, Topics: event.Payload.Topics}
	if at, err := time.Parse(time.RFC3339Nano, event.CreatedAt); err == nil {
		r.At = at
	} else if e.IssuedAt > 0 {
		r.At = time.UnixMilli(e.IssuedAt)
	}
	return r
}

func removable(topic string) bool {
	topic = fullTopic(topic)
	if !wellFormed(topic) {
		return false
	}
	if _, pull := readPullRequestTopic(topic); pull {
		return true
	}
	rest, dispatch := strings.CutPrefix(topic, bus.DispatchTopicPrefix)
	kind, rest, _ := strings.Cut(rest, ".")
	key, _, _ := strings.Cut(rest, ".")
	return dispatch && slices.Contains(removableKinds, kind) && key != "" && key != "*" && key != ">"
}

func (a *asked) followedAfter(topic string, at time.Time) bool {
	since, known := a.Since[topic]
	return known && followedAfter(since, at)
}

func followedAfter(since int64, at time.Time) bool {
	return !at.IsZero() && time.UnixMilli(since).After(at.Add(followClockAllowance))
}

func (m *Mail) removalSaved(d *delivery) bool {
	if d.removal == nil {
		return true
	}
	if err := m.cfg.RemovalAsked(*d.removal); err != nil {
		m.cfg.Log.Warn("an unsubscribe request is not on the disk, and its message stays open until it is", "request", d.removal.EventID, "error", err)
		return false
	}
	d.removal = nil
	return true
}

func (l *link) removalAsked(r removalRequest) error {
	var named, foreign []string
	for _, topic := range r.Topics {
		if removable(topic) {
			named = append(named, fullTopic(topic))
		} else {
			foreign = append(foreign, topic)
		}
	}
	if len(foreign) > 0 {
		l.Log.Warn("an unsubscribe request names topics that are neither Dispatch's nor a pull request's, and the session keeps them",
			"request", r.EventID, "topics", foreign)
	}
	err := l.change(func(a *asked) {
		if slices.ContainsFunc(a.Removals, func(each removal) bool { return each.EventID == r.EventID }) {
			return
		}
		a.Topics = slices.DeleteFunc(a.Topics, func(topic string) bool { return slices.Contains(named, topic) && !a.followedAfter(topic, r.At) })
		for _, topic := range named {
			base, isBase := namedPullRequestBase(topic)
			if !isBase || a.askedForPullAfter(base, r.At) {
				continue
			}
			if !slices.Contains(a.OptedOut, base) {
				a.OptedOut = append(a.OptedOut, base)
			}
			if !r.At.IsZero() {
				if a.OptedOutAt == nil {
					a.OptedOutAt = make(map[string]int64)
				}
				a.OptedOutAt[base] = max(a.OptedOutAt[base], r.At.UnixMilli())
			}
		}
		a.forgetClosing(func(follow savedFollow) bool {
			if a.baseOptedOut(follow.Topic) {
				return true
			}
			return slices.Contains(named, follow.Topic) && !followedAfter(follow.Since, r.At)
		})
		a.Leaving = append(a.Leaving, without(named, a.Leaving)...)
		if r.EventID != "" && l.DispatchURL != "" {
			a.Removals = append(a.Removals, removal{EventID: r.EventID})
		}
	})
	if err != nil {
		return err
	}
	l.again()
	return nil
}

func (a *asked) askedForPullAfter(base string, at time.Time) bool {
	newer := func(follow savedFollow) bool {
		derived, part := pullRequestBase(follow.Topic)
		return (follow.Topic == base || part && derived == base) && followedAfter(follow.Since, at)
	}
	for _, topic := range a.Topics {
		if newer(savedFollow{Topic: topic, Since: a.Since[topic]}) {
			return true
		}
	}
	closed := a.Closing[strings.TrimPrefix(base, bus.NotificationTopicPrefix+"github.")]
	return slices.ContainsFunc(closed.Restore, newer)
}

func (l *link) readRemovalsAtStart(ctx context.Context) {
	first, cancel := context.WithTimeout(ctx, removalsStartupWait)
	read := l.removalsRead(first)
	cancel()
	if read {
		return
	}
	go func() {
		for wait := removalsWait; ; wait = min(2*wait, removalsLongestWait) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if l.removalsRead(ctx) {
				return
			}
		}
	}()
}

func (l *link) removalsRead(ctx context.Context) bool {
	err := l.readRemovals(ctx)
	if err != nil {
		l.Log.Warn("the unsubscribe requests of this session are not read yet, and are asked for again", "error", err)
	}
	return err == nil
}

func (l *link) readRemovals(ctx context.Context) error {
	if l.DispatchURL == "" {
		return nil
	}
	l.asking.Lock()
	defer l.asking.Unlock()
	var open []removalRequest
	for {
		var page openRemovals
		address := fmt.Sprintf("%s/api/v2/agents/%s/unsubscribe-requests?limit=%d&offset=%d", l.DispatchURL, url.PathEscape(l.session), removalsPage, len(open))
		if err := l.call(ctx, http.MethodGet, address, nil, &page); err != nil {
			return err
		}
		for _, item := range page.Items {
			open = append(open, removalRequest{EventID: item.EventID, Topics: item.Topics, At: item.RequestedAt})
		}
		if len(page.Items) < removalsPage {
			break
		}
	}
	for _, r := range open {
		if err := l.removalAsked(r); err != nil {
			return err
		}
	}
	return nil
}

func (l *link) removalsLeft(pending []removal) error {
	if !slices.ContainsFunc(pending, func(r removal) bool { return !r.Left }) {
		return nil
	}
	err := l.change(func(a *asked) {
		for at, r := range a.Removals {
			if slices.ContainsFunc(pending, func(was removal) bool { return was.EventID == r.EventID }) {
				a.Removals[at].Left = true
			}
		}
	})
	if err != nil {
		return err
	}
	select {
	case l.reports <- struct{}{}:
	default:
	}
	return nil
}

func (l *link) keepReporting(ctx context.Context) {
	wait := removalsWait
	var next <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.reports:
		case <-next:
		}
		if err := l.report(ctx); err != nil {
			l.Log.Warn("Dispatch did not take the report of an unsubscribe request, which is sent again", "error", err, "again_after", wait)
			next, wait = time.After(wait), min(2*wait, removalsLongestWait)
			continue
		}
		next, wait = nil, removalsWait
	}
}

func (l *link) report(ctx context.Context) error {
	if l.DispatchURL == "" {
		return nil
	}
	l.asking.Lock()
	defer l.asking.Unlock()
	for _, r := range l.wants().Removals {
		if !r.Left {
			continue
		}
		address := l.DispatchURL + "/api/v2/agents/" + url.PathEscape(l.session) + "/unsubscribe-requests/" + url.PathEscape(r.EventID) + "/report"
		status, raw, err := l.exchange(ctx, http.MethodPut, address, map[string]map[string]string{"actor": {"kind": "session", "id": l.session}})
		if err == nil && status/100 != 2 && (status != http.StatusNotFound || dispatchCode(raw) != removalNotFound) {
			err = &refusal{status: status, body: string(raw)}
		}
		if err != nil {
			return fmt.Errorf("the report of unsubscribe request %s: %w", r.EventID, err)
		}
		if err := l.change(func(a *asked) {
			a.Removals = slices.DeleteFunc(a.Removals, func(each removal) bool { return each.EventID == r.EventID })
		}); err != nil {
			return err
		}
	}
	return nil
}

func dispatchCode(body []byte) string {
	var said struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &said) != nil {
		return ""
	}
	return said.Code
}
