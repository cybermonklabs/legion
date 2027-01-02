package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/listener/legionregistrytest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

const v1BodyLimit = 4 << 20

const (
	githubBodyLimit = 25 << 20
	slackBodyLimit  = 1 << 20
)

func v1Request(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func TestARequestBodyOverTheLimitIsRefused(t *testing.T) {
	t.Parallel()
	now := clocktest.New(time.Unix(1_700_000_000, 0))
	for _, row := range []struct {
		name  string
		limit int
		build func(pad string) *http.Request
	}{
		{name: "a batch of Legion agents", limit: v1BodyLimit, build: func(pad string) *http.Request {
			return v1Request(http.MethodPut, "/v1/legion/agents", `{"entries":[`+legionregistrytest.Entry("ses-body-limit", "INFRA-3589", "tester", "2026-11-16T03:15:00Z")+`],"pad":"`+pad+`"}`)
		}},
		{name: "a Legion agent", limit: v1BodyLimit, build: func(pad string) *http.Request {
			return v1Request(http.MethodPut, "/v1/legion/agents/sessions/ses-body-limit",
				strings.TrimSuffix(legionregistrytest.Entry("ses-body-limit", "INFRA-3589", "tester", "2026-11-16T03:15:00Z"), "}")+`,"pad":"`+pad+`"}`)
		}},
		{name: "a publish", limit: v1BodyLimit, build: func(pad string) *http.Request {
			return v1Request(http.MethodPost, "/v1/messages/publish", `{"topic":"notifications.team.body-limit","source":"agent","message":"a publish of its size","pad":"`+pad+`"}`)
		}},
		{name: "a GitHub delivery", limit: githubBodyLimit, build: func(pad string) *http.Request {
			return parttest.GitHubDelivery("issue_comment", "delivery-body-limit", `{"action":"created","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},`+
				`"issue":{"number":7,"title":"t","html_url":"https://github.com/acme/widgets/issues/7"},`+
				`"comment":{"id":1000,"body":"no mention here","html_url":"https://github.com/acme/widgets/issues/7#issuecomment-1000","user":{"login":"someone","type":"User"}},`+
				`"sender":{"login":"someone","type":"User"},"pad":"`+pad+`"}`)
		}},
		{name: "a Slack delivery", limit: slackBodyLimit, build: func(pad string) *http.Request {
			return slackDelivery(now.Now(), strings.TrimSuffix(slackEvent("Ev_body_limit", "a message of its size"), "}")+`,"pad":"`+pad+`"}`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newBrokerRig(t)
			hooks := webhookRoutes(&webhook.WebhookConfig{
				GitHub:     &webhook.GitHubWebhook{Secret: parttest.WebhookSecret, MentionTrigger: "@legion"},
				Slack:      &webhook.SlackWebhook{Secret: parttest.WebhookSecret},
				BodyBudget: bodybudget.DefaultBodyBudget,
			}, nil, nil, nil, webhook.WithSlackClock(now), webhook.WithSlackAnswerClock(now))
			webhooks := startup.NewGate("webhook", logging.NewWithWriter("test-machine", io.Discard))
			openWebhooks(webhooks, hooks, rig.client, nil, nil, nil, nil, nil)
			routes := http.NewServeMux()
			routes.Handle("/webhook/", webhooks)
			routes.Handle("/v1/", rig.routes)
			stored := func() uint64 {
				t.Helper()
				var messages uint64
				for info := range rig.client.JS().StreamsInfo(natsgo.Context(testwait.Context(t))) {
					messages += info.State.LastSeq
				}
				return messages
			}

			unpadded := row.build("").ContentLength
			over := strings.Repeat("x", row.limit+1-int(unpadded))
			chunked := row.build(over)
			chunked.ContentLength, chunked.TransferEncoding = -1, []string{"chunked"}
			before := stored()
			for name, request := range map[string]*http.Request{"with its Content-Length": row.build(over), "chunked": chunked} {
				answer := answeredByTheGiveUp(t, routes, request)
				if limit := fmt.Sprintf("%d bytes (%d MiB)", row.limit, row.limit>>20); answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), limit) {
					t.Fatalf("one byte over the limit, %s = %d %.300s, want 413 naming %s", name, answer.Code, answer.Body.String(), limit)
				}
			}
			if after := stored(); after != before {
				t.Fatalf("the refused bodies still wrote or published: the streams went from %d to %d messages", before, after)
			}
			if answer := answeredByTheGiveUp(t, routes, row.build(over[1:])); answer.Code != http.StatusOK {
				t.Fatalf("a body at the limit = %d %.300s, want 200", answer.Code, answer.Body.String())
			}
			if after := stored(); after == before {
				t.Fatal("control: the body at the limit stored nothing, so the count above shows nothing")
			}
		})
	}
}
