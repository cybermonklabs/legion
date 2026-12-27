//go:build twobuild

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	olderHostVariable = "ENVOY_OLDER_HOST_BUILD"
	olderHostCommit   = "0cfbf91f495951914419c863478e4f04988669b2"
)

func olderHostBuild(t *testing.T) string {
	t.Helper()
	build := "packages/envoy/scripts/build-comment-host.sh --commit " + olderHostCommit + " --out <dir>"
	dir, set := os.LookupEnv(olderHostVariable)
	if !set {
		t.Skipf("%s is unset. Build it with %s, then set %s=<dir>.", olderHostVariable, build, olderHostVariable)
	}
	commit, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
	if err != nil {
		t.Fatalf("%s=%q is no build of the older host: %v. Build it with %s.", olderHostVariable, dir, err, build)
	}
	if got := strings.TrimSpace(string(commit)); got != olderHostCommit {
		t.Fatalf("%s=%s is a build of commit %s, but the older host is commit %s (olderHostCommit). Build it with %s.",
			olderHostVariable, dir, got, olderHostCommit, build)
	}
	return filepath.Join(dir, "comment-host.js")
}

type olderHost struct {
	program string
	process *cmdtest.Process
	url     string
}

func (r *copiesRig) startOlderHost(t *testing.T) *olderHost {
	t.Helper()
	program := olderHostBuild(t)
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command(bun, program)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "TMPDIR=" + home, "PATH=" + os.Getenv("PATH"),
		"CLAUDE_CONFIG_DIR=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"COMMENT_HOST_NATS_URL=" + r.natsURL, "COMMENT_HOST_STATE_DIR=" + filepath.Join(home, "sessions"),
		"COMMENT_HOST_TOKEN_FILE=" + r.bearerAt,
	}
	host := &olderHost{program: program, process: cmdtest.Start(t, "the older host", cmd)}
	const serves = "comment-host serves on "
	host.process.WaitForOutput(t, serves)
	_, rest, _ := strings.Cut(host.process.Output.String(), serves)
	port, _, _ := strings.Cut(rest, "\n")
	host.url = "http://127.0.0.1:" + port
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the older host's output:\n%s", host.process.Output.String())
		}
	})
	return host
}

type hostEvent struct {
	Kind    string `json:"kind"`
	Seq     uint64 `json:"seq"`
	Subject string `json:"subject"`
	Data    string `json:"data"`
	Text    string `json:"text"`
}

