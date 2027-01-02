//go:build testhooks

package writes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
	"github.com/cybermonklabs/legion/dispatch/internal/privateprojects"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type movedAgentRig struct {
	*dispatchListenerReplyRig
	deps    core.Deps
	private *privateprojects.Writer
}

func newMovedAgentRig(t *testing.T) *movedAgentRig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	_, natsURL := testnats.Start(t)
	stream, err := testnats.Connect(t, natsURL).JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if err := envoybustest.ProvisionPrivateProjects(stream, 1); err != nil {
		t.Fatalf("provision the list of private projects: %v", err)
	}
	rig := &movedAgentRig{}
	sends := newDispatchSendRig(t, func(input *api.DepsInput) {
		input.BrokerTokens = apitest.StubBrokerTokens(t, broker)(input.Store)
		rig.deps.Events = input.Events
	}, listenerservertest.WithBroker(broker.Server.URL), listenerservertest.WithNATSURL(natsURL))
	rig.dispatchListenerReplyRig = &dispatchListenerReplyRig{dispatchSendRig: sends, broker: broker, caller: ciphertokentest.NewCaller(t)}
	bucket, err := envoybus.ConnectPrivateProjects("private-projects", []string{natsURL}, func(string) (string, bool) { return "", false }, natscred.Credential{})
	if err != nil {
		t.Fatalf("connect the writer of the private projects: %v", err)
	}
	t.Cleanup(bucket.Close)
	rig.private = &privateprojects.Writer{Bucket: bucket, DB: sends.database.Pool, Events: rig.deps.Events, Logger: slog.New(slog.DiscardHandler), Interval: 100 * time.Millisecond}
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rig.private.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the writer of the private projects to stop", stopped)
	})
	return rig
}

func (rig *movedAgentRig) tokenFor(session string, projects ...string) string {
	name := session + "-" + strings.Join(projects, "-")
	answer := apitest.LiveNamedToken(rig.caller.JKT())
	answer.Session, answer.Person, answer.Projects, answer.ProjectsCheckedAt = session, rigHuman, projects, time.Now().UnixMilli()
	rig.broker.Says(name, answer)
	return name
}

func (rig *movedAgentRig) writes(t *testing.T, session, token, issue string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"body": "Written by " + session, "actor": map[string]string{"kind": "session", "id": session}})
	if err != nil {
		t.Fatalf("encode the comment of %s: %v", session, err)
	}
	request := httptest.NewRequest(http.MethodPost, apitest.TestServerURL+"/api/v1/issues/"+issue+"/comments", bytes.NewReader(body))
	rig.present(t, token)(request)
	request.Header.Set("Content-Type", "application/json")
	answer := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(answer, request)
	apitest.RequireTaken(t, session+" comments on "+issue, answer, http.StatusCreated)
}

func (rig *movedAgentRig) requirePost(t *testing.T, login, issue string, agent *listenerservertest.Session, text, failure string) string {
	t.Helper()
	created := rig.Request(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]string{"target": "session:" + agent.ID, "delivery": "btw", "body": text}, identity.UserHeader, login)
	apitest.RequireTaken(t, text, created, http.StatusCreated)
	id := decodeRigBody[rigMessage](t, created).ID
	rig.requireAttempt(t, id, 1, agent, text, failure)
	return id
}

func (rig *movedAgentRig) requireSentAgain(t *testing.T, login, message string, agent *listenerservertest.Session, text string) {
	t.Helper()
	apitest.RequireTaken(t, text+", sent again", rig.Request(t, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", map[string]string{"delivery": "btw"}, identity.UserHeader, login), http.StatusCreated)
	rig.requireAttempt(t, message, 2, agent, text, "")
}

func (rig *movedAgentRig) requireAttempt(t *testing.T, message string, number int, agent *listenerservertest.Session, text, failure string) {
	t.Helper()
	try := rig.awaitTry(t, fmt.Sprintf("attempt %d of %s", number, text), messageTryAt(number), settled, message)
	state, said := "sent", ""
	copies := 1
	if failure != "" {
		state, copies = "failed", 0
	}
	if try.attempt.Error != nil {
		said = *try.attempt.Error
	}
	if try.attempt.State != state || said != failure {
		t.Errorf("%s: %s, want it %s with the error %q", text, try, state, failure)
	}
	if stored, heard := rig.server.StoredForSession(t, agent.ID, text), len(agent.Heard(t, nil, text)[text]); stored != copies || heard != copies {
		t.Errorf("%s: the listener stored %d copies and the agent heard %d, want %d of both", text, stored, heard, copies)
	}
}

// TestAPostThatTheAgentsPresentLoginDoesNotGetFails: an agent once wrote on a login of MOVED, and the login that it has now names
// another project alone. A limited member of MOVED writes to it there while every project is public, and a full member writes to it
// there once MOVED is private. Each attempt fails and says why, and the listener stores no copy. Once the agent's login names MOVED
// again, each of them arrives when its writer sends it again. Controls: an agent whose login still
// names MOVED gets each of these posts, and while MOVED is public the agent that left gets a full member's post.
func TestAPostThatTheAgentsPresentLoginDoesNotGetFails(t *testing.T) {
	t.Parallel()
	rig := newMovedAgentRig(t)
	rig.issueKey(t, "An issue of the project that the agent works in now")
	apitest.RequireTaken(t, "create MOVED", rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "MOVED", "name": "Moved"}), http.StatusCreated)
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "MOVED", "title": "An issue of the project that the agent left"})
	apitest.RequireTaken(t, "create an issue of MOVED", created, http.StatusCreated)
	issue := decodeRigBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	testserver.SeedMember(t, rig.database, rig.deps, apitest.SightRestricted, "restricted", "MOVED")
	agents := map[string]*listenerservertest.Session{}
	for id, now := range map[string]string{"ses_left": "TEST", "ses_stayed": "MOVED"} {
		rig.writes(t, id, rig.tokenFor(id, "MOVED"), issue)
		agents[id] = rig.server.RegisterAs(t, rig.present(t, rig.tokenFor(id, now)), id, id, "btw")
	}
	const fromLimited, fromFull = "A limited member to the agent that left", "A full member to the agent that left, once MOVED is private"
	limited := rig.requirePost(t, apitest.SightRestricted, issue, agents["ses_left"], fromLimited, listenerwire.NoLoginForPost)
	rig.requirePost(t, apitest.SightRestricted, issue, agents["ses_stayed"], "A limited member to the agent that stayed", "")
	rig.requirePost(t, rigHuman, issue, agents["ses_left"], "A full member to the agent that left, while MOVED is public", "")
	testserver.MakeProjectPrivateFor(t, rig.database, rig.deps, "MOVED", rigHuman)
	if listed, err := rig.private.AwaitListed(testwait.Context(t), "MOVED"); err != nil {
		t.Fatalf("the listener's list of private projects holds MOVED as %s: %v", listed, err)
	}
	full := rig.requirePost(t, rigHuman, issue, agents["ses_left"], fromFull, listenerwire.NoLoginForPost)
	rig.requirePost(t, rigHuman, issue, agents["ses_stayed"], "A full member to the agent that stayed, once MOVED is private", "")
	agents["ses_left"].Close()
	returned := rig.server.RegisterAs(t, rig.present(t, rig.tokenFor("ses_left", "MOVED")), "ses_left", "ses_left", "btw")
	rig.requireSentAgain(t, apitest.SightRestricted, limited, returned, fromLimited)
	rig.requireSentAgain(t, rigHuman, full, returned, fromFull)
}
