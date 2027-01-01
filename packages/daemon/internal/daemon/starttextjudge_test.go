package daemon

// Orders of events around the text of an agent's start, by an independent tester. The file uses nothing that only the
// head has, so it also compiles on the base. What an agent heard is read from the texts that Envoy got.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sjtHead reports whether this commit has the message that names its start.
var sjtHead = func() bool { _, has := reflect.TypeOf(record.AgentMessage{}).FieldByName("Of"); return has }()

type sjtRecord struct {
	issue    string
	audience record.DesignAudience
}

type sjtAgent struct {
	name  string
	role  claim.Role
	at    phase.Phase
	token claim.Token
	told  []sjtRecord
	entry int64
	task  string
	conns []*fake.Conn
}

// sjtText is one text that an agent was told or is about to be told: a stored message, or a typed task at its confirmation.
type sjtText struct {
	row     int64
	key     string
	text    string
	agent   *sjtAgent
	typed   bool
	news    map[sjtRecord]int
	opened  int
	closed  int
	opening int
	event   int
	heard   int
	sends   int
}

type sjtOwn struct {
	agent  *sjtAgent
	words  string
	n      int
	start  int64
	exempt string
}

type sjtBegun struct {
	row record.OutboxRow
	err error
}

type sjtStored struct {
	id                    int64
	agent                 claim.Token
	news, alone, written  bool
	message, key, payload string
}

type sjtLaunch struct {
	token      claim.Token
	generation uint64
}

const (
	sjtSends = iota
	sjtNoAnswer
	sjtAnswerLost
	sjtRefuses
)

const (
	sjtKeeps = iota
	sjtFailsBeforeTheWrite
	sjtFailsAfterTheWrite
)

type sjtOrders struct {
	*newsPathRig
	seed     uint64
	rnd      *rand.Rand
	agents   []*sjtAgent
	order    []string
	wrong    []string
	texts    map[string]*sjtText
	learned  []*sjtText
	heard    []*sjtText
	own      []*sjtOwn
	begun    []sjtBegun
	running  int64
	mode     int
	keep     int
	kept     int
	half     map[int64]bool
	approved int
	latest   int
	openings int
	owedAt   map[sjtRecord]int
	byRole   map[*sjtAgent]int
	logs     *syncBuffer
	typed    bool
	toggles  bool
	silent   bool
	setMu    sync.Mutex
	settings map[claim.Role]bool
	launched map[sjtLaunch]bool
	count    map[string]int
	prompted map[string]int     // the opening that stood when a typed task was last sent
	seenOf   map[*fake.Conn]int // how many prompts of a session are noted
	tracing  bool
	trace    []string
	full     []string
	// startRanAt is the event of the last run of a start as a start, before its row is the message of it.
	startRanAt map[int64]int
}

type sjtRecords struct {
	record.Store
	o *sjtOrders
}

func (s sjtRecords) KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, lease string, first record.FirstPublish, withholding *record.Withholding) (record.FirstPublish, error) {
	mode := s.o.keep
	s.o.keep = sjtKeeps
	if mode == sjtFailsBeforeTheWrite {
		s.o.kept++
		return record.FirstPublish{}, errors.New("the daemon ended before the text was written")
	}
	kept, err := s.Store.KeepFirstPublish(ctx, tx, id, lease, first, withholding)
	if err == nil && mode == sjtFailsAfterTheWrite {
		s.o.kept++
		return record.FirstPublish{}, errors.New("the daemon ended before the write of the text was committed")
	}
	return kept, err
}

type sjtOptions struct {
	worker  claim.Role
	child   bool
	typed   bool
	toggles bool
}

func sjtNew(t *testing.T, seed uint64, opt sjtOptions) *sjtOrders {
	t.Helper()
	at := phase.Implementing
	if opt.worker == claim.RoleReviewer {
		at = phase.Testing
	}
	members := []pathMember{{key: pathRoot, at: at}}
	if opt.child {
		members = append(members, pathMember{key: pathChild, parent: pathRoot, at: phase.Reviewing})
	}
	r := newNewsPathRig(t, 4, members...)
	o := &sjtOrders{newsPathRig: r, seed: seed, rnd: rand.New(rand.NewPCG(seed, 906)), texts: map[string]*sjtText{},
		half: map[int64]bool{}, startRanAt: map[int64]int{}, approved: 4, latest: 4, owedAt: map[sjtRecord]int{}, byRole: map[*sjtAgent]int{}, logs: &syncBuffer{},
		typed: opt.typed, toggles: opt.toggles, settings: map[claim.Role]bool{}, launched: map[sjtLaunch]bool{}, count: map[string]int{},
		prompted: map[string]int{}, seenOf: map[*fake.Conn]int{}}
	r.runner.log = slog.New(slog.NewTextHandler(o.logs, nil))
	r.runner.records = sjtRecords{Store: r.runner.records, o: o}
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	st := r.sup.deps.Store.(*store.Store)
	checks := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatchProject: "LEGION", gatedSteps: r.runner.gatedSteps, log: quietLogger()}
	for _, role := range []claim.Role{claim.RoleArchitect, opt.worker} {
		o.settings[role] = !opt.typed && (!opt.toggles || o.rnd.IntN(3) > 0)
	}
	r.sup.deps.TaskByCommand = o.taskByCommand
	r.sup.deps.StopRow, r.sup.deps.LiftStop = outboxStopRow(st), st.LiftClaimStop
	r.sup.deps.LookHolds, r.sup.deps.WaitTaskCurrent = checks.lookHolds, checks.waitTaskCurrent
	r.sup.deps.RetroWakeHolds, r.sup.deps.RetroAfterCloseHolds = checks.retroWakeHolds, checks.retroAfterCloseHolds
	r.runner.reportSender = o.send
	architect := &sjtAgent{name: "architect", role: claim.RoleArchitect, token: mustClaimToken(t, pathRoot, claim.RoleArchitect), told: []sjtRecord{{pathRoot, record.AudienceArchitect}}}
	worker := &sjtAgent{name: string(opt.worker), role: opt.worker, token: mustClaimToken(t, pathRoot, opt.worker), told: []sjtRecord{{pathRoot, record.AudienceHolder}}, entry: 1}
	worker.at = map[claim.Role]phase.Phase{claim.RoleImplementer: phase.Implementing, claim.RoleTester: phase.Testing, claim.RoleReviewer: phase.Reviewing}[opt.worker]
	if opt.child {
		r.told(pathChild, record.AudienceHolder, 4)
		r.complete(pathChild)
		if at := readIssue(t, r.pool, pathChild).Phase; at != phase.Accepting {
			t.Fatalf("UNKNOWN: the child stands in %s, want accepting", at)
		}
		architect.told = append(architect.told, sjtRecord{pathChild, record.AudienceHolder})
	}
	o.agents = []*sjtAgent{architect, worker}
	return o
}

func (o *sjtOrders) taskByCommand(c supervise.Claim) bool {
	o.setMu.Lock()
	defer o.setMu.Unlock()
	configured := o.settings[c.Role]
	ordered, known := o.launched[sjtLaunch{c.Token, c.Generation}]
	if !known {
		ordered = configured
	}
	return supervise.TaskByCommand(c, configured, ordered)
}

