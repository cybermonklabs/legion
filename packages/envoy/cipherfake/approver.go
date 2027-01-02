package cipherfake

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/fold"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
)

const maxPage = 200

var recordID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func approverOf(login string) (string, error) {
	canonical := fold.Login(login)
	switch {
	case canonical == "":
		return "", refuse(http.StatusBadRequest, "APPROVER_REQUIRED", "approver is required")
	case strings.HasPrefix(canonical, "group:"):
		return "", refuse(http.StatusBadRequest, "APPROVER_IS_GROUP", "approver names a person, not a group")
	}
	return canonical, nil
}

func (r *PendingRow) isInInboxOf(login string) bool {
	if r.Approver == Anyone {
		return r.Operator == "" || sameLogin(r.Operator, login)
	}
	return sameLogin(r.Approver, login)
}

// place is where a row stands in the order of a page. A page's next_after is the place after which the
// next one starts.
type place struct {
	RequestedAt time.Time
	RecordID    string
}

func (r *PendingRow) place() place {
	return place{RequestedAt: r.RequestedAt, RecordID: r.RecordID}
}

func (p place) compare(other place) int {
	return cmp.Or(p.RequestedAt.Compare(other.RequestedAt), cmp.Compare(p.RecordID, other.RecordID))
}

func (b *Broker) listPending(r *http.Request) (any, error) {
	query := r.URL.Query()
	login, err := approverOf(query.Get("approver"))
	if err != nil {
		return nil, err
	}
	states, err := statesOf(query)
	if err != nil {
		return nil, err
	}
	page, err := pageOf(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	rows := b.waitingOn(login, states)
	answer := cipherwire.PendingPageResponse{Pending: []cipherwire.PendingEntry{}}
	if page != nil {
		var next *place
		if rows, next = page.read(rows, login); next != nil {
			encoded, err := json.Marshal(next)
			if err != nil {
				return nil, err
			}
			answer.NextAfter = base64.RawURLEncoding.EncodeToString(encoded)
		}
	} else {
		rows = inInboxOf(login, rows)
		if len(states) > 0 {
			late := func(row PendingRow) int {
				if row.State == stateExpired {
					return 1
				}
				return 0
			}
			slices.SortStableFunc(rows, func(one, other PendingRow) int { return late(one) - late(other) })
		}
	}
	for _, row := range rows {
		answer.Pending = append(answer.Pending, row.PendingEntry)
	}
	return answer, nil
}

// waitingOn is the rows in states, or in any state where states is empty, that wait on login or on
// Anyone, newest first.
func (b *Broker) waitingOn(login string, states []string) []PendingRow {
	now := time.Now()
	var rows []PendingRow
	for _, row := range b.pending {
		state := row.stateAt(now)
		if row.dismissal != nil || !isIn(row.Approver, login) || len(states) > 0 && !slices.Contains(states, state) {
			continue
		}
		if !row.ExpiresAt.IsZero() {
			row.State = state
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(one, other PendingRow) int { return other.place().compare(one.place()) })
	return rows
}

func inInboxOf(login string, rows []PendingRow) []PendingRow {
	var in []PendingRow
	for _, row := range rows {
		if row.isInInboxOf(login) {
			in = append(in, row)
		}
	}
	return in
}

func statesOf(query url.Values) ([]string, error) {
	for _, state := range query["state"] {
		if state != statePending && state != stateExpired {
			return nil, refuse(http.StatusBadRequest, "STATE_INPUT", `state is "pending" or "expired", and is repeated to list both`)
		}
	}
	return query["state"], nil
}

type page struct {
	limit       int
	after       *place
	oldestFirst bool
}

// pageOf is the page that query asks for, or nil where it asks for the whole list.
func pageOf(rawQuery string) (*page, error) {
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "PAGE_INVALID", "the query string cannot be read")
	}
	if !query.Has("limit") && !query.Has("after") && !query.Has("sort") {
		return nil, nil
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	switch {
	case err != nil || limit < 1:
		return nil, refuse(http.StatusBadRequest, "PAGE_INVALID", "a page needs a limit, a whole number of one or more")
	case !query.Has("state"):
		return nil, refuse(http.StatusBadRequest, "PAGE_INVALID", "a page needs the states it lists: send state=pending, state=expired or both")
	case query.Has("sort") && query.Get("sort") != "requested_at":
		return nil, refuse(http.StatusBadRequest, "PAGE_INVALID", "sort is requested_at, for the oldest first; without it a page lists the newest first")
	}
	asked := &page{limit: min(limit, maxPage), oldestFirst: query.Has("sort")}
	if query.Has("after") {
		encoded, err := base64.RawURLEncoding.DecodeString(query.Get("after"))
		if err == nil {
			err = json.Unmarshal(encoded, &asked.after)
		}
		if err != nil || asked.after == nil || asked.after.RequestedAt.IsZero() || asked.after.RecordID == "" {
			return nil, refuse(http.StatusBadRequest, "PAGE_INVALID", "after is not the next_after of a page this broker answered")
		}
	}
	return asked, nil
}

// read cuts the page out of rows, which are newest first. As the broker does, it hides what is not in
// login's Inbox only from the rows that it read, so a page can be short of its limit and name a next
// one, and it reads on, maxPage rows at a time, while it holds none.
func (p *page) read(rows []PendingRow, login string) ([]PendingRow, *place) {
	if p.oldestFirst {
		slices.Reverse(rows)
	}
	if p.after != nil {
		rows = slices.DeleteFunc(rows, func(row PendingRow) bool {
			if p.oldestFirst {
				return row.place().compare(*p.after) <= 0
			}
			return row.place().compare(*p.after) >= 0
		})
	}
	for size := p.limit; ; size = maxPage {
		read := rows[:min(size, len(rows))]
		rows = rows[len(read):]
		shown := inInboxOf(login, read)
		if len(shown) <= p.limit && len(rows) == 0 {
			return shown, nil
		}
		if len(shown) > 0 {
			shown = shown[:min(p.limit, len(shown))]
			next := shown[len(shown)-1].place()
			return shown, &next
		}
	}
}

func (b *Broker) countPending(r *http.Request) (any, error) {
	login, err := approverOf(r.URL.Query().Get("approver"))
	if err != nil {
		return nil, err
	}
	states, err := statesOf(r.URL.Query())
	if err != nil {
		return nil, err
	}
	if len(states) == 0 {
		states = []string{statePending}
	}
	return cipherwire.PendingCountResponse{Pending: len(inInboxOf(login, b.waitingOn(login, states)))}, nil
}

func (b *Broker) pendingRow(id string) *PendingRow {
	i := slices.IndexFunc(b.pending, func(row PendingRow) bool { return row.RecordID == id })
	if i < 0 {
		return nil
	}
	return &b.pending[i]
}

func (b *Broker) machineLogin(id string) *MachineLogin {
	i := slices.IndexFunc(b.machineLogins, func(login MachineLogin) bool { return login.Record.RecordID == id })
	if i < 0 {
		return nil
	}
	return &b.machineLogins[i]
}

// recordOf is what the broker holds of the record that r's path names, either nil where it holds
// none. An id that is not in the broker's own form is taken where a test put it in.
func (b *Broker) recordOf(r *http.Request) (*PendingRow, *MachineLogin, error) {
	id := r.PathValue("id")
	row, login := b.pendingRow(id), b.machineLogin(id)
	if row == nil && login == nil && !recordID.MatchString(id) {
		return nil, nil, refuse(http.StatusBadRequest, "RECORD_ID_INPUT", "record ids are lowercase-hex sha256 hashes")
	}
	return row, login, nil
}

func noSuchRecord() error {
	return refuse(http.StatusNotFound, "NOT_FOUND", "no such credential request")
}

func normalizeCode(code string) string {
	bare := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(code))
	if len(bare) == 8 {
		return bare[:4] + "-" + bare[4:]
	}
	return bare
}

