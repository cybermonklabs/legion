//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testpool"
)

const (
	endOperator = "example-operator@example-project.iam.gserviceaccount.com"
	endActLine  = "login: an operator's act was stored"

	// The texts are the interface: an operator's guide names each of them.
	hubNotConfirmed    = "HTTP refusal is stored. The end at the hub is not confirmed. The hub may still admit the ended pod or account. Send the call again from a caller that this end does not name."
	brokerNotConfirmed = "The end at the hub is stored. HTTP refusal is not confirmed. Broker routes may still accept the ended pod's or account's token. Send the call again from a caller that this end does not name."
	noneConfirmed      = "Neither HTTP refusal nor the end at the hub is confirmed. Send the call again from a caller that this end does not name."
)

// endSide is one of the two databases of an end, as the broker reaches it.
type endSide struct {
	db                *pgxpool.Pool
	ends, onlyWritten string
	door              *forwarder
	address, database string
	loses             atomic.Pointer[string]
}

func newEndSide(t *testing.T, databaseURL, ends, onlyWritten string) *endSide {
	t.Helper()
	db, err := testpool.NewPool(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	s := &endSide{db: db, ends: ends, onlyWritten: onlyWritten}
	relayed, _ := storetest.Relay(t, databaseURL, "disable", s.pass)
	s.door, s.address, s.database = awayFrom(t, relayed)
	s.door.route(s.database)
	return s
}

// pass drops the answer to the commit of the transaction that names what loses holds, once the database has
// given it, and closes that connection.
func (s *endSide) pass(_ context.Context, client, server net.Conn) {
	var losing atomic.Bool
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		defer client.Close()
		buffer := make([]byte, 64<<10)
		for {
			n, err := server.Read(buffer)
			if n > 0 && losing.Load() {
				return
			}
			if _, wrote := client.Write(buffer[:n]); err != nil || wrote != nil {
				return
			}
		}
	}()
	named := false
	buffer := make([]byte, 64<<10)
	for {
		n, err := client.Read(buffer)
		if loses := s.loses.Load(); loses != nil && bytes.Contains(buffer[:n], []byte(*loses)) {
			named = true
		}
		if named && bytes.Contains(buffer[:n], []byte("commit\x00")) {
			losing.Store(true)
		}
		if _, wrote := server.Write(buffer[:n]); err != nil || wrote != nil {
			break
		}
	}
	if !losing.Load() {
		_ = server.Close()
	}
	<-answered
}

