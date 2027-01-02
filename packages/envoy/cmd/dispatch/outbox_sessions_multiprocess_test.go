//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	writesInFlight   = 32
	holderMachineID  = "multiprocess-sessions"
	sessionHeartbeat = 30 * time.Second
)

type sessionRig struct {
	natsURL  string
	conn     *natsgo.Conn
	roles    *roleresolutiontest.Registry
	sessions *roleresolutiontest.SessionRegistry
	client   *http.Client
	writes   context.Context
}

func newSessionRig(t *testing.T, natsURL string) *sessionRig {
	t.Helper()
	conn := envoybustest.ConnectFixture(t, natsURL)
	t.Cleanup(conn.Close)
	roles := roleresolutiontest.OpenRoleRegistry(t, conn, roleresolutiontest.WithRequestWait(testwait.UntilGiveUp(t)))
	sessions := roleresolutiontest.OpenSessionRegistry(t, conn, roleresolutiontest.WithSessionRequestWait(testwait.UntilGiveUp(t)))
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = writesInFlight
	t.Cleanup(transport.CloseIdleConnections)
	return &sessionRig{
		natsURL:  natsURL,
		conn:     conn,
		roles:    roles,
		sessions: sessions,
		client:   &http.Client{Transport: transport},
		writes:   testwait.Context(t),
	}
}

