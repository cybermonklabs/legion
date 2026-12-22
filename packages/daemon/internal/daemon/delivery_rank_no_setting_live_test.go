//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The steps of c-no-setting, one per paragraph of the check. Each reads the slot grant, the
// decision, the verdict or the answer it names from the running daemons and Dispatch processes;
// the builds and the fleet they run are delivery_rank_fleet_live_test.go's.

// rankRoots is the line most c-no-setting steps hold in project A: its one slot held, and new
// roots N1 (P1, place 20) and N2 (P3, place 10) waiting, N2 placed above N1.
type rankRoots struct {
	holder, n1, n2 scratchIssue
}

func (r *rankProject) newRoots() rankRoots {
	r.t.Helper()
	holder := r.putHolder("Occupant of the only slot of " + r.cfg.Project)
	n1 := r.file("N1: first priority, place 20", 1, nil)
	n2 := r.file("N2: third priority, place 10", 3, nil)
	r.before(n2.Key, n1.Key)
	r.board.places(n2, n1)
	r.todo(n1, n2)
	return rankRoots{holder, n1, n2}
}

// priorityLine waits for the daemon's current decision under priority first ordering its line as
// order.
func (r *rankProject) priorityLine(order ...scratchIssue) api.State {
	r.t.Helper()
	keys := issueKeys(order)
	return r.wait("current priority-first line "+fmt.Sprint(keys), func(s api.State) bool {
		rank := s.Admission.Rank
		return rank != nil && rank.Setting == record.PriorityFirst && rank.ReadAt != nil && rank.Unread == nil && slices.Equal(rank.Order, keys)
	})
}

// stillHeld holds that state's one slot is holder's: no slot has freed.
func (p *deliveryRankProof) stillHeld(state api.State, holder scratchIssue) {
	p.t.Helper()
	if got := holders(state); !slices.Equal(got, []string{holder.Key}) {
		p.t.Fatalf("the slot of %s moved before the step freed it: active %v", holder.Key, got)
	}
}

// readAgain holds that state's decision was read after the answer read at before: the daemon read
// again after it discarded that answer.
func (p *deliveryRankProof) readAgain(state api.State, before time.Time) {
	p.t.Helper()
	if at := state.Admission.Rank.ReadAt; at == nil || !at.After(before) {
		p.t.Fatalf("the daemon's decision was read at %v, not after the answer read at %s that it must discard", at, before)
	}
	p.note("the daemon read again: its decision was read at %s, after the discarded answer's %s", state.Admission.Rank.ReadAt.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano))
}

// noSettingReader is c-no-setting's "Reader": a daemon of the reader release's merge runs A
// against the branch's Dispatch, after the cutover, with A's row of project_rank_orders set to
// priority_first by SQL, which no code of this change reads. Dispatch's decision for A names
// board_rank_alone and one band all, that daemon's `legion state` shows N2 first and says board
// rank alone, and N2 takes the slot that frees. The step starts on the branch's unstamped build,
// which the startup announcer never names, gives A its Legion setting, and then serves the stamped
// build, whose first look makes the cutover with A's event; once it is made the unstamped build
// serves again, so no later agreement of the fleet makes the cutover again over the row the step
// writes.
func (p *deliveryRankProof) noSettingReader() {
	board := p.stampedBoard(p.unstampedBranch(), rankSigningKey)
	a := board.project("A", 1)
	proxy := board.dispatchProxy(nil)
	a.cfg.DispatchURL = proxy.url
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(a)
	a.legionSetting(a.d.base)
	board.replace(p.branchStamped(), rankSigningKey)
	board.cutover(a)
	board.replace(p.unstampedBranch(), rankSigningKey)
	if _, err := board.pool.Exec(p.t.Context(), `update project_rank_orders set rank_order = 'priority_first' where project_key = $1`, a.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	board.note("set %s's row of project_rank_orders to priority_first by SQL, as a project of the release before ranks", a.cfg.Project)
	roots := a.newRoots()
	p.stillHeld(a.line(roots.n2, roots.n1), roots.holder)
	p.cliLineOf(earlier.legion, a, record.BoardRankAlone, roots.n2, roots.n1)
	a.free(roots.holder, "backlog")
	a.takesSlot(roots.n2, []scratchIssue{roots.n1})
	var decision *rankDecisionWire
	for _, e := range proxy.exchanges() {
		if e.status != http.StatusOK {
			continue
		}
		if d := rankDecodeDecision(p.t, e); d.Project == a.cfg.Project && slices.Equal(d.order(), issueKeys([]scratchIssue{roots.n2, roots.n1})) {
			decision = &d
		}
	}
	if decision == nil {
		p.t.Fatalf("Dispatch answered no decision ordering %s and %s through the daemon's proxy", roots.n2.Key, roots.n1.Key)
	}
	if decision.setting() != string(record.BoardRankAlone) || len(decision.Bands) != 1 || decision.Bands[0].Band != string(record.BandAll) {
		p.t.Fatalf("Dispatch's decision for %s names rank_order %s and bands %+v, want board_rank_alone and the one band all", a.cfg.Project, decision.setting(), decision.Bands)
	}
	p.note("Dispatch's decision for %s read at %s names rank_order %s and one band %q starting %v", a.cfg.Project, decision.ReadAt.Format(time.RFC3339Nano), decision.setting(), decision.Bands[0].Band, decision.Bands[0].Starting)
}

// rankMemberWalk reports the path of the first member named name anywhere in the JSON raw, "" for
// none.
func rankMemberWalk(raw []byte, name string) string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	var walk func(any, string) string
	walk = func(v any, path string) string {
		switch v := v.(type) {
		case map[string]any:
			for key, member := range v {
				if key == name {
					return path + "/" + key
				}
				if found := walk(member, path+"/"+key); found != "" {
					return found
				}
			}
		case []any:
			for i, member := range v {
				if found := walk(member, fmt.Sprintf("%s/%d", path, i)); found != "" {
					return found
				}
			}
		}
		return ""
	}
	return walk(value, "")
}

// noRankOrder holds that what names no member rank_order.
func (p *deliveryRankProof) noRankOrder(what string, raw []byte) {
	p.t.Helper()
	if path := rankMemberWalk(raw, "rank_order"); path != "" {
		p.t.Fatalf("%s carries rank_order at %s: %s", what, path, raw)
	}
	p.note("%s carries no rank_order", what)
}

// rankLogEvent is an event of GET /api/v1/events/log.
type rankLogEvent struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`
	Project   string          `json:"project"`
	CreatedAt time.Time       `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

