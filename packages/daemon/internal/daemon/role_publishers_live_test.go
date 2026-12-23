//go:build e2e

// The real-listener drivers of scripts/e2e/role-publishers-retry.sh. The gateway
// changes requests and dependency state, never listener responses. Its NATS proxy
// can leave an agent-subject publish unanswered while passing all registry reads.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const rpStream = "ENVOY_NOTIFICATIONS"
const rpKeptPrefix = "notifications.envoy.kept.role."
const rpForwardPrefix = "envoy.role.forward."

// rpBunTopic is the role topic of the Bun publishers, which name no topic of
// their own at /begin: the architect of LEGION-9001 in project legion.
const rpBunTopic = "notifications.role.legion-legion-legion-9001-architect"

// rpSealedHolder holds rpBunTopic's role through row b (begin).
const rpSealedHolder = "ses_role_publish_sealed_holder"

type rpCase struct {
	Row            string `json:"row"`
	Variant        string `json:"variant"`
	ExpectedStatus int    `json:"expectedStatus"`
	ExpectedCode   string `json:"expectedCode"`
}

type rpBegin struct {
	rpCase
	Publisher string `json:"publisher"`
	Topic     string `json:"topic"`
	Holder    string `json:"holderSessionId"`
}

type rpStarted struct {
	ID             string `json:"id"`
	ListenerURL    string `json:"listenerUrl"`
	Topic          string `json:"topic"`
	Role           string `json:"role"`
	Source         string `json:"sourceSessionId"`
	Holder         string `json:"holderSessionId"`
	NextHolder     string `json:"nextHolderSessionId"`
	Now            int64  `json:"nowMs"`
	OutboxIDFloor  int64  `json:"outboxIdFloor"`
	ExpectedStatus int    `json:"expectedStatus"`
	ExpectedCode   string `json:"expectedCode"`
}

// rpSend records one listener answer and equality facts about the credential that reached it.
// The gateway keeps headers and broker responses private; no credential fingerprint is evidence.
type rpSend struct {
	Key              string `json:"key"`
	Topic            string `json:"topic"`
	Source           string `json:"sourceSessionId"`
	Status           int    `json:"status"`
	Code             string `json:"code"`
	Body             string `json:"body"`
	At               int64  `json:"atMs"`
	RetryAfter       int    `json:"retryAfterSeconds"`
	RetryAfterHeader string `json:"retryAfterHeader"`
	rpPresentation
}

type rpFrame struct {
	Event   string `json:"eventId"`
	Subject string `json:"subject,omitempty"`
	Session string `json:"sessionId,omitempty"`
	Key     string `json:"key"`
}

type rpObserved struct {
	Sends     []rpSend  `json:"sends"`
	Stored    []rpFrame `json:"stored"`
	Kept      []rpFrame `json:"kept"`
	Delivered []rpFrame `json:"delivered"`
	Stalled   int64     `json:"stalledPublishes"`
	Finished  bool      `json:"finished,omitempty"`
}

type rpRun struct {
	Row     string
	Variant string
	rpStarted
	sends        []rpSend
	delivered    []rpFrame
	key          string
	wireKey      string
	firstSeq     uint64
	stalledAt    int64
	prepared     bool
	presentation string // private: compared with the next send, never serialized
	subs         []*nats.Subscription

	// A failed or unconfirmed clock release prevents the next case from starting.
	brokerClockHeld bool
}

type rpControl struct {
	t            *testing.T
	mu           sync.Mutex
	active       *rpRun
	completed    map[string]rpObserved
	seq          int64
	listener     string
	openListener string
	url          string
	conn         *nats.Conn
	js           nats.JetStreamContext
	client       *http.Client
	// bearer is the listener's ENVOY_API_TOKEN, a random value the shell writes
	// for this run alone to ROLE_PUBLISH_BEARER_FILE.
	bearer   string
	stall    atomic.Bool
	stalled  atomic.Int64
	stop     chan struct{}
	stopOnce sync.Once
	// broker is the secrets broker the listener asks about each broker token, and the publishers
	// of row f trade at (role_publishers_auth_live_test.go).
	broker *rpBroker
}

