package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

const movedMePath = "/moved/me"

type dispatchMeStandIn struct {
	mu      sync.Mutex
	asked   []string
	answers map[string]dispatchMeAnswer
}

type dispatchMeAnswer struct {
	status   int
	body     string
	location string
}

func (d *dispatchMeStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	d.mu.Lock()
	d.asked = append(d.asked, r.Method+" "+r.URL.Path+" "+token)
	answer, known := d.answers[token]
	if r.URL.Path == movedMePath {
		answer, known = d.answers[settingsToken], true
	}
	d.mu.Unlock()
	if r.Method != http.MethodGet || (r.URL.Path != "/api/v2/me" && r.URL.Path != movedMePath) || !known {
		answer = dispatchMeAnswer{status: http.StatusUnauthorized, body: `{"code":"UNAUTHORIZED","error":"no credential Dispatch knows"}`}
	}
	if answer.location != "" {
		w.Header().Set("Location", answer.location)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.status)
	_, _ = w.Write([]byte(answer.body))
}

func (d *dispatchMeStandIn) answer(token string, answer dispatchMeAnswer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers[token] = answer
}

func (d *dispatchMeStandIn) calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.asked...)
}

func (d *dispatchMeStandIn) timesAsked(path, token string) int {
	n := 0
	for _, call := range d.calls() {
		if call == "GET "+path+" "+token {
			n++
		}
	}
	return n
}

