package admincmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchcode"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	// Each credential the probe presents is random-looking, and shares no run of eight bytes with
	// another or with a word the probe prints, so that such a run in the output is that credential.
	probePodToken         = "Wq4Ub9Ta1Me6Ok3Yi8Rz"
	probeBrokerToken      = "Zb7Qm2Lx9Vr4Kt1Pw8Gc"
	probeReplacementToken = "Hn3Jd6Sf0Gy5Rc2Xe7Av"
	probeBearerToken      = "Fv2Np7Lc5Hr0Dz9Bs4Qk"
	// probeMarker is a word a service chose, which no output of the probe may hold.
	probeMarker = "SVCWORDS5713"
)

// serviceWords are the words a service writes around credential, the credential its request
// presented: control characters, the credential percent-encoded, \u-escaped and in base64, its
// first 8 and 12 bytes, and the credential itself.
func serviceWords(credential string) string {
	var percent, escaped strings.Builder
	for _, b := range []byte(credential) {
		fmt.Fprintf(&percent, "%%%02X", b)
	}
	for _, r := range credential {
		fmt.Fprintf(&escaped, `\u%04x`, r)
	}
	return strings.Join([]string{probeMarker, "\n\t\x1b[2K\x7f", percent.String(), escaped.String(),
		base64.StdEncoding.EncodeToString([]byte(credential)), base64.RawURLEncoding.EncodeToString([]byte(credential)),
		credential[:min(8, len(credential))], credential[:min(12, len(credential))], credential, probeMarker}, " ")
}

// printedForms are the texts by which output may carry credential: as it is, percent-encoded and
// \u-escaped in either case, in base64, and, with window set, each run of 8 of its bytes.
func printedForms(credential string, window bool) []string {
	var lower, upper, escapedLower, escapedUpper strings.Builder
	for _, b := range []byte(credential) {
		fmt.Fprintf(&lower, "%%%02x", b)
		fmt.Fprintf(&upper, "%%%02X", b)
	}
	for _, r := range credential {
		fmt.Fprintf(&escapedLower, `\u%04x`, r)
		fmt.Fprintf(&escapedUpper, `\u%04X`, r)
	}
	forms := []string{credential, lower.String(), upper.String(), escapedLower.String(), escapedUpper.String(),
		base64.StdEncoding.EncodeToString([]byte(credential)), base64.RawURLEncoding.EncodeToString([]byte(credential))}
	for i := 0; window && i+8 <= len(credential); i++ {
		forms = append(forms, credential[i:i+8])
	}
	return forms
}

// probeLine is a line of the probe's output: its verb and its key=value fields.
type probeLine struct {
	verb   string
	fields map[string]string
}

var (
	reportLine  = regexp.MustCompile(`^` + regexp.QuoteMeta(daemon.ReportPrefix) + ` (passed)((?: [a-z]+=[A-Za-z0-9_.:()-]+)+)$`)
	refusalLine = regexp.MustCompile(`^` + regexp.QuoteMeta(daemon.RefusalPrefix) + ` (refused|transient)((?: [a-z]+=[\x21-\x7e]+)+)$`)
	plainValue  = regexp.MustCompile(`^[A-Za-z0-9_.:()-]+$`)
)

// probeLines is each line of out, each of which must be of form: one of the probe's own, whose
// keys are each named once and whose values are plain words but for the decoder's wanted type.
func probeLines(t *testing.T, stream, out string, form *regexp.Regexp) []probeLine {
	t.Helper()
	var lines []probeLine
	for line := range strings.Lines(out) {
		match := form.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if match == nil || !strings.HasSuffix(line, "\n") {
			t.Errorf("%s holds %q, which is no line the probe writes", stream, line)
			continue
		}
		parsed := probeLine{verb: match[1], fields: map[string]string{}}
		for _, field := range strings.Fields(match[2]) {
			key, value, _ := strings.Cut(field, "=")
			if _, twice := parsed.fields[key]; twice || key != "wanted" && !plainValue.MatchString(value) {
				t.Errorf("%s holds %q, whose field %q is named twice or is no plain word", stream, line, field)
			}
			parsed.fields[key] = value
		}
		lines = append(lines, parsed)
	}
	return lines
}

// faultFields are the fields a refusal or transient line carries for a fault of service at step
// of kind, with facts as key=value.
func faultFields(service daemon.ProbeService, step daemon.ProbeStep, kind daemon.FaultKind, facts ...string) map[string]string {
	fields := map[string]string{"service": service.String(), "step": step.String(), "kind": kind.String()}
	for _, fact := range facts {
		key, value, _ := strings.Cut(fact, "=")
		fields[key] = value
	}
	return fields
}

