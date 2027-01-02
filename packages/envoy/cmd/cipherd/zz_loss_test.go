//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const lossStream = "KV_" + native.TransfersBucket

type loss struct {
	*repairs
	sender *lossAgent
	each   []*lossAgent
	bulk   []*lossAgent

	lossLock sync.Mutex
	answers  map[string]map[string]int
	refused  map[int]string
	logFrom  int
	steps    []string
}

type lossAgent struct {
	*repairAgent
	kind   string
	off    atomic.Bool
	busy   sync.Mutex
	looked time.Time
	beaten time.Time
	again  time.Time
}

func lossSetting(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

func (l *loss) agents(name string, count int, mailEvery, poll time.Duration) []*lossAgent {
	made := make([]*lossAgent, count)
	for i, f := range l.agentsOf(name, count) {
		a := &lossAgent{repairAgent: &repairAgent{fullAgent: f, r: l.repairs, ends: make(chan struct{}), side: "legacy"}, kind: name, looked: time.Now(), beaten: time.Now()}
		made[i] = a
		l.every(&l.wait, l.stop, mailEvery, mailEvery*time.Duration(i)/time.Duration(count), func(k int) {
			topic := contracts.LegacyAgentSubject(a.id)
			if k%2 == 1 {
				topic = a.batchSession.follows
			}
			l.sends("agent", topic, "", a.fullAgent)
		})
		l.every(&l.wait, l.stop, 2*time.Minute, time.Minute, func(int) { a.mints() })
		l.wait.Go(func() {
			for k := i; ; k++ {
				select {
				case <-l.stop:
					return
				case <-time.After(poll):
				}
				a.busy.Lock()
				if !a.off.Load() {
					l.step(a, k)
				}
				a.busy.Unlock()
			}
		})
	}
	return made
}

func (l *loss) one(names ...string) {
	for _, name := range names {
		a := l.agents(name, 1, time.Second, 2*time.Second)[0]
		if l.sender == nil {
			l.sender = a
		} else {
			l.sendsTo(a)
		}
		l.lossLock.Lock()
		l.each = append(l.each, a)
		l.lossLock.Unlock()
	}
}

func (l *loss) oneMore(name string) {
	done, began := make(chan struct{}), time.Now()
	go func() {
		defer close(done)
		l.one(name)
	}()
	<-done
	began = began.Round(time.Second)
	l.t.Logf("RESULT the new agent %s starts: %t, after %s", name, slices.ContainsFunc(l.each, func(a *lossAgent) bool { return a.kind == name }), time.Since(began).Round(time.Second))
}

func (l *loss) named(name string) *lossAgent {
	for _, a := range l.each {
		if a.kind == name {
			return a
		}
	}
	l.t.Fatalf("there is no agent %s", name)
	return nil
}

func (l *loss) step(a *lossAgent, k int) {
	l.renewToken(a.jobAgent, k)
	a.lock.Lock()
	side := a.side
	a.lock.Unlock()
	switch l.told(a.repairAgent) {
	case "native":
		if side == "native" {
			return
		}
		if err := a.startsNative(); err != nil {
			a.hears("its program does not start on native: " + err.Error())
			l.t.Logf("%s: %s does not start on native: %v", time.Now().UTC().Format(time.TimeOnly), a.id, err)
			return
		}
		_ = a.sub.Unsubscribe()
		a.turns("native")
	case "legacy":
		if side == "native" {
			a.stops()
			a.listensAgain()
			a.turns("legacy")
			a.beaten, a.again = time.Time{}, time.Time{}
		}
		if time.Since(a.beaten) < clientBeatEvery || time.Now().Before(a.again) {
			return
		}
		l.beats(a)
	default:
		a.hears("a token names " + l.told(a.repairAgent))
	}
}

func (l *loss) beats(a *lossAgent) {
	for try := range clientTries {
		if try > 0 {
			testwait.Pause(clientTryAgain())
		}
		status, text := l.beat(a.jobAgent)
		said := fmt.Sprintf("its registration: %d %s", status, jobReason(status, text))
		a.hears(said)
		if status == http.StatusOK {
			a.beaten = time.Now()
			return
		}
		l.t.Logf("%s: %s: %s", time.Now().UTC().Format(time.TimeOnly), a.id, said)
	}
	a.again = time.Now().Add(clientExtraPass())
}

func (a *lossAgent) listensAgain() {
	a.away.Store(false)
	a.r.listens(a.r.t, a.batchSession)
}

func (l *loss) ends1(a *lossAgent) {
	a.busy.Lock()
	defer a.busy.Unlock()
	a.off.Store(true)
	if a.side == "native" {
		a.stops()
	} else {
		_ = a.sub.Unsubscribe()
	}
	l.t.Logf("%s: the program of %s is stopped on %s", time.Now().UTC().Format(time.TimeOnly), a.id, a.side)
}

func (l *loss) begins(a *lossAgent) {
	a.busy.Lock()
	defer a.busy.Unlock()
	began := time.Now()
	if a.side == "native" {
		if err := a.startsNative(); err != nil {
			l.t.Errorf("the program of %s does not start again: %v", a.id, err)
		}
	} else {
		a.listensAgain()
		l.renewToken(a.jobAgent, 0)
		l.beats(a)
	}
	a.off.Store(false)
	l.t.Logf("%s: the program of %s runs again on %s, after %s", time.Now().UTC().Format(time.TimeOnly), a.id, a.side, time.Since(began).Round(time.Millisecond))
}

func (l *loss) phaseNow() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.phase
}

