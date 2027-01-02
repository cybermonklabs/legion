package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const idleRigControllerHeartbeat = 2 * time.Second

const idleRigSender = "idle-rig-sender"

func TestArchitectProblemsReachTheParentAndThePerson(t *testing.T) {
	t.Parallel()
	var board *scratchDispatch
	var recordedParent, recordedChild scratchIssue
	rig := newIdleRigWith(t, idleRigOptions{
		Parents: map[string]string{"child": "parent"},
		BeforeBoot: func(r *idleWakeRig) {
			board = startScratchDispatchOn(t, scratchDispatchOptions{
				natsURL: r.natsURL, env: []string{"ENVOY_URL=" + r.listener.url},
			})
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{
				"key": r.cfg.Project, "name": "Architect remedies",
			}, nil, asPerson)
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]string{
				"project": r.cfg.Project, "title": "Own the shared schema",
			}, &recordedParent, asPerson)
			dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]string{
				"project": r.cfg.Project, "title": "Build the schema reader", "parent": recordedParent.Key,
			}, &recordedChild, asPerson)
		},
	},
		idleRigSeed{name: "parent", roles: []claim.Role{claim.RoleArchitect}},
		idleRigSeed{name: "child", roles: []claim.Role{claim.RoleArchitect}})
	parent := rig.startArchitect(rig.issue("parent"))
	child := rig.issue("child")
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, child.key,
		record.SuperviseRequest{Op: "start", Tree: parent.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	rig.awaitResumed(child, 1)
	sender := rig.session(child)

	controller := rig.startController("ses-architect-remedy-controller", true)
	controller.registerWithDaemon()
	controller.holdRole()
	if recordedParent.Key != parent.key || recordedChild.Key != child.key ||
		recordedChild.Parent == nil || *recordedChild.Parent != parent.key {
		t.Fatalf("Dispatch returned parent %+v and child %+v, want %s and its child %s", recordedParent, recordedChild, parent.key, child.key)
	}
	const question = "May the schema reader use a fixture from the partner repository?"
	parentProblem := child.key + " needs its parent architect to settle the schema version shared by both tasks."
	type ask struct {
		ID              string       `json:"id"`
		Question        string       `json:"question"`
		WaitingOn       string       `json:"waiting_on"`
		WaitingOnPerson string       `json:"waiting_on_person"`
		Author          scratchActor `json:"author"`
	}
	askPath := "/api/v1/issues/" + child.key + "/asks"
	readAsks := func(path string) []ask {
		t.Helper()
		var rows []ask
		dispatchCallAs(t, board.base, http.MethodGet, path+"?state=all", nil, &rows, asPerson)
		return rows
	}
	countAtParent := func() int {
		return idleRigCount(rig.agents.messages(parent.key, string(parent.role)), parentProblem)
	}
	if n, rows := countAtParent(), readAsks(askPath); n != 0 || len(rows) != 0 {
		t.Fatalf("before the architect acts, parent received %d copies and Dispatch returned %+v", n, rows)
	}

	topic := notify.RoleTopicPrefix + string(rig.token(parent))
	status, body := rig.listener.publish(map[string]any{
		"topic": topic, "message": parentProblem, "source": "agent",
		"source_session": sender, "idempotency_key": "schema-version-remedy",
	})
	if status/100 != 2 {
		t.Fatalf("send %s the issue problem as %s = %d %s", topic, sender, status, body)
	}
	idleRigDeliveredOnce(t, rig, parent, parentProblem)
	for _, received := range rig.agents.messages(parent.key, string(parent.role)) {
		if strings.Contains(received.Text, parentProblem) && received.Session != rig.session(parent) {
			t.Fatalf("payload %q reached %q, want saved session %q", parentProblem, received.Session, rig.session(parent))
		}
	}
	if rows := readAsks(askPath); len(rows) != 0 {
		t.Fatalf("the parent-owned problem opened Dispatch asks %+v", rows)
	}

	status, answer := dispatchAnswerWith(t, board.base, http.MethodPost, askPath, map[string]any{
		"question": question, "asked_of": "smoke", "actor": scratchActor{Kind: "session", ID: sender},
	}, bearing(scratchAgentToken))
	if status != http.StatusCreated {
		t.Fatalf("open an ask for the person as %s = %d %s", sender, status, answer)
	}
	var opened ask
	if err := json.Unmarshal(answer, &opened); err != nil || opened.ID == "" {
		t.Fatalf("read the created ask identity from %s: %v", answer, err)
	}
	want := ask{ID: opened.ID, Question: question, WaitingOn: "human", WaitingOnPerson: "smoke",
		Author: scratchActor{Kind: "session", ID: sender}}
	if rows := readAsks(askPath); !slices.Equal(rows, []ask{want}) {
		t.Fatalf("the person reads asks %+v, want only %+v", rows, want)
	}
	if rows := readAsks("/api/v1/issues/" + parent.key + "/asks"); len(rows) != 0 {
		t.Fatalf("the parent issue has asks %+v, want none", rows)
	}

	const fence = "controller receipt after the two architect remedies"
	status, body = rig.listener.send(map[string]any{
		"target_session": controller.session, "message": fence, "source": "agent",
		"source_session": sender, "idempotency_key": "architect-remedies-controller-fence",
	})
	if status != http.StatusOK {
		t.Fatalf("send a receipt control to the controller = %d %s", status, body)
	}
	idleRigEventually(t, "the controller receiving the direct message", func() bool { return controller.given(fence) == 1 })
	controller.mu.Lock()
	defer controller.mu.Unlock()
	for _, frame := range controller.frames {
		if text := frame.text(); strings.Contains(text, parentProblem) || strings.Contains(text, question) {
			t.Errorf("controller received an architect problem: %q", text)
		}
	}
	t.Logf("parent architect %s received one issue problem; person smoke reads one ask %s from %s",
		rig.session(parent), opened.ID, sender)
}

