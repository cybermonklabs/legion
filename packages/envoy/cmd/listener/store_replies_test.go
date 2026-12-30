package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	repliesMachine = "replies"
	historySession = "ses_replies_history"
)

type pushReader struct {
	name, stream string
	webhook      bool
	creates      int
	made         func(testnats.ConsumerCreate) bool
}

func pushReaders() []pushReader {
	every := func(testnats.ConsumerCreate) bool { return true }
	historyOf := func(create testnats.ConsumerCreate) bool {
		subject := "$KV." + bus.SessionBucket + "." + historySession
		return create.FilterSubject == subject || slices.Contains(create.FilterSubjects, subject)
	}
	return []pushReader{
		{name: "the listener's durable", stream: "ENVOY_NOTIFICATIONS", creates: 1, made: every},
		{name: "the watcher of the interests", stream: "KV_envoy_interests", creates: 1, made: func(create testnats.ConsumerCreate) bool { return !create.HeadersOnly }},
		{name: "the scan of the interest markers", stream: "KV_envoy_interests", creates: 1, made: func(create testnats.ConsumerCreate) bool { return create.HeadersOnly }},
		{name: "the watcher of the sessions", stream: "KV_envoy_sessions", creates: 1, made: func(create testnats.ConsumerCreate) bool { return !historyOf(create) }},
		{name: "the history of a deleted session", stream: "KV_envoy_sessions", creates: 1, made: historyOf},
		{name: "the watcher of the known sessions", stream: "KV_envoy_known_sessions", creates: 1, made: every},
		{name: "the scan of the Legion agents", stream: "KV_legion_agents", creates: 1, made: every},
		{name: "the watcher and the reaper's scan of the role claims", stream: "KV_envoy_roles", creates: 2, made: every},
		{name: "the watcher of the CI state", stream: "KV_envoy_ci_state", webhook: true, creates: 1, made: every},
		{name: "the scan of the merge state", stream: "KV_envoy_merge_state", webhook: true, creates: 1, made: every},
		{name: "the list of the private projects", stream: "KV_envoy_private_projects", creates: 1, made: every},
	}
}

func TestEveryDeliveryAddressOfAListenerNamesTheAccountOfItsStore(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	const named = "_INBOX_envoy.listener." + repliesMachine + ".notifications."
	for _, row := range []struct {
		name, prefix string
		env          []string
		webhook      bool
	}{
		{name: "with-githubs-webhook", prefix: named, webhook: true,
			env: []string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + webhookTestSecret, "ENVOY_VERDICT_APP_ID=123"}},
		{name: "without-a-webhook", prefix: named},
		{name: "a-hosts-listener", prefix: "_INBOX.notifications.", env: []string{bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost}},
	} {
		for place, hub := range testnats.StorePlaces(row.prefix + ">") {
			t.Run(row.name+"/"+place, func(t *testing.T) {
				t.Parallel()
				stores, uri := hub(t)
				setupPublishTestClientOn(t, stores)
				outside := testnats.Connect(t, stores)
				js, err := outside.JetStream(testnats.MaxWait(t))
				if err != nil {
					t.Fatal(err)
				}
				if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
					t.Fatalf("provision the private projects' bucket: %v", err)
				}
				projects, err := js.KeyValue(bus.PrivateProjectsBucket)
				if err != nil {
					t.Fatalf("open the private projects' bucket: %v", err)
				}
				if _, err := projects.Put(bus.PrivateProjectsSyncedKey, []byte("synced")); err != nil {
					t.Fatalf("write that the private projects are synced: %v", err)
				}
				readers := pushReaders()
				follows, made := map[string]*testnats.ConsumerCreates{}, map[string][]testnats.ConsumerCreate{}
				for _, reader := range readers {
					if follows[reader.stream] == nil {
						follows[reader.stream] = testnats.FollowConsumerCreates(t, outside, reader.stream)
					}
				}
				listenertest.Provision(t, stores, nil)
				listener := startListenerProcessAsIs(t, binary, uri, repliesMachine, append(slices.Clone(row.env), "ENVOY_ROLE_CLAIM_REAP_INTERVAL=1s")...)
				listener.waitHealthy(t)
				registerAsTheClientDoes(t, listener.port, fmt.Sprintf(`{"session_id":%q,"topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`, historySession))
				for _, request := range []struct{ method, path string }{
					{http.MethodDelete, "/v1/sessions/" + historySession},
					{http.MethodGet, "/v1/legion/agents/roles/legion-infra-infra-3825-tester"},
				} {
					if status, body := callListener(t, listener.port, request.method, request.path, ""); status != http.StatusOK {
						t.Fatalf("%s %s: status %d: %s", request.method, request.path, status, body)
					}
				}
				testwait.Until(t, "each push reader of the listener to have made its consumer", func() (string, bool) {
					for stream, follow := range follows {
						if creates := slices.DeleteFunc(follow.Take(t), func(create testnats.ConsumerCreate) bool { return create.DeliverSubject == "" }); len(creates) > 0 {
							made[stream] = append(made[stream], creates...)
						}
					}
					var waiting []string
					for _, reader := range readers {
						creates := slices.DeleteFunc(slices.Clone(made[reader.stream]), func(create testnats.ConsumerCreate) bool { return !reader.made(create) })
						if (row.webhook || !reader.webhook) && len(creates) < reader.creates {
							waiting = append(waiting, reader.name)
						}
					}
					return "waiting for " + strings.Join(waiting, ", "), len(waiting) == 0
				})
				for _, reader := range readers {
					for _, create := range made[reader.stream] {
						if reader.made(create) && !strings.HasPrefix(create.DeliverSubject, row.prefix) {
							t.Errorf("%s has its messages from %s sent to %s, want an address under %s", reader.name, reader.stream, create.DeliverSubject, row.prefix)
						}
					}
				}
				const subject = "notifications.team.replies-told"
				stored, err := js.Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, "replies-told")))
				if err != nil {
					t.Fatalf("store a message for the listener's durable: %v", err)
				}
				for stream := range made {
					follows[stream].AwaitHeard(t)
				}
				testwait.Until(t, "the listener's durable to have the message acknowledged", func() (string, bool) {
					info, err := js.ConsumerInfo(bus.Stream, bus.ListenerDurable(repliesMachine))
					if err != nil {
						t.Fatalf("read the listener's durable: %v", err)
					}
					return fmt.Sprintf("acknowledged up to %d of %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
				})
			})
		}
	}
}

