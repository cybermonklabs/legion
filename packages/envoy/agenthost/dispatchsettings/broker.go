package dispatchsettings

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"regexp"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	identityTokenFile     = "token-file"
	machineTokenFileVar   = "AGENT_SECRETS_MACHINE_TOKEN_FILE"
	machineAudienceVar    = "AGENT_SECRETS_MACHINE_AUDIENCE"
	poolAudienceVar       = "AGENT_SECRETS_POOL_AUDIENCE"
	poolAccountVar        = "AGENT_SECRETS_POOL_ACCOUNT"
	actionsRequestURLVar  = "ACTIONS_ID_TOKEN_REQUEST_URL"
	actionsRequestToken   = "ACTIONS_ID_TOKEN_REQUEST_TOKEN"
	paneRegistrarVar      = "AGENT_SECRETS_PANE_REGISTRAR"
	deviceLoginFileVar    = "AGENT_SECRETS_DEVICE_LOGIN_FILE"
	identityDeviceLogin   = "device-login"
	identityKubernetes    = "kubernetes"
	identityOIDC          = "oidc"
	identityMetadata      = "metadata"
	identityPool          = "pool"
	identityGitHubActions = "github-actions"
	identityPane          = "pane"
)

var loopbackHost = regexp.MustCompile(`^(?i)(localhost|127(\.\d{1,3}){3}|\[::1\])$`)

func usesTokenFile(env Env) bool { return env.trimmed(identityVar) == identityTokenFile }

type machineIdentity struct {
	kind            string
	tokenFile       string
	brokerURL       string
	deviceLoginFile string
}

func requiredVariable(env Env, name, kind string) (string, error) {
	named := env.trimmed(name)
	if named == "" {
		return "", errors.New(name + " is required by " + identityVar + "=" + kind)
	}
	return named, nil
}

func machineIdentityOf(env Env, held *hookkit.Held) (*machineIdentity, error) {
	kind := env.trimmed(identityVar)
	switch kind {
	case "":
		return nil, nil
	case identityKubernetes, identityOIDC:
		file, err := requiredVariable(env, machineTokenFileVar, kind)
		if err != nil {
			return nil, err
		}
		return &machineIdentity{kind: kind, tokenFile: file}, nil
	case identityMetadata:
		if _, err := requiredVariable(env, machineAudienceVar, kind); err != nil {
			return nil, err
		}
		return &machineIdentity{kind: kind}, nil
	case identityPool:
		for _, name := range []string{machineTokenFileVar, machineAudienceVar, poolAudienceVar, poolAccountVar} {
			if _, err := requiredVariable(env, name, kind); err != nil {
				return nil, err
			}
		}
		return &machineIdentity{kind: kind}, nil
	case identityGitHubActions:
		requestURL, err := requiredVariable(env, actionsRequestURLVar, kind)
		if err != nil {
			return nil, err
		}
		requestToken, err := requiredVariable(env, actionsRequestToken, kind)
		if err != nil {
			return nil, err
		}
		if _, err := requiredVariable(env, machineAudienceVar, kind); err != nil {
			return nil, err
		}
		if held != nil {
			held.Hold(requestToken)
			dispatchhttp.HoldURLUserinfo(requestURL, held)
		}
		return &machineIdentity{kind: kind}, nil
	case identityDeviceLogin:
		brokerURL, err := requiredVariable(env, brokerURLVar, kind)
		if err != nil {
			return nil, err
		}
		file, err := deviceLoginFile(env)
		if err != nil {
			return nil, err
		}
		broker, err := deviceLoginBroker(brokerURL, held)
		if err != nil {
			return nil, err
		}
		return &machineIdentity{kind: kind, brokerURL: broker, deviceLoginFile: file}, nil
	case identityPane:
		if _, err := requiredVariable(env, paneRegistrarVar, kind); err != nil {
			return nil, err
		}
		return &machineIdentity{kind: kind}, nil
	}
	return nil, errors.New(identityVar + " names no identity this machine can prove; it takes kubernetes, oidc, metadata, pool, github-actions, device-login or pane")
}

func deviceLoginFile(env Env) (string, error) {
	if named := env.trimmed(deviceLoginFileVar); named != "" {
		return named, nil
	}
	home := env.trimmed("HOME")
	if home == "" {
		return "", errors.New(deviceLoginFileVar + " names no file and HOME names no home directory, so this machine has nowhere to keep its device login")
	}
	return filepath.Join(home, ".config", "legion", "device-login.json"), nil
}

func deviceLoginBroker(brokerURL string, held *hookkit.Held) (string, error) {
	trimmed := hookkit.WithoutTrailingSlashes(hookkit.TrimJS(brokerURL))
	parsed, ok := hookkit.HTTPURL(trimmed)
	if !ok {
		return "", errors.New(brokerURLVar + " is not an http or https URL")
	}
	if parsed.Protocol() == "http:" && !loopbackHost.MatchString(parsed.Hostname()) {
		return "", errors.New(brokerURLVar + " is an http URL of a host off this machine's loopback: a device login sends its refresh token and access tokens to the broker, so it takes https, or http to 127.0.0.1, ::1 or localhost")
	}
	dispatchhttp.HoldURLUserinfo(trimmed, held)
	return trimmed, nil
}

func brokerRouteConfigured(env Env, held *hookkit.Held) (bool, string, error) {
	if usesTokenFile(env) {
		return true, "", nil
	}
	if env.trimmed(brokerURLVar) == "" {
		return false, brokerURLVar + " names no secrets broker to trade it at", nil
	}
	identity, err := machineIdentityOf(env, held)
	if err != nil {
		return false, "", err
	}
	if identity == nil {
		return false, identityVar + " names no identity this machine proves", nil
	}
	return true, "", nil
}

func brokerTradesDeviceLogin(env Env) bool {
	if usesTokenFile(env) {
		return false
	}
	identity, err := machineIdentityOf(env, nil)
	return err == nil && identity != nil && identity.kind == identityDeviceLogin
}

type brokerTokenCredential struct {
	env     Env
	session string
	read    *readTrade
	held    *hookkit.Held
	stderr  io.Writer
}

func brokerCredential(env Env, session string, read *readTrade, held *hookkit.Held, stderr io.Writer) (dispatchhttp.Credential, error) {
	return &brokerTokenCredential{env: env, session: session, read: read, held: held, stderr: stderr}, nil
}

func (b *brokerTokenCredential) Headers(ctx context.Context, method, url, session string) (http.Header, error) {
	return nil, errors.New("the secrets broker trade is not ported yet")
}

func (b *brokerTokenCredential) Stale() {}

type fileTokenCredential struct {
	tokenFile   string
	keyFile     string
	url         string
	proofOrigin string
}

func (f fileTokenCredential) Headers(ctx context.Context, method, url, session string) (http.Header, error) {
	return nil, errors.New("the token-file credential is not ported yet")
}