func (r *idleWakeRig) controllerRole() string { return string(claim.ControllerToken(r.project)) }

func (r *idleWakeRig) controllerNoticeTopic() string {
	return "notifications.legion." + r.project + ".controller"
}

type idleRigController struct {
	t       *testing.T
	rig     *idleWakeRig
	session string
	client  *http.Client
	bus     *nats.Conn
	epoch   string
	reads   bool

	mu       sync.Mutex
	recorded map[uint64]bool
	frames   []idleRigEnvelope
	stop     chan struct{}
	beating  sync.WaitGroup
}

func (r *idleWakeRig) startController(session string, reads bool) *idleRigController {
	r.t.Helper()
	c := &idleRigController{t: r.t, rig: r, session: session, reads: reads, recorded: map[uint64]bool{},
		client: &http.Client{Timeout: 10 * time.Second}, epoch: fmt.Sprintf("idle-rig-controller-%s-%d", session, time.Now().UnixNano())}
	bus, err := nats.Connect(r.natsURL, nats.Name("idle-rig-controller-"+session), nats.MaxReconnects(-1))
	if err != nil {
		r.t.Fatalf("connect the controller %s to NATS: %v", session, err)
	}
	c.bus = bus
	if _, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, c.relayed); err != nil {
		r.t.Fatalf("subscribe the controller %s to its relay subject: %v", session, err)
	}
	if err := bus.Flush(); err != nil {
		r.t.Fatalf("flush the controller %s's subscription: %v", session, err)
	}
	r.t.Cleanup(c.end)
	return c
}

func (r *idleWakeRig) controllerAsksForPodUpdate(session, secret string, issue idleRigIssue) {
	r.t.Helper()
	status, body := r.api.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: session, Secret: secret}, false)
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); status != http.StatusOK || err != nil || grant.GrantID == "" {
		r.t.Fatalf("mint the controller's grant = %d (%v), want 200", status, err)
	}
	status, body = r.api.request(http.MethodPost, "/legion/v1/issues/pod-update", api.PodUpdateRequest{GrantID: grant.GrantID, Issue: issue.key}, false)
	var answer api.PodUpdateResponse
	if err := json.Unmarshal(body, &answer); status != http.StatusOK || err != nil || !answer.Opened {
		r.t.Fatalf("the controller's request for the pod of %s = %d %s (%v), want a round opened", issue.key, status, body, err)
	}
}

func (c *idleRigController) registerWithDaemon() string {
	c.t.Helper()
	status, body := c.rig.api.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		c.t.Fatalf("mint the controller's capability = %d %s", status, body)
	}
	var minted api.ControllerSecretResponse
	if err := json.Unmarshal(body, &minted); err != nil || minted.Secret == "" {
		c.t.Fatalf("decode the controller's capability %s: %v", body, err)
	}
	status, body = c.rig.api.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: minted.Secret, SessionID: c.session, OmpSessionFile: "/sessions/" + c.session + ".jsonl",
		AgentID: "idle-rig-controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		c.t.Fatalf("register %s as the controller = %d %s", c.session, status, body)
	}
	var registered api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil || registered.Secret == "" {
		c.t.Fatalf("decode the registration of the controller %s: %v", c.session, err)
	}
	return registered.Secret
}

