package claudebridge

import (
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The Claude bridge's turn report: a report through the client startTurnReports builds, to a daemon
// that takes the connection and never answers TLS, fails after http.DefaultTransport's 10 s with
// the error the report's client with no record (&http.Client{}) gives the same report, and the
// record under it (turnTLSTimeouts) writes one line naming legion, the host and port alone and the
// handshake timeout as its event, with neither the boot token the report carries nor its path.
func TestTheClaudeBridgesTurnReportClientRecordsATLSHandshakeTimeout(t *testing.T) {
	// Not parallel: it sets the package variable turnTLSTimeouts.
	var stderr testlog.Buffer
	dir := t.TempDir()
	previous := turnTLSTimeouts
	turnTLSTimeouts = &tlstimeout.Recorder{
		Client: "legion", Stderr: &stderr, Bound: time.Second,
		StampDir: filepath.Join(dir, "stamps"), Curl: filepath.Join(dir, "no-curl"),
	}
	t.Cleanup(func() { turnTLSTimeouts = previous })
	host := tlstimeouttest.Silent(t)
	const bootToken = "invented-boot-token-not-a-secret"
	tokenFile := filepath.Join(dir, "boot-token")
	if err := os.WriteFile(tokenFile, []byte(bootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reports := startTurnReports(Config{DaemonURL: "https://" + host, BootTokenFile: tokenFile, Generation: 1}, log.New(io.Discard, "", 0))
	if reports == nil {
		t.Fatal("startTurnReports made no reporter for a pane that names a daemon, a boot token file and a generation")
	}
	report := func(client *http.Client) error {
		req, err := http.NewRequest(http.MethodPost, reports.url, strings.NewReader(`{"boot_token":"`+bootToken+`","generation":1,"sequence":1}`))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		return err
	}
	// The same report through a client with no record, beside it, so the two wait out their 10 s at
	// once.
	bare := make(chan error, 1)
	go func() { bare <- report(&http.Client{}) }()
	recorded := report(reports.client)
	unrecorded := testwait.Receive(t, "the report through a client with no record", bare)
	if !tlstimeout.IsTimeout(recorded) || unrecorded == nil || recorded.Error() != unrecorded.Error() {
		t.Errorf("the report answered %v, want net/http's TLS handshake timeout, as the client with no record answered: %v", recorded, unrecorded)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the report wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{bootToken, "/legion", "turn-outcome"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the report: %q", word, written)
		}
	}
}