// sets is the setting of a role from the next boot on. A process that runs keeps the way that it was started with.
func (o *sjtOrders) sets(role claim.Role, byCommand bool) {
	o.setMu.Lock()
	defer o.setMu.Unlock()
	for _, a := range o.agents {
		if machine, found := o.sup.Machine(a.token); found {
			c := machine.Claim()
			run := sjtLaunch{a.token, c.Generation}
			if _, known := o.launched[run]; !known && c.Locator != nil {
				o.launched[run] = o.settings[a.role]
			}
		}
	}
	o.settings[role] = byCommand
}

func (o *sjtOrders) byCommandNow(a *sjtAgent) bool {
	if machine, found := o.sup.Machine(a.token); found {
		return machine.TakesTasksByCommand()
	}
	return o.taskByCommand(supervise.Claim{Token: a.token, Role: a.role})
}

func (o *sjtOrders) note(format string, args ...any) {
	o.order = append(o.order, fmt.Sprintf(format, args...))
}

func (o *sjtOrders) bad(format string, args ...any) {
	if !o.silent {
		o.wrong = append(o.wrong, fmt.Sprintf(format, args...)+fmt.Sprintf(" [after line %d]", len(o.order)))
	}
}

// mixed counts what an agent hears twice or late where one of the two texts is a typed task: that way is the one of the
// base, and the typed orders compare it.
func (o *sjtOrders) mixed(format string, args ...any) {
	if !o.toggles {
		o.bad(format, args...)
		return
	}
	said, _, _ := strings.Cut(format, ", by")
	o.count["with a typed task: "+said]++
	o.note("    [with a typed task] "+format, args...)
}

func (o *sjtOrders) report() {
	o.t.Helper()
	if len(o.wrong) == 0 {
		return
	}
	var said strings.Builder
	for _, x := range o.learned {
		fmt.Fprintf(&said, "\n  row %d key %s to the %s, typed=%t: written after line %d in opening %d, heard as number %d in %d sends, news %v, opened %d, closed %d: %.220q",
			x.row, x.key, x.agent.name, x.typed, x.event, x.opening, x.heard, x.sends, x.news, x.opened, x.closed, x.text)
	}
	logs := strings.Split(o.logs.String(), "\n")
	if len(logs) > 50 {
		logs = logs[len(logs)-50:]
	}
	o.t.Fatalf("SEED %d: %s\norder:\n  %s\ntexts:%s\nlog:\n%s", o.seed, strings.Join(o.wrong, "\n"), strings.Join(o.order, "\n  "), said.String(), strings.Join(logs, "\n"))
}

func (o *sjtOrders) gateOpen() (open bool) {
	o.t.Helper()
	o.inTx(func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(o.ctx, o.records, tx, o.runner.gatedSteps, pathRoot)
		open = record.TreeGate{Steps: facts.Steps, Rows: facts.Gates}.Open()
		return err
	})
	return open
}

func (o *sjtOrders) owedNow() record.TreeNews {
	o.t.Helper()
	var facts record.NewsFacts
	o.inTx(func(tx pgx.Tx) (err error) {
		facts, err = record.TreeNewsFacts(o.ctx, o.records, tx, o.runner.gatedSteps, pathRoot)
		return err
	})
	return record.OwedNews(facts)
}

var (
	sjtOpened    = regexp.MustCompile(`The design gate of LEGION-800 opened: a person approved version (\d+) `)
	sjtClosed    = regexp.MustCompile(`The design gate of LEGION-800 closed: version (\d+) `)
	sjtHolder    = regexp.MustCompile(`The approved design of LEGION-800 changed for (LEGION-\d+), which you hold in [a-z_]+:\n- The spec document \([^)]*\): version (\d+), `)
	sjtArchitect = regexp.MustCompile(`(?m)^- The spec document \([^)]*\): version (\d+), since version \d+, which you last took`)
	sjtWords     = regexp.MustCompile(`Own words (\d+)\.`)
)

func sjtNumber(text string) int {
	n, err := strconv.Atoi(text)
	if err != nil {
		return -1
	}
	return n
}

func sjtParse(row int64, key, text string, a *sjtAgent) *sjtText {
	x := &sjtText{row: row, key: key, text: text, agent: a, news: map[sjtRecord]int{}}
	for _, item := range sjtHolder.FindAllStringSubmatch(text, -1) {
		x.news[sjtRecord{item[1], record.AudienceHolder}] = sjtNumber(item[2])
	}
	if item := sjtArchitect.FindStringSubmatch(text); item != nil {
		x.news[sjtRecord{pathRoot, record.AudienceArchitect}] = sjtNumber(item[1])
	}
	if gate := sjtOpened.FindStringSubmatch(text); gate != nil {
		x.opened = sjtNumber(gate[1])
	}
	if gate := sjtClosed.FindStringSubmatch(text); gate != nil {
		x.closed = sjtNumber(gate[1])
	}
	return x
}

// learn notes a text at the moment of its write, and compares it with what stands and with what the agent was told before.
func (o *sjtOrders) learn(row int64, key, text, payload string, a *sjtAgent, typed bool, opening int) *sjtText {
	x := sjtParse(row, key, text, a)
	x.typed, x.event, x.opening = typed, len(o.order), opening
	for of, version := range x.news {
		if !slices.Contains(a.told, of) {
			o.bad("row %d tells the %s of version %d for %v, which it does not hold", row, a.name, version, of)
		}
	}
	if !typed {
		open := o.gateOpen()
		for of, version := range x.news {
			if version != o.approved {
				o.bad("row %d is written with version %d for %v while version %d is approved: %q", row, version, of, o.approved, text)
			}
		}
		if x.opened > 0 && (!open || x.opened != o.approved) || x.closed > 0 && open {
			o.bad("row %d is written with opened=%d closed=%d while the gate is open=%t at version %d: %q", row, x.opened, x.closed, open, o.approved, text)
		}
		if sjtHead {
			o.matches(x, payload)
		}
	}
	for _, before := range o.learned {
		if before.agent != a {
			continue
		}
		complain := o.bad
		if typed || before.typed {
			complain = o.mixed
		}
		for of, version := range x.news {
			if version <= before.news[of] {
				complain("the %s is told of version %d for %v by %s, after %s told version %d", a.name, version, of, key, before.key, before.news[of])
			}
		}
		if x.opened > 0 && before.opened > 0 && x.opening == before.opening && (len(a.told) == 1 || len(x.news) == 0) {
			complain("the %s is told twice that the gate opened for the time number %d, by %s and %s", a.name, x.opening, before.key, key)
		}
		for _, words := range sjtWords.FindAllString(text, -1) {
			if strings.Contains(before.text, words) {
				complain("the %s is told %q by %s and again by %s", a.name, words, before.key, key)
			}
		}
	}
	o.texts[key] = x
	o.learned = append(o.learned, x)
	return x
}

// matches compares what a stored text says with what is recorded beside it as told.
func (o *sjtOrders) matches(x *sjtText, payload string) {
	recorded := map[sjtRecord]int{}
	openings := 0
	if payload != "null" {
		var news record.DeliveryNews
		if err := json.Unmarshal([]byte(payload), &news); err != nil {
			o.bad("row %d is written with the news %q: %v", x.row, payload, err)
			return
		}
		for _, item := range news.Items {
			recorded[sjtRecord{item.Issue, item.Audience}] = item.To
		}
		openings = len(news.Openings)
	}
	if !maps.Equal(recorded, x.news) {
		o.bad("row %d says the news %v and records %v as told: %q", x.row, x.news, recorded, x.text)
	}
	if (openings > 0) != (x.opened > 0) {
		o.bad("row %d says that the gate opened: %t, and records %d openings as told: %q", x.row, x.opened > 0, openings, x.text)
	}
}

