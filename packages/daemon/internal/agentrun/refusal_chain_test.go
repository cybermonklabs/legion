//go:build omp_refusal_chain

package agentrun_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

const (
	opus = "anthropic/claude-opus-5-6"
	sol  = "openai/gpt-6.1-sol-flex"
)

const chainModels = `providers:
  anthropic:
    baseUrl: %s
    auth: apiKey
    api: anthropic-messages
    apiKey: a-key
    models:
      - {id: claude-opus-5-6, name: Opus, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}
  openai:
    baseUrl: %s
    apiKey: a-key
    api: openai-responses
    models:
      - {id: gpt-6.1-sol-flex, name: Sol, reasoning: true, input: [text], contextWindow: 915000, maxTokens: 128000}
      - {id: gpt-small, name: Small, reasoning: false, input: [text], contextWindow: 915000, maxTokens: 128000}
`

const chainSettings = `modelRoles:
  default: %[1]s
  task: %[1]s
  smol: openai/gpt-small
retry:
  maxRetries: 3
  maxDelayMs: 310000
  rateLimitWalksChain: true
  fallbackReturn: compaction
  fallbackChains:
    %[1]s: [%[2]s]
`

type chainRun struct {
	*liveRun
	fake *modelfake.Fake
}

func liveChain(t *testing.T, model, next string, answer modelfake.Turn) *chainRun {
	t.Helper()
	omp, fake := testbin.OMP(t), modelfake.Start(t, modelfake.Options{})
	_, id, _ := strings.Cut(model, "/")
	fake.Script(modelfake.Rule{Model: id, Turn: answer})
	fake.Script(modelfake.Rule{Turn: modelfake.Turn{Text: "Done."}})
	rig := liveRig(t, map[string]string{
		"home/.omp/agent/models.yml": fmt.Sprintf(chainModels, fake.BaseURL(modelfake.Anthropic, ""), fake.BaseURL(modelfake.Responses, "")),
		"home/.omp/agent/config.yml": fmt.Sprintf(chainSettings, model, next),
	}, ompsessions.StorageVariable+"="+ompsessions.FileStorage, "AWS_EC2_METADATA_DISABLED=true",
		"HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1")
	testbin.OMPHome(t, omp, filepath.Join(rig.dir, "home"))
	settings := ohmypi.Settings{
		Program:     []string{omp, "acp"},
		Environment: rig.settings.Environment,
		Directory:   rig.settings.Directory,
		Socket:      rig.settings.Socket,
		RoleText:    filepath.Join(rig.dir, "role.md"),
		Model:       model,
		SeesFiles:   true,
	}
	return &chainRun{rig.live(t, func() (agentrun.Program, error) { return ohmypi.Prepare(settings) }), fake}
}

func (r *chainRun) work(t *testing.T, text string) (asked []string, ends []journal.End) {
	t.Helper()
	requests, known := len(r.fake.Requests()), len(r.daemon.ends())
	r.liveTurn(t, text)
	eventually(t, 2*time.Minute, "the work did not end", func() bool {
		ends = r.daemon.ends()[known:]
		return len(ends) > 0 && ends[len(ends)-1].NextTry.IsZero()
	})
	for _, request := range r.fake.Requests()[requests:] {
		if len(request.Tools) > 0 {
			asked = append(asked, string(request.API)+"/"+request.Model)
		}
	}
	return asked, ends
}

func TestARefusalGoesDownTheChainOfOhMyPi(t *testing.T) {
	const (
		policy = `{"error":{"message":"This content was flagged for possible cybersecurity risk.","type":"invalid_request_error","param":null,"code":"cyber_policy"}}`
		limit  = `{"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed your account's rate limit."}}`
	)
	for name, tc := range map[string]struct {
		model, next   string
		answer        modelfake.Turn
		triesAgain    bool
		first, second []string
	}{
		"Anthropic refuses": {
			model: opus, next: sol, answer: modelfake.Turn{Stop: "refusal"},
			first: []string{opus, opus, opus, sol}, second: []string{sol},
		},
		"OpenAI refuses with a status": {
			model: sol, next: opus, answer: modelfake.Turn{Status: 400, ErrorBody: policy},
			first: []string{sol, opus}, second: []string{sol, opus},
		},
		"OpenAI refuses in its stream": {
			model: sol, next: opus, answer: modelfake.Turn{Stop: "cyber_policy"},
			first: []string{sol, opus}, second: []string{sol, opus},
		},
		"Anthropic refuses after words": {
			model: opus, next: sol, answer: modelfake.Turn{Text: "First,", Stop: "refusal"}, triesAgain: true,
			first: []string{opus, sol}, second: []string{sol},
		},
		"OpenAI refuses after words": {
			model: sol, next: opus, answer: modelfake.Turn{Text: "First,", Stop: "cyber_policy"}, triesAgain: true,
			first: []string{sol, opus}, second: []string{opus},
		},
		"OpenAI's filter stops the words": {
			model: sol, next: opus, answer: modelfake.Turn{Text: "First,", Stop: "content_filter"}, triesAgain: true,
			first: []string{sol, opus}, second: []string{opus},
		},
		"a rate limit": {
			model: opus, next: sol, answer: modelfake.Turn{Status: 429, ErrorBody: limit},
			first: []string{opus, sol}, second: []string{sol},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := liveChain(t, tc.model, tc.next, tc.answer)
			for i, want := range [][]string{tc.first, tc.second} {
				asked, ends := r.work(t, fmt.Sprintf("Do step %d.", i+1))
				if !slices.Equal(asked, want) {
					t.Errorf("step %d asked %q, want %q", i+1, asked, want)
				}
				if i == 0 && tc.triesAgain && len(ends) > 1 {
					if first := ends[0]; first.Reason != launcherwire.EndReasonFailed || first.Error.Code != "model_refused" {
						t.Errorf("step %d ended %+v first, want a refusal", i+1, first)
					}
					ends = ends[1:]
				}
				if len(ends) != 1 || ends[0].Reason != launcherwire.EndReasonCompleted {
					t.Errorf("step %d ended %+v, want one completed turn", i+1, ends)
				}
			}
		})
	}
}
