//go:build unix

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends"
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
	service.Hold = time.Second
	return service, service.Start(t)
}

func TestAnEndAtTheSignInServiceIsCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	service, address := startSignInService(t)
	s := newRightsStandWith(t, signInListBuild(), func(s *rightsStand) { s.env = append(s.env, signInListSettings(address)...) })
	for _, broker := range s.brokers {
		broker.AwaitRecord(t, signInListCounts, nil)
	}
	for _, kind := range []string{"token", "credential"} {
		t.Run("a-"+kind, func(t *testing.T) {
			t.Parallel()
			login, other := s.login(t, "listed-"+kind, "first-machine"), s.login(t, "listed-"+kind, "second-machine")
			session, beside := login.enters(t, "ses_listed_"+kind), other.enters(t, "ses_beside_listed_"+kind)
			record := s.recordOf(t, kind, session.token)
			s.requireCut(t, kind, signinlist.Cause, func() { service.End(signinends.Kind(kind), record) }, []rightSession{session}, beside)
			if rows := valueOf[int](t, s.cutStand, `select count(*) from nats_cuts where kind = $1 and record = $2`, kind, record); rows != 1 {
				t.Errorf("two copies that read the list wrote %d rows of one end, want 1", rows)
			}
			other.enters(t, "ses_beside_listed_"+kind)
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