// noSettingProject is c-no-setting's "Project": project reads, as-of project reads and the
// project.updated event carry no rank_order, and a project PATCH or PUT that names rank_order
// changes nothing. The as-of read of a project is the event log at a cut, which holds the
// project's project.created and project.updated as they stood then: GET /api/v1/projects and the
// /api/v2 reads keep no history (asOfNoHistory).
func (p *deliveryRankProof) noSettingProject() {
	board := p.board()
	a := board.project("A", 1)
	key := a.cfg.Project
	kept := board.rankRow(key)
	status, patched := dispatchAnswerAs(p.t, a.baseURL, http.MethodPatch, "/api/v2/projects/"+key, map[string]any{"gated_steps": []string{"criteria"}, "rank_order": "priority_first"}, asPerson)
	if status != http.StatusOK {
		p.t.Fatalf("PATCH /api/v2/projects/%s naming rank_order = %d %s", key, status, patched)
	}
	p.noRankOrder("PATCH /api/v2/projects/"+key+" naming rank_order priority_first", patched)
	status, put := dispatchAnswerAs(p.t, a.baseURL, http.MethodPut, "/api/v1/projects/"+key+"/gated-steps", map[string]any{"steps": []string{"criteria", "spec"}, "rank_order": "priority_first"}, asPerson)
	if status != http.StatusOK {
		p.t.Fatalf("PUT /api/v1/projects/%s/gated-steps naming rank_order = %d %s", key, status, put)
	}
	p.noRankOrder("PUT /api/v1/projects/"+key+"/gated-steps naming rank_order priority_first", put)
	if row := board.rankRow(key); row != kept {
		p.t.Fatalf("the writes naming rank_order moved %s's row of project_rank_orders from %s to %s", key, kept, row)
	}
	board.note("%s's row of project_rank_orders holds %s before and after the writes that named rank_order", key, kept)
	for _, path := range []string{"/api/v1/projects", "/api/v2/projects"} {
		status, read := dispatchAnswerAs(p.t, a.baseURL, http.MethodGet, path, nil, asPerson)
		if status != http.StatusOK || !bytes.Contains(read, []byte(key)) {
			p.t.Fatalf("GET %s = %d, want 200 listing %s: %s", path, status, key, read)
		}
		p.noRankOrder("GET "+path, read)
	}
	events := p.projectEvents(a.baseURL, key, "")
	cut := events[len(events)-1].CreatedAt.UTC().Format(time.RFC3339Nano)
	for _, at := range []string{"", cut} {
		read := p.projectEvents(a.baseURL, key, at)
		updated := 0
		for _, event := range read {
			if event.Type == "project.updated" {
				updated++
			}
			p.noRankOrder(fmt.Sprintf("%s %d of %s in GET /api/v1/events/log (as_of %q)", event.Type, event.ID, key, at), event.Payload)
		}
		if updated == 0 {
			p.t.Fatalf("GET /api/v1/events/log (as_of %q) holds no project.updated of %s: %+v", at, key, read)
		}
	}
	js := workflowJetStream(p.t, p.broker)
	stream, err := js.Stream(p.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatal(err)
	}
	subject := "notifications.dispatch.project." + key + ".project.updated"
	last := fmt.Sprintf("dispatch-%d", events[len(events)-1].ID)
	var envelope struct {
		EventID string `json:"event_id"`
		Payload string `json:"payload"`
	}
	testwait.WithinPolling(p.t, 30*time.Second, 100*time.Millisecond, "the envelope of "+last+" on "+subject, func() bool {
		msg, err := stream.GetLastMsgForSubject(p.t.Context(), subject)
		return err == nil && json.Unmarshal(msg.Data, &envelope) == nil && envelope.EventID == last
	})
	p.noRankOrder("the project.updated envelope "+envelope.EventID+" on "+subject, []byte(envelope.Payload))
}

// projectEvents is project's events in GET /api/v1/events/log, at the cut at where it is not "".
func (p *deliveryRankProof) projectEvents(base, project, at string) []rankLogEvent {
	p.t.Helper()
	path := "/api/v1/events/log?limit=1000"
	if at != "" {
		path += "&as_of=" + url.QueryEscape(at)
	}
	status, body := dispatchAnswerAs(p.t, base, http.MethodGet, path, nil, asPerson)
	if status != http.StatusOK {
		p.t.Fatalf("GET %s = %d %s", path, status, body)
	}
	var all []rankLogEvent
	if err := json.Unmarshal(body, &all); err != nil {
		p.t.Fatalf("decode GET %s: %v: %s", path, err, body)
	}
	var events []rankLogEvent
	for _, event := range all {
		if event.Project == project && strings.HasPrefix(event.Type, "project.") {
			events = append(events, event)
		}
	}
	if len(events) == 0 {
		p.t.Fatalf("GET %s holds no project event of %s", path, project)
	}
	return events
}

// noSettingUpgrade is c-no-setting's "Upgrade": a daemon of the reader release's merge runs A
// against the earlier release, which ranks A by priority first, N1 first in the P1 band. Dispatch
// is replaced by the branch's build on the same database, and no input of A's line changes:
// Dispatch records one project.updated for A, and before any slot frees `legion state` shows N2
// first and says board rank alone. Then N2 takes the slot that frees.
func (p *deliveryRankProof) noSettingUpgrade() {
	board := p.earlierBoard()
	a := board.project("A", 1)
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(a)
	a.legionSetting(a.d.base)
	roots := a.newRoots()
	a.priorityLine(roots.n1, roots.n2)
	p.cliLineOf(earlier.legion, a, record.PriorityFirst, roots.n1, roots.n2)
	board.replace(p.branchStamped(), rankSigningKey)
	board.cutover(a)
	p.stillHeld(a.line(roots.n2, roots.n1), roots.holder)
	p.cliLineOf(earlier.legion, a, record.BoardRankAlone, roots.n2, roots.n1)
	if n := board.cutoverEvents(a.cfg.Project); n != 1 {
		p.t.Fatalf("Dispatch recorded %d cutover events for %s, want one", n, a.cfg.Project)
	}
	board.note("Dispatch recorded one project.updated of the cutover for %s", a.cfg.Project)
	a.free(roots.holder, "backlog")
	a.takesSlot(roots.n2, []scratchIssue{roots.n1})
}

