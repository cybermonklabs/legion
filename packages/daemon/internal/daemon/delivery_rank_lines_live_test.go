//go:build e2e

// The delivery-rank proof's reading of the three lines the daemon writes for the rank state of its
// project: admit.RankStartLine at each start, admit.RankUnreadLine at each write of the state
// unread and for each answer it sets aside, and admit.RankTakenLine for each decision it takes. It
// holds the step c-decision-lines (rankDecisionLines), which boots, takes decisions, holds and
// refuses reads, closes a decision and restarts the daemon, and the check TestDeliveryRankLive runs
// after every step (checkRankLines) over every project and proxy the step made. Each project's
// daemon writes its log as JSON into its rig's buffer (personHandoverRig.boot), which is read back
// with each number as written. Every expected value comes from the store (the boots it records,
// the rank state it holds, and the history of every write of that state that a trigger the proof
// installs keeps), from the proxy's record of each rank exchange (the ask the daemon sent,
// Dispatch's answer, and the moments the request reached the proxy and its answer left it), from
// the line the daemon writes as it starts to serve, or from the moments the proof drove and read
// at, and never from the line under test, but for its askId and its own moment, which are bounded
// rather than named.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// daemonStartedLine is the line the daemon writes once at each start, as it begins to serve, after
// its boot's listing committed: its boot is the id of the boot's daemon_boot row.
const daemonStartedLine = "legion daemon started"

// rankWritesDDL keeps a history of every write of admission_rank in a daemon's database: one row
// for each insert or update, in the order the writes were made. Each write is made under the fact
// lock, so that is also the order they commit in. Each statement runs alone, and each can run
// again.
var rankWritesDDL = []string{
	`create table if not exists rank_proof_writes (id bigserial primary key, project text not null, decision jsonb, unread jsonb)`,
	`create or replace function rank_proof_write() returns trigger language plpgsql as $$
begin
	insert into rank_proof_writes (project, decision, unread) values (new.project, new.decision, new.unread);
	return null;
end
$$`,
	`drop trigger if exists rank_proof_write on admission_rank`,
	`create trigger rank_proof_write after insert or update on admission_rank for each row execute function rank_proof_write()`,
}

// rankLineRegistry is what one step of TestDeliveryRankLive made that writes or carries the
// delivery-rank lines: each project (rankBoardRig.project), whose daemon's log and store the check
// reads, and each proxy (newRankProxy), whose exchanges it reads. started is the moment the step
// began, before any rank request of it.
type rankLineRegistry struct {
	started  time.Time
	mu       sync.Mutex
	projects []*rankProject
	proxies  []*rankProxy
}

// rankLineRegistries is the registry of each running step by the step's test, for newRankProxy,
// which is handed the step's test and not its proof.
var rankLineRegistries sync.Map

// newRankLineRegistry is an empty registry for the step t runs, which rankLinesOf finds by t until
// the step ends.
func newRankLineRegistry(t *testing.T) *rankLineRegistry {
	g := &rankLineRegistry{started: time.Now()}
	rankLineRegistries.Store(t, g)
	t.Cleanup(func() { rankLineRegistries.Delete(t) })
	return g
}

// rankLinesOf is the registry of the step t runs, nil for a test that is no step of
// TestDeliveryRankLive.
func rankLinesOf(t *testing.T) *rankLineRegistry {
	found, _ := rankLineRegistries.Load(t)
	g, _ := found.(*rankLineRegistry)
	return g
}

// addProxy registers proxy, as newRankProxy made it.
func (g *rankLineRegistry) addProxy(proxy *rankProxy) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.proxies = append(g.proxies, proxy)
}

// addProject registers r, as rankBoardRig.project made it, and has each boot of its daemon by this
// build keep the history of its rank state's writes (keepRankWrites) before the daemon starts. The
// archived base daemon (startBase) starts outside the rig and keeps none.
func (g *rankLineRegistry) addProject(r *rankProject) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.projects = append(g.projects, r)
	r.tune = func(*overrides) { r.keepRankWrites() }
}

// registered is each project and each proxy registered so far.
func (g *rankLineRegistry) registered() ([]*rankProject, []*rankProxy) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.projects), slices.Clone(g.proxies)
}

// keepRankWrites brings the project's database to this build's schema, as the boot that follows
// would, and installs the history of its rank state's writes (rankWritesDDL) before that boot
// writes the state.
func (r *rankProject) keepRankWrites() {
	t := r.t
	t.Helper()
	st, err := store.Open(t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon store of %s: %v", r.cfg.Project, err)
	}
	defer st.Close()
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the daemon store of %s before its boot: %v", r.cfg.Project, err)
	}
	for _, statement := range rankWritesDDL {
		if _, err := r.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("keep the history of the rank state's writes of %s: %v", r.cfg.Project, err)
		}
	}
}

// rankRead is one project's delivery-rank lines and what the check holds them to, read in this
// order: the proxy's exchanges, the store, then the log. A write's line follows its commit and an
// answer's line follows the answer, so each write and each answer read before the log has its
// line in the log, but for one whose line the reads met unwritten, which a later read finds.
type rankRead struct {
	project string
	// asked is each rank request of the project's daemon through its proxy, oldest first, and
	// proxied says whether the daemon reads Dispatch through one.
	asked   []rankAsked
	proxied bool
	// kept says whether the store keeps the history of the rank state's writes (keepRankWrites);
	// boots is each boot of the project's daemon the store records (daemon_boot), oldest first;
	// writes is the history of the rank state's writes, oldest first; and state is the rank state
	// the store holds.
	kept   bool
	boots  []int64
	writes []record.RankState
	state  record.RankState
	// lines is each line of the daemon's log for the project that RankStartLine, RankUnreadLine,
	// RankTakenLine or daemonStartedLine writes, in the order written.
	lines []decisionLine
}

// readRank reads r's lines and what the check holds them to (rankRead), through proxy where r's
// daemon reads Dispatch through one.
func (r *rankProject) readRank(proxy *rankProxy) rankRead {
	t := r.t
	t.Helper()
	read := rankRead{project: r.cfg.Project, proxied: proxy != nil}
	if proxy != nil {
		read.asked = proxy.asks(read.project)
	}
	stored, err := store.ReadOnly(t.Context(), r.pool, "read the boots and the rank state's writes of "+read.project, func(ctx context.Context, tx pgx.Tx) (rankRead, error) {
		got := read
		var booted, ranked bool
		if err := tx.QueryRow(ctx, `select to_regclass('daemon_boot') is not null, to_regclass('admission_rank') is not null,
			to_regclass('rank_proof_writes') is not null`).Scan(&booted, &ranked, &got.kept); err != nil || !booted {
			return got, err
		}
		rows, err := tx.Query(ctx, `select id from daemon_boot where project = $1 order by id`, got.project)
		if err != nil {
			return got, err
		}
		if got.boots, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			return got, err
		}
		if got.kept {
			rows, err := tx.Query(ctx, `select decision, unread from rank_proof_writes where project = $1 order by id`, got.project)
			if err != nil {
				return got, err
			}
			if got.writes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.RankState, error) {
				var state record.RankState
				return state, row.Scan(&state.Decision, &state.Unread)
			}); err != nil {
				return got, err
			}
		}
		if ranked {
			got.state, err = record.NewStore().RankState(ctx, tx, got.project)
		}
		return got, err
	})
	if err != nil {
		t.Fatalf("read the store of %s: %v", read.project, err)
	}
	stored.lines = r.rankLogged()
	return stored
}