func (o *sjtOrders) stored() (found []sjtStored) {
	o.t.Helper()
	rows, err := o.pool.Query(o.ctx, `select id, coalesce(payload->'of'->>'agent', ''), coalesce((payload->'of'->>'news')::boolean, false),
		coalesce((payload->'of'->'request'->>'news')::boolean, false), first_publish is not null, coalesce(first_publish->>'message', ''),
		coalesce(first_publish->>'dedupe_key', ''), coalesce(first_publish->>'payload', '') from outbox where kind = 'agent_message' order by id`)
	if err != nil {
		o.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var row sjtStored
		var agent string
		if err := rows.Scan(&row.id, &agent, &row.news, &row.alone, &row.written, &row.message, &row.key, &row.payload); err != nil {
			o.t.Fatal(err)
		}
		row.agent = claim.Token(agent)
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		o.t.Fatal(err)
	}
	return found
}

func (o *sjtOrders) agentOf(token claim.Token) *sjtAgent {
	for _, a := range o.agents {
		if a.token == token {
			return a
		}
	}
	return nil
}

// scan notes each text that is written since the last look, and that no written text changed.
func (o *sjtOrders) scan() {
	o.t.Helper()
	for _, a := range o.agents {
		for _, conn := range a.conns {
			prompts := conn.Prompts()
			for _, prompt := range prompts[o.seenOf[conn]:] {
				o.prompted[prompt.DeliveryID] = o.openings
			}
			o.seenOf[conn] = len(prompts)
		}
	}
	written := map[claim.Token][]int64{}
	for _, row := range o.stored() {
		a := o.agentOf(row.agent)
		if a == nil || !row.written {
			continue
		}
		written[row.agent] = append(written[row.agent], row.id)
		x := o.texts[row.key]
		switch {
		case x != nil && x.text != row.message:
			o.bad("the text of row %d under %s was %q and is now %q", row.id, row.key, x.text, row.message)
		case x == nil && row.message != "":
			o.learn(row.id, row.key, row.message, row.payload, a, false, o.openings)
			o.count["texts written"]++
		case row.message == "" && row.payload != "null":
			o.bad("row %d is written with no text and records %s as told", row.id, row.payload)
		}
	}
	for agent, ids := range written {
		if len(ids) > 1 {
			o.bad("the messages %v of %s are written and wait at one time", ids, agent)
		}
	}
}

func (o *sjtOrders) send(_ context.Context, msg notify.Message) error {
	o.scan()
	mode := o.mode
	o.mode = sjtSends
	var to *sjtAgent
	for _, a := range o.agents {
		if machine, found := o.sup.Machine(a.token); found && machine.Published().Session == msg.Target {
			to = a
		}
	}
	if to == nil {
		o.bad("a message went to the session %q of no agent", msg.Target)
		return nil
	}
	x := o.texts[msg.IdempotencyKey]
	if x == nil {
		if sjtHead {
			o.bad("row %d sends a text that is not written: %q", o.running, msg.Text)
		}
		x = o.learn(o.running, msg.IdempotencyKey, msg.Text, "null", to, false, o.openings)
	}
	if x.text != msg.Text || x.agent != to {
		o.bad("under the key %s went %q to the %s and now goes %q to the %s", x.key, x.text, x.agent.name, msg.Text, to.name)
	}
	x.sends++
	if x.sends > 1 {
		o.count["texts sent again"]++
	}
	switch {
	case mode == sjtRefuses && x.heard == 0 && len(x.news) == 0 && x.opened == 0:
		o.note("    Envoy refuses the text of row %d for good", o.running)
		for _, own := range o.own {
			if own.agent == to && strings.Contains(msg.Text, own.words) {
				own.exempt = "L2: Envoy refused it for good"
			}
		}
		return notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge}
	case mode == sjtNoAnswer:
		o.count["sends that did not reach Envoy"]++
		o.note("    the text of row %d does not reach Envoy", o.running)
		return errors.New("envoy does not answer")
	}
	if x.heard == 0 {
		o.heard = append(o.heard, x)
		x.heard = len(o.heard)
		o.note("    the %s hears row %d: news %v, opened %d", to.name, o.running, x.news, x.opened)
	} else {
		o.note("    Envoy has the key of row %d already", o.running)
	}
	if mode == sjtAnswerLost {
		o.count["answers lost"]++
		o.note("    and its answer is lost")
		return errors.New("the answer of Envoy was lost")
	}
	return nil
}

func (o *sjtOrders) tokenOf(row pathRow) claim.Token {
	var role claim.Role
	var named claim.Token
	switch payload := row.payload.(type) {
	case record.AgentMessage:
		role, named = payload.Role, payload.Claim
	case record.SuperviseRequest:
		role, named = payload.Role, payload.Claim
	default:
		return ""
	}
	token, _, err := claim.ResolveSlot("legion", row.issue, role, named)
	if err != nil {
		o.t.Fatal(err)
	}
	return token
}

func (o *sjtOrders) queued() (rows []pathRow) {
	for _, row := range o.observe() {
		switch row.kind {
		case record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage:
			rows = append(rows, row)
		}
	}
	return rows
}

func (o *sjtOrders) named(row pathRow) string {
	switch payload := row.payload.(type) {
	case record.AgentMessage:
		return fmt.Sprintf("message %d to %s", row.id, o.tokenOf(row))
	case record.SuperviseRequest:
		return fmt.Sprintf("%s %d of %s (news alone %t, entry %d)", payload.Op, row.id, o.tokenOf(row), payload.News, payload.Entry)
	}
	return fmt.Sprintf("look %d", row.id)
}

func (o *sjtOrders) settled() {
	for _, a := range o.agents {
		if machine, found := o.sup.Machine(a.token); found {
			testwait.Returns(o.t, "the machine's decisions in flight to end", machine.Wait)
		}
	}
	holdWorkerLaunches(o.t, o.ctx, o.pool, nil)
}

func (o *sjtOrders) runID(id int64) {
	o.t.Helper()
	was := o.running
	o.running = id
	o.later(10 * time.Minute)
	o.startsNow(id)
	runLeased(o.t, o.runner, id)
	o.settled()
	o.scan()
	o.running = was
}

// begin runs a row and does not write its end.
func (o *sjtOrders) begin(id int64) sjtBegun {
	o.t.Helper()
	o.running = id
	o.later(10 * time.Minute)
	o.startsNow(id)
	row := claimedRow(o.t, o.runner, id)
	err := o.runner.execute(o.ctx, row)
	o.settled()
	o.scan()
	return sjtBegun{row, err}
}

// startsNow notes that a start runs, before its row becomes the message of that start. It reads the kind alone, because an
// older daemon's decoder refuses a message that names its start.
func (o *sjtOrders) startsNow(id int64) {
	var kind string
	if err := o.pool.QueryRow(o.ctx, `select kind from outbox where id = $1`, id).Scan(&kind); err == nil && kind == string(record.OutboxKindSupervise) {
		o.startRanAt[id] = len(o.order)
	}
}

