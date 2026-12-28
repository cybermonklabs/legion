package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	memberOfPriv = `{"kind":"user","id":"member@example.com"}`
	outsideFull  = `{"kind":"user","id":"outsider@example.com"}`
	memberOfOthr = `{"kind":"user","id":"elsewhere@example.com"}`
	limitedInfra = `{"kind":"user","id":"outside@example.com"}`
)

// postOf is a message on issue to target, published on topic, whose stored writer is author. projects are those of a
// writing credential that names several.
func postOf(t *testing.T, database *dispatchstore.Store, topic, target, issue, author string, projects []string) contracts.Envelope {
	t.Helper()
	item := listenerStoredMessage(t, database, topic, target, &issue)
	post, ok := bus.ParseDispatchPostEventID(item.SourceEventID)
	if !ok {
		t.Fatalf("the stored message's envelope names no post: %q", item.SourceEventID)
	}
	if _, err := database.Pool.Exec(t.Context(), `update messages set author = $1::jsonb where id = $2::uuid`, author, post.ID); err != nil {
		t.Fatal(err)
	}
	_, addressee, _ := strings.Cut(target, ":")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state, writer_projects)
		select 'message', id, target, 1, $2::text, 'direct', 'btw', 'post-' || id::text, 'queued', $3::text[] from messages where id = $1::uuid
	`, post.ID, addressee, projects); err != nil {
		t.Fatal(err)
	}
	return item
}

// seedPostWriters is a database in which PRIV is private, hidden is a session of PRIV that member@example.com sees,
// outsider@example.com is a full member outside PRIV, elsewhere@example.com sees the private project OTHR alone, and
// outside@example.com is a limited member of INFRA (seedListenerAccess).
func seedPostWriters(t *testing.T, hidden string) *dispatchstore.Store {
	t.Helper()
	database := seedListenerAccess(t)
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'PRIV'`,
		`insert into projects(key, name, default_assignee, visibility) values ('OTHR', 'Another private project', 'alice', 'private')`,
		`insert into people(email, member_kind) values ('member@example.com', 'full'), ('outsider@example.com', 'full'), ('elsewhere@example.com', 'full')`,
		`insert into project_access(project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'member@example.com', '{"kind":"user","id":"alice"}'),
			('OTHR', 'person', 'elsewhere@example.com', '{"kind":"user","id":"alice"}')`,
		`insert into issues(key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'Public issue', '{"kind":"user","id":"alice"}', 'U'),
			('PRIV-1', 'PRIV', 1, 'Private issue', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into agent_sessions(id, person, project_key, placed_by_broker, target_project_keys)
			values ('` + hidden + `', 'member@example.com', 'PRIV', true, array['PRIV'])`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func TestARolePostPassesOnlyToAHolderThatItsWriterSees(t *testing.T) {
	t.Parallel()
	const hidden, visible = privOwner, privIntruder
	rig := newPrivateRig(t)
	database := seedPostWriters(t, hidden)
	canonicalListenerAccess(t, rig, database)
	hiddenHolder := startSessionStandIn(t, rig.url, hidden, answerDone)
	hiddenToken := listenerCredentialToken(t, rig, hidden, "member@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, hiddenToken, hidden, infraEvent), http.StatusOK, "the registration of PRIV's session")
	visibleHolder := startSessionStandIn(t, rig.url, visible, answerDone)
	visibleToken := listenerCredentialToken(t, rig, visible, "outside@example.com", "INFRA")
	requireStatus(t, rig.subscribe(t, visibleToken, visible), http.StatusOK, "the registration of a session of no private project")
	cfg := *rig.deps.delivery
	drain := func(t *testing.T, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time) {
		t.Helper()
		awaitKeptHandoversIdle(t, &cfg, role)
		if err := drainKeptRole(testwait.Context(t), cfg, role, now); err != nil {
			t.Fatal(err)
		}
	}

	for index, row := range []struct {
		name, author string
		projects     []string
		reaches      bool
	}{
		{"a member of PRIV", memberOfPriv, nil, true},
		{"a full member outside PRIV", outsideFull, nil, false},
		{"a full member who sees OTHR and not PRIV", memberOfOthr, nil, false},
		{"a limited member of INFRA", limitedInfra, nil, false},
		{"a service of PRIV and OTHR", `{"kind":"session","id":"service-session"}`, []string{"PRIV", "OTHR"}, true},
		{"a service of INFRA and OTHR", `{"kind":"session","id":"service-session"}`, []string{"INFRA", "OTHR"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			role := fmt.Sprintf("post-writer-%d", index)
			item := postOf(t, database, contracts.RoleTopicPrefix+role, "role:"+role, "INFRA-1", row.author, row.projects)
			requireStatus(t, rig.claimAs(t, hiddenToken, hidden, role), http.StatusOK, "the role claim of PRIV's session")
			if allowed, err := rig.deps.delivery.recipientAllows(testwait.Context(t), hidden, item); err != nil || allowed != row.reaches {
				t.Fatalf("the holder may take the post at once = %t, %v; want %t", allowed, err, row.reaches)
			}
			kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
			if err != nil {
				t.Fatal(err)
			}
			drain(t, cfg, role, time.Now)
			if row.reaches {
				if got := receiveFrames(t, hiddenHolder, 1)[0].item.EventID; got != item.EventID {
					t.Fatalf("the holder received %s from the kept lane, want the post %s", got, item.EventID)
				}
				return
			}
			marker, _ := rig.storeEvent(t, infraEvent)
			hiddenHolder.noneBefore(t, marker)

			requireStatus(t, rig.claimAs(t, visibleToken, visible, role), http.StatusOK, "the takeover by a session that the writer sees")
			drain(t, cfg, role, time.Now)
			if got := receiveFrames(t, visibleHolder, 1)[0].item.EventID; got != item.EventID {
				t.Fatalf("the later holder received %s, want the kept post %s", got, item.EventID)
			}
			testwait.Eventually(t, "the kept lane to end the post that the later holder took", func() bool {
				cursor, err := rig.harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
				return err == nil && cursor.Cursor.Kept >= kept.sequence
			})
		})
	}

	t.Run("no later holder", func(t *testing.T) {
		const role = "post-writer-lapse"
		item := postOf(t, database, contracts.RoleTopicPrefix+role, "role:"+role, "INFRA-1", outsideFull, nil)
		requireStatus(t, rig.claimAs(t, hiddenToken, hidden, role), http.StatusOK, "the role claim of PRIV's session")
		kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
		if err != nil {
			t.Fatal(err)
		}
		var lapsed []bus.KeptCopyExpiry
		ending := cfg
		ending.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
			lapsed = append(lapsed, notice)
			return rig.harness.client.PublishKeptCopyExpiry(ctx, notice)
		}
		drain(t, ending, role, time.Now)
		if len(lapsed) != 0 {
			t.Fatalf("the post lapsed within its time: %+v", lapsed)
		}
		drain(t, ending, role, func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) })
		if len(lapsed) != 1 || lapsed[0].EventID != item.EventID || lapsed[0].Sequence != kept.sequence {
			t.Fatalf("after its time the notices are %+v, want the one of the post %s kept at %d", lapsed, item.EventID, kept.sequence)
		}
		marker, _ := rig.storeEvent(t, infraEvent)
		hiddenHolder.noneBefore(t, marker)
	})
}