func (h *olderHost) run(t *testing.T, command map[string]any) []hostEvent {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, h.url, strings.NewReader(jsonBody(t, command)))
	if err != nil {
		t.Fatal(err)
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("the older host's %s: %v", command["op"], err)
	}
	defer response.Body.Close()
	var answer struct {
		Events []hostEvent `json:"events"`
		Error  string      `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("the older host's %s of %s answered %d %q (%v)", command["op"], command["session"], response.StatusCode, answer.Error, err)
	}
	return answer.Events
}

type handedFrame struct {
	seq     uint64
	subject string
	data    string
}

type shownFrame struct {
	is      string
	control string
	words   string
}

type copiesSession struct {
	c         *copiesCase
	id, label string
	role      string
	recorded  bool
	once      bool
	running   bool
	topics    []string
	modes     []string
	starts    int
	listener  *listenertest.Listener
	recorder  *listenertest.StandIn
	rule      listenertest.Rule
	read      int
	seen      int
	waiting   []hostEvent
	handed    map[uint64]shownFrame
	owed      []string
}

func (c *copiesCase) session(label string, topics ...string) *copiesSession {
	c.t.Helper()
	s := c.unstarted(label, topics...)
	s.start()
	return s
}

func (c *copiesCase) unstarted(label string, topics ...string) *copiesSession {
	return &copiesSession{
		c: c, id: c.sessionID(label), label: label, recorded: c.current, once: c.current, topics: topics,
		modes: []string{"aside", "btw", "steer"}, listener: c.listener, rule: listenertest.Done, handed: map[uint64]shownFrame{},
	}
}

func (c *copiesCase) claimant(label string, topics ...string) *copiesSession {
	c.t.Helper()
	s := c.session(label, topics...)
	c.claims(s)
	return s
}

func (c *copiesCase) olderHostRuns(command map[string]any) []hostEvent {
	c.t.Helper()
	return c.older.run(c.t, command)
}

func (s *copiesSession) target() string { return "session:" + s.id }

func (s *copiesSession) start() {
	s.c.t.Helper()
	s.starts++
	s.running = true
	if !s.recorded {
		s.c.olderHostRuns(map[string]any{"op": "start", "session": s.id, "topics": s.topics, "listener": s.listener.URL})
		return
	}
	owner := s.c.owner()
	conn := testnats.Connect(owner, s.c.natsURL)
	owner.Cleanup(conn.Close)
	s.recorder, s.read = listenertest.StartStandIn(owner, conn, s.id, s.rule), 0
	if status, answer := s.c.atListener(s.c.t, s.listener, http.MethodPost, "/v1/interests/subscribe", s.registration()); status != http.StatusOK {
		s.c.t.Fatalf("the registration of %s answered %d %s, want 200", s.label, status, answer)
	}
}

func (s *copiesSession) registration() map[string]any {
	body := map[string]any{
		"session_id": s.id, "self_subscribed": true, "topics": append([]string{}, s.topics...),
		"capabilities": s.modes, "client_instance_id": uuid.NewString(),
		"delivery": map[string]any{"consumer": true, "epoch": fmt.Sprintf("%s-%d", s.id, s.starts)},
	}
	if s.once {
		body["host_rules"] = []string{"comment-once"}
	}
	return body
}

func (s *copiesSession) stop() {
	s.c.t.Helper()
	s.running = false
	if s.recorded {
		s.recorder.Close()
		return
	}
	s.c.olderHostRuns(map[string]any{"op": "stop", "session": s.id})
}

func (s *copiesSession) startsAgain() {
	s.c.t.Helper()
	if s.running {
		s.stop()
	}
	s.start()
}

func (s *copiesSession) startsOnTheCurrentHost() {
	s.c.t.Helper()
	if s.running {
		s.stop()
	}
	s.recorded, s.once = true, true
	s.start()
}

func (s *copiesSession) startsWithoutTheRules() {
	s.c.t.Helper()
	if s.running {
		s.stop()
	}
	s.recorded, s.once = true, false
	s.start()
}

func (s *copiesSession) hostDoes(op string) {
	s.c.t.Helper()
	if op == "crash" {
		s.awaitUnheard()
	}
	s.c.olderHostRuns(map[string]any{"op": op, "session": s.id})
	if op == "crash" {
		s.running = false
	}
}

func (s *copiesSession) awaitUnheard() {
	s.c.t.Helper()
	s.awaitHostEvent("answer a frame that the listener does not hear", "unheard")
}

func (s *copiesSession) awaitGivenBack() {
	s.c.t.Helper()
	s.awaitHostEvent("give a frame back unshown", "given-back")
}

func (s *copiesSession) awaitHostEvent(what, kind string) {
	s.c.t.Helper()
	testwait.Until(s.c.t, s.label+"'s program to "+what, func() ([]hostEvent, bool) {
		events := s.c.olderHostRuns(map[string]any{"op": "read", "session": s.id, "from": 0})
		return events, slices.ContainsFunc(events, func(event hostEvent) bool { return event.Kind == kind })
	})
}

func (s *copiesSession) next() shownFrame {
	s.c.t.Helper()
	if s.recorded {
		frame := s.recorder.Next(s.c.t)
		s.read++
		seq, err := strconv.ParseUint(frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		if err != nil {
			s.c.t.Fatalf("read the sequence of a frame handed to %s: %v", s.label, err)
		}
		return s.c.handedOn(s, handedFrame{seq: seq, subject: frame.Msg.Header.Get(bus.RelayHeaderSubject), data: string(frame.Msg.Data)})
	}
	for {
		if len(s.waiting) == 0 {
			s.waiting = testwait.Until(s.c.t, s.label+"'s program to be handed or to show a frame", func() ([]hostEvent, bool) {
				events := s.c.olderHostRuns(map[string]any{"op": "read", "session": s.id, "from": s.seen})
				return events, len(events) > 0
			})
			s.seen += len(s.waiting)
		}
		event := s.waiting[0]
		s.waiting = s.waiting[1:]
		switch event.Kind {
		case "handed":
			s.handed[event.Seq] = s.c.handedOn(s, handedFrame{seq: event.Seq, subject: event.Subject, data: event.Data})
		case "shown":
			shown, known := s.handed[event.Seq]
			if !known {
				s.c.t.Errorf("%s's program shows a card of no frame it was handed: %s", s.label, event.Text)
				return shownFrame{is: "a card of no frame"}
			}
			if !strings.Contains(event.Text, shown.words) {
				s.c.t.Errorf("%s's program shows %s without its words %q:\n%s", s.label, shown.is, shown.words, event.Text)
			}
			return shown
		}
	}
}

func (s *copiesSession) shown() []string {
	s.c.t.Helper()
	marker := ""
	shown := []string{}
	for {
		if marker == "" && len(s.owed) == 0 {
			marker = copiesMarker + uuid.NewString()
			s.c.tell(s, marker)
		}
		frame := s.next()
		switch {
		case frame.control == "":
			shown = append(shown, frame.is)
		case frame.control == marker:
			return shown
		default:
			s.owed = slices.DeleteFunc(s.owed, func(tail string) bool { return tail == frame.control })
		}
	}
}

func (s *copiesSession) more() []string {
	s.c.t.Helper()
	s.awaitDrained()
	more := []string{}
	if s.recorded {
		for s.read < s.recorder.Frames() {
			if frame := s.next(); frame.control == "" {
				more = append(more, frame.is)
			}
		}
		return more
	}
	events := s.c.olderHostRuns(map[string]any{"op": "read", "session": s.id, "from": s.seen})
	s.seen += len(events)
	s.waiting = append(s.waiting, events...)
	for slices.ContainsFunc(s.waiting, func(event hostEvent) bool { return event.Kind == "shown" }) {
		if frame := s.next(); frame.control == "" {
			more = append(more, frame.is)
		}
	}
	return more
}

func (s *copiesSession) awaitDrained() {
	s.c.t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	type left struct {
		pending uint64
		unheard int
	}
	testwait.Until(s.c.t, s.label+" to leave no message of its own unread", func() (left, bool) {
		for consumer := range s.c.js.ConsumersInfo(bus.Stream, natsgo.Context(testwait.Context(s.c.t))) {
			if consumer.Config.FilterSubject == subject || slices.Contains(consumer.Config.FilterSubjects, subject) {
				return left{consumer.NumPending, consumer.NumAckPending}, consumer.NumPending == 0 && consumer.NumAckPending == 0
			}
		}
		return left{}, false
	})
}

func (s *copiesSession) everything() []string {
	s.c.t.Helper()
	s.c.idle()
	return append(s.shown(), s.more()...)
}

func (s *copiesSession) expect(what string, want ...string) {
	s.c.t.Helper()
	if got := s.everything(); !slices.Equal(got, want) {
		s.c.t.Errorf("%s: %s is shown %q, want %q", what, s.label, got, want)
	}
}

func (s *copiesSession) expectOn(what string, recorder, older []string) {
	s.c.t.Helper()
	if s.recorded {
		s.expect(what, recorder...)
		return
	}
	s.expect(what, older...)
}

func (s *copiesSession) expectAll(what string, want ...string) {
	s.c.t.Helper()
	got := s.everything()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		s.c.t.Errorf("%s: %s is shown %q in some order, want %q", what, s.label, got, want)
	}
}

func (s *copiesSession) expectOnce(what string, either ...string) {
	s.c.t.Helper()
	if got := s.everything(); len(got) != 1 || !slices.Contains(either, got[0]) {
		s.c.t.Errorf("%s: %s is shown %q, want one of %q once", what, s.label, got, either)
	}
}

func (s *copiesSession) sees(want string) {
	s.c.t.Helper()
	for {
		frame := s.next()
		if frame.control != "" {
			s.owed = slices.DeleteFunc(s.owed, func(tail string) bool { return tail == frame.control })
			continue
		}
		if frame.is != want {
			s.c.t.Fatalf("%s is shown %q, want %q", s.label, frame.is, want)
		}
		return
	}
}

func (c *copiesCase) tell(s *copiesSession, text string) {
	c.t.Helper()
	status, answer := c.atListener(c.t, c.listener, http.MethodPost, "/v1/messages/send", map[string]any{
		"source": "agent", "source_session": copiesSenderSession, "target_session": s.id, "message": text, "idempotency_key": uuid.NewString(),
	})
	if status != http.StatusOK {
		c.t.Fatalf("a message to %s answered %d %s, want 200", s.label, status, answer)
	}
}

func (s *copiesSession) givesUp(role string) {
	s.c.t.Helper()
	status, answer := s.c.atListener(s.c.t, s.c.listener, http.MethodPost, "/v1/interests/unsubscribe", map[string]any{
		"session_id": s.id, "topics": []string{contracts.RoleTopicPrefix + role},
	})
	if status != http.StatusOK {
		s.c.t.Fatalf("%s gives role %s up: %d %s, want 200", s.label, s.c.names["role:"+role], status, answer)
	}
	delete(s.c.holders, role)
}

func (s *copiesSession) takes(role string) {
	s.c.t.Helper()
	s.takesFrom(role, nil)
}

func (s *copiesSession) takesFrom(role string, replaced *copiesSession) {
	s.c.t.Helper()
	c := s.c
	if holder := c.holders[role]; holder == nil || !holder.running {
		s.owed = append(s.owed, c.tellRole(role))
	}
	if replaced != nil {
		if replaced.running {
			c.t.Fatalf("%s still runs, so %s does not replace it", replaced.label, s.label)
		}
		s.owed = append(s.owed, c.tellTail(replaced))
	}
	s.claimsRole(role, replaced)
}

func (c *copiesCase) tellRole(role string) string {
	c.t.Helper()
	tail := copiesTail + uuid.NewString()
	status, answer := c.atListener(c.t, c.listener, http.MethodPost, "/v1/messages/publish", map[string]any{
		"source": "agent", "source_session": copiesSenderSession, "topic": contracts.RoleTopicPrefix + role, "message": tail,
	})
	if status != http.StatusOK && status != http.StatusAccepted {
		c.t.Fatalf("a message for role %s answered %d %s, want it forwarded or kept", c.names["role:"+role], status, answer)
	}
	return tail
}

func (c *copiesCase) tellTail(s *copiesSession) string {
	c.t.Helper()
	tail := copiesTail + uuid.NewString()
	c.tell(s, tail)
	return tail
}

func roleClaim(s *copiesSession, role string, replaced *copiesSession) map[string]any {
	claim := map[string]any{"session_id": s.id, "role": role}
	if replaced != nil {
		claim["previous_session_id"] = replaced.id
	}
	return claim
}

func (s *copiesSession) claimsRole(role string, replaced *copiesSession) {
	s.c.t.Helper()
	c := s.c
	if status, answer := c.atListener(c.t, c.listener, http.MethodPost, "/v1/roles/set", roleClaim(s, role, replaced)); status != http.StatusOK {
		c.t.Fatalf("the claim of role %s by %s answered %d %s, want 200", c.names["role:"+role], s.label, status, answer)
	}
	c.holders[role] = s
}

func (s *copiesSession) deregisters() {
	s.c.t.Helper()
	if status, answer := s.c.atListener(s.c.t, s.c.listener, http.MethodDelete, "/v1/sessions/"+s.id, map[string]any{}); status != http.StatusOK {
		s.c.t.Fatalf("the end of %s's registration answered %d %s, want 200", s.label, status, answer)
	}
}

func (c *copiesCase) stored(seq uint64) *natsgo.RawStreamMsg {
	c.t.Helper()
	stored, err := c.js.GetMsg(bus.Stream, seq)
	if err != nil {
		c.t.Fatalf("read the stored frame at %d: %v", seq, err)
	}
	return stored
}

type commentFrame struct {
	Type         string                             `json:"type"`
	Payload      json.RawMessage                    `json:"payload"`
	CommentSends *[]contracts.DispatchCommentSend   `json:"comment_sends"`
	Event        json.RawMessage                    `json:"event"`
	Delivery     *contracts.DispatchCommentDelivery `json:"delivery"`
}

func (c *copiesCase) decode(what string, data []byte, into any) {
	c.t.Helper()
	if err := json.Unmarshal(data, into); err != nil {
		c.t.Fatalf("decode %s: %v: %s", what, err, data)
	}
}

func (c *copiesCase) postOf(sent commentFrame) (id, words string) {
	c.t.Helper()
	event := sent
	if sent.Event != nil {
		c.decode("a send's event", sent.Event, &event)
	}
	var post struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	}
	c.decode("a post", event.Payload, &post)
	words, _, _ = strings.Cut(post.Body, " today.")
	return post.ID, words
}

func (c *copiesCase) handedOn(s *copiesSession, frame handedFrame) shownFrame {
	c.t.Helper()
	stored := c.stored(frame.seq)
	var item contracts.Envelope
	c.decode("a stored frame", stored.Data, &item)
	if item.Source != "dispatch" {
		if text := item.PayloadSummary; strings.HasPrefix(text, copiesMarker) || strings.HasPrefix(text, copiesTail) {
			return shownFrame{control: text}
		}
		c.requireHanded(s, frame, stored.Data, item)
		return shownFrame{is: "message " + item.PayloadSummary}
	}
	var sent commentFrame
	c.decode("a stored payload", []byte(item.Payload), &sent)
	post, words := c.postOf(sent)
	if c.versions[post] == nil {
		return shownFrame{control: "a frame of another post"}
	}
	want := item
	is := ""
	switch {
	case sent.Delivery != nil && sent.Delivery.EventKey != "":
		is = c.markedSend(*sent.Delivery)
		if item.EventID != sent.Delivery.EventID {
			c.t.Errorf("the stored %s has the event id %q, want its own %q", is, item.EventID, sent.Delivery.EventID)
		}
		switch {
		case sent.Delivery.Retry:
			want.EventID, want.DedupeKey = sent.Delivery.EventID, sent.Delivery.RetryKey
		case sent.Delivery.Mode == "btw":
			want.EventID, want.DedupeKey, want.Payload = sent.Delivery.EventKey, sent.Delivery.EventKey, string(sent.Event)
		default:
			want.EventID, want.DedupeKey = sent.Delivery.EventKey, sent.Delivery.EventKey
		}
	case sent.Delivery != nil:
		is = c.unmarkedSend(sent)
	default:
		if is = c.copied(frame.subject, sent); sent.CommentSends != nil {
			want.DedupeKey = item.EventID
		}
	}
	c.requireHanded(s, frame, stored.Data, want)
	return shownFrame{is: is, words: words}
}

func (c *copiesCase) requireHanded(s *copiesSession, frame handedFrame, stored []byte, older contracts.Envelope) {
	c.t.Helper()
	if s.once {
		if frame.data != string(stored) {
			c.t.Errorf("a host with comment-once is handed %s, want the stored frame %s", frame.data, stored)
		}
		return
	}
	var handed contracts.Envelope
	c.decode("a frame handed to an older host", []byte(frame.data), &handed)
	if got, want := jsonBody(c.t, handed), jsonBody(c.t, older); got != want {
		c.t.Errorf("an older host is handed %s, want %s", got, want)
	}
}

func copiesTuple(t *testing.T, prefix string, parts ...any) string {
	t.Helper()
	tuple, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(tuple)
}

func (c *copiesCase) markedSend(sent contracts.DispatchCommentDelivery) string {
	c.t.Helper()
	version, known := 0, false
	want := contracts.DispatchCommentDelivery{
		Attempt: sent.Attempt, Mode: sent.Mode, CommentID: sent.CommentID, Target: sent.Target,
		EventKey: c.firstEventOf(sent.CommentID, sent.Target), Retry: sent.Retry, RetryNumber: sent.RetryNumber,
	}
	for number, text := range c.versions[sent.CommentID] {
		id := copiesTuple(c.t, contracts.DispatchCommentEventIDPrefix, sent.CommentID, sent.Target, sent.Attempt, sent.Mode, text)
		if id != sent.EventID {
			continue
		}
		version, known, want.EventID = number, true, id
		if sent.Retry {
			want.RetryKey = copiesTuple(c.t, contracts.DispatchCommentRetryKeyPrefix, want.EventKey, sent.Target, sent.Mode, text, sent.RetryNumber)
		}
	}
	if got, wanted := jsonBody(c.t, sent), jsonBody(c.t, want); !known || got != wanted {
		c.t.Errorf("a send's delivery part is %s, want %s with the edit time of one of the comment's texts", got, wanted)
	}
	return c.sendName(sent.Mode, sent.Target, sent.Attempt, sent.Retry, sent.RetryNumber, version)
}

func (c *copiesCase) sendName(mode, target string, attempt int, retry bool, number *int, version int) string {
	name := fmt.Sprintf("%s@%s#%d", mode, c.names[target], attempt)
	if retry {
		name += " retry"
	}
	if number != nil {
		name += fmt.Sprintf(" n%d", *number)
	}
	if version > 0 {
		name += fmt.Sprintf(" v%d", version)
	}
	return name
}

func (c *copiesCase) unmarkedSend(sent commentFrame) string {
	c.t.Helper()
	if sent.Delivery.EventID != "" || sent.Delivery.Retry || sent.Delivery.RetryKey != "" || sent.Delivery.RetryNumber != nil {
		c.t.Errorf("a send with no event key has marks: %s", jsonBody(c.t, sent.Delivery))
	}
	target := sent.Delivery.Target
	if target == "" {
		var event struct {
			Payload struct {
				Target string `json:"target"`
			} `json:"payload"`
		}
		c.decode("a message's event", sent.Event, &event)
		target = event.Payload.Target
	}
	return "unmarked " + c.sendName(sent.Delivery.Mode, target, sent.Delivery.Attempt, false, nil, 0)
}

func (c *copiesCase) copied(subject string, sent commentFrame) string {
	c.t.Helper()
	kind := strings.TrimPrefix(sent.Type, "comment.")
	if strings.HasPrefix(subject, bus.DispatchTopicPrefix) {
		if sent.CommentSends != nil {
			c.t.Errorf("the topic's frame of %s names sends, want a list on a session's copy alone", sent.Type)
		}
		return "topic " + kind
	}
	if sent.CommentSends == nil {
		return "copy " + kind
	}
	names := make([]string, len(*sent.CommentSends))
	for index, named := range *sent.CommentSends {
		if event := c.firstEventOf(named.CommentID, named.Target); named.EventKey != event {
			c.t.Errorf("a copy names a send of event %s, want %s", named.EventKey, event)
		}
		version := 0
		if named.Retry {
			version = slices.IndexFunc(c.versions[named.CommentID], func(text string) bool {
				return named.RetryKey == copiesTuple(c.t, contracts.DispatchCommentRetryKeyPrefix, named.EventKey, named.Target, named.Mode, text, named.RetryNumber)
			})
			if version < 0 {
				c.t.Errorf("a copy names a Retry under %s, want a key of one of the comment's texts", named.RetryKey)
			}
		}
		names[index] = c.sendName(named.Mode, named.Target, named.Attempt, named.Retry, named.RetryNumber, version)
	}
	return "copy " + kind + " [" + strings.Join(names, ", ") + "]"
}
