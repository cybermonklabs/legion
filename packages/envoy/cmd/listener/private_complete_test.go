package main

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	cipherconfig "github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

func TestTheListenerReadsOnlyACompleteBucket(t *testing.T) {
	t.Parallel()
	t.Run("missingBucketIsUnknown", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerBucketGrant})
		r.startView(t)
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "the bucket is missing")
		requireUnknownSnapshotActions(t, r, "PRIV")
	})
	t.Run("coldWatchDuringPausedRecreationIsUnknown", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bearers: true})
		db := listenerSnapshotDatabase(t, true)
		reconcileListenerSnapshot(t, r, db, nil)
		if err := r.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		once := sync.Once{}
		done := make(chan error, 1)
		go func() {
			done <- listenerSnapshotReconcile(t.Context(), r, db, func(string, []byte) error { once.Do(func() { close(entered); <-release }); return nil })
		}()
		testwait.Receive(t, "Dispatch's first key write after recreation", entered)
		r.startView(t)
		for _, project := range []string{"PRIV", "OTHER", "PUB"} {
			requireViewAnswer(t, r.view, project, projectUnknown, "a cold watch of the paused recreation")
		}
		for _, project := range []string{"PRIV", "OTHER"} {
			requireUnknownSnapshotActions(t, r, project)
		}
		unblock()
		if err := testwait.Receive(t, "Dispatch's recreating reconcile", done); err != nil {
			t.Fatal(err)
		}
		awaitListenerSnapshot(t, r)
		requireViewAnswer(t, r.view, "PRIV", projectPrivate, "the completed recreation")
		requireViewAnswer(t, r.view, "OTHER", projectPrivate, "the completed recreation")
	})
	t.Run("reconnectedWatchDuringAFailedKeyWriteIsUnknown", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant})
		db := listenerSnapshotDatabase(t, true)
		reconcileListenerSnapshot(t, r, db, nil)
		r.startView(t)
		awaitListenerSnapshot(t, r)
		if err := r.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
			t.Fatal(err)
		}
		reconnects := r.harness.client.Connection().Stats().Reconnects
		r.restartHub(t, listenerPrivateGrant)
		testwait.Eventually(t, "the listener to reconnect after losing the hub", func() bool {
			return r.harness.client.Connected() && r.harness.client.Connection().Stats().Reconnects > reconnects
		})
		err := listenerSnapshotReconcile(t.Context(), r, db, func(key string, _ []byte) error {
			if key == "OTHER" {
				return bus.ErrPublishDenied
			}
			return nil
		})
		if err == nil {
			t.Fatal("the failed project write succeeded")
		}
		testwait.Eventually(t, "the reconnected copy to read the partial generation", func() bool { return r.view.project("PRIV").state == projectPrivate })
		requireViewAnswer(t, r.view, "OTHER", projectUnknown, "a failed key write in the new generation")
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "an incomplete reconnected snapshot")
		requireUnknownSnapshotActions(t, r, "OTHER")
		reconcileListenerSnapshot(t, r, db, nil)
		awaitListenerSnapshot(t, r)
		requireViewAnswer(t, r.view, "OTHER", projectPrivate, "the next complete reconcile")
	})
	t.Run("completeBucketAnswersAbsentProjectsPublic", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant})
		db := listenerSnapshotDatabase(t, true)
		reconcileListenerSnapshot(t, r, db, nil)
		r.startView(t)
		awaitListenerSnapshot(t, r)
		for _, project := range []string{"PRIV", "OTHER"} {
			requireViewAnswer(t, r.view, project, projectPrivate, "a complete snapshot with present keys")
		}
	})
	t.Run("completeBucketKeepsFollowingWritesWithNoAgeBound", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant})
		db := listenerSnapshotDatabase(t, false)
		reconcileListenerSnapshot(t, r, db, nil)
		r.startView(t)
		awaitListenerSnapshot(t, r)
		r.clock.advance(365 * 24 * time.Hour)
		r.awaitCurrent(t)
		requireViewAnswer(t, r.view, "PUB", projectPublic, "an old marker on a confirmed watch")
		rev := r.putValue(t, r.projectValue("LATER", nil, nil))
		r.awaitApplied(t, rev)
		requireViewAnswer(t, r.view, "LATER", projectPrivate, "a later key write without another reconcile")
		requireViewAnswer(t, r.view, "PUB", projectPublic, "the same watched generation")
	})
	t.Run("seedClientSettlesAsBefore", func(t *testing.T) {
		hub := startMovedAloneHub(t, movedAloneBySeed)
		r := newPrivateRig(t, privateRigOptions{hub: hub})
		before := r.harness.client.Connection().Stats().OutMsgs
		r.startView(t)
		requireViewAnswer(t, r.view, "PUB", projectPublic, "the seed client's all-public contract")
		if r.view.limitation("person@example.com", nil).state != limitNone || r.harness.client.Connection().Stats().OutMsgs != before {
			t.Fatal("seed settling changed limitation or sent a bucket request")
		}
		seed, ok := hub.environment(bus.NkeySeedEnvVar)
		if !ok {
			t.Fatal("the seed rig has no seed")
		}
		privateHub := startSnapshotModeHub(t, "listener")
		if conn, err := testnats.ConnectSeed(t, privateHub.url, seed); err == nil {
			conn.Close()
			t.Fatal("the token-only hub admitted the all-public hub's seed")
		}
	})
	t.Run("tokenListenerRefusedIsUnknown", func(t *testing.T) {
		for _, mode := range []struct {
			name  string
			mode  privateProjectsMode
			kinds []string
		}{
			{"session", privateProjectsSessionMode, []string{"listener", "dispatch"}},
			{"webhook", privateProjectsWebhookMode, []string{"webhook-listener"}},
		} {
			t.Run(mode.name, func(t *testing.T) {
				r := newPrivateRig(t, privateRigOptions{grant: listenerStaticGrant, mode: mode.mode})
				r.startView(t)
				requireViewAnswer(t, r.view, "PUB", projectUnknown, "the connection's bucket grant is refused")
				const missing = "private projects: the token listener's grant lacks the bucket"
				count := func() int { return strings.Count(r.harness.logs.String(), missing) }
				testwait.Eventually(t, "one missing-grant ERROR", func() bool { return count() == 1 })
				for range 3 {
					r.view.open()
					r.view.tick()
				}
				if count() != 1 {
					t.Fatalf("one connection logged %d missing-grant errors", count())
				}
				logs := r.harness.logs.String()
				if strings.Contains(logs, "so no project is closing or private") {
					t.Fatalf("a refused grant claimed everything public:\n%s", logs)
				}
				for _, line := range strings.Split(logs, "\n") {
					if !strings.Contains(line, missing) {
						continue
					}
					var record struct {
						Level      string   `json:"level"`
						Mode       string   `json:"configured_mode"`
						Credential string   `json:"credential_kind"`
						Kinds      []string `json:"expected_broker_kinds"`
					}
					if err := json.Unmarshal([]byte(line), &record); err != nil {
						t.Fatal(err)
					}
					if record.Level != "ERROR" || record.Mode != mode.name || record.Credential != "token" || !slices.Equal(record.Kinds, mode.kinds) {
						t.Fatalf("missing-grant diagnostic = %s", line)
					}
				}
				r.restartHub(t, listenerStaticGrant)
				testwait.Eventually(t, "one missing-grant ERROR for the next connection", func() bool { return count() == 2 })
				requireViewAnswer(t, r.view, "PUB", projectUnknown, "a refused reconnect")
			})
		}
	})
	t.Run("dispatchListenerReadsOnlyACompleteBucket", func(t *testing.T) {
		requireSnapshotModeGrant(t, "DispatchAnswer")
		hub := startSnapshotModeHub(t, "dispatch")
		r := newPrivateRig(t, privateRigOptions{hub: hub})
		r.startView(t)
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "Dispatch's listener with no bucket")
		r.createBucket(t)
		testwait.Eventually(t, "Dispatch's listener to watch the incomplete bucket", func() bool { return r.viewState() == privateProjectsWatched })
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "Dispatch's listener with no marker")
		reconcileListenerSnapshot(t, r, listenerSnapshotDatabase(t, false), nil)
		awaitListenerSnapshot(t, r)
	})
	t.Run("webhookSlackEventWaitsForACompleteBucket", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, mode: privateProjectsWebhookMode, bucket: true, incomplete: true})
		r.startView(t)
		before := r.lastSeq(t)
		answer, _ := r.slackEvent(t, "C0PUB", "incomplete")
		requireStatus(t, answer, http.StatusServiceUnavailable, "Slack before completeness")
		if answerCode(answer) != privateProjectsUnconfirmedCode || len(r.storedSince(t, before)) != 0 {
			t.Fatal("an incomplete Slack event was stored or got the wrong refusal")
		}
		reconcileListenerSnapshot(t, r, listenerSnapshotDatabase(t, false), nil)
		awaitListenerSnapshot(t, r)
		before = r.lastSeq(t)
		answer, key := r.slackEvent(t, "C0PUB", "complete")
		requireStatus(t, answer, http.StatusOK, "Slack after completeness")
		stored := r.awaitStored(t, before, "the public Slack event", func(message privateRigStored) bool { return message.item.DedupeKey == key })
		if stored.subject != "notifications.slack.T0RIG.C0PUB.message" {
			t.Errorf("Slack was stored on %s", stored.subject)
		}
	})
	t.Run("absentLimitedMembersInAnIncompleteBucketIsUnknown", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerBucketGrant, bucket: true, incomplete: true})
		r.startView(t)
		if limitation := r.view.limitation("reader@example.com", nil); limitation.state != limitUnknown {
			t.Errorf("absent limited-members in an incomplete bucket = %v, want unknown", limitation.state)
		}
		requireUnknownPersonRequest(t, r)
	})
	t.Run("absentLimitedMembersInACompleteBucketIsNobody", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerBucketGrant, bucket: true, incomplete: true})
		r.startView(t)
		requireUnknownPersonRequest(t, r)
		reconcileListenerSnapshot(t, r, listenerSnapshotDatabase(t, false), nil)
		awaitListenerSnapshot(t, r)
		if r.view.limitation("reader@example.com", nil).state != limitNone {
			t.Fatal("a complete bucket without limited-members does not mean nobody limited")
		}
		token := r.token("ses_complete_reader", "reader@example.com", "PUB")
		requireStatus(t, r.call(t, http.MethodGet, token, "/v1/sessions", ""), http.StatusOK, "an unlimited person after completeness")
	})
	t.Run("presentLimitedMembersDecidesInAnIncompleteBucket", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, incomplete: true})
		r.putValue(t, r.projectValue("PRIV", nil, []string{"limited@example.com"}))
		r.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{"limited@example.com": {"PRIV"}}))
		r.startView(t)
		limited := r.view.limitation("limited@example.com", []string{"PRIV"})
		if limited.state != limitLimited || !slices.Equal(limited.projects, []string{"PRIV"}) {
			t.Fatalf("present limited row = %+v", limited)
		}
		if r.view.limitation("full@example.com", nil).state != limitNone {
			t.Fatal("present value did not decide an unlimited person")
		}
		for _, person := range []string{"limited@example.com", "full@example.com"} {
			token := r.token("ses_"+strings.Split(person, "@")[0], person, "PRIV")
			requireStatus(t, r.call(t, http.MethodGet, token, "/v1/sessions", ""), http.StatusOK, "a person decided by a valid present value")
		}
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "the bucket remains incomplete")
	})
	t.Run("oldGenerationAndInvalidMarkersNeverCompleteTheWatch", func(t *testing.T) {
		r := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant})
		db := listenerSnapshotDatabase(t, false)
		reconcileListenerSnapshot(t, r, db, nil)
		old, err := r.bucket(t).Get(privatebucket.ReconciledKey)
		if err != nil {
			t.Fatal(err)
		}
		r.startView(t)
		awaitListenerSnapshot(t, r)
		if err := r.adminJS.DeleteKeyValue(privatebucket.Bucket); err != nil {
			t.Fatal(err)
		}
		r.createBucket(t)
		rev := r.forgeValue(t, privatebucket.ReconciledKey, old.Value())
		testwait.Eventually(t, "the recreated watch to apply the old-generation marker", func() bool {
			r.view.mu.Lock()
			defer r.view.mu.Unlock()
			held, ok := r.view.values.Get(privatebucket.ReconciledKey)
			marker, valid := held.value.(privatebucket.Reconciled)
			return ok && valid && !r.view.created.IsZero() && !marker.Generation.Equal(r.view.created) && r.view.applied >= rev
		})
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "an old marker that landed in a recreated stream")
		reconcileListenerSnapshot(t, r, db, nil)
		awaitListenerSnapshot(t, r)
		r.awaitApplied(t, r.forgeValue(t, privatebucket.ReconciledKey, []byte(`{}`)))
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "the latest marker is malformed")
		r.awaitApplied(t, r.markComplete(t))
		requireViewAnswer(t, r.view, "PUB", projectPublic, "a valid current marker restores completeness")
		r.awaitApplied(t, r.deleteKey(t, privatebucket.ReconciledKey))
		requireViewAnswer(t, r.view, "PUB", projectUnknown, "the marker was deleted")
	})
}