func (c *idleRigController) holdRole() {
	c.t.Helper()
	if !c.isBeating() {
		c.beat(nil)
	}
	if err := c.post("/v1/roles/set", map[string]any{"role": c.rig.controllerRole(), "session_id": c.session}); err != nil {
		c.t.Fatalf("claim the controller role for %s: %v", c.session, err)
	}
	c.beat([]string{c.rig.controllerNoticeTopic()})
}

func (c *idleRigController) beat(topics []string) {
	c.t.Helper()
	c.silence()
	if err := c.register(topics); err != nil {
		c.t.Fatalf("register %s with the listener: %v", c.session, err)
	}
	c.mu.Lock()
	c.stop = make(chan struct{})
	stop := c.stop
	c.mu.Unlock()
	c.beating.Add(1)
	go func() {
		defer c.beating.Done()
		ticker := time.NewTicker(idleRigControllerHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := c.register(topics); err != nil {
					fmt.Fprintf(os.Stderr, "idle rig controller %s: heartbeat: %v\n", c.session, err)
				}
			}
		}
	}()
}

func (c *idleRigController) isBeating() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stop != nil
}

func (c *idleRigController) silence() {
	c.mu.Lock()
	stop := c.stop
	c.stop = nil
	c.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	c.beating.Wait()
}

func (c *idleRigController) end() {
	c.silence()
	c.mu.Lock()
	bus := c.bus
	c.bus = nil
	c.mu.Unlock()
	if bus != nil {
		bus.Close()
	}
}

func (c *idleRigController) register(topics []string) error {
	if topics == nil {
		topics = []string{}
	}
	var answer struct {
		Delivery *struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if err := c.postAnswer("/v1/interests/subscribe", map[string]any{
		"session_id": c.session, "dir": "/legion/controller", "topics": topics,
		"host": "127.0.0.1", "title": "controller", "self_subscribed": true,
		"capabilities": []string{"prompt_async"}, "plugin": "idle-rig", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": c.epoch},
	}, &answer); err != nil {
		return err
	}
	if answer.Delivery == nil || answer.Delivery.Mode != idleRigDeliveryConsumer {
		return fmt.Errorf("the listener registered %s on delivery %+v, want its own consumer's", c.session, answer.Delivery)
	}
	return nil
}

func (c *idleRigController) post(path string, body any) error {
	return c.postAnswer(path, body, nil)
}

func (c *idleRigController) postAnswer(path string, body, answer any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	response, err := c.client.Post(c.rig.listener.url+path, "application/json", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s = %d %s", path, response.StatusCode, read)
	}
	if answer == nil {
		return nil
	}
	return json.Unmarshal(read, answer)
}

func (c *idleRigController) relayed(msg *nats.Msg) {
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		if msg.Reply != "" {
			c.reply(msg, idleRigRelayDone)
		}
		return
	}
	if !c.reads || msg.Reply == "" {
		return
	}
	var item idleRigEnvelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		fmt.Fprintf(os.Stderr, "idle rig controller %s: decode a frame: %v\n", c.session, err)
		return
	}
	sequence, err := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "idle rig controller %s: a frame carries stream sequence %q: %v\n", c.session, msg.Header.Get(idleRigStreamSeqHeader), err)
		return
	}
	c.reply(msg, idleRigRelayReceived)
	c.mu.Lock()
	if !c.recorded[sequence] {
		c.recorded[sequence] = true
		c.frames = append(c.frames, item)
	}
	c.mu.Unlock()
	c.reply(msg, idleRigRelayDone)
}

func (c *idleRigController) reply(msg *nats.Msg, word string) {
	c.mu.Lock()
	bus := c.bus
	c.mu.Unlock()
	if bus == nil {
		return
	}
	if err := bus.Publish(msg.Reply, []byte(word)); err == nil {
		_ = bus.Flush()
	}
}

func (c *idleRigController) given(summary string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var events []string
	for _, frame := range c.frames {
		if frame.PayloadSummary == summary && !slices.Contains(events, frame.EventID) {
			events = append(events, frame.EventID)
		}
	}
	return len(events)
}
