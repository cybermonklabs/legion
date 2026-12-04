package cipherfake

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// The two states a pending row is listed in (wire.PendingEntry.State).
const (
	statePending = "pending"
	stateExpired = "expired"
)

// listPending lists the credential requests seeded for ?approver= (GET /v1/pending): only the
// states the caller asks for (Dispatch asks for both), every seeded row when it names none, and
// never a dismissed row; the pending rows come before the expired ones, as
// internal/cipher/requests's PendingForApprover orders them. The broker's own row names no
// approver, since it lists one approver's requests, so the fixture's approver is not sent.
func (f *Fake) listPending(r request) reply {
	query := r.URL.Query()
	approver, named := firstValue(query, "approver")
	states := query["state"]
	pending, expired := []wire.PendingEntry{}, []wire.PendingEntry{}
	for _, row := range f.state.pending {
		state := rowState(row)
		if !named || row.Approver != approver || len(states) > 0 && !slices.Contains(states, state) || f.dismissal(row.RecordID) != nil {
			continue
		}
		if state == statePending {
			pending = append(pending, row.PendingEntry)
		} else {
			expired = append(expired, row.PendingEntry)
		}
	}
	return reply{http.StatusOK, wire.PendingResponse{Pending: append(pending, expired...)}}
}

// rowState is a seeded row's state as the broker names it: a row seeded with none is pending, as
// @legion/contracts' awaitsDecision reads one.
func rowState(row PendingRequest) string {
	if row.State == stateExpired {
		return stateExpired
	}
	return statePending
}

// listGrants lists the grants seeded for ?approver= (GET /v1/grants), as the real broker answers
// them, each without the fixture's own listedFor, which no broker sends.
func (f *Fake) listGrants(r request) reply {
	approver, named := firstValue(r.URL.Query(), "approver")
	grants := []wire.ApproverGrantResp{}
	for _, row := range f.state.grants {
		if named && row.ListedFor == approver {
			grants = append(grants, row.ApproverGrantResp)
		}
	}
	return reply{http.StatusOK, wire.ApproverGrantsResponse{Grants: grants}}
}

// listLauncherCredentials lists the machine logins seeded for ?approver= (GET
// /v1/launcher-credentials), as internal/cipher/api/handlers_ui_machinelogin.go lists them, each
// without the fixture's own listedFor. A row's person is relayed as seeded, which is the member
// that marks a person's pod login.
func (f *Fake) listLauncherCredentials(r request) reply {
	approver, named := firstValue(r.URL.Query(), "approver")
	credentials := []wire.LauncherCredentialResp{}
	for _, row := range f.state.launcherCredentials {
		if named && row.ListedFor == approver {
			credentials = append(credentials, row.LauncherCredentialResp)
		}
	}
	return reply{http.StatusOK, wire.LauncherCredentialsResponse{Credentials: credentials}}
}

// authorizationServerMetadata is the RFC 8414 document, with the members and in the order
// internal/cipher/api/handlers_metadata.go writes them.
type authorizationServerMetadata struct {
	Issuer                            string   `json:"issuer"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	DeviceAuthorizationEndpoint       string   `json:"device_authorization_endpoint,omitempty"`
	IntrospectionEndpoint             string   `json:"introspection_endpoint"`
	RevocationEndpoint                string   `json:"revocation_endpoint"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	ScopesSupported                   []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	DPoPSigningAlgValuesSupported     []string `json:"dpop_signing_alg_values_supported"`
	SubjectTokenTypesSupported        []string `json:"subject_token_types_supported"`
}

// metadata is the public RFC 8414 document (GET /.well-known/oauth-authorization-server):
// Dispatch reads grant_types_supported from it and serves the machine-code page only while it
// names the device code. Every endpoint is at the fake's own origin, since a client that reads one
// member reads them all. With the device grant it names scopes_supported, as the real broker does
// (handlers_metadata.go), and names the machine scope alone: the fake stands for a broker with
// BROKER_DISPATCH_SIGNIN unset, so Dispatch offers no Dispatch sign-in against it, as it offered
// none against fake-broker.ts, which sent no scopes_supported.
func (f *Fake) metadata(r request) reply {
	issuer := origin(r.Request)
	document := authorizationServerMetadata{
		Issuer:                            issuer,
		TokenEndpoint:                     issuer + "/v1/oauth/token",
		IntrospectionEndpoint:             issuer + "/v1/oauth/introspect",
		RevocationEndpoint:                issuer + "/v1/oauth/revoke",
		GrantTypesSupported:               []string{"refresh_token", "urn:ietf:params:oauth:grant-type:token-exchange"},
		ResponseTypesSupported:            []string{},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		DPoPSigningAlgValuesSupported:     []string{"ES256"},
		SubjectTokenTypesSupported:        []string{oauthwire.SubjectTokenTypeAccessToken},
	}
	if f.state.deviceGrant {
		document.DeviceAuthorizationEndpoint = issuer + "/v1/oauth/device_authorization"
		document.GrantTypesSupported = append(document.GrantTypesSupported, "urn:ietf:params:oauth:grant-type:device_code")
		document.ScopesSupported = []string{oauthwire.Scope}
	}
	return reply{http.StatusOK, document}
}

