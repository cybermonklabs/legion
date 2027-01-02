package dispatchsettings

import (
	"errors"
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

func requiredVariable(env Env, name, kind string) (string, error) {
	named := env.trimmed(name)
	if named == "" {
		return "", newSettingError(name + " is required by " + identityVar + "=" + kind)
	}
	return named, nil
}

func requiredVariables(env Env, kind string, names ...string) ([]string, error) {
	values := make([]string, 0, len(names))
	for _, name := range names {
		value, err := requiredVariable(env, name, kind)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

func machineIdentityOf(env Env, held *hookkit.Held) (subjectSource, error) {
	kind := env.trimmed(identityVar)
	switch kind {
	case "":
		return nil, nil
	case identityKubernetes, identityOIDC:
		file, err := requiredVariable(env, machineTokenFileVar, kind)
		if err != nil {
			return nil, err
		}
		tokenType := subjectTokenTypeKubernetes
		if kind == identityOIDC {
			tokenType = subjectTokenTypeJWT
		}
		return projectedToken(file, machineTokenFileVar, tokenType), nil
	case identityMetadata:
		audience, err := requiredVariable(env, machineAudienceVar, kind)
		if err != nil {
			return nil, err
		}
		return metadataIdentity(audience, env), nil
	case identityPool:
		values, err := requiredVariables(env, kind, machineTokenFileVar, machineAudienceVar, poolAudienceVar, poolAccountVar)
		if err != nil {
			return nil, err
		}
		return poolIdentity(projectedToken(values[0], machineTokenFileVar, subjectTokenTypeKubernetes), values[2], values[3], values[1], env, held), nil
	case identityGitHubActions:
		values, err := requiredVariables(env, kind, actionsRequestURLVar, actionsRequestToken, machineAudienceVar)
		if err != nil {
			return nil, err
		}
		if held != nil {
			held.Hold(values[1])
			dispatchhttp.HoldURLUserinfo(values[0], held)
		}
		return githubActionsIdentity(values[0], values[1], values[2], held), nil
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
		return newDeviceLoginIdentity(file, broker, held), nil
	case identityPane:
		registrar, err := requiredVariable(env, paneRegistrarVar, kind)
		if err != nil {
			return nil, err
		}
		return paneIdentity(registrar, paneRegistrarVar), nil
	}
	return nil, newSettingError(identityVar + " names no identity this machine can prove; it takes kubernetes, oidc, metadata, pool, github-actions, device-login or pane")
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
	_, device := identity.(*deviceLoginIdentity)
	return err == nil && device
}
