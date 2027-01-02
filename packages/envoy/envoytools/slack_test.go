package envoytools_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func slackOptions(t *testing.T, r *envoyopstest.Rig, apiURL string) (envoytools.Options, *slackposttest.Broker) {
	t.Helper()
	if err := posterCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	broker := slackposttest.NewBroker(t)
	env := append(broker.Env("granted", apiURL), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName, posterVariable+"=1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return envoytools.Options{Config: r.Config(), Slack: slackpost.Environment{Lookup: slackposttest.Lookup(env), Environ: env, Poster: []string{executable}}}, broker
}

func posterCopyRefusal() error {
	if value, ok := os.LookupEnv(posterVariable); ok {
		return fmt.Errorf("this process has %s=%s, so a test started it as the poster, but it runs the tests: this build of the tests has no TestMain that runs the poster, and a copy started here would run the tests again", posterVariable, value)
	}
	return nil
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
	if !strings.HasPrefix(text, "SLACK_UNANSWERED: ") || !strings.Contains(text, "\nApplied: unknown") || len(slack.Calls()) != 1 {
		t.Errorf("a lost answer: %q after %d posts; want one post, the code SLACK_UNANSWERED and its outcome unknown", text, len(slack.Calls()))
	}
}

func TestSlackPostKeepsTheSessionTheSocketNamedFirst(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
	changed := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""), socketSession(sessionB, ""))
	options, broker := slackOptions(t, changed, slack.URL)
	session := connect(t, options)
	succeed(t, session, "envoy_whoami", nil)
	if text := fail(t, session, "slack_post", map[string]any{"channel": "C00000000", "text": "hi"}); !strings.HasPrefix(text, "SESSION_CHANGED: ") {
		t.Errorf("slack_post after the socket named another session: %q; want SESSION_CHANGED", text)
	}
	if calls := broker.Calls(t); len(calls) != 0 {
		t.Errorf("the broker was asked %v after the session changed", calls)
	}
	if len(slack.Calls())+len(slack.Reads()) != 0 {
		t.Error("Slack was called after the session changed")
	}

	same := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	sameOptions, _ := slackOptions(t, same, slack.URL)
	control := connect(t, sameOptions)
	succeed(t, control, "envoy_whoami", nil)
	succeed(t, control, "slack_post", map[string]any{"channel": "C00000000", "text": "hi"})
	if posts := len(slack.Calls()); posts != 1 {
		t.Errorf("control: %d posts while the socket names the same session, want one", posts)
	}
}

func TestSlackPostFailuresGiveThePostersMessageAndWhetherItApplied(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		answer     slackposttest.Answer
	}{
		{"a refusal", "SLACK_REFUSED: Slack refused chat.postMessage: not_in_channel\n- Slack answered not_in_channel.\nApplied: no",
			slackposttest.JSON(map[string]any{"ok": false, "error": "not_in_channel"})},
		{"a lost answer", "SLACK_UNANSWERED: Slack did not answer chat.postMessage: the message may have been posted, and posting it again may post it twice\nApplied: unknown\n" +
			"The post may have landed, and posting again may post it twice. Look in the channel before you post again.",
			slackposttest.Answer{Drop: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(tc.answer), nil)
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			options, _ := slackOptions(t, r, slack.URL)
			text := fail(t, connect(t, options), "slack_post", map[string]any{"channel": "C00000000", "text": "hi"})
			if text != tc.want {
				t.Errorf("slack_post after %s:\n%s\nwant the code of slackpost.Code and the poster's message, then whether it applied (R17 P6 (a))\n%s", tc.name, text, tc.want)
			}
			if posts := len(slack.Calls()); posts != 1 {
				t.Errorf("%d posts after %s, want one", posts, tc.name)
			}
		})
	}
}

func TestSlackPostWhosePosterGivesNoAnswerAfterTheReleaseGivesTheCommandsText(t *testing.T) {
	slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), slackposttest.Fixed(slackposttest.ChannelInfo()))
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	options, broker := slackOptions(t, r, slack.URL)
	env := append(slices.Clone(options.Slack.Environ), "FAKE_BROKER=timeout-after-inject")
	options.Slack.Environ, options.Slack.Lookup = env, slackposttest.Lookup(env)
	started := time.Now()
	text := fail(t, connect(t, options), "slack_post", map[string]any{"channel": "C00000000", "text": "hi"})
	waited := time.Since(started)
	const want = "POSTER_TIMEOUT: slack_post got no answer within 30 s: the message may have been posted, and posting it again may post it twice\nApplied: unknown\n" +
		"The post may have landed, and posting again may post it twice. Look in the channel before you post again."
	if text != want {
		t.Errorf("slack_post when the poster gives no answer after the release:\n%s\nwant exactly the stderr of envoy slack message send for the same case: the two lines of row E-M4n (slack-post.ts:432 at ae66beb1fd56), then the command's hint line (R17 P6 (a))\n%s", text, want)
	}
	if waited < 30*time.Second {
		t.Errorf("the tool gave its error after %s; want the 30 s wait of POST_TIMEOUT_MS (slack-post.ts:15 at ae66beb1fd56)", waited)
	}
	if calls := broker.Calls(t); len(calls) != 1 {
		t.Errorf("%d broker calls, want one", len(calls))
	}
	if contacts := r.Listener.Requests(); len(contacts) != 0 || len(slack.Calls())+len(slack.Reads()) != 0 {
		t.Errorf("a Slack post whose poster never ran made listener requests %v, %d Slack posts and %d Slack reads; want none", contacts, len(slack.Calls()), len(slack.Reads()))
	}
}
