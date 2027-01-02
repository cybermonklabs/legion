package dispatchsettings

import (
	"context"
	"errors"
	"os"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type projectedSource struct {
	path      string
	tokenType string
	named     string
}

func projectedToken(path, variable, tokenType string) subjectSource {
	named := "the OIDC token " + variable + " names"
	if tokenType == subjectTokenTypeKubernetes {
		named = "the projected service-account token " + variable + " names"
	}
	return projectedSource{path: path, tokenType: tokenType, named: named}
}

func (p projectedSource) read(ctx context.Context) (subjectToken, error) {
	if ctx.Err() != nil {
		return subjectToken{}, errors.New("read " + p.named + ": ABORT_ERR")
	}
	raw, err := os.ReadFile(p.path)
	if err != nil {
		return subjectToken{}, errors.New("read " + p.named + ": " + readErrorCode(err))
	}
	token := hookkit.TrimJS(decodeUTF8(raw))
	if token == "" {
		return subjectToken{}, errors.New(p.named + " is empty")
	}
	return subjectToken{token: token, tokenType: p.tokenType}, nil
}

func (p projectedSource) describe() string { return p.named }

type paneSource struct {
	registrar string
	variable  string
}

func paneIdentity(registrar, variable string) subjectSource {
	return paneSource{registrar: registrar, variable: variable}
}

func (p paneSource) read(context.Context) (subjectToken, error) {
	return subjectToken{token: p.registrar, tokenType: subjectTokenTypePane}, nil
}

func (p paneSource) describe() string {
	return "this tmux pane's own session (registered for this pane by the Legion daemon of the machine that " + p.variable + " names)"
}
