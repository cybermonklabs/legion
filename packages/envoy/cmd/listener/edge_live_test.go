//go:build natslive

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	edgeLiveMachine      = "example-edge-a"
	edgeLiveSession      = "ses_edge_a"
	edgeLiveOtherSession = "ses_edge_b"
	edgeLiveRole         = "PRIV.legion-priv-reviewer"
)

var edgeServerViolation = regexp.MustCompile(`(Publish|Subscription) Violation - .*?Subject "([^"]*)"`)

var edgeServerAddress = regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:\d+)`)

func edgeLiveGrant(t *testing.T) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.Edge(edgeLiveMachine)
	if err != nil {
		t.Fatalf("the edge's grant: %v", err)
	}
	return grant
}

type edgeLiveHub struct {
	server   *cmdtest.Process
	uri      string
	seeds    map[string]string
	dispatch *bus.Client
}

func startEdgeLiveHub(t *testing.T, grants map[string]natsgrant.Permissions, dispatch string, buckets []string) edgeLiveHub {
	t.Helper()
	hub := edgeLiveHub{seeds: map[string]string{}}
	var static []testnats.StaticUser
	for _, name := range slices.Sorted(maps.Keys(grants)) {
		seed, public := testnats.User(t)
		hub.seeds[name] = seed
		grant := grants[name]
		static = append(static, testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe})
	}
	binary := os.Getenv("TESTNATS_SERVER_2_15_4")
	if binary == "" {
		t.Fatal("TESTNATS_SERVER_2_15_4 must name the pinned nats-server")
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(config, []byte(testnats.GrantedUsersConfig(static...)), 0o600); err != nil {
		t.Fatalf("write the hub's NATS config: %v", err)
	}
	cmd := exec.Command(binary, "-c", config, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", dir)
	hub.server = cmdtest.Start(t, "the pinned NATS server", cmd)
	hub.server.WaitForOutput(t, "Server is ready")
	log := hub.server.Output.String()
	address := edgeServerAddress.FindStringSubmatch(log)
	if address == nil {
		t.Fatalf("the NATS server reported no loopback client address:\n%s", log)
	}
	hub.uri = "nats://" + address[1]
	conn, err := natsgo.Connect(hub.uri, natsgo.Timeout(time.Second))
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, natsgo.ErrAuthorization) {
		t.Fatalf("the NATS server must refuse a client without credentials: %v", err)
	}
	dispatchSeed := hub.seeds[dispatch]
	client, err := bus.ConnectOwningStream([]string{hub.uri}, append([]bus.ConnectOption{bus.WithName(dispatch), bus.WithEnvironment(testnats.SeedOnly(dispatchSeed))}, eventPublisherBounds(t)...)...)
	if err != nil {
		t.Fatalf("Dispatch's user creates the stream: %v", err)
	}
	t.Cleanup(client.Close)
	hub.dispatch = client
	for _, bucket := range buckets {
		if _, err := client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("Dispatch's user makes the %s bucket: %v", bucket, err)
		}
	}
	return hub
}

func (h edgeLiveHub) violations(t *testing.T) [][]string {
	t.Helper()
	var found [][]string
	for _, match := range edgeServerViolation.FindAllStringSubmatch(h.server.Output.String(), -1) {
		found = append(found, match[1:])
	}
	return found
}

type edgeLiveRig struct {
	edgeLiveHub
	identity   *httptest.Server
	token      string
	otherToken string
	binary     string
}

func newEdgeLiveRig(t *testing.T, edge natsgrant.Permissions) *edgeLiveRig {
	t.Helper()
	return newEdgeLiveRigWithBuckets(t, edge, bus.ListenerBuckets())
}

func newEdgeLiveRigWithBuckets(t *testing.T, edge natsgrant.Permissions, buckets []string) *edgeLiveRig {
	t.Helper()
	rig := &edgeLiveRig{binary: cmdtest.Build(t, "envoy-listener")}
	rig.edgeLiveHub = startEdgeLiveHub(t, map[string]natsgrant.Permissions{
		"edge":             edge,
		"example-dispatch": natsgrant.Dispatch("example-dispatch"),
		"shared":           natsgrant.ListenerHost("example-shared"),
		"observer":         {Publish: []string{natsgo.InboxPrefix + ">", natsgrant.EdgeInboxPrefix(edgeLiveMachine) + ".>", bus.RelayReplyPrefix + ">"}, Subscribe: []string{bus.DeliverSubjectPrefix + "*", bus.DeliverSubjectPrefix + "*.*"}},
	}, "example-dispatch", buckets)

	rig.token, rig.otherToken = testAgentToken(), testAgentToken()
	rig.identity = serveEdgeIdentity(t, map[string]edgeTokenAnswer{
		rig.token:      {Kind: "agent", Owner: "person@example.com", TokenID: "token-" + edgeLiveSession, Projects: []string{edgeProject}},
		rig.otherToken: {Kind: "agent", Owner: "person@example.com", TokenID: "token-" + edgeLiveOtherSession, Projects: []string{edgeProject}},
	})
	return rig
}

func (r *edgeLiveRig) startEdge(t *testing.T) *listenerProcess {
	t.Helper()
	return startEdgeListenerProcess(t, r.binary, r.uri, edgeLiveMachine, r.identity.URL, bus.NkeySeedEnvVar+"="+r.seeds["edge"])
}

func (r *edgeLiveRig) startShared(t *testing.T) *listenerProcess {
	t.Helper()
	return startListenerProcessAsIs(t, r.binary, r.uri, "example-shared", bus.NkeySeedEnvVar+"="+r.seeds["shared"])
}

func (r *edgeLiveRig) connect(t *testing.T, name string) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, r.uri, r.seeds[name])
	if err != nil {
		t.Fatalf("connect as the %s user: %v", name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (r *edgeLiveRig) call(t *testing.T, edge *listenerProcess, method, path, body string) (int, string) {
	t.Helper()
	return r.callAs(t, edge, r.token, method, path, body)
}

func (r *edgeLiveRig) callAs(t *testing.T, edge *listenerProcess, token, method, path, body string) (int, string) {
	t.Helper()
	return edgeProcessCall(t, edge, token, method, path, body)
}

func (r *edgeLiveRig) mustCall(t *testing.T, edge *listenerProcess, method, path, body string) string {
	t.Helper()
	return r.mustCallAs(t, edge, r.token, method, path, body)
}

func (r *edgeLiveRig) mustCallAs(t *testing.T, edge *listenerProcess, token, method, path, body string) string {
	t.Helper()
	status, answer := r.callAs(t, edge, token, method, path, body)
	if status < 200 || status > 299 {
		t.Fatalf("%s %s: %d %s\n%s", method, path, status, answer, edge.Output.String())
	}
	return answer
}

func (r *edgeLiveRig) register(t *testing.T, edge *listenerProcess) {
	t.Helper()
	r.registerAs(t, edge, edgeLiveSession, r.token)
}

func (r *edgeLiveRig) registerAs(t *testing.T, edge *listenerProcess, session, token string, topics ...string) {
	t.Helper()
	answer := r.mustCallAs(t, edge, token, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "edge-epoch", topics...))
	if !strings.Contains(answer, `"mode":"consumer"`) || !strings.Contains(answer, `"subject":"`+bus.DeliverSubject(session)+`"`) {
		t.Fatalf("session %s's registration was not answered consumer delivery on its relay subject: %s", session, answer)
	}
}

func liveEdgeSubject(t *testing.T, session string) string {
	t.Helper()
	subject, err := bus.EdgeDeliverSubject("token-"+session, session)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func (r *edgeLiveRig) requireRoleHolder(t *testing.T, edge *listenerProcess, holder string) {
	t.Helper()
	answer := r.mustCall(t, edge, http.MethodGet, "/v1/roles/"+edgeLiveRole, "")
	var read struct {
		Holder string `json:"holder"`
	}
	if err := json.Unmarshal([]byte(answer), &read); err != nil {
		t.Fatalf("decode the role lookup %s: %v", answer, err)
	}
	if read.Holder != holder {
		t.Fatalf("role %s is held by %q, want %s: %s", edgeLiveRole, read.Holder, holder, answer)
	}
}

func nextRelayFrame(t *testing.T, sub *natsgo.Subscription, within time.Duration) (contracts.Envelope, bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		msg, err := sub.NextMsg(time.Until(deadline))
		if errors.Is(err, natsgo.ErrTimeout) {
			return contracts.Envelope{}, false
		}
		if err != nil {
			t.Fatalf("read the next relay frame on %s: %v", sub.Subject, err)
		}
		if msg.Reply != "" {
			if err := msg.Respond([]byte("done")); err != nil {
				t.Fatalf("answer the frame on %s: %v", msg.Reply, err)
			}
		}
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatalf("decode the relay frame: %v", err)
		}
		return envelope, true
	}
}

// If this test fails because it is brittle, delete it.
func TestTheEdgeStartsAndServesUnderItsRenderedGrant(t *testing.T) {
	t.Parallel()
	t.Run("under its grant", func(t *testing.T) {
		rig := newEdgeLiveRig(t, edgeLiveGrant(t))
		edge := rig.startEdge(t)
		edge.waitHealthy(t)
		frames, err := rig.connect(t, "observer").SubscribeSync(liveEdgeSubject(t, edgeLiveSession))
		if err != nil {
			t.Fatalf("the observer reads the relay subject: %v", err)
		}
		const github, project = "notifications.github.acme.priv.>", "notifications.dispatch.issue.PRIV.>"
		status, answer := rig.call(t, edge, http.MethodPost, "/v1/interests/subscribe",
			consumerRegistration(edgeLiveSession, "edge-epoch", github, project))
		if status != http.StatusForbidden || !strings.Contains(answer, "github_not_served") {
			t.Fatalf("subscribe to GitHub and an allowed project topic: %d %s, want 403 github_not_served", status, answer)
		}
		rig.registerAs(t, edge, edgeLiveSession, rig.token, project)
		rig.mustCall(t, edge, http.MethodPost, "/v1/messages/send", `{"target_session":"`+edgeLiveSession+`","source_session":"`+edgeLiveSession+`","message":"example message to the edge"}`)
		envelope, ok := nextRelayFrame(t, frames, 15*time.Second)
		if !ok {
			t.Fatalf("no relay frame reached the edge session within 15s:\n%s", edge.Output.String())
		}
		if envelope.PayloadSummary != "example message to the edge" || !slices.Contains(contracts.TopicForms(contracts.LegacyAgentSubject(edgeLiveSession)), envelope.Topic) {
			t.Fatalf("the relay frame carries %q on %s, want the send on the session's agent subject", envelope.PayloadSummary, envelope.Topic)
		}

		const projectTopic = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		event := listenerTestEnvelope(projectTopic, "allowed-project-"+id.New())
		if _, err := rig.dispatch.PublishStoredAck(testwait.Context(t), projectTopic, event, event.DedupeKey); err != nil {
			t.Fatalf("store the allowed project event: %v", err)
		}
		if envelope, ok := nextRelayFrame(t, frames, 15*time.Second); !ok || envelope.EventID != event.EventID {
			t.Fatalf("allowed project event %q did not reach the edge session (got %q, %v):\n%s", event.EventID, envelope.EventID, ok, edge.Output.String())
		}

		const provoked = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		probe := rig.connect(t, "edge")
		if err := probe.Publish(provoked, nil); err != nil {
			t.Fatal(err)
		}
		_ = probe.Flush()
		deadline := time.Now().Add(listenerWaitBound(t))
		for {
			logged := rig.violations(t)
			if slices.ContainsFunc(logged, func(v []string) bool { return v[1] == provoked }) {
				for _, v := range logged {
					if v[1] != provoked {
						t.Fatalf("the server refused %s %s under the edge's grant:\n%s", v[0], v[1], edge.Output.String())
					}
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the server logged no violation naming %s in time, so its log was not read", provoked)
			}
			time.Sleep(200 * time.Millisecond)
		}
	})
	t.Run("without its inbox prefix", func(t *testing.T) {
		grant := edgeLiveGrant(t)
		prefix := natsgrant.EdgeInboxPrefix(edgeLiveMachine)
		subscribe := slices.DeleteFunc(slices.Clone(grant.Subscribe), func(entry string) bool { return entry == prefix+".>" })
		if len(subscribe) != len(grant.Subscribe)-1 {
			t.Fatalf("the edge's grant does not subscribe %s.> exactly once: %v", prefix, grant.Subscribe)
		}
		grant.Subscribe = subscribe
		rig := newEdgeLiveRig(t, grant)
		edge := rig.startEdge(t)
		edge.WaitExit(t, "its start")
		output := edge.Output.String()
		if code := edge.Cmd.ProcessState.ExitCode(); code != 1 {
			t.Fatalf("the edge listener exited %d under a grant without its inbox prefix, want 1:\n%s", code, output)
		}
		refusal := "connect to NATS and reconcile the " + bus.Stream + " stream: "
		var line string
		for candidate := range strings.SplitSeq(output, "\n") {
			if strings.Contains(candidate, refusal) {
				line = candidate
			}
		}
		if !strings.Contains(line, prefix) {
			t.Fatalf("the edge listener's start did not end naming %s; its refusal was %q:\n%s", prefix, line, output)
		}
		t.Logf("the start ended: %s", line)
	})
}

func edgeRoleEnvelope(topic, summary string) contracts.Envelope {
	eventID := id.New()
	return contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  eventID,
		Topic:          topic,
		DedupeKey:      "edge-role-" + eventID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: summary,
		Payload:        `{"text":"` + summary + `"}`,
		TraceID:        id.New(),
	}
}

func TestASharedListenerMakesTheSpentProofBucketAnEdgeListenerStartsAgainst(t *testing.T) {
	t.Parallel()
	buckets := slices.DeleteFunc(bus.ListenerBuckets(), func(bucket string) bool { return bucket == bus.DPoPProofBucket })
	rig := newEdgeLiveRigWithBuckets(t, edgeLiveGrant(t), buckets)
	shared := rig.startShared(t)
	shared.waitHealthy(t)
	info, err := rig.dispatch.JS().StreamInfo("KV_" + bus.DPoPProofBucket)
	if err != nil {
		t.Fatalf("the shared listener's start left no %s bucket: %v\n%s", bus.DPoPProofBucket, err, shared.Output.String())
	}
	got := fmt.Sprintf("storage %s, %d copies, %d per key, max age %s", info.Config.Storage, info.Config.Replicas, info.Config.MaxMsgsPerSubject, info.Config.MaxAge)
	want := fmt.Sprintf("storage %s, 1 copies, 1 per key, max age %s", natsgo.FileStorage, spentProofRetention)
	if got != want {
		t.Fatalf("the %s bucket the shared listener made is %s, want %s", bus.DPoPProofBucket, got, want)
	}

	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	rig.register(t, edge)
}

func TestARoleHeldAtTheEdgeIsReachedThroughASharedListener(t *testing.T) {
	t.Parallel()
	rig := newEdgeLiveRig(t, edgeLiveGrant(t))
	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	frames, err := rig.connect(t, "observer").SubscribeSync(liveEdgeSubject(t, edgeLiveSession))
	if err != nil {
		t.Fatalf("the observer reads the relay subject: %v", err)
	}
	rig.register(t, edge)
	rig.mustCall(t, edge, http.MethodPost, "/v1/roles/set", `{"session_id":"`+edgeLiveSession+`","role":"`+edgeLiveRole+`"}`)

	if err := rig.dispatch.Publish(edgeRoleEnvelope(contracts.RoleTopicPrefix+edgeLiveRole, "before a shared listener runs")); err != nil {
		t.Fatalf("publish the role message: %v", err)
	}

	shared := rig.startShared(t)
	shared.waitHealthy(t)
	shared.WaitForOutput(t, `"msg":"role lane subscribed"`)
	const summary = "through the shared listener"
	if err := rig.dispatch.Publish(edgeRoleEnvelope(contracts.RoleTopicPrefix+edgeLiveRole, summary)); err != nil {
		t.Fatalf("publish the role message: %v", err)
	}
	envelope, ok := nextRelayFrame(t, frames, 20*time.Second)
	if !ok {
		t.Fatalf("the role message %q did not reach the edge session through the shared listener within 20s:\nshared:\n%s\nedge:\n%s", summary, shared.Output.String(), edge.Output.String())
	}
	if envelope.PayloadSummary != summary || envelope.Topic != contracts.RoleTopicPrefix+edgeLiveRole {
		t.Fatalf("the edge session was relayed %q on %s, want %q on %s", envelope.PayloadSummary, envelope.Topic, summary, contracts.RoleTopicPrefix+edgeLiveRole)
	}
}

func edgeRoleClaim(session string) string {
	return `{"session_id":"` + session + `","role":"` + edgeLiveRole + `"}`
}

func TestAnEdgeSessionTakesARoleAnotherSessionHolds(t *testing.T) {
	t.Parallel()
	rig := newEdgeLiveRig(t, edgeLiveGrant(t))
	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	rig.register(t, edge)
	rig.registerAs(t, edge, edgeLiveOtherSession, rig.otherToken)
	rig.mustCallAs(t, edge, rig.otherToken, http.MethodPost, "/v1/roles/set", edgeRoleClaim(edgeLiveOtherSession))
	rig.requireRoleHolder(t, edge, edgeLiveOtherSession)

	status, answer := rig.call(t, edge, http.MethodPost, "/v1/roles/set", edgeRoleClaim(edgeLiveSession))
	if status != http.StatusOK {
		t.Fatalf("session %s's claim of role %s from %s answered %d %s, want 200:\n%s", edgeLiveSession, edgeLiveRole, edgeLiveOtherSession, status, answer, edge.Output.String())
	}
	rig.requireRoleHolder(t, edge, edgeLiveSession)
}

func TestAnEdgeSessionIsRelayedARoleMessageWhoseRoleAnotherSessionHolds(t *testing.T) {
	t.Parallel()
	rig := newEdgeLiveRig(t, edgeLiveGrant(t))
	edge := rig.startEdge(t)
	edge.waitHealthy(t)
	frames, err := rig.connect(t, "observer").SubscribeSync(liveEdgeSubject(t, edgeLiveSession))
	if err != nil {
		t.Fatalf("the observer reads the relay subject: %v", err)
	}
	rig.register(t, edge)
	rig.registerAs(t, edge, edgeLiveOtherSession, rig.otherToken)
	rig.mustCallAs(t, edge, rig.otherToken, http.MethodPost, "/v1/roles/set", edgeRoleClaim(edgeLiveOtherSession))
	rig.requireRoleHolder(t, edge, edgeLiveOtherSession)

	const summary = "forwarded while the edge session held the role"
	item := edgeRoleEnvelope(contracts.RoleTopicPrefix+edgeLiveRole, summary)
	if _, err := rig.dispatch.PublishStoredAck(testwait.Context(t), contracts.LegacyAgentSubject(edgeLiveSession), item, item.DedupeKey); err != nil {
		t.Fatalf("store the role message on session %s's subject: %v", edgeLiveSession, err)
	}
	envelope, ok := nextRelayFrame(t, frames, 20*time.Second)
	if !ok {
		t.Fatalf("the role message %q did not reach session %s within 20s:\n%s", summary, edgeLiveSession, edge.Output.String())
	}
	if envelope.PayloadSummary != summary || envelope.Topic != contracts.RoleTopicPrefix+edgeLiveRole {
		t.Fatalf("session %s was relayed %q on %s, want %q on %s", edgeLiveSession, envelope.PayloadSummary, envelope.Topic, summary, contracts.RoleTopicPrefix+edgeLiveRole)
	}
	if output := edge.Output.String(); strings.Contains(output, "gave a role message back to the server") {
		t.Fatalf("the edge listener gave the role message back to the server:\n%s", output)
	}
}
