//go:build e2e

package main

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const releasedRole = "released-plugins-reviewer"

type releasedOnceRig struct {
	natsURL  string
	conn     *natsgo.Conn
	bus      *bus.Client
	shared   *listenertest.Listener
	edge     *listenertest.Listener
	dispatch *dispatchenvoy.Client
	session  map[string]string
	events   int64
}

func newReleasedOnceRig(t *testing.T) *releasedOnceRig {
	t.Helper()
	_, natsURL := testnats.Start(t)
	rig := &releasedOnceRig{natsURL: natsURL, conn: testnats.Connect(t, natsURL), events: 40}
	broker := releasedBroker(t)
	account := writeFile(t, "broker-account-token", "released-plugins-listener-account\n")
	brokered := []string{
		"ENVOY_AGENT_SECRETS_URL=" + broker,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account,
	}
	identity := newReleasedIdentity(t)
	rig.shared = startReleasedListener(t, natsURL, "released-shared", listenertest.Options{
		Token: releasedToken, PublicURL: true, Env: slices.Concat(brokered, identity.listenerSettings()),
	})
	rig.edge = startReleasedListener(t, natsURL, "released-edge", listenertest.Options{
		PublicURL: true, Env: append(brokered,
			"ENVOY_EDGE_PROJECTS="+releasedProject,
			"ENVOY_DISPATCH_URL="+broker,
			"ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE="+account),
	})
	rig.bus = bustest.Client(t, natsURL)
	rig.dispatch = dispatchenvoy.New(rig.shared.URL, dispatchenvoy.WithAccountTokenFile(identity.token(t, releasedDispatch)))
	rig.session = map[string]string{
		"AGENT_SECRETS_URL":                broker,
		"AGENT_SECRETS_MACHINE_IDENTITY":   "kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE": writeFile(t, "machine-token", "released-plugins-machine\n"),
		"AGENT_SECRETS_KEY_DIR":            releasedSessionKey(t),
		"ENVOY_HEARTBEAT_MS":               "2000",
	}
	return rig
}

func (r *releasedOnceRig) at(listener *listenertest.Listener, natsURL string) map[string]string {
	env := maps.Clone(r.session)
	env["ENVOY_URL"], env["ENVOY_NATS_URL"] = listener.URL, natsURL
	return env
}

type releasedComment struct {
	id, words string
	event     model.Event
}

func (r *releasedOnceRig) event(typ, comment, words string, targets ...string) model.Event {
	r.events++
	issue, person := releasedIssue, model.Actor{Kind: "user", ID: dispatchTestLogin}
	now := time.Now().UTC().Truncate(time.Microsecond)
	mentions := []model.Mention{}
	for _, target := range targets {
		mentions = append(mentions, model.Mention{Target: target, Delivery: "steer"})
	}
	stored := model.Comment{
		ID: comment, IssueKey: &issue, Author: person, Body: words, CreatedAt: now,
		Mentions: mentions, Deliveries: []model.CommentDelivery{},
	}
	if typ == "comment.edited" {
		stored.EditedAt = new(now.Format(time.RFC3339Nano))
	}
	return model.Event{
		ID: r.events, IssueKey: &issue, Project: releasedProject, Seq: int(r.events), Type: typ, Actor: person,
		Notify: true, CreatedAt: now, Payload: model.CommentEventPayload{Comment: stored, ThreadRootID: comment},
	}
}

func (r *releasedOnceRig) comment(targets ...string) releasedComment {
	id, words := uuid.NewString(), releasedWords("FROM-A-PERSON")
	return releasedComment{id: id, words: words, event: r.event("comment.created", id, words, targets...)}
}

func (r *releasedOnceRig) publish(t *testing.T, item contracts.Envelope, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		item.Topic = subject
		if ack, err := r.bus.PublishAckWithin(testwait.Context(t), item); err != nil || ack.Duplicate {
			t.Fatalf("store %s on %s: %+v, %v; want a new frame", item.EventID, subject, ack, err)
		}
	}
}

func (r *releasedOnceRig) publishToTopic(t *testing.T, event model.Event) {
	t.Helper()
	item, subjects, err := outbox.Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	r.publish(t, item, subjects...)
}