func (l *loss) sendsTo(a *lossAgent) {
	l.every(&l.wait, l.stop, 5*time.Second, 0, func(int) {
		n, at := int(l.count.Add(1)), time.Now()
		status, text := l.call(l.sender.jobAgent, http.MethodPost, "/v1/messages/send", map[string]any{
			"source": "agent", "source_session": l.sender.id, "target_session": a.id, "message": fmt.Sprintf("mail-%d-end", n), "idempotency_key": fmt.Sprintf("loss-%d", n),
		})
		var said listenerwire.SendResponse
		answer := fmt.Sprintf("%d %s", status, jobReason(status, text))
		if status == http.StatusOK && json.Unmarshal([]byte(text), &said) == nil {
			answer = fmt.Sprintf("%d %s, the recipient is %s", status, said.State, said.RecipientState)
			a.lock.Lock()
			a.sent = append(a.sent, fullMail{n, "a direct send through the listener", 0, at})
			a.lock.Unlock()
		}
		took := time.Since(at)
		l.lossLock.Lock()
		defer l.lossLock.Unlock()
		if status != http.StatusOK {
			l.refused[n] = a.id
			l.t.Logf("%s: a send to %s is answered %d after %s: %.300s", at.UTC().Format(time.TimeOnly), a.id, status, took.Round(time.Millisecond), oneLine(text))
		}
		key := l.phaseNow() + " | " + a.kind
		if l.answers[key] == nil {
			l.answers[key] = map[string]int{}
		}
		l.answers[key][answer]++
	})
}

func (l *loss) tellsTheSends() {
	l.lossLock.Lock()
	defer l.lossLock.Unlock()
	for _, key := range slices.Sorted(maps.Keys(l.answers)) {
		l.t.Logf("SENDS %s: %s", key, batchCounts(l.answers[key]))
	}
	l.answers = map[string]map[string]int{}
}

func (l *loss) oldConsumers() map[string][]string {
	found := map[string][]string{}
	for info := range l.js.Consumers(bus.Stream) {
		for _, filter := range info.Config.FilterSubjects {
			if id, yes := strings.CutPrefix(filter, "notifications.team.ses_"); yes && info.Config.Durable != "" {
				found["ses_"+id] = append(found["ses_"+id], fmt.Sprintf("%s made %s, %d pending", info.Name, info.Created.UTC().Format(time.TimeOnly), info.NumPending))
			}
		}
	}
	return found
}