// rankLogged is each line of r's daemon log for r's project that RankStartLine, RankUnreadLine,
// RankTakenLine or daemonStartedLine writes, decoded with each number as written, in the order
// written, each at its place among them.
func (r *rankProject) rankLogged() []decisionLine {
	t := r.t
	t.Helper()
	var lines []decisionLine
	for raw := range strings.SplitSeq(r.logs.String(), "\n") {
		if !strings.Contains(raw, "delivery rank") && !strings.Contains(raw, daemonStartedLine) {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		var fields map[string]any
		if err := decoder.Decode(&fields); err != nil {
			t.Fatalf("decode the daemon's JSON line %q: %v", raw, err)
		}
		msg, _ := fields[slog.MessageKey].(string)
		switch msg {
		case admit.RankStartLine, admit.RankUnreadLine, admit.RankTakenLine, daemonStartedLine:
		default:
			continue
		}
		if fields["project"] != r.cfg.Project {
			continue
		}
		stamp, _ := fields[slog.TimeKey].(string)
		written, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatalf("the daemon's JSON line %q is stamped %q: %v", raw, stamp, err)
		}
		line := decisionLine{at: len(lines), time: written, msg: msg, attrs: map[string]any{}}
		for key, value := range fields {
			if key != slog.TimeKey && key != slog.LevelKey && key != slog.MessageKey {
				line.attrs[key] = value
			}
		}
		lines = append(lines, line)
	}
	return lines
}

// rankHeld is what the check found at one read of a project's lines (rankRead.hold): skipped, why
// it leaves the project out, where it does; want, the keys each rank line must carry, by the
// line's place; stored, the rank state the store held once each rank line was written, by the
// line's place; notes; and problems, each a way the lines differ from the store or the proxy.
type rankHeld struct {
	skipped  string
	want     map[int]map[string]any
	stored   map[int]record.RankState
	notes    []string
	problems []string
}

// hold holds read's lines to the store and the proxy. Each boot the store records has one
// RankStartLine, written during that boot: after the line that started the boot before it and
// before its own (daemonStartedLine). Each write of the rank state has one line, in the order
// written: a RankTakenLine for each decision the daemon took, which names that decision with every
// key of record.RankDecision as stored (rankDecisionKeys) and its deadline where it has hidden
// inputs, and a RankUnreadLine for each unread state it wrote. A RankUnreadLine that wrote nothing
// sets an answer aside and names the unread state that stood. Every line names the state as the
// store held it once the line's write was made, a start line the state an earlier daemon left. A
// line that answers a read, taken or set aside, names its ask, above every earlier ask its daemon
// answered; a line that closes a decision its daemon took names that decision's ask, and one that
// closes none, or another daemon's, names none. For a proxied project (holdExchanges), each
// RankTakenLine also matches its exchange, and each read the proxy held or refused has its line.
// started is the moment the step began. A project with a boot whose start its log does not name,
// the archived base daemon's, is left out.
func (read rankRead) hold(t *testing.T, started time.Time) rankHeld {
	t.Helper()
	h := rankHeld{want: map[int]map[string]any{}, stored: map[int]record.RankState{}}
	add := func(format string, args ...any) { h.problems = append(h.problems, fmt.Sprintf(format, args...)) }
	starts, booted := withMessage(read.lines, admit.RankStartLine), withMessage(read.lines, daemonStartedLine)
	logged := make([]int64, len(booted))
	for i, line := range booted {
		id, err := strconv.ParseInt(fmt.Sprint(line.attrs["boot"]), 10, 64)
		if err != nil {
			add("the line %s names no boot", line.shown())
		}
		logged[i] = id
	}
	var unlogged []int64
	for _, id := range read.boots {
		if !slices.Contains(logged, id) {
			unlogged = append(unlogged, id)
		}
	}
	if len(unlogged) > 0 {
		h.skipped = fmt.Sprintf("left out: the store records boot(s) %v of its daemon whose start its log does not name, the archived base daemon's, which writes its log through its own binary that this check cannot read", unlogged)
		return h
	}
	if len(read.boots) == 0 {
		if len(read.lines) > 0 {
			add("the store records no boot of %s's daemon, and its log holds %s", read.project, shownAll(read.lines))
		} else {
			h.notes = append(h.notes, read.project+": no daemon of it ran, and its log holds no rank line")
		}
		return h
	}
	if !slices.Equal(logged, read.boots) || len(starts) != len(read.boots) {
		add("the store records the boot(s) %v of %s's daemon, its log names the start(s) of %v and holds %d line(s) %q, want one for each boot",
			read.boots, read.project, logged, len(starts), admit.RankStartLine)
	} else {
		for i, start := range starts {
			if start.at > booted[i].at || i > 0 && start.at < booted[i-1].at {
				add("the start line %s was not written during boot %d, which %s started", start.shown(), read.boots[i], booted[i].shown())
			}
		}
	}
	if !read.kept {
		add("the store of %s keeps no history of its rank state's writes, which each boot of this build's daemon installs (keepRankWrites)", read.project)
		return h
	}
	var written []decisionLine
	for _, line := range read.lines {
		if line.msg == admit.RankTakenLine || line.msg == admit.RankUnreadLine && line.attrs["written"] == true {
			written = append(written, line)
		}
	}
	if len(written) != len(read.writes) {
		add("the store of %s records %d write(s) of the rank state and its daemon's log names %d, want one line for each write: %s",
			read.project, len(read.writes), len(written), shownAll(written))
		return h
	}
	wrote := make(map[int]int, len(written))
	for i, line := range written {
		wrote[line.at] = i
	}
	standing := -1
	var lastAsk uint64
	takenAsk := map[int]uint64{}
	var answers []decisionLine
	for _, line := range read.lines {
		var want map[string]any
		switch line.msg {
		case admit.RankStartLine:
			at := line.instant(t, "at")
			if at.After(line.time) {
				add("the start line %s names a moment after its own write", line.shown())
			}
			want = map[string]any{"project": read.project, "at": at, "state": rankStateName(record.RankState{})}
			if standing >= 0 {
				h.stored[line.at] = read.writes[standing]
				rankStateKeys(want, read.writes[standing])
			}
			lastAsk, takenAsk = 0, map[int]uint64{}
		case admit.RankTakenLine:
			i := wrote[line.at]
			standing = i
			state := read.writes[i]
			if state.Decision == nil || state.Unread != nil {
				add("the line %s took a decision where the store's write %d holds %s", line.shown(), i+1, compactJSON(state))
				continue
			}
			ask, ok := rankAskID(line)
			if !ok || ask <= lastAsk {
				add("the line %s names no ask above %d, the last its daemon answered", line.shown(), lastAsk)
			}
			lastAsk, takenAsk[i] = ask, ask
			answers = append(answers, line)
			takenAt := line.instant(t, "takenAt")
			if takenAt.After(line.time) {
				add("the line %s names a moment of taking after its own write", line.shown())
			}
			want = map[string]any{"project": read.project, "askId": ask, "takenAt": takenAt, "decision": rankDecisionKeys(*state.Decision)}
			if deadline := state.Decision.Deadline(); !deadline.IsZero() {
				want["deadline"] = deadline
			}
			h.stored[line.at] = state
		case admit.RankUnreadLine:
			setAside, wroteState := line.attrs["setAside"] == true, line.attrs["written"] == true
			before := standing
			if wroteState {
				standing = wrote[line.at]
			}
			if standing < 0 || read.writes[standing].Unread == nil {
				add("the line %s names an unread state the store did not hold", line.shown())
				continue
			}
			state := read.writes[standing]
			at := line.instant(t, "at")
			if at.After(line.time) || state.Unread.Since.After(at) {
				add("the line %s names a moment after its own write, or a wait that began after that moment", line.shown())
			}
			want = map[string]any{"project": read.project, "at": at, "reason": state.Unread.Reason, "since": state.Unread.Since, "setAside": setAside, "written": wroteState}
			switch {
			case setAside:
				ask, ok := rankAskID(line)
				if !ok || ask <= lastAsk {
					add("the line %s names no ask above %d, the last its daemon answered", line.shown(), lastAsk)
				}
				lastAsk, want["askId"] = ask, ask
				answers = append(answers, line)
			case !wroteState:
				add("the line %s neither wrote the rank state nor set an answer aside", line.shown())
			case before >= 0 && read.writes[before].Unread == nil:
				if ask, taken := takenAsk[before]; taken {
					want["askId"] = ask
				}
			}
			h.stored[line.at] = state
		default:
			continue
		}
		h.want[line.at] = want
		if wrong := rankKeysDiffer(t, line, want); len(wrong) > 0 {
			add("the line %s differs from the store's record:\n    %s", line.shown(), strings.Join(wrong, "\n    "))
		}
	}
	setAside := len(slices.DeleteFunc(slices.Clone(answers), func(line decisionLine) bool { return !rankSetAside(line) }))
	h.notes = append(h.notes, fmt.Sprintf("%s: %d boot(s) of its daemon, each with one start line; %d write(s) of its rank state in the store, each with its line; %d taken line(s) and %d unread line(s), %d of which set an answer aside",
		read.project, len(read.boots), len(read.writes), len(answers)-setAside, len(withMessage(read.lines, admit.RankUnreadLine)), setAside))
	if read.proxied {
		read.holdExchanges(t, &h, answers, started)
	}
	return h
}

