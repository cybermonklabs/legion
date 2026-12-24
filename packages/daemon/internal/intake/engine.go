package intake

import (
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type SessionRequested struct {
	Issue   string
	Seq     int64
	Request engineevent.WorkSessionRequestedPayload
}

func (f SessionRequested) namedIssue() (string, bool) { return f.Issue, true }

func (f SessionRequested) Engine() dispatch.EngineState {
	return dispatch.EngineState{RunEpoch: f.Request.RunEpoch, Mode: f.Request.Mode, ModeEpoch: f.Request.ModeEpoch}
}

var WakingEvents = []string{engineevent.EventWorkObligationOpened, engineevent.EventPullRequestFinalized}

type EngineNews struct {
	Issue  string
	Seq    int64
	Type   string
	ID     string
	Engine dispatch.EngineState
}

func (f EngineNews) namedIssue() (string, bool) { return f.Issue, true }
