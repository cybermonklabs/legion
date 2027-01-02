package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/cipherfake"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
)

// operator is the person of a trade whose subject no account lists.
const operator = "fake-broker-operator@example.com"

const tradedLifetime = time.Hour

type program struct {
	*http.ServeMux
	settings
	broker *cipherfake.Broker
	log    io.Writer

	mu sync.Mutex
	sessions
	enrollments
}

func newProgram(read settings, log io.Writer) *program {
	p := &program{
		ServeMux: http.NewServeMux(), settings: read, broker: cipherfake.New(), log: log,
		sessions: noSessions(), enrollments: noEnrollments(),
	}
	p.broker.ExchangeWith(p.trade)
	p.Handle("/", p.broker)
	p.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, done) })

	p.HandleFunc("PUT /__fixture/pending", put(func(rows []cipherfake.PendingRow) { p.broker.SetPending(rows...) }))
	p.HandleFunc("PUT /__fixture/grants", put(func(rows []cipherfake.GrantRow) { p.broker.SetGrants(rows...) }))
	p.HandleFunc("PUT /__fixture/launcher-credentials", put(func(rows []cipherfake.LauncherCredentialRow) { p.broker.SetLauncherCredentials(rows...) }))
	p.HandleFunc("PUT /__fixture/machine-logins", put(func(logins []cipherfake.MachineLogin) { p.broker.SetMachineLogins(logins...) }))
	p.HandleFunc("PUT /__fixture/signins", put(func(rows []cipherfake.SignInRow) { p.broker.SetSignIns(rows...) }))
	p.HandleFunc("PUT /__fixture/device-grant", put(func(grant struct {
		Served bool `json:"served"`
	}) {
		p.broker.ServeDeviceGrant(grant.Served)
	}))
	p.HandleFunc("PUT /__fixture/reset", p.reset)
	p.HandleFunc("GET /__fixture/decisions", p.decisions)

	for pattern, answer := range map[string]func(*http.Request) (reply, error){
		"POST /v1/oauth/exchange/pane-sessions":         p.registerPane,
		"POST /v1/oauth/exchange/pane-sessions/release": p.releasePane,
		"POST /v1/launcher-credentials/token":           p.tokenLogin,
		"POST /v1/enrollments":                          p.enroll,
		"POST /v1/enrollments/carried":                  p.carried,
		"GET /v1/enrollments/self":                      p.self,
		"DELETE /v1/enrollments/{id}":                   p.endEnrollment,
		"POST /v1/enrollments/{id}/renew":               p.renew,
	} {
		p.HandleFunc(pattern, p.answerWith(answer))
	}
	if read.exchangeAudience != "" {
		p.HandleFunc("POST /v1/oauth/exchange/pod-sessions", p.answerWith(p.registerPod))
		p.HandleFunc("POST /v1/oauth/exchange/pod-sessions/release", p.answerWith(p.releasePods))
	}
	return p
}

var done = map[string]bool{"ok": true}

func put[T any](set func(T)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var rows T
		if err := json.NewDecoder(r.Body).Decode(&rows); err != nil {
			writeRefusal(w, refuse(http.StatusBadRequest, "INVALID_FIXTURE", err.Error()))
			return
		}
		set(rows)
		writeJSON(w, http.StatusOK, done)
	}
}

func (p *program) reset(w http.ResponseWriter, _ *http.Request) {
	p.broker.Reset()
	p.mu.Lock()
	p.sessions, p.enrollments = noSessions(), noEnrollments()
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, done)
}

type decision struct {
	Action        string    `json:"action"`
	BrowserHeader *string   `json:"browserHeader"`
	RecordID      string    `json:"recordId"`
	Scopes        *[]string `json:"scopes"`
}

func (p *program) decisions(w http.ResponseWriter, _ *http.Request) {
	sent := []decision{}
	for _, one := range p.broker.Decisions() {
		row := decision{Action: one.Action, RecordID: one.RecordID, Scopes: one.Request.Scopes}
		if one.BrowserHeader != "" {
			row.BrowserHeader = &one.BrowserHeader
		}
		sent = append(sent, row)
	}
	writeJSON(w, http.StatusOK, sent)
}

// reply is a route's answer: a 200 where status is 0.
type reply struct {
	status int
	body   any
}

func ok(body any) (reply, error) { return reply{body: body}, nil }

type refusal struct {
	status  int
	code    string
	message string
}

func (r *refusal) Error() string { return r.code + ": " + r.message }

func refuse(status int, code, message string) *refusal {
	return &refusal{status: status, code: code, message: message}
}

func (p *program) answerWith(answer func(*http.Request) (reply, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		answered, err := answer(r)
		p.mu.Unlock()
		var refused *refusal
		switch {
		case errors.As(err, &refused):
			writeRefusal(w, refused)
		case answered.status == http.StatusNoContent:
			w.WriteHeader(http.StatusNoContent)
		case answered.status == 0:
			writeJSON(w, http.StatusOK, answered.body)
		default:
			writeJSON(w, answered.status, answered.body)
		}
	}
}

func writeRefusal(w http.ResponseWriter, refused *refusal) {
	writeJSON(w, refused.status, cipherwire.Refusal{Code: refused.code, Error: refused.message, AnswerID: uuid.NewString()})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// strictly reads r's body, which has no member that body has not.
func strictly(r *http.Request, body any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(body)
}

func (p *program) logf(format string, values ...any) {
	fmt.Fprintf(p.log, "fake broker: "+format+"\n", values...)
}

func bearerOf(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}

func urlOf(r *http.Request) string { return originOf(r) + r.URL.Path }

func originOf(r *http.Request) string {
	if r.TLS != nil {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

func (p *program) trade(trade cipherfake.Trade) (cipherfake.Token, *cipherfake.OAuthError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	form := trade.Form
	switch form.Get("subject_token_type") {
	case paneSessionType:
		if refused := p.refusePane(trade); refused != nil {
			return cipherfake.Token{}, refused
		}
	case cipheroauth.SubjectTokenTypeKubernetes:
		if p.exchangeAudience != "" {
			return p.tradePod(trade)
		}
	}
	session := form.Get("session")
	if session == "" {
		return cipherfake.Token{}, noSession()
	}
	token := cipherfake.Token{
		Person: operator, Session: session, ProjectScope: cipheroauth.ProjectScopeNamed, ExpiresAt: time.Now().Add(tradedLifetime).Unix(),
	}
	if project, isDaemon := strings.CutPrefix(session, cipheroauth.LegionDaemonSessionPrefix); isDaemon {
		token.Projects, token.Scope = []string{project}, cipheroauth.ScopeLegionStatus
	}
	return token, nil
}

func noSession() *cipherfake.OAuthError {
	return &cipherfake.OAuthError{Error: "invalid_request", Description: "the trade names no session"}
}