func (s *endSide) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := s.db.Exec(testwait.Context(t), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (s *endSide) holds(t *testing.T, record string) bool {
	t.Helper()
	var stored bool
	if err := s.db.QueryRow(t.Context(), `select exists (select from `+s.ends+` where record = $1)`, record).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func (s *endSide) unreadable(t *testing.T, during func()) {
	t.Helper()
	s.exec(t, `alter table `+s.ends+` rename to away_`+s.ends)
	during()
	s.exec(t, `alter table away_`+s.ends+` rename to `+s.ends)
}

// refusing has the database refuse each new end, and still answer who has ended.
func (s *endSide) refusing(t *testing.T, during func()) {
	t.Helper()
	refusal := refuseEnds(t, s.db, s.onlyWritten, "")
	during()
	s.exec(t, `drop trigger `+refusal+` on `+s.onlyWritten)
}

// refuseEnds has db refuse each new row of table, or those of one record alone, and names the trigger.
func refuseEnds(t *testing.T, db *pgxpool.Pool, table, record string) (trigger string) {
	t.Helper()
	trigger = "refuse_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	when := ""
	if record != "" {
		when = ` when (new.record = '` + record + `')`
	}
	for _, statement := range []string{
		`create function ` + trigger + `() returns trigger language plpgsql as $$ begin raise exception 'a test refuses this write'; end $$`,
		`create trigger ` + trigger + ` before insert on ` + table + ` for each row` + when + ` execute function ` + trigger + `()`,
	} {
		if _, err := db.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return trigger
}

// stalled has each new end wait in the database, while who has ended can be read.
func (s *endSide) stalled(t *testing.T) (holder pgx.Tx, goOn func()) {
	t.Helper()
	holder, err := s.db.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	goOn = func() { _ = holder.Rollback(context.Background()) }
	t.Cleanup(goOn)
	if _, err := holder.Exec(t.Context(), `lock table `+s.onlyWritten+` in exclusive mode`); err != nil {
		t.Fatal(err)
	}
	return holder, goOn
}

type endRouteStand struct {
	*endsStand
	broker, login *endSide
	since         time.Time
}

// newEndRouteStand gives its broker no time at which a test gives up: with one, the limits of the route would not
// end a call whose database stalls.
func newEndRouteStand(t *testing.T, onTwo bool, own ...string) *endRouteStand {
	t.Helper()
	brokerURL := storetest.URL(t)
	broker := newEndSide(t, brokerURL, "service_ends", "service_ends")
	s := &endRouteStand{endsStand: newEndsStandOn(t, broker.address), broker: broker}
	if onTwo {
		s.login = newEndSide(t, storetest.DatabaseURL(t), "nats_ended", "nats_cuts")
		s.env = append(s.env, config.NATSLoginDatabaseVariable+"="+s.login.address)
	} else {
		s.login = newEndSide(t, brokerURL, "nats_ended", "nats_cuts")
	}
	s.env = slices.DeleteFunc(s.env, func(setting string) bool { return strings.HasPrefix(setting, "BROKER_TEST_GIVE_UP=") })
	s.start(t, append(own,
		"BROKER_NATS_SERVICES=operator/-/*=google:"+endOperator+" jsread/-/*="+podAccount+" connection-cut/-/*="+cutBroker,
		"BROKER_NATS_GOOGLE_AUDIENCE="+cutGoogle, config.NATSServerNamesVariable+"=example-hub-0",
		natscred.ServiceTokenFileEnvVar+"="+writeTempFile(t, "nats-token", []byte(s.platformToken(t, cutBroker)+"\n")),
	))
	return s
}

func (s *endsStand) operatorAt(t *testing.T, issued time.Time) string {
	t.Helper()
	claims := s.google.Claims("1234567890", cutGoogle)
	claims["email"], claims["email_verified"] = endOperator, true
	maps.Copy(claims, lifeOf(issued, issued.Add(10*time.Minute)))
	return s.google.Mint(t, s.googleKey, claims)
}

// operator is a token of the operator that no end of a test names.
func (s *endRouteStand) operator(t *testing.T) string {
	t.Helper()
	issued := time.Now().Add(-5 * time.Second)
	if issued.Before(s.since) {
		issued = s.since
		awaitTime(t, issued)
	}
	return s.operatorAt(t, issued)
}

type endCalled struct {
	status int
	text   string
	fields map[string]json.RawMessage
}

func (s *endRouteStand) request(t *testing.T, ctx context.Context, token string, body map[string]string) *http.Request {
	t.Helper()
	text, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+s.brokers[0].Addr+"/v1/nats/ends", bytes.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	return request
}

// call fails the test for an answer that comes later than an ended caller may still act. It counts from
// before the request, which is earlier than the judgement that the bound counts from.
func (s *endRouteStand) call(t *testing.T, token string, body map[string]string) endCalled {
	t.Helper()
	asked := time.Now()
	response, err := brokerHTTP.Do(s.request(t, t.Context(), token, body))
	if err != nil {
		t.Fatalf("the end %v after %s: %v", body, time.Since(asked), err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	took := time.Since(asked)
	if err != nil {
		t.Fatalf("the end %v after %s: %v", body, took, err)
	}
	if took >= cutBound {
		t.Errorf("the end %v was answered after %s, want less than %s", body, took, cutBound)
	}
	got := endCalled{status: response.StatusCode}
	if err := json.Unmarshal(answer, &got.fields); err != nil {
		t.Fatalf("the end %v = %d %s: %v", body, got.status, answer, err)
	}
	_ = json.Unmarshal(got.fields["error"], &got.text)
	t.Logf("the end %v = %d %q after %s", body, got.status, got.text, took.Round(time.Millisecond))
	return got
}

func podOf(record, reason string) map[string]string {
	return map[string]string{"pod_uid": record, "reason": reason}
}

// ends has token end a pod of its own. Text is of the 503, or the code of a refusal, or empty for a 200.
func (s *endRouteStand) ends(t *testing.T, what, token, reason string, status int, text string, atTheBroker, atTheLogin bool) {
	t.Helper()
	pod := uuid.NewString()
	got := s.call(t, token, podOf(pod, reason))
	if got.status != status || got.text != text {
		t.Errorf("%s: the end = %d %q, want %d %q", what, got.status, got.text, status, text)
	}
	s.requireMet(t, what, got)
	if broker, login := s.broker.holds(t, pod), s.login.holds(t, pod); broker != atTheBroker || login != atTheLogin {
		t.Errorf("%s: the end is stored at the broker: %t, and at the login: %t, want %t and %t", what, broker, login, atTheBroker, atTheLogin)
	}
	s.requireActs(t, what, pod, status == http.StatusOK)
}

func (s *endRouteStand) requireMet(t *testing.T, what string, got endCalled) {
	t.Helper()
	confirmed := got.status == http.StatusOK || got.text == hubNotConfirmed
	for _, field := range []string{"launcher_logins", "pane_registrations", "enrollments_ended"} {
		if _, there := got.fields[field]; there != confirmed {
			t.Errorf("%s: the answer %d has %s: %t, want %t", what, got.status, field, there, confirmed)
		}
	}
}

func (s *endRouteStand) requireActs(t *testing.T, what, pod string, stored bool) {
	t.Helper()
	logged := func() []map[string]any {
		return recordsWith(s.brokers[0].Log(), endActLine, map[string]any{"act": "pod_ended", "pod_uid": pod, "by": endOperator})
	}
	if stored {
		testwait.Eventually(t, "the log's line for a stored end", func() bool { return len(logged()) > 0 })
	}
	acts := logged()
	if stored != (len(acts) == 1) || len(acts) > 1 {
		t.Errorf("%s: the log has %d lines for the stored end, want one: %t", what, len(acts), stored)
	}
	for _, act := range acts {
		for _, field := range []string{"launcher_logins", "pane_registrations", "enrollments_ended"} {
			if _, there := act[field]; !there {
				t.Errorf("%s: the log's line %v leaves %s out", what, act, field)
			}
		}
	}
}

func (s *endRouteStand) sides() map[string]*endSide {
	return map[string]*endSide{"the broker's side": s.broker, "the login's side": s.login}
}

func (s *endRouteStand) other(side *endSide) *endSide {
	if side == s.broker {
		return s.login
	}
	return s.broker
}

// operatorEndedAt has one side alone name the operator's tokens of a minute ago.
func (s *endRouteStand) operatorEndedAt(t *testing.T, side *endSide, during func(ended string)) {
	t.Helper()
	now := time.Now()
	side.exec(t, `insert into `+side.ends+` (kind, record, ended_at, reason, ended_by) values ('service', $1, $2, 'example', 'example')`, endOperator, now.Add(-time.Minute))
	during(s.operatorAt(t, now.Add(-2*time.Minute)))
	side.exec(t, `delete from `+side.ends+` where record = $1`, endOperator)
}

func (s *endRouteStand) unconfirmed(missing *endSide) string {
	if missing == s.broker {
		return brokerNotConfirmed
	}
	return hubNotConfirmed
}

func TestTheEndRouteAcrossTwoDatabases(t *testing.T) {
	t.Parallel()
	for name, onTwo := range map[string]bool{"one-database": false, "two-databases": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newEndRouteStand(t, onTwo)
			t.Run("a-caller-that-ended-on-one-side", s.aCallerThatEndedOnOneSide)
			t.Run("a-side-that-cannot-be-read", s.aSideThatCannotBeRead)
			t.Run("a-side-that-refuses-the-write", s.aSideThatRefusesTheWrite)
			t.Run("a-caller-that-goes-away-after-the-first-half", s.aCallerThatGoesAwayAfterTheFirstHalf)
			t.Run("an-end-behind-a-slow-writer", s.anEndBehindASlowWriter)
			if onTwo {
				t.Run("a-lost-answer-to-the-commit", s.aLostAnswerToTheCommit)
				t.Run("the-brokers-database-is-away", s.theBrokersDatabaseIsAway)
			}
			t.Run("an-operator-ends-its-own-account", s.anOperatorEndsItsOwnAccount)
			t.Run("a-caller-that-never-reads-its-answer", s.aCallerThatNeverReadsItsAnswer)
		})
	}
}

// An operator reads the acts since a backup from the log of each copy, and sees by the copy's last line whether one is
// missing.
func TestACopyThatStopsLogsHowManyActLinesItWrote(t *testing.T) {
	t.Parallel()
	for name, outlasts := range map[string]bool{"requests that end within the shutdown": false, "requests that outlast the shutdown": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holdKey, holdPublic := holdKeyText(t)
			settings, until := []string{"BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic}, "broker shutting down"
			if outlasts {
				settings, until = append(settings, "BROKER_TEST_SECOND=50ms"), "broker: shutdown"
			}
			s := newEndRouteStand(t, false, settings...)
			stopping, apiToken := s.brokers[0], accountToken(t, s.cluster, s.key, apiAccount)
			machine := s.googleToken(t, lifeOf(time.Now().Add(-time.Minute), time.Now().Add(59*time.Minute)))
			newLiveBroker(stopping.Addr, proofKey(t)).exchanged(t, signInForm(mintPersonToken(t, s.google, s.googleKey, person, deviceAudience, true, signInDomain), machine, "ada-box"))
			_, listed := newPlainBroker(stopping.Addr).callAs(t, http.MethodGet, "/v1/person-signins?person="+url.QueryEscape(person), apiToken, "", "")
			signIns, _ := listed["signins"].([]any)
			if len(signIns) != 1 {
				t.Fatalf("the sign-ins of %s are %v, want one", person, listed)
			}
			signIn, _ := signIns[0].(map[string]any)
			signedAt := time.Now().UTC().Truncate(time.Microsecond)
			sig, err := signedrecord.Sign(holdKey, signedrecord.HoldRow(1, "released", "", signedAt))
			if err != nil {
				t.Fatal(err)
			}
			if got := s.call(t, s.operator(t), map[string]string{"account": "google:" + poolFleetAccount, "reason": "example"}); got.status != http.StatusOK {
				t.Fatalf("the end of an account = %d %q, want 200", got.status, got.text)
			}

			holder, err := s.broker.db.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			goOn := func() { _ = holder.Rollback(context.Background()) }
			t.Cleanup(goOn)
			if _, err := holder.Exec(t.Context(), `lock table service_ends, person_signins, nats_hold in exclusive mode`); err != nil {
				t.Fatal(err)
			}
			acts := []struct {
				path, token string
				body        map[string]any
			}{
				{"/v1/nats/ends", s.operator(t), map[string]any{"pod_uid": uuid.NewString(), "reason": "example"}},
				{fmt.Sprintf("/v1/person-signins/%v/revoke", signIn["signin_id"]), apiToken, map[string]any{"person": person}},
				{"/v1/nats-hold/restore", s.operator(t), map[string]any{
					"gen": 1, "phase": "released", "hold_id": "", "reason": "example", "signed_at": signedAt.Format(time.RFC3339Nano), "sig": sig,
				}},
			}
			answered := make(chan string, len(acts))
			for _, act := range acts {
				body, err := json.Marshal(act.body)
				if err != nil {
					t.Fatal(err)
				}
				request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+stopping.Addr+act.path, bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "Bearer "+act.token)
				request.Header.Set("Content-Type", "application/json")
				go func() {
					response, err := brokerHTTP.Do(request)
					if err != nil {
						answered <- fmt.Sprintf("%s: %v", act.path, err)
						return
					}
					defer response.Body.Close()
					if response.StatusCode != http.StatusOK {
						text, _ := io.ReadAll(response.Body)
						answered <- fmt.Sprintf("%s: %d %s", act.path, response.StatusCode, text)
						return
					}
					answered <- ""
				}()
			}
			storetest.AwaitLockWaiters(t, s.broker.db, holder, len(acts))
			stopping.Terminate(t)
			stopping.AwaitRecord(t, until, nil)
			goOn()
			for range acts {
				if refused := testwait.Receive(t, "the answer to an act", answered); refused != "" && !outlasts {
					t.Errorf("an act that the stop met: %s, want 200", refused)
				}
			}
			if err := stopping.AwaitExit(t); err != nil {
				t.Fatalf("the copy that stopped: %v\n%s", err, stopping.Log())
			}
			var logged []string
			for line := range strings.Lines(stopping.Log()) {
				record, _ := logRecord(line)
				switch record["message"] {
				case endActLine:
					logged = append(logged, fmt.Sprint(record["act"]))
				case "person sign-in revocation relayed":
					logged = append(logged, "revoked")
				case "broker stopped":
					logged = append(logged, fmt.Sprintf("stopped after %v", record["act_lines"]))
				}
			}
			if outlasts {
				if slices.ContainsFunc(logged, func(line string) bool { return strings.HasPrefix(line, "stopped") }) {
					t.Errorf("a copy that stopped over running requests logged %q, want no line that it stopped", logged)
				}
				return
			}
			if len(logged) == 5 {
				slices.Sort(logged[1:4])
			}
			if want := []string{"account_ended", "hold_changed", "pod_ended", "revoked", "stopped after 4"}; !slices.Equal(logged, want) {
				t.Errorf("the copy logged %q, want %q, the middle three in any order", logged, want)
			}
		})
	}
}

func (s *endRouteStand) aCallerThatEndedOnOneSide(t *testing.T) {
	for name, side := range s.sides() {
		s.operatorEndedAt(t, side, func(ended string) {
			s.ends(t, "a caller that ended on "+name, ended, "example", http.StatusForbidden, "service_ended", false, false)
			s.ends(t, "a newer token beside an end on "+name, s.operator(t), "example", http.StatusOK, "", true, true)
		})
	}
}

func (s *endRouteStand) aSideThatCannotBeRead(t *testing.T) {
	stored := func(t *testing.T, side *endSide, pod string) {
		t.Helper()
		if !side.holds(t, pod) {
			t.Errorf("the end is not stored on the side that serves, %s", side.ends)
		}
	}
	for name, side := range s.sides() {
		serves := s.other(side)
		admitted := func(t *testing.T, what, token string) {
			t.Helper()
			pod := uuid.NewString()
			side.unreadable(t, func() {
				got := s.call(t, token, podOf(pod, "example"))
				if got.status != http.StatusServiceUnavailable || got.text != s.unconfirmed(side) {
					t.Errorf("%s: the end = %d %q, want 503 %q", what, got.status, got.text, s.unconfirmed(side))
				}
				s.requireMet(t, what, got)
				stored(t, serves, pod)
			})
		}
		admitted(t, "a caller that has not ended, without "+name, s.operator(t))
		s.operatorEndedAt(t, side, func(ended string) {
			admitted(t, "a caller that ended on "+name+" alone, which cannot be read", ended)
		})
		s.operatorEndedAt(t, serves, func(ended string) {
			pod := uuid.NewString()
			side.unreadable(t, func() {
				if got := s.call(t, ended, podOf(pod, "example")); got.status != http.StatusForbidden || got.text != "service_ended" || serves.holds(t, pod) {
					t.Errorf("a caller that ended on the side that serves, without %s = %d %q, want 403 service_ended and nothing stored", name, got.status, got.text)
				}
			})
		})
	}
	pod, token := uuid.NewString(), s.operator(t)
	s.broker.unreadable(t, func() {
		s.login.unreadable(t, func() {
			if got := s.call(t, token, podOf(pod, "example")); got.status != http.StatusServiceUnavailable || !strings.Contains(got.text, "read whether the caller's pod or account has ended") {
				t.Errorf("a caller whom nobody can judge = %d %q, want 503 that says so", got.status, got.text)
			}
		})
	})
	if s.broker.holds(t, pod) || s.login.holds(t, pod) {
		t.Error("a caller whom nobody could judge stored an end")
	}
}

func (s *endRouteStand) aSideThatRefusesTheWrite(t *testing.T) {
	s.login.refusing(t, func() {
		s.ends(t, "the login's database refuses the write", s.operator(t), "example", http.StatusServiceUnavailable, hubNotConfirmed, true, false)
	})
	s.broker.refusing(t, func() {
		s.ends(t, "the broker's database refuses the write", s.operator(t), "example", http.StatusServiceUnavailable, brokerNotConfirmed, false, true)
		s.login.refusing(t, func() {
			s.ends(t, "both databases refuse the write", s.operator(t), "example", http.StatusServiceUnavailable, noneConfirmed, false, false)
		})
	})
}

func (s *endRouteStand) aLostAnswerToTheCommit(t *testing.T) {
	const lost = "the answer about this one is lost"
	lose := func(sides ...*endSide) {
		for _, side := range []*endSide{s.broker, s.login} {
			side.loses.Store(nil)
			if slices.Contains(sides, side) {
				side.loses.Store(new(lost))
			}
		}
	}
	defer lose()
	lose(s.broker)
	s.ends(t, "the broker's commit is not answered", s.operator(t), lost, http.StatusServiceUnavailable, brokerNotConfirmed, true, true)
	lose(s.login)
	s.ends(t, "the login's commit is not answered", s.operator(t), lost, http.StatusServiceUnavailable, hubNotConfirmed, true, true)
	lose(s.broker, s.login)
	s.ends(t, "neither commit is answered", s.operator(t), lost, http.StatusServiceUnavailable, noneConfirmed, true, true)
}

func (s *endRouteStand) aCallerThatGoesAwayAfterTheFirstHalf(t *testing.T) {
	holder, goOn := s.login.stalled(t)
	defer goOn()
	pod := uuid.NewString()
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	request, left := s.request(t, ctx, s.operator(t), podOf(pod, "example")), make(chan error, 1)
	go func() {
		response, err := brokerHTTP.Do(request)
		if err == nil {
			_ = response.Body.Close()
			err = fmt.Errorf("the call was answered %d before its caller went away", response.StatusCode)
		} else if ctx.Err() != nil {
			err = nil
		}
		left <- err
	}()
	pid := holder.Conn().PgConn().PID()
	testwait.UntilBeforeAnswer(t, "the login's half to wait", "the end", left, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, s.login.db, pid)
		return waiting, len(waiting) == 1
	})
	leave()
	if err := testwait.Receive(t, "the caller to go away", left); err != nil {
		t.Fatal(err)
	}
	testwait.Pause(500 * time.Millisecond)
	goOn()
	testwait.Eventually(t, "the login's half of an end whose caller went away", func() bool { return s.login.holds(t, pod) })
	testwait.Eventually(t, "the log's line for it", func() bool {
		return len(recordsWith(s.brokers[0].Log(), endActLine, map[string]any{"pod_uid": pod})) == 1
	})
}

