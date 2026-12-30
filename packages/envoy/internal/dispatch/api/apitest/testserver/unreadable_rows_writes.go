//go:build testhooks

package testserver

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (rig *PrivateProjectRig) UnreadableRowSession(session string) apitest.UnreadableRowCaller {
	answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	answer.Session = session
	token := "the broker token of session " + session
	rig.Broker.Says(token, answer)
	return apitest.UnreadableRowCaller{Name: token, Request: UnreadableStatePresenting(rig.Caller, token)}
}

func (rig *PrivateProjectRig) HandlerWithNoGate(t *testing.T, route core.ApiRouteForTest) http.Handler {
	t.Helper()
	route.Sight = core.SightFilteredForTest
	if api.ServerHeldByTheHiddenTargetCheckForTest(rig.Served, route) {
		ids := *route.IDs
		ids.Kind = ""
		route.IDs = &ids
	}
	if api.ServerHeldByTheHiddenTargetCheckForTest(rig.Served, route) {
		t.Fatalf("the hidden-target check still holds %s %s", route.Method, route.Pattern)
	}
	return api.ServerRouteHandlerForTest(rig.Served, route)
}

type UnreadableRowSender struct {
	Rig     *PrivateProjectRig
	Chains  http.Handler
	Missing string
}

func (s *UnreadableRowSender) SendWith(t *testing.T, caller apitest.UnreadableRowCaller, write UnreadableRowWrite, body map[string]any, id string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	var sent any
	if body == nil && caller.Scopeless {
		body = map[string]any{}
	}
	if body != nil {
		named := maps.Clone(body)
		if write.namesSession && caller.NamesSession || caller.Scopeless {
			named["actor"] = map[string]any{"kind": "session", "id": apitest.UnreadableRowSession}
		}
		sent = named
	}
	request := caller.Request(t, write.Method, strings.Replace(write.Path, "{id}", id, 1), sent)
	for name, values := range header {
		request.Header[name] = values
	}
	if s.Chains == nil {
		return s.Rig.Serve(request)
	}
	response := httptest.NewRecorder()
	s.Chains.ServeHTTP(response, request)
	return response
}

func (s *UnreadableRowSender) Send(t *testing.T, caller apitest.UnreadableRowCaller, write UnreadableRowWrite, body map[string]any, id, ifMatch string) *httptest.ResponseRecorder {
	t.Helper()
	header := http.Header{}
	if ifMatch != "" {
		header.Set("If-Match", ifMatch)
	}
	return s.SendWith(t, caller, write, body, id, header)
}

func (s *UnreadableRowSender) NotMissing(t *testing.T, reader apitest.UnreadableRowCaller, write UnreadableRowWrite, row apitest.UnreadableRowSeeded) {
	t.Helper()
	read := s.Send(t, reader, write, write.Body, row.Id, row.IfMatch)
	if status, code, _ := write.MissingAnswer(reader); read.Code == status {
		if got, _ := apitest.UnreadableRowRefusal(read); got == code {
			t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds",
				reader.Name, row.Id, read.Code, strings.TrimSpace(read.Body.String()))
		}
	}
}

func (s *UnreadableRowSender) takenAnswer(t *testing.T, reader apitest.UnreadableRowCaller, write UnreadableRowWrite, row apitest.UnreadableRowSeeded, got *httptest.ResponseRecorder, status int) {
	t.Helper()
	missingStatus, missingCode, _ := write.MissingAnswer(reader)
	if code, _ := apitest.UnreadableRowRefusal(got); got.Code == missingStatus && code == missingCode {
		t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds", reader.Name, row.Id, got.Code, strings.TrimSpace(got.Body.String()))
	} else if got.Code != status {
		t.Errorf("%s, who reads the row %s: %d %s, want %d, the write taken", reader.Name, row.Id, got.Code, strings.TrimSpace(got.Body.String()), status)
	}
}

func (s *UnreadableRowSender) Taken(t *testing.T, reader apitest.UnreadableRowCaller, write UnreadableRowWrite, row apitest.UnreadableRowSeeded, status int) {
	t.Helper()
	s.takenAnswer(t, reader, write, row, s.Send(t, reader, write, write.Body, row.Id, row.IfMatch), status)
}

