package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The rules the unit rows load, and the store rows they are returned as.
const (
	treeRuleQuery   = "SELECT detail, item, issue_key, tree_root, project, extra FROM events.sig_test"
	fixedRole       = "legion-infra-controller"
	oneHour         = "1h"
	testTreeRoot    = "ACME-1"
	testIssue       = "ACME-7"
	testProjectKey  = "ACME"
	testProjectTkn  = "acme"
	architectTopic  = "notifications.role.ACME.legion-acme-acme-1-architect"
	architectRole   = "legion-acme-acme-1-architect"
	controllerTopic = "notifications.role.INFRA.legion-infra-controller"
)

// fakeStore is the event store of a unit row: the rules it loads, the columns and the rows of
// each query by the query's text, and what the runner recorded.
type fakeStore struct {
	rules     []storedRule
	columns   map[string][]string
	rows      map[string][]item
	states    []stateRow
	tokens    map[string]string
	recorded  []stateRow
	rulesErr  error
	itemsErr  error
	statesErr error
	recordErr error
	queries   int
}

func (s *fakeStore) Rules(context.Context) ([]storedRule, error) { return s.rules, s.rulesErr }

func (s *fakeStore) Columns(_ context.Context, query string) ([]string, error) {
	if columns, ok := s.columns[query]; ok {
		return columns, nil
	}
	return []string{columnDetail, columnItem, columnIssueKey, columnTreeRoot, "project", "extra"}, nil
}

func (s *fakeStore) Items(_ context.Context, query string) ([]item, error) {
	s.queries++
	if s.itemsErr != nil {
		return nil, s.itemsErr
	}
	return s.rows[query], nil
}

func (s *fakeStore) States(context.Context) ([]stateRow, error) { return s.states, s.statesErr }

func (s *fakeStore) Record(_ context.Context, rows []stateRow) error {
	if s.recordErr != nil {
		return s.recordErr
	}
	s.recorded = append(s.recorded, rows...)
	return nil
}

func (s *fakeStore) ProjectTokens(context.Context) (map[string]string, error) {
	if s.tokens == nil {
		return map[string]string{testProjectKey: testProjectTkn}, nil
	}
	return s.tokens, nil
}

// published is one send a fakePublisher took.
type published struct {
	topic     string
	message   string
	payload   alertPayload
	dedupeKey string
}

// fakePublisher is the Envoy listener of a unit row: it records each send and answers what answer
// says, published by default.
type fakePublisher struct {
	sends  []published
	answer func(topic string, n int) sent
}

func (p *fakePublisher) Publish(_ context.Context, topic, message string, payload any, dedupeKey string) sent {
	p.sends = append(p.sends, published{topic: topic, message: message, payload: payload.(alertPayload), dedupeKey: dedupeKey})
	if p.answer == nil {
		return sent{answer: answerPublished, holder: "ses-holder"}
	}
	return p.answer(topic, len(p.sends))
}

// topics are the topics the publisher was sent to, in order.
func (p *fakePublisher) topics() []string {
	var topics []string
	for _, send := range p.sends {
		topics = append(topics, send.topic)
	}
	return topics
}

// unitTiming is the timing of a unit row: the moments are the test's own, so the values only have
// to be far apart.
var unitTiming = timing{repeat: 24 * time.Hour, retryFirst: time.Minute, retryMax: 10 * time.Minute, reload: time.Hour}

// rig is a runner over a fake store and a fake publisher, stepped at moments the row chooses.
type rig struct {
	*runner
	store     *fakeStore
	publisher *fakePublisher
	logs      *strings.Builder
}

func newRig(t *testing.T, store *fakeStore) *rig {
	t.Helper()
	publisher := &fakePublisher{}
	r := &rig{runner: newRunner(store, publisher, unitTiming), store: store, publisher: publisher, logs: &strings.Builder{}}
	r.log = slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if err := r.readStates(t.Context()); err != nil {
		t.Fatalf("read the states: %v", err)
	}
	return r
}

