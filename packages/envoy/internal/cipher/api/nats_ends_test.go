package api_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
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
			if err != nil || got.str(row.field) != row.record || got.num("cut") != int64(i+1) || len(got.fields) != 3 {
				t.Fatalf("the end is answered %s, want %s %s, its time and the row %d", got.body, row.field, row.record, i+1)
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
	rig.bootstrap()
	of := func(pod string) string {
		claims := rig.issuer.Claims(holdOperatorAccount, holdNATSAudience)
		claims["exp"] = time.Now().Add(10 * time.Minute).Unix()
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
		return rig.issuer.Mint(t, rig.signer, claims)
	}
	end := func(pod string) map[string]any { return map[string]any{"pod_uid": pod, "reason": "its token leaked"} }
	const good = "0f7c1c0e-1111-4222-8333-000000000001"
	const ended = "0f7c1c0e-1111-4222-8333-00000000000a"
	calls := map[string]func(token string) holdAnswer{
		"the hold row":     func(token string) holdAnswer { return rig.do(http.MethodGet, "/v1/nats-hold", token, nil) },
		"the end of a pod": func(token string) holdAnswer { return rig.do(http.MethodPost, natsEndsRoute, token, end(endedPodUID)) },
		"a session's path": func(token string) holdAnswer { return rig.do(http.MethodGet, pathRoute, token, nil) },
	}
	rig.do(http.MethodPost, natsEndsRoute, of(good), end(ended)).require(t, "the end of a pod of the operator", http.StatusOK, "")
	stored := rig.count(`select count(*) from nats_ended`)
	for what, call := range calls {
		call(of(ended)).require(t, what+" from the ended pod", http.StatusForbidden, "service_ended")
	}
	if after := rig.count(`select count(*) from nats_ended`); after != stored {
		t.Errorf("%d ends are stored after the refusals, want the %d from before", after, stored)
	}
	for what, call := range calls {
		call(of(good)).require(t, what+" from another pod", http.StatusOK, "")
	}
	if _, err := rig.pool.Exec(t.Context(), `alter table nats_ended rename to away_nats_ended`); err != nil {
		t.Fatal(err)
	}
	for what, call := range calls {
		got, field, word, again := call(of(good)), "code", "DATABASE_UNAVAILABLE", ""
		if what == "a session's path" {
			field, word, again = "error", "try_again", "5"
		}
		if got.status != http.StatusServiceUnavailable || got.str(field) != word || got.header.Get("Retry-After") != again {
			t.Errorf("%s while the ends cannot be read = %d %s with Retry-After %q, want 503 %s and %q", what, got.status, got.body, got.header.Get("Retry-After"), word, again)
		}
	}
}

func TestAnOperatorsEndedAccountNeedsATokenMadeSince(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	operator, _, err := parseEndedAccount("google:" + endedMachine)
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]time.Time{}
	rig.deps.SessionPaths.Token = func(_ context.Context, raw string) (identity.Caller, error) {
		at, known := made[raw]
		if !known {
			return identity.Caller{}, errors.New("the token does not verify")
		}
		return identity.Caller{Account: operator, IssuedAt: at, Expiry: time.Now().Add(10 * time.Minute)}, nil
	}
	admit := func(account identity.Account) {
		rig.deps.NATSHold.OperatorAccount = account
		rig.restart()
	}
	path := func(token string) holdAnswer { return rig.do(http.MethodGet, pathRoute, token, nil) }
	another := rig.deps.NATSHold.OperatorAccount
	admit(operator)
	made["before"] = time.Now().Add(-time.Minute)
	path("before").require(t, "the account's token", http.StatusOK, "")
	admit(another)
	ended := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"account": "google:" + endedMachine, "reason": "its token leaked"}).
		require(t, "the end of the account", http.StatusOK, "")
	at, err := time.Parse(time.RFC3339Nano, ended.str("ended_at"))
	if err != nil {
		t.Fatal(err)
	}
	admit(operator)
	made["at-the-end"], made["since"] = at, at.Add(time.Second)
	path("before").require(t, "the token from before the end", http.StatusForbidden, "service_ended")
	path("at-the-end").require(t, "the token from the time of the end", http.StatusForbidden, "service_ended")
	path("since").require(t, "a token made since", http.StatusOK, "")
}

func TestAnEndThatCannotBeStoredIsNoEnd(t *testing.T) {
	t.Parallel()
	rig := newEndsRig(t)
	if _, err := rig.pool.Exec(context.Background(), `alter table nats_cuts rename to away_nats_cuts`); err != nil {
		t.Fatal(err)
	}
	answer := rig.do(http.MethodPost, natsEndsRoute, rig.operator(), map[string]any{"pod_uid": endedPodUID, "reason": "example"})
	if answer.status != http.StatusServiceUnavailable || answer.str("code") != "DATABASE_UNAVAILABLE" {
		t.Fatalf("the end = %d %s, want 503 DATABASE_UNAVAILABLE", answer.status, answer.body)
	}
	if _, err := rig.pool.Exec(context.Background(), `alter table away_nats_cuts rename to nats_cuts`); err != nil {
		t.Fatal(errors.Join(errors.New("put the table back"), err))
	}
	rig.requireNothingEnded(t, "after the outage")
}