func meBody(t *testing.T, project any, scopes ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"kind": "agent", "person": "ops@example.com", "session": nil, "service": nil, "project": project,
		"project_scope": nil, "scopes": append([]string{}, scopes...), "cut": nil, "member_kind": "full",
		"sign_in_required": false, "admin": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func meAnswer(t *testing.T, project any, scopes ...string) dispatchMeAnswer {
	t.Helper()
	return dispatchMeAnswer{status: http.StatusOK, body: meBody(t, project, scopes...)}
}

const (
	settingsToken           = "dsp_settings_token"
	ownProjectSettingsToken = "dsp_own_project_settings_token"
	personToken             = "dsp_person_token"
	otherProjectToken       = "dsp_other_project_settings_token"
	wrongTypeToken          = "dsp_wrong_type_token"
	nullScopeToken          = "dsp_null_scope_token"
	numberScopeToken        = "dsp_number_scope_token"
	notJSONToken            = "dsp_not_json_token"
	revokedToken            = "dsp_revoked_token"
	forbiddenToken          = "dsp_forbidden_token"
	createdToken            = "dsp_created_token"
	redirectedToken         = "dsp_redirected_token"
)

const opsPerson = "ops@example.com"

type settingsPauseHarness struct {
	*pauseHarness
	dispatch  *dispatchMeStandIn
	serverLog *testlog.Buffer
}

func newSettingsPauseHarness(t *testing.T) *settingsPauseHarness {
	t.Helper()
	standIn := &dispatchMeStandIn{answers: map[string]dispatchMeAnswer{
		settingsToken:           meAnswer(t, nil, "person", "settings"),
		ownProjectSettingsToken: meAnswer(t, testDispatchProject, "settings"),
		personToken:             meAnswer(t, nil, "person", "approve", "p0", "issue-create"),
		otherProjectToken:       meAnswer(t, otherProjectToken, "person", "settings"),
		wrongTypeToken:          {status: http.StatusOK, body: `{"kind":"agent","person":"ops@example.com","project":null,"scopes":"settings"}`},
		nullScopeToken:          {status: http.StatusOK, body: `{"kind":"agent","person":"ops@example.com","project":null,"scopes":["settings",null]}`},
		numberScopeToken:        {status: http.StatusOK, body: `{"kind":"agent","person":"ops@example.com","project":null,"scopes":["settings",7]}`},
		notJSONToken:            {status: http.StatusOK, body: `settings`},
		revokedToken:            {status: http.StatusUnauthorized, body: `{"code":"UNAUTHORIZED","error":"the token is revoked"}`},
		forbiddenToken:          {status: http.StatusForbidden, body: `{"code":"FORBIDDEN","error":"the token may not read this"}`},
		createdToken:            {status: http.StatusCreated, body: meBody(t, nil, "person", "settings")},
		redirectedToken:         {status: http.StatusFound, location: movedMePath},
	}}
	server := httptest.NewServer(standIn)
	t.Cleanup(server.Close)
	h := &settingsPauseHarness{pauseHarness: newPauseHarness(t), dispatch: standIn, serverLog: &testlog.Buffer{}}
	h.serveAt(server.URL)
	return h
}

func (h *settingsPauseHarness) serveAt(dispatchURL string) {
	h.t.Helper()
	opts := h.pauseOptions(h.svc)
	opts.DispatchURL = dispatchURL
	opts.Log = slog.New(slog.NewJSONHandler(h.serverLog, nil))
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
}

func tokenHeader(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

func (h *settingsPauseHarness) wantNothingPaused(what string) {
	h.t.Helper()
	if n := h.pauseCount(); n != 0 {
		h.t.Fatalf("%s left %d pauses, want none", what, n)
	}
	if _, open := h.svc.Paused(); open {
		h.t.Fatalf("%s set the pause flag", what)
	}
}

func (h *settingsPauseHarness) wantStillPaused(what string, pause int64) {
	h.t.Helper()
	if id, open := h.svc.Paused(); !open || id != pause {
		h.t.Fatalf("%s ended the pause: the flag reads %d, %t, want pause %d", what, id, open, pause)
	}
}

func (h *settingsPauseHarness) wantAsked(token string, times int) {
	h.t.Helper()
	if got := h.dispatch.timesAsked("/api/v2/me", token); got != times {
		h.t.Fatalf("the daemon asked Dispatch about %s %d times, want %d; it asked %q", token, got, times, h.dispatch.calls())
	}
}

func (h *settingsPauseHarness) wantLogWithout(what ...string) {
	h.t.Helper()
	for _, secret := range what {
		if strings.Contains(h.serverLog.String(), secret) {
			h.t.Fatalf("the daemon's log holds %q: %s", secret, h.serverLog)
		}
	}
}

func TestPauseWithADispatchSettingsToken(t *testing.T) {
	t.Parallel()
	operator := PauseActorView{Kind: "operator"}
	controller := PauseActorView{Kind: "controller", Session: "ses_controller"}

	t.Run("a token Dispatch says holds settings pauses the project, holds launches, and resumes it", func(t *testing.T) {
		h := newSettingsPauseHarness(t)

		const reason = "the Envoy hub is full"
		began := beganPause(t, h.pauseOK(controllerPauseRoute, map[string]string{"reason": reason}, tokenHeader(settingsToken)))
		if began.ID == 0 || began.By != operator || began.Reason != reason || began.EndedAt != nil {
			t.Fatalf("the settings token's pause = %+v, want an open pause by the operator for %q", began, reason)
		}
		h.wantAsked(settingsToken, 1)
		h.wantStillPaused("the settings token's pause", began.ID)

		spawned, err := claim.NewToken(testProject, "LEGION-212", claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		failure := h.pauseRefused("/legion/v1/operator/claims",
			SpawnRequest{Tree: "LEGION-212", Issue: "LEGION-212", Role: claim.RoleArchitect, Task: "Plan it."}, bearer,
			http.StatusConflict, "PROJECT_PAUSED")
		if failure.Pause == nil || failure.Pause.ID != began.ID {
			t.Fatalf("a spawn under the settings token's pause refused %+v, want it to name pause %d", failure, began.ID)
		}
		if _, made := h.supervisor.Machine(spawned); made {
			t.Fatalf("the spawn under the settings token's pause launched %s", spawned)
		}

		var resumed ProjectResumeResponse
		decodeInto(t, h.pauseOK(controllerResumeRoute, "{}", tokenHeader(settingsToken)), &resumed)
		if resumed.Pause.ID != began.ID || resumed.Pause.EndedBy == nil || *resumed.Pause.EndedBy != operator {
			t.Fatalf("the settings token's resume answered %+v, want pause %d ended by the operator", resumed.Pause, began.ID)
		}
		if _, open := h.svc.Paused(); open {
			t.Fatal("the flag still reads a pause after the settings token's resume")
		}
		h.wantAsked(settingsToken, 2)
		h.wantActs(1, 1, "operator", "")
		h.wantLogWithout(settingsToken, opsPerson)
	})

	t.Run("a settings token limited to the daemon's own project pauses and resumes it", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		began := beganPause(t, h.pauseOK(controllerPauseRoute, map[string]string{"reason": "an outage"}, tokenHeader(ownProjectSettingsToken)))
		h.pauseOK(controllerResumeRoute, "{}", tokenHeader(ownProjectSettingsToken))
		if last, found, err := h.svc.LastEndedPause(h.ctx); err != nil || !found || last.ID != began.ID {
			t.Fatalf("the last ended pause is %+v, %t (%v), want pause %d", last, found, err, began.ID)
		}
	})

	t.Run("a token Dispatch does not verify as holding settings for this project pauses and resumes nothing", func(t *testing.T) {
		refusals := []struct {
			token  string
			status int
			code   string
		}{
			{personToken, http.StatusForbidden, "SETTINGS_SCOPE_REQUIRED"},
			{otherProjectToken, http.StatusForbidden, "SETTINGS_SCOPE_REQUIRED"},
			{revokedToken, http.StatusForbidden, "DISPATCH_TOKEN_REFUSED"},
			{forbiddenToken, http.StatusForbidden, "DISPATCH_TOKEN_REFUSED"},
			{"dsp_unknown_token", http.StatusForbidden, "DISPATCH_TOKEN_REFUSED"},
			{wrongTypeToken, http.StatusBadGateway, "DISPATCH_UNVERIFIED"},
			{nullScopeToken, http.StatusBadGateway, "DISPATCH_UNVERIFIED"},
			{numberScopeToken, http.StatusBadGateway, "DISPATCH_UNVERIFIED"},
			{notJSONToken, http.StatusBadGateway, "DISPATCH_UNVERIFIED"},
			{createdToken, http.StatusBadGateway, "DISPATCH_UNVERIFIED"},
			{redirectedToken, http.StatusBadGateway, "DISPATCH_UNVERIFIED"},
		}
		for _, refused := range refusals {
			t.Run(refused.token, func(t *testing.T) {
				h := newSettingsPauseHarness(t)
				failure := h.pauseRefused(controllerPauseRoute, map[string]string{"reason": "an outage"}, tokenHeader(refused.token),
					refused.status, refused.code)
				if strings.Contains(failure.Error, refused.token) || strings.Contains(failure.Error, opsPerson) {
					t.Fatalf("the refusal of %s repeats the token or the person Dispatch named: %+v", refused.token, failure)
				}
				h.wantAsked(refused.token, 1)
				h.wantNothingPaused("a pause with " + refused.token)

				began := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "the operator's outage"}, bearer))
				h.pauseRefused(controllerResumeRoute, "{}", tokenHeader(refused.token), refused.status, refused.code)
				h.wantAsked(refused.token, 2)
				h.wantStillPaused("a resume with "+refused.token, began.ID)
				h.wantActs(1, 0, "", "")
				if moved := h.dispatch.timesAsked(movedMePath, refused.token); moved != 0 {
					t.Fatalf("the daemon followed Dispatch's redirect %d times, want none", moved)
				}
				h.wantLogWithout(refused.token, opsPerson)
			})
		}
	})

	t.Run("a resume asks Dispatch about its own token, not the pause's", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		began := beganPause(t, h.pauseOK(controllerPauseRoute, map[string]string{"reason": "an outage"}, tokenHeader(settingsToken)))

		h.pauseRefused(controllerResumeRoute, "{}", tokenHeader(personToken), http.StatusForbidden, "SETTINGS_SCOPE_REQUIRED")
		h.wantStillPaused("a resume with a token that lacks settings", began.ID)

		h.dispatch.answer(settingsToken, dispatchMeAnswer{status: http.StatusUnauthorized, body: `{"code":"UNAUTHORIZED","error":"the token is revoked"}`})
		h.pauseRefused(controllerResumeRoute, "{}", tokenHeader(settingsToken), http.StatusForbidden, "DISPATCH_TOKEN_REFUSED")
		h.wantStillPaused("a resume with the pause's token after Dispatch revoked it", began.ID)
		h.wantAsked(settingsToken, 2)
		h.wantActs(1, 0, "", "")
	})

	t.Run("an unreachable Dispatch pauses and resumes nothing", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		gone := httptest.NewServer(http.NotFoundHandler())
		gone.Close()
		h.serveAt(gone.URL)
		h.pauseRefused(controllerPauseRoute, map[string]string{"reason": "an outage"}, tokenHeader(settingsToken),
			http.StatusBadGateway, "DISPATCH_UNVERIFIED")
		h.wantNothingPaused("a pause while Dispatch is unreachable")

		began := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "the operator's outage"}, bearer))
		h.pauseRefused(controllerResumeRoute, "{}", tokenHeader(settingsToken), http.StatusBadGateway, "DISPATCH_UNVERIFIED")
		h.wantStillPaused("a resume while Dispatch is unreachable", began.ID)
	})

	t.Run("a Dispatch that takes the request and does not answer pauses nothing, and the daemon answers before it would", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		late := []byte(meBody(t, nil, "person", "settings"))
		release := make(chan struct{})
		silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
				return
			case <-release:
				return
			case <-time.After(40 * time.Second):
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(late)
		}))
		t.Cleanup(silent.Close)
		t.Cleanup(func() { close(release) })
		h.serveAt(silent.URL)

		h.pauseRefused(controllerPauseRoute, map[string]string{"reason": "an outage"}, tokenHeader(settingsToken),
			http.StatusBadGateway, "DISPATCH_UNVERIFIED")
		h.wantNothingPaused("a pause while Dispatch holds the request")
	})

	t.Run("a body that names grantId takes the controller's path whatever its value", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		for _, body := range []string{`{"grantId":"","reason":"an outage"}`, `{"grantId":null,"reason":"an outage"}`} {
			h.pauseRefused(controllerPauseRoute, body, tokenHeader(settingsToken), http.StatusBadRequest, "MISSING_FIELD")
			h.wantNothingPaused("a pause with " + body)
		}
		began := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "the operator's outage"}, bearer))
		for _, body := range []string{`{"grantId":""}`, `{"grantId":null}`} {
			h.pauseRefused(controllerResumeRoute, body, tokenHeader(settingsToken), http.StatusBadRequest, "MISSING_FIELD")
			h.wantStillPaused("a resume with "+body, began.ID)
		}
		if calls := h.dispatch.calls(); len(calls) != 0 {
			t.Fatalf("a body that names grantId asked Dispatch %q, want no call", calls)
		}
	})

	t.Run("the controller's grant still pauses and resumes without asking Dispatch", func(t *testing.T) {
		h := newSettingsPauseHarness(t)
		grant := h.controllerSession()
		began := beganPause(t, h.pauseOK(controllerPauseRoute, ProjectPauseRequest{GrantID: grant, Reason: "a provider outage"}, tokenHeader(personToken)))
		if began.By != controller {
			t.Fatalf("the controller's pause beside a bearer = %+v, want it the controller's", began)
		}
		var resumed ProjectResumeResponse
		decodeInto(t, h.pauseOK(controllerResumeRoute, ProjectResumeRequest{GrantID: grant}, nil), &resumed)
		if resumed.Pause.EndedBy == nil || *resumed.Pause.EndedBy != controller {
			t.Fatalf("the controller's resume answered %+v, want it ended by the controller", resumed.Pause)
		}
		if calls := h.dispatch.calls(); len(calls) != 0 {
			t.Fatalf("the controller's grant asked Dispatch %q, want no call", calls)
		}
		h.pauseRefused(controllerPauseRoute, map[string]string{"reason": "no grant and no token"}, nil, http.StatusBadRequest, "MISSING_FIELD")
	})
}