// at steps the runner as if now were the moment given.
func (r *rig) at(ctx context.Context, now time.Time) { r.step(ctx, now) }

// moment is the start of the unit rows' clock.
var moment = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

// treeRule is a tree-architect rule's row, as the store holds it.
func treeRule(name string) storedRule {
	return storedRule{Name: name, Owner: "infra979", Version: 1, Schedule: oneHour, Query: treeRuleQuery, Route: routeTreeArchitect, Sources: []string{"store:self"}}
}

// oneItem is the row a rule's query returns for the unit rows.
func oneItem() item {
	return item{Key: "item-1", IssueKey: testIssue, TreeRoot: testTreeRoot, Detail: "the tree has not converged"}
}

// A tree-architect rule's item reaches the architect of the item's tree, once when it first
// appears and once more at the repeat interval, and nothing more after that; each send is
// recorded in events.alert_state. Control: the same rig stepped before the repeat interval has
// passed sends the second message to nobody.
func TestATreeArchitectRuleSendsToTheItemsTreeAndAgainAtTheRepeat(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	if got := r.publisher.topics(); len(got) != 1 || got[0] != architectTopic {
		t.Fatalf("the first run sent %v, want one message to %s", got, architectTopic)
	}
	if got := r.publisher.sends[0].payload; got.Rule != "infra979.trees" || got.Item != "item-1" || got.Firing != 1 || got.Again {
		t.Errorf("the first message's payload is %+v", got)
	}
	r.at(t.Context(), moment.Add(23*time.Hour))
	if got := len(r.publisher.sends); got != 1 {
		t.Fatalf("control: %d messages an hour before the repeat interval, want the first alone", got)
	}
	r.at(t.Context(), moment.Add(24*time.Hour+time.Second))
	if got := r.publisher.topics(); len(got) != 2 || got[1] != architectTopic {
		t.Fatalf("after the repeat interval the runner sent %v, want a second message to %s", got, architectTopic)
	}
	if got := r.publisher.sends[1].payload; got.Firing != 2 || !got.Again {
		t.Errorf("the second message's payload is %+v, want firing 2 and again", got)
	}
	r.at(t.Context(), moment.Add(72*time.Hour))
	if got := len(r.publisher.sends); got != 2 {
		t.Fatalf("the runner sent %d messages by the third day, want the two of one item", got)
	}
	if len(store.recorded) != 2 {
		t.Fatalf("it recorded %d rows, want one for each send: %+v", len(store.recorded), store.recorded)
	}
	for i, row := range store.recorded {
		if row.Rule != "infra979.trees" || row.ItemKey != "item-1" || row.Sent != 1 || row.Answer != answerPublished || row.Recipient != architectRole {
			t.Errorf("row %d is %+v", i, row)
		}
	}
	if store.recorded[0].Firing != 1 || store.recorded[0].Again != 0 || store.recorded[1].Firing != 2 || store.recorded[1].Again != 1 {
		t.Errorf("the recorded firings are %+v", store.recorded)
	}
}

// Each firing goes under its own dedupe key, and a send made again under the same key, so a
// listener stores a repeated send once.
func TestEachFiringHasItsOwnDedupeKeyAndARetryRepeatsIt(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.publisher.answer = func(string, int) sent { return sent{answer: answerNotDelivered, reason: "504"} }
	r.at(t.Context(), moment)
	r.publisher.answer = nil
	r.at(t.Context(), moment.Add(2*time.Minute))
	if len(r.publisher.sends) != 2 {
		t.Fatalf("the runner sent %d messages, want the first and its retry", len(r.publisher.sends))
	}
	if first, retry := r.publisher.sends[0].dedupeKey, r.publisher.sends[1].dedupeKey; first != retry {
		t.Errorf("the retry's dedupe key is %q and the first send's %q; a retry repeats the key", retry, first)
	}
	r.at(t.Context(), moment.Add(25*time.Hour))
	if len(r.publisher.sends) != 3 {
		t.Fatalf("the runner sent %d messages, want the second firing after the repeat", len(r.publisher.sends))
	}
	if second, first := r.publisher.sends[2].dedupeKey, r.publisher.sends[0].dedupeKey; second == first {
		t.Errorf("the second firing's dedupe key is the first firing's, %q; each firing has its own", second)
	}
}

