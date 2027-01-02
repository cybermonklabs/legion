//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// standsStill has each new end wait in the database of conn until goOn, while who has ended can be read.
func standsStill(t *testing.T, conn *pgx.Conn, ends string) (goOn func()) {
	t.Helper()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `lock table `+ends+` in share mode`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		testwait.Eventually(t, "the statements that wait for "+ends+" to be given up", func() bool {
			return len(storetest.LockWaitersBehind(t, tx, conn.PgConn().PID())) == 0
		})
		_ = tx.Rollback(context.WithoutCancel(t.Context()))
	}
}

func (s *pathStand) endPod(t *testing.T, pod string) (status int, answer map[string]any, took time.Duration) {
	t.Helper()
	return s.asksEnd(t, "pod_uid", pod)
}

func (s *pathStand) asksEnd(t *testing.T, field, record string) (status int, answer map[string]any, took time.Duration) {
	t.Helper()
	body, err := json.Marshal(map[string]string{field: record, "reason": "example"})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+s.brokers[0].Addr+"/v1/nats/ends", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.operatorToken(t))
	request.Header.Set("Content-Type", "application/json")
	asked := time.Now()
	response, err := brokerHTTP.Do(request)
	if err != nil {
		t.Fatalf("the end of %s after %s: %v", record, time.Since(asked), err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("the end of %s = %d: %v", record, response.StatusCode, err)
	}
	return response.StatusCode, answer, time.Since(asked)
}

