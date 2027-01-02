//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live/livetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	movedSessions = 21_700
	offersLegacy  = "BROKER_NATS_SESSION_PROFILES=legacy"
)

type lostPath struct {
	*moveStand
	hub      *livetest.Hub
	login    pathSession
	path     string
	place    int
	transfer string
}

type restoreStand struct {
	*moveStand
	operator, log string
	lost          []*lostPath
}

func newRestoreStand(t *testing.T, stand *moveStand) *restoreStand {
	t.Helper()
	s := &restoreStand{moveStand: stand, operator: filepath.Join(t.TempDir(), "operator")}
	if err := os.WriteFile(s.operator, []byte(s.operatorToken(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	log, err := s.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	s.log = log.Config.Metadata[bus.StreamIDMetadataKey]
	return s
}

func (s *restoreStand) at(id string) *livetest.Hub {
	return (&livetest.Hub{URL: s.moveStand.hub, Admin: s.admin, JS: s.js}).Of(id)
}

func (s *restoreStand) loses(t *testing.T, name, path string, place int, transfer string) *lostPath {
	t.Helper()
	l := &lostPath{moveStand: s.moveStand, hub: s.at("ses_" + name), path: path, place: place, transfer: transfer}
	l.login = s.session(t, l.hub.ID)
	s.lost = append(s.lost, l)
	return l
}

func (l *lostPath) movedAtTheSignIn(t *testing.T) *lostPath {
	t.Helper()
	l.login.requireAdmittedOn(t, string(native.SideLegacy))
	l.move(t, l.hub.ID, pathAsked{Transfer: l.transfer, From: string(native.SideLegacy), To: l.path})
	return l
}

func closedRecord(t *testing.T, log, session, transfer string, side native.Side, place uint64) []byte {
	t.Helper()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	record, err := native.EncodeTransfer(native.Transfer{
		State: native.TransferClosed, SessionID: session, TransferID: transfer, To: side, OpenedAt: at, Run: transfer, Log: log,
		Change: &native.TransferChange{
			TransferID: transfer, Place: place, Link: strings.Repeat("a", 64), At: at, Side: side,
			Start: &native.TransferStart{Seq: 1, Source: native.StartSourceServer, Log: log, Topics: []string{"notifications.team." + session}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (l *lostPath) hasARecord(t *testing.T, log string) *lostPath {
	t.Helper()
	l.hub.Put(t, native.TransfersBucket, closedRecord(t, log, l.hub.ID, l.transfer, native.Side(l.path), uint64(l.place)))
	return l
}

func changeFromTheLog(sessionID string, place uint64, to native.Side) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "envoy change from the log\n%s\n%d\n%s", sessionID, place, to))
	return hex.EncodeToString(sum[:16])
}

func (l *lostPath) hasItsPath(t *testing.T) {
	t.Helper()
	answer := l.readPath(t, l.brokers[0], l.hub.ID)
	changes, _ := answer["changes"].([]any)
	var newest map[string]any
	if len(changes) > 0 {
		newest, _ = changes[len(changes)-1].(map[string]any)
	}
	place, _ := newest["place"].(float64)
	transfer, _ := newest["transfer"].(string)
	if answer["path"] != l.path || int(place) != l.place || l.transfer != "" && transfer != l.transfer {
		t.Errorf("the service says of %s %v, want %s with the number %d and the id %q", l.hub.ID, answer, l.path, l.place, l.transfer)
	}
}

type allRun struct {
	command     *exec.Cmd
	out, errout bytes.Buffer
	began       time.Time
}

func (s *restoreStand) startsAll(t *testing.T) *allRun {
	t.Helper()
	return s.starts(t, s.signIn, "--all")
}

func (s *restoreStand) starts(t *testing.T, signIn string, repaired ...string) *allRun {
	t.Helper()
	r := &allRun{began: time.Now()}
	r.command = exec.CommandContext(t.Context(), cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"}),
		append(append([]string{"session", "repair"}, repaired...), "--servers", s.moveStand.hub, "--sign-in-url", signIn, "--token-file", s.token, "--operator-token-file", s.operator)...)
	r.command.Stdout, r.command.Stderr = &r.out, &r.errout
	if err := r.command.Start(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *allRun) end(t *testing.T) (result string, code int, took time.Duration) {
	t.Helper()
	_ = r.command.Wait()
	took = time.Since(r.began)
	t.Logf("exit %d after %s\n%s%s", r.command.ProcessState.ExitCode(), took, r.errout.String(), r.out.String())
	return r.out.String(), r.command.ProcessState.ExitCode(), took
}

func (s *restoreStand) repairsAll(t *testing.T) (result string, code int, took time.Duration) {
	t.Helper()
	return s.startsAll(t).end(t)
}

func (s *restoreStand) leavesUnanswered(session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unanswered = session
}

func TestEverySessionGetsItsPathAfterARestore(t *testing.T) {
	t.Parallel()
	for _, older := range []bool{false, true} {
		t.Run(map[bool]string{false: "an empty database", true: "an older database"}[older], func(t *testing.T) {
			t.Parallel()
			everySessionGetsItsPath(t, older)
		})
	}
	t.Run("every session of ten times today's use", func(t *testing.T) {
		t.Parallel()
		manySessionsGetTheirPaths(t)
	})
}

func everySessionGetsItsPath(t *testing.T, older bool) {
	s := newRestoreStand(t, newMoveStandOnThreeServers(t))
	if !older {
		s.copyPathTables(t, false)
	}
	never, goesBack := s.mover(t, "never moved"), s.loses(t, "goes_back", "native", 1, moveID(6)).movedAtTheSignIn(t).hasARecord(t, s.log)
	back := s.moverOf(goesBack.login)
	if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), `update session_path_changes set from_path_ends = now() where session = $1`, back.id); err != nil {
		t.Fatal(err)
	}
	goesBack.hub.KeepsLists(t)
	newSide := goesBack.hub.NewSide(t, s.log)
	newSide.SessionRecords(t)
	newSide.Draws("", 0)

	s.loses(t, "moved_before_the_backup", "native", 1, moveID(1)).movedAtTheSignIn(t).hasARecord(t, s.log)
	laterWord := s.loses(t, "has_a_later_word", "native", 1, moveID(2)).movedAtTheSignIn(t).hasARecord(t, s.log)
	if older {
		s.copyPathTables(t, false)
		if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), `update backup_of_session_paths set path = 'a-later-word' where session = $1`, laterWord.hub.ID); err != nil {
			t.Fatal(err)
		}
	}

	s.loses(t, "moved_after_the_backup", "native", 1, moveID(3)).hasARecord(t, s.log)
	silent := s.loses(t, "gets_no_answer", "native", 1, moveID(4)).hasARecord(t, s.log)
	first, second, third := uint64(1), uint64(2), uint64(3)
	states := func(l *lostPath, count, after uint64, list listentry.List) uint64 {
		newSide.Hub, list.Topics = l.hub, []string{l.hub.Follows}
		return newSide.States(count, after, list)
	}
	byLog := s.loses(t, "moved_again", "native", 3, "")
	byLog.transfer = changeFromTheLog(byLog.hub.ID, 3, native.SideNative)
	byLog.hub.Put(t, native.TransfersBucket, closedRecord(t, s.log, byLog.hub.ID, moveID(5), native.SideLegacy, 2))
	states(byLog, 1, 0, listentry.List{CameBy: &third, From: &listentry.Position{LogID: newSide.LogName(), LogSeq: 1}})
	listed := s.loses(t, "began_on_native", "native", 0, "")
	states(listed, 1, 0, listentry.List{})
	damaged := s.loses(t, "has_a_damaged_record", "native", 1, "")
	damaged.transfer = changeFromTheLog(damaged.hub.ID, 1, native.SideNative)
	damaged.hub.Put(t, native.TransfersBucket, []byte(livetest.Words))
	states(damaged, 1, 0, listentry.List{CameBy: &first, From: &listentry.Position{LogID: newSide.LogName(), LogSeq: 1}})

	newSide.Hub = goesBack.hub
	list := newSide.States(1, 0, listentry.List{Topics: []string{back.follows}, CameBy: &first, From: &listentry.Position{LogID: newSide.LogName(), LogSeq: 1}})
	newSide.ServesSince(list, back.mail(t, "finished on native"), back.mail(t, "waits for the way back"))
	newSide.EndsItsList(list, func() {})
	back.to = "legacy"
	back.isKilledAtRequest(t, 3, false)
	record, _ := back.record(t)
	if record.State != native.TransferOpen || record.Change == nil || record.Change.Side != native.SideLegacy || record.Change.Place != second {
		t.Fatalf("the killed way back left %+v with %+v", record, record.Change)
	}
	goesBack.path, goesBack.place, goesBack.transfer = "legacy", 2, record.TransferID

	s.start(t, []string{restores}, []string{restores})
	s.copyPathTables(t, true)
	s.leavesUnanswered(silent.hub.ID)
	if result, code, _ := s.repairsAll(t); code != sessionmove.ExitOpen || !strings.Contains(result, fmt.Sprintf("set and read back: %d of %d. Left: 1. Run the same command again.\n  left %s: no answer", len(s.lost)-1, len(s.lost), silent.hub.ID)) {
		t.Fatalf("with one request unanswered the run ended with %d and\n%s", code, result)
	}
	s.leavesUnanswered("")
	if result, code, _ := s.repairsAll(t); code != sessionmove.ExitOpen || !strings.Contains(result, fmt.Sprintf("set and read back: %d of %d. None left.\n", len(s.lost), len(s.lost))) {
		t.Fatalf("the second run ended with %d and\n%s", code, result)
	}
	for _, l := range s.lost {
		l.hasItsPath(t)
	}
	if answer := s.readPath(t, s.brokers[0], never.id); older != (answer["path"] == "legacy") {
		t.Errorf("the service says of %s, which never moved, %v", never.id, answer)
	}

	s.start(t, []string{offersLegacy}, []string{offersLegacy})
	run := s.startsAll(t)
	testwait.Until(t, "the way back to close", func() (native.Transfer, bool) {
		record, _ := back.record(t)
		return record, record.State == native.TransferClosed && record.Change.Side == native.SideLegacy && record.Change.Place == second
	})
	back.client = listenertest.StartStandIn(t, s.admin, back.id, listenertest.Done)
	back.servedOnLegacy(t, "waits for the way back")
	never.mail(t, "after the restore")
	never.servedOnLegacy(t, "after the restore")
	for _, l := range s.lost {
		l.hasItsPath(t)
		l.login.requireAdmittedOn(t, l.path)
	}
	if result, code, _ := run.end(t); code != sessionmove.ExitDone || !strings.HasPrefix(result, "repaired: 3 records") || !strings.Contains(result, "Nothing is left.\n") {
		t.Fatalf("the run once sessions may sign in ended with %d and\n%s", code, result)
	}
	for _, l := range []*lostPath{byLog, damaged} {
		record, err := s.recordOf(l.hub.ID)
		if err != nil || record.State != native.TransferClosed || record.Change == nil || record.Change.Side != native.SideNative || int(record.Change.Place) != l.place || record.Change.TransferID != l.transfer {
			t.Errorf("the record of %s is %+v with %+v, %v, want the id %s", l.hub.ID, record, record.Change, err, l.transfer)
		}
	}
}

func (s *restoreStand) listed(t *testing.T, name string) (m *realMover, link string, list []string) {
	t.Helper()
	m = s.mover(t, name)
	if _, err := s.js.Publish(movesRecords+m.id, []byte(livetest.Words)); err != nil {
		t.Fatal(err)
	}
	path, link, _ := m.state(t)
	return m, link, []string{m.id, "--at-path", path, "--at-link-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(link)))}
}

func (s *restoreStand) carriesChanges(t *testing.T, carry func(next http.Handler, w http.ResponseWriter, r *http.Request)) (signIn string) {
	t.Helper()
	next := http.HandlerFunc(s.carry)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			carry(next, w, r)
			return
		}
		next(w, r)
	}))
	t.Cleanup(service.Close)
	return service.URL
}