// A send the listener did not deliver is sent again, with each try waiting longer, and each try
// is recorded; a try the listener takes ends the firing. Control: the same rig stepped before the
// backoff has passed sends nothing.
func TestAnUndeliveredSendIsRetriedWithBackoffAndRecorded(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.publisher.answer = func(string, int) sent { return sent{answer: answerNotDelivered, reason: "the listener answered 504"} }
	r.at(t.Context(), moment)
	r.at(t.Context(), moment.Add(30*time.Second))
	if got := len(r.publisher.sends); got != 1 {
		t.Fatalf("control: %d sends half a minute into a one-minute backoff, want the first alone", got)
	}
	r.at(t.Context(), moment.Add(time.Minute))
	r.at(t.Context(), moment.Add(2*time.Minute))
	if got := len(r.publisher.sends); got != 2 {
		t.Fatalf("control: %d sends a minute into the second backoff, which is two minutes", got)
	}
	r.at(t.Context(), moment.Add(3*time.Minute+time.Second))
	if got := len(r.publisher.sends); got != 3 {
		t.Fatalf("%d sends after the second backoff, want three tries", got)
	}
	last := store.recorded[len(store.recorded)-1]
	if last.Tries != 3 || last.Sent != 0 || last.Answer != answerNotDelivered || !strings.Contains(last.Reason, "504") {
		t.Fatalf("the recorded row after three tries is %+v", last)
	}
	r.publisher.answer = nil
	r.at(t.Context(), moment.Add(10*time.Minute))
	taken := store.recorded[len(store.recorded)-1]
	if taken.Answer != answerPublished || taken.Tries != 4 || taken.Sent != 1 {
		t.Fatalf("the row of the try the listener took is %+v", taken)
	}
	r.at(t.Context(), moment.Add(20*time.Minute))
	if got := len(r.publisher.sends); got != 4 {
		t.Errorf("the runner sent %d messages after the listener took one, want no fifth try", got)
	}
}

// A runner that starts over a store holding an item's firing sends it nothing again, and one
// that starts over a store holding nothing sends the first message: the control of the first.
func TestARunnerStartedOverARecordedFiringSendsItAgainNever(t *testing.T) {
	t.Parallel()
	recorded := stateRow{Rule: "infra979.trees", ItemKey: "item-1", Firing: 1, FirstAt: moment.UnixMilli(), LastAt: moment.UnixMilli(),
		Sent: 1, Answer: answerPublished, Tries: 1, Recipient: architectRole}
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}, states: []stateRow{recorded}}
	r := newRig(t, store)
	r.at(t.Context(), moment.Add(time.Minute))
	if got := len(r.publisher.sends); got != 0 {
		t.Fatalf("a runner started over a recorded firing sent %d messages, want none", got)
	}
	empty := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	control := newRig(t, empty)
	control.at(t.Context(), moment.Add(time.Minute))
	if got := len(control.publisher.sends); got != 1 {
		t.Fatalf("control: a runner started over a store holding no firing sent %d messages, want the first", got)
	}
}

