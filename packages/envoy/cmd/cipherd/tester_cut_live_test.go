//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/relaywire"
)

// Each case prints lines "SEEN | ..." and marks a broken rule as "UNMET | ...".

type testerFrom struct {
	http.RoundTripper
	address string
}

func (f testerFrom) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("X-Forwarded-For", f.address)
	return f.RoundTripper.RoundTrip(request)
}

var testerAddress atomic.Int64

// testerStand is newCutStand with brokers that take a caller's address from the header, as behind the load balancer.
func testerStand(t *testing.T, machines ...string) *cutStand {
	t.Helper()
	t.Setenv("BROKER_TRUSTED_PROXY_HEADER", "X-Forwarded-For")
	return newCutStand(t, machines...)
}

func (p pathSession) testerBroker(addr string) *liveBroker {
	n := testerAddress.Add(1)
	from := testerFrom{brokerTransport, fmt.Sprintf("198.%d.%d.%d", 18+(n>>16)&1, n>>8&255, n&255)}
	live := newPlainBroker(addr)
	live.plain = &http.Client{Transport: from}
	live.dpop = &http.Client{Transport: cipherclient.NewDPoPTransport(p.proof, from)}
	return live
}

// watched is a connection with the time at which it ended.
type watched struct {
	conn    *nats.Conn
	since   time.Time
	server  string
	closed  atomic.Pointer[time.Time]
	heard   atomic.Int64
	last    atomic.Pointer[time.Time]
	refused int
}

func watch(conn *nats.Conn) *watched {
	w := &watched{conn: conn, since: time.Now(), server: conn.ConnectedServerName()}
	note := func() {
		now := time.Now()
		w.closed.CompareAndSwap(nil, &now)
	}
	conn.SetClosedHandler(func(*nats.Conn) { note() })
	if conn.IsClosed() {
		note()
	}
	return w
}

func (w *watched) open() bool { return w.closed.Load() == nil && !w.conn.IsClosed() }

type member struct {
	pathSession
	place   int
	ws      bool
	moves   bool
	token   string
	old     *watched
	asked   time.Time
	told    time.Time
	row     int64
	again   *watched
	againIn time.Duration
	next    string
}

func (m *member) url(s *cutStand, place int) string {
	if m.ws {
		return s.hubs[place%len(s.hubs)].WebSocketURL()
	}
	return s.hubs[place%len(s.hubs)].URL()
}

