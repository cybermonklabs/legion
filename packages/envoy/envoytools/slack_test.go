package envoytools_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

// slackOptions is a server whose slack_post asks the fake broker for the token and runs this test
// binary as the poster child, against the fake Slack at apiURL.
func slackOptions(t *testing.T, r *envoyopstest.Rig, apiURL string) (envoytools.Options, *slackposttest.Broker) {
	t.Helper()
	broker := slackposttest.NewBroker(t)
	env := append(broker.Env("granted", apiURL), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName, posterVariable+"=1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return envoytools.Options{Config: r.Config(), Slack: slackpost.Environment{Lookup: slackposttest.Lookup(env), Environ: env, Poster: []string{executable}}}, broker
}

func TestSlackPostPostsThroughTheBrokerAndGivesTodaysResult(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	options, broker := slackOptions(t, r, slack.URL)
	got := succeed(t, connect(t, options), "slack_post", map[string]any{"channel": "C00000000", "text": "Filed as ACME-12."})
	if want := `{"channel":"C00000000","ts":"1700000000.000200"}`; got != want {
		t.Errorf("result %s, want today's %s", got, want)
	}
	calls := slack.Calls()
	if len(calls) != 1 || calls[0].Authorization != "Bearer "+slackposttest.Token || !strings.Contains(string(calls[0].Body), "Filed as ACME-12.") {
		t.Fatalf("Slack calls %+v, want one post with the granted token", calls)
	}
	asked, command := broker.Asked(t)
	if !slices.Contains(asked, slackposttest.SecretName+"=SLACK_POST_BOT_TOKEN") || len(command) == 0 || command[0] != options.Slack.Poster[0] {
		t.Errorf("the broker was asked %v to run %v", asked, command)
	}
	if contacts := r.Listener.Requests(); len(contacts) != 0 {
		t.Errorf("a Slack post made listener requests: %v", contacts)
	}
}

func TestSlackPostRefusesADirectMessageBeforeTheBroker(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	options, broker := slackOptions(t, r, slack.URL)
	text := fail(t, connect(t, options), "slack_post", map[string]any{"channel": "D0123ABCD", "text": "hi"})
	if !strings.HasPrefix(text, "NOT_A_CHANNEL: ") || !strings.Contains(text, "\nApplied: no") {
		t.Errorf("refusal %q, want NOT_A_CHANNEL with nothing applied", text)
	}
	if calls := broker.Calls(t); len(calls) != 0 {
		t.Errorf("the broker was asked %v for a direct message", calls)
	}
	if len(slack.Calls())+len(slack.Reads()) != 0 {
		t.Error("Slack was called for a direct message")
	}
}

func TestSlackPostWhoseAnswerIsLostMayHavePosted(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Answer{Drop: true}), nil)
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	options, _ := slackOptions(t, r, slack.URL)
	text := fail(t, connect(t, options), "slack_post", map[string]any{"channel": "C00000000", "text": "hi"})
	if !strings.Contains(text, "\nApplied: unknown") || len(slack.Calls()) != 1 {
		t.Errorf("a lost answer: %q after %d posts; want one post and its outcome unknown", text, len(slack.Calls()))
	}
}
