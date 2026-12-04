package cipherfake

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// PendingRequest is one row of PUT /__fixture/pending: a credential request as GET /v1/pending
// lists it, the broker's own row relayed as seeded, beside the approver whose list holds it. Its
// state is the one it was seeded with, pending or expired; a row seeded with none is pending, as a
// broker from before records had a state sends it, and is listed with none.
type PendingRequest struct {
	wire.PendingEntry
	Approver string `json:"approver"`
}

// Grant is one row of PUT /__fixture/grants: a live grant as GET /v1/grants?approver=<login>
// lists it, beside the login whose list holds it. That login is not the grant's own approver: the
// broker lists a grant to the person who approved it and to the operator of the session holding
// it, and a judged grant of a shared secret to every signed-in person.
type Grant struct {
	wire.ApproverGrantResp
	ListedFor string `json:"listedFor"`
}

// LauncherCredential is one row of PUT /__fixture/launcher-credentials: a live machine login as
// GET /v1/launcher-credentials?approver=<login> lists it, beside the login whose list holds it: a
// person's own machine's and pod's logins are on that person's list alone, and a service's login
// is on every signed-in person's.
type LauncherCredential struct {
	wire.LauncherCredentialResp
	ListedFor string `json:"listedFor"`
}

// MachineLogin is one row of PUT /__fixture/machine-logins: a record a typed code selects, as POST
// /v1/machine-logins/lookup resolves it. Deciding the record writes its decision back into Record,
// so a second lookup of the same code reports what the broker recorded. A record nobody decided
// whose expires_at has passed reads as expired, as the broker reads it, and refuses both
// decisions. A box-approve record (kind person_signin_approve) names, by SignInID, the sign-in
// its approval changes; it reads as revoked while no sign-in of that id, person and key is seeded.
type MachineLogin struct {
	Code     string              `json:"code"`
	Record   wire.RecordResponse `json:"record"`
	SignInID string              `json:"signInId,omitempty"`
}

// SignIn is one row of PUT /__fixture/signins: one person's sign-in on one machine, as GET
// /v1/person-signins lists it, beside the person it belongs to. Revoking it drops it from the
// list, as the real broker's revoke does.
type SignIn struct {
	wire.PersonSignInResp
	Person string `json:"person"`
}

// Decision is one entry of GET /__fixture/decisions: what Dispatch sent on a decision of a seeded
// record, including one the fake refused. BrowserHeader is the Dispatch-Approver-Browser header,
// null when the request had none; Scopes is the body's scopes, null when it had none.
type Decision struct {
	Action        string    `json:"action"`
	BrowserHeader *string   `json:"browserHeader"`
	RecordID      string    `json:"recordId"`
	Scopes        *[]string `json:"scopes"`
}

// DeviceGrant is the body of PUT /__fixture/device-grant: whether the fake's RFC 8414 metadata
// names RFC 8628's device grant, which is what Dispatch reads to decide whether to serve the
// machine-code page.
type DeviceGrant struct {
	Served bool `json:"served"`
}