func endedAgentEntry(sessionID, issue, role string) legionagents.Entry {
	entry := legionAgentEntry(sessionID, issue, role)
	project, _, _ := strings.Cut(strings.ToLower(issue), "-")
	entry.LegionProject, entry.RoleToken = project, legionclaim.RoleToken(project, issue, role)
	return entry
}

// daemonAnswersFor records entry as its role's newest agent, whose project's daemon answers. It takes the rig's
// session access and privacy answer as they are, so it follows the call that sets them.
func (p *privateRig) daemonAnswersFor(t *testing.T, entry legionagents.Entry) {
	t.Helper()
	putLegionAgent(t, p.agents, entry)
	if _, err := p.agents.PutProject(testwait.Context(t), entry.LegionProject, legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project %s answers: %v", entry.LegionProject, err)
	}
	p.deps.handoff = &legionHandoff{client: p.deps.client, registry: p.deps.registry, sessions: p.deps.sessions, agents: p.deps.legionAgents,
		sessionAccess: p.deps.sessionAccess, privacy: p.deps.privacy, logger: p.harness.config.logger, clock: heldToTheGiveUp(t)}
	p.deps.delivery.handoff = p.deps.handoff
}

func (p *privateRig) durableConfig(t *testing.T) listenerDeliveryHandlerConfig {
	t.Helper()
	cfg := p.harness.config
	cfg.sessionAccess, cfg.privacy, cfg.handoff = p.deps.sessionAccess, p.deps.privacy, p.deps.handoff
	cfg.clock, cfg.handoffGiveUpClock = heldToTheGiveUp(t), heldToTheGiveUp(t)
	return wireTestRoleForwarder(t, cfg)
}

