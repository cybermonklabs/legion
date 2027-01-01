package agentrun

import (
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/backoff"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
)

const (
	askEvery    = 20 * time.Second
	silentAfter = 30 * time.Second
)

func (r *runner) ask(conn *acpclient.Conn, session *acpclient.Session) {
	for backoff.Sleep(r.life, askEvery) == nil {
		asked, answer := time.Now(), make(chan error, 1)
		go func() { answer <- r.program.Ask(r.life, conn, session) }()
		var err error
		silent := false
		select {
		case err = <-answer:
		case <-time.After(silentAfter):
			silent = true
			r.hub.ProgramState(legionacp.ProgramSilent, asked)
			err = <-answer
		}
		if errors.Is(err, ErrNoFurtherTurn) {
			r.gone(err)
			return
		}
		if errors.Is(err, acpclient.ErrLost) || r.life.Err() != nil {
			return
		}
		if silent {
			r.hub.ProgramState(legionacp.ProgramAnswers, time.Now())
		}
	}
}
