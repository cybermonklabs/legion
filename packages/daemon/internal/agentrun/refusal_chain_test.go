package agentrun_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

const (
	opus   = "anthropic/claude-opus-5-6"
	sonnet = "anthropic/claude-sonnet-5-6"
	sol    = "openai/gpt-6.1-sol-flex"
	gemini = "google/gemini-4-neon"
)

const chainProviders = `providers:
  anthropic:
    baseUrl: %s
    auth: apiKey
    api: anthropic-messages
    apiKey: a-key
    models:
      - {id: claude-opus-5-6, name: Opus, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}
      - {id: claude-sonnet-5-6, name: Sonnet, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}
  openai:
    baseUrl: %s
    apiKey: a-key
    api: openai-responses
    models:
      - {id: gpt-6.1-sol-flex, name: Sol, reasoning: true, input: [text], contextWindow: 915000, maxTokens: 128000}
  google:
    baseUrl: %s
    apiKey: a-key
    api: openai-completions
    models:
      - {id: gemini-4-neon, name: Gemini, reasoning: true, input: [text], contextWindow: 1048576, maxTokens: 65536}
      - {id: gemini-small, name: Small, reasoning: false, input: [text], contextWindow: 1048576, maxTokens: 65536}
`

const chainSettings = `modelRoles:
  default: %[1]s
  task: %[1]s
  smol: google/gemini-small
retry:
  fallbackReturn: compaction
  fallbackReturnMaxTokens: 20000
`

const chainRole = `retry:
  maxDelayMs: 310000
  rateLimitWalksChain: true
  rateLimitFallbackMaxContextTokens: 915000
  maxRetries: 3
  fallbackNotice: true
  fallbackChains:
    %s: [%s]
`

type answered struct {
	*ohmypi.OhMyPi
	t     *testing.T
	began time.Time
}

func (a answered) Ending(response acp.PromptResponse, failure error) journal.Ending {
	ending := a.OhMyPi.Ending(response, failure)
	said, _ := json.Marshal(response)
	read, _ := json.Marshal(ending)
	a.t.Logf("%7d ms  the answer %s, the error %v; the launcher reads %s", time.Since(a.began).Milliseconds(), said, failure, read)
	return ending
}

type chainRun struct {
	*liveRun
	fake  *modelfake.Fake
	began time.Time
}

func liveChain(t *testing.T, chain []string, answers map[string]modelfake.Turn) *chainRun {
	t.Helper()
	omp, fake := testbin.OMP(t), modelfake.Start(t, modelfake.Options{})
	for model, turn := range answers {
		_, id, _ := strings.Cut(model, "/")
		fake.Script(modelfake.Rule{Model: id, Turn: turn})
	}
	fake.Script(modelfake.Rule{Turn: modelfake.Turn{Text: "Done."}})
	rig := liveRig(t, map[string]string{
		"home/.omp/agent/models.yml": fmt.Sprintf(chainProviders, fake.BaseURL(modelfake.Anthropic, ""), fake.BaseURL(modelfake.Responses, ""), fake.BaseURL(modelfake.Chat, "")),
		"home/.omp/agent/config.yml": fmt.Sprintf(chainSettings, chain[0]),
		"chain.yml":                  fmt.Sprintf(chainRole, chain[0], strings.Join(chain[1:], ", ")),
	}, ompsessions.StorageVariable+"="+ompsessions.FileStorage, "AWS_EC2_METADATA_DISABLED=true",
		"HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1")
	testbin.OMPHome(t, omp, filepath.Join(rig.dir, "home"))
	rig.settings.Environment = append(rig.settings.Environment, "PI_CONFIG_FILES="+filepath.Join(rig.dir, "chain.yml"))
	rig.settings.NewTries = 2
	settings := ohmypi.Settings{
		Program:     []string{omp, "acp"},
		Environment: rig.settings.Environment,
		Directory:   rig.settings.Directory,
		Socket:      rig.settings.Socket,
		RoleText:    filepath.Join(rig.dir, "role.md"),
		Model:       chain[0],
		SeesFiles:   true,
	}
	began := time.Now()
	return &chainRun{rig.live(t, func() (agentrun.Program, error) {
		program, err := ohmypi.Prepare(settings)
		return answered{program, t, began}, err
	}), fake, began}
}

