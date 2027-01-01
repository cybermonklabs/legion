//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	streamKeeper           = "internal/bus.(*Client).keep("
	streamSubjectsFollower = "internal/bus.(*Client).followDeployedSubjects("
)

func TestADispatchServerChangesNoSettingOfAProvisionedStream(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	srv, url := multiprocessNATS(t)
	urls := []string{url}
	_, js := streamCheckBus(t, url)
	if err := js.DeleteKeyValue(topology.PrivateProjectsBucket); err != nil {
		t.Fatalf("remove the fixture's private-projects bucket: %v", err)
	}
	if _, err := js.StreamInfo("KV_" + topology.PrivateProjectsBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("private-projects stream before Dispatch starts: %v, want missing", err)
	}
	const shortWindow = time.Minute
	original := envoybustest.SetStreamDuplicateWindow(t, js, shortWindow)
	before := logStreamWitnessConfig(t, js, "before Dispatch starts")
	if before.Config.Duplicates != shortWindow || original.Duplicates <= shortWindow {
		t.Fatalf("duplicate window drift: got %s from %s, want a decrease to %s", before.Config.Duplicates, original.Duplicates, shortWindow)
	}

	proxy := testnats.StartProxy(t, url)
	first := testnats.WatchStreamWrites(t, url)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: proxy.URL(), SkipProvision: true, Env: map[string]string{
			"ENVOY_STREAM_MAX_BYTES":           "1048576",
			"DISPATCH_TEST_STREAM_KEEP_PERIOD": "2s",
			"DISPATCH_PPROF_PORT":              "0",
		},
	})
	p.waitHealthy(t)
	project := uniqueProjectKey(t, "STR")
	p.createProject(t, project, "Stream ownership witness")
	keyA, _ := p.createIssueIn(t, project, "Issue A", "Written before NATS restarts.")
	seqA := waitForStreamWitnessIssue(t, js, before.State.LastSeq, keyA)
	t.Logf("issue A (%s) reached stream sequence %d", keyA, seqA)
	p.WaitForOutput(t, "dispatch: the private-projects bucket waits for topology provisioning")
	if got := first.Take(t); len(got) != 0 {
		t.Fatalf("Dispatch's startup wrote streams: %v", got)
	}

	proxy.Cut()
	p.waitForHealth(t, 30*time.Second, "nats false after the proxy cut", func(health healthBody) bool {
		return health.OK && health.NATS != nil && !*health.NATS
	})
	srv.Stop(t)
	srv.Start(t)
	second := testnats.WatchStreamWrites(t, url)
	_, js = streamCheckBus(t, url)
	proxy.Restore()
	p.waitForHealth(t, 30*time.Second, "nats true after the proxy is restored", func(health healthBody) bool {
		return health.OK && health.NATS != nil && *health.NATS
	})
	running := p.goroutines(t)
	if len(holding(running, streamSubjectsFollower)) == 0 {
		t.Fatalf("Dispatch's goroutines name no %s, which its bus client starts beside the keeper of a client that owns the stream, so they show nothing of a keeper:\n%s", streamSubjectsFollower, strings.Join(running, "\n\n"))
	}
	if keeping := holding(running, streamKeeper); len(keeping) != 0 {
		t.Errorf("Dispatch keeps the notification stream:\n%s", strings.Join(keeping, "\n\n"))
	}

	keyB, _ := p.createIssueIn(t, project, "Issue B", "Written after NATS restarts.")
	seqB := waitForStreamWitnessIssue(t, js, seqA, keyB)
	t.Logf("issue B (%s) reached stream sequence %d, after A at %d", keyB, seqB, seqA)
	after := logStreamWitnessConfig(t, js, "after the first post-reconnect publish")
	if !reflect.DeepEqual(before.Config, after.Config) || !before.Created.Equal(after.Created) {
		t.Errorf("Dispatch did not leave the stream configuration and creation time unchanged")
	}
	for _, subject := range second.Take(t) {
		if strings.HasSuffix(subject, "."+testnatsstream.NotificationsStream) {
			t.Errorf("Dispatch wrote the notification stream after reconnect: %s", subject)
		}
	}

	repaired := envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{})
	if repaired.Duplicates != original.Duplicates {
		t.Errorf("the listener's provisioner left the duplicate window at %s, want %s", repaired.Duplicates, original.Duplicates)
	}
	got := second.Take(t)
	if want := "$JS.API.STREAM.UPDATE." + testnatsstream.NotificationsStream; !slices.Contains(got, want) {
		t.Fatalf("the second observer recorded %v, want the listener's provisioner to send %s", got, want)
	}
	t.Logf("the second observer recorded the listener's provisioner repairing the drift: %v", got)

	owner, err := envoybustest.ConnectOwningStream(urls, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect a client that owns the stream: %v", err)
	}
	defer owner.Close()
	testwait.Until(t, "a client that owns the stream to run "+streamKeeper+", the frame that Dispatch was read for", func() ([]uint64, bool) {
		keepers := goroutinetest.Running(streamKeeper)
		return keepers, len(keepers) != 0
	})
}

func logStreamWitnessConfig(t *testing.T, js natsgo.JetStreamContext, when string) *natsgo.StreamInfo {
	t.Helper()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notification stream %s: %v", when, err)
	}
	config, err := json.Marshal(info.Config)
	if err != nil {
		t.Fatalf("encode the notification stream configuration %s: %v", when, err)
	}
	t.Logf("%s %s: created %s, .config %s", testnatsstream.NotificationsStream, when, info.Created.Format(time.RFC3339Nano), config)
	return info
}

func waitForStreamWitnessIssue(t *testing.T, js natsgo.JetStreamContext, head uint64, key string) uint64 {
	t.Helper()
	forms := contracts.TopicForms(contracts.LegacyDispatchIssueSubject(key, "issue.created"))
	var seq uint64
	testwait.WithinPolling(t, outboxDeliveryWithin, 100*time.Millisecond, key+"'s issue.created on the notification stream", func() bool {
		for _, message := range readStreamMessagesFrom(t, js, head) {
			if slices.Contains(forms, message.subject) {
				seq = message.seq
				return true
			}
		}
		return false
	})
	return seq
}