func (o *sjtOrders) end(i int) {
	o.t.Helper()
	begun := o.begun[i]
	o.begun = slices.Delete(o.begun, i, i+1)
	o.running = begun.row.ID
	o.runner.settle(o.ctx, begun.row, begun.err)
	o.scan()
}

func (o *sjtOrders) claimOf(a *sjtAgent) (supervise.Claim, *supervise.Machine, bool) {
	machine, found := o.sup.Machine(a.token)
	if !found {
		return supervise.Claim{}, nil, false
	}
	return machine.Claim(), machine, true
}

func (o *sjtOrders) propose() {
	o.latest++
	o.note("version %d of the design is written: the gate closes", o.latest)
	o.dispatchEvent(intake.DispatchArtifactVersion, o.latest)
}

func (o *sjtOrders) approveLatest() {
	o.note("a person approves version %d: the gate opens", o.latest)
	before := map[int64]bool{}
	for _, row := range o.observe() {
		before[row.id] = true
	}
	o.dispatchEvent(intake.DispatchArtifactApproved, o.latest)
	if !o.gateOpen() {
		o.t.Fatalf("UNKNOWN: version %d is approved and the gate is closed", o.latest)
	}
	o.openings++
	o.approved = o.latest
	for _, row := range o.observe() {
		message, ok := row.payload.(record.RoleMessage)
		if !ok || before[row.id] || !strings.Contains(message.Body, "The design gate of LEGION-800 opened") {
			continue
		}
		for _, a := range o.agents {
			if message.Role == string(a.token) {
				o.byRole[a] = o.openings
				o.note("    the workflow tells the %s of it in the role message %d", a.name, row.id)
			}
		}
	}
	for _, a := range o.agents {
		for _, of := range a.told {
			if o.toldOf(of.issue, of.audience).OpeningOwed {
				o.owedAt[of] = o.openings
			}
		}
	}
}

func (o *sjtOrders) asksForChanges() {
	o.note("a person asks for changes of version %d: the gate closes", o.latest)
	o.dispatchEvent(intake.DispatchArtifactChangesRequested, o.latest)
}

func (o *sjtOrders) designEvent() {
	switch {
	case !o.gateOpen():
		if o.rnd.IntN(4) == 0 {
			o.propose()
			return
		}
		o.approveLatest()
	case o.rnd.IntN(3) == 0:
		o.asksForChanges()
		if o.rnd.IntN(3) > 0 {
			o.approveLatest()
		}
	default:
		o.propose()
		if o.rnd.IntN(3) > 0 {
			o.approveLatest()
		}
	}
}

func (o *sjtOrders) personStops(a *sjtAgent) {
	c, machine, found := o.claimOf(a)
	if !found {
		return
	}
	o.note("a person stops the %s, which is %s", a.name, c.State)
	for _, own := range o.own {
		if _, _, queued := rowUnder(o.t, o.pool, own.start); own.agent == a && o.half[own.start] && queued && own.exempt == "" {
			own.exempt = "L3: a stop between two runs of its start"
			o.note("    start %d ran once and its end is not written: L3 for %q", own.start, own.words)
			o.count["L3"]++
		}
	}
	if err := machine.Handle(o.ctx, supervise.RequestStop{Claim: a.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		o.note("    the stop is refused: %v", err)
	}
	o.settled()
}

func (o *sjtOrders) personRetries(a *sjtAgent) {
	c, machine, found := o.claimOf(a)
	if !found || !(c.StopHolds() && c.State == supervise.StateQueued || c.State == supervise.StateFailed) {
		return
	}
	o.note("a person starts the %s again, which is %s", a.name, c.State)
	o.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	if err := machine.Handle(o.ctx, supervise.RequestAskedRetry{Claim: a.token, By: supervise.AskedByOperator}); err != nil {
		o.note("    the start is refused: %v", err)
	}
	o.settled()
}

func (o *sjtOrders) connects(a *sjtAgent) {
	conn := fake.NewConn()
	o.conns.Register(a.token, conn)
	a.conns = append(a.conns, conn)
}

func (o *sjtOrders) answers(a *sjtAgent) bool {
	c, machine, found := o.claimOf(a)
	if !found || c.Locator == nil || c.State == supervise.StateQueued || c.State == supervise.StateFailed || supervise.SaidReady(c.State) {
		return false
	}
	o.note("the process of the %s answers, by command=%t", a.name, machine.TakesTasksByCommand())
	o.connects(a)
	session := "ses-" + a.name
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: a.token, Generation: c.Generation},
		supervise.RequestRegister{Claim: a.token, Generation: c.Generation, Session: session, SessionFile: "/tmp/" + session + ".jsonl",
			CapabilityHash: []byte("capability-of-" + session)},
		supervise.RequestReady{Claim: a.token, Generation: c.Generation, Session: session},
	} {
		if err := machine.Handle(o.ctx, ev); err != nil {
			o.t.Fatalf("UNKNOWN: seed %d: handle %T of %s: %v\n%s", o.seed, ev, a.token, err, strings.Join(o.order, "\n"))
		}
	}
	o.settled()
	if a.role == claim.RoleArchitect {
		applyFact(o.t, o.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", a.token, c.Generation),
			intake.ClaimReady{Issue: pathRoot, Role: a.role, Launch: c.Generation}, o.engine, o.admission)
	}
	return true
}

// untaken is the typed task that reached an agent's session and that no turn has taken yet.
func (o *sjtOrders) untaken(c supervise.Claim) bool {
	return c.Pending != nil && !c.Pending.DeliveredAt.IsZero() && c.Pending.ConfirmedAt.IsZero()
}

// turns begins the turn of an agent, which takes the typed task that its session has, or ends it.
func (o *sjtOrders) turns(a *sjtAgent) bool {
	c, machine, found := o.claimOf(a)
	if !found {
		return false
	}
	var err error
	switch c.State {
	case supervise.StateReady, supervise.StateIdle:
		if !o.untaken(c) {
			o.note("the %s begins a turn of its own", a.name)
			err = machine.Handle(o.ctx, supervise.StreamTurnStart{Claim: a.token})
			break
		}
		text, sent := "", false
		for _, conn := range a.conns {
			for _, prompt := range conn.Prompts() {
				if prompt.DeliveryID == c.Pending.ID {
					text, sent = prompt.Message, true
				}
			}
		}
		if !sent {
			o.t.Fatalf("UNKNOWN: seed %d: no session of the %s has the task %s\n%s", o.seed, a.name, c.Pending.ID, strings.Join(o.order, "\n"))
		}
		o.note("the %s begins the turn of its typed task %s", a.name, c.Pending.ID)
		err = machine.Handle(o.ctx, supervise.StreamTurnStart{Claim: a.token, DeliveryID: c.Pending.ID})
		if after := machine.Claim().Pending; err == nil && after != nil && after.ID == c.Pending.ID && !after.ConfirmedAt.IsZero() {
			x := o.learn(0, fmt.Sprintf("typed %s of launch %d", c.Pending.ID, c.Generation), text, "", a, true, o.prompted[c.Pending.ID])
			o.heard = append(o.heard, x)
			x.heard = len(o.heard)
			o.note("    and is typed: news %v, opened %d", x.news, x.opened)
			o.count["typed tasks taken"]++
		}
	case supervise.StateWorking:
		o.note("the %s ends its turn", a.name)
		pending := c.Pending
		err = machine.Handle(o.ctx, supervise.StreamTurnEnd{Claim: a.token})
		if err == nil && pending != nil && !pending.ConfirmedAt.IsZero() {
			err = machine.Handle(o.ctx, supervise.StreamPromptResult{Claim: a.token, DeliveryID: pending.ID, AgentInvoked: true})
		}
	default:
		return false
	}
	if err != nil {
		o.note("    refused: %v", err)
	}
	o.settled()
	return true
}

