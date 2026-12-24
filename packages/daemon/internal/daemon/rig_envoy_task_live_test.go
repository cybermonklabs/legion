package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const envoyRelaunchUnwritten = "resumed-card-unwritten"

const envoyRelaunchTakeBound = 15 * time.Second

const envoyRelaunchForward = "envoy.role.forward."

var envoyRelaunchEventID = regexp.MustCompile(`^[0-9a-f]{32}$`)

const (
	envoyRelaunchPublishedLine = "supervise: the task was published to the claim's role"
	envoyRelaunchChargedLine   = "supervise: prompt failure"
	envoyRelaunchRetiredLine   = "supervise: retired after prompt failures"
	envoyRelaunchLaunchedLine  = "supervise: launched"
	envoyRelaunchTookLine      = "supervise: the agent took the task from its Envoy card"
	envoyRelaunchKeptLine      = "supervise: the turn that took the task ended in a provider error or with no answer of a model; the task is kept and published again after the ladder's wait"
	envoyRelaunchEndedLine     = "supervise: the relaunch ended work the agent had running"
)

// TestAnUntakenTaskIsChargedAsAMissedTurnAndAfterTheRelaunchItsRepublishReachesTheSession holds,
// for each case the file header names, that the listener stored the first publish of the task for
// the session holding the claim's role, from the role's topic, under the task's delivery id, and
// relayed it to that session's process; and then what the case says of the relaunch, the publishes
// after it, the copies the stream holds and the take that settles the task.
func TestAnUntakenTaskIsChargedAsAMissedTurnAndAfterTheRelaunchItsRepublishReachesTheSession(t *testing.T) {
	t.Parallel()
	names := []string{envoyRelaunchUnwritten}
	plans := map[string]idleRigPlan{
		envoyRelaunchUnwritten: {TakeTurn: false, WithholdsDone: true},
	}
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.WorkerRPCTimeout = envoyRelaunchTakeBound
	}}, plans, names...)
	ctx := testwait.Context(t)
	proofs := map[string]*envoyRelaunchProof{}
	firsts := map[string]envoyRelaunchFirst{}
	for _, issue := range rig.issues {
		token := rig.token(issue)
		p := &envoyRelaunchProof{t: t, ctx: ctx, rig: rig, issue: issue, token: token, role: string(issue.role)}
		proofs[issue.name], firsts[issue.name] = p, p.firstPublish(envoyRelaunchTask(t, ctx, rig, token))
	}
	ends := map[string]envoyRelaunchEnd{}
	unwritten := proofs[envoyRelaunchUnwritten]
	unwrittenFirst := firsts[envoyRelaunchUnwritten]
	unwrittenConsumer := unwritten.relayConsumer(unwrittenFirst.session)
	if info, err := unwrittenConsumer.Info(ctx); err != nil || info.AckFloor.Stream >= unwrittenFirst.sequence {
		t.Fatalf("consumer of the unwritten card at sequence %d: info %+v, error %v; want it delivered but not acknowledged", unwrittenFirst.sequence, info, err)
	}
	ends[envoyRelaunchUnwritten] = unwritten.suspend(unwrittenFirst)
	for _, issue := range rig.issues {
		p, first, end := proofs[issue.name], firsts[issue.name], ends[issue.name]
		t.Run(issue.name, func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Log(rig.diagnose())
				}
			}()
			p.t = t
			switch issue.name {
			case envoyRelaunchUnwritten:
				again := p.resumed(first, end, idleRigPlan{TakeTurn: true})
				p.unwrittenCardIsTakenFromTheRelay(first, end, again)
			}
		})
	}
}

func envoyRelaunchTask(t *testing.T, ctx context.Context, rig *idleWakeRig, token claim.Token) string {
	t.Helper()
	var id string
	idleRigEventually(t, "the task the claim "+string(token)+" holds", func() bool {
		err := rig.pool.QueryRow(ctx, "select delivery_id from pending_task_deliveries where claim_token = $1", string(token)).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the task the claim %s holds: %v", token, err)
		}
		return id != ""
	})
	return id
}