func (l *loss) mark(id string) string {
	stored, err := l.js.GetLastMsg("KV_"+bus.SessionBucket, "$KV."+bus.SessionBucket+"."+id)
	if err != nil {
		return "no registration (" + err.Error() + ")"
	}
	entry, err := session.DecodeEntry(id, stored.Data)
	if err != nil {
		return "a registration that holds no entry"
	}
	return fmt.Sprintf("a registration of %s, served elsewhere %t", stored.Time.UTC().Format(time.TimeOnly), entry.ServedElsewhere())
}

func (l *loss) recordOf(id string) string {
	raw, revision := l.record(id)
	if raw == nil {
		return "no record"
	}
	record, err := native.DecodeTransfer(raw)
	if err != nil {
		return "an unreadable record"
	}
	said := fmt.Sprintf("record %d is %s to %s", revision, record.State, record.To)
	if record.State == native.TransferOpen {
		said += fmt.Sprintf(" at step %s", record.Step)
	}
	if c := record.Change; c != nil {
		said += fmt.Sprintf(", change %d to %s", c.Place, c.Side)
	}
	return said
}

func (l *loss) pathOf(id string) string {
	answer := l.readPath(l.t, l.brokers[0], id)
	changes, _ := answer["changes"].([]any)
	return fmt.Sprintf("%v with %d changes", answer["path"], len(changes))
}

type lossCount struct {
	sent, old, new, none, twice int
	longest                     time.Duration
	longestAt                   time.Time
}

func (a *lossAgent) between(from, to time.Time) (c lossCount) {
	came := map[int][]time.Time{}
	a.batchSession.mu.Lock()
	onOld := map[int]bool{}
	for _, h := range a.heard {
		came[h.n] = append(came[h.n], h.at)
		onOld[h.n] = true
	}
	a.batchSession.mu.Unlock()
	a.lock.Lock()
	defer a.lock.Unlock()
	bySeq := map[uint64]time.Time{}
	for _, g := range a.got {
		if g.n > 0 {
			came[g.n] = append(came[g.n], g.at)
		} else {
			bySeq[g.seq] = g.at
		}
	}
	for _, m := range a.sent {
		if !m.at.After(from) || m.at.After(to) {
			continue
		}
		c.sent++
		at := came[m.n]
		if seq, yes := bySeq[m.seq]; yes && m.seq != 0 && len(at) == 0 {
			at = []time.Time{seq}
		}
		switch {
		case len(at) == 0:
			c.none++
			continue
		case len(at) > 1:
			c.twice++
		}
		if onOld[m.n] {
			c.old++
		} else {
			c.new++
		}
		if took := slices.MinFunc(at, time.Time.Compare).Sub(m.at); took > c.longest {
			c.longest, c.longestAt = took, m.at
		}
	}
	return c
}

func (c lossCount) String() string {
	return fmt.Sprintf("%d sent, %d came on the old side, %d on native, %d twice, %d not yet; the longest wait %s for the one of %s", c.sent, c.old, c.new, c.twice, c.none, c.longest.Round(10*time.Millisecond), c.longestAt.UTC().Format(time.TimeOnly))
}

func (l *loss) looks(what string) {
	t, now := l.t, time.Now()
	t.Logf("LOOK %s at %s", what, now.UTC().Format(time.TimeOnly))
	consumers := l.oldConsumers()
	for _, a := range l.each {
		count, words := a.between(a.looked, now.Add(-5*time.Second)), map[string]int{}
		a.lock.Lock()
		for _, e := range a.line {
			if e.at.After(a.looked) && e.what != "mail" {
				words[e.what]++
			}
		}
		side := a.side
		a.lock.Unlock()
		a.looked = now.Add(-5 * time.Second)
		t.Logf("LOOK %s: %s: its program is on %s (off %t); %s; the sign-in service says %s; old consumers %q; %s; since the last look %s; it heard %s", what, a.id, side, a.off.Load(), l.recordOf(a.id), l.pathOf(a.id), consumers[a.id], l.mark(a.id), count, batchCounts(words))
	}
	sum, silent, readers := lossCount{}, 0, 0
	for _, a := range l.bulk {
		c := a.between(a.looked, now.Add(-15*time.Second))
		a.looked = now.Add(-15 * time.Second)
		sum.sent, sum.old, sum.new, sum.none, sum.twice = sum.sent+c.sent, sum.old+c.old, sum.new+c.new, sum.none+c.none, sum.twice+c.twice
		if c.longest > sum.longest {
			sum.longest, sum.longestAt = c.longest, c.longestAt
		}
		if c.none > 0 {
			silent++
		}
		if len(consumers[a.id]) > 0 {
			readers++
		}
	}
	t.Logf("LOOK %s: the %d moved ones in bulk: %s; %d of them miss one or more; %d have an old consumer", what, len(l.bulk), sum, silent, readers)
	t.Logf("LOOK %s: the read service counts %.1500s", what, l.counts("the read service", "answer", "refus", "duty_held", "path", "transfer"))
	l.tellsTheListener(what)
	l.tellsTheSends()
}

