package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/cybermonklabs/legion/internal/fold"
	"github.com/cybermonklabs/legion/packages/envoy/cipherfake"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
)

const (
	paneSessionType = "urn:envoy:params:oauth:token-type:pane-session"

	// podSessionPrefix starts the name of a person's pod's session, which no caller gives itself.
	podSessionPrefix = "pod/"

	registrationLifetime = 24 * time.Hour
	maxAccountLifetime   = time.Hour + time.Minute
	maxReleased          = 4096
	maxSessionBytes      = 200
)

var thumbprintForm = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// sessions are the names that a trade may ask for. A name belongs to whoever registered it first,
// also after its registration ends.
type sessions struct {
	panes       map[paneKey]*registration
	panePersons map[string]string
	pods        map[podKey]*registration
	podHolders  map[string]string
}

type paneKey struct {
	machine, session string
}

type podKey struct {
	uid, session string
}

type registration struct {
	registrar  string
	thumbprint string
	generation int64
	expiresAt  time.Time
	released   bool
}

func (r *registration) unexpired() bool { return r != nil && r.expiresAt.After(time.Now()) }

func noSessions() sessions {
	return sessions{
		panes: map[paneKey]*registration{}, panePersons: map[string]string{},
		pods: map[podKey]*registration{}, podHolders: map[string]string{},
	}
}

func invalidBody(why string) *refusal {
	return refuse(http.StatusBadRequest, "INVALID_REQUEST", "body must be one valid JSON object: "+why)
}

// machineOf names the machine that a pane's registrar stands for. The name shows nothing of its
// bearer.
func machineOf(r *http.Request) (string, error) {
	token := bearerOf(r)
	if token == "" || r.Header.Get("X-Subject-Token-Type") == "" {
		return "", refuse(http.StatusUnauthorized, "MACHINE_TOKEN_INVALID", "the machine subject token does not verify as the type that X-Subject-Token-Type names")
	}
	sum := sha256.Sum256([]byte(token))
	return "account:fake-machine-" + hex.EncodeToString(sum[:8]), nil
}

func isPaneSession(session string) bool {
	return session != "" && session != podSessionPrefix && len(session) <= maxSessionBytes && !strings.ContainsFunc(session, func(r rune) bool {
		return r == '*' || r == '>' || !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S)
	})
}

func isReserved(session string) bool {
	return strings.HasPrefix(session, podSessionPrefix) || strings.HasPrefix(session, cipheroauth.LegionDaemonSessionPrefix)
}

func (p *program) registerPane(r *http.Request) (reply, error) {
	machine, err := machineOf(r)
	if err != nil {
		return reply{}, err
	}
	var body struct {
		Session    string `json:"session"`
		Thumbprint string `json:"thumbprint"`
		Generation int64  `json:"generation"`
	}
	if err := strictly(r, &body); err != nil {
		return reply{}, invalidBody(err.Error())
	}
	switch {
	case !isPaneSession(body.Session):
		return reply{}, invalidBody("session is required, and is printable, carries no whitespace, '*' or '>', and is at most 200 bytes")
	case !thumbprintForm.MatchString(body.Thumbprint):
		return reply{}, invalidBody("thumbprint is required, and is a key's RFC 7638 SHA-256 thumbprint")
	case body.Generation < 0:
		return reply{}, invalidBody("generation is 0 or more")
	case isReserved(body.Session):
		return reply{}, refuse(http.StatusBadRequest, "SESSION_INVALID", "the session "+body.Session+" has a prefix that no request gives itself")
	}
	person := operator
	if account, isAccount := readAccountToken(bearerOf(r)); isAccount {
		person = cmp.Or(p.accounts[account.Subject].person, operator)
	}
	holder, held := p.panePersons[body.Session]
	if held && fold.Login(holder) != fold.Login(person) {
		p.logf("refused %s's registration of the pane session %s: it acts for %s, and the name belongs to %s", machine, body.Session, person, holder)
		return reply{}, refuse(http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
			"the session name "+body.Session+" belongs to another person, and only that person's machines register it")
	}
	p.panePersons[body.Session] = cmp.Or(holder, person)
	key := paneKey{machine, body.Session}
	row := p.panes[key]
	if !row.unexpired() || row.released || body.Generation >= row.generation {
		row = &registration{thumbprint: body.Thumbprint, generation: body.Generation, expiresAt: time.Now().Add(registrationLifetime)}
		p.panes[key] = row
		p.logf("registered a pane of %s for session %s, thumbprint %s, generation %d", machine, body.Session, row.thumbprint, row.generation)
	}
	return ok(map[string]any{
		"machine": machine, "session": body.Session, "thumbprint": row.thumbprint, "generation": row.generation, "expires_at": row.expiresAt.UTC(),
	})
}