func (b *Broker) liveSignIn(login *MachineLogin) *SignInRow {
	i := slices.IndexFunc(b.signIns, func(row SignInRow) bool {
		return row.SignInID == login.SignInID && !row.revoked && sameLogin(row.Person, login.Record.Approver) &&
			login.Record.Thumbprint != nil && row.Thumbprint == *login.Record.Thumbprint
	})
	if i < 0 {
		return nil
	}
	return &b.signIns[i]
}

func isBox(login *MachineLogin) bool {
	return login.Record.Kind == cipherwire.KindPersonSignInApprove
}

func (b *Broker) stateOf(login *MachineLogin) string {
	switch {
	case login.Record.Decided == nil && !login.Record.ExpiresAt.After(time.Now()):
		return stateExpired
	case login.Record.State == statePending && isBox(login) && b.liveSignIn(login) == nil:
		return stateRevoked
	}
	return login.Record.State
}

func atBrowser(r *http.Request) bool {
	return r.Header.Get(cipherwire.HeaderApproverBrowser) == "true"
}

func browserSignInRequired() error {
	return refuse(http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED", "sign in to Dispatch in a browser to confirm or deny this box sign-in")
}

func codeRequired() error {
	return refuse(http.StatusBadRequest, "CODE_REQUIRED", "code is required")
}

func (b *Broker) approve(r *http.Request) (any, error) { return b.decide(r, true) }

func (b *Broker) deny(r *http.Request) (any, error) { return b.decide(r, false) }

func (b *Broker) decide(r *http.Request, approve bool) (any, error) {
	row, login, err := b.recordOf(r)
	switch {
	case err != nil:
		return nil, err
	case login == nil && (row == nil || row.Kind != kindAgentSecret):
		return nil, noSuchRecord()
	}
	body, unread := readBody[cipherwire.DecideRequest](r, "INVALID_DECISION")
	if unread == nil {
		action := "deny"
		if approve {
			action = "approve"
		}
		b.decisions = append(b.decisions, Decision{
			Action: action, RecordID: r.PathValue("id"), BrowserHeader: r.Header.Get(cipherwire.HeaderApproverBrowser), Request: body,
		})
	}
	switch {
	case login == nil:
		refused := refuse(http.StatusForbidden, "DECIDE_ON_BROKER_PAGE", "a secret request is decided only on the secrets broker's own page")
		refused.body.ApproveURL = row.ApproveURL
		return nil, refused
	case isBox(login) && !atBrowser(r):
		return nil, browserSignInRequired()
	case unread != nil:
		return nil, unread
	}
	approver, err := approverOf(body.Approver)
	if err != nil {
		return nil, err
	}
	record := &login.Record
	switch {
	case !isBox(login) && (body.ApproverIssuer == "") != (body.ApproverSubject == ""):
		return nil, refuse(http.StatusBadRequest, "APPROVER_ACCOUNT_INPUT", "approver_issuer and approver_subject name one account, so both are given or neither is")
	case body.Code == nil || *body.Code == "":
		return nil, codeRequired()
	case normalizeCode(*body.Code) != normalizeCode(login.Code):
		return nil, refuse(http.StatusForbidden, "CODE_MISMATCH", "the code does not match this request")
	case record.Approver != Anyone && !sameLogin(record.Approver, approver):
		return nil, refuse(http.StatusForbidden, "NOT_APPROVER", approver+" may not decide this request")
	}
	if state := b.stateOf(login); state != statePending {
		return nil, refuse(http.StatusConflict, "RECORD_TERMINAL", "this request is "+state)
	}
	if err := refuseScopes(login, approve, body.Scopes); err != nil {
		return nil, err
	}
	now := time.Now()
	decided := set(&record.Decided)
	decided.At = now
	b.pending = slices.DeleteFunc(b.pending, func(row PendingRow) bool { return row.RecordID == record.RecordID })
	if !approve {
		record.State, decided.Event = "denied", "denied"
		return cipherwire.StateResponse{State: "denied"}, nil
	}
	record.State, decided.Event = "approved", "approved"
	if isBox(login) {
		b.liveSignIn(login).Approve = true
		return cipherwire.DecisionResponse{State: "approved"}, nil
	}
	credentialID := "cred-" + record.RecordID
	decided.CredentialID = &credentialID
	credential := LauncherCredentialRow{ListedFor: record.Approver, LauncherCredentialResp: cipherwire.LauncherCredentialResp{
		CredentialID: credentialID, Host: strings.Join(record.Identifiers, " "), ApprovedBy: approver,
		IssuedAt: now, ExpiresAt: now, DispatchScopes: body.Scopes, Reason: record.Reason,
	}}
	if record.LifetimeSeconds != nil {
		credential.ExpiresAt = now.Add(time.Duration(*record.LifetimeSeconds) * time.Second)
	}
	b.launcherCredentials = append(b.launcherCredentials, credential)
	return cipherwire.DecisionResponse{CredentialID: &credentialID, State: "approved"}, nil
}

func refuseScopes(login *MachineLogin, approve bool, sent *[]string) error {
	asked := login.Record.DispatchScopes
	switch {
	case !approve && sent != nil:
		return refuse(http.StatusBadRequest, "SCOPES_ON_DENIAL", "a denial gives no scopes, so it names none")
	case !approve:
		return nil
	case isBox(login):
		if sent == nil || !slices.Equal(*sent, []string{"approve"}) {
			return refuse(http.StatusBadRequest, "SCOPES_REQUIRED", `a box-approve approval requires scopes: ["approve"]`)
		}
		return nil
	case asked == nil && sent == nil:
		return nil
	case asked == nil:
		return refuse(http.StatusBadRequest, "SCOPE_NOT_ASKED", "a machine login asks for no scopes, so its approval names none")
	case sent == nil:
		return refuse(http.StatusBadRequest, "SCOPES_REQUIRED", "a Dispatch sign-in's approval names the scopes it gives")
	}
	for _, scope := range slices.Sorted(slices.Values(*sent)) {
		if !slices.Contains(contracts.DispatchSignInScopes, scope) {
			return refuse(http.StatusBadRequest, "SCOPE_NOT_CONSENTABLE", "a person may not give the scope "+scope)
		}
		if !slices.Contains(*asked, scope) {
			return refuse(http.StatusBadRequest, "SCOPE_NOT_ASKED", "the sign-in did not ask for the scope "+scope)
		}
	}
	return nil
}

func (b *Broker) dismiss(r *http.Request) (any, error) {
	row, login, err := b.recordOf(r)
	if err != nil {
		return nil, err
	}
	body, err := readBody[cipherwire.DismissRequest](r, "INVALID_DISMISSAL")
	if err != nil {
		return nil, err
	}
	approver, err := approverOf(body.Approver)
	if err != nil {
		return nil, err
	}
	var waitedOn string
	switch {
	case row != nil:
		waitedOn = row.Approver
	case login != nil && login.Record.Decided != nil:
		waitedOn = login.Record.Approver
	default:
		return nil, noSuchRecord()
	}
	switch {
	case waitedOn != Anyone && !sameLogin(waitedOn, approver):
		return nil, refuse(http.StatusForbidden, "NOT_APPROVER", "only the record's approver, or anyone signed in for a request whose approver is anyone, may dismiss it")
	case row == nil:
		return nil, refuse(http.StatusConflict, "RECORD_TERMINAL", "the credential request was decided, so it did not expire and there is nothing to dismiss")
	case row.stateAt(time.Now()) != stateExpired:
		return nil, refuse(http.StatusConflict, "RECORD_PENDING", "request has not expired; it can still be decided")
	}
	if row.dismissal == nil {
		row.dismissal = &cipherwire.DismissResponse{RecordID: row.RecordID, DismissedBy: approver, DismissedAt: time.Now()}
	}
	return *row.dismissal, nil
}

func (b *Broker) lookUp(r *http.Request) (any, error) {
	body, err := readBody[cipherwire.MachineLookupRequest](r, "INVALID_LOOKUP")
	if err != nil {
		return nil, err
	}
	if body.Code == "" {
		return nil, codeRequired()
	}
	i := slices.IndexFunc(b.machineLogins, func(login MachineLogin) bool { return normalizeCode(login.Code) == normalizeCode(body.Code) })
	if i < 0 {
		return nil, refuse(http.StatusNotFound, "NO_SUCH_CODE", "no pending machine login has this code")
	}
	login := &b.machineLogins[i]
	if isBox(login) && !atBrowser(r) {
		return nil, browserSignInRequired()
	}
	record := login.Record
	record.State = b.stateOf(login)
	return record, nil
}

// isIn says whether a row that is listed for listedFor is in login's list.
func isIn(listedFor, login string) bool {
	return listedFor == Anyone || sameLogin(listedFor, login)
}

func (b *Broker) listGrants(r *http.Request) (any, error) {
	login, err := approverOf(r.URL.Query().Get("approver"))
	if err != nil {
		return nil, err
	}
	answer := cipherwire.ApproverGrantsResponse{Grants: []cipherwire.ApproverGrantResp{}}
	for _, row := range b.grants {
		if !row.revoked && isIn(row.ListedFor, login) {
			answer.Grants = append(answer.Grants, row.ApproverGrantResp)
		}
	}
	slices.SortStableFunc(answer.Grants, func(one, other cipherwire.ApproverGrantResp) int { return other.CreatedAt.Compare(one.CreatedAt) })
	return answer, nil
}

func (b *Broker) listLauncherCredentials(r *http.Request) (any, error) {
	login, err := approverOf(r.URL.Query().Get("approver"))
	if err != nil {
		return nil, err
	}
	answer := cipherwire.LauncherCredentialsResponse{Credentials: []cipherwire.LauncherCredentialResp{}}
	for _, row := range b.launcherCredentials {
		if !row.revoked && isIn(row.ListedFor, login) {
			answer.Credentials = append(answer.Credentials, row.LauncherCredentialResp)
		}
	}
	slices.SortStableFunc(answer.Credentials, func(one, other cipherwire.LauncherCredentialResp) int { return other.IssuedAt.Compare(one.IssuedAt) })
	return answer, nil
}

func (b *Broker) listSignIns(r *http.Request) (any, error) {
	person, err := personOf(r.URL.Query().Get("person"))
	if err != nil {
		return nil, err
	}
	answer := cipherwire.PersonSignInsResponse{SignIns: []cipherwire.PersonSignInResp{}}
	for _, row := range b.signIns {
		if !row.revoked && sameLogin(row.Person, person) {
			answer.SignIns = append(answer.SignIns, row.PersonSignInResp)
		}
	}
	slices.SortStableFunc(answer.SignIns, func(one, other cipherwire.PersonSignInResp) int { return other.CreatedAt.Compare(one.CreatedAt) })
	return answer, nil
}

func personOf(login string) (string, error) {
	person := fold.Login(login)
	if person == "" {
		return "", refuse(http.StatusBadRequest, "PERSON_REQUIRED", "person is required")
	}
	return person, nil
}

// revokedBy reads the approver of a revoke whose path names the id of one of rows.
func revokedBy(r *http.Request, invalidIDCode string, held bool) (string, error) {
	if _, err := uuid.Parse(r.PathValue("id")); err != nil && !held {
		return "", refuse(http.StatusBadRequest, invalidIDCode, "the id is not a UUID")
	}
	body, err := readBody[cipherwire.RevokeByApproverRequest](r, "INVALID_REVOKE")
	if err != nil {
		return "", err
	}
	approver, err := approverOf(body.Approver)
	if err != nil {
		return "", err
	}
	if !held {
		return "", refuse(http.StatusNotFound, "NOT_FOUND", "nothing has that id")
	}
	return approver, nil
}

func (b *Broker) revokeGrant(r *http.Request) (any, error) {
	i := slices.IndexFunc(b.grants, func(row GrantRow) bool { return row.GrantID == r.PathValue("id") })
	approver, err := revokedBy(r, "GRANT_ID_INPUT", i >= 0)
	if err != nil {
		return nil, err
	}
	row := &b.grants[i]
	if !isIn(row.ListedFor, approver) && (row.Approver == nil || !isIn(*row.Approver, approver)) {
		return nil, refuse(http.StatusForbidden, "NOT_APPROVER", approver+" may not revoke this grant")
	}
	row.revoked = true
	return cipherwire.StateResponse{State: stateRevoked}, nil
}

func (b *Broker) revokeLauncherCredential(r *http.Request) (any, error) {
	i := slices.IndexFunc(b.launcherCredentials, func(row LauncherCredentialRow) bool { return row.CredentialID == r.PathValue("id") })
	approver, err := revokedBy(r, "CREDENTIAL_ID_INPUT", i >= 0)
	if err != nil {
		return nil, err
	}
	row := &b.launcherCredentials[i]
	if row.Service == nil && !isIn(row.ListedFor, approver) {
		return nil, refuse(http.StatusForbidden, "NOT_APPROVER", approver+" may not revoke this machine login")
	}
	row.revoked = true
	return cipherwire.StateResponse{State: stateRevoked}, nil
}

func (b *Broker) revokeSignIn(r *http.Request) (any, error) {
	id := r.PathValue("id")
	i := slices.IndexFunc(b.signIns, func(row SignInRow) bool { return row.SignInID == id })
	if _, err := uuid.Parse(id); err != nil && i < 0 {
		return nil, refuse(http.StatusBadRequest, "SIGNIN_ID_INPUT", "sign-in ids are UUIDs")
	}
	body, err := readBody[cipherwire.RevokePersonSignInRequest](r, "INVALID_REVOKE")
	if err != nil {
		return nil, err
	}
	person, err := personOf(body.Person)
	if err != nil {
		return nil, err
	}
	if i < 0 || !sameLogin(b.signIns[i].Person, person) {
		return nil, refuse(http.StatusNotFound, "NOT_FOUND", "no sign-in of that person has that id")
	}
	row := &b.signIns[i]
	row.revoked = true
	answer := cipherwire.PersonSignInRevokedResponse{State: stateRevoked}
	for accessToken := range b.tokens {
		if token, live := b.live(accessToken); live && token.Thumbprint == row.Thumbprint && sameLogin(token.Person, person) {
			b.tokens[accessToken] = tokenRevoked
			answer.TokensEnded++
		}
	}
	return answer, nil
}

func (b *Broker) tellLosses(r *http.Request) (any, error) {
	body, err := readBody[cipherwire.AccessLosses](r, "INVALID_LOSSES")
	if err != nil {
		return nil, err
	}
	if count := len(body.Losses); count == 0 || count > cipherwire.MaxAccessLosses {
		return nil, refuse(http.StatusBadRequest, "INVALID_LOSSES", fmt.Sprintf("losses holds %d losses, and a request tells 1 to %d", count, cipherwire.MaxAccessLosses))
	}
	b.losses = append(b.losses, body.Losses...)
	return nil, nil
}
