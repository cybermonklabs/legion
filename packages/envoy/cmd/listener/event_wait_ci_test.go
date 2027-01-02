//go:build testhooks

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	eventWaitCopySubject = "notifications.github.acme.widgets.ci.check_run.completed"
	eventWaitCopyFilter  = "envoy.ci.copies.acme.widgets.check_run.completed"
	eventWaitCopyHead    = "0123456789abcdef0123456789abcdef01234567"
)

// With CI copies on, GitHub's check_run delivery is stored on the CI copy stream alone; a wait on its ci subject reads it
// there and returns it under that subject.
func TestEventWaitReadsACIKindFromTheCopyStream(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := eventWaitMux(client)
	addEventWaitCopyStreams(t, client.JS())
	deliver := eventWaitGitHub(t, client, true)
	deliver(t, 1, checkRunDelivery("lint", 10))
	earlier := eventWaitCopyStoredAt(t, client.JS())
	since := earlier.Add(time.Millisecond)
	testwait.Eventually(t, "the clock to pass the wait's start", func() bool { return time.Now().After(since) })
	deliver(t, 2, checkRunDelivery("test", 11))
	deliver(t, 3, checkRunDelivery("lint", 12))
	if held := notificationCount(t, client.JS()); held != 0 {
		t.Fatalf("the notification stream holds %d messages after the copies; want none, since no session follows them", held)
	}

	t.Run("the first copy since the start that matches, not an earlier one or an unrelated one", func(t *testing.T) {
		reply := serveEventWait(mux, eventWaitPath(eventWaitCopySubject, since, "5s", "match", "check_run.name=lint", "match", "check_run.head_sha="+eventWaitCopyHead))
		requireCheckRunCopy(t, reply, 12)
	})
	t.Run("a pattern of the copy stream's subjects", func(t *testing.T) {
		reply := serveEventWait(mux, eventWaitPath("notifications.github.acme.widgets.ci.>", since, "5s", "match", "check_run.name=test"))
		requireCheckRunCopy(t, reply, 11)
	})
	t.Run("no matching copy", func(t *testing.T) {
		reply := serveEventWait(mux, eventWaitPath(eventWaitCopySubject, since, "300ms", "match", "check_run.name=build"))
		if reply.Code != http.StatusRequestTimeout {
			t.Fatalf("HTTP %d %s, want 408", reply.Code, reply.Body)
		}
	})
	t.Run("a copy stored while the wait runs", func(t *testing.T) {
		answer := startEventWait(t, client, mux, cievidence.CopiesStream, eventWaitCopyFilter, eventWaitPath(eventWaitCopySubject, time.Now(), "5s", "match", "check_run.name=deploy"))
		deliver(t, 4, checkRunDelivery("deploy", 13))
		requireCheckRunCopy(t, testwait.Receive(t, "the live copy", answer), 13)
	})
	t.Run("Envoy's own one-token lanes of the ci kind, which carry no GitHub event", func(t *testing.T) {
		for _, lane := range []string{"notifications.github.acme.widgets.ci.repair", "notifications.github.acme.widgets.ci.receipt", "notifications.github.acme.widgets.ci.*"} {
			reply := serveEventWait(mux, eventWaitPath(lane, since, "5s", "match", "key=repair"))
			if reply.Code != http.StatusBadRequest || !strings.Contains(reply.Body.String(), "ci.check_run.completed") {
				t.Fatalf("%s: HTTP %d %s, want 400 naming a CI event and its action", lane, reply.Code, reply.Body)
			}
		}
	})
}

// With CI copies off, a check_run delivery stores nothing: a wait on its ci subject ends at its deadline where the copy
// stream exists, and at once with 410 where it does not.
func TestEventWaitOnACIKindWithCopiesOff(t *testing.T) {
	t.Parallel()
	t.Run("the copy stream exists", func(t *testing.T) {
		client := setupPublishTestClient(t)
		addEventWaitCopyStreams(t, client.JS())
		since := time.Now()
		eventWaitGitHub(t, client, false)(t, 1, checkRunDelivery("lint", 10))
		reply := serveEventWait(eventWaitMux(client), eventWaitPath(eventWaitCopySubject, since, "500ms", "match", "check_run.name=lint"))
		if reply.Code != http.StatusRequestTimeout {
			t.Fatalf("HTTP %d %s, want 408", reply.Code, reply.Body)
		}
	})
	t.Run("no copy stream", func(t *testing.T) {
		client := setupPublishTestClient(t)
		since := time.Now()
		eventWaitGitHub(t, client, false)(t, 1, checkRunDelivery("lint", 10))
		started := time.Now()
		reply := serveEventWait(eventWaitMux(client), eventWaitPath(eventWaitCopySubject, since, "10s", "match", "check_run.name=lint"))
		if reply.Code != http.StatusGone || !strings.Contains(reply.Body.String(), "stores no CI copies") || time.Since(started) > 5*time.Second {
			t.Fatalf("HTTP %d %s after %s, want 410 at once naming the absent copy stream", reply.Code, reply.Body, time.Since(started))
		}
	})
}

