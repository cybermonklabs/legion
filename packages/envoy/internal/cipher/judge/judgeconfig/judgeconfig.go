// Package judgeconfig reads cipher-judge's settings from its environment: the model it asks, its
// own reader of Dispatch, cipherd's API with the judge caller's token, and, for replay, the
// access-review caller's token for the grant log, and, for serve, the admitted-keys file and the
// local stack's switch that skips the judge's checks. It links no package of the broker's store,
// secret store, policy, API or configuration, so the judge's program reads its settings without
// them.
package judgeconfig

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/redact"
)

// The settings cipher-judge reads. The model's, Dispatch's and the skip-checks switch's names are
// the ones cipherd read at main (config.Config's Judge fields); the new ones carry the JUDGE_
// prefix.
const (
	ModelURLSetting          = "BROKER_JUDGE_MODEL_URL"
	ModelSetting             = "BROKER_JUDGE_MODEL"
	ModelProtocolSetting     = "BROKER_JUDGE_MODEL_PROTOCOL"
	ModelAudienceSetting     = "BROKER_JUDGE_MODEL_AUDIENCE"
	ModelAccountSetting      = "BROKER_JUDGE_MODEL_ACCOUNT"
	DispatchURLSetting       = "BROKER_JUDGE_DISPATCH_URL"
	DispatchTokenFileSetting = "BROKER_JUDGE_DISPATCH_TOKEN_FILE"
	SkipChecksSetting        = "BROKER_JUDGE_TEST_SKIP_CHECKS"
	BrokerURLSetting         = "JUDGE_BROKER_URL"
	BrokerTokenFileSetting   = "JUDGE_BROKER_TOKEN_FILE"
	ReviewTokenFileSetting   = "JUDGE_REVIEW_TOKEN_FILE"
	AdmittedFileSetting      = "JUDGE_ADMITTED_FILE"
)

// DefaultModelProtocol is the protocol of a model that BROKER_JUDGE_MODEL_PROTOCOL names none for.
const DefaultModelProtocol = "anthropic-messages"

// ModelProtocols are the wire protocols the judge's model may speak: agentloop's four Run kinds.
var ModelProtocols = []string{"anthropic-messages", "openai-responses", "openai-chat", "azure-anthropic"}

// Judge is what both of cipher-judge's subcommands run with.
type Judge struct {
	// ModelURL is the base URL the model is called at, an absolute http(s) URL; Model the model's
	// id there; ModelProtocol the wire protocol it speaks (DefaultModelProtocol when unset);
	// ModelAudience the audience of the Google identity token presented there; and ModelAccount
	// the Google service account whose token is minted for it, "" for the machine's own.
	ModelURL, Model, ModelProtocol, ModelAudience, ModelAccount string
	// DispatchURL is the Dispatch a request's reason is read from, and DispatchTokenFile the file
	// of the judge's own token for it.
	DispatchURL, DispatchTokenFile string
	// BrokerURL is cipherd's API, and BrokerTokenFile the file of the judge's own Kubernetes
	// ServiceAccount token, which calls as the caller judge.
	BrokerURL, BrokerTokenFile string
}

// Replay is what cipher-judge replay runs with.
type Replay struct {
	Judge
	// ReviewTokenFile is the file of the access-review caller's token, which reads the grant log.
	ReviewTokenFile string
}

// Serve is what cipher-judge serve runs with.
type Serve struct {
	Judge
	// AdmittedFile is the admitted-keys file (R8) that names each key serve may ask the model
	// about, which replay writes.
	AdmittedFile string
	// SkipChecks is BROKER_JUDGE_TEST_SKIP_CHECKS: the judge's checks before the model are made
	// and recorded, and none of them holds a request back. It is the negative control of those
	// checks, for the broker's local stack alone: serve refuses it beside a cipherd whose secret
	// store is no development store (judge.ErrSkipChecksOnAProductionStore).
	SkipChecks bool
}

// setting is one setting's name and value as read.
type setting struct{ name, value string }