// earlierReadsNoOneBoardOrder holds that the project reads of the process at base carry no
// one_board_order.
func (p *deliveryRankProof) earlierReadsNoOneBoardOrder(base, project string) {
	p.t.Helper()
	for _, path := range []string{"/api/v1/projects", "/api/v2/projects"} {
		status, read := dispatchAnswerAs(p.t, base, http.MethodGet, path, nil, asPerson)
		if status != http.StatusOK || !bytes.Contains(read, []byte(project)) {
			p.t.Fatalf("the earlier process's GET %s = %d, want 200 listing %s: %s", path, status, project, read)
		}
		if bytes.Contains(read, []byte("one_board_order")) {
			p.t.Fatalf("the earlier process's GET %s carries one_board_order while two builds serve: %s", path, read)
		}
		shown := regexp.MustCompile(`"rank_order":"[a-z_]*"`).FindAll(read, -1)
		p.note("the earlier process's GET %s carries no one_board_order (its rank_order members: %s)", path, bytes.Join(shown, []byte(", ")))
	}
}

// noSettingRolling is c-no-setting's "Rolling": as the upgrade, but a process of the branch serves
// beside the earlier process. While both serve no cutover is made and the earlier process's project
// reads carry no one_board_order. Once the earlier process stops, the fleet agrees on the branch,
// the cutover stores one_board_order and records A's event, and with no change of A's line `legion
// state` shows N2 first and says board rank alone before any slot frees; then N2 takes the slot.
func (p *deliveryRankProof) noSettingRolling() {
	board := p.earlierBoard()
	a := board.project("A", 1)
	proxy := board.dispatchProxy(nil)
	a.cfg.DispatchURL = proxy.url
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(a)
	a.legionSetting(a.d.base)
	roots := a.newRoots()
	a.priorityLine(roots.n1, roots.n2)
	p.cliLineOf(earlier.legion, a, record.PriorityFirst, roots.n1, roots.n2)
	branch := board.beside(p.branchStamped())
	a.baseURL = branch.base
	// The announcer looks every 5 s (startup.Interval): two looks and more of the branch's process.
	board.noCutover(12*time.Second, board.server.base, a)
	p.earlierReadsNoOneBoardOrder(board.server.base, a.cfg.Project)
	proxy.route(p.t, branch.base)
	board.server.stop()
	board.note("stopped the earlier process; the branch's process at %s serves alone", branch.base)
	board.cutover(a)
	if n := board.cutoverEvents(a.cfg.Project); n != 1 {
		p.t.Fatalf("Dispatch recorded %d cutover events for %s, want one", n, a.cfg.Project)
	}
	p.stillHeld(a.line(roots.n2, roots.n1), roots.holder)
	p.cliLineOf(earlier.legion, a, record.BoardRankAlone, roots.n2, roots.n1)
	a.free(roots.holder, "backlog")
	a.takesSlot(roots.n2, []scratchIssue{roots.n1})
}

// noSettingNoLegionSetting is c-no-setting's "No Legion setting": as the upgrade, for project U,
// whose daemon is of the reader release's merge and which has no Legion setting in Dispatch (no
// row of legion_settings). After the cutover, Dispatch has recorded one project.updated for U, and
// with no change of U's line `legion state` of U's daemon shows N2 first and says board rank alone
// before any slot frees. Then N2 takes the slot that frees. The step reads U's line before it
// counts U's event, so a cutover that records the event only for a project with a Legion setting
// fails the step on U's daemon keeping its priority bands.
func (p *deliveryRankProof) noSettingNoLegionSetting() {
	board := p.earlierBoard()
	u := board.project("U", 1)
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(u)
	roots := u.newRoots()
	u.priorityLine(roots.n1, roots.n2)
	p.cliLineOf(earlier.legion, u, record.PriorityFirst, roots.n1, roots.n2)
	var settings int
	if err := board.pool.QueryRow(p.t.Context(), `select count(*) from legion_settings where project = $1`, u.cfg.Project).Scan(&settings); err != nil {
		p.t.Fatal(err)
	}
	if settings != 0 {
		p.t.Fatalf("%s has %d rows of legion_settings before the cutover, want none", u.cfg.Project, settings)
	}
	board.note("%s has no row of legion_settings before the cutover: no Legion setting in Dispatch", u.cfg.Project)
	board.replace(p.branchStamped(), rankSigningKey)
	board.cutover(u)
	p.stillHeld(u.line(roots.n2, roots.n1), roots.holder)
	p.cliLineOf(earlier.legion, u, record.BoardRankAlone, roots.n2, roots.n1)
	if n := board.cutoverEvents(u.cfg.Project); n != 1 {
		p.t.Fatalf("Dispatch recorded %d cutover events for %s, want one", n, u.cfg.Project)
	}
	board.note("Dispatch recorded one project.updated of the cutover for %s, which has no Legion setting", u.cfg.Project)
	u.free(roots.holder, "backlog")
	u.takesSlot(roots.n2, []scratchIssue{roots.n1})
}

// heldAnswer waits for the answer held hold took and holds that it is a decision of the earlier
// process under priority first ordering order.
func (p *deliveryRankProof) heldAnswer(hold *rankGate, order ...scratchIssue) rankDecisionWire {
	p.t.Helper()
	var held rankExchange
	select {
	case held = <-hold.arrived:
	case <-time.After(testwait.Bounded(p.t, 30*time.Second, 5*time.Second)):
		p.t.Fatal("no Dispatch rank answer reached the proxy's hold")
	}
	decision := rankDecodeDecision(p.t, held)
	if held.status != http.StatusOK || decision.setting() != string(record.PriorityFirst) || !slices.Equal(decision.order(), issueKeys(order)) {
		p.t.Fatalf("the held answer of %s is HTTP %d %s, want a priority-first decision ordering %v", held.upstream, held.status, held.body, issueKeys(order))
	}
	p.note("the proxy holds the earlier process's answer read at %s: rank_order %s, order %v, read set %v", decision.ReadAt.Format(time.RFC3339Nano), decision.setting(), decision.order(), decision.ReadSet.Projects)
	return decision
}

