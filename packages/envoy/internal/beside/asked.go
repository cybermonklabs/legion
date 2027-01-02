package beside

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	causes "github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/listenerwire"
)

type asked struct {
	Topics        []string                `json:"topics,omitempty"`
	Leaving       []string                `json:"leaving,omitempty"`
	Role          string                  `json:"role,omitempty"`
	Refused       []TopicRefusal          `json:"refused,omitempty"`
	Session       string                  `json:"session,omitempty"`
	Conversations []string                `json:"conversations,omitempty"`
	Lost          string                  `json:"lost,omitempty"`
	CutOff        string                  `json:"cut_off,omitempty"`
	News          []news                  `json:"news,omitempty"`
	Instance      string                  `json:"instance,omitempty"`
	Since         map[string]int64        `json:"since,omitempty"`
	Removals      []removal               `json:"removals,omitempty"`
	Closing       map[string]pullClose    `json:"closing_pulls,omitempty"`
	Reopened      map[string]pullDelivery `json:"reopened_pulls,omitempty"`
	OptedOut      []string                `json:"pr_base_opt_outs,omitempty"`
	OptedOutAt    map[string]int64        `json:"pr_base_opt_out_times,omitempty"`
}

type pullDelivery struct {
	At       int64  `json:"at"`
	IssuedAt int64  `json:"issued_at"`
	Stream   string `json:"stream"`
	Sequence uint64 `json:"sequence"`
	SeenAt   int64  `json:"seen_at,omitempty"`
	Merged   bool   `json:"merged,omitempty"`
}

func (p pullDelivery) after(previous pullDelivery) bool {
	if p.At != previous.At {
		return p.At > previous.At
	}
	if p.Stream == previous.Stream {
		return p.Sequence > previous.Sequence
	}
	return p.IssuedAt > previous.IssuedAt
}

func reopenedAfterClose(reopened, closed int64, merged bool) bool {
	return !merged && (reopened == 0 || closed == 0 || reopened >= closed)
}

func followRequestedAfterClose(since, issuedAt int64) bool {
	return issuedAt != 0 && since > issuedAt
}

type savedFollow struct {
	Topic string `json:"topic"`
	Since int64  `json:"since"`
}

type pullClose struct {
	Delivery pullDelivery  `json:"delivery"`
	Topics   []string      `json:"topics"`
	Restore  []savedFollow `json:"restore,omitempty"`
	Left     bool          `json:"left,omitempty"`
}

type TopicRefusal struct {
	Topic  string `json:"topic"`
	Reason string `json:"reason"`
}

type news struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Wakes bool   `json:"wakes,omitempty"`
}

func readAsked(file string) (asked, error) {
	var a asked
	if file == "" {
		return a, nil
	}
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(f)
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return a, err
	}
	info, err := f.Stat()
	if err != nil {
		return a, err
	}
	modified := info.ModTime().UnixMilli()
	for _, topic := range a.Topics {
		if _, known := a.Since[topic]; known {
			continue
		}
		if a.Since == nil {
			a.Since = make(map[string]int64, len(a.Topics))
		}
		a.Since[topic] = modified
	}
	return a, nil
}

func readJSONState[T any](file string) (T, error) {
	var a T
	raw, err := os.ReadFile(file)
	if file == "" || errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal(raw, &a)
}

func (a asked) save(file string) error {
	return saveJSONState(file, a)
}