func requireUnknownPersonRequest(t *testing.T, r *privateRig) {
	t.Helper()
	token := r.token("ses_incomplete_reader", "reader@example.com", "PUB")
	answer := r.call(t, http.MethodGet, token, "/v1/sessions", "")
	requireStatus(t, answer, http.StatusServiceUnavailable, "a person whose limitation is unknown")
	if answerCode(answer) != privateProjectsUnconfirmedCode || answer.Header().Get("Retry-After") == "" {
		t.Errorf("not retryable private_projects_unconfirmed: %s, %v", answer.Body.String(), answer.Header())
	}
}

func requireUnknownSnapshotActions(t *testing.T, r *privateRig, project string) {
	t.Helper()
	s := newTextSession("ses_snapshot_"+strings.ToLower(project), project, "snapshot-"+project)
	token := r.token(s.id, "", project)
	requireStatus(t, r.call(t, http.MethodPost, token, "/v1/interests/subscribe", s.registration(t)), http.StatusOK, "a service session's registration")
	before := r.lastSeq(t)
	for _, answer := range []*httpResponseSnapshot{
		{"send", r.post(t, token, "/v1/messages/send", sendFields(s.id, s.id, "unknown project", project))},
		{"claim", r.post(t, token, "/v1/roles/set", map[string]any{"session_id": s.id, "role": s.role()})},
	} {
		requireStatus(t, answer.response, http.StatusServiceUnavailable, answer.name+" while the project is unknown")
		if answerCode(answer.response) != privateProjectsUnconfirmedCode {
			t.Errorf("%s got %s", answer.name, answer.response.Body.String())
		}
	}
	if len(r.storedSince(t, before)) != 0 {
		t.Fatal("an unknown send or claim stored a message")
	}
	var body string
	if r.cluster.issuer != nil {
		body = r.callBearer(t, http.MethodGet, privateRigSharedToken, "/v1/registry/"+s.id, "").Body.String()
	} else {
		body = r.callOpen(t, http.MethodGet, "/v1/registry/"+s.id, "").Body.String()
	}
	for _, sentinel := range s.sentinels() {
		if strings.Contains(body, sentinel) {
			t.Errorf("unknown project's text escaped: %s", body)
		}
	}
	if !strings.Contains(body, s.id) {
		t.Errorf("unknown project's text read lost its identifier: %s", body)
	}
}