// results gives the result of a typed task whose turn went on over a restart of the daemon.
func (o *sjtOrders) results(a *sjtAgent) bool {
	c, machine, found := o.claimOf(a)
	if !found || c.State != supervise.StateReady && c.State != supervise.StateIdle || c.Pending == nil || c.Pending.ConfirmedAt.IsZero() {
		return false
	}
	o.note("the %s gives the result of its typed task %s", a.name, c.Pending.ID)
	if err := machine.Handle(o.ctx, supervise.StreamPromptResult{Claim: a.token, DeliveryID: c.Pending.ID, AgentInvoked: true}); err != nil {
		o.note("    refused: %v", err)
	}
	o.settled()
	after, _, _ := o.claimOf(a)
	return after.Pending == nil || after.Pending.ID != c.Pending.ID
}

func (o *sjtOrders) processEnds(a *sjtAgent, relaunchFails bool) {
	c, machine, found := o.claimOf(a)
	if !found || c.Locator == nil || !supervise.SaidReady(c.State) {
		return
	}
	o.note("the process of the %s ends, and its relaunch fails=%t", a.name, relaunchFails)
	if relaunchFails {
		o.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	}
	_ = machine.Handle(o.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}})
	o.settled()
	after, _, _ := o.claimOf(a)
	o.note("    it is %s", after.State)
	o.count["process "+string(after.State)]++
}

func (o *sjtOrders) restart() {
	o.note("the daemon starts anew, by command: %v; and looks at the owed news", o.settings)
	o.begun, o.mode, o.keep = nil, sjtSends, sjtKeeps
	o.runner.failFinish = nil
	o.restartDaemon()
	for _, a := range o.agents {
		c, machine, found := o.claimOf(a)
		if !found || c.Locator == nil {
			continue
		}
		o.connects(a)
		if supervise.SaidReady(c.State) {
			if err := machine.Handle(o.ctx, supervise.StreamHello{Claim: a.token, Generation: c.Generation}); err != nil {
				o.note("    hello of the %s: %v", a.name, err)
			}
		}
	}
	o.settled()
	o.sweepNews()
	o.count["restarts"]++
}

func (o *sjtOrders) architectStarts() {
	a := o.agents[0]
	a.entry++
	n := len(o.own) + 1
	words := fmt.Sprintf("Own words %d.", n)
	a.task = words
	o.architectRow(a.entry, words)
	id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: a.role,
		Generation: 1, Entry: a.entry, Task: words}, time.Now()))
	o.own = append(o.own, &sjtOwn{agent: a, words: words, n: n, start: id})
	o.note("start %d of the architect at entry %d is queued with %q", id, a.entry, words)
}

// workerEnters begins the next entry of the worker's step.
func (o *sjtOrders) workerEnters(entry int64) {
	a := o.agents[1]
	a.entry = entry
	a.task = fmt.Sprintf("Work on %s, entry %d.", pathRoot, entry)
	o.inTx(func(tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(o.ctx, tx, o.records, pathRoot, a.role, record.RunEntry{Entry: a.entry, Task: a.task}, time.Time{})
		return err
	})
	id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: a.role,
		Generation: 1, Phase: a.at, Entry: a.entry, Task: a.task}, time.Now()))
	o.note("start %d of the %s at entry %d is queued", id, a.name, a.entry)
}

// ownersRetro leaves the message of a start of the architect's own retro, whose phase is over: it says the news alone.
func (o *sjtOrders) ownersRetro() int64 {
	o.t.Helper()
	a := o.agents[0]
	request := fmt.Sprintf(`{"op":"start","tree":%q,"role":"implementer","claim":%q,"generation":1,"phase":"retro","entry":1,"task":"Write the retro."}`, pathRoot, a.token)
	payload := fmt.Sprintf(`{"role":"implementer","claim":%q,"session":"","start":true,"text":"","of":{"agent":%q,"news":true,"request":%s}}`, a.token, a.token, request)
	now := time.Now().UTC()
	id := enqueueID(o.t, o.pool, o.records, record.OutboxRow{Kind: record.OutboxKindAgentMessage, Issue: pathRoot, Payload: json.RawMessage(payload), NextAt: now, CreatedAt: now})
	o.note("the message %d of a start of the architect's own retro waits", id)
	return id
}

func (o *sjtOrders) breaksTheNextEnd() {
	fails, moves := o.rnd.IntN(2) == 0, o.rnd.IntN(2) == 0
	if !fails && !moves {
		fails = true
	}
	stops := moves && o.rnd.IntN(3) == 0
	target := o.agents[o.rnd.IntN(2)]
	o.note("the next end of a row fails=%t, with a design event before it=%t, a stop before it=%t", fails, moves, stops)
	o.runner.failFinish = func(row record.OutboxRow) error {
		switch row.Kind {
		case record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage:
		default:
			return nil
		}
		o.runner.failFinish = nil
		o.scan()
		o.count["ends broken"]++
		o.note("    the end of row %d is reached", row.ID)
		if fails && row.Kind == record.OutboxKindSupervise {
			o.half[row.ID] = true
		}
		if moves {
			o.designEvent()
			for _, look := range o.queued() {
				if look.kind == record.OutboxKindDesignChanges && look.id != row.ID && row.Kind != record.OutboxKindSupervise {
					o.note("    look %d runs before that end", look.id)
					o.runID(look.id)
				}
			}
		}
		if stops {
			o.personStops(target)
		}
		if fails {
			return errors.New("the daemon ended before the end was written")
		}
		return nil
	}
}

// dies runs one row up to a chosen point, and no executor ends it.
func (o *sjtOrders) dies() {
	rows := o.queued()
	if len(rows) == 0 {
		return
	}
	messages := slices.DeleteFunc(slices.Clone(rows), func(row pathRow) bool { return row.kind != record.OutboxKindAgentMessage })
	if len(messages) > 0 && o.rnd.IntN(4) > 0 {
		rows = messages
	}
	row := rows[o.rnd.IntN(len(rows))]
	if !o.diesAt(row, o.rnd.IntN(len(sjtPoints))) {
		o.note("    that point was not reached")
	}
	if o.rnd.IntN(4) > 0 {
		o.restart()
	}
}

var sjtPoints = []string{"before the write of the text", "after that write and before its commit", "after the write and before the send",
	"after the send and before the end", "after the send, whose answer is lost"}

// diesAt runs a row up to a point, writes no end of it, and reports whether the point was reached.
func (o *sjtOrders) diesAt(row pathRow, point int) (reached bool) {
	o.t.Helper()
	kept, sends := o.kept, o.sends()
	o.note("the executor of %s ends %s", o.named(row), sjtPoints[point])
	switch point {
	case 0:
		o.keep = sjtFailsBeforeTheWrite
	case 1:
		o.keep = sjtFailsAfterTheWrite
	case 2:
		o.mode = sjtNoAnswer
	case 4:
		o.mode = sjtAnswerLost
	}
	o.begin(row.id)
	o.keep, o.mode = sjtKeeps, sjtSends
	if row.kind == record.OutboxKindSupervise {
		o.half[row.id] = true
	}
	if reached = point < 2 && o.kept > kept || point >= 2 && o.sends() > sends; reached {
		o.count["ended "+sjtPoints[point]]++
	}
	return reached
}