// This service is a helper process of the live rig, with no publisher verdict of
// its own. Missing inputs fail rather than silently removing the live proof.
func TestRolePublishersLiveControl(t *testing.T) {
	t.Parallel()
	file, natsURL, bearerFile := os.Getenv("ROLE_PUBLISH_SERVICE_FILE"), os.Getenv("ROLE_PUBLISH_NATS_URL"), os.Getenv("ROLE_PUBLISH_BEARER_FILE")
	if file == "" || natsURL == "" || bearerFile == "" {
		t.Fatal("run bash scripts/e2e/role-publishers-retry.sh: ROLE_PUBLISH_SERVICE_FILE, ROLE_PUBLISH_NATS_URL and ROLE_PUBLISH_BEARER_FILE are required")
	}
	read, err := os.ReadFile(bearerFile)
	if err != nil {
		t.Fatalf("read the run's bearer from ROLE_PUBLISH_BEARER_FILE: %v", err)
	}
	bearer := strings.TrimSpace(string(read))
	if bearer == "" {
		t.Fatal("ROLE_PUBLISH_BEARER_FILE names an empty file: the shell writes the run's bearer there")
	}
	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	transport := rpTransport()
	defer transport.CloseIdleConnections()
	c := &rpControl{t: t, conn: conn, js: js, client: &http.Client{Transport: transport}, stop: make(chan struct{}), completed: map[string]rpObserved{}, bearer: bearer, broker: &rpBroker{}}
	proxy, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	go c.proxyNATS(proxy, strings.TrimPrefix(strings.Split(natsURL, ",")[0], "nats://"))
	server := httptest.NewServer(http.HandlerFunc(c.serve))
	defer server.Close()
	c.url = server.URL
	data, err := json.Marshal(map[string]string{"controlUrl": server.URL, "proxyNatsUrl": "nats://" + proxy.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the live publisher shell to stop its control service", c.stop)
}

func (c *rpControl) proxyNATS(listener net.Listener, upstream string) {
	for {
		down, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer down.Close()
			up, err := net.Dial("tcp", upstream)
			if err != nil {
				return
			}
			defer up.Close()
			done := make(chan struct{})
			go func() { _, _ = io.Copy(down, up); _ = down.Close(); close(done) }()
			reader := bufio.NewReader(down)
			for {
				line, err := reader.ReadBytes('\n')
				if err != nil {
					break
				}
				fields := strings.Fields(string(line))
				var payload []byte
				publish := len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB")
				if publish {
					size, err := strconv.Atoi(fields[len(fields)-1])
					if err != nil || size < 0 {
						break
					}
					payload = make([]byte, size+2)
					if _, err := io.ReadFull(reader, payload); err != nil {
						break
					}
					if c.stall.Load() && strings.HasPrefix(fields[1], "notifications.agent.") {
						c.stalled.Add(1)
						continue // Nothing reached NATS; its request gets no acknowledgement.
					}
				}
				if _, err := up.Write(line); err != nil {
					break
				}
				if len(payload) != 0 {
					if _, err := up.Write(payload); err != nil {
						break
					}
				}
			}
			_ = up.Close()
			<-done
		}()
	}
}

func rpCases(row, publisher string) []rpCase {
	if !rpRowListed(row) {
		return nil
	}
	if row != rpAuthRow && (publisher == "omp-reminder" || publisher == "claude-reminder") {
		return nil
	}
	switch row {
	case "a":
		return []rpCase{{row, "publish-stalls", 503, ""}}
	case "b":
		return []rpCase{{row, "sealed-stream", 409, "stream_refused"}}
	case "c":
		return []rpCase{
			{row, "400-invalid-message", 400, ""}, {row, "401-bearer", 401, ""},
			{row, "403-capability", 403, "capability"}, {row, "403-publish-denied", 403, ""},
			{row, "405-method", 405, ""}, {row, "409-withdrawn-key", 409, ""},
			{row, "413-body", 413, ""}, {row, "415-content-type", 415, ""},
			{row, "421-host", 421, ""},
		}
	case "d":
		if publisher == "stall-teller" || publisher == "phase-reminder" {
			return []rpCase{{row, "sender-rate", 429, "sender_rate_limited"}}
		}
		return []rpCase{{row, "sender-rate", 200, ""}}
	case "e":
		status := 404
		if publisher == "stall-teller" || publisher == "phase-reminder" {
			status = 202
		}
		return []rpCase{{row, "unclaimed", status, "unclaimed"}, {row, "holder_lapsed", status, "holder_lapsed"}, {row, "holder_unresponsive", status, "holder_lapsed"}}
	case rpAuthRow:
		return rpAuthCases(publisher)
	}
	return nil
}

func (c *rpControl) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/oauth/introspect":
		c.broker.introspect(w, r)
		return
	case "/v1/oauth/token":
		c.broker.trade(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		c.forward(w, r)
		return
	}
	var err error
	switch r.URL.Path {
	case "/listener":
		var input struct {
			URL     string `json:"url"`
			OpenURL string `json:"openUrl"`
		}
		if err = json.NewDecoder(r.Body).Decode(&input); err == nil {
			c.mu.Lock()
			c.listener, c.openListener = input.URL, input.OpenURL
			c.mu.Unlock()
			rpJSON(w, map[string]bool{"bound": true})
		}
	case "/ready":
		c.mu.Lock()
		ready := c.listener != "" && c.openListener != ""
		c.mu.Unlock()
		if ready {
			rpJSON(w, map[string]bool{"ready": true})
		} else {
			http.Error(w, "the shell has not bound the listeners", 503)
		}
	case "/cases":
		cases := rpCases(r.URL.Query().Get("row"), r.URL.Query().Get("publisher"))
		if len(cases) == 0 {
			err = errors.New("unknown publisher row")
		} else {
			rpJSON(w, map[string]any{"cases": cases})
		}
	case "/begin":
		var input rpBegin
		if err = json.NewDecoder(r.Body).Decode(&input); err == nil {
			var started rpStarted
			started, err = c.begin(input)
			if err == nil {
				rpJSON(w, started)
			}
		}
	case "/release", "/finish":
		var input struct {
			ID string `json:"id"`
		}
		if err = json.NewDecoder(r.Body).Decode(&input); err == nil {
			c.mu.Lock()
			if c.active == nil || c.active.ID != input.ID {
				err = errors.New("case is not active")
			} else if c.active.brokerClockHeld {
				err = errors.New("broker-429 setup: the listener clock hold has not been released")
			} else if r.URL.Path == "/release" {
				err = c.release(c.active)
				if err == nil {
					rpJSON(w, map[string]bool{"released": true})
				}
			} else {
				var observed rpObserved
				observed, err = c.observe(c.active)
				if err == nil {
					observed.Finished = true
					c.completed[input.ID] = observed
					c.stall.Store(false)
					for _, sub := range c.active.subs {
						_ = sub.Unsubscribe()
					}
					c.active = nil
					rpJSON(w, observed)
				}
			}
			c.mu.Unlock()
		}
	case "/observed":
		c.mu.Lock()
		id := r.URL.Query().Get("id")
		if c.active != nil && c.active.ID == id {
			var observed rpObserved
			observed, err = c.observe(c.active)
			if err == nil {
				rpJSON(w, observed)
			}
		} else if observed, ok := c.completed[id]; ok {
			rpJSON(w, observed)
		} else {
			err = errors.New("unknown case")
		}
		c.mu.Unlock()
	case "/revoke":
		// Row f's broker-401 case: the broker ends the tokens it traded for a session, as a revoke does.
		var input struct {
			ID      string `json:"id"`
			Session string `json:"session"`
		}
		if err = json.NewDecoder(r.Body).Decode(&input); err == nil {
			c.mu.Lock()
			active := c.active
			c.mu.Unlock()
			if active == nil || active.ID != input.ID || active.Row != rpAuthRow {
				err = errors.New("case is not an active case of the auth row")
			} else {
				rpJSON(w, map[string]int{"ended": c.broker.end(input.Session)})
			}
		}
	case "/trades":
		rpJSON(w, map[string]any{"trades": c.broker.trades(r.URL.Query().Get("session"))})
	case "/stop":
		rpJSON(w, map[string]bool{"stopped": true})
		c.stopOnce.Do(func() { close(c.stop) })
	default:
		http.NotFound(w, r)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func rpJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// begin starts with a live holder even for e. The gateway removes that holder
// immediately before the first publish, after any controllerHolds preflight.
//
// Row b seals ENVOY_NOTIFICATIONS at its first case and leaves it sealed: a sealed
// stream cannot be unsealed, and a delete and re-add under the live listener takes
// every durable consumer of the listener with it. So row b runs last
// (scripts/e2e/role-publishers-retry.sh), and a case of any other row is refused on
// a sealed stream. On a sealed stream the listener still registers a session, creates
// its consumer and takes a claim of a role nobody or the claimant itself holds, but
// it cannot store the takeover record of a role another session holds, so it refuses
// that claim with a 503. So every row-b case claims a role its holder already holds:
// a daemon flow's role its own holder claimed again at row e's /release, and the Bun
// publishers' role rpSealedHolder, which the first row-b case claims before it seals.
func (c *rpControl) begin(input rpBegin) (rpStarted, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil {
		return rpStarted{}, errors.New("finish the active case before beginning another")
	}
	cases := rpCases(input.Row, input.Publisher)
	which := slices.IndexFunc(cases, func(item rpCase) bool { return item.Variant == input.Variant })
	if which < 0 {
		return rpStarted{}, errors.New("the requested variant is not listed for this row")
	}
	input.rpCase = cases[which]
	c.seq++
	id := fmt.Sprintf("case-%d", c.seq)
	info, err := c.js.StreamInfo(rpStream)
	if err != nil {
		return rpStarted{}, fmt.Errorf("read the listener's stream: %w", err)
	}
	if info.Config.Sealed && input.Row != "b" {
		return rpStarted{}, fmt.Errorf("%s is sealed: row b seals it once and never unseals it, so it runs last, and a row-%s case after it cannot run", rpStream, input.Row)
	}
	topic := input.Topic
	if topic == "" {
		topic = rpBunTopic
	}
	role := strings.TrimPrefix(topic, notify.RoleTopicPrefix)
	holder := input.Holder
	if holder == "" && input.Row == "b" {
		holder = rpSealedHolder
	}
	if holder == "" {
		holder = fmt.Sprintf("ses_role_publish_holder_%d", c.seq)
	}
	next := fmt.Sprintf("ses_role_publish_next_%d", c.seq)
	if input.Publisher != "stall-teller" && input.Publisher != "phase-reminder" {
		next = holder
	}
	started := rpStarted{ID: id, ListenerURL: c.url, Topic: topic, Role: role, Source: fmt.Sprintf("ses_role_publish_source_%d", c.seq), Holder: holder, NextHolder: next,
		Now: time.Now().UnixMilli(), OutboxIDFloor: 100000 * c.seq, ExpectedStatus: input.ExpectedStatus, ExpectedCode: input.ExpectedCode}
	run := &rpRun{Row: input.Row, Variant: input.Variant, rpStarted: started, sends: []rpSend{}, delivered: []rpFrame{}, firstSeq: info.State.LastSeq + 1, stalledAt: c.stalled.Load()}
	c.active = run
	if err := c.register(run, started.Source, false); err != nil {
		c.active = nil
		return rpStarted{}, err
	}
	if err := c.register(run, holder, input.Row != "e"); err != nil {
		c.active = nil
		return rpStarted{}, err
	}
	if err := c.claim(holder, role); err != nil {
		c.active = nil
		return rpStarted{}, err
	}
	if input.Row == "b" && !info.Config.Sealed {
		// The Bun publishers' role goes to rpSealedHolder now, while the takeover
		// record from its row-e holder can still be stored.
		if err := c.register(run, rpSealedHolder, false); err != nil {
			c.active = nil
			return rpStarted{}, err
		}
		if err := c.claim(rpSealedHolder, strings.TrimPrefix(rpBunTopic, notify.RoleTopicPrefix)); err != nil {
			c.active = nil
			return rpStarted{}, err
		}
		config := info.Config
		config.Sealed = true
		if _, err := c.js.UpdateStream(&config); err != nil {
			c.active = nil
			return rpStarted{}, err
		}
	}
	c.stall.Store(input.Row == "a")
	return started, nil
}

// rpAnswer is one answer of the listener to the control: its status, its Retry-After header and
// its body.
type rpAnswer struct {
	status     int
	retryAfter string
	body       []byte
}

func (c *rpControl) call(method, path string, body any) (rpAnswer, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return rpAnswer{}, err
	}
	req, err := http.NewRequestWithContext(testwait.Context(c.t), method, c.listener+path, bytes.NewReader(data))
	if err != nil {
		return rpAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.bearer)
	response, err := c.client.Do(req)
	if err != nil {
		return rpAnswer{}, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return rpAnswer{status: response.StatusCode, retryAfter: response.Header.Get("Retry-After"), body: answer}, err
}

func (c *rpControl) api(method, path string, body any) (int, []byte, error) {
	answer, err := c.call(method, path, body)
	return answer.status, answer.body, err
}

func (c *rpControl) requireAPI(method, path string, body any) ([]byte, error) {
	status, answer, err := c.api(method, path, body)
	if err == nil && status/100 != 2 {
		err = fmt.Errorf("%s %s answered %d: %s", method, path, status, answer)
	}
	return answer, err
}

// rpRegistrationRetried names the reasons of the 503s the listener refuses a registration with
// for a cause that may pass of itself (deliveryRefusal's status in
// packages/envoy/cmd/listener/session_delivery.go, and its refused): a consumer call that failed,
// a NATS user that may not manage session consumers, and a stream at its consumer cap.
var rpRegistrationRetried = []string{"consumer_error", "no_grant", "consumer_limit"}

// rpRegistrationTryAgain reports whether answer is one the listener means a registration to be
// sent again on, and names it: a 503 whose reason is in rpRegistrationRetried, or a 503 that
// carries Retry-After, which the listener writes on a registration whose store work or consumer
// call the bus did not answer, or whose write another writer beat (writeBusUnavailable and
// writeNATSError in packages/envoy/cmd/listener/api.go). Every other answer is final.
func rpRegistrationTryAgain(answer rpAnswer) (string, bool) {
	if answer.status != http.StatusServiceUnavailable {
		return "", false
	}
	var refusal struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(answer.body, &refusal) == nil && slices.Contains(rpRegistrationRetried, refusal.Reason) {
		return refusal.Reason, true
	}
	if answer.retryAfter != "" {
		return "Retry-After " + answer.retryAfter, true
	}
	return "", false
}

// register registers session for run's case, as a real client registers: an answer the listener
// means to be sent again on (rpRegistrationTryAgain) is sent again after envoy-client's own pause
// between two attempts (sessiontiming.CallRetryDelay), each such answer logged on the control's
// output with the case's id. It gives up, returning the last answer, once the next attempt would
// start after one live window from the first (sessiontiming.LiveWindow, the longest a real session
// goes between two registrations that land and stays live), or later than the control's own
// deadline allows (testwait.Bounded, keeping one attempt's time, sessiontiming.CallTimeout).
// Every other answer that is not 2xx fails at once.
func (c *rpControl) register(run *rpRun, session string, relay bool) error {
	request := map[string]any{
		"session_id": session, "title": "role publisher live holder", "topics": []string{}, "self_subscribed": true,
		"capabilities": []string{"prompt", "steer", "btw"}, "delivery": map[string]any{"consumer": true, "epoch": run.ID + session},
	}
	const path = "/v1/interests/subscribe"
	giveUp := time.Now().Add(testwait.Bounded(c.t, sessiontiming.LiveWindow, sessiontiming.CallTimeout))
	var answer rpAnswer
	for attempt := 1; ; attempt++ {
		var err error
		if answer, err = c.call(http.MethodPost, path, request); err != nil {
			return err
		}
		if answer.status/100 == 2 {
			break
		}
		why, again := rpRegistrationTryAgain(answer)
		if !again {
			return fmt.Errorf("POST %s answered %d: %s", path, answer.status, answer.body)
		}
		if !time.Now().Add(sessiontiming.CallRetryDelay).Before(giveUp) {
			return fmt.Errorf("%s: gave up registering %s again after %d attempts: POST %s answered %d: %s", run.ID, session, attempt, path, answer.status, answer.body)
		}
		c.t.Logf("%s: POST %s of %s answered %d %s at attempt %d; registering it again in %s", run.ID, path, session, answer.status, why, attempt, sessiontiming.CallRetryDelay)
		time.Sleep(sessiontiming.CallRetryDelay)
	}
	if !relay {
		return nil
	}
	var response listenerwire.SubscribeResponse
	if err := json.Unmarshal(answer.body, &response); err != nil {
		return err
	}
	if response.Delivery == nil || response.Delivery.Subject == "" {
		return fmt.Errorf("registration of %s named no consumer relay: %s", session, answer.body)
	}
	sub, err := c.conn.Subscribe(response.Delivery.Subject, func(msg *nats.Msg) {
		if msg.Header.Get("Envoy-Probe") == "1" {
			_ = msg.Respond([]byte("done"))
			return
		}
		var frame listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &frame); err != nil {
			c.t.Errorf("decode the real session relay: %v", err)
			return
		}
		c.mu.Lock()
		if c.active == run {
			run.delivered = append(run.delivered, rpFrame{Event: frame.EventID, Session: session, Key: frame.DedupeKey})
		}
		c.mu.Unlock()
		_ = msg.Respond([]byte("received"))
		_ = msg.Respond([]byte("done"))
	})
	if err != nil {
		return err
	}
	run.subs = append(run.subs, sub)
	return c.conn.FlushWithContext(testwait.Context(c.t))
}

func (c *rpControl) claim(session, role string) error {
	_, err := c.requireAPI(http.MethodPost, "/v1/roles/set", map[string]any{"session_id": session, "role": role})
	return err
}

func (c *rpControl) release(run *rpRun) error {
	c.stall.Store(false)
	if run.Row != "e" {
		return nil
	}
	if err := c.register(run, run.NextHolder, true); err != nil {
		return err
	}
	return c.claim(run.NextHolder, run.Role)
}

// noHolder changes the server's registry records, not its HTTP answers. The
// synchronous role lookup below confirms the real listener has observed the change.
func (c *rpControl) noHolder(run *rpRun) error {
	bucket, key := "envoy_roles", run.Role
	if run.Variant != "unclaimed" {
		bucket, key = "envoy_sessions", run.rpStarted.Holder
	}
	kv, err := c.js.KeyValue(bucket)
	if err != nil {
		return err
	}
	if run.Variant == "holder_unresponsive" {
		entry, err := kv.Get(key)
		if err != nil {
			return err
		}
		var session map[string]any
		if err := json.Unmarshal(entry.Value(), &session); err != nil {
			return err
		}
		session["updated_at"] = time.Now().Add(-6 * time.Minute).UnixMilli()
		body, err := json.Marshal(session)
		if err != nil {
			return err
		}
		_, err = kv.Put(key, body)
		if err != nil {
			return err
		}
	} else if err := kv.Delete(key); err != nil {
		return err
	}
	testwait.Until(c.t, "the listener to read the role's no-holder state", func() (string, bool) {
		status, body, err := c.api(http.MethodGet, "/v1/roles/"+run.Role, nil)
		var answer struct {
			Reason string `json:"reason"`
			State  string `json:"holder_state"`
		}
		_ = json.Unmarshal(body, &answer)
		want := run.Variant
		if want == "holder_unresponsive" {
			want = "holder_lapsed"
		}
		return fmt.Sprintf("%d %s (%v)", status, body, err), err == nil && status == 404 && answer.Reason == want &&
			(run.Variant != "holder_unresponsive" || answer.State == "unresponsive")
	})
	return nil
}

func (c *rpControl) forward(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	run, listener := c.active, c.listener
	if run == nil || r.URL.Path != "/v1/messages/publish" {
		c.mu.Unlock()
		row := ""
		if run != nil {
			row = run.Row
		}
		c.pass(w, r, listener, nil, row)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		c.mu.Unlock()
		http.Error(w, err.Error(), 500)
		return
	}
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		c.mu.Unlock()
		http.Error(w, err.Error(), 500)
		return
	}
	key, _ := fields["dedupe_key"].(string)
	wireKey := key
	if key == "" {
		key, _ = fields["idempotency_key"].(string)
		wireKey = "publish." + key
	}
	source, _ := fields["source_session"].(string)
	topic, _ := fields["topic"].(string)
	if run.key == "" {
		run.key, run.wireKey = key, wireKey
	}
	clockHeld := false
	releaseClock := func() error {
		if !clockHeld {
			return nil
		}
		clockHeld = false
		return c.releaseBrokerClock(run)
	}
	defer func() {
		if err := releaseClock(); err != nil {
			c.t.Errorf("%s/%s setup: %v", run.Row, run.Variant, err)
		}
	}()
	if !run.prepared {
		run.prepared = true
		if run.Row == "e" {
			err = c.noHolder(run)
		}
		if run.Row == "c" && run.Variant == "409-withdrawn-key" {
			err = c.seedWithdrawn(run, wireKey)
		}
		if run.Row == "c" && run.Variant == "403-publish-denied" {
			// Let the preflight see the registered holder, then move the
			// role to the subject NATS actually denies this listener.
			err = c.register(run, "role_publish_denied", true)
			if err == nil {
				err = c.claim("role_publish_denied", run.Role)
			}
		}
		if run.Row == rpAuthRow && run.Variant == rpBrokerRecovers429 {
			// Wait out a cached affirmative answer in real time before holding its clock.
			if hold := c.broker.cacheHold(r.Header.Get("Authorization")); hold > 0 {
				time.Sleep(hold)
			}
			run.brokerClockHeld, clockHeld = true, true
			var every time.Duration
			every, err = c.brokerClock("hold")
			if err == nil {
				err = c.exhaustTokenChecks(listener, body)
			}
			if err == nil && os.Getenv("ROLE_PUBLISH_BROKER_429_FORWARD_DELAY") != "" {
				// The same delay makes an uncontrolled bucket refill before the actual forward.
				delay := 2 * every
				c.t.Logf("%s/%s setup: delaying the publisher forward by %s (two exported refill intervals)", run.Row, run.Variant, delay)
				time.Sleep(delay)
			}
		}
	}
	if err == nil && run.Row == "d" && len(run.sends) < 5 {
		chargedSource := source
		if chargedSource == "" {
			chargedSource = run.Source
		}
		err = c.precharge(run, chargedSource)
	}
	if err == nil && (run.Row == "c" || run.Variant == rpBrokerFinal403) {
		body, listener, err = c.requestFault(run, r, fields, body)
	}
	c.mu.Unlock()
	if err != nil {
		err = errors.Join(err, releaseClock())
		http.Error(w, "live scenario setup failed: "+err.Error(), 500)
		c.t.Errorf("%s/%s setup: %v", run.Row, run.Variant, err)
		return
	}
	start := time.Now().UnixMilli()
	req, err := http.NewRequestWithContext(r.Context(), r.Method, listener+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	req.Header = r.Header.Clone()
	c.authorize(req.Header, run.Row)
	if run.Row == "c" && run.Variant == "405-method" {
		req.Method = http.MethodGet
	}
	if run.Row == "c" && run.Variant == "401-bearer" {
		// Any value but the run's own bearer is one the listener does not hold.
		req.Header.Set("Authorization", "Bearer "+c.bearer+"x")
	}
	if run.Row == "c" && run.Variant == "421-host" {
		req.Header.Del("Authorization")
		req.Host = "192.0.2.1"
	}
	response, err := c.client.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	var parsed struct {
		Code       string `json:"code"`
		Reason     string `json:"reason"`
		RetryAfter int    `json:"retry_after_seconds"`
	}
	_ = json.Unmarshal(answer, &parsed)
	code := parsed.Code
	if code == "" {
		code = parsed.Reason
	}
	c.mu.Lock()
	run.sends = append(run.sends, rpSend{Key: key, Topic: topic, Source: source, Status: response.StatusCode, Code: code, Body: string(answer), At: start, RetryAfter: parsed.RetryAfter,
		RetryAfterHeader: response.Header.Get("Retry-After"), rpPresentation: c.broker.presentation(req.Header.Get("Authorization"), run.presentation)})
	run.presentation = req.Header.Get("Authorization")
	if run.Row == "a" && response.StatusCode >= 500 {
		c.stall.Store(false)
	}
	c.mu.Unlock()
	if clockHeld {
		if err := rpRequireBrokerRateLimit(response, answer); err != nil {
			// Keep the actual answer intact so the publisher's existing first-send assertion
			// still sees it, including a 200 in the uncontrolled-clock delay proof.
			c.t.Errorf("%s/%s setup: publisher forward: %v", run.Row, run.Variant, err)
		}
		if err := releaseClock(); err != nil {
			http.Error(w, "live scenario setup failed: "+err.Error(), http.StatusInternalServerError)
			c.t.Errorf("%s/%s setup: %v", run.Row, run.Variant, err)
			return
		}
	}
	for name, values := range response.Header {
		if name != "Content-Length" {
			w.Header()[name] = values
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(answer)
}

func (c *rpControl) pass(w http.ResponseWriter, r *http.Request, listener string, body []byte, row string) {
	var input io.Reader = r.Body
	if body != nil {
		input = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, listener+r.URL.RequestURI(), input)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	req.Header = r.Header.Clone()
	c.authorize(req.Header, row)
	response, err := c.client.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer response.Body.Close()
	for name, values := range response.Header {
		if name != "Content-Length" {
			w.Header()[name] = values
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		c.broker.affirmed(req.Header.Get("Authorization"))
	}
}

func (c *rpControl) requestFault(run *rpRun, request *http.Request, fields map[string]any, body []byte) ([]byte, string, error) {
	listener := c.listener
	switch run.Variant {
	case "400-invalid-message":
		fields["message"] = ""
	case "403-capability", rpBrokerFinal403:
		// A mode no holder advertises is a real capability refusal for every
		// payload shape, including the daemon's structured prompt payloads.
		fields["payload"] = `{"delivery":{"mode":"unsupported-live-mode"}}`
	case "413-body":
		fields["message"] = strings.Repeat("x", 5<<20)
	case "415-content-type":
		request.Header.Set("Content-Type", "text/plain")
	case "421-host":
		listener = c.openListener
	}
	encoded, err := json.Marshal(fields)
	return encoded, listener, err
}

func (c *rpControl) precharge(run *rpRun, source string) error {
	body := map[string]any{"topic": "notifications.team.role-publisher-precharge", "message": "consume the source session's sender token", "source_session": source,
		"idempotency_key": fmt.Sprintf("%s-precharge-%d", run.ID, len(run.sends))}
	// A prior token can still be spent from the last precharge. That is the
	// desired state too; either a stored precharge or its 429 proves it empty.
	status, answer, err := c.api(http.MethodPost, "/v1/messages/publish", body)
	if err == nil && status != 200 && status != 429 {
		err = fmt.Errorf("precharge answered %d: %s", status, answer)
	}
	return err
}

// The 409 without stream_refused is a real key conflict. Seed an old-issued
// forward and its withdrawal under the listener's wire IDs; the publisher's
// actual request then meets that frame on the same holder for a different role.
func (c *rpControl) seedWithdrawn(run *rpRun, key string) error {
	role := run.Role + "-original"
	subject := "notifications.agent." + run.rpStarted.Holder
	frame := listenerwire.Envelope{EventID: "role-publish-seed-" + run.ID, Source: "agent", SourceEventID: "role-publish-seed-" + run.ID,
		Topic: notify.RoleTopicPrefix + role, DedupeKey: rpForwardPrefix + key, IssuedAt: time.Now().Add(-2 * time.Hour).UnixMilli(),
		PayloadSummary: "a withdrawn forward of another role", TraceID: "role-publish-seed-" + run.ID}
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	msg := &nats.Msg{Subject: subject, Header: nats.Header{}, Data: data}
	msg.Header.Set(nats.MsgIdHdr, rpForwardPrefix+key+":"+subject)
	ack, err := c.js.PublishMsg(msg)
	if err != nil {
		return err
	}
	markSubject := rpKeptPrefix + role
	sum := sha256.Sum256([]byte(key + ":frame:" + strconv.FormatUint(ack.Sequence, 10)))
	prefix := "agent.takeover."
	if strings.HasPrefix(key, "publish.") {
		prefix = "publish."
	}
	frame.DedupeKey = "withdrawn." + prefix + hex.EncodeToString(sum[:16])
	frame.Payload = ""
	data, err = json.Marshal(frame)
	if err != nil {
		return err
	}
	msg = &nats.Msg{Subject: markSubject, Header: nats.Header{}, Data: data}
	msg.Header.Set(nats.MsgIdHdr, key+":"+markSubject+":frame:"+strconv.FormatUint(ack.Sequence, 10))
	_, err = c.js.PublishMsg(msg)
	return err
}

func (c *rpControl) observe(run *rpRun) (rpObserved, error) {
	result := rpObserved{Sends: slices.Clone(run.sends), Stored: []rpFrame{}, Kept: []rpFrame{}, Delivered: []rpFrame{}, Stalled: c.stalled.Load() - run.stalledAt}
	if run.wireKey == "" {
		return result, nil
	}
	info, err := c.js.StreamInfo(rpStream)
	if err != nil {
		return result, err
	}
	ids := map[string]bool{}
	for seq := max(info.State.FirstSeq, run.firstSeq); seq <= info.State.LastSeq; seq++ {
		msg, err := c.js.GetMsg(rpStream, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return result, err
		}
		var frame listenerwire.Envelope
		if json.Unmarshal(msg.Data, &frame) != nil || strings.HasPrefix(frame.EventID, "role-publish-seed-") {
			continue
		}
		key := strings.TrimPrefix(frame.DedupeKey, rpForwardPrefix)
		if key != run.wireKey && !ids[frame.EventID] {
			continue
		}
		ids[frame.EventID] = true
		item := rpFrame{Event: frame.EventID, Subject: msg.Subject, Key: frame.DedupeKey}
		switch {
		case strings.HasPrefix(msg.Subject, "notifications.agent."):
			result.Stored = append(result.Stored, item)
		case strings.HasPrefix(msg.Subject, rpKeptPrefix) && !strings.HasPrefix(frame.DedupeKey, "withdrawn."):
			result.Kept = append(result.Kept, item)
		}
	}
	for _, frame := range run.delivered {
		if ids[frame.Event] {
			result.Delivered = append(result.Delivered, frame)
		}
	}
	return result, nil
}

// TestRolePublishersLive drives the ten product flows in roleFlows, not a list of
// stand-in Publish calls. Each row goes through RunOnce over a real Postgres row. Row f builds
// each flow's publisher as the daemon's boot does, from a credential (rpDaemonAuthCase); every
// other row publishes through the flow's own plain client (rpDaemonCase).
func TestRolePublishersLive(t *testing.T) {
	t.Parallel()
	control, row := os.Getenv("ROLE_PUBLISH_CONTROL_URL"), os.Getenv("ROLE_PUBLISH_ROW")
	if control == "" || row == "" || os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("run bash scripts/e2e/role-publishers-retry.sh with LEGION_TEST_PG_DSN")
	}
	if !rpRowListed(row) {
		t.Fatalf("this run is --auth-only, which drives row %s alone, and ROLE_PUBLISH_ROW is %q", rpAuthRow, row)
	}
	for _, flow := range roleFlows() {
		for _, scenario := range rpCases(row, flow.name) {
			t.Run(flow.name+"/"+scenario.Variant, func(t *testing.T) {
				if scenario.Row == rpAuthRow {
					rpDaemonAuthCase(t, control, flow, scenario)
					return
				}
				rpDaemonCase(t, control, flow, scenario)
			})
		}
	}
}

func rpCall(t *testing.T, control, method, path string, input, output any) {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(testwait.Context(t), method, control+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("live control %s: %v", path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode/100 != 2 {
		t.Fatalf("live control %s: status %d, body %s, error %v", path, response.StatusCode, answer, err)
	}
	if output != nil {
		if err := json.Unmarshal(answer, output); err != nil {
			t.Fatalf("live control %s: %v: %s", path, err, answer)
		}
	}
}

// rpTransport is a transport of the rig's own. TestMain's testtransport.Install leaves
// http.DefaultTransport a wrapper that is no *http.Transport, so the rig cannot clone it.
func rpTransport() *http.Transport { return &http.Transport{Proxy: nil} }

func rpDaemonCase(t *testing.T, control string, flow roleFlow, scenario rpCase) {
	logs := &syncBuffer{}
	transport := rpTransport()
	t.Cleanup(transport.CloseIdleConnections)
	rig, id, started := rpStartDaemonCase(t, control, flow, scenario, notify.NewWithTransport(control, transport), logs)
	key := rig.keyOf(t, id)
	drainAt(t, rig.runner, 0, "the first live publish")
	standing := outboxRowStands(t, rig.pool, id)
	var first rpObserved
	rpCall(t, control, http.MethodGet, "/observed?id="+started.ID, nil, &first)
	if len(first.Sends) != 1 {
		t.Fatalf("first drain made %d publishes, want one: %+v; logs %s", len(first.Sends), first, logs.String())
	}
	status := first.Sends[0].Status
	if scenario.Row == "a" {
		if status < 500 || first.Stalled == 0 || !standing {
			t.Fatalf("the stalled publish = %+v, row queued %t; want a 5xx after a stalled NATS publish and a queued row", first, standing)
		}
		rpCall(t, control, http.MethodPost, "/release", map[string]string{"id": started.ID}, nil)
	} else if status != scenario.ExpectedStatus {
		t.Fatalf("listener answered %d, want %d: %+v", status, scenario.ExpectedStatus, first)
	}
	if (scenario.Row == "b" || scenario.Row == "c") && first.Sends[0].Code != scenario.ExpectedCode {
		t.Fatalf("listener answered code %q, want %q: %+v", first.Sends[0].Code, scenario.ExpectedCode, first)
	}
	if scenario.Row == "e" {
		if len(first.Kept) != 0 {
			t.Fatalf("daemon 404 kept %d copies, want none", len(first.Kept))
		}
		rpCall(t, control, http.MethodPost, "/release", map[string]string{"id": started.ID}, nil)
	}
	// The listener's 400 and 413 refuse the message itself (notify.ErrMessageRefused), which no
	// role or architect can repair, so a hook prompt they end queues no follow-up (finishRefused).
	refusedForItself := status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge
	followUp, followUpKey := rpHookFollowUp(t, rig, flow, (scenario.Row == "b" || scenario.Row == "c") && !refusedForItself)
	if refusedForItself {
		rpNoHookFollowUp(t, rig, flow)
	}
	drainAt(t, rig.runner, 2*time.Minute, "the live row after its backoff")
	var observed rpObserved
	rpCall(t, control, http.MethodGet, "/observed?id="+started.ID, nil, &observed)
	observed, errorsLogged := rpOriginalObservation(t, rig, id, followUp, key, followUpKey, scenario, observed, logs)
	switch scenario.Row {
	case "a":
		if len(observed.Sends) != 2 || observed.Sends[1].Status != 200 || outboxRowStands(t, rig.pool, id) {
			t.Fatalf("resend = %+v, want one successful resend and a finished row; logs %s", observed, logs.String())
		}
		if len(errorsLogged) != 1 || errorsLogged[0]["msg"] != "outbox row failed" {
			t.Errorf("retry ERROR lines = %v, want only settle's per-attempt outbox row failed", errorsLogged)
		}
		rpDeliveredOnce(t, control, started, rig.holder)
	case "b", "c":
		if len(observed.Sends) != 1 || standing || outboxRowStands(t, rig.pool, id) {
			t.Errorf("final refusal = %+v, queued after first %t, want one send and a finished row", observed, standing)
		}
		if len(errorsLogged) != 1 {
			t.Fatalf("final refusal ERROR lines = %v, want one", errorsLogged)
		}
		if scenario.Row == "b" {
			// The 409 stream_refused ends each row on the executor's own stream-refusal line
			// (notify.ErrStreamRefused), which names the refusal in the listener's words.
			// runRoleAnswer holds that rule too. The status and code are read from the wire
			// above; every other final 4xx names them in its ERROR line.
			var refusal struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal([]byte(first.Sends[0].Body), &refusal); err != nil || refusal.Error == "" {
				t.Fatalf("the listener's 409 %q names no error: %v", first.Sends[0].Body, err)
			}
			if !lineNames(errorsLogged[0], regexp.MustCompile(regexp.QuoteMeta(refusal.Error))) {
				t.Errorf("ERROR %v does not name the listener's refusal %q", errorsLogged[0], refusal.Error)
			}
		} else {
			if !lineNames(errorsLogged[0], regexp.MustCompile(`\b`+strconv.Itoa(status)+`\b`)) {
				t.Errorf("ERROR %v names no status %d", errorsLogged[0], status)
			}
			if code := first.Sends[0].Code; code != "" && !lineNames(errorsLogged[0], regexp.MustCompile(regexp.QuoteMeta(code))) {
				t.Errorf("ERROR %v names no code %s", errorsLogged[0], code)
			}
		}
		if len(observed.Stored)+len(observed.Kept)+len(observed.Delivered) != 0 {
			t.Errorf("refused notice has copies: %+v", observed)
		}
	case "d":
		if len(observed.Sends) != 1 || observed.Sends[0].Status != 200 || observed.Sends[0].Code == "sender_rate_limited" || len(errorsLogged) != 0 {
			t.Errorf("daemon in the sender-rate window = %+v, errors %v, want one stored send and no limit", observed, errorsLogged)
		}
		rpDeliveredOnce(t, control, started, rig.holder)
	case "e":
		reason := scenario.Variant
		end := flow.noHolder[reason]
		if end == endsUndelivered {
			if standing || len(observed.Sends) != 1 {
				t.Errorf("the no-holder end = %+v, queued %t, want it ended at INFO", observed, standing)
			}
		} else {
			if !standing || len(observed.Sends) != 2 || observed.Sends[1].Status != 200 || outboxRowStands(t, rig.pool, id) {
				t.Errorf("the no-holder wait = %+v, queued %t, want a successful resend after the holder returned; logs %s", observed, standing, logs.String())
			}
			rpDeliveredOnce(t, control, started, rig.holder)
		}
		for _, line := range errorsLogged {
			if end != sentAgain || line["msg"] != "outbox row failed" {
				t.Errorf("no-holder ERROR line %v, want the flow's no-holder answer only", line)
			}
		}
	}
	if !t.Failed() {
		fmt.Printf("PUBLISHERS row=%s publisher=%s variant=%s PASS\n", scenario.Row, flow.name, scenario.Variant)
	}
}

func rpDeliveredOnce(t *testing.T, control string, started rpStarted, holder string) {
	t.Helper()
	observed := testwait.Until(t, "one stored notice delivered through its holder's durable consumer", func() (rpObserved, bool) {
		var result rpObserved
		rpCall(t, control, http.MethodGet, "/observed?id="+started.ID, nil, &result)
		return result, len(result.Stored) > 0 && len(result.Delivered) > 0
	})
	if len(observed.Stored) != 1 || len(observed.Delivered) != 1 || observed.Delivered[0].Session != holder {
		t.Fatalf("stored/delivered copies = %+v, want one on holder %s's subject and one relay delivery", observed, holder)
	}
}

// rpStartDaemonCase shares only the fixture contract: real flow construction, control lifetime,
// globally unique outbox key and enqueue. Each driver's own response assertions remain at its call.
func rpStartDaemonCase(t *testing.T, control string, flow roleFlow, scenario rpCase, publisher outboxNotices, logs *syncBuffer) (roleRig, int64, rpStarted) {
	t.Helper()
	rig, issue, payload := flow.rig(t, publisher, jsonLogger(logs))
	var started rpStarted
	rpCall(t, control, http.MethodPost, "/begin", rpBegin{rpCase: scenario, Publisher: flow.name, Topic: rig.topic, Holder: rig.holder}, &started)
	t.Cleanup(func() { rpCall(t, control, http.MethodPost, "/finish", map[string]string{"id": started.ID}, nil) })
	var id int64
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence('outbox', 'id'), $1)`, started.OutboxIDFloor); err != nil {
			return err
		}
		var err error
		id, err = rig.runner.records.EnqueueID(ctx, tx, mustOutboxRow(t, issue, payload, time.Now().Add(-time.Minute)))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rig, id, started
}

// rpHookFollowUp is the architect notice a refused hook prompt queued and the key it publishes
// under, read while it is queued; 0 and "" where the case queues none.
func rpHookFollowUp(t *testing.T, rig roleRig, flow roleFlow, refused bool) (int64, string) {
	t.Helper()
	if flow.kind != record.OutboxKindHookPrompt || !refused {
		return 0, ""
	}
	var id int64
	var createdAt time.Time
	if err := rig.pool.QueryRow(t.Context(), `select id, created_at from outbox where kind='notice' and payload->>'kind'=$1`,
		string(record.HookPromptUndeliveredNotice)).Scan(&id, &createdAt); err != nil {
		t.Fatalf("the refused hook queued no separately keyed architect notice: %v", err)
	}
	if messages := issueMessages(t, rig.pool); len(messages) != 1 {
		t.Fatalf("the refused hook's issue-message rows = %v, want its one undelivered message", messages)
	}
	return id, record.OutboxPublishKey(id, createdAt)
}

func rpNoHookFollowUp(t *testing.T, rig roleRig, flow roleFlow) {
	t.Helper()
	if flow.kind != record.OutboxKindHookPrompt {
		return
	}
	var notices int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where kind='notice' and payload->>'kind'=$1`,
		string(record.HookPromptUndeliveredNotice)).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if messages := issueMessages(t, rig.pool); notices != 0 || len(messages) != 0 {
		t.Fatalf("the hook prompt refused for its message queued %d architect notices and issue messages %v, want none", notices, messages)
	}
}

// rpOriginalObservation keeps original-row assertions exact without discarding the required hook
// follow-up. Every other send must be that notice, on its own topic and key, with its own outcome.
func rpOriginalObservation(t *testing.T, rig roleRig, id, followUp int64, key, followUpKey string, scenario rpCase, observed rpObserved, logs *syncBuffer) (rpObserved, []map[string]any) {
	t.Helper()
	original := observed
	original.Sends = nil
	var follows []rpSend
	for _, send := range observed.Sends {
		switch send.Key {
		case key:
			if send.Topic != rig.topic || send.Source != "" {
				t.Errorf("original publish = %+v, want topic %s and no source", send, rig.topic)
			}
			original.Sends = append(original.Sends, send)
		case followUpKey:
			if followUp == 0 || send.Topic != architectTopic(t, "LEGION-208") || send.Source != "" {
				t.Fatalf("hook follow-up identity = %+v, want its own architect topic/key and no source", send)
			}
			follows = append(follows, send)
		default:
			t.Fatalf("unexpected extra publish: %+v", send)
		}
	}
	var errorsLogged []map[string]any
	followErrors := 0
	for _, line := range loggedLines(t, logs.String(), `"level":"ERROR"`) {
		switch line["row"] {
		case float64(id):
			errorsLogged = append(errorsLogged, line)
		case float64(followUp):
			if followUp == 0 {
				t.Fatalf("unattributed ERROR: %v", line)
			}
			followErrors++
		default:
			t.Fatalf("unexpected ERROR outside the original and hook follow-up: %v", line)
		}
	}
	if followUp != 0 {
		wantStatus, wantCode := scenario.ExpectedStatus, scenario.ExpectedCode
		switch scenario.ExpectedStatus {
		case http.StatusConflict, http.StatusForbidden:
			// No session holds this distinct architect role. Role-sensitive faults therefore
			// reach the no-holder answer, not the original hook holder's capability/stream.
			wantStatus, wantCode = http.StatusNotFound, "unclaimed"
		}
		if len(follows) != 1 || follows[0].Status != wantStatus || follows[0].Code != wantCode || outboxRowStands(t, rig.pool, followUp) {
			t.Fatalf("hook follow-up = %+v, queued %t; want one %d/%s outcome on its own key", follows, outboxRowStands(t, rig.pool, followUp), wantStatus, wantCode)
		}
		wantErrors := 1
		if wantStatus == http.StatusNotFound {
			wantErrors = 0
		}
		if followErrors != wantErrors {
			t.Fatalf("hook follow-up ERROR count = %d, want %d", followErrors, wantErrors)
		}
		fmt.Printf("PUBLISHERS hook-follow-up row=%s variant=%s key=%s topic=%s status=%d code=%s PASS\n",
			scenario.Row, scenario.Variant, follows[0].Key, follows[0].Topic, follows[0].Status, follows[0].Code)
	}
	return original, errorsLogged
}

// The real attempt clock advances through preflight, credential acquisition, introspection and
// body receipt. At the publisher's return it records a representable response time; settlement
// sees that same reading. Tests derive F from this observation and the wire wait, never next_at.
type rpResponseClock struct {
	fixed    atomic.Pointer[time.Time]
	response time.Time
}

func (c *rpResponseClock) now() time.Time {
	if at := c.fixed.Load(); at != nil {
		return *at
	}
	return time.Now().UTC()
}

type rpClockPublisher struct {
	outboxNotices
	clock *rpResponseClock
}

func (p rpClockPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	p.clock.fixed.Store(nil)
	holder, err := p.outboxNotices.Publish(ctx, topic, message, payload, key)
	at := time.Now().UTC().Truncate(time.Microsecond)
	p.clock.response = at
	p.clock.fixed.Store(&at)
	return holder, err
}
func (p rpClockPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (bool, string, error) {
	p.clock.fixed.Store(nil)
	kept, holder, err := p.outboxNotices.PublishKept(ctx, topic, message, payload, key)
	at := time.Now().UTC().Truncate(time.Microsecond)
	p.clock.response = at
	p.clock.fixed.Store(&at)
	return kept, holder, err
}
