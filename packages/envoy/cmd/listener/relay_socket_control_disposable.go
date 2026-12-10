package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

func (socket *relaySocket) controlScopeHoldFrame() bool {
	if !strings.HasPrefix(socket.session, "ses_control_framehold") || !socket.controlFrameHeld.CompareAndSwap(false, true) {
		return true
	}
	fmt.Fprintf(os.Stderr, "CONTROL frame-held session=%s hold=16s at=%s\n", socket.session, time.Now().UTC().Format(time.RFC3339Nano))
	timer := time.NewTimer(16 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		fmt.Fprintf(os.Stderr, "CONTROL frame-released session=%s at=%s\n", socket.session, time.Now().UTC().Format(time.RFC3339Nano))
		return true
	case <-socket.done:
		return false
	}
}