func TestPauseReadsDispatchsAnswerAboutTheTokenStrictly(t *testing.T) {
	t.Parallel()
	const token = "dsp_strict_token"
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{name: "a project named twice", status: http.StatusBadGateway, code: dispatchUnverified,
			body: `{"kind":"agent","project":"OTHER","project":null,"scopes":["settings"]}`},
		{name: "scopes under another case", status: http.StatusBadGateway, code: dispatchUnverified,
			body: `{"kind":"agent","project":null,"Scopes":["settings"]}`},
		{name: "a kind Dispatch does not declare", status: http.StatusBadGateway, code: dispatchUnverified,
			body: `{"kind":"robot","project":null,"scopes":["settings"]}`},
		{name: "no scopes", status: http.StatusBadGateway, code: dispatchUnverified,
			body: `{"kind":"agent","project":null}`},
		{name: "null scopes", status: http.StatusBadGateway, code: dispatchUnverified,
			body: `{"kind":"agent","project":null,"scopes":null}`},
		{name: "origins that are not a list of strings", status: http.StatusBadGateway, code: dispatchUnverified,
			body: `{"kind":"agent","project":null,"scopes":["settings"],"origins":"https://dispatch.example"}`},
		{name: "a project_lost that is not a boolean", status: http.StatusBadGateway, code: dispatchUnverified,
			body: `{"kind":"agent","project":null,"project_lost":"yes","scopes":["settings"]}`},
		{name: "a project the token was held to and lost", status: http.StatusForbidden, code: settingsScopeRequired,
			body: `{"kind":"agent","project":null,"project_lost":true,"scopes":["settings"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSettingsPauseHarness(t)
			h.dispatch.answer(token, dispatchMeAnswer{status: http.StatusOK, body: tc.body})
			h.pauseRefused(controllerPauseRoute, map[string]string{"reason": "an outage"}, tokenHeader(token), tc.status, tc.code)
			h.wantNothingPaused(tc.name)
		})
	}

	t.Run("an answer without the optional fields, or with a field Dispatch added later, pauses", func(t *testing.T) {
		for _, body := range []string{
			`{"kind":"user","project":null,"scopes":["settings"]}`,
			`{"kind":"agent","project":null,"project_lost":false,"scopes":["settings"],"origins":[],"added_later":{"any":1}}`,
		} {
			h := newSettingsPauseHarness(t)
			h.dispatch.answer(token, dispatchMeAnswer{status: http.StatusOK, body: body})
			began := beganPause(t, h.pauseOK(controllerPauseRoute, map[string]string{"reason": "an outage"}, tokenHeader(token)))
			h.wantStillPaused(body, began.ID)
		}
	})
}