type envoyRelaunchProof struct {
	t     *testing.T
	ctx   context.Context
	rig   *idleWakeRig
	issue idleRigIssue
	token claim.Token
	role  string
}

type envoyRelaunchCopy struct {
	envelope listenerwire.Envelope
	sequence uint64
	payload  struct {
		DeliveryID string `json:"delivery_id"`
		Claim      string `json:"claim"`
		Generation uint64 `json:"generation"`
		Task       string `json:"task"`
	}
}

type envoyRelaunchFirst struct {
	line       int
	delivery   string
	session    string
	eventID    string
	generation string
	sequence   uint64
}

type envoyRelaunchEnd struct {
	line int
	at   time.Time
}

type envoyRelaunchAgain struct {
	line int
}

func (p *envoyRelaunchProof) firstPublish(delivery string) envoyRelaunchFirst {
	p.t.Helper()
	key, topic := envoyRelaunchForward+delivery, notify.RoleTopicPrefix+string(p.token)
	var lines []map[string]any
	published := -1
	idleRigEventually(p.t, "the first publish of task "+delivery+" to role topic "+topic+", or a charge of the claim", func() bool {
		lines = p.lines()
		published = envoyRelaunchLineAfter(lines, -1, envoyRelaunchPublishedLine, envoyRelaunchOfTask(delivery))
		return published >= 0 || envoyRelaunchLineAfter(lines, -1, envoyRelaunchChargedLine, nil) >= 0 ||
			envoyRelaunchLineAfter(lines, -1, envoyRelaunchRetiredLine, nil) >= 0
	})
	if published < 0 {
		p.t.Fatalf("the claim %s was charged for the take of task %s, which the daemon never published to role topic %s; the listener's stream holds %s of it on all sessions' agent subjects, want one under key %s",
			p.token, delivery, topic, envoyRelaunchEvents(p.storedOn(idleRigAgentSubjectPrefix+">", delivery)), key)
	}
	line := lines[published]
	session, eventID := envoyRelaunchField(line, "holder"), envoyRelaunchField(line, "eventID")
	if session == "" || eventID == "" || envoyRelaunchField(line, "key") != delivery || envoyRelaunchField(line, "repeat") != "false" {
		p.t.Fatalf("the first publish of task %s = %v; want it under the task's delivery id, answered with the holder and the event id of a copy the listener stored new", delivery, line)
	}
	launched := envoyRelaunchLineBefore(lines, published, envoyRelaunchLaunchedLine)
	if launched < 0 {
		p.t.Fatalf("the claim %s published task %s before any process of it was logged as launched", p.token, delivery)
	}
	first := envoyRelaunchFirst{line: published, delivery: delivery, session: session, eventID: eventID,
		generation: envoyRelaunchField(lines[launched], "generation")}
	first.sequence = p.copyHeld(first, session, delivery, eventID, first.generation).sequence
	idleRigEventually(p.t, "the process of session "+session+" to be relayed copy "+eventID+" of task "+delivery, func() bool {
		return len(p.relayed(eventID, delivery, session)) > 0
	})
	p.t.Logf("task %s was published to %s, stored for session %s as event %s and relayed to its process (generation %s)",
		delivery, topic, session, eventID, first.generation)
	return first
}

func (p *envoyRelaunchProof) relayConsumer(session string) jetstream.Consumer {
	p.t.Helper()
	stream, err := p.rig.js.Stream(p.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatalf("open the listener's stream: %v", err)
	}
	fixed := consumernames.SessionNaming().Fixed(session)
	listed := stream.ListConsumers(p.ctx)
	var name string
	for info := range listed.Info() {
		if info.Name != fixed && info.Config.Metadata[consumernames.SessionIDMetadataKey] != session {
			continue
		}
		if name != "" {
			p.t.Fatalf("consumers %s and %s both belong to session %s", name, info.Name, session)
		}
		name = info.Name
	}
	if err := listed.Err(); err != nil || name == "" {
		p.t.Fatalf("find the consumer of session %s: name %q, error %v", session, name, err)
	}
	consumer, err := stream.Consumer(p.ctx, name)
	if err != nil {
		p.t.Fatalf("open the consumer %s of session %s: %v", name, session, err)
	}
	return consumer
}