// fixture answers a control route, and reports whether r named one. Each body is decoded with
// unknown members refused (readControlBody); a seed replaces the rows it seeds wholesale.
func (f *Fake) fixture(r request) (reply, bool) {
	if !strings.HasPrefix(r.path, "/__fixture/") {
		return reply{}, false
	}
	done := reply{http.StatusOK, okBody{OK: true}}
	switch {
	case r.Method == http.MethodPut && r.path == "/__fixture/pending":
		var rows []PendingRequest
		if refused, ok := readControlBody(r, &rows); !ok {
			return refused, true
		}
		f.state.pending, f.state.dismissals = orEmpty(rows), []wire.DismissResponse{}
	case r.Method == http.MethodPut && r.path == "/__fixture/grants":
		var rows []Grant
		if refused, ok := readControlBody(r, &rows); !ok {
			return refused, true
		}
		f.state.grants = orEmpty(rows)
	case r.Method == http.MethodPut && r.path == "/__fixture/launcher-credentials":
		var rows []LauncherCredential
		if refused, ok := readControlBody(r, &rows); !ok {
			return refused, true
		}
		f.state.launcherCredentials = orEmpty(rows)
	case r.Method == http.MethodPut && r.path == "/__fixture/machine-logins":
		var rows []MachineLogin
		if refused, ok := readControlBody(r, &rows); !ok {
			return refused, true
		}
		f.state.machineLogins = orEmpty(rows)
	case r.Method == http.MethodPut && r.path == "/__fixture/signins":
		var rows []SignIn
		if refused, ok := readControlBody(r, &rows); !ok {
			return refused, true
		}
		f.state.signIns = orEmpty(rows)
	case r.Method == http.MethodGet && r.path == "/__fixture/decisions":
		return reply{http.StatusOK, f.state.decisions}, true
	case r.Method == http.MethodPut && r.path == "/__fixture/device-grant":
		var body DeviceGrant
		if refused, ok := readControlBody(r, &body); !ok {
			return refused, true
		}
		f.state.deviceGrant = body.Served
	case r.Method == http.MethodPut && r.path == "/__fixture/reset":
		// e2e/fake-broker-helpers.ts's resetFakeBroker sends {}, which names nothing; an empty
		// body names nothing either.
		var body struct{}
		if len(bytes.TrimSpace(r.body)) > 0 {
			if refused, ok := readControlBody(r, &body); !ok {
				return refused, true
			}
		}
		f.state = emptyState()
	default:
		return reply{}, false
	}
	return done, true
}

// readControlBody decodes r's body, one JSON value, into into with unknown members refused, and
// answers 400 INVALID_FIXTURE naming the route and what did not decode (an unknown member by its
// name) when it does not. encoding/json matches a member's name to a field's without regard to
// case, so a member that differs from a known one in case alone is read as that one.
func readControlBody(r request, into any) (reply, bool) {
	decoder := json.NewDecoder(bytes.NewReader(r.body))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		if _, next := decoder.Token(); !errors.Is(next, io.EOF) {
			err = errors.New("the body holds more than one JSON value")
		}
	}
	if err != nil {
		return refusal(http.StatusBadRequest, "INVALID_FIXTURE", r.Method+" "+r.path+": "+err.Error()), false
	}
	return reply{}, true
}

// orEmpty is rows, or an empty list for a body of null, so every list the fake answers is a JSON
// array.
func orEmpty[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}

// TokenPrefix starts every access token the fake mints (Token): POST /v1/oauth/introspect answers
// such a token with the introspection it carries.
const TokenPrefix = "fake-broker-token."

// Token is an access token the fake's introspection answers answer for: TokenPrefix and answer's
// JSON, base64url-encoded without padding, as e2e/fake-broker-token.ts's fakeBrokerToken mints
// one. A real broker's tokens are opaque and its answer comes from the row each is stored in; a
// token of the fake carries its answer itself, so a caller that holds no address of the fake can
// still mint a token the fake calls live. The fake verifies no caller, so this gives a test
// nothing its fixture routes do not.
func Token(answer oauthwire.Introspection) string {
	// Introspection holds strings, numbers, booleans, a list of strings and a struct of strings,
	// each of which marshals.
	encoded, _ := json.Marshal(answer)
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(encoded)
}

// introspection is what the fake answers for token: the answer KnowToken told it, else the
// answer a token of TokenPrefix carries, decoded with unknown members refused, else not live, as a
// token the broker never issued is: {active: false} alone.
func (f *Fake) introspection(token string) oauthwire.Introspection {
	if answer, known := f.state.tokens[token]; known {
		return answer
	}
	encoded, minted := strings.CutPrefix(token, TokenPrefix)
	if !minted {
		return oauthwire.Introspection{}
	}
	// fake-broker-token.ts decodes with Buffer, which takes padding, so the fake takes it too.
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return oauthwire.Introspection{}
	}
	var answer oauthwire.Introspection
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil {
		return oauthwire.Introspection{}
	}
	if _, next := decoder.Token(); !errors.Is(next, io.EOF) {
		return oauthwire.Introspection{}
	}
	return answer
}