// An item a rule no longer returns is recorded cleared and gets no further message; once it is
// returned again it is a new firing.
func TestAnItemTheRuleNoLongerReturnsIsClearedAndFiresAnewLater(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	store.rows[treeRuleQuery] = nil
	r.at(t.Context(), moment.Add(2*time.Hour))
	cleared := store.recorded[len(store.recorded)-1]
	if cleared.ClearedAt == 0 || cleared.Firing != 1 {
		t.Fatalf("the row of the cleared item is %+v, want firing 1 with cleared_at set", cleared)
	}
	r.at(t.Context(), moment.Add(48*time.Hour))
	if got := len(r.publisher.sends); got != 1 {
		t.Fatalf("the runner sent %d messages after the item cleared, want the first alone", got)
	}
	store.rows[treeRuleQuery] = []item{oneItem()}
	r.at(t.Context(), moment.Add(50*time.Hour))
	if got := len(r.publisher.sends); got != 2 {
		t.Fatalf("the runner sent %d messages once the item was returned again, want a new firing", got)
	}
	if got := r.publisher.sends[1].payload.Firing; got != 2 {
		t.Errorf("the new firing is numbered %d, want 2", got)
	}
}

// A rule whose query returns nothing sends nothing: k-alerts' negative control.
func TestARuleThatReturnsNothingSendsNothing(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.quiet")}, rows: map[string][]item{}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	r.at(t.Context(), moment.Add(48*time.Hour))
	if got := len(r.publisher.sends); got != 0 {
		t.Fatalf("a rule that returns nothing sent %d messages", got)
	}
	if len(store.recorded) != 0 {
		t.Fatalf("it recorded %+v", store.recorded)
	}
	if store.queries == 0 {
		t.Fatal("the rule's query never ran, so the row shows nothing about a rule that answers no item")
	}
}

// A rule with a fixed route sends to that role, whatever its rows' tree root.
func TestAFixedRouteSendsToThatRole(t *testing.T) {
	t.Parallel()
	fixed := treeRule("infra979.rollback")
	fixed.Route = fixedRole
	fixed.Query = "SELECT item, issue_key, detail FROM events.rollbacks"
	store := &fakeStore{rules: []storedRule{fixed},
		columns: map[string][]string{fixed.Query: {columnItem, columnIssueKey, columnDetail}},
		rows:    map[string][]item{fixed.Query: {{Key: "build-1", IssueKey: "INFRA-979", Detail: "a build served without the records"}}}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	if got := r.publisher.topics(); len(got) != 1 || got[0] != controllerTopic {
		t.Fatalf("a rule routed %s sent %v, want one message to %s", fixedRole, got, controllerTopic)
	}
	if got := store.recorded[0].Recipient; got != fixedRole {
		t.Errorf("the recorded recipient is %q, want %q", got, fixedRole)
	}
}

// A row of a tree-architect rule whose tree root is empty is recorded no-route and sends nothing,
// while the row beside it with a tree root is sent: the control that the rule itself sends.
func TestARowWithNoTreeRootIsRecordedNoRouteAndSendsNothing(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {
		{Key: "rooted", IssueKey: testIssue, TreeRoot: testTreeRoot, Detail: "a tree"},
		{Key: "rootless", IssueKey: testIssue, Detail: "no tree"},
	}}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	if got := r.publisher.topics(); len(got) != 1 || got[0] != architectTopic {
		t.Fatalf("the runner sent %v, want the rooted row alone", got)
	}
	var rootless *stateRow
	for i, row := range store.recorded {
		if row.ItemKey == "rootless" {
			rootless = &store.recorded[i]
		}
	}
	if rootless == nil || rootless.Answer != answerNoRoute || rootless.Sent != 0 {
		t.Fatalf("the row of the item with no tree root is %+v, want the answer %s and no send", rootless, answerNoRoute)
	}
	if !strings.Contains(rootless.Reason, "names no tree root") {
		t.Errorf("its reason is %q, want it to say the row names no tree root", rootless.Reason)
	}
}

