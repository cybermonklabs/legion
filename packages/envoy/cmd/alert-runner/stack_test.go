//go:build alertstack

// k-alerts (dispatch://INFRA-979/artifact/verification-md#b-k-alerts) on a local stack: the event
// store's ClickHouse with Legion's migrations applied, a real Envoy listener on a NATS server of its
// own, the sessions that hold the roles the rules route to, and the runner's own binary, which the
// check restarts once. Every rule the check adds names sources = ['store:self'].
//
// It needs a running store, as the event store's own tests take it (TELEMETRY_CLICKHOUSE_URL and
// TELEMETRY_NATS_URL, a builds Job's sidecars, telemetrytest.Options), and it builds the listener
// and the runner from this checkout. ALERT_STACK_SPEED=fast runs the same check in about two
// minutes, to debug the stack; the check itself runs at the timing the Verification document
// names (a 1-minute schedule, a 5-minute repeat, 12 minutes of reading and 5 more after the items
// clear). ALERT_STACK_BREAK builds the runner with one of its control breaks (controlBreaks), with
// the alertcontrol tag the breaks need (control.go), and the check must then fail: the Job that
// runs it requires a failure naming the assertion the break defeats. With no break, the check runs
// the release build, the one the Envoy image ships.
//
//	go test -tags alertstack -count=1 -timeout 45m -run '^TestKAlerts$' ./cmd/alert-runner/
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// stackTiming is the check's timing: each rule's schedule, the repeat interval, the runner's first
// and longest backoff, when after the start the vanishing item clears and the runner restarts,
// how long the check reads before the items clear, and how long after.
type stackTiming struct {
	schedule, repeat, retryFirst, retryMax time.Duration
	vanishAt, restartAt, read, after       time.Duration
}

// The two timings: the Verification document's, and a fast one that runs the same steps.
var (
	kAlertsTiming = stackTiming{schedule: time.Minute, repeat: 5 * time.Minute, retryFirst: 20 * time.Second, retryMax: time.Minute,
		vanishAt: 90 * time.Second, restartAt: 3 * time.Minute, read: 12 * time.Minute, after: 5 * time.Minute}
	fastTiming = stackTiming{schedule: 5 * time.Second, repeat: 40 * time.Second, retryFirst: 4 * time.Second, retryMax: 8 * time.Second,
		vanishAt: 15 * time.Second, restartAt: 25 * time.Second, read: 90 * time.Second, after: 40 * time.Second}
)

// The roles the stack's rules route to, and the sessions that hold them.
const (
	stackArchitect      = "legion-acme-acme-1-architect"
	stackAcmeController = "legion-acme-controller"
	stackInfraControl   = "legion-infra-controller"
	listenerBearer      = "kalerts-listener-token"
	runnerPassword      = "kalerts-runner"
)

var holders = map[string]string{
	stackArchitect:      "ses_kalerts_architect",
	stackAcmeController: "ses_kalerts_acme_controller",
	stackInfraControl:   "ses_kalerts_infra_controller",
}

// seedTable holds each test rule's items: one row for each (rule, item), the newest version kept,
// and an item clears when its newest row is not active.
const seedTable = `CREATE TABLE events.k_alerts_items (
    rule String,
    item String,
    issue_key String,
    tree_root String,
    detail String,
    active UInt8,
    version UInt64
) ENGINE = ReplicatedReplacingMergeTree(version)
ORDER BY (rule, item)`

// stackRule is one rule the check adds, as owner kalerts writes it.
type stackRule struct {
	name, route, query string
	version            uint32
	sources            []string
}

// itemsOf is the query of a rule over its seeded rows, returning the columns columns names.
func itemsOf(rule, columns string) string {
	return "SELECT " + columns + " FROM events.k_alerts_items FINAL WHERE rule = '" + rule + "' AND active = 1"
}