func (p *privateRig) requireHandoffs(t *testing.T, entry legionagents.Entry, want uint64, after string) contracts.Envelope {
	t.Helper()
	count, data := handoffsOf(t, p.harness.client, entry.LegionProject, entry.SessionID)
	if count != want {
		t.Fatalf("after %s the stream holds %d hand-offs for %s, want %d; the last: %s", after, count, entry.SessionID, want, data)
	}
	var item contracts.Envelope
	if count > 0 {
		if err := json.Unmarshal(decodeHandoff(t, data).Envelope, &item); err != nil {
			t.Fatalf("decode the envelope of the hand-off %s: %v", data, err)
		}
	}
	return item
}

func (p *privateRig) asDispatch(t *testing.T, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	useDispatchPrincipal(p.deps, rigDispatchPrincipal)
	request := postJSON(path, payloadJSON(t, body))
	recorder := httptest.NewRecorder()
	p.mux.ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
	return recorder
}

func relayedPost(t *testing.T, item contracts.Envelope) (listenerwire.MessageBody, listenerwire.DispatchPost) {
	t.Helper()
	post, ok := bus.ParseDispatchPostEventID(item.SourceEventID)
	if !ok {
		t.Fatalf("the envelope names no post: %q", item.SourceEventID)
	}
	payload := `{"event":` + item.Payload + `,"delivery":{"attempt":1,"mode":"btw"}}`
	return listenerwire.MessageBody{Source: "dispatch", Message: item.PayloadSummary, Payload: &payload,
		IdempotencyKey: model.MessageIdempotencyKey(post.ID, "btw")}, post
}

func (p *privateRig) publishPost(t *testing.T, item contracts.Envelope) *httptest.ResponseRecorder {
	t.Helper()
	body, post := relayedPost(t, item)
	return p.asDispatch(t, "/v1/messages/publish", listenerwire.PublishRequest{MessageBody: body, Topic: item.Topic, DispatchPost: &post})
}

func (p *privateRig) sendPost(t *testing.T, item contracts.Envelope, target, role string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := relayedPost(t, item)
	request := listenerwire.SendRequest{MessageBody: body, TargetSession: target, Role: role}
	if role != "" {
		request.KeepFor = "30m"
	}
	return p.asDispatch(t, "/v1/messages/send", request)
}

func TestAnEndedAgentAnswersOnlyWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	const agent = privOwner
	rig := newPrivateRig(t)
	database := seedPostWriters(t, agent)
	var asked atomic.Int32
	serveListenerAccess(t, rig.url, database, func(ctx context.Context, q dispatchstore.Queryer, actor model.Actor, item contracts.Envelope) (bool, error) {
		asked.Add(1)
		return withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope(ctx, q, actor, item)
	})
	useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
	entry := endedAgentEntry(agent, "PRIV-7", "architect")
	rig.daemonAnswersFor(t, entry)
	token := listenerCredentialToken(t, rig, agent, "member@example.com", "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, token, agent), http.StatusOK, "the registration of PRIV's agent")
	requireStatus(t, rig.claimAs(t, token, agent, privRole), http.StatusOK, "the role claim of PRIV's agent")
	awaitReceivingReports(t, rig)
	stopSession(t, rig.mux, agent, "")
	if held, err := resolveRoleHolderFromLeaders(testwait.Context(t), rig.deps, privRole); err != nil || held.State != roles.Lapsed || held.Holder != agent {
		t.Fatalf("the ended agent's role resolves to %+v (%v), want its claim lapsed: an answer that names the holder would show nothing below", held, err)
	}

	own := contracts.LegacyAgentSubject(agent)
	var handed uint64
	for _, row := range []struct {
		name, topic, target          string
		deliver                      func(*testing.T, contracts.Envelope) *httptest.ResponseRecorder
		reason, wakeKind, wakeTarget string
	}{
		{"a post to its role", contracts.RoleTopicPrefix + privRole, "role:" + privRole, func(t *testing.T, item contracts.Envelope) *httptest.ResponseRecorder {
			return rig.publishPost(t, item)
		}, string(roles.Unclaimed), wakeKindRole, privRole},
		{"a post to it as its role's holder", own, "role:" + privRole, func(t *testing.T, item contracts.Envelope) *httptest.ResponseRecorder {
			return rig.sendPost(t, item, agent, privRole)
		}, "", wakeKindRole, privRole},
		{"a message to it", own, "session:" + agent, func(t *testing.T, item contracts.Envelope) *httptest.ResponseRecorder {
			return rig.sendPost(t, item, agent, "")
		}, "", wakeKindAgent, agent},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stranger, member struct {
				Recipient  string `json:"recipient"`
				Holder     string `json:"holder"`
				Kept       bool   `json:"kept"`
				KeptReason string `json:"kept_reason"`
			}
			strangers := []string{outsideFull, memberOfOthr, limitedInfra}
			for _, author := range strangers {
				refused := row.deliver(t, postOf(t, database, row.topic, row.target, "INFRA-1", author, nil))
				rig.requireHandoffs(t, entry, handed, "a stranger's post")
				if err := json.Unmarshal(refused.Body.Bytes(), &stranger); err != nil || stranger.Holder != "" ||
					stranger.Kept != (row.wakeKind == wakeKindRole) || stranger.KeptReason != row.reason {
					t.Errorf("the post of %s is answered %d %s (%v), want what a role that nobody holds, or a session that is away, answers",
						author, refused.Code, refused.Body.String(), err)
				}
				awaitWake(t, rig.wakes, row.wakeKind, row.wakeTarget)
			}

			answered := row.deliver(t, postOf(t, database, row.topic, row.target, "INFRA-1", memberOfPriv, nil))
			requireStatus(t, answered, http.StatusOK, "a member's post")
			handed++
			rig.requireHandoffs(t, entry, handed, "a member's post")
			if err := json.Unmarshal(answered.Body.Bytes(), &member); err != nil || member.Recipient != agent || member.Kept {
				t.Errorf("a member's post is answered %s (%v), want it handed to %s", answered.Body.String(), err, agent)
			}
			if got := asked.Swap(0); int(got) != len(strangers)+1 {
				t.Errorf("Dispatch was asked %d times about %d posts, want one judgement for each", got, len(strangers)+1)
			}
		})
	}

	run := startEnvelopeDeliveryThrough(t, rig.harness, jetStreamDeliveryHandler(rig.durableConfig(t)), agent,
		postOf(t, database, own, "session:"+agent, "INFRA-1", outsideFull, nil))
	awaitDurableState(t, rig.harness.client, run.consumer, 0, run.seq)
	rig.requireHandoffs(t, entry, handed, "a stranger's message on its own subject")
	for name, asker := range map[string]string{"an answer to its question": agent, "an answer to a question that it follows": "ses_that_asked"} {
		for _, author := range []string{"outsider@example.com", "elsewhere@example.com", "outside@example.com", "member@example.com"} {
			t.Run(name+" by "+author, func(t *testing.T) {
				var question string
				if err := database.Pool.QueryRow(t.Context(), `
					with ask as (insert into asks (issue_key, author, question) values ('INFRA-1', jsonb_build_object('kind', 'session', 'id', $1::text), 'Is it done?') returning id),
						follower as (insert into ask_followers (ask_id, session_id) select id, $2 from ask)
					select id::text from ask`, asker, agent).Scan(&question); err != nil {
					t.Fatal(err)
				}
				answer := listenerStoredEventBy(t, database, model.Actor{Kind: "user", ID: author}, "INFRA-1", "ask.answered", map[string]any{
					"id": question, "issue_key": "INFRA-1", "question": "Is it done?", "state": "answered",
					"author": model.Actor{Kind: "session", ID: asker}, "answer": map[string]any{"user": author, "selected": []string{"Yes"}},
				})
				answer.Topic = own
				awaitDurableState(t, rig.harness.client, run.consumer, 0, publishItem(t, rig, own, answer))
				handed++
				if got := rig.requireHandoffs(t, entry, handed, name); got.EventID != answer.EventID {
					t.Errorf("the daemon was handed %+v, want the answer %s", got, answer.EventID)
				}
			})
		}
	}
}

