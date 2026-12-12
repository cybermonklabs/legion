//go:build e2e

// The delivery-rank proof's reader of the three lines the daemon writes for the rank state of its
// project, admit.RankStartLine, admit.RankUnreadLine and admit.RankTakenLine, which the check and
// the step of delivery_rank_lines_live_test.go hold: what one step of TestDeliveryRankLive made
// that writes or carries the lines (rankLineRegistry), with the history of the rank state's writes
// each of its daemons' databases keeps (rankWritesDDL, keepRankWrites); one project's lines with
// the proxy's exchanges and the store they are held to (rankRead, readRank); the hold of those
// lines to the store and the proxy (rankRead.hold, holdExchanges, rankHeld) once they settle
// (rankLineRegistry.settled); and the pure readers and key builders the check and the step share.
// Each project's daemon writes its log as JSON into its rig's buffer (personHandoverRig.boot),
// which testlog's reader reads back with each number as written (rankLogged). Every expected value
// comes from the store (the boots it records, the rank state it holds, and the history of every
// write of that state that a trigger the proof installs keeps), from the proxy's record of each
// rank exchange (the ask the daemon sent, Dispatch's answer, and the moments the request reached
// the proxy and its answer left it), from the line the daemon writes as it starts to serve, or from
// the moments the proof drove and read at, and never from the line under test, but for its askId
// and its own moment, which are bounded rather than named.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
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
// RankTakenLine or daemonStartedLine writes, decoded by testlog's reader with each number as
// written (decodedLine), in the order written, each at its place among them.
func (r *rankProject) rankLogged() []decisionLine {
	t := r.t
	t.Helper()
	var lines []decisionLine
	for raw := range strings.SplitSeq(r.logs.String(), "\n") {
		if !strings.Contains(raw, "delivery rank") && !strings.Contains(raw, daemonStartedLine) {
			continue
		}
		line := testlog.DecodeJSONLine(t, []byte(raw))
		msg, _ := line.Value(t, slog.MessageKey)
		switch msg {
		case admit.RankStartLine, admit.RankUnreadLine, admit.RankTakenLine, daemonStartedLine:
		default:
			continue
		}
		if project, _ := line.Value(t, "project"); project != r.cfg.Project {
			continue
		}
		lines = append(lines, decodedLine(t, len(lines), line))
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
				add("the line %s took a decision where the store's write %d holds %s", line.shown(), i+1, compactValue(state))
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
		if wrong := keysDiffer(t, line, want); len(wrong) > 0 {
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
			add("the line %s does not carry Dispatch's answer %s with the issues of the ask %s: want the decision %s", line.shown(), asked.answer.body, asked.body, compactValue(want))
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
