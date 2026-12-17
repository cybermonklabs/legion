package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

// The life of one rule's item, as the runner records it in events.alert_state, whose one row for
// each (rule, item_key) is the item's latest write, a later firing's row replacing an earlier one's:
//
//   - The item first appears: firing n, one more than the item's last firing (1 for an item never
//     seen), with again 0 and first_at the moment. The runner sends it at once.
//   - Each try of a firing writes its row again with tries counted, the answer the listener gave
//     and, for a send it did not deliver, the reason, which a later try's success keeps. A firing
//     whose answer does not end it (ended) is tried again with backoff while the item is returned.
//   - Once a first firing has ended, and the repeat interval later the item is still returned, the
//     runner sends firing n+1, with again 1 and the same first_at. After it, nothing more.
//   - A run of the rule that does not return the item writes the item's latest firing again with
//     cleared_at set, and sends nothing more for it. If it is returned again later, it first
//     appears again, as firing n+2 or later.
//
// A shadow rule's item lives the same life with every firing's answer shadow, so its rows show
// what it would have sent; a shadow firing does not count as sent once the rule leaves shadow, so
// its route's first message is a first appearance. A restart reads the latest row of each item
// and goes on from it, under the same firing numbers, so a firing sent and not yet recorded is
// sent again under its own dedupe key, which the listener stores once.

// state is one item's latest firing, as the runner holds it and as its row records it.
type state struct {
	firing    uint32
	again     bool
	firstAt   time.Time
	lastAt    time.Time
	sent      bool
	answer    string
	tries     uint32
	recipient string
	holder    string
	reason    string
	clearedAt time.Time
}

func (s *state) row(rule, key string) stateRow {
	row := stateRow{Rule: rule, ItemKey: key, Firing: s.firing, FirstAt: s.firstAt.UnixMilli(), LastAt: s.lastAt.UnixMilli(),
		Answer: s.answer, Tries: s.tries, Recipient: s.recipient, Holder: s.holder, Reason: s.reason}
	if s.again {
		row.Again = 1
	}
	if s.sent {
		row.Sent = 1
	}
	if !s.clearedAt.IsZero() {
		row.ClearedAt = s.clearedAt.UnixMilli()
	}
	return row
}

func stateOf(row stateRow) *state {
	s := &state{firing: row.Firing, again: row.Again != 0, firstAt: time.UnixMilli(row.FirstAt).UTC(), lastAt: time.UnixMilli(row.LastAt).UTC(),
		sent: row.Sent != 0, answer: row.Answer, tries: row.Tries, recipient: row.Recipient, holder: row.Holder, reason: row.Reason}
	if row.ClearedAt != 0 {
		s.clearedAt = time.UnixMilli(row.ClearedAt).UTC()
	}
	return s
}

// tokenRefresh is how often the runner reads the project tokens again, and tokenMissRefresh how
// soon it reads them again for a tree root whose project they did not name: a new deployment's
// first state message reaches the store between two reads.
const (
	tokenRefresh     = 10 * time.Minute
	tokenMissRefresh = time.Minute
)

// startRetry is the wait between two reads of events.alert_state at the start: the runner sends
// nothing before it holds every item's latest firing, since without it it would send again what
// it has sent.
const startRetry = 10 * time.Second

// runner runs the loaded rules and keeps each item's latest firing. It runs on one goroutine
// (run), so it takes no lock.
type runner struct {
	store   store
	publish publisher
	timing  timing
	// log is where the runner writes its lines: the process's logger, and a test's own, so two
	// tests that run at once do not read each other's lines.
	log *slog.Logger

	rules    map[string]*scheduled
	refused  map[string]string
	loadedAt time.Time

	// states holds each item's latest firing, by rule and item key; items holds the row each item
	// last came back as, for an item the rule's last run returned, the ones a retry is due for;
	// held holds, for a rule whose last query failed, when a retry may run it again.
	states map[string]map[string]*state
	items  map[string]map[string]item
	held   map[string]time.Time

	tokens   map[string]string
	tokensAt time.Time

	// unrecorded holds the rows a write to events.alert_state did not take yet, in order.
	unrecorded []stateRow
}

// scheduled is a loaded rule and when its next run is due.
type scheduled struct {
	rule
	next time.Time
}

