package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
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
	if ended, cuts := r.count(`select count(*) from nats_ended`), r.count(`select count(*) from nats_cuts`); ended+cuts != 0 {
		t.Fatalf("%s %d ends and %d rows for the cut are stored, want none", when, ended, cuts)
	}
}

func (a holdAnswer) requireConfirms(t *testing.T, what string, halves ...string) {
	t.Helper()
	var confirms []string
	if err := json.Unmarshal(a.fields["confirms"], &confirms); err != nil || confirms == nil || !slices.Equal(confirms, halves) {
		t.Errorf("%s = %d %s, want it to confirm %q", what, a.status, a.body, halves)
	}
}

func TestTheOperatorEndsAPodOrAnAccount(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	if _, err := rig.pool.Exec(t.Context(), `insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at) values ($1, 'example-pane', 'example', 1, now() + interval '1 hour')`,
		rig.deps.Enroll.Subjects.MachinePrincipal(endedMachine)); err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct {
		name, field, sent, kind, record, panes string
		fields                                 int
	}{
		{"a pod", "pod_uid", endedPodUID, "pod", endedPodUID, "", 6},
		{"a Google account", "account", "google:" + endedMachine, "service", endedMachine, `["example-pane"]`, 7},
		{"a Google account without a pane", "account", "google:without-a-pane@example-project.iam.gserviceaccount.com", "service", "without-a-pane@example-project.iam.gserviceaccount.com", `[]`, 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{row.field: row.sent, "reason": "its token leaked"}).
				require(t, "the end of "+row.name, http.StatusOK, "")
			got.requireConfirms(t, "the end of "+row.name, "broker", "hub")
			at, err := time.Parse(time.RFC3339Nano, got.str("ended_at"))
			if err != nil || got.str(row.field) != row.record || got.num("cut") != int64(i+1) || len(got.fields) != row.fields {
				t.Fatalf("the end is answered %s, want %s %s, its time, the row %d and what it ended", got.body, row.field, row.record, i+1)
			}
			if got.num("machine_logins_ended") != 0 || got.num("enrollments_ended") != 0 || string(got.fields["panes_that_go_on"]) != row.panes {
				t.Errorf("the end is answered %s, want no login, no enrollment and the panes %s", got.body, row.panes)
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
}

func (r *holdRig) tokenFrom(account, pod string) string {
	claims := r.issuer.Claims(account, holdNATSAudience)
	claims["exp"] = time.Now().Add(10 * time.Minute).Unix()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	return r.issuer.Mint(r.t, r.signer, claims)
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAnEndWhereNothingIsCutStandsAtTheRoutesAlone(t *testing.T) {
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	rig := newEndsRig(t)
	rig.bootstrap()
	switchCut := func(on bool) {
		rig.deps.NATSEnds.On = on
		rig.restart()
	}
	end := func() holdAnswer {
		return rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": "its token leaked"})
	}
	atTheRoutes := func() int {
		return rig.count(`select count(*) from service_ends where kind = 'pod' and record = $1`, endedPodUID)
	}
	ownCall := func() holdAnswer {
		return rig.do(http.MethodGet, "/v1/nats-hold", rig.tokenFrom(holdOperatorAccount, endedPodUID), nil)
	}
	alterEnds := func(change string) {
		if _, err := rig.pool.Exec(t.Context(), `alter table service_ends `+change); err != nil {
			t.Fatal(err)
		}
	}
	ownCall().require(t, "a call of the pod before its end", http.StatusOK, "")

	switchCut(false)
	alterEnds(`add constraint takes_no_end check (record = '')`)
	if got := end(); got.status != http.StatusServiceUnavailable || got.str("code") != "DATABASE_UNAVAILABLE" || atTheRoutes() != 0 {
		t.Errorf("an end that the routes' database refuses = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)
	} else {
		got.requireConfirms(t, "an end that stands nowhere")
	}
	alterEnds(`drop constraint takes_no_end`)
	end().require(t, "an end where nothing is cut", http.StatusConflict, "cut_off").requireConfirms(t, "an end where nothing is cut", "broker")
	if stored := atTheRoutes(); stored != 1 {
		t.Errorf("%d ends are stored for the routes where nothing is cut, want 1", stored)
	}
	rig.requireNothingEnded(t, "where nothing is cut")
	var told []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == "login: an operator's act was stored" {
			told = append(told, line)
		}
	}
	if len(told) != 1 || told[0]["pod_uid"] != endedPodUID || told[0]["by"] != holdOperatorAccount || fmt.Sprint(told[0]["confirms"]) != "[broker]" ||
		rig.count(`select count(*) from service_ends where record = $1 and ended_at = $2::text::timestamptz`, endedPodUID, told[0]["at"]) != 1 {
		t.Errorf("the log tells of the end where nothing is cut as %v, want one line with the pod, the operator, the broker's half and the time that it stored", told)
	}
	ownCall().require(t, "a call of the ended pod", http.StatusForbidden, "service_ended")

	switchCut(true)
	end().require(t, "the same end once the cut is on", http.StatusOK, "").requireConfirms(t, "the same end once the cut is on", "broker", "hub")
	if stored := rig.count(`select count(*) from nats_ended where record = $1`, endedPodUID); stored != 1 {
		t.Errorf("%d ends are stored for the hub once the cut is on, want 1", stored)
	}
}

func TestAnEndIsStoredWhileItsPodKeepsEachConnectionWaiting(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newEndsRig(t)
	pod := uuid.New()
	if _, err := rig.pool.Exec(ctx, `with login as (insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
			values ($1, 'example-fleet', 'example-host', 'example-login-key', '{}', now() + interval '1 hour') returning id)
		insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			select $1, 'pod', $2, 'example-pod-key', id, now() + interval '1 hour' from login`, pod, endedPodUID); err != nil {
		t.Fatal(err)
	}
	connect := func() *pgx.Conn {
		conn, err := pgx.ConnectConfig(ctx, rig.pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	reader, holder := connect(), connect()
	if _, err := holder.Exec(ctx, `begin`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select from enrollments where id = $1 for share`, pod); err != nil {
		t.Fatal(err)
	}
	connections := int(rig.pool.Config().MaxConns)
	renewed := make(chan error, connections)
	for range connections {
		go func() {
			_, err := rig.deps.Enroll.Renew(ctx, pod.String(), "")
			renewed <- err
		}()
	}
	testwait.UntilBeforeAnswer(t, "each connection of the pool waits for the pod's row", "a renewal", renewed, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, reader, holder.PgConn().PID())
		return waiting, len(waiting) == connections
	})
	end := func() holdAnswer {
		return rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": "its token leaked"})
	}
	if got := end(); got.status != http.StatusServiceUnavailable || got.str("code") != "DATABASE_UNAVAILABLE" {
		t.Errorf("the end while its pod keeps each connection waiting = %d %s, want 503 DATABASE_UNAVAILABLE", got.status, got.body)
	} else {
		got.requireConfirms(t, "the end while its pod keeps each connection waiting", "hub")
	}
	var atTheRoutes, atTheHub int
	if err := reader.QueryRow(ctx, `select (select count(*) from service_ends), (select count(*) from nats_ended)`).Scan(&atTheRoutes, &atTheHub); err != nil {
		t.Fatal(err)
	}
	if atTheRoutes != 1 || atTheHub != 1 {
		t.Errorf("%d ends are stored for the routes and %d for the hub, want 1 for each", atTheRoutes, atTheHub)
	}
	if _, err := holder.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	for range connections {
		if err := testwait.Receive(t, "a renewal that was let in", renewed); err != nil {
			t.Logf("a renewal that was let in = %v", err)
		}
	}
	end().require(t, "the same end once the row is free", http.StatusOK, "")
}

func TestNoOperatorRouteTakesTheTokenOfAnEndedPod(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	rig.deps.SessionPaths.Movers = []api.SessionMover{{Account: inCluster(pathMoverAccount)}}
	rig.restart()
	rig.bootstrap()
	of := rig.tokenFrom
	end := func(pod string) map[string]any { return map[string]any{"pod_uid": pod, "reason": "its token leaked"} }
	const good = "0f7c1c0e-1111-4222-8333-000000000001"
	callers := map[string]struct {
		pod   string
		calls map[string]func(token string) holdAnswer
	}{
		holdOperatorAccount: {"0f7c1c0e-1111-4222-8333-00000000000a", map[string]func(string) holdAnswer{
			"the hold row":     func(token string) holdAnswer { return rig.do(http.MethodGet, "/v1/nats-hold", token, nil) },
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
		got, field, word, again := call(of(account, good)), "code", "DATABASE_UNAVAILABLE", ""
		if strings.HasPrefix(what, "a session's path") {
			field, word, again = "error", "try_again", "5"
		}
		if got.status != http.StatusServiceUnavailable || got.str(field) != word || got.header.Get("Retry-After") != again {
			t.Errorf("%s while the ends cannot be read = %d %s with Retry-After %q, want 503 %s and %q", what, got.status, got.body, got.header.Get("Retry-After"), word, again)
		}
	})
}

func TestAMoversEndedAccountNeedsATokenMadeSince(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	mover, _, err := parseEndedAccount("google:" + endedMachine)
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]time.Time{}
	rig.deps.SessionPaths.Movers = []api.SessionMover{{Account: mover}}
	rig.deps.SessionPaths.Token = func(_ context.Context, raw string) (identity.Caller, error) {
		at, known := made[raw]
		if !known {
			return identity.Caller{}, errors.New("the token does not verify")
		}
		return identity.Caller{Account: mover, IssuedAt: at, Expiry: time.Now().Add(10 * time.Minute)}, nil
	}
	rig.restart()
	path := func(token string) holdAnswer { return rig.do(http.MethodGet, pathRoute, token, nil) }
	made["before"] = time.Now().Add(-time.Minute)
	path("before").require(t, "the account's token", http.StatusOK, "")
	ended := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"account": "google:" + endedMachine, "reason": "its token leaked"}).
		require(t, "the end of the account", http.StatusOK, "")
	at, err := time.Parse(time.RFC3339Nano, ended.str("ended_at"))
	if err != nil {
		t.Fatal(err)
	}
	made["at-the-end"], made["since"] = at, at.Add(time.Second)
	path("before").require(t, "the token from before the end", http.StatusForbidden, "service_ended")
	path("at-the-end").require(t, "the token from the time of the end", http.StatusForbidden, "service_ended")
	path("since").require(t, "a token made since", http.StatusOK, "")
}

func TestAnEndThatTheLoginCannotStoreLeavesNothingThere(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	if _, err := rig.pool.Exec(context.Background(), `alter table nats_cuts rename to away_nats_cuts`); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, halves ...string) {
		answer := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": "example"})
		if answer.status != http.StatusServiceUnavailable || answer.str("code") != "DATABASE_UNAVAILABLE" {
			t.Fatalf("%s = %d %s, want 503 DATABASE_UNAVAILABLE", what, answer.status, answer.body)
		}
		answer.requireConfirms(t, what, halves...)
	}
	refused("an end that the login cannot store", "broker")
	if _, err := rig.pool.Exec(context.Background(), `alter table service_ends add constraint takes_no_end check (record = '') not valid`); err != nil {
		t.Fatal(err)
	}
	refused("an end that neither can store")
	if _, err := rig.pool.Exec(context.Background(), `alter table away_nats_cuts rename to nats_cuts`); err != nil {
		t.Fatal(errors.Join(errors.New("put the table back"), err))
	}
	rig.requireNothingEnded(t, "after the outage")
}