func listenerUser(public, machineID string, storeWords []string) testnats.GrantedUser {
	grant := natsgrant.Listener(machineID, storeWords)
	return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: append(grant.Publish, natsgrant.PrivateProjectsRead()...), Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}}
}

func TestAListenerWithoutTheRightToHearItsStoresWaitsForItBesideTheReleaseBefore(t *testing.T) {
	t.Parallel()
	const (
		machineID = "replies-granted"
		missing   = "_INBOX_envoy.listener." + machineID + ".notifications.>"
	)
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, listenerUser(public, machineID, nil))
	bustest.ProvisionURL(t, server.AdminURL, 1)
	publisher := connectStreamOwner(t, server.AdminURL)
	before := connectReleaseBefore(t, server.AdminURL, bus.ListenerDurable(machineID))

	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), server.URL(), machineID, bus.NkeySeedEnvVar+"="+seed)
	const while = "its NATS grant lacks " + missing
	refusals := func() []map[string]any {
		return linesIn(listener.Output.String(), streamRefusedLine, map[string]any{"level": "ERROR", "subject": missing, "grant": listenerGrant})
	}
	if !testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		requireLiveAndStarting(t, listener, while)
		return len(refusals()) >= 2
	}) {
		t.Fatalf("the listener named the missing subject %s in %d refusals within 30 s, want one at each try:\n%s", missing, len(refusals()), listener.Output.String())
	}
	for index, wait := range []string{"1s", "2s"} {
		if record := refusals()[index]; record["retry_in"] != wait || !strings.Contains(fmt.Sprint(record["error"]), "nkey user "+public) {
			t.Fatalf("refusal %d = %v, want retry_in %s and the login %s", index+1, record, wait, public)
		}
	}
	requireEachHandledOnceBy(t, "old", before.handled, nil, publishNumbered(t, publisher, "while the right is missing"))
	requireLiveAndStarting(t, listener, while)

	server.Regrant(t, listenerUser(public, machineID, storeWords))
	testwait.Until(t, "the listener to wait for the release before to leave the durable", func() (map[string]any, bool) {
		health := listener.health(t)
		return health, health["receive"] == receiveAwaitingBinding.String()
	})
	for _, message := range publishNumbered(t, publisher, "beside the release before") {
		for handled := ""; handled != message; {
			handled = testwait.Receive(t, "the release before to handle "+message, before.handled)
		}
	}
	bustest.Close(t, before.client)
	const lastTopic = "notifications.team.replies-last"
	last, err := publisher.JS().Publish(lastTopic, marshalListenerEnvelope(t, listenerTestEnvelope(lastTopic, "replies-last")))
	if err != nil {
		t.Fatalf("store the message after the release before: %v", err)
	}
	info := testwait.Until(t, "the listener to take the durable over and handle the last message", func() (*natsgo.ConsumerInfo, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.ListenerDurable(machineID))
		if err != nil {
			t.Fatalf("read the durable: %v", err)
		}
		return info, info.PushBound && info.AckFloor.Stream >= last.Sequence
	})
	if !strings.HasPrefix(info.Config.DeliverSubject, strings.TrimSuffix(missing, ">")) {
		t.Fatalf("the durable delivers to %q, want an address under %s", info.Config.DeliverSubject, missing)
	}
}
