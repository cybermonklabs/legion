package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/openanswer"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	natsEndsRoute = "/v1/nats/ends"
	endedPodUID   = "0f7c1c0e-1111-4222-8333-444455556666"
	endedMachine  = "example-machine@example-project.iam.gserviceaccount.com"
)

func parseEndedAccount(text string) (identity.Account, bool, error) {
	account, err := boot.ParseAccount("account", text, text)
	return account, boot.IsPodKind(account.Kind), err
}

func newEndsRig(t *testing.T) *holdRig {
	t.Helper()
	rig := newHoldRig(t)
	enrollments, err := enroll.New(&enroll.Service{Store: &store.Store{Pool: rig.pool}, Subjects: identities(t)}, requests.PendingEnder{})
	if err != nil {
		t.Fatal(err)
	}
	rig.deps.Enroll = enrollments
	rig.deps.NATSEnds = api.NATSEnds{Store: ends.Store{Pool: rig.pool, Schema: rig.deps.NATSHold.Store.Schema}, On: true, Account: parseEndedAccount}
	rig.restart()
	return rig
}

func (r *holdRig) requireNothingEnded(t *testing.T, when string) {
	t.Helper()
	if ended, cuts, atTheBroker := r.count(`select count(*) from nats_ended`), r.count(`select count(*) from nats_cuts`), r.count(`select count(*) from service_ends`); ended+cuts+atTheBroker != 0 {
		t.Fatalf("%s %d ends, %d rows for the cut and %d ends of the broker are stored, want none", when, ended, cuts, atTheBroker)
	}
}

func TestTheOperatorEndsAPodOrAnAccount(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	for i, row := range []struct {
		name, field, sent, kind, record string
	}{
		{"a pod", "pod_uid", endedPodUID, "pod", endedPodUID},
		{"a Google account", "account", "google:" + endedMachine, "service", endedMachine},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{row.field: row.sent, "reason": "its token leaked"}).
				require(t, "the end of "+row.name, http.StatusOK, "")
			at, err := time.Parse(time.RFC3339Nano, got.str("ended_at"))
			if err != nil || got.str(row.field) != row.record || got.num("cut") != int64(i+1) || len(got.fields) != 6 ||
				string(got.fields["launcher_logins"]) != "[]" || string(got.fields["pane_registrations"]) != "[]" || got.num("enrollments_ended") != 0 {
				t.Fatalf("the end is answered %s, want %s %s, its time, the row %d and that it met nothing", got.body, row.field, row.record, i+1)
			}
			if stored := rig.count(`select count(*) from service_ends where kind = $1 and record = $2 and reason = 'its token leaked' and ended_by = $3`,
				row.kind, row.record, holdOperatorAccount); stored != 1 {
				t.Errorf("%d ends are stored for the broker's own routes, want 1", stored)
			}
			if stored := rig.count(`select count(*) from nats_ended where kind = $1 and record = $2 and ended_at = $3 and reason = 'its token leaked' and ended_by = $4`,
				row.kind, row.record, at, holdOperatorAccount); stored != 1 {
				t.Errorf("%d ends are stored as they were answered, want 1", stored)
			}
			if cuts := rig.count(`select count(*) from nats_cuts where number = $1 and kind = $2 and record = $3 and found_at is null`, i+1, row.kind, row.record); cuts != 1 {
				t.Errorf("%d rows have the connections of %s cut, want 1", cuts, row.name)
			}
		})
	}
}

func TestWhatRefusesAnEnd(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	pod := map[string]any{"pod_uid": endedPodUID, "reason": "example"}
	for _, row := range []struct {
		name   string
		token  string
		body   map[string]any
		status int
		code   string
	}{
		{"a_Kubernetes_account", rig.operator(), map[string]any{"account": holdListenerAccount, "reason": "example"}, http.StatusBadRequest, "kubernetes_account"},
		{"neither", rig.operator(), map[string]any{"reason": "example"}, http.StatusBadRequest, "bad_request"},
		{"both", rig.operator(), map[string]any{"pod_uid": endedPodUID, "account": "google:" + endedMachine, "reason": "example"}, http.StatusBadRequest, "bad_request"},
		{"a_pods_name", rig.operator(), map[string]any{"pod_uid": "example-pod-0", "reason": "example"}, http.StatusBadRequest, "bad_request"},
		{"a_pods_uid_in_capitals", rig.operator(), map[string]any{"pod_uid": "0F7C1C0E-1111-4222-8333-444455556666", "reason": "example"}, http.StatusBadRequest, "bad_request"},
		{"an_account_without_its_kind", rig.operator(), map[string]any{"account": endedMachine, "reason": "example"}, http.StatusBadRequest, "bad_request"},
		{"no_reason", rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": " "}, http.StatusBadRequest, "bad_request"},
		{"an_unknown_field", rig.operator(), map[string]any{"pod": endedPodUID, "reason": "example"}, http.StatusBadRequest, "bad_request"},
		{"another_entry_of_the_list", rig.token(holdListenerAccount), pod, http.StatusForbidden, "not_operator"},
		{"no_token", "", pod, http.StatusForbidden, "not_operator"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.do(http.MethodPost, natsEndsRoute, row.token, row.body).require(t, row.name, row.status, row.code)
			rig.requireNothingEnded(t, "after the refusal")
		})
	}
	rig.deps.NATSEnds.On = false
	rig.restart()
	rig.do(http.MethodPost, natsEndsRoute, rig.operator(), pod).require(t, "an end where nothing is cut", http.StatusConflict, "cut_off")
	rig.requireNothingEnded(t, "where nothing is cut")
}