// A shadow rule records each item and sends nothing; once its route is its real one, the item's
// next firing is sent: the control that the item was there to send all along.
func TestAShadowRuleRecordsItsItemAndSendsNothing(t *testing.T) {
	t.Parallel()
	shadow := treeRule("infra979.trees")
	shadow.Route = routeShadow
	store := &fakeStore{rules: []storedRule{shadow}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	if got := len(r.publisher.sends); got != 0 {
		t.Fatalf("a shadow rule sent %d messages", got)
	}
	if len(store.recorded) != 1 || store.recorded[0].Answer != answerShadow || store.recorded[0].Sent != 0 {
		t.Fatalf("a shadow rule recorded %+v, want one row with the answer %s", store.recorded, answerShadow)
	}
	store.rules = []storedRule{treeRule("infra979.trees")}
	r.at(t.Context(), moment.Add(2*time.Hour))
	if got := r.publisher.topics(); len(got) != 1 || got[0] != architectTopic {
		t.Fatalf("control: once the rule left shadow it sent %v, want one message to %s", got, architectTopic)
	}
	if got := store.recorded[len(store.recorded)-1].Firing; got != 2 {
		t.Errorf("the first firing after shadow is numbered %d, want 2", got)
	}
}

// Each rule the runner refuses at load is named with its reason, and runs nothing; the rule
// beside it runs, which is the control that the loader loads at all.
func TestTheLoaderRefusesEachRuleItCannotRunAndNamesTheReason(t *testing.T) {
	t.Parallel()
	noTreeRoot := treeRule("infra979.no-tree-root")
	noTreeRoot.Query = "SELECT item, issue_key, detail FROM events.sig_flat"
	noSource := treeRule("infra979.no-source")
	noSource.Sources = nil
	badSchedule := treeRule("infra979.bad-schedule")
	badSchedule.Schedule = "every hour"
	otherOwner := treeRule("infra979.other")
	otherOwner.Owner = "linux2194"
	controller := treeRule("infra979.controller")
	controller.Route = routeProjectController
	badRoute := treeRule("infra979.bad-route")
	badRoute.Route = "Not A Role"
	good := treeRule("infra979.good")
	store := &fakeStore{
		rules:   []storedRule{noTreeRoot, noSource, badSchedule, otherOwner, controller, badRoute, good},
		columns: map[string][]string{noTreeRoot.Query: {columnItem, columnIssueKey, columnDetail}},
		rows:    map[string][]item{treeRuleQuery: {oneItem()}, noTreeRoot.Query: {oneItem()}},
	}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	for rule, reason := range map[string]string{
		"infra979.no-tree-root": "its query returns no tree_root column",
		"infra979.no-source":    "it names no source",
		"infra979.bad-schedule": "its schedule \"every hour\" is not a positive Go duration",
		"infra979.other":        "does not begin with its owner",
		"infra979.controller":   "its route project-controller is not served by this runner",
		"infra979.bad-route":    "is neither tree-architect",
	} {
		if got := r.refused[rule]; !strings.Contains(got, reason) {
			t.Errorf("the loader refused %s with %q, want it to say %q", rule, got, reason)
		}
	}
	if _, loaded := r.rules["infra979.good"]; !loaded || len(r.rules) != 1 {
		t.Fatalf("control: the loader loaded %d rules, want infra979.good alone", len(r.rules))
	}
	if got := len(r.publisher.sends); got != 1 {
		t.Fatalf("the refused rules sent %d messages between them, want the one of infra979.good", got)
	}
	if !strings.Contains(r.logs.String(), "its query returns no tree_root column") {
		t.Errorf("no log line names the refused rule's reason:\n%s", r.logs)
	}
}

// A rule's query may return more columns than the route reads, in any order, and the runner reads
// the ones it knows by name.
func TestARuleQueryMayReturnOtherColumnsInAnyOrder(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}},
		columns: map[string][]string{treeRuleQuery: {columnDetail, columnItem, columnIssueKey, columnTreeRoot, "project", "extra"}}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	if got := r.publisher.topics(); len(got) != 1 || got[0] != architectTopic {
		t.Fatalf("the runner sent %v, want one message to %s", got, architectTopic)
	}
	if message := r.publisher.sends[0].message; !strings.Contains(message, testIssue) || !strings.Contains(message, "the tree has not converged") {
		t.Errorf("the message is %q, want it to name the issue and the rule's detail", message)
	}
}