func TestAHandOverToTheDaemonIsJudgedForItsProject(t *testing.T) {
	t.Parallel()
	const agent = "ses_infra_ended"
	entry := endedAgentEntry(agent, "INFRA-1", "implementer")
	own, target := contracts.LegacyAgentSubject(agent), "session:"+agent
	refusesItems := func(asked *atomic.Int32) func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
			if request.Item != nil {
				asked.Add(1)
			}
			return bus.DispatchSessionAccessAnswer{}, nil
		}
	}
	dispatchItem := func(key string) contracts.Envelope {
		item := listenerTestEnvelope(own, key)
		item.Source, item.Payload, item.InReplyTo = "dispatch", `{"key":"INFRA-1"}`, "the-message-it-answers"
		return item
	}

	t.Run("each item for the project of its agent", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		database := seedPostWriters(t, privOwner)
		canonicalListenerAccess(t, rig, database)
		rig.daemonAnswersFor(t, entry)

		hidden := postOf(t, database, own, target, "PRIV-1", memberOfPriv, nil)
		run := startEnvelopeDeliveryThrough(t, rig.harness, jetStreamDeliveryHandler(rig.durableConfig(t)), agent, hidden)
		awaitDurableState(t, rig.harness.client, run.consumer, 0, run.seq)
		rig.requireHandoffs(t, entry, 0, "a message on an issue of PRIV")
		awaitWake(t, rig.wakes, wakeKindAgent, agent)

		visible := postOf(t, database, own, target, "INFRA-1", outsideFull, nil)
		awaitDurableState(t, rig.harness.client, run.consumer, 0, publishItem(t, rig, own, visible))
		if got := rig.requireHandoffs(t, entry, 1, "a message on an issue of its own project"); got.EventID != visible.EventID {
			t.Errorf("the daemon was handed %+v, want the message %s", got, visible.EventID)
		}

		event := listenerStoredEvent(t, database, "INFRA-1", "issue.updated", referencesBoth())
		event.Topic = own
		awaitDurableState(t, rig.harness.client, run.consumer, 0, publishItem(t, rig, own, event))
		got := rig.requireHandoffs(t, entry, 2, "an event that also cites an issue of PRIV")
		if payload := []byte(got.Payload); got.EventID != event.EventID || bytes.Contains(payload, []byte("PRIV-1")) || !bytes.Contains(payload, []byte("INFRA-1")) {
			t.Errorf("the daemon was handed %+v, want the event %s without its reference to PRIV-1", got, event.EventID)
		}
	})

	t.Run("the daemon gets the item as the verdict leaves it", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		answer := bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{"actor":{"kind":"system","id":"dispatch"}}`, PayloadSummary: "projected", OmitInReplyTo: true}
		listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
			return answer, nil
		})
		rig.daemonAnswersFor(t, entry)
		item := dispatchItem(contracts.RoleForwardDedupePrefix + contracts.AgentSendDedupeKey(hiddenAgent, "a-comment"))
		item.SourceSession, item.Payload = hiddenAgent, `{"actor":{"kind":"session","id":"`+hiddenAgent+`"}}`
		item.MentionDedupeKeys = map[string]string{hiddenAgent: contracts.AgentSendDedupeKey(hiddenAgent, "a-comment")}
		run := startEnvelopeDeliveryThrough(t, rig.harness, jetStreamDeliveryHandler(rig.durableConfig(t)), agent, item)
		awaitDurableState(t, rig.harness.client, run.consumer, 0, run.seq)
		want := item
		want.Payload, want.PayloadSummary, want.InReplyTo = answer.Payload, answer.PayloadSummary, ""
		want.SourceSession, want.MentionDedupeKeys = "", nil
		got := rig.requireHandoffs(t, entry, 1, "the item")
		if want.DedupeKey = got.DedupeKey; got.DedupeKey == "" || strings.Contains(got.DedupeKey, hiddenAgent) || payloadJSON(t, got) != payloadJSON(t, want) {
			t.Errorf("the daemon was handed %+v, want %+v under a key that names no other session", got, want)
		}
	})

	t.Run("with Dispatch away it comes again and arrives once Dispatch answers", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		database := seedPostWriters(t, privOwner)
		useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
		rig.daemonAnswersFor(t, entry)
		acks := watchAcks(t, rig.url)
		run := startEnvelopeDeliveryThrough(t, rig.harness, jetStreamDeliveryHandler(rig.durableConfig(t)), agent,
			postOf(t, database, own, target, "INFRA-1", outsideFull, nil))
		first := acks.answer(t, run.consumer, run.seq, 1)
		if !first.waited(durableRetryDelay) {
			t.Fatalf("the durable answered %s, want the message given back for %s", first, durableRetryDelay)
		}
		direct := postOf(t, database, own, target, "INFRA-1", outsideFull, nil)
		routed := postOf(t, database, contracts.RoleTopicPrefix+entry.RoleToken, "role:"+entry.RoleToken, "INFRA-1", outsideFull, nil)
		for asked, answer := range map[string]*httptest.ResponseRecorder{
			"a message to the agent": rig.sendPost(t, direct, agent, ""),
			"a post to its role":     rig.publishPost(t, routed),
		} {
			requireStatus(t, answer, http.StatusServiceUnavailable, asked)
			if got := answer.Header().Get("Retry-After"); got != "1" {
				t.Errorf("%s: Retry-After is %q, want 1", asked, got)
			}
		}
		rig.requireHandoffs(t, entry, 0, "three deliveries with no Dispatch")
		assertNothingKept(t, rig.harness.client, entry.RoleToken)
		if got := storedWakeCount(t, rig.harness.client); got != 0 {
			t.Errorf("the stream holds %d wake reports, want none while the tries last", got)
		}

		serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
		acks.redeliverNow(t, first)
		if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
			t.Fatalf("the durable answered %s, want the message acknowledged once its daemon has it", second)
		}
		rig.requireHandoffs(t, entry, 1, "the redelivery")
		requireStatus(t, rig.sendPost(t, direct, agent, ""), http.StatusOK, "the same message to the agent")
		requireStatus(t, rig.publishPost(t, routed), http.StatusOK, "the same post to its role")
		rig.requireHandoffs(t, entry, 3, "both sends made again")
	})

	t.Run("with Dispatch away its last try wakes the agent alone", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		useListenerAccess(t, rig, bus.PrivacyAnswerRestricted)
		rig.daemonAnswersFor(t, entry)
		acks := watchAcks(t, rig.url)
		handler := jetStreamDeliveryHandler(rig.durableConfig(t))
		run := startEnvelopeDeliveryThrough(t, rig.harness, func(msg *natsgo.Msg) {
			if meta, err := msg.Metadata(); err == nil && meta.NumDelivered < consumerMaxDeliver {
				_ = msg.Nak()
				return
			}
			handler(msg)
		}, agent, dispatchItem("last-try"))
		if last := acks.answer(t, run.consumer, run.seq, consumerMaxDeliver); !last.acknowledged() {
			t.Fatalf("the durable answered %s, want the last try acknowledged", last)
		}
		awaitWake(t, rig.wakes, wakeKindAgent, agent)
		rig.requireHandoffs(t, entry, 0, "the last try")
	})

	t.Run("with the privacy answer unknown a send is tried again", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		var asked atomic.Int32
		listenerAccessService(t, rig, refusesItems(&asked))
		answer := listenerPrivacyAnswer(t, rig.harness.client, bus.PrivacyAnswerRestricted)
		attachPrivacyAnswer(rig, answer)
		losePrivacyAnswer(t, answer)
		rig.daemonAnswersFor(t, entry)
		requireStatus(t, rig.asDispatch(t, "/v1/messages/send", listenerwire.SendRequest{
			MessageBody: listenerwire.MessageBody{Source: "dispatch", Message: "Is it done?"}, TargetSession: agent,
		}), http.StatusServiceUnavailable, "a message to the agent")
		rig.requireHandoffs(t, entry, 0, "the send")
		if got := asked.Load(); got != 0 {
			t.Errorf("Dispatch was asked %d times, want never while the answer is unknown", got)
		}
	})

	t.Run("with everything public Dispatch is asked nothing", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		var asked atomic.Int32
		listenerAccessService(t, rig, refusesItems(&asked))
		rigPrivacyAnswer(t, rig, bus.PrivacyAnswerOpen)
		rig.daemonAnswersFor(t, entry)
		item := dispatchItem("all-public")
		run := startEnvelopeDeliveryThrough(t, rig.harness, jetStreamDeliveryHandler(rig.durableConfig(t)), agent, item)
		awaitDurableState(t, rig.harness.client, run.consumer, 0, run.seq)
		if got := rig.requireHandoffs(t, entry, 1, "the public item"); payloadJSON(t, got) != payloadJSON(t, item) {
			t.Errorf("the daemon was handed %+v, want the item whole: %+v", got, item)
		}
		if got := asked.Load(); got != 0 {
			t.Errorf("Dispatch was asked about a public item %d times, want never", got)
		}
	})
}

func TestAPostToAHiddenSessionNeitherReachesNorWakesIt(t *testing.T) {
	t.Parallel()
	const live, ended = "ses_hidden_live", "ses_hidden_ended"
	rig := newPrivateRig(t)
	// Dispatch allows every item here, so the subject alone keeps a post away.
	listenerAccessService(t, rig, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
	})
	agent := endedAgentEntry("ses_hidden_agent", "PRIV-7", "architect")
	rig.daemonAnswersFor(t, agent)
	receiver := startSessionStandIn(t, rig.url, live, answerDone)
	token := listenerCredentialToken(t, rig, live, "alice", "PRIV")
	requireStatus(t, rig.subscribe(t, token, live), http.StatusOK, "the registration of the live session")

	cfg := rig.durableConfig(t)
	conn := rig.harness.client.Conn
	inbox := natsgo.NewInbox()
	subscription, err := conn.Subscribe(inbox, jetStreamDeliveryHandler(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	durable := natsgo.ConsumerConfig{Durable: "listener-hidden-post", DeliverSubject: inbox}
	applyListenerConsumerPolicy(&durable, bus.StreamSubjects())
	if _, err := rig.harness.client.JS().AddConsumer(bus.Stream, &durable); err != nil {
		t.Fatal(err)
	}

	const comment, message = "0193f2c1-7a7d-7c4e-9c1a-5b1d2e3f4a5b", "0193f2c1-7a7d-7c4e-9c1a-5b1d2e3f4a5c"
	keys := func(session string) []string {
		return []string{model.MessageIdempotencyKey(message, "btw"), model.CommentMentionIdempotencyKey(comment, "session:"+session, "btw")}
	}
	for _, session := range []string{live, agent.SessionID, ended} {
		for _, key := range keys(session) {
			unseen := contracts.AgentSendEnvelope(session, key, contracts.Message{Source: "dispatch", Text: "withheld"})
			unseen.Topic = bus.UnseenSessionSubject
			publishItem(t, rig, unseen.Topic, unseen)
		}
	}
	control := func(session, key string) contracts.Envelope {
		item := contracts.AgentSendEnvelope(session, key+":control", contracts.Message{Source: "dispatch", Text: "a post on the session's own subject"})
		publishItem(t, rig, item.Topic, item)
		return item
	}
	var last contracts.Envelope
	for _, key := range keys(agent.SessionID) {
		last = control(agent.SessionID, key)
	}
	for _, key := range keys(ended) {
		want := agentWakeID(ended, bus.MsgIDKey(control(ended, key)))
		wake, err := rig.wakes.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("control: no wake for a post on the ended session's own subject: %v", err)
		}
		var report contracts.Envelope
		if err := json.Unmarshal(wake.Data, &report); err != nil || report.DedupeKey != want {
			t.Fatalf("the next wake is %s (%v), want the one of the control, %s", wake.Data, err, want)
		}
	}
	if got := rig.requireHandoffs(t, agent, uint64(len(keys(agent.SessionID))), "a control for each post"); got.EventID != last.EventID {
		t.Errorf("the daemon was handed %s last, want the control %s", got.EventID, last.EventID)
	}
	sweepOnce(testwait.Context(t), cfg)
	requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, live)
	receiver.noneBefore(t, control(live, message))
}