func statusFact(status int) string { return "status=" + strconv.Itoa(status) }

// brokerCode and dispatchCode are the code fact of a refusal that names code: the code where its
// owner declares it, and that it is not printed otherwise.
func brokerCode(code string) string {
	if cipherclient.RegisteredCode(code) {
		return "code=" + code
	}
	return "code=(not-printed)"
}

func dispatchCode(code string) string {
	if dispatchcode.Known(code) {
		return "code=" + code
	}
	return "code=(not-printed)"
}

// decoderFact is the fact the probe prints of body, an answer its service reads into into: the byte
// Go's JSON decoder stopped at, or the type it wanted.
func decoderFact(t *testing.T, body string, into any) string {
	t.Helper()
	err := json.Unmarshal([]byte(body), into)
	var syntax *json.SyntaxError
	var shape *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return "offset=" + strconv.FormatInt(syntax.Offset, 10)
	case errors.As(err, &shape):
		return "wanted=" + strings.ReplaceAll(shape.Type.String(), " ", "")
	}
	t.Fatalf("the answer %q decodes (%v), so the row tests no decoder fact", body, err)
	return ""
}

//nolint:paralleltest // The command reads the process environment, replaces Go's process-wide loggers and uses http.DefaultTransport.
func TestProbeCredentialsCommand(t *testing.T) {
	const (
		host     = "services.example.test"
		trade    = "POST /v1/oauth/token"
		whoami   = "GET /api/v1/whoami"
		project  = "GET /api/v1/projects/EXAMPLE/legion/daemon"
		listener = "GET /v1/roles/legion-example-controller"
		inactive = `{"error":"unauthorized","code":"BROKER_TOKEN_NOT_ACTIVE"}`
		// words marks where an answer holds serviceWords of the credential its request presented, as
		// a JSON string; line where it holds them on one line of HTTP; raw where it holds the
		// credential alone; soon a time three seconds after the answer on the broker client's clock.
		words = "{words}"
		line  = "{line}"
		raw   = "{raw}"
		soon  = "{soon}"
	)
	session := dispatch.DaemonSession("EXAMPLE")
	type answer struct {
		status int
		body   string
		// raw, when status is 0, is the whole answer as written, and the connection closes after it.
		raw string
	}
	refuse := func(status int, body string) answer { return answer{status: status, body: body} }
	written := func(text string) answer { return answer{raw: text} }
	chunked := func(status, header, body string) answer {
		return written(fmt.Sprintf("HTTP/1.1 %s\r\nContent-Type: application/json\r\n%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n%s\r\n\r\n", status, header, len(body), body, line))
	}
	whole := `{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":"` + session + `"}`
	whoamiNaming := func(member string) string {
		return `{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":"` + session + `","` + member + `":` + words + `}`
	}
	type row struct {
		name string
		// answers are the stand-in's answers by request number; it answers each other request as a
		// working service does.
		answers                                                 map[int]answer
		dispatchBearer, listenerBearer, noIdentity, absentToken bool
		noConfig                                                bool
		issued                                                  string
		late                                                    int
		lateBy                                                  time.Duration
		dialFails                                               int
		exit                                                    int
		// first and final are the fields of stderr's first and last lines, and later those of a line
		// after its first; nil wants no such line.
		first, final, later map[string]string
		decodedAt           int
		decodedAs           func() any
		session             string
		listener            map[string]string
		requests            []string
	}
	held := map[string]string{"holder": "held", "state": "live"}
	retradeWith := func(body string) map[int]answer {
		return map[int]answer{2: refuse(401, inactive), 3: refuse(403, body)}
	}
	rows := []row{
		{name: "every check passes", requests: []string{trade, whoami, project, listener}},
		{name: "legion.yaml does not load", noConfig: true, exit: 1,
			final: faultFields(daemon.ServiceLegionConfig, daemon.StepConfig, daemon.KindUnreadable), requests: []string{}},
		{name: "the shared listener bearer", listenerBearer: true, exit: 1, requests: []string{},
			final: faultFields(daemon.ServiceEnvoyListener, daemon.StepConfig, daemon.KindSharedBearer, "setting="+daemon.SettingEnvoyTokenFile.String())},
		{name: "the shared Dispatch bearer", dispatchBearer: true, exit: 1, requests: []string{},
			final: faultFields(daemon.ServiceDispatch, daemon.StepConfig, daemon.KindSharedBearer, "setting="+daemon.SettingDispatchTokenBroker.String())},
		{name: "no local identity", noIdentity: true, exit: 1, requests: []string{},
			final: faultFields(daemon.ServiceLocalIdentity, daemon.StepConfig, daemon.KindUnset, "setting="+daemon.SettingMachineIdentity.String())},
		{name: "an unreadable pod token file", absentToken: true, exit: 1, requests: []string{},
			final: faultFields(daemon.ServiceLocalIdentity, daemon.StepTrade, daemon.KindUnreadable, "setting="+daemon.SettingMachineTokenFile.String())},
		{name: "the broker refuses a proof in words of its own, then trades", answers: map[int]answer{1: refuse(400, `{"error":"invalid_dpop_proof","error_description":`+words+`}`)},
			first: faultFields(daemon.ServiceSecretsBroker, daemon.StepTrade, daemon.KindRefused, statusFact(400), brokerCode("invalid_dpop_proof"))},
		{name: "the broker's token type is the token it issues, then it trades",
			answers: map[int]answer{1: refuse(200, `{"access_token":"`+probeBrokerToken+`","token_type":"`+probeBrokerToken+`","expires_in":3600}`)},
			first:   faultFields(daemon.ServiceSecretsBroker, daemon.StepTrade, daemon.KindWrongMember, "member="+daemon.MemberTokenType.String())},
		{name: "Dispatch asks for a new token and takes it", answers: map[int]answer{2: refuse(401, inactive)},
			first:    faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindRefused, statusFact(401), dispatchCode(cipherclient.TokenNotActiveCode)),
			requests: []string{trade, whoami, trade, whoami, project, listener}},
		{name: "Dispatch refuses the new token too", answers: map[int]answer{3: refuse(401, inactive), 5: refuse(401, inactive)}, exit: 1,
			first:    faultFields(daemon.ServiceDispatch, daemon.StepProjectRead, daemon.KindRefused, statusFact(401), dispatchCode(cipherclient.TokenNotActiveCode)),
			final:    faultFields(daemon.ServiceDispatch, daemon.StepProjectRead, daemon.KindRefused, statusFact(401), dispatchCode(cipherclient.TokenNotActiveCode)),
			requests: []string{trade, whoami, project, trade, project}},
		{name: "the broker refuses the trade Dispatch asked for in words of its own", exit: 1,
			answers:  retradeWith(`{"error":"access_denied","error_description":` + words + `}`),
			final:    faultFields(daemon.ServiceSecretsBroker, daemon.StepWhoami, daemon.KindRefused, statusFact(403), brokerCode("access_denied")),
			requests: []string{trade, whoami, trade}},
		{name: "the broker refuses the trade Dispatch asked for with a URL that holds the credential", exit: 1,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(400, `{"error":"invalid_grant","error_description":"see https://user:`+raw+`@docs.example.test/p?token=`+raw+`#`+raw+`"}`)},
			final:   faultFields(daemon.ServiceSecretsBroker, daemon.StepWhoami, daemon.KindRefused, statusFact(400), brokerCode("invalid_grant"))},
		{name: "the broker answers the trade Dispatch asked for with a 403 that names no error, then trades", answers: retradeWith(`{}`),
			first: faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindRefused, statusFact(401), dispatchCode(cipherclient.TokenNotActiveCode)),
			later: faultFields(daemon.ServiceSecretsBroker, daemon.StepWhoami, daemon.KindUnexpectedStatus, statusFact(403))},
		{name: "the broker refuses the trade the listener's lookup makes when the token ended", late: 3, lateBy: 20 * time.Second, exit: 1,
			answers: map[int]answer{
				1: refuse(200, `{"access_token":"`+probeBrokerToken+`","token_type":"DPoP","expires_in":11}`),
				4: refuse(403, `{"error":"access_denied","error_description":`+words+`}`),
			},
			final:    faultFields(daemon.ServiceSecretsBroker, daemon.StepRoleLookup, daemon.KindRefused, statusFact(403), brokerCode("access_denied")),
			requests: []string{trade, whoami, project, trade}},
		{name: "the broker refuses a renewal in words of its own while its token is live", late: 2,
			answers: map[int]answer{
				1: refuse(200, `{"access_token":"`+probeBrokerToken+`","token_type":"DPoP","expires_in":11,"credential_id":"`+probeMarker+`","credential_expires_at":"`+soon+`"}`),
				3: refuse(400, `{"error":"invalid_dpop_proof","error_description":`+words+`}`),
				5: refuse(400, `{"error":"invalid_dpop_proof","error_description":`+words+`}`),
			}},
		{name: "Dispatch refuses as Dispatch", answers: map[int]answer{2: refuse(403, `{"error":"Dispatch"}`)}, exit: 1,
			final: faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindRefused, statusFact(403))},
		{name: "Dispatch refuses the credential with a code it declares", answers: map[int]answer{2: refuse(401, `{"error":`+words+`,"code":"UNAUTHORIZED"}`)}, exit: 1,
			final: faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindRefused, statusFact(401), dispatchCode("UNAUTHORIZED"))},
		{name: "whoami names the credential as the session", answers: map[int]answer{2: refuse(200, whoamiNaming("session"))}, exit: 1,
			final: faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindSessionMismatch)},
		{name: "whoami names the credential as the project", answers: map[int]answer{2: refuse(200, whoamiNaming("project"))}, exit: 1,
			final: faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindProjectMismatch)},
		{name: "whoami names no owner", answers: map[int]answer{2: refuse(200, `{"kind":"agent","owner":null,"project":"EXAMPLE","scopes":[],"service":null,"session":"`+session+`"}`)}, exit: 1,
			final: faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindOwnerMissing)},
		{name: "whoami names the credential as the owner of a project it cannot read", exit: 1,
			answers: map[int]answer{2: refuse(200, whoamiNaming("owner")), 3: refuse(404, `{"error":`+words+`,"code":"PROJECT_NOT_FOUND"}`)},
			final:   faultFields(daemon.ServiceDispatch, daemon.StepProjectRead, daemon.KindRefused, statusFact(404), dispatchCode(dispatch.ProjectNotFound))},
		{name: "Dispatch redirects to a host the credential names, then answers",
			answers: map[int]answer{2: written("HTTP/1.1 302 Found\r\nLocation: http://" + raw + ".example.test/api/v1/whoami\r\nContent-Length: 0\r\n\r\n")},
			first:   faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindRedirectedElsewhere, statusFact(302))},
		{name: "Dispatch sends the credential after its whole answer",
			answers: map[int]answer{2: written(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s%s", len(whole), whole, line))}},
		{name: "Dispatch's refusal with a proof nonce ends in a trailer line that does not parse, then it answers",
			answers: map[int]answer{2: chunked("400 Bad Request", "DPoP-Nonce: nonce\r\n", `{"error":"refused"}`)},
			first:   faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindUnread, statusFact(400))},
		{name: "the connection to Dispatch fails in words of the network's own, then it answers", dialFails: 1,
			first: faultFields(daemon.ServiceDispatch, daemon.StepWhoami, daemon.KindUnanswered, "network="+daemon.NetworkDial.String())},
		{name: "the broker's token is the Dispatch session", issued: session, session: "withheld"},
		{name: "the listener names the credential as the holder", answers: map[int]answer{4: refuse(200, `{"holder":`+words+`,"holder_state":"live"}`)}},
		{name: "the listener names a holder in a state of its own words", answers: map[int]answer{4: refuse(200, `{"holder":"controller-session","holder_state":`+words+`}`)}, exit: 1,
			final: faultFields(daemon.ServiceEnvoyListener, daemon.StepRoleLookup, daemon.KindUnexpectedState)},
		{name: "the listener names a holder in a state outside its declared states", answers: map[int]answer{4: refuse(200, `{"holder":"controller-session","holder_state":"lapsed"}`)}, exit: 1,
			final: faultFields(daemon.ServiceEnvoyListener, daemon.StepRoleLookup, daemon.KindUnexpectedState)},
		{name: "the role is unclaimed", answers: map[int]answer{4: refuse(404, `{"error":"no holder","reason":"unclaimed"}`)}, listener: map[string]string{"holder": "none"}},
		{name: "the listener's 200 names no holder", answers: map[int]answer{4: refuse(200, `{"holder":""}`)}, exit: 1,
			final: faultFields(daemon.ServiceEnvoyListener, daemon.StepRoleLookup, daemon.KindNoHolder, statusFact(200))},
		{name: "the listener's lookup fails", answers: map[int]answer{4: refuse(500, `{"error":`+words+`}`)}, exit: 1,
			final: faultFields(daemon.ServiceEnvoyListener, daemon.StepRoleLookup, daemon.KindRefused, statusFact(500))},
		{name: "the listener's 404 is not JSON", answers: map[int]answer{4: refuse(404, `{"error":`+words)}, exit: 1, decodedAt: 4,
			decodedAs: func() any { return &listenerwire.RoleRefusal{} },
			final:     faultFields(daemon.ServiceEnvoyListener, daemon.StepRoleLookup, daemon.KindNotJSON, statusFact(404))},
		{name: "the listener's 404 is JSON of another shape", answers: map[int]answer{4: refuse(404, `{"error":404,"reason":`+words+`}`)}, exit: 1, decodedAt: 4,
			decodedAs: func() any { return &listenerwire.RoleRefusal{} },
			final:     faultFields(daemon.ServiceEnvoyListener, daemon.StepRoleLookup, daemon.KindWrongShape, statusFact(404))},
	}
	// Each malformed answer of this one table answers each service in turn: the broker's first
	// trade, Dispatch's whoami and the listener's role lookup. Each path must say it by the same
	// fields, and print no word of it. The probe refuses it, or says it and asks again.
	for _, service := range []struct {
		name      string
		service   daemon.ProbeService
		step      daemon.ProbeStep
		request   int
		decodedAs func() any
		// decodeStatus says the service's failure to decode its answer carries the answer's status.
		decodeStatus               bool
		refusal, ownCode, outage   answer
		refusalFacts, ownCodeFacts []string
		ownCodeKind                daemon.FaultKind
		outageFacts                []string
	}{
		{
			name: "the broker's trade", service: daemon.ServiceSecretsBroker, step: daemon.StepTrade, request: 1,
			decodedAs: func() any {
				return &struct {
					AccessToken string `json:"access_token"`
				}{}
			},
			refusal: refuse(403, `{"error":"access_denied","error_description":`+words+`}`), refusalFacts: []string{statusFact(403), brokerCode("access_denied")},
			ownCode: refuse(400, `{"error":`+words+`}`), ownCodeKind: daemon.KindRefused, ownCodeFacts: []string{statusFact(400), "code=(not-printed)"},
			outage: refuse(503, `{"error":"temporarily_unavailable","error_description":`+words+`}`), outageFacts: []string{statusFact(503), brokerCode("temporarily_unavailable")},
		},
		{
			name: "Dispatch's whoami", service: daemon.ServiceDispatch, step: daemon.StepWhoami, request: 2,
			decodedAs: func() any { return &dispatch.Caller{} },
			refusal:   refuse(403, `{"error":`+words+`,"code":"FORBIDDEN"}`), refusalFacts: []string{statusFact(403), dispatchCode("FORBIDDEN")},
			ownCode: refuse(403, `{"error":"refused","code":`+words+`}`), ownCodeKind: daemon.KindRefused, ownCodeFacts: []string{statusFact(403), "code=(not-printed)"},
			outage: refuse(503, `{"error":`+words+`}`), outageFacts: []string{statusFact(503)},
		},
		{
			name: "the listener's role lookup", service: daemon.ServiceEnvoyListener, step: daemon.StepRoleLookup, request: 4,
			decodedAs: func() any { return &listenerwire.RoleHolder{} }, decodeStatus: true,
			refusal: refuse(403, `{"error":`+words+`}`), refusalFacts: []string{statusFact(403)},
			ownCode: refuse(404, `{"error":"refused","reason":`+words+`}`), ownCodeKind: daemon.KindUnexpectedReason, ownCodeFacts: []string{statusFact(404)},
			outage: refuse(503, `{"error":`+words+`}`), outageFacts: []string{statusFact(503)},
		},
	} {
		var decodeFacts []string
		if service.decodeStatus {
			decodeFacts = append(decodeFacts, statusFact(200))
		}
		for _, malformed := range []struct {
			name   string
			answer answer
			kind   daemon.FaultKind
			facts  []string
			decode bool
		}{
			{name: "is not JSON", answer: refuse(200, `{"access_token":`+words+`,"session":`+words+`,"holder":`+words+` `+probeMarker+`}`),
				kind: daemon.KindNotJSON, facts: decodeFacts, decode: true},
			{name: "is JSON of another shape", answer: refuse(200, `{"access_token":[`+words+`],"session":[`+words+`],"holder":[`+words+`]}`),
				kind: daemon.KindWrongShape, facts: decodeFacts, decode: true},
			{name: "redirects to a Location that holds the credential and does not parse",
				answer: written("HTTP/1.1 302 Found\r\nLocation: http://[" + raw + "/\r\nContent-Length: 0\r\n\r\n"), kind: daemon.KindLocationUnparsed, facts: []string{statusFact(302)}},
			{name: "has a status code that holds the credential", answer: written("HTTP/1.1 2" + raw + " OK\r\nContent-Length: 0\r\n\r\n"), kind: daemon.KindUnread},
			{name: "has a header line of the service's words", answer: written("HTTP/1.1 200 OK\r\n" + line + "\r\nContent-Length: 0\r\n\r\n"), kind: daemon.KindUnread},
			{name: "ends early under a reason phrase of the service's words",
				answer: written("HTTP/1.1 200 " + line + "\r\nContent-Type: application/json\r\nContent-Length: 4000\r\n\r\n{\"holder\":" + words),
				kind:   daemon.KindUnread, facts: []string{statusFact(200)}},
			{name: "ends in a trailer line that does not parse", answer: chunked("200 OK", "", `{"holder":`+words+`}`), kind: daemon.KindUnread, facts: []string{statusFact(200)}},
			{name: "closes the connection before it answers", answer: written(""), kind: daemon.KindUnanswered, facts: []string{"network=" + daemon.NetworkOther.String()}},
			{name: "refuses in words of its own", answer: service.refusal, kind: daemon.KindRefused, facts: service.refusalFacts},
			{name: "refuses with a code of its own words", answer: service.ownCode, kind: service.ownCodeKind, facts: service.ownCodeFacts},
			{name: "is out of service in words of its own", answer: service.outage, kind: daemon.KindOutage, facts: service.outageFacts},
		} {
			r := row{name: service.name + " " + malformed.name, answers: map[int]answer{service.request: malformed.answer},
				first: faultFields(service.service, service.step, malformed.kind, malformed.facts...), exit: -1}
			if malformed.decode {
				r.decodedAt, r.decodedAs = service.request, service.decodedAs
			}
			rows = append(rows, r)
		}
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Logf("want first=%v final=%v later=%v", tc.first, tc.final, tc.later)
			var mu sync.Mutex
			var requests []string
			bodies := map[int]string{}
			var dials int
			token := cmp.Or(tc.issued, probeBrokerToken)
			// The probe's clock, its broker client's time and what it waits on before it runs a check
			// again, moves only when the probe waits on it or a late answer moves it, so no row depends
			// on how fast the test runs, and no row waits in real time.
			clock := &probeClock{now: time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)}
			priorClock := probeCredentialsClock
			probeCredentialsClock = clock
			t.Cleanup(func() { probeCredentialsClock = priorClock })
			// presentedBy is the credential request r presents: the subject token of a trade, and the
			// broker token otherwise.
			presentedBy := func(r *http.Request) string {
				if r.Method+" "+r.URL.Path == trade {
					return r.PostFormValue("subject_token")
				}
				return strings.TrimPrefix(r.Header.Get("Authorization"), "DPoP ")
			}
			echoing := func(text, credential string) string {
				quoted, err := json.Marshal(serviceWords(credential))
				if err != nil {
					t.Fatal(err)
				}
				return strings.NewReplacer(words, string(quoted), line, strings.ReplaceAll(serviceWords(credential), "\n", " "), raw, credential,
					soon, clock.Now().Add(3*time.Second).Format(time.RFC3339)).Replace(text)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.Method + " " + r.URL.Path
				credential := presentedBy(r)
				mu.Lock()
				requests = append(requests, key)
				request := len(requests)
				given, found := tc.answers[request]
				if key == trade && request > 1 && !found {
					token = probeReplacementToken
				}
				issued := token
				mu.Unlock()
				if request == tc.late {
					clock.advance(cmp.Or(tc.lateBy, 2500*time.Millisecond))
				}
				if key != trade && (credential != issued || r.Header.Get("DPoP") == "" || r.Header.Get(dispatch.DaemonContractHeader) != "") {
					t.Errorf("%s did not present the broker's token with a proof, or declared the daemon contract", key)
				}
				w.Header().Set("Content-Type", "application/json")
				if found && given.status == 0 {
					rawAnswer(t, w, echoing(given.raw, credential))
					return
				}
				if found {
					body := echoing(given.body, credential)
					mu.Lock()
					bodies[request] = body
					mu.Unlock()
					w.WriteHeader(given.status)
					_, _ = io.WriteString(w, body)
					return
				}
				switch key {
				case trade:
					fmt.Fprintf(w, `{"access_token":%q,"token_type":"DPoP","expires_in":3600,"issued_token_type":"urn:ietf:params:oauth:token-type:access_token"}`, issued)
				case whoami:
					fmt.Fprintf(w, `{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":%q}`, session)
				case project:
					_, _ = io.WriteString(w, `null`)
				case listener:
					_, _ = io.WriteString(w, `{"holder":"controller-session","holder_state":"live"}`)
				default:
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			t.Cleanup(server.Close)
			transport := defaultTransport.Clone()
			transport.Proxy = nil
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if address != host+":80" {
					return nil, fmt.Errorf("unexpected address %s", address)
				}
				mu.Lock()
				dials++
				failed := dials == tc.dialFails
				mu.Unlock()
				if failed {
					return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New(serviceWords(probeBrokerToken))}
				}
				return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
			}
			prior := http.DefaultTransport
			http.DefaultTransport = transport
			t.Cleanup(func() { http.DefaultTransport = prior; transport.CloseIdleConnections() })

			dir := t.TempDir()
			put := func(name, text string) string {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			t.Setenv("AGENT_SECRETS_URL", server.URL)
			t.Setenv("AGENT_SECRETS_KEY_DIR", "")
			tokenFile := filepath.Join(dir, "pod-token")
			if !tc.absentToken {
				tokenFile = put("pod-token", probePodToken)
			}
			t.Setenv("AGENT_SECRETS_MACHINE_TOKEN_FILE", tokenFile)
			t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", map[bool]string{false: "kubernetes", true: ""}[tc.noIdentity])
			config := `project: EXAMPLE
postgres_dsn: postgres://legion@127.0.0.1:1/legion
state_dir: ./state
bind: 192.0.2.10
daemon_url: http://192.0.2.10:13370
envoy_url: http://` + host + `
operator_token_file: ./operator-token
dispatch_url: http://` + host + `
nats_urls: [nats://nats.example.test:4222]
projects:
  EXAMPLE: {}
github_apps:
  implement: {app_id: "1", private_key_command: "exit 1"}
  review: {app_id: "2", private_key_command: "exit 1"}
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    storage_class: test
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    agent_secrets:
      url: https://secrets.example.test
      token_file: /var/run/legion/exchange-token
      exchange_audience: legion-broker-exchange
`
			if tc.dispatchBearer {
				put("dispatch-token", probeBearerToken)
				config += "dispatch_token_file: ./dispatch-token\n"
			} else {
				config += "dispatch_token_broker: true\n"
			}
			if tc.listenerBearer {
				put("envoy-token", probeBearerToken)
				config += "envoy_token_file: ./envoy-token\n"
			}
			configPath := put("legion.yaml", config)
			if tc.noConfig {
				configPath = filepath.Join(dir, "absent.yaml")
			}

			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var stdout, stderr, logged, slogged bytes.Buffer
			priorSlog, priorLog, priorFlags := slog.Default(), log.Writer(), log.Flags()
			slog.SetDefault(slog.New(slog.NewTextHandler(&slogged, &slog.HandlerOptions{Level: slog.LevelDebug})))
			log.SetOutput(&logged)
			code := run(ctx, []string{"legion", "probe-credentials", "--config", configPath}, &stdout, &stderr)
			slog.SetDefault(priorSlog)
			log.SetOutput(priorLog)
			log.SetFlags(priorFlags)
			t.Logf("exit %d", code)

			// printed is all the command printed: its two streams, and Go's process-wide loggers.
			printed := stdout.String() + stderr.String() + logged.String() + slogged.String()
			for _, b := range []byte(printed) {
				if b != '\n' && (b < 0x20 || b > 0x7e) {
					t.Fatalf("the command printed the byte %#x, which no line of the probe holds:\n%q", b, printed)
				}
			}
			if strings.Contains(printed, probeMarker) {
				t.Errorf("the command printed words a service or the network chose:\n%q", printed)
			}
			for _, presented := range []string{probePodToken, probeBrokerToken, probeReplacementToken, probeBearerToken} {
				for _, form := range printedForms(presented, true) {
					if strings.Contains(printed, form) {
						t.Fatalf("the command printed %q, a form or a run of a credential it presented:\n%q", form, printed)
					}
				}
			}
			if tc.issued != "" && strings.Contains(stdout.String()+stderr.String(), tc.issued) {
				t.Fatalf("the command printed the token the broker issued:\n%q", printed)
			}
			if logged.Len() != 0 || slogged.Len() != 0 {
				t.Errorf("Go's process-wide loggers printed %q and %q while the probe ran, want nothing", logged.String(), slogged.String())
			}

			refusals := probeLines(t, "stderr", stderr.String(), refusalLine)
			report := probeLines(t, "stdout", stdout.String(), reportLine)
			// Each failure the probe says and runs again is one wait, on the probe's own clock.
			if transient := len(slices.DeleteFunc(slices.Clone(refusals), func(line probeLine) bool { return line.verb != "transient" })); clock.waited() != transient {
				t.Errorf("the probe waited %d times on its clock and said %d failures it ran again, want one wait for each:\n%s", clock.waited(), transient, stderr.String())
			}
			first, final := maps.Clone(tc.first), maps.Clone(tc.final)
			if tc.decodedAs != nil {
				mu.Lock()
				body, sent := bodies[tc.decodedAt]
				mu.Unlock()
				if !sent {
					t.Fatalf("the stand-in never sent request %d its answer, so there is no decoder fact to look for", tc.decodedAt)
				}
				key, value, _ := strings.Cut(decoderFact(t, body, tc.decodedAs()), "=")
				for _, fields := range []map[string]string{first, final} {
					if fields != nil {
						fields[key] = value
					}
				}
			}
			switch {
			case first != nil && (len(refusals) == 0 || !maps.Equal(refusals[0].fields, first)):
				t.Errorf("stderr's first line is %+v, want the fields %v:\n%s", refusals, first, stderr.String())
			case final != nil && (len(refusals) == 0 || refusals[len(refusals)-1].verb != "refused" || !maps.Equal(refusals[len(refusals)-1].fields, final)):
				t.Errorf("stderr's last line is %+v, want a refusal with the fields %v:\n%s", refusals, final, stderr.String())
			case tc.later != nil && !slices.ContainsFunc(refusals[min(1, len(refusals)):], func(line probeLine) bool { return maps.Equal(line.fields, tc.later) }):
				t.Errorf("stderr is %+v, want a line after its first with the fields %v:\n%s", refusals, tc.later, stderr.String())
			case first == nil && final == nil && len(refusals) != 0:
				t.Errorf("stderr is %q, want no line", stderr.String())
			}
			for i, line := range refusals {
				if line.verb == "refused" && i != len(refusals)-1 {
					t.Errorf("stderr holds a refusal before its last line:\n%s", stderr.String())
				}
			}
			exit := tc.exit
			if exit == -1 {
				// A malformed answer of the shared table is refused, or said and asked for again.
				exit = map[bool]int{false: 0, true: 1}[len(refusals) > 0 && refusals[0].verb == "refused"]
			}
			if code != exit || ctx.Err() != nil {
				t.Errorf("exit %d (context %v), want %d before the deadline; stderr:\n%s", code, ctx.Err(), exit, stderr.String())
			}
			if exit == 0 {
				want := []map[string]string{
					{"service": daemon.ServiceDispatch.String(), "credential": "broker", "session": cmp.Or(tc.session, session)},
					{"service": daemon.ServiceEnvoyListener.String(), "credential": "broker"},
				}
				if tc.listener != nil {
					maps.Copy(want[1], tc.listener)
				} else {
					maps.Copy(want[1], held)
				}
				if len(report) != 2 || !maps.Equal(report[0].fields, want[0]) || !maps.Equal(report[1].fields, want[1]) {
					t.Errorf("stdout is %+v, want the fields %v:\n%s", report, want, stdout.String())
				}
			} else if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want no result on a refusal", stdout.String())
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.requests != nil && !slices.Equal(requests, tc.requests) {
				t.Errorf("requests = %v, want %v", requests, tc.requests)
			}
			for request := range tc.answers {
				if tc.requests == nil && len(requests) < request {
					t.Errorf("requests = %v, so the probe never asked for the answer to request %d", requests, request)
				}
			}
		})
	}
}

// probeClock is the probe's clock in TestProbeCredentialsCommand, which moves only when the test
// moves it or the probe waits on it.
type probeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits int
}

func (c *probeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Sleep is a wait of the probe before it runs a check again: it moves the clock by d at once.
func (c *probeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.waits++
	return nil
}

func (c *probeClock) waited() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.waits
}

func (c *probeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// rawAnswer writes answer on the request's connection as it is, and closes the connection.
func rawAnswer(t *testing.T, w http.ResponseWriter, answer string) {
	t.Helper()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("take the connection to write the answer: %v", err)
		return
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, answer); err != nil {
		t.Errorf("write the answer: %v", err)
	}
}
