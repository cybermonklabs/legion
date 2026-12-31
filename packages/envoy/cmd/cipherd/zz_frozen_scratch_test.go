//go:build unix

package main

import (
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

const scratchPause = 200 * time.Millisecond

var (
	scratchSlow     = map[int]time.Duration{4: scratchPause, 5: scratchPause}
	scratchTimesOut = map[int]time.Duration{3: 3 * time.Second, 4: scratchPause, 5: scratchPause}
	scratchPauses   atomic.Pointer[map[int]time.Duration]
)

func init() {
	if os.Getenv("SCRATCH_SLOW") != "" {
		scratchPauses.Store(&scratchSlow)
	}
}

type scratchDialer struct{ pauses map[int]time.Duration }

type scratchConn struct {
	net.Conn
	pauses map[int]time.Duration
	writes int
}

func scratchOption(url string) nats.Option {
	return func(o *nats.Options) error {
		if pauses := scratchPauses.Load(); pauses != nil && strings.HasPrefix(url, "ws://") {
			o.CustomDialer = scratchDialer{*pauses}
		}
		return nil
	}
}

func (d scratchDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &scratchConn{Conn: conn, pauses: d.pauses}, nil
}

func (c *scratchConn) Write(p []byte) (int, error) {
	c.writes++
	testwait.Pause(c.pauses[c.writes])
	n, err := c.Conn.Write(p)
	if err != nil && c.writes < 6 {
		fmt.Printf("\nSCRATCH_FAILED_WRITE %d: %v\n", c.writes, err)
	}
	return n, err
}

func TestScratchATimedOutServiceIsRed(t *testing.T) {
	s := newCutStand(t)
	scratchPauses.Store(&scratchTimesOut)
	s.requireServiceOut(t, "no-token", "a service whose login times out")
}

func TestScratchATimedOutListIsRed(t *testing.T) {
	s := newListsStand(t)
	l := s.twoListed(t, "ses_scratch", s.hubs[1].WebSocketURL())
	scratchPauses.Store(&scratchTimesOut)
	l.requireOtherRefused(t, "although its login times out")
}