// stackRules are the rules the check adds: every one names store:self but kalerts.nosource, which
// names none and must be refused.
func stackRules() []stackRule {
	self := []string{"store:self"}
	return []stackRule{
		// detail, item, issue_key, tree_root and project in that order, and one extra column.
		{name: "kalerts.tree", route: "tree-architect", version: 1, sources: self,
			query: itemsOf("tree", "detail, item, issue_key, tree_root, 'ACME' AS project, 'extra' AS extra")},
		{name: "kalerts.fixed", route: stackAcmeController, version: 1, sources: self,
			query: itemsOf("fixed", "item, issue_key, tree_root, detail")},
		{name: "kalerts.noroot", route: "tree-architect", version: 1, sources: self,
			query: itemsOf("noroot", "item, issue_key, tree_root, detail")},
		{name: "kalerts.notreeroot", route: "tree-architect", version: 1, sources: self,
			query: itemsOf("tree", "item, issue_key, detail")},
		{name: "kalerts.nosource", route: "tree-architect", version: 1, sources: nil,
			query: itemsOf("nosource", "item, issue_key, tree_root, detail")},
		{name: "kalerts.shadow", route: "shadow", version: 1, sources: self,
			query: itemsOf("shadow", "item, issue_key, tree_root, detail")},
		{name: "kalerts.empty", route: "tree-architect", version: 1, sources: self,
			query: itemsOf("empty", "item, issue_key, tree_root, detail")},
		{name: "kalerts.vanish", route: "tree-architect", version: 1, sources: self,
			query: itemsOf("vanish", "item, issue_key, tree_root, detail")},
		// Version 0 of the owner, older than every rule above, which the runner must not run.
		{name: "kalerts.old", route: "tree-architect", version: 0, sources: self,
			query: itemsOf("old", "item, issue_key, tree_root, detail")},
	}
}

// seedRow is one row of the seed table.
type seedRow struct {
	Rule     string `json:"rule"`
	Item     string `json:"item"`
	IssueKey string `json:"issue_key"`
	TreeRoot string `json:"tree_root"`
	Detail   string `json:"detail"`
	Active   uint8  `json:"active"`
	Version  uint64 `json:"version"`
}

// seedRows are the check's items: one for each rule that returns one, kalerts.empty's none. The
// item of kalerts.noroot names its issue ACME-1 and no tree root: a runner that routed it to the
// architect of its issue would send it where the check reads.
func seedRows() []seedRow {
	return []seedRow{
		{Rule: "tree", Item: "item-tree", IssueKey: "ACME-7", TreeRoot: "ACME-1", Detail: "the seeded item of kalerts.tree", Active: 1, Version: 1},
		{Rule: "fixed", Item: "item-fixed", IssueKey: "ACME-8", Detail: "the seeded item of kalerts.fixed", Active: 1, Version: 1},
		{Rule: "noroot", Item: "item-noroot", IssueKey: "ACME-1", Detail: "the seeded item of kalerts.noroot", Active: 1, Version: 1},
		{Rule: "nosource", Item: "item-nosource", IssueKey: "ACME-9", TreeRoot: "ACME-1", Detail: "the seeded item of kalerts.nosource", Active: 1, Version: 1},
		{Rule: "shadow", Item: "item-shadow", IssueKey: "ACME-10", TreeRoot: "ACME-1", Detail: "the seeded item of kalerts.shadow", Active: 1, Version: 1},
		{Rule: "vanish", Item: "item-vanish", IssueKey: "ACME-11", TreeRoot: "ACME-1", Detail: "the seeded item of kalerts.vanish", Active: 1, Version: 1},
		{Rule: "old", Item: "item-old", IssueKey: "ACME-12", TreeRoot: "ACME-1", Detail: "the seeded item of kalerts.old", Active: 1, Version: 1},
	}
}

// stack is the running check: the store, the listener behind a proxy that can fail a send, the
// messages the holders' sessions were stored, and the runner's processes.
type stack struct {
	t        *testing.T
	timing   stackTiming
	store    *telemetrytest.Store
	listener string
	proxy    *failingProxy
	runner   string
	runs     []*cmdtest.Process
	env      []string

	mu        sync.Mutex
	delivered []deliveredMessage
}

