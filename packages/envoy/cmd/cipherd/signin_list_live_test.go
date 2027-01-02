//go:build unix

package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

// signInListBuild keeps the deployed times, and asks a signinendstest.Service.
func signInListBuild() cmdtest.Command {
	return cmdtest.Command{Name: "cipherd-test-signin-list", Flags: []string{"-tags", "cipher_test_time_unit"}}
}

func signInListSettings(address string) []string {
	return []string{
		"BROKER_NATS_SIGNIN_LIST_URL=" + address, "BROKER_NATS_SIGNIN_LIST_SOURCE=example-signin",
		"BROKER_NATS_SIGNIN_LIST_KEYS=k1=" + strings.Repeat("A", 43),
	}
}

func startSignInService(t *testing.T) (service *signinendstest.Service, address string) {
	t.Helper()
	service = signinendstest.New("h1")
	service.Hold, service.Kinds = time.Second, signinlist.Kinds()
	return service, service.Start(t)
}

// listed is somebody whose session an end of kind closes, and another one whose session it leaves. named is the
// record as the service writes it, which keeps the capitals of a person's address.
func (s *rightsStand) listed(t *testing.T, kind string) (holder, other rightHolder, named func(token string) string) {
	t.Helper()
	recordOf := func(token string) string { return s.recordOf(t, kind, token) }
	name := "listed-" + kind
	switch kind {
	case "token", "credential":
		return s.login(t, name, "first-machine"), s.login(t, name, "second-machine"), recordOf
	case "signin":
		holder, other = s.signIn(t, name, "listed-account"), s.signIn(t, name, "listed-account")
		return holder, other, func(string) string {
			return valueOf[string](t, s.cutStand, `select id::text from person_signins where thumbprint = $1`, holder.thumbprint(t))
		}
	case "person":
		holder = s.login(t, name, "first-machine")
		return holder, s.login(t, "beside-"+name, "second-machine"), func(string) string { return strings.ToUpper(holder.person) }
	case "service":
		s.dispatch.SetRow(fleetProject, projectaccesstest.Row{Visibility: "public"})
		s.dispatch.SetMemberKind(fleetPerson, projectaccess.MemberFull)
		holder = rightHolder{rightsStand: s, key: proofKey(t), asks: func(session string) url.Values {
			return machineForm(mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), session)
		}}
		return holder, s.login(t, name, "second-machine"), func(token string) string {
			_, answer := newPlainBroker(s.brokers[0].Addr).introspect(t, token, s.apiToken)
			service, _ := answer["service"].(string)
			if service == "" {
				t.Fatalf("the session acts for no service: %v", answer)
			}
			return service
		}
	}
	t.Fatalf("no session of this test has a record of the kind %q", kind)
	return holder, other, nil
}

func TestAnEndAtTheSignInServiceIsCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	service, address := startSignInService(t)
	s := newRightsStandWith(t, signInListBuild(), func(s *rightsStand) { s.env = append(s.env, signInListSettings(address)...) })
	for _, broker := range s.brokers {
		broker.AwaitRecord(t, signinlist.CountsMessage, nil)
	}
	for _, kind := range signinlist.Kinds() {
		t.Run("a-"+string(kind), func(t *testing.T) {
			t.Parallel()
			holder, other, named := s.listed(t, string(kind))
			session, beside := holder.enters(t, "ses_listed_"+string(kind)), other.enters(t, "ses_beside_listed_"+string(kind))
			record := named(session.token)
			ended := time.Now()
			service.End(kind, record)
			requireCutInTime(t, session.conn, ended, session.name)
			s.requireLogged(t, "session/"+session.name, signinlist.Cause, session.server)
			conn, err := session.signInAt(session.url, session.token)
			session.requireRefused(t, signedIn{conn: conn, err: err}, "by the token that ended")
			const ofTheEnd = `select count(*) from nats_cuts where kind = $1 and lower(record) = lower($2)`
			testwait.WithinPolling(t, soon, 50*time.Millisecond, "the end of the "+string(kind)+" to be finished", func() bool {
				return valueOf[int](t, s.cutStand, ofTheEnd+` and finished_at is not null`, string(kind), record) > 0
			})
			s.requireStays(t, beside.conn, beside.since, beside.name)
			if rows := valueOf[int](t, s.cutStand, ofTheEnd, string(kind), record); rows != 1 {
				t.Errorf("two copies that read the list wrote %d rows of one end, want 1", rows)
			}
			other.enters(t, beside.name)
		})
	}
}

func TestWithoutTheAddressOfASignInServiceNothingOfItRuns(t *testing.T) {
	t.Parallel()
	service, address := startSignInService(t)
	s := newRightsStandWith(t, signInListBuild(), func(*rightsStand) {})
	t.Run("an-end-there-cuts-nothing", func(t *testing.T) {
		t.Parallel()
		login := s.login(t, "unlisted", "first-machine")
		session := login.enters(t, "ses_unlisted")
		service.End("token", s.recordOf(t, "token", session.token))
		if testwait.Holds(cutBound+lookEvery, 50*time.Millisecond, session.conn.IsClosed) {
			t.Error("the connection was cut for an end that no copy reads")
		}
		s.requireStays(t, session.conn, session.since, session.name)
		if requests := service.Requests(); len(requests) != 0 {
			t.Errorf("the sign-in service got the requests %q, want none", requests)
		}
		for _, broker := range s.brokers {
			if series := scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_signin_list_breaks_total"); len(series) != 0 {
				t.Errorf("a copy that reads no list shows %v", series)
			}
		}
	})
	t.Run("a-release-without-a-client-refuses-the-address", func(t *testing.T) {
		t.Parallel()
		env := slices.DeleteFunc(slices.Clone(s.env), func(line string) bool { return strings.HasPrefix(line, "BROKER_TEST_GIVE_UP=") })
		exit, out := startRefusedBroker(t, buildBroker(t), append(env, signInListSettings(address)...))
		refusals := recordsWith(out, "broker: fatal", nil)
		if exit == 0 || len(refusals) != 1 || !strings.Contains(fmt.Sprint(refusals[0]["error"]), errNoSignInClient.Error()) {
			t.Errorf("the start exited %d with %v, want a refusal that says %q", exit, refusals, errNoSignInClient)
		}
	})
}