type httpResponseSnapshot struct {
	name     string
	response *httptest.ResponseRecorder
}

func listenerSnapshotDatabase(t *testing.T, closed bool) *dispatchstore.Store {
	t.Helper()
	db := storetest.Open(t)
	sql := `insert into people(email,member_kind) values ('owner@example.com','full'); insert into projects(key,name,default_assignee) values ('PUB','Public','owner@example.com')`
	if closed {
		sql += `; insert into projects(key,name,default_assignee,visibility) values ('PRIV','Private','owner@example.com','private'),('OTHER','Closing','owner@example.com','public'); update projects set closing_since = now() where key = 'OTHER'`
	}
	if _, err := db.Pool.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
	return db
}
func reconcileListenerSnapshot(t *testing.T, r *privateRig, db *dispatchstore.Store, beforePut func(string, []byte) error) {
	t.Helper()
	if err := listenerSnapshotReconcile(t.Context(), r, db, beforePut); err != nil {
		t.Fatal(err)
	}
}
func listenerSnapshotReconcile(ctx context.Context, r *privateRig, db *dispatchstore.Store, beforePut func(string, []byte) error) error {
	client := privatebucket.NewClient(&listenerSnapshotClient{conn: r.admin, js: &listenerSnapshotJS{JetStreamContext: r.adminJS, beforePut: beforePut}})
	return access.ReconcilePrivateBucket(ctx, access.NewBucket(func(context.Context) (access.BusClient, error) { return client, nil }, 1, db.Pool))
}
func awaitListenerSnapshot(t *testing.T, r *privateRig) {
	t.Helper()
	testwait.Eventually(t, "the listener to read a complete current-generation snapshot", func() bool { return r.view.project("PUB").public() })
}

