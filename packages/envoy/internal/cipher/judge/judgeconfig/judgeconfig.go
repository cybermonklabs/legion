// Package judgeconfig reads cipher-judge's settings from its environment: the model it asks, its
// own reader of Dispatch, cipherd's API with the judge caller's token, and, for replay, the
// access-review caller's token for the grant log. It links no package of the broker's store,
// secret store, policy, API or configuration, so the judge's program reads its settings without
// them.
package judgeconfig

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/redact"
)

// The settings cipher-judge reads. The model's and Dispatch's names are the ones cipherd read at
// main (config.Config's Judge fields); the new ones carry the JUDGE_ prefix.
const (
	ModelURLSetting          = "BROKER_JUDGE_MODEL_URL"
	ModelSetting             = "BROKER_JUDGE_MODEL"
	ModelProtocolSetting     = "BROKER_JUDGE_MODEL_PROTOCOL"
	ModelAudienceSetting     = "BROKER_JUDGE_MODEL_AUDIENCE"
	ModelAccountSetting      = "BROKER_JUDGE_MODEL_ACCOUNT"
	DispatchURLSetting       = "BROKER_JUDGE_DISPATCH_URL"
	DispatchTokenFileSetting = "BROKER_JUDGE_DISPATCH_TOKEN_FILE"
	BrokerURLSetting         = "JUDGE_BROKER_URL"
	BrokerTokenFileSetting   = "JUDGE_BROKER_TOKEN_FILE"
	ReviewTokenFileSetting   = "JUDGE_REVIEW_TOKEN_FILE"
)

// DefaultModelProtocol is the protocol of a model that BROKER_JUDGE_MODEL_PROTOCOL names none for.
const DefaultModelProtocol = "anthropic-messages"

// ModelProtocols are the wire protocols the judge's model may speak: agentloop's four Run kinds.
var ModelProtocols = []string{"anthropic-messages", "openai-responses", "openai-chat", "azure-anthropic"}

// Replay is what cipher-judge replay runs with.
type Replay struct {
	// ModelURL is the base URL the model is called at, an absolute http(s) URL; Model the model's
	// id there; ModelProtocol the wire protocol it speaks (DefaultModelProtocol when unset);
	// ModelAudience the audience of the Google identity token presented there; and ModelAccount
	// the Google service account whose token is minted for it, "" for the machine's own.
	ModelURL, Model, ModelProtocol, ModelAudience, ModelAccount string
	// DispatchURL is the Dispatch a past request's reason is read from, and DispatchTokenFile the
	// file of the judge's own token for it.
	DispatchURL, DispatchTokenFile string
	// BrokerURL is cipherd's API, and BrokerTokenFile the file of the judge's own Kubernetes
	// ServiceAccount token, which calls as the caller judge.
	BrokerURL, BrokerTokenFile string
	// ReviewTokenFile is the file of the access-review caller's token, which reads the grant log.
	ReviewTokenFile string
}

// LoadReplay reads replay's settings through getenv, os.Getenv in the program. Every setting but
// the protocol and the account is required, each URL is an absolute http(s) URL, the protocol is
// one of ModelProtocols, and the account is one user-managed Google service account, as cipherd
// held them. A refusal names the setting.
func LoadReplay(getenv func(string) string) (Replay, error) {
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	r := Replay{
		ModelURL: get(ModelURLSetting), Model: get(ModelSetting), ModelProtocol: get(ModelProtocolSetting),
		ModelAudience: get(ModelAudienceSetting), ModelAccount: get(ModelAccountSetting),
		DispatchURL: get(DispatchURLSetting), DispatchTokenFile: get(DispatchTokenFileSetting),
		BrokerURL: get(BrokerURLSetting), BrokerTokenFile: get(BrokerTokenFileSetting),
		ReviewTokenFile: get(ReviewTokenFileSetting),
	}
	if r.ModelProtocol == "" {
		r.ModelProtocol = DefaultModelProtocol
	}
	required := []struct{ name, value string }{
		{ModelURLSetting, r.ModelURL}, {ModelSetting, r.Model}, {ModelAudienceSetting, r.ModelAudience},
		{DispatchURLSetting, r.DispatchURL}, {DispatchTokenFileSetting, r.DispatchTokenFile},
		{BrokerURLSetting, r.BrokerURL}, {BrokerTokenFileSetting, r.BrokerTokenFile},
		{ReviewTokenFileSetting, r.ReviewTokenFile},
	}
	var missing []string
	for _, setting := range required {
		if setting.value == "" {
			missing = append(missing, setting.name)
		}
	}
	if len(missing) > 0 {
		return Replay{}, fmt.Errorf("cipher-judge replay needs %s; missing %s", names(required), strings.Join(missing, ", "))
	}
	for _, setting := range []struct{ name, value string }{
		{ModelURLSetting, r.ModelURL}, {DispatchURLSetting, r.DispatchURL}, {BrokerURLSetting, r.BrokerURL},
	} {
		if parsed, err := url.Parse(setting.value); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return Replay{}, fmt.Errorf("%s must be an absolute http(s) URL: %q", setting.name, redact.URL(setting.value))
		}
	}
	if !slices.Contains(ModelProtocols, r.ModelProtocol) {
		return Replay{}, fmt.Errorf("%s must be one of %s, got %q", ModelProtocolSetting, strings.Join(ModelProtocols, ", "), r.ModelProtocol)
	}
	if r.ModelAccount != "" {
		if !secrets.ValidServiceAccountEmail(r.ModelAccount) {
			return Replay{}, fmt.Errorf("%s must name one user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, got %q", ModelAccountSetting, r.ModelAccount)
		}
		if secrets.IsServiceAgent(r.ModelAccount) {
			return Replay{}, fmt.Errorf("%s names a Google-managed service agent, got %q: name a user-managed account of your own", ModelAccountSetting, r.ModelAccount)
		}
	}
	return r, nil
}

// names is the settings' names, joined.
func names(settings []struct{ name, value string }) string {
	out := make([]string, len(settings))
	for i, setting := range settings {
		out[i] = setting.name
	}
	return strings.Join(out, ", ")
}