func newRunner(store store, publish publisher, timing timing) *runner {
	return &runner{store: store, publish: publish, timing: timing, log: slog.Default(), rules: map[string]*scheduled{}, refused: map[string]string{},
		states: map[string]map[string]*state{}, items: map[string]map[string]item{}, held: map[string]time.Time{}}
}

// run reads every item's latest firing, then runs each rule when it is due and each retry when
// it is due, reading the rules again every reload interval, until ctx ends.
func (r *runner) run(ctx context.Context) {
	for {
		err := r.readStates(ctx)
		if err == nil {
			break
		}
		r.log.Error("alert runner: could not read events.alert_state; it sends nothing until it can", "error", err, "retry", startRetry.String())
		if sleep(ctx, startRetry) != nil {
			return
		}
	}
	for ctx.Err() == nil {
		r.step(ctx, time.Now())
		if sleep(ctx, time.Until(r.nextDue())) != nil {
			break
		}
	}
	if len(r.unrecorded) > 0 {
		flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
		defer cancel()
		r.record(flush)
	}
}

// sleep waits d, or until ctx ends, and answers ctx's error then.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(max(d, 0))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (r *runner) readStates(ctx context.Context) error {
	if broken(brokenForgetState) {
		return nil
	}
	rows, err := r.store.States(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		r.setState(row.Rule, row.ItemKey, stateOf(row))
	}
	r.log.Info("alert runner: read events.alert_state", "items", len(rows))
	return nil
}

func (r *runner) setState(rule, key string, s *state) {
	if r.states[rule] == nil {
		r.states[rule] = map[string]*state{}
	}
	r.states[rule][key] = s
}

// step does what is due at now: it reads the rules again if the reload interval has passed, runs
// each rule whose run is due, in name order, sends each retry that is due, and records what an
// earlier write left unrecorded.
func (r *runner) step(ctx context.Context, now time.Time) {
	if r.loadedAt.IsZero() || !now.Before(r.loadedAt.Add(r.timing.reload)) {
		r.load(ctx, now)
	}
	for _, name := range slices.Sorted(maps.Keys(r.rules)) {
		if loaded := r.rules[name]; !now.Before(loaded.next) && ctx.Err() == nil {
			r.runRule(ctx, loaded.rule, now)
			loaded.next = now.Add(loaded.every)
		}
	}
	r.retry(ctx, now)
	if len(r.unrecorded) > 0 {
		r.record(ctx)
	}
}

// nextDue is the earliest moment something is due: a reload, a rule's run or a retry.
func (r *runner) nextDue() time.Time {
	due := r.loadedAt.Add(r.timing.reload)
	for _, loaded := range r.rules {
		due = earlier(due, loaded.next)
	}
	for name := range r.items {
		if at, waiting := r.retryAt(name); waiting {
			due = earlier(due, at)
		}
	}
	if len(r.unrecorded) > 0 {
		due = earlier(due, time.Now().Add(r.timing.retryFirst))
	}
	return due
}