type listenerSnapshotClient struct {
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
}

func (c *listenerSnapshotClient) JS() natsgo.JetStreamContext { return c.js }
func (c *listenerSnapshotClient) Connection() *natsgo.Conn    { return c.conn }
func (c *listenerSnapshotClient) Connected() bool             { return c.conn.IsConnected() }
func (*listenerSnapshotClient) ConnectsBySeed() bool          { return false }

type listenerSnapshotJS struct {
	natsgo.JetStreamContext
	beforePut func(string, []byte) error
}

func (js *listenerSnapshotJS) KeyValue(bucket string) (natsgo.KeyValue, error) {
	kv, err := js.JetStreamContext.KeyValue(bucket)
	if err != nil {
		return nil, err
	}
	return listenerSnapshotKV{KeyValue: kv, beforePut: js.beforePut}, nil
}

type listenerSnapshotKV struct {
	natsgo.KeyValue
	beforePut func(string, []byte) error
}

func (kv listenerSnapshotKV) Put(key string, data []byte) (uint64, error) {
	if kv.beforePut != nil {
		if err := kv.beforePut(key, data); err != nil {
			return 0, err
		}
	}
	return kv.KeyValue.Put(key, data)
}

// The dependency skip tests the real source capability, not an observed permission failure.
// Once the answer exists, a wrong grant fails the live callout test instead of skipping it.
func requireSnapshotModeGrant(t *testing.T, name string) {
	t.Helper()
	packages, err := parser.ParseDir(token.NewFileSet(), "../../natsgrant", func(info os.FileInfo) bool { return !strings.HasSuffix(info.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range packages {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
					return
				}
			}
		}
	}
	t.Skipf("#6234 is not integrated: missing natsgrant.%s service grant for the private-projects bucket", name)
}

