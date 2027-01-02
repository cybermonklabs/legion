//go:build e2e

package daemon

import (
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type controllerInboundObserver struct {
	session string
	file    string
	model   string
}

func (r *controllerInboundRig) observe(token claim.Token) controllerInboundObserver {
	r.t.Helper()
	c, ok := r.heldClaim(token)
	if !ok || c.Session == "" || c.SessionFile == "" {
		r.t.Fatalf("%s has no registered session transcript", token)
	}
	return controllerInboundObserver{session: c.Session, file: c.SessionFile, model: r.model}
}

func (o controllerInboundObserver) read() ([]controllerInboundInput, error) {
	body, err := os.ReadFile(o.file)
	if err != nil {
		return nil, err
	}
	return readControllerInboundTranscript(body, o.session, o.model)
}

func (o controllerInboundObserver) snapshot(t *testing.T) []controllerInboundInput {
	t.Helper()
	inputs, err := o.read()
	if err != nil {
		t.Fatalf("read the transcript of %s: %v", o.session, err)
	}
	return inputs
}

func (o controllerInboundObserver) await(t *testing.T, match func(controllerInboundInput) bool) controllerInboundInput {
	t.Helper()
	var inputs []controllerInboundInput
	var readErr error
	var found controllerInboundInput
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		inputs, readErr = o.read()
		if readErr != nil {
			return false
		}
		for _, input := range inputs {
			if match(input) {
				found = input
				return true
			}
		}
		return false
	}) {
		t.Fatalf("no matching inbound input in %s's transcript %s (read error: %v, inputs: %+v)", o.session, o.file, readErr, inputs)
	}
	t.Logf("session %s: card=%t turns=%d event=%q input=%q", o.session, found.Card, found.Turns, found.EventID, found.Text)
	return found
}
