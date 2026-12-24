package bus

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const grantedTopic = "notifications.lxspec.granted"

var compiledTopicKinds = []struct {
	topic string
	core  bool
}{
	{contracts.RoleTopicPrefix + "reviewer", true},
	{ExceptionTopicPrefix + contracts.RoleTopicPrefix + "reviewer", true},
	{"notifications.team.deploy-squad", false},
	{"notifications.team.deploy-squad.all", false},
	{ExceptionTopicPrefix + "notifications.team.deploy-squad", false},
	{"notifications.lxspec.probe.all", true},
	{"notifications.>", true},
	{"notifications.*.deploy", true},
	{ExceptionTopicPrefix + ">", true},
	{contracts.AgentTopicPrefix + "ses_a", false},
	{ExceptionTopicPrefix + contracts.AgentTopicPrefix + "ses_a", false},
	{"notifications.dispatch.issue.ACME-1.ask.opened", false},
	{"notifications.github.acme.widgets.pr.1", false},
	{"notifications.slack.T1.C1.message", false},
	{"notifications.legion.ACME.controller", false},
	{"notifications.ghostwispr.s1.summary.ready", false},
	{"notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message", false},
	{"team.deploy-squad.all", false},
	{"$KV.envoy_roles.reviewer", false},
}

func narrowedAsTheQuiesce(subjects []string) []string {
	narrowed := make([]string, len(subjects))
	for i, subject := range subjects {
		tokens := strings.Split(subject, ".")
		for j, token := range tokens {
			if token == "*" {
				tokens[j] = "__envoy_move_frozen"
				break
			}
			if token == ">" {
				tokens[j] = "__envoy_move_frozen.>"
				break
			}
		}
		narrowed[i] = strings.Join(tokens, ".")
	}
	return narrowed
}

func TestThePublishPathOfEachTopicKind(t *testing.T) {
	t.Parallel()
	withDeployed := func(deployed []string) *Client {
		client := &Client{}
		client.deployedSubjects.Store(&subjectsRead{subjects: deployed})
		return client
	}
	type row struct {
		topic string
		path  publishPath
	}
	check := func(t *testing.T, client *Client, rows []row) {
		t.Helper()
		for _, tc := range rows {
			if got := client.publishPathOf(tc.topic); got != tc.path {
				t.Errorf("publishPathOf(%q) = %s, want %s", tc.topic, got, tc.path)
			}
			if got, want := client.UsesCoreTransport(tc.topic), tc.path == overCoreNATS; got != want {
				t.Errorf("UsesCoreTransport(%q) = %t, want %t", tc.topic, got, want)
			}
			wantNoSession := tc.path == overCoreNATS && !strings.HasPrefix(tc.topic, contracts.RoleTopicPrefix)
			if got := client.ReachesNoSession(tc.topic); got != wantNoSession {
				t.Errorf("ReachesNoSession(%q) = %t, want %t", tc.topic, got, wantNoSession)
			}
		}
	}
	t.Run("a deployed list of github and x.*", func(t *testing.T) {
		check(t, withDeployed([]string{"notifications.github.>", "notifications.x.*"}), []row{
			{contracts.AgentTopicPrefix + "ses_a", refusedUndeployed},
			{"notifications.team.t", refusedUndeployed},
			{ExceptionTopicPrefix + contracts.AgentTopicPrefix + "ses_a", refusedUndeployed},
			{"notifications.x.y", overJetStream},
			{"notifications.x.y.z", overCoreNATS},
			{"notifications.x", overCoreNATS},
			{"notifications.github.acme.widgets.pr.1", overJetStream},
		})
	})
	t.Run("a deployed list of every notification", func(t *testing.T) {
		check(t, withDeployed([]string{"notifications.>"}), []row{
			{contracts.RoleTopicPrefix + "reviewer", overCoreNATS},
			{ExceptionTopicPrefix + contracts.RoleTopicPrefix + "reviewer", overCoreNATS},
			{"notifications.team.t", overJetStream},
			{"notifications.team.deploy-squad", overJetStream},
			{"team.deploy-squad.all", overJetStream},
		})
	})
	t.Run("the compiled list narrowed as the quiesce narrows it", func(t *testing.T) {
		client := withDeployed(narrowedAsTheQuiesce(streamCarriedSubjects))
		var rows []row
		for _, tc := range compiledTopicKinds {
			want := overJetStream
			switch {
			case tc.core:
				want = overCoreNATS
			case strings.HasPrefix(tc.topic, NotificationTopicPrefix):
				want = refusedUndeployed
			}
			rows = append(rows, row{tc.topic, want})
		}
		check(t, client, rows)
	})
	t.Run("a client that has read nothing", func(t *testing.T) {
		var rows []row
		for _, tc := range compiledTopicKinds {
			want := overJetStream
			if tc.core {
				want = overCoreNATS
			}
			rows = append(rows, row{tc.topic, want})
		}
		check(t, &Client{}, rows)
	})
}