// deliveredMessage is one message the listener stored for a holder's session: the session, its
// topic, the alert's payload and when the listener issued it.
type deliveredMessage struct {
	session  string
	topic    string
	dedupe   string
	alert    alertPayload
	issuedAt time.Time
}

func (m deliveredMessage) String() string {
	return fmt.Sprintf("%s %s firing %d to %s at %s", m.alert.Rule, m.alert.Item, m.alert.Firing, m.session, m.issuedAt.Format(time.RFC3339))
}

// TestKAlerts is k-alerts, with each of its cases; ALERT_STACK_BREAK names the control it runs
// instead. The verdicts are the assertions below, each named for what it shows and for the break
// that defeats it, so a control's run names the assertion it failed.
func TestKAlerts(t *testing.T) {
	timing := kAlertsTiming
	if os.Getenv("ALERT_STACK_SPEED") == "fast" {
		timing = fastTiming
	}
	s := startStack(t, timing, os.Getenv("ALERT_STACK_BREAK"))
	start := time.Now()
	s.startRunner()

	// The vanishing item clears before its repeat; the runner restarts after every first
	// message, once the failed send has been tried again and recorded.
	s.sleepUntil(start.Add(timing.vanishAt))
	s.seed(seedRow{Rule: "vanish", Item: "item-vanish", IssueKey: "ACME-11", TreeRoot: "ACME-1", Detail: "cleared", Active: 0, Version: 2})
	vanishedAt := time.Now()
	s.sleepUntil(start.Add(timing.restartAt))
	checkpoint := s.states()
	s.restartRunner()

	// The items still returned get their second message, and then clear.
	s.sleepUntil(start.Add(timing.read))
	for _, row := range []seedRow{
		{Rule: "tree", Item: "item-tree", IssueKey: "ACME-7", TreeRoot: "ACME-1", Detail: "cleared", Active: 0, Version: 2},
		{Rule: "fixed", Item: "item-fixed", IssueKey: "ACME-8", Detail: "cleared", Active: 0, Version: 2},
	} {
		s.seed(row)
	}
	clearedAt := time.Now()
	s.sleepUntil(clearedAt.Add(timing.after))
	final := s.states()
	output := s.runnerOutput()
	messages := s.messages()
	t.Logf("the listener stored %d messages:", len(messages))
	for _, message := range messages {
		t.Logf("  %s", message)
	}
	t.Logf("the proxy failed %d sends of kalerts.tree", s.proxy.failedCount())

	firings := func(rule, session string) []deliveredMessage {
		var found []deliveredMessage
		for _, message := range messages {
			if message.alert.Rule == rule && (session == "" || message.session == session) {
				found = append(found, message)
			}
		}
		return found
	}
	numbers := func(found []deliveredMessage) []uint32 {
		var firing []uint32
		for _, message := range found {
			firing = append(firing, message.alert.Firing)
		}
		return firing
	}
	tree := firings("kalerts.tree", holders[stackArchitect])
	fixed := firings("kalerts.fixed", holders[stackAcmeController])

	// [no-first] Each item's first message reaches its role when the item first appears.
	if !slices.Contains(numbers(tree), 1) || !slices.Contains(numbers(fixed), 1) {
		t.Errorf("first message [no-first]: the architect holds kalerts.tree's firings %v and the ACME controller kalerts.fixed's %v; want firing 1 in each",
			numbers(tree), numbers(fixed))
	}
	// [no-repeat] A second message after the repeat interval, and only one: two messages in all,
	// the second at least the repeat interval after the first.
	for name, found := range map[string][]deliveredMessage{"kalerts.tree": tree, "kalerts.fixed": fixed} {
		if got := numbers(found); !slices.Equal(got, []uint32{1, 2}) {
			t.Errorf("second message [no-repeat]: %s's messages are the firings %v, want 1 and then 2", name, got)
			continue
		}
		if gap := found[1].issuedAt.Sub(found[0].issuedAt); gap < timing.repeat-2*time.Second {
			t.Errorf("second message [no-repeat]: %s's second message came %s after its first, before the repeat interval %s", name, gap, timing.repeat)
		}
	}
	// [forget-state] No firing is sent twice, across the restart or otherwise.
	seen := map[string]int{}
	for _, message := range messages {
		seen[fmt.Sprintf("%s %s %d", message.alert.Rule, message.alert.Item, message.alert.Firing)]++
	}
	for firing, count := range seen {
		if count > 1 {
			t.Errorf("none twice [forget-state]: the listener stored %s %d times", firing, count)
		}
	}
	// [no-retry] The send the proxy failed was sent again and reached the architect.
	if s.proxy.failedCount() != 1 || !slices.Contains(numbers(tree), 1) {
		t.Errorf("retried [no-retry]: the proxy failed %d sends of kalerts.tree and the architect holds its firings %v; want one failure and firing 1 delivered",
			s.proxy.failedCount(), numbers(tree))
	}
	// [unrecorded-retry] The failed send is recorded: kalerts.tree's row before its second firing
	// says firing 1 took two tries, the first not delivered.
	if row, ok := checkpoint[stateKey("kalerts.tree", "item-tree")]; !ok || row.Firing != 1 || row.Tries != 2 || row.Sent != 1 ||
		row.Answer != answerPublished || !strings.HasPrefix(row.Reason, answerNotDelivered) {
		t.Errorf("recorded [unrecorded-retry]: kalerts.tree's row at the restart is %+v; want firing 1 published at its second try, its reason the first try's %s",
			row, answerNotDelivered)
	}
	// [send-cleared] No message after an item clears: kalerts.vanish's one message, and nothing
	// for kalerts.tree or kalerts.fixed after they clear; each is recorded cleared.
	if got := numbers(firings("kalerts.vanish", "")); !slices.Equal(got, []uint32{1}) {
		t.Errorf("none after it clears [send-cleared]: kalerts.vanish's messages are the firings %v, want its first alone (it cleared at %s)", got, vanishedAt.Format(time.RFC3339))
	}
	for _, message := range messages {
		if (message.alert.Rule == "kalerts.tree" || message.alert.Rule == "kalerts.fixed") && message.issuedAt.After(clearedAt) {
			t.Errorf("none after it clears [send-cleared]: %s came after the items cleared at %s", message, clearedAt.Format(time.RFC3339))
		}
	}
	for _, key := range []string{stateKey("kalerts.vanish", "item-vanish"), stateKey("kalerts.tree", "item-tree"), stateKey("kalerts.fixed", "item-fixed")} {
		if row := final[key]; row.ClearedAt == 0 {
			t.Errorf("none after it clears [send-cleared]: %s's row is %+v, want it recorded cleared", key, row)
		}
	}
	// [any-columns] A tree-architect rule whose query has no tree_root column is refused at load,
	// with its reason, and runs nothing.
	if !refused(output, "kalerts.notreeroot", "tree_root") || final.has("kalerts.notreeroot") {
		t.Errorf("refused without tree_root [any-columns]: the runner's output names no refusal of kalerts.notreeroot naming tree_root, or the rule recorded rows (%v)",
			final.has("kalerts.notreeroot"))
	}
	// [any-source] A rule with no source is refused at load and runs nothing.
	if !refused(output, "kalerts.nosource", "names no source") || final.has("kalerts.nosource") || len(firings("kalerts.nosource", "")) > 0 {
		t.Errorf("refused with no source [any-source]: the runner's output names no refusal of kalerts.nosource, or the rule ran")
	}
	// [route-empty-root] A tree-architect row with an empty tree root is recorded no-route and
	// sends nothing.
	if row := final[stateKey("kalerts.noroot", "item-noroot")]; row.Answer != answerNoRoute || len(firings("kalerts.noroot", "")) > 0 {
		t.Errorf("no route [route-empty-root]: kalerts.noroot's row is %+v and it sent %d messages; want %s and none", row, len(firings("kalerts.noroot", "")), answerNoRoute)
	}
	// [shadow-sends] A shadow rule records its item and sends nothing.
	if row := final[stateKey("kalerts.shadow", "item-shadow")]; row.Answer != answerShadow || len(firings("kalerts.shadow", "")) > 0 {
		t.Errorf("shadow [shadow-sends]: kalerts.shadow's row is %+v and it sent %d messages; want %s and none", row, len(firings("kalerts.shadow", "")), answerShadow)
	}
	// [fixed-to-architect] A rule with a fixed route sends to that role, whatever its rows' tree
	// root: kalerts.fixed to the ACME controller, and infra979.dispatch-rollback to the INFRA
	// controller, with the build that served without the records and its window.
	rollback := firings("infra979.dispatch-rollback", holders[stackInfraControl])
	if len(fixed) == 0 || len(rollback) != 1 || rollback[0].alert.Item != "dispatch-server-started-"+strings.Repeat("b", 40)+"-1" {
		t.Errorf("fixed route [fixed-to-architect]: the ACME controller holds %d messages of kalerts.fixed and the INFRA controller %v of infra979.dispatch-rollback; want messages of each, the rollback's for build bbbb…'s announcement",
			len(fixed), rollback)
	}
	// [all-versions] The runner runs each owner's newest version alone.
	if final.has("kalerts.old") || len(firings("kalerts.old", "")) > 0 {
		t.Errorf("newest version [all-versions]: kalerts.old, of version 0, ran")
	}
	// [empty-sends] A rule whose query returns nothing sends no message: k-alerts' negative
	// control.
	if final.has("kalerts.empty") || len(firings("kalerts.empty", "")) > 0 {
		t.Errorf("returns nothing [empty-sends]: kalerts.empty sent %d messages or recorded rows", len(firings("kalerts.empty", "")))
	}
	if t.Failed() {
		t.Logf("the runner's output:\n%s", output)
	}
}

