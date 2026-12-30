package agentrun

import (
	"errors"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/backoff"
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
		if refusal := (*acp.RequestError)(nil); err != nil && !errors.As(err, &refusal) {
			if r.life.Err() == nil {
				r.log.Warn("the program is not asked again whether it answers", "error", err)
			}
			return
		}
		if silent {
			r.hub.ProgramState(legionacp.ProgramAnswers, time.Now())
		}
	}
}