func TestNoOperatorRouteTakesTheTokenOfAnEndedPod(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	rig.deps.SessionPaths.Movers = []api.SessionMover{{Account: inCluster(pathMoverAccount)}}
	rig.restart()
	of := func(account, pod string) string {
		claims := rig.issuer.Claims(account, holdNATSAudience)
		claims["exp"] = time.Now().Add(10 * time.Minute).Unix()
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
		return rig.issuer.Mint(t, rig.signer, claims)
	}
	end := func(pod string) map[string]any { return map[string]any{"pod_uid": pod, "reason": "its token leaked"} }
	const good = "0f7c1c0e-1111-4222-8333-000000000001"
	callers := map[string]struct {
		pod   string
		calls map[string]func(token string) holdAnswer
	}{
		holdOperatorAccount: {"0f7c1c0e-1111-4222-8333-00000000000a", map[string]func(string) holdAnswer{
			"the end of a pod": func(token string) holdAnswer { return rig.do(http.MethodPost, natsEndsRoute, token, end(endedPodUID)) },
			"a session's path": func(token string) holdAnswer { return rig.do(http.MethodGet, pathRoute, token, nil) },
		}},
		pathMoverAccount: {"0f7c1c0e-1111-4222-8333-00000000000b", map[string]func(string) holdAnswer{
			"a session's path": func(token string) holdAnswer { return rig.do(http.MethodGet, pathRoute, token, nil) },
		}},
	}
	for account, caller := range callers {
		rig.do(http.MethodPost, natsEndsRoute, of(holdOperatorAccount, good), end(caller.pod)).require(t, "the end of a pod of "+account, http.StatusOK, "")
	}
	ended := rig.count(`select count(*) from nats_ended`)
	each := func(t *testing.T, check func(t *testing.T, what, account, pod string, call func(string) holdAnswer)) {
		t.Helper()
		for account, caller := range callers {
			for what, call := range caller.calls {
				check(t, what+" by "+account, account, caller.pod, call)
			}
		}
	}
	each(t, func(t *testing.T, what, account, pod string, call func(string) holdAnswer) {
		call(of(account, pod)).require(t, what+" from the ended pod", http.StatusForbidden, "service_ended")
	})
	if after := rig.count(`select count(*) from nats_ended`); after != ended {
		t.Errorf("%d ends are stored after the refusals, want the %d from before", after, ended)
	}
	each(t, func(t *testing.T, what, account, _ string, call func(string) holdAnswer) {
		call(of(account, good)).require(t, what+" from another pod", http.StatusOK, "")
	})
	if _, err := rig.pool.Exec(t.Context(), `alter table nats_ended rename to away_nats_ended`); err != nil {
		t.Fatal(err)
	}
	each(t, func(t *testing.T, what, account, _ string, call func(string) holdAnswer) {
		if got := call(of(account, good)); got.status != http.StatusServiceUnavailable || got.str("code") != "DATABASE_UNAVAILABLE" {
			t.Errorf("%s while the ends cannot be read = %d %s, want 503 DATABASE_UNAVAILABLE", what, got.status, got.body)
		}
	})
}

func TestAnEndThatTheHubCannotStoreIsHalfAnEnd(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	if _, err := rig.pool.Exec(context.Background(), `alter table nats_cuts rename to away_nats_cuts`); err != nil {
		t.Fatal(err)
	}
	answer := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": "example"})
	if answer.status != http.StatusServiceUnavailable || answer.str("code") != "DATABASE_UNAVAILABLE" ||
		!strings.HasPrefix(answer.str("error"), "HTTP refusal is stored. The end at the hub is not confirmed.") || answer.fields["enrollments_ended"] == nil {
		t.Fatalf("the end = %d %s, want 503 DATABASE_UNAVAILABLE that says what is stored and what that met", answer.status, answer.body)
	}
	if _, err := rig.pool.Exec(context.Background(), `alter table away_nats_cuts rename to nats_cuts`); err != nil {
		t.Fatal(errors.Join(errors.New("put the table back"), err))
	}
	if hub, broker := rig.count(`select count(*) from nats_ended`), rig.count(`select count(*) from service_ends`); hub != 0 || broker != 1 {
		t.Errorf("after the outage %d ends are stored for the hub and %d for the broker's routes, want 0 and 1", hub, broker)
	}
}