// startStack starts the store with every migration applied, the listener and its holders, and
// builds the runner, with brk its control break when it names one.
func startStack(t *testing.T, timing stackTiming, brk string) *stack {
	t.Helper()
	if brk != "" && !slices.Contains(controlBreaks, brk) {
		t.Fatalf("ALERT_STACK_BREAK=%q is no break of the runner's (%v)", brk, controlBreaks)
	}
	options := telemetrytest.Options{ClickHouseURL: os.Getenv("TELEMETRY_CLICKHOUSE_URL"), NATSURL: os.Getenv("TELEMETRY_NATS_URL")}
	if options.ClickHouseURL == "" || options.NATSURL == "" {
		t.Fatal("k-alerts runs on a running store: set TELEMETRY_CLICKHOUSE_URL and TELEMETRY_NATS_URL, as a builds Job's sidecars give them")
	}
	s := &stack{t: t, timing: timing}
	s.store = telemetrytest.Start(t, options)
	s.store.Migrate(t)
	s.store.GrantReaders(t)
	s.prepareStore()

	flags := []string{}
	if brk != "" {
		flags = []string{"-tags", "alertcontrol", "-ldflags", "-X main.breakForControl=" + brk}
	}
	listenerBinary := make(chan string, 1)
	go func() {
		listenerBinary <- cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})
	}()
	s.runner = cmdtest.BuildCommand(t, cmdtest.Command{Name: "alert-runner", Flags: flags})
	s.startListener(<-listenerBinary)
	s.proxy = newFailingProxy(t, s.listener, "kalerts.tree")
	tokenFile := filepath.Join(t.TempDir(), "envoy-token")
	passwordFile := filepath.Join(t.TempDir(), "clickhouse-password")
	for path, content := range map[string]string{tokenFile: listenerBearer, passwordFile: runnerPassword} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.env = []string{
		"ALERT_RUNNER_CLICKHOUSE_URL=" + s.store.URL,
		"ALERT_RUNNER_CLICKHOUSE_USER=alert_runner",
		"ALERT_RUNNER_CLICKHOUSE_PASSWORD_FILE=" + passwordFile,
		"ALERT_RUNNER_ENVOY_URL=" + s.proxy.server.URL,
		"ALERT_RUNNER_ENVOY_TOKEN_FILE=" + tokenFile,
		"ALERT_RUNNER_REPEAT=" + timing.repeat.String(),
		"ALERT_RUNNER_RETRY_FIRST=" + timing.retryFirst.String(),
		"ALERT_RUNNER_RETRY_MAX=" + timing.retryMax.String(),
		"ALERT_RUNNER_RELOAD=" + timing.schedule.String(),
	}
	return s
}

