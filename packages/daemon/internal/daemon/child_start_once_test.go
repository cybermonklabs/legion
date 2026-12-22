package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAProvenArchitectsDispatchTodoStartsTheSameChildOnceAcrossReplayAndBoot(t *testing.T) {
	// Not parallel: t.Setenv routes the real broker fixture to the test PostgreSQL server.
	t.Setenv("BROKER_TEST_DATABASE_URL", testdb.ServerDSN(t))

	t.Run("bound_child_waits_for_its_dependency", func(t *testing.T) {
		r := newChildStartOnceRig(t)
		child, blocker := r.dependentChild("Polish the telescope mirror", "Pour the pier footing")
		const generation = 7
		r.seedBound(child, generation, "Polish the telescope mirror")
		r.approveRoot()
		r.refusedStatus(child.Key, "triage", "backlog", "only a person or the project's controller")
		r.refusedStatusBy(r.unrelated, child.Key, "triage", "todo", "managing architect's proven session")
		r.noStart(child.Key)
		original := r.todo(child)
		if got := r.d.state().Issues[child.Key]; got.Generation != generation || got.Status != "todo" {
			t.Fatalf("the architect's todo left bound child %s at generation %d, status %s; want generation %d, todo", child.Key, got.Generation, got.Status, generation)
		}
		r.dependencyHeld(child.Key, blocker.Key)
		r.repeatTodo(child.Key)
		r.dependencyHeld(child.Key, blocker.Key)
		r.replay(original)
		r.dependencyHeld(child.Key, blocker.Key)
		r.setStatus(blocker.Key, "done")
		start := r.checkStartAcrossBoot(child.Key, generation, original)

		r.startedTodo(child.Key, start)
		r.formerOperationsRefused(child.Key)
		paused := r.create(asPerson, "Realign the guide rails", map[string]any{"parent": r.parent.Key})
		parked := r.setStatus(paused.Key, "backlog")
		r.applied(r.newestEvent(paused.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == parked.LastSeq }))
		r.refusedStatus(paused.Key, "backlog", "todo", "paused")
	})

	t.Run("unbound_child_waits_for_its_dependency", func(t *testing.T) {
		r := newChildStartOnceRig(t)
		child, blocker := r.dependentChild("Calibrate the seismometer", "Survey the foundation")
		if status := r.mirrored(child.Key, child.LastSeq); status != "triage" {
			t.Fatalf("unbound child %s mirrored at %s, want triage", child.Key, status)
		}
		if _, found := r.d.state().Issues[child.Key]; found {
			t.Fatalf("unbound child %s already has a Legion record", child.Key)
		}
		r.approveRoot()
		original := r.todo(child)
		r.dependencyHeld(child.Key, blocker.Key)
		r.repeatTodo(child.Key)
		r.dependencyHeld(child.Key, blocker.Key)
		r.replay(original)
		r.dependencyHeld(child.Key, blocker.Key)
		r.setStatus(blocker.Key, "done")
		r.checkStartAcrossBoot(child.Key, 1, original)
	})
}

type childStartOnceRig struct {
	*personHandoverRig
	parent    scratchIssue
	architect statusWriter
	unrelated statusWriter
	js        jetstream.JetStream
	stream    jetstream.Stream
	restart   func()
}

// statusWriter is a session that writes Dispatch statuses under its own broker identity.
type statusWriter struct {
	session string
	client  *http.Client
}