func TestTheAnswerToAnEndNamesWhatItMet(t *testing.T) {
	t.Parallel()
	hub := newEndsRig(t)
	pilot := &exchange.ActorPilot{Account: "example-actor@example-project.iam.gserviceaccount.com", Session: "ses_actor"}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.NATSHold, d.NATSEnds = hub.deps.NATSHold, hub.deps.NATSEnds
		d.Enroll.ActorPilot = pilot
	})
	hub.url = ts.URL
	launcher := ts.podLauncher(t, leakedPod)
	ts.podSession(t, leakedPod)
	ts.newSessionEnrollment(t, "example-box", testApprover)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`update enrollments set launcher_credential_id = $1`, []any{launcher.id}},
		{`insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at) values ($1, 'ses_pane', 'example', 3, now() + interval '1 hour')`,
			[]any{ts.deps.Enroll.Subjects.MachinePrincipal(endedMachine)}},
		{`insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects)
			values ($1, $2, 'example-uid', 5, 'example', 'example', '', '', '', '{}')`, []any{uuid.New(), pilot.Session}},
	} {
		if _, err := ts.Store.Pool.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	type holder struct {
		Session    string
		Generation int64
	}
	type login struct {
		ID              string `json:"id"`
		RunningSessions int64  `json:"running_sessions"`
	}
	type met struct {
		Logins  []login  `json:"launcher_logins"`
		Panes   []holder `json:"pane_registrations"`
		Binding *holder  `json:"actor_binding"`
		Ended   int64    `json:"enrollments_ended"`
	}
	for _, row := range []struct {
		name string
		body map[string]any
		want met
	}{
		{"a pod with an enrollment and a login that another runtime uses", map[string]any{"pod_uid": leakedPod}, met{Logins: []login{{launcher.id, 1}}, Panes: []holder{}, Ended: 1}},
		{"the same pod again", map[string]any{"pod_uid": leakedPod}, met{Logins: []login{{launcher.id, 1}}, Panes: []holder{}, Ended: 1}},
		{"an account with a pane", map[string]any{"account": "google:" + endedMachine}, met{Logins: []login{}, Panes: []holder{{"ses_pane", 3}}}},
		{"the actor's account", map[string]any{"account": "google:" + pilot.Account}, met{Logins: []login{}, Panes: []holder{}, Binding: &holder{pilot.Session, 5}}},
	} {
		row.body["reason"] = "its token leaked"
		answer := hub.do(http.MethodPost, natsEndsRoute, hub.operator(), row.body).require(t, "the end of "+row.name, http.StatusOK, "")
		var got met
		if err := json.Unmarshal(answer.body, &got); err != nil || !reflect.DeepEqual(got, row.want) {
			t.Errorf("the end of %s met %s (%v), want %+v", row.name, answer.body, err, row.want)
		}
	}
}

// heldEndAnswer holds the answer of the end route until goOn is closed.
type heldEndAnswer struct {
	http.ResponseWriter
	goOn <-chan struct{}
}

func (w heldEndAnswer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w heldEndAnswer) WriteHeader(status int) {
	<-w.goOn
	w.ResponseWriter.WriteHeader(status)
}

func TestAnOperatorGetsTheAnswerToTheEndOfItsOwnPod(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	open := openanswer.New(serviceends.Store{Pool: rig.pool})
	rig.deps.OpenAnswers = open
	rig.restart()
	goOn := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.mux.Load().ServeHTTP(heldEndAnswer{w, goOn}, r)
	}))
	server.Config.WriteTimeout = time.Minute
	open.Watch(server.Config)
	server.Start()
	t.Cleanup(server.Close)
	release := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(release)
	running, stop := context.WithCancel(t.Context())
	var watching sync.WaitGroup
	watching.Go(func() { open.Run(running) })
	t.Cleanup(func() { stop(); watching.Wait() })

	own := rig.issuer.Mint(t, rig.signer, podClaims(rig.issuer.Claims(holdOperatorAccount, holdNATSAudience), endedPodUID))
	call := request(t, http.MethodPost, server.URL+natsEndsRoute, strings.NewReader(`{"pod_uid":"`+endedPodUID+`","reason":"its token leaked"}`),
		map[string]string{"Authorization": "Bearer " + own, "Content-Type": "application/json"})
	type answered struct {
		status int
		err    error
	}
	answers := make(chan answered, 1)
	go func() {
		response, err := server.Client().Do(call)
		if err != nil {
			answers <- answered{err: err}
			return
		}
		_, err = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		answers <- answered{response.StatusCode, err}
	}()
	testwait.UntilBeforeAnswer(t, "both ends to be stored", "the end", answers, func() (int, bool) {
		stored := rig.count(`select (select count(*) from service_ends) + (select count(*) from nats_ended)`)
		return stored, stored == 2
	})
	testwait.Pause(openanswer.Every + openanswer.ReadLimit + time.Second)
	release()
	if got := testwait.Receive(t, "the answer to the end of the caller's own pod", answers); got.err != nil || got.status != http.StatusOK {
		t.Errorf("an operator that ended its own pod got %d, %v, want 200", got.status, got.err)
	}
	rig.do(http.MethodPost, natsEndsRoute, own, map[string]any{"pod_uid": uuid.NewString(), "reason": "example"}).
		require(t, "the next call from the ended pod", http.StatusForbidden, "service_ended")
}