func (s *endRouteStand) anEndBehindASlowWriter(t *testing.T) {
	writer, err := s.broker.db.BeginTx(testwait.Context(t), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	pod, token := uuid.NewString(), s.operator(t)
	if err := serviceends.Admit(t.Context(), writer, serviceends.Origin{Pod: pod}); err != nil {
		t.Fatal(err)
	}
	if got := s.call(t, token, podOf(pod, "example")); got.status != http.StatusServiceUnavailable || got.text != brokerNotConfirmed {
		t.Errorf("an end behind a slow writer = %d %q, want 503 %q", got.status, got.text, brokerNotConfirmed)
	}
	if err := writer.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := s.call(t, token, podOf(pod, "example")); got.status != http.StatusOK || !s.broker.holds(t, pod) {
		t.Errorf("the same end after the slow writer = %d %q, want 200 and stored", got.status, got.text)
	}
}

func (s *endRouteStand) anOperatorEndsItsOwnAccount(t *testing.T) {
	own := map[string]string{"account": "google:" + endOperator, "reason": "its token leaked"}
	endItself := func(token string, status int, text string) {
		t.Helper()
		got := s.call(t, token, own)
		if got.status != status || got.text != text {
			t.Errorf("an operator that ends its own account = %d %q, want %d %q", got.status, got.text, status, text)
		}
		s.requireMet(t, "an operator that ends its own account", got)
		s.since = time.Now().Truncate(time.Second).Add(time.Second)
		s.ends(t, "the next call with the same token", token, "example", http.StatusForbidden, "service_ended", false, false)
	}
	endItself(s.operator(t), http.StatusOK, "")
	token := s.operator(t)
	_, goOn := s.login.stalled(t)
	defer goOn()
	endItself(token, http.StatusServiceUnavailable, hubNotConfirmed)
	goOn()
	endItself(s.operator(t), http.StatusOK, "")
	s.ends(t, "a newer token of the operator", s.operator(t), "example", http.StatusOK, "", true, true)
}

func (s *endRouteStand) theBrokersDatabaseIsAway(t *testing.T) {
	if status := s.anOrdinaryRoute(t); status == http.StatusServiceUnavailable {
		t.Fatal("an ordinary route of the operator is refused before the outage, so it says nothing of one")
	}
	s.operatorEndedAt(t, s.broker, func(ended string) {
		for _, stalls := range []bool{false, true} {
			what := fmt.Sprintf("the broker's database is away and stalls: %t", stalls)
			s.broker.door.takeAway(stalls)
			s.ends(t, what, s.operator(t), "example", http.StatusServiceUnavailable, brokerNotConfirmed, false, true)
			s.ends(t, what+", for a caller that ended there", ended, "example", http.StatusServiceUnavailable, brokerNotConfirmed, false, true)
			if !stalls {
				if status := s.anOrdinaryRoute(t); status != http.StatusServiceUnavailable {
					t.Errorf("%s: an ordinary route of the operator = %d, want 503", what, status)
				}
			}
		}
		_, goOn := s.login.stalled(t)
		s.ends(t, "both databases stall", s.operator(t), "example", http.StatusServiceUnavailable, noneConfirmed, false, false)
		goOn()
	})
	s.broker.door.route(s.broker.database)
	testwait.Eventually(t, "the broker's database to serve again", func() bool { return s.anOrdinaryRoute(t) != http.StatusServiceUnavailable })
}

func (s *endRouteStand) anOrdinaryRoute(t *testing.T) int {
	t.Helper()
	status, _ := newPlainBroker(s.brokers[0].Addr).callAs(t, http.MethodGet, "/v1/nats-hold", s.operator(t), "", "")
	return status
}

// aCallerThatNeverReadsItsAnswer reads after its time: what it gets then is what the kernels held, and no end
// of the answer, since the broker has closed the connection.
func (s *endRouteStand) aCallerThatNeverReadsItsAnswer(t *testing.T) {
	const panes, nameSize = 160, 100_000
	s.broker.exec(t, `insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at)
		select $1, pane || repeat('x', $2), 'example', 1, now() + interval '1 hour' from generate_series(1, $3) pane`, "google:"+poolFleetAccount, nameSize, panes)
	s.login.refusing(t, func() {
		conn, err := net.Dial("tcp", s.brokers[0].Addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.(*net.TCPConn).SetReadBuffer(4 << 10)
		request := s.request(t, t.Context(), s.operator(t), map[string]string{"account": "google:" + poolFleetAccount, "reason": "example"})
		asked := time.Now()
		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}
		awaitTime(t, asked.Add(cutBound))
		_ = conn.SetReadDeadline(time.Now().Add(soon))
		response, err := http.ReadResponse(bufio.NewReader(conn), request)
		if err != nil {
			t.Fatalf("the answer that nobody read: %v", err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("the answer that nobody read = %d, want 503", response.StatusCode)
		}
		read, err := io.Copy(io.Discard, response.Body)
		if whole := int64(panes * nameSize); err == nil || read >= whole {
			t.Errorf("a caller read %d bytes of its answer and then %v after its time, want the connection closed before the %d bytes", read, err, whole)
		}
	})
}

func schemaOf(t *testing.T, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query().Get("search_path")
}