// prepareStore makes what the deployment and the rules' owners make: the runner's login with the
// grants and the settings profile the agent-infra declarations give it, the seeded items, the
// rules, a Legion state message naming project ACME's token, and Dispatch's build announcements
// that infra979.dispatch-rollback reads.
func (s *stack) prepareStore() {
	t := s.t
	admin := s.store.Client(telemetrytest.Admin)
	statements := []string{
		"DROP USER IF EXISTS alert_runner",
		"DROP SETTINGS PROFILE IF EXISTS alert_runner",
		"CREATE USER alert_runner IDENTIFIED WITH sha256_password BY '" + runnerPassword + "'",
		"CREATE SETTINGS PROFILE alert_runner SETTINGS max_execution_time = 30 MAX 30, timeout_overflow_mode = 'throw' CONST, " +
			"max_threads = 4 MAX 4, max_memory_usage = 8000000000 MAX 8000000000 TO alert_runner",
		seedTable,
		"GRANT SELECT ON events.alert_rules TO alert_runner",
		"GRANT SELECT, INSERT ON events.alert_state TO alert_runner",
		"GRANT SELECT ON events.bus TO alert_runner",
		"GRANT SELECT ON events.k_alerts_items TO alert_runner",
	}
	for _, statement := range statements {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("prepare the store: %s: %v", statement, err)
		}
	}
	s.seed(seedRows()...)
	var rules strings.Builder
	rules.WriteString("INSERT INTO events.alert_rules (name, owner, version, schedule, route, sources, query) FORMAT JSONEachRow\n")
	for _, rule := range stackRules() {
		row, err := json.Marshal(map[string]any{"name": rule.name, "owner": "kalerts", "version": rule.version, "schedule": s.timing.schedule.String(),
			"route": rule.route, "sources": append([]string{}, rule.sources...), "query": rule.query})
		if err != nil {
			t.Fatal(err)
		}
		rules.Write(row)
		rules.WriteByte('\n')
	}
	if err := admin.Exec(t.Context(), rules.String()); err != nil {
		t.Fatalf("write the rules: %v", err)
	}
	var bus strings.Builder
	bus.WriteString("INSERT INTO events.bus (stream, subject, written_at, body) FORMAT JSONEachRow\n")
	state, err := json.Marshal(map[string]any{"event_id": "kalerts-state-1", "source": "legion", "payload": `{"project":"ACME","stateId":"00000000-0000-4000-8000-000000000001","seq":1,"events":[]}`})
	if err != nil {
		t.Fatal(err)
	}
	writeBusRow(t, &bus, "notifications.legion.acme.state", time.Now().UTC(), string(state))
	for _, announcement := range []struct {
		commit string
		at     time.Time
		emits  []string
	}{
		{strings.Repeat("a", 40), time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), []string{"step.recorded", "plan.recorded"}},
		{strings.Repeat("b", 40), time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), []string{}},
		{strings.Repeat("c", 40), time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), []string{"step.recorded", "plan.recorded"}},
	} {
		payload, err := json.Marshal(map[string]any{"commit": announcement.commit, "started_at": announcement.at.Format(time.RFC3339), "emits": announcement.emits})
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := json.Marshal(map[string]any{"event_id": "dispatch-server-started-" + announcement.commit + "-1", "source": "dispatch", "payload": string(payload)})
		if err != nil {
			t.Fatal(err)
		}
		writeBusRow(t, &bus, "notifications.dispatch.server.started", announcement.at, string(envelope))
	}
	if err := admin.Exec(t.Context(), bus.String()); err != nil {
		t.Fatalf("write the bus rows: %v", err)
	}
}

