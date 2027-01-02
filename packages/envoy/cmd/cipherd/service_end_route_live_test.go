//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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
	logged := func(pod string) (lines [][2]any) {
		for _, line := range recordsWith(s.brokers[0].Log(), "login: an operator's act was stored", map[string]any{"act": "pod_ended", "pod_uid": pod}) {
			lines = append(lines, [2]any{line["confirms"], line["at"]})
		}
		return lines
	}
	lineOf := func(t *testing.T, pod string, confirms []any) [2]any {
		t.Helper()
		conn, ends := broker, "service_ends"
		if slices.Contains(confirms, any("hub")) {
			conn, ends = login, "nats_ended"
		}
		var at time.Time
		if err := conn.QueryRow(t.Context(), `select ended_at from `+ends+` where record = $1`, pod).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return [2]any{confirms, at.UTC().Format(time.RFC3339Nano)}
	}
	for name, row := range map[string]struct {
		brokerStill, loginStill bool
		told                    string
		confirms                []any
		stored                  [2]int
	}{
		"the-brokers-database-stands-still": {true, false, "The hub refuses it already. The routes are not confirmed. Send the call again.", []any{"hub"}, [2]int{0, 1}},
		"the-logins-database-stands-still":  {false, true, "The routes refuse it already. The hub is not confirmed. Send the call again.", []any{"broker"}, [2]int{1, 0}},
		"both-stand-still":                  {true, true, "Neither is confirmed. Send the call again.", []any{}, [2]int{0, 0}},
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
			if status != http.StatusServiceUnavailable || answer["code"] != "DATABASE_UNAVAILABLE" || answer["error"] != row.told || !reflect.DeepEqual(answer["confirms"], row.confirms) || took >= cutBound {
				t.Errorf("the end = %d %v after %s, want 503 %q that confirms %q within %s", status, answer, took, row.told, row.confirms, cutBound)
			}
			if got := stored(pod); got != row.stored {
				t.Errorf("the end is stored at the broker and at the login %v times, want %v", got, row.stored)
			}
			both := []any{"broker", "hub"}
			if status, answer, _ := s.endPod(t, pod); status != http.StatusOK || answer["pod_uid"] != pod || !reflect.DeepEqual(answer["confirms"], both) || stored(pod) != [2]int{1, 1} {
				t.Errorf("the same end again = %d %v, stored %v times, want 200 that confirms both and once in each database", status, answer, stored(pod))
			}
			var want [][2]any
			if len(row.confirms) > 0 {
				want = append(want, lineOf(t, pod, row.confirms))
			}
			want = append(want, lineOf(t, pod, both))
			testwait.Eventually(t, fmt.Sprintf("the log to name the halves and the time of each end of %s that stands, %v", pod, want), func() bool {
				return reflect.DeepEqual(logged(pod), want)
			})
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
