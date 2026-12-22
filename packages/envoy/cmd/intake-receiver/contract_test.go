package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
	"github.com/stretchr/testify/require"
)

func TestTheBuiltReceiverStoresBeforeItAnswersAndRefusesUnderBackpressure(t *testing.T) {
	// Serial: this builds the real command once and exercises wall-clock store bounds.
	for _, row := range []string{
		"last chunk", "metadata", "large delivery", "small github", "small slack",
		"bad signature", "full store", "body budget", "slow store",
		"app rate limited", "slack last chunk", "slack metadata", "slack delivery",
		"slack malformed", "slack null", "slack malformed bad signature", "slack null bad signature",
	} {
		t.Run(row, func(t *testing.T) {
			seed, publicKey := testnkeys.User(t)
			grant := natsgrant.IntakeReceiver()
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: publicKey, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}})
			admin := testnats.Connect(t, server.AdminURL)
			options := []intaketest.Option{}
			if row == "full store" {
				options = append(options, intaketest.DeliveriesMessages(1))
			}
			intaketest.MakeStores(t, admin, options...)
			js, err := admin.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			proxy := testnats.StartProxy(t, server.URL())
			environment := []string{"NATS_NKEY_SEED=" + seed}
			if row == "body budget" {
				environment = append(environment, "ENVOY_INTAKE_BODY_BUDGET=2048")
			}
			process, public, observations := receiverProcess(t, proxy.URL(), environment...)
			awaitCLIHealth(t, process, observations, "/readyz", 200)
			type answer struct {
				code   int
				header http.Header
				body   string
				err    error
			}
			// exchange is one request in flight: responded closes at the first byte of the
			// answer, before its status line and body are read, so a row that holds an
			// acknowledgement sees an answer begun before it; answered receives the whole answer.
			type exchange struct {
				responded <-chan struct{}
				answered  <-chan answer
			}
			send := func(request *http.Request) exchange {
				responded, answered := make(chan struct{}), make(chan answer, 1)
				trace := &httptrace.ClientTrace{GotFirstResponseByte: sync.OnceFunc(func() { close(responded) })}
				request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
				go func() {
					response, err := http.DefaultClient.Do(request)
					if err != nil {
						answered <- answer{err: err}
						return
					}
					defer response.Body.Close()
					body, err := io.ReadAll(response.Body)
					answered <- answer{code: response.StatusCode, header: response.Header, body: string(body), err: err}
				}()
				return exchange{responded: responded, answered: answered}
			}
			noAnswer := func(sent exchange) {
				t.Helper()
				select {
				case <-sent.responded:
					t.Fatal("receiver began its answer before acknowledgement")
				case <-time.After(100 * time.Millisecond):
				}
			}
			github := func(id string, body []byte) *http.Request {
				return intaketest.GitHubRequest(t, public+"/webhook/github", "push", id, body, nil)
			}
			stored := func() uint64 {
				info, err := js.StreamInfo(bus.IntakeDeliveriesStream)
				require.NoError(t, err)
				return info.State.Msgs
			}
			readStored := func(route delivery.Route, senderID string, body []byte) {
				t.Helper()
				message, err := js.GetMsg(bus.IntakeDeliveriesStream, 1)
				require.NoError(t, err)
				objects, err := js.ObjectStore(bus.IntakeBodiesBucket)
				require.NoError(t, err)
				d, err := delivery.Read(testnats.Context(t), &nats.Msg{Subject: message.Subject, Header: message.Header, Data: message.Data}, objects)
				require.NoError(t, err)
				require.Equal(t, route, d.Route)
				require.Equal(t, senderID, d.SenderID)
				require.Equal(t, body, d.Body)
				if senderID == "" {
					sum := sha256.Sum256(body)
					digest := hex.EncodeToString(sum[:])
					token := "body" + digest[:28]
					require.Equal(t, digest, d.Digest)
					require.Equal(t, "slack."+token, message.Header.Get(nats.MsgIdHdr))
					require.Equal(t, "envoy.intake.deliveries.slack."+token+"."+d.Attempt, message.Subject)
					if len(body) > delivery.InlineLimit {
						require.Equal(t, "slack."+token+"."+digest+"."+d.Attempt, d.Object)
					}
				}
				if route == delivery.GitHub {
					require.Equal(t, "integration", d.TargetType)
				} else {
					require.Empty(t, d.TargetType)
				}
				if len(body) > delivery.InlineLimit {
					require.NotEmpty(t, d.Object)
					storedBody, err := objects.GetBytes(d.Object, nats.Context(testnats.Context(t)))
					require.NoError(t, err)
					require.Equal(t, body, storedBody)
				} else {
					require.Empty(t, d.Object)
				}
			}
			switch row {
			case "last chunk", "metadata", "large delivery", "slack last chunk", "slack metadata", "slack delivery":
				const chunkSize = 128 << 10 // nats.go's default for PutBytes.
				body := bytes.Repeat([]byte("x"), 2<<20)
				route, senderID := delivery.GitHub, "ack-boundaries"
				request := github(senderID, body)
				if strings.HasPrefix(row, "slack ") {
					body = []byte(`{"padding":"` + strings.Repeat("x", (600<<10)-14) + `"}`)
					require.Greater(t, len(body), delivery.InlineLimit)
					require.LessOrEqual(t, len(body), 1<<20)
					route, senderID = delivery.Slack, ""
					request = intaketest.SlackRequest(t, public+"/webhook/slack", body, time.Now())
				}
				lastChunkSequence := uint64((len(body) + chunkSize - 1) / chunkSize)
				stream, sequence := "OBJ_"+bus.IntakeBodiesBucket, lastChunkSequence
				deliveryAck := row == "large delivery" || row == "slack delivery"
				if row == "metadata" || row == "slack metadata" {
					sequence++
				} else if deliveryAck {
					stream, sequence = bus.IntakeDeliveriesStream, 1
				}
				// Exactly one acknowledgement is gated in each row. The other body
				// acknowledgements cross, so none can hide a missing wait for this one.
				held := proxy.WithholdPublishAck(stream, sequence)
				defer held.Release()
				sent := send(request)
				testwait.Receive(t, row+" acknowledgement held", held.Held())
				noAnswer(sent)
				if !deliveryAck {
					require.Zero(t, stored(), "receipt published before the whole body was acknowledged")
				} else {
					require.EqualValues(t, 1, stored())
					readStored(route, senderID, body)
					noAnswer(sent)
				}
				held.Release()
				got := testwait.Receive(t, "receiver 2xx after all acknowledgements", sent.answered)
				require.NoError(t, got.err)
				require.Equal(t, 200, got.code, got.body)
				readStored(route, senderID, body)
			case "small github", "small slack", "app rate limited":
				held := proxy.WithholdPublishAck(bus.IntakeDeliveriesStream, 1)
				defer held.Release()
				body, route, senderID := []byte(`{}`), delivery.GitHub, "small"
				request := github("small", body)
				if row == "small slack" {
					body, route = []byte(`{"type":"event_callback","event_id":"small"}`), delivery.Slack
					request = intaketest.SlackRequest(t, public+"/webhook/slack", body, time.Now())
				}
				if row == "app rate limited" {
					body, route, senderID = []byte(`{"type":"app_rate_limited","team_id":"TTEST","minute_rate_limited":123}`), delivery.Slack, ""
					request = intaketest.SlackRequest(t, public+"/webhook/slack", body, time.Now())
				}
				sent := send(request)
				testwait.Receive(t, "small delivery acknowledgement held", held.Held())
				noAnswer(sent)
				require.EqualValues(t, 1, stored())
				held.Release()
				got := testwait.Receive(t, "small delivery answered", sent.answered)
				require.NoError(t, got.err)
				require.Equal(t, 200, got.code, got.body)
				readStored(route, senderID, body)
			case "bad signature":
				request := github("bad", []byte(`{}`))
				request.Header.Set("X-Hub-Signature-256", "sha256=bad")
				got := testwait.Receive(t, "bad signature refused", send(request).answered)
				require.NoError(t, got.err)
				require.Equal(t, 401, got.code)
				require.Zero(t, stored())
				info, err := js.StreamInfo("OBJ_" + bus.IntakeBodiesBucket)
				require.NoError(t, err)
				require.Zero(t, info.State.Msgs)
			case "slack malformed", "slack null", "slack malformed bad signature", "slack null bad signature":
				body := []byte(`{"type":`)
				if strings.HasPrefix(row, "slack null") {
					body = []byte("null")
				}
				request := intaketest.SlackRequest(t, public+"/webhook/slack", body, time.Now())
				status := http.StatusBadRequest
				if strings.HasSuffix(row, "bad signature") {
					request.Header.Set("X-Slack-Signature", "v0=bad")
					status = http.StatusUnauthorized
				}
				got := testwait.Receive(t, "invalid Slack envelope refused", send(request).answered)
				require.NoError(t, got.err)
				require.Equal(t, status, got.code)
				require.Zero(t, stored())
				info, err := js.StreamInfo("OBJ_" + bus.IntakeBodiesBucket)
				require.NoError(t, err)
				require.Zero(t, info.State.Msgs)
				refusal := testwait.Until(t, "invalid Slack envelope refusal log", func() (map[string]any, bool) {
					var refusal map[string]any
					for line := range strings.Lines(process.Output.String()) {
						var logged map[string]any
						if json.Unmarshal([]byte(line), &logged) == nil && logged["msg"] == receiver.RefusedLine {
							refusal = logged
						}
					}
					return refusal, refusal != nil
				})
				if status == http.StatusBadRequest {
					sum := sha256.Sum256(body)
					require.Equal(t, "body"+hex.EncodeToString(sum[:])[:28], refusal["sender_id"])
					require.Equal(t, "bad_request", refusal["reason"])
				} else {
					require.Equal(t, "bad_signature", refusal["reason"])
					require.Empty(t, refusal["sender_id"])
				}
				quotedBody, err := json.Marshal(string(body))
				require.NoError(t, err)
				require.NotContains(t, process.Output.String(), string(quotedBody), "no attribute may contain the body string")
				require.NotContains(t, process.Output.String(), `"body":`)
			case "full store":
				require.Equal(t, 200, intaketest.Send(t, github("old", []byte(`{"old":true}`))))
				before, err := js.StreamInfo(bus.IntakeDeliveriesStream)
				require.NoError(t, err)
				old, err := js.GetMsg(bus.IntakeDeliveriesStream, before.State.FirstSeq)
				require.NoError(t, err)
				got := testwait.Receive(t, "full store refused", send(github("new", []byte(`{}`))).answered)
				require.NoError(t, got.err)
				require.Equal(t, 503, got.code)
				process.WaitForOutput(t, `"reason":"full_store"`)
				require.EqualValues(t, 1, stored())
				retained, err := js.GetMsg(bus.IntakeDeliveriesStream, old.Sequence)
				require.NoError(t, err)
				require.Equal(t, old.Data, retained.Data)
			case "body budget":
				held := proxy.WithholdPublishAck(bus.IntakeDeliveriesStream, 1)
				defer held.Release()
				body := bytes.Repeat([]byte("x"), 1024)
				first := send(github("budget-held", body))
				testwait.Receive(t, "first body held in store", held.Held())
				got := testwait.Receive(t, "body budget refused", send(github("budget-full", body)).answered)
				require.NoError(t, got.err)
				require.Equal(t, 503, got.code)
				require.Equal(t, "1", got.header.Get("Retry-After"))
				process.WaitForOutput(t, `"reason":"no_room"`)
				require.EqualValues(t, 1, stored())
				held.Release()
				accepted := testwait.Receive(t, "held body answered", first.answered)
				require.NoError(t, accepted.err)
				require.Equal(t, 200, accepted.code)
			case "slow store":
				held := proxy.WithholdPublishAck(bus.IntakeDeliveriesStream, 1)
				defer held.Release()
				request := github("timeout", []byte(`{}`))
				conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "tcp", request.URL.Host)
				require.NoError(t, err)
				defer conn.Close()
				deadline, ok := testwait.Context(t).Deadline()
				require.True(t, ok)
				require.NoError(t, conn.SetDeadline(deadline))
				began := time.Now()
				require.NoError(t, request.Write(conn))
				testwait.Receive(t, "slow delivery acknowledgement held", held.Held())
				// The headers were read before the acknowledgement was held.
				// Keep the acknowledgement gated until their write deadline has passed.
				writeDeadline := time.NewTimer(8*time.Second + 100*time.Millisecond)
				defer writeDeadline.Stop()
				reader := bufio.NewReader(conn)
				response, err := http.ReadResponse(reader, request)
				require.NoError(t, err)
				body, err := io.ReadAll(response.Body)
				require.NoError(t, err)
				require.NoError(t, response.Body.Close())
				require.Equal(t, 503, response.StatusCode, string(body))
				require.GreaterOrEqual(t, time.Since(began), 7*time.Second)
				require.Less(t, time.Since(began), 8*time.Second)
				process.WaitForOutput(t, `"reason":"store_timeout"`)
				testwait.Receive(t, "eight-second write deadline passed", writeDeadline.C)
				held.Release()
				require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
				late, err := http.ReadResponse(reader, request)
				if err == nil {
					_ = late.Body.Close()
					t.Fatalf("receiver sent another response after the late acknowledgement: %d", late.StatusCode)
				}
				require.EqualValues(t, 1, stored(), "ambiguous timeout must retain its delivery")
			}
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, observations+"/metrics", nil)
			require.NoError(t, err)
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			metrics, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			for _, reason := range []string{"full_store", "no_room", "store_timeout", "bad_request"} {
				if (row == "full store" && reason == "full_store") || (row == "body budget" && reason == "no_room") || (row == "slow store" && reason == "store_timeout") || ((row == "slack malformed" || row == "slack null") && reason == "bad_request") {
					require.Contains(t, string(metrics), fmt.Sprintf(`reason="%s"`, reason))
				}
			}
			require.NoError(t, process.Cmd.Process.Kill())
			process.WaitExit(t, "service proof completed")
			require.NotContains(t, strings.ToLower(process.Output.String()), "permissions violation")
		})
	}
}