func TestTheCompiledPrivateWakeFamilyMatchesExactlyOneWake(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		subject string
		want    bool
	}{
		{"private.ACME.notifications.legion.acme.wake", true},
		{"private.ACME.notifications.legion.acme.wake.more", false},
		{"private.*.notifications.legion.*.wake.more", false},
		{"private.ACME.notifications.legion.wake", false},
		{"private..notifications.legion.acme.wake", false},
		{"private.ACME.notifications.legion..wake", false},
	} {
		if got := StreamCaptures(row.subject); got != row.want {
			t.Errorf("StreamCaptures(%q) = %t, want %t", row.subject, got, row.want)
		}
	}
}

func TestThePrivateWakeFamilyHasAProjectRow(t *testing.T) {
	t.Parallel()
	const subject = "private.ACME.notifications.legion.acme.wake"
	if project, repo, ok := contracts.SubjectProject(subject); project != "ACME" || repo != "" || !ok {
		t.Fatalf("SubjectProject(%q) = %q, %q, %t; want project ACME", subject, project, repo, ok)
	}
}
func TestAnAdHocTopicIsPublishedOverCoreNATSAndReachesItsSubscriber(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subscriber := testnats.Connect(t, uri)
	t.Cleanup(subscriber.Close)

	const topic = "notifications.lxspec.probe.all"
	received, err := subscriber.SubscribeSync(topic)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	envelope := contracts.Envelope{
		EventID:        "evt-adhoc",
		Source:         "agent",
		SourceEventID:  "source-adhoc",
		Topic:          topic,
		DedupeKey:      "publish.adhoc",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "deploy complete",
		TraceID:        "trace-adhoc",
	}
	duplicate, err := client.PublishReportingDuplicate(envelope)
	if err != nil {
		t.Fatalf("publish to an ad-hoc topic: %v", err)
	}
	if duplicate {
		t.Fatal("a core publish has no stream verdict and reports no duplicate")
	}
	msg, err := received.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the subscriber received nothing: %v", err)
	}
	if msg.Reply != "" {
		t.Fatalf("the envelope arrived as a request with reply %q; a JetStream publish would be one", msg.Reply)
	}

	if _, err := client.JS().GetLastMsg(Stream, topic); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the stream's last message on %s: %v, want none", topic, err)
	}

	captured := envelope
	captured.EventID = "evt-captured"
	captured.Topic = "notifications.github.acme.widgets.pr.1"
	if err := client.Publish(captured); err != nil {
		t.Fatalf("publish to a captured topic: %v", err)
	}
	if _, err := client.JS().GetLastMsg(Stream, captured.Topic); err != nil {
		t.Fatalf("the stream did not retain the captured topic: %v", err)
	}
}

func TestAnAdHocPublishNATSDeniesReturnsTheDenial(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, grantedTopic, "_INBOX.>").URL
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	envelope := contracts.Envelope{
		EventID:        "evt-denied",
		Source:         "agent",
		SourceEventID:  "source-denied",
		Topic:          "notifications.lxspec.denied",
		DedupeKey:      "publish.denied",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "denied",
		TraceID:        "trace-denied",
	}
	started := time.Now()
	err = client.Publish(envelope)
	if !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("denied ad-hoc publish returned %v, want ErrPublishDenied", err)
	}
	if elapsed := time.Since(started); elapsed >= 5*time.Second {
		t.Fatalf("denied ad-hoc publish waited %s", elapsed)
	}
	envelope.Topic = grantedTopic
	if err := client.Publish(envelope); err != nil {
		t.Fatalf("granted ad-hoc publish after a denial: %v", err)
	}
}