func (p *program) releasePane(r *http.Request) (reply, error) {
	machine, err := machineOf(r)
	if err != nil {
		return reply{}, err
	}
	var body struct {
		Session    string `json:"session"`
		Generation int64  `json:"generation"`
	}
	if err := strictly(r, &body); err != nil {
		return reply{}, invalidBody(err.Error())
	}
	if body.Generation < 0 {
		return reply{}, invalidBody("generation is 0 or more")
	}
	released := 0
	if row := p.panes[paneKey{machine, body.Session}]; row.unexpired() && row.generation <= body.Generation {
		row.released, released = true, 1
	}
	p.logf("released %s's registration of the pane session %s at generation %d: %d", machine, body.Session, body.Generation, released)
	return ok(map[string]any{"session": body.Session, "released": released})
}

func (p *program) refusePane(trade cipherfake.Trade) *cipherfake.OAuthError {
	session := trade.Form.Get("session")
	row := p.panes[paneKey{trade.Form.Get("subject_token"), session}]
	if row.unexpired() && !row.released && row.thumbprint == trade.Thumbprint {
		return nil
	}
	p.logf("refused a pane's trade under %s with the key %s", session, trade.Thumbprint)
	return invalidGrant("No live pane session registration admits this trade's session for this machine and the key this trade proved: " +
		"a pane trades only under the session its box's daemon registered for its key.")
}

func invalidGrant(description string) *cipherfake.OAuthError {
	return &cipherfake.OAuthError{Error: "invalid_grant", Description: description}
}

func subjectRefused(why string) *cipherfake.OAuthError {
	return &cipherfake.OAuthError{Error: "invalid_request", Description: "The subject token was refused: " + why + "."}
}

// accountToken is what a Kubernetes ServiceAccount token says. Its signature is not checked.
type accountToken struct {
	Subject    string    `json:"sub"`
	Audiences  audiences `json:"aud"`
	IssuedAt   int64     `json:"iat"`
	ExpiresAt  int64     `json:"exp"`
	Kubernetes struct {
		Pod struct {
			UID string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

type audiences []string

func (a *audiences) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*a = audiences{one}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(a))
}

func readAccountToken(token string) (accountToken, bool) {
	var read accountToken
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return read, false
	}
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(claims, &read) != nil {
		return read, false
	}
	return read, read.Subject != ""
}

func (t accountToken) isExpired() bool {
	return t.ExpiresAt != 0 && t.ExpiresAt <= time.Now().Unix()
}

func (t accountToken) livesTooLong() bool {
	return t.IssuedAt == 0 || t.ExpiresAt == 0 || time.Duration(t.ExpiresAt-t.IssuedAt)*time.Second > maxAccountLifetime
}

// podRegistrar is the account that r's bearer names.
func (p *program) podRegistrar(r *http.Request) (accountToken, error) {
	account, read := readAccountToken(bearerOf(r))
	switch {
	case !read || !slices.Contains(account.Audiences, p.podAudience):
		return account, refuse(http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID", "the ServiceAccount token does not verify")
	case account.isExpired():
		return account, refuse(http.StatusUnauthorized, "ACCOUNT_TOKEN_EXPIRED", "the ServiceAccount token has expired")
	case account.livesTooLong():
		return account, refuse(http.StatusUnauthorized, "ACCOUNT_TOKEN_TOO_LONG_LIVED", "the ServiceAccount token lives longer than an hour from its issue")
	}
	return account, nil
}

func isPodSession(session string) bool {
	return session != "" && len(session) <= maxSessionBytes && !strings.ContainsFunc(session, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.In(r, unicode.Cc, unicode.Cf)
	})
}