func writeBusRow(t *testing.T, bus *strings.Builder, subject string, at time.Time, body string) {
	t.Helper()
	row, err := json.Marshal(map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": subject, "written_at": at.Format("2006-01-02 15:04:05.000"), "body": body})
	if err != nil {
		t.Fatal(err)
	}
	bus.Write(row)
	bus.WriteByte('\n')
}

// seed writes rows into the seed table.
func (s *stack) seed(rows ...seedRow) {
	s.t.Helper()
	var body strings.Builder
	body.WriteString("INSERT INTO events.k_alerts_items FORMAT JSONEachRow\n")
	for _, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			s.t.Fatal(err)
		}
		body.Write(encoded)
		body.WriteByte('\n')
	}
	if err := s.store.Client(telemetrytest.Admin).Exec(s.t.Context(), body.String()); err != nil {
		s.t.Fatalf("seed %d rows: %v", len(rows), err)
	}
}

// startListener runs the listener on a NATS server of its own, registers a session for each role
// the rules route to and keeps it live, and reads every message the listener stores for a session.
func (s *stack) startListener(binary string) {
	t := s.t
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=kalerts",
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=" + listenerBearer,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	process := cmdtest.Start(t, "the listener", cmd)
	s.listener = "http://" + held.Addr
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", process.Output.String())
		}
	})
	healthy := false
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		response, err := http.Get(s.listener + "/healthz")
		if err != nil {
			continue
		}
		var health struct {
			Status string `json:"status"`
		}
		_ = json.NewDecoder(response.Body).Decode(&health)
		response.Body.Close()
		if health.Status == "healthy" {
			healthy = true
			break
		}
	}
	if !healthy {
		t.Fatalf("the listener was not healthy within two minutes:\n%s", process.Output.String())
	}
	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	subscription, err := js.Subscribe("notifications.agent.>", s.take, natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the sessions' stored messages: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	for role, session := range holders {
		s.call("/v1/interests/subscribe", registration(session))
		s.call("/v1/roles/set", `{"session_id":"`+session+`","role":"`+role+`"}`)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			for _, session := range holders {
				if status, answer := s.post("/v1/interests/subscribe", registration(session)); status != http.StatusOK {
					t.Errorf("renew %s: %d %s", session, status, answer)
				}
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

// registration is a session's registration with its own consumer, as a plugin posts it at each
// heartbeat.
func registration(session string) string {
	body, _ := json.Marshal(map[string]any{"session_id": session, "self_subscribed": true, "topics": []string{}, "capabilities": []string{},
		"client_instance_id": "kalerts-" + session, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}})
	return string(body)
}

// take reads one message the listener stored on a session's own subject.
func (s *stack) take(message *natsgo.Msg) {
	var envelope listenerwire.Envelope
	if json.Unmarshal(message.Data, &envelope) != nil {
		return
	}
	var alert alertPayload
	if json.Unmarshal([]byte(envelope.Payload), &alert) != nil || alert.Kind != "alert" {
		return
	}
	session := message.Subject[strings.LastIndex(message.Subject, ".")+1:]
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delivered = append(s.delivered, deliveredMessage{session: session, topic: envelope.Topic, dedupe: envelope.DedupeKey, alert: alert,
		issuedAt: time.UnixMilli(envelope.IssuedAt).UTC()})
}

func (s *stack) messages() []deliveredMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.delivered)
}