func newChildStartOnceRig(t *testing.T) *childStartOnceRig {
	t.Helper()
	broker := ciphertest.NewRig(t, ciphertest.WithAccessLifetime(time.Hour))
	project := ciphertest.ExchangeProject
	natsURL := testnats.URL(t)
	socket, port := heldSocket(t)
	stateURL := "http://127.0.0.1:" + strconv.Itoa(port)
	stateTokenFile := filepath.Join(t.TempDir(), project)
	writeToken(t, stateTokenFile, "child-start-state-"+randomSuffix(t))
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: []string{
		"DISPATCH_AGENT_SECRETS_URL=" + broker.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + tokenFile(t, broker.UIToken),
		"DISPATCH_LEGION_STATE_TOKEN_DIR=" + filepath.Dir(stateTokenFile),
		"DISPATCH_LEGION_STATE_TOKEN_URLS=" + project + "=" + stateURL,
	}})
	r := &childStartOnceRig{personHandoverRig: newProjectRigOn(t, scratch, natsURL, project, liveRepo, 2)}
	// Dispatch refuses to start with the rule naming a project it does not hold yet.
	scratch.stop()
	scratch.env = append(scratch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+project)
	scratch.start()
	r.js = workflowJetStream(t, natsURL)
	var err error
	r.stream, err = r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.EnvoyURL = childStartStateRelay(t, r.js, notify.StateTopic(strings.ToLower(project)))
	r.cfg.Port, r.cfg.DaemonURL, r.cfg.StateTokenFile = port, stateURL, stateTokenFile
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	o := fakeRuntime(r.rt, &built{})
	o.listen = heldSocketListen(socket, port)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github
	o.controllerFirstWake = time.Hour
	o.environ = tmuxBootEnviron(r.cfg.StateDir,
		cipherclient.BrokerURLVar+"="+broker.URL,
		cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+tokenFile(t, broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "daemon-"+strings.ToLower(randomSuffix(t)))),
	)
	boot := func() { r.d = startDaemonLogging(t, r.cfg, o, quietLogger()) }
	r.restart = func() {
		r.d.stop()
		boot()
	}

	dispatchCallAs(t, r.baseURL, http.MethodPut, "/api/v1/projects/"+project+"/proven-sessions", map[string]any{}, nil, asPerson)
	r.parent = r.create(asSession, "Design the observatory enclosure", map[string]any{"labels": []string{"legion"}})
	boot()
	dispatchCallAs(t, r.baseURL, http.MethodPut, "/api/v2/projects/"+project+"/legion/daemon", map[string]string{"state_url": stateURL}, nil, asPerson)
	grant := r.admit(r.parent.Key)
	r.architect.session = r.architects[r.parent.Key].session
	r.registerGate(r.parent.Key, r.parent.PrimaryArtifactID, grant)
	r.ready(r.parent.Key)
	r.awaitArchitectPublished()
	r.architect.client = childStartArchitectClient(t, broker, r.architect.session)
	r.unrelated.session = "ses-unrelated-" + strings.ToLower(randomSuffix(t))
	r.unrelated.client = childStartArchitectClient(t, broker, r.unrelated.session)
	return r
}

func childStartArchitectClient(t *testing.T, broker *ciphertest.Rig, session string) *http.Client {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pod := "architect-" + strings.ToLower(randomSuffix(t))
	registrar := &cipher.Client{URL: broker.URL, TokenFile: tokenFile(t, broker.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour))}
	podToken := broker.MintAccountPodToken(t, ciphertest.ExchangeRolesAccount, pod, time.Hour)
	if _, err := registrar.RegisterPodSession(t.Context(), pod, podToken, session, keyThumbprint(t, key), 1); err != nil {
		t.Fatalf("register the architect's broker session: %v", err)
	}
	identity, err := cipherclient.MachineIdentity(getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: tokenFile(t, broker.MintSubjectToken(t, ciphertest.ExchangeRolesAccount, pod)),
	}))
	if err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: identity, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: cipherclient.NewTokenTransport(client, http.DefaultTransport)}
}