func (l *loss) tellsTheListener(what string) {
	said := l.listener.Output.String()
	words := map[string]int{}
	for line := range strings.Lines(said[min(l.logFrom, len(said)):]) {
		var read struct{ Level, Msg, Error string }
		if json.Unmarshal([]byte(line), &read) == nil && read.Level != "INFO" && read.Level != "DEBUG" {
			words[fmt.Sprintf("%s %s %.160s", read.Level, read.Msg, read.Error)]++
		}
	}
	l.logFrom = len(said)
	l.t.Logf("LOOK %s: the listener warned of: %s", what, batchCounts(words))
	request, err := http.NewRequest(http.MethodGet, l.listener.URL+"/metrics", nil)
	if err != nil {
		l.t.Error(err)
		return
	}
	request.Header = sharedCredential()
	answer, err := l.beatsBy.Do(request)
	if err != nil {
		l.t.Logf("LOOK %s: the listener's numbers: %v", what, err)
		return
	}
	defer answer.Body.Close()
	text, _ := io.ReadAll(answer.Body)
	for line := range strings.Lines(string(text)) {
		if strings.HasPrefix(line, "envoy_session_moves") {
			l.t.Logf("LOOK %s: the listener counts %s", what, strings.TrimSpace(line))
		}
	}
}

func (l *loss) watchesForTwoReaders() {
	seen := map[string]bool{}
	l.every(&l.wait, l.stop, 5*time.Second, 0, func(int) {
		consumers := l.oldConsumers()
		l.lossLock.Lock()
		all := slices.Concat(l.each, l.bulk)
		l.lossLock.Unlock()
		for _, a := range all {
			a.lock.Lock()
			side, started := a.side, a.started
			a.lock.Unlock()
			for _, name := range consumers[a.id] {
				if key := a.id + " " + strings.Split(name, ",")[0]; side == "native" && time.Since(started) > 15*time.Second && !seen[key] {
					seen[key] = true
					l.t.Logf("TWO READERS %s in %q: %s is on native since %s and has the old consumer %s; %s", time.Now().UTC().Format(time.TimeOnly), l.phaseNow(), a.id, started.UTC().Format(time.TimeOnly), name, l.mark(a.id))
				}
			}
		}
	})
}

func (l *loss) tells(step, login string, began time.Time) {
	line := fmt.Sprintf("STEP %s: %s, with the login %s", step, time.Since(began).Round(10*time.Millisecond), login)
	l.steps = append(l.steps, line)
	l.t.Log(line)
}

func (l *loss) healthOf(listener *listenertest.Listener) (status int, role string) {
	answer, err := l.beatsBy.Get(listener.URL + "/healthz")
	if err != nil {
		return 0, err.Error()
	}
	defer answer.Body.Close()
	var health listenerwire.Health
	if err := json.NewDecoder(answer.Body).Decode(&health); err != nil {
		return answer.StatusCode, err.Error()
	}
	return answer.StatusCode, health.Role
}

