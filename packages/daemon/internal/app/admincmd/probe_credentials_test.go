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
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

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

//nolint:paralleltest // The command reads the process environment, replaces Go's process-wide loggers and uses http.DefaultTransport.
func TestProbeCredentialsCommand(t *testing.T) {
	const (
		host     = "services.example.test"
		trade    = "POST /v1/oauth/token"
		whoami   = "GET /api/v1/whoami"
		project  = "GET /api/v1/projects/EXAMPLE/legion/daemon"
		listener = "GET /v1/roles/legion-example-controller"
		metadata = "GET /computeMetadata/v1/instance/service-accounts/default/identity"
		inactive = `{"error":"unauthorized","code":"BROKER_TOKEN_NOT_ACTIVE"}`
		// words marks where an answer holds serviceWords of the credential its request presented, as
		// a JSON string; line where it holds them on one line of HTTP; raw where it holds the
		// credential alone; soon a time three seconds after the answer on the broker client's clock.
		words = "{words}"
		line  = "{line}"
		raw   = "{raw}"
		soon  = "{soon}"
	)
	const session = "legion-daemon:EXAMPLE"
	type answer struct {
		status int
		body   string
		// raw, when status is 0, is the whole answer as written, and the connection closes after it.
		raw  string
		hold bool
	}
	refuse := func(status int, body string) answer { return answer{status: status, body: body} }
	written := func(text string) answer { return answer{raw: text} }
	partialBody := func(status string, hold bool) answer {
		return answer{raw: "HTTP/1.1 " + status + "\r\nContent-Type: application/json\r\nContent-Length: 40\r\n\r\n{", hold: hold}
	}
	chunked := func(status, header, body string) answer {
		return written(fmt.Sprintf("HTTP/1.1 %s\r\nContent-Type: application/json\r\n%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n%s\r\n\r\n", status, header, len(body), body, line))
	}
	whole := `{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":"` + session + `"}`
	whoamiNaming := func(member string) string {
		return `{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":"` + session + `","` + member + `":` + words + `}`
	}
	shortToken := refuse(200, `{"access_token":"`+probeBrokerToken+`","token_type":"DPoP","expires_in":11}`)
	redirectElsewhere := written("HTTP/1.1 302 Found\r\nLocation: http://" + raw + ".example.test/\r\nContent-Length: 0\r\n\r\n")
	redirectHere := written("HTTP/1.1 302 Found\r\nLocation: /api/v1/whoami\r\nContent-Length: 0\r\n\r\n")
	badLocation := written("HTTP/1.1 302 Found\r\nLocation: http://[" + raw + "/\r\nContent-Length: 0\r\n\r\n")
	badStatus := written("HTTP/1.1 2" + raw + " OK\r\nContent-Length: 0\r\n\r\n")
	badHeader := written("HTTP/1.1 200 OK\r\n" + line + "\r\nContent-Length: 0\r\n\r\n")
	shortBody := written("HTTP/1.1 200 " + line + "\r\nContent-Type: application/json\r\nContent-Length: 4000\r\n\r\n{\"holder\":" + words)
	extraBody := written(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s%s", len(whole), whole, line))
	badTrailer := chunked("200 OK", "", `{"holder":`+words+`}`)
	noAnswer := written("")
	storedFile := written("HTTP/1.1 200 OK\r\nContent-Disposition: attachment\r\nContent-Length: 4\r\n\r\nnull")
	type row struct {
		name                                                    string
		answers                                                 map[int]answer
		dispatchBearer, listenerBearer, noIdentity, absentToken bool
		noConfig, stopped, timedOut, dispatchDown               bool
		metadataIdentity                                        bool
		brokerWaits                                             int
		issued                                                  string
		late, dialFails, interruptedDial                        int
		stopOnRead                                              int
		lateBy, clockElapsed                                    time.Duration
		parentLimit                                             time.Duration
		interruptedErr                                          error
		exit                                                    int
		stdout, stderr                                          string
		requests                                                []string
	}
	rows := []row{
		{
			name: "every check passes", exit: 0,
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "a passing report withholds a token found in the redaction marker", exit: 0,
			issued:   "credential",
			stdout:   "legion: probe output withheld\nlegion: probe output withheld\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "a refusal withholds a token found in the redaction marker", exit: 1,
			issued:   "credential",
			answers:  map[int]answer{2: refuse(403, `{"error":"forbidden","code":"ORIGIN_REFUSED"}`)},
			stderr:   "legion: probe output withheld\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami status survives the project read", exit: 0,
			answers: map[int]answer{3: refuse(201, `null`)},
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "the broker token equals the Dispatch session", exit: 0,
			issued: session,
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=withheld\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "the listener names the credential as holder", exit: 0,
			answers: map[int]answer{4: refuse(200, `{"holder":`+words+`,"holder_state":"live"}`)},
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "unresponsive", exit: 0,
			answers: map[int]answer{4: refuse(200, `{"holder":"controller-session","holder_state":"unresponsive"}`)},
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=unresponsive\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "the role is unclaimed", exit: 0,
			answers: map[int]answer{4: refuse(404, `{"error":"no holder","reason":"unclaimed"}`)},
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=404 holder=none\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "legion.yaml does not load", exit: 1,
			noConfig: true,
			stderr:   "legion probe-credentials: refused service=legion-config step=config kind=unreadable\n",
			requests: []string{},
		},
		{
			name: "the shared listener bearer", exit: 1,
			listenerBearer: true,
			stderr:         "legion probe-credentials: refused service=envoy-listener step=config kind=shared-bearer setting=envoy_token_file\n",
			requests:       []string{},
		},
		{
			name: "the shared Dispatch bearer", exit: 1,
			dispatchBearer: true,
			stderr:         "legion probe-credentials: refused service=dispatch step=config kind=shared-bearer setting=dispatch_token_broker\n",
			requests:       []string{},
		},
		{
			name: "no local identity", exit: 1,
			noIdentity: true,
			stderr:     "legion probe-credentials: refused service=local-identity step=config kind=unset setting=AGENT_SECRETS_MACHINE_IDENTITY\n",
			requests:   []string{},
		},
		{
			name: "an unreadable pod token file", exit: 1,
			absentToken: true,
			stderr:      "legion probe-credentials: refused service=local-identity step=trade kind=unreadable setting=AGENT_SECRETS_MACHINE_TOKEN_FILE\n",
			requests:    []string{},
		},
		{
			name: "metadata refuses the identity token request", exit: 1,
			metadataIdentity: true,
			answers:          map[int]answer{1: refuse(403, `{"error":`+words+`}`)},
			stderr:           "legion probe-credentials: refused service=local-identity step=trade kind=refused status=403\n",
			requests:         []string{"GET /computeMetadata/v1/instance/service-accounts/default/identity"},
		},
		{
			name: "the broker hangs without answering the trade", exit: 1,
			parentLimit: 300 * time.Millisecond,
			answers:     map[int]answer{1: {hold: true}},
			stderr:      "legion probe-credentials: refused service=secrets-broker step=trade kind=timed-out\n",
			requests:    []string{"POST /v1/oauth/token"},
		},
		{
			name: "the caller stops before the request", exit: 1,
			stopped:  true,
			stderr:   "legion probe-credentials: refused service=unknown step=unknown kind=stopped\n",
			requests: []string{},
		},
		{
			name: "the caller deadline passed before the request", exit: 1,
			timedOut: true,
			stderr:   "legion probe-credentials: refused service=unknown step=unknown kind=timed-out\n",
			requests: []string{},
		},
		{
			name: "broker trade refused with a registered code", exit: 1,
			answers:  map[int]answer{1: refuse(400, `{"error":"invalid_grant","error_description":"see https://user:`+raw+`@docs.example.test/p?token=`+raw+`#`+raw+`"}`)},
			stderr:   "legion probe-credentials: refused service=secrets-broker step=trade kind=refused status=400 code=invalid_grant\n",
			requests: []string{trade},
		},
		{
			name: "broker trade refused with an undeclared code", exit: 1,
			answers:  map[int]answer{1: refuse(400, `{"error":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=secrets-broker step=trade kind=refused status=400 code=(not-printed)\n",
			requests: []string{trade},
		},
		{
			name: "broker trade outage", exit: 0,
			answers: map[int]answer{1: refuse(503, `{"error":"temporarily_unavailable","error_description":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=outage status=503 code=temporarily_unavailable\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade unexpected status", exit: 0,
			answers: map[int]answer{1: refuse(403, `{}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=unexpected-status status=403\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade not JSON", exit: 0,
			answers: map[int]answer{1: refuse(200, `!`+words)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=not-json status=200 offset=1\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong shape", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":[`+words+`]}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-shape status=200 wanted=string\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong access_token", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":"","token_type":"DPoP","expires_in":3600}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-member status=200 member=access_token\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong token_type", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":`+words+`,"token_type":`+words+`,"expires_in":3600}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-member status=200 member=token_type\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong refresh_token", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"refresh_token":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-member status=200 member=refresh_token\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong expires_in", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":0}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-member status=200 member=expires_in\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong credential_expires_at", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"credential_expires_at":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-member status=200 member=credential_expires_at\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong approve_request.state", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"approve_request":{"state":`+words+`}}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-member status=200 member=approve_request.state\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade wrong approve_request.expires_at", exit: 0,
			answers: map[int]answer{1: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"approve_request":{"state":"pending","expires_at":`+words+`}}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=wrong-member status=200 member=approve_request.expires_at\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade redirected elsewhere", exit: 0,
			answers: map[int]answer{1: redirectElsewhere},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=redirected-elsewhere status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade location unparsed", exit: 0,
			answers: map[int]answer{1: badLocation},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=location-unparsed status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade answer unread", exit: 0,
			answers: map[int]answer{1: badStatus},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=answer-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade header unread", exit: 0,
			answers: map[int]answer{1: badHeader},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=header-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade unread trailer", exit: 0,
			answers: map[int]answer{1: badTrailer},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=unread status=200\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker trade unanswered", exit: 0,
			answers: map[int]answer{1: noAnswer},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=unanswered network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami refused with a registered code", exit: 1,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(400, `{"error":"invalid_grant","error_description":"see https://user:`+raw+`@docs.example.test/p?token=`+raw+`#`+raw+`"}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: refused service=secrets-broker step=whoami kind=refused status=400 code=invalid_grant\n",
			requests: []string{trade, whoami, trade},
		},
		{
			name: "broker whoami refused with an undeclared code", exit: 1,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(400, `{"error":`+words+`}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: refused service=secrets-broker step=whoami kind=refused status=400 code=(not-printed)\n",
			requests: []string{trade, whoami, trade},
		},
		{
			name: "broker whoami outage", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(503, `{"error":"temporarily_unavailable","error_description":`+words+`}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=outage status=503 code=temporarily_unavailable\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami unexpected status", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(403, `{}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=unexpected-status status=403\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami not JSON", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `!`+words)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=not-json status=200 offset=1\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong shape", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":[`+words+`]}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-shape status=200 wanted=string\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong access_token", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":"","token_type":"DPoP","expires_in":3600}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-member status=200 member=access_token\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong token_type", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":`+words+`,"token_type":`+words+`,"expires_in":3600}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-member status=200 member=token_type\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong refresh_token", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"refresh_token":`+words+`}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-member status=200 member=refresh_token\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong expires_in", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":0}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-member status=200 member=expires_in\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong credential_expires_at", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"credential_expires_at":`+words+`}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-member status=200 member=credential_expires_at\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong approve_request.state", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"approve_request":{"state":`+words+`}}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-member status=200 member=approve_request.state\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami wrong approve_request.expires_at", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"approve_request":{"state":"pending","expires_at":`+words+`}}`)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=wrong-member status=200 member=approve_request.expires_at\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami redirected elsewhere", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: redirectElsewhere},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=redirected-elsewhere status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami location unparsed", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: badLocation},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=location-unparsed status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami answer unread", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: badStatus},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=answer-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami header unread", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: badHeader},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=header-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami unread trailer", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: badTrailer},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=unread status=200\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker whoami unanswered", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive), 3: noAnswer},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: transient service=secrets-broker step=whoami kind=unanswered network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, trade, whoami, project, listener},
		},
		{
			name: "broker role-lookup refused with a registered code", exit: 1,
			late:     3,
			lateBy:   20 * time.Second,
			answers:  map[int]answer{1: shortToken, 4: refuse(400, `{"error":"invalid_grant","error_description":"see https://user:`+raw+`@docs.example.test/p?token=`+raw+`#`+raw+`"}`)},
			stderr:   "legion probe-credentials: refused service=secrets-broker step=role-lookup kind=refused status=400 code=invalid_grant\n",
			requests: []string{trade, whoami, project, trade},
		},
		{
			name: "broker role-lookup refused with an undeclared code", exit: 1,
			late:     3,
			lateBy:   20 * time.Second,
			answers:  map[int]answer{1: shortToken, 4: refuse(400, `{"error":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=secrets-broker step=role-lookup kind=refused status=400 code=(not-printed)\n",
			requests: []string{trade, whoami, project, trade},
		},
		{
			name: "broker role-lookup outage", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(503, `{"error":"temporarily_unavailable","error_description":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=outage status=503 code=temporarily_unavailable\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup unexpected status", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(403, `{}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=unexpected-status status=403\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup not JSON", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `!`+words)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=not-json status=200 offset=1\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong shape", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":[`+words+`]}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-shape status=200 wanted=string\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong access_token", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":"","token_type":"DPoP","expires_in":3600}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-member status=200 member=access_token\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong token_type", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":`+words+`,"token_type":`+words+`,"expires_in":3600}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-member status=200 member=token_type\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong refresh_token", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"refresh_token":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-member status=200 member=refresh_token\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong expires_in", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":0}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-member status=200 member=expires_in\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong credential_expires_at", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"credential_expires_at":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-member status=200 member=credential_expires_at\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong approve_request.state", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"approve_request":{"state":`+words+`}}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-member status=200 member=approve_request.state\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup wrong approve_request.expires_at", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: refuse(200, `{"access_token":"token","token_type":"DPoP","expires_in":3600,"approve_request":{"state":"pending","expires_at":`+words+`}}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=wrong-member status=200 member=approve_request.expires_at\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup redirected elsewhere", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: redirectElsewhere},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=redirected-elsewhere status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup location unparsed", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: badLocation},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=location-unparsed status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup answer unread", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: badStatus},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=answer-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup header unread", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: badHeader},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=header-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup unread trailer", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: badTrailer},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=unread status=200\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "broker role-lookup unanswered", exit: 0,
			late:    3,
			lateBy:  20 * time.Second,
			answers: map[int]answer{1: shortToken, 4: noAnswer},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=role-lookup kind=unanswered network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, trade, trade, listener},
		},
		{
			name: "the broker refuses a proof then trades", exit: 0,
			answers: map[int]answer{1: refuse(400, `{"error":"invalid_dpop_proof","error_description":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=secrets-broker step=trade kind=refused status=400 code=invalid_dpop_proof\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, trade, whoami, project, listener},
		},
		{
			name: "the broker token is not renewed while it is live", exit: 0,
			late: 2,
			answers: map[int]answer{
				1: refuse(200, `{"access_token":"`+probeBrokerToken+`","token_type":"DPoP","expires_in":60,"credential_expires_at":"`+soon+`"}`),
			},
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "Dispatch asks for a new token and takes it", exit: 0,
			answers: map[int]answer{2: refuse(401, inactive)},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, trade, whoami, project, listener},
		},
		{
			name: "Dispatch refuses the new token too", exit: 1,
			answers: map[int]answer{3: refuse(401, inactive), 5: refuse(401, inactive)},
			stderr: "legion probe-credentials: transient service=dispatch step=project-read kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n" +
				"legion probe-credentials: refused service=dispatch step=project-read kind=refused status=401 code=BROKER_TOKEN_NOT_ACTIVE\n",
			requests: []string{trade, whoami, project, trade, project},
		},
		{
			name: "whoami refused 401 UNAUTHORIZED", exit: 1,
			answers:  map[int]answer{2: refuse(401, `{"error":`+words+`,"code":"UNAUTHORIZED"}`)},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=refused status=401 code=UNAUTHORIZED\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami refused 403", exit: 1,
			answers:  map[int]answer{2: refuse(403, `{"error":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=refused status=403\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami refused with an undeclared code", exit: 1,
			answers:  map[int]answer{2: refuse(403, `{"error":"refused","code":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=refused status=403 code=(not-printed)\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami outage", exit: 0,
			answers: map[int]answer{2: refuse(503, `{"error":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami not JSON", exit: 1,
			answers:  map[int]answer{2: refuse(200, `!`+words)},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=not-json status=200 offset=1\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami wrong shape", exit: 1,
			answers:  map[int]answer{2: refuse(200, `{"session":[`+words+`]}`)},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=wrong-shape status=200 wanted=string\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami session mismatch", exit: 1,
			answers:  map[int]answer{2: refuse(200, whoamiNaming("session"))},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=session-mismatch status=200\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami project mismatch", exit: 1,
			answers:  map[int]answer{2: refuse(200, whoamiNaming("project"))},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=project-mismatch status=200\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami owner missing", exit: 1,
			answers:  map[int]answer{2: refuse(200, `{"kind":"agent","project":"EXAMPLE","session":"legion-daemon:EXAMPLE"}`)},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=owner-missing status=200\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami stored file", exit: 1,
			answers:  map[int]answer{2: storedFile},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=stored-file status=200\n",
			requests: []string{trade, whoami},
		},
		{
			name: "whoami redirected elsewhere", exit: 0,
			answers: map[int]answer{2: redirectElsewhere},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=redirected-elsewhere status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami location unparsed", exit: 0,
			answers: map[int]answer{2: badLocation},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=location-unparsed status=302\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami answer unread", exit: 0,
			answers: map[int]answer{2: badStatus},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=answer-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami header unread", exit: 0,
			answers: map[int]answer{2: badHeader},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=header-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami header ends early", exit: 0,
			answers: map[int]answer{2: written("HTTP/1.1 200 OK\r\nX-Example: partial")},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=header-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami unread body", exit: 0,
			answers: map[int]answer{2: shortBody},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=unread status=200\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami unread trailer after a nonce", exit: 0,
			answers: map[int]answer{2: chunked("400 Bad Request", "DPoP-Nonce: nonce\r\n", `{"error":"refused"}`)},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=unread status=400\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami unanswered", exit: 0,
			answers: map[int]answer{2: noAnswer},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=unanswered network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "same origin redirect gives the last status", exit: 1,
			answers:  map[int]answer{2: redirectHere, 3: refuse(200, `!`+words)},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=not-json status=200 offset=1\n",
			requests: []string{trade, whoami, whoami},
		},
		{
			name: "unanswered redirect hop clears the prior 302", exit: 0,
			answers: map[int]answer{2: redirectHere, 3: noAnswer},
			stderr:  "legion probe-credentials: transient service=dispatch step=whoami kind=unanswered network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, whoami, project, listener},
		},
		{
			name: "whoami sends words after a complete answer", exit: 0,
			answers: map[int]answer{2: extraBody},
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "whoami dial fails then answers", exit: 0,
			dialFails: 1,
			stderr:    "legion probe-credentials: transient service=dispatch step=whoami kind=unanswered network=dial\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "whoami answer interrupted by a reset", exit: 0,
			interruptedDial: 1,
			answers:         map[int]answer{2: written("HTTP/1.1 200 OK\r\n")},
			stderr:          "legion probe-credentials: transient service=dispatch step=whoami kind=answer-interrupted network=reset\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami answer interrupted by a closed connection", exit: 0,
			answers:         map[int]answer{2: written("HTTP/1.1 200 OK\r\n")},
			interruptedDial: 1, interruptedErr: &net.OpError{Op: "read", Err: net.ErrClosed},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=answer-interrupted network=closed\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami answer interrupted by another network failure", exit: 0,
			answers:         map[int]answer{2: written("HTTP/1.1 200 OK\r\n")},
			interruptedDial: 1, interruptedErr: &net.OpError{Op: "read", Err: syscall.ENETUNREACH},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=answer-interrupted network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "project read refused 404 PROJECT_NOT_FOUND", exit: 1,
			answers: map[int]answer{
				2: refuse(200, whoamiNaming("owner")),
				3: refuse(404, `{"error":`+words+`,"code":"PROJECT_NOT_FOUND"}`),
			},
			stderr:   "legion probe-credentials: refused service=dispatch step=project-read kind=refused status=404 code=PROJECT_NOT_FOUND\n",
			requests: []string{trade, whoami, project},
		},
		{
			name: "project read outage", exit: 0,
			answers: map[int]answer{3: refuse(503, `{"error":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=dispatch step=project-read kind=outage status=503\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, project, listener},
		},
		{
			name: "project read not JSON", exit: 1,
			answers:  map[int]answer{3: refuse(200, `!`+words)},
			stderr:   "legion probe-credentials: refused service=dispatch step=project-read kind=not-json status=200 offset=1\n",
			requests: []string{trade, whoami, project},
		},
		{
			name: "project read wrong shape", exit: 1,
			answers:  map[int]answer{3: refuse(200, `{"project":[`+words+`]}`)},
			stderr:   "legion probe-credentials: refused service=dispatch step=project-read kind=wrong-shape status=200 wanted=string\n",
			requests: []string{trade, whoami, project},
		},
		{
			name: "project read project mismatch", exit: 1,
			answers:  map[int]answer{3: refuse(200, `{"project":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=dispatch step=project-read kind=project-mismatch status=200\n",
			requests: []string{trade, whoami, project},
		},
		{
			name: "project read stored file", exit: 1,
			answers:  map[int]answer{3: storedFile},
			stderr:   "legion probe-credentials: refused service=dispatch step=project-read kind=stored-file status=200\n",
			requests: []string{trade, whoami, project},
		},
		{
			name: "project read unanswered", exit: 0,
			answers: map[int]answer{3: noAnswer},
			stderr:  "legion probe-credentials: transient service=dispatch step=project-read kind=unanswered network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, project, listener},
		},
		{
			name: "listener refused 403", exit: 1,
			answers:  map[int]answer{4: refuse(403, `{"error":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=refused status=403\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener refused 500", exit: 1,
			answers:  map[int]answer{4: refuse(500, `{"error":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=refused status=500\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener outage", exit: 0,
			answers: map[int]answer{4: refuse(503, `{"error":`+words+`}`)},
			stderr:  "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=outage status=503\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener, listener},
		},
		{
			name: "listener no holder", exit: 1,
			answers:  map[int]answer{4: refuse(200, `{"holder":""}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=no-holder status=200\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 200 not JSON", exit: 1,
			answers:  map[int]answer{4: refuse(200, `!`+words)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=not-json status=200 offset=1\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 200 wrong shape", exit: 1,
			answers:  map[int]answer{4: refuse(200, `{"holder":[`+words+`]}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=wrong-shape status=200 wanted=string\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 404 not JSON", exit: 1,
			answers:  map[int]answer{4: refuse(404, `!`+words)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=not-json status=404 offset=1\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 404 wrong shape", exit: 1,
			answers:  map[int]answer{4: refuse(404, `{"error":[`+words+`]}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=wrong-shape status=404 wanted=string\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 404 unexpected reason", exit: 1,
			answers:  map[int]answer{4: refuse(404, `{"error":"refused","reason":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-reason status=404\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 404 unexpected answer", exit: 1,
			answers:  map[int]answer{4: refuse(404, `{"reason":"unclaimed"}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-answer status=404\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 200 unexpected state", exit: 1,
			answers:  map[int]answer{4: refuse(200, `{"holder":"controller-session","holder_state":`+words+`}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-state status=200\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener 200 empty holder state", exit: 1,
			answers:  map[int]answer{4: refuse(200, `{"holder":"controller-session","holder_state":""}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-state status=200\n",
			requests: []string{"POST /v1/oauth/token", "GET /api/v1/whoami", "GET /api/v1/projects/EXAMPLE/legion/daemon", "GET /v1/roles/legion-example-controller"},
		},
		{
			name: "listener 200 omitted holder state", exit: 1,
			answers:  map[int]answer{4: refuse(200, `{"holder":"controller-session"}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-state status=200\n",
			requests: []string{"POST /v1/oauth/token", "GET /api/v1/whoami", "GET /api/v1/projects/EXAMPLE/legion/daemon", "GET /v1/roles/legion-example-controller"},
		},
		{
			name: "listener 404 unexpected state", exit: 1,
			answers:  map[int]answer{4: refuse(404, `{"error":"refused","holder":"controller-session"}`)},
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=unexpected-state status=404\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener answer unread", exit: 0,
			answers: map[int]answer{4: badStatus},
			stderr:  "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=answer-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener, listener},
		},
		{
			name: "listener header unread", exit: 0,
			answers: map[int]answer{4: badHeader},
			stderr:  "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=header-unread\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener, listener},
		},
		{
			name: "listener unread trailer", exit: 0,
			answers: map[int]answer{4: badTrailer},
			stderr:  "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=unread status=200\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener, listener},
		},
		{
			name: "listener 403 ends before the body is complete", exit: 0,
			answers: map[int]answer{4: partialBody("403 Forbidden", false)},
			stderr:  "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=unread status=403\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{"POST /v1/oauth/token", "GET /api/v1/whoami", "GET /api/v1/projects/EXAMPLE/legion/daemon", "GET /v1/roles/legion-example-controller", "GET /v1/roles/legion-example-controller"},
		},
		{
			name: "listener 403 body read times out", exit: 0,
			answers:         map[int]answer{4: partialBody("403 Forbidden", false)},
			interruptedDial: 3, interruptedErr: context.DeadlineExceeded,
			stderr: "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=timed-out status=403\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{"POST /v1/oauth/token", "GET /api/v1/whoami", "GET /api/v1/projects/EXAMPLE/legion/daemon", "GET /v1/roles/legion-example-controller", "GET /v1/roles/legion-example-controller"},
		},
		{
			name: "listener unanswered", exit: 0,
			answers: map[int]answer{4: noAnswer},
			stderr:  "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=unanswered network=other\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, project, listener, listener},
		},
		{
			name: "whoami read is canceled after the first byte", exit: 0,
			answers:         map[int]answer{2: written("HTTP/1.1 200 OK\r\n")},
			interruptedDial: 1, interruptedErr: context.Canceled,
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=stopped\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "whoami read times out after the first byte", exit: 0,
			answers:         map[int]answer{2: written("HTTP/1.1 200 OK\r\n")},
			interruptedDial: 1, interruptedErr: context.DeadlineExceeded,
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=timed-out\n",
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{trade, whoami, whoami, project, listener},
		},
		{
			name: "Dispatch sends 103 and holds the connection until the deadline", exit: 1,
			parentLimit: 300 * time.Millisecond,
			answers:     map[int]answer{2: {raw: "HTTP/1.1 103 Early Hints\r\nLink: </fixture>\r\n\r\n", hold: true}},
			stderr:      "legion probe-credentials: refused service=dispatch step=whoami kind=timed-out status=103\n",
			requests:    []string{"POST /v1/oauth/token", "GET /api/v1/whoami"},
		},
		{
			name: "the final Dispatch answer replaces 103", exit: 1,
			answers: map[int]answer{2: written("HTTP/1.1 103 Early Hints\r\nLink: </fixture>\r\n\r\n" +
				"HTTP/1.1 403 Forbidden\r\nContent-Length: 2\r\n\r\n{}")},
			stderr:   "legion probe-credentials: refused service=dispatch step=whoami kind=refused status=403\n",
			requests: []string{"POST /v1/oauth/token", "GET /api/v1/whoami"},
		},
		{
			name: "the listener answers after the probe deadline", exit: 1,
			late: 4, lateBy: 31 * time.Second,
			stderr:   "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=timed-out status=200\n",
			requests: []string{trade, whoami, project, listener},
		},
		{
			name: "listener body stalls until the parent deadline", exit: 1,
			parentLimit: time.Second,
			answers:     map[int]answer{4: partialBody("200 OK", true)},
			stderr:      "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=timed-out status=200\n",
			requests:    []string{trade, whoami, project, listener},
		},
		{
			name: "listener body is stopped after complete headers", exit: 1,
			stopOnRead: 3,
			answers:    map[int]answer{4: partialBody("200 OK", false)},
			stderr:     "legion probe-credentials: refused service=envoy-listener step=role-lookup kind=stopped status=200\n",
			requests:   []string{trade, whoami, project, listener},
		},
		{
			name: "Dispatch is stopped during incomplete headers", exit: 1,
			stopOnRead: 1,
			answers:    map[int]answer{2: written("HTTP/1.1 200 OK\r\nContent-Type: ")},
			stderr:     "legion probe-credentials: refused service=dispatch step=whoami kind=stopped\n",
			requests:   []string{trade, whoami},
		},
		{
			name: "the deadline keeps the third incomplete body status", exit: 1,
			parentLimit: time.Second,
			answers: map[int]answer{
				4: partialBody("200 OK", false),
				5: partialBody("200 OK", false),
				6: partialBody("404 Not Found", true),
			},
			stderr: "legion probe-credentials: transient service=envoy-listener step=role-lookup kind=unread status=200\n" +
				"legion probe-credentials: transient service=envoy-listener step=role-lookup kind=unread status=200\n" +
				"legion probe-credentials: refused service=envoy-listener step=role-lookup kind=timed-out status=404 retries=2\n",
			requests: []string{trade, whoami, project, listener, listener, listener},
		},
		{
			name: "a stopped Dispatch 200 supersedes the prior 503", exit: 1,
			stopOnRead: 2,
			answers:    map[int]answer{2: refuse(503, `{}`), 3: partialBody("200 OK", false)},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
				"legion probe-credentials: refused service=dispatch step=whoami kind=stopped status=200 retries=1\n",
			requests: []string{trade, whoami, whoami},
		},
		{
			name: "a silent Dispatch retry preserves the prior 503", exit: 1,
			stopOnRead: 2,
			answers:    map[int]answer{2: refuse(503, `{}`), 3: noAnswer},
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
				"legion probe-credentials: refused service=dispatch step=whoami kind=outage status=503 retries=1\n",
			requests: []string{trade, whoami, whoami},
		},
		{
			name: "broker Retry-After fits the time left on the probe clock", exit: 0,
			parentLimit:  2500 * time.Millisecond,
			clockElapsed: time.Second,
			brokerWaits:  1,
			answers:      map[int]answer{1: written("HTTP/1.1 503 Service Unavailable\r\nRetry-After: 1\r\nContent-Length: 2\r\n\r\n{}")},
			stdout: "probe-credentials: passed service=dispatch credential=broker status=200 session=legion-daemon:EXAMPLE\n" +
				"probe-credentials: passed service=envoy-listener credential=broker status=200 holder=held state=live\n",
			requests: []string{"POST /v1/oauth/token", "POST /v1/oauth/token", "GET /api/v1/whoami", "GET /api/v1/projects/EXAMPLE/legion/daemon", "GET /v1/roles/legion-example-controller"},
		},
		{
			name: "broker Retry-After outlasts the probe deadline", exit: 1,
			answers:      map[int]answer{1: written("HTTP/1.1 503 Service Unavailable\r\nRetry-After: 60\r\nContent-Length: 2\r\n\r\n{}")},
			clockElapsed: 30 * time.Second,
			stderr: "legion probe-credentials: transient service=secrets-broker step=trade kind=outage status=503\n" +
				"legion probe-credentials: transient service=secrets-broker step=trade kind=outage status=503\n" +
				"legion probe-credentials: transient service=secrets-broker step=trade kind=outage status=503\n" +
				"legion probe-credentials: transient service=secrets-broker step=trade kind=outage status=503\n" +
				"legion probe-credentials: transient service=secrets-broker step=trade kind=outage status=503\n" +
				"legion probe-credentials: refused service=secrets-broker step=trade kind=outage status=503 retries=4\n",
			requests: []string{"POST /v1/oauth/token"},
		},
		{
			name: "Dispatch stays down until the probe deadline", exit: 1,
			dispatchDown: true,
			clockElapsed: 30 * time.Second,
			stderr: "legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
				"legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
				"legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
				"legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
				"legion probe-credentials: transient service=dispatch step=whoami kind=outage status=503\n" +
				"legion probe-credentials: refused service=dispatch step=whoami kind=outage status=503 retries=4\n",
			requests: []string{trade, whoami, whoami, whoami, whoami, whoami},
		},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			var dials int
			token := cmp.Or(tc.issued, probeBrokerToken)
			// The probe's clock, its broker client's time and what it waits on before it runs a check
			// again, moves only when the probe waits on it or a late answer moves it, so no row depends
			// on how fast the test runs, and no row waits in real time.
			start := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
			clock := &probeClock{now: start}
			priorClock := probeCredentialsClock
			probeCredentialsClock = clock
			t.Cleanup(func() { probeCredentialsClock = priorClock })
			var stop context.CancelFunc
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
				if tc.dispatchDown && key == whoami {
					given, found = refuse(503, `{"error":`+words+`}`), true
				}
				if key == trade && request > 1 && !found {
					token = probeReplacementToken
				}
				issued := token
				mu.Unlock()
				if request == tc.late {
					clock.advance(cmp.Or(tc.lateBy, 2500*time.Millisecond))
				}
				if key == trade && (credential != probePodToken || r.Header.Get("DPoP") == "") {
					t.Error("the trade did not present the pod token and proof")
				}
				if key == metadata && (r.Header.Get("Metadata-Flavor") != "Google" ||
					r.URL.Query().Get("audience") != "example-audience" || r.URL.Query().Get("format") != "full") {
					t.Error("the local identity request did not request a full token for the test audience")
				}
				if key != trade && key != metadata && (credential != issued || r.Header.Get("DPoP") == "" || r.Header.Get(dispatch.DaemonContractHeader) != "") {
					t.Errorf("%s did not present the broker's token with a proof, or declared the daemon contract", key)
				}
				w.Header().Set("Content-Type", "application/json")
				if found && given.status == 0 {
					rawAnswer(t, w, echoing(given.raw, credential), given.hold)
					return
				}
				if found {
					body := echoing(given.body, credential)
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
				interrupted := dials == tc.interruptedDial
				stopped := dials == tc.stopOnRead
				mu.Unlock()
				if failed {
					return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New(serviceWords(probeBrokerToken))}
				}
				conn, err := (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
				if err == nil && stopped {
					return interruptedProbeConn{Conn: conn, err: io.ErrUnexpectedEOF, onEOF: stop}, nil
				}
				if err == nil && interrupted {
					readErr := cmp.Or(tc.interruptedErr, error(&net.OpError{Op: "read", Err: syscall.ECONNRESET}))
					return interruptedProbeConn{Conn: conn, err: readErr}, nil
				}
				return conn, err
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
			if tc.metadataIdentity {
				t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", "metadata")
				t.Setenv("AGENT_SECRETS_MACHINE_AUDIENCE", "example-audience")
				t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
			}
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

			ctx := t.Context()
			if tc.stopOnRead != 0 {
				ctx, stop = context.WithCancel(ctx)
				defer stop()
			}
			if tc.parentLimit != 0 {
				limited, cancel := context.WithTimeout(ctx, tc.parentLimit)
				defer cancel()
				ctx = limited
			}
			if tc.stopped {
				stopped, cancel := context.WithCancel(ctx)
				cancel()
				ctx = stopped
			}
			if tc.timedOut {
				expired, cancel := context.WithDeadline(ctx, time.Time{})
				defer cancel()
				ctx = expired
			}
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
				t.Errorf("the command printed the token the broker issued:\n%q", printed)
			}
			if logged.Len() != 0 || slogged.Len() != 0 {
				t.Errorf("Go's process-wide loggers printed %q and %q while the probe ran, want nothing", logged.String(), slogged.String())
			}

			if got, want := stdout.String(), tc.stdout; got != want {
				t.Errorf("stdout = %q, want %q", got, want)
			}
			if got, want := stderr.String(), tc.stderr; got != want {
				t.Errorf("stderr = %q, want %q", got, want)
			}
			if code != tc.exit {
				t.Errorf("exit %d, want %d", code, tc.exit)
			}
			transients := strings.Count(tc.stderr, "legion probe-credentials: transient ")
			if waits := clock.waited(); waits != transients+tc.brokerWaits {
				t.Errorf("the probe waited %d times on its clock, want %d retry waits and %d broker waits", waits, transients, tc.brokerWaits)
			}
			if got := clock.Now().Sub(start); tc.clockElapsed != 0 && got != tc.clockElapsed {
				t.Errorf("the probe clock advanced %v, want %v", got, tc.clockElapsed)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(requests, tc.requests) {
				t.Errorf("requests = %v, want %v", requests, tc.requests)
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

func rawAnswer(t *testing.T, w http.ResponseWriter, answer string, hold bool) {
	t.Helper()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("take the connection to write the answer: %v", err)
		return
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, answer); err != nil {
		t.Errorf("write the answer: %v", err)
		return
	}
	if hold {
		_, _ = io.Copy(io.Discard, conn)
	}
}

type interruptedProbeConn struct {
	net.Conn
	err   error
	onEOF func()
}

func (c interruptedProbeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if errors.Is(err, io.EOF) {
		if c.onEOF != nil {
			c.onEOF()
		}
		err = c.err
	}
	return n, err
}