func TestTheSameListReplacesOneLinkWithTheRealSignIn(t *testing.T) {
	t.Parallel()
	s := newRestoreStand(t, newMoveStand(t))
	requireEnd := func(run *allRun, code int, begins, reason string, links ...string) {
		t.Helper()
		said, exit, _ := run.end(t)
		if exit != code || !strings.HasPrefix(said, begins) || !strings.Contains(said, reason) {
			t.Errorf("the repair ended with %d and\n%s\nwant %d, %q and %q", exit, said, code, begins, reason)
		}
		for _, link := range links {
			if strings.Contains(said+run.errout.String(), link) {
				t.Errorf("the output names the link %s", link)
			}
		}
	}

	m, before, list := s.listed(t, "its answer is lost")
	loses := s.carriesChanges(t, func(next http.Handler, _ http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(httptest.NewRecorder(), r)
		panic(http.ErrAbortHandler)
	})
	first := s.starts(t, loses, list...)
	requireEnd(first, sessionmove.ExitRefused, "refused: ", "The path may have a new link, and no record was written.\n  link_unanswered: ", before)
	_, given, _ := m.state(t)
	if given == before {
		t.Error("the first request has given no new link")
	}
	requireEnd(s.starts(t, s.signIn, list...), sessionmove.ExitRefused, "refused: ", "Nothing was written.\n  not_as_listed: ", before, given)
	if path, link, changes := m.state(t); path != "legacy" || link != given || changes != 0 {
		t.Errorf("after the same list again the path is %s with the link %s and %d changes, want legacy with %s and no change", path, link, changes, given)
	}

	m, before, list = s.listed(t, "its request is under way")
	held, release, answered := make(chan struct{}), make(chan struct{}), httptest.NewRecorder()
	holds := s.carriesChanges(t, func(next http.Handler, _ http.ResponseWriter, r *http.Request) {
		close(held)
		<-release
		next.ServeHTTP(answered, r.WithContext(context.WithoutCancel(r.Context())))
		panic(http.ErrAbortHandler)
	})
	first = s.starts(t, holds, list...)
	<-held
	requireEnd(s.starts(t, s.signIn, list...), sessionmove.ExitDone, "repaired: legacy serves "+m.id+". ", "", before)
	_, given, _ = m.state(t)
	close(release)
	requireEnd(first, sessionmove.ExitRefused, "refused: ", "  link_unanswered: ", before, given)
	if _, link, changes := m.state(t); given == before || link != given || changes != 0 || answered.Code != http.StatusConflict {
		t.Errorf("the first request was answered with %d after the second one, and the link is %s after %d changes, want 409 and %s", answered.Code, link, changes, given)
	}
	m.mail(t, "after the repair")
	m.servedOnLegacy(t, "after the repair")
}