// holdExchanges holds a proxied project's answering lines (answers: each RankTakenLine and each
// RankUnreadLine that sets an answer aside, in the order written) to its proxy's exchanges. Each
// RankTakenLine carries the answer whose read_at is its own, as Dispatch served it, with the
// waiting and returned issues of the ask the daemon sent for it, not the answer's order; its
// requested_at lies after the end of the exchange before it (or started, the step's start) and
// before the request reached the proxy; and its takenAt lies after the answer left the proxy.
// Each read the proxy refused, and each answer it held and released into a read the daemon set
// aside, has the next answering line after the answer left, a set-aside line, with no rank request
// between them. A held answer whose next line takes it, or before whose next line the daemon read
// again (its watch of the projects a read names), was not set aside, which a note says.
func (read rankRead) holdExchanges(t *testing.T, h *rankHeld, answers []decisionLine, started time.Time) {
	t.Helper()
	add := func(format string, args ...any) { h.problems = append(h.problems, fmt.Sprintf(format, args...)) }
	for _, line := range answers {
		decision := h.stored[line.at].Decision
		if line.msg != admit.RankTakenLine || decision == nil {
			continue
		}
		var matched []rankAsked
		for _, asked := range read.asked {
			if served, ok := rankServed(asked); ok && served.ReadAt.Equal(decision.ReadAt) {
				matched = append(matched, asked)
			}
		}
		if len(matched) != 1 {
			add("the line %s took the decision Dispatch read at %s, which %d answer(s) through the proxy carry, want one", line.shown(), decision.ReadAt.Format(time.RFC3339Nano), len(matched))
			continue
		}
		asked := matched[0]
		if asked.askErr != nil {
			add("the request of the answer read at %s carries no ask the proof can read: %v: %s", decision.ReadAt.Format(time.RFC3339Nano), asked.askErr, asked.body)
			continue
		}
		served, _ := rankServed(asked)
		served.Waiting, served.Returned, served.RequestedAt = asked.ask.Waiting, asked.ask.Returned, decision.RequestedAt
		if got, want := asJSON(t, line.attrs["decision"]), asJSON(t, rankDecisionKeys(served)); !reflect.DeepEqual(got, want) {
			add("the line %s does not carry Dispatch's answer %s with the issues of the ask %s: want the decision %s", line.shown(), asked.answer.body, asked.body, compactJSON(want))
		}
		floor := started
		for _, other := range read.asked {
			if !other.left.IsZero() && other.left.Before(asked.reached) && other.left.After(floor) {
				floor = other.left
			}
		}
		if !decision.RequestedAt.After(floor) || !decision.RequestedAt.Before(asked.reached) {
			add("the line %s names a request made at %s, want one after %s, the end of the exchange before it, and before %s, when it reached the proxy",
				line.shown(), decision.RequestedAt.Format(time.RFC3339Nano), floor.Format(time.RFC3339Nano), asked.reached.Format(time.RFC3339Nano))
		}
		if takenAt := line.instant(t, "takenAt"); !takenAt.After(asked.left) {
			add("the line %s names a moment of taking before %s, when the answer left the proxy", line.shown(), asked.left.Format(time.RFC3339Nano))
		}
	}
	var held, refused, unanswered int
	for _, asked := range read.asked {
		if asked.left.IsZero() {
			unanswered++
		}
		if asked.left.IsZero() || !asked.held && !asked.refused {
			continue
		}
		what := "held"
		if asked.refused {
			what = "refused"
		}
		next := slices.IndexFunc(answers, func(line decisionLine) bool { return line.time.After(asked.left) })
		if next < 0 {
			add("the daemon wrote no line for the read the proxy %s, whose answer left it at %s", what, asked.left.Format(time.RFC3339Nano))
			continue
		}
		line := answers[next]
		between := slices.ContainsFunc(read.asked, func(other rankAsked) bool {
			return other.reached.After(asked.left) && other.reached.Before(line.time)
		})
		served, decided := rankServed(asked)
		took := line.msg == admit.RankTakenLine
		switch {
		case asked.refused && (between || took):
			add("the read the proxy refused at %s has no line that sets it aside: the daemon's next line is %s", asked.left.Format(time.RFC3339Nano), line.shown())
		case asked.refused:
			refused++
		case took && decided && h.stored[line.at].Decision != nil && h.stored[line.at].Decision.ReadAt.Equal(served.ReadAt):
			h.notes = append(h.notes, fmt.Sprintf("the daemon took the answer the proxy held and released at %s: %s", asked.left.Format(time.RFC3339Nano), line.shown()))
		case between:
			h.notes = append(h.notes, fmt.Sprintf("the daemon read again before it applied the answer the proxy held and released at %s, so it set no answer aside", asked.left.Format(time.RFC3339Nano)))
		case took:
			add("the answer the proxy held and released at %s has no line: the daemon's next line, %s, takes another answer", asked.left.Format(time.RFC3339Nano), line.shown())
		default:
			held++
		}
	}
	h.notes = append(h.notes, fmt.Sprintf("%s: %d rank request(s) through its proxy, %d unanswered; %d held answer(s) and %d refused read(s), each with its line setting it aside",
		read.project, len(read.asked), unanswered, held, refused))
}