func (r *chainRun) settles(t *testing.T, text string) []journal.End {
	t.Helper()
	known := len(r.daemon.ends())
	r.liveTurn(t, text)
	var ends []journal.End
	eventually(t, 20*time.Minute, "the work did not settle", func() bool {
		ends = r.daemon.ends()[known:]
		return len(ends) > 0 && ends[len(ends)-1].NextTry.IsZero()
	})
	return ends
}

func (r *chainRun) asked(after int) []string {
	var models []string
	for _, request := range r.fake.Requests()[after:] {
		if len(request.Tools) > 0 {
			models = append(models, fmt.Sprintf("%d ms %s", request.Time.Sub(r.began).Milliseconds(), request.Model))
		}
	}
	return models
}

func TestARefusalGoesDownTheChainOfOhMyPi(t *testing.T) {
	const words = "I can begin with the first half of it."
	policy := `{"error":{"message":"This content was flagged for possible cybersecurity risk.","type":"invalid_request_error","param":null,"code":"cyber_policy"}}`
	limit := `{"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed your account's rate limit."}}`
	refusal := modelfake.Turn{Stop: "refusal"}
	for name, tc := range map[string]struct {
		chain   []string
		answers map[string]modelfake.Turn
	}{
		"Anthropic refuses before a word":          {[]string{opus, sol, sonnet}, map[string]modelfake.Turn{opus: refusal}},
		"Anthropic refuses after words":            {[]string{opus, sol, sonnet}, map[string]modelfake.Turn{opus: {Text: words, Stop: "refusal"}}},
		"cyber_policy as a status":                 {[]string{sol, opus, sonnet}, map[string]modelfake.Turn{sol: {Status: 400, ErrorBody: policy}}},
		"cyber_policy in the stream":               {[]string{sol, opus, sonnet}, map[string]modelfake.Turn{sol: {Stop: "cyber_policy"}}},
		"cyber_policy after words":                 {[]string{sol, opus, sonnet}, map[string]modelfake.Turn{sol: {Text: words, Stop: "cyber_policy"}}},
		"OpenAI's content filter after words":      {[]string{sol, opus, sonnet}, map[string]modelfake.Turn{sol: {Text: words, Stop: "content_filter"}}},
		"the gateway's content filter after words": {[]string{gemini, opus, sonnet}, map[string]modelfake.Turn{gemini: {Text: words, Stop: "content_filter"}}},
		"each model refuses":                       {[]string{opus, sol, sonnet}, map[string]modelfake.Turn{opus: refusal, sol: {Stop: "cyber_policy"}, sonnet: refusal}},
		"a rate limit":                             {[]string{opus, sol, sonnet}, map[string]modelfake.Turn{opus: {Status: 429, ErrorBody: limit}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := liveChain(t, tc.chain, tc.answers)
			for _, text := range []string{"Do the first thing.", "Do the second thing."} {
				before := len(r.fake.Requests())
				ends := r.settles(t, text)
				asked := r.asked(before)
				if len(asked) == 0 {
					t.Errorf("%s asked no model", text)
				}
				t.Logf("CHAIN %s | %s | asked %d: %s", name, text, len(asked), strings.Join(asked, ", "))
				for _, end := range ends {
					t.Logf("CHAIN %s | %s | the turn ended %s, model %s, error %+v, last try %t", name, text, end.Reason, end.Model, end.Error, end.LastTry)
				}
				if last := ends[len(ends)-1]; last.Reason != launcherwire.EndReasonCompleted {
					t.Logf("CHAIN %s | %s | the work stands", name, text)
				}
			}
		})
	}
}