func (p *envoyRelaunchProof) suspend(first envoyRelaunchFirst) envoyRelaunchEnd {
	p.t.Helper()
	from := len(p.lines()) - 1
	path := "/legion/v1/operator/claims/" + string(p.token) + "/suspend"
	if status, body := p.rig.api.request(http.MethodPost, path, nil, true); status != http.StatusOK && status != http.StatusAccepted {
		p.t.Fatalf("the operator's suspension of %s = %d %s", p.token, status, body)
	}
	idleRigEventually(p.t, "the claim "+string(p.token)+" suspended", func() bool {
		return p.rig.api.claim(p.token).State == string(supervise.StateSuspended)
	})
	at := time.Now()
	lines := p.lines()
	if ended := envoyRelaunchLineAfter(lines, from, envoyRelaunchEndedLine, nil); ended >= 0 {
		p.t.Fatalf("the suspension of %s recorded work it ended (%v): the task's next text would carry its sentence, which this case, a resume with the task's text unchanged, does not set up",
			p.token, lines[ended])
	}
	for i := first.line + 1; i < len(lines); i++ {
		if lines[i]["msg"] == envoyRelaunchPublishedLine && envoyRelaunchField(lines[i], "delivery") == first.delivery &&
			envoyRelaunchField(lines[i], "key") != first.delivery {
			p.t.Fatalf("a bound for the take of task %s ran out after a repeat before the suspension landed (%v): the suspension came too late for this case's timing (envoyRelaunchTakeBound)",
				first.delivery, lines[i])
		}
	}
	return envoyRelaunchEnd{line: from, at: at}
}

func (p *envoyRelaunchProof) resumed(first envoyRelaunchFirst, end envoyRelaunchEnd, plan idleRigPlan) envoyRelaunchAgain {
	p.t.Helper()
	p.rig.agents.setPlan(p.issue.key, p.role, plan)
	path := "/legion/v1/operator/claims/" + string(p.token) + "/resume"
	if status, body := p.rig.api.request(http.MethodPost, path, nil, true); status != http.StatusOK && status != http.StatusAccepted {
		p.t.Fatalf("the operator's resume of %s = %d %s", p.token, status, body)
	}
	var lines []map[string]any
	launched := -1
	idleRigEventually(p.t, "the relaunch of "+string(p.token)+" after its suspension", func() bool {
		lines = p.lines()
		launched = envoyRelaunchLineAfter(lines, end.line, envoyRelaunchLaunchedLine, nil)
		return launched >= 0
	})
	if envoyRelaunchField(lines[launched], "resumedBy") != "file" {
		p.t.Fatalf("the relaunch after the suspension = %v; want it to resume the session's file, the session %s", lines[launched], first.session)
	}
	return envoyRelaunchAgain{line: launched}
}

func (p *envoyRelaunchProof) unwrittenCardIsTakenFromTheRelay(first envoyRelaunchFirst, end envoyRelaunchEnd, again envoyRelaunchAgain) {
	p.t.Helper()
	idleRigEventually(p.t, "the resumed process of session "+first.session+" to be relayed copy "+first.eventID+" of task "+first.delivery+" again", func() bool {
		for _, relayed := range p.relayed(first.eventID, first.delivery, first.session) {
			if relayed.At.After(end.at) {
				return true
			}
		}
		return false
	})
	p.settled(first, again.line, first.eventID)
	lines := p.lines()
	for i := first.line + 1; i < len(lines); i++ {
		if lines[i]["msg"] == envoyRelaunchPublishedLine && envoyRelaunchField(lines[i], "delivery") == first.delivery &&
			envoyRelaunchField(lines[i], "key") != first.delivery {
			p.t.Fatalf("task %s was published under another key, a new card for a session that held the first one unwritten: %v", first.delivery, lines[i])
		}
	}
	if copies := p.storedOn(idleRigAgentSubjectPrefix+">", first.delivery); len(copies) != 1 ||
		copies[0].envelope.EventID != first.eventID || copies[0].envelope.DedupeKey != envoyRelaunchForward+first.delivery {
		p.t.Fatalf("the listener's stream holds %s of task %s on all sessions' agent subjects; want the first copy %s under key %s alone",
			envoyRelaunchEvents(copies), first.delivery, first.eventID, envoyRelaunchForward+first.delivery)
	}
}

