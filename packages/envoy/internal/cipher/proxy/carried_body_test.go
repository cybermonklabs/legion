package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestARevokedGrantEndsACallWhoseBodyIsStillComing: the proxy reads the body of some calls before
// it hands them to their service. Such a call is under the watch while the command still sends its
// body, so a revocation in that time ends it at the watch's next read, as it ends every carried
// call, and nothing of it reaches the service.
func TestARevokedGrantEndsACallWhoseBodyIsStillComing(t *testing.T) {
	type held struct {
		r                 *rig
		watched           *watchedGrants
		registry          *metrics.Registry
		password, grantID string
		request           *http.Request
		body              string
	}
	slack := func(secret requests.AirlockSecret) func(t *testing.T) held {
		return func(t *testing.T) held {
			r, watched, registry := newCarriedRig(t, slackRules(), slackAPIHost)
			answerLookups(r)
			grantSlack(r, channelsOnlyPlaceholder, testGrantID, secret)
			request, err := newRequest(t.Context(), http.MethodPost, "https://"+slackAPIHost+slackPostPath, "",
				"Authorization", "Bearer "+channelsOnlyPlaceholder, "Content-Type", slackJSON)
			if err != nil {
				t.Fatal(err)
			}
			return held{r, watched, registry, channelsOnlyPlaceholder, testGrantID, request, postTo(channelA)}
		}
	}
	value := map[string]string{requests.SlotValue: slackValue}
	for _, row := range []struct {
		name  string
		start func(t *testing.T) held
	}{
		{"a post with the Legion Slack bot token", slack(requests.AirlockSecret{Slots: value, ChannelsOnly: true})},
		{"a private project's Slack post", slack(requests.AirlockSecret{Slots: value, Limited: true, Channels: []string{channelA}})},
		{"a call signed for AWS", func(t *testing.T) held {
			r, watched, registry := newCarriedRig(t, awsRules())
			awsGrant(r, false)
			const body = `{"TableName":"notes"}`
			request := awsRequest(t, http.MethodPost, "https://"+boundHost+"/", body, "dynamodb", false)
			return held{r, watched, registry, awsKeyPlaceholder, testGrantID, request, body}
		}},
		{"a GraphQL call that names its account in its body", func(t *testing.T) held {
			watched, options, registry := carriedOptions()
			rr := newRoutedRigWith(t, watched.fakeGrants, options, routedStand(), appGrant(routedApp, "acme"))
			request, err := newRequest(t.Context(), http.MethodPost, "https://"+boundHost+githubGraphQLPath, "",
				"Authorization", "token "+rr.holder(routedApp, "acme"), "Content-Type", "application/json")
			if err != nil {
				t.Fatal(err)
			}
			return held{rr.rig, watched, registry, rr.password, testGrantID, request, graphQL(`{repository(owner:"acme",name:"a"){id}}`, `{}`)}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := row.start(t)
			body, rest := io.Pipe()
			defer rest.Close()
			request := h.request.WithContext(testwait.Context(t))
			request.Body, request.GetBody, request.ContentLength = body, nil, int64(len(h.body))
			done := make(chan called, 1)
			client := h.r.client(h.password)
			go func() {
				answer, err := client.Do(request)
				if err != nil {
					done <- called{err: err}
					return
				}
				defer answer.Body.Close()
				read, err := io.ReadAll(answer.Body)
				done <- called{answer: answer, body: string(read), err: err}
			}()
			if _, err := io.Copy(rest, strings.NewReader(h.body[:len(h.body)-1])); err != nil {
				t.Fatalf("send all of the body but its last byte: %v", err)
			}
			awaitCalls(t, h.registry, 1)
			h.watched.endGrant(h.password, h.grantID)
			h.r.watchTick(t)
			endedWith(t, "the call whose body is still coming", []*heldCall{{done: done}}, http.StatusProxyAuthRequired, codeGrantNotLive, requests.ErrGrantNotLive.Error())
			if seen := h.r.requests(); len(seen) != 0 {
				t.Errorf("the service got %+v; want nothing of a call whose grant ended first", seen)
			}
			awaitCalls(t, h.registry, 0)
		})
	}
}