// noSettingEarlyRead is c-no-setting's "Cutover, early read": the proof's proxy holds an answer of
// the earlier process whose snapshot is from before the cutover until the cutover has committed
// and the daemon has applied A's event; the daemon discards it, reads again, and `legion state`
// shows N2 first and says board rank alone. The branch's build replaces the earlier process on its
// port once that answer is held, so the cutover comes at the branch process's first look and the
// daemon's request, whose own bound is 10 s, still waits when the proof lets the answer go.
func (p *deliveryRankProof) noSettingEarlyRead() {
	board := p.earlierBoard()
	a := board.project("A", 1)
	proxy := board.dispatchProxy(nil)
	a.cfg.DispatchURL = proxy.url
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(a)
	a.legionSetting(a.d.base)
	roots := a.newRoots()
	a.priorityLine(roots.n1, roots.n2)
	stamped := p.branchStamped()
	hold := proxy.hold(p.t)
	a.patch(roots.n2.Key, asPerson, map[string]any{"title": "N2: third priority, place 10, retitled"})
	board.note("retitled %s, a change of no rank input, so the daemon reads again", roots.n2.Key)
	held := p.heldAnswer(hold, roots.n1, roots.n2)
	board.replace(stamped, rankSigningKey)
	board.cutover(a)
	event, seq := board.cutoverEventID(a.cfg.Project)
	if read := held.ReadSet.Projects[a.cfg.Project]; read >= seq {
		p.t.Fatalf("the held answer read %s at sequence %d, not before the cutover's %d", a.cfg.Project, read, seq)
	}
	a.applied(event)
	hold.openLive(p.t)
	board.note("let the held answer of %s's sequence %d go after the daemon applied the cutover's event at %d", a.cfg.Project, held.ReadSet.Projects[a.cfg.Project], seq)
	state := a.line(roots.n2, roots.n1)
	p.stillHeld(state, roots.holder)
	p.readAgain(state, held.ReadAt)
	p.cliLineOf(earlier.legion, a, record.BoardRankAlone, roots.n2, roots.n1)
}