func (p *envoyRelaunchProof) settled(first envoyRelaunchFirst, from int, eventID string) {
	p.t.Helper()
	var lines []map[string]any
	took := -1
	idleRigEventually(p.t, "the take of task "+first.delivery+" from card "+eventID, func() bool {
		lines = p.lines()
		took = envoyRelaunchLineAfter(lines, from, envoyRelaunchTookLine, envoyRelaunchOfTask(first.delivery))
		return took >= 0
	})
	if envoyRelaunchField(lines[took], "eventID") != eventID {
		p.t.Fatalf("the take of task %s = %v; want it from the card of event %s", first.delivery, lines[took], eventID)
	}
	kept := -1
	idleRigEventually(p.t, "the turn that took task "+first.delivery+" to settle it", func() bool {
		kept = envoyRelaunchLineAfter(p.lines(), took, envoyRelaunchKeptLine, envoyRelaunchOfTask(first.delivery))
		return kept >= 0 || p.ran(first.delivery)
	})
	if kept >= 0 {
		p.t.Fatalf("the turn that took task %s from card %s left it unworked, and the daemon kept it: %v", first.delivery, eventID, p.lines()[kept])
	}
}

func (p *envoyRelaunchProof) ran(delivery string) bool {
	p.t.Helper()
	var ran bool
	err := p.rig.pool.QueryRow(p.ctx, "select carried_ran from pending_task_deliveries where claim_token = $1 and delivery_id = $2",
		string(p.token), delivery).Scan(&ran)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return true
	case err != nil:
		p.t.Fatalf("read the task %s the claim %s holds: %v", delivery, p.token, err)
	}
	return ran
}

func (p *envoyRelaunchProof) copyHeld(first envoyRelaunchFirst, session, key, eventID, generation string) envoyRelaunchCopy {
	p.t.Helper()
	if !envoyRelaunchEventID.MatchString(eventID) {
		p.t.Fatalf("event id %q for session %s under key %s is not an Envoy event id", eventID, session, key)
	}
	topic := notify.RoleTopicPrefix + string(p.token)
	copies := envoyRelaunchUnder(p.storedOn(idleRigAgentSubjectPrefix+session, first.delivery), key)
	if len(copies) != 1 || copies[0].envelope.EventID != eventID {
		p.t.Fatalf("the listener's stream holds %s for session %s under key %s; want the one copy %s the daemon was answered with",
			envoyRelaunchEvents(copies), session, envoyRelaunchForward+key, eventID)
	}
	stored := copies[0]
	if stored.envelope.Topic != topic || stored.payload.DeliveryID != first.delivery || stored.payload.Claim != string(p.token) ||
		strconv.FormatUint(stored.payload.Generation, 10) != generation {
		p.t.Fatalf("the copy %s stored for session %s came from topic %q naming %+v; want it from %s naming task %s, claim %s and generation %s",
			eventID, session, stored.envelope.Topic, stored.payload, topic, first.delivery, p.token, generation)
	}
	return stored
}