// answered is each line of read that answers a read, in the order written: every RankTakenLine and
// each RankUnreadLine that sets an answer aside.
func (read rankRead) answered() []decisionLine {
	var answers []decisionLine
	for _, line := range read.lines {
		if line.msg == admit.RankTakenLine || rankSetAside(line) {
			answers = append(answers, line)
		}
	}
	return answers
}

// rankSetAside reports whether line is a RankUnreadLine that sets an answer aside.
func rankSetAside(line decisionLine) bool {
	return line.msg == admit.RankUnreadLine && line.attrs["setAside"] == true
}

// linesAfter is each of lines written after at.
func linesAfter(lines []decisionLine, at time.Time) []decisionLine {
	var after []decisionLine
	for _, line := range lines {
		if line.time.After(at) {
			after = append(after, line)
		}
	}
	return after
}

// rankAskID is the ask line names (askId), and whether it names one: a positive number.
func rankAskID(line decisionLine) (uint64, bool) {
	number, ok := line.attrs["askId"].(json.Number)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseUint(string(number), 10, 64)
	return id, err == nil && id > 0
}

// rankServed is the decision Dispatch answered asked with, as it served it, and whether it
// answered one: an answer that left the proxy, with HTTP 200 and a decision read at a moment.
func rankServed(asked rankAsked) (record.RankDecision, bool) {
	var served record.RankDecision
	if asked.left.IsZero() || asked.answer.status != http.StatusOK || json.Unmarshal(asked.answer.body, &served) != nil || served.ReadAt.IsZero() {
		return record.RankDecision{}, false
	}
	return served, true
}

// rankStateName is the state a RankStartLine names for state: unread where the store holds an
// unread state, with or without the decision it keeps, decision where it holds a decision alone,
// and none where it holds neither.
func rankStateName(state record.RankState) string {
	switch {
	case state.Unread != nil:
		return "unread"
	case state.Decision != nil:
		return "decision"
	default:
		return "none"
	}
}

// rankStateKeys sets the keys of a RankStartLine for state in want: the state it names, its
// decision with that decision's deadline where it has hidden inputs, and its unread state, each
// left out where the store holds none.
func rankStateKeys(want map[string]any, state record.RankState) {
	want["state"] = rankStateName(state)
	if d := state.Decision; d != nil {
		want["decision"] = rankDecisionKeys(*d)
		if deadline := d.Deadline(); !deadline.IsZero() {
			want["deadline"] = deadline
		}
	}
	if u := state.Unread; u != nil {
		want["unread"] = map[string]any{"reason": u.Reason, "since": u.Since}
	}
}

// rankDecisionKeys is d as the rank lines write a decision: every key of record.RankDecision as
// the record stores it, each list [] where it holds none, each band's lists among them, and each
// map of its read set {} where it holds none; first left out where no issue of the line waits for
// a slot alone, and a time where it is zero.
func rankDecisionKeys(d record.RankDecision) map[string]any {
	bands := make([]map[string]any, len(d.Bands))
	for i, band := range d.Bands {
		bands[i] = map[string]any{"band": band.Band, "returned": emptyIfNone(band.Returned), "starting": emptyIfNone(band.Starting)}
	}
	issues, projects := d.ReadSet.Issues, d.ReadSet.Projects
	if issues == nil {
		issues = map[string]int64{}
	}
	if projects == nil {
		projects = map[string]int64{}
	}
	keys := map[string]any{"project": d.Project, "rank_order": d.Setting, "bands": bands, "holders": emptyIfNone(d.Holders),
		"read_set": map[string]any{"issues": issues, "projects": projects}, "hidden_inputs": d.HiddenInputs,
		"waiting": emptyIfNone(d.Waiting), "returned": emptyIfNone(d.Returned)}
	if d.First != "" {
		keys["first"] = d.First
	}
	if !d.ReadAt.IsZero() {
		keys["read_at"] = d.ReadAt
	}
	if !d.RequestedAt.IsZero() {
		keys["requested_at"] = d.RequestedAt
	}
	return keys
}

// rankKeysDiffer names each way line differs from want, none where it carries exactly want's keys
// beside its time, its level and its message, each with want's value as encoding/json writes it,
// as wantKeys holds a line, for a check that reads the lines again until they settle.
func rankKeysDiffer(t *testing.T, line decisionLine, want map[string]any) []string {
	t.Helper()
	var wrong []string
	for key, value := range line.attrs {
		if _, named := want[key]; !named {
			wrong = append(wrong, fmt.Sprintf("%s = %s, want no such key", key, compactJSON(value)))
		}
	}
	for key, value := range want {
		got, present := line.attrs[key]
		switch {
		case !present:
			wrong = append(wrong, fmt.Sprintf("%s is missing, want %s", key, compactJSON(value)))
		case !reflect.DeepEqual(asJSON(t, got), asJSON(t, value)):
			wrong = append(wrong, fmt.Sprintf("%s = %s, want %s", key, compactJSON(got), compactJSON(value)))
		}
	}
	slices.Sort(wrong)
	return wrong
}