// origin is the scheme and host the request was sent to, as fake-broker.ts read url.origin.
func origin(r *http.Request) string {
	if r.TLS != nil {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

// introspect is RFC 7662's introspection (POST /v1/oauth/introspect), which Dispatch asks about
// every token presented under the DPoP scheme (internal/ciphertoken): a form carrying token,
// answered with what that token stands for (Fake.introspection).
func (f *Fake) introspect(r request) reply {
	// A form that does not parse whole is read for what parsed, as URLSearchParams reads one.
	form, _ := url.ParseQuery(string(r.body))
	return reply{http.StatusOK, f.introspection(form.Get("token"))}
}

// listPersonSignIns lists one person's sign-ins (GET /v1/person-signins), as
// internal/cipher/api/handlers_ui_personsignin.go lists them: the person the caller names and
// nobody else, each without the fixture's own person.
func (f *Fake) listPersonSignIns(r request) reply {
	person, _ := firstValue(r.URL.Query(), "person")
	if person == "" {
		return refusal(http.StatusBadRequest, "PERSON_REQUIRED", "person is required")
	}
	signIns := []wire.PersonSignInResp{}
	for _, row := range f.state.signIns {
		if row.Person == person {
			signIns = append(signIns, row.PersonSignInResp)
		}
	}
	return reply{http.StatusOK, wire.PersonSignInsResponse{SignIns: signIns}}
}

// revokeSignIn ends one sign-in of the person the body names (POST
// /v1/person-signins/{id}/revoke), dropping it from the list, as the real broker's revoke does. A
// sign-in of anyone else is an unknown id, the refusal that keeps one person from reaching
// another's by trying ids.
func (f *Fake) revokeSignIn(r request, signInID string) reply {
	var body struct {
		Person *string `json:"person"`
	}
	readProductBody(r, &body)
	for i, row := range f.state.signIns {
		if row.SignInID == signInID && body.Person != nil && row.Person == *body.Person {
			f.state.signIns = slices.Delete(f.state.signIns, i, i+1)
			return reply{http.StatusOK, wire.PersonSignInRevokedResponse{State: "revoked", TokensEnded: 1}}
		}
	}
	return refusal(http.StatusNotFound, "NOT_FOUND", "no sign-in of that person has that id")
}

// lookup answers the machine login a typed code selects (POST /v1/machine-logins/lookup): only
// the typed code selects one, so this answers that login's record whole, decided, expired or
// neither, as internal/cipher/api/handlers_ui_machinelogin.go does. A box-approve code selects its
// record only for a signed-in browser caller, which Dispatch says with its browser header.
func (f *Fake) lookup(r request) reply {
	var body struct {
		Code *string `json:"code"`
	}
	readProductBody(r, &body)
	if body.Code == nil || *body.Code == "" {
		return refusal(http.StatusBadRequest, "CODE_REQUIRED", "code is required")
	}
	for _, login := range f.state.machineLogins {
		if normalizeCode(login.Code) != normalizeCode(*body.Code) {
			continue
		}
		if login.Record.Kind == wire.KindPersonSignInApprove && !fromBrowser(r) {
			return browserSignInRequired()
		}
		return reply{http.StatusOK, f.currentRecord(login)}
	}
	return refusal(http.StatusNotFound, "NO_SUCH_CODE", "no pending machine login has this code")
}

// browserSignInRequired is how a lookup and a decision refuse a box-approve record when Dispatch
// did not relay its human caller.
func browserSignInRequired() reply {
	return refusal(http.StatusForbidden, "BROWSER_SIGN_IN_REQUIRED", "sign in to Dispatch in your browser")
}

// browserHeader is the Dispatch-Approver-Browser header as fake-broker.ts read it, its values
// joined, or nil when the request has none.
func browserHeader(r request) *string {
	values := r.Header.Values(wire.HeaderApproverBrowser)
	if len(values) == 0 {
		return nil
	}
	joined := strings.Join(values, ", ")
	return &joined
}

func fromBrowser(r request) bool {
	header := browserHeader(r)
	return header != nil && *header == "true"
}

// currentRecord is a machine login's record as the broker reads it now: one nobody decided whose
// deadline has passed is expired, with no decision, before the broker's sweep ends it and after
// (internal/cipher/requests's ReadRecord), and a pending box-approve record whose sign-in is gone
// is revoked.
func (f *Fake) currentRecord(login MachineLogin) wire.RecordResponse {
	record := login.Record
	switch {
	case record.Decided == nil && !record.ExpiresAt.IsZero() && !record.ExpiresAt.After(f.now()):
		record.State = stateExpired
	case record.State == statePending && record.Kind == wire.KindPersonSignInApprove && f.boxSignIn(login) < 0:
		record.State = "revoked"
	}
	return record
}

// boxSignIn is the index of the sign-in a box-approve record can change: the seed must name it
// by id, under the record's person and key. It is -1 for none.
func (f *Fake) boxSignIn(login MachineLogin) int {
	for i, row := range f.state.signIns {
		if login.SignInID != "" && row.SignInID == login.SignInID && row.Person == login.Record.Approver &&
			login.Record.Thumbprint != nil && row.Thumbprint == *login.Record.Thumbprint {
			return i
		}
	}
	return -1
}

// decide decides a machine login (POST /v1/credential-requests/{id}/approve and /deny) as
// internal/cipher/api/handlers_ui_records.go does, keeping the refusals a test reaches: NOT_FOUND
// for a record id the fixture does not hold, NOT_APPROVER, which proves Dispatch names the
// approver from its own session, and RECORD_TERMINAL for a login whose deadline passed before
// anybody decided it, which records nothing. Every decision of a seeded record is logged first
// (GET /__fixture/decisions), the refused ones too. An approval mints the credential the login
// then holds, named after the record so a test can read it. A box-approve decision also checks
// the browser header, the code and, for an approval, the scope, and changes only its sign-in: it
// never mints a credential.
func (f *Fake) decide(r request, recordID string, approve bool) reply {
	i := slices.IndexFunc(f.state.machineLogins, func(login MachineLogin) bool { return login.Record.RecordID == recordID })
	if i < 0 {
		return refusal(http.StatusNotFound, "NOT_FOUND", "no such credential request")
	}
	var body struct {
		Approver *string   `json:"approver"`
		Code     *string   `json:"code"`
		Scopes   *[]string `json:"scopes"`
	}
	readProductBody(r, &body)
	action := "deny"
	if approve {
		action = "approve"
	}
	f.state.decisions = append(f.state.decisions, Decision{Action: action, BrowserHeader: browserHeader(r), RecordID: recordID, Scopes: body.Scopes})
	login := &f.state.machineLogins[i]
	boxApprove := login.Record.Kind == wire.KindPersonSignInApprove
	if boxApprove {
		switch {
		case !fromBrowser(r):
			return browserSignInRequired()
		case body.Code == nil || *body.Code == "":
			return refusal(http.StatusBadRequest, "CODE_REQUIRED", "code is required")
		case normalizeCode(*body.Code) != normalizeCode(login.Code):
			return refusal(http.StatusForbidden, "CODE_MISMATCH", "the code does not match this request")
		}
	}
	if login.Record.Approver != "anyone" && (body.Approver == nil || *body.Approver != login.Record.Approver) {
		named := "nobody"
		if body.Approver != nil {
			named = *body.Approver
		}
		return refusal(http.StatusForbidden, "NOT_APPROVER", named+" may not decide this request")
	}
	switch current := f.currentRecord(*login).State; {
	case boxApprove && current != statePending:
		return refusal(http.StatusConflict, "RECORD_TERMINAL", "this box-approve request is "+current)
	case current == stateExpired:
		return refusal(http.StatusConflict, "RECORD_TERMINAL", "this machine login expired before its approver acted on it")
	}
	if boxApprove && approve {
		if body.Scopes == nil || !slices.Equal(*body.Scopes, []string{oauthwire.ScopeApprove}) {
			return refusal(http.StatusBadRequest, "SCOPES_REQUIRED", `a box-approve approval requires scopes: ["approve"]`)
		}
		if j := f.boxSignIn(*login); j >= 0 {
			f.state.signIns[j].Approve = true
		}
	}
	var credentialID *string
	if approve && !boxApprove {
		minted := "cred-" + recordID
		credentialID = &minted
	}
	event := "denied"
	if approve {
		event = "approved"
	}
	login.Record.Decided = &wire.RecordDecisionResp{At: f.now().UTC(), CredentialID: credentialID, Event: event}
	login.Record.State = event
	// The two decisions answer two shapes: an approval names the credential it minted, or null for
	// a box sign-in (DecisionResponse); a denial names the state alone (StateResponse).
	if approve {
		return reply{http.StatusOK, wire.DecisionResponse{CredentialID: credentialID, State: event}}
	}
	return reply{http.StatusOK, wire.StateResponse{State: event}}
}

// dismiss dismisses an expired request (POST /v1/credential-requests/{id}/dismiss) as
// internal/cipher/api/handlers_ui_records.go's dismissRecord does, refusing in its order:
// APPROVER_REQUIRED for a body that names nobody; NOT_FOUND for a record id no seeded row holds;
// NOT_APPROVER for a login that is not the row's approver, where that approver is not anyone, whom
// every login is; and RECORD_PENDING for a row that can still be decided. A row is dismissed once:
// the dismissal takes it out of every list, and a second answers the first one's values and
// writes nothing. The broker's RECORD_TERMINAL is gone, since no seeded row was decided.
func (f *Fake) dismiss(r request, recordID string) reply {
	var body struct {
		Approver string `json:"approver"`
	}
	readProductBody(r, &body)
	if body.Approver == "" {
		return refusal(http.StatusBadRequest, "APPROVER_REQUIRED", "approver is required")
	}
	i := slices.IndexFunc(f.state.pending, func(row PendingRequest) bool { return row.RecordID == recordID })
	switch {
	case i < 0:
		return refusal(http.StatusNotFound, "NOT_FOUND", "no such credential request")
	case f.state.pending[i].Approver != "anyone" && f.state.pending[i].Approver != body.Approver:
		// The fake seeds no group rows, so the broker's group-member arm has nothing to admit here.
		return refusal(http.StatusForbidden, "NOT_APPROVER",
			"only the record's approver, a member of the group that is its approver, or anyone signed in for a request whose approver is anyone, may dismiss it")
	case rowState(f.state.pending[i]) == statePending:
		return refusal(http.StatusConflict, "RECORD_PENDING", "request has not expired; it can still be decided")
	}
	if earlier := f.dismissal(recordID); earlier != nil {
		return reply{http.StatusOK, *earlier}
	}
	dismissal := wire.DismissResponse{RecordID: recordID, DismissedBy: body.Approver, DismissedAt: f.now().UTC()}
	f.state.dismissals = append(f.state.dismissals, dismissal)
	return reply{http.StatusOK, dismissal}
}

// dismissal is recordID's dismissal, or nil while nobody has dismissed it.
func (f *Fake) dismissal(recordID string) *wire.DismissResponse {
	for i := range f.state.dismissals {
		if f.state.dismissals[i].RecordID == recordID {
			return &f.state.dismissals[i]
		}
	}
	return nil
}

// readProductBody reads a product route's JSON body into into for what it holds: the routes
// Dispatch calls take the members they read and ignore the rest, and a body that is not JSON
// leaves into as it was, as fake-broker.ts refused none of them.
func readProductBody(r request, into any) {
	_ = json.Unmarshal(r.body, into)
}

// firstValue is the first value query holds for name, and whether it holds one, as
// URLSearchParams.get reads it.
func firstValue(query url.Values, name string) (string, bool) {
	values := query[name]
	if len(values) == 0 {
		return "", false
	}
	return values[0], true
}

// normalizeCode is a confirmation code as the broker prints it, from the code as a person typed
// it: upper-cased, spaces and hyphens dropped and the hyphen put back in the middle
// (internal/cipher/oauth's NormalizeUserCode).
func normalizeCode(code string) string {
	bare := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(code))
	if len(bare) != 8 {
		return bare
	}
	return bare[:4] + "-" + bare[4:]
}

// unescape is a path segment with its percent-encoding read, as decodeURIComponent read it, or
// the segment as sent when it does not decode.
func unescape(segment string) string {
	if decoded, err := url.PathUnescape(segment); err == nil {
		return decoded
	}
	return segment
}