// Dispatch reads the real daemon's initial state and consumes its later state messages. Only
// the listener's HTTP-to-JetStream hop is replaced; the relay decides no issue or wait state.
func childStartStateRelay(t *testing.T, js jetstream.JetStream, topic string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			http.NotFound(w, req)
			return
		}
		var publish listenerwire.PublishRequest
		if err := json.NewDecoder(req.Body).Decode(&publish); err != nil || publish.Payload == nil {
			http.Error(w, "expected a publish with a payload", http.StatusBadRequest)
			return
		}
		if publish.Topic != topic {
			http.NotFound(w, req)
			return
		}
		if err := putEnvelopeOn(js, topic, "agent", publish.DedupeKey, *publish.Payload); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (r *childStartOnceRig) seedBound(child scratchIssue, generation uint64, title string) {
	r.t.Helper()
	// The direct seed must publish the phase because the subsequent Todo does not change it.
	records := record.NewStore()
	records.PublishState(r.d.state().Daemon.StateRun, nil)
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, records, record.Issue{
			Key: child.Key, Title: title, Tree: r.parent.Key, Parent: child.Parent, Project: r.cfg.Project,
			Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", OwnState: record.IssueAdmitted, Generation: generation,
			Status: "triage", DispatchStatus: "triage", LastDispatchSeq: child.LastSeq,
		})
	}); err != nil {
		r.t.Fatalf("seed the bound triage child: %v", err)
	}
	if got := r.d.state().Issues[child.Key]; got.Tree != r.parent.Key || got.Generation != generation || got.Status != "triage" {
		r.t.Fatalf("bound child before todo = %+v, want triage in %s generation %d", got, r.parent.Key, generation)
	}
}

func (r *childStartOnceRig) dependentChild(title, blockerTitle string) (child, blocker scratchIssue) {
	r.t.Helper()
	blocker = r.create(asPerson, blockerTitle, nil)
	child = r.create(asPerson, title, map[string]any{"parent": r.parent.Key, "blocked_by": []string{blocker.Key}})
	return child, blocker
}

func (r *childStartOnceRig) approveRoot() {
	r.t.Helper()
	r.approve(r.parent.PrimaryArtifactID)
	settled(r.t, r.d, "observe the root's approval", func(s api.State) bool {
		gate := s.Issues[r.parent.Key].DesignGate
		return gate != nil && gate.ApprovedVersion != nil
	})
}

func (r *childStartOnceRig) awaitArchitectPublished() {
	r.t.Helper()
	testwait.Eventually(r.t, "Dispatch to read the managing architect's published role", func() bool {
		var roles struct {
			Holders []struct{ Role, Session string }
		}
		dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v2/issues/"+r.parent.Key+"/role-holder-session-set", nil, &roles, asPerson)
		for _, holder := range roles.Holders {
			if holder.Role == "architect" && holder.Session == r.architect.session {
				return true
			}
		}
		return false
	})
}