func saveJSONState(file string, state any) error {
	if file == "" {
		return nil
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(file+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

func (l *link) begin() {
	var err error
	if l.asked, err = readAsked(l.askedFile()); err != nil {
		l.Log.Error("what the agent asked of Envoy earlier cannot be read", "error", err)
	}
	if retries, err := readJSONState[reopenRetries](l.reopenFile()); err != nil {
		l.Log.Error("the pending pull request reopens cannot be read", "error", err)
	} else if retries.Session == l.session {
		l.reopenRetry = retries.Pulls
	}
	if l.asked.Instance == "" {
		l.asked.Instance = id.New()
	}
	if last := len(l.asked.Conversations) - 1; last >= 0 && l.asked.Conversations[last] != l.session {
		l.asked.forgetPath()
	}
	l.asked.Conversations = append(without(l.asked.Conversations, []string{l.session}), l.session)
	l.asked.prunePullDeliveries(time.Now())
	if err := l.asked.save(l.askedFile()); err != nil {
		l.Log.Error("the next start of this program does not know this one, which can cost the agent its role and messages", "error", err)
	}
}

func (s Settings) askedFile() string {
	switch {
	case s.StateDir == "":
		return ""
	case s.Harness != nil:
		return filepath.Join(s.StateDir, "envoy-asked-"+s.Harness.Session+".json")
	}
	return filepath.Join(s.StateDir, "envoy-asked.json")
}

type reopenRetries struct {
	Session string           `json:"session"`
	Pulls   map[string]int64 `json:"pulls"`
}

func (l *link) reopenFile() string {
	if file := l.askedFile(); file != "" {
		return file + ".reopens"
	}
	return ""
}

func (a asked) ending() []string {
	if len(a.Leaving) == 0 && len(a.Closing) == 0 {
		return nil
	}
	ending := slices.Clone(a.Leaving)
	for _, closed := range a.Closing {
		if !closed.Left {
			ending = append(ending, closed.Topics...)
		}
	}
	return without(forms(ending), a.topicForms())
}

func (a asked) followsIn(registered []string) followSnapshot {
	followed := a.withoutOptedOutBases(without(registered, a.ending()))
	for _, topic := range a.Topics {
		if !slices.Contains(followed, topic) {
			followed = append(followed, topic)
		}
	}
	return followSnapshot{topics: followed, local: a.Topics, since: a.Since, reopened: a.Reopened}
}

func (a asked) topicForms() []string {
	return a.withoutOptedOutBases(forms(a.Topics))
}

func (a asked) withoutOptedOutBases(topics []string) []string {
	if len(a.OptedOut) == 0 {
		return topics
	}
	return slices.DeleteFunc(slices.Clone(topics), a.baseOptedOut)
}

func (a asked) baseOptedOut(topic string) bool {
	base, isBase := namedPullRequestBase(topic)
	return isBase && slices.Contains(a.OptedOut, base)
}

func (l *link) wants() asked {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

func (l *link) change(edit func(*asked)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.asked
	next.Topics, next.Leaving, next.Refused, next.News = slices.Clone(next.Topics), slices.Clone(next.Leaving), slices.Clone(next.Refused), slices.Clone(next.News)
	next.Conversations, next.Removals, next.Since = slices.Clone(next.Conversations), slices.Clone(next.Removals), maps.Clone(next.Since)
	next.Closing, next.Reopened = maps.Clone(next.Closing), maps.Clone(next.Reopened)
	next.OptedOut = slices.Clone(next.OptedOut)
	next.OptedOutAt = maps.Clone(next.OptedOutAt)
	edit(&next)
	maps.DeleteFunc(next.Since, func(topic string, _ int64) bool { return !slices.Contains(next.Topics, topic) })
	next.prunePullDeliveries(time.Now())
	if err := next.save(l.askedFile()); err != nil {
		return err
	}
	l.asked = next
	return nil
}

func (l *link) lose(edit func(*asked), text string) error {
	if text == "" {
		return l.change(edit)
	}
	one := news{ID: "envoy-news:" + id.New(), Text: text}
	if err := l.change(func(a *asked) { a.News = append(a.News, one); edit(a) }); err != nil {
		return err
	}
	l.say(one)
	return nil
}

func (l *link) say(one news) {
	l.mu.Lock()
	if l.saying[one.ID] {
		l.mu.Unlock()
		return
	}
	if l.saying == nil {
		l.saying = map[string]bool{}
	}
	l.saying[one.ID] = true
	l.mu.Unlock()
	l.put(Message{ID: one.ID, Blocks: textBlocks(one.Text), Quiet: !one.Wakes}, func(refused string) {
		l.said(one.ID)
		if refused != "" {
			return
		}
		if err := l.change(func(a *asked) {
			a.News = slices.DeleteFunc(a.News, func(each news) bool { return each.ID == one.ID })
		}); err != nil {
			l.Log.Error("the agent's news stay on the disk", "error", err)
		}
	})
}

func (l *link) said(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.saying, id)
}

func forms(topics []string) []string {
	out := []string{}
	for _, topic := range topics {
		if base, tail := strings.CutSuffix(topic, ".>"); tail && !strings.ContainsAny(base, "*>") && !slices.Contains(out, base) {
			out = append(out, base)
		}
		if base, pull := pullRequestBase(topic); pull && !slices.Contains(out, base) {
			out = append(out, base)
		}
		if !slices.Contains(out, topic) {
			out = append(out, topic)
		}
	}
	return out
}

func listedAs(topic string, listed []string) bool {
	if slices.Contains(listed, topic) {
		return true
	}
	base, tail := strings.CutSuffix(topic, ".>")
	return tail && !strings.ContainsAny(base, "*>") && slices.Contains(listed, base)
}

func (l *link) refusedTopics(why error, asking []string) bool {
	var refused *refusal
	var said listenerwire.EdgeRefusal
	if !errors.As(why, &refused) || refused.status != http.StatusForbidden || json.Unmarshal([]byte(refused.body), &said) != nil {
		return false
	}
	var gone []string
	for _, topic := range l.wants().Topics {
		base, pull := pullRequestBase(topic)
		if listedAs(topic, said.Refused) || pull && slices.Contains(said.Refused, base) {
			gone = append(gone, topic)
		}
	}
	if len(gone) == 0 {
		return false
	}
	text := ""
	if later := without(gone, asking); len(later) > 0 {
		text = "Envoy refused these topics for this session, which no longer follows them: " + strings.Join(later, ", ") +
			" (" + said.Reason + "). Every other topic stays."
	}
	err := l.lose(func(a *asked) {
		a.Topics = without(a.Topics, gone)
		a.forgetClosing(func(follow savedFollow) bool { return slices.Contains(gone, follow.Topic) })
		a.Leaving = append(a.Leaving, without(gone, a.Leaving)...)
		for _, topic := range gone {
			a.Refused = append(a.Refused, TopicRefusal{topic, said.Reason})
		}
	}, text)
	if err != nil {
		l.Log.Error("a refusal of topics is not on the disk", "error", err)
	}
	return err == nil
}

func (l *link) leave(ctx context.Context, registered []string) error {
	was := l.wants()
	if len(was.Leaving) == 0 && !slices.ContainsFunc(slices.Collect(maps.Values(was.Closing)), func(closed pullClose) bool { return !closed.Left }) {
		return nil
	}
	var refused []string
	for _, refusal := range was.Refused {
		refused = append(refused, refusal.Topic)
	}
	refused = forms(refused)
	ending := slices.DeleteFunc(was.ending(), func(topic string) bool {
		return slices.Contains(refused, topic) && !slices.Contains(registered, topic)
	})
	if len(ending) != 0 {
		var answer listenerwire.UnsubscribeResponse
		if err := l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
			SessionID: l.session, Topics: ending, ClientInstanceID: was.Instance,
		}, &answer); err != nil {
			return err
		}
	}
	return l.change(func(a *asked) {
		a.Leaving = without(a.Leaving, was.Leaving)
		for pull, closed := range was.Closing {
			if closed.Left {
				continue
			}
			if at, retry := l.reopenRetry[pull]; retry && reopenedAfterClose(at, closed.Delivery.At, closed.Delivery.Merged) {
				continue
			}
			if current, ok := a.Closing[pull]; ok && current.Delivery == closed.Delivery {
				current.Left = true
				if current.Delivery.SeenAt == 0 {
					current.Delivery.SeenAt = time.Now().UnixMilli()
				}
				a.Closing[pull] = current
			}
		}
	})
}

func (l *link) endFollows(pull string, topics []string, delivery pullDelivery) error {
	if len(topics) == 0 {
		if _, pending := l.wants().Closing[pull]; !pending {
			return nil
		}
	}
	if err := l.change(func(a *asked) {
		if reopened, known := a.Reopened[pull]; known && reopenedAfterClose(reopened.At, delivery.At, delivery.Merged) {
			return
		}
		closed, pending := a.Closing[pull]
		if pending && (closed.Delivery.Merged && !delivery.Merged || closed.Delivery.Merged == delivery.Merged && !delivery.after(closed.Delivery)) ||
			!pending && len(topics) == 0 {
			return
		}
		if a.Closing == nil {
			a.Closing = make(map[string]pullClose)
		}
		closed.Restore = slices.Clone(closed.Restore)
		closed.Delivery = delivery
		closed.Delivery.SeenAt = time.Now().UnixMilli()
		closed.Left = false
		for _, topic := range without(topics, a.topicForms()) {
			if !slices.Contains(closed.Topics, topic) && !slices.Contains(a.Leaving, topic) {
				closed.Restore = append(closed.Restore, savedFollow{Topic: topic})
			}
		}
		a.Topics = slices.DeleteFunc(a.Topics, func(topic string) bool {
			since := a.Since[topic]
			if !listedAs(topic, topics) || followRequestedAfterClose(since, delivery.IssuedAt) {
				return false
			}
			closed.Restore = append(closed.Restore, savedFollow{Topic: topic, Since: since})
			return true
		})
		closed.Topics = append(slices.Clone(closed.Topics), without(topics, closed.Topics)...)
		a.Closing[pull] = closed
	}); err != nil {
		return err
	}
	l.again()
	return nil
}

func (l *link) reopenFollows(pull string, delivery pullDelivery) error {
	if err := l.rememberReopen(pull, delivery.At); err != nil {
		return err
	}
	delivery.SeenAt = time.Now().UnixMilli()
	var restored bool
	if err := l.change(func(a *asked) {
		if previous, known := a.Reopened[pull]; known && delivery.At <= previous.At {
			return
		}
		if a.Reopened == nil {
			a.Reopened = make(map[string]pullDelivery)
		}
		a.Reopened[pull] = delivery
		closed, pending := a.Closing[pull]
		if !pending || !reopenedAfterClose(delivery.At, closed.Delivery.At, closed.Delivery.Merged) {
			return
		}
		delete(a.Closing, pull)
		for _, follow := range closed.Restore {
			if slices.Contains(a.Topics, follow.Topic) || a.baseOptedOut(follow.Topic) {
				continue
			}
			if a.Since == nil {
				a.Since = make(map[string]int64)
			}
			a.Topics = append(a.Topics, follow.Topic)
			a.Since[follow.Topic] = follow.Since
			restored = true
		}
	}); err != nil {
		return err
	}
	l.mu.Lock()
	if at, present := l.reopenRetry[pull]; present && at <= delivery.At {
		delete(l.reopenRetry, pull)
		if err := saveJSONState(l.reopenFile(), reopenRetries{l.session, l.reopenRetry}); err != nil {
			l.Log.Warn("the finished pull request reopen is still in the retry file", "pull", pull, "error", err)
		}
	}
	l.mu.Unlock()
	if restored {
		l.again()
	}
	return nil
}

func (l *link) rememberReopen(pull string, at int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	closed, pending := l.asked.Closing[pull]
	if !pending || !reopenedAfterClose(at, closed.Delivery.At, closed.Delivery.Merged) {
		return nil
	}
	if l.reopenRetry == nil {
		l.reopenRetry = make(map[string]int64)
	}
	if previous, known := l.reopenRetry[pull]; !known || at > previous {
		l.reopenRetry[pull] = at
	}
	return saveJSONState(l.reopenFile(), reopenRetries{l.session, l.reopenRetry})
}

func (a *asked) prunePullDeliveries(now time.Time) {
	cutoff := now.Add(-contracts.DeliveryDuplicateWindow).UnixMilli()
	maps.DeleteFunc(a.Closing, func(_ string, closed pullClose) bool {
		return closed.Left && closed.Delivery.SeenAt != 0 && closed.Delivery.SeenAt < cutoff
	})
	maps.DeleteFunc(a.Reopened, func(_ string, seen pullDelivery) bool {
		at := seen.SeenAt
		if at == 0 {
			at = seen.IssuedAt
		}
		return at != 0 && at < cutoff
	})
	if len(a.Reopened) <= pullRequestsKept {
		return
	}
	keys := slices.Collect(maps.Keys(a.Reopened))
	slices.SortFunc(keys, func(left, right string) int {
		l, r := a.Reopened[left], a.Reopened[right]
		return cmp.Or(cmp.Compare(l.SeenAt, r.SeenAt), cmp.Compare(l.At, r.At), cmp.Compare(left, right))
	})
	for _, pull := range keys[:len(keys)-pullRequestsKept] {
		delete(a.Reopened, pull)
	}
}

func (a *asked) forgetClosing(remove func(savedFollow) bool) {
	for pull, closed := range a.Closing {
		closed.Restore = slices.DeleteFunc(slices.Clone(closed.Restore), remove)
		a.Closing[pull] = closed
	}
}

const (
	elsewhereHolds = 15 * time.Minute
	pathNews       = "envoy-path:"
)

func (l *link) cutOff(why error) bool {
	var refused *refusal
	var said listenerwire.DeliveryRefusal
	if !errors.As(why, &refused) || json.Unmarshal([]byte(refused.body), &said) != nil {
		return false
	}
	final := said.Reason == causes.PathTooOld.String()
	if !final && said.Reason != causes.PathElsewhere.String() {
		return false
	}
	if l.elsewhere.IsZero() {
		l.elsewhere = time.Now()
	}
	own := l.wants()
	switch {
	case l.early.Load() || own.CutOff == "" && !final && time.Since(l.elsewhere) < elsewhereHolds:
		return false
	case own.CutOff != "":
		for _, one := range own.News {
			if one.ID == own.CutOff {
				l.say(one)
			}
		}
		return true
	}
	l.Log.Warn("the agent gets no messages: its mail is on a path that this program does not read", "error", why)
	return l.tellPath("No message from Envoy comes into this conversation now, also none for this session's role. "+
		"The session's mail moved to another path, or is moving, and the program beside this agent cannot read it there. Envoy says: \""+said.Error+"\". "+
		"This conversation hears when its messages come again.", true)
}

func (l *link) served() {
	l.elsewhere = time.Time{}
	if cutOff := l.wants().CutOff; cutOff != "" && l.forget(cutOff) {
		l.said(cutOff)
		l.tellPath("Messages from Envoy come into this conversation again. For a time none came, because Envoy refused this session.", false)
	}
}

func (l *link) tellPath(text string, cutOff bool) bool {
	one := news{ID: pathNews + id.New(), Text: text, Wakes: cutOff}
	err := l.change(func(a *asked) {
		a.forgetPath()
		a.News = append(a.News, one)
		if cutOff {
			a.CutOff = one.ID
		}
	})
	if err != nil {
		l.Log.Error("the agent does not hear of the path of its mail", "error", err)
		return false
	}
	l.say(one)
	return true
}

func (a *asked) forgetPath() {
	a.News = slices.DeleteFunc(a.News, func(each news) bool { return strings.HasPrefix(each.ID, pathNews) })
	a.CutOff = ""
}

func (l *link) roleOf(a asked) string { return cmp.Or(l.Role, a.Role) }

const replacedHolds = 6 * time.Minute

func (l *link) keepRole(ctx context.Context, own asked) error {
	role := l.roleOf(own)
	if role == "" || l.Role != "" && l.early.Load() {
		return nil
	}
	back, done := l.withhold(own.Lost)
	defer done()
	holder, err := l.holder(ctx, role)
	if err != nil {
		return err
	}
	had := holder.Holder == l.session
	for err == nil {
		previous := l.before(l.wants(), holder.Holder)
		if previous == "" && holder.Holder == l.session && holder.ClientInstanceID == own.Instance {
			break
		}
		if l.wanting.IsZero() {
			l.wanting = time.Now()
		}
		_, err = l.claim(ctx, listenerwire.RoleSetRequest{Role: role, ClientInstanceID: own.Instance, Soft: true, PreviousSessionID: previous})
		if err == nil && previous != "" {
			err = l.change(func(a *asked) { a.Conversations = without(a.Conversations, []string{previous}) })
		}
		holder.Holder, holder.ClientInstanceID = l.session, own.Instance
	}
	if err == nil {
		l.wanting = time.Time{}
	}
	var lost *fault
	switch {
	case err == nil && own.Session == l.session && own.Lost == "":
		return nil
	case err == nil:
		return l.has(role, own.Lost, back, func(*asked) {})
	case !errors.As(err, &lost) || lost.Code != "role_held" && lost.Code != "refused":
		return err
	}
	news := "This session does not have the role " + role + " now, and the role's mail does not come here: " + lost.Text + "."
	switch {
	case l.Role == "":
		return l.lose(func(a *asked) { a.Role = "" }, news)
	case own.Lost != "":
		return nil
	case (own.Session != l.session || had) && time.Since(l.wanting) < replacedHolds:
		return err
	}
	return l.lose(func(a *asked) { a.Lost = a.News[len(a.News)-1].ID }, news+" It comes back when nobody else has it.")
}

func (l *link) before(own asked, holder string) string {
	earlier := without(own.Conversations, []string{l.session})
	switch {
	case len(earlier) == 0:
		return ""
	case slices.Contains(earlier, holder):
		return holder
	}
	return earlier[len(earlier)-1]
}

func (l *link) withhold(lost string) (back bool, done func()) {
	back = lost != "" && l.takeBack(lost)
	if back {
		l.said(lost)
	}
	return back, func() {
		still := l.wants()
		for _, one := range still.News {
			if back && one.ID == still.Lost {
				l.say(one)
			}
		}
	}
}

func (l *link) has(role, lost string, back bool, edit func(*asked)) error {
	text := ""
	if lost != "" && !back {
		text = "This session has the role " + role + " again, and the role's mail comes here."
	}
	return l.lose(func(a *asked) {
		a.Session, a.Lost = l.session, ""
		if back {
			a.News = slices.DeleteFunc(a.News, func(each news) bool { return each.ID == lost })
		}
		edit(a)
	}, text)
}

func (l *link) holder(ctx context.Context, role string) (listenerwire.RoleHolder, error) {
	var holder listenerwire.RoleHolder
	err := l.call(ctx, http.MethodGet, l.ListenerURL+"/v1/roles/"+url.PathEscape(role), nil, &holder)
	var refused *refusal
	if errors.As(err, &refused) && refused.status == http.StatusNotFound {
		return listenerwire.RoleHolder{}, nil
	}
	return holder, err
}

func (l *link) giveBack(ctx context.Context) error {
	l.changing.Lock()
	flushed, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	if err := l.hub.FlushWithContext(flushed); err != nil {
		return err
	}
	var answer listenerwire.DeleteSessionResponse
	if err := l.call(ctx, http.MethodDelete, l.ListenerURL+"/v1/sessions/"+url.PathEscape(l.session)+"?client_instance_id="+url.QueryEscape(l.wants().Instance), nil, &answer); err != nil {
		return err
	}
	if answer.Deleted == nil || !*answer.Deleted {
		return errors.New("the session is still registered: " + answer.Reason)
	}
	return nil
}
