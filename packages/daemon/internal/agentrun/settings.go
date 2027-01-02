package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func (a asked) SetOption(_ context.Context, option acp.SetSessionConfigOptionRequest) ([]acp.SessionConfigOption, *acp.RequestError) {
	if chosen := option.ValueId; chosen != nil && chosen.ConfigId == a.program.PlanSetting() && chosen.Value == planMode {
		return nil, noPlanMode()
	}
	a.setting.Lock()
	defer a.setting.Unlock()
	options, err := a.configure(a.life, a.openSession(), option)
	if err != nil {
		return nil, refusalOf(err)
	}
	a.keepChoice(settingOf(option), option)
	return a.withoutPlan(options), nil
}

func (a asked) SetMode(_ context.Context, mode acp.SessionModeId) *acp.RequestError {
	if mode == planMode {
		return noPlanMode()
	}
	a.setting.Lock()
	defer a.setting.Unlock()
	session := a.openSession()
	if err := session.SetMode(a.life, mode); err != nil {
		return refusalOf(err)
	}
	a.keepChoice("", acp.SetSessionModeRequest{SessionId: session.ID(), ModeId: mode})
	return nil
}

func settingOf(option acp.SetSessionConfigOptionRequest) string {
	if option.Boolean != nil {
		return string(option.Boolean.ConfigId)
	}
	return string(option.ValueId.ConfigId)
}

func (r *runner) configure(ctx context.Context, session *acpclient.Session, option acp.SetSessionConfigOptionRequest) ([]acp.SessionConfigOption, error) {
	options, err := session.Configure(ctx, option)
	if err != nil {
		return nil, err
	}
	said := acp.SessionConfigOptionUpdate{SessionUpdate: "config_option_update", ConfigOptions: options}
	params := acp.SessionNotification{SessionId: session.ID(), Update: acp.SessionUpdate{ConfigOptionUpdate: &said}}
	handler{r}.Update(acpclient.Update{SessionID: session.ID(), Kind: said.SessionUpdate, Raw: r.encoded(params), Typed: &params})
	return options, nil
}

func (r *runner) keepChoice(setting string, request any) {
	encoded, err := json.Marshal(request)
	if err == nil {
		err = r.failure(r.journal.Choose(journal.Choice{Setting: setting, Request: encoded}))
	}
	if err != nil {
		r.log.Error("after a new start the agent does not have a setting that a client chose", "setting", setting, "error", err)
	}
}

func (r *runner) chooseAgain(ctx context.Context, session *acpclient.Session) error {
	for _, choice := range r.journal.Choices() {
		err := r.choose(ctx, session, choice)
		var refusal *acp.RequestError
		if errors.As(err, &refusal) {
			r.log.Error("the program refuses a setting that a client chose before this start", "setting", choice.Setting, "error", err)
			continue
		}
		if err != nil {
			return fmt.Errorf("set again what a client chose, %s: %w", choice.Request, err)
		}
	}
	return nil
}

func (r *runner) choose(ctx context.Context, session *acpclient.Session, choice journal.Choice) error {
	if choice.Setting == "" {
		var mode acp.SetSessionModeRequest
		if err := json.Unmarshal(choice.Request, &mode); err != nil {
			return err
		}
		return session.SetMode(ctx, mode.ModeId)
	}
	var option acp.SetSessionConfigOptionRequest
	if err := json.Unmarshal(choice.Request, &option); err != nil {
		return err
	}
	_, err := r.configure(ctx, session, option)
	return err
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