// The runner runs only each owner's newest version, and a rule a newer version leaves out stops.
func TestOnlyTheNewestVersionOfEachOwnerRuns(t *testing.T) {
	t.Parallel()
	newest := treeRule("infra979.trees")
	newest.Version = 2
	other := treeRule("linux2194.flags")
	other.Owner = "linux2194"
	other.Version = 7
	store := &fakeStore{rules: []storedRule{newest, other}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	if _, runs := r.rules["infra979.trees"]; !runs {
		t.Fatal("the newest version of infra979 does not run")
	}
	if _, runs := r.rules["linux2194.flags"]; !runs {
		t.Fatal("linux2194's rule does not run beside infra979's")
	}
}

// A store that cannot be read sends nothing and keeps what it has: a failed read of the rules
// keeps the rules it read before, a failed query clears no item, and a failed record is written
// again at the next step.
func TestAStoreThatFailsSendsNothingAndKeepsWhatItHas(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	store.recordErr = errors.New("clickhouse is down")
	r.at(t.Context(), moment)
	if len(r.unrecorded) != 1 {
		t.Fatalf("a failed record left %d rows to write again, want the one of the send", len(r.unrecorded))
	}
	store.recordErr = nil
	r.at(t.Context(), moment.Add(time.Minute))
	if len(r.unrecorded) != 0 || len(store.recorded) != 1 {
		t.Fatalf("the row was not written again: %d left, %d recorded", len(r.unrecorded), len(store.recorded))
	}
	store.rulesErr = errors.New("clickhouse is down")
	r.loadedAt = time.Time{}
	r.at(t.Context(), moment.Add(2*time.Hour))
	if _, runs := r.rules["infra979.trees"]; !runs {
		t.Fatal("a failed read of the rules dropped the rule the runner had")
	}
	store.rulesErr, store.itemsErr = nil, errors.New("the query failed")
	r.at(t.Context(), moment.Add(4*time.Hour))
	if got := store.recorded[len(store.recorded)-1].ClearedAt; got != 0 {
		t.Error("a failed query cleared the item")
	}
}

// An item whose tree root names a project no state message of the store names a token for yet is
// recorded not-delivered, naming the project, and sends nothing; it is routed again at its next
// try, so once a state message names the token its first message reaches the architect, well
// before the repeat interval. Control: the same item while the token is still unknown sends
// nothing at that try.
func TestAnItemOfAProjectWithNoTokenYetIsTriedAgain(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}},
		tokens: map[string]string{}}
	r := newRig(t, store)
	r.at(t.Context(), moment)
	if got := len(r.publisher.sends); got != 0 {
		t.Fatalf("the runner sent %d messages for a project with no token", got)
	}
	recorded := store.recorded[len(store.recorded)-1]
	if recorded.Answer != answerNotDelivered || !strings.Contains(recorded.Reason, testProjectKey) {
		t.Fatalf("the recorded row is %+v, want %s naming the project", recorded, answerNotDelivered)
	}
	r.at(t.Context(), moment.Add(2*time.Minute))
	if got := len(r.publisher.sends); got != 0 {
		t.Fatalf("control: the runner sent %d messages while the token is still unknown", got)
	}
	store.tokens = map[string]string{testProjectKey: testProjectTkn}
	r.at(t.Context(), moment.Add(10*time.Minute))
	if got := r.publisher.topics(); len(got) != 1 || got[0] != architectTopic {
		t.Fatalf("once a state message named the token the runner sent %v, want the first message to %s", got, architectTopic)
	}
	if got := r.publisher.sends[0].payload; got.Firing != 1 || got.Again {
		t.Errorf("the message is %+v, want the first firing", got)
	}
}

