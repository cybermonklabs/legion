package projectaccess_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func loginOf(session string, projects ...string) oauthwire.IssuedLogin {
	return oauthwire.IssuedLogin{Session: session, Person: "ada@example.com", Projects: projects, ProjectScope: oauthwire.ProjectScopeNamed}
}

type loginsRig struct {
	dispatch *projectaccesstest.Logins
	clock    *clocktest.Fake
	logins   *projectaccess.Logins
}

func newLoginsRig(t *testing.T) *loginsRig {
	t.Helper()
	r := &loginsRig{dispatch: projectaccesstest.NewLogins(t), clock: clocktest.New(time.Date(2027, 1, 2, 4, 0, 0, 0, time.UTC))}
	r.logins = projectaccess.NewLogins(r.clock, projectaccess.New(r.dispatch.URL, r.dispatch.Account, nil))
	return r
}

func (r *loginsRig) wantAsked(t *testing.T, when string, want int) {
	t.Helper()
	if got := r.dispatch.Asked(); got != want {
		t.Errorf("%s, Dispatch was asked %d times, want %d", when, got, want)
	}
}

func (r *loginsRig) wantRecorded(t *testing.T, when string, want ...oauthwire.IssuedLogin) {
	t.Helper()
	var got []oauthwire.IssuedLogin
	testwait.Eventually(t, "Dispatch to have the logins "+when, func() bool {
		got = r.dispatch.Recorded()
		return len(got) >= len(want)
	})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s, Dispatch has the logins %+v, want %+v", when, got, want)
	}
}

func (r *loginsRig) tellAgain(t *testing.T) {
	t.Helper()
	next := r.clock.Now().Add(projectaccess.LoginTellAgain)
	r.clock.AwaitArmedAt(t, "the next try", next)
	r.clock.Set(next)
}

func answers(status int) func(oauthwire.IssuedLogin) int {
	return func(oauthwire.IssuedLogin) int { return status }
}

func TestALoginIsToldOnceAndAgainWhenItNamesAnotherProject(t *testing.T) {
	t.Parallel()
	r := newLoginsRig(t)
	for range 2 {
		r.logins.Tell(t.Context(), loginOf("s-ada", "VAULT"))
	}
	r.logins.Tell(t.Context(), loginOf("s-ada", "OPEN", "VAULT"))
	r.wantRecorded(t, "after a login, its renewal and one of another list", loginOf("s-ada", "VAULT"), loginOf("s-ada", "OPEN", "VAULT"))
}

func TestALoginThatDispatchDoesNotRecordIsToldAgainAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{
		"a Dispatch that is down":                      http.StatusServiceUnavailable,
		"an older Dispatch without the route":          http.StatusNotFound,
		"a Dispatch that refuses the broker's account": http.StatusForbidden,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLoginsRig(t)
			r.dispatch.Answers(answers(status))
			first, second, third := loginOf("s-first", "VAULT"), loginOf("s-second", "VAULT"), loginOf("s-third", "VAULT")
			r.logins.Tell(t.Context(), first)
			r.wantAsked(t, "after the first login", 1)
			r.logins.Tell(t.Context(), second)
			r.logins.Tell(t.Context(), second)
			r.wantAsked(t, "after two logins more, which wait for nothing", 1)
			r.tellAgain(t)
			testwait.Eventually(t, "the broker to try again", func() bool { return r.dispatch.Asked() == 2 })
			r.clock.AwaitArmedAt(t, "the try after that", r.clock.Now().Add(projectaccess.LoginTellAgain))
			r.dispatch.Answers(nil)
			r.tellAgain(t)
			r.wantRecorded(t, "once it records again", second, first)
			r.logins.Tell(t.Context(), third)
			r.logins.Tell(t.Context(), first)
			r.wantRecorded(t, "after the outage", second, first, third)
		})
	}
}

func TestASilentDispatchKeepsALoginForOneSecondAlone(t *testing.T) {
	t.Parallel()
	r := newLoginsRig(t)
	r.dispatch.Answers(answers(0))
	start := r.clock.Now()
	told := make(chan struct{})
	go func() {
		defer close(told)
		r.logins.Tell(context.Background(), loginOf("s-ada", "VAULT"))
	}()
	r.clock.AwaitArmedAt(t, "the end of the wait", start.Add(time.Second))
	r.clock.Set(start.Add(time.Second))
	testwait.Receive(t, "the login to go on", told)
	r.dispatch.Answers(nil)
	r.tellAgain(t)
	r.wantRecorded(t, "after the silence", loginOf("s-ada", "VAULT"))
}

func TestALoginThatDispatchKeepsRefusingHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"as one that it never takes": http.StatusBadRequest, "as one that it could take": http.StatusInternalServerError} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLoginsRig(t)
			r.dispatch.Answers(func(login oauthwire.IssuedLogin) int {
				if login.Session == "s-refused" {
					return status
				}
				return http.StatusNoContent
			})
			r.logins.Tell(t.Context(), loginOf("s-refused", "VAULT"))
			r.logins.Tell(t.Context(), loginOf("s-ada", "VAULT"))
			if status == http.StatusInternalServerError {
				r.tellAgain(t)
				testwait.Eventually(t, "the refused one to be tried again", func() bool { return r.dispatch.Asked() == 2 })
				r.tellAgain(t)
			}
			r.wantRecorded(t, "beside the refused one", loginOf("s-ada", "VAULT"))
		})
	}
}

func TestALoginThatDispatchKeepsRefusingIsGivenUpAfterAnHour(t *testing.T) {
	t.Parallel()
	r := newLoginsRig(t)
	start := r.clock.Now()
	r.dispatch.Answers(func(login oauthwire.IssuedLogin) int {
		if login.Session == "s-refused" {
			return http.StatusInternalServerError
		}
		return http.StatusNoContent
	})
	r.logins.Tell(t.Context(), loginOf("s-refused", "VAULT"))
	r.clock.AwaitArmedAt(t, "the next try", start.Add(projectaccess.LoginTellAgain))
	r.clock.Set(start.Add(time.Hour))
	later := 0
	testwait.Eventually(t, "a later login to be told before it is handed out, as with none behind", func() bool {
		later++
		login := loginOf(fmt.Sprintf("s-later-%d", later), "VAULT")
		r.logins.Tell(t.Context(), login)
		if recorded := r.dispatch.Recorded(); len(recorded) > 0 && reflect.DeepEqual(recorded[len(recorded)-1], login) {
			return true
		}
		r.clock.Advance(projectaccess.LoginTellAgain)
		return false
	})
}

func TestALoginWhoseCallerHasGoneIsToldAtItsNextOne(t *testing.T) {
	t.Parallel()
	r := newLoginsRig(t)
	gone, leave := context.WithCancel(t.Context())
	leave()
	r.logins.Tell(gone, loginOf("s-ada", "VAULT"))
	r.wantAsked(t, "for a caller that has gone", 0)
	r.logins.Tell(t.Context(), loginOf("s-ada", "VAULT"))
	r.wantRecorded(t, "at the next login", loginOf("s-ada", "VAULT"))
}