func (r *sessionRig) registerSession(t *testing.T, id string) {
	t.Helper()
	entry := roleresolution.SessionEntry{
		MachineID:      holderMachineID,
		Title:          "Multiprocess session " + id,
		UpdatedAt:      time.Now().UnixMilli(),
		SelfSubscribed: true,
	}
	if err := r.sessions.Put(id, entry); err != nil {
		t.Fatalf("register session %s: %v", id, err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		heartbeat := time.NewTicker(sessionHeartbeat)
		defer heartbeat.Stop()
		for {
			select {
			case <-stop:
				return
			case <-heartbeat.C:
				entry.UpdatedAt = time.Now().UnixMilli()
				_ = r.sessions.Put(id, entry)
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

func (r *sessionRig) registerHolder(t *testing.T, role, holder string) {
	t.Helper()
	r.registerSession(t, holder)
	if err := r.claimRole(role, holder); err != nil {
		t.Fatalf("claim role %s for %s: %v", role, holder, err)
	}
}

func (r *sessionRig) claimRole(role, holder string) error {
	_, _, err := r.roles.SetRole(holder, holderMachineID, role, false)
	return err
}

type commentWrite struct {
	commentID string
	err       error
}

func (r *sessionRig) postComment(p *dispatchProcess, key, body string) commentWrite {
	return r.writeComment(p, key, map[string]any{"body": body}, "")
}

func (r *sessionRig) writeComment(p *dispatchProcess, key string, fields map[string]any, as string) commentWrite {
	if as != "" {
		fields["actor"] = map[string]string{"kind": "session", "id": as}
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return commentWrite{err: err}
	}
	request, err := http.NewRequestWithContext(r.writes, http.MethodPost, p.url("/api/v1/issues/"+key+"/comments"), bytes.NewReader(payload))
	if err != nil {
		return commentWrite{err: err}
	}
	request.Header.Set("Content-Type", "application/json")
	if as != "" {
		request.Header.Set("Authorization", "Bearer "+dispatchTestAgentToken)
	} else {
		request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return commentWrite{err: err}
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusCreated {
		return commentWrite{err: fmt.Errorf("comment on %s: status %d: %s", key, response.StatusCode, answer)}
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &comment); err != nil || comment.ID == "" {
		return commentWrite{err: fmt.Errorf("comment on %s: no id in %s: %v", key, answer, err)}
	}
	return commentWrite{commentID: comment.ID}
}

func written(t *testing.T, what string, writes []commentWrite) (ids []string, failures int) {
	t.Helper()
	var first error
	for _, write := range writes {
		if write.err != nil {
			failures++
			if first == nil {
				first = write.err
			}
			continue
		}
		ids = append(ids, write.commentID)
	}
	if failures > 0 {
		t.Errorf("%s: %d of %d writes failed; the first: %v", what, failures, len(writes), first)
	}
	return ids, failures
}

type testSession struct {
	id       string
	natsURL  string
	subjects []string

	mu     sync.Mutex
	conn   *natsgo.Conn
	frames []sessionFrame
	taken  map[string]bool
}

type sessionFrame struct {
	at        time.Time
	subject   string
	event     string
	kind      string
	owner     string
	seq       int
	commentID string
	repeat    bool
}

func (f sessionFrame) eventRow(t *testing.T) int64 {
	t.Helper()
	id, err := strconv.ParseInt(strings.TrimPrefix(f.event, "dispatch-"), 10, 64)
	if err != nil {
		t.Fatalf("read the event row of event id %q: %v", f.event, err)
	}
	return id
}

func newTestSession(t *testing.T, rig *sessionRig, id string, subjects ...string) *testSession {
	t.Helper()
	s := &testSession{id: id, natsURL: rig.natsURL, subjects: subjects, taken: map[string]bool{}}
	if err := s.connect(t); err != nil {
		t.Fatalf("connect session %s: %v", id, err)
	}
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.conn.Close()
	})
	return s
}

func (s *testSession) connect(t *testing.T) error {
	t.Helper()
	conn, err := natsgo.Connect(s.natsURL, natsgo.Timeout(testwait.UntilGiveUp(t)))
	if err != nil {
		return err
	}
	for _, subject := range s.subjects {
		if _, err := conn.Subscribe(subject, s.receive); err != nil {
			conn.Close()
			return fmt.Errorf("subscribe to %s: %w", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		conn.Close()
		return fmt.Errorf("flush the subscriptions: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn = conn
	return nil
}

func (s *testSession) reconnect(t *testing.T) error {
	t.Helper()
	s.mu.Lock()
	old := s.conn
	s.mu.Unlock()
	old.Close()
	return s.connect(t)
}

func (s *testSession) receiveAllSent(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush session %s's connection: %v", s.id, err)
	}
	received := make(chan struct{})
	if err := conn.Barrier(func() { close(received) }); err != nil {
		t.Fatalf("wait for session %s's callbacks: %v", s.id, err)
	}
	testwait.Receive(t, "session "+s.id+" to finish its callbacks", received)
}

func (s *testSession) receive(msg *natsgo.Msg) {
	at := time.Now()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		return
	}
	var event struct {
		Type       string  `json:"type"`
		IssueKey   *string `json:"issue_key"`
		ArtifactID *string `json:"artifact_id"`
		Seq        int     `json:"seq"`
		Payload    struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	_ = json.Unmarshal([]byte(item.Payload), &event)
	frame := sessionFrame{
		at: at, subject: msg.Subject, event: item.EventID, kind: event.Type, seq: event.Seq,
	}
	switch {
	case event.ArtifactID != nil:
		frame.owner = "document " + *event.ArtifactID
	case event.IssueKey != nil:
		frame.owner = "issue " + *event.IssueKey
	}
	if event.Type == "comment.created" {
		frame.commentID = event.Payload.ID
	}
	names := []string{item.EventID, strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range names {
		frame.repeat = frame.repeat || (name != "" && s.taken[name])
	}
	if !frame.repeat {
		for _, name := range names {
			if name != "" {
				s.taken[name] = true
			}
		}
	}
	s.frames = append(s.frames, frame)
}

func (s *testSession) allFrames() []sessionFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.frames)
}

func (s *testSession) takenFrames() []sessionFrame {
	var taken []sessionFrame
	for _, frame := range s.allFrames() {
		if !frame.repeat {
			taken = append(taken, frame)
		}
	}
	return taken
}

func (s *testSession) takenComments() map[string]sessionFrame {
	taken := map[string]sessionFrame{}
	for _, frame := range s.takenFrames() {
		if frame.commentID != "" {
			taken[frame.commentID] = frame
		}
	}
	return taken
}

func (s *testSession) requireTakenOnce(t *testing.T, ids []string) {
	t.Helper()
	if missing := s.untaken(ids); len(missing) > 0 {
		t.Errorf("session %s has not taken %d of the %d comments addressed to it: %v", s.id, len(missing), len(ids), missing)
	}
}

func (s *testSession) untaken(ids []string) []string {
	taken := s.takenComments()
	var missing []string
	for _, id := range ids {
		if _, ok := taken[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing
}

func (s *testSession) requireInOrder(t *testing.T) {
	t.Helper()
	last := map[string]sessionFrame{}
	for _, frame := range s.takenFrames() {
		if frame.owner == "" {
			continue
		}
		if previous, ok := last[frame.owner]; ok && frame.seq <= previous.seq {
			t.Errorf("session %s took %s's event %s (seq %d, %s) after event %s (seq %d, %s)",
				s.id, frame.owner, frame.event, frame.seq, frame.kind, previous.event, previous.seq, previous.kind)
		}
		last[frame.owner] = frame
	}
}

func TestARoleHolderWhoseConnectionMovesGetsTheEventOnceAndInOrder(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	rig := newSessionRig(t, pair.nats)
	project := uniqueProjectKey(t, "RHM")
	name := strings.ToLower(project)
	pair.a.createProject(t, project, "Role holder "+project)
	routedIssue := func(t *testing.T, role string) string {
		t.Helper()
		key, _ := pair.a.createIssueIn(t, project, "Routed to "+role, "Routed.")
		pair.a.call(t, http.MethodPatch, "/api/v1/issues/"+key, fmt.Sprintf(`{"route":"role:%s"}`, role), http.StatusOK)
		waitForEveryEventPublished(t, pair.database)
		return key
	}
	writeComment := func(t *testing.T, key, body string) string {
		t.Helper()
		write := rig.postComment(pair.a, key, body)
		if write.err != nil {
			t.Fatalf("write %q: %v", body, write.err)
		}
		return write.commentID
	}
	takes := func(session *testSession, id string) func() bool {
		return func() bool {
			_, has := session.takenComments()[id]
			return has
		}
	}

	t.Run("the holder's connection drops", func(t *testing.T) {
		role := "drop-" + name
		holder := newTestSession(t, rig, "ses_"+name+"_dropping", contracts.LegacyAgentSubject("ses_"+name+"_dropping"))
		rig.registerHolder(t, role, holder.id)
		key := routedIssue(t, role)
		first := writeComment(t, key, "Event N.")
		waitUntil(t, outboxDeliveryWithin, "the holder taking event N", takes(holder, first))
		if err := holder.reconnect(t); err != nil {
			t.Fatalf("reconnect the holder: %v", err)
		}
		second := writeComment(t, key, "Event N+1.")
		waitUntil(t, outboxDeliveryWithin, "the holder taking event N+1", takes(holder, second))
		holder.requireTakenOnce(t, []string{first, second})
		holder.requireInOrder(t)
		requireCommentsPublished(t, pair, holder, first, second)
	})

	t.Run("the role moves to another session", func(t *testing.T) {
		role := "move-" + name
		leaving := newTestSession(t, rig, "ses_"+name+"_leaving", contracts.LegacyAgentSubject("ses_"+name+"_leaving"))
		arriving := newTestSession(t, rig, "ses_"+name+"_arriving", contracts.LegacyAgentSubject("ses_"+name+"_arriving"))
		rig.registerHolder(t, role, leaving.id)
		rig.registerSession(t, arriving.id)
		key := routedIssue(t, role)
		first := writeComment(t, key, "Event N.")
		waitUntil(t, outboxDeliveryWithin, "the holder taking event N", takes(leaving, first))
		if err := rig.claimRole(role, arriving.id); err != nil {
			t.Fatalf("move the role: %v", err)
		}
		second := writeComment(t, key, "Event N+1.")
		waitUntil(t, outboxDeliveryWithin, "the new holder taking event N+1", takes(arriving, second))
		if _, took := leaving.takenComments()[second]; took {
			t.Errorf("the session the role moved from took comment %s, written after the move", second)
		}
		requireCommentsPublished(t, pair, leaving, first)
		requireCommentsPublished(t, pair, arriving, second)
	})

	t.Run("the role moves while a forward of it is unacknowledged", func(t *testing.T) {
		role := "unacknowledged-" + name
		leaving := newTestSession(t, rig, "ses_"+name+"_stranded", contracts.LegacyAgentSubject("ses_"+name+"_stranded"))
		arriving := newTestSession(t, rig, "ses_"+name+"_taking", contracts.LegacyAgentSubject("ses_"+name+"_taking"))
		rig.registerHolder(t, role, leaving.id)
		rig.registerSession(t, arriving.id)
		key := routedIssue(t, role)
		js, err := rig.conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("JetStream context: %v", err)
		}
		head := streamHead(t, js)
		capturing := narrowAgentCapture(t, rig.conn, arriving.id)
		first := writeComment(t, key, "Event N.")
		waitUntil(t, outboxDeliveryWithin, "the holder being handed the forward", takes(leaving, first))
		forwarded := leaving.takenComments()[first]
		row, event := forwarded.eventRow(t), forwarded.event
		waitUntil(t, outboxDeliveryWithin, "the forward the stream did not acknowledge being counted against the event", func() bool {
			var attempts int
			var failure *string
			var published *time.Time
			if err := pair.database.Pool.QueryRow(context.Background(),
				`select attempt_count, publish_error, published_at from event_delivery where id = $1`, row).Scan(&attempts, &failure, &published); err != nil {
				t.Fatalf("read event %s: %v", event, err)
			}
			if published != nil {
				t.Fatalf("event %s was published though the stream stored no forward of it", event)
			}
			return attempts > 0 && failure != nil && strings.Contains(*failure, envoybustest.ErrUnacknowledged.Error())
		})

		if err := rig.claimRole(role, arriving.id); err != nil {
			t.Fatalf("move the role: %v", err)
		}

		waitUntil(t, outboxDeliveryWithin, "the new holder taking the event", takes(arriving, first))
		capturing()
		requireCommentsPublished(t, pair, arriving, first)
		if frames := framesOfComment(arriving, first); frames != 1 {
			t.Errorf("the session the role moved to was handed the event %d times, want the one forward that was made once it held the role", frames)
		}
		if copies := storedCopiesOf(t, js, head, contracts.LegacyAgentSubject(arriving.id), event); copies != 1 {
			t.Errorf("the stream holds %d copies of event %s on %s, want the one the new holder's consumer delivers",
				copies, event, contracts.LegacyAgentSubject(arriving.id))
		}
		if copies := storedCopiesOf(t, js, head, contracts.LegacyAgentSubject(leaving.id), event); copies != 0 {
			t.Errorf("the stream holds %d copies of event %s on %s, want none: the session the role left is delivered what its consumer holds, and nothing of this event is its to read",
				copies, event, contracts.LegacyAgentSubject(leaving.id))
		}
	})
}

func requireCommentsPublished(t *testing.T, pair *dispatchPair, holder *testSession, ids ...string) {
	t.Helper()
	taken := holder.takenComments()
	for _, id := range ids {
		frame, ok := taken[id]
		if !ok {
			t.Fatalf("the holder never took comment %s", id)
		}
		row := frame.eventRow(t)
		waitUntil(t, outboxDeliveryWithin, fmt.Sprintf("event %s being marked published", frame.event), func() bool {
			var published *time.Time
			if err := pair.database.Pool.QueryRow(context.Background(),
				`select published_at from event_delivery where id = $1`, row).Scan(&published); err != nil {
				t.Fatalf("read event %s's published_at: %v", frame.event, err)
			}
			return published != nil
		})
	}
	pair.requireRunning(t)
}

func narrowAgentCapture(t *testing.T, conn *natsgo.Conn, holders ...string) func() {
	t.Helper()
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	setSubjects := func(change func([]string) []string) []string {
		t.Helper()
		stream, err := js.Stream(ctx, testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatalf("read the notification stream: %v", err)
		}
		config := stream.CachedInfo().Config
		before := config.Subjects
		config.Subjects = change(slices.Clone(before))
		if _, err := js.UpdateStream(ctx, config); err != nil {
			t.Fatalf("set the notification stream's subjects: %v", err)
		}
		return before
	}
	before := setSubjects(func(subjects []string) []string {
		narrowed := slices.DeleteFunc(subjects, func(subject string) bool {
			return subject == contracts.AgentTopicPrefix+">"
		})
		for _, holder := range holders {
			narrowed = append(narrowed, contracts.LegacyAgentSubject(holder))
		}
		return narrowed
	})
	var restoreOnce sync.Once
	restore := func() {
		restoreOnce.Do(func() { setSubjects(func([]string) []string { return before }) })
	}
	t.Cleanup(restore)
	return restore
}

func framesOfComment(session *testSession, id string) int {
	frames := 0
	for _, frame := range session.allFrames() {
		if frame.commentID == id {
			frames++
		}
	}
	return frames
}

func storedCopiesOf(t *testing.T, js natsgo.JetStreamContext, head uint64, subject, event string) int {
	t.Helper()
	copies := 0
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if message.subject == subject && message.item.EventID == event {
			copies++
		}
	}
	return copies
}
