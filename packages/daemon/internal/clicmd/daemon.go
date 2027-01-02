package clicmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

// TLSTimeoutCurl, TLSTimeoutStampDir and TLSTimeoutBound are the seams of every record of a TLS
// handshake timeout (TLSTimeoutRecorder): its curl, the directory of its rate limit's stamps and the
// bound of its probes. Each is zero in a released binary, where the record runs /usr/bin/curl,
// keeps its stamps under the system's temporary directory and bounds each probe at 5 s
// (tlstimeout.Recorder). Tests set them in cmd/legion's TestMain or legiontest.Hermetic;
// cmd/legion/BUILD.bazel links the first two by this package's import path.
var (
	TLSTimeoutCurl     string
	TLSTimeoutStampDir string
	TLSTimeoutBound    time.Duration
)

// TLSTimeoutRecorder's curl starts through procgroup.NoReaper: a command reaps no child it did not
// start.
func TLSTimeoutRecorder(client string, stderr io.Writer) *tlstimeout.Recorder {
	return &tlstimeout.Recorder{
		Client: client, Stderr: stderr, Start: procgroup.NoReaper,
		Curl: TLSTimeoutCurl, StampDir: TLSTimeoutStampDir, Bound: TLSTimeoutBound,
	}
}

// DaemonServer is how a request's refusal names the daemon when its address does not parse.
const DaemonServer = "the daemon"

// DaemonClient is the client of every read and request of a daemon's API. The client is made at
// its first use, so the record takes the TLS seams set at that moment.
var DaemonClient = sync.OnceValue(func() *http.Client {
	return &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, TLSTimeoutRecorder("legion", os.Stderr))}
})

// Operator is a daemon's API root, and the operator bearer that opens its operator routes: "" for
// a request that authenticates otherwise (a grant in its body).
type Operator struct {
	Base   string
	Bearer string
	// Claim is the claim whose secret Bearer is. It is empty for the operator's own bearer.
	Claim claim.Token
}

// Do is one request to the daemon: body as JSON when it is not nil, the bearer as its
// Authorization when op carries one, and this command's own contract in Legion-Plugin-Contract,
// which decides the form of the claims it is answered. It answers the status and the body the daemon served; only a
// request that got no answer is an error, which names the route and its error through
// redact.RequestError: op.Base is LEGION_DAEMON_URL's when it is set, user name and password and
// all, and Go's *url.Error quotes the URL with only the password masked.
func (op Operator) Do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode the request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	route := op.Base + path
	request, err := http.NewRequestWithContext(ctx, method, route, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %w", method, redact.RequestError(DaemonServer, route, err))
	}
	if op.Bearer != "" {
		request.Header.Set("Authorization", "Bearer "+op.Bearer)
	}
	if op.Claim != "" {
		request.Header.Set(api.StateClaimHeader, string(op.Claim))
	}
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := DaemonClient().Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %w", method, redact.RequestError(DaemonServer, route, err))
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read the answer to %s %w", method, redact.RequestError(DaemonServer, route, err))
	}
	return response.StatusCode, answer, nil
}

func Refusal(status int, body []byte) string {
	var refused api.Failure
	if err := json.Unmarshal(body, &refused); err != nil {
		refused = api.Failure{}
	}
	if refused.Error == "" {
		refused.Error = strings.TrimSpace(string(body))
	}
	answered := fmt.Sprintf("the daemon answered %d %s", status, http.StatusText(status))
	if refused.Code != "" {
		answered += " (" + refused.Code + ")"
	}
	if refused.Error == "" {
		return answered
	}
	return answered + ": " + refused.Error
}