// rankProxyOf is the proxy r's daemon reads Dispatch through, nil where it reads Dispatch itself.
func rankProxyOf(r *rankProject, proxies []*rankProxy) *rankProxy {
	for _, proxy := range proxies {
		if proxy.url == r.cfg.DispatchURL {
			return proxy
		}
	}
	return nil
}

// settled reads r's lines (readRank) and holds them (rankRead.hold) until they hold, and want, where
// set, holds of them too, or until r is a project the check leaves out, and answers that read.
func (g *rankLineRegistry) settled(r *rankProject, proxy *rankProxy, what string, want func(rankRead, rankHeld) bool) (rankRead, rankHeld) {
	t := r.t
	t.Helper()
	var read rankRead
	var held rankHeld
	if !testwait.Holds(testwait.Bounded(t, 20*time.Second, 2*time.Second), 200*time.Millisecond, func() bool {
		read = r.readRank(proxy)
		held = read.hold(t, g.started)
		return held.skipped != "" || len(held.problems) == 0 && (want == nil || want(read, held))
	}) {
		why := "the lines agree with the store and the proxy but never came to what the step waits for"
		if len(held.problems) > 0 {
			why = strings.Join(held.problems, "\n  ")
		}
		t.Fatalf("%s:\n  %s\nthe lines read: %s", what, why, shownAll(read.lines))
	}
	return read, held
}

// checkRankLines is the check TestDeliveryRankLive runs after each step: it holds the delivery-rank
// lines of every project the step made to its store and its proxy (rankRead.hold), once they
// settle, and prints each line it read. A project whose daemon the check cannot read is named and
// left out.
func (p *deliveryRankProof) checkRankLines() {
	t := p.t
	t.Helper()
	projects, proxies := p.rankLines.registered()
	if len(projects) == 0 {
		p.note("the step made no project of its own, so no daemon of it wrote a rank line")
		return
	}
	for _, r := range projects {
		read, held := p.rankLines.settled(r, rankProxyOf(r, proxies), "the rank lines of "+r.cfg.Project, nil)
		if held.skipped != "" {
			p.note("%s: %s", r.cfg.Project, held.skipped)
			continue
		}
		for _, note := range held.notes {
			p.note("%s", note)
		}
		for _, line := range read.lines {
			if line.msg != daemonStartedLine {
				p.note("read back: %s", line.shown())
			}
		}
	}
}

// noRouteLines holds the reads a Dispatch with no delivery-rank route answered to their lines, once
// the state shows the unread state those reads leave: each RankUnreadLine that sets an answer aside
// names record.RankReasonNoRoute and the since the store holds, word for word, and the daemon took
// no decision.
func (p *deliveryRankProof) noRouteLines(a *rankProject) {
	t := p.t
	t.Helper()
	read, held := p.rankLines.settled(a, nil, "the lines of the reads old Dispatch answered with no route", func(read rankRead, _ rankHeld) bool {
		return len(read.answered()) > 0
	})
	stored := read.state
	if stored.Unread == nil || stored.Unread.Reason != record.RankReasonNoRoute {
		t.Fatalf("the store holds the rank state %s, want the unread state %q", compactJSON(stored), record.RankReasonNoRoute)
	}
	for _, line := range read.answered() {
		if !rankSetAside(line) {
			t.Fatalf("the daemon took a decision from a Dispatch with no delivery-rank route: %s", line.shown())
		}
		want := maps.Clone(held.want[line.at])
		want["reason"], want["since"] = record.RankReasonNoRoute, stored.Unread.Since
		p.wantKeys("the set-aside line of a read old Dispatch answered with no delivery-rank route", line, want)
	}
}

// rankLineStep is the step c-decision-lines over its one project, r, whose daemon reads Dispatch
// through proxy. seen keeps, for each decision a read of the state by the step showed current, the
// moment that read first answered; waited is each decision the step waited for, by its read_at.
type rankLineStep struct {
	*deliveryRankProof
	r      *rankProject
	proxy  *rankProxy
	seen   []rankSeen
	waited []time.Time
}

// rankSeen is the moment at which a read of the state first showed the decision read at readAt
// current.
type rankSeen struct{ readAt, at time.Time }

// rankDecisionLines is the step c-decision-lines. One project with one slot reads Dispatch through
// a proxy. It boots on a fresh database with its first read held (firstBoot), takes decisions for
// a line of a holder and two waiting starts, holds a read and moves a waiting issue meanwhile
// (setAside), refuses reads (refused), takes a decision again and moves a waiting issue of that
// decision's read set with the next read held (closing), restarts the daemon (restart), and then
// holds every read the step made to its line (everyDecision).
func (p *deliveryRankProof) rankDecisionLines() {
	t := p.t
	board := p.board()
	a := board.project("A", rankBoard, 1)
	proxy := newRankProxy(t, board.server.base, nil)
	a.cfg.DispatchURL = proxy.url
	s := &rankLineStep{deliveryRankProof: p, r: a, proxy: proxy}

	first := proxy.hold(t)
	beforeBoot := time.Now()
	a.boot()
	booted := time.Now()
	p.snapshot(first)
	s.firstBoot(beforeBoot, booted)
	first.open()
	s.current("the first decision, of the empty line")

	holder := a.putHolder("Decision line occupant")
	n1, n2 := a.file("Earliest waiting entry", 2, nil), a.file("Following waiting entry", 2, nil)
	a.todo(n1, n2)
	s.current("the decision of a line with a holder and two waiting starts", n1.Key, n2.Key)

	held := p.holdAfterFree(a, proxy, holder, n1.Key, n2.Key)
	moved := a.before(n2.Key, n1.Key)
	a.waitIssueApplied(moved)
	before := s.storedNow()
	reread := proxy.hold(t)
	released := time.Now()
	held.open()
	p.note("released the answer held over the move of %s at %s", n2.Key, released.Format(time.RFC3339Nano))
	p.snapshot(reread, n2.Key, n1.Key)
	s.setAside(released, before)
	reread.open()
	a.newWinner(n2)
	s.current("the decision once "+n2.Key+" holds the slot", n1.Key)

	proxy.refusing(true)
	p.note("the proxy refuses the reads of %s", a.cfg.Project)
	n3 := a.file("Latest waiting entry", 2, nil)
	a.todo(n3)
	s.refused()
	proxy.refusing(false)
	p.note("the proxy stopped refusing the reads of %s", a.cfg.Project)
	shown := s.current("the decision read once the proxy stopped refusing", n1.Key, n3.Key)

	reread = proxy.hold(t)
	published := time.Now()
	moved = a.before(n3.Key, n1.Key)
	p.note("moved %s, which waits for a slot, before %s at sequence %d", n3.Key, n1.Key, moved.LastSeq)
	p.snapshot(reread, n3.Key, n1.Key)
	s.closing(*shown.Admission.Rank.ReadAt, n3.Key, published)

	s.restart()
	s.current("the decision the restarted daemon takes", n3.Key, n1.Key)
	s.everyDecision()
}

