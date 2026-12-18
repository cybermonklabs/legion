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
// prefix. Each one's doc comment opens with its name, which the broker's configuration reference
// (cmd/cipher-refgen, readJudgeConfig) lists it by.
const (
	// BROKER_JUDGE_MODEL_URL: the base URL cipher-judge calls its model at, an absolute http(s)
	// URL. serve and replay both require it.
	ModelURLSetting = "BROKER_JUDGE_MODEL_URL"
	// BROKER_JUDGE_MODEL: the id of the model the judge asks, as the endpoint at
	// BROKER_JUDGE_MODEL_URL names it. Every verdict, request.judged row and admitted-keys entry
	// names it, and a decision of the judge's names judge:<model> as its actor. serve and replay
	// both require it.
	ModelSetting = "BROKER_JUDGE_MODEL"
	// BROKER_JUDGE_MODEL_PROTOCOL: the wire protocol that endpoint speaks, one of
	// anthropic-messages (the default, when it is unset), openai-responses, openai-chat and
	// azure-anthropic; any other value refuses the start, naming the setting, the value and the
	// four it takes.
	ModelProtocolSetting = "BROKER_JUDGE_MODEL_PROTOCOL"
	// BROKER_JUDGE_MODEL_AUDIENCE: the audience of the Google identity token cipher-judge
	// presents to the endpoint at BROKER_JUDGE_MODEL_URL, minted for its machine's own identity,
	// or for the service account BROKER_JUDGE_MODEL_ACCOUNT names when that is set. serve and
	// replay both require it.
	ModelAudienceSetting = "BROKER_JUDGE_MODEL_AUDIENCE"
	// BROKER_JUDGE_MODEL_ACCOUNT: optional, the Google service account, by its email, whose
	// identity token the judge presents to its model. With it set, cipher-judge mints that
	// account's token for BROKER_JUDGE_MODEL_AUDIENCE at IAM Service Account Credentials'
	// generateIdToken, spending the access token its metadata server answers for the pod, and
	// never falls back to the metadata server's own identity token: a mint that fails hands the
	// request to its person. Unset, the judge presents the metadata server's identity token. Its
	// principal needs roles/iam.serviceAccountOpenIdTokenCreator on that account. Its value is one
	// user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in
	// lowercase, and a Google-managed service agent is refused.
	ModelAccountSetting = "BROKER_JUDGE_MODEL_ACCOUNT"
	// BROKER_JUDGE_DISPATCH_URL: the base URL of the Dispatch the judge reads a request's issue
	// from, an absolute http(s) URL: the issue its reason names, with its spec, its plan and its
	// recorded approvals, and the ask it cites, as data for the model. It writes nothing there.
	// serve and replay both require it.
	DispatchURLSetting = "BROKER_JUDGE_DISPATCH_URL"
	// BROKER_JUDGE_DISPATCH_TOKEN_FILE: the file of the judge's own projected ServiceAccount token
	// for the Dispatch at BROKER_JUDGE_DISPATCH_URL, read when the judge calls Dispatch and again
	// once what it last read is 30 seconds old, so a rotation needs no restart. serve and replay
	// both require it.
	DispatchTokenFileSetting = "BROKER_JUDGE_DISPATCH_TOKEN_FILE"
	// BROKER_JUDGE_TEST_SKIP_CHECKS: true or false, false when unset, and read by serve alone.
	// With it true, request checks remain recorded but do not prevent model calls.
	// The admitted check remains mandatory. This is the negative control for the local stack.
	// serve exits 1 once a held answer says cipherd's secret store is no development store.
	SkipChecksSetting = "BROKER_JUDGE_TEST_SKIP_CHECKS"
	// JUDGE_BROKER_URL: the base URL of cipherd's API, an absolute http(s) URL: serve's GET
	// /v1/judge/held and POST /v1/judge/verdicts, called as the caller judge, and replay's GET
	// /v1/judge/scopes and GET /v1/grant-log, called as the caller access-review. serve and replay
	// both require it.
	BrokerURLSetting = "JUDGE_BROKER_URL"
	// JUDGE_BROKER_TOKEN_FILE: the file of the judge's own Kubernetes ServiceAccount token, which
	// cipherd's BROKER_API_ACCOUNTS lists as the caller judge, read again once what it last read is
	// 30 seconds old. serve requires it, and replay reads none, so a replay needs no judge
	// credential (R14).
	BrokerTokenFileSetting = "JUDGE_BROKER_TOKEN_FILE"
	// JUDGE_REVIEW_TOKEN_FILE: the file of the token of the caller access-review, which reads GET
	// /v1/grant-log and GET /v1/judge/scopes. replay requires it, and serve reads none.
	ReviewTokenFileSetting = "JUDGE_REVIEW_TOKEN_FILE"
	// JUDGE_ADMITTED_FILE: the admitted-keys file replay writes (--admitted), which names each key
	// serve may ask the model about. serve requires it and refuses to start on a file it cannot
	// read, and reads it again before each poll once its modification time moves; replay reads none.
	AdmittedFileSetting = "JUDGE_ADMITTED_FILE"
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
	// BrokerURL is cipherd's API.
	BrokerURL string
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
	// BrokerTokenFile is the file of the judge's own Kubernetes ServiceAccount token, which calls
	// as the caller judge.
	BrokerTokenFile string
	// AdmittedFile is the admitted-keys file (R8) that names each key serve may ask the model
	// about, which replay writes.
	AdmittedFile string
	// SkipChecks is BROKER_JUDGE_TEST_SKIP_CHECKS: request checks remain recorded but do not
	// prevent model calls. The admitted check remains mandatory.
	// This is the negative control for the local stack: serve refuses it beside a cipherd whose
	// secret store is no development store (judge.ErrSkipChecksOnAProductionStore).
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

// LoadServe reads serve's settings through getenv, as LoadReplay reads replay's: the judge's own
// token file and the admitted-keys file are required in place of the review token, and BROKER_JUDGE_TEST_SKIP_CHECKS, unset for
// false, is true or false.
func LoadServe(getenv func(string) string) (Serve, error) {
	s := Serve{AdmittedFile: strings.TrimSpace(getenv(AdmittedFileSetting)), BrokerTokenFile: strings.TrimSpace(getenv(BrokerTokenFileSetting))}
	var err error
	s.Judge, err = load("serve", getenv, setting{BrokerTokenFileSetting, s.BrokerTokenFile}, setting{AdmittedFileSetting, s.AdmittedFile})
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
		BrokerURL: get(BrokerURLSetting),
	}
	if j.ModelProtocol == "" {
		j.ModelProtocol = DefaultModelProtocol
	}
	required := append([]setting{
		{ModelURLSetting, j.ModelURL}, {ModelSetting, j.Model}, {ModelAudienceSetting, j.ModelAudience},
		{DispatchURLSetting, j.DispatchURL}, {DispatchTokenFileSetting, j.DispatchTokenFile},
		{BrokerURLSetting, j.BrokerURL},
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
