package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheSightJudgePassesAListedPrivacyStoreAsTheGateDoes(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{PrivacyStores: privacyTestStores()}}
	var flagged apiRoute
	for _, route := range served.routes() {
		if route.Method == http.MethodGet && route.Pattern == "/api/v2"+projectPrivacyStatePattern {
			flagged = route
		}
	}
	if !flagged.PrivacyStoresReach {
		t.Fatalf("GET /api/v2%s is not mounted with PrivacyStoresReach", projectPrivacyStatePattern)
	}
	unflagged := flagged
	unflagged.PrivacyStoresReach = false
	for _, row := range []struct {
		name    string
		route   apiRoute
		service string
		passes  bool
	}{
		{"a listed store on a route privacy stores reach", flagged, privacyTestStoreSubject, true},
		{"an unlisted service account on that route", flagged, "system:serviceaccount:stores:unlisted", false},
		{"a listed store on the same route without the flag", unflagged, privacyTestStoreSubject, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := row.service
			request := httptest.NewRequest(http.MethodGet, "/api/v2/projects/HIDDEN/privacy-state", nil)
			request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{},
				resolvedCaller{actor: model.Actor{Service: &service, Credential: serviceAccountCredential}}))
			named, err := served.privacyStoreOf(request)
			if err != nil {
				t.Fatalf("the gate's read of the caller's store: %v", err)
			}
			if gate := row.route.PrivacyStoresReach && named != ""; gate != row.passes {
				t.Fatalf("the gate's privacy-store arm passes the caller: %v, want %v", gate, row.passes)
			}
			caller, err := served.callerOf(request)
			if err != nil {
				t.Fatalf("resolve the caller: %v", err)
			}
			caller.viewer = model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PHASE"}}
			route := row.route
			judged, err := served.judgeSight(context.Background(), unreadTargetQueryer{}, caller,
				&ruleStep{route: &route, path: stepPath{"key": "HIDDEN"}}, nil)
			readsRow := errors.Is(err, errStepTargetUnreadable)
			switch {
			case err != nil && !readsRow:
				t.Fatalf("the judge's sight step: %v", err)
			case judged.refusal != nil || judged.inputRefusal != nil || judged.unreadable || judged.unreadInHandler || judged.atCall != nil:
				t.Fatalf("the judge's sight step answered refusal %v, input refusal %v, unreadable %v, unread in the handler %v, at-call %v",
					judged.refusal, judged.inputRefusal, judged.unreadable, judged.unreadInHandler, judged.atCall)
			case !readsRow && judged.marked == nil:
				t.Fatal("the judge's sight step passed the caller without the context the step goes on with")
			}
			if passes := !readsRow; passes != row.passes {
				t.Errorf("the judge's sight step passes the caller without reading the project's row: %v, want %v, as the gate's arm answers", passes, row.passes)
			}
		})
	}
}