func (s *restoreStand) recordOf(id string) (native.Transfer, error) {
	stored, err := s.js.GetLastMsg("KV_"+native.TransfersBucket, movesRecords+id)
	if err != nil {
		return native.Transfer{}, err
	}
	return native.DecodeTransfer(stored.Data)
}

func (m *realMover) servedOnLegacy(t *testing.T, hears string) {
	t.Helper()
	m.login.requireAdmittedOn(t, "legacy")
	testwait.Until(t, "the listener to serve "+m.id, func() (string, bool) {
		answer := m.registers(t)
		return answer.body, answer.status == http.StatusOK
	})
	m.hears(t, hears)
}

func manySessionsGetTheirPaths(t *testing.T) {
	s := newRestoreStand(t, newMoveStand(t))
	s.at("").KeepsLists(t)
	s.copyPathTables(t, false)
	for i := range movedSessions {
		id := fmt.Sprintf("ses_%05d", i)
		if _, err := s.js.PublishMsgAsync(&nats.Msg{Subject: movesRecords + id, Data: closedRecord(t, s.log, id, moveID(i), native.SideNative, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	<-s.js.PublishAsyncComplete()

	s.start(t, []string{restores}, []string{restores})
	s.copyPathTables(t, true)
	result, code, took := s.repairsAll(t)
	if want := fmt.Sprintf("set and read back: %[1]d of %[1]d. None left.\n", movedSessions); code != sessionmove.ExitOpen || !strings.Contains(result, want) {
		t.Errorf("the run ended with %d and\n%swant %q", code, result, want)
	}
	t.Logf("the run set %d paths in %s", movedSessions, took)
	var set int
	if err := connectTo(t, s.databaseURL).QueryRow(t.Context(), `
		select count(*) from session_paths p join session_path_changes c using (session)
		where p.path = 'native' and c.to_path = 'native' and c.place = 1 and c.transfer = lpad(to_hex(substr(session, 5)::int), 32, '0')`).Scan(&set); err != nil {
		t.Fatal(err)
	}
	if set != movedSessions {
		t.Errorf("%d sessions have the path and the change of their record, want %d", set, movedSessions)
	}
}