// call posts body to the listener's route and requires a 200.
func (s *stack) call(route, body string) {
	s.t.Helper()
	if status, answer := s.post(route, body); status != http.StatusOK {
		s.t.Fatalf("%s: %d %s", route, status, answer)
	}
}

func (s *stack) post(route, body string) (int, string) {
	request, err := http.NewRequest(http.MethodPost, s.listener+route, strings.NewReader(body))
	if err != nil {
		return 0, err.Error()
	}
	request.Header.Set("Authorization", "Bearer "+listenerBearer)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

// startRunner starts one process of the runner.
func (s *stack) startRunner() {
	cmd := exec.Command(s.runner)
	cmd.Env = s.env
	s.runs = append(s.runs, cmdtest.Start(s.t, fmt.Sprintf("the runner's process %d", len(s.runs)+1), cmd))
}

// restartRunner kills the runner's process, as a crash or a node's loss ends it, and starts
// another.
func (s *stack) restartRunner() {
	last := s.runs[len(s.runs)-1]
	if err := last.Cmd.Process.Kill(); err != nil {
		s.t.Fatalf("kill the runner: %v", err)
	}
	<-last.Exited
	s.startRunner()
}

func (s *stack) runnerOutput() string {
	var all strings.Builder
	for i, run := range s.runs {
		fmt.Fprintf(&all, "--- process %d\n%s", i+1, run.Output.String())
	}
	return all.String()
}

func (s *stack) sleepUntil(at time.Time) {
	for _, run := range s.runs {
		select {
		case <-run.Exited:
			if run == s.runs[len(s.runs)-1] {
				s.t.Fatalf("the runner exited:\n%s", run.Output.String())
			}
		default:
		}
	}
	time.Sleep(time.Until(at))
}

// states is the latest row of each rule's item in events.alert_state.
func (s *stack) states() stateSet {
	s.t.Helper()
	answer, err := s.store.Client(telemetrytest.Admin).Query(s.t.Context(), `SELECT rule, item_key, firing, again,
    toUnixTimestamp64Milli(first_at) AS first_at, toUnixTimestamp64Milli(last_at) AS last_at,
    sent, answer, tries, recipient, holder, reason, toUnixTimestamp64Milli(cleared_at) AS cleared_at
FROM events.alert_state ORDER BY rule, item_key, last_at DESC LIMIT 1 BY rule, item_key FORMAT JSONEachRow`)
	if err != nil {
		s.t.Fatalf("read events.alert_state: %v", err)
	}
	set := stateSet{}
	if err := eachRow(answer, func(line []byte) error {
		var row stateRow
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		set[stateKey(row.Rule, row.ItemKey)] = row
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	return set
}

// stateSet is events.alert_state's latest row of each rule's item, by stateKey.
type stateSet map[string]stateRow

func stateKey(rule, item string) string { return rule + " " + item }

// has reports whether any row is of rule.
func (s stateSet) has(rule string) bool {
	for key := range s {
		if strings.HasPrefix(key, rule+" ") {
			return true
		}
	}
	return false
}

// refused reports whether the runner's output holds its refusal of rule with a reason naming why.
func refused(output, rule, why string) bool {
	for line := range strings.Lines(output) {
		if strings.Contains(line, "refused a rule") && strings.Contains(line, `"rule":"`+rule+`"`) && strings.Contains(line, why) {
			return true
		}
	}
	return false
}

// failingProxy stands between the runner and the listener, and fails the first send of rule by
// closing its connection unanswered, as a listener that died mid-request does.
type failingProxy struct {
	server  *httptest.Server
	mu      sync.Mutex
	matched int
}

func newFailingProxy(t *testing.T, target, rule string) *failingProxy {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	proxy := &failingProxy{}
	proxy.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.URL.Path == "/v1/messages/publish" && bytes.Contains(body, []byte(`\"rule\":\"`+rule+`\"`)) && proxy.failFirst() {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.(*net.TCPConn).SetLinger(0)
				_ = conn.Close()
			}
			return
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.server.Close)
	return proxy
}

// failFirst counts a send of the rule and reports whether it is the first, the one the proxy
// fails.
func (p *failingProxy) failFirst() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.matched++
	return p.matched == 1
}

// failedCount is how many sends of the rule the proxy failed: one once the runner sent the rule
// at all, none before.
func (p *failingProxy) failedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return min(p.matched, 1)
}