func (o *sjtOrders) sends() (n int) {
	for _, x := range o.learned {
		n += x.sends
	}
	return n
}

func (o *sjtOrders) wasStopped(a *sjtAgent) bool {
	c, _, found := o.claimOf(a)
	return found && c.StopHolds() && c.State == supervise.StateQueued
}

// owesEntry is workflow.OwedEntry: a stop ended the start of the newest entry unrun, and the daemon owes that start again.
func (o *sjtOrders) owesEntry(a *sjtAgent, c supervise.Claim) bool {
	return c.GivenEntryOf(a.role) < a.entry
}

func (o *sjtOrders) owedStartsComeAgain() (queued bool) {
	o.t.Helper()
	for _, a := range o.agents {
		c, _, found := o.claimOf(a)
		waits := slices.ContainsFunc(o.queued(), func(row pathRow) bool {
			request, start := row.payload.(record.SuperviseRequest)
			return start && request.Op == "start" && request.Entry >= a.entry && o.tokenOf(row) == a.token
		})
		if !found || c.StopHolds() || !o.owesEntry(a, c) || waits {
			continue
		}
		request := record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: a.role, Generation: 1, Entry: a.entry, Task: a.task}
		if a.role != claim.RoleArchitect {
			request.Phase = a.at
		}
		id := enqueueID(o.t, o.pool, o.records, mustOutboxRow(o.t, pathRoot, request, time.Now()))
		o.note("start %d of the %s at entry %d is queued again, because it was never given", id, a.name, a.entry)
		queued = true
	}
	return queued
}

// check is what has to hold after each event.
func (o *sjtOrders) check(stopped map[*sjtAgent]bool, mayStart bool) {
	o.t.Helper()
	rows, messages, owed, open := o.queued(), o.stored(), o.owedNow(), o.gateOpen()
	looks := slices.ContainsFunc(rows, func(row pathRow) bool { return row.kind == record.OutboxKindDesignChanges })
	for _, a := range o.agents {
		c, _, found := o.claimOf(a)
		if stopped[a] && !mayStart && found && (!c.StopHolds() || c.State != supervise.StateQueued) {
			o.bad("the %s that a person stopped is %s, and its stop holds=%t", a.name, c.State, c.StopHolds())
		}
		for _, of := range a.told {
			told := o.toldOf(of.issue, of.audience)
			took, _ := told.Took(record.DesignStepSpec)
			least, want, opening := 4, 4, o.byRole[a] == o.openings
			for _, x := range o.learned {
				if x.agent == a {
					want = max(want, x.news[of])
					if !x.typed {
						least = max(least, x.news[of])
					}
					opening = opening || x.opened > 0 && x.opening == o.openings
				}
			}
			if !o.toggles {
				least = want
			}
			if took < least || took > want {
				o.bad("the %s counts as told of version %d for %v, and its texts told version %d", a.name, took, of, want)
			}
			if open && o.openings > 0 && o.owedAt[of] == o.openings && !told.OpeningOwed && !opening {
				o.bad("the %s counts as told of the opening number %d for %v, and no text told it", a.name, o.openings, of)
			}
		}
		if !sjtHead || !o.byCommandNow(a) {
			continue
		}
		news, alone := 0, 0
		for _, row := range messages {
			if row.agent == a.token && !row.written && row.news {
				news++
				if row.alone {
					alone++
				}
			}
		}
		o.count[fmt.Sprintf("events with %d unwritten messages with news for one agent", news)]++
		if alone > 1 {
			o.count["events with two unwritten messages of news alone for one agent"]++
		}
		if alone > 2 {
			o.bad("%d messages of news alone wait unwritten for the %s", alone, a.name)
		}
		starts := slices.ContainsFunc(rows, func(row pathRow) bool {
			request, start := row.payload.(record.SuperviseRequest)
			return start && request.Op == "start" && o.tokenOf(row) == a.token && startCarriesNews(request)
		})
		owes := owed.ArchitectOwed()
		if a.role != claim.RoleArchitect {
			_, owes = owed.Member(pathRoot)
		} else if len(a.told) > 1 && !owes {
			_, owes = owed.Member(pathChild)
		}
		if owes && found && !looks && news == 0 && !starts && !o.owesEntry(a, c) && o.toggles {
			o.count["events with owed news and no row after a change of the setting"]++
		} else if owes && found && !looks && news == 0 && !starts && !o.owesEntry(a, c) {
			o.bad("the %s, which is %s, is owed news, and no row will tell it", a.name, c.State)
		}
	}
	if len(rows) > 16 {
		o.bad("%d rows wait", len(rows))
	}
}

func (o *sjtOrders) event(act func() (mayStart bool)) {
	o.t.Helper()
	stopped := map[*sjtAgent]bool{}
	for _, a := range o.agents {
		stopped[a] = o.wasStopped(a) && (!o.toggles || o.byCommandNow(a))
	}
	mayStart := act()
	o.scan()
	if o.tracing {
		o.traces()
	}
	if o.silent {
		return
	}
	o.check(stopped, mayStart)
}

func (o *sjtOrders) runOne(row pathRow) (mayStart bool) {
	request, start := row.payload.(record.SuperviseRequest)
	o.note("runs %s", o.named(row))
	o.runID(row.id)
	return start && !request.News
}

// step is one event; the numbers are the weights of the events.
func (o *sjtOrders) step() {
	o.t.Helper()
	a := o.agents[o.rnd.IntN(2)]
	o.event(func() bool {
		switch pick := o.rnd.IntN(112); {
		case pick < 40:
			rows := o.queued()
			if len(rows) == 0 {
				o.designEvent()
				return false
			}
			return o.runOne(rows[o.rnd.IntN(len(rows))])
		case pick < 52:
			o.designEvent()
		case pick < 60:
			o.answers(a)
			return true
		case pick < 65:
			o.personStops(a)
		case pick < 71:
			o.personRetries(a)
			return true
		case pick < 75:
			o.mode = sjtAnswerLost
			o.note("the next answer of Envoy will be lost")
		case pick < 78:
			o.mode = sjtNoAnswer
			o.note("the next text will not reach Envoy")
		case pick < 79:
			o.mode = sjtRefuses
			o.note("Envoy refuses the next text for good where it has no news")
		case pick < 84:
			o.breaksTheNextEnd()
		case pick < 91:
			o.dies()
			return true
		case pick < 94:
			rows := o.queued()
			if len(rows) == 0 || len(o.begun) > 2 {
				return false
			}
			row := rows[o.rnd.IntN(len(rows))]
			if row.kind == record.OutboxKindSupervise {
				return o.runOne(row)
			}
			o.note("begins %s and does not end it yet", o.named(row))
			o.begun = append(o.begun, o.begin(row.id))
		case pick < 97:
			if len(o.begun) == 0 {
				return false
			}
			i := o.rnd.IntN(len(o.begun))
			o.note("ends row %d, which it began before", o.begun[i].row.ID)
			o.end(i)
		case pick < 99:
			if o.toggles && o.rnd.IntN(2) == 0 {
				o.sets(a.role, !o.settings[a.role])
				o.count["settings changed"]++
			}
			o.restart()
		case pick < 101:
			o.architectStarts()
		case pick < 102:
			o.workerEnters(o.agents[1].entry + 1)
		case pick < 103:
			if sjtHead && !o.typed && o.byCommandNow(o.agents[0]) && len(o.agents[0].told) == 1 && !slices.ContainsFunc(o.stored(), func(row sjtStored) bool { return row.agent == o.agents[0].token }) {
				o.ownersRetro()
			}
		case pick < 107:
			o.processEnds(a, o.rnd.IntN(2) == 0)
		case pick < 109:
			if o.toggles {
				o.sets(a.role, !o.settings[a.role])
				o.count["settings changed"]++
				o.restart()
				return false
			}
			o.turns(a)
		default:
			o.turns(a)
		}
		return false
	})
}