func testerEach[T any](t *testing.T, workers int, all []T, do func(int, T)) {
	t.Helper()
	next := make(chan int)
	var working sync.WaitGroup
	for range workers {
		working.Go(func() {
			for i := range next {
				func() {
					done := make(chan struct{})
					go func() {
						defer close(done)
						do(i, all[i])
					}()
					<-done
				}()
			}
		})
	}
	for i := range all {
		next <- i
	}
	close(next)
	working.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

// signInTried signs in and tries again for a minute at most while it is refused or the server is away.
func (m *member) signInTried(t *testing.T, s *cutStand, url, token string) *watched {
	t.Helper()
	refused, end := 0, time.Now().Add(time.Minute)
	for {
		conn, err := m.signInAt(url, token)
		if err == nil {
			t.Cleanup(conn.Close)
			w := watch(conn)
			w.refused = refused
			return w
		}
		if refused++; time.Now().After(end) {
			t.Fatalf("UNMET | %s is not let in after %d tries: %v", m.name, refused, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (s *cutStand) members(t *testing.T, name string, count int, moves func(int) bool) []*member {
	t.Helper()
	all := make([]*member, count)
	for i := range all {
		all[i] = &member{place: i % 3, ws: i/3%2 == 1, moves: moves(i)}
	}
	testerEach(t, 16, all, func(i int, m *member) {
		id := fmt.Sprintf("ses_%s_%d", name, i)
		p := pathSession{pathStand: s.pathStand, name: id, account: podAccount, proof: proofKey(t)}
		p.testerBroker(s.brokers[i%len(s.brokers)].Addr).registered(t, mintPodToken(t, s.cluster, s.key, podAccount, enrolmentAudience, "pod-of-"+id),
			id, accountToken(t, s.cluster, s.key, registrarAccount))
		m.pathSession = p
		var path string
		m.token, path = m.ask(t, s.brokers[i%len(s.brokers)])
		if path != "legacy" {
			t.Fatalf("UNKNOWN: the first token of %s names the path %q, want legacy", id, path)
		}
		m.old = m.signInTried(t, s, m.url(s, m.place), m.token)
		m.old.hear(t, relaywire.DeliverSubject(id))
	})
	return all
}

func (m *member) ask(t *testing.T, broker *brokerProcess) (token, path string) {
	t.Helper()
	status, answer := m.testerBroker(broker.Addr).exchange(t, m.form(t))
	token, _ = answer["access_token"].(string)
	path, _ = answer["envoy_path"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("UNMET | the token request of %s = %d %v", m.name, status, answer["error_description"])
	}
	return token, path
}

func (w *watched) hear(t *testing.T, subject string) {
	t.Helper()
	if _, err := w.conn.Subscribe(subject, func(*nats.Msg) {
		now := time.Now()
		w.last.Store(&now)
		w.heard.Add(1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.conn.FlushTimeout(5 * time.Second); err != nil && w.open() {
		t.Fatal(err)
	}
}

// mailToAll sends one message to each member every 250 ms, on the old path and on the new one.
func (s *cutStand) mailToAll(t *testing.T, all []*member) {
	t.Helper()
	stop, out := make(chan struct{}), s.outsider
	var sending sync.WaitGroup
	sending.Go(func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			for _, m := range all {
				_ = out.Publish(relaywire.DeliverSubject(m.name), []byte(strconv.Itoa(n)))
				_ = out.Publish("test.native."+m.name+".to", []byte(strconv.Itoa(n)))
			}
		}
	})
	t.Cleanup(func() { close(stop); sending.Wait() })
}

// move changes the member's path through broker, and signs it in on the new path at once.
func (m *member) move(t *testing.T, s *cutStand, broker *brokerProcess, comesBackAt int) {
	t.Helper()
	live := m.testerBroker(broker.Addr)
	status, read := live.callAs(t, http.MethodGet, "/v1/nats/sessions/"+m.name+"/path", s.operatorToken(t), "", "")
	asked := s.nextMove()
	if asked.After, _ = read["link"].(string); status != http.StatusOK || asked.After == "" {
		t.Fatalf("UNKNOWN: the stored path of %s = %d %v", m.name, status, read)
	}
	body, _ := json.Marshal(asked)
	m.asked = time.Now()
	status, answer := live.callAs(t, http.MethodPut, "/v1/nats/sessions/"+m.name+"/path", s.operatorToken(t), "application/json", string(body))
	m.told = time.Now()
	if status != http.StatusOK || answer["from_path_ended"] != false {
		t.Fatalf("UNMET | the change of %s = %d %v, want 200 with the old path not ended yet", m.name, status, answer)
	}
	m.row = valueOf[int64](t, s, `select coalesce(cut_number, 0) from session_path_changes where session = $1`, m.name)
	if comesBackAt >= 0 {
		m.comeBack(t, s, broker, comesBackAt)
	}
}

func (m *member) comeBack(t *testing.T, s *cutStand, broker *brokerProcess, at int) {
	t.Helper()
	var path string
	if m.next, path = m.ask(t, broker); path != "native" {
		t.Fatalf("UNMET | the token of %s after its change names the path %q, want native", m.name, path)
	}
	began := time.Now()
	m.again = m.signInTried(t, s, m.url(s, at), m.next)
	m.againIn = time.Since(began)
	m.again.hear(t, "test.native."+m.name+".to")
}

func spread(took []time.Duration) string {
	if len(took) == 0 {
		return "none"
	}
	slices.Sort(took)
	return fmt.Sprintf("%d, from %s to %s, middle %s", len(took), took[0].Round(time.Millisecond), took[len(took)-1].Round(time.Millisecond), took[len(took)/2].Round(time.Millisecond))
}

// requireOldGone waits for the end of each old connection of a moved member, until bound after from(m).
func requireOldGone(t *testing.T, what string, all []*member, from func(*member) time.Time) {
	t.Helper()
	var took []time.Duration
	for _, m := range all {
		if !m.moves {
			continue
		}
		since := from(m)
		for m.old.open() && time.Since(since) < 25*time.Second {
			time.Sleep(5 * time.Millisecond)
		}
		if m.old.open() {
			t.Errorf("UNMET | %s: the old connection of %s at %s still stands %s after", what, m.name, m.old.server, time.Since(since).Round(time.Millisecond))
			continue
		}
		after := m.old.closed.Load().Sub(since)
		if after > cutBound {
			t.Errorf("UNMET | %s: the old connection of %s at %s ended only after %s", what, m.name, m.old.server, after.Round(time.Millisecond))
		}
		took = append(took, after)
	}
	t.Logf("SEEN | %s: old connections ended: %s", what, spread(took))
}

// requireStay checks that no connection that should stay has ended, and that each one still gets mail.
func requireStay(t *testing.T, what string, all []*member, mayBeGone func(*member) bool) {
	t.Helper()
	stayed, again, silent := 0, 0, 0
	before := map[*watched]int64{}
	each := func(do func(m *member, w *watched, kind string)) {
		for _, m := range all {
			if !m.moves && (mayBeGone == nil || !mayBeGone(m)) {
				do(m, m.old, "a session that was not moved")
			}
			if m.again != nil {
				do(m, m.again, "the new connection")
			}
		}
	}
	each(func(_ *member, w *watched, _ string) { before[w] = w.heard.Load() })
	time.Sleep(1500 * time.Millisecond)
	each(func(m *member, w *watched, kind string) {
		if !w.open() {
			t.Errorf("UNMET | %s: %s of %s at %s ended %s after it began (%v)", what, kind, m.name, w.server, w.closed.Load().Sub(w.since).Round(time.Millisecond), w.conn.LastError())
			return
		}
		if w.heard.Load() == before[w] {
			silent++
			t.Errorf("UNMET | %s: %s of %s at %s hears no more mail", what, kind, m.name, w.server)
		}
		if w == m.again {
			again++
		} else {
			stayed++
		}
	})
	t.Logf("SEEN | %s: %d connections that were not moved stand, and %d new ones; %d hear nothing", what, stayed, again, silent)
}

func (s *cutStand) requireRowsDone(t *testing.T, what string, all []*member, within time.Duration) {
	t.Helper()
	var rows []int64
	for _, m := range all {
		if m.row != 0 {
			rows = append(rows, m.row)
		}
	}
	end := time.Now().Add(within)
	open := s.openOf(t, rows)
	for open > 0 && time.Now().Before(end) {
		time.Sleep(50 * time.Millisecond)
		open = s.openOf(t, rows)
	}
	if open > 0 {
		t.Errorf("UNMET | %s: %d of %d rows are still open after %s", what, open, len(rows), within)
		return
	}
	for _, m := range all {
		if m.row == 0 {
			continue
		}
		done := valueOf[time.Time](t, s, `select finished_at from nats_cuts where number = $1`, m.row)
		if closed := m.old.closed.Load(); closed == nil || done.Before(closed.Add(-50*time.Millisecond)) {
			t.Errorf("UNMET | %s: the row of %s is done at %s, before its old connection ended (%v)", what, m.name, clockOf(done), closed)
		}
	}
	t.Logf("SEEN | %s: all %d rows are done, none before its connection ended", what, len(rows))
}

func (s *cutStand) requireCutsOnlyOf(t *testing.T, what string, brokers []*brokerProcess, may map[string]bool) {
	t.Helper()
	cuts, twice, unlabelled := 0, 0, 0
	for _, broker := range brokers {
		for _, line := range recordsWith(broker.Log(), cutOfOne, nil) {
			user, _ := line["user"].(string)
			if line["outcome"] == "cut" {
				cuts++
			} else {
				twice++
			}
			if line["unlabelled"] == true {
				unlabelled++
			}
			if !may[user] {
				t.Errorf("UNMET | %s: the broker cut %s, whose right has not ended: %v", what, user, line)
			}
		}
	}
	t.Logf("SEEN | %s: the brokers log %d cuts and %d that the server no longer had, %d without a label", what, cuts, twice, unlabelled)
}

func (s *cutStand) requireOldTokensRefused(t *testing.T, what string, all []*member, some int) {
	t.Helper()
	refused := 0
	for _, m := range all {
		if !m.moves || refused >= some*len(s.hubs) {
			continue
		}
		for place := range s.hubs {
			conn, err := m.signInAt(m.url(s, place), m.token)
			if err == nil {
				conn.Close()
				t.Errorf("UNMET | %s: %s let %s in by the token of its old path", what, s.hubs[place].Name(), m.name)
			} else if !errors.Is(err, nats.ErrAuthorization) {
				t.Logf("SEEN | %s: the old token of %s at %s ends with %v", what, m.name, s.hubs[place].Name(), err)
			} else {
				refused++
			}
		}
	}
	t.Logf("SEEN | %s: %d sign-ins by the token of an old path are refused", what, refused)
}

func movedUsers(all []*member) map[string]bool {
	may := map[string]bool{}
	for _, m := range all {
		if m.moves {
			may["session/"+m.name] = true
		}
	}
	return may
}

func signIns(t *testing.T, what string, all []*member) {
	t.Helper()
	var took []time.Duration
	tries, early := 0, 0
	for _, m := range all {
		if m.again == nil {
			continue
		}
		took = append(took, m.againIn)
		tries += m.again.refused
		if closed := m.old.closed.Load(); closed == nil || closed.After(m.again.since) {
			early++
		}
	}
	t.Logf("SEEN | %s: new sign-ins: %s; %d were refused first; %d were in while the old connection still stood", what, spread(took), tries, early)
}

func TestTesterManyAreMovedAtOnce(t *testing.T) {
	const what = "MANY"
	s := testerStand(t, "gone-0", "gone-1", "gone-2", "stay-0", "stay-1", "stay-2")
	all := s.members(t, "many", 480, func(i int) bool { return i/6%2 == 0 })
	s.mailToAll(t, all)
	type service struct {
		name, user string
		ends       bool
		body       map[string]any
		w          *watched
		asked      time.Time
		number     int64
		token      string
	}
	var services []*service
	for i := range 12 {
		uid := uuid.NewString()
		services = append(services, &service{name: "pod " + strconv.Itoa(i), user: "jsread/" + cutReader, ends: i%2 == 0, body: map[string]any{"pod_uid": uid}, token: s.podToken(t, uid)})
	}
	for i := range 3 {
		for kind, ends := range map[string]bool{"gone-": true, "stay-": false} {
			name := kind + strconv.Itoa(i)
			services = append(services, &service{name: "machine " + name, user: "measure/" + cutMachine(name), ends: ends,
				body: map[string]any{"account": "google:" + cutMachine(name)}, token: s.machineToken(t, name, time.Now().Add(-time.Minute))})
		}
	}
	for i, each := range services {
		each.w = watch(requireServiceIn(t, s.hubs[i%3].URL(), each.token, each.name))
	}
	may := movedUsers(all)
	began := time.Now()
	var ending sync.WaitGroup
	for _, each := range services {
		if !each.ends {
			continue
		}
		may[each.user] = true
		ending.Go(func() {
			each.asked = time.Now()
			_, each.number = s.end(t, each.body)
		})
	}
	var moved []*member
	for _, m := range all {
		if m.moves {
			moved = append(moved, m)
		}
	}
	testerEach(t, 32, moved, func(i int, m *member) { m.move(t, s, s.brokers[i%2], i%4-1) })
	ending.Wait()
	t.Logf("SEEN | %s: %d sessions were moved and 9 services ended within %s", what, len(moved), time.Since(began).Round(time.Millisecond))
	requireOldGone(t, what, all, func(m *member) time.Time { return m.asked })
	var took []time.Duration
	for _, each := range services {
		if !each.ends {
			continue
		}
		for each.w.open() && time.Since(each.asked) < 25*time.Second {
			time.Sleep(5 * time.Millisecond)
		}
		if closed := each.w.closed.Load(); closed == nil || closed.Sub(each.asked) > cutBound {
			t.Errorf("UNMET | %s: %s still stood %s after its end", what, each.name, cutBound)
		} else {
			took = append(took, closed.Sub(each.asked))
		}
	}
	t.Logf("SEEN | %s: ended services: %s", what, spread(took))
	signIns(t, what, all)
	time.Sleep(20 * time.Second)
	requireStay(t, what, all, nil)
	for _, each := range services {
		if !each.ends && (!each.w.open() || each.w.conn.FlushTimeout(5*time.Second) != nil) {
			t.Errorf("UNMET | %s: %s, which has not ended, lost its connection", what, each.name)
		}
	}
	s.requireRowsDone(t, what, all, 30*time.Second)
	s.requireOldTokensRefused(t, what, all, 8)
	s.requireCutsOnlyOf(t, what, s.brokers, may)

	pod := uuid.NewString()
	podConn := requireServiceIn(t, s.hubs[0].URL(), s.podToken(t, pod), "the pod that is ended ten times")
	times := make([]time.Time, 10)
	var same sync.WaitGroup
	for i := range times {
		same.Go(func() { times[i], _ = s.end(t, map[string]any{"pod_uid": pod}) })
	}
	same.Wait()
	for _, at := range times {
		if !at.Equal(times[0]) {
			t.Errorf("UNMET | %s: ten ends of one pod at once count from different times: %v", what, times)
			break
		}
	}
	requireCutInTime(t, podConn, time.Now(), "the pod that is ended ten times")
	for role, account := range map[string]string{"the operator": pathOperator, "the move tool": pathMover} {
		gone, good := uuid.NewString(), uuid.NewString()
		read := func(pod string) (int, map[string]any) {
			return newPlainBroker(s.brokers[1].Addr).callAs(t, http.MethodGet, "/v1/nats/sessions/"+all[0].name+"/path", s.tokenOfPod(t, account, pod), "", "")
		}
		hold := func(pod string) (int, map[string]any) {
			return newPlainBroker(s.brokers[1].Addr).callAs(t, http.MethodGet, "/v1/nats-hold", s.tokenOfPod(t, account, pod), "", "")
		}
		before, _ := read(gone)
		holdBefore, _ := hold(gone)
		s.end(t, map[string]any{"pod_uid": gone})
		after, answer := read(gone)
		if account == pathOperator {
			holdAfter, word := hold(gone)
			holdOther, _ := hold(good)
			t.Logf("SEEN | %s: a pod of %s reads the hold: %d before its end, %d %v after it, and another pod %d", what, role, holdBefore, holdAfter, word["error"], holdOther)
			if holdBefore == http.StatusForbidden || holdAfter != http.StatusForbidden || word["error"] != "service_ended" || holdOther != holdBefore {
				t.Errorf("UNMET | %s: a pod of %s reads the hold: %d before its end, %d %v after it, and another pod %d, want 403 service_ended after it alone", what, role, holdBefore, holdAfter, word["error"], holdOther)
			}
		}
		other, _ := read(good)
		t.Logf("SEEN | %s: a pod of %s reads a path: %d before its end, %d %v after it, and another pod %d", what, role, before, after, answer["error"], other)
		if before != http.StatusOK || after != http.StatusForbidden || other != http.StatusOK {
			t.Errorf("UNMET | %s: a pod of %s reads a path: %d before its end, %d after it, and another pod %d, want 200, 403 and 200", what, role, before, after, other)
		}
	}
	s.testerEndsUnread(t, what, all[1])
	for who, call := range map[string][3]string{
		"the move tool":            {s.platformToken(t, pathMover), `{"pod_uid":"` + uuid.NewString() + `","reason":"example"}`, "403"},
		"a session's token":        {all[1].token, `{"pod_uid":"` + uuid.NewString() + `","reason":"example"}`, "401 403"},
		"nobody":                   {"", `{"pod_uid":"` + uuid.NewString() + `","reason":"example"}`, "401 403"},
		"a pod and an account":     {s.operatorToken(t), `{"pod_uid":"` + uuid.NewString() + `","account":"google:` + cutMachine("stay-0") + `","reason":"example"}`, "400"},
		"a pod's name":             {s.operatorToken(t), `{"pod_uid":"example-pod-0","reason":"example"}`, "400"},
		"a UUID in capitals":       {s.operatorToken(t), `{"pod_uid":"` + strings.ToUpper(uuid.NewString()) + `","reason":"example"}`, "400"},
		"no reason":                {s.operatorToken(t), `{"pod_uid":"` + uuid.NewString() + `"}`, "400"},
		"the account of many pods": {s.operatorToken(t), `{"account":"` + cutReader + `","reason":"example"}`, "400"},
	} {
		ended := valueOf[int](t, s, `select count(*) from nats_ended`)
		status := s.testerPost(t, call[0], call[1])
		stored := valueOf[int](t, s, `select count(*) from nats_ended`) - ended
		t.Logf("SEEN | %s: an end by or with %s = %d, %d stored", what, who, status, stored)
		if !strings.Contains(call[2], strconv.Itoa(status)) || stored != 0 {
			t.Errorf("UNMET | %s: an end by or with %s = %d with %d stored, want %s and none", what, who, status, stored, call[2])
		}
	}
}

func (s *cutStand) tokenOfPod(t *testing.T, account, pod string) string {
	t.Helper()
	claims := s.cluster.Claims(account, pathHubAudience)
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(10*time.Minute).Unix()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	return s.cluster.Mint(t, s.key, claims)
}

func (s *cutStand) testerPost(t *testing.T, bearer, body string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+s.brokers[0].Addr+"/v1/nats/ends", bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := brokerHTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	return response.StatusCode
}

// TestTesterANewerTokenBeforeTheFirstLook measures: it fails for nothing but a machine that cannot get in again.
func TestTesterANewerTokenBeforeTheFirstLook(t *testing.T) {
	const what = "NEWER"
	names := make([]string, 16)
	for i := range names {
		names[i] = "newer-" + strconv.Itoa(i)
	}
	s := testerStand(t, names...)
	cut, early := 0, 0
	var lived, back []time.Duration
	for i, name := range names {
		requireServiceIn(t, s.hubs[i%3].URL(), s.machineToken(t, name, time.Now().Add(-time.Minute)), "the machine")
		at, number := s.end(t, map[string]any{"account": "google:" + cutMachine(name)})
		token := s.newerMachineToken(t, name, at)
		w := watch(requireServiceIn(t, s.hubs[i%3].URL(), token, "the machine with a newer token"))
		s.awaitCutOf(t, number)
		found := valueOf[time.Time](t, s, `select found_at from nats_cuts where number = $1`, number)
		if w.since.Before(found) {
			early++
		}
		if !w.open() {
			cut++
			lived = append(lived, w.closed.Load().Sub(w.since))
			began := time.Now()
			second := requireServiceIn(t, s.hubs[i%3].URL(), token, "the machine with the same newer token again")
			back = append(back, time.Since(began))
			testwait.Pause(3 * time.Second)
			if second.IsClosed() {
				t.Errorf("UNMET | %s: %s is cut a second time with its newer token", what, name)
			}
		}
	}
	t.Logf("SEEN | %s: of %d machines that signed in with a newer token, %d were in before the first look found the end, and %d were cut; they had been in for: %s; in again after: %s",
		what, len(names), early, cut, spread(lived), spread(back))
}

func testerKill(t *testing.T, brokers ...*brokerProcess) {
	t.Helper()
	for _, broker := range brokers {
		_ = broker.Cmd.Process.Kill()
	}
	for _, broker := range brokers {
		<-broker.Exited
	}
}

func TestTesterOneBrokerDiesInTheMiddleOfACut(t *testing.T) {
	const what = "ONE BROKER"
	s := testerStand(t)
	all := s.members(t, "one", 90, func(i int) bool { return i/6%2 == 0 })
	s.mailToAll(t, all)
	dies, stays := s.brokers[0], s.brokers[1]
	var moved []*member
	for _, m := range all {
		if m.moves {
			moved = append(moved, m)
		}
	}
	first, second := moved[:len(moved)/2], moved[len(moved)/2:]
	testerEach(t, 16, first, func(i int, m *member) { m.move(t, s, dies, -1) })
	s.awaitRow(t, first[0].row, "to be found", `found_at is not null`)
	testerEach(t, 16, second, func(i int, m *member) { m.move(t, s, dies, -1) })
	testerKill(t, dies)
	t.Logf("SEEN | %s: killed %s after the first change; %d of %d rows were found by then", what, time.Since(first[0].asked).Round(time.Millisecond), valueOf[int](t, s, `select count(*) from nats_cuts where found_at is not null`), len(moved))
	s.brokers = []*brokerProcess{stays}
	testerEach(t, 16, moved, func(i int, m *member) { m.comeBack(t, s, stays, i) })
	requireOldGone(t, what, all, func(m *member) time.Time { return m.asked })
	signIns(t, what, all)
	time.Sleep(12 * time.Second)
	requireStay(t, what, all, nil)
	s.requireRowsDone(t, what, all, 30*time.Second)
	s.requireOldTokensRefused(t, what, all, 5)
	s.requireCutsOnlyOf(t, what, []*brokerProcess{dies, stays}, movedUsers(all))
}

func TestTesterBothBrokersDieInTheMiddleOfACut(t *testing.T) {
	const what = "BOTH BROKERS"
	s := testerStand(t)
	all := s.members(t, "both", 90, func(i int) bool { return i/6%2 == 0 })
	s.mailToAll(t, all)
	dead := slices.Clone(s.brokers)
	var moved []*member
	for _, m := range all {
		if m.moves {
			moved = append(moved, m)
		}
	}
	first, second := moved[:len(moved)/2], moved[len(moved)/2:]
	testerEach(t, 16, first, func(i int, m *member) { m.move(t, s, s.brokers[i%2], -1) })
	s.awaitRow(t, first[0].row, "to be found", `found_at is not null`)
	testerEach(t, 16, second, func(i int, m *member) { m.move(t, s, s.brokers[i%2], -1) })
	testerKill(t, dead...)
	killed := time.Now()
	time.Sleep(8 * time.Second)
	standing := 0
	for _, m := range moved {
		if m.old.open() {
			standing++
		}
	}
	found, open := valueOf[int](t, s, `select count(*) from nats_cuts where found_at is not null`), valueOf[int](t, s, `select count(*) from nats_cuts where finished_at is null`)
	t.Logf("SEEN | %s: both were killed %s after the first change; 8 s later %d of %d old connections stand, %d rows are found and %d are open", what, killed.Sub(first[0].asked).Round(time.Millisecond), standing, len(moved), found, open)
	if standing == 0 {
		t.Errorf("UNKNOWN: no old connection stood when both brokers were dead, so this round shows nothing")
	}
	s.brokers = nil
	s.startCutting(t, []string{offersNative}, []string{offersNative})
	ready := time.Now()
	t.Logf("SEEN | %s: two new ones serve %s after the kill", what, ready.Sub(killed).Round(time.Millisecond))
	testerEach(t, 16, moved, func(i int, m *member) { m.comeBack(t, s, s.brokers[i%2], i) })
	requireOldGone(t, what, all, func(m *member) time.Time { return ready })
	signIns(t, what, all)
	time.Sleep(12 * time.Second)
	requireStay(t, what, all, nil)
	s.requireRowsDone(t, what, all, 30*time.Second)
	s.requireOldTokensRefused(t, what, all, 5)
	s.requireCutsOnlyOf(t, what, slices.Concat(dead, s.brokers), movedUsers(all))
}

func TestTesterAServerOfTheHubStartsAgainInTheMiddleOfACut(t *testing.T) {
	const what = "HUB SERVER"
	s := testerStand(t)
	all := s.members(t, "hub", 120, func(i int) bool { return i/6%2 == 0 })
	s.mailToAll(t, all)
	var moved, ofTwo []*member
	for _, m := range all {
		if m.moves {
			moved = append(moved, m)
		}
		if m.place == 1 && !m.moves {
			ofTwo = append(ofTwo, m)
		}
	}
	first, second := moved[:len(moved)/2], moved[len(moved)/2:]
	testerEach(t, 16, first, func(i int, m *member) { m.move(t, s, s.brokers[i%2], -1) })
	s.awaitRow(t, first[0].row, "to be found", `found_at is not null`)
	testerEach(t, 16, second, func(i int, m *member) { m.move(t, s, s.brokers[i%2], -1) })
	atTwo := 0
	for _, m := range moved {
		if m.place == 1 && m.old.open() {
			atTwo++
		}
	}
	s.hubs[1].TesterKill(t)
	killed := time.Now()
	t.Logf("SEEN | %s: n2 was killed %s after the first change, with %d old connections of moved sessions still on it", what, killed.Sub(first[0].asked).Round(time.Millisecond), atTwo)
	time.Sleep(3 * time.Second)
	s.hubs[1].TesterStartAgain(t)
	back := time.Now()
	for _, m := range ofTwo {
		if m.old.open() {
			t.Logf("SEEN | %s: %s does not know yet that n2 died", what, m.name)
		}
	}
	returning := slices.Concat(ofTwo, moved)
	testerEach(t, 24, returning, func(i int, m *member) {
		if m.moves {
			m.comeBack(t, s, s.brokers[i%2], 1)
			return
		}
		m.again = m.signInTried(t, s, m.url(s, 1), m.token)
		m.again.hear(t, relaywire.DeliverSubject(m.name))
	})
	t.Logf("SEEN | %s: n2 is back %s after the kill, and %d sessions signed in there within %s, %d of them not moved", what, back.Sub(killed).Round(time.Millisecond), len(returning), time.Since(back).Round(time.Millisecond), len(ofTwo))
	requireOldGone(t, what+" since the change", all, func(m *member) time.Time { return m.asked })
	open := valueOf[int](t, s, `select count(*) from nats_cuts where finished_at is null`)
	t.Logf("SEEN | %s: %d rows are open once all are back at n2", what, open)
	time.Sleep(20 * time.Second)
	requireStay(t, what, all, func(m *member) bool { return m.place == 1 })
	s.requireRowsDone(t, what, all, 60*time.Second)
	s.requireOldTokensRefused(t, what, all, 5)
	s.requireCutsOnlyOf(t, what, s.brokers, movedUsers(all))
}

func without(env []string, names ...string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(each string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(each, name+"=") })
	})
}

// testerOff runs one side without the cut, and answers what it saw, for a comparison.
func (s *cutStand) testerOff(t *testing.T, what string) (seen map[string]string, all []*member) {
	t.Helper()
	seen = map[string]string{}
	all = s.members(t, strings.ToLower(what), 36, func(i int) bool { return i/6%2 == 0 })
	s.mailToAll(t, all)
	pod := uuid.NewString()
	podToken := s.podToken(t, pod)
	service := watch(requireServiceIn(t, s.hubs[0].URL(), podToken, "the pod"))
	var moved []*member
	for _, m := range all {
		if m.moves {
			moved = append(moved, m)
		}
	}
	testerEach(t, 8, moved, func(i int, m *member) { m.move(t, s, s.brokers[i%2], i) })
	signIns(t, what, all)
	status := s.testerPost(t, s.operatorToken(t), `{"pod_uid":"`+pod+`","reason":"example"}`)
	t.Logf("SEEN | %s: an end of a pod = %d", what, status)
	seen["end"] = strconv.Itoa(status)
	time.Sleep(20 * time.Second)
	standing, hears := 0, 0
	for _, m := range moved {
		if m.old.open() {
			standing++
		}
		if last := m.old.last.Load(); last != nil && time.Since(*last) < time.Second {
			hears++
		}
	}
	seen["old connections that stand 20 s after"] = fmt.Sprintf("%d of %d, %d hear mail", standing, len(moved), hears)
	seen["the pod's connection stands"] = strconv.FormatBool(service.open())
	if conn, err := serviceAt(s.hubs[1].URL(), podToken); err == nil {
		conn.Close()
		seen["the pod signs in again"] = "in"
	} else {
		seen["the pod signs in again"] = err.Error()
	}
	requireStay(t, what, all, nil)
	refused := 0
	for _, m := range moved {
		if conn, err := m.signInAt(m.url(s, 0), m.token); err == nil {
			conn.Close()
		} else if errors.Is(err, nats.ErrAuthorization) {
			refused++
		}
	}
	seen["old tokens refused"] = fmt.Sprintf("%d of %d", refused, len(moved))
	cuts, logins := 0, 0
	for _, broker := range s.brokers {
		cuts += len(recordsWith(broker.Log(), cutOfOne, nil))
		logins += len(recordsWith(broker.Log(), cutSignedIn, nil))
	}
	seen["cuts and logins of the cut in the log"] = fmt.Sprintf("%d and %d", cuts, logins)
	for name, value := range seen {
		t.Logf("SEEN | %s: %s: %s", what, name, value)
	}
	return seen, all
}

func TestTesterTheCutIsOff(t *testing.T) {
	s := testerStand(t)
	on := slices.Clone(s.env)
	services := ""
	for _, each := range on {
		if strings.HasPrefix(each, "BROKER_NATS_SERVICES=") {
			services = strings.Replace(each, " connection-cut/-/*="+cutBroker, "", 1)
		}
	}
	s.env = append(without(on, "BROKER_NATS_SERVICES", "BROKER_NATS_SERVER_NAMES"), services)
	change := s.binary
	main := os.Getenv("TESTER_MAIN_BINARY")
	if main == "" {
		t.Fatal("UNKNOWN: TESTER_MAIN_BINARY names no broker of main")
	}
	s.binary = main
	s.start(t, []string{offersNative}, []string{offersNative})
	before, _ := s.testerOff(t, "MAIN")
	s.binary = change
	s.start(t, []string{offersNative}, []string{offersNative})
	if state := len(recordsWith(s.brokers[0].Log(), "NATS connection cut", map[string]any{"state": "off"})); state != 1 {
		t.Errorf("UNMET | OFF: the start logs %d lines that the cut is off, want one", state)
	}
	stored := valueOf[int](t, s, `select count(*) from nats_ended`)
	after, all := s.testerOff(t, "OFF")
	if ended := valueOf[int](t, s, `select count(*) from nats_ended`); ended != stored {
		t.Errorf("UNMET | OFF: %d ends are stored while the cut is off", ended-stored)
	}
	for name, value := range after {
		if name != "end" && before[name] != value {
			t.Errorf("UNMET | OFF: %s: %s, and on main: %s", name, value, before[name])
		}
	}
	if after["end"] != "409" {
		t.Errorf("UNMET | OFF: an end of a pod = %s, want 409", after["end"])
	}

	const past = 20000
	if _, err := s.db.Exec(t.Context(), `insert into nats_cuts (kind, record, cause, session)
		select 'path', encode(sha256(n::text::bytea), 'hex'), 'path_changed', 'ses_past_' || n from generate_series(1, $1::int) n`, past); err != nil {
		t.Fatal(err)
	}
	s.env = on
	began := time.Now()
	s.startCutting(t, []string{offersNative}, []string{offersNative})
	ready := time.Now()
	t.Logf("SEEN | SWITCHED ON: the brokers serve and cut %s after the start began, with %d rows from before", ready.Sub(began).Round(time.Millisecond), valueOf[int](t, s, `select count(*) from nats_cuts`))
	requireOldGone(t, "SWITCHED ON", all, func(m *member) time.Time { return ready })
	more := s.members(t, "more", 24, func(i int) bool { return i/6%2 == 0 })
	s.mailToAll(t, more)
	var moved []*member
	for _, m := range more {
		if m.moves {
			moved = append(moved, m)
		}
	}
	testerEach(t, 8, moved, func(i int, m *member) { m.move(t, s, s.brokers[i%2], i) })
	requireOldGone(t, "SWITCHED ON, beside the rows from before", more, func(m *member) time.Time { return m.asked })
	s.requireRowsDone(t, "SWITCHED ON", slices.Concat(all, more), 60*time.Second)
	open := valueOf[int](t, s, `select count(*) from nats_cuts where finished_at is null`)
	for open > 0 && time.Since(ready) < 2*time.Minute {
		time.Sleep(200 * time.Millisecond)
		open = valueOf[int](t, s, `select count(*) from nats_cuts where finished_at is null`)
	}
	t.Logf("SEEN | SWITCHED ON: %d rows from before are open %s after the brokers serve", open, time.Since(ready).Round(time.Millisecond))
	if open > 0 {
		t.Errorf("UNMET | SWITCHED ON: %d rows are never done", open)
	}
	requireStay(t, "SWITCHED ON", slices.Concat(all, more), nil)
	s.requireCutsOnlyOf(t, "SWITCHED ON", s.brokers, movedUsersAlsoOfMain(all, more))
	for process, broker := range s.brokers {
		late := scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_cut_looks_late_total")
		t.Logf("SEEN | SWITCHED ON: process %d counts late looks %v and overdue ends %v", process, late, scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_cut_overdue_total"))
	}
}

func movedUsersAlsoOfMain(all, more []*member) map[string]bool {
	may := movedUsers(slices.Concat(all, more))
	for i := range 36 {
		if i/6%2 == 0 {
			may[fmt.Sprintf("session/ses_main_%d", i)] = true
		}
	}
	return may
}

// testerEndsUnread asks for a move and an end while the ends of pods and accounts cannot be read.
func (s *cutStand) testerEndsUnread(t *testing.T, what string, m *member) {
	t.Helper()
	call := func(method, path, body string) (int, string, string) {
		request, err := http.NewRequestWithContext(t.Context(), method, "http://"+s.brokers[0].Addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+s.operatorToken(t))
		request.Header.Set("Content-Type", "application/json")
		response, err := brokerHTTP.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var answer map[string]any
		_ = json.NewDecoder(response.Body).Decode(&answer)
		return response.StatusCode, response.Header.Get("Retry-After"), fmt.Sprint(answer["error"])
	}
	if _, err := s.db.Exec(t.Context(), `alter table nats_ended rename to nats_ended_away`); err != nil {
		t.Fatal(err)
	}
	asked, _ := json.Marshal(pathAsked{Transfer: moveID(int(s.moves.Add(1))), From: "legacy", To: "native", After: strings.Repeat("0", 64)})
	for name, each := range map[string][3]string{
		"a read of a path": {http.MethodGet, "/v1/nats/sessions/" + m.name + "/path", ""},
		"a move":           {http.MethodPut, "/v1/nats/sessions/" + m.name + "/path", string(asked)},
	} {
		status, after, word := call(each[0], each[1], each[2])
		t.Logf("SEEN | %s: while the ends cannot be read, %s = %d %q, Retry-After %q", what, name, status, word, after)
		if status != http.StatusServiceUnavailable || after == "" || word != "try_again" {
			t.Errorf("UNMET | %s: while the ends cannot be read, %s = %d %q with Retry-After %q, want 503 try_again with one", what, name, status, word, after)
		}
	}
	if _, err := s.db.Exec(t.Context(), `alter table nats_ended_away rename to nats_ended`); err != nil {
		t.Fatal(err)
	}
	status, _, word := call(http.MethodGet, "/v1/nats/sessions/"+m.name+"/path", "")
	if status != http.StatusOK {
		t.Errorf("UNMET | %s: a read of a path once the ends can be read again = %d %q, want 200", what, status, word)
	}
}