func (l *loss) restartsTheListener() {
	t, began, before := l.t, time.Now(), l.listener
	next := listenertest.Start(t, l.listens0)
	testwait.WithinPolling(t, 2*time.Minute, 200*time.Millisecond, "the new listener to be ready", func() bool {
		status, _ := l.healthOf(next)
		return status == http.StatusOK
	})
	ready := time.Since(began)
	l.moveStand.oldSide.listener = next
	l.logFrom = 0
	before.Signal(t, syscall.SIGTERM)
	before.WaitExit(t, "SIGTERM")
	gone := time.Since(began)
	testwait.WithinPolling(t, 2*time.Minute, 200*time.Millisecond, "the new listener to be active", func() bool {
		_, role := l.healthOf(next)
		return role == listenerwire.RoleActive
	})
	t.Logf("%s: the listener is replaced: the new one was ready after %s, the old one gone after %s, the new one active after %s", time.Now().UTC().Format(time.TimeOnly), ready.Round(time.Millisecond), gone.Round(time.Millisecond), time.Since(began).Round(time.Millisecond))
}

func (l *loss) topology(args ...string) (out string, code int) {
	seed := filepath.Join(l.t.TempDir(), "seed")
	if err := os.WriteFile(seed, []byte(l.seed), 0o600); err != nil {
		l.t.Fatal(err)
	}
	c := exec.CommandContext(l.t.Context(), os.Getenv("LOSS_ENVOY_INFRA"), append(append([]string{"topology"}, args...), "--servers", l.hub, "--seed-file", seed, "--stores", lossStream)...)
	var said bytes.Buffer
	c.Stdout, c.Stderr = &said, &said
	began := time.Now()
	err := c.Run()
	code = -1
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
	}
	l.t.Logf("RESULT envoy-infra topology %s --stores %s: exit %d (%v) after %s: %.1500s", strings.Join(args, " "), lossStream, code, err, time.Since(began).Round(time.Millisecond), oneLine(said.String()))
	return said.String(), code
}