func (p *envoyRelaunchProof) storedOn(subject, delivery string) []envoyRelaunchCopy {
	p.t.Helper()
	stream, err := p.rig.js.Stream(p.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatalf("open the listener's stream: %v", err)
	}
	info, err := stream.Info(p.ctx, jetstream.WithSubjectFilter(subject))
	if err != nil {
		p.t.Fatalf("read the listener's stream on %s: %v", subject, err)
	}
	var held uint64
	for _, count := range info.State.Subjects {
		held += count
	}
	if held == 0 {
		return nil
	}
	consumer, err := stream.OrderedConsumer(p.ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverAllPolicy, InactiveThreshold: 30 * time.Second,
	})
	if err != nil {
		p.t.Fatalf("read %s: %v", subject, err)
	}
	forward := envoyRelaunchForward + delivery
	derived := forward + "."
	var copies []envoyRelaunchCopy
	for read := uint64(0); read < held; {
		batch, err := consumer.Fetch(int(held-read), jetstream.FetchContext(p.ctx))
		if err != nil {
			p.t.Fatalf("fetch %s: %v", subject, err)
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			var stored envoyRelaunchCopy
			if err := json.Unmarshal(msg.Data(), &stored.envelope); err != nil {
				p.t.Fatalf("decode a message the stream holds on %s: %v", msg.Subject(), err)
			}
			if key := stored.envelope.DedupeKey; key != forward && !strings.HasPrefix(key, derived) {
				continue
			}
			if err := json.Unmarshal([]byte(stored.envelope.Payload), &stored.payload); err != nil {
				p.t.Fatalf("decode the payload of copy %s on %s: %v", stored.envelope.EventID, msg.Subject(), err)
			}
			meta, err := msg.Metadata()
			if err != nil || meta.Sequence.Stream == 0 {
				p.t.Fatalf("read the stream sequence of event %s: %+v, %v", stored.envelope.EventID, meta, err)
			}
			stored.sequence = meta.Sequence.Stream
			copies = append(copies, stored)
		}
		if err := batch.Error(); err != nil && got == 0 {
			p.t.Fatalf("fetch %s: %v", subject, err)
		}
		read += uint64(got)
	}
	return copies
}

func envoyRelaunchUnder(copies []envoyRelaunchCopy, key string) []envoyRelaunchCopy {
	var under []envoyRelaunchCopy
	for _, stored := range copies {
		if stored.envelope.DedupeKey == envoyRelaunchForward+key {
			under = append(under, stored)
		}
	}
	return under
}

func (p *envoyRelaunchProof) relayed(eventID, delivery, session string) []idleRigMessage {
	var relayed []idleRigMessage
	for _, message := range p.rig.agents.prompts(p.issue.key, p.role) {
		if message.ID == eventID && message.Delivery == delivery && message.Session == session {
			relayed = append(relayed, message)
		}
	}
	return relayed
}

func (p *envoyRelaunchProof) lines() []map[string]any {
	var lines []map[string]any
	for line := range strings.SplitSeq(p.rig.logs.String(), "\n") {
		var entry map[string]any
		if line == "" || json.Unmarshal([]byte(line), &entry) != nil || entry["claim"] != string(p.token) {
			continue
		}
		lines = append(lines, entry)
	}
	return lines
}

func envoyRelaunchLineAfter(lines []map[string]any, from int, msg string, match func(map[string]any) bool) int {
	for i := from + 1; i < len(lines); i++ {
		if lines[i]["msg"] == msg && (match == nil || match(lines[i])) {
			return i
		}
	}
	return -1
}

func envoyRelaunchLineBefore(lines []map[string]any, until int, msg string) int {
	for i := until - 1; i >= 0; i-- {
		if lines[i]["msg"] == msg {
			return i
		}
	}
	return -1
}

func envoyRelaunchOfTask(delivery string) func(map[string]any) bool {
	return func(line map[string]any) bool { return envoyRelaunchField(line, "delivery") == delivery }
}

func envoyRelaunchField(line map[string]any, name string) string {
	value, ok := line[name]
	if !ok {
		return ""
	}
	return fmt.Sprint(value)
}

func envoyRelaunchEvents(copies []envoyRelaunchCopy) string {
	events := make([]string, 0, len(copies))
	for _, stored := range copies {
		events = append(events, stored.envelope.DedupeKey+"="+stored.envelope.EventID)
	}
	return fmt.Sprintf("%d copies %v", len(copies), events)
}
