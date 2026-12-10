//go:build natslive

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/testwait"
)

const controlLiveExecution = "R2"
const controlLiveRun = "^(TestAProbeOfASocketSessionReadsConnected)$"

func init() {
	controlMutantRun = controlLiveRun
	controlMutantTimeout = "8m"
}

// Configure the sink before startRelaySocketClient launches its reader. Both
// terminal error sends use this sink, never the observed client.closed channel.
func controlLiveClient(t *testing.T, mode, session string) func(*relaySocketClient) {
	name := t.Name()
	return func(client *relaySocketClient) {
		if mode != "closehang" || session != "ses_live_probed" {
			return
		}
		client.controlCloseSink = make(chan error, 1)
		client.controlCloseWritten = make(chan struct{})
		client.controlRecordClose = func(err error, stopping <-chan struct{}) {
			select {
			case <-client.controlCloseWritten:
			case <-stopping:
				return
			}
			code := 0
			var closeError *websocket.CloseError
			if errors.As(err, &closeError) {
				code = closeError.Code
			}
			fmt.Fprintf(os.Stderr, "CONTROL close-withheld instance=%s code=%d error=%q at=%s\n", name, code, err, time.Now().UTC().Format(time.RFC3339Nano))
		}
	}
}

func controlBeforeCloseReceive(t *testing.T, mode string, client *relaySocketClient) {
	t.Helper()
	if mode != "closehang" {
		return
	}
	fmt.Fprintf(os.Stderr, "CONTROL close-written instance=%s code=1000 at=%s\n", t.Name(), time.Now().UTC().Format(time.RFC3339Nano))
	close(client.controlCloseWritten)
	err := testwait.Receive(t, "the reader's actual withheld close result", client.controlCloseSink)
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != websocket.CloseNormalClosure {
		t.Fatalf("CONTROL UNKNOWN: the withheld result is %v; require the actual normal close code 1000, never token-expiry 4401", err)
	}
	normalClose := time.Now()
	deadline, bounded := t.Deadline()
	if !bounded || time.Until(deadline) <= 90*time.Second {
		t.Fatalf("CONTROL UNKNOWN: before the close receive, deadline=%v bounded=%t leaves %s; require more than 90s", deadline, bounded, time.Until(deadline))
	}
	entry := time.Now()
	fmt.Fprintf(os.Stderr, "CONTROL close-receive-entry instance=%s timeout=%s deadline=%s entry=%s left=%s normal-close=%s\n", t.Name(), flag.Lookup("test.timeout").Value.String(), deadline.UTC().Format(time.RFC3339Nano), entry.UTC().Format(time.RFC3339Nano), time.Until(deadline), normalClose.UTC().Format(time.RFC3339Nano))
}