func (r *releasedOnceRig) publishCopy(t *testing.T, event model.Event, session string, sends ...contracts.DispatchCommentSend) {
	t.Helper()
	item, _, err := outbox.Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	fields, closed := strings.CutSuffix(item.Payload, "}")
	if !closed {
		t.Fatalf("the payload of %s is no object: %s", item.EventID, item.Payload)
	}
	item.Payload = fields + `,"comment_sends":` + jsonBody(t, append([]contracts.DispatchCommentSend{}, sends...)) + "}"
	r.publish(t, item, contracts.LegacyAgentSubject(session))
}

func (r *releasedOnceRig) send(t *testing.T, comment releasedComment, delivery contracts.DispatchCommentDelivery, session string) {
	t.Helper()
	frame, err := model.CommentDeliveryFrame(comment.event, delivery)
	if err != nil {
		t.Fatal(err)
	}
	role, toARole := strings.CutPrefix(delivery.Target, "role:")
	if !toARole {
		role = ""
	}
	sent, err := r.dispatch.Send(testwait.Context(t), dispatchenvoy.SendInput{
		TargetSession: session, Message: comment.words, Payload: frame, Role: role,
		IdempotencyKey: model.PostSendKey(comment.id, delivery.Target, delivery.Mode, "steer", model.SendKeyFormComment),
	})
	if err != nil || sent.Duplicate || sent.EnvelopeID != delivery.EventID {
		t.Fatalf("send %s: %+v, %v; want it stored once as %s", comment.words, sent, err, delivery.EventID)
	}
}

func (r *releasedOnceRig) steer(t *testing.T, comment releasedComment, target, session string) contracts.DispatchCommentDelivery {
	t.Helper()
	delivery, err := model.CommentDeliveryMembers(comment.id, target, 1, "steer", &comment.event, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.send(t, comment, delivery, session)
	return delivery
}

func (r *releasedOnceRig) taken(t *testing.T, host *releasedHost, session string) {
	t.Helper()
	host.awaitShown(t, tellReleasedSession(t, r.shared.URL, session), 1)
}

func TestReleasedPluginsShowACommentOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, rig *releasedOnceRig, host *releasedHost)
	}{
		{"1-stopped-before-the-listener-hears-steer", stoppedBeforeTheListenerHears},
		{"2-steer-at-the-edge-then-the-first-listener", func(t *testing.T, rig *releasedOnceRig, host *releasedHost) {
			takenAtTheEdge(t, rig, host)
		}},
		{"3-a-role-moves-and-its-former-holder-has-a-copy", roleMovesAndACopyComes},
		{"6-a-retry-in-aside", retryInAside},
		{"7-the-claimant-follows-the-topic", claimantFollowsTheTopic},
		{"8-an-edit-behind-the-comment", editBehindTheComment},
	} {
		t.Run(row.name, func(t *testing.T) {
			eachReleasedPlugin(t, func(t *testing.T, plugin releasedPlugin) {
				rig := newReleasedOnceRig(t)
				row.run(t, rig, startReleasedHost(t, plugin))
			})
		})
	}
}

func stoppedBeforeTheListenerHears(t *testing.T, rig *releasedOnceRig, host *releasedHost) {
	proxy := testnats.StartProxy(t, rig.natsURL)
	session := host.start(t, rig.at(rig.shared, proxy.URL()), followsTheIssue)
	awaitReleasedSession(t, rig.shared.URL, session, "with the issue's topic", followsReleasedTopic)
	unheard := proxy.Withhold("", bus.RelayReplyDone)
	comment := rig.comment("session:" + session)
	rig.steer(t, comment, "session:"+session, session)
	host.awaitShown(t, comment.words, 1)
	rig.taken(t, host, session)
	testwait.Receive(t, "the session's answer that the listener does not hear", unheard.Held())
	requireUnheard(t, rig.conn, session)
	host.ask(t, "kill", nil)

	after := rig.comment()
	rig.publishToTopic(t, comment.event)
	rig.publishToTopic(t, after.event)
	host.start(t, rig.at(rig.shared, rig.natsURL))
	host.awaitShown(t, after.words, 1)
	host.requireShown(t, comment.words, 1)
}