// drain lets everything come to rest: nothing fails any more, and each agent runs and answers.
func (o *sjtOrders) drain() {
	o.t.Helper()
	o.note("-- everything comes to rest")
	o.runner.failFinish, o.mode, o.keep = nil, sjtSends, sjtKeeps
	for len(o.begun) > 0 {
		o.note("ends row %d, which it began before", o.begun[0].row.ID)
		o.end(0)
	}
	if !o.gateOpen() {
		o.approveLatest()
	}
	o.rests()
	if o.toggles {
		o.note("the next boot looks at the owed news")
		o.sweepNews()
		o.rests()
	}
}

func (o *sjtOrders) rests() {
	o.t.Helper()
	for range 40 {
		moved := false
		for _, a := range o.agents {
			if c, _, found := o.claimOf(a); found && (c.StopHolds() || c.State == supervise.StateFailed) {
				o.event(func() bool { o.personRetries(a); return true })
				moved = true
			}
			if c, _, found := o.claimOf(a); found && c.Locator == nil && c.State != supervise.StateQueued && c.State != supervise.StateFailed {
				o.note("the %s is %s and has no process", a.name, c.State)
				o.event(func() bool { o.personStops(a); o.personRetries(a); return true })
				moved = true
			}
			o.event(func() bool { moved = o.answers(a) || moved; return true })
			for range 4 {
				c, _, found := o.claimOf(a)
				if !found || !o.untaken(c) && c.State != supervise.StateWorking {
					break
				}
				o.event(func() bool { moved = o.turns(a) || moved; return true })
			}
		}
		for _, a := range o.agents {
			o.event(func() bool { moved = o.results(a) || moved; return true })
		}
		o.event(func() bool { moved = o.owedStartsComeAgain() || moved; return true })
		for _, row := range o.queued() {
			if _, _, held := rowUnder(o.t, o.pool, row.id); held {
				o.event(func() bool { return o.runOne(row) })
				moved = true
			}
		}
		if !moved {
			return
		}
	}
	var left []string
	for _, row := range o.queued() {
		stored, why, _ := rowUnder(o.t, o.pool, row.id)
		left = append(left, fmt.Sprintf("%s (%s, %s)", o.named(row), stored.Kind, why))
	}
	o.bad("after 40 rounds with everything running, these rows are left: %v", left)
}

func (o *sjtOrders) atRest() {
	o.t.Helper()
	for _, a := range o.agents {
		var said []*sjtText
		for _, x := range o.heard {
			if x.agent == a {
				said = append(said, x)
			}
		}
		for _, of := range a.told {
			told := o.toldOf(of.issue, of.audience)
			if took, _ := told.Took(record.DesignStepSpec); took != o.approved || told.OpeningOwed {
				o.bad("at rest the %s was told of version %d for %v and is owed an opening=%t; version %d is approved", a.name, took, of, told.OpeningOwed, o.approved)
			}
			if o.approved > 4 && !slices.ContainsFunc(said, func(x *sjtText) bool { return x.news[of] == o.approved }) {
				o.bad("the %s never heard of version %d for %v", a.name, o.approved, of)
			}
			last, before := 0, &sjtText{}
			for _, x := range said {
				if version := x.news[of]; version > 0 {
					complain := o.bad
					if x.typed || before.typed {
						complain = o.mixed
					}
					before = x
					if version <= last {
						complain("the %s hears version %d for %v in %s after version %d", a.name, version, of, x.key, last)
					}
					last = version
				}
			}
		}
		if o.openings > 0 && o.byRole[a] != o.openings && !slices.ContainsFunc(said, func(x *sjtText) bool { return x.opened > 0 && x.opening == o.openings }) {
			o.bad("the %s heard %d texts, and none says that the gate opened for the last time, number %d", a.name, len(said), o.openings)
		}
		opening, words, typed := 0, 0, false
		for _, x := range said {
			complain := o.bad
			if typed = typed || x.typed; typed {
				complain = o.mixed
			}
			if x.opened > 0 && x.opening < opening {
				complain("the %s hears of the opening %d in %s after the opening %d", a.name, x.opening, x.key, opening)
			}
			if x.opened > 0 {
				opening = x.opening
			}
			for _, own := range sjtWords.FindAllStringSubmatch(x.text, -1) {
				if n := sjtNumber(own[1]); n < words && !typed && o.startRanAt[o.own[n-1].start] > o.startRanAt[o.own[words-1].start] {
					o.count["own words of a start that ran after a newer start"]++
				} else if n < words {
					complain("the %s hears its own words %d in %s after its own words %d", a.name, n, x.key, words)
				} else {
					words = n
				}
			}
		}
	}
	for _, x := range o.learned {
		if x.heard == 0 && (len(x.news) > 0 || x.opened > 0) {
			o.bad("the text of row %d with the news %v counts as told and never reached the %s", x.row, x.news, x.agent.name)
		}
	}
	if n := len(o.own); n > 0 {
		last := o.own[n-1]
		if last.exempt == "" && !slices.ContainsFunc(o.heard, func(x *sjtText) bool { return x.agent == last.agent && strings.Contains(x.text, last.words) }) {
			o.bad("the %s never heard %q of its last start", last.agent.name, last.words)
		}
	}
}

// begins brings both agents up with their first starts.
func (o *sjtOrders) begins() {
	o.t.Helper()
	o.architectStarts()
	if o.agents[1].role == claim.RoleImplementer {
		o.workerEnters(1)
	} else {
		o.complete(pathRoot)
	}
	for range 14 {
		moved := false
		for _, a := range o.agents {
			moved = o.answers(a) || moved
			for range 4 {
				c, _, found := o.claimOf(a)
				if !found || !o.untaken(c) && c.State != supervise.StateWorking {
					break
				}
				moved = o.turns(a) || moved
			}
		}
		for _, row := range o.queued() {
			o.runID(row.id)
			moved = true
		}
		if !moved {
			break
		}
	}
	for _, a := range o.agents {
		if c, _, found := o.claimOf(a); !found || !supervise.SaidReady(c.State) {
			o.t.Fatalf("UNKNOWN: before the random events the %s is found=%t, %s; want it ready\n%s\n%s", a.name, found, c.State, strings.Join(o.order, "\n"), o.logs.String())
		}
	}
	if len(o.queued()) != 0 || len(o.wrong) != 0 {
		o.t.Fatalf("UNKNOWN: before the random events %v wait and %v is wrong\n%s\n%s", o.queued(), o.wrong, strings.Join(o.order, "\n"), o.logs.String())
	}
	if !slices.ContainsFunc(o.heard, func(x *sjtText) bool { return strings.Contains(x.text, "Own words 1.") }) {
		o.t.Fatalf("UNKNOWN: before the random events the architect heard %d texts and not its own words\n%s\n%s", len(o.heard), strings.Join(o.order, "\n"), o.logs.String())
	}
	o.note("-- both agents run and have heard their starts")
}

