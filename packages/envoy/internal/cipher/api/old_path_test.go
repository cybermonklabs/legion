package api_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

const (
	pathEndRoute = "/v1/nats/sessions/" + pathSession + "/end"
	pathEndBody  = `{"reason":"example person says that it may go"}`
	oldPathRoute = "/v1/nats/old-path"
	oldPathBody  = `{"ended":false}`
)

func oldPathCalls() map[string]pathCall {
	return map[string]pathCall{
		"the end of a session":    {http.MethodPost, pathEndRoute, pathEndBody},
		"the old path taken back": {http.MethodPut, oldPathRoute, oldPathBody},
	}
}

func oldPaths() *fakePaths {
	at := time.Date(2026, 1, 2, 5, 4, 5, 0, time.FixedZone("two hours east", 2*60*60))
	return &fakePaths{
		end: func() (time.Time, *sessionpath.ChangeRefused, error) { return at, nil, nil },
		resume: func() (sessionpath.OldPath, error) {
			return sessionpath.OldPath{At: at, By: holdOperatorAccount}, nil
		},
	}
}

func TestTheOperatorEndsASessionAndTakesTheEndOfTheOldPathBack(t *testing.T) {
	t.Parallel()
	store := oldPaths()
	rig := newPathRig(t, store, nil)
	operator := rig.token(t, holdOperatorAccount)
	answeredExactly(t, "the end of a session", rig.call(t, http.MethodPost, pathEndRoute, operator, pathEndBody), http.StatusOK, "",
		`{"session":"`+pathSession+`","path":"ended","ended_at":"2026-01-02T03:04:05Z"}`)
	answeredExactly(t, "the old path taken back", rig.call(t, http.MethodPut, oldPathRoute, operator, oldPathBody), http.StatusOK, "",
		`{"ended":false,"changed_at":"2026-01-02T03:04:05Z","changed_by":"`+holdOperatorAccount+`"}`)
	if len(store.ended) != 1 || store.ended[0] != pathSession || len(store.resumed) != 1 || store.resumed[0] != holdOperatorAccount {
		t.Errorf("the store ended %q and took the end back for %q", store.ended, store.resumed)
	}
	store.resume = func() (sessionpath.OldPath, error) { return sessionpath.OldPath{}, nil }
	answeredExactly(t, "an old path that never ended", rig.call(t, http.MethodPut, oldPathRoute, operator, oldPathBody), http.StatusOK, "", `{"ended":false}`)
}

func TestWhatRefusesTheOperatorsCallsAboutTheOldPath(t *testing.T) {
	t.Parallel()
	refusedBy := func(code, path string) func() (time.Time, *sessionpath.ChangeRefused, error) {
		return func() (time.Time, *sessionpath.ChangeRefused, error) {
			return time.Time{}, &sessionpath.ChangeRefused{Code: code, Changed: sessionpath.Changed{Path: path}}, nil
		}
	}
	end, resume := oldPathCalls()["the end of a session"], oldPathCalls()["the old path taken back"]
	const (
		operatorAlone = `{"error":"not_operator","message":"this request is the operator's alone"}`
		onlyFalse     = `{"error":"invalid","message":"the body is {\"ended\": false}: only the start of a copy of the broker ends the old path"}`
		noReason      = `{"error":"invalid","message":"the end of a session names a reason"}`
	)
	for _, tc := range []struct {
		name, account, body string
		call                pathCall
		end                 func() (time.Time, *sessionpath.ChangeRefused, error)
		configure           func(*api.Deps)
		asks                bool
		status              int
		retryAfter, want    string
	}{
		{name: "the move tool ends a session", account: pathMoverAccount, call: end, status: http.StatusForbidden, want: operatorAlone},
		{name: "the move tool takes the end back", account: pathMoverAccount, call: resume, status: http.StatusForbidden, want: operatorAlone},
		{name: "the move tool with a body that nobody may send", account: pathMoverAccount, call: resume, body: `{"force":true}`, status: http.StatusForbidden, want: operatorAlone},
		{name: "a session on native", call: end, end: refusedBy("other_path", "native"), asks: true, status: http.StatusConflict,
			want: `{"error":"other_path","message":"the session is not on legacy, and only a session on the old path is ended here","path":"native"}`},
		{name: "a session without a path", call: end, end: refusedBy("no_path", "none"), asks: true, status: http.StatusNotFound,
			want: `{"error":"no_path","message":"no path is stored for the session, so there is nothing to end","path":"none"}`},
		{name: "a refusal that the route does not know", call: end, end: refusedBy("example_code", "none"), asks: true, status: http.StatusInternalServerError,
			want: `{"code":"INTERNAL","error":"end the session failed"}`},
		{name: "an end without a reason", call: end, body: `{}`, status: http.StatusBadRequest, want: noReason},
		{name: "an end with an empty reason", call: end, body: `{"reason":" "}`, status: http.StatusBadRequest, want: noReason},
		{name: "a second end of the old path", call: resume, body: `{"ended":true}`, status: http.StatusBadRequest, want: onlyFalse},
		{name: "no word about the old path", call: resume, body: `{}`, status: http.StatusBadRequest, want: onlyFalse},
		{name: "a copy that would end the old path again", call: resume, configure: func(d *api.Deps) { d.SessionPaths.EndsOldPath = true }, status: http.StatusConflict,
			want: `{"error":"setting_is_native","message":"BROKER_NATS_SESSION_PROFILES is native here, so the next start would end the old path again: set it to legacy,native on each copy first"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := oldPaths()
			if tc.end != nil {
				store.end = tc.end
			}
			rig := newPathRig(t, store, tc.configure)
			account, body := holdOperatorAccount, tc.call.body
			if tc.account != "" {
				account = tc.account
			}
			if tc.body != "" {
				body = tc.body
			}
			answeredExactly(t, tc.name, rig.call(t, tc.call.method, tc.call.path, rig.token(t, account), body), tc.status, tc.retryAfter, tc.want)
			if !tc.asks {
				store.requireUntouched(t)
			}
		})
	}
}

func TestTheOldPathIsNotJudgedWhereThePathsCannotBeRead(t *testing.T) {
	t.Parallel()
	const secret = "the store's own words"
	broken := &fakePaths{
		end:    func() (time.Time, *sessionpath.ChangeRefused, error) { return time.Time{}, nil, errors.New(secret) },
		resume: func() (sessionpath.OldPath, error) { return sessionpath.OldPath{}, errors.New(secret) },
	}
	unread, restoring := newPathRig(t, broken, nil), newPathRig(t, oldPaths(), func(d *api.Deps) { d.SessionPaths.Rules.Offer = sessionpath.Restoring })
	for name, call := range oldPathCalls() {
		answeredExactly(t, name+" with no store", unread.call(t, call.method, call.path, unread.token(t, holdOperatorAccount), call.body), http.StatusServiceUnavailable, "5",
			`{"error":"try_again","message":"the broker could not read or store the paths of the sessions: send the same request again after Retry-After"}`)
		answeredExactly(t, name+" during a restore", restoring.call(t, call.method, call.path, restoring.token(t, holdOperatorAccount), call.body), http.StatusServiceUnavailable, "5",
			`{"error":"try_again","message":"a restore of the sessions' paths is not finished: send the same request again after Retry-After"}`)
	}
	restoring.store.requireUntouched(t)
}