// A retry runs the rule's query again first, so an item the query stopped returning between a
// failed send and its retry gets no message and is recorded cleared, however long the rule's
// schedule is. Control: the same rig whose query still returns the item sends the retry.
func TestARetryOfAnItemTheRuleNoLongerReturnsSendsNothing(t *testing.T) {
	t.Parallel()
	for _, still := range []bool{false, true} {
		store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
		r := newRig(t, store)
		r.publisher.answer = func(string, int) sent { return sent{answer: answerNotDelivered, reason: "504"} }
		r.at(t.Context(), moment)
		r.publisher.answer = nil
		if !still {
			store.rows[treeRuleQuery] = nil
		}
		r.at(t.Context(), moment.Add(2*time.Minute))
		switch got := len(r.publisher.sends); {
		case still && got != 2:
			t.Fatalf("control: the item still returned got %d sends, want the first and its retry", got)
		case !still && got != 1:
			t.Fatalf("an item the hourly rule stopped returning got %d sends, want the failed first alone", got)
		}
		if !still && store.recorded[len(store.recorded)-1].ClearedAt == 0 {
			t.Fatalf("the item's last row is %+v, want it recorded cleared", store.recorded[len(store.recorded)-1])
		}
	}
}

// An item of a rule a newer version removed, with a retry still due, is due nothing: the runner
// sleeps until its next reload rather than wake at once again and again.
func TestARemovedRulesRetryIsDueNothing(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.publisher.answer = func(string, int) sent { return sent{answer: answerNotDelivered, reason: "504"} }
	r.at(t.Context(), moment)
	if due := r.nextDue(); !due.Equal(moment.Add(time.Minute)) {
		t.Fatalf("control: with the rule loaded the next due moment is %s, want the retry a minute on", due)
	}
	store.rules = nil
	r.loadedAt = time.Time{}
	r.at(t.Context(), moment.Add(2*time.Minute))
	if due := r.nextDue(); due.Before(moment.Add(time.Hour)) {
		t.Fatalf("with the rule removed the next due moment is %s, want the reload an hour on", due)
	}
}

// A rule whose query fails at a retry is not run again for a retry before the first backoff has
// passed. Control: once the query answers, the retry is sent.
func TestAFailedQueryHoldsTheRetryBack(t *testing.T) {
	t.Parallel()
	store := &fakeStore{rules: []storedRule{treeRule("infra979.trees")}, rows: map[string][]item{treeRuleQuery: {oneItem()}}}
	r := newRig(t, store)
	r.publisher.answer = func(string, int) sent { return sent{answer: answerNotDelivered, reason: "504"} }
	r.at(t.Context(), moment)
	r.publisher.answer = nil
	store.itemsErr = errors.New("the query failed")
	at := moment.Add(2 * time.Minute)
	r.at(t.Context(), at)
	if due := r.nextDue(); due.Before(at.Add(time.Minute)) {
		t.Fatalf("after a failed query the next due moment is %s, want the hold a minute on", due)
	}
	queries := store.queries
	r.at(t.Context(), at.Add(30*time.Second))
	if store.queries != queries {
		t.Fatalf("the rule was run %d more times inside its hold", store.queries-queries)
	}
	store.itemsErr = nil
	r.at(t.Context(), at.Add(time.Minute))
	if got := len(r.publisher.sends); got != 2 {
		t.Fatalf("control: once the query answered the runner sent %d messages, want the first and its retry", got)
	}
}