func TestTheEndCallAnswersOnlyWhenBothAreStored(t *testing.T) {
	t.Parallel()
	loginURL := storetest.DatabaseURL(t)
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	s.env = slices.DeleteFunc(s.env, func(line string) bool { return strings.HasPrefix(line, "BROKER_TEST_GIVE_UP=") })
	s.start(t, []string{
		config.NATSLoginDatabaseVariable + "=" + loginURL, config.NATSServerNamesVariable + "=example-hub-0",
		"BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " connection-cut/-/*=" + cutBroker,
		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")),
	})
	broker, login := connectTo(t, s.databaseURL), connectTo(t, loginURL)
	stored := func(pod string) [2]int {
		return [2]int{
			countRows(t, broker, `select count(*) from service_ends where record = $1`, pod),
			countRows(t, login, `select count(*) from nats_ended where record = $1`, pod),
		}
	}
	acts := func(pod string) int {
		return len(recordsWith(s.brokers[0].Log(), "login: an operator's act was stored", map[string]any{"act": "pod_ended", "pod_uid": pod}))
	}
	for name, row := range map[string]struct {
		brokerStill, loginStill bool
		told                    string
		stored                  [2]int
	}{
		"the-brokers-database-stands-still": {true, false, "The hub refuses it already. The routes are not confirmed. Send the call again.", [2]int{0, 1}},
		"the-logins-database-stands-still":  {false, true, "The routes refuse it already. The hub is not confirmed. Send the call again.", [2]int{1, 0}},
		"both-stand-still":                  {true, true, "Neither is confirmed. Send the call again.", [2]int{0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			pod := uuid.NewString()
			var goOn []func()
			if row.brokerStill {
				goOn = append(goOn, standsStill(t, connectTo(t, s.databaseURL), "service_ends"))
			}
			if row.loginStill {
				goOn = append(goOn, standsStill(t, connectTo(t, loginURL), "nats_ended"))
			}
			status, answer, took := s.endPod(t, pod)
			for _, release := range goOn {
				release()
			}
			if status != http.StatusServiceUnavailable || answer["code"] != "DATABASE_UNAVAILABLE" || answer["error"] != row.told || took >= cutBound {
				t.Errorf("the end = %d %v after %s, want 503 %q within %s", status, answer, took, row.told, cutBound)
			}
			if got := stored(pod); got != row.stored {
				t.Errorf("the end is stored at the broker and at the login %v times, want %v", got, row.stored)
			}
			if got := acts(pod); got != 0 {
				t.Errorf("the log has %d lines for an end that is not confirmed, want none", got)
			}
			if status, answer, _ := s.endPod(t, pod); status != http.StatusOK || answer["pod_uid"] != pod || stored(pod) != [2]int{1, 1} {
				t.Errorf("the same end again = %d %v, stored %v times, want 200 and once in each database", status, answer, stored(pod))
			}
			testwait.Eventually(t, fmt.Sprintf("the log's line for the end of %s", pod), func() bool { return acts(pod) == 1 })
		})
	}
	t.Run("a-caller-whom-one-database-cannot-judge", func(t *testing.T) {
		for _, side := range []struct {
			conn *pgx.Conn
			ends string
		}{{broker, "service_ends"}, {login, "nats_ended"}} {
			pod := uuid.NewString()
			for _, rename := range []string{`alter table ` + side.ends + ` rename to away`, `alter table away rename to ` + side.ends} {
				if _, err := side.conn.Exec(t.Context(), rename); err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(rename, "away") {
					if status, answer, _ := s.endPod(t, pod); status != http.StatusServiceUnavailable || answer["code"] != "DATABASE_UNAVAILABLE" {
						t.Errorf("the end while %s cannot be read = %d %v, want 503 DATABASE_UNAVAILABLE", side.ends, status, answer)
					}
				}
			}
			if got := stored(pod); got != [2]int{} {
				t.Errorf("the end is stored %v times while %s could not be read, want none", got, side.ends)
			}
		}
	})
	t.Run("a-login-of-the-account-that-somebody-holds", func(t *testing.T) {
		s := newCutStand(t)
		_, token := s.sessionOfFleet(t, "ses_held_login", time.Now().Add(-time.Minute))
		active := func() bool {
			status, answer := newPlainBroker(s.brokers[0].Addr).introspect(t, token, accountToken(t, s.cluster, s.key, apiAccount))
			if status != http.StatusOK {
				t.Fatalf("the introspection of the account's token = %d %v, want 200", status, answer)
			}
			return answer["active"] == true
		}
		if !active() {
			t.Fatal("UNKNOWN: a route refuses the account's token before the end")
		}
		broker := connectTo(t, s.databaseURL)
		if _, err := broker.Exec(t.Context(), `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
			select gen_random_uuid(), 'session', 'example-box', 'example-box', id, now() + interval '1 hour' from launcher_credentials`); err != nil {
			t.Fatal(err)
		}
		holder, err := connectTo(t, s.databaseURL).Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
		if held, err := holder.Exec(t.Context(), `select from launcher_credentials for update`); err != nil || held.RowsAffected() == 0 {
			t.Fatalf("hold the account's login: %v, %v", held, err)
		}
		const told = "The hub refuses it already. The routes are not confirmed. Send the call again."
		if status, answer, took := s.asksEnd(t, "account", "google:"+poolFleetAccount); status != http.StatusServiceUnavailable || answer["error"] != told || took >= cutBound {
			t.Errorf("the end = %d %v after %s, want 503 %q within %s", status, answer, took, told, cutBound)
		}
		if active() {
			t.Error("a route takes the account's token after the end, while somebody holds the account's login")
		}
		if live := countRows(t, broker, `select count(*) from enrollments where revoked_at is null`); live != 0 {
			t.Errorf("%d sessions of the account go on while somebody holds its login, want none", live)
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if status, answer, _ := s.asksEnd(t, "account", "google:"+poolFleetAccount); status != http.StatusOK || answer["machine_logins_ended"] != 1.0 {
			t.Errorf("the same end again = %d %v, want 200 with the one login that was left", status, answer)
		}
	})
}

func TestTheEndOfAnAWSRoleCountsWhereTheBrokerTakesRolesAtTheHubAlone(t *testing.T) {
	t.Parallel()
	const role, audience = "arn:aws:iam::111122223333:role/envoy/example-fanout", "example-aws-hub"
	loginURL := storetest.DatabaseURL(t)
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	account := oidctest.New(t)
	key := account.PublishKey(t, "sts-key")
	s.start(t, []string{
		config.NATSLoginDatabaseVariable + "=" + loginURL, config.NATSServerNamesVariable + "=example-hub-0",
		"BROKER_AWS_OIDC_ISSUER=" + account.URL(), "BROKER_NATS_AWS_AUDIENCE=" + audience,
		"BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " connection-cut/-/*=" + cutBroker + " fanout/-/*=" + role,
		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")),
	})
	signIn := func(issued time.Time) error {
		claims := account.Claims(role, audience)
		claims["iat"], claims["exp"] = issued.Unix(), issued.Add(time.Hour).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]any{"aws_account": "111122223333", "principal_id": role}
		conn, err := nats.Connect(s.hub, nats.UserInfo(natscred.FanoutUser, account.Mint(t, key, claims)), nats.NoReconnect(), nats.Timeout(10*time.Second))
		if err == nil {
			conn.Close()
		}
		return err
	}
	early := time.Now().Add(-time.Minute)
	if err := signIn(early); err != nil {
		t.Fatalf("UNKNOWN: the role cannot sign in before its end: %v", err)
	}
	if status, answer, _ := s.asksEnd(t, "account", "arn:aws:sts::111122223333:assumed-role/example-fanout/task"); status != http.StatusBadRequest || answer["error"] != "bad_request" {
		t.Errorf("the end of a role's session = %d %v, want 400 bad_request", status, answer)
	}
	if status, answer, _ := s.asksEnd(t, "account", role); status != http.StatusOK || answer["account"] != role {
		t.Fatalf("the end = %d %v, want 200 for %s", status, answer, role)
	}
	for ends, conn := range map[string]*pgx.Conn{"service_ends": connectTo(t, s.databaseURL), "nats_ended": connectTo(t, loginURL)} {
		if got := countRows(t, conn, `select count(*) from `+ends+` where record = $1`, role); got != 1 {
			t.Errorf("%s has %d rows for the role, want the one end", ends, got)
		}
	}
	if err := signIn(early); !errors.Is(err, nats.ErrAuthorization) {
		t.Errorf("a token from before the end signs in with %v, want %v", err, nats.ErrAuthorization)
	}
	testwait.Eventually(t, "a token from after the end to sign in", func() bool { return signIn(time.Now()) == nil })
}

func TestTheEndOfAnAWSRoleCountsWhereTheBrokerTakesRolesAtHTTPAlone(t *testing.T) {
	t.Parallel()
	const role, audience = "arn:aws:iam::111122223333:role/envoy/example-api", "example-aws-api"
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "sts-key")
	s.start(t, []string{
		config.NATSLoginDatabaseVariable + "=" + storetest.DatabaseURL(t), config.NATSServerNamesVariable + "=example-hub-0",
		"BROKER_AWS_OIDC_ISSUER=" + issuer.URL(), "BROKER_AWS_OIDC_AUDIENCE=" + audience,
		"BROKER_API_ACCOUNTS=listener=" + role,
		"BROKER_NATS_SERVICES=operator/-/*=" + pathOperator + " connection-cut/-/*=" + cutBroker,
		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")),
	})
	broker := newPlainBroker(s.brokers[0].Addr)
	call := func(issued time.Time) (int, map[string]any) {
		claims := issuer.Claims(role, audience)
		claims["iat"], claims["exp"] = issued.Unix(), issued.Add(time.Hour).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]any{"aws_account": "111122223333", "principal_id": role}
		return broker.introspect(t, "a-token-nobody-issued", issuer.Mint(t, key, claims))
	}
	early := time.Now().Add(-time.Minute)
	if status, answer := call(early); status != http.StatusOK || answer["active"] != false {
		t.Fatalf("UNKNOWN: the role cannot call the API before its end: %d %v", status, answer)
	}
	if status, answer, _ := s.asksEnd(t, "account", role); status != http.StatusOK || answer["account"] != role {
		t.Fatalf("the end = %d %v, want 200 for %s", status, answer, role)
	}
	if status, answer := call(early); status != http.StatusForbidden || answer["code"] != "service_ended" {
		t.Errorf("a token from before the end calls the API with %d %v, want 403 service_ended", status, answer)
	}
	testwait.Eventually(t, "a token from after the end to call the API", func() bool {
		status, answer := call(time.Now())
		return status == http.StatusOK && answer["active"] == false
	})
}