// Like the checks wait (TestCIWaitReportsADeniedConsumerGrant), a ci wait through a NATS grant that lacks the CI copy
// consumer's create, as Dispatch's does, answers 503 event_wait_unavailable once NATS refuses that create; the listener's
// grant reads the copy.
func TestEventWaitReportsADeniedCopyConsumerGrant(t *testing.T) {
	t.Parallel()
	server, adminURL, deniedURL, _, allowedURL := grantedHub(t)
	admin := setupPublishTestClientOn(t, adminURL)
	addEventWaitCopyStreams(t, admin.JS())
	since := time.Now()
	eventWaitGitHub(t, admin, true)(t, 1, checkRunDelivery("lint", 10))
	for _, tc := range []struct {
		name, url string
		denied    bool
	}{
		{"listener grant", allowedURL, false},
		{"Dispatch grant", deniedURL, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := bus.Connect([]string{tc.url}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			reply := serveEventWait(eventWaitMux(client), eventWaitPath(eventWaitCopySubject, since, "2s", "match", "check_run.name=lint"))
			if !tc.denied {
				requireCheckRunCopy(t, reply, 10)
				return
			}
			const want = `{"code":"event_wait_unavailable","error":"event subscription unavailable"}`
			if reply.Code != http.StatusServiceUnavailable || strings.TrimSpace(reply.Body.String()) != want {
				t.Errorf("HTTP %d %s, want 503 %s", reply.Code, reply.Body, want)
			}
			testwait.Eventually(t, "NATS to deny creation of this consumer", func() bool {
				return strings.Contains(strings.Join(violations(server.Log()), "\n"), "$JS.API.CONSUMER.CREATE."+cievidence.CopiesStream+".event-wait-")
			})
		})
	}
}