// sjtTotals adds up what the seeds of one test really did.
type sjtTotals struct {
	mu    sync.Mutex
	count map[string]int
}

func (s *sjtTotals) add(o *sjtOrders) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count == nil {
		s.count = map[string]int{}
	}
	s.count["seeds that ran to their end"]++
	s.count["texts heard"] += len(o.heard)
	for _, x := range o.heard {
		if len(x.news) > 0 || x.opened > 0 {
			s.count["texts heard with news"]++
		}
	}
	s.count["versions approved"] += o.approved - 4
	s.count["openings"] += o.openings
	for what, n := range o.count {
		s.count[what] += n
	}
}

func (s *sjtTotals) print(t *testing.T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count["seeds that ran to their end"] == 0 {
		t.Error("UNKNOWN: no seed ran to its end")
	}
	for _, what := range slices.Sorted(maps.Keys(s.count)) {
		t.Logf("TOTAL %s: %s = %d", t.Name(), what, s.count[what])
	}
}

func sjtSeeds(t *testing.T, fallback int) (first, n int) {
	t.Helper()
	first, n = 1, fallback
	for name, to := range map[string]*int{"SJT_FIRST": &first, "SJT_SEEDS": &n} {
		if asked := os.Getenv(name); asked != "" {
			value, err := strconv.Atoi(asked)
			if err != nil {
				t.Fatal(err)
			}
			*to = value
		}
	}
	return first, n
}

var sjtWorkers = []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}

func sjtRandom(t *testing.T, base uint64, seeds, events int, options func(seed uint64) sjtOptions) {
	totals := &sjtTotals{}
	t.Cleanup(func() { totals.print(t) })
	first, n := sjtSeeds(t, seeds)
	for i := range n {
		seed := base + uint64(first+i)
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			t.Parallel()
			o := sjtNew(t, seed, options(seed))
			o.begins()
			for range events {
				o.step()
				o.report()
			}
			o.drain()
			o.report()
			o.atRest()
			o.report()
			if len(o.heard) < 2 {
				t.Fatalf("UNKNOWN: seed %d heard %d texts", seed, len(o.heard))
			}
			totals.add(o)
		})
	}
}

// TestSJTOrdersByCommand is the random orders of point 1: both agents get their tasks by command.
func TestSJTOrdersByCommand(t *testing.T) {
	t.Parallel()
	sjtRandom(t, 0, 400, 70, func(seed uint64) sjtOptions {
		return sjtOptions{worker: sjtWorkers[seed%3], child: seed%4 == 0}
	})
}

// TestSJTOrdersWithTheSettingChanging is the random orders of point 4: a role leaves or enters the setting at a restart.
func TestSJTOrdersWithTheSettingChanging(t *testing.T) {
	t.Parallel()
	sjtRandom(t, 200000, 200, 70, func(seed uint64) sjtOptions {
		return sjtOptions{worker: sjtWorkers[seed%3], child: seed%4 == 0, toggles: true}
	})
}

var (
	sjtTimes = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:\d\d)?)?`)
	sjtNames = regexp.MustCompile(`\b[A-Z2-7]{26}\b`)
	sjtUUIDs = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

// traces notes all that the store and the agents hold, and each typed task, without times and random names.
func (o *sjtOrders) traces() {
	o.t.Helper()
	var said strings.Builder
	list := func(query string) {
		rows, err := o.pool.Query(o.ctx, query)
		if err != nil {
			o.t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			o.t.Fatal(err)
		}
		for _, line := range lines {
			fmt.Fprintln(&said, line)
		}
	}
	list(`select 'row ' || id || ' ' || kind || ' ' || issue || ' tries ' || attempts || ' ' || payload::text || ' ' || coalesce(first_publish::text, '') from outbox order by id`)
	list(`select 'told ' || issue || ' ' || audience || ' ' || agent || ' ' || versions::text || ' ' || opening_owed from design_news_told order by issue, audience, agent`)
	for _, a := range o.agents {
		c, _, found := o.claimOf(a)
		fmt.Fprintf(&said, "%s found=%t %s stop=%t entry %d", a.name, found, c.State, c.StopHolds(), c.GivenEntryOf(a.role))
		if p := c.Pending; p != nil {
			fmt.Fprintf(&said, " holds %s sent=%t taken=%t %q %s", p.ID, !p.DeliveredAt.IsZero(), !p.ConfirmedAt.IsZero(), p.Task, p.News)
		}
		fmt.Fprintln(&said)
		for i, conn := range a.conns {
			for _, prompt := range conn.Prompts() {
				fmt.Fprintf(&said, "typed in session %d of the %s: %s %q\n", i, a.name, prompt.DeliveryID, prompt.Message)
			}
		}
	}
	text := sjtNames.ReplaceAllString(sjtUUIDs.ReplaceAllString(sjtTimes.ReplaceAllString(said.String(), "TIME"), "UUID"), "NAME")
	sum := sha256.Sum256([]byte(text))
	o.trace = append(o.trace, hex.EncodeToString(sum[:4]))
	o.full = append(o.full, text)
}

func sjtTyped(t *testing.T, seed uint64, events int) *sjtOrders {
	o := sjtNew(t, seed, sjtOptions{worker: sjtWorkers[seed%3], child: seed%4 == 0, typed: true})
	o.silent, o.tracing = true, true
	o.begins()
	for range events {
		o.step()
	}
	o.drain()
	return o
}

// TestSJTTypedOrders is point 5: agents that get typed messages. Each seed runs twice and prints a trace, which has to be
// the same on the base and on the head.
func TestSJTTypedOrders(t *testing.T) {
	t.Parallel()
	first, n := sjtSeeds(t, 120)
	totals := &sjtTotals{}
	t.Cleanup(func() { totals.print(t) })
	for i := range n {
		seed := 500000 + uint64(first+i)
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			t.Parallel()
			o := sjtTyped(t, seed, 50)
			taken := o.count["typed tasks taken"]
			if taken < 2 || len(o.trace) < 50 {
				t.Fatalf("UNKNOWN: seed %d took %d typed tasks in %d events", seed, taken, len(o.trace))
			}
			t.Logf("TRACE seed=%d events=%d taken=%d hashes=%s", seed, len(o.trace), taken, strings.Join(o.trace, ""))
			if i%10 == 0 {
				again := sjtTyped(t, seed, 50)
				for e := range min(len(o.full), len(again.full)) {
					if o.full[e] != again.full[e] {
						t.Fatalf("UNKNOWN: seed %d differs from itself at event %d:\n%s\n---- and\n%s", seed, e, o.full[e], again.full[e])
					}
				}
				if len(o.full) != len(again.full) {
					t.Fatalf("UNKNOWN: seed %d has %d events and then %d", seed, len(o.full), len(again.full))
				}
			}
			if want := os.Getenv("SJT_FULL"); want == strconv.FormatUint(seed, 10) {
				for e, text := range o.full {
					t.Logf("FULL %d\n%s", e, text)
				}
			}
			totals.add(o)
		})
	}
}