func (r *childStartOnceRig) todo(child scratchIssue) *jetstream.RawStreamMsg {
	t := r.t
	t.Helper()
	if child.Status != "triage" || child.Parent == nil || *child.Parent != r.parent.Key {
		t.Fatalf("created child = %+v, want triage under %s", child, r.parent.Key)
	}
	before, err := r.stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	status, answer := r.patchStatus(r.architect, child.Key, "todo")
	var updated scratchIssue
	if status != http.StatusOK || json.Unmarshal(answer, &updated) != nil || updated.Key != child.Key || updated.Status != "todo" || updated.LastSeq <= child.LastSeq {
		t.Fatalf("architect's todo for %s = HTTP %d %s; want a committed todo", child.Key, status, answer)
	}
	event := r.newestEvent(child.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == updated.LastSeq })
	subject := "notifications.dispatch.issue." + child.Key + ".issue.updated"
	next := before.State.LastSeq + 1
	var envelope struct {
		EventID string `json:"event_id"`
		Payload string `json:"payload"`
	}
	message := testwait.Until(t, "the architect's committed event on "+subject, func() (*jetstream.RawStreamMsg, bool) {
		msg, err := r.stream.GetMsg(t.Context(), next, jetstream.WithGetMsgSubject(subject))
		if err != nil {
			return nil, false
		}
		next = msg.Sequence + 1
		return msg, json.Unmarshal(msg.Data, &envelope) == nil && envelope.EventID == event.factID()
	})
	var payload struct {
		Actor struct {
			scratchActor
			Proven bool `json:"proven"`
		} `json:"actor"`
		Issue struct {
			Status       string `json:"status"`
			StatusRights bool   `json:"status_rights"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Actor.scratchActor != (scratchActor{Kind: "session", ID: r.architect.session}) || !payload.Actor.Proven || payload.Issue.Status != "todo" || !payload.Issue.StatusRights {
		t.Fatalf("Dispatch did not publish the proven architect's authorized todo: %s", envelope.Payload)
	}
	r.applied(event)
	return message
}

func (r *childStartOnceRig) patchStatus(by statusWriter, key, status string) (int, []byte) {
	t := r.t
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"status": status,
		"actor":  scratchActor{Kind: "session", ID: by.session},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPatch, r.baseURL+"/api/v2/issues/"+key, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := by.client.Do(request)
	if err != nil {
		t.Fatalf("session %s requests %s for %s: %v", by.session, status, key, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, answer
}

func (r *childStartOnceRig) refusedStatus(key, current, requested, reason string) {
	r.t.Helper()
	r.refusedStatusBy(r.architect, key, current, requested, reason)
}

func (r *childStartOnceRig) refusedStatusBy(by statusWriter, key, current, requested, reason string) {
	t := r.t
	t.Helper()
	before := r.issue(key)
	if before.Status != current {
		t.Fatalf("%s is %s before session %s requests %s, want %s", key, before.Status, by.session, requested, current)
	}
	status, answer := r.patchStatus(by, key, requested)
	var refusal struct{ Code, Error string }
	if status != http.StatusForbidden || json.Unmarshal(answer, &refusal) != nil ||
		refusal.Code != "STATUS_WRITE_NOT_PERMITTED" || !strings.Contains(refusal.Error, reason) {
		t.Fatalf("session %s's %s to %s on %s = HTTP %d %s; want STATUS_WRITE_NOT_PERMITTED naming %q", by.session, current, requested, key, status, answer, reason)
	}
	if got := r.issue(key); got.Status != current {
		t.Fatalf("Dispatch changed %s to %s after refusing %s, want %s", key, got.Status, requested, current)
	}
	for _, event := range r.issueEvents(key) {
		if event.Seq > before.LastSeq && event.Type == "issue.updated" && event.Actor == (scratchActor{Kind: "session", ID: by.session}) {
			t.Fatalf("refused %s wrote Dispatch event %s on %s", requested, event.factID(), key)
		}
	}
	t.Logf("Dispatch refused session %s's %s to %s on %s: %s", by.session, current, requested, key, refusal.Error)
}

// startedTodo is the managing architect's todo on key, a child started as start, which Dispatch
// refuses as already started. A missing refusal is an error that lets the step go on: where
// Dispatch took the write, the daemon applies its event, and the child keeps its one start, its
// generation and its phase, since the workflow core keeps the run of a started child the
// architect signals again (coreworkflow.ChildTodoOf).
func (r *childStartOnceRig) startedTodo(key string, start childStartEntry) {
	t := r.t
	t.Helper()
	if got := r.issue(key).Status; got != "in_progress" {
		t.Fatalf("%s is %s before the architect's todo on it, want in_progress", key, got)
	}
	at := r.d.state().Issues[key].Phase
	status, answer := r.patchStatus(r.architect, key, "todo")
	var refusal struct{ Code, Error string }
	if status == http.StatusForbidden && json.Unmarshal(answer, &refusal) == nil && refusal.Code == "STATUS_WRITE_NOT_PERMITTED" &&
		strings.Contains(refusal.Error, "already started") {
		if got := r.issue(key).Status; got != "in_progress" {
			t.Fatalf("Dispatch changed %s to %s after refusing the architect's todo, want in_progress", key, got)
		}
		return
	}
	t.Errorf("the architect's todo on started child %s = HTTP %d %s; want STATUS_WRITE_NOT_PERMITTED naming %q", key, status, answer, "already started")
	var updated scratchIssue
	if status != http.StatusOK || json.Unmarshal(answer, &updated) != nil || updated.Status != "todo" {
		return
	}
	r.applied(r.newestEvent(key, "issue.updated", func(e scratchEvent) bool { return e.Seq == updated.LastSeq }))
	r.sameStart(start)
	if got := r.d.state().Issues[key].Phase; got != at {
		t.Fatalf("the architect's todo on started child %s moved it from %s to %s, want its run kept", key, at, got)
	}
}

// formerOperationsRefused calls the routes release_children and park_child called, as a plugin of
// the release before sends them, and holds the started child to its one start.
func (r *childStartOnceRig) formerOperationsRefused(key string) {
	t := r.t
	t.Helper()
	starts, status := r.startCount(key), r.issue(key).Status
	for _, call := range []struct {
		path string
		body any
	}{
		{"/legion/v1/waves/release", map[string]any{"grantId": "grant-of-the-release-before", "issues": []string{key}}},
		{"/legion/v1/children/park", map[string]any{"grantId": "grant-of-the-release-before", "issue": key}},
	} {
		code, answer := r.d.request(http.MethodPost, call.path, call.body, false)
		var refusal struct{ Code, Error string }
		if code != http.StatusGone || json.Unmarshal(answer, &refusal) != nil || refusal.Code != "ROUTE_REMOVED" {
			t.Fatalf("POST %s for %s = HTTP %d %s; want 410 ROUTE_REMOVED", call.path, key, code, answer)
		}
	}
	if got := r.startCount(key); got != starts {
		t.Fatalf("the former operations made %d more step starts of %s", got-starts, key)
	}
	if got := r.issue(key).Status; got != status {
		t.Fatalf("the former operations moved %s from %s to %s in Dispatch", key, status, got)
	}
}

// repeatTodo writes the managing architect's todo again on key, a todo child. Dispatch keeps the
// child as it stands; an event the write did commit reaches the daemon before the caller reads the
// hold again, so the hold the caller reads is the daemon's answer to the repeat either way.
func (r *childStartOnceRig) repeatTodo(key string) {
	t := r.t
	t.Helper()
	before := r.issue(key)
	if before.Status != "todo" {
		t.Fatalf("%s is %s before the architect's repeated todo, want todo", key, before.Status)
	}
	status, answer := r.patchStatus(r.architect, key, "todo")
	var repeated scratchIssue
	if status != http.StatusOK || json.Unmarshal(answer, &repeated) != nil || repeated.Key != key || repeated.Status != "todo" {
		t.Fatalf("the architect's repeated todo on %s = HTTP %d %s; want todo", key, status, answer)
	}
	if repeated.LastSeq > before.LastSeq {
		r.applied(r.newestEvent(key, "issue.updated", func(e scratchEvent) bool { return e.Seq == repeated.LastSeq }))
	}
	t.Logf("the architect's repeated todo on %s: Dispatch answered seq %d, was %d", key, repeated.LastSeq, before.LastSeq)
}

// replay publishes the stored envelope of the architect's todo again under a new stream message, as
// a redelivery: it proves the sequence fence alone. The consumer applies only the event Dispatch
// stores, read back by the envelope's event id, at the sequence the record has applied, and no todo
// of the architect's comes at a newer sequence, since Dispatch refuses it on a started child
// (startedTodo).
func (r *childStartOnceRig) replay(original *jetstream.RawStreamMsg) {
	r.t.Helper()
	// Do not reuse the broker's Nats-Msg-Id: JetStream would suppress the publish before the daemon saw it.
	ack, err := r.js.Publish(r.t.Context(), original.Subject, original.Data)
	if err != nil || ack.Duplicate || ack.Sequence <= original.Sequence {
		r.t.Fatalf("publish the exact stored Dispatch envelope again: %v, %v", ack, err)
	}
	testwait.Eventually(r.t, fmt.Sprintf("the daemon to acknowledge replayed stream sequence %d", ack.Sequence), func() bool {
		consumer, err := r.stream.Consumer(r.t.Context(), "legion-go-"+r.cfg.Project+"-dispatch")
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= ack.Sequence
	})
}

// dependencyHeld waits for key, a todo child at admitted, to stand held on blocker alone: the held
// list gives it the word of a Dispatch link naming blocker, admission.blocked names blocker, and
// Dispatch shows the wait as a dependency. A slot stays free and the child stands in no waiting
// line, so the hold is its dependency's and not capacity's.
func (r *childStartOnceRig) dependencyHeld(key, blocker string) {
	r.t.Helper()
	settled(r.t, r.d, "show the admitted child "+key+" held on its dependency "+blocker+" before its first step", func(s api.State) bool {
		issue := s.Issues[key]
		if (issue.Key != "" && issue.Phase != phase.Admitted) || issue.Slot != nil {
			r.t.Fatalf("%s started before its dependency %s was done: phase %s, slot %+v", key, blocker, issue.Phase, issue.Slot)
		}
		blocked, _ := blockedOn(s, key)
		return issue.Phase == phase.Admitted && len(s.Admission.Active) < s.Admission.Cap && !slices.Contains(s.Admission.Waiting, key) &&
			slices.Equal(blocked, []string{blocker}) && slices.ContainsFunc(s.Admission.Held, func(held api.HeldIssue) bool {
			return held.Issue == key && held.Reason == record.HeldDispatchBlocker && slices.Equal(held.HeldBy, []string{blocker})
		})
	})
	r.dispatchWait(key, "todo", phase.Admitted, "dependency")
	r.noStart(key)
}

func (r *childStartOnceRig) dispatchWait(key, status string, at phase.Phase, reason string) {
	r.t.Helper()
	type view struct {
		Status    string `json:"status"`
		StartWait string `json:"start_wait"`
		Legion    struct {
			Configured bool                    `json:"configured"`
			Read       *struct{ OK bool }      `json:"read"`
			State      *struct{ Phase string } `json:"state"`
		} `json:"legion"`
	}
	testwait.Until(r.t, fmt.Sprintf("Dispatch %s to report status %s, phase %s, start_wait %q", key, status, at, reason), func() (view, bool) {
		var got view
		dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v2/issues/"+key+"?include=legion", nil, &got, asPerson)
		return got, got.Legion.Configured && got.Legion.Read != nil && got.Legion.Read.OK &&
			got.Legion.State != nil && got.Legion.State.Phase == string(at) && got.Status == status && got.StartWait == reason
	})
}

type childStartEntry struct {
	issue, tree, task string
	generation        uint64
	claim             claim.Token
	entry, given      int64
}

func childEntryOf(issue api.Issue) childStartEntry {
	start := childStartEntry{issue: issue.Key, tree: issue.Tree, generation: issue.Generation}
	if len(issue.Tasks) == 1 {
		task := issue.Tasks[0]
		start.task, start.claim, start.entry, start.given = task.ID, task.Claim, task.PhaseEntry, task.GivenEntry
	}
	return start
}

func (r *childStartOnceRig) checkStartAcrossBoot(key string, generation uint64, original *jetstream.RawStreamMsg) childStartEntry {
	t := r.t
	t.Helper()
	token := r.roleToken(key, claim.RolePlanner)
	testwait.Eventually(t, "the child's planner to launch", func() bool { return r.launches(string(token)) != 0 })
	launch := lastLaunch(t, r.rt, token)
	session, secret := registerLaunch(t, r.d, launch)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = HTTP %d %s", token, status, body)
	}
	state, _ := settled(t, r.d, "assign the child's first task to its planner", func(s api.State) bool {
		started := childEntryOf(s.Issues[key])
		return s.Issues[key].Phase == phase.Planning && started.claim == token && started.entry > 0 && started.given == started.entry
	})
	want := childEntryOf(state.Issues[key])
	if want.generation != generation || want.task == "" || want.tree != r.parent.Key || want.issue != key {
		t.Fatalf("first child start = %+v, want %s of %s at generation %d with one task", want, key, r.parent.Key, generation)
	}
	r.dispatchWait(key, "in_progress", phase.Planning, "")
	task := r.storedTask(token)
	if task.ID == "" || task.Generation != int64(generation) {
		t.Fatalf("the planner's assignment = %+v, want a pending delivery at generation %d", task, generation)
	}
	r.sameStart(want)
	r.restart()
	testwait.Eventually(t, "the second boot to apply its boot fact", func() bool {
		var boots int
		err := r.pool.QueryRow(t.Context(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
			"boot:"+r.cfg.Project+":%").Scan(&boots)
		return err == nil && boots == 2
	})
	r.replay(original)
	r.sameStart(want)
	if got := r.storedTask(token); got.ID != task.ID || got.Generation != task.Generation {
		t.Fatalf("pending delivery after replay and boot = %+v, want %q at generation %d", got, task.ID, task.Generation)
	}
	t.Logf("%s generation %d, task %s, planner %s: reread assignment %d after restart and acknowledged replay; one start", key, generation, want.task, want.claim, want.entry)
	return want
}

func (r *childStartOnceRig) sameStart(want childStartEntry) {
	t := r.t
	t.Helper()
	state := r.d.state()
	parent := state.Issues[r.parent.Key]
	if parent.Key != want.tree || parent.Tree != want.tree || !slices.Contains(state.Admission.Active, want.issue) {
		t.Fatalf("project state: parent %s in tree %s, active issues %v; want %s and its slotted child %s", parent.Key, parent.Tree, state.Admission.Active, want.tree, want.issue)
	}
	var boardParent struct {
		Key      string
		Children []struct{ Key string }
	}
	dispatchCallAs(t, r.baseURL, http.MethodGet, "/api/v2/issues/"+want.tree+"?include=children", nil, &boardParent, asPerson)
	if boardParent.Key != want.tree || !slices.ContainsFunc(boardParent.Children, func(child struct{ Key string }) bool { return child.Key == want.issue }) {
		t.Fatalf("Dispatch parent read = %+v, want %s to include the child %s", boardParent, want.tree, want.issue)
	}
	if got := childEntryOf(state.Issues[want.issue]); got != want {
		t.Fatalf("child's start in the parent's tree = %+v, want %+v", got, want)
	}
	status, body := r.d.request(http.MethodGet, "/legion/v1/issues/"+want.issue+"/record", nil, true)
	var issue api.Issue
	if status != http.StatusOK || json.Unmarshal(body, &issue) != nil || childEntryOf(issue) != want {
		t.Fatalf("child issue record = HTTP %d %s; want start %+v", status, body, want)
	}
	if n := r.startCount(want.issue); n != 1 {
		t.Fatalf("durable step starts for %s across all generations = %d, want one", want.issue, n)
	}
	if n := r.launches(string(want.claim)); n != 1 {
		t.Fatalf("runtime launches of %s = %d, want one including restart", want.claim, n)
	}
}

func (r *childStartOnceRig) noStart(key string) {
	r.t.Helper()
	if starts, workers, architects := r.startCount(key), r.launches(string(r.roleToken(key, claim.RolePlanner))), r.launches(string(r.architectToken(key))); starts != 0 || workers != 0 || architects != 0 {
		r.t.Fatalf("held child %s already has %d step starts, %d planner launches and %d architect launches", key, starts, workers, architects)
	}
}

func (r *childStartOnceRig) startCount(key string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from step_starts where issue = $1`, key).Scan(&count); err != nil {
		r.t.Fatalf("count committed step starts for %s: %v", key, err)
	}
	return count
}