// LoadReplay reads replay's settings through getenv, os.Getenv in the program. Every setting but
// the protocol and the account is required, each URL is an absolute http(s) URL, the protocol is
// one of ModelProtocols, and the account is one user-managed Google service account, as cipherd
// held them. A refusal names the setting.
func LoadReplay(getenv func(string) string) (Replay, error) {
	r := Replay{ReviewTokenFile: strings.TrimSpace(getenv(ReviewTokenFileSetting))}
	var err error
	r.Judge, err = load("replay", getenv, setting{ReviewTokenFileSetting, r.ReviewTokenFile})
	if err != nil {
		return Replay{}, err
	}
	return r, nil
}

// LoadServe reads serve's settings through getenv, as LoadReplay reads replay's: the admitted-keys
// file is required in place of the review token, and BROKER_JUDGE_TEST_SKIP_CHECKS, unset for
// false, is true or false.
func LoadServe(getenv func(string) string) (Serve, error) {
	s := Serve{AdmittedFile: strings.TrimSpace(getenv(AdmittedFileSetting))}
	var err error
	s.Judge, err = load("serve", getenv, setting{AdmittedFileSetting, s.AdmittedFile})
	if err != nil {
		return Serve{}, err
	}
	if skip := strings.TrimSpace(getenv(SkipChecksSetting)); skip != "" {
		if s.SkipChecks, err = strconv.ParseBool(skip); err != nil {
			return Serve{}, fmt.Errorf("%s must be true or false, got %q", SkipChecksSetting, skip)
		}
	}
	return s, nil
}

// load reads the settings both subcommands read, and requires them beside own, the subcommand's
// own required settings, naming the subcommand in a refusal of a missing one.
func load(command string, getenv func(string) string, own ...setting) (Judge, error) {
	get := func(name string) string { return strings.TrimSpace(getenv(name)) }
	j := Judge{
		ModelURL: get(ModelURLSetting), Model: get(ModelSetting), ModelProtocol: get(ModelProtocolSetting),
		ModelAudience: get(ModelAudienceSetting), ModelAccount: get(ModelAccountSetting),
		DispatchURL: get(DispatchURLSetting), DispatchTokenFile: get(DispatchTokenFileSetting),
		BrokerURL: get(BrokerURLSetting), BrokerTokenFile: get(BrokerTokenFileSetting),
	}
	if j.ModelProtocol == "" {
		j.ModelProtocol = DefaultModelProtocol
	}
	required := append([]setting{
		{ModelURLSetting, j.ModelURL}, {ModelSetting, j.Model}, {ModelAudienceSetting, j.ModelAudience},
		{DispatchURLSetting, j.DispatchURL}, {DispatchTokenFileSetting, j.DispatchTokenFile},
		{BrokerURLSetting, j.BrokerURL}, {BrokerTokenFileSetting, j.BrokerTokenFile},
	}, own...)
	var missing []string
	for _, s := range required {
		if s.value == "" {
			missing = append(missing, s.name)
		}
	}
	if len(missing) > 0 {
		return Judge{}, fmt.Errorf("cipher-judge %s needs %s; missing %s", command, names(required), strings.Join(missing, ", "))
	}
	for _, s := range []setting{{ModelURLSetting, j.ModelURL}, {DispatchURLSetting, j.DispatchURL}, {BrokerURLSetting, j.BrokerURL}} {
		if parsed, err := url.Parse(s.value); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return Judge{}, fmt.Errorf("%s must be an absolute http(s) URL: %q", s.name, redact.URL(s.value))
		}
	}
	if !slices.Contains(ModelProtocols, j.ModelProtocol) {
		return Judge{}, fmt.Errorf("%s must be one of %s, got %q", ModelProtocolSetting, strings.Join(ModelProtocols, ", "), j.ModelProtocol)
	}
	if j.ModelAccount != "" {
		if !secrets.ValidServiceAccountEmail(j.ModelAccount) {
			return Judge{}, fmt.Errorf("%s must name one user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, got %q", ModelAccountSetting, j.ModelAccount)
		}
		if secrets.IsServiceAgent(j.ModelAccount) {
			return Judge{}, fmt.Errorf("%s names a Google-managed service agent, got %q: name a user-managed account of your own", ModelAccountSetting, j.ModelAccount)
		}
	}
	return j, nil
}

// names is the settings' names, joined.
func names(settings []setting) string {
	out := make([]string, len(settings))
	for i, s := range settings {
		out[i] = s.name
	}
	return strings.Join(out, ", ")
}