func (l *loss) asks(path string) map[string]any {
	token, err := os.ReadFile(l.token)
	if err != nil {
		l.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(l.t.Context(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, l.signIn+path, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	answer, err := l.beatsBy.Do(request)
	if err != nil {
		l.t.Fatalf("ask the sign-in service for %s: %v", path, err)
	}
	defer answer.Body.Close()
	var said map[string]any
	if err := json.NewDecoder(answer.Body).Decode(&said); err != nil || answer.StatusCode != http.StatusOK {
		l.t.Fatalf("the sign-in service answers %s with %d %v: %v", path, answer.StatusCode, said, err)
	}
	return said
}

type lossListed struct{ session, path, digest string }

func (l *loss) lists() (list []lossListed) {
	began, pages := time.Now(), 0
	for after := ""; ; {
		path := "/v1/nats/sessions?changed_since=2026-01-01T00:00:00Z"
		if after != "" {
			path += "&after=" + after
		}
		page := l.asks(path)
		pages++
		rows, _ := page["changes"].([]any)
		for _, row := range rows {
			fields, _ := row.(map[string]any)
			name, _ := fields["session"].(string)
			state := l.asks("/v1/nats/sessions/" + name + "/path")
			link, _ := state["link"].(string)
			list = append(list, lossListed{name, fmt.Sprint(state["path"]), fmt.Sprintf("%x", sha256.Sum256([]byte(link)))})
		}
		if after, _ = page["next"].(string); after == "" {
			break
		}
	}
	l.tells(fmt.Sprintf("2 the list of %d sessions in %d pages from the sign-in service", len(list), pages), "session-move", began)
	for _, row := range list {
		if !strings.HasPrefix(row.session, "ses_bulk") {
			l.t.Logf("LIST %s on %s, digest %.12s", row.session, row.path, row.digest)
		}
	}
	return list
}

func (l *loss) repairsEach(list []lossListed, together int) {
	t, began := l.t, time.Now()
	waiting := list
	for round := 1; len(waiting) > 0 && round <= 5; round++ {
		runs := make([]batchRun, len(waiting))
		free := make(chan struct{}, together)
		var wait sync.WaitGroup
		for i, row := range waiting {
			wait.Go(func() {
				free <- struct{}{}
				defer func() { <-free }()
				runs[i] = l.runAt(l.signIn, l.token, fmt.Sprintf("round %d at %s", round, time.Now().UTC().Format(time.TimeOnly)), row.session)
			})
		}
		wait.Wait()
		codes, quick, open := map[string]int{}, []time.Duration(nil), []lossListed(nil)
		for i, run := range runs {
			first, _, _ := strings.Cut(run.out, ":")
			codes[fmt.Sprintf("exit %d, %s", run.code, first)]++
			quick = append(quick, run.took)
			if run.code == 75 {
				open = append(open, waiting[i])
			}
			if run.code != 0 && run.code != 75 {
				t.Errorf("the repair of %s ended with %d: %s", waiting[i].session, run.code, oneLine(run.out))
			}
		}
		t.Logf("RESULT the repair, round %d: %d sessions with %d at once, over %s after the first began; one took %s; %s", round, len(waiting), together, time.Since(began).Round(10*time.Millisecond), spread(quick), batchCounts(codes))
		waiting = open
	}
	if len(waiting) > 0 {
		t.Errorf("%d sessions are not repaired: %v", len(waiting), waiting)
	}
	l.tells(fmt.Sprintf("5 the repair of %d sessions with %d at once", len(list), together), "session-move", began)
}

func TestZLossOfTheMoves(t *testing.T) {
	l := &loss{repairs: newRepairs(t), answers: map[string]map[string]int{}, refused: map[int]string{}}
	t.Cleanup(l.report)
	fanoutBegan := time.Now()
	waits := time.Duration(lossSetting("LOSS_WAIT", 300)) * time.Second
	if _, code := l.topology("check"); code != 0 && code != 1 {
		t.Fatal("the topology command does not reach this hub")
	}
	l.enters("0 all are on legacy")
	l.one("sender", "never", "moved", "movedtoo", "starts", "gone", "empty", "late", "back", "backtoo", "backaway", "backlate", "backrecent", "openback", "openbackearly", "recent", "recenttoo", "open", "openearly", "openask")
	l.bulk = l.agents("bulk", lossSetting("LOSS_BULK", 40), 10*time.Second, 10*time.Second)
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))

	l.enters("1 some move")
	over := func(a *lossAgent) { l.moves("before the loss", a.repairAgent, "native"); a.isOn(t, "native") }
	back := func(a *lossAgent) { l.moves("before the loss", a.repairAgent, "legacy"); a.isOn(t, "legacy") }
	l.all(over, append(slices.Clone(l.bulk), l.of("moved", "movedtoo", "starts", "gone", "empty", "late", "back", "backtoo", "backaway", "backlate", "backrecent", "openback", "openbackearly")...)...)
	l.all(back, l.of("back", "backtoo", "backaway", "backlate")...)
	testwait.Pause(20 * time.Second)
	for _, a := range l.of("gone", "empty", "late", "backaway", "backlate") {
		l.ends1(a)
	}
	l.watchesForTwoReaders()
	testwait.Pause(60 * time.Second)
	l.looks("before the recent moves")
	l.enters("2 the recent moves and the open ones")
	var recent sync.WaitGroup
	recent.Go(func() { l.all(over, l.of("recent", "recenttoo")...) })
	recent.Go(func() { l.all(back, l.of("backrecent")...) })
	recent.Wait()
	l.all(func(a *lossAgent) {
		to, after := "native", 6*time.Second
		if strings.HasPrefix(a.kind, "openback") {
			to = "legacy"
		}
		if strings.HasSuffix(a.kind, "early") {
			after = 2500 * time.Millisecond
		}
		l.cutsOpen(a.repairAgent, to, after)
	}, l.of("open", "openearly", "openback", "openbackearly")...)
	l.opens(l.named("openask").repairAgent)
	testwait.Pause(10 * time.Second)
	l.looks("right before the loss")

	l.enters("3 the store is gone")
	if err := l.js.DeleteStream(lossStream); err != nil {
		t.Fatal(err)
	}
	lost := time.Now()
	t.Logf("%s: the store is deleted", lost.UTC().Format(time.TimeOnly))
	until := func(part int) {
		testwait.Pause(time.Until(l.phases[len(l.phases)-1].from.Add(waits * time.Duration(part) / 5)))
	}
	until(1)
	l.begins(l.named("gone"))
	l.ends1(l.named("starts"))
	l.begins(l.named("starts"))
	l.oneMore("newgone")
	until(2)
	l.looks("without a store")
	until(3)
	l.restartsTheListener()
	until(4)
	l.looks("without a store, after the listener's new start")
	until(5)
	l.looks("without a store, at its end")

	list := l.lists()

	l.enters("4 the store is there and empty")
	made := time.Now()
	if _, code := l.topology("apply"); code != 0 {
		t.Fatal("the topology command does not make the store")
	}
	l.tells("3 the store made by envoy-infra topology apply", "topology", made)
	if info, err := l.js.StreamInfo(lossStream); err != nil {
		t.Error(err)
	} else {
		t.Logf("RESULT the new store: %d copies, %v, %d bytes at most, history %d, metadata %v, %d messages", info.Config.Replicas, info.Config.Storage, info.Config.MaxBytes, info.Config.MaxMsgsPerSubject, info.Config.Metadata, info.State.Msgs)
	}
	testwait.Pause(30 * time.Second)
	l.looks("with an empty store, after 30 s")
	until(1)
	l.begins(l.named("empty"))
	l.begins(l.named("backaway"))
	l.ends1(l.named("starts"))
	l.begins(l.named("starts"))
	l.oneMore("newempty")
	until(2)
	l.looks("with an empty store, after the new starts")
	until(3)
	l.restartsTheListener()
	until(4)
	l.looks("with an empty store, after the listener's new start")
	until(5)
	l.looks("with an empty store, at its end")

	l.enters("5 the repair")
	l.repairsEach(list, 20)
	t.Logf("RESULT from the loss to the end of the repair: %s", time.Since(lost).Round(time.Second))
	l.looks("right after the repair")

	l.enters("6 after the repair")
	l.begins(l.named("late"))
	l.begins(l.named("backlate"))
	testwait.Pause(150 * time.Second)
	l.looks("2.5 minutes after the repair")
	for _, row := range list {
		if !strings.HasPrefix(row.session, "ses_bulk") || strings.HasSuffix(row.session, "0") {
			run := l.runAt(l.signIn, l.token, "after the repair, dry run", row.session, "--check")
			l.wants("after the repair, dry run", run, 0, "in order: ")
		}
	}
	consumers := l.oldConsumers()
	for _, a := range slices.Concat(l.each, l.bulk) {
		path := l.pathOf(a.id)
		a.lock.Lock()
		side := a.side
		a.lock.Unlock()
		switch names := consumers[a.id]; {
		case !strings.HasPrefix(path, side) && side != "legacy":
			t.Errorf("%s is on %s, and the sign-in service says %s", a.id, side, path)
		case side == "native" && len(names) != 0:
			t.Errorf("%s is on native and still has the old consumers %v", a.id, names)
		case side == "legacy" && len(names) != 1:
			t.Errorf("%s is on legacy and has the old consumers %v", a.id, names)
		}
	}
	for _, line := range l.steps {
		t.Log(line)
	}
	all := make([]*repairAgent, 0, len(l.each)+len(l.bulk))
	for _, a := range slices.Concat(l.each, l.bulk) {
		all = append(all, a.repairAgent)
	}
	l.repairs.ends(all)
	l.tellsTheSends()
	end := time.Now()
	for _, a := range l.each {
		t.Logf("TOTAL %s: since the loss %s", a.id, a.between(lost, end))
		for i, p := range l.phases {
			to := end
			if i+1 < len(l.phases) {
				to = l.phases[i+1].from
			}
			if p.from.After(lost.Add(-time.Second)) {
				t.Logf("TOTAL %s in %q: %s", a.id, p.name, a.between(p.from, to))
			}
		}
	}
	t.Logf("TOTAL refused sends: %d", len(l.refused))
}

func (l *loss) of(names ...string) (agents []*lossAgent) {
	for _, name := range names {
		agents = append(agents, l.named(name))
	}
	return agents
}

func (l *loss) all(do func(*lossAgent), agents ...*lossAgent) {
	var wait sync.WaitGroup
	for _, a := range agents {
		wait.Go(func() { do(a) })
	}
	wait.Wait()
}