func takenAtTheEdge(t *testing.T, rig *releasedOnceRig, host *releasedHost, edits ...string) (releasedComment, string) {
	t.Helper()
	session := host.start(t, rig.at(rig.edge, rig.natsURL), followsTheIssue)
	awaitReleasedSession(t, rig.shared.URL, session, "at the edge listener with the issue's topic", func(entry listenerwire.SessionInfo) bool {
		return entry.MachineID == "released-edge" && followsReleasedTopic(entry)
	})
	comment := rig.comment("session:" + session)
	rig.steer(t, comment, "session:"+session, session)
	host.awaitShown(t, comment.words, 1)
	rig.taken(t, host, session)
	host.ask(t, "end", nil)

	rig.publishToTopic(t, comment.event)
	for _, edited := range edits {
		rig.publishToTopic(t, rig.event("comment.edited", comment.id, edited, "session:"+session))
	}
	after := rig.comment()
	rig.publishToTopic(t, after.event)
	host.start(t, rig.at(rig.shared, rig.natsURL))
	awaitReleasedSession(t, rig.shared.URL, session, "at the first listener", func(entry listenerwire.SessionInfo) bool {
		return entry.MachineID == "released-shared"
	})
	host.awaitShown(t, after.words, 1)
	host.requireShown(t, comment.words, 1)
	return comment, session
}

func roleMovesAndACopyComes(t *testing.T, rig *releasedOnceRig, host *releasedHost) {
	cut := newReleasedCut(t, rig.natsURL)
	session := host.start(t, rig.at(rig.shared, cut.proxy.URL()),
		releasedCall{Tool: "envoy_role_set", Args: map[string]any{"role": releasedRole}})
	awaitReleasedSession(t, rig.shared.URL, session, "as the holder of "+releasedRole, func(entry listenerwire.SessionInfo) bool {
		return slices.Contains(entry.Roles, releasedRole)
	})
	comment := rig.comment("role:" + releasedRole)
	var steer contracts.DispatchCommentDelivery
	cut.givesBackOnce(t, session, comment.words, func() {
		steer = rig.steer(t, comment, "role:"+releasedRole, session)
	})

	second := "ses_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	holder := listenertest.StartStandIn(t, rig.conn, second, listenertest.Done)
	callReleasedListener(t, rig.shared.URL, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: second, Topics: []string{}, Capabilities: []string{"aside", "btw", "steer"}, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: uuid.NewString()},
	}, nil)
	callReleasedListener(t, rig.shared.URL, http.MethodPost, "/v1/roles/set",
		listenerwire.RoleSetRequest{SessionID: second, Role: releasedRole}, nil)
	awaitReleasedFrame(t, holder, comment.words)

	cut.proxy.Restore()
	rig.publishCopy(t, comment.event, session, contracts.DispatchCommentSend{
		Attempt: steer.Attempt, Mode: steer.Mode, CommentID: steer.CommentID, Target: steer.Target, EventKey: steer.EventKey,
	})
	host.awaitShown(t, comment.words, 1)
	rig.taken(t, host, session)
	host.requireShown(t, comment.words, 1)
}

func retryInAside(t *testing.T, rig *releasedOnceRig, host *releasedHost) {
	comment, session := takenAtTheEdge(t, rig, host)
	delivery, err := model.CommentDeliveryMembers(comment.id, "session:"+session, 2, "aside", &comment.event, true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.send(t, comment, delivery, session)
	rig.taken(t, host, session)
	host.requireShown(t, comment.words, 2)
}

func claimantFollowsTheTopic(t *testing.T, rig *releasedOnceRig, host *releasedHost) {
	session := host.start(t, rig.at(rig.shared, rig.natsURL), followsTheIssue)
	awaitReleasedSession(t, rig.shared.URL, session, "with the issue's topic", followsReleasedTopic)
	comment := rig.comment()
	rig.publishToTopic(t, comment.event)
	rig.publishCopy(t, comment.event, session)
	rig.taken(t, host, session)
	host.requireShown(t, comment.words, 1)
}

func editBehindTheComment(t *testing.T, rig *releasedOnceRig, host *releasedHost) {
	edited := releasedWords("EDITED-BY-A-PERSON")
	comment, _ := takenAtTheEdge(t, rig, host, edited)
	host.requireShown(t, edited, 1)
	shown := host.ask(t, "state", nil).Shown
	position := func(words string) int {
		return slices.IndexFunc(shown, func(text string) bool { return strings.Contains(text, words) })
	}
	if at := position(edited); at >= 0 && at < position(comment.words) {
		t.Errorf("%s shows the edit before the comment:\n%s", host.plugin.name, strings.Join(shown, "\n---\n"))
	}
}