func startSnapshotModeHub(t *testing.T, kind string) *movedAloneHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	dir := t.TempDir()
	write := func(name, value string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	services, err := cipherconfig.ParseNATSServices(kind + "/" + privateRigMachine + "/*=" + movedAloneAccount)
	if err != nil {
		t.Fatal(err)
	}
	issued := time.Now()
	raw := movedAloneToken(issued)
	service, err := natscallout.Start(t.Context(), natscallout.Settings{URLs: []string{url}, SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed), XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: services}, natscallout.Deps{
		ServiceToken: func(_ context.Context, presented string) (identity.Caller, error) {
			if presented != raw {
				return identity.Caller{}, errors.New("not this service token")
			}
			return identity.Caller{Account: identity.Account{Kind: services[0].Account.Kind, Address: movedAloneAccount}, IssuedAt: issued, Expiry: issued.Add(movedAloneTokenLife)}, nil
		}, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	path := write("listener.token", raw)
	return &movedAloneHub{server: server, url: url, adminSeed: adminSeed, environment: func(name string) (string, bool) {
		if name == bus.ServiceTokenFileEnvVar {
			return path, true
		}
		return "", false
	}}
}

func TestEveryListenerModeRunsAsOnMainWhenAllIsPublic(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct{ name, kind, answer string }{
		{"sessionListener", "listener", "ListenerAnswer"},
		{"dispatchListener", "dispatch", "DispatchAnswer"},
		{"webhookListener", "webhook-listener", "WebhookListenerAnswer"},
		{"seededListener", "", ""},
	} {
		t.Run(mode.name, func(t *testing.T) {
			var hub *movedAloneHub
			if mode.answer != "" {
				requireSnapshotModeGrant(t, mode.answer)
				hub = startSnapshotModeHub(t, mode.kind)
			} else {
				hub = startMovedAloneHub(t, movedAloneBySeed)
			}
			r := newPrivateRig(t, privateRigOptions{hub: hub, bearers: true, knownSessions: true})
			if mode.kind == "webhook-listener" {
				r.view.mode = privateProjectsWebhookMode
			}
			reconcileListenerSnapshot(t, r, listenerSnapshotDatabase(t, false), nil)
			r.startView(t)
			awaitListenerSnapshot(t, r)
			s := newTextSession("ses_mode_public", "PUB", "mode-public")
			credential := r.token(s.id, "reader@example.com", "PUB")
			if mode.kind == "dispatch" {
				requireDispatchListenerAsOnMain(t, r, s, credential)
				return
			}
			requireStatus(t, r.call(t, http.MethodPost, credential, "/v1/interests/subscribe", s.registration(t)), http.StatusOK, "all-public registration")
			r.claim(t, credential, s.id, s.role(), "")
			before := r.lastSeq(t)
			send := r.post(t, credential, "/v1/messages/send", sendFields(s.id, s.id, "all-public send", "PUB"))
			requireStatus(t, send, http.StatusOK, "all-public send")
			requireStoredOnce(t, r, before, "all-public send", eventOf(t, send), "notifications.agent."+s.id)
			before = r.lastSeq(t)
			publish := r.post(t, credential, "/v1/messages/publish", publishFields(s.id, "notifications.legion.pub.PUB-1", "all-public publish"))
			requireStatus(t, publish, http.StatusOK, "all-public publish")
			requireStoredOnce(t, r, before, "all-public publish", eventOf(t, publish), "notifications.legion.pub.PUB-1")
			body := r.callBearer(t, http.MethodGet, privateRigSharedToken, "/v1/registry/"+s.id, "")
			requireStatus(t, body, http.StatusOK, "all-public text")
			for _, sentinel := range s.sentinels() {
				if !strings.Contains(body.Body.String(), sentinel) {
					t.Errorf("all-public read lost %s: %s", sentinel, body.Body.String())
				}
			}
			if mode.kind == "webhook-listener" {
				answer, _ := r.slackEvent(t, "C0PUB", "all-public Slack")
				requireStatus(t, answer, http.StatusOK, "all-public Slack")
				requireSnapshotGitHubEvent(t, r)
			}
		})
	}
}

// requireDispatchListenerAsOnMain asserts what the listener beside envoy-dispatch does on main for
// s, a session of a public project acting under credential. Dispatch's NATS user holds no
// session-consumer call (natsgrant.Dispatch), so that listener gives no session a consumer and
// registers none: a registration that asks for consumer delivery is refused 503 no_grant, and one
// that asks for none 409 not_requested, before any grant is weighed (sessionDelivery.consumerFor),
// each writing nothing of s. With s never registered, its claim is 404 (roleSetHandler), and a send
// to it is 404 with an agent wake reported and nothing stored on its agent subject (sendHandler),
// while a topic publish names no registration and is stored as on every other listener. The
// unscoped read of s's registry entry is 404, holding none of its text.
func requireDispatchListenerAsOnMain(t *testing.T, r *privateRig, s textSession, credential string) {
	t.Helper()
	subscribeRefusalOf(t, r.call(t, http.MethodPost, credential, "/v1/interests/subscribe", s.registration(t))).
		requireRefused(t, http.StatusServiceUnavailable, "no_grant")
	requireNeverRegistered(t, r, s, "a registration asking for consumer delivery")
	subscribeRefusalOf(t, r.call(t, http.MethodPost, credential, "/v1/interests/subscribe", registrationWithoutDelivery(t, s))).
		requireRefused(t, http.StatusConflict, "not_requested")
	requireNeverRegistered(t, r, s, "a registration asking for no consumer delivery")
	requireStatus(t, r.post(t, credential, "/v1/roles/set", map[string]any{"session_id": s.id, "role": s.role()}),
		http.StatusNotFound, "the claim of a session the listener never registered")
	before := r.lastSeq(t)
	send := r.post(t, credential, "/v1/messages/send", sendFields(s.id, s.id, "all-public send", "PUB"))
	requireStatus(t, send, http.StatusNotFound, "a send to a session the listener never registered")
	requireWakeStoredOnce(t, r, before, "the agent wake of the send", `"kind":"agent_message","session":"`+s.id+`"`, bus.LegionWakeTopic)
	for _, message := range r.storedSince(t, before) {
		if message.subject == "notifications.agent."+s.id {
			t.Errorf("the send to a session the listener never registered stored event %s on its agent subject", message.item.EventID)
		}
	}
	before = r.lastSeq(t)
	publish := r.post(t, credential, "/v1/messages/publish", publishFields(s.id, "notifications.legion.pub.PUB-1", "all-public publish"))
	requireStatus(t, publish, http.StatusOK, "all-public publish")
	requireStoredOnce(t, r, before, "all-public publish", eventOf(t, publish), "notifications.legion.pub.PUB-1")
	requireNeverRegistered(t, r, s, "its claim, a send to it and its publish")
}

// subscribeRefusalOf is the registration refusal answer carries, read as
// sessionConsumerRig.refusedSubscribe reads one off the bare routes.
func subscribeRefusalOf(t *testing.T, answer *httptest.ResponseRecorder) subscribeRefusal {
	t.Helper()
	refusal := subscribeRefusal{raw: answer.Body.String(), status: answer.Code}
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the registration's answer %d %s: %v", answer.Code, refusal.raw, err)
	}
	return refusal
}