// The listener's answers, as the publisher reads them off the publish route.
func TestTheListenersAnswersAreReadAsTheDaemonReadsThem(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		status int
		body   string
		want   sent
	}{
		"a live holder took it":   {http.StatusOK, `{"holder":"ses-architect"}`, sent{answer: answerPublished, holder: "ses-architect"}},
		"no claim holds the role": {http.StatusNotFound, `{"error":"no holder","reason":"unclaimed"}`, sent{answer: answerNoLiveHolder}},
		"the holder lapsed":       {http.StatusNotFound, `{"error":"no holder","reason":"holder_lapsed","holder":"ses-gone","holder_state":"gone"}`, sent{answer: answerNoLiveHolder}},
		"the holder is unresponsive": {http.StatusNotFound, `{"error":"no holder","reason":"holder_lapsed","holder":"ses-slow","holder_state":"unresponsive"}`,
			sent{answer: answerHolderUnresponsive, holder: "ses-slow"}},
		"the holder did not confirm": {http.StatusGatewayTimeout, `{"error":"not delivered","reason":"receipt_timeout"}`, sent{answer: answerNotDelivered}},
		"the listener refused it":    {http.StatusBadRequest, `{"error":"topic is required"}`, sent{answer: answerNotDelivered}},
		"a proxy answered":           {http.StatusBadGateway, "bad gateway", sent{answer: answerNotDelivered}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/messages/publish" {
					t.Errorf("the publisher called %s, want /v1/messages/publish", r.URL.Path)
				}
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}))
			t.Cleanup(server.Close)
			got := newEnvoyPublisher(server.URL, "").Publish(t.Context(), architectTopic, "a message", alertPayload{Kind: "alert"}, "key")
			if got.answer != row.want.answer || got.holder != row.want.holder {
				t.Fatalf("the answer is %+v, want %+v", got, row.want)
			}
			if !ended(got.answer) && got.reason == "" {
				t.Error("an answer the runner sends again carries no reason")
			}
		})
	}
}

// A listener that answers nothing at all is not-delivered, with the failure as the reason.
func TestAListenerThatAnswersNothingIsNotDelivered(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Close()
	got := newEnvoyPublisher(server.URL, "").Publish(t.Context(), architectTopic, "a message", alertPayload{}, "key")
	if got.answer != answerNotDelivered || got.reason == "" {
		t.Fatalf("the answer is %+v, want %s with a reason", got, answerNotDelivered)
	}
}

// The publisher reads its bearer again at each send, so a rotated token is the one presented.
func TestTheBearerIsReadAgainAtEachSend(t *testing.T) {
	t.Parallel()
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		fmt.Fprint(w, `{"holder":"ses-architect"}`)
	}))
	t.Cleanup(server.Close)
	file := writeFile(t, "first-token\n")
	publisher := newEnvoyPublisher(server.URL, file)
	publisher.Publish(t.Context(), architectTopic, "a message", alertPayload{}, "key-1")
	writeOver(t, file, "second-token")
	publisher.Publish(t.Context(), architectTopic, "a message", alertPayload{}, "key-2")
	if want := []string{"Bearer first-token", "Bearer second-token"}; len(seen) != 2 || seen[0] != want[0] || seen[1] != want[1] {
		t.Fatalf("the listener saw %v, want %v", seen, want)
	}
}

// The publish request is the one the daemon's publisher makes: keep false, handoff false, the
// payload as a JSON document in a string, and the dedupe key the runner chose.
func TestThePublishRequestIsTheOneTheDaemonMakes(t *testing.T) {
	t.Parallel()
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := make([]byte, 4096)
		n, _ := r.Body.Read(read)
		body = string(read[:n])
		fmt.Fprint(w, `{"holder":"ses-architect"}`)
	}))
	t.Cleanup(server.Close)
	newEnvoyPublisher(server.URL, "").Publish(t.Context(), architectTopic, "a message", alertPayload{Kind: "alert", Rule: "infra979.trees"}, "alert-runner.key.1")
	for _, want := range []string{`"topic":"` + architectTopic + `"`, `"keep":false`, `"handoff":false`, `"dedupe_key":"alert-runner.key.1"`, `\"rule\":\"infra979.trees\"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the request body %s does not carry %s", body, want)
		}
	}
}