// settled is the step's read of its project's lines once they settle (rankLineRegistry.settled).
func (s *rankLineStep) settled(what string, want func(rankRead, rankHeld) bool) (rankRead, rankHeld) {
	s.t.Helper()
	return s.rankLines.settled(s.r, s.proxy, what, want)
}

// storedNow is the rank state the store holds now.
func (s *rankLineStep) storedNow() record.RankState {
	t := s.t
	t.Helper()
	project := s.r.cfg.Project
	state, err := store.ReadOnly(t.Context(), s.r.pool, "read the rank state of "+project, func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, project)
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// saw keeps the moment state, a read of the state that has just answered, showed its decision
// current, where no earlier read of the step showed that decision.
func (s *rankLineStep) saw(state api.State) {
	at := time.Now()
	rank := state.Admission.Rank
	if rank == nil || rank.ReadAt == nil || rank.Unread != nil {
		return
	}
	if !slices.ContainsFunc(s.seen, func(seen rankSeen) bool { return seen.readAt.Equal(*rank.ReadAt) }) {
		s.seen = append(s.seen, rankSeen{readAt: *rank.ReadAt, at: at})
	}
}

// rankShown polls GET /legion/v1/state until want holds of it, keeping each decision it shows
// current (saw), and answers that state.
func (s *rankLineStep) rankShown(what string, want func(api.State) bool) api.State {
	t := s.t
	t.Helper()
	var state api.State
	if !testwait.Holds(testwait.Bounded(t, 25*time.Second, 5*time.Second), 50*time.Millisecond, func() bool {
		state = s.r.d.state()
		s.saw(state)
		return want(state)
	}) {
		t.Fatalf("waited for %s: %s", what, rankStateText(state))
	}
	s.note("%s: %s", what, rankStateText(state))
	return state
}

// current waits until the state shows a current decision of the step's setting that orders the
// line as order (rankCurrent), keeps that decision as one the step waited for, and answers that
// state.
func (s *rankLineStep) current(what string, order ...string) api.State {
	s.t.Helper()
	state := s.rankShown(what, func(state api.State) bool { return rankCurrent(state, rankBoard, order...) })
	s.waited = append(s.waited, *state.Admission.Rank.ReadAt)
	return state
}

// wantUnread holds line, a RankUnreadLine, to want and to stored, the rank state the store held
// as the step read the line: the line names stored's unread reason and since word for word, which
// GET /legion/v1/state's admission.rank.unread shows too.
func (s *rankLineStep) wantUnread(what string, line decisionLine, stored record.RankState, want map[string]any) {
	t := s.t
	t.Helper()
	if stored.Unread == nil {
		t.Fatalf("%s: the store holds the rank state %s, with no unread state", what, compactJSON(stored))
	}
	shown := s.r.d.state().Admission.Rank
	if shown == nil || shown.Unread == nil || shown.Unread.Reason != stored.Unread.Reason || !shown.Unread.Since.Equal(stored.Unread.Since) {
		t.Fatalf("%s: GET /legion/v1/state shows the rank %+v, and the store holds the unread state %+v", what, shown, *stored.Unread)
	}
	want["reason"], want["since"] = stored.Unread.Reason, stored.Unread.Since
	s.wantKeys(what, line, want)
}

// firstBoot holds the lines of the first boot, on a fresh database, while the proxy holds the
// boot's first read, so the boot's unread state stands: one RankStartLine, written between the
// moment the proof booted the daemon and the moment the daemon served, naming the state none and
// no decision, deadline or unread state; and after it one RankUnreadLine, the boot's write, which
// concerns no ask and names the unread state the store holds.
func (s *rankLineStep) firstBoot(beforeBoot, booted time.Time) {
	t := s.t
	t.Helper()
	read, _ := s.settled("the lines of the first boot", func(read rankRead, _ rankHeld) bool {
		return len(withMessage(read.lines, admit.RankStartLine)) == 1 && len(withMessage(read.lines, admit.RankUnreadLine)) == 1
	})
	stored := read.state
	if stored.Decision != nil || stored.Unread == nil || stored.Unread.Reason != record.RankReasonBoot {
		t.Fatalf("the store holds the rank state %s while the boot's first read is held, want the boot's unread state alone", compactJSON(stored))
	}
	start := withMessage(read.lines, admit.RankStartLine)[0]
	at := start.instant(t, "at")
	if at.Before(beforeBoot) || at.After(booted) {
		t.Fatalf("the start line %s names a moment outside the boot, from %s to %s", start.shown(), beforeBoot.Format(time.RFC3339Nano), booted.Format(time.RFC3339Nano))
	}
	s.wantKeys("the start line of the first boot, on a fresh database", start, map[string]any{"project": s.r.cfg.Project, "at": at, "state": "none"})
	unread := withMessage(read.lines, admit.RankUnreadLine)[0]
	if unread.at < start.at {
		t.Fatalf("the boot's unread line %s was written before its start line %s", unread.shown(), start.shown())
	}
	s.wantUnread("the boot's unread line", unread, stored, map[string]any{"project": s.r.cfg.Project, "at": unread.instant(t, "at"), "setAside": false, "written": true})
}

// setAside holds the line of the read the proxy held while a waiting issue moved, released at
// released, while the proxy holds the read after it, so the state that read set aside stands: the
// one line that answers a read after the release, which sets the answer aside, written after the
// release, naming the unread state the store holds. It wrote that state where the state before
// the release, before, held another reason.
func (s *rankLineStep) setAside(released time.Time, before record.RankState) {
	t := s.t
	t.Helper()
	read, _ := s.settled("the line of the held read", func(read rankRead, _ rankHeld) bool {
		return len(linesAfter(read.answered(), released)) > 0
	})
	answers := linesAfter(read.answered(), released)
	if len(answers) != 1 || !rankSetAside(answers[0]) {
		t.Fatalf("the daemon answered the read the proxy held with %s, want one line that sets it aside", shownAll(answers))
	}
	line := answers[0]
	at := line.instant(t, "at")
	if !at.After(released) {
		t.Fatalf("the line %s names a moment before the release at %s", line.shown(), released.Format(time.RFC3339Nano))
	}
	stored := read.state
	if stored.Unread == nil {
		t.Fatalf("the store holds the rank state %s once the held read was set aside", compactJSON(stored))
	}
	ask, _ := rankAskID(line)
	wrote := before.Unread == nil || before.Unread.Reason != stored.Unread.Reason
	s.wantUnread("the line of the held read, set aside", line, stored, map[string]any{"project": s.r.cfg.Project, "askId": ask, "at": at, "setAside": true, "written": wrote})
}

// refused holds the lines of the reads the proxy refused, once the state shows the unread state
// they leave: each refused read has the next line that answers a read after its refusal, which
// sets it aside and names the unread state the store holds word for word, with a since before its
// own moment: the moment the wait began, at the change that made the daemon read, and not the
// line's own. A refused read wrote that state where the state before it held another reason, as
// the first did, and found it standing otherwise.
func (s *rankLineStep) refused() {
	t := s.t
	t.Helper()
	s.rankShown("the unread state of the refused read", func(state api.State) bool {
		rank := state.Admission.Rank
		return rank != nil && rank.Unread != nil && strings.Contains(rank.Unread.Reason, "RANK_FIXTURE")
	})
	read, held := s.settled("the lines of the refused reads", func(read rankRead, _ rankHeld) bool {
		return slices.ContainsFunc(read.asked, func(asked rankAsked) bool { return asked.refused })
	})
	stored := read.state
	answers := read.answered()
	for _, asked := range read.asked {
		if !asked.refused {
			continue
		}
		i := slices.IndexFunc(answers, func(line decisionLine) bool { return line.time.After(asked.left) })
		if i < 0 {
			t.Fatalf("the daemon wrote no line for the read the proxy refused at %s", asked.left.Format(time.RFC3339Nano))
		}
		line := answers[i]
		at := line.instant(t, "at")
		if stored.Unread == nil || !stored.Unread.Since.Before(at) {
			t.Fatalf("the line %s of a refused read: the store holds the rank state %s, want an unread state whose wait began before the line", line.shown(), compactJSON(stored))
		}
		before := storedBefore(read, held, line)
		ask, _ := rankAskID(line)
		s.wantUnread(fmt.Sprintf("the line of the read the proxy refused at %s", asked.left.Format(time.RFC3339Nano)), line, stored,
			map[string]any{"project": s.r.cfg.Project, "askId": ask, "at": at, "setAside": true,
				"written": before.Unread == nil || before.Unread.Reason != stored.Unread.Reason})
	}
}

// storedBefore is the rank state the store held just before line was written: the state once the
// rank line before it was written, none before the first.
func storedBefore(read rankRead, held rankHeld, line decisionLine) record.RankState {
	for i := line.at - 1; i >= 0; i-- {
		if read.lines[i].msg != daemonStartedLine {
			return held.stored[i]
		}
	}
	return record.RankState{}
}

// closing holds the line that closes the decision read at readAt, while the proxy holds the read
// the close asked for, so the unread state it wrote stands: that decision's read set names key,
// whose move the proof published at published; and the one RankUnreadLine written after that is
// the close, which sets no answer aside, names the ask of that decision's RankTakenLine and the
// unread state the store holds, and names a moment after the move was published.
func (s *rankLineStep) closing(readAt time.Time, key string, published time.Time) {
	t := s.t
	t.Helper()
	read, held := s.settled("the line that closes the decision read at "+readAt.Format(time.RFC3339Nano), func(read rankRead, _ rankHeld) bool {
		return len(withMessage(linesAfter(read.lines, published), admit.RankUnreadLine)) > 0
	})
	i := slices.IndexFunc(read.lines, func(line decisionLine) bool {
		decision := held.stored[line.at].Decision
		return line.msg == admit.RankTakenLine && decision != nil && decision.ReadAt.Equal(readAt)
	})
	if i < 0 {
		t.Fatalf("no line took the decision read at %s: %s", readAt.Format(time.RFC3339Nano), shownAll(read.lines))
	}
	taken := read.lines[i]
	if _, named := held.stored[taken.at].Decision.ReadSet.Issues[key]; !named {
		t.Fatalf("the decision read at %s does not name %s in its read set: %s", readAt.Format(time.RFC3339Nano), key, taken.shown())
	}
	closedAsk, _ := rankAskID(taken)
	closes := withMessage(linesAfter(read.lines, published), admit.RankUnreadLine)
	if len(closes) != 1 || rankSetAside(closes[0]) {
		t.Fatalf("the daemon wrote %s after the move of %s, want one line that closes the decision of ask %d", shownAll(closes), key, closedAsk)
	}
	line := closes[0]
	at := line.instant(t, "at")
	if !at.After(published) {
		t.Fatalf("the line %s names a moment before the move of %s was published at %s", line.shown(), key, published.Format(time.RFC3339Nano))
	}
	s.wantUnread(fmt.Sprintf("the line that closes the decision of ask %d at the move of %s", closedAsk, key), line, read.state,
		map[string]any{"project": s.r.cfg.Project, "askId": closedAsk, "at": at, "setAside": false, "written": true})
}

// restart stops the daemon while the proxy holds a read, reads the rank state the stopped daemon
// left in the store, an unread state that keeps its decision, and boots the daemon again on the
// same store, as personHandoverRig.restart does. The new boot's RankStartLine, written between the
// moment the proof booted it and the moment it served, names that state: unread, the decision with
// every key of record.RankDecision, no deadline (the decision has no hidden inputs) and the unread
// reason and since. The boot's unread line after it concerns no ask, names the boot's reason, and
// keeps the moment the stopped daemon's wait began.
func (s *rankLineStep) restart() {
	t := s.t
	t.Helper()
	r := s.r
	r.d.stop()
	left := s.storedNow()
	if left.Decision == nil || left.Unread == nil || left.Decision.HiddenInputs {
		t.Fatalf("the stopped daemon left the rank state %s, want an unread state that keeps a decision with no hidden inputs", compactJSON(left))
	}
	s.note("the stopped daemon left the rank state %s", compactJSON(left))
	rebindHeldPorts(t, &r.cfg)
	booting := time.Now()
	r.boot()
	settled(t, r.d, "answer its state after the restart", func(api.State) bool { return true })
	booted := time.Now()
	read, held := s.settled("the lines of the restart", func(read rankRead, _ rankHeld) bool {
		starts := withMessage(read.lines, admit.RankStartLine)
		return len(starts) == 2 && len(withMessage(read.lines[starts[1].at+1:], admit.RankUnreadLine)) > 0
	})
	start := withMessage(read.lines, admit.RankStartLine)[1]
	at := start.instant(t, "at")
	if at.Before(booting) || at.After(booted) {
		t.Fatalf("the start line %s names a moment outside the restart, from %s to %s", start.shown(), booting.Format(time.RFC3339Nano), booted.Format(time.RFC3339Nano))
	}
	s.wantKeys("the start line of the restart, naming the state the stopped daemon left", start, map[string]any{"project": r.cfg.Project, "at": at,
		"state": "unread", "decision": rankDecisionKeys(*left.Decision), "unread": map[string]any{"reason": left.Unread.Reason, "since": left.Unread.Since}})
	boot := withMessage(read.lines[start.at+1:], admit.RankUnreadLine)[0]
	s.wantKeys("the restart's unread line", boot, map[string]any{"project": r.cfg.Project, "at": held.want[boot.at]["at"],
		"reason": record.RankReasonBoot, "since": left.Unread.Since, "setAside": false, "written": true})
}

// everyDecision holds every read of the step to its line, once the restarted daemon's decision
// stands. The store records two boots, each with its start line (rankRead.hold). Each answer that
// left the proxy has one line that answers it, in the order of the exchanges: a RankTakenLine of
// that very answer, or a RankUnreadLine that sets it aside, as the step's refused reads and its held
// read are. Each RankTakenLine carries Dispatch's answer as served (wantTaken), and the store holds
// one decision taken for each.
func (s *rankLineStep) everyDecision() {
	t := s.t
	t.Helper()
	read, held := s.settled("every read of the step", nil)
	if len(read.boots) != 2 {
		t.Fatalf("the store records the boots %v of %s's daemon, want 2", read.boots, read.project)
	}
	var answered []rankAsked
	for _, asked := range read.asked {
		if !asked.left.IsZero() {
			answered = append(answered, asked)
		}
	}
	answers := read.answered()
	if len(answered) != len(answers) {
		t.Fatalf("%d answer(s) left the proxy and the daemon wrote %d line(s) that answer a read, want one for each: %s", len(answered), len(answers), shownAll(answers))
	}
	var took, setAside int
	for i, asked := range answered {
		line := answers[i]
		served, decided := rankServed(asked)
		if line.msg != admit.RankTakenLine {
			setAside++
			continue
		}
		if asked.refused {
			t.Fatalf("the line %s takes the answer of a read the proxy refused", line.shown())
		}
		decision := held.stored[line.at].Decision
		if !decided || decision == nil || !served.ReadAt.Equal(decision.ReadAt) {
			t.Fatalf("the line %s answers the exchange %d, which carries the answer %s", line.shown(), i+1, asked.answer.body)
		}
		floor := s.rankLines.started
		if i > 0 {
			floor = answered[i-1].left
		}
		s.wantTaken(line, asked, served, *decision, floor)
		took++
	}
	takes := len(slices.DeleteFunc(slices.Clone(read.writes), func(state record.RankState) bool { return state.Unread != nil }))
	if takes != took {
		t.Fatalf("the store records %d decision(s) taken and the daemon wrote %d line(s) %q, want one for each", takes, took, admit.RankTakenLine)
	}
	for _, readAt := range s.waited {
		if !slices.ContainsFunc(answers, func(line decisionLine) bool {
			decision := held.stored[line.at].Decision
			return line.msg == admit.RankTakenLine && decision != nil && decision.ReadAt.Equal(readAt)
		}) {
			t.Fatalf("no line took the decision read at %s, which the step waited for", readAt.Format(time.RFC3339Nano))
		}
	}
	s.note("read back: %d answer(s) left the proxy, each with its line: %d decision(s) taken, which the store holds, and %d answer(s) set aside", len(answered), took, setAside)
}

// wantTaken holds line, the RankTakenLine of the answer asked carried, which Dispatch served as
// served, to that answer: its decision is served's, with the waiting and returned issues of the
// ask the daemon sent, not the answer's order, and the requested_at the store holds (decision),
// which lies after floor, the end of the exchange before it or the step's start, and before the
// request reached the proxy. No answer of the step has hidden inputs, so it names no deadline. Its
// takenAt lies after the answer left the proxy and, where a read of the state by the step showed
// the decision current, no later than the moment that read first answered.
func (s *rankLineStep) wantTaken(line decisionLine, asked rankAsked, served record.RankDecision, decision record.RankDecision, floor time.Time) {
	t := s.t
	t.Helper()
	if served.HiddenInputs {
		t.Fatalf("Dispatch answered %s with hidden inputs, which this step reads none of", asked.answer.body)
	}
	if asked.askErr != nil {
		t.Fatalf("the request of the answer %s carries no ask the proof can read: %v: %s", asked.answer.body, asked.askErr, asked.body)
	}
	if !decision.RequestedAt.After(floor) || !decision.RequestedAt.Before(asked.reached) {
		t.Fatalf("the line %s names a request made at %s, want one after %s and before %s, when it reached the proxy", line.shown(),
			decision.RequestedAt.Format(time.RFC3339Nano), floor.Format(time.RFC3339Nano), asked.reached.Format(time.RFC3339Nano))
	}
	takenAt := line.instant(t, "takenAt")
	if !takenAt.After(asked.left) {
		t.Fatalf("the line %s names a moment of taking before %s, when the answer left the proxy", line.shown(), asked.left.Format(time.RFC3339Nano))
	}
	shown := "no read of the state by the step showed it current"
	if i := slices.IndexFunc(s.seen, func(seen rankSeen) bool { return seen.readAt.Equal(served.ReadAt) }); i >= 0 {
		if takenAt.After(s.seen[i].at) {
			t.Fatalf("the line %s names a moment of taking after %s, when a read of the state first showed the decision", line.shown(), s.seen[i].at.Format(time.RFC3339Nano))
		}
		shown = "a read of the state first showed it current at " + s.seen[i].at.Format(time.RFC3339Nano)
	}
	ask, _ := rankAskID(line)
	taken := served
	taken.Waiting, taken.Returned, taken.RequestedAt = asked.ask.Waiting, asked.ask.Returned, decision.RequestedAt
	s.wantKeys(fmt.Sprintf("the taken line of ask %d, for the ask %s, its request reaching the proxy at %s and its answer leaving it at %s; %s", ask, asked.body,
		asked.reached.Format(time.RFC3339Nano), asked.left.Format(time.RFC3339Nano), shown), line,
		map[string]any{"project": s.r.cfg.Project, "askId": ask, "takenAt": takenAt, "decision": rankDecisionKeys(taken)})
}