// registrationWithoutDelivery is s's registration with no delivery field, from a client that names
// no plugin: a registration that asks for no session consumer.
func registrationWithoutDelivery(t *testing.T, s textSession) string {
	t.Helper()
	var body listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(s.registration(t)), &body); err != nil {
		t.Fatalf("decode the registration of %s: %v", s.id, err)
	}
	body.Delivery = nil
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the registration of %s without delivery: %v", s.id, err)
	}
	return string(encoded)
}

// requireNeverRegistered fails the test unless, after what, the listener holds neither an interest
// row nor a session entry of s (requireNothingWritten) and the unscoped read of its registry entry
// is 404 with none of its text.
func requireNeverRegistered(t *testing.T, r *privateRig, s textSession, what string) {
	t.Helper()
	r.requireNothingWritten(t, s.id)
	read := r.callBearer(t, http.MethodGet, privateRigSharedToken, "/v1/registry/"+s.id, "")
	requireStatus(t, read, http.StatusNotFound, "the registry read of "+s.id+" after "+what)
	for _, sentinel := range s.sentinels() {
		if strings.Contains(read.Body.String(), sentinel) {
			t.Errorf("the registry read of %s after %s holds %s: %s", s.id, what, sentinel, read.Body.String())
		}
	}
}

func requireSnapshotGitHubEvent(t *testing.T, r *privateRig) {
	t.Helper()
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion"},
		BodyBudget: webhook.DefaultBodyBudget,
	}, nil, r.view)
	gate := newStartingGate("webhook", r.harness.config.logger)
	openWebhooks(gate, hooks, r.harness.client, nil)
	body := `{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) + `","repository":{"name":"widgets","owner":{"login":"example"},"full_name":"example/widgets"}}`
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	for name, value := range githubHeaders(webhookSecret, "all-public-github", []byte(body)) {
		request.Header.Set(name, value)
	}
	before := r.lastSeq(t)
	answer := httptest.NewRecorder()
	gate.ServeHTTP(answer, request)
	requireStatus(t, answer, http.StatusOK, "all-public GitHub event")
	stored := r.storedSince(t, before)
	if len(stored) == 0 {
		t.Fatal("the GitHub event stored nothing")
	}
	for _, message := range stored {
		if !strings.HasPrefix(message.subject, "notifications.github.") {
			t.Errorf("GitHub event was not public: %s", message.subject)
		}
	}
}