// A ci wait through a NATS grant that lacks the CI copy stream's STREAM.INFO answers 503 event_wait_unavailable as soon
// as NATS refuses that read, not 408 at the wait's deadline.
func TestEventWaitReportsARefusedCopyStreamInfo(t *testing.T) {
	t.Parallel()
	server, uri := testnats.StartConfig(t, `jetstream {}
authorization {
  users = [
    { user: admin, password: admin, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } },
    { user: noinfo, password: noinfo, permissions: { publish: { allow: [">"], deny: ["$JS.API.STREAM.INFO.`+cievidence.CopiesStream+`"] }, subscribe: { allow: [">"] } } }
  ]
}
`, []string{"-js"}, false)
	admin := setupPublishTestClientOn(t, asUser(t, uri, "admin"))
	addEventWaitCopyStreams(t, admin.JS())
	since := time.Now()
	eventWaitGitHub(t, admin, true)(t, 1, checkRunDelivery("lint", 10))
	client, err := bus.Connect([]string{asUser(t, uri, "noinfo")}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	started := time.Now()
	reply := serveEventWait(eventWaitMux(client), eventWaitPath(eventWaitCopySubject, since, "20s", "match", "check_run.name=lint"))
	const want = `{"code":"event_wait_unavailable","error":"event subscription unavailable"}`
	if took := time.Since(started); reply.Code != http.StatusServiceUnavailable || strings.TrimSpace(reply.Body.String()) != want || took > 10*time.Second {
		t.Fatalf("HTTP %d %s after %s, want 503 %s before the deadline", reply.Code, reply.Body, took, want)
	}
	testwait.Eventually(t, "NATS to deny the copy stream's info", func() bool {
		return strings.Contains(strings.Join(violations(server.Log()), "\n"), "$JS.API.STREAM.INFO."+cievidence.CopiesStream)
	})
}

// A wait whose start lies before a copy the stream has removed is refused with 410; one that starts after it is answered.
func TestEventWaitRefusesAStartBeforeTheCopiesTheStreamRemoved(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := eventWaitMux(client)
	js := client.JS()
	addEventWaitCopyStreams(t, js)
	deliver := eventWaitGitHub(t, client, true)
	before := time.Now()
	deliver(t, 1, checkRunDelivery("lint", 10))
	removed := eventWaitCopyStoredAt(t, js)
	dropCICopies(t, js)

	t.Run("every copy removed", func(t *testing.T) {
		reply := serveEventWait(mux, eventWaitPath(eventWaitCopySubject, before, "5s", "match", "check_run.name=lint"))
		if reply.Code != http.StatusGone || !strings.Contains(reply.Body.String(), "was removed") {
			t.Fatalf("HTTP %d %s, want 410", reply.Code, reply.Body)
		}
	})
	t.Run("a start after the last removed copy", func(t *testing.T) {
		reply := serveEventWait(mux, eventWaitPath(eventWaitCopySubject, removed.Add(time.Millisecond), "300ms", "match", "check_run.name=lint"))
		if reply.Code != http.StatusRequestTimeout {
			t.Fatalf("HTTP %d %s, want 408", reply.Code, reply.Body)
		}
	})
	deliver(t, 2, checkRunDelivery("lint", 11))
	oldest := eventWaitCopyStoredAt(t, js)
	t.Run("a start before the oldest copy held", func(t *testing.T) {
		reply := serveEventWait(mux, eventWaitPath(eventWaitCopySubject, before, "5s", "match", "check_run.name=lint"))
		if reply.Code != http.StatusGone || !strings.Contains(reply.Body.String(), "oldest CI copy") {
			t.Fatalf("HTTP %d %s, want 410", reply.Code, reply.Body)
		}
	})
	t.Run("a start at the oldest copy held", func(t *testing.T) {
		requireCheckRunCopy(t, serveEventWait(mux, eventWaitPath(eventWaitCopySubject, oldest, "5s", "match", "check_run.name=lint")), 11)
	})
}

// A copy stream created after a wait's start, as one deleted and created again, cannot hold every copy since that start:
// the wait is refused with 410 whether the new stream holds nothing or a later copy. A start at its creation is answered.
func TestEventWaitRefusesAStartBeforeTheCopyStreamWasCreated(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	mux := eventWaitMux(client)
	js := client.JS()
	addEventWaitCopyStreams(t, js)
	deliver := eventWaitGitHub(t, client, true)
	before := time.Now()
	deliver(t, 1, checkRunDelivery("lint", 10))
	requireCheckRunCopy(t, serveEventWait(mux, eventWaitPath(eventWaitCopySubject, before, "5s", "match", "check_run.name=lint")), 10)
	if err := js.DeleteStream(cievidence.CopiesStream); err != nil {
		t.Fatalf("delete the stream of CI copies: %v", err)
	}
	addCICopies(t, js, 0)
	info, err := js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	created := info.Created
	refused := func(t *testing.T) {
		t.Helper()
		reply := serveEventWait(mux, eventWaitPath(eventWaitCopySubject, before, "5s", "match", "check_run.name=lint"))
		if reply.Code != http.StatusGone || !strings.Contains(reply.Body.String(), "was created") {
			t.Fatalf("HTTP %d %s, want 410 naming the stream's creation", reply.Code, reply.Body)
		}
	}
	t.Run("the new stream holds nothing", refused)
	deliver(t, 2, checkRunDelivery("lint", 11))
	t.Run("the new stream holds a later copy", refused)
	t.Run("a start at the new stream's creation", func(t *testing.T) {
		requireCheckRunCopy(t, serveEventWait(mux, eventWaitPath(eventWaitCopySubject, created, "5s", "match", "check_run.name=lint")), 11)
	})
}

// At an edge listener a CI copy reaches only a caller of the repository the copy names: a repository whose name reads the
// same in a subject is another one, and a copy under a former name needs its current name. (An edge's NATS grant holds no
// consumer on the CI copy stream today; this rig's connection has every permission, so it tests the listener's own rule.)
func TestEventWaitHoldsAnEdgeCIWaitToTheCopysRepository(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	renames, err := ghrename.Parse("acme/oldwidgets=acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	rig.reader.renames = renames
	token := rig.personToken("ses_event_wait_ci", "PRIV")
	js := rig.harness.client.JS()
	addEventWaitCopyStreams(t, js)
	since := time.Now()
	const (
		collided = "notifications.github.acme.visible_repo.ci.check_run.completed"
		alias    = "notifications.github.acme.oldwidgets.ci.check_run.completed"
	)
	storeEventWaitCopy(t, js, "d71", "", `{"action":"completed","repository":{"full_name":"acme/visible.repo"},"check_run":{"id":71}}`)
	storeEventWaitCopy(t, js, "d72", "", `{"action":"completed","repository":{"full_name":"acme/visible_repo"},"check_run":{"id":72}}`)
	storeEventWaitCopy(t, js, "d73", alias, `{"action":"completed","repository":{"full_name":"acme/widgets"},"check_run":{"id":73}}`)
	for _, test := range []struct {
		name         string
		repositories []string
		subject      string
		id           int
		status       int
	}{
		{"a copy of another repository whose name reads the same in a subject", []string{"acme/visible_repo"}, collided, 71, http.StatusRequestTimeout},
		{"a copy of the caller's repository", []string{"acme/visible_repo"}, collided, 72, http.StatusOK},
		{"a copy under a former name to a caller of the former name alone", []string{"acme/oldwidgets"}, alias, 73, http.StatusRequestTimeout},
		{"a copy under a former name to a caller of both names", []string{"acme/oldwidgets", "acme/widgets"}, alias, 73, http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig.repositories.answer("PRIV", test.repositories...)
			timeout := "5s"
			if test.status != http.StatusOK {
				timeout = "1s"
			}
			reply := rig.call(t, http.MethodGet, token, eventWaitPath(test.subject, since, timeout, "match", fmt.Sprintf("check_run.id=%d", test.id)), "")
			if reply.Code != test.status {
				t.Fatalf("HTTP %d %s, want %d", reply.Code, reply.Body, test.status)
			}
			if test.status != http.StatusOK && strings.Contains(reply.Body.String(), `"payload"`) {
				t.Fatalf("the refused wait received an envelope: %s", reply.Body)
			}
			if test.status == http.StatusOK {
				envelope, err := listenerwire.DecodeEnvelope(bytes.TrimSpace(reply.Body.Bytes()))
				if err != nil || envelope.Topic != test.subject || !strings.Contains(envelope.Payload, fmt.Sprintf(`"id":%d`, test.id)) {
					t.Fatalf("received %s, want the copy of check run %d under %s", reply.Body, test.id, test.subject)
				}
			}
		})
	}
}

// Like the checks wait (TestCIWaitRechecksTheBrokerGrantBeforeReleasingASettlement), the event wait asks the broker again
// before it releases an event: a caller or a right that changed in the meantime ends the wait, and a path stored or a
// later check of the same projects does not.
func TestEventWaitRechecksTheBrokerGrantBeforeReleasingAnEvent(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	rig.repositories.answer("PRIV", "acme/private_repo")
	for i, tc := range []struct {
		name   string
		change func(*ciphertoken.Introspection)
		want   int
	}{
		{"unchanged grant", nil, http.StatusOK},
		{"revoked token", func(grant *ciphertoken.Introspection) { *grant = ciphertoken.Introspection{} }, http.StatusUnauthorized},
		{"held membership", func(grant *ciphertoken.Introspection) { grant.Held = true }, http.StatusUnauthorized},
		{"changed projects", func(grant *ciphertoken.Introspection) { grant.Projects = []string{"OTHER", "PRIV"} }, http.StatusUnauthorized},
		{"changed proof key", func(grant *ciphertoken.Introspection) { grant.Thumbprint += "-changed" }, http.StatusUnauthorized},
		{"a path stored during the wait", func(grant *ciphertoken.Introspection) { grant.StoredPath = "legacy" }, http.StatusOK},
		{"a later check of the same projects", func(grant *ciphertoken.Introspection) { grant.ProjectsCheckedAt += 31_000 }, http.StatusOK},
		{"unavailable broker", nil, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_event_wait_grant_%d", i)
			token := "token-" + session
			grant := sessionAnswer(session, "outside@example.com", rig.caller.JKT())
			grant.Projects = []string{"PRIV"}
			grant.StoredPath, grant.IssuedProjects, grant.ProjectsCheckedAt = "none", grant.Projects, time.Now().UnixMilli()
			grant.ExpiresAt = time.Now().Add(time.Minute).Unix()
			rig.broker.Says(token, grant)
			subject := fmt.Sprintf("notifications.github.acme.private_repo.pr.%d.comment", 42+i)
			client := rig.harness.client
			request := brokerTokenRequest(t, rig.caller, http.MethodGet, eventWaitPath(subject, time.Now(), "10s", "match", "key=grant"), token, "")
			answer := startEventWaitFor(t, client, rig.handler, request, bus.Stream, subject)
			if tc.change != nil {
				tc.change(&grant)
				rig.broker.Says(token, grant)
			}
			if tc.want == http.StatusServiceUnavailable {
				rig.broker.Answers(token, func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
			}
			want, _ := publishEventWaitFixture(t, client, subject, `{"repo":"acme/private_repo","key":"grant"}`)
			reply := testwait.Receive(t, "the wait's answer after the event's publication", answer)
			if reply.Code != tc.want {
				t.Fatalf("HTTP %d %s, want %d after %s", reply.Code, reply.Body, tc.want, tc.name)
			}
			if tc.want == http.StatusOK && strings.TrimSpace(reply.Body.String()) != want {
				t.Fatalf("%s: received %s, want %s", tc.name, reply.Body, want)
			}
			if tc.want != http.StatusOK && strings.Contains(reply.Body.String(), `"payload"`) {
				t.Fatalf("the refused wait received an envelope: %s", reply.Body)
			}
		})
	}
}

func addEventWaitCopyStreams(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	addCICopies(t, js, 0)
	if _, err := js.AddStream(&nats.StreamConfig{Name: cievidence.ReceiptsStream, Subjects: []string{cievidence.ReceiptsSubjects}}); err != nil {
		t.Fatalf("add the stream of CI receipts: %v", err)
	}
}

// eventWaitGitHub is GitHub's webhook of the listener, with CI copies on or off. Its result delivers a signed check_run
// delivery, numbered so that each is another delivery.
func eventWaitGitHub(t *testing.T, client *bus.Client, copies bool) func(*testing.T, int, string) {
	t.Helper()
	var options []webhook.GitHubOption
	if copies {
		js := client.JS()
		options = append(options, webhook.WithCICopies(true, func() int64 { return testCopyEpoch(t, js) },
			func(context.Context) (int64, error) { return testCopyEpoch(t, js), nil }))
	}
	handler := webhook.GitHubHandler(ciLaneSecret, "@legion", "", client, noCI{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), options...)
	return func(t *testing.T, number int, body string) {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook/github", strings.NewReader(body))
		request.Header.Set("X-GitHub-Event", "check_run")
		request.Header.Set("X-GitHub-Delivery", fmt.Sprintf("10dc29af-4aa0-4c49-aaa4-e9856ae3%04d", number))
		mac := hmac.New(sha256.New, []byte(ciLaneSecret))
		_, _ = mac.Write([]byte(body))
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		if reply.Code != http.StatusOK {
			t.Fatalf("webhook HTTP %d: %s", reply.Code, reply.Body)
		}
	}
}

func checkRunDelivery(name string, id int) string {
	return fmt.Sprintf(`{"action":"completed","repository":{"full_name":"acme/widgets"},"check_run":{"id":%d,"head_sha":%q,"name":%q,"status":"completed","conclusion":"success"}}`,
		id, eventWaitCopyHead, name)
}

// storeEventWaitCopy stores the copy of a check_run delivery with body on the CI copy stream, under topic where it is not
// empty and otherwise under the copy subject that body names.
func storeEventWaitCopy(t *testing.T, js nats.JetStreamContext, delivery, topic, body string) {
	t.Helper()
	input := contracts.GithubEnvelopeInput{Event: "check_run", Delivery: delivery, EventID: "copy-" + delivery, TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("the fixture's delivery has no CI copy")
	}
	if topic != "" {
		copied.Topic = topic
	}
	storeCIBody(t, js, copied)
}

func eventWaitCopyStoredAt(t *testing.T, js nats.JetStreamContext) time.Time {
	t.Helper()
	stored, err := js.GetLastMsg(cievidence.CopiesStream, eventWaitCopyFilter)
	if err != nil {
		t.Fatalf("read the stored copy on %s: %v", eventWaitCopyFilter, err)
	}
	return stored.Time
}

func notificationCount(t *testing.T, js nats.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Msgs
}

func requireCheckRunCopy(t *testing.T, reply *httptest.ResponseRecorder, id int) {
	t.Helper()
	var payload struct {
		CheckRun struct {
			ID      int    `json:"id"`
			HeadSHA string `json:"head_sha"`
		} `json:"check_run"`
	}
	envelope, err := listenerwire.DecodeEnvelope(bytes.TrimSpace(reply.Body.Bytes()))
	if reply.Code != http.StatusOK || err != nil || envelope.Source != "github" || envelope.Topic != eventWaitCopySubject ||
		json.Unmarshal([]byte(envelope.Payload), &payload) != nil || payload.CheckRun.ID != id || payload.CheckRun.HeadSHA != eventWaitCopyHead {
		t.Fatalf("HTTP %d %s, want the copy of check run %d under %s", reply.Code, reply.Body, id, eventWaitCopySubject)
	}
	if reply.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", reply.Header().Get("Cache-Control"))
	}
}