func (p *program) registerPod(r *http.Request) (reply, error) {
	by, err := p.podRegistrar(r)
	if err != nil {
		return reply{}, err
	}
	var body struct {
		PodToken   string `json:"pod_token"`
		Session    string `json:"session"`
		Thumbprint string `json:"thumbprint"`
		Generation int64  `json:"generation"`
	}
	if err := strictly(r, &body); err != nil {
		return reply{}, refuse(http.StatusBadRequest, "INVALID_REQUEST", "the body is not POST /v1/oauth/exchange/pod-sessions's shape: "+err.Error())
	}
	pod, read := readAccountToken(body.PodToken)
	uid, account := pod.Kubernetes.Pod.UID, p.accounts[pod.Subject]
	switch {
	case !read || !slices.Contains(pod.Audiences, p.podAudience):
		return reply{}, refuse(http.StatusUnauthorized, "POD_TOKEN_INVALID", "the pod's ServiceAccount token does not verify")
	case pod.isExpired():
		return reply{}, refuse(http.StatusUnauthorized, "POD_TOKEN_EXPIRED", "the pod's ServiceAccount token has expired")
	case !slices.Contains(p.registrars, registrar{account: by.Subject, registers: pod.Subject}):
		return reply{}, refuse(http.StatusForbidden, "POD_REGISTRAR_NOT_LISTED", by.Subject+" is not listed to register pods of "+pod.Subject)
	case pod.Subject == by.Subject && uid != "" && uid == by.Kubernetes.Pod.UID:
		return reply{}, refuse(http.StatusForbidden, "POD_CALLER_IS_THE_POD", "a registrar registers a pod other than the one it runs in, "+uid)
	case body.Thumbprint != "" && !thumbprintForm.MatchString(body.Thumbprint):
		return reply{}, refuse(http.StatusBadRequest, "THUMBPRINT_INVALID", "the thumbprint must be a key's RFC 7638 SHA-256 thumbprint")
	case body.Generation < 0:
		return reply{}, refuse(http.StatusBadRequest, "GENERATION_INVALID", "the generation must be 0 or more")
	case uid == "":
		return reply{}, refuse(http.StatusBadRequest, "POD_NOT_BOUND", "the token of "+pod.Subject+" is bound to no pod")
	case account == exchangeAccount{}:
		return reply{}, refuse(http.StatusForbidden, "POD_ACCOUNT_NOT_LISTED", pod.Subject+" is not listed for the exchange")
	case account.session != "":
		return reply{}, refuse(http.StatusConflict, "SESSION_FIXED", "the entry of "+pod.Subject+" fixes the session "+account.session+", so its pods need no registration")
	case !isPodSession(body.Session):
		return reply{}, refuse(http.StatusBadRequest, "SESSION_INVALID", fmt.Sprintf("the session name %q is not one a request could name", body.Session))
	}
	if holder, held := p.podHolders[body.Session]; held && holder != by.Subject {
		p.logf("refused a registration of %s for %s by %s: %s holds the name", uid, body.Session, by.Subject, holder)
		return reply{}, refuse(http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", "the session name "+body.Session+" is bound to another registrar, "+holder)
	}
	p.podHolders[body.Session] = by.Subject
	key := podKey{uid, body.Session}
	row := p.pods[key]
	if !row.unexpired() || body.Generation >= row.generation {
		thumbprint := body.Thumbprint
		if row.unexpired() {
			thumbprint = cmp.Or(thumbprint, row.thumbprint)
		}
		row = &registration{registrar: by.Subject, thumbprint: thumbprint, generation: body.Generation, expiresAt: time.Now().Add(registrationLifetime)}
		p.pods[key] = row
		p.logf("registered pod %s of %s for session %s by %s, thumbprint %s, generation %d",
			uid, pod.Subject, body.Session, by.Subject, cmp.Or(row.thumbprint, "(none)"), row.generation)
	}
	answer := map[string]any{"pod_uid": uid, "session": body.Session, "expires_at": row.expiresAt.UTC()}
	if row.thumbprint != "" {
		answer["thumbprint"] = row.thumbprint
	}
	if row.generation != 0 {
		answer["generation"] = row.generation
	}
	return ok(answer)
}

func (p *program) releasePods(r *http.Request) (reply, error) {
	by, err := p.podRegistrar(r)
	if err != nil {
		return reply{}, err
	}
	var body struct {
		Sessions []*string `json:"sessions"`
	}
	if err := strictly(r, &body); err != nil {
		return reply{}, refuse(http.StatusBadRequest, "INVALID_REQUEST", "the body is not POST /v1/oauth/exchange/pod-sessions/release's shape: "+err.Error())
	}
	if slices.Contains(body.Sessions, nil) {
		return reply{}, refuse(http.StatusBadRequest, "INVALID_REQUEST", "each session name is a string")
	}
	if len(body.Sessions) == 0 || len(body.Sessions) > maxReleased {
		return reply{}, refuse(http.StatusBadRequest, "SESSIONS_INVALID", fmt.Sprintf("a release names 1 to %d sessions, not %d", maxReleased, len(body.Sessions)))
	}
	names := map[string]bool{}
	for _, name := range body.Sessions {
		names[*name] = true
	}
	released := 0
	for key, row := range p.pods {
		if row.registrar == by.Subject && names[key.session] && row.unexpired() {
			row.released = true
			released++
		}
	}
	p.logf("released %d session names of %s: %d registrations", len(names), by.Subject, released)
	return ok(map[string]any{"sessions": len(names), "released": released})
}

func (p *program) tradePod(trade cipherfake.Trade) (cipherfake.Token, *cipherfake.OAuthError) {
	subject, read := readAccountToken(trade.Form.Get("subject_token"))
	account, listed := p.accounts[subject.Subject]
	switch {
	case !read:
		return cipherfake.Token{}, subjectRefused("it does not verify")
	case !slices.Contains(subject.Audiences, p.exchangeAudience):
		return cipherfake.Token{}, subjectRefused("it was not minted for " + p.exchangeAudience)
	case subject.isExpired():
		return cipherfake.Token{}, subjectRefused("it has expired")
	case !listed:
		return cipherfake.Token{}, subjectRefused("the account " + subject.Subject + " is not listed for the exchange")
	}
	asked := trade.Form.Get("session")
	session := cmp.Or(account.session, asked)
	switch {
	case session == "":
		return cipherfake.Token{}, noSession()
	case asked != "" && asked != session:
		return cipherfake.Token{}, subjectRefused("its session is " + session)
	}
	for other, entry := range p.accounts {
		if other != subject.Subject && entry.session == session {
			return cipherfake.Token{}, invalidGrant("The session name '" + session + "' belongs to another identity: the one the broker's configuration fixes it for.")
		}
	}
	uid := subject.Kubernetes.Pod.UID
	if account.session == "" {
		if refused := p.refusePod(subject, session, trade.Thumbprint); refused != nil {
			return cipherfake.Token{}, refused
		}
	}
	token := cipherfake.Token{
		Session: session, Person: account.person, ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{account.project},
		ExpiresAt: time.Now().Add(tradedLifetime).Unix(),
	}
	if session == cipheroauth.LegionDaemonSessionPrefix+account.project {
		token.Scope = cipheroauth.ScopeLegionStatus
	}
	p.logf("traded pod %s of %s for a token of session %s, project %s", cmp.Or(uid, "(none)"), subject.Subject, session, account.project)
	return token, nil
}

func (p *program) refusePod(pod accountToken, session, thumbprint string) *cipherfake.OAuthError {
	uid := pod.Kubernetes.Pod.UID
	if uid == "" {
		return invalidGrant("The token of " + pod.Subject + " is bound to no pod.")
	}
	row := p.pods[podKey{uid, session}]
	switch {
	case !row.unexpired():
		p.logf("refused pod %s's trade under %s: no registration", uid, session)
		return invalidGrant("pod_session_not_registered: No registration says this pod may write under the session name '" + session + "'. " +
			"A pod writes under a session name its deployment registered for it.")
	case row.released:
		p.logf("refused pod %s's trade under %s: released by %s", uid, session, row.registrar)
		return invalidGrant("Refused: this pod's registration for session '" + session + "' was released.")
	case row.thumbprint != "" && row.thumbprint != thumbprint:
		p.logf("refused pod %s's trade under %s: proved with %s, bound to %s", uid, session, thumbprint, row.thumbprint)
		return invalidGrant("Refused: this pod's registration for session '" + session + "' is bound to another key; a role trades only for its own session.")
	}
	return nil
}