// retryAt is when a retry of one of the rule's items is first due, and false where none waits: no
// firing of an item the rule's last run returned waits on the listener, or the rule is no longer
// loaded. A rule whose last query failed waits until its hold ends.
func (r *runner) retryAt(name string) (time.Time, bool) {
	if r.rules[name] == nil {
		return time.Time{}, false
	}
	var at time.Time
	waiting := false
	for key := range r.items[name] {
		if s := r.states[name][key]; s != nil && s.clearedAt.IsZero() && !ended(s.answer) {
			if due := s.lastAt.Add(r.backoff(s.tries)); !waiting || due.Before(at) {
				at, waiting = due, true
			}
		}
	}
	if hold, held := r.held[name]; waiting && held && hold.After(at) {
		at = hold
	}
	return at, waiting
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// load reads the rules: a rule it can run keeps its next run where it is loaded already, and a
// new rule runs at once. A rule it refuses is logged once for each reason, and a rule no longer
// loaded stops; its items' rows stay. A read that fails keeps the rules it has.
func (r *runner) load(ctx context.Context, now time.Time) {
	r.loadedAt = now
	stored, err := r.store.Rules(ctx)
	if err != nil {
		r.log.Error("alert runner: could not read the rules; it runs the rules it read before", "error", err)
		return
	}
	loaded := map[string]*scheduled{}
	refused := map[string]string{}
	for _, row := range stored {
		parsed, err := parseRule(row)
		if err == nil {
			var columns []string
			columns, err = r.store.Columns(ctx, row.Query)
			if err != nil {
				err = fmt.Errorf("its query does not answer its columns: %w", err)
			} else {
				err = parsed.checkColumns(columns)
			}
		}
		if err != nil {
			refused[row.Name] = err.Error()
			if r.refused[row.Name] != err.Error() {
				r.log.Error("alert runner: refused a rule", "rule", row.Name, "owner", row.Owner, "version", row.Version, "reason", err.Error())
			}
			continue
		}
		next := now
		if previous := r.rules[row.Name]; previous != nil && previous.every == parsed.every && previous.Query == parsed.Query {
			next = previous.next
		}
		loaded[row.Name] = &scheduled{rule: parsed, next: next}
	}
	if !maps.EqualFunc(loaded, r.rules, func(a, b *scheduled) bool { return a.storedRule.equal(b.storedRule) }) {
		r.log.Info("alert runner: loaded the rules", "rules", slices.Sorted(maps.Keys(loaded)), "refused", len(refused))
	}
	r.rules, r.refused = loaded, refused
}

func (s storedRule) equal(o storedRule) bool {
	return s.Name == o.Name && s.Owner == o.Owner && s.Version == o.Version && s.Schedule == o.Schedule &&
		s.Query == o.Query && s.Route == o.Route && slices.Equal(s.Sources, o.Sources)
}

// runRule runs one rule's query and moves each of its items on: an item it returns fires if a
// firing is due, and an item it no longer returns is cleared. A query that fails clears nothing,
// and holds the rule's retries back for the first backoff, so a store that refuses the query is
// not asked again at once for each retry due.
func (r *runner) runRule(ctx context.Context, loaded rule, now time.Time) {
	rows, err := r.store.Items(ctx, loaded.Query)
	if err != nil {
		r.log.Error("alert runner: a rule's query failed; it fires and clears nothing this run", "rule", loaded.Name, "error", err)
		r.held[loaded.Name] = now.Add(r.timing.retryFirst)
		return
	}
	delete(r.held, loaded.Name)
	if len(rows) == 0 && broken(brokenEmptySends) {
		rows = []item{{Key: "none", IssueKey: "ACME-1", TreeRoot: "ACME-1", Detail: "a run that returned nothing"}}
	}
	previous := r.items[loaded.Name]
	returned := map[string]item{}
	for _, row := range rows {
		if row.Key == "" {
			r.log.Warn("alert runner: a rule returned a row with no item; it is skipped", "rule", loaded.Name, "issue_key", row.IssueKey)
			continue
		}
		if _, twice := returned[row.Key]; twice {
			continue
		}
		returned[row.Key] = row
	}
	r.items[loaded.Name] = returned
	for _, key := range slices.Sorted(maps.Keys(returned)) {
		r.fire(ctx, loaded, returned[key], now)
	}
	for key, s := range r.states[loaded.Name] {
		if _, still := returned[key]; still || !s.clearedAt.IsZero() {
			continue
		}
		if last, known := previous[key]; known && broken(brokenSendCleared) {
			r.try(ctx, loaded, last, &state{firing: s.firing + 1, firstAt: s.firstAt}, s, now)
			continue
		}
		cleared := *s
		cleared.clearedAt = now
		cleared.lastAt = after(s.lastAt, now)
		r.write(ctx, loaded.Name, key, &cleared)
		r.log.Info("alert runner: cleared an item the rule no longer returns", "rule", loaded.Name, "item", key, "firing", s.firing)
	}
}

// fire sends the firing due for an item the rule returned at now, if one is due.
func (r *runner) fire(ctx context.Context, loaded rule, returned item, now time.Time) {
	s := r.states[loaded.Name][returned.Key]
	switch {
	case s == nil || !s.clearedAt.IsZero() || (s.answer == answerShadow && loaded.route != toShadow):
		if broken(brokenNoFirst) {
			return
		}
		var firing uint32 = 1
		if s != nil {
			firing = s.firing + 1
		}
		r.try(ctx, loaded, returned, &state{firing: firing, firstAt: now}, s, now)
	case !ended(s.answer):
		if !now.Before(s.lastAt.Add(r.backoff(s.tries))) {
			next := *s
			r.try(ctx, loaded, returned, &next, s, now)
		}
	case !s.again:
		if broken(brokenNoRepeat) {
			return
		}
		if !now.Before(s.lastAt.Add(r.timing.repeat)) {
			r.try(ctx, loaded, returned, &state{firing: s.firing + 1, again: true, firstAt: s.firstAt}, s, now)
		}
	}
}

// retry runs again each rule with a firing whose backoff has passed: the run reads whether the
// item is still returned, so a retry is sent only for an item the query returns at that moment,
// and an item it no longer returns is cleared, however long the rule's own schedule is.
func (r *runner) retry(ctx context.Context, now time.Time) {
	for _, name := range slices.Sorted(maps.Keys(r.items)) {
		if at, waiting := r.retryAt(name); waiting && !now.Before(at) && ctx.Err() == nil {
			r.runRule(ctx, r.rules[name].rule, now)
		}
	}
}

// backoff is the wait before a firing's try after tries tries: retryFirst, doubled at each try,
// at most retryMax.
func (r *runner) backoff(tries uint32) time.Duration {
	wait := r.timing.retryFirst
	for range max(int(tries)-1, 0) {
		if wait >= r.timing.retryMax/2 {
			return r.timing.retryMax
		}
		wait *= 2
	}
	return min(wait, r.timing.retryMax)
}

// try makes one try of the firing next: it routes the item, sends it unless the rule is shadow or
// the item has no route, and writes the firing's row. previous is the item's latest firing before
// this one, nil for none.
func (r *runner) try(ctx context.Context, loaded rule, returned item, next, previous *state, now time.Time) {
	next.tries++
	next.lastAt = now
	if previous != nil {
		next.lastAt = after(previous.lastAt, now)
	}
	next.holder = ""
	switch topic, recipient, err := r.route(ctx, loaded, returned, now); {
	case loaded.route == toShadow:
		next.answer, next.recipient = answerShadow, ""
	case errors.Is(err, errNoTree):
		next.answer, next.recipient, next.reason = answerNoRoute, "", err.Error()
	case err != nil:
		// A tree whose project's token the store does not name yet, or could not be read, is
		// routed again at the next try, as a send the listener did not deliver is.
		next.answer, next.recipient, next.reason = answerNotDelivered, "", answerNotDelivered+": "+err.Error()
	default:
		next.recipient = recipient
		result := r.publish.Publish(ctx, topic, message(loaded, returned, next.again, r.timing.repeat), payloadOf(loaded, returned, next), dedupeKey(loaded.Name, returned.Key, next.firing))
		next.answer, next.holder = result.answer, result.holder
		if result.reason != "" && result.answer != answerPublished {
			next.reason = result.answer + ": " + result.reason
		}
	}
	next.sent = next.answer == answerPublished
	if next.sent && broken(brokenUnrecordedRetry) {
		next.tries, next.reason = 1, ""
	}
	r.write(ctx, loaded.Name, returned.Key, next)
	attributes := []any{"rule", loaded.Name, "item", returned.Key, "firing", next.firing, "again", next.again, "try", next.tries,
		"recipient", next.recipient, "answer", next.answer}
	switch {
	case next.answer == answerPublished:
		r.log.Info("alert runner: sent", append(attributes, "holder", next.holder)...)
	case ended(next.answer):
		r.log.Info("alert runner: recorded a firing it does not send", append(attributes, "reason", next.reason)...)
	default:
		r.log.Warn("alert runner: the listener did not deliver a firing; it sends it again", append(attributes, "reason", next.reason, "next_try", r.backoff(next.tries).String())...)
	}
}

// after is now, or a millisecond after last where now is not later: each write of an item's row
// is later than the one before it, so the latest row is the one with the latest last_at.
func after(last, now time.Time) time.Time {
	if now.Truncate(time.Millisecond).After(last) {
		return now
	}
	return last.Add(time.Millisecond)
}

// write keeps s as the item's latest firing and records its row at once, so a send whose answer
// a crash would lose is one the store already holds.
func (r *runner) write(ctx context.Context, rule, key string, s *state) {
	r.setState(rule, key, s)
	r.unrecorded = append(r.unrecorded, s.row(rule, key))
	r.record(ctx)
}

// record inserts the rows not yet recorded; a write that fails keeps them for the next step.
func (r *runner) record(ctx context.Context) {
	if err := r.store.Record(ctx, r.unrecorded); err != nil {
		r.log.Error("alert runner: could not record in events.alert_state; it tries again", "rows", len(r.unrecorded), "error", err)
		return
	}
	r.unrecorded = r.unrecorded[:0]
}

// errNoTree is an item of a tree-architect rule that names no tree to route to: its row's
// tree_root is empty or no issue key. Its firing is recorded no-route and ends.
var errNoTree = errors.New("no tree to route to")

// route answers the topic and the role an item goes to: the rule's fixed role, or the architect
// of the item's tree, legion-<project token>-<tree root>-architect, its topic in the form project
// first (contracts.RoleSubject), with the project the role's own name gives, as the listener reads
// a role named alone. An item whose row names no tree is errNoTree; one whose tree root's project
// no state message the store holds names a token for yet is another error, which a later try may
// route.
func (r *runner) route(ctx context.Context, loaded rule, returned item, now time.Time) (topic, role string, err error) {
	switch loaded.route {
	case toShadow:
		return "", "", nil
	case toFixedRole:
		return contracts.RoleSubject(loaded.roleProject, loaded.role), loaded.role, nil
	}
	treeRoot := returned.TreeRoot
	if treeRoot == "" && broken(brokenRouteEmptyRoot) {
		treeRoot = returned.IssueKey
	}
	project, ok := contracts.IssueProject(treeRoot)
	if !ok {
		if returned.TreeRoot == "" {
			return "", "", fmt.Errorf("%w: the row names no tree root", errNoTree)
		}
		return "", "", fmt.Errorf("%w: the row's tree root %q is not an issue key", errNoTree, returned.TreeRoot)
	}
	token, known := r.token(ctx, project, now)
	if !known {
		return "", "", fmt.Errorf("no state message in the store names a project token for %s yet", project)
	}
	role = legionclaim.RoleToken(token, treeRoot, "architect")
	return contracts.RoleSubject(contracts.RoleProject(role), role), role, nil
}

// token answers the project token of project, reading the tokens again when they are older than
// tokenRefresh, or older than tokenMissRefresh and do not name project.
func (r *runner) token(ctx context.Context, project string, now time.Time) (string, bool) {
	token, known := r.tokens[project]
	stale := r.tokensAt.IsZero() || !now.Before(r.tokensAt.Add(tokenRefresh)) || (!known && !now.Before(r.tokensAt.Add(tokenMissRefresh)))
	if !stale {
		return token, known
	}
	tokens, err := r.store.ProjectTokens(ctx)
	if err != nil {
		r.log.Error("alert runner: could not read the project tokens; it routes by the ones it read before", "error", err)
		return token, known
	}
	r.tokens, r.tokensAt = tokens, now
	token, known = tokens[project]
	return token, known
}

// dedupeKey is the key a firing is published under: the rule, a digest of the item and the
// firing's number. A send of the same firing again, a retry or a restart's, carries the same key,
// so the listener stores it once for the role's holder.
func dedupeKey(rule, key string, firing uint32) string {
	digest := sha256.Sum256([]byte(rule + "\x00" + key))
	dedupe := "alert-runner." + rule + "." + hex.EncodeToString(digest[:16]) + "." + strconv.FormatUint(uint64(firing), 10)
	if broken(brokenForgetState) {
		dedupe += "." + processNonce
	}
	return dedupe
}

// processNonce names this process, for the forget-state control's dedupe keys alone.
var processNonce = strconv.FormatInt(time.Now().UnixNano(), 36)

// message is the text the recipient reads: the rule, the issue and the rule's detail, and, for the
// second message, how long after the first the item is still returned.
func message(loaded rule, returned item, again bool, repeat time.Duration) string {
	var text strings.Builder
	text.WriteString(loaded.Name)
	if returned.IssueKey != "" {
		text.WriteString(" on " + returned.IssueKey)
	}
	if again {
		text.WriteString(", still returned " + repeat.String() + " after the first message")
	}
	text.WriteString(": " + returned.Detail)
	return text.String()
}

// alertPayload is the payload of an alert's message, for a reader that acts on its fields.
type alertPayload struct {
	Kind     string `json:"kind"`
	Rule     string `json:"rule"`
	Item     string `json:"item"`
	Issue    string `json:"issue,omitempty"`
	TreeRoot string `json:"tree_root,omitempty"`
	Firing   uint32 `json:"firing"`
	Again    bool   `json:"again"`
}

func payloadOf(loaded rule, returned item, s *state) alertPayload {
	return alertPayload{Kind: "alert", Rule: loaded.Name, Item: returned.Key, Issue: returned.IssueKey, TreeRoot: returned.TreeRoot, Firing: s.firing, Again: s.again}
}