func (s *UnreadableRowSender) Answers(t *testing.T, caller apitest.UnreadableRowCaller, write UnreadableRowWrite, what string, row apitest.UnreadableRowSeeded, absent, hidden *httptest.ResponseRecorder,
	status int, code, message string) *httptest.ResponseRecorder {
	t.Helper()
	if got, said := apitest.UnreadableRowRefusal(absent); code != "" && (absent.Code != status || got != code || (message != "" && said != message)) {
		t.Errorf("%s, %s, for an id no row holds: %d %s, want %d %s %q",
			caller.Name, what, absent.Code, strings.TrimSpace(absent.Body.String()), status, code, message)
	}
	if want := strings.ReplaceAll(absent.Body.String(), s.Missing, row.Id); hidden.Code != absent.Code || hidden.Body.String() != want {
		t.Errorf("%s, %s: the row %s the caller may not read answers %d %s, and an id no row holds %d %s, want one answer",
			caller.Name, what, row.Id, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
	}
	return hidden
}

func (s *UnreadableRowSender) Pair(t *testing.T, caller apitest.UnreadableRowCaller, write UnreadableRowWrite, what string, body map[string]any, row apitest.UnreadableRowSeeded) *httptest.ResponseRecorder {
	t.Helper()
	status, code, message := write.MissingAnswer(caller)
	return s.Answers(t, caller, write, what, row, s.Send(t, caller, write, body, s.Missing, row.IfMatch), s.Send(t, caller, write, body, row.Id, row.IfMatch),
		status, code, message)
}

func (s *UnreadableRowSender) OrderPair(t *testing.T, caller apitest.UnreadableRowCaller, write UnreadableRowWrite, row apitest.UnreadableRowSeeded) {
	t.Helper()
	s.Answers(t, caller, write, "a request refused its body or its state", row,
		s.Send(t, caller, write, write.Body, s.Missing, row.IfMatch), s.Send(t, caller, write, write.Body, row.Id, row.IfMatch), 0, "", "")
}

func (s *UnreadableRowSender) CheckPair(t *testing.T, caller apitest.UnreadableRowCaller, write UnreadableRowWrite, row apitest.UnreadableRowSeeded) {
	t.Helper()
	tool, target, policy, mapped := write.Check()
	if !mapped {
		return
	}
	if write.namesSession && caller.NamesSession || caller.Scopeless {
		policy["actor"] = map[string]any{"kind": "session", "id": apitest.UnreadableRowSession}
	}
	asking := CapabilityRig{Check: s.Rig.BrokerTokenRig}
	class := apitest.CredentialClass{Name: caller.Name, Request: caller.Request}
	what := caller.Name + ", the capability check of " + tool + " for " + write.Route
	check := func(id string) apitest.Checked {
		targets := map[string]string{target: id}
		if caller.OffRoute {
			return asking.Send(t, class, apitest.CapabilityRequest(class, tool, targets, policy), nil)
		}
		return asking.Ask(t, class, tool, targets, policy)
	}
	hidden, absent := check(row.Id), check(s.Missing)
	if want := strings.ReplaceAll(absent.Response.Body.String(), s.Missing, row.Id); hidden.Response.Body.String() != want {
		t.Errorf("%s: the row %s the caller may not read answers %s, and an id no row holds %s, want one answer but for the id",
			what, row.Id, strings.TrimSpace(hidden.Response.Body.String()), strings.TrimSpace(absent.Response.Body.String()))
	}
	if caller.OffRoute {
		for _, checked := range []apitest.Checked{hidden, absent} {
			apitest.RequireRefused(t, checked.Response, http.StatusUnauthorized, "UNAUTHORIZED")
		}
		return
	}
	if caller.Names == "" && !caller.Delegated {
		for _, answered := range []apitest.Checked{hidden, absent} {
			apitest.RequireUnreadableStep(t, what, answered.Answer, write.Method, write.Path)
		}
		return
	}
	call := s.Send(t, caller, write, write.Body, s.Missing, row.IfMatch)
	for _, answered := range []apitest.Checked{hidden, absent} {
		apitest.RequireDeniedAsItsCall(t, what, answered.Answer, write.Method, write.Path, call)
	}
}

func (s *UnreadableRowSender) ScopeDenial(t *testing.T, caller apitest.UnreadableRowCaller, write UnreadableRowWrite, what, id string) apitest.UnreadableRowDenial {
	t.Helper()
	denial := apitest.UnreadableRowDenial{What: what, Call: s.Send(t, caller, write, write.Body, id, "")}
	if tool, target, policy, mapped := write.Check(); mapped {
		asking := CapabilityRig{Check: s.Rig.BrokerTokenRig}
		step := apitest.OneStep(t, caller.Name+", the capability check of "+tool+" for "+what,
			asking.Ask(t, apitest.CredentialClass{Name: caller.Name, Request: caller.Request}, tool, map[string]string{target: id}, policy).Answer)
		denial.Step = &step
	}
	return denial
}