// lockedRead waits until a session of the step's database waits on a table lock, pg_locks holding
// its ungranted request of locktype relation, in a statement that reads project_rank_orders: the
// earlier process's rank read behind the cutover's lock of that table.
func (b *rankBoardRig) lockedRead() {
	b.t.Helper()
	var query string
	testwait.WithinPolling(b.t, 30*time.Second, 20*time.Millisecond, "the earlier process's rank read to wait on the cutover's lock", func() bool {
		err := b.pool.QueryRow(b.t.Context(), `select left(query, 160) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("relation")+` and query like '%project_rank_orders%' limit 1`).Scan(&query)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			b.t.Fatal(err)
		}
		return err == nil
	})
	b.note("a session waits on the cutover's lock in: %s", strings.Join(strings.Fields(query), " "))
}

// noSettingCommitRead is c-no-setting's "Cutover, read during the commit": a test hook of the
// branch's build holds the cutover after it recorded A's event and before its transaction commits
// (startup.Deps.BeforeCommit). While it holds, the daemon's rank read reaches the earlier process, whose read
// waits on the cutover's lock of project_rank_orders. The hook lets the cutover commit, and the
// daemon applies A's event: the answer of the read during the hold carries a sequence of A below
// the event's, so the daemon discards it, reads again, and `legion state` shows N2 first and says
// board rank alone before any slot frees.
func (p *deliveryRankProof) noSettingCommitRead() {
	board := p.earlierBoard()
	a := board.project("A", 1)
	proxy := board.dispatchProxy(nil)
	a.cfg.DispatchURL = proxy.url
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(a)
	a.legionSetting(a.d.base)
	roots := a.newRoots()
	a.priorityLine(roots.n1, roots.n2)
	hold := p.t.TempDir()
	branch := board.beside(p.branchStamped(), "DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_RANK_CUTOVER_HOLD="+hold)
	a.baseURL = branch.base
	board.lapse(p.builds.earlierCommit(p.t))
	testwait.WithinPolling(p.t, 60*time.Second, 20*time.Millisecond, "the branch's cutover to reach the proof's hold", func() bool {
		_, err := os.Stat(filepath.Join(hold, "arrived"))
		return err == nil
	})
	board.note("the cutover holds after recording %s's event, before its transaction commits", a.cfg.Project)
	mark := time.Now()
	a.patch(roots.n2.Key, asPerson, map[string]any{"title": "N2: third priority, place 10, retitled"})
	board.note("retitled %s, a change of no rank input, so the daemon reads again", roots.n2.Key)
	board.lockedRead()
	proxy.route(p.t, branch.base)
	if err := os.WriteFile(filepath.Join(hold, "release"), nil, 0o600); err != nil {
		p.t.Fatal(err)
	}
	board.note("let the cutover commit")
	board.cutover(a)
	during := p.answered(proxy, board.server.base, mark)
	if during.status != http.StatusOK {
		p.t.Fatalf("the earlier process answered the read during the hold with HTTP %d %s", during.status, during.body)
	}
	read := rankDecodeDecision(p.t, during)
	event, seq := board.cutoverEventID(a.cfg.Project)
	if at := read.ReadSet.Projects[a.cfg.Project]; at >= seq {
		p.t.Fatalf("the answer of the read during the hold carries %s at sequence %d, not below the cutover event's %d: %s", a.cfg.Project, at, seq, during.body)
	}
	p.note("the answer of the read during the hold: rank_order %s, order %v, %s at sequence %d, below the cutover event's %d", read.setting(), read.order(), a.cfg.Project, read.ReadSet.Projects[a.cfg.Project], seq)
	a.applied(event)
	state := a.line(roots.n2, roots.n1)
	p.stillHeld(state, roots.holder)
	p.readAgain(state, read.ReadAt)
	p.cliLineOf(earlier.legion, a, record.BoardRankAlone, roots.n2, roots.n1)
}

// noRejoin holds that the process of commit, which the step stopped, left no row of the registry:
// it never counted as live again after the proof pruned its row.
func (b *rankBoardRig) noRejoin(server *scratchDispatch, commit string) {
	b.t.Helper()
	var rows int
	if err := b.pool.QueryRow(b.t.Context(), `select count(*) from server_processes where commit = $1`, commit).Scan(&rows); err != nil {
		b.t.Fatal(err)
	}
	if rows != 0 || strings.Contains(server.output.String(), "rejoined the registry") {
		b.t.Fatalf("the earlier process rejoined the registry: %d rows of %s", rows, commit)
	}
	b.note("the earlier process stopped without rejoining the registry")
}

// noSettingLapse is c-no-setting's "Lapse": P and Q rank by priority first under the earlier
// release, and Q's daemon is the reader release's. D2 of P (place 15) is blocked by B2 of Q (place
// 90), and X2 of Q has place 50; Q has no free slot. A branch process serves beside the earlier
// one, whose heartbeat then fails for good while its rank route still answers, and the proof
// prunes its row (lapse). The fleet agrees on the branch, and the cutover is made. Q's daemon's
// first rank read after the cutover reaches the earlier process, which answers no decision. One
// slot of Q frees, and Q's daemon's next rank read reaches the earlier process: it answers no
// decision, and Q's daemon starts nothing. The earlier process stops without rejoining, Q's
// daemon reads again from the branch, and B2 takes Q's slot ahead of X2. No answer of the earlier
// process after the cutover is a decision, so no slot of Q goes by its comparison.
func (p *deliveryRankProof) noSettingLapse() {
	board := p.earlierBoard()
	pp, q := board.project("P", 1), board.project("Q", 1)
	proxy := board.dispatchProxy(nil)
	q.cfg.DispatchURL = proxy.url
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(q)
	q.legionSetting(q.d.base)
	holder := q.putHolder("Occupant of Q's only slot")
	b2 := q.file("B2: Q's prerequisite of D2, place 90", 2, nil)
	x2 := q.file("X2: Q's independent start, place 50", 2, nil)
	d2 := pp.file("D2: P's dependent, place 15", 2, map[string]any{"blocked_by": []string{b2.Key}})
	board.order(d2, x2, b2)
	pp.todo(d2)
	q.todo(b2, x2)
	q.priorityLine(x2, b2)
	p.cliLineOf(earlier.legion, q, record.PriorityFirst, x2, b2)
	branch := board.beside(p.branchStamped())
	pp.baseURL, q.baseURL, pp.cfg.DispatchURL = branch.base, branch.base, branch.base
	pp.boot()
	pp.wait("D2 held by B2 of Q", func(s api.State) bool { return slices.Equal(blockedBy(s, d2.Key), []string{b2.Key}) })
	commit := p.builds.earlierCommit(p.t)
	board.lapse(commit)
	board.cutover(q)
	cut := time.Now()
	refused := p.answered(proxy, board.server.base, cut)
	if refused.status == http.StatusOK {
		p.t.Fatalf("Q's first rank read after the cutover reached the earlier process, which answered a decision: %s", refused.body)
	}
	q.wait("Q's line unread with its one slot held", func(s api.State) bool {
		return s.Admission.Rank != nil && s.Admission.Rank.Unread != nil && slices.Equal(holders(s), []string{holder.Key})
	})
	freed := time.Now()
	q.free(holder, "backlog")
	// The holder leaves its slot once the daemon applies its move; until then the line has no free
	// slot to start from, and a read of the state would show the holder, not a start.
	q.wait("Q's holder to leave its slot", func(s api.State) bool { return !slices.Contains(holders(s), holder.Key) })
	next := p.answered(proxy, board.server.base, freed)
	if next.status == http.StatusOK {
		p.t.Fatalf("Q's rank read after its slot freed reached the earlier process, which answered a decision: %s", next.body)
	}
	state := q.d.state()
	if got := holders(state); len(got) != 0 {
		p.t.Fatalf("Q's daemon started %v from its line with no decision", got)
	}
	p.note("Q's rank read after its slot freed reached the earlier process, which answered HTTP %d %s (the first after the cutover: HTTP %d); Q's daemon starts nothing: active %v, %s",
		next.status, bytes.TrimSpace(next.body), refused.status, state.Admission.Active, rankStateText(state))
	proxy.route(p.t, branch.base)
	board.server.stop()
	board.noRejoin(board.server, commit)
	q.takesSlotWithin(75*time.Second, b2, []scratchIssue{x2})
	p.noDecision(proxy, board.server.base, cut)
	p.note("every answer of the earlier process after the cutover was no decision")
}

// noSettingNewProjectEarlier is c-no-setting's "New project": after the cutover, the earlier
// process creates project R through its own project route, and a daemon of the reader release
// for R asks it for R's decision. It answers no decision, and R's daemon starts nothing until a
// process of this change answers. The earlier process serves beside the branch's from the
// cutover on, so the fleet disagrees and no later look of the announcer writes R's row: R's row
// is what the earlier release's create and the column's default made it.
func (p *deliveryRankProof) noSettingNewProjectEarlier() {
	board := p.stampedBoard(p.unstampedBranch(), rankSigningKey)
	a := board.project("A", 1)
	a.legionSetting("http://" + testport.Refused(p.t))
	board.replace(p.branchStamped(), rankSigningKey)
	board.cutover(a)
	binary, env := p.earlierServer()
	earlier := board.beside(binary, env[1:]...)
	r := board.projectOn(earlier, "R", 1)
	proxy := newRankProxy(p.t, earlier.base, nil)
	r.cfg.DispatchURL = proxy.url
	started := time.Now()
	p.startEarlierDaemon(r)
	n := r.file("N: R's first new root", 2, nil)
	r.todo(n)
	refused := p.answered(proxy, earlier.base, started)
	if refused.status == http.StatusOK {
		p.t.Fatalf("the earlier process answered R's daemon a decision: %s", refused.body)
	}
	state := r.wait("R's line unread with no slot taken", func(s api.State) bool {
		return s.Admission.Rank != nil && s.Admission.Rank.Unread != nil && len(holders(s)) == 0 && slices.Contains(s.Admission.Waiting, n.Key)
	})
	p.note("the earlier process answered R's daemon HTTP %d %s; R's daemon starts nothing: active %v, %s", refused.status, bytes.TrimSpace(refused.body), state.Admission.Active, rankStateText(state))
	if row := board.rankRow(r.cfg.Project); row != "one_board_order" {
		p.t.Fatalf("R's row of project_rank_orders holds %s, want one_board_order from the column's default", row)
	}
	board.note("R's row of project_rank_orders holds one_board_order, the column's default")
	proxy.route(p.t, board.server.base)
	r.takesSlotWithin(75*time.Second, n, nil)
}

// noSettingNewProjectOfThisChange is c-no-setting's "New project of this change": after the
// cutover, the branch's process creates project T through its project route. T's row of
// project_rank_orders holds one_board_order, and the earlier process answers no decision for T.
// The earlier process serves beside the branch's from the cutover on, as in the step before.
func (p *deliveryRankProof) noSettingNewProjectOfThisChange() {
	board := p.stampedBoard(p.unstampedBranch(), rankSigningKey)
	a := board.project("A", 1)
	a.legionSetting("http://" + testport.Refused(p.t))
	board.replace(p.branchStamped(), rankSigningKey)
	board.cutover(a)
	binary, env := p.earlierServer()
	earlier := board.beside(binary, env[1:]...)
	tt := board.project("T", 1)
	n := tt.file("N: T's first new root", 2, nil)
	status, body := p.earlierRanks(earlier.base, tt.cfg.Project, n)
	if status == http.StatusOK {
		p.t.Fatalf("the earlier process answered a decision for T: %s", body)
	}
	p.note("the earlier process answers T's decision with HTTP %d %s", status, bytes.TrimSpace(body))
	if row := board.rankRow(tt.cfg.Project); row != "one_board_order" {
		p.t.Fatalf("T's row of project_rank_orders holds %s, want one_board_order", row)
	}
	board.note("T's row of project_rank_orders holds one_board_order")
}

// noSettingOldProject is c-no-setting's "Old project": project S has no row of project_rank_orders
// before the cutover, as a project created before the release that stores the setting in a table
// has none, which the step makes by deleting the row the earlier release's create inserted. After
// the cutover, S's row holds one_board_order, and the earlier process answers no decision for S.
func (p *deliveryRankProof) noSettingOldProject() {
	board := p.earlierBoard()
	s := board.project("S", 1)
	if _, err := board.pool.Exec(p.t.Context(), `delete from project_rank_orders where project_key = $1`, s.cfg.Project); err != nil {
		p.t.Fatal(err)
	}
	board.note("deleted S's row of project_rank_orders, as a project created before the release that stores the setting in a table has none")
	n := s.file("N: S's first new root", 2, nil)
	status, body := p.earlierRanks(board.server.base, s.cfg.Project, n)
	if status != http.StatusOK {
		p.t.Fatalf("before the cutover the earlier process answered S's decision with HTTP %d %s, want one", status, body)
	}
	p.note("before the cutover the earlier process answers S's decision: %s", bytes.TrimSpace(body))
	board.beside(p.branchStamped())
	board.lapse(p.builds.earlierCommit(p.t))
	board.cutover()
	status, body = p.earlierRanks(board.server.base, s.cfg.Project, n)
	if status == http.StatusOK {
		p.t.Fatalf("after the cutover the earlier process answered a decision for S: %s", body)
	}
	p.note("after the cutover the earlier process answers S's decision with HTTP %d %s", status, bytes.TrimSpace(body))
	if row := board.rankRow(s.cfg.Project); row != "one_board_order" {
		p.t.Fatalf("S's row of project_rank_orders holds %s after the cutover, want one_board_order", row)
	}
	board.note("S's row of project_rank_orders holds one_board_order")
}

// rankLeaseNamespace is the first key of every lease of Dispatch (duty's leaseNamespace, "LOOP").
const rankLeaseNamespace = 0x4C4F4F50

// holdWindowLease takes the merge window's lease, duty's session-level two-key advisory lock, on a
// connection of the proof's own, as another process's long pass holds it, and answers its
// release: no process's window pass runs meanwhile.
func (b *rankBoardRig) holdWindowLease() func() {
	b.t.Helper()
	conn, err := pgx.Connect(b.t.Context(), b.server.database)
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := conn.Exec(b.t.Context(), `select pg_advisory_lock($1, hashtext('merge-window'))`, rankLeaseNamespace); err != nil {
		b.t.Fatal(err)
	}
	b.note("the proof holds the merge-window lease")
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = conn.Close(context.Background())
		b.note("the proof gave the merge-window lease back")
	}
	b.t.Cleanup(release)
	return release
}

// windowLeaseFree waits until the proof can take the merge window's lease on a connection of its
// own, which it can only while no process holds it, and gives it back at once.
func (b *rankBoardRig) windowLeaseFree(what string) {
	b.t.Helper()
	conn, err := pgx.Connect(b.t.Context(), b.server.database)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	bound := testwait.Bounded(b.t, 30*time.Second, 5*time.Second)
	var holders string
	if !testwait.Holds(bound, 100*time.Millisecond, func() bool {
		var took bool
		if err := conn.QueryRow(b.t.Context(), `select pg_try_advisory_lock($1, hashtext('merge-window'))`, rankLeaseNamespace).Scan(&took); err != nil {
			b.t.Fatal(err)
		}
		if took {
			if _, err := conn.Exec(b.t.Context(), `select pg_advisory_unlock($1, hashtext('merge-window'))`, rankLeaseNamespace); err != nil {
				b.t.Fatal(err)
			}
			return true
		}
		if err := conn.QueryRow(b.t.Context(), `select coalesce(string_agg(format('pid %s application %s started %s', a.pid, a.application_name, a.backend_start), '; '), 'no session')
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where l.locktype = 'advisory' and l.granted and l.objsubid = 2
				and l.classid = $1::bigint::oid and l.objid = hashtext('merge-window')::oid`, rankLeaseNamespace).Scan(&holders); err != nil {
			holders = "unreadable: " + err.Error()
		}
		return false
	}) {
		b.t.Fatalf("waited %s for the proof to take the merge-window lease, which shows that %s: the lease is held by %s", bound, what, holders)
	}
	b.note("%s: the proof took the merge-window lease and gave it back", what)
}

// rankStandDown is the line the earlier release's evaluator logs when a pass stands down on a
// setting it cannot read (mergewindow's settingsReadable).
const rankStandDown = "the pass stands down"

// noSettingWindowStandDown is c-no-setting's "Window": after the cutover, the pruned earlier
// process takes the merge-window lease. Ready pull requests of W5 of P (P1, place 60) and W6 of Q
// (P3, place 40) conflict. The earlier process's pass posts no verdict and gives the lease back.
// The branch process's pass then holds W5, names W6, and posts no success for W5 at any point
// after the cutover. The proof holds the lease until the cutover, so the earlier process's first
// pass is after it. Once that pass has stood down and the lease is free, the roll ends: the
// earlier process stops, and the branch process's window turns on and judges once its own
// complete read has recorded the review rules of the base (rollTo).
func (p *deliveryRankProof) noSettingWindowStandDown() {
	binary, env := p.earlierServer()
	board, win := p.windowBoardOf(binary, env)
	pp, q := board.project("P", 1), board.project("Q", 1)
	w5 := pp.file("W5: first priority, place 60", 1, nil)
	w6 := q.file("W6: third priority, place 40", 3, nil)
	board.order(w6, w5)
	pr5 := win.open(1, w5, win.commit(win.base, "W5 edits s", map[string]string{"s.txt": "w5\n"}), "main", nil)
	pr6 := win.open(2, w6, win.commit(win.base, "W6 edits s", map[string]string{"s.txt": "w6\n"}), "main", nil)
	release := board.holdWindowLease()
	win.on()
	branch := board.beside(p.branchStamped())
	board.lapse(p.builds.earlierCommit(p.t))
	board.cutover()
	mark, before := win.github.count(), strings.Count(board.server.output.String(), rankStandDown)
	release()
	testwait.WithinPolling(p.t, 60*time.Second, 100*time.Millisecond, "the earlier process's first window pass after the cutover", func() bool {
		return strings.Count(board.server.output.String(), rankStandDown) > before || win.github.count() > mark
	})
	if posted := win.github.since(mark); len(posted) != 0 {
		p.t.Fatalf("the earlier process's window pass after the cutover posted %d runs: %+v", len(posted), posted)
	}
	board.note("the earlier process's window pass after the cutover stood down and posted nothing")
	board.windowLeaseFree("the earlier process gave the merge-window lease back after its pass stood down")
	win.rollTo(branch)
	win.verdicts("W5 held by W6, and W6 not held by W5", func(v map[int]rankVerdict) bool { return v[1].held(2) && v[2].free() }, pr5, pr6)
	for _, run := range win.github.created(pr5.Head) {
		if run.Conclusion == "success" {
			p.t.Fatalf("W5's head got a success after the cutover: %+v", run)
		}
	}
	board.note("no run at W5's head is a success")
}

// rankPrepared is a verdict of the held pass of the earlier release, as its hook wrote it.
type rankPrepared struct {
	Head, Conclusion, Title string
}

// noSettingWindowInFlight is c-no-setting's "Window in flight": a test hook of the earlier release
// (earlierHeld) holds a pass of the earlier process after it read the settings and judged, before
// it posts. That pass has prepared runs for two heads, X (P1, place 40) and Y (P3, place 30) of A,
// at each of which the earlier rule (priority first) and R1 (board order) differ. The cutover
// commits while the pass is held, and then the hook lets it go: it posts no more runs than it
// prepared, and its next pass, which the cutover's project.updated of A wakes, posts nothing. Then
// the roll ends: the earlier process stops, and the branch process's window turns on. Once its own
// complete read has recorded the review rules of the base (rollTo), it posts the verdict of R1 over
// both heads within rankWindowWait, and no run it posts at X's head is a success.
func (p *deliveryRankProof) noSettingWindowInFlight() {
	hold := p.t.TempDir()
	board, win := p.windowBoardOf(p.earlierHeld(), []string{rankSigningKey})
	a := board.project("A", 1)
	a.legionSetting("http://" + testport.Refused(p.t))
	x := a.file("X: first priority, place 40", 1, nil)
	y := a.file("Y: third priority, place 30", 3, nil)
	board.order(y, x)
	prX := win.open(1, x, win.commit(win.base, "X edits s", map[string]string{"s.txt": "x\n"}), "main", nil)
	prY := win.open(2, y, win.commit(win.base, "Y edits s", map[string]string{"s.txt": "y\n"}), "main", nil)
	// The hook lets its pass go after three minutes whether or not the proof released it, and the
	// branch's first build can take longer, so the build comes before the hold.
	branchBinary := p.branchStamped()
	win.on("DELIVERY_RANK_WINDOW_HOLD=" + hold)
	var prepared []rankPrepared
	testwait.WithinPolling(p.t, 90*time.Second, 50*time.Millisecond, "the earlier process's window pass to reach the proof's hold", func() bool {
		raw, err := os.ReadFile(filepath.Join(hold, "arrived"))
		return err == nil && json.Unmarshal(raw, &prepared) == nil
	})
	verdict := map[string]rankPrepared{}
	for _, v := range prepared {
		verdict[v.Head] = v
	}
	if verdict[prX.Head].Conclusion != "success" || verdict[prY.Head].Title != "Held by #1" {
		p.t.Fatalf("the held pass prepared %+v, want X's head a success and Y's held by #1, where R1 holds X for Y", prepared)
	}
	armed := win.github.count()
	board.note("the earlier process's pass holds before it posts, having prepared %+v", prepared)
	branch := board.beside(branchBinary)
	board.lapse(p.builds.earlierCommit(p.t))
	board.cutover(a)
	mark, before := win.github.count(), strings.Count(board.server.output.String(), rankStandDown)
	if mark != armed {
		p.t.Fatalf("the held pass posted %d runs before the proof let it go: %+v", mark-armed, win.github.since(armed))
	}
	if err := os.WriteFile(filepath.Join(hold, "release"), nil, 0o600); err != nil {
		p.t.Fatal(err)
	}
	board.note("let the held pass go after the cutover")
	testwait.WithinPolling(p.t, 60*time.Second, 100*time.Millisecond, "the earlier process's next window pass to stand down", func() bool {
		return strings.Count(board.server.output.String(), rankStandDown) > before
	})
	posted := win.github.since(mark)
	if len(posted) == 0 || len(posted) > len(prepared) {
		p.t.Fatalf("after the cutover the earlier process posted %d runs, want one or more and no more than the %d it prepared: %+v", len(posted), len(prepared), posted)
	}
	for _, run := range posted {
		if v, ok := verdict[run.Head]; !ok || v.Conclusion != run.Conclusion || v.Title != run.Title {
			p.t.Fatalf("after the cutover the earlier process posted %+v, which it had not prepared: %+v", run, prepared)
		}
	}
	board.note("the held pass posted %d runs, each one it prepared, and its next pass stood down posting nothing", len(posted))
	mark = win.github.count()
	win.rollTo(branch)
	win.verdicts("Y not held, and X held by Y", func(v map[int]rankVerdict) bool { return v[2].free() && v[1].held(2) }, prX, prY)
	for _, run := range win.github.since(mark) {
		if run.Head == prX.Head && run.Conclusion == "success" {
			p.t.Fatalf("the branch's window posted X's head a success: %+v", run)
		}
	}
	board.note("no run the branch's window posted at X's head is a success")
}

// projectsSchema is the catalog of projects: its columns with their types, nullability and
// defaults, its constraints, indexes and triggers.
func (b *rankBoardRig) projectsSchema() string {
	b.t.Helper()
	var schema string
	if err := b.pool.QueryRow(b.t.Context(), `
		select string_agg(item, E'\n' order by item) from (
			select format('column %s %s %s %s', a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull, coalesce(pg_get_expr(d.adbin, d.adrelid), ''))
			from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = 'projects'::regclass and a.attnum > 0 and not a.attisdropped
			union all select format('constraint %s %s', conname, pg_get_constraintdef(oid)) from pg_constraint where conrelid = 'projects'::regclass
			union all select format('index %s', pg_get_indexdef(indexrelid)) from pg_index where indrelid = 'projects'::regclass
			union all select format('trigger %s', pg_get_triggerdef(oid)) from pg_trigger where tgrelid = 'projects'::regclass and not tgisinternal
		) catalog(item)`).Scan(&schema); err != nil {
		b.t.Fatal(err)
	}
	return schema
}

// rankTwoBuildsTest is the repository's two-build test of the cutover, and the next three are its
// migration controls (cmd/dispatch/twobuild_delivery_rank_migrations_test.go).
const (
	rankTwoBuildsTest                = "TestTheDeliveryRankCutoverWaitsForTheRollAndARollbackRanksByBoardRankAlone"
	rankMigrationRunnerControlTest   = "TestTheDeliveryRankMigrationRunnerControlNamesTheProjectsLock"
	rankConditionalProjectsWriteTest = "TestTheDeliveryRankForwardReadFindsAConditionalProjectsWrite"
	rankZeroRowForeignKeyWriteTest   = "TestTheDeliveryRankForwardReadFindsAZeroRowForeignKeyWrite"
)

// noSettingTwoBuilds is c-no-setting's "Two builds". The release before this change and the
// release of this change serve one database side by side through the repository's two-build test
// (cmd/dispatch/twobuild_delivery_rank_cutover_test.go), whose previous build is the earlier
// release (DISPATCH_PREVIOUS_BUILD): before the cutover the earlier release's project reads and
// rank route keep working, after it its project reads still work and its rank route answers no
// decision, and after the rollback script it serves alone and answers board_rank_alone. Then the
// step's own database, migrated by the earlier release: the cutover changes no schema of projects,
// and after the rollback the earlier release's rank route answers board_rank_alone for A and
// `legion state` of A, whose daemon of the reader release did not restart, says board rank alone.
// The two-build test also applies the actual pending migrations while another session holds
// projects EXCLUSIVE, reads their forward files for data-dependent locks, and runs the three
// controls that distinguish those checks.
func (p *deliveryRankProof) noSettingTwoBuilds() {
	t := p.t
	dir := p.earlierBuild()
	started := time.Now()
	tests := []string{
		rankTwoBuildsTest,
		rankMigrationRunnerControlTest,
		rankConditionalProjectsWriteTest,
		rankZeroRowForeignKeyWriteTest,
	}
	pattern := "^(" + strings.Join(tests, "|") + ")$"
	test := exec.CommandContext(t.Context(), "go", "test", "-tags", "twobuild", "-count=1", "-timeout", "15m", "-v", "-run", pattern, "./cmd/dispatch")
	test.Dir = filepath.Join(p.root, "packages/envoy")
	// The test database's DSN goes in the environment alone, so a failure line names no credential.
	test.Env = append(os.Environ(), "DISPATCH_PREVIOUS_BUILD="+dir, "DISPATCH_TEST_DATABASE_URL="+os.Getenv("LEGION_TEST_PG_DSN"))
	raw, err := testgo.Output(test)
	out := string(raw)
	if err != nil {
		t.Fatalf("go test -tags twobuild -run %s ./cmd/dispatch with DISPATCH_PREVIOUS_BUILD=%s: %v", pattern, dir, err)
	}
	for _, name := range tests {
		if !strings.Contains(out, "--- PASS: "+name+" (") {
			t.Fatalf("the two-build run printed no PASS line for %s:\n%s", name, out)
		}
	}
	if !strings.Contains(out, "ranks each project by its stored setting, which its project list shows as rank_order: true") {
		t.Fatalf("the two-build test's previous build is not one that ranks by the stored setting:\n%s", out)
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, "twobuild_delivery_rank_") || strings.HasPrefix(line, "--- PASS") {
			p.note("two-build test: %s", strings.TrimSpace(line))
		}
	}
	p.note("go test -tags twobuild -run %s with DISPATCH_PREVIOUS_BUILD=%s passed in %s", pattern, dir, time.Since(started).Round(time.Millisecond))

	board := p.earlierBoard()
	binary, env := p.earlierServer()
	a := board.project("A", 1)
	earlier := p.earlierDaemon()
	p.startEarlierDaemon(a)
	a.legionSetting(a.d.base)
	roots := a.newRoots()
	a.priorityLine(roots.n1, roots.n2)
	board.server.stop()
	schema := board.projectsSchema()
	board.replace(p.branchStamped(), rankSigningKey)
	board.cutover(a)
	if after := board.projectsSchema(); after != schema {
		t.Fatalf("the cutover changed the schema of projects:\nbefore:\n%s\nafter:\n%s", schema, after)
	}
	board.note("the schema of projects is the same before the branch's migration and after the cutover")
	p.stillHeld(a.line(roots.n2, roots.n1), roots.holder)
	before := a.d.state().Daemon

	board.server.stop()
	down, err := os.ReadFile(filepath.Join(p.root, "packages/envoy/internal/dispatch/store/migrations/20261207062052_project_rank_orders_one_board_order.down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := board.pool.Exec(t.Context(), string(down)); err != nil {
		t.Fatalf("run the widening migration's rollback script: %v", err)
	}
	var others []string
	if err := board.pool.QueryRow(t.Context(), `select coalesce(array_agg(p.key order by p.key), '{}') from projects p
		left join project_rank_orders r on r.project_key = p.key where r.rank_order is distinct from 'board_rank_alone'`).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if len(others) != 0 {
		t.Fatalf("after the rollback script these projects have no row holding board_rank_alone: %v", others)
	}
	board.note("ran 20261207062052's rollback script: every project's row holds board_rank_alone")
	board.server.binary, board.server.env = binary, env
	board.server.start()
	board.note("the earlier release serves the database alone again at %s", board.server.base)
	status, body := p.earlierRanks(board.server.base, a.cfg.Project, roots.n2, roots.n1)
	var answer rankDecisionWire
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.setting() != string(record.BoardRankAlone) {
		t.Fatalf("after the rollback the earlier release's rank route answered A's decision with HTTP %d %s, want board_rank_alone", status, body)
	}
	p.note("after the rollback the earlier release's rank route answers A's decision: rank_order %s, order %v", answer.setting(), answer.order())
	rolled := time.Now()
	a.patch(roots.n2.Key, asPerson, map[string]any{"title": "N2: third priority, place 10, retitled"})
	board.note("retitled %s, a change of no rank input, so the daemon reads again from the earlier release", roots.n2.Key)
	state := a.wait("a decision of the earlier release under board rank alone", func(s api.State) bool {
		return rankCurrent(s, roots.n2.Key, roots.n1.Key) && s.Admission.Rank.ReadAt.After(rolled)
	})
	p.stillHeld(state, roots.holder)
	if state.Daemon.Boots != before.Boots || !state.Daemon.StartedAt.Equal(before.StartedAt) {
		t.Fatalf("the daemon restarted: boots %d started %s, then boots %d started %s", before.Boots, before.StartedAt, state.Daemon.Boots, state.Daemon.StartedAt)
	}
	p.cliLineOf(earlier.legion, a, record.BoardRankAlone, roots.n2, roots.n1)
	p.note("the daemon of %s, started at %s and never restarted, says board rank alone", a.cfg.Project, state.Daemon.StartedAt.Format(time.RFC3339Nano))
}
