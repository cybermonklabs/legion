package main

import (
	"io"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// tlsTimeoutCurl, tlsTimeoutStampDir and tlsTimeoutBound are the seams of every record of a TLS
// handshake timeout this package writes: `legion gh`'s (ghTLSTimeouts), the daemon-API reads'
// (daemonClient) and `legion controller start`'s broker trade's (controllerDispatchBroker): its
// curl, the directory of its rate limit's stamps and the bound of its probes. Each is zero in the
// binary,
// where the record runs /usr/bin/curl, keeps its stamps under the system's temporary directory and
// bounds each probe at 5 s (tlstimeout.Recorder). Only this package's tests set them (TestMain,
// and the build legionBuild links); no code of the `legion` binary reads a variable for them.
var (
	tlsTimeoutCurl     string
	tlsTimeoutStampDir string
	tlsTimeoutBound    time.Duration
)

// ghTLSTimeouts records a TLS handshake timeout of the request relay, which has no child CPU
// measurement. Its curl starts through
// procgroup.NoReaper: legion gh reaps no child it did not start.
func ghTLSTimeouts(stderr io.Writer) *tlstimeout.Recorder {
	return &tlstimeout.Recorder{
		Client: "legion-gh", Stderr: stderr, Start: procgroup.NoReaper,
		Curl: tlsTimeoutCurl, StampDir: tlsTimeoutStampDir, Bound: tlsTimeoutBound,
	}
}
