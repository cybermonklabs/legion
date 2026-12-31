package agentrun

import (
	"context"
	"errors"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
)

func (a asked) SetOption(_ context.Context, option acp.SetSessionConfigOptionRequest) ([]acp.SessionConfigOption, *acp.RequestError) {
	if chosen := option.ValueId; chosen != nil && chosen.ConfigId == a.program.PlanSetting() && chosen.Value == planMode {
		return nil, noPlanMode()
	}
	a.setting.Lock()
	defer a.setting.Unlock()
	session := a.openSession()
	options, err := session.Configure(a.life, option)
	if err != nil {
		return nil, refusalOf(err)
	}
	said := acp.SessionConfigOptionUpdate{SessionUpdate: "config_option_update", ConfigOptions: options}
	params := acp.SessionNotification{SessionId: session.ID(), Update: acp.SessionUpdate{ConfigOptionUpdate: &said}}
	handler{a.runner}.Update(acpclient.Update{SessionID: session.ID(), Kind: said.SessionUpdate, Raw: a.encoded(params), Typed: &params})
	return a.withoutPlan(options), nil
}

func (a asked) SetMode(_ context.Context, mode acp.SessionModeId) *acp.RequestError {
	if mode == planMode {
		return noPlanMode()
	}
	a.setting.Lock()
	defer a.setting.Unlock()
	if err := a.openSession().SetMode(a.life, mode); err != nil {
		return refusalOf(err)
	}
	return nil
}

func (r *runner) openSession() *acpclient.Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.session
}

func noPlanMode() *acp.RequestError {
	return acp.NewInvalidRequest(map[string]string{"reason": legionacp.ReasonPlanMode})
}

func refusalOf(err error) *acp.RequestError {
	var refusal *acp.RequestError
	switch {
	case errors.As(err, &refusal):
		return refusal
	case errors.Is(err, acpclient.ErrLost), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return acp.NewInternalError(map[string]string{"reason": legionacp.ErrSessionEnded})
	default:
		return internal(err)
	}
}
